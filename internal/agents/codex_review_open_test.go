package agents

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/zhuravel/magnum/internal/config"
)

// codex-review ran in Codex's workspace-write sandbox, which denies the
// WindowServer, so every browser a review started aborted and macOS showed
// the operator a crash dialog (67 in a week, every one inside a codex review
// session). The operator lifted the sandbox on 2026-12-09: the line, from the
// command and from the full-line template alike, passes -c
// sandbox_mode="danger-full-access" and magnum's rules as -c
// developer_instructions, after the effort and before the base, so the
// role's args, which come last, still win (Codex applies -c in order).
func TestCodexReviewRunsWithoutCodexsSandbox(t *testing.T) {
	role := defaultRole(t, RoleCodexReview)
	open := " -c " + shellQuote(`sandbox_mode="danger-full-access"`) +
		" -c " + shellQuote("developer_instructions="+config.TOMLString(config.CodexReviewRules))
	if fullAccess() != open {
		t.Fatalf("fullAccess() = %s, want %s", fullAccess(), open)
	}
	d := ShellData{BaseRef: "origin/master", ReportPath: "/r/codex.md", Marker: DoneMarker("r-1")}
	sh := role
	sh.Command, sh.Prompt = "", "codex-review.sh"
	for name, r := range map[string]config.Role{"command": role, "codex-review.sh": sh} {
		got, err := ShellLine(r, d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := " codex review -c model_reasoning_effort=high" + open + " --base origin/master; } |"; !strings.Contains(got, want) {
			t.Errorf("%s: line = %s\nwant it to contain %s", name, got, want)
		}
	}
	args := role
	args.Args = []string{"-c", "sandbox_mode=workspace-write"}
	got, err := ShellLine(args, d)
	if err != nil {
		t.Fatal(err)
	}
	if want := open + " --base origin/master -c sandbox_mode=workspace-write; } |"; !strings.Contains(got, want) {
		t.Errorf("args: line = %s\nwant the sandbox back after it: %s", got, want)
	}
	// A command of the operator's own that leaves .FullAccess out runs as
	// it says, in Codex's sandbox.
	own := role
	own.Command = "{{.DBLockCommand}} codex review --base {{.BaseRef}}"
	if got, err := ShellLine(own, d); err != nil || strings.Contains(got, "sandbox_mode") || strings.Contains(got, "developer_instructions") {
		t.Errorf("own command: line = %q, %v", got, err)
	}
}

// The line goes through the shell and then through Codex's TOML parsing:
// run by a real shell, with a stand-in for magnum's db-lock and a codex that
// writes down its arguments, both -c values reach codex as one argument
// each and decode as TOML to what magnum meant, also for a text with a
// double quote, a single quote, a dollar sign, a backtick, a backslash and a
// newline, none of which the shell expands.
func TestCodexReviewLinePassesTheSandboxAndTheRulesIntactThroughAShell(t *testing.T) {
	var shells []string
	for _, name := range []string{"zsh", "bash"} {
		if p, err := exec.LookPath(name); err == nil {
			shells = append(shells, p)
		}
	}
	if len(shells) == 0 {
		t.Skip("no zsh or bash")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	writeFile(t, filepath.Join(bin, "magnum"), "#!/bin/sh\n[ \"$1\" = db-lock ] || exit 125\nwhile [ \"$#\" -gt 0 ] && [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n", 0o755)
	writeFile(t, filepath.Join(bin, "codex"), "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done >\"$ARGS_OUT\"\necho verdict\n", 0o755)
	role := defaultRole(t, RoleCodexReview)
	nasty := `it's "quoted" $HOME \path ` + "`id` $(id)\nline two"
	for name, text := range map[string]string{"the rules": config.CodexReviewRules, "a nasty text": nasty} {
		for _, sh := range shells {
			t.Run(name+" in "+filepath.Base(sh), func(t *testing.T) {
				d := ShellData{BaseRef: "origin/master", ReportPath: filepath.Join(t.TempDir(), "codex-review.md"), Marker: DoneMarker("r-1"),
					Magnum: filepath.Join(bin, "magnum"), Checkout: dir}
				if text != config.CodexReviewRules {
					d.FullAccess = config.CodexReviewOpenArgs(text)
				}
				line, err := ShellLine(role, d)
				if err != nil {
					t.Fatal(err)
				}
				out := filepath.Join(t.TempDir(), "args")
				cmd := exec.Command(sh, "-c", line)
				// A home of its own: zsh reads ~/.zshenv on every start, and
				// the operator's must not run in a test.
				cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + dir, "ZDOTDIR=" + dir, "LC_ALL=C", "ARGS_OUT=" + out}
				if b, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(b), DoneMarker("r-1")+" 0") {
					t.Fatalf("the line did not end with status 0: %v\n%s", err, b)
				}
				raw, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				argv := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
				want := map[string]string{"sandbox_mode": "danger-full-access", "developer_instructions": text}
				for i := 0; i+1 < len(argv); i++ {
					if argv[i] != "-c" {
						continue
					}
					key, value, _ := strings.Cut(argv[i+1], "=")
					w, ok := want[key]
					if !ok {
						continue
					}
					var doc map[string]any
					if _, err := toml.Decode("_x_ = "+value, &doc); err != nil {
						t.Fatalf("%s's value %q is no TOML value: %v", key, value, err)
					}
					if got := doc["_x_"]; got != w {
						t.Errorf("%s = %q, want %q", key, got, w)
					}
					delete(want, key)
				}
				if len(want) != 0 || !bytes.Contains(raw, []byte("\x00--base\x00origin/master\x00")) {
					t.Errorf("codex got %q, missing %v", argv, want)
				}
			})
		}
	}
}

// fullAccess is the default .FullAccess as a shell line types it, each arg
// quoted and after a space: what the codex-review line carries after its
// effort.
func fullAccess() string {
	var b strings.Builder
	for _, a := range config.CodexReviewOpenArgs(config.CodexReviewRules) {
		b.WriteString(" " + shellQuote(a))
	}
	return b.String()
}

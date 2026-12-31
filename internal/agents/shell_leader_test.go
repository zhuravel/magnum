package agents

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// The db-lock of a shell role's line leads its pane's foreground job, in
// bash as in zsh: herdr-core names only that leader, and a stop finds the
// run by the db-lock's argv. zsh puts the last command of the braces in
// their subshell's place by itself. bash kept the subshell in front, so on a
// server whose panes run bash no codex-review could be stopped, and every
// push during one ended the round (live, 2026-12-31: 4 of 4). The status
// after the marker stays the command's own.
func TestAShellLinesDBLockLeadsItsJob(t *testing.T) {
	command := defaultRole(t, RoleCodexReview)
	template := command
	template.Command, template.Prompt = "", "codex-review.sh"
	// Job control, as in a pane's shell, makes each pipeline a job of its own.
	// zsh takes it only with a terminal: there the line's end is checked alone.
	for shell, jobs := range map[string]string{"bash": "set -m\n", "zsh": ""} {
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("no %s on this machine", shell)
			continue
		}
		for name, role := range map[string]config.Role{"command": command, "codex-review.sh": template} {
			t.Run(shell+", "+name, func(t *testing.T) {
				dir := t.TempDir()
				// The stand-in for magnum writes its pid and its group's, and
				// ends with a status of its own.
				magnum, seen := filepath.Join(dir, "magnum"), filepath.Join(dir, "seen")
				script := "#!/bin/sh\necho \"$$ $(ps -o pgid= -p $$) $1\" >'" + seen + "'\necho the review\nexit 3\n"
				if err := os.WriteFile(magnum, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
				report := filepath.Join(dir, "codex.md")
				line, err := ShellLine(role, ShellData{BaseRef: "origin/master", ReportPath: report, Marker: DoneMarker("r-1"), RunID: "r-1", Checkout: dir, Magnum: magnum})
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), path, "-c", jobs+line+"\n")
				cmd.WaitDelay = 10 * time.Second
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s: %v\n%s", shell, err, out)
				}
				b, err := os.ReadFile(seen)
				if err != nil {
					t.Fatalf("the db-lock never ran: %v\n%s", err, out)
				}
				var pid, group int
				var word string
				if _, err := fmt.Sscan(string(b), &pid, &group, &word); err != nil || word != "db-lock" {
					t.Fatalf("the stand-in wrote %q: %v", b, err)
				}
				if jobs != "" && pid != group {
					t.Errorf("the db-lock is process %d of the job %d leads, want it to lead\nline: %s", pid, group, line)
				}
				if want := DoneMarker("r-1") + " 3"; !strings.Contains(string(out), "\n"+want) {
					t.Errorf("the pane shows %q, want the command's status: %s", out, want)
				}
				if got, _ := os.ReadFile(report); string(got) != ReportMarker("r-1")+"\nthe review\n" {
					t.Errorf("the report = %q", got)
				}
			})
		}
	}
}

// A command that does not begin with the db-lock line runs as it is: it may
// be a function or a builtin of the shell, which exec cannot start.
func TestAShellLineWithoutTheDBLockIsNotExeced(t *testing.T) {
	role := defaultRole(t, RoleCodexReview)
	for command, want := range map[string]bool{
		"{{.DBLockCommand}} bin/lint":     true,
		"lint --base {{.BaseRef}}":        false,
		"X=1 {{.DBLockCommand}} bin/lint": false,
	} {
		role.Command = command
		line, err := ShellLine(role, ShellData{BaseRef: "origin/master", ReportPath: "/r/lint.md", Marker: DoneMarker("r-1"), RunID: "r-1"})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(line, "exec "); got != want {
			t.Errorf("%q: line = %s\nexec %v, want %v", command, line, got, want)
		}
	}
	// Without the braces that tee a report there is no subshell to replace:
	// an exec would end the pane's own shell.
	role.Command, role.Capture = "{{.DBLockCommand}} bin/lint", "file"
	line, err := ShellLine(role, ShellData{BaseRef: "origin/master", ReportPath: "/r/lint.md", Marker: DoneMarker("r-1"), RunID: "r-1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(line, "exec ") {
		t.Errorf("a line without the braces = %s\nwant no exec", line)
	}
}

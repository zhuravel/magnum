package magnum

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// fakeTools writes one shell script per tool into a folder of its own,
// which is the whole PATH a dev task gets in these tests: each script
// appends its name and arguments to calls, then runs its body (an exit
// status, or what it prints: fakeExit, "echo 501"). With
// no /bin, /usr/bin or ~/.local/bin on that PATH, a task under test reaches
// no real launchctl, systemctl or magnum binary, only these fakes (a real
// launchctl once unloaded the live daemon's job from such a run by hand).
func fakeTools(t *testing.T, dir, calls string, bodies map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range bodies {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> '" + calls + "'\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// reviewUnitShow is the dev task's one systemctl call: a read of the
// review unit's ActiveState.
const reviewUnitShow = "systemctl show --property=ActiveState --value magnum-review.service"

// systemRunning is the dev task's question, when the show says nothing,
// whether systemd runs here at all.
const systemRunning = "systemctl is-system-running"

// fakeExit is the body of a fake that exits with code.
func fakeExit(code int) string { return "exit " + strconv.Itoa(code) }

// hermeticEnv is the whole environment a dev task gets in these tests: the
// fakes' folder as PATH and a HOME of its own, nothing of the machine's.
func hermeticEnv(fakes, home string) []string {
	return []string{"PATH=" + fakes, "HOME=" + home}
}

// `mise run dev` stops the daemon it replaces only where its supervisor
// lets it: on macOS through `magnum daemon-stop`, else launchctl; on Linux,
// where systemd restarts what the task would stop, it runs air only while
// magnum-review.service is down (ActiveState inactive or failed; a unit
// that does not exist reads inactive) and otherwise refuses and asks for
// the server's admin: a unit that waits to restart its daemon reads
// "activating" for its RestartSec, where `systemctl is-active` says it is
// not active, and one systemd cannot tell of counts as up. Where systemd
// does not run at all (a container with the systemctl binary: the show
// fails and `systemctl is-system-running` says offline) no unit restarts a
// daemon, so it says so and runs air. With neither supervisor it runs air
// alone. The task runs as mise runs it (sh -c -o errexit) with only fakes
// on its PATH.
func TestTheDevTaskStopsTheDaemonOnlyWhereItsSupervisorLetsIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the dev task is a POSIX shell script")
	}
	var mise struct {
		Tasks map[string]struct {
			Run string `toml:"run"`
		} `toml:"tasks"`
	}
	if _, err := toml.DecodeFile("mise.toml", &mise); err != nil {
		t.Fatal(err)
	}
	script := mise.Tasks["dev"].Run
	if script == "" {
		t.Fatal("mise.toml has no [tasks.dev] run script")
	}
	for _, tc := range []struct {
		name      string
		tools     map[string]string // a fake on PATH and its body
		magnum    int               // bin/magnum's exit status
		wantCalls []string
		wantExit  int
		wantErr   string
		wantNot   string // what stderr must not say
	}{
		{name: "macOS: daemon-stop stops the daemon, then air runs",
			tools: map[string]string{"launchctl": fakeExit(0), "id": "echo 501", "air": fakeExit(0)}, magnum: 0,
			wantCalls: []string{"magnum daemon-stop --now", "air "}},
		{name: "macOS: with no daemon-stop launchctl unloads the job, then air runs",
			tools: map[string]string{"launchctl": fakeExit(0), "id": "echo 501", "air": fakeExit(0)}, magnum: 1,
			wantCalls: []string{"magnum daemon-stop --now", "id -u", "launchctl bootout gui/501/zhuravel.magnum", "air "}},
		{name: "Linux: the review unit is active, so the task refuses and runs nothing",
			tools: map[string]string{"systemctl": "echo active", "air": fakeExit(0)}, magnum: 0,
			wantCalls: []string{reviewUnitShow}, wantExit: 1,
			wantErr: "magnum-review.service is active, and systemd runs the review daemon or starts it again: " +
				"ask the server's admin to stop the unit"},
		{name: "Linux: the review unit waits to restart its daemon, so the task refuses and runs nothing",
			tools: map[string]string{"systemctl": "echo activating", "air": fakeExit(0)}, magnum: 0,
			wantCalls: []string{reviewUnitShow}, wantExit: 1,
			wantErr: "magnum-review.service is activating, and systemd runs the review daemon or starts it again"},
		{name: "Linux: systemd runs but cannot tell of the review unit, so the task refuses and runs nothing",
			tools: map[string]string{"systemctl": fakeExit(1), "air": fakeExit(0)}, magnum: 0,
			wantCalls: []string{reviewUnitShow, systemRunning}, wantExit: 1,
			wantErr: "magnum-review.service is unknown, and systemd runs the review daemon or starts it again"},
		{name: "Linux: systemd does not run here (a container), so nothing restarts a daemon and air runs",
			tools: map[string]string{"systemctl": `case "$1" in
show) echo "System has not been booted with systemd as init system (PID 1). Can't operate." >&2; exit 1 ;;
is-system-running) echo offline; exit 1 ;;
esac
exit 1`, "air": fakeExit(0)}, magnum: 0,
			wantCalls: []string{reviewUnitShow, systemRunning, "air "},
			wantErr: "mise run dev: systemd does not run here (systemctl is-system-running: offline), so no unit starts " +
				"the review daemon again: running air", wantNot: "admin"},
		{name: "Linux: the review unit is inactive, so air runs",
			tools: map[string]string{"systemctl": "echo inactive", "air": fakeExit(0)}, magnum: 0,
			wantCalls: []string{reviewUnitShow, "air "}},
		{name: "Linux: the review unit failed, so air runs",
			tools: map[string]string{"systemctl": "echo failed", "air": fakeExit(0)}, magnum: 0,
			wantCalls: []string{reviewUnitShow, "air "}},
		{name: "neither supervisor: air runs",
			tools: map[string]string{"air": fakeExit(0)}, magnum: 0, wantCalls: []string{"air "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fakes, work, home, calls := filepath.Join(dir, "fakes"), filepath.Join(dir, "work"), filepath.Join(dir, "home"),
				filepath.Join(dir, "calls")
			fakeTools(t, fakes, calls, tc.tools)
			fakeTools(t, filepath.Join(work, "bin"), calls, map[string]string{"magnum": fakeExit(tc.magnum)})
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "-o", "errexit", script)
			cmd.Dir, cmd.Env = work, hermeticEnv(fakes, home)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			err := cmd.Run()
			code := 0
			if ee, ok := errors.AsType[*exec.ExitError](err); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if code != tc.wantExit {
				t.Errorf("exit %d, want %d (stderr %q)", code, tc.wantExit, stderr.String())
			}
			b, _ := os.ReadFile(calls)
			got := slices.DeleteFunc(strings.Split(string(b), "\n"), func(s string) bool { return s == "" })
			if !slices.Equal(got, tc.wantCalls) {
				t.Errorf("calls %q, want %q", got, tc.wantCalls)
			}
			if tc.wantErr != "" && !strings.Contains(stderr.String(), tc.wantErr) {
				t.Errorf("stderr %q, want it to say %q", stderr.String(), tc.wantErr)
			}
			if tc.wantNot != "" && strings.Contains(stderr.String(), tc.wantNot) {
				t.Errorf("stderr %q says %q", stderr.String(), tc.wantNot)
			}
		})
	}
}

// `make install` links the herdr plugin on macOS alone: uname -s, a fake
// here, says which system make runs on. make only prints (-n), with only
// the fake on its PATH.
func TestMakeInstallLinksTheHerdrPluginOnMacOSAlone(t *testing.T) {
	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Skip("no make on this machine")
	}
	for _, tc := range []struct {
		system string
		want   bool
	}{{"Darwin", true}, {"Linux", false}} {
		t.Run(tc.system, func(t *testing.T) {
			dir := t.TempDir()
			fakes, home := filepath.Join(dir, "fakes"), filepath.Join(dir, "home")
			if err := os.MkdirAll(fakes, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			uname := "#!/bin/sh\necho " + tc.system + "\n"
			if err := os.WriteFile(filepath.Join(fakes, "uname"), []byte(uname), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), makeBin, "-n", "--no-print-directory", "install")
			cmd.Env = hermeticEnv(fakes, home)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("make -n install: %v", err)
			}
			var line string
			for l := range strings.Lines(string(out)) {
				if strings.HasPrefix(l, "bin/magnum install") {
					line = strings.TrimSpace(l)
				}
			}
			if line == "" {
				t.Fatalf("make -n install printed %q, want a bin/magnum install line", out)
			}
			if got := strings.HasSuffix(line, " --plugin"); got != tc.want {
				t.Errorf("on %s make install runs %q, want --plugin %v", tc.system, line, tc.want)
			}
		})
	}
}

// TESTFLAGS reaches go test as written in every target that takes it (the
// gate, make test, which runs the gate in a make of its own, and
// test-race), whether it comes on make's command line or from the
// environment: a | in a -run pattern is no pipe, a $ is no variable of make
// or of the shell, and flags quoted for the shell (with ', " or \) keep
// that quoting. make only prints (-n), with only fakes on its PATH; the
// test then runs the go test command it printed, whose go is a fake that
// records its arguments.
func TestMakeHandsTESTFLAGSToGoTestAsWritten(t *testing.T) {
	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Skip("no make on this machine")
	}
	gate := func(flags ...string) []string {
		return slices.Concat([]string{"test", "-timeout", "30m", "-p", "4"}, flags,
			[]string{"-skip", "TZ=Asia/Kathmandu", "./..."})
	}
	race := func(flags ...string) []string {
		return slices.Concat([]string{"test", "-count=1", "-race", "-gcflags=modernc.org/...=-d=checkptr=0",
			"-timeout", "30m", "-p", "4"}, flags, []string{"./..."})
	}
	targets := []struct {
		name string
		args func(...string) []string
	}{{"gate", gate}, {"test", gate}, {"test-race", race}}
	cases := []struct {
		flags string
		want  []string
	}{
		{"-run A|B", []string{"-run", "A|B"}},
		{"-run ^TestA$", []string{"-run", "^TestA$"}},
		{"-run=^Test[B-Z] -shuffle=on -cpu 1,3", []string{"-run=^Test[B-Z]", "-shuffle=on", "-cpu", "1,3"}},
		{"-run $HOME$(PKGS)", []string{"-run", "$HOME$(PKGS)"}},
		{"-run 'A|B' -count=1", []string{"-run", "A|B", "-count=1"}},
		{`-run "^TestA$" -gcflags "all=-N -l"`, []string{"-run", "^TestA$", "-gcflags", "all=-N -l"}},
		{`-run A\|B`, []string{"-run", "A|B"}},
	}
	for _, target := range targets {
		for _, via := range []string{"command line", "environment"} {
			for _, tc := range cases {
				t.Run(target.name+"/"+via+"/"+tc.flags, func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					fakes, home, args := filepath.Join(dir, "fakes"), filepath.Join(dir, "home"), filepath.Join(dir, "args")
					for _, d := range []string{fakes, home} {
						if err := os.MkdirAll(d, 0o755); err != nil {
							t.Fatal(err)
						}
					}
					tools := map[string]string{
						"go": "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + args + "'\n",
						"env": "#!/bin/sh\nwhile [ $# -gt 0 ]; do case $1 in *=*) export \"$1\"; shift ;; *) break ;; esac; done\n" +
							"exec \"$@\"\n",
					}
					for name, script := range tools {
						if err := os.WriteFile(filepath.Join(fakes, name), []byte(script), 0o755); err != nil {
							t.Fatal(err)
						}
					}
					env := append(hermeticEnv(fakes, home), "MAGNUM_GATE_LOCKED=1")
					cmd := exec.CommandContext(t.Context(), makeBin, "-n", "--no-print-directory", target.name)
					cmd.Env = env
					if via == "command line" {
						cmd.Args = append(cmd.Args, "TESTFLAGS="+tc.flags)
					} else {
						cmd.Env = append(cmd.Env, "TESTFLAGS="+tc.flags)
					}
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("make -n %s: %v", target.name, err)
					}
					var lines []string
					for l := range strings.Lines(string(out)) {
						if strings.Contains(l, " go test ") {
							lines = append(lines, strings.TrimSpace(l))
						}
					}
					if len(lines) != 1 {
						t.Fatalf("make -n %s printed %q, want one go test command", target.name, out)
					}
					run := exec.CommandContext(t.Context(), "/bin/sh", "-c", lines[0])
					run.Env = env
					if b, err := run.CombinedOutput(); err != nil {
						t.Fatalf("the printed command %q: %v: %s", lines[0], err, b)
					}
					b, err := os.ReadFile(args)
					if err != nil {
						t.Fatalf("the printed command %q ran no go test: %v", lines[0], err)
					}
					got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
					if want := target.args(tc.want...); !slices.Equal(got, want) {
						t.Errorf("TESTFLAGS=%s: make %s runs go %q, want go %q", tc.flags, target.name, got, want)
					}
				})
			}
		}
	}
}

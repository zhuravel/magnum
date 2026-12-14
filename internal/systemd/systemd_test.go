package systemd

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
)

// showRunning is `systemctl show -p ... magnum-review.service` of a unit
// that runs, as systemd 259 prints it.
const showRunning = `LoadState=loaded
ActiveState=active
SubState=running
MainPID=4242
NRestarts=3
Result=success
User=magnum
KillMode=process
OOMPolicy=continue
Restart=always
`

// The unit's state is systemctl show's Key=Value lines, read once with
// every property asked: a value that holds "=" keeps it, and a line
// without one is left out.
func TestShowReadsTheUnitFromSystemctlShow(t *testing.T) {
	fake := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"systemctl", "show"},
		Result: execx.Result{Stdout: []byte(showRunning + "Description=a=b\nnoise\n")}}}}
	u, err := Show(context.Background(), fake, DefaultReviewUnit, append(slices.Clone(StateProps), OptionProps...)...)
	if err != nil {
		t.Fatal(err)
	}
	want := Unit{Name: DefaultReviewUnit, LoadState: "loaded", ActiveState: "active", SubState: "running", MainPID: 4242,
		NRestarts: 3, Result: "success", User: "magnum", KillMode: "process", OOMPolicy: "continue", Restart: "always"}
	if !reflect.DeepEqual(u, want) {
		t.Fatalf("unit = %+v, want %+v", u, want)
	}
	if !u.Loaded() || !u.Running() || u.Stopped() {
		t.Fatalf("loaded %v, running %v, stopped %v: want a loaded unit that runs", u.Loaded(), u.Running(), u.Stopped())
	}
	if len(fake.Calls) != 1 {
		t.Fatalf("calls = %d, want one", len(fake.Calls))
	}
	call := fake.Calls[0]
	if got := strings.Join(append([]string{call.Name}, call.Args...), " "); got !=
		"systemctl show --no-pager -p LoadState,ActiveState,SubState,MainPID,NRestarts,Result,User,KillMode,OOMPolicy,Restart,Environment -- magnum-review.service" {
		t.Fatalf("command = %q", got)
	}
	if call.Mutates {
		t.Fatal("systemctl show is marked as a write")
	}
}

// systemd answers for a unit it does not know with LoadState=not-found and
// exit 0: not loaded, no error. A unit the admin stopped is loaded and
// stopped; one between its exit and Restart=always's start is neither
// stopped nor running.
func TestShowTellsANotFoundUnitAStoppedOneAndOneAboutToRestart(t *testing.T) {
	for _, c := range []struct {
		name, out                string
		loaded, running, stopped bool
		state                    string
	}{
		{"not found", "LoadState=not-found\nActiveState=inactive\nSubState=dead\nMainPID=0\n", false, false, false, "not loaded (not-found)"},
		{"stopped", "LoadState=loaded\nActiveState=inactive\nSubState=dead\nMainPID=0\nResult=success\n", true, false, true, "inactive (dead)"},
		{"failed", "LoadState=loaded\nActiveState=failed\nSubState=failed\nMainPID=0\nResult=exit-code\n", true, false, true, "failed (failed), result exit-code"},
		{"auto-restart", "LoadState=loaded\nActiveState=activating\nSubState=auto-restart\nMainPID=0\nResult=success\n", true, false, false, "activating (auto-restart)"},
		{"running", showRunning, true, true, false, "active (running), pid 4242"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"systemctl", "show"}, Result: execx.Result{Stdout: []byte(c.out)}}}}
			u, err := Show(context.Background(), fake, DefaultFactoryUnit, StateProps...)
			if err != nil {
				t.Fatal(err)
			}
			if u.Loaded() != c.loaded || u.Running() != c.running || u.Stopped() != c.stopped {
				t.Fatalf("loaded %v, running %v, stopped %v; want %v, %v, %v", u.Loaded(), u.Running(), u.Stopped(), c.loaded, c.running, c.stopped)
			}
			if got := u.State(); got != c.state {
				t.Fatalf("state = %q, want %q", got, c.state)
			}
		})
	}
}

// A systemctl that fails (none installed, no bus) is an error naming the
// unit: the state is unknown, never "not loaded".
func TestShowFailsWhenSystemctlFails(t *testing.T) {
	fake := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"systemctl", "show"},
		Result: execx.Result{Code: 1, Stderr: []byte("Failed to connect to bus")}}}}
	_, err := Show(context.Background(), fake, DefaultReviewUnit, StateProps...)
	if err == nil || !strings.Contains(err.Error(), "systemctl show magnum-review.service") {
		t.Fatalf("err = %v, want one that names the unit", err)
	}
}

// A process counts as a unit's under systemd only with both: the units'
// own MAGNUM_SUPERVISOR=systemd and systemd's INVOCATION_ID, which it sets
// for every unit it starts and no login shell carries.
func TestSupervisedNeedsTheUnitsVariableAndSystemdsInvocationID(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"both", map[string]string{"MAGNUM_SUPERVISOR": "systemd", "INVOCATION_ID": "0123abcd"}, true},
		{"no invocation id", map[string]string{"MAGNUM_SUPERVISOR": "systemd"}, false},
		{"no supervisor", map[string]string{"INVOCATION_ID": "0123abcd"}, false},
		{"another supervisor", map[string]string{"MAGNUM_SUPERVISOR": "launchd", "INVOCATION_ID": "0123abcd"}, false},
		{"none", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Supervised(func(k string) string { return c.env[k] }); got != c.want {
				t.Fatalf("Supervised = %v, want %v", got, c.want)
			}
		})
	}
}

// What only the server's admin may do, magnum names as the helper's verb
// and nothing more: one sudo line with a fixed verb and a daemon's name.
func TestAdminLineIsOnlyTheHelpersVerb(t *testing.T) {
	if got := AdminLine("stop", "review"); got != "`sudo magnum-units stop review`" {
		t.Fatalf("AdminLine = %q", got)
	}
}

// Unit names are what systemd accepts for a service and nothing that a
// command line could read as a flag or a second word.
func TestValidUnitName(t *testing.T) {
	for name, want := range map[string]bool{
		"magnum-review.service": true, "magnum-factory.service": true, "magnum@review.service": true,
		"": false, "magnum-review": false, "-p.service": false, "a b.service": false, "x.socket": false, "../x.service": false,
	} {
		if got := ValidUnitName(name); got != want {
			t.Errorf("ValidUnitName(%q) = %v, want %v", name, got, want)
		}
	}
}

// Of the unit's Environment= doctor needs two values, MAGNUM_SUPERVISOR's
// and PATH's, and Show keeps those alone: no other variable's value is read
// into the Unit. systemd quotes an assignment that holds a space, and a
// quoted one is still read as one assignment.
func TestShowKeepsOnlyTheSupervisorAndThePATHOfTheUnitsEnvironment(t *testing.T) {
	for _, c := range []struct {
		name, env, want, path string
	}{
		{"set", `PATH=/usr/bin:/bin MAGNUM_SUPERVISOR=systemd HOME=/home/alice`, "systemd", "/usr/bin:/bin"},
		{"quoted beside a value with a space", `"NOTE=a b MAGNUM_SUPERVISOR=no" MAGNUM_SUPERVISOR=systemd`, "systemd", ""},
		{"only inside another quoted value", `"NOTE=a b MAGNUM_SUPERVISOR=systemd PATH=/opt" PATH=/usr/bin`, "", "/usr/bin"},
		{"quoted itself", `"MAGNUM_SUPERVISOR=systemd" "PATH=/home/alice/my bin:/usr/bin"`, "systemd", "/home/alice/my bin:/usr/bin"},
		{"another value", `MAGNUM_SUPERVISOR=launchd`, "launchd", ""},
		{"absent", `PATH=/usr/bin`, "", "/usr/bin"},
		{"no environment", ``, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"systemctl", "show"},
				Result: execx.Result{Stdout: []byte(showRunning + "Environment=" + c.env + "\n")}}}}
			u, err := Show(context.Background(), fake, DefaultReviewUnit, OptionProps...)
			if err != nil {
				t.Fatal(err)
			}
			if u.Supervisor != c.want || u.Path != c.path {
				t.Fatalf("Supervisor, Path = %q, %q, want %q, %q", u.Supervisor, u.Path, c.want, c.path)
			}
			if got := fake.Calls[0].Args[3]; !strings.Contains(got, "Environment") {
				t.Fatalf("asked %q, want Environment among the options", got)
			}
		})
	}
}

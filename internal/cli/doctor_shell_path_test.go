package cli

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// doctorCheckNamed is doctor's check name, run on d.
func doctorCheckNamed(t *testing.T, d doctorDeps, name string) doctorCheck {
	t.Helper()
	for _, c := range doctorRun(context.Background(), d) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("doctor ran no %q check", name)
	return doctorCheck{}
}

// Doctor's shell PATH row reads both running daemons' records of their read
// of the login shell's PATH, and runs no shell of its own: a WARN while
// either read failed, naming the next try's time while the daemon tries
// again by itself, a PASS once each read gave the PATH (a retry's says so),
// a SKIP with the key off or no daemon running.
func TestDoctorWarnsWhileTheDaemonsShellPATHReadFails(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	ctx := context.Background()
	fake := d.Run.(*execx.Fake)
	d.DaemonPID = func() (int, error) { return 4242, nil }
	d.FactoryPID = func() (int, error) { return 250, nil }
	agents := storetest.OpenFile(t, d.Layout.FactoryAgentsDB())
	review := func(s engine.ShellPATH) {
		t.Helper()
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Store.SetKV(ctx, engine.KVDaemonShellPATH, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	factory := func(s engine.ShellPATH) {
		t.Helper()
		if err := recordFactoryDaemonPATH(ctx, agents, 250, launchdTestPATH, &s); err != nil {
			t.Fatal(err)
		}
	}
	const timedOut = "answered nothing in 20s, nor in 40s on a second try"
	next := time.Now().Add(7 * time.Minute)
	retried := time.Now().Add(-3 * time.Minute)

	review(engine.ShellPATH{Shell: "zsh", Failed: timedOut, Tries: 2, Retries: 1, Next: next})
	factory(engine.ShellPATH{Shell: "zsh", Count: 1})
	c := doctorCheckNamed(t, d, "shell PATH")
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "the review daemon: no PATH from zsh yet (2 tries, the next at "+inspClock(time.Now(), next)+")") ||
		!strings.Contains(c.Detail, "the factory daemon: PATH +1 directory from zsh") ||
		!strings.Contains(c.Fix, "the review daemon asks the shell again by itself at "+inspClock(time.Now(), next)) {
		t.Fatalf("the review daemon's read due again = %+v, want a WARN naming its next try", c)
	}

	review(engine.ShellPATH{Shell: "zsh", Count: 3, Retries: 2, RetriedAt: retried})
	if c := doctorCheckNamed(t, d, "shell PATH"); c.Status != doctorPass ||
		!strings.Contains(c.Detail, "the review daemon: PATH +3 directories from zsh (on a retry at "+inspClock(time.Now(), retried)+")") {
		t.Fatalf("after the review daemon's retry gave the PATH = %+v, want a PASS that says it came on a retry", c)
	}

	factory(engine.ShellPATH{Shell: "zsh", Failed: timedOut, Tries: 2, Next: next})
	if c := doctorCheckNamed(t, d, "shell PATH"); c.Status != doctorWarn || !strings.Contains(c.Detail, "the factory daemon: no PATH from zsh yet (1 try") ||
		!strings.Contains(c.Fix, "`magnum factory install --drain`") {
		t.Fatalf("the factory daemon's read due again = %+v, want a WARN naming it", c)
	}

	factory(engine.ShellPATH{Shell: "zsh", Failed: "printed no PATH"})
	if c := doctorCheckNamed(t, d, "shell PATH"); c.Status != doctorWarn || !strings.Contains(c.Detail, "the factory daemon: no PATH from zsh (printed no PATH)") ||
		!strings.Contains(c.Fix, "let `$SHELL -ilc` print your PATH") {
		t.Fatalf("a read no retry cures = %+v, want a WARN saying what to fix", c)
	}
	if n := len(fake.CallsWithPrefix("zsh", "-ilc")); n != 0 {
		t.Fatalf("doctor asked the login shell %d times, want none", n)
	}

	d.DaemonPID = func() (int, error) { return 0, nil }
	d.FactoryPID = func() (int, error) { return 0, nil }
	if c := doctorCheckNamed(t, d, "shell PATH"); c.Status != doctorSkip {
		t.Fatalf("no daemon running = %+v, want a SKIP", c)
	}
	cfg := *d.Config
	cfg.Daemon.ShellPath = false
	d.Config = &cfg
	if c := doctorCheckNamed(t, d, "shell PATH"); c.Status != doctorSkip || !strings.Contains(c.Detail, "shell_path is off") {
		t.Fatalf("the key off = %+v, want a SKIP", c)
	}
}

// A retry of the factory daemon's read of the login shell's PATH writes its
// PATH record again: doctor, which looks redis-cli up in that record (as the
// claims' flush runs it), finds it on the PATH the retry gave, where it
// failed on the start's.
func TestDoctorFindsRedisCLIOnTheFactorysPATHAfterARetry(t *testing.T) {
	st, _ := newRetryTest(t, &fakeShell{answerAt: 1, path: "/usr/bin:/opt/redis/bin:/bin"})
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Factory.Repos = redisRepos()[:1] // its env names REDIS_DB_OFFSET: its claims flush with redis-cli
	d.Config = &cfg
	fake := d.Run.(*execx.Fake)
	missing := &execx.RunError{Cmd: execx.Cmd{Name: "redis-cli"}, Err: &exec.Error{Name: "redis-cli", Err: exec.ErrNotFound}}
	found := execx.Rule{Prefix: []string{"/opt/redis/bin/redis-cli"}, Result: execx.Result{Stdout: []byte("databases\n96\n")}}
	fake.Rules = append([]execx.Rule{{Prefix: []string{"redis-cli"}, Err: missing}, found}, fake.Rules...)
	d.Executable = func(p string) bool { return p == "/opt/redis/bin/redis-cli" }
	d.FactoryPID = func() (int, error) { return os.Getpid(), nil }
	agents := storetest.OpenFile(t, d.Layout.FactoryAgentsDB())

	w := newShellPATHWatch(&engine.ShellPATH{Shell: "zsh", Failed: "answered nothing in 20s, nor in 40s on a second try", Tries: 2,
		Next: st.clock.Now().Add(time.Minute)})
	fd := &factoryDaemon{Agents: agents, Log: slog.New(slog.DiscardHandler), shell: w}
	if err := recordFactoryDaemonPATH(context.Background(), agents, os.Getpid(), st.get("PATH"), w.state()); err != nil {
		t.Fatal(err)
	}
	if c := doctorCheckNamed(t, d, "redis talkable/talkable"); c.Status != doctorFail || !strings.Contains(c.Detail, "neither doctor's nor the factory daemon's") {
		t.Fatalf("on the start's PATH = %+v, want a FAIL: the claims cannot flush", c)
	}
	fd.shellPATHRetry(context.Background())
	if c := doctorCheckNamed(t, d, "redis talkable/talkable"); c.Status != doctorPass || !strings.Contains(c.Detail, "PATH finds at /opt/redis/bin/redis-cli") ||
		strings.Contains(c.Detail, "recorded no PATH") {
		t.Fatalf("after the retry gave the PATH = %+v, want a PASS on the PATH the daemon recorded", c)
	}
}

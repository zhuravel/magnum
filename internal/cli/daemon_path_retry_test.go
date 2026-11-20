package cli

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// fakeShell is a login shell that answers nothing in time (the runner's
// timeout) until its answerAt-th ask, from which it prints path; 0 never
// answers. It counts the asks.
type fakeShell struct {
	mu       sync.Mutex
	asks     int
	answerAt int
	path     string
}

// runner is the fake as daemonSys's runner: only `$SHELL -ilc` has a rule.
func (f *fakeShell) runner() *execx.Fake {
	return &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"zsh", "-ilc"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.asks++
		if f.answerAt == 0 || f.asks < f.answerAt {
			return execx.Result{Code: -1}, &execx.RunError{Cmd: c, Err: context.DeadlineExceeded}
		}
		return execx.Result{Stdout: []byte(f.path + "\n")}, nil
	}}}}
}

func (f *fakeShell) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asks
}

// newRetryTest is a daemon's start against fakeShell f, whose waits
// between reads are taken at once and moved on the test's clock: slept are
// the waits.
func newRetryTest(t *testing.T, f *fakeShell) (st *shellPATHTest, slept *[]time.Duration) {
	t.Helper()
	st = newShellPATHTest(t, "")
	st.env["SHELL"] = "zsh"
	daemonSys.Runner = f.runner()
	slept = new([]time.Duration)
	daemonSys.Sleep = func(ctx context.Context, d time.Duration) error {
		*slept = append(*slept, d)
		st.clock.Add(d)
		return ctx.Err()
	}
	return st, slept
}

// A read of the login shell's PATH that answered nothing in either wait at
// the daemon's start (a busy disk at a logout: launchd's PATH lacked
// redis-cli for three hours) is read again while the daemon runs, a minute
// on, with the same asks and merge: the PATH it gives joins the daemon's,
// and the state it reached says it came on a retry.
func TestATimedOutShellPATHIsReadAgainWhileTheDaemonRuns(t *testing.T) {
	shell := &fakeShell{answerAt: 3, path: "/usr/bin:/Users/Shared/DBngin/redis/7.4.9_arm/bin:/bin"}
	st, slept := newRetryTest(t, shell)
	start := st.clock.Now()
	_, eo := daemonEngineEnv(t.Context(), st.cfg, engine.Options{})
	if s := eo.ShellPATH; s == nil || !s.Retrying() || !s.Next.Equal(start.Add(time.Minute)) || eo.ShellPATHRetry == nil {
		t.Fatalf("the start's read = %+v, retry set %v; want a failed read whose next try is a minute on, and a retry", s, eo.ShellPATHRetry != nil)
	}
	if st.get("PATH") != launchdTestPATH || shell.count() != 2 {
		t.Fatalf("after the start: PATH %s, %d asks; want launchd's PATH after two asks", st.get("PATH"), shell.count())
	}
	var got []engine.ShellPATH
	eo.ShellPATHRetry(t.Context(), func(_ context.Context, s engine.ShellPATH) { got = append(got, s) })
	if want := launchdTestPATH + ":/Users/Shared/DBngin/redis/7.4.9_arm/bin"; st.get("PATH") != want {
		t.Fatalf("PATH after the retry = %s\nwant %s", st.get("PATH"), want)
	}
	if len(got) != 1 || got[0].Failed != "" || got[0].Count != 1 || got[0].Retries != 1 || got[0].Retrying() ||
		!got[0].RetriedAt.Equal(start.Add(time.Minute)) {
		t.Fatalf("the retry recorded %+v, want one state: 1 directory on the first retry, at its end", got)
	}
	if !slices.Equal(*slept, []time.Duration{time.Minute}) || shell.count() != 3 {
		t.Fatalf("waits %v, %d asks; want one wait of a minute and one ask more", *slept, shell.count())
	}
	if msg := got[0].Message(); msg != "PATH from zsh: 1 directory added on a retry" {
		t.Fatalf("the retry's message = %q", msg)
	}
}

// The retries back off: 1 minute after the start's read, then 2, 4, 8 and 16,
// then every 30 minutes, each state recorded in order with its next try;
// they stop with the daemon's context, at once in a wait, and a shell that
// hangs as the daemon stops is killed with its process group, nothing
// recorded after.
func TestTheShellPATHRetryBacksOffAndStopsWithTheDaemon(t *testing.T) {
	shell := &fakeShell{}
	st, slept := newRetryTest(t, shell)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sleep := daemonSys.Sleep
	daemonSys.Sleep = func(ctx context.Context, d time.Duration) error {
		if len(*slept) == 7 { // the daemon stops in its eighth wait
			cancel()
		}
		return sleep(ctx, d)
	}
	_, eo := daemonEngineEnv(ctx, st.cfg, engine.Options{})
	var got []engine.ShellPATH
	var at []time.Time
	eo.ShellPATHRetry(ctx, func(_ context.Context, s engine.ShellPATH) { got, at = append(got, s), append(at, st.clock.Now()) })
	m := time.Minute
	if want := []time.Duration{m, 2 * m, 4 * m, 8 * m, 16 * m, 30 * m, 30 * m, 30 * m}; !slices.Equal(*slept, want) {
		t.Fatalf("waits %v\nwant  %v", *slept, want)
	}
	if len(got) != 7 || shell.count() != 2+7*2 {
		t.Fatalf("%d states after %d asks, want 7 tries of two asks each after the start's two", len(got), shell.count())
	}
	for i, s := range got {
		if s.Retries != i+1 || !s.Retrying() || !s.Next.Equal(at[i].Add((*slept)[i+1])) {
			t.Fatalf("state %d = %+v, want try %d and its next wait %s on", i, s, i+1, (*slept)[i+1])
		}
	}

	hung := newShellPATHTest(t, "")
	pidFile := filepath.Join(t.TempDir(), "pid")
	if err := os.WriteFile(hung.get("SHELL"), []byte("#!/bin/sh\necho $$ > '"+pidFile+"'\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shellPATHTimeout = 5 * time.Second
	daemonSys.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	w := newShellPATHWatch(&engine.ShellPATH{Shell: "zsh", Failed: "answered nothing in 5s, nor in 10s on a second try", Tries: 2,
		Next: hung.clock.Now()})
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	var recorded atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.run(ctx, func(context.Context, engine.ShellPATH) { recorded.Add(1) })
	}()
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the retry never asked the shell")
		}
		b, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	cancel()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("the retry outlived the daemon's context")
	}
	if n := recorded.Load(); n != 0 {
		t.Fatalf("%d states recorded after the daemon stopped, want none", n)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the hung shell (pid %d) still runs after the daemon stopped: %v", pid, err)
	}
}

// A retry's PATH is the daemon's own: a command the daemon starts after it
// finds a tool only the shell's PATH names, which one started before did
// not (exec.Command looks the program up on the process's PATH at each
// start).
func TestARetriedShellPATHReachesCommandsStartedAfterIt(t *testing.T) {
	shell := &fakeShell{answerAt: 3}
	st, _ := newRetryTest(t, shell)
	tools := t.TempDir()
	if err := os.WriteFile(filepath.Join(tools, "magnum-shell-path-tool"), []byte("#!/bin/sh\necho found\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("SHELL", "zsh") // the fake's, never yours
	shell.path = "/usr/bin:" + tools + ":/bin"
	// The process's own environment, put back when the test ends: the
	// retry runs on the test's goroutine here.
	daemonSys.Getenv = os.Getenv
	daemonSys.Setenv = func(k, v string) error { t.Setenv(k, v); return nil }
	tool := func() (execx.Result, error) {
		return (&execx.Real{}).Run(t.Context(), execx.Cmd{Name: "magnum-shell-path-tool", Timeout: 10 * time.Second})
	}
	_, eo := daemonEngineEnv(t.Context(), st.cfg, engine.Options{})
	if _, err := tool(); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("a command before the retry = %v, want the tool not found", err)
	}
	eo.ShellPATHRetry(t.Context(), func(context.Context, engine.ShellPATH) {})
	if res, err := tool(); err != nil || strings.TrimSpace(string(res.Stdout)) != "found" {
		t.Fatalf("a command after the retry = %q, %v; want the tool found on the PATH the retry set", res.Stdout, err)
	}
}

// Only a shell that answered nothing in time is read again: one that printed
// no PATH or exited would answer the same, so the daemon keeps launchd's
// PATH, names no next try and starts no retry; a retry whose read fails so
// is the last.
func TestAShellThatPrintsNoPATHIsNotRetried(t *testing.T) {
	for _, tc := range []struct {
		rule   execx.Rule
		failed string
	}{
		{execx.Rule{Prefix: []string{"zsh", "-ilc"}, Result: execx.Result{Stdout: []byte("Welcome back, alice\n")}}, "printed no PATH"},
		{execx.Rule{Prefix: []string{"zsh", "-ilc"}, Result: execx.Result{Code: 3}}, "exited with status 3"},
	} {
		st, slept := newRetryTest(t, &fakeShell{})
		fake := &execx.Fake{Rules: []execx.Rule{tc.rule}}
		daemonSys.Runner = fake
		_, eo := daemonEngineEnv(t.Context(), st.cfg, engine.Options{})
		if s := eo.ShellPATH; s == nil || s.Failed != tc.failed || s.Retrying() || eo.ShellPATHRetry != nil {
			t.Fatalf("%s: the start's read = %+v, retry set %v; want no next try and no retry", tc.failed, s, eo.ShellPATHRetry != nil)
		}
		newShellPATHWatch(eo.ShellPATH).run(t.Context(), func(context.Context, engine.ShellPATH) { t.Errorf("%s: a state recorded", tc.failed) })
		if n := len(fake.Calls); n != 1 || len(*slept) != 0 {
			t.Fatalf("%s: %d asks, waits %v; want the start's one ask alone", tc.failed, n, *slept)
		}

		// A retry that meets it ends there.
		daemonSys.Runner = (&fakeShell{}).runner()
		w := newShellPATHWatch(&engine.ShellPATH{Shell: "zsh", Failed: "answered nothing in 20s, nor in 40s on a second try", Next: st.clock.Now()})
		w.sys.Runner = fake
		var got []engine.ShellPATH
		w.run(t.Context(), func(_ context.Context, s engine.ShellPATH) { got = append(got, s) })
		if len(got) != 1 || got[0].Failed != tc.failed || got[0].Retrying() || got[0].Retries != 1 || len(fake.Calls) != 2 {
			t.Fatalf("%s: a retry that met it recorded %+v after %d asks, want its state, no next try, and no ask more", tc.failed, got, len(fake.Calls))
		}
		if st.get("PATH") != launchdTestPATH {
			t.Fatalf("%s: PATH changed: %s", tc.failed, st.get("PATH"))
		}
	}
}

// Both daemons read the login shell's PATH again the same way
// (shellPATHWatch.run): the review daemon's engine gets the retry with the
// start's read, and the factory daemon's engine gets it in its deps, with
// the words a claim waits on meanwhile; each one's retry sets the PATH in
// its process and writes its own record again (the factory's PATH record,
// which doctor looks redis-cli up in, and its one log line).
func TestTheFactoryAndTheReviewDaemonShareTheShellPATHRetry(t *testing.T) {
	const dbngin = "/Users/Shared/DBngin/redis/7.4.9_arm/bin"
	review := &fakeShell{answerAt: 3, path: "/usr/bin:" + dbngin + ":/bin"}
	st, _ := newRetryTest(t, review)
	_, eo := daemonEngineEnv(t.Context(), st.cfg, engine.Options{})
	if eo.ShellPATHRetry == nil {
		t.Fatal("the review daemon's engine has no retry of the login shell's PATH")
	}
	eo.ShellPATHRetry(t.Context(), func(context.Context, engine.ShellPATH) {})
	if want := launchdTestPATH + ":" + dbngin; st.get("PATH") != want {
		t.Fatalf("the review daemon's PATH after its retry = %s, want %s", st.get("PATH"), want)
	}

	st, _ = newRetryTest(t, &fakeShell{answerAt: 3, path: "/usr/bin:" + dbngin + ":/bin"})
	c := &Context{Version: "test", Layout: paths.Layout{Home: t.TempDir()}, Config: st.cfg, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	storetest.Seed(t, c.Layout.FactoryAgentsDB())
	registrytest.Seed(t, c.Layout.FactoryDB())
	d, err := startFactoryDaemon(t.Context(), c, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not start: %v", err)
	}
	defer d.Close()
	next := st.clock.Now().Add(time.Minute)
	if rec, ok := readFactoryDaemonPATH(t.Context(), c.Layout.FactoryAgentsDB()); !ok || rec.Path != launchdTestPATH || rec.Shell == nil ||
		!rec.Shell.Retrying() || !rec.Shell.Next.Equal(next) {
		t.Fatalf("the factory daemon's record at its start = %+v (%v), want launchd's PATH and a read due a minute on", rec, ok)
	}
	if d.deps.ShellPATHRetry == nil || d.deps.ShellPATHPending == nil {
		t.Fatal("the factory daemon's engine has no retry of the login shell's PATH")
	}
	if got, want := d.deps.ShellPATHPending(), "no PATH from zsh yet (1 try, the next at "+inspClock(st.clock.Now(), next)+")"; got != want {
		t.Fatalf("a claim waits on %q, want %q", got, want)
	}
	d.deps.ShellPATHRetry(t.Context())
	want := launchdTestPATH + ":" + dbngin
	if st.get("PATH") != want {
		t.Fatalf("the factory daemon's PATH after its retry = %s, want %s", st.get("PATH"), want)
	}
	rec, ok := readFactoryDaemonPATH(t.Context(), c.Layout.FactoryAgentsDB())
	if !ok || rec.Path != want || rec.Shell == nil || rec.Shell.Failed != "" || rec.Shell.Retries != 1 || rec.Shell.Count != 1 {
		t.Fatalf("the factory daemon's record after its retry = %+v (%v), want the new PATH and the retry's read", rec, ok)
	}
	if p := d.deps.ShellPATHPending(); p != "" {
		t.Fatalf("a claim still waits on %q after the retry gave the PATH", p)
	}
	log, err := os.ReadFile(c.Layout.FactoryLog())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(log), "PATH from zsh: 1 directory added on a retry") != 1 || strings.Contains(string(log), "DBngin") {
		t.Fatalf("factory.log does not say once that a retry gave the PATH, or names a directory:\n%s", log)
	}
}

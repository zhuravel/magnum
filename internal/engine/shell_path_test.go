package engine

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// The daemon's start records what it took from the login shell's PATH
// ([daemon] shell_path): one info event that names the count, never a
// directory, and the count in kv for `magnum status`; a shell that gave no
// PATH a warn event; with the key off an earlier start's row goes.
func TestTheDaemonRecordsItsShellPATHAtStartup(t *testing.T) {
	h := newHarness(t)
	h.e.shellPATH = &ShellPATH{Shell: "zsh", Added: []string{"/opt/dbngin/mysql-8.0/bin", "/opt/dbngin/redis-7.2/bin"}, Count: 2}
	h.startup()
	evs := h.events("daemon.shell_path")
	if len(evs) != 1 || evs[0].Level != "info" || evs[0].Message != "PATH from zsh: 2 directories added" {
		t.Fatalf("events = %+v", evs)
	}
	got, ok := ReadShellPATH(h.ctx, h.st)
	if !ok || got.Shell != "zsh" || got.Count != 2 || got.Failed != "" || got.Added != nil {
		t.Fatalf("ReadShellPATH = %+v, %v", got, ok)
	}
	if v, _, _ := h.st.GetKV(h.ctx, KVDaemonShellPATH); strings.Contains(v, "dbngin") {
		t.Fatalf("the kv row names a directory: %s", v)
	}

	h.e.shellPATH = &ShellPATH{Shell: "zsh", Failed: "answered nothing in 20s"}
	h.startup()
	evs = h.events("daemon.shell_path")
	if len(evs) != 2 || evs[1].Level != "warn" || evs[1].Message != "the login shell (zsh) answered nothing in 20s. The launchd PATH stays" {
		t.Fatalf("events after a failed shell = %+v", evs)
	}
	if got, ok := ReadShellPATH(h.ctx, h.st); !ok || got.Failed != "answered nothing in 20s" || got.Count != 0 {
		t.Fatalf("ReadShellPATH after a failed shell = %+v, %v", got, ok)
	}

	h.e.shellPATH = nil
	h.startup()
	if _, ok := ReadShellPATH(h.ctx, h.st); ok {
		t.Fatal("the key off kept the earlier start's row")
	}
	if evs := h.events("daemon.shell_path"); len(evs) != 2 {
		t.Fatalf("the key off recorded an event: %+v", evs)
	}
}

// A read of the login shell's PATH that timed out at the start is read
// again while the daemon runs (Options.ShellPATHRetry): the engine starts
// the retry after the start's row and its one warn event, and each state a
// retry reaches takes the same row, in order. Failed tries write no event,
// three of them neither; the PATH a retry gives writes one info event.
func TestThreeFailedShellPATHRetriesAddNoEvent(t *testing.T) {
	h := newHarness(t)
	const failed = "answered nothing in 20s, nor in 40s on a second try"
	next := h.clock.Now().Add(time.Minute)
	h.e.shellPATH = &ShellPATH{Shell: "zsh", Failed: failed, Tries: 2, Next: next}
	tried, proceed, gave := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h.e.shellRetry = func(ctx context.Context, record func(context.Context, ShellPATH)) {
		defer close(gave)
		for i := 1; i <= 3; i++ {
			record(ctx, ShellPATH{Shell: "zsh", Failed: failed, Tries: 2, Retries: i, Next: next.Add(time.Duration(1<<i) * time.Minute)})
		}
		close(tried)
		select {
		case <-proceed:
		case <-ctx.Done():
			return
		}
		record(ctx, ShellPATH{Shell: "zsh", Added: []string{"/opt/dbngin/redis-7.2/bin"}, Count: 1, Tries: 1, Retries: 4,
			RetriedAt: next.Add(15 * time.Minute)})
	}
	h.startup()
	<-tried
	evs := h.events("daemon.shell_path")
	if len(evs) != 1 || evs[0].Level != "warn" || !strings.HasSuffix(evs[0].Message, "The launchd PATH stays; the daemon asks again at "+
		next.Local().Format("15:04")) {
		t.Fatalf("events after three failed retries = %+v, want the start's one warn, naming the next try", evs)
	}
	if got, ok := ReadShellPATH(h.ctx, h.st); !ok || got.Retries != 3 || !got.Next.Equal(next.Add(8*time.Minute)) || got.Failed != failed {
		t.Fatalf("ReadShellPATH after three failed retries = %+v, %v, want the third retry's state", got, ok)
	}
	close(proceed)
	<-gave
	evs = h.events("daemon.shell_path")
	if len(evs) != 2 || evs[1].Level != "info" || evs[1].Message != "PATH from zsh: 1 directory added on a retry" {
		t.Fatalf("events after the retry that gave the PATH = %+v, want one info event more", evs)
	}
	got, ok := ReadShellPATH(h.ctx, h.st)
	if !ok || got.Failed != "" || got.Count != 1 || got.Retries != 4 || got.Retrying() || !got.RetriedAt.Equal(next.Add(15*time.Minute)) {
		t.Fatalf("ReadShellPATH after the retry that gave the PATH = %+v, %v", got, ok)
	}
	if v, _, _ := h.st.GetKV(h.ctx, KVDaemonShellPATH); strings.Contains(v, "dbngin") {
		t.Fatalf("the kv row names a directory: %s", v)
	}
}

// The retry stops with the daemon: Run's stop ends its context and waits
// for it, so none outlives the daemon, and a --once run starts none. A read
// that failed in a way no retry cures (no next try), or gave the PATH,
// starts none either.
func TestTheShellPATHRetryEndsWithTheDaemon(t *testing.T) {
	h := newHarness(t)
	next := h.clock.Now().Add(time.Minute)
	started, ended := make(chan struct{}), make(chan struct{})
	retry := func(ctx context.Context, _ func(context.Context, ShellPATH)) {
		close(started)
		<-ctx.Done()
		close(ended)
	}
	ctx, cancel := context.WithCancel(h.ctx)
	done := h.goRun(ctx, Options{NoSignals: true, ShellPATHRetry: retry,
		ShellPATH: &ShellPATH{Shell: "zsh", Failed: "answered nothing in 20s, nor in 40s on a second try", Tries: 2, Next: next}})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon never started the retry")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(shutdownWait + 10*time.Second):
		t.Fatal("Run did not stop")
	}
	select {
	case <-ended:
	default:
		t.Fatal("Run returned while the retry of the login shell's PATH still ran")
	}

	for _, opts := range []Options{
		{Once: true, ShellPATH: &ShellPATH{Shell: "zsh", Failed: "answered nothing in 20s", Next: next}},
		{ShellPATH: &ShellPATH{Shell: "zsh", Failed: "printed no PATH"}},
		{ShellPATH: &ShellPATH{Shell: "zsh", Count: 2}},
	} {
		h := newHarness(t)
		h.e.once, h.e.shellPATH = opts.Once, opts.ShellPATH
		h.e.shellRetry = func(context.Context, func(context.Context, ShellPATH)) {
			t.Errorf("a retry started for %+v", *opts.ShellPATH)
		}
		h.startup()
		h.e.stopShellPATHRetry()
		h.e.shellWG.Wait()
	}
}

// A daemon's stop waits for the retry of the login shell's PATH in flight
// (shutdownWait bounds it), so a shell the retry asked is ended before the
// process is: Run, stopped while the retry's shell hangs, returns only once
// it ended. The stop's wait (waitShellPATHRetry) tells a seam as it begins
// to wait and another once the wait ended, so the row needs no time: a stop
// that never waits tells neither and Run returns first, with the shell still
// held, and a wait cut from between the two signals tells the second while
// the shell is still held.
func TestRunReturnsOnlyOnceTheShellPATHRetryInFlightEnds(t *testing.T) {
	h := newHarness(t)
	gate, started, waiting := make(chan struct{}), make(chan struct{}), make(chan struct{})
	waited := make(chan bool, 1)
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release) // before the harness's cleanup, which waits for the retry and the run
	h.e.shellWaiting = func() { close(waiting) }
	h.e.shellWaited = func() { // whether the shell's gate was open when the wait ended
		select {
		case <-gate:
			waited <- true
		default:
			waited <- false
		}
	}
	retry := func(ctx context.Context, _ func(context.Context, ShellPATH)) {
		close(started)
		<-ctx.Done()
		<-gate // the shell asked when the stop came ends only when the gate opens
	}
	ctx, stop := context.WithCancel(h.ctx)
	defer stop()
	done := h.goRun(ctx, Options{NoSignals: true, ShellPATHRetry: retry,
		ShellPATH: &ShellPATH{Shell: "zsh", Failed: "answered nothing in 20s, nor in 40s on a second try", Tries: 2,
			Next: h.clock.Now().Add(time.Minute)}})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon never started the retry of the login shell's PATH")
	}
	stop() // the daemon stops while the retry's shell hangs
	select {
	case err := <-done:
		t.Fatalf("Run returned (%v) while the retry of the login shell's PATH was in flight, its stop never waiting for it", err)
	case <-waiting:
	case <-time.After(shutdownWait + 10*time.Second):
		t.Fatal("the stop never began to wait for the retry of the login shell's PATH, nor did Run return")
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned (%v) while the stop waited for the retry of the login shell's PATH", err)
	default:
	}
	release()
	select {
	case open := <-waited:
		if !open {
			t.Fatal("the stop's wait for the retry of the login shell's PATH ended while its shell was still held")
		}
	case <-time.After(shutdownWait + 10*time.Second):
		t.Fatal("the stop's wait for the retry of the login shell's PATH never ended once the retry did")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(shutdownWait + 10*time.Second):
		t.Fatal("Run did not return once the retry of the login shell's PATH ended")
	}
}

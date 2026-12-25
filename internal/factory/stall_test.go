package factory

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
)

// stallRig is the watchdog's seams for a test: its own clock, which only
// the test moves, and its looks, which the test asks for one at a time.
type stallRig struct {
	mu    sync.Mutex
	now   time.Time
	looks chan chan struct{}
}

func newStallRig() *stallRig {
	return &stallRig{now: time.Date(2026, 12, 4, 5, 37, 0, 0, time.UTC), looks: make(chan chan struct{})}
}

func (r *stallRig) Now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *stallRig) add(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *stallRig) wait(ctx context.Context, _ time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case done := <-r.looks:
		defer close(done)
		return nil
	}
}

// look has the watchdog look once; the look runs right after its wait
// answered, on the watchdog's goroutine.
func (r *stallRig) look(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	select {
	case r.looks <- done:
	case <-time.After(10 * time.Second):
		t.Fatal("the watchdog never waited for its next look")
	}
	<-done
}

// stalledToasts are the toasts th showed whose title says a stall.
func stalledToasts(th *toastHerdr) []shownToast {
	th.mu.Lock()
	defer th.mu.Unlock()
	var out []shownToast
	for _, s := range th.toasts {
		if strings.Contains(s.Title, "stalled") {
			out = append(out, s)
		}
	}
	return out
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
	}
}

// TestTheFactoryWatchdogToastsOnceWhileATickIsStuck: the factory's tick
// blocks in a stage (as in an open() of a copy on a volume macOS has not
// let this build into). The tick wrote tick.json as it began; the watchdog,
// on a goroutine of its own, toasts once with the cause's words and logs a
// WARN, says nothing more while the stall lasts, and logs the recovery.
func TestTheFactoryWatchdogToastsOnceWhileATickIsStuck(t *testing.T) {
	rig := newStallRig()
	log := &syncBuffer{}
	th := &toastHerdr{}
	h := newHarness(t, func(d *Deps) {
		d.Notifier = &notify.Notifier{Herdr: th, Enabled: true}
		d.Stall = stall.Seams{Now: rig.Now, Wait: rig.wait, Volumes: func() []string { return []string{"/Volumes/Work"} }}
		d.Log = slog.New(slog.NewTextHandler(io.MultiWriter(log, tlogWriter{t}), &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	h.task("PR-12390", registry.TaskActive, "investigate")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.stage(config.FactoryStageAgents, func(ctx context.Context, _ registry.Task, _ config.FactoryStage) (bool, error) {
		once.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
		}
		return false, nil
	})
	sigs := h.captureSignals()
	done := make(chan error, 1)
	go func() { done <- h.e.Run(h.ctx) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first tick never reached the task's stage")
	}

	rec, ok, err := ReadTick(h.layout)
	if err != nil || !ok || rec.PID != os.Getpid() || !rec.At.Equal(t0) || !rec.Ended.IsZero() {
		t.Fatalf("tick.json = %+v, %v, %v; want this pid's tick at %s, written as the tick began and not ended", rec, ok, err, t0)
	}

	rig.add(4 * time.Minute)
	rig.look(t)
	if n := len(stalledToasts(th)); n != 0 {
		t.Fatalf("%d stall toasts 4 minutes into a tick, want none", n)
	}
	rig.add(time.Minute)
	rig.look(t)
	eventually(t, "a toast for the stuck loop", func() bool { return len(stalledToasts(th)) == 1 })
	toast := stalledToasts(th)[0]
	for _, want := range []string{"the factory daemon has not ticked in 5 minutes",
		"macOS may be waiting for you to allow magnum access to /Volumes/Work"} {
		if !strings.Contains(toast.Body, want) {
			t.Fatalf("toast %q lacks %q", toast.Body, want)
		}
	}
	if !strings.Contains(log.String(), "level=WARN") {
		t.Fatalf("no WARN for the stall in the log:\n%s", log)
	}
	for range 5 {
		rig.add(10 * time.Minute)
		rig.look(t)
	}
	rig.look(t)
	if n := len(stalledToasts(th)); n != 1 {
		t.Fatalf("%d stall toasts for one stall, want 1", n)
	}

	close(release)
	eventually(t, "the loop's recovery in the log", func() bool {
		rig.look(t)
		return strings.Contains(log.String(), "stalled for 55m0s and has recovered")
	})
	// The tick that ended says so: `factory install` waits for that.
	eventually(t, "the tick's end in tick.json", func() bool {
		rec, ok, err := ReadTick(h.layout)
		return err == nil && ok && rec.PID == os.Getpid() && !rec.Ended.IsZero() && !rec.Ended.Before(rec.At)
	})
	(<-sigs) <- syscall.SIGTERM
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
	if n := len(stalledToasts(th)); n != 1 {
		t.Fatalf("%d stall toasts in all, want 1", n)
	}
}

// The stall's message to the phone is checked and on magnum's record, as any
// other alert's; one the phone heard of lately is not sent again.
func TestTheFactorysStallMessageIsRecorded(t *testing.T) {
	prog := filepath.Join(t.TempDir(), "phone-push")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		heard map[string][]time.Time
		want  []string
	}{
		"new":  {nil, []string{"factory_not_ticking daemon:factory 1 refused false", "factory_not_ticking daemon:factory 2 accepted false"}},
		"told": {map[string][]time.Time{"daemon:factory": {t0}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			tries := 0
			run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{prog}, Fn: func(execx.Cmd) (execx.Result, error) {
				if tries++; tries == 1 {
					return execx.Result{}, &execx.ExitError{Code: 1}
				}
				return execx.Result{}, nil
			}}}}
			var got []string
			h := newHarness(t, func(d *Deps) {
				d.Notifier = &notify.Notifier{Herdr: &toastHerdr{}, Enabled: true, Runner: run, UrgentPush: prog, Sleep: func(context.Context, time.Duration) error { return nil }}
				d.Phone = PhoneRecord{Heard: func(context.Context, time.Time) (map[string][]time.Time, error) { return c.heard, nil },
					Tried: func(_ context.Context, _ time.Time, ts []store.PhoneTry, gaveUp bool) error {
						for _, x := range ts {
							got = append(got, fmt.Sprint(x.Alert, " ", x.Key, " ", x.Try, " ", x.Result, " ", gaveUp))
						}
						return nil
					}}
			})
			h.e.loopStalled(h.ctx, 5*time.Minute)
			h.e.stallWG.Wait()
			if !slices.Equal(got, c.want) {
				t.Errorf("recorded %q, want %q", got, c.want)
			}
		})
	}
}

// tlogWriter sends a log line to the test's log.
type tlogWriter struct{ t *testing.T }

func (w tlogWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

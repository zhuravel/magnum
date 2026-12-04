package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/store"
)

// workVolume is a volumes seam that names /Volumes/Work for any path, and
// records the paths it was asked about.
func workVolume(asked *[]string) func([]string) []string {
	return func(ps []string) []string {
		*asked = append(*asked, ps...)
		return []string{"/Volumes/Work"}
	}
}

// TestStatusSaysTheReviewDaemonStoppedTicking is this morning's status,
// loud: a review daemon that runs with its last tick 1h51m old gets an
// alert on its line, with how long, since when and the cause macOS may be
// behind; one that ticked 2 minutes ago gets none.
func TestStatusSaysTheReviewDaemonStoppedTicking(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	since := now.Add(-(time.Hour + 51*time.Minute))
	if err := st.SetKV(ctx, store.KVDaemonLastTick, store.FormatTime(since)); err != nil {
		t.Fatal(err)
	}
	var asked []string
	d.Volumes = workVolume(&asked)
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	statusRender(&b, r)
	line, _, _ := strings.Cut(b.String(), "\n") // the review daemon's line, its pause in the fixture before the stall
	want := " · stalled: the review daemon has not ticked in 1 hour 51 minutes (since " + inspClock(now, since) +
		"); macOS may be waiting for you to allow magnum access to /Volumes/Work: look for a prompt, or System Settings > Privacy & Security > Files and Folders"
	if !strings.HasPrefix(line, "review   running · pid 4242 · ") || !strings.HasSuffix(line, want) {
		t.Fatalf("the review daemon's line lacks the alert\n%s\nin:\n%s", want, b.String())
	}
	if len(asked) == 0 || !slices.Equal(asked, d.Config.ReviewWorkPaths()) {
		t.Fatalf("volumes asked for %v, want the review daemon's work paths %v", asked, d.Config.ReviewWorkPaths())
	}
	js, err := json.Marshal(r.Daemons[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `"stall":{"since":"`) || !strings.Contains(string(js), `"volumes":["/Volumes/Work"]`) {
		t.Fatalf("--json's review daemon = %s, want its stall", js)
	}

	if err := st.SetKV(ctx, store.KVDaemonLastTick, store.FormatTime(now.Add(-2*time.Minute))); err != nil {
		t.Fatal(err)
	}
	r, err = statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b.Reset()
	statusRender(&b, r)
	if strings.Contains(b.String(), "stalled") || r.Daemons[0].Stall != nil {
		t.Fatalf("a daemon that ticked 2 minutes ago reads as stalled:\n%s", b.String())
	}
}

// The threshold is three ticks, never under five minutes: with a poll of
// 4 minutes, 11 minutes without a tick is not a stall yet, 13 is.
func TestStatusTakesTheStallThresholdFromThePollInterval(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	cfg := *d.Config
	cfg.Daemon.PollInterval.Duration = 4 * time.Minute
	d.Config = &cfg
	var asked []string
	d.Volumes = workVolume(&asked)
	for _, c := range []struct {
		age     time.Duration
		stalled bool
	}{{11 * time.Minute, false}, {13 * time.Minute, true}} {
		if err := st.SetKV(ctx, store.KVDaemonLastTick, store.FormatTime(now.Add(-c.age))); err != nil {
			t.Fatal(err)
		}
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Daemons[0].Stall != nil; got != c.stalled {
			t.Fatalf("last tick %s ago: stalled %v, want %v", c.age, got, c.stalled)
		}
	}
}

// A daemon that has not ticked since its start is measured from its
// start: a restart 2 minutes ago is no stall, whatever the old daemon's
// last tick says; one that is not running has no stall.
func TestStatusMeasuresANewDaemonFromItsStart(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	for k, v := range map[string]string{
		store.KVDaemonLastTick:  store.FormatTime(now.Add(-3 * time.Hour)),
		store.KVDaemonStartedAt: store.FormatTime(now.Add(-2 * time.Minute)),
	} {
		if err := st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	var asked []string
	d.Volumes = workVolume(&asked)
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Daemons[0].Stall != nil {
		t.Fatalf("a daemon started 2 minutes ago reads as stalled: %+v", r.Daemons[0].Stall)
	}
	if err := st.SetKV(ctx, store.KVDaemonStartedAt, store.FormatTime(now.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	d.DaemonPID = func() (int, error) { return 0, nil }
	r, err = statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Daemons[0].Stall != nil {
		t.Fatalf("a daemon that does not run reads as stalled: %+v", r.Daemons[0].Stall)
	}
}

// The factory daemon's line says its stall the same way, from tick.json
// (this pid's) and its pidfile's time; a tick.json no daemon of this build
// wrote judges nothing.
func TestStatusSaysTheFactoryDaemonStoppedTicking(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	if err := st.SetKV(ctx, store.KVDaemonLastTick, store.FormatTime(now.Add(-time.Minute))); err != nil { // the review daemon ticks
		t.Fatal(err)
	}
	cfg := *d.Config
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", Copies: "/Volumes/Work/shop.factory{n}", MainClone: "/Volumes/Work/shop"}}
	d.Config = &cfg
	l := d.Layout
	if err := os.MkdirAll(filepath.Dir(l.FactoryPid()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.FactoryPid(), []byte("250\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	started := now.Add(-3 * time.Hour)
	if err := os.Chtimes(l.FactoryPid(), started, started); err != nil {
		t.Fatal(err)
	}
	d.Factory = func(context.Context) (daemonControl, bool) {
		return daemonControl{Name: daemonFactory, Running: true, PID: 250}, true
	}
	var asked []string
	d.Volumes = workVolume(&asked)

	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Daemons) != 2 || r.Daemons[1].Stall != nil {
		t.Fatalf("a factory daemon with no tick.json reads as stalled: %+v", r.Daemons)
	}

	last := now.Add(-2 * time.Hour)
	if err := os.MkdirAll(filepath.Dir(l.FactoryTick()), 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(factory.TickRecord{PID: 250, At: last})
	if err := os.WriteFile(l.FactoryTick(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	asked = nil
	r, err = statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	statusRender(&out, r)
	want := "factory  running · pid 250 · stalled: the factory daemon has not ticked in 2 hours (since " + inspClock(now, last) +
		"); macOS may be waiting for you to allow magnum access to /Volumes/Work"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("status lacks\n%s\nin:\n%s", want, out.String())
	}
	if !slices.Equal(asked, d.Config.FactoryWorkPaths()) {
		t.Fatalf("volumes asked for %v, want the factory's work paths %v", asked, d.Config.FactoryWorkPaths())
	}

	// Another pid's tick: the running daemon is measured from its start.
	b, _ = json.Marshal(factory.TickRecord{PID: 251, At: now.Add(-time.Minute)})
	if err := os.WriteFile(l.FactoryTick(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s := r.Daemons[1].Stall; s == nil || !s.Since.Equal(started) {
		t.Fatalf("stall %+v, want one since the daemon's start %s", s, started)
	}
}

// `magnum factory status` prints the same daemon lines, the factory's
// stall with them.
func TestFactoryStatusSaysAStalledFactoryDaemon(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	l := dt.ctx.Layout
	writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
	last := time.Now().Add(-2 * time.Hour)
	b, _ := json.Marshal(factory.TickRecord{PID: 250, At: last})
	if err := os.MkdirAll(filepath.Dir(l.FactoryTick()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.FactoryTick(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.FactoryPid(), []byte("250"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(l.FactoryPid(), last.Add(-time.Hour), last.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	var asked [][]string
	onWork(t, dt, &asked)
	if code := dt.run("factory", "status"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "factory  running · pid 250 · stalled: the factory daemon has not ticked in 2 hours (since "+
		inspClock(time.Now(), last)+"); macOS may be waiting for you to allow magnum access to /Volumes/Work")
}

// TestStatusCountsTheEndOfAStuckTick: a tick that was stuck for hours and
// has just ended (the prompt answered) ends the stall at once, before the
// next tick begins, for both daemons: their last tick began hours ago, but
// it ended a minute ago.
func TestStatusCountsTheEndOfAStuckTick(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	for k, v := range map[string]string{
		store.KVDaemonLastTick:  store.FormatTime(now.Add(-2 * time.Hour)),
		store.KVDaemonTickEnded: store.FormatTime(now.Add(-time.Minute)),
	} {
		if err := st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	l := d.Layout
	if err := os.MkdirAll(filepath.Dir(l.FactoryPid()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.FactoryPid(), []byte("250\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	started := now.Add(-3 * time.Hour)
	if err := os.Chtimes(l.FactoryPid(), started, started); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(factory.TickRecord{PID: 250, At: now.Add(-2 * time.Hour), Ended: now.Add(-time.Minute)})
	if err := os.MkdirAll(filepath.Dir(l.FactoryTick()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.FactoryTick(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	d.Factory = func(context.Context) (daemonControl, bool) {
		return daemonControl{Name: daemonFactory, Running: true, PID: 250}, true
	}
	var asked []string
	d.Volumes = workVolume(&asked)
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Daemons) != 2 || r.Daemons[0].Stall != nil || r.Daemons[1].Stall != nil {
		t.Fatalf("daemons whose stuck tick ended a minute ago read as stalled: review %+v, factory %+v", r.Daemons[0].Stall, r.Daemons[len(r.Daemons)-1].Stall)
	}
}

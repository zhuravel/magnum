package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// While the daemon runs, `magnum status` says whether its hook listener is
// up: the socket it listens on, or why it polls alone; without a daemon, or
// before a daemon recorded it, nothing.
func TestStatusSaysWhetherTheDaemonsHookListenerIsUp(t *testing.T) {
	_, st, d, _ := statusFixture(t)
	ctx := context.Background()
	hooksLine := func() (statusReport, string) {
		t.Helper()
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		for line := range strings.SplitSeq(b.String(), "\n") {
			if strings.HasPrefix(line, "hooks:") {
				return r, line
			}
		}
		return r, ""
	}
	d.DaemonPID = func() (int, error) { return 4242, nil }
	if r, line := hooksLine(); r.Daemon.Hooks != nil || line != "" {
		t.Fatalf("no record: %+v, %q", r.Daemon.Hooks, line)
	}
	if err := st.SetKV(ctx, engine.KVDaemonHooks, `{"socket":"/state/run/hooks.sock"}`); err != nil {
		t.Fatal(err)
	}
	r, line := hooksLine()
	if r.Daemon.Hooks == nil || r.Daemon.Hooks.Socket != "/state/run/hooks.sock" ||
		line != "hooks:    listening on /state/run/hooks.sock: the agents' hooks wake their panes" {
		t.Fatalf("listening: %+v, %q", r.Daemon.Hooks, line)
	}
	if err := st.SetKV(ctx, engine.KVDaemonHooks, `{"off":"paths: socket path /deep/hooks.sock is 120 bytes; a Unix socket's must be under 104"}`); err != nil {
		t.Fatal(err)
	}
	if _, line := hooksLine(); line != "hooks:    off, the daemon polls its agents alone: paths: socket path /deep/hooks.sock is 120 bytes; a Unix socket's must be under 104" {
		t.Fatalf("off: %q", line)
	}
	d.DaemonPID = func() (int, error) { return 0, nil }
	if _, line := hooksLine(); line != "" {
		t.Fatalf("no daemon: %q", line)
	}
}

// `magnum status` prints how often the agents' own hooks' state agreed with
// herdr's status at the observe passes of the last 24 hours, per kind, the
// measure that decides whether the hooks can stand in for herdr; nothing
// while no pass compared them, and an hour older than the window does not
// count.
func TestStatusShowsHowOftenTheHookStateAgreedWithHerdr(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	shadowLine := func() string {
		t.Helper()
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		for line := range strings.SplitSeq(b.String(), "\n") {
			if strings.HasPrefix(line, "shadow:") {
				return line
			}
		}
		return ""
	}
	if line := shadowLine(); line != "" {
		t.Fatalf("no readings: %q", line)
	}
	hour := now.UTC().Truncate(time.Hour)
	tally := fmt.Sprintf(`[{"hour":%q,"kind":"claude","agreed":90,"differed":10},{"hour":%q,"kind":"claude","agreed":97,"differed":3},`+
		`{"hour":%q,"kind":"codex","agreed":1,"differed":2},{"hour":%q,"kind":"codex","agreed":50,"differed":0}]`,
		store.FormatTime(hour.Add(-2*time.Hour)), store.FormatTime(hour), store.FormatTime(hour), store.FormatTime(hour.Add(-24*time.Hour)))
	if err := st.SetKV(ctx, store.KVHookAgreement, tally); err != nil {
		t.Fatal(err)
	}
	const want = "shadow:   the hooks' state agreed with herdr's status at the observe passes of the last 24 h: claude 93% of 200 readings, codex 33% of 3 readings"
	if line := shadowLine(); line != want {
		t.Fatalf("line = %q\nwant   %q", line, want)
	}
}

// On a backend whose agents report their own status (herdr-core, Rex),
// `magnum status` prints one shadow line per backend: how often, per kind,
// the hooks agreed with the pane at the observe passes and the hooks and
// the pane with the transcript at the turn ends, over the last 24 hours, the
// registry's counts (a daemon on that backend) and the trials' (`magnum eval
// run --panes`) summed; herdr's line stays as it was, and an older trial, a
// run in the configured panes and a trial's case before the window do not
// count, but a case replayed in the window of a trial that started the day
// before does. --json carries the counts.
func TestStatusShowsTheShadowOfEachHintBackend(t *testing.T) {
	f, st, d, now := statusFixture(t)
	ctx := context.Background()
	hour := now.UTC().Truncate(time.Hour)
	tally := fmt.Sprintf(`[{"hour":%q,"kind":"claude","agreed":90,"differed":10},`+
		`{"hour":%q,"kind":"claude","panes":"herdr-core","pair":"hooks/pane","agreed":91,"differed":9}]`,
		store.FormatTime(hour), store.FormatTime(hour))
	if err := st.SetKV(ctx, store.KVHookAgreement, tally); err != nil {
		t.Fatal(err)
	}
	root := evalRunsRoot(f.Ctx.Layout)
	saveRun := func(at time.Time, panes string, cases ...eval.CaseRun) {
		t.Helper()
		id, dir, err := eval.NewRunDir(root, at.Local())
		if err != nil {
			t.Fatal(err)
		}
		if err := eval.SaveRun(dir, eval.Run{ID: id, Panes: panes, Started: at, Cases: cases}); err != nil {
			t.Fatal(err)
		}
	}
	shadow := func(at time.Time, s ...eval.Shadow) eval.CaseRun {
		return eval.CaseRun{Case: "geo", Started: at, Shadow: s}
	}
	saveRun(now.Add(-time.Hour), "herdr-core",
		shadow(now.Add(-time.Hour), eval.Shadow{Kind: "claude", Pair: "hooks/pane", Agreed: 91, Differed: 9},
			eval.Shadow{Kind: "claude", Pair: "pane/transcript", Agreed: 29, Differed: 1}),
		shadow(now.Add(-50*time.Minute), eval.Shadow{Kind: "claude", Pair: "hooks/transcript", Agreed: 3, Differed: 1}))
	saveRun(now.Add(-25*time.Hour), "herdr-core", shadow(now.Add(-25*time.Hour), eval.Shadow{Kind: "codex", Pair: "hooks/pane", Agreed: 1}))
	saveRun(now.Add(-26*time.Hour), "rex", shadow(now.Add(-26*time.Hour), eval.Shadow{Kind: "codex", Pair: "hooks/pane", Agreed: 1}))
	saveRun(now.Add(-2*time.Hour), "", shadow(now.Add(-2*time.Hour), eval.Shadow{Kind: "codex", Pair: "hooks/pane", Agreed: 1}))
	saveRun(now.Add(-30*time.Minute), "rex", shadow(now.Add(-30*time.Minute), eval.Shadow{Kind: "codex", Pair: "hooks/pane", Agreed: 1, Differed: 1}))
	// A trial that started a day before the window (its id dates its start) with a case replayed in it.
	saveRun(now.Add(-25*time.Hour-30*time.Minute), "rex", shadow(now.Add(-10*time.Minute), eval.Shadow{Kind: "codex", Pair: "hooks/pane", Agreed: 1}))

	r, err := statusGather(ctx, d, statusOptions{Shadow: true}) // as `magnum status` gathers it
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	statusRender(&b, r)
	var lines []string
	for line := range strings.SplitSeq(b.String(), "\n") {
		if strings.HasPrefix(line, "shadow:") {
			lines = append(lines, line)
		}
	}
	want := []string{
		"shadow:   the hooks' state agreed with herdr's status at the observe passes of the last 24 h: claude 90% of 100 readings",
		"shadow:   herdr-core in the last 24 h: claude hooks/pane 91% of 200, turn ends hooks/transcript 75% of 4, pane/transcript 96% of 30",
		"shadow:   rex in the last 24 h: codex hooks/pane 66% of 3",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	js, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `"shadow":[{"panes":"herdr-core","counts":[{"kind":"claude","pair":"hooks/pane","agreed":182,"differed":18}`) {
		t.Fatalf("--json lacks the counts: %s", js)
	}
}

// The dashboard and the PR board read no eval run at their refreshes: they
// show no shadow tally, which `magnum status` and its --json alone gather
// (statusShadowOf reads the runs of the last two days at each call).
func TestTheScreensReadNoEvalRunsForTheShadow(t *testing.T) {
	storetest.Serial(t)
	f, _, d, _ := statusFixture(t)
	var reads atomic.Int32
	read := statusTrials
	statusTrials = func(root string, since time.Time) ([]eval.Run, error) {
		reads.Add(1)
		return read(root, since)
	}
	t.Cleanup(func() { statusTrials = read })
	ctx := context.Background()
	if _, err := statusDashSource(d, statusOptions{Shadow: true})(ctx); err != nil { // as runStatus hands its options on
		t.Fatal(err)
	}
	screenFacts(ctx, d)
	if n := reads.Load(); n != 0 {
		t.Fatalf("a refresh of the screens read the eval runs %d times, want none", n)
	}
	for _, args := range [][]string{{"status"}, {"status", "--json"}} {
		reads.Store(0)
		if code := f.run(args[0], args[1:]...); code != 0 {
			t.Fatalf("%v: exit %d; stderr %s", args, code, f.Err)
		}
		if n := reads.Load(); n != 1 {
			t.Fatalf("%v read the eval runs %d times, want once", args, n)
		}
	}
}

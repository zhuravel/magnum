package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
)

// The board, `magnum status` and the factory screen read a PR's loop from
// the records the factory writes (factoryread.ReadFixLoops), which the
// reader decodes with its own types: a loop record, a turn record and a
// held merge the factory's own writers wrote (writeLoop, writeTurn,
// writeHeld) read back whole, so a renamed JSON field of any fails here
// before a screen shows a loop with its words missing.
func TestTheScreensReadTheLoopRecordTheFactoryWrites(t *testing.T) {
	ctx := t.Context()
	l := paths.Layout{Home: t.TempDir()}
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	w, err := reg.EnsurePRWork(ctx, "example/shop", 4)
	if err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	if err := reg.UpdatePRWork(ctx, w.ID, nil, registry.PRWorkHeld, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 2)
		u.Set("cap", 3)
		u.Set("head", "c3c3c3c")
		u.FixOff(&fixwork.FixOff{Since: since, By: "magnum fix --off"})
	}); err != nil {
		t.Fatal(err)
	}
	if w, err = reg.PRWorkByID(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	e := &Engine{d: Deps{Layout: l}}
	report := l.ReviewDir("factory-fix", "fix", int(w.ID), strings.Repeat("c3", 20)) + "/fx-fixer.md"
	attention := &loopAttention{Why: "fix: 2 fix cycles, 1 finding left: " + report, Cause: causeCapped, Request: 41, At: since.Add(time.Hour),
		Lifted: since.Add(2 * time.Hour), Answered: since.Add(time.Hour + time.Minute), Refused: "magnum's own attention stands"}
	written := fixLoop{Work: w.ID, StartedAt: since, By: "autofix", Runs: 3, Report: report, NeedsYou: []string{"2101 P2 app/a.rb:3: not fixed."},
		Answered: []string{"2101"}, Carried: []fixwork.FixCarry{{Report: "/r/1.md", NeedsYou: []string{"2100 P1 app/b.rb:1: not fixed."}}},
		OthersUnread: "not read (HTTP 502)", Ended: causeCapped, Attention: attention}
	if err := e.writeLoop(w, written); err != nil {
		t.Fatal(err)
	}
	held := fixwork.HeldMerge{Repo: "example/shop", Number: 4, Merge: strings.Repeat("d3", 20), Head: strings.Repeat("ab", 20), Base: "master",
		Tip: strings.Repeat("c0", 20), Workflows: []string{".github/workflows/ci.yml"}, Attention: "merge ready", At: since}
	if err := e.writeHeld(w, held); err != nil {
		t.Fatal(err)
	}
	writeReport(t, e.heldDiffPath(w), "Held merge d3d3d3d…\n")
	confirm := &fixwork.FixConfirm{Head: strings.Repeat("b2", 20), Since: since}
	if err := e.writeTurn(w, fixerTurn{Work: w.ID, Cycle: 2, Run: "r-2", Report: report, Context: "compacted 82% → 31%", Confirm: confirm}); err != nil {
		t.Fatal(err)
	}

	loops, err := factoryread.ReadFixLoops(ctx, l, []factoryread.PR{{Repo: "example/shop", Number: 4}})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := loops.Of("example/shop", 4)
	if !ok || got.Work != w.ID || got.Phase != registry.PRWorkHeld || got.Cycle != 2 || got.Cap != 3 || got.Head != "c3c3c3c" ||
		got.Off == nil || !got.Off.Since.Equal(since) || got.Off.By != "magnum fix --off" || got.Unread != "" {
		t.Fatalf("the work: %+v, %v", got, ok)
	}
	if !got.StartedAt.Equal(since) || got.By != "autofix" || got.Report != report || !slices.Equal(got.NeedsYou, written.NeedsYou) ||
		!slices.Equal(got.Answered, written.Answered) || len(got.Carried) != 1 || got.Carried[0].Report != "/r/1.md" ||
		got.OthersUnread != written.OthersUnread || got.Ended != causeCapped {
		t.Errorf("the loop's record: %+v", got)
	}
	if a := got.Attention; a == nil || a.Why != attention.Why || a.Cause != causeCapped || !a.At.Equal(attention.At) ||
		!a.Lifted.Equal(attention.Lifted) || !a.Answered.Equal(attention.Answered) || a.Refused != attention.Refused {
		t.Errorf("the attention it raised: %+v, want %+v", got.Attention, attention)
	}
	if got.HeldMerge == nil || got.HeldMerge.Merge != held.Merge || got.HeldDiff != e.heldDiffPath(w) {
		t.Errorf("the held merge: %+v, diff %q; want %s", got.HeldMerge, got.HeldDiff, e.heldDiffPath(w))
	}
	if got.Context != "compacted 82% → 31%" || got.Confirm == nil || got.Confirm.Head != confirm.Head || !got.Confirm.Since.Equal(since) {
		t.Errorf("the turn's context %q and confirm %+v, want the turn record's", got.Context, got.Confirm)
	}
}

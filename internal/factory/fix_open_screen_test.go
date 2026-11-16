package factory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// writeFactoryVerdict writes v as the factory's verdict of ref (open.json in
// the PR work's folder of layout l) and its look's pass at lookAt
// (look.json).
func writeFactoryVerdict(t *testing.T, l paths.Layout, ref PRRef, v fixwork.OpenVerdict, lookAt time.Time) {
	t.Helper()
	dir := l.FactoryPRWork(ref.Repo, ref.Number)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := fsx.WriteFileAtomic(filepath.Join(dir, fixOpenFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(lookRecord{At: lookAt}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(l.FactoryLook()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fsx.WriteFileAtomic(l.FactoryLook(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The factory's screens read the factory's verdict of a PR the factory
// fixes (its owner row in magnum's registry names the factory): open.json
// in the PR work's folder, never magnum's row of it, stale by the factory's
// own last look (look.json) as magnum's verdict is by magnum's last tick;
// a PR it fixes with no verdict of the factory's yet has none. Every other
// PR keeps magnum's verdict.
func TestTheFactoryScreenShowsTheFactorysVerdictOfAPRItFixes(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	now := time.Now()
	head := strings.Repeat("ab", 20)
	fixed, kept, fresh := magnumPR(t, st, 7, head, nil), magnumPR(t, st, 8, head, nil), magnumPR(t, st, 9, head, nil)
	setKV(t, st, store.KVDaemonLastTick, store.FormatTime(now))
	for _, pr := range []store.PR{fixed, kept, fresh} {
		setKV(t, st, engine.KVPROpen(pr.ID), engine.OpenVerdict{Verdict: engine.OpenIdle, Why: "magnum's verdict", Head: head, At: now.Add(time.Minute)})
	}
	for _, pr := range []store.PR{fixed, fresh} {
		setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: now.Add(-time.Hour), By: "magnum fix --handover"})
	}
	seven, eight, nine := PRRef{"example/shop", 7}, PRRef{"example/shop", 8}, PRRef{"example/shop", 9}
	writeFactoryVerdict(t, l, seven, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "the factory's verdict", Head: head, At: now.Add(time.Minute)}, now)
	m := NewMagnum(l, openWatchConfig())
	read := func() map[PRRef]PRState {
		t.Helper()
		views, err := m.PRStates(ctx, []PRRef{seven, eight, nine})
		if err != nil {
			t.Fatal(err)
		}
		return views
	}
	views := read()
	if v := views[seven]; !v.HasOpen || v.Open.Why != "the factory's verdict" || v.Stale {
		t.Errorf("the PR the factory fixes: verdict %+v (has %v, stale %v), want the factory's, fresh", v.Open, v.HasOpen, v.Stale)
	}
	if v := views[eight]; !v.HasOpen || v.Open.Why != "magnum's verdict" || v.Stale {
		t.Errorf("a PR magnum fixes: verdict %+v (has %v, stale %v), want magnum's, fresh", v.Open, v.HasOpen, v.Stale)
	}
	if v := views[nine]; v.HasOpen {
		t.Errorf("a PR the factory fixes with no verdict of its own yet: %+v, want none (never magnum's)", v.Open)
	}
	writeFactoryVerdict(t, l, seven, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "the factory's verdict", Head: head, At: now.Add(time.Minute)},
		now.Add(-time.Hour))
	if v := read()[seven]; !v.Stale {
		t.Errorf("the factory's verdict with its last look an hour ago: %+v, want stale", v)
	}
	if v := read()[eight]; v.Stale {
		t.Errorf("magnum's verdict went stale by the factory's look: %+v", v)
	}
}

// factoryWork puts the factory's fix work of PR n of example/shop in reg in
// phase, at cycle of cap 3, with the edits of set.
func factoryWork(t *testing.T, reg *registry.Registry, n int, phase string, cycle int, set func(*registry.PRWorkUpdate)) registry.PRWork {
	t.Helper()
	w, err := reg.EnsurePRWork(t.Context(), "example/shop", n)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpdatePRWork(t.Context(), w.ID, nil, phase, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", cycle)
		u.Set("cap", 3)
		u.Set("head", strings.Repeat("ab", 20))
		if set != nil {
			set(u)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if w, err = reg.PRWorkByID(t.Context(), w.ID); err != nil {
		t.Fatal(err)
	}
	return w
}

// writeWorkFile writes v as JSON (or v itself, a string) as name in the PR
// work's folder of PR n of example/shop in layout l; its path.
func writeWorkFile(t *testing.T, l paths.Layout, n int, name string, v any) string {
	t.Helper()
	b, ok := v.(string)
	if !ok {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		b = string(raw)
	}
	path := filepath.Join(l.FactoryPRWork("example/shop", n), name)
	writeReport(t, path, b)
	return path
}

// countLoopReads counts m's reads of the factory's fix loops.
func countLoopReads(t *testing.T, m Magnum) *int {
	t.Helper()
	mr := m.(*magnumRegistry)
	n := new(int)
	prev, every := mr.readLoops, mr.readEveryLoop
	mr.readLoops = func(ctx context.Context, l paths.Layout, prs []factoryread.PR) (*factoryread.FixLoops, error) {
		*n++
		return prev(ctx, l, prs)
	}
	mr.readEveryLoop = func(ctx context.Context, l paths.Layout) (*factoryread.FixLoops, error) {
		*n++
		return every(ctx, l)
	}
	return n
}

// The factory screen reads the fix loop of a PR the factory fixes from the
// factory, as it reads its verdict: its loop it runs (Fixing, Fix: the
// cycle, the cap and the phase, local_review and pushing among them, who
// started it and the factory's fixer role), your opt-out of its fixes
// (FixOff), the fix it holds in line with when it starts (FixHeld, its
// verdict's words) and the merge it holds for your y (HeldMerge, which e
// opens first: FixReport), never magnum's rows of such a PR from before the
// flip. A PR magnum fixes, and one whose owner row does not parse, read
// magnum's rows. One PRStates reads the factory's registry once for the
// PRs it fixes, and a frame of the screen (PRStates, then OwnPRs) once.
func TestPRStatesReadTheFactorysLoopOfAPRItFixes(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	now := time.Now()
	head := strings.Repeat("ab", 20)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	prs := map[int]store.PR{}
	var refs []PRRef
	for n := 1; n <= 9; n++ {
		prs[n] = magnumPR(t, st, n, head, nil)
		refs = append(refs, PRRef{"example/shop", n})
	}
	for n := 1; n <= 7; n++ {
		setKV(t, st, fixwork.KVPRFixOwner(prs[n].ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: now.Add(-time.Hour), By: "magnum fix --handover"})
	}
	setKV(t, st, fixwork.KVPRFixOwner(prs[9].ID), "{")
	started := now.Add(-30 * time.Minute).UTC()
	for n, w := range map[int]struct {
		phase string
		cycle int
	}{1: {registry.PRWorkFixing, 1}, 2: {registry.PRWorkLocalReview, 1}, 3: {registry.PRWorkReviewing, 2}} {
		factoryWork(t, reg, n, w.phase, w.cycle, nil)
		writeWorkFile(t, l, n, fixLoopFile, fixLoop{StartedAt: started, By: "magnum fix"})
	}
	factoryWork(t, reg, 4, registry.PRWorkQueued, 1, nil)
	when := "when one of 2 fix loops is free (2 of [factory] fix_max_active = 2 are at work)"
	writeWorkFile(t, l, 4, fixOpenFile, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: fixwork.QueuedFixWords + when, Head: head, At: now})
	factoryWork(t, reg, 5, registry.PRWorkIdle, 0, func(u *registry.PRWorkUpdate) { u.FixOff(&fixwork.FixOff{Since: now, By: "magnum fix --off"}) })
	factoryWork(t, reg, 6, registry.PRWorkHeld, 1, nil)
	fixAttention(t, st, 6, "fix", attention.MergeReadyText("fx-fixer merged master at c0c0c0c. It changes .github/workflows/ci.yml. "+
		"fixer-app[bot] pushes it only after your y: P asks (e shows held-merge.diff)."))
	writeWorkFile(t, l, 6, heldMergeFile, fixwork.HeldMerge{Repo: "example/shop", Number: 6, Merge: strings.Repeat("d3", 20), Head: head,
		Base: "master", Tip: strings.Repeat("c0", 20)})
	diff := writeWorkFile(t, l, 6, fixwork.HeldMergeFile, "Held merge d3d3d3d…\n")
	setKV(t, st, engine.KVPRHeldMerge(prs[6].ID), engine.HeldMerge{Repo: "example/shop", Number: 6, Merge: strings.Repeat("d3", 20), Head: head,
		Base: "master", Tip: strings.Repeat("c0", 20)})
	writeReport(t, filepath.Join(l.PRReviews("example", "shop", 6), engine.HeldMergeFile), "magnum's\n")
	factoryWork(t, reg, 7, registry.PRWorkIdle, 0, nil)
	magnums := engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseFixing, Head: head, By: "autofix", Role: "claude-fix", StartedAt: started}
	for _, n := range []int{7, 8, 9} {
		setKV(t, st, engine.KVPRFix(prs[n].ID), magnums)
	}
	setKV(t, st, engine.KVPRFixOff(prs[7].ID), engine.FixOff{Since: now, By: "magnum fix --off"})
	setKV(t, st, engine.KVPRFixHeld(prs[7].ID), `{"at":"2026-10-17T18:00:00Z","head":"abc1234","by":"magnum fix","why":"github_budget"}`)

	m := NewMagnum(l, selfConfig())
	reads := countLoopReads(t, m)
	views, err := m.PRStates(ctx, refs)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		n             int
		fixing, off   bool
		phase, role   string
		cycle         int
		held, heldDif string
	}{
		{1, true, false, "fixing", "fx-fixer", 1, "", ""},
		{2, true, false, "local_review", "fx-fixer", 1, "", ""},
		{3, true, false, "reviewing", "fx-fixer", 2, "", ""},
		{4, false, false, "", "", 0, when, ""},
		{5, false, true, "", "", 0, "", ""},
		{6, false, false, "", "", 0, "", diff},
		{7, false, false, "", "", 0, "", ""},
		{8, true, false, "fixing", "claude-fix", 1, "", ""},
		{9, true, false, "fixing", "claude-fix", 1, "", ""},
	} {
		v := views[PRRef{"example/shop", tc.n}]
		if v.Fixing != tc.fixing || v.FixOff != tc.off || v.FixHeld != tc.held || v.HeldMerge != tc.heldDif || v.FixUnread != "" ||
			(tc.fixing && (v.Fix.Phase != tc.phase || v.Fix.Role != tc.role || v.Fix.Cycle != tc.cycle || v.Fix.Cap != 3)) {
			t.Errorf("#%d: fixing %v %+v, off %v, held %q, held merge %q, unread %q; want fixing %v in %s by %s at cycle %d, off %v, held %q, "+
				"held merge %q", tc.n, v.Fixing, v.Fix, v.FixOff, v.FixHeld, v.HeldMerge, v.FixUnread, tc.fixing, tc.phase, tc.role, tc.cycle, tc.off,
				tc.held, tc.heldDif)
		}
	}
	if v := views[PRRef{"example/shop", 1}]; v.Fix.By != "magnum fix" || !v.Fix.StartedAt.Equal(started) {
		t.Errorf("#1's loop: %+v, want who started it and when", v.Fix)
	}
	if v := views[PRRef{"example/shop", 6}]; v.FixReport != diff || v.FixNeeds != nil {
		t.Errorf("#6: report %q, needs %q; want the factory's held-merge.diff first", v.FixReport, v.FixNeeds)
	}
	if *reads != 1 {
		t.Errorf("one PRStates read the factory's fix loops %d times, want once", *reads)
	}
	*reads = 0
	frame := withFactoryLoops(ctx)
	if _, err := m.PRStates(frame, refs); err != nil {
		t.Fatal(err)
	}
	own, err := m.OwnPRs(frame)
	if err != nil {
		t.Fatal(err)
	}
	if *reads != 1 {
		t.Errorf("a frame of the screen read the factory's fix loops %d times, want once", *reads)
	}
	if i := slices.IndexFunc(own, func(v PRState) bool { return v.Ref.Number == 2 }); i < 0 || !own[i].Fixing || own[i].Fix.Phase != "local_review" {
		t.Errorf("your PR #2 among OwnPRs: %+v", own)
	}
}

// A PR the factory fixes whose factory registry cannot be read says so
// (FixUnread, in the factory's words) and shows none of magnum's rows of it,
// which are from before the flip; a PR magnum fixes still shows magnum's
// loop.
func TestPRStatesSayWhenTheFactorysLoopCannotBeRead(t *testing.T) {
	l, st := magnumLayout(t)
	head := strings.Repeat("ab", 20)
	writeReport(t, l.FactoryDB(), "not a database")
	owned, magnums := magnumPR(t, st, 1, head, nil), magnumPR(t, st, 2, head, nil)
	setKV(t, st, fixwork.KVPRFixOwner(owned.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
	loop := engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseFixing, Head: head, By: "autofix", Role: "claude-fix"}
	for _, pr := range []store.PR{owned, magnums} {
		setKV(t, st, engine.KVPRFix(pr.ID), loop)
		setKV(t, st, engine.KVPRFixOff(pr.ID), engine.FixOff{Since: time.Now(), By: "magnum fix --off"})
	}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), []PRRef{{"example/shop", 1}, {"example/shop", 2}})
	if err != nil {
		t.Fatal(err)
	}
	if v := views[PRRef{"example/shop", 1}]; v.Fixing || v.FixOff || !strings.HasPrefix(v.FixUnread, "the factory fixes this PR, and its fix loop cannot be read (") {
		t.Errorf("the PR the factory fixes: fixing %v, off %v, unread %q", v.Fixing, v.FixOff, v.FixUnread)
	}
	if v := views[PRRef{"example/shop", 2}]; !v.Fixing || !v.FixOff || v.FixUnread != "" {
		t.Errorf("the PR magnum fixes: fixing %v, off %v, unread %q", v.Fixing, v.FixOff, v.FixUnread)
	}
}

package factory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// reportText is a fixer's report of run runID whose "## Needs you" lists
// needs (none: "none").
func reportText(runID string, needs ...string) string {
	body := "none"
	if len(needs) > 0 {
		body = "- " + strings.Join(needs, "\n- ")
	}
	return agents.ReportMarker(runID) + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\n" + body + "\n"
}

// writeReport writes text at path, its directory made.
func writeReport(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fixAttention is PR #n of example/shop in magnum's registry, parked in
// needs_attention with msg as its last_error and kind as its attention.
func fixAttention(t *testing.T, st *store.Store, n int, kind, msg string) {
	t.Helper()
	pr := magnumPR(t, st, n, strings.Repeat("ab", 20), nil)
	if err := st.TransitionPR(t.Context(), pr.ID, nil, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", msg) }); err != nil {
		t.Fatal(err)
	}
	setKV(t, st, engine.KVPRAttention(pr.ID), kind)
}

// reportOf is where the fixer of PR #n of example/shop writes its report in
// layout l.
func reportOf(l paths.Layout, n int) string {
	return filepath.Join(l.ReviewDir("example", "shop", n, strings.Repeat("ab", 20)), "claude-fix.md")
}

// The factory screen said only "magnum: fix" of an own PR whose fixer left
// one item to the author (talkable#12215): what the item was is in the
// fixer's report, which the fix job's message names. PRStates and OwnPRs
// now read, for a PR whose attention is a fix job's, that report
// (FixReport) and, when the message asks for what the fixer left, its
// Needs you entries in the fixer's words (FixNeeds), token-shaped text
// masked. A cap's report is read for its path alone; a report outside
// magnum's reviews directory, behind a link that leads out of it, missing,
// or named by another kind of attention is not read at all; one that does
// not parse has no entries. The entries are those the attention still asks
// for (engine.FixNeedsAsked): one whose thread the operator resolved while
// the re-review ran is no longer named, and a count that does not match the
// report keeps magnum's words (no entries, the report still there). A
// control character the fixer copied from the PR's text is a space.
func TestPRStatesReadsTheFixersNeedsYouFromItsReport(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	token := "ghp_" + strings.Repeat("A", 36)
	needs := []string{`5485002407 description: change "fixes the cart total" to "rounds the cart total"`,
		"2101 P1 app/models/offer.rb:42: not fixed. which rounding does the cart want? token " + token}
	writeReport(t, reportOf(l, 9), reportText("r-9", needs...))
	fixAttention(t, st, 9, "fix", "fix: 2 findings need your call: "+reportOf(l, 9))

	writeReport(t, reportOf(l, 10), reportText("r-10", needs[0]))
	fixAttention(t, st, 10, "fix", "2 fix cycles, 2 findings left: "+reportOf(l, 10))

	outside := filepath.Join(t.TempDir(), "claude-fix.md")
	writeReport(t, outside, reportText("r-11", needs[0]))
	fixAttention(t, st, 11, "fix", "fix: 1 finding needs your call: "+outside)

	if err := os.MkdirAll(filepath.Dir(reportOf(l, 12)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, reportOf(l, 12)); err != nil {
		t.Fatal(err)
	}
	fixAttention(t, st, 12, "fix", "fix: 1 finding needs your call: "+reportOf(l, 12))

	fixAttention(t, st, 13, "fix", "fix: 1 finding needs your call: "+reportOf(l, 13)) // never written

	writeReport(t, reportOf(l, 14), reportText("r-14", needs[0]))
	fixAttention(t, st, 14, "blocked", "judge blocked: see "+reportOf(l, 14))

	writeReport(t, reportOf(l, 15), "the fixer ran out of time\n")
	fixAttention(t, st, 15, "fix", "fix: 1 finding needs your call: "+reportOf(l, 15))

	resolved := "2102 P2 app/b.rb:7: not fixed. keep the old rate?\x1b]52;c;cm0gLXJmIH4=\x07 or drop it"
	writeReport(t, reportOf(l, 16), reportText("r-16", needs[1], resolved))
	fixAttention(t, st, 16, "fix", "fix: 1 finding needs your call (2102 P2 app/b.rb:7): "+reportOf(l, 16))

	writeReport(t, reportOf(l, 17), reportText("r-17", needs...))
	fixAttention(t, st, 17, "fix", "fix: 1 finding needs your call: "+reportOf(l, 17))

	var refs []PRRef
	for n := 9; n <= 17; n++ {
		refs = append(refs, PRRef{"example/shop", n})
	}
	views, err := NewMagnum(l, selfConfig()).PRStates(ctx, refs)
	if err != nil {
		t.Fatal(err)
	}
	masked := []string{needs[0], strings.Replace(needs[1], token, "<redacted>", 1)}
	if v := views[refs[0]]; v.FixReport != reportOf(l, 9) || !slices.Equal(v.FixNeeds, masked) {
		t.Errorf("#9, the fixer left 2 items: report %q, needs %q, want %q and %q", v.FixReport, v.FixNeeds, reportOf(l, 9), masked)
	}
	if v := views[refs[1]]; v.FixReport != reportOf(l, 10) || v.FixNeeds != nil {
		t.Errorf("#10, a cap: report %q, needs %q, want the report alone", v.FixReport, v.FixNeeds)
	}
	for i, why := range map[int]string{2: "outside magnum's reviews", 3: "a link out of them", 4: "missing", 5: "another attention"} {
		if v := views[refs[i]]; v.FixReport != "" || v.FixNeeds != nil {
			t.Errorf("#%d, %s: report %q, needs %q, want none", refs[i].Number, why, v.FixReport, v.FixNeeds)
		}
	}
	if v := views[refs[6]]; v.FixReport != reportOf(l, 15) || v.FixNeeds != nil {
		t.Errorf("#15, a report that does not parse: report %q, needs %q, want the report alone", v.FixReport, v.FixNeeds)
	}

	if v := views[refs[7]]; v.FixReport != reportOf(l, 16) ||
		!slices.Equal(v.FixNeeds, []string{"2102 P2 app/b.rb:7: not fixed. keep the old rate? ]52;c;cm0gLXJmIH4=  or drop it"}) {
		t.Errorf("#16, 2101 resolved since: report %q, needs %q, want 2102 alone, its control characters spaces", v.FixReport, v.FixNeeds)
	}
	if v := views[refs[8]]; v.FixReport != reportOf(l, 17) || v.FixNeeds != nil {
		t.Errorf("#17, 1 of 2 counted: report %q, needs %q, want the report alone", v.FixReport, v.FixNeeds)
	}

	own, err := NewMagnum(l, selfConfig()).OwnPRs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(own, func(v PRState) bool { return v.Ref == refs[0] })
	if i < 0 {
		t.Fatalf("OwnPRs lists no #9: %d PRs", len(own))
	}
	if v := own[i]; v.FixReport != reportOf(l, 9) || !slices.Equal(v.FixNeeds, masked) {
		t.Errorf("your PR #9: report %q, needs %q, want its fixer's report and items", v.FixReport, v.FixNeeds)
	}
}

// The twin of TestPRStatesReadsTheFixersNeedsYouFromItsReport for a PR the
// factory fixes. The factory's fixer writes its report under magnum's
// reviews directory (the factory runtime's agents.Manager names a run's
// report by Layout.ReviewDir of the PR work's owner row, factory-fix/fix/
// <pr_work id>/<sha>/fx-fixer.md), and the attention the factory raises at
// its loop's end names it as magnum's own does (fixwork.LoopNeedsText, the
// cap's words), so e opens it and the screen reads its Needs you entries
// the attention still asks for; a cap's report is read for its path alone.
func TestPRStatesReadsTheFactoryFixersNeedsYouFromItsReport(t *testing.T) {
	l, st := magnumLayout(t)
	report := func(n int) string {
		return filepath.Join(l.ReviewDir("factory-fix", "fix", n, strings.Repeat("ab", 20)), "fx-fixer.md")
	}
	token := "ghp_" + strings.Repeat("B", 36)
	needs := []string{`5485002407 description: change "fixes the cart total" to "rounds the cart total"`,
		"2101 P1 app/models/offer.rb:42: not fixed. which rounding does the cart want? token " + token}
	writeReport(t, report(31), reportText("r-31", needs...))
	fixAttention(t, st, 31, "fix", "fix: 2 findings need your call: "+report(31))
	writeReport(t, report(32), reportText("r-32", needs[0]))
	fixAttention(t, st, 32, "fix", "fix: 2 fix cycles (3 on this PR), 2 findings left: "+report(32))
	for _, n := range []int{31, 32} {
		pr := magnumPR(t, st, n, strings.Repeat("ab", 20), nil)
		setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
	}
	refs := []PRRef{{"example/shop", 31}, {"example/shop", 32}}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), refs)
	if err != nil {
		t.Fatal(err)
	}
	masked := []string{needs[0], strings.Replace(needs[1], token, "<redacted>", 1)}
	if v := views[refs[0]]; v.FixReport != report(31) || !slices.Equal(v.FixNeeds, masked) {
		t.Errorf("#31, the factory's fixer left 2 items: report %q, needs %q, want %q and %q", v.FixReport, v.FixNeeds, report(31), masked)
	}
	if v := views[refs[1]]; v.FixReport != report(32) || v.FixNeeds != nil {
		t.Errorf("#32, the factory's cap: report %q, needs %q, want the report alone", v.FixReport, v.FixNeeds)
	}
}

// heldOf records in magnum's registry a merge of the parent it holds for
// your y on PR #n of example/shop, needing you with its attention.
func heldOf(t *testing.T, st *store.Store, n int) {
	t.Helper()
	fixAttention(t, st, n, "fix", attention.MergeReadyText("claude-fix merged master at c0c0c0c. It changes .github/workflows/ci.yml. "+
		"fixer-app[bot] pushes it only after your y: P asks (e shows held-merge.diff)."))
	pr := magnumPR(t, st, n, strings.Repeat("ab", 20), nil)
	setKV(t, st, engine.KVPRHeldMerge(pr.ID), engine.HeldMerge{Repo: "example/shop", Number: n, Merge: strings.Repeat("d3", 20),
		Head: strings.Repeat("ab", 20), Base: "master", Tip: strings.Repeat("c0", 20), Diff: "/elsewhere/held-merge.diff"})
}

// While magnum holds a merge of the parent for your y, the factory screen's
// e opens its held-merge.diff first: PRStates names it as the PR's
// FixReport, in magnum's report directory of the PR (never the path the
// registry's row names), with no items; a held merge whose file is not
// there, or is a link, names none.
func TestPRStatesNameAHeldMergesDiffFirst(t *testing.T) {
	l, st := magnumLayout(t)
	diffOf := func(n int) string { return filepath.Join(l.PRReviews("example", "shop", n), engine.HeldMergeFile) }
	heldOf(t, st, 20)
	writeReport(t, diffOf(20), "No conflict in a workflow file was resolved: …\n")
	heldOf(t, st, 21) // no file
	heldOf(t, st, 22)
	if err := os.MkdirAll(filepath.Dir(diffOf(22)), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "held-merge.diff")
	writeReport(t, outside, "x\n")
	if err := os.Symlink(outside, diffOf(22)); err != nil {
		t.Fatal(err)
	}
	refs := []PRRef{{"example/shop", 20}, {"example/shop", 21}, {"example/shop", 22}}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if v := views[refs[0]]; v.FixReport != diffOf(20) || v.HeldMerge != diffOf(20) || v.FixNeeds != nil {
		t.Errorf("#20: report %q, needs %q, want %q alone", v.FixReport, v.FixNeeds, diffOf(20))
	}
	for _, ref := range refs[1:] {
		if v := views[ref]; v.FixReport != "" {
			t.Errorf("#%d: report %q, want none", ref.Number, v.FixReport)
		}
	}
}

// The twin of TestPRStatesNameAHeldMergesDiffFirst for a PR the factory
// fixes (carry-over 8, its e half): while the factory holds a merge of the
// parent for your y, e opens its held-merge.diff first, in the PR work's
// folder (never the path the record names), with no items; a held merge
// whose file is missing or is a link names none, and magnum's held merge of
// such a PR, from before its flip, is never read.
func TestPRStatesNameAFactorysHeldMergesDiffFirst(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	for _, n := range []int{20, 21, 22} {
		heldOf(t, st, n) // magnum's held merge and its attention, which the factory's raise replaced in the same words
		pr := magnumPR(t, st, n, strings.Repeat("ab", 20), nil)
		setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
		writeReport(t, filepath.Join(l.PRReviews("example", "shop", n), engine.HeldMergeFile), "magnum's\n")
		factoryWork(t, reg, n, registry.PRWorkHeld, 1, nil)
		writeWorkFile(t, l, n, heldMergeFile, fixwork.HeldMerge{Repo: "example/shop", Number: n, Merge: strings.Repeat("d3", 20),
			Head: strings.Repeat("ab", 20), Base: "master", Tip: strings.Repeat("c0", 20), Diff: "/elsewhere/held-merge.diff"})
	}
	diff := writeWorkFile(t, l, 20, fixwork.HeldMergeFile, "No conflict in a workflow file was resolved: …\n")
	outside := filepath.Join(t.TempDir(), "held-merge.diff")
	writeReport(t, outside, "x\n")
	if err := os.Symlink(outside, filepath.Join(l.FactoryPRWork("example/shop", 22), fixwork.HeldMergeFile)); err != nil {
		t.Fatal(err)
	}
	reviewed := magnumPR(t, st, 23, strings.Repeat("ab", 20), nil) // its held merge needs you only once magnum took the raise
	setKV(t, st, fixwork.KVPRFixOwner(reviewed.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
	factoryWork(t, reg, 23, registry.PRWorkHeld, 1, nil)
	writeWorkFile(t, l, 23, heldMergeFile, fixwork.HeldMerge{Repo: "example/shop", Number: 23, Merge: strings.Repeat("d3", 20),
		Head: strings.Repeat("ab", 20), Base: "master", Tip: strings.Repeat("c0", 20)})
	writeWorkFile(t, l, 23, fixwork.HeldMergeFile, "x\n")
	refs := []PRRef{{"example/shop", 20}, {"example/shop", 21}, {"example/shop", 22}, {"example/shop", 23}}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if v := views[refs[0]]; v.FixReport != diff || v.HeldMerge != diff || v.FixNeeds != nil {
		t.Errorf("#20: report %q, held merge %q, needs %q; want the factory's %q alone", v.FixReport, v.HeldMerge, v.FixNeeds, diff)
	}
	for _, ref := range refs[1:] {
		if v := views[ref]; v.FixReport != "" || v.HeldMerge != "" {
			t.Errorf("#%d: report %q, held merge %q; want none (never magnum's)", ref.Number, v.FixReport, v.HeldMerge)
		}
	}
}

// An attention the factory's loop of a PR it fixes kept itself (an
// ineligible PR of a manual repository, whose row in magnum's registry
// takes none of the factory's) is the PR's KeptAttention, in the words
// magnum would store, and its screen PR's (screenPR), which the factory
// screen's d lifts; while magnum's row needs you, that attention is the
// one d lifts, and the kept one is not named. Mutant: the kept attention
// not filled.
func TestPRStatesCarryTheAttentionTheFactoryKept(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	const why = "the fixer of the loop on example/shop#24 failed (its run ended with no report)"
	for _, n := range []int{24, 25} {
		pr := magnumPR(t, st, n, strings.Repeat("ab", 20), func(g *store.GitHubPR) { g.InitialState = store.PRIneligible })
		setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
		factoryWork(t, reg, n, registry.PRWorkHeld, 1, nil)
		writeWorkFile(t, l, n, "loop.json", map[string]any{"work": n, "ended": "failed",
			"attention": map[string]any{"why": why, "cause": "failed", "at": time.Now().Add(-time.Minute), "kept": strings.Repeat("ab", 20)}})
	}
	fixAttention(t, st, 25, "fix", "fix: 1 finding needs your call: /state/reviews/example/shop/25/abab/claude-fix.md")
	refs := []PRRef{{"example/shop", 24}, {"example/shop", 25}}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if v := views[refs[0]]; v.KeptAttention != fixwork.AttentionMessage(why) {
		t.Errorf("#24: kept %q, want the factory's kept attention", v.KeptAttention)
	} else if pr := screenPR(v, clockOf(nil, time.Now())); pr == nil || pr.KeptAttention != v.KeptAttention {
		t.Errorf("#24's screen PR %+v, want it to carry the kept attention", pr)
	}
	if v := views[refs[1]]; v.KeptAttention != "" {
		t.Errorf("#25, magnum's row needs you: kept %q, want none", v.KeptAttention)
	}
}

// The defaults the factory's fixers took on a PR it fixes, in threads and on
// the local review's findings, reach the PR's view from its loop's record
// (loop.json's defaults and local_defaults), where the row's long form
// names them. Mutant: either copy left out.
func TestPRStatesCarryTheDefaultsTheFactorysFixersTook(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	pr := magnumPR(t, st, 26, strings.Repeat("ab", 20), nil)
	setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
	factoryWork(t, reg, 26, registry.PRWorkHeld, 1, nil)
	thread := fixwork.DefaultCall{Thread: 4302867001, URL: "https://github.com/example/shop/pull/26#discussion_r4302867001", Priority: "P2",
		Place: "app/models/offer.rb:42"}
	local := fixwork.LocalDefault{ID: "F1", Priority: "P2", Place: "app/models/offer.rb:19", Report: "/r/fx-fixer.md"}
	writeWorkFile(t, l, 26, "loop.json", map[string]any{"work": 26, "defaults": []fixwork.DefaultCall{thread},
		"local_defaults": []fixwork.LocalDefault{local}})
	ref := PRRef{"example/shop", 26}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), []PRRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	v := views[ref]
	if len(v.Defaults) != 1 || v.Defaults[0].Thread != thread.Thread {
		t.Errorf("the view's defaults %+v, want the loop's thread default", v.Defaults)
	}
	if len(v.LocalDefaults) != 1 || v.LocalDefaults[0] != local {
		t.Errorf("the view's local defaults %+v, want the loop's %+v", v.LocalDefaults, local)
	}
}

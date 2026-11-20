package engine

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// Your own PR of a manual repository that magnum still fixes (fix_manual.go;
// DECISIONS "A person's review on your own PR in a manual repository"): the
// loop that answers its other reviewers without magnum's review is the
// factory's, so magnum's refusal and its look's off words name the handover.

// handoverRefusal is magnum's refusal of a fix of PR #2 of talkable/talkable,
// a manual repository's own PR that magnum fixes, at a1a1a1a with no review.
const handoverRefusal = "nothing to fix: no review on a1a1a1a; talkable/talkable#2 is in a manual repository, which magnum reviews only " +
	"when you ask: the factory answers its other reviewers' items without magnum's review once `magnum fix --handover talkable/talkable#2` " +
	"hands it over"

// An own PR of a manual repository that magnum (not the factory) fixes,
// with no review of magnum's at its head, is refused in words that name the
// handover; one its watch's other filters leave out (an author in
// skip_authors) keeps today's words, as the factory would leave it alone
// too. Mutant: today's words.
func TestFixOnAManualRepositorysPRMagnumFixesNamesTheHandover(t *testing.T) {
	storetest.Parallel(t)
	h, _ := fixHarness(t)
	fixablePR(h, "zhuravel", nil)
	h.cfg.Watches[0].ManualRepos = []string{"talkable"}
	id := h.fix(FixPayload{})
	h.handle()
	if r := h.request(id); r.State != store.RequestFailed || deref(r.Result) != handoverRefusal {
		t.Errorf("%s %q, want failed %q", r.State, deref(r.Result), handoverRefusal)
	}
	h.cfg.Watches[0].SkipAuthors = []string{"zhuravel"}
	id = h.fix(FixPayload{})
	h.handle()
	if r, want := h.request(id), "nothing to fix: no review on a1a1a1a"; r.State != store.RequestFailed || deref(r.Result) != want {
		t.Errorf("an author in skip_authors: %s %q, want failed %q", r.State, deref(r.Result), want)
	}
	if h.ag.count("submit:") != 0 {
		t.Error("a refused request started the fixer")
	}
}

// magnum's look leaves such a PR off in words that name the handover, never
// "magnum does not review it". Mutant: today's off reason.
func TestTheLookOfAManualRepositorysPRMagnumFixesNamesTheHandover(t *testing.T) {
	storetest.Parallel(t)
	h, git := autofixHarness(t, "zhuravel", findings(map[string]int{"P2": 1}, "COMMENTED"),
		func(h *harness) { h.cfg.Pipeline.Autofix = config.AutofixOpen })
	fixer(h, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
	h.tick()
	h.pastSettle()
	h.cfg.Watches[0].ManualRepos = []string{"talkable"}
	pr := h.pr(2)
	if err := h.st.TransitionPR(h.ctx, pr.ID, []string{pr.State}, store.PRIneligible, func(u *store.PRUpdate) {
		u.Set("skip_reason", "manual repository (manual_repos)")
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.autofixOpen(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.settle()
	v, ok := h.openOf(2)
	if !ok || v.Verdict != OpenOff || v.Off != OpenOffManual || !strings.Contains(v.Why, "`magnum fix --handover <pr>`") {
		t.Fatalf("verdict = %+v, %v; want off, naming the handover", v, ok)
	}
	if n := len(h.fixRuns(pr.ID)); n != 0 {
		t.Errorf("fix runs = %d, want none", n)
	}
}

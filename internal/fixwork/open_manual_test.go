package fixwork

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// A manual repository (manual_repos) gets no round of magnum's by itself,
// so autofix = "open" waits there for none (Facts.Manual): the rows of
// DECISIONS "A person's review on your own PR in a manual repository".

// manualFacts are idleFacts on a PR of a manual repository that magnum
// has not reviewed at its head: skipped as ineligible, its last review of
// an older head, three hours after the head moved, with a colleague's
// thread nobody answered.
func manualFacts() Facts {
	f := idleFacts()
	old := "0000000000000000000000000000000000000000"
	f.Manual, f.Sum = true, nil
	f.PR.State, f.PR.ReviewedSHA = store.PRIneligible, &old
	f.PR.HeadChangedAt = openNow.Add(-3 * time.Hour)
	f.Items = []Item{personThread(4100)}
	return f
}

// The look settles without magnum's review in a manual repository: the
// colleague's thread starts a loop, where the same PR in any other
// repository waits for magnum's review, and past magnum_late_after it is
// never late there.
func TestAManualRepositorysLookWaitsForNoReviewOfMagnums(t *testing.T) {
	f := manualFacts()
	v, work, _ := DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "starts a fix loop on 1 thread of a person")
	if len(work) != 1 || work[0].Key != personThread(4100).Key {
		t.Errorf("work = %v, want the colleague's thread", work)
	}
	if v.Late || len(v.Needs) != 0 {
		t.Errorf("verdict %+v: nothing is late in a manual repository", v)
	}
	if why, late, _ := MagnumDue(f); why != "" || late {
		t.Errorf("MagnumDue = %q, %v: no round of magnum's is due in a manual repository", why, late)
	}
	g := f
	g.Manual = false // any other repository: rule 5 waits, and needs you once late
	v, _, _ = DecideOpen(g)
	wantVerdict(t, v, OpenWaits, "magnum reviews a1a1a1a")
}

// Rule 6 waits for no reply magnum has not re-decided in a manual
// repository: no reply round comes there by itself.
func TestAManualRepositorysLookWaitsForNoReplyRound(t *testing.T) {
	f := manualFacts()
	f.Pending = 2
	v, _, _ := DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "starts a fix loop")
	g := f
	g.Manual, g.Sum = false, idleFacts().Sum
	g.PR.State, g.PR.ReviewedSHA = store.PRReviewed, &g.PR.HeadSHA
	v, _, _ = DecideOpen(g)
	wantVerdict(t, v, OpenWaits, "magnum re-decides 2 replies")
}

// A round of the head that you asked for (r) and that is queued or running
// is waited for in a manual repository too, but never late: the review it
// posts is the loop's.
func TestAManualRepositorysLookWaitsForTheRoundYouAskedFor(t *testing.T) {
	for _, state := range []string{store.PRQueued, store.PRReviewing, store.PRPaused} {
		f := manualFacts()
		f.PR.State = state
		due := openNow.Add(-3 * time.Hour)
		f.PR.NextEligibleAt = &due
		v, work, _ := DecideOpen(f)
		wantVerdict(t, v, OpenWaits, "magnum reviews a1a1a1a")
		if v.Late || len(work) != 0 {
			t.Errorf("%s: verdict %+v, work %v: the round is waited for, never late", state, v, work)
		}
	}
	f := manualFacts()
	f.PR.State = store.PRNeedsAttention // no round follows an attention by itself
	f.Attention = ""
	if why, _, _ := MagnumDue(f); why != "" {
		t.Errorf("needs attention: MagnumDue = %q, want no wait", why)
	}
}

// The wait on a round of the head in a manual repository says only what
// the PR's state shows: a GitHub review request of magnum's login queues
// such a round as your r does (engine/requested.go), and the state does not
// say which, so the wait names no one who asked. Mutant: today's words
// ("magnum reviews a1a1a1a (you asked)").
func TestAManualRepositorysWaitOnARoundNamesNoOneWhoAskedForIt(t *testing.T) {
	for _, state := range []string{store.PRQueued, store.PRRereviewPending, store.PRReviewing} {
		f := manualFacts()
		f.PR.State = state
		if v, _, _ := DecideOpen(f); v.Verdict != OpenWaits || v.Why != "magnum reviews a1a1a1a" {
			t.Errorf("%s: verdict %s %q, want it to wait saying only %q", state, v.Verdict, v.Why, "magnum reviews a1a1a1a")
		}
	}
}

// Red required CI on your own PR of a manual repository that magnum has not
// reviewed at its head, its base green and nothing else open: no CI fix
// starts (CIWorkOf needs magnum's review), and the factory's CI fix, c,
// refuses a head magnum has not reviewed, so the verdict offers none: it
// needs you with the CI fix's wait for magnum's review, which you start
// (`magnum review` with the PR's label, r), and the reason of that review
// (no_review, whose move is r, never ci_fix: the factory screen's move for
// ci_fix is c; nor ci_yours, whose move opens the CI). Once magnum reviewed
// the head, the CI fix starts as anywhere. Mutants: the first fix round's
// reason (ci_fix, "a failed required check the CI fix may take"), the
// second's (ci_yours), and the label's placeholder (`magnum review <pr>`).
// (The reviewer's probe of humanfix 3f27ee5c, as a row.)
func TestARedCIInAManualRepositoryWithNoReviewOffersNoCIFixItRefuses(t *testing.T) {
	f := ciFailedFacts()
	f.Manual, f.Sum, f.Ref = true, nil, "example/shop#7"
	f.PR.State = store.PRIneligible
	v, work, _ := DecideOpen(f)
	wantNeedsCI(t, v, work, "required check Completion failed at a1a1a1a: the CI fix waits for magnum's review, which a manual repository "+
		"gets only when you ask: `magnum review example/shop#7` (r on the board) starts it")
	for _, n := range v.Needs {
		if n.Reason != ReasonNoReview {
			t.Errorf("need %+v: want the reason of magnum's review (%s), never %s or %s", n, ReasonNoReview, ReasonCIYours, ReasonCIFix)
		}
	}
	g := ciFailedFacts() // magnum reviewed the head (you asked with r): the CI fix starts
	g.Manual = true
	v, work, _ = DecideOpen(g)
	wantVerdict(t, v, OpenFixing, "starts a CI fix of required check Completion at a1a1a1a")
	if len(work) != 1 || work[0].Kind != ItemCI {
		t.Errorf("work %v, want the CI fix", work)
	}
}

// Red required CI on your own PR of a manual repository whose head magnum
// reviewed (you asked with r), which no CI fix takes since the check fails
// on the base too, keeps the words any other repository's verdict has: it
// does not say the CI fix waits for magnum's review, which stands, and its
// reason stays the one no CI fix takes. Mutant: ci-sum-cut (ciFixSay's
// manual branch without its check that no review stands).
func TestARedCIInAManualRepositoryMagnumReviewedKeepsTodaysWords(t *testing.T) {
	f := ciFailedFacts()
	f.Manual = true
	f.CIFix.Base = CIBaseFailed
	v, work, _ := DecideOpen(f)
	wantNeedsCI(t, v, work, "required check Completion failed at a1a1a1a, and on main at c0c0c0c too: magnum fixes only a check that "+
		"passes on the base")
	if strings.Contains(v.Why, "waits for magnum's review") {
		t.Errorf("why %q names a wait for a review that stands", v.Why)
	}
	for _, n := range v.Needs {
		if n.Reason != ReasonCIYours {
			t.Errorf("need %+v: want %s", n, ReasonCIYours)
		}
	}
}

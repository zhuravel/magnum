package engine

import (
	"testing"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// Every need of a verdict carries its typed reason, which the factory's
// screens read your move from (fixwork.OpenNeed.Reason): the rows of the
// needs the engine's look makes itself, in openStart, a start the fix job
// refused (kind loop, fixwork.ReasonRefused) as it refuses it ("nothing to
// fix", where the look and the job disagree) and while that refusal stands
// at the same fingerprint. fixwork's test of this name has a row per rule of
// DecideOpen.
func TestEveryNeedOfTheVerdictCarriesItsReason(t *testing.T) {
	h, _ := openHarness(t, findings(map[string]int{}, "COMMENTED"))
	h.tick() // reviewed clean, with nothing open on GitHub
	pr := h.wantState(2, store.PRReviewed)
	fp := openPrint(pr)
	var l openLedger
	want := func(name string, v OpenVerdict) {
		t.Helper()
		if v.Verdict != OpenNeedsYou || len(v.Needs) == 0 {
			t.Fatalf("%s: verdict %s %q, needs %+v; want the refused start to need you", name, v.Verdict, v.Why, v.Needs)
		}
		if n := v.Needs[len(v.Needs)-1]; n.Kind != "loop" || n.Reason != fixwork.ReasonRefused {
			t.Errorf("%s: need %+v, want kind loop for %s", name, n, fixwork.ReasonRefused)
		}
	}
	start := func() OpenVerdict {
		return h.e.openStart(h.ctx, h.repo(), pr, &l, OpenVerdict{Verdict: OpenFixing, Head: pr.HeadSHA}, []openItem{personThread(4100)}, FixState{}, fp, false)
	}
	want("the fix job's refusal", start())
	if l.Refused != fp {
		t.Fatalf("refused at %q, want the fingerprint %q", l.Refused, fp)
	}
	want("the refusal that stands", start())
	if n := len(h.fixRuns(pr.ID)); n != 0 {
		t.Errorf("fix runs = %d, want none", n)
	}
}

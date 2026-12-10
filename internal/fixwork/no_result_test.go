package fixwork

import (
	"testing"
	"time"
)

// A review of magnum's posted at the head whose run stored no result
// (Facts.NoResult: its judge ended its turn without the result file) is no
// "no review stands" (a PR waited 21 hours on that, 2026-12-10): the look asks
// magnum's forced re-review of the head and waits for it, never needs you
// and never calls it clean. It asks once per head: while that re-review
// has not posted (the same run, within magnum_late_after of the ask) the
// PR waits; a re-review that posted again with no result, or one that never
// came, needs you as before.
func TestAPostedReviewWithNoResultIsReReviewedOncePerHead(t *testing.T) {
	asked := func(f *Facts, head, run string, ago time.Duration) {
		f.Ledger.NoResult = NoResultAsk{Head: head, Run: run, At: openNow.Add(-ago)}
	}
	for name, c := range map[string]struct {
		edit     func(f *Facts)
		verdict  string
		reReview bool
	}{
		"not asked yet":                       {func(*Facts) {}, OpenWaits, true},
		"asked at an older head":              {func(f *Facts) { asked(f, fixPushed, "r-old", time.Minute) }, OpenWaits, true},
		"asked, the re-review not posted yet": {func(f *Facts) { asked(f, fixHead, "r-bare", time.Minute) }, OpenWaits, false},
		"asked, the re-review never came":     {func(f *Facts) { asked(f, fixHead, "r-bare", 3*time.Hour) }, OpenNeedsYou, false},
		"asked, the re-review posted with no result again": {func(f *Facts) { asked(f, fixHead, "r-before", time.Minute) },
			OpenNeedsYou, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := idleFacts()
			f.Sum, f.NoResult = nil, "r-bare"
			c.edit(&f)
			v, _, _ := DecideOpen(f)
			if v.Verdict != c.verdict || v.ReReview != c.reReview {
				t.Fatalf("verdict = %s %q (re-review %v), want %s (re-review %v)", v.Verdict, v.Why, v.ReReview, c.verdict, c.reReview)
			}
			switch c.verdict {
			case OpenWaits:
				wantVerdict(t, v, OpenWaits, "magnum re-reviews a1a1a1a: its posted review of it carries no result")
				if len(v.Needs) != 0 {
					t.Errorf("needs = %+v, want none", v.Needs)
				}
			case OpenNeedsYou:
				if len(v.Needs) != 1 || v.Needs[0].Reason != ReasonNoReview {
					t.Errorf("needs = %+v, want magnum's no_review", v.Needs)
				}
			}
		})
	}
}

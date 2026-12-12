package cli

import (
	"encoding/json"
	"testing"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
)

// The board's row of a PR whose strict review magnum holds for you names
// the hold's scope and the head it reviews, which P's question binds; a PR
// without a hold names none, and neither does one whose row cannot be
// posted (a relative review file).
func TestTheBoardRowOfAHeldReviewNamesItsScopeAndHead(t *testing.T) {
	h := newActHarness(t)
	hold := func(n int, file string) {
		pr := h.seedPR("talkable/talkable", n, store.PRNeedsAttention)
		b, err := json.Marshal(engine.ScopeHold{Run: "r-1", Round: 1, Head: "abcdef1234", Identity: "talkable-app", Judge: "codex-judge",
			Scope: "split", ReviewFile: file, Post: []string{"/opt/magnum/bin/magnum", "post-review", "--review", file}})
		if err != nil {
			t.Fatal(err)
		}
		for key, v := range map[string]string{engine.KVPRScopeHold(pr.ID): string(b), engine.KVPRAttention(pr.ID): attention.KindReviewHeld} {
			if err := h.st.SetKV(h.ctx, key, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	hold(12520, "/state/reviews/talkable/talkable/12520/review.json")
	hold(12521, "reviews/review.json")
	h.seedPR("talkable/talkable", 12522, store.PRReviewed)
	rows := boardRowsOf(t, h)
	if r := rows[12520]; r.HeldReview != "split" || r.HeldReviewHead != "abcdef1234" {
		t.Errorf("#12520: held review %q on %q, want split on abcdef1234", r.HeldReview, r.HeldReviewHead)
	}
	for _, n := range []int{12521, 12522} {
		if r := rows[n]; r.HeldReview != "" || r.HeldReviewHead != "" {
			t.Errorf("#%d: held review %q on %q, want none", n, r.HeldReview, r.HeldReviewHead)
		}
	}
}

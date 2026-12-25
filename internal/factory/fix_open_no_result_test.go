package factory

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/incidents"
)

// A PR whose review of magnum's at the head was posted but stored no result
// (FixLook.NoResult) gets magnum's forced re-review of the head from the
// look, once per head, and waits for it, instead of "no review of magnum's
// stands", which needed you (a PR waited 21 hours on it): the
// next look asks none again, and a new head gets its own.
func TestTheLookReReviewsAPostedReviewWithNoResultOncePerHead(t *testing.T) {
	r := newLookRig(t)
	r.edit(shopPR, func(l *FixLook) { l.Stands, l.NoResult = nil, "r-bare" })
	r.look()
	r.look()
	reqs := r.reqs.ofKind(engine.ReqReview)
	if len(reqs) != 1 {
		t.Fatalf("review requests = %+v, want one", reqs)
	}
	var p engine.ReviewPayload
	if err := json.Unmarshal([]byte(reqs[0].payload), &p); err != nil || p.Repo != shopPR.Repo || p.Number != shopPR.Number || p.FixRef != nil || p.Asker != incidents.ByFactory {
		t.Errorf("the request %s (%v), want a plain review of the PR", reqs[0].payload, err)
	}
	if l := r.ledger(); l.NoResult.Head != headA || l.NoResult.Run != "r-bare" {
		t.Errorf("the ledger's ask = %+v, want the head and the run", l.NoResult)
	}
	v, ok := r.verdictOf(shopPR)
	if !ok || v.Verdict != fixwork.OpenWaits || !strings.Contains(v.Why, "magnum re-reviews aaaaaaa") {
		t.Errorf("verdict = %+v, want it to wait for magnum's re-review", v)
	}
	if evs := r.events(0, "fix.open_no_result"); len(evs) != 1 {
		t.Errorf("fix.open_no_result = %+v, want one", evs)
	}

	headB := strings.Repeat("b", 40)
	r.edit(shopPR, func(l *FixLook) { l.PR.HeadSHA, l.PR.ReviewedSHA = headB, new(headB) })
	r.look()
	if n := len(r.reqs.ofKind(engine.ReqReview)); n != 2 {
		t.Errorf("review requests = %d after the head moved, want a second one", n)
	}
}

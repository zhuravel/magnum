package factory

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The status rule says the daemon's newest answer to a request of yours,
// a late refusal too, red (FlashFailed) with what was refused and why, and
// the fix kinds' answers as well as the tasks'; a request the CLI withdrew
// itself, no daemon answering its wake-up, failed and was refused by
// nobody. Before, the rule said the done answers of eight task kinds alone:
// a refusal after the screen's wait, and every fix kind, were never news.
func TestTheStatusRuleSaysALateRefusal(t *testing.T) {
	r := newScreenRig(t)
	answer := func(ago time.Duration, kind string, payload any, state, result string) {
		t.Helper()
		r.at(ago)
		id, err := r.reg.EnqueueRequest(r.ctx, kind, payload)
		if err == nil {
			err = r.reg.CompleteRequest(r.ctx, id, state, result)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	answer(4*time.Minute, ReqStart, StartPayload{Text: "PR-12345"}, registry.RequestDone, "started PR-12345 as task 1: feature in example/talkable")
	answer(3*time.Minute, ReqRetry, RetryPayload{TaskID: 1}, registry.RequestFailed, "PR-12345 is active: nothing to retry\nmore")
	d := r.data(screenNow)
	if want := clock(screenNow.Add(-3*time.Minute)) + " retry refused: PR-12345 is active: nothing to retry"; d.Flash != want || !d.FlashFailed {
		t.Errorf("flash %q (failed %v), want %q, failed", d.Flash, d.FlashFailed, want)
	}
	answer(2*time.Minute, ReqFixCI, FixCIPayload{PRRef: PRRef{Repo: "example/talkable", Number: 4602}}, registry.RequestDone,
		"example/talkable#4602: the CI fix starts")
	if d := r.data(screenNow); d.Flash != clock(screenNow.Add(-2*time.Minute))+" example/talkable#4602: the CI fix starts" || d.FlashFailed {
		t.Errorf("flash %q (failed %v), want the CI fix's answer, not failed", d.Flash, d.FlashFailed)
	}
	answer(time.Minute, ReqMergeParent, MergeParentPayload{PRRef: PRRef{Repo: "example/talkable", Number: 4602}}, registry.RequestFailed,
		WithdrawnResult)
	if want := clock(screenNow.Add(-time.Minute)) + " parent merge failed: " + WithdrawnResult; r.data(screenNow).Flash != want {
		t.Errorf("flash %q, want %q", r.data(screenNow).Flash, want)
	}
}

package cli

import (
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// A paused PR waits for its tool's pause only until the dispatch says that
// something else holds it: "waiting for the tool pause to end" stood there
// for days with the login back.
func TestAPausedPRNamesWhatHoldsIt(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 12, store.PRPaused)
	const old, gate = "waiting for the tool pause to end", "judge sits on its login error and must restart first"
	line := func() (next, msg, fix string) {
		t.Helper()
		var r statusReport
		if err := statusGatherPRs(h.ctx, statusDeps{Store: h.st}, h.now, &r); err != nil {
			t.Fatal(err)
		}
		if len(r.Attention) != 1 {
			t.Fatalf("attention = %+v, want the paused PR", r.Attention)
		}
		return statusNextWithGate(h.ctx, h.st, pr, h.now), r.Attention[0].Message, r.Attention[0].Fix
	}
	if next, _, fix := line(); next != old || fix != "resumes with a continue prompt when the tool pause ends" {
		t.Fatalf("paused with no gate: %q, fix %q", next, fix)
	}
	if err := h.st.SetKV(h.ctx, store.KVPRGate(pr.ID), gate); err != nil {
		t.Fatal(err)
	}
	if next, msg, fix := line(); next != "paused, waiting: "+gate || msg != "paused: "+gate || fix != "the round goes on once that is over" {
		t.Fatalf("held by a gate: next %q, message %q, fix %q", next, msg, fix)
	}
}

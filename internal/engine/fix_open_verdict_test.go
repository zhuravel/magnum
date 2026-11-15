package engine

// The verdict's tests moved to internal/fixwork's open_test.go with
// decideOpen (DECISIONS "The factory's open verdict"); the fixtures here
// stay for the engine's tests that still use them.

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// openNow is the look's time in the verdict tests.
var openNow = time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)

// idleFacts are the facts of an own PR on which everything holds: magnum
// reviewed its head an hour ago and found nothing, a colleague approved,
// the read is whole, nothing is open and the settle passed. decideOpen
// says idle; each test takes one thing away.
func idleFacts() openFacts {
	head := fixHead
	activity := openNow.Add(-30 * time.Minute)
	return openFacts{
		Now: openNow,
		PR: store.PR{ID: 2, Number: 2, URL: prPage, HeadSHA: head, ReviewedSHA: &head, State: store.PRReviewed, HeadChangedAt: openNow.Add(-time.Hour),
			ActivityAt: &activity, ReviewGate: &store.ReviewGate{Decision: "APPROVED"}},
		Sum:    &store.ReviewSummary{RunID: "r1", ReviewID: 101, SHA: head, URL: prPage + "#pullrequestreview-101", At: openNow.Add(-50 * time.Minute)},
		Whole:  true,
		Settle: openSettle{Quiet: 3 * time.Minute, Max: 20 * time.Minute, Late: 2 * time.Hour, HandsOff: 30 * time.Minute, MaxLoops: 3},
		Ledger: openLedger{FixerHeads: []string{head}},
	}
}

// personThread is a colleague's unanswered thread item.
func personThread(id int64) openItem {
	return openItem{Key: threadKey(id, id), Class: classPerson, Kind: itemThread, URL: prPage + "#discussion_r" + itoa(id)}
}

// wantVerdict fails unless v is verdict and its why holds why.
func wantVerdict(t *testing.T, v OpenVerdict, verdict, why string) {
	t.Helper()
	if v.Verdict != verdict || !strings.Contains(v.Why, why) {
		t.Errorf("verdict = %s %q, want %s %q", v.Verdict, v.Why, verdict, why)
	}
}

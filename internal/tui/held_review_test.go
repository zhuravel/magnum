package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/attention"
)

// heldReviewAttention is the attention of PR #5's strict review that
// magnum holds for you, as the board's row has it.
const heldReviewAttention = "review held: split: the strict review at abcdef1 asks the author for a split plan; nothing is posted until " +
	"you press P on the board (T edits it with the judge)"

// heldReviewBoard is the board with PR #5 needing you for the strict
// review magnum holds with scope split on abcdef1234 (edit, when not nil,
// changes the row further).
func heldReviewBoard(t *testing.T, edit func(r *PRBoardRow)) (prBoardModel, *fakeActions) {
	t.Helper()
	return fixBoard(t, func(r *PRBoardRow) {
		r.State, r.AttentionKind, r.LastError = "needs_attention", attention.KindReviewHeld, heldReviewAttention
		r.HeldReview, r.HeldReviewHead = "split", "abcdef1234"
		if edit != nil {
			edit(r)
		}
	})
}

// A PR whose strict review magnum holds waits on you as "review held:
// split", the words naming the PR and what the review asks, where any
// other attention says "needs you" and why; the board's pill says "held".
func TestAHeldReviewWaitsOnYouAsReviewHeld(t *testing.T) {
	held := reviewRow(5, "Coupon export")
	held.State, held.AttentionKind, held.LastError, held.AttentionSince = "needs_attention", attention.KindReviewHeld, heldReviewAttention, boardNow
	held.HeldReview = "split"
	got := ReviewNeeds([]PRBoardRow{held})
	if len(got) != 1 {
		t.Fatalf("ReviewNeeds = %+v, want the held review", got)
	}
	g := got[0]
	if g.Wait != "review held: split" || g.Line != "example/shop#5 review held: split" || !g.Since.Equal(boardNow) ||
		!strings.HasPrefix(g.Words, "example/shop#5 needs you: ") || !strings.Contains(g.Words, "magnum: "+heldReviewAttention) {
		t.Errorf("the held review's item = %+v", g)
	}
	m, _ := heldReviewBoard(t, nil)
	if line := lineWith(t, viewOf(m), "#5"); !strings.Contains(line, "held") {
		t.Errorf("the row = %q, want the attention pill's held", line)
	}
}

// P on a row with a held review asks before it posts it, naming the head
// the post is bound to, and y posts it on that head as the daemon's
// request: no merge of the base is planned. A round in flight refuses it
// before asking.
func TestPOnAHeldReviewAsksAndPostsItOnItsHead(t *testing.T) {
	const want = "Post the review held: split of talkable#5 at abcdef1 as magnum's identity for the PR? A push since refuses it"
	m, act := heldReviewBoard(t, nil)
	m, _ = send(t, m, keyMsg("P"))
	if m.confirm == nil || m.confirm.question != want || len(act.calls) != 0 {
		t.Fatalf("P asked %+v, ran %v; want %q", m.confirm, act.calls, want)
	}
	if c, _ := send(t, m, keyMsg("n")); len(act.calls) != 0 || c.confirm != nil {
		t.Errorf("n acted or left the question up: %v", act.calls)
	}
	_, _ = boardAct(t, m, "y")
	if !slices.Equal(act.calls, []string{"post held review talkable/talkable#5 at abcdef1234"}) {
		t.Errorf("y called %v, want the post of the held review on its head", act.calls)
	}

	m, act = heldReviewBoard(t, func(r *PRBoardRow) { r.State = "reviewing" })
	m, _ = send(t, m, keyMsg("P"))
	if m.confirm != nil || len(act.calls) != 0 {
		t.Errorf("P during a round asked %+v, ran %v", m.confirm, act.calls)
	}
	mustContain(t, viewOf(m), "talkable#5: round in progress")
}

// T asks before it has the held review's judge edit it, and y sends the
// request; T on a row without a held review says why before asking.
func TestTAsksBeforeTheJudgeEditsTheHeldReview(t *testing.T) {
	const want = "Edit the review held: split of talkable#5 with its judge? Its pane opens; the judge rewrites the review and posts nothing (P posts it)"
	m, act := heldReviewBoard(t, nil)
	m, _ = send(t, m, keyMsg("T"))
	if m.confirm == nil || m.confirm.question != want || len(act.calls) != 0 {
		t.Fatalf("T asked %+v, ran %v; want %q", m.confirm, act.calls, want)
	}
	_, _ = boardAct(t, m, "y")
	if !slices.Equal(act.calls, []string{"edit held review talkable/talkable#5"}) {
		t.Errorf("y called %v, want the edit of the held review", act.calls)
	}

	m, act = fixBoard(t, nil)
	m, _ = send(t, m, keyMsg("T"))
	if m.confirm != nil || len(act.calls) != 0 {
		t.Errorf("T without a held review asked %+v, ran %v", m.confirm, act.calls)
	}
	mustContain(t, viewOf(m), "magnum holds no review of talkable#5: T edits a held strict review with its judge")
}

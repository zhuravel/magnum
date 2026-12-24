package fixwork

import (
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The factory's seen note (internal/factory/seen_notes.go; DECISIONS "A
// finding nobody works on gets a seen note") is a reply of the PR's
// reviewing identity with the reply marker of kind ack and no fix marker.
// The fix loop's readers of magnum's threads must read a thread that holds
// it exactly as they read the thread without it, so that a note starts no
// fix cycle: the loop of 2026-12-21, whose fixes and re-reviews fed each
// other cycle after cycle, must not come back through a reply.

// seenNotePage is the page of example/app#7, the PR of this test.
const seenNotePage = "https://github.com/example/app/pull/7"

// seenNoteThread is a thread rev-ann[bot], magnum's reviewing identity on
// example/app#7, started in review 101 at at with the finding body; with
// note, the factory's seen note follows it ten minutes later.
func seenNoteThread(id int64, body string, at time.Time, note bool) github.Thread {
	th := github.Thread{ID: "PRRT_seen", Path: "app/total.rb", Line: 4, OriginalLine: 4, DiffSide: "RIGHT",
		Comments: []github.ThreadComment{{ID: id, AuthorLogin: "rev-ann", AuthorType: "Bot", AuthorAssociation: "NONE", Body: body,
			URL: seenNotePage + "#discussion_r" + itoa(id), CreatedAt: at, ReviewID: 101}}}
	if note {
		th.Comments = append(th.Comments, github.ThreadComment{ID: id + 1, AuthorLogin: "rev-ann", AuthorType: "Bot", AuthorAssociation: "NONE",
			Body: "**Fix loop:** seen, not fixed yet. Not worked on now: the loop waits for the author's decision on another finding of this PR.\n\n" +
				postreview.ReplyMarker("seen-101", postreview.ReplyAck),
			URL: seenNotePage + "#discussion_r" + itoa(id+1), CreatedAt: at.Add(10 * time.Minute)})
	}
	return th
}

func TestASeenNoteLeavesTheFindingOpen(t *testing.T) {
	const (
		reviewer = "rev-ann[bot]"
		author   = "zhuravel"
		finding  = "**[P2] The total changes for old orders**\n\n**Fix**: keep the old total, or round it. This is the author's call."
	)
	posted := itemsAt.Add(-5 * time.Minute) // the review's comments come just before its summary
	bare, noted := seenNoteThread(7001, finding, posted, false), seenNoteThread(7001, finding, posted, true)
	own := []string{reviewer}
	isOwn := func(login, typ string) bool { return github.SameAccount(github.Account(login, typ), reviewer) }
	byAuthor := func(login, typ string) bool { return github.SameAccount(github.Account(login, typ), author) }
	never := func(time.Time) bool { return false }
	// The review that posted the finding: a blocking one, handed to a loop that finished.
	sum := &store.ReviewSummary{RunID: "r1", ReviewID: 101, SHA: fixHead, URL: seenNotePage + "#pullrequestreview-101", At: itemsAt,
		Counts: [4]int{0, 0, 1, 0}, Event: "REQUEST_CHANGES", Verdict: store.VerdictBlocking}

	t.Run("not answered, no rebuttal", func(t *testing.T) {
		mine := MagnumThreadsOf([]github.Thread{noted}, own, author)
		if len(mine) != 1 {
			t.Fatalf("magnum's threads = %+v, want the one thread", mine)
		}
		if mt := mine[0]; mt.Answered || !mt.AnsweredAt.IsZero() || mt.Rebuttal || mt.AnsweredSince(posted) {
			t.Errorf("the thread with a seen note reads answered %v (at %v), rebuttal %v; want neither: the note answers nothing and argues nothing",
				mt.Answered, mt.AnsweredAt, mt.Rebuttal)
		}
	})

	t.Run("the call stays open", func(t *testing.T) {
		call := posted.Add(5 * time.Minute) // the fixer's call, before the note
		if !CallOpen(noted.Comments, call, byAuthor, isOwn) {
			t.Error("the fixer's call reads closed under a seen note, want it open: the note carries no fix marker")
		}
		open, decision := DecisionIn(noted.Comments, call, byAuthor, isOwn, never)
		if !open || decision != nil {
			t.Errorf("the call under a seen note: open %v, decision %+v; want it open with no decision of the author's", open, decision)
		}
		// The author's word after the note is still their decision.
		decided := noted
		decided.Comments = append(slices.Clone(noted.Comments), github.ThreadComment{ID: 7003, AuthorLogin: author, AuthorType: "User",
			AuthorAssociation: "OWNER", Body: "Keep the old total.", URL: seenNotePage + "#discussion_r7003", CreatedAt: posted.Add(time.Hour)})
		if open, decision := DecisionIn(decided.Comments, call, byAuthor, isOwn, never); !open || decision == nil || decision.ID != 7003 {
			t.Errorf("the author's reply after the note: open %v, decision %+v; want it read as the decision", open, decision)
		}
		// The look's file names the call the same way with and without the note.
		calls := map[int64]time.Time{7001: call}
		read := func(th github.Thread) ExternalItems {
			x, _ := ExternalOf(ExternalInput{Threads: []github.Thread{th}, CommentsComplete: true, Author: author, Own: own, Calls: calls, AppFixer: true})
			return x
		}
		if a, b := read(bare), read(noted); !a.Called[7001] || !b.Called[7001] || len(b.Decisions) != 0 || len(b.Threads) != 0 {
			t.Errorf("the called thread: without the note %+v, with it %+v; want the call open in both and no decision", a, b)
		}
	})

	t.Run("no answer for the next review", func(t *testing.T) {
		for name, th := range map[string]github.Thread{"without the note": bare, "with the note": noted} {
			now := ThreadsNowOf([]github.Thread{th}, reviewer, true, nil)
			if got, ok := now[7001]; !ok || got.Resolved || got.Answer != "" {
				t.Errorf("%s: the thread now is %+v (found %v), want it open with no answer", name, got, ok)
			}
		}
	})

	t.Run("no new fix work", func(t *testing.T) {
		items := func(th github.Thread, handed bool, optional map[int64]bool) []string {
			read := LookReadOf(ExternalInput{Threads: []github.Thread{th}, CommentsComplete: true, Author: author, Own: own})
			return itemKeys(OpenItemsOf(ItemsInput{Read: read, Sum: sum, Handed: handed, Head: fixHead, Optional: optional}))
		}
		for _, tc := range []struct {
			name     string
			handed   bool
			optional map[int64]bool
		}{
			{name: "a review no loop was handed"},
			{name: "a review a finished loop was handed", handed: true},
			{name: "an optional call in the thread", handed: true, optional: map[int64]bool{7001: true}},
		} {
			without, with := items(bare, tc.handed, tc.optional), items(noted, tc.handed, tc.optional)
			if !slices.Equal(without, with) {
				t.Errorf("%s: the items are %v without the note and %v with it; want the same: the note is no work and hides none", tc.name, without, with)
			}
		}
		// The P3 the review keeps optional stays out of the work with the note as without it.
		p3 := "**[P3] A crafted amount shows a long error (optional, no reply needed)**\n\n**Fix**: clip it. This is the author's call."
		p3sum := *sum
		p3sum.Counts, p3sum.Event, p3sum.Verdict = [4]int{0, 0, 0, 1}, "COMMENT", store.VerdictNonBlocking
		for _, note := range []bool{false, true} {
			mine := MagnumThreadsOf([]github.Thread{seenNoteThread(7001, p3, posted, note)}, own, author)
			optional := map[int64]bool{7001: true}
			if ReviewWork(p3sum, OptionalSplit(mine, &p3sum, optional), false) {
				t.Errorf("with the note %v: the review of one optional call is fix work, want none", note)
			}
			if n := OpenOptionalIn([]OptionalCall{{Thread: 7001, At: posted.Add(5 * time.Minute)}}, mine); n != 1 {
				t.Errorf("with the note %v: %d optional calls wait, want the one: the note is no answer to it", note, n)
			}
		}
	})

	// The same words under the fix marker are the fixer's answer: the marker,
	// not the words, is what the readers go by, so the note never carries it.
	t.Run("the fix marker would answer it", func(t *testing.T) {
		marked := seenNoteThread(7001, finding, posted, true)
		marked.Comments[1].Body = "**Fix loop:** seen, not fixed yet.\n\n" + postreview.FixReplyMarker
		if mine := MagnumThreadsOf([]github.Thread{marked}, own, author); len(mine) != 1 || !mine[0].Answered {
			t.Errorf("a fix-marked note reads %+v, want answered: this is the reply the seen note must never be", mine)
		}
	})
}

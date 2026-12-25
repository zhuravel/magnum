package postreview

import (
	"testing"

	"github.com/zhuravel/magnum/internal/github"
)

// The factory's push note stands in a reviewer's thread before anyone
// answered it, by the same App magnum comment and magnum fix-reply post as.
// A reply after it goes out, one that is there already is found, before and
// after the note, and the note's own id names its thread.
func TestAReplyAfterAPushNoteStillPosts(t *testing.T) {
	const text = "Fixed in a1b2c3d: the total skips discounts."
	note := func(id int64) fakeComment { return app(id, github.PushNote([]string{"a1b2c3d4e5f6"})) }
	for _, to := range []int64{11, 12} {
		w, _ := commentWorld(t)
		w.threads = []fakeThread{thread(rev(11, "The total is wrong."), note(12))}
		if out, _ := w.runComment(copts(to), text); out.Status != StatusPosted || len(w.replies) != 1 || w.replies[0].CommentID != 11 {
			t.Errorf("magnum comment --reply-to %d: outcome = %+v, replies %+v; want one in the thread of 11", to, out, w.replies)
		}
		w = newWorld(t)
		w.threads = []fakeThread{thread(rev(11, "The total is wrong."), note(12))}
		if out := w.runFixReply(fixOpts(to), text); out.Status != StatusReplied || len(w.replies) != 1 || w.replies[0].CommentID != 11 {
			t.Errorf("magnum fix-reply --comment %d: outcome = %+v, replies %+v; want one in the thread of 11", to, out, w.replies)
		}
	}

	w, _ := commentWorld(t)
	w.threads = []fakeThread{thread(rev(11, "The total is wrong."), app(12, text+"\n\n"+CommentMarker), note(13))}
	if out, _ := w.runComment(copts(11), text); out.Status != StatusAlreadyPosted || w.writes() != 0 {
		t.Errorf("a retry after a note: outcome = %+v, %d writes; want the reply found", out, w.writes())
	}
}

// A push note after the App's conversation comment is no new round: it is
// the App's own, so the same comment again is a retry's.
func TestCommentTakesAPushNoteForNoNewRound(t *testing.T) {
	const text, later = "Addressed the review, please take another look.", "2026-10-06T13:00:00Z"
	w, _ := commentWorld(t)
	w.issueComments = []fakeComment{{ID: 77, Author: "fixer-app", Bot: true, Body: text + "\n\n" + CommentMarker, At: "2026-10-06T12:00:00Z"}}
	w.nodes = []node{{ID: 902, Author: "fixer-app", Bot: true, At: later}}
	w.threads = []fakeThread{thread(rev(11, "The total is wrong."),
		fakeComment{ID: 12, Author: "fixer-app", Bot: true, At: later, Review: 902, Body: github.PushNote([]string{"a1b2c3d4e5f6"})})}
	if out, _ := w.runComment(copts(0), text); out.Status != StatusAlreadyPosted || w.writes() != 0 {
		t.Errorf("a push note after the comment: outcome = %+v, %d writes; want 77 found", out, w.writes())
	}
}

package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The factory's seen note (internal/factory/seen_notes.go; DECISIONS "A
// finding nobody works on gets a seen note") is a reply of the PR's
// reviewing identity in its own thread. The poll counts no reply of
// magnum's own logins, so the note is no pending reply and starts no reply
// round; the same reply by the fixer's App or as the author would start
// one, and the factory reads that round's review as a new one (the loop of
// fixes and reviews of 2026-12-21 must not come back through a reply). On
// example/app#7 by zhuravel, reviewed as rev-ann[bot], with the fixer App
// fixer-app[bot].
func TestASeenNoteIsNoReply(t *testing.T) {
	const reviewer, fixer = "rev-ann[bot]", "fixer-app[bot]"
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	// note is a reply by by in one of the reviewer's threads: a review of one
	// inline comment that answers the thread's first comment.
	note := func(by string, bot bool, association string) github.Remark {
		return github.Remark{Review: true, At: at, Author: by, Bot: bot, Association: association, Answers: []string{reviewer}, AnswersKnown: true,
			Comments: 1}
	}
	for name, c := range map[string]struct {
		remarks []github.Remark
		want    []store.Reply
	}{
		"the fix loop's seen note": {[]github.Remark{note(reviewer, true, "NONE")}, []store.Reply{}},
		"six seen notes of one tick": {slices.Repeat([]github.Remark{note(reviewer, true, "NONE")}, 6),
			[]store.Reply{}},
		// What the note must never be: the same reply by the fixer App or as
		// the author is a pending reply, and a reply round's start.
		"the same reply by the fixer App": {[]github.Remark{note(fixer, true, "NONE")}, []store.Reply{{At: at, By: fixer, Thread: true}}},
		"the same reply as the author":    {[]github.Remark{note("zhuravel", false, "OWNER")}, []store.Reply{{At: at, By: "zhuravel", Thread: true}}},
		"the author's answer after the note": {[]github.Remark{note(reviewer, true, "NONE"), note("zhuravel", false, "OWNER")},
			[]store.Reply{{At: at, By: "zhuravel", Thread: true}}},
	} {
		t.Run(name, func(t *testing.T) {
			d := github.PRDetails{AuthorLogin: "zhuravel", AuthorType: "User", Remarks: c.remarks}
			if got := repliesOf(d, []string{reviewer}, []string{fixer}); !slices.EqualFunc(got, c.want, store.Reply.Equal) {
				t.Fatalf("replies = %+v, want %+v", got, c.want)
			}
		})
	}
}

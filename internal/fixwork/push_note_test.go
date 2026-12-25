package fixwork

import (
	"reflect"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
)

// The factory's push note (internal/factory/push_notes.go; DECISIONS "A
// pushed commit that changes the lines of a reviewer's comment gets a note
// in its thread") is the fixer App's reply in another reviewer's thread. It
// answers nothing: github.Client gives the thread without it, and the fix
// loop's readers read the thread as before it, so the loop still answers
// the reviewer and a record that accepted the reviewer's word still holds.
func TestAPushNoteLeavesAReviewersThreadAsItWas(t *testing.T) {
	const page = "https://github.com/example/app/pull/7"
	at := itemsAt
	word := func(id int64, login, typ, association, body string, at time.Time) github.ThreadComment {
		return github.ThreadComment{ID: id, AuthorLogin: login, AuthorType: typ, AuthorAssociation: association, Body: body,
			URL: page + "#discussion_r" + itoa(id), CreatedAt: at}
	}
	thread := func(cs ...github.ThreadComment) github.Thread {
		return github.Thread{ID: "PRRT_ann", Path: "app/total.rb", OriginalLine: 4, DiffSide: "RIGHT", Outdated: true, CommentCount: len(cs), Comments: cs}
	}
	asked := word(7001, "rev-ann", "User", "MEMBER", "The total is wrong.", at)
	note := word(7002, "fixer-app", "Bot", "NONE", github.PushNote([]string{"a1b2c3d4e5f6"}), at.Add(time.Hour))
	in := func(th github.Thread) ExternalInput {
		return ExternalInput{Threads: []github.Thread{th}, CommentsComplete: true, Author: "zhuravel", Own: []string{"magnum-app[bot]", "fixer-app[bot]"},
			AppFixer: true}
	}
	bare, noted := in(thread(asked)), in(thread(asked, note).WithoutPushNotes())
	was, _ := ExternalOf(bare)
	now, _ := ExternalOf(noted)
	if len(was.Threads) != 1 || was.Threads[0].Answered || !reflect.DeepEqual(was, now) {
		t.Errorf("the fixer's items are %+v with the note, want them as without it: %+v", now, was)
	}
	if a, b := LookReadOf(bare), LookReadOf(noted); !reflect.DeepEqual(a, b) {
		t.Errorf("the look reads %+v with the note, want %+v", b, a)
	}
	keys := func(x ExternalInput) []string {
		return itemKeys(OpenItemsOf(ItemsInput{Read: LookReadOf(x), Head: fixHead}))
	}
	if a, b := keys(bare), keys(noted); len(a) == 0 || !reflect.DeepEqual(a, b) {
		t.Errorf("the open items are %v with the note, want %v", b, a)
	}

	// The note as a plain comment would have closed the thread: what the
	// split protects from.
	raw := in(thread(asked, note))
	if x, _ := ExternalOf(raw); reflect.DeepEqual(x, was) {
		t.Error("the note as a comment changes nothing: this test proves nothing")
	}
}

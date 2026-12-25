package pipeline

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
)

// The factory's seen note (internal/factory/seen_notes.go; DECISIONS "A
// finding nobody works on gets a seen note") is a reply the PR's reviewing
// identity posts in its own thread, with the reply marker of kind ack. A
// re-review's judge gets it in its threads file: these tests pin what that
// data says of it, on example/app#7 reviewed as rev-ann[bot] for zhuravel.

// seenNoteBody is a seen note as the factory posts it for review 101.
const seenNoteBody = "**Fix loop:** seen, not fixed yet. Not worked on now: the loop waits for the author's decision on another finding of this PR.\n\n" +
	"<!-- magnum:reply run=seen-101 kind=ack -->"

// seenNoteComment is a comment of example/app#7's thread by login (typ its
// GraphQL type), a minute after the one before it.
func seenNoteComment(id int64, login, typ, body string) github.ThreadComment {
	return github.ThreadComment{ID: id, AuthorLogin: login, AuthorType: typ, Body: body,
		URL: fmt.Sprintf("https://github.com/example/app/pull/7#discussion_r%d", id), CreatedAt: t0.Add(time.Duration(id) * time.Minute)}
}

// seenNoteRound is a round of example/app#7 as rev-ann[bot], with the PR's
// former logins.
func seenNoteRound(former ...string) *round {
	return &round{in: RoundInput{FormerLogins: former}, login: "rev-ann[bot]", expectBot: true}
}

func TestASeenNoteIsNoRebuttal(t *testing.T) {
	finding := seenNoteComment(1, "rev-ann", "Bot", "**[P2] The total changes for old orders**\n\nmore")
	note := seenNoteComment(2, "rev-ann", "Bot", seenNoteBody)
	rebuttal := func(id int64) github.ThreadComment {
		return seenNoteComment(id, "rev-ann", "Bot", "The old orders still change at the head.\n\n"+postreview.ReplyMarker("r9", postreview.ReplyRebuttal))
	}
	author := func(id int64) github.ThreadComment {
		return seenNoteComment(id, "zhuravel", "User", "Not a bug: they are frozen.")
	}
	for _, tc := range []struct {
		name      string
		comments  []github.ThreadComment
		rebuttals int
		stop      bool
	}{
		{name: "the note alone", comments: []github.ThreadComment{finding, note}},
		{name: "the note, then the author's reply", comments: []github.ThreadComment{finding, note, author(3)}},
		{name: "the note and one rebuttal", comments: []github.ThreadComment{finding, note, author(3), rebuttal(4), author(5)}, rebuttals: 1},
		{name: "the note and two rebuttals", comments: []github.ThreadComment{finding, note, author(3), rebuttal(4), author(5), rebuttal(6), author(7)},
			rebuttals: 2, stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := seenNoteRound().ownThreads([]github.Thread{{ID: "T_seen", Path: "app/total.rb", Line: 4, Comments: tc.comments}})
			if len(got) != 1 {
				t.Fatalf("threads = %+v, want the one thread", got)
			}
			if got[0].Rebuttals != tc.rebuttals || got[0].Stop != tc.stop {
				t.Errorf("rebuttals %d, stop %v; want %d and %v: the seen note is an ack, it uses up no rebuttal", got[0].Rebuttals, got[0].Stop,
					tc.rebuttals, tc.stop)
			}
		})
	}
}

func TestTheJudgeReadsASeenNoteAsNoAnswer(t *testing.T) {
	finding := seenNoteComment(1, "rev-ann", "Bot", "**[P2] The total changes for old orders**\n\nmore")
	for _, tc := range []struct {
		name string
		rd   *round
		note github.ThreadComment
	}{
		{name: "posted as the round's reviewer", rd: seenNoteRound(), note: seenNoteComment(2, "rev-ann", "Bot", seenNoteBody)},
		{name: "posted as the PR's former login", rd: &round{in: RoundInput{FormerLogins: []string{"rev-ann[bot]"}}, login: "zhuravel[bot]",
			expectBot: true}, note: seenNoteComment(2, "rev-ann", "Bot", seenNoteBody)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.rd.ownThreads([]github.Thread{{ID: "T_seen", Path: "app/total.rb", Line: 4, Comments: []github.ThreadComment{finding, tc.note}}})
			if len(got) != 1 || len(got[0].Replies) != 1 {
				t.Fatalf("threads = %+v, want the thread with its one reply", got)
			}
			rep := got[0].Replies[0]
			if !rep.Own || rep.Kind != postreview.ReplyAck || rep.Class != "" {
				t.Errorf("the note in the threads file = %+v; want own, kind ack and no class: magnum's own acknowledgement, never an author's reason", rep)
			}
			// The file the judge reads says the same, in its own words.
			b, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if s := string(b); !strings.Contains(s, `"own":true`) || !strings.Contains(s, `"kind":"ack"`) || strings.Contains(s, `"class"`) {
				t.Errorf("the threads file = %s; want the note own, of kind ack, with no class", s)
			}
			// And the prompt's summary counts the thread as one nobody answered.
			if sum := threadSummary(got); sum != "1 thread; no replies" {
				t.Errorf("thread summary = %q, want %q: the finding still waits for the author", sum, "1 thread; no replies")
			}
		})
	}

	// The same words by the author would be a reply with a class: only the
	// author of the note, the reviewing identity, makes it no answer.
	t.Run("the same words by the author are a reply", func(t *testing.T) {
		got := seenNoteRound().ownThreads([]github.Thread{{ID: "T_seen", Path: "app/total.rb", Line: 4,
			Comments: []github.ThreadComment{finding, seenNoteComment(2, "zhuravel", "User", seenNoteBody)}}})
		if rep := got[0].Replies[0]; rep.Own || rep.Class == "" {
			t.Errorf("the author's reply = %+v, want it not own and classed", rep)
		}
		if sum := threadSummary(got); sum == "1 thread; no replies" {
			t.Errorf("thread summary = %q, want it to count the author's reply", sum)
		}
	})

	// A thread whose only replies are the note and a real answer keeps the
	// answer's class: the note hides nothing either.
	t.Run("an answer after the note is still the answer", func(t *testing.T) {
		got := seenNoteRound().ownThreads([]github.Thread{{ID: "T_seen", Path: "app/total.rb", Line: 4,
			Comments: []github.ThreadComment{finding, seenNoteComment(2, "rev-ann", "Bot", seenNoteBody),
				seenNoteComment(3, "zhuravel", "User", "Fixed in abc1234.")}}})
		if sum := threadSummary(got); sum != "1 thread; replies: 1 fixed" {
			t.Errorf("thread summary = %q, want the author's fixed reply counted alone", sum)
		}
	})
}

// The seen note's words claim no verdict, whoever's login a reader takes
// them for: no lead or reason of the note reads as a fix or a decline.
func TestTheSeenNotesWordsClaimNoVerdict(t *testing.T) {
	for _, lead := range []string{"seen, not fixed yet.",
		"seen. This one is optional: no reply is owed and it does not block the merge.",
		"seen. The review leaves this choice to the author, so the fixer changed nothing. Reply here with the choice.",
		"seen. This one is optional and the choice is the author's, so the fixer changed nothing."} {
		for _, why := range []string{"", "Not worked on now: the loop waits for the author's decision on another finding of this PR.",
			"Not worked on now: the loop stopped at its limit of 5 cycles.", "Not worked on now: the author stopped the loop.",
			"Not worked on now: automatic fixes are off for this PR.", "Not worked on now: the loop stopped on an error and waits for the author.",
			"Not worked on: the loop ended, and a finding in the code of the loop's own fix starts no new fix cycle. It stays open for the author.",
			"Not worked on now: the loop ended. It stays open for the author."} {
			body := "**Fix loop:** " + lead + " " + why + "\n\n" + postreview.ReplyMarker("seen-101", postreview.ReplyAck)
			if got := ClassifyReply(body); got != ReplyOther {
				t.Errorf("ClassifyReply(%q) = %q, want %q", body, got, ReplyOther)
			}
		}
	}
}

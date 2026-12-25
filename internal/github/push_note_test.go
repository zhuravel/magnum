package github

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// The push note's words are fixed, and a comment is one only when it holds
// them and nothing else: a reader must never miss words someone wrote.
func TestAPushNoteIsToldByItsWholeBody(t *testing.T) {
	a, b, c := strings.Repeat("a1", 20), strings.Repeat("b2", 20), strings.Repeat("c3", 20)
	for want, shas := range map[string][]string{
		"a1a1a1a, pushed after this comment, changes these lines.\n\n<!-- magnum:push-note -->":                     {a},
		"a1a1a1a and b2b2b2b, pushed after this comment, change these lines.\n\n<!-- magnum:push-note -->":          {a, b},
		"a1a1a1a, b2b2b2b and c3c3c3c, pushed after this comment, change these lines.\n\n<!-- magnum:push-note -->": {a, b, c},
	} {
		if got := PushNote(shas); got != want {
			t.Errorf("the note of %d commits = %q, want %q", len(shas), got, want)
		}
		if crlf := strings.ReplaceAll(want, "\n", "\r\n") + "\r\n"; !IsPushNote(want) || !IsPushNote(crlf) {
			t.Errorf("%q is no push note", want)
		}
	}
	note := PushNote([]string{a})
	for name, body := range map[string]string{
		"words after it":     note + "\n\nStill wrong.",
		"words before it":    "Still wrong.\n\n" + note,
		"a quote of it":      "> " + note,
		"the marker alone":   PushNoteMarker,
		"no marker":          strings.TrimSuffix(note, PushNoteMarker),
		"other words, noted": "Fixed in a1b2c3d.\n\n" + PushNoteMarker,
	} {
		if IsPushNote(body) {
			t.Errorf("%s reads as a push note: %q", name, body)
		}
	}
}

// AllReviewThreads gives the push notes apart from a thread's comments, in
// the first page's and in a long thread's newest ones, so whoever asks who
// had the last word, or how many comments there are, sees the thread
// without them. The same words by a person stay a comment.
func TestReviewThreadsGiveThePushNotesApart(t *testing.T) {
	const note = `a1a1a1a, pushed after this comment, changes these lines.\n\n<!-- magnum:push-note -->`
	page := `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[
	 {"id":"PRRT_long","isResolved":false,"isOutdated":true,"path":"a.go","line":null,"originalLine":4,"originalStartLine":2,"diffSide":"RIGHT","startDiffSide":"LEFT",
	  "comments":{"totalCount":53,"nodes":[
	   {"databaseId":1,"body":"first","createdAt":"2026-10-03T09:00:00Z","author":{"login":"alice","__typename":"User"},"authorAssociation":"MEMBER"},
	   {"databaseId":2,"body":"` + note + `","createdAt":"2026-10-03T09:01:00Z","author":{"login":"fixer-app","__typename":"Bot"}}]}},
	 {"id":"PRRT_person","isResolved":false,"isOutdated":true,"path":"b.go","line":null,"originalLine":2,
	  "comments":{"totalCount":2,"nodes":[
	   {"databaseId":9,"body":"only","createdAt":"2026-10-03T09:00:00Z","author":{"login":"alice","__typename":"User"}},
	   {"databaseId":10,"body":"` + note + `","createdAt":"2026-10-03T09:00:00Z","author":{"login":"zhuravel","__typename":"User"}}]}}]}}}}}`
	tails := `{"data":{"nodes":[{"id":"PRRT_long","comments":{"nodes":[
	 {"databaseId":52,"body":"again","createdAt":"2026-10-03T11:00:00Z","author":{"login":"alice","__typename":"User"},"authorAssociation":"MEMBER"},
	 {"databaseId":53,"body":"` + note + `","createdAt":"2026-10-03T12:00:00Z","author":{"login":"fixer-app","__typename":"Bot"}}]}}]}}`
	var query string
	f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(_ execx.Cmd, req gqlReq) (execx.Result, error) {
		if strings.Contains(req.Query, "nodes(ids: $ids)") {
			return okResult(compact(t, tails))
		}
		query = oneLine(req.Query)
		return okResult(compact(t, page))
	})}}
	got, _, err := (&Client{Run: f}).AllReviewThreads(context.Background(), "talkable", "talkable", 5)
	if err != nil || len(got) != 2 {
		t.Fatalf("threads = %+v, %v", got, err)
	}
	long := got[0]
	if all := long.AllComments(); len(all) != 2 || all[0].ID != 1 || all[1].ID != 52 || long.CommentCount != 51 {
		t.Errorf("the thread's comments = %+v of %d, want the reviewer's two of 51", all, long.CommentCount)
	}
	if n := long.PushNotes; len(n) != 2 || n[0].ID != 2 || n[1].ID != 53 {
		t.Errorf("the thread's push notes = %+v, want 2 and 53", n)
	}
	if long.StartDiffSide != "LEFT" || !strings.Contains(query, "startDiffSide") {
		t.Errorf("the range starts on side %q, want LEFT", long.StartDiffSide)
	}
	if person := got[1]; len(person.Comments) != 2 || person.CommentCount != 2 || person.PushNotes != nil {
		t.Errorf("a person's comment of a note's words went away: %+v", person)
	}
}

// A push note is no activity: over the seen notes' recorded answer with
// each seen note a push note, the PR's last activity is the last thing
// anyone else did (the author's own comment of a note's words counts, as
// does a review that holds more than notes).
func TestAPushNoteIsNoActivity(t *testing.T) {
	seen := regexp.MustCompile(`"body": ?"[^"]*<!-- magnum:reply run=seen-[0-9]+ kind=ack -->"`)
	raw := string(fixture(t, "details_seen_note.json"))
	if n := len(seen.FindAllString(raw, -1)); n < 6 {
		t.Fatalf("the recorded answer holds %d seen notes, want them all found", n)
	}
	raw = seen.ReplaceAllString(raw, `"body":"a1a1a1a, pushed after this comment, changes these lines.\n\n<!-- magnum:push-note -->"`)
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api", "graphql"}, Result: execx.Result{Stdout: []byte(raw)}}}}
	got, _, err := (&Client{Run: f}).Details(context.Background(), "talkable", "talkable", []int{601, 602, 603, 604, 605, 606, 607})
	if err != nil || len(got) != 7 {
		t.Fatalf("got %d, err %v", len(got), err)
	}
	for n, want := range map[int]string{601: "2026-12-21T09:00:00Z", 602: "2026-12-21T09:25:00Z", 604: "2026-12-21T09:40:00Z", 606: "2026-12-21T09:50:00Z",
		607: "2026-12-21T09:55:00Z"} {
		if at := got[n].ActivityAt.Format(time.RFC3339); at != want {
			t.Errorf("#%d: activity = %s, want %s", n, at, want)
		}
	}
}

// The threads' query reads what a thread is on, which alone tells a comment
// on a whole file from one on line 1, and the head the threads are of; a
// head that moved between two pages is none.
func TestReviewThreadsReadTheirSubjectAndTheHead(t *testing.T) {
	for name, tc := range map[string]struct{ second, want string }{"one head": {"aaa", "aaa"}, "a push between the pages": {"bbb", ""}} {
		page := func(head, subject, more string) string {
			return `{"data":{"repository":{"pullRequest":{"headRefOid":"` + head + `","reviewThreads":{"pageInfo":{"hasNextPage":` + more + `,"endCursor":"c1"},"nodes":[
			 {"id":"PRRT_1","isOutdated":true,"path":"a.go","line":1,"originalLine":1,"diffSide":"RIGHT","subjectType":"` + subject + `",
			  "comments":{"totalCount":1,"nodes":[{"databaseId":1,"body":"x","createdAt":"2026-10-03T09:00:00Z","author":null}]}}]}}}}}`
		}
		f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(_ execx.Cmd, req gqlReq) (execx.Result, error) {
			if q := oneLine(req.Query); !strings.Contains(q, "headRefOid reviewThreads(") || !strings.Contains(q, "startDiffSide subjectType") {
				t.Errorf("query lacks the head or the subject: %s", q)
			}
			if req.Variables["cursor"] == nil {
				return okResult(compact(t, page("aaa", "FILE", "true")))
			}
			return okResult(compact(t, page(tc.second, "LINE", "false")))
		})}}
		got, head, complete, err := (&Client{Run: f}).ReviewThreadsAtHead(context.Background(), "talkable", "talkable", 5)
		if err != nil || !complete || len(got) != 2 || len(f.Calls) != 2 {
			t.Fatalf("%s: threads %+v, complete %v, %d calls, err %v", name, got, complete, len(f.Calls), err)
		}
		if head != tc.want || got[0].SubjectType != "FILE" || got[1].SubjectType != "LINE" {
			t.Errorf("%s: head %q, subjects %q and %q; want %q, FILE and LINE", name, head, got[0].SubjectType, got[1].SubjectType, tc.want)
		}
	}
}

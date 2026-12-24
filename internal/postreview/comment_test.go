package postreview

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
)

// appLogin is the fixer App magnum comment posts as ("fixer-app" in
// GraphQL); the judge's identity is "talkable[bot]" (bot) and a former
// reviewer's App "old-app[bot]".
const appLogin = "fixer-app[bot]"

// commentPull is pull request 5 as the fake reads it: opened by alice,
// with its title and the users asked for a review (nil: none).
type commentPull struct {
	title     string
	requested []string
	// patchFail and requestFail answer the PATCH and the review request
	// POST when set.
	patchFail, requestFail func(c execx.Cmd) (execx.Result, error)
	titles                 []string   // the titles PATCHed, in order
	requests               [][]string // the reviewers of each request POST
}

// commentWorld is a world whose posts go out as the fixer App, with pull
// request 5's title and review requests read and written through p.
func commentWorld(t *testing.T) (*world, *commentPull) {
	t.Helper()
	w := newWorld(t)
	w.postAs = "fixer-app"
	p := &commentPull{title: "Fix the total"}
	const pull = "repos/talkable/talkable/pulls/5"
	w.fake.Rules = append([]execx.Rule{
		{Prefix: []string{"gh", "api", "-X", "PATCH", pull}, Fn: func(c execx.Cmd) (execx.Result, error) {
			var req struct {
				Title string `json:"title"`
			}
			if err := json.Unmarshal(c.Stdin, &req); err != nil {
				t.Fatalf("PATCH without a JSON body on stdin: %v", err)
			}
			p.titles = append(p.titles, req.Title)
			if p.patchFail != nil {
				return p.patchFail(c)
			}
			p.title = req.Title
			return ok(map[string]any{"number": 5, "title": p.title, "state": "open", "html_url": "https://github.com/talkable/talkable/pull/5",
				"user": map[string]any{"login": "alice", "type": "User"}})
		}},
		{Prefix: []string{"gh", "api", "-X", "POST", pull + "/requested_reviewers"}, Fn: func(c execx.Cmd) (execx.Result, error) {
			var req struct {
				Reviewers []string `json:"reviewers"`
			}
			if err := json.Unmarshal(c.Stdin, &req); err != nil {
				t.Fatalf("review request without a JSON body on stdin: %v", err)
			}
			p.requests = append(p.requests, req.Reviewers)
			if p.requestFail != nil {
				return p.requestFail(c)
			}
			p.requested = append(p.requested, req.Reviewers...)
			return ok(map[string]any{"number": 5})
		}},
		{Prefix: []string{"gh", "api", pull}, Fn: func(execx.Cmd) (execx.Result, error) {
			var requested []map[string]any
			for _, l := range p.requested {
				requested = append(requested, map[string]any{"login": l, "type": "User"})
			}
			return ok(map[string]any{"number": 5, "title": p.title, "state": "open", "html_url": "https://github.com/talkable/talkable/pull/5",
				"user": map[string]any{"login": "alice", "type": "User"}, "requested_reviewers": requested})
		}},
	}, w.fake.Rules...)
	return w, p
}

// copts names pull request 5, a reply in the thread of comment replyTo (0:
// the conversation), as the fixer App; alice, who opened it, is you.
func copts(replyTo int64) CommentOptions {
	return CommentOptions{Owner: "talkable", Repo: "talkable", Number: 5, ReplyTo: replyTo, Login: appLogin, Identity: "fixer-app",
		MagnumLogins: []string{"talkable[bot]", appLogin, "old-app[bot]"}, Self: func(l string) bool { return github.SameAccount(l, "alice") }}
}

// runComment runs magnum comment on o with text on stdin and returns what
// it reported posted.
func (w *world) runComment(o CommentOptions, text string) (CommentOutcome, []Posted) {
	var posted []Posted
	out := RunComment(context.Background(), &github.Client{Run: w.fake, Env: map[string]string{"GH_CONFIG_DIR": "/state/gh/fixer-app"}}, o, []byte(text),
		func(p Posted) { posted = append(posted, p) })
	return out, posted
}

// rev is a comment of another reviewer, a member.
func rev(id int64, body string) fakeComment {
	return fakeComment{ID: id, Author: "rev-ann", Body: body}
}

// app is a comment of the fixer App.
func app(id int64, body string) fakeComment {
	return fakeComment{ID: id, Author: "fixer-app", Bot: true, Body: body}
}

// writes counts the calls that write to GitHub.
func (w *world) writes() int {
	return w.calls("gh", "api", "-X", "POST") + w.calls("gh", "api", "-X", "PATCH")
}

// The marker of magnum comment is one of magnum's (every magnum marker
// starts the same), but neither the fixer's nor the judge's: magnum tells
// these comments from both, and a reader that asks whether magnum's side
// answered (IsOwnAnswer) takes both.
func TestCommentCarriesAMarkerOfItsOwn(t *testing.T) {
	if CommentMarker != "<!-- magnum:comment -->" || !strings.HasPrefix(CommentMarker, anyMarker) {
		t.Fatalf("marker = %q", CommentMarker)
	}
	body := "Renamed in a1b2c3d.\n\n" + CommentMarker
	if !IsComment(body) || IsFixReply(body) || !IsOwnAnswer(body) {
		t.Errorf("IsComment %v, IsFixReply %v, IsOwnAnswer %v", IsComment(body), IsFixReply(body), IsOwnAnswer(body))
	}
	if _, _, marked := ParseReplyMarker(body); marked {
		t.Error("a comment reads as the judge's reply")
	}
	if fix := "Fixed.\n\n" + FixReplyMarker; IsComment(fix) || !IsOwnAnswer(fix) {
		t.Errorf("a fix reply: IsComment %v, IsOwnAnswer %v", IsComment(fix), IsOwnAnswer(fix))
	}
	if IsOwnAnswer("Fixed in a1b2c3d.") || IsOwnAnswer(marked("Thanks.", runID, ReplyAck)) {
		t.Error("an unmarked comment or a judge's reply is an answer of magnum's side")
	}
}

// A chat session's comment goes out as the App the way the fixer's reply
// does: the text, a blank line and the comment marker, on gh's stdin and
// never in argv, as a reply to the first comment of the thread the id
// names (any of its comments) or on the conversation; each post is
// reported to the caller, which records it. Outside magnum's threads it is
// never a fix reply, and nothing is asked of the hold.
func TestCommentEndsTheBodyWithTheCommentMarker(t *testing.T) {
	w, _ := commentWorld(t)
	w.threads = []fakeThread{thread(rev(11, "Rename this?"), human(12, "Which name?"))}
	text := "Renamed to `order_total` in a1b2c3d.\n"
	noHold := func(context.Context, int64, string) ([]string, []string) {
		t.Error("the hold was asked outside magnum's threads")
		return nil, nil
	}
	o := copts(12)
	o.Hold = noHold
	out, posted := w.runComment(o, text)
	if out.Comment != nil && out.Comment.Fix {
		t.Errorf("a reply in another reviewer's thread is a fix reply: %+v", out.Comment)
	}
	if out.Status != StatusPosted || out.ExitCode() != 0 || out.Comment == nil || out.Comment.Kind != PostReply || out.Comment.Thread != 11 ||
		out.Comment.ID != 5001 || out.Comment.URL != "https://github.com/talkable/talkable/pull/5#discussion_r5001" || out.As != appLogin ||
		out.Identity != "fixer-app" || out.PR != "talkable/talkable#5" {
		t.Fatalf("reply: outcome = %+v (comment %+v)", out, out.Comment)
	}
	want := "Renamed to `order_total` in a1b2c3d.\n\n" + CommentMarker
	if len(w.replies) != 1 || w.replies[0].CommentID != 11 || w.replies[0].Body != want {
		t.Errorf("replies = %+v, want one to comment 11 with %q", w.replies, want)
	}
	if s := out.Summary(); s != "as fixer-app[bot]: posted a reply in the thread of comment 11: https://github.com/talkable/talkable/pull/5#discussion_r5001" {
		t.Errorf("summary = %q", s)
	}
	if len(posted) != 1 || !reflect.DeepEqual(posted[0], Posted{Kind: PostReply, CommentID: 5001, Thread: 11, URL: out.Comment.URL}) {
		t.Errorf("posted = %+v", posted)
	}

	conv := "> Please split this.\nhttps://github.com/talkable/talkable/pull/5#issuecomment-77\n\nSplit in a1b2c3d."
	o = copts(0)
	o.Hold = noHold
	out, posted = w.runComment(o, conv)
	if out.Status != StatusPosted || out.Comment == nil || out.Comment.Kind != PostConversation || out.Comment.Thread != 0 || out.Comment.ID != 7001 ||
		out.Comment.Fix || slices.ContainsFunc(posted, func(p Posted) bool { return p.Fix }) {
		t.Fatalf("conversation: outcome = %+v (comment %+v)", out, out.Comment)
	}
	if len(w.issuePosts) != 1 || w.issuePosts[0] != conv+"\n\n"+CommentMarker {
		t.Errorf("conversation posts = %q", w.issuePosts)
	}
	if s := out.Summary(); s != "as fixer-app[bot]: posted a comment on the conversation: https://github.com/talkable/talkable/pull/5#issuecomment-7001" {
		t.Errorf("summary = %q", s)
	}
	if len(posted) != 1 || posted[0].Kind != PostConversation || posted[0].CommentID != 7001 {
		t.Errorf("posted = %+v", posted)
	}
	for _, post := range w.fake.CallsWithPrefix("gh", "api", "-X", "POST") {
		if !post.Mutates || slices.ContainsFunc(post.Args, func(a string) bool { return strings.Contains(a, "Renamed") || strings.Contains(a, "Split") }) {
			t.Errorf("POST = %+v: the text in argv, or not marked as a write", post)
		}
	}
}

// What fix-reply refuses, magnum comment refuses before it asks GitHub
// anything (exit 2: fix the comment): an empty comment, any magnum marker
// (the fixer's, the judge's, a run's, a status comment's, its own), a local
// path, and a comment too long for GitHub once marked. One that fills the
// limit exactly, the marker included, goes out.
func TestCommentRefusesWhatFixReplyRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"the comment marker": {"Renamed. " + CommentMarker, "the comment carries a <!-- magnum:… marker: magnum comment appends the comment marker, leave it out"},
		"the fix marker":     {"Fixed.\n\n" + FixReplyMarker, "the comment carries a <!-- magnum:… marker"},
		"a reply marker":     {marked("Thanks.", runID, ReplyAck), "the comment carries a <!-- magnum:… marker"},
		"a run marker":       {"Done.\n" + RunMarker(runID, head), "the comment carries a <!-- magnum:… marker"},
		"a status marker":    {"Done. <!-- magnum:status -->", "the comment carries a <!-- magnum:… marker"},
		"an empty comment":   {" \n\t", "the comment is empty: pass it on standard input (a pipe or a heredoc)"},
		"a local path":       {"See /Users/alice/Projects/talkable/app/a.rb:12.", `the comment names the local path "/Users/alice/Projects/talkable/app/a.rb:12"`},
		"an endless comment": {strings.Repeat("x", MaxBody), "the comment is 65561 characters (the comment marker included); GitHub takes at most 65536"},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := commentWorld(t)
			w.threads = []fakeThread{thread(rev(11, "Rename this?"))}
			for _, o := range []CommentOptions{copts(11), copts(0)} {
				out, posted := w.runComment(o, tc.text)
				if out.Status != StatusInvalid || out.ExitCode() != 2 || len(out.Problems) != 1 || !strings.HasPrefix(out.Problems[0], tc.want) || len(posted) != 0 {
					t.Errorf("reply to %d: outcome = %+v, want invalid with %q", o.ReplyTo, out, tc.want)
				}
			}
			if w.calls("gh") != 0 {
				t.Errorf("gh ran %d times for a refused comment", w.calls("gh"))
			}
		})
	}
	w, _ := commentWorld(t)
	room := MaxBody - len("\n\n"+CommentMarker)
	if out, _ := w.runComment(copts(0), strings.Repeat("x", room)); out.Status != StatusPosted {
		t.Errorf("a comment that fills the limit: outcome = %+v", out)
	}
}

// A comment id that is no review comment of this pull request is refused
// and nothing goes out; when GitHub listed only the first threads the
// words say so. A failed read is an error (exit 1).
func TestCommentRefusesACommentOfAnotherPR(t *testing.T) {
	w, _ := commentWorld(t)
	w.threads = []fakeThread{thread(rev(11, "Rename this?"))}
	out, _ := w.runComment(copts(4100000001), "Renamed.")
	if out.Status != StatusInvalid || out.ExitCode() != 2 || len(out.Problems) != 1 ||
		out.Problems[0] != "comment 4100000001 is no review comment of talkable/talkable#5: answer a thread of this pull request" {
		t.Fatalf("outcome = %+v", out)
	}

	cut, _ := commentWorld(t)
	cut.fake.Rules = append([]execx.Rule{{Prefix: []string{"gh", "api", "graphql"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if !strings.Contains(string(c.Stdin), "reviewThreads") {
			return cut.gh(c)
		}
		return ok(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"reviewThreads": map[string]any{"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "c"}, "nodes": []any{}}}}}})
	}}}, cut.fake.Rules...)
	if out, _ := cut.runComment(copts(11), "Renamed."); out.Status != StatusInvalid || len(out.Problems) != 1 ||
		out.Problems[0] != "comment 11 is in none of the first 1000 review threads of talkable/talkable#5" {
		t.Errorf("an incomplete list: outcome = %+v", out)
	}

	w.threadsErr = errors.New("gh: network is down")
	if out, _ := w.runComment(copts(11), "Renamed."); out.Status != StatusError || out.ExitCode() != 1 || !strings.HasPrefix(out.Message, "read the review threads: ") {
		t.Errorf("a failed read: outcome = %+v", out)
	}
	if w.writes() != 0 || cut.writes() != 0 {
		t.Errorf("posted %d times", w.writes()+cut.writes())
	}
}

// A reply in a thread magnum's review started (by the reviewer's login or a
// former one) is the author's answer to magnum's finding (the operator's
// decision, 2026-11-26): it goes out as the App, signed with the fix
// marker and not the comment marker, so every reader takes it as the
// fixer's answer and the daemon's poll starts a reply round. Before, it
// was refused. The hold is asked of the thread's first comment and the
// reply's text before it goes out, the line says the hold's notes after
// the reply, and the caller hears of a fix reply.
func TestCommentRepliesInMagnumsThreadAsAFixReply(t *testing.T) {
	w, _ := commentWorld(t)
	w.threads = []fakeThread{
		thread(bot(11, "**[P2] wrong total**"), human(12, "Is it?")),
		thread(fakeComment{ID: 21, Author: "old-app", Bot: true, Body: "**[P3] a name**"}),
	}
	note := "this reply answers the fixer's open choice in this thread"
	for id, root := range map[int64]int64{12: 11, 21: 21} {
		var asked []int64
		o := copts(id)
		text := "It is right: the spec covers it (" + strconv.FormatInt(id, 10) + ")."
		o.Hold = func(_ context.Context, root int64, said string) ([]string, []string) {
			asked = append(asked, root)
			if said != text {
				t.Errorf("the hold was asked of %q, want the reply's text", said)
			}
			return nil, []string{note}
		}
		out, posted := w.runComment(o, text)
		if out.Status != StatusPosted || out.ExitCode() != 0 || out.Comment == nil || out.Comment.Kind != PostReply || !out.Comment.Fix ||
			out.Comment.Thread != root || !slices.Equal(asked, []int64{root}) || !slices.Equal(out.Notes, []string{note}) {
			t.Fatalf("comment %d: outcome = %+v (comment %+v), hold asked of %v", id, out, out.Comment, asked)
		}
		sent := w.replies[len(w.replies)-1]
		if want := text + "\n\n" + FixReplyMarker; sent.CommentID != root || sent.Body != want || IsComment(sent.Body) {
			t.Errorf("comment %d: reply %+v, want %q to comment %d", id, sent, want, root)
		}
		if s := out.Summary(); s != "as fixer-app[bot]: posted a fix reply in the thread of comment "+strconv.FormatInt(root, 10)+": "+out.Comment.URL+"; "+note {
			t.Errorf("comment %d: summary = %q", id, s)
		}
		if len(posted) != 1 || !posted[0].Fix || posted[0].Thread != root {
			t.Errorf("comment %d: posted = %+v, want the fix reply", id, posted)
		}
	}
	if w.writes() != 2 {
		t.Errorf("%d writes, want 2", w.writes())
	}
}

// What holds a fix reply back (a fix in flight, a registry that cannot be
// read: the caller's Hold) is a problem, exit 2, with nothing posted, on a
// dry run too; a title in the same line does not go out either, and the
// hold's notes are not said. The reply already there is a retry's, and
// the hold is not asked.
func TestCommentHoldsAFixReplyBackAsTheHoldSays(t *testing.T) {
	w, p := commentWorld(t)
	w.threads = []fakeThread{thread(bot(11, "**[P2] wrong total**"))}
	held := "magnum's fixer works on talkable/talkable#5 now"
	title := "Fix the order total"
	for _, dry := range []bool{false, true} {
		o := copts(11)
		o.DryRun, o.Title = dry, &title
		o.Hold = func(context.Context, int64, string) ([]string, []string) { return []string{held}, []string{"a note"} }
		out, posted := w.runComment(o, "It is right.")
		if out.Status != StatusInvalid || out.ExitCode() != 2 || !slices.Equal(out.Problems, []string{held}) || len(posted) != 0 || out.Notes != nil {
			t.Errorf("dry run %v: outcome = %+v, want the hold's problem", dry, out)
		}
		if !strings.HasPrefix(out.Summary(), "refused (1 problem); nothing posted: "+held) {
			t.Errorf("dry run %v: summary = %q", dry, out.Summary())
		}
	}
	if w.writes() != 0 || len(p.titles) != 0 {
		t.Fatalf("%d writes, titles %q: want nothing", w.writes(), p.titles)
	}

	w.threads[0].Comments = append(w.threads[0].Comments, app(12, "It is right.\n\n"+FixReplyMarker))
	o := copts(11)
	o.Hold = func(context.Context, int64, string) ([]string, []string) {
		t.Error("the hold was asked of a reply already there")
		return []string{held}, nil
	}
	if out, _ := w.runComment(o, "It is right."); out.Status != StatusAlreadyPosted || out.Comment == nil || out.Comment.ID != 12 || !out.Comment.Fix {
		t.Errorf("already there: outcome = %+v", out)
	}
}

// A dry run says the reply goes out as a fix reply, and that magnum's next
// poll takes it as the author's answer and starts a reply round. Before, it
// said a plain reply (and the reply was refused).
func TestCommentDryRunSaysAFixReplyStartsAReplyRound(t *testing.T) {
	w, _ := commentWorld(t)
	w.threads = []fakeThread{thread(bot(11, "**[P2] wrong total**"), human(12, "Is it?"))}
	o := copts(12)
	o.DryRun = true
	out, posted := w.runComment(o, "It is right.")
	if out.Status != StatusDryRun || out.Comment == nil || !out.Comment.Planned || !out.Comment.Fix || out.Comment.Thread != 11 {
		t.Fatalf("outcome = %+v (comment %+v)", out, out.Comment)
	}
	want := "dry run as fixer-app[bot] (identity fixer-app): nothing posted; would post a fix reply in the thread of comment 11, signed with the fix " +
		"marker: magnum's next poll takes it as the author's answer and starts a reply round"
	if s := out.Summary(); s != want {
		t.Errorf("summary = %q\nwant      %q", s, want)
	}
	if w.writes() != 0 || len(posted) != 0 {
		t.Errorf("a dry run wrote: %d writes, posted %+v", w.writes(), posted)
	}
	// The hold's note follows the plan.
	note := "this reply answers the fixer's open choice in this thread (decide magnum's P2 on app/x.rb:12)"
	o.Hold = func(context.Context, int64, string) ([]string, []string) { return nil, []string{note} }
	if out, _ := w.runComment(o, "It is right."); out.Status != StatusDryRun || out.Summary() != want+"; "+note {
		t.Errorf("with a note: summary = %q", out.Summary())
	}
}

// A retry of a fix reply posts nothing: the same words signed with the fix
// marker already in magnum's thread count as there when the App wrote them
// (an earlier run's, or fix-reply's as the App) or the PR's author did
// (fix-reply's under a gh fixer, which posts as the author; the caller
// records no post of its own then). Only the fix-marked words count, not
// the same words with the comment marker; the same words by anyone else
// are refused as another account's copy, and after someone else's comment
// they go out again.
func TestCommentPostsAFixReplyOnce(t *testing.T) {
	text := "It is right: the spec covers it."
	fixed := text + "\n\n" + FixReplyMarker
	w, _ := commentWorld(t)
	w.threads = []fakeThread{thread(bot(11, "**[P2] wrong total**"))}
	first, _ := w.runComment(copts(11), text)
	again, posted := w.runComment(copts(11), text+"\n")
	if first.Status != StatusPosted || again.Status != StatusAlreadyPosted || again.ExitCode() != 0 || again.Comment == nil || !again.Comment.Fix ||
		again.Comment.ID != first.Comment.ID || w.writes() != 1 {
		t.Fatalf("first = %+v, again = %+v, %d writes", first, again, w.writes())
	}
	if len(posted) != 1 || !posted[0].Already || !posted[0].Fix || posted[0].CommentID != first.Comment.ID {
		t.Errorf("posted = %+v, want the App's fix reply found", posted)
	}
	if s := again.Summary(); s != "as fixer-app[bot]: the fix reply is already in the thread of comment 11: "+first.Comment.URL {
		t.Errorf("summary = %q", s)
	}

	for name, tc := range map[string]struct {
		comments []fakeComment
		status   string
		id       int64
		author   string
		posted   int
	}{
		"fix-reply's as the App":            {[]fakeComment{app(12, fixed)}, StatusAlreadyPosted, 12, "", 1},
		"fix-reply's as the PR's author":    {[]fakeComment{human(12, fixed)}, StatusAlreadyPosted, 12, "alice", 0},
		"the author's, then their own word": {[]fakeComment{human(12, fixed), human(13, "Thanks.")}, StatusAlreadyPosted, 12, "alice", 0},
		"the comment marker's words":        {[]fakeComment{app(12, text+"\n\n"+CommentMarker)}, StatusPosted, 5001, "", 1},
		"after the judge's word":            {[]fakeComment{app(12, fixed), bot(13, "Still wrong.")}, StatusPosted, 5001, "", 1},
		"another reviewer's copy":           {[]fakeComment{rev(12, fixed)}, StatusInvalid, 0, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := commentWorld(t)
			w.threads = []fakeThread{thread(append([]fakeComment{bot(11, "**[P2] wrong total**")}, tc.comments...)...)}
			out, posted := w.runComment(copts(11), text)
			if out.Status != tc.status || len(posted) != tc.posted {
				t.Fatalf("outcome = %+v (comment %+v), posted %+v; want %s with %d heard", out, out.Comment, posted, tc.status, tc.posted)
			}
			if tc.status == StatusInvalid {
				if len(out.Problems) != 1 || !strings.Contains(out.Problems[0], "comment 12 (https://github.com/talkable/talkable/pull/5#discussion_r12) by rev-ann, not fixer-app[bot]") {
					t.Errorf("problems = %q", out.Problems)
				}
				return
			}
			if out.Comment.ID != tc.id || out.Comment.Author != tc.author || !out.Comment.Fix {
				t.Errorf("comment = %+v, want %d by %q", out.Comment, tc.id, tc.author)
			}
			if wantWrites := map[bool]int{true: 0, false: 1}[tc.status == StatusAlreadyPosted]; w.writes() != wantWrites {
				t.Errorf("%d writes, want %d", w.writes(), wantWrites)
			}
		})
	}
	w, _ = commentWorld(t)
	w.threads = []fakeThread{thread(bot(11, "**[P2] wrong total**"), human(12, fixed))}
	out, _ := w.runComment(copts(11), text)
	if s := out.Summary(); s != "as fixer-app[bot]: the fix reply is already in the thread of comment 11, by alice: https://github.com/talkable/talkable/pull/5#discussion_r12" {
		t.Errorf("fix-reply's as the author: summary = %q", s)
	}
}

// A retry posts the comment once: a thread, or the conversation, that
// already holds the same comment of the App with nobody else's comment
// after it gets nothing more (exit 0), and the caller hears of it again so
// it can record a post the first run could not.
func TestCommentPostsOnceWhenTheSameCommentExists(t *testing.T) {
	w, _ := commentWorld(t)
	w.threads = []fakeThread{thread(rev(11, "Rename this?"))}
	text := "Renamed in a1b2c3d."
	first, _ := w.runComment(copts(11), text)
	again, posted := w.runComment(copts(11), text+"\n")
	if first.Status != StatusPosted || again.Status != StatusAlreadyPosted || again.ExitCode() != 0 || again.Comment == nil ||
		!again.Comment.Already || again.Comment.ID != first.Comment.ID || w.writes() != 1 {
		t.Fatalf("first = %+v, again = %+v, %d writes", first, again, w.writes())
	}
	if len(posted) != 1 || !posted[0].Already || posted[0].CommentID != first.Comment.ID {
		t.Errorf("posted = %+v, want the comment found", posted)
	}
	if s := again.Summary(); s != "as fixer-app[bot]: the reply is already in the thread of comment 11: "+first.Comment.URL {
		t.Errorf("summary = %q", s)
	}

	first, _ = w.runComment(copts(0), text)
	again, _ = w.runComment(copts(0), text)
	if first.Status != StatusPosted || again.Status != StatusAlreadyPosted || again.Comment.ID != first.Comment.ID || len(w.issuePosts) != 1 {
		t.Fatalf("conversation: first = %+v, again = %+v, posted %q", first, again, w.issuePosts)
	}
	if s := again.Summary(); s != "as fixer-app[bot]: the comment is already on the conversation: "+first.Comment.URL {
		t.Errorf("summary = %q", s)
	}
}

// The same signed comment already on the pull request by another account
// than the App (an earlier run's, posted under a person's login or as
// another App) is a problem, exit 2, and nothing is posted: only the App's
// own comments count as already there, so without it every run of the
// same line would post another copy. It counts only as the newest copy:
// the App's own after it is a retry's, as usual.
func TestCommentPostsNothingWhereTheSameCommentIsByAnotherAccount(t *testing.T) {
	text := "Renamed in a1b2c3d."
	signed := text + "\n\n" + CommentMarker
	for name, tc := range map[string]struct {
		threads  []fakeThread
		comments []fakeComment
		replyTo  int64
		want     string
	}{
		"a person's on the conversation": {comments: []fakeComment{human(77, signed)}, want: "comment 77 (https://github.com/talkable/talkable/pull/5#issuecomment-77) by alice"},
		"another App's on the conversation": {comments: []fakeComment{{ID: 78, Author: "other-app", Bot: true, Body: signed}, rev(79, "Thanks.")},
			want: "comment 78 (https://github.com/talkable/talkable/pull/5#issuecomment-78) by other-app[bot]"},
		"a person's in the thread": {threads: []fakeThread{thread(rev(11, "Rename this?"), human(12, signed))}, replyTo: 11,
			want: "comment 12 (https://github.com/talkable/talkable/pull/5#discussion_r12) by alice"},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := commentWorld(t)
			w.threads, w.issueComments = tc.threads, tc.comments
			for run := range 2 {
				out, posted := w.runComment(copts(tc.replyTo), text)
				if out.Status != StatusInvalid || out.ExitCode() != 2 || len(out.Problems) != 1 || !strings.Contains(out.Problems[0], tc.want+", not fixer-app[bot]") ||
					!strings.Contains(out.Problems[0], "nothing posted") {
					t.Errorf("run %d: outcome = %+v", run+1, out)
				}
				if w.writes() != 0 || len(posted) != 0 {
					t.Fatalf("run %d: %d writes, posted %+v: want nothing", run+1, w.writes(), posted)
				}
			}
		})
	}

	w, _ := commentWorld(t)
	w.issueComments = []fakeComment{human(77, signed), app(78, signed)}
	if out, _ := w.runComment(copts(0), text); out.Status != StatusAlreadyPosted || out.Comment == nil || out.Comment.ID != 78 || w.writes() != 0 {
		t.Errorf("the App's own after it: outcome = %+v, %d writes", out, w.writes())
	}
}

// A POST whose answer is lost (GitHub made the comment, then the call
// failed) exits 1; running the same line again finds the comment and
// posts nothing, in a thread and on the conversation alike.
func TestCommentRetryAfterALostAnswerPostsNothing(t *testing.T) {
	w, _ := commentWorld(t)
	w.threads = []fakeThread{thread(rev(11, "Rename this?"))}
	w.replyPosts = []func(c execx.Cmd) (execx.Result, error){func(c execx.Cmd) (execx.Result, error) {
		var req struct {
			Body string `json:"body"`
		}
		if err := json.Unmarshal(c.Stdin, &req); err != nil {
			t.Fatal(err)
		}
		w.threads[0].Comments = append(w.threads[0].Comments, app(5001, req.Body))
		return apiFail(c, 502, "Bad Gateway")
	}}
	text := "Renamed in a1b2c3d."
	if out, posted := w.runComment(copts(11), text); out.Status != StatusError || out.ExitCode() != 1 || len(posted) != 0 {
		t.Fatalf("lost answer: outcome = %+v, posted %+v", out, posted)
	}
	again, _ := w.runComment(copts(11), text)
	if again.Status != StatusAlreadyPosted || again.Comment.ID != 5001 || w.writes() != 1 {
		t.Fatalf("retry: outcome = %+v after %d writes", again, w.writes())
	}

	w.issueAnswerLost = true
	if out, _ := w.runComment(copts(0), text); out.Status != StatusError || out.ExitCode() != 1 {
		t.Fatalf("lost answer on the conversation: outcome = %+v", out)
	}
	again, _ = w.runComment(copts(0), text)
	if again.Status != StatusAlreadyPosted || again.Comment.ID != 7001 || len(w.issuePosts) != 1 {
		t.Fatalf("retry on the conversation: outcome = %+v, posted %q", again, w.issuePosts)
	}
}

// The same comment after someone else's comment answers that comment and
// goes out; the App's own comments after it keep it a retry.
func TestCommentPostsTheSameAgainAfterSomeoneElsesComment(t *testing.T) {
	text := "It stays: the caller checks it at `app/a.rb:12`."
	signed := text + "\n\n" + CommentMarker
	w, _ := commentWorld(t)
	w.threads = []fakeThread{
		thread(rev(11, "Check this?"), app(12, signed), rev(13, "The jobs skip it.")),
		thread(rev(21, "A name?"), app(22, signed), app(23, "Renamed.\n\n"+CommentMarker)),
	}
	if out, _ := w.runComment(copts(11), text); out.Status != StatusPosted || out.Comment.ID != 5001 {
		t.Errorf("after someone else's comment: outcome = %+v, want it posted", out)
	}
	if out, _ := w.runComment(copts(21), text); out.Status != StatusAlreadyPosted || out.Comment.ID != 22 {
		t.Errorf("after the App's own comment: outcome = %+v, want 22 found", out)
	}
	w.issueComments = []fakeComment{app(77, signed), rev(78, "That check is gone in jobs.")}
	if out, _ := w.runComment(copts(0), text); out.Status != StatusPosted {
		t.Errorf("on the conversation after someone else's comment: outcome = %+v", out)
	}
	if w.writes() != 2 {
		t.Errorf("%d writes, want 2", w.writes())
	}
}

// The same comment on the conversation after someone else's review is a
// new comment and goes out, as after someone else's conversation comment:
// a colleague's review with only inline threads, or a reply in a thread
// (GitHub makes each review comment part of a review), writes nothing on
// the conversation, and "please take another look" is said again in the
// next round. The App's own reviews after it, a review before it and a
// review not submitted yet keep it a retry, past 500 reviews too: the
// reviews are read from the newest back to the first one before it. A
// list cut short before reaching one may hide a review, so it goes out.
// A reply in a review thread goes by the thread alone, and reviews that
// cannot be read are exit 1 with nothing posted.
func TestCommentPostsTheSameAgainAfterSomeoneElsesReview(t *testing.T) {
	text := "Addressed the review, please take another look."
	signed := text + "\n\n" + CommentMarker
	found := fakeComment{ID: 77, Author: "fixer-app", Bot: true, Body: signed, At: "2026-10-06T12:00:00Z"}
	for name, tc := range map[string]struct {
		nodes []node
		cut   bool
		post  bool
	}{
		"a colleague's review after it": {nodes: []node{{ID: 901, State: "CHANGES_REQUESTED", Author: "rev-ann", At: "2026-10-06T13:00:00Z"}}, post: true},
		"magnum's review after it":      {nodes: []node{{ID: 902, Author: "talkable", Bot: true, At: "2026-10-06T13:00:00Z"}}, post: true},
		"the App's own after it":        {nodes: []node{{ID: 903, Author: "fixer-app", Bot: true, At: "2026-10-06T13:00:00Z"}}},
		"a colleague's before it":       {nodes: []node{{ID: 904, Author: "rev-ann", At: "2026-10-06T11:00:00Z"}}},
		"past 500 reviews, a colleague's before it and the App's own after it": {nodes: []node{{ID: 905, Author: "rev-ann", At: "2026-10-06T11:00:00Z"},
			{ID: 906, Author: "fixer-app", Bot: true, At: "2026-10-06T13:00:00Z"}}, cut: true},
		"a list cut short": {cut: true, post: true},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := commentWorld(t)
			w.issueComments = []fakeComment{found}
			w.nodes, w.listCut = tc.nodes, tc.cut
			out, _ := w.runComment(copts(0), text)
			switch {
			case tc.post && (out.Status != StatusPosted || out.Comment == nil || out.Comment.ID != 7001 || len(w.issuePosts) != 1):
				t.Errorf("outcome = %+v (comment %+v), posts %q: want it posted again", out, out.Comment, w.issuePosts)
			case !tc.post && (out.Status != StatusAlreadyPosted || out.Comment == nil || out.Comment.ID != 77 || len(w.issuePosts) != 0):
				t.Errorf("outcome = %+v (comment %+v), posts %q: want 77 found", out, out.Comment, w.issuePosts)
			}
		})
	}

	// In a review thread a colleague's review after the App's reply keeps
	// it a retry: only a comment in the thread after it makes the same
	// words new there.
	w, _ := commentWorld(t)
	w.threads = []fakeThread{thread(rev(11, "Rename this?"), fakeComment{ID: 12, Author: "fixer-app", Bot: true, Body: signed, At: "2026-10-06T12:00:00Z"})}
	w.nodes = []node{{ID: 901, State: "CHANGES_REQUESTED", Author: "rev-ann", At: "2026-10-06T13:00:00Z"}}
	if out, _ := w.runComment(copts(11), text); out.Status != StatusAlreadyPosted || out.Comment == nil || out.Comment.ID != 12 || w.writes() != 0 {
		t.Errorf("a reply before a colleague's review: outcome = %+v (comment %+v), %d writes: want 12 found", out, out.Comment, w.writes())
	}

	// Reviews that cannot be read leave it unknown whether the comment is a
	// retry's: exit 1, run it again, and nothing posted.
	w, _ = commentWorld(t)
	w.issueComments = []fakeComment{found}
	w.listErr = errors.New("connection reset")
	if out, posted := w.runComment(copts(0), text); out.Status != StatusError || out.ExitCode() != 1 ||
		!strings.Contains(out.Message, "read the pull request's reviews") || w.writes() != 0 || len(posted) != 0 {
		t.Errorf("the reviews unread: outcome = %+v, %d writes, posted %+v", out, w.writes(), posted)
	}
}

// The fix loop's seen note is no new round. The factory posts it as the
// reviewing identity in a thread of magnum's that nobody answered, as a
// review of its own with no body. Case: the fixer App posted its
// conversation comment, its loop rested as failed, a note went out, you
// started the loop again and its turn posts the same comment: it is a
// retry's, found and not posted twice. A review after the comment that is
// anything else is a new round as before: the judge's rebuttal or its ack of
// a reply round in its own thread, a review that holds a note and a new
// finding, the note's words under another login, a review whose comments
// the threads do not show, and a colleague's review beside a note. Threads
// that cannot be read leave it unknown: exit 1, nothing posted.
func TestCommentTakesASeenNoteForNoNewRound(t *testing.T) {
	text := "Addressed the review, please take another look."
	found := fakeComment{ID: 77, Author: "fixer-app", Bot: true, Body: text + "\n\n" + CommentMarker, At: "2026-10-06T12:00:00Z"}
	const later, later2 = "2026-10-06T13:00:00Z", "2026-10-06T13:05:00Z"
	note := func(id, review int64) fakeComment {
		return fakeComment{ID: id, Author: "talkable", Bot: true, At: later, Review: review,
			Body: "**Fix loop:** seen, not fixed yet. Not worked on now: the loop stopped on an error and waits for the author.\n\n" +
				ReplyMarker(SeenNoteRun(900), ReplyAck)}
	}
	finding := func(id int64) fakeComment {
		return fakeComment{ID: id, Author: "talkable", Bot: true, Body: "**[P2] The total is wrong**"}
	}
	magnums := func(id int64, at string) node { return node{ID: id, Author: "talkable", Bot: true, At: at} }
	for name, tc := range map[string]struct {
		nodes   []node
		threads []fakeThread
		post    bool
	}{
		"a seen note after it": {nodes: []node{magnums(902, later)}, threads: []fakeThread{thread(finding(11), note(12, 902))}},
		"two seen notes after it": {nodes: []node{magnums(902, later), magnums(903, later2)},
			threads: []fakeThread{thread(finding(11), note(12, 902)), thread(finding(21), note(22, 903))}},
		"the judge's rebuttal after it": {nodes: []node{magnums(902, later)}, post: true,
			threads: []fakeThread{thread(finding(11), human(12, "It stays."), fakeComment{ID: 13, Author: "talkable", Bot: true, At: later, Review: 902,
				Body: "Still wrong at the head.\n\n" + ReplyMarker("r-review-2", ReplyRebuttal)})}},
		"the judge's ack of a reply round after it": {nodes: []node{magnums(902, later)}, post: true,
			threads: []fakeThread{thread(finding(11), human(12, "Fixed."), fakeComment{ID: 13, Author: "talkable", Bot: true, At: later, Review: 902,
				Body: "Confirmed.\n\n" + ReplyMarker("r-review-2", ReplyAck)})}},
		"a review that holds a note and a new finding": {nodes: []node{magnums(902, later)}, post: true,
			threads: []fakeThread{thread(finding(11), note(12, 902)), thread(fakeComment{ID: 31, Author: "talkable", Bot: true, At: later, Review: 902,
				Body: "**[P2] The refund is counted twice**"})}},
		"a review of magnum's with a body": {nodes: []node{{ID: 902, Author: "talkable", Bot: true, At: later, Body: "Two findings."}}, post: true,
			threads: []fakeThread{thread(finding(11), note(12, 902))}},
		"a note's words under another login": {nodes: []node{{ID: 902, Author: "rev-ann", At: later}}, post: true,
			threads: []fakeThread{thread(finding(11), fakeComment{ID: 12, Author: "rev-ann", At: later, Review: 902, Body: note(12, 902).Body})}},
		"a review whose comments the threads do not show": {nodes: []node{magnums(902, later)}, post: true,
			threads: []fakeThread{thread(finding(11), note(12, 905))}},
		"a note and a colleague's review after it": {nodes: []node{magnums(902, later), {ID: 904, State: "CHANGES_REQUESTED", Author: "rev-ann", At: later2}},
			post: true, threads: []fakeThread{thread(finding(11), note(12, 902))}},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := commentWorld(t)
			w.issueComments = []fakeComment{found}
			w.nodes, w.threads = tc.nodes, tc.threads
			out, _ := w.runComment(copts(0), text)
			switch {
			case tc.post && (out.Status != StatusPosted || out.Comment == nil || out.Comment.ID != 7001 || len(w.issuePosts) != 1):
				t.Errorf("outcome = %+v (comment %+v), posts %q: want it posted again", out, out.Comment, w.issuePosts)
			case !tc.post && (out.Status != StatusAlreadyPosted || out.Comment == nil || out.Comment.ID != 77 || len(w.issuePosts) != 0):
				t.Errorf("outcome = %+v (comment %+v), posts %q: want 77 found and nothing posted twice", out, out.Comment, w.issuePosts)
			}
		})
	}

	w, _ := commentWorld(t)
	w.issueComments = []fakeComment{found}
	w.nodes, w.threads = []node{magnums(902, later)}, []fakeThread{thread(finding(11), note(12, 902))}
	w.threadsErr = errors.New("connection reset")
	if out, posted := w.runComment(copts(0), text); out.Status != StatusError || out.ExitCode() != 1 ||
		!strings.Contains(out.Message, "read the pull request's review threads") || w.writes() != 0 || len(posted) != 0 {
		t.Errorf("the threads unread: outcome = %+v, %d writes, posted %+v", out, w.writes(), posted)
	}
}

// A seen note is told by its marker: the judge's reply marker with a run id
// "seen-<review id>" and the kind ack. The line is pinned word for word:
// the poll's reader of a PR's last activity (internal/github, which cannot
// import this package) matches the same line (its seenNoteMarker and
// TestTheFixLoopsSeenNoteIsNoActivity), so a change of the marker's form
// here must change it there.
func TestASeenNoteIsToldByItsMarker(t *testing.T) {
	const line = "<!-- magnum:reply run=seen-900 kind=ack -->"
	if got := ReplyMarker(SeenNoteRun(900), ReplyAck); got != line {
		t.Fatalf("a seen note's marker = %q, want %q", got, line)
	}
	for body, want := range map[string]bool{
		"**Fix loop:** seen, not fixed yet.\n\n" + line:                                    true,
		"Confirmed.\n\n" + ReplyMarker("r-review-2", ReplyAck):                             false, // a reply round's ack
		"Still wrong.\n\n" + ReplyMarker(SeenNoteRun(900), ReplyRebuttal):                  false,
		"Fixed in abc1234.\n\n" + FixReplyMarker:                                           false,
		"**Fix loop:** seen, not fixed yet.":                                               false,
		"Addressed the review.\n\n" + CommentMarker:                                        false,
		"The marker is <!-- magnum:reply run=seenish kind=ack -->, as the judge writes it": false,
	} {
		if got := IsSeenNote(body); got != want {
			t.Errorf("IsSeenNote(%q) = %v, want %v", body, got, want)
		}
	}
}

// A comment is needed for the conversation and for a reply; with only a
// title or review requests it may be left out, and a comment given with
// them goes on the conversation first.
func TestCommentNeedsABodyUnlessOnlyTitleOrReviewRequests(t *testing.T) {
	title := "Fix the order total"
	for name, o := range map[string]CommentOptions{
		"the conversation": copts(0),
		"a reply":          func() CommentOptions { o := copts(11); o.Title = &title; return o }(),
	} {
		w, _ := commentWorld(t)
		w.threads = []fakeThread{thread(rev(11, "Rename this?"))}
		out, _ := w.runComment(o, "")
		if out.Status != StatusInvalid || out.ExitCode() != 2 || len(out.Problems) != 1 ||
			out.Problems[0] != "the comment is empty: pass it on standard input (a pipe or a heredoc)" || w.calls("gh") != 0 {
			t.Errorf("%s with no comment: outcome = %+v after %d gh calls", name, out, w.calls("gh"))
		}
	}
	w, p := commentWorld(t)
	o := copts(0)
	o.Title = &title
	if out, _ := w.runComment(o, " \n"); out.Status != StatusPosted || out.Comment != nil || out.Title == nil || !out.Title.Changed || p.title != title {
		t.Errorf("only a title: outcome = %+v", out)
	}
	o = copts(0)
	o.RequestReviews = []string{"rev-ann"}
	if out, _ := w.runComment(o, ""); out.Status != StatusPosted || out.Comment != nil || out.ReviewRequests == nil ||
		!slices.Equal(out.ReviewRequests.Requested, []string{"rev-ann"}) {
		t.Errorf("only a review request: outcome = %+v", out)
	}
	o.RequestReviews = []string{"bob"}
	if out, _ := w.runComment(o, "Ready for another look."); out.Status != StatusPosted || out.Comment == nil || out.Comment.Kind != PostConversation {
		t.Errorf("a review request with a comment: outcome = %+v", out)
	}
	if len(w.issuePosts) != 1 || w.issuePosts[0] != "Ready for another look.\n\n"+CommentMarker || w.writes() != 4 {
		t.Errorf("conversation posts = %q, %d writes", w.issuePosts, w.writes())
	}
}

// The parts go out in one order: the comment, then the title, then the
// review requests, each JSON on stdin. A title that is already so sends no
// PATCH, and a login already asked sends no request; someone who reviewed
// already is no longer asked on GitHub and is asked again.
func TestCommentChangesTheTitleAndRequestsReviewsInOrder(t *testing.T) {
	w, p := commentWorld(t)
	p.requested = []string{"bob"}
	title := "Fix the order total"
	o := copts(0)
	o.Title, o.RequestReviews = &title, []string{"rev-ann", "bob", "Rev-Ann"}
	out, posted := w.runComment(o, "Renamed as asked.")
	if out.Status != StatusPosted || out.Comment == nil || out.Comment.ID != 7001 || out.Title == nil || !out.Title.Changed ||
		out.ReviewRequests == nil || !slices.Equal(out.ReviewRequests.Requested, []string{"rev-ann"}) || !slices.Equal(out.ReviewRequests.Already, []string{"bob"}) {
		t.Fatalf("outcome = %+v (title %+v, requests %+v)", out, out.Title, out.ReviewRequests)
	}
	var order []string
	for _, c := range w.fake.Calls {
		if len(c.Args) > 3 && c.Args[1] == "-X" {
			order = append(order, c.Args[2]+" "+c.Args[3])
			if !c.Mutates || !slices.Contains(c.Args, "--input") {
				t.Errorf("write %q is not a Mutates call with its body on stdin", c.Args)
			}
		}
	}
	if want := []string{"POST repos/talkable/talkable/issues/5/comments", "PATCH repos/talkable/talkable/pulls/5",
		"POST repos/talkable/talkable/pulls/5/requested_reviewers"}; !slices.Equal(order, want) {
		t.Errorf("writes = %q, want %q", order, want)
	}
	if !slices.Equal(p.titles, []string{title}) || len(p.requests) != 1 || !slices.Equal(p.requests[0], []string{"rev-ann"}) {
		t.Errorf("titles %q, requests %q", p.titles, p.requests)
	}
	if kinds := func() (k []string) {
		for _, x := range posted {
			k = append(k, x.Kind)
		}
		return k
	}(); !slices.Equal(kinds, []string{PostConversation, PostTitle, PostReviewRequest}) || !slices.Equal(posted[2].Reviewers, []string{"rev-ann"}) ||
		posted[1].URL != "https://github.com/talkable/talkable/pull/5" {
		t.Errorf("posted = %+v", posted)
	}
	if s := out.Summary(); s != "as fixer-app[bot]: posted a comment on the conversation: https://github.com/talkable/talkable/pull/5#issuecomment-7001; "+
		"changed the title; requested a review from rev-ann; a review is already requested from bob" {
		t.Errorf("summary = %q", s)
	}

	o.RequestReviews = []string{"bob", "rev-ann"}
	again, posted := w.runComment(o, "")
	if again.Status != StatusAlreadyPosted || again.Title == nil || !again.Title.Already || again.Title.Changed || len(again.ReviewRequests.Requested) != 0 ||
		len(p.titles) != 1 || len(p.requests) != 1 || len(posted) != 0 {
		t.Errorf("again: outcome = %+v, titles %q, requests %q, posted %+v", again, p.titles, p.requests, posted)
	}
	p.requested = nil // rev-ann reviewed: GitHub asks no one now
	o.RequestReviews, o.Title = []string{"rev-ann"}, nil
	if out, _ := w.runComment(o, ""); out.Status != StatusPosted || len(p.requests) != 2 {
		t.Errorf("a re-request: outcome = %+v, requests %q", out, p.requests)
	}
}

// A title or a login GitHub would refuse, or that names more than a
// title, is refused before anything goes out: empty, two lines, longer
// than GitHub's 256 characters, a magnum marker, a local path; an App's
// login, a team, an "@" and the PR's author, whom GitHub never asks.
func TestCommentRefusesABadTitleOrLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		title *string
		login string
		want  string
	}{
		"an empty title":     {title: new(" "), want: "the title is empty"},
		"two lines":          {title: new("Fix\nthe total"), want: "the title is more than one line"},
		"a long title":       {title: new(strings.Repeat("x", 257)), want: "the title is 257 characters; GitHub takes at most 256"},
		"a marker":           {title: new("Fix " + CommentMarker), want: "the title carries a <!-- magnum:… marker"},
		"a local path":       {title: new("Fix /Users/alice/x.rb"), want: `the title names the local path "/Users/alice/x.rb"`},
		"an App":             {login: "other-app[bot]", want: `--request-review "other-app[bot]" is no person's login`},
		"a team":             {login: "talkable/reviewers", want: `--request-review "talkable/reviewers" is no person's login`},
		"an at":              {login: "@rev-ann", want: `--request-review "@rev-ann" is no person's login`},
		"the PR's author":    {login: "Alice", want: "alice opened talkable/talkable#5: GitHub asks no pull request's author for a review"},
		"a comment and both": {title: new(""), login: "alice", want: "the title is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := commentWorld(t)
			o := copts(0)
			o.Title = tc.title
			if tc.login != "" {
				o.RequestReviews = []string{tc.login}
			}
			out, posted := w.runComment(o, "Renamed.")
			if out.Status != StatusInvalid || out.ExitCode() != 2 || !slices.ContainsFunc(out.Problems, func(p string) bool { return strings.HasPrefix(p, tc.want) }) {
				t.Errorf("outcome = %+v, want a problem %q", out, tc.want)
			}
			if w.writes() != 0 || len(posted) != 0 {
				t.Errorf("%d writes for a refused line", w.writes())
			}
		})
	}
}

// A dry run reads GitHub as the App and checks every part, says what it
// would post and as whom, and posts, changes and asks nothing; the caller
// records nothing.
func TestCommentDryRunPostsNothingAndSaysAsWhom(t *testing.T) {
	w, p := commentWorld(t)
	w.threads = []fakeThread{thread(rev(11, "Rename this?"))}
	title := "Fix the order total"
	o := copts(11)
	o.DryRun, o.Title, o.RequestReviews = true, &title, []string{"rev-ann"}
	out, posted := w.runComment(o, "Renamed.")
	if out.Status != StatusDryRun || out.ExitCode() != 0 || out.Comment == nil || !out.Comment.Planned || out.Comment.Thread != 11 ||
		out.Title == nil || !out.Title.Planned || out.ReviewRequests == nil || !out.ReviewRequests.Planned ||
		!slices.Equal(out.ReviewRequests.Requested, []string{"rev-ann"}) {
		t.Fatalf("outcome = %+v (comment %+v, title %+v, requests %+v)", out, out.Comment, out.Title, out.ReviewRequests)
	}
	if s := out.Summary(); s != "dry run as fixer-app[bot] (identity fixer-app): nothing posted; would post a reply in the thread of comment 11; "+
		"would change the title; would request a review from rev-ann" {
		t.Errorf("summary = %q", s)
	}
	if w.writes() != 0 || len(posted) != 0 || len(p.titles) != 0 {
		t.Errorf("a dry run wrote: %d writes, posted %+v", w.writes(), posted)
	}
	// A dry run refuses what the real run refuses.
	o.ReplyTo = 4100000001
	if out, _ := w.runComment(o, "Renamed."); out.Status != StatusInvalid {
		t.Errorf("a dry run of a wrong id: outcome = %+v", out)
	}
}

// A failure after a part went out says which parts did (exit 1: run the
// same line again); the retry finds the comment and goes on with the
// title.
func TestCommentAFailureMidWayReportsWhatWentOut(t *testing.T) {
	w, p := commentWorld(t)
	p.patchFail = func(c execx.Cmd) (execx.Result, error) { return apiFail(c, 502, "Bad Gateway") }
	title := "Fix the order total"
	o := copts(0)
	o.Title, o.RequestReviews = &title, []string{"rev-ann"}
	out, posted := w.runComment(o, "Renamed.")
	if out.Status != StatusError || out.ExitCode() != 1 || out.Comment == nil || out.Comment.ID != 7001 || out.Comment.Already ||
		!strings.HasPrefix(out.Message, "change the title: ") || len(p.requests) != 0 || len(posted) != 1 {
		t.Fatalf("outcome = %+v (comment %+v), requests %q, posted %+v", out, out.Comment, p.requests, posted)
	}
	if s := out.Summary(); !strings.Contains(s, "; done before it, as fixer-app[bot]: posted a comment on the conversation: https://github.com/talkable/talkable/pull/5#issuecomment-7001") {
		t.Errorf("summary = %q", s)
	}
	p.patchFail = nil
	again, _ := w.runComment(o, "Renamed.")
	if again.Status != StatusPosted || !again.Comment.Already || !again.Title.Changed || len(w.issuePosts) != 1 || len(p.requests) != 1 {
		t.Errorf("retry: outcome = %+v, posts %q, requests %q", again, w.issuePosts, p.requests)
	}
}

// GitHub must show the App as the comment's author. The token is the
// App's, so another App there means the identity's login in the config is
// wrong, and a person means the comment went out under someone's login:
// both are invalid (exit 2, never 1, which would ask to post it again),
// the problem says what to set or to delete it, nothing more goes out, and
// the caller still hears of the post with the author GitHub showed, so the
// registry records it. Once the login names that App, the same line finds
// the comment and posts nothing twice.
func TestCommentReadsBackTheApp(t *testing.T) {
	title := "Fix the order total"
	o := copts(0)
	o.Title = &title
	w, p := commentWorld(t)
	w.answerAs = "other-app[bot]"
	out, posted := w.runComment(o, "Renamed.")
	want := "GitHub shows comment 7001 (https://github.com/talkable/talkable/pull/5#issuecomment-7001) by other-app[bot], not fixer-app[bot]: " +
		"the App's token posted it, so login of [[identity]] fixer-app is wrong; set it to other-app[bot] and run the same line again " +
		"(it finds the comment and posts nothing twice)"
	if out.Status != StatusInvalid || out.ExitCode() != 2 || !slices.Equal(out.Problems, []string{want}) || out.Comment == nil ||
		out.Comment.ID != 7001 || out.Comment.Author != "other-app[bot]" {
		t.Errorf("another App: outcome = %+v (comment %+v)", out, out.Comment)
	}
	if s := out.Summary(); !strings.HasSuffix(s, "; done before it, as fixer-app[bot]: posted a comment on the conversation, which GitHub shows by "+
		"other-app[bot]: https://github.com/talkable/talkable/pull/5#issuecomment-7001") || strings.Contains(s, "nothing posted") {
		t.Errorf("summary = %q", s)
	}
	if len(p.titles) != 0 || len(w.issuePosts) != 1 {
		t.Errorf("went on past it: titles %q, posts %q", p.titles, w.issuePosts)
	}
	if len(posted) != 1 || !reflect.DeepEqual(posted[0], Posted{Kind: PostConversation, CommentID: 7001,
		URL: "https://github.com/talkable/talkable/pull/5#issuecomment-7001", Author: "other-app[bot]"}) {
		t.Errorf("posted = %+v, want the comment with GitHub's author", posted)
	}

	w, _ = commentWorld(t)
	w.answerAs = "zhuravel"
	out, posted = w.runComment(copts(0), "Renamed.")
	want = "GitHub shows comment 7001 (https://github.com/talkable/talkable/pull/5#issuecomment-7001) by zhuravel, not fixer-app[bot]: " +
		"it went out under a person's login, not the App's; delete it on GitHub and do not run it again until magnum identities check passes"
	if out.Status != StatusInvalid || out.ExitCode() != 2 || !slices.Equal(out.Problems, []string{want}) || len(posted) != 1 || posted[0].Author != "zhuravel" {
		t.Errorf("a person: outcome = %+v, posted %+v", out, posted)
	}
}

// GitHub refusing a review request or the title (HTTP 422: not a
// collaborator, a title it does not take) means the line must change:
// invalid, exit 2, with GitHub's words.
func TestCommentGitHubRefusingAReviewerIsInvalid(t *testing.T) {
	w, p := commentWorld(t)
	p.requestFail = func(c execx.Cmd) (execx.Result, error) {
		return apiFail(c, 422, "Reviews may only be requested from collaborators. One or more of the users or teams you specified is not a collaborator.")
	}
	o := copts(0)
	o.RequestReviews = []string{"rev-ann"}
	out, _ := w.runComment(o, "")
	if out.Status != StatusInvalid || out.ExitCode() != 2 || len(out.Problems) != 1 ||
		!strings.HasPrefix(out.Problems[0], "GitHub refused to request a review from rev-ann: ") || !strings.Contains(out.Problems[0], "only be requested from collaborators") {
		t.Errorf("outcome = %+v", out)
	}
	p.requestFail, p.patchFail = nil, func(c execx.Cmd) (execx.Result, error) { return apiFail(c, 422, "Validation Failed") }
	title := "Fix the order total"
	o = copts(0)
	o.Title = &title
	if out, _ := w.runComment(o, ""); out.Status != StatusInvalid || out.ExitCode() != 2 || len(out.Problems) != 1 ||
		!strings.HasPrefix(out.Problems[0], "GitHub refused the title: ") {
		t.Errorf("a refused title: outcome = %+v", out)
	}
}

// The line's repository and number are refused as invalid (the caller
// typed them); a missing login is the caller's error.
func TestCommentChecksTheOptions(t *testing.T) {
	w, _ := commentWorld(t)
	for _, tc := range []struct {
		edit   func(*CommentOptions)
		status string
	}{
		{func(o *CommentOptions) { o.Repo = ".." }, StatusInvalid},
		{func(o *CommentOptions) { o.Number = 0 }, StatusInvalid},
		{func(o *CommentOptions) { o.ReplyTo = -1 }, StatusInvalid},
		{func(o *CommentOptions) { o.Login = "" }, StatusError},
	} {
		o := copts(0)
		tc.edit(&o)
		if out, _ := w.runComment(o, "Renamed."); out.Status != tc.status {
			t.Errorf("%+v: outcome = %+v, want %s", o, out, tc.status)
		}
	}
	if w.calls("gh") != 0 {
		t.Errorf("gh ran %d times for bad options", w.calls("gh"))
	}
}

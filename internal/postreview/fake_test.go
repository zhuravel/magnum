package postreview

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
)

// The tests drive Run through the real github and gitx clients over a
// scripted execx.Fake: gh and git are faked, never run.

const (
	head     = "d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3"
	base     = "0123456789abcdef0123456789abcdef01234567"
	mergeSHA = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	runID    = "r-20261006T120000-7"
	login    = "talkable[bot]"
	reviews  = "repos/talkable/talkable/pulls/5/reviews"

	threadComments = "repos/talkable/talkable/pulls/5/comments/"
	convComments   = "repos/talkable/talkable/issues/5/comments"
)

func opts() Options {
	return Options{Owner: "talkable", Repo: "talkable", Number: 5, HeadSHA: head, RunID: runID, Login: login}
}

// prFile is one entry of GET pulls/{n}/files; a nil patch is a file GitHub
// sends no patch for.
type prFile struct {
	Filename string  `json:"filename"`
	Status   string  `json:"status"`
	Patch    *string `json:"patch"`
}

// appPatch: a hunk of app/x.rb with RIGHT lines 10-16 and LEFT lines
// 10-15, then a second hunk with RIGHT 40-45 and LEFT 39-43.
const appPatch = "@@ -10,6 +10,7 @@ class X\n ctx\n ctx\n ctx\n+added\n ctx\n-gone\n+new\n ctx\n" +
	"@@ -39,5 +40,6 @@ def y\n ctx\n ctx\n+added\n ctx\n ctx\n ctx"

// node is a review as the GraphQL list reports it.
type node struct {
	ID     int64
	State  string
	Body   string
	Author string // GraphQL login, no [bot]
	Bot    bool
	At     string // submittedAt (RFC 3339); "" is 2026-10-06T12:00:00Z
}

// world is a fake GitHub and checkout.
type world struct {
	t *testing.T

	prBase, prHead string
	files          []prFile
	compareFiles   []prFile // the comparison used when the PR moved on
	nodes          []node
	listErr        error
	listCut        bool // every page of the reviews says another follows (after it, or before it read newest first): the list is cut at the client's page limit
	// posts answer the POSTs in order; the default creates review 900.
	posts []func(c execx.Cmd) (execx.Result, error)
	// readback overrides the review GET returns (user, commit, state, body).
	readUser, readCommit, readState, readBody string
	readComments                              int // -1: as many as were sent
	// readMisses: the next readMisses GETs of a review (its comments too)
	// answer 404, as GitHub does for a review it created a moment ago.
	readMisses int
	// lateNodes are listed from the reviews list's lateAt-th read on: a
	// review GitHub created while the POST's answer was lost, listed late.
	lateNodes []node
	lateAt    int
	lists     int // the reviews lists read
	// prFails and listFails: the next prFails reads of the PR, and the next
	// listFails reads of its reviews, fail with no answer (a TLS handshake
	// timeout, a dropped connection); prRefusals answer the PR's read 403.
	prFails, listFails, prRefusals int
	slept                          []time.Duration

	gitDiffs map[string]string // path → git diff output
	missing  map[string]bool   // commits git does not have

	// threads are the review threads GraphQL lists; a reply posted adds
	// itself to its thread, as GitHub would.
	threads    []fakeThread
	threadsErr error
	// replyPosts answer the reply POSTs in order (nil: the default, which
	// creates comment 5000+n as the judge's identity).
	replyPosts []func(c execx.Cmd) (execx.Result, error)
	// issueComments are the conversation comments GraphQL lists; a comment
	// posted adds itself, as GitHub would, and its body to issuePosts.
	issueComments []fakeComment
	issuePosts    []string
	// issueAnswerLost: the next comment POST makes the comment and then
	// fails, as a call whose answer is lost does.
	issueAnswerLost bool
	// postAs, when set, is the GraphQL login of the App every reply and
	// conversation comment is posted as (magnum comment's fixer App): the
	// comment GitHub adds is the App's, and the answer carries its REST
	// login as user.login, or answerAs when that is set.
	postAs, answerAs string

	fake    *execx.Fake
	sent    []github.ReviewRequest
	replies []sentReply
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, prBase: base, prHead: head, readComments: -1,
		files:    []prFile{{Filename: "app/x.rb", Status: "modified", Patch: new(appPatch)}},
		gitDiffs: map[string]string{}, missing: map[string]bool{}}
	w.fake = &execx.Fake{Rules: []execx.Rule{
		{Prefix: []string{"gh"}, Fn: w.gh},
		{Prefix: []string{"git"}, Fn: w.git},
	}}
	return w
}

func (w *world) deps() Deps {
	return Deps{GitHub: &github.Client{Run: w.fake, Env: map[string]string{"GH_CONFIG_DIR": "/state/gh/talkable-app"}}, Git: gitx.New(w.fake), Dir: ".",
		Sleep: func(_ context.Context, d time.Duration) error { w.slept = append(w.slept, d); return nil }}
}

func (w *world) run(o Options, file string) Outcome {
	return Run(context.Background(), w.deps(), o, []byte(file))
}

func ok(v any) (execx.Result, error) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return execx.Result{Stdout: b}, nil
}

// apiFail mimics gh exiting 1 on an HTTP error with GitHub's JSON body.
func apiFail(c execx.Cmd, status int, message string, details ...string) (execx.Result, error) {
	body, _ := json.Marshal(map[string]any{"message": message, "errors": details, "status": fmt.Sprint(status)})
	stderr := fmt.Sprintf("gh: %s (HTTP %d)\n", message, status)
	return execx.Result{Stdout: body, Stderr: []byte(stderr), Code: 1}, &execx.ExitError{Cmd: c, Code: 1, Stderr: stderr}
}

func (w *world) gh(c execx.Cmd) (execx.Result, error) {
	args := c.Args
	if len(args) < 2 || args[0] != "api" {
		w.t.Fatalf("unexpected gh call %q", args)
	}
	if args[1] == "graphql" {
		if strings.Contains(string(c.Stdin), "reviewThreads") {
			return w.listThreads()
		}
		if strings.Contains(string(c.Stdin), "comments(last:") {
			return w.listIssueComments()
		}
		if w.listErr != nil {
			return execx.Result{}, w.listErr
		}
		if w.listFails > 0 {
			w.listFails--
			return execx.Result{}, &execx.RunError{Cmd: c, Err: errors.New("error connecting to api.github.com")}
		}
		if w.lists++; w.lists == w.lateAt {
			w.nodes = append(w.nodes, w.lateNodes...)
		}
		var nodes []map[string]any
		for _, n := range w.nodes {
			typ := "User"
			if n.Bot {
				typ = "Bot"
			}
			nodes = append(nodes, map[string]any{"databaseId": n.ID, "state": cmpOr(n.State, "COMMENTED"), "body": n.Body,
				"url":         fmt.Sprintf("https://github.com/talkable/talkable/pull/5#pullrequestreview-%d", n.ID),
				"submittedAt": cmpOr(n.At, "2026-10-06T12:00:00Z"), "commit": map[string]any{"oid": head},
				"author": map[string]any{"login": n.Author, "__typename": typ}})
		}
		return ok(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"reviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": w.listCut, "endCursor": "c", "hasPreviousPage": w.listCut, "startCursor": "c"},
				"nodes": nodes}}}}})
	}
	if args[1] == "-X" && args[2] == "POST" && args[3] == reviews {
		var req github.ReviewRequest
		if err := json.Unmarshal(c.Stdin, &req); err != nil {
			w.t.Fatalf("POST without a JSON body on stdin: %v", err)
		}
		w.sent = append(w.sent, req)
		if i := len(w.sent) - 1; i < len(w.posts) {
			return w.posts[i](c)
		}
		return ok(map[string]any{"id": 900, "html_url": "https://github.com/talkable/talkable/pull/5#pullrequestreview-900",
			"state": reviewState(req.Event), "commit_id": req.CommitID, "user": map[string]any{"login": login, "type": "Bot"}})
	}
	if len(args) > 3 && args[1] == "-X" && args[2] == "POST" && strings.HasPrefix(args[3], threadComments) && strings.HasSuffix(args[3], "/replies") {
		return w.postReply(c, args[3])
	}
	if len(args) > 3 && args[1] == "-X" && args[2] == "POST" && args[3] == convComments {
		return w.postIssueComment(c)
	}
	path := args[1]
	switch {
	case path == "repos/talkable/talkable/pulls/5" && w.prRefusals > 0:
		w.prRefusals--
		return apiFail(c, 403, "Resource not accessible by integration")
	case path == "repos/talkable/talkable/pulls/5" && w.prFails > 0:
		w.prFails--
		return execx.Result{}, &execx.RunError{Cmd: c, Err: errors.New("net/http: TLS handshake timeout")}
	case path == "repos/talkable/talkable/pulls/5":
		return ok(map[string]any{"base": map[string]any{"sha": w.prBase}, "head": map[string]any{"sha": w.prHead}})
	case strings.HasPrefix(path, "repos/talkable/talkable/pulls/5/files?per_page=100&page="):
		if strings.HasSuffix(path, "&page=1") {
			return ok(w.files)
		}
		return ok([]prFile{})
	case strings.HasPrefix(path, "repos/talkable/talkable/compare/"):
		return ok(map[string]any{"status": "ahead", "files": w.compareFiles})
	case strings.HasPrefix(path, reviews+"/"):
		if w.readMisses > 0 {
			w.readMisses--
			return apiFail(c, 404, "Not Found")
		}
		rest := strings.TrimPrefix(path, reviews+"/")
		id, tail, _ := strings.Cut(rest, "/")
		if tail != "" {
			n := w.readComments
			if n < 0 {
				n = 0
				if len(w.sent) > 0 {
					n = len(w.sent[len(w.sent)-1].Comments)
				}
			}
			comments := []map[string]any{}
			for i := range n {
				comments = append(comments, map[string]any{"id": i + 1, "path": "app/x.rb", "line": 12, "body": "x"})
			}
			return ok(comments)
		}
		state, body := w.readState, w.readBody
		if len(w.sent) > 0 {
			last := w.sent[len(w.sent)-1]
			state, body = cmpOr(state, reviewState(last.Event)), cmpOr(body, last.Body)
		}
		for _, n := range w.nodes {
			if fmt.Sprint(n.ID) == id {
				state, body = cmpOr(w.readState, cmpOr(n.State, "COMMENTED")), cmpOr(w.readBody, n.Body)
			}
		}
		return ok(map[string]any{"id": json.Number(id), "html_url": "https://github.com/talkable/talkable/pull/5#pullrequestreview-" + id,
			"state": state, "body": body, "commit_id": cmpOr(w.readCommit, head),
			"user": map[string]any{"login": cmpOr(w.readUser, login), "type": "Bot"}})
	}
	w.t.Fatalf("unexpected gh call %q", args)
	return execx.Result{}, nil
}

func (w *world) git(c execx.Cmd) (execx.Result, error) {
	args := c.Args
	if len(args) < 3 || args[0] != "-C" || args[1] != "." {
		w.t.Fatalf("git outside the current directory: %q", args)
	}
	switch args[2] {
	case "rev-parse":
		sha := strings.TrimSuffix(args[len(args)-1], "^{commit}")
		if w.missing[sha] {
			return execx.Result{Code: 1}, &execx.ExitError{Cmd: c, Code: 1}
		}
		return execx.Result{Stdout: []byte(sha + "\n")}, nil
	case "merge-base":
		return execx.Result{Stdout: []byte(mergeSHA + "\n")}, nil
	case "diff":
		path := strings.TrimPrefix(args[len(args)-1], ":(top,literal)")
		return execx.Result{Stdout: []byte(w.gitDiffs[path])}, nil
	}
	w.t.Fatalf("unexpected git call %q", args)
	return execx.Result{}, nil
}

// calls counts the recorded commands whose argv starts with prefix.
func (w *world) calls(prefix ...string) int { return len(w.fake.CallsWithPrefix(prefix...)) }

func (w *world) postCount() int { return w.calls("gh", "api", "-X", "POST") }

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// review renders a review file.
func review(event, body string, comments ...string) string {
	return fmt.Sprintf(`{"event":%q,"body":%q,"comments":[%s]}`, event, body, strings.Join(comments, ","))
}

func comment(path string, line int, extra string) string {
	s := fmt.Sprintf(`{"path":%q,"line":%d,"body":"**[P2] wrong total**"`, path, line)
	if extra != "" {
		s += "," + extra
	}
	return s + "}"
}

// fakeThread is a review thread as GraphQL lists it; its first comment
// starts it.
type fakeThread struct {
	Comments []fakeComment
}

// fakeComment is a review comment of a thread.
type fakeComment struct {
	ID     int64
	Author string // GraphQL login, no [bot]
	Bot    bool
	Body   string
	At     string // createdAt (RFC 3339); "" is 2026-10-06T12:00:00Z
	Review int64  // the review it belongs to; 0 is 77
}

// sentReply is a reply as the client posted it.
type sentReply struct {
	CommentID int64
	Body      string
}

// bot is a comment of the judge's identity (login "talkable[bot]").
func bot(id int64, body string) fakeComment {
	return fakeComment{ID: id, Author: "talkable", Bot: true, Body: body}
}

// human is a comment of the pull request's author.
func human(id int64, body string) fakeComment {
	return fakeComment{ID: id, Author: "alice", Body: body}
}

// thread is a review thread of the given comments, the first one starting it.
func thread(comments ...fakeComment) fakeThread { return fakeThread{Comments: comments} }

func (w *world) listThreads() (execx.Result, error) {
	if w.threadsErr != nil {
		return execx.Result{}, w.threadsErr
	}
	nodes := []map[string]any{}
	for i, t := range w.threads {
		comments := []map[string]any{}
		for _, c := range t.Comments {
			typ := "User"
			if c.Bot {
				typ = "Bot"
			}
			comments = append(comments, map[string]any{"databaseId": c.ID, "body": c.Body,
				"url":       fmt.Sprintf("https://github.com/talkable/talkable/pull/5#discussion_r%d", c.ID),
				"createdAt": cmpOr(c.At, "2026-10-06T12:00:00Z"), "author": map[string]any{"login": c.Author, "__typename": typ},
				"pullRequestReview": map[string]any{"databaseId": cmp.Or(c.Review, 77)}})
		}
		nodes = append(nodes, map[string]any{"id": fmt.Sprintf("PRRT_%d", i), "isResolved": false, "isOutdated": false,
			"path": "app/x.rb", "line": 12, "originalLine": 12, "diffSide": "RIGHT",
			"comments": map[string]any{"nodes": comments},
			"root":     map[string]any{"nodes": []map[string]any{{"originalCommit": map[string]any{"oid": head}, "diffHunk": "@@ -1 +1 @@"}}}})
	}
	return ok(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
		"reviewThreads": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": nodes}}}}})
}

// postReply answers POST pulls/5/comments/{id}/replies.
func (w *world) postReply(c execx.Cmd, path string) (execx.Result, error) {
	var id int64
	if _, err := fmt.Sscan(strings.TrimSuffix(strings.TrimPrefix(path, threadComments), "/replies"), &id); err != nil {
		w.t.Fatalf("reply path %q", path)
	}
	var req struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(c.Stdin, &req); err != nil {
		w.t.Fatalf("reply POST without a JSON body on stdin: %v", err)
	}
	w.replies = append(w.replies, sentReply{CommentID: id, Body: req.Body})
	if i := len(w.replies) - 1; i < len(w.replyPosts) && w.replyPosts[i] != nil {
		return w.replyPosts[i](c)
	}
	newID := int64(5000 + len(w.replies))
	for i, t := range w.threads {
		if len(t.Comments) > 0 && t.Comments[0].ID == id {
			w.threads[i].Comments = append(w.threads[i].Comments, w.poster(newID, req.Body, bot))
		}
	}
	return ok(w.answer(map[string]any{"id": newID, "html_url": fmt.Sprintf("https://github.com/talkable/talkable/pull/5#discussion_r%d", newID),
		"created_at": "2026-10-06T12:30:00Z", "in_reply_to_id": id}))
}

// poster is the comment GitHub adds for a post: the App's of postAs when
// it is set, else def's.
func (w *world) poster(id int64, body string, def func(int64, string) fakeComment) fakeComment {
	if w.postAs != "" {
		return fakeComment{ID: id, Author: w.postAs, Bot: true, Body: body}
	}
	return def(id, body)
}

// answer is a post's answer with the poster's user.login when postAs is
// set.
func (w *world) answer(a map[string]any) map[string]any {
	if w.postAs != "" {
		login, typ := cmpOr(w.answerAs, w.postAs+"[bot]"), "User"
		if strings.HasSuffix(login, "[bot]") {
			typ = "Bot"
		}
		a["user"] = map[string]any{"login": login, "type": typ}
	}
	return a
}

// listIssueComments answers the conversation's GraphQL list: every comment
// on one page.
func (w *world) listIssueComments() (execx.Result, error) {
	nodes := []map[string]any{}
	for _, c := range w.issueComments {
		typ := "User"
		if c.Bot {
			typ = "Bot"
		}
		nodes = append(nodes, map[string]any{"databaseId": c.ID, "body": c.Body,
			"url":       fmt.Sprintf("https://github.com/talkable/talkable/pull/5#issuecomment-%d", c.ID),
			"createdAt": cmpOr(c.At, "2026-10-06T12:00:00Z"), "author": map[string]any{"login": c.Author, "__typename": typ}, "authorAssociation": "MEMBER"})
	}
	return ok(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
		"comments": map[string]any{"pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": ""}, "nodes": nodes}}}}})
}

// postIssueComment answers POST issues/5/comments: comment 7000+n by the
// author.
func (w *world) postIssueComment(c execx.Cmd) (execx.Result, error) {
	var req struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(c.Stdin, &req); err != nil {
		w.t.Fatalf("comment POST without a JSON body on stdin: %v", err)
	}
	w.issuePosts = append(w.issuePosts, req.Body)
	newID := int64(7000 + len(w.issuePosts))
	w.issueComments = append(w.issueComments, w.poster(newID, req.Body, human))
	if w.issueAnswerLost {
		w.issueAnswerLost = false
		return apiFail(c, 502, "Bad Gateway")
	}
	return ok(w.answer(map[string]any{"id": newID, "html_url": fmt.Sprintf("https://github.com/talkable/talkable/pull/5#issuecomment-%d", newID)}))
}

package github

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// Synthetic pages in the shape of GitHub's reviewThreads connection: the
// first page has a resolved multi-line thread with a reply and an outdated
// one on deleted lines (diffSide LEFT, no startLine, a comment whose
// originalCommit is null) with a ghost reply; the second a single-line thread without startLine keys at all and an
// orphan comment without a review. "root" is the alias that carries the first
// comment's originalCommit and diffHunk.
const threadsPage1 = `{"data":{"rateLimit":{"limit":5000,"cost":1,"remaining":4990,"used":10,"resetAt":"2026-10-04T12:00:00Z"},
"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":true,"endCursor":"Y3Vyc29yOjE="},"nodes":[
 {"id":"PRRT_1","isResolved":true,"isOutdated":false,"path":"app/models/order.rb","line":42,"originalLine":40,"startLine":41,"originalStartLine":39,"diffSide":"RIGHT",
  "root":{"nodes":[{"originalCommit":{"oid":"1111111111111111111111111111111111111111"},"diffHunk":"@@ -38,3 +38,5 @@ def retry\n   ctx\n+  deliver\n+  deliver"}]},
  "comments":{"nodes":[
   {"databaseId":101,"body":"**[P2] Retry sends the email twice**\n\nDetails.","url":"https://github.com/talkable/talkable/pull/5#discussion_r101","createdAt":"2026-10-03T09:00:00Z","author":{"login":"talkable","__typename":"Bot"},"pullRequestReview":{"databaseId":9001}},
   {"databaseId":102,"body":"(Claude) Fixed in 1a2b3c4.","url":"https://github.com/talkable/talkable/pull/5#discussion_r102","createdAt":"2026-10-03T10:00:00Z","author":{"login":"octocat","__typename":"User"},"authorAssociation":"MEMBER","pullRequestReview":{"databaseId":9002}}]}},
 {"id":"PRRT_2","isResolved":false,"isOutdated":true,"path":"app/x.rb","line":null,"originalLine":7,"startLine":null,"originalStartLine":null,"diffSide":"LEFT",
  "root":{"nodes":[{"originalCommit":null,"diffHunk":"@@ -7 +7 @@\n-old\n+new"}]},
  "comments":{"nodes":[
   {"databaseId":103,"body":"**[P3] Wrong field name**","url":"u103","createdAt":"2026-10-03T09:00:00Z","author":{"login":"talkable","__typename":"Bot"},"pullRequestReview":{"databaseId":9001}},
   {"databaseId":104,"body":"by design","url":"u104","createdAt":"2026-10-03T11:00:00Z","author":null,"pullRequestReview":{"databaseId":9003}}]}}]}}}}}`

const threadsPage2 = `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":"Y3Vyc29yOjI="},"nodes":[
 {"id":"PRRT_3","isResolved":false,"isOutdated":false,"path":"lib/y.go","line":3,"originalLine":3,
  "root":{"nodes":[{"originalCommit":{"oid":"2222222222222222222222222222222222222222"},"diffHunk":"@@ -3 +3 @@\n-a\n+b"}]},
  "comments":{"nodes":[{"databaseId":105,"body":"a question","url":"u105","createdAt":"2026-10-03T12:00:00Z","author":{"login":"octocat","__typename":"User"},"pullRequestReview":null}]}}]}}}}}`

func TestReviewThreads(t *testing.T) {
	var cursors []any
	f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, req gqlReq) (execx.Result, error) {
		cursors = append(cursors, req.Variables["cursor"])
		if req.Variables["cursor"] == nil {
			return okResult(compact(t, threadsPage1))
		}
		return okResult(compact(t, threadsPage2))
	})}}
	c := &Client{Run: f, Env: map[string]string{"GH_CONFIG_DIR": "/state/gh/talkable-app"}}
	got, err := c.ReviewThreads(context.Background(), "talkable", "talkable", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cursors, []any{nil, "Y3Vyc29yOjE="}) {
		t.Fatalf("cursors = %v", cursors)
	}
	at := func(h int) time.Time { return time.Date(2026, 10, 3, h, 0, 0, 0, time.UTC) }
	want := []Thread{
		{ID: "PRRT_1", Path: "app/models/order.rb", Line: 42, OriginalLine: 40, StartLine: 41, OriginalStartLine: 39, DiffSide: "RIGHT", Resolved: true, CommentCount: 2, Comments: []ThreadComment{
			{ID: 101, AuthorLogin: "talkable", AuthorType: "Bot", Body: "**[P2] Retry sends the email twice**\n\nDetails.",
				URL: "https://github.com/talkable/talkable/pull/5#discussion_r101", CreatedAt: at(9), ReviewID: 9001,
				OriginalCommitOid: "1111111111111111111111111111111111111111", DiffHunk: "@@ -38,3 +38,5 @@ def retry\n   ctx\n+  deliver\n+  deliver"},
			{ID: 102, AuthorLogin: "octocat", AuthorType: "User", Body: "(Claude) Fixed in 1a2b3c4.",
				URL: "https://github.com/talkable/talkable/pull/5#discussion_r102", CreatedAt: at(10), ReviewID: 9002, AuthorAssociation: "MEMBER"},
		}},
		{ID: "PRRT_2", Path: "app/x.rb", OriginalLine: 7, DiffSide: "LEFT", Outdated: true, CommentCount: 2, Comments: []ThreadComment{
			{ID: 103, AuthorLogin: "talkable", AuthorType: "Bot", Body: "**[P3] Wrong field name**", URL: "u103", CreatedAt: at(9), ReviewID: 9001,
				DiffHunk: "@@ -7 +7 @@\n-old\n+new"},
			{ID: 104, Body: "by design", URL: "u104", CreatedAt: at(11), ReviewID: 9003},
		}},
		{ID: "PRRT_3", Path: "lib/y.go", Line: 3, OriginalLine: 3, CommentCount: 1, Comments: []ThreadComment{
			{ID: 105, AuthorLogin: "octocat", AuthorType: "User", Body: "a question", URL: "u105", CreatedAt: at(12),
				OriginalCommitOid: "2222222222222222222222222222222222222222", DiffHunk: "@@ -3 +3 @@\n-a\n+b"},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("threads = %+v\nwant %+v", got, want)
	}
	call := f.Calls[0]
	if call.Mutates || call.Env["GH_CONFIG_DIR"] != "/state/gh/talkable-app" {
		t.Errorf("call = %+v", call)
	}
	req := decodeReq(t, call)
	if req.Variables["first"] != float64(100) {
		t.Errorf("first = %v, want 100", req.Variables["first"])
	}
	q := oneLine(req.Query)
	for _, want := range []string{"reviewThreads(first: $first, after: $cursor)", "id isResolved isOutdated path line originalLine startLine originalStartLine",
		"resolvedBy { login __typename }",
		"comments(first: 50)", "authorAssociation author { login __typename } pullRequestReview { databaseId }",
		"root: comments(first: 1) { nodes { originalCommit { oid } diffHunk } }"} {
		if !strings.Contains(q, want) {
			t.Errorf("query lacks %q: %s", want, q)
		}
	}
}

// A thread says who resolved it, in Account form: autofix = "open" keeps a
// person's thread that the fixer resolved open, since a person's item never
// closes on the fixer's word alone. GitHub types resolvedBy as a User, so an
// App's resolution reads null, as a deleted account's does: "" (the engine
// takes it as the fixer App's on a person's thread).
func TestAllReviewThreadsReadsWhoResolvedAThread(t *testing.T) {
	f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, req gqlReq) (execx.Result, error) {
		return okResult(compact(t, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":"c1"},"nodes":[
		 {"id":"PRRT_1","isResolved":true,"isOutdated":false,"path":"a.rb","line":1,"originalLine":1,"resolvedBy":null,
		  "comments":{"totalCount":1,"nodes":[{"databaseId":1,"body":"x","url":"u1","createdAt":"2026-10-03T09:00:00Z","author":{"login":"rev-ann","__typename":"User"}}]}},
		 {"id":"PRRT_2","isResolved":true,"isOutdated":false,"path":"a.rb","line":2,"originalLine":2,"resolvedBy":{"login":"rev-ann","__typename":"User"},
		  "comments":{"totalCount":1,"nodes":[{"databaseId":2,"body":"y","url":"u2","createdAt":"2026-10-03T09:00:00Z","author":{"login":"rev-ann","__typename":"User"}}]}},
		 {"id":"PRRT_3","isResolved":false,"isOutdated":false,"path":"a.rb","line":3,"originalLine":3,"resolvedBy":null,
		  "comments":{"totalCount":1,"nodes":[{"databaseId":3,"body":"z","url":"u3","createdAt":"2026-10-03T09:00:00Z","author":{"login":"rev-ann","__typename":"User"}}]}}]}}}}}`))
	})}}
	got, _, err := (&Client{Run: f}).AllReviewThreads(context.Background(), "talkable", "talkable", 5)
	if err != nil {
		t.Fatal(err)
	}
	var by []string
	for _, th := range got {
		by = append(by, th.ResolvedBy)
	}
	if want := []string{"", "rev-ann", ""}; !reflect.DeepEqual(by, want) {
		t.Errorf("ResolvedBy = %q, want %q", by, want)
	}
	if q := oneLine(decodeReq(t, f.Calls[0]).Query); !strings.Contains(q, "resolvedBy { login __typename }") {
		t.Errorf("query lacks resolvedBy: %s", q)
	}
}

// AllReviewThreads says whether it read every thread: a list cut at
// threadsMaxPages pages (MaxReviewThreads threads) is incomplete, one whose
// last page says so is complete, however many pages it took. A reader that
// finds nothing open in a cut list cannot say that nothing is open.
func TestAllReviewThreadsSaysWhetherTheListIsComplete(t *testing.T) {
	pages := func(last int) *execx.Fake {
		calls := 0
		return &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, req gqlReq) (execx.Result, error) {
			calls++
			return okResult(compact(t, fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":%v,"endCursor":"c%d"},"nodes":[
			 {"id":"PRRT_%d","isResolved":true,"isOutdated":false,"path":"a.rb","line":1,"originalLine":1,"comments":{"totalCount":1,"nodes":[
			  {"databaseId":%d,"body":"x","url":"u","createdAt":"2026-10-03T09:00:00Z","author":null}]}}]}}}}}`, calls < last, calls, calls, calls)))
		})}}
	}
	for _, tc := range []struct {
		pages    int
		complete bool
	}{{1, true}, {threadsMaxPages, true}, {threadsMaxPages + 1, false}} {
		f := pages(tc.pages)
		got, complete, err := (&Client{Run: f}).AllReviewThreads(context.Background(), "talkable", "talkable", 5)
		if err != nil {
			t.Fatal(err)
		}
		if complete != tc.complete || len(got) != min(tc.pages, threadsMaxPages) || len(f.Calls) != min(tc.pages, threadsMaxPages) {
			t.Errorf("%d pages: %d threads in %d calls, complete %v, want %v", tc.pages, len(got), len(f.Calls), complete, tc.complete)
		}
	}
	if MaxReviewThreads != threadsPageSize*threadsMaxPages {
		t.Errorf("MaxReviewThreads = %d", MaxReviewThreads)
	}
}

// A page of threads whose answer passes execx.MaxOutput (diff hunks of
// generated files can make one 100-thread page 17 MB) came back cut, and
// the decode failed on the truncation marker ("invalid character '\n' in
// string"), so every read of the pull request's threads failed. Now the
// page is asked again at half the size, from the same cursor, down to one
// thread, and the pages after it keep the smaller size; one thread that
// still does not fit is an error that says the answer was too large.
func TestReviewThreadsAskSmallerPagesWhenAnAnswerIsCut(t *testing.T) {
	cut := func(body []byte) (execx.Result, error) {
		half := slices.Concat(body[:len(body)/2], []byte(execx.TruncationMarker))
		return execx.Result{Stdout: half, Truncated: true}, nil
	}
	type ask struct {
		first  float64
		cursor any
	}
	var asks []ask
	f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, req gqlReq) (execx.Result, error) {
		first, _ := req.Variables["first"].(float64)
		asks = append(asks, ask{first, req.Variables["cursor"]})
		page := threadsPage1
		if req.Variables["cursor"] != nil {
			page = threadsPage2
		}
		if first > 25 {
			return cut(compact(t, page))
		}
		return okResult(compact(t, page))
	})}}
	got, complete, err := (&Client{Run: f}).AllReviewThreads(context.Background(), "talkable", "talkable", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !complete || len(got) != 3 || got[0].ID != "PRRT_1" || got[2].ID != "PRRT_3" {
		t.Fatalf("threads = %+v, complete %v; want the 3 threads of both pages", got, complete)
	}
	want := []ask{{100, nil}, {50, nil}, {25, nil}, {25, "Y3Vyc29yOjE="}}
	if !reflect.DeepEqual(asks, want) {
		t.Fatalf("asked %v, want %v", asks, want)
	}

	asks = nil
	always := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, req gqlReq) (execx.Result, error) {
		first, _ := req.Variables["first"].(float64)
		asks = append(asks, ask{first, req.Variables["cursor"]})
		return cut(compact(t, threadsPage1))
	})}}
	_, _, err = (&Client{Run: always}).AllReviewThreads(context.Background(), "talkable", "talkable", 5)
	if !errors.Is(err, ErrAnswerTooLarge) || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("err = %v, want ErrAnswerTooLarge that names the cap", err)
	}
	var firsts []float64
	for _, a := range asks {
		firsts = append(firsts, a.first)
	}
	if !reflect.DeepEqual(firsts, []float64{100, 50, 25, 12, 6, 3, 1}) {
		t.Fatalf("page sizes asked = %v", firsts)
	}

	// Smaller pages still ask for MaxReviewThreads threads in all, no more.
	asked, calls := 0, 0
	endless := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, req gqlReq) (execx.Result, error) {
		first, _ := req.Variables["first"].(float64)
		calls++
		page := compact(t, fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":true,"endCursor":"c%d"},"nodes":[
		 {"id":"PRRT_%d","isResolved":true,"isOutdated":false,"path":"a.rb","line":1,"originalLine":1,"comments":{"totalCount":0,"nodes":[]}}]}}}}}`, calls, calls))
		if first > 12 {
			return cut(page)
		}
		asked += int(first)
		return okResult(page)
	})}}
	_, complete, err = (&Client{Run: endless}).AllReviewThreads(context.Background(), "talkable", "talkable", 5)
	if err != nil || complete || asked != MaxReviewThreads {
		t.Fatalf("pages of 12 asked for %d threads in all (complete %v, %v), want %d", asked, complete, err, MaxReviewThreads)
	}
}

func TestReviewThreadsEmptyAndErrors(t *testing.T) {
	empty := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api", "graphql"}, Result: execx.Result{Stdout: compact(t,
		`{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}}`)}}}}
	got, err := (&Client{Run: empty}).ReviewThreads(context.Background(), "talkable", "talkable", 5)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("no threads = %v, %v (want an empty, non-nil list)", got, err)
	}

	missing := &execx.Fake{Rules: []execx.Rule{{
		Prefix: []string{"gh", "api", "graphql"},
		Result: execx.Result{Stdout: fixture(t, "reviews_notfound.json"), Stderr: fixture(t, "reviews_notfound.stderr"), Code: 1},
	}}}
	if _, err := (&Client{Run: missing}).ReviewThreads(context.Background(), "talkable", "talkable", 99999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing PR = %v, want ErrNotFound", err)
	}
	if _, err := (&Client{Run: empty}).ReviewThreads(context.Background(), "talkable", "talkable", 0); err == nil {
		t.Fatal("PR 0: want an error")
	}
	if _, err := (&Client{Run: empty}).ReviewThreads(context.Background(), "", "talkable", 5); err == nil {
		t.Fatal("no owner: want an error")
	}
}

func TestReviewThreadsCopiesRootFieldsOntoTheFirstCommentOnly(t *testing.T) {
	// A thread whose "root" alias is missing or empty keeps plain comments;
	// replies never get the hunk of the first comment.
	body := `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[
	 {"id":"PRRT_a","isResolved":false,"isOutdated":false,"path":"a.go","line":1,"originalLine":1,
	  "comments":{"nodes":[{"databaseId":1,"body":"x","url":"u1","createdAt":"2026-10-03T09:00:00Z","author":null,"pullRequestReview":null}]}},
	 {"id":"PRRT_b","isResolved":false,"isOutdated":false,"path":"b.go","line":2,"originalLine":2,
	  "root":{"nodes":[{"originalCommit":{"oid":"3333333333333333333333333333333333333333"},"diffHunk":"@@ -2 +2 @@\n-a\n+b"}]},
	  "comments":{"nodes":[
	   {"databaseId":2,"body":"first","url":"u2","createdAt":"2026-10-03T09:00:00Z","author":null,"pullRequestReview":null},
	   {"databaseId":3,"body":"reply","url":"u3","createdAt":"2026-10-03T10:00:00Z","author":null,"pullRequestReview":null}]}},
	 {"id":"PRRT_c","isResolved":false,"isOutdated":false,"path":"c.go","line":3,"originalLine":3,
	  "root":{"nodes":[]},"comments":{"nodes":[]}}]}}}}}`
	c := &Client{Run: &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api", "graphql"}, Result: execx.Result{Stdout: compact(t, body)}}}}}
	got, err := c.ReviewThreads(context.Background(), "talkable", "talkable", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("threads = %+v", got)
	}
	if a := got[0].Comments[0]; a.OriginalCommitOid != "" || a.DiffHunk != "" || got[0].StartLine != 0 || got[0].OriginalStartLine != 0 {
		t.Errorf("thread without root or startLine = %+v", got[0])
	}
	b := got[1].Comments
	if b[0].OriginalCommitOid != "3333333333333333333333333333333333333333" || b[0].DiffHunk != "@@ -2 +2 @@\n-a\n+b" {
		t.Errorf("first comment = %+v", b[0])
	}
	if b[1].OriginalCommitOid != "" || b[1].DiffHunk != "" {
		t.Errorf("reply must not carry the root fields: %+v", b[1])
	}
	if len(got[2].Comments) != 0 {
		t.Errorf("thread without comments = %+v", got[2])
	}
}

// A thread with more comments than the first page holds gets its newest
// ones as its Tail, read by node id in one more query, so its latest
// comment (AllComments' last) is the real one; a thread the first page
// holds whole asks for none.
func TestReviewThreadsReadTheNewestCommentsOfALongThread(t *testing.T) {
	page := `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[
	 {"id":"PRRT_long","isResolved":false,"isOutdated":false,"path":"a.go","line":1,"originalLine":1,
	  "comments":{"totalCount":53,"nodes":[
	   {"databaseId":1,"body":"first","url":"u1","createdAt":"2026-10-03T09:00:00Z","author":{"login":"rev-ann","__typename":"User"},"authorAssociation":"MEMBER"},
	   {"databaseId":2,"body":"second","url":"u2","createdAt":"2026-10-03T09:01:00Z","author":{"login":"rev-ann","__typename":"User"},"authorAssociation":"MEMBER"}]}},
	 {"id":"PRRT_short","isResolved":false,"isOutdated":false,"path":"b.go","line":2,"originalLine":2,
	  "comments":{"totalCount":1,"nodes":[{"databaseId":9,"body":"only","url":"u9","createdAt":"2026-10-03T09:00:00Z","author":null}]}}]}}}}}`
	tails := `{"data":{"nodes":[{"id":"PRRT_long","comments":{"nodes":[
	 {"databaseId":2,"body":"second","url":"u2","createdAt":"2026-10-03T09:01:00Z","author":{"login":"rev-ann","__typename":"User"}},
	 {"databaseId":53,"body":"the author's answer","url":"u53","createdAt":"2026-10-03T12:00:00Z","author":{"login":"zhuravel","__typename":"User"},"authorAssociation":"OWNER"}]}}]}}`
	var asked []any
	f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, req gqlReq) (execx.Result, error) {
		if strings.Contains(req.Query, "nodes(ids: $ids)") {
			asked = append(asked, req.Variables["ids"])
			if q := oneLine(req.Query); !strings.Contains(q, "... on PullRequestReviewThread { id comments(last: 50) { nodes { databaseId body url createdAt authorAssociation") {
				t.Errorf("tails query = %s", q)
			}
			return okResult(compact(t, tails))
		}
		return okResult(compact(t, page))
	})}}
	got, err := (&Client{Run: f}).ReviewThreads(context.Background(), "talkable", "talkable", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(asked, []any{[]any{"PRRT_long"}}) {
		t.Fatalf("tails asked for %v, want the long thread alone", asked)
	}
	long := got[0]
	if long.CommentCount != 53 || len(long.Comments) != 2 || len(long.Tail) != 1 || long.Tail[0].ID != 53 || long.Tail[0].AuthorAssociation != "OWNER" {
		t.Fatalf("long thread = %+v", long)
	}
	if all := long.AllComments(); len(all) != 3 || all[2].AuthorLogin != "zhuravel" {
		t.Errorf("AllComments = %+v", all)
	}
	if short := got[1]; short.CommentCount != 1 || short.Tail != nil || len(short.AllComments()) != 1 {
		t.Errorf("short thread = %+v", short)
	}
}

package github

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// reviewNode is a review of a replies or reviews connection: a reply by
// login (a Bot when it ends in "-app") in one of magnum-app's threads,
// submitted at at (RFC 3339; "" = pending) with body.
func reviewNode(id, login, at, body string) string {
	typename, submitted := "User", "null"
	if strings.HasSuffix(login, "-app") {
		typename = "Bot"
	}
	if at != "" {
		submitted = fmt.Sprintf("%q", at)
	}
	return fmt.Sprintf(`{"id":%q,"submittedAt":%s,"author":{"login":%q,"__typename":%q},"authorAssociation":"MEMBER",`+
		`"comments":{"nodes":[{"body":%q,"replyTo":{"author":{"login":"magnum-app","__typename":"Bot"}}}]}}`, id, submitted, login, typename, body)
}

const seenNoteBody = "**Fix loop:** seen, not fixed yet.\n\n<!-- magnum:reply run=seen-900 kind=ack -->"

// A pull request's two seen notes hide the author's reply before them from
// Details (details_seen_note.json's #601: the last activity goes back to
// magnum's review). LastReviews reads ten reviews in the shape Details reads
// two, and AddReviews puts the reply where Details would have: a remark in
// time order that answers magnum's thread, and the last activity. The notes
// stay no activity, a pending review is no remark, and ReviewsFrom is the
// oldest review read while GitHub has older ones.
func TestLastReviewsFindsTheReplyTwoOwnRepliesHideFromDetails(t *testing.T) {
	window := `{"pageInfo":{"hasPreviousPage":true},"nodes":[` + strings.Join([]string{
		reviewNode("PRR_9", "magnum-app", "2026-12-21T08:30:00Z", "Agreed."),
		reviewNode("PRR_10", "alice", "2026-12-21T09:10:00Z", "It stays: the old orders are frozen."),
		reviewNode("PRR_11", "magnum-app", "2026-12-21T09:20:00Z", seenNoteBody),
		reviewNode("PRR_12", "magnum-app", "2026-12-21T09:21:00Z", seenNoteBody),
		reviewNode("PRR_13", "zhuravel", "", "draft"),
	}, ",") + `]}`
	var query string
	f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(_ execx.Cmd, req gqlReq) (execx.Result, error) {
		if strings.Contains(req.Query, "fragment PRDetails") {
			return okResult([]byte(strings.ReplaceAll(string(fixture(t, "details_seen_note.json")), `"replies":{"nodes"`, `"replies":{"pageInfo":{"hasPreviousPage":true},"nodes"`)))
		}
		query = oneLine(req.Query)
		return okResult(compact(t, `{"data":{"repository":{"p601":{"author":{"login":"alice","__typename":"User"},"reviews":`+window+`}}}}`))
	})}}
	c := &Client{Run: f}
	det, _, err := c.Details(context.Background(), "talkable", "talkable", []int{601})
	if err != nil {
		t.Fatal(err)
	}
	d := det[601]
	if at := d.ReviewsFrom.Format(time.RFC3339); at != "2026-12-21T09:20:00Z" {
		t.Errorf("Details' ReviewsFrom = %s, want the older of its two reviews", at)
	}
	got, err := c.LastReviews(context.Background(), "talkable", "talkable", []int{601})
	if err != nil || len(got) != 1 {
		t.Fatalf("last reviews = %+v, %v", got, err)
	}
	if want := "reviews(last: 10) { pageInfo { hasPreviousPage } nodes { id submittedAt author { login __typename } authorAssociation comments(first: 10) { nodes { body replyTo { author { login __typename } } } } } }"; !strings.Contains(query, want) {
		t.Errorf("query lacks %q: %s", want, query)
	}
	before := len(d.Remarks)
	d.AddReviews(got[601])
	if at := d.ActivityAt.Format(time.RFC3339); at != "2026-12-21T09:10:00Z" {
		t.Errorf("activity = %s, want the author's reply", at)
	}
	if at := d.ReviewsFrom.Format(time.RFC3339); at != "2026-12-21T08:30:00Z" {
		t.Errorf("ReviewsFrom = %s, want the oldest of the ten", at)
	}
	var ids []string
	for _, r := range d.Remarks {
		if r.Review {
			ids = append(ids, r.ID)
		}
		if r.ID == "PRR_10" && (r.Author != "alice" || !r.AnswersKnown || !slices.Equal(r.Answers, []string{"magnum-app[bot]"})) {
			t.Errorf("the reply reads as %+v", r)
		}
	}
	if len(d.Remarks) != before+2 || !slices.Equal(ids, []string{"PRR_9", "PRR_0", "PRR_10", "PRR_11", "PRR_12"}) {
		t.Errorf("reviews = %v of %d remarks (%d before)", ids, len(d.Remarks), before)
	}
}

// Details says that reviews are unread only while GitHub has older ones,
// and a PR without a timeline keeps its remarks and activity unknown.
func TestAReadThatHoldsEveryReviewHidesNone(t *testing.T) {
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api", "graphql"}, Result: execx.Result{Stdout: fixture(t, "details_seen_note.json")}}}}
	det, _, err := (&Client{Run: f}).Details(context.Background(), "talkable", "talkable", []int{601})
	if err != nil {
		t.Fatal(err)
	}
	if d := det[601]; !d.ReviewsFrom.IsZero() {
		t.Errorf("ReviewsFrom = %v with no older review", d.ReviewsFrom)
	}
	var d PRDetails
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	d.AddReviews(ReviewWindow{Remarks: []Remark{{Review: true, ID: "PRR_1", At: at}}, ActivityAt: at})
	if d.Remarks != nil || !d.ActivityAt.IsZero() {
		t.Errorf("without a timeline: %+v", d)
	}
}

// Ten pull requests go in one LastReviews call (11 requests each: 1 point).
// A call that fails gives back what was read before it, and a pull request
// GitHub does not resolve is missing.
func TestLastReviewsReadsTenPullRequestsACall(t *testing.T) {
	var asked [][]string
	f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, req gqlReq) (execx.Result, error) {
		as := aliases(req.Query)
		asked = append(asked, as)
		if len(asked) == 3 {
			return failResult(c, nil, []byte("HTTP 502"))
		}
		var prs []string
		for _, a := range as {
			if a == "7" {
				prs = append(prs, `"p7":null`)
				continue
			}
			prs = append(prs, fmt.Sprintf(`"p%s":{"author":null,"reviews":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}}`, a))
		}
		return okResult([]byte(`{"data":{"repository":{` + strings.Join(prs, ",") + `}}}`))
	})}}
	var nums []int
	for n := 1; n <= 25; n++ {
		nums = append(nums, n)
	}
	got, err := (&Client{Run: f}).LastReviews(context.Background(), "talkable", "talkable", nums)
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("err = %v, want the failed call's", err)
	}
	if _, ok := got[7]; len(got) != 19 || ok {
		t.Errorf("got %d pull requests (#7: %v), want the 19 the first two calls resolved", len(got), ok)
	}
	if len(asked) < 3 || len(asked[0]) != 10 || len(asked[1]) != 10 || len(asked[2]) != 5 {
		t.Errorf("calls = %v", asked)
	}
	if got, err := (&Client{Run: f}).LastReviews(context.Background(), "talkable", "talkable", nil); err != nil || len(got) != 0 {
		t.Errorf("no numbers: %v, %v", got, err)
	}
}

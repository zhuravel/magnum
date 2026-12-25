package postreview

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
)

// A review whose comments sit on added, context and deleted (LEFT) lines,
// one of them multi-line within a hunk, is posted once on the head with
// all its comments, the JSON on gh's stdin and none of the review's text in
// argv, and read back.
func TestRunPostsOnceWithTheJSONOnStdin(t *testing.T) {
	w := newWorld(t)
	file := review("REQUEST_CHANGES", "Blocking: 1 problem must be fixed before merging.",
		comment("app/x.rb", 13, ""),                                     // added
		comment("app/x.rb", 10, ""),                                     // context, RIGHT
		comment("app/x.rb", 14, `"side":"LEFT"`),                        // deleted
		comment("app/x.rb", 39, `"side":"LEFT"`),                        // context, LEFT
		comment("app/x.rb", 45, `"start_line":40,"start_side":"RIGHT"`), // one hunk
	)
	out := w.run(opts(), file)
	if out.Status != StatusPosted || out.ExitCode() != 0 {
		t.Fatalf("outcome = %+v", out)
	}
	if out.ReviewID != 900 || out.Event != "REQUEST_CHANGES" || out.State != "CHANGES_REQUESTED" || out.CommitID != head ||
		out.Comments == nil || *out.Comments != 5 || !out.MarkerAppended || out.EventDowngraded {
		t.Errorf("outcome = %+v", out)
	}
	if w.postCount() != 1 || len(w.sent) != 1 {
		t.Fatalf("%d POSTs", w.postCount())
	}
	sent := w.sent[0]
	if sent.CommitID != head || len(sent.Comments) != 5 || !strings.HasSuffix(sent.Body, RunMarker(runID, head)) {
		t.Errorf("sent = %+v", sent)
	}
	if c := sent.Comments[4]; c.Side != "RIGHT" || c.StartLine != 40 || c.StartSide != "RIGHT" {
		t.Errorf("multi-line comment = %+v", c)
	}
	post := w.fake.CallsWithPrefix("gh", "api", "-X", "POST")[0]
	if !post.Mutates || post.Env["GH_CONFIG_DIR"] != "/state/gh/talkable-app" || !slices.Contains(post.Args, "--input") {
		t.Errorf("POST = %+v", post)
	}
	for _, a := range post.Args {
		if strings.Contains(a, "Blocking") || strings.Contains(a, "wrong total") || strings.Contains(a, "magnum:run") {
			t.Errorf("review text in argv: %q", post.Args)
		}
	}
	if w.calls("git") != 0 {
		t.Errorf("git ran for files with patches: %d calls", w.calls("git"))
	}
}

// An anchor off the diff stops everything before any write: each bad
// comment is listed with why and the valid ranges of its file on its side.
func TestRunListsInvalidAnchorsAndPostsNothing(t *testing.T) {
	w := newWorld(t)
	file := review("COMMENT", "x",
		comment("app/x.rb", 12, ""),                // fine
		comment("app/x.rb", 20, ""),                // between the hunks
		comment("app/x.rb", 44, `"side":"LEFT"`),   // past the LEFT hunk
		comment("app/x.rb", 42, `"start_line":12`), // across two hunks
		comment("spec/x_spec.rb", 3, ""),           // not in the PR
	)
	out := w.run(opts(), file)
	if out.Status != StatusInvalidAnchors || out.ExitCode() != 2 {
		t.Fatalf("outcome = %+v", out)
	}
	want := []BadAnchor{
		{Index: 1, Path: "app/x.rb", Line: 20, Side: "RIGHT", Why: "line 20 is not in the diff of app/x.rb on RIGHT", Valid: []string{"10-16", "40-45"}},
		{Index: 2, Path: "app/x.rb", Line: 44, Side: "LEFT", Why: "line 44 is not in the diff of app/x.rb on LEFT", Valid: []string{"10-15", "39-43"}},
		{Index: 3, Path: "app/x.rb", Line: 42, StartLine: 12, Side: "RIGHT",
			Why: "start_line 12 and line 42 are in different hunks: a comment's lines must be in one hunk", Valid: []string{"10-16", "40-45"}},
		{Index: 4, Path: "spec/x_spec.rb", Line: 3, Side: "RIGHT", Why: "the pull request does not change spec/x_spec.rb", Valid: []string{}},
	}
	if !slices.EqualFunc(out.InvalidAnchors, want, func(a, b BadAnchor) bool {
		return a.Index == b.Index && a.Path == b.Path && a.Line == b.Line && a.StartLine == b.StartLine && a.Side == b.Side &&
			a.Why == b.Why && slices.Equal(a.Valid, b.Valid)
	}) {
		t.Errorf("invalid anchors =\n%+v\nwant\n%+v", out.InvalidAnchors, want)
	}
	if w.postCount() != 0 || w.calls("gh", "api", "graphql") != 0 {
		t.Errorf("posted or listed reviews after invalid anchors: %d POSTs", w.postCount())
	}
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"valid":[]`) {
		t.Errorf("a file outside the PR lists no ranges as []: %s", b)
	}
}

// A file GitHub lists without a patch (too large) is checked against git
// diff from the PR's merge base in the checkout.
func TestRunChecksAPatchlessFileWithGitDiff(t *testing.T) {
	w := newWorld(t)
	w.files = append(w.files, prFile{Filename: "db/structure.sql", Status: "modified"})
	w.gitDiffs["db/structure.sql"] = "diff --git a/db/structure.sql b/db/structure.sql\n--- a/db/structure.sql\n+++ b/db/structure.sql\n" +
		"@@ -100,3 +100,4 @@\n a\n+b\n c\n d"
	out := w.run(opts(), review("COMMENT", "x", comment("db/structure.sql", 101, ""), comment("db/structure.sql", 200, "")))
	if out.Status != StatusInvalidAnchors || len(out.InvalidAnchors) != 1 || out.InvalidAnchors[0].Index != 1 ||
		!slices.Equal(out.InvalidAnchors[0].Valid, []string{"100-103"}) {
		t.Fatalf("outcome = %+v", out)
	}
	diff := w.fake.CallsWithPrefix("git", "-C", ".", "diff")
	if len(diff) != 1 {
		t.Fatalf("%d git diffs", len(diff))
	}
	if args := diff[0].Args; !slices.Contains(args, mergeSHA) || !slices.Contains(args, head) || args[len(args)-1] != ":(top,literal)db/structure.sql" {
		t.Errorf("git diff args = %q", args)
	}
	if w.calls("git", "-C", ".", "merge-base") != 1 {
		t.Error("no merge base of base.sha and the head")
	}
}

// An anchor neither GitHub's patch nor the checkout can check (the base
// commit is not in the checkout) is kept: GitHub decides.
func TestRunKeepsAnAnchorNothingCanCheck(t *testing.T) {
	w := newWorld(t)
	w.files = append(w.files, prFile{Filename: "assets/logo.svg", Status: "modified"})
	w.missing[base] = true
	out := w.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, ""), comment("assets/logo.svg", 7, "")))
	if out.Status != StatusPosted || !slices.Equal(out.Unchecked, []int{1}) || len(w.sent) != 1 || len(w.sent[0].Comments) != 2 {
		t.Fatalf("outcome = %+v", out)
	}
	if w.calls("git", "-C", ".", "diff") != 0 {
		t.Error("git diff ran without the base commit")
	}
}

// A binary file's git diff has no hunks: kept, GitHub decides.
func TestRunKeepsAnAnchorOnABinaryFile(t *testing.T) {
	w := newWorld(t)
	w.files = append(w.files, prFile{Filename: "logo.png", Status: "modified"})
	w.gitDiffs["logo.png"] = "diff --git a/logo.png b/logo.png\nBinary files a/logo.png and b/logo.png differ\n"
	out := w.run(opts(), review("COMMENT", "x", comment("logo.png", 1, "")))
	if out.Status != StatusPosted || !slices.Equal(out.Unchecked, []int{0}) {
		t.Fatalf("outcome = %+v", out)
	}
}

// A review by the reviewer login already carrying the run's marker is the
// review: nothing is posted, the existing one is read back.
func TestRunAlreadyPostedShortCircuitsThePost(t *testing.T) {
	w := newWorld(t)
	w.nodes = []node{
		{ID: 700, Body: "older\n<!-- magnum:run=r-20261006T120000-6 head=d4e5f6a -->", Author: "talkable", Bot: true},
		{ID: 701, Body: "copied marker\n<!-- magnum:run=" + runID + " head=d4e5f6a -->", Author: "alice"},
		{ID: 702, State: "PENDING", Body: "pending\n<!-- magnum:run=" + runID + " head=d4e5f6a -->", Author: "talkable", Bot: true},
		{ID: 703, State: "CHANGES_REQUESTED", Body: "Blocking.\n<!-- magnum:run=" + runID + " head=d4e5f6a -->", Author: "talkable", Bot: true},
	}
	w.readComments = 2
	out := w.run(opts(), review("REQUEST_CHANGES", "Blocking: 1 problem.", comment("app/x.rb", 12, "")))
	if out.Status != StatusAlreadyPosted || out.ExitCode() != 0 || out.ReviewID != 703 || out.Event != "REQUEST_CHANGES" ||
		out.State != "CHANGES_REQUESTED" || *out.Comments != 2 {
		t.Fatalf("outcome = %+v", out)
	}
	if w.postCount() != 0 {
		t.Fatalf("%d POSTs after finding the marker", w.postCount())
	}
	if !strings.Contains(out.ReviewURL, "pullrequestreview-703") {
		t.Errorf("url = %s", out.ReviewURL)
	}
}

// The post-once guard needs every review of the PR: when GitHub has more
// than the list holds and none read carries the run's marker, the review
// may be among the ones left out, so nothing is posted. A marker found in
// the part read is the review all the same.
func TestRunPostsNothingWhenTheReviewsListIsIncomplete(t *testing.T) {
	w := newWorld(t)
	w.listCut = true
	w.nodes = []node{{ID: 700, Body: "older\n<!-- magnum:run=r-20261006T120000-6 head=d4e5f6a -->", Author: "talkable", Bot: true}}
	out := w.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusError || out.ExitCode() == 0 || !strings.Contains(out.Message, "more reviews") {
		t.Fatalf("outcome = %+v", out)
	}
	if w.postCount() != 0 {
		t.Fatalf("%d POSTs on an incomplete list", w.postCount())
	}

	w = newWorld(t)
	w.listCut = true
	w.nodes = []node{{ID: 703, Body: "x\n<!-- magnum:run=" + runID + " head=d4e5f6a -->", Author: "talkable", Bot: true}}
	if out := w.run(opts(), review("COMMENT", "x")); out.Status != StatusAlreadyPosted || out.ReviewID != 703 || w.postCount() != 0 {
		t.Fatalf("a marker in the part read: outcome = %+v, %d POSTs", out, w.postCount())
	}
}

// A former login's review carrying the marker counts as posted.
func TestRunAlreadyPostedByAFormerLogin(t *testing.T) {
	w := newWorld(t)
	w.nodes = []node{{ID: 710, Body: "x\n<!-- magnum:run=" + runID + " head=d4e5f6a -->", Author: "zhuravel"}}
	w.readUser = "zhuravel"
	o := opts()
	o.FormerLogins = []string{"zhuravel"}
	if out := w.run(o, review("COMMENT", "x")); out.Status != StatusAlreadyPosted || out.ReviewID != 710 {
		t.Fatalf("outcome = %+v", out)
	}
	// Without the former login it is someone else's review: posted anew.
	w2 := newWorld(t)
	w2.nodes = w.nodes
	if out := w2.run(opts(), review("COMMENT", "x")); out.Status != StatusPosted || w2.postCount() != 1 {
		t.Fatalf("outcome = %+v", out)
	}
}

// A dry run checks everything and prints the request it would send; it
// posts nothing and reads nothing back.
func TestRunDryRunPostsNothing(t *testing.T) {
	w := newWorld(t)
	o := opts()
	o.DryRun = true
	out := w.run(o, review("APPROVE", "No problems found. LGTM :shipit:", comment("app/x.rb", 12, "")))
	if out.Status != StatusDryRun || out.ExitCode() != 0 || out.PlannedReview == nil {
		t.Fatalf("outcome = %+v", out)
	}
	p := out.PlannedReview
	if p.CommitID != head || p.Event != "APPROVE" || len(p.Comments) != 1 || !strings.HasSuffix(p.Body, RunMarker(runID, head)) {
		t.Errorf("planned = %+v", p)
	}
	if w.postCount() != 0 || w.calls("gh", "api", "repos/talkable/talkable/pulls/5/reviews/900") != 0 {
		t.Error("a dry run wrote or read back")
	}
	b, _ := json.Marshal(out)
	for _, key := range []string{`"planned_review":{"commit_id":"` + head, `"comments":[{"path":"app/x.rb","line":12,"side":"RIGHT"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("JSON lacks %s: %s", key, b)
		}
	}
}

// A blind replay (--local-base with a dry run) checks the anchors against
// the checkout's diff of the pinned range and calls GitHub not at all.
func TestRunLocalBaseReadsNothingFromGitHub(t *testing.T) {
	w := newWorld(t)
	w.gitDiffs["app/x.rb"] = appPatch
	o := opts()
	o.DryRun, o.LocalBase = true, base
	out := w.run(o, review("COMMENT", "x", comment("app/x.rb", 12, ""), comment("app/x.rb", 30, ""), comment("lib/y.rb", 1, "")))
	if out.Status != StatusInvalidAnchors || len(out.InvalidAnchors) != 2 ||
		out.InvalidAnchors[1].Why != "the pull request does not change lib/y.rb" {
		t.Fatalf("outcome = %+v", out)
	}
	if w.calls("gh") != 0 {
		t.Errorf("%d gh calls in a blind replay", w.calls("gh"))
	}
	if args := w.fake.CallsWithPrefix("git", "-C", ".", "diff")[0].Args; !slices.Contains(args, base) {
		t.Errorf("git diff args = %q", args)
	}
	ok := w.run(o, review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if ok.Status != StatusDryRun || w.calls("gh") != 0 {
		t.Fatalf("outcome = %+v", ok)
	}
	o.DryRun = false
	if out := w.run(o, review("COMMENT", "x")); out.Status != StatusError || !strings.Contains(out.Message, "dry run only") {
		t.Errorf("--local-base without --dry-run: %+v", out)
	}
}

// When the PR moved on while the judge worked, the anchors are checked
// against the comparison of its base with the reviewed head, not the PR's
// newer diff.
func TestRunChecksAMovedPRAgainstTheReviewedHead(t *testing.T) {
	w := newWorld(t)
	w.prHead = "ffffffffffffffffffffffffffffffffffffffff"
	w.files = nil // the newer diff would not have app/x.rb
	w.compareFiles = []prFile{{Filename: "app/x.rb", Status: "modified", Patch: new(appPatch)}}
	out := w.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusPosted {
		t.Fatalf("outcome = %+v", out)
	}
	if w.calls("gh", "api", "repos/talkable/talkable/compare/"+base+"..."+head+"?per_page=1") != 1 {
		t.Errorf("no comparison of base...head: %v", w.fake.Calls)
	}
}

// GitHub refusing a verdict on the identity's own PR: the review goes out
// once more as COMMENT, and the outcome says so.
func TestRunRetriesASelfVerdictOnceAsComment(t *testing.T) {
	w := newWorld(t)
	w.posts = []func(execx.Cmd) (execx.Result, error){func(c execx.Cmd) (execx.Result, error) {
		return apiFail(c, 422, "Unprocessable Entity", "Review Can not approve your own pull request")
	}}
	out := w.run(opts(), review("APPROVE", "No problems found. LGTM :shipit:"))
	if out.Status != StatusPosted || !out.EventDowngraded || out.Event != "COMMENT" || out.State != "COMMENTED" {
		t.Fatalf("outcome = %+v", out)
	}
	if len(w.sent) != 2 || w.sent[0].Event != "APPROVE" || w.sent[1].Event != "COMMENT" || w.sent[1].Body != w.sent[0].Body {
		t.Fatalf("sent = %+v", w.sent)
	}
	if w.calls("gh", "api", "graphql") != 1 {
		t.Errorf("the refusal needs no marker check: %d lists", w.calls("gh", "api", "graphql"))
	}
	// A second refusal is not retried again.
	w2 := newWorld(t)
	refuse := func(c execx.Cmd) (execx.Result, error) {
		return apiFail(c, 422, "Unprocessable Entity", "Can not request changes on your own pull request")
	}
	w2.posts = []func(execx.Cmd) (execx.Result, error){refuse, refuse}
	if out := w2.run(opts(), review("REQUEST_CHANGES", "Blocking.")); out.Status != StatusRejected || len(w2.sent) != 2 {
		t.Fatalf("outcome = %+v after %d POSTs", out, len(w2.sent))
	}
}

// Any other 4xx is reported as rejected with GitHub's message, after a
// second look finds no review carrying the marker; it is never retried.
func TestRunReportsARefusedReviewWithoutRetrying(t *testing.T) {
	w := newWorld(t)
	w.posts = []func(execx.Cmd) (execx.Result, error){func(c execx.Cmd) (execx.Result, error) {
		return apiFail(c, 422, "Unprocessable Entity", "Pull request review thread line must be part of the diff")
	}}
	out := w.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusRejected || out.ExitCode() != 1 || !strings.Contains(out.Message, "must be part of the diff") {
		t.Fatalf("outcome = %+v", out)
	}
	if w.postCount() != 1 || w.calls("gh", "api", "graphql") != 2 {
		t.Errorf("%d POSTs, %d lists; want 1 and 2 (before, and to confirm)", w.postCount(), w.calls("gh", "api", "graphql"))
	}
}

// gitOutage answers a review POST as GitHub does while its Git service is
// down: a 422 whose one error detail joins the same words once per inline
// comment (a round of 2026-12-22 with 8 comments).
func gitOutage(comments int) func(execx.Cmd) (execx.Result, error) {
	detail := "Git service unavailable"
	switch {
	case comments == 2:
		detail += " and Git service unavailable"
	case comments > 2:
		detail = strings.Repeat("Git service unavailable, ", comments-1) + "and Git service unavailable"
	}
	return func(c execx.Cmd) (execx.Result, error) { return apiFail(c, 422, "Unprocessable Entity", detail) }
}

// GitHub answers a review 422 while its own Git service is down: no refusal
// of the review, so the same review goes out again after a wait, each time
// after a look for the run's marker, and it ends posted once.
func TestAReviewRefusedForGitHubsOwnOutageIsPostedAgain(t *testing.T) {
	file := review("COMMENT", "x", comment("app/x.rb", 12, ""), comment("app/x.rb", 13, ""), comment("app/x.rb", 14, ""))
	w := newWorld(t)
	w.posts = []func(execx.Cmd) (execx.Result, error){gitOutage(3), gitOutage(3)}
	out := w.run(opts(), file)
	if out.Status != StatusPosted || out.ReviewID != 900 || *out.Comments != 3 || out.Message != "" {
		t.Fatalf("outcome = %+v after %d POSTs", out, w.postCount())
	}
	if w.postCount() != 3 || !slices.Equal(w.slept, outageWaits[:2]) || w.lists != 3 {
		t.Errorf("%d POSTs, waits %v, %d lists; want 3 POSTs, a wait and a look before each one after the first", w.postCount(), w.slept, w.lists)
	}
	if !reflect.DeepEqual(w.sent[0], w.sent[2]) {
		t.Errorf("sent %+v, then %+v", w.sent[0], w.sent[2])
	}

	// An outage that outlasts the waits is a refusal, one POST per wait and
	// the first.
	down := newWorld(t)
	for range 10 {
		down.posts = append(down.posts, gitOutage(3))
	}
	out = down.run(opts(), file)
	if out.Status != StatusRejected || out.ExitCode() != 1 || down.postCount() != 1+len(outageWaits) || !slices.Equal(down.slept, outageWaits) ||
		!strings.Contains(out.Message, "Git service unavailable") {
		t.Fatalf("outcome = %+v after %d POSTs and waits %v", out, down.postCount(), down.slept)
	}

	// A try after the outage that GitHub refuses for the review's content
	// is final.
	other := newWorld(t)
	other.posts = []func(execx.Cmd) (execx.Result, error){gitOutage(3), func(c execx.Cmd) (execx.Result, error) {
		return apiFail(c, 422, "Unprocessable Entity", "Pull request review thread line must be part of the diff")
	}}
	if out = other.run(opts(), file); out.Status != StatusRejected || other.postCount() != 2 {
		t.Fatalf("outcome = %+v after %d POSTs", out, other.postCount())
	}
}

// A review whose POST GitHub answered with its outage, and which it lists
// all the same, is the posted review: the look before the next try finds
// it. A look that fails proves nothing, so nothing is posted after it, nor
// after a wait the run's end cut short.
func TestAReviewGitHubListsAfterItsOutageIsNotPostedAgain(t *testing.T) {
	w := newWorld(t)
	outage := []func(execx.Cmd) (execx.Result, error){gitOutage(1), gitOutage(1), gitOutage(1), gitOutage(1), gitOutage(1)}
	w.posts = slices.Clone(outage)
	w.posts[1] = func(c execx.Cmd) (execx.Result, error) {
		w.nodes = append(w.nodes, node{ID: 907, Body: w.sent[1].Body, Author: "talkable", Bot: true})
		return gitOutage(1)(c)
	}
	out := w.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusPosted || out.ReviewID != 907 || w.postCount() != 2 {
		t.Fatalf("outcome = %+v after %d POSTs", out, w.postCount())
	}

	blind := newWorld(t)
	blind.posts = slices.Clone(outage)
	blind.posts[0] = func(c execx.Cmd) (execx.Result, error) {
		blind.listFails = 100
		return gitOutage(1)(c)
	}
	out = blind.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusError || blind.postCount() != 1 || !strings.Contains(out.Message, "look for the run marker failed") {
		t.Fatalf("a look that failed: outcome = %+v after %d POSTs", out, blind.postCount())
	}

	cut := newWorld(t)
	cut.posts = slices.Clone(outage)
	d := cut.deps()
	d.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	out = Run(context.Background(), d, opts(), []byte(review("COMMENT", "x", comment("app/x.rb", 12, ""))))
	if out.Status != StatusError || cut.postCount() != 1 {
		t.Fatalf("a wait cut short: outcome = %+v after %d POSTs", out, cut.postCount())
	}
}

// Only a 422 whose every detail says that the Git service is unavailable,
// and nothing else, is GitHub's outage: one other word about the review and
// it is a refusal.
func TestGitHubsOutageIsToldFromARefusal(t *testing.T) {
	const down, line = "Git service unavailable", "Pull request review thread line must be part of the diff"
	for _, tc := range []struct {
		name    string
		status  int
		message string
		details []string
		want    bool
	}{
		{"one comment", 422, "Unprocessable Entity", []string{down}, true},
		{"two joined", 422, "Unprocessable Entity", []string{down + " and " + down}, true},
		{"three joined", 422, "Unprocessable Entity", []string{down + ", " + down + ", and " + down}, true},
		{"a detail each", 422, "Unprocessable Entity", []string{down, down}, true},
		{"another reason in the same detail", 422, "Unprocessable Entity", []string{down + ", " + line + ", and " + down}, false},
		{"another reason in its own detail", 422, "Unprocessable Entity", []string{down, line}, false},
		{"another reason alone", 422, "Unprocessable Entity", []string{line}, false},
		{"no details", 422, down, nil, false},
		{"another status", 403, "Forbidden", []string{down}, false},
	} {
		if got := outage(&github.APIError{Status: tc.status, Message: tc.message, Details: tc.details}); got != tc.want {
			t.Errorf("%s: outage = %v, want %v", tc.name, got, tc.want)
		}
	}
	if outage(errors.New(down)) {
		t.Error("an error GitHub did not answer taken for its outage")
	}
}

// A run whose reads GitHub answers only at the fourth try, or whose calls are
// slow, spends the time the waits between POSTs were planned with. No POST
// starts past outageCap: by then the judge may have run its line again, and
// two processes in the loop could both post. The run ends as an outage that
// outlasts the waits does.
func TestNoReviewIsPostedAgainPastTheOutageCap(t *testing.T) {
	for _, tc := range []struct {
		name             string
		prFails, looks   int           // reads that fail before the PR's, and each look after a POST, succeeds
		firstLook        int           // the same for the look before the first POST
		call             time.Duration // how long each POST takes
		posts            int
		spentAtTheLatest time.Duration
	}{
		{"every wait in turn", 0, 0, 0, 0, 4, 70 * time.Second},
		{"slow reads", 3, 3, 0, 0, 3, 86 * time.Second},
		{"slow reads from the start", 3, 3, 3, 0, 2, 86 * time.Second},
		{"slow calls", 0, 0, 0, 30 * time.Second, 2, 70 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.prFails, w.listFails = tc.prFails, tc.firstLook
				start := time.Now()
				var at []time.Duration
				for range 10 {
					w.posts = append(w.posts, func(c execx.Cmd) (execx.Result, error) {
						at = append(at, time.Since(start))
						time.Sleep(tc.call)
						w.listFails = tc.looks
						return gitOutage(1)(c)
					})
				}
				d := w.deps()
				d.Sleep = nil // the bubble's clock, so that waits and calls both take time
				out := Run(t.Context(), d, opts(), []byte(review("COMMENT", "x", comment("app/x.rb", 12, ""))))
				spent := time.Since(start)
				if out.Status != StatusRejected || !strings.Contains(out.Message, "Git service unavailable") {
					t.Errorf("outcome = %+v", out)
				}
				if len(at) != tc.posts || at[len(at)-1] > outageCap {
					t.Errorf("POSTs at %v; want %d, none past %s", at, tc.posts, outageCap)
				}
				if spent > tc.spentAtTheLatest {
					t.Errorf("the run took %s, want at most %s", spent, tc.spentAtTheLatest)
				}
			})
		})
	}
}

// The judge runs the command in one tool call: a Claude judge's moves to the
// background after 120 s (its default), and the daemon's post of a held
// review is killed after 3 minutes. No POST starts past outageCap, and the
// late looks after a last POST whose outcome is unclear (98 s) still fit
// the first. With every read of the rest slow too, the run only reads past
// it (168 s), within the second.
func TestTheWaitsOfOneRunFitTheJudgesToolCall(t *testing.T) {
	sum := func(ds []time.Duration) (s time.Duration) {
		for _, d := range ds {
			s += d
		}
		return s
	}
	if s := sum(outageWaits); s > outageCap {
		t.Errorf("the waits between POSTs are %s, past the cap %s: the last is never used", s, outageCap)
	}
	late := outageCap + sum(lateLookWaits)
	if late > 100*time.Second {
		t.Errorf("the late looks end after %s", late)
	}
	// The looks (at once and after each late wait), then the read-back of
	// the review and of its comments, each read again after readBackWaits.
	reads := time.Duration(1+len(lateLookWaits)+2) * sum(readBackWaits)
	if worst := late + reads; worst > 170*time.Second {
		t.Errorf("the waits of one run add up to %s", worst)
	}
}

// A failure whose outcome is unclear (a 502, a dropped connection) is
// settled by the marker: a review carrying it is the posted review, also
// one GitHub lists only a few seconds later. With none after those looks
// the run is an error, and the review is not posted again: GitHub cannot
// delete a submitted review, and it can list one later still.
func TestRunSettlesAnUnclearFailureByTheMarker(t *testing.T) {
	w := newWorld(t)
	w.posts = []func(execx.Cmd) (execx.Result, error){func(c execx.Cmd) (execx.Result, error) {
		// GitHub created the review, then the answer was lost.
		w.nodes = append(w.nodes, node{ID: 905, Body: w.sent[0].Body, Author: "talkable", Bot: true})
		return apiFail(c, 502, "Bad Gateway")
	}}
	out := w.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusPosted || out.ReviewID != 905 || w.postCount() != 1 || *out.Comments != 1 {
		t.Fatalf("outcome = %+v after %d POSTs", out, w.postCount())
	}

	// GitHub lists the review it created only at the third look.
	late := newWorld(t)
	late.posts = []func(execx.Cmd) (execx.Result, error){func(c execx.Cmd) (execx.Result, error) {
		late.lateNodes, late.lateAt = []node{{ID: 906, Body: late.sent[0].Body, Author: "talkable", Bot: true}}, 4
		return execx.Result{Stdout: []byte(""), Stderr: []byte("unexpected end of JSON input\n"), Code: 1},
			&execx.ExitError{Cmd: c, Code: 1, Stderr: "unexpected end of JSON input"}
	}}
	out = late.run(opts(), review("COMMENT", "x"))
	if out.Status != StatusPosted || out.ReviewID != 906 || late.postCount() != 1 || len(late.slept) == 0 {
		t.Fatalf("outcome = %+v after %d POSTs and waits %v", out, late.postCount(), late.slept)
	}

	// No review carries the marker after the looks: an error, one POST.
	none := newWorld(t)
	reset := func(c execx.Cmd) (execx.Result, error) {
		return execx.Result{}, &execx.RunError{Cmd: c, Err: errors.New("connection reset by peer")}
	}
	none.posts = []func(execx.Cmd) (execx.Result, error){reset, reset}
	out = none.run(opts(), review("COMMENT", "x"))
	if out.Status != StatusError || out.ExitCode() != 1 || none.postCount() != 1 || len(none.slept) != len(lateLookWaits) ||
		!strings.Contains(out.Message, "no review carries the run marker") {
		t.Fatalf("outcome = %+v after %d POSTs and waits %v", out, none.postCount(), none.slept)
	}
	if lists := none.calls("gh", "api", "graphql"); lists != 2+len(lateLookWaits) {
		t.Errorf("%d lists; want one before the POST, one at once and one per late look", lists)
	}
}

// GitHub can answer 404 for a review it created a moment ago (talkable
// round of 2026-12-10: the review read back 404, and was there 2 s later):
// the read-back waits and reads it again, a few times, before it says so.
func TestRunReadsBackAReviewGitHubShowsLate(t *testing.T) {
	w := newWorld(t)
	w.readMisses = 2
	out := w.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusPosted || out.ReviewID != 900 || w.postCount() != 1 || *out.Comments != 1 || len(w.slept) != 2 {
		t.Fatalf("outcome = %+v after %d POSTs and waits %v", out, w.postCount(), w.slept)
	}

	never := newWorld(t)
	never.readMisses = 100
	out = never.run(opts(), review("COMMENT", "x"))
	if out.Status != StatusError || out.ReviewID != 900 || never.postCount() != 1 ||
		!strings.Contains(out.Message, "read review 900 back") || !strings.Contains(out.Message, "404") {
		t.Fatalf("outcome = %+v after %d POSTs", out, never.postCount())
	}
	if gets, want := never.calls("gh", "api", reviews+"/900"), len(readBackWaits)+1; gets != want {
		t.Errorf("%d reads of the review; want %d", gets, want)
	}
}

// A read that GitHub did not answer (a TLS handshake timeout reading the PR,
// no connection listing its reviews: two rounds of 2026-11-24 and -25 ended
// in error so, and ran whole again) is read again after a wait; a refusal
// (4xx) is not.
func TestRunReadsAgainAReadGitHubDidNotAnswer(t *testing.T) {
	w := newWorld(t)
	w.prFails, w.listFails = 1, 1
	out := w.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusPosted || w.postCount() != 1 || len(w.slept) != 2 {
		t.Fatalf("outcome = %+v after %d POSTs and waits %v", out, w.postCount(), w.slept)
	}

	refused := newWorld(t)
	refused.prRefusals = 1
	out = refused.run(opts(), review("COMMENT", "x", comment("app/x.rb", 12, "")))
	if out.Status != StatusError || refused.postCount() != 0 || len(refused.slept) != 0 {
		t.Fatalf("outcome = %+v after %d POSTs and waits %v", out, refused.postCount(), refused.slept)
	}

	down := newWorld(t)
	down.listFails = 100
	out = down.run(opts(), review("COMMENT", "x"))
	if out.Status != StatusError || down.postCount() != 0 || len(down.slept) != len(readBackWaits) ||
		!strings.Contains(out.Message, "error connecting") {
		t.Fatalf("outcome = %+v after %d POSTs and waits %v", out, down.postCount(), down.slept)
	}
}

// The read-back must show the review as sent: the reviewer login, the head,
// the event's state, the marker and every comment.
func TestRunReportsReadBackMismatches(t *testing.T) {
	cases := []struct {
		name string
		set  func(w *world)
		want string
	}{
		{"login", func(w *world) { w.readUser = "alice" }, `its author is "alice", not "talkable[bot]"`},
		{"commit", func(w *world) { w.readCommit = base }, "its commit is \"" + base + "\", not the head"},
		{"comment count", func(w *world) { w.readComments = 1 }, "it has 1 inline comments, 2 were sent"},
		{"state", func(w *world) { w.readState = "COMMENTED" }, "its state is COMMENTED, not CHANGES_REQUESTED"},
		{"marker", func(w *world) { w.readBody = "edited" }, "its body lacks the run marker"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			tc.set(w)
			out := w.run(opts(), review("REQUEST_CHANGES", "Blocking.", comment("app/x.rb", 12, ""), comment("app/x.rb", 13, "")))
			if out.Status != StatusReadbackMismatch || out.ExitCode() != 1 || out.ReviewID != 900 ||
				!strings.Contains(strings.Join(out.Mismatches, "; "), tc.want) {
				t.Fatalf("outcome = %+v, want a mismatch %q", out, tc.want)
			}
		})
	}
}

// The run's facts are checked before anything runs.
func TestRunRefusesBadOptions(t *testing.T) {
	for name, set := range map[string]func(o *Options){
		"short head":   func(o *Options) { o.HeadSHA = "d4e5f6a" },
		"no login":     func(o *Options) { o.Login = "" },
		"no run id":    func(o *Options) { o.RunID = "" },
		"bad owner":    func(o *Options) { o.Owner = "-x" },
		"no PR number": func(o *Options) { o.Number = 0 },
	} {
		o := opts()
		set(&o)
		w := newWorld(t)
		if out := w.run(o, review("COMMENT", "x")); out.Status != StatusError || out.ExitCode() != 1 || len(w.fake.Calls) != 0 {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

// selfVerdict reads GitHub's error details, not only its message.
func TestSelfVerdictNeedsA422AboutTheOwnPR(t *testing.T) {
	if !selfVerdict(&github.APIError{Status: 422, Message: "Unprocessable Entity", Details: []string{"Can not approve your own pull request"}}) {
		t.Error("approve refusal not recognised")
	}
	if selfVerdict(&github.APIError{Status: 422, Message: "Unprocessable Entity", Details: []string{"line must be part of the diff"}}) ||
		selfVerdict(&github.APIError{Status: 403, Message: "Can not approve your own pull request"}) {
		t.Error("another refusal taken for a self-verdict")
	}
}

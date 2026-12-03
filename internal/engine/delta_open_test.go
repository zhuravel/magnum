package engine

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The judge's result files of the reviews these rows stand on, as
// store.ParseReviewResult reads them (the card's and the board's count).
var (
	// reviewFixP2 is the live case's round 2 (example/repo#9): COMMENTED
	// with one P2 to fix before merge and two optional P3s.
	reviewFixP2 = map[string]any{"event": "COMMENTED", "verdict": store.VerdictNonBlocking,
		"findings": map[string]int{"P0": 0, "P1": 0, "P2": 1, "P3": 2}}
	// reviewOptional left optional findings only.
	reviewOptional = map[string]any{"event": "COMMENTED", "verdict": store.VerdictNonBlocking,
		"findings": map[string]int{"P3": 2}}
	// reviewOpenP1 posted nothing new and kept an earlier P1 open.
	reviewOpenP1 = map[string]any{"event": "CHANGES_REQUESTED", "verdict": store.VerdictBlocking, "findings": map[string]int{},
		"previous_findings": map[string]any{"fixed": 1, "open": map[string]int{"P1": 1}, "answered": 0}}
)

// reviewedLeavingThenPushed is PR #2 reviewed at b1, the posted review's
// result file result, then pushed to b2 (three commits) whose delta is
// files, after one poll.
func reviewedLeavingThenPushed(t *testing.T, h *harness, result map[string]any, files []github.FileDelta) store.PR {
	t.Helper()
	recordReviewResult(h, h.reviewedPR(2, "b1"), result)
	h.gh.mu.Lock()
	if h.gh.files == nil {
		h.gh.files = map[string][]github.FileDelta{}
	}
	h.gh.files["b1...b2"] = files
	h.gh.compare["b1...b2"] = github.CompareStats{Commits: 3}
	h.gh.mu.Unlock()
	pollPR(h, time.Minute, 2, "b2")
	return h.pr(2)
}

// rereviewEvents are PR #2's pr.trivial_delta_rereview events.
func rereviewEvents(t *testing.T, h *harness) []store.Event {
	t.Helper()
	return kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "pr.trivial_delta_rereview")
}

// wantNoSkip fails when PR #2's push was let stand: a pr.trivial_delta
// event, or the skip's note on the card.
func wantNoSkip(t *testing.T, h *harness, pr store.PR) {
	t.Helper()
	if evs := trivialEvents(t, h); len(evs) != 0 {
		t.Fatalf("pr.trivial_delta events %+v: the review must not stand for the push", evs)
	}
	if v, ok := kvValue(h, KVPRTrivial(pr.ID)); ok {
		t.Fatalf("%s = %q: the card would read as a skip", KVPRTrivial(pr.ID), v)
	}
}

// The live case (example/repo#9): magnum's round posted COMMENTED with one
// P2 to fix before merge, about the PR's docs, and two optional P3s; minutes
// later the author pushed three commits that change only docs, to answer
// it. The review the push would carry leaves that P2 open, so the push is
// re-reviewed as any other: no skip, and the queue and an event say why.
// The re-review threshold does not hold it (the push has no code line): its
// round starts once the re-review interval allows, not after
// rereview_max_wait.
func TestADocsPushAfterAReviewWithAP2ToFixIsReReviewed(t *testing.T) {
	h := newHarness(t)
	pr := reviewedLeavingThenPushed(t, h, reviewFixP2, docsOnly)
	if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != "b1" {
		t.Fatalf("after a docs push to a review with a P2 to fix: state %s reviewed_sha %q, want rereview_pending at b1 (a re-review of b2)",
			pr.State, deref(pr.ReviewedSHA))
	}
	wantNoSkip(t, h, pr)
	const why = "the push changes docs only (2 files), but the review it would carry left 1 finding to fix before merge: re-review"
	queued := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "pr.rereview_pending")
	if len(queued) != 1 || !strings.Contains(queued[0].Message, "(new head b2; "+why+")") {
		t.Fatalf("pr.rereview_pending events %+v, want the queue to say %q", queued, why)
	}
	evs := rereviewEvents(t, h)
	want := "the push to b2 changes docs only (2 files) since the review of b1, but the review it would carry left 1 finding to fix before merge: re-review"
	if len(evs) != 1 || evs[0].Message != want {
		t.Fatalf("pr.trivial_delta_rereview events %+v\nwant %q", evs, want)
	}
	var data struct {
		Classes  []string
		Files    int
		Findings int
		From, To string
	}
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || !slices.Equal(data.Classes, []string{DeltaDocs}) || data.Files != 2 ||
		data.Findings != 1 || data.From != "b1" || data.To != "b2" {
		t.Fatalf("event data %s (%v)", evs[0].Data, err)
	}
	// The first round started 31 minutes ago: min_rereview_interval (30m)
	// allows the re-review now, long before rereview_max_wait (2h).
	pollPR(h, 30*time.Minute, 2, "b2")
	ins := h.rd.all()
	if len(ins) != 2 {
		t.Fatalf("rounds = %d, want the re-review of b2 (the re-review threshold must not hold a push with a finding left to fix)", len(ins))
	}
	if in := ins[1]; in.Kind != pipeline.KindRereview || in.TargetSHA != "b2" || in.DeltaCheck != nil || in.SameHead {
		t.Fatalf("round 2: kind %s target %s delta check %v same head %v, want a full re-review of b2", in.Kind, in.TargetSHA, in.DeltaCheck, in.SameHead)
	}
	if pr := h.wantState(2, store.PRReviewed); deref(pr.ReviewedSHA) != "b2" {
		t.Fatalf("after the re-review: reviewed_sha %q, want b2", deref(pr.ReviewedSHA))
	}
}

// A review whose findings are all optional (P3) leaves nothing to fix
// before merge: the same docs push lets it stand, as before.
func TestADocsPushAfterAReviewWithOnlyOptionalFindingsStands(t *testing.T) {
	h := newHarness(t)
	pr := reviewedLeavingThenPushed(t, h, reviewOptional, docsOnly)
	if pr.State != store.PRReviewed || deref(pr.ReviewedSHA) != "b2" {
		t.Fatalf("state %s reviewed_sha %q, want the review to stand at b2", pr.State, deref(pr.ReviewedSHA))
	}
	if evs := trivialEvents(t, h); len(evs) != 1 || !strings.Contains(evs[0].Message, "changes docs only (2 files)") {
		t.Fatalf("pr.trivial_delta events: %+v", evs)
	}
	if evs := rereviewEvents(t, h); len(evs) != 0 {
		t.Fatalf("pr.trivial_delta_rereview events %+v, want none", evs)
	}
	v, _ := kvValue(h, KVPRTrivial(pr.ID))
	if skip, ok := ParseTrivialSkip(v); !ok || skip.Note() != "docs-only push skipped (b1 → b2)" {
		t.Fatalf("%s = %q", KVPRTrivial(pr.ID), v)
	}
}

// A push of comments alone after a review that kept an earlier P1 open is
// re-reviewed too: the open finding counts as a new one does.
func TestACommentsPushAfterAReviewWithAnOpenP1IsReReviewed(t *testing.T) {
	h := newHarness(t)
	pr := reviewedLeavingThenPushed(t, h, reviewOpenP1, yamlComments)
	if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != "b1" {
		t.Fatalf("state %s reviewed_sha %q, want rereview_pending at b1", pr.State, deref(pr.ReviewedSHA))
	}
	wantNoSkip(t, h, pr)
	want := "the push to b2 changes comments only (1 file) since the review of b1, but the review it would carry left 1 finding to fix before merge: re-review"
	if evs := rereviewEvents(t, h); len(evs) != 1 || evs[0].Message != want {
		t.Fatalf("pr.trivial_delta_rereview events %+v\nwant %q", evs, want)
	}
}

// A push that only merges the base branch leaves the PR's own changes as
// they were: the review stands for it as before, a P2 to fix or not.
func TestABaseMergeAfterAReviewWithAP2ToFixStands(t *testing.T) {
	h := newHarness(t)
	recordReviewResult(h, h.reviewedPR(2, reviewedTip), reviewFixP2)
	setPushFiles(h, true, "ahead", ownBefore, ownAfterMerge)
	pollPR(h, time.Minute, 2, mergedHead)
	pr := h.pr(2)
	if pr.State != store.PRReviewed || deref(pr.ReviewedSHA) != mergedHead {
		t.Fatalf("state %s reviewed_sha %q, want the review to stand at the merge", pr.State, deref(pr.ReviewedSHA))
	}
	evs := trivialEvents(t, h)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "only merges master") {
		t.Fatalf("pr.trivial_delta events: %+v", evs)
	}
	if evs := rereviewEvents(t, h); len(evs) != 0 {
		t.Fatalf("pr.trivial_delta_rereview events %+v, want none", evs)
	}
}

// A base merge that also changes a comment beyond git's merge changes the
// PR's own files: after a review with a P2 to fix it is re-reviewed once
// git answers, and git's own event no longer says the review stands.
func TestABaseMergeWithACommentBeyondItAfterAReviewWithAP2ToFixIsReReviewed(t *testing.T) {
	w := newGitWorld(t)
	_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  # The default rate.\n  def value\n    0.1\n  end\nend\n",
		"require 'json'\nclass Rate\nend\n")
	if !w.mergeMaster() {
		t.Fatal("the merge conflicts")
	}
	merged := w.git("show", "HEAD:app/models/rate.rb")
	h2 := w.commit("comment", map[string]string{"app/models/rate.rb": strings.Replace(merged, "# The default rate.", "# The rate when none is set.", 1) + "\n"})
	merges := w.client(nil)
	h := newHarness(t, func(h *harness) { h.d.Merges = merges })
	recordReviewResult(h, h.reviewedPR(2, h1), reviewFixP2)
	w.push(h, h1, h2, true)
	pollPR(h, time.Minute, 2, h2)
	awaitMerge(t, merges, staging.MergeQuery{Reviewed: h1, Base: w.git("merge-base", "master", h2), Head: h2})
	pollPR(h, time.Minute, 2, h2)
	pr := h.pr(2)
	if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != h1 {
		t.Fatalf("state %s reviewed_sha %q, want rereview_pending at %s", pr.State, deref(pr.ReviewedSHA), h1[:7])
	}
	wantNoSkip(t, h, pr)
	const why = "merges master and changes comments only beyond that (3 commits, 1 file)"
	left := "but the review it would carry left 1 finding to fix before merge: re-review"
	if evs := rereviewEvents(t, h); len(evs) != 1 ||
		evs[0].Message != "the push to "+h2[:7]+" "+why+" since the review of "+h1[:7]+", "+left {
		t.Fatalf("pr.trivial_delta_rereview events %+v", evs)
	}
	wantRule(t, h, "git", "(comments only, "+left+")")
	queued := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "pr.rereview_pending")
	if len(queued) == 0 || !strings.Contains(queued[len(queued)-1].Message, "(git's answer on the base merge; the push "+why+", "+left+")") {
		t.Fatalf("pr.rereview_pending events %+v, want git's answer's queue to say why", queued)
	}
	if rec, ok := h.e.deltaRecord(h.ctx, pr.ID); !ok || !rec.LeftToFix || rec.From != h1 || rec.To != h2 {
		t.Fatalf("delta record %+v, %v; want one the re-review threshold does not hold", rec, ok)
	}
}

// A comments-only commit that arrives during the round whose review posts
// a P2 to fix is not covered by that review: the PR waits for its
// re-review, and the event says why.
func TestACommentCommitDuringAReviewThatPostsAP2ToFixIsReReviewed(t *testing.T) {
	h := newHarness(t)
	// The round posts its review with the judge's result file, as the
	// pipeline records it before the round ends.
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		res, err := h.rd.posted(h.ctx, in, len(h.rd.all()))
		if err != nil {
			return res, err
		}
		result, err := json.Marshal(reviewFixP2)
		if err == nil {
			_, err = h.st.DB().ExecContext(h.ctx, `INSERT INTO runs (id, pr_id, round, role, kind, target_sha, identity, reviewer_login,
  state, outcome, review_id, prompt_text, result_json, created_at)
  VALUES ('run-judge-1', ?, 1, 'codex-judge', 'initial', ?, ?, 'talkable[bot]', 'verified', 'posted', ?, 'p', ?, ?)`,
				in.PR.ID, in.TargetSHA, in.PR.Identity, res.ReviewID, string(result), store.FormatTime(h.clock.Now()))
		}
		if err != nil {
			return failRound(t, err)
		}
		return res, nil
	}
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
	h.tick()
	h.advance(5 * time.Minute)
	h.rd.gate = make(chan struct{})
	before := len(h.rd.all())
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.awaitRound(before)
	h.advance(time.Minute)
	h.gh.mu.Lock()
	h.gh.compare["b1...b2"] = github.CompareStats{Commits: 1}
	h.gh.files = map[string][]github.FileDelta{"b1...b2": yamlComments}
	h.gh.mu.Unlock()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	close(h.rd.gate)
	h.settle()
	pr := h.wantState(2, store.PRRereviewPending)
	if deref(pr.ReviewedSHA) != "b1" {
		t.Fatalf("reviewed_sha %q, want b1", deref(pr.ReviewedSHA))
	}
	wantNoSkip(t, h, pr)
	if got := h.rd.appended(); len(got) != 1 || !strings.Contains(got[0], "re-review follows") {
		t.Fatalf("review notes = %q, want the re-review's", got)
	}
	want := "the push to b2 changes comments only (1 file) since the review of b1, but the review it would carry left 1 finding to fix before merge: re-review"
	if evs := rereviewEvents(t, h); len(evs) != 1 || evs[0].Message != want {
		t.Fatalf("pr.trivial_delta_rereview events %+v\nwant %q", evs, want)
	}
}

// restartDaemon starts a new daemon on the same registry, through its
// start-up.
func restartDaemon(h *harness) {
	h.t.Helper()
	h.e = New(h.d)
	h.startup()
}

// The PRs a build before the rule left standing on such a push are healed
// once, at the daemon's start: PR #2's docs push to b2 was let stand on the
// review of b1, which leaves a P2 to fix before merge, and the PR sat
// reviewed. The start undoes the skip as this build would have decided it:
// reviewed_sha back at b1, rereview_pending with the usual throttle, the
// skip's note gone and an event that says why; its round re-reviews b2 in
// full, and a second start heals nothing more. A skip whose review leaves
// only optional findings, a skip of a base merge and a PR no longer
// eligible (muted) are left as they are.
func TestAStartReReviewsOnceADocsPushThatStoodOnAReviewWithAP2ToFix(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name   string
		result map[string]any
		mod    func(h *harness, pr store.PR)
		heals  bool
	}{
		{name: "a P2 to fix", result: reviewFixP2, heals: true},
		{name: "only optional findings", result: reviewOptional},
		{name: "a base-merge skip", result: reviewFixP2, mod: func(h *harness, pr store.PR) {
			v, _ := kvValue(h, KVPRTrivial(pr.ID))
			skip, _ := ParseTrivialSkip(v)
			skip.Classes = []string{DeltaBase}
			b, err := json.Marshal(skip)
			if err != nil {
				h.t.Fatal(err)
			}
			if err := h.st.SetKV(h.ctx, KVPRTrivial(pr.ID), string(b)); err != nil {
				h.t.Fatal(err)
			}
		}},
		{name: "a muted PR", result: reviewFixP2, mod: func(h *harness, pr store.PR) {
			if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("muted", true) }); err != nil {
				h.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			// The skip as an earlier build took it: no result on record
			// when the push came, the review's result recorded since.
			pr := reviewedThenPushed(t, h, "", docsOnly)
			if pr.State != store.PRReviewed || deref(pr.ReviewedSHA) != "b2" || len(trivialEvents(t, h)) != 1 {
				t.Fatalf("setup: state %s reviewed_sha %q, want the push let stand", pr.State, deref(pr.ReviewedSHA))
			}
			at := pr
			at.HeadSHA = "b1"
			recordReviewResult(h, at, tc.result)
			if tc.mod != nil {
				tc.mod(h, pr)
			}
			restartDaemon(h)
			pr = h.pr(2)
			if !tc.heals {
				if pr.State != store.PRReviewed || deref(pr.ReviewedSHA) != "b2" || len(rereviewEvents(t, h)) != 0 {
					t.Fatalf("state %s reviewed_sha %q, events %+v: want the skip left as it is", pr.State, deref(pr.ReviewedSHA), rereviewEvents(t, h))
				}
				if _, ok := kvValue(h, KVPRTrivial(pr.ID)); !ok {
					t.Fatal("the skip's note is gone, want it kept")
				}
				return
			}
			if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != "b1" || pr.HeadSHA != "b2" {
				t.Fatalf("after the start: state %s reviewed_sha %q head %s, want rereview_pending at b1 (a re-review of b2)",
					pr.State, deref(pr.ReviewedSHA), pr.HeadSHA)
			}
			if v, ok := kvValue(h, KVPRTrivial(pr.ID)); ok {
				t.Fatalf("%s = %q: the card would still read as a skip", KVPRTrivial(pr.ID), v)
			}
			const why = "the push to b2 (docs only, 2 files) stood on the review of b1, which left 1 finding to fix before merge: re-review, once"
			evs := rereviewEvents(t, h)
			if len(evs) != 1 || evs[0].Message != why {
				t.Fatalf("pr.trivial_delta_rereview events %+v\nwant %q", evs, why)
			}
			var data struct {
				Healed   bool
				Findings int
			}
			if err := json.Unmarshal(evs[0].Data, &data); err != nil || !data.Healed || data.Findings != 1 {
				t.Fatalf("event data %s (%v)", evs[0].Data, err)
			}
			queued := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "pr.rereview_pending")
			if len(queued) != 1 || !strings.Contains(queued[0].Message, "reviewed → rereview_pending ("+why+")") {
				t.Fatalf("pr.rereview_pending events %+v, want the queue to say %q", queued, why)
			}
			restartDaemon(h) // once: nothing more to heal
			if evs := rereviewEvents(t, h); len(evs) != 1 {
				t.Fatalf("pr.trivial_delta_rereview events after a second start: %+v, want the one", evs)
			}
			pollPR(h, 30*time.Minute, 2, "b2")
			ins := h.rd.all()
			if len(ins) != 2 {
				t.Fatalf("rounds = %d, want the re-review of b2", len(ins))
			}
			if in := ins[1]; in.Kind != pipeline.KindRereview || in.TargetSHA != "b2" || in.SameHead || deref(in.PR.ReviewedSHA) != "b1" {
				t.Fatalf("round 2: kind %s target %s same head %v reviewed %q, want a re-review of b1...b2",
					in.Kind, in.TargetSHA, in.SameHead, deref(in.PR.ReviewedSHA))
			}
		})
	}
}

// What a review leaves to fix before merge, as the card and the board count
// it, and which trivial pushes change the PR's own files.
func TestWhatAReviewLeavesToFixBeforeMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		sum    store.ReviewSummary
		n      int
		stands bool
	}{
		{"clean", store.ReviewSummary{Verdict: store.VerdictClean}, 0, true},
		{"optional only", store.ReviewSummary{Verdict: store.VerdictNonBlocking, Counts: [4]int{0, 0, 0, 2}, Simplifications: 1}, 0, true},
		{"an open P3", store.ReviewSummary{Verdict: store.VerdictNonBlocking, Open: 1, OpenCounts: &[4]int{0, 0, 0, 1}}, 0, true},
		{"a new P2", store.ReviewSummary{Verdict: store.VerdictNonBlocking, Counts: [4]int{0, 0, 1, 2}}, 1, false},
		{"a new P0 and an open P1", store.ReviewSummary{Verdict: store.VerdictBlocking, Counts: [4]int{1, 0, 0, 0}, Open: 1, OpenCounts: &[4]int{0, 1, 0, 0}}, 2, false},
		{"open of unknown priority", store.ReviewSummary{Verdict: store.VerdictNonBlocking, Open: 2}, 2, false},
		{"a blocking verdict alone", store.ReviewSummary{Verdict: store.VerdictBlocking}, 0, false},
	} {
		if n, stands := fixLeftBy(tc.sum); n != tc.n || stands != tc.stands {
			t.Errorf("%s: fixLeftBy = %d, %v; want %d, %v", tc.name, n, stands, tc.n, tc.stands)
		}
	}
	for _, tc := range []struct {
		classes []string
		own     bool
	}{
		{[]string{DeltaDocs}, true},
		{[]string{DeltaComments, DeltaWhitespace}, true},
		{[]string{DeltaBase, DeltaDocs}, true},
		{[]string{DeltaBase}, false},
		{[]string{DeltaEmpty}, false},
	} {
		if got := ownDelta(tc.classes); got != tc.own {
			t.Errorf("ownDelta(%q) = %v, want %v", tc.classes, got, tc.own)
		}
	}
}

package engine

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// missItem is a classifier's miss item for id, as it writes it, with extra
// fields ("" for none).
func missItem(id, extra string) string {
	return `{"id":"` + id + `","class":"miss","severity":"P1","title":"Coupon lookup ignores the site",` +
		`"lesson":"When a finder takes a code from the request, check it is scoped to the current tenant.",` +
		`"scope":"general","lines":[40,42],"match":["tenant","scope"]` + extra + `}`
}

// answers makes fc write the items given, as JSON, whatever it is asked.
func answers(fc *fakeClassifier, items ...string) {
	fc.answer = func(job ClassifyJob) (ClassifyResult, error) {
		return ClassifyResult{}, os.WriteFile(job.OutputPath, []byte(`{"items":[`+strings.Join(items, ",")+`]}`), 0o600)
	}
}

// retroPostedAt is when magnum's review of a retro test's PR was posted.
var retroPostedAt = time.Date(2026, 10, 4, 12, 0, 0, 0, time.Local)

// summaryReview gives PR 7 the inline comments of rev-ann's review 201 and its
// body, made ago before magnum's own review (9007) was posted (after it
// when ago is negative).
func summaryReview(h *harness, body string, ago time.Duration, inline ...github.Thread) {
	h.t.Helper()
	seedRetroGitHub(h, 7)
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	for i := range inline {
		inline[i].Comments[0].ReviewID, inline[i].Comments[0].CreatedAt = 201, retroPostedAt.Add(-ago)
	}
	h.gh.threads[7] = inline
	h.gh.allReviews[7] = []github.Review{{DatabaseID: 9007, State: "COMMENTED", Body: "Two findings.", CommitOid: retroShaA,
		AuthorLogin: "talkable", AuthorType: "Bot", SubmittedAt: retroPostedAt, URL: "https://github.com/talkable/talkable/pull/7#pullrequestreview-9007"}}
	if body != "" {
		h.gh.allReviews[7] = append(h.gh.allReviews[7], github.Review{DatabaseID: 201, State: "CHANGES_REQUESTED", Body: body, CommitOid: retroShaA,
			AuthorLogin: "rev-ann", AuthorType: "User", SubmittedAt: retroPostedAt.Add(-ago), URL: "https://github.com/talkable/talkable/pull/7#pullrequestreview-201"})
	}
}

// classified fails unless the retro classified pr.
func classified(h *harness, pr store.PR) {
	h.t.Helper()
	if rp, err := h.retroRecord(pr.ID); err != nil || rp.Status != store.RetroClassified {
		h.t.Fatalf("retro_prs = %+v, %v; want classified", rp, err)
	}
}

// TestAReviewSummaryThatRepeatsACaughtInlineCommentIsNoMiss: a review body
// has no line, so nothing near it catches it; when the one inline comment it
// sums up is next to a finding magnum posted, the classifier is told so, and
// a summary that adds nothing makes no row.
func TestAReviewSummaryThatRepeatsACaughtInlineCommentIsNoMiss(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	retroFinding(h, pr)
	summaryReview(h, retroBody, time.Hour, retroThread(105, "rev-ann", "app/models/coupon.rb", 80, retroShaA))
	answers(fc, `{"id":"r201","class":"summary"}`)
	h.requestRetro(RetroPayload{})

	classified(h, pr)
	if ms := h.misses(pr.ID); len(ms) != 0 {
		t.Fatalf("misses = %+v, want no row", ms)
	}
	if sum := h.retroLast(); sum.Misses != 0 || sum.Caught != 1 {
		t.Fatalf("summary = %+v, want 0 misses and the inline comment caught", sum)
	}
	h.noCommentText("pr:talkable/talkable#7")
}

// TestASummaryOfThreeCaughtInlineCommentsMakesNoMissRow is the case that
// failed live: three inline comments, each next to a posted finding, and a
// body of 250 to 300 characters that sums them up. The classifier gets all
// three with what became of them.
func TestASummaryOfThreeCaughtInlineCommentsMakesNoMissRow(t *testing.T) {
	body := "Requesting changes for three points, each with an inline comment: the calculator pages send what people type to analytics, " +
		"the banner that a filter hides stops the cleanup of the old id, and the share link keeps the figures in its hash. " +
		"The rest of the change reads well to me."
	if n := len(body); n < 250 || n > 300 {
		t.Fatalf("the body has %d characters", n)
	}
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	if err := h.st.RecordFindings(h.ctx, "r-7", pr.ID, 1, []store.Finding{
		{FindingID: "F1", Severity: "P2", Path: "app/models/coupon.rb", Line: 81, Verdict: store.FindingPosted, Title: "Replay records what people type"},
		{FindingID: "F2", Severity: "P3", Path: "app/models/coupon.rb", Line: 20, Verdict: store.FindingPosted, Title: "A hidden banner stops the cleanup"},
		{FindingID: "F3", Severity: "P2", Path: "app/models/same.rb", Line: 9, Verdict: store.FindingRejected, ReasonCode: "duplicate", Title: "The hash keeps the figures"},
	}); err != nil {
		t.Fatal(err)
	}
	summaryReview(h, body, time.Hour, retroThread(105, "rev-ann", "app/models/coupon.rb", 80, retroShaA),
		retroThread(106, "rev-ann", "app/models/coupon.rb", 21, retroShaA), retroThread(107, "rev-ann", "app/models/same.rb", 9, retroShaA))
	answers(fc, `{"id":"r201","class":"summary"}`)
	h.requestRetro(RetroPayload{})

	classified(h, pr)
	if ms := h.misses(pr.ID); len(ms) != 0 {
		t.Fatalf("misses = %+v, want no row", ms)
	}
	b, err := os.ReadFile(fc.jobs[0].CandidatesPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"id": "t105"`, `"id": "t106"`, `"id": "t107"`, `"found": "posted"`, `"found": "duplicate"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the candidates file lacks %s:\n%s", want, b)
		}
	}
}

// TestASummaryAndItsInlineCommentMakeOneMiss: an inline comment nobody
// caught is a miss of its own; the body that repeats it is no second one.
func TestASummaryAndItsInlineCommentMakeOneMiss(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	summaryReview(h, retroBody, time.Hour, retroThread(101, "rev-ann", "app/models/coupon.rb", 42, retroShaA))
	answers(fc, missItem("t101", ""), `{"id":"r201","class":"summary"}`)
	h.requestRetro(RetroPayload{})

	classified(h, pr)
	if ms := h.misses(pr.ID); len(ms) != 1 || ms["101"].Class != store.MissMiss {
		t.Fatalf("misses = %+v, want the inline comment's row alone", ms)
	}
	if sum := h.retroLast(); sum.Misses != 1 {
		t.Fatalf("summary = %+v, want 1 miss", sum)
	}
}

// TestASummaryWithAPointOfItsOwnKeepsItsRow: a body that says something its
// inline comments do not is classed for that point.
func TestASummaryWithAPointOfItsOwnKeepsItsRow(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	retroFinding(h, pr)
	summaryReview(h, retroBody, time.Hour, retroThread(105, "rev-ann", "app/models/coupon.rb", 80, retroShaA))
	answers(fc, missItem("r201", ""))
	h.requestRetro(RetroPayload{})

	classified(h, pr)
	if m := h.misses(pr.ID)["201"]; m.Class != store.MissMiss || m.Severity != "P1" || m.SourceKind != store.MissSourceReview {
		t.Fatalf("r201 = %+v, want a miss", m)
	}
}

// TestASummaryThatRepeatsAPostedFindingIsCaught: a body with no inline
// comment gets the findings magnum posted up to the commit it was made on,
// and one the classifier names caught it.
func TestASummaryThatRepeatsAPostedFindingIsCaught(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	if err := h.st.RecordFindings(h.ctx, "r-7", pr.ID, 1, []store.Finding{
		{FindingID: "F1", Severity: "P2", Path: "app/models/coupon.rb", Line: 81, Verdict: store.FindingPosted, Title: "Coupon totals round twice"},
	}); err != nil {
		t.Fatal(err)
	}
	summaryReview(h, retroBody, time.Hour)
	answers(fc, missItem("r201", `,"posted":"r-7/F1"`))
	h.requestRetro(RetroPayload{})

	classified(h, pr)
	if ms := h.misses(pr.ID); len(ms) != 0 {
		t.Fatalf("misses = %+v, want no row", ms)
	}
	if sum := h.retroLast(); sum.Misses != 0 || sum.Caught != 1 {
		t.Fatalf("summary = %+v, want the body caught", sum)
	}
}

// duplicateLink runs a retro on a PR whose judge rejected, as a duplicate
// and far from rev-ann's comment, the finding the classifier names for it;
// the comment was made ago before that review.
func duplicateLink(t *testing.T, ago time.Duration) (*harness, store.PR) {
	t.Helper()
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	if err := h.st.RecordFindings(h.ctx, "r-7", pr.ID, 1, []store.Finding{
		{FindingID: "F1", Severity: "P2", Path: "spec/models/coupon_spec.rb", Line: 30, Verdict: store.FindingRejected, ReasonCode: "duplicate",
			Title: "No example applies a coupon of another site"},
	}); err != nil {
		t.Fatal(err)
	}
	summaryReview(h, "", ago, retroThread(101, "rev-ann", "app/models/coupon.rb", 42, retroShaA))
	answers(fc, missItem("t101", `,"rejected":"r-7/F1"`))
	h.requestRetro(RetroPayload{})
	classified(h, pr)
	return h, pr
}

// TestAClassifierLinkToADuplicateFindingOfALaterReviewIsCaught: the judge
// read the comment and dropped its own finding as a duplicate of a thread
// that covers it, so magnum caught the comment, near the finding or not.
func TestAClassifierLinkToADuplicateFindingOfALaterReviewIsCaught(t *testing.T) {
	h, pr := duplicateLink(t, time.Hour)
	if ms := h.misses(pr.ID); len(ms) != 0 {
		t.Fatalf("misses = %+v, want no row", ms)
	}
	if sum := h.retroLast(); sum.Misses != 0 || sum.Caught != 1 {
		t.Fatalf("summary = %+v, want the comment caught", sum)
	}
}

// TestAClassifierLinkToADuplicateFindingOfAnEarlierReviewIsCoveredAndNoEditorInput:
// a comment made after the review keeps its row, but a thread covered its
// point already: it is no input of the skill editor and no learned case.
func TestAClassifierLinkToADuplicateFindingOfAnEarlierReviewIsCoveredAndNoEditorInput(t *testing.T) {
	h, pr := duplicateLink(t, -time.Hour)
	m := h.misses(pr.ID)["101"]
	if m.Class != store.MissMiss || m.Raised != store.MissRaisedRejected || m.ReasonCode != "duplicate" || m.FindingRef != "r-7/F1" {
		t.Fatalf("t101 = %+v, want its row, linked to the duplicate", m)
	}
	if ids, err := h.e.generalEvidence(h.ctx); err != nil || len(ids) != 0 {
		t.Fatalf("the editor's evidence = %q, %v; want none", ids, err)
	}
	if in, err := CountLearnInputs(h.ctx, h.st, h.cfg, h.layout); err != nil || in.EditorMisses != 0 {
		t.Fatalf("learn inputs = %+v, %v; want no miss for the editor", in, err)
	}
	if _, err := os.Stat(h.layout.LearnCorpus()); !os.IsNotExist(err) {
		t.Fatalf("the learned corpus holds a case: %v", err)
	}
}

// TestRetroAgainRepairsTheRowsOfAnEarlierRetro: rows an earlier retro stored
// as misses, and which the rules now call a repeated summary or a caught
// comment, are misses no more. They stay, since proposals name them, with
// their state and the reason, without the lesson; a comment with no row
// still gets none, and a second run changes nothing.
func TestRetroAgainRepairsTheRowsOfAnEarlierRetro(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	if err := h.st.RecordFindings(h.ctx, "r-7", pr.ID, 1, []store.Finding{
		{FindingID: "F1", Severity: "P2", Path: "app/models/coupon.rb", Line: 81, Verdict: store.FindingPosted, Title: "Coupon totals round twice"},
		{FindingID: "F2", Severity: "P2", Path: "spec/models/coupon_spec.rb", Line: 30, Verdict: store.FindingRejected, ReasonCode: "duplicate",
			Title: "No example applies a coupon of another site"},
	}); err != nil {
		t.Fatal(err)
	}
	summaryReview(h, retroBody, time.Hour, retroThread(101, "rev-ann", "app/models/coupon.rb", 42, retroShaA),
		retroThread(105, "rev-ann", "app/models/coupon.rb", 80, retroShaA), retroThread(106, "rev-ann", "app/models/coupon.rb", 82, retroShaA))
	for url, state := range map[string]string{"#discussion_r101": store.MissNew, "#discussion_r105": store.MissUsed, "#pullrequestreview-201": store.MissNew} {
		kind := store.MissSourceThread
		if strings.Contains(url, "review-") {
			kind = store.MissSourceReview
		}
		if _, err := h.st.UpsertMiss(h.ctx, store.Miss{PRID: pr.ID, SourceURL: pr.URL + url, SourceKind: kind, Reviewer: "rev-ann", ReviewedSHA: retroShaA,
			Class: store.MissMiss, Severity: "P1", Title: "Old", Lesson: "When X, check Y.", Scope: store.MissScopeGeneral, State: state}); err != nil {
			t.Fatal(err)
		}
	}
	answers(fc, missItem("t101", `,"rejected":"r-7/F2"`), `{"id":"r201","class":"summary"}`)
	for range 2 {
		h.requestRetro(RetroPayload{PRs: []int64{pr.ID}, Again: true})
		classified(h, pr)
		ms := h.misses(pr.ID)
		if len(ms) != 3 {
			t.Fatalf("misses = %+v, want the three old rows alone", ms)
		}
		for id, want := range map[string][2]string{"101": {"caught", store.MissNew}, "105": {"caught", store.MissUsed}, "201": {"summary", store.MissNew}} {
			if m := ms[id]; m.Class != store.MissOutside || m.OutsideReason != want[0] || m.State != want[1] || m.Lesson != "" || m.Severity != "" {
				t.Errorf("%s = %+v, want outside:%s, state %s, no lesson", id, m, want[0], want[1])
			}
		}
	}
	h.advance(time.Second)
	if evs := h.noCommentText("pr:talkable/talkable#7"); !slices.Contains(eventKinds(evs), "retro.ok") {
		t.Fatalf("events = %v", eventKinds(evs))
	}
}

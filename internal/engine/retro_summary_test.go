package engine

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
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

// retroPostedAt is when magnum's review 9007 of a retro test's PR was
// posted (retroPR).
func retroPostedAt(h *harness) time.Time { return h.clock.Now().Add(-48 * time.Hour) }

// noRow is the last retro.ok event's list of the comments that got no row.
func noRow(h *harness) []string {
	h.t.Helper()
	var data struct {
		NoRow []string `json:"no_row"`
	}
	for _, ev := range h.noCommentText("pr:talkable/talkable#7") {
		if ev.Kind == "retro.ok" {
			data.NoRow = nil
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	return data.NoRow
}

// summaryReview gives PR 7 the inline comments of rev-ann's review 201 and its
// body, made ago before magnum's own review (9007) was posted (after it
// when ago is negative).
func summaryReview(h *harness, body string, ago time.Duration, inline ...github.Thread) {
	h.t.Helper()
	postedAt := retroPostedAt(h)
	seedRetroGitHub(h, 7)
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	for i := range inline {
		inline[i].Comments[0].ReviewID, inline[i].Comments[0].CreatedAt = 201, postedAt.Add(-ago)
	}
	h.gh.threads[7] = inline
	h.gh.allReviews[7] = []github.Review{{DatabaseID: 9007, State: "COMMENTED", Body: "Two findings.", CommitOid: retroShaA,
		AuthorLogin: "talkable", AuthorType: "Bot", SubmittedAt: postedAt, URL: "https://github.com/talkable/talkable/pull/7#pullrequestreview-9007"}}
	if body != "" {
		h.gh.allReviews[7] = append(h.gh.allReviews[7], github.Review{DatabaseID: 201, State: "CHANGES_REQUESTED", Body: body, CommitOid: retroShaA,
			AuthorLogin: "rev-ann", AuthorType: "User", SubmittedAt: postedAt.Add(-ago), URL: "https://github.com/talkable/talkable/pull/7#pullrequestreview-201"})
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
	if got, want := noRow(h), []string{"r201: summary"}; !slices.Equal(got, want) {
		t.Fatalf("no row for %q, want %q", got, want)
	}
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
	if got, want := noRow(h), []string{"r201: summary"}; !slices.Equal(got, want) {
		t.Fatalf("no row for %q, want %q", got, want)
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
	if got, want := noRow(h), []string{"r201: summary"}; !slices.Equal(got, want) {
		t.Fatalf("no row for %q, want %q", got, want)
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
	if got, want := noRow(h), []string{"r201: posted r-7/F1"}; !slices.Equal(got, want) {
		t.Fatalf("no row for %q, want %q", got, want)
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
	if got, want := noRow(h), []string{"t101: duplicate r-7/F1"}; !slices.Equal(got, want) {
		t.Fatalf("no row for %q, want %q", got, want)
	}
}

// TestAClassifierLinkToADuplicateFindingOfAnEarlierReviewIsCoveredAndNoEditorInput:
// a comment made after the review keeps its row, but magnum had found its
// point and a thread had it already: it is no input of the skill editor and
// no learned case.
func TestAClassifierLinkToADuplicateFindingOfAnEarlierReviewIsCoveredAndNoEditorInput(t *testing.T) {
	h, pr := duplicateLink(t, -time.Hour)
	m := h.misses(pr.ID)["101"]
	if m.Class != store.MissMiss || m.Raised != store.MissRaisedRejected || m.ReasonCode != "covered" || m.FindingRef != "r-7/F1" || !m.Covered {
		t.Fatalf("t101 = %+v, want its row, linked to the duplicate and covered", m)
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

// TestADuplicateNearALaterCommentOnAnotherPointHidesNothing: a duplicate one
// line above a comment made after its review may have another point. Only
// the classifier links one; when it names none, the comment is a miss, not
// raised, and the skill editor gets it.
func TestADuplicateNearALaterCommentOnAnotherPointHidesNothing(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	if err := h.st.RecordFindings(h.ctx, "r-7", pr.ID, 1, []store.Finding{{FindingID: "F1", Severity: "P2", Path: "app/models/coupon.rb", Line: 50,
		Verdict: store.FindingRejected, ReasonCode: "duplicate", Title: "Coupon totals round twice"}}); err != nil {
		t.Fatal(err)
	}
	summaryReview(h, "", -time.Hour, retroThread(101, "rev-ann", "app/models/coupon.rb", 51, retroShaA))
	answers(fc, missItem("t101", ""))
	h.requestRetro(RetroPayload{})

	classified(h, pr)
	if m := h.misses(pr.ID)["101"]; m.Class != store.MissMiss || m.Raised != store.MissRaisedNone || m.FindingRef != "" || m.ReasonCode != "" {
		t.Fatalf("t101 = %+v, want a miss with no link", m)
	}
	if ids, err := h.e.generalEvidence(h.ctx); err != nil || len(ids) != 1 {
		t.Fatalf("the editor's evidence = %q, %v; want the miss", ids, err)
	}
}

// secondReview records magnum's review 9008 of PR 7, round 2 (run r-7b), on
// sha, posted 10 hours after its first, with the finding its judge dropped
// as a duplicate.
func secondReview(h *harness, pr store.PR, sha, path string, line int) {
	h.t.Helper()
	at := retroPostedAt(h).Add(10 * time.Hour)
	if _, err := h.st.CreateRun(h.ctx, store.Run{ID: "r-7b", PRID: pr.ID, Round: 2, Role: "codex-judge", Kind: store.RunRereview, TargetSHA: sha,
		Identity: "talkable-app", ReviewerLogin: "talkable[bot]", State: store.RunPending}); err != nil {
		h.t.Fatal(err)
	}
	if err := h.st.UpdateRun(h.ctx, "r-7b", func(u *store.RunUpdate) {
		u.Set("review_id", int64(9008))
		u.Set("review_commit", sha)
		u.Set("verified_at", at)
	}); err != nil {
		h.t.Fatal(err)
	}
	if err := h.st.RecordFindings(h.ctx, "r-7b", pr.ID, 2, []store.Finding{{FindingID: "F1", Severity: "P2", Path: path, Line: line,
		Verdict: store.FindingRejected, ReasonCode: "duplicate", Title: "A coupon of another site applies"}}); err != nil {
		h.t.Fatal(err)
	}
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	h.gh.allReviews[7] = append(h.gh.allReviews[7], github.Review{DatabaseID: 9008, State: "COMMENTED", Body: "Nothing new.", CommitOid: sha,
		AuthorLogin: "talkable", AuthorType: "Bot", SubmittedAt: at, URL: "https://github.com/talkable/talkable/pull/7#pullrequestreview-9008"})
}

// TestADuplicateOfALaterRoundHidesNoMissOfTheFirst: magnum reviewed a head
// and said nothing, a person commented on it, and the next round found the
// same problem and dropped its copy as a duplicate of the person's thread.
// The first round missed it, whether the next one read a new head or the
// same one again: the comment is a miss, not raised, and the skill editor
// and the learned corpus get it.
func TestADuplicateOfALaterRoundHidesNoMissOfTheFirst(t *testing.T) {
	storetest.Parallel(t)
	for name, tc := range map[string]struct {
		sha, path string
		line      int
		extra     string
	}{
		"a new head, by the classifier":      {retroShaB, "spec/models/coupon_spec.rb", 30, `,"rejected":"r-7b/F1"`},
		"the same head, by the classifier":   {retroShaA, "spec/models/coupon_spec.rb", 30, `,"rejected":"r-7b/F1"`},
		"the same head, by path and by line": {retroShaA, "app/models/coupon.rb", 42, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fc := &fakeClassifier{}
			h := newHarness(t, withClassifier(fc))
			pr := retroPR(h, 7, 24*time.Hour)
			summaryReview(h, "", -time.Hour, retroThread(101, "rev-ann", "app/models/coupon.rb", 42, retroShaA))
			secondReview(h, pr, tc.sha, tc.path, tc.line)
			answers(fc, missItem("t101", tc.extra))
			h.requestRetro(RetroPayload{})
			classified(h, pr)

			if m := h.misses(pr.ID)["101"]; m.Class != store.MissMiss || m.Raised != store.MissRaisedNone || m.FindingRef != "" {
				t.Fatalf("t101 = %+v, want a miss with no link", m)
			}
			if ids, err := h.e.generalEvidence(h.ctx); err != nil || len(ids) != 1 {
				t.Fatalf("the editor's evidence = %q, %v; want the miss", ids, err)
			}
			if _, err := os.Stat(h.layout.LearnCorpus()); err != nil {
				t.Fatalf("no learned case: %v", err)
			}
		})
	}
}

// TestStoredDuplicateLinksHideOnlyWhatAThreadCovered: rows an earlier retro
// linked to a duplicate. The registry holds neither the comment's time nor
// who made the link, so a row is covered, and kept from the skill editor,
// only when the finding is not near the comment, so the classifier named it,
// and no earlier round had reviewed the comment's commit, so no order of
// events makes it a miss of that round. A duplicate near the comment, of a
// later round, or of a run that is gone hides nothing.
func TestStoredDuplicateLinksHideOnlyWhatAThreadCovered(t *testing.T) {
	h := newHarness(t)
	pr := retroPR(h, 7, 24*time.Hour)
	seedRetroGitHub(h, 7)
	secondReview(h, pr, retroShaB, "spec/models/coupon_spec.rb", 30)
	if err := h.st.RecordFindings(h.ctx, "r-7", pr.ID, 1, []store.Finding{
		{FindingID: "F1", Severity: "P2", Path: "spec/models/coupon_spec.rb", Line: 30, Verdict: store.FindingRejected, ReasonCode: "duplicate", Title: "No example"},
		{FindingID: "F2", Severity: "P2", Path: "app/models/coupon.rb", Line: 45, Verdict: store.FindingRejected, ReasonCode: "duplicate", Title: "Near"},
	}); err != nil {
		t.Fatal(err)
	}
	var want []string
	for i, ref := range []string{"r-7/F1", "r-7/F2", "r-7b/F1", "r-9/F1"} {
		m, err := h.st.UpsertMiss(h.ctx, store.Miss{PRID: pr.ID, SourceURL: pr.URL + "#discussion_r" + itoa(int64(300+i)), SourceKind: store.MissSourceThread,
			Reviewer: "rev-ann", Path: "app/models/coupon.rb", Line: 42, ReviewedSHA: retroShaA, Class: store.MissMiss, Severity: "P1", Title: "Coupon lookup ignores the site",
			Lesson: "When X, check Y.", Scope: store.MissScopeGeneral, Raised: store.MissRaisedRejected, ReasonCode: "duplicate", FindingRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		if ref != "r-7/F1" {
			want = append(want, "m"+itoa(m.ID))
		}
	}
	ids, err := h.e.generalEvidence(h.ctx)
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, want) {
		t.Fatalf("the editor's evidence = %q, %v; want %q", ids, err, want)
	}
	if err := h.e.syncLearnedCorpus(h.ctx); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(h.layout.LearnCorpus())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "2", "3", "4"} {
		if got := strings.Contains(string(b), `"miss-`+id+`"`); got != slices.Contains(want, "m"+id) {
			t.Errorf("miss-%s in the learned corpus: %v\n%s", id, got, b)
		}
	}
}

// TestAnAnswerWithNoValidItemFailsThePR: with one comment and an invalid
// item nothing is classified, so the PR fails and later retros try it again.
func TestAnAnswerWithNoValidItemFailsThePR(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	summaryReview(h, "", time.Hour, retroThread(101, "rev-ann", "app/models/coupon.rb", 42, retroShaA))
	answers(fc, `{"id":"t101","class":"not_issue"}`)
	h.requestRetro(RetroPayload{})

	if rp, err := h.retroRecord(pr.ID); err != nil || rp.Status != store.RetroFailed || rp.Attempts != 1 {
		t.Fatalf("retro_prs = %+v, %v; want it failed", rp, err)
	}
}

// TestOneBadItemLeavesItsCommentUnclassifiedAndNotThePRFailed: the
// classifier had its nudge, so an item that is still invalid costs only
// itself: the others are stored, its comment waits unclassified, and the
// event names it.
func TestOneBadItemLeavesItsCommentUnclassifiedAndNotThePRFailed(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc))
	pr := retroPR(h, 7, 24*time.Hour)
	summaryReview(h, "", time.Hour, retroThread(101, "rev-ann", "app/models/coupon.rb", 42, retroShaA),
		retroThread(103, "rev-ann", "app/models/same.rb", 9, retroShaA))
	answers(fc, missItem("t101", ""), `{"id":"t103","class":"not_issue","because":"the code already handles it"}`)
	h.requestRetro(RetroPayload{})

	classified(h, pr)
	ms := h.misses(pr.ID)
	if ms["101"].Class != store.MissMiss || ms["103"].Class != store.MissUnclassified {
		t.Fatalf("misses = %+v, want t101 a miss and t103 unclassified", ms)
	}
	for _, ev := range h.noCommentText("pr:talkable/talkable#7") {
		if ev.Kind == "retro.ok" && !strings.Contains(string(ev.Data), `"unclassified":["t103"]`) {
			t.Fatalf("retro.ok = %s, want it to name t103", ev.Data)
		}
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

package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// The problems a review leaves to fix count the earlier findings it keeps
// open as well as its new ones: a re-review that posts nothing new but keeps
// an earlier P2 open still says "Fix 1 problem before merging". Open P3s
// are optional, as new ones are; a result that gives only the number of
// open findings counts them all, their priorities being unknown.
func TestOpenProblemsCountsTheEarlierFindingsStillOpenUpToP2(t *testing.T) {
	for _, tc := range []struct {
		name string
		sum  ReviewSummary
		want int
	}{
		{name: "an open P2", sum: ReviewSummary{Open: 1, OpenCounts: &[4]int{0, 0, 1, 0}}, want: 1},
		{name: "P0 to P2, not P3", sum: ReviewSummary{Open: 7, OpenCounts: &[4]int{1, 2, 3, 1}}, want: 6},
		{name: "only a P3", sum: ReviewSummary{Open: 1, OpenCounts: &[4]int{0, 0, 0, 1}}, want: 0},
		{name: "an older result's number", sum: ReviewSummary{Open: 2}, want: 2},
		{name: "nothing open", sum: ReviewSummary{}, want: 0},
	} {
		if got := tc.sum.OpenProblems(); got != tc.want {
			t.Errorf("%s: OpenProblems = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// A re-review's result counts only the findings it posts as new; the
// earlier findings still open come by priority in previous_findings.open,
// so a reader knows the PR is still blocked without the verdict line (a
// judge posted "Blocking: 1 problem…" with every count at 0). A result
// written before the split gives only their number, and no priorities.
func TestParseReviewResultReadsTheOpenFindingsByPriority(t *testing.T) {
	var got ReviewSummary
	if !ParseReviewResult([]byte(`{"event":"REQUEST_CHANGES","verdict":"blocking","findings":{"P0":0,"P1":0,"P2":1,"P3":0},
		"previous_findings":{"fixed":1,"open":{"P0":0,"P1":2,"P2":0,"P3":0},"answered":0,"rebutted":0}}`), &got) {
		t.Fatal("the result did not parse")
	}
	want := ReviewSummary{Event: "REQUEST_CHANGES", Counts: [4]int{0, 0, 1, 0}, Fixed: 1, Open: 2, OpenCounts: &[4]int{0, 2, 0, 0}, Verdict: VerdictBlocking}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v (open %v)\nwant %+v (open %v)", got, got.OpenCounts, want, want.OpenCounts)
	}

	// Without a verdict, an open P1 blocks; a missing priority counts 0.
	got = ReviewSummary{}
	if !ParseReviewResult([]byte(`{"event":"COMMENT","findings":{},"previous_findings":{"open":{"P1":1,"P3":1}}}`), &got) ||
		got.Open != 2 || got.OpenCounts == nil || *got.OpenCounts != [4]int{0, 1, 0, 1} || got.Verdict != VerdictBlocking {
		t.Fatalf("no verdict: %+v (open %v)", got, got.OpenCounts)
	}

	// An older result: the number of open findings, no priorities.
	got = ReviewSummary{}
	want = ReviewSummary{Event: "COMMENT", Counts: [4]int{0, 0, 1, 0}, Open: 3, Answered: 1, Verdict: VerdictNonBlocking}
	if !ParseReviewResult([]byte(`{"event":"COMMENT","verdict":"non_blocking","findings":{"P2":1},"previous_findings":{"fixed":0,"open":3,"answered":1}}`), &got) ||
		!reflect.DeepEqual(got, want) {
		t.Fatalf("older result:\ngot %+v\nwant %+v", got, want)
	}
}

// A judge result says what the review concluded: findings by priority, the
// simplifications its candidates suggested, the earlier findings, and the
// verdict it wrote; a result from before the verdict field gets one from
// the counts.
func TestParseReviewResultReadsTheConclusion(t *testing.T) {
	for _, tc := range []struct {
		name, json string
		want       ReviewSummary
	}{
		{"verdict written", `{"event":"COMMENT","verdict":"blocking","findings":{"P0":0,"P1":1,"P2":3,"P3":0},
			"previous_findings":{"fixed":2,"open":1,"answered":1},"candidates":{"claude-review":{"accepted":1},"claude-simplify":{"suggested":4}}}`,
			ReviewSummary{Event: "COMMENT", Counts: [4]int{0, 1, 3, 0}, Simplifications: 4, Fixed: 2, Open: 1, Answered: 1, Verdict: VerdictBlocking}},
		{"older result: P1 blocks", `{"event":"COMMENT","findings":{"P1":2}}`,
			ReviewSummary{Event: "COMMENT", Counts: [4]int{0, 2, 0, 0}, Verdict: VerdictBlocking}},
		{"older result: P2 comments", `{"event":"COMMENT","findings":{"P2":1}}`,
			ReviewSummary{Event: "COMMENT", Counts: [4]int{0, 0, 1, 0}, Verdict: VerdictNonBlocking}},
		{"older result: an open earlier finding comments", `{"event":"COMMENT","findings":{},"previous_findings":{"open":1}}`,
			ReviewSummary{Event: "COMMENT", Open: 1, Verdict: VerdictNonBlocking}},
		{"clean", `{"event":"APPROVE","findings":{"P0":0,"P1":0,"P2":0,"P3":0},"candidates":{"claude-simplify":{"suggested":2}}}`,
			ReviewSummary{Event: "APPROVE", Simplifications: 2, Verdict: VerdictClean}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got ReviewSummary
			if !ParseReviewResult([]byte(tc.json), &got) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v\nwant %+v", got, tc.want)
			}
		})
	}
	var s ReviewSummary
	if ParseReviewResult([]byte(`{"status":"blocked"}`), &s) || ParseReviewResult([]byte(`not json`), &s) {
		t.Fatal("a result without findings parsed")
	}
}

// A review's verdict line in a few words, rebuilt from its result as the
// skill writes it (section 7): the problems to fix (P0 to P2, new or still
// open) lead, a P0 or P1 among them blocks, and the optional ones (P3s and
// simplifications) are counted after; a review that found nothing says so.
// No score and no event name.
func TestVerdictWordsFollowTheSkillsVerdictLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		sum  ReviewSummary
		want string
	}{
		{name: "a new P1", sum: ReviewSummary{Counts: [4]int{0, 1, 1, 1}, Simplifications: 1, Verdict: VerdictBlocking},
			want: "Blocking: 2 problems must be fixed before merging, 2 optional"},
		{name: "an earlier P0 still open", sum: ReviewSummary{Open: 1, OpenCounts: &[4]int{1, 0, 0, 0}, Verdict: VerdictBlocking},
			want: "Blocking: 1 problem must be fixed before merging"},
		{name: "a P2 and optional ones", sum: ReviewSummary{Counts: [4]int{0, 0, 1, 3}, Simplifications: 1, Verdict: VerdictNonBlocking},
			want: "Fix 1 problem before merging, 4 optional"},
		{name: "an older result's open number", sum: ReviewSummary{Open: 2, Verdict: VerdictNonBlocking},
			want: "Fix 2 problems before merging"},
		{name: "P3s only, one of them still open", sum: ReviewSummary{Counts: [4]int{0, 0, 0, 1}, Open: 1, OpenCounts: &[4]int{0, 0, 0, 1}, Verdict: VerdictNonBlocking},
			want: "No blocking problems, 2 optional"},
		{name: "simplifications only", sum: ReviewSummary{Simplifications: 2, Verdict: VerdictClean},
			want: "No blocking problems, 2 optional"},
		{name: "nothing", sum: ReviewSummary{Verdict: VerdictClean}, want: "No problems found"},
	} {
		if got := tc.sum.VerdictWords(); got != tc.want {
			t.Errorf("%s: VerdictWords = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A round's fallout P3s are the P3s it posted whose titles carry the
// judge's mark "(in the fix for" (FindingOrigin), counted from the
// result's provenance: a rejected one, a P2 with the mark, an unmarked P3
// and a "(missed earlier)" one are not, and a marked title the registry
// cut at 120 runes, its closing parenthesis gone, still is. A result
// without provenance counts none, so it reads as before; WorkCounts leaves
// them out of the round's work, never more than its P3s.
func TestParseReviewResultCountsThePostedFalloutP3s(t *testing.T) {
	cut := "Field validation stays paused after a touch release without a click (in the fix for A second pointer can move S"
	if n := len([]rune(cut)); n > 120 {
		t.Fatalf("the cut title has %d runes", n)
	}
	var got ReviewSummary
	if !ParseReviewResult([]byte(`{"event":"COMMENT","verdict":"non_blocking","findings":{"P0":0,"P1":0,"P2":1,"P3":4},
		"provenance":[
		 {"id":"N1","title":"Field validation stays paused (in the fix for A second pointer can move Send) (optional, no reply needed)","severity":"P3","verdict":"posted"},
		 {"id":"N2","title":"`+cut+`","severity":"P3","verdict":"posted"},
		 {"id":"N3","title":"Send stays enabled (in the fix for The form submits twice)","severity":"P2","verdict":"posted"},
		 {"id":"N4","title":"A label is misspelt (optional, no reply needed)","severity":"P3","verdict":"posted"},
		 {"id":"N5","title":"The total skips tax (missed earlier) (optional, no reply needed)","severity":"P3","verdict":"posted"},
		 {"id":"N6","title":"A focus ring flickers (in the fix for The form submits twice)","severity":"P3","verdict":"rejected","reason_code":"speculative"}
		]}`), &got) {
		t.Fatal("the result did not parse")
	}
	if got.FalloutP3 != 2 || got.WorkCounts() != [4]int{0, 0, 1, 2} || got.WorkFindings() != 3 || got.Findings() != 5 {
		t.Fatalf("fallout %d, work %v (%d of %d findings); want the 2 posted marked P3s out of the work", got.FalloutP3, got.WorkCounts(),
			got.WorkFindings(), got.Findings())
	}

	got = ReviewSummary{}
	if !ParseReviewResult([]byte(`{"event":"COMMENT","findings":{"P3":2}}`), &got) || got.FalloutP3 != 0 || got.WorkFindings() != 2 {
		t.Fatalf("no provenance: fallout %d, work %d; want none, every P3 work", got.FalloutP3, got.WorkFindings())
	}

	if c := (ReviewSummary{Counts: [4]int{0, 0, 0, 1}, FalloutP3: 3}).WorkCounts(); c != [4]int{} {
		t.Fatalf("more fallout than P3s: work %v, want none and no negative count", c)
	}
}

// The fallout count survives the way a summary is stored and read back:
// the registry keeps the judge's result as written (runs.result_json),
// LastReviewSummaries parses it again, and the summary's JSON carries it.
func TestTheFalloutCountSurvivesTheRegistryAndJSON(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	pr := mustPR(t, st, mustRepo(t, st).ID, 7, PRReviewed)
	result := `{"event":"COMMENT","verdict":"non_blocking","findings":{"P3":1},"provenance":[{"id":"N1",` +
		`"title":"A tap misses Send (in the fix for Send moves) (optional, no reply needed)","severity":"P3","verdict":"posted"}]}`
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO runs (id, pr_id, round, role, kind, target_sha, identity, reviewer_login, state, outcome, review_id, review_url, prompt_text, result_json, created_at)
		VALUES ('r1', ?, 1, 'codex-judge', 'initial', 'sha-7', 'talkable-app', 'talkable[bot]', 'verified', 'posted', 345, 'u345', 'p', ?, ?)`,
		pr.ID, result, FormatTime(t0)); err != nil {
		t.Fatal(err)
	}
	sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
	if err != nil || sums[pr.ID].FalloutP3 != 1 || sums[pr.ID].WorkFindings() != 0 {
		t.Fatalf("summary = %+v, %v; want its one P3 the fallout of a fix", sums[pr.ID], err)
	}
	b, err := json.Marshal(sums[pr.ID])
	if err != nil {
		t.Fatal(err)
	}
	var back ReviewSummary
	if err := json.Unmarshal(b, &back); err != nil || back.FalloutP3 != 1 {
		t.Fatalf("JSON %s read back as %+v, %v", b, back, err)
	}
}

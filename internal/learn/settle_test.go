package learn

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// summaryCase is rev-ann's review 601 on magnum's second reviewed commit
// (shaC): a body, and an inline comment for each thing that can become of
// one.
func summaryCase() Input {
	short := thread(3, "a.rb", 200, shaC, "Same here.")
	left := thread(4, "a.rb", 300, shaC, longish)
	left.DiffSide = "LEFT"
	own := thread(5, "a.rb", 50, shaA, "**P2** Coupon totals round twice")
	own.Comments[0].AuthorLogin, own.Comments[0].AuthorType, own.Comments[0].ReviewID = "talkable", "Bot", 501
	own.Comments = append(own.Comments, github.ThreadComment{ID: 6, AuthorLogin: "rev-ann", AuthorType: "User", Body: "Still open, please fix.",
		URL: "https://example.com/r6", ReviewID: 601})
	threads := []github.Thread{thread(1, "a.rb", 51, shaC, longish), thread(2, "a.rb", 100, shaC, longish), short, left, own,
		thread(7, "a.rb", 400, shaC, longish)}
	for i, t := range threads {
		if t.Comments[0].ReviewID == 0 && t.Comments[0].ID != 7 { // 7 is another review's
			threads[i].Comments[0].ReviewID = 601
		}
	}
	in := input(threads, []github.Review{{DatabaseID: 601, State: "COMMENTED", Body: longish, CommitOid: shaC, AuthorLogin: "rev-ann", AuthorType: "User",
		SubmittedAt: t0.Add(3 * time.Hour), URL: "https://github.com/talkable/widgets/pull/7#pullrequestreview-601"}})
	in.Reviewed = []Reviewed{{SHA: shaA, At: t0}, {SHA: shaC, At: t0.Add(2 * time.Hour)}, {SHA: shaB, At: t0.Add(4 * time.Hour)}}
	in.Targets = map[string]string{"r-1": shaA, "r-2": shaC, "r-3": shaB}
	in.Findings = []store.Finding{
		{RunID: "r-1", FindingID: "F1", Title: "Coupon totals round twice", Severity: "P2", Path: "a.rb", Line: 50, Verdict: store.FindingPosted, CreatedAt: t0},
		{RunID: "r-2", FindingID: "F1", Title: "Codes repeat across sites", Severity: "P1", Path: "b.rb", Line: 5, Verdict: store.FindingPosted, CreatedAt: t0.Add(time.Hour)},
		{RunID: "r-2", FindingID: "F2", Title: "A rejected one", Path: "b.rb", Line: 9, Verdict: store.FindingRejected, ReasonCode: "speculative", CreatedAt: t0.Add(time.Hour)},
		{RunID: "r-3", FindingID: "F1", Title: "Posted after the summary's commit", Path: "b.rb", Line: 7, Verdict: store.FindingPosted, CreatedAt: t0.Add(4 * time.Hour)},
	}
	return in
}

// TestAReviewSummaryListsItsInlineCommentsAndWhatMagnumPosted: a summary's
// candidate names each inline comment of its own review with what became of
// it, and the findings posted at its commit or an earlier reviewed one; an
// inline comment's candidate has neither.
func TestAReviewSummaryListsItsInlineCommentsAndWhatMagnumPosted(t *testing.T) {
	res, err := Build(summaryCase())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Candidates, func(c Candidate) bool { return c.ID == "r601" })
	if i < 0 {
		t.Fatalf("candidates = %v", ids(res.Candidates))
	}
	var got []string
	for _, ic := range res.Candidates[i].Inline {
		got = append(got, ic.ID+" "+ic.Found)
		if ic.Path != "a.rb" || ic.Body == "" || (ic.ID == "t4") != (ic.Line == 0) {
			t.Errorf("inline = %+v", ic)
		}
	}
	if want := []string{"t1 posted", "t2 candidate", "t3 short", "t4 candidate", "t6 reply"}; !slices.Equal(got, want) {
		t.Errorf("inline = %q, want %q", got, want)
	}
	want := []Posted{{ID: "r-1/F1", Title: "Coupon totals round twice", Path: "a.rb", Priority: "P2"}, {ID: "r-2/F1", Title: "Codes repeat across sites", Path: "b.rb", Priority: "P1"}}
	if got := res.Candidates[i].Posted; !slices.Equal(got, want) {
		t.Errorf("posted = %+v, want %+v", got, want)
	}
	for _, c := range res.Candidates {
		if c.Kind == KindThread && (len(c.Inline) > 0 || len(c.Posted) > 0) {
			t.Errorf("%s has a summary's lists", c.ID)
		}
	}
	if got := ids(res.CaughtComments); !slices.Equal(got, []string{"t1"}) || res.Caught != 1 {
		t.Errorf("caught = %v (%d), want t1", got, res.Caught)
	}
}

// TestASummaryAnswerIsRefusedWhereNothingIsSummedUp: class summary drops a
// comment, so it is valid only on a review summary with inline comments, and
// a posted finding must be one the candidate lists.
func TestASummaryAnswerIsRefusedWhereNothingIsSummedUp(t *testing.T) {
	cands := []Candidate{{ID: "t1", Kind: KindThread}, {ID: "r2", Kind: KindReview, Posted: []Posted{{ID: "r-1/F1"}}},
		{ID: "r3", Kind: KindReview, Inline: []InlineComment{{ID: "t1", Found: FoundCandidate}}}}
	for name, tc := range map[string]struct{ t1, r2, r3, want string }{
		"an inline comment":              {`"summary"`, `"style"`, `"summary"`, "item t1: class summary is only for"},
		"a body with no inline comment":  {`"style"`, `"summary"`, `"summary"`, "item r2: class summary is only for"},
		"a posted finding not listed":    {`"style"`, `"style","posted":"r-9/F9"`, `"summary"`, "item r2: posted names no posted finding"},
		"a posted finding of another":    {`"style"`, `"style"`, `"style","posted":"r-1/F1"`, "item r3: posted names no posted finding"},
		"a summary and a finding posted": {`"style"`, `"style","posted":"r-1/F1"`, `"summary"`, ""},
	} {
		items, _, err := ParseOutput([]byte(`{"items":[{"id":"t1","class":`+tc.t1+`},{"id":"r2","class":`+tc.r2+`},{"id":"r3","class":`+tc.r3+`}]}`), cands, nil, nil)
		if tc.want == "" {
			if err != nil || items["r2"].Posted != "r-1/F1" || items["r3"].Class != ClassSummary {
				t.Errorf("%s: %+v, %v", name, items, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// TestSettleKeepsAFactoryMissTheClassifierShowsCaught: a caught comment the
// factory's local round missed keeps its row, as the posted round's catch.
// Only a duplicate rejected in a review after the comment catches it: not
// another reason, a review of unknown time, or no answer at all.
func TestSettleKeepsAFactoryMissTheClassifierShowsCaught(t *testing.T) {
	c := Candidate{ID: "t1", CreatedAt: t0, Raised: store.MissRaisedNone}
	row := Rejected{ID: "r-1/F1", Reason: "duplicate", ReviewAt: t0.Add(time.Hour)}
	items := map[string]Item{"t1": {ID: "t1", Class: store.MissMiss, Rejected: row.ID}}
	settle := func(c Candidate, row Rejected, items map[string]Item) ([]Candidate, []Candidate) {
		return Settle(Result{Candidates: []Candidate{c}, Rejected: []Rejected{row}}, items)
	}
	if kept, gone := settle(c, row, items); len(kept) != 0 || len(gone) != 1 || gone[0].OutsideReason != store.MissOutsideCaught {
		t.Errorf("kept %+v, gone %+v; want it caught", kept, gone)
	}
	factory := c
	factory.Origin = OriginFactory
	if kept, gone := settle(factory, row, items); len(gone) != 0 || len(kept) != 1 || !kept[0].PostedCaught {
		t.Errorf("a factory-origin one: kept %+v, gone %+v; want it kept, posted caught", kept, gone)
	}
	other, unknown := row, row
	other.Reason, unknown.ReviewAt = "speculative", time.Time{}
	for name, r := range map[string]Rejected{"another reason": other, "a review of unknown time": unknown} {
		if kept, gone := settle(c, r, items); len(gone) != 0 || len(kept) != 1 || kept[0].PostedCaught || kept[0].FindingRef != row.ID {
			t.Errorf("%s: kept %+v, gone %+v; want it kept and linked", name, kept, gone)
		}
	}
	if kept, gone := settle(c, row, nil); len(gone) != 0 || len(kept) != 1 || kept[0].FindingRef != "" {
		t.Errorf("no answer: kept %+v, gone %+v", kept, gone)
	}
}

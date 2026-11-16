package fixwork

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/store"
)

// Every need of a verdict carries its typed reason (OpenNeed.Reason), set
// by the rule that makes it, which the factory's screens read your move
// from (reason_move.go), never the verdict's words: a row per rule of
// DecideOpen that makes a need. It replaces the factory's
// TestTheEnginesWordsThatTheMoveReadsAreStillTheEngines, which read the
// engine's source for the words the move matched; the needs of the
// engine's openStart have their rows in the engine's test of this name.
func TestEveryNeedOfTheVerdictCarriesItsReason(t *testing.T) {
	handed := func(f *Facts, items ...Item) {
		f.Items = append(f.Items, items...)
		if f.Ledger.Handed == nil {
			f.Ledger.Handed = map[string]time.Time{}
		}
		for _, it := range items {
			f.Ledger.Handed[it.Key] = openNow.Add(-2 * time.Hour)
		}
	}
	failed := OpenCI{Failed: "required check build", FailedRuns: []CIFailedCheck{{Entry: "build", Name: "build"}}}
	ciFacts := func(c CIFixFacts) func(f *Facts) {
		return func(f *Facts) {
			f.CI, f.CIFix = failed, c
			f.CIFix.On = true
		}
	}
	atHead := func(outcome, why string) CIFixFacts {
		return CIFixFacts{Base: CIBasePassed, AtHead: CIFixStart{Head: fixHead, Outcome: outcome, Why: why}}
	}
	remark := Item{Key: "remark:9001", Class: ClassPerson, Kind: ItemReview, URL: prPage + "#pullrequestreview-9001", By: "rev-ann"}
	comment := Item{Key: "remark:802", Class: ClassPerson, Kind: ItemComment, URL: prPage + "#issuecomment-802", By: "rev-ann"}
	rebuttal := Item{Key: "mthread:300@301", Class: ClassMagnum, Kind: ItemMagnum, URL: prPage + "#discussion_r300"}
	skipped := Item{Key: "rthread:400", Class: ClassMagnum, Kind: ItemFinding, URL: prPage + "#discussion_r400"}
	conflict := Item{Key: "conflict:a1a1a1a1a1a1", Class: ClassConflict, Kind: ItemConflict, URL: prPage}
	threeStarts := []time.Time{openNow.Add(-5 * time.Hour), openNow.Add(-3 * time.Hour), openNow.Add(-time.Hour)}
	// rule 11's needs of the look's start of the CI workflow and its re-run
	// (the factory's since T4d.5): each comes from openMissingCI or
	// openRerunVerdict, at a head whose required check did not run
	missing := OpenCI{Missing: []string{"Completion"}}
	noJob := func(r CIRerun) CIRerun { // the head's read found a run that started no job
		r.Head, r.ReadAt = fixHead, openNow.Add(-90*time.Minute)
		r.Run = &CINoJob{ID: liveRunID, Workflow: "ci.yml", Attempt: 1, Conclusion: "failure"}
		return r
	}
	for name, c := range map[string]struct {
		edit    func(f *Facts)
		verdict string
		kinds   []string
		reason  NeedReason
	}{
		"rule 2: a handed thread under an attention": {func(f *Facts) {
			f.PR.State, f.Attention = store.PRNeedsAttention, attention.KindFix
			handed(f, personThread(4100))
		}, OpenNeedsYou, []string{ItemThread}, ReasonThread},
		"rule 2: the fixer's call beside work": {func(f *Facts) {
			f.PR.State, f.Attention = store.PRNeedsAttention, attention.KindFix
			f.Items = []Item{personThread(4100), botThread(4200)}
			f.Calls = []attention.FixCall{callIn(4100)}
		}, OpenFixing, []string{ItemThread}, ReasonThread},
		"rule 4: a stalemate":               {func(f *Facts) { f.Stalemate = []string{prPage + "#discussion_r500"} }, OpenNeedsYou, []string{"thread"}, ReasonThread},
		"rule 5: magnum's late review":      {lateReview, OpenNeedsYou, []string{"magnum_late"}, ReasonMagnumLate},
		"no review of magnum's at the head": {func(f *Facts) { f.Sum = nil }, OpenNeedsYou, []string{"magnum"}, ReasonNoReview},
		"rule 8: a person's thread left":    {func(f *Facts) { handed(f, personThread(4100)) }, OpenNeedsYou, []string{ItemThread}, ReasonThread},
		"rule 8: a bot's thread left":       {func(f *Facts) { handed(f, botThread(4100)) }, OpenNeedsYou, []string{ItemThread}, ReasonThread},
		"rule 8: a review body left":        {func(f *Facts) { handed(f, remark) }, OpenNeedsYou, []string{ItemReview}, ReasonRemark},
		"rule 8: a comment left":            {func(f *Facts) { handed(f, comment) }, OpenNeedsYou, []string{ItemComment}, ReasonRemark},
		"rule 8: a reply of magnum's left":  {func(f *Facts) { handed(f, rebuttal) }, OpenNeedsYou, []string{ItemMagnum}, ReasonReply},
		"rule 8: a finding skipped":         {func(f *Facts) { f.Items = []Item{skipped} }, OpenNeedsYou, []string{ItemFinding}, ReasonFindings},
		"rule 8: a conflict left":           {func(f *Facts) { handed(f, conflict) }, OpenNeedsYou, []string{ItemConflict}, ReasonConflict},
		"rule 9: magnum's reply alone":      {func(f *Facts) { f.Items = []Item{rebuttal} }, OpenNeedsYou, []string{ItemMagnum}, ReasonReply},
		"rule 9: the day's loops used up": {func(f *Facts) {
			f.Items, f.Ledger.Starts = []Item{botThread(4100)}, threeStarts
		}, OpenNeedsYou, []string{"loop"}, ReasonLoopsUsed},
		"rule 9: the day's loops used up, a CI fix as the work": {func(f *Facts) {
			ciFacts(CIFixFacts{Base: CIBasePassed})(f)
			f.Ledger.Starts = threeStarts
		}, OpenNeedsYou, []string{"loop"}, ReasonLoopsUsedCI},
		"rule 11: a failed check with no CI fix facts": {func(f *Facts) { f.CI = failed }, OpenNeedsYou, []string{"ci"}, ReasonCIFix},
		"rule 11: a failed check red on the base": {ciFacts(CIFixFacts{Base: CIBaseFailed, BaseSHA: fixPushed}),
			OpenNeedsYou, []string{"ci"}, ReasonCIYours},
		"rule 11: a failed check the base never ran": {ciFacts(CIFixFacts{Base: CIBaseNever}), OpenNeedsYou, []string{"ci"}, ReasonCIYours},
		"rule 11: a failed check the CI fix refuses": {ciFacts(CIFixFacts{Refused: "the PR changes its own CI config, so its CI is yours"}),
			OpenNeedsYou, []string{"ci"}, ReasonCIYours},
		"rule 11: a failed check after 3 CI fixes": {ciFacts(CIFixFacts{Base: CIBasePassed, Starts: CIFixMax}), OpenNeedsYou, []string{"ci"},
			ReasonCIYours},
		"rule 11: a failed check magnum cannot read": {ciFacts(CIFixFacts{Base: CIBasePassed, Read: CIFailRead{Head: fixHead, Unread: true,
			UnreadWhy: "the log is gone"}}), OpenNeedsYou, []string{"ci"}, ReasonCIYours},
		"rule 11: a failed check whose run lists no failed job": {ciFacts(CIFixFacts{Base: CIBasePassed, Read: CIFailRead{Head: fixHead}}),
			OpenNeedsYou, []string{"ci"}, ReasonCIYours},
		"rule 11: a CI fix that found a missing secret": {ciFacts(atHead(CIOutcomeCannot, "secret")), OpenNeedsYou, []string{"ci"}, ReasonCIYours},
		"rule 11: a CI fix that found a flaky test":     {ciFacts(atHead(CIOutcomeCannot, "flaky")), OpenNeedsYou, []string{"ci"}, ReasonCIFix},
		"rule 11: a CI fix that was stopped":            {ciFacts(atHead(CIOutcomeStopped, "")), OpenNeedsYou, []string{"ci"}, ReasonCIFix},
		"rule 11: a CI fix that failed":                 {ciFacts(atHead(CIOutcomeFailed, "")), OpenNeedsYou, []string{"ci"}, ReasonCIFix},
		"rule 11: a required check that did not run": {func(f *Facts) { f.CI = OpenCI{Missing: []string{"Completion"}} }, OpenNeedsYou,
			[]string{"ci_missing"}, ReasonCIMissing},
		"rule 11: a required check that did not run, the look to start its workflow": {func(f *Facts) {
			f.CI, f.CIWorkflow = missing, "ci.yml"
		}, OpenNeedsYou, []string{"ci_missing"}, ReasonCIMissing},
		"rule 11: the look's start of the CI workflow failed": {func(f *Facts) {
			f.CI, f.CIWorkflow = missing, "ci.yml"
			f.CIStart = CIStart{Head: fixHead, Workflow: "ci.yml", At: openNow.Add(-time.Hour), Failed: "GitHub answered HTTP 422"}
		}, OpenNeedsYou, []string{"ci_missing"}, ReasonCIMissing},
		"rule 11: the look's start of the CI workflow refused": {func(f *Facts) {
			f.CI, f.CIWorkflow = missing, "ci.yml"
			f.CIStart = CIStart{Head: fixHead, Workflow: "ci.yml", Refused: "the PR changes its own workflows"}
		}, OpenNeedsYou, []string{"ci_missing"}, ReasonCIMissing},
		"rule 11: the run of the look's start ended without the check": {func(f *Facts) {
			f.CI, f.CIWorkflow = missing, "ci.yml"
			f.CIStart = CIStart{Head: fixHead, Workflow: "ci.yml", At: openNow.Add(-time.Hour), Run: &CIRun{ID: liveRunID, Status: "completed",
				Conclusion: "failure"}}
		}, OpenNeedsYou, []string{"ci_missing"}, ReasonCIMissing},
		"rule 11: the head's runs the look cannot read": {func(f *Facts) {
			f.CI = missing
			f.CIRerun = CIRerun{Head: fixHead, ReadAt: openNow.Add(-time.Minute), Unread: true, UnreadWhy: "the App may not read Actions"}
		}, OpenNeedsYou, []string{"ci_missing"}, ReasonCIMissing},
		"rule 11: a run that started no job, the look to re-run it": {func(f *Facts) {
			f.CI, f.CIRerun = missing, noJob(CIRerun{})
		}, OpenNeedsYou, []string{"ci_missing"}, ReasonCIMissing},
		"rule 11: the look's re-run GitHub refused": {func(f *Facts) {
			f.CI, f.CIRerun = missing, noJob(CIRerun{At: openNow.Add(-time.Hour), Failed: "GitHub answered HTTP 403"})
		}, OpenNeedsYou, []string{"ci_missing"}, ReasonCIMissing},
		"rule 11: a run that failed to start twice": {func(f *Facts) {
			f.CI, f.CIRerun = missing, noJob(CIRerun{At: openNow.Add(-time.Hour), Seen: &CIAttempt{Attempt: 2, Status: "completed",
				Conclusion: "failure", NoJob: true}})
		}, OpenNeedsYou, []string{"ci_missing"}, ReasonCIMissing},
	} {
		t.Run(name, func(t *testing.T) {
			f := idleFacts()
			c.edit(&f)
			v, _, _ := DecideOpen(f)
			if v.Verdict != c.verdict {
				t.Fatalf("verdict = %s %q, want %s", v.Verdict, v.Why, c.verdict)
			}
			if len(v.Needs) != len(c.kinds) {
				t.Fatalf("needs = %+v, want %v", v.Needs, c.kinds)
			}
			for i, n := range v.Needs {
				if n.Kind != c.kinds[i] || n.Reason != c.reason {
					t.Errorf("need %d = %+v, want kind %s for %s", i, n, c.kinds[i], c.reason)
				}
			}
		})
	}
}

// lateReview makes f's PR wait for magnum's re-review of its head, which
// moved four hours ago and was due three hours ago: magnum_late_after (2
// hours) past, it is late.
func lateReview(f *Facts) {
	other := fixPushed
	due := openNow.Add(-3 * time.Hour)
	f.PR.State, f.PR.ReviewedSHA, f.PR.NextEligibleAt, f.PR.HeadChangedAt = store.PRRereviewPending, &other, &due, openNow.Add(-4*time.Hour)
}

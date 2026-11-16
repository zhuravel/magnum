package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// The words of each move, as the operator reads them: the long form, then
// the short form that fits the YOUR MOVE column of a narrow screen.
const (
	mvRerunCI       = "b: re-run CI on GitHub, or push"
	mvRerunCIShort  = "b re-run CI"
	mvFailedCI      = "b opens its CI"
	mvFailedCIShort = "b CI"
	mvCIFix         = "c fixes its CI, b opens it"
	mvCIFixShort    = "c CI fix"
	mvReview        = "r reviews it"
	mvReviewShort   = "r review"
	mvThreads       = "b opens the threads"
	mvThreadsShort  = "b threads"
	mvReport        = "e opens the report, b the PR"
	mvReportShort   = "e report · b PR"
	mvFixes         = "f fixes, b opens it"
	mvFixesShort    = "f fix · b PR"
	mvOpens         = "b opens it"
	mvOpensShort    = "b PR"
	mvHeld          = "P pushes it, e the diff"
	mvHeldShort     = "P push · e diff"
)

// verdictNeeds is a fresh verdict that needs you for why, with needs of
// the kinds and reasons given (their links are not the move's business).
func verdictNeeds(why string, needs ...fixwork.OpenNeed) func(*PRState) {
	return func(v *PRState) {
		v.HasOpen, v.Open = true, verdict(engine.OpenNeedsYou, why)
		for _, n := range needs {
			n.URL = "https://github.com/example/talkable/pull/1"
			v.Open.Needs = append(v.Open.Needs, n)
		}
	}
}

// need is a need of kind for reason ("" for none: a verdict a build before
// the typed reasons wrote).
func need(kind string, reason fixwork.NeedReason) fixwork.OpenNeed {
	return fixwork.OpenNeed{Kind: kind, Reason: reason}
}

// The needs of each reason, as the look makes them.
var (
	ciMissing  = need("ci_missing", fixwork.ReasonCIMissing)
	ciFix      = need("ci", fixwork.ReasonCIFix)
	ciYours    = need("ci", fixwork.ReasonCIYours)
	noReview   = need("magnum", fixwork.ReasonNoReview)
	late       = need("magnum_late", fixwork.ReasonMagnumLate)
	reply      = need("magnum", fixwork.ReasonReply)
	aThread    = need("thread", fixwork.ReasonThread)
	aRemark    = need("review", fixwork.ReasonRemark)
	aConflict  = need("conflict", fixwork.ReasonConflict)
	aFinding   = need("finding", fixwork.ReasonFindings)
	findings   = need("findings", fixwork.ReasonFindings)
	loopsUsed  = need("loop", fixwork.ReasonLoopsUsed)
	loopsCI    = need("loop", fixwork.ReasonLoopsUsedCI)
	refused    = need("loop", fixwork.ReasonRefused)
	unreasoned = func(kind string) fixwork.OpenNeed { return need(kind, "") }
)

// offersF reports whether move offers the fixer: f as a key of its own.
func offersF(move string) bool { return offersKey(move, "f") }

// offersKey reports whether move names key as a key of its own.
func offersKey(move, key string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(move, func(r rune) bool { return r == ' ' || r == ',' }),
		func(w string) bool { return w == key })
}

// Your move on a PR that needs you follows the reason magnum's look gave,
// not one fixed pair of keys: re-run a check that did not run, open the
// CI of one that failed, open the threads magnum stopped arguing in, read
// the fixer's report, review a PR magnum has not reviewed, fix open
// findings, else open the PR. f is offered only where the fixer has work
// (open findings it can take): it reads no CI, so it is no move for a
// failed check, a check that did not run, a stalemate or a reason nothing
// knows. Before, every one of them said "b or f", and talkable-docs#447 (a
// clean review, a required check that never started) sent the operator to a
// fixer with nothing to fix.
func TestYourMoveFollowsTheReasonThePRNeedsYou(t *testing.T) {
	const didNotRun = "build did not run at a1b2c3d: run its workflow on the PR's branch, or push"
	for name, c := range map[string]struct {
		edit        func(*PRState)
		long, short string
	}{
		"a required check that did not run (kind ci_missing)":               {verdictNeeds(didNotRun, ciMissing), mvRerunCI, mvRerunCIShort},
		"a required check that did not run (kind ci, as before ci_missing)": {verdictNeeds(didNotRun, need("ci", fixwork.ReasonCIMissing)), mvRerunCI, mvRerunCIShort},
		"a required check that failed":                                      {verdictNeeds("required check build failed at a1b2c3d", ciFix), mvCIFix, mvCIFixShort},
		"a check of the CI that failed":                                     {verdictNeeds("CI failed at a1b2c3d", ciFix), mvCIFix, mvCIFixShort},
		"a failed check, how it failed":                                     {verdictNeeds("required check build failed at a1b2c3d (timed out)", ciFix), mvCIFix, mvCIFixShort},
		"a failed check whose CI fix found a flaky test":                    {verdictNeeds("required check build failed at a1b2c3d: the CI fix found a flaky test, not the PR's code", ciFix), mvCIFix, mvCIFixShort},
		"a failed check whose CI fix was stopped":                           {verdictNeeds("required check build failed at a1b2c3d: the CI fix at a1b2c3d was stopped; it is yours", ciFix), mvCIFix, mvCIFixShort},
		"a failed check red on the base too":                                {verdictNeeds("required check build failed at a1b2c3d, and on master at c0c0c0c too: magnum fixes only a check that passes on the base", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check the base never ran":                                 {verdictNeeds("required check build failed at a1b2c3d; master's last 5 commits never ran it: magnum fixes only a check that passes on the base", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check whose CI fix found a missing secret":                {verdictNeeds("required check build failed at a1b2c3d: the CI fix found a missing secret", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check whose CI fix found an infrastructure failure":       {verdictNeeds("required check build failed at a1b2c3d: the CI fix found an infrastructure failure", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check whose CI fix found a CI config change":              {verdictNeeds("required check build failed at a1b2c3d: the CI fix found a CI config change it may not make", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check whose CI fix found a failure on the base":           {verdictNeeds("required check build failed at a1b2c3d: the CI fix found a failure on the base", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check after 3 CI fixes":                                   {verdictNeeds("required check build failed at a1b2c3d after 3 CI fixes: the CI is yours", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check whose run lists no failed job":                      {verdictNeeds("required check build failed at a1b2c3d: its run lists no failed job magnum can read; it is yours", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check magnum cannot read why":                             {verdictNeeds("required check build failed at a1b2c3d: magnum cannot read why (the log is gone)", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check of no GitHub Actions job":                           {verdictNeeds("required check build failed at a1b2c3d: no GitHub Actions job, so magnum cannot read why", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check of a PR that changes its own CI config":             {verdictNeeds("required check build failed at a1b2c3d: the PR changes its own CI config (a workflow, an action, a script of .github/bin), so its CI is yours", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check whose files GitHub did not list":                    {verdictNeeds("required check build failed at a1b2c3d: GitHub did not list every file of the PR, so magnum cannot tell whether it changes its CI", ciYours), mvFailedCI, mvFailedCIShort},
		"a failed check whose record of CI fixes cannot be read":            {verdictNeeds("required check build failed at a1b2c3d: the record of its CI fixes cannot be read", ciYours), mvFailedCI, mvFailedCIShort},
		"a ci need in words nothing knows (never f)":                        {verdictNeeds("build is red", unreasoned("ci")), mvOpens, mvOpensShort},
		"a ci need with no reason, in the words of a failure (never c)":     {verdictNeeds("required check build failed at a1b2c3d", unreasoned("ci")), mvOpens, mvOpensShort},
		"a person's thread":                                                 {verdictNeeds("1 item needs you: 1 thread of a person", aThread), mvThreads, mvThreadsShort},
		"magnum's reply that waits for you":                                 {verdictNeeds("magnum's reply waits for your answer: https://example.com/t", reply), mvThreads, mvThreadsShort},
		"magnum stopped arguing (verdict)":                                  {verdictNeeds("magnum stopped arguing in 2 threads", aThread, aThread), mvThreads, mvThreadsShort},
		"magnum stopped arguing (row alone)":                                {func(v *PRState) { v.Stalemate = true }, mvThreads, mvThreadsShort},
		"the fixer left you items":                                          {fixerAttention(fixerNeeds...), mvReport, mvReportShort},
		"the fixer's report, its verdict too": {func(v *PRState) {
			fixerAttention(fixerNeeds...)(v)
			verdictNeeds("needs your attention (fix)", aThread)(v)
		}, mvReport, mvReportShort},
		"a fix attention of a cap, with its report": {func(v *PRState) {
			v.State, v.Attention, v.AttentionMsg, v.FixReport = store.PRNeedsAttention, "fix", "fix: 2 fix cycles, 2 findings left", fixerReportPath
		}, mvReport, mvReportShort},
		"a merge of the parent held for your y": {func(v *PRState) {
			v.State, v.Attention, v.AttentionMsg = store.PRNeedsAttention, "fix", "fix: merge ready: claude-fix merged master at c0c0c0c."
			v.HeldMerge, v.FixReport = "/state/reviews/example/shop/4/held-merge.diff", "/state/reviews/example/shop/4/held-merge.diff"
		}, mvHeld, mvHeldShort},
		"an attention of another kind": {func(v *PRState) {
			v.State, v.Attention, v.AttentionMsg = store.PRNeedsAttention, "blocked", "judge blocked: the slot's database is gone"
		}, mvOpens, mvOpensShort},
		"a finding the fixer skipped":                   {verdictNeeds("1 item needs you: 1 skipped finding", aFinding), mvFixes, mvFixesShort},
		"magnum's findings that wait for a fix":         {verdictNeeds("magnum's reply waits for your answer", findings), mvFixes, mvFixesShort},
		"the fix loops of the day used up":              {verdictNeeds("3 loops today: f starts another", loopsUsed), mvFixes, mvFixesShort},
		"the day's loops used up, a CI fix is the work": {verdictNeeds("3 loops today: f starts another, c a CI fix", loopsCI), mvCIFix, mvCIFixShort},
		"the fix loop refused to start":                 {verdictNeeds("nothing to fix: the fixer's file lists nothing", refused), mvOpens, mvOpensShort},
		"magnum's review missing":                       {verdictNeeds("no review of magnum's stands at a1b2c3d: `magnum review` reviews it", noReview), mvReview, mvReviewShort},
		"magnum's review late":                          {verdictNeeds("magnum has not reviewed a1b2c3d since 09:00", late), mvReview, mvReviewShort},
		"a magnum need in words nothing knows":          {verdictNeeds("something about magnum", unreasoned("magnum")), mvOpens, mvOpensShort},
		"a magnum need with no reason, in a review's words (never r)": {verdictNeeds("no review of magnum's stands at a1b2c3d", unreasoned("magnum")),
			mvOpens, mvOpensShort},
		"replies of magnum's among the items":        {verdictNeeds("2 items need you: 2 replies of magnum's", reply, reply), mvThreads, mvThreadsShort},
		"a conflict with the base":                   {verdictNeeds("1 item needs you: 1 conflict with the base", aConflict), mvOpens, mvOpensShort},
		"a review body":                              {verdictNeeds("1 item needs you: 1 review body of a person", aRemark), mvOpens, mvOpensShort},
		"a thread and a skipped finding":             {verdictNeeds("2 items need you", aThread, aFinding), mvOpens, mvOpensShort},
		"a reason of a kind nothing knows":           {verdictNeeds("something new", need("new_kind", "a_new_reason")), mvOpens, mvOpensShort},
		"a thread with no reason (an older build's)": {verdictNeeds("1 item needs you: 1 thread of a person", unreasoned("thread")), mvOpens, mvOpensShort},
		"a verdict that names no kind":               {verdictNeeds("the fix row of #4 cannot be read: `magnum abort` clears it"), mvOpens, mvOpensShort},
		"no verdict at all":                          {func(v *PRState) { v.HasOpen = false }, mvOpens, mvOpensShort},
		"a stale verdict's kinds are not read": {func(v *PRState) {
			verdictNeeds(didNotRun, ciMissing)(v)
			v.Stale = true
		}, mvOpens, mvOpensShort},
		"a verdict that does not need you": {func(v *PRState) {
			v.HasOpen, v.Open = true, verdict(engine.OpenWaits, didNotRun)
			v.Open.Needs = []engine.OpenNeed{ciMissing}
		}, mvOpens, mvOpensShort},
	} {
		t.Run(name, func(t *testing.T) {
			var st PRState
			c.edit(&st)
			got := reasonMove(st)
			if got.long != c.long || got.short != c.short {
				t.Errorf("move %q / %q, want %q / %q", got.long, got.short, c.long, c.short)
			}
			if fixer := c.long == mvFixes; offersF(got.long) != fixer || offersF(got.short) != fixer {
				t.Errorf("move %q / %q: f offered %v, want it only for findings the fixer can take", got.long, got.short, offersF(got.long))
			}
			if ciFix := c.long == mvCIFix; offersKey(got.long, "c") != ciFix || offersKey(got.short, "c") != ciFix {
				t.Errorf("move %q / %q: c offered %v, want it only for a failed check the CI fix may take", got.long, got.short, offersKey(got.long, "c"))
			}
		})
	}
}

// A clean review of magnum's and a required check that did not run at the
// head (talkable-docs#447: the CI run failed before any job started) need
// you to run the check again, which f does not: your PR's row and a
// published task's row both say "b re-run CI" and offer no f, whichever
// kind the verdict's need has: its reason says it did not run.
func TestAPRWhoseRequiredCheckDidNotRunSaysToRerunCI(t *testing.T) {
	const didNotRun = "build did not run at a1b2c3d: run its workflow on the PR's branch, or push"
	for _, kind := range []string{"ci_missing", "ci"} {
		t.Run(kind, func(t *testing.T) {
			r := newScreenRig(t)
			r.withMagnum()
			r.publishedTask("PR-12340", 4540)
			edit := func(v *PRState) {
				reviewedAt(v, [4]int{}, store.VerdictClean)
				v.CI = &tui.CIInfo{State: "passed", Total: 41, Passed: 41, Required: []tui.CheckState{{Name: "build", Label: "build", State: "missing"}}}
				verdictNeeds(didNotRun, need(kind, fixwork.ReasonCIMissing))(v)
			}
			r.pr(4540, edit)
			r.own(81, 4541, edit)
			d := r.data(time.Time{})
			for _, key := range []string{"PR-12340", "#4541"} {
				row := rowOf(t, d, key)
				if row.Group != tui.GroupNeedsYou || row.Move != mvRerunCI || row.MoveShort != mvRerunCIShort {
					t.Errorf("%s: group %d, move %q / %q, want NEEDS YOU and %q / %q", key, row.Group, row.Move, row.MoveShort, mvRerunCI, mvRerunCIShort)
				}
				if offersF(row.Move) || offersF(row.MoveShort) {
					t.Errorf("%s: move %q / %q offers f for a check that did not run", key, row.Move, row.MoveShort)
				}
			}
		})
	}
}

// A required check that failed at the head of a PR whose review leaves
// nothing, and that the CI fix has not refused, says "c fixes its CI, b
// opens it": c is magnum's CI fix (the daemon's plan first, then y/N), on
// your PR's row and a published task's alike. One the CI fix refused (red on
// the base too) keeps "b opens its CI": c would be refused with the same
// words.
func TestAPRWhoseRequiredCheckFailedSaysToFixItWithC(t *testing.T) {
	for name, c := range map[string]struct {
		why         string
		need        fixwork.OpenNeed
		long, short string
	}{
		"a plain failure":     {"required check build failed at a1b2c3d", ciFix, mvCIFix, mvCIFixShort},
		"red on the base too": {"required check build failed at a1b2c3d, and on master at c0c0c0c too: magnum fixes only a check that passes on the base", ciYours, mvFailedCI, mvFailedCIShort},
	} {
		t.Run(name, func(t *testing.T) {
			r := newScreenRig(t)
			r.withMagnum()
			r.publishedTask("PR-12340", 4540)
			edit := func(v *PRState) {
				reviewedAt(v, [4]int{}, store.VerdictClean)
				v.CI = &tui.CIInfo{State: "failed", Total: 41, Passed: 40, Failed: 1, Required: []tui.CheckState{{Name: "build", Label: "build", State: "failed"}}}
				verdictNeeds(c.why, c.need)(v)
			}
			r.pr(4540, edit)
			r.own(81, 4541, edit)
			d := r.data(time.Time{})
			for _, key := range []string{"PR-12340", "#4541"} {
				if row := rowOf(t, d, key); row.Group != tui.GroupNeedsYou || row.Move != c.long || row.MoveShort != c.short {
					t.Errorf("%s: group %d, move %q / %q, want NEEDS YOU and %q / %q", key, row.Group, row.Move, row.MoveShort, c.long, c.short)
				}
			}
		})
	}
}

// A published task's row says the same move as your PR's in the same
// state: the function is one, applied where either row is drawn. A task's
// row said "see the task card" for each of these.
func TestATasksPRAndYoursSayTheSameMoveForTheSameReason(t *testing.T) {
	for name, c := range map[string]struct {
		edit        func(*PRState)
		long, short string
	}{
		"a failed check": {verdictNeeds("required check build failed at a1b2c3d", ciFix), mvCIFix, mvCIFixShort},
		"a failed check the CI fix refused": {verdictNeeds("required check build failed at a1b2c3d, and on master at c0c0c0c too: magnum fixes only a check that passes on the base", ciYours),
			mvFailedCI, mvFailedCIShort},
		"the loops used up, a CI fix is the work": {verdictNeeds("3 loops today: f starts another, c a CI fix", loopsCI), mvCIFix, mvCIFixShort},
		"a thread":          {verdictNeeds("1 item needs you: 1 thread of a person", aThread), mvThreads, mvThreadsShort},
		"a stalemate":       {func(v *PRState) { v.OpenWatch, v.ReviewedSHA, v.Stalemate = false, prHead, true }, mvThreads, mvThreadsShort},
		"the fixer's items": {fixerAttention(fixerNeeds...), mvReport, mvReportShort},
		"a missing review":  {verdictNeeds("no review of magnum's stands at a1b2c3d", noReview), mvReview, mvReviewShort},
	} {
		t.Run(name, func(t *testing.T) {
			r := newScreenRig(t)
			r.withMagnum()
			r.publishedTask("PR-12340", 4540)
			r.pr(4540, c.edit)
			r.own(81, 4541, c.edit)
			d := r.data(time.Time{})
			for _, key := range []string{"PR-12340", "#4541"} {
				if row := rowOf(t, d, key); row.Group != tui.GroupNeedsYou || row.Move != c.long || row.MoveShort != c.short {
					t.Errorf("%s: group %d, move %q / %q, want NEEDS YOU and %q / %q", key, row.Group, row.Move, row.MoveShort, c.long, c.short)
				}
			}
		})
	}
}

// TestTheEnginesWordsThatTheMoveReadsAreStillTheEngines read the engine's
// source for the words the move matched; the move reads the typed reason
// alone now, and fixwork's TestEveryNeedOfTheVerdictCarriesItsReason (a row
// per rule of DecideOpen) and the engine's (a row per need of its
// openStart) replace it (DECISIONS "Your move on typed data").

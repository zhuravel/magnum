package engine

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/learn"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// note links the input (kind, id) to the fixture's proposal as one it noted.
func (f *gateFixture) note(kind string, id int64) {
	f.h.t.Helper()
	if _, err := f.h.st.DB().ExecContext(f.h.ctx, `INSERT INTO learn_proposal_inputs (proposal_id, kind, input_id, outcome, location)
VALUES (?, ?, ?, ?, ?)`, f.p.ID, kind, id, store.MissNoted, "SKILL.md section 4"); err != nil {
		f.h.t.Fatal(err)
	}
}

// corpusOf sets the fixture's corpus to cases.
func (f *gateFixture) corpusOf(cases ...eval.Case) {
	f.ev.mu.Lock()
	defer f.ev.mu.Unlock()
	f.ev.corpus = &eval.Corpus{Cases: cases}
}

// declineCase stores a general decline on PR prID, declined as wrong, and
// returns it with its learned case.
func (f *gateFixture) declineCase(prID int64, n int) (store.Decline, eval.Case) {
	f.h.t.Helper()
	d := corpusDecline(f.h, prID, n)
	ds, err := f.h.st.Declines(f.h.ctx, store.DeclineFilter{}) // with its PR's repository and number
	if err != nil {
		f.h.t.Fatal(err)
	}
	d = ds[slices.IndexFunc(ds, func(x store.Decline) bool { return x.ID == d.ID })]
	c, ok := learn.CaseFromDecline(d)
	if !ok {
		f.h.t.Fatal("the decline makes no case")
	}
	return d, c
}

// hit is the score of a decline case whose declined finding was reported
// (true) or not.
func hit(name string, reported bool) *eval.Score {
	s := &eval.Score{Absent: 1}
	if reported {
		s.AbsentHits = []eval.DefectResult{{ID: name, Found: true}}
	}
	return s
}

// noTargetFixture is a gate whose one target's PR was flagged for Codex
// after the editor noted it, so the learned corpus has its case no more
// (syncLearnedCorpus), beside a guard (its stored replay found its defect)
// and another case (no baseline yet: its base would be replayed first).
// Every replay a gate could make of them would score.
func noTargetFixture(t *testing.T) (*gateFixture, eval.Case) {
	t.Helper()
	f := newGateFixture(t, gateFullFiles)
	flagForCodex(f.h, store.PR{ID: f.miss.PRID})
	f.corpusOf(f.other)
	guard := f.addCase("guard", 31)
	f.storedRunAt("20261002-120000", "in-old", "rev-old", time.Date(2026, 10, 2, 12, 0, 0, 0, time.Local), scored{guard, found([]string{"d"})})
	f.ev.script(f.base, f.other.Name, found([]string{"scope"}))
	f.ev.script(f.wt, f.other.Name, found([]string{"scope"}))
	f.ev.script(f.wt, guard.Name, found([]string{"d"}))
	return f, guard
}

// A gate replays its targets first, and one none of whose targets can be
// compared replays nothing more: a guard or another case could only add a
// loss to a proposal that fails anyway (gates 28 to 30 spent 38 replays on
// proposals whose targets had no case). The proposal fails at once, naming
// each target's cause; its input stays new, its worktree goes and the editor
// is free again. The rows of the cases it did not replay say why.
func TestAGateWithNoComparableTargetReplaysNoGuardAndNoOther(t *testing.T) {
	f, guard := noTargetFixture(t)
	f.h.tick()

	if base, cand := f.ev.callsFor(f.base), f.ev.callsFor(f.wt); len(base) != 0 || len(cand) != 0 {
		t.Fatalf("replays: base %+v, candidate %+v; want none", base, cand)
	}
	if got := f.replaysByKind(); len(got) != 0 {
		t.Fatalf("stored gate runs = %v, want none", got)
	}
	p := f.proposal()
	want := "no target has a case to replay (" + f.target.Name + ": its PR is flagged for Codex)"
	if p.State != store.LearnFailed || p.Reason != want || p.DecidedAt == nil {
		t.Fatalf("proposal = %s %q decided %v, want failed: %q", p.State, p.Reason, p.DecidedAt, want)
	}
	g := f.gate()
	if len(g.Cases) != 3 || g.Cases[0].Case != f.target.Name || !g.Cases[0].Target || g.Cases[0].Skip != learn.SkipFlaggedPR {
		t.Fatalf("gate cases = %+v, want the target first, skipped as on a flagged PR", g.Cases)
	}
	for _, c := range g.Cases[1:] {
		if c.Skip != skipNoTarget || c.Before != nil || c.After != nil || c.Guard != (c.Case == guard.Name) {
			t.Fatalf("row %+v, want %s not replayed, saying why", c, c.Case)
		}
	}
	if m := f.missNow(); m.State != store.MissNew || m.Dismissed != "" {
		t.Fatalf("the miss = %s %q, want new", m.State, m.Dismissed)
	}
	if got := f.candidateGit("worktree discard"); len(got) != 1 {
		t.Fatalf("the failed proposal's worktree: %q, want discarded", got)
	}
	if ps, err := f.h.st.LearnProposals(f.h.ctx, []string{store.LearnGating, store.LearnHeld, store.LearnPassed}); err != nil || len(ps) != 0 {
		t.Fatalf("proposals that keep the editor waiting = %+v, %v", ps, err)
	}
}

// A target that had a case and was not compared for a cause that may pass
// (a judge-only gate with no full replay of it) is held as before, and that
// gate goes on to its other cases: the operator who decides reads them, and
// "nothing regressed" is said of replays that were made.
func TestAGateWhoseTargetMayStillBeComparedReplaysItsOtherCases(t *testing.T) {
	f := newGateFixture(t, []string{learn.DecisionsFile, learn.SkillFile}, func(h *harness) { h.cfg.Learn.GateGuards = 0 })
	extra := f.addCase("extra", 31)
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.Local)
	// The target's only baseline recorded no reviewer inputs: no judge can
	// replay alone on its reports. The other case has a full replay.
	f.storedRunAt("20261001-120000", "in-master", "", at, scored{f.target, found(nil, f.target.Name)})
	f.storedRunAt("20261001-130000", "in-master", "rev-master", at.Add(time.Hour), scored{extra, found([]string{"d"})})
	f.corpusOf(f.target, extra)
	f.ev.script(f.wt, extra.Name, found([]string{"d"}))
	f.h.tick()

	p := f.proposal()
	if p.State != store.LearnHeld || !strings.Contains(p.Reason, "no target could be replayed ("+f.target.Name+": "+learn.SkipNoFullReplay+")") {
		t.Fatalf("proposal = %s %q, want held: no full replay of its target", p.State, p.Reason)
	}
	if cand := f.ev.callsFor(f.wt); len(cand) != 1 || cand[0].Case != extra.Name {
		t.Fatalf("candidate replays = %+v, want the other case", cand)
	}
}

// The reason a target has no case says what the corpus's test found: its PR
// is flagged for Codex (also when the corpus still holds the case), no watch
// covers its repository, or neither (a decline posted without a priority
// makes no case). The rule names each target with its cause.
func TestATargetOnAFlaggedPRNamesTheFlag(t *testing.T) {
	f := newGateFixture(t, gateFullFiles)
	flagForCodex(f.h, store.PR{ID: f.miss.PRID}) // flagged, and out of the corpus
	late, lateCase := f.addTarget(21)            // flagged after the corpus was written: its case is still there
	flagForCodex(f.h, store.PR{ID: late.PRID})
	away := corpusMiss(f.h, corpusPR(f.h, "example/widgets", 3), 3, store.MissScopeGeneral)
	f.note(store.LearnInputMiss, away.ID)
	plain, err := f.h.st.UpsertDecline(f.h.ctx, store.Decline{PRID: corpusPR(f.h, "talkable/talkable", 40).ID,
		SourceURL: "https://github.com/talkable/talkable/pull/40#discussion_d9", CommentID: 9, Path: "lib/token.rb", Line: 30, Title: "Token can be nil",
		ReviewedSHA: retroShaA, Outcome: store.DeclineDeclined, Verdict: store.VerdictOverRanked, Lesson: "A nil the caller checks is no P1.",
		Scope: store.MissScopeGeneral, Match: []string{"nil"}})
	if err != nil {
		t.Fatal(err)
	}
	f.note(store.LearnInputDecline, plain.ID)
	f.corpusOf(f.other, lateCase)
	f.h.tick()

	rows := map[string]GateCase{}
	for _, c := range f.gate().Cases {
		rows[c.Case] = c
	}
	awayName, plainName := learn.TargetName(store.LearnInputMiss, away.ID), learn.TargetName(store.LearnInputDecline, plain.ID)
	for name, want := range map[string]string{f.target.Name: learn.SkipFlaggedPR, lateCase.Name: learn.SkipFlagged,
		awayName: learn.SkipUnwatchedRepo, plainName: learn.SkipNotInCorpus} {
		if c, ok := rows[name]; !ok || !c.Target || c.Skip != want {
			t.Errorf("target %s = %+v, want skipped: %s", name, c, want)
		}
	}
	p := f.proposal()
	if p.State != store.LearnFailed || !strings.HasPrefix(p.Reason, learn.RuleNoCase+" (") {
		t.Fatalf("proposal = %s %q, want failed: no target has a case", p.State, p.Reason)
	}
	for _, want := range []string{f.target.Name + ": its PR is flagged for Codex", lateCase.Name + ": its PR is flagged for Codex",
		awayName + ": no watch covers its repository", plainName + ": it has no case in the corpus"} {
		if !strings.Contains(p.Reason, want) {
			t.Errorf("the reason %q does not say %q", p.Reason, want)
		}
	}
	if n := len(f.ev.callsFor(f.wt)) + len(f.ev.callsFor(f.base)); n != 0 {
		t.Fatalf("%d replays, want none", n)
	}
}

// Proposal 30's shape: the inputs it noted are four misses on PRs flagged
// for Codex and two declines the baseline no longer reports. Its gate fails
// at once with the flag named and replays nothing (it replayed its guards
// and other cases, and was held), leaves the four misses new and retires the
// two declines, as a target the baseline covers always was.
func TestAProposalOfMissesOnFlaggedPRsAndCoveredDeclinesFailsAtOnce(t *testing.T) {
	f, _ := noTargetFixture(t)
	misses := []string{f.target.Name}
	for n := 21; n <= 23; n++ {
		pr := corpusPR(f.h, "talkable/talkable", n)
		flagForCodex(f.h, pr)
		m := corpusMiss(f.h, pr, n, store.MissScopeGeneral)
		f.note(store.LearnInputMiss, m.ID)
		misses = append(misses, learn.TargetName(store.LearnInputMiss, m.ID))
	}
	open := corpusPR(f.h, "talkable/talkable", 40)
	d1, c1 := f.declineCase(open.ID, 1)
	d2, c2 := f.declineCase(open.ID, 2)
	f.note(store.LearnInputDecline, d1.ID)
	f.note(store.LearnInputDecline, d2.ID)
	f.ev.mu.Lock()
	f.ev.corpus.Cases = append(f.ev.corpus.Cases, c1, c2)
	f.ev.mu.Unlock()
	f.storedRun("20261001-120000", scored{c1, hit(c1.Name, false)}, scored{c2, hit(c2.Name, false)})
	f.h.tick()

	if n := len(f.ev.callsFor(f.wt)) + len(f.ev.callsFor(f.base)); n != 0 {
		t.Fatalf("%d replays, want none", n)
	}
	p := f.proposal()
	if p.State != store.LearnFailed || !strings.HasPrefix(p.Reason, learn.RuleNoCase+" (") || strings.Count(p.Reason, "its PR is flagged for Codex") != 4 ||
		!strings.Contains(p.Reason, "the baseline covers the others") {
		t.Fatalf("proposal = %s %q, want failed at once: four targets on flagged PRs, the others covered", p.State, p.Reason)
	}
	for _, name := range append(misses, c1.Name, c2.Name) {
		if !strings.Contains(p.Reason, name+": ") {
			t.Errorf("the reason %q does not name %s", p.Reason, name)
		}
	}
	ms, err := f.h.st.Misses(f.h.ctx, store.MissFilter{States: []string{store.MissNew}})
	if err != nil || len(ms) != 4 {
		t.Fatalf("new misses = %d, %v; want the four still new", len(ms), err)
	}
	ds, err := f.h.st.Declines(f.h.ctx, store.DeclineFilter{States: []string{store.MissDismissed}})
	if err != nil || len(ds) != 2 || ds[0].Dismissed != store.LearnDismissedNotReported {
		t.Fatalf("dismissed declines = %+v, %v; want the two the baseline no longer reports", ds, err)
	}
}

// A replay of a target that Codex refuses in the gate flags its PR for
// good: the target is skipped, not waited for (no later gate may replay
// it), and a proposal with no other target fails at once.
func TestATargetWhoseReplayCodexRefusesIsSkippedForGood(t *testing.T) {
	f := newGateFixture(t, gateFullFiles)
	f.baseline("20261001-120000", "rev-master", map[string]*eval.Score{f.target.Name: found(nil, f.target.Name),
		f.other.Name: found([]string{"scope"})})
	f.ev.fail(f.wt, f.target.Name, pipeline.OutcomeRefused)
	f.ev.script(f.wt, f.other.Name, found([]string{"scope"}))
	f.h.tick()

	p := f.proposal()
	want := "no target has a case to replay (" + f.target.Name + ": Codex refused its replay in the gate)"
	if p.State != store.LearnFailed || p.Reason != want {
		t.Fatalf("proposal = %s %q, want failed: %q", p.State, p.Reason, want)
	}
	if cand := f.ev.callsFor(f.wt); len(cand) != 1 || cand[0].Case != f.target.Name {
		t.Fatalf("candidate replays = %+v, want the refused one alone", cand)
	}
	if c := f.gate().Cases[0]; c.Skip != learn.SkipRefused || c.After != nil {
		t.Fatalf("the target's row = %+v, want skipped as refused", c)
	}
	if m := f.missNow(); m.State != store.MissNew {
		t.Fatalf("the miss = %s, want new", m.State)
	}
}

// hitFixture is a gate whose target improves on both replays, beside the
// learned case of another proposal's decline: master's stored replay does
// not report the declined finding, and the candidate's replays report it or
// not as reported says, one per replay (the last repeats).
func hitFixture(t *testing.T, reported ...bool) (*gateFixture, eval.Case) {
	t.Helper()
	f := newGateFixture(t, gateFullFiles, func(h *harness) { h.cfg.Learn.GateGuards = 0 })
	_, dc := f.declineCase(corpusPR(f.h, "talkable/talkable", 40).ID, 1)
	f.corpusOf(dc, f.target)
	f.storedRun("20261001-120000", scored{f.target, found(nil, f.target.Name)}, scored{dc, hit(dc.Name, false)})
	f.ev.script(f.wt, f.target.Name, found([]string{f.target.Name}))
	var candidate []*eval.Score
	for _, r := range reported {
		candidate = append(candidate, hit(dc.Name, r))
	}
	f.ev.script(f.wt, dc.Name, candidate...)
	return f, dc
}

// A declined finding the candidate reports and the baseline did not is
// replayed once more before it counts, as a lost defect is: one replay
// reports it by chance (proposals 28 and 29 failed on one replay of a
// decline case that was no target). A second replay that does not report it
// is no new hit, and the proposal passes on its target.
func TestANewHitCountsOnlyWhenTheSecondReplayReportsItToo(t *testing.T) {
	f, dc := hitFixture(t, true, false)
	f.h.tick()

	p := f.proposal()
	if p.State != store.LearnPassed || !strings.Contains(p.Reason, f.target.Name+" found") {
		t.Fatalf("proposal = %s %q, want passed: the hit was not reported again", p.State, p.Reason)
	}
	if n := countCalls(f.ev.callsFor(f.wt), dc.Name); n != 2 {
		t.Fatalf("%d candidate replays of %s, want 2: the hit replayed once more", n, dc.Name)
	}
	g := f.gate()
	row := g.Cases[slices.IndexFunc(g.Cases, func(c GateCase) bool { return c.Case == dc.Name })]
	if !row.Retried || row.First == nil || len(row.First.AbsentHits) != 1 || row.After == nil || len(row.After.AbsentHits) != 0 {
		t.Fatalf("the decline case's row = %+v, want its first replay kept and its second, without the hit, as the score", row)
	}
	if row.CandidateRun == "" || row.CandidateRun == g.Cases[0].CandidateRun {
		t.Fatalf("the second replay's run = %q, want a run of its own", row.CandidateRun)
	}
}

// A new hit the second replay reports too is the candidate's: the proposal
// fails on it, whatever its target did.
func TestANewHitBothReplaysReportFailsTheGate(t *testing.T) {
	f, dc := hitFixture(t, true)
	f.h.tick()

	p := f.proposal()
	want := dc.Name + " reports the declined " + dc.Name + " the baseline did not on both replays (a new hit)"
	if p.State != store.LearnFailed || !strings.Contains(p.Reason, want) {
		t.Fatalf("proposal = %s %q, want failed: %q", p.State, p.Reason, want)
	}
	if n := countCalls(f.ev.callsFor(f.wt), dc.Name); n != 2 {
		t.Fatalf("%d candidate replays of %s, want 2", n, dc.Name)
	}
}

// A revert notes no input, so its gate has no target by design: it still
// replays its other cases (the operator reads them) and is held, and its
// reason says that nothing regressed, never that it failed for want of a
// target.
func TestARevertsGateWithoutATargetStillReplaysItsCases(t *testing.T) {
	f := newGateFixture(t, gateFullFiles)
	if _, err := f.h.st.DecideLearnProposal(f.h.ctx, f.p.ID, []string{store.LearnGating}, store.LearnFailed, "", time.Time{}, nil); err != nil {
		t.Fatal(err)
	}
	v, err := f.h.st.CreateLearnVersion(f.h.ctx, store.LearnVersion{LandedSHA: learnMaster, SkillSHA: "s", PromptsSHA: "p"})
	if err != nil {
		t.Fatal(err)
	}
	run, sha := "20261005-091500", strings.Repeat("4", 40)
	wt := filepath.Join(f.h.layout.LearnWorktrees(), run)
	candidateFiles(t, wt)
	f.git.set(wt, "HEAD", sha)
	f.git.set(f.checkout, "refs/heads/learn/"+run, sha)
	f.git.mu.Lock()
	f.git.parent[sha] = learnMaster
	f.git.worktree[wt] = [2]string{f.checkout, "learn/" + run}
	f.git.mu.Unlock()
	f.ev.mu.Lock()
	f.ev.inputs[wt] = [2]string{"in-revert", "rev-revert"}
	f.ev.mu.Unlock()
	revert, err := f.h.st.CreateLearnProposal(f.h.ctx, store.LearnProposalInput{Trigger: store.LearnTriggerRegression, BaseSHA: learnMaster,
		Branch: "learn/" + run, CandidateSHA: sha, Files: gateFullFiles, State: store.LearnGating, Scratch: wt, Reverts: v.ID,
		RunDir: filepath.Join(f.h.layout.LearnSkill(), run)})
	if err != nil {
		t.Fatal(err)
	}
	f.corpusOf(f.other)
	f.baseline("eval-base", "", map[string]*eval.Score{f.other.Name: found([]string{"scope"})})
	f.ev.script(wt, f.other.Name, found([]string{"scope"}))
	f.h.e.maybeGate(f.h.ctx)
	f.h.settle()

	p, err := f.h.st.LearnProposalByID(f.h.ctx, revert.ID)
	if err != nil || p.State != store.LearnHeld || !strings.Contains(p.Reason, "nothing regressed; a revert notes no input") ||
		strings.Contains(p.Reason, "failed") {
		t.Fatalf("the gated revert = %s %q, %v; want held: nothing regressed", p.State, p.Reason, err)
	}
	if cand := f.ev.callsFor(wt); len(cand) != 1 || cand[0].Case != f.other.Name {
		t.Fatalf("the revert's replays = %+v, want its other case", cand)
	}
}

// A target Codex refuses in the gate does not keep its place of the cap:
// with gate_cases = 1 and three targets with a case, the next one is replayed
// in the refused one's place and the proposal is judged on it. Left "past
// the gate's 1 cases", it was never tried, and the proposal ended with no
// target replayed while one that could be waited (before the refusal was a
// skip it stopped the gate, and the next gate compared the next target).
// One target takes the place of one: the third stays past the cap.
func TestATargetRefusedInTheGateGivesItsPlaceToTheNextTarget(t *testing.T) {
	f := newGateFixture(t, gateFullFiles, func(h *harness) { h.cfg.Learn.GateCases, h.cfg.Learn.GateGuards = 1, 0 })
	_, next := f.addTarget(21)
	_, refused := f.addTarget(22) // the newest input is the first target (gateTargets)
	f.corpusOf(f.target, next, refused)
	f.storedRun("20261001-120000", scored{f.target, found(nil, f.target.Name)}, scored{next, found(nil, next.Name)},
		scored{refused, found(nil, refused.Name)})
	f.ev.fail(f.wt, refused.Name, pipeline.OutcomeRefused)
	f.ev.script(f.wt, next.Name, found([]string{next.Name}))
	f.ev.script(f.wt, f.target.Name, found([]string{f.target.Name}))
	f.h.tick()

	p := f.proposal()
	if p.State != store.LearnPassed || !strings.Contains(p.Reason, next.Name+" found") {
		t.Fatalf("proposal = %s %q, want passed on %s, the target that took the refused one's place", p.State, p.Reason, next.Name)
	}
	g := f.gate()
	if len(g.Cases) != 3 || g.Cases[0].Case != refused.Name || g.Cases[0].Skip != learn.SkipRefused || g.Cases[1].Case != next.Name ||
		g.Cases[1].Skip != "" || g.Cases[1].After == nil {
		t.Fatalf("gate cases = %+v, want the first target refused and the next compared", g.Cases)
	}
	if c := g.Cases[2]; c.Case != f.target.Name || c.Skip != "past the gate's 1 cases" || countCalls(f.ev.callsFor(f.wt), c.Case) != 0 {
		t.Fatalf("the third target's row = %+v, want it past the cap still: one place, one target", c)
	}
}

// refusesAsEvalDoes makes the fixture's replays of name with the candidate
// end refused, flagging its PR in eval's list as evalrun.RunCase does (a
// refused replay writes no flag to the registry).
func (f *gateFixture) refusesAsEvalDoes(c eval.Case) {
	f.ev.fail(f.wt, c.Name, pipeline.OutcomeRefused)
	f.ev.mu.Lock()
	defer f.ev.mu.Unlock()
	f.ev.after = func(call evalCall) { // on the gate's goroutine
		if call.Case != c.Name || call.Opts.Candidate != f.wt {
			return
		}
		if err := eval.MarkFlagged(f.h.layout.Eval(), eval.Flagged{Case: c.Name, PR: c.PR, Head: c.Head, Run: filepath.Base(call.Opts.RunDir),
			Reason: "refused"}); err != nil {
			f.h.t.Errorf("flag the refused replay: %v", err)
		}
	}
}

// A replay Codex refuses in a gate flags its PR in eval's list alone, and
// that flag is the corpus's and the window's too: once the gate failed, the
// target's row is new, yet no input of the editor, no evidence, no case of
// the learned corpus, and it is counted as waiting outside. It went back
// into the window before, to be noted and refused again.
func TestATargetRefusedInAGateWaitsOutsideTheEditorAfterwards(t *testing.T) {
	f := newGateFixture(t, gateFullFiles)
	f.baseline("20261001-120000", "rev-master", map[string]*eval.Score{f.target.Name: found(nil, f.target.Name),
		f.other.Name: found([]string{"scope"})})
	f.refusesAsEvalDoes(f.target)
	f.h.tick()

	if p := f.proposal(); p.State != store.LearnFailed || !strings.Contains(p.Reason, "Codex refused its replay in the gate") {
		t.Fatalf("proposal = %s %q, want failed on the refused replay", p.State, p.Reason)
	}
	if m := f.missNow(); m.State != store.MissNew {
		t.Fatalf("the miss = %s, want new", m.State)
	}
	if ids, err := f.h.e.generalEvidence(f.h.ctx); err != nil || len(ids) != 0 {
		t.Fatalf("the editor's evidence = %q, %v; want none: its only row is on a PR a replay flagged", ids, err)
	}
	if in, _, err := f.h.e.editInputs(f.h.ctx); err != nil || len(in.IDs()) != 0 {
		t.Fatalf("the editor's inputs = %q, %v; want none", in.IDs(), err)
	}
	if out, err := CountLearnOutside(f.h.ctx, f.h.st, f.h.cfg, f.h.layout); err != nil || out != (LearnOutside{Flagged: 1}) {
		t.Fatalf("outside the editor = %+v, %v; want the row on the flagged PR", out, err)
	}
	if got := learnedCases(f.h); len(got) != 0 {
		t.Fatalf("the learned corpus = %q, want no case of the flagged PR", got)
	}
}

// A gate writes the learned corpus again before it reads it: a row whose
// PR's flag was lifted since the corpus was last written (or whose
// repository is watched since) has its case in time, and its target is
// compared. Before, a `magnum learn --propose` that came before the next
// retro failed at once with "it has no case in the corpus", and the
// failure's own rewrite of the corpus then wrote the case.
func TestAGateWritesTheLearnedCorpusBeforeItReadsIt(t *testing.T) {
	f := newGateFixture(t, gateFullFiles, func(h *harness) {
		h.cfg.Learn.GateGuards = 0
		h.d.EvalCorpus = func() (*eval.Corpus, string, error) { // the learned corpus on disk, as the daemon reads it
			c, err := eval.LoadCorpus(h.layout.LearnCorpus())
			if errors.Is(err, fs.ErrNotExist) {
				return &eval.Corpus{}, "", nil
			}
			return c, h.layout.LearnCorpus(), err
		}
	})
	flagForCodex(f.h, store.PR{ID: f.miss.PRID})
	f.h.syncCorpus()
	if got := learnedCases(f.h); len(got) != 0 {
		t.Fatalf("the learned corpus = %q, want no case while the PR is flagged", got)
	}
	if err := f.h.st.DeleteKV(f.h.ctx, store.KVPRCodexFlag(f.miss.PRID)); err != nil { // the flag is lifted
		t.Fatal(err)
	}
	f.baseline("20261001-120000", "rev-master", map[string]*eval.Score{f.target.Name: found(nil, f.target.Name)})
	f.ev.script(f.wt, f.target.Name, found([]string{f.target.Name}))
	f.h.tick()

	if p := f.proposal(); p.State != store.LearnPassed {
		t.Fatalf("proposal = %s %q, want passed: its target has a case once the flag is lifted", p.State, p.Reason)
	}
	if c := f.gate().Cases[0]; c.Case != f.target.Name || c.Skip != "" || c.After == nil {
		t.Fatalf("the target's row = %+v, want compared", c)
	}
}

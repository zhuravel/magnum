package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/learn"
	"github.com/zhuravel/magnum/internal/store"
)

// flagForCodex flags pr for Codex, as a refused round does.
func flagForCodex(h *harness, pr store.PR) {
	h.t.Helper()
	if err := h.e.setCodexFlag(h.ctx, pr.ID, CodexFlag{Kind: "codex", Role: "codex-judge", Run: "r-9", At: h.clock.Now()}); err != nil {
		h.t.Fatal(err)
	}
}

// The editor's window is the corpus's: a new row on a PR flagged for Codex,
// on one whose flag cannot be read (it counts as flagged) or in a repository
// no watch covers is no input of the editor, takes no place of editInputCap
// and stays new, so the rows a gate can replay are not pushed out by newer
// ones none can (in proposal 30, 33 of the 40 inputs were on flagged PRs). A
// row that makes no case for a reason of its own (an over-ranked decline
// posted without a priority) reaches the editor as before. CountLearnOutside
// says how many wait outside and why, and a lifted flag brings its rows back.
func TestTheEditorsInputsLeaveOutARowNoGateCanReplay(t *testing.T) {
	h := newHarness(t)
	watched, flagged := corpusPR(h, "talkable/talkable", 11), corpusPR(h, "talkable/talkable", 12)
	unwatched, unread := corpusPR(h, "example/widgets", 3), corpusPR(h, "talkable/talkable", 13)
	flagForCodex(h, flagged)
	if err := h.st.SetKV(h.ctx, store.KVPRCodexFlag(unread.ID), "{no flag"); err != nil {
		t.Fatal(err)
	}
	// The oldest rows are the ones a gate can replay, and a decline no case
	// is made of.
	var want []string
	for i := range 3 {
		h.advance(time.Second)
		want = append([]string{learn.MissInputID(corpusMiss(h, watched, 1+i, store.MissScopeGeneral).ID)}, want...)
	}
	noCase, err := h.st.UpsertDecline(h.ctx, store.Decline{PRID: watched.ID, SourceURL: watched.URL + "#discussion_d9", CommentID: 9,
		Path: "lib/token.rb", Line: 30, Title: "Token can be nil", ReviewedSHA: retroShaA, Outcome: store.DeclineDeclined,
		Verdict: store.VerdictOverRanked, Lesson: "A nil the caller checks is no P1.", Scope: store.MissScopeGeneral, Match: []string{"nil"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := learn.CaseFromDecline(noCase); ok {
		t.Fatal("an over-ranked decline posted without a priority makes a case")
	}
	want = append(want, learn.DeclineInputID(noCase.ID))
	// Newer than all of them: a cap's worth of misses on the flagged PR, one
	// in the repository no watch covers, a decline on the PR whose flag
	// cannot be read.
	for i := range editInputCap {
		h.advance(time.Second)
		corpusMiss(h, flagged, 100+i, store.MissScopeGeneral)
	}
	h.advance(time.Second)
	corpusMiss(h, unwatched, 200, store.MissScopeGeneral)
	corpusDecline(h, unread.ID, 300)
	// A P3 miss is no evidence of the editor's, as before: it is neither an
	// input nor counted outside.
	if _, err := h.st.UpsertMiss(h.ctx, store.Miss{PRID: flagged.ID, SourceURL: flagged.URL + "#discussion_r900", SourceKind: store.MissSourceThread,
		Reviewer: "rev-ann", Path: "app/models/coupon.rb", Line: 41, ReviewedSHA: retroShaA, Class: store.MissMiss, Severity: "P3",
		Title: "A name could be clearer", Lesson: "Name a scope after what it selects.", Scope: store.MissScopeGeneral}); err != nil {
		t.Fatal(err)
	}

	in, _, err := h.e.editInputs(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := in.IDs(); !slices.Equal(got, want) || in.LeftOut != 0 {
		t.Fatalf("inputs = %q, left out %d; want %q and 0: the rows no gate can replay take no place", got, in.LeftOut, want)
	}
	if ids, err := h.e.generalEvidence(h.ctx); err != nil || len(ids) != len(want) {
		t.Fatalf("the editor's evidence = %q, %v; want the %d rows of its window", ids, err, len(want))
	}
	ms, err := h.st.Misses(h.ctx, store.MissFilter{States: []string{store.MissNew}})
	if err != nil || len(ms) != 3+editInputCap+1+1 {
		t.Fatalf("new misses = %d, %v; want every row still new", len(ms), err)
	}
	out, err := CountLearnOutside(h.ctx, h.st, h.cfg, h.layout)
	if err != nil || out != (LearnOutside{Flagged: editInputCap + 1, Unwatched: 1}) {
		t.Fatalf("outside the editor = %+v, %v", out, err)
	}
	if got, want := out.Line(), "42 new inputs wait outside the editor: 41 on PRs flagged for Codex, 1 in a repository no watch covers"; got != want {
		t.Fatalf("the line = %q, want %q", got, want)
	}
	if got := (LearnOutside{Flagged: 1}).Line(); got != "1 new input waits outside the editor: 1 on a PR flagged for Codex" {
		t.Fatalf("the line of one = %q", got)
	}
	if got := (LearnOutside{}).Line(); got != "" {
		t.Fatalf("the line of none = %q, want none", got)
	}

	// The flag is lifted: its rows are the editor's, the newest first, and
	// the older ones wait behind the cap.
	if err := h.st.DeleteKV(h.ctx, store.KVPRCodexFlag(flagged.ID)); err != nil {
		t.Fatal(err)
	}
	in, _, err = h.e.editInputs(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(in.IDs()); n != editInputCap || in.LeftOut != len(want) {
		t.Fatalf("after the flag was lifted: %d inputs, %d left out; want %d and %d", n, in.LeftOut, editInputCap, len(want))
	}
}

// An edit run writes inputs.json without a row no gate can replay, so the
// editor's answer names none: the proposal notes only what its gate can
// prove.
func TestAnEditRunWritesNoRowOfAFlaggedPRToItsInputs(t *testing.T) {
	f := newEditFixture(t, goodTurn)
	flagged := corpusPR(f.h, "talkable/talkable", 12)
	flagForCodex(f.h, flagged)
	f.h.advance(time.Second)
	outside := corpusMiss(f.h, flagged, 7, store.MissScopeGeneral)
	p := f.edit()
	var in learn.EditInputs
	b, err := os.ReadFile(filepath.Join(p.RunDir, learn.InputsFile))
	if err != nil || json.Unmarshal(b, &in) != nil {
		t.Fatalf("inputs.json: %v", err)
	}
	m, d := f.ids()
	if got := in.IDs(); !slices.Equal(got, []string{m, d}) {
		t.Fatalf("inputs.json = %q, want %s and %s alone", got, m, d)
	}
	ins, err := f.h.st.LearnProposalInputs(f.h.ctx, p.ID)
	if err != nil || slices.ContainsFunc(ins, func(in store.LearnInput) bool { return in.Kind == store.LearnInputMiss && in.InputID == outside.ID }) {
		t.Fatalf("the proposal's inputs = %+v, %v; want none on the flagged PR", ins, err)
	}
}

// A retro whose new general rows are all on a PR no gate can replay marks
// no evidence for the editor and counts no input: an edit would be given
// nothing, or older rows it already declined to learn from. (A Claude
// classifier reads a PR flagged for Codex as any other, which is how such a
// row is stored.) A requested edit is refused, saying what waits outside.
func TestARetroWhoseNewRowsNoGateCanReplayStartsNoEdit(t *testing.T) {
	fc := &fakeClassifier{}
	h := newHarness(t, withClassifier(fc), func(h *harness) { h.cfg.Learn.Kind = agents.KindClaude })
	pr := retroPR(h, 7, 24*time.Hour)
	seedRetroGitHub(h, 7)
	flagForCodex(h, pr)
	h.requestRetro(RetroPayload{})
	m := h.misses(pr.ID)["101"]
	if m.Scope != store.MissScopeGeneral || m.Class != store.MissMiss || m.State != store.MissNew {
		t.Fatalf("the retro stored %+v for t101, want a new general miss", m)
	}
	if v, ok := h.e.getKV(h.ctx, KVLearnEvidence); ok && v != "" {
		t.Fatalf("a retro whose only new row is on a flagged PR marked evidence: %q", v)
	}
	evs, err := h.st.EventsOfKindsSince(h.ctx, time.Time{}, "retro.done")
	if err != nil || len(evs) != 1 || strings.Contains(string(evs[0].Data), "learn_inputs") {
		t.Fatalf("retro.done = %+v, %v; want no learn input counted", evs, err)
	}
	if got := learnedCases(h); len(got) != 0 {
		t.Fatalf("learned cases = %q, want none", got)
	}
	_, err = h.e.requestEdit(h.ctx, LearnProposePayload{})
	if err == nil || !strings.Contains(err.Error(), "nothing to learn from: 1 new input waits outside the editor: 1 on a PR flagged for Codex") {
		t.Fatalf("a requested edit = %v, want refused naming the input that waits outside", err)
	}
}

// The corpus's test reads both of a PR's Codex flags: the registry's, which
// a refused round writes, and eval's list of refused replays (flagged.json),
// which a refused replay writes and the registry never sees. A row on a PR
// in that list alone is outside the editor's window, outside the learned
// corpus and counted as waiting outside, the list's letter case aside;
// deleting the entry brings it back. A list that cannot be read is an error
// everywhere, never "no PR is flagged": the corpus stays as it was written,
// and the editor is given nothing.
func TestARowOfAPRWhoseReplayWasRefusedIsOutsideTheWindowAndTheCorpus(t *testing.T) {
	h := newHarness(t)
	refused, open := corpusPR(h, "talkable/talkable", 21), corpusPR(h, "talkable/talkable", 22)
	out := corpusMiss(h, refused, 1, store.MissScopeGeneral)
	h.advance(time.Second)
	in := corpusMiss(h, open, 2, store.MissScopeGeneral)
	h.advance(time.Second)
	corpusDecline(h, refused.ID, 3)
	if err := eval.MarkFlagged(h.layout.Eval(), eval.Flagged{Case: "coupon-scope", PR: "Talkable/Talkable#21", Head: retroShaA,
		Run: "20261001-120000", Reason: "refused", At: h.clock.Now()}); err != nil {
		t.Fatal(err)
	}

	ids, err := h.e.generalEvidence(h.ctx)
	if want := []string{learn.MissInputID(in.ID)}; err != nil || !slices.Equal(ids, want) {
		t.Fatalf("the editor's evidence = %q, %v; want %q: the rows of the PR a replay flagged wait outside", ids, err, want)
	}
	if got, err := CountLearnOutside(h.ctx, h.st, h.cfg, h.layout); err != nil || got != (LearnOutside{Flagged: 2}) {
		t.Fatalf("outside the editor = %+v, %v; want the miss and the decline of the flagged PR", got, err)
	}
	h.syncCorpus()
	if got, want := learnedCases(h), []string{learn.TargetName(store.LearnInputMiss, in.ID)}; !slices.Equal(got, want) {
		t.Fatalf("the learned corpus = %q, want %q", got, want)
	}

	// The list cannot be read: nothing is taken for unflagged.
	flaggedFile := filepath.Join(h.layout.Eval(), eval.FlaggedFile)
	list, err := os.ReadFile(flaggedFile)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, h.layout.Eval(), eval.FlaggedFile, "{not json")
	if in, _, err := h.e.editInputs(h.ctx); err == nil {
		t.Fatalf("the editor's inputs with an unreadable list = %q, want an error", in.IDs())
	}
	if _, err := CountLearnOutside(h.ctx, h.st, h.cfg, h.layout); err == nil {
		t.Fatal("the count outside with an unreadable list: no error")
	}
	if err := h.e.syncLearnedCorpus(h.ctx); err == nil {
		t.Fatal("the learned corpus was written with an unreadable list")
	}
	if got := learnedCases(h); len(got) != 1 {
		t.Fatalf("the learned corpus = %q, want it left as it was", got)
	}

	// The entry is deleted: the PR's rows are the editor's again, and the
	// corpus has their cases.
	if !strings.Contains(string(list), "Talkable/Talkable#21") {
		t.Fatalf("the list = %s", list)
	}
	if err := os.Remove(flaggedFile); err != nil {
		t.Fatal(err)
	}
	if ids, err := h.e.generalEvidence(h.ctx); err != nil || len(ids) != 3 || !slices.Contains(ids, learn.MissInputID(out.ID)) {
		t.Fatalf("the editor's evidence = %q, %v; want all three rows once the entry is gone", ids, err)
	}
	h.syncCorpus()
	if got := learnedCases(h); len(got) != 3 {
		t.Fatalf("the learned corpus = %q, want the three cases", got)
	}
}

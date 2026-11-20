package factory

// The loops the factory's look sees (DECISIONS "The factory's open
// verdict"; the port of the engine's openLoopRow and openLoopsEnded). The
// ledger learns of the factory's own loops from the factory's own records,
// never from magnum's fix or loop events (the imported ledger stands for
// magnum's loops before the flip): the fix lane notes each cycle whose
// prompt went out in cycles.json in the PR work's folder (noteCycle: the
// run, its report, beside which its external file lists the other
// reviewers' items its fixer got, and magnum's review it fixed), and the
// look, once no loop is at work on the PR, hands the keys of the items
// those files left unanswered and the reviews those cycles fixed, with
// magnum's threads and the conflict of its last read, and counts the
// reviews as worked. Its cursor is the ledger's Cycles, the factory's own
// (the imported Cursor is an id in magnum's events, never compared with
// it), which the import sets at the record's last cycle (atCycles), so a
// record an earlier flip left hands nothing after a new one. The heads the
// factory pushed are pr_work.Pushed alone (every push of the factory's
// appends its head there once GitHub confirms it, the merges of the parent
// included): never your push, so hands_off_after_push holds no start on
// them. The ledger's Since stays as imported; a loop that
// started before it, or before the look's first look at a PR whose import
// brought no ledger, hands nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
)

const (
	// fixCyclesFile is the fix lane's record of its cycles on a PR, in the
	// PR work's folder (noteCycle).
	fixCyclesFile = "cycles.json"
	// fixCyclesMax is how many of a PR's newest cycles the record keeps.
	fixCyclesMax = 50
)

// lookCycles is cycles.json: the sequence of the PR's last cycle (Seq) and
// its newest cycles, oldest first.
type lookCycles struct {
	Seq    int64       `json:"seq"`
	Cycles []lookCycle `json:"cycles,omitempty"`
}

// lookCycle is one fixer's cycle on the PR whose prompt went out: its
// sequence, its run and the loop's cycle, its report (beside which its
// external file lies), magnum's review run it fixed ("" for a CI fix's
// first cycle) and when.
type lookCycle struct {
	Seq    int64     `json:"seq"`
	Run    string    `json:"run"`
	Cycle  int       `json:"cycle"`
	Report string    `json:"report,omitempty"`
	Review string    `json:"review,omitempty"`
	At     time.Time `json:"at"`
}

// cyclesPath is cycles.json of PR work w.
func (e *Engine) cyclesPath(w registry.PRWork) string {
	return cyclesFile(e.d.Layout, w.Repo, w.Number)
}

// cyclesFile is cycles.json of PR repo#number in layout l.
func cyclesFile(l paths.Layout, repo string, number int) string {
	return filepath.Join(l.FactoryPRWork(repo, number), fixCyclesFile)
}

// cyclesSeq is the sequence of the last of the factory's cycles on PR
// repo#number in layout l (its cycles record's Seq), 0 with no record. A
// record that does not read is an error: where the look's cursor stands
// cannot be told, so the import refuses (and the compare lists the PR
// apart as a failure, as the import would refuse it).
func cyclesSeq(l paths.Layout, repo string, number int) (int64, error) {
	rec, err := readCycles(cyclesFile(l, repo, number))
	if err != nil {
		return 0, fmt.Errorf("the factory's record of its cycles on the PR does not read: %w", err)
	}
	return rec.Seq, nil
}

// atCycles is a copy of ledger l with the look's cursor of the factory's
// cycles (Cycles) at seq, the last cycle the PR's record holds (cyclesSeq):
// the ledger the import writes, so the first look after it hands nothing
// of the cycles before it (an earlier flip's, which the record keeps: the
// reviewer's P3-2 on T4d.6), and the one `magnum factory fix --compare`
// decides on (P3-1). nil for none.
func atCycles(l *fixwork.Ledger, seq int64) *fixwork.Ledger {
	if l == nil {
		return nil
	}
	c := l.Clone()
	c.Cycles = seq
	return &c
}

// readCycles is the cycles record at path; an empty one for none.
func readCycles(path string) (lookCycles, error) {
	var rec lookCycles
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rec, nil
	}
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return lookCycles{}, fmt.Errorf("%s: %w", path, err)
	}
	return rec, nil
}

// noteCycle records PR work w's cycle whose prompt went out as run id (the
// fix lane's turnStarted), for the look: its report as the turn's record
// names it and magnum's review run run fixes (none for a CI fix's first
// cycle, ci, nor for a merge of the parent by request, FixModeMerge, whose
// fixer's prompt is the merge alone, MergeOnly, though run still holds
// magnum's last posted review: the engine's merge-mode jobs carry no review
// either). A fix for a conflict alone (ForMerge, whose review found
// nothing) keeps its review, as the engine's othersWaiting merge branch
// does: handing a review that found nothing changes no item. A record that
// does not read is kept as it is, not written over (logged): the look then
// hands nothing from it, and the items its fixers got stay work, never
// needs you on a record lost.
func (e *Engine) noteCycle(w registry.PRWork, run *fixRun, id string, ci bool) {
	path := e.cyclesPath(w)
	rec, err := readCycles(path)
	if err != nil {
		e.log.Warn("fix lane: the record of the PR's cycles does not read; it is kept as it is", "work", w.ID, "err", err)
		return
	}
	c := lookCycle{Run: id, Cycle: w.Cycle, At: e.now().UTC()}
	if t, ok, err := e.readTurn(w); err == nil && ok && t.Run == id {
		c.Report = t.Report
	}
	if !ci && e.loopOf(w).Mode != FixModeMerge {
		c.Review = run.pr.Review.RunID
	}
	rec.Seq++
	c.Seq = rec.Seq
	rec.Cycles = append(rec.Cycles, c)
	if n := len(rec.Cycles); n > fixCyclesMax {
		rec.Cycles = slices.Clone(rec.Cycles[n-fixCyclesMax:])
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = fsx.WriteFileAtomic(path, b, 0o600)
	}
	if err != nil {
		e.log.Warn("fix lane: record the PR's cycle", "work", w.ID, "err", err)
	}
}

// lookLoop is the look's read of the PR's fix loop into the step's facts
// (the engine's openLoopRow): a loop at work (fixing, local_review,
// pushing, reviewing, or a held turn that waits for its settle) is the Fix
// fact, a loop record that does not read is FixBad, a queued fix is Held
// in the words of what it waits for (queuedWaitOf), and a loop held for
// you is no loop (its attention speaks, rule 2). With no loop at work the
// loops that ended hand what their fixers had (lookLoopsEnded). The look's
// first look at a PR whose ledger has no Since starts it now, or at the
// start of the loop at work, which then counts whole. The heads the
// factory pushed join the ledger's fixer heads.
func (e *Engine) lookLoop(ctx context.Context, s *lookStep) {
	in, f, l := s.c.in, &s.f, &s.l
	w := in.w
	atWork := registry.PRWorkBusy(w.Phase) || w.Phase == registry.PRWorkReviewing || w.Phase == registry.PRWorkHeld && e.settleDue(w)
	first := l.Since.IsZero()
	if first {
		l.Since = f.Now
		if atWork && in.hasLoop && !in.loop.StartedAt.IsZero() { // the loop at work counts whole
			l.Since = in.loop.StartedAt
		}
	}
	switch {
	case in.loopErr != nil:
		f.FixBad = true
	case atWork:
		f.Fix = lookFixState(in)
	case w.Phase == registry.PRWorkQueued:
		f.Held, f.HeldWhy = fixwork.HeldQueued, e.queuedWords(ctx, w)
		if w.Cycle <= 1 { // a new loop in line: the last one ended
			e.lookLoopsEnded(s, first)
		}
	default:
		e.lookLoopsEnded(s, first)
	}
	pushed := w.Pushed
	if n := len(pushed); n > openFixerHeadsMax {
		pushed = pushed[n-openFixerHeadsMax:]
	}
	for _, p := range pushed { // the factory's pushes, oldest first, so the bounded list keeps the newest
		l.FixerHeads = addFixerHead(l.FixerHeads, p.Head)
	}
}

// queuedWords is what PR work w's queued fix waits for, as the verdict says
// it ("" when nothing holds it): its queued wait's after and why.
func (e *Engine) queuedWords(ctx context.Context, w registry.PRWork) string {
	wt := e.queuedWaitOf(ctx, w)
	if wt.after == "" {
		return ""
	}
	return wt.after + " (" + wt.why + ")"
}

// lookFixState is the loop at work on in's PR as rule 3 reads it
// (fixwork.FixState): its phase (reviewing, else fixing), cycle, cap and
// head, when it started and who asked, a CI fix's first cycle with its
// checks, and the push its settle confirms while GitHub does not answer.
func lookFixState(in lookInput) *fixwork.FixState {
	w := in.w
	st := &fixwork.FixState{Phase: fixwork.FixPhaseFixing, Cycle: w.Cycle, Cap: w.Cap, Head: w.Head, StartedAt: in.loop.StartedAt, By: in.loop.By}
	if w.Phase == registry.PRWorkReviewing {
		st.Phase = fixwork.FixPhaseReviewing
	}
	if in.loop.CIHead != "" && w.Cycle <= 1 {
		st.Mode, st.CIChecks = fixwork.FixModeCI, in.loop.CIChecks
	}
	if in.hasTurn && in.turn.Cycle == w.Cycle && in.turn.Confirm != nil {
		st.Confirm = in.turn.Confirm
	}
	if w.Phase == registry.PRWorkFixing && in.hasLoop && in.loop.Unstarted { // fix_starting.go: no turn sent yet, it waits to start
		st.Starting, st.StartWait = true, in.loop.StartWait
	}
	return st
}

// lookLoopsEnded reads, while the step's PR has no loop at work, the
// factory's cycles on it since the look's cursor (the ledger's Cycles;
// this file's doc): each names the review it fixed and its report, beside
// which its fixer's external file lists the other reviewers' items it got.
// The keys of the items in those files that were unanswered, the reviews,
// and magnum's threads and the conflict of the look's last read are
// handed; the reviews are ones a loop worked on. Items that showed up
// during a loop and are in no file are not handed. A cycle of a loop that
// started before the look tracked the PR (first, its first look, or before
// Since) hands nothing.
func (e *Engine) lookLoopsEnded(s *lookStep, first bool) {
	w, l := s.c.in.w, &s.l
	rec, err := readCycles(e.cyclesPath(w))
	if err != nil {
		e.log.Warn("fix lane: the look: the record of the PR's cycles", "work", w.ID, "err", err)
		return
	}
	now := s.f.Now
	hand := func(key string) {
		if l.Handed == nil {
			l.Handed = map[string]time.Time{}
		}
		if _, ok := l.Handed[key]; !ok {
			l.Handed[key] = now
		}
	}
	cursor, loops := l.Cycles, 0
	for _, c := range rec.Cycles { // oldest first, so the bounded lists keep the newest
		if c.Seq <= l.Cycles {
			continue
		}
		cursor = max(cursor, c.Seq)
		if first || c.At.Before(l.Since) { // before the look tracked the PR
			continue
		}
		loops++
		if c.Review != "" {
			hand(fixwork.ReviewKey(c.Review))
			if !slices.Contains(l.Reviews, fixwork.ReviewKey(c.Review)) {
				l.Reviews = append(l.Reviews, fixwork.ReviewKey(c.Review))
			}
		}
		if c.Report == "" {
			continue
		}
		x, ok := fixwork.ReadExternalFile(filepath.Dir(c.Report))
		if !ok {
			continue
		}
		for _, t := range x.Threads {
			if !t.Answered && len(t.Comments) > 0 {
				hand(fixwork.ThreadKey(t.CommentID, t.Comments[len(t.Comments)-1].ID))
			}
		}
		for _, r := range x.Conversation {
			if !r.Answered {
				hand(fixwork.RemarkKey(r))
			}
		}
	}
	if loops > 0 {
		for _, it := range fixwork.MagnumItemsOf(l.Read.Mine, nil, false, openFixConflict(l.Conflict, l.Conflict.Head), l.Conflict.Head, nil, false) {
			if it.Kind == fixwork.ItemMagnum || it.Kind == fixwork.ItemConflict {
				hand(it.Key)
			}
		}
	}
	l.Cycles = cursor
	l.Reviews = lastN(l.Reviews, openReviewsMax)
}

// lastN is the last n of s.
func lastN(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return slices.Clone(s[len(s)-n:])
}

// addFixerHead adds head to heads, the last openFixerHeadsMax kept.
func addFixerHead(heads []string, head string) []string {
	if head == "" || slices.Contains(heads, head) {
		return heads
	}
	return lastN(append(heads, head), openFixerHeadsMax)
}

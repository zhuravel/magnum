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
// reviews as worked: for a cycle whose end was final alone, which this
// build records in the cycle's entry with the keys it hands (endFixCycle;
// DECISIONS "The factory resolves people's reviews"), and an end for a
// cause hands nothing. Its cursor is the ledger's Cycles, the factory's own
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
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/textx"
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
	// Marked says the entry is this build's (noteCycle; DECISIONS "The
	// factory resolves people's reviews"): its end goes in End when the
	// cycle ends (endFixCycle: final, or the cause of an end that hands
	// nothing), and a final end's keys of the other reviewers' items in
	// Hands, computed then from the cycle's own external file. The look
	// reads a marked cycle from the record alone: the report's path is
	// keyed by the PR's head, so a later loop at the same head writes its
	// own files over the ones beside it. An entry of an earlier build (no
	// mark) hands as that build did, from the file beside its report; a
	// marked one with no end recorded hands nothing. Each is omitted when
	// unset, so an older factory reads the record as before.
	Marked bool     `json:"marked,omitempty"`
	End    string   `json:"end,omitempty"`
	Hands  []string `json:"hands,omitempty"`
	// Nothing are the keys of Hands that are other reviewers' review
	// bodies and comments the cycle's fixer judged to ask for nothing (its
	// "## Other reviewers": fixwork.RemarksNothing), recorded with Hands at a
	// final end: the look keeps them in the ledger's Nothing, so that they
	// hold the PR no more than a bot's receipt does.
	Nothing []string `json:"nothing,omitempty"`
}

// The ends of a cycle (lookCycle.End). A final end: the fixer's last turn of
// the cycle went out with the push and reply lines (a cycle not held, or a
// held cycle's push turn), its report was read and settled, and its
// `## Pushed` is not `push failed`; it hands every unanswered item of its
// external file, magnum's review it fixed, and counts toward handing
// magnum's threads and the conflict. Every other end is a cause, and its
// cycle hands nothing: the other reviewers' items stay the fixer's work,
// which the next loop takes.
const (
	cycleEndFinal       = "final"
	cycleEndLocal       = "local"       // its local review stopped it: a round unavailable after its rerun, a refusal with no rerun, an unsafe stop at the cap, a round that moved the checkout or could not run
	cycleEndFailed      = "failed"      // the fixer's turn failed: its run failed or timed out, it did not start or its session went, a report that does not fit the skill, a push that failed, a held turn that pushed, the settle failed
	cycleEndUnconfirmed = "unconfirmed" // GitHub did not confirm its push (the late settle may still find it: a final end then)
	cycleEndHead        = "head"        // the skill's report of a checkout not at the head its prompt named
	cycleEndMerge       = "merge"       // the fixer's merge `magnum push` handed over, which the daemon held for your y or would not push: the fixer judged nothing
	cycleEndStopped     = "stopped"     // your stop or abort
	cycleEndLoop        = "ended"       // its loop ended while it was at work, by any other path
)

// othersStayWords say, after the words of a cycle's end for a cause, that
// it hands nothing (DECISIONS "The factory resolves people's reviews").
const othersStayWords = "; the other reviewers' items stay the fixer's: the next loop works them"

// othersStay is othersStayWords when the cycle's external file gave its
// fixer open items (open: openOthers), "" when it gave none.
func othersStay(open int) string {
	if open == 0 {
		return ""
	}
	return othersStayWords
}

// openOthersOf counts the items open in the external file beside report
// (openOthers; none without a file).
func openOthersOf(report string) int {
	x, ok := readCycleFile(report)
	if !ok {
		return 0
	}
	return openOthers(x)
}

// causeWords are what the words of the end of turn t's cycle for a cause
// add (open: the items its file gave its fixer open): that the other
// reviewers' items stay the fixer's, and, when the fixer's commits stay
// unpushed, its held HEAD, which the checkout's guard keeps
// (refs/magnum/factory-kept/), for a pick by hand: the next loop redoes the
// work from the PR's head.
func causeWords(t fixerTurn, open int) string {
	words := othersStay(open)
	head := t.HeadAfter
	if t.Local != nil && t.Local.Head != "" {
		head = t.Local.Head
	}
	if head != "" && head != t.HeadBefore && head != t.Confirmed && head != t.Pushed {
		words += "; the fixer's held HEAD is " + textx.ShortSHA(head) + ", its unpushed commits kept by the checkout's guard"
	}
	return words
}

// notAtHead reports whether rep is the skill's report of a checkout that is
// not at the head its prompt named (section 2, step 3): nothing pushed, and
// every Needs you entry, one at least, with that reason. Its fixer judged
// nothing, so its cycle hands nothing.
func notAtHead(rep fixwork.FixReport) bool {
	if len(rep.Pushed) > 0 || len(rep.NeedsYou) == 0 {
		return false
	}
	for _, n := range rep.NeedsYou {
		if !strings.Contains(n, "the checkout is not at the reviewed head") && !strings.Contains(n, "the checkout is not at the prompt's head") {
			return false
		}
	}
	return true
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
	c.Marked = true // its end goes in the record (endFixCycle)
	rec.Seq++
	c.Seq = rec.Seq
	rec.Cycles = append(rec.Cycles, c)
	if n := len(rec.Cycles); n > fixCyclesMax {
		rec.Cycles = slices.Clone(rec.Cycles[n-fixCyclesMax:])
	}
	if err := saveCycles(path, rec); err != nil {
		e.log.Warn("fix lane: record the PR's cycle", "work", w.ID, "err", err)
	}
}

// saveCycles writes the cycles record rec to path.
func saveCycles(path string, rec lookCycles) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = fsx.WriteFileAtomic(path, b, 0o600)
	}
	return err
}

// endFixCycle records end, final or a cause (the cycleEnd words), in the entry
// of PR work w's cycles record of the cycle whose turn t is (the marked
// entry noteCycle wrote for one of its runs), before the loop leaves its
// busy phases: a final end with the keys it hands (handsOf the external file
// beside t's report, the cycle's own at its end). A cycle's end stands once
// written: a later stop or failure of its loop never changes it, but for a
// final end over the cause unconfirmed (the late settle of a push GitHub
// showed late). An entry of an earlier build, a turn with no run, and a
// record that does not read record nothing: the first hands as before, the
// others nothing. open counts the other reviewers' items the cycle's file
// gave its fixer open (unanswered, waiting for no one), which a cause end's
// words say stay the fixer's (othersStayWords). others, the report's
// "## Other reviewers" (nil for none), gives a final end the remarks its
// fixer judged to ask for nothing (lookCycle.Nothing).
func (e *Engine) endFixCycle(w registry.PRWork, t fixerTurn, end string, others []string) (open int) {
	x, handed := readCycleFile(t.Report)
	if handed {
		open = openOthers(x)
	}
	if t.Run == "" {
		return open
	}
	runs := append(slices.Clone(t.Runs), t.Run)
	e.updateCycles(w, func(rec *lookCycles) bool {
		for i := len(rec.Cycles) - 1; i >= 0; i-- {
			c := &rec.Cycles[i]
			if !c.Marked || !slices.Contains(runs, c.Run) {
				continue
			}
			if c.End != "" && (end != cycleEndFinal || c.End != cycleEndUnconfirmed) {
				return false
			}
			c.End, c.Hands, c.Nothing = end, nil, nil
			if end == cycleEndFinal && handed {
				c.Hands, c.Nothing = handsOf(x), nothingOf(x, others)
			}
			return true
		}
		return false
	})
	return open
}

// endOpenFixCycles records end, a cause, in each marked entry of PR work w's
// cycles record from since on (its loop's start) whose end is not recorded:
// the cycles of a loop that ends by a path that did not end them (your
// stop, an end of the loop that no settle wrote). open counts the other
// reviewers' items open in the files beside their reports, which are
// theirs: no other loop ran since.
func (e *Engine) endOpenFixCycles(w registry.PRWork, since time.Time, end string) (open int) {
	e.updateCycles(w, func(rec *lookCycles) bool {
		changed := false
		for i := range rec.Cycles {
			c := &rec.Cycles[i]
			if !c.Marked || c.End != "" || c.At.Before(since) {
				continue
			}
			c.End, changed = end, true
			if x, ok := readCycleFile(c.Report); ok {
				open = max(open, openOthers(x))
			}
		}
		return changed
	})
	return open
}

// updateCycles changes PR work w's cycles record with change, and writes it
// when change says it changed it; a record that does not read is kept as it
// is (logged), and so is one a write fails on.
func (e *Engine) updateCycles(w registry.PRWork, change func(*lookCycles) bool) {
	path := e.cyclesPath(w)
	rec, err := readCycles(path)
	if err != nil {
		e.log.Warn("fix lane: the record of the PR's cycles does not read; a cycle's end is not recorded", "work", w.ID, "err", err)
		return
	}
	if !change(&rec) {
		return
	}
	if err := saveCycles(path, rec); err != nil {
		e.log.Warn("fix lane: record the end of the PR's cycle", "work", w.ID, "err", err)
	}
}

// readCycleFile is the external file beside report (false for none, or no
// report).
func readCycleFile(report string) (fixwork.ExternalItems, bool) {
	if report == "" {
		return fixwork.ExternalItems{}, false
	}
	return fixwork.ReadExternalFile(filepath.Dir(report))
}

// handsOf are the keys of the items of x, a cycle's external file, that its
// fixer left unanswered: the ones a final end of the cycle hands.
func handsOf(x fixwork.ExternalItems) []string {
	var keys []string
	for _, t := range x.Threads {
		if !t.Answered && len(t.Comments) > 0 {
			keys = append(keys, fixwork.ThreadKey(t.CommentID, t.Comments[len(t.Comments)-1].ID))
		}
	}
	for _, r := range x.Conversation {
		if !r.Answered {
			keys = append(keys, fixwork.RemarkKey(r))
		}
	}
	return keys
}

// nothingOf are the keys of the review bodies and comments of x, a cycle's
// external file, that its fixer left unanswered and judged to ask for
// nothing in others, its report's "## Other reviewers"
// (fixwork.RemarksNothing), each by a line that names its id, its author
// and its place (JudgedRemark.Names): a subset of what a final end hands
// (handsOf).
func nothingOf(x fixwork.ExternalItems, others []string) []string {
	judged := fixwork.RemarksNothing(others)
	var keys []string
	for _, r := range x.Conversation {
		if !r.Answered && slices.ContainsFunc(judged, func(j fixwork.JudgedRemark) bool { return j.Names(r) }) {
			keys = append(keys, fixwork.RemarkKey(r))
		}
	}
	return keys
}

// openOthers counts the items of x, a cycle's external file, open for its
// fixer: unanswered, and waiting for no one.
func openOthers(x fixwork.ExternalItems) int {
	n := 0
	for _, t := range x.Threads {
		if !t.Answered && !t.Waits {
			n++
		}
	}
	for _, r := range x.Conversation {
		if !r.Answered && !r.Waits {
			n++
		}
	}
	return n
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
// head, when it started, who asked and what it leaves alone, a CI fix's first cycle with its
// checks, and the push its settle confirms while GitHub does not answer.
func lookFixState(in lookInput) *fixwork.FixState {
	w := in.w
	st := &fixwork.FixState{Phase: fixwork.FixPhaseFixing, Cycle: w.Cycle, Cap: w.Cap, Head: w.Head, StartedAt: in.loop.StartedAt, By: in.loop.By, Waits: in.loop.Waits}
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
// Since) hands nothing. A marked cycle (this build's) is read from the
// record alone: a final end hands the keys it recorded (Hands) and its
// review, and counts toward magnum's threads and the conflict; an end for a
// cause, or none recorded, hands nothing and counts for nothing, so the
// other reviewers' items it had stay work. The keys a final end recorded as
// asking for nothing (Nothing) go in the ledger's Nothing too, and a key it
// handed without that judgment leaves it (noteNothing). The cursor moves
// past each.
func (e *Engine) lookLoopsEnded(s *lookStep, first bool) {
	w, l := s.c.in.w, &s.l
	rec, err := readCycles(e.cyclesPath(w))
	if err != nil {
		e.log.Warn("fix lane: the look: the record of the PR's cycles", "work", w.ID, "err", err)
		return
	}
	now := s.f.Now
	var began time.Time // of the cycle read last
	hand := func(key string) { l.Hand(key, now, began) }
	cursor, loops := l.Cycles, 0
	for _, c := range rec.Cycles { // oldest first, so the bounded lists keep the newest
		if c.Seq <= l.Cycles {
			continue
		}
		cursor = max(cursor, c.Seq)
		if first || c.At.Before(l.Since) { // before the look tracked the PR
			continue
		}
		if c.Marked && c.End != cycleEndFinal { // an end for a cause, or none recorded: it hands nothing
			continue
		}
		loops++
		began = c.At
		if c.Review != "" {
			hand(fixwork.ReviewKey(c.Review))
			if !slices.Contains(l.Reviews, fixwork.ReviewKey(c.Review)) {
				l.Reviews = append(l.Reviews, fixwork.ReviewKey(c.Review))
			}
		}
		keys := c.Hands
		if !c.Marked { // an earlier build's entry: the file beside its report
			if x, ok := readCycleFile(c.Report); ok {
				keys = handsOf(x)
			}
		}
		for _, k := range keys {
			hand(k)
		}
		noteNothing(l, keys, c.Nothing, now)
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

// noteNothing keeps in l's Nothing what a final cycle that handed keys
// judged to ask for nothing (nothing, a subset of keys), seen at now, and
// drops the keys it handed without that judgment: the newest cycle's
// judgment of an item stands.
func noteNothing(l *fixwork.Ledger, keys, nothing []string, now time.Time) {
	for _, k := range keys {
		if !slices.Contains(nothing, k) {
			delete(l.Nothing, k)
		}
	}
	for _, k := range nothing {
		if l.Nothing == nil {
			l.Nothing = map[string]time.Time{}
		}
		if _, ok := l.Nothing[k]; !ok {
			l.Nothing[k] = now
		}
	}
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

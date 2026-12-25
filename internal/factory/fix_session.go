package factory

// The fixer's turn on a loop at work (DECISIONS "The factory's fix lane up
// to the fixer's turn" and "The factory's fix loop settles and cycles"):
// each tick renews the factory's lease on the PR's work, and a loop whose
// lease is no longer this daemon's is reconciled once that lease ran out
// (R7 of the engine owner's review of T3a: the daemon that held it
// stopped): this daemon takes the lease and goes on from the turn's record,
// so a restart during the fixer's turn keeps its pane and its run. Before
// the fixer's run exists, the loop claims its checkout (claimFix: a fix
// copy or a per-PR checkout at the PR's remote head; a new cycle claims
// again), reads magnum's owner row once more, then starts the fixer's turn
// (Runtime.StartFixer: fx-fixer with the fix prompt and the snapshotted
// magnum-fix skill, in the factory's herdr session, as its watch's fix
// identity) and records it in turn.json in the PR work's folder before its
// prompt goes out. A next cycle of the loop brings back the fixer the last
// cycle's re-review parked, compacts it when its context is nearly full and
// then prompts it (fix_compact.go, DECISIONS "One fixer across a fix loop's
// cycles, and the App fixer's pane"). While the turn runs, the token of the
// fixer's identity is kept fresh (Deps.RefreshIdentity), since a turn may
// run past the App token's hour, and the turn is bounded by the fixer's
// timeout (the time-up line, then pipeline.TimeUpGrace more), which does not
// run while the fixer's kind is paused.
//
// The turn's end (the reviewer's P2-3 on T4a.2, one rule per case): a run
// that ended is settled (fix_settle.go); a run its kind's pause cut short
// (a usage limit, a logout, an overload: abandoned as paused) waits, its
// time stopped and the lease renewed so magnum's rounds stay held, and goes
// on in the same session once the pause is over (Runtime.ContinueFixer); a
// run whose session is gone, or that failed, ends the loop as failed, with
// no new turn. The fixer's commits on no remote are the checkout's guard's
// to keep, as always (refs/magnum/factory-kept/<N>/<sha>, at the next
// switch or the release).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixRun is what a loop at work runs as, in the daemon's memory: the fixer
// role as its watch resolves it and the PR as magnum's registry read it at
// the start; a restart rebuilds it (fixRunOf).
type fixRun struct {
	role config.Role
	pr   FixPR
}

// The states of a fixer's turn (fixerTurn.State): running; paused (its
// run was cut short by its kind's pause, and it goes on in the same
// session once the pause is over); settle_pending (its run ended: the
// settle reads its report; T4a.1's build left its ended turns so, held);
// settled (the settle decided: Outcome); unconfirmed (the fix failed for
// want of its push's confirmation, which a late settle may still find);
// failed (T4a.1's build: the turn failed, held for you).
const (
	turnResuming       = "resuming"
	turnRunning        = "running"
	turnPaused         = "paused"
	turnSettlePending  = "settle_pending"
	turnSettled        = "settled"
	turnUnconfirmed    = "unconfirmed"
	turnFailed         = "failed"
	fixTurnFile        = "turn.json"
	fixTimeUpTextLocal = "Time is up: this fix had %s. Stop every background task you started with TaskStop and start nothing new. " +
		"Write your report to %s now, its first line `%s`, and end your turn."
	fixContinueText = "Your turn stopped (%s), and that is over now. Go on with the fix where you stopped: your first prompt still holds. " +
		"Write your report to %s as the last step, its first line `%s`, and end your turn."
	fixContinueTimeUpText = "Your turn stopped (%s), and that is over now, but its time was up before it stopped. Stop every background task " +
		"you started with TaskStop and start nothing new. Write your report to %s now, its first line `%s`, and end your turn."
)

// fixerTurn is a fixer's turn as turn.json in the PR work's folder keeps it:
// the work and its cycle, the run (its id and report; Runs the runs before
// it, which a pause cut short), the checkout (its name and path), the head
// the turn fixed (HeadBefore: the PR's remote head the claim fetched), the
// identity the fixer acts as and its timeout, when it started, when it was
// told its time is up and when it ended, how (State, Why), and at its end
// the checkout's HEAD (HeadAfter), the PR's head on GitHub (PRHead; "" when
// it could not be read, Unread says why) and Pushed, PRHead when it moved
// off HeadBefore. A pause: since when (Paused), its words (PauseWhy) and
// the time the turn's pauses took (PausedFor), which its timeout does not
// count. The settle: the push it confirms while GitHub does not answer
// (Confirm), the ticks GitHub showed another head (Looks), the head GitHub
// confirmed (Confirmed), a push it could not confirm (Unconfirmed, failed
// at Failed, which the late settle watches; Late once it settled it),
// when it decided (Settled) and what (Outcome).
type fixerTurn struct {
	Work         int64               `json:"work"`
	Cycle        int                 `json:"cycle"`
	Run          string              `json:"run"`
	Report       string              `json:"report"`
	Runs         []string            `json:"runs,omitempty"`
	Checkout     string              `json:"checkout"`
	CheckoutPath string              `json:"checkout_path"`
	HeadBefore   string              `json:"head_before"`
	Identity     string              `json:"identity"`
	Timeout      time.Duration       `json:"timeout"`
	Started      time.Time           `json:"started"`
	TimeUp       time.Time           `json:"time_up,omitzero"`
	Ended        time.Time           `json:"ended,omitzero"`
	State        string              `json:"state"`
	Why          string              `json:"why,omitempty"`
	HeadAfter    string              `json:"head_after,omitempty"`
	PRHead       string              `json:"pr_head,omitempty"`
	Unread       string              `json:"unread,omitempty"`
	Pushed       string              `json:"pushed,omitempty"`
	Paused       time.Time           `json:"paused,omitzero"`
	PauseWhy     string              `json:"pause_why,omitempty"`
	PausedFor    time.Duration       `json:"paused_for,omitempty"`
	Confirm      *fixwork.FixConfirm `json:"confirm,omitempty"`
	Looks        int                 `json:"looks,omitempty"`
	Confirmed    string              `json:"confirmed,omitempty"`
	Unconfirmed  string              `json:"unconfirmed,omitempty"`
	Failed       time.Time           `json:"failed,omitzero"`
	Late         bool                `json:"late,omitempty"`
	Settled      time.Time           `json:"settled,omitzero"`
	Outcome      string              `json:"outcome,omitempty"`
	Resume       *fixerResume        `json:"resume,omitempty"`
	Context      string              `json:"context,omitempty"`
	// Repair is when the settle asked the fixer to rewrite a report that
	// did not fit the skill's format (repairTurn): one repair per turn, and
	// its run is waited for pipeline.TimeUpGrace from then.
	Repair time.Time `json:"repair,omitzero"`
	// Local is the cycle's local review (fix_local.go): nil for a cycle that
	// runs none, whose turn pushes as before.
	Local *cycleLocal `json:"local,omitempty"`
	// Held is the fixer's merge `magnum push` handed over that the factory
	// holds for your y (fix_held_merge.go; Outcome settledMergeHeld, Why
	// pushMerge's refusal of it), until the loop's end writes its record.
	Held *fixwork.HeldMerge `json:"held,omitempty"`
	// Fault names the fault that failed the confirmation of the turn's push
	// (fix_fault.go: FaultConfirm; "" for none): its events, and the late
	// settle's, say so.
	Fault string `json:"fault,omitempty"`
	// End is the end its settle recorded for the turn's cycle (decideTurn,
	// fix_open_loops.go: final, or head for the skill's report of a checkout
	// not at the prompt's head), which the loop's end words follow; "" before
	// the settle, and for an end afterSettle records.
	End string `json:"end,omitempty"`
}

// turnPath is turn.json of PR work w.
func (e *Engine) turnPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixTurnFile)
}

// readTurn is PR work w's turn record; false when it has none.
func (e *Engine) readTurn(w registry.PRWork) (fixerTurn, bool, error) {
	b, err := os.ReadFile(e.turnPath(w))
	if errors.Is(err, fs.ErrNotExist) {
		return fixerTurn{}, false, nil
	}
	if err != nil {
		return fixerTurn{}, false, err
	}
	var t fixerTurn
	if err := json.Unmarshal(b, &t); err != nil {
		return fixerTurn{}, false, fmt.Errorf("%s: %w", e.turnPath(w), err)
	}
	return t, true, nil
}

// writeTurn writes PR work w's turn record t.
func (e *Engine) writeTurn(w registry.PRWork, t fixerTurn) error {
	if err := os.MkdirAll(filepath.Dir(e.turnPath(w)), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.turnPath(w), b, 0o600)
}

// tendFix tends PR work w, a loop at work: its lease renewed, or, when it is
// another daemon's, taken once it ran out (fix.reconciled, R7), then the
// turn's record decides: a next cycle's fixer brought back goes on to its
// compaction and prompt (tendResume), a turn that runs is watched
// (watchTurn), one whose end was recorded is settled or ended, and none yet
// claims and starts it (startTurn).
func (e *Engine) tendFix(ctx context.Context, w registry.PRWork) {
	now := e.now()
	if w.LeaseHolder != e.fixHolder {
		if w.Leased(now) {
			e.fixNote(ctx, w, "lease of another", fmt.Sprintf("its lease is %s's until %s: the factory takes it once it runs out",
				w.LeaseHolder, w.LeaseUntil.Local().Format("15:04")))
			return
		}
		was := "no lease"
		if w.LeaseHolder != "" {
			was = "the lease of " + w.LeaseHolder + ", which ran out at " + w.LeaseUntil.Local().Format("15:04")
		}
		if err := e.reg.TakePRWorkLease(ctx, w.ID, e.fixHolder, now.Add(e.fixLeaseFor())); err != nil {
			e.log.Warn("fix lane: take a loop's lease that ran out", "work", w.ID, "err", err)
			return
		}
		e.event(ctx, w.TaskID, "fix.reconciled", registry.PhaseInfo, fmt.Sprintf("%s: its loop (%s, cycle %d) had %s: this daemon took it "+
			"and goes on from the turn's record", workKey(w), w.Phase, w.Cycle, was))
	} else if err := e.reg.TakePRWorkLease(ctx, w.ID, e.fixHolder, now.Add(e.fixLeaseFor())); err != nil {
		e.log.Warn("fix lane: renew a loop's lease", "work", w.ID, "err", err)
		return
	}
	if w.Phase == registry.PRWorkPushing { // fix_held_push.go: the push of a merge held for your y, the one path that writes pushing
		e.tendHeldPush(ctx, w)
		return
	}
	t, ok, err := e.readTurn(w)
	if err != nil {
		e.fixNote(ctx, w, "turn record", "its turn's record cannot be read ("+err.Error()+"): the loop waits")
		return
	}
	if ok && t.Cycle == w.Cycle && (t.Run != "" || t.Resume != nil) { // a next cycle's turn has its record before its run
		switch t.State {
		case turnResuming: // a next cycle's fixer brought back, before its prompt (fix_compact.go)
			e.tendResume(ctx, w, t)
		case turnRunning:
			e.watchTurn(ctx, w, t)
		case turnPaused:
			e.pausedTurn(ctx, w, t)
		case turnSettlePending:
			e.settleTurn(ctx, w, t)
		case turnLocal: // its held fix ended: the cycle's local review (fix_local.go)
			e.tendLocal(ctx, w, t)
		case turnSettled:
			e.afterSettle(ctx, w, t)
		case turnUnconfirmed: // its end did not land: a restart cut it
			e.unconfirmedEnd(ctx, w, t)
		default: // T4a.1's failed turn, at work after a restart
			e.failTurn(ctx, w, t, "the fixer's turn failed: "+t.Why)
		}
		return
	}
	if !e.cfg.Factory.Fixes() { // no fixer starts with the key off: the fix waits in line
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkQueued, nil); err == nil {
			e.dropStartSpan(w) // no turn of this cycle went out: it leaves no span
			e.releaseLease(ctx, w)
			e.fixNote(ctx, w, "fix off", `[factory] fix is not "on": the fix waits in line, and no fixer starts`)
		}
		return
	}
	e.startTurn(ctx, w)
}

// fixRunOf is what PR work w's loop runs as: the daemon's memory, else
// rebuilt from the configuration and magnum's registry (after a restart);
// why says why it cannot be.
func (e *Engine) fixRunOf(ctx context.Context, w registry.PRWork) (*fixRun, string) {
	if run := e.fixRuns[w.ID]; run != nil {
		return run, ""
	}
	watch := e.cfg.WatchFor(w.Repo)
	if watch == nil {
		return nil, "no [[watch]] covers " + w.Repo
	}
	run := &fixRun{}
	var why string
	if run.role, why = e.fixerRoleOf(watch, w.Repo); why != "" {
		return nil, why
	}
	fp, err := e.d.Fixes.FixPR(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	switch {
	case err != nil:
		return nil, "magnum's registry cannot read the PR (" + err.Error() + ")"
	case !fp.Found || !fp.Open:
		return nil, "magnum's registry has the PR closed or has no row of it"
	}
	run.pr = fp
	if e.loopOf(w).NoReview { // fix_manual.go: a loop on a head magnum has not reviewed carries no review of magnum's
		run.pr = withoutReview(fp)
	}
	if rec, ok := e.cycleParent(w); ok && rec.Base != "" { // fix_parent.go: the base GitHub named at the cycle's step wins
		run.pr.BaseRef = rec.Base
	}
	e.fixRuns[w.ID] = run
	return run, ""
}

// startTurn claims PR work w's checkout and starts its fixer's turn: before
// a loop's first claim, the fixer an earlier loop left in the checkout is
// parked (leftFirst, fix_park.go), which the claim's pane guard waits for
// otherwise; a park that waits, or a claim that runs or waits, keeps the
// loop where it is (fix.waits, once); a claim
// that fails ends the loop (failFix), and one whose clone of the PR's
// repository failed ends it needing you (cloneEnd, fix_clone.go); then
// magnum's owner row is read once
// more, under the lease, and a loop's first cycle starts its fixer's turn
// (Runtime.StartFixer, a fixer pane it parked of another identity said:
// fix.pane_renewed), its record written before its prompt goes out
// (fix.start), while a next cycle brings back the loop's fixer
// (resumeTurn). A start that waits (a pause, the memory, a drain) is tried
// at the next tick, and reads nothing on GitHub until it goes out: the
// other reviewers' items are read in the run's record (Record, which
// StartFixer calls once its holds passed), and a start below the floor
// waits before StartFixer (threadsWait, said once).
func (e *Engine) startTurn(ctx context.Context, w registry.PRWork) {
	run, why := e.fixRunOf(ctx, w)
	if why != "" {
		e.failFix(ctx, w, why, true)
		return
	}
	if !e.leftFirst(ctx, w, run) { // fix_park.go: the fixer an earlier loop left, parked before the first claim
		return
	}
	fc, err := e.claimFix(ctx, w)
	switch {
	case errors.Is(err, ErrHeld):
		e.fixNote(ctx, w, "claim: "+err.Error(), "the fix waits: "+err.Error())
		e.startWait(ctx, w, e.claimWaitKind(w, err)) // fix_starting.go: a loop with no turn yet waits to start
		return
	case err != nil:
		if f, ok := errors.AsType[cloneFailed](err); ok {
			e.cloneEnd(ctx, w, f)
			return
		}
		e.failFix(ctx, w, failClaimLead+err.Error(), true)
		return
	}
	ref := PRRef{Repo: w.Repo, Number: w.Number}
	if why, retry := e.ownerRefusal(ctx, w, ref); why != "" {
		e.refuseStart(ctx, w, why, retry)
		return
	}
	if e.parentStep(ctx, w, run, &fc) { // fix_parent.go: the PR's parent first, off the loop
		return
	}
	if w.Cycle > 1 { // a next cycle of the loop: its fixer, which toReviewing parked, goes on (fix_compact.go)
		e.resumeTurn(ctx, w, run, fc, nil)
		return
	}
	l := e.loopOf(w)
	merging := l.Mode == FixModeMerge                   // fix_parent_request.go: the merge alone, no other reviewer's item
	if !merging && e.threadsWait(ctx, w, "its start") { // the start reads the other reviewers' items as the poll identity
		e.startWait(ctx, w, fixwork.StartWaitHold)
		return
	}
	ci := l.CIHead != "" // fix_ci.go: the loop's first cycle fixes the failed CI, from the CI reader's file alone
	qa := l.QAHead != "" // fix_qa.go: or staging QA's bugs, from their file alone
	external, ciFile, qaFile := fixwork.ExternalFile, "", ""
	switch {
	case ci:
		external, ciFile = "", fixwork.CIFailuresFile
	case qa:
		external, qaFile = "", QABugsFile
	case merging:
		external = ""
	}
	in, local := e.holdInput(e.fixerInput(w, run, fc, ci), fc.Head) // fix_local.go: its push held for the cycle's local review
	turn := fixerTurn{Work: w.ID, Cycle: w.Cycle, Checkout: fc.Name, CheckoutPath: fc.Path, HeadBefore: fc.Head, Identity: run.role.Identity,
		Timeout: run.role.Timeout.Duration, State: turnRunning, Local: local}
	started, err := e.d.Runtime.StartFixer(ctx, runtime.FixerStart{Work: w.ID, Key: workKey(w), Checkout: fc.Path, Env: e.fixerEnv(run, fc),
		Role: run.role, Cycle: w.Cycle, Input: in, External: external, CI: ciFile, QA: qaFile, Notes: e.notesOf(w),
		Record: func(ctx context.Context, r store.Run) error {
			if ci { // no other reviewer's item: the CI fix answers nobody (the engine's CI fix mode)
				turn.Run, turn.Report, turn.Started = r.ID, store.Deref(r.ReportPath), e.now()
				e.placeReview(w, run, turn.Report)
				if fixwork.CopyCIFiles(w.CIFix.Read.File, filepath.Dir(turn.Report)) == "" {
					return errors.New("the file of the failed CI, all the fixer would fix, could not be written beside the report")
				}
				return e.writeTurn(w, turn)
			}
			if qa { // no other reviewer's item: the QA fix answers nobody
				turn.Run, turn.Report, turn.Started = r.ID, store.Deref(r.ReportPath), e.now()
				e.placeReview(w, run, turn.Report)
				if !copyQABugs(l.QABugs, filepath.Dir(turn.Report)) {
					return errors.New("staging QA's bugs file, all the fixer would fix, could not be written beside the report")
				}
				return e.writeTurn(w, turn)
			}
			if merging { // the merge of the parent alone: no review, no other reviewer's item
				turn.Run, turn.Report, turn.Started = r.ID, store.Deref(r.ReportPath), e.now()
				return e.writeTurn(w, turn)
			}
			read := e.readExternal(ctx, w, run.pr, l) // fix_external.go: read once the start goes out
			if err := e.othersWait(ctx, w, read, "its start"); err != nil {
				return err // rate limited: no prompt without the other reviewers' items
			}
			alone := l.Others && l.ForMerge == nil // fix_others.go: the other reviewers' items are all the fixer answers
			if alone {
				if err := othersAlone(read, l.alone(run.pr)); err != nil {
					return err
				}
			}
			turn.Run, turn.Report, turn.Started = r.ID, store.Deref(r.ReportPath), e.now()
			e.placeReview(w, run, turn.Report)
			path, err := e.handOthers(ctx, w, run, l, read, turn.Report)
			switch {
			case err != nil:
				return err // fix_reversal.go: no prompt without the threads the loop holds
			case path == "" && alone:
				return errors.New("the other reviewers' threads and comments, all the fixer would answer, could not be written beside the report")
			}
			return e.writeTurn(w, turn)
		}})
	var wait *runtime.WaitError
	switch {
	case errors.As(err, &wait) || errors.Is(err, runtime.ErrDraining):
		e.turnWaits(ctx, w, "start", "the fixer's start waits", err)
		e.startWait(ctx, w, fixwork.StartWaitHold)
		return
	case err != nil:
		e.failFix(ctx, w, failStartLead+err.Error(), true)
		return
	}
	if started.Renewed {
		e.paneRenewed(ctx, w, run)
	}
	e.turnStarted(ctx, w, run, fc, started.Run, "")
}

// turnStarted counts the fixer's turn on PR work w (the loop's record's
// Runs, for the cap's words; its Counts, the loop once its first turn went
// out and the cycle at work) once its prompt went out (run id, as run in
// checkout fc), with fix.start; words says how a next cycle found its
// fixer ("" for a loop's first cycle, started fresh).
func (e *Engine) turnStarted(ctx context.Context, w registry.PRWork, run *fixRun, fc FixCheckout, id, words string) {
	delete(e.fixNotes, w.ID)
	// fix_starting.go: a loop whose turn went out waits to start no more
	e.noteDrainWait(w, "", "")
	if l, ok, err := e.readLoop(w); err == nil { // the fixer's turns on the PR, for the cap's words
		if !ok {
			l = fixLoop{Work: w.ID, StartedAt: e.now().UTC()}
		}
		l.Runs++
		if l.Unstarted { // the loop's first turn went out: it counts, by who asked it
			if l.By == engine.AutofixBy {
				l.Counts.ByAutofix++
			} else {
				l.Counts.ByHand++
			}
			if l.Look { // fix_open_start.go: one of the look's starts of the day, at the loop's start (a free conflict's: its head)
				e.noteLookStart(ctx, w, l.StartedAt, l.Free)
			}
			if len(l.Polish) > 0 {
				e.notePolished(w) // verdicts.go: the PR's one start on such findings
			}
			e.dropAsk(w)
		}
		l.Counts.Cycle = w.Cycle
		l.Outage = nil
		l.turnOut() // the loop is started, and its cycle's span holds a fixer at work
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: count a fixer's turn", "work", w.ID, "err", err)
		}
	}
	if words != "" {
		words = "; " + words
	}
	what, ci := "magnum's review", false
	switch l, ok, err := e.readLoop(w); {
	case err != nil || !ok || w.Cycle > 1:
	case l.CIHead != "": // fix_ci.go
		what, ci = "the failed CI of "+strings.Join(l.CIChecks, ", "), true
	case l.QAHead != "": // fix_qa.go
		what = "staging QA's bugs on " + l.QAEnv
	case l.Others && l.ForMerge == nil: // fix_others.go; fix_manual.go: a head magnum has not reviewed names no review
		what = "the other reviewers' items (" + l.alone(run.pr).why() + ")"
	case l.NoReview: // fix_manual.go: the merge alone, on a head magnum has not reviewed
		what = "the merge of the base (" + l.alone(run.pr).why() + ")"
	}
	e.noteCycle(w, run, id, ci)      // fix_open_loops.go: the look hands what its fixer got once the loop ends
	e.liftStartTrouble(ctx, w, true) // fix_start_trouble.go: the loop started: its troubles lift, its backoff ends
	e.endStartFail(ctx, w)
	e.event(ctx, w.TaskID, "fix.start", registry.PhaseInfo, fmt.Sprintf("%s: %s fixes %s in %s at %s as %s (run %s, cycle %d of %d%s)",
		workKey(w), run.role.Name, what, fc.Name, textx.ShortSHA(fc.Head), run.role.Identity, id, w.Cycle, w.Cap, words))
}

// placeReview copies magnum's files of the review the fixer's turn fixes
// (its round's threads file and the review file, in magnum's review
// directory of the reviewed head) beside the turn's report, where the
// settle and the loop's end read whose thread each call the fixer left is
// in (fixwork.ReadThreadOwners), as they lie beside magnum's own fixer's
// report: without them a call is named in the older words, with no link.
// A file magnum does not have, or a copy that fails (logged), places
// nothing.
func (e *Engine) placeReview(w registry.PRWork, run *fixRun, report string) {
	if report == "" || run.pr.Review.SHA == "" {
		return
	}
	owner, name, _ := strings.Cut(w.Repo, "/")
	from := e.d.Layout.ReviewDir(owner, name, w.Number, run.pr.Review.SHA)
	to := filepath.Dir(report)
	for _, f := range []string{pipeline.ThreadsFile, agents.PostReviewFile} {
		b, err := os.ReadFile(filepath.Join(from, f))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = os.MkdirAll(to, 0o700)
		}
		if err == nil {
			err = fsx.WriteFileAtomic(filepath.Join(to, f), b, 0o600)
		}
		if err != nil {
			e.log.Warn("fix lane: place magnum's review beside the fixer's report", "work", w.ID, "file", f, "err", err)
		}
	}
}

// fixerEnv is the env of the fixer's pane in checkout fc: the checkout's
// (a fix copy's env; a per-PR checkout has none), the PR's page and
// branches, which `magnum push` and `magnum fix-reply` read, and the
// daemon's MAGNUM_HOME under the checkout layout, where those commands
// find magnum's state (the push's lock).
func (e *Engine) fixerEnv(run *fixRun, fc FixCheckout) map[string]string {
	env := maps.Clone(fc.Env)
	if env == nil {
		env = map[string]string{}
	}
	env["MAGNUM_PR_URL"] = run.pr.URL
	env["MAGNUM_PUSH_BRANCH"] = run.pr.HeadRef
	env["MAGNUM_DEFAULT_BRANCH"] = run.pr.DefaultBranch
	env["MAGNUM_BASE_BRANCH"] = run.pr.BaseRef
	if l := e.d.Layout; l.CheckoutLayout() && l.Home != "" {
		env["MAGNUM_HOME"] = l.Home
	}
	return env
}

// notesOf is the repository notes file of PR work w's repository
// (engine.NotesPath), which every turn's prompt freezes a copy of beside
// its report for the fixer to read (runtime.FixerStart.Notes; the engine's
// fix job freezes its own the same way).
func (e *Engine) notesOf(w registry.PRWork) string {
	owner, name, _ := strings.Cut(w.Repo, "/")
	return engine.NotesPath(e.d.Layout, owner, name)
}

// fixerInput is what the fix prompt names for PR work w's turn in checkout
// fc: magnum's review it fixes and its file, magnum's login it posted as,
// the db-lock, fix-reply and fix-sync lines of magnum's binary in the
// checkout, and for a fixer App its push line and its login (a gh fixer
// pushes with git push as you). The PR is your own: the fixer may edit its
// description. ci is a CI fix's first cycle (fix_ci.go): the prompt's CI-only
// mode (its CI file is named once Record wrote it beside the report), and a
// fixer App's push line is `magnum push --ci` (agents.PushLineCI), which
// refuses a change to CI config. A loop on a head magnum has not reviewed
// in a manual repository (fixLoop.NoReview, fix_manual.go) names no review,
// review file or reviewer: the prompt's turn without a review.
func (e *Engine) fixerInput(w registry.PRWork, run *fixRun, fc FixCheckout, ci bool) agents.FixPromptInput {
	bin := e.d.Layout.Binary()
	owner, name, _ := strings.Cut(w.Repo, "/")
	in := agents.FixPromptInput{HeadRef: run.pr.HeadRef, ReviewURL: run.pr.Review.URL,
		ReviewFile:      filepath.Join(e.d.Layout.ReviewDir(owner, name, w.Number, run.pr.Review.SHA), agents.PostReviewFile),
		DBLockCommand:   agents.DBLockLine(bin, fc.Path, run.role.Name),
		FixReplyCommand: agents.FixReplyLine(bin), OwnPR: true}
	if id := e.cfg.IdentityByName(run.pr.Identity); id != nil {
		in.ReviewerLogin = id.Login
	}
	base := run.pr.BaseRef
	if !gitx.ShellSafeRef(base) {
		base = ""
	}
	if run.pr.HeadRef != "" && base != "" {
		in.FixSyncCommand = agents.FixSyncLine(bin, fc.Path, fc.Head, run.pr.HeadRef, base)
	}
	if e.cfg.DedicatedFixApp(run.role.Identity) {
		in.PushCommand, in.FixerLogin = agents.PushLine(bin, fc.Path, base), e.cfg.IdentityByName(run.role.Identity).Login
		if ci {
			in.PushCommand = agents.PushLineCI(bin, fc.Path, base)
		}
	}
	in.CIOnly = ci
	in.TakeDefaults = !ci // fix_defaults.go: the loop reads the fixer's "## Defaults taken"
	in.RetakeShots = true // retake.go: the loop retakes the screenshots its fixer lists stale, never you
	// fix_parent.go: the cycle's merge of the parent, a conflict the fixer
	// merges or the daemon's merge it starts from, and a merge by request
	// alone, with no review (fix_parent_request.go)
	if rec, ok := e.cycleParent(w); ok {
		if c := rec.conflict(); c.SHA != "" {
			in.ConflictBase, in.ConflictSHA, in.ConflictPaths = c.Base, c.SHA, c.Paths
		}
		if rec.merged() {
			in.MergedBase, in.MergedSHA = rec.Base, rec.Tip
		}
	}
	switch l := e.loopOf(w); {
	case l.QAHead != "" && w.Cycle <= 1: // fix_qa.go: staging QA's bugs alone, from their file beside the report
		in.QAOnly, in.QAEnv, in.TakeDefaults = true, l.QAEnv, false
	case l.Mode == FixModeMerge:
		in.MergeOnly, in.OwnPR, in.ReviewURL, in.ReviewFile, in.TakeDefaults = true, false, "", "", false
	case l.NoReview: // fix_manual.go: no review of magnum's stands at the head, in a manual repository: the prompt names none
		in.NoReview, in.ReviewURL, in.ReviewFile, in.ReviewerLogin = true, "", "", ""
	case (l.ForMerge != nil || l.Others) && w.Cycle <= 1: // the merge alone, or the other reviewers' items: magnum's review found nothing
		in.NoFindings = true
	case w.Cycle <= 1: // verdicts.go: the optional findings judged worth a fix
		for _, id := range l.Polish {
			in.Polish = append(in.Polish, fmt.Sprintf("%s#discussion_r%d", run.pr.URL, id))
		}
	}
	return in
}

// watchTurn watches the fixer's turn t on PR work w: the token of its
// identity kept fresh while it runs, its end (the run ended: the settle),
// its pause (a run its kind's pause cut short: pauseTurn), its failure
// (failed, abandoned otherwise, its session gone: the loop ends as failed),
// and its time, which its pauses do not count: past its timeout the fixer
// is told to write its report now, and pipeline.TimeUpGrace after that the
// turn fails.
func (e *Engine) watchTurn(ctx context.Context, w registry.PRWork, t fixerTurn) {
	st, err := e.d.Runtime.FixerRun(ctx, t.Run)
	if err != nil {
		e.fixNote(ctx, w, "run: "+err.Error(), "its fixer's run "+t.Run+" cannot be read ("+err.Error()+")")
		return
	}
	switch {
	case (st.State == store.RunEnded || st.State == store.RunVerified) && e.repairTurn(ctx, w, &t):
		return // its run is back at work: the fixer rewrites its report
	case st.State == store.RunEnded || st.State == store.RunVerified:
		e.endTurn(ctx, w, t, turnSettlePending, "")
		return
	case st.State == store.RunAbandoned && strings.HasPrefix(st.Why, runtime.PausedPrefix):
		e.pauseTurn(ctx, w, t, strings.TrimPrefix(st.Why, runtime.PausedPrefix))
		return
	case st.State == store.RunFailed || st.State == store.RunAbandoned:
		e.endTurn(ctx, w, t, turnFailed, "its run is "+st.State+": "+textx.Clip(st.Why, 200))
		return
	case st.Lost:
		e.endTurn(ctx, w, t, turnFailed, "its session is gone")
		return
	}
	e.refreshFixer(ctx, w, t)
	now := e.now()
	if !t.Repair.IsZero() { // the rewrite's own grace bounds its turn, not the turn's timeout
		if !now.Before(t.Repair.Add(pipeline.TimeUpGrace)) {
			e.endTurn(ctx, w, t, turnFailed, fmt.Sprintf("it was asked to rewrite its report, which did not fit the fix skill's format, "+
				"and did not end its turn in %s", textx.DurationWords(pipeline.TimeUpGrace)))
		}
		return
	}
	if t.Timeout <= 0 {
		return
	}
	switch budget := t.Timeout + t.PausedFor; {
	case t.TimeUp.IsZero() && !now.Before(t.Started.Add(budget)):
		words := textx.DurationWords(t.Timeout)
		if err := e.d.Runtime.TellFixer(ctx, t.Run, fmt.Sprintf(fixTimeUpTextLocal, words, t.Report, agents.ReportMarker(t.Run))); err != nil {
			e.endTurn(ctx, w, t, turnFailed, fmt.Sprintf("it ran out of its %s and could not be asked for its report: %v", words, err))
			return
		}
		t.TimeUp = now // the ask: the line's own wait counts against the grace, as a round's does
		if err := e.writeTurn(w, t); err != nil {
			e.log.Warn("fix lane: record a fixer's time-up", "work", w.ID, "err", err)
		}
		e.event(ctx, w.TaskID, "fix.time_up", registry.PhaseInfo, fmt.Sprintf("%s: the fixer ran out of its %s: asked it to write its "+
			"report now, waiting %s more (run %s)", workKey(w), words, textx.DurationWords(pipeline.TimeUpGraceLeft(e.now().Sub(now))), t.Run))
	case !t.TimeUp.IsZero() && !now.Before(t.TimeUp.Add(pipeline.TimeUpGrace)):
		e.endTurn(ctx, w, t, turnFailed, fmt.Sprintf("it ran out of its %s and wrote no report in %s more", textx.DurationWords(t.Timeout),
			textx.DurationWords(pipeline.TimeUpGrace)))
	}
}

// repairTurn gives the fixer of turn t on PR work w, whose run ended, its
// one turn to rewrite a report whose only defect is its format
// (fixwork.ReportDefect), as the engine's repairFixReport does: told where,
// within its run (Runtime.RetellFixer, fixwork.RepairText), the turn's
// record keeps when (Repair), and watchTurn waits for the run to end again,
// pipeline.TimeUpGrace at most, before the settle reads the report again
// (fixwork.ReportError names the place of a rewrite that still does not
// read). It reports whether it asked: a report that reads, none, another
// run's, a turn that had its repair, and a fixer magnum cannot tell (its
// session gone, or no agent) go to the settle, which fails them as before.
// fix.report_repair names the place, never the line.
func (e *Engine) repairTurn(ctx context.Context, w registry.PRWork, t *fixerTurn) bool {
	if !t.Repair.IsZero() {
		return false
	}
	defect, ok := fixwork.ReportFileDefect(t.Report, t.Run)
	if !ok {
		return false
	}
	if err := e.d.Runtime.RetellFixer(ctx, t.Run, fixwork.RepairText(t.Report, t.Run, defect)); err != nil {
		e.log.Info("fix lane: the fixer cannot be asked to rewrite its report", "work", w.ID, "err", err)
		return false
	}
	t.Repair = e.now()
	if err := e.writeTurn(w, *t); err != nil {
		e.log.Warn("fix lane: record a report's repair", "work", w.ID, "err", err)
	}
	e.event(ctx, w.TaskID, "fix.report_repair", registry.PhaseInfo, fmt.Sprintf("%s: the fixer's report does not fit the fix "+
		"skill's format (%s): asked it to rewrite it, waiting %s (run %s)", workKey(w), defect,
		textx.DurationWords(pipeline.TimeUpGrace), t.Run))
	return true
}

// pauseTurn records that the fixer's turn t on PR work w paused (why: the
// pause's words, a usage limit's, a logout's, an overload's): the turn
// waits, its time stopped, in phase fixing with its lease renewed, so
// magnum's rounds stay held as during the engine's loop, and goes on in the
// same session once the pause is over (pausedTurn). fix.paused says so
// once.
func (e *Engine) pauseTurn(ctx context.Context, w registry.PRWork, t fixerTurn, why string) {
	t.State, t.Paused, t.PauseWhy = turnPaused, e.now().UTC(), why
	if err := e.writeTurn(w, t); err != nil {
		e.log.Warn("fix lane: record a fixer's pause", "work", w.ID, "err", err)
		return
	}
	e.event(ctx, w.TaskID, "fix.paused", registry.PhaseInfo, fmt.Sprintf("%s: the fixer's turn paused (%s, run %s): it goes on in the same "+
		"session once the pause is over, and its time does not run meanwhile", workKey(w), why, t.Run))
}

// pausedTurn tends the fixer's turn t on PR work w that its kind's pause
// cut short: while the kind is paused it waits (said once, the token of
// its identity still kept fresh); once the pause is over the turn goes on
// in the same session (Runtime.ContinueFixer: a new run, recorded before
// its prompt, naming its report, with magnum's review placed beside that
// report as at the turn's start: the review of T4a.2, its P3-1), its paused
// time added to what its timeout does not count. A turn told its time was up
// before the pause is asked for its report now, and its grace runs
// pipeline.TimeUpGrace from the resume (its P3-2); so does the grace of a
// turn asked to rewrite its report (repairTurn). The identity check of
// the continue reads the env the pane was made with (turnCheckout: a fix
// copy's env too). The continue marks the run the pause ended
// (FixerContinue.Paused, runtime.FixerContinued) before the new run, so the
// readers of the factory's fix runs count the turn once (F1 of T4a.3b's
// review). A session that is gone ends the loop as failed; a start's hold
// (the drain) and a mark that cannot be written wait, and a continue the
// drain holds back names the loop in the work record as one that waits on
// the drain (DrainWait, restart.go) until it goes on with no drain held.
// So does one that still waits out its kind's pause while a drain is held:
// the drain would hold its continue back too, whatever wait it meets first,
// so install's drain does not wait hours for a usage limit (the review of
// T7b, its P3-1); with no drain held, the pause alone names nothing.
func (e *Engine) pausedTurn(ctx context.Context, w registry.PRWork, t fixerTurn) {
	run, why := e.fixRunOf(ctx, w)
	if why != "" {
		e.endTurn(ctx, w, t, turnFailed, "it cannot go on after its pause: "+why)
		return
	}
	if p := e.d.Runtime.Paused(run.role.AgentKind()); p != nil {
		waits := "" // restart.go: under a held drain its continue waits on the drain too
		if e.drainsHeld() {
			waits = "the fixer's paused turn"
		}
		e.noteDrainWait(w, registry.PRWorkFixing, waits)
		e.outageOver(w) // fix_outage_wait.go: it waits out its pause now
		e.refreshFixer(ctx, w, t)
		e.fixNote(ctx, w, "paused", fmt.Sprintf("the fixer's turn waits out its pause (%s): its time does not run", p.Error()))
		return
	}
	now := e.now().UTC()
	next := t
	next.Runs = append(slices.Clone(t.Runs), t.Run)
	next.State, next.PausedFor, next.Paused, next.PauseWhy = turnRunning, t.PausedFor+now.Sub(t.Paused), time.Time{}, ""
	text := fixContinueText
	if !t.TimeUp.IsZero() { // told its time is up before the pause: the report now, its grace from the resume
		text, next.TimeUp = fixContinueTimeUpText, now
	}
	if !t.Repair.IsZero() { // asked to rewrite its report before the pause (repairTurn): its grace from the resume
		next.Repair = now
	}
	if !e.drainsHeld() { // restart.go: it goes on, and the record names it no longer
		e.noteDrainWait(w, "", "")
	}
	turn, err := e.d.Runtime.ContinueFixer(ctx, runtime.FixerContinue{Work: w.ID, Key: workKey(w), Role: run.role, Cycle: w.Cycle,
		Env: e.fixerEnv(run, e.turnCheckout(w, t)), Paused: t.Run,
		Text: func(r store.Run) string {
			return fmt.Sprintf(text, t.PauseWhy, store.Deref(r.ReportPath), agents.ReportMarker(r.ID))
		},
		Record: func(_ context.Context, r store.Run) error {
			next.Run, next.Report = r.ID, store.Deref(r.ReportPath)
			e.placeReview(w, run, next.Report)
			e.carryExternal(w, t.Report, next.Report) // its first prompt named the file: the settle reads it beside the new report
			return e.writeTurn(w, next)
		}})
	var wait *runtime.WaitError
	switch {
	case errors.As(err, &wait) || errors.Is(err, runtime.ErrDraining):
		e.noteDrainWait(w, registry.PRWorkFixing, drainWaitWords(err, "the fixer's paused turn")) // restart.go
		e.turnWaits(ctx, w, "continue", "the fixer's turn waits to go on", err)
		return
	case errors.Is(err, runtime.ErrFixerGone):
		e.endTurn(ctx, w, t, turnFailed, "its session is gone")
		return
	case errors.Is(err, runtime.ErrFixerIdentity): // the reviewer's B5 on T4a.2b: never on as the old identity
		e.endTurn(ctx, w, t, turnFailed, fmt.Sprintf("it cannot go on after its pause: its pane acts as %s, and its fix identity is %s now "+
			"(the configuration changed during the pause); `magnum fix` starts a new loop as %s", t.Identity, run.role.Identity, run.role.Identity))
		return
	case err != nil:
		e.endTurn(ctx, w, t, turnFailed, "it could not go on after its pause: "+err.Error())
		return
	}
	delete(e.fixNotes, w.ID)
	e.outageOver(w)
	e.event(ctx, w.TaskID, "fix.resumed", registry.PhaseInfo, fmt.Sprintf("%s: the fixer's pause is over: its turn goes on in the same session "+
		"(run %s after %s)", workKey(w), turn.Run, t.Run))
}

// refreshFixer keeps the token of the identity fixer's turn t acts as
// fresh (Deps.RefreshIdentity): a turn may run past the App token's hour,
// and the pane reads the token from the identity's gh config dir, which a
// refresh rewrites. A refresh that fails is said once while it fails, and
// not while its cycle's prompt waits for the same outage (turnWaits).
func (e *Engine) refreshFixer(ctx context.Context, w registry.PRWork, t fixerTurn) {
	if e.d.RefreshIdentity == nil || t.Identity == "" {
		return
	}
	if err := e.d.RefreshIdentity(ctx, t.Identity); err != nil {
		if e.outageSaid(w) {
			return
		}
		e.fixNote(ctx, w, "refresh", fmt.Sprintf("the token of %s, as which its fixer works, could not be refreshed (%v): it is tried again "+
			"each tick", t.Identity, err))
		return
	}
	if e.fixNotes[w.ID] == "refresh" {
		delete(e.fixNotes, w.ID)
	}
}

// endTurn ends the fixer's turn t on PR work w in state (turnSettlePending:
// its run ended; turnFailed: it did not, for why): the checkout's HEAD and
// the PR's head on GitHub after the turn are recorded with it (the pushed
// head when it moved), then the settle reads it (settleTurn), or the loop
// ends as failed (failTurn), with no new turn.
func (e *Engine) endTurn(ctx context.Context, w registry.PRWork, t fixerTurn, state, why string) {
	t.State, t.Why, t.Ended = state, why, e.now()
	if e.d.Git != nil && t.CheckoutPath != "" && fsx.Exists(t.CheckoutPath) {
		if head, err := e.d.Git.RevParse(ctx, t.CheckoutPath, "HEAD"); err == nil {
			t.HeadAfter = head
		}
	}
	if e.d.GitHub == nil {
		t.Unread = "no GitHub in this build"
	} else if v, err := e.d.GitHub.ViewPR(ctx, w.Repo, w.Number); err != nil {
		t.Unread = textx.Clip(err.Error(), 200)
	} else {
		t.PRHead = v.HeadSHA
	}
	if t.PRHead != "" && t.PRHead != t.HeadBefore {
		t.Pushed = t.PRHead
	}
	if err := e.writeTurn(w, t); err != nil {
		e.log.Warn("fix lane: record a fixer's turn's end", "work", w.ID, "err", err)
		return // the next tick ends it again
	}
	if state == turnFailed {
		e.failTurn(ctx, w, t, "the fixer's turn failed: "+why)
		return
	}
	e.settleTurn(ctx, w, t)
}

// tendHeld is the lane's pass over PR work w, whose loop waits for you
// (held): a turn T4a.1's build left waiting for its settle (settle_pending)
// settles now, under the lease and a fresh read of the owner row, as a
// start (the fixer side fails closed); a push the settle could not confirm
// is watched for its late settle (lateSettle). Anything else waits for you,
// and all of it waits while the work's retake walks in its copy.
func (e *Engine) tendHeld(ctx context.Context, w registry.PRWork) {
	if e.retakeAtWork(w) { // retake.go: no settle starts a fixer in the copy the walk's server runs in
		return
	}
	t, ok, err := e.readTurn(w)
	if err != nil || !ok || t.Cycle != w.Cycle || t.Run == "" {
		return
	}
	switch t.State {
	case turnUnconfirmed:
		e.lateSettle(ctx, w, t)
	case turnSettlePending:
		ref := PRRef{Repo: w.Repo, Number: w.Number}
		if err := e.reg.TakePRWorkLease(ctx, w.ID, e.fixHolder, e.now().Add(e.fixLeaseFor())); err != nil {
			e.log.Warn("fix lane: take the lease of a held settle", "work", w.ID, "err", err)
			return
		}
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkHeld}, registry.PRWorkFixing, nil); err != nil {
			e.releaseLease(ctx, w)
			return
		}
		if w, err = e.reg.PRWorkByID(ctx, w.ID); err != nil {
			return
		}
		if why, _ := e.ownerRefusal(ctx, w, ref); why != "" {
			if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing}, registry.PRWorkHeld, nil); err != nil {
				e.log.Warn("fix lane: put back a refused held settle", "work", w.ID, "err", err)
			}
			e.releaseLease(ctx, w)
			e.fixRefused(ctx, w, "the settle of the fixer's turn "+t.Run+" waits: "+why)
			return
		}
		e.event(ctx, w.TaskID, "fix.settle", registry.PhaseInfo, fmt.Sprintf("%s: the fixer's turn %s that waited for its settle settles now "+
			"(cycle %d of %d)", workKey(w), t.Run, w.Cycle, w.Cap))
		e.settleTurn(ctx, w, t)
	}
}

// fixObserved tells you what the runtime saw of a PR's fixer that its
// run's state does not say (the reviewer's condition 4 on T4a.2): a dialog
// the factory does not answer (EventBlocked) or Codex's hooks review
// (EventHooksTrust) is a fix.blocked event naming the PR and the dialog's
// line, with an alert, once per blocked spell (the runtime says each spell
// once). The loop stays at work: its timeout bounds it, and the time-up
// line waits for no dialog. A refusal (EventRefused: a Codex cybersecurity
// warning) marks the PR's work and asks magnum to flag the PR
// (workRefused, codex_off.go). Every other event of a fixer's is its run's
// state, which the lane reads at the next tick.
func (e *Engine) fixObserved(ctx context.Context, ev runtime.Event) {
	if ev.Kind == runtime.EventRefused {
		e.workRefused(ctx, ev)
		return
	}
	if ev.Kind != runtime.EventBlocked && ev.Kind != runtime.EventHooksTrust {
		return
	}
	w, err := e.reg.PRWorkByID(ctx, ev.Work)
	if err != nil {
		e.log.Warn("fix lane: the work of a blocked fixer", "work", ev.Work, "err", err)
		return
	}
	what := fmt.Sprintf("%s: %s%s, run %s%s%s", workKey(w), dialogLead, cmp.Or(ev.Role, "the fixer"), cmp.Or(ev.RunID, "none"), dialogWords,
		strings.TrimPrefix(ev.Reason, "dialog: "))
	e.event(ctx, w.TaskID, "fix.blocked", registry.PhaseInfo, what)
	e.alert(ctx, w.TaskID, what+"; answer it in the fixer's pane, in the factory's herdr session, or stop its loop")
}

// failFix ends PR work w's loop before its fixer's turn, for why: its
// checkout let go when release (none was used), its lease released and its
// work back to idle, the loop's record of its end (failed, its span closed),
// with fix.failed and an alert.
func (e *Engine) failFix(ctx context.Context, w registry.PRWork, why string, release bool) {
	l, _, _ := e.readLoop(w)
	unstarted := l.Unstarted && w.Cycle <= 1 // fix_start_trouble.go: no turn of the loop went out
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkIdle, nil); err != nil {
		e.log.Warn("fix lane: end a loop that failed", "work", w.ID, "err", err)
		return
	}
	e.endSpan(w, causeFailed)
	e.releaseLease(ctx, w)
	e.noteDrainWait(w, "", "") // restart.go: an ended loop waits on no drain
	delete(e.fixRuns, w.ID)
	delete(e.fixNotes, w.ID)
	e.dropParent(w)       // fix_parent.go: the loop's merge of the parent ends with it
	e.ciUnstarted(ctx, w) // fix_ci.go: a CI fix whose turn never went out does not count
	if release {
		e.releaseFix(ctx, w, "", "its fix loop failed before its fixer's turn")
	}
	// fix_start_trouble.go: the event and the alert name no path and no variable's value, as the wait of failed starts does
	e.event(ctx, w.TaskID, "fix.failed", registry.PhaseFail, workKey(w)+": "+endedEarlyLead+startFailRedact(why))
	e.liftStartTrouble(ctx, w, false) // fix_start_trouble.go: the wait's attention lifts at the loop's end
	if unstarted {                    // its backoff, and the failure said once per head and cause
		e.failedStart(ctx, w, why)
		return
	}
	e.alert(ctx, w.TaskID, workKey(w)+": "+endedEarlyLead+startFailRedact(why))
}

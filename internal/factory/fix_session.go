package factory

// The fixer's turn on a loop at work (DECISIONS "The factory's fix lane up
// to the fixer's turn"): each tick renews the factory's lease on the PR's
// work, and a loop whose lease is no longer this daemon's is reconciled
// once that lease ran out (R7 of the engine owner's review of T3a: the
// daemon that held it stopped): this daemon takes the lease and goes on
// from the turn's record, so a restart during the fixer's turn keeps its
// pane and its run. Before the fixer's run exists, the loop claims its
// checkout (claimFix: a fix copy or a per-PR checkout at the PR's remote
// head; a new cycle claims again), reads magnum's owner row once more,
// then starts the fixer's turn (Runtime.StartFixer: fx-fixer with the fix
// prompt and the snapshotted magnum-fix skill, in the factory's herdr
// session, as its watch's fix identity) and records it in turn.json in the
// PR work's folder before its prompt goes out. While the turn runs, the
// token of the fixer's identity is kept fresh (Deps.RefreshIdentity), since
// a turn may run past the App token's hour, and the turn is bounded by the
// fixer's timeout (the time-up line, then pipeline.TimeUpGrace more).
//
// The interim rule until the settle lands (T4a.2): the pane pushes and
// replies inside its turn, and when the turn ends the loop waits in phase
// held with a fix.settle_pending event and an alert. The held loop keeps
// its checkout (the settle reads the fixer's report and the checkout's
// head), counts toward fix_max_active (it holds a checkout and its settle
// resumes it at work), and turn.json keeps what the settle reads: the run,
// its report, the head before the turn, the PR's head on GitHub after it
// (the pushed head when it moved) and the checkout's HEAD. The fixer's
// commits on no remote are the checkout's guard's to keep, as always
// (refs/magnum/factory-kept/<N>/<sha>, at the next switch or the release).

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
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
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

// The states of a fixer's turn (fixerTurn.State).
const (
	turnRunning        = "running"
	turnSettlePending  = "settle_pending"
	turnFailed         = "failed"
	fixTurnFile        = "turn.json"
	fixTimeUpTextLocal = "Time is up: this fix had %s. Stop every background task you started with TaskStop and start nothing new. " +
		"Write your report to %s now, its first line `%s`, and end your turn."
)

// fixerTurn is a fixer's turn as turn.json in the PR work's folder keeps it:
// the work and its cycle, the run (its id and report), the checkout (its
// name and path), the head the turn fixed (HeadBefore: the PR's remote head
// the claim fetched), the identity the fixer acts as and its timeout, when
// it started, when it was told its time is up and when it ended, how
// (State, Why), and at its end the checkout's HEAD (HeadAfter), the PR's
// head on GitHub (PRHead; "" when it could not be read, Unread says why)
// and Pushed, PRHead when it moved off HeadBefore.
type fixerTurn struct {
	Work         int64         `json:"work"`
	Cycle        int           `json:"cycle"`
	Run          string        `json:"run"`
	Report       string        `json:"report"`
	Checkout     string        `json:"checkout"`
	CheckoutPath string        `json:"checkout_path"`
	HeadBefore   string        `json:"head_before"`
	Identity     string        `json:"identity"`
	Timeout      time.Duration `json:"timeout"`
	Started      time.Time     `json:"started"`
	TimeUp       time.Time     `json:"time_up,omitzero"`
	Ended        time.Time     `json:"ended,omitzero"`
	State        string        `json:"state"`
	Why          string        `json:"why,omitempty"`
	HeadAfter    string        `json:"head_after,omitempty"`
	PRHead       string        `json:"pr_head,omitempty"`
	Unread       string        `json:"unread,omitempty"`
	Pushed       string        `json:"pushed,omitempty"`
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
// turn's record decides: a turn that runs is watched (watchTurn), one whose
// end was recorded moves to held (holdTurn), and none yet claims and starts
// it (startTurn).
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
	t, ok, err := e.readTurn(w)
	if err != nil {
		e.fixNote(ctx, w, "turn record", "its turn's record cannot be read ("+err.Error()+"): the loop waits")
		return
	}
	if ok && t.Cycle == w.Cycle && t.Run != "" {
		switch t.State {
		case turnRunning:
			e.watchTurn(ctx, w, t)
		default:
			e.holdTurn(ctx, w, t)
		}
		return
	}
	if !e.cfg.Factory.Fixes() { // no fixer starts with the key off: the fix waits in line
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkQueued, nil); err == nil {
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
	if run.role, why = e.fixerRoleOf(watch); why != "" {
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
	e.fixRuns[w.ID] = run
	return run, ""
}

// startTurn claims PR work w's checkout and starts its fixer's turn: a claim
// that runs or waits keeps the loop where it is (fix.waits, once); a claim
// that fails ends the loop (failFix); then magnum's owner row is read once
// more, under the lease, and the fixer's turn starts (Runtime.StartFixer),
// its record written before its prompt goes out (fix.start). A start that
// waits (a pause, the memory, a drain) is tried at the next tick.
func (e *Engine) startTurn(ctx context.Context, w registry.PRWork) {
	run, why := e.fixRunOf(ctx, w)
	if why != "" {
		e.failFix(ctx, w, why, true)
		return
	}
	fc, err := e.claimFix(ctx, w)
	switch {
	case errors.Is(err, ErrHeld):
		e.fixNote(ctx, w, "claim: "+err.Error(), "the fix waits: "+err.Error())
		return
	case err != nil:
		e.failFix(ctx, w, "its checkout could not be claimed: "+err.Error(), true)
		return
	}
	ref := PRRef{Repo: w.Repo, Number: w.Number}
	if why, retry := e.ownerRefusal(ctx, w, ref); why != "" {
		e.refuseStart(ctx, w, why, retry)
		return
	}
	turn := fixerTurn{Work: w.ID, Cycle: w.Cycle, Checkout: fc.Name, CheckoutPath: fc.Path, HeadBefore: fc.Head, Identity: run.role.Identity,
		Timeout: run.role.Timeout.Duration, State: turnRunning}
	started, err := e.d.Runtime.StartFixer(ctx, runtime.FixerStart{Work: w.ID, Key: workKey(w), Checkout: fc.Path, Env: e.fixerEnv(run, fc),
		Role: run.role, Cycle: w.Cycle, Input: e.fixerInput(w, run, fc), Record: func(_ context.Context, r store.Run) error {
			turn.Run, turn.Report, turn.Started = r.ID, store.Deref(r.ReportPath), e.now()
			return e.writeTurn(w, turn)
		}})
	var wait *runtime.WaitError
	switch {
	case errors.As(err, &wait) || errors.Is(err, runtime.ErrDraining):
		e.fixNote(ctx, w, "start: "+err.Error(), "the fixer's start waits: "+err.Error())
		return
	case err != nil:
		e.failFix(ctx, w, "its fixer did not start: "+err.Error(), true)
		return
	}
	delete(e.fixNotes, w.ID)
	e.event(ctx, w.TaskID, "fix.start", registry.PhaseInfo, fmt.Sprintf("%s: %s fixes magnum's review in %s at %s as %s (run %s, cycle %d of %d)",
		workKey(w), run.role.Name, fc.Name, textx.ShortSHA(fc.Head), run.role.Identity, started.Run, w.Cycle, w.Cap))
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

// fixerInput is what the fix prompt names for PR work w's turn in checkout
// fc: magnum's review it fixes and its file, magnum's login it posted as,
// the db-lock, fix-reply and fix-sync lines of magnum's binary in the
// checkout, and for a fixer App its push line and its login (a gh fixer
// pushes with git push as you). The PR is your own: the fixer may edit its
// description.
func (e *Engine) fixerInput(w registry.PRWork, run *fixRun, fc FixCheckout) agents.FixPromptInput {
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
	}
	return in
}

// watchTurn watches the fixer's turn t on PR work w: the token of its
// identity kept fresh while it runs, its end (the run ended: endTurn as
// settle pending), its failure (failed, abandoned, its session gone:
// endTurn as failed), and its time: past its timeout the fixer is told to
// write its report now, and pipeline.TimeUpGrace after that the turn fails.
func (e *Engine) watchTurn(ctx context.Context, w registry.PRWork, t fixerTurn) {
	st, err := e.d.Runtime.FixerRun(ctx, t.Run)
	if err != nil {
		e.fixNote(ctx, w, "run: "+err.Error(), "its fixer's run "+t.Run+" cannot be read ("+err.Error()+")")
		return
	}
	switch {
	case st.State == store.RunEnded || st.State == store.RunVerified:
		e.endTurn(ctx, w, t, turnSettlePending, "")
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
	if t.Timeout <= 0 {
		return
	}
	switch {
	case t.TimeUp.IsZero() && !now.Before(t.Started.Add(t.Timeout)):
		budget := textx.DurationWords(t.Timeout)
		if err := e.d.Runtime.TellFixer(ctx, t.Run, fmt.Sprintf(fixTimeUpTextLocal, budget, t.Report, agents.ReportMarker(t.Run))); err != nil {
			e.endTurn(ctx, w, t, turnFailed, fmt.Sprintf("it ran out of its %s and could not be asked for its report: %v", budget, err))
			return
		}
		t.TimeUp = now
		if err := e.writeTurn(w, t); err != nil {
			e.log.Warn("fix lane: record a fixer's time-up", "work", w.ID, "err", err)
		}
		e.event(ctx, w.TaskID, "fix.time_up", registry.PhaseInfo, fmt.Sprintf("%s: the fixer ran out of its %s: asked it to write its "+
			"report now, waiting %s more (run %s)", workKey(w), budget, textx.DurationWords(pipeline.TimeUpGrace), t.Run))
	case !t.TimeUp.IsZero() && !now.Before(t.TimeUp.Add(pipeline.TimeUpGrace)):
		e.endTurn(ctx, w, t, turnFailed, fmt.Sprintf("it ran out of its %s and wrote no report in %s more", textx.DurationWords(t.Timeout),
			textx.DurationWords(pipeline.TimeUpGrace)))
	}
}

// refreshFixer keeps the token of the identity fixer's turn t acts as
// fresh (Deps.RefreshIdentity): a turn may run past the App token's hour,
// and the pane reads the token from the identity's gh config dir, which a
// refresh rewrites. A refresh that fails is said once while it fails.
func (e *Engine) refreshFixer(ctx context.Context, w registry.PRWork, t fixerTurn) {
	if e.d.RefreshIdentity == nil || t.Identity == "" {
		return
	}
	if err := e.d.RefreshIdentity(ctx, t.Identity); err != nil {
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
// head when it moved), then the loop moves to held (holdTurn).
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
	e.holdTurn(ctx, w, t)
}

// holdTurn moves PR work w, whose fixer's turn t ended (its record says
// how), to held: its lease released, its checkout kept, with
// fix.settle_pending (the run, its report, the head before the turn and the
// pushed head) or fix.failed, and an alert. The settle lands with the next
// build of the fix lane.
func (e *Engine) holdTurn(ctx context.Context, w registry.PRWork, t fixerTurn) {
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing, registry.PRWorkLocalReview, registry.PRWorkPushing},
		registry.PRWorkHeld, nil); err != nil {
		e.log.Warn("fix lane: hold a loop whose turn ended", "work", w.ID, "err", err)
		return
	}
	e.releaseLease(ctx, w)
	delete(e.fixRuns, w.ID)
	delete(e.fixNotes, w.ID)
	pushed := "no push (the PR's head on GitHub is the head before)"
	switch {
	case t.Pushed != "":
		pushed = "the PR's head on GitHub moved to " + textx.ShortSHA(t.Pushed)
	case t.PRHead == "":
		pushed = "the PR's head on GitHub could not be read (" + t.Unread + ")"
	}
	where := fmt.Sprintf("run %s, report %s, head before %s, %s; the checkout %s is kept", t.Run, t.Report, textx.ShortSHA(t.HeadBefore),
		pushed, t.Checkout)
	if t.State == turnSettlePending {
		e.event(ctx, w.TaskID, "fix.settle_pending", registry.PhaseInfo, fmt.Sprintf("%s: the fixer's turn ended (%s). Its settle (the push's "+
			"confirmation and the re-review it asks for) lands with the next build of the fix lane: the loop waits for it, held", workKey(w), where))
		e.alert(ctx, w.TaskID, fmt.Sprintf("%s: the fixer's turn ended; its settle lands with the next build of the fix lane, so look at its "+
			"report %s and the PR yourself", workKey(w), t.Report))
		return
	}
	e.event(ctx, w.TaskID, "fix.failed", registry.PhaseFail, fmt.Sprintf("%s: the fixer's turn failed: %s (%s)", workKey(w), t.Why, where))
	e.alert(ctx, w.TaskID, fmt.Sprintf("%s: the fixer's turn failed (%s); look at the PR and its checkout %s, then stop its loop", workKey(w),
		t.Why, t.Checkout))
}

// fixObserved tells you what the runtime saw of a PR's fixer that its
// run's state does not say (the reviewer's condition 4 on T4a.2): a dialog
// the factory does not answer (EventBlocked) or Codex's hooks review
// (EventHooksTrust) is a fix.blocked event naming the PR and the dialog's
// line, with an alert, once per blocked spell (the runtime says each spell
// once). The loop stays at work: its timeout bounds it, and the time-up
// line waits for no dialog. Every other event of a fixer's is its run's
// state, which the lane reads at the next tick.
func (e *Engine) fixObserved(ctx context.Context, ev runtime.Event) {
	if ev.Kind != runtime.EventBlocked && ev.Kind != runtime.EventHooksTrust {
		return
	}
	w, err := e.reg.PRWorkByID(ctx, ev.Work)
	if err != nil {
		e.log.Warn("fix lane: the work of a blocked fixer", "work", ev.Work, "err", err)
		return
	}
	what := fmt.Sprintf("%s: its fixer (%s, run %s) waits on a dialog the factory does not answer: %s", workKey(w), cmp.Or(ev.Role, "the fixer"),
		cmp.Or(ev.RunID, "none"), strings.TrimPrefix(ev.Reason, "dialog: "))
	e.event(ctx, w.TaskID, "fix.blocked", registry.PhaseInfo, what)
	e.alert(ctx, w.TaskID, what+"; answer it in the fixer's pane, in the factory's herdr session, or stop its loop")
}

// failFix ends PR work w's loop before its fixer's turn, for why: its
// checkout let go when release (none was used), its lease released and its
// work back to idle, with fix.failed and an alert.
func (e *Engine) failFix(ctx context.Context, w registry.PRWork, why string, release bool) {
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkIdle, nil); err != nil {
		e.log.Warn("fix lane: end a loop that failed", "work", w.ID, "err", err)
		return
	}
	e.releaseLease(ctx, w)
	delete(e.fixRuns, w.ID)
	delete(e.fixNotes, w.ID)
	if release {
		e.releaseFix(ctx, w, "", "its fix loop failed before its fixer's turn")
	}
	e.event(ctx, w.TaskID, "fix.failed", registry.PhaseFail, workKey(w)+": the fix loop ended before its fixer's turn: "+why)
	e.alert(ctx, w.TaskID, workKey(w)+": the fix loop ended before its fixer's turn: "+why)
}

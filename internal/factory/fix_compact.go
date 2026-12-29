package factory

// One fixer across a loop's cycles, and its compaction (DECISIONS "One
// fixer across a fix loop's cycles, and the App fixer's pane"; the port of
// the engine's fix_compact.go). A loop's first cycle starts its fixer fresh
// (Runtime.StartFixer parks any fixer an earlier loop left); a next cycle
// brings back the fixer toReviewing parked with its conversation kept
// (Runtime.ResumeFixer: the agents store's resume id of the fix row and
// role), so the fixer keeps what it learned and declined across the loop's
// cycles, as magnum's fixer does. Claude Code compacts a full conversation
// by itself in the middle of a turn and can lose the finding it was fixing,
// so before a next cycle's prompt the lane reads how full the resumed
// fixer's context is from its pane's status line (the kind's
// context_pattern) and, at or above [pipeline] fix_compact_at, has it
// compact between two turns; one still that full afterwards, or whose
// /compact did not finish, starts fresh in its pane: the fix prompt carries
// the findings anyway. A fixer resumed from a park draws its status line
// only some time after the resume, so its pane is read once a tick until a
// figure shows, for fixContextAwait from the resume at most, once per PR
// until a figure is read (the mark in loop.json, which every loop on the PR
// keeps); a pane that shows no figure leaves the fixer as it is and warns
// once per PR. A fixer that was live before the cycle is read once, and a
// fixer started fresh (nothing to resume) is never read.
//
// The engine compacts inside one job, blocking for the figure and for
// /compact; the factory's tick must not block (the reviewer's B1 on
// T4a.2b), so the compaction runs across ticks in phase fixing under the
// lease, after the start's fresh read of the owner row and before the
// cycle's prompt, and the turn's record (turn.json, state resuming)
// records each step before it acts: since when the figure is awaited, when
// /compact was sent (from which figure), when the fresh start began, and
// that the fixer is ready for its prompt. /compact runs off the loop
// (agents.Manager.Compact waits for its turn's end); a restart that cut it
// sends no second one, and sends no prompt while the pane still compacts:
// it reads the pane once a tick until the agent is idle (at most
// agents.CompactTimeout from the send), then reads the figure it left. A
// pause of the fixer's kind holds every step (the cycle waits, its lease
// renewed), and its span does not count toward the wait for the figure;
// the turn's own time starts at its prompt. A prompt refused because the
// fixer's pane acts as another identity than its fix identity now (a
// restart during that wait brought a change of it) renews the pane once
// and goes on (renewTurn).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixContextAwait is how long a next cycle waits for the context figure of
// the fixer it resumed from a park (the engine's fixContextAwait): Claude
// Code draws its status line some time after the resume. The lane reads
// the pane once a tick within it.
const fixContextAwait = time.Minute

// fixerResume is a next cycle's fixer brought back (Runtime.ResumeFixer)
// before its prompt, and its compaction, each step recorded before it acts
// (the file's doc): Since, when the cycle brought it back (the figure is
// awaited from then, a pause's span added; Paused, since when a pause holds
// it); Resumed, its conversation went on (false: nothing to resume, and it
// started fresh); Live, its session was live before the cycle (read once); Await, its
// figure is awaited (resumed from a park, while the PR's warning is not
// remembered); From, the figure that asked for /compact, and Sent when it
// was sent; Fresh, when its fresh start began, Why and Words what it says;
// Done, the fixer is ready for the cycle's prompt; Renewing, its pane is
// renewed for the cycle's prompt, refused as another identity's, from the
// identity RenewedFrom (renewTurn, recorded before the renewal acts), and
// Renewed, that renewal acted (the record resumeTurn writes once
// Runtime.ResumeFixer brought the fixer back; R3-P3-1 of T4a.2c's review).
type fixerResume struct {
	Since       time.Time `json:"since"`
	Resumed     bool      `json:"resumed,omitempty"`
	Live        bool      `json:"live,omitempty"`
	Await       bool      `json:"await,omitempty"`
	Paused      time.Time `json:"paused,omitzero"`
	From        int       `json:"from,omitempty"`
	Sent        time.Time `json:"sent,omitzero"`
	Fresh       time.Time `json:"fresh,omitzero"`
	Why         string    `json:"why,omitempty"`
	Words       string    `json:"words,omitempty"`
	Done        bool      `json:"done,omitempty"`
	Renewing    bool      `json:"renewing,omitempty"`
	Renewed     bool      `json:"renewed,omitempty"`
	RenewedFrom string    `json:"renewed_from,omitempty"`
}

// fixCompaction is a /compact of a fixer that runs off the loop (goCompact):
// done closes when it ended, with its error and the fixer's pane read after
// it (or why that read failed).
type fixCompaction struct {
	done    chan struct{}
	err     error
	pane    runtime.FixerPane
	readErr error
}

// compactOn reports whether a resumed fixer of agent kind is compacted at
// all: [pipeline] fix_compact_at is on and the kind reads a figure
// (context_pattern).
func (e *Engine) compactOn(kind string) bool {
	k, ok := e.cfg.KindSpec(kind)
	return e.cfg.Pipeline.FixCompactAt > 0 && ok && k.ContextPattern != ""
}

// resumeTurn starts the turn of PR work w's next cycle, in checkout fc, as
// run: the loop's fixer brought back (Runtime.ResumeFixer; a pane of
// another identity parked first, fix.pane_renewed), the turn recorded in
// state resuming, then its compaction and prompt (tendResume). A bring-back
// that waits (a pause, the drain) is tried at the next tick; one that fails
// ends the loop before its fixer's turn. renewed is the renewal its prompt
// asked for (renewTurn; nil at the cycle's start): the new record, written
// once the bring-back acted, says it acted (Renewed), and a bring-back that
// waits leaves renewTurn's record, which says only that it was asked
// (Renewing), so the next refusal renews again.
func (e *Engine) resumeTurn(ctx context.Context, w registry.PRWork, run *fixRun, fc FixCheckout, renewed *fixerResume) {
	res, err := e.d.Runtime.ResumeFixer(ctx, runtime.FixerResume{Work: w.ID, Key: workKey(w), Checkout: fc.Path, Env: e.fixerEnv(run, fc),
		Role: run.role})
	var wait *runtime.WaitError
	switch {
	case errors.As(err, &wait) || errors.Is(err, runtime.ErrDraining):
		e.turnWaits(ctx, w, "resume", "the fixer's resume waits", err)
		return
	case err != nil:
		e.failFix(ctx, w, "its fixer could not be brought back: "+err.Error(), true)
		return
	}
	if res.Renewed {
		e.paneRenewed(ctx, w, run)
	}
	c := &fixerResume{Since: e.now().UTC(), Resumed: res.Resumed, Live: res.Live}
	if renewed != nil { // its pane renewed for its prompt, and the renewal acted: refused again, the turn fails (renewTurn)
		c.Renewing, c.Renewed, c.RenewedFrom = true, true, renewed.RenewedFrom
	}
	switch {
	case !res.Resumed || !e.compactOn(run.role.AgentKind()): // a fresh fixer is never compacted, nor a kind that shows no figure
		c.Done = true
	default:
		c.Await = !res.Live && e.loopOf(w).ContextUnknown.IsZero()
	}
	turn := fixerTurn{Work: w.ID, Cycle: w.Cycle, Checkout: fc.Name, CheckoutPath: fc.Path, HeadBefore: fc.Head, Identity: run.role.Identity,
		Timeout: e.turnTime(w, run.role.Timeout.Duration), State: turnResuming, Resume: c}
	if err := e.writeTurn(w, turn); err != nil {
		e.fixNote(ctx, w, "turn record", "its turn's record cannot be written ("+err.Error()+"): the cycle waits")
		return
	}
	delete(e.fixNotes, w.ID)
	e.outageOver(w)
	e.tendResume(ctx, w, turn)
}

// paneRenewed says that the fixer's pane of PR work w acted as another
// identity than run's and was parked before the cycle (fix.pane_renewed:
// the identity, never the env).
func (e *Engine) paneRenewed(ctx context.Context, w registry.PRWork, run *fixRun) {
	e.event(ctx, w.TaskID, "fix.pane_renewed", registry.PhaseInfo, fmt.Sprintf("%s: the fixer's pane acted as another identity: parked it, and "+
		"cycle %d runs the fixer in a new pane as %s", workKey(w), w.Cycle, run.role.Identity))
}

// tendResume tends the turn t of PR work w whose fixer the cycle brought
// back (state resuming): under the kind's pause it waits, its wait for the
// figure stopped; then the compaction's next step (compactStep), and once
// the fixer is ready, the cycle's prompt (promptTurn).
func (e *Engine) tendResume(ctx context.Context, w registry.PRWork, t fixerTurn) {
	run, why := e.fixRunOf(ctx, w)
	if why != "" {
		e.failTurn(ctx, w, t, "the fixer's turn could not start: "+why)
		return
	}
	c := t.Resume
	if c == nil { // a record from before the steps: the fixer is as it is
		c = &fixerResume{Done: true}
		t.Resume = c
	}
	now := e.now().UTC()
	if p := e.d.Runtime.Paused(run.role.AgentKind()); p != nil {
		if c.Paused.IsZero() {
			c.Paused = now
			e.saveTurn(w, t)
			e.outageOver(w) // fix_outage_wait.go: it waits out its pause now
		}
		e.refreshFixer(ctx, w, t)
		e.fixNote(ctx, w, "paused", fmt.Sprintf("the fixer's cycle waits out its pause (%s) before its prompt: its time does not run", p.Error()))
		return
	}
	if !c.Paused.IsZero() { // the pause is over: its span does not count toward the wait
		c.Since, c.Paused = c.Since.Add(now.Sub(c.Paused)), time.Time{}
		e.saveTurn(w, t)
	}
	e.refreshFixer(ctx, w, t)
	if !c.Done && !e.compactStep(ctx, w, run, &t) {
		return
	}
	e.promptTurn(ctx, w, run, t)
}

// compactStep takes the compaction of turn t's resumed fixer one step on
// (the file's doc) and reports whether the fixer is ready for its prompt:
// the figure (read once a tick while it is awaited), then /compact (off the
// loop) and the figure it left, then a fresh start when it is still too
// full or the compaction did not finish. A session that is gone ends the
// loop as failed; any other read that fails leaves the fixer as it is, as
// the engine's.
func (e *Engine) compactStep(ctx context.Context, w registry.PRWork, run *fixRun, t *fixerTurn) bool {
	c, at, now := t.Resume, e.cfg.Pipeline.FixCompactAt, e.now()
	switch {
	case !c.Fresh.IsZero():
		return e.freshStep(ctx, w, run, t)
	case !c.Sent.IsZero():
		return e.compactedStep(ctx, w, run, t)
	}
	p, err := e.d.Runtime.FixerPane(ctx, w.ID, run.role.Name)
	switch {
	case errors.Is(err, runtime.ErrFixerGone):
		e.failTurn(ctx, w, *t, "the fixer's turn failed: its session is gone")
		return false
	case err != nil:
		e.log.Warn("fix lane: read the resumed fixer's context; it goes on as it is", "work", w.ID, "err", err)
		return e.ready(w, t)
	case !p.Shown && c.Await && now.Sub(c.Since) < fixContextAwait:
		e.fixNote(ctx, w, "context", fmt.Sprintf("the fixer resumed for cycle %d has not drawn its context figure yet: the lane reads its pane "+
			"once a tick, for %s at most", w.Cycle, textx.DurationWords(fixContextAwait)))
		return false
	case !p.Shown:
		e.warnContextUnknown(ctx, w, run, c.Await)
		return e.ready(w, t)
	}
	e.forgetContextUnknown(w)
	if p.Used < at {
		return e.ready(w, t)
	}
	c.From, c.Sent = p.Used, now.UTC()
	if err := e.writeTurn(w, *t); err != nil { // recorded before it is sent: a restart sends no second one
		e.fixNote(ctx, w, "turn record", "its turn's record cannot be written ("+err.Error()+"): the compaction waits")
		return false
	}
	e.goCompact(w, run.role.Name)
	e.fixNote(ctx, w, "compacting", fmt.Sprintf("the fixer compacts its conversation before cycle %d: its context is at %d%% (fix_compact_at %d)",
		w.Cycle, p.Used, at))
	return false
}

// ready records that turn t's resumed fixer is ready for its prompt.
func (e *Engine) ready(w registry.PRWork, t *fixerTurn) bool {
	t.Resume.Done = true
	if err := e.writeTurn(w, *t); err != nil {
		e.log.Warn("fix lane: record a fixer ready for its prompt", "work", w.ID, "err", err)
		return false
	}
	return true
}

// compactedStep reads the end of turn t's /compact: the job off the loop of
// this daemon (its error and the pane after it), else, after a restart that
// cut it, the pane once a tick until its agent is idle again (no /compact
// is sent twice, no prompt goes into a pane that still compacts; past
// agents.CompactTimeout from the send it did not finish). Then, as the
// engine decides: a compaction that did not finish, or a figure still at or
// above the key, starts the fixer fresh (recorded before it acts); one that
// ended with no figure keeps the session (fix.compacted from the figure
// before it, and the warning once); else fix.compacted from N% to M%.
func (e *Engine) compactedStep(ctx context.Context, w registry.PRWork, run *fixRun, t *fixerTurn) bool {
	c, at, now := t.Resume, e.cfg.Pipeline.FixCompactAt, e.now()
	var cerr error
	var p runtime.FixerPane
	job, running := e.compaction(w.ID)
	switch {
	case running:
		return false // fix.waits said it at the send
	case job != nil:
		e.dropCompaction(w.ID)
		cerr, p = job.err, job.pane
		if cerr == nil && job.readErr != nil {
			p = runtime.FixerPane{} // a read that failed shows no figure
		}
	default:
		var err error
		if p, err = e.d.Runtime.FixerPane(ctx, w.ID, run.role.Name); errors.Is(err, runtime.ErrFixerGone) {
			e.failTurn(ctx, w, *t, "the fixer's turn failed: its session is gone")
			return false
		}
		switch {
		case err == nil && p.Idle:
		case now.Sub(c.Sent) < agents.CompactTimeout:
			e.fixNote(ctx, w, "compacting", fmt.Sprintf("the fixer's /compact before cycle %d may still run: its pane is read once a tick "+
				"until its agent is idle, for %s from the send at most", w.Cycle, textx.DurationWords(agents.CompactTimeout)))
			return false
		default:
			cerr = fmt.Errorf("not idle again after %s", textx.DurationWords(agents.CompactTimeout))
		}
	}
	from := c.From
	switch {
	case cerr != nil:
		return e.beginFresh(ctx, w, run, t, fmt.Sprintf("its context was at %d%% and /compact did not finish: %v (fix_compact_at %d)", from,
			cerr, at), "/compact failed")
	case !p.Shown: // the compaction ended: the session goes on, and the missing figure warns once
		t.Context, c.Done = fmt.Sprintf("compacted from %d%%", from), true
		if !e.recorded(ctx, w, *t) {
			return false
		}
		e.warnContextUnknown(ctx, w, run, false)
		e.event(ctx, w.TaskID, "fix.compacted", registry.PhaseInfo, fmt.Sprintf("%s: %s compacted its conversation before cycle %d: its "+
			"context was at %d%%, and its pane shows no figure after /compact (fix_compact_at %d)", workKey(w), run.role.Name, w.Cycle, from, at))
		return true
	case p.Used >= at:
		return e.beginFresh(ctx, w, run, t, fmt.Sprintf("its context was at %d%% after /compact (%d%% before; fix_compact_at %d)", p.Used, from,
			at), fmt.Sprintf("%d%% after /compact", p.Used))
	}
	t.Context, c.Done = fmt.Sprintf("compacted %d%% → %d%%", from, p.Used), true
	if !e.recorded(ctx, w, *t) {
		return false
	}
	e.event(ctx, w.TaskID, "fix.compacted", registry.PhaseInfo, fmt.Sprintf("%s: %s compacted its conversation before cycle %d: its context "+
		"went from %d%% to %d%% (fix_compact_at %d)", workKey(w), run.role.Name, w.Cycle, from, p.Used, at))
	return true
}

// recorded writes turn t, saying so when it cannot (the step is taken
// again at the next tick).
func (e *Engine) recorded(ctx context.Context, w registry.PRWork, t fixerTurn) bool {
	if err := e.writeTurn(w, t); err != nil {
		e.fixNote(ctx, w, "turn record", "its turn's record cannot be written ("+err.Error()+"): the compaction waits")
		return false
	}
	return true
}

// beginFresh records that turn t's fixer starts fresh, for why (words for
// the record's context), before the fresh start (freshStep).
func (e *Engine) beginFresh(ctx context.Context, w registry.PRWork, run *fixRun, t *fixerTurn, why, words string) bool {
	t.Resume.Fresh, t.Resume.Why, t.Resume.Words = e.now().UTC(), why, words
	if !e.recorded(ctx, w, *t) {
		return false
	}
	return e.freshStep(ctx, w, run, t)
}

// freshStep starts turn t's fixer fresh in its pane (Runtime.FreshFixer):
// fix.fresh_session with why, and the record's context "fresh session
// (<words>)". A fixer that does not quit (it works, a dialog holds it) goes
// on in its conversation, logged, as the engine's; a fresh start that
// fails ends the loop as failed.
func (e *Engine) freshStep(ctx context.Context, w registry.PRWork, run *fixRun, t *fixerTurn) bool {
	c := t.Resume
	fresh, err := e.d.Runtime.FreshFixer(ctx, w.ID, run.role)
	if err != nil {
		e.failTurn(ctx, w, *t, "the fixer's turn failed: its fixer could not start fresh: "+err.Error())
		return false
	}
	if !fresh {
		e.log.Warn("fix lane: the fixer could not be quit for a fresh session; it goes on in its conversation", "work", w.ID, "why", c.Why)
		return e.ready(w, t)
	}
	t.Context, c.Done = "fresh session ("+c.Words+")", true
	if !e.recorded(ctx, w, *t) {
		return false
	}
	e.event(ctx, w.TaskID, "fix.fresh_session", registry.PhaseInfo, fmt.Sprintf("%s: %s starts cycle %d in a fresh session: %s", workKey(w),
		run.role.Name, w.Cycle, c.Why))
	return true
}

// goCompact runs the /compact of the fixer (role) of PR work w off the loop
// (Runtime.CompactFixer, which waits for its turn's end), then reads the
// pane it left; the next tick reads the result (compaction).
func (e *Engine) goCompact(w registry.PRWork, role string) {
	job := &fixCompaction{done: make(chan struct{})}
	e.claimMu.Lock()
	e.fixCompacts[w.ID] = job
	e.claimMu.Unlock()
	e.goBackground("the compaction of the fixer of "+workKey(w), func(ctx context.Context) {
		defer close(job.done)
		job.err = e.d.Runtime.CompactFixer(ctx, w.ID, role)
		if job.err == nil {
			job.pane, job.readErr = e.d.Runtime.FixerPane(ctx, w.ID, role)
		}
	})
}

// compaction is the /compact of PR work w's fixer this daemon runs: nil
// for none, running while it runs.
func (e *Engine) compaction(id int64) (job *fixCompaction, running bool) {
	e.claimMu.Lock()
	job = e.fixCompacts[id]
	e.claimMu.Unlock()
	if job == nil {
		return nil, false
	}
	select {
	case <-job.done:
		return job, false
	default:
		return job, true
	}
}

// dropCompaction forgets PR work id's /compact (its loop ended, or its end
// was read).
func (e *Engine) dropCompaction(id int64) {
	e.claimMu.Lock()
	delete(e.fixCompacts, id)
	e.claimMu.Unlock()
}

// warnContextUnknown records fix.context_unknown the first time the PR's
// fixer pane shows no context figure (the loop's record's ContextUnknown,
// in the PR work's folder: the reviewer's B3 on T4a.2b, never magnum's KV),
// naming the wait when the figure was awaited after a resume (awaited);
// later cycles, after a restart and in later loops too, say nothing more
// until a figure is read (forgetContextUnknown). The fixer goes on in its
// conversation either way.
func (e *Engine) warnContextUnknown(ctx context.Context, w registry.PRWork, run *fixRun, awaited bool) {
	l := e.loopOf(w)
	if !l.ContextUnknown.IsZero() {
		return
	}
	l.ContextUnknown = e.now().UTC()
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: remember a fixer pane with no context figure", "work", w.ID, "err", err)
	}
	within := ""
	if awaited {
		within = fmt.Sprintf(" within %ds of its resume", int(fixContextAwait/time.Second))
	}
	kind := run.role.AgentKind()
	e.event(ctx, w.TaskID, "fix.context_unknown", registry.PhaseInfo, fmt.Sprintf("%s: %s's pane shows no context figure that [kinds.%s] "+
		"context_pattern reads%s, so the factory cannot tell how full its conversation is and resumes it as it is (fix_compact_at %d; said "+
		"once for this PR)", workKey(w), run.role.Name, kind, within, e.cfg.Pipeline.FixCompactAt))
}

// forgetContextUnknown forgets the PR's warning once a figure is read, so a
// later miss waits again and warns again.
func (e *Engine) forgetContextUnknown(w registry.PRWork) {
	l, ok, err := e.readLoop(w)
	if err != nil || !ok || l.ContextUnknown.IsZero() {
		return
	}
	l.ContextUnknown = time.Time{}
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: forget a fixer pane's missing context figure", "work", w.ID, "err", err)
	}
}

// promptTurn sends the cycle's fix prompt to turn t's fixer, which the
// cycle brought back and readied (Runtime.PromptFixer), its run recorded in
// the turn before the prompt goes out, with magnum's review placed beside
// its report as at every start (the reviewer's B2 on T4a.2b); the turn's
// time starts there. Its env is the cycle's, as the resume's (the
// checkout's, turnCheckout), which the identity its pane should act as is
// read from: a pane of another identity gets no prompt and is renewed
// (renewTurn), and the run's record names the identity the prompt went as
// (the turn's own record may still name the old one, when a restart cut
// the record after a renewal that acted), whose App token the turn
// refreshes. A prompt that waits (a pause, the drain) is tried at the next
// tick, and reads nothing on GitHub until it goes out (the other reviewers'
// items are read in the run's record, after PromptFixer's holds; below the
// floor it waits before PromptFixer: threadsWait); a fixer whose session is
// gone, or a prompt that failed, ends the loop as failed.
func (e *Engine) promptTurn(ctx context.Context, w registry.PRWork, run *fixRun, t fixerTurn) {
	if e.threadsWait(ctx, w, "its prompt") { // the prompt reads the other reviewers' items as the poll identity
		return
	}
	fc := e.turnCheckout(w, t)
	l := e.loopOf(w)
	in, local := e.holdInput(e.fixerInput(w, run, fc, false), t.HeadBefore) // fix_local.go: its push held for the cycle's local review
	turn, err := e.d.Runtime.PromptFixer(ctx, runtime.FixerStart{Work: w.ID, Key: workKey(w), Env: e.fixerEnv(run, fc), Role: run.role,
		Cycle: w.Cycle, Input: in, External: fixwork.ExternalFile, Notes: e.notesOf(w), Record: func(ctx context.Context, r store.Run) error {
			read := e.readExternal(ctx, w, run.pr, l) // fix_external.go: read once the prompt goes out
			if err := e.othersWait(ctx, w, read, "its prompt"); err != nil {
				return err // rate limited: no prompt without the other reviewers' items
			}
			next := t
			next.Run, next.Report, next.Started, next.State = r.ID, store.Deref(r.ReportPath), e.now(), turnRunning
			next.Identity = run.role.Identity
			next.Local = local
			e.placeReview(w, run, next.Report)
			if _, err := e.handOthers(ctx, w, run, l, read, next.Report); err != nil {
				return err // fix_reversal.go: no prompt without the threads the loop holds
			}
			return e.writeTurn(w, next)
		}})
	var wait *runtime.WaitError
	switch {
	case errors.As(err, &wait) || errors.Is(err, runtime.ErrDraining):
		e.turnWaits(ctx, w, "prompt", "the fixer's prompt waits", err)
		return
	case errors.Is(err, runtime.ErrFixerGone):
		e.failTurn(ctx, w, t, "the fixer's turn failed: its session is gone")
		return
	case errors.Is(err, runtime.ErrFixerIdentity): // R-P3-1 of T4a.2b's review: never a prompt as the old identity
		e.renewTurn(ctx, w, run, t)
		return
	case err != nil:
		e.failTurn(ctx, w, t, "the fixer's turn failed: its prompt did not go out: "+err.Error())
		return
	}
	e.turnStarted(ctx, w, run, fc, turn.Run, resumeWords(t))
}

// renewTurn renews the pane of turn t's fixer, whose prompt was refused as
// another identity's than its fix identity now (R-P3-1 of T4a.2b's review:
// the watch's fix_identity or the App's user_id changed while the cycle
// waited before its prompt, which a restart brings). No prompt went out, so
// the cycle has lost nothing (unlike a paused turn's, B5, which fails): the
// lane brings the fixer back again (resumeTurn: the old pane parked, the
// conversation resumed in a new pane as the identity now, in the env of the
// turn's checkout, fix.pane_renewed), and the cycle goes on, the renewed
// pane's figure read again (the reviewer's C3). The renewal is bounded (the
// reviewer's C2): it is recorded in the turn before it acts (Renewing), the
// record resumeTurn writes once Runtime.ResumeFixer acted says it acted
// (Renewed), and a refusal after a renewal that acted ends the turn as
// failed, naming both identities, with no second park. A refusal with the
// renewal only asked (its resume waited: the drain, a hold, a new pause;
// or a restart cut it before the park) renews again (R3-P3-1 of T4a.2c's
// review): ResumeFixer parks only a live pane of another identity, so a
// renewal that never acted parks once, and one a restart cut after it
// acted finds the pane acting as the identity now, whose prompt goes out.
func (e *Engine) renewTurn(ctx context.Context, w registry.PRWork, run *fixRun, t fixerTurn) {
	c := t.Resume
	if c.Renewed {
		e.failTurn(ctx, w, t, fmt.Sprintf("the fixer's turn failed: its pane was renewed from %s as %s before cycle %d's prompt and still acts "+
			"as another identity: the prompt was not sent, and the pane is not renewed twice", c.RenewedFrom, run.role.Identity, w.Cycle))
		return
	}
	if !c.Renewing {
		c.Renewing, c.RenewedFrom = true, t.Identity
	}
	if err := e.writeTurn(w, t); err != nil { // recorded before it acts: a restart knows the renewal was asked
		e.fixNote(ctx, w, "turn record", "its turn's record cannot be written ("+err.Error()+"): the renewal of its pane waits")
		return
	}
	e.resumeTurn(ctx, w, run, e.turnCheckout(w, t), c)
}

// turnCheckout is the checkout of PR work w's turn t as its claim gave it:
// the turn's record of it, with a fix copy's env rendered again from its
// repository's [[factory.repo]] as the claim renders it (copyOf), which the
// record does not keep and a restart drops from this daemon's memory, so a
// pane made after the claim (renewTurn's) works in the copy as the claim's
// did; a per-PR checkout has none.
func (e *Engine) turnCheckout(w registry.PRWork, t fixerTurn) FixCheckout {
	fc := FixCheckout{Name: t.Checkout, Path: t.CheckoutPath, Head: t.HeadBefore}
	repo, ok := e.cfg.FactoryRepo(w.Repo)
	if !ok {
		return fc
	}
	if n, ok := copyNumber(repo, t.Checkout); ok {
		cp := copyOf(repo, store.Slot{Name: t.Checkout, Path: t.CheckoutPath}, n)
		fc.Number, fc.Port, fc.Env = n, cp.Port, cp.Env
	}
	return fc
}

// resumeWords says how a next cycle's turn t found its fixer, for its
// fix.start: its conversation goes on (compacted, when it was), a fresh
// session after its compaction, or a fresh one with nothing to resume.
func resumeWords(t fixerTurn) string {
	switch c := t.Resume; {
	case c != nil && !c.Resumed:
		return "a fresh session: nothing of its conversation to resume"
	case strings.HasPrefix(t.Context, "fresh session"):
		return "a " + t.Context
	case t.Context != "":
		return "its conversation goes on, " + t.Context
	}
	return "its conversation goes on"
}

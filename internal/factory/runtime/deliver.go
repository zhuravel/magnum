package runtime

// Sending a prompt and settling its delivery. Send writes the ledger entry
// before Submit and settles it from what Submit says: refused before the
// prompt left (a human in the pane, no session) is no, acked is yes, and a
// prompt herdr may have typed without an ack (stalled, timed out, cut short)
// stays unknown. Reconcile settles an unknown entry from the agent's
// transcript: the prompt's hash in a turn after it was sent is yes; no is
// only proven by two reads RedeliverAfter apart that find no such turn in a
// transcript written past the prompt, with the run never submitted and the
// session never prompted since. Until then nothing more goes to the role.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
)

// deliverySlack is how much earlier than its ledger entry a transcript may
// stamp a prompt (the CLI's clock and the daemon's are one machine's).
const deliverySlack = 5 * time.Second

// Send sends text to role's agent in attempt a of task t (role as it runs:
// RunsAs) as a new run, and returns the run's id. The ledger entry, with
// the text scrubbed and its hash, is written before the prompt leaves. It
// refuses without sending: a drain for a reboot (Deps.MayPrompt) and a
// pause of the role's kind (each a *WaitError), an
// entry of the role whose delivery is unknown (ErrDeliveryUnknown), the
// operator typing in the pane (ErrOperatorInPane), a loop without
// progress whose steps ran out (ErrNoProgress, with EventNoProgress at the
// next Observe), and a Codex refusal (agents.ErrCodexRefused, with
// EventRefused at the next Observe): one in another Codex session of the
// task, read first (codexClear), or in the role's own session, read as the
// text is typed, which ends the run it made refused (refusedSend). Past
// MaxStagePrompts prompts in the stage, a context over
// MaxContext or the same failure SameFailures times, it first compacts the
// session, the next time starts a fresh session with the attempt's first
// prompt and text after it (returning that run), then refuses; a step that
// would compact or quit a pane the operator is in waits, ErrOperatorInPane.
// A role with no session at all, which no recovery brings back, is
// started again first (bringBack). A role a heal of the factory's
// herdr server holds (volume.go) waits for its relaunch on the fresh server,
// a *WaitError, or needs you, a *DeniedError; a first prompt herdr refuses
// because the agent is gone (agent_not_ready, agent_not_found) has the
// role's pane read for macOS's refusal of its copy (launchDenied).
func (r *Runtime) Send(ctx context.Context, t registry.Task, a registry.Attempt, role config.Role, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("send to %s: an empty prompt", role.Name)
	}
	if a.TaskID != t.ID {
		return "", fmt.Errorf("send to %s: attempt %s is not %s's", role.Name, a.ID, taskKey(t))
	}
	if err := r.mayPrompt(); err != nil { // drain.go: a drain for a reboot holds every new prompt
		return "", err
	}
	role, err := r.RunsAs(t, role)
	if err != nil {
		return "", err
	}
	if w := r.paused(role.AgentKind()); w != nil {
		return "", w
	}
	entries, err := r.reg.LedgerOf(ctx, t.ID)
	if err != nil {
		return "", fmt.Errorf("send to %s: %w", role.Name, err)
	}
	if e, ok := unknownOf(entries, role.Name); ok {
		return "", fmt.Errorf("send to %s: prompt %d: %w", role.Name, e.ID, ErrDeliveryUnknown)
	}
	pr, err := r.owner(ctx, t, a.ID)
	if err != nil {
		return "", err
	}
	st, err := r.stateFor(ctx, a.ID, role.Name)
	if err != nil {
		return "", fmt.Errorf("send to %s: %w", role.Name, err)
	}
	target := int64(0) // the role's live session: its own refusal ends the run this text makes (refusedSend)
	if s, ok := r.liveSession(ctx, st); ok {
		target = s.ID
	}
	if err := r.codexClear(ctx, t, role, target); err != nil { // refused.go: another Codex session of the task refused
		return "", fmt.Errorf("send to %s: %w", role.Name, err)
	}
	if err := r.healStep(ctx, t, a, st, pr); err != nil {
		return "", fmt.Errorf("send to %s: %w", role.Name, err)
	}
	back, done, err := r.bringBack(ctx, t, a, st, pr, text)
	if err != nil {
		return back, fmt.Errorf("send to %s: %w", role.Name, err)
	}
	if done {
		return back, nil
	}
	switch step, err := r.loopStep(ctx, t, a, role, pr, entries); {
	case err != nil:
		return "", err
	case step == loopFresh:
		return r.fromFiles(ctx, t, a, st, "a loop without progress", text)
	}
	kind := store.RunNudge
	if !hasPrompt(entries, a.ID, role.Name) {
		kind = store.RunInitial
	}
	id, err := r.send(ctx, t, a, role, pr, text, kind)
	if id != "" && kind == store.RunInitial {
		r.mu.Lock()
		st.first = text
		r.mu.Unlock()
		r.notePrompt(ctx, a, role, id)
	}
	if id == "" && kind == store.RunInitial && (herdr.IsCode(err, herdr.CodeAgentNotReady) || herdr.IsCode(err, herdr.CodeAgentNotFound)) {
		if s, ok := r.newestSession(ctx, pr.ID, role.Name); ok {
			if handled, herr := r.launchDenied(ctx, t, a, st, s); handled {
				return "", fmt.Errorf("send to %s: %w", role.Name, herr)
			}
		}
	}
	return id, err
}

// bringBack starts role st of task t again, in attempt a, before the
// caller's prompt text when the attempt launched it (launchedIn: a role it
// did not, a refused role's fallback, is its stage's to launch) and it has
// no session at all (none starting or live: parked, or lost) while nothing
// else brings one: a recovery under way (the watchdog's), or recoveries
// that ran out with no retry of yours since (EventLost or EventStuck has
// the task go to you; your retry after it starts them over). It starts
// only as a launch would (mayStart: the daemon's drain, the engine's holds,
// the kind's pause, the memory, Codex's budget, the CLI's login; Stagger
// apart at memory warn); you in the pane wait too. A role the factory
// parked (its newest session parked, its conversation resumable) is
// resumed, which no park charges to the lost-pane ladder; a lost one takes
// the next of its MaxRecoveries recoveries at once (the prompt is due: no
// wait), on their count (recoveriesUsed) and as recoveryStep chooses it: its
// conversation resumed before the last one, else a fresh session, which for
// a role that took no prompt yet is a relaunch; then the recoveries ran out
// (EventLost). After a resume or a relaunch the caller's prompt goes as it
// would after a launch (done false); a fresh session of a role that had
// prompts takes the attempt's first prompt with text after it (fromFiles),
// whose run comes back (done true).
func (r *Runtime) bringBack(ctx context.Context, t registry.Task, a registry.Attempt, st *roleState, pr store.PR,
	text string) (id string, done bool, err error) {
	if _, err := r.st.LiveSessionByPRRole(ctx, pr.ID, st.role.Name); !errors.Is(err, store.ErrNotFound) {
		return "", false, nil // a session, or a store that cannot tell: Submit says
	}
	if !r.launchedIn(ctx, a.ID, st.role.Name) {
		return "", false, nil
	}
	r.mu.Lock()
	ranOut, owned, at := st.lost || st.stuck, st.recovering || st.pending, st.ranOut
	r.mu.Unlock()
	switch {
	case owned, ranOut && !r.retriedSince(ctx, t.ID, at):
		return "", false, nil
	case ranOut: // your retry: the ladders start over
		r.mu.Lock()
		st.stuck, st.lost = false, false
		st.step = 0
		r.voidDue(st)
		r.mu.Unlock()
		r.noteStartOver(ctx, t, a, st.role.Name, "your retry") // a restart counts from here too
	}
	if err := r.mayRestart(ctx, t, st); err != nil {
		return "", true, err
	}
	stagger, err := r.mayStart(ctx, st.role)
	if err != nil {
		return "", true, err
	}
	resume, err := r.mgr.ResumeID(ctx, pr.ID, agents.Role(st.role.Name))
	if err != nil {
		return "", true, err
	}
	if s, ok := r.newestSession(ctx, pr.ID, st.role.Name); ok && s.State == store.SessionParked && resume != "" {
		r.log.Info("a parked role is resumed before its prompt", "task", t.ID, "role", st.role.Name)
		return "", false, r.startIn(ctx, t, a, st, pr, resume, stagger)
	}
	unprompted := !r.hadPrompt(ctx, t.ID, a.ID, st.role.Name)
	used := r.recoveriesUsed(ctx, st)
	r.mu.Lock()
	if used >= MaxRecoveries {
		r.mu.Unlock()
		r.emit("", r.lostEvent(t, a, st.role, errRecoveriesSpent{n: used}))
		return "", false, nil // Submit refuses: no session
	}
	n := used + 1
	step := recoveryStep(n, resume, unprompted)
	r.voidDue(st)
	r.mu.Unlock()
	r.log.Warn("a role with no session is started again before its prompt", "task", t.ID, "role", st.role.Name, "step", step)
	r.noteRecovery(ctx, t, a, st.role.Name, n, step, "it had no session when its prompt was due", false)
	switch step {
	case "resume":
		return "", false, r.startIn(ctx, t, a, st, pr, resume, stagger)
	case "relaunch":
		return "", false, r.startIn(ctx, t, a, st, pr, "", stagger)
	}
	id, err = r.fromFiles(ctx, t, a, st, "it had no session when its prompt was due", text)
	return id, true, err
}

// notePrompt records on role's RoleRun of attempt a the hash of the prompt
// file its first turn was rendered from (role as the stage runs it) once
// run, that turn's run, may have taken it, so an attempt a build without
// the hash launched gets it too. A later prompt (a nudge, your answers)
// renders no prompt file and keeps the hash the first turn ran on, whatever
// an install changed since.
func (r *Runtime) notePrompt(ctx context.Context, a registry.Attempt, role config.Role, run string) {
	if hash := r.promptHash(role); run != "" && hash != "" {
		r.record(ctx, registry.RoleRun{AttemptID: a.ID, Role: role.Name, PromptHash: hash})
	}
}

// hasPrompt reports whether the ledger holds a prompt to role in attempt
// that may have reached it.
func hasPrompt(entries []registry.LedgerEntry, attempt, role string) bool {
	for _, e := range entries {
		if e.AttemptID == attempt && e.Role == role && e.Delivered != registry.DeliveredNo {
			return true
		}
	}
	return false
}

// send is Send past its refusals: a new run of kind, its ledger entry, the
// prompt (agents.Manager.Submit) and the entry settled from what Submit
// says. The run's id comes back whenever the prompt may have left.
func (r *Runtime) send(ctx context.Context, t registry.Task, a registry.Attempt, role config.Role, pr store.PR, text, kind string) (string, error) {
	run, err := r.mgr.NewRun(ctx, pr, agents.Role(role.Name), kind, max(a.N, 1))
	if err != nil {
		return "", fmt.Errorf("send to %s: %w", role.Name, err)
	}
	e, err := r.reg.AppendLedger(ctx, registry.LedgerEntry{TaskID: t.ID, AttemptID: a.ID, Role: role.Name, RunID: run.ID,
		Hash: PromptHash(text), Text: ledgerText(text)})
	if err != nil {
		r.abandon(ctx, run.ID, "the ledger did not take the prompt")
		return "", fmt.Errorf("send to %s: %w", role.Name, err)
	}
	serr := r.mgr.Submit(ctx, run, text)
	verdict := registry.DeliveredUnknown
	cur, rerr := r.st.RunByID(context.WithoutCancel(ctx), run.ID)
	switch {
	case serr == nil:
		verdict = registry.DeliveredYes
	case neverSent(serr):
		verdict = registry.DeliveredNo
	case rerr == nil && (cur.State == store.RunWorking || cur.State == store.RunSubmitted && cur.Error == nil):
		verdict = registry.DeliveredYes // acked: working, or blocked once it was in
	default:
		// The delivery records tell a prompt never typed from one typed and
		// not proven (recorded). One they prove arrived has its run
		// submitted, as the transcript's proof does (reconcile): its own
		// update failed after the agent took the prompt.
		if verdict = r.recorded(ctx, run.ID, e.Hash); verdict == registry.DeliveredYes && rerr == nil {
			if s, ok := r.sessionOf(ctx, cur); ok {
				r.submitted(context.WithoutCancel(ctx), cur, s, r.now())
			}
		}
	}
	// Any other error may have come after herdr typed the prompt (the
	// connection closed while herdr waited for the agent to work, Submit's
	// own record failed after the prompt went out): unknown, for Reconcile.
	r.settle(ctx, e, verdict)
	switch {
	case r.refusedSend(ctx, run.ID, serr): // a session Codex refused content in: nothing typed, its refused end (refused.go)
	case verdict == registry.DeliveredNo && rerr == nil && cur.State == store.RunPending:
		r.abandon(ctx, run.ID, serr.Error())
	}
	if verdict != registry.DeliveredNo {
		r.sent(a.ID, role.Name)
	}
	switch {
	case serr == nil:
		return run.ID, nil
	case errors.Is(serr, agents.ErrHumanActive):
		return "", fmt.Errorf("send to %s: %w: %w", role.Name, ErrOperatorInPane, serr)
	case verdict == registry.DeliveredNo:
		return "", fmt.Errorf("send to %s: %w", role.Name, serr)
	}
	return run.ID, fmt.Errorf("send to %s: %w", role.Name, serr)
}

// neverSent reports whether a Submit (or Tell) error proves the prompt never
// left: the refusals Submit makes before it sends (no live session, the
// operator's cooldown, a judge's turn still ending, a shell role), a dial
// to herdr that failed (herdr.ErrUnavailable: the request was never
// written), and herdr's answers that it took nothing (agent_blocked:
// rejected before sending; agent_not_ready; agent_not_found). Nothing else
// is proof: herdr may have typed the prompt before the error.
func neverSent(err error) bool {
	for _, e := range []error{agents.ErrNoSession, agents.ErrHumanActive, agents.ErrBusy, agents.ErrNotAgent, agents.ErrCodexRefused,
		herdr.ErrUnavailable} {
		if errors.Is(err, e) {
			return true
		}
	}
	return herdr.IsCode(err, herdr.CodeAgentBlocked) || herdr.IsCode(err, herdr.CodeAgentNotReady) ||
		herdr.IsCode(err, herdr.CodeAgentNotFound)
}

// sent notes a new run of a role: the watchdog reads its progress afresh,
// through that run (a recovery that handed its runs over is no longer
// pending).
func (r *Runtime) sent(attempt, role string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.roles[roleKey{attempt, role}]; st != nil {
		st.sig, st.since, st.pending = "", time.Time{}, false
		r.voidDue(st) // a run went: a recovery that waited for its due time is void
	}
}

// abandon ends a run nobody waits for any more, and lets go of its prompts
// whose delivery is unknown (DeliveredAbandoned): the factory gave the run
// up, so the role goes on, and none of them is sent again.
func (r *Runtime) abandon(ctx context.Context, id, why string) {
	ctx = context.WithoutCancel(ctx)
	if !r.endRun(ctx, id, why) {
		return
	}
	run, err := r.st.RunByID(ctx, id)
	if err != nil {
		return
	}
	pr, err := r.st.PRByID(ctx, run.PRID)
	if err != nil {
		return
	}
	if _, err := r.letGoWhere(ctx, int64(pr.Number), func(e registry.LedgerEntry) bool { return e.RunID == id }); err != nil {
		r.log.Warn("let go of an abandoned run's prompts", "run", id, "err", err)
	}
}

// endRun moves run id, when it is in flight or ended, to abandoned with why;
// false when the store failed (a run already settled is no failure).
func (r *Runtime) endRun(ctx context.Context, id, why string) bool {
	if id == "" {
		return true
	}
	err := r.st.TransitionRun(context.WithoutCancel(ctx), id,
		[]string{store.RunPending, store.RunSubmitted, store.RunWorking, store.RunEnded}, store.RunAbandoned,
		func(u *store.RunUpdate) {
			u.Set("error", scrub.Text(why))
			u.Set("ended_at", r.now())
		})
	if err != nil && !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrNotFound) {
		r.log.Warn("abandon a run", "run", id, "err", err)
		return false
	}
	return true
}

// LetGo settles every prompt to role (as it runs) of task t whose delivery
// is unknown as abandoned: the operator looked at the pane
// (EventDeliveryUnknown). The role gets prompts again, none of those is
// sent a second time, and a run of theirs that was never submitted, and
// carries no prompt that arrived, is abandoned. It returns how many it
// settled.
func (r *Runtime) LetGo(ctx context.Context, t registry.Task, role string) (int, error) {
	return r.letGoWhere(ctx, t.ID, func(e registry.LedgerEntry) bool { return e.Role == role })
}

// letGoWhere settles task id's unknown entries that keep accepts as
// abandoned, and returns how many.
func (r *Runtime) letGoWhere(ctx context.Context, id int64, keep func(registry.LedgerEntry) bool) (int, error) {
	entries, err := r.reg.LedgerOf(ctx, id)
	if err != nil {
		return 0, fmt.Errorf("let go of the prompts of task %d: %w", id, err)
	}
	n := 0
	for _, e := range entries {
		if e.Delivered != registry.DeliveredUnknown || !keep(e) {
			continue
		}
		if err := r.reg.MarkDelivered(ctx, e.ID, registry.DeliveredAbandoned); err != nil {
			return n, fmt.Errorf("let go of prompt %d: %w", e.ID, err)
		}
		n++
		// Its delivery record, open, would hold the role's next prompt
		// where the records decide: you let it go.
		r.mgr.SettleRunDelivery(ctx, e.RunID, e.Hash, store.DeliveryAbandoned, store.ProofOperator)
		r.mu.Lock()
		delete(r.misses, e.ID)
		delete(r.once, unknownKey(e.ID))
		r.mu.Unlock()
		if r.heldOnly(ctx, e, entries) {
			r.endRun(ctx, e.RunID, LetGoWhy) // left pending, it would hold Park and the active runs for good
		}
	}
	return n, nil
}

// heldOnly reports whether the run of entry e holds nothing but what is let
// go: it was never submitted, and no other entry of it is settled yes. A
// watchdog nudge rides on the live run it nudges, whose own prompt arrived:
// letting the nudge go must leave that run observed.
func (r *Runtime) heldOnly(ctx context.Context, e registry.LedgerEntry, entries []registry.LedgerEntry) bool {
	if e.RunID == "" {
		return false
	}
	for _, x := range entries {
		if x.ID != e.ID && x.RunID == e.RunID && x.Delivered == registry.DeliveredYes {
			return false
		}
	}
	run, err := r.st.RunByID(ctx, e.RunID)
	return err == nil && run.SubmittedAt == nil
}

// UnknownReason is the wait of task whose prompts to roles may or may not
// have arrived (EventDeliveryUnknown): it names every one, and the command
// that lets one go once you looked at its pane (`magnum factory let-go`).
func UnknownReason(task int64, roles ...string) string {
	letGo := fmt.Sprintf("`magnum factory let-go %d --role ", task)
	switch len(roles) {
	case 0:
		return "a prompt to an agent" + unknownOne + ", then let it go with " + letGo + "<role>`"
	case 1:
		return "a prompt to " + roles[0] + unknownOne + ", then let it go with " + letGo + roles[0] + "`"
	}
	names := strings.Join(roles[:len(roles)-1], ", ") + " and " + roles[len(roles)-1]
	return "prompts to " + names + unknownSome + ", then let each go with " + letGo + "<role>`"
}

// unknownOne and unknownSome are the middles of the wait of one unknown
// delivery and of several.
const (
	unknownOne  = " may or may not have arrived: look at its pane"
	unknownSome = " may or may not have arrived: look at their panes"
)

// IsUnknownReason reports whether a task's wait is UnknownReason's, as this
// build or an older one (whose wait named no command) wrote it.
func IsUnknownReason(what string) bool {
	return strings.HasPrefix(what, "a prompt to ") && strings.Contains(what, unknownOne) ||
		strings.HasPrefix(what, "prompts to ") && strings.Contains(what, unknownSome)
}

// LetGoWhy is why a run that held only prompts you let go (LetGo) was
// abandoned: its turn was never watched (RunState says it).
const LetGoWhy = "its prompt was let go"

func unknownKey(entry int64) string { return fmt.Sprintf("unknown:%d", entry) }

// ReconcileRecords settles the delivery records the factory's agents left
// open (agents.Manager.ReconcileDeliveries): the factory daemon's start
// does, before it reads the ledger's prompts of unknown delivery; the
// observe passes do it from then on.
func (r *Runtime) ReconcileRecords(ctx context.Context) error { return r.mgr.ReconcileDeliveries(ctx) }

// Reconcile settles the delivery of ledger entry e from its agent's
// transcript and returns the verdict (registry.DeliveredYes, DeliveredNo
// or DeliveredUnknown, or the stored DeliveredAbandoned of a prompt you let
// go). A turn holding the prompt's hash, stamped after it
// was sent, is yes: the entry is settled and a run still pending is marked
// submitted, so it is observed and never sent again. No needs proof: a
// read that finds no such turn, and another at least RedeliverAfter later
// that finds none either, in a transcript written past the prompt, with
// the run never submitted (pending, or failed before it was) and the
// session not prompted since. Every other case (no transcript, a run that
// went further) stays unknown.
func (r *Runtime) Reconcile(ctx context.Context, e registry.LedgerEntry) (string, error) {
	return r.reconcile(ctx, e, nil)
}

// reconcile is Reconcile with the user turns of the transcripts reads holds
// (an observe pass's: nil reads afresh).
func (r *Runtime) reconcile(ctx context.Context, e registry.LedgerEntry, reads turnReads) (string, error) {
	if e.Delivered != registry.DeliveredUnknown {
		return e.Delivered, nil
	}
	// The copy may be stale: the stored verdict (yes, no, or a prompt let go)
	// is the answer once there is one.
	if v, err := r.verdict(ctx, e); err != nil {
		return registry.DeliveredUnknown, fmt.Errorf("reconcile prompt %d: %w", e.ID, err)
	} else if v != registry.DeliveredUnknown {
		return v, nil
	}
	unknown := func() (string, error) {
		r.mu.Lock()
		delete(r.misses, e.ID)
		r.mu.Unlock()
		return registry.DeliveredUnknown, nil
	}
	run, err := r.st.RunByID(ctx, e.RunID)
	if errors.Is(err, store.ErrNotFound) {
		return unknown()
	}
	if err != nil {
		return registry.DeliveredUnknown, fmt.Errorf("reconcile prompt %d: %w", e.ID, err)
	}
	if r.recorded(ctx, run.ID, e.Hash) == registry.DeliveredNo {
		// The delivery records prove it was never typed: no transcript
		// read is needed.
		r.mu.Lock()
		delete(r.misses, e.ID)
		r.mu.Unlock()
		if v := r.settleTo(ctx, e, registry.DeliveredNo); v != registry.DeliveredNo {
			return v, nil
		}
		r.abandon(ctx, run.ID, "the prompt was never typed (its delivery record says so)")
		return registry.DeliveredNo, nil
	}
	s, ok := r.sessionOf(ctx, run)
	if !ok {
		return unknown()
	}
	path, err := r.mgr.TranscriptPath(ctx, s)
	if err != nil {
		return unknown()
	}
	at, found, last, err := r.findPrompt(reads, store.Deref(s.AgentKind), path, e.Sent.Add(-deliverySlack), e.Hash)
	if err != nil {
		return unknown()
	}
	if found {
		r.mu.Lock()
		delete(r.misses, e.ID)
		r.mu.Unlock()
		if v := r.settleTo(ctx, e, registry.DeliveredYes); v != registry.DeliveredYes {
			return v, nil // settled meanwhile (let go): that stands
		}
		r.submitted(ctx, run, s, at)
		return registry.DeliveredYes, nil
	}
	proof := (run.State == store.RunPending || run.State == store.RunFailed) && run.SubmittedAt == nil && last.After(e.Sent) &&
		(s.LastPromptAt == nil || !s.LastPromptAt.After(e.Sent))
	if !proof {
		return unknown()
	}
	now := r.now()
	r.mu.Lock()
	first, seen := r.misses[e.ID]
	if !seen {
		r.misses[e.ID] = now
	}
	r.mu.Unlock()
	if !seen || now.Sub(first) < RedeliverAfter {
		return registry.DeliveredUnknown, nil
	}
	r.mu.Lock()
	delete(r.misses, e.ID)
	r.mu.Unlock()
	if v := r.settleTo(ctx, e, registry.DeliveredNo); v != registry.DeliveredNo {
		return v, nil // settled meanwhile (let go): never a "no" to resend on
	}
	r.mgr.SettleRunDelivery(ctx, run.ID, e.Hash, store.DeliveryNo, store.ProofTranscript) // its record settles by the same proof
	r.abandon(ctx, run.ID, "the prompt never arrived (its transcript, read twice, has no such turn)")
	return registry.DeliveredNo, nil
}

// sessionOf is the session run went to: its own, else the role's newest
// session of the owner row.
func (r *Runtime) sessionOf(ctx context.Context, run store.Run) (store.Session, bool) {
	if run.SessionID != nil {
		if s, err := r.st.SessionByID(ctx, *run.SessionID); err == nil {
			return s, true
		}
	}
	ss, err := r.st.SessionsByPR(ctx, run.PRID)
	if err != nil {
		return store.Session{}, false
	}
	for _, s := range slices.Backward(ss) {
		if s.Role == run.Role {
			return s, true
		}
	}
	return store.Session{}, false
}

// submitted marks a run whose prompt the transcript shows arrived at at as
// submitted to session s, when it never was: still pending (the daemon
// stopped before Submit recorded it), or failed by an error that came after
// herdr typed it. From then on it is observed as any run in flight.
func (r *Runtime) submitted(ctx context.Context, run store.Run, s store.Session, at time.Time) {
	if run.SubmittedAt != nil || (run.State != store.RunPending && run.State != store.RunFailed) {
		return
	}
	err := r.st.TransitionRun(ctx, run.ID, []string{store.RunPending, store.RunFailed}, store.RunSubmitted, func(u *store.RunUpdate) {
		u.Set("session_id", s.ID)
		u.Set("submitted_at", at)
		u.Set("ended_at", nil)
	})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		r.log.Warn("mark a delivered prompt's run submitted", "run", run.ID, "err", err)
	}
}

// findPrompt looks for a turn with the prompt hash hash in the transcript
// at path of a session of kind, stamped at or after since (agents.FindPrompt,
// the delivery records' proof): its time, and the latest stamp of any line
// of the transcript. Its user turns are reads' when the pass read them
// already.
func (r *Runtime) findPrompt(reads turnReads, kind, path string, since time.Time, hash string) (at time.Time, found bool, last time.Time, err error) {
	turns, err := r.userTurns(reads, kind, path)
	if err != nil {
		return at, false, last, err
	}
	if turns == nil {
		turns = []agents.UserTurn{} // read: none, which FindPrompt must not read again
	}
	if at, found, err = agents.FindPrompt(kind, path, since, hash, turns); err != nil || found {
		return at, found, last, err
	}
	last, err = lastStamp(path)
	return at, false, last, err
}

// PruneDeliveries deletes the settled delivery records of the factory's
// agents store created more than keep ago (store.PruneDeliveries): the
// engine's maintenance, by [daemon] keep_events, as magnum's daemon
// prunes its registry's. The store's events stay.
func (r *Runtime) PruneDeliveries(ctx context.Context, keep time.Duration) (int64, error) {
	return r.st.PruneDeliveries(ctx, keep)
}

// recorded is the verdict the agents' delivery records give a prompt of
// hash typed within run runID whose send said nothing certain: DeliveredYes
// when they prove it arrived, DeliveredNo when they prove it was never
// typed where they decide (Rex, herdr-core: agents.Manager.RecordsDecide),
// else DeliveredUnknown. On herdr, whose records are shadow, only a proof
// counts: a record that says never typed may speak for a resend whose own
// record was not written (herdr types a text whose record fails), so it
// is unknown, as before the records.
func (r *Runtime) recorded(ctx context.Context, runID, hash string) string {
	t, err := r.mgr.Typed(ctx, runID, hash)
	switch {
	case err != nil:
		r.log.Warn("read a prompt's delivery records", "run", runID, "err", err)
	case t == agents.TypedProven:
		return registry.DeliveredYes
	case t == agents.TypedNever && r.mgr.RecordsDecide():
		return registry.DeliveredNo
	}
	return registry.DeliveredUnknown
}

// stamped is the part of a transcript line every reader here needs.
type stamped struct {
	Timestamp time.Time `json:"timestamp"`
}

// lastStamp is the latest timestamp of the lines of the transcript at path
// (the zero time when none has one): how far the CLI has written it.
func lastStamp(path string) (time.Time, error) {
	var last time.Time
	err := eachLine(path, func(line []byte) {
		var s stamped
		if json.Unmarshal(line, &s) == nil && s.Timestamp.After(last) {
			last = s.Timestamp
		}
	})
	return last, err
}

// eachLine calls fn with each line of the file at path (a half-written last
// line too).
func eachLine(path string, fn func(line []byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 64<<20)
	for sc.Scan() {
		fn(sc.Bytes())
	}
	return sc.Err()
}

// tokensSince counts the tokens session s used since since, by model, from
// its transcript at path: a Claude transcript's assistant messages (each
// message once: its input, output and cache tokens), a Codex rollout's
// token counts (the growth of its total, under the model its turn context
// names). nil when nothing is known.
func tokensSince(s store.Session, path string, since time.Time) map[string]int64 {
	out := map[string]int64{}
	switch store.Deref(s.AgentKind) {
	case agents.KindClaude:
		seen := map[string]bool{}
		_ = eachLine(path, func(line []byte) {
			if !strings.Contains(string(line), `"usage"`) {
				return
			}
			var e struct {
				Type      string    `json:"type"`
				Timestamp time.Time `json:"timestamp"`
				Message   struct {
					ID    string `json:"id"`
					Model string `json:"model"`
					Usage struct {
						Input       int64 `json:"input_tokens"`
						Output      int64 `json:"output_tokens"`
						CacheCreate int64 `json:"cache_creation_input_tokens"`
						CacheRead   int64 `json:"cache_read_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &e) != nil || e.Type != "assistant" || e.Timestamp.Before(since) || seen[e.Message.ID] {
				return
			}
			if e.Message.ID != "" {
				seen[e.Message.ID] = true
			}
			u := e.Message.Usage
			if n := u.Input + u.Output + u.CacheCreate + u.CacheRead; n > 0 {
				out[cmpModel(e.Message.Model)] += n
			}
		})
	case agents.KindCodex:
		model, base, total := "", int64(-1), int64(0)
		_ = eachLine(path, func(line []byte) {
			var e struct {
				Timestamp time.Time `json:"timestamp"`
				Payload   struct {
					Type  string `json:"type"`
					Model string `json:"model"`
					Info  *struct {
						Total struct {
							Tokens int64 `json:"total_tokens"`
						} `json:"total_token_usage"`
					} `json:"info"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &e) != nil {
				return
			}
			if e.Payload.Model != "" {
				model = e.Payload.Model
			}
			if e.Payload.Type != "token_count" || e.Payload.Info == nil {
				return
			}
			if e.Timestamp.Before(since) {
				base = e.Payload.Info.Total.Tokens
				return
			}
			if base < 0 {
				base = 0
			}
			total = e.Payload.Info.Total.Tokens
		})
		if n := total - max(base, 0); n > 0 {
			out[cmpModel(model)] = n
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cmpModel(m string) string {
	if m == "" {
		return agents.UnknownModel
	}
	return m
}

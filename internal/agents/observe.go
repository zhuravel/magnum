package agents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// ObservationKind is what one tick noticed about a session.
type ObservationKind string

// Observation kinds; "" means nothing to act on.
const (
	// ObsCompleted: a submitted/working run's agent was idle|done on
	// CompletionIdleTicks consecutive ticks. The run is now ended; verify it
	// (reports on disk, the judge's review on GitHub).
	ObsCompleted ObservationKind = "completed"
	// ObsHumanActive: the agent works with no magnum run in flight; prs.human_active_at
	// was set to now, so Submit refuses for daemon.human_cooldown.
	ObsHumanActive ObservationKind = "human_active"
	// ObsBlocked: the agent waits on a dialog magnum leaves to the human (a
	// role or kind with on_permission_prompt "wait", a dialog that is not a
	// recognised permission prompt, a run past MaxPromptDenies): tell the
	// human.
	ObsBlocked ObservationKind = "blocked"
	// ObsPromptDenied: the agent was blocked on a permission prompt during
	// one of magnum's runs and magnum answered No (this tick, or the tick
	// before while the screen catches up; see answerPermission); the human
	// is not needed.
	ObsPromptDenied ObservationKind = "prompt_denied"
	// ObsDenyContinued: the agent went idle after such a deny, during the
	// same run, and was sent its kind's after_deny_prompt (see
	// continueAfterDeny); the run goes on.
	ObsDenyContinued ObservationKind = "deny_continued"
	// ObsLost: the pane or the agent is gone; the session is now lost (its
	// session_id kept for ResumeID). Run carries the run that was in flight,
	// and Restart the restart of the pane server that ended the agent, when
	// one did (restart.go).
	ObsLost ObservationKind = "lost"
)

// EventHumanActive is recorded on the PR when an ObsHumanActive begins its
// cooldown (Observation.CooldownUntil; data: role, until).
const EventHumanActive = "agent.human_active"

// Observation is the result of one tick for one starting/live session.
type Observation struct {
	Kind    ObservationKind
	Role    Role
	PRID    int64
	Status  herdr.Status  // agent status this tick ("" for shell panes and missing agents; the decided state on a hint backend)
	Session store.Session // row after this tick's update
	Run     *store.Run    // newest run in flight for the session (completed run for ObsCompleted)
	// Background is the work an idle claude agent started in the background
	// during Run and left running, as its transcript shows (see
	// backgroundWait); while there is any, the run does not end.
	Background int
	// CooldownUntil is, for an ObsHumanActive that began the PR's cooldown
	// (its human_active_at was unset, or daemon.human_cooldown had passed
	// since), when that cooldown ends; zero when the tick only extended a
	// cooldown already running, and when human_cooldown is 0 (none).
	CooldownUntil time.Time
	// SecondReadingAt is, for an idle reading short of the gap (the
	// streak's first idle reading plus CompletionGap, or denyContinueGap
	// while a deny awaits its continuation, is still ahead) of a session
	// with a run in flight, when the reading that may end the run is due;
	// zero otherwise, a reading neither idle nor busy (herdr's "unknown")
	// included. The review daemon's observe clock takes its next reading
	// then.
	SecondReadingAt time.Time
	// Restart is, for an ObsLost, the restart of the pane server that ended
	// the session's agent (a hint backend's, which the terminal bridge
	// noticed: restart.go); nil for any other loss, and always on herdr.
	// Such a session is lost at the first pass that misses it, LostGrace or
	// not, and its conversation resumes in its own pane where the pane is
	// still there.
	Restart *PaneRestart
	// pane is the pane's own status on a hint backend, where Status is the
	// decided state (decided); "" on herdr, whose status Status is.
	pane herdr.Status
}

// paneStatus is the status the pane showed at o: its own on a hint
// backend, herdr's on herdr (the hooks' shadow compares with it).
func (o Observation) paneStatus() herdr.Status {
	if o.pane != "" {
		return o.pane
	}
	return o.Status
}

// Ended returns a channel that is closed when an observe pass next ends a
// run (ObsCompleted) or marks a session lost (ObsLost); a call after that
// returns a new one. A waiter takes it before it reads its run's row and
// selects on it beside its poll, so an end that comes between the read and
// the wait is not lost.
func (m *Manager) Ended() <-chan struct{} {
	m.endMu.Lock()
	defer m.endMu.Unlock()
	if m.endCh == nil {
		m.endCh = make(chan struct{})
	}
	return m.endCh
}

// wakeEnded closes the channel Ended handed out, if any (Ended).
func (m *Manager) wakeEnded() {
	m.endMu.Lock()
	defer m.endMu.Unlock()
	if m.endCh != nil {
		close(m.endCh)
		m.endCh = nil
	}
}

// LostGrace keeps an observe tick from judging a session lost from a
// snapshot that may predate its agent: a session whose started_at,
// agent_status_at or live mark (StartAgent, a rebind in Submit) is after, or
// within LostGrace before, the snapshot's capture time is left for the next
// tick. A round once failed on a judge marked lost in the second it started:
// the tick's snapshot was taken before StartAgent made the session live.
const LostGrace = 15 * time.Second

// Observe takes one herdr snapshot and runs ObserveSnapshotAt with the time
// it was taken. The daemon calls ObserveSnapshotAt itself, once per tick,
// with the snapshot that tick also counts working agents from, and
// ObserveRunsAt on its observe clock between the ticks while a run is in
// flight (polling is the completion signal).
func (m *Manager) Observe(ctx context.Context) ([]Observation, error) {
	at := m.now()
	snap, err := m.d.Herdr.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("agents: observe: %w", err)
	}
	return m.ObserveSnapshotAt(ctx, snap, at)
}

// ObserveSnapshot is ObserveSnapshotAt with the capture time now (a
// snapshot of unknown age).
func (m *Manager) ObserveSnapshot(ctx context.Context, snap herdr.Snapshot) ([]Observation, error) {
	return m.ObserveSnapshotAt(ctx, snap, m.now())
}

// ObserveSnapshotAt updates every starting/live session from snap, taken at
// capturedAt (read the clock before herdr's snapshot call), and returns one
// Observation per session:
//
//   - agent found (by name, else by pane): status/status_at stored; idle|done
//     increments idle_ticks, working|blocked resets it; a newly reported
//     agent_session.value becomes session_id; a starting session becomes live.
//     working + a submitted run -> run working (working_seen_at).
//     idle_ticks >= CompletionIdleTicks, this reading CompletionGap or more
//     after the streak's first (see idleStreak; denyContinueGap while a deny
//     awaits its continuation, endGap), + a submitted/working run ->
//     run ended, ObsCompleted, and Ended's channel closed; short of the gap,
//     SecondReadingAt says when the reading that may end it is due.
//     working with no pending/submitted/working run (outside a short grace
//     after start/prompt) -> ObsHumanActive (CooldownUntil set
//     when it begins the PR's cooldown), unless the agent is a claude agent
//     whose transcript shows no prompt typed into the pane after magnum's
//     last prompt to it (magnum's turn going on after esc cut it short, a
//     turn a task notification began; see humanTurn), a judge still
//     finishing the turn of a run the round settled on its result file (see
//     turnTail), or a session compacting on magnum's /compact (see
//     Compact). blocked -> ObsBlocked,
//     or ObsPromptDenied when a pending/submitted/working run is in flight,
//     the role's, else the kind's, on_permission_prompt is "deny" and the screen shows a
//     permission prompt, which is answered No (see answerPermission; never
//     without a run in flight, where the human may be driving the agent, so
//     an agent that resumes working after a deny is never human_active).
//     idle after such a deny, with that run still in flight and the agent
//     not seen working since -> the kind's after_deny_prompt is sent (see
//     continueAfterDeny), ObsDenyContinued, and the run does not end. A
//     claude agent working after a deny has not resumed: Claude Code ends
//     its turn on a No, and only its background work (a forked
//     /code-review) or the turn that work's notification begins keeps it
//     working, so its deny stays pending, and the message is sent as soon
//     as its transcript shows the turn cut by the rejection and the
//     composer is free (see denyPending); any other kind, and a claude
//     agent without a transcript to read, carried on by itself.
//     A claude agent idle with a submitted/working run whose transcript
//     shows background work started during the run still running, or a
//     task notification not answered yet, counts as working for completion
//     (idle_ticks 0, Background set; see backgroundWait), until the
//     pipeline tells it (Tell) to stop waiting for that work. A codex agent
//     idle with a submitted/working run whose rollout has no task_complete
//     (or turn_aborted) since the run and grew within RolloutGrowth counts
//     as working too (see codexTurnGoing).
//     An agent of a kind named by a rename command (codex), working on a
//     submitted/working run, whose terminal title lacks Title gets that
//     command (`/rename <Title>`) typed into its pane (at most once per call,
//     TitleAttempts per session row; see nameAgent).
//     A codex agent that herdr still reports without a session id, and
//     whose row has none, RecoverIDAfter after its start, gets the id of
//     its Codex rollout, when exactly one matches (see recoverSessionID);
//     herdr's id, when it comes, wins.
//     An agent that ends a turn magnum prompted (working, then idle) while
//     neither herdr nor its rollout gave a session id records
//     EventSessionIDMissing, once per kind and Manager (see
//     sessionIDMissing).
//   - live agent session without its agent, or any session whose pane is gone
//     -> session lost, ObsLost, and Ended's channel closed. A starting
//     session (agent not started yet) with its pane still present is left
//     alone, and so is a session that started or became live too close to
//     capturedAt (LostGrace).
func (m *Manager) ObserveSnapshotAt(ctx context.Context, snap herdr.Snapshot, capturedAt time.Time) ([]Observation, error) {
	return m.observeAt(ctx, snap, capturedAt, false)
}

// ObserveRunsAt is ObserveSnapshotAt for the sessions with a run submitted or
// at work alone: the review daemon's observe clock, there to see their turns
// end every few seconds, reads and writes no other session's row (a pass over
// them all would write each one's idle count as often); the tick's pass
// observes every session. It counts as an observe tick all the same
// (nextObserveTick).
func (m *Manager) ObserveRunsAt(ctx context.Context, snap herdr.Snapshot, capturedAt time.Time) ([]Observation, error) {
	return m.observeAt(ctx, snap, capturedAt, true)
}

// observeAt is ObserveSnapshotAt, or ObserveRunsAt when runsOnly.
// It holds the observe lock (obsMu), which Wake's looks take too: the
// observations of the looks since the last pass come first in its result,
// and a session a look read from a snapshot newer than snap is left alone.
func (m *Manager) observeAt(ctx context.Context, snap herdr.Snapshot, capturedAt time.Time, runsOnly bool) ([]Observation, error) {
	m.obsMu.Lock()
	defer m.obsMu.Unlock()
	sessions, err := m.d.Store.LiveSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("agents: observe: %w", err)
	}
	m.nextObserveTick(sessions)
	m.forgetHooks(sessions)
	m.forgetDecided(sessions)
	active, err := m.d.Store.ActiveRuns(ctx)
	if err != nil {
		return nil, fmt.Errorf("agents: observe: %w", err)
	}
	inflight := inflightRuns(active) // session id -> pending/submitted/working runs, oldest first
	panes := paneIndex(snap)
	now := m.now()

	out := m.takeWoken()
	var errs []error
	for _, s := range sessions {
		if runsOnly && !slices.ContainsFunc(inflight[s.ID], turnInFlight) {
			continue
		}
		if m.staleFor(s.ID, capturedAt) {
			continue // a hook's look read the session from a newer snapshot
		}
		o, err := m.observeOne(ctx, s, snap, panes, inflight[s.ID], now, capturedAt, nil)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if o.Kind == ObsCompleted || o.Kind == ObsLost {
			m.wakeEnded() // the waiter goes on now, not at its next poll
		}
		m.shadowHookState(ctx, o, capturedAt) // in shadow: nothing above reads it
		m.shadowTurnEnd(o, capturedAt)
		out = append(out, o)
	}
	m.forgetHookStates(ctx, sessions)
	m.forgetConversations(ctx, sessions)
	m.flushHookTally(ctx, now)
	if err := m.ReconcileDeliveries(ctx); err != nil {
		m.logErr(ctx, err, "agents: observe: %v", err)
	}
	return out, errors.Join(errs...)
}

// observeOne observes session s from snap (see ObserveSnapshotAt). hint is
// an agent's Stop hook (Wake; nil on a pass) that may count as the second
// idle reading of the run in flight (stopEndsTurn): with it, an idle
// reading ends the run at once.
func (m *Manager) observeOne(ctx context.Context, s store.Session, snap herdr.Snapshot, panes map[string]herdr.Pane,
	runs []store.Run, now, capturedAt time.Time, hint *agenthooks.Event) (Observation, error) {
	role := Role(s.Role)
	o := Observation{Role: role, PRID: s.PRID, Session: s}
	if len(runs) > 0 {
		r := runs[len(runs)-1]
		o.Run = &r
	}
	paneID := store.Deref(s.HerdrPaneID)
	if snap.Unknown(paneID) || snap.Unknown(store.Deref(s.HerdrWorkspaceID)) {
		// Its destination did not answer this list (a router's,
		// herdr.Snapshot.Unlisted): what the snapshot shows of it, or
		// does not, is neither its agent's news nor its agent gone.
		return o, nil
	}
	_, paneOK := panes[paneID]

	lost := func() (Observation, error) {
		restart := m.lostToRestart(s, capturedAt) // restart.go: the server's restart ended it, so no wait
		if restart == nil && m.liveSince(s).After(capturedAt.Add(-LostGrace)) {
			return o, nil // the snapshot may predate the agent: judge it next tick
		}
		if err := m.markLost(ctx, s); err != nil {
			return o, err
		}
		o.Kind = ObsLost
		o.Session.State = store.SessionLost
		o.Restart = restart
		return o, nil
	}

	if !m.isAgentSession(s) {
		if paneID != "" && !paneOK {
			return lost()
		}
		return o, nil
	}
	a, found := findAgent(snap, s)
	if !found {
		if s.State == store.SessionLive || (paneID != "" && !paneOK) {
			return lost()
		}
		return o, nil
	}

	sid := store.Deref(s.SessionID) // the agent's own session id (a claude agent's transcript)
	reported := reportedID(a.AgentSession)
	move := reported // the row's new conversation: none while its old one is not recorded
	if reported != "" {
		if sid != reported {
			m.herdrSessionID(s, reported)
			if !m.keepFormer(ctx, s, sid, reported) { // refusal_read.go: a move keeps the old conversation in the reads
				move = "" // the next pass moves it
			}
		}
		sid = reported
	}
	if sid == "" {
		sid = m.recoverSessionID(ctx, s, now) // herdr's session hook gave none: the Codex rollout's
	}
	// herdr's status decides on herdr; on a hint backend each fact comes
	// from its decider (decided), and the pane's status stays in the row.
	status, missing := a.AgentStatus, false
	o.Status = status
	if m.hintOf(s) != "" {
		var by string
		status, by, missing = m.decided(ctx, s, a, o.Run, sid, now)
		o.Status, o.pane = status, a.AgentStatus
		m.notePaneWork(s.ID, a, capturedAt)
		m.compareDecided(ctx, s, status, by, a.AgentStatus, capturedAt)
	}
	idle := status == herdr.StatusIdle || status == herdr.StatusDone
	busy := status == herdr.StatusWorking || status == herdr.StatusBlocked
	// idle, but background work, a Codex turn its rollout shows going on, or
	// a Tell that stopped the agent to type a note keeps the turn going
	held := false
	if idle && o.Run != nil && (o.Run.State == store.RunSubmitted || o.Run.State == store.RunWorking) {
		o.Background, held = m.backgroundWait(ctx, s, sid, *o.Run)
		held = held || m.codexTurnGoing(ctx, s, sid, *o.Run, status, now) || m.isTelling(s.ID)
	}
	prev, prevAt := herdr.Status(store.Deref(s.AgentStatus)), s.AgentStatusAt // before this tick
	err := m.d.Store.TransitionSession(ctx, s.ID, liveStates, store.SessionLive, func(u *store.SessionUpdate) {
		if a.AgentStatus != "" && string(a.AgentStatus) != store.Deref(s.AgentStatus) {
			u.Set("agent_status", string(a.AgentStatus))
			u.Set("agent_status_at", now)
		}
		switch {
		case busy || held:
			u.Set("idle_ticks", 0)
		case idle:
			u.Inc("idle_ticks", 1)
		}
		if a.PaneID != "" && a.PaneID != paneID {
			u.Set("herdr_pane_id", a.PaneID)
		}
		if move != "" && move != store.Deref(s.SessionID) {
			u.Set("session_id", move)
		}
	})
	if errors.Is(err, store.ErrConflict) {
		return o, nil // parked/closed meanwhile
	}
	if err != nil {
		return o, fmt.Errorf("agents: observe session %d: %w", s.ID, err)
	}
	first := m.idleStreak(s.ID, busy || held, idle, s.IdleTicks, prev, prevAt, capturedAt)
	if fresh, err := m.d.Store.SessionByID(ctx, s.ID); err == nil {
		s, o.Session = fresh, fresh
	}
	// A Stop hook of this turn is the second reading (Wake).
	hookEnd := hint != nil && idle && !held && o.Run != nil && turnInFlight(*o.Run) && m.stopEndsTurn(s, sid, *o.Run, *hint)
	if sid == "" && promptedTurnEnded(s, prev, prevAt, idle) {
		m.sessionIDMissing(ctx, s)
	}

	ref := paneRef{name: store.Deref(s.AgentName), pane: a.PaneID}
	if ref.pane == "" {
		ref.pane = paneID
	}
	switch {
	case status == herdr.StatusWorking:
		switch pending, holds, cut := m.denyPending(s, sid, o.Run); {
		case pending && cut && m.continueAfterDeny(ctx, s, *o.Run, ref):
			o.Kind = ObsDenyContinued
			if fresh, err := m.d.Store.SessionByID(ctx, s.ID); err == nil {
				o.Session = fresh
			}
		case !holds:
			m.denyResumed(s.ID)
		}
		turn := false // magnum's prompt is what the agent works on
		for _, r := range runs {
			if r.State == store.RunSubmitted {
				err := m.d.Store.TransitionRun(ctx, r.ID, []string{store.RunSubmitted}, store.RunWorking, func(u *store.RunUpdate) {
					u.Set("working_seen_at", now)
				})
				if err != nil && !errors.Is(err, store.ErrConflict) {
					m.logErr(ctx, err, "agents: mark run %s working: %v", r.ID, err)
				}
			}
			turn = turn || r.State == store.RunSubmitted || r.State == store.RunWorking
		}
		if turn {
			pane := a.PaneID
			if pane == "" {
				pane = paneID
			}
			m.nameAgent(ctx, s, pane, terminalTitle(a, panes[pane]))
		}
		if len(runs) == 0 && !recent(s.StartedAt, now) && (s.LastPromptAt == nil || !recent(*s.LastPromptAt, now)) &&
			!m.isCompacting(s.ID) && m.humanTurn(s, sid) && !m.turnTail(ctx, s) {
			until, err := m.humanActive(ctx, s.PRID, now)
			if err != nil {
				return o, fmt.Errorf("agents: observe pr %d human activity: %w", s.PRID, err)
			}
			o.Kind, o.CooldownUntil = ObsHumanActive, until
		}
	case status == herdr.StatusBlocked && m.isSwitching(s.ID):
		// magnum's own model-switch confirmation (SwitchModel answers it)
	case status == herdr.StatusBlocked:
		o.Kind = ObsBlocked
		if o.Run != nil {
			o.Kind = m.answerPermission(ctx, s, *o.Run, ref)
		}
	case idle && o.Run != nil && m.continueAfterDeny(ctx, s, *o.Run, ref):
		o.Kind = ObsDenyContinued
		if fresh, err := m.d.Store.SessionByID(ctx, s.ID); err == nil {
			o.Session = fresh
		}
	case idle && (hookEnd || (s.IdleTicks >= CompletionIdleTicks && !first.IsZero() && !capturedAt.Before(first.Add(m.endGap(s.ID, o.Run))))):
		var done *store.Run
		for _, r := range runs {
			if r.State != store.RunSubmitted && r.State != store.RunWorking {
				continue
			}
			err := m.d.Store.TransitionRun(ctx, r.ID, []string{store.RunSubmitted, store.RunWorking}, store.RunEnded, func(u *store.RunUpdate) {
				u.Set("ended_at", now)
			})
			if err == nil {
				if fresh, err := m.d.Store.RunByID(ctx, r.ID); err == nil {
					done = &fresh
				}
			}
		}
		if done != nil {
			o.Kind, o.Run = ObsCompleted, done
			if missing { // the pane and the hooks ended it: a Stop ends a turn only with the transcript's end
				m.transcriptMissing(ctx, s, *done)
			}
		}
	}
	if due := first.Add(m.endGap(s.ID, o.Run)); o.Kind == "" && idle && !first.IsZero() && capturedAt.Before(due) &&
		o.Run != nil && (o.Run.State == store.RunSubmitted || o.Run.State == store.RunWorking) {
		o.SecondReadingAt = due // an idle reading short of the gap: the one that may end the turn is due then
	}
	return o, nil
}

// idleStreak records a reading of session id taken at: busy (working,
// blocked, or idle while background work or a Codex rollout keeps its turn
// going) ends its streak of idle readings, idle adds to it. It returns when
// the streak's first reading was taken (zero when this reading is not
// part of one): a reading ends the turn only CompletionGap after that.
// ticks, status and statusAt are the row's idle_ticks, agent_status and
// agent_status_at before this reading. A streak this Manager did not see
// begin (a daemon restart in its middle) began, at the latest, when the
// row's idle status was recorded.
func (m *Manager) idleStreak(id int64, busy, idle bool, ticks int, status herdr.Status, statusAt *time.Time, at time.Time) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case busy:
		delete(m.idleFrom, id)
		return time.Time{}
	case !idle:
		return m.idleFrom[id]
	}
	if first, ok := m.idleFrom[id]; ok && ticks > 0 {
		return first
	}
	first := at
	if ticks > 0 && statusAt != nil && statusAt.Before(at) && (status == herdr.StatusIdle || status == herdr.StatusDone) {
		first = *statusAt
	}
	m.idleFrom[id] = first
	return first
}

// turnInFlight reports whether run r is submitted or at work: a turn an
// observe pass may end.
func turnInFlight(r store.Run) bool {
	return r.State == store.RunSubmitted || r.State == store.RunWorking
}

// endGap is how long after its streak's first idle reading a reading may
// end the turn of session id: CompletionGap, or denyContinueGap while a deny
// during run still awaits its continuation (denyState.cont: continueAfterDeny
// has not found a screen it may type into yet).
func (m *Manager) endGap(id int64, run *store.Run) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st := m.denies[id]; run != nil && st != nil && st.run == run.ID && st.cont {
		return denyContinueGap
	}
	return CompletionGap
}

func recent(t, now time.Time) bool { return now.Sub(t) < humanGrace }

// humanActive sets PR prID's human_active_at to now, which holds prompts to
// the PR for daemon.human_cooldown (Submit, RunShell), and returns when the
// cooldown this begins ends: zero when the cooldown of the PR's last
// human_active_at still ran (now only extends it) or human_cooldown is 0.
func (m *Manager) humanActive(ctx context.Context, prID int64, now time.Time) (time.Time, error) {
	pr, err := m.d.Store.PRByID(ctx, prID)
	if err != nil {
		return time.Time{}, err
	}
	if err := m.d.Store.UpdatePR(ctx, prID, func(u *store.PRUpdate) { u.Set("human_active_at", now) }); err != nil {
		return time.Time{}, err
	}
	cfg := m.d.Config.Daemon
	if now.Before(cfg.CooldownUntil(pr.HumanActiveAt)) {
		return time.Time{}, nil
	}
	return cfg.CooldownUntil(&now), nil
}

// JudgeNoResult begins the error of the judge's runs of a round that ended
// without the judge's result, also after a nudge (the pipeline's verdict):
// the judge may still post that round's review, which the next round on
// the head adopts (the engine's late_result.go, the pipeline's
// findUnverified). Its session at work after such a round is someone
// typing, as any agent at work with no magnum prompt in flight.
const JudgeNoResult = "the judge stopped without posting a review or writing its result"

// turnTail reports whether judge session s (its row after this tick's
// update) shows its agent still finishing the turn of its last run: the run
// ended while the agent was working (the round went on once the judge's
// result file held a final status, so the agent may still print its last
// message) and the agent has not been seen anything but working since, as
// agent_status_at, which moves only when the status changes, says. That
// work is the run's: it is never a human's, and Submit waits for it to end
// (awaitTail). A reviewer role keeps the plain rule.
func (m *Manager) turnTail(ctx context.Context, s store.Session) bool {
	if herdr.Status(store.Deref(s.AgentStatus)) != herdr.StatusWorking || s.AgentStatusAt == nil {
		return false
	}
	if spec, ok := m.roleSpec(Role(s.Role)); !ok || !spec.Judge {
		return false
	}
	r, err := m.d.Store.LastEndedRun(ctx, s.PRID, s.ID)
	return err == nil && r.EndedAt != nil && !s.AgentStatusAt.After(*r.EndedAt)
}

// liveSince is the latest sign that session s is (newly) live: started_at,
// agent_status_at, or when this Manager marked it live.
func (m *Manager) liveSince(s store.Session) time.Time {
	t := s.StartedAt
	if s.AgentStatusAt != nil && s.AgentStatusAt.After(t) {
		t = *s.AgentStatusAt
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if at, ok := m.liveAt[s.ID]; ok && at.After(t) {
		t = at
	}
	return t
}

// ReadRecent returns the last lines of a session's pane output (unwrapped
// text): agent.read by agent name, falling back to pane.read (shell panes,
// agents that exited).
func (m *Manager) ReadRecent(ctx context.Context, s store.Session, lines int) (string, error) {
	opts := herdr.ReadOptions{Source: herdr.SourceRecentUnwrapped, Lines: lines}
	pane := store.Deref(s.HerdrPaneID)
	var agentErr error
	if name := store.Deref(s.AgentName); name != "" && m.isAgentSession(s) {
		r, err := m.d.Herdr.AgentRead(ctx, name, opts)
		if err == nil {
			return r.Text, nil
		}
		agentErr = err
	}
	if pane == "" {
		return "", fmt.Errorf("agents: read session %d: no pane: %w", s.ID, agentErr)
	}
	r, err := m.d.Herdr.PaneRead(ctx, pane, opts)
	if err != nil {
		return "", fmt.Errorf("agents: read pane %s: %w", pane, err)
	}
	return r.Text, nil
}

// HealthLines is how much pane output CheckHealth classifies.
const HealthLines = 80

// CheckHealth classifies the session's recent pane output with the health
// patterns of its kind ([kinds.<kind>] health_patterns; a shell role's Tool,
// the defaults when it has none) and the manager's clock.
func (m *Manager) CheckHealth(ctx context.Context, s store.Session) (Health, error) {
	text, err := m.ReadRecent(ctx, s, HealthLines)
	if err != nil {
		return Health{}, err
	}
	return classify(m.healthRules(m.healthKind(s)), text, m.now()), nil
}

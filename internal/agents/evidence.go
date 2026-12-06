package agents

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// The decided state of an agent on a hint backend (Rex, herdr-core), where
// the pane's status (P: the program's own report, OSC 7501) is a hint: each
// fact from its best source, the bridge plan's §2 as the operator chose it
// (D2, option C), the other sources only starting a look. On herdr none of
// this runs: herdr's status decides, as before.
//
//   - A dialog: the screen (S) alone. The pane blocked or the hooks'
//     PermissionRequest (H) start a look (blockedLook): the composer with
//     no dialog on screen is no block, and any other screen is blocked by
//     a dialog, one magnum knows or one it does not. The keys come from
//     answerPermission, which reads the screen again and answers only a
//     dialog it knows.
//   - The end of magnum's turn: the transcript or rollout (T) after the
//     run's prompt (promptAt; turnPhaseOf). A turn end after it (Claude's
//     turn_duration, or its assistant entry that stopped on end_turn when
//     Claude Code wrote no turn_duration: claudeTurnMark) with no work
//     after the end is idle, and the observe pass's holds still apply
//     (background work, a Codex turn its rollout shows going on): a Stop
//     hook ends the turn at once with it (stopEndsTurn), two readings
//     CompletionGap apart without one. Work after the prompt, and after any
//     turn end, in a file written within RolloutGrowth is the turn going on,
//     whatever the pane and the hooks say: Claude ends its main turn (its
//     Stop hook) while background work it started runs, and works again
//     with no new prompt when that work notifies it.
//   - With T showing no end and no growth (no session id, no file, nothing
//     after the prompt, or work it stopped writing): the hooks working, or
//     the pane working by a report after the prompt, is working; the pane
//     idle by a report after the prompt, with the hooks not working, is
//     idle, so two readings CompletionGap apart end the turn, and
//     EventTranscriptMissing says T showed no end. A pane idle by a report
//     from before the prompt (an agent that stopped reporting) decides
//     nothing, nor does a pane on a backend that stamps no report
//     (terminal.Traits.StatusTimes): the turn then waits for T, or for its
//     time-up.
//   - With no turn of magnum's in flight: the hooks working is working (a
//     person typed, which humanTurn reads in T), else the pane.
//
// A CLI too old to report through the pane (Claude Code below 2.1.295,
// Codex below 0.163.0) leaves the pane's status unknown, and each fact to
// its decider. The session's row keeps the pane's own status (agent_status,
// which the screens show); Observation.Status is the decided one.

// Deciders: what decided a status (decided's by).
const (
	decidedByScreen     = "screen"
	decidedByTranscript = "transcript"
	decidedByHooks      = "hooks"
	decidedByPane       = "pane"
	decidedByNothing    = "nothing"
)

// EventDecidedDiffers (info, the PR's subject) says that the decided state
// of an agent on a hint backend and its pane's status differed for longer
// than an observe interval, once per session and pair, when it ended (data:
// role, session, kind, decided, pane, by, panes, seconds), for the check
// before the switch (S11). EventTranscriptMissing (warn) says a run's turn
// ended by its pane and its hooks alone, since its transcript or rollout
// showed no end of it (data: role, session, kind, run, panes).
const (
	EventDecidedDiffers    = "agent.decided_differs"
	EventTranscriptMissing = "agent.transcript_missing"
)

// turnPhase is what a transcript or rollout shows of a turn after its
// prompt.
type turnPhase int

const (
	turnSilent turnPhase = iota // no end, and no work it still writes
	turnGoing                   // work after the prompt and after any turn end, in a file still written
	turnDone                    // a turn end after the prompt, no work after it
)

// claudeTurnMark is what Claude transcript entry e (of subtype, a system
// entry's) says of its thread's turn: end for a turn_duration, an assistant
// entry that stopped where Claude Code waits for its next prompt (end_turn,
// a stop sequence, a refusal: Claude Code writes no turn_duration for some
// turns), an API error Claude Code wrote itself, or the line esc writes into
// the turn it ends; work for any other assistant entry, and for a user
// entry that starts or feeds a turn (a prompt, a task notification, a
// tool's result). The entries Claude Code writes itself around a command
// (its record, its output, the caveat), a skill's body, a compaction's
// summary and every other type say neither.
func claudeTurnMark(e *tEntry, subtype string) (end, work bool) {
	switch e.Type {
	case "system":
		return subtype == "turn_duration", false
	case "assistant":
		end := e.endsTurn()
		return end, !end
	case "user":
		if e.IsMeta || e.IsCompactSummary {
			return false, false
		}
		blocks := contentBlocks(e.Message.Content)
		if len(blocks) > 0 && blocks[0].Type == "text" {
			text := blocks[0].Text
			if e.interruption(text) {
				return true, false
			}
			if _, cmd := SlashCommand(text); cmd || cliOutput(text) {
				return false, false
			}
		}
		return false, len(blocks) > 0
	}
	return false, false
}

// claudeTurnPhase reads the end of the Claude transcript at path: its
// newest entry of the main thread (not a subagent's sidechain) that marks
// its turn (claudeTurnMark). An end stamped after at is turnDone, work
// stamped after at turnGoing, and either stamped at or before at
// turnSilent.
func claudeTurnPhase(path string, at time.Time) (phase turnPhase, err error) {
	err = scanRolloutTail(path, func(line []byte) bool {
		var e struct {
			tEntry
			Subtype string `json:"subtype"`
		}
		if json.Unmarshal(line, &e) != nil || e.IsSidechain || e.Timestamp.IsZero() {
			return false
		}
		end, work := claudeTurnMark(&e.tEntry, e.Subtype)
		switch {
		case !end && !work:
			return false
		case !e.Timestamp.After(at):
		case end:
			phase = turnDone
		default:
			phase = turnGoing
		}
		return true
	})
	return phase, err
}

// codexTurnPhase reads the end of the Codex rollout at path: a
// task_complete or turn_aborted stamped at or after at (turnEndedSince) is
// turnDone; else its newest stamped line, stamped after at, is turnGoing;
// else turnSilent.
func codexTurnPhase(path string, at time.Time) (turnPhase, error) {
	ended, err := turnEndedSince(path, at)
	if err != nil || ended {
		return turnDone, err
	}
	phase := turnSilent
	err = scanRolloutTail(path, func(line []byte) bool {
		t, ok := lineTime(line)
		if !ok {
			return false
		}
		if t.After(at) {
			phase = turnGoing
		}
		return true
	})
	return phase, err
}

// turnPhaseOf is what session s's transcript or rollout (of conversation
// sid) shows at now of the turn its prompt at began: work it shows going
// on in a file not written within RolloutGrowth is turnSilent (work it
// stopped writing), and so is no session id, another kind, or a file it
// cannot find or read.
func (m *Manager) turnPhaseOf(s store.Session, sid string, at, now time.Time) turnPhase {
	var read func(path string, at time.Time) (turnPhase, error)
	switch m.sessionKind(s) {
	case KindClaude:
		read = claudeTurnPhase
	case KindCodex:
		read = codexTurnPhase
	default:
		return turnSilent
	}
	path, err := m.conversationPath(s, sid) // no file for no id
	if err != nil {
		return turnSilent
	}
	phase, err := read(path, at)
	if err != nil {
		return turnSilent
	}
	if phase == turnGoing {
		if fi, err := os.Stat(path); err != nil || now.Sub(fi.ModTime()) >= RolloutGrowth {
			return turnSilent
		}
	}
	return phase
}

// decided is the state of session s's agent a on a hint backend at now
// (see the top of this file), with run the session's newest run (nil for
// none) and sid its conversation: the status, what decided it (by), and
// whether an idle came from the pane because the transcript or rollout
// showed no end of the turn (missing).
func (m *Manager) decided(ctx context.Context, s store.Session, a herdr.AgentInfo, run *store.Run, sid string, now time.Time) (st herdr.Status, by string, missing bool) {
	pane, hooks := a.AgentStatus, m.hookStateOf(s.ID)
	if pane == herdr.StatusBlocked || hooks == HookBlocked {
		ref := paneRef{name: store.Deref(s.AgentName), pane: cmp.Or(a.PaneID, store.Deref(s.HerdrPaneID))}
		if blocked, by := m.blockedLook(ctx, ref, pane == herdr.StatusBlocked); blocked {
			return herdr.StatusBlocked, by, false
		}
		if pane == herdr.StatusBlocked {
			pane = herdr.StatusUnknown // the screen says no dialog: the pane says nothing else
		}
	}
	if run == nil || !turnInFlight(*run) {
		if hooks == HookWorking {
			return herdr.StatusWorking, decidedByHooks, false
		}
		return pane, decidedByPane, false
	}
	at := promptAt(s, *run)
	reported := a.StatusAt.After(m.typingSince(s.ID, *run, at)) // the pane's report answers the prompt
	switch phase := m.turnPhaseOf(s, sid, at, now); {
	case phase == turnDone:
		return herdr.StatusIdle, decidedByTranscript, false
	case phase == turnGoing:
		return herdr.StatusWorking, decidedByTranscript, false
	case hooks == HookWorking:
		return herdr.StatusWorking, decidedByHooks, false
	case pane == herdr.StatusWorking && reported:
		return herdr.StatusWorking, decidedByPane, false
	case idleStatus(pane) && reported:
		return pane, decidedByPane, keepsTranscript(m.sessionKind(s))
	}
	return herdr.StatusUnknown, decidedByNothing, false
}

// typingSince is when the pane's reports start to answer the prompt of
// run that promptAt puts at at: when this Manager began typing session
// id's last text, within run and before at (the report that acks a prompt
// comes before at, which is when the ack was taken); else at, for a text
// this Manager did not type (a daemon that started since).
func (m *Manager) typingSince(id int64, run store.Run, at time.Time) time.Time {
	m.mu.Lock()
	t, ok := m.typing[id]
	m.mu.Unlock()
	if ok && t.Before(at) && !t.Before(run.CreatedAt) {
		return t
	}
	return at
}

// notePaneWork keeps the stamp of agent a's pane report on session id when
// it says the agent works (the snapshot's capture time at for a backend
// that stamps none), for taken.
func (m *Manager) notePaneWork(id int64, a herdr.AgentInfo, at time.Time) {
	if a.AgentStatus != herdr.StatusWorking {
		return
	}
	if !a.StatusAt.IsZero() {
		at = a.StatusAt
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.After(m.paneWork[id]) {
		m.paneWork[id] = at
	}
}

// paneWorkedSince reports whether session id's pane reported its agent at
// work at or after since, as the observe passes saw it (notePaneWork).
func (m *Manager) paneWorkedSince(id int64, since time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.paneWork[id]
	return ok && !at.Before(since)
}

// blockedLook reads the screen at ref when the pane or the hooks say its
// agent is blocked on a hint backend: blocked by the screen when it shows a
// dialog magnum knows (dialogShown; Claude's trust dialog has a cursor line
// that reads as a composer) or no composer (a dialog takes its place: one
// magnum does not know), not blocked when it shows the composer and no
// dialog. A screen it cannot read leaves the pane's word (paneBlocked).
func (m *Manager) blockedLook(ctx context.Context, ref paneRef, paneBlocked bool) (blocked bool, by string) {
	text, err := m.readVisible(ctx, ref)
	if err != nil {
		return paneBlocked, decidedByPane
	}
	return dialogShown(text) || !composerShown(text), decidedByScreen
}

// composerShown reports whether the agent's input line shows on the
// visible screen text (composerLineOf), whatever it holds.
func composerShown(text string) bool {
	at, _ := composerLineOf(screenLines(text))
	return at >= 0
}

// decidedShadow is a session's disagreement under way between its decided
// state and its pane's status, and the pairs already written.
type decidedShadow struct {
	diff *decidedDiff
	told map[[2]HookState]bool
}

// decidedDiff is one disagreement: the decided state, by what, the pane's
// status, and its first and last readings.
type decidedDiff struct {
	decided, pane HookState
	by            string
	since, seen   time.Time
}

// compareDecided moves session s's disagreement between its decided state
// st (by by) and its pane's status pane by the reading taken at. A reading
// that agrees, differs in another pair or cannot be compared ends the one
// under way, which writes EventDecidedDiffers when it outlasted the
// observe interval and its pair of the session was not written yet.
func (m *Manager) compareDecided(ctx context.Context, s store.Session, st herdr.Status, by string, pane herdr.Status, at time.Time) {
	d, p := herdrHookState(st), herdrHookState(pane)
	m.mu.Lock()
	sh := m.decidedDiffs[s.ID]
	if sh == nil {
		sh = &decidedShadow{told: map[[2]HookState]bool{}}
		m.decidedDiffs[s.ID] = sh
	}
	var ended *decidedDiff
	if c := sh.diff; c != nil && (c.decided != d || c.pane != p) { // a pair under way differs: any other reading is not it
		pair := [2]HookState{c.decided, c.pane}
		if c.seen.Sub(c.since) > m.hookObserveEvery() && !sh.told[pair] {
			sh.told[pair] = true
			ended = c
		}
		sh.diff = nil
	}
	if d != "" && p != "" && d != p {
		if sh.diff == nil {
			sh.diff = &decidedDiff{decided: d, pane: p, by: by, since: at}
		}
		sh.diff.seen = at
	}
	m.mu.Unlock()
	if ended != nil {
		m.decidedDiffEnded(ctx, s, *ended)
	}
}

// decidedDiffEnded writes EventDecidedDiffers for disagreement d of
// session s.
func (m *Manager) decidedDiffEnded(ctx context.Context, s store.Session, d decidedDiff) {
	took, panes := d.seen.Sub(d.since).Round(time.Second), m.hintBackend()
	m.event(ctx, m.prSubject(ctx, s.PRID), "info", EventDecidedDiffers,
		fmt.Sprintf("%s (session %d): magnum decided %s (by the %s) while its pane (%s) said %s, for %s",
			s.Role, s.ID, d.decided, d.by, panes, d.pane, took),
		map[string]any{"role": s.Role, "session": s.ID, "kind": m.sessionKind(s), "decided": string(d.decided),
			"pane": string(d.pane), "by": d.by, "panes": panes, "seconds": int(took.Seconds())})
}

// forgetDecided forgets the disagreements, the typing times and the pane
// reports of work of the sessions not in live.
func (m *Manager) forgetDecided(live []store.Session) {
	keep := make(map[int64]bool, len(live))
	for _, s := range live {
		keep[s.ID] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.decidedDiffs {
		if !keep[id] {
			delete(m.decidedDiffs, id)
		}
	}
	for id := range m.typing {
		if !keep[id] {
			delete(m.typing, id)
		}
	}
	for id := range m.paneWork {
		if !keep[id] {
			delete(m.paneWork, id)
		}
	}
}

// transcriptMissing writes EventTranscriptMissing for run, whose turn on
// session s ended by its pane and its hooks alone.
func (m *Manager) transcriptMissing(ctx context.Context, s store.Session, run store.Run) {
	panes := m.hintBackend()
	m.event(ctx, m.prSubject(ctx, s.PRID), "warn", EventTranscriptMissing,
		fmt.Sprintf("%s (session %d): run %s ended by its pane (%s) and its hooks: its transcript or rollout showed no end of the turn",
			s.Role, s.ID, run.ID, panes),
		map[string]any{"role": s.Role, "session": s.ID, "kind": m.sessionKind(s), "run": run.ID, "panes": panes})
}

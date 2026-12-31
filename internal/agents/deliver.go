package agents

// The delivery-intent record (store.Delivery, migration 0033). Before the
// first byte of a prompt, a continuation, a note or a command reaches an
// agent's pane, a record says it may be there; the agent's transcript (or
// rollout) settles it. On a backend whose pane status is a hint (Rex,
// herdr-core: hintBackend) the record decides: an open one holds the next
// text to its session (awaitDelivery), and a record that cannot be written
// means nothing is typed. On herdr the records are kept in shadow: herdr's
// ack settles them, a new text abandons an open one, and a record that
// cannot be written is logged while the text is typed all the same, so an
// agent on herdr sees nothing new.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// ErrDeliveryOpen says a text typed before into the same session is not
// proven yet (its delivery record is open: typed, or about to be, with no
// transcript turn to show it arrived), and the session's backend holds the
// next text until it is (Rex, herdr-core): nothing was typed. It wraps
// ErrBusy, so a round reports the role busy and the factory takes it as a
// prompt that never left.
var ErrDeliveryOpen = fmt.Errorf("a text typed before is not proven yet: %w", ErrBusy)

// DeliveryWait is how long a text waits for the open record of an earlier
// one to its session to settle (awaitDelivery) before it is refused with
// ErrDeliveryOpen; deliveryPoll is how often the wait reads the transcript
// again. Variables for tests.
var (
	DeliveryWait = 2 * time.Minute
	deliveryPoll = 5 * time.Second
)

// MissAfter is how far apart the two looks of the proof of a miss are
// (missProven): the factory's RedeliverAfter. A variable for tests.
var MissAfter = 2 * time.Minute

// deliverySlack is how much earlier than its record a transcript may stamp
// a text (the CLI's clock and the daemon's are one machine's).
const deliverySlack = 5 * time.Second

// phasedPrompter is a Herdr whose prompt says when its text was typed,
// before the ack it waits for (herdrshim.Shim): sent runs once, right after
// the backend's send returned with the text typed (Rex's one batch of the
// paste and its Enter, herdr-core's send), so the record moves to sent
// before the wait for a working status begins. herdr's own client has no
// such call: its record moves to sent when the prompt returns.
type phasedPrompter interface {
	AgentPromptPhased(ctx context.Context, target, text string, wait *herdr.PromptWait, sent func()) (herdr.AgentInfo, error)
	AgentStopPromptPhased(ctx context.Context, target, text string, n herdrshim.StopNote) (stopped bool, err error)
}

var _ phasedPrompter = (*herdrshim.Shim)(nil)

// PromptDigest is the digest a delivery record (and the factory's ledger)
// keeps of a text in place of the text: the SHA-256, in hex, of the text
// with its line ends as LF and its ends trimmed, as a transcript records
// what was typed.
func PromptDigest(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))))
	return hex.EncodeToString(sum[:])
}

// FindPrompt looks for a user turn whose text has the digest digest
// (PromptDigest) in the transcript at path of a session of kind (KindClaude
// or KindCodex), stamped at or after since, and returns its stamp. turns are
// the file's user turns when the caller read them already (ClaudeUserTurns,
// CodexUserTurns); nil reads them. A Claude transcript's queued prompts
// (ClaudeQueuedTurns) count too.
func FindPrompt(kind, path string, since time.Time, digest string, turns []UserTurn) (at time.Time, found bool, err error) {
	return findPrompt(kind, path, 0, since, digest, turns)
}

// findPrompt is FindPrompt over what the file holds from byte from on.
func findPrompt(kind, path string, from int64, since time.Time, digest string, turns []UserTurn) (at time.Time, found bool, err error) {
	if turns == nil {
		switch kind {
		case KindClaude:
			turns, err = claudeUserTurnsFrom(path, from, since)
		case KindCodex:
			turns, err = codexUserTurnsFrom(path, from, since)
		default:
			return at, false, fmt.Errorf("agents: kind %q keeps no transcript magnum reads", kind)
		}
		if err != nil {
			return at, false, err
		}
	}
	if kind == KindClaude {
		queued, err := claudeQueuedTurnsFrom(path, from, since)
		if err != nil {
			return at, false, err
		}
		turns = append(slices.Clip(turns), queued...)
	}
	for _, t := range turns {
		if !t.At.Before(since) && PromptDigest(t.Text) == digest {
			return t.At, true, nil
		}
	}
	return at, false, nil
}

// keepsTranscript reports whether magnum reads the turns of an agent of kind
// from its own record (TranscriptPath), which proves a delivery.
func keepsTranscript(kind string) bool { return kind == KindClaude || kind == KindCodex }

// backendNameOf is the backend a record of session s names: its pane's
// hint backend (rex, herdr-core: hintOf), else herdr.
func (m *Manager) backendNameOf(s store.Session) string {
	if b := m.hintOf(s); b != "" {
		return b
	}
	return "herdr"
}

// holdsDeliveries reports whether the Manager's records decide (a hint
// backend: Rex, herdr-core), so an open record holds the next text to its
// session and a text with no record is never typed; on herdr they are
// shadow.
func (m *Manager) holdsDeliveries() bool { return m.hintBackend() != "" }

// RecordsDecide reports whether the Manager's delivery records decide (Rex,
// herdr-core), so a record that says a text was never typed proves it; on
// herdr they are shadow, and only a record's proof that a text arrived
// counts (the factory's ledger reads them so).
func (m *Manager) RecordsDecide() bool { return m.holdsDeliveries() }

// typeText types text, as what (store.Deliver*), into the agent of session
// s within run runID ("" for none) under a delivery record: the record is
// written first (openDelivery: its refusal types nothing), send types the
// text, calling sent once it is typed where the backend says so (else its
// nil error moves the record to sent), and send's error settles the record
// (settleTyped). Before all that, a Codex session types nothing while one
// of its work's Codex sessions, its own first, holds a refusal (the gate: a
// *RefusedError) or cannot be read (ErrRefusalUnknown): Codex never goes on
// with content it refused, so no prompt, note, continuation or command of
// magnum's reaches it, on every backend. The exit keys of a park or a quit
// are no text (sendExitKeys) and still go.
func (m *Manager) typeText(ctx context.Context, s store.Session, runID, what, text string, send func(sent func()) error) error {
	if err := m.codexWork(ctx, m.sessionKind(s), s.PRID, &s, ""); err != nil {
		return fmt.Errorf("%s: %w", s.Role, err)
	}
	id, err := m.openDelivery(ctx, s, runID, what, text)
	if err != nil {
		return err
	}
	if what != store.DeliverCommand {
		m.mu.Lock()
		m.typing[s.ID] = m.now()
		m.mu.Unlock()
	}
	moved := false
	err = send(func() {
		moved = true
		m.deliverySent(ctx, id)
	})
	if err == nil && !moved {
		m.deliverySent(ctx, id)
	}
	m.settleTyped(ctx, s, id, what, err)
	return err
}

// typeCommand types cmd, a command of magnum's (/model, /compact, a
// rename), into session s's pane (Herdr.PaneRun) under a delivery record
// (typeText, what = command), which the backend's ack settles: no
// transcript proves a command. The caller waits for the session's open
// record first where the records decide (awaitDelivery, or mayType where
// it must not wait).
func (m *Manager) typeCommand(ctx context.Context, s store.Session, pane, cmd string) error {
	return m.typeText(ctx, s, "", store.DeliverCommand, cmd, func(func()) error {
		return m.d.Herdr.PaneRun(ctx, pane, cmd)
	})
}

// A prompt the backend refuses because the pane's terminal is still
// starting (terminal.StillStarting) is asked again up to startingTries times
// in all, startingEvery apart: herdr-core's refusal takes some 5 s by itself,
// and it took a prompt at some 10 s of the terminal's age.
const (
	startingTries = 4
	startingEvery = time.Second
)

// agentPrompt is promptOnce, made again while the backend refuses the text
// because the terminal of the agent, just launched, is still starting:
// Claude Code's animated start screen never lets it settle. Nothing was
// typed then, and each try is a prompt of its own: its delivery record, the
// agent of the session as it is now, its status and its turn.
func (m *Manager) agentPrompt(ctx context.Context, s store.Session, runID, what, text string, wait *herdr.PromptWait) (herdr.AgentInfo, error) {
	for try := 1; ; try++ {
		info, err := m.promptOnce(ctx, s, runID, what, text, wait)
		if !terminalStarting(err) || try >= startingTries {
			return info, err
		}
		if m.sleep(ctx, startingEvery) != nil {
			return info, err
		}
	}
}

// terminalStarting reports whether err is a prompt's refusal by a terminal
// that is still starting: nothing was typed (agentPrompt asks again).
func terminalStarting(err error) bool {
	return herdr.IsCode(err, codeAgentNotReady) && strings.Contains(err.Error(), terminal.StillStarting)
}

// promptOnce is Herdr.AgentPrompt of text to session s's agent, as what
// within run runID, under a delivery record (typeText); through the
// phased prompt where the Herdr has one.
func (m *Manager) promptOnce(ctx context.Context, s store.Session, runID, what, text string, wait *herdr.PromptWait) (herdr.AgentInfo, error) {
	var info herdr.AgentInfo
	err := m.typeText(ctx, s, runID, what, text, func(sent func()) error {
		var err error
		if pp, ok := m.d.Herdr.(phasedPrompter); ok {
			info, err = pp.AgentPromptPhased(ctx, target(s), text, wait, sent)
		} else {
			info, err = m.d.Herdr.AgentPrompt(ctx, target(s), text, wait)
		}
		return err
	})
	return info, err
}

// openDelivery writes the record of text, about to be typed as what into
// session s's agent within run runID, and returns its id: the session's
// generation and pane, the text's digest and length (never the text), the
// conversation expected, and where its transcript stands now (cursorAt).
//
// On a backend whose records decide (holdsDeliveries) the session's open
// record refuses it, ErrDeliveryOpen (a command, an exit, abandons it: the
// session is quitting), and a record that cannot be written is
// agent_not_ready: nothing is typed either way. On herdr an open record is
// abandoned, and a record that cannot be written is logged and the text
// typed all the same (id 0: no record). A Manager with no registry keeps
// none.
func (m *Manager) openDelivery(ctx context.Context, s store.Session, runID, what, text string) (int64, error) {
	if m.d.Store == nil {
		return 0, nil
	}
	hold := m.holdsDeliveriesOf(s)
	d := store.Delivery{SessionID: s.ID, Generation: s.Generation, What: what, Backend: m.backendNameOf(s),
		Pane: store.Deref(s.HerdrPaneID), Digest: PromptDigest(text), Bytes: len(text)}
	if runID != "" {
		d.RunID = &runID
	}
	d.Cursor, d.Conversation = m.cursorAt(s)
	rec, err := m.d.Store.OpenDelivery(context.WithoutCancel(ctx), d, !hold || what == store.DeliverCommand)
	switch {
	case err == nil:
		return rec.ID, nil
	case !hold:
		m.logErr(ctx, err, "agents: the delivery record of a %s to %s (session %d) was not written; it is typed all the same: %v",
			what, s.Role, s.ID, err)
		return 0, nil
	case errors.Is(err, store.ErrConflict):
		return 0, fmt.Errorf("agents: %s to %s (session %d): %w", what, s.Role, s.ID, ErrDeliveryOpen)
	}
	return 0, &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotReady,
		Message: fmt.Sprintf("the delivery record of a %s to %s (session %d) was not written, so nothing was typed: %v", what, s.Role, s.ID, err)}
}

// cursorAt is where the agent of session s keeps its conversation now: its
// transcript or rollout and that file's size, when the session's id names
// one; for a Claude session whose transcript has no file yet (a fresh
// conversation), its project folder; the time always. conv is the session's
// id, nil while none is known.
func (m *Manager) cursorAt(s store.Session) (c store.DeliveryCursor, conv *string) {
	c.At = m.now()
	sid := store.Deref(s.SessionID)
	if sid != "" {
		conv = &sid
	}
	var path string
	var err error
	switch m.sessionKind(s) {
	case KindClaude:
		if sid != "" {
			path, err = m.transcriptPath(s, sid)
		}
		if (sid == "" || err != nil) && m.claudeDir(s) != "" && store.Deref(s.Cwd) != "" {
			c.Dir = filepath.Join(m.claudeDir(s), "projects", projectDirName.ReplaceAllString(store.Deref(s.Cwd), "-"))
		}
	case KindCodex:
		if sid != "" {
			path, err = m.rolloutPath(s, sid)
		}
	}
	if path != "" && err == nil {
		if fi, serr := os.Stat(path); serr == nil {
			c.Path, c.Size = path, fi.Size()
		}
	}
	return c, conv
}

// deliverySent moves record id to sent (none for id 0); a failure is
// logged, the record staying in intent.
func (m *Manager) deliverySent(ctx context.Context, id int64) {
	if id == 0 {
		return
	}
	if err := m.d.Store.DeliverySent(context.WithoutCancel(ctx), id); err != nil && !errors.Is(err, store.ErrConflict) {
		m.logErr(ctx, err, "agents: delivery record %d: %v", id, err)
	}
}

// settleTyped settles record id of a text typed as what into session s's
// agent from the typing's error err. No error: on herdr its ack (yes, ack),
// and where the records decide, the backend's word only for a command or a
// kind whose turns magnum cannot read (yes, ack); a Claude or Codex agent's
// other texts stay sent for its transcript to prove (ReconcileDeliveries). An error that proves nothing was
// typed (typedNothing: not ready, blocked or gone before the paste; herdr
// unreachable) is no, ack. Any other error may have left the text in the
// agent: unknown, open until the transcript, its run or its session settles
// it.
func (m *Manager) settleTyped(ctx context.Context, s store.Session, id int64, what string, err error) {
	if id == 0 {
		return
	}
	switch {
	case err == nil && what != store.DeliverCommand && m.holdsDeliveriesOf(s) && keepsTranscript(m.sessionKind(s)):
		return
	case err == nil:
		m.settleDelivery(ctx, id, store.DeliveryYes, store.ProofAck, "")
	case typedNothing(err) || errors.Is(err, herdr.ErrUnavailable):
		m.settleDelivery(ctx, id, store.DeliveryNo, store.ProofAck, "")
	default:
		m.settleDelivery(ctx, id, store.DeliveryUnknown, "", "")
	}
}

// settleDelivery settles record id (store.SettleDelivery); one settled
// meanwhile stands, any other failure is logged.
func (m *Manager) settleDelivery(ctx context.Context, id int64, state, proof, conv string) {
	err := m.d.Store.SettleDelivery(context.WithoutCancel(ctx), id, state, proof, conv)
	if err != nil && !errors.Is(err, store.ErrConflict) {
		m.logErr(ctx, err, "agents: delivery record %d: %v", id, err)
	}
}

// settleExit settles record id of a command yes, by the screen: the pane is
// an idle shell after it (sendExitKeys).
func (m *Manager) settleExit(ctx context.Context, id int64) {
	if id != 0 {
		m.settleDelivery(ctx, id, store.DeliveryYes, store.ProofScreen, "")
	}
}

// abandonDelivery settles record id abandoned (none for id 0).
func (m *Manager) abandonDelivery(ctx context.Context, id int64) {
	if id != 0 {
		m.settleDelivery(ctx, id, store.DeliveryAbandoned, "", "")
	}
}

// dialogAte settles session s's open record of text no, by the screen: a
// startup dialog ate the text, which is about to be typed again (codexRetry).
func (m *Manager) dialogAte(ctx context.Context, s store.Session, text string) {
	if m.d.Store == nil {
		return
	}
	d, err := m.d.Store.OpenDeliveryOf(ctx, s.ID)
	if err != nil || d.Digest != PromptDigest(text) {
		return
	}
	m.settleDelivery(ctx, d.ID, store.DeliveryNo, store.ProofScreen, "")
}

// abandonDeliveries settles session s's open record abandoned: its session
// is parked or closed (retireAs).
func (m *Manager) abandonDeliveries(ctx context.Context, s store.Session) {
	if m.d.Store == nil {
		return
	}
	if d, err := m.d.Store.OpenDeliveryOf(ctx, s.ID); err == nil {
		m.abandonDelivery(ctx, d.ID)
	}
}

// awaitDelivery holds a text to session s while a record of an earlier text
// to it is open, where the records decide (holdsDeliveries): it settles the
// record from what it can read (reconcileDelivery) every deliveryPoll, and
// refuses with ErrDeliveryOpen, nothing typed, once DeliveryWait has passed.
// On herdr it returns at once (openDelivery abandons the open record). A
// registry it cannot read refuses too.
func (m *Manager) awaitDelivery(ctx context.Context, s store.Session) error {
	if m.d.Store == nil || !m.holdsDeliveriesOf(s) {
		return nil
	}
	for poll := 0; ; poll++ {
		d, err := m.d.Store.OpenDeliveryOf(ctx, s.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("%s: the delivery records: %w: %w", s.Role, err, ErrDeliveryOpen)
		case m.reconcileDelivery(ctx, d):
			continue // settled: none other is open, as the next read shows
		case time.Duration(poll)*deliveryPoll >= DeliveryWait:
			return fmt.Errorf("%s: a %s typed at %s is not proven yet after %s: %w", s.Role, d.What,
				d.CreatedAt.Local().Format("15:04:05"), DeliveryWait, ErrDeliveryOpen)
		}
		if err := m.sleep(ctx, deliveryPoll); err != nil {
			return err
		}
	}
}

// mayType reports whether a text may go to session s at once, with no
// wait (continueAfterDeny, on an observe pass): always on herdr; where the
// records decide, when the session has no open record, or its open record
// settles at this look.
func (m *Manager) mayType(ctx context.Context, s store.Session) bool {
	if m.d.Store == nil || !m.holdsDeliveriesOf(s) {
		return true
	}
	d, err := m.d.Store.OpenDeliveryOf(ctx, s.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return true
	case err != nil:
		return false
	}
	return m.reconcileDelivery(ctx, d)
}

// ReconcileDeliveries settles the open delivery records it can
// (reconcileDelivery), each in its turn; the daemons call it at their start,
// and every observe pass does. A failure to read them is returned.
func (m *Manager) ReconcileDeliveries(ctx context.Context) error {
	if m.d.Store == nil {
		return nil
	}
	open, err := m.d.Store.OpenDeliveries(ctx)
	if err != nil {
		return fmt.Errorf("agents: delivery records: %w", err)
	}
	ids := make(map[int64]bool, len(open))
	for _, d := range open {
		ids[d.ID] = true
	}
	m.forgetLooks(ids, 0) // records settled elsewhere (a later text, the factory's proof)
	for _, d := range open {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		m.reconcileDelivery(ctx, d)
	}
	return nil
}

// reconcileDelivery settles open record d when something proves it, and
// reports whether it closed:
//   - yes, by the transcript: a user turn with d's digest, stamped at or
//     after d's intent, in its session's transcript or rollout after the
//     record's cursor (provenByTranscript);
//   - abandoned: its session is gone, parked or closed, or was launched
//     again since (another generation), or its run ended after the record
//     was written (failed, abandoned, ended or verified);
//   - unknown, still open: a record left in intent or sent by an earlier
//     daemon (written before this Manager started), whose typing a crash or
//     a stop cut short with no proof either way.
//
// Anything else stays as it is: a typing under way, or one the transcript
// may still show.
func (m *Manager) reconcileDelivery(ctx context.Context, d store.Delivery) bool {
	s, err := m.d.Store.SessionByID(ctx, d.SessionID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		m.logErr(ctx, err, "agents: delivery record %d: %v", d.ID, err)
		return false
	}
	if err == nil {
		if conv, ok := m.provenByTranscript(s, d); ok {
			m.settleDelivery(ctx, d.ID, store.DeliveryYes, store.ProofTranscript, conv)
			m.forgetLooks(nil, d.ID)
			m.adoptProvenID(ctx, s, conv)
			return true
		}
	}
	if err != nil || m.deliveryOver(ctx, s, d) {
		m.settleDelivery(ctx, d.ID, store.DeliveryAbandoned, "", "")
		m.forgetLooks(nil, d.ID)
		return true
	}
	if (d.State == store.DeliveryIntent || d.State == store.DeliverySent) && d.CreatedAt.Before(m.started) {
		m.settleDelivery(ctx, d.ID, store.DeliveryUnknown, "", "")
	}
	return m.holdsDeliveriesOf(s) && m.settledByLook(ctx, s, d)
}

// SessionIDFromTranscript is EventSessionID's source of an id a delivery's
// proof found: the transcript in the session's project folder that holds a
// text magnum typed to it (adoptProvenID).
const SessionIDFromTranscript = "transcript"

// adoptProvenID records conv, the conversation whose transcript proved a
// text typed to session s (provenByTranscript), as s's session id when s
// has none: a Claude session whose SessionStart hook never reported (on
// 2026-12-09 the one of some 220 since 2026-12-05) otherwise keeps no id
// for good, so it is never resumed, its next texts' records are proven only
// through its folder, and the idle park keeps it until the PR's park. The
// write is the hook's (adoptHookID): compare-and-set on a live row that still
// has no id, never an id another session holds, with one EventSessionID
// (source SessionIDFromTranscript). A row with an id keeps it.
func (m *Manager) adoptProvenID(ctx context.Context, s store.Session, conv string) {
	if conv == "" || store.Deref(s.SessionID) != "" || !agentID.MatchString(conv) || !isLive(s) {
		return
	}
	if held, err := m.d.Store.SessionIDHeld(ctx, conv, s.ID); err != nil || held {
		m.logAt(slog.LevelInfo, "agents: %s (session %d): its transcript %s proved a text typed to it, but its id is not recorded: another session holds it (%v)",
			s.Role, s.ID, conv, err)
		return
	}
	err := m.d.Store.TransitionSession(ctx, s.ID, liveStates, "", func(u *store.SessionUpdate) {
		u.Where("session_id", nil)
		u.Set("session_id", conv)
	})
	if err != nil {
		if !errors.Is(err, store.ErrConflict) {
			m.logErr(ctx, err, "agents: %s (session %d): record the session id its transcript proved: %v", s.Role, s.ID, err)
		}
		return
	}
	m.event(ctx, m.prSubject(ctx, s.PRID), "info", EventSessionID,
		fmt.Sprintf("%s: session id %s from the transcript that proved a text typed to it; its SessionStart hook gave none", s.Role, conv),
		map[string]any{"role": s.Role, "session": s.ID, "session_id": conv, "source": SessionIDFromTranscript})
}

// settledByLook settles open record d of session s where the records
// decide by a look at its agent, so that no record holds the session's
// next text for good:
//   - a command, which no transcript proves, once its quit's wait is over
//     (QuitIdleTimeout after the record): by the process (commandLook);
//   - a text of a kind magnum reads the turns of: by the proof of a miss
//     (missProven).
//
// A record neither settles stays open until its run or its session ends
// (deliveryOver), and holds the session's next text until then.
func (m *Manager) settledByLook(ctx context.Context, s store.Session, d store.Delivery) bool {
	switch {
	case d.What == store.DeliverCommand:
		return !m.now().Before(d.CreatedAt.Add(QuitIdleTimeout)) && m.commandLook(ctx, s, d.ID)
	case keepsTranscript(m.sessionKind(s)):
		return m.missProven(ctx, s, d)
	}
	return false
}

// commandLook settles record id of a command typed into session s's pane
// by what the pane runs now, and reports whether it did: the pane gone,
// abandoned; an idle shell, yes by the screen (the agent quit); the agent
// at rest (atRest) at an empty composer (composerEmpty), no by the screen
// (the command did not take, as far as the screen shows). An agent at
// work, a dialog, a composer that still holds text (the command may yet be
// sent, and a next text would be pasted after it), or a pane it cannot
// read leaves the record open.
func (m *Manager) commandLook(ctx context.Context, s store.Session, id int64) bool {
	pane := store.Deref(s.HerdrPaneID)
	if pane == "" {
		return false
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	switch {
	case isGone(err):
		m.abandonDelivery(ctx, id)
		return true
	case err != nil:
		return false
	case herdr.IdleShell(pi):
		m.settleExit(ctx, id)
		return true
	}
	if text, ok := m.atRest(ctx, pane); ok && composerEmpty(text) {
		m.settleDelivery(ctx, id, store.DeliveryNo, store.ProofScreen, "")
		return true
	}
	return false
}

// atRest reports whether the agent in pane is at rest: its status idle or
// done, its visible screen (text) showing no dialog magnum knows.
func (m *Manager) atRest(ctx context.Context, pane string) (text string, ok bool) {
	p, err := m.d.Herdr.PaneGet(ctx, pane)
	if err != nil || !idleStatus(p.AgentStatus) {
		return "", false
	}
	text, err = m.readVisible(ctx, paneRef{pane: pane})
	if err != nil || dialogShown(text) {
		return "", false
	}
	return text, true
}

// missMark is the first look of a proof of a miss under way: when it
// looked, and how it found the text missed (missLook's proof).
type missMark struct {
	at time.Time
	by string
}

// missProven is the proof of a miss, for any record of a text to an agent
// whose turns magnum reads: record d of a text typed into session s's agent
// is missed once two looks at least MissAfter apart each found it missed
// the same way (missLook), no look between them finding otherwise. The
// transcript's own look (provenByTranscript, just before each) found no
// user turn with the text after the record's cursor. A miss settles the
// record no by what found it (the transcript written past the record, or
// the screen with the transcript showing nothing after it) only when
// nothing shows that the agent took the text (taken): one it may have
// taken settles unknown instead, and its run's end abandons the record
// (deliveryOver). A missed prompt of a run never acked ends its run as not
// delivered (endUndelivered). It reports whether the record closed.
func (m *Manager) missProven(ctx context.Context, s store.Session, d store.Delivery) bool {
	now := m.now()
	by := m.missLook(ctx, s, d)
	m.mu.Lock()
	first, seen := m.misses[d.ID]
	switch {
	case by == "":
		delete(m.misses, d.ID)
	case !seen || first.by != by:
		m.misses[d.ID] = missMark{at: now, by: by}
		seen = false
	}
	m.mu.Unlock()
	if by == "" || !seen || now.Sub(first.at) < MissAfter {
		return false
	}
	took, err := m.taken(ctx, s, d)
	switch {
	case err != nil:
		m.logErr(ctx, err, "agents: delivery record %d: %v", d.ID, err)
		return false
	case took:
		if d.State != store.DeliveryUnknown {
			m.settleDelivery(ctx, d.ID, store.DeliveryUnknown, "", "")
		}
		m.forgetLooks(nil, d.ID)
		return false
	}
	m.settleDelivery(ctx, d.ID, store.DeliveryNo, by, "")
	m.forgetLooks(nil, d.ID)
	m.endUndelivered(ctx, s, d, by)
	return true
}

// missLook is one look of the proof of a miss of record d of session s:
// with the agent at rest (atRest) at an empty composer (composerEmpty: no
// text waits there to be sent), the proof it found: store.ProofTranscript
// when the agent's transcript or rollout (the file the session's id names
// now, else the record's cursor's) holds a line stamped after the record
// (the agent wrote past the text), else store.ProofScreen (the file shows
// nothing after the record, or there is none: the screen alone says the
// text is not there). "" when the agent is not so at rest.
func (m *Manager) missLook(ctx context.Context, s store.Session, d store.Delivery) string {
	text, ok := m.atRest(ctx, store.Deref(s.HerdrPaneID))
	if !ok || !composerEmpty(text) {
		return ""
	}
	path := d.Cursor.Path
	if sid := store.Deref(s.SessionID); sid != "" {
		if p, err := m.conversationPath(s, sid); err == nil {
			path = p
		}
	}
	if path != "" && writtenAfter(path, d.CreatedAt) {
		return store.ProofTranscript
	}
	return store.ProofScreen
}

// taken reports whether anything shows that the agent of session s took
// the text of record d since its typing began (the record's intent, which
// typeText writes right before it types): the record's run moved to
// working since (the prompt's ack, or an observe pass that saw the agent
// at work on it), the session's hooks took a prompt since or say the agent
// works (hooksWorkedSince), or its pane reported the agent at work since
// (paneWorkedSince). A run it cannot read is an error.
func (m *Manager) taken(ctx context.Context, s store.Session, d store.Delivery) (bool, error) {
	since := d.CreatedAt
	if d.RunID != nil {
		run, err := m.d.Store.RunByID(ctx, *d.RunID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return false, err
		case run.WorkingSeenAt != nil && !run.WorkingSeenAt.Before(since):
			return true, nil
		}
	}
	return m.hooksWorkedSince(s.ID, since) || m.paneWorkedSince(s.ID, since), nil
}

// endUndelivered ends the run of missed record d of session s, by (the
// proof), as not delivered: the record of a run's own prompt or
// continuation whose run is still submitted (its ack never came) has the
// run abandoned with why, so its round or stage goes on now, not at its
// time-up, and Ended's channel closes. Any other record ends nothing (a
// note's run goes on).
func (m *Manager) endUndelivered(ctx context.Context, s store.Session, d store.Delivery, by string) {
	if d.RunID == nil || (d.What != store.DeliverPrompt && d.What != store.DeliverContinue) {
		return
	}
	why := fmt.Sprintf("agents: %s (session %d): the %s never reached the agent: it rests at an empty composer, "+
		"and nothing showed it took the text (its delivery record settled no by the %s)", s.Role, s.ID, d.What, by)
	err := m.d.Store.TransitionRun(context.WithoutCancel(ctx), *d.RunID, []string{store.RunSubmitted}, store.RunAbandoned, func(u *store.RunUpdate) {
		u.Set("error", why)
		u.Set("ended_at", m.now())
	})
	switch {
	case err == nil:
		m.logf("%s; run %s ends", why, *d.RunID)
		m.wakeEnded()
	case !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrNotFound):
		m.logErr(ctx, err, "agents: run %s: end as not delivered: %v", *d.RunID, err)
	}
}

// writtenAfter reports whether the last line of the transcript or rollout
// at path that carries a stamp was stamped after at.
func writtenAfter(path string, at time.Time) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	var last time.Time
	_, _, ok, err := lastLine(f, fi.Size(), func(line []byte) bool {
		var l struct {
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(line, &l) != nil || l.Timestamp.IsZero() {
			return false
		}
		last = l.Timestamp
		return true
	})
	return err == nil && ok && last.After(at)
}

// deliveryOver reports whether record d of session s is given up with its
// session (parked or closed, or launched again: another generation) or its
// run (ended at or after the record: a Retell's run, ended before it and
// back at work, is not).
func (m *Manager) deliveryOver(ctx context.Context, s store.Session, d store.Delivery) bool {
	if s.Generation != d.Generation || (s.State != store.SessionStarting && s.State != store.SessionLive && s.State != store.SessionLost) {
		return true
	}
	if d.RunID == nil {
		return false
	}
	run, err := m.d.Store.RunByID(ctx, *d.RunID)
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	if err != nil {
		return false
	}
	switch run.State {
	case store.RunEnded, store.RunVerified, store.RunFailed, store.RunAbandoned:
		return run.EndedAt == nil || !run.EndedAt.Before(d.CreatedAt)
	}
	return false
}

// provenByTranscript looks for record d's text in the transcript or rollout
// of session s: from the record's cursor in the file it names, then in the
// file the session's id names now (a conversation whose id was not known at
// the intent), and, for a Claude session whose conversation had no file yet
// and whose id names none still, in its project folder: the one transcript
// there, changed since the intent, that holds the text (two such files
// prove nothing). Each file is read from where the record's last look at it
// stopped (proofFrom), so an observe pass reads only what it gained since,
// and from its start when it shrank. conv is the agent's session id the
// proof found.
func (m *Manager) provenByTranscript(s store.Session, d store.Delivery) (conv string, ok bool) {
	kind := m.sessionKind(s)
	if !keepsTranscript(kind) {
		return "", false
	}
	since := d.CreatedAt.Add(-deliverySlack)
	if p := d.Cursor.Path; p != "" && m.proofIn(kind, d, p, d.Cursor.Size, since) {
		return store.Deref(d.Conversation), true
	}
	named := false // the session's id names its file: the folder is no longer read
	if sid := store.Deref(s.SessionID); sid != "" {
		path, err := m.conversationPath(s, sid)
		named = err == nil
		if named && path != d.Cursor.Path && m.proofIn(kind, d, path, 0, since) {
			return sid, true
		}
	}
	if kind == KindClaude && d.Cursor.Dir != "" && !named {
		return m.provenInFolder(d, since)
	}
	return "", false
}

// conversationPath is the file where session s's agent keeps conversation
// sid: a Claude transcript, else a Codex rollout.
func (m *Manager) conversationPath(s store.Session, sid string) (string, error) {
	if m.sessionKind(s) == KindClaude {
		return m.transcriptPath(s, sid)
	}
	return m.rolloutPath(s, sid)
}

// proofIn reports whether the file at path of an agent of kind holds a user
// turn with record d's text stamped at or after since, read from where d's
// last look at it stopped (start at the first look; the file's start when
// it shrank below that), and notes how far this look read when it did not.
func (m *Manager) proofIn(kind string, d store.Delivery, path string, start int64, since time.Time) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	size := fi.Size()
	m.mu.Lock()
	if at, seen := m.proofReads[d.ID][path]; seen {
		start = at
	}
	m.mu.Unlock()
	if size < start {
		start = 0 // a file written anew: read it whole
	}
	if start == size {
		return false // nothing new
	}
	if _, found, err := findPrompt(kind, path, start, since, d.Digest, nil); err != nil || found {
		return found
	}
	end := completeLines(path, start, size)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.proofReads[d.ID] == nil {
		m.proofReads[d.ID] = map[string]int64{}
	}
	m.proofReads[d.ID][path] = end
	return false
}

// completeLines is where the complete lines of the file at path between
// from and size end: past the last line end in it, from when it holds none
// (one line still being written, read again next time).
func completeLines(path string, from, size int64) int64 {
	f, err := os.Open(path)
	if err != nil {
		return from
	}
	defer f.Close()
	buf := make([]byte, min(int64(transcriptChunk), size-from))
	for end := size; end > from; {
		n := min(int64(len(buf)), end-from)
		at := end - n
		if _, err := f.ReadAt(buf[:n], at); err != nil && !errors.Is(err, io.EOF) {
			return from
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return at + int64(i) + 1
		}
		end = at
	}
	return from
}

// forgetLooks forgets the looks at records that are no longer open: how
// far their proofs read each file, and when a miss was first seen (open:
// the ids still open; nil forgets id alone).
func (m *Manager) forgetLooks(open map[int64]bool, id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if open == nil {
		delete(m.proofReads, id)
		delete(m.misses, id)
		return
	}
	for k := range m.proofReads {
		if !open[k] {
			delete(m.proofReads, k)
		}
	}
	for k := range m.misses {
		if !open[k] {
			delete(m.misses, k)
		}
	}
}

// provenInFolder looks for record d's text in the Claude transcripts of its
// project folder (d.Cursor.Dir) changed at or after since, each read from
// where the record's last look at it stopped (proofIn): the session id of
// the one that holds it, ok false when none or more than one does.
func (m *Manager) provenInFolder(d store.Delivery, since time.Time) (conv string, ok bool) {
	paths, err := filepath.Glob(filepath.Join(d.Cursor.Dir, "*.jsonl"))
	if err != nil {
		return "", false
	}
	for _, p := range paths {
		if fi, err := os.Stat(p); err != nil || fi.ModTime().Before(since) {
			continue
		}
		if !m.proofIn(KindClaude, d, p, 0, since) {
			continue
		}
		if ok {
			return "", false // two conversations hold it: no proof which
		}
		conv, ok = strings.TrimSuffix(filepath.Base(p), ".jsonl"), true
	}
	return conv, ok
}

// Typed is what the delivery records of a run say of a text typed within
// it (Manager.Typed).
type Typed int

const (
	// TypedUnrecorded is no record of the text, on herdr, whose records are
	// shadow (one the registry refused is logged and the text typed all the
	// same): nothing is known from the records.
	TypedUnrecorded Typed = iota
	// TypedNever is nothing typed: the record settled no, or there is no
	// record where every text gets one before its first byte (Rex,
	// herdr-core).
	TypedNever
	// TypedMaybe is typed, or about to be, with no proof yet (intent, sent,
	// unknown) or none ever to come (abandoned).
	TypedMaybe
	// TypedProven is proven by the transcript or the backend's ack.
	TypedProven
)

// Typed reads what the records of run runID say of the text of digest
// digest (PromptDigest) typed within it: its newest record of that digest.
// The factory reads it to tell a prompt never typed from one typed and not
// proven.
func (m *Manager) Typed(ctx context.Context, runID, digest string) (Typed, error) {
	if m.d.Store == nil {
		return TypedUnrecorded, nil
	}
	ds, err := m.d.Store.DeliveriesOfRun(ctx, runID)
	if err != nil {
		return TypedUnrecorded, err
	}
	var newest *store.Delivery
	for _, d := range slices.Backward(ds) {
		if d.Digest == digest {
			newest = &d
			break
		}
	}
	switch {
	case newest == nil && m.holdsDeliveries():
		return TypedNever, nil
	case newest == nil:
		return TypedUnrecorded, nil
	}
	switch newest.State {
	case store.DeliveryNo:
		return TypedNever, nil
	case store.DeliveryYes:
		return TypedProven, nil
	}
	return TypedMaybe, nil
}

// SettleRunDelivery settles the open record of the text of digest typed
// within run runID to state (store.DeliveryNo, store.DeliveryAbandoned)
// with proof, for what the factory proved of a prompt: a miss (no, by the
// transcript: two reads RedeliverAfter apart with no turn of it) or your
// letting it go (abandoned, by the operator). Where the records decide, the
// session's next text no longer waits for it.
func (m *Manager) SettleRunDelivery(ctx context.Context, runID, digest, state, proof string) {
	if m.d.Store == nil || runID == "" {
		return
	}
	ds, err := m.d.Store.DeliveriesOfRun(ctx, runID)
	if err != nil {
		m.logErr(ctx, err, "agents: delivery records of run %s: %v", runID, err)
		return
	}
	for _, d := range ds {
		if d.Digest == digest && store.OpenDeliveryState(d.State) {
			m.settleDelivery(ctx, d.ID, state, proof, "")
		}
	}
}

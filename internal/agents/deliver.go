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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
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
	AgentStopPromptPhased(ctx context.Context, target, text string, sent func()) (stopped bool, err error)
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

// backendName is the backend a record names: the hint backend (rex,
// herdr-core), else herdr.
func (m *Manager) backendName() string {
	if b := m.hintBackend(); b != "" {
		return b
	}
	return "herdr"
}

// holdsDeliveries reports whether the Manager's records decide (a hint
// backend: Rex, herdr-core), so an open record holds the next text to its
// session and a text with no record is never typed; on herdr they are
// shadow.
func (m *Manager) holdsDeliveries() bool { return m.hintBackend() != "" }

// typeText types text, as what (store.Deliver*), into the agent of session
// s within run runID ("" for none) under a delivery record: the record is
// written first (openDelivery: its refusal types nothing), send types the
// text, calling sent once it is typed where the backend says so (else its
// nil error moves the record to sent), and send's error settles the record
// (settleTyped).
func (m *Manager) typeText(ctx context.Context, s store.Session, runID, what, text string, send func(sent func()) error) error {
	id, err := m.openDelivery(ctx, s, runID, what, text)
	if err != nil {
		return err
	}
	moved := false
	err = send(func() {
		moved = true
		m.deliverySent(ctx, id)
	})
	if err == nil && !moved {
		m.deliverySent(ctx, id)
	}
	m.settleTyped(ctx, s, id, err)
	return err
}

// agentPrompt is Herdr.AgentPrompt of text to session s's agent, as what
// within run runID, under a delivery record (typeText); through the
// phased prompt where the Herdr has one.
func (m *Manager) agentPrompt(ctx context.Context, s store.Session, runID, what, text string, wait *herdr.PromptWait) (herdr.AgentInfo, error) {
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
	hold := m.holdsDeliveries()
	d := store.Delivery{SessionID: s.ID, Generation: s.Generation, What: what, Backend: m.backendName(),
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

// settleTyped settles record id of a text typed into session s's agent
// from the typing's error err. No error: on herdr its ack (yes, ack), and
// where the records decide, the backend's word only for a kind whose turns
// magnum cannot read (yes, ack); a Claude or Codex agent's stays sent for its
// transcript to prove (ReconcileDeliveries). An error that proves nothing was
// typed (typedNothing: not ready, blocked or gone before the paste; herdr
// unreachable) is no, ack. Any other error may have left the text in the
// agent: unknown, open until the transcript, its run or its session settles
// it.
func (m *Manager) settleTyped(ctx context.Context, s store.Session, id int64, err error) {
	if id == 0 {
		return
	}
	switch {
	case err == nil && m.holdsDeliveries() && keepsTranscript(m.sessionKind(s)):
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
	if m.d.Store == nil || !m.holdsDeliveries() {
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
	if m.d.Store == nil || !m.holdsDeliveries() {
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
			return true
		}
	}
	if err != nil || m.deliveryOver(ctx, s, d) {
		m.settleDelivery(ctx, d.ID, store.DeliveryAbandoned, "", "")
		return true
	}
	if (d.State == store.DeliveryIntent || d.State == store.DeliverySent) && d.CreatedAt.Before(m.started) {
		m.settleDelivery(ctx, d.ID, store.DeliveryUnknown, "", "")
	}
	return false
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
// the intent), and, for a Claude session whose conversation had no file yet,
// in its project folder: the one transcript there, changed since the intent,
// that holds the text (two such files prove nothing). conv is the agent's
// session id the proof found.
func (m *Manager) provenByTranscript(s store.Session, d store.Delivery) (conv string, ok bool) {
	kind := m.sessionKind(s)
	if !keepsTranscript(kind) {
		return "", false
	}
	since := d.CreatedAt.Add(-deliverySlack)
	if p := d.Cursor.Path; p != "" {
		from := d.Cursor.Size
		if fi, err := os.Stat(p); err == nil && fi.Size() < from {
			from = 0 // a file written anew: read it whole
		}
		if _, found, err := findPrompt(kind, p, from, since, d.Digest, nil); err == nil && found {
			return store.Deref(d.Conversation), true
		}
	}
	if sid := store.Deref(s.SessionID); sid != "" {
		var path string
		var err error
		if kind == KindClaude {
			path, err = m.transcriptPath(s, sid)
		} else {
			path, err = m.rolloutPath(s, sid)
		}
		if err == nil && path != d.Cursor.Path {
			if _, found, err := findPrompt(kind, path, 0, since, d.Digest, nil); err == nil && found {
				return sid, true
			}
		}
	}
	if kind == KindClaude && d.Cursor.Dir != "" {
		return provenInFolder(d.Cursor.Dir, since, d.Digest)
	}
	return "", false
}

// provenInFolder looks for a text of digest in the Claude transcripts of a
// project folder changed at or after since: the session id of the one that
// holds it, ok false when none or more than one does.
func provenInFolder(dir string, since time.Time, digest string) (conv string, ok bool) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return "", false
	}
	for _, p := range paths {
		if fi, err := os.Stat(p); err != nil || fi.ModTime().Before(since) {
			continue
		}
		if _, found, err := findPrompt(KindClaude, p, 0, since, digest, nil); err != nil || !found {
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

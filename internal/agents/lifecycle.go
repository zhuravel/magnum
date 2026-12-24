package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// EventParkForced is recorded when a hard park (ParkHard) closed the pane
// of an agent that was still its pane's foreground process after ctrl+c
// and its kind's exit keys; it names the role, the pane and the cause,
// never the pane's text.
const EventParkForced = "pr.park_forced"

// The causes EventParkForced records: parkForcedCause after the exit keys,
// parkKeptCause for a pane closed in their place, whose composer kept the
// text the hard quit saved (exitKeysRelook).
const (
	parkForcedCause = "no idle shell after ctrl+c and the exit keys; pane closed"
	parkKeptCause   = "its composer kept the text the hard quit saved, so no exit keys; pane closed"
)

// Quit stops a session's agent the way a human would: ctrl+c, 1 s, ctrl+c,
// then waits up to QuitIdleTimeout for the pane to be an idle shell again
// (ErrBusy otherwise, session unchanged, herdr's timeout in the chain). An
// agent of a kind with exit keys that herdr lists for a session with a pane
// is quit as the early park quits it (earlyQuit: one ctrl+c, then its exit
// keys, each after the look at the session's own conversation idle at a
// bare composer, which off herdr needs the record of its agent's own hooks
// from the pane, ErrBusy with no key sent otherwise): two ctrl+c did not
// quit Claude 2.1.303 nor 2.1.311 at its idle prompt, and the quit before
// a checkout that changed AGENTS.md failed every attempt. Such an agent
// that herdr lists in the session's pane with no conversation named gets
// its two ctrl+c only after a look at the pane (its agent leading it, idle
// or done, no dialog, a bare composer), and the second after that look
// again: anything else is a *QuitLookError (ErrBusy), no key sent from
// then on. The session id is captured first (RecordSessionID); the session
// becomes parked when it is resumable (an agent session with a session id
// whose kind reports ids), else closed. A pane or agent that is already gone counts as quit.
// For a shell role's pane this interrupts the running command. A note Tell
// types to the session goes first, whole, and none goes during the quit
// (turnAt).
func (m *Manager) Quit(ctx context.Context, s store.Session) error {
	release, err := m.turnAt(ctx, s.ID)
	if err != nil {
		return fmt.Errorf("agents: quit session %d: %w", s.ID, err)
	}
	defer release()
	return m.quitPlain(ctx, s)
}

// ForceTerms is what a caller of QuitOrForce lets the hard quit clear and
// where it keeps it first: Composer is the digest of the composer's text
// (QuitLookError.Digest) the hard quit may clear ("": a bare composer
// only), and DraftDir the folder that text is saved to before (one file per
// clear, 0600; paths.Layout.PRDrafts), whose parent the write is confined
// to: a DraftDir that is a symlink gets nothing. Draft is the file an
// earlier hard quit saved that text to (its ForceOutcome.Draft): a look
// that finds the text names that file and saves no other copy while it is
// a regular file in DraftDir itself, and saves the text again otherwise.
type ForceTerms struct {
	Composer string
	DraftDir string
	Draft    string
}

// ForceOutcome is what QuitOrForce did past the plain quit: Forced, the
// hard quit ran (its look passed and its first key was accepted), whatever
// it then returned; false when the plain quit took, decide declined, the
// session was out of the way before the hard quit (retired since, its pane
// gone or an idle shell), which is no hard quit to report, or no key of the
// hard quit went (its agent left between the look and the key, or another
// process group led the pane). Draft is the file the composer's text was
// saved to ("" none), also when the hard quit then failed.
type ForceOutcome struct {
	Forced bool
	Draft  string
}

// QuitOrForce quits session s as Quit does and, when that fails, asks
// decide (with the failure) whether to go on the hard way and on what
// terms; false leaves the failure as it is. It holds the session's turn
// from the plain quit through the hard one, so no note Tell types goes in
// between. Before the hard quit's first key it reads the session's row
// again (an id recorded since the caller read it parks the session as
// resumable) and looks at its pane (forceLook): the session's agent of its
// kind must lead it, at rest, with no dialog on its screen and a bare
// composer, or the text terms.Composer names, which is saved to
// terms.DraftDir first; anything else is a *QuitLookError (ErrBusy) with
// nothing typed after the plain quit's keys. A row that cannot be read
// again is ErrBusy too, nothing typed (a wait, never a failure of the
// agent's), and a row no longer live ends it with nothing done
// (out.Forced false). The hard quit's ctrl+c and exit keys go only while
// the process group the look saw leads the pane (off herdr; leaderKeys),
// its second ctrl+c only after that look again, and its exit keys only
// after that look once more finds a bare composer (a *QuitLookError
// otherwise, out.Forced true: its first ctrl+c went), so text typed during
// its wait gets no /exit appended and its pane is not closed.
func (m *Manager) QuitOrForce(ctx context.Context, s store.Session, decide func(error) (ForceTerms, bool)) (out ForceOutcome, err error) {
	release, err := m.turnAt(ctx, s.ID)
	if err != nil {
		return out, fmt.Errorf("agents: quit session %d: %w", s.ID, err)
	}
	defer release()
	err = m.quitPlain(ctx, s)
	if err == nil {
		return out, nil
	}
	terms, ok := decide(err)
	if !ok {
		return out, err
	}
	fresh, err := m.d.Store.SessionByID(ctx, s.ID)
	switch {
	case err != nil:
		return out, fmt.Errorf("agents: quit session %d: read it again before its hard quit, no key sent: %w: %w", s.ID, err, ErrBusy)
	case !isLive(fresh):
		return out, nil // retired since: out of the way, no hard quit
	}
	look, err := m.forceLook(ctx, fresh, terms)
	out.Draft = look.draft
	switch {
	case err != nil:
		return out, err
	case look.gone:
		return out, m.retire(ctx, fresh)
	}
	keys := keyPlan{leader: look.leader, relook: m.relookAt(fresh, look.agent, look.leader), allow: terms.Composer}
	err = m.quitFrom(ctx, fresh, true, &keys)
	out.Forced = keys.sent
	return out, err
}

// quitPlain is Quit within the session's turn. A session of a kind with
// exit keys whose agent the snapshot shows in its pane but names no
// conversation gets the two ctrl+c only after the look at its pane at rest
// (restLook, with its kind: its agent leading the pane, idle or done, no
// dialog, a bare composer; a *QuitLookError and no key otherwise), the
// second only after that look again (relookAt), and they go only while the
// group that look saw leads the pane (off herdr).
func (m *Manager) quitPlain(ctx context.Context, s store.Session) error {
	a, ok, found, err := m.exitKeysAgent(ctx, s)
	switch {
	case err != nil:
		return err
	case !ok && found:
		look, quit, err := m.restLook(ctx, s, store.Deref(s.HerdrPaneID), a, "before its ctrl+c, no key sent", "", m.sessionKind(s))
		switch {
		case err != nil:
			return err
		case quit:
			return m.retire(ctx, s)
		}
		leader := m.lookLeader(store.Deref(s.HerdrPaneID), look)
		return m.quitFrom(ctx, s, false, &keyPlan{leader: leader, relook: m.relookAt(s, a, leader)})
	case !ok:
		return m.quit(ctx, s, false)
	}
	_, waited, err := m.earlyQuit(ctx, &s, a)
	switch {
	case err != nil:
		return err
	case waited != nil:
		return quitBusy(s, waited)
	}
	return m.retire(ctx, s)
}

// exitKeysAgent is the agent Quit quits with its kind's exit keys
// (earlyQuit), from a fresh snapshot: ok only for a session with a pane
// whose kind has exit keys and whose agent herdr lists with a conversation
// it or the row names (earlyQuit's look sends nothing without one). found:
// such a session's agent is in its pane, named or not (quitPlain looks at
// an unnamed one before its ctrl+c).
func (m *Manager) exitKeysAgent(ctx context.Context, s store.Session) (a herdr.AgentInfo, ok, found bool, err error) {
	pane := store.Deref(s.HerdrPaneID)
	if k, has := m.kindSpec(m.sessionKind(s)); !has || len(k.ExitKeys) == 0 || pane == "" {
		return a, false, false, nil
	}
	snap, err := m.d.Herdr.Snapshot(ctx)
	if err != nil {
		return a, false, false, fmt.Errorf("agents: quit session %d: read the panes before its quit: %w", s.ID, err)
	}
	a, has := findAgent(snap, s)
	named := store.Deref(s.SessionID) != "" || (a.AgentSession != nil && a.AgentSession.Value != "")
	return a, has && named, has && a.PaneID == pane, nil
}

// lookLeader is the process group a look at pane saw lead it, off herdr,
// for the keys that follow to need (leaderKeys); 0 on herdr.
func (m *Manager) lookLeader(pane string, look paneAtRest) int {
	if m.hintAt(pane) == "" {
		return 0
	}
	return look.proc.ForegroundPGID
}

// quit is Quit; hard goes on where Quit waits (forceQuit), and its ctrl+c
// go off herdr only while the agent the session's record proves leads the
// pane (hardLeader).
func (m *Manager) quit(ctx context.Context, s store.Session, hard bool) error {
	leader := 0
	if hard {
		var err error
		if leader, err = m.hardLeader(ctx, s); err != nil {
			return fmt.Errorf("agents: quit session %d: %w", s.ID, err)
		}
	}
	return m.quitFrom(ctx, s, hard, &keyPlan{leader: leader})
}

// keyPlan is how a quit's keys go: with leader over 0 (off herdr) each
// only while that process group leads the pane's foreground (leaderKeys);
// with relook set, each ctrl+c after the first only once it found the pane
// as the look before the first did, the composer bare or holding the text
// allow names (ctrlC), and the hard quit's exit keys only once it found the
// composer bare (forceQuit). sent: a ctrl+c was accepted.
type keyPlan struct {
	leader int
	relook func(ctx context.Context, when, allow string) (quit bool, err error)
	allow  string
	sent   bool
}

// The looks again of keyPlan.relook, for their refusals' words.
const (
	secondCtrlCWhen = "before its second ctrl+c, no more keys sent"
	exitKeysWhen    = "before its exit keys, no exit keys sent"
)

// relookAt is the look again at session s's pane before a quit's next key
// (keyPlan.relook), as the early park's look after its pause: quit when
// the pane is an idle shell or gone; else, as the look before the first
// key, a's agent of the session's kind at rest with no dialog and a bare
// composer, or the text allow names (restLook), and off herdr the group
// leader, when over 0, still leading its foreground, checked before a
// composer's refusal too; a *QuitLookError (when says when) otherwise, and
// no more keys go.
func (m *Manager) relookAt(s store.Session, a herdr.AgentInfo, leader int) func(ctx context.Context, when, allow string) (bool, error) {
	pane, kind := store.Deref(s.HerdrPaneID), m.sessionKind(s)
	return func(ctx context.Context, when, allow string) (bool, error) {
		look, quit, err := m.restLook(ctx, s, pane, a, when, allow, kind)
		refused, isLook := errors.AsType[*QuitLookError](err)
		switch {
		case quit:
			return true, nil
		case err != nil && (!isLook || refused.Cause != LookComposer): // a composer's refusal read the foreground first, and may close the pane (exitKeysRelook)
			return false, err
		case leader > 0 && look.proc.ForegroundPGID != leader:
			return false, &QuitLookError{SessionID: s.ID, Cause: LookNoAgent, When: when,
				What: fmt.Sprintf("pane %s shows process group %d leading its foreground, not %d, which the look before its first key saw", pane, look.proc.ForegroundPGID, leader)}
		}
		return false, err
	}
}

// quitFrom is quit with its keys' plan known, the exit keys' with hard too
// (forceQuit: keys.leader over 0 is the group they need, never read again).
func (m *Manager) quitFrom(ctx context.Context, s store.Session, hard bool, keys *keyPlan) error {
	waited, err := m.interrupt(ctx, &s, keys)
	switch {
	case err != nil:
		return err
	case waited != nil && hard:
		return m.forceQuit(ctx, s, store.Deref(s.HerdrPaneID), waited, keys)
	case waited != nil:
		return quitBusy(s, waited)
	}
	return m.retire(ctx, s)
}

// interrupt is a quit up to its retire: the session id is recorded first
// (s.SessionID too), then ctrl+c, 1 s, ctrl+c (as keys says: ctrlC) and a
// wait of up to QuitIdleTimeout for the pane to be an idle shell again.
// waited is herdr's timeout when the pane was still no idle shell then
// (quitBusy says so, forceQuit goes on from there); a pane or agent already
// gone counts as quit.
func (m *Manager) interrupt(ctx context.Context, s *store.Session, keys *keyPlan) (waited, err error) {
	if gone, err := m.ctrlC(ctx, s, 2, keys); err != nil || gone {
		return nil, err
	}
	if pane := store.Deref(s.HerdrPaneID); pane != "" {
		if _, err := m.d.Herdr.WaitIdleShell(ctx, pane, QuitIdleTimeout); err != nil && !isGone(err) {
			if !herdr.IsTimeout(err) {
				return nil, fmt.Errorf("agents: quit session %d: wait for an idle shell after its ctrl+c: %w", s.ID, err)
			}
			return err, nil
		}
	}
	return nil, nil
}

// ctrlC records the session id of s first (s.SessionID too), then sends n
// ctrl+c 1 s apart to its pane, or to its agent when it records no pane
// (interrupt, the early park's earlyQuit). gone: herdr no longer has the
// pane or the agent, which counts as quit. The pane is the one the row
// records, so before both a fresh snapshot must show it is still the
// session's (beforeKeys): otherwise nothing is read from it or sent to it,
// and the quit counts as done when herdr lists the session's agent nowhere,
// or fails with ErrBusy when it shows the agent in another pane. A
// keys.leader over 0 (off herdr: the process the early park's look proved,
// the agent the hard quit's record proves, the group a look saw) must
// still lead the pane's foreground right before each ctrl+c (leaderKeys);
// after a key that check refuses no other key goes, and a pane that shows
// its shell alone within refusedShellWait counts as quit, with no key into
// the shell (the agent quit after the look, or at the first of two
// ctrl+c); otherwise the refusal stands (ErrBusy). Each ctrl+c after the
// first goes only once keys.relook, when set, passed after the pause (its
// quit counts as gone, its error stops the keys); keys.sent says that one
// was accepted.
func (m *Manager) ctrlC(ctx context.Context, s *store.Session, n int, keys *keyPlan) (gone bool, err error) {
	pane := store.Deref(s.HerdrPaneID)
	if pane != "" {
		if gone, err := m.beforeKeys(ctx, *s, pane); err != nil || gone {
			if err != nil {
				return false, fmt.Errorf("agents: quit session %d: %w", s.ID, err)
			}
			return true, nil
		}
	}
	if sid, err := m.RecordSessionID(ctx, *s); err == nil && sid != "" {
		s.SessionID = &sid
	}
	for i := range n {
		if i > 0 {
			if err := m.sleep(ctx, time.Second); err != nil {
				return false, fmt.Errorf("agents: quit session %d: %w", s.ID, err)
			}
			if keys.relook != nil {
				if quit, err := keys.relook(ctx, secondCtrlCWhen, keys.allow); err != nil || quit {
					return quit, err
				}
			}
		}
		var err error
		if pane != "" {
			err = m.leaderKeys(ctx, *s, pane, keys.leader, "at its ctrl+c, no key sent", "ctrl+c")
		} else {
			err = m.d.Herdr.AgentSendKeys(ctx, target(*s), "ctrl+c")
		}
		switch {
		case isGone(err):
			return true, nil
		case errors.Is(err, ErrBusy) && pane != "":
			if m.shellWithin(ctx, pane, refusedShellWait) {
				return true, nil
			}
			return false, fmt.Errorf("agents: quit session %d: %w; its pane showed no idle shell within %s", s.ID, err, refusedShellWait)
		case err != nil:
			return false, fmt.Errorf("agents: quit session %d: %w", s.ID, err)
		}
		keys.sent = true
	}
	return false, nil
}

// refusedShellWait is how long a quit whose key the leader check refused
// waits for the pane's shell (ctrlC): about two of herdr-core's samples,
// which can still name an agent that ended on this machine, where its
// adapter's own look refused the key (the T8 review's P3-2).
const refusedShellWait = time.Second

// shellWithin reports whether pane shows its shell alone within d
// (WaitIdleShell: herdr.IdleShell) or is gone; a process that cannot be
// read shows none.
func (m *Manager) shellWithin(ctx context.Context, pane string, d time.Duration) bool {
	_, err := m.d.Herdr.WaitIdleShell(ctx, pane, d)
	return err == nil || isGone(err)
}

// hardLeader is the process the hard quit's ctrl+c need to lead session s's
// pane right before each of them (ctrlC; the T7 fix round's review, P3-1):
// off herdr, the agent the session's record proves, when that record names
// the pane, is neither ended nor void, and the pane runs its shell, as read
// now (paneConversation.leaderIn); 0 otherwise (on herdr, or no such
// record, with no read), and the ctrl+c then go as they went before it. A
// process that cannot be read while such a record names the pane gets no
// key (ErrBusy); a pane gone is left to ctrlC, which counts it as quit.
func (m *Manager) hardLeader(ctx context.Context, s store.Session) (int, error) {
	pane := store.Deref(s.HerdrPaneID)
	if pane == "" || m.hintAt(pane) == "" {
		return 0, nil
	}
	c, _ := m.paneConversation(ctx, s.ID)
	if c.Pane != pane || c.Ended || c.Void {
		return 0, nil
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	if err != nil && !isGone(err) {
		return 0, fmt.Errorf("the process of %s's pane %s is unreadable before its ctrl+c, no key sent: %w: %w",
			Role(s.Role).Label(), pane, err, ErrBusy)
	}
	return c.leaderIn(pane, pi), nil
}

// quitBusy is the failure of a quit whose pane was still no idle shell
// (waited: herdr's timeout): ErrBusy, with the timeout in the chain.
func quitBusy(s store.Session, waited error) error {
	return fmt.Errorf("agents: quit session %d: %w: %w", s.ID, ErrBusy, waited)
}

// forceQuit goes on with the quit of session s, whose pane was no idle shell
// QuitIdleTimeout after two ctrl+c (waited: that wait's timeout): it sends
// the kind's exit keys (Kind.ExitKeys; none: skipped) and waits
// QuitIdleTimeout again, and an agent they quit is retired as by Quit. A
// pane still not an idle shell is closed alone (Herdr.PaneClose), never its
// workspace, whose other panes may be anyone's (on talkable#11932 a shell
// no session owns shared the PR's), and the session becomes closed, never
// parked, with one EventParkForced. A pane herdr refuses to close fails
// with ErrBusy and herdr's timeout, the session unchanged, as Quit's wait
// does. The keys and the close go to the pane the row records, so first a
// fresh snapshot must show it is still the session's (beforeKeys: herdr
// may have restarted during the wait and given the id to another agent):
// otherwise nothing is sent or closed; a session whose agent herdr lists
// nowhere is retired as by Quit, and one it shows in another pane, or a
// snapshot herdr cannot give, fails the quit with ErrBusy, the session
// unchanged. The exit keys' own look (exitKeysLook) comes last: a screen
// that shows a dialog, where their Enter would answer it, or that cannot
// be read gets no exit keys and no close, the quit failing with ErrBusy,
// the session unchanged (the T7 review's P3-1): a dialog may be the
// operator's to answer (on_permission_prompt = "wait"), and a pane whose
// screen magnum did not read is not one it knows to close. Off herdr the
// keys go only while a process still leads the pane right before them
// (leaderKeys): the agent the session's record proves where the record
// names the pane and the shell it runs and is neither ended nor void, as
// for the ctrl+c before them (hardLeader), else the leader the look saw; a
// pane that process no longer leads gets none, the quit failing the same
// way. A keys.leader over 0 (the ctrl+c's) is the one they need, as is:
// the group the hard quit's look saw (QuitOrForce) stays the target. With
// keys.relook set (QuitOrForce's hard quit alone: QuitHard and ParkHard
// are for turns that hang), that look runs once more, last, and the exit
// keys need its agent at rest at a bare composer: text typed during the
// wait after the ctrl+c (a person's) would get /exit appended and go as a
// prompt, then its pane closed. A refusal is its *QuitLookError, with no
// exit keys and no close, the session unchanged; the text the hard quit
// saved and may clear, still there (a ctrl+c does not clear a
// placeholder), gets the close in place of the exit keys (exitKeysRelook).
func (m *Manager) forceQuit(ctx context.Context, s store.Session, pane string, waited error, keys *keyPlan) error {
	switch gone, err := m.beforeKeys(ctx, s, pane); {
	case err != nil:
		return fmt.Errorf("agents: quit session %d: %w: %w; %w", s.ID, ErrBusy, waited, err)
	case gone:
		return m.retire(ctx, s)
	}
	cause := parkForcedCause
	if k, ok := m.kindSpec(m.sessionKind(s)); ok && len(k.ExitKeys) > 0 {
		quit, still, why, err := m.forceExitKeys(ctx, s, pane, waited, keys, k.ExitKeys)
		switch {
		case err != nil:
			return err
		case quit:
			return m.retire(ctx, s)
		}
		waited, cause = still, why
	}
	if err := m.d.Herdr.PaneClose(ctx, pane); err != nil && !isGone(err) {
		return fmt.Errorf("agents: quit session %d: %w: %w; close pane %s: %w", s.ID, ErrBusy, waited, pane, err)
	}
	if err := m.retireAs(ctx, s, store.SessionClosed); err != nil {
		return err
	}
	m.event(ctx, m.prSubject(ctx, s.PRID), "info", EventParkForced,
		fmt.Sprintf("%s did not quit: %s (pane %s)", s.Role, cause, pane),
		map[string]any{"role": s.Role, "pane": pane, "cause": cause})
	return nil
}

// forceExitKeys is forceQuit's exit keys, exit, for session s's pane,
// whose wait after the ctrl+c timed out (waited): their looks first
// (exitKeysLook, then exitKeysRelook), then the keys and the wait for an
// idle shell (sendExitKeys). quit: the agent quit, by them or before; else
// still is the timeout the close goes on from (a wait that ran out after
// them, waited when they did not go) and cause the close's words
// (parkKeptCause when they did not go for the saved text the composer
// kept), or err why neither may come.
func (m *Manager) forceExitKeys(ctx context.Context, s store.Session, pane string, waited error, keys *keyPlan, exit []string) (quit bool, still error, cause string, err error) {
	leader, quit, err := m.exitKeysLook(ctx, s, pane, keys.leader)
	switch {
	case err != nil:
		return false, nil, "", fmt.Errorf("agents: quit session %d: %w: %w; %w", s.ID, ErrBusy, waited, err)
	case quit:
		return true, nil, "", nil
	}
	switch quit, kept, err := m.exitKeysRelook(ctx, s, waited, keys); {
	case err != nil:
		return false, nil, "", err
	case quit:
		return true, nil, "", nil
	case kept: // saved text a ctrl+c left: the keys would append to it, so the close alone
		return false, waited, parkKeptCause, nil
	}
	sent, timedOut, err := m.sendExitKeys(ctx, s, pane, exit, leader)
	switch {
	case err == nil && timedOut == nil:
		return true, nil, "", nil
	case err != nil && (sent || ctx.Err() != nil || errors.Is(err, ErrBusy)): // ErrBusy: no longer the proven agent's pane, nothing typed
		return false, nil, "", fmt.Errorf("agents: quit session %d: %w", s.ID, err)
	case err != nil: // keys herdr refused (invalid_key, say): the close is all that is left
		m.logErr(ctx, err, "agents: exit keys to %s pane %s of session %d: %v", s.Role, pane, s.ID, err)
		return false, waited, parkForcedCause, nil
	}
	return false, timedOut, parkForcedCause, nil
}

// exitKeysRelook is keys.relook right before the hard quit's exit keys, a
// bare composer needed (forceQuit); nothing to look at without one. kept:
// the composer still holds the text the hard quit was allowed to clear
// (keys.allow, a digest), which its look saved before its first key and
// which its ctrl+c did not clear (a placeholder, a suggestion the screen
// shows as text): the exit keys would append to it, and the pane is closed
// in their place, once the look found the group it needs still leading the
// pane (relookAt: LookNoAgent otherwise, no close). Any other text refuses
// them (LookComposer), a person's typed since included, and so does a
// screen that shows no composer (no digest) where none was allowed. A look that cannot read the pane is a wait, as
// exitKeysLook's: ErrBusy, with waited, the timeout of the wait after the
// ctrl+c, in the chain.
func (m *Manager) exitKeysRelook(ctx context.Context, s store.Session, waited error, keys *keyPlan) (quit, kept bool, err error) {
	if keys.relook == nil {
		return false, false, nil
	}
	quit, err = keys.relook(ctx, exitKeysWhen, "")
	switch look, isLook := errors.AsType[*QuitLookError](err); {
	case err == nil:
		return quit, false, nil
	case isLook && look.Cause == LookComposer && keys.allow != "" && look.Digest == keys.allow:
		return false, true, nil
	case isLook:
		return false, false, err
	}
	return false, false, fmt.Errorf("agents: quit session %d: %w: %w; %w", s.ID, ErrBusy, waited, err)
}

// exitKeysLook is forceQuit's look at pane, session s's, right before its
// exit keys: quit when the pane is gone or, off herdr, an idle shell (the
// agent quit after all: no key). Otherwise, read last, a screen that shows
// a dialog (dialogShown: an Enter would answer it) or cannot be read is an
// error, no key sent, and so is a process off herdr that cannot be read or
// names no foreground. leader is what the keys then need to still lead the
// pane (leaderKeys): off herdr the agent the session's record proves, where
// the record names the pane and the shell it runs and is neither ended nor
// void (paneConversation.leaderIn), whichever process leads the pane now,
// else the pane's foreground leader this look saw; given, when over 0 (the
// ctrl+c's leader), stays the leader; 0 on herdr, where beforeKeys'
// snapshot shows the pane's agent.
func (m *Manager) exitKeysLook(ctx context.Context, s store.Session, pane string, given int) (leader int, quit bool, err error) {
	label := Role(s.Role).Label()
	if m.hintAt(pane) != "" {
		pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
		switch {
		case isGone(err) || err == nil && herdr.IdleShell(pi):
			return 0, true, nil
		case err != nil:
			return 0, false, fmt.Errorf("the process of %s's pane %s is unreadable at its exit keys, no exit keys sent: %w", label, pane, err)
		case pi.ForegroundPGID <= 0:
			return 0, false, fmt.Errorf("pane %s names no foreground of %s's agent at its exit keys, no exit keys sent", pane, label)
		}
		c, _ := m.paneConversation(ctx, s.ID)
		leader = cmp.Or(given, c.leaderIn(pane, pi), pi.ForegroundPGID)
	}
	text, err := m.readVisible(ctx, paneRef{pane: pane})
	switch {
	case isGone(err):
		return 0, true, nil
	case err != nil: // its text alone, as idlePrompt's
		return 0, false, fmt.Errorf("%s's screen is unreadable (%s) at its exit keys, no exit keys sent", label, err.Error())
	case dialogShown(text):
		return 0, false, fmt.Errorf("%s shows a dialog at its exit keys, no exit keys sent", label)
	}
	return leader, false, nil
}

// sendExitKeys sends keys, the exit keys of session s's kind, to pane and
// waits up to QuitIdleTimeout for it to be an idle shell again (forceQuit,
// the early park's earlyQuit): waited is herdr's timeout when it is still
// none, and a pane gone counts as quit. err is herdr's refusal of the keys
// (sent false: the wait never ran) or a wait that failed otherwise (sent).
// The keys are a command under a delivery record (the word they type, such
// as /exit: openDelivery, which a record that cannot be written refuses
// where the records decide, sent false): sent once herdr took them, yes by
// the screen once the pane is an idle shell, no when herdr refused them,
// abandoned when the pane is gone; one still sent when the wait ends is
// abandoned with its session (retireAs). A leader over 0 (the early
// park's, off herdr) must still lead the pane's foreground right before
// them (leaderKeys), else they are no (nothing typed).
func (m *Manager) sendExitKeys(ctx context.Context, s store.Session, pane string, keys []string, leader int) (sent bool, waited, err error) {
	word := keysWord(keys)
	if word == "" {
		word = strings.Join(keys, " ")
	}
	id, err := m.openDelivery(ctx, s, "", store.DeliverCommand, word)
	if err != nil {
		return false, nil, err
	}
	if err := m.leaderKeys(ctx, s, pane, leader, "at its exit keys, no exit keys sent", keys...); err != nil {
		if isGone(err) {
			m.abandonDelivery(ctx, id)
			return true, nil, nil
		}
		m.settleTyped(ctx, s, id, store.DeliverCommand, err)
		return false, nil, err
	}
	m.deliverySent(ctx, id)
	_, err = m.d.Herdr.WaitIdleShell(ctx, pane, QuitIdleTimeout)
	switch {
	case err == nil:
		m.settleExit(ctx, id)
		return true, nil, nil
	case isGone(err):
		m.abandonDelivery(ctx, id)
		return true, nil, nil
	case herdr.IsTimeout(err):
		if id != 0 && m.holdsDeliveriesOf(s) {
			m.commandLook(ctx, s, id) // the quit gives up: an agent still at rest did not take it
		}
		return true, err, nil
	}
	return true, nil, err
}

// retire parks a resumable agent session (see resumable) and closes
// everything else.
func (m *Manager) retire(ctx context.Context, s store.Session) error {
	to := store.SessionClosed
	if m.resumable(s) {
		to = store.SessionParked
	}
	return m.retireAs(ctx, s, to)
}

// retireAs moves a starting, live or lost session to state to (parked or
// closed, with closed_at); a session already elsewhere stays. Once it moved,
// its scratch folder goes unless another session owns it (dropScratch): its
// agent no longer runs.
func (m *Manager) retireAs(ctx context.Context, s store.Session, to string) error {
	now := m.now()
	err := m.d.Store.TransitionSession(ctx, s.ID, []string{store.SessionStarting, store.SessionLive, store.SessionLost}, to,
		func(u *store.SessionUpdate) {
			u.Set("idle_ticks", 0)
			if to == store.SessionClosed {
				u.Set("closed_at", now)
			}
		})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		return fmt.Errorf("agents: %s session %d: %w", to, s.ID, err)
	}
	if err == nil && slices.Contains(scratchRetired, to) {
		m.dropScratch(ctx, s)
	}
	if err == nil {
		m.abandonDeliveries(ctx, s) // its agent no longer runs: nothing will prove its last text
	}
	return nil
}

// QuitHard quits session s alone the way ParkHard quits each of a PR's
// agents: ctrl+c, 1 s, ctrl+c and a wait for an idle shell, then, when the
// pane is still no idle shell, the kind's exit keys and, last, the pane
// closed (forceQuit) and the session closed. Unlike ParkHard it leaves the
// PR's other sessions as they are, and neither a run in flight nor an agent
// at work stops it: a turn that hangs is what it is for (the caller
// abandons the hung run first). The session becomes parked when it is
// resumable and quit before the close, else closed. It takes the session's
// turn as Quit does.
func (m *Manager) QuitHard(ctx context.Context, s store.Session) error {
	return m.quitTurn(ctx, s, true)
}

// quitTurn is quit within the session's turn at its pane (turnAt).
func (m *Manager) quitTurn(ctx context.Context, s store.Session, hard bool) error {
	release, err := m.turnAt(ctx, s.ID)
	if err != nil {
		return fmt.Errorf("agents: quit session %d: %w", s.ID, err)
	}
	defer release()
	return m.quit(ctx, s, hard)
}

// ParkHard is Park for an agent that will not quit: the live agents it
// quits go on where Quit waits (forceQuit), so one still its pane's
// foreground process after ctrl+c and its kind's exit keys has that pane
// closed and its session closed. Every refusal of Park (a run in flight, an
// agent working or blocked, a busy pane of a workspace it closes) stands.
func (m *Manager) ParkHard(ctx context.Context, pr store.PR) error {
	return m.park(ctx, pr, true)
}

// Park releases a PR's panes while keeping its conversations resumable.
// It refuses with ErrBusy while a run of the PR is pending/submitted/working,
// an agent is working or blocked, a shell role's pane runs a command, or any
// pane of a workspace it would close runs something other than an idle
// shell or an idle agent (a lost session's pane where the user started a
// build, say). Session ids visible in herdr are recorded first. A workspace
// of the PR's live or lost sessions that holds only the PR's own panes is
// closed; one with foreign panes (the user split it) stays, and only the
// PR's live agents are quit. A pane or a workspace another PR's starting or
// live session records is never the PR's (herdr numbers them again after a
// restart): the PR's retired sessions that record one drop their herdr ids
// first (EventHerdrIDsReused), and no such workspace is closed. Nor is one
// with a pane herdr shows as no longer its session's (another agent than
// the row's agent name, or a pane without it outside the session's
// checkout: an eval replay's or the operator's, which no row records);
// the PR's retired sessions whose pane, or workspace when the pane is
// gone, herdr shows so drop their herdr ids too. Live
// sessions with a session_id become parked, the rest closed (see Quit);
// lost sessions stay lost. A quit that fails
// does not stop the others: the PR's other live agents are still quit and
// the failures come back joined (the stuck agent's session stays live, so
// ErrBusy and herdr's timeout are in the chain as for one failure). No
// live or lost sessions: no-op.
func (m *Manager) Park(ctx context.Context, pr store.PR) error {
	return m.park(ctx, pr, false)
}

// park is Park; hard quits as ParkHard does.
func (m *Manager) park(ctx context.Context, pr store.PR, hard bool) error {
	sessions, others, err := m.sessionsBesideOthers(ctx, pr)
	if err != nil {
		return fmt.Errorf("agents: park pr %d: %w", pr.Number, err)
	}
	if !slices.ContainsFunc(sessions, func(s store.Session) bool { return isLive(s) || s.State == store.SessionLost }) {
		return nil
	}
	if err := m.parkCheckRuns(ctx, pr); err != nil {
		return err
	}
	snap, err := m.d.Herdr.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("agents: park pr %d: %w", pr.Number, err)
	}
	if on := unlistedOf(snap, sessions); len(on) > 0 {
		return fmt.Errorf("agents: park pr %d: %w", pr.Number, errUnlisted(on))
	}
	sessions, view := m.inHerdr(ctx, pr, snap, sessions)
	var live, lost []store.Session
	ours := map[string]bool{} // never a pane another PR's starting or live session records
	for _, s := range sessions {
		if p := store.Deref(s.HerdrPaneID); p != "" && !others.pane(p) {
			ours[p] = true
		}
		switch {
		case isLive(s):
			live = append(live, s)
		case s.State == store.SessionLost:
			lost = append(lost, s)
		}
	}
	if err := m.parkCheckLive(ctx, pr, snap, live); err != nil {
		return err
	}

	// Workspaces of live and lost sessions: one holding only the PR's panes,
	// each of which herdr shows as still its session's, is closed, once none
	// of its panes is busy; never one another PR's starting or live session
	// records.
	byWS := map[string][]store.Session{}
	for _, s := range append(append([]store.Session(nil), live...), lost...) {
		if ws := store.Deref(s.HerdrWorkspaceID); ws != "" && hasWorkspace(snap, ws) {
			byWS[ws] = append(byWS[ws], s)
		}
	}
	wsIDs := slices.Sorted(maps.Keys(byWS))
	closing := map[string]bool{}
	for _, ws := range wsIDs {
		closing[ws] = !others.workspace(ws) && view.workspaceReason(ws) == "" &&
			!slices.ContainsFunc(snap.Panes, func(p herdr.Pane) bool { return p.WorkspaceID == ws && !ours[p.ID] })
	}
	for _, p := range snap.Panes {
		if closing[p.WorkspaceID] {
			if err := m.parkCheckPane(ctx, pr, snap, p); err != nil {
				return err
			}
		}
	}
	var quitErrs []error
	for _, ws := range wsIDs {
		if closing[ws] {
			if err := m.d.Herdr.WorkspaceClose(ctx, ws); err != nil && !isGone(err) {
				return fmt.Errorf("agents: park pr %d: close workspace %s: %w", pr.Number, ws, err)
			}
			continue
		}
		for _, s := range byWS[ws] {
			if _, ok := findAgent(snap, s); ok && isLive(s) && m.isAgentSession(s) {
				if err := m.quitTurn(ctx, s, hard); err != nil {
					// One agent that will not quit leaves the others' quits to go on:
					// the failures come back joined, the sessions that quit parked.
					quitErrs = append(quitErrs, err)
					if ctx.Err() != nil {
						return fmt.Errorf("agents: park pr %d: %w", pr.Number, errors.Join(quitErrs...))
					}
				}
			}
		}
	}
	if len(quitErrs) > 0 {
		return fmt.Errorf("agents: park pr %d: %w", pr.Number, errors.Join(quitErrs...))
	}
	for _, s := range live {
		if err := m.retire(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// unlistedOf are the prefixes of the destinations snap could not list
// (herdr.Snapshot.Unlisted) that a live or lost session of sessions has its
// pane or workspace on, once each: what an act on the PR would quit, close,
// mark lost or lay out there it cannot see.
func unlistedOf(snap herdr.Snapshot, sessions []store.Session) []string {
	var ids []string
	for _, s := range sessions {
		if isLive(s) || s.State == store.SessionLost {
			ids = append(ids, store.Deref(s.HerdrPaneID), store.Deref(s.HerdrWorkspaceID))
		}
	}
	return unlistedOn(snap, ids...)
}

// unlistedOn are the prefixes of snap's Unlisted that ids carry, once each.
func unlistedOn(snap herdr.Snapshot, ids ...string) []string {
	var out []string
	for _, id := range ids {
		for _, p := range snap.Unlisted {
			if id != "" && strings.HasPrefix(id, p) && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// errUnlisted refuses an act on panes of the destinations on, which the
// snapshot could not list: as a herdr that does not answer refuses it
// (herdr.ErrUnavailable), for those panes alone.
func errUnlisted(on []string) error {
	return fmt.Errorf("the panes on %s are not listed (their server does not answer), so nothing acts on a view of them: %w",
		strings.Join(on, " and "), herdr.ErrUnavailable)
}

// parkCheckRuns refuses (ErrBusy) while a run of the PR is pending,
// submitted or working.
func (m *Manager) parkCheckRuns(ctx context.Context, pr store.PR) error {
	runs, err := m.d.Store.ActiveRuns(ctx)
	if err != nil {
		return fmt.Errorf("agents: park pr %d: %w", pr.Number, err)
	}
	for _, r := range runs {
		if r.PRID == pr.ID && r.State != store.RunEnded {
			return fmt.Errorf("agents: park pr %d: run %s is %s: %w", pr.Number, r.ID, r.State, ErrBusy)
		}
	}
	return nil
}

// parkCheckLive refuses (ErrBusy) while a live session's agent works or is
// blocked (but for its lost login alone, loggedOutBlock), or a live shell role's pane runs a command, and records the
// session ids herdr shows (live[i].SessionID too).
func (m *Manager) parkCheckLive(ctx context.Context, pr store.PR, snap herdr.Snapshot, live []store.Session) error {
	panes := paneIndex(snap)
	for i, s := range live {
		pane := store.Deref(s.HerdrPaneID)
		if m.isAgentSession(s) {
			a, ok := findAgent(snap, s)
			if !ok {
				continue // its surviving pane, if any, is checked with the workspace
			}
			if a.AgentStatus == herdr.StatusWorking || a.AgentStatus == herdr.StatusBlocked && !m.loggedOutBlock(ctx, s, blockOf(a)) {
				return fmt.Errorf("agents: park pr %d: %s is %s: %w", pr.Number, Role(s.Role).Label(), a.AgentStatus, ErrBusy)
			}
			if v := reportedID(a.AgentSession); v != "" {
				if err := m.setSessionID(ctx, s, v); err != nil {
					return err
				}
				live[i].SessionID = &v
			}
			continue
		}
		if p, ok := panes[pane]; ok {
			if err := m.parkCheckPane(ctx, pr, snap, p); err != nil {
				return fmt.Errorf("%w (%s pane)", err, Role(s.Role).Label())
			}
		}
	}
	return nil
}

// parkCheckPane refuses (ErrBusy) a pane about to be closed or interrupted
// unless it holds an idle agent, one blocked for its lost login alone
// (loggedOutBlock) or an idle shell.
func (m *Manager) parkCheckPane(ctx context.Context, pr store.PR, snap herdr.Snapshot, p herdr.Pane) error {
	for _, a := range snap.Agents {
		if a.PaneID != p.ID {
			continue
		}
		if a.AgentStatus == herdr.StatusWorking || a.AgentStatus == herdr.StatusBlocked && !m.loggedOutBlock(ctx, store.Session{AgentKind: &a.Agent}, blockOf(a)) {
			return fmt.Errorf("agents: park pr %d: agent %s in pane %s is %s: %w", pr.Number, a.Name, p.ID, a.AgentStatus, ErrBusy)
		}
		return nil
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, p.ID)
	switch {
	case isGone(err):
		return nil
	case err != nil:
		return fmt.Errorf("agents: park pr %d: %w", pr.Number, err)
	case !herdr.IdleShell(pi):
		return fmt.Errorf("agents: park pr %d: pane %s runs a command: %w", pr.Number, p.ID, ErrBusy)
	}
	return nil
}

// ResumeID is the session id to resume for a PR role: the newest parked or
// lost session of that role that recorded one and ran the role's current
// agent kind ("" when none, and always "" for a shell role or a kind with
// session_source "none"; a conversation of the role's previous kind is
// never resumed by another CLI).
func (m *Manager) ResumeID(ctx context.Context, prID int64, role Role) (string, error) {
	sessions, err := m.d.Store.SessionsByPR(ctx, prID)
	if err != nil {
		return "", fmt.Errorf("agents: resume id pr %d %s: %w", prID, role, err)
	}
	if spec, ok := m.roleSpec(role); ok {
		if spec.IsShell() {
			return "", nil
		}
		if k, ok := m.kindSpec(spec.AgentKind()); ok && k.SessionSource == config.SessionNone {
			return "", nil
		}
	}
	s, ok := latest(sessions, role, m.resumeCandidate(role))
	if !ok {
		return "", nil
	}
	return store.Deref(s.SessionID), nil
}

// resumeCandidate selects the parked or lost resumable sessions of role
// that ran its configured agent kind (any kind when role is not
// configured), in a working directory that still exists (dirGone) when
// Deps.SkipGoneDirs is on, whose session id a resume may pass
// (config.SessionArgOK): ResumeID passes over one an agent may have planted
// (herdr's report is taken as it comes), so the caller takes its own fresh
// path, with its own first prompt, rather than telling a fresh agent to go
// on where it stopped.
func (m *Manager) resumeCandidate(role Role) func(store.Session) bool {
	kind := ""
	if spec, ok := m.roleSpec(role); ok && !spec.IsShell() {
		kind = spec.AgentKind()
	}
	return func(s store.Session) bool {
		return (s.State == store.SessionParked || s.State == store.SessionLost) && m.resumable(s) &&
			config.SessionArgOK(store.Deref(s.SessionID)) &&
			(kind == "" || m.sessionKind(s) == kind) && !(m.d.SkipGoneDirs && dirGone(store.Deref(s.Cwd)))
	}
}

// dirGone reports whether dir, a session's recorded working directory, no
// longer exists: its conversation names files under it, and an agent resumed
// in another checkout looks for them there (the review slots moved to another
// disk). A session that recorded no directory, or one that cannot be checked
// (a permission error), is not gone.
func dirGone(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(dir)
	return errors.Is(err, fs.ErrNotExist)
}

// RecoverAction says what Recover did with a session.
type RecoverAction string

// Recover actions.
const (
	RecoverOK       RecoverAction = "ok"       // pane and agent are where the row says
	RecoverRebound  RecoverAction = "rebound"  // live row moved to the pane now holding its session id
	RecoverRestored RecoverAction = "restored" // parked/lost row is live again: herdr restored its conversation
	RecoverLost     RecoverAction = "lost"     // pane/agent gone and not found elsewhere
)

// Recovered is one Recover outcome.
type Recovered struct {
	Role    Role
	Action  RecoverAction
	Session store.Session // row before the change
}

// Recover reconciles a PR's sessions with herdr after a daemon or herdr
// restart, before anything is started (herdr may restore Codex itself):
// live rows whose agent is gone are rebound to the pane whose
// agent_session.value equals their session_id, else marked lost; for agent
// roles without a live row (every role with an agent session row of the PR,
// in order of first appearance), the newest resumable parked/lost session
// of the role's current kind (see ResumeID) whose id herdr shows in a pane
// becomes live there. Rebound agents are renamed to the role's agent name. Starting rows whose pane still exists are left alone. Runs are not
// touched: submitted runs stay observed, never re-sent.
func (m *Manager) Recover(ctx context.Context, pr store.PR) ([]Recovered, error) {
	snap, err := m.d.Herdr.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("agents: recover pr %d: %w", pr.Number, err)
	}
	sessions, err := m.d.Store.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return nil, fmt.Errorf("agents: recover pr %d: %w", pr.Number, err)
	}
	if on := unlistedOf(snap, sessions); len(on) > 0 {
		return nil, fmt.Errorf("agents: recover pr %d: %w", pr.Number, errUnlisted(on))
	}
	panes := paneIndex(snap)
	var out []Recovered
	covered := map[Role]bool{}
	for _, s := range sessions {
		if !isLive(s) {
			continue
		}
		role := Role(s.Role)
		_, paneOK := panes[store.Deref(s.HerdrPaneID)]
		if m.isAgentSession(s) {
			if a, ok := findAgent(snap, s); ok {
				if a.PaneID != "" && a.PaneID != store.Deref(s.HerdrPaneID) {
					if p, ok := panes[a.PaneID]; ok {
						if err := m.rebind(ctx, pr, s, p, snap, liveStates); err != nil {
							return out, err
						}
						out = append(out, Recovered{role, RecoverRebound, s})
						covered[role] = true
						continue
					}
				}
				out = append(out, Recovered{role, RecoverOK, s})
				covered[role] = true
				continue
			}
			if sid := store.Deref(s.SessionID); sid != "" {
				if p, ok := snap.PaneBySession(sid); ok {
					if err := m.rebind(ctx, pr, s, p, snap, liveStates); err != nil {
						return out, err
					}
					out = append(out, Recovered{role, RecoverRebound, s})
					covered[role] = true
					continue
				}
			}
			if s.State == store.SessionStarting && paneOK {
				out = append(out, Recovered{role, RecoverOK, s})
				covered[role] = true
				continue
			}
		} else if paneOK {
			out = append(out, Recovered{role, RecoverOK, s})
			covered[role] = true
			continue
		}
		if err := m.markLost(ctx, s); err != nil {
			return out, err
		}
		out = append(out, Recovered{role, RecoverLost, s})
	}
	var agentRoles []Role
	for _, s := range sessions {
		if r := Role(s.Role); m.isAgentSession(s) && !slices.Contains(agentRoles, r) {
			agentRoles = append(agentRoles, r)
		}
	}
	for _, role := range agentRoles {
		if covered[role] {
			continue
		}
		s, ok := latest(sessions, role, m.resumeCandidate(role))
		if !ok {
			continue
		}
		p, ok := snap.PaneBySession(store.Deref(s.SessionID))
		if !ok {
			continue
		}
		// A lost row may have been marked lost a moment ago in the loop above.
		if err := m.rebind(ctx, pr, s, p, snap, []string{store.SessionParked, store.SessionLost}); err != nil {
			return out, err
		}
		out = append(out, Recovered{role, RecoverRestored, s})
	}
	return out, nil
}

// rebind points session s (state in from) at pane p and makes it live,
// renaming the pane's agent to the role's agent name when needed.
func (m *Manager) rebind(ctx context.Context, pr store.PR, s store.Session, p herdr.Pane, snap herdr.Snapshot, from []string) error {
	if on := unlistedOn(snap, p.ID); len(on) > 0 { // a stale view's pane is no place to point a row at
		return fmt.Errorf("agents: rebind session %d to %s: %w", s.ID, p.ID, errUnlisted(on))
	}
	name := store.Deref(s.AgentName)
	if name == "" {
		n, err := m.agentName(ctx, pr, Role(s.Role))
		if err != nil {
			return err
		}
		name = n
	}
	status := p.AgentStatus
	current := ""
	for _, a := range snap.Agents {
		if a.PaneID == p.ID {
			current, status = a.Name, a.AgentStatus
		}
	}
	if current != name {
		if err := m.d.Herdr.AgentRename(ctx, p.ID, name); err != nil {
			name = "" // address it by pane id
		}
	}
	now := m.now()
	err := m.d.Store.TransitionSession(ctx, s.ID, from, store.SessionLive, func(u *store.SessionUpdate) {
		u.Set("herdr_pane_id", p.ID)
		u.Set("herdr_workspace_id", nonEmpty(p.WorkspaceID))
		u.Set("herdr_tab_id", nonEmpty(p.TabID))
		u.Set("agent_name", nonEmpty(name))
		u.Set("idle_ticks", 0)
		if status != "" {
			u.Set("agent_status", string(status))
			u.Set("agent_status_at", now)
		}
	})
	if err != nil {
		return fmt.Errorf("agents: rebind session %d to %s: %w", s.ID, p.ID, err)
	}
	return nil
}

package agents

// The replacement of a session stuck on a lost login (DECISIONS "A session
// stuck on a lost login is replaced once, on proof"). An agent blocked for
// its login takes no text and leaves by no key (on 2026-12-24 two ctrl+c did
// nothing, and a SIGTERM to its process ended it at once), and no login made
// elsewhere clears it. Ending its process is the only way on, and the wrong
// one for an agent that asks a question or that a person works with, so it
// needs two proofs the screen cannot give: the API error the CLI itself
// recorded as the end of the session's last turn, and the one process, by
// pid and start, that leads the session's pane (LoginStuck).
// ReplaceLoggedOut proves both again right before its one signal, and types
// nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// LoginEnd is the proof that a session is stuck on a lost login: what of it
// was looked at (its pane, the process that leads it by pid and start, its
// conversation) and the turn that failed (its run, and when its CLI
// recorded the error). Two looks that found the same are equal.
type LoginEnd struct {
	Session      int64
	Pane         string
	PID          int
	Started      string // the process's start, as the process table words it
	Conversation string
	Run          string
	At           time.Time
}

// LoginHold is why a session is not replaced for a lost login, one of a
// fixed list ("" = it may be).
type LoginHold string

// The holds, in the order LoginStuck looks for them.
const (
	LoginHoldNotLoggedOut LoginHold = "not_logged_out" // its pane does not wait for its login: a dialog, work, or an agent at rest
	LoginHoldNoProof      LoginHold = "no_proof"       // its own record does not say that its last turn ended on the login
	LoginHoldRunning      LoginHold = "running"        // a run of it is in flight
	LoginHoldDialog       LoginHold = "dialog"         // its screen shows a dialog
	LoginHoldDraft        LoginHold = "draft"          // its composer holds text, a person's draft perhaps
	LoginHoldUnreadable   LoginHold = "unreadable"     // its screen shows no composer
	LoginHoldNoProcess    LoginHold = "no_process"     // the one process of its agent, by pid and start, cannot be told
)

// ErrLoginChanged is ReplaceLoggedOut's answer when the session is not as
// LoginStuck had proven it: nothing was done.
var ErrLoginChanged = errors.New("the session is not as it was proven")

// LoginStuck reports whether session s is stuck on a lost login, by proof:
// its agent, of its kind, blocked in its pane for its login (LoggedOut); no
// run of it in flight; its CLI's own record of the conversation ending on
// an authentication error, in the turn of the session's newest prompted run
// or one after it (loginEndOf); a screen with no dialog and a bare
// composer; and the agent's own process leading its pane (loginProcess).
// Otherwise hold says what is missing. An error is a read that
// failed, which proves nothing. It presses nothing.
func (m *Manager) LoginStuck(ctx context.Context, s store.Session) (end LoginEnd, hold LoginHold, err error) {
	pane, sid := store.Deref(s.HerdrPaneID), store.Deref(s.SessionID)
	if pane == "" || !isLive(s) || !m.isAgentSession(s) {
		return end, LoginHoldNotLoggedOut, nil
	}
	p, pi, err := m.loginPane(ctx, s, pane)
	if err != nil {
		return end, "", err
	}
	if p.Agent != m.sessionKind(s) || p.AgentStatus != herdr.StatusBlocked || m.hintAt(pane) != "" && !foregroundRuns(pi, p.Agent) {
		return end, LoginHoldNotLoggedOut, nil
	}
	if out, err := m.loggedOutAt(ctx, s, p); err != nil || !out {
		return end, LoginHoldNotLoggedOut, err
	}
	run, running, err := m.newestPrompted(ctx, s)
	switch {
	case err != nil:
		return end, "", err
	case running:
		return end, LoginHoldRunning, nil
	case run.ID == "" || sid == "":
		return end, LoginHoldNoProof, nil
	}
	at, ok := m.loginEndOf(ctx, s, run)
	if !ok {
		return end, LoginHoldNoProof, nil
	}
	text, err := m.readVisible(ctx, paneRef{pane: pane})
	switch {
	case err != nil:
		return end, "", fmt.Errorf("agents: session %d on its login error: read its screen: %w", s.ID, err)
	case dialogShown(text):
		return end, LoginHoldDialog, nil
	case !bareComposer(text):
		if _, ok := composerRegion(text); !ok {
			return end, LoginHoldUnreadable, nil
		}
		return end, LoginHoldDraft, nil
	}
	proc, ok, err := m.loginProcess(ctx, s, pane)
	switch {
	case err != nil:
		return end, "", err
	case !ok:
		return end, LoginHoldNoProcess, nil
	}
	return LoginEnd{Session: s.ID, Pane: pane, PID: proc.PID, Started: proc.Start, Conversation: sid, Run: run.ID, At: at}, "", nil
}

// loginProcess is the process of session s's agent: the leader of the
// foreground group of pane now, under the pane's shell (leader), that the
// backend itself names as a program of the session's kind, with its start.
// ok is false where any of it is missing (a backend that gives no pid, a
// wrapper that leads the group, a process with no start), and for this
// daemon's own process.
func (m *Manager) loginProcess(ctx context.Context, s store.Session, pane string) (proc execx.Process, ok bool, err error) {
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	if err != nil {
		return proc, false, fmt.Errorf("agents: session %d on its login error: read its pane's process: %w", s.ID, err)
	}
	if pi.ShellPID <= 1 || pi.ForegroundPGID <= 1 || pi.ForegroundPGID == os.Getpid() || !slices.ContainsFunc(pi.Foreground, func(p herdr.Process) bool {
		return p.PID == pi.ForegroundPGID && foregroundRuns(herdr.ProcessInfo{Foreground: []herdr.Process{p}}, m.sessionKind(s))
	}) {
		return proc, false, nil
	}
	table, err := m.processTable(ctx, 0)
	if err != nil {
		return proc, false, fmt.Errorf("agents: session %d on its login error: %w", s.ID, err)
	}
	proc, ok = leader(table, pi)
	return proc, ok && proc.Start != "", nil
}

// loginPane is session s's pane and what runs in it; the zero pane when it
// is gone.
func (m *Manager) loginPane(ctx context.Context, s store.Session, pane string) (herdr.Pane, herdr.ProcessInfo, error) {
	p, err := m.d.Herdr.PaneGet(ctx, pane)
	if isGone(err) {
		return herdr.Pane{}, herdr.ProcessInfo{}, nil
	}
	if err != nil {
		return p, herdr.ProcessInfo{}, fmt.Errorf("agents: session %d on its login error: read its pane: %w", s.ID, err)
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	if err != nil && !isGone(err) {
		return p, pi, fmt.Errorf("agents: session %d on its login error: read its pane's process: %w", s.ID, err)
	}
	return p, pi, nil
}

// newestPrompted is session s's newest run whose prompt went out, and
// whether any run of s is still in flight.
func (m *Manager) newestPrompted(ctx context.Context, s store.Session) (newest store.Run, running bool, err error) {
	runs, err := m.d.Store.RunsByPR(ctx, s.PRID)
	if err != nil {
		return newest, false, fmt.Errorf("agents: session %d on its login error: its runs: %w", s.ID, err)
	}
	for _, r := range runs {
		if r.SessionID == nil || *r.SessionID != s.ID {
			continue
		}
		if slices.Contains([]string{store.RunPending, store.RunSubmitted, store.RunWorking}, r.State) {
			running = true
		}
		if r.SubmittedAt != nil && (newest.SubmittedAt == nil || !r.SubmittedAt.Before(*newest.SubmittedAt)) {
			newest = r
		}
	}
	return newest, running, nil
}

// claudeAuthError is the error Claude Code's record of a failed API call
// names for a lost login.
const claudeAuthError = string(StopFailureAuthentication)

// loginEndOf is when session s's CLI recorded that its last turn ended on
// an authentication error; ok is false for any other end, a turn still
// going, and a record that cannot tell. The turn is run's or one after it
// (TurnEnd), so the record comes after magnum's last prompt in the
// conversation's own order, whatever the clocks say. The error is the
// record's own field, never its words, nor any words on the screen. Only
// Claude Code writes such a record: a session of any other kind has no
// proof, and is left to a person.
func (m *Manager) loginEndOf(ctx context.Context, s store.Session, run store.Run) (at time.Time, ok bool) {
	if m.sessionKind(s) != KindClaude {
		return at, false
	}
	te, ended := m.TurnEnd(ctx, s, run)
	if !ended || te.Message == "" || te.Helper != "" {
		return at, false
	}
	path, err := m.conversationPath(s, store.Deref(s.SessionID))
	if err != nil {
		return at, false
	}
	at, err = claudeLoginEnd(path)
	return at, err == nil && !at.IsZero()
}

// claudeLoginEnd is the time of the Claude transcript's last user or
// assistant record, when that is the one Claude Code itself writes for an
// API call that failed on the login (isApiErrorMessage, error
// authentication_failed); zero for any other, a subagent's included. The
// rows of other types it writes after it (cost-state, last-prompt) are
// bookkeeping.
func claudeLoginEnd(path string) (at time.Time, err error) {
	err = scanRolloutTail(path, func(line []byte) bool {
		var e struct {
			tEntry
			Error any `json:"error"`
		}
		if json.Unmarshal(line, &e) != nil || e.Type != "user" && e.Type != "assistant" {
			return false
		}
		if e.Type == "assistant" && !e.IsSidechain && e.IsAPIErrorMessage && e.Error == claudeAuthError {
			at = e.Timestamp
		}
		return true
	})
	return at, err
}

// ReplaceLoggedOut ends the agent of session s, which LoginStuck proved
// stuck on a lost login as end, and retires the session: under the
// session's turn at its pane it reads the row again and proves it all
// again, looks at the process once more right before it acts, and only when
// nothing changed (else ErrLoginChanged, nothing done) sends that process
// one SIGTERM. No key is typed, no group is signalled and no SIGKILL
// follows: an agent that ignores the signal is a person's, and the error
// says so. Once its pane is an idle shell the session retires as after any
// quit: parked when its conversation can be resumed, for the next prompt to
// resume in a new process under the login of then, else closed.
func (m *Manager) ReplaceLoggedOut(ctx context.Context, s store.Session, end LoginEnd) error {
	release, err := m.turnAt(ctx, s.ID)
	if err != nil {
		return fmt.Errorf("agents: replace session %d: %w: %w", s.ID, err, ErrLoginChanged)
	}
	defer release()
	fresh, err := m.d.Store.SessionByID(ctx, s.ID)
	if err != nil {
		return fmt.Errorf("agents: replace session %d: read it again: %w: %w", s.ID, err, ErrLoginChanged)
	}
	now, hold, err := m.LoginStuck(ctx, fresh)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", err, ErrLoginChanged)
	case hold != "":
		return fmt.Errorf("agents: replace session %d: %s: %w", s.ID, hold, ErrLoginChanged)
	case !now.equal(end):
		return fmt.Errorf("agents: replace session %d: %w", s.ID, ErrLoginChanged)
	}
	proc, ok, err := m.loginProcess(ctx, fresh, end.Pane)
	if err != nil || !ok || proc.PID != end.PID || proc.Start != end.Started {
		return fmt.Errorf("agents: replace session %d: its process: %w", s.ID, errors.Join(err, ErrLoginChanged))
	}
	if err := m.signal(proc.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("agents: replace session %d: signal pid %d: %w", s.ID, proc.PID, err)
	}
	if _, err := m.d.Herdr.WaitIdleShell(ctx, end.Pane, QuitIdleTimeout); err != nil && !isGone(err) {
		return fmt.Errorf("agents: replace session %d: its agent did not end on SIGTERM: %w", s.ID, err)
	}
	return m.retire(ctx, fresh)
}

// equal reports whether two looks proved the same.
func (e LoginEnd) equal(o LoginEnd) bool {
	at := e.At.Equal(o.At)
	e.At, o.At = time.Time{}, time.Time{}
	return at && e == o
}

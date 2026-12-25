package agents

// The replacement of a session stuck on a lost login (DECISIONS "A session
// stuck on a lost login is replaced once, on proof"). An agent blocked for
// its login takes no text and leaves by no key (on 2026-12-24 two ctrl+c did
// nothing, and a SIGTERM to its process ended it at once), and no login made
// elsewhere clears it. Ending its process is the only way on, and the wrong
// one for an agent that asks a question or that a person works with, so it
// needs proofs the screen cannot give: the API error the CLI itself
// recorded as the end of the turn magnum's newest prompt began, with no
// turn after it; the one process, by pid and start, that leads the
// session's pane; and that this process runs the session's conversation
// (LoginStuck). A lost login blocks every agent of the CLI at once, a
// person's too, so the block and the record alone name no process.
// ReplaceLoggedOut proves both again right before its one signal, and types
// nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// LoginEnd is the proof that a session is stuck on a lost login: what of it
// was looked at (its pane, the process that leads it by pid and start, its
// conversation) and the turn that failed (its run, when that run's prompt
// was submitted, and when its CLI recorded the error). Two looks that found
// the same are equal.
type LoginEnd struct {
	Session      int64
	Pane         string
	PID          int
	Started      string // the process's start, as the process table words it
	Conversation string
	Run          string
	Prompted     time.Time
	At           time.Time
}

// LoginHold is why a session is not replaced for a lost login, one of a
// fixed list ("" = it may be).
type LoginHold string

// The holds, in the order LoginStuck looks for them.
const (
	LoginHoldNotLoggedOut LoginHold = "not_logged_out" // its pane does not wait for its login: a dialog, work, or an agent at rest
	LoginHoldRunning      LoginHold = "running"        // a run of it is in flight
	LoginHoldNoProof      LoginHold = "no_proof"       // its own record does not say that its last turn ended on the login
	LoginHoldPerson       LoginHold = "person"         // a turn magnum did not begin came after magnum's newest prompt
	LoginHoldDialog       LoginHold = "dialog"         // its screen shows a dialog
	LoginHoldDraft        LoginHold = "draft"          // its composer holds text, a person's draft perhaps
	LoginHoldUnreadable   LoginHold = "unreadable"     // its screen shows no composer
	LoginHoldNoProcess    LoginHold = "no_process"     // the one process of its agent, by pid and start, cannot be told
	LoginHoldConversation LoginHold = "conversation"   // nothing proves that this process runs its conversation
)

// loginTurnWait bounds ReplaceLoggedOut's wait for its session's turn at
// the pane.
var loginTurnWait = 30 * time.Second

// ErrLoginChanged is ReplaceLoggedOut's answer when the session is not as
// LoginStuck had proven it: nothing was done.
var ErrLoginChanged = errors.New("the session is not as it was proven")

// LoginStuck reports whether session s is stuck on a lost login, by proof:
// its pane blocked for its login (LoggedOut); no run of it in flight; its
// CLI's own record of the conversation ending on an authentication error,
// in the turn magnum's newest prompt began, with no turn after it
// (loginEndOf); a screen with no dialog and a bare composer; and the
// agent's own process leading its pane and running that conversation
// (loginProcess). Otherwise hold says what is missing. An error is a read
// that failed, which proves nothing. It presses nothing.
func (m *Manager) LoginStuck(ctx context.Context, s store.Session) (end LoginEnd, hold LoginHold, err error) {
	pane, sid := store.Deref(s.HerdrPaneID), store.Deref(s.SessionID)
	if pane == "" || !isLive(s) || !m.isAgentSession(s) {
		return end, LoginHoldNotLoggedOut, nil
	}
	p, _, err := m.loginPane(ctx, s, pane)
	if err != nil {
		return end, "", err
	}
	if p.AgentStatus != herdr.StatusBlocked {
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
	at, hold := m.loginEndOf(ctx, s, run)
	if hold != "" {
		return end, hold, nil
	}
	if hold, err := m.loginScreen(ctx, s, pane); hold != "" || err != nil {
		return end, hold, err
	}
	proc, hold, err := m.loginProcess(ctx, s, pane)
	if hold != "" || err != nil {
		return end, hold, err
	}
	return LoginEnd{Session: s.ID, Pane: pane, PID: proc.PID, Started: proc.Start, Conversation: sid, Run: run.ID,
		Prompted: *run.SubmittedAt, At: at}, "", nil
}

// loginScreen is what of session s's screen speaks against its
// replacement: a dialog, text in its composer, or no composer.
func (m *Manager) loginScreen(ctx context.Context, s store.Session, pane string) (LoginHold, error) {
	text, err := m.readVisible(ctx, paneRef{pane: pane})
	switch {
	case err != nil:
		return "", fmt.Errorf("agents: session %d on its login error: read its screen: %w", s.ID, err)
	case dialogShown(text):
		return LoginHoldDialog, nil
	case bareComposer(text):
		return "", nil
	}
	if _, ok := composerRegion(text); !ok {
		return LoginHoldUnreadable, nil
	}
	return LoginHoldDraft, nil
}

// loginProcess is the process of session s's agent now, with its start: the
// leader of pane's foreground group, under the pane's shell (leader), that
// the backend itself names as a program of the session's kind. Where any of
// that is missing (no pid, a wrapper that leads the group, no start, a
// terminal of another machine, whose pids mean nothing here), and for this
// daemon's own process, the hold is no_process. It must also run the
// session's conversation, by the checks a quit's keys need: the pane is
// still the session's (paneTheirs), and herdr's agent_session or the
// agent's own hooks name the conversation and this process
// (conversationGap); else the hold is conversation.
func (m *Manager) loginProcess(ctx context.Context, s store.Session, pane string) (proc execx.Process, hold LoginHold, err error) {
	failed := func(err error) (execx.Process, LoginHold, error) {
		return execx.Process{}, "", fmt.Errorf("agents: session %d on its login error: %w", s.ID, err)
	}
	if m.hintAt(pane) == terminal.BackendHerdrCore && strings.Contains(pane, "/") {
		return proc, LoginHoldNoProcess, nil
	}
	_, listed, why, err := m.paneTheirs(ctx, s, pane)
	if err != nil {
		return failed(err)
	}
	p, pi, err := m.loginPane(ctx, s, pane)
	if err != nil {
		return proc, "", err
	}
	if pi.ShellPID <= 1 || pi.ForegroundPGID <= 1 || pi.ForegroundPGID == os.Getpid() || !slices.ContainsFunc(pi.Foreground, func(p herdr.Process) bool {
		return p.PID == pi.ForegroundPGID && foregroundRuns(herdr.ProcessInfo{Foreground: []herdr.Process{p}}, m.sessionKind(s))
	}) {
		return proc, LoginHoldNoProcess, nil
	}
	if !listed || why != "" || m.conversationGap(ctx, s, pane, herdr.AgentInfo{}, p, pi, store.Deref(s.SessionID)) != "" {
		return proc, LoginHoldConversation, nil
	}
	table, err := m.processTable(ctx, 0)
	if err != nil {
		return failed(err)
	}
	if l, ok := leader(table, pi); ok && l.Start != "" {
		return l, "", nil
	}
	return proc, LoginHoldNoProcess, nil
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

// loginEndOf is when session s's CLI recorded that the turn of run's newest
// prompt ended on an authentication error, with nothing after it
// (claudeLoginEnd). The hold is person when a turn magnum did not begin
// came after that prompt, however it ended, and no_proof for any other end,
// a turn still going, and a record that cannot tell. The record's own order
// decides, whatever the clocks say, and the error is its own field, never
// its words, nor any words on the screen. Only Claude Code writes such a
// record: a session of any other kind has no proof, and is left to a person.
func (m *Manager) loginEndOf(ctx context.Context, s store.Session, run store.Run) (at time.Time, hold LoginHold) {
	if m.sessionKind(s) != KindClaude {
		return at, LoginHoldNoProof
	}
	path, err := m.conversationPath(s, store.Deref(s.SessionID))
	if err != nil {
		return at, LoginHoldNoProof
	}
	digest, since, from := m.turnStart(ctx, run, path)
	at, person, err := claudeLoginEnd(path, from, since, digest)
	switch {
	case err != nil:
		return time.Time{}, LoginHoldNoProof
	case person:
		return time.Time{}, LoginHoldPerson
	case at.IsZero():
		return at, LoginHoldNoProof
	}
	return at, ""
}

// claudeLoginEnd reads the Claude transcript at path from byte from on: at
// is the time of its last user or assistant record, when that is the one
// Claude Code itself writes for an API call that failed on the login
// (isApiErrorMessage, error authentication_failed) in the turn of the text
// of digest typed at or after since (as TurnEnd finds it); zero for any
// other last record, a subagent's included. person reports a prompt, a
// queued one, or a command that came after that text and is not it. The
// rows of other types Claude Code writes after the error (cost-state,
// last-prompt) are bookkeeping.
func claudeLoginEnd(path string, from int64, since time.Time, digest string) (at time.Time, person bool, err error) {
	mine := false
	err = eachLineFrom(path, from, "", func(line []byte) bool {
		var e struct {
			tEntry
			Error any `json:"error"`
		}
		if json.Unmarshal(line, &e) != nil {
			return true
		}
		text, typed := loginTyped(&e.tEntry)
		own := typed && !e.Timestamp.Before(since) && PromptDigest(text) == digest
		switch {
		case own && e.Type != "queue-operation":
			at, mine, person = time.Time{}, true, false
		case typed && !own && mine:
			at, person = time.Time{}, true
		case e.Type == "user" || e.Type == "assistant":
			at = time.Time{}
			if mine && e.Type == "assistant" && !e.IsSidechain && e.IsAPIErrorMessage && e.Error == claudeAuthError {
				at = e.Timestamp
			}
		}
		return true
	})
	return at, person, err
}

// loginTyped is the text entry e records as given to the session: a prompt
// (a task notification too), a command, one queued while the agent worked,
// or a queued one it took into its turn. ok is false for a subagent's, a
// command's output, and any other entry.
func loginTyped(e *tEntry) (text string, ok bool) {
	if e.IsSidechain {
		return "", false
	}
	if e.Type == "queue-operation" && e.Operation == "enqueue" {
		text, _ = e.Content.(string)
		text = claudeTyped(text)
		return text, text != "" && !notTyped("", nil, "", text)
	}
	if _, taken := e.takenIn(); taken {
		return e.queuedPrompt(), true
	}
	text, ok = e.prompt(contentBlocks(e.Message.Content))
	return text, ok && !cliOutput(text)
}

// ReplaceLoggedOut ends the agent of session s, which LoginStuck proved
// stuck on a lost login as end, and retires the session. Under the
// session's turn at its pane (awaited loginTurnWait at most) it reads the
// row again and proves it all again, asks recheck, the caller's own look at
// what only it knows (a person, a pin), looks at the process and its
// conversation once more, and only when nothing changed (else
// ErrLoginChanged, nothing done) sends that process one SIGTERM. No key is
// typed, no group is signalled and no SIGKILL follows: an agent that
// ignores the signal is a person's, and the error says so. Once its pane is
// an idle shell the session retires as after any quit: parked when its
// conversation can be resumed, for the next prompt to resume in a new
// process under the login of then, else closed.
func (m *Manager) ReplaceLoggedOut(ctx context.Context, s store.Session, end LoginEnd, recheck func(context.Context) error) error {
	wait, stop := context.WithTimeout(ctx, loginTurnWait)
	release, err := m.turnAt(wait, s.ID)
	stop()
	if err != nil {
		return fmt.Errorf("agents: replace session %d: its turn at its pane: %w: %w", s.ID, err, ErrLoginChanged)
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
	if err := recheck(ctx); err != nil {
		return fmt.Errorf("agents: replace session %d: %w: %w", s.ID, err, ErrLoginChanged)
	}
	proc, hold, err := m.loginProcess(ctx, fresh, end.Pane)
	if err != nil || hold != "" || proc.PID != end.PID || proc.Start != end.Started {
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
	same := e.At.Equal(o.At) && e.Prompted.Equal(o.Prompted)
	e.At, o.At, e.Prompted, o.Prompted = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	return same && e == o
}

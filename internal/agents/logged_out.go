package agents

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// An agent whose CLI lost its login stops on the login error: its pane
// reports it blocked (Claude Code says for what: herdr.BlockAuth) or idle,
// with the error on screen above its composer. That is no dialog: no key
// answers it, nothing of it is a person's decision, and a login made
// elsewhere does not clear it in this process. On 2026-12-24 a judge that
// sat there read as an agent on a dialog, so the restart that a change of
// login brings refused it, as did the one asked for by hand, and its PR
// needed attention three times. Such an agent is logged out: it parks and
// quits as an idle one (restLook, parkCheckLive), and a prompt it refuses
// says that the login is gone (loginBlocked). A dialog stays a dialog: a
// block for a permission or a question, or a screen that shows one, is
// never logged out, whatever error is still above it.

// LoggedOut reports whether session s's agent sits on its login error: it
// waits for its login by its pane's own word (herdr.BlockAuth), or it is at
// rest or blocked with no reason given and its screen shows a composer, no
// dialog and, as its latest error by the health patterns of the session's
// kind, login_required. An agent at work, a pane that is gone or runs no
// agent, and a session without a pane are not. It reads the pane now and
// presses nothing.
func (m *Manager) LoggedOut(ctx context.Context, s store.Session) (bool, error) {
	pane := store.Deref(s.HerdrPaneID)
	if pane == "" || !m.isAgentSession(s) {
		return false, nil
	}
	p, err := m.d.Herdr.PaneGet(ctx, pane)
	switch {
	case isGone(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("agents: is session %d logged out: %w", s.ID, err)
	}
	return m.loggedOutAt(ctx, s, p)
}

// loggedOutAt is LoggedOut of session s in pane p, as read.
func (m *Manager) loggedOutAt(ctx context.Context, s store.Session, p herdr.Pane) (bool, error) {
	switch {
	case p.Agent == "":
		return false, nil
	case p.AgentStatus == herdr.StatusBlocked && p.BlockKind != "":
		return p.BlockKind == herdr.BlockAuth, nil
	case p.AgentStatus != herdr.StatusBlocked && !idleStatus(p.AgentStatus):
		return false, nil
	}
	text, err := m.readVisible(ctx, paneRef{pane: p.ID})
	if err != nil {
		return false, fmt.Errorf("agents: is session %d logged out: %w", s.ID, err)
	}
	return !dialogShown(text) && composerShown(text) &&
		classify(m.healthRules(m.healthKind(s)), text, m.now()).Kind == HealthLoginRequired, nil
}

// loggedOutBlock reports whether session s's agent, blocked in pane p, is
// blocked for its lost login alone; a pane that cannot be read is not known
// to be, so it stays blocked.
func (m *Manager) loggedOutBlock(ctx context.Context, s store.Session, p herdr.Pane) bool {
	if p.AgentStatus != herdr.StatusBlocked {
		return false
	}
	out, err := m.loggedOutAt(ctx, s, p)
	return err == nil && out
}

// blockOf is agent a's pane, as far as loggedOutBlock reads it.
func blockOf(a herdr.AgentInfo) herdr.Pane {
	return herdr.Pane{ID: a.PaneID, Agent: a.Agent, AgentStatus: a.AgentStatus, BlockKind: a.BlockKind}
}

// loginBlocked is err, a prompt's refusal by session s's agent, with
// ErrLoginRequired beside its ErrBlocked when the agent is logged out; any
// other error as it is.
func (m *Manager) loginBlocked(ctx context.Context, s store.Session, err error) error {
	if !errors.Is(err, ErrBlocked) {
		return err
	}
	if out, lerr := m.LoggedOut(ctx, s); lerr != nil || !out {
		return err
	}
	return fmt.Errorf("%w: %w", ErrLoginRequired, err)
}

package agents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// Claude Code asks its terminal once, as it starts, whether it takes a
// status; without a reply in time it reports none as long as it runs, and
// herdr-core types only into an agent that reports itself at rest: such a
// silent agent would take no prompt. Its start ends it (awaitReport) and
// runs once more (StartAgent), so no later step meets one.

// EventSilentRestart (info) is recorded when StartAgent starts a role once
// more because its agent never reported a status and was ended: the role, the
// session, the pane and how many seconds the report was waited for.
const EventSilentRestart = "agents.silent_restarted"

// ErrNeverReported is a start whose agent ran and never reported its status:
// it was ended, and its pane is a shell again.
var ErrNeverReported = errors.New("the agent ran but never reported its status, so it was ended")

// silentStart is a start's ErrNeverReported, with what EventSilentRestart
// tells of it.
type silentStart struct {
	session int64
	pane    string
	waited  time.Duration
}

func (e *silentStart) Error() string {
	return fmt.Sprintf("agents: start in pane %s: %v (waited %s)", e.pane, ErrNeverReported, e.waited)
}

func (e *silentStart) Unwrap() error { return ErrNeverReported }

// reportWait is how long a start waits for its Claude Code's first report from
// the first look that shows its composer, reading the pane every reportPoll,
// and reportLimit bounds the whole wait with its last looks.
const (
	reportWait  = 30 * time.Second
	reportLimit = 60 * time.Second
	reportPoll  = time.Second
)

// workLine is a line of a Claude Code at work: its spinner's mark and verb
// ("· Baking… (6s · ↓ 296 tokens)"), or the hint how to stop it.
var workLine = regexp.MustCompile(`(?im)esc to interrupt|^\s*[·✢✳✶✻✽] \S[^(\n]*…`)

// silentProcess is the process of kind, Claude Code alone, that leads pane's
// foreground under the pane's shell and reports no status on a backend that
// needs one (herdr.Pane.NoStatus); the zero process for any other pane, for a
// terminal of another machine, whose pids mean nothing here, and where the
// process or its start cannot be read, or nothing could end it (no
// Deps.Signal).
func (m *Manager) silentProcess(ctx context.Context, pane, kind string) execx.Process {
	if m.d.Signal == nil || kind != KindClaude || m.hintAt(pane) != terminal.BackendHerdrCore || strings.Contains(pane, "/") {
		return execx.Process{}
	}
	if p, err := m.d.Herdr.PaneGet(ctx, pane); err != nil || !p.NoStatus {
		return execx.Process{}
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	if err != nil || pi.ShellPID <= 1 || pi.ForegroundPGID <= 1 || pi.ForegroundPGID == os.Getpid() || !leaderRuns(pi, kind) {
		return execx.Process{}
	}
	table, err := m.processTable(ctx, 0)
	if err != nil {
		return execx.Process{}
	}
	proc, _ := leader(table, pi)
	return proc
}

// leaderRuns reports whether the leader of pi's foreground is of kind.
func leaderRuns(pi herdr.ProcessInfo, kind string) bool {
	return slices.ContainsFunc(pi.Foreground, func(p herdr.Process) bool {
		return p.PID == pi.ForegroundPGID && foregroundRuns(herdr.ProcessInfo{Foreground: []herdr.Process{p}}, kind)
	})
}

// awaitReport waits for the first report of agent a, which a start launched as
// l and process first (silentProcess right after the launch; the zero process:
// a is not waited for), and returns a with it. An agent still silent reportWait
// after its composer showed is ended with one SIGTERM to that process, and the
// start fails with ErrNeverReported once the pane is its shell again (ErrBusy
// when it is not within QuitIdleTimeout). An agent that ended by itself fails
// the start too (reported).
//
// The signal needs a screen with a composer, no dialog and no turn, and the
// proof of stillSilent, the screen looked at again after it; then the row goes
// back to starting (backToStarting), and both must hold once more, right
// before the signal. Without one of them, or with no composer in time
// (reportLimit), the start goes on as if the agent had reported, and marks the
// row live as any start does. No key is typed, no group signalled, no SIGKILL
// sent.
func (m *Manager) awaitReport(ctx context.Context, l launch, first execx.Process, a herdr.AgentInfo) (herdr.AgentInfo, error) {
	if first.PID == 0 {
		return a, nil
	}
	pane, began := l.ref.pane, m.now()
	looks, cancel := context.WithTimeout(ctx, reportLimit)
	defer cancel()
	var shown time.Time // when the composer first showed
	waited := func() bool { return !shown.IsZero() && m.now().Sub(shown) >= reportWait }
	for range int(reportLimit / reportPoll) {
		if b, seen, err := m.reported(looks, l, a); seen == seenDone {
			return b, err
		}
		if shown.IsZero() && atComposer(m.readVisible(looks, l.ref)) {
			shown = m.now()
		}
		if waited() || m.sleep(looks, reportPoll) != nil {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return a, fmt.Errorf("agents: start in pane %s: the wait for its agent's first report: %w", pane, err)
	}
	seen := seenNothing
	if waited() && atComposer(m.readVisible(looks, l.ref)) {
		var b herdr.AgentInfo
		var err error
		b, seen, err = m.stillSilent(looks, l, first, a)
		if seen == seenSilent && atComposer(m.readVisible(looks, l.ref)) {
			m.backToStarting(ctx, l.sess) // it can wait for a pass, so the look after it is the last before the signal
			b, seen, err = m.stillSilent(looks, l, first, a)
			if seen == seenSilent && !atComposer(m.readVisible(looks, l.ref)) {
				seen = seenNothing
			}
		} else if seen == seenSilent {
			seen = seenNothing
		}
		if seen == seenDone {
			return b, err
		}
	}
	if seen != seenSilent {
		m.logf("agents: start of %s in pane %s: its agent reported no status within %s, and is not proven to be the one launched, silent and at rest at its composer: left as it is",
			l.role, pane, m.now().Sub(began).Round(time.Second))
		return a, nil
	}
	return a, m.endSilent(ctx, l, first, began)
}

// seen is what a look at a launched agent's pane shows (reported).
type seen int

const (
	seenNothing seen = iota // nothing certain: a failed read, another program
	seenSilent              // the agent runs and reports no status
	seenDone                // it reported, or its start failed (with an error)
)

// reported looks at l's pane for its agent's first report: a with it, once
// there is one. A pane back at its shell, or gone, is a start that failed, with
// that error.
func (m *Manager) reported(ctx context.Context, l launch, a herdr.AgentInfo) (herdr.AgentInfo, seen, error) {
	p, err := m.d.Herdr.PaneGet(ctx, l.ref.pane)
	switch {
	case isGone(err):
		return a, seenDone, fmt.Errorf("agents: start %s in %s: %w", l.ref.name, l.ref.pane, err)
	case err != nil:
		return a, seenNothing, nil //nolint:nilerr // the next look reads it again
	case p.NoStatus:
		return a, seenSilent, nil
	case p.Agent == l.kind:
		a.AgentStatus = p.AgentStatus
		return a, seenDone, nil
	}
	if pi, err := m.d.Herdr.PaneProcessInfo(ctx, l.ref.pane); err != nil || !herdr.IdleShell(pi) {
		return a, seenNothing, nil //nolint:nilerr // as above
	}
	m.startOver(ctx, l.sess)
	return a, seenDone, fmt.Errorf("agents: start %s in %s: %w", l.ref.name, l.ref.pane, &herdr.Error{Method: "agent.start", Code: herdr.CodeAgentNotFound,
		Message: "the agent ended in its startup: its shell is back in the foreground"})
}

// stillSilent is reported's look, silent only while first, by pid and start,
// leads the pane and l's hooks named no prompt since the launch. The process
// table, which can be slow, is read first.
func (m *Manager) stillSilent(ctx context.Context, l launch, first execx.Process, a herdr.AgentInfo) (herdr.AgentInfo, seen, error) {
	same := m.silentProcess(ctx, l.ref.pane, l.kind).Same(first)
	a, what, err := m.reported(ctx, l, a)
	if what == seenSilent && (!same || m.hooksWorkedSince(l.sess.ID, l.at)) {
		what = seenNothing
	}
	return a, what, err
}

// atComposer reports whether a screen that was read shows a composer, whatever
// it holds, no dialog and no turn.
func atComposer(text string, err error) bool {
	return err == nil && !dialogShown(text) && composerShown(text) && !workLine.MatchString(text)
}

// endSilent ends first, l's silent agent, with one SIGTERM and returns the
// start's error. The caller put the row back to starting (backToStarting) and proved
// the agent right before; the row goes back once more after the signal, for a
// pass may see the process as it ends.
func (m *Manager) endSilent(ctx context.Context, l launch, first execx.Process, began time.Time) error {
	pane := l.ref.pane
	m.dropHooksOf(l.sess.ID, first.PID)
	if err := m.signal(first.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		m.dropHooksOf(l.sess.ID, 0)
		return fmt.Errorf("agents: start in pane %s: its agent never reported its status: signal pid %d: %w", pane, first.PID, err)
	}
	if _, err := m.d.Herdr.WaitIdleShell(ctx, pane, QuitIdleTimeout); err != nil && !isGone(err) {
		m.dropHooksOf(l.sess.ID, 0)
		return fmt.Errorf("agents: start in pane %s: its agent never reported its status and did not end on SIGTERM: %w: %w", pane, ErrBusy, err)
	} else if err == nil {
		m.startOver(ctx, l.sess)
	}
	return &silentStart{session: l.sess.ID, pane: pane, waited: m.now().Sub(began).Round(time.Second)}
}

// startOver is backToStarting for a start whose process ended: its waiting
// session id goes with it (hookIDs).
func (m *Manager) startOver(ctx context.Context, sess store.Session) {
	m.markedLive(sess.ID, m.now()) // before the wait for the lock: a pass that holds it must not lose the row
	m.obsMu.Lock()
	delete(m.hookIDs, sess.ID)
	m.obsMu.Unlock()
	m.backToStarting(ctx, sess)
}

// backToStarting puts the row of a start whose agent ends, or ended, back to
// starting, for the next start to take: an observe pass that saw the agent made
// it live, and a live row over a shell is lost, which a caller answers by
// recovering the role, whatever runs there by then. A snapshot taken before now
// no longer counts for the row (staleFor), and a pass that sees the process
// still ending makes a live row that no look loses within LostGrace
// (markedLive). A row no longer live is left as it is.
func (m *Manager) backToStarting(ctx context.Context, sess store.Session) {
	m.markedLive(sess.ID, m.now())
	m.obsMu.Lock()
	defer m.obsMu.Unlock()
	m.lookedAt[sess.ID] = m.now()
	err := m.d.Store.TransitionSession(ctx, sess.ID, []string{store.SessionLive}, store.SessionStarting, nil)
	if err != nil && !errors.Is(err, store.ErrConflict) {
		m.logErr(ctx, err, "agents: %s (session %d): back to starting: %v", sess.Role, sess.ID, err)
	}
}

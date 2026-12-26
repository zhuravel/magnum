package agents

import (
	"context"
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

// reportWait is how long a start waits for its Claude Code's first report,
// past its startup dialogs, reading the pane every reportPoll.
const (
	reportWait = 30 * time.Second
	reportPoll = time.Second
)

// silentProcess is the process of kind, Claude Code alone, that leads pane's
// foreground under the pane's shell and reports no status on a backend that
// needs one (herdr.Pane.NoStatus); the zero process for any other pane, for a
// terminal of another machine, whose pids mean nothing here, and where the
// process or its start cannot be read.
func (m *Manager) silentProcess(ctx context.Context, pane, kind string) execx.Process {
	if kind != KindClaude || m.hintAt(pane) != terminal.BackendHerdrCore || strings.Contains(pane, "/") {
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

// awaitReport waits up to reportWait for the first report of agent a, which a
// start launched as l and process first (silentProcess right after
// the launch; the zero process: a is not waited for), and returns a with it.
// An agent still silent then is ended with one SIGTERM to that process, and
// the start fails with ErrNeverReported once the pane is its shell again
// (ErrBusy when it is not within QuitIdleTimeout). The signal needs a screen
// with a composer and no dialog, and then the same process, by pid and start,
// still leading the pane and silent; without that the start goes on as if the
// agent had reported. No key is typed, no group signalled, no SIGKILL sent.
func (m *Manager) awaitReport(ctx context.Context, l launch, first execx.Process, a herdr.AgentInfo) (herdr.AgentInfo, error) {
	pane := l.ref.pane
	if first.PID == 0 {
		return a, nil
	}
	began := m.now()
	for range int(reportWait / reportPoll) {
		if p, err := m.d.Herdr.PaneGet(ctx, pane); err == nil && !p.NoStatus {
			if p.Agent != "" {
				a.AgentStatus = p.AgentStatus
			}
			return a, nil
		}
		if m.now().Sub(began) >= reportWait || m.sleep(ctx, reportPoll) != nil {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return a, fmt.Errorf("agents: start in pane %s: the wait for its agent's first report: %w", pane, err)
	}
	atComposer := m.atComposer(ctx, l.ref) // before the process, whose look is the last before the signal
	if now := m.silentProcess(ctx, pane, l.kind); !atComposer || !now.Same(first) {
		m.logf("agents: start of %s in pane %s: its agent reported no status within %s, and is not proven to be the one launched, silent at its composer: left as it is",
			l.role, pane, reportWait)
		return a, nil
	}
	if err := m.signal(first.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return a, fmt.Errorf("agents: start in pane %s: its agent never reported its status: signal pid %d: %w", pane, first.PID, err)
	}
	if _, err := m.d.Herdr.WaitIdleShell(ctx, pane, QuitIdleTimeout); err != nil && !isGone(err) {
		return a, fmt.Errorf("agents: start in pane %s: its agent never reported its status and did not end on SIGTERM: %w: %w", pane, ErrBusy, err)
	} else if err == nil {
		m.startOver(ctx, l.sess)
	}
	return a, &silentStart{session: l.sess.ID, pane: pane, waited: m.now().Sub(began).Round(time.Second)}
}

// atComposer reports whether the screen at ref shows a composer, whatever it
// holds, and no dialog.
func (m *Manager) atComposer(ctx context.Context, ref paneRef) bool {
	text, err := m.readVisible(ctx, ref)
	return err == nil && !dialogShown(text) && composerShown(text)
}

// startOver puts the row of a start whose agent was ended, its pane a shell
// again, back to starting, for the next start to take: an observe pass that
// saw the agent made it live, and a live row over a shell is lost. The ended
// process's waiting session id goes with it (hookIDs), and a snapshot taken
// before now no longer counts for the row (staleFor). A row no longer live is
// left as it is.
func (m *Manager) startOver(ctx context.Context, sess store.Session) {
	m.obsMu.Lock()
	defer m.obsMu.Unlock()
	delete(m.hookIDs, sess.ID)
	m.lookedAt[sess.ID] = m.now()
	err := m.d.Store.TransitionSession(ctx, sess.ID, []string{store.SessionLive}, store.SessionStarting, nil)
	if err != nil && !errors.Is(err, store.ErrConflict) {
		m.logErr(ctx, err, "agents: %s (session %d): back to starting: %v", sess.Role, sess.ID, err)
	}
}

package engine

// The daemon's PATH from the login shell ([daemon] shell_path). launchd gives
// the daemon a fixed PATH (mise's shims and the system directories), while
// the operator's tools, DBngin's MySQL, PostgreSQL and Redis among them, are
// on the PATH only their shell's exports build. With the key on, the daemon
// command asks the login shell for its PATH before anything runs and appends
// the directories the daemon's own lacks (internal/cli); the engine records
// what it took at its start: one event and a kv row `magnum status` reads.
// A read that timed out is tried again while the daemon runs
// (Options.ShellPATHRetry), and the engine records each state a retry
// reaches in the same row, after the start's.

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// KVDaemonShellPATH is what the running daemon took from the login shell's
// PATH, at its start or on a retry since, as ShellPATH's JSON (the count,
// never a directory); absent with [daemon] shell_path off.
const KVDaemonShellPATH = "daemon.shell_path"

// ShellPATH is what the daemon took from the operator's login shell's PATH
// ([daemon] shell_path): at its start, or on a retry while it runs.
type ShellPATH struct {
	// Shell is the login shell's base name ("zsh").
	Shell string `json:"shell"`
	// Added are the directories appended to the daemon's PATH, in the
	// shell's order. Only the debug log names them: a directory's name can
	// carry a secret's path, so the event and the kv row keep Count.
	Added []string `json:"-"`
	// Count is how many directories were appended.
	Count int `json:"added"`
	// Failed says why the shell gave no PATH ("answered nothing in 20s",
	// "exited with status 1", "printed no PATH", "could not start"); "" when
	// it gave one. The daemon's PATH is then launchd's alone.
	Failed string `json:"failed,omitempty"`
	// Tries is how many times the last read asked the shell: 2 when it
	// answered nothing in time at first and was asked once more.
	Tries int `json:"tries,omitempty"`
	// Retries is how many times the running daemon read the shell's PATH
	// again after the read at its start timed out, each read as the
	// start's (Options.ShellPATHRetry); 0 for the start's own.
	Retries int `json:"retries,omitempty"`
	// Next is when the daemon reads the shell's PATH again: set while a read
	// that timed out waits for its retry; zero once a read gave the PATH,
	// and after a failure no retry cures (an exit, no PATH line).
	Next time.Time `json:"next,omitzero"`
	// RetriedAt is when the retry that gave the PATH ended; zero for the
	// start's.
	RetriedAt time.Time `json:"retried_at,omitzero"`
}

// Retrying reports that the read failed and the daemon reads the shell's
// PATH again at Next.
func (s ShellPATH) Retrying() bool { return s.Failed != "" && !s.Next.IsZero() }

// Message is the daemon.shell_path event's text: "PATH from zsh: 4
// directories added" (with " on a second try" when the first ask answered
// nothing in time, " on a retry" when a retry while the daemon runs gave
// it), or why the launchd PATH stays, and when the daemon asks again while
// it retries.
func (s ShellPATH) Message() string {
	if s.Failed != "" {
		msg := "the login shell (" + s.Shell + ") " + s.Failed + ". The launchd PATH stays"
		if s.Retrying() {
			msg += "; the daemon asks again at " + s.Next.Local().Format("15:04")
		}
		return msg
	}
	again := ""
	switch {
	case s.Retries > 0:
		again = " on a retry"
	case s.Tries > 1:
		again = " on a second try"
	}
	return "PATH from " + s.Shell + ": " + textx.Count(s.Count, "directory", "directories") + " added" + again
}

// ReadShellPATH is what the running daemon took from the login shell's PATH
// (KVDaemonShellPATH): at its start, or on its latest retry since; false
// with [daemon] shell_path off or before a daemon recorded it.
func ReadShellPATH(ctx context.Context, st *store.Store) (ShellPATH, bool) {
	v, ok, err := st.GetKV(ctx, KVDaemonShellPATH)
	if err != nil || !ok || v == "" {
		return ShellPATH{}, false
	}
	var s ShellPATH
	if json.Unmarshal([]byte(v), &s) != nil {
		return ShellPATH{}, false
	}
	return s, true
}

// recordShellPATH writes what this start took from the login shell's PATH
// (Options.ShellPATH) for `magnum status` and records it in one event (warn
// when the shell gave none); the directories go to the debug log alone.
// With [daemon] shell_path off it removes an earlier start's row. A read
// that timed out is then tried again (retryShellPATH), whose states the
// same row takes after this one.
func (e *Engine) recordShellPATH(ctx context.Context) {
	s := e.shellPATH
	if s == nil {
		e.delKV(ctx, KVDaemonShellPATH)
		return
	}
	e.writeShellPATH(ctx, *s)
	level := "info"
	if s.Failed != "" {
		level = "warn"
	}
	e.event(ctx, level, "", "daemon.shell_path", s.Message(), map[string]any{"shell": s.Shell, "added": s.Count})
	if len(s.Added) > 0 {
		e.log.Debug("PATH from the login shell", "shell", s.Shell, "added", execx.Redact(strings.Join(s.Added, ":")))
	}
	e.retryShellPATH(ctx)
}

// writeShellPATH writes s as the row `magnum status` and doctor read.
func (e *Engine) writeShellPATH(ctx context.Context, s ShellPATH) {
	if raw, err := json.Marshal(s); err == nil {
		e.setKV(ctx, KVDaemonShellPATH, string(raw))
	}
}

// retryShellPATH starts the retry of a read of the login shell's PATH that
// timed out at the start (Options.ShellPATHRetry), after the start's row
// was written, so no retry's state comes before it: one retry at a time, on
// a goroutine of its own that the stop ends (stopShellPATHRetry) and waits
// for (shellWG). None with --once, which ends after a tick.
func (e *Engine) retryShellPATH(ctx context.Context) {
	s := e.shellPATH
	if e.shellRetry == nil || s == nil || !s.Retrying() || e.once {
		return
	}
	e.shellMu.Lock()
	defer e.shellMu.Unlock()
	if e.shellStop != nil {
		return
	}
	rctx, cancel := context.WithCancel(ctx)
	e.shellStop = cancel
	retry := e.shellRetry
	e.shellWG.Go(func() {
		defer cancel()
		e.safely(rctx, "retry of the login shell's PATH", "", func() { retry(rctx, e.retriedShellPATH) }, nil)
	})
}

// stopShellPATHRetry ends the retry of the login shell's PATH, if one runs.
func (e *Engine) stopShellPATHRetry() {
	e.shellMu.Lock()
	defer e.shellMu.Unlock()
	if e.shellStop != nil {
		e.shellStop()
	}
}

// waitShellPATHRetry is the stop's wait for the retry of the login shell's
// PATH (shutdown's, within shutdownWait): it returns once the retry ended,
// so a shell it asked is ended before the process is, and at once when none
// ran. It tells shellWaiting, a test's seam, as it begins to wait and
// shellWaited once the wait ended, so a stop that never calls it tells
// neither, and a wait cut from between them tells shellWaited while the
// retry still runs.
func (e *Engine) waitShellPATHRetry() {
	if e.shellWaiting != nil {
		e.shellWaiting()
	}
	e.shellWG.Wait()
	if e.shellWaited != nil {
		e.shellWaited()
	}
}

// retriedShellPATH records the state a retry of the login shell's PATH
// reached, after the start's in the same row: a failed try only there (its
// tries and the next one's time; no event, no warning per try), the PATH
// it gave in one info event too, its directories in the debug log alone.
func (e *Engine) retriedShellPATH(ctx context.Context, s ShellPATH) {
	e.writeShellPATH(ctx, s)
	if s.Failed != "" {
		return
	}
	e.event(ctx, "info", "", "daemon.shell_path", s.Message(), map[string]any{"shell": s.Shell, "added": s.Count, "retries": s.Retries})
	if len(s.Added) > 0 {
		e.log.Debug("PATH from the login shell on a retry", "shell", s.Shell, "added", execx.Redact(strings.Join(s.Added, ":")))
	}
}

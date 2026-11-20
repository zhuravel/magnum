package cli

// The retry of the login shell's PATH ([daemon] shell_path) while a daemon
// runs. A read at the start that answered nothing in time (a busy disk at a
// logout, a cold start of the shell's startup files) left the daemon with
// launchd's PATH for its whole life: the tools only the shell's exports find
// (DBngin's redis-cli and mysql) were missing until a restart by hand. Each
// daemon, the review daemon and the factory daemon, now reads it again in
// the background, the same way (shellPATHWatch.run), until a read gives the
// PATH or the daemon stops.

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/textx"
)

// shellPATHRetryFirst is how long after a read of the login shell's PATH
// that answered nothing in time the daemon reads it again, and
// shellPATHRetryMax the longest it waits between two reads: each wait is
// twice the one before (shellPATHBackoff).
const (
	shellPATHRetryFirst = time.Minute
	shellPATHRetryMax   = 30 * time.Minute
)

// shellPATHBackoff is the wait before the read that follows retries
// retries: 1 minute after the start's, then 2, 4, 8 and 16, then 30 minutes
// each.
func shellPATHBackoff(retries int) time.Duration {
	return min(shellPATHRetryFirst<<min(max(retries, 0), 5), shellPATHRetryMax)
}

// shellPATHWatch is a daemon's read of the login shell's PATH for the
// daemon's life: the start's (daemonShellPATH), then, while a read answered
// nothing in time, a read again in the background (run). Each daemon keeps
// one (daemonEnv); its state is what the daemon records for `magnum status`,
// `magnum factory status` and doctor, and what a factory claim that finds no
// executable waits on (pending). A nil watch is the key off.
type shellPATHWatch struct {
	// sys is daemonSys as the daemon started: the retries' Getenv, Setenv,
	// runner, Sleep and Now, never a later swap's. timeout is
	// shellPATHTimeout then: each retry asks for it, and for twice it after
	// a timeout, as the start does.
	sys     daemonGroupSys
	timeout time.Duration

	// running is held while run runs: one retry at a time.
	running sync.Mutex
	mu      sync.Mutex
	cur     *engine.ShellPATH
}

// newShellPATHWatch is the watch of a daemon whose start read s (nil with
// the key off: no watch).
func newShellPATHWatch(s *engine.ShellPATH) *shellPATHWatch {
	if s == nil {
		return nil
	}
	return &shellPATHWatch{sys: daemonSys, timeout: shellPATHTimeout, cur: s}
}

// state is the read as it stands: the start's, or the latest retry's; nil
// with the key off.
func (w *shellPATHWatch) state() *engine.ShellPATH {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	s := *w.cur
	return &s
}

// retrying reports that the daemon reads the shell's PATH again (the
// state's Next).
func (w *shellPATHWatch) retrying() bool {
	s := w.state()
	return s != nil && s.Retrying()
}

// getenv reads the daemon's environment as the watch's reads do.
func (w *shellPATHWatch) getenv(key string) string { return w.sys.Getenv(key) }

// pending is why a tool may be missing from the daemon's PATH while a read
// of the login shell's PATH is due again: "no PATH from zsh yet (2 tries,
// the next at 14:35)"; "" once a read gave the PATH, after a failure no
// retry cures, and with the key off.
func (w *shellPATHWatch) pending() string {
	s := w.state()
	if s == nil || !s.Retrying() {
		return ""
	}
	return shellPATHText(*s, w.sys.now())
}

// run reads the login shell's PATH again while the read before it answered
// nothing in time: at the state's Next (1 minute after the start's, then
// doubling up to 30 minutes, shellPATHBackoff), with the start's read
// (readShellPATH: the same asks, timeout and merge, through the same
// Getenv, Setenv and runner), one read at a time, until one gives the PATH
// (set in the daemon's own environment, which every command started after
// inherits), fails in a way no retry cures, or ctx ends (the daemon's stop:
// the wait ends at once, and a shell asked meanwhile is killed with its
// process group, as execx ends a command its context cut). record gets
// each state a read reached, in order: the daemon's one writer of its
// record. A second run while one runs returns at once.
func (w *shellPATHWatch) run(ctx context.Context, record func(context.Context, engine.ShellPATH)) {
	if w == nil || !w.running.TryLock() {
		return
	}
	defer w.running.Unlock()
	for {
		cur := w.state()
		if cur == nil || !cur.Retrying() {
			return
		}
		if w.sys.sleep(ctx, max(cur.Next.Sub(w.sys.now()), 0)) != nil {
			return
		}
		s, again := readShellPATH(ctx, w.sys, w.timeout)
		if ctx.Err() != nil {
			return // the daemon stops: its record keeps the last state
		}
		s.Retries = cur.Retries + 1
		switch now := w.sys.now(); {
		case s.Failed == "":
			s.RetriedAt = now
		case again:
			s.Next = now.Add(shellPATHBackoff(s.Retries))
		}
		w.mu.Lock()
		w.cur = s
		w.mu.Unlock()
		record(ctx, *s)
	}
}

// shellPATHText is a daemon's PATH from the login shell as the status lines
// and doctor say it: "PATH +4 directories from zsh", with " (on a retry at
// 14:05)" when a retry gave it; "no PATH from zsh yet (3 tries, the next at
// 14:35)" while a read is due again, each read a try, the start's the
// first; "no PATH from zsh (printed no PATH)" after a failure no retry
// cures. Fixed words: the shell's output never shows.
func shellPATHText(s engine.ShellPATH, now time.Time) string {
	switch {
	case s.Retrying():
		return fmt.Sprintf("no PATH from %s yet (%s, the next at %s)", s.Shell, textx.Count(s.Retries+1, "try", "tries"),
			inspClock(now, s.Next))
	case s.Failed != "":
		return "no PATH from " + s.Shell + " (" + s.Failed + ")"
	}
	text := fmt.Sprintf("PATH +%s from %s", textx.Count(s.Count, "directory", "directories"), s.Shell)
	if !s.RetriedAt.IsZero() {
		text += " (on a retry at " + inspClock(now, s.RetriedAt) + ")"
	}
	return text
}

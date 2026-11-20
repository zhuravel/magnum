package factory

// The daemon's PATH from the login shell ([daemon] shell_path) while it
// runs. A read at the daemon's start that answered nothing in time leaves it
// with launchd's PATH, which lacks the tools only the shell's exports find
// (DBngin's redis-cli): the claim of a copy then failed on its Redis flush,
// and a fix loop ended failed, until a restart by hand. The daemon reads the
// PATH again off its loop (Deps.ShellPATHRetry), and a claim whose command
// finds no executable meanwhile waits for it (pathPending), saying why.

import (
	"context"
	"errors"
	"os/exec"
)

// retryShellPATH starts the daemon's retry of a read of the login shell's
// PATH that answered nothing in time (Deps.ShellPATHRetry) off the loop, on
// the engine's context, which a drain and the stop cancel and wait for
// (stopBackground); once, at the start.
func (e *Engine) retryShellPATH() {
	if retry := e.d.ShellPATHRetry; retry != nil {
		e.goBackground("retry of the login shell's PATH", func(ctx context.Context) { retry(ctx) })
	}
}

// toolPending is a claim's error whose command found no executable while a
// read of the login shell's PATH was due again (pathPending): the machine's
// fault, a wait that costs the work nothing (claimWaitWhat), never its
// failure. what is the wait's words.
type toolPending struct {
	err  error
	what string
}

func (p toolPending) Error() string { return p.err.Error() }
func (p toolPending) Unwrap() error { return p.err }

// pathPending is a claim's error err as a wait when a command of it found
// no executable (exec.ErrNotFound) while Deps.ShellPATHPending names a read
// of the login shell's PATH that is due again: "redis-cli is not on the
// daemon's PATH: no PATH from zsh yet (2 tries, the next at 14:35)". Any
// other error, and a missing executable once the read gave the PATH (or
// failed in a way no retry cures, or with the key off), stays as it is:
// the work's failure, as before. The claim tries again after its backoff,
// with no bound of its own: the read is tried again until it gives the PATH
// or the daemon stops.
func (e *Engine) pathPending(err error) error {
	if err == nil || e.d.ShellPATHPending == nil {
		return err
	}
	missing, ok := errors.AsType[*exec.Error](err)
	if !ok || !errors.Is(missing.Err, exec.ErrNotFound) {
		return err
	}
	pending := e.d.ShellPATHPending()
	if pending == "" {
		return err
	}
	return toolPending{err: err, what: missing.Name + " is not on the daemon's PATH: " + pending}
}

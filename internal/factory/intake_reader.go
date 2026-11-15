package factory

// The readers of a task's key (DECISIONS "Magnum reads Linear issues"): a
// key is read from Jira, or, when it is a key of a Linear tracker of the
// task's repository and [linear] is on, from Linear. The tracker stays among
// otherTrackers whatever reads it, so the tracking, the Jira plans and
// comments and the PR's Jira status (jiraKeyOf) never take a Linear key, and
// the keys of Linear trackers in your words are never found; the reader is
// picked here, by the key's tracker. Each reader has its own budget of tries
// a tick and its own "does not answer": a Linear outage never holds a Jira
// read or the tracking, nor a Jira outage a Linear read. The backoff's shape
// (jiraBackoff, jiraGiveUp) is the two readers' own, the same.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/jira"
)

// Linear reads a Linear issue by its key as a ticket (internal/linear), when
// [linear] is on: the start of a key of a Linear tracker, a waiting task's
// retry, the new-task preview and the key your answer links. It only reads.
type Linear interface {
	Ticket(ctx context.Context, key string) (jira.Ticket, error)
}

// keyReader reads a task's key from its tracker: name is the tracker's in
// the words of the waits and refusals and the who of a task that waits for
// it ("Jira", "Linear"), read its read (nil while its table is off, off
// saying so: "[jira] is off"), left the tick's tries of it that are left
// (jiraTriesPerTick each), and file what its refusal of a missing token file
// calls the file ("token file", "key file") with what to do about it.
type keyReader struct {
	name, off, file, fix string
	read                 jiraReader
	left                 *int
}

// jiraKeys is the reader of a Jira key.
func (e *Engine) jiraKeys() keyReader {
	r := keyReader{name: waitJira, off: "[jira] is off", file: "token file", left: &e.jiraLeft}
	if e.d.Jira != nil {
		r.read = e.d.Jira.Ticket
	}
	return r
}

// linearKeys is the reader of a key of a Linear tracker of repo. An issue
// moved to another team answers with its new key; a key no Linear tracker of
// repo knows would read as a Jira key everywhere after (jiraKeyOf), so the
// key you gave stays the ticket's then.
func (e *Engine) linearKeys(repo string) keyReader {
	r := keyReader{name: waitLinear, off: "[linear] is off", file: "key file", left: &e.linearLeft,
		fix: ": write a personal Linear API key alone into it, chmod 600"}
	if e.d.Linear == nil {
		return r
	}
	r.read = func(ctx context.Context, key string) (jira.Ticket, error) {
		tk, err := e.d.Linear.Ticket(ctx, key)
		if err == nil && tk.Key != key && !e.linearKey(repo, tk.Key) {
			tk.Key = key
		}
		return tk, err
	}
	return r
}

// readerOf is the reader of key for a task of repo: Linear's for a key of a
// Linear tracker (otherTracker, isLinear), whose read is nil while [linear]
// is off; none (ok false) for a key of another tracker that is not Jira,
// which the factory never reads; Jira's for any other key, an empty one
// included (a prompt's found keys are Jira's).
func (e *Engine) readerOf(repo, key string) (r keyReader, ok bool) {
	if tr, other := e.otherTracker(repo, key); other && key != "" {
		if isLinear(tr) {
			return e.linearKeys(repo), true
		}
		return keyReader{}, false
	}
	return e.jiraKeys(), true
}

// readerFor is the reader of task t that waits for its tracker: its key's
// as the config says now (readerOf), whatever its wait says, so a Linear key
// is never sent to Jira, nor a Jira key to Linear, after a config change;
// Jira's for a task that holds no key (a prompt's found keys). ok is false
// for a key of a tracker the factory does not read.
func (e *Engine) readerFor(t registry.Task) (keyReader, bool) {
	if t.JiraKey == "" {
		return e.jiraKeys(), true
	}
	return e.readerOf(t.Repo, t.JiraKey)
}

// linearKey reports whether key is a key of a Linear tracker of repo.
func (e *Engine) linearKey(repo, key string) bool {
	tr, ok := e.otherTracker(repo, key)
	return ok && key != "" && isLinear(tr)
}

// readsLinear reports whether a start's key of tracker other (readStart) is
// read from Linear: other is Linear's and [linear] is on. With [linear] off
// such a key is the task's key and the task starts from your words
// (startOther), as before.
func (e *Engine) readsLinear(other bool, tr config.Tracker) bool {
	return other && isLinear(tr) && e.d.Linear != nil
}

// waitsForTracker reports whether who is a wait for a tracker's answer.
func waitsForTracker(who string) bool { return who == waitJira || who == waitLinear }

// notInTracker is the refusal of a key its tracker does not know: its words
// are the start's ("PR-12399 is not in Jira", "EX-12 is not in Linear"), and
// the tracker's error stays in its chain.
type notInTracker struct {
	key, tracker string
	err          error
}

func (e notInTracker) Error() string { return e.key + " is not in " + e.tracker }
func (e notInTracker) Unwrap() error { return e.err }

// keyCause is a refusal of r's tracker for key in the words of a start: a
// key it does not know, a missing token file (and what to do about it), or
// any other cause, which keeps the tracker's error.
func keyCause(r keyReader, key string, err error) error {
	je, ok := errors.AsType[*jira.Error](err)
	switch {
	case ok && je.Class == jira.ClassNotFound:
		return notInTracker{key: key, tracker: r.name, err: err}
	case ok && je.Class == jira.ClassTokenFile && errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("the %s %s is missing: %s%s", r.name, r.file, je.File, r.fix)
	}
	return fmt.Errorf("cannot read %s from %s: %w", key, r.name, err)
}

package factory

// The calls a decide planned against (DECISIONS "A call you decided stays a
// call until the fixer's turn reads it"; the engine's kvPRFixDecided). The
// factory's decide only queues its loop, which starts when a loop is free,
// and the turn's calls came from the loop's record and the look's
// (fixerCalls): a look that dropped the look's call before the turn (once
// the raise left magnum's row; a whole read then finds the thread answered
// and prunes its key) took the call away, and your posted reply reached the
// fixer as no decision.
// So the decide records, before its replies go out, every call it planned
// against (fixerCalls of the loop it queues: the loop's calls, its optional
// calls and the look's) in decided.json in the PR work's folder, whatever
// comes of its queue, and every start of a loop on the PR takes the record
// into its loop's record (Calls), where the loop's own record of a thread
// (its calls and optional calls) wins: a loop's first cycle (beginLoop,
// through nextLoop, in each of its branches) and a next cycle in line
// (cycleSpan). The record goes once the loop's record that took it is
// written.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
)

// fixDecidedFile holds, in a PR work's folder, the calls a decide planned
// against (fixDecided), until a loop's start takes them.
const fixDecidedFile = "decided.json"

// fixDecided is decided.json: when the decide recorded it, and the calls
// it planned against, by the id of each thread's first comment, with when
// the fixer made each.
type fixDecided struct {
	At    time.Time            `json:"at"`
	Calls map[string]time.Time `json:"calls"`
}

// decidedPath is decided.json of PR work w.
func (e *Engine) decidedPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixDecidedFile)
}

// noteDecided records calls, the calls a decide on PR work w planned
// against, before its replies go out; none records nothing. It replaces an
// earlier record, whose calls the plan read already (nextLoop takes them).
func (e *Engine) noteDecided(w registry.PRWork, calls map[int64]time.Time) error {
	if len(calls) == 0 {
		return nil
	}
	rec := fixDecided{At: e.now().UTC(), Calls: make(map[string]time.Time, len(calls))}
	for id, at := range calls {
		rec.Calls[strconv.FormatInt(id, 10)] = at.UTC()
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.decidedPath(w)), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.decidedPath(w), b, 0o600)
}

// decidedCalls are the calls of PR work w's decide record; none when there
// is none, or it does not read (logged: the start goes on without it).
func (e *Engine) decidedCalls(w registry.PRWork) map[string]time.Time {
	b, err := os.ReadFile(e.decidedPath(w))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var rec fixDecided
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil {
		e.log.Warn("fix lane: read the calls a decide planned against", "work", w.ID, "err", err)
		return nil
	}
	return rec.Calls
}

// takeDecided takes PR work w's decide record into l, the record of the
// loop that starts: each call into its calls, but for a thread the loop's
// own record holds (its calls, or an optional call with its time), which
// wins.
func (e *Engine) takeDecided(w registry.PRWork, l *fixLoop) {
	for id, at := range e.decidedCalls(w) {
		if _, ok := l.Calls[id]; ok || at.IsZero() || slices.ContainsFunc(l.Optional, func(c fixwork.OptionalCall) bool {
			return strconv.FormatInt(c.Thread, 10) == id && !c.At.IsZero()
		}) {
			continue
		}
		if l.Calls == nil {
			l.Calls = map[string]time.Time{}
		}
		l.Calls[id] = at
	}
}

// dropDecided removes PR work w's decide record once the loop's record that
// took it is written.
func (e *Engine) dropDecided(w registry.PRWork) {
	if err := os.Remove(e.decidedPath(w)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.log.Warn("fix lane: remove the calls a decide planned against", "work", w.ID, "err", err)
	}
}

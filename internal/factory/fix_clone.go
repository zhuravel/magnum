package factory

// A fix claim clones a watched repository with no clone (DECISIONS "A fix
// claim clones a watched repository with no clone"). The per-PR checkout of
// a repository a [[watch]] covers is added from the clone under the watch's
// clone_root, which magnum's review makes when it first reviews a PR there;
// in a repository of the watch's manual_repos magnum reviews nothing by
// itself, so a fix loop there waited for a clone that never came. The fix
// claim now makes it (copySet.cloneFix), off the loop as the rest of the
// claim: slots' clone step (TryClone), the one magnum's review runs, under
// the path's lock both daemons take, which the claim never waits on (a clone
// another step runs now is a wait). The look never clones: FixClone answers
// a repository with no clone as a wait, as before. While the claim clones,
// or waits for another step's clone, the loop that waits to start says so
// (fixwork.StartWaitClone; the claim's words name the repository, the path
// and who clones it); a clone that fails or a folder at the path that is no
// clone of the repository ends the loop needing you (cloneEnd), naming the
// path and the error.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/slots"
)

// CloneBy is who the factory's clone steps are in a clone's lock
// (slots.Deps.CloneBy of the copies' slot manager), as a clone step that
// finds the lock held names its holder: "the factory clones example/shop
// into … now".
const CloneBy = "the factory"

// cloneTarget is where the main clone of a watched repository with no clone
// yet goes (fixPlaceOf): the watch whose clone_root holds it and the path
// (slots.MainClonePath).
type cloneTarget struct {
	watch config.Watch
	path  string
}

// cloneFailed is a fix claim's clone that failed: git's clone (no access,
// no network, its limit), or slots' refusal of the folder at its path
// (slots.CloneRefusal: no clone of the repository, which is left as it
// is). It is no wait: the loop ends needing you (cloneEnd).
type cloneFailed struct {
	repo, path string
	err        error
}

// Error names the repository, the path and the clone's error, or the
// refusal's words (which name the path) and its fix.
func (f cloneFailed) Error() string {
	if r, ok := errors.AsType[*slots.CloneRefusal](f.err); ok {
		return fmt.Sprintf("the factory cannot clone %s for its fix: %s; %s", f.repo, r.What, r.Fix)
	}
	return fmt.Sprintf("the factory could not clone %s into %s for its fix: %s", f.repo, f.path, strings.TrimPrefix(f.err.Error(), "slots: "))
}

func (f cloneFailed) Unwrap() error { return f.err }

// cloneNoteKey is the context key of a fix claim's note of the clone it
// makes (withCloneNote).
type cloneNoteKey struct{}

// withCloneNote is ctx carrying note, which a fix claim calls with its
// words when it starts to clone its repository (noteClone): the engine's
// claim run keeps them for the loop's wait.
func withCloneNote(ctx context.Context, note func(what string)) context.Context {
	return context.WithValue(ctx, cloneNoteKey{}, note)
}

// noteClone tells the claim's run, when ctx carries its note, that the
// claim clones now, in what words.
func noteClone(ctx context.Context, what string) {
	if note, _ := ctx.Value(cloneNoteKey{}).(func(string)); note != nil {
		note(what)
	}
}

// cloneFix makes the main clone of PR work w's repository at to, which it
// has none of, and returns where the fix works then (fixPlaceOf): slots'
// clone step, which never waits on another's lock. Another clone step that
// clones there now is a wait (noCopy, the clone's: "no clone of
// example/shop yet: magnum clones it into … now"); a claim a release or a
// stop cut ends with its context; any other failure is cloneFailed.
func (c *copySet) cloneFix(ctx context.Context, w registry.PRWork, to cloneTarget) (fixPlace, error) {
	noteClone(ctx, fmt.Sprintf("no clone of %s yet: the factory clones it into %s", w.Repo, to.path))
	err := c.slots.TryClone(ctx, to.watch, w.Repo, to.path)
	if busy, ok := errors.AsType[*slots.CloneBusy](err); ok {
		return fixPlace{}, noCopy{what: fmt.Sprintf("no clone of %s yet: %s clones it into %s now", w.Repo, cmp.Or(busy.By, "another clone step"),
			to.path), clone: &to}
	}
	if err != nil {
		if ctx.Err() != nil {
			return fixPlace{}, fmt.Errorf("clone %s into %s: %w", w.Repo, to.path, ctx.Err())
		}
		return fixPlace{}, cloneFailed{repo: w.Repo, path: to.path, err: err}
	}
	place, err := c.fixPlaceOf(ctx, w)
	if nc, ok := errors.AsType[noCopy](err); ok && nc.clone != nil {
		return fixPlace{}, cloneFailed{repo: w.Repo, path: to.path,
			err: fmt.Errorf("the clone made at %s is not found as the clone of %s under clone_root %s", to.path, w.Repo, slots.CloneRoot(to.watch))}
	}
	return place, err
}

// cloneEnd ends PR work w's loop, whose claim could not clone its
// repository (f), needing you: the failure's end (fix.failed, the loop's
// attention raised on magnum's row, or kept in a manual repository, and an
// alert), its words naming the path and the clone's error. A CI fix whose
// turn never went out does not count (ciUnstarted).
func (e *Engine) cloneEnd(ctx context.Context, w registry.PRWork, f cloneFailed) {
	e.ciUnstarted(ctx, w)
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: f.Error()})
}

// cloneWhat is the clone PR work w's claim makes or waits for, in its
// words ("no clone of example/shop yet: the factory clones it into …");
// "" when it neither clones nor waits for a clone.
func (e *Engine) cloneWhat(w registry.PRWork) string {
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	run, wait := e.fixClaims[w.ID], e.fixWaits[w.ID]
	switch {
	case run != nil && !run.ended():
		if what := run.cloning.Load(); what != nil {
			return *what
		}
		if run.waitClone {
			return run.waitWhat
		}
	case wait != nil && wait.clone:
		return wait.what
	}
	return ""
}

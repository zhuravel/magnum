package factory

// A conflict with the base is work for a fix (the port of the engine's
// fix_merge.go side of prepareFix, requestBaseCheck and forMerge; spec
// 5.6). A fix asked on a PR whose last review of magnum's found nothing,
// but which conflicts with its base, starts for the merge alone: the ask
// fetches the base, bounded by fixRequestFetch (the second of the two
// fetches a request of the fix lane makes, U2), and looks in the
// repository's main clone; the answer says the fixer merges the base, and
// the queued fix keeps the conflict the request found (conflict.json in
// the PR work's folder, until its loop ends), which its loop carries
// (fixLoop.ForMerge). Below the floor the ask fetches nothing: the fix
// waits in line, and its step looks when it starts. Its step (fix_parent.go)
// looks again after the claim: a fetch that fails keeps the tip the
// request fetched, and a conflict that is gone by then ends the loop
// quietly. The other reviewers' items of such a PR come first
// (fix_others.go: S5 of T4c.1's brief, the engine's order, in which the
// conflict is asked for only when nothing else starts the job).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/textx"
)

// conflictAskFile holds, in a PR work's folder, the conflict a fix asked on
// a review that found nothing starts for (conflictAsk), until its loop
// ends.
const conflictAskFile = "conflict.json"

// conflictAsk is conflict.json: the PR's head the fix was asked at and the
// conflict of it with its base the request found (SHA "" when the request
// read nothing, below the floor: the step looks at its start).
type conflictAsk struct {
	Head     string           `json:"head"`
	Conflict fixwork.Conflict `json:"conflict"`
	At       time.Time        `json:"at"`
}

// conflictAskPath is conflict.json of PR work w.
func (e *Engine) conflictAskPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), conflictAskFile)
}

// queuedConflict is the conflict PR work w's loop's first cycle is asked
// for alone (ok false: none), at w's head.
func (e *Engine) queuedConflict(w registry.PRWork) (conflictAsk, bool) {
	if w.Cycle > 1 {
		return conflictAsk{}, false
	}
	b, err := os.ReadFile(e.conflictAskPath(w))
	if err != nil {
		return conflictAsk{}, false
	}
	var a conflictAsk
	if json.Unmarshal(b, &a) != nil || a.Head == "" || a.Conflict.Base == "" || !e.sameHead(w, a.Head, w.Head) {
		return conflictAsk{}, false
	}
	return a, true
}

// conflictQueued reports whether PR work w's queued first cycle is a fix
// asked for a conflict alone (queuedConflict).
func (e *Engine) conflictQueued(w registry.PRWork) bool {
	_, ok := e.queuedConflict(w)
	return ok
}

// dropConflictAsk removes PR work w's conflict asked for alone.
func (e *Engine) dropConflictAsk(w registry.PRWork) {
	if err := os.Remove(e.conflictAskPath(w)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.log.Warn("fix lane: drop a fix's conflict", "work", w.ID, "err", err)
	}
}

// writeConflictAsk records a's conflict for PR work w's queued fix.
func (e *Engine) writeConflictAsk(w registry.PRWork, a conflictAsk) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.conflictAskPath(w)), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.conflictAskPath(w), b, 0o600)
}

// noteConflictAsk records the conflict c that PR work w's fix, asked at
// fp's head, starts for alone, or drops one an earlier fix left (c nil: a
// fix of magnum's review).
func (e *Engine) noteConflictAsk(w registry.PRWork, fp FixPR, c *fixwork.Conflict) error {
	if c == nil {
		e.dropConflictAsk(w)
		return nil
	}
	return e.writeConflictAsk(w, conflictAsk{Head: fp.Head, Conflict: *c, At: e.now().UTC()})
}

// foundNothing is fixAskable's refusal of a fix whose last review of
// magnum's found nothing to fix, or (unreviewed) of a fix on a head magnum
// has not reviewed in a manual repository (fix_manual.go): fixQueue and the
// plan look at the other reviewers' items and whether the PR conflicts with
// its base, work for a fix alone (askNothing, askConflict).
type foundNothing struct {
	fp         FixPR
	w          registry.PRWork
	why        string
	unreviewed bool
}

func (f foundNothing) Error() string { return f.why }

// alone is why the fix's whole work is the other reviewers' items or the
// merge: the review that found nothing, or the head magnum has not
// reviewed.
func (f foundNothing) alone() alone {
	if f.unreviewed {
		return alone{on: textx.ShortSHA(f.fp.Head), unreviewed: true}
	}
	return alone{on: textx.ShortSHA(f.fp.Review.SHA)}
}

// askConflict is the ask's look at whether PR work w's head (fp, magnum's
// registry's) conflicts with its base, for a fix whose review found nothing
// and whose other reviewers wait for nothing (askNothing, fix_others.go:
// the engine's order): the conflict, when the fix starts for the merge
// alone; nil for none, or for nothing to look with (no merge git, no base
// name, no copies); else why the merge could not be checked. A watched
// repository with no clone yet (FixClone's noCopy of the clone) has nothing
// to look in, and only a fix's claim clones it (fix_clone.go): the fix
// starts for the base alone, as an ask below the floor does (askNothing's
// held ask), its claim clones, its step looks at the base then and the
// fixer merges it if the PR conflicts (P3-3 of manualclone's review), and
// unlooked says why in the answer (conflictWords). The look starts no loop
// on that: with no clone it checks nothing (lookClone), so lookAlone has no
// conflict.
func (e *Engine) askConflict(ctx context.Context, fp FixPR, w registry.PRWork) (c *fixwork.Conflict, unlooked string, err error) {
	if e.mergeGit() == nil || fp.BaseRef == "" || e.d.Copies == nil {
		return nil, "", nil
	}
	clone, err := e.d.Copies.FixClone(ctx, w)
	if nc, ok := errors.AsType[noCopy](err); ok && nc.clone != nil {
		return &fixwork.Conflict{Base: fp.BaseRef}, fmt.Sprintf("no clone of %s yet: the fix's claim clones it", w.Repo), nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("its merge with %s could not be checked: %w", fp.BaseRef, err)
	}
	looked, _, _, err := e.requestLook(ctx, clone, fp.BaseRef, fp.Head)
	switch {
	case err != nil:
		return nil, "", fmt.Errorf("its merge with %s could not be checked: %s", fp.BaseRef, textx.Clip(textx.FirstLine(err.Error()), 300))
	case looked.SHA == "":
		return nil, "", nil
	}
	return &looked, "", nil
}

// unlookedLow is why a fix asked below the GitHub floor looked at no base
// (conflictWords).
const unlookedLow = "the GitHub budget is low, so nothing was fetched now"

// conflictWords says what a fix for the merge alone does, in its answer
// (a: why the merge is its whole work): "the fixer merges master at c0c0c0c
// (2 conflicting files): magnum's review of a1b2c3d found nothing"; with no
// look at the base now, that it looks when it starts, and why not now
// (unlooked: no clone yet; "" below the floor, unlookedLow).
func conflictWords(c fixwork.Conflict, a alone, unlooked string) string {
	if c.SHA == "" {
		return fmt.Sprintf("the fixer merges %s if the PR conflicts with it when the fix starts (%s): %s", c.Base, cmp.Or(unlooked, unlookedLow),
			a.why())
	}
	return fmt.Sprintf("the fixer %s: %s", c.Words(), a.why())
}

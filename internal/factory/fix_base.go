package factory

// The fix lane's fetch of a PR's base and its check of a head's merge with
// the base's tip (DECISIONS "The merge of T4d.1 with T4c.1: one fetch of a
// PR's base, and the seams"; the port of the engine's fetchBase and of
// baseConflict's two halves, kept once for T4c.1's merge of the parent and
// T4d.1's look). fetchBaseTip fetches the base into the main clone a PR's
// fix works from and reads its tip there; mergeConflictsAt checks a head's
// merge with that tip (`git merge-tree`: no ref, index or work tree
// written). Off the loop they run in the merge's look at the base
// (baseConflict, a goParent step), the push of a fixer's handed merge
// (pushHanded, a goParent step, the fetch alone), the push of a merge held
// for your y (pushHeld, a goParent step, the fetch alone into the clone
// that holds it; fix_held_push.go) and the look's base check
// (lookFetchBase on goBackground, whose recorded tip a later tick checks
// with mergeConflictsAt); on the loop, in the two request handlers that may
// fetch (requestLook: the plan of a merge of the parent and the ask of a
// fix whose review found nothing), bounded by fixRequestFetch. They take no
// lock of their own: the daemon wires one *gitx.Client into Deps.Git and
// Deps.MergeGit, whose fetch holds a lock per clone (lockFetch), so the
// look's fetch and a step's fetch into the same clone run one at a time.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/textx"
)

// baseGit is the git of the fix lane's fetch of a PR's base and of its
// check of a head's merge with the base's tip (MergeGit and *gitx.Client
// have it).
type baseGit interface {
	FetchBranch(ctx context.Context, mainClone, base string) error
	RevParse(ctx context.Context, dir, ref string) (string, error)
	MergeConflicts(ctx context.Context, dir, head, base string) ([]string, error)
}

// fetchBase fetches base into clone, the main clone a PR's fix works from,
// within within (0: gitx's own bound); a fetch that ran out of it says so,
// naming the bound ("the fetch of master took over 30 seconds: …").
func fetchBase(ctx context.Context, git baseGit, clone, base string, within time.Duration) error {
	if within <= 0 {
		return git.FetchBranch(ctx, clone, base)
	}
	fctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	err := git.FetchBranch(fctx, clone, base)
	if err != nil && ctx.Err() == nil && errors.Is(fctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("the fetch of %s took over %s: %w", base, textx.DurationWords(within), err)
	}
	return err
}

// fetchBaseTip is fetchBase, then the tip of base it fetched
// (refs/remotes/origin/<base>) read in dir: the clone, or a checkout that
// shares its refs.
func fetchBaseTip(ctx context.Context, git baseGit, clone, dir, base string, within time.Duration) (string, error) {
	if err := fetchBase(ctx, git, clone, base, within); err != nil {
		return "", err
	}
	return git.RevParse(ctx, dir, "refs/remotes/origin/"+base)
}

// mergeConflictsAt is the conflict of merging tip, the tip of base, into
// head in dir: its paths, zero for a clean merge.
func mergeConflictsAt(ctx context.Context, git baseGit, dir, head, base, tip string) (fixwork.Conflict, error) {
	paths, err := git.MergeConflicts(ctx, dir, head, tip)
	if err != nil || len(paths) == 0 {
		return fixwork.Conflict{}, err
	}
	return fixwork.Conflict{Base: base, SHA: tip, Paths: paths}, nil
}

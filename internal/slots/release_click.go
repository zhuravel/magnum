package slots

// The strict guard of a release that a click in Slack asked for (DECISIONS
// "magnum takes two acts from a click in Slack"). A `magnum release` saves
// what the checkout holds and resets it; a click may only release a slot
// that has nothing to lose, so it refuses where the release would save.

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
)

// NotCleanError refuses a click's release of a slot, Why in plain words.
type NotCleanError struct{ Why string }

func (e NotCleanError) Error() string { return e.Why }

// GuardClean refuses pool slot slot, and saves nothing, when it holds
// anything a reset could take from somebody: a pin (the PR's too) or a
// hold, a person's agent or process in it or in its PR's workspace
// (GuardLive's), a PR of another repository, a HEAD magnum did not check
// out, commits on no remote, a git operation in progress, or any change of
// the tree, untracked files included. The local mise file magnum rendered
// and the pool's copy_files are its own and count for nothing.
func (m *Manager) GuardClean(ctx context.Context, slot store.Slot, pool config.Pool) error {
	sl, pr, err := m.guardStart(ctx, slot)
	if err != nil {
		return err
	}
	if pr.Pinned {
		return ErrHold{Reason: HoldPinned, Detail: "the PR of " + sl.Name + " is pinned"}
	}
	if err := m.guardLive(ctx, sl, pr.ID); err != nil {
		return err
	}
	if other, err := m.otherRepository(ctx, sl, pr); err != nil {
		return err
	} else if other {
		return NotCleanError{sl.Name + " is lent to work of another kind, not to a PR of its repository"}
	}
	if sl.Path == "" || !fsx.Exists(sl.Path) {
		return NotCleanError{"the checkout of " + sl.Name + " is not there"}
	}
	if err := m.cleanHead(ctx, sl); err != nil {
		return err
	}
	return m.cleanTree(ctx, sl, pool)
}

// cleanHead refuses a HEAD other than the one magnum checked out (or was
// switching to when something cut it), and, when it recorded none, commits
// that are on no remote.
func (m *Manager) cleanHead(ctx context.Context, sl store.Slot) error {
	head, err := m.git.RevParse(ctx, sl.Path, "HEAD")
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	pending, _, err := m.d.Store.GetKV(ctx, switchingKey(sl.ID))
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	switch want := store.Deref(sl.CheckedOutSHA); {
	case want != "" && (head == want || head == pending):
		return nil // magnum's own checkout, also of a head a force-push took off every ref
	case want != "":
		return NotCleanError{"the checkout of " + sl.Name + " is not at the commit magnum put it on"}
	}
	n, err := m.git.Unpushed(ctx, sl.Path)
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	if n > 0 {
		return NotCleanError{sl.Name + " has commits that are not pushed"}
	}
	return nil
}

// cleanTree refuses a tree with a git operation in progress or any change
// that is not magnum's own.
func (m *Manager) cleanTree(ctx context.Context, sl store.Slot, pool config.Pool) error {
	op, err := m.git.InProgress(ctx, sl.Path)
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	if op != "" {
		return NotCleanError{"a " + op + " is in progress in " + sl.Name}
	}
	ch, err := m.worktreeChanges(ctx, sl.Path)
	if err != nil {
		return err
	}
	ch.untracked = slices.DeleteFunc(withoutRenderedMiseLocal(sl.Path, ch.untracked), func(p string) bool { return copiedFile(pool, p) })
	if len(ch.paths(true)) > 0 {
		return NotCleanError{sl.Name + " has changes that are not committed (" + ch.describe(true) + ")"}
	}
	return nil
}

// copiedFile reports whether the untracked path p (a directory's ends in a
// slash) is one of pool's copy_files, or below one.
func copiedFile(pool config.Pool, p string) bool {
	p = path.Clean(p)
	return slices.ContainsFunc(pool.CopyFiles, func(f string) bool {
		f = path.Clean(f)
		return p == f || strings.HasPrefix(p, f+"/")
	})
}

// ReleaseKeptError ends a release that a click asked for, Why in plain
// words: the click is over, and the slot is held for its PR as it was.
type ReleaseKeptError struct{ Why string }

func (e ReleaseKeptError) Error() string { return "slots: release not done: " + e.Why }

// ClickStands is nil unless a click asked for slot's release and that must
// not go on: something changed since the click was taken, or the slot is
// not clean (GuardClean). The click then ends and the slot is held again (a
// ReleaseKeptError). A look that failed ends nothing. It looks until the
// release's reset is done: from there on nothing of the PR is left in the
// slot, and the release goes on.
func (m *Manager) ClickStands(ctx context.Context, slot store.Slot, pool config.Pool) error {
	c, ok, err := m.releaseClick(ctx, slot)
	if err != nil || !ok {
		return err
	}
	if err = m.d.Store.ReleaseClickStands(ctx, c); err == nil {
		err = m.GuardClean(ctx, slot, pool)
	}
	why := ClickRefusal(err)
	if why == "" {
		return err
	}
	if err := m.d.Store.EndReleaseClick(ctx, c, why); err != nil {
		return err
	}
	return ReleaseKeptError{why}
}

// releaseClick is the click whose release of slot has not reset it yet.
func (m *Manager) releaseClick(ctx context.Context, slot store.Slot) (store.Click, bool, error) {
	c, ok, err := m.d.Store.OpenReleaseClick(ctx, slot.ID)
	return c, ok && c.MovedTo == "", err
}

// resetReleased is the reset of a release. For one that a click asked for
// it looks once more right before, and records that the slot was reset.
func (m *Manager) resetReleased(ctx context.Context, sl store.Slot, pool config.Pool) error {
	c, clicked, err := m.releaseClick(ctx, sl)
	if err != nil {
		return err
	}
	if clicked {
		if err := m.ClickStands(ctx, sl, pool); err != nil {
			return err
		}
	}
	if err := m.resetToBase(ctx, sl, pool, "the release's reset to origin/"+pool.Base); err != nil || !clicked {
		return err
	}
	head, err := m.git.RevParse(ctx, sl.Path, "HEAD")
	if err != nil {
		return err
	}
	return m.d.Store.NoteClickMoved(ctx, c.Receipt, head)
}

// ClickRefusal is why err, of GuardClean, the store or a release, refuses a
// click's release, in plain words; "" for an error of another kind.
func ClickRefusal(err error) string {
	if over, ok := errors.AsType[store.OfferOverError](err); ok {
		return over.Why
	}
	if dirty, ok := errors.AsType[NotCleanError](err); ok {
		return dirty.Why
	}
	if kept, ok := errors.AsType[ReleaseKeptError](err); ok {
		return kept.Why
	}
	h, ok := AsHold(err)
	switch {
	case !ok:
		return ""
	case h.Reason == HoldForeignAgent:
		return "an agent magnum did not start is open in the slot"
	case h.Reason == HoldForegroundProcess:
		return "a program runs in the slot"
	case h.Reason == HoldPinned:
		return h.Detail
	}
	return "the slot is held (" + h.Reason + ")"
}

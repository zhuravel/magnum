package slots

import (
	"context"
	"path/filepath"

	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// EventLeftoverRemove is the kind of the begin, ok and fail events (their
// phase) of the removal of what an interrupted worktree add left at a
// slot's path (gitx.ClearInterruptedAdd), subject slot:<name>: the path,
// its size and its state, never its files. The factory's fix checkouts
// record theirs under it too.
const EventLeftoverRemove = "slot.leftover_remove"

// clearAddLeftover clears what an add of sl's worktree that was cut short
// left at its path, right before the step adds it again
// (gitx.ClearInterruptedAdd): only within the folder sl owns (addOwner),
// once no person's session, pane or process is in it (GuardLive, which
// also refuses a pinned or held slot), with EventLeftoverRemove events.
// Anything else at the path stays, and the step fails naming it. A dry run
// clears nothing.
func (m *Manager) clearAddLeftover(ctx context.Context, sl store.Slot) error {
	if m.d.DryRun {
		return nil
	}
	subject := "slot:" + sl.Name
	return m.git.ClearInterruptedAdd(ctx, sl.MainClone, sl.Path, gitx.LeftoverOptions{
		Within: addOwner(sl),
		Live:   func(ctx context.Context) error { return m.GuardLive(ctx, sl) },
		Event: func(phase, level, msg string) {
			m.phaseEvent(ctx, subject, level, EventLeftoverRemove, phase, msg)
		},
	})
}

// addOwner is the folder slot sl owns, below which its add's leftover may
// be removed: a per-PR worktree's <clone>__worktrees (PRWorktreePath), a
// pool slot's own path's folder (the path its pool's slot_path names, the
// slot's alone). "" for any other path: nothing is removed there.
func addOwner(sl store.Slot) string {
	switch {
	case sl.Kind == store.SlotKindPerPR && IsPRWorktree(sl.Path):
		return filepath.Dir(sl.Path)
	case sl.Kind == store.SlotKindPool && filepath.IsAbs(sl.Path):
		return filepath.Dir(sl.Path)
	}
	return ""
}

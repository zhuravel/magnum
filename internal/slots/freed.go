package slots

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/store"
)

// freedPrefix starts a FreedPath.
const freedPrefix = "freed:"

// FreedPath is the path a removed slot's row moves to when a new slot needs
// its path (takePath): "freed:<id>:<old path>". It keeps the old path
// readable (`magnum slots list --all`) and is unique, as slots.path must be,
// since it holds the row's id. It is no path magnum acts on, by its form: not
// absolute, so gitx refuses it as a worktree or a clone, and IsFreedPath lets
// every reader of the slots' paths skip it.
func FreedPath(id int64, path string) string {
	return freedPrefix + strconv.FormatInt(id, 10) + ":" + path
}

// IsFreedPath reports whether path is a FreedPath.
func IsFreedPath(path string) bool { return strings.HasPrefix(path, freedPrefix) }

// takePath makes path free for the row of slot name (id: that row's, 0 for a
// row not created yet) when another slot's row holds it. Only a removed row
// whose path holds nothing on disk (no file, directory or link: a directory
// there may be its leftover or a person's, and is never taken) gives it up:
// its path moves to FreedPath in one compare-and-set transition from
// removed, between a slot.path_free_begin and a slot.path_freed (or
// slot.path_free_failed) event of the new slot that name both slots. A row
// in any other state keeps it, lost and broken included: either may still
// hold its PR, its databases or a directory that its removal must see, so
// it is removed first. The refusal names that slot and its state and wraps
// store.ErrConflict.
func (m *Manager) takePath(ctx context.Context, name string, id int64, path string) error {
	other, err := m.d.Store.SlotByPath(ctx, path)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil
	case err != nil:
		return err
	case other.ID == id:
		return nil
	case other.State == store.SlotRemoved && !missing(path):
		return fmt.Errorf("path %s belongs to slot %s (%s), which is removed, but %s is still on disk: move it away: %w",
			path, other.Name, other.RepoFullName, path, store.ErrConflict)
	case other.State == store.SlotLost || other.State == store.SlotBroken:
		return fmt.Errorf("path %s belongs to slot %s (%s), which is %s: remove it (`magnum cleanup --slot '%s' --remove`), and the next try takes the path: %w",
			path, other.Name, other.RepoFullName, other.State, other.Name, store.ErrConflict)
	case other.State != store.SlotRemoved:
		return fmt.Errorf("path %s belongs to slot %s (%s), which is %s: %w", path, other.Name, other.RepoFullName, other.State, store.ErrConflict)
	}
	subject, freed := "slot:"+name, FreedPath(other.ID, path)
	m.event(ctx, subject, "info", "slot.path_free_begin",
		fmt.Sprintf("freeing %s for %s: removed slot %s (%s) still holds it", path, name, other.Name, other.RepoFullName))
	err = m.d.Store.TransitionSlot(ctx, other.ID, []string{store.SlotRemoved}, store.SlotRemoved, func(u *store.SlotUpdate) {
		u.Set("path", freed)
	})
	if err != nil {
		m.event(ctx, subject, "warn", "slot.path_free_failed",
			fmt.Sprintf("freeing %s of removed slot %s for %s: %v", path, other.Name, name, err))
		return fmt.Errorf("free %s of removed slot %s: %w", path, other.Name, err)
	}
	m.event(ctx, subject, "info", "slot.path_freed",
		fmt.Sprintf("removed slot %s's row moved off %s to %s; %s takes the path", other.Name, path, freed, name))
	return nil
}

// createOnTakenPath creates row after CreateSlot found its path held by a row
// of another name: takePath frees it, then CreateSlot runs once more.
func (m *Manager) createOnTakenPath(ctx context.Context, row store.Slot) (store.Slot, error) {
	if err := m.takePath(ctx, row.Name, 0, row.Path); err != nil {
		return store.Slot{}, err
	}
	sl, err := m.d.Store.CreateSlot(ctx, row)
	if errors.Is(err, store.ErrConflict) { // taken again meanwhile
		return store.Slot{}, fmt.Errorf("path %s belongs to another slot: %w", row.Path, err)
	}
	return sl, err
}

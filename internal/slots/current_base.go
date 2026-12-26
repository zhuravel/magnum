package slots

// A slot whose setup failed is tried again on its pool's base as it is now:
// the failure may have been the base's, which a later commit fixed. A resumed
// release and a repair fetch the base and, when it moved off the slot's
// checkout, set the slot up on it, through the guard and the save that a
// release's first reset has.

import (
	"context"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/steps"
	"github.com/zhuravel/magnum/internal/store"
)

// refetchBase fetches pool's base before a slot is tried again and reports
// whether it could. A failed fetch is logged and stops nothing: the try goes
// on with the base as it was fetched last.
func (m *Manager) refetchBase(ctx context.Context, sl store.Slot, pool config.Pool) bool {
	err := m.git.FetchBranch(ctx, sl.MainClone, pool.Base)
	if err != nil {
		m.logErr(ctx, err, "slots: fetch %s before %s is tried again: %v", pool.Base, sl.Name, err)
	}
	return err == nil
}

// offBase reports whether slot sl's checkout is at another commit than
// pool's base as fetched last; false when git lists no worktree there.
func (m *Manager) offBase(ctx context.Context, sl store.Slot, pool config.Pool) (bool, error) {
	w, ok, err := m.listedWorktree(ctx, sl)
	if err != nil || !ok {
		return false, err
	}
	base, err := m.git.RevParse(ctx, sl.MainClone, "origin/"+pool.Base)
	return err == nil && w.Head != base, err
}

// releaseOnNewBase has a resumed release (its steps' subject) start again
// from its fetch when the base moved since the release's reset: a new step
// generation, so a stop in it resumes as any release does. Guard runs again
// after the fetch; the steps save what they discard.
func (m *Manager) releaseOnNewBase(ctx context.Context, subject string, sl store.Slot, pool config.Pool) error {
	if done, err := steps.Done(ctx, m.d.Store, subject, "reset"); err != nil || !done {
		return err
	}
	if !m.refetchBase(ctx, sl, pool) {
		return ctx.Err()
	}
	if off, err := m.offBase(ctx, sl, pool); err != nil || !off {
		return err
	}
	if err := m.Guard(ctx, sl); err != nil { // what a person did while the fetch ran
		return err
	}
	m.event(ctx, subject, "info", "slot.base_moved", "origin/"+pool.Base+" moved since the release's reset: it runs again on the new base")
	return steps.ResetSubject(ctx, m.d.Store, subject)
}

// guardRepair fetches the base for a repair of sl and, when that moves the
// slot's checkout, runs Guard, while the slot still has its PR and the head
// magnum checked out.
func (m *Manager) guardRepair(ctx context.Context, sl store.Slot, pool config.Pool) error {
	if !m.refetchBase(ctx, sl, pool) && ctx.Err() != nil {
		return ctx.Err()
	}
	if off, err := m.offBase(ctx, sl, pool); err != nil || !off {
		return err
	}
	return m.Guard(ctx, sl)
}

// moveToBase puts the worktree a provisioning found in place at the base as
// fetched last, unless it is there, as a release's steps do: Guard, the
// abort of an operation left in progress, the reset, each saving first what
// it discards.
func (m *Manager) moveToBase(ctx context.Context, sl store.Slot, pool config.Pool) error {
	if off, err := m.offBase(ctx, sl, pool); err != nil || !off {
		return err
	}
	if err := m.Guard(ctx, sl); err != nil {
		return err
	}
	if err := m.abortInProgress(ctx, sl); err != nil {
		return err
	}
	return m.resetToBase(ctx, sl, pool, "the repair's reset to origin/"+pool.Base)
}

// resetToBase resets sl's placeholder branch to origin/<base>, tracked
// changes discarded once they are saved (discarding; what names the reset).
// As switchTo: the commit the reset moves HEAD to is written first, so the
// guard of a resumed release takes HEAD there as magnum's own reset when
// something fails before checked_out_sha is cleared.
func (m *Manager) resetToBase(ctx context.Context, sl store.Slot, pool config.Pool, what string) error {
	base, err := m.git.RevParse(ctx, sl.MainClone, "origin/"+pool.Base)
	if err != nil {
		return err
	}
	if err := m.d.Store.SetKV(ctx, switchingKey(sl.ID), base); err != nil {
		return err
	}
	if err := m.discarding(ctx, sl, what); err != nil {
		return err
	}
	if err := m.git.ResetPlaceholder(ctx, sl.Path, placeholder(sl), pool.Base); err != nil {
		return err
	}
	if err := m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("checked_out_sha", nil) }); err != nil {
		return err
	}
	return m.d.Store.DeleteKV(ctx, switchingKey(sl.ID))
}

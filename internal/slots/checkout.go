package slots

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/steps"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Claim hands a free pool slot to pr: store.FreeSlots (the slot that last
// held the PR first, then least recently used) and store.ClaimSlot for each
// candidate until one succeeds (PR → claiming, slot → claimed, open
// assignment with the pool's database names). A lost race moves on to the
// next slot; a PR that is not claimable is ErrConflict; no slot left is
// ErrNoFreeSlot. The slots with the ids not are left out. The returned row is
// the claimed slot.
func (m *Manager) Claim(ctx context.Context, pr store.PR, pool config.Pool, not ...int64) (store.Slot, error) {
	free, err := m.d.Store.FreeSlots(ctx, pool.Repo, pr.ID)
	if err != nil {
		return store.Slot{}, fmt.Errorf("slots: claim for PR #%d: %w", pr.Number, err)
	}
	free = slices.DeleteFunc(free, func(sl store.Slot) bool { return slices.Contains(not, sl.ID) })
	if m.d.DryRun {
		if len(free) == 0 {
			return store.Slot{}, fmt.Errorf("slots: claim for PR #%d: %w", pr.Number, ErrNoFreeSlot)
		}
		m.dryRun("claim %s for PR #%d", free[0].Name, pr.Number)
		return free[0], nil
	}
	for _, sl := range free {
		_, err := m.d.Store.ClaimSlot(ctx, pr.ID, sl.ID, pool.DBNames(SlotDBSlug(sl))...)
		if err == nil {
			return m.reload(ctx, sl)
		}
		if !errors.Is(err, store.ErrConflict) {
			return store.Slot{}, fmt.Errorf("slots: claim %s for PR #%d: %w", sl.Name, pr.Number, err)
		}
		cur, perr := m.d.Store.PRByID(ctx, pr.ID)
		if perr != nil {
			return store.Slot{}, fmt.Errorf("slots: claim for PR #%d: %w", pr.Number, perr)
		}
		if !slices.Contains(store.ClaimableStates, cur.State) {
			return store.Slot{}, fmt.Errorf("slots: claim for PR #%d in state %s: %w", pr.Number, cur.State, err)
		}
	}
	return store.Slot{}, fmt.Errorf("slots: claim for PR #%d in %s: %w", pr.Number, pool.Repo, ErrNoFreeSlot)
}

// Reserve hands a free pool slot to pr without touching the PR's state, for
// a human who wants the PR's checkout back (magnum open on a parked PR):
// like Claim but through store.AssignSlot (slot → claimed with pr_id, open
// assignment with the pool's database names). A claimed or held slot the PR
// already has is returned as is; no free slot left is ErrNoFreeSlot.
func (m *Manager) Reserve(ctx context.Context, pr store.PR, pool config.Pool) (store.Slot, error) {
	switch sl, err := m.d.Store.SlotByPR(ctx, pr.ID); {
	case err == nil && slices.Contains([]string{store.SlotClaimed, store.SlotHeld}, sl.State):
		return sl, nil
	case err != nil && !errors.Is(err, store.ErrNotFound):
		// A store failure is not "no slot": a second slot for the PR would
		// follow.
		return store.Slot{}, fmt.Errorf("slots: reserve for PR #%d: its slot: %w", pr.Number, err)
	}
	free, err := m.d.Store.FreeSlots(ctx, pool.Repo, pr.ID)
	if err != nil {
		return store.Slot{}, fmt.Errorf("slots: reserve for PR #%d: %w", pr.Number, err)
	}
	if m.d.DryRun {
		if len(free) == 0 {
			return store.Slot{}, fmt.Errorf("slots: reserve for PR #%d: %w", pr.Number, ErrNoFreeSlot)
		}
		m.dryRun("reserve %s for PR #%d", free[0].Name, pr.Number)
		return free[0], nil
	}
	for _, sl := range free {
		_, err := m.d.Store.AssignSlot(ctx, pr.ID, sl.ID, pool.DBNames(SlotDBSlug(sl))...)
		if err == nil {
			return m.reload(ctx, sl)
		}
		if !errors.Is(err, store.ErrConflict) {
			return store.Slot{}, fmt.Errorf("slots: reserve %s for PR #%d: %w", sl.Name, pr.Number, err)
		}
	}
	return store.Slot{}, fmt.Errorf("slots: reserve for PR #%d in %s: %w", pr.Number, pool.Repo, ErrNoFreeSlot)
}

// Checkout puts pr's head into a claimed or held slot that belongs to pr.
// Steps (subject "slot:<name>:pr:<N>:<sha7>", a new generation on every
// call; each step is idempotent): fetch (refs/pull/N/head →
// refs/magnum/pr/N, plus origin/<base> for pool slots; when the fetched head
// differs from targetSHA the fetched head is used and a slot.head_moved event
// is written), guard, switch (detached at refs/magnum/pr/N, discarding
// tracked changes the guard took for magnum's residue once they are saved
// and a slot.discarded event names them and the save (noteDiscard); the
// target commit is written to the kv store first and
// checked_out_sha right after, so a retry after a failure in a later step
// recognizes HEAD as magnum's own switch, not a human's commit), and for
// pool slots render_mise, deps (pool.post_checkout
// through mise exec, 30m, when the hash of the LockFiles and the commands
// differs from lock_sha) and schema (dirty_schema = 1 when the PR changes
// pool.schema_paths since its merge base with origin/<base>), for per-PR
// slots render_mise alone (PreparePerPR, as at the worktree's creation: the
// main clone's local mise file with the [[repo]] strip_env and env as the
// daemon has them now, its copy_files); finally verify
// (HEAD == fetched head → checked_out_sha, last_used_at). The slot state is
// left as it was: moving claimed → busy after the prompt is acked is the
// engine's job. Read the slot again for the sha actually checked out.
// pool is ignored for per-PR slots.
func (m *Manager) Checkout(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool, targetSHA string) error {
	return m.checkout(ctx, slot, pr, pool, targetSHA, "")
}

// CheckoutFetched is Checkout of the head Fetch brought into the slot's
// main clone (fetched), without fetching again: its fetch step only checks
// that refs/magnum/pr/N still holds that commit, and fails when a fetch
// since moved it (the caller read fetched, not the newer head).
func (m *Manager) CheckoutFetched(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool, targetSHA, fetched string) error {
	if fetched == "" {
		return fmt.Errorf("slots: checkout PR #%d: no fetched head", pr.Number)
	}
	return m.checkout(ctx, slot, pr, pool, targetSHA, fetched)
}

// Fetch is Checkout's fetch alone, for a caller that reads the head before
// it checks it out (the engine compares the project config a running agent
// reloads, before the checkout moves under it) and then checks it out with
// CheckoutFetched: refs/pull/N/head → refs/magnum/pr/N in the slot's main
// clone, plus origin/<base> for a pool slot. It returns the commit fetched,
// which may be newer than the radar's head. The slot must belong to pr;
// its state does not matter, as nothing in its work tree changes. pool is
// ignored for per-PR slots.
func (m *Manager) Fetch(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool) (string, error) {
	if m.d.DryRun {
		m.dryRun("fetch PR #%d into %s", pr.Number, slot.MainClone)
		return "", fmt.Errorf("slots: fetch PR #%d: a dry run fetches nothing", pr.Number)
	}
	sl, err := m.reload(ctx, slot)
	if err != nil {
		return "", err
	}
	if sl.PRID == nil || *sl.PRID != pr.ID {
		return "", fmt.Errorf("slots: fetch PR #%d: slot %s is not assigned to it: %w", pr.Number, sl.Name, store.ErrConflict)
	}
	return m.fetchHead(ctx, sl, pr, pool)
}

// fetchHead fetches pr's head into sl's main clone (and a pool slot's base
// branch) and returns the commit fetched.
func (m *Manager) fetchHead(ctx context.Context, sl store.Slot, pr store.PR, pool config.Pool) (string, error) {
	sha, err := m.git.FetchPR(ctx, sl.MainClone, pr.Number)
	if err != nil {
		return "", err
	}
	if sl.Kind == store.SlotKindPool {
		if err := m.git.FetchBranch(ctx, sl.MainClone, pool.Base); err != nil {
			return "", err
		}
	}
	return sha, nil
}

// checkout is Checkout, or CheckoutFetched with fetched set.
func (m *Manager) checkout(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool, targetSHA, fetched string) error {
	if len(targetSHA) < 7 {
		return fmt.Errorf("slots: checkout PR #%d: invalid target sha %q", pr.Number, targetSHA)
	}
	if m.d.DryRun {
		m.dryRun("check out PR #%d at %s in %s", pr.Number, textx.ShortSHA(targetSHA), slot.Name)
		return nil
	}
	sl, err := m.reload(ctx, slot)
	if err != nil {
		return err
	}
	if sl.PRID == nil || *sl.PRID != pr.ID {
		return fmt.Errorf("slots: checkout PR #%d: slot %s is not assigned to it: %w", pr.Number, sl.Name, store.ErrConflict)
	}
	if !slices.Contains([]string{store.SlotClaimed, store.SlotHeld}, sl.State) {
		return fmt.Errorf("slots: checkout PR #%d: slot %s is %s: %w", pr.Number, sl.Name, sl.State, store.ErrConflict)
	}
	subject := fmt.Sprintf("slot:%s:pr:%d:%s", sl.Name, pr.Number, textx.ShortSHA(targetSHA))
	if err := steps.ResetSubject(ctx, m.d.Store, subject); err != nil {
		return err
	}
	err = m.checkoutSteps(ctx, subject, sl, pr, pool, targetSHA, fetched)
	if err != nil {
		m.setLastError(ctx, sl.ID, err)
	}
	return err
}

// checkoutSteps runs Checkout's steps; fetched, when set, is the head Fetch
// brought, which the fetch step checks instead of fetching.
func (m *Manager) checkoutSteps(ctx context.Context, subject string, sl store.Slot, pr store.PR, pool config.Pool, target, fetched string) error {
	isPool := sl.Kind == store.SlotKindPool
	sha := ""
	var tools, own map[string]string // the pool's versions, and those render_mise rendered for this PR
	if err := m.step(ctx, subject, "fetch", func(ctx context.Context) error {
		var err error
		if fetched == "" {
			if sha, err = m.fetchHead(ctx, sl, pr, pool); err != nil {
				return err
			}
		} else {
			if sha, err = m.git.RevParse(ctx, sl.MainClone, gitx.PRRef(pr.Number)); err != nil {
				return err
			}
			if sha != fetched {
				return fmt.Errorf("slots: PR #%d: %s moved from %s to %s since the fetch", pr.Number, gitx.PRRef(pr.Number),
					textx.ShortSHA(fetched), textx.ShortSHA(sha))
			}
		}
		if sha != target {
			m.event(ctx, subject, "warn", "slot.head_moved",
				fmt.Sprintf("PR #%d head moved: wanted %s, fetched %s; checking out %s", pr.Number, textx.ShortSHA(target), textx.ShortSHA(sha), textx.ShortSHA(sha)))
		}
		return nil
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "guard", func(ctx context.Context) error {
		return m.Guard(ctx, sl)
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "switch", func(ctx context.Context) error {
		if err := m.discarding(ctx, sl, fmt.Sprintf("the switch to PR #%d's head %s", pr.Number, textx.ShortSHA(sha))); err != nil {
			return err
		}
		return m.switchTo(ctx, sl, gitx.PRRef(pr.Number), sha)
	}); err != nil {
		return err
	}
	if isPool {
		if err := m.step(ctx, subject, "render_mise", func(ctx context.Context) (err error) {
			tools, own, err = m.renderHead(ctx, sl, pr, pool, sha)
			return err
		}); err != nil {
			return err
		}
		if err := m.step(ctx, subject, "deps", func(ctx context.Context) error {
			err := m.deps(ctx, sl, pool, own)
			if err == nil || ctx.Err() != nil || maps.Equal(own, tools) {
				return err
			}
			// The versions the PR pins do not set up: it is reviewed on the pool's rather than not at all.
			m.event(ctx, "slot:"+sl.Name, "warn", "slot.tool_pin", fmt.Sprintf("PR #%d: its pinned tool versions do not set up in %s, which goes back to the pool's: %s", pr.Number, sl.Name, trialCause(err)))
			if err := m.renderMiseFile(ctx, sl, pool, tools); err != nil {
				return err
			}
			return m.deps(ctx, sl, pool, tools)
		}); err != nil {
			return err
		}
		if err := m.step(ctx, subject, "schema", func(ctx context.Context) error {
			return m.markSchema(ctx, sl, pool)
		}); err != nil {
			return err
		}
	} else if err := m.step(ctx, subject, "render_mise", func(ctx context.Context) error {
		// What the worktree's creation rendered, with the strip and env
		// rules of the [[repo]] block as the daemon has it now. A wt.toml
		// that cannot be planned concerns the hooks only (planPerPR fills
		// the env, strip and copy lists first).
		plan, _ := m.planPerPR(sl, pr.Number, store.Deref(pr.BaseRef))
		return m.PreparePerPR(ctx, sl, plan)
	}); err != nil {
		return err
	}
	return m.step(ctx, subject, "verify", func(ctx context.Context) error {
		head, err := m.git.RevParse(ctx, sl.Path, "HEAD")
		if err != nil {
			return err
		}
		if head != sha {
			return fmt.Errorf("%w: %s HEAD is %s, want %s", ErrVerify, sl.Name, textx.ShortSHA(head), textx.ShortSHA(sha))
		}
		if err := m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) {
			u.Set("checked_out_sha", sha)
			u.Set("last_used_at", m.now())
			u.Set("last_error", nil)
		}); err != nil {
			return err
		}
		// The assignment records the head the PR's code is at in this slot.
		a, err := m.d.Store.OpenAssignmentBySlot(ctx, sl.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("slots: the assignment of %s: %w", sl.Name, err)
		case a.PRID == pr.ID && store.Deref(a.HeadSHA) != sha:
			return m.d.Store.UpdateAssignmentHead(ctx, a.ID, sha)
		}
		return nil
	})
}

// discarding saves and records the tracked changes a switch or reset with
// --discard-changes, or an abort, is about to drop (noteDiscard; what names
// the step); untracked files stay, and the save names them. A failure to
// list or save them fails the step, which then drops nothing: a failure to
// list them was logged, and the step dropped them unsaved.
func (m *Manager) discarding(ctx context.Context, sl store.Slot, what string) error {
	_, err := m.noteDiscard(ctx, sl, false, what)
	return err
}

// switchTo detaches the slot at ref, whose commit is sha, and records the
// resulting HEAD as checked_out_sha. sha is written to the kv store before
// the switch (switchingKey) so that Guard, after a crash between the switch
// and the record, takes HEAD == sha as magnum's own switch.
func (m *Manager) switchTo(ctx context.Context, sl store.Slot, ref, sha string) error {
	if err := m.d.Store.SetKV(ctx, switchingKey(sl.ID), sha); err != nil {
		return err
	}
	if err := m.git.SwitchDetach(ctx, sl.Path, ref); err != nil {
		return err
	}
	head, err := m.git.RevParse(ctx, sl.Path, "HEAD")
	if err != nil {
		return err
	}
	return m.recordSwitch(ctx, sl, head)
}

// Resync puts a slot back in order after a run that committed in it (the fix
// job's fixer): it switches the slot, detached, to sha and records sha as
// checked_out_sha, so Guard sees no head drift and the next round's checkout
// starts clean. sha is the head the job settled on, a commit id: the one the
// fixer pushed, or the head the review ran on when nothing was pushed, in
// which case the fixer's local commits are left behind (the reflog keeps
// them). It runs the steps guard, fetch, abort_in_progress and switch under
// the subject "slot:<name>:resync:<sha7>", a new generation on every call,
// and ends with a slot.resync event:
//   - guard is guardDiscard, not Guard: the slot is refused (ErrHold) when it
//     is pinned or held, when a person's agent or process is in it, or when
//     someone typed into the PR's magnum panes since its checkout and the
//     tree has tracked changes (held as dirty_worktree), because the switch
//     drops those changes; Guard's head check would persist the very drift
//     Resync repairs as the slot's hold;
//   - fetch looks sha up in the slot and fetches the commit by id into the
//     main clone only when the slot lacks it (a head pushed from another
//     clone);
//   - abort_in_progress ends a merge, rebase, cherry-pick or revert left in
//     progress (the fixer's base merge, fix-sync's replay), which git would
//     refuse the switch over (abortInProgress);
//   - switch saves and notes the tracked changes it drops (noteDiscard: a
//     save in the PR's folder and a slot.discarded event that names it) and
//     records the resulting HEAD as checked_out_sha through the pending-switch
//     key, as a checkout does. A HEAD that already is sha with no tracked
//     changes is only recorded, with no switch.
//
// Resync can run again after any failure, and again for the same sha.
func (m *Manager) Resync(ctx context.Context, slot store.Slot, sha string) error {
	if !isCommitID(sha) {
		return fmt.Errorf("slots: resync %s: %q is not a commit id", slot.Name, sha)
	}
	if m.d.DryRun {
		m.dryRun("resync %s to %s", slot.Name, textx.ShortSHA(sha))
		return nil
	}
	sl, err := m.reload(ctx, slot)
	if err != nil {
		return err
	}
	subject := fmt.Sprintf("slot:%s:resync:%s", sl.Name, textx.ShortSHA(sha))
	if err := steps.ResetSubject(ctx, m.d.Store, subject); err != nil {
		return err
	}
	var full, was string
	if err := m.step(ctx, subject, "guard", func(ctx context.Context) error {
		return m.guardDiscard(ctx, sl)
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "fetch", func(ctx context.Context) error {
		var err error
		if full, err = m.git.RevParse(ctx, sl.Path, sha); errors.Is(err, gitx.ErrNoSuchRef) {
			if err = m.git.FetchCommit(ctx, sl.MainClone, sha, 0); err != nil {
				return err
			}
			full, err = m.git.RevParse(ctx, sl.Path, sha)
		}
		return err
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "abort_in_progress", func(ctx context.Context) error {
		return m.abortInProgress(ctx, sl)
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "switch", func(ctx context.Context) error {
		var err error
		if was, err = m.git.RevParse(ctx, sl.Path, "HEAD"); err != nil {
			return err
		}
		dropped, err := m.noteDiscard(ctx, sl, false, "the resync to "+textx.ShortSHA(full))
		if err != nil {
			return err
		}
		if was == full && !dropped {
			return m.recordSwitch(ctx, sl, full)
		}
		return m.switchTo(ctx, sl, full, full)
	}); err != nil {
		return err
	}
	m.event(ctx, "slot:"+sl.Name, "info", "slot.resync",
		fmt.Sprintf("%s resynced to %s (HEAD was %s)", sl.Name, textx.ShortSHA(full), textx.ShortSHA(was)))
	return nil
}

// abortInProgress is a step of a resync and of a release, after their
// guard and before their switch: an operation left in progress in the slot
// makes git refuse every switch ("cannot switch branch while merging", or
// rebasing, cherry-picking, reverting), so it is aborted first (`git <op>
// --abort`, gitx.AbortOperation), with a slot.aborted event that names it.
// A fixer stopped in the middle of the fix skill's base merge (a timeout,
// `magnum abort`, a crash) leaves a merge; `magnum fix-sync` whose replay
// could not be undone, or that was killed mid-replay (its exit 3), leaves
// a rebase. Its guard is InProgress: a slot in nothing is left alone, and
// a resumed step finds nothing once its abort took. The tracked changes
// the abort drops are saved and get their slot.discarded event first
// (discarding; a save that fails fails the step), as a
// switch's do; the switch then drops what else the tree holds, as it
// always does. The step runs only where the caller's guard let the slot
// go: never over a person's changes.
func (m *Manager) abortInProgress(ctx context.Context, sl store.Slot) error {
	op, err := m.git.InProgress(ctx, sl.Path)
	if err != nil || op == "" {
		return err
	}
	if err := m.discarding(ctx, sl, "the abort of the "+op+" left in progress"); err != nil {
		return err
	}
	if err := m.git.AbortOperation(ctx, sl.Path, op); err != nil {
		return err
	}
	m.event(ctx, "slot:"+sl.Name, "info", "slot.aborted", fmt.Sprintf("%s: aborted a %s left in progress before the switch", sl.Name, op))
	return nil
}

// isCommitID reports whether s can be a commit id or its abbreviation: 7 to
// 64 lowercase hex digits, so a branch name or an option never reaches git.
func isCommitID(s string) bool {
	return len(s) >= 7 && len(s) <= 64 && strings.Trim(s, "0123456789abcdef") == ""
}

// deps reruns pool.post_checkout when the hash of the checkout's LockFiles
// and the commands, and of tools, the versions its render_mise rendered
// (postCheckoutLock), differs from lock_sha. That record goes before they
// run: commands that fail half way, on the version a pull request pins for
// one, leave a checkout that the recorded hash no longer describes, and the
// way back to the pool's versions would find that hash and install nothing.
// Packages that link out of the checkout rerun them too (postCheckout).
func (m *Manager) deps(ctx context.Context, slot store.Slot, pool config.Pool, tools map[string]string) error {
	sl, err := m.reload(ctx, slot)
	if err != nil {
		return err
	}
	lock, err := m.postCheckoutLock(ctx, sl.Path, pool, tools)
	if err != nil {
		return err
	}
	if sl.LockSHA != nil && *sl.LockSHA == lock {
		if stray, _ := strayPackages(sl.Path, pool); len(stray) == 0 {
			return nil
		}
	}
	if sl.LockSHA != nil {
		if err := m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("lock_sha", nil) }); err != nil {
			return err
		}
	}
	if err := m.postCheckout(ctx, sl, pool, nil, "deps", SlotLog(sl.Name), DepsTimeout); err != nil {
		return err
	}
	return m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("lock_sha", lock) })
}

// shellJoins splits a command line into the commands it joins; the & of a
// redirection (2>&1, &>file: shellRedirects) joins none.
var (
	shellJoins     = regexp.MustCompile(`[&;|\n]+`)
	shellRedirects = strings.NewReplacer(">&", ">", "&>", ">")
)

// InstallGems runs those of pool.post_checkout's commands that install gems
// in slot, for the lockfile of the tree it holds now, which no checkout step
// put there (the tip of a staging branch, for the staging resolver). Bundler
// only adds: the gems of the slot's own commit stay, so lock_sha still holds.
// The other commands do not run, since one may replace a directory of the
// checkout (node_modules) that its next user counts on. It refuses the
// lockfiles deps refuses (lockHash).
func (m *Manager) InstallGems(ctx context.Context, slot store.Slot, pool config.Pool) error {
	commands := GemCommands(pool)
	if slot.Kind != store.SlotKindPool || len(commands) == 0 {
		return nil
	}
	if m.d.DryRun {
		m.dryRun("install the gems of %s's checkout", slot.Name)
		return nil
	}
	if _, err := lockHash(slot.Path, commands); err != nil {
		return err
	}
	return m.runScripts(ctx, slot, pool.SlotEnv(slot.Name), commands, "gems", SlotLog(slot.Name), DepsTimeout)
}

// GemCommands are pool's post_checkout commands that InstallGems runs: the
// lines that hold nothing but `bundle check` and `bundle install`. A line
// that also runs another installer is left out whole.
func GemCommands(pool config.Pool) []string {
	return slices.DeleteFunc(slices.Clone(pool.PostCheckout), func(line string) bool {
		return slices.ContainsFunc(shellJoins.Split(shellRedirects.Replace(line), -1), func(c string) bool {
			f := strings.Fields(c)
			return len(f) < 2 || f[0] != "bundle" || (f[1] != "check" && f[1] != "install")
		})
	})
}

// markSchema sets dirty_schema when HEAD changes pool.schema_paths relative to
// its merge base with origin/<base> (unrelated histories count as dirty). It
// never clears the flag: the release does. Whether a round reloads the
// databases is CheckSchema's call (LazySchema), not this flag's.
func (m *Manager) markSchema(ctx context.Context, sl store.Slot, pool config.Pool) error {
	if len(pool.SchemaPaths) == 0 {
		return nil
	}
	dirty := false
	base, err := m.git.MergeBase(ctx, sl.Path, "origin/"+pool.Base, "HEAD")
	switch {
	case errors.Is(err, gitx.ErrNoMergeBase):
		dirty = true
	case err != nil:
		return err
	default:
		changed, err := m.git.ChangedPaths(ctx, sl.Path, base, "HEAD", pool.SchemaPaths...)
		if err != nil {
			return err
		}
		dirty = len(changed) > 0
	}
	if !dirty {
		return nil
	}
	return m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("dirty_schema", true) })
}

// Release hands a claimed or held pool slot back to the pool. Steps (subject
// "slot:<name>:release"): guard (Guard: pins, holds, a human's agent or
// process, HEAD drift, tracked changes a human made), then the slot moves to
// releasing, fetch_base, abort_in_progress (a merge, rebase, cherry-pick or
// revert left in progress, which git would refuse the reset over, is
// aborted after a save and a slot.discarded event for the tracked changes
// it drops, with a slot.aborted event: abortInProgress), reset (placeholder
// branch → origin/<base>, tracked changes discarded after a save and a
// slot.discarded event: noteDiscard,
// checked_out_sha cleared;
// origin/<base>'s commit is written to the kv store first, as Checkout's
// switch does, so a release interrupted after the reset is no head drift),
// delete_ref (refs/magnum/pr/N, kept for a row of another repository:
// otherRepository), render_mise, deps, schema_check
// (resetSchema: a LazySchema pool keeps the databases unless
// MAX(schema_migrations.version) of the development database differs from
// the version of the schema recorded for them; otherwise when dirty_schema
// is set or that version differs from db/schema.rb at HEAD: the slot moves
// to dirty_schema and pool.reset_db runs through mise exec, 30m; a second
// failure in a row moves the slot to broken, with its PR released unless
// it is pinned, and returns ErrBroken, as does a slot whose readiness
// reset_db failed in BreakAfterResetFailures rounds in a row) and
// mark_free (store.ReleaseSlot: free, pr_id cleared, assignment closed with
// reason). A releasing or dirty_schema slot resumes after its last completed
// step (render_mise and deps run again whatever they did: stepAgain), after
// Guard ran again: whatever a human did since the last attempt refuses the
// release before its next destructive step. One past its reset starts again
// at the fetch when origin/<base> moved since (releaseOnNewBase): what failed
// may be fixed there. Per-PR slots are removed instead (RemovePRWorktree
// semantics).
func (m *Manager) Release(ctx context.Context, slot store.Slot, pool config.Pool, reason string) error {
	if m.d.DryRun {
		m.dryRun("release %s (%s)", slot.Name, reason)
		return nil
	}
	sl, err := m.reload(ctx, slot)
	if err != nil {
		return err
	}
	if sl.Kind == store.SlotKindPerPR {
		return m.removePR(ctx, sl, false, reason)
	}
	subject := "slot:" + sl.Name + ":release"
	switch {
	case slices.Contains([]string{store.SlotClaimed, store.SlotHeld}, sl.State):
		if err := steps.ResetSubject(ctx, m.d.Store, subject); err != nil {
			return err
		}
		if err := m.step(ctx, subject, "guard", func(ctx context.Context) error {
			return m.Guard(ctx, sl)
		}); err != nil {
			return err
		}
		if err := m.d.Store.TransitionSlot(ctx, sl.ID, []string{store.SlotClaimed, store.SlotHeld}, store.SlotReleasing, nil); err != nil {
			return fmt.Errorf("slots: release %s: %w", sl.Name, err)
		}
	case slices.Contains([]string{store.SlotReleasing, store.SlotDirtySchema}, sl.State):
		if err := m.Guard(ctx, sl); err != nil {
			return err
		}
		if err := m.releaseOnNewBase(ctx, subject, sl, pool); err != nil {
			return err
		}
	default:
		return fmt.Errorf("slots: release %s in state %s: %w", sl.Name, sl.State, store.ErrConflict)
	}
	err = m.releaseSteps(ctx, subject, sl, pool, reason)
	if err != nil && !errors.Is(err, ErrBroken) {
		m.setLastError(ctx, sl.ID, err)
	}
	return err
}

// releaseSteps are the release's steps after its guard, from releasing (or
// dirty_schema) to free. abort_in_progress ends an operation left in
// progress, which would make git refuse the reset (abortInProgress).
// delete_ref deletes its PR's refs/magnum/pr/N.
func (m *Manager) releaseSteps(ctx context.Context, subject string, sl store.Slot, pool config.Pool, reason string) error {
	if err := m.step(ctx, subject, "fetch_base", func(ctx context.Context) error {
		return m.git.FetchBranch(ctx, sl.MainClone, pool.Base)
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "abort_in_progress", func(ctx context.Context) error {
		return m.abortInProgress(ctx, sl)
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "reset", func(ctx context.Context) error {
		return m.resetToBase(ctx, sl, pool, "the release's reset to origin/"+pool.Base)
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "delete_ref", func(ctx context.Context) error {
		pr, ok, err := m.slotPR(ctx, sl)
		if err != nil || !ok || pr.Number <= 0 {
			return err
		}
		if other, err := m.otherRepository(ctx, sl, pr); err != nil || other {
			return err
		}
		return m.git.UpdateRefDelete(ctx, sl.MainClone, gitx.PRRef(pr.Number))
	}); err != nil {
		return err
	}
	// Both run again in a resumed release, whatever its steps say: the pool's
	// config or versions may have changed since, which is what stops a
	// release that fails on them. deps then runs only what that changed.
	var tools map[string]string
	if err := m.stepAgain(ctx, subject, "render_mise", func(ctx context.Context) (err error) {
		tools, err = m.renderMise(ctx, sl, pool)
		return err
	}); err != nil {
		return err
	}
	if err := m.stepAgain(ctx, subject, "deps", func(ctx context.Context) error {
		return m.deps(ctx, sl, pool, tools)
	}); err != nil {
		return err
	}
	if err := m.step(ctx, subject, "schema_check", func(ctx context.Context) error {
		return m.resetSchema(ctx, sl, pool)
	}); err != nil {
		return err
	}
	return m.step(ctx, subject, "mark_free", func(ctx context.Context) error {
		if err := m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("last_error", nil) }); err != nil {
			return err
		}
		return m.d.Store.ReleaseSlot(ctx, sl.ID, []string{store.SlotReleasing, store.SlotDirtySchema}, store.SlotFree, reason)
	})
}

// otherRepository reports whether pr is a row of another repository than
// the slot's: refs/magnum/pr/N in the slot's main clone is PR #N of the
// slot's own repository, and a row of another one lent the slot (a factory
// task's owner row, factory/<name>, numbered by its task) has no ref there,
// so the release leaves that ref to the review it belongs to. A repository
// row that is gone counts as the slot's, as before.
func (m *Manager) otherRepository(ctx context.Context, sl store.Slot, pr store.PR) (bool, error) {
	repo, err := m.d.Store.RepoByID(ctx, pr.RepoID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("slots: repository of PR #%d: %w", pr.Number, err)
	}
	return !strings.EqualFold(repo.FullName(), sl.RepoFullName), nil
}

// resetSchema is the release's schema step. A LazySchema pool keeps the
// slot's databases, whatever schema they carry, unless the development
// database drifted from the recorded schema (keptSchemaDrifted): the next
// round reloads them only when its checkout needs another (CheckSchema).
// Otherwise, and on a drift, it reloads them with the base schema when the
// PR touched the schema or the dev database is not at db/schema.rb's
// version, and records the base schema as theirs. A first reload that MySQL
// refused with 3730 (ForeignKeyDropRefused) recreates the slot's databases
// before the second (RecreateDatabases). Two failed reloads in a
// row move the slot to broken (store.BreakSlot), its error naming 3730 when
// the databases were recreated in between: an unpinned slot lets its
// PR go, so the PR's next round takes another slot instead of waiting for a
// repair, and a slot pinned meanwhile keeps it. So does a slot whose
// readiness reset_db failed in BreakAfterResetFailures rounds in a row
// (ResetFailed), before anything else and without a reload: its last error
// names the last failure's cause. Two failed reloads while a service of the
// machine the pool needs is down (Deps.ServiceDown) break nothing: the slot
// stays dirty_schema with its PR, a slot.schema_reset_waits event names the
// service, and the release's error says it waits for it.
func (m *Manager) resetSchema(ctx context.Context, slot store.Slot, pool config.Pool) error {
	sl, err := m.reload(ctx, slot)
	if err != nil {
		return err
	}
	if f, ok, err := m.resetFailuresOf(ctx, sl); err != nil {
		return err
	} else if ok && f.Rounds >= BreakAfterResetFailures {
		from := []string{store.SlotReleasing, store.SlotDirtySchema}
		return m.breakSchema(ctx, sl, from,
			fmt.Errorf("%w: %s schema reset failed in %s: %s", ErrBroken, sl.Name, roundsWord(f.Rounds), f.Cause))
	}
	need := sl.DirtySchema
	why := "dirty_schema"
	if LazySchema(pool) {
		if why, err = m.keptSchemaDrifted(ctx, sl, pool); err != nil {
			return err
		}
		if why == "" {
			return m.keepSchema(ctx, sl)
		}
		need = true
	}
	if !need && m.d.MySQL != nil {
		want, ok, err := schemaVersion(sl.Path)
		if err != nil {
			return err
		}
		if db := devDatabase(pool, SlotDBSlug(sl)); ok && db != "" {
			have, err := m.d.MySQL.SchemaMigrationsMax(ctx, db)
			switch {
			case errors.Is(err, mysqlx.ErrNotFound):
				need, why = true, db+" has no schema_migrations"
			case err != nil:
				return fmt.Errorf("slots: schema version of %s: %w", db, err)
			case have != want:
				need, why = true, fmt.Sprintf("%s is at %q, %s says %q", db, have, SchemaFile, want)
			}
		}
	}
	if !need {
		return nil
	}
	if len(pool.ResetDB) == 0 {
		return m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("dirty_schema", false) })
	}
	if sl.State != store.SlotDirtySchema {
		// The databases' schema is unknown until the reload succeeds.
		if err := m.d.Store.TransitionSlot(ctx, sl.ID, []string{store.SlotReleasing}, store.SlotDirtySchema,
			func(u *store.SlotUpdate) { setSchema(u, SchemaCheck{}) }); err != nil {
			return fmt.Errorf("slots: release %s: %w", sl.Name, err)
		}
	}
	m.event(ctx, "slot:"+sl.Name+":release", "info", "slot.schema_reset", "reloading schema: "+why)
	var runErr, recreateErr error
	fk := false
	for attempt := 1; attempt <= 2; attempt++ {
		if attempt == 2 { // the first failed (runErr), else it returned
			fk, recreateErr = m.recreateAfter3730(ctx, sl, pool, runErr.Error())
		}
		runErr = m.runScripts(ctx, sl, pool.SlotEnv(sl.Name), pool.ResetDB, "reset_db", SlotLog(sl.Name), ResetDBTimeout)
		if runErr == nil {
			base := m.loadedSchema(ctx, sl, pool)
			if err := m.clearResetFailures(ctx, sl.ID); err != nil {
				return err
			}
			return m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) {
				u.Set("dirty_schema", false)
				setSchema(u, base)
			})
		}
		if ctx.Err() != nil {
			return runErr
		}
	}
	if fk {
		runErr = after3730(runErr, recreateErr)
	}
	if down := m.ServiceDown(ctx, pool); down != "" { // the machine's, not the slot's: it waits for the service
		m.event(ctx, "slot:"+sl.Name+":release", "warn", "slot.schema_reset_waits", fmt.Sprintf(
			"the schema reload failed while %s: %s breaks nothing and stays dirty_schema; its release reloads once the service answers",
			down, sl.Name))
		return fmt.Errorf("slots: release %s: the schema reload failed while %s: %w", sl.Name, down, runErr)
	}
	return m.breakSchema(ctx, sl, []string{store.SlotDirtySchema},
		fmt.Errorf("%w: %s schema reset failed twice: %w", ErrBroken, sl.Name, runErr))
}

// breakSchema moves a slot whose schema could not be reloaded from one of
// from to broken, broken (an ErrBroken) as its last error, and returns
// broken: an unpinned slot lets its PR go (store.BreakSlot).
func (m *Manager) breakSchema(ctx context.Context, sl store.Slot, from []string, broken error) error {
	terr := m.d.Store.BreakSlot(context.WithoutCancel(ctx), sl.ID, from, "broken",
		func(u *store.SlotUpdate) { u.Set("last_error", redactErr(broken)) })
	if terr != nil {
		return errors.Join(broken, terr)
	}
	return broken
}

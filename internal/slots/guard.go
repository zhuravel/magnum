package slots

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Guard refuses to let magnum touch a slot a human may be using. It returns
// an ErrHold when:
//   - the slot is pinned (HoldPinned) or has a hold_reason (that reason);
//   - herdr shows an agent magnum did not start (name not starting with
//     AgentPrefix), idle or not, in a pane whose cwd or foreground cwd is the
//     slot or below it or in the herdr workspace of the slot's PR
//     (HoldForeignAgent), or a pane in the slot without an agent whose
//     foreground process is not its shell (HoldForegroundProcess). Panes of
//     magnum's own live sessions are ignored, and so is the process of any
//     pane in their workspaces;
//   - the slot's HEAD is not the recorded checked_out_sha (HoldHeadDrift) or,
//     with no recorded sha, HEAD (or, for a pool slot, its placeholder
//     branch, which Release resets wherever HEAD is) carries commits on no
//     remote or magnum ref (HoldUnpushed). A HEAD equal to the commit an
//     interrupted Checkout (or a release's reset) was switching to is
//     magnum's own and is recorded instead, and so is the PR's pushed head
//     on a clean tree with nothing unpushed (pushedPRHead);
//   - the working tree has changes to tracked files and a human was there
//     (HoldDirtyWorktree): a foreign agent or process as above, or the PR's
//     human_active_at after the slot's last checkout (last_used_at), which the
//     agents package sets when someone types into the PR's magnum panes.
//
// Without such evidence changes are magnum's own residue (tests rewriting
// db/schema.rb, bundle install touching Gemfile.lock, copy_files the repo
// does not ignore): Guard passes, and the step that discards them saves them
// first, with a slot.discarded event naming them and the save (noteDiscard).
//
// Drift, unpushed commits and held changes are persisted as hold_reason, so
// the slot stays held until Unpin; live holds (agent, process) on a clean
// tree are transient. A herdr snapshot failure is returned as a plain error
// (not a hold): the caller retries later. Git checks are skipped when the
// slot directory is missing.
func (m *Manager) Guard(ctx context.Context, slot store.Slot) error {
	return m.guard(ctx, slot, false, false)
}

// guard is Guard; with untracked, untracked files count as changes too (a
// removal deletes the whole directory). Ignored files never count. With
// skipHead it leaves HEAD alone (GuardChanges): no drift, unpushed commits
// or record of HEAD.
func (m *Manager) guard(ctx context.Context, slot store.Slot, untracked, skipHead bool) error {
	sl, pr, err := m.guardStart(ctx, slot)
	if err != nil {
		return err
	}
	if err := m.guardLive(ctx, sl, pr.ID); err != nil {
		live, ok := AsHold(err)
		if !ok {
			return err
		}
		// A human is in the slot now: changes in the tree are theirs too, and
		// stay held after they leave.
		if err := m.holdChanges(ctx, sl, untracked, live.Detail); err != nil {
			if _, held := AsHold(err); held {
				return err
			}
			return errors.Join(live, err)
		}
		return live
	}
	if !skipHead {
		if err := m.guardHead(ctx, sl, pr, untracked); err != nil {
			return err
		}
	}
	if why := humanActivity(sl, pr); why != "" {
		return m.holdChanges(ctx, sl, untracked, why)
	}
	// Changes, if any, are magnum's residue.
	return nil
}

// GuardLive is the part of Guard that saves nothing: it refuses a pinned or
// held slot (HoldPinned, its hold_reason) and a human's agent or process in
// it or in its PR's workspace (HoldForeignAgent, HoldForegroundProcess), and
// looks at neither HEAD nor the tree. A forced removal runs it instead of
// Guard: Guard would save the moved HEAD, the unpushed commits or the changes
// the force discards as the slot's hold_reason, and a removal that failed
// after it would leave the slot held in removing, where cleanup skips and
// refuses it.
func (m *Manager) GuardLive(ctx context.Context, slot store.Slot) error {
	sl, pr, err := m.guardStart(ctx, slot)
	if err != nil {
		return err
	}
	return m.guardLive(ctx, sl, pr.ID)
}

// guardDiscard is the guard of a step that drops the slot's tracked changes
// with no regard for HEAD (Resync, which runs after a fixer moved it): the
// slot's pin and holds and a human's agent or process in it, as GuardLive,
// then Guard's last check, a person's changes. When someone typed into the
// PR's magnum panes after the slot's last checkout and the tree has tracked
// changes, they are held as HoldDirtyWorktree and persisted, so the step
// does not discard them. A head that moved is not a reason to refuse and
// nothing is saved for it.
func (m *Manager) guardDiscard(ctx context.Context, slot store.Slot) error {
	sl, pr, err := m.guardStart(ctx, slot)
	if err != nil {
		return err
	}
	if err := m.guardLive(ctx, sl, pr.ID); err != nil {
		return err
	}
	if why := humanActivity(sl, pr); why != "" {
		return m.holdChanges(ctx, sl, false, why)
	}
	return nil
}

// GuardChanges is Guard without its look at HEAD, for a step that moves no
// HEAD (the factory's fix claim readies a fix copy's data after its
// switch): the slot's pin and holds, a person's agent or process in it,
// whose tracked changes in the tree are saved as HoldDirtyWorktree, so they
// stay held after the person leaves, as Guard saves them, and the tracked
// changes a person typed since its checkout, held the same way. A HEAD that
// moved is no reason to refuse, and nothing is saved or recorded for it:
// the step leaves HEAD where it is, so its commits stay on it.
// guardDiscard, which saves nothing under a live hold, was its first body,
// and a person's changes made in their own session at a claim's retry went
// at the next release once they left (C1 of T3b's third check).
func (m *Manager) GuardChanges(ctx context.Context, slot store.Slot) error {
	return m.guard(ctx, slot, false, true)
}

// guardStart reloads slot (unless it has no row yet), refuses it when it is
// pinned or held, and returns it with its PR (guardPR).
func (m *Manager) guardStart(ctx context.Context, slot store.Slot) (store.Slot, store.PR, error) {
	sl := slot
	if slot.ID != 0 {
		var err error
		if sl, err = m.reload(ctx, slot); err != nil {
			return store.Slot{}, store.PR{}, err
		}
	}
	if sl.Pinned {
		return sl, store.PR{}, ErrHold{Reason: HoldPinned, Detail: sl.Name + " is pinned"}
	}
	if sl.HoldReason != nil && *sl.HoldReason != "" {
		return sl, store.PR{}, ErrHold{Reason: *sl.HoldReason, Detail: sl.Name + " is held"}
	}
	pr, err := m.guardPR(ctx, sl)
	return sl, pr, err
}

// guardPR is the PR the slot holds (slotPR) or, for a per-PR worktree not
// claimed yet (provisioning, broken), the PR its name is for; the zero PR
// when none.
func (m *Manager) guardPR(ctx context.Context, sl store.Slot) (store.PR, error) {
	if sl.ID == 0 && sl.PRID == nil {
		return store.PR{}, nil
	}
	pr, ok, err := m.slotPR(ctx, sl)
	if err == nil && !ok && sl.Kind == store.SlotKindPerPR && sl.RepoID != nil {
		if n := perPRNumber(sl.Name); n > 0 {
			if pr, err = m.d.Store.PRByRepoNumber(ctx, *sl.RepoID, n); errors.Is(err, store.ErrNotFound) {
				pr, err = store.PR{}, nil
			}
		}
	}
	if err != nil {
		return store.PR{}, fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	return pr, nil
}

// guardLive checks herdr for human activity in the slot; prID is the
// slot's PR (0 when none), whose magnum workspace counts as the slot's.
func (m *Manager) guardLive(ctx context.Context, sl store.Slot, prID int64) error {
	if m.d.Snapshot == nil {
		return nil
	}
	snap, err := m.d.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("slots: guard %s: herdr snapshot: %w", sl.Name, err)
	}
	ownedPanes, ownedWorkspaces, prWorkspaces := map[string]bool{}, map[string]bool{}, map[string]bool{}
	live, err := m.d.Store.LiveSessions(ctx)
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	for _, s := range live {
		if s.HerdrPaneID != nil {
			ownedPanes[*s.HerdrPaneID] = true
		}
		if ws := store.Deref(s.HerdrWorkspaceID); ws != "" {
			ownedWorkspaces[ws] = true
			prWorkspaces[ws] = prWorkspaces[ws] || (prID != 0 && s.PRID == prID)
		}
		if prID != 0 && s.PRID == prID && (snap.Unknown(store.Deref(s.HerdrPaneID)) || snap.Unknown(store.Deref(s.HerdrWorkspaceID))) {
			// A destination of the panes that did not answer (a router's,
			// herdr.Snapshot.Unlisted): an agent of yours in the PR's
			// workspace there could not be seen, so the slot holds, as on a
			// herdr that does not answer.
			return fmt.Errorf("slots: guard %s: the panes of its PR are on a destination that is not listed (%s): %w",
				sl.Name, strings.Join(snap.Unlisted, ", "), herdr.ErrUnavailable)
		}
	}
	root := fsx.Canon(sl.Path)
	inSlot := func(cwd, fgCwd string) bool { return under(cwd, root) || under(fgCwd, root) }
	// where places a foreign agent: in the slot, else in the PR's workspace
	// ("" when neither).
	where := func(cwd, fgCwd, ws string) string {
		switch {
		case inSlot(cwd, fgCwd):
			return "in " + sl.Path
		case prWorkspaces[ws]:
			return "in workspace " + ws + " of " + sl.Path
		}
		return ""
	}

	agentPanes := map[string]bool{}
	for _, a := range snap.Agents {
		agentPanes[a.PaneID] = true
		at := where(a.Cwd, a.ForegroundCwd, a.WorkspaceID)
		if at == "" || ownedPanes[a.PaneID] || strings.HasPrefix(a.Name, AgentPrefix) {
			continue
		}
		// A human's agent holds the slot whatever its status: an idle
		// session is still the human's, and a switch would move its tree.
		return ErrHold{Reason: HoldForeignAgent, Detail: fmt.Sprintf("pane %s: %s agent %q is %s %s",
			a.PaneID, a.Agent, a.Name, orIdle(a.AgentStatus), at)}
	}
	for _, p := range snap.Panes {
		if agentPanes[p.ID] || ownedPanes[p.ID] {
			continue
		}
		if p.Agent != "" {
			// An agent pane missing from the agents list (not magnum's: its
			// panes are ownedPanes).
			if at := where(p.Cwd, p.ForegroundCwd, p.WorkspaceID); at != "" {
				return ErrHold{Reason: HoldForeignAgent, Detail: fmt.Sprintf("pane %s: %s agent is %s %s",
					p.ID, p.Agent, orIdle(p.AgentStatus), at)}
			}
			continue
		}
		if !inSlot(p.Cwd, p.ForegroundCwd) || ownedWorkspaces[p.WorkspaceID] || m.d.ProcessInfo == nil {
			continue
		}
		pi, err := m.d.ProcessInfo(ctx, p.ID)
		if err != nil {
			if herdr.IsCode(err, herdr.CodePaneNotFound) {
				continue
			}
			return fmt.Errorf("slots: guard %s: process info of pane %s: %w", sl.Name, p.ID, err)
		}
		if !herdr.IdleShell(pi) {
			return ErrHold{Reason: HoldForegroundProcess, Detail: fmt.Sprintf("pane %s runs %s in %s",
				p.ID, processNames(pi), sl.Path)}
		}
	}
	return nil
}

// orIdle names an agent status, "idle" when herdr reports none.
func orIdle(st herdr.Status) string {
	if st == "" {
		return "idle"
	}
	return string(st)
}

func processNames(pi herdr.ProcessInfo) string {
	var names []string
	for _, p := range pi.Foreground {
		if p.PID == pi.ShellPID {
			continue
		}
		name := p.Name
		if p.Cmdline != "" {
			name = p.Cmdline
		} else if len(p.Argv) > 0 {
			name = strings.Join(p.Argv, " ")
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return fmt.Sprintf("foreground group %d", pi.ForegroundPGID)
	}
	return strings.Join(names, ", ")
}

// guardHead detects commits a human made in the slot. pr is the slot's PR
// (guardPR): a HEAD that is its pushed head is no drift (pushedPRHead).
func (m *Manager) guardHead(ctx context.Context, sl store.Slot, pr store.PR, untracked bool) error {
	if sl.Path == "" || !fsx.Exists(sl.Path) {
		return nil
	}
	if want := store.Deref(sl.CheckedOutSHA); want != "" {
		head, err := m.git.RevParse(ctx, sl.Path, "HEAD")
		if err != nil {
			return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
		}
		if head == want {
			return nil
		}
		if ok, err := m.resumeSwitch(ctx, sl, head); err != nil || ok {
			return err
		}
		if ok, err := m.pushedPRHead(ctx, sl, pr, head, untracked); err != nil || ok {
			return err
		}
		return m.persistHold(ctx, sl, HoldHeadDrift, fmt.Sprintf("HEAD is %s, magnum checked out %s",
			textx.ShortSHA(head), textx.ShortSHA(want)))
	}
	n, err := m.git.Unpushed(ctx, sl.Path)
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	if n > 0 {
		return m.persistHold(ctx, sl, HoldUnpushed, fmt.Sprintf("HEAD has %d commit(s) on no remote", n))
	}
	return m.guardPlaceholder(ctx, sl)
}

// guardPlaceholder holds a pool slot whose placeholder branch carries commits
// on no remote while HEAD is elsewhere: Release resets that branch
// (`git switch -C`) wherever HEAD is, which would orphan them. A branch at
// HEAD was counted with HEAD, and a missing one has nothing to lose.
func (m *Manager) guardPlaceholder(ctx context.Context, sl store.Slot) error {
	if sl.Kind != store.SlotKindPool {
		return nil
	}
	branch := placeholder(sl)
	ref := "refs/heads/" + branch
	tip, err := m.git.RevParse(ctx, sl.Path, ref)
	if errors.Is(err, gitx.ErrNoSuchRef) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	head, err := m.git.RevParse(ctx, sl.Path, "HEAD")
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	if head == tip {
		return nil
	}
	n, err := m.git.UnpushedRef(ctx, sl.Path, ref)
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	if n > 0 {
		return m.persistHold(ctx, sl, HoldUnpushed, fmt.Sprintf("branch %s has %d commit(s) on no remote", branch, n))
	}
	return nil
}

// switchingKey is the kv key holding the commit a Checkout (or a release's
// reset) is switching slot id to: written before the switch, deleted once
// checked_out_sha records it (or the reset clears it).
func switchingKey(id int64) string { return fmt.Sprintf("slot.%d.switching", id) }

// resumeSwitch reports whether head is the commit an interrupted Checkout
// (or release reset) of sl was switching to (magnum's own switch, not a
// human's commit) and, if so, records it as checked_out_sha.
func (m *Manager) resumeSwitch(ctx context.Context, sl store.Slot, head string) (bool, error) {
	if sl.ID == 0 {
		return false, nil
	}
	pending, ok, err := m.d.Store.GetKV(ctx, switchingKey(sl.ID))
	if err != nil {
		return false, fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	if !ok || pending != head {
		return false, nil
	}
	if m.d.DryRun {
		return true, nil
	}
	if err := m.recordSwitch(ctx, sl, head); err != nil {
		return false, fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	m.event(ctx, "slot:"+sl.Name, "info", "slot.switch_recorded",
		fmt.Sprintf("HEAD %s is the commit an interrupted checkout switched to; recorded as checked out", textx.ShortSHA(head)))
	return true, nil
}

// pushedPRHead reports whether head, a HEAD that moved off the slot's
// checked_out_sha, is the PR's pushed head: the PR's row has it as its head
// (the poll read it from GitHub), the tree has no changes (untracked files
// only with untracked, never the local mise file magnum rendered) and no
// commit of HEAD is on no remote. Such a HEAD is no work a reset would lose
// (a person went on in the PR's panes and pushed), so it is recorded as
// checked out, with a slot.head_recorded event, instead of a head_drift
// hold.
func (m *Manager) pushedPRHead(ctx context.Context, sl store.Slot, pr store.PR, head string, untracked bool) (bool, error) {
	if sl.ID == 0 || pr.HeadSHA == "" || pr.HeadSHA != head {
		return false, nil
	}
	ch, err := m.worktreeChanges(ctx, sl.Path)
	if err != nil {
		return false, fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	ch.untracked = withoutRenderedMiseLocal(sl.Path, ch.untracked)
	if len(ch.paths(untracked)) > 0 {
		return false, nil
	}
	if n, err := m.git.Unpushed(ctx, sl.Path); err != nil {
		return false, fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	} else if n > 0 {
		return false, nil
	}
	if m.d.DryRun {
		return true, nil
	}
	if err := m.recordSwitch(ctx, sl, head); err != nil {
		return false, fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	m.event(ctx, "slot:"+sl.Name, "info", "slot.head_recorded",
		fmt.Sprintf("HEAD %s is PR #%d's pushed head; recorded as checked out", textx.ShortSHA(head), pr.Number))
	return true, nil
}

// recordSwitch records head as the slot's checked_out_sha and forgets the
// pending switch.
func (m *Manager) recordSwitch(ctx context.Context, sl store.Slot, head string) error {
	if err := m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("checked_out_sha", head) }); err != nil {
		return err
	}
	return m.d.Store.DeleteKV(context.WithoutCancel(ctx), switchingKey(sl.ID))
}

// HumanEvidence explains why changes in slot sl's tree would be a human's
// rather than magnum's residue: its PR's human_active_at is after the slot's
// last checkout. "" when nothing says so. Live evidence (a human's agent or
// process in the slot) is Guard's; read-only, for planners that want to show
// what a release or removal would hold on.
func (m *Manager) HumanEvidence(ctx context.Context, sl store.Slot) (string, error) {
	pr, err := m.guardPR(ctx, sl)
	if err != nil {
		return "", err
	}
	return humanActivity(sl, pr), nil
}

// humanActivity explains the PR's human_active_at when it is after the
// slot's last checkout (last_used_at; any time when the slot has none):
// someone typed into the PR's magnum panes since, so changes in the tree may
// be theirs. "" when it is not.
func humanActivity(sl store.Slot, pr store.PR) string {
	at := pr.HumanActiveAt
	if at == nil || (sl.LastUsedAt != nil && !at.After(*sl.LastUsedAt)) {
		return ""
	}
	why := fmt.Sprintf("someone typed into PR #%d's magnum panes at %s", pr.Number, store.FormatTime(*at))
	if sl.LastUsedAt != nil {
		why += ", after magnum's checkout at " + store.FormatTime(*sl.LastUsedAt)
	}
	return why
}

// holdChanges persists HoldDirtyWorktree when the slot's tree has changes
// (untracked files only with untracked, never the local mise file magnum
// rendered: withoutRenderedMiseLocal); why names the human evidence.
func (m *Manager) holdChanges(ctx context.Context, sl store.Slot, untracked bool, why string) error {
	if sl.Path == "" || !fsx.Exists(sl.Path) {
		return nil
	}
	ch, err := m.worktreeChanges(ctx, sl.Path)
	if err != nil {
		return fmt.Errorf("slots: guard %s: %w", sl.Name, err)
	}
	ch.untracked = withoutRenderedMiseLocal(sl.Path, ch.untracked)
	if len(ch.paths(untracked)) == 0 {
		return nil
	}
	return m.persistHold(ctx, sl, HoldDirtyWorktree, fmt.Sprintf("%s has %s; %s", sl.Path, ch.describe(untracked), why))
}

// maxListed caps the paths a slot.discarded event names.
const maxListed = 20

// noteDiscard runs right before a step that discards the slot's changes (a
// switch or reset with --discard-changes, an abort; with untracked, a
// worktree removal with --force; what names the step) and reports whether
// there are any. It saves the tree first (saveChanges: the tracked changes'
// patch, and with untracked the untracked files git does not ignore),
// unless all it holds is the local mise file magnum rendered, then records
// a slot.discarded event with their counts, the first maxListed paths and
// the save, so what the guard took for magnum's residue can be audited and
// put back. A switch or reset keeps untracked files: they count only with
// untracked, and its save only names them. A save or a listing that fails
// is an error, and the step discards nothing; it is raised once per slot
// (saveFailed), and the next one that works clears it (saveWorked).
func (m *Manager) noteDiscard(ctx context.Context, sl store.Slot, untracked bool, what string) (bool, error) {
	msg, kind, err := m.saveDiscard(ctx, sl, untracked, false, what)
	if err != nil {
		return false, m.saveFailed(ctx, sl, kind, what, err)
	}
	return m.noteSaved(ctx, sl, msg), nil
}

// saveDiscard lists the changes in slot sl's tree that the step (what)
// discards, untracked files counted only with untracked, and saves them
// (saveChanges; with force, a forced removal's, which keeps what a save
// that fails copied) unless all it holds is the local mise file magnum
// rendered. msg is the slot.discarded event's words: the changes, their
// first maxListed paths and the save ("" when the tree holds no change). A
// listing or a save that fails is err, of kind SaveFailedListing or
// SaveFailedSave; msg then is a forced removal's warning (noteRemoval):
// the changes it listed, the part of the save kept, and "forced, not
// saved" with the error.
func (m *Manager) saveDiscard(ctx context.Context, sl store.Slot, untracked, force bool, what string) (msg, kind string, err error) {
	if sl.Path == "" || !fsx.Exists(sl.Path) {
		return "", "", nil
	}
	ch, err := m.worktreeChanges(ctx, sl.Path)
	if err != nil {
		return fmt.Sprintf("discarding the changes in %s, which could not be listed", sl.Path) + forcedUnsaved(saved{}, err), SaveFailedListing, err
	}
	paths := ch.paths(untracked)
	if len(paths) == 0 {
		return "", "", nil
	}
	msg = fmt.Sprintf("discarding %s in %s: %s", ch.describe(untracked), sl.Path, clipNames(paths))
	if len(ch.tracked) == 0 && len(withoutRenderedMiseLocal(sl.Path, slices.Clone(ch.untracked))) == 0 {
		return msg, "", nil
	}
	s, err := m.saveChanges(ctx, sl, ch, untracked, force, what)
	if s.dir != "" {
		msg += s.note()
	}
	if err != nil {
		return msg + forcedUnsaved(s, err), SaveFailedSave, err
	}
	return msg, "", nil
}

// forcedUnsaved is what a forced removal's warning adds about the save
// that failed with err: nothing saved, or with s, the part of it kept
// (keepPartial), the rest.
func forcedUnsaved(s saved, err error) string {
	what := "not saved"
	if s.dir != "" {
		what = "the rest not saved"
	}
	return "; forced, " + what + " (" + failureLine(err) + ")"
}

// noteSaved records a discard whose save worked (or that had nothing to
// save): the slot's recorded save failure cleared (saveWorked), and its
// slot.discarded event, msg, unless the tree holds no change (""); it
// reports whether it does.
func (m *Manager) noteSaved(ctx context.Context, sl store.Slot, msg string) bool {
	m.saveWorked(ctx, sl, "the save before a discard works again")
	if msg == "" {
		return false
	}
	m.event(ctx, "slot:"+sl.Name, "info", "slot.discarded", msg)
	return true
}

// NoteDiscard is noteDiscard for a caller that discards the changes of
// slot sl itself (the factory's removal of a per-PR fix checkout), right
// before it does: it saves the tree (untracked files counted only with
// untracked; what names the step) and records the slot.discarded event
// that names the save, and reports whether there was anything. An error
// means nothing was saved: the caller discards nothing.
func (m *Manager) NoteDiscard(ctx context.Context, sl store.Slot, untracked bool, what string) (bool, error) {
	return m.noteDiscard(ctx, sl, untracked, what)
}

// changes are a working tree's changed paths, relative to its root:
// tracked by their path (a rename's destination) and sources, the source
// paths of renames and copies.
type changes struct {
	tracked, untracked []string
	sources            []string
}

func (c changes) paths(untracked bool) []string {
	if !untracked {
		return c.tracked
	}
	return slices.Concat(c.tracked, c.untracked)
}

func (c changes) describe(untracked bool) string {
	var what []string
	if n := len(c.tracked); n > 0 {
		what = append(what, fmt.Sprintf("%d tracked change(s)", n))
	}
	if n := len(c.untracked); untracked && n > 0 {
		what = append(what, fmt.Sprintf("%d untracked file(s)", n))
	}
	return strings.Join(what, " and ")
}

// worktreeChanges lists dir's changes with gitx.StatusPaths (`git status
// --porcelain=v1 -z --untracked-files=normal`, read-only, ignored files
// excluded), the entries gitx.Status counts.
func (m *Manager) worktreeChanges(ctx context.Context, dir string) (changes, error) {
	entries, err := m.git.StatusPaths(ctx, dir)
	if err != nil {
		return changes{}, fmt.Errorf("slots: git status %s: %w", dir, err)
	}
	return changesOf(entries), nil
}

// changesOf sorts status entries into tracked changes and untracked files. A
// rename or copy counts once, by its destination path; its source is in
// sources.
func changesOf(entries []gitx.StatusEntry) changes {
	var ch changes
	for _, e := range entries {
		switch {
		case e.Ignored():
		case e.Untracked():
			ch.untracked = append(ch.untracked, e.Path)
		default:
			ch.tracked = append(ch.tracked, e.Path)
			if e.OrigPath != "" {
				ch.sources = append(ch.sources, e.OrigPath)
			}
		}
	}
	return ch
}

// persistHold records reason as the slot's hold_reason (and last_error) and
// returns the ErrHold.
func (m *Manager) persistHold(ctx context.Context, sl store.Slot, reason, detail string) error {
	hold := ErrHold{Reason: reason, Detail: detail}
	if m.d.DryRun {
		m.dryRun("hold %s: %s", sl.Name, hold.Error())
		return hold
	}
	if sl.ID != 0 {
		err := m.d.Store.UpdateSlotFields(context.WithoutCancel(ctx), sl.ID, func(u *store.SlotUpdate) {
			u.Set("hold_reason", reason)
			u.Set("last_error", hold.Error())
		})
		if err != nil {
			return errors.Join(hold, fmt.Errorf("slots: persist hold on %s: %w", sl.Name, err))
		}
	}
	m.event(ctx, "slot:"+sl.Name, "warn", "slot.hold", hold.Error())
	return hold
}

// Pin marks the slot pinned: no automatic claim, checkout, release or
// removal until Unpin.
func (m *Manager) Pin(ctx context.Context, slot store.Slot) error {
	if m.d.DryRun {
		m.dryRun("pin %s", slot.Name)
		return nil
	}
	if err := m.d.Store.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }); err != nil {
		return fmt.Errorf("slots: pin %s: %w", slot.Name, err)
	}
	return nil
}

// ClearPin removes the slot's pin and nothing else: a hold a guard persisted
// (hold_reason: a person's changes, unpushed commits, a moved HEAD) stays
// until Unpin, so the guard keeps refusing the slot. A review request uses it
// on the slot `magnum open` pinned: the person's work stays protected, the pin
// alone no longer holds the review.
func (m *Manager) ClearPin(ctx context.Context, slot store.Slot) error {
	if m.d.DryRun {
		m.dryRun("clear the pin of %s", slot.Name)
		return nil
	}
	if err := m.d.Store.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) { u.Set("pinned", false) }); err != nil {
		return fmt.Errorf("slots: clear the pin of %s: %w", slot.Name, err)
	}
	return nil
}

// Unpin hands the slot back to automation: pinned and hold_reason are
// cleared, and so is a last_error that is a hold ("slots: held: …"). A
// head_drift or unpushed_commits hold is acknowledged by taking the current
// HEAD as the new checked_out_sha, so the next guard passes and the next
// release resets the slot. A dirty_worktree hold comes back at the
// next guard while the changes are there and a human still shows (their
// agent or process in the slot, or human_active_at after the checkout):
// commit, stash or discard them first (or remove the slot with force).
func (m *Manager) Unpin(ctx context.Context, slot store.Slot) error {
	if m.d.DryRun {
		m.dryRun("unpin %s", slot.Name)
		return nil
	}
	sl, err := m.reload(ctx, slot)
	if err != nil {
		return err
	}
	var rebase string
	if r := sl.HoldReason; r != nil && (*r == HoldHeadDrift || *r == HoldUnpushed) && fsx.Exists(sl.Path) {
		if rebase, err = m.git.RevParse(ctx, sl.Path, "HEAD"); err != nil {
			return fmt.Errorf("slots: unpin %s: %w", sl.Name, err)
		}
	}
	err = m.d.Store.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) {
		u.Set("pinned", false)
		u.Set("hold_reason", nil)
		if rebase != "" {
			u.Set("checked_out_sha", rebase)
		}
		if strings.Contains(store.Deref(sl.LastError), holdErrorPrefix) {
			u.Set("last_error", nil) // the hold's text; another failure stays
		}
	})
	if err != nil {
		return fmt.Errorf("slots: unpin %s: %w", sl.Name, err)
	}
	return nil
}

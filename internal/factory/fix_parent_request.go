package factory

// The merge of a PR's parent by request (ReqMergeParent, `magnum
// merge-parent` and the screens' P; the port of the engine's requestMerge,
// prepareMerge, startMerge and fix_parent_bind.go). The plan (a dry run)
// checks what a merge needs, then fetches the base, bounded by
// fixRequestFetch (the request is answered on the lane's goroutine, which
// its ticks share: the one other fetch in a request handler is the ask of
// a fix whose only work is a conflict), and looks in the repository's main
// clone: a conflict is the fixer's, a clean merge of a tip the head lacks
// the daemon's, and a head that has the tip already is answered "nothing
// to merge", with no job. Its y binds the merge to the plan (FixAsked: the
// head, the base, its tip and the conflicts; boundRequest's askedRefusal
// against the plan now). The merge is a loop in merge mode, queued as any
// fix (its request in merge-parent.json in the PR work's folder until its
// loop ends): cycle 1 of 1, by "magnum merge-parent", needing no review of
// magnum's, its claim at the PR's head; its step (fix_parent.go) fetches
// again after the claim and ends quietly when the base moved since the y
// (nothing merged), makes a clean merge itself and ends with fix.ended and
// an alert (no fixer, no re-review), or gives a conflict to the fixer with
// a prompt of the merge alone, never held, whose push ends the loop with
// no re-review (parentPushed). A merge the daemon refuses needs you, with
// why and the merge by hand.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixRequestFetch bounds the fetch of the base a request of the fix lane
// makes (the plan of a merge of the parent, the ask of a fix whose only
// work is a conflict): the request is answered on the lane's goroutine,
// which its ticks share, so a slow remote stalls them at most this long;
// past it the base counts as unchecked, as after a failed fetch (the
// engine's fixRequestFetch).
const fixRequestFetch = 30 * time.Second

// requestFetchBound is the bound of a request's fetch of the base:
// fixRequestFetch, unless a test shortens it (Engine.requestFetch).
func (e *Engine) requestFetchBound() time.Duration { return cmp.Or(e.requestFetch, fixRequestFetch) }

// mergeAskFile holds, in a PR work's folder, a merge of the parent asked
// of the PR (mergeAsk) until its loop ends.
const mergeAskFile = "merge-parent.json"

// mergeAsk is a merge of the parent by request (merge-parent.json): the
// PR's head it was asked at, the plan its y bound it to (nil: `--yes`),
// who asked and when.
type mergeAsk struct {
	Head  string    `json:"head"`
	Asked *FixAsked `json:"asked,omitempty"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
}

// mergeAskPath is merge-parent.json of PR work w.
func (e *Engine) mergeAskPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), mergeAskFile)
}

// queuedMerge is the merge of the parent PR work w's loop's first cycle is
// (ok false: a fix): its request, at w's head.
func (e *Engine) queuedMerge(w registry.PRWork) (mergeAsk, bool) {
	if w.Cycle > 1 {
		return mergeAsk{}, false
	}
	b, err := os.ReadFile(e.mergeAskPath(w))
	if err != nil {
		return mergeAsk{}, false
	}
	var a mergeAsk
	if json.Unmarshal(b, &a) != nil || a.Head == "" || !e.sameHead(w, a.Head, w.Head) {
		return mergeAsk{}, false
	}
	return a, true
}

// dropMergeAsk removes PR work w's merge of the parent by request.
func (e *Engine) dropMergeAsk(w registry.PRWork) {
	if err := os.Remove(e.mergeAskPath(w)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.log.Warn("fix lane: drop a merge of the parent's request", "work", w.ID, "err", err)
	}
}

// mergeTarget is a PR a merge of its parent may run on, as the request
// read it: its work, the PR in magnum's registry, the fixer role and its
// login, and the main clone the plan looks in.
type mergeTarget struct {
	w     registry.PRWork
	pr    store.PR
	repo  store.Repo
	role  string
	login string
	clone string
}

// mergeTargetOf is PR pr as a merge of its parent may be asked, or why not
// (prepareMerge's refusals in the factory's terms): magnum's owner row,
// the import, your opt-out and a loop at work (fixWorkAskable); a fixer
// that is no dedicated fixer App (or whose token_repositories miss the
// repository: fixerRoleOf); a fork, a PR not open or with a round of
// magnum's in flight, an unknown branch or base, a branch the bot never
// pushes to (fixwork.RefusedHeadBranch); a fix queued on it; a drain; a
// watched repository with no clone yet to look in, whose clone no claim
// makes for a merge asked alone (P3-3 of manualclone's review): the words
// name magnum's review of the PR (`magnum review`, r), which makes it.
func (e *Engine) mergeTargetOf(ctx context.Context, ref PRRef) (mergeTarget, error) {
	label := prLabel(ref)
	if e.drainsHeld() {
		return mergeTarget{}, errors.New("the factory daemon drains for a restart: ask again after it")
	}
	if e.mergeGit() == nil {
		return mergeTarget{}, errors.New("this factory daemon has no git that merges a PR's parent: nothing was done")
	}
	w, err := e.fixWorkAskable(ctx, ref)
	if err != nil {
		return mergeTarget{}, err
	}
	watch := e.cfg.WatchFor(ref.Repo)
	if watch == nil {
		return mergeTarget{}, fmt.Errorf("%s is not watched (no [[watch]] covers it)", ref.Repo)
	}
	role, why := e.fixerRoleOf(watch, ref.Repo)
	if why != "" {
		return mergeTarget{}, errors.New(why)
	}
	id, _, app := e.fixerSignature(role.Identity)
	if !app {
		return mergeTarget{}, fmt.Errorf("magnum merges a PR's parent as a fixer App, and the fix role's identity %s is not one: set the watch's "+
			"fix_identity to a dedicated App", role.Identity)
	}
	if w.Phase == registry.PRWorkQueued {
		return mergeTarget{}, fmt.Errorf("a fix of %s is queued: its first cycle merges the parent first; stop it to merge the parent alone", label)
	}
	ci, err := e.d.Fixes.FixCI(ctx, ref, nil)
	switch {
	case err != nil:
		return mergeTarget{}, fmt.Errorf("magnum's registry cannot read %s (%w): nothing was done; ask again", label, err)
	case !ci.Found:
		return mergeTarget{}, fmt.Errorf("magnum's registry has no %s", label)
	}
	pr := ci.PR
	switch {
	case pr.IsCrossRepo:
		return mergeTarget{}, errors.New("the head lives in a fork magnum cannot push to")
	case pr.GHState != store.GHOpen:
		return mergeTarget{}, fmt.Errorf("%s is not open (GitHub %s): nothing to merge", label, pr.GHState)
	case slices.Contains(store.InFlightStates, pr.State) || pr.State == store.PRPaused:
		return mergeTarget{}, fmt.Errorf("%s: a round is already in progress (%s)", label, pr.State)
	case store.Deref(pr.HeadRef) == "":
		return mergeTarget{}, fmt.Errorf("%s: its branch is not known yet (no details from GitHub)", label)
	case store.Deref(pr.BaseRef) == "":
		return mergeTarget{}, fmt.Errorf("%s: no parent merge: the PR's base branch is not known yet", label)
	case fixwork.RefusedHeadBranch(ci.Repo, pr, "") != "":
		return mergeTarget{}, fmt.Errorf("%s: %s", label, fixwork.RefusedHeadBranch(ci.Repo, pr, ""))
	}
	clone, err := e.d.Copies.FixClone(ctx, w)
	if nc, ok := errors.AsType[noCopy](err); ok && nc.clone != nil { // no claim comes to clone it: magnum's review makes the clone
		return mergeTarget{}, fmt.Errorf("%s: its merge with %s could not be checked: no clone of %s under %s yet: `magnum review %s` (r on "+
			"the board) makes one, then ask again", label, store.Deref(pr.BaseRef), ref.Repo, filepath.Dir(nc.clone.path), label)
	}
	if err != nil {
		return mergeTarget{}, fmt.Errorf("%s: its merge with %s could not be checked: %w", label, store.Deref(pr.BaseRef), err)
	}
	return mergeTarget{w: w, pr: pr, repo: ci.Repo, role: role.Name, login: id.Login, clone: clone}, nil
}

// requestLook is a request's look at whether head merges base cleanly, in
// the main clone clone, base fetched first within fixRequestFetch (U2 of
// T4c.1's brief check: the one stall of the lane's goroutine a request may
// make, the base branch alone; fix_base.go's fetch and check, the ones the
// steps off the loop run): the conflict (zero for a clean merge), the tip
// of the base, and whether head lacks it; the error says the merge could
// not be checked, and why.
func (e *Engine) requestLook(ctx context.Context, clone, base, head string) (c fixwork.Conflict, tip string, behind bool, err error) {
	git := e.mergeGit()
	if git == nil || clone == "" {
		return c, "", false, errors.New("no checkout of the repository to look in")
	}
	if !gitx.ShellSafeRef(base) {
		return c, "", false, errors.New("the base branch's name has characters magnum does not pass to a shell")
	}
	if tip, err = fetchBaseTip(ctx, git, clone, clone, base, e.requestFetchBound()); err != nil {
		return c, "", false, err
	}
	if c, err = mergeConflictsAt(ctx, git, clone, head, base, tip); err != nil || c.SHA != "" {
		return c, tip, c.SHA != "", err
	}
	has, err := git.IsAncestor(ctx, clone, tip, head)
	return c, tip, !has, err
}

// mergeWords says who merges what into which branch in a merge of the
// parent asked: "magnum merges master at c0c0c0c into feature as
// fixer-app[bot], with no conflict", or "fx-fixer merges master at c0c0c0c
// (2 conflicting files) into feature as fixer-app[bot]" (the engine's).
func mergeWords(a FixAsked, role, branch, login string) string {
	if a.Conflicts > 0 {
		return fmt.Sprintf("%s merges %s at %s (%s) into %s as %s", role, a.Base, textx.ShortSHA(a.Tip),
			textx.Count(a.Conflicts, "conflicting file", "conflicting files"), branch, login)
	}
	return fmt.Sprintf("magnum merges %s at %s into %s as %s, with no conflict", a.Base, textx.ShortSHA(a.Tip), branch, login)
}

// mergePlan is the plan of a merge of PR ref's parent (the file's doc):
// what its y/N asks about and the words, or why not ("nothing to merge"
// among it, which starts no job).
func (e *Engine) mergePlan(ctx context.Context, ref PRRef) (mergeTarget, FixAsked, string, error) {
	mt, err := e.mergeTargetOf(ctx, ref)
	if err != nil {
		return mt, FixAsked{}, "", err
	}
	base, head, label := store.Deref(mt.pr.BaseRef), mt.pr.HeadSHA, prLabel(ref)
	c, tip, behind, err := e.requestLook(ctx, mt.clone, base, head)
	switch {
	case err != nil:
		return mt, FixAsked{}, "", fmt.Errorf("%s: its merge with %s could not be checked: %s", label, base, textx.Clip(textx.FirstLine(err.Error()), 300))
	case c.SHA == "" && !behind:
		return mt, FixAsked{}, "", fmt.Errorf("nothing to merge: %s has the tip of %s already", label, base)
	}
	a := FixAsked{Head: head, Base: base, Tip: tip, Conflicts: len(c.Paths), At: e.now().UTC()}
	return mt, a, mergeWords(a, mt.role, store.Deref(mt.pr.HeadRef), mt.login), nil
}

// mergeParentPlan is the fix lane's Plan of a ReqMergeParent: the push of
// the merge the factory holds for your y (fix_held_push.go), else a merge.
func (e *Engine) mergeParentPlan(ctx context.Context, ref PRRef) (FixPlan, error) {
	if plan, handled, err := e.heldPlan(ctx, ref); handled {
		return plan, err
	}
	_, a, what, err := e.mergePlan(ctx, ref)
	if err != nil {
		return FixPlan{}, err
	}
	return FixPlan{Asked: a, Text: fmt.Sprintf("would merge the parent of %s: %s", prLabel(ref), what)}, nil
}

// mergeParent queues the merge of PR p's parent (the file's doc): bound to
// the plan its y/N asked about (boundRequest checked it against the plan
// now), or with no binding (`--yes`), whose look runs here and answers
// "nothing to merge" with no job.
func (e *Engine) mergeParent(ctx context.Context, p MergeParentPayload) (string, error) {
	if res, handled, err := e.heldPushStart(ctx, p); handled { // fix_held_push.go: the merge the factory holds for your y
		return res, err
	}
	if p.Asked != nil && p.Asked.Merge != "" { // the question named a held merge the factory no longer holds
		return "", heldGone(p.PRRef, p.Asked.Merge)
	}
	var mt mergeTarget
	var a FixAsked
	var what string
	var err error
	if p.Asked != nil { // the plan's look ran a moment ago (boundRequest): its words are the y's
		if mt, err = e.mergeTargetOf(ctx, p.PRRef); err != nil {
			return "", err
		}
		a = *p.Asked
		what = mergeWords(a, mt.role, store.Deref(mt.pr.HeadRef), mt.login)
	} else if mt, a, what, err = e.mergePlan(ctx, p.PRRef); err != nil {
		return "", err
	}
	label := prLabel(p.PRRef)
	by := fixMergeBy
	if p.Surface != "" {
		by += " (" + p.Surface + ")"
	}
	ask := mergeAsk{Head: a.Head, Asked: p.Asked, By: by, At: e.now().UTC()}
	b, err := json.Marshal(ask)
	if err == nil {
		dir := e.d.Layout.FactoryPRWork(mt.w.Repo, mt.w.Number)
		if err = os.MkdirAll(dir, 0o700); err == nil {
			err = fsx.WriteFileAtomic(e.mergeAskPath(mt.w), b, 0o600)
		}
	}
	if err != nil {
		return "", fmt.Errorf("%s: the merge could not be recorded before its start (%w); nothing started", label, err)
	}
	e.dropAsk(mt.w) // fix_open_start.go: the fix is the merge you asked, no other's
	if err := e.reg.UpdatePRWork(ctx, mt.w.ID, []string{mt.w.Phase}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("head", a.Head)
		u.Set("cycle", 1)
		u.Set("cap", 1)
	}); err != nil {
		e.dropMergeAsk(mt.w)
		return "", err
	}
	delete(e.fixNotes, mt.w.ID)
	e.event(ctx, mt.w.TaskID, "fix.queued", registry.PhaseInfo, fmt.Sprintf("%s: a merge of the parent at %s is queued: %s", workKey(mt.w),
		textx.ShortSHA(a.Head), what))
	e.Kick()
	answer := fmt.Sprintf("merging the parent of %s: %s; `magnum fix --stop %s` stops it", label, what, label)
	if wt := e.queuedWaitOf(ctx, mt.w); wt.after != "" {
		answer += fmt.Sprintf("; it starts %s (%s)", wt.after, wt.why)
	}
	return answer, nil
}

// mergeStartable is the start of PR work w's queued merge of the parent a
// (fixStartable): the PR open and still at the head it was asked at
// (else dropped, J1's way), no review of magnum's needed.
func (e *Engine) mergeStartable(w registry.PRWork, fp FixPR, a mergeAsk) startRefusal {
	if !e.sameHead(w, fp.Head, a.Head) {
		return startRefusal{why: fmt.Sprintf("the merge of the parent is dropped: the head moved to %s since the request asked to merge into %s",
			textx.ShortSHA(fp.Head), textx.ShortSHA(a.Head)), dropped: true}
	}
	return startRefusal{}
}

// parentEnd is the end of PR work w's merge of the parent by request, as
// its step's record rec says (true: the loop ended): the daemon's merge
// ends it with fix.ended and an alert, a merge it refused needs you with
// why and the merge by hand, a head with the tip already and a base that
// moved since the y end it quietly; a conflict goes to the fixer (false).
func (e *Engine) parentEnd(ctx context.Context, w registry.PRWork, run *fixRun, l fixLoop, rec parentRecord) bool {
	label := workKey(w)
	switch {
	case rec.merged():
		why := fmt.Sprintf("merged %s at %s with no conflict: the head is %s", rec.Base, textx.ShortSHA(rec.Tip), textx.ShortSHA(rec.Merge))
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: "the merge of the parent ends: " + why})
		e.alert(ctx, w.TaskID, mergedParentLead+label+": "+why)
	case rec.State == parentRefused:
		byHand := fixwork.MergeByHand(label, run.pr.HeadRef, rec.conflict(), rec.Why)
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: "fix: " + fixwork.ParentNote(label, rec.Why, byHand)})
	case rec.conflict().SHA != "" && rec.State == parentLooked:
		return false
	default:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: cmp.Or(rec.Why, "the merge of the parent ends: nothing to merge")})
	}
	_ = l
	return true
}

// parentPushed ends PR work w's merge of the parent whose fixer pushed its
// resolved merge, t.Confirmed (the engine's parentPushed): magnum's poll
// judges the push as any push of a merge (no forced re-review), and what
// the fixer left you (its conflict entries a push that holds the tip does
// not drop) needs you; else fix.ended and an alert.
func (e *Engine) parentPushed(ctx context.Context, w registry.PRWork, l fixLoop, t fixerTurn) {
	if !slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == t.Confirmed }) { // W1: the factory's pushes
		pushed := append(slices.Clone(w.Pushed), fixwork.CIPush{Head: t.Confirmed, At: e.now().UTC()})
		if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Pushed(pushed) }); err != nil {
			e.log.Warn("fix lane: record the merge's push", "work", w.ID, "err", err)
		}
	}
	if len(l.NeedsYou) > 0 {
		prURL := e.prURLOf(ctx, w)
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou,
			msg: "fix: " + fixwork.NeedsYouText(l.NeedsYou, l.answeredSet(), l.Report, prURL, workKey(w), false)})
		return
	}
	role := "the fixer"
	if run, _ := e.fixRunOf(ctx, w); run != nil {
		role = run.role.Name
	}
	why := fmt.Sprintf("%s merged the parent and pushed it: the head is %s", role, textx.ShortSHA(t.Confirmed))
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: "the merge of the parent ends: " + why})
	e.alert(ctx, w.TaskID, mergedParentLead+workKey(w)+": "+why)
}

// mergeQueuedRefusal is why a fix asked of PR work w is refused while a
// merge of its parent is queued ("" for none).
func (e *Engine) mergeQueuedRefusal(w registry.PRWork) string {
	if w.Phase != registry.PRWorkQueued {
		return ""
	}
	if _, ok := e.queuedMerge(w); !ok {
		return ""
	}
	label := strings.TrimSpace(workKey(w))
	return fmt.Sprintf("a merge of the parent of %s is queued: stop it to fix %s now", label, label)
}

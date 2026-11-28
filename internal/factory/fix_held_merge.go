package factory

// A merge of the parent the factory holds for your y (DECISIONS "The
// factory holds a merge that keeps the PR's own workflow changes for your
// y"; the port of the engine's fix_held_merge.go, T4c.2 of the fix loop's
// move). The fixer's resolved merge that `magnum push` handed over (it
// carries the base's workflow files) is refused by pushMerge when it keeps
// the PR's own workflow changes: an agent wrote workflow content that
// nobody read. When that is the merge's only fault, it merges the tip
// GitHub names for the base, magnum's owner row still names the factory
// (the PR is yours) and the fixer App mints its Workflows token (minted and
// released at once, so no merge is held that no y could push), the settle's
// step holds it instead (holdMerge, off the loop): a ref
// refs/magnum/factory-held/<pr_work id> in the checkout's main clone keeps
// the commit from git gc (the factory's own namespace, which magnum's
// startup sweep of refs/magnum/held/ never lists), held-merge.diff in the
// PR work's folder names the merge and shows how the fixer resolved the
// workflow files' conflicts and what the push changes in them (read where
// no setting of the clone applies, on objects hashed again, escaped), and,
// on the loop, the loop ends needing you with "merge ready" and the calls
// it carries (raised by request to magnum), and only then is the record
// written (held-merge.json in the PR work's folder: fixwork.HeldMerge).
// Any failure of the hold leaves no ref and no file, and needs you with
// the merge by hand. P then pushes it after your y (fix_held_push.go).
//
// A held merge goes once pushed, and when it went stale: each tick checks
// its record against magnum's registry with no GitHub read (merged or
// closed, no longer yours, another PR or another fix identity, the head or
// the base moved) and reads the base's tip on GitHub (Details' BaseTipOid,
// as the poll identity, above the floor) no more often than magnum's poll
// interval; a merge GitHub shows as the PR's head is settled as pushed
// (heldLanded), never dropped. A drop deletes the record only if it is
// still the one it read (its bytes), then the ref and the file, and puts
// "merge dropped" (attention.MergeDroppedText) in the place of the merge's
// words, the calls after them kept; a drop because the PR closed or merged
// raises nothing and alerts nothing, and the work held for you goes back to
// idle (closedHeld), as each tick moves a work left held on such a PR with
// no held merge (healClosedHeld). A fix, a CI fix, a decide's loop and a
// queued fix's start are refused while a merge is held (heldBlocksFix), after
// a landed one is settled and a stale one dropped. The factory's start
// sweeps what a hold wrote that no record names (sweepHeldMerges). A held
// merge of magnum's is never imported: a PR with one never flips.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// heldMergeFile is the record of the merge the factory holds for your y in
// a PR work's folder (fixwork.HeldMerge as JSON).
const heldMergeFile = "held-merge.json"

// settledMergeHeld is a turn whose fixer's merge `magnum push` handed over
// the factory holds for your y (fixerTurn.Held).
const settledMergeHeld = "merge_held"

// heldPath is held-merge.json of PR work w.
func (e *Engine) heldPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), heldMergeFile)
}

// heldDiffPath is held-merge.diff of PR work w.
func (e *Engine) heldDiffPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixwork.HeldMergeFile)
}

// heldRead is the merge PR work w's record holds, as it was read: the merge
// and the record's bytes (raw: a drop deletes only that record).
type heldRead struct {
	w   registry.PRWork
	h   fixwork.HeldMerge
	raw []byte
}

// heldMergeOf is the merge the factory holds for PR work w, as its record
// reads now; false for none, or a record that does not read.
func (e *Engine) heldMergeOf(w registry.PRWork) (heldRead, bool) {
	raw, err := os.ReadFile(e.heldPath(w))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("fix lane: read the held merge", "work", w.ID, "err", err)
		}
		return heldRead{}, false
	}
	h, ok := fixwork.ParseHeldMerge(string(raw))
	return heldRead{w: w, h: h, raw: raw}, ok
}

// heldStands reports whether the factory holds a merge for your y on PR
// work w now (heldMergeOf: its record reads).
func (e *Engine) heldStands(w registry.PRWork) bool {
	_, ok := e.heldMergeOf(w)
	return ok
}

// heldOf is the merge the factory holds for PR pr now (heldMergeOf of its
// work), false for none.
func (e *Engine) heldOf(ctx context.Context, pr PRRef) (heldRead, bool) {
	w, err := e.reg.PRWorkOf(ctx, pr.Repo, pr.Number)
	if err != nil {
		return heldRead{}, false
	}
	return e.heldMergeOf(w)
}

// writeHeld writes h as PR work w's held merge.
func (e *Engine) writeHeld(w registry.PRWork, h fixwork.HeldMerge) error {
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.heldPath(w)), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.heldPath(w), b, 0o600)
}

// heldFindings reports whether the findings of PR work w's loop l wait for
// the next fix after the push of a merge held for your y: a fix of findings
// that did not start for the merge alone (neither a merge of the parent, a
// CI fix's or a QA-only fix's first cycle, nor a fix of a conflict alone,
// which merge the base too: the engine's heldFindings).
func heldFindings(w registry.PRWork, l fixLoop) bool {
	return l.Mode == "" && l.ForMerge == nil && (l.CIHead == "" && l.QAHead == "" || w.Cycle > 1)
}

// holdMerge holds merge, the fixer's merge of b's tip into head that
// pushMerge refused only because it keeps the PR's own workflow changes
// (r), for your y, off the loop (the file's doc): magnum's owner row read
// again, the fixer identity id's Workflows token minted and released at
// once, held-merge.diff's text read (fixwork.HeldDiff: in a repository of
// the factory's own, on objects hashed again; a forged object holds
// nothing), the ref in the main clone, then held-merge.diff, and
// fix.merge_held. It returns the merge to hold, whose record the loop writes
// after the attention (mergeHeld), or why it holds nothing: r's words, or
// the token's (needs Workflows on the App), or a forged object's. A hold
// that fails leaves no ref and no file.
func (e *Engine) holdMerge(ctx context.Context, git MergeGit, in parentIn, id *config.Identity, head, merge string, b fixwork.Conflict,
	r fixwork.PushRefusal, findings bool) (*fixwork.HeldMerge, string) {
	w := in.w
	if len(r.Own) == 0 || e.d.Pushes == nil || e.d.Fixes == nil {
		return nil, r.Why
	}
	if o, ok, err := e.d.Fixes.FixOwner(ctx, PRRef{Repo: w.Repo, Number: w.Number}); err != nil || !ok || !o.Factory() {
		return nil, r.Why // not yours to push (or not known to be): the merge by hand
	}
	at, files := fmt.Sprintf("the merge of %s at %s", b.Base, textx.ShortSHA(b.SHA)), textx.Count(len(r.Files), "file", "files")
	_, release, err := e.d.Pushes.WorkflowsEnv(ctx, id.Name) // no merge is held that no y could push
	if release != nil {
		release()
	}
	switch why, err := workflowsRefusal(err, at, files, id); {
	case err != nil:
		e.log.Warn("fix lane: the Workflows token of a merge to hold", "work", w.ID, "err", err)
		return nil, r.Why
	case why != "":
		return nil, why
	}
	clone := in.fc.MainClone
	if clone == "" && e.d.Copies != nil {
		clone, _ = e.d.Copies.FixClone(ctx, w)
	}
	if !filepath.IsAbs(clone) {
		return nil, r.Why
	}
	conflicts := 0
	if rec, ok := e.cycleParent(w); ok && strings.EqualFold(rec.conflict().SHA, b.SHA) {
		conflicts = len(rec.conflict().Paths)
	}
	h := fixwork.HeldMerge{Repo: w.Repo, Number: w.Number, Merge: merge, Head: head, Base: b.Base, Tip: b.SHA, Workflows: slices.Clone(r.Files),
		Conflicts: conflicts, Role: in.role.Name, Identity: id.Name, Login: id.Login, Clone: clone, Diff: e.heldDiffPath(w), Findings: findings,
		At: e.now().UTC()}
	h.Attention = fixwork.HeldMergeAttention(h)
	failed := func(what string, err error) (*fixwork.HeldMerge, string) {
		e.log.Warn("fix lane: hold the merge of the parent: "+what, "work", w.ID, "err", err)
		return nil, r.Why
	}
	diff, err := fixwork.HeldDiff(ctx, git, clone, h)
	switch {
	case errors.Is(err, gitx.ErrObjectMismatch):
		e.log.Warn("fix lane: hold the merge of the parent: a forged object", "work", w.ID, "err", err)
		return nil, fixwork.ForgedWords(at, err)
	case err != nil:
		return failed("its diff", err)
	}
	ref := factoryHeldRef(w.ID)
	if err := git.UpdateRef(ctx, clone, ref, merge); err != nil {
		return failed("its ref", err)
	}
	if err := fixwork.WriteHeldDiff(filepath.Dir(h.Diff), h.Diff, diff); err != nil {
		if derr := git.UpdateRefDelete(context.WithoutCancel(ctx), clone, ref); derr != nil {
			e.log.Warn("fix lane: delete the ref of a merge not held", "work", w.ID, "err", derr)
		}
		return failed("held-merge.diff", err)
	}
	e.event(ctx, w.TaskID, "fix.merge_held", registry.PhaseInfo, fmt.Sprintf("%s: the factory holds %s's merge %s of %s at %s into %s for your y: "+
		"it keeps the PR's own workflow changes (%s); %s", workKey(w), h.Role, textx.ShortSHA(h.Merge), h.Base, textx.ShortSHA(h.Tip), workKey(w),
		fixwork.EscapeControls(strings.Join(r.Own[:min(3, len(r.Own))], ", ")), h.Diff))
	return &h, ""
}

// mergeHeld settles PR work w's turn t whose fixer's merge the step held
// for your y (h; refused, pushMerge's words of it): the turn settled first
// with the hold in it (Held, so a restart before the loop's end goes on
// from it), then what follows (afterSettle: heldEnd).
func (e *Engine) mergeHeld(ctx context.Context, w registry.PRWork, t fixerTurn, h fixwork.HeldMerge, refused string) {
	t = e.heldTurn(t, h, refused)
	if err := e.writeTurn(w, t); err != nil {
		e.fixNote(ctx, w, "turn record", "the turn's record cannot be written ("+err.Error()+"): the settle waits")
		return
	}
	e.afterSettle(ctx, w, t)
}

// heldTurn is turn t settled with the hold of h in it (outcome
// merge_held, Held; refused, pushMerge's words of the merge), the record
// mergeHeld writes before the loop's end and the held merge's record.
func (e *Engine) heldTurn(t fixerTurn, h fixwork.HeldMerge, refused string) fixerTurn {
	t.State, t.Outcome, t.Settled = turnSettled, settledMergeHeld, e.now().UTC()
	t.Held, t.Why = &h, refused
	return t
}

// heldEnd ends PR work w's loop l whose turn t's merge is held for your y
// (t.Held): the loop needing you with the merge's words and the calls it
// carries (endFixLoop raises the PR's attention by request and alerts you;
// a PR magnum refuses the raise for, one it never reviewed, keeps the
// alert's "merge ready"), and then the record: "merge ready" never stands
// before it, and a tick finds no record during the hold. A record that
// cannot be written lets go of the ref and the file and raises the merge by
// hand in the place of the merge's words.
func (e *Engine) heldEnd(ctx context.Context, w registry.PRWork, l fixLoop, t fixerTurn) {
	prURL, key := e.prURLOf(ctx, w), workKey(w)
	if t.Held == nil { // a record no build writes: the merge by hand's words are its Why
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: withCarried("fix: "+t.Why, l, prURL, key)})
		return
	}
	h := *t.Held
	msg := h.Attention
	if len(l.Carried) > 0 { // the calls of the loop's earlier cycles stay yours
		msg = withCarried(strings.TrimSuffix(msg, "."), l, prURL, key)
	}
	c := fixwork.Conflict{}
	if rec, ok := e.cycleParent(w); ok {
		c = rec.conflict()
	}
	branch := e.headRefOf(ctx, w)
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: msg})
	if err := e.writeHeld(w, h); err != nil {
		e.log.Warn("fix lane: record the held merge", "work", w.ID, "err", err)
		e.unholdFiles(ctx, w, h)
		byHand := "fix: " + fixwork.HandRefusedWords(h.Role, key, t.Why, fixwork.MergeByHand(key, branch, c, t.Why))
		e.raiseAgain(ctx, w, withCarried(byHand, e.loopOf(w), prURL, key))
	}
}

// raiseAgain raises msg as PR work w's attention in the place of the one
// its loop's end raised (a new raise by request to magnum, which replaces
// the factory's own attention: magnum's replaceFactoryAttention), the work
// held for you, and alerts you: the drop's words of a held merge, its
// push's, or the merge by hand when its record cannot be written. The
// calls the loop asks stay.
func (e *Engine) raiseAgain(ctx context.Context, w registry.PRWork, msg string) {
	if cur, err := e.reg.PRWorkByID(ctx, w.ID); err == nil && cur.Phase != registry.PRWorkHeld && !registry.PRWorkBusy(cur.Phase) {
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{cur.Phase}, registry.PRWorkHeld, func(u *registry.PRWorkUpdate) {
			u.Set("cycle", max(cur.Cycle, 1))
		}); err != nil {
			e.log.Warn("fix lane: hold a PR work for you", "work", w.ID, "err", err)
		}
	}
	l := e.loopOf(w)
	now := e.now().UTC()
	l.Attention = &loopAttention{Why: msg, Cause: causeNeedsYou, At: now}
	l.recordCalls(now, true)
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record a new attention", "work", w.ID, "err", err)
	}
	e.raiseAttention(ctx, w, l, false)
	e.alert(ctx, w.TaskID, workKey(w)+fixNeedsYouWords+msg)
}

// heldRest is what PR work w's loop's attention says after h's words while
// that attention stands (fixwork.HeldRest: the calls carried and kept);
// ok is false when it is lifted, or says anything else now.
func (e *Engine) heldRest(w registry.PRWork, h fixwork.HeldMerge) (string, bool) {
	l := e.loopOf(w)
	if a := l.Attention; a == nil || !a.Lifted.IsZero() {
		return "", false
	}
	return fixwork.HeldRest(l.Attention.Why, h)
}

// unholdFiles deletes h's ref (by PR work w's id) in the clone that holds
// it and held-merge.diff in w's folder: by the work, never by what the
// record names.
func (e *Engine) unholdFiles(ctx context.Context, w registry.PRWork, h fixwork.HeldMerge) {
	if git := e.mergeGit(); git != nil && filepath.IsAbs(h.Clone) {
		if err := git.UpdateRefDelete(context.WithoutCancel(ctx), h.Clone, factoryHeldRef(w.ID)); err != nil {
			e.log.Warn("fix lane: delete the held merge's ref", "work", w.ID, "err", err)
		}
	}
	if err := os.Remove(e.heldDiffPath(w)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.log.Warn("fix lane: delete held-merge.diff", "work", w.ID, "err", err)
	}
}

// heldDrop is how a held merge goes (dropHeld), passed as a value, never
// read from the drop's words.
type heldDrop int

const (
	// heldDropStale: it went stale, or you dropped it; "merge dropped"
	// takes the place of its words in the loop's attention.
	heldDropStale heldDrop = iota
	// heldDropPushed: GitHub has it; nothing more is said.
	heldDropPushed
	// heldDropClosed: its PR closed or merged; nothing waits on you there,
	// so nothing is raised and nothing alerts, and the work held for you
	// goes back to idle (closedHeld).
	heldDropClosed
)

// staleDrop is how a held merge that went stale on pr (magnum's registry's
// row) goes: heldDropClosed when the PR closed or merged.
func staleDrop(pr store.PR) heldDrop {
	if prClosed(pr.GHState) {
		return heldDropClosed
	}
	return heldDropStale
}

// prClosed reports whether GitHub's state of a PR (store.GH*) is closed or
// merged.
func prClosed(state string) bool { return state == store.GHClosed || state == store.GHMerged }

// closedWords say that a PR in GitHub's state (closed or merged) ended,
// in fixwork.HeldStale's words.
func closedWords(state string) string {
	if state == store.GHMerged {
		return "the PR merged"
	}
	return "the PR closed"
}

// dropHeldMerge drops read, PR work w's held merge, for why: its record
// first, and only the record it read (its bytes: one a push or a hold since
// wrote is left alone, and so are the ref and the file then), then its ref
// and its file. It reports whether it dropped it. How it goes (how) says
// what follows: a merge that was pushed says nothing more; any other drop
// writes fix.held_dropped; then a stale one, while the loop's attention
// still starts with the merge's words, raises "merge dropped"
// (attention.MergeDroppedText) in their place, the calls after them kept,
// and one whose PR closed or merged raises nothing and alerts nothing, its
// work out of held (closedHeld).
func (e *Engine) dropHeldMerge(ctx context.Context, read heldRead, why string, how heldDrop) bool {
	return e.dropHeld(ctx, read, why, how) == nil
}

// errHeldMoved is dropHeld's refusal of a record that is not the one read
// (gone, or written since).
var errHeldMoved = errors.New("the held merge's record changed since it was read")

// dropHeld is dropHeldMerge, which says why it dropped nothing: errHeldMoved,
// or the error of the record's remove (logged here).
func (e *Engine) dropHeld(ctx context.Context, read heldRead, why string, how heldDrop) error {
	w, h := read.w, read.h
	cur, err := os.ReadFile(e.heldPath(w))
	if err != nil || !bytes.Equal(cur, read.raw) {
		return errHeldMoved
	}
	rest, up := e.heldRest(w, h)
	if err := os.Remove(e.heldPath(w)); err != nil {
		e.log.Warn("fix lane: delete the held merge's record", "work", w.ID, "err", err)
		return err
	}
	e.unholdFiles(ctx, w, h)
	delete(e.heldTips, w.ID)
	if how == heldDropPushed {
		return nil
	}
	what := fmt.Sprintf("magnum dropped %s's held merge %s of %s at %s: %s", h.Role, textx.ShortSHA(h.Merge), h.Base, textx.ShortSHA(h.Tip), why)
	e.event(ctx, w.TaskID, "fix.held_dropped", registry.PhaseInfo, workKey(w)+": "+what)
	switch {
	case how == heldDropClosed:
		e.closedHeld(ctx, w, why)
	case up:
		e.raiseAgain(ctx, w, attention.MergeDroppedText(what)+rest)
	}
	return nil
}

// closedHeld moves PR work w, held for you, back to idle once its PR closed
// or merged (why: "the PR closed"), with fix.ended: nothing waits on you on
// a closed PR, so nothing is raised and nothing alerts. A work no longer
// held is left alone.
func (e *Engine) closedHeld(ctx context.Context, w registry.PRWork, why string) {
	err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkHeld}, registry.PRWorkIdle, nil)
	switch {
	case errors.Is(err, registry.ErrConflict):
		return
	case err != nil:
		e.log.Warn("fix lane: end the hold of a closed PR's work", "work", w.ID, "err", err)
		return
	}
	e.event(ctx, w.TaskID, "fix.ended", registry.PhaseInfo, fmt.Sprintf("%s: %s: the fix loop held for you ends, and nothing of it waits on you",
		workKey(w), why))
}

// healClosedHeld moves back to idle each of held, the works held for you as
// the tick read them, that a build before closedHeld left held on a PR that
// closed or merged (the switch day's sandbox PR's, held with "merge dropped"
// after its close): its PR closed or merged in magnum's registry, and no
// held merge's record (closedHeld). A work with a record goes by its drop
// (tendHeldMerges) and one whose turn waits for its settle by its settle; a
// work on an open PR, and one magnum's registry cannot read now, stay held.
func (e *Engine) healClosedHeld(ctx context.Context, held []registry.PRWork) {
	for _, w := range held {
		if _, err := os.Stat(e.heldPath(w)); !errors.Is(err, fs.ErrNotExist) || e.settleDue(w) {
			continue
		}
		ci, err := e.heldCI(ctx, PRRef{Repo: w.Repo, Number: w.Number})
		if err != nil || !ci.Found || !prClosed(ci.PR.GHState) {
			continue
		}
		e.closedHeld(ctx, w, closedWords(ci.PR.GHState))
	}
}

// dropHeldRequest drops the merge of PR p's parent that the factory holds
// for your y (`magnum merge-parent --drop`, MergeParentPayload's Drop; the
// engine's dropHeldRequest): its record, ref and held-merge.diff go
// (dropHeldMerge), fix.held_dropped says so, and "merge dropped" takes the
// place of "merge ready" in the PR's attention (the calls after it kept),
// as magnum's drop does. It is refused while the PR's fix loop is at work,
// as magnum refuses while a round holds the PR (the push of the held merge
// itself, in phase pushing, in its own words), and when the factory holds
// no merge for it; a dry run says what it would drop and drops nothing. A
// record that changed since its read asks you to ask again; one whose
// remove fails says so and that the log says why, since a second ask fails
// the same way.
func (e *Engine) dropHeldRequest(ctx context.Context, p MergeParentPayload) (string, error) {
	label := prLabel(p.PRRef)
	w, err := e.reg.PRWorkOf(ctx, p.Repo, p.Number)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return "", fmt.Errorf("%s: the factory holds no merge of its parent", label)
	case err != nil:
		return "", err
	}
	read, ok := e.heldMergeOf(w)
	switch {
	case w.Phase == registry.PRWorkPushing && ok:
		return "", fmt.Errorf("%s: the factory pushes %s already: nothing dropped", label, fixwork.HeldMergeWords(read.h))
	case registry.PRWorkBusy(w.Phase):
		return "", fmt.Errorf("a fix loop is at work on %s (%s, cycle %d): ask again after it ends", label, w.Phase, w.Cycle)
	case !ok:
		return "", fmt.Errorf("%s: the factory holds no merge of its parent", label)
	}
	h := read.h
	what := fmt.Sprintf("the held merge %s of %s at %s on %s", textx.ShortSHA(h.Merge), h.Base, textx.ShortSHA(h.Tip), label)
	if p.DryRun {
		return "dry run: would drop " + what, nil
	}
	switch err := e.dropHeld(ctx, read, "dropped by magnum merge-parent --drop", heldDropStale); {
	case errors.Is(err, errHeldMoved):
		return "", fmt.Errorf("%s: the held merge changed meanwhile; nothing dropped, ask again", label)
	case err != nil: // asking again fails the same way: the stop's failed clear's words (the review of T7b, its P3-2)
		return "", fmt.Errorf("%s: the record of its held merge could not be removed: nothing dropped, the merge stays held "+
			"(the factory's log says why)", label)
	}
	return "dropped " + what + ": nothing was pushed", nil
}

// heldNow is what PR work w's held merge h is checked against (HeldStale),
// as magnum's registry has the PR now (ci: FixCI's read) and its owner row:
// whose it is and the fix identity of the repository's fixer now, with d,
// GitHub's Details of the PR (has: read). ok is false when the owner row
// cannot be read: nothing is said stale then.
func (e *Engine) heldNow(ctx context.Context, w registry.PRWork, ci FixCIPR, d github.PRDetails, has bool) (fixwork.HeldNow, bool) {
	now := fixwork.HeldNow{Repo: w.Repo, PR: ci.PR, Details: d, Has: has}
	o, ok, err := e.d.Fixes.FixOwner(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	switch {
	case err != nil:
		e.log.Info("fix lane: magnum's owner row of a PR with a held merge", "work", w.ID, "err", err)
		return now, false
	case !ok:
		now.NotYours = "magnum fixes the PR: its registry has no owner row that names the factory"
	case !o.Factory():
		now.NotYours = "magnum's owner row of the PR names " + o.Owner
	}
	if watch := e.cfg.WatchFor(w.Repo); watch != nil {
		if role, why := e.fixerRoleOf(watch, w.Repo); why == "" {
			now.Identity = role.Identity
		}
	}
	return now, true
}

// heldTipDue reports whether PR work w's held merge's base tip is due a
// read on GitHub at the tick (no more often than magnum's poll interval, a
// minute without one), and notes the read.
func (e *Engine) heldTipDue(w registry.PRWork) bool {
	every := e.cfg.Daemon.PollInterval.Duration
	if every <= 0 {
		every = time.Minute
	}
	now := e.now()
	if last, ok := e.heldTips[w.ID]; ok && now.Sub(last) < every {
		return false
	}
	e.heldTips[w.ID] = now
	return true
}

// prDetails is GitHub's Details of PR work w's PR as its poll identity
// reads them, ok false when they cannot be read (no reader, below the
// floor, a read that failed, a PR the answer does not hold).
func (e *Engine) prDetails(ctx context.Context, w registry.PRWork) (github.PRDetails, bool) {
	as := e.pollIdentity(w)
	if e.d.Details == nil || as == "" {
		return github.PRDetails{}, false
	}
	if _, low := e.threadsLow(ctx, w); low {
		return github.PRDetails{}, false
	}
	owner, name, _ := strings.Cut(w.Repo, "/")
	d, found, err := e.d.Details.Details(ctx, as, owner, name, w.Number)
	if err != nil {
		e.log.Info("fix lane: the PR's details on GitHub for a held merge", "work", w.ID, "err", err)
		return github.PRDetails{}, false
	}
	return d, found
}

// errNoMagnumRegistry is FixCI's NoRegistry as the held merge's checks
// take it: magnum's registry file does not exist, which says nothing of
// the PR (never a PR row that is gone), so no held merge is dropped for it.
var errNoMagnumRegistry = errors.New("its file does not exist")

// heldCI is FixCI's read of PR ref for the checks of the merge the factory
// holds for it: an answer that magnum's registry file does not exist is
// errNoMagnumRegistry, which the callers take as a read that failed (the
// merge kept), never as a PR row that is gone (the merge dropped).
func (e *Engine) heldCI(ctx context.Context, ref PRRef) (FixCIPR, error) {
	ci, err := e.d.Fixes.FixCI(ctx, ref, nil)
	if err == nil && ci.NoRegistry {
		return ci, errNoMagnumRegistry
	}
	return ci, err
}

// heldMergesRead are the merges the factory holds for your y, as their
// records read now: of the PR works no loop is at work on (a held merge's
// push, in phase pushing, is its job's).
func (e *Engine) heldMergesRead(ctx context.Context) []heldRead {
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		e.log.Warn("fix lane: read the PR works for their held merges", "err", err)
		return nil
	}
	var out []heldRead
	for _, w := range rows {
		if read, ok := e.heldMergeOf(w); ok {
			out = append(out, read)
		}
	}
	return out
}

// tendHeldMerges is the tick's look at the merges the factory holds
// (heldMergesRead, dropStaleHeldMerges).
func (e *Engine) tendHeldMerges(ctx context.Context) {
	if e.d.Fixes == nil {
		return
	}
	e.dropStaleHeldMerges(ctx, e.heldMergesRead(ctx))
}

// dropStaleHeldMerges looks at each of reads, the held merges as a tick
// read them: one whose PR magnum's registry no longer has is dropped; one
// whose merge is the PR's head in magnum's registry, or on GitHub, went to
// GitHub and is settled as pushed (heldLanded); one that went stale
// (HeldStale: on the registry's row, and on GitHub's Details when they were
// due a read: heldTipDue) is dropped. A record that changed since the read
// is left alone (dropHeldMerge). With magnum's registry file gone every
// held merge is kept, and the log says so once per run.
func (e *Engine) dropStaleHeldMerges(ctx context.Context, reads []heldRead) {
	for _, read := range reads {
		w, h := read.w, read.h
		ci, err := e.heldCI(ctx, PRRef{Repo: w.Repo, Number: w.Number})
		switch {
		case errors.Is(err, errNoMagnumRegistry):
			if !e.heldNoRegistry {
				e.heldNoRegistry = true
				e.log.Warn("fix lane: magnum's registry file does not exist: the factory keeps every merge it holds, and drops none until it "+
					"reads it again", "path", e.d.Layout.DB())
			}
			continue
		case err != nil:
			e.log.Info("fix lane: magnum's registry of a PR with a held merge", "work", w.ID, "err", err)
			continue
		case !ci.Found:
			e.dropHeldMerge(ctx, read, "magnum's registry has no row of the PR", heldDropStale)
			continue
		case strings.EqualFold(ci.PR.HeadSHA, h.Merge):
			e.heldLanded(ctx, read, "the factory's tick")
			continue
		}
		var d github.PRDetails
		has := false
		if e.heldTipDue(w) {
			d, has = e.prDetails(ctx, w)
		}
		if has && strings.EqualFold(d.HeadRefOid, h.Merge) {
			e.heldLanded(ctx, read, "the factory's tick")
			continue
		}
		now, ok := e.heldNow(ctx, w, ci, d, has)
		if !ok {
			continue
		}
		if why := fixwork.HeldStale(h, now); why != "" {
			e.dropHeldMerge(ctx, read, why, staleDrop(ci.PR))
		}
	}
}

// heldLanded settles read, a held merge that found finds as the PR's head
// (a stop cut its push's job after GitHub took it), as pushed (heldPushed),
// never as a merge that went stale.
func (e *Engine) heldLanded(ctx context.Context, read heldRead, found string) {
	e.heldPushed(ctx, read, found)
}

// heldPushed is what follows the push of read's merge, PR work w's held
// merge, after your y (found "": the factory's push; else what found it on
// GitHub: "the push", "P", "the factory's tick", "a fix", "the restart"):
// its record, ref and file go (a record another took on since it was read
// stops a settle found on GitHub), the push noted for its CI (notePushFrom:
// magnum's registry shows the held merge's head until its next poll) and in
// the PR work's pushed heads, its head the merge, and fix.parent_pushed. A
// fix of findings' merge (they wait), or one whose attention asked calls
// after its words, then needs you: the new attention says the findings
// wait for `magnum fix` (f on the screens), the calls kept. Any other ends
// with fix.ended and an alert, the merge's attention lifted by request.
func (e *Engine) heldPushed(ctx context.Context, read heldRead, found string) {
	w, h := read.w, read.h
	rest, up := e.heldRest(w, h)
	if !e.dropHeldMerge(ctx, read, "pushed", heldDropPushed) && found != "" { // another took it on since it was read
		return
	}
	key, short := workKey(w), textx.ShortSHA
	e.notePushFrom(w, h.Merge, h.Head) // fix_ci_push.go: its CI workflow starts after the grace, once magnum's poll saw it
	if cur, err := e.reg.PRWorkByID(ctx, w.ID); err == nil {
		pushed := cur.Pushed
		if !slices.ContainsFunc(pushed, func(p fixwork.CIPush) bool { return p.Head == h.Merge }) { // W1: the factory's pushes
			pushed = append(slices.Clone(pushed), fixwork.CIPush{Head: h.Merge, At: e.now().UTC()})
		}
		if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
			u.Set("head", h.Merge)
			u.Pushed(pushed)
		}); err != nil {
			e.log.Warn("fix lane: record the held merge's push", "work", w.ID, "err", err)
		}
	}
	after := "after your y"
	if found != "" {
		after += ", as " + found + " found it on GitHub"
	}
	why := fmt.Sprintf("magnum pushed %s into %s as %s %s %s: the head is %s", fixwork.HeldMergeWords(h), key, h.Login, workflowsWord, after,
		short(h.Merge))
	e.event(ctx, w.TaskID, "fix.parent_pushed", registry.PhaseInfo, key+": "+why)
	msg := fmt.Sprintf("fix: magnum pushed %s's held merge %s after your y", h.Role, short(h.Merge))
	if h.Findings || up && strings.TrimSpace(rest) != "" {
		if h.Findings {
			msg += fmt.Sprintf("; the findings wait: `magnum fix %s` (f on the screens) runs %s again", key, h.Role)
		}
		if up {
			msg += rest
		}
		e.event(ctx, w.TaskID, "fix.needs_you", registry.PhaseInfo, key+": "+msg)
		e.raiseAgain(ctx, w, msg)
		return
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkHeld}, registry.PRWorkIdle, nil); err != nil &&
		!errors.Is(err, registry.ErrConflict) {
		e.log.Warn("fix lane: end the held merge's loop", "work", w.ID, "err", err)
	}
	if up {
		e.liftHeld(ctx, w)
	}
	e.event(ctx, w.TaskID, "fix.ended", registry.PhaseInfo, key+": the merge of the parent ends: "+why)
	e.alert(ctx, w.TaskID, mergedParentLead+key+": "+why)
}

// liftHeld asks magnum to lift the attention PR work w's loop raised for
// its held merge, by request in its words, and records it lifted: the
// merge is on GitHub, and nothing waits on you.
func (e *Engine) liftHeld(ctx context.Context, w registry.PRWork) {
	l := e.loopOf(w)
	a := l.Attention
	if a == nil || !a.Lifted.IsZero() {
		return
	}
	now := e.now().UTC()
	if _, err := e.askMagnum(ctx, fixwork.ReqFixAttention, fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Cause: a.Cause, Why: a.Why,
		At: now}); err != nil {
		e.event(ctx, w.TaskID, "fix.attention", registry.PhaseFail, fmt.Sprintf("%s: magnum could not be asked to lift the PR's attention, "+
			"whose held merge is on GitHub (%v): it stands until `magnum fix --done`", workKey(w), err))
		return
	}
	a.Lifted = now
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record a lifted attention", "work", w.ID, "err", err)
	}
}

// heldBlocksFix refuses a fix of PR work w (pr; a fix, a CI fix, a decide's
// loop, a queued fix's start) while the factory holds a merge of its
// parent: its fixer would merge the base again over the held merge (the
// engine's heldBlocksFix, J3). A held merge magnum's registry has as the
// PR's head already is settled as pushed (heldLanded) and the fix goes on;
// one that went stale as the registry shows it, with no GitHub read, is
// dropped (as P drops it) and the fix goes on, since an autofix refused
// for it would never be tried again. Only a held merge that is neither
// refuses. acted says it settled or dropped one, so the caller reads the
// work again. With magnum's registry file gone it refuses as on a read that
// failed (heldCI), the merge kept.
func (e *Engine) heldBlocksFix(ctx context.Context, w registry.PRWork, pr PRRef) (acted bool, err error) {
	read, ok := e.heldMergeOf(w)
	if !ok || e.d.Fixes == nil {
		return false, nil
	}
	label, h := prLabel(pr), read.h
	ci, err := e.heldCI(ctx, pr)
	switch {
	case err != nil:
		return false, fmt.Errorf("magnum's registry cannot read %s (%w), whose merge the factory holds for your y: nothing was done; ask again", label, err)
	case !ci.Found:
		return e.dropHeldMerge(ctx, read, "magnum's registry has no row of the PR", heldDropStale), nil
	case strings.EqualFold(ci.PR.HeadSHA, h.Merge):
		e.heldLanded(ctx, read, "a fix")
		return true, nil
	}
	if now, ok := e.heldNow(ctx, w, ci, github.PRDetails{}, false); ok {
		if why := fixwork.HeldStale(h, now); why != "" {
			return e.dropHeldMerge(ctx, read, why, staleDrop(ci.PR)), nil
		}
	}
	return false, fmt.Errorf("%s: the factory holds %s for your y: `magnum merge-parent %s` (P on the screens) pushes it first, and a push of "+
		"yours to the branch drops it; a fix now would merge the base again over it", label, fixwork.HeldMergeWords(h), label)
}

// sweepHeldMerges removes, at the factory's start, what a hold wrote that
// no record names (a crash between the hold and its record, or a record
// that went while its files stayed): a ref under refs/magnum/factory-held/
// in the main clones the fix checkouts use (and the records name) goes
// unless its PR work's record names that clone, and a held-merge.diff in a
// PR work's folder goes unless that folder's record names it. A record that
// does not read keeps its work's refs and file, and a registry that cannot
// say removes nothing. A work with no record whose loop is at work on a
// turn that settled with the hold in it (turnHold: a restart between the
// turn and the record, which the next daemon writes as it goes on from the
// turn) keeps the ref and the file the turn's hold names. It lists no ref
// under magnum's refs/magnum/held/ and touches no file of magnum's reviews
// directory.
func (e *Engine) sweepHeldMerges(ctx context.Context) {
	git := e.mergeGit()
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		e.log.Warn("fix lane: read the PR works for the held merges' sweep", "err", err)
		return
	}
	records := map[int64]string{} // the clone each record names ("" for one that does not read)
	spared := map[string]bool{}   // the held-merge.diff files a turn's hold names, its record not written yet
	var clones []string
	for _, w := range rows {
		raw, err := os.ReadFile(e.heldPath(w))
		switch {
		case err == nil:
			h, _ := fixwork.ParseHeldMerge(string(raw))
			records[w.ID] = h.Clone
			clones = append(clones, h.Clone)
		case !errors.Is(err, fs.ErrNotExist):
			records[w.ID] = ""
		default:
			if h, ok := e.turnHold(w); ok {
				records[w.ID] = h.Clone
				clones = append(clones, h.Clone)
				spared[h.Diff] = true
			}
		}
		if e.d.Copies != nil {
			if clone, err := e.d.Copies.FixClone(ctx, w); err == nil {
				clones = append(clones, clone)
			}
		}
	}
	if git != nil {
		clones = slices.DeleteFunc(clones, func(d string) bool { return !filepath.IsAbs(d) })
		slices.Sort(clones)
		for _, dir := range slices.Compact(clones) {
			e.sweepHeldRefs(ctx, git, dir, records)
		}
	}
	e.sweepHeldFiles(spared)
}

// turnHold is the merge PR work w's turn holds (fixerTurn.Held) when the
// turn settled with the hold in it and its loop is still at work on it: a
// restart came between mergeHeld's turn and heldEnd's record, and the next
// daemon goes on from the turn (afterSettle: heldEnd), which writes the
// record. false for any other turn, and for a loop that ended (a crash after
// the loop's end and before the record leaves no record for P: the sweep
// removes its ref and file, and P plans a new merge).
func (e *Engine) turnHold(w registry.PRWork) (fixwork.HeldMerge, bool) {
	if !registry.PRWorkBusy(w.Phase) {
		return fixwork.HeldMerge{}, false
	}
	t, ok, err := e.readTurn(w)
	if err != nil || !ok || t.State != turnSettled || t.Outcome != settledMergeHeld || t.Held == nil || t.Cycle != w.Cycle {
		return fixwork.HeldMerge{}, false
	}
	return *t.Held, true
}

// sweepHeldRefs deletes the refs under refs/magnum/factory-held/ of dir
// that no record (records: by pr_work id, the clone it names) names in dir.
func (e *Engine) sweepHeldRefs(ctx context.Context, git MergeGit, dir string, records map[int64]string) {
	refs, err := git.RefsUnder(ctx, dir, factoryHeldPrefix)
	if err != nil {
		return // a clone that is gone: nothing to sweep
	}
	for _, ref := range refs {
		id, err := strconv.ParseInt(strings.TrimPrefix(ref, factoryHeldPrefix), 10, 64)
		if clone, ok := records[id]; err == nil && ok && (clone == "" || clone == dir) {
			continue
		}
		if err := git.UpdateRefDelete(ctx, dir, ref); err != nil {
			e.log.Warn("fix lane: delete a held ref no record names", "clone", dir, "ref", ref, "err", err)
			continue
		}
		e.log.Info("fix lane: deleted a held ref no record names", "clone", dir, "ref", ref)
	}
}

// sweepHeldFiles removes each held-merge.diff in a PR work's folder whose
// record (held-merge.json beside it) is gone or names another diff; one
// beside a record that does not read stays, and so does one a turn's hold
// names before its record is written (spared).
func (e *Engine) sweepHeldFiles(spared map[string]bool) {
	files, err := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(e.d.Layout.FactoryPRWork("o/r", 1)))), "*", "*", "*",
		fixwork.HeldMergeFile))
	if err != nil {
		return
	}
	for _, path := range files {
		if spared[path] {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), heldMergeFile))
		switch {
		case err == nil:
			if h, ok := fixwork.ParseHeldMerge(string(raw)); !ok || h.Diff == path {
				continue
			}
		case !errors.Is(err, fs.ErrNotExist):
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("fix lane: remove a held-merge.diff no record names", "path", path, "err", err)
		}
	}
}

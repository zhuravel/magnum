package factory

// The fixers' kept commits: their record and their prune. A claim's switch
// and a release keep the commits of a fix checkout's HEAD on no remote under
// refs/magnum/factory-kept/<N>/<sha> of the main clone, so no fixer's work
// is lost silently (the engine owner's T3b rulings 1 and 2), and so does the
// end of a carry. The factory records each on the PR's work (DECISIONS "A
// stop names the commit it kept"): the look's ledger lists it
// (fixwork.Ledger.Kept) and a fix.kept event under the PR's key says it
// (noteKept), so the stop's answer, `magnum factory status` and the PR's card
// name the ref and the git command that takes the commits. Nothing needs
// them once their PR closed or merged and you had the time its saves are
// kept for (slots.SaveKeep, 14 days) to look, counted from the later of the
// two, the PR's end and the keep: then they go, with an event that names
// them, and their records with them. The same hourly pass
// holds each ledger's list to the clone's refs (syncKept): the record of a
// ref you deleted goes, so does one whose commit the PR's head holds by
// now, and a ref with no record is adopted with its count and kind read
// from git; a record whose clone moved names the clone's new path.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// fixKeptKeep is how long a PR's kept commits stay after it closed or
// merged, and after their keep: as long as the saves of its checkouts.
const fixKeptKeep = slots.SaveKeep

// pruneKept deletes the kept commit refs whose keep is fixKeptKeep old
// (keptRefDue) of each PR with fix work that closed or merged fixKeptKeep or
// longer ago, as magnum's registry says
// (Magnum.PRStates; a PR it cannot read keeps them), at most once per
// pruneEvery, with a fix.kept_pruned event per PR that names how many and
// where. A read of the fix work or of magnum's registry that fails, and a
// clone the copies cannot reach, keep them, logged. The same pass, after
// its deletes, holds each PR's ledger to the refs its clone has (syncKept,
// with the PR's head as magnum's registry has it).
func (e *Engine) pruneKept(ctx context.Context, now time.Time) {
	if e.d.Copies == nil || e.d.Magnum == nil || !e.keptPruned.IsZero() && now.Sub(e.keptPruned) < pruneEvery {
		return
	}
	e.keptPruned = now
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		e.log.Warn("prune the fixers' kept commits: read the PRs' fix work", "err", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	refs := make([]PRRef, len(rows))
	for i, w := range rows {
		refs[i] = PRRef{Repo: w.Repo, Number: w.Number}
	}
	states, err := e.d.Magnum.PRStates(ctx, refs)
	if err != nil {
		e.log.Warn("prune the fixers' kept commits: read the PRs in magnum's registry", "err", err)
		return
	}
	before := newKeptPass(now)
	for i, w := range rows {
		e.pruneKeptOf(ctx, before, w, states[refs[i]])
	}
	pass := newKeptPass(now)
	for i, w := range rows { // after every delete: a clone's refs are listed once for all its PRs
		e.syncKept(ctx, pass, w, states[refs[i]].Head)
	}
}

// pruneKeptOf is pruneKept for PR work w, whose PR is st in magnum's
// registry: its kept refs that are due (keptRefDue) go once the PR closed or
// merged fixKeptKeep or longer ago.
func (e *Engine) pruneKeptOf(ctx context.Context, p *keptPass, w registry.PRWork, st PRState) {
	at, how := closedAt(st)
	if at.IsZero() || p.now.Sub(at) < fixKeptKeep {
		return
	}
	clone := e.keptCloneOf(ctx, p, w)
	refs, ok := e.keptRefsIn(ctx, p, clone, w)
	if !ok {
		return
	}
	due := slices.DeleteFunc(slices.Clone(refs), func(ref string) bool { return !e.keptRefDue(ctx, p, w, clone, ref, st.Head) })
	if len(due) == 0 {
		return
	}
	gone, err := e.d.Copies.PruneFixKept(ctx, clone, due)
	if err != nil {
		e.log.Warn("prune the fixers' kept commits", "pr", workKey(w), "err", err)
	}
	if len(gone) > 0 {
		e.event(ctx, w.TaskID, "fix.kept_pruned", registry.PhaseInfo, fmt.Sprintf("%s: deleted its %d kept commit ref(s) under %s%d/: the "+
			"PR %s on %s, and both that and the keep are at least 14 days old", workKey(w), len(gone), fixKeptPrefix, w.Number, how,
			at.Local().Format("Jan 2")))
	}
}

// keptRefDue reports whether the kept ref of PR work w in clone, whose PR
// ended fixKeptKeep ago, may go: its record's stay (fixwork.KeptCommit.Since)
// is as old. A record with no time starts its stay at this pass (syncKept),
// and so does a ref with no record, which the pass adopts; but one whose
// commit head, the PR's head, or a remote holds keeps nothing, and goes.
func (e *Engine) keptRefDue(ctx context.Context, p *keptPass, w registry.PRWork, clone, ref, head string) bool {
	if i := slices.IndexFunc(w.Ledger.Kept, func(k fixwork.KeptCommit) bool { return k.Ref == ref }); i >= 0 {
		since := w.Ledger.Kept[i].Since()
		return !since.IsZero() && p.now.Sub(since) >= fixKeptKeep
	}
	now, ok := e.keptNow(ctx, w, clone, ref, head)
	return ok && now.Commits == 0
}

// closedAt is when the PR st closed or merged, and which; zero for an open
// PR or one magnum's registry does not have.
func closedAt(st PRState) (time.Time, string) {
	switch {
	case st.GHState == store.GHMerged && st.MergedAt != nil:
		return *st.MergedAt, "merged"
	case st.GHState == store.GHClosed && st.ClosedAt != nil:
		return *st.ClosedAt, "closed"
	}
	return time.Time{}, ""
}

// noteKept records, on the loop, the commits a claim, a move, a release or
// the end of a carry of PR work w kept under refs of its main clone: the
// look's ledger lists them (fixwork.Ledger.Kept), which `magnum factory
// status` and the PR's card read, and one fix.kept event under the PR's key
// says each in the words the stop's answer says it in
// (fixwork.KeptCommit.Words: the ref, the clone, how long it stays and the
// git command that takes the commits). A ref the ledger lists already is
// said no second time (AddKept: a move's guard and the end of its carry
// keep the same head under the same ref). Work whose row is gone (its PR's
// fix work ended for good) or does not read keeps the events alone.
func (e *Engine) noteKept(ctx context.Context, w registry.PRWork, kept []fixwork.KeptCommit) {
	if len(kept) == 0 {
		return
	}
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil {
		if !errors.Is(err, registry.ErrNotFound) {
			e.log.Warn("fix lane: record the kept commits", "work", w.ID, "err", err)
		}
		e.keptEvents(ctx, w, kept)
		return
	}
	l := cur.Ledger
	added, changed := l.AddKept(kept...)
	e.keptEvents(ctx, w, added)
	if !changed {
		return
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		e.log.Warn("fix lane: record the kept commits", "work", w.ID, "err", err)
	}
}

// keptEvents writes one fix.kept event under PR work w's key for each of
// kept, in its own words.
func (e *Engine) keptEvents(ctx context.Context, w registry.PRWork, kept []fixwork.KeptCommit) {
	for _, k := range kept {
		e.event(ctx, w.TaskID, "fix.kept", registry.PhaseInfo, workKey(w)+": "+k.Words())
	}
}

// keptAfter is a job's note, off the loop, of the commits a move of PR work
// w's checkout kept: only the loop writes a PR's ledger, so the note waits
// for the next tick (noteKeptAfter).
func (e *Engine) keptAfter(w registry.PRWork, kept []fixwork.KeptCommit) {
	if len(kept) == 0 {
		return
	}
	e.fixKeptMu.Lock()
	defer e.fixKeptMu.Unlock()
	e.fixKeptNotes = append(e.fixKeptNotes, keptNote{w: w, kept: kept})
}

// keptNote is what keptAfter left the loop: PR work w and the commits kept.
type keptNote struct {
	w    registry.PRWork
	kept []fixwork.KeptCommit
}

// noteKeptAfter records, on the loop, what the jobs off it noted since the
// last tick (keptAfter).
func (e *Engine) noteKeptAfter(ctx context.Context) {
	e.fixKeptMu.Lock()
	notes := e.fixKeptNotes
	e.fixKeptNotes = nil
	e.fixKeptMu.Unlock()
	for _, n := range notes {
		e.noteKept(ctx, n.w, n.kept)
	}
}

// keptClause says the commits a stop kept after the stop's own words: "; 1
// commit on no remote is kept as <ref> in <clone> until 14 days after the PR
// closes: `git -C <clone> cherry-pick <sha>` takes it" for each; "" for
// none, so a stop that kept nothing names no commit.
func keptClause(kept []fixwork.KeptCommit) string {
	var b strings.Builder
	for _, k := range kept {
		b.WriteString("; " + k.Words())
	}
	return b.String()
}

// keptPass is one pass over the PRs' fix work, at now: a repository's main
// clone is looked up once and a clone's kept refs are listed once, for every
// PR of it.
type keptPass struct {
	now    time.Time
	clones map[string]string   // a repository's main clone, "" for none
	refs   map[string][]string // a clone's kept refs, every PR's
	silent map[string]bool     // the clones that say nothing of theirs
	gone   map[string]bool     // the silent ones that are not there
}

func newKeptPass(now time.Time) *keptPass {
	return &keptPass{now: now.UTC(), clones: map[string]string{}, refs: map[string][]string{}, silent: map[string]bool{}, gone: map[string]bool{}}
}

// syncKept holds PR work w's list of kept commits to what its main clone
// has, so the list names the commits that are there and that the PR lacks:
//
//   - a record whose clone is not there any more, and whose ref the
//     repository's present clone has, names the present clone (keptMoved: you
//     moved the clone's folder);
//   - a record whose ref the clone no longer has goes (the prune's delete, or
//     your `git update-ref -d` once you looked);
//   - a record whose commit carries nothing more that nothing else holds goes
//     (keptNow: head, the PR's head as magnum's registry has it, holds it, or
//     a remote does: a carry's held head once the factory pushed the merge
//     that holds it); its ref stays for the prune;
//   - a kept ref with no record is adopted, its count and kind read from git,
//     with no time of a keep and the pass's as when it was found, and a
//     fix.kept event says it once: what a build that recorded nothing kept,
//     a keep whose daemon stopped between the ref and its note, and a fix
//     claim that still ran at the daemon's stop;
//   - a record with neither time (an older build's adoption) counts as found
//     at this pass, so its stay ends (keptRefDue).
//
// A clone that is not there (a drive unplugged) or does not read says
// nothing of its refs: their records stay and nothing is adopted. A PR whose
// claim or move runs off the loop is left for the next pass (keptAsideNow).
func (e *Engine) syncKept(ctx context.Context, p *keptPass, w registry.PRWork, head string) {
	if e.keptAsideNow(w.ID) {
		return
	}
	moved := e.keptMoved(ctx, p, w)
	w.Ledger.Kept = keptInClone(w.Ledger.Kept, moved)
	gone := e.keptGone(ctx, p, w, head)
	found := e.keptFound(ctx, p, w, head)
	undated := slices.ContainsFunc(w.Ledger.Kept, func(k fixwork.KeptCommit) bool { return k.Since().IsZero() })
	if len(moved) == 0 && len(gone) == 0 && len(found) == 0 && !undated {
		return
	}
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil {
		return
	}
	l := cur.Ledger
	l.Kept = keptInClone(l.Kept, moved)
	dropped := l.DropKept(gone)
	added, changed := l.AddKept(found...)
	dated := l.DateKept(p.now)
	if len(moved) == 0 && !dropped && !changed && !dated {
		return
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		e.log.Warn("fix lane: hold the kept commits to the clone's refs", "work", w.ID, "err", err)
		return
	}
	e.keptEvents(ctx, w, added)
}

// keptAsideNow reports whether a claim of PR work id or a step of a merge
// off the loop (a move of its checkout) may have kept a commit the loop has
// not recorded yet: it runs, or what it kept waits for the loop to take it.
// The pass would adopt the ref first, say it with git's count and no time,
// and the keep's own note would then take the record's place without a word.
func (e *Engine) keptAsideNow(id int64) bool {
	e.claimMu.Lock()
	run := e.fixClaims[id]
	e.claimMu.Unlock()
	claim := run != nil && (!run.ended() || len(run.fix.Kept) > 0) // what it kept waits for claimKept
	e.parentMu.Lock()
	step := e.parentSteps[id] > 0 // one its loop's end stopped included
	e.parentMu.Unlock()
	if claim || step {
		return true
	}
	e.fixKeptMu.Lock() // after the steps: a step notes what it kept before it ends
	defer e.fixKeptMu.Unlock()
	return slices.ContainsFunc(e.fixKeptNotes, func(n keptNote) bool { return n.w.ID == id })
}

// keptMoved are the kept commits of PR work w whose clone is not there any
// more and whose ref the repository's present clone has, by ref: the
// present clone of each. The ref names its commit, so it is the same keep. A
// clone that is there but does not read moves nothing, and so does a ref the
// present clone lacks (a drive unplugged).
func (e *Engine) keptMoved(ctx context.Context, p *keptPass, w registry.PRWork) map[string]string {
	var moved map[string]string
	for _, k := range w.Ledger.Kept {
		if _, ok := e.keptRefsIn(ctx, p, k.Clone, w); ok || !p.gone[k.Clone] {
			continue
		}
		clone := e.keptCloneOf(ctx, p, w)
		if refs, ok := e.keptRefsIn(ctx, p, clone, w); !ok || !slices.Contains(refs, k.Ref) {
			continue
		}
		if moved == nil {
			moved = map[string]string{}
		}
		moved[k.Ref] = clone
		e.log.Info("fix lane: a kept commit's clone moved", "pr", workKey(w), "ref", k.Ref, "from", k.Clone, "to", clone)
	}
	return moved
}

// keptInClone is kept with the clone of each ref moved names, in a list of
// its own.
func keptInClone(kept []fixwork.KeptCommit, moved map[string]string) []fixwork.KeptCommit {
	if len(moved) == 0 {
		return kept
	}
	kept = slices.Clone(kept)
	for i, k := range kept {
		kept[i].Clone = cmp.Or(moved[k.Ref], k.Clone)
	}
	return kept
}

// keptCloneOf is the present main clone of PR work w's repository, "" for
// none, looked up once a pass.
func (e *Engine) keptCloneOf(ctx context.Context, p *keptPass, w registry.PRWork) string {
	clone, seen := p.clones[w.Repo]
	if !seen {
		clone, _ = e.d.Copies.FixClone(ctx, w) // no clone yet, or no watch covers the repository: nothing to read
		p.clones[w.Repo] = clone
	}
	return clone
}

// keptGone are the refs of PR work w's records that leave its ledger
// (syncKept): the ones their clone no longer has, and the ones whose commit
// carries nothing more that nothing else holds. A clone that says nothing,
// and a ref that does not read, keep their records.
func (e *Engine) keptGone(ctx context.Context, p *keptPass, w registry.PRWork, head string) (gone []string) {
	for _, k := range w.Ledger.Kept {
		refs, ok := e.keptRefsIn(ctx, p, k.Clone, w)
		if !ok {
			continue
		}
		if !slices.Contains(refs, k.Ref) {
			gone = append(gone, k.Ref)
			continue
		}
		if now, ok := e.keptNow(ctx, w, k.Clone, k.Ref, head); ok && now.Commits == 0 {
			gone = append(gone, k.Ref)
		}
	}
	return gone
}

// keptFound are the kept commits of PR work w that its main clone has under
// a ref and its ledger does not list (syncKept), as git says them now: the
// ones that still carry a commit nothing else holds. None for a repository
// with no clone, or a clone that says nothing.
func (e *Engine) keptFound(ctx context.Context, p *keptPass, w registry.PRWork, head string) (found []fixwork.KeptCommit) {
	clone := e.keptCloneOf(ctx, p, w)
	refs, ok := e.keptRefsIn(ctx, p, clone, w)
	if !ok {
		return nil
	}
	for _, ref := range refs {
		if slices.ContainsFunc(w.Ledger.Kept, func(k fixwork.KeptCommit) bool { return k.Ref == ref }) {
			continue
		}
		if now, ok := e.keptNow(ctx, w, clone, ref, head); ok && now.Commits > 0 {
			now.Found = p.now
			found = append(found, now)
		}
	}
	return found
}

// keptRefsIn lists PR work w's kept refs in main clone clone, from the
// pass's one listing of the clone; ok is false for a clone that says
// nothing of them (none named, not there, or its refs do not read).
func (e *Engine) keptRefsIn(ctx context.Context, p *keptPass, clone string, w registry.PRWork) (mine []string, ok bool) {
	if clone == "" || p.silent[clone] {
		return nil, false
	}
	all, seen := p.refs[clone]
	if !seen {
		refs, there, err := e.d.Copies.FixKeptRefs(ctx, clone)
		if err != nil {
			e.log.Warn("fix lane: read a clone's kept commit refs", "pr", workKey(w), "err", err)
		}
		if err != nil || !there {
			p.silent[clone], p.gone[clone] = true, err == nil
			return nil, false
		}
		p.refs[clone], all = refs, refs
	}
	return keptRefsOf(all, w.Number), true
}

// keptRefsOf are the kept refs of PR number among refs
// (refs/magnum/factory-kept/<number>/*).
func keptRefsOf(refs []string, number int) (mine []string) {
	prefix := fixKeptPrefix + strconv.Itoa(number) + "/"
	for _, ref := range refs {
		if strings.HasPrefix(ref, prefix) {
			mine = append(mine, ref)
		}
	}
	return mine
}

// keptNow is the kept commit under ref of clone as git has it now
// (Copies.FixKeptRead): Commits 0 says that head, a remote or another of
// magnum's refs holds the commit. ok is false for a ref that does not read,
// logged, which decides nothing.
func (e *Engine) keptNow(ctx context.Context, w registry.PRWork, clone, ref, head string) (now fixwork.KeptCommit, ok bool) {
	now, err := e.d.Copies.FixKeptRead(ctx, clone, ref, head)
	if err != nil {
		e.log.Warn("fix lane: read a kept commit", "pr", workKey(w), "ref", ref, "err", err)
		return fixwork.KeptCommit{}, false
	}
	return now, true
}

// PruneFixKept deletes the kept commit refs refs (fixKeptRef) of the main
// clone clone and returns the ones it deleted, with an error too.
func (c *copySet) PruneFixKept(ctx context.Context, clone string, refs []string) (gone []string, err error) {
	for _, ref := range refs {
		if err := c.git.UpdateRefDelete(ctx, clone, ref); err != nil {
			return gone, err
		}
		gone = append(gone, ref)
	}
	return gone, nil
}

// FixKeptRefs lists the kept commit refs of every PR in the main clone
// clone (refs/magnum/factory-kept/*); ok is false when the clone is not
// there, which says nothing of them.
func (c *copySet) FixKeptRefs(ctx context.Context, clone string) (refs []string, ok bool, err error) {
	if clone == "" || !fsx.Exists(clone) {
		return nil, false, nil
	}
	refs, err = c.git.RefsUnder(ctx, clone, fixKeptPrefix)
	if err != nil {
		return nil, false, err
	}
	return refs, true, nil
}

// FixKeptRead reads the kept commit under ref of the main clone clone as
// git has it now, for the hourly pass (Engine.syncKept): its commit, how
// many commits it carries that nothing else holds (on no remote, on no
// magnum ref but the kept ones, and not in head, the PR's head as magnum's
// registry has it; no head, and one the clone does not have yet, are passed
// over, and nothing is fetched), and whether it is a merge. Commits 0 says
// that the PR's head, a remote or another magnum ref holds the commit now.
// The record has no time: nothing says when the ref was made.
func (c *copySet) FixKeptRead(ctx context.Context, clone, ref, head string) (fixwork.KeptCommit, error) {
	sha, err := c.git.RevParse(ctx, clone, ref)
	if err != nil {
		return fixwork.KeptCommit{}, err
	}
	var known []string
	if len(head) == len(sha) { // a full commit id, as the registry keeps a head
		known = []string{head}
	}
	left, err := c.git.UnpushedBut(ctx, clone, sha, fixKeptPrefix, known...)
	if err != nil {
		return fixwork.KeptCommit{}, err
	}
	k := fixwork.KeptCommit{Ref: ref, SHA: sha, Commits: left, Clone: clone}
	if left == 0 {
		return k, nil
	}
	parents, err := c.git.Parents(ctx, clone, sha)
	if err != nil {
		return fixwork.KeptCommit{}, err
	}
	k.Merge = len(parents) > 1
	return k, nil
}

package factory

// The merge of a PR's parent (DECISIONS "The factory's fix loop merges the
// PR's parent first"; the port of the engine's fix_parent.go, checkFixBase
// and baseConflict). Every fix loop's first cycle merges the PR's parent
// first: after its checkout's claim and the owner row's read, and before
// its fixer's turn, a step off the loop (parentStep, run as WorkMerge in
// the record a restart reads) looks at the base:
//   - the parent is the base GitHub names when the step runs (Details as
//     the watch's poll identity, PRDetails), else magnum's registry's; a PR
//     whose base neither names gets no merge step;
//   - the base is fetched into the checkout's main clone and `git
//     merge-tree` of the head with origin/<base> tells a conflict, which is
//     the fixer's (the prompt names it), from a clean merge;
//   - a head that lacks the base's tip and merges it cleanly is the
//     daemon's merge, on a loop's first cycle only: `git merge-tree`, `git
//     commit-tree` with the head first and the tip second by the fixer
//     App's bot, and a push with a lease on the head (pushMerge: as the App,
//     or with the daemon's own Workflows token for a merge that brings the
//     base's workflow changes, read in a repository of the factory's own
//     on objects hashed again), then the checkout moved to the merge
//     (Copies.MoveFix: a fix copy loads the merged schema) and the push
//     noted for its CI (notePush) and in the PR work's pushed heads;
//   - a gh fixer gets no merge (fix.parent_skipped); a merge the daemon
//     refuses (the branch, Workflows on the App, the PR's own workflow
//     changes, a forged object) leaves the fixer to start without it and
//     goes in the loop's record (ParentRefused), whose end puts it under
//     needs you; a look that fails never blocks the fix
//     (fix.conflict_unchecked).
// A later cycle looks again and names a conflict alone. The step's record
// is parent.json in the PR work's folder (parentRecord), written before
// the push: a restart that finds GitHub at the merge takes it as the
// loop's, one that finds the head the merge was made on makes it again, so
// there is never a second merge on top of the first. Every git call goes
// through gitx (Deps.MergeGit, the *gitx.Client), and a daemon without it
// merges no parent: the fixer starts as before.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// MergeGit is the git the fix lane's merge of a PR's parent runs
// (*gitx.Client has it; Deps.MergeGit): the base's fetch into the main
// clone, the look at the head's merge with its tip (rev-parse, merge-tree,
// is-ancestor), the daemon's merge commit and its push as the fixer App,
// the paths a change touches, the paths two commits have otherwise, a
// first-parent chain's commits, the reads of a merge's workflow files in a
// repository of the factory's own on objects hashed again
// (fixwork.IsolatedGit), a held turn's merge as the local round reads
// it (its parents, its remerge diff and the lines of a change), and a
// merge held for your y (fix_held_merge.go): the ref under
// refs/magnum/factory-held/ that keeps it in the main clone, that ref's
// delete, the refs a start's sweep lists there, and what its push changes
// in the workflow files; and the carry of a push someone else made while a
// cycle held the fixer's commits (fix_carry.go): the PR's head fetched by
// its number into the fix ref, the merge made in a repository of the
// factory's own whose objects are the clone's (IsolatedWrite), and the
// patch ids of the change the local round reviewed and of the same change
// on the moved head.
type MergeGit interface {
	fixwork.IsolatedGit
	IsolatedWrite(ctx context.Context, dir string, fn func(iso string) error) error
	FetchPRInto(ctx context.Context, mainClone string, number int, ref string) (string, error)
	ChangePatchID(ctx context.Context, dir, base, head string) (string, error)
	FetchBranch(ctx context.Context, mainClone, base string) error
	RevParse(ctx context.Context, dir, ref string) (string, error)
	IsAncestor(ctx context.Context, dir, ancestor, rev string) (bool, error)
	MergeConflicts(ctx context.Context, dir, head, base string) ([]string, error)
	MergeTree(ctx context.Context, dir, head, base string) (tree string, conflicts []string, err error)
	CommitTree(ctx context.Context, dir, tree string, parents []string, message string, who gitx.Signature) (string, error)
	ChangedPaths(ctx context.Context, dir, base, head string, pathspecs ...string) ([]string, error)
	ChangedNames(ctx context.Context, dir, base, head string) ([]string, error)
	DifferingPaths(ctx context.Context, dir, a, b string, paths ...string) ([]string, error)
	FirstParentIdentities(ctx context.Context, dir, from, to string) ([]gitx.CommitIdentity, error)
	PushLeaseGitHubAs(ctx context.Context, dir, owner, repo, sha, branch, expect string, env map[string]string) error
	Parents(ctx context.Context, dir, rev string) ([]string, error)
	RemergeFiles(ctx context.Context, dir, merge string) ([]string, error)
	RemergeDiff(ctx context.Context, dir, merge string, paths ...string) (string, error)
	DiffLines(ctx context.Context, dir, base, head string, skip ...string) ([]gitx.FileLines, error)
	PathsDiff(ctx context.Context, dir, a, b string, paths ...string) (string, error)
	UpdateRef(ctx context.Context, dir, ref, sha string) error
	UpdateRefDelete(ctx context.Context, mainClone, ref string) error
	RefsUnder(ctx context.Context, dir, prefix string) ([]string, error)
}

var _ MergeGit = (*gitx.Client)(nil)

// PRDetails reads a PR's details on GitHub as an identity for the fix
// lane's merge of its parent (*ThreadClients has it; Deps.Details): the
// base the PR names (BaseRefName) and that branch's tip now (BaseTipOid,
// never BaseRefOid, the base of the PR's last sync); found is false for a
// PR the answer does not hold.
type PRDetails interface {
	Details(ctx context.Context, name, owner, repo string, number int) (d github.PRDetails, found bool, err error)
}

// FixPushes is the env a push of the fix lane's merge of a PR's parent
// goes out with, as the fixer identity called name (Deps.Pushes; the
// daemon's identities): PushEnv, its App's token (its gh config dir, the
// fixer pane's too); WorkflowsEnv, a token of the daemon's own with
// Workflows write for a merge that brings the base's workflow changes, in
// the push's env alone, never in a file or a pane, and its release after
// the push (identity.App.DaemonPushEnv; identity.ErrWorkflowsNotGranted
// for an App that lacks the permission, ErrNoWorkflowsToken for an
// identity that mints none).
type FixPushes interface {
	PushEnv(ctx context.Context, name string) (map[string]string, error)
	WorkflowsEnv(ctx context.Context, name string) (map[string]string, func(), error)
}

// ErrNoWorkflowsToken is FixPushes.WorkflowsEnv's answer for an identity
// that mints no token of the daemon's own that may write workflows.
var ErrNoWorkflowsToken = errors.New("mints no token that may write workflows")

// The states of a cycle's merge of the parent (parentRecord.State).
const (
	parentNoBase    = "no_base"   // no base known: no merge step
	parentUnchecked = "unchecked" // the look failed (Why): no merge step
	parentLooked    = "looked"    // a conflict (Conflict), or a clean merge with nothing for the daemon to merge
	parentSkipped   = "skipped"   // the head lacks the tip, and the fixer is no fixer App: no merge
	parentRefused   = "refused"   // the daemon would not push its merge (Why)
	parentPushing   = "pushing"   // the daemon's merge (Merge), recorded before its push
	parentMerged    = "merged"    // the daemon's merge pushed, the checkout at it
	parentNothing   = "nothing"   // a merge of the parent by request whose head has the tip already
	parentMoved     = "moved"     // a merge of the parent bound to its y whose base moved since (Why)
	parentGone      = "gone"      // a fix for a conflict alone whose head merges its base cleanly by now
)

// parentFile is the cycle's merge of the parent in the PR work's folder.
const parentFile = "parent.json"

// parentRecord is parent.json: the step of PR work Work's cycle Cycle (Mode
// FixModeMerge for a merge of the parent by request) at Head, the
// checkout's head the claim gave it: the base GitHub named (Base), the
// step's State, the conflict the fixer merges (Conflict), the tip the
// daemon merges (Tip) and its merge commit (Merge, recorded before the
// push), whether it went out with the daemon's Workflows token
// (Workflows), the kept merge of an earlier turn the checkout is at and the
// tip that one merged (Kept, KeptTip: fix_late.go), and the words of a refusal, a look that failed or a
// binding that moved (Why).
type parentRecord struct {
	Work      int64             `json:"work"`
	Cycle     int               `json:"cycle"`
	Mode      string            `json:"mode,omitempty"`
	Head      string            `json:"head"`
	Base      string            `json:"base,omitempty"`
	State     string            `json:"state"`
	Conflict  *fixwork.Conflict `json:"conflict,omitempty"`
	Tip       string            `json:"tip,omitempty"`
	Merge     string            `json:"merge,omitempty"`
	Workflows bool              `json:"workflows,omitempty"`
	Kept      string            `json:"kept,omitempty"`
	KeptTip   string            `json:"kept_tip,omitempty"`
	Why       string            `json:"why,omitempty"`
	At        time.Time         `json:"at"`
}

// merged reports whether the record's merge is the daemon's, on GitHub.
func (r parentRecord) merged() bool { return r.State == parentMerged && r.Merge != "" }

// conflict is the conflict the record's fixer merges, zero for none.
func (r parentRecord) conflict() fixwork.Conflict {
	if r.Conflict == nil {
		return fixwork.Conflict{}
	}
	return *r.Conflict
}

// FixModeMerge is the mode of a fix loop that merges the PR's parent alone
// (fixLoop.Mode; ReqMergeParent), as magnum's engine.FixModeMerge.
const FixModeMerge = "merge"

// fixMergeBy is who starts a merge of the parent (fixLoop.By).
const fixMergeBy = "magnum merge-parent"

// mergeGit is the git the merge of the parent runs (Deps.MergeGit), nil
// for none: then no step runs, and the fixer starts as before.
func (e *Engine) mergeGit() MergeGit { return e.d.MergeGit }

// parentPath is parent.json of PR work w.
func (e *Engine) parentPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), parentFile)
}

// readParent is PR work w's record of its last merge of the parent; false
// when it has none (or one of another work's, or that does not parse).
func (e *Engine) readParent(w registry.PRWork) (parentRecord, bool) {
	b, err := os.ReadFile(e.parentPath(w))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("fix lane: read the merge of the parent", "work", w.ID, "err", err)
		}
		return parentRecord{}, false
	}
	var r parentRecord
	if json.Unmarshal(b, &r) != nil || r.Work != w.ID {
		return parentRecord{}, false
	}
	return r, true
}

// cycleParent is the merge of the parent of PR work w's cycle at work
// (its record of w.Cycle), false for none.
func (e *Engine) cycleParent(w registry.PRWork) (parentRecord, bool) {
	r, ok := e.readParent(w)
	return r, ok && r.Cycle == w.Cycle
}

// writeParent writes record r of job (nil: the loop's own write), unless
// the job was stopped: a stop's removal of the record wins over a write of
// the step it cut (parentMu orders the two).
func (e *Engine) writeParent(w registry.PRWork, job *parentJob, r parentRecord) error {
	e.parentMu.Lock()
	defer e.parentMu.Unlock()
	if job != nil && job.stopped {
		return context.Canceled
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.parentPath(w)), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.parentPath(w), b, 0o600)
}

// dropParent ends PR work w's merge of the parent with its loop: a step
// off the loop is stopped (its commands end with its context, and it
// writes nothing more) and the record goes, so the next loop starts with
// none; so does a carry's job and its record (fix_carry.go).
func (e *Engine) dropParent(w registry.PRWork) {
	e.parentMu.Lock()
	defer e.parentMu.Unlock()
	if job := e.parentJobs[w.ID]; job != nil {
		job.stopped = true
		job.cancel()
		delete(e.parentJobs, w.ID)
	}
	for _, path := range []string{e.parentPath(w), e.carryPath(w)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("fix lane: drop the record of a merge off the loop", "work", w.ID, "path", path, "err", err)
		}
	}
	e.dropMergeAsk(w)    // fix_parent_request.go: a merge by request ends with its loop
	e.dropConflictAsk(w) // fix_parent_conflict.go: and so does a fix of a conflict alone
}

// parentJob is a step of the merge of the parent that runs off the loop
// (parentStep: the look and the daemon's merge; handedStep: the push of a
// fixer's merge `magnum push` handed over): the cycle and head it is of,
// done closed once it ended, cancel to end it, stopped once its loop ended
// (parentMu), and its result, written before done closes.
type parentJob struct {
	kind    string
	cycle   int
	head    string
	done    chan struct{}
	cancel  context.CancelFunc
	stopped bool
	rec     parentRecord
	handed  handedResult
	err     error
	// held is what the push of a held merge found (jobHeldPush,
	// fix_held_push.go), and pushing says its git push began (parentMu): a
	// stop then comes too late.
	held    heldPushResult
	pushing bool
	// carry is what the carry of someone else's push into the fixer's held
	// commits found (jobCarry, fix_carry.go).
	carry carryResult
}

// The kinds of a parentJob.
const (
	jobLook   = "look"
	jobHanded = "handed"
)

// ended reports whether the job's goroutine has ended.
func (j *parentJob) ended() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// parentJobOf is PR work id's step off the loop of kind at the cycle and
// head given, nil for none; a job of another kind, cycle or head is
// stopped and forgotten.
func (e *Engine) parentJobOf(id int64, kind string, cycle int, head string) *parentJob {
	e.parentMu.Lock()
	defer e.parentMu.Unlock()
	job := e.parentJobs[id]
	if job == nil {
		return nil
	}
	if job.kind != kind || job.cycle != cycle || job.head != head {
		job.stopped = true
		job.cancel()
		delete(e.parentJobs, id)
		return nil
	}
	return job
}

// forgetParentJob forgets job, PR work id's step that ended.
func (e *Engine) forgetParentJob(id int64, job *parentJob) {
	e.parentMu.Lock()
	defer e.parentMu.Unlock()
	if e.parentJobs[id] == job {
		delete(e.parentJobs, id)
	}
}

// parentStepEnds counts a step of PR work id off the loop as ended.
func (e *Engine) parentStepEnds(id int64) {
	e.parentMu.Lock()
	defer e.parentMu.Unlock()
	if e.parentSteps[id]--; e.parentSteps[id] <= 0 {
		delete(e.parentSteps, id)
	}
}

// goParent runs step for PR work w off the loop (kind, at cycle and head),
// named what in the record of the work a restart would cut (WorkMerge), on
// a context of its own under the engine's (a drain or the loop's end ends
// it); a panic ends it with an error, never the daemon.
func (e *Engine) goParent(w registry.PRWork, kind string, head, what string, step func(ctx context.Context, job *parentJob) error) *parentJob {
	cctx, cancel := context.WithCancel(e.bgCtx)
	job := &parentJob{kind: kind, cycle: w.Cycle, head: head, done: make(chan struct{}), cancel: cancel}
	e.parentMu.Lock()
	e.parentJobs[w.ID] = job
	e.parentSteps[w.ID]++
	e.parentMu.Unlock()
	endWork := e.beginWork(WorkMerge, w.TaskID, what)
	e.bg.Go(func() {
		defer endWork()
		defer close(job.done)
		defer e.parentStepEnds(w.ID)
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				e.log.Error("panic in a merge of the parent; the daemon goes on", "work", w.ID, "panic", fmt.Sprint(r),
					"stack", execx.Redact(string(debug.Stack())))
				job.err = fmt.Errorf("the merge of the parent panicked: %v", r)
			}
		}()
		job.err = step(github.WithOp(cctx, opFixParent), job)
	})
	return job
}

// opFixParent is the op of the merge of the parent's GitHub reads
// (github.WithOp).
const opFixParent = "factory-fix-parent"

// parentIn is what a step of PR work w's merge of the parent works from,
// gathered on the loop before it starts: the work, the fixer role and the
// PR as magnum's registry has it, the checkout, the loop's mode and the y
// it is bound to (a merge by request), whether the daemon may merge a
// clean parent (a loop's first cycle, or a merge by request), the poll
// identity and whether its budget is below the floor (the base is then the
// registry's), the record of the cycle a restart left (prior), and the kept
// commits of an earlier turn that may hold the merge already (kept; late:
// the loop before failed, and a step cut short may have left the checkout at
// one).
type parentIn struct {
	w      registry.PRWork
	role   config.Role
	pr     FixPR
	fc     FixCheckout
	mode   string
	asked  *FixAsked
	first  bool
	as     string
	low    bool
	prior  *parentRecord
	forTip *fixwork.Conflict
	late   *lateWork
	kept   []fixwork.KeptCommit
	stray  bool // whether the loop before may have left the checkout at a kept merge (fixLoop.Stray)
	takes  bool // whether the step may take up a kept merge (lateTakes)
}

// label is the step's PR as the words name it.
func (in parentIn) label() string { return workKey(in.w) }

// parentStep is the merge of the parent of PR work w's cycle, in checkout
// fc, before its fixer's turn (the file's doc): stop says the cycle's turn
// does not go on now, because the step runs or waits (said once) or the
// loop ended (a merge by request the daemon made or refused, a failure).
// Otherwise fc is the checkout the fixer starts in, moved to the daemon's
// merge when it made one, and the cycle's record names what the fixer
// merges. A daemon with no MergeGit runs no step.
func (e *Engine) parentStep(ctx context.Context, w registry.PRWork, run *fixRun, fc *FixCheckout) (stop bool) {
	git := e.mergeGit()
	if git == nil {
		return false
	}
	l := e.loopOf(w)
	if job := e.parentJobOf(w.ID, jobLook, w.Cycle, fc.Head); job != nil {
		if !job.ended() {
			e.fixNote(ctx, w, "parent: runs", fmt.Sprintf("the merge of the parent runs off the loop at %s: the fixer waits", textx.ShortSHA(fc.Head)))
			return true
		}
		e.forgetParentJob(w.ID, job)
		switch {
		case e.bgCtx.Err() != nil: // a drain cut it: the next daemon goes on from the record
			return true
		case e.mergeMoveWaits(ctx, w, job.err): // fix_project_move.go: the merge is out, and its checkout is claimed again
			return true
		case job.err != nil:
			e.failFix(ctx, w, "fix merge failed: "+job.err.Error(), true)
			return true
		}
		if job.rec.Kept != "" {
			e.holdKept(w, job.rec.Kept) // fix_late.go
		}
		if e.atKept(ctx, w, job.rec, fc.Path) { // else someone moved the checkout since: the step runs again
			return e.parentTaken(ctx, w, run, fc, l, job.rec)
		}
	}
	rec, ok := e.cycleParent(w)
	switch {
	case ok && rec.merged() && rec.Merge == fc.Head: // the daemon's merge, taken before (a wait, a restart after it)
		return e.parentTaken(ctx, w, run, fc, l, rec)
	case ok && rec.State != parentPushing && rec.Head == fc.Head && e.atKept(ctx, w, rec, fc.Path):
		return e.parentTaken(ctx, w, run, fc, l, rec)
	}
	in := parentIn{w: w, role: run.role, pr: run.pr, fc: *fc, mode: l.Mode, asked: l.Asked, first: w.Cycle <= 1 || l.Mode == FixModeMerge,
		as: e.pollIdentity(w), forTip: l.ForMerge, late: l.Late, stray: l.Stray, kept: e.lateKept(ctx, w, l, *fc), takes: e.lateTakes(w, l, *fc)}
	if e.d.Threads != nil {
		_, in.low = e.threadsLow(ctx, w)
	}
	if ok && rec.State == parentPushing {
		in.prior = &rec
	}
	delete(e.fixNotes, w.ID)
	e.goParent(w, jobLook, fc.Head, "merge of the parent of "+workKey(w), func(ctx context.Context, job *parentJob) error {
		var err error
		job.rec, err = e.parentLook(ctx, git, in, job)
		return err
	})
	e.fixNote(ctx, w, "parent: runs", fmt.Sprintf("the merge of the parent runs off the loop at %s: the fixer waits", textx.ShortSHA(fc.Head)))
	return true
}

// parentTaken takes the cycle's merge of the parent rec on the loop: the
// base GitHub named is the fixer's (its pane's branch, its push and
// fix-sync lines), the daemon's merge moves the PR work's head, its pushed
// heads and the checkout the fix holds to it (fc), a refusal goes in the
// loop's record for its end, and a merge by request ends its loop as rec
// says (parentEnd). stop is true when the loop ended.
func (e *Engine) parentTaken(ctx context.Context, w registry.PRWork, run *fixRun, fc *FixCheckout, l fixLoop, rec parentRecord) bool {
	if rec.Base != "" {
		run.pr.BaseRef = rec.Base
	}
	if rec.merged() {
		e.mergedHead(ctx, w, fc, rec.Merge)
	}
	if l.Mode == FixModeMerge {
		return e.parentEnd(ctx, w, run, l, rec)
	}
	switch rec.State {
	case parentRefused:
		if l.ParentRefused != rec.Why {
			l.ParentRefused = rec.Why
			if err := e.writeLoop(w, l); err != nil {
				e.fixNote(ctx, w, "loop record", "the loop's record cannot be written ("+err.Error()+"): the fixer waits")
				return true
			}
		}
	case parentGone:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: rec.Why})
		return true
	}
	return false
}

// mergedHead moves PR work w to merge, the daemon's merge of its parent:
// the work's head and its pushed heads (once), and the checkout the fix
// holds for its cycle, fc among it, so every head the cycle compares is
// the merge (the turn's HeadBefore, the local review's base, the prompt's
// fix-sync line).
func (e *Engine) mergedHead(ctx context.Context, w registry.PRWork, fc *FixCheckout, merge string) {
	fc.Head = merge
	e.claimMu.Lock()
	if h, ok := e.fixHeld[w.ID]; ok && h.cycle == w.Cycle {
		h.checkout.Head = merge
		e.fixHeld[w.ID] = h
	}
	e.claimMu.Unlock()
	if w.Head == merge && slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == merge }) {
		return
	}
	pushed := w.Pushed
	if !slices.ContainsFunc(pushed, func(p fixwork.CIPush) bool { return p.Head == merge }) {
		pushed = append(slices.Clone(pushed), fixwork.CIPush{Head: merge, At: e.now().UTC()})
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Set("head", merge)
		u.Pushed(pushed)
	}); err != nil {
		e.log.Warn("fix lane: move the work to the merge of its parent", "work", w.ID, "err", err)
	}
}

// parentLook is the step's look and merge off the loop (the file's doc),
// whose record it returns; an error is a merge that failed (the fix fails:
// fix merge failed), never a look that failed, which is unchecked, but for
// a merge by request, whose look is its whole work.
func (e *Engine) parentLook(ctx context.Context, git MergeGit, in parentIn, job *parentJob) (parentRecord, error) {
	w, fc := in.w, in.fc
	rec := parentRecord{Work: w.ID, Cycle: w.Cycle, Mode: in.mode, Head: fc.Head, At: e.now().UTC()}
	if p := in.prior; p != nil && p.Merge != "" && p.Merge == fc.Head { // GitHub has the merge a restart cut after its push
		rec = *p
		rec.State = parentMerged
		e.notePushFrom(w, rec.Merge, rec.Head)
		moved, err := e.d.Copies.MoveFix(ctx, w, rec.Merge) // the claim is at it: its schema, which the claim did not load
		e.keptAfter(w, moved.Kept)                          // fix_kept.go: what the move's guard kept, which the next tick records
		if err != nil {
			return rec, fmt.Errorf("the checkout %s at the merge %s: %w", fc.Name, textx.ShortSHA(rec.Merge), err)
		}
		if err := e.writeParent(w, job, rec); err != nil {
			return rec, err
		}
		e.event(ctx, w.TaskID, "fix.parent_merged", registry.PhaseInfo, fmt.Sprintf("%s: GitHub has magnum's merge of %s at %s as the PR's "+
			"head %s after the factory's restart: the loop goes on from it", in.label(), rec.Base, textx.ShortSHA(rec.Tip), textx.ShortSHA(rec.Merge)))
		return rec, nil
	}
	if in.late != nil || in.stray {
		kept, err := e.switchBack(ctx, in) // fix_late.go
		if err != nil {
			return rec, err
		}
		if in.takes && in.late != nil { // a fixer that finished after the claim: its merge was kept only now
			in.kept = append(e.lateOnes(*in.late, kept), in.kept...)
		}
	}
	base := e.jobBase(ctx, in)
	rec.Base = base
	if base == "" { // never the default branch: a stacked PR's parent is the branch below it
		rec.State, rec.Why = parentNoBase, "no parent merge: the PR's base branch is not known yet"
		return rec, e.writeParent(w, job, rec)
	}
	c, err := baseConflict(ctx, git, fc, base)
	switch {
	case ctx.Err() != nil:
		return rec, ctx.Err()
	case err != nil:
		return e.lookFailed(ctx, in, job, rec, err)
	case c.SHA == "" && in.forTip != nil && in.mode != FixModeMerge:
		rec.State = parentGone
		rec.Why = fmt.Sprintf("nothing to fix: the head %s merges %s cleanly now, and magnum's review on %s found nothing", textx.ShortSHA(fc.Head),
			base, textx.ShortSHA(in.pr.Review.SHA))
		return rec, e.writeParent(w, job, rec)
	case c.SHA != "":
		rec.State, rec.Conflict, rec.Tip = parentLooked, &c, c.SHA
		if rec, err = e.takeKept(ctx, git, in, rec, c); err != nil { // fix_late.go
			return rec, err
		}
		return e.boundLook(ctx, in, job, rec)
	case !in.first: // a later cycle merges only a conflict, which is the fixer's
		rec.State = parentLooked
		return rec, e.writeParent(w, job, rec)
	}
	tip, err := git.RevParse(ctx, fc.Path, "refs/remotes/origin/"+base)
	if err != nil {
		return e.lookFailed(ctx, in, job, rec, err)
	}
	has, err := git.IsAncestor(ctx, fc.Path, tip, fc.Head)
	switch {
	case err != nil && in.mode == FixModeMerge:
		return rec, fmt.Errorf("whether the head has the tip of %s: %w", base, err)
	case err != nil:
		e.log.Info("fix lane: whether the head lacks the base's tip", "work", w.ID, "err", err)
		rec.State = parentLooked
		return rec, e.writeParent(w, job, rec)
	case has:
		rec.State = parentLooked
		if in.mode == FixModeMerge {
			rec.State, rec.Why = parentNothing, fmt.Sprintf("nothing to merge: %s has the tip of %s already", in.label(), base)
		}
		return rec, e.writeParent(w, job, rec)
	}
	rec.Tip = tip
	if r, err := e.boundLook(ctx, in, job, rec); err != nil || r.State == parentMoved {
		return r, err
	}
	return e.daemonMerge(ctx, git, in, job, rec)
}

// boundLook is rec, the look of a merge by request bound to its y, as
// moved when the base moved since the request checked it (its tip or its
// conflicts: the engine's fixAskedMoved), and written.
func (e *Engine) boundLook(_ context.Context, in parentIn, job *parentJob, rec parentRecord) (parentRecord, error) {
	if a := in.asked; a != nil && in.mode == FixModeMerge {
		now := fixwork.MergeFacts{Head: rec.Head, Base: rec.Base, Tip: rec.Tip, Conflicts: len(rec.conflict().Paths)}
		if why := fixwork.MergeMoved(in.label(), fixwork.MergeFacts{Head: a.Head, Base: a.Base, Tip: a.Tip, Conflicts: a.Conflicts}, now); why != "" {
			rec.State, rec.Why = parentMoved, why
		}
	}
	return rec, e.writeParent(in.w, job, rec)
}

// lookFailed is the record of a look at the base that failed for err: the
// fixer starts without the merge step (fix.conflict_unchecked), or, for a
// fix asked for a conflict alone, with the tip its request fetched; a merge
// by request fails with it, since the merge is its whole work.
func (e *Engine) lookFailed(ctx context.Context, in parentIn, job *parentJob, rec parentRecord, err error) (parentRecord, error) {
	what := fmt.Sprintf("could not check %s for a conflict with its base %s", in.label(), rec.Base)
	if in.mode == FixModeMerge {
		return rec, fmt.Errorf("%s: %s", what, textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 300))
	}
	then := in.role.Name + " starts without the merge step"
	rec.State, rec.Why = parentUnchecked, textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 300)
	switch c := in.forTip; {
	case c != nil && c.SHA != "":
		then = fmt.Sprintf("%s merges the tip %s that the request fetched", in.role.Name, textx.ShortSHA(c.SHA))
		rec.State, rec.Conflict, rec.Tip = parentLooked, c, c.SHA
	case c != nil: // asked below the floor, the request fetched nothing: no conflict to merge is known
		rec.State = parentGone
		rec.Why = fmt.Sprintf("nothing to fix: %s (%s), and magnum's review on %s found nothing", what, rec.Why, textx.ShortSHA(in.pr.Review.SHA))
		return rec, e.writeParent(in.w, job, rec)
	}
	if werr := e.writeParent(in.w, job, rec); werr != nil {
		return rec, werr
	}
	e.event(ctx, in.w.TaskID, "fix.conflict_unchecked", registry.PhaseInfo, fmt.Sprintf("%s: %s: %s; %s", in.label(), what, rec.Why, then))
	return rec, nil
}

// jobBase is the branch the step merges into the PR's head: the PR's base
// as GitHub names it when the step runs (Details as the watch's poll
// identity, so a retarget since magnum's last poll wins), else magnum's
// registry's (no reader, a low budget, a failed read, an answer without a
// base); "" when neither names one, and never the default branch.
func (e *Engine) jobBase(ctx context.Context, in parentIn) string {
	row := in.pr.BaseRef
	if e.d.Details == nil || in.low || in.as == "" {
		return row
	}
	owner, name, _ := strings.Cut(in.w.Repo, "/")
	d, found, err := e.d.Details.Details(ctx, in.as, owner, name, in.w.Number)
	switch {
	case err != nil:
		e.log.Info("fix lane: the PR's base as GitHub names it; magnum's registry's stands", "work", in.w.ID, "err", err)
		return row
	case found && d.BaseRefName != "":
		return d.BaseRefName
	}
	return row
}

// baseConflict says whether merging the tip of base into checkout fc's
// head conflicts (fixwork.Conflict with the paths; zero for a clean
// merge): base is fetched into fc's main clone first (git's own bound), and
// its tip (origin/<base>) merged with the head by `git merge-tree` in the
// checkout, which writes no ref, index or work tree (fix_base.go: the fix
// lane's one fetch of a base and check of a merge, the look's too). The
// error says why it could not tell: a base whose name a shell would read
// (the prompt names it), a failed fetch, or a revision git does not know.
func baseConflict(ctx context.Context, git MergeGit, fc FixCheckout, base string) (fixwork.Conflict, error) {
	if !gitx.ShellSafeRef(base) {
		return fixwork.Conflict{}, errors.New("the base branch's name has characters magnum does not pass to a shell")
	}
	tip, err := fetchBaseTip(ctx, git, cmp.Or(fc.MainClone, fc.Path), fc.Path, base, 0)
	if err != nil {
		return fixwork.Conflict{}, err
	}
	return mergeConflictsAt(ctx, git, fc.Path, fc.Head, base, tip)
}

// fixerSignature is the identity the fixer role whose identity is name acts
// as and who its commits are by, the bot's login and its noreply email, as
// its pane's commits are (identity.FixerGitEnv); ok is false for any
// identity but a dedicated fixer App with its bot's user id.
func (e *Engine) fixerSignature(name string) (*config.Identity, gitx.Signature, bool) {
	if !e.cfg.DedicatedFixApp(name) {
		return nil, gitx.Signature{}, false
	}
	id := e.cfg.IdentityByName(name)
	env := identity.FixerGitEnv(*id)
	if env == nil {
		return nil, gitx.Signature{}, false
	}
	return id, gitx.Signature{Name: env["GIT_AUTHOR_NAME"], Email: env["GIT_AUTHOR_EMAIL"]}, true
}

// daemonMerge is the daemon's merge of rec.Tip, the base's tip the head
// lacks and merges cleanly, into the checkout's head (the file's doc), off
// the loop: as the fixer App alone (a gh fixer gets none), the record
// written before the push, the push noted for its CI once git push
// returns, the checkout moved to the merge, then fix.parent_merged.
func (e *Engine) daemonMerge(ctx context.Context, git MergeGit, in parentIn, job *parentJob, rec parentRecord) (parentRecord, error) {
	w, fc := in.w, in.fc
	id, who, app := e.fixerSignature(in.role.Identity)
	if !app {
		why := fmt.Sprintf("magnum merges a parent as a fixer App, and the fix role's identity %s is not one", in.role.Identity)
		rec.State, rec.Why = parentSkipped, why
		if in.mode == FixModeMerge {
			rec.State = parentRefused
		}
		if err := e.writeParent(w, job, rec); err != nil {
			return rec, err
		}
		e.event(ctx, w.TaskID, "fix.parent_skipped", registry.PhaseInfo, fmt.Sprintf("%s lacks the tip %s of %s: %s", in.label(),
			textx.ShortSHA(rec.Tip), rec.Base, why))
		return rec, nil
	}
	tree, conflicts, err := git.MergeTree(ctx, fc.Path, fc.Head, rec.Tip)
	switch {
	case err != nil:
		return rec, err
	case len(conflicts) > 0: // the base moved since the look: the conflict is the fixer's
		rec.State, rec.Conflict = parentLooked, &fixwork.Conflict{Base: rec.Base, SHA: rec.Tip, Paths: conflicts}
		return rec, e.writeParent(w, job, rec)
	}
	merge, err := git.CommitTree(ctx, fc.Path, tree, []string{fc.Head, rec.Tip}, fmt.Sprintf("Merge branch '%s' into %s", rec.Base, in.pr.HeadRef), who)
	if err != nil {
		return rec, err
	}
	rec.Merge = merge
	b := fixwork.Conflict{Base: rec.Base, SHA: rec.Tip}
	push, refused, err := e.pushMerge(ctx, git, in, id, fc.Head, merge, b)
	switch {
	case err != nil:
		return rec, err
	case refused.Why != "": // the daemon's own merge is never held: no agent wrote it, and Update branch merges it
		rec.State, rec.Why = parentRefused, refused.Why
		if err := e.writeParent(w, job, rec); err != nil {
			return rec, err
		}
		e.event(ctx, w.TaskID, "fix.parent_refused", registry.PhaseInfo, in.label()+": "+refused.Why)
		return rec, nil
	}
	rec.State, rec.Workflows = parentPushing, push.workflows
	if err := e.writeParent(w, job, rec); err != nil { // before the push: a restart reads it against GitHub's head
		push.release()
		return rec, err
	}
	err = push.run(ctx)
	push.release()
	if err != nil {
		return rec, fmt.Errorf("the push of the merge %s: %w", textx.ShortSHA(merge), err)
	}
	e.notePushFrom(w, merge, fc.Head) // fix_ci_push.go: its CI workflow starts after the grace
	moved, err := e.d.Copies.MoveFix(ctx, w, merge)
	e.keptAfter(w, moved.Kept) // fix_kept.go: what the move's guard kept, which the next tick records
	if err != nil {
		return rec, fmt.Errorf("the checkout %s to the merge %s: %w", fc.Name, textx.ShortSHA(merge), err)
	}
	rec.State = parentMerged
	if err := e.writeParent(w, job, rec); err != nil {
		return rec, err
	}
	as := id.Login
	if rec.Workflows {
		as += " " + workflowsWord
	}
	e.event(ctx, w.TaskID, "fix.parent_merged", registry.PhaseInfo, fmt.Sprintf("%s: magnum merged %s at %s into %s as %s: the head is %s",
		in.label(), rec.Base, textx.ShortSHA(rec.Tip), in.label(), as, textx.ShortSHA(merge)))
	return rec, nil
}

// workflowsWord is how the events say a push went out with the daemon's
// own token that may write workflows.
const workflowsWord = "with Workflows"

// mergePush is a push pushMerge allowed: run pushes, release lets go of
// the Workflows token (a no-op without one), workflows says it carries one.
type mergePush struct {
	run       func(ctx context.Context) error
	release   func()
	workflows bool
}

// pushMerge checks the push of merge, a merge of b's tip into head, to PR
// work in.w's branch as the fixer identity id, with a lease on head, from
// the checkout: never to master, main, the default branch or the PR's base
// (fixwork.RefusedHeadBranch). A merge that changes no workflow file goes
// with the App's token (FixPushes.PushEnv). One that brings the base's
// workflow changes goes only when b is on the base as GitHub has it now and
// new to head (parentTipOnGitHub, fixwork.BaseOnGitHub: never a ref of the checkout, which the
// fixer's pane can write) and every workflow file of the merge is as that
// tip on GitHub has it, never with the PR's own, read in a repository of
// the factory's own after the objects are hashed again
// (fixwork.WorkflowRead; a forged one pushes nothing), and then with the
// daemon's own Workflows token (FixPushes.WorkflowsEnv), released after
// the push. refused says why nothing is pushed (Why), and for a merge of
// the tip GitHub names whose only fault is that it keeps the PR's own
// workflow changes, which those are (Own) and the workflow files the push
// changes (Files): the settle of a fixer's merge `magnum push` handed over
// holds such a merge for your y (fix_held_merge.go); the daemon's own
// merge is refused for it.
func (e *Engine) pushMerge(ctx context.Context, git MergeGit, in parentIn, id *config.Identity, head, merge string, b fixwork.Conflict) (mergePush, fixwork.PushRefusal, error) {
	refuse := func(why string) (mergePush, fixwork.PushRefusal, error) {
		return mergePush{}, fixwork.PushRefusal{Why: why}, nil
	}
	w, fc := in.w, in.fc
	repo := store.Repo{DefaultBranch: in.pr.DefaultBranch}
	pr := store.PR{HeadRef: new(in.pr.HeadRef), BaseRef: new(in.pr.BaseRef)}
	if why := fixwork.RefusedHeadBranch(repo, pr, b.Base); why != "" {
		return refuse(why)
	}
	if e.d.Pushes == nil {
		return refuse("this factory daemon has no identity to push the merge as")
	}
	at := fmt.Sprintf("the merge of %s at %s", b.Base, textx.ShortSHA(b.SHA))
	var workflows []string // a wrong none pushes with the App's token, which GitHub refuses for a workflow change
	if err := git.Isolated(ctx, fc.Path, func(iso string) (err error) {
		workflows, err = git.ChangedPaths(ctx, iso, head, merge, fixwork.WorkflowsPath)
		return err
	}); err != nil {
		return mergePush{}, fixwork.PushRefusal{}, err
	}
	owner, name, _ := strings.Cut(w.Repo, "/")
	p := mergePush{release: func() {}}
	var env map[string]string
	if len(workflows) == 0 {
		var err error
		if env, err = e.d.Pushes.PushEnv(ctx, id.Name); err != nil {
			return mergePush{}, fixwork.PushRefusal{}, fmt.Errorf("the token of %s: %w", id.Name, err)
		}
	} else {
		files := textx.Count(len(workflows), "file", "files")
		tip, why := e.parentTipOnGitHub(ctx, git, in, b, head)
		if why != "" {
			return refuse(fmt.Sprintf("%s brings workflow changes (%s), and %s", at, files, why))
		}
		own, err := fixwork.WorkflowRead(ctx, git, fc.Path, []string{head, tip, merge}, func(iso string) ([]string, error) {
			return git.DifferingPaths(ctx, iso, merge, tip, fixwork.WorkflowsPath)
		})
		switch {
		case errors.Is(err, gitx.ErrObjectMismatch):
			return refuse(fixwork.ForgedWords(at, err))
		case err != nil:
			return mergePush{}, fixwork.PushRefusal{}, fmt.Errorf("whether %s keeps the PR's own workflow changes: %w", at, err)
		}
		if r := fixwork.OwnWorkflowsRefusal(at, b, tip, id.Login, own, workflows); r.Why != "" {
			return mergePush{}, r, nil
		}
		var release func()
		env, release, err = e.d.Pushes.WorkflowsEnv(ctx, id.Name)
		if why, err := workflowsRefusal(err, at, files, id); why != "" || err != nil {
			return mergePush{}, fixwork.PushRefusal{Why: why}, err
		}
		if release != nil {
			p.release = release
		}
		p.workflows = true
	}
	p.run = func(ctx context.Context) error {
		return git.PushLeaseGitHubAs(ctx, fc.Path, owner, name, merge, in.pr.HeadRef, head, env)
	}
	return p, fixwork.PushRefusal{}, nil
}

// workflowsRefusal is why the daemon's Workflows token of the fixer
// identity id, which FixPushes.WorkflowsEnv answered with err, pushes
// nothing of at (the merge in words), whose push changes files (in words):
// an App that lacks the Workflows permission ("needs Workflows on the
// App"), an App on the key broker, which never mints it (to merge by hand),
// an identity that mints no such token; any other failure is an error; ""
// and nil once the token is minted.
func workflowsRefusal(err error, at, files string, id *config.Identity) (string, error) {
	switch {
	case errors.Is(err, identity.ErrBrokerWorkflows): // never a grant: the key broker mints no Workflows
		return fmt.Sprintf("%s brings its workflow changes (%s): %s (%s)", at, files, identity.BrokerWorkflowsWords, id.Name), nil
	case errors.Is(err, identity.ErrWorkflowsNotGranted):
		return fmt.Sprintf("%s brings its workflow changes (%s): %s (%s lacks it)", at, files, fixwork.NeedsWorkflowsWords, id.Login), nil
	case errors.Is(err, ErrNoWorkflowsToken):
		return fmt.Sprintf("%s brings its workflow changes (%s): %s %s", at, files, id.Name, ErrNoWorkflowsToken), nil
	case err != nil:
		return "", fmt.Errorf("a push token with Workflows for %s: %w", id.Name, err)
	}
	return "", nil
}

// parentTipOnGitHub checks b against the base as GitHub has it now, read as the
// watch's poll identity (fixwork.BaseOnGitHub over a Details read).
func (e *Engine) parentTipOnGitHub(ctx context.Context, git MergeGit, in parentIn, b fixwork.Conflict, head string) (tip, refused string) {
	read := fixwork.BaseRead{As: in.as}
	if e.d.Details != nil && in.as != "" {
		owner, name, _ := strings.Cut(in.w.Repo, "/")
		d, found, err := e.d.Details.Details(ctx, in.as, owner, name, in.w.Number)
		read = fixwork.BaseRead{Client: true, As: in.as, Err: err, Found: found, Name: d.BaseRefName, Tip: d.BaseTipOid}
	}
	return fixwork.BaseOnGitHub(ctx, git, in.fc.Path, read, b, head)
}

// dropMergedConflicts is entries, the "## Needs you" of the fixer's turn t
// on PR work w, without its conflict entries when the base's tip the
// cycle gave it to merge (its record's conflict) is an ancestor of the head
// the settle confirmed it pushed (the engine's dropMergedConflicts): the
// merge is on GitHub, so the conflict asks you for nothing, and magnum
// judges the merged code. A push without the tip (the fixer aborted the
// merge and pushed its fixes) or a look that fails (logged) keeps every
// entry. fix.conflict_merged counts what went.
func (e *Engine) dropMergedConflicts(ctx context.Context, w registry.PRWork, t fixerTurn, entries []string) []string {
	git := e.mergeGit()
	rec, ok := e.cycleParent(w)
	c := rec.conflict()
	if git == nil || !ok || c.SHA == "" || t.Confirmed == "" || !slices.ContainsFunc(entries, fixwork.IsConflictEntry) {
		return entries
	}
	merged, err := git.IsAncestor(ctx, t.CheckoutPath, c.SHA, t.Confirmed)
	if err != nil {
		e.log.Warn("fix lane: whether the push holds the base's tip the fixer merged", "work", w.ID, "tip", textx.ShortSHA(c.SHA), "err", err)
		return entries
	}
	if !merged {
		return entries
	}
	kept := slices.DeleteFunc(slices.Clone(entries), fixwork.IsConflictEntry)
	dropped := len(entries) - len(kept)
	role := "the fixer"
	if run, _ := e.fixRunOf(ctx, w); run != nil {
		role = run.role.Name
	}
	e.event(ctx, w.TaskID, "fix.conflict_merged", registry.PhaseInfo, fmt.Sprintf("%s: %s merged %s at %s and pushed it in %s: its %s %s nothing",
		workKey(w), role, c.Base, textx.ShortSHA(c.SHA), textx.ShortSHA(t.Confirmed), textx.Plural(dropped, "conflict entry", "conflict entries"),
		textx.Plural(dropped, "asks", "ask")))
	return kept
}

// sameHead reports whether heads a and b are one head of PR work w's cycle:
// equal, or the head the cycle's daemon merge was made on and that merge,
// either way round. Magnum's registry shows the head the merge was made on
// until its next poll records the push, so every check that reads it takes
// the two alike as the loop's own (S3 of T4c.1's brief).
func (e *Engine) sameHead(w registry.PRWork, a, b string) bool {
	if a == b {
		return true
	}
	rec, ok := e.cycleParent(w)
	return ok && rec.merged() && (a == rec.Head && b == rec.Merge || a == rec.Merge && b == rec.Head)
}

// parentNoteOf is what you are told at loop l's end of the merge of the
// parent its first cycle did not push (ParentRefused), "" for none.
func (e *Engine) parentNoteOf(ctx context.Context, w registry.PRWork, l fixLoop) string {
	if l.ParentRefused == "" {
		return ""
	}
	return fixwork.ParentNote(workKey(w), l.ParentRefused, fixwork.MergeByHand(workKey(w), e.headRefOf(ctx, w), fixwork.Conflict{}, l.ParentRefused))
}

// headRefOf is PR work w's branch as magnum's registry names it.
func (e *Engine) headRefOf(ctx context.Context, w registry.PRWork) string {
	if run := e.fixRuns[w.ID]; run != nil && run.pr.HeadRef != "" {
		return run.pr.HeadRef
	}
	if e.d.Fixes != nil {
		if fp, err := e.d.Fixes.FixPR(ctx, PRRef{Repo: w.Repo, Number: w.Number}); err == nil {
			return fp.HeadRef
		}
	}
	return ""
}

// withParent is end, PR work w's loop l's end, with the merge of the parent
// its first cycle did not push (parentNoteOf) under it: a line of its own
// beside an end that needs you; a quiet end needs you for it instead, and
// quiet is that quiet end, whose event comes first (the engine's
// withParentRefused and parentRefusedNote). Zero quiet for none.
func (e *Engine) withParent(ctx context.Context, w registry.PRWork, l fixLoop, end loopEnding) (out, quiet loopEnding) {
	note := e.parentNoteOf(ctx, w, l)
	switch {
	case note == "":
		return end, loopEnding{}
	case end.cause != "":
		end.msg += "\n" + note
		return end, loopEnding{}
	}
	return loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: "fix: " + note}, end
}

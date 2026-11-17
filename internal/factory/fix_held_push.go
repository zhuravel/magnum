package factory

// P on a merge the factory holds for your y (ReqMergeParent; the port of
// the engine's requestHeld, startHeldPush, pushHeld and heldPushed). The
// dry run of a merge of the PR's parent plans the push of the held merge
// (heldPlan), in words that name the merge, the bot, the token and the
// workflow files (fixwork.HeldPushWords), its FixAsked carrying the merge.
// A y bound to that plan starts the push (heldPushStart) off the loop in
// phase pushing (a busy phase: the lease holds magnum's rounds, install
// --drain waits for it, and work.json names it), bounded by
// heldPushTimeout once it starts and run to its end (context.WithoutCancel):
// a stop before the push acts, one during it hears that it came too late.
// `--yes`, a binding that names no held merge, one that names another merge
// and one 10 minutes old are refused, and the merge stays held; a binding
// that names a held merge the factory no longer holds is refused too
// ("nothing was pushed; ask again"). The push (pushHeld) fetches the base
// into the main clone, reads GitHub's Details once (the head, the base and
// its tip must be the held ones), checks the ref and the merge's parents
// (read in a repository of the factory's own on objects hashed again: a
// forged object drops the hold), then mints the Workflows token and pushes
// with a lease on the head from the main clone; it skips only the check that
// the workflow files are the tip's, which you read. Its end, on the loop
// (tendHeldPush): what follows a push (heldPushed), or fix.failed and an
// alert with why nothing was pushed, the merge kept held unless that is
// why it went. A restart in phase pushing goes on from the record and
// GitHub's head once the lease ran out: a merge GitHub took is settled as
// pushed, else the merge stays held, with its attention and calls, and P
// asks again (recoverHeldPush). A panic in the push keeps the held merge.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// heldPushTimeout bounds the push of a held merge once it starts.
const heldPushTimeout = 2 * time.Minute

// jobHeldPush is the kind of a parentJob that pushes a held merge.
const jobHeldPush = "held_push"

// heldPushResult is what the push of a held merge found: GitHub has the
// merge as the PR's head already (landed), it pushed it (pushed), or why it
// pushed nothing (refused; drop says that drops the hold, closed that it
// drops it because the PR closed or merged), or it was stopped before it
// acted (stopped).
type heldPushResult struct {
	landed, pushed        bool
	refused               string
	drop, closed, stopped bool
}

// heldTarget is a held merge as P may push it, gathered on the loop: its
// record as read, the PR as magnum's registry has it, its stale checks'
// facts there (no Details), the fixer role and its identity, the branch.
type heldTarget struct {
	read   heldRead
	ci     FixCIPR
	now    fixwork.HeldNow
	role   config.Role
	id     *config.Identity
	branch string
}

// heldTargetOf is the held merge of PR ref as P may plan or push it, the
// checks both share (the engine's requestHeld before its dry run, and
// heldJob): handled is false when the factory holds none, or the one it
// held went stale on magnum's registry (dropped: P plans a new merge). A
// drain, a push of it at work, a round of magnum's in flight, a fixer that
// is no fixer App, a fork and a branch the bot never pushes to are refused,
// the merge kept held, and so is a read of magnum's registry that failed or
// found no registry file (heldCI); a merge magnum's registry has as the
// PR's head is settled as pushed, and answered so (res).
func (e *Engine) heldTargetOf(ctx context.Context, ref PRRef) (t heldTarget, res string, handled bool, err error) {
	w, rerr := e.reg.PRWorkOf(ctx, ref.Repo, ref.Number)
	switch {
	case errors.Is(rerr, registry.ErrNotFound): // no work, no merge held
		return t, "", false, nil
	case rerr != nil:
		return t, "", true, fmt.Errorf("the factory's registry cannot read %s (%w): nothing was done; ask again", prLabel(ref), rerr)
	}
	read, ok := e.heldMergeOf(w)
	if !ok {
		return t, "", false, nil
	}
	label, h := prLabel(ref), read.h
	keep := func(err error) (heldTarget, string, bool, error) { return heldTarget{}, "", true, err }
	switch {
	case e.drainsHeld():
		return keep(fmt.Errorf("%s: %s: nothing was pushed, and %s stays held for P; ask again after it", label, e.heldWhat(),
			fixwork.HeldMergeWords(h)))
	case w.Phase == registry.PRWorkPushing:
		return keep(fmt.Errorf("%s: the factory pushes %s already", label, fixwork.HeldMergeWords(h)))
	case registry.PRWorkBusy(w.Phase):
		return keep(fmt.Errorf("a fix loop is at work on %s (%s, cycle %d): ask again after it ends", label, w.Phase, w.Cycle))
	case e.d.Fixes == nil:
		return keep(errNoFixLane)
	}
	ci, cerr := e.heldCI(ctx, ref) // fix_held_merge.go: magnum's registry file gone is a read that failed, the merge kept
	switch {
	case cerr != nil:
		return keep(fmt.Errorf("magnum's registry cannot read %s (%w): nothing was pushed; ask again", label, cerr))
	case !ci.Found:
		e.dropHeldMerge(ctx, read, "magnum's registry has no row of the PR", heldDropStale)
		return t, "", false, nil
	case slices.Contains(store.InFlightStates, ci.PR.State) || ci.PR.State == store.PRPaused:
		return keep(fmt.Errorf("%s: a round is already in progress (%s); ask again shortly", label, ci.PR.State))
	}
	if r, ok := e.heldOnGitHub(ctx, read, ci.PR.HeadSHA, "P"); ok { // a push a stop cut, or one that failed after GitHub took it
		return t, r, true, nil
	}
	now, ok := e.heldNow(ctx, w, ci, github.PRDetails{}, false)
	if !ok {
		return keep(fmt.Errorf("magnum's owner row of %s cannot be read: nothing was pushed; ask again", label))
	}
	if why := fixwork.HeldStale(h, now); why != "" {
		e.dropHeldMerge(ctx, read, why, staleDrop(ci.PR))
		return t, "", false, nil
	}
	watch := e.cfg.WatchFor(ref.Repo)
	if watch == nil {
		return keep(fmt.Errorf("%s is not watched (no [[watch]] covers it)", ref.Repo))
	}
	role, why := e.fixerRoleOf(watch, ref.Repo)
	if why != "" {
		return keep(errors.New(why))
	}
	id, _, app := e.fixerSignature(role.Identity)
	switch {
	case !app:
		return keep(fmt.Errorf("magnum pushes a held merge as a fixer App, and the fix role's identity %s is not one: set the watch's "+
			"fix_identity to a dedicated App", role.Identity))
	case ci.PR.IsCrossRepo:
		return keep(errors.New("the head lives in a fork magnum cannot push to"))
	case fixwork.RefusedHeadBranch(ci.Repo, ci.PR, h.Base) != "":
		return keep(fmt.Errorf("%s: %s", label, fixwork.RefusedHeadBranch(ci.Repo, ci.PR, h.Base)))
	}
	return heldTarget{read: read, ci: ci, now: now, role: role, id: id, branch: store.Deref(ci.PR.HeadRef)}, "", true, nil
}

// heldOnGitHub settles read, a held merge, as pushed when head (magnum's
// registry's or GitHub's head of the PR) is the merge already, as found
// finds it (heldLanded), and says so in a request's answer; ok is false
// for any other head.
func (e *Engine) heldOnGitHub(ctx context.Context, read heldRead, head, found string) (string, bool) {
	if !strings.EqualFold(head, read.h.Merge) {
		return "", false
	}
	e.heldLanded(ctx, read, found)
	return fmt.Sprintf("nothing to merge: %s is on GitHub already (the head of %s is %s): the factory settled it as pushed",
		fixwork.HeldMergeWords(read.h), workKey(read.w), textx.ShortSHA(read.h.Merge)), true
}

// heldSettled is P's answer on a held merge GitHub has as the PR's head
// already, which it settled as pushed (heldOnGitHub): no plan, no push.
type heldSettled struct{ words string }

func (s heldSettled) Error() string { return s.words }

// heldPlan is the plan of P on PR ref's held merge (the file's doc), after
// a look at GitHub's Details; handled is false when the factory holds no
// merge for it (or the one it held went stale: dropped), and the plan is a
// new merge's.
func (e *Engine) heldPlan(ctx context.Context, ref PRRef) (FixPlan, bool, error) {
	t, res, handled, err := e.heldTargetOf(ctx, ref)
	switch {
	case !handled || err != nil:
		return FixPlan{}, handled, err
	case res != "":
		return FixPlan{}, true, heldSettled{res}
	}
	h := t.read.h
	if d, ok := e.prDetails(ctx, t.read.w); ok {
		if res, ok := e.heldOnGitHub(ctx, t.read, d.HeadRefOid, "P"); ok {
			return FixPlan{}, true, heldSettled{res}
		}
		now := t.now
		now.Details, now.Has = d, true
		if why := fixwork.HeldStale(h, now); why != "" {
			e.dropHeldMerge(ctx, t.read, why, staleDrop(t.ci.PR))
			return FixPlan{}, false, nil
		}
	}
	a := FixAsked{Head: h.Head, Base: h.Base, Tip: h.Tip, Conflicts: h.Conflicts, Merge: h.Merge, At: e.now().UTC()}
	return FixPlan{Asked: a, Text: fmt.Sprintf("would merge the parent of %s: %s", prLabel(ref), fixwork.HeldPushWords(h, t.branch))}, true, nil
}

// heldNamedNone is the refusal of a y bound to a plan that names no held
// merge while the factory holds h for PR ref.
func heldNamedNone(ref PRRef, h fixwork.HeldMerge) error {
	label := prLabel(ref)
	return fmt.Errorf("%s: the question named no held merge, and the factory holds %s for your y: nothing was pushed; ask again "+
		"(`magnum merge-parent %s`)", label, fixwork.HeldMergeWords(h), label)
}

// heldGone is the refusal of a y bound to a plan that named merge, a held
// merge the factory no longer holds for PR ref.
func heldGone(ref PRRef, merge string) error {
	return fmt.Errorf("%s: the question named the held merge %s, which the factory no longer holds (its fix.held_dropped event says why): "+
		"nothing was pushed; ask again", prLabel(ref), textx.ShortSHA(merge))
}

// heldPushStart answers the y of P on PR ref's held merge (p; handled false
// when the factory holds none for it): `--yes`, which binds nothing, and a
// binding that names no held merge are refused, and the merge stays held;
// a binding boundRequest checked against the plan now starts the push off
// the loop (startHeldPush).
func (e *Engine) heldPushStart(ctx context.Context, p MergeParentPayload) (string, bool, error) {
	t, res, handled, err := e.heldTargetOf(ctx, p.PRRef)
	switch {
	case !handled || err != nil:
		return "", handled, err
	case res != "":
		return res, true, nil
	}
	label, h := prLabel(p.PRRef), t.read.h
	switch {
	case p.Asked == nil:
		return "", true, fmt.Errorf("%s: the factory holds %s for your y on a terminal: `magnum merge-parent %s` asks it (P on the screens); "+
			"--yes binds nothing and never pushes a held merge: nothing was pushed", label, fixwork.HeldMergeWords(h), label)
	case p.Asked.Merge == "":
		return "", true, heldNamedNone(p.PRRef, h)
	case !strings.EqualFold(p.Asked.Merge, h.Merge):
		return "", true, fmt.Errorf("%s: the factory holds the merge %s now, and you were asked about %s: nothing was pushed; ask again", label,
			textx.ShortSHA(h.Merge), textx.ShortSHA(p.Asked.Merge))
	}
	if err := e.startHeldPush(ctx, t); err != nil {
		return "", true, err
	}
	return fmt.Sprintf("pushing %s into %s as %s with the Workflows token; `magnum fix --stop %s` stops it", fixwork.HeldMergeWords(h), t.branch,
		h.Login, label), true, nil
}

// heldPushWhat names the push of PR work w's held merge in work.json, which
// `factory install --drain` and the drain for a reboot name.
func heldPushWhat(w registry.PRWork) string {
	return "push of the held merge of " + workKey(w) + " (Workflows token)"
}

// startHeldPush starts the push of t's held merge off the loop: the
// factory's lease on the PR work and its phase pushing (from held or
// idle), then pushHeld on a goroutine of its own (goParent, WorkMerge),
// whose end the loop takes (tendHeldPush).
func (e *Engine) startHeldPush(ctx context.Context, t heldTarget) error {
	w := t.read.w
	label := workKey(w)
	if err := e.reg.TakePRWorkLease(ctx, w.ID, e.fixHolder, e.now().Add(e.fixLeaseFor())); err != nil {
		return fmt.Errorf("%s: the factory's lease on the PR could not be taken (%w): nothing was pushed; ask again", label, err)
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkHeld, registry.PRWorkIdle}, registry.PRWorkPushing, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", max(w.Cycle, 1))
	}); err != nil {
		e.releaseLease(ctx, w)
		return fmt.Errorf("%s moved on meanwhile (%w): nothing was pushed; ask again", label, err)
	}
	w, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil {
		return err
	}
	delete(e.fixNotes, w.ID)
	e.goParent(w, jobHeldPush, t.read.h.Merge, heldPushWhat(w), func(ctx context.Context, job *parentJob) error {
		var err error
		job.held, err = e.pushHeld(ctx, t, job)
		return err
	})
	e.event(ctx, w.TaskID, "fix.held_push", registry.PhaseInfo, fmt.Sprintf("%s: magnum pushes %s into %s as %s with the Workflows token, after "+
		"your y", label, fixwork.HeldMergeWords(t.read.h), t.branch, t.read.h.Login))
	return nil
}

// pushHeld pushes t's held merge after the y, as its fixer identity, off
// the loop (the file's doc). It returns what it found (heldPushResult), or
// an error, a read git could not make or the push's, which keeps the hold.
func (e *Engine) pushHeld(ctx context.Context, t heldTarget, job *parentJob) (heldPushResult, error) {
	git := e.mergeGit()
	h, w := t.read.h, t.read.w
	short := textx.ShortSHA
	refuse := func(why string, drop bool) (heldPushResult, error) {
		return heldPushResult{refused: why, drop: drop}, nil
	}
	switch {
	case git == nil || e.d.Pushes == nil:
		return refuse("magnum has no git or fixer App that pushes a held merge", false)
	case !filepath.IsAbs(h.Clone):
		return refuse("the held merge names no clone that holds it", true)
	}
	if err := fetchBase(ctx, git, h.Clone, h.Base, e.requestFetchBound()); err != nil { // fix_base.go: the lane's one fetch of a base, its error as it is
		return heldPushResult{}, err
	}
	d, ok := e.prDetails(ctx, w)
	if !ok {
		return refuse("GitHub does not say where its head and its base are", false)
	}
	if strings.EqualFold(d.HeadRefOid, h.Merge) { // GitHub took it already (a push a stop cut, or one that failed after it)
		return heldPushResult{landed: true}, nil
	}
	now := t.now
	now.Details, now.Has = d, true
	if why := fixwork.HeldStale(h, now); why != "" {
		return heldPushResult{refused: why + " since magnum held the merge", drop: true, closed: staleDrop(now.PR) == heldDropClosed}, nil
	}
	// only a ref that is gone or names another merge drops the hold: a read git
	// could not make now (a cancelled context, a clone briefly away) keeps it
	ref := factoryHeldRef(w.ID)
	switch got, err := git.RevParse(ctx, h.Clone, ref); {
	case errors.Is(err, gitx.ErrNoSuchRef) || (err == nil && !strings.EqualFold(got, h.Merge)):
		return refuse(fmt.Sprintf("%s no longer holds the merge %s", ref, short(h.Merge)), true)
	case err != nil:
		return heldPushResult{}, fmt.Errorf("the held ref %s: %w", ref, err)
	}
	at := fmt.Sprintf("the merge of %s at %s", h.Base, short(h.Tip))
	ps, err := fixwork.WorkflowRead(ctx, git, h.Clone, []string{h.Head, h.Tip, h.Merge}, func(iso string) ([]string, error) {
		return git.Parents(ctx, iso, h.Merge)
	})
	switch {
	case errors.Is(err, gitx.ErrObjectMismatch):
		return refuse(fixwork.ForgedWords(at, err), true)
	case err != nil:
		return heldPushResult{}, fmt.Errorf("the parents of the merge %s: %w", short(h.Merge), err)
	case len(ps) != 2 || !strings.EqualFold(ps[0], h.Head) || !strings.EqualFold(ps[1], h.Tip):
		return refuse(fmt.Sprintf("the merge %s is not one of %s at %s into the head %s", short(h.Merge), h.Base, short(h.Tip), short(h.Head)), true)
	}
	env, release, err := e.d.Pushes.WorkflowsEnv(ctx, t.id.Name)
	if release == nil {
		release = func() {}
	}
	switch why, err := workflowsRefusal(err, at, textx.Count(len(h.Workflows), "file", "files"), t.id); {
	case err != nil:
		release()
		return heldPushResult{}, err
	case why != "":
		release()
		return refuse(why, false)
	}
	// A stop before the push acts; once it starts it runs to its end: a stop
	// that cut git push after GitHub took the merge would leave a merge on
	// GitHub with none of what follows a push.
	e.parentMu.Lock()
	stopped := job.stopped
	job.pushing = !stopped
	e.parentMu.Unlock()
	if stopped {
		release()
		return heldPushResult{stopped: true}, nil
	}
	owner, name, _ := strings.Cut(w.Repo, "/")
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), heldPushTimeout)
	err = git.PushLeaseGitHubAs(pctx, h.Clone, owner, name, h.Merge, t.branch, h.Head, env)
	cancel()
	release()
	if err != nil {
		return heldPushResult{}, fmt.Errorf("the push of the merge %s: %w", short(h.Merge), err)
	}
	return heldPushResult{pushed: true}, nil
}

// tendHeldPush tends PR work w in phase pushing, the push of its held
// merge, on the loop, under the lease tendFix renewed: while its job runs,
// it waits (said once); once it ended, what follows (heldPushEnd); with no
// job (a restart cut it), recoverHeldPush.
func (e *Engine) tendHeldPush(ctx context.Context, w registry.PRWork) {
	read, held := e.heldMergeOf(w)
	merge := ""
	if held {
		merge = read.h.Merge
	}
	job := e.parentJobOf(w.ID, jobHeldPush, w.Cycle, merge)
	if job == nil {
		e.recoverHeldPush(ctx, w, read, held)
		return
	}
	if !job.ended() {
		e.fixNote(ctx, w, "held push: runs", fmt.Sprintf("magnum pushes the held merge %s off the loop", textx.ShortSHA(merge)))
		return
	}
	e.forgetParentJob(w.ID, job)
	if e.bgCtx.Err() != nil { // a drain cut it: the next daemon goes on from the record and GitHub's head
		return
	}
	e.heldPushEnd(ctx, w, read, job)
}

// heldPushEnd is the end of the push of PR work w's held merge (read) its
// job found: the phase back to held and the lease released first, then
// what follows a push GitHub has (heldPushed), or why nothing was pushed
// (fix.failed and an alert), the held merge dropped when that is why, kept
// otherwise for P, with its attention and the calls the loop carried.
func (e *Engine) heldPushEnd(ctx context.Context, w registry.PRWork, read heldRead, job *parentJob) {
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkPushing}, registry.PRWorkHeld, nil); err != nil {
		e.log.Warn("fix lane: end the push of a held merge", "work", w.ID, "err", err)
	}
	e.releaseLease(ctx, w)
	label, r := workKey(w), job.held
	e.parentMu.Lock()
	stopped := job.stopped && !job.pushing // a stop cut it before the push: whatever it was doing ends with it
	e.parentMu.Unlock()
	if stopped && !r.pushed && !r.landed {
		r.stopped, job.err = true, nil
	}
	switch {
	case job.err == nil && (r.pushed || r.landed):
		found := ""
		if r.landed {
			found = "the push"
		}
		e.heldPushed(ctx, read, found)
		return
	case job.err == nil && r.stopped:
		e.event(ctx, w.TaskID, "fix.stopped", registry.PhaseInfo, label+": you stopped the push of the held merge before it began: nothing was "+
			"pushed, and the merge stays held for P")
		return
	}
	// fix_alerts.go reads the alert's kind by these words: the merge kept
	// held for P (nothingPushedWords, heldPanickedLead), or dropped
	// (heldDroppedWords, news)
	why := label + ": " + r.refused + nothingPushedWords
	switch {
	case job.err != nil && strings.Contains(job.err.Error(), "panicked"):
		why = fmt.Sprintf("%s: %s%v; the merge stays held, and P asks its push again", label, heldPanickedLead, job.err)
	case job.err != nil:
		why = label + ": " + textx.Clip(textx.FirstLine(job.err.Error()), 300) + nothingPushedWords
	case r.drop:
		why = label + ": " + r.refused + heldDroppedWords
	}
	if r.drop && job.err == nil {
		how := heldDropStale
		if r.closed {
			how = heldDropClosed
		}
		e.dropHeldMerge(ctx, read, r.refused, how)
	}
	e.event(ctx, w.TaskID, "fix.failed", registry.PhaseFail, why)
	if !r.closed || job.err != nil { // a PR that closed or merged needs nothing of you
		e.alert(ctx, w.TaskID, why)
	}
}

// recoverHeldPush ends PR work w's phase pushing whose push no job of this
// daemon's runs (a restart cut it; read, its held merge, held: there is
// one), once tendFix took the lease that ran out: no fixer ran, so nothing
// failed. GitHub's head the merge is a merge GitHub took: settled as pushed
// (heldLanded). Otherwise the phase goes back to held and the merge stays
// held, its attention and the calls the loop carried with it: P asks its
// push again.
func (e *Engine) recoverHeldPush(ctx context.Context, w registry.PRWork, read heldRead, held bool) {
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkPushing}, registry.PRWorkHeld, nil); err != nil {
		e.log.Warn("fix lane: end a cut push of a held merge", "work", w.ID, "err", err)
		return
	}
	defer e.releaseLease(ctx, w)
	if !held {
		e.event(ctx, w.TaskID, "fix.ended", registry.PhaseInfo, workKey(w)+": the push of the held merge ends: a daemon restart cut it, and "+
			"the factory holds no merge of the PR now")
		return
	}
	if head := e.gitHubHead(ctx, w); strings.EqualFold(head, read.h.Merge) {
		e.heldLanded(ctx, read, "the restart")
		return
	}
	e.event(ctx, w.TaskID, "fix.ended", registry.PhaseInfo, workKey(w)+": the push of the held merge ends: a daemon restart cut it; the merge "+
		"stays held for P")
}

// stopHeldPush answers a stop of PR work w's loop in phase pushing while
// the push of its held merge runs (ok false: no job runs it): a stop before
// the push acts (the job is cancelled, nothing is pushed, the merge stays
// held), one during it hears that it came too late.
func (e *Engine) stopHeldPush(w registry.PRWork) (string, bool) {
	e.parentMu.Lock()
	defer e.parentMu.Unlock()
	job := e.parentJobs[w.ID]
	if job == nil || job.kind != jobHeldPush || job.ended() {
		return "", false
	}
	if job.pushing {
		return "nothing to stop: magnum pushes the held merge of " + workKey(w) + " already", true
	}
	job.stopped = true
	job.cancel()
	return "stopped the push of the held merge of " + workKey(w) + ": nothing was pushed, and the merge stays held for P", true
}

package factory

// The fixer's merge that `magnum push` handed over (exit 4, status daemon:
// the merge carries the base's workflow files, which the pane's token may
// not push; the port of the engine's pushHanded and handedMerge). The
// settle of a turn that pushed looks first, off the loop (a jobHanded
// step, WorkMerge), whether the head the fixer left is such a merge:
// GitHub still has the turn's HeadBefore, the head is one merge, by the
// fixer App's bot as author and committer, with HeadBefore as its first
// parent (exact: the daemon's Workflows token carries the merge alone,
// never a fixer's commit beyond it), and it changes workflow files; for a
// merge bound to its y, its second parent is the tip the question named.
// Then the base is fetched and the merge pushed as the daemon's own merge
// is (pushMerge), with fix.parent_pushed, and the settle confirms that
// head as any push (notePush follows its confirmation). A refusal ends the
// loop needing you, with the merge by hand and the calls the loop carries,
// but for a merge whose only fault is that it keeps the PR's own workflow
// changes: that one is held for your y (fix_held_merge.go), and the loop
// ends needing you with "merge ready" and the calls it carries. A push that carries the
// fixer's commits beside a merge that brings the base's workflow changes
// (a held cycle's push turn after a conflict: U3 of the brief check) is no
// handed merge and is not pushed: it needs you with the merge by hand. A
// restart during the push goes on from GitHub's head: GitHub at the merge
// is the push confirmed, GitHub still at HeadBefore hands it over again.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/textx"
)

// settledHandRefused is a turn whose fixer's merge `magnum push` handed
// over and the daemon would not push: its words are the turn's Why.
const settledHandRefused = "hand_refused"

// handedResult is what the push of a fixer's merge handed over found: the
// head was one (handed) and pushed, or why nothing was (refused), or the
// merge held for your y in place of that refusal (held: holdMerge, its
// refusal's words kept for the merge by hand when its record cannot be
// written).
type handedResult struct {
	handed  bool
	refused string
	held    *fixwork.HeldMerge
}

// handedPush is the settle's step of the fixer's turn t of PR work w,
// whose report lists its push rep (the file's doc), before its
// confirmation: stop says the settle waits (the step runs off the loop) or
// ended the loop; else the settle confirms the push.
func (e *Engine) handedPush(ctx context.Context, w registry.PRWork, t *fixerTurn, rep fixwork.FixReport) (stop bool) {
	git := e.mergeGit()
	switch {
	case git == nil:
		return false
	case t.Local != nil && t.Local.Carried != "": // fix_carry.go: the carry's merge is no merge of the base
		return e.carriedHanded(ctx, git, w, t, rep)
	}
	run, why := e.fixRunOf(ctx, w)
	if why != "" || run.pr.BaseRef == "" {
		return false
	}
	id, who, app := e.fixerSignature(run.role.Identity)
	if !app {
		return false
	}
	head, err := git.RevParse(ctx, t.CheckoutPath, "HEAD")
	if err != nil || head == t.HeadBefore || !slices.ContainsFunc(rep.Pushed, func(c fixwork.FixCommit) bool { return strings.HasPrefix(head, c.SHA) }) {
		return false // the confirmation says what is wrong
	}
	if job := e.parentJobOf(w.ID, jobHanded, w.Cycle, head); job != nil {
		if !job.ended() {
			e.fixNote(ctx, w, "handed: runs", fmt.Sprintf("magnum pushes the fixer's merge %s off the loop: the settle waits", textx.ShortSHA(head)))
			return true
		}
		switch {
		case e.bgCtx.Err() != nil:
			return true
		case job.err != nil:
			e.forgetParentJob(w.ID, job)
			e.failTurn(ctx, w, *t, fmt.Sprintf("fix settle failed: magnum's push of %s's merge %s: %v", run.role.Name, textx.ShortSHA(head), job.err))
			return true
		case job.handed.held != nil: // fix_held_merge.go: yours to read and push
			e.forgetParentJob(w.ID, job)
			e.mergeHeld(ctx, w, *t, *job.handed.held, job.handed.refused)
			return true
		case job.handed.refused != "":
			e.forgetParentJob(w.ID, job)
			e.handRefused(ctx, w, *t, run, job.handed.refused)
			return true
		}
		return false // kept for this head: the confirmation's next looks need no new step
	}
	// The local reads first, on the loop: a push that is no merge carrying
	// workflow files (every fixer's push but a handed one) starts no step.
	commits, err := git.FirstParentIdentities(ctx, t.CheckoutPath, t.HeadBefore, head)
	if err != nil {
		return false
	}
	workflows, err := git.ChangedPaths(ctx, t.CheckoutPath, t.HeadBefore, head, fixwork.WorkflowsPath)
	if err != nil || len(workflows) == 0 {
		return false
	}
	l := e.loopOf(w)
	h := handedHead{workflows: len(workflows), findings: heldFindings(w, l)}
	if h.tip, h.handed = fixwork.HandedMergeOf(commits, t.HeadBefore, who.Email); !h.handed {
		if h.beside, h.handed = besideMerge(commits, who.Email); !h.handed {
			return false
		}
	}
	in := parentIn{w: w, role: run.role, pr: run.pr, fc: e.turnCheckout(w, *t), mode: l.Mode, asked: l.Asked, as: e.pollIdentity(w)}
	turn := *t
	e.goParent(w, jobHanded, head, "push of the fixer's merge of the parent of "+workKey(w), func(ctx context.Context, job *parentJob) error {
		var err error
		job.handed, err = e.pushHanded(ctx, git, in, turn, id.Name, h, head)
		return err
	})
	e.fixNote(ctx, w, "handed: runs", fmt.Sprintf("magnum pushes the fixer's merge %s off the loop: the settle waits", textx.ShortSHA(head)))
	return true
}

// carriedHanded is handedPush of a push turn t of PR work w in a cycle
// that carried someone else's push into the fixer's held commits
// (t.Local.Carried; P3-6 of the carry's review). No merge is handed over
// from such a push: it carries the carry's merge, someone else's commits
// and the fixer's beside any merge of the base, and magnum pushes a merge
// that brings workflow changes with its own Workflows token for the merge
// of the base alone (HandedMergeOf; U3: never beside the fixer's commits).
// So a push whose change from the turn's HeadBefore holds workflow files,
// which the pane's token may not push (`magnum push` hands it over), and
// that GitHub does not have, ends the loop needing you with the merge by
// hand, as U3's refusal does, the checkout's HEAD kept under its ref
// (keptWords); every other push is the confirmation's (false).
func (e *Engine) carriedHanded(ctx context.Context, git MergeGit, w registry.PRWork, t *fixerTurn, rep fixwork.FixReport) bool {
	head, err := git.RevParse(ctx, t.CheckoutPath, "HEAD")
	if err != nil || head == t.HeadBefore {
		return false
	}
	if head != t.Local.Carried && !slices.ContainsFunc(rep.Pushed, func(c fixwork.FixCommit) bool { return strings.HasPrefix(head, c.SHA) }) {
		return false // the confirmation says what is wrong
	}
	var workflows []string
	if err := git.Isolated(ctx, t.CheckoutPath, func(iso string) (err error) {
		workflows, err = git.ChangedPaths(ctx, iso, t.HeadBefore, head, fixwork.WorkflowsPath)
		return err
	}); err != nil || len(workflows) == 0 {
		return false
	}
	run, why := e.fixRunOf(ctx, w)
	if why != "" || e.gitHubHead(ctx, w) != t.HeadBefore { // pushed by the pane, the branch moved, or GitHub did not say: the confirmation judges it
		return false
	}
	refused := fmt.Sprintf("its push after the factory's merge %s of someone else's push carries workflow changes (%s), which magnum "+
		"pushes with its own Workflows token only for a merge of the base alone, never beside the fixer's commits or another merge",
		textx.ShortSHA(t.Local.Carried), textx.Count(len(workflows), "file", "files"))
	e.handRefused(ctx, w, *t, run, refused+e.keptWords(ctx, w, t.Local.Base, head))
	return true
}

// handedHead is what the loop's local reads found of a head a fixer's turn
// left: one merge by the bot of tip (beside 0), or its merge with beside
// commits of the fixer's on top (U3), carrying workflows workflow files;
// findings says the loop's findings wait for the next fix after the push
// of such a merge held for your y (heldFindings).
type handedHead struct {
	handed    bool
	tip       string
	beside    int
	workflows int
	findings  bool
}

// pushHanded is the handed step off the loop (the file's doc) of head, the
// head the fixer's turn t left in its checkout (h, the loop's reads of it),
// as the fixer identity name.
func (e *Engine) pushHanded(ctx context.Context, git MergeGit, in parentIn, t fixerTurn, name string, h handedHead, head string) (handedResult, error) {
	w, base := in.w, in.pr.BaseRef
	if e.gitHubHead(ctx, w) != t.HeadBefore { // pushed by the pane, the branch moved, or GitHub did not say: the confirmation judges it
		return handedResult{}, nil
	}
	dir, tip := t.CheckoutPath, h.tip
	if h.beside > 0 { // U3: the Workflows token carries the merge alone
		return handedResult{refused: fmt.Sprintf("its push carries %s beside its merge of %s, and the merge brings workflow changes (%s), "+
			"which magnum pushes with its own Workflows token for the merge alone", textx.Count(h.beside, "commit", "commits"), base,
			textx.Count(h.workflows, "file", "files"))}, nil
	}
	if a := in.asked; a != nil && in.mode == FixModeMerge && !strings.EqualFold(tip, a.Tip) { // fix_parent_request.go: the tip the y named
		return handedResult{handed: true, refused: fmt.Sprintf("it merges %s at %s, not the tip %s you were asked about", base, textx.ShortSHA(tip),
			textx.ShortSHA(a.Tip))}, nil
	}
	// the tip GitHub names is in the checkout's git after this fetch, whose
	// forced refspec also writes over any ref of the base the pane wrote
	clone := in.fc.MainClone
	if clone == "" && e.d.Copies != nil {
		clone, _ = e.d.Copies.FixClone(ctx, w)
	}
	if err := fetchBase(ctx, git, cmp.Or(clone, dir), base, e.requestFetchBound()); err != nil { // fix_base.go, its error as it is
		return handedResult{}, err
	}
	id := e.cfg.IdentityByName(name)
	b := fixwork.Conflict{Base: base, SHA: tip}
	push, refused, err := e.pushMerge(ctx, git, in, id, t.HeadBefore, head, b)
	switch {
	case err != nil:
		return handedResult{}, err
	case len(refused.Own) > 0: // fix_held_merge.go: yours to read and push, or the merge by hand when it cannot be held
		held, why := e.holdMerge(ctx, git, in, id, t.HeadBefore, head, b, refused, h.findings)
		if why != "" {
			return handedResult{handed: true, refused: why}, nil
		}
		return handedResult{handed: true, held: held, refused: refused.Why}, nil
	case refused.Why != "":
		return handedResult{handed: true, refused: refused.Why}, nil
	}
	err = push.run(ctx)
	push.release()
	if err != nil {
		return handedResult{}, fmt.Errorf("the push of the merge %s: %w", textx.ShortSHA(head), err)
	}
	as := id.Login
	if push.workflows {
		as += " " + workflowsWord
	}
	e.event(ctx, w.TaskID, "fix.parent_pushed", registry.PhaseInfo, fmt.Sprintf("%s: magnum pushed %s's merge of %s at %s into %s as %s: the "+
		"head is %s", workKey(w), in.role.Name, base, textx.ShortSHA(tip), workKey(w), as, textx.ShortSHA(head)))
	return handedResult{handed: true}, nil
}

// gitHubHead is PR work w's head as GitHub shows it now, "" when it cannot
// be read (no GitHub in this build, a read that failed).
func (e *Engine) gitHubHead(ctx context.Context, w registry.PRWork) string {
	if e.d.GitHub == nil {
		return ""
	}
	v, err := e.d.GitHub.ViewPR(ctx, w.Repo, w.Number)
	if err != nil {
		e.log.Info("fix lane: the PR's head on GitHub before the push of a handed merge", "work", w.ID, "err", err)
		return ""
	}
	return v.HeadSHA
}

// besideMerge reports whether commits, a fixer's first-parent chain
// (newest first), hold a merge by the bot (email) and n commits beside it:
// a push of fixes with the merge they sit on.
func besideMerge(commits []gitx.CommitIdentity, email string) (int, bool) {
	if len(commits) < 2 {
		return 0, false
	}
	merge := slices.IndexFunc(commits, func(c gitx.CommitIdentity) bool {
		return len(c.Parents) == 2 && strings.EqualFold(c.AuthorEmail, email) && strings.EqualFold(c.CommitterEmail, email)
	})
	if merge < 0 {
		return 0, false
	}
	return len(commits) - 1, true
}

// handRefused ends PR work w's loop whose fixer's merge, handed over in
// turn t, the daemon would not push (why): the turn settled needing you
// with the merge by hand (fixwork.HandRefusedWords), and the calls the
// loop carries with it (afterSettle).
func (e *Engine) handRefused(ctx context.Context, w registry.PRWork, t fixerTurn, run *fixRun, why string) {
	key := workKey(w)
	c := fixwork.Conflict{}
	if rec, ok := e.cycleParent(w); ok {
		c = rec.conflict()
	}
	t.State, t.Outcome, t.Settled = turnSettled, settledHandRefused, e.now().UTC()
	t.Why = "fix: " + fixwork.HandRefusedWords(run.role.Name, key, why, fixwork.MergeByHand(key, run.pr.HeadRef, c, why))
	if err := e.writeTurn(w, t); err != nil {
		e.fixNote(ctx, w, "turn record", "the turn's record cannot be written ("+err.Error()+"): the settle waits")
		return
	}
	e.afterSettle(ctx, w, t)
}

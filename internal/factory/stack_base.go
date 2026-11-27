package factory

// The stack's base check (the operator's choice of 2026-11-26). A stacked
// task B whose branch started from a newer commit of the repository's base
// than the settled head of the task A it is stacked on holds base commits A
// lacks; B's PR, on A's branch, would show them as B's own changes (a
// stacked PR elsewhere showed about 2,000 unrelated lines that way). So the
// factory checks, from git and GitHub, whether A's settled head holds the
// newest base commit B's branch holds (baseGap: the merge base of B's head
// with the commit the base is at on GitHub, read in a repository of the
// factory's own; stack.json's gap, read again only when B's head or A's
// settled head moved): at the stack request (its answer warns, and the
// task card's STACK line and B's ready card say it), at B's card, at your
// push of B's card and at B's publish.
//
// When A lacks it, A merges the base first, and B then merges A's new
// settled head:
//   - A unpublished: B's card sends A back from its own card when A waits
//     there (atCardAgain), and A's ready stage merges that commit before it
//     draws a card (mergeForStacked), through the path a task's merge of
//     its base takes (mergeBaseInto: a clean merge is the factory's own
//     commit as the repository's fixer App, its checks with no writer turn
//     and no local round; a conflict, or no fixer App, is the writer's turn,
//     and a resolved conflict gets the narrow round). A's new card sends B,
//     waiting at its own, back to merge A's new head (wakeStacked).
//   - A published: the factory queues A's merge of its parent, a merge-only
//     fix loop (MergeParent, as for a stacked PR once its lower task
//     merged), once per check; its push moves A's settled head, which B
//     merges at its next pass.
// Until A's settled head holds it, your push of B's card is refused and
// B's publish waits, with words that name why and what A does (A at work, A
// waiting on you, the queue's answer). A B on the same base as A, or an
// older one, merges nothing more.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/textx"
)

// stackGap is stack.json's base check: B's head (Head) and A's settled
// head (Base) it read, the newest commit of the repository's base B's
// branch holds that A's settled head lacks (Lacks, "" for none), when, and
// for a published A the answer of the queue of its merge of the base
// (Asked, "" before one).
type stackGap struct {
	Head  string    `json:"head"`
	Base  string    `json:"base"`
	Lacks string    `json:"lacks,omitempty"`
	At    time.Time `json:"at"`
	Asked string    `json:"asked,omitempty"`
}

// lacksNow reports whether gap, a check of stack rec, still says what the
// stacked task's settled base lacks: read at rec's base, with a commit A's
// head lacks.
func (rec stackRecord) lacksNow() (string, bool) {
	if rec.Gap == nil || rec.Gap.Lacks == "" || rec.Gap.Base != rec.Base || rec.Ended != nil {
		return "", false
	}
	return rec.Gap.Lacks, true
}

// baseGap is stacked task t's base check at its head, for its stack rec
// (its base A's settled head), recorded in stack.json and returned: the
// newest commit of the repository's base t's branch holds, the merge base
// of the head with the commit the base is at on GitHub (baseOnGitHub, read
// in a repository of the factory's own on path's objects: a copy, or the
// main clone, whose objects the copies share), and whether rec's base holds
// it. A check of the same head and base is read from rec, not made again.
func (e *Engine) baseGap(ctx context.Context, t registry.Task, rec *stackRecord, path string) (stackGap, error) {
	head := t.HeadSHA
	if rec.Ended != nil || rec.Base == "" || head == "" {
		return stackGap{}, nil
	}
	if g := rec.Gap; g != nil && g.Head == head && g.Base == rec.Base {
		return *g, nil
	}
	repo, err := e.factoryRepo(t)
	if err != nil {
		return stackGap{}, err
	}
	g := stackGap{Head: head, Base: rec.Base, At: e.now()}
	if _, err := e.baseOnGitHub(ctx, repo, Copy{Path: path}, head, func(iso string, b gitHubBase) error {
		has, err := e.d.Git.IsAncestor(ctx, iso, b.base, rec.Base)
		if err == nil && !has {
			g.Lacks = b.base
		}
		return err
	}); err != nil {
		return stackGap{}, fmt.Errorf("the factory cannot tell whether %s holds the base %s starts from: %w", rec.baseName(), TaskKey(t), err)
	}
	rec.Gap = &g
	if err := writeJSON(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), stackFile), rec); err != nil {
		return g, err
	}
	if g.Lacks != "" {
		e.event(ctx, t.ID, "stack", registry.PhaseInfo, fmt.Sprintf("%s's branch holds %s, which %s lacks: %s merges %s first, then %s "+
			"merges its new head, and %s's push waits for it", TaskKey(t), baseCommit(repo, g.Lacks), rec.baseName(), rec.Key, baseOf(repo),
			TaskKey(t), TaskKey(t)))
	}
	return g, nil
}

// baseCommit names sha, a commit of repo's base, in words: "master's
// abc1234abc12".
func baseCommit(repo config.FactoryRepo, sha string) string { return baseOf(repo) + "'s " + short(sha) }

// gapWait is why stacked task t's push waits on the base check gap of its
// stack rec on task a, with what a does about it (aDoes).
func gapWait(t, a registry.Task, repo config.FactoryRepo, lacks, aDoes string) string {
	return fmt.Sprintf("waits for %s to merge %s first: %s's branch holds it and %s's head lacks it, so %s's PR would show %s's "+
		"commits as its own; %s", TaskKey(a), baseCommit(repo, lacks), TaskKey(t), TaskKey(a), TaskKey(t), baseOf(repo), aDoes)
}

// gapNudge has task a, below stacked task t whose base check found that a
// lacks the commit lacks of the base, take its merge of the base, and says
// what a does: a waiting at its ready card goes back to its ready stage,
// which merges it (atCardAgain, mergeForStacked); a published one's merge
// of its parent is queued once per check (gap.Asked, in t's stack.json); a
// task at work merges it at its card; one waiting on you elsewhere waits
// for you first.
func (e *Engine) gapNudge(ctx context.Context, t, a registry.Task, rec *stackRecord, lacks string) string {
	repo := e.cfgRepo(a)
	base, ka := baseOf(repo), TaskKey(a)
	switch {
	case a.PRNumber > 0:
		if rec.Gap.Asked == "" {
			res, err := e.queueParentMerge(ctx, a)
			if err != nil {
				res = textx.Clip(textx.FirstLine(err.Error()), 300) + fmt.Sprintf("; P on %s's row merges %s into #%d", ka, base, a.PRNumber)
			}
			rec.Gap.Asked = res
			if err := writeJSON(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), stackFile), rec); err != nil {
				e.log.Warn("record a stack's queued merge of the base", "task", t.ID, "err", err)
			}
			e.event(ctx, t.ID, "stack", registry.PhaseInfo, fmt.Sprintf("%s's merge of %s into #%d, for %s's base: %s", ka, base, a.PRNumber,
				TaskKey(t), res))
		}
		return fmt.Sprintf("%s's merge of %s into #%d: %s", ka, base, a.PRNumber, rec.Gap.Asked)
	case a.State == registry.TaskNeedsYou && strings.HasPrefix(a.WaitsWhat, readyWait):
		e.atCardAgain(ctx, a, TaskKey(t)+", stacked on it, holds "+baseCommit(repo, lacks)+": it merges "+base+" first")
		return fmt.Sprintf("the factory sent %s back from its card to merge it", ka)
	case a.State == registry.TaskNeedsYou || a.State == registry.TaskWaiting && waitsOnYou(a):
		return fmt.Sprintf("%s merges it at its card, and waits on you first: %s", ka, textx.Clip(oneLine(a.WaitsWhat), 200))
	case isLive(a):
		return fmt.Sprintf("%s is at work at its %s stage, and merges it at its card", ka, a.Stage)
	}
	return fmt.Sprintf("%s is %s: unstack %s (s on its task card) to push it alone", ka, a.State, TaskKey(t))
}

// queueParentMerge queues published task a's merge of its parent, a
// merge-only fix loop, through the merge-parent request's own path
// (MergeParent, unbound as `--yes` is), its answer.
func (e *Engine) queueParentMerge(ctx context.Context, a registry.Task) (string, error) {
	if e.d.Fixes == nil {
		return "", errors.New("this factory daemon runs no fix loops")
	}
	ref := PRRef{Repo: a.Repo, Number: a.PRNumber}
	p := MergeParentPayload{PRRef: ref, Surface: "stack"}
	return e.boundRequest(ctx, ReqMergeParent, ref, false, nil, false, func(w PRWorker) (string, error) { return w.MergeParent(ctx, p) })
}

// stackGapRefusal is why stacked task t's push (or publish) waits on its
// base check ("" for none): the check of its head, made or read
// (baseGap, on the main clone's objects), and, when the task below lacks
// the commit, what it does about it (gapNudge). A check that cannot be made
// refuses too, with why: the push waits for a check that can.
func (e *Engine) stackGapRefusal(ctx context.Context, t, a registry.Task, rec *stackRecord) string {
	repo := e.cfgRepo(t)
	g, err := e.baseGap(ctx, t, rec, repo.MainClone)
	switch {
	case err != nil:
		return textx.Clip(textx.FirstLine(err.Error()), 300) + "; push again once it can"
	case g.Lacks == "":
		return ""
	}
	return gapWait(t, a, repo, g.Lacks, e.gapNudge(ctx, t, a, rec, g.Lacks))
}

// stackCheckAtCard is task t's base check at the ready card its stage's
// pass drew, on copy c, when t is stacked: when the task below lacks the
// commit of the base t's branch holds, it is nudged to merge it (gapNudge:
// sent back from its own card when it waits there), so that it does while
// you read t's card. A check that cannot be made is logged: your push makes
// it again.
func (e *Engine) stackCheckAtCard(ctx context.Context, t registry.Task, c Copy) {
	rec, ok := e.stackOf(t.ID)
	if !ok {
		return
	}
	g, err := e.baseGap(ctx, t, &rec, c.Path)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			e.log.Info("a stacked task's base check at its card", "task", t.ID, "err", err)
		}
		return
	case g.Lacks == "":
		return
	}
	if a, err := e.reg.TaskByID(ctx, rec.On); err == nil {
		e.gapNudge(ctx, t, a, &rec, g.Lacks)
	}
}

// stackedOn are the tasks whose stack (stack.json, not ended) is on task
// a, with their stacks.
func (e *Engine) stackedOn(ctx context.Context, a registry.Task) ([]registry.Task, []stackRecord, error) {
	tasks, err := e.reg.Tasks(ctx)
	if err != nil {
		return nil, nil, err
	}
	var on []registry.Task
	var recs []stackRecord
	for _, b := range tasks {
		if rec, ok := e.stackOf(b.ID); ok && rec.On == a.ID {
			on, recs = append(on, b), append(recs, rec)
		}
	}
	return on, recs, nil
}

// mergeForStacked is task a's merge of the base for the tasks stacked on
// it, at its ready stage before it draws a card, in copy c: the first
// commit of the base a stacked task's check found a's settled head lacks
// (stack.json's gap) that a's head lacks too goes into a's head through
// mergeBaseInto, as a task's merge of its base does; back reports whether
// a went back to its coding stage for it.
func (e *Engine) mergeForStacked(ctx context.Context, a registry.Task, c Copy, repo config.FactoryRepo) (back bool, err error) {
	on, recs, err := e.stackedOn(ctx, a)
	if err != nil {
		return false, err
	}
	for i, b := range on {
		lacks, ok := recs[i].lacksNow()
		if !ok {
			continue
		}
		switch has, err := e.d.Git.IsAncestor(ctx, c.Path, lacks, a.HeadSHA); {
		case err != nil:
			return false, err
		case has:
			continue
		}
		name := baseCommit(repo, lacks)
		if w, ok := e.stackWaits[a.ID]; ok && e.now().Before(w.next) { // the copy's guard held the merge: the next try after its backoff
			e.waitOn(ctx, a, waitCopy, w.what)
			return true, heldError{who: waitCopy, what: w.what}
		}
		if err := e.copyIdle(ctx, a); err != nil { // a turn of a's agents in flight in its copy, or you in one of its panes
			if h, ok := errors.AsType[heldError](err); ok {
				e.waitOn(ctx, a, h.who, h.what+" ("+TaskKey(a)+" merges "+name+" then)")
			}
			return true, err
		}
		e.event(ctx, a.ID, "stack", registry.PhaseInfo, fmt.Sprintf("%s, stacked on %s, holds %s, which %s's head %s lacks: %s merges %s "+
			"first, so that %s's PR shows its own change alone", TaskKey(b), TaskKey(a), name, TaskKey(a), short(a.HeadSHA), TaskKey(a),
			baseOf(repo), TaskKey(b)))
		return true, e.mergeBaseInto(ctx, a, c, repo, lacks, name, 0)
	}
	return false, nil
}

// wakeStacked sends each task stacked on task a that waits at its ready
// card back to its ready stage once a's new card is at head, past the base
// its stack has: its next pass merges head and draws its card again, so
// a's merge of the base for it, or a's send back, reaches it with no push
// of yours first.
func (e *Engine) wakeStacked(ctx context.Context, a registry.Task, head string) {
	on, recs, err := e.stackedOn(ctx, a)
	if err != nil {
		e.log.Warn("read the tasks stacked on a task with a new card", "task", a.ID, "err", err)
		return
	}
	for i, b := range on {
		if recs[i].Base != head {
			e.atCardAgain(ctx, b, TaskKey(a)+"'s new card is at "+short(head)+": "+TaskKey(b)+" merges it")
		}
	}
}

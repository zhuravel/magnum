package stacklink

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Task is a factory task as the walk reads it: its id and key (Key), its
// repository and published PR's number (0 for none), and whether it is
// marked never for Codex.
type Task struct {
	ID         int64
	Key        string
	Repo       string
	PRNumber   int
	CodexNever bool
}

// PR is a pull request by repository ("owner/name", any case) and number.
type PR struct {
	Repo   string
	Number int
}

// Same reports whether p and q are the same PR, the repository's name
// compared case aside.
func (p PR) Same(q PR) bool { return p.Number == q.Number && strings.EqualFold(p.Repo, q.Repo) }

// Source is where a walk reads the factory's links: its stack history
// (History: the stack requests it took and its stack records), a task's
// folder (Dir: its stack.json and held.json), a task by id (Task: false
// when there is none), the PRs a task is tied to (TaskPRs: its pr_links
// row and the PR works that name it, by repository and number) and the
// tasks tied to a PR (PRTasks: by pr_links or a PR work's task, by id).
// The factory's is its registry; the review side's, the same registry
// opened read only (internal/factoryread).
type Source interface {
	History(ctx context.Context) (History, error)
	Dir(id int64) string
	Task(ctx context.Context, id int64) (Task, bool, error)
	TaskPRs(ctx context.Context, id int64) ([]PR, error)
	PRTasks(ctx context.Context, pr PR) ([]Task, error)
}

// HeldUnreadError is the walk's failure at a held.json that cannot be
// read: the key of the task whose file it is, and why. Its words name the
// file, which the Codex work waits on until it is right or moved aside.
type HeldUnreadError struct {
	Key string
	Err error
}

// Error names the task's file and why it cannot be read.
func (h HeldUnreadError) Error() string {
	return h.Key + "'s " + HeldFile + " cannot be read (" + h.Err.Error() + ")"
}

// Unwrap is why the file cannot be read.
func (h HeldUnreadError) Unwrap() error { return h.Err }

// HeldWaitWords say what the Codex work of a task waits for while a
// held.json on the walk from it cannot be read (HeldUnreadError), and what
// lifts the hold.
const HeldWaitWords = "its Codex work waits until that file is right, or moved aside (the factory then writes its links back from its " +
	"stack requests)"

// Walk is the tasks task t is linked to by stacks, by id, each once, in
// the order the walk meets them: every task reachable from t through the
// links, either way and however many links away, as a mark reaches them.
// Each task's links are the one its stack.json names, and each its
// held.json and the stack history name (Links over the History, read once
// now). A task met twice (a cycle, two paths) is walked once. A source that
// cannot be read on the way (the history, a held.json: HeldUnreadError)
// fails it all, never a shorter list: the Codex work the list is asked for
// waits.
func Walk(ctx context.Context, src Source, t Task) ([]int64, error) {
	hist, err := src.History(ctx)
	if err != nil {
		return nil, err
	}
	walked, queue := []int64{t.ID}, []int64{t.ID} // every task met, and those whose links are still to read
	add := func(id int64) {
		if id > 0 && !slices.Contains(walked, id) {
			walked, queue = append(walked, id), append(queue, id)
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		dir := src.Dir(id)
		if rec, ok := ReadStack(dir); ok {
			add(rec.On)
		}
		links, _, err := Links(dir, id, hist)
		if err != nil {
			return nil, HeldUnreadError{Key: keyOf(ctx, src, t, id), Err: err}
		}
		for _, h := range links {
			add(h.On)
		}
	}
	return walked[1:], nil
}

// keyOf is the key of task id, which the walk from task t met: t's own,
// the source's, else "task <id>" (a read that fails names it by its id).
func keyOf(ctx context.Context, src Source, t Task, id int64) string {
	if id == t.ID {
		return t.Key
	}
	if lt, ok, err := src.Task(ctx, id); err == nil && ok {
		return lt.Key
	}
	return Key(id, "")
}

// Refs are the PRs task t's work is tied to: its own (its pr_links row, the
// PR works that name it, its published PR), and those of every task the
// walk reaches from it (Walk), each once; marked are the tasks the walk
// reaches that are marked never for Codex, PR or not (t itself is not
// among them: its own mark is the caller's). A read that fails is err.
func Refs(ctx context.Context, src Source, t Task) (refs []PR, marked []Task, err error) {
	if refs, err = ownRefs(ctx, src, t, nil); err != nil {
		return nil, nil, err
	}
	ids, err := Walk(ctx, src, t)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		lt, ok, err := src.Task(ctx, id)
		switch {
		case err != nil:
			return nil, nil, err
		case !ok:
			continue
		}
		if lt.CodexNever {
			marked = append(marked, lt)
		}
		if refs, err = ownRefs(ctx, src, lt, refs); err != nil {
			return nil, nil, err
		}
	}
	return refs, marked, nil
}

// ownRefs adds to refs the PRs task t itself is tied to: its pr_links row
// and the PR works that name it (TaskPRs), and its published PR, each once.
func ownRefs(ctx context.Context, src Source, t Task, refs []PR) ([]PR, error) {
	prs, err := src.TaskPRs(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	add := func(pr PR) {
		if !slices.ContainsFunc(refs, pr.Same) {
			refs = append(refs, pr)
		}
	}
	for _, p := range prs {
		add(p)
	}
	if t.PRNumber > 0 {
		add(PR{Repo: t.Repo, Number: t.PRNumber})
	}
	return refs, nil
}

// PRLinks are the links of a PR: its tasks (Tasks, as PRTasks finds them;
// none for a PR the factory did not publish), the PRs of every task the
// walk reaches from them besides the PR itself (PRs: their own tasks' other
// PRs among them), and the tasks the walk reaches that are marked never for
// Codex (Marked, each once; a task of the PR's own is in Tasks, its mark
// there).
type PRLinks struct {
	Tasks  []Task
	PRs    []PR
	Marked []Task
}

// Linked are the links of pr (PRLinks): its tasks, and for each, Refs. A
// PR with no task has none. A read that fails anywhere is err, never a
// shorter answer.
func Linked(ctx context.Context, src Source, pr PR) (PRLinks, error) {
	ts, err := src.PRTasks(ctx, pr)
	if err != nil {
		return PRLinks{}, err
	}
	out := PRLinks{Tasks: ts}
	for _, t := range ts {
		refs, marked, err := Refs(ctx, src, t)
		if err != nil {
			return PRLinks{}, err
		}
		for _, r := range refs {
			if !r.Same(pr) && !slices.ContainsFunc(out.PRs, r.Same) {
				out.PRs = append(out.PRs, r)
			}
		}
		for _, m := range marked {
			if !slices.ContainsFunc(out.Marked, func(x Task) bool { return x.ID == m.ID }) {
				out.Marked = append(out.Marked, m)
			}
		}
	}
	return out, nil
}

// Work are the tasks and the PRs whose code a work holds, from its own
// tasks and prs: every PR one of the tasks is tied to (its pr_links row,
// the PR works that name it, its published PR: ownRefs), every task tied
// to one of the PRs (PRTasks), and every task a stack links one of the
// tasks to (Walk: both ways, however many links away), until none is new;
// each once, in the order met. It is the work the agents managers' gate
// reads the Codex sessions of (DECISIONS "The agents manager reads a
// work's Codex sessions before every Codex start and text"), on both
// sides: a stacked task's branch holds the code of the task below. A task
// the source does not have is walked by its id. A read that fails anywhere
// (the history, a held.json on the way: HeldUnreadError) is err, never a
// shorter answer: the Codex work it is asked for waits.
func Work(ctx context.Context, src Source, tasks []int64, prs []PR) ([]int64, []PR, error) {
	var outT []int64
	var outP []PR
	walked := map[int64]bool{} // a task a walk met: its own walk meets no other
	for len(tasks) > 0 || len(prs) > 0 {
		if len(prs) > 0 {
			p := prs[0]
			prs = prs[1:]
			if p.Number <= 0 || slices.ContainsFunc(outP, p.Same) {
				continue
			}
			outP = append(outP, p)
			ts, err := src.PRTasks(ctx, p)
			if err != nil {
				return nil, nil, err
			}
			for _, t := range ts {
				tasks = append(tasks, t.ID)
			}
			continue
		}
		id := tasks[0]
		tasks = tasks[1:]
		if id <= 0 || slices.Contains(outT, id) {
			continue
		}
		outT = append(outT, id)
		t, ok, err := src.Task(ctx, id)
		switch {
		case err != nil:
			return nil, nil, err
		case !ok:
			t = Task{ID: id, Key: Key(id, "")}
		}
		if prs, err = ownRefs(ctx, src, t, prs); err != nil {
			return nil, nil, err
		}
		if walked[id] {
			continue
		}
		linked, err := Walk(ctx, src, t)
		if err != nil {
			return nil, nil, err
		}
		walked[id] = true
		for _, l := range linked {
			walked[l] = true
			tasks = append(tasks, l)
		}
	}
	return outT, outP, nil
}

// String names the PR as the words do: "owner/name#N".
func (p PR) String() string { return fmt.Sprintf("%s#%d", p.Repo, p.Number) }

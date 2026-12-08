package registry

import (
	"context"
	"errors"

	"github.com/zhuravel/magnum/internal/factory/stacklink"
)

// LinkSource is the factory's stack links as stacklink's walk reads them
// (a stacklink.Source): this registry (the stack history, the tasks, the
// PRs they are tied to) and the tasks' folders, which dir names. The
// factory's engine walks it for its marks and its fixer's checks, and its
// runtime for the gate's read of a work's Codex sessions (stacklink.Work);
// magnum's review side walks the same registry, read only, with the same
// code (internal/factoryread).
type LinkSource struct {
	r   *Registry
	dir func(id int64) string
}

// Links is r's LinkSource, task id's folder dir(id).
func (r *Registry) Links(dir func(id int64) string) LinkSource { return LinkSource{r: r, dir: dir} }

// History is the stack history, read now: every task each task was ever
// stacked with, from the stack requests the factory took (an unstack, or
// one that does not parse, names no pair) and from the stacks' records
// (the effects of kind stacklink.EffectKind, in any state), which name the
// pair even when its request ended failed after the stack took.
func (s LinkSource) History(ctx context.Context) (stacklink.History, error) {
	qs, err := s.r.DoneRequests(ctx, stacklink.RequestKind)
	if err != nil {
		return nil, err
	}
	efs, err := s.r.EffectsOfKind(ctx, stacklink.EffectKind)
	if err != nil {
		return nil, err
	}
	payloads := make([][]byte, 0, len(qs))
	for _, q := range qs {
		payloads = append(payloads, q.Payload)
	}
	keys := make([]string, 0, len(efs))
	for _, ef := range efs {
		keys = append(keys, ef.Key)
	}
	return stacklink.NewHistory(payloads, keys), nil
}

// Dir is task id's folder.
func (s LinkSource) Dir(id int64) string { return s.dir(id) }

// Task is task id from the registry; false when there is none.
func (s LinkSource) Task(ctx context.Context, id int64) (stacklink.Task, bool, error) {
	t, err := s.r.TaskByID(ctx, id)
	switch {
	case errors.Is(err, ErrNotFound):
		return stacklink.Task{}, false, nil
	case err != nil:
		return stacklink.Task{}, false, err
	}
	return LinkTask(t), true, nil
}

// TaskPRs are the PRs task id is tied to (Registry.TaskPRs).
func (s LinkSource) TaskPRs(ctx context.Context, id int64) ([]stacklink.PR, error) {
	prs, err := s.r.TaskPRs(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]stacklink.PR, 0, len(prs))
	for _, p := range prs {
		out = append(out, stacklink.PR{Repo: p.Repo, Number: p.Number})
	}
	return out, nil
}

// PRTasks are the tasks tied to pr (Registry.PRTasks).
func (s LinkSource) PRTasks(ctx context.Context, pr stacklink.PR) ([]stacklink.Task, error) {
	ts, err := s.r.PRTasks(ctx, pr.Repo, pr.Number)
	if err != nil {
		return nil, err
	}
	out := make([]stacklink.Task, 0, len(ts))
	for _, t := range ts {
		out = append(out, LinkTask(t))
	}
	return out, nil
}

// LinkTask is task t as stacklink's walk reads it: its key is its Jira
// key, else "task <id>" (stacklink.Key).
func LinkTask(t Task) stacklink.Task {
	return stacklink.Task{ID: t.ID, Key: stacklink.Key(t.ID, t.JiraKey), Repo: t.Repo, PRNumber: t.PRNumber, CodexNever: t.CodexNever}
}

package runtime

// The reader of the runtime's agents manager's gate (agents.Deps.Refusals;
// DECISIONS "The agents manager reads a work's Codex sessions before every
// Codex start and text"): before a Codex session of a task's or a PR
// work's row starts or gets a text, the manager reads every Codex session
// that ever ran on that work, in the factory's agents store (the owner and
// liaison rows of its tasks, the fix rows of its PR works) and in magnum's
// registry, read only, for each of its PRs. The work is every task and PR
// tied to it and every task a stack links one of them to (stacklink.Work
// over the factory's registry: the walk the factory's marks and magnum's
// rounds go by), so a stacked task's Codex work reads the work of the task
// below, whose code its branch holds (the T6 fix-3 review's P2-2). The
// runtime's own reads before a Codex role starts (codexClear, fixerClear)
// read the same work, so a refusal anywhere in it hands the role to its
// fallback before the launch (workClear); the gate holds the safety when a
// read comes too late.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/stacklink"
	"github.com/zhuravel/magnum/internal/store"
)

// refusals is the gate's reader of the runtime's agents manager: the Codex
// sessions of the work row prID of the agents store holds (workSessions),
// a task's owner or liaison row's or a PR work's fix row's, and a row of
// no work's own sessions alone. A row that cannot be read is an error,
// which the gate never takes as clear.
func (r *Runtime) refusals(ctx context.Context, prID int64) ([]agents.WorkSession, error) {
	pr, err := r.st.PRByID(ctx, prID)
	if err != nil {
		return nil, fmt.Errorf("read row %d of the factory's agents store: %w", prID, err)
	}
	if id, ok := OwnerTask(pr.NodeID); ok {
		return r.workSessions(ctx, id, 0, "")
	}
	if id, ok := LiaisonTask(pr.NodeID); ok {
		return r.workSessions(ctx, id, 0, "")
	}
	if id, ok := FixWorkOf(pr.NodeID); ok {
		return r.workSessions(ctx, 0, id, "")
	}
	return agents.RegistrySessions(ctx, r.st, "", prID)
}

// workSessions are the Codex sessions that ever ran on the work of task
// (0: none) or PR work work (0: none), in any state: those of the rows of
// the factory's agents store that hold it (the owner and liaison rows of
// each of its tasks, the fix row of each of its PR works), named own (""
// for the runtime's own manager, which reads their former conversations
// itself; app.RegistryFactory for a local round's manager), and those of
// each of its PRs in magnum's registry, read only (app.ReviewPRSessions,
// named app.RegistryReview, each started before the PR's flag was last
// cleared by hand marked so). Its tasks and PRs are the given task, the
// work's task and PR, and from those every PR a task is tied to, every
// task tied to a PR and every task a stack links a task to (stacklink.Work
// over the factory's registry); its PR works, the given one and each of
// its PRs'. A read that fails (a link on the way among them) is the error.
func (r *Runtime) workSessions(ctx context.Context, task, work int64, own string) ([]agents.WorkSession, error) {
	if err := r.fault("work-sessions"); err != nil {
		return nil, err
	}
	works := map[int64]bool{}
	var tasks []int64
	var prs []stacklink.PR
	if work != 0 {
		works[work] = true
		w, err := r.reg.PRWorkByID(ctx, work)
		switch {
		case errors.Is(err, registry.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("read PR work %d: %w", work, err)
		default:
			prs = append(prs, stacklink.PR{Repo: strings.TrimSpace(w.Repo), Number: w.Number})
			tasks = append(tasks, w.TaskID)
		}
	}
	tasks = append(tasks, task)
	tasks, prs, err := stacklink.Work(ctx, r.reg.Links(r.d.Layout.FactoryTaskDir), tasks, prs)
	if err != nil {
		return nil, fmt.Errorf("read the stack links of the work: %w", err)
	}
	for _, p := range prs {
		w, err := r.reg.PRWorkOf(ctx, p.Repo, p.Number)
		switch {
		case errors.Is(err, registry.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("read the PR work of %s: %w", p, err)
		default:
			works[w.ID] = true
		}
	}
	slices.Sort(tasks)
	var nodes []string
	for _, id := range tasks {
		nodes = append(nodes, ownerNode(id), liaisonNode(id))
	}
	for _, id := range sortedIDs(works) {
		nodes = append(nodes, FixNode(id))
	}
	var rows []int64
	for _, n := range nodes {
		pr, err := r.st.PRByNodeID(ctx, n)
		switch {
		case errors.Is(err, store.ErrNotFound): // a row the runtime never made: no session there
		case err != nil:
			return nil, fmt.Errorf("read row %s of the factory's agents store: %w", n, err)
		default:
			rows = append(rows, pr.ID)
		}
	}
	ws, err := agents.RegistrySessions(ctx, r.st, own, rows...)
	if err != nil {
		return nil, err
	}
	for _, p := range prs {
		mws, _, err := app.ReviewPRSessions(ctx, nil, r.d.Layout, p.Repo, p.Number)
		if err != nil {
			return nil, fmt.Errorf("the Codex sessions of %s: %w", p, err)
		}
		ws = append(ws, mws...)
	}
	return ws, nil
}

// sortedIDs are set's ids in order.
func sortedIDs(set map[int64]bool) []int64 {
	out := make([]int64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// WorkSessions are the Codex sessions that ever ran on the work of task
// (0: none) or PR work work (0: none) in the factory's agents store, named
// app.RegistryFactory, and in magnum's registry (workSessions): the work a
// local round's agents manager reads besides its own registry before every
// Codex start and text (evalrun.LocalCase.Sessions).
func (r *Runtime) WorkSessions(ctx context.Context, task, work int64) ([]agents.WorkSession, error) {
	return r.workSessions(ctx, task, work, app.RegistryFactory)
}

// WorkRefusal is the gate's read of the work of task (0: none) or PR work
// work (0: none) with nothing to start or type (agents.Manager.ReadWork
// over workSessions): a *agents.RefusedError naming the first of its Codex
// sessions that holds a refusal, an error of agents.ErrRefusalUnknown when
// the read cannot tell, the context's error when a stop ended it, else
// nil. The local review reads it before a round
// with a Codex role starts, so a refusal marks the task (or the PR's work)
// and the round runs without Codex.
func (r *Runtime) WorkRefusal(ctx context.Context, task, work int64) error {
	ws, err := r.workSessions(ctx, task, work, "")
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("the work's Codex sessions are not read: %w", ctx.Err()) // a stop, never an unknown read
	case err != nil:
		return fmt.Errorf("%w: the work's Codex sessions cannot be read (%w)", agents.ErrRefusalUnknown, err)
	}
	return r.mgr.ReadWork(ctx, ws)
}

// workClear reads the Codex sessions of the work of task or PR work work
// (workSessions) but those of rows read, which the caller read already
// (rowsRefused), for a refusal: one found takes Codex off task in this
// runtime (refuseTask) and queues ev, the refusal of the caller's role
// (its task's, SurfaceSession, or its PR work's), once per refused session;
// refused reports it. unread is a read that cannot tell (the work, a row,
// a rollout), never clear.
func (r *Runtime) workClear(ctx context.Context, task, work int64, read []store.PR, ev Event) (refused bool, unread error) {
	ws, err := r.workSessions(ctx, task, work, "")
	if err != nil {
		return false, err
	}
	ws = slices.DeleteFunc(ws, func(w agents.WorkSession) bool {
		return w.Registry == "" && slices.ContainsFunc(read, func(pr store.PR) bool { return pr.ID == w.Session.PRID })
	})
	err = r.mgr.ReadWork(ctx, ws)
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	if !ok {
		return false, err
	}
	r.refuseTask(task)
	if r.first(fmt.Sprintf("refused-work:%s:%d", rerr.Registry, rerr.Session)) {
		ev.Kind, ev.Reason = EventRefused, refusedReason(agents.KindCodex, refusedHealth(rerr.End))
		r.emit("", ev)
	}
	return true, nil
}

package app

// The readers of the agents managers' gate (agents.Deps.Refusals; DECISIONS
// "The agents manager reads a work's Codex sessions before every Codex start
// and text"): before a Codex session of a PR starts or gets a text, the
// manager reads every Codex session that ever ran on the PR's work, in its
// own registry and in the other daemon's, so a refusal one of them holds
// starts and types nothing. The untagged App's manager (the review daemon,
// the CLI) reads its own registry's sessions of the PR and the factory's
// (reviewReader); a tagged App's (an eval replay, the factory's local
// round) reads its own registry's and the work its caller gives it
// (Options.Work, workReader), and with none refuses every Codex start and
// text. A session started before the PR's
// Codex flag was last cleared by hand (`magnum codex-flag clear`) is passed
// over, but for the conversation a start resumes: the clear is the
// operator's word that Codex may work on the PR again, never that it may
// see the conversation it refused. The PR's work is the PR and every task
// and PR a stack links to it (factoryWork: stacklink.Work over the
// factory's registry, the walk the factory's marks and magnum's rounds go
// by), since a stacked task's branch holds the code of the task below (the
// T6 fix-3 review's P2-2). A clear is a word about the PR it names alone
// (the T6 fix-4 review's P2-1): it passes over the sessions the PR's own
// rows hold (magnum's of the PR, the factory's of its own tasks and PR
// works), never those of the work a stack links to it; magnum's sessions
// of a linked PR take that PR's own clear, and the factory's rows of a
// linked task or PR work take none, as the factory's own gate reads them.
// The other daemon's registry is read the way factoryread reads the
// factory's (store.ReadForeign: mode=ro, whatever its schema, never
// created or migrated, no row written, closed after each read; the T6
// fix-3 review's P2-1); a read that fails is a read that cannot tell,
// which the gate never takes as clear.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/stacklink"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// The names of the registries a gate of another registry reads, which a
// refusal found there names (agents.RefusedError.Registry).
const (
	RegistryReview  = "magnum's registry"
	RegistryFactory = "the factory's agents store"
)

// reviewReader is the gate's reader of the untagged App's manager, over its
// registry st (magnum's, or a dry run's copy of it): the Codex sessions of
// row prID there, and those of the rest of the PR's work (linkedWork: the
// factory's, and st's of every PR a stack links to it, named RegistryReview
// and their PR, so a refusal there says where it is: the T6 fix-5 review's
// P3-1), those of the PR's own rows started before the PR's flag was last
// cleared by hand marked so, and those of a linked PR before that PR's own
// clear.
func reviewReader(st *store.Store, l paths.Layout) agents.WorkReader {
	return func(ctx context.Context, prID int64) ([]agents.WorkSession, error) {
		ws, err := agents.RegistrySessions(ctx, st, "", prID)
		if err != nil {
			return nil, err
		}
		cleared, err := st.CodexFlagClearedAt(ctx, prID)
		if err != nil {
			return nil, fmt.Errorf("read when the PR's Codex flag was cleared: %w", err)
		}
		markCleared(ws, cleared)
		pr, err := st.PRByID(ctx, prID)
		if errors.Is(err, store.ErrNotFound) {
			return ws, nil
		}
		if err != nil {
			return nil, err
		}
		repo, err := st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			return nil, err
		}
		more, err := linkedWork(ctx, st, RegistryReview, l, repo.FullName(), pr.Number, cleared)
		if err != nil {
			return nil, err
		}
		return append(ws, more...), nil
	}
}

// workReader is the gate's reader of a tagged App's manager, over its own
// registry st (an eval replay's, a local round's): the Codex sessions of
// row prID there and those of the work its rounds review outside it
// (Options.Work), whose read that fails is the reader's error.
func workReader(st *store.Store, work func(ctx context.Context) ([]agents.WorkSession, error)) agents.WorkReader {
	return func(ctx context.Context, prID int64) ([]agents.WorkSession, error) {
		ws, err := agents.RegistrySessions(ctx, st, "", prID)
		if err != nil {
			return nil, err
		}
		more, err := work(ctx)
		if err != nil {
			return nil, fmt.Errorf("the reviewed work's Codex sessions: %w", err)
		}
		return append(ws, more...), nil
	}
}

// markCleared marks each of ws started before cleared (zero: never) as one
// the operator's clear put out of the reads. A session whose start is not
// known (zero: the other daemon's registry holds none the read can parse)
// is never marked: the clear lifts only what it was given after.
func markCleared(ws []agents.WorkSession, cleared time.Time) {
	if cleared.IsZero() {
		return
	}
	for i := range ws {
		if at := ws[i].Session.StartedAt; !at.IsZero() && at.Before(cleared) {
			ws[i].Cleared = true
		}
	}
}

// PRSessions are the Codex sessions of PR number of repo ("owner/name")
// and of the rest of its work: magnum's registry's of the PR
// (ReviewPRSessions: live, else layout l's read only), and the factory's of
// its work and magnum's of every PR a stack links to it (linkedWork), each
// of the PR's own rows started before the PR's Codex flag was last cleared
// by hand, and each of a linked PR started before that PR's own clear,
// marked Cleared: the live work a gate of another registry reads (an eval
// replay's, the retro's classifier's, the staging resolver's).
func PRSessions(ctx context.Context, live *store.Store, l paths.Layout, repo string, number int) ([]agents.WorkSession, error) {
	ws, cleared, err := ReviewPRSessions(ctx, live, l, repo, number)
	if err != nil {
		return nil, err
	}
	more, err := linkedWork(ctx, live, RegistryReview, l, repo, number, cleared)
	if err != nil {
		return nil, err
	}
	return append(ws, more...), nil
}

// linkedWork are the Codex sessions of PR number of repo's work besides
// its own in magnum's registry: the factory's (FactoryPRSessions: the rows
// of every task and PR work of the PR and of the tasks a stack links to it,
// those of the PR's own rows started before cleared, the PR's last clear by
// hand, marked Cleared) and magnum's of every other PR of that work (live's,
// named name; else layout l's registry read only, named RegistryReview),
// each with its PR as its Linked, started before its own PR's last clear
// marked Cleared, never by the PR's clear (the T6 fix-4 review's P2-1).
func linkedWork(ctx context.Context, live *store.Store, name string, l paths.Layout, repo string, number int,
	cleared time.Time) ([]agents.WorkSession, error) {
	ws, linked, err := FactoryPRSessions(ctx, l, repo, number, cleared)
	if err != nil {
		return nil, err
	}
	for _, p := range linked {
		var lws []agents.WorkSession
		if live != nil {
			lws, _, err = registryPRSessions(ctx, live, name, p.Repo, p.Number)
		} else {
			lws, _, err = ReviewPRSessions(ctx, nil, l, p.Repo, p.Number)
		}
		if err != nil {
			return nil, fmt.Errorf("the Codex sessions of %s, which a stack links to %s#%d: %w", p, repo, number, err)
		}
		for i := range lws {
			lws[i].Linked = p.String()
		}
		ws = append(ws, lws...)
	}
	return ws, nil
}

// ReviewPRSessions are the Codex sessions of PR number of repo in magnum's
// registry, named RegistryReview, and when the PR's flag was last cleared
// by hand (zero: never), whose earlier sessions are marked Cleared: live's
// when set (the review daemon's own handle), else the registry of layout l
// (its Scratch aside) read the way factoryread reads the factory's
// (store.ReadForeign: whatever its schema, no row written). A registry, a
// repository or a PR that is not there has none.
func ReviewPRSessions(ctx context.Context, live *store.Store, l paths.Layout, repo string, number int) ([]agents.WorkSession, time.Time, error) {
	if live == nil {
		l.Scratch = ""
		return foreignPRSessions(ctx, l.DB(), repo, number)
	}
	return registryPRSessions(ctx, live, RegistryReview, repo, number)
}

// registryPRSessions are ReviewPRSessions over registry live, its sessions
// named name ("" for the reading manager's own).
func registryPRSessions(ctx context.Context, live *store.Store, name, repo string, number int) ([]agents.WorkSession, time.Time, error) {
	r, err := live.RepoByFullName(ctx, repo)
	if errors.Is(err, store.ErrNotFound) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: %w", RegistryReview, err)
	}
	pr, err := live.PRByRepoNumber(ctx, r.ID, number)
	if errors.Is(err, store.ErrNotFound) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: %w", RegistryReview, err)
	}
	ws, err := agents.RegistrySessions(ctx, live, name, pr.ID)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: %w", RegistryReview, err)
	}
	cleared, err := live.CodexFlagClearedAt(ctx, pr.ID)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: read when the PR's Codex flag was cleared: %w", RegistryReview, err)
	}
	markCleared(ws, cleared)
	return ws, cleared, nil
}

// foreignPRSessions are ReviewPRSessions over magnum's registry at path,
// read only (store.ReadForeign) in one snapshot: the sessions of the PR's
// rows and the latest clear by hand among them.
func foreignPRSessions(ctx context.Context, path, repo string, number int) ([]agents.WorkSession, time.Time, error) {
	var ws []agents.WorkSession
	var cleared time.Time
	err := store.ReadForeign(ctx, path, func(f *store.Foreign) error {
		ids, err := f.PRsOf(ctx, repo, number)
		if err != nil || len(ids) == 0 {
			return err
		}
		for _, id := range ids {
			at, err := f.CodexFlagClearedAt(ctx, id)
			if err != nil {
				return err
			}
			if at.After(cleared) {
				cleared = at
			}
		}
		ss, err := f.Sessions(ctx, ids...)
		ws = agents.ForeignSessions(RegistryReview, ss)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNoRegistry):
		return nil, time.Time{}, nil
	case err != nil:
		return nil, time.Time{}, fmt.Errorf("%s: %w", RegistryReview, err)
	}
	markCleared(ws, cleared)
	return ws, cleared, nil
}

// FactoryPRSessions are the factory's Codex sessions of PR number of
// repo's work, named RegistryFactory, and the other PRs of that work: those
// of the rows of its agents store that hold the work (factoryWork: the
// PR's tasks and PR work, and every task and PR a stack links to them), in
// layout l (its Scratch aside), each of the PR's own rows (its own tasks'
// and PR works') started before cleared (the PR's last clear by hand in
// magnum's registry; zero: never) marked Cleared, and none of the rest: a
// clear of the PR never passes over the work a stack links to it (the T6
// fix-4 review's P2-1). No factory, or none of its rows, has none; an
// agents store that is missing while the factory's registry ties rows to
// the work is an error (a read that cannot tell), and so is a registry
// that is missing while the agents store holds factory rows
// (noFactoryRegistry).
func FactoryPRSessions(ctx context.Context, l paths.Layout, repo string, number int, cleared time.Time) ([]agents.WorkSession, []stacklink.PR, error) {
	l.Scratch = ""
	pr := stacklink.PR{Repo: strings.TrimSpace(repo), Number: number}
	rows, prs, err := factoryWork(ctx, l, nil, []stacklink.PR{pr})
	if err != nil {
		return nil, nil, err
	}
	ws, err := factoryRowSessions(ctx, l, rows, cleared)
	if err != nil {
		return nil, nil, err
	}
	return ws, slices.DeleteFunc(prs, pr.Same), nil
}

// TaskSessions are the Codex sessions of factory task id's work: the
// factory's (named RegistryFactory: the owner and liaison rows of the task
// and of every task a stack links to it, the fix rows of their PRs' works:
// factoryWork) in layout l (its Scratch aside), none of them passed over
// for a clear by hand, as the factory's own gate reads them, and magnum's
// of each of that work's PRs (ReviewPRSessions over live, else l's
// registry read only), each started before its PR's last clear by hand
// marked Cleared. None when neither daemon ever made them; an agents store
// that is missing while the factory's registry exists is an error, and so
// is a registry that is missing while the agents store holds factory rows
// (noFactoryRegistry).
func TaskSessions(ctx context.Context, live *store.Store, l paths.Layout, id int64) ([]agents.WorkSession, error) {
	l.Scratch = ""
	rows, prs, err := factoryWork(ctx, l, []int64{id}, nil)
	if err != nil {
		return nil, err
	}
	ws, err := factoryRowSessions(ctx, l, rows, time.Time{})
	if err != nil {
		return nil, err
	}
	for _, p := range prs {
		pws, _, err := ReviewPRSessions(ctx, live, l, p.Repo, p.Number)
		if err != nil {
			return nil, fmt.Errorf("the Codex sessions of %s: %w", p, err)
		}
		ws = append(ws, pws...)
	}
	return ws, nil
}

// factoryRows are the node ids of the rows of the factory's agents store
// that hold a work's sessions (factoryWork): own, the rows of the PR the
// read is of (its own tasks' owner and liaison rows, its PR works' fix
// rows), which that PR's clear by hand passes over; linked, the rest of
// the work's rows (of the tasks and PR works a stack links to it, or of
// the tasks a read of tasks is of), which no clear passes over; tied,
// whether the factory's registry is there (it gave them, or knows the
// tasks), so an agents store that is missing beside it is a read that
// cannot tell (the T6 fix-4 review's P3-5), not a work with no factory
// session.
type factoryRows struct {
	own, linked []string
	tied        bool
}

// factoryWork are the rows of the factory's agents store that hold the
// work of tasks and prs, and that work's PRs, read from the factory's
// registry of layout l read only: the owner and liaison rows of every task
// and the fix row of every PR work of stacklink.Work's closure (every PR a
// task is tied to, every task tied to a PR, every task a stack links one
// to). A lone PR is read with its rows in one open of the registry
// (factoryread.PRWork), whose links are read only when a task is tied to
// the PR (a PR the factory has no task of has none); its rows are the
// own ones, the rest of the work's linked. With no factory, the rows of
// the given tasks, untied; a missing registry beside an agents store that
// holds factory rows is an error (noFactoryRegistry). A read that fails on
// the way (a held.json: stacklink.HeldUnreadError) is the error, never a
// shorter work.
func factoryWork(ctx context.Context, l paths.Layout, tasks []int64, prs []stacklink.PR) (factoryRows, []stacklink.PR, error) {
	var links *factoryread.Links
	var own []string
	var err error
	if len(tasks) == 0 && len(prs) == 1 {
		own, links, err = factoryread.PRWork(ctx, l, prs[0].Repo, prs[0].Number)
		switch {
		case errors.Is(err, factoryread.ErrNoRegistry):
			return factoryRows{}, prs, noFactoryRegistry(ctx, l)
		case err != nil:
			return factoryRows{}, nil, err
		case links == nil:
			return factoryRows{own: own, tied: true}, prs, nil
		}
	} else {
		links, err = factoryread.ReadLinks(ctx, l)
		switch {
		case errors.Is(err, factoryread.ErrNoRegistry):
			return factoryRows{linked: taskNodes(tasks)}, prs, noFactoryRegistry(ctx, l)
		case err != nil:
			return factoryRows{}, nil, err
		}
	}
	tasks, prs, err = stacklink.Work(ctx, links, tasks, prs)
	if err != nil {
		return factoryRows{}, nil, fmt.Errorf("the factory's stack links: %w", err)
	}
	nodes := taskNodes(tasks)
	for _, p := range prs {
		for _, w := range links.PRWorks(p) {
			nodes = append(nodes, factoryread.FixNode(w))
		}
	}
	linked := slices.DeleteFunc(nodes, func(n string) bool { return slices.Contains(own, n) })
	return factoryRows{own: own, linked: linked, tied: true}, prs, nil
}

// noFactoryRegistry is factoryWork's answer when the factory's registry of
// layout l is missing: nil when its agents store is missing too or holds no
// factory row (no factory ever worked here), else an error, a read that
// cannot tell (the T6 fix-5 review's P3-2, the mirror of the fix-4
// review's P3-5): the registry was moved aside while its agents store
// stayed, and without the registry no row can be tied to a work.
func noFactoryRegistry(ctx context.Context, l paths.Layout) error {
	var held bool
	err := store.ReadForeign(ctx, l.FactoryAgentsDB(), func(f *store.Foreign) error {
		var err error
		held, err = f.HasNodes(ctx, factoryread.TaskNodePrefix, factoryread.LiaisonNodePrefix, factoryread.FixNodePrefix)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNoRegistry):
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", RegistryFactory, err)
	case held:
		return fmt.Errorf("the factory's registry is missing while %s holds factory rows: which of them hold the work is unknown (moved aside?)",
			RegistryFactory)
	}
	return nil
}

// taskNodes are the node ids of the owner and liaison rows of tasks.
func taskNodes(tasks []int64) []string {
	nodes := make([]string, 0, 2*len(tasks))
	for _, id := range tasks {
		nodes = append(nodes, factoryread.TaskNode(id), factoryread.LiaisonNode(id))
	}
	return nodes
}

// factoryRowSessions are the Codex sessions of rows in the factory's
// agents store of layout l, read only (store.ReadForeign) in one snapshot,
// each of rows.own started before cleared (zero: never) marked Cleared,
// none of rows.linked. A row that is not there has none; a store that is
// not there has none unless the factory's registry tied the rows
// (rows.tied), when it is an error: whether one of their sessions holds a
// refusal is unknown.
func factoryRowSessions(ctx context.Context, l paths.Layout, rows factoryRows, cleared time.Time) ([]agents.WorkSession, error) {
	if len(rows.own) == 0 && len(rows.linked) == 0 {
		return nil, nil
	}
	var own, linked []agents.WorkSession
	err := store.ReadForeign(ctx, l.FactoryAgentsDB(), func(f *store.Foreign) error {
		var err error
		if own, err = foreignRowSessions(ctx, f, rows.own); err != nil {
			return err
		}
		linked, err = foreignRowSessions(ctx, f, rows.linked)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNoRegistry) && rows.tied:
		return nil, fmt.Errorf("%s is missing while the factory's registry is there: whether the %d rows of the work hold a refusal is unknown (moved aside?)",
			RegistryFactory, len(rows.own)+len(rows.linked))
	case errors.Is(err, store.ErrNoRegistry):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%s: %w", RegistryFactory, err)
	}
	markCleared(own, cleared)
	return append(own, linked...), nil
}

// foreignRowSessions are the Codex sessions of the rows of node ids nodes
// in the factory's agents store f reads, named RegistryFactory.
func foreignRowSessions(ctx context.Context, f *store.Foreign, nodes []string) ([]agents.WorkSession, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	ids, err := f.PRsByNode(ctx, nodes)
	if err != nil {
		return nil, err
	}
	ss, err := f.Sessions(ctx, ids...)
	return agents.ForeignSessions(RegistryFactory, ss), err
}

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
// see the conversation it refused. The other registries are opened read
// only, never created and never migrated, and closed after each read; a
// read that fails is a read that cannot tell, which the gate never takes as
// clear.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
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
// row prID there, and the factory's of the same PR (FactoryPRSessions),
// those started before the PR's flag was last cleared by hand marked so.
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
		fws, err := FactoryPRSessions(ctx, l, repo.FullName(), pr.Number, cleared)
		if err != nil {
			return nil, err
		}
		return append(ws, fws...), nil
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
// the operator's clear put out of the reads.
func markCleared(ws []agents.WorkSession, cleared time.Time) {
	if cleared.IsZero() {
		return
	}
	for i := range ws {
		if ws[i].Session.StartedAt.Before(cleared) {
			ws[i].Cleared = true
		}
	}
}

// PRSessions are the Codex sessions of PR number of repo ("owner/name") in
// magnum's registry (ReviewPRSessions: live, else layout l's read only) and
// in the factory's agents store (FactoryPRSessions), each started before
// the PR's Codex flag was last cleared by hand marked Cleared: the live
// work a gate of another registry reads (an eval replay's, the retro's
// classifier's, the staging resolver's).
func PRSessions(ctx context.Context, live *store.Store, l paths.Layout, repo string, number int) ([]agents.WorkSession, error) {
	ws, cleared, err := ReviewPRSessions(ctx, live, l, repo, number)
	if err != nil {
		return nil, err
	}
	fws, err := FactoryPRSessions(ctx, l, repo, number, cleared)
	if err != nil {
		return nil, err
	}
	return append(ws, fws...), nil
}

// ReviewPRSessions are the Codex sessions of PR number of repo in magnum's
// registry, named RegistryReview, and when the PR's flag was last cleared
// by hand (zero: never), whose earlier sessions are marked Cleared: live's
// when set (the review daemon's own handle), else the registry of layout l
// (its Scratch aside) opened read only. A registry, a repository or a PR
// that is not there has none.
func ReviewPRSessions(ctx context.Context, live *store.Store, l paths.Layout, repo string, number int) ([]agents.WorkSession, time.Time, error) {
	st := live
	if st == nil {
		l.Scratch = ""
		var err error
		if st, err = openReadOnly(l.DB(), RegistryReview); st == nil || err != nil {
			return nil, time.Time{}, err
		}
		defer st.Close()
	}
	r, err := st.RepoByFullName(ctx, repo)
	if errors.Is(err, store.ErrNotFound) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: %w", RegistryReview, err)
	}
	pr, err := st.PRByRepoNumber(ctx, r.ID, number)
	if errors.Is(err, store.ErrNotFound) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: %w", RegistryReview, err)
	}
	ws, err := agents.RegistrySessions(ctx, st, RegistryReview, pr.ID)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: %w", RegistryReview, err)
	}
	cleared, err := st.CodexFlagClearedAt(ctx, pr.ID)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: read when the PR's Codex flag was cleared: %w", RegistryReview, err)
	}
	markCleared(ws, cleared)
	return ws, cleared, nil
}

// FactoryPRSessions are the factory's Codex sessions of PR number of repo,
// named RegistryFactory: those of the rows of its agents store that hold
// the PR's work (factoryread.WorkNodes: its tasks' and its PR work's), in
// layout l (its Scratch aside), each started before cleared (the PR's last
// clear by hand in magnum's registry; zero: never) marked Cleared. No
// factory, or none of its rows, has none.
func FactoryPRSessions(ctx context.Context, l paths.Layout, repo string, number int, cleared time.Time) ([]agents.WorkSession, error) {
	l.Scratch = ""
	nodes, err := factoryread.WorkNodes(ctx, l, repo, number)
	switch {
	case errors.Is(err, factoryread.ErrNoRegistry):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return factoryRowSessions(ctx, l, nodes, cleared)
}

// FactoryTaskSessions are the factory's Codex sessions of task id, named
// RegistryFactory: those of its owner row and its liaison's in its agents
// store, in layout l (its Scratch aside). None when the factory never made
// them.
func FactoryTaskSessions(ctx context.Context, l paths.Layout, id int64) ([]agents.WorkSession, error) {
	l.Scratch = ""
	return factoryRowSessions(ctx, l, []string{factoryread.TaskNode(id), factoryread.LiaisonNode(id)}, time.Time{})
}

// factoryRowSessions are the Codex sessions of the rows of node ids nodes
// in the factory's agents store of layout l, read only, each started
// before cleared (zero: never) marked Cleared. A row, or a store, that is
// not there has none.
func factoryRowSessions(ctx context.Context, l paths.Layout, nodes []string, cleared time.Time) ([]agents.WorkSession, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	st, err := openReadOnly(l.FactoryAgentsDB(), RegistryFactory)
	if st == nil || err != nil {
		return nil, err
	}
	defer st.Close()
	var ids []int64
	for _, n := range nodes {
		pr, err := st.PRByNodeID(ctx, n)
		if errors.Is(err, store.ErrNotFound) {
			continue // a row the factory never made: no session there
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", RegistryFactory, err)
		}
		ids = append(ids, pr.ID)
	}
	ws, err := agents.RegistrySessions(ctx, st, RegistryFactory, ids...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", RegistryFactory, err)
	}
	markCleared(ws, cleared)
	return ws, nil
}

// openReadOnly opens the registry of magnum's schema at path, named name,
// read only (store.Options.QueryOnly) with every migration refused, so one
// of another schema than this build's is an error and keeps its file; nil
// and no error when there is none, which it never creates.
func openReadOnly(path, name string) (*store.Store, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	st, err := store.OpenWith(path, store.Options{QueryOnly: true, BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("%s is at schema %d and this build's is %d: it is read by its own daemon's build only", name, from, to)
	}})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return st, nil
}

package factoryread

// The factory's rows of a PR's work in its agents store (agents.db), for
// the review side's gate (DECISIONS "The agents manager reads a work's
// Codex sessions before every Codex start and text"): before a Codex
// session of a PR starts or gets a text, every Codex session that ever ran
// on the PR's work is read, the factory's too, and these are the rows that
// hold the factory's. The agents store is a registry of magnum's own
// schema; the caller opens it, read only, by the rows' node ids.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"

	"github.com/zhuravel/magnum/internal/paths"
)

// The node ids of the factory's rows in its agents store, which its runtime
// makes (internal/factory/runtime: a task's owner row, its liaison's row,
// a PR work's fix row; its tests hold them to these).
const (
	TaskNodePrefix    = "factory:task:"
	LiaisonNodePrefix = "factory:liaison:"
	FixNodePrefix     = "factory:fix:"
)

// TaskNode is the node id of task id's owner row, which holds its stage
// agents' sessions.
func TaskNode(id int64) string { return TaskNodePrefix + strconv.FormatInt(id, 10) }

// LiaisonNode is the node id of task id's liaison's row, which holds its
// talks' and asks' sessions.
func LiaisonNode(id int64) string { return LiaisonNodePrefix + strconv.FormatInt(id, 10) }

// FixNode is the node id of PR work id's fix row, which holds its fixers'
// sessions.
func FixNode(id int64) string { return FixNodePrefix + strconv.FormatInt(id, 10) }

// WorkNodes are the node ids of the rows of the factory's agents store that
// hold the sessions of PR number of repo ("owner/name", any case), read
// from the factory's registry of layout l in one snapshot: the owner row
// and the liaison's row of each task tied to the PR (its pr_links, and the
// task of its PR work), and the fix row of its PR work. None when the
// factory never touched the PR; ErrNoRegistry when no factory ever ran
// here; any other error is a read that cannot tell.
func WorkNodes(ctx context.Context, l paths.Layout, repo string, number int) ([]string, error) {
	nodes, _, err := readPRWork(ctx, l, repo, number, false)
	return nodes, err
}

// PRWork is WorkNodes of PR number of repo and, when a task is tied to the
// PR, the factory's stack links (ReadLinks), read in the same snapshot of
// the registry, opened once: the read of the gate of a PR's Codex work,
// which walks the links from the PR's tasks (stacklink.Work). Links is nil
// when no task is tied to the PR, which then has no link.
func PRWork(ctx context.Context, l paths.Layout, repo string, number int) ([]string, *Links, error) {
	return readPRWork(ctx, l, repo, number, true)
}

// readPRWork is WorkNodes, and with links the stack links when a task is tied
// to the PR (PRWork), in one snapshot.
func readPRWork(ctx context.Context, l paths.Layout, repo string, number int, links bool) ([]string, *Links, error) {
	path := l.FactoryDB()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil, ErrNoRegistry
	} else if err != nil {
		return nil, nil, fmt.Errorf("the factory's registry: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, nil, fmt.Errorf("open the factory's registry: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, fmt.Errorf("read the factory's registry: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	nodes, tasks, err := workNodes(ctx, tx, repo, number)
	if err != nil || !links || !tasks {
		return nodes, nil, err
	}
	s := newLinks(l)
	if err := s.read(ctx, tx); err != nil {
		return nil, nil, fmt.Errorf("read the factory's registry: %w", err)
	}
	return nodes, s, nil
}

// workNodes are WorkNodes read on tx, and whether a task is tied to the PR.
func workNodes(ctx context.Context, tx *sql.Tx, repo string, number int) ([]string, bool, error) {
	var nodes []string
	tasks := false
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		nodes, tasks = append(nodes, TaskNode(id), LiaisonNode(id)), true
		return nil
	}, `SELECT task_id FROM pr_links WHERE repo = ? COLLATE NOCASE AND number = ?
UNION SELECT task_id FROM pr_work WHERE repo = ? COLLATE NOCASE AND number = ? AND task_id IS NOT NULL
ORDER BY 1`, repo, number, repo, number); err != nil {
		return nil, false, fmt.Errorf("read the factory's registry: %w", err)
	}
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		nodes = append(nodes, FixNode(id))
		return nil
	}, "SELECT id FROM pr_work WHERE repo = ? COLLATE NOCASE AND number = ? ORDER BY id", repo, number); err != nil {
		return nil, false, fmt.Errorf("read the factory's registry: %w", err)
	}
	return slices.Compact(nodes), tasks, nil
}

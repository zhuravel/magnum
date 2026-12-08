package factoryread

// The factory's stack links of a PR, as magnum's review rounds read them
// (DECISIONS "magnum's rounds go by the factory's stack links at once"): a
// stacked task's PR holds the code of every task the stacks link it to, so
// a flag of a linked task's PR in magnum's registry, or a linked task's mark
// never for Codex, flags the PR in magnum's rounds at once, as the factory
// refuses Codex to the task at once. The walk is stacklink's, the factory's
// own (stacklink.Walk, Refs and Linked), over this package's Source: the
// registry's rows it reads in one snapshot of the registry opened read only
// and closed (ReadLinks), and the tasks' folders (stack.json, held.json),
// read as the walk meets them, inside the layout's factory task folders.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/stacklink"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// Links is one read of the factory's registry for its stack links
// (ReadLinks): the stack history, the tasks (their keys, repositories,
// published PRs and marks never for Codex, with when each mark was made),
// the PRs each task is tied to and the PR works of each PR, read in one
// snapshot; the tasks' folders are read as a walk meets them. It is a
// stacklink.Source, so a walk over it is the factory's own walk of the
// same registry.
type Links struct {
	layout   paths.Layout
	hist     stacklink.History
	tasks    map[int64]stacklink.Task
	markedAt map[int64]time.Time
	taskPRs  map[int64][]stacklink.PR
	prWorks  map[string][]int64 // by prWorkKey
}

// ReadLinks reads the stack links of the factory of layout l from its
// registry, read only and in one snapshot, at the call. A registry that
// does not exist is ErrNoRegistry: no factory ever ran here, so no PR has
// links. One that cannot be opened or read (not a database, a table it
// lacks, a read that fails) is an error naming the factory's registry.
func ReadLinks(ctx context.Context, l paths.Layout) (*Links, error) {
	path := l.FactoryDB()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoRegistry
	} else if err != nil {
		return nil, fmt.Errorf("the factory's registry: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, fmt.Errorf("open the factory's registry: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("read the factory's registry: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	s := newLinks(l)
	if err := s.read(ctx, tx); err != nil {
		return nil, fmt.Errorf("read the factory's registry: %w", err)
	}
	return s, nil
}

// newLinks is an empty Links of layout l, for read.
func newLinks(l paths.Layout) *Links {
	return &Links{layout: l, tasks: map[int64]stacklink.Task{}, markedAt: map[int64]time.Time{}, taskPRs: map[int64][]stacklink.PR{},
		prWorks: map[string][]int64{}}
}

// read loads the rows of the snapshot from tx.
func (s *Links) read(ctx context.Context, tx *sql.Tx) error {
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		var t stacklink.Task
		var key string
		if err := rows.Scan(&t.ID, &key, &t.Repo, &t.PRNumber, &t.CodexNever); err != nil {
			return err
		}
		t.Key = stacklink.Key(t.ID, key)
		s.tasks[t.ID] = t
		return nil
	}, "SELECT id, jira_key, repo, pr_number, codex_never FROM tasks"); err != nil {
		return err
	}
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		var id int64
		var p stacklink.PR
		if err := rows.Scan(&id, &p.Repo, &p.Number); err != nil {
			return err
		}
		if !slices.ContainsFunc(s.taskPRs[id], p.Same) {
			s.taskPRs[id] = append(s.taskPRs[id], p)
		}
		return nil
	}, `SELECT task_id, repo, number FROM pr_links
UNION SELECT task_id, repo, number FROM pr_work WHERE task_id IS NOT NULL
ORDER BY 1, 2, 3`); err != nil {
		return err
	}
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		var id int64
		var p stacklink.PR
		if err := rows.Scan(&id, &p.Repo, &p.Number); err != nil {
			return err
		}
		k := prWorkKey(p)
		s.prWorks[k] = append(s.prWorks[k], id)
		return nil
	}, "SELECT id, repo, number FROM pr_work ORDER BY id"); err != nil {
		return err
	}
	var payloads [][]byte
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		var p string
		if err := rows.Scan(&p); err != nil {
			return err
		}
		payloads = append(payloads, []byte(p))
		return nil
	}, "SELECT payload_json FROM requests WHERE kind = ? AND state = ? ORDER BY id", stacklink.RequestKind, registry.RequestDone); err != nil {
		return err
	}
	var keys []string
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		var k string
		if err := rows.Scan(&k); err != nil {
			return err
		}
		keys = append(keys, k)
		return nil
	}, "SELECT key FROM effects WHERE kind = ? ORDER BY begun_at, key", stacklink.EffectKind); err != nil {
		return err
	}
	s.hist = stacklink.NewHistory(payloads, keys)
	// When each mark was made: the first of the task's codex_never events
	// of phase info, which every mark writes (a mark with none is
	// unknown).
	return eachRow(ctx, tx, func(rows *sql.Rows) error {
		var id int64
		var at string
		if err := rows.Scan(&id, &at); err != nil {
			return err
		}
		if t, err := store.ParseTime(at); err == nil {
			s.markedAt[id] = t
		}
		return nil
	}, `SELECT task_id, MIN(at) FROM events WHERE kind = 'codex_never' AND phase = 'info'
  AND task_id IN (SELECT id FROM tasks WHERE codex_never = 1) GROUP BY task_id`)
}

// eachRow runs query on tx and gives each row to f.
func eachRow(ctx context.Context, tx *sql.Tx, f func(*sql.Rows) error, query string, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// History is the stack history the snapshot read.
func (s *Links) History(context.Context) (stacklink.History, error) { return s.hist, nil }

// Dir is task id's folder.
func (s *Links) Dir(id int64) string { return s.layout.FactoryTaskDir(id) }

// Task is task id as the snapshot read it; false when there is none.
func (s *Links) Task(_ context.Context, id int64) (stacklink.Task, bool, error) {
	t, ok := s.tasks[id]
	return t, ok, nil
}

// TaskPRs are the PRs task id is tied to (its pr_links row and the PR works
// that name it), by repository and number.
func (s *Links) TaskPRs(_ context.Context, id int64) ([]stacklink.PR, error) {
	return s.taskPRs[id], nil
}

// PRTasks are the tasks tied to pr (by pr_links or a PR work's task), by
// id, as the factory's registry.PRTasks finds them.
func (s *Links) PRTasks(_ context.Context, pr stacklink.PR) ([]stacklink.Task, error) {
	var out []stacklink.Task
	for id, prs := range s.taskPRs {
		if t, ok := s.tasks[id]; ok && slices.ContainsFunc(prs, pr.Same) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b stacklink.Task) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// PRWorks are the ids of the factory's PR works of pr (its fixers' work,
// whose fix rows hold their sessions: FixNode), as the snapshot read them.
func (s *Links) PRWorks(pr stacklink.PR) []int64 { return s.prWorks[prWorkKey(pr)] }

// prWorkKey is pr as PRWorks finds it: the repository's name case aside.
func prWorkKey(pr stacklink.PR) string {
	return strings.ToLower(strings.TrimSpace(pr.Repo)) + "#" + strconv.Itoa(pr.Number)
}

// PRLinks are a PR's links (stacklink.PRLinks: its tasks, the PRs of every
// task the walk reaches from them, the tasks it reaches that are marked
// never for Codex) and when each marked task among them, its own included,
// was marked (MarkedAt, by id: the task's first codex_never event; a marked
// task missing from it has no known time).
type PRLinks struct {
	stacklink.PRLinks
	MarkedAt map[int64]time.Time
}

// Of is the links of PR number of repo ("owner/name", any case): none for a
// PR the factory did not publish (no task is tied to it). A walk that fails
// on the way (a held.json that cannot be read: stacklink.HeldUnreadError)
// is an error, never a shorter answer.
func (s *Links) Of(ctx context.Context, repo string, number int) (PRLinks, error) {
	l, err := stacklink.Linked(ctx, s, stacklink.PR{Repo: strings.TrimSpace(repo), Number: number})
	if err != nil {
		return PRLinks{}, err
	}
	out := PRLinks{PRLinks: l, MarkedAt: map[int64]time.Time{}}
	for _, t := range slices.Concat(l.Tasks, l.Marked) {
		if at, ok := s.markedAt[t.ID]; ok && t.CodexNever {
			out.MarkedAt[t.ID] = at
		}
	}
	return out, nil
}

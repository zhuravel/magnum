package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The factory's own Codex mark on a PR's fix work (pr_work.codex_mark,
// migrations/0011_pr_work_codex_mark.sql: fixwork.CodexMark's JSON, ''
// for none) and the join of a PR and its tasks (DECISIONS "The factory
// never runs Codex on a PR magnum flagged").

// MarkCodex writes m as PR work id's Codex mark when the row has none (the
// first refusal stands) and returns the mark the row holds then, and
// whether it is m, written now; a missing row is ErrNotFound.
func (r *Registry) MarkCodex(ctx context.Context, id int64, m fixwork.CodexMark) (fixwork.CodexMark, bool, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return fixwork.CodexMark{}, false, fmt.Errorf("mark pr work %d: %w", id, err)
	}
	var raw string
	written := false
	err = r.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE pr_work SET codex_mark = ?, updated_at = ? WHERE id = ? AND codex_mark = ''", string(b),
			store.FormatTime(r.now()), id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		written = n > 0
		return tx.QueryRowContext(ctx, "SELECT codex_mark FROM pr_work WHERE id = ?", id).Scan(&raw)
	})
	if err != nil {
		return fixwork.CodexMark{}, false, notFound(err, "pr work", id)
	}
	return *fixwork.ParseCodexMark(raw), written, nil
}

// SetCodexMark replaces PR work id's Codex mark with m (nil: none, once
// magnum's flag of the PR reads back); a missing row is ErrNotFound.
func (r *Registry) SetCodexMark(ctx context.Context, id int64, m *fixwork.CodexMark) error {
	raw := ""
	if m != nil {
		b, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("mark pr work %d: %w", id, err)
		}
		raw = string(b)
	}
	res, err := r.db.ExecContext(ctx, "UPDATE pr_work SET codex_mark = ?, updated_at = ? WHERE id = ?", raw, store.FormatTime(r.now()), id)
	if err != nil {
		return fmt.Errorf("mark pr work %d: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("mark pr work %d: %w", id, ErrNotFound)
	}
	return nil
}

// CodexMarked are the PR work rows with a Codex mark, by id.
func (r *Registry) CodexMarked(ctx context.Context) ([]PRWork, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+prWorkColumns+" FROM pr_work WHERE codex_mark != '' ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("codex-marked pr work: %w", err)
	}
	out, err := collect(rows, scanPRWork)
	if err != nil {
		return nil, fmt.Errorf("codex-marked pr work: %w", err)
	}
	return out, nil
}

// PRTasks are the tasks of PR number of repo (owner/name, any case), by
// id: those pr_links ties to it and the one its PR work names (task_id).
// Both ways count: a published task's PR's work has no task_id of its own,
// and pr_links holds the PR.
func (r *Registry) PRTasks(ctx context.Context, repo string, number int) ([]Task, error) {
	repo = strings.TrimSpace(repo)
	rows, err := r.db.QueryContext(ctx, "SELECT "+taskColumns+` FROM tasks WHERE id IN (
  SELECT task_id FROM pr_links WHERE lower(repo) = lower(?) AND number = ?
  UNION SELECT task_id FROM pr_work WHERE lower(repo) = lower(?) AND number = ? AND task_id IS NOT NULL) ORDER BY id`, repo, number, repo, number)
	if err != nil {
		return nil, fmt.Errorf("tasks of %s#%d: %w", repo, number, err)
	}
	out, err := collect(rows, scanTask)
	if err != nil {
		return nil, fmt.Errorf("tasks of %s#%d: %w", repo, number, err)
	}
	return out, nil
}

// TaskPR is a task tied to a PR: by pr_links, or by its PR work's task_id.
type TaskPR struct {
	TaskID int64
	Repo   string
	Number int
}

// TaskPRs are the PRs task id is tied to, by repository and number: its
// pr_links row and the PR works that name it (task_id); none for a task
// with no PR.
func (r *Registry) TaskPRs(ctx context.Context, id int64) ([]TaskPR, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT task_id, repo, number FROM pr_links WHERE task_id = ?
UNION SELECT task_id, repo, number FROM pr_work WHERE task_id = ?
ORDER BY 2, 3`, id, id)
	if err != nil {
		return nil, fmt.Errorf("the PRs of task %d: %w", id, err)
	}
	out, err := collect(rows, func(sc scanner) (TaskPR, error) {
		var p TaskPR
		err := sc.Scan(&p.TaskID, &p.Repo, &p.Number)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("the PRs of task %d: %w", id, err)
	}
	return out, nil
}

// UnmarkedTaskPRs are the PRs of the tasks Codex may still work on
// (codex_never not set), in any state, done and stopped among them (a
// stopped task's PR stays open, and a task linked to another by a stack
// reaches it with its mark), each task once per PR it is tied to, by task:
// the tasks a flag of their PR marks.
func (r *Registry) UnmarkedTaskPRs(ctx context.Context) ([]TaskPR, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT l.task_id, l.repo, l.number FROM pr_links l JOIN tasks t ON t.id = l.task_id
  WHERE t.codex_never = 0
UNION SELECT w.task_id, w.repo, w.number FROM pr_work w JOIN tasks t ON t.id = w.task_id
  WHERE t.codex_never = 0
ORDER BY 1, 2, 3`)
	if err != nil {
		return nil, fmt.Errorf("the tasks' PRs: %w", err)
	}
	defer rows.Close()
	var out []TaskPR
	for rows.Next() {
		var p TaskPR
		if err := rows.Scan(&p.TaskID, &p.Repo, &p.Number); err != nil {
			return nil, fmt.Errorf("the tasks' PRs: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("the tasks' PRs: %w", err)
	}
	return out, nil
}

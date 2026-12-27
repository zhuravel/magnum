package registry

// A task let go on by a click in Slack (DECISIONS "A click in Slack lets a
// waiting task go on once, for the wait it was made for"): the click names
// the wait it was made for, and the task moves only while that wait is its
// newest. Which waits may go on so is the factory's to say.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// Wait is one wait of a task on you: Span is the id of the span that put the
// task there, its newest while it waits so, and Stage its stage. A later
// wait is another one, at the same stage too.
type Wait struct {
	TaskID, Span int64
	Stage        string
}

// WaitOverError refuses a go-on made for a wait that is not the task's any
// more: State is the task's state now, and WentOn says that the task went on
// from that wait and did not come back to you or end since. It is an
// ErrConflict.
type WaitOverError struct {
	State  string
	WentOn bool
}

func (w WaitOverError) Error() string {
	return fmt.Sprintf("the wait is over: the task is %s (went on: %t)", w.State, w.WentOn)
}

// Is reports whether target is ErrConflict.
func (w WaitOverError) Is(target error) bool { return target == ErrConflict }

// Over is why w is not the wait of task t, whose spans are spans, oldest
// first: nil while it is, else a WaitOverError.
func (w Wait) Over(t Task, spans []Span) error {
	n := len(spans) - 1
	if n >= 0 && t.State == TaskNeedsYou && t.ID == w.TaskID && t.Stage == w.Stage && spans[n].ID == w.Span &&
		spans[n].To == TaskNeedsYou && spans[n].Stage == w.Stage {
		return nil
	}
	over := WaitOverError{State: t.State}
	i := slices.IndexFunc(spans, func(s Span) bool { return s.ID == w.Span })
	if t.State != TaskNeedsYou && !slices.Contains([]string{TaskDone, TaskStopped, TaskFailed}, t.State) && i >= 0 && i < n {
		over.WentOn = spans[i+1].From == TaskNeedsYou && spans[i+1].To == TaskActive
	}
	return over
}

// GoOn is a click in Slack that lets a task go on: its Receipt, the Wait it
// was made for, why the task moves (Because, its new span's reason) and the
// click as your input, whose task and stage the wait gives.
type GoOn struct {
	Receipt string
	Wait    Wait
	Because string
	Input   Input
	MaxAge  time.Duration // how old the click's request may be, 0 for any age
}

// TakeGoOn moves the task of g from its wait on you to work, records g's
// input and binds its receipt, in one transaction. first is false when the
// receipt let the task go on before: nothing moves, and result is what
// KeepReceiptResult kept for it ("": a restart came before that). It returns
// ErrReceiptUsed for a receipt that did something else, ErrOfferExpired for
// a request too old for a first click, ErrNotFound for no such task and
// WaitOverError when the task does not wait on you so any more.
func (r *Registry) TakeGoOn(ctx context.Context, g GoOn) (result string, first bool, err error) {
	if g.Receipt == "" {
		return "", false, fmt.Errorf("let task %d go on: a receipt is required", g.Wait.TaskID)
	}
	err = r.tx(ctx, func(tx *sql.Tx) error {
		var w Wait
		switch err := tx.QueryRowContext(ctx, "SELECT task_id, span_id, stage, result FROM go_on_receipts WHERE receipt = ?", g.Receipt).
			Scan(&w.TaskID, &w.Span, &w.Stage, &result); {
		case err == nil && w != g.Wait:
			return ErrReceiptUsed
		case err == nil:
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if err := unusedReceipt(ctx, tx, "answer_receipts", g.Receipt); err != nil {
			return err
		}
		if err := r.clickInTime(ctx, tx, g.Receipt, g.MaxAge); err != nil {
			return err
		}
		first = true
		return r.moveOn(ctx, tx, g)
	})
	if err != nil {
		return "", false, fmt.Errorf("let task %d go on: %w", g.Wait.TaskID, err)
	}
	return result, first, nil
}

// moveOn is the first run of click g: the task moves while it still waits as
// g says, and g's input and receipt are written.
func (r *Registry) moveOn(ctx context.Context, tx *sql.Tx, g GoOn) error {
	id := g.Wait.TaskID
	t, err := scanTask(tx.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM tasks WHERE id = ?", id))
	if err != nil {
		return notFound(err, "task", id)
	}
	spans, err := spansIn(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := g.Wait.Over(t, spans); err != nil {
		return err
	}
	if err := r.transitionTaskIn(ctx, tx, id, []string{TaskNeedsYou}, TaskActive, func(u *TaskUpdate) {
		u.Set("waits_who", "")
		u.Set("waits_what", "")
		u.Because(g.Because)
	}); err != nil {
		return err
	}
	in := g.Input
	in.TaskID, in.Stage = id, g.Wait.Stage
	if _, err := r.insertInput(ctx, tx, in); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO go_on_receipts (receipt, task_id, span_id, stage, at) VALUES (?, ?, ?, ?, ?)",
		g.Receipt, id, g.Wait.Span, g.Wait.Stage, store.FormatTime(r.now()))
	return mapErr(err)
}

package registry

// Answers from your past answers (DECISIONS "A factory question your past
// answers decide is answered from them"): the answerer answers an open
// question of the questions gate from a cited answer of yours
// (AnswerFromPast), you may replace that answer with your own
// (OverrideAnswer), and while past_answers is shadow it only records what it
// would have answered (RecordShadow). The registry stores what it is given:
// which answers may be cited and whether an answer passes is the factory's.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// AnswerFromPast answers question idx of revision rev of the task with
// answer, the answerer's, from your answer to question citeID: the question
// is answered (AnsweredByPast, its cite kept, the history row the
// answerer's), and the take of the recommendation is recorded as for your
// answer. It returns ErrNotFound when the task does not exist,
// ErrStaleRevision when rev is not its newest revision, and ErrConflict when
// the question is not open (you answered it meanwhile: your answer stands).
func (r *Registry) AnswerFromPast(ctx context.Context, taskID int64, rev, idx int, answer string, citeID int64) error {
	if strings.TrimSpace(answer) == "" {
		return fmt.Errorf("answer from past answers of task %d: the answer to question %d is blank", taskID, idx)
	}
	if citeID <= 0 {
		return fmt.Errorf("answer from past answers of task %d: question %d cites no answer", taskID, idx)
	}
	return r.tx(ctx, func(tx *sql.Tx) error {
		newest, err := newestRevision(ctx, tx, taskID)
		if err != nil {
			return err
		}
		if rev != newest {
			return fmt.Errorf("answer from past answers of task %d: %w: revision %d, newest is %d", taskID, ErrStaleRevision, rev, newest)
		}
		now := store.FormatTime(r.now())
		var id int64
		err = tx.QueryRowContext(ctx, "UPDATE questions SET answer = ?, state = ?, answered_at = ?, took_recommendation = "+tookRecommendation+
			", answered_by = ?, cite_id = ? WHERE task_id = ? AND revision = ? AND idx = ? AND state = ? AND id != ? RETURNING id",
			answer, QuestionAnswered, now, answer, AnsweredByPast, citeID, taskID, rev, idx, QuestionOpen, citeID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("answer from past answers of task %d: %w: question %d of revision %d is not open", taskID, ErrConflict, idx, rev)
		}
		if err != nil {
			return fmt.Errorf("answer from past answers of task %d: %w", taskID, err)
		}
		if err := addAnswer(ctx, tx, id, answer, AnsweredByPast, now); err != nil {
			return fmt.Errorf("answer from past answers of task %d: %w", taskID, err)
		}
		return nil
	})
}

// OverrideAnswer replaces the answer the answerer gave question id from
// your past answers with yours, in any revision: the answer is yours
// (AnsweredByYou) from now (Answered is the override's time, the one your
// answer stands from), the cite stays (Overridden: barred from later
// answers), and the history keeps both. It returns ErrNotFound for no such
// question and ErrConflict for one whose answer is not the answerer's (open,
// voided, or yours already).
func (r *Registry) OverrideAnswer(ctx context.Context, id int64, answer string) error {
	if strings.TrimSpace(answer) == "" {
		return fmt.Errorf("override the answer of question %d: the answer is blank", id)
	}
	return r.tx(ctx, func(tx *sql.Tx) error {
		var state, by string
		err := tx.QueryRowContext(ctx, "SELECT state, answered_by FROM questions WHERE id = ?", id).Scan(&state, &by)
		if err != nil {
			return notFound(err, "question", id)
		}
		if state != QuestionAnswered || by != AnsweredByPast {
			return fmt.Errorf("override the answer of question %d: %w: it is %s, not answered from your past answers", id, ErrConflict,
				answeredWords(state, by))
		}
		now := store.FormatTime(r.now())
		if _, err := tx.ExecContext(ctx, "UPDATE questions SET answer = ?, answered_at = ?, answered_by = ?, took_recommendation = "+
			tookRecommendation+" WHERE id = ?", answer, now, AnsweredByYou, answer, id); err != nil {
			return fmt.Errorf("override the answer of question %d: %w", id, err)
		}
		if err := addAnswer(ctx, tx, id, answer, AnsweredByYou, now); err != nil {
			return fmt.Errorf("override the answer of question %d: %w", id, err)
		}
		return nil
	})
}

// answeredWords names a question's state for a refusal: open, voided,
// answered by you.
func answeredWords(state, by string) string {
	if state == QuestionAnswered && by == AnsweredByYou {
		return "answered by you"
	}
	return state
}

// RecordShadow records what the answerer would have answered question id
// while past_answers is shadow: the label of the option, from your answer to
// question citeID. Nothing is answered.
func (r *Registry) RecordShadow(ctx context.Context, id int64, label string, citeID int64) error {
	if strings.TrimSpace(label) == "" || citeID <= 0 {
		return fmt.Errorf("record the shadow answer of question %d: a label and a cite are required", id)
	}
	_, err := r.db.ExecContext(ctx, "INSERT INTO past_shadow (question_id, label, cite_id, at) VALUES (?, ?, ?, ?)", id, label, citeID,
		store.FormatTime(r.now()))
	if err != nil {
		return fmt.Errorf("record the shadow answer of question %d: %w", id, mapErr(err))
	}
	return nil
}

// AnsweredSince are the answered questions of every task answered at or
// after since, whoever answered them, by task, revision and position: the
// rows the factory's corpus of your past answers is taken from.
func (r *Registry) AnsweredSince(ctx context.Context, since time.Time) ([]Question, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+questionColumns+" FROM questions WHERE state = ? AND answered_at >= ? ORDER BY task_id, revision, idx",
		QuestionAnswered, store.FormatTime(since))
	if err != nil {
		return nil, fmt.Errorf("answered questions: %w", err)
	}
	qs, err := collect(rows, scanQuestion)
	if err != nil {
		return nil, fmt.Errorf("answered questions: %w", err)
	}
	return qs, nil
}

// QuestionsByID are the questions of ids that exist, by id.
func (r *Registry) QuestionsByID(ctx context.Context, ids []int64) (map[int64]Question, error) {
	out := map[int64]Question{}
	for _, id := range ids {
		if _, ok := out[id]; ok || id <= 0 {
			continue
		}
		q, err := scanQuestion(r.db.QueryRowContext(ctx, "SELECT "+questionColumns+" FROM questions WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("question %d: %w", id, err)
		}
		out[id] = q
	}
	return out, nil
}

// PastOutcome is one answer of the answerer's that you settled: one it gave
// (Shadow false: kept, or Missed when you overrode it), or one it would have
// given while past_answers was shadow (Shadow: Missed when your answer to the
// question is not its label). At is when the answerer gave it, Cite the
// answer of yours it cited.
type PastOutcome struct {
	QuestionID, TaskID, Cite int64
	At                       time.Time
	Shadow, Missed           bool
}

// PastOutcomes are the answerer's settled outcomes, newest first: every
// answer it gave, and every shadow answer whose question you answered since
// (the newest row of the question's text in its task, QuestionKey). A
// shadow answer of a question you did not answer yet is not settled.
func (r *Registry) PastOutcomes(ctx context.Context) ([]PastOutcome, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT q.id, q.task_id, q.cite_id, q.answered_by,
			(SELECT MIN(a.at) FROM question_answers a WHERE a.question_id = q.id AND a.answered_by = ?)
		FROM questions q WHERE q.cite_id > 0 AND q.state = ?`, AnsweredByPast, QuestionAnswered)
	if err != nil {
		return nil, fmt.Errorf("past outcomes: %w", err)
	}
	out, err := collect(rows, func(sc scanner) (PastOutcome, error) {
		var o PastOutcome
		var by string
		err := sc.Scan(&o.QuestionID, &o.TaskID, &o.Cite, &by, timeCol{&o.At})
		o.Missed = by == AnsweredByYou
		return o, err
	})
	if err != nil {
		return nil, fmt.Errorf("past outcomes: %w", err)
	}
	shadows, err := r.shadowOutcomes(ctx)
	if err != nil {
		return nil, err
	}
	out = append(out, shadows...)
	slices.SortStableFunc(out, func(a, b PastOutcome) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return int(b.QuestionID - a.QuestionID)
	})
	return out, nil
}

// shadowOutcomes are the shadow answers whose question you answered since:
// each against the newest row of its question's text in its task.
func (r *Registry) shadowOutcomes(ctx context.Context) ([]PastOutcome, error) {
	type shadow struct {
		o           PastOutcome
		label, text string
	}
	rows, err := r.db.QueryContext(ctx, `SELECT s.question_id, q.task_id, s.cite_id, s.at, s.label, q.text
		FROM past_shadow s JOIN questions q ON q.id = s.question_id ORDER BY s.id`)
	if err != nil {
		return nil, fmt.Errorf("shadow outcomes: %w", err)
	}
	list, err := collect(rows, func(sc scanner) (shadow, error) {
		var s shadow
		err := sc.Scan(&s.o.QuestionID, &s.o.TaskID, &s.o.Cite, timeCol{&s.o.At}, &s.label, &s.text)
		s.o.Shadow = true
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("shadow outcomes: %w", err)
	}
	byTask := map[int64][]Question{}
	var out []PastOutcome
	for _, s := range list {
		qs, ok := byTask[s.o.TaskID]
		if !ok {
			if qs, err = r.Questions(ctx, s.o.TaskID); err != nil {
				return nil, err
			}
			byTask[s.o.TaskID] = qs
		}
		var newest Question
		for _, q := range qs { // by revision: the newest row of the text stands
			if QuestionKey(q.Text) == QuestionKey(s.text) {
				newest = q
			}
		}
		if newest.State != QuestionAnswered || newest.AnsweredBy != AnsweredByYou {
			continue // not answered by you yet
		}
		s.o.Missed = NormLabel(newest.Answer) != NormLabel(s.label)
		out = append(out, s.o)
	}
	return out, nil
}

package registry

// What a question is and what its options do, as the factory's code
// resolved them when it made the question, and the answer from Slack that
// rests on them (DECISIONS "The factory takes a Slack answer only to an
// ordinary question"). The registry stores what it is given: which question
// is ordinary is the factory's to say.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// The kinds of a question (Question.Kind): ordinary, whose answer only goes
// to the agents as words, or the decision its answer makes. The empty kind
// is a question asked before the kinds, and no other.
const (
	QuestionOrdinary     = "ordinary"
	QuestionStop         = "stop"         // a stop of the factory's own
	QuestionFault        = "fault"        // a check that failed and named no failure of the change
	QuestionReproduction = "reproduction" // a bug that did not reproduce
	QuestionFinding      = "finding"      // a product question of the local review
	QuestionIntake       = "intake"       // which issue the task is
	QuestionAsked        = "ask"          // asked of someone else: their answer is given in magnum
	QuestionUnknown      = "unknown"      // the factory could not tell: its answer decides nothing, and it takes none from Slack
	QuestionPushHold     = "push_hold"    // its answer only goes to the agents, but is what the push of a finished change waits for
)

// OptionText is the effect (Option.Effect) of an option whose label goes to
// the agents as an answer and does nothing else. Every other effect is a
// decision; the empty one is not known and counts as one.
const OptionText = "text"

// AnsweredViaSlack is Question.AnsweredVia of an answer from Slack.
const AnsweredViaSlack = "slack"

// ErrNotOrdinary is returned for an answer from Slack to a question, or
// with an option, that is a decision.
var ErrNotOrdinary = errors.New("factory registry: not an ordinary question")

// ErrSameLabels is returned for an option from Slack whose label another
// option of the question has too: the answer is the label alone, so it does
// not say which one you meant.
var ErrSameLabels = errors.New("factory registry: two options of the question have this label")

// SameLabel reports whether a and b are the label of one option as an answer
// names it: a space around it makes no other label, as the record of whether
// you took the recommendation reads it (tookRecommendation).
func SameLabel(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) }

// ErrOfferExpired is returned for a first click in Slack whose request is
// older than its MaxAge: whoever clicked was told that nothing was done.
var ErrOfferExpired = errors.New("factory registry: the click's request is too old")

// ErrReceiptUsed is returned for a receipt that did something else before:
// it gave another answer, or let a task go on.
var ErrReceiptUsed = errors.New("factory registry: the receipt did something else before")

// AlreadyAnsweredError refuses an answer from Slack to a question that is
// answered: Answer is the answer that stands. It is an ErrConflict.
type AlreadyAnsweredError struct{ Answer string }

func (a AlreadyAnsweredError) Error() string { return fmt.Sprintf("already answered: %q", a.Answer) }

// Is reports whether target is ErrConflict.
func (a AlreadyAnsweredError) Is(target error) bool { return target == ErrConflict }

// Decides reports whether q's answer may be read as a decision of one of
// kinds: only when the question was asked as one, wherever the answer was
// given. The answer to a question whose kind is not known (one from before
// the kinds) is read by its words, as before them, unless it is from Slack.
func (q Question) Decides(kinds ...string) bool {
	if q.Kind == "" {
		return q.AnsweredVia != AnsweredViaSlack
	}
	return slices.Contains(kinds, q.Kind)
}

// QuestionTextHash is the hash of a question's text that an answer from
// Slack names (AnswerOffer.TextHash): the sha256 of its bytes, in hex.
func QuestionTextHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// effectsJSON is the effects of options as the registry keeps them, by
// position.
func effectsJSON(options []Option) (string, error) {
	effects := make([]string, len(options))
	for i, o := range options {
		effects[i] = o.Effect
	}
	b, err := json.Marshal(effects)
	return string(b), err
}

// setEffects gives options the effects kept for them; an option with none
// keeps the empty effect.
func setEffects(options []Option, effects string) error {
	var list []string
	if err := json.Unmarshal([]byte(effects), &list); err != nil {
		return err
	}
	for i := range min(len(options), len(list)) {
		options[i].Effect = list[i]
	}
	return nil
}

// IsDecision reports whether the factory reads the answer to a question of
// kind as a decision. The answer to any other only goes to the agents, like
// an ordinary one's.
func IsDecision(kind string) bool {
	return !slices.Contains([]string{QuestionOrdinary, QuestionPushHold, QuestionAsked, QuestionUnknown, ""}, kind)
}

// BindQuestionKind makes the open ordinary question id one of kind: the push
// waits for it, or you asked it of someone. It never makes a decision of
// one, whose text and options you would not have seen: a decision is a
// question of its own. Any other question keeps its kind.
func (r *Registry) BindQuestionKind(ctx context.Context, id int64, kind string) error {
	if IsDecision(kind) {
		return fmt.Errorf("bind the kind of question %d: %s is a decision, which is asked for itself", id, kind)
	}
	if _, err := r.db.ExecContext(ctx, "UPDATE questions SET kind = ? WHERE id = ? AND state = ? AND kind = ?",
		kind, id, QuestionOpen, QuestionOrdinary); err != nil {
		return fmt.Errorf("bind the kind of question %d: %w", id, err)
	}
	return nil
}

// AnswerOffer is an answer from Slack: the click's Receipt, the question it
// was offered for (its task, revision, position and the hash of its text)
// and the Answer, the label of an option (Option) or free text. Input is
// the answer as your input, whose task and role the question gives; one of
// no kind is not recorded.
type AnswerOffer struct {
	Receipt         string
	TaskID          int64
	Revision, Index int
	TextHash        string
	Answer          string
	Option          bool
	Input           Input
	MaxAge          time.Duration // how old the click's request may be, 0 for any age
}

// TakeOffer answers the question of offer o, records its input and binds its
// receipt, in one transaction. first is false when the receipt gave this answer before:
// nothing is stored, and result is what KeepReceiptResult kept for it ("":
// a restart came before that). It returns ErrReceiptUsed for a receipt of
// another answer, ErrNotFound for no such task or question,
// ErrStaleRevision when the questions changed (a newer revision, or another
// text), AlreadyAnsweredError when the question is answered, ErrConflict
// when the task ended, and ErrNotOrdinary when the question, or the option,
// is a decision. An option that the question does not have is
// ErrStaleRevision, one it has twice ErrSameLabels, and a request too old
// for a first answer ErrOfferExpired.
func (r *Registry) TakeOffer(ctx context.Context, o AnswerOffer) (result string, first bool, err error) {
	if o.Receipt == "" || strings.TrimSpace(o.Answer) == "" {
		return "", false, fmt.Errorf("take an offer of task %d: a receipt and an answer are required", o.TaskID)
	}
	err = r.tx(ctx, func(tx *sql.Tx) error {
		q, err := scanQuestion(tx.QueryRowContext(ctx, "SELECT "+questionColumns+" FROM questions WHERE task_id = ? AND revision = ? AND idx = ?",
			o.TaskID, o.Revision, o.Index))
		if err != nil {
			return notFound(err, "question of task", o.TaskID)
		}
		var id int64
		var answer string
		switch err := tx.QueryRowContext(ctx, "SELECT question_id, answer, result FROM answer_receipts WHERE receipt = ?", o.Receipt).
			Scan(&id, &answer, &result); {
		case err == nil && (id != q.ID || answer != o.Answer):
			return ErrReceiptUsed
		case err == nil:
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if err := unusedReceipt(ctx, tx, "go_on_receipts", o.Receipt); err != nil {
			return err
		}
		if err := r.clickInTime(ctx, tx, o.Receipt, o.MaxAge); err != nil {
			return err
		}
		if err := offerFits(ctx, tx, q, o); err != nil {
			return err
		}
		first = true
		now := store.FormatTime(r.now())
		res, err := tx.ExecContext(ctx, "UPDATE questions SET answer = ?, state = ?, answered_at = ?, answered_via = ?, took_recommendation = "+
			tookRecommendation+" WHERE id = ? AND state = ?", o.Answer, QuestionAnswered, now, AnsweredViaSlack, o.Answer, q.ID, QuestionOpen)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		if err := addAnswer(ctx, tx, q.ID, o.Answer, AnsweredByYou, now); err != nil {
			return err
		}
		if in := o.Input; in.Kind != "" {
			in.TaskID, in.Role = o.TaskID, q.RaisedBy
			if _, err := r.insertInput(ctx, tx, in); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO answer_receipts (receipt, question_id, answer, at) VALUES (?, ?, ?, ?)", o.Receipt, q.ID, o.Answer, now)
		return mapErr(err)
	})
	if err != nil {
		return "", false, fmt.Errorf("take an offer of task %d: %w", o.TaskID, err)
	}
	return result, first, nil
}

// unusedReceipt is ErrReceiptUsed when table, the receipts of the clicks that
// did another thing, holds receipt.
func unusedReceipt(ctx context.Context, tx *sql.Tx, table, receipt string) error {
	var used bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+" WHERE receipt = ?)", receipt).Scan(&used); err != nil {
		return err
	}
	if used {
		return ErrReceiptUsed
	}
	return nil
}

// clickInTime refuses the first click of receipt when the request it sent is
// older than maxAge now (0: any age), as what it does would be stored.
func (r *Registry) clickInTime(ctx context.Context, tx *sql.Tx, receipt string, maxAge time.Duration) error {
	var created time.Time
	err := tx.QueryRowContext(ctx, "SELECT created_at FROM requests WHERE receipt = ?", receipt).Scan(timeCol{&created})
	switch {
	case maxAge == 0 || errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case r.now().Sub(created) > maxAge:
		return ErrOfferExpired
	}
	return nil
}

// offerFits is why offer o may not answer q, nil when it may (TakeOffer).
func offerFits(ctx context.Context, tx *sql.Tx, q Question, o AnswerOffer) error {
	if QuestionTextHash(q.Text) != o.TextHash {
		return ErrStaleRevision
	}
	if q.State == QuestionAnswered {
		return AlreadyAnsweredError{Answer: q.Answer}
	}
	var rev int
	var state string
	if err := tx.QueryRowContext(ctx, "SELECT question_rev, state FROM tasks WHERE id = ?", o.TaskID).Scan(&rev, &state); err != nil {
		return notFound(err, "task", o.TaskID)
	}
	switch {
	case state == TaskDone || state == TaskStopped:
		return fmt.Errorf("%w: the task is %s, its questions are closed", ErrConflict, state)
	case rev != o.Revision || q.State != QuestionOpen:
		return ErrStaleRevision
	case q.Kind != QuestionOrdinary:
		return ErrNotOrdinary
	case !o.Option:
		return nil
	}
	var fits []Option
	for _, x := range q.Options {
		if SameLabel(x.Label, o.Answer) {
			fits = append(fits, x)
		}
	}
	switch {
	case len(fits) == 0:
		return ErrStaleRevision
	case len(fits) > 1:
		return ErrSameLabels
	case fits[0].Effect != OptionText:
		return ErrNotOrdinary
	}
	return nil
}

// KeepReceiptResult keeps result as the first result of receipt, which the
// same receipt gets again (TakeOffer, TakeGoOn). A result kept before stays.
func (r *Registry) KeepReceiptResult(ctx context.Context, receipt, result string) error {
	for _, table := range []string{"answer_receipts", "go_on_receipts"} { // a receipt is in one of them
		if _, err := r.db.ExecContext(ctx, "UPDATE "+table+" SET result = ? WHERE receipt = ? AND result = ''", result, receipt); err != nil {
			return fmt.Errorf("keep the result of a receipt: %w", err)
		}
	}
	return nil
}

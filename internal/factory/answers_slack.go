package factory

// An answer from Slack (DECISIONS "The factory takes a Slack answer only to
// an ordinary question"): a ReqAnswer of surface SurfaceSlack, one click for
// one question. It carries the click's receipt, who clicked and what the
// button was made for; the daemon checks who against its own [buttons]
// config, refuses words that would decide anything, and the registry stores
// the answer and binds the receipt in one transaction (TakeOffer). What
// follows a stored answer is what follows one given in magnum (taken).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// SurfaceSlack is the surface of a request a click in Slack sent. Only a
// ReqAnswer and a ReqRetry that lets a waiting task go on (go_on_slack.go)
// take it.
const SurfaceSlack = registry.AnsweredViaSlack

// receiptMax bounds a click's receipt, in bytes.
const receiptMax = 200

// RequestReceipt is the receipt of the click in Slack that sent p, "" for an
// answer given elsewhere: the registry keeps it on the request
// (registry.Receipted).
func (p AnswerPayload) RequestReceipt() string {
	if p.Surface != SurfaceSlack {
		return ""
	}
	return p.Receipt
}

// AnswerBy is who clicked: the ids of the Slack team and user.
type AnswerBy struct{ Team, User string }

// AnswerExpect is what a button or a form was made for: question Question
// (from 0) of revision Revision of task TaskID, whose text has TextHash
// (registry.QuestionTextHash), and either the label of the chosen option
// (Option) or your own words (Words).
type AnswerExpect struct {
	TaskID             int64
	Revision, Question int
	TextHash           string
	Option             string `json:",omitempty"`
	Words              string `json:",omitempty"`
}

// alreadyAnsweredPrefix starts the refusal of an answer from Slack to a
// question that is answered: the answer that stands follows, quoted.
const alreadyAnsweredPrefix = "already answered: "

// AlreadyAnswered reads the result of a refused answer from Slack: ok when
// the question was answered before the click, and answer is the answer that
// stands (its secrets masked).
func AlreadyAnswered(result string) (answer string, ok bool) {
	quoted, ok := strings.CutPrefix(result, alreadyAnsweredPrefix)
	if !ok {
		return "", false
	}
	answer, err := strconv.Unquote(quoted)
	return answer, err == nil
}

// notFromSlack refuses request q when a click in Slack sent it and it is
// neither an answer nor a retry: nothing else has a button.
func notFromSlack(q registry.Request) error {
	var p struct{ Surface string }
	// An answer and a retry check their own, and a payload that does not
	// parse is its handler's to refuse.
	if q.Kind != ReqAnswer && q.Kind != ReqRetry && json.Unmarshal(q.Payload, &p) == nil && p.Surface == SurfaceSlack {
		return fmt.Errorf("a %s request is not taken from Slack: do it in magnum", q.Kind)
	}
	return nil
}

// slackOffer is p, an answer of surface SurfaceSlack, as the registry takes
// it: its fields are all there and agree, and it answers one question.
func (e *Engine) slackOffer(ctx context.Context, p AnswerPayload) (registry.AnswerOffer, error) {
	var none registry.AnswerOffer
	switch x := p.Expect; {
	case p.Receipt == "" || len(p.Receipt) > receiptMax || p.By == nil || x == nil || x.TextHash == "":
		return none, errors.New("an answer from Slack names its receipt, who clicked and the question it was made for")
	case len(p.Answers) != 1 || len(p.Needless) != 0:
		return none, errors.New("an answer from Slack answers one question and flags none")
	case (x.Option == "") == (x.Words == ""):
		return none, errors.New("an answer from Slack names an option or your own words, one of the two")
	case x.TaskID != p.TaskID || x.Revision != p.Revision || p.Answers[x.Question] != x.Option+x.Words:
		return none, errors.New("the answer is not the one its button was made for")
	}
	o := registry.AnswerOffer{Receipt: p.Receipt, TaskID: p.TaskID, Revision: p.Revision, Index: p.Expect.Question,
		TextHash: p.Expect.TextHash, Answer: p.Expect.Option + p.Expect.Words, Option: p.Expect.Option != "",
		MaxAge: requestTTL}
	if strings.TrimSpace(o.Answer) == "" {
		return none, errors.New("the answer is blank")
	}
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return none, err
	}
	o.Input = classified(withWords(registry.Input{Kind: registry.InputAnswer, Surface: SurfaceSlack, Stage: t.Stage}, o.Answer))
	return o, nil
}

// mayClick refuses a click in Slack by by: the buttons are off, or by is not
// the configured user. Every click is checked here before it does anything.
func (e *Engine) mayClick(by AnswerBy) error {
	b := e.cfg.Buttons
	switch {
	case !b.Enabled:
		return errors.New("clicks in Slack are off ([buttons] enabled): do it in magnum")
	case b.SlackTeam == "" || b.SlackUser == "" || by.Team != b.SlackTeam || by.User != b.SlackUser:
		return errors.New("only the Slack user of [buttons] may click")
	}
	return nil
}

// mayAnswer refuses offer o of p before it is stored: the click is not yours
// (mayClick), the words decide something, or the question holds a push
// (offerHoldsPush).
func (e *Engine) mayAnswer(ctx context.Context, p AnswerPayload, o registry.AnswerOffer) error {
	if err := e.mayClick(*p.By); err != nil {
		return err
	}
	if effect := wordsEffect(o.Answer); effect != registry.OptionText {
		return fmt.Errorf("these words decide more than an answer (%s): answer in magnum", effect)
	}
	if err := e.offerHoldsPush(ctx, o); err != nil {
		return e.offerRefused(ctx, p, err)
	}
	return nil
}

// answerFromSlack answers p, a click in Slack: the first one that gets to
// an open ordinary question answers it, and any later one hears the answer
// that stands. The same receipt again gets its own first result. One whose
// first run a restart cut after its answer was stored finishes what follows
// the answer, whatever [buttons] says by then: each step is safe to run
// again.
func (e *Engine) answerFromSlack(ctx context.Context, p AnswerPayload) (string, error) {
	o, err := e.slackOffer(ctx, p)
	if err != nil {
		return "", err
	}
	switch _, err := e.reg.ReceiptResult(ctx, p.Receipt); {
	case errors.Is(err, registry.ErrNotFound):
		if err := e.mayAnswer(ctx, p, o); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	}
	result, _, err := e.reg.TakeOffer(ctx, o)
	if err != nil {
		return "", e.offerRefused(ctx, p, err)
	}
	if result != "" {
		return result, nil
	}
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	all, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return "", err
	}
	if err := e.taken(ctx, t, p, questionsOfRev(all, p.Revision), map[int]string{o.Index: o.Answer}, nil); err != nil {
		return "", err
	}
	if result, err = e.answered(ctx, p); err != nil {
		return "", err
	}
	if err := e.reg.KeepReceiptResult(ctx, p.Receipt, result); err != nil {
		e.log.Warn("keep the result of a click in Slack", "task", t.ID, "err", err)
	}
	return result, nil
}

// offerHoldsPush refuses offer o (registry.ErrNotOrdinary) when its open
// question holds a push whatever kind it has: one coding went on that a
// build before the kinds recorded, or one asked while a review was still
// certain (holdsPush). TakeOffer refuses the rest.
func (e *Engine) offerHoldsPush(ctx context.Context, o registry.AnswerOffer) error {
	t, err := e.reg.TaskByID(ctx, o.TaskID)
	if errors.Is(err, registry.ErrNotFound) {
		return nil // TakeOffer says so
	}
	if err != nil {
		return err
	}
	open, err := openQuestionsOf(ctx, e.reg, t)
	if err != nil {
		return err
	}
	asked := func(q registry.Question) bool { return q.Revision == o.Revision && q.Index == o.Index }
	if !slices.ContainsFunc(open, asked) {
		return nil // answered or replaced: TakeOffer says which
	}
	went, err := e.provisionalOpen(ctx, t)
	if err != nil {
		return err
	}
	if e.holdsPush(ctx, t) || slices.ContainsFunc(went, asked) {
		return registry.ErrNotOrdinary
	}
	return nil
}

// offerRefused says the registry's refusal err of answer p from Slack.
func (e *Engine) offerRefused(ctx context.Context, p AnswerPayload, err error) error {
	if taken, ok := errors.AsType[registry.AlreadyAnsweredError](err); ok {
		return errors.New(alreadyAnsweredPrefix + strconv.Quote(taken.Answer))
	}
	switch {
	case errors.Is(err, registry.ErrNotOrdinary):
		return errors.New("this answer is a decision: answer in magnum")
	case errors.Is(err, registry.ErrOfferExpired):
		return errors.New(expiredPrefix + shortAge(requestTTL))
	case errors.Is(err, registry.ErrSameLabels):
		return errors.New("two options of the question have this label: answer in magnum")
	case errors.Is(err, registry.ErrReceiptUsed):
		return errors.New("this click did something else before: nothing was sent")
	case errors.Is(err, registry.ErrStaleRevision):
		if t, terr := e.reg.TaskByID(ctx, p.TaskID); terr == nil {
			if all, qerr := e.reg.Questions(ctx, t.ID); qerr == nil {
				return changedAt(t, all)
			}
		}
		return questionsChanged{at: e.now()}
	}
	return err
}

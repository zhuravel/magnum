package factory

// A go-on from Slack (DECISIONS "A click in Slack lets a waiting task go on
// once, for the wait it was made for"): a ReqRetry of surface SurfaceSlack.
// It carries the click's receipt, who clicked and the wait its button was
// made for, and no other field of a retry: it accepts, skips and pushes
// nothing. GoOnOffer alone says which waits may have such a button, and the
// registry moves the task and binds the receipt in one transaction
// (TakeGoOn). What follows is what follows your retry in magnum (wentOn).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/waits"
)

// errClickElsewhere refuses a request that names a click and says it comes
// from another surface.
var errClickElsewhere = fmt.Errorf("a receipt, who clicked and what a button was made for come with the surface %s alone", SurfaceSlack)

// RequestReceipt is the receipt of the click in Slack that sent p, "" for a
// retry of another surface: the registry keeps it on the request
// (registry.Receipted).
func (p RetryPayload) RequestReceipt() string {
	if p.Surface != SurfaceSlack {
		return ""
	}
	return p.Receipt
}

// wentOnPrefix starts the refusal of a click whose task went on before it.
const wentOnPrefix = "went on already: "

// WentOnAlready reports whether result, of a refused go-on from Slack, says
// that the task went on from that wait before the click: another click or
// your retry in magnum did it, and the task works.
func WentOnAlready(result string) bool { return strings.HasPrefix(result, wentOnPrefix) }

// goOnStage is what a stage does, whatever its name.
type goOnStage struct{ typ, end, gate string }

// goOnStages are the stages where a retry only runs the stage again, by what
// they do. Each reads its files and the copy again under the same checks and
// passes only as it would have by itself. The list is closed: a new kind of
// stage is refused until someone reads what a retry there does. Not on it,
// and why:
//   - the local review: a retry after its stop starts a fresh loop, in which
//     what the writer declined in the stopped one no longer holds the change,
//     and takes back your end of the review;
//   - QA: a retry after its stop sends the defects the writer declined back
//     to it, or lets pass the states a second walk could not reach;
//   - the PR body: the ready card is next, which your standing rule may push;
//   - the ready card and the publish.
var goOnStages = []goOnStage{
	{typ: config.FactoryStageAgents, end: config.FactoryEndFindings},
	{typ: config.FactoryStageAgents, end: config.FactoryEndReport},
	{typ: config.FactoryStageAgents, end: config.FactoryEndCritic},
	{typ: config.FactoryStageAgents, end: config.FactoryEndProof},
	{typ: config.FactoryStageGate, gate: config.FactoryGateNoOpenQuestions},
	{typ: config.FactoryStageGate, gate: config.FactoryGateReproduced},
}

// GoOnOffer is the one rule of a go-on from Slack, for whoever offers the
// button and for the daemon that takes the click: the wait on you of task t
// that a click may end, which the button carries (RetryPayload.Expect), or
// why there is none, in words for you. kind is the task's kind as
// configured, spans are its spans (oldest first) and qs its questions, of
// every revision. There is none when t does not wait on you; while a
// question is open (a stop's too, which a retry in magnum closes: that is a
// decision); while an answer to a stop, given since t came to you, is not
// carried out (a retry would replace it; the daemon also reads its record of
// the stops for an older one, uncarriedStop); at a stage that is not one of goOnStages; when no local review
// stands between the stage and the first decision or effect, or the task
// was at any review before (its next pass may lead to the ready card without
// another round); and while changes that may be yours stay in its copy, which
// the go-on may put back.
func GoOnOffer(t registry.Task, kind config.FactoryKind, spans []registry.Span, qs []registry.Question) (registry.Wait, error) {
	none := func(why string) (registry.Wait, error) {
		return registry.Wait{}, fmt.Errorf("%s %s: do it in magnum", TaskKey(t), why)
	}
	if t.State != registry.TaskNeedsYou {
		return registry.Wait{}, fmt.Errorf("%s is %s, not waiting on you: there is nothing to let go on", TaskKey(t), t.State)
	}
	open := 0
	for _, q := range qs {
		if q.Revision == t.QuestionRev && q.State == registry.QuestionOpen {
			open++
		}
	}
	if open > 0 {
		return none("has " + plural(open, "open question") + ", which a go-on does not answer")
	}
	if stopAnsweredNow(spans, qs) {
		return registry.Wait{}, uncarriedAnswer(t)
	}
	at := stageIndex(kind, t.Stage)
	if at < 0 || !runsAgainOnly(kind.Stages[at]) {
		return none("waits at " + cmp.Or(t.Stage, "its start") + ", where to go on may decide something")
	}
	review := at + 1 + slices.IndexFunc(kind.Stages[at+1:], leadsOut)
	if review == at || kind.Stages[review].Type != config.FactoryStageReview {
		return none("has no review between " + t.Stage + " and its push")
	}
	if slices.ContainsFunc(spans, func(s registry.Span) bool {
		i := stageIndex(kind, s.Stage)
		if i < 0 {
			return s.Stage != ""
		}
		return i >= review || kind.Stages[i].Type == config.FactoryStageReview
	}) {
		return none("was reviewed before, so to go on may lead to its push")
	}
	if onYouClass(spans) == waits.ClassLeftChanges {
		return none("waits for you to look at changes left in its copy")
	}
	w := registry.Wait{TaskID: t.ID, Stage: t.Stage}
	if len(spans) > 0 {
		w.Span = spans[len(spans)-1].ID
	}
	if w.Over(t, spans) != nil {
		return none("waits on you since a time that is not known")
	}
	return w, nil
}

// stopAnsweredNow reports whether you answered a stop's question in qs since
// the task with spans last came to you: its answer moves the task to work
// before anything reads it, so nothing carried it out.
func stopAnsweredNow(spans []registry.Span, qs []registry.Question) bool {
	i := len(spans)
	for i > 0 && spans[i-1].To == registry.TaskNeedsYou {
		i--
	}
	return i < len(spans) && slices.ContainsFunc(qs, func(q registry.Question) bool {
		return q.State == registry.QuestionAnswered && q.Decides(registry.QuestionStop, registry.QuestionFault) && !q.Answered.Before(spans[i].At)
	})
}

// uncarriedAnswer refuses a go-on of task t, whose answer to a stop is not
// carried out yet.
func uncarriedAnswer(t registry.Task) error {
	return fmt.Errorf("%s has your answer to its stop, which is not carried out yet and which a go-on could replace: look at it in magnum", TaskKey(t))
}

// uncarriedStop refuses a go-on of task t, whose questions are qs, while
// stops.json holds a stop whose answer is not carried out (stopAsk.uncarried)
// or cannot be read.
func (e *Engine) uncarriedStop(t registry.Task, qs []registry.Question) error {
	rec, err := readStops(e.d.Layout.FactoryTaskDir(t.ID))
	if err != nil {
		e.log.Warn("read the stops of a task for a click in Slack", "task", t.ID, "err", err)
		return fmt.Errorf("the record of %s's stops cannot be read: do it in magnum", TaskKey(t))
	}
	if slices.ContainsFunc(rec.Asks, func(a stopAsk) bool { return a.uncarried(qs) }) {
		return uncarriedAnswer(t)
	}
	return nil
}

// runsAgainOnly reports whether st is one of goOnStages.
func runsAgainOnly(st config.FactoryStage) bool {
	return slices.Contains(goOnStages, goOnStage{typ: st.Type, end: st.End, gate: st.Gate})
}

// leadsOut reports whether st is a review, or a stage past which a change
// may leave the Mac.
func leadsOut(st config.FactoryStage) bool {
	return st.Type == config.FactoryStageReview || st.Type == config.FactoryStageDecision || st.Type == config.FactoryStageEffect
}

// clickedGoOn is the go-on that p, a click whose fields are all there
// (goOnFields), asks the registry for.
func clickedGoOn(p RetryPayload) registry.GoOn {
	return registry.GoOn{Receipt: p.Receipt, Wait: *p.Expect, Because: youLetItGoOn, MaxAge: requestTTL,
		Input: registry.Input{Kind: registry.InputRetry, Surface: SurfaceSlack}}
}

// goOnFields refuses p, a retry of surface SurfaceSlack, unless it names its
// click and its wait and nothing else, so a field added to RetryPayload is
// refused too.
func goOnFields(p RetryPayload) error {
	switch x := p.Expect; {
	case p.Receipt == "" || len(p.Receipt) > receiptMax || p.By == nil || x == nil || x.Span <= 0 || x.Stage == "" || x.TaskID != p.TaskID:
		return errors.New("a go-on from Slack names its receipt, who clicked and the wait it was made for")
	case p != RetryPayload{TaskID: p.TaskID, Surface: p.Surface, Receipt: p.Receipt, By: p.By, Expect: p.Expect}:
		return errors.New("a go-on from Slack lets the task go on and nothing beside it: accept, skip and staging are for magnum")
	}
	return nil
}

// goOnFromSlack lets p's task go on, a click in Slack: the first one that
// comes while the task waits as its button says, and nothing for any other.
// The same receipt again gets its own first result. One whose first run a
// restart cut after its go-on was stored finishes what follows, whatever
// [buttons] says by then.
func (e *Engine) goOnFromSlack(ctx context.Context, p RetryPayload) (string, error) {
	if err := goOnFields(p); err != nil {
		return "", err
	}
	switch _, err := e.reg.GoOnResult(ctx, p.Receipt); {
	case errors.Is(err, registry.ErrNotFound):
		if err := e.mayGoOn(ctx, p); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	}
	result, _, err := e.reg.TakeGoOn(ctx, clickedGoOn(p))
	if err != nil {
		return "", e.goOnRefused(ctx, p, err)
	}
	if result != "" {
		return result, nil
	}
	if result, err = e.finishGoOn(ctx, *p.Expect); err != nil {
		return "", err
	}
	if err := e.reg.KeepReceiptResult(ctx, p.Receipt, result); err != nil {
		e.log.Warn("keep the result of a click in Slack", "task", p.TaskID, "err", err)
	}
	return result, nil
}

// mayGoOn refuses p before it moves anything: the click is not yours
// (mayClick), the wait is over, it may not go on from Slack (GoOnOffer), a
// local review of the task is stored, or your answer to a stop is not
// carried out (uncarriedStop).
func (e *Engine) mayGoOn(ctx context.Context, p RetryPayload) error {
	if err := e.mayClick(*p.By); err != nil {
		return err
	}
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return err
	}
	spans, err := e.reg.Spans(ctx, t.ID)
	if err != nil {
		return err
	}
	if err := p.Expect.Over(t, spans); err != nil {
		return e.goOnRefused(ctx, p, err)
	}
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return err
	}
	if _, err := GoOnOffer(t, e.cfg.Factory.Kinds[t.Kind], spans, qs); err != nil {
		return err
	}
	cycles, err := e.reg.Cycles(ctx, t.ID)
	if err != nil {
		return err
	}
	if len(cycles) > 0 { // its review can be of a stage that the config gave another type since, which GoOnOffer cannot see
		return fmt.Errorf("%s was reviewed before, so to go on may lead to its push: do it in magnum", TaskKey(t))
	}
	return e.uncarriedStop(t, qs)
}

// finishGoOn does what follows the go-on from wait w, which the registry
// stored, and says what it did. Once the task left work since (it waits
// again, or ended), what follows is not that go-on's any more, and is left
// alone. The answer to a stop that is not carried out stays: the task's next
// pass carries it out.
func (e *Engine) finishGoOn(ctx context.Context, w registry.Wait) (string, error) {
	t, err := e.reg.TaskByID(ctx, w.TaskID)
	if err != nil {
		return "", err
	}
	spans, err := e.reg.Spans(ctx, w.TaskID)
	if err != nil {
		return "", err
	}
	was, left := t, false
	was.Stage = w.Stage
	for _, s := range spans {
		if s.ID == w.Span {
			was.WaitsWhat = s.WaitsWhat
		}
		left = left || s.ID > w.Span && s.To != registry.TaskActive
	}
	same := ""
	if !left {
		if _, unchanged := e.sameFailure(ctx, was); unchanged { // the command's line stays on the Mac
			same = unchangedWords
		}
		qs, err := e.reg.Questions(ctx, t.ID)
		if err != nil {
			return "", err
		}
		e.wentOn(ctx, t, func(a stopAsk) bool { return a.uncarried(qs) })
	}
	return goesOnAt(was) + same + e.pausedNote(), nil
}

// goOnRefused says the registry's refusal err of go-on p from Slack.
func (e *Engine) goOnRefused(ctx context.Context, p RetryPayload, err error) error {
	switch {
	case errors.Is(err, registry.ErrOfferExpired):
		return errors.New(expiredPrefix + shortAge(requestTTL))
	case errors.Is(err, registry.ErrReceiptUsed):
		return errors.New("this click did something else before: nothing was done")
	}
	over, ok := errors.AsType[registry.WaitOverError](err)
	if !ok {
		return err
	}
	t, terr := e.reg.TaskByID(ctx, p.TaskID)
	if terr != nil {
		return terr
	}
	switch {
	case over.WentOn:
		return fmt.Errorf("%s%s is at %s, nothing was done", wentOnPrefix, TaskKey(t), cmp.Or(t.Stage, "its first stage"))
	case over.State == registry.TaskNeedsYou:
		return fmt.Errorf("this button was made for an earlier wait of %s: nothing was done", TaskKey(t))
	}
	return fmt.Errorf("%s is %s: nothing was done", TaskKey(t), t.State)
}

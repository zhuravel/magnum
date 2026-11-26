package factory

// A stop's product questions (the operator's word of 2026-11-25). A stop of
// the local review for you (at its cap, at its round limit, or at your end)
// whose round has product questions open raises them at once, as the
// review stage's questions, exactly as a round that goes on raises its own
// (writeReviewQuestions, one revision: askQuestions). When nothing but
// them keeps the stop for you (unsafeWhy finds nothing against it), your
// answers are its go-on (reviewStop.ByAnswers): the task waits on the
// questions, the NEEDS YOU line names them ("1 product question from the
// local review's last round"), and the last answer lets the task go on as
// your retry does (goOn), through the same pass after it: capFix hands
// the round's other findings to the writer (a "change it" among them is
// the writer's to change, liveIDs), and its fix starts the next round: the
// one round that the round limit, or your end, which stays in force across
// the fix, ends, or a fresh loop after the cap. A stop that is not safe
// for another reason too raises its questions at once all the same, and
// waits on its own line beside them: your answers alone never lift it, and
// the card says what does (your retry). A stop a build before this one
// made, its questions never raised, gets them raised on the first tick
// (raiseOldStops), once: a question once raised stays open or answered.

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// stopQuestionsWaitRe is the wait stopQuestionsWhat words, which
// questionsWaitRe takes among the waits on questions.
var stopQuestionsWaitRe = regexp.MustCompile(`^\d+ product questions?` + regexp.QuoteMeta(stopQuestionsFrom) + `$`)

// stopQuestionsFrom are the words of a stop's product questions on the
// NEEDS YOU line, after their count ("1 product question from the local
// review's last round").
const stopQuestionsFrom = " from the local review's last round"

// stopQuestions are the product questions among the findings of stop s.
func stopQuestions(s reviewStop) []ReviewItem {
	var out []ReviewItem
	for _, i := range s.Findings {
		if i.Question {
			out = append(out, i)
		}
	}
	return out
}

// raiseStop raises the product questions stop s of task t wrote as the
// review stage's questions (askQuestions: one revision, nothing asked
// twice) and moves t to you (moveForStop).
func (e *Engine) raiseStop(ctx context.Context, t registry.Task, s reviewStop, because string) error {
	open, err := e.askStopQuestions(ctx, t)
	if err != nil {
		return err
	}
	return e.moveForStop(ctx, t, s, open, because)
}

// askStopQuestions asks task t's questions files' questions it has not
// asked, and returns its open questions that hold it.
func (e *Engine) askStopQuestions(ctx context.Context, t registry.Task) ([]registry.Question, error) {
	if _, err := e.askQuestions(ctx, t, true); err != nil {
		return nil, err
	}
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	open, err := openQuestionsOf(ctx, e.reg, cur)
	if err != nil {
		return nil, err
	}
	return e.holding(cur, open), nil
}

// moveForStop moves task t to you for stop s, its open questions open: on
// them when your answers are the stop's go-on (waitForAnswers: the NEEDS
// YOU line names them, with an alert), else on the stop's line.
func (e *Engine) moveForStop(ctx context.Context, t registry.Task, s reviewStop, open []registry.Question, because string) error {
	if s.ByAnswers && len(open) > 0 {
		cur, err := e.reg.TaskByID(ctx, t.ID)
		if err != nil {
			return err
		}
		return e.waitForAnswers(ctx, cur, open)
	}
	e.toOperator(ctx, t, s.Why, because)
	return nil
}

// stopTold is toldOfStop's verdict on stop s of task t, which raises its
// questions, when no alert since its cycle ended says you were told: they
// are raised now (a restart came between the cycle's end and the move) and
// the task is moved to you; a stop whose answers are its go-on and whose
// questions are all answered already is told.
func (e *Engine) stopTold(ctx context.Context, t registry.Task, s reviewStop) (bool, error) {
	open, err := e.askStopQuestions(ctx, t)
	if err != nil {
		return false, err
	}
	if s.ByAnswers && len(open) == 0 {
		return true, nil
	}
	return false, e.moveForStop(ctx, t, s, open, "the local review stopped for you")
}

// stopQuestionsWhat is the wait of task t on open, its open questions on
// you, when they are all the product questions of the stop of its local
// review whose answers are the go-on: "1 product question from the local
// review's last round"; "" for any other wait.
func (e *Engine) stopQuestionsWhat(t registry.Task, open []registry.Question, n int) string {
	if st, ok := e.stageOf(t, t.Stage); !ok || st.Type != config.FactoryStageReview || len(open) == 0 {
		return ""
	}
	s, ok := readReviewStop(e.d.Layout.FactoryTaskDir(t.ID))
	if !ok || !s.Asked || !s.ByAnswers || s.Fixed {
		return ""
	}
	keys := map[string]bool{}
	for _, q := range stopQuestions(s) {
		keys[QuestionKey(q.Title)] = true
	}
	if slices.ContainsFunc(open, func(q registry.Question) bool { return !keys[QuestionKey(q.Text)] }) {
		return ""
	}
	return plural(n, "product question") + stopQuestionsFrom
}

// byAnswersStop reports whether task t waits on the product questions of a
// stop of its local review whose answers are its go-on (the wait
// stopQuestionsWhat words).
func byAnswersStop(t registry.Task) bool {
	return t.State == registry.TaskNeedsYou && t.WaitsWho == waitsYou && stopQuestionsWaitRe.MatchString(t.WaitsWhat)
}

// answersGoOn reports whether task t, which waits on its questions and
// has none open (afterAnswers), waited on the product questions of a stop
// of its local review whose answers are its go-on: on you (byAnswersStop's
// wait), or on a colleague you asked one of them of in Jira (the task waits
// on them, "a question in Jira"), the stop its newest cycle's
// (review-stop.json: asked, its answers the go-on, not fixed). Either way
// the last answer goes on through your retry's own path (goOn), whose
// cleanup is the retry's: the stops' questions closed, and the loop's
// memory of the task's panics, failures, agents' run and checks dropped.
func (e *Engine) answersGoOn(ctx context.Context, t registry.Task) (bool, error) {
	if byAnswersStop(t) {
		return true, nil
	}
	if t.State != registry.TaskWaiting {
		return false, nil
	}
	if st, ok := e.stageOf(t, t.Stage); !ok || st.Type != config.FactoryStageReview {
		return false, nil
	}
	s, ok := readReviewStop(e.d.Layout.FactoryTaskDir(t.ID))
	if !ok || !s.Asked || !s.ByAnswers || s.Fixed {
		return false, nil
	}
	cycles, err := e.reg.Cycles(ctx, t.ID)
	if err != nil {
		return false, err
	}
	return len(cycles) > 0 && cycles[len(cycles)-1].ID == s.Cycle, nil
}

// goOnAfter is what runs after the writer's fix of stop s's findings, in
// task directory dir (stopEnded's then).
func goOnAfter(dir string, s reviewStop) string {
	_, then := stopEnded(dir, s)
	return then
}

// stopEnded is where stop s of the loop came, in task directory dir ("at
// the round limit", "at your end", "at the cap"), and what runs after the
// writer's fix of its findings: at the round limit, or after your end,
// which stays in force across the fix (endInForce), one round reviews the
// fix and the limit or your end decides after it (endAtRound); after the
// cap a fresh loop reviews it.
func stopEnded(dir string, s reviewStop) (where, then string) {
	end, ok := readLoopEnd(dir)
	switch {
	case ok && end.Cycle == s.Cycle && end.By == endByLimit && !end.Safe:
		return "at the round limit", "one round that reviews the fix, which the round limit ends"
	case ok && end.Cycle == s.Cycle && end.By == endByYou && !end.Safe:
		return "at your end", "one round that reviews the fix, which your end ends"
	}
	return "at the cap", "a fresh loop"
}

// raiseOldStops raises, on a tick, the product questions of each stop of
// the local review that a build before this one made without raising them:
// task t waits on you on the stop's line (review-stop.json's Why), the stop
// is its newest cycle's, ended with you and not fixed, and its findings
// hold product questions none of which the task asked yet. They are
// written and raised as a stop of this build raises them, and the task
// waits on them when nothing else keeps the stop for you (unsafeWhy of its
// loop and its round's result), else on the stop's line beside them. The
// mark in review-stop.json (Asked) and the questions, once raised open or
// answered, raise nothing again. A stop it cannot read is left as it is.
func (e *Engine) raiseOldStops(ctx context.Context, tasks []registry.Task) {
	for _, t := range tasks {
		if t.State != registry.TaskNeedsYou || t.WaitsWho != waitsYou {
			continue
		}
		if err := e.raiseOldStop(ctx, t); err != nil {
			e.log.Warn("raise the product questions of an older build's stop of the local review", "task", t.ID, "err", err)
		}
	}
}

// raiseOldStop is raiseOldStops for task t.
func (e *Engine) raiseOldStop(ctx context.Context, t registry.Task) error {
	st, ok := e.stageOf(t, t.Stage)
	if !ok || st.Type != config.FactoryStageReview {
		return nil
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	s, ok := readReviewStop(dir)
	qs := stopQuestions(s)
	if !ok || s.Asked || s.Fixed || s.Why != t.WaitsWhat || len(qs) == 0 {
		return nil
	}
	cycles, err := e.reg.Cycles(ctx, t.ID)
	if err != nil || len(cycles) == 0 {
		return err
	}
	last := cycles[len(cycles)-1]
	if last.ID != s.Cycle || last.Ended.IsZero() || (last.Exit != registry.ExitCap && last.Exit != registry.ExitOperator) {
		return nil
	}
	have, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return err
	}
	asked := askedStates(have)
	if slices.ContainsFunc(qs, func(q ReviewItem) bool { return asked[QuestionKey(q.Title)] != "" }) {
		return nil
	}
	res, ok, err := readRoundResult(dir, last.N)
	if err != nil {
		return err
	}
	loop := append(loopCycles(cycles[:len(cycles)-1]), last)
	s.Asked, s.ByAnswers = true, ok && unsafeWhy(dir, loop, res) == ""
	if err := e.writeReviewQuestions(dir, st, qs, len(loop), last.N); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, reviewStopFile), s); err != nil {
		return err
	}
	open, err := e.askStopQuestions(ctx, t)
	if err != nil {
		return err
	}
	e.event(ctx, t.ID, "review", registry.PhaseInfo, fmt.Sprintf("the stop of cycle %d raised its %s on this build (a build before it "+
		"left them for your retry)", last.N, plural(len(qs), "product question")))
	if !s.ByAnswers || len(open) == 0 {
		return nil
	}
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return err
	}
	asks, err := e.readAsks(t.ID)
	if err != nil {
		return err
	}
	state, who, what := e.questionsWait(cur, open, asks)
	if err := e.reg.TransitionTask(ctx, t.ID, []string{registry.TaskNeedsYou}, state, func(u *registry.TaskUpdate) {
		u.Set("waits_who", who)
		u.Set("waits_what", what)
		u.Because("the stop's product questions, raised on this build")
	}); err != nil {
		return err
	}
	e.alert(ctx, t.ID, TaskKey(t)+": "+who+": "+what)
	return nil
}

package factory

// Your override of an answer the answerer gave from your past answers
// (past.go): the screen's o, or `magnum factory override`. It works on a
// question of any revision, makes the answer yours (registry.OverrideAnswer)
// and bars the answer it cited from every later answer. What follows is the
// provisional answers' rework path (pendingChanges): before the gate passed
// the gate's amend follows your answer; in coding the judge amends the plan,
// then the writer follows it; past coding the task goes back to coding; and
// once the PR is out it is recorded only, the PR unchanged.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// ReqOverride is the request of your override (OverridePayload).
const ReqOverride = "override"

// OverridePayload is a ReqOverride: your answer to question Question (from
// 0) of revision Revision of task TaskID, which the answerer answered from
// your past answers: an option's label or your own words, never an ask.
// Surface is where you gave it, for the record of your input.
type OverridePayload struct {
	TaskID   int64
	Revision int
	Question int
	Answer   string
	Surface  string
}

// overrideRequest answers a ReqOverride: the answer becomes yours, its
// cite barred, answers.md is written again, your input recorded, an event
// names the question and what follows, and the result says it.
func (e *Engine) overrideRequest(ctx context.Context, p OverridePayload) (string, error) {
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	if t.State == registry.TaskStopped {
		return "", fmt.Errorf("%s is stopped: its answers are closed", TaskKey(t))
	}
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return "", err
	}
	var q registry.Question
	for _, x := range qs {
		if x.Revision == p.Revision && x.Index == p.Question {
			q = x
		}
	}
	answer := strings.TrimSpace(p.Answer)
	place := fmt.Sprintf("question %d of revision %d", p.Question+1, p.Revision)
	switch {
	case q.ID == 0:
		return "", fmt.Errorf("%s has no %s", TaskKey(t), place)
	case q.Overridden():
		return "", fmt.Errorf("%s of %s is your answer already: you overrode the answer from your past answers", place, TaskKey(t))
	case !q.FromPast():
		return "", fmt.Errorf("%s of %s was not answered from your past answers: nothing to override", place, TaskKey(t))
	case answer == "":
		return "", errors.New("the override's answer is blank")
	case strings.HasPrefix(answer, askPrefix):
		return "", fmt.Errorf("an override takes an option or your own words, never %s<login>", askPrefix)
	case normLabel(answer) == normLabel(q.Answer):
		return "", fmt.Errorf("%q is the answer from your past answers already: nothing to override", q.Answer)
	}
	cites, err := e.reg.QuestionsByID(ctx, []int64{q.CiteID})
	if err != nil {
		return "", err
	}
	if err := e.reg.OverrideAnswer(ctx, q.ID, answer); err != nil {
		return "", err
	}
	if err := e.writeAnswers(ctx, t); err != nil {
		return "", err
	}
	e.recordAnswer(ctx, t, q, answer, cmp.Or(p.Surface, answerSurface))
	follows := e.overrideFollows(t)
	e.event(ctx, t.ID, "questions", registry.PhaseInfo, fmt.Sprintf("you overrode the answer to %s (%s's) given %s; that answer is barred "+
		"from later answers; %s", place, q.RaisedBy, pastSource(q, cites[q.CiteID]), follows))
	return fmt.Sprintf("%s: you overrode the answer to %s; %s%s", TaskKey(t), place, follows, e.pausedNote()), nil
}

// overrideFollows says what follows your override on task t, from where it
// stands: before coding the gate's amend follows it, in coding the judge
// amends the plan and the writer follows it, past coding the task goes back
// to coding, and once its PR is out the PR does not change by itself.
func (e *Engine) overrideFollows(t registry.Task) string {
	if t.State == registry.TaskPublished || t.State == registry.TaskDone {
		return "recorded only: the PR does not change by itself"
	}
	kind := e.cfg.Factory.Kinds[t.Kind]
	coding, ok := e.writerStage(t)
	i, c := stageIndex(kind, t.Stage), stageIndex(kind, coding.Name)
	switch {
	case !ok || i < 0:
		return "the task's next stage reads it"
	case i < c:
		return "the judge's amend of the report follows it before coding starts"
	case i == c:
		return "the judge amends the report, then the writer follows it"
	case kind.Stages[i].Type == config.FactoryStageEffect:
		return "recorded only: the PR does not change by itself"
	}
	return "the task goes back to coding: the judge amends the report, then the writer follows it"
}

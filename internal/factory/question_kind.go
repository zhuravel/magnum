package factory

// What a question is, and what its options do (registry.Question.Kind,
// registry.Option.Effect): resolved here, by the factory's own code, where a
// question is made, never by an agent's questions file. A question whose
// answer the factory reads as a decision is of that decision's kind; one
// whose answer only goes to the agents as words is ordinary, and only that
// one takes an answer from Slack (answers_slack.go). An effect is what the
// reader of its question does with the option's label: a stop's is
// decideStop's own decision.

import (
	"context"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The effects of options beside registry.OptionText and the decisions of a
// stop (decideStop's).
const (
	effectAsk       = "ask"        // asks someone else (askPrefix)
	effectChange    = "change"     // the writer changes the code as a finding asks
	effectKeep      = "keep"       // a finding is dismissed
	effectReproduce = "reproduce"  // the judge amends the report and the reproduction is tried again
	effectLink      = "link_issue" // the task takes the issue's key
	effectNoIssue   = "no_issue"   // the task has no issue
)

// questionOf is question q of a file raised by raisedBy as task t's gate asks
// it: with its kind (kindOf) and its options' effects.
func (e *Engine) questionOf(t registry.Task, q QuestionFile, raisedBy string, stops stopsRecord) registry.Question {
	out := toQuestion(q, raisedBy)
	return withKind(out, e.kindOf(t, out, stops))
}

// kindOf is the kind of question q of task t, which a questions file holds:
// the decision some code of the factory would read its answer as (the
// reproduction question by its options, intake's by who raises it, a stop's
// by its text, a finding's by the review stage that raises it, the
// factory's own), else ordinary.
func (e *Engine) kindOf(t registry.Task, q registry.Question, stops stopsRecord) string {
	switch {
	case offersReproduction(q.Options):
		return registry.QuestionReproduction
	case isWhichIssue(q), q.RaisedBy == intakeRole:
		return registry.QuestionIntake
	case q.RaisedBy == factoryAsks, stops.isStopQuestion(q):
		return registry.QuestionStop
	}
	if st, ok := e.stageOf(t, q.RaisedBy); ok && st.Type == config.FactoryStageReview {
		return registry.QuestionFinding
	}
	return registry.QuestionOrdinary
}

// withKind is q of kind, each option with the effect the reader of such a
// question gives its label ("": not known).
func withKind(q registry.Question, kind string) registry.Question {
	return withEffects(q, kind, func(label string) string {
		switch kind {
		case registry.QuestionOrdinary:
			return wordsEffect(label)
		case registry.QuestionReproduction:
			if isDrop(label) {
				return decideDrop
			}
			return effectReproduce
		case registry.QuestionIntake:
			if label == noIssue {
				return effectNoIssue
			}
			return effectLink
		case registry.QuestionFinding:
			return findingEffect(label)
		}
		return ""
	})
}

// asStop is the question of stop sq with its kind (a check's fault, or any
// other stop) and its options' effects: what decideStop decides on each.
func (sq stopQuestion) asStop() registry.Question {
	kind := registry.QuestionStop
	if sq.ask.Kind == stopCheck {
		kind = registry.QuestionFault
	}
	return withEffects(sq.q, kind, func(label string) string {
		decision, _ := decideStop(sq.ask, label)
		return decision
	})
}

// withEffects is q of kind with each option's effect by its label, its
// options a copy.
func withEffects(q registry.Question, kind string, effect func(label string) string) registry.Question {
	q.Kind, q.Options = kind, slices.Clone(q.Options)
	for i, o := range q.Options {
		q.Options[i].Effect = effect(o.Label)
	}
	return q
}

// findingEffect is what label does as the answer to a finding's question,
// as sortRound and liveIDs read it; "" for other words.
func findingEffect(label string) string {
	switch l := strings.TrimSpace(label); {
	case strings.EqualFold(l, changeIt):
		return effectChange
	case strings.EqualFold(l, keepIt):
		return effectKeep
	}
	return ""
}

// anyStop are stops of every kind an answer can decide.
var anyStop = []stopAsk{{Kind: stopCheck, Check: "check"}, {Kind: stopCheck, Check: specsBaseKey}, {Kind: stopFix, Check: "check"},
	{Kind: stopLost}, {Kind: stopLoop}}

// wordsEffect is the effect of words (an ordinary question's option, or
// free text from Slack) as an answer: registry.OptionText, unless some
// reader of answers gives them a meaning of its own, whichever question it
// reads: an ask of someone else, a drop, a finding's options, or a stop's
// decision named in words ("skip", "bound 40m").
func wordsEffect(words string) string {
	trimmed := strings.TrimSpace(words)
	switch {
	case strings.HasPrefix(strings.ToLower(trimmed), askPrefix):
		return effectAsk
	case isDrop(words):
		return decideDrop
	case normLabel(words) == normLabel(optionPutBack):
		return decideGoOn
	}
	if effect := findingEffect(words); effect != "" {
		return effect
	}
	for _, a := range anyStop {
		switch decision, kept := decideStop(a, words); {
		case decision == decideAgain, decision == decideDirection && kept == trimmed:
			// the words as they are, which a stop takes too: no decision named
		default:
			return decision
		}
	}
	return registry.OptionText
}

// holdsPush reports whether an open question of task t, at its stage, is
// what the push of a finished change waits for: no stage from there on
// reviews or tests the change again, so the answer leads straight to the
// ready card, which your standing rule may push (push_when_recommended, on
// now or later).
func (e *Engine) holdsPush(t registry.Task) bool {
	kind := e.cfg.Factory.Kinds[t.Kind]
	i := stageIndex(kind, t.Stage)
	coding, ok := e.writerStage(t)
	return ok && i > stageIndex(kind, coding.Name) &&
		!slices.ContainsFunc(kind.Stages[i:], func(st config.FactoryStage) bool {
			return st.Type == config.FactoryStageReview || st.Type == config.FactoryStageQA
		})
}

// withPushHolds is batch, a new revision of task t's questions, with each
// ordinary question that holds the push of that kind: one coding went on
// (provisional.json holds its text), or any past the last review
// (holdsPush). While the record cannot be read no question is known to be
// ordinary.
func (e *Engine) withPushHolds(t registry.Task, batch []registry.Question) []registry.Question {
	recs, err := readProvisional(e.d.Layout.FactoryTaskDir(t.ID))
	if err != nil {
		e.log.Warn("read the questions coding went on for the kinds of a new revision", "task", t.ID, "err", err)
	}
	past := e.holdsPush(t)
	for i, q := range batch {
		if q.Kind != registry.QuestionOrdinary {
			continue
		}
		_, went := recs[QuestionKey(q.Text)]
		switch {
		case went || past:
			batch[i].Kind = registry.QuestionPushHold
		case err != nil:
			batch[i].Kind = ""
		}
	}
	return batch
}

// recordProvisional keeps recs as task t's provisional.json, the record of
// what coding went on. It makes the open ordinary questions recs holds hold
// the push first (registry.QuestionPushHold), so no moment, and no restart,
// leaves a question recorded that still takes an answer from Slack.
func (e *Engine) recordProvisional(ctx context.Context, t registry.Task, recs map[string]provisional) error {
	open, err := e.openQuestions(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, q := range open {
		if _, went := recs[QuestionKey(q.Text)]; !went {
			continue
		}
		if err := e.reg.BindQuestionKind(ctx, q.ID, registry.QuestionPushHold); err != nil {
			return err
		}
	}
	return writeProvisional(e.d.Layout.FactoryTaskDir(t.ID), recs)
}

// carried is question q as a new revision carries it: what it asks, and its
// kind and its options' effects.
func carried(q registry.Question) registry.Question {
	return registry.Question{Text: q.Text, Context: q.Context, Example: q.Example, Options: q.Options, Recommended: q.Recommended,
		Why: q.Why, RaisedBy: q.RaisedBy, Evidence: q.Evidence, Kind: q.Kind}
}

// askedAs is askedStates of the questions have as a question of kind finds
// them: an answer from Slack that is no decision of kind does not count, so
// a finding with the title of an ordinary question you answered there is
// asked for itself.
func askedAs(have []registry.Question, kind string) map[string]string {
	return askedStates(slices.DeleteFunc(slices.Clone(have), func(q registry.Question) bool {
		return q.State == registry.QuestionAnswered && !q.Decides(kind)
	}))
}

// bindOpen makes the open ordinary questions of have in the words of q
// decisions of q's kind: a decision asked in the same words is not asked
// again, so the question that stands for it must not take an answer from
// Slack.
func (e *Engine) bindOpen(ctx context.Context, have []registry.Question, q registry.Question) error {
	if q.Kind == registry.QuestionOrdinary {
		return nil
	}
	for _, x := range have {
		if x.State == registry.QuestionOpen && x.Kind == registry.QuestionOrdinary && QuestionKey(x.Text) == QuestionKey(q.Text) {
			if err := e.reg.BindQuestionKind(ctx, x.ID, q.Kind); err != nil {
				return err
			}
		}
	}
	return nil
}

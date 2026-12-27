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

// questionOf is question q of a file raised by raisedBy as a gate asks it:
// with its kind (kindOf, by reviewed, the titles of the task's findings) and
// its options' effects.
func questionOf(q QuestionFile, raisedBy string, reviewed map[string]bool) registry.Question {
	out := toQuestion(q, raisedBy)
	return withKind(out, kindOf(out, reviewed))
}

// kindOf is the kind of question q of a questions file, which an agent may
// have written, whatever the file's name says: a finding when it asks what
// the review's result does (reviewed holds its title, and its options are
// reviewQuestion's), the reproduction question when it offers that one's
// options, else ordinary. Intake's question and a stop's never come from a
// file: the factory stores them itself.
func kindOf(q registry.Question, reviewed map[string]bool) string {
	switch {
	case offersReproduction(q.Options):
		return registry.QuestionReproduction
	case reviewed[titleHash(q.Text)] && slices.EqualFunc(q.Options, []string{changeIt, keepIt}, func(o registry.Option, label string) bool { return o.Label == label }):
		return registry.QuestionFinding
	}
	return registry.QuestionOrdinary
}

// reviewedTitles are the titles (titleHash) of the findings task id's local
// review raised, as the registry has them of the review's own results
// (seeFindings): no agent writes there.
func (e *Engine) reviewedTitles(ctx context.Context, id int64) (map[string]bool, error) {
	fs, err := e.reg.Findings(ctx, id)
	if err != nil {
		return nil, err
	}
	titles := map[string]bool{}
	for _, f := range fs {
		titles[f.TitleHash] = true
	}
	return titles, nil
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
// what the push of a finished change waits for: from there on to the next
// decision no round of the local review is certain any more, so the answer
// may lead straight to the ready card, which your standing rule may push
// (push_when_recommended, on now or later). A round is certain only while a
// review stage is ahead (nextStage: as the task will walk) and the task had
// none yet: after the first one the stage has ways to pass without another
// (its head passed, your end, a fix past the cap, a merge of the base). QA
// may find nothing to test, so it holds back no push. A task whose place in
// its kind, or whose rounds, are not known is held.
func (e *Engine) holdsPush(ctx context.Context, t registry.Task) bool {
	kind, ok := e.cfg.Factory.Kinds[t.Kind]
	i := stageIndex(kind, t.Stage)
	if !ok || i < 0 && t.Stage != "" {
		return true
	}
	for i = max(i, 0) - 1; ; { // the task's own stage first
		name, _ := e.nextStage(t, kind, i)
		if i = stageIndex(kind, name); i < 0 {
			return false // no push ahead
		}
		switch kind.Stages[i].Type {
		case config.FactoryStageDecision, config.FactoryStageEffect:
			return true
		case config.FactoryStageReview:
			cycles, err := e.reg.Cycles(ctx, t.ID)
			if err != nil {
				e.log.Warn("read the rounds of the local review for what an answer leads to", "task", t.ID, "err", err)
			}
			return err != nil || len(cycles) > 0
		}
	}
}

// withPushHolds is batch, a new revision of task t's questions, with each
// ordinary question that holds the push of that kind: one coding went on
// (provisional.json holds its text), or any with no review certain ahead
// (holdsPush). While the record cannot be read no question is known to be
// ordinary (registry.QuestionUnknown).
func (e *Engine) withPushHolds(ctx context.Context, t registry.Task, batch []registry.Question) []registry.Question {
	recs, err := readProvisional(e.d.Layout.FactoryTaskDir(t.ID))
	if err != nil {
		e.log.Warn("read the questions coding went on for the kinds of a new revision", "task", t.ID, "err", err)
	}
	past := e.holdsPush(ctx, t)
	for i, q := range batch {
		if q.Kind != registry.QuestionOrdinary {
			continue
		}
		_, went := recs[QuestionKey(q.Text)]
		switch {
		case went || past:
			batch[i].Kind = registry.QuestionPushHold
		case err != nil:
			batch[i].Kind = registry.QuestionUnknown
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
// them. A decision counts only the questions that were asked as one of its
// kind (Question.Decides), open or answered: any other in its words had
// another text around it and other options, so its answer decides nothing.
// For any other question every row in its words counts.
func askedAs(have []registry.Question, kind string) map[string]string {
	if !registry.IsDecision(kind) {
		return askedStates(have)
	}
	return askedStates(slices.DeleteFunc(slices.Clone(have), func(q registry.Question) bool { return !q.Decides(kind) }))
}

// carriedWith are the open questions of task id that its next revision
// carries beside the new ones qs: all but those a decision of qs asks in the
// same words, which its own full question replaces. One you had asked of
// someone else ends that ask: the decision waits on you.
func (e *Engine) carriedWith(id int64, open, qs []registry.Question) ([]registry.Question, error) {
	decision := map[string]bool{}
	for _, q := range qs {
		if registry.IsDecision(q.Kind) {
			decision[QuestionKey(q.Text)] = true
		}
	}
	var out []registry.Question
	for _, q := range open {
		k := QuestionKey(q.Text)
		if registry.IsDecision(q.Kind) || !decision[k] {
			out = append(out, carried(q))
			continue
		}
		asks, err := e.readAsks(id)
		if err != nil {
			return nil, err
		}
		if _, asked := asks[k]; asked {
			delete(asks, k)
			if err := e.writeAsks(id, asks); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

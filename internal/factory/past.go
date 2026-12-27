package factory

// Answers from your past answers (the operator's decisions of 2026-11-26;
// [factory] past_answers; DECISIONS "A factory question your past answers
// decide is answered from them"). At the no_open_questions gate, before a
// batch's questions reach you, one short turn of the answerer
// (config.FactoryAnswererRole: a Claude role, never a Codex fallback) runs
// through Runtime.Ask in the task's folder, never the copy, and is given the
// two files the factory writes there: the batch's questions it may answer
// (past-questions.json) and your past answers it may cite
// (past-answers.json, 0600, under the state directory, never in the
// repository). It writes past-decisions.json. Once the turn ended, the
// three files are removed from the folder (dropPastFiles). Its tools are
// Read and Write alone (no shell, web or MCP tool), but they reach any path
// (its session skips permission prompts, as every role's does): only its
// prompt keeps it to those files, and what keeps a wrong answer out is the
// bar in Go (pastBar), against the corpus read again from the registry.
//
// The corpus (pastCorpus) is every answer you gave in the factory, any
// repository, the newest per question, answered at most pastWindow ago,
// redacted (execx.Redact): never an answer the answerer gave, a question
// you asked of someone, a voided one, one you flagged unclear, one of the
// never-list, one whose cite you overrode (barred), or one of another task
// marked never for Codex. Another task's
// answer is in it only for a process question, as pastTopic finds one in
// the question's own words (how many PRs, a feature flag first, an ADR,
// this ticket or a separate one): a product question is settled only by an
// answer of the same task. The answerer gets each question's topic and
// each answer's, and whether it is of this task; the Go check holds the
// same rule.
//
// The never-list (pastNever) keeps a question from the turn before it and
// from an answer after it: intake's question, the reproduction question,
// the factory's own, a stop's decision (and the local review's product
// questions), one asked of someone, and any whose words name credentials or
// permissions, production, deploys, merges or releases, migrations or the
// schema, or deletes. An answer stands only when it passes the confidence
// bar (pastBar), else the question stays with you.
//
// An answer that stands is the question's (registry.AnswerFromPast:
// answered_by 'past', its cite kept), answers.md names its source by place
// (never another task's words), the cards list it, and o or `magnum
// factory override` overrides it through the rework path of the
// provisional answers: when the gate passes, each such answer is recorded
// in provisional.json with source "past" (recordPastAtGate), so an override
// in coding amends the plan, then reaches the writer, and one past coding
// sends the task back to coding; after the push it is recorded only. The
// rest of the batch waits for you as before, its recommendations and the
// lone-question pass with it.
//
// The gate holds the alert while the turn runs, at most pastBound;
// answerer.json keeps each turn, so a question gets one turn over its life
// and a restart asks nothing twice. With past_answers = "shadow", or after
// you overrode more than pastMissMost of its last pastLast answers
// (pastMode: by itself, with an event and a line on the screen), the turn
// runs beside the alert and only records what it would have answered
// (registry.RecordShadow); your answers settle those, and once at most
// pastMissMost of its last pastLast would have missed, it is on again.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// AnswerPrompt is the prompt of the answerer's turn of the questions gate.
const AnswerPrompt = "factory-answer.md"

// The files of an answerer's turn, in the task's directory: its record,
// the questions it gets, your past answers it may cite and the decisions
// it writes.
const (
	pastFile       = "answerer.json"
	pastInFile     = "past-questions.json"
	pastCorpusFile = "past-answers.json"
	pastOutFile    = "past-decisions.json"
)

const (
	// pastBound bounds an answerer's turn, and so the gate's hold of the
	// alert; pastBoundWords are its words.
	pastBound      = 5 * time.Minute
	pastBoundWords = "5 minutes"
	// pastWindow is how old an answer of yours may be and still be cited.
	pastWindow = 90 * 24 * time.Hour
	// pastLast are the answerer's outcomes the fall back to shadow counts,
	// and pastMissMost the most of them it may have missed and stay on.
	pastLast     = 10
	pastMissMost = 1
)

// The outcomes of an answerer's turn.
const (
	pastAnswered = "answered" // it answered (shadow: would have answered) at least one question
	pastNone     = "none"     // it answered none, or gave nothing within its bound
	pastFailed   = "failed"   // its ask failed, or the turn could not begin
)

// provisionalPast is the source of a provisional record of an answer the
// answerer gave from your past answers (provisional.Source).
const provisionalPast = "past"

// pastTurn is an answerer's turn as answerer.json keeps it: the questions
// it got (their QuestionKey), the mode it ran in (on or shadow), the gate
// stage, the role, when it began and ended, what came of it and why, the
// answers that passed the bar (Gave: given, or in shadow recorded), the
// questions it left to you with why, and whether its session was parked.
type pastTurn struct {
	Keys    []string   `json:"keys"`
	Mode    string     `json:"mode"`
	Gate    string     `json:"gate"`
	Role    string     `json:"role,omitempty"`
	Started time.Time  `json:"started"`
	Ended   time.Time  `json:"ended,omitzero"`
	Outcome string     `json:"outcome,omitempty"`
	Why     string     `json:"why,omitempty"`
	Gave    []pastGave `json:"gave,omitempty"`
	Left    []pastLeft `json:"left,omitempty"`
	Parked  bool       `json:"parked,omitempty"`
}

// pastGave is an answer of a turn that passed the bar: the question's key,
// the option's label and the cited question's id.
type pastGave struct {
	Key    string `json:"key"`
	Option string `json:"option"`
	Cite   int64  `json:"cite"`
}

// pastLeft is a question a turn left to you, and why.
type pastLeft struct {
	Key string `json:"key"`
	Why string `json:"why"`
}

// pastQuestion is a question as past-questions.json hands it to the
// answerer, its words redacted.
type pastQuestion struct {
	Question string            `json:"question"`
	Context  string            `json:"context"`
	Options  []registry.Option `json:"options"`
	Topic    string            `json:"topic"`
}

// pastEntry is one of your past answers as past-answers.json gives it: the
// question's id (its cite), where it was asked, whether in this task, its
// process topic, its words, the labels it offered and your answer, all
// redacted, and the day you answered.
type pastEntry struct {
	ID       int64    `json:"id"`
	Place    string   `json:"place"`
	SameTask bool     `json:"same_task"`
	Topic    string   `json:"topic"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Answer   string   `json:"answer"`
	Answered string   `json:"answered"`
}

// pastDecision is one of past-decisions.json: the question's text, answer
// or ask, the option's label, the cite, the cited answer word for word, and
// the other answers of yours that say the same.
type pastDecision struct {
	Question string  `json:"question"`
	Decision string  `json:"decision"`
	Option   string  `json:"option"`
	Cite     int64   `json:"cite"`
	Quote    string  `json:"quote"`
	Also     []int64 `json:"also"`
}

// readPastTurns reads answerer.json in task directory dir; none is no turn.
func readPastTurns(dir string) ([]pastTurn, error) {
	b, err := os.ReadFile(filepath.Join(dir, pastFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var turns []pastTurn
	if err := json.Unmarshal(b, &turns); err != nil {
		return nil, fmt.Errorf("%s: %w", pastFile, err)
	}
	return turns, nil
}

// pastTurnOf is the newest turn of turns that got the question of key.
func pastTurnOf(turns []pastTurn, key string) (pastTurn, bool) {
	for _, t := range slices.Backward(turns) {
		if slices.Contains(t.Keys, key) {
			return t, true
		}
	}
	return pastTurn{}, false
}

// pastMode is how the questions gate uses your past answers now: [factory]
// past_answers, but on falls back to shadow by itself while more than
// pastMissMost of the answerer's last pastLast outcomes missed (an override
// of yours, or a shadow answer yours differs from), which an event says
// once each way. An unknown value, or none, is off.
func (e *Engine) pastMode(ctx context.Context) string {
	switch e.cfg.Factory.PastAnswers {
	case config.FactoryPastShadow:
		return config.FactoryPastShadow
	case config.FactoryPastOn:
	default:
		return config.FactoryPastOff
	}
	fb, err := pastFallback(ctx, e.reg)
	if err != nil {
		e.log.Warn("read the answerer's last outcomes; it runs in shadow meanwhile", "err", err)
		return config.FactoryPastShadow
	}
	e.notePastMode(ctx, fb)
	if fb.fell {
		return config.FactoryPastShadow
	}
	return config.FactoryPastOn
}

// pastFall is the fall back to shadow as the answerer's outcomes say it:
// whether it holds, and how many of how many outcomes missed.
type pastFall struct {
	fell       bool
	missed, of int
}

// pastFallback reads the answerer's last pastLast settled outcomes from
// reg: more than pastMissMost of them missed, and it runs in shadow.
func pastFallback(ctx context.Context, reg *registry.Registry) (pastFall, error) {
	out, err := reg.PastOutcomes(ctx)
	if err != nil {
		return pastFall{}, err
	}
	out = out[:min(len(out), pastLast)]
	fb := pastFall{of: len(out)}
	for _, o := range out {
		if o.Missed {
			fb.missed++
		}
	}
	fb.fell = fb.missed > pastMissMost
	return fb, nil
}

// pastFellWords and pastBackWords start the events of the fall back and of
// its end (kind pastEventKind, the factory's own); notePastMode reads the
// newest of them after a restart.
const (
	pastEventKind = "past_answers"
	pastFellWords = "answers from your past answers fell back to shadow"
	pastBackWords = "answers from your past answers are on again"
)

// notePastMode says, once each way, that the answerer fell back to shadow
// or is on again: an event of the factory's own, which the newest of them
// tells after a restart.
func (e *Engine) notePastMode(ctx context.Context, fb pastFall) {
	if e.pastFell == nil {
		fell := false
		if evs, err := e.reg.RecentEvents(ctx, 1, pastEventKind); err == nil && len(evs) > 0 {
			fell = strings.HasPrefix(evs[0].Text, pastFellWords)
		}
		e.pastFell = &fell
	}
	if *e.pastFell == fb.fell {
		return
	}
	*e.pastFell = fb.fell
	text := fmt.Sprintf("%s: you overrode %d of its last %d answers; it records what it would answer, answers nothing, and is on again "+
		"once at most %d of its last %d would have missed", pastFellWords, fb.missed, fb.of, pastMissMost, pastLast)
	if !fb.fell {
		text = fmt.Sprintf("%s: %d of its last %d answers missed", pastBackWords, fb.missed, fb.of)
	}
	e.event(ctx, 0, pastEventKind, registry.PhaseInfo, text)
}

// answerFromPast is the questions gate st's step for task t before its open
// questions (open, those that hold it) wait for you: an answerer's turn in
// flight is settled, and while it still runs in on mode the gate holds
// (held: the task waits on the answerer, at most pastBound, and no alert
// goes out); else a turn begins for the questions no turn got that the
// never-list leaves and your past answers could decide, and holds the same
// way. In shadow the turn runs beside your alert; off runs none. Its
// answers are the questions' before the gate reads them again. A turn that
// ended with its session still live (you are in its pane) begins no other
// on it: Ask sends a live session nothing, so the rest asks you.
func (e *Engine) answerFromPast(ctx context.Context, t registry.Task, st config.FactoryStage, open []registry.Question) (held bool, err error) {
	mode := e.pastMode(ctx)
	if mode == config.FactoryPastOff || e.d.Runtime == nil {
		return false, nil
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	turns, err := readPastTurns(dir)
	if err != nil {
		return false, err
	}
	if pastIdle(turns) { // no turn in flight: a file one left goes before the gate reads on
		e.sweepPast(t, dir)
	} else {
		n := len(turns)
		if err := e.settlePast(ctx, t, dir, turns); err != nil {
			return false, err
		}
		if turns, err = readPastTurns(dir); err != nil {
			return false, err
		}
		switch turn := turns[n-1]; {
		case turn.Ended.IsZero():
			return e.holdForPast(ctx, t, turn), nil
		case !turn.Parked:
			return false, e.endPastHold(ctx, t)
		}
		if open, err = e.openQuestions(ctx, t.ID); err != nil { // its answers are the questions' now
			return false, err
		}
		open = e.holding(t, open)
	}
	want, corpus, err := e.pastWanted(ctx, t, open, turns)
	if err != nil || len(want) == 0 || e.drainsHeld() {
		return false, cmp.Or(err, e.endPastHold(ctx, t))
	}
	turn, err := e.beginPast(ctx, t, st, dir, turns, want, corpus, mode)
	if err != nil || !turn.Ended.IsZero() {
		return false, err
	}
	return e.holdForPast(ctx, t, turn), nil
}

// holdForPast holds task t's questions gate for turn, an answerer's turn
// at work in on mode: the task waits on the answerer, saying for how many
// questions and its bound. A shadow turn holds nothing.
func (e *Engine) holdForPast(ctx context.Context, t registry.Task, turn pastTurn) bool {
	if turn.Mode != config.FactoryPastOn {
		return false
	}
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		cur = t
	}
	e.waitOn(ctx, cur, turn.Role, pastWhat(len(turn.Keys)))
	return true
}

// pastWhat is the wait of a task whose n questions the answerer reads.
func pastWhat(n int) string {
	return "answers " + plural(n, "question") + " from your past answers, up to " + pastBoundWords
}

// endPastHold ends task t's wait on the answerer once its turn ended: the
// gate's own wait follows.
func (e *Engine) endPastHold(ctx context.Context, t registry.Task) error {
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return err
	}
	if cur.WaitsWho == config.FactoryAnswererRole && strings.HasSuffix(cur.WaitsWhat, " from your past answers, up to "+pastBoundWords) {
		e.waitOn(ctx, cur, "", "")
	}
	return nil
}

// pastWanted are the questions of open (task t's, waiting on you) that an
// answerer's turn takes now: no turn of turns got it, the never-list leaves
// it (pastNever), and your past answers could decide it (an answer of this
// task in the corpus, or another task's of its process topic); with the
// corpus they are given.
func (e *Engine) pastWanted(ctx context.Context, t registry.Task, open []registry.Question, turns []pastTurn) ([]registry.Question, []pastEntry, error) {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	asks, err := readAsksIn(dir)
	if err != nil {
		return nil, nil, err
	}
	stops, err := readStops(dir)
	if err != nil {
		return nil, nil, err
	}
	var want []registry.Question
	for _, q := range open {
		if _, got := pastTurnOf(turns, QuestionKey(q.Text)); got || e.pastNever(t, q, asks, stops) != "" {
			continue
		}
		want = append(want, q)
	}
	if len(want) == 0 {
		return nil, nil, nil
	}
	corpus, _, err := e.pastCorpus(ctx, t, e.now())
	if err != nil {
		return nil, nil, err
	}
	want = slices.DeleteFunc(want, func(q registry.Question) bool {
		topic := pastTopic(q.Text)
		return !slices.ContainsFunc(corpus, func(c pastEntry) bool { return c.SameTask || (topic != "" && c.Topic == topic) })
	})
	return want, corpus, nil
}

// beginPast begins the answerer's turn of questions qs of task t (task
// directory dir, its turns so far, at questions gate st, in mode): the
// turn is recorded first, then its two files are written and the answerer
// is asked off the loop, so no file is ever in the folder without a turn
// that removes it (a restart between the two leaves a turn with no files,
// which settlePast ends unasked). A config without a Claude answerer, or a
// prompt or a file that cannot be written, records a turn that ended and
// why (pastNotBegun), and the questions wait for you.
func (e *Engine) beginPast(ctx context.Context, t registry.Task, st config.FactoryStage, dir string, turns []pastTurn, qs []registry.Question,
	corpus []pastEntry, mode string) (pastTurn, error) {
	turn := pastTurn{Mode: mode, Gate: st.Name, Started: e.now()}
	in := make([]pastQuestion, 0, len(qs))
	for _, q := range qs {
		turn.Keys = append(turn.Keys, QuestionKey(q.Text))
		opts := make([]registry.Option, len(q.Options))
		for i, o := range q.Options {
			opts[i] = registry.Option{Label: execx.Redact(o.Label), Means: execx.Redact(o.Means)}
		}
		in = append(in, pastQuestion{Question: execx.Redact(q.Text), Context: execx.Redact(q.Context), Options: opts, Topic: pastTopic(q.Text)})
	}
	role, ok := e.cfg.FactoryRole(config.FactoryAnswererRole)
	err := errors.New("no [[factory.role]] " + config.FactoryAnswererRole + " of the claude kind")
	var prompt string
	if ok && role.AgentKind() == config.KindClaude {
		turn.Role = role.Name
		prompt, err = e.renderRole(ctx, t, config.FactoryStage{Prompt: AnswerPrompt}, role, role, Copy{})
	}
	if err != nil {
		return e.pastNotBegun(ctx, t, dir, turns, turn, err)
	}
	if err := writeJSON(filepath.Join(dir, pastFile), append(turns, turn)); err != nil { // the turn first: no file is written without it
		return turn, err
	}
	if e.pastRecorded != nil {
		e.pastRecorded()
	}
	err = writeJSON(filepath.Join(dir, pastInFile), in)
	if err == nil {
		err = writeJSON(filepath.Join(dir, pastCorpusFile), corpus) // 0600, as every file writeJSON writes
	}
	if err == nil {
		err = os.Remove(filepath.Join(dir, pastOutFile)) // an earlier turn's, which is not this one's
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err != nil {
		return e.pastNotBegun(ctx, t, dir, turns, turn, err)
	}
	if !e.beginTalk(t.ID) { // a talk runs: the turn is asked once it ended (askPastIfDue)
		return turn, nil
	}
	e.askPast(ctx, t, role, prompt, turn)
	return turn, nil
}

// pastNotBegun ends turn of task t (task directory dir, after turns), which
// could not begin for err, before its ask: the files it wrote are removed
// (sweepPast), an event says why, and answerer.json holds it ended, its
// session parked (none started).
func (e *Engine) pastNotBegun(ctx context.Context, t registry.Task, dir string, turns []pastTurn, turn pastTurn, err error) (pastTurn, error) {
	turn.Ended, turn.Outcome, turn.Why, turn.Parked = turn.Started, pastFailed, askFailWhy(cmp.Or(turn.Role, config.FactoryAnswererRole), err), true
	e.event(ctx, t.ID, "questions", registry.PhaseFail, "answers from your past answers: "+turn.Why)
	e.sweepPast(t, dir) // a file written before the one that failed
	return turn, writeJSON(filepath.Join(dir, pastFile), append(turns, turn))
}

// askPast asks the answerer for task t's turn off the loop, and says so:
// the event marks the ask as begun (askedPast), so a restart asks nothing
// twice. The caller holds the task's talk mark.
func (e *Engine) askPast(ctx context.Context, t registry.Task, role config.Role, prompt string, turn pastTurn) {
	e.ask(t, role, role, prompt, "the answers of "+TaskKey(t)+"'s questions from your past answers")
	shadow := ""
	if turn.Mode == config.FactoryPastShadow {
		shadow = " (shadow: it answers none, the questions are yours)"
	}
	e.event(ctx, t.ID, "questions", registry.PhaseInfo, fmt.Sprintf("%s %s%s", role.Name, pastWhat(len(turn.Keys)), shadow))
}

// askedPast reports whether turn's ask began: its event is written once
// the ask is on its way.
func (e *Engine) askedPast(ctx context.Context, t registry.Task, turn pastTurn) bool {
	evs, err := e.reg.Events(ctx, t.ID, 200)
	return err != nil || slices.ContainsFunc(evs, func(ev registry.Event) bool {
		return ev.Kind == "questions" && !ev.At.Before(turn.Started.Truncate(time.Second)) && strings.HasPrefix(ev.Text, turn.Role+" answers ") &&
			strings.Contains(ev.Text, " from your past answers, up to ")
	})
}

// askPastIfDue asks for turn now when its ask never began (a talk ran when
// it was recorded, or a restart came between the record and the ask). A
// turn whose ask ran is left to its bound: there is no retry.
func (e *Engine) askPastIfDue(ctx context.Context, t registry.Task, turn pastTurn, running bool) error {
	if running || e.drainsHeld() || !e.beginTalk(t.ID) {
		return nil
	}
	role, ok := e.cfg.FactoryRole(turn.Role)
	if !ok || e.askedPast(ctx, t, turn) {
		e.endTalk(t.ID)
		return nil
	}
	prompt, err := e.renderRole(ctx, t, config.FactoryStage{Prompt: AnswerPrompt}, role, role, Copy{})
	if err != nil {
		e.endTalk(t.ID)
		return err
	}
	e.askPast(ctx, t, role, prompt, turn)
	return nil
}

// formPastAnswers is the tick's pass over tasks: an answerer's turn in
// flight is settled (a shadow turn runs while its task waits on you, which
// the gate no longer advances), and an ended one's session parked.
func (e *Engine) formPastAnswers(ctx context.Context, tasks []registry.Task) {
	if e.d.Runtime == nil {
		return
	}
	for _, t := range tasks {
		if t.QuestionRev == 0 || t.State == registry.TaskDone || t.State == registry.TaskStopped {
			continue
		}
		dir := e.d.Layout.FactoryTaskDir(t.ID)
		turns, err := readPastTurns(dir)
		if err != nil {
			e.log.Warn("read the answerer's turns", "task", t.ID, "err", err)
			continue
		}
		if pastIdle(turns) { // no turn in flight: a file one left goes
			e.sweepPast(t, dir)
			continue
		}
		if err := e.settlePast(ctx, t, dir, turns); err != nil {
			e.log.Warn("settle the answerer's turn", "task", t.ID, "err", err)
		}
	}
}

// settlePast settles task t's newest answerer's turn (the last of turns,
// in task directory dir): a past-decisions.json written since it began
// gives its answers (applyPast), a failed ask or the bound past ends it with
// none, and an ended turn's session is parked once its ask no longer runs
// and you are not in its pane (EndAsk). A turn recorded while a talk ran
// is asked now.
func (e *Engine) settlePast(ctx context.Context, t registry.Task, dir string, turns []pastTurn) error {
	turn := &turns[len(turns)-1]
	running, failed := e.askState(t.ID)
	now := e.now()
	if turn.Ended.IsZero() {
		decisions, ok := readPastDecisions(dir, turn.Started)
		switch {
		case failed != nil:
			turn.Outcome, turn.Why = pastFailed, askFailWhy(turn.Role, failed)
		case ok:
			if err := e.applyPast(ctx, t, turn, decisions); err != nil {
				return err
			}
		case !running && !pastFilesWritten(dir) && !e.askedPast(ctx, t, *turn): // a restart between the turn's record and its files
			turn.Outcome, turn.Why = pastFailed, turn.Role+" was never asked: the factory had not written its files"
		case now.Before(turn.Started.Add(pastBound)):
			return e.askPastIfDue(ctx, t, *turn, running)
		default:
			turn.Outcome, turn.Why = pastNone, fmt.Sprintf("%s gave none within %s", turn.Role, pastBoundWords)
		}
		turn.Ended = now
		e.event(ctx, t.ID, "questions", registry.PhaseInfo, "answers from your past answers: "+turn.Why)
	}
	e.sweepPast(t, dir) // each pass until the session is parked: a decision written late goes too
	if !running && turn.Role != "" {
		switch err := e.d.Runtime.EndAsk(ctx, t, turn.Role); {
		case errors.Is(err, agents.ErrHumanActive): // you are in its pane: parked once you left
		case err != nil:
			e.log.Warn("park the answerer", "task", t.ID, "role", turn.Role, "err", err)
		default:
			turn.Parked = true
		}
	} else if turn.Role == "" {
		turn.Parked = true
	}
	if err := writeJSON(filepath.Join(dir, pastFile), turns); err != nil {
		return err
	}
	if turn.Mode == config.FactoryPastOn && len(turn.Gave) > 0 && turn.Ended.Equal(now) {
		return e.afterPast(ctx, t, *turn)
	}
	return nil
}

// dropPastFiles removes the files of an answerer's turn that ended from task
// directory dir: the batch it got, your past answers it might cite (other
// tasks' words among them) and its decisions (their quotes), which the
// task's later agents, Codex roles among them, would read as the files the
// other agents of the task wrote. answerer.json keeps what came of the turn,
// and the registry the answers.
func dropPastFiles(dir string) error {
	var errs []error
	for _, name := range []string{pastInFile, pastCorpusFile, pastOutFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// sweepPast removes task t's answerer's files from its directory dir
// (dropPastFiles), saying a failure in the log: once a turn ended, and on
// every pass while no turn is in flight (pastIdle), so a file a crash or a
// failed write left with no turn to remove it goes too.
func (e *Engine) sweepPast(t registry.Task, dir string) {
	if err := dropPastFiles(dir); err != nil {
		e.log.Warn("remove the answerer's files", "task", t.ID, "err", err)
	}
}

// pastIdle reports whether no answerer's turn of turns is in flight: there
// is none, or the newest ended and its session was parked.
func pastIdle(turns []pastTurn) bool {
	n := len(turns)
	return n == 0 || (!turns[n-1].Ended.IsZero() && turns[n-1].Parked)
}

// pastFilesWritten reports whether both files the answerer reads are in
// task directory dir.
func pastFilesWritten(dir string) bool {
	for _, name := range []string{pastInFile, pastCorpusFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return false
		}
	}
	return true
}

// readPastDecisions reads past-decisions.json in dir when it was written at
// or after since; ok is false while it is not there, older, or does not
// parse (the answerer may be writing it).
func readPastDecisions(dir string, since time.Time) ([]pastDecision, bool) {
	path := filepath.Join(dir, pastOutFile)
	fi, err := os.Stat(path)
	if err != nil || fi.ModTime().Before(since.Truncate(time.Second)) {
		return nil, false
	}
	b, err := os.ReadFile(path)
	var out []pastDecision
	if err != nil || json.Unmarshal(b, &out) != nil {
		return nil, false
	}
	return out, true
}

// applyPast gives the open questions of task t's newest revision that turn
// got the answers of decisions that pass the bar (pastBar, against the
// corpus read now): in on mode the question's answer, in shadow its record;
// a question answered, voided or changed since keeps what it has. turn's
// outcome, why, answers and leftovers are set.
func (e *Engine) applyPast(ctx context.Context, t registry.Task, turn *pastTurn, decisions []pastDecision) error {
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return err
	}
	open, err := openQuestionsOf(ctx, e.reg, cur)
	if err != nil {
		return err
	}
	corpus, barred, err := e.pastCorpus(ctx, cur, e.now())
	if err != nil {
		return err
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	asks, err := readAsksIn(dir)
	if err != nil {
		return err
	}
	stops, err := readStops(dir)
	if err != nil {
		return err
	}
	for _, k := range turn.Keys {
		i := slices.IndexFunc(open, func(q registry.Question) bool { return QuestionKey(q.Text) == k })
		j := slices.IndexFunc(decisions, func(d pastDecision) bool { return QuestionKey(d.Question) == k })
		var label, why string
		switch {
		case i < 0:
			why = "answered or replaced since"
		case j < 0:
			why = "the answerer gave no decision for it"
		default:
			label, why = e.pastBar(cur, open[i], decisions[j], corpus, barred, asks, stops)
		}
		if why == "" {
			why = e.givePast(ctx, cur, open[i], label, decisions[j].Cite, turn.Mode)
		}
		if why != "" {
			turn.Left = append(turn.Left, pastLeft{Key: k, Why: why})
			continue
		}
		turn.Gave = append(turn.Gave, pastGave{Key: k, Option: label, Cite: decisions[j].Cite})
	}
	verb := "answered"
	if turn.Mode == config.FactoryPastShadow {
		verb = "would have answered (shadow)"
	}
	turn.Outcome, turn.Why = pastAnswered, fmt.Sprintf("%s %s %d of %d", turn.Role, verb, len(turn.Gave), len(turn.Keys))
	if len(turn.Gave) == 0 {
		turn.Outcome = pastNone
	}
	if len(turn.Left) > 0 {
		whys := make([]string, len(turn.Left))
		for i, l := range turn.Left {
			whys[i] = l.Why
		}
		turn.Why += "; left to you: " + strings.Join(whys, "; ")
	}
	return nil
}

// givePast gives question q of task t the answer label from your answer to
// question cite: in on mode its answer (registry.AnswerFromPast), in shadow
// the record of what it would have been. A question answered or replaced
// meanwhile keeps what it has, and why says so.
func (e *Engine) givePast(ctx context.Context, t registry.Task, q registry.Question, label string, cite int64, mode string) (why string) {
	var err error
	if mode == config.FactoryPastShadow {
		err = e.reg.RecordShadow(ctx, q.ID, label, cite)
	} else {
		err = e.reg.AnswerFromPast(ctx, t.ID, q.Revision, q.Index, label, cite)
	}
	switch {
	case errors.Is(err, registry.ErrConflict), errors.Is(err, registry.ErrStaleRevision):
		return "answered or replaced since"
	case err != nil:
		e.log.Warn("record an answer from your past answers", "task", t.ID, "question", q.ID, "err", err)
		return "the factory could not record it"
	}
	return ""
}

// afterPast follows turn's answers of task t, given in on mode: answers.md
// is written again (its source named by place), an event names them, a
// task that waits on its questions moves as your answers move it
// (afterAnswers), and when no question of the newest revision is left on
// you a quiet alert (alertQuiet: listed by !, never a toast) says the batch
// went on without you.
func (e *Engine) afterPast(ctx context.Context, t registry.Task, turn pastTurn) error {
	if err := e.writeAnswers(ctx, t); err != nil {
		return err
	}
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return err
	}
	open, err := openQuestionsOf(ctx, e.reg, cur)
	if err != nil {
		return err
	}
	asks, err := readAsksIn(e.d.Layout.FactoryTaskDir(t.ID))
	if err != nil {
		return err
	}
	if onYou, _, _ := questionsAsked(e.holding(cur, open), asks); onYou == 0 {
		e.event(ctx, t.ID, alertQuiet, registry.PhaseInfo, fmt.Sprintf("%s: %s answered from your past answers, none left for you: "+
			"the task goes on; the cards list them, and o overrides one", TaskKey(cur), plural(len(turn.Gave), "question")))
	}
	return e.afterAnswers(ctx, cur)
}

// recordPastAtGate records, as questions gate st of task t passes, each
// answer the answerer gave from your past answers that provisional.json
// does not hold yet (source "past", its option the label coding goes on):
// your override after it changes the plan as another answer to a
// provisional question does (pendingChanges). An override before the gate
// passed is your answer at the gate, which its amend follows.
func (e *Engine) recordPastAtGate(ctx context.Context, t registry.Task, st config.FactoryStage) error {
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return err
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	recs, err := readProvisional(dir)
	if err != nil {
		return err
	}
	added := false
	for _, q := range qs {
		k := QuestionKey(q.Text)
		if _, ok := recs[k]; ok || !q.FromPast() {
			continue
		}
		if recs == nil {
			recs = map[string]provisional{}
		}
		recs[k] = provisional{Text: q.Text, RaisedBy: q.RaisedBy, Revision: q.Revision, Index: q.Index, Label: q.Answer, Gate: st.Name,
			At: e.now(), Source: provisionalPast}
		added = true
	}
	if !added {
		return nil
	}
	return e.recordProvisional(ctx, t, recs)
}

// pastCorpus is your past answers task t's answerer may cite at now
// (pastEntry, their words redacted), and the cites barred (those you
// overrode): your newest answer to each question of any task, answered
// since now less pastWindow, never an answer the answerer gave (a question
// whose newest answer is its own is not in it), a question you asked of
// someone, one you flagged unclear, one of the never-list, or a barred
// one; another task's only with a process topic (pastTopic), and never one
// of a task marked never for Codex (Task.CodexNever: Codex refused it), whose
// words the corpus file would bring into this task's folder, where its
// Codex roles read what the other agents wrote.
func (e *Engine) pastCorpus(ctx context.Context, t registry.Task, now time.Time) ([]pastEntry, map[int64]bool, error) {
	outcomes, err := e.reg.PastOutcomes(ctx)
	if err != nil {
		return nil, nil, err
	}
	barred := map[int64]bool{}
	for _, o := range outcomes {
		if !o.Shadow && o.Missed {
			barred[o.Cite] = true
		}
	}
	rows, err := e.reg.AnsweredSince(ctx, now.Add(-pastWindow))
	if err != nil {
		return nil, nil, err
	}
	type key struct {
		task int64
		text string
	}
	newest := map[key]registry.Question{}
	var order []key
	for _, q := range rows { // by task, revision and position: the newest answer of a question stands
		k := key{q.TaskID, QuestionKey(q.Text)}
		if _, ok := newest[k]; !ok {
			order = append(order, k)
		}
		newest[k] = q
	}
	asked := map[int64]map[string]bool{}
	codexNever := map[int64]bool{} // the other tasks', by id
	var out []pastEntry
	for _, k := range order {
		q := newest[k]
		topic := pastTopic(q.Text)
		if q.AnsweredBy != registry.AnsweredByYou || q.Flag == registry.FlagUnclear || barred[q.ID] || (q.TaskID != t.ID && topic == "") ||
			strings.HasPrefix(strings.TrimSpace(q.Answer), askPrefix) || pastNeverOwn(q) != "" || neverWords(pastWords(q)...) != "" {
			continue
		}
		if q.TaskID != t.ID {
			if _, ok := codexNever[q.TaskID]; !ok {
				other, err := e.reg.TaskByID(ctx, q.TaskID)
				if err != nil {
					return nil, nil, err
				}
				codexNever[q.TaskID] = other.CodexNever
			}
			if codexNever[q.TaskID] {
				continue
			}
		}
		if _, ok := asked[q.TaskID]; !ok {
			if asked[q.TaskID], err = e.askedOf(ctx, q.TaskID); err != nil {
				return nil, nil, err
			}
		}
		if asked[q.TaskID][k.text] {
			continue
		}
		labels := make([]string, len(q.Options))
		for i, o := range q.Options {
			labels[i] = execx.Redact(o.Label)
		}
		out = append(out, pastEntry{ID: q.ID, Place: pastPlace(q, t.ID), SameTask: q.TaskID == t.ID, Topic: topic,
			Question: execx.Redact(q.Text), Options: labels, Answer: strings.TrimSpace(execx.Redact(q.Answer)),
			Answered: q.Answered.UTC().Format(time.DateOnly)})
	}
	return out, barred, nil
}

// askedOf are the questions of task id you asked of someone, by
// QuestionKey: those asks.json names, and those whose drafted comment
// (commentFile) is in its directory, which stays after their answer.
func (e *Engine) askedOf(ctx context.Context, id int64) (map[string]bool, error) {
	dir := e.d.Layout.FactoryTaskDir(id)
	out := map[string]bool{}
	asks, err := readAsksIn(dir)
	if err != nil {
		return nil, err
	}
	for k := range asks {
		out[k] = true
	}
	names, err := filepath.Glob(filepath.Join(dir, "jira-comment-*-*.md"))
	if err != nil || len(names) == 0 {
		return out, err
	}
	qs, err := e.reg.Questions(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		rev, idx, ok := commentPlace(filepath.Base(name))
		if !ok {
			continue
		}
		for _, q := range qs {
			if q.Revision == rev && q.Index == idx {
				out[QuestionKey(q.Text)] = true
			}
		}
	}
	return out, nil
}

// commentPlace is the revision and question (from 0) of a drafted
// comment's file name (commentFile).
func commentPlace(name string) (rev, idx int, ok bool) {
	m := commentName.FindStringSubmatch(name)
	if m == nil {
		return 0, 0, false
	}
	rev, _ = strconv.Atoi(m[1])
	n, _ := strconv.Atoi(m[2])
	return rev, n - 1, n > 0
}

// commentName is commentFile's name.
var commentName = regexp.MustCompile(`^jira-comment-([0-9]+)-([0-9]+)\.md$`)

// pastPlace names question q where task id's answerer reads it: "this
// task (revision 1, question 2)" or "task 11 (revision 1, question 2)".
func pastPlace(q registry.Question, id int64) string {
	where := "task " + strconv.FormatInt(q.TaskID, 10)
	if q.TaskID == id {
		where = "this task"
	}
	return fmt.Sprintf("%s (revision %d, question %d)", where, q.Revision, q.Index+1)
}

// pastWords are the words of question q the never-list reads: its text,
// context, example, each option's label and what it means, and its answer.
func pastWords(q registry.Question) []string {
	words := []string{q.Text, q.Context, q.Example, q.Answer}
	for _, o := range q.Options {
		words = append(words, o.Label, o.Means)
	}
	return words
}

// pastNever is why question q of task t never goes to the answerer and is
// never answered from your past answers, "" when it may: one of its own
// classes (pastNeverOwn), a stop's decision (stops) or one of the local
// review's product questions, one asked of someone (asks), or words of the
// never-list (neverWords).
func (e *Engine) pastNever(t registry.Task, q registry.Question, asks map[string]ask, stops stopsRecord) string {
	if why := pastNeverOwn(q); why != "" {
		return why
	}
	if stops.isStopQuestion(q) {
		return "a stop's decision"
	}
	if st, ok := e.stageOf(t, q.RaisedBy); ok && st.Type == config.FactoryStageReview {
		return "a stop's decision"
	}
	if _, ok := asks[QuestionKey(q.Text)]; ok {
		return "asked of someone"
	}
	return neverWords(q.Text, q.Context, q.Example, optionWords(q.Options))
}

// pastNeverOwn is why q is never answered from your past answers by what it
// is, "" when it may be: intake's question, the reproduction question, or
// the factory's own.
func pastNeverOwn(q registry.Question) string {
	switch {
	case isWhichIssue(q), q.RaisedBy == intakeRole:
		return "intake's question"
	case offersReproduction(q.Options):
		return "the reproduction question"
	case q.RaisedBy == factoryAsks:
		return "the factory's own question"
	}
	return ""
}

// optionWords are the labels of options and what each means, as one text.
func optionWords(options []registry.Option) string {
	var b strings.Builder
	for _, o := range options {
		b.WriteString(o.Label + "\n" + o.Means + "\n")
	}
	return b.String()
}

// neverClasses are the never-list's words, each class with its regexp: a
// question that names one is never answered from your past answers, and an
// answer of yours that names one is never cited.
var neverClasses = []struct {
	why string
	re  *regexp.Regexp
}{
	{"credentials or permissions", regexp.MustCompile(`(?i)\b(credentials?|tokens?|log ?ins?|passwords?|passphrases?|secrets?|permissions?|` +
		`api[ _-]?keys?|private[ _-]?keys?|access[ _-]?keys?|ssh[ _-]?keys?|oauth|2fa|mfa)\b`)},
	{"production", regexp.MustCompile(`(?i)\b(production|prod)\b`)},
	{"deploys, merges or releases", regexp.MustCompile(`(?i)\b(deploy\w*|merg(e|es|ed|ing)|releas\w*)\b`)},
	{"migrations or the schema", regexp.MustCompile(`(?i)(\b(migrat\w*|schemas?|tables?|columns?|index(es)?|indices)\b|\bdb/)`)},
	{"deletes", regexp.MustCompile(`(?i)\b(delet\w*|drop\w*|purg\w*|forc(e|ed|es|ing))\b`)},
}

// neverWords is the never-list class the words of texts name ("" for
// none): those questions stay with you, whatever your past answers say.
func neverWords(texts ...string) string {
	for _, c := range neverClasses {
		if slices.ContainsFunc(texts, c.re.MatchString) {
			return c.why
		}
	}
	return ""
}

// pastEnd is where most process phrases must end: at the question's end or
// a mark, or before a word that goes on with the same decision (or, and,
// first, too, instead, before, after, needed, required, for it or this),
// so that the words inside a longer noun ("one PR page", "a flag icon", "a
// separate PR comment") are no phrase.
const pastEnd = `(?:\s*[?.,;:!)]|\s*$|\s+(?:or|and|first|too|instead|before|after|needed|required|for (?:it|this|that|the change|the fix))\b)`

// topicPhrase is a process phrase as pastTopics match it: core, case aside,
// from a word's start; with end, it ends where the decision does (pastEnd).
func topicPhrase(core string, end bool) *regexp.Regexp {
	if end {
		core += pastEnd
	}
	return regexp.MustCompile(`(?i)\b` + core)
}

// pastTopics are the process topics another task's answer may settle, each
// with its phrases, any of which a question's own words must hold. They are
// phrases, never lone words: a product question may name a PR, a toggle or
// a ticket ("Should the toggle on the settings page default to on?", "Does
// the new banner follow the ticket mockup?") without asking how the change
// ships, and a product question is settled only by an answer of its own task.
// A phrase missed leaves the question to you (or to an answer of this task).
var pastTopics = []struct {
	name    string
	phrases []*regexp.Regexp
}{
	{"pr-count", []*regexp.Regexp{
		topicPhrase(`how many (?:prs|pull requests)(?:\s*\?|\s+(?:should|does|do|will|would|must|can)\s+(?:\S+\s+){0,4}?(?:ship|split|go|land|need)\b)`, false),
		topicPhrase(`(?:one|a single|single) (?:pr|pull request) or\b`, false),
		topicPhrase(`(?:ship|ships|go|goes|land|lands|split|splits)\b(?:\s+\S+){0,3}?\s+(?:as|in|into|across) `+
			`(?:one|a single|two|three|several|multiple|stacked|smaller) (?:prs?|pull requests?)`, true),
		topicPhrase(`(?:a |its own )?separate (?:prs?|pull requests?)`, true),
		topicPhrase(`its own (?:pr|pull request)`, true),
		topicPhrase(`stacked (?:prs|pull requests)`, true),
	}},
	{"flag-first", []*regexp.Regexp{ // a flag the change ships behind, never the product's own toggles or flags
		topicPhrase(`(?:behind|under) (?:a|the|its own) (?:feature[ -]?)?flag`, true),
		topicPhrase(`(?:need|needs|get|gets|use|uses|have|has|with) (?:a|its own) feature[ -]?flag`, true),
		topicPhrase(`(?:feature[ -]?)?flag(?:ged)? first`, true),
	}},
	{"adr", []*regexp.Regexp{ // an ADR the change needs or the plan writes, never "the ADR" a report shows
		topicPhrase(`(?:need|needs|write|writes|add|adds|require|requires) (?:an|its own|a new) (?:adr|architecture decision record)`, true),
	}},
	{"ticket-scope", []*regexp.Regexp{ // this ticket or another one for the work: a new, another or the same ticket only with Jira, or a filing or scope verb
		topicPhrase(`(?:a separate|a follow[- ]?up) (?:ticket|jira issue)`, true),
		topicPhrase(`(?:a new|another|its own|the same) jira (?:ticket|issue)`, true),
		topicPhrase(`(?:file|filed|split|move|moved|belong|belongs|go|goes)\b(?:\s+\S+){0,3}?\s+(?:a new|another|the same) (?:ticket|jira issue)`, true),
		topicPhrase(`(?:in|within|part of|out of) this (?:ticket|jira issue)`, true),
		topicPhrase(`this ticket'?s scope\b`, false),
		topicPhrase(`scope of this (?:ticket|jira issue)\b`, false),
	}},
}

// pastTopic is the process topic of a question's text (pr-count,
// flag-first, adr, ticket-scope), "" for a product question: one that
// holds no topic's phrase, or phrases of more than one.
func pastTopic(text string) string {
	topic := ""
	for _, p := range pastTopics {
		if !slices.ContainsFunc(p.phrases, func(re *regexp.Regexp) bool { return re.MatchString(text) }) {
			continue
		}
		if topic != "" {
			return ""
		}
		topic = p.name
	}
	return topic
}

// pastBar is the confidence bar of decision d of question q (open in task
// t's newest revision), against corpus (the answers of yours it was given,
// read again now) and barred (the cites you overrode): the option it
// answers (label) when it passes, else why the question stays with you.
// The decision answers; its option is a label of q's (never your own words
// or an ask); its cite is not barred and is an answer of the corpus, whose
// words its quote is; every other cite it names agrees with it, and so does
// every answer of yours in the corpus to the same question; another task's
// answer cites only the same process topic; and the never-list leaves q,
// the cited answer and the option.
func (e *Engine) pastBar(t registry.Task, q registry.Question, d pastDecision, corpus []pastEntry, barred map[int64]bool, asks map[string]ask,
	stops stopsRecord) (label, why string) {
	if d.Decision != "answer" {
		return "", "the answerer left it to you"
	}
	i := slices.IndexFunc(q.Options, func(o registry.Option) bool { return normLabel(o.Label) == normLabel(d.Option) })
	switch {
	case i < 0:
		return "", "its answer is no option of the question"
	case barred[d.Cite]:
		return "", "it cites an answer you overrode"
	}
	ci := slices.IndexFunc(corpus, func(c pastEntry) bool { return c.ID == d.Cite })
	if ci < 0 {
		return "", "its cite is no answer of yours it was given"
	}
	cite := corpus[ci]
	topic := pastTopic(q.Text)
	switch {
	case strings.TrimSpace(d.Quote) != cite.Answer:
		return "", "its quote is not your answer it cites"
	case !cite.SameTask && (topic == "" || cite.Topic != topic):
		return "", "another task's answer settles only the same process question"
	}
	for _, id := range d.Also {
		j := slices.IndexFunc(corpus, func(c pastEntry) bool { return c.ID == id })
		if j < 0 || normLabel(corpus[j].Answer) != normLabel(cite.Answer) {
			return "", "the answers it cites disagree"
		}
	}
	if slices.ContainsFunc(corpus, func(c pastEntry) bool {
		same := QuestionKey(c.Question) == QuestionKey(cite.Question) || (!cite.SameTask && c.Topic == cite.Topic && !c.SameTask)
		return c.ID != cite.ID && same && normLabel(c.Answer) != normLabel(cite.Answer)
	}) {
		return "", "your past answers to it disagree"
	}
	if never := e.pastNever(t, q, asks, stops); never != "" {
		return "", never
	}
	if never := neverWords(cite.Question, cite.Answer, q.Options[i].Label, q.Options[i].Means); never != "" {
		return "", never
	}
	return q.Options[i].Label, ""
}

// pastFellLines are the screen's line of the answerer's fall back to shadow,
// short and long ("" while [factory] past_answers is not on, or it did not
// fall back): it records what it would answer and answers nothing until at
// most pastMissMost of its last pastLast would have missed.
func (s *screen) pastFellLines() (short, long string) {
	if s.reg == nil || s.cfg.Factory.PastAnswers != config.FactoryPastOn {
		return "", ""
	}
	fb, err := pastFallback(s.ctx, s.reg)
	if err != nil || !fb.fell {
		return "", ""
	}
	return "past answers: shadow", fmt.Sprintf("answers from your past answers: shadow by themselves, you overrode %d of their last %d; "+
		"on again once at most %d of the last %d would have missed", fb.missed, fb.of, pastMissMost, pastLast)
}

// pastSource is where an answer the answerer gave question q came from, as
// the cards say it: "from your answer in task 11 (revision 1, question 2),
// Nov 20" (cite, the cited question; zero: "from your past answers").
func pastSource(q, cite registry.Question) string {
	if cite.ID == 0 {
		return "from your past answers"
	}
	where := "task " + strconv.FormatInt(cite.TaskID, 10)
	if cite.TaskID == q.TaskID {
		where = "this task"
	}
	s := fmt.Sprintf("from your answer in %s (revision %d, question %d)", where, cite.Revision, cite.Index+1)
	if !cite.Answered.IsZero() {
		s += ", " + cite.Answered.Local().Format("Jan 2")
	}
	return s
}

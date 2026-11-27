package factory

// The recommendation of a product question of the local review (the
// operator's word of 2026-11-25: "I don't see recommended answer"). A
// question raised from a finding whose Fix names one change recommends
// "change it" at once (reviewQuestion). Any other shows at once with none,
// and the factory forms one with one short turn of a role that holds the
// task's context and did not write the code under review: the first role of
// the kind's report stage (the planner), else its writer, as the task runs
// it (a Codex role's fallback on a task Codex never works on), through
// codexflag's one check (askOff, taskOff): a role of a kind off the task or
// a PR it is tied to starts no turn, and the card says "no recommendation:
// <role> is off for this task (<why>)"; one that goes off while its turn
// runs (a Codex refusal of the turn marks the task as a stage agent's
// does) ends the turn so, and the runtime's Ask checks last. The turn runs
// beside the task's liaison (Runtime.Ask), in the task's folder, never the
// copy: the stop keeps the task's copy, and no copy is claimed for it. One
// turn takes every question of the task that has none (recommend-
// questions.json), at most recommendBound, with no retry; the role writes
// recommendations.json, and each recommendation it gives an open question
// becomes that question's (registry.RecommendQuestion): an answer you gave
// before it stands. recommend.json keeps each turn (its questions, its
// role, when it began and ended, and what came of it), so a question gets
// one turn over the task's life, a restart asks nothing twice, and the
// card says "recommendation: forming (<role>, up to 10 minutes)" while it
// runs and, after the bound with none, "no recommendation: <role> gave none
// within 10 minutes". A question the role answered with no option keeps the
// role's own reason (Gave): the turn's words show only on a question it did
// not answer (the bound, a failure, a role off the task).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/textx"
)

// RecommendPrompt is the prompt of the turn that forms the recommendations
// of the local review's product questions.
const RecommendPrompt = "factory-recommend.md"

// The files of a recommendation turn, in the task's directory: its record,
// the questions it gets and the recommendations it writes.
const (
	recommendFile    = "recommend.json"
	recommendInFile  = "recommend-questions.json"
	recommendOutFile = "recommendations.json"
)

// recommendBound bounds a recommendation turn: past it the questions show
// that the role gave none. recommendBoundWords are its words on the card.
const (
	recommendBound      = 10 * time.Minute
	recommendBoundWords = "10 minutes"
)

// The outcomes of a recommendation turn: recommendOff is a turn whose role
// is off the task's work (askOff, turnOff: codexflag's check).
const (
	recommendFormed = "formed"
	recommendNone   = "none"
	recommendFailed = "failed"
	recommendOff    = "off"
)

// recommendTurn is a recommendation turn as recommend.json keeps it: the
// questions it got (their QuestionKey), the role as it ran, when it began
// and ended, what came of it and why, the questions the role answered
// (Gave: an option with its why, or none with its own reason, which the
// question keeps: registry.RecommendQuestion), and whether its session was
// parked.
type recommendTurn struct {
	Keys    []string  `json:"keys"`
	Role    string    `json:"role,omitempty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
	Outcome string    `json:"outcome,omitempty"`
	Why     string    `json:"why,omitempty"`
	Gave    []string  `json:"gave,omitempty"`
	Parked  bool      `json:"parked,omitempty"`
}

// gave reports whether the role of turn answered the question of key: its
// recommendation, or its reason to give none, is the question's own (the
// card shows the question's why, never the turn's count).
func (t recommendTurn) gave(key string) bool { return slices.Contains(t.Gave, key) }

// recommendInput is a question as recommend-questions.json hands it to the
// role.
type recommendInput struct {
	Question string            `json:"question"`
	Context  string            `json:"context"`
	Options  []registry.Option `json:"options"`
}

// recommendation is one of recommendations.json: the question's text, the
// label of the option recommended ("" for none) and why.
type recommendation struct {
	Question string `json:"question"`
	Option   string `json:"option"`
	Why      string `json:"why"`
}

// readRecommends reads recommend.json in task directory dir; none is no turn.
func readRecommends(dir string) ([]recommendTurn, error) {
	b, err := os.ReadFile(filepath.Join(dir, recommendFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var turns []recommendTurn
	if err := json.Unmarshal(b, &turns); err != nil {
		return nil, fmt.Errorf("%s: %w", recommendFile, err)
	}
	return turns, nil
}

// recommendTurnOf is the newest turn of turns that got the question of key.
func recommendTurnOf(turns []recommendTurn, key string) (recommendTurn, bool) {
	for _, t := range slices.Backward(turns) {
		if slices.Contains(t.Keys, key) {
			return t, true
		}
	}
	return recommendTurn{}, false
}

// recommender is the role that forms task t's recommendations: the first
// factory role of its kind's report stage (the planner), else of its
// writer's stage; false for none.
func (e *Engine) recommender(t registry.Task) (config.Role, bool) {
	for _, roles := range [][]string{e.reportRoles(t), e.writerRoles(t)} {
		for _, name := range roles {
			if r, ok := e.cfg.FactoryRole(name); ok {
				return r, true
			}
		}
	}
	return config.Role{}, false
}

// askOff is the role that runs for role on task t's recommendation turn
// (Runtime.RunsAs: a Codex role's codex_fallback on a task Codex never works
// on) and, through codexflag's one check (taskOff: the task's mark, and
// magnum's flag, the factory's mark and other tasks' marks of each PR the
// task is tied to), why it does not start, "<role> is off for this task
// (<why>)" (a Codex role with no fallback there too), or what it waits for
// (hold: whether a PR is flagged cannot be read, for a Codex role).
func (e *Engine) askOff(ctx context.Context, t registry.Task, role config.Role) (runAs config.Role, off, hold string) {
	runAs, err := e.d.Runtime.RunsAs(t, role)
	if err != nil {
		why := "it runs on Codex, which never works on " + TaskKey(t) + " again, and [factory] codex_fallback names no role for it"
		return role, (&offForTask{role: role.Name, why: why}).Error(), ""
	}
	why, hold := e.taskOff(ctx, t, runAs)
	if why != "" {
		return runAs, (&offForTask{role: runAs.Name, why: why}).Error(), ""
	}
	return runAs, "", hold
}

// turnOff is why the role of turn, a recommendation turn of task t in
// flight, went off the task's work since it began (taskOff: the task
// marked never for Codex, its own refusal among the causes, or a PR of it
// flagged), "" while it may work: the turn ends at once, its session
// parked, rather than waiting for its bound.
func (e *Engine) turnOff(ctx context.Context, t registry.Task, turn recommendTurn) string {
	role, ok := e.cfg.FactoryRole(turn.Role)
	if !ok {
		return ""
	}
	if why, _ := e.taskOff(ctx, t, role); why != "" {
		return (&offForTask{role: turn.Role, why: why}).Error()
	}
	return ""
}

// recommendHeld says, once while it lasts, that task t's recommendation
// turn waits for hold (askOff): it begins none this tick, and a later tick
// asks again.
func (e *Engine) recommendHeld(ctx context.Context, t registry.Task, hold string) {
	if key := recommendHeldKey(t.ID); !e.codexAsks[key] {
		e.codexAsks[key] = true
		e.event(ctx, t.ID, "questions", registry.PhaseInfo, "the recommendation of the local review's product questions waits: "+hold)
	}
}

// recommendHeldKey is recommendHeld's mark of task id among codexAsks.
func recommendHeldKey(id int64) string { return "recommend:" + strconv.FormatInt(id, 10) }

// askFailWhy is why a recommendation turn whose ask failed gave none, on
// the card: the role off the task's work (the runtime's last check:
// askMay) in its own words, else "<role> could not start: <error>".
func askFailWhy(role string, err error) string {
	if off, ok := errors.AsType[*offForTask](err); ok {
		return off.Error()
	}
	return role + " could not start: " + textx.Clip(textx.FirstLine(scrub.Text(err.Error())), 200)
}

// formRecommendations is the tick's pass over tasks: a recommendation turn
// in flight is settled, and a task whose product questions of the local
// review have none and got no turn yet begins one. A drain begins none.
func (e *Engine) formRecommendations(ctx context.Context, tasks []registry.Task) {
	if e.d.Runtime == nil {
		return
	}
	for _, t := range tasks {
		if t.QuestionRev == 0 || t.State == registry.TaskDone || t.State == registry.TaskStopped {
			continue
		}
		if err := e.formRecommendation(ctx, t); err != nil {
			e.log.Warn("a recommendation of the local review's product questions", "task", t.ID, "err", err)
		}
	}
}

// formRecommendation is formRecommendations for task t.
func (e *Engine) formRecommendation(ctx context.Context, t registry.Task) error {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	turns, err := readRecommends(dir)
	if err != nil {
		return err
	}
	if n := len(turns); n > 0 && (turns[n-1].Ended.IsZero() || !turns[n-1].Parked) {
		return e.settleRecommend(ctx, t, dir, turns)
	}
	want, err := e.unrecommended(ctx, t, turns)
	if err != nil || len(want) == 0 || e.drainsHeld() {
		return err
	}
	return e.beginRecommend(ctx, t, dir, turns, want)
}

// unrecommended are task t's open questions of its newest revision that a
// review stage raised (the local review's), with no recommendation, that
// no turn of turns got.
func (e *Engine) unrecommended(ctx context.Context, t registry.Task, turns []recommendTurn) ([]registry.Question, error) {
	open, err := openQuestionsOf(ctx, e.reg, t)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(open, func(q registry.Question) bool {
		st, ok := e.stageOf(t, q.RaisedBy)
		_, asked := recommendTurnOf(turns, QuestionKey(q.Text))
		return !ok || st.Type != config.FactoryStageReview || q.Recommended >= 0 || asked
	}), nil
}

// beginRecommend begins the recommendation turn of questions qs of task t
// (task directory dir, its turns so far): the turn is recorded first, with
// the role as the task runs it, then the role is asked off the loop
// (Runtime.Ask takes up to minutes). A kind without the role, or a prompt
// that does not render, records a turn that ended with none and why.
func (e *Engine) beginRecommend(ctx context.Context, t registry.Task, dir string, turns []recommendTurn, qs []registry.Question) error {
	turn := recommendTurn{Started: e.now()}
	in := make([]recommendInput, 0, len(qs))
	for _, q := range qs {
		turn.Keys = append(turn.Keys, QuestionKey(q.Text))
		in = append(in, recommendInput{Question: q.Text, Context: q.Context, Options: q.Options})
	}
	role, ok := e.recommender(t)
	var runAs config.Role
	var prompt string
	err := errors.New("the " + t.Kind + " kind has no planner or writer role")
	if ok {
		var off, hold string
		switch runAs, off, hold = e.askOff(ctx, t, role); {
		case hold != "":
			e.recommendHeld(ctx, t, hold)
			return nil
		case off != "": // codexflag's check: no turn, and the card says why
			turn.Role, turn.Ended, turn.Outcome, turn.Why, turn.Parked = runAs.Name, turn.Started, recommendOff, off, true
			e.event(ctx, t.ID, "questions", registry.PhaseInfo, "the recommendation of the local review's product questions: "+off)
			return writeJSON(filepath.Join(dir, recommendFile), append(turns, turn))
		}
		delete(e.codexAsks, recommendHeldKey(t.ID))
		turn.Role = runAs.Name
		prompt, err = e.renderRole(ctx, t, config.FactoryStage{Prompt: RecommendPrompt}, role, runAs, e.copyOfTask(t))
	}
	if err == nil {
		err = writeJSON(filepath.Join(dir, recommendInFile), in)
	}
	if err == nil {
		err = os.Remove(filepath.Join(dir, recommendOutFile)) // an earlier turn's, which is not this one's
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err != nil {
		turn.Ended, turn.Outcome, turn.Why, turn.Parked = turn.Started, recommendFailed, textx.Clip(textx.FirstLine(scrub.Text(err.Error())), 200), true
		return writeJSON(filepath.Join(dir, recommendFile), append(turns, turn))
	}
	if err := writeJSON(filepath.Join(dir, recommendFile), append(turns, turn)); err != nil {
		return err
	}
	if !e.beginTalk(t.ID) { // a talk runs: the turn begins once it ended (settleRecommend asks again)
		return nil
	}
	e.ask(t, role, runAs, prompt, recommendWhat(t))
	e.event(ctx, t.ID, "questions", registry.PhaseInfo, fmt.Sprintf("the local review's %s: %s forms the recommendation, up to %s",
		plural(len(qs), "product question"), runAs.Name, recommendBoundWords))
	return nil
}

// ask asks role (run as runAs) for task t with prompt, off the loop, as a
// talk runs, for what (the work's words: "the recommendations of ..."); its
// failure is kept for the next settle. The caller holds the task's talk
// mark (beginTalk), which the ask's end drops.
func (e *Engine) ask(t registry.Task, role, runAs config.Role, prompt, what string) {
	e.talkMu.Lock()
	if e.asking == nil {
		e.asking = map[int64]bool{}
	}
	e.asking[t.ID] = true
	e.talkMu.Unlock()
	endWork := e.beginWork(WorkTalk, t.ID, "ask "+runAs.Name+" for "+what)
	e.bg.Go(func() {
		defer endWork()
		defer e.endTalk(t.ID)
		_, err := e.d.Runtime.Ask(e.bgCtx, t, role, prompt)
		e.talkMu.Lock()
		defer e.talkMu.Unlock()
		delete(e.asking, t.ID)
		if err != nil && e.bgCtx.Err() == nil {
			if e.askFails == nil {
				e.askFails = map[int64]error{}
			}
			e.askFails[t.ID] = err
		}
	})
}

// recommendWhat is what a recommendation turn of task t asks for, as the
// work in flight names it.
func recommendWhat(t registry.Task) string {
	return "the recommendations of " + TaskKey(t) + "'s product questions"
}

// askState is whether task t's Ask still runs, and the error of one that
// failed (taken: it is said once).
func (e *Engine) askState(id int64) (running bool, failed error) {
	e.talkMu.Lock()
	defer e.talkMu.Unlock()
	failed = e.askFails[id]
	delete(e.askFails, id)
	return e.asking[id], failed
}

// settleRecommend settles task t's newest recommendation turn (the last of
// turns, in task directory dir): a recommendations.json written since it
// began gives its questions their recommendations (applyRecommendations),
// a failed ask, a role that went off the task's work since it began (a
// Codex refusal of the turn among the causes: turnOff) or the bound past
// ends it with none, and an ended turn's
// session is parked once its ask no longer runs and you are not in its pane
// (EndAsk): until then the turn stays the newest, unparked, and no later
// turn begins on a live session whose prompt went out. A turn recorded
// while a talk ran is asked now.
func (e *Engine) settleRecommend(ctx context.Context, t registry.Task, dir string, turns []recommendTurn) error {
	turn := &turns[len(turns)-1]
	running, failed := e.askState(t.ID)
	now := e.now()
	if turn.Ended.IsZero() {
		recs, ok := readRecommendations(dir, turn.Started)
		off := ""
		if failed == nil && !ok {
			off = e.turnOff(ctx, t, *turn)
		}
		switch {
		case failed != nil:
			turn.Outcome, turn.Why = recommendFailed, askFailWhy(turn.Role, failed)
			if _, off := errors.AsType[*offForTask](failed); off {
				turn.Outcome = recommendOff
			}
		case off != "":
			turn.Outcome, turn.Why = recommendOff, off
		case ok:
			n, gave, err := e.applyRecommendations(ctx, t, *turn, recs)
			if err != nil {
				return err
			}
			turn.Gave = gave
			turn.Outcome, turn.Why = recommendFormed, fmt.Sprintf("%s recommended an answer to %d of %d", turn.Role, n, len(turn.Keys))
			if n == 0 {
				turn.Outcome = recommendNone
			}
		case now.Before(turn.Started.Add(recommendBound)):
			return e.askIfDue(ctx, t, *turn, running)
		default:
			turn.Outcome, turn.Why = recommendNone, fmt.Sprintf("%s gave none within %s", turn.Role, recommendBoundWords)
		}
		turn.Ended = now
		e.event(ctx, t.ID, "questions", registry.PhaseInfo, "the recommendation of the local review's product questions: "+turn.Why)
	}
	if !running && turn.Role != "" {
		switch err := e.d.Runtime.EndAsk(ctx, t, turn.Role); {
		case errors.Is(err, agents.ErrHumanActive): // you are in its pane: parked once you left, and no turn begins before
		case err != nil:
			e.log.Warn("park the role a recommendation asked", "task", t.ID, "role", turn.Role, "err", err)
		default:
			turn.Parked = true
		}
	} else if turn.Role == "" {
		turn.Parked = true
	}
	return writeJSON(filepath.Join(dir, recommendFile), turns)
}

// askIfDue asks for turn now when its ask never began (a talk ran when it
// was recorded, or a restart came between the record and the ask): no ask
// runs and the turn has no session yet. A turn whose ask ran is left to
// its bound: there is no retry.
func (e *Engine) askIfDue(ctx context.Context, t registry.Task, turn recommendTurn, running bool) error {
	if running || e.drainsHeld() || !e.beginTalk(t.ID) {
		return nil
	}
	role, ok := e.recommender(t)
	if !ok {
		e.endTalk(t.ID)
		return nil
	}
	runAs, err := e.d.Runtime.RunsAs(t, role)
	if err != nil || runAs.Name != turn.Role || e.asked(ctx, t, turn) {
		e.endTalk(t.ID)
		return err
	}
	prompt, err := e.renderRole(ctx, t, config.FactoryStage{Prompt: RecommendPrompt}, role, runAs, e.copyOfTask(t))
	if err != nil {
		e.endTalk(t.ID)
		return err
	}
	e.ask(t, role, runAs, prompt, recommendWhat(t))
	return nil
}

// asked reports whether turn's ask began: its begin event is written once
// the ask is on its way.
func (e *Engine) asked(ctx context.Context, t registry.Task, turn recommendTurn) bool {
	evs, err := e.reg.Events(ctx, t.ID, 200)
	return err != nil || slices.ContainsFunc(evs, func(ev registry.Event) bool {
		return ev.Kind == "questions" && !ev.At.Before(turn.Started.Truncate(time.Second)) && strings.Contains(ev.Text, " forms the recommendation, up to ")
	})
}

// readRecommendations reads recommendations.json in dir when it was
// written at or after since; ok is false while it is not there, older, or
// does not parse (the role may be writing it).
func readRecommendations(dir string, since time.Time) ([]recommendation, bool) {
	path := filepath.Join(dir, recommendOutFile)
	fi, err := os.Stat(path)
	if err != nil || fi.ModTime().Before(since.Truncate(time.Second)) {
		return nil, false
	}
	b, err := os.ReadFile(path)
	var recs []recommendation
	if err != nil || json.Unmarshal(b, &recs) != nil {
		return nil, false
	}
	return recs, true
}

// applyRecommendations gives the open questions of task t's newest
// revision that turn got the recommendations of recs: by the question's
// text, the option of the label given (or none, with the reason, when the
// role gave no option), each why on one line. A question answered since,
// or one whose label matches no option, keeps what it has. n counts the
// questions that got an option, and gave are the keys of those that took
// the role's answer, an option or its reason for none.
func (e *Engine) applyRecommendations(ctx context.Context, t registry.Task, turn recommendTurn, recs []recommendation) (n int, gave []string, err error) {
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return 0, nil, err
	}
	open, err := openQuestionsOf(ctx, e.reg, cur)
	if err != nil {
		return 0, nil, err
	}
	for _, r := range recs {
		k := QuestionKey(r.Question)
		i := slices.IndexFunc(open, func(q registry.Question) bool { return QuestionKey(q.Text) == k })
		why := textx.Clip(strings.Join(strings.Fields(r.Why), " "), 300)
		if i < 0 || !slices.Contains(turn.Keys, k) || why == "" {
			continue
		}
		q := open[i]
		option := slices.IndexFunc(q.Options, func(o registry.Option) bool { return normLabel(o.Label) == normLabel(r.Option) })
		if option < 0 && strings.TrimSpace(r.Option) != "" {
			continue // a label of no option: no recommendation to stand by
		}
		ok, err := e.reg.RecommendQuestion(ctx, q.ID, option, why)
		if err != nil {
			return n, gave, err
		}
		if ok {
			gave = append(gave, k)
		}
		if ok && option >= 0 {
			n++
		}
	}
	return n, gave, nil
}

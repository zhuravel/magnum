package factory

// The recommendation of a product question of the local review (the
// operator's word of 2026-11-25: "I don't see recommended answer"). A
// question raised from a finding whose Fix names one change recommends
// "change it" at once (reviewQuestion). Any other shows at once with none,
// and the factory forms one with one short turn of a role that holds the
// task's context and did not write the code under review: the first role of
// the kind's report stage (the planner), else its writer, as the task runs
// it (a Codex role's fallback on a task Codex never works on). The turn runs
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
// within 10 minutes".

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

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

// The outcomes of a recommendation turn.
const (
	recommendFormed = "formed"
	recommendNone   = "none"
	recommendFailed = "failed"
)

// recommendTurn is a recommendation turn as recommend.json keeps it: the
// questions it got (their QuestionKey), the role as it ran, when it began
// and ended, what came of it and why, and whether its session was parked.
type recommendTurn struct {
	Keys    []string  `json:"keys"`
	Role    string    `json:"role,omitempty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
	Outcome string    `json:"outcome,omitempty"`
	Why     string    `json:"why,omitempty"`
	Parked  bool      `json:"parked,omitempty"`
}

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
		if runAs, err = e.d.Runtime.RunsAs(t, role); err == nil {
			turn.Role = runAs.Name
			prompt, err = e.renderRole(ctx, t, config.FactoryStage{Prompt: RecommendPrompt}, role, runAs, e.copyOfTask(t))
		}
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
	e.ask(t, role, runAs, prompt)
	e.event(ctx, t.ID, "questions", registry.PhaseInfo, fmt.Sprintf("the local review's %s: %s forms the recommendation, up to %s",
		plural(len(qs), "product question"), runAs.Name, recommendBoundWords))
	return nil
}

// ask asks role (run as runAs) for task t with prompt, off the loop, as a
// talk runs; its failure is kept for the next settle. The caller holds the
// task's talk mark (beginTalk), which the ask's end drops.
func (e *Engine) ask(t registry.Task, role, runAs config.Role, prompt string) {
	e.talkMu.Lock()
	if e.asking == nil {
		e.asking = map[int64]bool{}
	}
	e.asking[t.ID] = true
	e.talkMu.Unlock()
	endWork := e.beginWork(WorkTalk, t.ID, "ask "+runAs.Name+" for the recommendations of "+TaskKey(t)+"'s product questions")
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
// a failed ask or the bound past ends it with none, and an ended turn's
// session is parked once its ask no longer runs (EndAsk). A turn recorded
// while a talk ran is asked now.
func (e *Engine) settleRecommend(ctx context.Context, t registry.Task, dir string, turns []recommendTurn) error {
	turn := &turns[len(turns)-1]
	running, failed := e.askState(t.ID)
	now := e.now()
	if turn.Ended.IsZero() {
		recs, ok := readRecommendations(dir, turn.Started)
		switch {
		case failed != nil:
			turn.Outcome, turn.Why = recommendFailed, turn.Role+" could not start: "+textx.Clip(textx.FirstLine(scrub.Text(failed.Error())), 200)
		case ok:
			n, err := e.applyRecommendations(ctx, t, *turn, recs)
			if err != nil {
				return err
			}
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
		if err := e.d.Runtime.EndAsk(ctx, t, turn.Role); err != nil {
			e.log.Warn("park the role a recommendation asked", "task", t.ID, "role", turn.Role, "err", err)
		} else {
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
	e.ask(t, role, runAs, prompt)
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
// questions that got an option.
func (e *Engine) applyRecommendations(ctx context.Context, t registry.Task, turn recommendTurn, recs []recommendation) (n int, err error) {
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return 0, err
	}
	open, err := openQuestionsOf(ctx, e.reg, cur)
	if err != nil {
		return 0, err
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
			return n, err
		}
		if ok && option >= 0 {
			n++
		}
	}
	return n, nil
}

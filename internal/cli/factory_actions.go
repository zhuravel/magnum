package cli

// The factory screen's actions (tui.FactoryActions): each key that changes
// something is a request to the factory daemon through its requests table,
// as the factory's commands send them, with the screen as its surface. The
// adapter queues the request, wakes the daemon (factoryKick) and waits for
// its answer (waitFactoryRequest); the daemon's handler records your input,
// once, so the adapter records none. Stepping into a pane, the time you saw
// home and the terminal's focus carry no words and no decision: they record
// no input. The screen asks y/N before each action but a rating, which is
// undoable; the adapter confirms nothing itself. f, F, K, P, E, o, r, R, z, M and U on a row with a PR
// (your own PR's, or a task's) run the board's own code (screenActions):
// f, F, K, P and c are the fix actions, which go to whoever fixes the PR
// (fix_route.go: the factory daemon's fix, fix_off and fix_on, fix_stop,
// merge_parent and fix_ci for a PR the factory fixes, magnum's fix and
// abort requests for every other); E, r, R, z, M and U are magnum's
// staging deploy, review, snooze, mute and unmute requests, and o magnum's
// open, whoever fixes the PR.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/tui"
)

// screenSurface is where the screen's requests come from, for the record of
// your input.
const screenSurface = "screen"

// factoryFocusWait bounds the wait for the daemon's answer to a focus
// report: best effort, it never holds the screen.
const factoryFocusWait = 2 * time.Second

// factoryActions are the factory screen's actions over the screen's source
// (its registries, the ready cards of its last frame). focusPane and
// revealSession are herdr's agent focus on the factory's session and the
// terminal on that session brought to the front; off herdr showPane shows a
// pane of the factory's through their backend (daemonSys.showPane on
// Config.FactoryPanes) in their place. Tests replace them.
type factoryActions struct {
	c             *Context
	src           *factoryScreenSource
	pid           int
	focusPane     func(ctx context.Context, target string) error
	revealSession func(ctx context.Context) (string, error)
	showPane      func(ctx context.Context, pane string) (app.Shown, error)
	// hinted is set once Open or Talk said a backend's hint
	// (app.Shown.Hint): the screen says it once while it runs (hintOnce;
	// its action bar runs one action at a time).
	hinted bool
	// board runs f, F, K, P, c, E, o, r, R, z, M and U on a row with a PR:
	// the PR board's actions, which route the fix actions by owner.
	board *screenActions
}

var _ tui.FactoryActions = (*factoryActions)(nil)

// newFactoryActions are the actions of the factory screen of c over src:
// herdr is the factory's own session ([factory] herdr_session, its socket),
// and the reveal brings the configured terminal on that session to the
// front; board, the PR board's actions, runs the keys on your own PRs.
// Each looks where the factory's agents run at that moment
// (factoryPanesNow): the recorded place while a move of them waits.
func newFactoryActions(c *Context, src *factoryScreenSource, board *screenActions) *factoryActions {
	a := &factoryActions{c: c, src: src, pid: os.Getpid(), board: board}
	a.focusPane = func(ctx context.Context, target string) error {
		return daemonSys.focusAgent(ctx, factoryHerdrNow(ctx, c.Config, c.Layout).Socket, target)
	}
	a.revealSession = func(ctx context.Context) (string, error) {
		out, err := reveal.Reveal(ctx, daemonSys.runner(false, nil), c.Config.Terminal, os.Getenv("HERDR_BIN_PATH"),
			reveal.Options{Session: factoryHerdrNow(ctx, c.Config, c.Layout).Name})
		return out.String(), err
	}
	a.showPane = func(ctx context.Context, pane string) (app.Shown, error) {
		return daemonSys.showPane(ctx, c.Config, factoryPanesNow(ctx, c.Config, c.Layout), pane)
	}
	return a
}

// factoryOffHerdr is where the factory's agents run when that is not herdr
// (factoryPanesNow), for Open and Talk to show a pane through their
// backend; ok is false on herdr.
func (a *factoryActions) factoryOffHerdr(ctx context.Context) (terminal.Endpoint, bool) {
	fb := factoryPanesNow(ctx, a.c.Config, a.c.Layout)
	return fb, offHerdr(fb)
}

// Start starts a task from the new task's text in repo (StartPayload).
func (a *factoryActions) Start(ctx context.Context, text, kind, repo string, wordsOnly bool) (tui.ActionResult, error) {
	return a.send(ctx, factory.ReqStart, factory.StartPayload{Text: text, Kind: kind, Repo: repo, WordsOnly: wordsOnly, Surface: screenSurface})
}

// Preview is the daemon's new-task form of text in repo (PreviewPayload).
func (a *factoryActions) Preview(ctx context.Context, text, repo string) (tui.NewTaskForm, error) {
	var f tui.NewTaskForm
	q, _, err := a.request(ctx, factory.ReqPreview, factory.PreviewPayload{Text: text, Repo: repo}, factoryStartWait)
	if err != nil {
		return f, err
	}
	switch q.State {
	case registry.RequestDone:
		if err := json.Unmarshal([]byte(q.Result), &f); err != nil {
			return f, fmt.Errorf("the factory daemon's preview: %w", err)
		}
		return f, nil
	case registry.RequestFailed:
		return f, errors.New(q.Result)
	}
	return f, errors.New("the factory daemon has not read the text yet")
}

// Answer sends a batch of answers to the questions of revision rev,
// indexes from 0 as the screen sends them (AnswerPayload). A batch refused
// because the questions changed comes back as tui.QuestionsChangedError.
func (a *factoryActions) Answer(ctx context.Context, taskID int64, rev int, answers, needless map[int]string) (tui.ActionResult, error) {
	q, running, err := a.request(ctx, factory.ReqAnswer, factory.AnswerPayload{TaskID: taskID, Revision: rev, Answers: answers,
		Needless: needless, Surface: screenSurface}, factoryStartWait)
	if err != nil {
		return tui.ActionResult{}, err
	}
	if q.State == registry.RequestFailed {
		return tui.ActionResult{Refused: true}, a.answerRefused(ctx, taskID, rev, q.Result)
	}
	return outcome(q, running)
}

// answerRefused is the error of a batch for revision rev of task id that
// the daemon refused with result: the questions changed when the task's
// newest revision is another one (when it was asked, and why in the
// registry's words: the agent that asked the new questions), else the
// daemon's words. Nothing parses the daemon's prose.
func (a *factoryActions) answerRefused(ctx context.Context, id int64, rev int, result string) error {
	reg, err := a.src.registryFor(false)
	if err != nil || reg == nil {
		return errors.New(result)
	}
	t, err := reg.TaskByID(ctx, id)
	if err != nil || t.QuestionRev == rev {
		return errors.New(result)
	}
	qs, err := reg.Questions(ctx, id)
	if err != nil {
		return errors.New(result)
	}
	changed := &tui.QuestionsChangedError{At: t.Updated, Why: "Newer evidence changed the questions."}
	before := map[string]bool{}
	for _, q := range qs {
		if q.Revision < t.QuestionRev {
			before[factory.QuestionKey(q.Text)] = true
		}
	}
	asker, n := "", 0
	for _, q := range qs {
		if q.Revision != t.QuestionRev {
			continue
		}
		if !q.Asked.IsZero() {
			changed.At = q.Asked
		}
		if !before[factory.QuestionKey(q.Text)] {
			n++
			asker = cmp.Or(asker, q.RaisedBy)
		}
	}
	if n > 0 {
		changed.Why = fmt.Sprintf("The agent %s asked %s.", a.doing(asker), plural(n, "new question"))
	}
	return changed
}

// doing is what role name's agent does ("finding the cause"), or its name;
// of a question two roles raised ("fx-judge, fx-points"), the first's.
func (a *factoryActions) doing(name string) string {
	name, _, _ = strings.Cut(name, ", ")
	i := slices.IndexFunc(a.c.Config.Factory.Roles, func(r config.Role) bool { return r.Name == name })
	if i < 0 {
		return name
	}
	return cmp.Or(a.c.Config.Factory.Roles[i].Doing, name)
}

// Decide decides on the ready card, bound to what it showed (DecidePayload).
func (a *factoryActions) Decide(ctx context.Context, taskID int64, choice, reason, note string, b tui.ReadyBinding) (tui.ActionResult, error) {
	return a.send(ctx, factory.ReqDecide, factory.DecidePayload{TaskID: taskID, Choice: choice, Reason: reason, Note: note,
		HeadSHA: b.HeadSHA, ReportHash: b.ReportHash, DiffHash: b.DiffHash, Shown: b.Shown, DiffOpened: b.DiffOpened,
		DiffDwell: b.DiffDwell, Surface: screenSurface, Recommended: b.Recommended})
}

// Stop drops a task: its agents stop, its copy is freed, its branch kept.
func (a *factoryActions) Stop(ctx context.Context, taskID int64) (tui.ActionResult, error) {
	return a.send(ctx, factory.ReqStop, factory.StopPayload{TaskID: taskID, Surface: screenSurface})
}

// Retry lets a task that waits on you go on at its stage.
func (a *factoryActions) Retry(ctx context.Context, taskID int64) (tui.ActionResult, error) {
	return a.send(ctx, factory.ReqRetry, factory.RetryPayload{TaskID: taskID, Surface: screenSurface})
}

// AcceptQA lets a task that waits on you go on at its stage with what QA's
// newest run left you at its head accepted by you (the writer's declines,
// its fixes or declines the run did not walk again, the states it could not
// reach), as `magnum factory retry --accept-qa`. head is the run's head the
// y/N named, which the daemon checks.
func (a *factoryActions) AcceptQA(ctx context.Context, taskID int64, head string) (tui.ActionResult, error) {
	return a.send(ctx, factory.ReqRetry, factory.RetryPayload{TaskID: taskID, Surface: screenSurface, AcceptQA: true, Head: head})
}

// AcceptDeclined accepts every finding the writer declined in the loop a
// task's local review's stop at the round limit or by your end ended, at
// the head its round reviewed, as `magnum factory retry --accept-declined`:
// the stop decides again, and a safe one lets the task go on to its ready
// card. head is the stop's head the y/N named, which the daemon checks.
func (a *factoryActions) AcceptDeclined(ctx context.Context, taskID int64, head string) (tui.ActionResult, error) {
	return a.send(ctx, factory.ReqRetry, factory.RetryPayload{TaskID: taskID, Surface: screenSurface, AcceptDeclined: true, Head: head})
}

// FinishReview ends a task's local review now, as `magnum factory
// finish-review`: the screen asked its y/N first.
func (a *factoryActions) FinishReview(ctx context.Context, taskID int64) (tui.ActionResult, error) {
	return a.send(ctx, factory.ReqFinishReview, factory.FinishReviewPayload{TaskID: taskID, Surface: screenSurface})
}

// Stack stacks a task on another (on), or with off undoes its stack, as
// `magnum factory stack`: the screen asked its y/N first. A factory daemon
// of an older build refuses the request as unknown: that becomes the
// sentence that says how to start the daemon on this build.
func (a *factoryActions) Stack(ctx context.Context, taskID, on int64, off bool) (tui.ActionResult, error) {
	res, err := a.send(ctx, factory.ReqStack, factory.StackPayload{TaskID: taskID, On: on, Off: off, Surface: screenSurface})
	if err != nil && strings.Contains(err.Error(), "unknown request kind") {
		return res, errors.New("this factory daemon predates stacks: `magnum factory install --drain` starts it on this build")
	}
	return res, err
}

// Rate rates a published or a done task + (value 1) or − (-1) with the key of
// a reason ("" for none), as the task card's + and − do; diffOpened is that
// the screen showed you the task's diff first (RatePayload). The screen asks
// no y/N for it: a rating is undoable, as rating again stores a new one.
// A factory daemon of an older build refuses the request as unknown: that
// becomes the sentence that says how to start the daemon on this build.
func (a *factoryActions) Rate(ctx context.Context, taskID int64, value int, reason string, diffOpened bool) (tui.ActionResult, error) {
	res, err := a.send(ctx, factory.ReqRate, factory.RatePayload{TaskID: taskID, Value: value, Reason: reason, DiffOpened: diffOpened, Surface: screenSurface})
	if err != nil && strings.Contains(err.Error(), "unknown request kind") {
		return res, errors.New("this factory daemon predates ratings: `magnum factory install --drain` starts it on this build")
	}
	return res, err
}

// Open steps into the task's pane: herdr focuses its agent on the
// factory's session (the one that waits on you, else the one at work, else
// the newest live one), and the terminal on that session comes to the
// front. Off herdr the pane is shown through the factory's backend
// (showPane), and the result says where it is.
func (a *factoryActions) Open(ctx context.Context, taskID int64) (tui.ActionResult, error) {
	st, err := a.src.agentsStore()
	switch {
	case err != nil:
		return tui.ActionResult{}, fmt.Errorf("the factory's agents cannot be read: %w", err)
	case st == nil:
		return tui.ActionResult{}, errors.New("the task has no pane open: no agent of the factory ran yet")
	}
	ss, err := runtime.TaskSessions(ctx, st, taskID)
	if err != nil {
		return tui.ActionResult{}, err
	}
	s, ok := paneToOpen(ss)
	target := cmp.Or(store.Deref(s.AgentName), store.Deref(s.HerdrPaneID))
	if !ok || target == "" {
		return tui.ActionResult{}, errors.New("the task has no pane open")
	}
	doing := a.doing(s.Role)
	if fb, off := a.factoryOffHerdr(ctx); off {
		pane := store.Deref(s.HerdrPaneID)
		if pane == "" {
			return tui.ActionResult{}, fmt.Errorf("the pane of the agent %s is not recorded (the factory's panes are in %s)", doing, fb.Where())
		}
		shown, err := a.showPane(ctx, pane)
		if err != nil {
			return tui.ActionResult{}, fmt.Errorf("find the pane of the agent %s in %s: %w", doing, fb.Where(), err)
		}
		return tui.ActionResult{Text: withHint(steppedInto("the agent "+doing, shown), hintOnce(&a.hinted, shown))}, nil
	}
	if err := a.focusPane(ctx, target); err != nil {
		return tui.ActionResult{}, fmt.Errorf("focus the pane of the agent %s in the %s herdr session: %w", doing,
			factoryHerdrNow(ctx, a.c.Config, a.c.Layout).Name, err)
	}
	text := "you're in the pane of the agent " + doing
	out, err := a.revealSession(ctx)
	if err != nil {
		return tui.ActionResult{Text: text}, fmt.Errorf("focused the pane of the agent %s, but bringing the terminal to the front failed: %w "+
			"(fix [terminal] in config.toml)", doing, err)
	}
	if out != "" {
		text += "; " + out
	}
	return tui.ActionResult{Text: text}, nil
}

// Talk is the screen's T on a task's row or card, as `magnum factory talk`:
// the talk request with the screen as its surface and the command's wait
// (factoryTalkWait: the daemon starts an agent), then, once the daemon
// answered, the step into the liaison's pane as Open steps into a task's
// agent: herdr focuses it on the factory's session (liaisonTarget), and the
// terminal on that session comes to the front. A refusal is the daemon's
// words; a talk the daemon has not answered within the wait, and one queued
// with no factory daemon running, step into nothing and fail saying so,
// never a done line (no refusal: the row says failed). A step that fails
// after an answer is said in the answer, which is no failure: the liaison
// talks all the same, as the command exits 0 then. Off herdr the step is
// the liaison's pane shown through the factory's backend (showLiaison), and
// the answer says where it is.
func (a *factoryActions) Talk(ctx context.Context, taskID int64) (tui.ActionResult, error) {
	return a.talk(ctx, factory.TalkPayload{TaskID: taskID, Surface: screenSurface}, liaisonOf{task: taskID})
}

// TalkPR is the screen's T on a call card, as `magnum factory talk
// <owner/name#N>`: Talk's request and step, for the call liaison of the PR
// ref names (TalkPayload.PR).
func (a *factoryActions) TalkPR(ctx context.Context, ref string) (tui.ActionResult, error) {
	repo, number, ok := talkPRRef(ref)
	if !ok {
		return tui.ActionResult{}, fmt.Errorf("%q names no PR (owner/name#N): nothing to talk about", ref)
	}
	return a.talk(ctx, factory.TalkPayload{PR: fmt.Sprintf("%s#%d", repo, number), Surface: screenSurface},
		liaisonOf{repo: repo, number: number})
}

// talk sends talk request p and, once the daemon answered, steps into the
// pane of l, the liaison it is about (Talk, TalkPR).
func (a *factoryActions) talk(ctx context.Context, p factory.TalkPayload, l liaisonOf) (tui.ActionResult, error) {
	q, running, err := a.request(ctx, factory.ReqTalk, p, factoryTalkWait)
	if err != nil {
		return tui.ActionResult{}, err
	}
	res, err := outcome(q, running)
	switch {
	case err != nil:
		return res, err
	case !running: // queued for a daemon to start: no liaison to step into
		return tui.ActionResult{}, fmt.Errorf("queued as request %d, but no factory daemon runs: `magnum factory install` loads it, "+
			"and it starts %s if it runs within 30 minutes; nothing to step into", q.ID, l.who())
	case q.State != registry.RequestDone: // the daemon is still starting it: no pane to step into yet
		return tui.ActionResult{}, fmt.Errorf("the factory daemon has not answered request %d within %s: %s may still start, "+
			"and T steps into it then; nothing to step into yet", q.ID, factoryTalkWait, l.who())
	}
	if fb, off := a.factoryOffHerdr(ctx); off {
		// A step that fails is said in the answer: the liaison talks all the same.
		var line string
		if shown, err := showLiaison(ctx, a.c, fb, l, a.showPane); err != nil {
			line = err.Error()
		} else {
			line = withHint(steppedInto(l.who(), shown), hintOnce(&a.hinted, shown))
		}
		res.Text += "\n" + line
		return res, nil
	}
	target, err := liaisonTarget(ctx, a.c, l)
	if err == nil {
		err = a.focusPane(ctx, target)
	}
	if err != nil {
		res.Text += fmt.Sprintf("\ncould not focus %s's pane in the %s herdr session: %v", l.who(),
			factoryHerdrNow(ctx, a.c.Config, a.c.Layout).Name, err)
	}
	out, rerr := a.revealSession(ctx)
	switch {
	case rerr != nil:
		res.Text += fmt.Sprintf("\nbringing the terminal to the front failed: %v (fix [terminal] in config.toml)", rerr)
	case err == nil && out != "":
		res.Text += "\nyou're in the pane of " + l.who() + "; " + out
	case err == nil:
		res.Text += "\nyou're in the pane of " + l.who()
	}
	return res, nil
}

// OpenBrowser opens url in the browser, the screen's b (the task's PR) and
// t (its Jira issue), with the board's opener on the factory commands'
// runner: no registry of the board's is opened for it, and nothing is
// recorded (it carries no words and no decision).
func (a *factoryActions) OpenBrowser(ctx context.Context, url string) error {
	return actOpenURL(ctx, daemonSys.runner(false, nil), a.c.Layout, url)
}

// paneToOpen is the session of a task Open steps into: of its live ones,
// the one that waits on you, else the one at work, else the newest.
func paneToOpen(ss []store.Session) (store.Session, bool) {
	var best store.Session
	rank := -1
	for _, s := range ss {
		if s.State != store.SessionLive && s.State != store.SessionStarting {
			continue
		}
		r := 0
		switch herdr.Status(store.Deref(s.AgentStatus)) {
		case herdr.StatusBlocked:
			r = 2
		case herdr.StatusWorking:
			r = 1
		}
		if r >= rank {
			best, rank = s, r
		}
	}
	return best, rank >= 0
}

// Fix has the fixer take what is open on your PR ref, as the board's f
// does (magnum fix: the factory's fix request for a PR it fixes, magnum's
// for every other); the screen asked first.
func (a *factoryActions) Fix(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.Fix(ctx, ref)
}

// MergeParentPlan asks the daemon's plan of a merge of the parent of your
// PR ref into it as the fixer App's bot, as the board's P does.
func (a *factoryActions) MergeParentPlan(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.MergeParentPlan(ctx, ref)
}

// MergeParent sends the merge the screen asked y/N for, bound to its plan
// (asked), as the board's P does.
func (a *factoryActions) MergeParent(ctx context.Context, ref string, asked tui.MergeAsked) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.MergeParent(ctx, ref, asked)
}

// FixCIPlan asks the daemon's plan of a CI fix of your PR ref's failed
// required check (a dry run), as the board's c does (magnum fix --ci): its
// question and what the start is bound to.
func (a *factoryActions) FixCIPlan(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.FixCIPlan(ctx, ref)
}

// FixCI starts the CI fix the screen asked y/N for, bound to its plan
// (asked), as the board's c does.
func (a *factoryActions) FixCI(ctx context.Context, ref string, asked tui.CIFixAsked) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.FixCI(ctx, ref, asked)
}

// FixDone marks what the fixer left on PR ref done (magnum fix --done,
// with seen, the digest of the attention the screen read), as the board's
// d does, which routes it by owner; the screen asked first.
func (a *factoryActions) FixDone(ctx context.Context, ref, seen string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.FixDone(ctx, ref, seen)
}

// FixDecidePlan is the plan of a call card's replies on PR ref, from the
// daemon that fixes it (the board's actions route it by owner).
func (a *factoryActions) FixDecidePlan(ctx context.Context, ref string, replies []tui.CallReply) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.FixDecidePlan(ctx, ref, replies)
}

// FixDecide posts a call card's replies on PR ref, bound to their plan
// (asked; nil for magnum's), after the screen's y.
func (a *factoryActions) FixDecide(ctx context.Context, ref string, replies []tui.CallReply, asked *tui.DecideAsked) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.FixDecide(ctx, ref, replies, asked)
}

// FixOff switches your PR ref out of autofix (off) or back in, as the
// board's F does; the screen asked first.
func (a *factoryActions) FixOff(ctx context.Context, ref string, off bool) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.FixOff(ctx, ref, off)
}

// FixRecreate is D on your PR ref (`magnum fix --recreate-dbs`): the
// factory's fix whose claim recreates the fix copy's databases first; the
// screen asked first.
func (a *factoryActions) FixRecreate(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.do(ctx, "fix", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{yes: true, recreateDBs: true, surface: screenSurface})
	})
}

// Abort stops what runs on your PR ref (its fix loop, the re-review the
// loop forced), as the board's K does (magnum abort: the factory's stop of
// its loop for a PR it fixes); the screen asked first.
func (a *factoryActions) Abort(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.Abort(ctx, ref)
}

// OpenPR steps into magnum's pane of PR ref (the judge's, or the fixer's
// while its loop works), as the board's o does (magnum open), restoring a
// parked one in a slot; the screen asked y/N first then. For a PR the
// factory fixes it is the factory's fixer's pane, in the factory's herdr
// session, and nothing is restored (open_factory.go).
func (a *factoryActions) OpenPR(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.Open(ctx, ref)
}

// Review reviews PR ref now, as the board's r and R do (magnum review; a
// fresh one with o.Fresh); the screen asked first.
func (a *factoryActions) Review(ctx context.Context, ref string, o tui.ReviewOpts) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.Review(ctx, ref, o)
}

// Snooze holds PR ref's automatic reviews for d, as the board's z does
// (magnum snooze, by "the board"); the screen asked first.
func (a *factoryActions) Snooze(ctx context.Context, ref string, d time.Duration) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.Snooze(ctx, ref, d)
}

// Unsnooze lifts PR ref's snooze, as the board's z on a snoozed PR does;
// the screen asked first.
func (a *factoryActions) Unsnooze(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.Unsnooze(ctx, ref)
}

// Mute mutes PR ref, as the board's M does (magnum mute); the screen asked
// first.
func (a *factoryActions) Mute(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.Mute(ctx, ref)
}

// Unmute unmutes PR ref, as the board's U does (magnum unmute); the screen
// asked first.
func (a *factoryActions) Unmute(ctx context.Context, ref string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.Unmute(ctx, ref)
}

// StagingPlan asks magnum's daemon for its plan of a staging deploy of PR
// ref to envs, as the board's E does (magnum staging --deploy --dry-run):
// its y/N as Ask, the deploy's binding as Staging. The factory daemon
// never deploys: E goes through magnum's request path alone.
func (a *factoryActions) StagingPlan(ctx context.Context, ref string, envs []string) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.StagingPlan(ctx, ref, envs)
}

// StagingDeploy queues the staging deploy of PR ref that the screen's y/N
// bound (StagingPlan's Staging), as the board's E does; one still pending
// is the screen's to say how to follow.
func (a *factoryActions) StagingDeploy(ctx context.Context, ref string, asked tui.StagingAsked) (tui.ActionResult, error) {
	if a.board == nil {
		return tui.ActionResult{}, errNoBoard
	}
	return a.board.StagingDeploy(ctx, ref, asked)
}

// errNoBoard is the refusal of a key on a PR's row by a screen built
// without the board's actions.
var errNoBoard = errors.New("this screen cannot act on magnum's PRs")

// Seen keeps that you saw home at at (factory.SaveSeen): it survives a
// restart of the screen and of the daemon, and only moves forward.
func (a *factoryActions) Seen(_ context.Context, at time.Time) error {
	return factory.SaveSeen(a.c.Layout, at)
}

// Focus reports that the screen's terminal gained or lost focus at at, the
// event's time: a focus request with the screen's pid (the daemon holds its
// toasts while that screen runs focused, and keeps the newer report by
// at). A blur also keeps at as the time you last saw home. It is best
// effort: it waits factoryFocusWait at most, and with no factory registry
// yet it sends and keeps nothing.
func (a *factoryActions) Focus(ctx context.Context, focused bool, at time.Time) error {
	reg, err := a.src.registryFor(false)
	if err != nil || reg == nil {
		return err
	}
	if !focused {
		err = factory.SaveSeen(a.c.Layout, at)
	}
	_, _, ferr := a.request(ctx, factory.ReqFocus, factory.FocusPayload{Focused: focused, PID: a.pid, At: at}, factoryFocusWait)
	return errors.Join(err, ferr)
}

// Diff is the pager on the diff of the task's ready card in its copy, the
// card's files in its order when its order file is there (factory.DiffArgs;
// one stat, no read), as the screen's last frame drew the card; nil for a
// task with no ready card. It builds the command only.
func (a *factoryActions) Diff(taskID int64) *exec.Cmd {
	card, ok := a.src.readyCard(taskID)
	if !ok || card.CopyPath == "" || card.Head == "" || card.Base == "" {
		return nil
	}
	order := factory.DiffOrderPath(a.c.Layout, taskID)
	if _, err := os.Stat(order); err != nil {
		order = "" // a card drawn before its order file: git's order
	}
	// The factory's own copy and revisions from its card; the screen runs it
	// with tea.ExecProcess, which owns its life.
	cmd := exec.Command("git", factory.DiffArgs(card, order)...) //nolint:gosec,noctx // see above
	cmd.Env = append(os.Environ(), "LESS="+pagerLess(os.Getenv("LESS")))
	if p := strings.TrimSpace(a.c.Config.Factory.DiffPager); p != "" {
		cmd.Env = append(cmd.Env, "GIT_PAGER="+p) // [factory] diff_pager: your viewer, over git's diff in the card's order
	}
	return cmd
}

// pagerLess is LESS for the diff's pager: yours (git's own RX without one)
// with -+F, so less never quits at once on a diff that fits the screen,
// which would end the pager before you read it and count the diff as read.
func pagerLess(yours string) string {
	return cmp.Or(strings.TrimSpace(yours), "RX") + " -+F"
}

// send queues a request and answers with its outcome.
func (a *factoryActions) send(ctx context.Context, kind string, payload any) (tui.ActionResult, error) {
	q, running, err := a.request(ctx, kind, payload, factoryStartWait)
	if err != nil {
		return tui.ActionResult{}, err
	}
	return outcome(q, running)
}

// outcome is what the screen says of request q as last read: the daemon's
// answer, its refusal as an error (Refused: the screen's row says refused,
// any other failure failed), or that it waits for the daemon (with none
// running, for one to start).
func outcome(q registry.Request, running bool) (tui.ActionResult, error) {
	switch q.State {
	case registry.RequestDone:
		return tui.ActionResult{Text: q.Result}, nil
	case registry.RequestFailed:
		return tui.ActionResult{Refused: true}, errors.New(q.Result)
	}
	if !running {
		return tui.ActionResult{Text: fmt.Sprintf("queued as request %d, but no factory daemon runs: `magnum factory install` loads it, "+
			"and it acts on the request if it runs within 30 minutes", q.ID)}, nil
	}
	return tui.ActionResult{Text: fmt.Sprintf("the factory daemon has not answered request %d yet: the screen shows its effect when it does", q.ID)}, nil
}

// request queues a request of kind with payload, wakes the factory daemon
// and waits up to wait for its answer: the request as last read, and
// whether a factory daemon runs. With none it does not wait: the request
// stays pending for one to start.
func (a *factoryActions) request(ctx context.Context, kind string, payload any, wait time.Duration) (registry.Request, bool, error) {
	reg, err := a.src.registryFor(true)
	if err != nil {
		return registry.Request{}, false, err
	}
	id, err := reg.EnqueueRequest(ctx, kind, payload)
	if err != nil {
		return registry.Request{}, false, err
	}
	pid, kerr := daemonSys.factoryKick(a.c.Layout)
	if pid == 0 {
		q := registry.Request{ID: id, Kind: kind, State: registry.RequestPending}
		if kerr != nil {
			return q, false, fmt.Errorf("queued as request %d, but the factory daemon could not be woken: %w", id, kerr)
		}
		return q, false, nil
	}
	q, err := waitFactoryRequestFor(ctx, reg, id, wait)
	return q, true, err
}

package factory

// Your standing rule (the operator's word of 2026-11-30: he is not the
// manual gate of routine steps): with [factory] push_when_recommended on, a
// card the factory itself recommends pushing is pushed without your y, and
// you are told after. At each tick that advances the tasks, before their
// passes, the factory takes every task that waits on you at its ready card
// whose card the rule pushes (RuleRefusal: the card recommends push, offers
// it, no question of the task is open, and no decision is bound to it) and
// decides that push itself, through your decide's own path (decideAt):
// bound to the card's revision and to the head, report, PR body and diff it
// shows, so a card drawn since, or a branch, report or diff that changed
// after the card, is refused as your push would be ("the branch changed
// after you read it": the card is drawn again, and the next card has the
// rule's turn), and so are a card whose conditions no longer hold, a
// stacked card the task below still holds back (stackPushRefusal) and an
// open question coding went on. The card waits a tick first: it is drawn
// at a pass, the rule pushes it at the next tick, so the screen's y/N and
// the CLI's printed card say so meanwhile, and the alert of the card stands
// until the push (an alert of a task that no longer waits on you is
// dropped). A card the rule tried and the factory refused is tried once:
// it waits on you, and the event says why. Nothing is pushed while the
// factory is paused (`magnum pause`) or drains.
//
// The decision records the surface registry.DecidedByRule in its note (a
// push keeps no reason there), never an input of yours: the statistics
// count it apart (stats.TaskStats.RulePushes), never among your decisions,
// your time on cards or your take of the recommendations. Its event, the
// task's history and, once the PR opens, an alert (news, rulePushAlert)
// say the factory pushed it by your standing rule, naming the PR.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/textx"
)

// SurfaceRule is the surface of a push the factory decides itself by your
// standing rule ([factory] push_when_recommended): the decision keeps it in
// its note (registry.DecidedByRule). A request never carries it.
const SurfaceRule = registry.DecidedByRule

// RulePushWords is what the ready card's push y/N and the CLI's printed
// card say of a card your standing rule pushes (RuleRefusal ""), while the
// key is on.
const RulePushWords = "the factory pushes this card by itself at the next tick: your standing rule ([factory] push_when_recommended)"

// rulePushAlert leads the alert of a PR the factory pushed by your
// standing rule, after the task's key: news that waits on nobody, which
// stands while the PR is open or merged (alertStands).
const rulePushAlert = "the factory pushed by your standing rule: "

// RuleRefusal is why your standing rule ([factory] push_when_recommended,
// cfg's) pushes no card of task t, which waits at its ready card ("" when it
// pushes this one at the next tick): the key is off; the card offers no
// push (noPush: ReadyFlags' second value, the base conflicts or the stack
// holds it back); it recommends anything but push (ReadyRecommendation,
// from reg); a question of the task is open; or a decision is bound to the
// card already (its head, report and diff: yours, or the rule's once). A
// registry that cannot be read pushes nothing.
func RuleRefusal(ctx context.Context, reg *registry.Registry, cfg *config.Config, t registry.Task, card ReadyCardFile, noPush string) string {
	switch {
	case cfg == nil || !cfg.Factory.PushWhenRecommended:
		return "push_when_recommended is off"
	case noPush != "":
		return "the card offers no push: " + noPush
	case reg == nil:
		return "the factory's registry cannot be read"
	}
	if choice, _ := ReadyRecommendation(ctx, reg, t, card); choice != ChoicePush {
		return "the card recommends " + strings.ReplaceAll(choice, "_", " ")
	}
	qs, err := reg.Questions(ctx, t.ID)
	if err != nil {
		return "the task's questions cannot be read"
	}
	if slices.ContainsFunc(qs, func(q registry.Question) bool { return q.State == registry.QuestionOpen }) {
		return "a question of the task is open"
	}
	ds, err := reg.Decisions(ctx, t.ID)
	if err != nil {
		return "the task's decisions cannot be read"
	}
	if slices.ContainsFunc(ds, func(d registry.Decision) bool { return d.Kind == config.FactoryDecisionReadyPush && boundTo(d, card) }) {
		return fmt.Sprintf("card %d was decided already", card.Revision)
	}
	return ""
}

// boundTo reports whether decision d was taken on what card shows: its
// head, report and diff.
func boundTo(d registry.Decision, card ReadyCardFile) bool {
	return d.HeadSHA == card.Head && d.ReportHash == card.ReportHash && d.DiffHash == card.DiffHash
}

// pushByRule is the tick's push of each card your standing rule pushes, of
// tasks (the registry's, read this tick) that wait on you at their ready
// card; pushed is true when one went to work. Nothing is pushed with the
// key off, while the factory is paused or while it drains.
func (e *Engine) pushByRule(ctx context.Context, tasks []registry.Task) (pushed bool) {
	if !e.cfg.Factory.PushWhenRecommended || e.draining.Load() || e.ctl.pause.Load() != nil {
		return false
	}
	for _, t := range tasks {
		if ctx.Err() != nil {
			return pushed
		}
		if t.State == registry.TaskNeedsYou && strings.HasPrefix(t.WaitsWhat, readyWait) && e.pushCardByRule(ctx, tasks, t) {
			pushed = true
		}
	}
	return pushed
}

// pushCardByRule pushes task t's card by your standing rule, once per card
// revision: the push as your decide takes it, bound to the card's revision
// and to what it shows (decideAt); true when it was taken. A push the
// factory refuses leaves the task with you, and an event says why (a card
// drawn again since gets the rule's turn at its own revision).
func (e *Engine) pushCardByRule(ctx context.Context, tasks []registry.Task, t registry.Task) bool {
	card, err := readCard(e.d.Layout.FactoryTaskDir(t.ID))
	if err != nil || e.ruleTried[t.ID] == card.Revision {
		return false
	}
	_, noPush := ReadyFlags(e.d.Layout, e.cfg, tasks, t, card)
	if RuleRefusal(ctx, e.reg, e.cfg, t, card, noPush) != "" {
		return false
	}
	e.ruleTried[t.ID] = card.Revision
	p := DecidePayload{TaskID: t.ID, Choice: ChoicePush, HeadSHA: card.Head, ReportHash: card.ReportHash, DiffHash: card.DiffHash,
		Surface: SurfaceRule, Recommended: ChoicePush}
	if err := e.decideAt(ctx, p, card.Revision); err != nil {
		e.event(ctx, t.ID, "ready", registry.PhaseInfo, fmt.Sprintf("your standing rule pushed no card %d: %s",
			card.Revision, textx.Clip(oneLine(err.Error()), 300)))
		return false
	}
	return true
}

// pushedByRule moves task t on from card, which your standing rule pushed
// (decideAt recorded the decision), as your push does: to work, its history
// and its ready event saying the factory pushed it by your standing rule,
// and what the publish does next (the PR's alert follows once it opens:
// rulePublished).
func (e *Engine) pushedByRule(ctx context.Context, t registry.Task, card ReadyCardFile) error {
	because := fmt.Sprintf("pushed card %d by your standing rule (push_when_recommended): the factory recommends the push", card.Revision)
	if err := e.reg.TransitionTask(ctx, t.ID, []string{registry.TaskNeedsYou}, registry.TaskActive, func(u *registry.TaskUpdate) {
		u.Set("waits_who", "")
		u.Set("waits_what", "")
		u.Because(because)
	}); err != nil {
		return err
	}
	e.event(ctx, t.ID, "ready", registry.PhaseOK, fmt.Sprintf("%s, with no input of yours; the publish pushes %s at %s and opens its PR, %q",
		because, cmp.Or(card.Remote, card.Branch), short(card.Head), card.Title))
	return nil
}

// ruleWords are the words the publish of task id adds to its history and
// its event when your standing rule pushed it (its newest push decision is
// the rule's): "" for a push of yours.
func (e *Engine) ruleWords(ctx context.Context, id int64) string {
	if d, ok, err := e.lastDecision(ctx, id); err != nil || !ok || !d.ByRule() {
		return ""
	}
	return " by your standing rule"
}

// rulePublished tells you that task t's PR (link) opened at sha after a push
// of your standing rule (ruleWords), with an alert: news, which waits on
// nobody (rulePushAlert), naming the PR and the card.
func (e *Engine) rulePublished(ctx context.Context, t registry.Task, link registry.PRLink, sha string) {
	card := ""
	if c, err := readCard(e.d.Layout.FactoryTaskDir(t.ID)); err == nil && c.Head == sha {
		card = fmt.Sprintf(" (card %d)", c.Revision)
	}
	e.alert(ctx, t.ID, fmt.Sprintf("%s: %s%s#%d is open, ready for review, at %s%s", TaskKey(t), rulePushAlert, link.Repo, link.Number,
		short(sha), card))
}

// rulePushAlertOf reports whether alert text is one of a PR your standing
// rule pushed (rulePublished).
func rulePushAlertOf(text string) bool {
	_, what, _ := strings.Cut(text, ": ")
	return strings.HasPrefix(what, rulePushAlert)
}

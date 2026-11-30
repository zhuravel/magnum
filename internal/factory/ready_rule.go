package factory

// Your standing rule (the operator's word of 2026-11-30: he is not the
// manual gate of routine steps): with [factory] push_when_recommended on, a
// card the factory itself recommends pushing is pushed without your y, and
// you are told after. At each tick that advances the tasks, before their
// passes, the factory takes every task that waits on you at its ready card
// whose card the rule pushes (RuleRefusal: the card recommends push, offers
// it, no question of the task is open, no decision is bound to it, and the
// rule did not try it before) and decides that push itself, through your
// decide's own path (decideAt): bound to the card's revision and to the
// head, report, PR body and diff it shows, so a card drawn since, or a
// branch, report or diff that changed after the card, is refused as your
// push would be ("the branch changed after you read it": the card is drawn
// again, and the next card has the rule's turn), and so are a card whose
// conditions no longer hold, a stacked card the task below still holds
// back (stackPushRefusal) and an open question coding went on. The card
// waits a tick first: it is drawn at a pass, the rule pushes it at the next
// tick, so the screen's y/N and the CLI's printed card say so meanwhile
// (RuleWords, from the running daemon's holds: once a pause, a drain or a
// hold that stops every stage lifts, nothing under install's drain, when a
// daemon runs while none does), and the alert of the card stands until the
// push (an alert of a task that no longer waits on you is dropped). A card
// the rule tried and the factory refused is tried once, across restarts
// too: the refusal is recorded in the task's folder (rule-refusal.json), the
// event says why, and the y/N and the printed card say that the rule could
// not push it and that it waits for you; so does a card whose checks the
// registry cannot read, which the rule never pushes. Nothing is pushed while
// the factory is paused (`magnum pause`) or drains in any way (drainsHeld:
// the stop's, `magnum factory install --drain`'s, a reboot's), asked again
// before each card's push. A push the rule decided while the key was on and
// nothing drained stands across a restart, as your y does: the next daemon
// publishes it whatever its config says.
//
// The key the screen and the CLI show is the running daemon's, which reads
// its config once, at its start: it records it in rule.json beside
// holds.json (RuleRecord), and RuleOn reads it there while that daemon
// runs, else config.toml; a config.toml that differs from the running
// daemon's says the change takes effect at the next `magnum factory
// install`.
//
// The decision records the surface registry.DecidedByRule in its note (a
// push keeps no reason there, and a request may name none on a push or a
// drop), never an input of yours: the statistics count it apart
// (stats.TaskStats.RulePushes), never among your decisions, your time on
// cards or your take of the recommendations. Its event, the task's history
// and, once the PR opens, an alert (news, rulePushAlert) say the factory
// pushed it by your standing rule, naming the PR and how many findings its
// body lists as known.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/textx"
)

// SurfaceRule is the surface of a push the factory decides itself by your
// standing rule ([factory] push_when_recommended): the decision keeps it in
// its note (registry.DecidedByRule). A request never carries it.
const SurfaceRule = registry.DecidedByRule

// RulePushWords is what the ready card's push y/N and the CLI's printed
// card say of a card your standing rule pushes (RuleWords), while the key is
// on.
const RulePushWords = "the factory pushes this card by itself at the next tick: your standing rule ([factory] push_when_recommended)"

// rulePushAlert leads the alert of a PR the factory pushed by your
// standing rule, after the task's key: news that waits on nobody, which
// stands while the PR is open or merged (alertStands).
const rulePushAlert = "the factory pushed by your standing rule: "

// ruleRefusalFile is the rule's refusal of a card in the task's folder:
// the card the rule tried and the factory refused (ruleRefusal).
const ruleRefusalFile = "rule-refusal.json"

// ruleRefusalRunes bounds the why of a refusal the card's words carry.
const ruleRefusalRunes = 200

// ruleRefusal is rule-refusal.json: the card (its revision and head) your
// standing rule tried and the factory refused, why and when. The rule tries
// that card no more, and the card's words say why it waits for you.
type ruleRefusal struct {
	Card int       `json:"card"`
	Head string    `json:"head"`
	Why  string    `json:"why"`
	At   time.Time `json:"at"`
}

// refusedCard is the rule's refusal recorded in task folder dir, when it is
// of card (its revision and its head); false for none.
func refusedCard(dir string, card ReadyCardFile) (ruleRefusal, bool) {
	var rf ruleRefusal
	b, err := os.ReadFile(filepath.Join(dir, ruleRefusalFile))
	if err != nil || json.Unmarshal(b, &rf) != nil {
		return ruleRefusal{}, false
	}
	return rf, rf.Card == card.Revision && rf.Head == card.Head
}

// RuleRecord is rule.json beside holds.json: whether the factory daemon
// PID runs with your standing rule on, as it read [factory]
// push_when_recommended from its config at its start (At).
type RuleRecord struct {
	PID                 int       `json:"pid"`
	PushWhenRecommended bool      `json:"push_when_recommended"`
	At                  time.Time `json:"at"`
}

// saveRule writes rule.json (RuleRecord) for this daemon, at its start
// before its pidfile, so no reader pairs this pid with the last run's key.
// A failed write is logged: the screen and the CLI then read config.toml.
func (e *Engine) saveRule() {
	rec := RuleRecord{PID: os.Getpid(), PushWhenRecommended: e.cfg.Factory.PushWhenRecommended, At: e.now()}
	b, err := json.Marshal(rec)
	if err == nil {
		err = fsx.WriteFileAtomic(e.d.Layout.FactoryRule(), append(b, '\n'), 0o600)
	}
	if err != nil {
		e.log.Warn("record the standing rule's key for the screen", "err", err)
	}
}

// ReadRule is rule.json in layout l (RuleRecord); false when there is none,
// or one that does not read.
func ReadRule(l paths.Layout) (RuleRecord, bool) {
	var rec RuleRecord
	b, err := os.ReadFile(l.FactoryRule())
	if err != nil || json.Unmarshal(b, &rec) != nil {
		return RuleRecord{}, false
	}
	return rec, true
}

// RuleOn is whether your standing rule is on for the factory daemon pid that
// decides the pushes (0: none runs), as the screen and the CLI show it: the
// key that daemon recorded in rule.json (a running daemon that recorded none
// is of a build before the rule, which pushes nothing), else cfg's, which
// the next daemon reads at its start. pending says that config.toml (cfg)
// differs from the running daemon's key, and that the change takes effect
// at the next `magnum factory install`; "" when they agree or none runs.
func RuleOn(l paths.Layout, cfg *config.Config, pid int) (on bool, pending string) {
	file := cfg != nil && cfg.Factory.PushWhenRecommended
	if pid <= 0 {
		return file, ""
	}
	rec, ok := ReadRule(l)
	running := ok && rec.PID == pid && rec.PushWhenRecommended
	if running != file {
		pending = fmt.Sprintf("config.toml sets push_when_recommended = %t, the running factory daemon runs with %t: the change takes "+
			"effect at the next `magnum factory install`", file, running)
	}
	return running, pending
}

// RuleRefusal is why your standing rule pushes no card of task t, which
// waits at its ready card ("" when it pushes this one at the next tick):
// the key is off (on: RuleOn's, or the daemon's own); the rule tried this
// card and the factory refused it (rule-refusal.json in the task's folder in
// layout l); the card offers no push (noPush: ReadyFlags' second value, the
// base conflicts or the stack holds it back); it recommends anything but
// push (ReadyRecommendation, from reg); a question of the task is open; or a
// decision is bound to the card already (its head, report and diff: yours,
// or the rule's once). A registry that cannot be read pushes nothing.
func RuleRefusal(ctx context.Context, reg *registry.Registry, l paths.Layout, on bool, t registry.Task, card ReadyCardFile,
	noPush string) string {
	if !on {
		return "push_when_recommended is off"
	}
	if rf, ok := refusedCard(l.FactoryTaskDir(t.ID), card); ok {
		return fmt.Sprintf("your standing rule could not push card %d: %s", card.Revision, rf.Why)
	}
	switch {
	case noPush != "":
		return "the card offers no push: " + noPush
	case reg == nil:
		return "the factory's registry cannot be read"
	}
	failed, err := failedChecksRead(ctx, reg, t.ID, card.Head) // a read that fails pushes nothing, never "none failed"
	if err != nil {
		return checksUnreadPrefix + textx.Clip(oneLine(err.Error()), ruleRefusalRunes)
	}
	if choice, _ := readyRecommendation(card, failed); choice != ChoicePush {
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

// checksUnreadPrefix starts RuleRefusal's words for a card whose checks the
// registry could not read: the rule pushes nothing it cannot read.
const checksUnreadPrefix = "your standing rule could not read the card's checks: "

// RuleView is what the screen and the CLI know of the factory daemon that
// decides your standing rule's pushes: whether one runs (Running), the key
// it runs with (On: RuleOn's, config.toml's while none runs) and the holds
// it saved (Holds: holds.json, read only while it runs).
type RuleView struct {
	On, Running bool
	Holds       []Hold
}

// RuleWords are what the ready card's push y/N and the CLI's printed card
// say of your standing rule on task t's card ("" for nothing), with the key
// on (v.On). For a card the rule tried and the factory refused, or whose
// checks the registry could not read: that the rule could not push it (or
// read its checks), why, and that it waits for you. For a card the rule
// pushes, when it does (ruleWhen): at the next tick (RulePushWords), once a
// pause, a drain for a reboot or a hold that stops every stage lifts, when
// a factory daemon runs (none runs), and nothing under install's drain (the
// daemon that comes next decides with its own key). A card the rule leaves
// to you for any other reason (it recommends no push, the stack holds it
// back, a question is open) says nothing of the rule.
func RuleWords(ctx context.Context, reg *registry.Registry, l paths.Layout, v RuleView, t registry.Task, card ReadyCardFile, noPush string) string {
	if !v.On {
		return ""
	}
	if rf, ok := refusedCard(l.FactoryTaskDir(t.ID), card); ok {
		return fmt.Sprintf("your standing rule could not push this card (%s): it waits for you", textx.Clip(oneLine(rf.Why), ruleRefusalRunes))
	}
	switch why := RuleRefusal(ctx, reg, l, true, t, card, noPush); {
	case strings.HasPrefix(why, checksUnreadPrefix):
		return fmt.Sprintf("your standing rule could not read this card's checks (%s): it waits for you", strings.TrimPrefix(why, checksUnreadPrefix))
	case why != "":
		return ""
	}
	return ruleWhen(v)
}

// ruleWhen is when your standing rule pushes a card it pushes, as the card
// says it from what the deciding daemon v shows: at the next tick
// (RulePushWords) unless no daemon runs (when one runs with the rule on),
// install's drain holds it ("": no promise, the daemon that comes next
// decides with its own key), a drain for a reboot or a pause holds it (once
// it lifts), or a hold stops every stage (once it lifts: the tick moves no
// task then).
func ruleWhen(v RuleView) string {
	if !v.Running {
		return "your standing rule pushes it when the factory daemon runs with the rule on"
	}
	for _, kind := range []string{HoldDrain, HoldReboot, HoldPause} {
		i := slices.IndexFunc(v.Holds, func(h Hold) bool { return h.Kind == kind })
		switch {
		case i < 0:
		case kind == HoldDrain:
			return ""
		case kind == HoldReboot:
			return "your standing rule pushes it once the drain lifts (" + v.Holds[i].Reason + ")"
		default:
			return "your standing rule pushes it once the pause lifts (" + v.Holds[i].Reason + ")"
		}
	}
	if i := slices.IndexFunc(v.Holds, Hold.StopsEveryStage); i >= 0 {
		return "your standing rule pushes it once the hold lifts (" + v.Holds[i].Reason + ")"
	}
	return RulePushWords
}

// boundTo reports whether decision d was taken on what card shows: its
// head, report and diff.
func boundTo(d registry.Decision, card ReadyCardFile) bool {
	return d.HeadSHA == card.Head && d.ReportHash == card.ReportHash && d.DiffHash == card.DiffHash
}

// pushByRule is the tick's push of each card your standing rule pushes, of
// tasks (the registry's, read this tick) that wait on you at their ready
// card; pushed is true when one went to work. Nothing is pushed with the
// key off, while the factory is paused or while it drains in any way
// (drainsHeld: the stop's, install's held drain, a reboot's), which each
// task's push asks again.
func (e *Engine) pushByRule(ctx context.Context, tasks []registry.Task) (pushed bool) {
	if !e.cfg.Factory.PushWhenRecommended {
		return false
	}
	for _, t := range tasks {
		// Each task's push asks again: a drain or a pause that begins while
		// the loop runs (a stop signal's) stops the next push.
		if ctx.Err() != nil || e.drainsHeld() || e.ctl.pause.Load() != nil {
			return pushed
		}
		if t.State == registry.TaskNeedsYou && strings.HasPrefix(t.WaitsWhat, readyWait) && e.pushCardByRule(ctx, tasks, t) {
			pushed = true
			if e.onRulePush != nil {
				e.onRulePush(t)
			}
		}
	}
	return pushed
}

// pushCardByRule pushes task t's card by your standing rule: the push as
// your decide takes it, bound to the card's revision and to what it shows
// (decideAt); true when it was taken. A push the factory refuses leaves the
// task with you: the refusal is recorded (rule-refusal.json), so the rule
// tries that card no more and its words say why, and an event says it (a
// card drawn again since gets the rule's turn at its own revision).
func (e *Engine) pushCardByRule(ctx context.Context, tasks []registry.Task, t registry.Task) bool {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	card, err := readCard(dir)
	if err != nil {
		return false
	}
	_, noPush := ReadyFlags(e.d.Layout, e.cfg, tasks, t, card)
	if RuleRefusal(ctx, e.reg, e.d.Layout, true, t, card, noPush) != "" {
		return false
	}
	p := DecidePayload{TaskID: t.ID, Choice: ChoicePush, HeadSHA: card.Head, ReportHash: card.ReportHash, DiffHash: card.DiffHash,
		Surface: SurfaceRule, Recommended: ChoicePush}
	if err := e.decideAt(ctx, p, card.Revision); err != nil {
		why := textx.Clip(oneLine(err.Error()), 300)
		if werr := writeJSON(filepath.Join(dir, ruleRefusalFile), ruleRefusal{Card: card.Revision, Head: card.Head, Why: why,
			At: e.now()}); werr != nil {
			e.log.Warn("record the standing rule's refusal", "task", t.ID, "err", werr)
		}
		e.event(ctx, t.ID, "ready", registry.PhaseInfo, fmt.Sprintf("your standing rule pushed no card %d: %s", card.Revision, why))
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
// nobody (rulePushAlert), naming the PR, the card and how many findings the
// PR body lists as known (knownCount), so you read them after.
func (e *Engine) rulePublished(ctx context.Context, t registry.Task, link registry.PRLink, sha string) {
	card := ""
	if c, err := readCard(e.d.Layout.FactoryTaskDir(t.ID)); err == nil && c.Head == sha {
		card = fmt.Sprintf(" (card %d)", c.Revision) + knownCount(c.Review)
	}
	e.alert(ctx, t.ID, fmt.Sprintf("%s: %s%s#%d is open, ready for review, at %s%s", TaskKey(t), rulePushAlert, link.Repo, link.Number,
		short(sha), card))
}

// knownCount is what a push's alert says of the findings the PR body lists
// under Known (knownList), from the card's review sum: the open ones (its
// leftovers, the declined, those whose decline you accepted, the doubts)
// and those the writer fixed after the review's last round; "" for none.
func knownCount(sum ReviewSummary) string {
	n := len(sum.Leftovers) + len(sum.Declined) + len(sum.Accepted) + len(sum.Doubts)
	var parts []string
	if n > 0 {
		parts = append(parts, plural(n, "known finding"))
	}
	if f := len(sum.FixedAfter); f > 0 {
		parts = append(parts, plural(f, "finding")+" fixed after the review's last round")
	}
	if len(parts) == 0 {
		return ""
	}
	verb := "are"
	if n+len(sum.FixedAfter) == 1 {
		verb = "is"
	}
	return "; " + strings.Join(parts, " and ") + " " + verb + " listed in its body"
}

// rulePushAlertOf reports whether alert text is one of a PR your standing
// rule pushed (rulePublished).
func rulePushAlertOf(text string) bool {
	_, what, _ := strings.Cut(text, ": ")
	return strings.HasPrefix(what, rulePushAlert)
}

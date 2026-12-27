package factory

// needs-factory.json of the alert spool (alertspool.PutNeeds): what waits
// on you, in words, for the watcher of a machine where no toast reaches
// you. It is needs.json's list (needsOf) as `magnum needs` shows it, one
// item per task or PR (needyou.Merge), its first items with what a page
// needs beside their key: the whole title, the first open question with its
// options, the ticket's or the PR's page and the command that opens the
// wait's card over SSH. The tick hands over the list alone: everything the
// file needs beside it (questions, asks.json, magnum's registry) is read
// where the file is written, off the tick, so a disk that hangs on any of it
// holds no tick. Its texts are a ticket's, a PR's and the agents', so they
// are cleaned and scrubbed of secrets here (ScrubNeed), and capped by the
// spool; a blocker's are fixed words, since its own hold a command's
// diagnostics.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/tui"
)

const (
	needsBuild = 10 * time.Second // the reads for one state of the file
	needsFlush = 5 * time.Second  // a stop's wait for its last state
)

// needBlockerWords are a blocker's words in the file, by its hold's kind.
var needBlockerWords = map[string]string{
	HoldInfra:  "the infrastructure is down: the stages that need it wait",
	HoldHerdr:  "the pane server is down: every stage waits",
	HoldDisk:   "the disk is full: new tasks wait",
	HoldMemory: "the memory is full: new tasks wait",
	HoldPanes:  "the factory's panes wait to move: new work waits",
	HoldReboot: "the drain for a reboot still holds: new work waits",
}

// spoolWaits has the alert spool hold items, what waits on you of tasks: the
// count's record when it changed (spoolNeeds), and the file.
func (e *Engine) spoolWaits(ctx context.Context, tasks []registry.Task, items []NeedItem) {
	if !e.d.Alerts.On() {
		return
	}
	items = needyou.Merge(items, nil)
	e.spoolNeeds(len(items)) // alerts_spool.go
	if e.needsSpooled == nil || *e.needsSpooled != len(items) {
		return // the count's record is not in place: it is tried again on the next tick
	}
	at, tasks := e.now(), slices.Clone(tasks)
	e.d.Alerts.PutNeeds(e.log, e.needsSpooledAt, func() alertspool.Needs {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), needsBuild) // a stop's last state is read too
		defer cancel()
		n := alertspool.Needs{At: at, Count: len(items)}
		byID := tasksByID(tasks)
		first := items[:min(len(items), alertspool.MaxNeeds)]
		prs := e.needPRs(ctx, first)
		for _, it := range first {
			n.Items = append(n.Items, e.spoolNeed(ctx, byID, prs, it))
		}
		return n
	})
}

// needPRs are the PRs of items, as magnum's registry and the factory's fix
// loops have them; none when they are not read.
func (e *Engine) needPRs(ctx context.Context, items []NeedItem) map[string]PRState {
	var refs []PRRef
	for _, it := range items {
		if it.PRKey() != "" {
			refs = append(refs, PRRef{Repo: it.Repo, Number: it.PR})
		}
	}
	if len(refs) == 0 || e.d.Magnum == nil {
		return nil
	}
	states, err := e.d.Magnum.PRStates(ctx, refs)
	if err != nil {
		return nil // the page names the PR by its key
	}
	out := make(map[string]PRState, len(states))
	for ref, st := range states {
		out[needyou.PRKey(ref.Repo, ref.Number)] = st
	}
	return out
}

// spoolNeed is it as needs-factory.json has it.
func (e *Engine) spoolNeed(ctx context.Context, byID map[int64]registry.Task, prs map[string]PRState, it NeedItem) alertspool.Need {
	name, _ := it.Parts()
	n := alertspool.Need{KeyID: it.Key, Kind: it.Kind, Wait: it.Wait, Key: name, Title: it.Topic, Task: it.Task, Repo: it.Repo, PR: it.PR,
		Since: it.Since, Command: alertspool.OpenCommand(alertspool.ScreenFactory, it.Key)}
	pr := it.PRKey()
	t, known := byID[it.Task]
	switch {
	case known:
		n.Key, n.Title, n.URL = TaskKey(t), needyou.Title(t.Title, t.JiraKey), (&screen{cfg: e.cfg}).issueURL(t)
		e.taskQuestion(ctx, t, &n)
	case pr != "":
		n.Key, n.Title = pr, needyou.Title(prs[pr].Title)
	case it.Kind == NeedFactory: // its words hold a command's output, a path or a host
		n.Key, n.Wait, n.Title = "factory", "", needBlockerTitle(strings.TrimPrefix(it.Key, NeedFactory+":"))
	}
	if n.Questions == 0 && pr != "" && slices.ContainsFunc(append([]string{it.Key}, it.Keys...), func(k string) bool { return strings.EqualFold(k, pr) }) {
		CallNeed(fixerWait(prs[pr], prWait{}).calls, &n) // its fix lane's wait, alone or beside the task's
	}
	if n.URL == "" && pr != "" {
		n.URL = fmt.Sprintf("https://github.com/%s/pull/%d", it.Repo, it.PR)
	}
	ScrubNeed(&n)
	return n
}

// needBlockerTitle is the fixed sentence of the blocker of hold key.
func needBlockerTitle(key string) string {
	hold, _, _ := strings.Cut(key, " (") // a second one of the same scrubbed key (blockerKeys)
	if strings.HasPrefix(hold, HoldInfra+"@") {
		return "a service of the machine is down: the work that needs it waits"
	}
	hold, _, _ = strings.Cut(hold, ":") // a repository's (repoHoldKey)
	return cmp.Or(needBlockerWords[hold], "a hold of the factory needs you")
}

// ScrubNeed scrubs n's texts of secrets, cleaned first: a character that
// shows nothing would split a secret the scrub looks for.
func ScrubNeed(n *alertspool.Need) {
	clean := func(s string) string { return scrub.Text(alertspool.Clean(s)) }
	n.Title, n.Wait, n.Question = clean(n.Title), clean(n.Wait), clean(n.Question)
	for i, o := range n.Options {
		n.Options[i] = clean(o)
	}
}

// taskQuestion gives n the first question of task t that waits for your
// answer, when the task waits on its questions: not one asked of someone
// else in Jira. Who is asked is unknown while asks.json does not read: n
// then has no question, never one that is another's to answer.
func (e *Engine) taskQuestion(ctx context.Context, t registry.Task, n *alertspool.Need) {
	if !waitsOnQuestions(t) || !waitsOnYou(t) {
		return
	}
	open, err := openQuestionsOf(ctx, e.reg, t)
	if err != nil {
		return // the page names the task without it
	}
	asks, err := e.readAsks(t.ID)
	if err != nil {
		return
	}
	recs, _ := readProvisional(e.d.Layout.FactoryTaskDir(t.ID)) // unread: every open question holds the task (holding)
	for _, q := range holdingQuestions(e.cfg, t, open, recs) {
		if _, asked := asks[QuestionKey(q.Text)]; asked {
			continue
		}
		if n.Questions++; n.Questions > 1 {
			continue
		}
		n.Question, n.QuestionID, n.QuestionRevision = q.Text, q.ID, q.Revision
		for _, o := range q.Options {
			n.Options = append(n.Options, o.Label)
		}
		if q.Recommended >= 0 {
			n.Recommended = new(q.Recommended)
		}
	}
}

// CallNeed gives n the first call of card, a PR's call card (nil: none), as
// the card asks it: the question of the fixer's details, else the fixer's
// own words, its options, and the revision an answer binds to.
func CallNeed(card *tui.QuestionCard, n *alertspool.Need) {
	if card == nil || len(card.Questions) == 0 {
		return
	}
	q := card.Questions[0]
	n.Questions, n.QuestionID, n.QuestionRevision = len(card.Questions), q.Thread, card.Revision
	n.Question = q.Text
	if q.Context != "" {
		words := q.Context
		if card.Calls != nil {
			words = strings.TrimPrefix(words, card.Calls.Fixer+": ")
		}
		n.Question += ": " + words
	}
	if q.Detail != nil {
		n.Question = q.Detail.Question
		if q.Item == "" && q.Detail.Pick > 0 {
			n.Recommended = new(q.Detail.Pick - 1)
		}
	}
	for _, o := range q.Options {
		if !o.Own {
			n.Options = append(n.Options, o.Label)
		}
	}
}

package factory

// needs-factory.json of the alert spool (alertspool.PutNeeds): what waits
// on you, in words, for the watcher of a machine where no toast reaches
// you. It is needs.json's list (needsOf), its first items with what a page
// needs beside their key: the whole title, the first open question with its
// options, the ticket's or the PR's page and the command that opens the
// wait's card over SSH. Its texts are a ticket's, a PR's and the agents', so
// they are scrubbed of secrets here, and cleaned and capped by the spool.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/scrub"
)

// spoolNeedsFile has the spool's needs-factory.json hold items, what waits
// on you of tasks. The write runs off the tick (alertspool.PutNeeds), and
// none does while nothing changed.
func (e *Engine) spoolNeedsFile(ctx context.Context, tasks []registry.Task, items []NeedItem) {
	if !e.d.Alerts.On() || e.needsSpooled == nil || *e.needsSpooled != len(items) {
		return // the count's record is not in place: it is tried again on the next tick
	}
	n := alertspool.Needs{At: e.now(), Count: len(items)}
	byID := tasksByID(tasks)
	first := items[:min(len(items), alertspool.MaxNeeds)]
	titles := e.needTitles(ctx, first)
	for _, it := range first {
		n.Items = append(n.Items, e.spoolNeed(ctx, byID, titles, it))
	}
	e.d.Alerts.PutNeeds(e.log, n, e.needsSpooledAt)
}

// needTitles are the titles of the PRs items name, as magnum's registry
// keeps them; one it does not answer for has none.
func (e *Engine) needTitles(ctx context.Context, items []NeedItem) map[PRRef]string {
	var refs []PRRef
	for _, it := range items {
		if it.Task == 0 && it.PRKey() != "" {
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
	out := make(map[PRRef]string, len(states))
	for ref, st := range states {
		out[ref] = st.Title
	}
	return out
}

// spoolNeed is it as needs-factory.json has it.
func (e *Engine) spoolNeed(ctx context.Context, byID map[int64]registry.Task, titles map[PRRef]string, it NeedItem) alertspool.Need {
	name, _ := it.Parts()
	n := alertspool.Need{KeyID: it.Key, Kind: it.Kind, Wait: it.Wait, Key: name, Title: it.Topic, Task: it.Task, Repo: it.Repo, PR: it.PR,
		Since: it.Since, Command: alertspool.OpenCommand(alertspool.ScreenFactory, it.Key)}
	t, known := byID[it.Task]
	switch {
	case known:
		n.Key, n.Title, n.URL = TaskKey(t), needyou.Title(t.Title, t.JiraKey), (&screen{cfg: e.cfg}).issueURL(t)
		e.taskQuestion(ctx, t, &n)
	case it.PRKey() != "":
		n.Key, n.Title = it.PRKey(), needyou.Title(titles[PRRef{Repo: it.Repo, Number: it.PR}])
		if it.Key == it.PRKey() { // not its staging QA's wait
			e.callQuestion(ctx, &n)
		}
	case it.Kind == NeedFactory:
		n.Key = "factory"
		_, n.Title, _ = strings.Cut(it.Words, waitsYou+": ") // a blocker's words are all it has to say
	}
	if n.URL == "" && it.PRKey() != "" {
		n.URL = fmt.Sprintf("https://github.com/%s/pull/%d", it.Repo, it.PR)
	}
	n.Title, n.Question = scrub.Text(n.Title), scrub.Text(n.Question)
	for i, o := range n.Options {
		n.Options[i] = scrub.Text(o)
	}
	return n
}

// taskQuestion gives n the first question of task t that waits for your
// answer, when the task waits on its questions: not one asked of someone
// else in Jira.
func (e *Engine) taskQuestion(ctx context.Context, t registry.Task, n *alertspool.Need) {
	if !waitsOnQuestions(t) || !waitsOnYou(t) {
		return
	}
	open, err := openQuestionsOf(ctx, e.reg, t)
	if err != nil {
		return // the page names the task without it
	}
	open = e.holding(t, open)
	asks, err := e.readAsks(t.ID)
	if err != nil {
		asks = nil
	}
	for _, q := range open {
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

// callQuestion gives n, a PR the fix lane holds for you, the first of the
// calls its fixers left you, as its call card asks it: the question of the
// fixer's details, else the fixer's own words.
func (e *Engine) callQuestion(ctx context.Context, n *alertspool.Need) {
	w, err := e.reg.PRWorkOf(ctx, n.Repo, n.PR)
	if err != nil || w.Phase != registry.PRWorkHeld {
		return
	}
	l, ok, err := e.readLoop(w)
	if err != nil || !ok || l.Attention == nil || !l.Attention.Lifted.IsZero() {
		return
	}
	answered := l.state().AnsweredSet()
	for _, entry := range fixwork.LoopEntries(l.Carried, l.NeedsYou, l.Report, l.Details) {
		c, _ := fixwork.ReadNeedsYouEntry(entry.Entry)
		if answered[c.ID] {
			continue
		}
		if n.Questions++; n.Questions > 1 {
			continue
		}
		callNeed(entry, c, n)
	}
}

// callNeed gives n the call of entry, whose comment is c's.
func callNeed(entry fixwork.LoopEntry, c fixwork.NeedsYouEntry, n *alertspool.Need) {
	words, options, authors := callWords(entry.Entry)
	n.QuestionID, _ = strconv.ParseInt(c.ID, 10, 64) // 0, no id, for a call without a comment
	if d := callDetail(entry.Details, c.ID, words, options, authors); d != nil {
		n.Question = d.Question
		for _, o := range d.Options {
			n.Options = append(n.Options, o.Title)
		}
		if d.Pick > 0 {
			n.Recommended = new(d.Pick - 1)
		}
		return
	}
	item := fixerItem(entry, "", nil)
	n.Question, n.Options = item.Title, options
	if item.Words != "" {
		n.Question += ": " + item.Words
	}
}

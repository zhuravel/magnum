package tui

// The call card (QuestionCard.Calls): the decision calls a PR's fixer left
// you, each a question of the card the factory builds (its
// screen_calls.go), answered as the task's questions are (1-9 the fixer's
// options, your own words, won't fix with your reason) and kept by thread,
// not by question text, since two calls can say the same. Its recap shows
// each reply exactly as it will be posted, as you, in its thread; enter
// asks the PR's daemon for its plan of `magnum fix --decide` (a dry run),
// whose words go up as the y/N, and y posts the replies, bound to that plan
// (factory_actions.go's DecideAsked). b opens a call's thread and e the
// fixer's report, asking nothing; d marks what the fixer left done on
// GitHub, as the board's d; T talks about the calls with the PR's call
// liaison, which posts a reply only on your yes in its pane. Nothing of the
// fixer's words is acted on: the screen draws them, and only the reply you
// picked or typed goes out.

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// batchKey is what a batch keeps the answer of question q by: its text, or
// on a call card its thread (two calls can have one text), or an item's key
// (read, with no reply: itemSeen).
func batchKey(q CardQuestion) string {
	if q.Item != "" {
		return "item " + q.Item
	}
	if q.Thread != 0 {
		return "thread " + strconv.FormatInt(q.Thread, 10)
	}
	return q.Text
}

// optionAnswer is what option o of card c answers: on a call card its
// reply cleaned, which the recap shows exactly as it is posted (its words
// whole, as the card draws them; for a call drawn in parts, its title and
// its words, detailReply), else what it sends (optionSends).
func optionAnswer(c *QuestionCard, o CardOption) string {
	if c != nil && c.Calls != nil {
		return cleanText(optionSends(o))
	}
	return optionSends(o)
}

// callCard reports whether the card of the open view is a call card.
func (m factoryModel) callCard() bool {
	c := m.data.Cards[m.task].Question
	return c != nil && c.Calls != nil
}

// callReplyLabel is the typed line's label on a call card: your reason
// after "Won't fix: " for an option with a Lead, else your own reply.
func callReplyLabel(o CardOption) string {
	if o.Lead != "" {
		return "Why won't you fix it · enter takes it · esc drops it"
	}
	return "Your reply · enter takes it · esc drops it"
}

// openThread is b on a call card: the call's thread on GitHub in the
// browser, asking nothing, as the board's b opens a PR.
func (m *factoryModel) openThread(q CardQuestion) tea.Cmd {
	switch {
	case m.act == nil:
		return m.note(noActions)
	case q.URL == "":
		return m.note("no link of this call's thread")
	}
	act, url, key := m.act, q.URL, m.taskKey(m.task)
	return m.bar.start("Open the thread of "+key+"'s call in the browser", func(ctx context.Context) (ActionResult, error) {
		if err := act.OpenBrowser(ctx, url); err != nil {
			return ActionResult{}, err
		}
		return ActionResult{Text: "opened the thread of " + key + "'s call: " + url}, nil
	})
}

// callHints are the key hints of call card c's question q: the options,
// the mark, the files view of a call drawn in parts, the thread, the
// fixer's report (its name, the fixer's), the talk, done on GitHub and
// back. An item (CardQuestion.Item) has no option and no mark: enter goes
// on to the next.
func callHints(c QuestionCard, q CardQuestion) []hint {
	var hs []hint
	switch n := len(q.Options); {
	case q.Item != "":
	case n == 1:
		hs = append(hs, hint{"1", "pick"})
	case n > 1:
		hs = append(hs, hint{fmt.Sprintf("1-%d", n), "pick"})
	}
	if q.Item != "" {
		hs = append(hs, hint{"enter", "next"})
	} else {
		hs = append(hs, hint{"j k", "move"}, hint{"enter", "take"})
	}
	if drawnDetail(q) != nil {
		hs = append(hs, hint{filesKey, "files"})
	}
	if q.URL != "" {
		hs = append(hs, hint{"b", "thread"})
	}
	if c.Calls != nil && c.Calls.Fixer != "" {
		hs = append(hs, hint{reportKey, c.Calls.Fixer + ".md"})
	}
	return append(append(hs, callActHints(c)...), hint{"esc", "back"})
}

// callActHints are the talk and done hints of call card c: none on a card
// magnum has not raised yet (CardCalls.Unraised), which refuses both.
func callActHints(c QuestionCard) []hint {
	if unraised(c) {
		return nil
	}
	return []hint{{"T", "talk"}, {"d", "done on GitHub"}}
}

// unraised reports whether call card c is one magnum has not raised yet
// (CardCalls.Unraised).
func unraised(c QuestionCard) bool { return c.Calls != nil && c.Calls.Unraised }

// unraisedNote is d's and T's words on a card magnum has not raised yet.
const unraisedNote = "d and T wait until magnum holds the fixer's attention on this PR: it refuses both until then"

// callRecapHints are the key hints of call card c's recap: of items alone
// (onlyItems), with no reply to post, a digit reads one again.
func callRecapHints(c QuestionCard) []hint {
	n := len(c.Questions)
	pick := "1"
	if n > 1 {
		pick = fmt.Sprintf("1-%d", n)
	}
	hs := []hint{{"enter", "plans the post"}, {pick, "change a reply"}}
	if onlyItems(c) {
		hs = []hint{{pick, "read one again"}}
	}
	return append(append(hs, callActHints(c)...), hint{"esc", "back"})
}

// callDoneKey is d on call card c and its recap: mark what the fixer left
// done (doneKey), but on a card magnum has not raised yet, which refuses it.
func (m *factoryModel) callDoneKey(c QuestionCard) tea.Cmd {
	if unraised(c) {
		return m.note(unraisedNote)
	}
	r, _ := m.row(m.task)
	return m.doneKey(r, followDone)
}

// callTalkKey is T on call card c and its recap (a card magnum has not
// raised yet refuses it, saying why): talk about the calls of
// its PR with the PR's call liaison (y/N), as `magnum factory talk
// <owner/name#N>`; y starts it or finds it and steps into its pane. The
// card stays, its replies kept: the liaison posts a reply only on your yes
// in its own pane.
func (m *factoryModel) callTalkKey(c QuestionCard) tea.Cmd {
	switch {
	case unraised(c):
		return m.note(unraisedNote)
	case c.Calls == nil || c.Calls.Ref == "":
		return m.note("T talks about a PR's calls: this card names no PR")
	case m.act == nil:
		return m.note(noActions)
	}
	act, ref, task := m.act, c.Calls.Ref, m.task
	was := m.bar.asking
	cmd := m.ask(&factoryFollow{kind: followTask, task: task}, onRow(task, "talk"),
		"Talk about the calls of "+ref+"? It starts one Claude agent for this PR in the factory's session, or finds the one "+
			"already there; it posts a reply only on your yes in its pane",
		func(ctx context.Context) (ActionResult, error) { return act.TalkPR(ctx, ref) })
	if q := m.bar.asking; was == nil && q != nil {
		q.label, q.wrap = "Talk about the calls of "+ref, true
	}
	return cmd
}

// callWhere is the title line's words of call cur of card c: the call
// alone, or its place among them. The call's priority and place are the
// card's, under its question.
func callWhere(c QuestionCard, cur int) string {
	noun := "call"
	if c.Questions[cur].Item != "" {
		noun = "item"
	}
	if n := len(c.Questions); n > 1 {
		return fmt.Sprintf("%s %d of %d", noun, cur+1, n)
	}
	if noun == "item" {
		return "the fixer left you an item"
	}
	return "the fixer left you a call"
}

// onlyItems reports whether call card c holds items alone
// (CardQuestion.Item): no reply of yours goes out from it.
func onlyItems(c QuestionCard) bool {
	return !slices.ContainsFunc(c.Questions, func(q CardQuestion) bool { return q.Item == "" })
}

// itemsNote is the footer's words on call card c of items alone, whose
// recap has no reply to post: d is named only where magnum takes it.
func itemsNote(c QuestionCard) string {
	words := "no reply goes out for the fixer's items: do them on GitHub or in the code"
	if unraised(c) {
		return words
	}
	return words + ", then d marks what the fixer left done"
}

// callRecapSummary is the paragraph under a call card's replies: what goes
// out when you send them, as you, and who builds them.
func callRecapSummary(c QuestionCard, replies int) string {
	if replies == 0 {
		return ""
	}
	fixer := "the fixer"
	if c.Calls != nil && c.Calls.Fixer != "" {
		fixer = c.Calls.Fixer
	}
	if replies == 1 {
		return "When you send: 1 reply goes out as you in its thread, and " + fixer +
			" builds it: the fix, or the won't-fix reply you chose."
	}
	return fmt.Sprintf("When you send: %d replies go out as you in their threads, and %s builds them: "+
		"the fix, or the won't-fix reply you chose.", replies, fixer)
}

// callReplies counts the replies of a call card's batch that go out.
func callReplies(qs []CardQuestion) int {
	n := 0
	for _, q := range qs {
		if q.Answer != "" && !q.sent {
			n++
		}
	}
	return n
}

// callFacts is the facts line of call card c: the PR's title, when the
// fixer left the calls, and that its fixer starts after your y.
func (p *cardPainter) callFacts(c QuestionCard) string {
	left := ""
	if !c.Asked.IsZero() {
		left = "left " + agoText(p.now.Sub(c.Asked))
	}
	fixer := "the fixer"
	if c.Calls.Fixer != "" {
		fixer = c.Calls.Fixer
	}
	if onlyItems(c) {
		return p.factsLine(c.Title, left, "yours to do: no reply goes out")
	}
	return p.factsLine(c.Title, left, fixer+" starts after your y")
}

// trimCallAnswer is a typed reply of a call card: your words after the
// option's lead, if it has one.
func trimCallAnswer(o CardOption, text string) string {
	if o.Lead == "" {
		return text
	}
	return o.Lead + strings.TrimSpace(text)
}

// CallReply is a reply of a call card that goes out as you: the thread
// (the id of its first comment) and the reply's words.
type CallReply struct {
	Thread int64
	Text   string
}

// DecideAsked is what a call card's y/N binds the post of its replies to:
// the factory's plan of them (FixDecidePlan's Decide), its Ref and Kind as
// the factory daemon gave them (the screen never fills them: the factory
// refuses a y that names another PR or kind, or neither), the PR's head,
// the threads in reply order and when it planned them; the factory refuses
// the post when they moved, or after ten minutes. Magnum's plan binds
// nothing (nil), as `magnum fix --decide` on a terminal.
type DecideAsked struct {
	Ref, Kind, Head string
	Threads         []int64
	At              time.Time
}

// callFollow is what the post of call card c's replies sends and does
// after: its replies, in the card's order, each reply of the batch that
// the factory does not have, and their follow (followAnswer: the posted
// replies leave the batch and the card leaves, as a task's answers do),
// whose sent are the replies by their batch key. An item you read
// (itemSeen) sends nothing: no reply answers it.
func (m factoryModel) callFollow(c QuestionCard) ([]CallReply, *factoryFollow) {
	answers, _ := m.batchOf(c)
	f := &factoryFollow{kind: followAnswer, task: m.task, rev: c.Revision, sent: map[string]string{}, sentNeedless: map[string]string{}}
	var replies []CallReply
	for i, q := range c.Questions {
		if text, ok := answers[i]; ok && q.Item == "" {
			replies = append(replies, CallReply{Thread: q.Thread, Text: text})
			f.sent[batchKey(q)] = text
		}
	}
	return replies, f
}

// repliesStand reports whether plan question q may go up on the open call
// card: a plan of replies (followAnswer, as every plan of a call card's
// recap is) goes up only on a call card (not on the task's own questions,
// which took the slot back), and a plan of other replies than its recap's
// now (you changed one while it ran) never does, and enter plans them
// anew. Any other plan stands.
func (m factoryModel) repliesStand(q *factoryQuestion) bool {
	if q.follow == nil || q.follow.kind != followAnswer {
		return true
	}
	c, ok := m.questionCard()
	if !ok || c.Calls == nil {
		return false
	}
	_, f := m.callFollow(c)
	return maps.Equal(f.sent, q.follow.sent)
}

// planReplies is enter on a call card's recap (S5): the plan of
// `magnum fix --decide` with the recap's replies, from the daemon that
// fixes the PR (FixDecidePlan, a dry run that posts nothing), whose words
// go up as the y/N, wrapped; y posts the same replies in the same order
// (FixDecide), bound to the factory's plan (nil for magnum's). A plan of
// these replies held since it answered away from the recap goes up
// instead; one of other replies is dropped and they are planned anew. The
// y's end is followed: the replies posted leave the batch and the card.
func (m *factoryModel) planReplies(c QuestionCard) tea.Cmd {
	replies, f := m.callFollow(c)
	task, ref, key := m.task, c.Calls.Ref, cleanText(c.TaskKey)
	switch {
	case len(replies) == 0 && onlyItems(c):
		return m.note(itemsNote(c))
	case len(replies) == 0:
		return m.note("no reply to post: answer a call first")
	}
	if i := m.bar.heldOf(&planOf{row: task, key: "enter"}); i >= 0 && !maps.Equal(m.bar.held[i].q.follow.sent, f.sent) {
		m.bar.log.endPlan(m.bar.unhold(i).q.logID, "dropped, you changed the replies") // a plan of other replies: these are planned anew
	}
	if cmd, held := m.raiseHeldPlan(task, "enter", ""); held {
		return cmd
	}
	if m.act == nil {
		return m.note(noActions)
	}
	act := m.act
	return m.bar.startOn(planOn(task, "enter"), "Plan your replies on "+key, func(ctx context.Context) (ActionResult, error) {
		res, err := act.FixDecidePlan(ctx, ref, replies)
		if err == nil && res.Ask != "" {
			asked := res.Decide
			res.nextFactory = &factoryQuestion{sentence: res.Ask, label: "Post your replies on " + key, wrap: true, follow: f,
				plan: &planOf{row: task, view: fvRecap, key: "enter", name: key, ref: ref},
				run:  func(ctx context.Context) (ActionResult, error) { return act.FixDecide(ctx, ref, replies, asked) }}
		}
		return res, err
	})
}

// doneKey is d on row r (home's, your PR's card, a call card and its
// recap): `magnum fix --done` on its PR as the board's d (actFixDone),
// with the board's refusals and question ("Mark what the fixer left on
// #4602 done: back to reviewed at a1b2c3d, no review runs?") over the
// facts magnum's registry has of it, and on y FixDone with the digest of
// the attention the screen read (seen), which the command checks: one
// that changed since is refused, nothing done. An attention the factory
// kept (FactoryPR.KeptAttention), which magnum's row does not hold, is
// taken whatever magnum's state of the PR, its question naming it whole
// and seen its digest (FactoryPRFacts.AttentionSum). With those facts unread, d
// refuses and asks nothing: a seen of "" would be refused anyway. follow
// is what its success does: followPR (a walked card leaves), or followDone
// on a call card, whose replies not posted are dropped as it leaves.
func (m *factoryModel) doneKey(r FactoryRow, follow factoryFollowKind) tea.Cmd {
	switch {
	case r.PR == nil:
		return m.note("d acts on a PR in magnum's registry: " + m.taskKey(cmp.Or(r.ID, m.task)) + " has none there")
	case r.PR.Facts == nil:
		return m.note("magnum's record of " + prLabel(r) + " is not read: ctrl+r reads it again")
	}
	row := m.prActRow(r, true)
	if why := actionRefusal(actFixDone, row); why != "" {
		return m.note(why)
	}
	act, ref, seen := m.act, row.ref, row.seen
	cmd := m.ask(&factoryFollow{kind: follow, task: r.ID}, onRow(r.ID, "done mark"), actionQuestion(actFixDone, row), func(ctx context.Context) (ActionResult, error) {
		return act.FixDone(ctx, ref, seen)
	})
	if row.kept != "" && m.bar.asking != nil { // a kept attention is named whole, since y lifts all it says (the board's rowAction)
		m.bar.asking.wrap = true
	}
	return cmd
}

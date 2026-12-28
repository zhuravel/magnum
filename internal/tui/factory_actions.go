package tui

// The factory screen's own action bar (spec 13.2): the y/N question before an
// action, the one action in flight, the footer line with its outcome, and the
// action log every outcome goes to. It is a narrow adapter beside the board's
// actionBar, not a change of it: the live board and dashboard keep their
// lifecycle (actions.go, confirm.go) as it is.
//
// The bar knows no factory request, only closures. The screen asks a question
// with the closure that does the work, forwards its keys and the bar's
// messages, and draws view in its footer:
//
//	cmd := bar.ask("Push PR-12301's branch and open the PR?", func(ctx context.Context) (ActionResult, error) { ... })
//	cmd, taken := bar.key(msg)    // in Update, for a key press, before the screen's own keys
//	cmd, taken := bar.update(msg) // in Update, for the messages the bar sent itself
//	cmd := bar.start(label, run)  // an action that asks nothing (o: step into the pane)
//	bar.drop()                    // the screen quits: a question up is dropped, and nothing runs after
//
// The bar follows no request: it logs an action's text and error, never the
// Requests an ActionResult names, which only the board's actionBar re-reads.
// f, F, K and o on a PR's row run the board's own code, which names the
// requests it queued; their text already says the daemon's answer, or how to
// follow a request still pending, and a logged request nothing re-reads would
// say "no answer yet" for good.

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// factoryAction is the work a question stands for. It runs on the bar's
// context, so it stops when the screen closes; its outcome goes to the log
// either way.
type factoryAction func(ctx context.Context) (ActionResult, error)

type (
	// factoryDoneMsg is the end of the action in flight, for the bar's footer
	// line. The log already has it: the action's command writes it there
	// itself, so a screen that quit before the message arrived loses nothing.
	factoryDoneMsg struct {
		label, text string
		link        string // the page the text is a link to (ActionResult.Link)
		err         error
		next        *factoryQuestion // the y/N the action's result asks before its next step (ActionResult.nextFactory)
		logID       int64            // the action's entry in the log: a plan's, which says what became of the plan
		queued      int64            // a request of magnum's the action left pending (firstPending); 0 for none
		failed      int64            // a request of magnum's the action had answered failed (firstFailed); 0 for none
		refused     bool             // a daemon refused the action (refusedBy); a failure without it failed
	}
	// factoryExpireMsg ends the footer note numbered seq, unless a newer note
	// replaced it.
	factoryExpireMsg struct{ seq int }
)

// factoryFlashKind says how the footer line is drawn; each kind also reads
// as such in its words ("wait:", "cancelled", "failed:").
type factoryFlashKind int

const (
	factoryFlashDone   factoryFlashKind = iota // a finished action: green
	factoryFlashNote                           // a cancelled question: dim
	factoryFlashWait                           // a refused question: yellow
	factoryFlashFailed                         // a failed action: red, stays until a key
)

// factoryQuestion is the question waiting for y/N.
type factoryQuestion struct {
	sentence string // as the bar asks it, ending in "?"
	label    string // the action's name in the footer and the log: the sentence without its "?"
	run      factoryAction
	// wrap: the question wraps over the footer's lines instead of being
	// cut at the screen's edge, as the board's pendingAction.wrap, since y
	// answers all it names: a staging deploy's migrations and its warning.
	wrap bool
	// plan says which row's plan the question is the next step of (E's
	// staging deploy, P's merge of the parent, a call card's replies), and
	// at when the plan answered, by the screen's clock: past heldPlanFor its
	// y sends nothing. nil for any other question.
	plan *planOf
	at   time.Time
	// follow is what the screen does when the y's action ends (a call
	// card's replies posted leave their card: followAnswer), set as the
	// screen's asked whenever the plan's question goes up; nil for none.
	follow *factoryFollow
	// logID is the plan's own run's entry in the action log, which says
	// the plan waits for your y until the y or the drop (ActionLog.endPlan).
	logID int64
	// on is the row the y's action is of, for the row's mark while it runs
	// and after it (factory_marks.go); nil for none.
	on *rowAction
}

// planOf is the row a plan's question belongs to: the row's id
// (FactoryRow.ID), the view its key was pressed on (home, or the row's
// card), the key that planned it (E or P), the row's name for its PR and
// the PR's reference.
type planOf struct {
	row            int64
	view           factoryView
	key, name, ref string
}

// heldPlan is a plan's question that answered away from where its key was
// pressed (its at says when): it waits for its key on its row
// (factoryBar.raiseHeld), and the screen drops it once it cannot wait any
// more (factoryModel.dropHeld).
type heldPlan struct{ q *factoryQuestion }

// factoryBar is the action state the factory screen embeds. One action runs
// at a time, in the background: the screen's navigation keys keep working
// while it runs, and only a new question is refused.
type factoryBar struct {
	ctx context.Context // the screen's: it ends when the screen closes
	log *ActionLog
	now func() time.Time // read on the screen's turn only (key, start), never on an action's goroutine
	// tick schedules the end of a note, as the screens' Tick does (tea.Tick):
	// its command answers with the bar's own message.
	tick func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
	st   styles

	asking    *factoryQuestion // the question awaiting y/N
	choose    *stagingChoice   // E's chooser of a PR's staging envs, before its plan (staging_key.go); nil when none is up
	chooseRow int64            // the row the chooser is of (FactoryRow.ID)
	busy      string           // the label of the action in flight
	dropped   bool             // the screen quits: no question is asked or answered any more
	// held are the plans' questions (E's, P's) that answered away from
	// their rows, oldest first, one per row and key: none comes up by
	// itself, only by its key on its row (raiseHeld), so no y/N appears
	// that the operator did not ask for there. The rule says they wait
	// (heldMarker) while it has nothing else to say.
	held []heldPlan
	// busyOn is the row of the action in flight and busyAt when it started,
	// for the row's mark and its timer; nil for an action of no row's.
	// notes are the marks the screen's actions left on their rows (a plan
	// dropped, an action refused or left queued), each for rowNoteFor
	// (factory_marks.go).
	busyOn *rowAction
	busyAt time.Time
	notes  map[int64]rowNote

	flash     string
	flashKind factoryFlashKind
	flashLink string // the page the note is a link to, which stays until a key; "" for none
	flashSeq  int
}

func newFactoryBar(ctx context.Context, log *ActionLog, now func() time.Time, tick func(time.Duration, func(time.Time) tea.Msg) tea.Cmd) factoryBar {
	if ctx == nil { // an action never runs on a nil context
		ctx = context.Background()
	}
	if log == nil {
		log = NewActionLog()
	}
	if now == nil {
		now = time.Now
	}
	if tick == nil {
		tick = tea.Tick
	}
	return factoryBar{ctx: ctx, log: log, now: now, tick: tick, st: newStyles(true)}
}

// drop is the screen quitting: a question up is dropped unanswered, and the
// bar asks, answers and starts nothing after, so a y queued behind ctrl+c
// never starts a push. An action already running ends with the screen's
// context, and the log keeps its outcome.
func (b *factoryBar) drop() {
	b.asking, b.choose, b.held, b.dropped = nil, nil, nil, true
}

// hold keeps q, a plan's question, for its key on its row: one per row and
// key, a newer one in place of an older, oldest first. A plan that just
// answered takes the time now; one held again after it was up (a key not
// y, n or esc, a refresh) keeps the time its plan answered, so its 10
// minutes run on.
func (b *factoryBar) hold(q *factoryQuestion) {
	if i := b.heldOf(q.plan); i >= 0 {
		b.held = slices.Delete(b.held, i, i+1)
	}
	if q.at.IsZero() {
		q.at = b.now().Round(0) // the wall clock's: the monotonic one stops while the Mac sleeps
	}
	i := slices.IndexFunc(b.held, func(h heldPlan) bool { return h.q.at.After(q.at) })
	if i < 0 {
		i = len(b.held)
	}
	b.held = slices.Insert(b.held, i, heldPlan{q: q})
}

// unhold takes held plan i off the list, and gives it back.
func (b *factoryBar) unhold(i int) heldPlan {
	h := b.held[i]
	b.held = slices.Delete(b.held, i, i+1)
	if len(b.held) == 0 {
		b.held = nil
	}
	return h
}

// heldOf is the index of the held plan of p's row and key; -1 for none.
func (b *factoryBar) heldOf(p *planOf) int {
	if p == nil {
		return -1
	}
	return slices.IndexFunc(b.held, func(h heldPlan) bool {
		return h.q.plan != nil && h.q.plan.row == p.row && h.q.plan.key == p.key
	})
}

// raiseHeld puts up the held question of row's plan by key, for y/N, as
// ask puts a question up (a failure kept in the footer stays beside it),
// and reports whether there was one to put up. It puts none up while
// another question, the chooser or an action holds the bar.
func (b *factoryBar) raiseHeld(row int64, key string) bool {
	i := b.heldOf(&planOf{row: row, key: key})
	if i < 0 || b.dropped || b.asking != nil || b.choose != nil || b.busy != "" {
		return false
	}
	b.asking = b.unhold(i).q
	if b.flashKind != factoryFlashFailed {
		b.flash = ""
	}
	return true
}

// heldMarker is the rule's word of the held plans: the oldest's row and
// the key that asks it where that key works ("plan of PR-12345 ready: E on
// its row asks"; P on home alone), and how many more; "" for none.
func (b *factoryBar) heldMarker() string {
	if len(b.held) == 0 {
		return ""
	}
	p := b.held[0].q.plan
	text := "plan of " + p.name + " ready: " + heldKeyWhere(p) + " asks"
	if n := len(b.held) - 1; n > 0 {
		text += " (+" + strconv.Itoa(n) + " more)"
	}
	return text
}

// heldKeyWhere is the key of plan p's question and where it works: E on
// its row (home's or its card), P on its row on home, enter on the recap
// of the call card whose replies it plans.
func heldKeyWhere(p *planOf) string {
	switch {
	case p == nil:
		return "its key"
	case p.key == "P":
		return "P on its row on home"
	case p.key == "enter":
		return "enter on its recap"
	}
	return p.key + " on its row"
}

// planDropText is the words of plan question q taken off the screen (verb:
// dropped, taken down) for why.
func planDropText(q *factoryQuestion, verb, why string) string {
	return q.label + ": " + verb + ", " + why + "; nothing was run (" + heldKeyWhere(q.plan) + " plans again)"
}

// dropPlan is plan question q taken off the screen for good (verb:
// dropped, taken down) for why: the action log gets its words, the plan's
// own run there says so (ActionLog.endPlan), and its row says the plan was
// dropped for rowNoteFor. It returns the words, for the footer.
func (b *factoryBar) dropPlan(q *factoryQuestion, verb, why string) string {
	text := planDropText(q, verb, why)
	b.log.add(logEntry{at: b.now(), what: q.label, text: text})
	b.log.endPlan(q.logID, verb+", "+why)
	if p := q.plan; p != nil {
		b.noteRow(p.row, droppedMark(p.key, b.now()))
	}
	return text
}

// dropHeldNote is the note of held plan h dropped for why: in the action
// log always, and in the footer only while it says nothing else, so it
// never takes the place of another action's outcome or failure.
func (b *factoryBar) dropHeldNote(h heldPlan, why string) tea.Cmd {
	text := b.dropPlan(h.q, "dropped", why)
	if b.flash != "" {
		return nil
	}
	return b.show(text, factoryFlashNote)
}

// planTooOld reports whether q is a plan's question whose plan answered
// heldPlanFor or longer before now, by the wall clock (a Mac's sleep
// counts, which the monotonic reading leaves out): its y sends nothing.
func planTooOld(q *factoryQuestion, now time.Time) bool {
	return q != nil && q.plan != nil && !q.at.IsZero() && now.Round(0).Sub(q.at.Round(0)) >= heldPlanFor
}

// takeDownOld takes down a plan's question that is up past heldPlanFor
// since its plan answered (takeDown).
func (b *factoryBar) takeDownOld() tea.Cmd {
	q := b.asking
	if !planTooOld(q, b.now()) {
		return nil
	}
	b.asking = nil
	return b.takeDown(q, false)
}

// takeDown is the note of plan question q taken down past its 10 minutes:
// in the action log always, and in the footer on a key (keyed: the y that
// came too late) or while no failure is kept there, which stays until a
// key.
func (b *factoryBar) takeDown(q *factoryQuestion, keyed bool) tea.Cmd {
	text := b.dropPlan(q, "taken down", heldAgeWords())
	if !keyed && b.flash != "" && b.flashKind == factoryFlashFailed {
		return nil
	}
	return b.show(text, factoryFlashNote)
}

// applyStyles switches the bar to st, once the terminal reports its background.
func (b *factoryBar) applyStyles(st styles) { b.st = st }

// ask puts the y/N question sentence in the footer and holds run for the
// answer. It runs nothing itself: only y or Y answered through key does. While
// an action runs, or another question waits, the new one is refused with a
// note and run is dropped.
//
// A question asked while another waits is dropped without a note: the
// question on the bar is what waits, and it stays drawn.
func (b *factoryBar) ask(sentence string, run factoryAction) tea.Cmd {
	return b.askOn(nil, sentence, run)
}

// askOn is ask for an action on row on (nil: no row's), whose row the y's
// action marks.
func (b *factoryBar) askOn(on *rowAction, sentence string, run factoryAction) tea.Cmd {
	switch {
	case run == nil || b.dropped || b.asking != nil || b.choose != nil:
		return nil
	case b.busy != "":
		return b.show("wait: "+b.busy+" runs", factoryFlashWait)
	}
	sentence = cleanText(sentence)
	label := cmp.Or(strings.TrimSpace(strings.TrimSuffix(sentence, "?")), "action")
	b.asking = &factoryQuestion{sentence: sentence, label: label, run: run, on: on}
	if b.flashKind != factoryFlashFailed { // a failure stays until a key, beside the question on a card
		b.flash = ""
	}
	return nil
}

// dropsPlan reports whether k says no to a plan's question: n (N) and esc
// drop the plan; any other key but y keeps it held.
func dropsPlan(k string) bool { return k == "n" || k == "N" || k == "esc" }

// planConfirmKeys are the keys a plan's question names after its y/N, in
// the forms confirmLineAs tries, the fullest first.
const planConfirmKeys = "y confirms, n or esc drops it, any other key keeps it|y confirms, n or esc drops it"

// key takes a key press. With a question up, y or Y starts its action and
// any other key cancels it, taken true; a plan's question (E's, P's, c's,
// a call card's replies) is dropped only by n or esc, and any other key
// holds it again (it waits for its key on its row, as a plan that answered
// elsewhere does) and is not taken: the screen then handles the key as
// usual, so j and k move. Without a question, taken is false and the
// screen handles the key; a failure kept in the footer is cleared by it
// first.
func (b *factoryBar) key(msg tea.KeyPressMsg) (cmd tea.Cmd, taken bool) {
	q := b.asking
	if q == nil {
		if b.flashKind == factoryFlashFailed || b.flashLink != "" {
			b.flash, b.flashLink = "", ""
		}
		return nil, false
	}
	k := msg.String()
	b.asking = nil
	switch {
	case q.plan != nil && !confirms(k) && !dropsPlan(k):
		b.hold(q)
		return nil, false
	case q.plan != nil && dropsPlan(k):
		return b.show(b.dropPlan(q, "dropped", "you said no"), factoryFlashNote), true
	case !confirms(k):
		return b.show(q.label+": cancelled, nothing was run", factoryFlashNote), true
	case planTooOld(q, b.now()): // the 10 minutes run until y
		return b.takeDown(q, true), true
	}
	if q.plan != nil {
		b.log.endPlan(q.logID, "you said y")
	}
	return b.run(q.label, q.on, q.run), true
}

// cancel takes a question up off the bar, unanswered (a click while it
// waits, a refresh that leaves its card): a plan's is held again, as any
// key but y, n and esc holds it, and nothing is said (the rule's marker
// says it is held); any other is cancelled, with a note. It closes E's
// chooser up too, and reports whether there was a question or a chooser.
func (b *factoryBar) cancel() (tea.Cmd, bool) {
	if c := b.choose; c != nil {
		b.choose = nil
		return b.show("Deploy "+c.label+" to staging: cancelled, nothing was run", factoryFlashNote), true
	}
	if b.asking == nil {
		return nil, false
	}
	q := b.asking
	b.asking = nil
	if q.plan != nil {
		b.hold(q)
		return nil, true
	}
	return b.show(q.label+": cancelled, nothing was run", factoryFlashNote), true
}

// start runs an action that asks nothing (stepping into a pane): at once,
// unless another runs or a question waits; its outcome goes to the footer
// and the log as any other's.
func (b *factoryBar) start(label string, run factoryAction) tea.Cmd {
	return b.startOn(nil, label, run)
}

// startOn is start for an action on row on (nil: no row's: a pane, a page),
// which the row's mark shows while it runs and after it (a plan's own run:
// E's, P's, c's, a call card's replies).
func (b *factoryBar) startOn(on *rowAction, label string, run factoryAction) tea.Cmd {
	switch {
	case run == nil || b.dropped || b.asking != nil || b.choose != nil:
		return nil
	case b.busy != "":
		return b.show("wait: "+b.busy+" runs", factoryFlashWait)
	}
	return b.run(cmp.Or(strings.TrimSpace(cleanText(label)), "action"), on, run)
}

// run starts run in the background, on row on (nil: no row's), whose mark
// it takes: what an earlier action left there is no more. Its time is
// taken here, on the screen's turn: the clock is never read on the
// action's goroutine.
func (b *factoryBar) run(label string, on *rowAction, run factoryAction) tea.Cmd {
	b.busy, b.flash = label, ""
	b.busyOn, b.busyAt = on, b.now()
	if on != nil {
		delete(b.notes, on.row)
	}
	// The command holds copies, not b: the screen's model is copied on every
	// update, and the action ends on its own goroutine.
	ctx, log, at := b.ctx, b.log, b.now()
	return func() tea.Msg {
		res, err := run(ctx)
		e := logEntry{at: at, what: label, text: res.Text} // no reqs: the bar follows none
		switch {
		case err != nil:
			e.err = err.Error()
		case res.nextFactory != nil: // a plan: its question waits for your y, nothing it planned ran
			e.plan = planWaits
		}
		id := log.add(e)
		return factoryDoneMsg{label: label, text: res.Text, link: res.Link, err: err, next: res.nextFactory, logID: id,
			queued: firstPending(res.Requests), failed: firstFailed(res.Requests), refused: err != nil && refusedBy(res)}
	}
}

// update takes the messages the bar sent itself; taken is false for any other.
func (b *factoryBar) update(msg tea.Msg) (cmd tea.Cmd, taken bool) {
	switch msg := msg.(type) {
	case factoryDoneMsg:
		on := b.busyOn
		b.busy, b.busyOn = "", nil
		if msg.err != nil {
			if on != nil {
				m := failureMark(on.noun, msg.refused, b.now())
				if on.plan != "" { // only the plan was asked: nothing it plans ran
					m = planFailureMark(on.plan, msg.refused, b.now())
				}
				if msg.failed != 0 {
					m.req = askRef{AskMagnum, msg.failed}
				}
				b.noteRow(on.row, m)
			}
			return b.show(msg.label+" failed: "+errLine(msg.err), factoryFlashFailed), true
		}
		if msg.next != nil && !b.dropped { // a plan: its question, cleaned (the daemon's words), is held; the screen raises it on its row
			q := *msg.next
			q.sentence, q.label, q.logID = cleanText(q.sentence), cleanText(q.label), msg.logID
			if p := q.plan; p != nil && q.on == nil { // its y's action marks the plan's row
				noun, _ := planWords(p.key)
				q.on = onRow(p.row, noun)
			}
			b.hold(&q)
			if b.flashKind != factoryFlashFailed { // a failure kept in the footer stays until a key, the marker after it
				b.flash = ""
			}
			return nil, true
		}
		switch {
		case on == nil || msg.queued == 0:
		case on.plan != "": // only the plan was asked: no merge, CI fix or post follows its answer
			card := planUnansweredMark(on.plan, AskMagnum, msg.queued, fvTask)
			b.noteRowAt(on.row, planUnansweredMark(on.plan, AskMagnum, msg.queued, fvHome), &card)
		default:
			b.noteRow(on.row, queuedMark(on.noun, msg.queued))
		}
		if msg.link != "" {
			_ = b.show(msg.text, factoryFlashDone) // no end of its own: it stays until a key
			b.flashLink = msg.link
			return copyLink(msg.link), true
		}
		return b.show(cmp.Or(lastLine(msg.text), msg.label+": done"), factoryFlashDone), true
	case factoryExpireMsg:
		if msg.seq == b.flashSeq && b.flashKind != factoryFlashFailed {
			b.flash = ""
		}
		return nil, true
	}
	return nil, false
}

// show puts text in the footer. A failure stays until a key; any other note
// ends flashFor later. text may quote an action's output: its escape
// sequences and control characters are dropped here, once.
func (b *factoryBar) show(text string, kind factoryFlashKind) tea.Cmd {
	b.flash, b.flashKind, b.flashLink = cleanText(text), kind, ""
	b.flashSeq++
	if kind == factoryFlashFailed {
		return nil
	}
	seq := b.flashSeq
	return b.tick(flashFor, func(time.Time) tea.Msg { return factoryExpireMsg{seq: seq} })
}

// view is the footer line in width cells: the question, else E's chooser,
// else the note, else the action in flight; "" when there is none.
func (b *factoryBar) view(width int) string {
	switch {
	case b.asking != nil:
		return b.st.confirmLineAs(b.asking.sentence, b.questionKeys(), width)
	case b.choose != nil:
		return b.choose.line(b.st, width)
	}
	return b.note(width)
}

// askLines are the question's lines in width cells, over at most room
// lines (the board's askLines): one, unless it wraps and does not fit on
// one, "y/N" ending the last; none when no question waits.
func (b *factoryBar) askLines(width, room int) []string {
	if b.asking == nil {
		return nil
	}
	return b.st.askLines(&pendingAction{question: b.asking.sentence, wrap: b.asking.wrap, keys: b.questionKeys()}, width, room)
}

// questionKeys are the keys the question waiting names after its y/N:
// planConfirmKeys for a plan's, "" (confirmKeys) for any other, and when
// none waits.
func (b *factoryBar) questionKeys() string {
	if b.asking != nil && b.asking.plan != nil {
		return planConfirmKeys
	}
	return ""
}

// onlyMarker reports whether the footer would say nothing but the held
// plans' marker: no question, chooser, note or action in flight. Home's
// refresh failure takes the rule then.
func (b *factoryBar) onlyMarker() bool {
	return b.asking == nil && b.choose == nil && b.flash == "" && b.busy == "" && len(b.held) > 0
}

// asksWrapped reports whether the question waiting wraps (factoryQuestion.wrap).
func (b *factoryBar) asksWrapped() bool { return b.asking != nil && b.asking.wrap }

// question is the sentence waiting for y/N; "" when none waits.
func (b *factoryBar) question() string {
	if b.asking == nil {
		return ""
	}
	return b.asking.sentence
}

// note is the footer's note in width cells, else the action in flight,
// else the held plans' marker, without the question: a card draws its
// question in its own footer and this on its rule.
func (b *factoryBar) note(width int) string {
	switch {
	case b.flash != "":
		return b.flashStyle().Render(b.flashFit(width))
	case b.busy != "":
		return b.st.Dim.Render(truncate("busy: "+b.busy+"…", width))
	case len(b.held) > 0:
		return b.st.Warn.Render(truncate(b.heldMarker(), width))
	}
	return ""
}

func (b *factoryBar) flashStyle() lipgloss.Style {
	switch b.flashKind {
	case factoryFlashFailed:
		return b.st.Err
	case factoryFlashWait:
		return b.st.Warn
	case factoryFlashNote:
		return b.st.Dim
	}
	return b.st.OK
}

// flashFit is the note in room cells: whole when it fits, else cut with a
// pointer to the action log, which keeps the whole text (as actionBar's does).
func (b *factoryBar) flashFit(room int) string {
	return linked(b.flashCut(room), b.flashLink)
}

// flashCut is flashFit's text, without its link.
func (b *factoryBar) flashCut(room int) string {
	if room <= 0 || ansi.StringWidth(b.flash) <= room {
		return b.flash
	}
	more := "… (" + logKey + " shows all)"
	if room <= ansi.StringWidth(more)+8 {
		return truncate(b.flash, room)
	}
	return ansi.Truncate(b.flash, room-ansi.StringWidth(more), "") + more
}

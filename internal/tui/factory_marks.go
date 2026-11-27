package tui

// The marks the factory screen's own actions leave on their rows: the
// action in flight, with its timer; a plan that waits for your y; and, for
// rowNoteFor after it, a plan dropped, an action refused, an action left
// queued at magnum. Home draws a row's one mark first in its WAITS ON cell,
// wherever the cursor is, and the task card first on its WAITING FOR line;
// the chips count the plans that wait for a y. The bar keeps them for this
// sitting of the screen. A mark is data apart from where it came from
// (rowMark): marks read from the registries' requests, which survive a
// restart, are weighed beside these by the same pick (pickMark).

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// markKind is a row mark's kind, the most pressing first: a row draws one
// mark, the first of these it has (pickMark).
type markKind int

const (
	markFailed   markKind = iota // an action on the row was refused: red
	markNeedsY                   // a plan of the row waits for your y, held or up: yellow
	markInFlight                 // the action in flight is the row's, with its timer
	markQueued                   // an action on the row was left queued at magnum
	markDropped                  // a plan of the row was dropped: dim
)

// rowMark is a row's mark: its kind and its words, long (home from 140
// columns, and the task card) and short (home at 100 columns).
type rowMark struct {
	kind        markKind
	long, short string
}

// rowNoteFor is how long a refused, queued or dropped mark stays on its
// row: as long as a held plan waits (heldPlanFor).
const rowNoteFor = heldPlanFor

// rowNote is a mark an action left on its row, and when, by the screen's
// wall clock; card is its words on the task card where they differ from
// home's (a key home's mark names that does something else there), nil
// for the same.
type rowNote struct {
	mark rowMark
	card *rowMark
	at   time.Time
}

// rowAction is an action of the screen's on a row, for the row's mark: the
// row (FactoryRow.ID), the action's noun ("deploy", "fix", "review") and,
// for a plan's own run, the key that plans it (E, P, c, enter).
type rowAction struct {
	row  int64
	noun string
	plan string
}

// onRow is the action noun on row; nil for no row (a new task's start).
func onRow(row int64, noun string) *rowAction {
	if row == 0 {
		return nil
	}
	return &rowAction{row: row, noun: noun}
}

// planOn is the own run of the plan key plans on row.
func planOn(row int64, key string) *rowAction {
	noun, _ := planWords(key)
	return &rowAction{row: row, noun: noun, plan: key}
}

// planWords are the noun of what plan key plans (E a deploy, P the merge of
// the parent, c a CI fix, enter on a call card's recap its replies) and the
// words of its drop.
func planWords(key string) (noun, none string) {
	switch key {
	case "E":
		return "deploy", "nothing deployed"
	case "P":
		return "parent merge", "nothing merged"
	case "c":
		return "CI fix", "nothing started"
	case "enter":
		return "replies", "nothing posted"
	}
	return "plan", "nothing ran"
}

// pickMark is the most pressing of ms, the first of the lowest kind; ok is
// false for none.
func pickMark(ms []rowMark) (rowMark, bool) {
	if len(ms) == 0 {
		return rowMark{}, false
	}
	return slices.MinFunc(ms, func(a, b rowMark) int { return int(a.kind) - int(b.kind) }), true
}

// ranClock is how long an action has run, as a timer: "0:14", "12:03".
func ranClock(d time.Duration) string {
	d = max(d, 0)
	return fmt.Sprintf("%d:%02d", int(d/time.Minute), int(d%time.Minute/time.Second))
}

// inFlightMark is the mark of action a in flight for ran: "planning deploy
// 0:14" for a plan's own run, "sending fix 0:02" for any other.
func inFlightMark(a rowAction, ran time.Duration) rowMark {
	verb := "sending"
	if a.plan != "" {
		verb = "planning"
	}
	t := ranClock(ran)
	return rowMark{kind: markInFlight, long: verb + " " + a.noun + " " + t, short: verb + " " + t}
}

// planKeyAt is the key that asks a plan of key again, as a mark drawn at
// where (home, or the task card) names it: E and c on the row and on its
// card, P on its row on home alone, and a call card's replies by enter on
// its recap (heldKeyWhere's words where the bare key does something else
// there: enter on home opens the card).
func planKeyAt(key string, where factoryView) string {
	switch {
	case key == "P" && where != fvHome:
		return heldKeyWhere(&planOf{key: key})
	case key == "enter":
		return heldKeyWhere(&planOf{key: key})
	}
	return key
}

// needsYMark is the mark of a plan of key that waits for your y, drawn at
// where (planKeyAt): "deploy plan ready · E then y", "parent merge plan
// ready · P on its row on home, then y" on a task card.
func needsYMark(key string, where factoryView) rowMark {
	noun, _ := planWords(key)
	k, short := planKeyAt(key, where), key
	if strings.Contains(k, " ") {
		k += ","
	}
	if key == "enter" {
		short = "recap"
	}
	return rowMark{kind: markNeedsY, long: noun + " plan ready · " + k + " then y", short: "plan: " + short + ", y"}
}

// droppedMark is the mark of a plan of key dropped at.
func droppedMark(key string, at time.Time) rowMark {
	noun, none := planWords(key)
	return rowMark{kind: markDropped, long: noun + " plan dropped " + at.Format("15:04") + ", " + none,
		short: "plan dropped " + at.Format("15:04")}
}

// failureMark is the mark of the action noun that failed at: "refused"
// when a daemon refused it (refusedBy), "failed" for any other failure (no
// answer within the wait, no daemon running, a local error); the action
// log says why.
func failureMark(noun string, refused bool, at time.Time) rowMark {
	word := "failed"
	if refused {
		word = "refused"
	}
	return rowMark{kind: markFailed, long: noun + " " + word + " " + at.Format("15:04") + " (" + logKey + " says why)",
		short: word + " " + at.Format("15:04") + " (" + logKey + ")"}
}

// refusedBy reports whether a daemon refused the action res is the result
// of: it says so (ActionResult.Refused, a factory request answered failed),
// or a request of magnum's it sent was answered failed.
func refusedBy(res ActionResult) bool {
	return res.Refused || slices.ContainsFunc(res.Requests, func(q Request) bool { return q.State == RequestFailed })
}

// queuedMark is the mark of the action noun whose request id magnum's
// daemon had not answered when the action ended.
func queuedMark(noun string, id int64) rowMark {
	return rowMark{kind: markQueued, long: fmt.Sprintf("%s queued at magnum (request %d)", noun, id), short: "queued at magnum"}
}

// planUnansweredMark is the mark of a plan of key whose dry run, request
// id, magnum's daemon had not answered when the screen stopped waiting:
// only the plan was asked, so nothing follows its answer (the screen
// follows no request), and its key, as a mark drawn at where names it
// (planKeyAt), plans again.
func planUnansweredMark(key string, id int64, where factoryView) rowMark {
	noun, none := planWords(key)
	return rowMark{kind: markQueued, long: fmt.Sprintf("%s plan unanswered (request %d), %s · %s plans again", noun, id, none,
		planKeyAt(key, where)), short: "plan unanswered"}
}

// firstPending is the id of the first request of reqs still pending; 0 for
// none.
func firstPending(reqs []Request) int64 {
	if i := slices.IndexFunc(reqs, Request.pending); i >= 0 {
		return reqs[i].ID
	}
	return 0
}

// noteRow leaves mark m on row for rowNoteFor, in place of what it had.
func (b *factoryBar) noteRow(row int64, m rowMark) { b.noteRowAt(row, m, nil) }

// noteRowAt is noteRow with card, m's words on the task card (nil: m's).
func (b *factoryBar) noteRowAt(row int64, m rowMark, card *rowMark) {
	if row == 0 {
		return
	}
	if b.notes == nil {
		b.notes = map[int64]rowNote{}
	}
	b.notes[row] = rowNote{mark: m, card: card, at: b.now().Round(0)} // the wall clock's, as a plan's age
}

// pruneNotes forgets the notes rowNoteFor old at now.
func (b *factoryBar) pruneNotes(now time.Time) {
	maps.DeleteFunc(b.notes, func(_ int64, n rowNote) bool { return now.Round(0).Sub(n.at) >= rowNoteFor })
}

// marks are the rows' marks at now, as drawn at where (home, or the task
// card: the keys they name work there), one per row, the most pressing of
// what the bar knows of it (pickMark): a note younger than rowNoteFor, a
// plan held or up, the action in flight with how long it has run.
func (b *factoryBar) marks(now time.Time, where factoryView) map[int64]rowMark {
	by := map[int64][]rowMark{}
	for row, n := range b.notes {
		switch {
		case now.Round(0).Sub(n.at) >= rowNoteFor:
		case n.card != nil && where != fvHome:
			by[row] = append(by[row], *n.card)
		default:
			by[row] = append(by[row], n.mark)
		}
	}
	for _, h := range b.held {
		if p := h.q.plan; p != nil {
			by[p.row] = append(by[p.row], needsYMark(p.key, where))
		}
	}
	if q := b.asking; q != nil && q.plan != nil {
		by[q.plan.row] = append(by[q.plan.row], needsYMark(q.plan.key, where))
	}
	if a := b.busyOn; a != nil {
		by[a.row] = append(by[a.row], inFlightMark(*a, now.Sub(b.busyAt)))
	}
	out := make(map[int64]rowMark, len(by))
	for row, ms := range by {
		out[row], _ = pickMark(ms)
	}
	return out
}

// plansWaiting counts the plans that wait for your y: held, and the one
// whose question is up.
func (b *factoryBar) plansWaiting() int {
	n := len(b.held)
	if b.asking != nil && b.asking.plan != nil {
		n++
	}
	return n
}

// markText is m's words in form, the separator the glyphs' own.
func (g glyphs) markText(m rowMark, form factoryForm) string {
	text := m.long
	if form == formShort {
		text = m.short
	}
	return strings.ReplaceAll(cleanText(text), " · ", g.sep)
}

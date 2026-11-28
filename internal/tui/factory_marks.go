package tui

// The marks on the factory screen's rows: what the screen's own actions
// left there (the action in flight, with its timer; a plan that waits for
// your y; and, for rowNoteFor after it, a plan dropped, an action refused,
// an action left queued at magnum), which the bar keeps for this sitting of
// the screen, and what the daemons hold of the row (savedMarks: its
// requests, FactoryRow.Asks, and its PR's staging deploys), read from their
// registries each frame, which survive a restart. Home draws a row's one
// mark first in its WAITS ON cell, wherever the cursor is, and the task
// card first on its WAITING FOR line; the chips count the plans that wait
// for a y and the requests queued at the daemons. A mark is data apart from
// where it came from (rowMark), and one pick weighs them all (pickMark).

import (
	"cmp"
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
	markFailed    markKind = iota // an action on the row was refused or failed, here or at a daemon: red
	markNeedsYou                  // a staging deploy of the row's PR stopped for you: yellow
	markNeedsY                    // a plan of the row waits for your y, held or up: yellow
	markInFlight                  // the action in flight is the row's, with its timer
	markQueued                    // a request of the row's waits at a daemon
	markDeploying                 // a staging deploy of the row's PR runs
	markDone                      // a request of the row's was answered, a deploy of its PR ended done: green
	markDropped                   // a plan of the row was dropped, or answered with no y after it: dim
)

// rowMark is a row's mark: its kind and its words, long (home from 140
// columns, and the task card) and short (home at 100 columns); the request
// it is of (zero: none), and whether a done is unsure (pushed, no
// deployment confirms it: yellow, not green).
type rowMark struct {
	kind        markKind
	long, short string
	req         askRef
	unsure      bool
}

// askRef names a request at a daemon (AskMagnum, AskFactory): a note of the
// screen's own that names one gives way to the daemons' mark of it, which
// is newer (factoryModel.rowMarks).
type askRef struct {
	daemon string
	id     int64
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
// of: its result says so (ActionResult.Refused), never a request failed
// alone, which the CLI itself fails when no daemon answered its wake-up
// (the CLI leaves those out of Refused).
func refusedBy(res ActionResult) bool { return res.Refused }

// queuedMark is the mark of the action noun whose request id magnum's
// daemon had not answered when the action ended.
func queuedMark(noun string, id int64) rowMark {
	return rowMark{kind: markQueued, long: fmt.Sprintf("%s queued at magnum (request %d)", noun, id), short: "queued at magnum",
		req: askRef{AskMagnum, id}}
}

// planUnansweredMark is the mark of a plan of key whose dry run, request
// id at daemon, the daemon had not answered when the screen stopped
// waiting, or has not answered yet while nothing waits for it (a screen
// opened since): only the plan was asked, so nothing follows its answer
// (the screen follows no request), and its key, as a mark drawn at where
// names it (planKeyAt), plans again. A plan of the factory's says so; one
// of magnum's, where the screen's plans go unless the factory fixes the
// PR, says nothing more.
func planUnansweredMark(key, daemon string, id int64, where factoryView) rowMark {
	noun, none := planWords(key)
	of := ""
	if daemon == AskFactory {
		of = "factory "
	}
	return rowMark{kind: markQueued, long: fmt.Sprintf("%s plan unanswered (%srequest %d), %s · %s plans again", noun, of, id, none,
		planKeyAt(key, where)), short: "plan unanswered", req: askRef{daemon, id}}
}

// planFailureMark is the mark of a plan of key whose own run failed at,
// refused by a daemon (refusedBy) or failed otherwise: "deploy plan failed
// 21:30, nothing deployed (! says why)"; only the plan was asked.
func planFailureMark(key string, refused bool, at time.Time) rowMark {
	noun, none := planWords(key)
	word := "failed"
	if refused {
		word = "refused"
	}
	return rowMark{kind: markFailed, long: noun + " plan " + word + " " + at.Format("15:04") + ", " + none + " (" + logKey + " says why)",
		short: "plan " + word + " " + at.Format("15:04") + " (" + logKey + ")"}
}

// daemonWords is how a mark names daemon d (AskMagnum, AskFactory).
func daemonWords(d string) string {
	if d == AskFactory {
		return "the factory"
	}
	return "magnum"
}

// clockIn is t on now's clock, "21:30".
func clockIn(t, now time.Time) string { return t.In(now.Location()).Format("15:04") }

// askShown reports whether a is drawn at now (a row's mark, a line in !):
// pending, or answered less than rowNoteFor before.
func askShown(a FactoryAsk, now time.Time) bool {
	return a.State == RequestPending || !a.Ended.IsZero() && now.Round(0).Sub(a.Ended.Round(0)) < rowNoteFor
}

// askMark is the mark of a, a request a daemon holds of a row, at now and
// drawn at where; false once it was answered rowNoteFor ago or more, and
// for a quiet one (FactoryAsk.Quiet: no key of the screens sends its kind),
// which ! lists alone: queued at its daemon while pending (a plan's dry run
// unanswered, which nothing follows); expired, dim, when the daemon let it
// expire; refused, or failed when nobody refused it (Withdrawn); a plan's
// dry run answered with no y after it; any other answer, done.
func askMark(a FactoryAsk, now time.Time, where factoryView) (rowMark, bool) {
	if a.Quiet || !askShown(a, now) {
		return rowMark{}, false
	}
	noun := cmp.Or(a.Noun, "request")
	var m rowMark
	switch {
	case a.State == RequestPending && a.Plan != "":
		return planUnansweredMark(a.Plan, a.Daemon, a.ID, where), true
	case a.State == RequestPending:
		m = rowMark{kind: markQueued, long: fmt.Sprintf("%s queued at %s %s (request %d)", noun, daemonWords(a.Daemon), clockIn(a.At, now), a.ID),
			short: "queued at " + strings.TrimPrefix(daemonWords(a.Daemon), "the ")}
	case a.State == RequestFailed && a.Expired:
		at := clockIn(a.Ended, now)
		none := "nothing ran"
		if a.Plan != "" {
			pn, planNone := planWords(a.Plan)
			noun, none = pn+" plan", planNone
		}
		m = rowMark{kind: markDropped, long: noun + " expired " + at + ", " + none, short: "expired " + at}
	case a.State == RequestFailed && a.Plan != "":
		m = planFailureMark(a.Plan, !a.Withdrawn, a.Ended.In(now.Location()))
	case a.State == RequestFailed:
		m = failureMark(noun, !a.Withdrawn, a.Ended.In(now.Location()))
	case a.Plan != "":
		pn, none := planWords(a.Plan)
		at := clockIn(a.Ended, now)
		m = rowMark{kind: markDropped, long: pn + " plan answered " + at + ", no y: " + none, short: "plan answered " + at}
	default:
		at := clockIn(a.Ended, now)
		m = rowMark{kind: markDone, long: noun + " answered by " + daemonWords(a.Daemon) + " " + at, short: "answered " + at}
	}
	m.req = askRef{a.Daemon, a.ID}
	return m, true
}

// deployMarks are the marks of ds, a PR's staging deploys, at now, one of
// each kind they have: the ones that run (deploying, with the newest one's
// step and how long it has been at it), stopped for you (E resumes them),
// and, for rowNoteFor after they ended, failed and done (pushed with no
// deployment confirming it: unsure); a cancelled one has none.
func deployMarks(ds []StagingDeploy, now time.Time) []rowMark {
	var live, needs, failed, done, unsure []StagingDeploy
	for _, d := range ds {
		recent := !d.At.IsZero() && now.Round(0).Sub(d.At.Round(0)) < rowNoteFor
		switch {
		case d.Live:
			live = append(live, d)
		case d.State == "needs you":
			needs = append(needs, d)
		case !recent:
		case d.State == "failed":
			failed = append(failed, d)
		case d.State == "done" && d.Unconfirmed:
			unsure = append(unsure, d)
		case d.State == "done":
			done = append(done, d)
		}
	}
	var out []rowMark
	if len(live) > 0 {
		d := newestDeploy(live)
		out = append(out, rowMark{kind: markDeploying, long: "deploying " + deployEnvs(live) + ": " + deployStepWords(d) + " " +
			shortAge(max(now.Sub(d.At), 0)), short: "deploying"})
	}
	if len(needs) > 0 {
		out = append(out, rowMark{kind: markNeedsYou, long: "deploy to " + deployEnvs(needs) + " needs you · E resumes it", short: "deploy: E resumes"})
	}
	if len(failed) > 0 {
		at := newestDeploy(failed).At.In(now.Location())
		m := failureMark("deploy to "+deployEnvs(failed), false, at)
		m.short = "deploy failed " + at.Format("15:04") + " (" + logKey + ")"
		out = append(out, m)
	}
	if len(unsure) > 0 {
		at := clockIn(newestDeploy(unsure).At, now)
		out = append(out, rowMark{kind: markDone, unsure: true, long: "deploy to " + deployEnvs(unsure) + " pushed " + at + ", unconfirmed",
			short: "pushed? " + at})
	}
	if len(done) > 0 {
		at := clockIn(newestDeploy(done).At, now)
		out = append(out, rowMark{kind: markDone, long: "deployed to " + deployEnvs(done) + " " + at, short: "deployed " + at})
	}
	return out
}

// newestDeploy is the deploy of ds whose last event came last.
func newestDeploy(ds []StagingDeploy) StagingDeploy {
	return slices.MaxFunc(ds, func(a, b StagingDeploy) int { return a.At.Compare(b.At) })
}

// deployEnvs names the envs of ds, each once, in their order: "void, bart".
func deployEnvs(ds []StagingDeploy) string {
	var envs []string
	for _, d := range ds {
		if !slices.Contains(envs, d.Env) {
			envs = append(envs, d.Env)
		}
	}
	return strings.Join(envs, ", ")
}

// deployStepWords is what live deploy d does now, in a mark's words: queued
// behind another deploy of its env, or its step ("CI" while ci.yml runs on
// its merge).
func deployStepWords(d StagingDeploy) string {
	if d.State == "queued" {
		return "queued"
	}
	switch d.Step {
	case "claim", "plan":
		return "starting"
	case "merge":
		return "merging"
	case "verify":
		return "checking the merge"
	case "push":
		return "pushing"
	case "watch":
		return "CI"
	case "confirm":
		return "waiting for its deployment"
	case "build":
		return "building"
	}
	return cmp.Or(d.Step, "running")
}

// savedMarks are the marks of what the daemons hold of row r at now, drawn
// at where: its requests (askMark) and its PR's staging deploys
// (deployMarks).
func savedMarks(r FactoryRow, now time.Time, where factoryView) []rowMark {
	var out []rowMark
	for _, a := range r.Asks {
		if m, ok := askMark(a, now, where); ok {
			out = append(out, m)
		}
	}
	if r.PR != nil {
		out = append(out, deployMarks(r.PR.StagingDeploys, now)...)
	}
	return out
}

// firstPending is the id of the first request of reqs still pending; 0 for
// none.
func firstPending(reqs []Request) int64 {
	if i := slices.IndexFunc(reqs, Request.pending); i >= 0 {
		return reqs[i].ID
	}
	return 0
}

// firstFailed is the id of the first request of reqs answered failed; 0
// for none.
func firstFailed(reqs []Request) int64 {
	if i := slices.IndexFunc(reqs, func(q Request) bool { return q.State == RequestFailed }); i >= 0 {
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
// what the bar knows of it (pickMark over candidates).
func (b *factoryBar) marks(now time.Time, where factoryView) map[int64]rowMark {
	return pickEach(b.candidates(now, where))
}

// pickEach is the most pressing mark of each row of by (pickMark).
func pickEach(by map[int64][]rowMark) map[int64]rowMark {
	out := make(map[int64]rowMark, len(by))
	for row, ms := range by {
		if m, ok := pickMark(ms); ok {
			out[row] = m
		}
	}
	return out
}

// candidates are the marks the bar knows of each row at now, as drawn at
// where: a note younger than rowNoteFor, a plan held or up, the action in
// flight with how long it has run.
func (b *factoryBar) candidates(now time.Time, where factoryView) map[int64][]rowMark {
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
	return by
}

// daemonLines are !'s block of what the daemons hold of home's rows, as
// their registries keep it (it survives a restart), in width cells: each
// row's requests pending or answered within rowNoteFor (those the daemons
// send each other dim: they take no row mark), and its PR's
// staging deploys that run, need you, or ended within rowNoteFor, each
// with when, the row's key and the daemon's own words (why a refusal
// refused), newest first.
func (m factoryModel) daemonLines(width int) []string {
	type entry struct {
		at   time.Time
		text string
		dim  bool // a request the daemons send each other (FactoryAsk.Quiet)
	}
	now := m.now()
	var es []entry
	for _, r := range m.data.Rows {
		key := cleanText(r.Key)
		for _, a := range r.Asks {
			if askShown(a, now) {
				es = append(es, entry{cmp.Or(a.Ended, a.At), key + " " + askLogWords(a), a.Quiet})
			}
		}
		if r.PR == nil {
			continue
		}
		for _, d := range r.PR.StagingDeploys {
			recent := !d.At.IsZero() && now.Round(0).Sub(d.At.Round(0)) < rowNoteFor
			if d.State == "cancelled" || !d.Live && d.State != "needs you" && !recent {
				continue
			}
			text := key + " deploy to " + cleanText(d.Env) + ": " + StagingDeploySummary(d, now)
			if words := StagingDeployWords(d); len(words) > 0 {
				text += ": " + strings.Join(words, "; ")
			}
			es = append(es, entry{at: d.At, text: text})
		}
	}
	for _, e := range m.data.StalledEnvs {
		es = append(es, entry{at: e.PushedAt, text: stalledWords(e, now)})
	}
	lines := []string{m.st.Title.Render("At the daemons (from their registries, newest first)")}
	if len(es) == 0 {
		return append(lines, m.st.Dim.Render(fmt.Sprintf("nothing queued, and nothing answered in the last %d minutes", int(rowNoteFor/time.Minute))))
	}
	slices.SortStableFunc(es, func(a, b entry) int { return b.at.Compare(a.at) })
	for _, e := range es {
		for i, l := range wrapText(cleanText(e.text), max(width-9, 20), 4) {
			lead := m.st.Dim.Render(e.at.In(now.Location()).Format("15:04:05")) + " "
			if i > 0 {
				lead = spaces(9)
			}
			if e.dim {
				l = m.st.Dim.Render(l)
			}
			lines = append(lines, lead+l)
		}
	}
	return lines
}

// stalledLines are the blocker line's words of envs, staging envs nothing
// deploys, at now: short ("void: no deploy since Nov 20") and, for a wide
// screen, saying what it means for a deploy there.
func stalledLines(envs []StalledEnv, now time.Time) (short, long []string) {
	for _, e := range envs {
		day := e.Since.In(now.Location()).Format("Jan 2")
		env := cleanText(e.Env)
		short = append(short, env+": no deploy since "+day)
		long = append(long, env+": no deploy since "+day+", though pushed since (its deploys stay unconfirmed)")
	}
	return short, long
}

// stalledWords are stalled env e's line in !, at now.
func stalledWords(e StalledEnv, now time.Time) string {
	day := func(t time.Time) string { return t.In(now.Location()).Format("Jan 2 15:04") }
	return fmt.Sprintf("%s (%s): no GitHub deployment since %s, though its branch took pushes since, the first at %s and the last at %s: "+
		"nothing deploys it, so a deploy there stays pushed, unconfirmed", cleanText(e.Env), cleanText(e.Repo), day(e.Since),
		day(cmp.Or(e.FirstPushAt, e.PushedAt)), day(e.PushedAt))
}

// askLogWords are a's words in !: what it asks, its state, the daemon and
// the request, then the daemon's answer ("deploy refused at magnum (request
// 812): asked 12m ago, ...").
func askLogWords(a FactoryAsk) string {
	noun := cmp.Or(a.Noun, "request")
	if a.Plan != "" {
		noun += " plan"
	}
	state := "answered"
	switch {
	case a.State == RequestPending:
		state = "queued"
	case a.State == RequestFailed && a.Expired:
		state = "expired"
	case a.State == RequestFailed && a.Withdrawn:
		state = "failed (no daemon answered its wake-up)"
	case a.State == RequestFailed:
		state = "refused"
	}
	text := fmt.Sprintf("%s %s at %s (request %d)", noun, state, daemonWords(a.Daemon), a.ID)
	if a.Words != "" {
		text += ": " + a.Words
	}
	return text
}

// rowMarks are the rows' marks at now as drawn at where (home, or the task
// card), one a row: the most pressing (pickMark) of what the screen's own
// actions left on it (factoryBar.candidates, first, so a tie keeps the
// screen's) and of what the daemons' registries hold of it (savedMarks),
// which survive a restart. A note of the screen's that names a request the
// registries hold gives way to their mark of it: theirs is the newer word
// of it (a request left queued that was answered since).
func (m factoryModel) rowMarks(where factoryView) map[int64]rowMark {
	now := m.now()
	by := m.bar.candidates(now, where)
	for _, r := range m.data.Rows {
		saved := savedMarks(r, now, where)
		if len(saved) == 0 {
			continue
		}
		mem := slices.DeleteFunc(by[r.ID], func(mk rowMark) bool {
			return mk.req.id != 0 && slices.ContainsFunc(saved, func(s rowMark) bool { return s.req == mk.req })
		})
		by[r.ID] = append(mem, saved...)
	}
	return pickEach(by)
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

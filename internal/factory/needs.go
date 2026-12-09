package factory

// What waits on you (DECISIONS "The factory's "N need you" is a list, and
// its toast names what waits from before"): the one list the alerts'
// toast counts ("factory: 2 need you") and needs.json holds for the CLI
// (`magnum factory status --json`'s needs_you), built by needsOf so the
// count and the list never differ:
//
//   - every task that waits on you, by its id, in its wait's words, since
//     the oldest of its row's last change and its standing alerts of the
//     same wait;
//   - every task whose alert stands though it waits on nothing (an ended
//     task's leftovers: a copy's release refused, a server left), by its id;
//   - every PR the fix lane alerted on whose alert stands, news aside, by
//     its key ("example/shop#7"), with the report of its loop held for you;
//   - the factory's own blockers, by "factory:" and the hold's key,
//     scrubbed (blockerKeys).
//
// An alert stands as alertStands says, toasted or not: the delivery keeps
// the alerts it settled that stood (alertDelivery.shown), prunes them each
// tick, and after a restart takes them again from the newest alerts it had
// settled (seedShown). The daemon writes the list each tick it changed
// (saveNeeds), with its pid and the time; the CLI reads it only while that
// pid runs (ReadNeeds), as it reads work.json.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/scrub"
)

// The kinds of what waits on you (NeedItem.Kind).
const (
	NeedTask    = "task"
	NeedPR      = "pr"
	NeedFactory = "factory"
)

// NeedItem is one thing that waits on you, as the toast counts it and
// needs.json lists it: its stable key (a task's id, "13"; a PR's key,
// "example/shop#7"; "factory:" and a blocker's hold key, scrubbed), its kind
// (NeedTask, NeedPR, NeedFactory), its line in a toast ("PR-12345
// questions", "example/shop#7 your call"), its short wait ("questions",
// "your call"), its full words as its alert's text has them (scrubbed:
// "PR-12345: you: 3 questions before coding", "example/shop#7 needs you:
// fix: …"), the report of the fixer whose loop holds a PR for you (Report,
// none for any other), its repository, its task's id and PR number when it
// has them, and since when it waits (zero when unknown).
type NeedItem struct {
	Key    string    `json:"key"`
	Kind   string    `json:"kind"`
	Line   string    `json:"line"`
	Wait   string    `json:"wait"`
	Words  string    `json:"words"`
	Report string    `json:"report,omitempty"`
	Repo   string    `json:"repo,omitempty"`
	Task   int64     `json:"task,omitempty"`
	PR     int       `json:"pr,omitempty"`
	Since  time.Time `json:"since,omitzero"`
}

// NeedsRecord is needs.json (paths.Layout.FactoryNeeds): what waits on you
// as the daemon of pid PID listed it at At, the last time the list changed,
// oldest wait first.
type NeedsRecord struct {
	PID   int        `json:"pid"`
	At    time.Time  `json:"at"`
	Items []NeedItem `json:"items"`
}

// ReadNeeds reads needs.json in layout l; ok is false when there is none.
// The record is the running daemon's only when its PID is.
func ReadNeeds(l paths.Layout) (NeedsRecord, bool, error) {
	var r NeedsRecord
	b, err := os.ReadFile(l.FactoryNeeds())
	if errors.Is(err, fs.ErrNotExist) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return NeedsRecord{}, false, fmt.Errorf("%s: %w", filepath.Base(l.FactoryNeeds()), err)
	}
	if r.Items == nil {
		r.Items = []NeedItem{}
	}
	return r, true, nil
}

// needsOf is what waits on you (the file's doc), of tasks and the alerts
// that stand (standingAlerts), oldest wait first; the toast's count is its
// length.
func (e *Engine) needsOf(ctx context.Context, tasks []registry.Task, standing []*pendingAlert) []NeedItem {
	byKey := map[string]*NeedItem{}
	add := func(it NeedItem) { // a key once: a task since its oldest alert of the same wait, a PR since its oldest that stands
		cur, ok := byKey[it.Key]
		switch {
		case !ok:
			byKey[it.Key] = &it
		case it.Since.IsZero() || cur.Kind == NeedTask && it.Line != cur.Line:
		case cur.Since.IsZero() || it.Since.Before(cur.Since):
			cur.Since = it.Since
		}
	}
	byID := tasksByID(tasks)
	for _, t := range tasks {
		if waitsOnYou(t) {
			words := scrub.Text(TaskKey(t) + ": " + waitsYou + ": " + t.WaitsWhat)
			add(taskNeed(t, words, alertLine(words), t.Updated))
		}
	}
	for _, p := range standing {
		key := e.alertNeedKey(p.ev)
		switch a, fix := readFixAlert(p.ev.Text); {
		case key == "" || strings.HasPrefix(key, NeedFactory+":"): // news; a blocker's, which the blockers below list
		case fix:
			add(NeedItem{Key: key, Kind: NeedPR, Line: a.line(), Wait: a.short, Words: p.ev.Text, Report: e.heldReport(ctx, a),
				Repo: a.repo, PR: a.number, Since: p.ev.At})
		default:
			t, ok := byID[p.ev.TaskID]
			if !ok {
				t = registry.Task{ID: p.ev.TaskID}
			}
			add(taskNeed(t, p.ev.Text, p.line, p.ev.At))
		}
	}
	for k, key := range e.blockerKeys() {
		words := scrub.Text("factory: " + waitsYou + ": " + e.blockers[k])
		it := NeedItem{Key: key, Kind: NeedFactory, Line: alertLine(words), Wait: needWait(words), Words: words}
		if h := e.holds[k]; h != nil {
			it.Since = h.Since.UTC()
		}
		add(it)
	}
	out := make([]NeedItem, 0, len(byKey))
	for _, it := range byKey {
		out = append(out, *it)
	}
	slices.SortFunc(out, func(a, b NeedItem) int { // the oldest wait first, one of no known start last
		switch az, bz := a.Since.IsZero(), b.Since.IsZero(); {
		case az && !bz:
			return 1
		case bz && !az:
			return -1
		}
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Key, b.Key))
	})
	return out
}

// taskNeed is task t's need in words (its line line), since since.
func taskNeed(t registry.Task, words, line string, since time.Time) NeedItem {
	return NeedItem{Key: strconv.FormatInt(t.ID, 10), Kind: NeedTask, Line: line, Wait: needWait(words),
		Words: words, Repo: t.Repo, Task: t.ID, PR: t.PRNumber, Since: since.UTC()}
}

// needWait is the short wait of an alert's words (scrubbed, as Engine.event
// keeps them), as its line in a toast says it after its key: "questions"
// of "PR-12345: you: 3 questions before coding".
func needWait(words string) string {
	_, what, _ := strings.Cut(words, ": ")
	return alertShort(strings.TrimPrefix(what, waitsYou+": "))
}

// alertNeedKey is the key of what alert ev waits on you for (NeedItem.Key):
// its PR's for the fix lane's, its task's id for a task's, "factory:" and
// the blocker's key for the factory's own that a blocker stands for; ""
// for news, which waits on nobody, and for an alert of the factory's that no
// blocker stands for.
func (e *Engine) alertNeedKey(ev registry.Event) string {
	if a, ok := readFixAlert(ev.Text); ok {
		if a.news() {
			return ""
		}
		return a.key
	}
	switch {
	case newsAlert(ev.Text):
		return ""
	case ev.TaskID != 0:
		return strconv.FormatInt(ev.TaskID, 10)
	}
	line := alertLine(ev.Text)
	for k, key := range e.blockerKeys() {
		if alertLine(scrub.Text("factory: "+waitsYou+": "+e.blockers[k])) == line {
			return key
		}
	}
	return ""
}

// blockerKeys are the keys of the factory's blockers as what waits on you
// (NeedItem.Key), by their holds' keys: "factory:" and the hold's key
// scrubbed, as its words are (a service's hold names its host), and a
// second that scrubs the same gets " (2)".
func (e *Engine) blockerKeys() map[string]string {
	out := make(map[string]string, len(e.blockers))
	taken := map[string]int{}
	for _, k := range slices.Sorted(maps.Keys(e.blockers)) {
		key := NeedFactory + ":" + scrub.Text(k)
		if taken[key]++; taken[key] > 1 {
			key += fmt.Sprintf(" (%d)", taken[key])
		}
		out[k] = key
	}
	return out
}

// heldReport is the report of the fixer whose loop holds a's PR for you (a
// fix lane's alert of a held loop's attention); "" for any other alert, or
// a record that cannot be read.
func (e *Engine) heldReport(ctx context.Context, a fixAlert) string {
	if a.kind != fixAlertHeld {
		return ""
	}
	w, err := e.reg.PRWorkOf(ctx, a.repo, a.number)
	if err != nil {
		return ""
	}
	l, ok, err := e.readLoop(w)
	if err != nil || !ok {
		return ""
	}
	return l.Report
}

// standingAlerts are the alerts that stand now and wait on someone (news
// aside), of tasks: the pending ones not settled yet, and the ones the
// delivery settled that stood then (shown), which it prunes of those that
// no longer stand or are alertOnce old (the dedupe store's window, the one
// seedShown reads within).
func (e *Engine) standingAlerts(ctx context.Context, tasks []registry.Task) []*pendingAlert {
	a, now := &e.alerts, e.now()
	byID := tasksByID(tasks)
	a.shown = slices.DeleteFunc(a.shown, func(p *pendingAlert) bool {
		return now.Sub(p.ev.At) >= alertOnce || !e.alertStands(ctx, byID, p.ev)
	})
	var out []*pendingAlert
	for _, p := range a.pending {
		if !p.settled && !newsAlert(p.ev.Text) && e.alertStands(ctx, byID, p.ev) {
			out = append(out, p)
		}
	}
	return append(out, a.shown...)
}

// settleShown settles p, which stood as it was delivered: an alert that
// waits on someone goes on counting while it stands (shown).
func (e *Engine) settleShown(p *pendingAlert) {
	p.settled = true
	if !newsAlert(p.ev.Text) {
		e.alerts.shown = append(e.alerts.shown, p)
	}
}

// needsSeed bounds the alerts seedShown reads after a start.
const needsSeed = 256

// seedShown takes, once after a start, the alerts the last daemon settled
// (through and before) that still stand and wait on someone, from the
// newest needsSeed alerts within alertOnce of now: a wait toasted before
// the restart still counts.
func (e *Engine) seedShown(ctx context.Context, now time.Time, tasks []registry.Task, through int64) {
	if through == 0 {
		return
	}
	evs, err := e.reg.RecentEvents(ctx, needsSeed, "alert")
	if err != nil {
		e.log.Warn("the alerts' delivery: read the alerts that may still stand", "err", err)
		return
	}
	byID := tasksByID(tasks)
	for _, ev := range slices.Backward(evs) {
		if ev.ID > through || now.Sub(ev.At) >= alertOnce || newsAlert(ev.Text) || !e.alertStands(ctx, byID, ev) {
			continue
		}
		e.alerts.shown = append(e.alerts.shown, &pendingAlert{ev: ev, key: alertKey(ev), line: alertLine(ev.Text), settled: true})
	}
}

// saveNeeds writes needs.json when what waits on you changed since its last
// write (or after a start), with the daemon's pid and the time; a write that
// fails is logged and tried again on the next tick.
func (e *Engine) saveNeeds(ctx context.Context) {
	tasks, err := e.reg.Tasks(ctx)
	if err != nil {
		e.log.Warn("what waits on you: read the tasks", "err", err)
		return
	}
	items := e.needsOf(ctx, tasks, e.standingAlerts(ctx, tasks))
	pid := os.Getpid()
	same, err := json.Marshal(NeedsRecord{PID: pid, Items: items})
	if err != nil || (e.needsSaved != nil && bytes.Equal(same, e.needsSaved)) {
		return
	}
	b, err := json.Marshal(NeedsRecord{PID: pid, At: e.now().UTC(), Items: items})
	if err != nil {
		return
	}
	path := e.d.Layout.FactoryNeeds()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		e.log.Warn("what waits on you: write needs.json", "err", err)
		return
	}
	if err := fsx.WriteFileAtomic(path, append(b, '\n'), 0o600); err != nil {
		e.log.Warn("what waits on you: write needs.json", "err", err)
		return
	}
	e.needsSaved = same
}

// beforeWords names the needs no line of a toast names: "+1 from before
// (PR-12345 questions)", up to alertLines of them by their lines, the rest
// counted ("+7 from before (…, PR-12350 questions and 2 more)"); "" for
// none.
func beforeWords(before []NeedItem) string {
	if len(before) == 0 {
		return ""
	}
	var names []string
	for _, n := range before[:min(len(before), alertLines)] {
		names = append(names, n.Line)
	}
	list := strings.Join(names, ", ")
	if left := len(before) - len(names); left > 0 {
		list += fmt.Sprintf(" and %d more", left)
	}
	return fmt.Sprintf("+%d from before (%s)", len(before), list)
}

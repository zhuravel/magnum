package factory

// What waits on you (DECISIONS "The factory's "N need you" is a list, and
// its toast names what waits from before"): the one list the alerts'
// toast counts ("factory: 2 need you") and needs.json holds for the CLI
// (`magnum factory status --json`'s needs_you), built by needsOf so the
// count and the list never differ:
//
//   - every task that waits on you, by its id, in its wait's words, since
//     the older of its row's last change and the newest standing alert of
//     the same wait (an older one stands again when the wait came back);
//   - every task whose alert stands though it waits on nothing (an ended
//     task's leftovers: a copy's release refused, a server left), by its id;
//   - every PR whose fix loop's start failed fixwork.StartFailsOnYou times
//     in a row for one class at its head, by its key, in the words of now
//     (the count since when, the class, the error's first line, the next
//     try and your moves), since the run's first failure, while the PR is
//     open at that head and not out of the factory's fixes
//     (startFailNeeds, fix_start_trouble.go), alerted or not;
//   - every PR the fix lane alerted on whose alert stands, news aside, by
//     its key ("example/shop#7"): in its held loop's words when that alert
//     stands, with the report of the fixer whose loop holds it, since the
//     oldest of its waits (each from its newest standing alert);
//   - every env whose staging QA of your own PR without a task waits on you
//     (it needs you, or the fix lane would not take its bugs), by the PR's
//     key and the env ("example/shop#7 QA on void"), since its state began,
//     while the PR is open (ownQANeeds, staging_qa_own_view.go);
//   - the factory's own blockers, by "factory:" and the hold's key,
//     scrubbed (blockerKeys).
//
// An alert counts as alertCounts says, toasted or not: while it stands and
// can still be acted on (a task's own wait not ended, a PR's work there and
// its PR not merged or closed). The delivery keeps the alerts it settled
// that stood (alertDelivery.shown), prunes them each tick, and after a
// restart takes them again from the alerts it had settled within alertOnce
// (seedShown, tried again at a later tick when its read fails). The daemon
// writes the list each tick it changed (saveNeeds), with its pid and the
// time; the CLI reads it only while that pid runs (ReadNeeds), as it reads
// work.json.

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
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/services"
)

// The kinds of what waits on you (NeedItem.Kind), needyou's.
const (
	NeedTask    = needyou.KindTask
	NeedPR      = needyou.KindPR
	NeedFactory = needyou.KindFactory
)

// NeedItem is one thing that waits on you, as the toast counts it and
// needs.json lists it (needyou.Item: its key, kind, line, short wait, full
// words, the report of the fixer whose loop holds a PR for you, its
// repository, task and PR, and since when it waits). Its NeedFactory items
// are a blocker, or a PR whose retake of its stale screenshots failed
// (retake.go). The factory leaves its Daemon out: needyou.Merge sets it
// when it joins the review daemon's.
type NeedItem = needyou.Item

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
// that count (standingAlerts), oldest wait first; the toast's count is its
// length.
func (e *Engine) needsOf(ctx context.Context, tasks []registry.Task, standing []*pendingAlert) []NeedItem {
	byKey := map[string]*NeedItem{}
	for _, t := range tasks {
		if waitsOnYou(t) {
			words := scrub.Text(TaskKey(t) + ": " + waitsYou + ": " + t.WaitsWhat)
			it := taskNeed(t, words, alertLine(words), t.Updated)
			byKey[it.Key] = &it
		}
	}
	for _, it := range e.startFailNeeds(ctx) { // fix_start_trouble.go: failed starts that wait on you, in the words of now
		byKey[it.Key] = &it
	}
	newest := e.needAlerts(standing, tasksByID(tasks), byKey)
	for _, b := range e.blockerNeeds() {
		if _, ok := byKey[b.Key]; !ok {
			byKey[b.Key] = &b
		}
	}
	out := make([]NeedItem, 0, len(byKey))
	for key, it := range byKey {
		var at time.Time // the oldest of its waits' newest alerts: a task's own wait's alone
		for line, t := range newest[key] {
			if (it.Kind != NeedTask || line == it.Line) && (at.IsZero() || t.Before(at)) {
				at = t
			}
		}
		if !at.IsZero() && (it.Since.IsZero() || at.Before(it.Since)) {
			it.Since = at.UTC()
		}
		if it.Kind == NeedPR {
			it.Report = e.heldReport(ctx, it.Repo, it.PR)
		}
		out = append(out, *it)
	}
	for _, it := range e.ownQANeeds(ctx, tasks) { // staging_qa_own_view.go: your own PRs' staging QA, by PR and env
		if _, ok := byKey[it.Key]; !ok {
			out = append(out, it)
		}
	}
	needyou.Sort(out) // the oldest wait first, one of no known start last
	return out
}

// needAlerts adds to byKey what the alerts that count wait on you for,
// each key once (a task's row first, else its first alert; a PR's in its
// held loop's alert's words when one counts, else its first's), and
// returns, by key and by line, when the newest of those alerts was raised.
// The factory's own alerts are its blockers' (blockerNeeds), and news
// waits on nobody.
func (e *Engine) needAlerts(standing []*pendingAlert, byID map[int64]registry.Task, byKey map[string]*NeedItem) map[string]map[string]time.Time {
	newest := map[string]map[string]time.Time{}
	held := map[string]bool{} // a PR's item has its held loop's words
	for _, p := range standing {
		key := e.alertNeedKey(p.ev)
		if key == "" || strings.HasPrefix(key, NeedFactory+":") {
			continue
		}
		it := NeedItem{Key: key}
		if a, fix := readFixAlert(p.ev.Text); fix {
			it = NeedItem{Key: key, Kind: NeedPR, Line: a.line(), Wait: a.short, Words: p.ev.Text, Repo: a.repo, PR: a.number}
			if a.kind == fixAlertRetake { // retake.go: the factory's own wait on the PR, never your call
				it.Kind = NeedFactory
			}
			if _, ok := byKey[key]; !ok || a.kind == fixAlertHeld && !held[key] {
				byKey[key], held[key] = &it, a.kind == fixAlertHeld
			}
		} else if _, ok := byKey[key]; !ok {
			t, ok := byID[p.ev.TaskID]
			if !ok {
				t = registry.Task{ID: p.ev.TaskID}
			}
			it = taskNeed(t, p.ev.Text, p.line, time.Time{})
			byKey[key] = &it
		} else {
			it.Line = p.line
		}
		if newest[key] == nil {
			newest[key] = map[string]time.Time{}
		}
		if p.ev.At.After(newest[key][it.Line]) {
			newest[key][it.Line] = p.ev.At
		}
	}
	return newest
}

// blockerNeeds are the factory's blockers as what waits on you, by their
// keys (blockerKeys), each since its hold began when the hold is known.
func (e *Engine) blockerNeeds() []NeedItem {
	var out []NeedItem
	for k, key := range e.blockerKeys() {
		words := scrub.Text("factory: " + waitsYou + ": " + e.blockers[k])
		it := NeedItem{Key: key, Kind: NeedFactory, Line: alertLine(words), Wait: needWait(words), Words: words}
		if h := e.holds[k]; h != nil {
			it.Since = h.Since.UTC()
		}
		out = append(out, it)
	}
	return out
}

// taskNeed is task t's need in words (its line line), since since, about
// its title (needyou.Topic: its ticket's summary, or its prompt's title).
func taskNeed(t registry.Task, words, line string, since time.Time) NeedItem {
	return NeedItem{Key: strconv.FormatInt(t.ID, 10), Kind: NeedTask, Line: line, Wait: needWait(words),
		Words: words, Repo: t.Repo, Task: t.ID, PR: t.PRNumber, Since: since.UTC(), Topic: needyou.Topic(scrub.Text(t.Title), t.JiraKey)}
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
// scrubbed, as its words are, and a second that scrubs the same gets " (2)".
// A service's names its kind alone (serviceKeyNames).
func (e *Engine) blockerKeys() map[string]string {
	out := make(map[string]string, len(e.blockers))
	taken := map[string]int{}
	names := e.serviceKeyNames()
	for _, k := range slices.Sorted(maps.Keys(e.blockers)) {
		key := NeedFactory + ":" + scrub.Text(cmp.Or(names[k], k))
		if taken[key]++; taken[key] > 1 {
			key += fmt.Sprintf(" (%d)", taken[key])
		}
		out[k] = key
	}
	return out
}

// serviceKeyNames are the names of the services' holds in blockerKeys, by
// their holds' keys: the kind alone ("infra@mysql"), since an address may be
// a socket's path. Several of one kind get their place among those the
// config names ("infra@postgres (2)"), whichever of them are down, so a key
// never moves to another service.
func (e *Engine) serviceKeyNames() map[string]string {
	out := map[string]string{}
	for k := range e.blockers { // one no repository needs any more has no place
		if s, ok := strings.CutPrefix(k, HoldInfra+"@"); ok {
			kind, _, _ := strings.Cut(s, " ")
			out[k] = HoldInfra + "@" + strings.ToLower(kind)
		}
	}
	if e.d.Services == nil {
		return out
	}
	byKind := map[string][]string{}
	for _, n := range services.FactoryNeeds(e.cfg, e.d.Services.MySQL()) {
		byKind[n.Service.Kind] = append(byKind[n.Service.Kind], serviceHoldKey(n.Service))
	}
	for kind, keys := range byKind {
		for i, k := range keys {
			if out[k] = HoldInfra + "@" + strings.ToLower(kind); len(keys) > 1 {
				out[k] += fmt.Sprintf(" (%d)", i+1)
			}
		}
	}
	return out
}

// heldReport is the report of the fixer whose loop holds PR repo#number
// for you: its work is held, and its loop's attention stands (not lifted),
// whichever of the PR's alerts came first; "" for none, or a record that
// cannot be read.
func (e *Engine) heldReport(ctx context.Context, repo string, number int) string {
	w, err := e.reg.PRWorkOf(ctx, repo, number)
	if err != nil || w.Phase != registry.PRWorkHeld {
		return ""
	}
	l, ok, err := e.readLoop(w)
	if err != nil || !ok || l.Attention == nil || !l.Attention.Lifted.IsZero() {
		return ""
	}
	return l.Report
}

// alertCounts reports whether alert ev counts as a wait on you now (what
// waits on you: the toast's count, needs.json): it waits on someone (news
// aside), it stands (alertStands, which alone decides whether a pending
// alert fires), and it can still be acted on, which a fix lane's says
// (fixAlertCounts: its work exists, its PR is not merged or closed). A
// task's own wait can be acted on while the task has not ended
// (alertStands: waitsOnYou, a provisional answer's open question); an
// ended task's leftovers (a copy whose release was refused, a server left)
// are what you act on, and count while they last. An alert whose stand
// cannot be read (alertStanding's unread) counts, since what stops
// counting is pruned for good. What counts goes on counting until it
// stops, for up to alertOnce (standingAlerts).
func (e *Engine) alertCounts(ctx context.Context, byID map[int64]registry.Task, ev registry.Event) bool {
	if newsAlert(ev.Text) {
		return false
	}
	if a, ok := readFixAlert(ev.Text); ok {
		return e.fixAlertCounts(ctx, a, ev)
	}
	stands, unread := e.alertStanding(ctx, byID, ev)
	return stands || unread
}

// standingAlerts are the alerts that count now (alertCounts), of tasks:
// the pending ones not settled yet, and the ones the delivery settled that
// stood then (shown), which it prunes of those that no longer count or are
// alertOnce old (the dedupe store's window, the one seedShown reads
// within).
func (e *Engine) standingAlerts(ctx context.Context, tasks []registry.Task) []*pendingAlert {
	a, now := &e.alerts, e.now()
	byID := tasksByID(tasks)
	a.shown = slices.DeleteFunc(a.shown, func(p *pendingAlert) bool {
		return now.Sub(p.ev.At) >= alertOnce || !e.alertCounts(ctx, byID, p.ev)
	})
	var out []*pendingAlert
	for _, p := range a.pending {
		if !p.settled && e.alertCounts(ctx, byID, p.ev) {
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

// seedShown takes, after a start, the alerts the last daemon settled
// (through and before) within alertOnce of now that still count
// (alertCounts), before the ones this daemon settled since: a wait toasted
// before the restart still counts. Of alerts of one task in the same words
// it takes the newest alone (they count alike, and the newest says when
// the wait last began). It reports whether the read worked: one that failed
// is tried again at a later tick (readAlerts).
func (e *Engine) seedShown(ctx context.Context, now time.Time, tasks []registry.Task, through int64) bool {
	evs, err := e.reg.EventsSince(ctx, now.Add(-alertOnce), "alert")
	if err != nil {
		e.log.Warn("the alerts' delivery: read the alerts that may still stand; tried again on the next tick", "err", err)
		return false
	}
	byID := tasksByID(tasks)
	type same struct {
		task int64
		text string
	}
	seen := map[same]bool{}
	var seeded []*pendingAlert
	for _, ev := range slices.Backward(evs) {
		k := same{ev.TaskID, ev.Text}
		if ev.ID > through || seen[k] {
			continue
		}
		if seen[k] = true; !e.alertCounts(ctx, byID, ev) {
			continue
		}
		seeded = append(seeded, &pendingAlert{ev: ev, key: alertKey(ev), line: alertLine(ev.Text), settled: true})
	}
	slices.Reverse(seeded)
	e.alerts.shown = append(seeded, e.alerts.shown...)
	return true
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
	e.spoolWaits(ctx, tasks, items) // needs_file.go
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

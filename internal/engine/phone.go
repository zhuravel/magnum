package engine

// What only you can end, on the phone ([herdr] urgent_push). Each alert is a
// row of the registry (kvPhoneAlert) from the moment it is raised, or seen
// to stand with none (standing), until a day after its cause ended, with
// the schedule of its messages (nudge.PushEntry). The nudge job sends them
// while it is at work; the daemon looks at every tick (sendPhone), and
// after the job's minute (phoneLater), and sends what the job did not:
// silence is worse than a double message. The registry's record of the
// messages the server took (store.PhoneHeard) is the proof, whoever sent
// them.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/store"
)

// phoneTakeover is how long the daemon leaves a new alert to the nudge job,
// whose pass runs every 30 s, before it sends it itself.
const phoneTakeover = time.Minute

// kvPhoneAlert holds the alert of key (phoneRow).
func kvPhoneAlert(key string) string { return "phone.alert." + key }

// phoneAlert is an alert only you can end: what it is about
// (needyou.AlertLogin and the others), its key ("pause:claude",
// "example/shop#7"), its message in fixed words, and what tells that it
// stands: the agent kind, the watch's owner or the PR (with its attention's
// kind, Cause). Once: it is over when
// the phone got it, though its PR goes on (a fixer's calls while the
// re-review runs).
type phoneAlert struct {
	Alert string `json:"alert"`
	Key   string `json:"key"`
	Title string `json:"title"`
	Words string `json:"words"`
	Tool  string `json:"tool,omitempty"`
	Owner string `json:"owner,omitempty"`
	PR    int64  `json:"pr,omitempty"`
	Cause string `json:"cause,omitempty"`
	Once  bool   `json:"once,omitempty"`
}

// phoneRow is an alert and the schedule of its messages: since when its
// first one is left to the nudge job (Left), whether it waits that minute
// also when no job says it sends (Owed: the daemon made the row itself, as
// at its start, when a job that starts too has claimed nothing yet), and
// whether a fixer's work on its PR holds them (Held).
type phoneRow struct {
	phoneAlert
	Entry nudge.PushEntry `json:"entry"`
	Left  time.Time       `json:"left,omitzero"`
	Owed  bool            `json:"owed,omitempty"`
	Held  bool            `json:"held,omitempty"`
}

// seen is row at now, when its cause stands: one that is new or back is left
// to the nudge job first.
func (row phoneRow) seen(now time.Time) phoneRow {
	if row.Entry.First.IsZero() || !row.Entry.Ended.IsZero() {
		row.Left, row.Owed = now, false
	}
	row.Entry = row.Entry.Seen(now)
	row.Entry.Calm = row.PR != 0
	return row
}

// back is row once the fixer gave its PR back at now: it is on the list
// again, as news, and the nudge job has its minute again.
func (row phoneRow) back(now time.Time) phoneRow {
	row.Entry, row.Left, row.Held = row.Entry.Back(), now, false
	return row
}

// mustAct is urgent for alert a: the banner says title and body, which can
// hold an error's or a screen's line, and the phone a's words, checked,
// recorded and sent again until the server took them.
func (e *Engine) mustAct(ctx context.Context, a phoneAlert, key, title, body string, window time.Duration) {
	e.toastAside(key, title, body, func(ctx context.Context) error {
		_, err := e.d.Notifier.ToastMustAct(ctx, key, title, body, window)
		return err
	})
	if !e.phoneOn() {
		return
	}
	a.Title = title
	e.phoneMu.Lock()
	defer e.phoneMu.Unlock()
	row := e.phoneRow(ctx, kvPhoneAlert(a.Key))
	row.phoneAlert = a
	e.sendPhoneRow(ctx, row.seen(e.now()), e.phoneHeard(ctx))
}

// phoneOn reports whether alerts go to a phone.
func (e *Engine) phoneOn() bool {
	return !e.d.DryRun && e.d.Notifier != nil && e.d.Notifier.HasPhone()
}

// sendPhone looks at the alerts on record, and at what stands with none: it
// sends each that stands and whose message is due, unless the nudge job
// does, and drops one a day after its cause ended.
func (e *Engine) sendPhone(ctx context.Context) {
	if !e.phoneOn() {
		return
	}
	e.phoneMu.Lock()
	defer e.phoneMu.Unlock()
	e.owePhone(ctx)
	rows, err := e.st.KVValues(ctx, kvPhoneAlert("*"))
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the phone's alerts")
		return
	}
	if len(rows) == 0 {
		return
	}
	heard := e.phoneHeard(ctx)
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		row := e.phoneRow(ctx, key)
		if row.Key == "" {
			e.delKV(ctx, key)
			continue
		}
		if !e.phoneStands(ctx, row) {
			var keep bool
			if row.Entry, keep = row.Entry.Over(e.now()); keep {
				e.savePhoneRow(ctx, row)
			} else {
				e.delKV(ctx, key)
			}
			continue
		}
		e.sendPhoneRow(ctx, row.seen(e.now()), heard)
	}
}

// owePhone makes the row of each cause that stands (standing) and has none,
// or one of an earlier time: raised by an older build, while no phone was
// set, or by the factory. Its schedule counts from when the cause began,
// so what the nudge job told of it counts. The caller holds phoneMu.
func (e *Engine) owePhone(ctx context.Context) {
	now := e.now()
	for _, s := range e.standing(ctx) {
		row := e.phoneRow(ctx, kvPhoneAlert(s.Key))
		if row.Key != "" && row.Entry.Ended.IsZero() {
			continue
		}
		if row.Key == "" {
			row.Entry.First = now
			if since := s.since(); !since.IsZero() && since.Before(now) {
				row.Entry.First = since
			}
			row.Left = now
		} else {
			row = row.seen(now)
		}
		row.phoneAlert, row.Owed = s.phoneAlert, true
		e.savePhoneRow(ctx, row)
	}
}

// standingAlert is an alert whose cause stands and since when (zero when
// that is not known).
type standingAlert struct {
	phoneAlert
	since func() time.Time
}

// standing is every cause only you can end that stands now, as `magnum
// needs` reads them: each agent kind's login or hooks pause, each watch
// paused by a leak and each open PR in needs_attention. What does not read
// is left out: its own row, if any, goes on.
func (e *Engine) standing(ctx context.Context) (out []standingAlert) {
	const title = "Magnum needs you"
	add := func(a phoneAlert, since func() time.Time) {
		if a.Title == "" {
			a.Title = title
		}
		out = append(out, standingAlert{a, since})
	}
	at := func(t time.Time) func() time.Time { return func() time.Time { return t } }
	reasons, err := e.st.KVSince(ctx, store.KVToolPausedReason("*"))
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the pauses for the phone")
	}
	for _, tool := range e.kinds() {
		switch r := reasons[store.KVToolPausedReason(tool)]; r.Value {
		case needyou.CauseLogin:
			add(phoneLogin(tool, e.now()), at(r.At))
		case HooksReviewPauseReason:
			add(phoneHooks(tool), at(r.At))
		}
	}
	watches, err := e.st.KVSince(ctx, store.KVWatchPaused("*"))
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the watches' pauses for the phone")
	}
	for _, w := range e.cfg.Watches {
		if r := watches[store.KVWatchPaused(w.Owner)]; r.Value != "" {
			add(phoneLeak(w.Owner), at(r.At))
		}
	}
	raw, _ := e.getKV(ctx, KVSharedSetup)
	for _, r := range ParseSharedSetups(raw) {
		if r.Open() {
			add(phoneSetup(r), at(r.Since))
		}
	}
	prs, err := e.st.ListPRs(ctx, store.PRFilter{States: []string{store.PRNeedsAttention}, GHOpen: true})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the stuck PRs for the phone")
	}
	for _, pr := range prs {
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			e.warnUnlessStopped(ctx, err, "read a stuck PR's repository for the phone", "pr", pr.ID)
			continue
		}
		kind, _ := e.getKV(ctx, KVPRAttention(pr.ID))
		a := phonePR(repo.FullName(), pr, cmp.Or(kind, attention.KindNoReview))
		a.Title = fmt.Sprintf("Magnum: %s#%d needs attention", repo.Name, pr.Number)
		add(a, func() time.Time {
			since, err := e.st.AttentionRaisedAt(ctx, pr.ID)
			if err != nil {
				e.warnUnlessStopped(ctx, err, "read an attention's start for the phone", "pr", pr.ID)
			}
			return since
		})
	}
	return out
}

// phoneStands reports whether the cause of row's alert still stands.
func (e *Engine) phoneStands(ctx context.Context, row phoneRow) bool {
	switch row.Alert {
	case needyou.AlertLogin:
		p, ok := e.toolPause(ctx, row.Tool)
		return ok && p.Reason == needyou.CauseLogin
	case needyou.AlertHooks:
		p, ok := e.toolPause(ctx, row.Tool)
		return ok && p.Reason == HooksReviewPauseReason
	case needyou.AlertLeak:
		_, ok := e.getKV(ctx, store.KVWatchPaused(row.Owner))
		return ok
	case needyou.AlertSetup:
		r := e.setups.openIn(ctx, row.Owner)
		return r != nil && phoneSetup(r).Key == row.Key
	}
	pr, err := e.st.PRByID(ctx, row.PR)
	switch {
	case err != nil:
		return ctx.Err() != nil // a stop is no end
	case row.Once && !row.Entry.Got():
		return pr.State != store.PRClosed && pr.State != store.PRReleasing && pr.State != store.PRReleased
	}
	return pr.State == store.PRNeedsAttention && strings.EqualFold(pr.GHState, store.GHOpen)
}

// fixerHas reports whether magnum's own fixer or the factory's works on row's
// PR or has it in line: `magnum needs` leaves such a PR out
// (tui.ReviewNeeds), so no sender tells of it meanwhile. A record that does
// not read holds nothing.
func (e *Engine) fixerHas(ctx context.Context, row phoneRow) bool {
	if row.PR == 0 {
		return false
	}
	pr, err := e.st.PRByID(ctx, row.PR)
	if err != nil {
		return false
	}
	if v, ok := e.leaseOf(ctx, pr); ok && v.owned { // the factory's: what magnum held before the handover starts nothing
		return v.fixing() || v.queued()
	}
	if loop, ok, err := e.fixState(ctx, pr.ID); err == nil && ok && loop.Phase == FixPhaseFixing {
		return true
	}
	if raw, ok, err := e.st.GetKV(ctx, KVPRFixHeld(pr.ID)); err == nil && ok {
		_, off, err := e.fixOff(ctx, pr.ID)
		return HeldFixTakes(raw, pr.Muted || off || err != nil)
	}
	return false
}

// sendPhoneRow sends row's message when it is due, one try on a goroutine of
// its own (a try waits up to a minute for the server), and saves row with
// what heard says of it. A message is held while a fixer has the PR
// (fixerHas), and left to the nudge job while it is at work, but not a first
// one it did not get taken within phoneTakeover, which a timer looks at
// (phoneLater). The caller holds phoneMu.
func (e *Engine) sendPhoneRow(ctx context.Context, row phoneRow, heard map[string][]time.Time) {
	now := e.now()
	row.Entry = row.Entry.With(heard[row.Key], now)
	held := e.fixerHas(ctx, row)
	if row.Held && !held {
		row = row.back(now)
	}
	row.Held = held
	e.savePhoneRow(ctx, row)
	left := phoneTakeover - now.Sub(row.Left)
	switch {
	case held, e.phoneBusy[row.Key]:
		return
	case !row.Entry.Got() && left > 0 && (row.Owed || e.d.Notifier.NudgeSends(time.Now())):
		e.phoneLater(row.Key, min(left, phoneTakeover))
		return
	case row.Entry.Got() && e.d.Notifier.NudgeSends(time.Now()):
		return
	case !e.cfg.Nudge.Settings().PushDue(row.Entry, now, time.Time{}):
		return
	}
	words := row.Words
	if row.Alert == needyou.AlertLogin {
		words = needyou.PauseWords(row.Tool, needyou.CauseLogin, row.Entry.First, now) // the day, once it is another
	}
	if row.Entry.LastToday() {
		words += nudge.LastToday
	}
	title, rows, named := row.Title, []phoneRow{row}, map[string]bool{row.Key: true}
	if row.PR != 0 {
		if rows = append(rows, e.phoneOthers(ctx, row, heard)...); len(rows) > 1 {
			title, words, named = e.phoneText(rows)
		}
	}
	if e.phoneBusy == nil {
		e.phoneBusy = map[string]bool{}
	}
	told := make([]phoneTold, len(rows))
	for i, r := range rows {
		e.phoneBusy[r.Key] = true
		told[i] = phoneTold{r.phoneAlert, r.Entry.Tries + 1, i == 0 || e.cfg.Nudge.Settings().PushDue(r.Entry, now, time.Time{}), named[r.Key]}
	}
	if !e.toastAside("phone:"+row.Key, title, words, func(ctx context.Context) error {
		r := e.d.Notifier.Alert(ctx, title, words)
		e.phoneTried(context.WithoutCancel(ctx), told, r)
		return nil
	}) {
		for _, r := range rows {
			delete(e.phoneBusy, r.Key)
		}
	}
}

// phoneOthers are the other PRs' alerts that stand, which one message covers
// with row's: the PRs in needs_attention go together (nudge.PlanPush). One
// that a fixer has, that a message on its way covers or that had its day's
// messages is left out. The caller holds phoneMu.
func (e *Engine) phoneOthers(ctx context.Context, row phoneRow, heard map[string][]time.Time) (out []phoneRow) {
	keys, err := e.st.KVKeys(ctx, kvPhoneAlert("*"))
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the phone's alerts")
		return nil
	}
	now := e.now()
	for _, key := range keys {
		r := e.phoneRow(ctx, key)
		if r.PR == 0 || r.Key == row.Key || e.phoneBusy[r.Key] || !e.phoneStands(ctx, r) || e.fixerHas(ctx, r) {
			continue
		}
		if r = r.seen(now); r.Held {
			r = r.back(now)
		}
		if r.Entry = r.Entry.With(heard[r.Key], now); len(r.Entry.Heard) >= nudge.PushLimit {
			continue
		}
		e.savePhoneRow(ctx, r)
		out = append(out, r)
	}
	return out
}

// phoneText is one message about the PRs of rows, in the nudge job's words,
// and the keys of those it names.
func (e *Engine) phoneText(rows []phoneRow) (title, words string, named map[string]bool) {
	items, entries := make([]needyou.Item, len(rows)), map[string]nudge.PushEntry{}
	for i, r := range rows {
		repo, number, _ := strings.Cut(r.Key, "#")
		n, _ := strconv.Atoi(number)
		items[i] = needyou.Item{Key: r.Key, Kind: needyou.KindPR, Repo: repo, PR: n, Since: r.Entry.First, Cause: r.Cause}
		entries[r.Key] = r.Entry
	}
	u := e.cfg.Nudge.Settings().PushOf(items, entries, e.now())
	named = map[string]bool{}
	for _, a := range u.Alerts {
		named[a.Key] = a.Named
	}
	return u.Title, u.Message, named
}

// phoneLater looks at key's row again after d, unless such a look is
// planned: a slow tick must not hold a first message the nudge job did not
// send. The ticks go on beside it, and stopToasts ends it. The caller holds
// phoneMu.
func (e *Engine) phoneLater(key string, d time.Duration) {
	if e.phoneTimers[key] != nil {
		return
	}
	after := e.phoneAfter
	if after == nil {
		after = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
	if e.phoneTimers == nil {
		e.phoneTimers = map[string]func() bool{}
	}
	e.phoneTimers[key] = after(d, func() { e.phoneLook(key) })
}

// phoneLook is phoneLater's look at key's row.
func (e *Engine) phoneLook(key string) {
	e.toastMu.Lock()
	if e.toastsClosed {
		e.toastMu.Unlock()
		return
	}
	e.toastWG.Add(1)
	e.toastMu.Unlock()
	defer e.toastWG.Done()
	ctx := e.toastCtx
	e.safely(ctx, "phone alert "+key, "", func() {
		e.phoneMu.Lock()
		defer e.phoneMu.Unlock()
		delete(e.phoneTimers, key)
		if row := e.phoneRow(ctx, kvPhoneAlert(key)); row.Key != "" && e.phoneStands(ctx, row) {
			e.sendPhoneRow(ctx, row.seen(e.now()), e.phoneHeard(ctx))
		}
	}, nil)
}

// stopPhone ends the planned looks and the wait of a stall's message, as the
// daemon stops: the next daemon sends what is owed.
func (e *Engine) stopPhone() {
	e.phoneStop()
	e.phoneMu.Lock()
	defer e.phoneMu.Unlock()
	for _, stop := range e.phoneTimers {
		stop()
	}
	clear(e.phoneTimers)
}

// phoneTold is an alert a message covers, which try of its step it was, and
// whether that step was due, not only covered with another's, and whether
// the message names it.
type phoneTold struct {
	phoneAlert
	try   int
	due   bool
	named bool
}

// phoneTried counts a try of a message in the row of each alert it covers
// and records it; one that failed counts for those that were due alone. One
// the shutdown cut short counts for nothing: the next daemon sends it.
func (e *Engine) phoneTried(ctx context.Context, told []phoneTold, r notify.PhoneResult) {
	e.phoneMu.Lock()
	defer e.phoneMu.Unlock()
	for _, a := range told {
		delete(e.phoneBusy, a.Key)
	}
	if r == notify.PhoneCut {
		return
	}
	tries, gaveUp := make([]store.PhoneTry, len(told)), false
	for i, a := range told {
		tries[i] = store.PhoneTry{Alert: a.Alert, Key: a.Key, Try: a.try, Result: string(r)}
		if r != notify.PhoneAccepted && !a.due {
			continue
		}
		row := e.phoneRow(ctx, kvPhoneAlert(a.Key))
		if row.Key == "" {
			row.phoneAlert = a.phoneAlert
		}
		var over bool
		row.Entry, over = row.Entry.Sent(e.now(), r == notify.PhoneAccepted)
		if a.named && r == notify.PhoneAccepted {
			row.Entry.Named = e.now()
		}
		e.savePhoneRow(ctx, row)
		gaveUp = gaveUp || over
	}
	e.recordPhone(ctx, tries, gaveUp)
}

// notePhone records each try of an alert's message to the phone.
func (e *Engine) notePhone(ctx context.Context, alert, key string) func(int, notify.PhoneResult, bool) {
	return func(try int, r notify.PhoneResult, gaveUp bool) {
		e.recordPhone(ctx, []store.PhoneTry{{Alert: alert, Key: key, Try: try, Result: string(r)}}, gaveUp)
	}
}

// recordPhone records a try of one message, by the alerts it covers.
func (e *Engine) recordPhone(ctx context.Context, tries []store.PhoneTry, gaveUp bool) {
	t := tries[0]
	if err := e.st.RecordPhoneTries(ctx, tries, gaveUp); err != nil {
		e.warnUnlessStopped(ctx, err, "a phone alert is not recorded", "alert", t.Alert)
	}
	if t.Result != string(notify.PhoneAccepted) {
		e.log.Warn("a phone alert failed", "alert", t.Alert, "key", t.Key, "try", t.Try, "result", t.Result, "alerts", len(tries))
	}
}

// phoneHeard is when the server took a message about each key in the last
// day.
func (e *Engine) phoneHeard(ctx context.Context) map[string][]time.Time {
	heard, err := e.st.PhoneHeard(ctx, e.now().Add(-nudge.PushDay))
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the phone's record") // the row's own count goes on
	}
	return heard
}

// phoneRow reads the row at kv key; zero when there is none.
func (e *Engine) phoneRow(ctx context.Context, key string) (row phoneRow) {
	if v, ok := e.getKV(ctx, key); ok && json.Unmarshal([]byte(v), &row) != nil {
		return phoneRow{}
	}
	return row
}

func (e *Engine) savePhoneRow(ctx context.Context, row phoneRow) {
	if b, err := json.Marshal(row); err == nil {
		e.setKV(ctx, kvPhoneAlert(row.Key), string(b))
	}
}

// stallOnPhone tells the phone that the loop stands still, on a goroutine of
// its own: the loop that sends every other alert is the one that hangs.
func (e *Engine) stallOnPhone() {
	if !e.phoneOn() {
		return
	}
	const title, words = "Magnum: review daemon stalled", "the review daemon runs but does no work"
	key, last := needyou.DaemonKey(needyou.DaemonReview), e.loopBeat.Ended()
	e.toastAside("phone:"+key, title, words, func(ctx context.Context) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(e.phoneCtx, cancel)() // its waits are long: the stop does not wait for them
		e.d.Notifier.StallAlert(ctx, title, words, func() bool {
			return e.loopBeat.Ended().After(last) || !nudge.MayTell(e.phoneHeard(ctx)[key], e.now())
		}, e.notePhone(ctx, needyou.AlertReviewQuiet, key))
		return nil
	})
}

// phoneLogin and phoneHooks are the alerts of an agent kind's pause.
func phoneLogin(tool string, now time.Time) phoneAlert {
	return phoneAlert{Alert: needyou.AlertLogin, Key: needyou.PauseKey(tool), Tool: tool, Words: needyou.PauseWords(tool, needyou.CauseLogin, now, now)}
}

func phoneHooks(tool string) phoneAlert {
	return phoneAlert{Alert: needyou.AlertHooks, Key: needyou.PauseKey(tool), Tool: tool,
		Words: needyou.PauseWords(tool, needyou.CauseHooks, time.Time{}, time.Time{})}
}

// phoneLeak is the alert of the watch of owner, paused since a review went
// out under the wrong login.
func phoneLeak(owner string) phoneAlert {
	words, _ := needyou.AttentionWords(attention.KindIdentityLeak)
	return phoneAlert{Alert: needyou.AlertLeak, Key: needyou.PauseWatchKey(owner), Owner: owner, Words: words + "; its watch is paused"}
}

// repoShort is the name of repo, "owner/name", without its owner, which no
// message names.
func repoShort(repo string) string { return repo[strings.LastIndexByte(repo, '/')+1:] }

// phoneSetup is the alert of the setup failure several slots of a pool
// share. Its key names the cause too: another one is a message of its own,
// and one that is back goes on with its schedule.
func phoneSetup(r *SharedSetup) phoneAlert {
	return phoneAlert{Alert: needyou.AlertSetup, Key: needyou.PauseSetupKey(r.Pool, r.ID()), Owner: r.Pool, Words: needyou.SetupWords(repoShort(r.Pool))}
}

// phonePR is the alert of a PR in needs_attention for cause.
func phonePR(repo string, pr store.PR, cause string) phoneAlert {
	return phoneAlert{Alert: needyou.AlertAttention, Key: needyou.PRKey(repo, pr.Number), PR: pr.ID, Cause: cause, Words: needyou.AttentionWait(cause),
		Once: cause == needyou.CauseFix}
}

package engine

// What only you can end, on the phone ([herdr] urgent_push). Each alert is a
// row of the registry (kvPhoneAlert) from the moment it is raised until a
// day after its cause ended, with the schedule of its messages
// (nudge.PushEntry). The nudge job sends them while it is at work; the
// daemon looks at every tick (sendPhone) and sends what the job did not:
// silence is worse than a double message. The registry's record of the
// messages the server took (store.PhoneHeard) is the proof, whoever sent
// them.

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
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
// stands: the agent kind, the watch's owner or the PR. Once: it is over when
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
	Once  bool   `json:"once,omitempty"`
}

// phoneRow is an alert and the schedule of its messages.
type phoneRow struct {
	phoneAlert
	Entry nudge.PushEntry `json:"entry"`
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
	row.phoneAlert, row.Entry = a, row.Entry.Seen(e.now())
	e.savePhoneRow(ctx, row)
	e.sendPhoneRow(ctx, row, e.phoneHeard(ctx))
}

// phoneOn reports whether alerts go to a phone.
func (e *Engine) phoneOn() bool {
	return !e.d.DryRun && e.d.Notifier != nil && e.d.Notifier.HasPhone()
}

// sendPhone looks at the alerts on record: it sends each that stands and
// whose message is due, unless the nudge job does, and drops one a day after
// its cause ended.
func (e *Engine) sendPhone(ctx context.Context) {
	if !e.phoneOn() {
		return
	}
	rows, err := e.st.KVValues(ctx, kvPhoneAlert("*"))
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the phone's alerts")
		return
	}
	if len(rows) == 0 {
		return
	}
	heard := e.phoneHeard(ctx)
	e.phoneMu.Lock()
	defer e.phoneMu.Unlock()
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
		row.Entry = row.Entry.Seen(e.now())
		e.sendPhoneRow(ctx, row, heard)
	}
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
	}
	pr, err := e.st.PRByID(ctx, row.PR)
	switch {
	case err != nil:
		return ctx.Err() != nil // a stop is no end
	case row.Once && !row.Entry.Got():
		return pr.State != store.PRClosed && pr.State != store.PRReleasing && pr.State != store.PRReleased
	}
	return pr.State == store.PRNeedsAttention
}

// sendPhoneRow sends row's message when it is due, one try on a goroutine of
// its own (a try waits up to a minute for the server), and saves row with
// what heard says of it. A message is left to the nudge job while it is at
// work, but not a first one it did not get taken within phoneTakeover. The
// caller holds phoneMu.
func (e *Engine) sendPhoneRow(ctx context.Context, row phoneRow, heard map[string][]time.Time) {
	now := e.now()
	row.Entry = row.Entry.With(heard[row.Key], now)
	e.savePhoneRow(ctx, row)
	switch {
	case e.phoneBusy[row.Key]:
		return
	case e.d.Notifier.NudgeSends(time.Now()) && (row.Entry.Got() || now.Sub(row.Entry.First) < phoneTakeover):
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
	if e.phoneBusy == nil {
		e.phoneBusy = map[string]bool{}
	}
	e.phoneBusy[row.Key] = true
	try := row.Entry.Tries + 1
	if !e.toastAside("phone:"+row.Key, row.Title, words, func(ctx context.Context) error {
		r := e.d.Notifier.Alert(ctx, row.Title, words)
		e.phoneTried(context.WithoutCancel(ctx), row.phoneAlert, try, r)
		return nil
	}) {
		delete(e.phoneBusy, row.Key)
	}
}

// phoneTried counts a try of a's message in its row and records it. One the
// shutdown cut short counts for nothing: the next daemon sends it.
func (e *Engine) phoneTried(ctx context.Context, a phoneAlert, try int, r notify.PhoneResult) {
	e.phoneMu.Lock()
	defer e.phoneMu.Unlock()
	delete(e.phoneBusy, a.Key)
	if r == notify.PhoneCut {
		return
	}
	row := e.phoneRow(ctx, kvPhoneAlert(a.Key))
	if row.Key == "" {
		row.phoneAlert = a
	}
	var gaveUp bool
	row.Entry, gaveUp = row.Entry.Sent(e.now(), r == notify.PhoneAccepted)
	e.savePhoneRow(ctx, row)
	e.notePhone(ctx, a.Alert, a.Key)(try, r, gaveUp)
}

// notePhone records each try of an alert's message to the phone.
func (e *Engine) notePhone(ctx context.Context, alert, key string) func(int, notify.PhoneResult, bool) {
	return func(try int, r notify.PhoneResult, gaveUp bool) {
		t := store.PhoneTry{Alert: alert, Key: key, Try: try, Result: string(r)}
		if err := e.st.RecordPhoneTries(ctx, []store.PhoneTry{t}, gaveUp); err != nil {
			e.warnUnlessStopped(ctx, err, "a phone alert is not recorded", "alert", alert)
		}
		if r != notify.PhoneAccepted {
			e.log.Warn("a phone alert failed", "alert", alert, "key", key, "try", try, "result", string(r))
		}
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
	const title, words = "magnum: review daemon stalled", "the review daemon runs but does no work"
	key, last := needyou.DaemonKey(needyou.DaemonReview), e.loopBeat.Ended()
	e.toastAside("phone:"+key, title, words, func(ctx context.Context) error {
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

func phoneHooks() phoneAlert {
	return phoneAlert{Alert: needyou.AlertHooks, Key: needyou.PauseKey(agents.KindCodex), Tool: agents.KindCodex,
		Words: needyou.PauseWords(agents.KindCodex, needyou.CauseHooks, time.Time{}, time.Time{})}
}

// phonePR is the alert of a PR in needs_attention for cause.
func phonePR(repo string, pr store.PR, cause string) phoneAlert {
	return phoneAlert{Alert: needyou.AlertAttention, Key: needyou.PRKey(repo, pr.Number), PR: pr.ID, Words: needyou.AttentionWait(cause),
		Once: cause == needyou.CauseFix}
}

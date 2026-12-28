package buttonserve

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/clauth"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
)

const pausedKey = accountPrefix + "claude"

// fakeClauth is the clauth of the machine, with Claude accounts alone. The daemon's switch makes a name active.
type fakeClauth struct {
	mu       sync.Mutex
	active   string
	used     map[string]float64
	err      error // of Status
	after    error // of Status, from the next switch on
	reads    int
	switches []string
}

func (f *fakeClauth) Status(context.Context) (clauth.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	s, at := clauth.Status{Schema: 2}, time.Now()
	for _, name := range []string{"work", "spare", "third"} {
		s.Profiles = append(s.Profiles, clauth.Profile{Name: name, Harness: "claude", Active: name == f.active, AuthStatus: "ok", FetchStatus: "Fresh", FetchedAt: &at,
			Windows: []clauth.Window{{Label: "7d", Used: f.used[name]}}})
	}
	return s, f.err
}

func (f *fakeClauth) Switch(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.switches, f.active, f.err = append(f.switches, name), name, f.after
	return nil
}

func (f *fakeClauth) is(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// pauses has the review daemon pause Claude for reason.
func (r *rig) pauses(reason string) {
	r.t.Helper()
	for key, value := range map[string]string{store.KVToolPausedUntil("claude"): store.FormatTime(time.Now().Add(72 * time.Hour)), store.KVToolPausedReason("claude"): reason} {
		if err := r.st.SetKV(r.t.Context(), key, value); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *rig) resumes() {
	r.t.Helper()
	for _, key := range []string{store.KVToolPausedUntil("claude"), store.KVToolPausedReason("claude")} {
		if err := r.st.DeleteKV(r.t.Context(), key); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *rig) isPaused() bool {
	_, ok, err := r.st.GetKV(r.t.Context(), store.KVToolPausedReason("claude"))
	if err != nil {
		r.t.Fatal(err)
	}
	return ok
}

// works is one run of the review daemon with its heavy worker.
func (r *rig) works() {
	r.t.Helper()
	r.ticking.Lock()
	defer r.ticking.Unlock()
	if err := r.review.Run(context.WithoutCancel(r.t.Context()), engine.Options{Once: true, NoSignals: true}); err != nil {
		r.t.Errorf("the review daemon: %v", err)
	}
}

// later lets serve read clauth again.
func (r *rig) later() { r.set(func() { r.ahead += accountsEvery }) }

func (r *rig) hasWait(key string) bool {
	r.t.Helper()
	r.server.look(r.t.Context())
	return slices.ContainsFunc(r.list().Waits, func(w buttonwire.Wait) bool { return w.Key == key })
}

func TestAPausedCLIGetsACardAndTheClickSwitchesItsAccount(t *testing.T) {
	r := newRig(t)
	r.serve()
	r.server.look(t.Context())
	r.clauth.is(func() {
		if r.clauth.reads != 0 {
			t.Errorf("clauth was read %d times though nothing is paused", r.clauth.reads)
		}
	})
	r.pauses(string(agents.HealthUsageLimit))
	w := r.post(r.waitOf(pausedKey))
	if w.Title != "Claude is paused" || w.Kind != "paused at a usage limit" || w.Question != "Claude is paused: its account “work” hit a usage limit." || w.Since.IsZero() || w.Link != "" ||
		!strings.Contains(w.Context, "One press switches at once") || !strings.Contains(w.Context, "1 account used up.") {
		t.Errorf("the wait is %+v", w)
	}
	if o := w.Offers[0]; o.Label != "Switch to spare (7d 2%)" || o.Group != buttonwire.GroupOption || len(w.Offers) != 4 {
		t.Fatalf("the buttons are %+v, want one account and three reminders", w.Offers)
	}
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = 50 * time.Millisecond })
	res := r.take(takeOf(w.Offers[0], "e1", ""))
	r.wants("the click", res, buttonwire.StateRunning)
	r.works()
	r.wants("the click", r.ends(res.Receipt), buttonwire.StateDone, "Claude uses the account “spare” now, and its pause is lifted.")
	if r.isPaused() || !slices.Equal(r.clauth.switches, []string{"spare"}) {
		t.Errorf("paused = %v after the switches %q", r.isPaused(), r.clauth.switches)
	}
	if e := r.endedPR(pausedKey); !strings.HasPrefix(e.Words, "Switched to “spare” from Slack at ") {
		t.Errorf("the end is %+v", e)
	}
	r.wants("another click", r.ends(r.take(takeOf(w.Offers[0], "e2", "")).Receipt), buttonwire.StateUsed, "Already switched to “spare” from Slack at ", "changed nothing")
}

func TestACardOfAPauseEndsWithItOrWithItsAccountAlone(t *testing.T) {
	r := newRig(t)
	r.pauses(string(agents.HealthUsageLimit))
	r.serve()
	w := r.post(r.waitOf(pausedKey))
	for name, fails := range map[string]func(){
		"clauth does not read":     func() { r.clauth.err = errors.New("no file") },
		"clauth names none active": func() { r.clauth.active = "" },
		"the account has room now": func() { r.clauth.used["work"] = 1 },
		"the other one has none":   func() { r.clauth.used["spare"] = 99 },
	} {
		r.clauth.is(fails)
		r.later()
		r.server.look(t.Context())
		if l := r.list(); len(l.Ended) != 0 {
			t.Errorf("%s: the card ended: %+v", name, l.Ended)
		}
		r.clauth.is(func() {
			r.clauth.active, r.clauth.err, r.clauth.used = "work", nil, map[string]float64{"work": 100, "spare": 2, "third": 100}
		})
	}

	r.later()
	r.waitOf(pausedKey)
	r.change(func(o *Options) { o.MagnumDB += ".gone" })
	r.server.look(t.Context())
	if l := r.list(); len(l.Ended) != 0 || len(l.Waits) != 1 {
		t.Errorf("magnum's registry does not read, and the list is %+v", l)
	}
	r.change(func(o *Options) { o.MagnumDB = strings.TrimSuffix(o.MagnumDB, ".gone") })

	r.clauth.is(func() { r.clauth.active, r.clauth.used["third"] = "third", 100 }) // clauth's own chain, or you
	r.later()
	next := r.post(r.waitOf(pausedKey))
	if next.Revision <= w.Revision || next.Reminded == w.Reminded || !strings.Contains(next.Question, "“third”") {
		t.Errorf("another account's wait is %+v after %+v, want a message of its own", next, w)
	}
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = 50 * time.Millisecond })
	old := r.take(takeOf(w.Offers[0], "e1", ""))
	r.works()
	r.wants("the old button", r.ends(old.Receipt), buttonwire.StateRefused, "Nothing was done: the active account is “third” now")
	r.resumes()
	if e := r.endedPR(pausedKey); !strings.HasPrefix(e.Words, "The pause is over") {
		t.Errorf("the end is %+v", e)
	}
	r.wants("a click after the pause", r.ends(r.take(takeOf(next.Offers[0], "e2", "")).Receipt), buttonwire.StateStale, "The pause is over", "Nothing was done")
	r.pauses(engine.BudgetPauseReason)
	if r.hasWait(pausedKey) {
		t.Error("a pause of magnum's own cap has a card")
	}
}

func TestAPausedCLIWithoutAUsableAccountHasACardAndNoButton(t *testing.T) {
	r := newRig(t)
	r.clauth.used["spare"] = 96
	r.pauses(string(agents.HealthUsageLimit))
	r.serve()
	if w := r.waitOf(pausedKey); len(w.Offers) != 0 || !strings.Contains(w.Context, "no other account is known to have room") || !strings.Contains(w.Context, "2 accounts used up.") {
		t.Errorf("the wait is %+v", w)
	}
}

// While a switch is not known to have worked, the click runs on past the time after which no daemon takes a new one,
// nothing says that it did nothing, and its card neither ends nor offers another.
func TestAClickWhoseSwitchBeganIsFollowedUntilItsEnd(t *testing.T) {
	r := newRig(t)
	r.pauses(string(agents.HealthUsageLimit))
	r.serve()
	w := r.post(r.waitOf(pausedKey))
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = 50 * time.Millisecond })
	r.clauth.is(func() { r.clauth.after = errors.New("no file") })
	res := r.take(takeOf(w.Offers[0], "e1", ""))
	r.works()
	r.set(func() { r.ahead = requestOver + 5*time.Minute })
	now := func() buttonwire.Result {
		return *r.ask(buttonwire.Request{Type: buttonwire.RequestResult, Receipt: res.Receipt}).Result
	}
	said := func(words string) {
		t.Helper()
		var got buttonwire.Result
		for end := time.Now().Add(15 * time.Second); got.Words != words && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			got = now()
		}
		if got.State != buttonwire.StateRunning || got.Words != words {
			t.Fatalf("the click is %+v, want it running with %q", got, words)
		}
	}
	said(wordsSwitches)
	if r.hasWait(pausedKey) || len(r.list().Ended) != 0 {
		t.Errorf("the list is %+v, want neither the card nor its end", r.list())
	}
	r.set(func() { r.up = false })
	said("The switch began, and the review daemon does not run now. When it starts, it looks whether the switch worked.")
	r.set(func() { r.up = true })
	r.clauth.is(func() { r.clauth.err = nil })
	r.works()
	r.wants("the click", r.ends(res.Receipt), buttonwire.StateDone, "Claude uses the account “spare” now")
	if !slices.Equal(r.clauth.switches, []string{"spare"}) {
		t.Errorf("clauth switched %q", r.clauth.switches)
	}
}

// The daemon's word on a switch that began is never made into "nothing was done".
func TestASwitchThatBeganAndFailedSaysNoMoreThanTheDaemon(t *testing.T) {
	for name, c := range map[string]struct{ result, want string }{
		"began": {"The switch began, but the active account is “third” now.", "The switch began, but the active account is “third” now."},
		"not":   {"that pause is over", "Nothing was done: that pause is over"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.pauses(string(agents.HealthUsageLimit))
			r.serve()
			w := r.post(r.waitOf(pausedKey))
			r.stop()
			c1 := r.cut(w)
			d := accountDesk{reviewDesk{r.st, r.server}}
			if err := d.send(t.Context(), c1); err != nil {
				t.Fatal(err)
			}
			q, err := r.st.RequestByReceipt(t.Context(), c1.receipt)
			if err == nil {
				err = r.st.CompleteRequest(t.Context(), q.ID, store.RequestFailed, c.result)
			}
			if err != nil {
				t.Fatal(err)
			}
			res, err := r.server.step(t.Context(), c1)
			if err != nil || res == nil || res.State != buttonwire.StateRefused || res.Words != c.want {
				t.Errorf("the outcome is %+v, %v, want %q", res, err, c.want)
			}
		})
	}
}

// serve has clauth's status read at most once a minute, whatever the number of looks.
func TestClauthIsReadOnceAMinute(t *testing.T) {
	r := newRig(t)
	r.pauses(string(agents.HealthUsageLimit))
	r.serve()
	for range 5 {
		r.server.look(t.Context())
	}
	r.clauth.is(func() {
		if r.clauth.reads != 1 {
			t.Errorf("clauth was read %d times, want once", r.clauth.reads)
		}
	})
}

// A card that the journal forgot ends once its pause is over, and is not taken for an ended one while clauth names no
// active account.
func TestACardOfAPauseThatALostJournalForgot(t *testing.T) {
	r := newRig(t)
	r.clauth.active = ""
	r.pauses(string(agents.HealthUsageLimit))
	r.serve()
	r.cards[pausedKey] = buttonwire.Card{Key: pausedKey, Revision: 5}
	r.list() // names the card
	r.server.look(t.Context())
	if l := r.list(); len(l.Ended) != 0 {
		t.Errorf("the card ended while its pause stands: %+v", l.Ended)
	}
	r.resumes()
	if e := r.endedPR(pausedKey); e.Revision != 5 {
		t.Errorf("the end is %+v", e)
	}
}

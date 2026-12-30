package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// On a PR magnum fixes itself an agent session's fix off ends by itself too,
// by the rule the factory's does: with a colleague's review after it, or
// after its hour, said once (fix.on). Yours stays. Every reader of the
// opt-out reads it this way, autofix and the look among them.
func TestASessionsFixOffOfAPRMagnumFixesEndsByItself(t *testing.T) {
	storetest.Parallel(t)
	const who = `the agent session "PR shepherd"`
	for _, tc := range []struct {
		name    string
		session string
		login   string // who reviewed after the fix off; "" = nobody
		after   time.Duration
		ended   string
	}{
		{name: "a colleague's review", session: "PR shepherd", login: "rev-ann", after: time.Minute, ended: "rev-ann reviewed the PR after it"},
		{name: "your own review", session: "PR shepherd", login: "zhuravel", after: time.Minute},
		{name: "its hour", session: "PR shepherd", after: fixwork.FixOffSessionSpan, ended: "it was older than 1 hour"},
		{name: "yours", login: "rev-ann", after: 96 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := fixHarness(t)
			pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
			surface := "cli"
			if tc.session == "" {
				surface = fixwork.OffAtTerminal
			}
			id := h.fix(FixPayload{Off: true, OffAt: surface, Session: tc.session})
			h.handle()
			ends := "; the switch-off ends by itself at " + h.clock.Now().Add(time.Hour).Local().Format("Jan 2 15:04") + ", or with the next review of somebody else"
			if tc.session == "" {
				ends = ""
			}
			if res := h.wantDone(id); res != "fix is off for PR #2: autofix leaves it to you; `magnum fix --on` lifts it"+ends {
				t.Fatalf("--off answer = %q", res)
			}
			h.advance(time.Second)
			if tc.login != "" {
				at := h.clock.Now()
				h.setPR("latest_reviews_json", mustJSON(t, []store.LatestReview{{Login: tc.login, State: "CHANGES_REQUESTED", SubmittedAt: &at}}))
			}
			h.advance(tc.after)
			for range 2 {
				o, off, err := h.e.fixOff(h.ctx, pr.ID)
				if err != nil || off != (tc.ended == "") {
					t.Fatalf("fix off = %+v, %v, %v; want it over: %q", o, off, err, tc.ended)
				}
			}
			ev, ok := h.fixEvent("fix.on")
			if tc.ended == "" {
				if ok {
					t.Fatalf("fix.on %+v, want the PR left off", ev)
				}
				return
			}
			if want := "fix is on again: " + who + " had switched it off, and " + tc.ended; !ok || ev.Message != want {
				t.Errorf("fix.on = %+v, %v; want %q", ev, ok, want)
			}
		})
	}
}

// A session's fix off never replaces one that stands: yours stays yours, and
// another session's keeps its time.
func TestASessionsFixOffNeverTakesYoursOver(t *testing.T) {
	h, _ := fixHarness(t)
	pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
	h.fix(FixPayload{Off: true, OffAt: fixwork.OffOnScreen})
	h.handle()
	h.advance(time.Minute)
	id := h.fix(FixPayload{Off: true, OffAt: "cli", Session: "PR shepherd"})
	h.handle()
	if res := h.wantDone(id); !strings.HasPrefix(res, "fix was off for PR #2: you (on the screen) switched it off, since ") {
		t.Errorf("the session's --off: %q", res)
	}
	if o, off, err := h.e.fixOff(h.ctx, pr.ID); err != nil || !off || o.Session != "" {
		t.Fatalf("fix off = %+v, %v, %v; want yours", o, off, err)
	}
}

// Every tick ends the sessions' fix offs that are over, whether anything
// asks for the PR's fixes or not: the board, `magnum status` and the PR's
// status comment read the row itself. Yours stays, and so does the row of a
// PR the factory took over, which is the factory's to end.
func TestEachTickEndsTheSessionsFixOffsThatAreOver(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name, session string
		byFactory     bool
		stays         bool
	}{
		{name: "a session's", session: "PR shepherd"},
		{name: "yours", stays: true},
		{name: "a session's, on a PR the factory fixes", session: "PR shepherd", byFactory: true, stays: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := fixHarness(t)
			pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
			h.fix(FixPayload{Off: true, OffAt: fixwork.OffAtTerminal, Session: tc.session})
			h.handle()
			if tc.byFactory {
				b, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: h.clock.Now()}.Value()
				if err != nil {
					t.Fatal(err)
				}
				if err := h.st.SetKV(h.ctx, fixwork.KVPRFixOwner(pr.ID), b); err != nil {
					t.Fatal(err)
				}
			}
			h.advance(fixwork.FixOffSessionSpan - time.Second)
			h.tick()
			if _, ok := kvValue(h, KVPRFixOff(pr.ID)); !ok {
				t.Fatal("the fix off is gone before its hour")
			}
			h.advance(time.Second)
			h.tick()
			if _, ok := kvValue(h, KVPRFixOff(pr.ID)); ok != tc.stays {
				t.Errorf("the row stands: %v, want %v", ok, tc.stays)
			}
		})
	}
}

// A session that names itself lifts its own fix off alone: yours stays
// through its --on, whatever it switched off before. The session skill has a
// session put its pause back with --on, and a pause it asked for on a PR
// that you had taken out was none.
func TestASessionsFixOnLiftsItsOwnFixOffAlone(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		off  FixPayload
		on   FixPayload
		want string // the answer's start
		left bool
	}{
		{name: "its own", off: FixPayload{OffAt: "cli", Session: "PR shepherd"}, on: FixPayload{Session: "PR shepherd"}, want: "autofix is on again for PR #2"},
		{name: "yours", off: FixPayload{OffAt: fixwork.OffOnScreen}, on: FixPayload{Session: "PR shepherd"},
			want: "fix stays off for PR #2: you (on the screen) switched it off, since ", left: true},
		{name: "another session's", off: FixPayload{OffAt: "cli", Session: "another"}, on: FixPayload{Session: "PR shepherd"},
			want: `fix stays off for PR #2: the agent session "another" switched it off, since `, left: true},
		{name: "yours, by you", off: FixPayload{OffAt: fixwork.OffOnScreen}, want: "autofix is on again for PR #2"},
		{name: "a session's, by you", off: FixPayload{OffAt: "cli", Session: "PR shepherd"}, want: "autofix is on again for PR #2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := fixHarness(t)
			pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
			tc.off.Off, tc.on.On = true, true
			h.fix(tc.off)
			h.handle()
			id := h.fix(tc.on)
			h.handle()
			if res := h.wantDone(id); !strings.HasPrefix(res, tc.want) {
				t.Errorf("--on: %q, want %q", res, tc.want)
			}
			if _, ok := kvValue(h, KVPRFixOff(pr.ID)); ok != tc.left {
				t.Errorf("the fix off stands: %v, want %v", ok, tc.left)
			}
		})
	}
}

// A fix off that does not read may be yours: a session's --off and --on fail
// on it, and nothing is written over it.
func TestASessionNeverWritesOverAFixOffThatDoesNotRead(t *testing.T) {
	storetest.Parallel(t)
	for name, p := range map[string]FixPayload{"--off": {Off: true, OffAt: "cli", Session: "PR shepherd"}, "--on": {On: true, Session: "PR shepherd"}} {
		t.Run(name, func(t *testing.T) {
			h, _ := fixHarness(t)
			pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
			if err := h.st.SetKV(h.ctx, KVPRFixOff(pr.ID), "{"); err != nil {
				t.Fatal(err)
			}
			id := h.fix(p)
			h.handle()
			if state, res := answerOf(h, id); state != store.RequestFailed {
				t.Errorf("%s: %s %q, want it refused", name, state, res)
			}
			if raw, _ := kvValue(h, KVPRFixOff(pr.ID)); raw != "{" {
				t.Errorf("the row became %q", raw)
			}
		})
	}
}

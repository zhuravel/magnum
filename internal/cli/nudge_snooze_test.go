package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/nudge"
)

// snoozedThere makes needs_command print h's list with raw, a JSON value, as
// the snooze of the server's nudges ("" prints none, as an older build
// does), beside a field of a build newer than this one.
func (h *needsHarness) snoozedThere(t *testing.T, raw string) {
	t.Helper()
	h.answer = func(execx.Cmd) (execx.Result, error) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(needsJSONText(t, h.list), &m); err != nil {
			t.Error(err)
		}
		m["a_later_field"] = json.RawMessage(`{"x":1}`)
		if raw != "" {
			m["nudges_snoozed_until"] = json.RawMessage(raw)
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Error(err)
		}
		return execx.Result{Stdout: b}, nil
	}
}

// jsonTime is at as `magnum needs --json` prints a time.
func jsonTime(at time.Time) string { return `"` + at.UTC().Format(time.RFC3339Nano) + `"` }

// `magnum needs --json` carries the snooze of the nudges on its machine
// (Z on a screen there, `magnum nudge snooze`), for the nudges on the Mac
// that read it, and leaves it out with no snooze and after its end.
// `magnum factory status --json`'s needs_you keeps its shape.
func TestNeedsJSONCarriesTheSnoozeOfItsMachine(t *testing.T) {
	f, now := needsFixture(t)
	read := func() (time.Time, bool) {
		t.Helper()
		f.Out.Reset()
		if code := f.run("needs", "--json"); code != 0 {
			t.Fatalf("exit %d: %s", code, f.Err.String())
		}
		var got struct {
			Until *time.Time `json:"nudges_snoozed_until"`
			Count *int       `json:"count"`
		}
		if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil || got.Count == nil {
			t.Fatalf("%v\n%s", err, f.Out.String())
		}
		if got.Until == nil {
			return time.Time{}, false
		}
		return *got.Until, true
	}
	if until, ok := read(); ok {
		t.Errorf("no snooze: the list says one till %v", until)
	}
	want := now.Add(time.Hour)
	if err := writeNudgeSnooze(f.Ctx.Layout, want); err != nil {
		t.Fatal(err)
	}
	if until, ok := read(); !ok || !until.Equal(want) {
		t.Errorf("snoozed till %v: the list says %v, %v", want, until, ok)
	}
	c := loaded(t, f.Ctx)
	_, home, homeOK := factoryStatusRows(c, nil, needsPID, now)
	if b, err := json.Marshal(factoryNeeds(c, needsPID, home, homeOK)); err != nil || strings.Contains(string(b), "snooz") {
		t.Errorf("factory status --json's needs_you changed its shape: %v\n%s", err, b)
	}
	if err := writeNudgeSnooze(f.Ctx.Layout, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if until, ok := read(); ok {
		t.Errorf("a snooze that is over: the list says one till %v", until)
	}
}

// The screens and `magnum nudge snooze` run on the server, so their snooze
// is the server's: the nudges on the Mac, which read the server's list,
// hold for it too. The later of it and of the Mac's own snooze counts, and
// a snooze ended on the server ends for the Mac at the next pass. A server
// of an older build, which says no snooze, holds nothing.
func TestTheNudgesHoldForTheSnoozeOfTheServer(t *testing.T) {
	for _, tc := range []struct {
		name       string
		own, there time.Duration // from the first pass; 0: none
		held       time.Duration // until when the passes are held
	}{
		{"no snooze, or an older server", 0, 0, 0},
		{"the server's", 0, time.Hour, time.Hour},
		{"the Mac's own", time.Hour, 0, time.Hour},
		{"the server's lasts longer", 30 * time.Minute, time.Hour, time.Hour},
		{"the Mac's lasts longer", time.Hour, 30 * time.Minute, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newNeedsHarness(t)
			h.list.Items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
			start, raw := h.now, ""
			if tc.own > 0 {
				if err := writeNudgeSnooze(h.ctx.Layout, start.Add(tc.own)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.there > 0 {
				raw = jsonTime(start.Add(tc.there))
			}
			h.snoozedThere(t, raw)
			n := h.loop(t)
			for _, at := range []time.Duration{0, 31 * time.Minute, 59 * time.Minute} {
				if at >= tc.held {
					break
				}
				h.now = start.Add(at)
				n.pass(t.Context())
				if got := h.said(); len(got) != 0 || n.rec.Hold != nudge.HoldSnoozed {
					t.Fatalf("%s on: said %q, hold %q; want it snoozed", at, got, n.rec.Hold)
				}
			}
			h.now = start.Add(tc.held)
			n.pass(t.Context())
			if got := h.said(); len(got) != 1 || n.rec.Hold != "" {
				t.Errorf("at the snooze's end (%s): said %q, hold %q; want the item said", tc.held, got, n.rec.Hold)
			}
		})
	}

	h := newNeedsHarness(t)
	h.list.Items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	h.snoozedThere(t, jsonTime(h.now.Add(time.Hour)))
	n := h.loop(t)
	n.pass(t.Context())
	if got := h.said(); len(got) != 0 {
		t.Fatalf("said %q while the server is snoozed", got)
	}
	h.now = h.now.Add(30 * time.Second)
	h.snoozedThere(t, "")
	n.pass(t.Context())
	if got := h.said(); len(got) != 1 || n.rec.Hold != "" {
		t.Errorf("the pass after the server's snooze was ended: said %q, hold %q; want the item said", got, n.rec.Hold)
	}
}

// A snooze that does not read, or that ends later than any snooze
// `magnum nudge snooze` takes, holds nothing and costs no list: the nudges
// speak, and the log says so once an hour, never with the value. A server
// whose clock runs a little ahead still holds its longest snooze.
func TestAnOddSnoozeOfTheServerNeverSilencesTheNudges(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		held      bool
	}{
		{"no time", `"SECRET"`, false},
		{"a number", `1798000000`, false},
		{"an object", `{"until":"2026-12-10T13:00:00Z"}`, false},
		{"far away", `"2099-01-01T00:00:00Z"`, false},
		{"past the longest snooze", jsonTime(time.Date(2026, 12, 17, 14, 0, 0, 0, time.Local)), false},
		{"over", jsonTime(time.Date(2026, 12, 10, 11, 0, 0, 0, time.Local)), false},
		{"null", `null`, false},
		{"an offset of a day", `"` + time.Date(2026, 12, 10, 13, 0, 0, 0, time.Local).In(time.FixedZone("", 24*60*60)).Format(time.RFC3339) + `"`, true},
		{"the longest, from a clock ahead", jsonTime(time.Date(2026, 12, 17, 12, 5, 0, 0, time.Local)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newNeedsHarness(t)
			h.list.Items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
			h.snoozedThere(t, tc.raw)
			n := h.loop(t)
			for range 3 {
				n.pass(t.Context())
				h.now = h.now.Add(30 * time.Second)
			}
			if held := n.rec.Hold == nudge.HoldSnoozed; held != tc.held || len(h.said()) != map[bool]int{false: 1}[tc.held] {
				t.Errorf("hold %q, said %q; want held %v", n.rec.Hold, h.said(), tc.held)
			}
			if rec, ok, err := readNudgeRecord(h.ctx.Layout); err != nil || !ok || rec.SnoozedThere.After(h.now) != tc.held {
				t.Errorf("the saved record keeps %v (%v %v); want a snooze %v", rec.SnoozedThere, ok, err, tc.held)
			}
			log := h.log.String()
			odd := slices.Contains([]string{"no time", "a number", "an object", "far away", "past the longest snooze"}, tc.name)
			if got := strings.Count(log, "the snooze that needs_command's list gives"); got != map[bool]int{true: 1}[odd] {
				t.Errorf("the log says the odd snooze %d times (odd %v):\n%s", got, odd, log)
			}
			if strings.Contains(log, "SECRET") || strings.Contains(log, "gave no list") {
				t.Errorf("the log quotes the value, or the list was lost for it:\n%s", log)
			}
		})
	}
}

// While needs_command gives no list, the server's snooze known from the
// last one stands till its own end, over a restart of the nudges too: a
// link that is down does not take back what you said. So the snooze is one
// hold, whose end says the summary of a long one: counted from the link's
// return, it would be a short one, whose end says a reminder.
func TestTheServersSnoozeStandsWhileNeedsCommandFails(t *testing.T) {
	h := newNeedsHarness(t)
	start := h.now
	h.list.Items = []needyou.Item{talkable(12363, "Upgrade Alpine", start)}
	n := h.loop(t)
	n.pass(t.Context())
	if got := h.said(); len(got) != 1 {
		t.Fatalf("the first pass said %q, want the item", got)
	}
	h.now = start.Add(time.Minute)
	snooze := jsonTime(start.Add(20 * time.Minute))
	h.snoozedThere(t, snooze)
	n.pass(t.Context())
	h.answer = func(execx.Cmd) (execx.Result, error) { return execx.Result{Code: 255}, &execx.ExitError{Code: 255} }
	pass := func(at time.Duration, hold string) {
		t.Helper()
		h.now = start.Add(at)
		if err := n.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n.rec.Hold != hold {
			t.Errorf("%s on: hold %q, want %q", at, n.rec.Hold, hold)
		}
	}
	pass(10*time.Minute, nudge.HoldSnoozed)
	n = h.loop(t)
	pass(11*time.Minute, nudge.HoldSnoozed)
	h.snoozedThere(t, snooze)
	pass(12*time.Minute, nudge.HoldSnoozed)
	if got := h.said(); len(got) != 1 {
		t.Errorf("said %q in the server's snooze, want nothing more", got)
	}
	pass(20*time.Minute, "")
	if got := h.said(); len(got) != 2 || !strings.Contains(h.log.String(), "why=summary") {
		t.Errorf("the snooze's end said %q, want one summary of a hold of 19 minutes:\n%s", got, h.log)
	}

	h.snoozedThere(t, jsonTime(start.Add(30*time.Minute)))
	pass(21*time.Minute, nudge.HoldSnoozed)
	h.answer = func(execx.Cmd) (execx.Result, error) { return execx.Result{Code: 255}, &execx.ExitError{Code: 255} }
	pass(29*time.Minute, nudge.HoldSnoozed)
	pass(30*time.Minute, "") // its own end, with no list still
}

// `magnum nudge status` says a snooze and whose it is: this machine's own
// or the server's, each with where to end it, and while needs_command
// gives no list that the server's is the last one known. `magnum nudge
// snooze off` on the Mac ends the Mac's alone, and says that the server's
// goes on.
func TestNudgeStatusSaysWhereTheSnoozeComesFrom(t *testing.T) {
	h := newNeedsHarness(t, daemonRuleExit([]string{"launchctl", "print"}, 113, "Could not find service"))
	h.list.Items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	status := func(args ...string) string {
		t.Helper()
		h.stdout.Reset()
		if code := h.run("nudge", args...); code != 0 {
			t.Fatalf("nudge %v: %d: %s", args, code, h.stderr)
		}
		return h.stdout.String()
	}
	const (
		own   = "snoozed till 12:30 (`magnum nudge snooze off` ends it)\n"
		there = "snoozed till 13:00 on the machine that needs_command reads (`magnum nudge snooze off` there ends it)\n"
	)
	if out := status("status"); !strings.Contains(out, "snoozed: no\n") {
		t.Errorf("no snooze:\n%s", out)
	}
	h.snoozedThere(t, jsonTime(h.now.Add(time.Hour)))
	if out := status("status"); !strings.Contains(out, there) || strings.Contains(out, "snoozed: no") || !strings.Contains(out, "next: nothing while snoozed") {
		t.Errorf("the server's snooze:\n%s", out)
	}
	status("snooze", "30m")
	if out := status("status"); !strings.Contains(out, own) || !strings.Contains(out, there) {
		t.Errorf("both snoozes:\n%s", out)
	}
	h.loop(t).pass(t.Context())
	if out := status("snooze", "off"); !strings.Contains(out, "the server's snooze goes on till 13:00") {
		t.Errorf("snooze off with the server snoozed:\n%s", out)
	}
	h.answer = func(execx.Cmd) (execx.Result, error) { return execx.Result{Code: 255}, &execx.ExitError{Code: 255} }
	if out := status("status"); !strings.Contains(out, strings.TrimSuffix(there, "\n")+", as its last list said\n") {
		t.Errorf("the server's last known snooze, with no list:\n%s", out)
	}
	h.snoozedThere(t, `"2099-01-01T00:00:00Z"`)
	if out := status("status"); !strings.Contains(out, "snoozed: no (") || !strings.Contains(out, "does not count") {
		t.Errorf("an odd snooze:\n%s", out)
	}
	h.snoozedThere(t, "")
	h.loop(t).pass(t.Context())
	if out := status("snooze", "off"); strings.Contains(out, "the server's snooze") {
		t.Errorf("snooze off with no snooze on the server:\n%s", out)
	}
}

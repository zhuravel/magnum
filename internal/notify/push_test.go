package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// An urgent toast's macOS banner plays a sound, so an alert that must not
// be lost is heard; a plain one stays silent.
func TestAnUrgentBannerPlaysASoundAndAPlainOneNone(t *testing.T) {
	for name, c := range map[string]struct {
		urgent bool
		script string
	}{
		"plain":  {false, `display notification "B" with title "T"`},
		"urgent": {true, `display notification "B" with title "T" sound name "Glass"`},
	} {
		t.Run(name, func(t *testing.T) {
			r := osascriptFake()
			n := &Notifier{Runner: r, Enabled: true} // no herdr: straight to osascript
			send := n.Toast
			if c.urgent {
				send = n.ToastUrgent
			}
			if sent, err := send(context.Background(), "", "T", "B", 0); err != nil || !sent {
				t.Fatalf("toast = %v, %v", sent, err)
			}
			assertOsascript(t, r, c.script)
		})
	}
}

// pushProgram is an executable file of the test's own, the program
// [herdr] urgent_push names (never run: the fake runner answers for it).
func pushProgram(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "phone-push")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// pushFake answers osascript and the push program prog (its error err).
func pushFake(prog string, err error) *execx.Fake {
	return &execx.Fake{Rules: []execx.Rule{{Prefix: []string{osascript}}, {Prefix: []string{prog}, Err: err}}}
}

// assertPush checks that r ran prog once, as `notify --source magnum
// --title <title> -- <message>`, marked as a change (a dry run prints it)
// and bounded by its timeout.
func assertPush(t *testing.T, r *execx.Fake, prog, title, message string) {
	t.Helper()
	calls := r.CallsWithPrefix(prog)
	if len(calls) != 1 {
		t.Fatalf("the push ran %d times, want once: %v", len(calls), r.Calls)
	}
	c := calls[0]
	if want := []string{"notify", "--source", "magnum", "--title", title, "--", message}; !reflect.DeepEqual(c.Args, want) {
		t.Errorf("push args = %q, want %q", c.Args, want)
	}
	if !c.Mutates || c.Timeout != 45*time.Second {
		t.Errorf("push mutates %v, timeout %s; want a change bounded by 45s", c.Mutates, c.Timeout)
	}
}

// With [herdr] urgent_push set, an urgent toast also runs that program, in
// addition to the banner (herdr's here), with the toast's cleaned title and
// body: a body that starts with a dash stays the message.
func TestAnUrgentToastAlsoRunsTheUrgentPushProgram(t *testing.T) {
	prog := pushProgram(t, t.TempDir())
	h := newFakeHerdr() // herdr shows it
	r := pushFake(prog, nil)
	n := &Notifier{Herdr: h, Runner: r, Enabled: true, UrgentPush: prog}

	secret := "ghp_" + strings.Repeat("a", 36)
	sent, err := n.ToastUrgent(context.Background(), "", "factory:\n2 need you", "- PR-1 questions\nPR-2 token "+secret, 0)
	if err != nil || !sent {
		t.Fatalf("ToastUrgent = %v, %v", sent, err)
	}
	if len(h.shows) != 1 {
		t.Errorf("herdr showed %d toasts, want the banner (1)", len(h.shows))
	}
	want := h.shows[0]
	if strings.Contains(want.Body, secret) || want.Title != "factory: 2 need you" {
		t.Fatalf("the banner is %+v; want it cleaned", want)
	}
	assertPush(t, r, prog, want.Title, want.Body)
}

// The key may name the program by its name alone: it runs from where PATH
// finds it, by its absolute path, never through a shell.
func TestUrgentPushFindsAProgramByNameOnPATH(t *testing.T) {
	dir := t.TempDir()
	prog := pushProgram(t, dir)
	t.Setenv("PATH", dir)
	r := pushFake(prog, nil)
	n := &Notifier{Runner: r, Enabled: true, UrgentPush: "phone-push"}

	if sent, err := n.ToastUrgent(context.Background(), "", "T", "B", 0); err != nil || !sent {
		t.Fatalf("ToastUrgent = %v, %v", sent, err)
	}
	assertPush(t, r, prog, "T", "B")
}

// An urgent toast with no body pushes its title as the message.
func TestAnUrgentPushWithNoBodySendsTheTitle(t *testing.T) {
	prog := pushProgram(t, t.TempDir())
	r := pushFake(prog, nil)
	n := &Notifier{Runner: r, Enabled: true, UrgentPush: prog}

	if sent, err := n.ToastUrgent(context.Background(), "", "magnum: IDENTITY LEAK", "", 0); err != nil || !sent {
		t.Fatalf("ToastUrgent = %v, %v", sent, err)
	}
	assertPush(t, r, prog, "magnum: IDENTITY LEAK", "magnum: IDENTITY LEAK")
}

// A push that fails, or whose program is not there, is logged and changes
// nothing: the banner still shows and the toast counts as delivered.
func TestAFailedUrgentPushIsLoggedAndTheBannerStillShows(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct {
		key string
		err error
	}{
		"the program fails":   {pushProgram(t, dir), errors.New("exit status 2")},
		"no program is there": {filepath.Join(dir, "missing"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			log := &logBuf{}
			r := pushFake(c.key, c.err)
			st := &fakeStore{send: true}
			n := &Notifier{Store: st, Runner: r, Enabled: true, UrgentPush: c.key, Log: log}

			if sent, err := n.ToastUrgent(context.Background(), "k", "T", "B", time.Hour); err != nil || !sent {
				t.Fatalf("ToastUrgent = %v, %v; want the banner delivered", sent, err)
			}
			assertOsascript(t, r, `display notification "B" with title "T" sound name "Glass"`)
			if len(st.forgot) != 0 {
				t.Errorf("a failed push released the key %v of a delivered toast", st.forgot)
			}
			warns := log.linesAt(slog.LevelWarn)
			if len(warns) != 1 || !strings.Contains(warns[0], "push") {
				t.Errorf("warn lines %q, want one about the push", warns)
			}
		})
	}
}

// Unset, the key runs nothing; set, a plain toast still pushes nothing, and
// neither does an urgent one the dedupe window suppresses.
func TestNoUrgentPushRunsUnlessAnUrgentToastIsDelivered(t *testing.T) {
	prog := pushProgram(t, t.TempDir())
	ctx := context.Background()

	unset := pushFake(prog, nil)
	n := &Notifier{Runner: unset, Enabled: true}
	if sent, err := n.ToastUrgent(ctx, "", "T", "B", 0); err != nil || !sent {
		t.Fatalf("ToastUrgent = %v, %v", sent, err)
	}
	if calls := unset.CallsWithPrefix(prog); len(calls) != 0 {
		t.Errorf("no urgent_push, yet the push ran: %v", calls)
	}

	plain := pushFake(prog, nil)
	n = &Notifier{Runner: plain, Enabled: true, UrgentPush: prog}
	if sent, err := n.Toast(ctx, "", "T", "B", 0); err != nil || !sent {
		t.Fatalf("Toast = %v, %v", sent, err)
	}
	if calls := plain.CallsWithPrefix(prog); len(calls) != 0 {
		t.Errorf("a plain toast pushed: %v", calls)
	}

	held := pushFake(prog, nil)
	n = &Notifier{Store: &fakeStore{send: false}, Runner: held, Enabled: true, UrgentPush: prog}
	if sent, err := n.ToastUrgent(ctx, "k", "T", "B", time.Hour); err != nil || sent {
		t.Fatalf("ToastUrgent = %v, %v; want it suppressed", sent, err)
	}
	if len(held.Calls) != 0 {
		t.Errorf("a suppressed urgent toast ran %v", held.Calls)
	}
}

// An urgent batch's flush is urgent only when an item it sends is not News:
// news alone is a plain toast (its banner silent, no push), and one alert
// that asks something of you beside it makes the flush urgent (the banner's
// sound and the push).
func TestAnUrgentBatchOfNewsAloneIsQuietAndOneWithAnAlertPushes(t *testing.T) {
	prog := pushProgram(t, t.TempDir())
	news := Item{Key: "news", Line: "PR-1 went on by itself", News: true}
	alert := Item{Key: "alert", Line: "PR-2 questions"}
	for name, c := range map[string]struct {
		items  []Item
		urgent bool
		script string
	}{
		"news alone":        {[]Item{news}, false, `display notification "B" with title "T"`},
		"news and an alert": {[]Item{news, alert}, true, `display notification "B" with title "T" sound name "Glass"`},
	} {
		t.Run(name, func(t *testing.T) {
			r := pushFake(prog, nil)
			n := &Notifier{Runner: r, Enabled: true, UrgentPush: prog} // no herdr: straight to osascript
			b := &Batcher{Notifier: n, Urgent: true, Compose: func([]Item) (string, string) { return "T", "B" }}
			for _, it := range c.items {
				b.Add(it)
			}
			res, err := b.flush(context.Background())
			if err != nil || !res.Sent || res.Urgent != c.urgent {
				t.Fatalf("flush = %+v, %v; want it sent, urgent %v", res, err, c.urgent)
			}
			assertOsascript(t, r, c.script)
			if calls := r.CallsWithPrefix(prog); !c.urgent && len(calls) != 0 {
				t.Errorf("a flush of news alone pushed: %v", calls)
			}
			if c.urgent {
				assertPush(t, r, prog, "T", "B")
			}
		})
	}
}

// What makes a flush urgent is the items it sends: an alert the dedupe
// store holds as announced within its Window is not sent again, and the
// news beside it goes out as a plain toast, with no push.
func TestAnUrgentBatchIsUrgentOnlyForTheItemsItSends(t *testing.T) {
	prog := pushProgram(t, t.TempDir())
	c := newClock()
	st := realStore(t, c)
	ctx := context.Background()
	alert := Item{Key: "factory-alert:2", Line: "PR-2 questions", Window: time.Hour}
	if ok, err := st.ShouldSend(ctx, alert.Key, time.Hour); err != nil || !ok {
		t.Fatalf("reserve the alert's key: %v, %v", ok, err)
	}
	r := pushFake(prog, nil)
	n := &Notifier{Store: st, Runner: r, Enabled: true, UrgentPush: prog}
	b := &Batcher{Notifier: n, Urgent: true, Now: c.Now}
	b.Add(Item{Key: "factory-alert:1", Title: "PR-1 went on by itself", Window: time.Hour, News: true})
	b.Add(alert)

	res, err := b.flush(ctx)
	if err != nil || !res.Sent || res.Urgent || len(res.Suppressed) != 1 || res.Suppressed[0].Key != alert.Key {
		t.Fatalf("flush = %+v, %v; want the news sent quiet and the alert suppressed", res, err)
	}
	assertOsascript(t, r, `display notification "" with title "PR-1 went on by itself"`)
	if calls := r.CallsWithPrefix(prog); len(calls) != 0 {
		t.Errorf("the news alone pushed: %v", calls)
	}
}

// Off macOS there is no osascript: a toast herdr cannot show is not shown
// (no surface without herdr, herdr's error with it), osascript never runs,
// and an urgent toast's push still runs, the one way it reaches you there.
func TestOffMacOSNoToastFallsBackToOsascript(t *testing.T) {
	storetest.Serial(t) // swaps the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	prog := pushProgram(t, t.TempDir())
	r := pushFake(prog, nil)
	r.Rules = append(r.Rules, execx.Rule{Prefix: []string{osascript}})
	n := &Notifier{Runner: r, Enabled: true, UrgentPush: prog}
	if sent, err := n.Toast(context.Background(), "", "T", "B", 0); sent || err != nil {
		t.Errorf("a toast with no herdr = %v, %v; want it not shown", sent, err)
	}
	if sent, err := n.ToastUrgent(context.Background(), "", "T", "B", 0); sent || err != nil {
		t.Errorf("an urgent toast with no herdr = %v, %v; want it not shown", sent, err)
	}
	h := newFakeHerdr()
	h.showErr = unavailable()
	n.Herdr = h
	if sent, err := n.Toast(context.Background(), "", "T", "B", 0); sent || !errors.Is(err, herdr.ErrUnavailable) {
		t.Errorf("a toast herdr cannot show = %v, %v; want herdr's error", sent, err)
	}
	if calls := r.CallsWithPrefix(osascript); len(calls) != 0 {
		t.Fatalf("osascript ran off macOS: %v", calls)
	}
	assertPush(t, r, prog, "T", "B")
}

// A machine with nowhere to show a banner (a Linux server, with no herdr or
// no socket of it) is no failure: a batch goes once, its alert reaches the
// phone once, and one line says that no banner shows. A push that fails there
// reached no one, so the batch waits for the next try.
func TestWithNoBannerAnAlertIsPushedOnceAndNothingWaits(t *testing.T) {
	storetest.Serial(t) // swaps the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	prog := pushProgram(t, t.TempDir())
	gone := newFakeHerdr()
	gone.showErr = fmt.Errorf("dial: %w: %w", herdr.ErrUnavailable, syscall.ENOENT)
	away := newFakeHerdr()
	away.showRes = herdr.NotificationResult{Reason: reasonNoClient}
	for name, c := range map[string]struct {
		herdr   HerdrClient
		pushErr error
	}{
		"no herdr":                     {nil, nil},
		"no client":                    {away, nil},
		"no socket":                    {gone, nil},
		"no herdr, and a push refused": {nil, &execx.ExitError{Code: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, clock, l := context.Background(), newClock(), &logBuf{}
			r := pushFake(prog, c.pushErr)
			n := &Notifier{Herdr: c.herdr, Store: realStore(t, clock), Runner: r, Enabled: true, UrgentPush: prog, Log: l}
			for _, urgent := range []bool{false, true} {
				b := &Batcher{Notifier: n, Urgent: urgent, Now: clock.Now}
				b.Add(Item{Key: fmt.Sprintf("k-%v", urgent), Title: "T", Body: "B", Window: time.Hour})
				failed := urgent && c.pushErr != nil
				for range 3 {
					if sent, err := b.Flush(ctx); sent || (err != nil) != failed {
						t.Fatalf("urgent %v: flush = %v, %v; want it not shown, failed %v", urgent, sent, err, failed)
					}
				}
			}
			want := 1
			if c.pushErr != nil {
				want = 3
			}
			if calls := r.CallsWithPrefix(prog); len(calls) != want {
				t.Errorf("%d pushes, want %d: %v", len(calls), want, calls)
			}
			said := 0
			for i, line := range l.lines {
				if l.levels[i] == slog.LevelInfo && strings.Contains(line, "no banner") {
					said++
				}
				if c.pushErr == nil && l.levels[i] >= slog.LevelWarn {
					t.Errorf("a warning for a normal setup: %s", line)
				}
			}
			if said != 1 {
				t.Errorf("%d lines say that no banner shows, want 1: %q", said, l.lines)
			}
		})
	}
}

// A toast that reached you by no way, with no banner here and no push of its
// own, holds its key back from nothing: the next one shows once a client is
// there. Herdr with no client in front shows no banner either.
func TestAToastThatReachedNoOneDoesNotSilenceTheNext(t *testing.T) {
	storetest.Serial(t) // swaps the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	for way, away := range map[string]func(h *fakeHerdr){
		"no socket": func(h *fakeHerdr) { h.showErr = fmt.Errorf("dial: %w: %w", herdr.ErrUnavailable, syscall.ENOENT) },
		"no client": func(h *fakeHerdr) { h.showRes = herdr.NotificationResult{Reason: reasonNoClient} },
	} {
		for name, toast := range map[string]func(*Notifier, context.Context, string, string, string, time.Duration) (bool, error){
			"plain": (*Notifier).Toast, "urgent": (*Notifier).ToastUrgent, "must act": (*Notifier).ToastMustAct,
		} {
			t.Run(way+", "+name, func(t *testing.T) {
				h := newFakeHerdr()
				shown := h.showRes
				away(h)
				n := &Notifier{Herdr: h, Store: realStore(t, newClock()), Enabled: true}
				for _, want := range []bool{false, true} {
					if sent, err := toast(n, t.Context(), "k", "T", "B", time.Hour); sent != want || err != nil {
						t.Fatalf("toast = %v, %v; want shown %v", sent, err, want)
					}
					h.showErr, h.showRes = nil, shown
				}
			})
		}
	}
}

// A must-act alert is marked and checked: its banner says the body, the
// phone fixed words. Each try has a result; a refused one is tried again, at
// most three times; the shutdown's cut is none.
func TestAMustActAlertIsMarkedCheckedAndTriedAgain(t *testing.T) {
	dir := t.TempDir()
	prog := pushProgram(t, dir)
	refused := &execx.ExitError{Code: 1}
	for name, c := range map[string]struct {
		key  string
		errs []error
		want string
	}{
		"accepted":        {prog, []error{nil}, "1 accepted false"},
		"refused once":    {prog, []error{refused, nil}, "1 refused false, 2 accepted false"},
		"never accepted":  {prog, []error{refused, context.DeadlineExceeded, refused}, "1 refused false, 2 timed_out false, 3 refused true"},
		"it cannot start": {prog, []error{errors.New("exec format error"), nil}, "1 program_missing false, 2 accepted false"},
		"no program":      {filepath.Join(dir, "missing"), nil, "1 program_missing false, 2 program_missing false, 3 program_missing true"},
	} {
		t.Run(name, func(t *testing.T) {
			h, i := newFakeHerdr(), 0
			r := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{prog}, Fn: func(execx.Cmd) (execx.Result, error) { i++; return execx.Result{}, c.errs[i-1] }}}}
			n := &Notifier{Herdr: h, Runner: r, Enabled: true, UrgentPush: c.key, Sleep: func(context.Context, time.Duration) error { return nil }}
			var got []string
			note := func(try int, res PhoneResult, gaveUp bool) { got = append(got, fmt.Sprint(try, " ", res, " ", gaveUp)) }
			if sent, err := n.ToastMustAct(t.Context(), "", "T", "a screen's line", 0); err != nil || !sent {
				t.Fatalf("ToastMustAct = %v, %v", sent, err)
			}
			if calls := r.CallsWithPrefix(prog); len(calls) != 0 {
				t.Errorf("the banner pushed %v", calls)
			}
			n.AlertTries(t.Context(), "T", "fixed words", note)
			if s := strings.Join(got, ", "); s != c.want {
				t.Errorf("tries %q, want %q", s, c.want)
			}
			if len(h.shows) != 1 || h.shows[0].Body != "a screen's line" {
				t.Errorf("banners %+v", h.shows)
			}
			for _, call := range r.CallsWithPrefix(prog) {
				if want := []string{"notify", "--error", "--strict", "--source", "magnum", "--title", "T", "--", "fixed words"}; !reflect.DeepEqual(call.Args, want) || call.Timeout < 45*time.Second {
					t.Errorf("args %q (timeout %s), want %q", call.Args, call.Timeout, want)
				}
			}
		})
	}
	cut, cancel := context.WithCancel(t.Context())
	cancel()
	(&Notifier{Runner: pushFake(prog, nil), Enabled: true, UrgentPush: prog}).AlertTries(cut, "T", "w", func(int, PhoneResult, bool) { t.Error("a cut try was told") })
}

// The nudge job's claim holds for a pass of the last five minutes that says
// it: a record that is old, missing, unreadable or says no is none.
func TestTheNudgeJobsClaimIsFreshOrNone(t *testing.T) {
	state := filepath.Join(t.TempDir(), "nudge.json")
	now := time.Now().UTC()
	rec := func(age time.Duration, claims string) string {
		return fmt.Sprintf(`{"at":%q%s}`, now.Add(-age).Format(time.RFC3339), claims)
	}
	for name, c := range map[string]struct {
		rec            string
		sends, watches bool
	}{
		"fresh":              {rec(0, `,"phone":true,"watches":true`), true, true},
		"4 minutes old":      {rec(4*time.Minute, `,"phone":true,"watches":true`), true, true},
		"6 minutes old":      {rec(6*time.Minute, `,"phone":true,"watches":true`), false, false},
		"of the future":      {rec(-time.Hour, `,"phone":true,"watches":true`), false, false},
		"no phone":           {rec(0, `,"phone":false`), false, false},
		"the daemons unread": {rec(0, `,"phone":true`), true, false},
		"another build's":    {rec(0, ""), false, false},
		"not JSON":           {"not json", false, false},
		"missing":            {"", false, false},
	} {
		if c.rec == "" {
			_ = os.Remove(state)
		} else if err := os.WriteFile(state, []byte(c.rec), 0o600); err != nil {
			t.Fatal(err)
		}
		n := &Notifier{NudgeState: state}
		if s, w := n.NudgeSends(now), n.NudgeWatches(now); s != c.sends || w != c.watches {
			t.Errorf("%s: sends %v, watches %v; want %v, %v", name, s, w, c.sends, c.watches)
		}
	}
}

// A daemon's own stall goes to the phone at once, or after a grace when the
// nudge job watches the daemons, unless the phone was told by then.
func TestAStallWaitsForTheNudgeJobAndThenSpeaksItself(t *testing.T) {
	prog := pushProgram(t, t.TempDir())
	state := filepath.Join(t.TempDir(), "nudge.json")
	if err := os.WriteFile(state, fmt.Appendf(nil, `{"at":%q,"watches":true}`, time.Now().Format(time.RFC3339)), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		state string
		told  bool
		waits []time.Duration
		sent  int
	}{
		"no job":             {"", false, nil, 1},
		"the job is silent":  {state, false, []time.Duration{stallGrace}, 1},
		"the job told of it": {state, true, []time.Duration{stallGrace}, 0},
	} {
		var waits []time.Duration
		r := pushFake(prog, nil)
		n := &Notifier{Runner: r, Enabled: true, UrgentPush: prog, NudgeState: c.state,
			Sleep: func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }}
		n.StallAlert(t.Context(), "T", "w", func() bool { return c.told }, func(int, PhoneResult, bool) {})
		if got := len(r.CallsWithPrefix(prog)); got != c.sent || !reflect.DeepEqual(waits, c.waits) {
			t.Errorf("%s: %d messages after %v, want %d after %v", name, got, waits, c.sent, c.waits)
		}
	}
}

// A stall the server refused is owed until a message about it is taken: the
// three tries go again every stallRetry, until one is accepted, the phone
// was told or the loop moved (told), or the daemon stops.
func TestAStallsMessageIsTriedUntilItIsTaken(t *testing.T) {
	prog := pushProgram(t, t.TempDir())
	for name, c := range map[string]struct {
		refused int // the server's first refusals
		toldAt  int // the look from which told says yes; 0: never
		stopAt  int // the wait of stallRetry that the stop cuts; 0: none
		sent    int
	}{
		"taken at the sixth try":   {5, 0, 0, 6},
		"the loop moves meanwhile": {99, 3, 0, 6},
		"the daemon stops":         {99, 0, 2, 6},
	} {
		t.Run(name, func(t *testing.T) {
			sent, looks, long := 0, 0, 0
			r := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{prog}, Fn: func(execx.Cmd) (execx.Result, error) {
				if sent++; sent > 12 {
					t.Fatal("it never ends")
				}
				if sent <= c.refused {
					return execx.Result{}, &execx.ExitError{Code: 1}
				}
				return execx.Result{}, nil
			}}}}
			n := &Notifier{Runner: r, Enabled: true, UrgentPush: prog, Sleep: func(_ context.Context, d time.Duration) error {
				if d != 15*time.Minute {
					return nil
				}
				if long++; long == c.stopAt {
					return context.Canceled
				}
				return nil
			}}
			n.StallAlert(t.Context(), "T", "w", func() bool { looks++; return c.toldAt > 0 && looks >= c.toldAt }, func(int, PhoneResult, bool) {})
			if sent != c.sent {
				t.Errorf("%d messages, want %d", sent, c.sent)
			}
		})
	}
}

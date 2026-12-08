package notify

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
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

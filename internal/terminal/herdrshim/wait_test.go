package herdrshim_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// WaitIdleShell asks the pane's Process every 250 ms (herdr's client's
// pace) and answers once the shell is back in the foreground, with that
// process info: never on a poll that still shows the program.
func TestWaitIdleShellPollsProcessUntilTheShellIsIdle(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "codex", 4001, terminal.StatusWorking)
	r.clock.onSleep = func(n int) {
		if n == 3 {
			r.fake.SetForeground(p[0])
		}
	}
	n := len(r.fake.Calls())
	pi, err := r.shim.WaitIdleShell(r.ctx, p[0], time.Minute)
	if err != nil || !herdr.IdleShell(pi) || pi.PaneID != p[0] {
		t.Fatalf("WaitIdleShell = %+v, %v; want the idle shell of %s", pi, err, p[0])
	}
	if got := methods(r.callsSince(n)); !slices.Equal(got, slices.Repeat([]string{"Process"}, 4)) {
		t.Fatalf("calls %v, want four Process polls", got)
	}
	if got := r.clock.sleeps(); !slices.Equal(got, slices.Repeat([]time.Duration{herdrshim.DefaultPoll}, 3)) {
		t.Fatalf("slept %v, want three of %s", got, herdrshim.DefaultPoll)
	}
}

// A shell that stays busy times out once the whole timeout has passed, with
// herdr's ErrTimeout naming what runs in the foreground, and the last
// process info; a non-positive timeout expires before any call, and the
// caller's own cancel is no timeout.
func TestWaitIdleShellTimesOutNamingTheForeground(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "codex", 4001, terminal.StatusWorking)
	pi, err := r.shim.WaitIdleShell(r.ctx, p[0], time.Second)
	if !herdr.IsTimeout(err) || !errors.Is(err, herdr.ErrTimeout) || !strings.Contains(err.Error(), "the wait for an idle shell ran out after 1s (foreground: codex)") {
		t.Fatalf("a busy shell: err = %v, want herdr's timeout naming codex", err)
	}
	if pi.ForegroundPGID != 4001 || len(pi.Foreground) != 1 || pi.Foreground[0].Name != "codex" {
		t.Fatalf("the last process info %+v, want codex's", pi)
	}
	var slept time.Duration
	for _, d := range r.clock.sleeps() {
		slept += d
	}
	if slept != time.Second {
		t.Fatalf("slept %s in all, want the timeout", slept)
	}

	n := len(r.fake.Calls())
	if _, err := r.shim.WaitIdleShell(r.ctx, p[0], 0); !herdr.IsTimeout(err) || len(r.fake.Calls()) != n {
		t.Fatalf("a zero timeout: err = %v and %d calls, want a timeout and none", err, len(r.fake.Calls())-n)
	}

	ctx, cancel := context.WithCancel(r.ctx)
	r.clock.onSleep = func(int) { cancel() }
	if _, err := r.shim.WaitIdleShell(ctx, p[0], time.Minute); !errors.Is(err, context.Canceled) || herdr.IsTimeout(err) {
		t.Fatalf("the caller's cancel: err = %v, want context.Canceled and no timeout", err)
	}
}

// PaneWaitOutput reads the pane every 250 ms until the caller's pattern
// matches: the shell role's done marker, line-anchored, so the echo of the
// typed command never matches, and the status after it comes back in the
// whole matched line. The source is the caller's (herdr's default, recent,
// when none), the text already there counts, and a pattern or a source the
// contract cannot read is refused before any read.
func TestPaneWaitOutputPollsTheScreenForTheCallersPattern(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	marker := "MAGNUM_DONE_r-1"
	pattern := `(?m)^` + regexp.QuoteMeta(marker) + `(?:[ \t]+\d+)?[ \t]*$`
	r.fake.Print(p[0], `$ codex review; printf '\n`+marker+` %d\n' "$?"`)
	r.clock.onSleep = func(n int) {
		if n == 2 {
			r.fake.Print(p[0], "reviewing\n"+marker+" 3\n$ ")
		}
	}
	n := len(r.fake.Calls())
	m, err := r.shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: pattern, Regex: true, Source: herdr.SourceRecentUnwrapped, Timeout: time.Minute})
	if err != nil || m.MatchedLine != marker+" 3" || m.PaneID != p[0] || !strings.Contains(m.Read.Text, "reviewing") {
		t.Fatalf("PaneWaitOutput = %+v, %v; want the marker's line with status 3", m, err)
	}
	calls := r.callsSince(n)
	if got := methods(calls); !slices.Equal(got, slices.Repeat([]string{"Read"}, 3)) || calls[0].Args[0] != herdr.SourceRecentUnwrapped {
		t.Fatalf("calls %+v, want three reads of recent_unwrapped", calls)
	}
	if got := r.clock.sleeps(); !slices.Equal(got, slices.Repeat([]time.Duration{herdrshim.DefaultPoll}, 2)) {
		t.Fatalf("slept %v, want two of %s", got, herdrshim.DefaultPoll)
	}

	r.clock.onSleep = nil
	n = len(r.fake.Calls())
	m, err = r.shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "reviewing", Timeout: time.Minute})
	if calls := r.callsSince(n); err != nil || m.MatchedLine != "reviewing" || len(calls) != 1 || calls[0].Args[0] != herdr.SourceRecent {
		t.Fatalf("a substring already there: %+v, %v after %+v; want one read of recent", m, err, calls)
	}
	for _, o := range []herdr.WaitOutputOptions{{Match: "(", Regex: true}, {Match: "x", Source: herdr.SourceDetection}} {
		n = len(r.fake.Calls())
		if _, err := r.shim.PaneWaitOutput(r.ctx, p[0], o); !herdr.IsCode(err, herdr.CodeInvalidRequest) || len(r.fake.Calls()) != n {
			t.Errorf("%+v: err = %v after %d calls, want invalid_request and none", o, err, len(r.fake.Calls())-n)
		}
	}
}

// A pattern that never shows times out with herdr's own timeout code once
// o.Timeout has passed; with no timeout the wait lasts until the caller's
// context ends, which is no timeout.
func TestPaneWaitOutputTimesOutAsHerdrDoes(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	_, err := r.shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: time.Second})
	if !herdr.IsCode(err, herdr.CodeTimeout) || !herdr.IsTimeout(err) {
		t.Fatalf("no match: err = %v, want herdr's timeout code", err)
	}
	var slept time.Duration
	for _, d := range r.clock.sleeps() {
		slept += d
	}
	if slept != time.Second {
		t.Fatalf("slept %s in all, want the timeout", slept)
	}
	ctx, cancel := context.WithCancel(r.ctx)
	r.clock.onSleep = func(n int) {
		if n > 40 {
			cancel()
		}
	}
	if _, err := r.shim.PaneWaitOutput(ctx, p[0], herdr.WaitOutputOptions{Match: "never"}); !errors.Is(err, context.Canceled) || herdr.IsTimeout(err) {
		t.Fatalf("no timeout, the caller's cancel: err = %v, want context.Canceled", err)
	}
}

package app

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
)

// A warning the log takes again and again is reported once its hour is over,
// with its whole count, and at most once a day; info lines, a message under
// the limit, a line with a source (a command, a component: its text varies)
// and an audit event's mirror are not counted.
func TestARepeatedLogWarningIsReportedOnceADay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewLogRepeats()
		l := slog.New(c.Handler(slog.NewTextHandler(&bytes.Buffer{}, nil))).With("daemon", "review")
		hour := func(n int) {
			for i := range n {
				l.Warn("heavy job failed", "err", errors.New(strings.Repeat("x", i)))
				l.Info("heavy job done")
				l.Warn("git exited 1", "src", "exec")
				l.Warn("slot broken", "subject", "slot:review1", "kind", "slot.broken")
			}
			l.Error("a rare error")
			if got := c.Take(); len(got) != 0 {
				t.Fatalf("reported %+v before the hour is over", got)
			}
			time.Sleep(time.Hour)
		}
		hour(logRepeatLimit - 1)
		if got := c.Take(); len(got) != 0 {
			t.Fatalf("reported %+v under the limit", got)
		}
		hour(33)
		if got := c.Take(); len(got) != 1 || got[0] != (LogRepeat{Line: "heavy job failed", Count: 33}) {
			t.Fatalf("reported %+v, want the 33 warnings", got)
		}
		hour(40)
		if got := c.Take(); len(got) != 0 {
			t.Fatalf("reported %+v twice in a day", got)
		}
		time.Sleep(24 * time.Hour)
		hour(40)
		if got := c.Take(); len(got) != 1 || got[0].Count != 40 {
			t.Fatalf("reported %+v the next day, want one", got)
		}
	})
}

// The line kept is redacted before it is cut to 80 characters, and a daemon
// that logs ever new messages keeps a bounded number of them.
func TestARepeatedLogLineIsRedactedAndBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewLogRepeats()
		l := slog.New(c.Handler(slog.NewTextHandler(&bytes.Buffer{}, nil)))
		secret := "ghp_" + strings.Repeat("a", 36)
		for range logRepeatLimit {
			l.Warn(strings.Repeat("é", 60) + " " + secret + strings.Repeat("z", 60))
		}
		for i := range 2 * logRepeatMessages {
			l.Warn(strings.Repeat("m", i+1))
		}
		if n := len(c.seen); n > logRepeatMessages {
			t.Fatalf("%d messages kept, want at most %d", n, logRepeatMessages)
		}
		time.Sleep(time.Hour)
		got := c.Take()
		if len(got) != 1 || strings.Contains(got[0].Line, "ghp_") || len([]rune(got[0].Line)) > 80 {
			t.Fatalf("reported %+v, want one redacted line of 80 characters at most", got)
		}
	})
}

// Only the daemon's own logger counts: a CLI command's has nobody to read it.
func TestOnlyTheDaemonCountsItsLogWarnings(t *testing.T) {
	layout := paths.Layout{Home: t.TempDir()}
	if err := layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	for _, daemon := range []bool{true, false} {
		a := &App{Layout: layout}
		if err := a.initLogger(Options{Daemon: daemon}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close() })
		if (a.LogRepeats != nil) != daemon {
			t.Fatalf("daemon %v: counter %v", daemon, a.LogRepeats)
		}
		if daemon {
			if a.Logger.Warn("heavy job failed"); len(a.LogRepeats.seen) != 1 {
				t.Fatalf("the daemon's logger counted %d messages, want 1", len(a.LogRepeats.seen))
			}
		}
	}
}

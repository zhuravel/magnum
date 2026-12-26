package notify

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
)

// missingSocket is a client of a herdr session whose socket file does not
// exist, as your old herdr TUI's is once the panes run on herdr-core. The
// path is short: a socket path past macOS's 104 bytes fails with EINVAL,
// before any lookup of the file.
func missingSocket() *herdr.Client {
	return &herdr.Client{Socket: "/nonexistent/herdr.sock"}
}

// linesAt is the log's lines at level.
func (l *logBuf) linesAt(level slog.Level) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for i, line := range l.lines {
		if l.levels[i] == level {
			out = append(out, line)
		}
	}
	return out
}

// A herdr session whose socket file does not exist is no session: every
// toast, plain or urgent, goes to osascript at once (no retry), and the log
// says so once at Info, never a WARN per toast.
func TestAMissingSocketGoesStraightToOsascriptWithOneInfoLine(t *testing.T) {
	log := &logBuf{}
	r := osascriptFake()
	sl := &sleeper{}
	n := &Notifier{Herdr: missingSocket(), Runner: r, Enabled: true, Sleep: sl.sleep, Log: log}
	ctx := context.Background()

	for i, send := range []func(context.Context, string, string, string, time.Duration) (bool, error){n.Toast, n.ToastUrgent, n.Toast} {
		if sent, err := send(ctx, "", "T", fmt.Sprint("B", i), 0); err != nil || !sent {
			t.Fatalf("toast %d = %v, %v; want shown with osascript", i, sent, err)
		}
	}
	if got := len(r.CallsWithPrefix(osascript)); got != 3 {
		t.Errorf("osascript ran %d times, want once per toast (3)", got)
	}
	if len(sl.waits) != 0 {
		t.Errorf("the urgent toast waited %v for a session that does not exist", sl.waits)
	}
	if warns := log.linesAt(slog.LevelWarn); len(warns) != 0 {
		t.Errorf("warned %q; a missing socket is no failure", warns)
	}
	infos := log.linesAt(slog.LevelInfo)
	if len(infos) != 1 || !strings.Contains(infos[0], "no socket") || !strings.Contains(infos[0], "osascript") {
		t.Fatalf("info lines %q, want one that says the session has no socket and toasts show with osascript", infos)
	}
}

// The line is once per absence: a session that answers again and then loses
// its socket says so again, once.
func TestAMissingSocketIsSaidAgainAfterTheSessionAnswered(t *testing.T) {
	log := &logBuf{}
	h := newFakeHerdr()
	n := &Notifier{Herdr: h, Runner: osascriptFake(), Enabled: true, Log: log}
	ctx := context.Background()
	gone := fmt.Errorf("herdr notification.show: %w: dial unix /x/herdr.sock: %w", herdr.ErrUnavailable, syscall.ENOENT)

	for _, err := range []error{gone, gone, nil, gone, gone} {
		h.showErr = err
		if sent, terr := n.Toast(ctx, "", "T", "B", 0); terr != nil || !sent {
			t.Fatalf("toast = %v, %v", sent, terr)
		}
	}
	var said int
	for _, l := range log.linesAt(slog.LevelInfo) {
		if strings.Contains(l, "no socket") {
			said++
		}
	}
	if said != 2 {
		t.Errorf("said the missing socket %d times, want once per absence (2): %q", said, log.lines)
	}
}

// A socket that exists but does not answer (a stale file, a stalled
// server) is still herdr's failure: the fallback warns, as before.
func TestASocketThatExistsButDoesNotAnswerStillWarns(t *testing.T) {
	for name, err := range map[string]error{
		"stale":   fmt.Errorf("herdr notification.show: %w: %w", herdr.ErrUnavailable, syscall.ECONNREFUSED),
		"stalled": unavailable(),
	} {
		t.Run(name, func(t *testing.T) {
			log := &logBuf{}
			h := newFakeHerdr()
			h.showErr = err
			n := &Notifier{Herdr: h, Runner: osascriptFake(), Enabled: true, Log: log}
			if sent, terr := n.Toast(context.Background(), "", "T", "B", 0); terr != nil || !sent {
				t.Fatalf("toast = %v, %v", sent, terr)
			}
			if warns := log.linesAt(slog.LevelWarn); len(warns) != 1 || !strings.Contains(warns[0], "falling back to osascript") {
				t.Errorf("warn lines %q, want the fallback's", warns)
			}
		})
	}
}

// With no osascript runner, a missing socket is as no herdr at all: nothing
// shows the toast, which is no failure.
func TestAMissingSocketWithNoRunnerShowsNoBanner(t *testing.T) {
	n := &Notifier{Herdr: missingSocket(), Enabled: true}
	for name, send := range map[string]func(context.Context, string, string, string, time.Duration) (bool, error){
		"plain": n.Toast, "urgent": n.ToastUrgent,
	} {
		if sent, err := send(context.Background(), "", "T", "B", 0); sent || err != nil {
			t.Errorf("%s toast = %v, %v; want it not shown", name, sent, err)
		}
	}
}

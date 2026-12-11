package cli

// A screen of yours that runs, as `magnum goto` finds it (internal/screens):
// the factory screen and the PR board each write a record of themselves
// while they run, take the requests goto leaves them every second, and
// tell their record when their terminal gains the focus. `--goto <key>` on
// `magnum factory` and `magnum tui` opens the screen on that wait.

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/screens"
	"github.com/zhuravel/magnum/internal/tui"
)

// screenStart is the start of process pid as the process table says it
// (execx.ProcessStart), the identity a screen's record keeps of its pid; an
// error for a pid no process has. Tests replace it.
var screenStart = func(ctx context.Context, pid int) (string, error) {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return "", err
	}
	return execx.ProcessStart(ctx, &execx.Real{}, pid)
}

// gotoKeep is how long a screen still takes a request of `magnum goto`: one
// older than that (the screen was stopped, a laptop slept) is dropped, and
// so is one the screen kept that long while you were busy (tui.GotoKeep).
const gotoKeep = tui.GotoKeep

// screenSelf is this process's record as a running screen of one kind; nil
// (no layout, a process table that does not answer, a folder that cannot be
// written) records nothing, and goto then opens a screen of its own.
type screenSelf struct {
	dir string

	mu     sync.Mutex
	rec    screens.Record
	closed bool
}

// openScreenSelf writes the record of this process as a running screen of
// kind, its pane the one its environment names (screens.PaneFromEnv), goto
// its opener when the environment says so (screens.EnvOpenedBy), scope a
// narrowed PR board's (nil for none).
func openScreenSelf(ctx context.Context, l paths.Layout, kind string, scope *screens.Scope) *screenSelf {
	if !l.Valid() {
		return nil
	}
	pid := os.Getpid()
	start, err := screenStart(ctx, pid)
	if err != nil {
		return nil
	}
	rec := screens.Record{Kind: kind, PID: pid, Start: start, Started: inspNow().UTC(), Scope: scope,
		ByGoto: os.Getenv(screens.EnvOpenedBy) == screens.OpenedByGoto}
	if p, ok := screens.PaneFromEnv(os.Getenv); ok {
		rec.Pane = &p
	}
	s := &screenSelf{dir: l.Screens(), rec: rec}
	if screens.Save(s.dir, rec) != nil {
		return nil
	}
	return s
}

// close removes the record and any request not taken; a focus told after
// it writes nothing.
func (s *screenSelf) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	_ = screens.Remove(s.dir, s.rec.PID)
}

// focused keeps in the record the time the screen's terminal gained the
// focus at (the screens' Focused option): goto shows the screen you looked
// at last. Once the screen closed, its record stays gone.
func (s *screenSelf) focused(gained bool, at time.Time) {
	if s == nil || !gained {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.rec.Focused = at.UTC()
	_ = screens.Save(s.dir, s.rec)
}

// take is the request goto left the screen, removed as it is read (the
// screens' Goto option), with when goto left it; ok is false for none, and
// for one older than gotoKeep.
func (s *screenSelf) take() (tui.GotoRequest, bool) {
	if s == nil {
		return tui.GotoRequest{}, false
	}
	g, ok, err := screens.TakeGoto(s.dir, s.rec.PID)
	if err != nil || !ok || inspNow().Sub(g.At) > gotoKeep {
		return tui.GotoRequest{}, false
	}
	return tui.GotoRequest{Item: needyou.Item{Key: g.Key, Task: g.Task, Repo: g.Repo, PR: g.PR}, At: g.At}, true
}

// gotoItem is the wait key names as its shape tells it, for a screen that
// shows a wait by its key alone (`--goto`) and for goto's wait that is gone:
// a task's number ("13"); a PR's key ("example/shop#7"), also with what of it
// waits ("example/shop#7 QA on void"); any other key alone ("factory:disk").
func gotoItem(key string) needyou.Item {
	key = strings.TrimSpace(key)
	it := needyou.Item{Key: key}
	if n, err := strconv.ParseInt(key, 10, 64); err == nil && n > 0 {
		it.Task = n
		return it
	}
	ref, _, _ := strings.Cut(key, " ")
	repo, num, ok := strings.Cut(ref, "#")
	owner, name, slash := strings.Cut(repo, "/")
	if n, err := strconv.Atoi(num); ok && slash && owner != "" && name != "" && !strings.Contains(name, "/") && err == nil && n > 0 {
		it.Repo, it.PR = repo, n
	}
	return it
}

// gotoFirst is the wait a screen's --goto names; nil for none.
func gotoFirst(key string) *needyou.Item {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	it := gotoItem(key)
	return &it
}

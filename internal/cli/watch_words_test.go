package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// watch prints herdr's own words, as it did before it read through the
// terminal seam: when herdr is down and when a read times out, in the plain
// loop and in the full-screen viewer, its output is word for word what it
// printed reading herdr's client directly. The errors are the real client's,
// of a socket with no server and of a server that never answers.
func TestWatchSaysWhatHerdrSaid(t *testing.T) {
	down, slow := herdrDownErr(t), herdrTimeoutErr(t)
	watch := func(t *testing.T, readErr error, screen bool) (*actHarness, int) {
		t.Helper()
		h := newActHarness(t)
		pr := h.seedPR("talkable/talkable", 5, store.PRReviewing)
		h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
		h.hd.readErr = readErr
		h.d.Sleep = func(context.Context, time.Duration) error { return errStopWatch }
		if screen {
			h.withWatchScreen(func(ctx context.Context, fetch tui.WatchFetch, _ tui.WatchOptions) error {
				_, err := fetch(ctx)
				if stop := errors.Unwrap(err); stop != nil && errors.Is(readErr, herdr.ErrUnavailable) {
					return stop // RunWatch returns what StopWatch wrapped
				}
				return err
			})
		}
		code := h.cmd("watch", "5")
		return h, code
	}
	for _, screen := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "viewer"}[screen], func(t *testing.T) {
			h, code := watch(t, down, screen)
			want := "magnum watch: herdr is not running (socket " + h.d.Cfg.YourHerdr().Socket + "): start herdr, then retry: " + down.Error() + "\n"
			if code != 1 || h.errb.String() != want {
				t.Errorf("herdr down: exit %d, stderr\n%q\nwant\n%q", code, h.errb.String(), want)
			}
			h, code = watch(t, slow, screen)
			if screen {
				if want := "magnum watch: " + slow.Error() + "\n"; code != 1 || h.errb.String() != want {
					t.Errorf("a read that timed out: exit %d, stderr\n%q\nwant\n%q", code, h.errb.String(), want)
				}
				return
			}
			if want := " · q quits · read failed: " + slow.Error() + "\n"; code != 0 || !strings.Contains(h.out.String(), want) {
				t.Errorf("a read that timed out: exit %d, out\n%q\nwant a header that ends %q", code, h.out.String(), want)
			}
		})
	}
}

// herdrDownErr is herdr's client's error reading a pane of a socket that no
// server listens on.
func herdrDownErr(t *testing.T) error {
	t.Helper()
	dir, err := os.MkdirTemp("", "ww") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	c := &herdr.Client{Socket: filepath.Join(dir, "herdr.sock")}
	_, err = c.PaneRead(t.Context(), "p_1", herdr.ReadOptions{Source: herdr.SourceRecentUnwrapped})
	if !herdr.NoServer(err) {
		t.Fatalf("a read of a socket with no server = %v, want herdr's no-server error", err)
	}
	return err
}

// herdrTimeoutErr is herdr's client's error reading a pane of a server that
// takes the connection and never answers.
func herdrTimeoutErr(t *testing.T) error {
	t.Helper()
	dir, err := os.MkdirTemp("", "wt") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "herdr.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	c := &herdr.Client{Socket: sock, Timeout: 50 * time.Millisecond}
	_, err = c.PaneRead(t.Context(), "p_1", herdr.ReadOptions{Source: herdr.SourceRecentUnwrapped})
	if !herdr.IsTimeout(err) {
		t.Fatalf("a read of a server that never answers = %v, want herdr's timeout", err)
	}
	return err
}

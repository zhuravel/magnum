package slackbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/slackbridge/slacktest"
)

const (
	team    = slacktest.Team
	user    = slacktest.User
	channel = slacktest.Channel
	appID   = slacktest.AppID
)

type object = slacktest.Object

// Short names of the fake Slack's helpers.
var (
	str        = slacktest.Str
	jsonOf     = slacktest.JSON
	reply      = slacktest.Reply
	eventually = slacktest.Eventually
)

func offerID(s string) string { return (s + strings.Repeat("x", 22))[:22] }

// fakeServe is `magnum buttons serve` on a Unix socket.
type fakeServe struct {
	t    *testing.T
	path string
	ln   net.Listener

	mu       sync.Mutex
	list     buttonwire.List
	version  int
	hellos   int
	requests []buttonwire.Request
	take     func(buttonwire.Take) buttonwire.Result
	result   func(receipt string) buttonwire.Result
	drop     int // so many takes are read and get no answer
}

func newServe(t *testing.T, waits ...buttonwire.Wait) *fakeServe {
	t.Helper()
	dir, err := os.MkdirTemp("", "ms") //nolint:usetesting // t.TempDir's path is too long for a Unix socket on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s := &fakeServe{t: t, path: filepath.Join(dir, "s"), version: buttonwire.Version, list: buttonwire.List{Waits: waits}}
	s.start()
	t.Cleanup(func() { s.stop() })
	return s
}

func (s *fakeServe) start() {
	s.t.Helper()
	ln, err := new(net.ListenConfig).Listen(s.t.Context(), "unix", s.path)
	if err != nil {
		s.t.Fatal(err)
	}
	s.ln = ln
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.talk(c)
		}
	}()
}

func (s *fakeServe) stop() { _ = s.ln.Close() }

func (s *fakeServe) talk(c net.Conn) {
	defer c.Close()
	s.mu.Lock()
	version := s.version
	s.mu.Unlock()
	if version != buttonwire.Version {
		_, _ = fmt.Fprintf(c, `{"v":%d,"program":"serve","commit":"x"}`+"\n", version)
		_, _ = io.Copy(io.Discard, c)
		return
	}
	w, err := buttonwire.Handshake(c, buttonwire.Hello{Program: "serve", Commit: "x"})
	if err != nil {
		return
	}
	s.mu.Lock()
	s.hellos++
	s.mu.Unlock()
	for {
		r, err := w.ReadRequest()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && errors.Is(err, buttonwire.ErrInvalid) {
				s.t.Errorf("serve read: %v", err)
			}
			return
		}
		rep := s.answer(r)
		s.mu.Lock()
		lost := r.Type == buttonwire.RequestTake && s.drop > 0
		if lost {
			s.drop--
		}
		s.mu.Unlock()
		if lost {
			return
		}
		_ = w.WriteReply(rep)
	}
}

func (s *fakeServe) answer(r buttonwire.Request) buttonwire.Reply {
	s.mu.Lock()
	s.requests = append(s.requests, r)
	list, take, result := s.list, s.take, s.result
	s.mu.Unlock()
	switch r.Type {
	case buttonwire.RequestList:
		return buttonwire.Reply{Type: buttonwire.ReplyWaits, List: &list}
	case buttonwire.RequestTake:
		if take == nil {
			return buttonwire.Reply{Type: buttonwire.ReplyError, Error: "no"}
		}
		res := take(*r.Take)
		return buttonwire.Reply{Type: buttonwire.ReplyResult, Result: &res}
	case buttonwire.RequestResult:
		res := result(r.Receipt)
		return buttonwire.Reply{Type: buttonwire.ReplyResult, Result: &res}
	}
	return buttonwire.Reply{Type: buttonwire.ReplyOK}
}

func (s *fakeServe) set(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }

func (s *fakeServe) takes() []buttonwire.Take {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []buttonwire.Take
	for _, r := range s.requests {
		if r.Type == buttonwire.RequestTake {
			out = append(out, *r.Take)
		}
	}
	return out
}

func (s *fakeServe) posted() []buttonwire.Posted {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []buttonwire.Posted
	for _, r := range s.requests {
		if r.Type == buttonwire.RequestPosted {
			out = append(out, *r.Posted)
		}
	}
	return out
}

func (s *fakeServe) told(p buttonwire.Posted) {
	s.t.Helper()
	eventually(s.t, fmt.Sprintf("serve told %+v", p), func() bool { return slices.Contains(s.posted(), p) })
}

type anyPeer struct{ err error }

func (p anyPeer) Check(*net.UnixConn) error { return p.err }

// syncBuffer keeps the log of a run.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// rig is one magnum-slack between the two fakes. run can be called again after stop: the restart.
type rig struct {
	t     *testing.T
	slack *slacktest.Slack
	serve *fakeServe
	opts  Options
	log   *syncBuffer
	stop  func()
}

func testTiming() Timing {
	return Timing{
		List: 15 * time.Millisecond, Follow: 10 * time.Millisecond, Health: 15 * time.Millisecond, Pace: time.Millisecond,
		Ping: time.Minute, PongWait: 100 * time.Millisecond, Click: 2 * time.Second, Ack: 2500 * time.Millisecond, GiveUp: 10 * time.Second, Drain: 2 * time.Second,
		BackoffMin: 10 * time.Millisecond, BackoffMax: 40 * time.Millisecond, Refused: 50 * time.Millisecond, API: 5 * time.Second,
	}
}

func newRig(t *testing.T, waits ...buttonwire.Wait) *rig {
	t.Helper()
	r := &rig{t: t, slack: slacktest.New(t), serve: newServe(t, waits...), log: new(syncBuffer)}
	health := t.TempDir()
	r.opts = Options{
		Config: Config{Socket: r.serve.path, ServeUID: 1, ServeCgroup: "/system.slice/magnum-buttons.service", Team: team, User: user, Channel: channel,
			StateDir: t.TempDir(), HealthFile: filepath.Join(health, "health.json")},
		App: Token{r.slack.App}, Bot: Token{r.slack.Bot}, Peer: anyPeer{}, Commit: "abc", Log: slog.New(slog.NewJSONHandler(r.log, nil)),
		APIBase: r.slack.API(), LinkOK: func(u *url.URL) bool { return u.Scheme == "ws" }, Timing: testTiming(),
	}
	t.Cleanup(func() {
		if r.stop != nil {
			r.stop()
		}
		r.noSecret()
	})
	return r
}

func (r *rig) run() *rig {
	r.t.Helper()
	// What the test set on the fakes before this happens before what their goroutines read under the locks.
	r.serve.set(func() {})
	r.slack.Made("")
	b, err := New(r.opts)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background()) // the run outlives t.Context, to end cleanly in the cleanup
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	r.stop = func() {
		r.stop = nil
		cancel()
		select {
		case err := <-done:
			if err != nil {
				r.t.Errorf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			r.t.Error("Run did not end")
		}
	}
	return r
}

// noSecret checks that nothing the run wrote holds a token or a Socket Mode ticket.
func (r *rig) noSecret() {
	r.t.Helper()
	all := r.log.String()
	for _, dir := range []string{r.opts.Config.StateDir, filepath.Dir(r.opts.Config.HealthFile)} {
		files, _ := filepath.Glob(filepath.Join(dir, "*"))
		for _, f := range files {
			b, _ := os.ReadFile(f)
			all += string(b)
		}
	}
	for _, s := range []string{r.slack.App, r.slack.Bot, slacktest.Ticket} {
		if strings.Contains(all, s) {
			r.t.Error("a secret in the log, the state or the health file")
		}
	}
}

func (r *rig) state() string {
	b, _ := os.ReadFile(filepath.Join(r.opts.Config.StateDir, stateFile))
	return string(b)
}

func (r *rig) health() Health {
	r.t.Helper()
	var h Health
	b, _ := os.ReadFile(r.opts.Config.HealthFile)
	_ = json.Unmarshal(b, &h)
	return h
}

func (r *rig) healthIs(s HealthState) {
	r.t.Helper()
	eventually(r.t, "health "+string(s), func() bool { return r.health().State == s })
}

// aWait is a question with two answers, one of them only in Magnum, a form and a reminder.
func aWait() buttonwire.Wait {
	return buttonwire.Wait{
		Key: "factory/7", Revision: 3, AskedRevision: 12, Title: "EX-7 the export", Link: "https://example.com/EX-7", Kind: "a question", Question: "Keep the old column?",
		Since:   time.Unix(1700000000, 0),
		Options: []buttonwire.Option{{Label: "Keep it", Means: "both stay", Recommended: true}, {Label: "Rename it"}, {Label: "Drop the task", OnlyInMagnum: true}},
		Offers: []buttonwire.Offer{
			{ID: offerID("keep"), Label: "Keep it", Style: buttonwire.StylePrimary, Group: buttonwire.GroupOption, Number: 1},
			{ID: offerID("rename"), Label: "Rename it", Group: buttonwire.GroupOption, Number: 2},
			{ID: offerID("own"), Label: "Answer in my words", Group: buttonwire.GroupOwnWords},
			{ID: offerID("hour"), Label: "In 1 hour", Group: buttonwire.GroupRemind},
		},
	}
}

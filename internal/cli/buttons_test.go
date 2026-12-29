package cli

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/buttonserve"
	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// newButtonsHarness is a control harness with the buttons on, whose serve ends with stop and trusts every peer.
func newButtonsHarness(t *testing.T) (h *actHarness, f *fakeFactoryDaemon, dir string, stop context.CancelFunc) {
	t.Helper()
	h, f = newControlHarness(t)
	h.c.preset.Buttons = config.Buttons{Enabled: true, SlackTeam: "T0000000000", SlackUser: "U0000000000"}
	dir, err := os.MkdirTemp("", "bc") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx, stop := context.WithCancel(t.Context())
	old := buttonsSys
	t.Cleanup(func() { stop(); buttonsSys = old })
	buttonsSys.Signals = func() (context.Context, context.CancelFunc) { return ctx, func() {} }
	buttonsSys.Getenv = func(string) string { return dir }
	buttonsSys.Peer = func(int) (buttonserve.PeerCheck, error) { return func(*net.UnixConn) error { return nil }, nil }
	return h, f, dir, stop
}

func TestButtonsServeSaysWhyItDoesNotStartInItsExitStatus(t *testing.T) {
	serve := []string{"serve", "--peer-uid", "1001"}
	for name, tc := range map[string]struct {
		change func(h *actHarness, dir string)
		args   []string
		code   int
		words  string
	}{
		"off": {func(h *actHarness, _ string) { h.c.preset.Buttons.Enabled = false }, serve, 3, "the buttons are off"},
		"no peer check": {func(*actHarness, string) {
			buttonsSys.Peer = func(int) (buttonserve.PeerCheck, error) { return nil, buttonserve.ErrNoPeerCheck }
		}, serve, 4, buttonserve.ErrNoPeerCheck.Error()},
		"no directory":      {func(*actHarness, string) { buttonsSys.Getenv = func(string) string { return "" } }, serve, 4, "$RUNTIME_DIRECTORY"},
		"two directories":   {func(*actHarness, string) { buttonsSys.Getenv = func(string) string { return "/run/a:/run/b" } }, serve, 4, "$RUNTIME_DIRECTORY"},
		"no user id":        {nil, serve[:1], 2, "--peer-uid"},
		"an argument":       {nil, append(slices.Clone(serve), "now"), 2, `unexpected argument "now"`},
		"no subcommand":     {nil, nil, 2, "name a subcommand"},
		"a file is there":   {func(_ *actHarness, dir string) { _ = os.WriteFile(filepath.Join(dir, buttonsSocket), nil, 0o600) }, serve, 4, "is no socket"},
		"a file in its way": {nil, []string{"serve", "--peer-uid", "1001", "--socket", "/etc/hosts/buttons.sock"}, 4, "not a directory"},
		"a long path":       {nil, []string{"serve", "--peer-uid", "1001", "--socket", "/" + strings.Repeat("s", 120)}, 4, "must be under"},
		"another one runs":  {func(h *actHarness, _ string) { h.holdButtonsLock() }, serve, 1, "another one runs"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, dir, _ := newButtonsHarness(t)
			if tc.change != nil {
				tc.change(h, dir)
			}
			if code := execute(h.c, append([]string{"buttons"}, tc.args...)); code != tc.code {
				t.Errorf("exit %d, want %d", code, tc.code)
			}
			if !strings.Contains(h.errb.String(), tc.words) {
				t.Errorf("it said %q, want %q", h.errb.String(), tc.words)
			}
		})
	}
}

func (h *actHarness) holdButtonsLock() {
	h.t.Helper()
	if err := h.c.Layout.EnsureDirs(); err != nil {
		h.t.Fatal(err)
	}
	unlock, held, err := engine.AcquireLock(h.c.Layout.ButtonsLock())
	if err != nil || held {
		h.t.Fatal(held, err)
	}
	h.t.Cleanup(unlock)
}

func TestButtonsServeListsAQuestionQueuesTheClickAndEndsOnASignal(t *testing.T) {
	h, f, dir, stop := newButtonsHarness(t)
	f.pid = 4300
	reg := registrytest.OpenFile(t, h.c.Layout.FactoryDB(), registry.Options{})
	task, err := reg.CreateTask(t.Context(), registry.Task{JiraKey: "PR-12345", Kind: "feature", Repo: "example/shop", Title: "Coupon expiry",
		State: registry.TaskNeedsYou, Stage: "questions"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.ReplaceQuestions(t.Context(), task.ID, 1, []registry.Question{{Text: "When?", RaisedBy: "fx-investigator", Kind: registry.QuestionOrdinary,
		Recommended: -1, Options: []registry.Option{{Label: "Now", Effect: registry.OptionText}}}}); err != nil {
		t.Fatal(err)
	}
	done, ask := h.serveButtons(dir)
	l := ask(buttonwire.Request{Type: buttonwire.RequestList}).List
	if len(l.Waits) != 1 || !strings.HasPrefix(l.Waits[0].Title, "PR-12345: ") || l.Waits[0].Question != "When?" {
		t.Fatalf("the list is %+v", l)
	}
	x := l.Waits[0]
	ask(buttonwire.Request{Type: buttonwire.RequestPosted, Posted: &buttonwire.Posted{Key: x.Key, Revision: x.Revision, Channel: "C0000000000", TS: "1.1"}})
	res := ask(buttonwire.Request{Type: buttonwire.RequestTake, Take: &buttonwire.Take{Offer: x.Offers[0].ID, Team: "T0000000000", User: "U0000000000",
		Envelope: "e1", Channel: "C0000000000", TS: "1.1"}}).Result
	if res.State != buttonwire.StateRunning {
		t.Errorf("the click: %+v, want it running: nobody answers the request here", res)
	}
	stop()
	if code := <-done; code != 0 {
		t.Errorf("exit %d after a signal, want 0: %s", code, h.errb.String())
	}
	reqs, err := reg.RecentRequests(t.Context(), 10)
	if err != nil || len(reqs) != 1 || reqs[0].Kind != factory.ReqAnswer || f.kicks != 1 {
		t.Errorf("the requests are %+v, %v, and %d kicks; want one answer and one kick", reqs, err, f.kicks)
	}
	if s := h.errb.String(); strings.Contains(s, x.Offers[0].ID) || !strings.Contains(s, "started") || !strings.Contains(s, "ended") {
		t.Errorf("the log is %s", s)
	}
}

// serveButtons runs serve and gives its exit status to come, and what asks it as magnum-slack does.
func (h *actHarness) serveButtons(dir string) (exit <-chan int, ask func(buttonwire.Request) buttonwire.Reply) {
	h.t.Helper()
	t := h.t
	done := make(chan int, 1)
	go func() { done <- execute(h.c, []string{"buttons", "serve", "--peer-uid", "1001"}) }()
	socket := filepath.Join(dir, buttonsSocket)
	var conn net.Conn
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(5 * time.Millisecond) { // the file is there a moment before the listen
		var err error
		if conn, err = new(net.Dialer).DialContext(t.Context(), "unix", socket); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("no socket that answers in 15 s: %v", err)
		}
	}
	t.Cleanup(func() { _ = conn.Close() })
	w, err := buttonwire.Handshake(conn, buttonwire.Hello{Program: "magnum-slack"})
	if err != nil {
		t.Fatal(err)
	}
	ask = func(req buttonwire.Request) buttonwire.Reply {
		t.Helper()
		if err := w.WriteRequest(req); err != nil {
			t.Fatal(err)
		}
		rep, err := w.ReadReply()
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	return done, ask
}

// A parked PR of magnum's own registry: the click becomes a review request of the review daemon, which is woken, and
// the factory daemon hears nothing.
func TestButtonsServeHandsAReviewToTheReviewDaemon(t *testing.T) {
	h, f, dir, stop := newButtonsHarness(t)
	h.c.preset.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}, Identity: "zhuravel"}}
	registrytest.OpenFile(t, h.c.Layout.FactoryDB(), registry.Options{})
	kicks := 0
	buttonsSys.Kick = func(paths.Layout) (int, error) { kicks++; return 3, nil }
	buttonsSys.Alive = func(paths.Layout) (int, error) { return 3, nil }
	repo, err := h.st.UpsertRepo(t.Context(), store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", Mode: store.RepoModePool})
	if err != nil {
		t.Fatal(err)
	}
	up, err := h.st.UpsertPRFromGitHub(t.Context(), store.GitHubPR{RepoID: repo.ID, NodeID: "PR_7", Number: 7, URL: "https://github.com/example/shop/pull/7",
		HeadSHA: "0123456789abcdef", GHState: store.GHOpen, InitialState: store.PRNeedsAttention, Identity: "zhuravel"})
	if err == nil {
		err = h.st.SetKV(t.Context(), engine.KVPRAttention(up.PR.ID), attention.KindNoReview)
	}
	if err == nil {
		_, err = h.st.AppendEvent(t.Context(), store.Event{Level: "warn", Subject: new("pr:example/shop#7"), Kind: store.EventPRNeedsAttention, Message: attention.KindNoReview})
	}
	if err != nil {
		t.Fatal(err)
	}
	done, ask := h.serveButtons(dir)
	l := ask(buttonwire.Request{Type: buttonwire.RequestList}).List
	if len(l.Waits) != 1 || l.Waits[0].Key != "example/shop#7" || l.Waits[0].Offers[0].Label != "Review again" {
		t.Fatalf("the list is %+v", l)
	}
	x := l.Waits[0]
	ask(buttonwire.Request{Type: buttonwire.RequestPosted, Posted: &buttonwire.Posted{Key: x.Key, Revision: x.Revision, Channel: "C0000000000", TS: "1.1"}})
	ask(buttonwire.Request{Type: buttonwire.RequestTake, Take: &buttonwire.Take{Offer: x.Offers[0].ID, Team: "T0000000000", User: "U0000000000",
		Envelope: "e1", Channel: "C0000000000", TS: "1.1"}})
	stop()
	if code := <-done; code != 0 {
		t.Errorf("exit %d after a signal, want 0: %s", code, h.errb.String())
	}
	reqs, err := h.st.RecentRequests(t.Context(), 10)
	if err != nil || len(reqs) != 1 || reqs[0].Kind != engine.ReqReview || reqs[0].Receipt == "" || kicks != 1 || f.kicks != 0 {
		t.Errorf("the requests are %+v, %v, with %d kicks of the review daemon and %d of the factory's; want one review and one kick", reqs, err, kicks, f.kicks)
	}
}

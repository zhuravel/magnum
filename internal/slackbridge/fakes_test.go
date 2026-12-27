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
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

const (
	team    = "T0EXAMPLE"
	user    = "U0EXAMPLE"
	channel = "C0EXAMPLE"
	appID   = "A0EXAMPLE"
	secretT = "ticket-of-the-link"
)

// Token-shaped strings are built here, so that no file holds one.
func fakeToken(kind string) Token {
	return Token{strings.Join([]string{kind, "1", "for", "the", "tests", "0123456789"}, "-")}
}

func offerID(s string) string { return (s + strings.Repeat("x", 22))[:22] }

type object = map[string]any

func str(v any, path ...any) string { s, _ := dig(v, path...).(string); return s }

func dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(object)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func jsonOf(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	return b.String()
}

type call struct {
	method string
	body   object
}

// fakeSlack is Slack's Web API and Socket Mode on loopback.
type fakeSlack struct {
	t   *testing.T
	srv *httptest.Server
	bot Token
	app Token

	mu       sync.Mutex
	calls    []call
	messages map[string]object // by ts, as they stand
	order    []string
	conns    []*fakeConn
	acks     map[string]object
	next     int
	// answer, when set, may answer a call itself (true: it did).
	answer func(w http.ResponseWriter, method string, body object) bool
	silent bool // a connection never reads, so it answers no ping
}

type fakeConn struct {
	ws     *websocket.Conn
	link   string
	closed chan struct{}
}

func newSlack(t *testing.T) *fakeSlack {
	t.Helper()
	s := &fakeSlack{t: t, bot: fakeToken("xoxb"), app: fakeToken("xapp"), messages: map[string]object{}, acks: map[string]object{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *fakeSlack) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/link" {
		s.link(w, r)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	want := s.bot
	if method == "apps.connections.open" {
		want = s.app
	}
	raw, _ := io.ReadAll(r.Body)
	var body object
	_ = json.Unmarshal(raw, &body)
	if strings.Contains(string(raw), want.s) || r.URL.RawQuery != "" {
		s.t.Errorf("%s: a token or a query outside the Authorization header", method)
	}
	s.mu.Lock()
	s.calls = append(s.calls, call{method, body})
	answer := s.answer
	s.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+want.s {
		reply(w, object{"ok": false, "error": "invalid_auth"})
		return
	}
	if answer != nil && answer(w, method, body) {
		return
	}
	s.do(w, method, body)
}

func reply(w http.ResponseWriter, v object) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// do is Slack's own answer.
func (s *fakeSlack) do(w http.ResponseWriter, method string, body object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch method {
	case "auth.test":
		w.Header().Set("X-OAuth-Scopes", "chat:write")
		reply(w, object{"ok": true, "url": "https://example.slack.com/", "team": "Hidden Team", "team_id": team, "user_id": "UBOT", "bot_id": "BBOT"})
	case "apps.connections.open":
		s.next++
		reply(w, object{"ok": true, "url": fmt.Sprintf("ws%s/link?ticket=%s-%d", strings.TrimPrefix(s.srv.URL, "http"), secretT, s.next)})
	case "chat.postMessage":
		s.next++
		ts := fmt.Sprintf("1700000000.%06d", s.next)
		s.messages[ts], s.order = body, append(s.order, ts)
		reply(w, object{"ok": true, "ts": ts, "channel": channel})
	case "chat.update":
		ts := str(body, "ts")
		if s.messages[ts] == nil {
			reply(w, object{"ok": false, "error": "message_not_found"})
			return
		}
		s.messages[ts] = body
		reply(w, object{"ok": true, "ts": ts, "channel": channel})
	default:
		reply(w, object{"ok": true})
	}
}

func (s *fakeSlack) link(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c := &fakeConn{ws: ws, link: r.URL.RawQuery, closed: make(chan struct{})}
	defer close(c.closed)
	_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"hello","num_connections":1,"connection_info":{"app_id":"`+appID+`"}}`))
	s.mu.Lock()
	s.conns = append(s.conns, c)
	silent := s.silent
	s.mu.Unlock()
	if silent {
		<-r.Context().Done()
		return
	}
	for {
		_, b, err := ws.Read(r.Context())
		if err != nil {
			return
		}
		var ack object
		_ = json.Unmarshal(b, &ack)
		s.mu.Lock()
		s.acks[str(ack, "envelope_id")] = ack
		s.mu.Unlock()
	}
}

func (s *fakeSlack) conn(i int) *fakeConn {
	s.t.Helper()
	var c *fakeConn
	eventually(s.t, fmt.Sprintf("connection %d", i+1), func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.conns) > i {
			c = s.conns[i]
		}
		return c != nil
	})
	return c
}

func (s *fakeSlack) send(c *fakeConn, v any) {
	s.t.Helper()
	b, _ := json.Marshal(v)
	if err := c.ws.Write(s.t.Context(), websocket.MessageText, b); err != nil {
		s.t.Fatalf("send: %v", err)
	}
}

// deliver sends an interaction on the newest connection and waits for its acknowledgement.
func (s *fakeSlack) deliver(envelope string, payload object) object {
	s.t.Helper()
	var c *fakeConn
	eventually(s.t, "a connection that is up", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.conns) == 0 {
			return false
		}
		c = s.conns[len(s.conns)-1]
		select {
		case <-c.closed:
			return false
		default:
			return true
		}
	})
	s.mu.Lock()
	delete(s.acks, envelope)
	s.mu.Unlock()
	s.send(c, object{"type": "interactive", "envelope_id": envelope, "accepts_response_payload": payload["type"] == "view_submission", "payload": payload})
	return s.ack(envelope)
}

func (s *fakeSlack) ack(envelope string) object {
	s.t.Helper()
	var a object
	eventually(s.t, "the acknowledgement of "+envelope, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		a = s.acks[envelope]
		return a != nil
	})
	return a
}

func (s *fakeSlack) made(method string) []object {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []object
	for _, c := range s.calls {
		if c.method == method {
			out = append(out, c.body)
		}
	}
	return out
}

func (s *fakeSlack) onCall(f func(w http.ResponseWriter, method string, body object) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = f
}

// message waits for the i-th message posted and gives its ts.
func (s *fakeSlack) message(i int) string {
	s.t.Helper()
	var ts string
	eventually(s.t, fmt.Sprintf("message %d", i+1), func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.order) > i {
			ts = s.order[i]
		}
		return ts != ""
	})
	return ts
}

func (s *fakeSlack) shown(ts string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return jsonOf(s.messages[ts])
}

func (s *fakeSlack) shows(ts, words string) {
	s.t.Helper()
	eventually(s.t, fmt.Sprintf("%q in the message", words), func() bool { return strings.Contains(s.shown(ts), words) })
}

// element finds a button or menu of a message by its label's end.
func (s *fakeSlack) element(ts, label string) (block string, el object) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	blocks, _ := s.messages[ts]["blocks"].([]any)
	for _, b := range blocks {
		els, _ := dig(b, "elements").([]any)
		for _, e := range els {
			if strings.HasSuffix(str(e, "text", "text"), label) || strings.HasSuffix(str(e, "placeholder", "text"), label) {
				return str(b, "block_id"), e.(object)
			}
		}
	}
	s.t.Fatalf("no %q in %s", label, jsonOf(s.messages[ts]))
	return "", nil
}

// click makes the payload of a click on the button named label.
func (s *fakeSlack) click(ts, label string) object {
	s.t.Helper()
	block, el := s.element(ts, label)
	return clickOn(ts, block, object{"type": "button", "action_id": el["action_id"], "value": el["value"]})
}

func clickOn(ts, block string, action object) object {
	action["block_id"], action["action_ts"] = block, "1700000001.000000"
	return object{
		"type": "block_actions", "api_app_id": appID, "trigger_id": "trigger-1",
		"team": object{"id": team}, "user": object{"id": user, "team_id": team},
		"container": object{"type": "message", "message_ts": ts, "channel_id": channel},
		"channel":   object{"id": channel}, "message": object{"ts": ts}, "actions": []any{action},
	}
}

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
		_ = w.WriteReply(s.answer(r))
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
	slack *fakeSlack
	serve *fakeServe
	opts  Options
	log   *syncBuffer
	stop  func()
}

func testTiming() Timing {
	return Timing{
		List: 15 * time.Millisecond, Follow: 10 * time.Millisecond, Health: 15 * time.Millisecond, Pace: time.Millisecond,
		Ping: time.Minute, PongWait: 100 * time.Millisecond, Click: 2 * time.Second, Drain: 2 * time.Second,
		BackoffMin: 10 * time.Millisecond, BackoffMax: 40 * time.Millisecond, Refused: 50 * time.Millisecond, API: 5 * time.Second,
	}
}

func newRig(t *testing.T, waits ...buttonwire.Wait) *rig {
	t.Helper()
	r := &rig{t: t, slack: newSlack(t), serve: newServe(t, waits...), log: new(syncBuffer)}
	health := t.TempDir()
	r.opts = Options{
		Config: Config{Socket: r.serve.path, ServeUID: 1, ServeCgroup: "/system.slice/magnum-buttons.service", Team: team, User: user, Channel: channel,
			StateDir: t.TempDir(), HealthFile: filepath.Join(health, "health.json")},
		App: r.slack.app, Bot: r.slack.bot, Peer: anyPeer{}, Commit: "abc", Log: slog.New(slog.NewJSONHandler(r.log, nil)),
		APIBase: r.slack.srv.URL + "/api/", LinkOK: func(u *url.URL) bool { return u.Scheme == "ws" }, Timing: testTiming(),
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
	r.slack.onCall(r.slack.answer)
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
	for _, s := range []string{r.slack.app.s, r.slack.bot.s, secretT} {
		if strings.Contains(all, s) {
			r.t.Error("a secret in the log, the state or the health file")
		}
	}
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

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited 10 s for %s", what)
}

// aWait is a question with two answers, one of them only in magnum, a form and a reminder.
func aWait() buttonwire.Wait {
	return buttonwire.Wait{
		Key: "factory/7", Revision: 3, AskedRevision: 12, Title: "EX-7 the export", Link: "https://example.com/EX-7", Kind: "a question", Question: "Keep the old column?",
		Since:   time.Unix(1700000000, 0),
		Options: []buttonwire.Option{{Label: "Keep it", Means: "both stay", Recommended: true}, {Label: "Rename it"}, {Label: "Drop the task", OnlyInMagnum: true}},
		Offers: []buttonwire.Offer{
			{ID: offerID("keep"), Label: "Keep it", Style: buttonwire.StylePrimary, Group: buttonwire.GroupOption},
			{ID: offerID("rename"), Label: "Rename it", Group: buttonwire.GroupOption},
			{ID: offerID("own"), Label: "Answer in my words", Group: buttonwire.GroupOwnWords},
			{ID: offerID("hour"), Label: "In 1 hour", Group: buttonwire.GroupRemind},
		},
	}
}

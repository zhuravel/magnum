// Package slacktest is a fake Slack for tests: its Web API and its Socket Mode on loopback, held to the rules of
// docs.slack.dev that magnum-slack depends on. It imports nothing of magnum.
package slacktest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The ids that the fake knows, and the ticket in the URLs of its connections, which no log may hold.
const (
	Team    = "T0EXAMPLE"
	User    = "U0EXAMPLE"
	Channel = "C0EXAMPLE"
	AppID   = "A0EXAMPLE"
	Ticket  = "ticket-of-the-link"
)

// Token makes a string with the shape of a Slack token of this kind ("xoxb"), so that no file holds one.
func Token(kind string) string {
	return strings.Join([]string{kind, "1", "for", "the", "tests", "0123456789"}, "-")
}

// Object is a JSON object.
type Object = map[string]any

// Str is Dig for a string, "" when there is none.
func Str(v any, path ...any) string { s, _ := Dig(v, path...).(string); return s }

// Dig follows path, names and indexes, into decoded JSON.
func Dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(Object)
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

// JSON writes v on one line, with <, > and & as they are.
func JSON(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	return b.String()
}

type call struct {
	method string
	body   Object
}

// Slack is Slack's Web API and Socket Mode on loopback.
type Slack struct {
	Bot, App string // the two tokens
	// BotApp is the app that the bot's token belongs to: AppID, unless a test sets another before the first call.
	BotApp string
	// Silent: a connection never reads, so it answers no ping. A test sets it before the first call.
	Silent bool

	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	calls    []call
	messages map[string]Object // by ts, as they stand
	order    []string
	conns    []*Conn
	acks     map[string]Object
	next     int
	// answer, when set, may answer a call itself (true: it did).
	answer func(w http.ResponseWriter, method string, body Object) bool
}

// Conn is one Socket Mode connection. Query is its URL's, which holds the ticket.
type Conn struct {
	Query  string
	ws     *websocket.Conn
	closed chan struct{}
}

// New starts a Slack that ends with the test.
func New(t *testing.T) *Slack {
	t.Helper()
	s := &Slack{t: t, Bot: Token("xoxb"), App: Token("xapp"), BotApp: AppID, messages: map[string]Object{}, acks: map[string]Object{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// API is the base URL of the Web API; a Socket Mode URL here is ws, not wss.
func (s *Slack) API() string { return s.srv.URL + "/api/" }

// Close ends the server: nobody listens any more.
func (s *Slack) Close() { s.srv.Close() }

func (s *Slack) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/link" {
		s.link(w, r)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	want := s.Bot
	if method == "apps.connections.open" {
		want = s.App
	}
	raw, _ := io.ReadAll(r.Body)
	var body Object
	_ = json.Unmarshal(raw, &body)
	if strings.Contains(string(raw), want) || r.URL.RawQuery != "" {
		s.t.Errorf("%s: a token or a query outside the Authorization header", method)
	}
	s.mu.Lock()
	s.calls = append(s.calls, call{method, body})
	answer := s.answer
	s.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+want {
		Reply(w, Object{"ok": false, "error": "invalid_auth"})
		return
	}
	if answer != nil && answer(w, method, body) {
		return
	}
	s.Do(w, method, body)
}

// Reply answers a call.
func Reply(w http.ResponseWriter, v Object) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// Do is Slack's own answer.
func (s *Slack) Do(w http.ResponseWriter, method string, body Object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch method {
	case "auth.test":
		w.Header().Set("X-OAuth-Scopes", "chat:write")
		Reply(w, Object{"ok": true, "url": "https://example.slack.com/", "team": "Hidden Team", "team_id": Team, "user_id": "UBOT", "bot_id": "BBOT"})
	case "apps.connections.open":
		s.next++
		Reply(w, Object{"ok": true, "url": fmt.Sprintf("ws%s/link?ticket=%s-%d", strings.TrimPrefix(s.srv.URL, "http"), Ticket, s.next)})
	case "chat.postMessage":
		s.next++
		ts := fmt.Sprintf("1700000000.%06d", s.next)
		s.messages[ts], s.order = body, append(s.order, ts)
		Reply(w, Object{"ok": true, "ts": ts, "channel": Channel, "message": Object{"ts": ts, "bot_id": "BBOT", "app_id": s.BotApp}})
	case "chat.update":
		ts := Str(body, "ts")
		if s.messages[ts] == nil {
			Reply(w, Object{"ok": false, "error": "message_not_found"})
			return
		}
		s.messages[ts] = body
		Reply(w, Object{"ok": true, "ts": ts, "channel": Channel})
	default:
		Reply(w, Object{"ok": true})
	}
}

func (s *Slack) link(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c := &Conn{ws: ws, Query: r.URL.RawQuery, closed: make(chan struct{})}
	defer close(c.closed)
	_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"hello","num_connections":1,"connection_info":{"app_id":"`+AppID+`"}}`))
	s.mu.Lock()
	s.conns = append(s.conns, c)
	silent := s.Silent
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
		var ack Object
		_ = json.Unmarshal(b, &ack)
		s.mu.Lock()
		s.acks[Str(ack, "envelope_id")] = ack
		s.mu.Unlock()
	}
}

// Conn waits for the i-th connection.
func (s *Slack) Conn(i int) *Conn {
	s.t.Helper()
	var c *Conn
	Eventually(s.t, fmt.Sprintf("connection %d", i+1), func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.conns) > i {
			c = s.conns[i]
		}
		return c != nil
	})
	return c
}

// Close ends the connection from Slack's side.
func (c *Conn) Close() { _ = c.ws.Close(websocket.StatusGoingAway, "") }

// Send writes one frame on c.
func (s *Slack) Send(c *Conn, v any) {
	s.t.Helper()
	b, _ := json.Marshal(v)
	if err := c.ws.Write(s.t.Context(), websocket.MessageText, b); err != nil {
		s.t.Fatalf("send: %v", err)
	}
}

// Deliver sends an interaction on the newest connection that is up and waits for its acknowledgement. The one of a
// bridge that just stopped can look up until a write fails.
func (s *Slack) Deliver(envelope string, payload Object) Object {
	s.t.Helper()
	s.mu.Lock()
	delete(s.acks, envelope)
	s.mu.Unlock()
	b, _ := json.Marshal(Object{"type": "interactive", "envelope_id": envelope, "accepts_response_payload": payload["type"] == "view_submission", "payload": payload})
	Eventually(s.t, "a connection that is up", func() bool {
		s.mu.Lock()
		if len(s.conns) == 0 {
			s.mu.Unlock()
			return false
		}
		c := s.conns[len(s.conns)-1]
		s.mu.Unlock()
		select {
		case <-c.closed:
			return false
		default:
			return c.ws.Write(s.t.Context(), websocket.MessageText, b) == nil
		}
	})
	return s.Ack(envelope)
}

// Ack waits for the acknowledgement of envelope.
func (s *Slack) Ack(envelope string) Object {
	s.t.Helper()
	var a Object
	Eventually(s.t, "the acknowledgement of "+envelope, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		a = s.acks[envelope]
		return a != nil
	})
	return a
}

// Acked says whether envelope was acknowledged.
func (s *Slack) Acked(envelope string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acks[envelope] != nil
}

// Made gives the bodies of the calls of method so far.
func (s *Slack) Made(method string) []Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Object
	for _, c := range s.calls {
		if c.method == method {
			out = append(out, c.body)
		}
	}
	return out
}

// OnCall lets f answer a call itself (true: it did); nil ends that.
func (s *Slack) OnCall(f func(w http.ResponseWriter, method string, body Object) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = f
}

// Message waits for the i-th message posted and gives its ts.
func (s *Slack) Message(i int) string {
	s.t.Helper()
	var ts string
	Eventually(s.t, fmt.Sprintf("message %d", i+1), func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.order) > i {
			ts = s.order[i]
		}
		return ts != ""
	})
	return ts
}

// Delete removes a message, as a person can.
func (s *Slack) Delete(ts string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.messages, ts)
}

// Shown gives the message as it stands, in JSON.
func (s *Slack) Shown(ts string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return JSON(s.messages[ts])
}

// Shows waits until the message holds words.
func (s *Slack) Shows(ts, words string) {
	s.t.Helper()
	Eventually(s.t, fmt.Sprintf("%q in the message", words), func() bool { return strings.Contains(s.Shown(ts), words) })
}

// Element finds a button or menu of a message by its label's end.
func (s *Slack) Element(ts, label string) (block string, el Object) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	blocks, _ := s.messages[ts]["blocks"].([]any)
	for _, b := range blocks {
		els, _ := Dig(b, "elements").([]any)
		for _, e := range els {
			if strings.HasSuffix(Str(e, "text", "text"), label) || strings.HasSuffix(Str(e, "placeholder", "text"), label) {
				el, _ = e.(Object)
				return Str(b, "block_id"), el
			}
		}
	}
	s.t.Fatalf("no %q in %s", label, JSON(s.messages[ts]))
	return "", nil
}

// Click makes the payload of a click on the button named label.
func (s *Slack) Click(ts, label string) Object {
	s.t.Helper()
	block, el := s.Element(ts, label)
	return ClickOn(ts, block, Object{"type": "button", "action_id": el["action_id"], "value": el["value"]})
}

// ClickOn makes the payload of a click by User with one action.
func ClickOn(ts, block string, action Object) Object {
	action["block_id"], action["action_ts"] = block, "1700000001.000000"
	return Object{
		"type": "block_actions", "api_app_id": AppID, "trigger_id": "trigger-1",
		"team": Object{"id": Team}, "user": Object{"id": User, "team_id": Team},
		"container": Object{"type": "message", "message_ts": ts, "channel_id": Channel},
		"channel":   Object{"id": Channel}, "message": Object{"ts": ts}, "actions": []any{action},
	}
}

// Submission makes the payload of a sent form. meta is the private_metadata its view was opened with.
func Submission(meta, text string) Object {
	return Object{
		"type": "view_submission", "api_app_id": AppID, "team": Object{"id": Team}, "user": Object{"id": User, "team_id": Team},
		"view": Object{"callback_id": "own_words", "private_metadata": meta,
			"state": Object{"values": Object{"answer": Object{"text": Object{"type": "plain_text_input", "value": text}}}}},
	}
}

// Eventually waits up to 10 seconds for ok.
func Eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited 10 s for %s", what)
}

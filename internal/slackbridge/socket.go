package slackbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	maxFrame     = 4 << 20
	helloTimeout = 15 * time.Second
	// steady is how long a connection must have lived for its successor to be opened without a wait.
	steady = time.Minute
	// maxClicks bounds the interactions in work before their acknowledgement; the next one waits, unread.
	maxClicks = 16
)

func isSlackLink(u *url.URL) bool {
	h := u.Hostname()
	return u.Scheme == "wss" && u.User == nil && (h == "slack.com" || strings.HasSuffix(h, ".slack.com"))
}

// frame is one message of Socket Mode: a hello, a disconnect or an envelope.
type frame struct {
	Type       string          `json:"type"`
	Reason     string          `json:"reason"`
	EnvelopeID string          `json:"envelope_id"`
	Accepts    bool            `json:"accepts_response_payload"`
	Payload    json.RawMessage `json:"payload"`
	Info       struct {
		AppID string `json:"app_id"`
	} `json:"connection_info"`
}

// link is one Socket Mode connection.
type link struct {
	ws  *websocket.Conn
	app string // the app's id, as Slack's hello names it
	// over gets why the link needs a successor, once.
	over chan string
}

func (l *link) end(why string) {
	select {
	case l.over <- why:
	default:
	}
}

const reasonDisabled = "link_disabled"

// socketLoop keeps one Socket Mode connection up. A connection that Slack replaces still takes what comes on
// it while the next one opens, on a new URL each time.
func (b *Bridge) socketLoop(ctx context.Context) {
	var links sync.WaitGroup
	read, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	b.mu.Lock()
	for _, t := range b.st.Takes {
		b.takes.Go(func() { b.drive(read, t) })
	}
	b.mu.Unlock()
	for fails := 0; ctx.Err() == nil; {
		l, err := b.connect(ctx)
		if err != nil {
			pause(ctx, b.connectFailed(ctx, err, fails), nil)
			fails++
			continue
		}
		began := time.Now()
		links.Go(func() { b.runLink(read, l) })
		why := ""
		select {
		case <-ctx.Done():
			continue
		case why = <-l.over:
		}
		b.o.Log.Info("the Slack connection is replaced", "reason", why)
		if why == reasonDisabled {
			b.setRefused(true)
			pause(ctx, b.o.Timing.Refused, nil)
		}
		if time.Since(began) >= steady {
			fails = 0
			continue
		}
		pause(ctx, b.backoff(fails), nil)
		fails++
	}
	// The end: no new click, the ones in work go through, then the connections close.
	b.mu.Lock()
	b.stopping = true
	b.mu.Unlock()
	b.handlers.Wait()
	stop()
	b.takes.Wait() // each one is written down, for the next run
	links.Wait()
}

func (b *Bridge) setRefused(v bool) {
	b.mu.Lock()
	b.linkRefused = v
	b.mu.Unlock()
	wake(b.wakeHealth)
}

// connectFailed logs the failure and gives the wait before the next try.
func (b *Bridge) connectFailed(ctx context.Context, err error, fails int) time.Duration {
	if ctx.Err() != nil {
		return 0
	}
	b.o.Log.Warn("no Slack connection", "error", err, "tries", fails+1)
	if refused(err) || errors.Is(err, errTeam) {
		b.setRefused(true)
		return b.o.Timing.Refused
	}
	if e, ok := errors.AsType[*rateLimited](err); ok {
		return e.after
	}
	return b.backoff(fails)
}

var errTeam = errors.New("the bot token belongs to another team than the config names")

// verify checks once that the bot token is the configured team's; before that nothing is posted.
func (b *Bridge) verify(ctx context.Context) error {
	b.mu.Lock()
	done := b.verified
	b.mu.Unlock()
	if done {
		return nil
	}
	ans, err := b.call(ctx, "auth.test", b.o.Bot, nil)
	if err != nil {
		return err
	}
	if ans.TeamID != b.o.Config.Team {
		return errTeam
	}
	b.mu.Lock()
	b.verified, b.bot = true, ans.UserID
	b.mu.Unlock()
	return nil
}

func (b *Bridge) connect(ctx context.Context) (*link, error) {
	if err := b.verify(ctx); err != nil {
		return nil, err
	}
	ans, err := b.call(ctx, "apps.connections.open", b.o.App, nil)
	if err != nil {
		return nil, err
	}
	// The URL holds a ticket: no error and no log line names it.
	u, err := url.Parse(ans.URL)
	if err != nil || !b.o.LinkOK(u) {
		return nil, errors.New("apps.connections.open: Slack's answer holds no URL of Slack")
	}
	ctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	// Dial closes the response's body itself (its documentation says so).
	ws, res, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: b.api.http}) //nolint:bodyclose // see above
	if err != nil {
		if res != nil && res.StatusCode != http.StatusSwitchingProtocols {
			return nil, fmt.Errorf("the WebSocket's handshake: HTTP %d", res.StatusCode)
		}
		return nil, fmt.Errorf("the WebSocket's handshake: %w", bare(err))
	}
	ws.SetReadLimit(maxFrame)
	var hello frame
	_, raw, err := ws.Read(ctx)
	if err == nil {
		err = json.Unmarshal(raw, &hello)
	}
	if err != nil || hello.Type != "hello" || hello.Info.AppID == "" {
		_ = ws.CloseNow()
		return nil, errors.New("the connection began without Slack's hello")
	}
	b.mu.Lock()
	b.links++
	b.linkRefused, b.slackOK, b.app = false, time.Now(), hello.Info.AppID
	if b.st.move(home{b.o.Config.Team, b.o.Config.Channel, b.bot, b.app}) {
		b.saveLocked()
	}
	b.mu.Unlock()
	wake(b.wakeHealth)
	wake(b.wakeSlack) // the messages wait for the first connection, which says which app's they are
	b.o.Log.Info("connected to Slack")
	return &link{ws: ws, app: hello.Info.AppID, over: make(chan string, 1)}, nil
}

// runLink reads the connection to its end. The end of ctx closes it.
func (b *Bridge) runLink(ctx context.Context, l *link) {
	done := make(chan struct{})
	var side sync.WaitGroup
	side.Go(func() { b.pingLink(done, l) })
	side.Go(func() {
		select {
		case <-ctx.Done():
			_ = l.ws.Close(websocket.StatusNormalClosure, "")
		case <-done:
		}
	})
	b.readLink(ctx, l)
	close(done)
	l.end("closed")
	_ = l.ws.CloseNow()
	side.Wait()
	b.mu.Lock()
	b.links = max(b.links-1, 0)
	b.mu.Unlock()
	wake(b.wakeHealth)
}

func (b *Bridge) readLink(ctx context.Context, l *link) {
	slots := make(chan struct{}, maxClicks)
	drain := time.AfterFunc(time.Hour, func() { _ = l.ws.Close(websocket.StatusNormalClosure, "") })
	drain.Stop() // until Slack says that it replaces the connection
	defer drain.Stop()
	for {
		_, raw, err := l.ws.Read(context.WithoutCancel(ctx)) // Close ends it, so that the clicks in work are answered
		if err != nil {
			return
		}
		arrived := time.Now()
		var f frame
		if json.Unmarshal(raw, &f) != nil {
			b.o.Log.Warn("Slack sent a frame that is not its JSON")
			continue
		}
		if f.Type == "disconnect" {
			l.end(codeOf(f.Reason))
			drain.Reset(b.o.Timing.Drain)
			continue
		}
		if f.EnvelopeID == "" {
			continue
		}
		slots <- struct{}{}
		if !b.begin() {
			return // not acknowledged: Slack sends it again to the next connection
		}
		go func() {
			defer b.handlers.Done()
			after := b.handle(ctx, l, f, arrived)
			<-slots
			if after != nil {
				after(context.WithoutCancel(ctx))
			}
		}()
	}
}

// begin counts one more interaction in work, unless the run ends.
func (b *Bridge) begin() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.stopping {
		b.handlers.Add(1)
	}
	return !b.stopping
}

// pingLink notices a connection that is up in name only.
func (b *Bridge) pingLink(done <-chan struct{}, l *link) {
	t := time.NewTicker(b.o.Timing.Ping)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), b.o.Timing.PongWait)
		err := l.ws.Ping(ctx)
		cancel()
		if err != nil {
			l.end("no answer to a ping")
			_ = l.ws.CloseNow()
			return
		}
		b.mu.Lock()
		b.slackOK = time.Now()
		b.mu.Unlock()
	}
}

// ack is the acknowledgement of an envelope. A nil payload closes a form and changes nothing in a message.
type ack struct {
	EnvelopeID string `json:"envelope_id"`
	Payload    any    `json:"payload,omitempty"`
}

// handle works on one envelope up to its acknowledgement and gives what is left to do behind it.
func (b *Bridge) handle(run context.Context, l *link, f frame, arrived time.Time) func(context.Context) {
	ctx, cancel := context.WithDeadline(context.WithoutCancel(run), arrived.Add(b.o.Timing.Ack))
	defer cancel()
	var re reaction
	if f.Type == "interactive" {
		limit, cancel := context.WithDeadline(ctx, arrived.Add(b.o.Timing.Click))
		re = b.interact(limit, run, l.app, f)
		cancel()
	}
	if re.silent {
		return re.after
	}
	raw, err := json.Marshal(ack{f.EnvelopeID, re.payload})
	if err == nil {
		err = ctx.Err() // too late for Slack; a write with no time left would end the connection
	}
	if err == nil {
		err = l.ws.Write(ctx, websocket.MessageText, raw)
	}
	if err != nil {
		b.o.Log.Warn("an acknowledgement did not reach Slack in time, which may send the click again", "type", codeOf(f.Type))
	}
	return re.after
}

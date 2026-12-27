package slackbridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

// Timing holds the waits and limits of a run.
type Timing struct {
	List   time.Duration // between two looks at what waits
	Follow time.Duration // between two questions about a click that runs
	Health time.Duration // between two writes of the health file; a change writes it at once
	Pace   time.Duration // between two posts: Slack takes about one a second in a channel
	Ping   time.Duration // between two pings of a Socket Mode connection
	// PongWait is how long a ping may stay without an answer.
	PongWait time.Duration
	// Click bounds the wait of a form for serve's first word, Ack the whole way to the acknowledgement: Slack wants
	// it within 3 seconds.
	Click, Ack time.Duration
	// GiveUp is how long a click that serve cannot take is sent again.
	GiveUp time.Duration
	// Drain is how long a connection that Slack replaces still takes what comes on it.
	Drain time.Duration
	// BackoffMin and BackoffMax bound the growing wait after a failure, Refused is the wait after a refusal.
	BackoffMin, BackoffMax, Refused time.Duration
	API                             time.Duration // one call of Slack's Web API
}

// DefaultTiming is what magnum-slack runs with.
func DefaultTiming() Timing {
	return Timing{
		List: 5 * time.Second, Follow: 2 * time.Second, Health: 15 * time.Second, Pace: 1100 * time.Millisecond,
		Ping: 20 * time.Second, PongWait: 10 * time.Second, Drain: 30 * time.Second,
		Click: 2300 * time.Millisecond, Ack: 2900 * time.Millisecond, GiveUp: 30 * time.Minute,
		BackoffMin: time.Second, BackoffMax: time.Minute, Refused: time.Minute, API: 10 * time.Second,
	}
}

// Options is what New needs.
type Options struct {
	Config   Config
	App, Bot Token
	Peer     PeerCheck
	Commit   string // for the hello
	Log      *slog.Logger
	APIBase  string              // SlackAPI
	LinkOK   func(*url.URL) bool // whether a Socket Mode URL may be dialed; nil: a wss one of slack.com
	Timing   Timing
}

// Bridge is one run of magnum-slack.
type Bridge struct {
	o   Options
	api api

	wakeSlack, wakeServe, wakeHealth, wakeNotice chan struct{}

	handlers sync.WaitGroup // the interactions in work
	takes    sync.WaitGroup // the clicks on their way

	mu          sync.Mutex
	st          *state
	unsaved     bool
	saveFailed  bool // the last save did: no click can be taken
	stopping    bool
	verified    bool        // the bot token is the configured team's
	bot, app    string      // the ids of the bot user and of the app that the two tokens belong to
	mixed       bool        // the two tokens are of different apps
	links       int         // the Socket Mode connections that are up
	linkRefused bool        // Slack refuses the connection or a token
	serve       HealthState // HealthOK, HealthNoSocket or HealthVersion
	slackOK     time.Time
	tries       map[*record]*try
	until       map[string]time.Time // by method: when Slack takes the next call
	nextPost    time.Time
	seen        map[string]any // by envelope: the payload of its acknowledgement
	notices     []notice
}

// try is a record whose post or edit failed.
type try struct {
	fails   int
	next    time.Time
	refused bool
}

// New checks that the folders can be written and reads the state. Its errors wrap ErrHealthFolder or ErrState.
func New(o Options) (*Bridge, error) {
	b := &Bridge{
		o: o, api: api{o.APIBase, newHTTPClient(o.Timing.API)}, serve: HealthNoSocket,
		wakeSlack: make(chan struct{}, 1), wakeServe: make(chan struct{}, 1), wakeHealth: make(chan struct{}, 1), wakeNotice: make(chan struct{}, 1),
		tries: map[*record]*try{}, until: map[string]time.Time{}, seen: map[string]any{},
	}
	if b.o.LinkOK == nil {
		b.o.LinkOK = isSlackLink
	}
	sweep(filepath.Join(o.Config.StateDir, stateFile)) // one can hold the words of a form
	st, err := loadState(o.Config.StateDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrState, err)
	}
	b.st = st
	if st.move(home{o.Config.Team, o.Config.Channel, st.Home.Bot, st.Home.App}) {
		if err := st.save(o.Config.StateDir); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrState, err)
		}
	}
	sweep(o.Config.HealthFile)
	if err := writeHealth(o.Config.HealthFile, b.health()); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHealthFolder, err)
	}
	return b, nil
}

// Run works until ctx ends, then finishes the clicks and the call in flight. It is called once.
func (b *Bridge) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for _, loop := range []func(context.Context){b.socketLoop, b.serveLoop, b.slackLoop, b.noticeLoop, b.healthLoop} {
		wg.Go(func() { loop(ctx) })
	}
	wg.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.links = 0
	err := b.st.save(b.o.Config.StateDir)
	return errors.Join(err, writeHealth(b.o.Config.HealthFile, b.healthLocked()))
}

func wake(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// pause waits for d or for a wake-up; false: ctx ended.
func pause(ctx context.Context, d time.Duration, wake <-chan struct{}) bool {
	t := time.NewTimer(max(d, 0))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-wake:
	}
	return ctx.Err() == nil
}

func (b *Bridge) backoff(fails int) time.Duration {
	d := b.o.Timing.BackoffMax
	if fails < 16 {
		d = min(d, b.o.Timing.BackoffMin<<fails)
	}
	return d + rand.N(d/4+1) //nolint:gosec // jitter, no secret
}

// saveLocked keeps the state on disk after each change. A failure is logged and tried again by serveLoop.
func (b *Bridge) saveLocked() bool {
	err := b.st.save(b.o.Config.StateDir)
	if b.unsaved = err != nil; b.unsaved != b.saveFailed {
		b.saveFailed = b.unsaved
		wake(b.wakeHealth)
	}
	if err != nil {
		b.o.Log.Error("the state was not saved", "error", err)
	}
	return err == nil
}

// call makes one call of Slack's API, or none while Slack takes no call of this method. It outlives the end of
// ctx: a post that was cut off may have appeared.
func (b *Bridge) call(ctx context.Context, method string, token Token, body any) (answer, error) {
	b.mu.Lock()
	left := time.Until(b.until[method])
	b.mu.Unlock()
	if left > 0 {
		return answer{}, &rateLimited{method, left}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.o.Timing.API)
	defer cancel()
	ans, err := b.api.call(ctx, method, token, body)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil {
		b.slackOK = time.Now()
	} else if e, ok := errors.AsType[*rateLimited](err); ok {
		b.until[method] = later(b.until[method], time.Now().Add(e.after))
	}
	return ans, err
}

func (b *Bridge) health() Health {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.healthLocked()
}

func (b *Bridge) healthLocked() Health {
	h := Health{V: 1, WrittenAt: time.Now().UTC(), State: HealthOK, SlackOKAt: b.slackOK.UTC(), Posted: []HealthPosted{}}
	refusal := b.linkRefused || b.mixed
	for _, t := range b.tries {
		refusal = refusal || t.refused
	}
	switch {
	case refusal:
		h.State = HealthRefused
	case b.serve != HealthOK:
		h.State = b.serve
	case b.links == 0:
		h.State = HealthConnecting
	}
	for _, r := range b.st.Records {
		if m := r.posted(); m != nil && !b.saveFailed && r.buttons() && m.Buttons && m.Revision == r.Wait.Revision {
			h.Posted = append(h.Posted, HealthPosted{r.Wait.Key, m.Asked, m.PostedAt.UTC()})
		}
	}
	return h
}

func (b *Bridge) healthLoop(ctx context.Context) {
	failed := false
	for pause(ctx, b.o.Timing.Health, b.wakeHealth) {
		err := writeHealth(b.o.Config.HealthFile, b.health())
		if err != nil && !failed {
			b.o.Log.Error("the health file was not written", "error", err)
		}
		failed = err != nil
	}
}

// serveLoop reads what waits and tells serve where its waits stand.
func (b *Bridge) serveLoop(ctx context.Context) {
	var listed time.Time
	for ctx.Err() == nil {
		if time.Since(listed) >= b.o.Timing.List {
			listed = time.Now()
			b.list(ctx)
		}
		b.tell(ctx)
		b.mu.Lock()
		if b.unsaved {
			b.saveLocked()
		}
		b.mu.Unlock()
		pause(ctx, b.o.Timing.List, b.wakeServe)
	}
}

func (b *Bridge) list(ctx context.Context) {
	b.mu.Lock()
	open := b.st.open()
	b.mu.Unlock()
	rep, err := b.ask(ctx, buttonwire.Request{Type: buttonwire.RequestList, Open: open})
	now := HealthOK
	switch {
	case errors.Is(err, buttonwire.ErrVersion):
		now = HealthVersion
	case err != nil:
		now = HealthNoSocket
	}
	if ctx.Err() != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if now != b.serve {
		b.serve = now
		b.o.Log.Info("magnum buttons serve", "state", now, "error", err)
		wake(b.wakeHealth)
	}
	if err == nil && b.st.take(*rep.List, time.Now()) {
		b.saveLocked()
		wake(b.wakeSlack)
		wake(b.wakeHealth)
	}
}

// untold is a message that serve does not know yet.
type untold struct {
	r    *record
	id   string
	post buttonwire.Posted
}

func (b *Bridge) untoldLocked(r *record, m *message) untold {
	return untold{r, m.ID, buttonwire.Posted{Key: r.Wait.Key, Revision: m.Revision, Channel: b.o.Config.Channel, TS: m.TS}}
}

func (b *Bridge) tell(ctx context.Context) {
	b.mu.Lock()
	var todo []untold
	for _, r := range b.st.Records {
		for i := range r.Messages {
			if m := &r.Messages[i]; m.TS != "" && !m.Told && !m.Gone && r.Phase != phaseClosed {
				todo = append(todo, b.untoldLocked(r, m))
			}
		}
	}
	b.mu.Unlock()
	for _, u := range todo {
		if b.tellOne(ctx, u) != nil {
			return
		}
	}
}

func (b *Bridge) tellOne(ctx context.Context, u untold) error {
	if _, err := b.ask(ctx, buttonwire.Request{Type: buttonwire.RequestPosted, Posted: &u.post}); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range u.r.Messages {
		if m := &u.r.Messages[i]; m.ID == u.id && m.TS == u.post.TS && m.Revision == u.post.Revision {
			m.Told, b.unsaved = true, true
		}
	}
	return nil
}

// slackLoop brings the messages to what the records say.
func (b *Bridge) slackLoop(ctx context.Context) {
	for pause(ctx, 0, nil) {
		job, wait := b.next(time.Now())
		if job == nil {
			pause(ctx, wait, b.wakeSlack)
			continue
		}
		job(ctx)
		wake(b.wakeHealth)
	}
}

const (
	methodPost   = "chat.postMessage"
	methodUpdate = "chat.update"
	// manyPosts is how often a post without an answer goes again soon: each may be one more message in the channel.
	manyPosts = 5
)

// next picks the next edit or, with none due, the next post; with neither, how long to wait for one.
func (b *Bridge) next(now time.Time) (func(context.Context), time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	wait := 30 * time.Second
	if b.app == "" || b.mixed {
		return nil, wait // the first connection wakes the loop; tokens of two apps need a person and a restart
	}
	due := func(r *record, at time.Time) bool {
		if t := b.tries[r]; t != nil && t.next.After(at) {
			at = t.next
		}
		if d := at.Sub(now); d > 0 {
			wait = min(wait, d)
			return false
		}
		return true
	}
	var post *record
	for _, r := range b.st.Records {
		for i := range r.Messages {
			if m := &r.Messages[i]; m.TS != "" && !m.Gone && m.Gen != r.Gen && due(r, b.until[methodUpdate]) {
				return b.edit(r, *m), 0
			}
		}
		if post == nil && r.wantsPost() && due(r, later(b.nextPost, b.until[methodPost])) {
			post = r
		}
	}
	for r := range b.tries {
		if !r.wantsPost() && !r.wantsEdit() {
			delete(b.tries, r)
		}
	}
	if post != nil {
		return b.post(post), 0
	}
	return nil, wait
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// failLocked plans the record's next try.
func (b *Bridge) failLocked(r *record, method string, err error) {
	t := b.tries[r]
	if t == nil {
		t = &try{}
		b.tries[r] = t
	}
	if t.refused = refused(err); t.refused {
		t.next = time.Now().Add(b.o.Timing.Refused)
	} else {
		t.next = time.Now().Add(b.backoff(t.fails))
	}
	if method == methodPost && t.fails >= manyPosts && !neverPosted(err) {
		t.next = time.Now().Add(10 * b.o.Timing.BackoffMax)
	}
	t.fails++
	b.o.Log.Warn("Slack did not take a message; it is tried again", "method", method, "key", r.Wait.Key, "error", err)
}

// edit is called with the lock held; what it returns runs without.
func (b *Bridge) edit(r *record, m message) func(context.Context) {
	gen, revision, asked, buttons := r.Gen, r.Wait.Revision, r.Wait.AskedRevision, r.buttons()
	text, blocks := render(r, m.ID)
	body := block{"channel": b.o.Config.Channel, "ts": m.TS, "text": text, "blocks": blocks, "parse": "none"}
	return func(ctx context.Context) {
		_, err := b.call(ctx, methodUpdate, b.o.Bot, body)
		b.mu.Lock()
		defer b.mu.Unlock()
		cur := r.message(m.ID, m.TS)
		if cur == nil { // the state moved to another home meanwhile
			return
		}
		if e, ok := errors.AsType[*SlackError](err); ok && (e.Code == "message_not_found" || e.Code == "cant_update_message") {
			b.o.Log.Info("the message is gone", "key", r.Wait.Key, "code", e.Code)
			cur.Gone = true
		} else if ok && e.Code == "edit_window_closed" {
			b.o.Log.Info("the message cannot be edited any more", "key", r.Wait.Key)
			cur.Gone = true
			b.st.replace(r, time.Now())
			wake(b.wakeSlack)
		} else if err != nil {
			b.failLocked(r, methodUpdate, err)
			return
		} else {
			cur.Gen, cur.Asked, cur.Buttons = gen, asked, buttons
			if cur.Revision != revision {
				cur.Revision, cur.Told = revision, false
				wake(b.wakeServe)
			}
		}
		delete(b.tries, r)
		b.saveLocked()
	}
}

// post is called with the lock held. The message is written down before it is posted: a click on one whose
// answer from Slack was lost is known by the id in its block ids.
func (b *Bridge) post(r *record) func(context.Context) {
	posted := *r.draft()
	id := posted.ID
	if !b.saveLocked() {
		r.unposted(id)
		b.failLocked(r, methodPost, errors.New("the state was not saved"))
		return func(context.Context) {}
	}
	text, blocks := render(r, id)
	body := block{
		"channel": b.o.Config.Channel, "text": text, "blocks": blocks, "unfurl_links": false, "unfurl_media": false,
		"metadata": block{"event_type": "magnum_wait", "event_payload": block{"id": id}},
	}
	b.nextPost = time.Now().Add(b.o.Timing.Pace)
	return func(ctx context.Context) {
		ans, err := b.call(ctx, methodPost, b.o.Bot, body)
		if err == nil && !buttonwire.IsTS(ans.TS) {
			err = errors.New(methodPost + ": Slack's answer names no message")
		}
		if err == nil && b.otherApp(r, id, ans) {
			b.disown(ctx, ans.TS)
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		m := r.message(id, "") // nil: a click has named its ts, or the state moved to another home
		switch {
		case err != nil:
			if m != nil {
				m.Maybe = m.Maybe || !neverPosted(err)
			}
			r.unposted(id)
			b.failLocked(r, methodPost, err)
		case m == nil && r.message(id, ans.TS) == nil: // the click was on another copy
			posted.TS, posted.PostedAt, posted.Maybe = ans.TS, time.Now(), false
			r.Messages = append(r.Messages, posted)
		case m != nil:
			m.TS, m.PostedAt, m.Maybe = ans.TS, time.Now(), false
		}
		if err == nil {
			delete(b.tries, r)
			wake(b.wakeServe)
		}
		b.saveLocked()
	}
}

// otherApp says whether Slack's answer to the post of message id names another app than the connection's: then the
// clicks go to that app, and nothing more is posted. Slack tells a bot token's app with chat:write in no other call.
func (b *Bridge) otherApp(r *record, id string, ans answer) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	other := func(app string) bool { return app != "" && app != b.app }
	if !other(ans.Message.AppID) && !other(ans.Message.Profile.AppID) {
		return false
	}
	b.mixed = true
	r.Messages = slices.DeleteFunc(r.Messages, func(m message) bool { return m.ID == id })
	b.saveLocked()
	b.o.Log.Error("the app token and the bot token belong to two Slack apps, so no button can work: set both tokens of one app and start again")
	return true
}

// disown takes the dead buttons out of a message that another app posted.
func (b *Bridge) disown(ctx context.Context, ts string) {
	const words = "magnum-slack is not set up yet: its two tokens belong to different apps."
	if _, err := b.call(ctx, methodUpdate, b.o.Bot, block{"channel": b.o.Config.Channel, "ts": ts, "text": words, "blocks": []block{section(words)}}); err != nil {
		b.o.Log.Warn("the message of the other app keeps its buttons", "error", err)
	}
}

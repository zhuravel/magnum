package buttonserve

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

const team, user, channel, ts = "T0000000000", "U0000000000", "C0000000000", "1700000000.000001"

// noRuntime is a runtime that starts no agent: the daemon below never lets a task go on.
type noRuntime struct{ factory.Runtime }

func (noRuntime) GuardFixers(runtime.FixerGuard) {}
func (noRuntime) GuardStages(runtime.StageGuard) {}
func (noRuntime) GuardAsks(runtime.AskGuard)     {}
func (noRuntime) Shift(time.Duration)            {}

// noPanes is a pane server that is down: the review daemon below starts no round.
type noPanes struct{}

func (noPanes) Snapshot(context.Context) (herdr.Snapshot, error) {
	return herdr.Snapshot{}, errors.New("no panes in this test")
}

// rig is both registries in files, the real engines over them as the two daemons, and a server on a real socket.
type rig struct {
	t       *testing.T
	cfg     *config.Config
	layout  paths.Layout
	reg     *registry.Registry
	engine  *factory.Engine
	st      *store.Store
	review  *engine.Engine
	journal *Journal
	socket  string
	server  *Server
	stop    func()

	mu      sync.Mutex
	ahead   time.Duration // the server's clock before the real one
	up      bool          // the daemon runs
	held    bool          // it runs and answers no request yet
	needs   []needyou.Item
	ticking sync.Mutex
	peer    error
	log     io.Writer                  // serve's log
	first   time.Duration              // Timing.First of the next run
	cards   map[string]buttonwire.Card // what Slack shows, as magnum-slack names it
	dbGone  string                     // after the registry's path: it is not there
	stGone  string                     // likewise for magnum's
	clauth  *fakeClauth
}

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	dir, err := os.MkdirTemp("", "bs") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	r := &rig{t: t, cfg: config.Defaults(), layout: paths.Layout{Home: t.TempDir()}, socket: filepath.Join(dir, "buttons.sock"), up: true, first: 5 * time.Second, log: io.Discard, cards: map[string]buttonwire.Card{}}
	r.cfg.Buttons = config.Buttons{Enabled: true, SlackTeam: team, SlackUser: user}
	r.cfg.Board.Trackers = []string{"https://example.atlassian.net/browse/PR-{num}"}
	r.reg = registrytest.OpenFile(t, r.layout.FactoryDB(), registry.Options{})
	r.cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}, Identity: "zhuravel"}}
	r.st = storetest.OpenFile(t, r.layout.DB())
	r.clauth = &fakeClauth{active: "work", used: map[string]float64{"work": 100, "spare": 2, "third": 100}}
	r.review = engine.New(engine.Deps{Config: r.cfg, Layout: r.layout, Store: r.st, Herdr: noPanes{}, GitHub: func(string) engine.GitHub { return nil }, Clauth: r.clauth})
	r.reopen()
	t.Cleanup(func() { _ = r.journal.Close() })
	// Without panes no stage runs, and the requests are answered all the same.
	r.engine = factory.New(factory.Deps{Config: r.cfg, Layout: r.layout, Registry: r.reg, Runtime: noRuntime{}, Log: slog.New(slog.DiscardHandler),
		HerdrUp: func(context.Context) error { return errors.New("no panes in this test") }})
	return r
}

func (r *rig) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Add(r.ahead)
}

func (r *rig) set(change func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
}

func (r *rig) alive() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.up
}

// tick is one pass of the daemon.
func (r *rig) tick() {
	r.ticking.Lock()
	defer r.ticking.Unlock()
	_ = r.engine.Tick(context.WithoutCancel(r.t.Context())) // it says that there are no panes
}

// tickReview is one pass of the review daemon.
func (r *rig) tickReview() {
	r.ticking.Lock()
	defer r.ticking.Unlock()
	if err := r.review.Tick(context.WithoutCancel(r.t.Context())); err != nil {
		r.t.Logf("the review daemon: %v", err)
	}
}

func (r *rig) kickReview() error {
	r.mu.Lock()
	run := r.up && !r.held
	r.mu.Unlock()
	if run {
		r.tickReview()
	}
	return nil
}

func (r *rig) kick() error {
	r.mu.Lock()
	run := r.up && !r.held
	r.mu.Unlock()
	if run {
		r.tick()
	}
	return nil
}

// reopen opens the journal's file again.
func (r *rig) reopen() {
	r.t.Helper()
	if r.journal != nil {
		_ = r.journal.Close()
	}
	var err error
	if r.journal, err = OpenJournal(r.t.Context(), r.layout.ButtonsDB()); err != nil {
		r.t.Fatal(err)
	}
}

// serve starts a server over the journal's file, as a new process would.
func (r *rig) serve() {
	r.t.Helper()
	r.reopen()
	timing := Timing{Look: 20 * time.Millisecond, First: r.first, PollMin: 5 * time.Millisecond, PollMax: 20 * time.Millisecond, Idle: 10 * time.Second}
	s, err := New(Options{Config: r.cfg, Journal: r.journal, FactoryDB: r.layout.FactoryDB() + r.dbGone, Kick: r.kick, Alive: r.alive,
		MagnumDB: r.layout.DB() + r.stGone, KickReview: r.kickReview, AliveReview: r.alive, Clauth: r.clauth, Commit: "abc", Now: r.now,
		Asked: func(id int64, rev int, qs []registry.Question) (map[int]bool, error) {
			return factory.AskedOfOthers(r.layout, id, rev, qs)
		},
		Timing: timing, Log: slog.New(slog.NewTextHandler(r.log, nil)),
		Needs: func(context.Context) []needyou.Item { r.mu.Lock(); defer r.mu.Unlock(); return r.needs },
		Peer:  func(*net.UnixConn) error { r.mu.Lock(); defer r.mu.Unlock(); return r.peer }})
	if err != nil {
		r.t.Fatal(err)
	}
	ln, err := Listen(r.t.Context(), r.socket)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.t.Context()))
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, ln) }()
	var once sync.Once
	r.server, r.stop = s, func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				r.t.Errorf("Run: %v", err)
			}
		})
	}
	r.t.Cleanup(r.stop)
}

// change gives the running server another option, while it does not look; no click may run then.
func (r *rig) change(set func(*Options)) {
	r.server.looking.Lock()
	defer r.server.looking.Unlock()
	set(&r.server.o)
}

func (r *rig) restart() { r.t.Helper(); r.stop(); r.serve() }

// ordinary is an ordinary question with these options, each one an answer in words.
func ordinary(text string, options ...string) registry.Question {
	q := registry.Question{Text: text, RaisedBy: "fx-investigator", Kind: registry.QuestionOrdinary, Recommended: -1}
	for _, o := range options {
		q.Options = append(q.Options, registry.Option{Label: o, Means: "what " + o + " means", Effect: registry.OptionText})
	}
	return q
}

// questionsWait is what a task with n open questions waits for, in the factory's words: the last answer lets it go on.
func questionsWait(n int) string {
	if n == 1 {
		return "1 question before coding"
	}
	return strconv.Itoa(n) + " questions before coding"
}

// asks makes a task that waits on you with qs as its first revision, and gives its id.
func (r *rig) asks(key string, qs ...registry.Question) int64 {
	r.t.Helper()
	ctx := r.t.Context()
	task, err := r.reg.CreateTask(ctx, registry.Task{JiraKey: key, Kind: "feature", Repo: "example/shop", Title: key + ": Coupon expiry",
		State: registry.TaskNeedsYou, Stage: "questions", WaitsWho: "you", WaitsWhat: questionsWait(len(qs))})
	if err == nil {
		err = r.reg.ReplaceQuestions(ctx, task.ID, 1, qs)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return task.ID
}

// rawDB is a handle of the registry's file for what no code of the factory does.
func (r *rig) rawDB() *sql.DB {
	r.t.Helper()
	db, err := sql.Open("sqlite", r.layout.FactoryDB()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = db.Close() })
	return db
}

func (r *rig) question(id int64, rev, idx int) registry.Question {
	r.t.Helper()
	qs, err := r.reg.Questions(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, q := range qs {
		if q.Revision == rev && q.Index == idx {
			return q
		}
	}
	r.t.Fatalf("task %d has no question %d of revision %d", id, idx, rev)
	return registry.Question{}
}

// requests are the requests the daemon got, whatever became of them.
func (r *rig) requests() []registry.Request {
	r.t.Helper()
	qs, err := r.reg.RecentRequests(r.t.Context(), 100)
	if err != nil {
		r.t.Fatal(err)
	}
	return qs
}

// ask puts one request over a connection of its own, as magnum-slack does.
func (r *rig) ask(req buttonwire.Request) buttonwire.Reply {
	r.t.Helper()
	rep, err := r.tryAsk(req)
	if err != nil {
		r.t.Fatalf("%s: %v", req.Type, err)
	}
	return rep
}

func (r *rig) tryAsk(req buttonwire.Request) (buttonwire.Reply, error) {
	c, err := new(net.Dialer).DialContext(r.t.Context(), "unix", r.socket)
	if err != nil {
		return buttonwire.Reply{}, err
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	w, err := buttonwire.Handshake(c, buttonwire.Hello{Program: "magnum-slack", Commit: "def"})
	if err != nil {
		return buttonwire.Reply{}, err
	}
	if err := w.WriteRequest(req); err != nil {
		return buttonwire.Reply{}, err
	}
	return w.ReadReply()
}

func (r *rig) list() buttonwire.List {
	r.t.Helper()
	return *r.ask(buttonwire.Request{Type: buttonwire.RequestList, Open: slices.Collect(maps.Values(r.cards))}).List
}

// until waits for the list to be as cond says.
func (r *rig) until(what string, cond func(buttonwire.List) bool) buttonwire.List {
	r.t.Helper()
	end := time.Now().Add(15 * time.Second)
	for {
		l := r.list()
		if cond(l) {
			return l
		}
		if time.Now().After(end) {
			r.t.Fatalf("not in time: %s; the list is %+v", what, l)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waits looks now and gives the wait of task id as listed.
func (r *rig) waits(id int64) buttonwire.Wait {
	r.t.Helper()
	return r.waitOf(strconv.FormatInt(id, 10))
}

func (r *rig) waitOf(key string) buttonwire.Wait {
	r.t.Helper()
	r.server.look(r.t.Context())
	for _, w := range r.list().Waits {
		if w.Key == key {
			return w
		}
	}
	r.t.Fatalf("%s is not in the list %+v", key, r.list())
	return buttonwire.Wait{}
}

// post says that w stands in the channel.
func (r *rig) post(w buttonwire.Wait) buttonwire.Wait {
	r.t.Helper()
	if rep := r.ask(buttonwire.Request{Type: buttonwire.RequestPosted, Posted: &buttonwire.Posted{Key: w.Key, Revision: w.Revision, Channel: channel, TS: ts}}); rep.Type != buttonwire.ReplyOK {
		r.t.Fatalf("posted: %+v", rep)
	}
	r.cards[w.Key] = buttonwire.Card{Key: w.Key, Revision: w.Revision}
	return w
}

func offerOf(t *testing.T, w buttonwire.Wait, label string) buttonwire.Offer {
	t.Helper()
	for _, o := range w.Offers {
		if strings.HasPrefix(o.Label, label) {
			return o
		}
	}
	t.Fatalf("no button %q in %+v", label, w.Offers)
	return buttonwire.Offer{}
}

func takeOf(o buttonwire.Offer, envelope, text string) buttonwire.Take {
	return buttonwire.Take{Offer: o.ID, Team: team, User: user, Envelope: envelope, Channel: channel, TS: ts, Text: text}
}

func (r *rig) take(t buttonwire.Take) buttonwire.Result {
	r.t.Helper()
	return *r.ask(buttonwire.Request{Type: buttonwire.RequestTake, Take: &t}).Result
}

// ends asks for the result of a click until it does not run any more.
func (r *rig) ends(receipt string) buttonwire.Result {
	r.t.Helper()
	end := time.Now().Add(15 * time.Second)
	for {
		res := *r.ask(buttonwire.Request{Type: buttonwire.RequestResult, Receipt: receipt}).Result
		if res.State != buttonwire.StateRunning || time.Now().After(end) {
			return res
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (r *rig) wants(what string, res buttonwire.Result, state buttonwire.State, words ...string) {
	r.t.Helper()
	if res.State != state {
		r.t.Errorf("%s: %s %q, want %s", what, res.State, res.Words, state)
	}
	for _, w := range words {
		if !strings.Contains(res.Words, w) {
			r.t.Errorf("%s: the words %q do not say %q", what, res.Words, w)
		}
	}
}

// magnumDB is rawDB for magnum's registry.
func (r *rig) magnumDB() *sql.DB {
	r.t.Helper()
	db, err := sql.Open("sqlite", r.layout.DB()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = db.Close() })
	return db
}

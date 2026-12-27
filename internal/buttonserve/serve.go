// Package buttonserve is `magnum buttons serve`: it reads which questions of the factory wait on you, offers their
// answers as buttons to magnum-slack over a Unix socket (internal/buttonwire), and carries a click to the factory
// daemon as the request the screens and the CLI send. It holds no Slack token and decides nothing: the daemon takes
// or refuses each answer, and the factory's registry says what became of it.
//
// It reads the factory's registry read-only and never migrates it. Its own journal holds what it offered and what
// was clicked, so a restart loses no click and answers nothing twice.
package buttonserve

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/waitact"
)

const (
	// offerLife is how long a button works. renewAfter is when a wait that still stands gets new ones, early enough
	// that a reminder chosen just before is due while the old ones still work.
	offerLife  = 7 * 24 * time.Hour
	renewAfter = 5 * 24 * time.Hour
	// endedFor is how long an ended wait is named: longer than its buttons could live.
	endedFor = offerLife + 24*time.Hour
)

// Timing holds the waits of a run.
type Timing struct {
	Look  time.Duration // between two reads of what waits
	First time.Duration // the most a click waits for its first word: magnum-slack gives it 2.5 s with the way there and back
	// PollMin and PollMax bound the growing wait between two looks at a request that runs.
	PollMin, PollMax time.Duration
	Idle             time.Duration // the most a connection stays without a line
}

// DefaultTiming is what `magnum buttons serve` runs with.
func DefaultTiming() Timing {
	return Timing{Look: 30 * time.Second, First: 1500 * time.Millisecond, PollMin: 50 * time.Millisecond, PollMax: 2 * time.Second, Idle: 30 * time.Second}
}

// Options is what New needs.
type Options struct {
	Config    *config.Config
	Journal   *Journal
	FactoryDB string // the factory's registry
	// Needs is what waits on you as `magnum needs` lists it: the titles and since when.
	Needs func(ctx context.Context) []needyou.Item
	// Kick wakes the factory daemon; Alive says whether one runs.
	Kick   func() error
	Alive  func() bool
	Peer   PeerCheck
	Commit string // for the hello
	Log    *slog.Logger
	Now    func() time.Time // time.Now, and its zone is the words'
	Timing Timing
}

// Server is one run of `magnum buttons serve`.
type Server struct {
	o    Options
	j    *Journal
	work sync.WaitGroup // the clicks that run
	wake chan struct{}  // a look now

	looking sync.Mutex             // one look at a time; it guards shown and trouble
	shown   map[string]shownOffers // by the wait's key: the buttons' ids, which live in memory alone
	trouble string                 // why the last read failed, "" when it did not

	mu   sync.Mutex
	list buttonwire.List
	said time.Time // when a bad connection was last logged
}

type shownOffers struct {
	revision int64
	offers   []buttonwire.Offer
}

// ErrOff says that [buttons] is off.
var ErrOff = errors.New("the buttons are off: set enabled, slack_team and slack_user in [buttons]")

// New makes a server; it refuses while [buttons] is off (ErrOff).
func New(o Options) (*Server, error) {
	if !o.Config.Buttons.Enabled {
		return nil, ErrOff
	}
	return &Server{o: o, j: o.Journal, wake: make(chan struct{}, 1), shown: map[string]shownOffers{}}, nil
}

// now is the time in whole milliseconds, as the journal keeps it.
func (s *Server) now() time.Time { return s.o.Now().Truncate(time.Millisecond) }

// lookSoon asks for a look without waiting for the next one's time.
func (s *Server) lookSoon() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Server) lookLoop(ctx context.Context) {
	for {
		t := time.NewTimer(s.o.Timing.Look)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-s.wake:
			t.Stop()
		}
		s.look(ctx)
	}
}

// seen is a task that may wait on you and its questions, as the registry holds them.
type seen struct {
	key       string
	task      registry.Task
	questions []registry.Question
}

// read reads the tasks that need you, and those whose wait is known and did not end. A task whose questions do not
// read is left out, which ends nothing.
func (s *Server) read(ctx context.Context, known map[string]wait) ([]seen, error) {
	reg, err := registry.OpenReadOnly(s.o.FactoryDB)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reg.Close() }()
	tasks, err := reg.Tasks(ctx)
	if err != nil {
		return nil, err
	}
	var out []seen
	for _, t := range tasks {
		key := strconv.FormatInt(t.ID, 10) // as needyou's item of the task
		if old, ok := known[key]; t.State != registry.TaskNeedsYou && (!ok || !old.ended.IsZero()) {
			continue
		}
		qs, err := reg.Questions(ctx, t.ID)
		if err != nil {
			s.o.Log.Warn("a task's questions were not read; its wait stays as it is", "task", t.ID, "err", err)
			continue
		}
		out = append(out, seen{key, t, qs})
	}
	return out, nil
}

// look brings the list to what the registry says now. A read that fails changes nothing.
func (s *Server) look(ctx context.Context) {
	s.looking.Lock()
	defer s.looking.Unlock()
	err := s.lookNow(ctx)
	if ctx.Err() != nil {
		return
	}
	words := ""
	if err != nil {
		words = err.Error()
	}
	if words != s.trouble {
		if s.trouble = words; err != nil {
			s.o.Log.Warn("what waits was not read; the messages stay as they are", "err", err)
		} else {
			s.o.Log.Info("what waits is read again")
		}
	}
}

func (s *Server) lookNow(ctx context.Context) error {
	now := s.now()
	known, err := s.j.waits(ctx)
	if err != nil {
		return err
	}
	tasks, err := s.read(ctx, known)
	if err != nil {
		return err
	}
	var needs []needyou.Item
	if len(tasks) > 0 {
		needs = s.o.Needs(ctx)
	}
	var waits []buttonwire.Wait
	for _, x := range tasks {
		old := known[x.key]
		stands := old.key != "" && old.ended.IsZero()
		ask, open := waitact.Of(x.questions, x.task.QuestionRev)
		if !open || taskOver(x.task) {
			if !stands {
				continue
			}
			if over := closed(x.task, x.questions, old.asked, old.idx); over != nil {
				if err := s.j.end(ctx, x.key, over.ended(), now); err != nil {
					return err
				}
				delete(s.shown, x.key)
			}
			continue
		}
		revision, offers, err := s.show(ctx, x, ask, old, stands, now)
		if err != nil {
			return err
		}
		w := s.message(x, ask, needs)
		w.Revision, w.Offers = revision, offers
		waits = append(waits, w)
	}
	ended, err := s.j.ended(ctx, now.Add(-endedFor), buttonwire.MaxEnded)
	if err != nil {
		return err
	}
	list := s.fit(waits, ended)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = list
	return nil
}

// show gives the buttons of ask and the revision they belong to: a new one for another question, a due reminder and
// buttons that grow old; the same one otherwise. After a restart the ids are not known any more, so the same
// revision gets a second set: the first one, which a message shows, works on.
func (s *Server) show(ctx context.Context, x seen, ask waitact.Ask, old wait, stands bool, now time.Time) (int64, []buttonwire.Offer, error) {
	due := !old.remind.IsZero() && !now.Before(old.remind)
	stale := old.remind.IsZero() && len(ask.Choices) > 0 && now.Sub(old.minted) >= renewAfter
	w := old
	if !stands || old.sign != ask.Sign || due || stale {
		// From the clock, so a lost journal starts above every revision magnum-slack knows.
		w = wait{key: x.key, task: x.task.ID, revision: max(old.revision+1, now.Unix()), asked: ask.Revision, idx: ask.Index, sign: ask.Sign, minted: now}
	} else if have, ok := s.shown[x.key]; ok && have.revision == old.revision {
		return have.revision, have.offers, nil
	}
	rows, offers := make([]offer, len(ask.Choices)), make([]buttonwire.Offer, len(ask.Choices))
	for i, c := range ask.Choices {
		id := rand.Text() // 128 bits and more
		offers[i] = buttonwire.Offer{ID: id, Label: c.Label, Style: c.Style, Group: c.Group}
		rows[i] = offer{id: id, key: w.key, revision: w.revision, task: w.task, asked: w.asked, idx: w.idx, textHash: ask.TextHash, group: c.Group,
			option: c.Option, reminder: c.Reminder, expires: now.Add(offerLife)}
	}
	if err := s.j.show(ctx, w, rows, now.Add(-offerLife)); err != nil {
		return 0, nil, err
	}
	s.shown[x.key] = shownOffers{w.revision, offers}
	return w.revision, offers, nil
}

// message is the wait of x as magnum-slack shows it, without its revision and buttons.
func (s *Server) message(x seen, ask waitact.Ask, needs []needyou.Item) buttonwire.Wait {
	t := x.task
	w := buttonwire.Wait{Key: x.key, AskedRevision: int64(ask.Revision), Kind: ask.Kind, Question: ask.Question, Context: ask.Context,
		Options: ask.Options, Since: ask.Asked, Link: s.link(t)}
	topic := needyou.Topic(scrub.Text(t.Title), t.JiraKey)
	if i := slices.IndexFunc(needs, func(it needyou.Item) bool { return it.Key == x.key || slices.Contains(it.Keys, x.key) }); i >= 0 {
		topic = cmp.Or(needs[i].Topic, topic)
		if !needs[i].Since.IsZero() {
			w.Since = needs[i].Since
		}
	}
	w.Title = factory.TaskKey(t)
	if topic != "" {
		w.Title += ": " + topic
	}
	w.Title = waitact.Text(w.Title, buttonwire.MaxTitle)
	return w
}

// link is the page of the task: its issue's, which the question is about, else its PR's.
func (s *Server) link(t registry.Task) string {
	if t.JiraKey != "" {
		if key, url := config.Issue(t.JiraKey, s.o.Config.TrackersFor(t.Repo)); key == t.JiraKey && url != "" {
			return url
		}
	}
	if t.PRNumber > 0 && t.Repo != "" {
		return fmt.Sprintf("https://github.com/%s/pull/%d", t.Repo, t.PRNumber)
	}
	return ""
}

// fit is the list as one line can hold it: the ended waits, then the waits, the oldest first. A wait that does not
// fit, or that breaks the protocol, is left out, which changes nothing in Slack.
func (s *Server) fit(waits []buttonwire.Wait, ended []wait) buttonwire.List {
	l := buttonwire.List{Waits: []buttonwire.Wait{}, Ended: []buttonwire.Ended{}}
	for _, w := range ended {
		l.Ended = append(l.Ended, buttonwire.Ended{Key: w.key, Revision: w.revision, Words: w.words})
	}
	size := func(v any) int {
		b, err := json.Marshal(v)
		if err != nil {
			return buttonwire.MaxLine
		}
		return len(b) + 1
	}
	room := buttonwire.MaxLine - size(buttonwire.Reply{Type: buttonwire.ReplyWaits, List: &l}) - 1
	slices.SortStableFunc(waits, func(a, b buttonwire.Wait) int { return a.Since.Compare(b.Since) })
	for _, w := range waits {
		one := buttonwire.Reply{Type: buttonwire.ReplyWaits, List: &buttonwire.List{Waits: []buttonwire.Wait{w}}}
		if err := one.Validate(); err != nil {
			s.o.Log.Warn("a wait was left out", "key", w.Key, "err", err)
			continue
		}
		n := size(w)
		if len(l.Waits) == buttonwire.MaxWaits || n > room {
			s.o.Log.Warn("a wait was left out: the list is full", "key", w.Key)
			continue
		}
		room -= n
		l.Waits = append(l.Waits, w)
	}
	return l
}

// waiting is the list as the last look left it.
func (s *Server) waiting() *buttonwire.List {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &buttonwire.List{Waits: slices.Clone(s.list.Waits), Ended: slices.Clone(s.list.Ended)}
}

// taskOver: the task ended, and its questions with it.
func taskOver(t registry.Task) bool {
	return t.State == registry.TaskDone || t.State == registry.TaskStopped || t.State == registry.TaskFailed
}

// at says a time in the words of a message.
func at(t time.Time) string { return t.Local().Format("Jan 2 15:04 MST") }

// closure is why a question takes no answer any more: the answer that stands, or a reason and its time.
type closure struct {
	answered bool
	via      string // where the answer came from
	answer   string
	reason   string
	at       time.Time
}

// closed says why the question at asked and idx of task t takes no answer any more; nil while it does, and for a
// question that the registry does not hold, which is no proof of an end.
func closed(t registry.Task, qs []registry.Question, asked, idx int) *closure {
	i := slices.IndexFunc(qs, func(q registry.Question) bool { return q.Revision == asked && q.Index == idx })
	if i < 0 {
		return nil
	}
	q := qs[i]
	switch {
	case q.State == registry.QuestionAnswered:
		via := "in magnum"
		if q.AnsweredVia == registry.AnsweredViaSlack {
			via = "from Slack"
		} else if q.FromPast() {
			via = "from your past answers"
		}
		return &closure{answered: true, via: via, answer: waitact.Text(q.Answer, 300), at: q.Answered}
	case taskOver(t):
		return &closure{reason: "The task is " + t.State, at: t.Updated}
	case q.State != registry.QuestionOpen || t.QuestionRev != asked:
		c := &closure{reason: "The questions changed", at: t.Updated}
		// The revision that voided it, when it asks something, says when.
		if j := slices.IndexFunc(qs, func(n registry.Question) bool { return n.Revision == cmp.Or(q.VoidedBy, t.QuestionRev) }); j >= 0 {
			c.at = qs[j].Asked
		}
		return c
	}
	return nil
}

// ended are the words of a message whose wait is over.
func (c closure) ended() string {
	if c.answered {
		return fmt.Sprintf("Answered %s at %s: “%s”.", c.via, at(c.at), c.answer)
	}
	return fmt.Sprintf("%s in magnum at %s. This is not asked any more.", c.reason, at(c.at))
}

// late is the outcome of a click that came after the end.
func (c closure) late() buttonwire.Result {
	if c.answered {
		return buttonwire.Result{State: buttonwire.StateUsed, Words: fmt.Sprintf("Already answered %s at %s: “%s”. This click changed nothing.", c.via, at(c.at), c.answer)}
	}
	return buttonwire.Result{State: buttonwire.StateStale, Words: fmt.Sprintf("%s at %s, so this button does not fit any more. Nothing was done.", c.reason, at(c.at))}
}

// resume follows the clicks that a restart cut.
func (s *Server) resume(ctx context.Context) error {
	open, err := s.j.open(ctx)
	if err != nil {
		return err
	}
	for _, c := range open {
		s.start(ctx, c, true)
	}
	return nil
}

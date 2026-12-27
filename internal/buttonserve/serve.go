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
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/waitact"
)

const (
	// offerLife is how long a button works. renewAfter is when a wait that still stands gets new ones, early enough
	// that a reminder chosen just before is due while the old ones still work.
	offerLife  = 7 * 24 * time.Hour
	renewAfter = 5 * 24 * time.Hour
	// endedRoom is what the waits leave of a list's line for the ended ones, so neither keeps the other out.
	endedRoom = 32 << 10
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
	// Needs is what waits on you as `magnum needs` lists it: since when.
	Needs func(ctx context.Context) []needyou.Item
	// Asked is which open questions of a task's revision you asked of someone else, by index (factory.AskedOfOthers).
	Asked func(task int64, revision int, questions []registry.Question) (map[int]bool, error)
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
	list []buttonwire.Wait
	lost map[string]int64 // the cards of magnum-slack that the journal does not know, or not so high a revision of
	said time.Time        // when a bad connection was last logged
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
	asked     map[int]bool // the open ones that wait on someone else
}

// read reads the tasks that need you, and those with a wait that is known and did not end or with a card that is
// lost. A task that does not read is left out, which ends nothing; one that the registry does not hold is seen as
// ended.
func (s *Server) read(ctx context.Context, known map[string]wait, lost map[string]int64) ([]seen, error) {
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
	lost = maps.Clone(lost)
	for _, t := range tasks {
		key := strconv.FormatInt(t.ID, 10) // the key of `magnum needs --json` and the needs file's key_id
		_, forgotten := lost[key]
		delete(lost, key)
		if old, ok := known[key]; t.State != registry.TaskNeedsYou && !forgotten && (!ok || !old.ended.IsZero()) {
			continue
		}
		qs, err := reg.Questions(ctx, t.ID)
		var asked map[int]bool
		if err == nil {
			asked, err = s.o.Asked(t.ID, t.QuestionRev, qs)
		}
		if err != nil {
			s.o.Log.Warn("a task's questions were not read; its wait stays as it is", "task", t.ID, "err", err)
			continue
		}
		out = append(out, seen{key, t, qs, asked})
	}
	for key := range lost {
		out = append(out, seen{key: key, task: registry.Task{State: registry.TaskStopped}})
	}
	return out, nil
}

// look brings the list to what the registry says now. A read that fails changes nothing.
func (s *Server) look(ctx context.Context) {
	s.looking.Lock()
	defer s.looking.Unlock()
	err := s.lookNow(ctx)
	for i := 0; errors.Is(err, errMoved) && i < 3; i++ {
		err = s.lookNow(ctx) // with the wait as it is now
	}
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
	s.mu.Lock()
	lost := s.lost // a list replaces it and never changes it
	s.mu.Unlock()
	tasks, err := s.read(ctx, known, lost)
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
		ask, open := waitact.Of(x.questions, x.task.QuestionRev, x.asked)
		if !open || taskOver(x.task) {
			if card, ok := lost[x.key]; ok && old.key == "" {
				if err := s.j.endLost(ctx, x.key, card, "This does not wait any more. Look in magnum.", now); err != nil {
					return err
				}
			}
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
		shown, offers, err := s.show(ctx, x, ask, old, stands, lost[x.key], now)
		if err != nil {
			return err
		}
		w := s.message(x, ask, needs)
		w.Revision, w.Offers, w.Reminded = shown.revision, offers, shown.reminded
		if !shown.remind.IsZero() { // a card that is made anew keeps what the click on its reminder said
			w.Offers = slices.DeleteFunc(slices.Clone(offers), func(o buttonwire.Offer) bool { return o.Group == buttonwire.GroupRemind })
			w.Context = waitact.Text("Quiet until "+at(shown.remind)+".\n"+w.Context, buttonwire.MaxContext)
		}
		waits = append(waits, w)
	}
	list := s.fit(waits)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = list
	return nil
}

// show gives the buttons of ask and the wait with the revision they belong to: a new one for another question, a due reminder,
// buttons that grow old and a card above what the journal knows, which was lost; the same one otherwise. After a restart the ids are not known any more, so the same
// revision gets a second set: the first one, which a message shows, works on.
func (s *Server) show(ctx context.Context, x seen, ask waitact.Ask, old wait, stands bool, card int64, now time.Time) (w wait, buttons []buttonwire.Offer, err error) {
	same := stands && old.asked == ask.Revision && old.idx == ask.Index
	due := same && !old.remind.IsZero() && !now.Before(old.remind)
	stale := old.remind.IsZero() && len(ask.Choices) > 0 && now.Sub(old.minted) >= renewAfter
	w = old
	if !stands || old.sign != ask.Sign || due || stale || card > old.revision {
		// From the clock, so a lost journal starts above the revisions magnum-slack knows, also of the same second.
		w = wait{key: x.key, task: x.task.ID, revision: max(old.revision+1, card+1, now.UnixMilli()), asked: ask.Revision, idx: ask.Index, sign: ask.Sign, minted: now,
			reminded: old.reminded}
		switch {
		case due:
			w.reminded = max(old.reminded+1, now.Unix())
		case same:
			w.remind = old.remind // the same question in another look: the promise to ask again stands
		}
	} else if have, ok := s.shown[x.key]; ok && have.revision == old.revision {
		return old, have.offers, nil
	}
	rows, offers := make([]offer, len(ask.Choices)), make([]buttonwire.Offer, len(ask.Choices))
	for i, c := range ask.Choices {
		id := rand.Text() // 128 bits and more
		offers[i] = buttonwire.Offer{ID: id, Label: c.Label, Style: c.Style, Group: c.Group, Number: c.Number}
		rows[i] = offer{id: id, key: w.key, revision: w.revision, task: w.task, asked: w.asked, idx: w.idx, textHash: ask.TextHash, group: c.Group,
			number: c.Number, option: c.Option, reminder: c.Reminder, expires: now.Add(offerLife)}
	}
	if err := s.j.show(ctx, old, w, rows, now.Add(-offerLife)); err != nil {
		return w, nil, err
	}
	s.shown[x.key] = shownOffers{w.revision, offers}
	return w, offers, nil
}

// message is the wait of x as magnum-slack shows it, without its revision and buttons.
func (s *Server) message(x seen, ask waitact.Ask, needs []needyou.Item) buttonwire.Wait {
	t := x.task
	w := buttonwire.Wait{Key: x.key, AskedRevision: int64(ask.Revision), Kind: ask.Kind, Question: ask.Question, Context: ask.Context,
		Options: ask.Options, Since: ask.Asked, Link: s.link(t)}
	if i := slices.IndexFunc(needs, func(it needyou.Item) bool { return it.Key == x.key || slices.Contains(it.Keys, x.key) }); i >= 0 && !needs[i].Since.IsZero() {
		w.Since = needs[i].Since
	}
	w.Title = factory.TaskKey(t)
	if title := needyou.Title(t.Title, t.JiraKey); title != "" {
		w.Title += ": " + title
	}
	w.Title = waitact.Text(w.Title, buttonwire.MaxTitle)
	return w
}

// link is the page of the task: its issue's, which the question is about, else its PR's.
func (s *Server) link(t registry.Task) string {
	if url := factory.IssueURL(s.o.Config, t); url != "" {
		return url
	}
	if t.PRNumber > 0 && t.Repo != "" {
		return fmt.Sprintf("https://github.com/%s/pull/%d", t.Repo, t.PRNumber)
	}
	return ""
}

// size is what v takes of a line, with a comma.
func size(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return buttonwire.MaxLine
	}
	return len(b) + 1
}

func frame() int {
	return size(buttonwire.Reply{Type: buttonwire.ReplyWaits, List: &buttonwire.List{Waits: []buttonwire.Wait{}, Ended: []buttonwire.Ended{}}}) + 1
}

// fit is what of waits one line can hold, the oldest first, with endedRoom left. A wait that does not fit, or that
// breaks the protocol, is left out, which changes nothing in Slack.
func (s *Server) fit(waits []buttonwire.Wait) []buttonwire.Wait {
	var out []buttonwire.Wait
	room := buttonwire.MaxLine - endedRoom - frame()
	slices.SortStableFunc(waits, func(a, b buttonwire.Wait) int { return a.Since.Compare(b.Since) })
	for _, w := range waits {
		one := buttonwire.Reply{Type: buttonwire.ReplyWaits, List: &buttonwire.List{Waits: []buttonwire.Wait{w}}}
		if one.Validate() != nil { // a tracker without https: the question goes without its link
			w.Link = ""
			one.List.Waits[0] = w
		}
		if err := one.Validate(); err != nil {
			s.o.Log.Warn("a wait was left out", "key", w.Key, "err", err)
			continue
		}
		n := size(w)
		if len(out) == buttonwire.MaxWaits || n > room {
			s.o.Log.Warn("a wait was left out: the list is full", "key", w.Key)
			continue
		}
		room -= n
		out = append(out, w)
	}
	return out
}

// waiting is the list for magnum-slack, which shows the cards open: the waits as the last look left them, and which
// of its cards are over, however long ago, as many as the line still holds. It names the others again.
func (s *Server) waiting(ctx context.Context, open []buttonwire.Card) (*buttonwire.List, error) {
	s.mu.Lock()
	l := &buttonwire.List{Waits: append([]buttonwire.Wait{}, s.list...), Ended: []buttonwire.Ended{}}
	s.mu.Unlock()
	if len(open) == 0 {
		return l, nil
	}
	known, err := s.j.waits(ctx)
	if err != nil {
		return nil, err
	}
	room := buttonwire.MaxLine - frame()
	listed := map[string]bool{}
	for _, w := range l.Waits {
		room -= size(w)
		listed[w.Key] = true
	}
	lost := map[string]int64{}
	for _, c := range open {
		w, ok := known[c.Key]
		if c.Revision > w.revision { // an unknown key has revision 0
			lost[c.Key] = c.Revision
		}
		if !ok || listed[c.Key] || w.ended.IsZero() {
			continue
		}
		listed[c.Key] = true
		e := buttonwire.Ended{Key: c.Key, Revision: max(w.revision, c.Revision), Words: w.words} // the key waits no more, whatever the card's revision
		if n := size(e); n <= room && len(l.Ended) < buttonwire.MaxEnded {
			room -= n
			l.Ended = append(l.Ended, e)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lost = lost
	return l, nil
}

// taskOver: the task ended, and its questions with it.
func taskOver(t registry.Task) bool {
	return t.State == registry.TaskDone || t.State == registry.TaskStopped || t.State == registry.TaskFailed
}

// at says a time in the words of a message.
func at(t time.Time) string { return t.Local().Format("Jan 2 15:04 MST") }

// closure is why a question takes no answer any more: the answer that stands, or a reason and its time. The answer is
// for the one who clicked too late (late), never for the channel (ended).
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
		return fmt.Sprintf("Answered %s at %s.", c.via, at(c.at))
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

package buttonserve

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/waitact"
)

const (
	// requestLife is how long the factory daemon still takes a request (its requestTTL); after requestOver no daemon
	// that starts takes it any more.
	requestLife = 30 * time.Minute
	requestOver = requestLife + time.Minute

	wordsRuns    = "magnum has the answer and works on it."
	wordsDone    = "magnum has taken the answer."
	wordsUnknown = "magnum does not know this button any more. Nothing was done."
	wordsExpired = "This button is too old. Nothing was done. Answer in magnum."
	wordsNotYou  = "Only the Slack user of [buttons] may answer. Nothing was done."
	wordsNotHere = "This button belongs to another message. Nothing was done."
	wordsDecides = "Nothing was done: this question decides more than an answer now. Answer in magnum."
	wordsNoRead  = "Nothing was done: magnum's registry cannot be read now. Press again later, or answer in magnum."
	wordsNewer   = "A newer message asks this. Nothing was done: use its buttons."
	wordsNoSend  = "Nothing was done: the answer could not be handed to the factory daemon. Press again later, or answer in magnum."
	wordsTooLate = "Nothing was done: the factory daemon did not run in time to take it. Choose again."
	wordsStopped = "Nothing was done yet: the factory daemon does not run. It takes this answer if it starts by %s. After that the buttons come back."
)

func refused(words string) buttonwire.Result {
	return buttonwire.Result{State: buttonwire.StateRefused, Words: words}
}

// take writes a click down, starts it, and gives its first word: its outcome when that comes in time, else that it
// runs. A delivery that came before gets what became of the first one.
//
// An error means that the click is not written down: nothing was done, and the same delivery may be sent again.
func (s *Server) take(ctx context.Context, t buttonwire.Take) (buttonwire.Result, error) {
	t.Offer = hashID(t.Offer)
	c, first, err := s.j.begin(ctx, click{take: t, receipt: rand.Text(), state: buttonwire.StateRunning, outcome: wordsRuns, at: pressed(t.At, s.now())})
	if err != nil {
		return buttonwire.Result{}, fmt.Errorf("a click was not written down: %w", err)
	}
	if !first {
		s.o.Log.Info("a click came again", "envelope", t.Envelope, "state", c.state)
		return c.result(), nil
	}
	timer := time.NewTimer(s.o.Timing.First)
	defer timer.Stop()
	select {
	case r := <-s.start(ctx, c, false):
		return r, nil
	case <-timer.C:
	case <-ctx.Done():
	}
	return s.result(ctx, c.receipt), nil
}

// pressed is when a click that arrives now was made: at, which magnum-slack says, but never later than now, nor
// longer ago than a click may be on its way.
func pressed(at, now time.Time) time.Time {
	if at.IsZero() || at.After(now) {
		return now
	}
	if first := now.Add(-requestOver); at.Before(first) {
		return first
	}
	return at.Truncate(time.Millisecond)
}

// result is what became of the click of a receipt by now.
func (s *Server) result(ctx context.Context, receipt string) buttonwire.Result {
	c, ok, err := s.j.byReceipt(context.WithoutCancel(ctx), receipt)
	switch {
	case err != nil:
		s.o.Log.Error("a click was not read", "err", err)
		return buttonwire.Result{State: buttonwire.StateRunning, Words: wordsRuns, Receipt: receipt}
	case !ok:
		return buttonwire.Result{State: buttonwire.StateUnknown, Words: "magnum does not know this click. Look in magnum."}
	}
	return c.result()
}

// start works on click c behind the connection it came on; the channel gets its outcome. resumed: an earlier run
// began it.
func (s *Server) start(ctx context.Context, c click, resumed bool) <-chan buttonwire.Result {
	out := make(chan buttonwire.Result, 1)
	s.work.Go(func() {
		r, over := s.carry(ctx, c, resumed)
		if !over {
			return // the run ends; the next one follows the click
		}
		for wait := s.o.Timing.PollMin; ; wait = s.longer(wait) {
			err := s.j.finish(ctx, c.receipt, r, s.now())
			if err == nil {
				break
			}
			s.o.Log.Error("the outcome of a click was not written down", "err", err)
			if !sleep(ctx, wait) {
				return
			}
		}
		s.o.Log.Info("a click", "envelope", c.take.Envelope, "user", c.take.User, "offer", c.take.Offer, "key", c.offer.key, "group", c.offer.group, "state", r.State)
		r.Receipt = c.receipt
		out <- r
		s.lookSoon() // the next question, or the end of the wait
	})
	return out
}

// sleep waits for d; false: ctx ended.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *Server) longer(wait time.Duration) time.Duration { return min(2*wait, s.o.Timing.PollMax) }

// carry brings a click to its outcome; false: ctx ended first.
func (s *Server) carry(ctx context.Context, c click, resumed bool) (buttonwire.Result, bool) {
	switch c.offer.group {
	case "":
		return buttonwire.Result{State: buttonwire.StateUnknown, Words: wordsUnknown}, true
	case buttonwire.GroupRemind:
		r := s.remind(ctx, c)
		return r, ctx.Err() == nil
	}
	return s.answer(ctx, c, resumed)
}

// unfit is why the offer of click c does not take it by itself, nil when it does.
func (s *Server) unfit(c click) *buttonwire.Result {
	r := refused("")
	b := s.o.Config.Buttons
	switch {
	case c.take.Team != b.SlackTeam || c.take.User != b.SlackUser: // the daemon checks it again
		r.Words = wordsNotYou
	case !c.posted:
		r.Words = wordsNotHere
	case c.at.After(c.offer.expires):
		r = buttonwire.Result{State: buttonwire.StateStale, Words: wordsExpired}
	case (c.offer.group == buttonwire.GroupOwnWords) != (c.take.Text != ""), c.take.Text != "" && strings.TrimSpace(c.take.Text) == "":
		r.Words = "Nothing was done: the form holds the answer, and a button none."
	default:
		return nil
	}
	return &r
}

// ended looks in the registry whether the question of o still takes an answer: nil when it does.
func (s *Server) ended(ctx context.Context, reg *registry.Registry, o offer) (*buttonwire.Result, error) {
	t, err := reg.TaskByID(ctx, o.task)
	if err != nil {
		return nil, err
	}
	qs, err := reg.Questions(ctx, o.task)
	if err != nil {
		return nil, err
	}
	for _, q := range qs {
		if q.Revision == o.asked && q.Index == o.idx && registry.QuestionTextHash(q.Text) == o.textHash {
			if c := closed(t, qs, o.asked, o.idx); c != nil {
				r := c.late()
				return &r, nil
			}
			if q.Kind != registry.QuestionOrdinary { // it became one after the offer was made
				r := refused(wordsDecides)
				return &r, nil
			}
			return nil, nil
		}
	}
	return &buttonwire.Result{State: buttonwire.StateStale, Words: "magnum does not ask this any more. Nothing was done."}, nil
}

func (s *Server) remind(ctx context.Context, c click) buttonwire.Result {
	if r := s.unfit(c); r != nil {
		return *r
	}
	due, ok := c.offer.reminder.Due(c.at.In(s.o.Now().Location()))
	if !ok {
		return buttonwire.Result{State: buttonwire.StateUnknown, Words: wordsUnknown}
	}
	reg, err := registry.OpenReadOnly(s.o.FactoryDB)
	if err != nil {
		s.o.Log.Warn("the registry was not read for a click", "err", err)
		return refused(wordsNoRead)
	}
	defer func() { _ = reg.Close() }()
	over, err := s.ended(ctx, reg, c.offer)
	switch {
	case err != nil:
		s.o.Log.Warn("the registry was not read for a click", "err", err)
		return refused(wordsNoRead)
	case over != nil:
		return *over
	}
	r := buttonwire.Result{State: buttonwire.StateDone, Words: "Quiet until " + at(due) + ". Then this is asked again, if it still waits."}
	w, ok, err := s.j.remind(ctx, c, due, r, s.now())
	switch {
	case err != nil:
		s.o.Log.Error("a reminder was not written down", "err", err)
		return refused("Nothing was done: the reminder could not be written down. Press again later.")
	case ok:
		return r
	case w.revision == c.offer.revision && w.ended.IsZero():
		return refused("Nothing was done: this is quiet until " + at(w.remind) + " already.")
	}
	return buttonwire.Result{State: buttonwire.StateStale, Words: wordsNewer}
}

// answer hands the answer to the factory daemon and follows it to its end. It sends only when the registry holds no
// request of the click's receipt, whatever became of it.
func (s *Server) answer(ctx context.Context, c click, resumed bool) (buttonwire.Result, bool) {
	// A first read that fails refuses a new click; one that an earlier run may have sent waits for the registry.
	mayRun := resumed
	for wait := s.o.Timing.PollMin; ; wait = s.longer(wait) {
		r, err := s.step(ctx, c)
		if ctx.Err() != nil {
			return buttonwire.Result{}, false
		}
		if err != nil {
			s.o.Log.Warn("the registry was not read for a click", "err", err)
			if !mayRun {
				return refused(wordsNoRead), true
			}
		}
		if r != nil {
			return *r, true
		}
		mayRun = true
		if !sleep(ctx, wait) {
			return buttonwire.Result{}, false
		}
	}
}

// step looks once at what became of the click, and sends its request when there is none; nil: it runs.
func (s *Server) step(ctx context.Context, c click) (*buttonwire.Result, error) {
	reg, err := registry.OpenReadOnly(s.o.FactoryDB)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reg.Close() }()
	q, answered, err := reg.RequestByReceipt(ctx, c.receipt)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return s.first(ctx, reg, c)
	case err != nil:
		return nil, err
	case answered: // it counts, whatever the daemon still does with it
		return &buttonwire.Result{State: buttonwire.StateDone, Words: wordsDone}, nil
	case q.State == registry.RequestFailed:
		return s.failed(ctx, reg, c.offer, q.Result)
	case s.now().Sub(q.Created) > requestOver: // no daemon takes it any more, also one that only looks alive
		r := refused(wordsTooLate)
		return &r, nil
	}
	words := wordsRuns
	if !s.o.Alive() {
		words = fmt.Sprintf(wordsStopped, at(q.Created.Add(requestLife)))
	}
	return nil, s.j.say(ctx, c.receipt, words)
}

// first sends the request of a click that has none, unless it is too late or its question takes no answer.
func (s *Server) first(ctx context.Context, reg *registry.Registry, c click) (*buttonwire.Result, error) {
	if r := s.unfit(c); r != nil {
		return r, nil
	}
	if s.now().Sub(c.at) > requestLife {
		r := refused(wordsTooLate)
		return &r, nil
	}
	if over, err := s.ended(ctx, reg, c.offer); err != nil || over != nil {
		return over, err
	}
	// The end of a run must not cut the write: whether it was stored would not be known.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.enqueue(ctx, c); err != nil {
		s.o.Log.Error("an answer was not handed to the factory daemon", "err", err)
		if _, _, err := reg.RequestByReceipt(ctx, c.receipt); errors.Is(err, registry.ErrNotFound) {
			r := refused(wordsNoSend)
			return &r, nil
		}
		return nil, nil // it is there after all, or a later look says
	}
	if err := s.o.Kick(); err != nil {
		s.o.Log.Warn("the factory daemon was not woken; it takes the answer at its next tick", "err", err)
	}
	return nil, nil
}

func (s *Server) enqueue(ctx context.Context, c click) error {
	o := c.offer
	reg, err := registry.Open(s.o.FactoryDB, registry.Options{BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("the factory registry is at schema %d and this build reads %d", from, to)
	}})
	if err != nil {
		return err
	}
	defer func() { _ = reg.Close() }()
	x := &factory.AnswerExpect{TaskID: o.task, Revision: o.asked, Question: o.idx, TextHash: o.textHash, Option: o.option}
	if o.group == buttonwire.GroupOwnWords {
		x.Option, x.Words = "", c.take.Text
	}
	_, err = reg.EnqueueRequest(ctx, factory.ReqAnswer, factory.AnswerPayload{TaskID: o.task, Revision: o.asked,
		Answers: map[int]string{o.idx: x.Option + x.Words}, Surface: factory.SurfaceSlack, Receipt: c.receipt,
		By: &factory.AnswerBy{Team: c.take.Team, User: c.take.User}, Expect: x})
	return err
}

// failed is the outcome of a request the daemon refused. The registry says whether the question is over; while it
// is not, the buttons still stand.
func (s *Server) failed(ctx context.Context, reg *registry.Registry, o offer, result string) (*buttonwire.Result, error) {
	if over, err := s.ended(ctx, reg, o); err != nil || over != nil {
		return over, err
	}
	r := refused("Nothing was done: " + says(result, "the factory daemon refused it."))
	if factory.Expired(result) {
		r = refused(wordsTooLate)
	}
	return &r, nil
}

// says are the daemon's words as a result may hold them.
func says(words, none string) string {
	if s := waitact.Text(words, buttonwire.MaxWords-100); s != "" {
		return s
	}
	return none
}

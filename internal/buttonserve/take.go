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
	wordsUnknown = "magnum does not know this button any more. Nothing was done."
	wordsExpired = "This button is too old. Nothing was done. Answer in magnum."
	wordsNotYou  = "Only the Slack user of [buttons] may answer. Nothing was done."
	wordsNotHere = "This button belongs to another message. Nothing was done."
	wordsDecides = "Nothing was done: this question decides more than an answer now. Answer in magnum."
	wordsNoRead  = "Nothing was done: magnum's registry cannot be read now. Press again later, or answer in magnum."
	wordsNoSend  = "Nothing was done: the answer could not be handed to the factory daemon. Press again later, or answer in magnum."
	wordsNoNote  = "Nothing was done: the click could not be written down. Press again later, or answer in magnum."
	wordsTooLate = "Nothing was done: the factory daemon did not run in time to take it. Choose again."
	wordsStopped = "Nothing was done yet: the factory daemon does not run. It takes this answer if it starts by %s. After that the buttons come back."
)

func refused(words string) buttonwire.Result {
	return buttonwire.Result{State: buttonwire.StateRefused, Words: words}
}

// take writes a click down, starts it, and gives its first word: its outcome when that comes in time, else that it
// runs. A delivery that came before gets what became of the first one.
func (s *Server) take(ctx context.Context, t buttonwire.Take) buttonwire.Result {
	t.Offer = hashID(t.Offer)
	c, first, err := s.j.begin(ctx, click{take: t, receipt: rand.Text(), state: buttonwire.StateRunning, outcome: wordsRuns, at: s.now()})
	if err != nil {
		s.o.Log.Error("a click was not written down", "err", err)
		return refused(wordsNoNote)
	}
	if !first {
		s.o.Log.Info("a click came again", "envelope", t.Envelope, "state", c.state)
		return c.result()
	}
	timer := time.NewTimer(s.o.Timing.First)
	defer timer.Stop()
	select {
	case r := <-s.start(ctx, c, false):
		return r
	case <-timer.C:
	case <-ctx.Done():
	}
	return s.result(ctx, c.receipt)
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
		s.o.Log.Info("a click", "envelope", c.take.Envelope, "user", c.take.User, "offer", c.take.Offer, "state", r.State)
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
	for wait := s.o.Timing.PollMin; ; wait = s.longer(wait) {
		o, ok, err := s.j.offer(ctx, c.take.Offer)
		posted := false
		if err == nil && ok {
			posted, err = s.j.wasPosted(ctx, o, c.take.Channel, c.take.TS)
		}
		switch {
		case ctx.Err() != nil:
			return buttonwire.Result{}, false
		case err == nil && !ok:
			return buttonwire.Result{State: buttonwire.StateUnknown, Words: wordsUnknown}, true
		case err == nil:
			if r := s.unfit(c, o, posted); r != nil {
				return *r, true
			}
			if o.group == buttonwire.GroupRemind {
				r := s.remind(ctx, c, o)
				return r, ctx.Err() == nil
			}
			return s.answer(ctx, c, o, resumed)
		}
		s.o.Log.Error("an offer was not read", "err", err)
		if !resumed {
			return refused(wordsNoRead), true
		}
		if !sleep(ctx, wait) { // an earlier run may have sent it: only a read can say
			return buttonwire.Result{}, false
		}
	}
}

// unfit is why offer o does not take click c by itself, nil when it does. It goes by what the journal holds of the
// two, so a click gets the same word after a restart.
func (s *Server) unfit(c click, o offer, posted bool) *buttonwire.Result {
	r := refused("")
	b := s.o.Config.Buttons
	switch {
	case c.take.Team != b.SlackTeam || c.take.User != b.SlackUser: // the daemon checks it again
		r.Words = wordsNotYou
	case !posted:
		r.Words = wordsNotHere
	case c.at.After(o.expires):
		r = buttonwire.Result{State: buttonwire.StateStale, Words: wordsExpired}
	case (o.group == buttonwire.GroupOwnWords) != (c.take.Text != ""), c.take.Text != "" && strings.TrimSpace(c.take.Text) == "":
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

func (s *Server) remind(ctx context.Context, c click, o offer) buttonwire.Result {
	due, ok := o.reminder.Due(c.at.In(s.o.Now().Location()))
	if !ok {
		return buttonwire.Result{State: buttonwire.StateUnknown, Words: wordsUnknown}
	}
	reg, err := registry.OpenReadOnly(s.o.FactoryDB)
	if err != nil {
		s.o.Log.Warn("the registry was not read for a click", "err", err)
		return refused(wordsNoRead)
	}
	defer func() { _ = reg.Close() }()
	over, err := s.ended(ctx, reg, o)
	switch {
	case err != nil:
		s.o.Log.Warn("the registry was not read for a click", "err", err)
		return refused(wordsNoRead)
	case over != nil:
		return *over
	}
	if err := s.j.remind(ctx, o.key, due); err != nil {
		s.o.Log.Error("a reminder was not written down", "err", err)
		return refused(wordsNoNote)
	}
	return buttonwire.Result{State: buttonwire.StateDone, Words: "Quiet until " + at(due) + ". Then this is asked again, if it still waits."}
}

// answer hands the answer to the factory daemon and follows it to its end. It sends only when the registry holds
// neither a request nor an answer of the click's receipt.
func (s *Server) answer(ctx context.Context, c click, o offer, resumed bool) (buttonwire.Result, bool) {
	// A first read that fails refuses a new click; one that an earlier run may have sent waits for the registry.
	mayRun := resumed
	for wait := s.o.Timing.PollMin; ; wait = s.longer(wait) {
		r, err := s.step(ctx, &c, o)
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

// step looks once at what became of the click, and sends its request when nothing did; nil: it runs.
func (s *Server) step(ctx context.Context, c *click, o offer) (*buttonwire.Result, error) {
	reg, err := registry.OpenReadOnly(s.o.FactoryDB)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reg.Close() }()
	q, found, err := s.trace(ctx, reg, *c)
	if err != nil {
		return nil, err
	}
	if !found {
		if s.now().Sub(c.at) > requestLife {
			r := refused(wordsTooLate)
			return &r, nil
		}
		if over, err := s.ended(ctx, reg, o); err != nil || over != nil {
			return over, err
		}
		return s.send(ctx, c, o), nil
	}
	switch q.State {
	case registry.RequestDone:
		return &buttonwire.Result{State: buttonwire.StateDone, Words: says(q.Result, "Answered.")}, nil
	case registry.RequestFailed:
		return s.failed(ctx, reg, *c, o, q.Result)
	}
	c.request = q.ID
	words := wordsRuns
	if !s.o.Alive() {
		if s.now().Sub(q.Created) > requestOver {
			r := refused(wordsTooLate)
			return &r, nil
		}
		words = fmt.Sprintf(wordsStopped, at(q.Created.Add(requestLife)))
	}
	return nil, s.j.say(ctx, c.receipt, words)
}

// trace finds the request of the click, or, once the daemon stored its answer, that answer as a done request.
func (s *Server) trace(ctx context.Context, reg *registry.Registry, c click) (registry.Request, bool, error) {
	if c.request > 0 {
		q, err := reg.RequestByID(ctx, c.request)
		if err == nil && q.State != registry.RequestPending {
			return q, true, nil
		}
		if err != nil && !errors.Is(err, registry.ErrNotFound) {
			return q, false, err
		}
	}
	q, err := reg.PendingReceipt(ctx, factory.ReqAnswer, c.receipt)
	pending := err == nil
	if err != nil && !errors.Is(err, registry.ErrNotFound) {
		return q, false, err
	}
	switch result, err := reg.ReceiptResult(ctx, c.receipt); {
	case errors.Is(err, registry.ErrNotFound):
		return q, pending, nil
	case err != nil:
		return q, false, err
	case result != "" || !pending || !s.o.Alive():
		return registry.Request{State: registry.RequestDone, Result: result}, true, nil
	}
	return q, true, nil // stored, and what follows it still runs
}

// send queues the answer and wakes the daemon; nil: it is on its way.
func (s *Server) send(ctx context.Context, c *click, o offer) *buttonwire.Result {
	// The end of a run must not cut the write: whether it was stored would not be known.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	id, err := s.enqueue(ctx, *c, o)
	if err != nil {
		s.o.Log.Error("an answer was not handed to the factory daemon", "err", err)
		r := refused(wordsNoSend)
		return &r
	}
	c.request = id
	if err := s.j.sent(ctx, c.receipt, id); err != nil {
		s.o.Log.Warn("a request's number was not written down; its receipt finds it", "err", err)
	}
	if err := s.o.Kick(); err != nil {
		s.o.Log.Warn("the factory daemon was not woken; it takes the answer at its next tick", "err", err)
	}
	return nil
}

func (s *Server) enqueue(ctx context.Context, c click, o offer) (int64, error) {
	reg, err := registry.Open(s.o.FactoryDB, registry.Options{BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("the factory registry is at schema %d and this build reads %d", from, to)
	}})
	if err != nil {
		return 0, err
	}
	defer func() { _ = reg.Close() }()
	x := &factory.AnswerExpect{TaskID: o.task, Revision: o.asked, Question: o.idx, TextHash: o.textHash, Option: o.option}
	if o.group == buttonwire.GroupOwnWords {
		x.Option, x.Words = "", c.take.Text
	}
	return reg.EnqueueRequest(ctx, factory.ReqAnswer, factory.AnswerPayload{TaskID: o.task, Revision: o.asked,
		Answers: map[int]string{o.idx: x.Option + x.Words}, Surface: factory.SurfaceSlack, Receipt: c.receipt,
		By: &factory.AnswerBy{Team: c.take.Team, User: c.take.User}, Expect: x})
}

// failed is the outcome of a request the daemon refused. The registry says whether the question is over; while it
// is not, the buttons still stand.
func (s *Server) failed(ctx context.Context, reg *registry.Registry, c click, o offer, result string) (*buttonwire.Result, error) {
	if _, err := reg.ReceiptResult(ctx, c.receipt); err == nil { // this click's answer stands, and what follows it failed
		return &buttonwire.Result{State: buttonwire.StateDone, Words: "Answered, but the factory daemon could not go on: " + says(result, "no reason") + " Look in magnum."}, nil
	} else if !errors.Is(err, registry.ErrNotFound) {
		return nil, err
	}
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

package buttonserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/waitact"
)

// desk is where the click of an act goes: the daemon that takes it, and that daemon's registry, open for one look and
// read-only. A click's way (take, follow, remind) knows no more of an act than this.
type desk interface {
	// sent is the request that click c sent; nil: none ever was.
	sent(ctx context.Context, c click) (*request, error)
	// unfit is why the wait of o takes no click any more, nil when it does.
	unfit(ctx context.Context, o offer) (*buttonwire.Result, error)
	send(ctx context.Context, c click) error
	daemon() string // its name in the words
	kick() error
	alive() bool
	Close() error
}

// request is what became of a click's request.
type request struct {
	stored, failed bool   // stored: what the click does is, whatever the daemon still does with it
	done           string // the words of a stored one, which the channel reads
	result         string
	used, expired  bool // why it failed: another click or magnum was first; the daemon did not run in time
	began          bool // it did something that may stand, whatever its end: result says it all
	created        time.Time
}

// desk opens the desk of act.
func (s *Server) desk(act waitact.Act) (desk, error) {
	switch act {
	case waitact.ActAnswer, waitact.ActGoOn:
		reg, err := registry.OpenReadOnly(s.o.FactoryDB)
		if err != nil {
			return nil, err
		}
		return factoryDesk{reg, s}, nil
	case waitact.ActReviewAgain:
		st, err := s.openMagnum(true)
		if err != nil {
			return nil, err
		}
		return reviewDesk{st, s}, nil
	case waitact.ActSwitchAccount:
		st, err := s.openMagnum(true)
		if err != nil {
			return nil, err
		}
		return accountDesk{reviewDesk{st, s}}, nil
	}
	return nil, fmt.Errorf("a button of an unknown kind (%q)", act)
}

// factoryDesk takes the answers and the go-ons.
type factoryDesk struct {
	*registry.Registry
	s *Server
}

func (d factoryDesk) sent(ctx context.Context, c click) (*request, error) {
	done, result := wordsDone, d.ReceiptResult
	if c.offer.act == waitact.ActGoOn {
		done, result = wordsWentOn, d.GoOnResult
	}
	q, stored, err := d.RequestByReceipt(ctx, c.receipt)
	if errors.Is(err, registry.ErrNotFound) { // the registry can forget a request and still know what its click did
		if _, err = result(ctx, c.receipt); errors.Is(err, registry.ErrNotFound) {
			return nil, nil //nolint:nilnil // no request is an answer, not a failure
		}
		stored = true
	}
	if err != nil {
		return nil, err
	}
	return &request{stored: stored, done: done, failed: q.State == registry.RequestFailed, result: q.Result, created: q.Created,
		used: factory.WentOnAlready(q.Result), expired: factory.Expired(q.Result)}, nil
}

func (d factoryDesk) send(ctx context.Context, c click) error { return d.s.enqueue(ctx, c) }
func (d factoryDesk) daemon() string                          { return "the factory daemon" }
func (d factoryDesk) kick() error                             { return d.s.o.Kick() }
func (d factoryDesk) alive() bool                             { return d.s.o.Alive() }

func (d factoryDesk) unfit(ctx context.Context, o offer) (*buttonwire.Result, error) {
	t, err := d.TaskByID(ctx, o.task)
	if err != nil {
		return nil, err
	}
	qs, err := d.Questions(ctx, o.task)
	if err != nil {
		return nil, err
	}
	stale := &buttonwire.Result{State: buttonwire.StateStale, Words: "Magnum does not ask this any more. Nothing was done."}
	at := slices.IndexFunc(qs, func(q registry.Question) bool { return q.Revision == o.asked && q.Index == o.idx })
	if o.act == waitact.ActAnswer && (at < 0 || registry.QuestionTextHash(qs[at].Text) != o.textHash) {
		return stale, nil
	}
	c, err := over(ctx, d.Registry, t, qs, o.purpose)
	if err != nil {
		return nil, err
	}
	if c != nil {
		r := c.late()
		return &r, nil
	}
	if o.act == waitact.ActAnswer {
		if qs[at].Kind != registry.QuestionOrdinary { // it became one after the offer was made
			r := refused(wordsDecides)
			return &r, nil
		}
		return nil, nil //nolint:nilnil // nothing speaks against it
	}
	spans, err := d.Spans(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if _, err := factory.GoOnOffer(t, d.s.o.Config.Factory.Kinds[t.Kind], spans, qs); err != nil { // a question opened since, say
		r := refused("Nothing was done: " + says(err.Error(), "do it in Magnum."))
		return &r, nil
	}
	return nil, nil //nolint:nilnil // nothing speaks against it
}

// over says why the wait that p was made for takes no click any more; nil while it does. Only the registry's word is
// proof of an end.
func over(ctx context.Context, reg *registry.Registry, t registry.Task, qs []registry.Question, p purpose) (*closure, error) {
	switch p.act {
	case waitact.ActAnswer:
		return closed(t, qs, p.asked, p.idx), nil
	case waitact.ActGoOn:
		var w registry.Wait
		if err := json.Unmarshal([]byte(p.expect), &w); err != nil {
			return nil, fmt.Errorf("the wait of a go-on: %w", err)
		}
		spans, err := reg.Spans(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		inputs, err := reg.Inputs(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		return left(w, spans, inputs), nil
	}
	return nil, fmt.Errorf("a wait of an unknown kind (%q)", p.act)
}

// left says how wait w of a task with these spans and inputs of yours, both oldest first, ended: by the move after the
// one that began it. nil: it is the newest, or the registry does not hold it, which is no proof.
func left(w registry.Wait, spans []registry.Span, inputs []registry.Input) *closure {
	i := slices.IndexFunc(spans, func(s registry.Span) bool { return s.ID == w.Span })
	if i < 0 || i == len(spans)-1 {
		return nil
	}
	later := spans[i+1:]
	c := &closure{reason: "The wait changed", at: later[0].At}
	c.still = !slices.ContainsFunc(later, func(s registry.Span) bool { return s.To != registry.TaskNeedsYou })
	switch to := later[0].To; to {
	case registry.TaskActive:
		c.done, c.why = "Went on in Magnum", waitact.Text(later[0].Reason, 200)
		// The go-on's input is written right after its move, and says from where.
		j := slices.IndexFunc(inputs, func(in registry.Input) bool {
			return in.Kind == registry.InputRetry && in.Stage == w.Stage && !in.At.Before(later[0].At) && (len(later) < 2 || !in.At.After(later[1].At))
		})
		if j >= 0 && inputs[j].Surface == factory.SurfaceSlack {
			c.done, c.why = "Went on from Slack", ""
		}
	case registry.TaskDone, registry.TaskStopped, registry.TaskFailed:
		c.reason = "The task is " + to
	}
	return c
}

// enqueue writes the request of click c for the factory daemon.
func (s *Server) enqueue(ctx context.Context, c click) error {
	kind, payload, err := factoryRequest(c)
	if err != nil {
		return err
	}
	reg, err := registry.Open(s.o.FactoryDB, registry.Options{MustExist: true, BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("the factory registry is at schema %d and this build reads %d", from, to)
	}})
	if err != nil {
		return err
	}
	defer func() { _ = reg.Close() }()
	_, err = reg.EnqueueRequest(ctx, kind, payload)
	return err
}

func factoryRequest(c click) (kind string, payload any, err error) {
	o, by := c.offer, &factory.AnswerBy{Team: c.take.Team, User: c.take.User}
	if o.act == waitact.ActGoOn {
		w := new(registry.Wait)
		if err := json.Unmarshal([]byte(o.expect), w); err != nil {
			return "", nil, fmt.Errorf("the wait of a go-on: %w", err)
		}
		return factory.ReqRetry, factory.RetryPayload{TaskID: o.task, Surface: factory.SurfaceSlack, Receipt: c.receipt, By: by, Expect: w}, nil
	}
	x := &factory.AnswerExpect{TaskID: o.task, Revision: o.asked, Question: o.idx, TextHash: o.textHash, Option: o.option}
	if o.group == buttonwire.GroupOwnWords {
		x.Option, x.Words = "", c.take.Text
	}
	return factory.ReqAnswer, factory.AnswerPayload{TaskID: o.task, Revision: o.asked, Answers: map[int]string{o.idx: x.Option + x.Words},
		Surface: factory.SurfaceSlack, Receipt: c.receipt, By: by, Expect: x}, nil
}

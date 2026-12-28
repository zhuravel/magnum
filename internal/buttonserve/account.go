package buttonserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/clauth"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waitact"
)

// accountsEvery is how often serve reads clauth's status at most.
const accountsEvery = time.Minute

const (
	wordsSwitches      = "magnum began the switch and looks whether it worked."
	wordsSwitchStopped = "The switch began, and %s does not run now. When it starts, it looks whether the switch worked."
)

// accountPrefix starts the key of a paused agent kind's card: "pause:claude".
const accountPrefix = "pause:"

func ofAccount(key string) bool { return strings.HasPrefix(key, accountPrefix) }

// accounts is clauth's status as it was last read.
type accounts struct {
	at     time.Time
	status clauth.Status
	err    error
}

// readAccounts is readTasks for the agent kinds that magnum's review daemon paused at a usage limit. clauth is asked only
// while there is one.
func (s *Server) readAccounts(ctx context.Context, known map[string]wait, lost map[string]int64) ([]seen, error) {
	if s.o.Clauth == nil {
		return nil, nil
	}
	st, err := s.openMagnum(true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close() }()
	now := s.now()
	pauses, err := engine.AccountPauses(ctx, st, s.o.Config, now)
	if err != nil {
		return nil, err
	}
	last, err := engine.LastAccountSwitch(ctx, st)
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for key, w := range known {
		keys[key] = ofAccount(key) && w.stands()
	}
	for key := range lost {
		keys[key] = ofAccount(key)
	}
	var out []seen
	for _, p := range pauses {
		key := accountPrefix + p.Kind
		delete(keys, key)
		if last.Kind == p.Kind && last.Runs(now) { // a moment between two accounts is no wait, and ends none
			out = append(out, seen{key: key, hidden: true})
			continue
		}
		status, err := s.accountsNow(ctx, now)
		if err != nil {
			return nil, err
		}
		choice := status.Choice(p.Kind, now)
		x := seen{key: key, title: strings.ToUpper(p.Kind[:1]) + p.Kind[1:] + " is paused", hidden: choice.Active == ""}
		if choice.Active != "" {
			expect, err := json.Marshal(engine.AccountExpect{Kind: p.Kind, Since: p.Since, From: choice.Active})
			if err != nil {
				return nil, err
			}
			x.ask, x.open = waitact.SwitchAccount(string(expect), p.Kind, choice, p.Since, p.Until, at), true
		}
		if old := known[key]; old.stands() {
			if x.over, err = overAccount(old.purpose, pauses, last, choice.Active); err != nil {
				return nil, err
			}
		}
		out = append(out, x)
	}
	for key, wanted := range keys { // of a pause that is over
		if !wanted {
			continue
		}
		x := seen{key: key}
		if old := known[key]; old.stands() {
			if x.over, err = overAccount(old.purpose, pauses, last, ""); err != nil {
				return nil, err
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// accountsNow is clauth's status, at most accountsEvery old. The caller holds looking.
func (s *Server) accountsNow(ctx context.Context, now time.Time) (clauth.Status, error) {
	if a := s.accounts; a.at.IsZero() || now.Sub(a.at) >= accountsEvery || now.Before(a.at) {
		s.accounts = accounts{at: now}
		s.accounts.status, s.accounts.err = s.o.Clauth.Status(ctx)
	}
	return s.accounts.status, s.accounts.err
}

// overAccount says why the pause and the account that p was made for take no click any more; nil while they do. active
// is the active account, "" when it is not known.
func overAccount(p purpose, pauses []engine.AccountPause, last engine.AccountSwitch, active string) (*closure, error) {
	var x engine.AccountExpect
	if err := json.Unmarshal([]byte(p.expect), &x); err != nil {
		return nil, fmt.Errorf("the pause of an account: %w", err)
	}
	stands := slices.ContainsFunc(pauses, func(q engine.AccountPause) bool { return q.Kind == x.Kind && q.Since.Equal(x.Since) })
	switch {
	case last.Kind == x.Kind && last.Since.Equal(x.Since) && last.Result != "" && !last.Failed:
		return &closure{done: "Switched to " + clauth.Words(last.To) + " from Slack", at: last.Ran}, nil
	case !stands:
		return &closure{reason: "The pause is over"}, nil
	case active != "" && active != x.From:
		return &closure{reason: "The active account is " + clauth.Words(active) + " now"}, nil
	}
	return nil, nil //nolint:nilnil // it still stands
}

// accountDesk takes the clicks for another account.
type accountDesk struct{ reviewDesk }

func (d accountDesk) sent(ctx context.Context, c click) (*request, error) {
	q, err := d.RequestByReceipt(ctx, c.receipt)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil //nolint:nilnil // no request is an answer, not a failure
	}
	if err != nil {
		return nil, err
	}
	last, err := engine.LastAccountSwitch(ctx, d.Store)
	if err != nil {
		return nil, err
	}
	result := store.Deref(q.Result)
	return &request{stored: q.State == store.RequestDone, done: says(result, "magnum switched the account."), failed: q.State == store.RequestFailed, result: result,
		created: q.CreatedAt, expired: q.HandledAt != nil && q.HandledAt.Sub(q.CreatedAt) > requestLife && !engine.SwitchBegan(result),
		began: last.Receipt == c.receipt || engine.SwitchBegan(result)}, nil
}

func (d accountDesk) unfit(ctx context.Context, o offer) (*buttonwire.Result, error) {
	pauses, err := engine.AccountPauses(ctx, d.Store, d.s.o.Config, d.s.now())
	if err != nil {
		return nil, err
	}
	last, err := engine.LastAccountSwitch(ctx, d.Store)
	if err != nil {
		return nil, err
	}
	over, err := overAccount(o.purpose, pauses, last, "") // the daemon reads which account is active
	if err != nil || over == nil {
		return nil, err
	}
	r := over.late()
	return &r, nil
}

func (d accountDesk) send(ctx context.Context, c click) error {
	x := new(engine.AccountExpect)
	if err := json.Unmarshal([]byte(c.offer.expect), x); err != nil {
		return fmt.Errorf("the pause of an account: %w", err)
	}
	x.To = c.offer.option
	st, err := d.s.openMagnum(false)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	_, err = st.EnqueueRequest(ctx, engine.ReqSwitchAccount, engine.AccountPayload{Expect: x,
		Click: engine.Click{Surface: engine.SurfaceSlack, Receipt: c.receipt, By: &engine.ClickBy{Team: c.take.Team, User: c.take.User}}})
	return err
}

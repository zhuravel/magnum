package engine

// "Release" from a click in Slack (clicks.go; DECISIONS "magnum takes two
// acts from a click in Slack"): a held pool slot goes back to the pool, and
// only when it has nothing to lose: clean, not pinned, no agent at work, no
// chat of yours, no round and no fix. The click is bound to the slot, its PR
// and that hand-out of it. It is an eviction (evictReserved) with a stricter
// guard, never forced: the transaction that takes the click moves the slot
// to releasing, which no claim takes, and everything is looked at again
// before the sessions are parked and right before the reset, also when
// another daemon resumes it. What changed, or fails, before the reset ends
// the click and leaves the slot held for its PR.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// ReleaseFacts are what decides whether a button may offer to release a slot
// (ReleaseFactsOf reads them). Whether its checkout is clean is not among
// them: only the daemon looks into a checkout, when the click comes.
type ReleaseFacts struct {
	SlotID     int64
	Slot       string // its name
	Kind       string // store.SlotKindPool, …
	State      string
	PRID       int64  // the PR it holds; 0 = none
	Assignment int64  // this hand-out of it (the open assignment)
	Pooled     bool   // a configured pool has it, for a PR of the pool's repository
	Pinned     bool   // the slot or its PR
	Held       string // the hold a guard saved on it (hold_reason)
	Open       bool   // `magnum open` holds it for you, or you typed in its panes a moment ago
	Working    string // the role of an agent of its PR that works or waits on a dialog
	Round      bool   // a round of its PR runs, or is paused and goes on in it
	Fixing     bool   // a fix of its PR runs, or waits in it
}

// OfferRelease is what a button that releases the slot of f is made for, or
// why it gets none, in plain words ("" when it may have one).
func OfferRelease(f ReleaseFacts) (ReleaseExpect, string) {
	why := ""
	switch {
	case f.Kind != store.SlotKindPool:
		why = f.Slot + " is not a slot of a pool"
	case f.State != store.SlotHeld:
		why = "slot " + f.Slot + " is " + f.State + ", not held"
	case f.PRID == 0 || f.Assignment == 0:
		why = "slot " + f.Slot + " holds no PR"
	case !f.Pooled:
		why = "slot " + f.Slot + " does not hold a PR of its pool's repository"
	case f.Open:
		why = "slot " + f.Slot + " is open for you"
	case f.Pinned:
		why = "slot " + f.Slot + " or its PR is pinned"
	case f.Held != "":
		why = "slot " + f.Slot + " is held (" + f.Held + ")"
	case f.Working != "":
		why = "an agent works in slot " + f.Slot + " (" + f.Working + ")"
	case f.Round:
		why = "a review of its PR is under way in slot " + f.Slot
	case f.Fixing:
		why = "a fix of its PR is under way in slot " + f.Slot
	default:
		return ReleaseExpect{SlotID: f.SlotID, PRID: f.PRID, Assignment: f.Assignment}, ""
	}
	return ReleaseExpect{}, why
}

// ReleaseFactsOf reads the facts of slot slotID at now from the registry.
func ReleaseFactsOf(ctx context.Context, st *store.Store, cfg *config.Config, slotID int64, now time.Time) (ReleaseFacts, error) {
	sl, err := st.SlotByID(ctx, slotID)
	if err != nil {
		return ReleaseFacts{}, err
	}
	f := ReleaseFacts{SlotID: sl.ID, Slot: sl.Name, Kind: sl.Kind, State: sl.State, Pinned: sl.Pinned, Held: deref(sl.HoldReason), PRID: deref(sl.PRID)}
	if f.PRID == 0 {
		return f, nil
	}
	a, err := st.OpenAssignmentBySlot(ctx, sl.ID)
	switch {
	case err == nil && a.PRID == f.PRID:
		f.Assignment = a.ID
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return ReleaseFacts{}, err
	}
	pr, err := st.PRByID(ctx, f.PRID)
	if err != nil {
		return ReleaseFacts{}, err
	}
	repo, err := st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return ReleaseFacts{}, err
	}
	pool := cfg.PoolFor(sl.RepoFullName)
	f.Pooled = pool != nil && cfg.PoolFor(repo.FullName()) == pool
	f.Pinned = f.Pinned || pr.Pinned
	_, opened := OpenHoldOf(ctx, st, pr.ID) // without its pin a record holds nothing (OpenHolds)
	f.Open = opened && pr.Pinned || cfg.Daemon.CooldownUntil(pr.HumanActiveAt).After(now)
	f.Round = slices.Contains(store.InFlightStates, pr.State) || pr.State == store.PRPaused
	for _, key := range []string{KVPRFix(pr.ID), KVPRFixHeld(pr.ID), KVPRHeldMerge(pr.ID), kvPRFixPush(pr.ID)} {
		_, ok, err := st.GetKV(ctx, key)
		if err != nil {
			return ReleaseFacts{}, err
		}
		f.Fixing = f.Fixing || ok
	}
	f.Working, err = workingRole(ctx, st, pr.ID)
	return f, err
}

// workingRole is a role of PR prID with a run in flight, or whose agent
// works or waits on a dialog ("" = none).
func workingRole(ctx context.Context, st *store.Store, prID int64) (string, error) {
	runs, err := st.ActiveRuns(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range runs {
		if r.PRID == prID {
			return r.Role, nil
		}
	}
	sessions, err := st.SessionsByPR(ctx, prID)
	if err != nil {
		return "", err
	}
	for _, s := range sessions {
		status := herdr.Status(deref(s.AgentStatus))
		if s.State == store.SessionStarting || s.State == store.SessionLive && (status == herdr.StatusWorking || status == herdr.StatusBlocked) {
			return s.Role, nil
		}
	}
	return "", nil
}

// releaseClicked answers a click for a release, on the heavy worker as every
// release does.
func (e *Engine) releaseClicked(ctx context.Context, id int64, p TargetPayload) {
	err := e.mayClick(ctx, p.Click)
	switch {
	case !reflect.DeepEqual(p, TargetPayload{PRTarget: p.PRTarget, Slot: p.Slot, Click: p.Click, Expect: p.Expect}):
		err = errors.New("a release from Slack takes no options: use `magnum release`")
	case err == nil && (e.d.Slots == nil || e.d.DryRun):
		err = errors.New("this daemon releases no slots")
	}
	if err != nil {
		e.complete(ctx, id, err, "")
		return
	}
	e.heavyRequest(id, func(ctx context.Context) (string, error) { return e.releaseClick(ctx, p) })
}

// releaseClick takes the click p and runs its release, or goes on with one
// that a stop of the daemon cut. A release that ended answers with its end.
func (e *Engine) releaseClick(ctx context.Context, p TargetPayload) (string, error) {
	x := *p.Expect
	prev, taken, err := e.st.ClickByReceipt(ctx, p.Receipt)
	if err != nil {
		return "", err
	}
	if !e.reserveSlotWork(x.PRID, "its slot is being released") {
		if taken && prev.EndedAt == nil {
			return "", errors.New("the release has begun: magnum goes on with it")
		}
		if !taken {
			return "", fmt.Errorf("the slot is in use: %s", e.heldReason(x.PRID))
		}
	} else {
		defer e.endEviction(x.PRID)
	}
	take := store.ReleaseTake{MaxAge: clickTTL, Click: store.Click{Receipt: p.Receipt, PRID: x.PRID, SlotID: x.SlotID, AssignmentID: x.Assignment}}
	sl, pool, err := e.releaseOffered(ctx, p, taken)
	if err != nil {
		return "", err
	}
	take.Steps = "slot:" + sl.Name + ":release"
	take.Click.Result = "releasing " + sl.Name
	c, first, err := e.st.TakeReleaseClick(ctx, take)
	if err != nil {
		return "", clickRefused(err)
	}
	if first {
		e.event(ctx, "info", "slot:"+sl.Name, "slot.release_clicked", "a click in Slack: "+sl.Name+" is released", nil)
	}
	if c.EndedAt == nil {
		if sl, err = e.st.SlotByID(ctx, x.SlotID); err != nil {
			return "", err
		}
		err = e.evictReserved(ctx, pool, sl) // how it ended is on the click
		if ctx.Err() != nil {
			return "", err // the next daemon goes on with it
		}
		if c, _, err = e.st.ClickByReceipt(ctx, p.Receipt); err != nil {
			return "", err
		}
	}
	switch {
	case c.EndedAt == nil:
		return "", errors.New("the release of " + sl.Name + " has begun and is not done: magnum goes on with it")
	case c.Outcome != store.ClickReleased:
		return "", errors.New(c.Outcome)
	}
	return "released " + sl.Name, nil
}

// releaseOffered is the slot of p and its pool, when the button of p would
// be made for it now and its checkout is clean; a click taken before is only
// looked up. The caller holds the PR.
func (e *Engine) releaseOffered(ctx context.Context, p TargetPayload, taken bool) (store.Slot, config.Pool, error) {
	fail := func(err error) (store.Slot, config.Pool, error) { return store.Slot{}, config.Pool{}, err }
	sl, err := e.st.SlotByID(ctx, p.Expect.SlotID)
	if err != nil {
		return fail(err)
	}
	pool := e.cfg.PoolFor(sl.RepoFullName)
	switch {
	case pool == nil:
		return fail(errors.New(sl.Name + " is not a slot of a pool"))
	case taken:
		return sl, *pool, nil
	case p.Slot != "" && p.Slot != sl.Name:
		return fail(errors.New("the button was made for another slot"))
	}
	if p.PRTarget != (PRTarget{}) {
		if _, pr, err := e.resolve(ctx, p.PRTarget); err != nil {
			return fail(err)
		} else if pr.ID != p.Expect.PRID {
			return fail(errors.New("the button was made for another PR"))
		}
	}
	if err := e.releaseStands(ctx, sl, *p.Expect); err != nil {
		return fail(err)
	}
	if err := e.d.Slots.GuardClean(ctx, sl, *pool); err != nil {
		e.log.Info("a click's release is refused", "slot", sl.Name, "err", err)
		return fail(releaseRefused(err))
	}
	return sl, *pool, nil
}

// releaseStands is why slot sl is not free to go for the button made for x
// (store.OfferOverError), nil when it is. A slot in releasing counts as
// held: the click's own release moved it there.
func (e *Engine) releaseStands(ctx context.Context, sl store.Slot, x ReleaseExpect) error {
	f, err := ReleaseFactsOf(ctx, e.st, e.cfg, sl.ID, e.now())
	if err != nil {
		return err
	}
	if sl.State == store.SlotReleasing {
		f.State = store.SlotHeld
	}
	now, why := OfferRelease(f)
	switch {
	case why != "":
		return store.OfferOverError{Why: why}
	case now.PRID != x.PRID:
		return store.OfferOverError{Why: "slot " + sl.Name + " holds another PR now"}
	case now != x:
		return store.OfferOverError{Why: "slot " + sl.Name + " was given out again since"}
	}
	pr, err := e.st.PRByID(ctx, x.PRID)
	if err != nil {
		return err
	}
	if w, ok := e.factoryWaitOf(ctx, pr); ok { // fix_lease.go: the factory's fixer
		return store.OfferOverError{Why: "the PR of slot " + sl.Name + " waits for " + w.Detail}
	}
	return nil
}

// clickedRelease reports whether a click in Slack asked for the release of
// sl, which evictReserved is about to run or resume. While its reset is to
// come, everything it was taken on must still stand: the error is why not.
func (e *Engine) clickedRelease(ctx context.Context, sl store.Slot, pool config.Pool) (bool, error) {
	c, ok, err := e.st.OpenReleaseClick(ctx, sl.ID)
	if err != nil || !ok || c.MovedTo != "" {
		return ok, err
	}
	if err := e.releaseStands(ctx, sl, ReleaseExpect{SlotID: c.SlotID, PRID: c.PRID, Assignment: c.AssignmentID}); err != nil {
		return true, err
	}
	return true, e.d.Slots.ClickStands(ctx, sl, pool)
}

// keepClicked is err, of the release of sl, which it ends when a click asked
// for it and the slot was not reset yet: the slot is held for its PR again,
// as it was, and the click says why. A shutdown ends nothing: the next
// daemon goes on with it.
func (e *Engine) keepClicked(ctx context.Context, sl store.Slot, err error) error {
	if ctx.Err() != nil {
		return err
	}
	e.log.Info("a slot's release did not end", "slot", sl.Name, "err", err)
	c, ok, cerr := e.st.OpenReleaseClick(ctx, sl.ID)
	switch {
	case cerr != nil:
		return errors.Join(err, cerr)
	case ok && c.MovedTo != "":
		return err // reset: an ordinary release that stalled, which magnum resumes
	case ok:
		if cerr = e.st.EndReleaseClick(ctx, c, releaseRefused(err).Error()); errors.Is(cerr, store.ErrConflict) {
			cerr = e.st.EndClick(ctx, c.Receipt, releaseRefused(err).Error()) // something else moved the slot
		}
		if cerr != nil {
			return errors.Join(err, cerr)
		}
	default:
		if _, kept := errors.AsType[slots.ReleaseKeptError](err); !kept { // ClickStands ended it
			return err
		}
	}
	e.event(ctx, "info", "slot:"+sl.Name, "slot.release_kept", sl.Name+" stays with its PR: the release a click in Slack asked for ended: "+releaseRefused(err).Error(), nil)
	return err
}

// releaseRefused says in plain words why err ends a click's release; the
// text of an error nobody wrote for a reader stays in the log.
func releaseRefused(err error) error {
	if why := slots.ClickRefusal(err); why != "" {
		return errors.New(why)
	}
	switch {
	case errors.Is(err, agents.ErrShellHold):
		return errors.New("a program runs in a shell pane of the slot")
	case errors.Is(err, agents.ErrHumanActive):
		return errors.New("you typed in the panes of its PR a moment ago")
	case errors.Is(err, agents.ErrBusy):
		return errors.New("an agent of its PR is at work")
	}
	return errors.New("magnum could not release the slot, and left it as it was: its log says why")
}

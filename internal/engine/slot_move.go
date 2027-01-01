package engine

// Another slot before an alert (DECISIONS "A checkout that keeps failing in
// one slot is tried in another one before you hear of it"): on 2027-01-01 one
// slot's damaged packages failed a PR's checkout three times, and the PR asked
// for attention, although nothing was wrong with it and every other slot
// worked. So the last attempt of such a PR runs in another slot. The slot it
// leaves is released, which sets it up on the pool's base: when that fails
// too, the slot is what is broken, and it goes to the automatic repair
// (slot_auto_repair.go).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// The events of a PR that changes slots, under the PR: the change, and the
// checkout that then passed.
const (
	eventOtherSlot   = "round.other_slot"
	eventOtherSlotOK = "round.other_slot_ok"
)

// otherSlotWait is how long a PR that left its slot waits for another one.
// After it, any free slot will do, the one it left too.
const otherSlotWait = time.Hour

// kvPRSlotMove holds the PR's change of slots (slotMove as JSON): one per
// head, so a PR that fails in a second slot too asks for attention.
func kvPRSlotMove(prID int64) string { return fmt.Sprintf("pr.%d.slot_move", prID) }

// slotMove is a PR's change of slots for its commit Head.
type slotMove struct {
	Head string    `json:"head"`
	From int64     `json:"from"` // the slot it leaves
	Name string    `json:"name"`
	At   time.Time `json:"at"` // when that was decided, then when it left
	// Why is the cause of the failure it leaves for (slotless), "" for one
	// that names none.
	Why string `json:"why,omitempty"`
	// Left is how it left (movedFree, movedBroken, movedStays), "" until then.
	Left   string `json:"left,omitempty"`
	Passed bool   `json:"passed,omitempty"` // its checkout passed elsewhere
}

const (
	movedFree   = "free"   // the slot set itself up on the pool's base
	movedBroken = "broken" // it did not: the slot is what is broken
	movedStays  = "stays"  // the PR could not leave it
)

// slotMoveOf is pr's change of slots for its commit.
func (e *Engine) slotMoveOf(ctx context.Context, pr store.PR) (slotMove, bool) {
	m, ok := e.lastSlotMove(ctx, pr.ID)
	return m, ok && m.Head == pr.HeadSHA
}

// lastSlotMove is the PR's last change of slots, an earlier commit's too.
func (e *Engine) lastSlotMove(ctx context.Context, prID int64) (slotMove, bool) {
	var m slotMove
	raw, ok := e.getKV(ctx, kvPRSlotMove(prID))
	return m, ok && json.Unmarshal([]byte(raw), &m) == nil
}

// leaves reports that the PR at commit head is still to leave sl. A newer
// commit failed nowhere, so its PR keeps the slot, but not one whose release
// began: that goes on until the PR is out of it.
func (m slotMove) leaves(sl store.Slot, head string) bool {
	return m.Left == "" && m.From == sl.ID && (m.Head == head || sl.State != store.SlotHeld)
}

func (e *Engine) saveSlotMove(ctx context.Context, prID int64, m slotMove) {
	if b, err := json.Marshal(m); err == nil {
		e.setKV(ctx, kvPRSlotMove(prID), string(b))
	}
}

// leaveSlot decides, at the settle of job's failed setup se, that pr's next
// attempt runs in another slot: its checkout failed as often as it may in
// this one, for no reason that lies outside the slot. It reports whether it
// does, which leaves the PR its last attempt. A slot that is pinned or held
// keeps its PR, and so does a pool of one.
func (e *Engine) leaveSlot(ctx context.Context, job *roundJob, pr store.PR, se *setupError) bool {
	if !se.checkout || se.noCharge || notSetups(se.err) || pr.Attempts+2 < maxAttempts || pr.Pinned ||
		!job.hasSlot || job.pool == nil || job.pool.Max < 2 || job.kind == kindContinue || job.postMerge || job.complete != nil {
		return false
	}
	if fetchFailed(se.err) { // GitHub's or the PR's
		return false
	}
	if _, moved := e.slotMoveOf(ctx, pr); moved {
		return false
	}
	sl, err := e.st.SlotByID(ctx, job.slot.ID)
	if err != nil || sl.Kind != store.SlotKindPool || !evictable(sl) {
		return false
	}
	cause := setupCause(se.err, stepCheckout)
	e.saveSlotMove(ctx, pr.ID, slotMove{Head: pr.HeadSHA, From: sl.ID, Name: sl.Name, At: e.now(), Why: slotless(cause, sl)})
	e.event(ctx, "warn", prSubject(job.repo, pr.Number), eventOtherSlot,
		fmt.Sprintf("its checkout keeps failing in %s, so its next attempt runs in another slot: %s", sl.Name, clipCause(cause)),
		map[string]any{"slot": sl.Name})
	return true
}

// slotMoveGate makes the PR of job wait while it still has the slot it is to
// leave, and queues its leaving: the zero gate for any other PR. A failure
// that several slots share keeps the PR where it is, since every slot fails
// it, and a release it stopped waits for that failure's own tries.
func (e *Engine) slotMoveGate(ctx context.Context, job *roundJob, slot store.Slot) gate {
	m, ok := e.lastSlotMove(ctx, job.pr.ID)
	if !ok || !m.leaves(slot, job.pr.HeadSHA) || job.pool == nil || !evictable(slot) {
		return gate{}
	}
	shared := e.setups.has(ctx, slot)
	if shared && slot.State == store.SlotHeld {
		if !e.d.DryRun {
			m.Left = movedStays
			e.saveSlotMove(ctx, job.pr.ID, m)
		}
		return gate{}
	}
	if !shared && !e.d.DryRun {
		// The pool's one eviction at a time: a second one of this slot would
		// release it again under the PR that took it meanwhile.
		e.enqueueHeavy("evict:"+job.pool.Repo, e.moveJob(*job.pool, job.pr.ID, slot.ID))
	}
	return gate{reason: WaitSlot, text: "its checkout keeps failing in " + slot.Name + ": it gets another slot"}
}

// moveJob releases the slot that the PR is to leave (evictIf) and records how
// that ended. A slot that fails its setup on the pool's base too lets the PR
// go as broken. A failure that several slots share, or that is not the
// slot's, leaves it to the release's next try, the latter for otherSlotWait:
// the PR does not wait for ever, unless a person, or work nobody saved, holds
// the slot.
func (e *Engine) moveJob(pool config.Pool, prID, slotID int64) func(ctx context.Context) error {
	holds := func(sl store.Slot) bool { return sl.PRID != nil && *sl.PRID == prID }
	return func(ctx context.Context) error {
		err := e.evictIf(pool, slotID, func(sl store.Slot) bool {
			m, ok := e.lastSlotMove(ctx, prID)
			pr, err := e.st.PRByID(ctx, prID)
			return ok && err == nil && holds(sl) && m.leaves(sl, pr.HeadSHA)
		})(ctx)
		if ctx.Err() != nil {
			return err
		}
		sl, rerr := e.st.SlotByID(ctx, slotID)
		if rerr != nil {
			return errors.Join(err, rerr)
		}
		m, ok := e.lastSlotMove(ctx, prID)
		if !ok {
			return err
		}
		_, hold := slots.AsHold(err)
		unsaved, serr := slots.SaveFailures(ctx, e.st)
		hold = hold || serr != nil || slices.ContainsFunc(unsaved, func(f slots.SaveFailure) bool { return f.Slot == sl.Name })
		wait := e.now().Before(m.At.Add(otherSlotWait))
		switch {
		case !holds(sl):
			m.Left = leftAs(sl)
		case err == nil:
			return nil // a round or an open has the PR: its next dispatch asks again
		case sl.State == store.SlotHeld && (hold || !wait):
			m.Left = movedStays
		case hold || e.setups.has(ctx, sl):
			return err
		case wait && (sl.State == store.SlotHeld || notSetups(err) || !strings.Contains(err.Error(), depsStepMarker)):
			return err // only its own setup tells that the slot is broken
		default:
			if berr := e.st.BreakSlot(ctx, slotID, []string{store.SlotReleasing, store.SlotDirtySchema}, "broken", nil); berr != nil {
				return errors.Join(err, berr)
			}
			m.Left = movedBroken
		}
		m.At = e.now()
		e.saveSlotMove(ctx, prID, m)
		return err
	}
}

// leftAs is how a PR left sl, which is not its slot any more: free when sl
// went to work again, and so set the pool's base up, broken in any other state
// (its databases did not load, or somebody removed it).
func leftAs(sl store.Slot) string {
	if slices.Contains([]string{store.SlotFree, store.SlotClaimed, store.SlotHeld, store.SlotBusy}, sl.State) {
		return movedFree
	}
	return movedBroken
}

// slotsToAvoid are the slots a claim for pr leaves out: the one its checkout
// kept failing in, for otherSlotWait since it left. Another job than moveJob
// may have ended the release, which this notes then.
func (e *Engine) slotsToAvoid(ctx context.Context, pr store.PR) []int64 {
	m, ok := e.slotMoveOf(ctx, pr)
	if !ok {
		return nil
	}
	if m.Left == "" {
		m.Left, m.At = movedBroken, e.now()
		if sl, err := e.st.SlotByID(ctx, m.From); err == nil {
			m.Left = leftAs(sl)
		}
		e.saveSlotMove(ctx, pr.ID, m)
	}
	if e.now().Before(m.At.Add(otherSlotWait)) {
		return []int64{m.From}
	}
	return nil
}

// otherSlotPassed notes, once, that the checkout of job passed in another
// slot than the one it kept failing in.
func (e *Engine) otherSlotPassed(ctx context.Context, job *roundJob) {
	m, ok := e.slotMoveOf(ctx, job.pr)
	if !ok || m.Passed || !job.hasSlot || job.slot.ID == m.From {
		return
	}
	m.Passed = true
	e.saveSlotMove(ctx, job.pr.ID, m)
	e.event(ctx, "info", prSubject(job.repo, job.pr.Number), eventOtherSlotOK,
		fmt.Sprintf("its checkout passed in %s after it kept failing in %s", job.slot.Name, m.Name),
		map[string]any{"slot": job.slot.Name, "left": m.Name})
}

// blameOf is whose fault the failed checkout of job likely is, from its PR's
// change of slots: the PR's own change, when it failed in two slots for the
// same cause and the first one sets the pool's base up, which is the PR's base
// too ("" when magnum cannot tell, or no checkout failed).
func (e *Engine) blameOf(ctx context.Context, job *roundJob, pr store.PR) string {
	if job.checkoutErr == nil || job.pool == nil || deref(pr.BaseRef) != job.pool.Base {
		return ""
	}
	m, ok := e.slotMoveOf(ctx, pr)
	if ok && m.Left == movedFree && !m.Passed && job.slot.ID != m.From &&
		m.Why != "" && m.Why == slotless(setupCause(job.checkoutErr, stepCheckout), job.slot) {
		return attention.BlameChange
	}
	return ""
}

// slotless is a cause line of sl without the slot's own names, "" when it
// names no cause. Unlike slotSignature it keeps the folders of other paths:
// two files of one name are two causes.
func slotless(cause string, sl store.Slot) string {
	if slotSignature(cause, sl) == "" {
		return ""
	}
	for _, name := range []string{sl.Path, sl.Name, slots.SlotDBSlug(sl)} {
		if name != "" {
			cause = strings.ReplaceAll(cause, name, "<slot>")
		}
	}
	return cause
}

// whatFailed names, in a word of a closed set, what r's failure was about:
// the command of the checkout, or the checkout as such when it failed
// elsewhere ("" when no checkout failed, or for a reason that is never the
// PR's: a failed fetch, serversFault).
func whatFailed(job *roundJob, r attention.Reason) string {
	if job.checkoutErr == nil || strings.Contains(job.checkoutErr.Error(), "gitx: fetch ") || serversFault(job.checkoutErr) {
		return ""
	}
	return cmp.Or(r.What(), attention.WhatCode)
}

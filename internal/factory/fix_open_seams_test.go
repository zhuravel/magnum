package factory

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The seams of the look's start (T4d.2, fix_open_start.go) with its needs
// you (T4d.3, fix_open_needs.go) and its Actions batch (T4d.5,
// fix_open_runs.go), wired at T4d.2's merge: each row fails on the mutant
// its comment names (DECISIONS "The seams of the look's start").

// Every need of the verdict carries its typed reason, which your move on
// the factory's screen reads (reasonMove): the two needs of kind loop the
// look's start adds (lookQueue), a start the fix lane refused as nothing to
// fix and that refusal while it stands at the same fingerprint, carry
// fixwork.ReasonRefused, as the engine's openStart's do (fixwork's and the
// engine's tests of this name have the other rows). Mutants: either need
// with no reason.
func TestEveryNeedOfTheVerdictCarriesItsReason(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Pipeline.HandsOffAfterPush.Duration = 20 * time.Minute
	th := r.colleagueThread(4322458360)
	r.threads.set(7, th)
	r.pushedNow()
	r.tick() // the look reads the thread; hands off still
	r.threads.set(7, answered(th))
	r.clock.Add(21 * time.Minute) // past the hands-off time, before the safety read: the start's own read finds nothing
	want := func(name string) {
		t.Helper()
		v := r.wantOpen(fixwork.OpenNeedsYou, "nothing to fix")
		if i := slices.IndexFunc(v.Needs, func(n fixwork.OpenNeed) bool { return n.Kind == "loop" }); i < 0 || v.Needs[i].Reason != fixwork.ReasonRefused {
			t.Errorf("%s: needs %+v, want kind loop for %s", name, v.Needs, fixwork.ReasonRefused)
		}
	}
	r.tick()
	want("the fix lane's refusal")
	if l := r.ledger(); l.Refused == "" {
		t.Fatalf("ledger refused %q, want the refusal kept at the PR's fingerprint", l.Refused)
	}
	r.clock.Add(time.Minute)
	r.tick()
	want("the refusal that stands")
	// B4 of T4d.4's brief check: the look's verdict at a head where its CI
	// fix ended cannot needs you, kind ci, with the reason the class gives:
	// a second CI fix may find a flaky test, never a missing secret (fixwork's
	// ciCannotYours). Mutant: the need with no reason.
	for class, reason := range map[string]fixwork.NeedReason{"flaky": fixwork.ReasonCIFix, "secret": fixwork.ReasonCIYours} {
		c := newCIRig(t)
		lk := c.lookOn()
		rec := fixwork.CIFixRecord{Starts: []fixwork.CIFixStart{{Head: headA, Entries: []string{"Completion"}, At: t0.Add(-time.Hour),
			By: "autofix", Outcome: fixwork.CIOutcomeCannot, Why: class}}}
		if err := c.reg.UpdatePRWork(c.ctx, c.shopWork().ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIFix(rec) }); err != nil {
			t.Fatal(err)
		}
		c.fixTick()
		if v := lk.wantNeedsCI(": the CI fix found "); v.Needs[0].Reason != reason {
			t.Errorf("the cannot of class %s: need %+v, want %s", class, v.Needs[0], reason)
		}
	}
}

// The decision a queued fix of the look's makes again at its start
// (lookStands) works on a copy of the work's ledger, as the look's step
// does since T4d.3 (lookOpenPR): the starts of more than a day ago it
// prunes, the handed key a whole read no longer shows and the reviewer it
// seeds as waited stay in its copy, and the work its caller goes on with
// keeps the ledger as the look wrote it (the decision writes nothing).
// Mutant: lookStands' step on the work's own ledger, with no Clone.
func TestTheStartsDecisionChangesNothingOfTheLedgerItReads(t *testing.T) {
	r := newLookRig(t)
	now := r.clock.Now()
	r.fixes.mu.Lock()
	pr := r.fixes.looks[shopPR].PR
	r.fixes.mu.Unlock()
	key, gone := fixwork.ThreadKey(4322458360, 4322458360), fixwork.ThreadKey(4322458999, 4322458999)
	person := fixwork.Item{Key: key, Class: fixwork.ClassPerson, Kind: fixwork.ItemThread, URL: shopPage + "#discussion_r4322458360", By: "rev-ann"}
	r.seedLedger(fixwork.Ledger{Since: now.Add(-3 * time.Hour), Starts: []time.Time{now.Add(-25 * time.Hour), now.Add(-time.Hour)},
		Handed: map[string]time.Time{key: now.Add(-2 * time.Hour), gone: now.Add(-2 * time.Hour)},
		Waited: map[string]time.Time{"alice": now.Add(-2 * time.Hour)},
		Read:   fixwork.LedgerRead{Print: openPrint(pr), At: now.Add(-10 * time.Minute), Head: headA, Others: []fixwork.Item{person}}})
	w := r.work(r.w.ID)
	before, err := json.Marshal(w.Ledger)
	if err != nil {
		t.Fatal(err)
	}
	r.e.lookStands(r.ctx, w)
	if after, _ := json.Marshal(w.Ledger); !bytes.Equal(before, after) {
		t.Errorf("the start's decision changed the work's ledger:\n%s\nwant it as the look wrote it:\n%s", after, before)
	}
}

// The decision again at a queued fix's start makes no act (lookStands: no
// read of GitHub, no fetch, no act, no write): magnum's answer to the look's
// raise, there before the start, is the next look's to read, record and
// say once. Read at the start, it would be said there, and again by the
// next look, which reads the ledger the start never writes: two
// fix.open_needs_you events and two alerts for one raise. Mutant: lookFacts
// reading magnum's answer (lookAnswer) on the decision again too.
func TestTheStartsDecisionLeavesMagnumsAnswerToTheNextLook(t *testing.T) {
	r := newLookRig(t)
	why := attention.LookRaiseText(1, []string{shopPage + "#discussion_r4322458360"})
	r.fixes.mu.Lock()
	r.fixes.answers[41] = MagnumAnswer{State: store.RequestDone, Answer: "example/shop#7 needs you: " + fixwork.AttentionMessage(why)}
	r.fixes.mu.Unlock()
	r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Asked: &fixwork.LookAsk{Keys: []string{fixwork.ThreadKey(4322458360, 4322458360)},
		Why: why, Request: 41, At: r.clock.Now().Add(-time.Minute)}})
	said := func() (reads, events, alerts int) {
		r.fixes.mu.Lock()
		reads = r.fixes.answerReads
		r.fixes.mu.Unlock()
		return reads, len(r.events(0, "fix.open_needs_you")), len(r.events(0, "alert"))
	}
	r.e.lookStands(r.ctx, r.work(r.w.ID))
	if reads, events, alerts := said(); reads != 0 || events != 0 || alerts != 0 {
		t.Fatalf("the start's decision read magnum's answer %d times, said fix.open_needs_you %d times and alerted %d times; want none",
			reads, events, alerts)
	}
	r.tick()
	if _, events, alerts := said(); events != 1 || alerts != 1 {
		t.Errorf("the next look said fix.open_needs_you %d times and alerted %d times, want each once", events, alerts)
	}
	if l := r.ledger(); l.Asked != nil {
		t.Errorf("ledger asked %+v, want magnum's answer read and written by the look", l.Asked)
	}
	r.clock.Add(time.Minute)
	r.tick()
	if _, events, alerts := said(); events != 1 || alerts != 1 {
		t.Errorf("fix.open_needs_you said %d times and %d alerts after the look after, want each once", events, alerts)
	}
}

// The decision a queued fix of the look's makes again at its start
// (lookStands) reads nothing of GitHub and starts no check of the base,
// where both are due (a PR never read, its merge never checked): it
// decides from the look's last whole read and the last check's record
// (P3-1 of T4d.2's review). The look, given the same PR, reads it and
// fetches its base. Mutant: lookRead's `!s.again` cut; the decision's read
// cap (openReadsPerTick, spent) still keeps GitHub unread, but the base
// check due starts a fetch off the loop.
func TestTheStartsDecisionStartsNoFetchAndMakesNoRead(t *testing.T) {
	r, git := newLookGitRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.e.lookStands(r.ctx, r.work(r.w.ID))
	r.e.waitBackground()
	if got := git.fetchesOf(); len(got) != 0 {
		t.Errorf("fetches %v at the start's decision, want none", got)
	}
	if n := r.threadReads(); n != 0 {
		t.Errorf("the start's decision read GitHub %d times, want none", n)
	}
	r.look()
	r.e.waitBackground()
	if got, n := git.fetchesOf(), r.threadReads(); len(got) != 1 || n != 1 {
		t.Errorf("the look fetched %v and read GitHub %d times, want its base fetched and the PR read once: both were due", got, n)
	}
}

// The look's Actions calls for a PR in a tick go over one batch, released
// before any fixer starts (T4d.5's concern 1, for T4d.2's start). In the
// tick the look reads the shop PR's head runs (a token minted for its
// batch) and queues its loop on PR #8, and every batch minted is released
// by the time that loop's fixer starts: the fake runtime counts the fake
// CI's mints and releases at the fixer's start. startFixes runs only after
// the whole look (fix_lane.go: lookOpen, autofixOwn, startFixes), and no
// step that mints a batch reaches lookStart's queue (the runs read, the
// re-run and the CI workflow's start come on a verdict with no work), so
// the step's release before lookStart and its release at the step's end
// are the same today: T4d.4's CI read, the first Actions call beside a
// start, is the first to tell them apart. Mutant: the batch never ended
// (both of lookOpenPR's endActs dropped).
func TestTheLooksActionsBatchIsReleasedBeforeItsFixerStarts(t *testing.T) {
	r := rerunLook(t)
	eight := PRRef{Repo: "example/shop", Number: 8}
	r.handedOver(eight, headB)
	r.threads.set(8, r.colleagueThread(4322458370))
	type batches struct{ minted, released int }
	var mu sync.Mutex
	var atStart []batches
	r.rt.mu.Lock()
	r.rt.fixer.onStart = func(runtime.FixerStart) {
		r.ci.mu.Lock()
		b := batches{released: r.ci.released}
		for _, c := range r.ci.calls {
			if strings.HasPrefix(c, "actions:") {
				b.minted++
			}
		}
		r.ci.mu.Unlock()
		mu.Lock()
		atStart = append(atStart, b)
		mu.Unlock()
	}
	r.rt.mu.Unlock()
	r.tick() // the shop PR's head runs read in its batch; PR #8's loop queued
	if n := len(r.ci.callsOf("head_runs")); n != 1 {
		t.Fatalf("the head's runs read %d times in the look's tick, want the shop PR's once", n)
	}
	if w, err := r.reg.PRWorkOf(r.ctx, eight.Repo, eight.Number); err != nil || w.Phase == registry.PRWorkIdle {
		t.Fatalf("PR #8's work is %s (%v), want the look's loop queued in the same tick", w.Phase, err)
	}
	r.e.waitBackground()
	r.tick()
	r.e.waitBackground()
	if n := r.fixersOf(eight); n != 1 {
		t.Fatalf("%d fixers on PR #8, want the look's loop", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(atStart) != 1 || atStart[0].minted == 0 || atStart[0].released != atStart[0].minted {
		t.Errorf("at the fixer's start the CI batches were %+v (minted, released), want every minted batch released", atStart)
	}
}

package factory

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's starts (fix_open_start.go): the ports of the engine's
// fix_open_test.go start tests, under their names or the replacements
// DECISIONS "The look's starts" names, and the start's own rows.

// fixersOf counts the fixer starts on ref's work.
func (r *lookRig) fixersOf(ref PRRef) int {
	r.t.Helper()
	w, err := r.reg.PRWorkOf(r.ctx, ref.Repo, ref.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, s := range r.rt.fixerStarts() {
		if s.Work == w.ID {
			n++
		}
	}
	return n
}

// startedBy is who asked the shop PR's loop and whether the look queued it,
// as its record says ("" when it has none).
func (r *lookRig) startedBy() (string, bool) {
	r.t.Helper()
	b, err := os.ReadFile(r.e.loopPath(r.work(r.w.ID)))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	var l struct {
		By   string `json:"by"`
		Look bool   `json:"look"`
	}
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return l.By, l.Look
}

// wantAutofixLoop fails unless one fixer started on the shop PR, its loop
// the look's, asked by autofix.
func (r *lookRig) wantAutofixLoop() {
	r.t.Helper()
	if n := r.fixersOf(shopPR); n != 1 {
		v, _ := r.verdictOf(shopPR)
		r.t.Fatalf("%d fixers started (verdict %s: %s), want the loop the look started", n, v.Verdict, v.Why)
	}
	if by, look := r.startedBy(); by != engine.AutofixBy || !look {
		r.t.Fatalf("the loop was started by %q (the look's: %v), want autofix's, the look's", by, look)
	}
}

// findings makes magnum's last review of the shop PR, which stands at its
// head, have n P2s.
func (r *lookRig) findings(n int) {
	r.edit(shopPR, func(l *FixLook) {
		l.Review.Counts, l.Review.Verdict, l.Review.Event = [4]int{0, 0, n, 0}, store.VerdictBlocking, "REQUEST_CHANGES"
		sum := l.Review
		l.Stands = &sum
	})
}

// answered is th with the fixer's fix-marked reply, a minute after its
// last comment.
func answered(th github.Thread) github.Thread {
	last := th.Comments[len(th.Comments)-1]
	return fixerSays(th, last.ID+1, "Not a bug: stderr is logged above.\n\n"+postreview.FixReplyMarker, last.CreatedAt.Add(time.Minute))
}

// A clean review of magnum's at the head, a colleague's thread that nobody
// answered, the reviewers settled: the look queues a fix loop by itself,
// asked by autofix, and it starts (its claim, then its fixer's turn).
// The look's read decides the start, which reads GitHub no second time; the
// turn reads the threads at its prompt, as every cycle of the factory's
// does. The start counts once its fixer's turn went out.
func TestAutofixOpenStartsForAColleaguesThreadAfterACleanReview(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.fixTick()
	r.wantAutofixLoop()
	if evs := r.eventsWith("autofix.open", "autofix starts a fix loop on 1 thread of a person"); len(evs) != 1 {
		t.Errorf("autofix.open %+v, want the start said once", r.events(0, "autofix.open"))
	}
	if n := r.threadReads(); n != 2 {
		t.Errorf("threads read %d times, want the look's and the turn's: the start read GitHub no time of its own", n)
	}
	if l := r.ledger(); len(l.Starts) != 1 {
		t.Errorf("ledger starts = %v, want the one start", l.Starts)
	}
	r.wantOpen(fixwork.OpenFixing, "fixing, cycle 1 of 3")
}

// Under "open" the end of magnum's round starts nothing (autofix = "own"'s
// start does not run under it), so that every start waits for the
// reviewers to settle; the first look after the settle starts the loop on
// magnum's findings.
func TestTheRoundEndStartsNothingUnderOpen(t *testing.T) {
	r := newLookRig(t)
	r.findings(2)
	r.pushedNow() // magnum reviewed a head you just pushed
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "hands off")
	r.wantNothingQueued()
	r.clock.Add(31 * time.Minute)
	r.fixTick()
	r.wantAutofixLoop()
	if evs := r.eventsWith("autofix.open", "autofix starts a fix loop on 1 review of magnum's"); len(evs) != 1 {
		t.Errorf("autofix.open %+v, want the look's start on magnum's review", r.events(0, "autofix.open"))
	}
}

// When the fix lane refuses what the look decided to start as nothing to
// fix (the colleague's thread was answered after the look's read, which
// nothing has made due again, and the start's own read finds nothing
// waiting), the PR needs you with the refusal's sentence: never unknown.
// The look does not try again until the PR changes.
func TestANothingToFixRefusalNeedsYou(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Pipeline.HandsOffAfterPush.Duration = 20 * time.Minute
	th := r.colleagueThread(4322458360)
	r.threads.set(7, th)
	r.pushedNow()
	r.tick() // the look reads the thread; hands off still
	r.wantOpen(fixwork.OpenWaits, "hands off")
	r.threads.set(7, answered(th))
	r.clock.Add(21 * time.Minute) // past the hands-off time, before the safety read
	r.tick()
	v := r.wantOpen(fixwork.OpenNeedsYou, "nothing to fix: the review on aaaaaaa found nothing and no other reviewer's thread or comment waits")
	if !slices.ContainsFunc(v.Needs, func(n fixwork.OpenNeed) bool { return n.Kind == "loop" }) {
		t.Errorf("needs = %+v, want the loop's", v.Needs)
	}
	r.wantNothingQueued()
	reads := r.threadReads()
	r.clock.Add(time.Minute)
	r.tick()
	if n := r.threadReads() - reads; n != 0 {
		t.Errorf("the refused start was tried again (%d reads)", n)
	}
	r.wantOpen(fixwork.OpenNeedsYou, "nothing to fix")
}

// A start the fix lane refuses after its own read of GitHub (here the read
// fails) is not tried at every tick: the verdict waits with the refusal,
// and the look asks again 5 minutes later.
func TestARefusedStartIsTriedAgainAfterFiveMinutes(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Pipeline.HandsOffAfterPush.Duration = 20 * time.Minute
	r.threads.set(7, r.colleagueThread(4322458360))
	r.pushedNow()
	r.tick() // the look reads the thread; hands off still
	r.clock.Add(21 * time.Minute)
	r.threads.mu.Lock()
	r.threads.err = errors.New("HTTP 502")
	r.threads.mu.Unlock()
	r.tick() // the start reads again, and fails
	r.wantOpen(fixwork.OpenWaits, "could not be read: HTTP 502")
	if b, err := os.ReadFile(r.e.openPath(r.w)); err != nil || strings.Contains(string(b), "no_fixer") {
		t.Errorf("a read that failed says that no fixer can start: %s, %v", b, err)
	}
	reads := r.threadReads()
	r.clock.Add(time.Minute)
	r.tick()
	if n := r.threadReads() - reads; n != 0 {
		t.Errorf("the refused start was tried again a minute later (%d reads)", n)
	}
	r.wantOpen(fixwork.OpenWaits, "could not be read")
	r.threads.mu.Lock()
	r.threads.err = nil
	r.threads.mu.Unlock()
	r.clock.Add(5 * time.Minute)
	r.fixTick()
	r.wantAutofixLoop()
}

// The look decides on magnum's rows as it read them at the start of its
// step, and magnum can move a PR to needs attention after that (a loop's
// end, a round): the start reads the PR's row again and waits for the next
// look when it changed, so no loop starts over the attention.
func TestTheLookStartsNothingOnAPRThatChangedDuringIt(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	var once sync.Once
	r.threads.mu.Lock()
	r.threads.onRead = func(string) { // during the look's own read of GitHub, after it read magnum's row
		once.Do(func() {
			r.edit(shopPR, func(l *FixLook) {
				l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, new("fix: fix run failed: the push was refused"), attention.KindFix
				l.PR.UpdatedAt = r.clock.Now()
			})
		})
	}
	r.threads.mu.Unlock()
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "the PR changed during the look; the next look decides on it")
	r.wantNothingQueued()
	r.threads.mu.Lock()
	r.threads.onRead = nil
	r.threads.mu.Unlock()
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "needs your attention")
	r.wantNothingQueued()
}

// The factory's pause (`magnum pause`) holds the look's starts: a PR with
// work waits and says so, spends none of its daily starts and needs nobody.
// The first look after the pause ends starts the loop, with nothing new on
// GitHub (P3-2 of T4d.1's review: the pause in the verdict holds the start).
func TestAPausedLookStartsNothingUntilThePauseEnds(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.pause(time.Time{}, "")
	r.tick()
	r.tick()
	if v := r.wantOpen(fixwork.OpenWaits, "paused by you: 1 thread of a person waits for `magnum resume`"); len(v.Needs) != 0 {
		t.Errorf("needs = %+v under the pause, want none", v.Needs)
	}
	if l := r.ledger(); len(l.Starts) != 0 {
		t.Errorf("starts = %v under the pause, want none spent", l.Starts)
	}
	r.wantNothingQueued()
	if err := RemovePause(r.layout); err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.wantAutofixLoop()
}

// [daemon] quiet_hours hold the look's starts until they end: the verdict
// names the window's end, and the first look after it starts the loop.
func TestQuietHoursHoldTheLooksStartsUntilTheirEnd(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	now := r.clock.Now()
	end := now.Add(2 * time.Hour).Truncate(time.Minute)
	r.cfg.Daemon.QuietHours = now.Add(-time.Hour).Local().Format("15:04") + "-" + end.Local().Format("15:04")
	r.tick()
	r.wantNothingQueued()
	if v := r.wantOpen(fixwork.OpenWaits, "quiet hours ("+r.cfg.Daemon.QuietHours+"): 1 thread of a person waits until "+
		fixwork.WaitClock(end, now)); !v.Until.Equal(end) {
		t.Errorf("until = %s, want the window's end %s", v.Until, end)
	}
	if l := r.ledger(); len(l.Starts) != 0 {
		t.Errorf("starts = %v inside quiet hours, want none spent", l.Starts)
	}
	r.clock.Set(end)
	r.fixTick()
	r.wantAutofixLoop()
}

// A loop you ask for runs under the factory's pause: `magnum pause` holds
// what starts by itself, never `f` (the engine's rule; README: "and `f`
// still starts one"). Here magnum's review found nothing, and your fix
// answers the colleague's thread that waits.
func TestFStartsALoopUnderThePause(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.pause(time.Time{}, "")
	r.tick()
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix under the pause: %s %q", q.State, q.Result)
	}
	r.fixTick()
	if n := r.fixersOf(shopPR); n != 1 {
		t.Fatalf("%d fixers under the pause, want the loop f asked for", n)
	}
	if by, look := r.startedBy(); by != "magnum fix" || look {
		t.Errorf("the loop was started by %q (the look's: %v), want yours", by, look)
	}
}

// A start whose claim found no free fix copy (the engine's: no free slot)
// spends none of the PR's daily starts: the loop's claim waits with no turn
// out, and stopped there it counted nothing, so with autofix_max_loops = 1
// the next look starts the loop again, which counts once its turn goes out.
func TestAStartThatFoundNoFixCopySpendsNoStart(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Pipeline.AutofixMaxLoops = 1
	r.threads.set(7, r.colleagueThread(4322458360))
	block := make(chan struct{})
	r.copies.mu.Lock()
	r.copies.fix.block = block
	r.copies.mu.Unlock()
	r.tick() // the look queues the loop and its claim begins, which waits for a fix copy
	r.tick()
	if n, l := r.fixersOf(shopPR), r.ledger(); n != 0 || len(l.Starts) != 0 {
		t.Fatalf("%d fixers and starts %v while the claim waits, want none", n, l.Starts)
	}
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	close(block)
	r.e.waitBackground()
	if l := r.ledger(); len(l.Starts) != 0 {
		t.Fatalf("starts = %v after a loop whose turn never went out, want none", l.Starts)
	}
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.reviewedNow() // your stop holds autofix off the head until magnum reviews again (fix_autofix_holds.go)
	r.fixTick()
	r.fixTick()
	if n := r.fixersOf(shopPR); n != 1 {
		v, _ := r.verdictOf(shopPR)
		t.Fatalf("%d fixers (verdict %s: %s), want the loop started again: the start that found no copy is not counted", n, v.Verdict, v.Why)
	}
	if l := r.ledger(); len(l.Starts) != 1 {
		t.Errorf("starts = %v, want the one loop whose turn went out", l.Starts)
	}
}

// A later cycle of a loop the look started that finds no free fix copy
// waits for one, and its loop's start stays one of the PR's daily starts,
// once: a next cycle's turn adds no start.
func TestALaterCycleThatFoundNoFixCopyKeepsItsLoopsStart(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.fixTick()
	r.wantAutofixLoop()
	if l := r.ledger(); len(l.Starts) != 1 {
		t.Fatalf("starts = %v, want the loop the look started", l.Starts)
	}
	r.restart() // a fresh daemon: no checkout held in memory, so the next cycle claims one
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) { u.Set("cycle", 2) }); err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	r.copies.mu.Lock()
	r.copies.fix.block = block
	r.copies.mu.Unlock()
	r.tick()
	r.tick()
	if l := r.ledger(); len(l.Starts) != 1 {
		t.Errorf("starts = %v while cycle 2 waits for a fix copy, want the loop's start kept", l.Starts)
	}
	close(block)
	r.fixTick()
	if l := r.ledger(); len(l.Starts) != 1 {
		t.Errorf("starts = %v after cycle 2, want the loop's one start", l.Starts)
	}
}

// Two PRs with work and fix_max_active = 1: the look starts one loop in the
// tick, and the other waits in line, saying so in the queue's words, with
// no claim and no start spent (the engine's: no more slot loops in a tick
// than slots are free).
func TestTheLookStartsNoMoreLoopsInATickThanFixMaxActiveAllows(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Factory.FixMaxActive = 1
	eight := PRRef{Repo: "example/shop", Number: 8}
	r.handedOver(eight, headB)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.threads.set(8, r.colleagueThread(4322458370))
	r.tick() // the look queues both, and its verdict of the second says it waits for the first
	words := 0
	for _, ref := range []PRRef{shopPR, eight} {
		if v, ok := r.verdictOf(ref); ok && strings.Contains(v.Why, "a fix is queued: it starts when one of 1 fix loops is free (1 of [factory] "+
			"fix_max_active = 1 are at work or start first)") {
			words++
		}
	}
	if words != 1 {
		t.Errorf("%d verdicts of the look's tick say the fix waits for the one queued first, want one", words)
	}
	r.e.waitBackground()
	r.tick()
	if n7, n8 := r.fixersOf(shopPR), r.fixersOf(eight); n7+n8 != 1 {
		t.Fatalf("fixers %d and %d, want one loop", n7, n8)
	}
	waiting := shopPR
	if r.fixersOf(shopPR) == 1 {
		waiting = eight
	}
	v, ok := r.verdictOf(waiting)
	if !ok || v.Verdict != fixwork.OpenWaits || !strings.Contains(v.Why, "a fix is queued: it starts when one of 1 fix loops is free") {
		t.Errorf("PR #%d: verdict %+v, want it waiting in line for a free loop", waiting.Number, v)
	}
	w, err := r.reg.PRWorkOf(r.ctx, waiting.Repo, waiting.Number)
	if err != nil {
		t.Fatal(err)
	}
	if w.Phase != registry.PRWorkQueued || len(w.Ledger.Starts) != 0 {
		t.Errorf("PR #%d: %s with starts %v, want queued with none spent", waiting.Number, w.Phase, w.Ledger.Starts)
	}
}

// Under the factory's drain for a restart the look's start waits in line,
// the verdict naming the drain, and nothing is claimed or spent for a loop
// that cannot start before the restart (the engine's: a full pool leaves
// the fix job's refusals first).
func TestADrainHoldsTheLooksQueuedFixAndClaimsNothing(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.e.drainerAlive = func(Drain) bool { return true }
	r.installDrain(4242)
	r.fixTick()
	r.wantOpen(fixwork.OpenWaits, "the factory daemon is restarting")
	if n, claims := r.fixersOf(shopPR), r.copies.fixClaims(); n != 0 || claims != 0 {
		t.Errorf("%d fixers, %d claims under the drain, want none", n, claims)
	}
	if l := r.ledger(); len(l.Starts) != 0 {
		t.Errorf("starts = %v under the drain, want none spent", l.Starts)
	}
}

// A fix the look queued starts only while its work stands (F1 and F2 of
// T4b's review, for the look): at its start it decides the verdict again
// from the look's last whole read, its own queued fix left out, and starts
// only while that verdict still says fixing on work at its head. Here it
// waits in line out the fixer's pause, magnum's findings it was queued on.
// Answered meanwhile (magnum's re-review of the head found nothing), it is
// dropped quietly with that verdict's words, no fixer starts and no start
// of the day is spent; still open, it starts.
func TestALookQueuedFixStartsOnlyWhileItsWorkStands(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer bool
	}{{"answered", true}, {"still open", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLookRig(t)
			r.findings(2)
			r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
			r.fixTick()
			if w := r.work(r.w.ID); w.Phase != registry.PRWorkQueued {
				t.Fatalf("the fix is %s, want queued behind the fixer's pause", w.Phase)
			}
			r.wantOpen(fixwork.OpenWaits, "a fix is queued: it starts when claude's pause ends")
			if tc.answer {
				r.edit(shopPR, func(l *FixLook) {
					l.Review.RunID, l.Review.ReviewID, l.Review.Counts, l.Review.Verdict = "r-review-2", 2, [4]int{}, store.VerdictClean
					sum := l.Review
					l.Stands = &sum
				})
			}
			r.rt.setPaused("claude", nil)
			r.fixTick()
			l := r.ledger()
			if !tc.answer {
				r.wantAutofixLoop()
				if len(l.Starts) != 1 {
					t.Errorf("starts = %v, want the loop's", l.Starts)
				}
				return
			}
			if n := r.fixersOf(shopPR); n != 0 || len(l.Starts) != 0 {
				t.Fatalf("%d fixers, starts %v after the work was answered, want none", n, l.Starts)
			}
			if w := r.work(r.w.ID); w.Phase != registry.PRWorkIdle || !w.WorkedAt.IsZero() {
				t.Errorf("the dropped fix: %s, worked %v; want idle, never worked", w.Phase, w.WorkedAt)
			}
			if evs := r.eventsWith("fix.dropped", "the look says idle: nothing open at aaaaaaa"); len(evs) != 1 {
				t.Errorf("fix.dropped %+v, want the verdict's words", r.events(0, "fix.dropped"))
			}
			if evs := r.events(0, "alert"); len(evs) != 0 {
				t.Errorf("alerts %+v: autofix's drop is said to nobody", evs)
			}
		})
	}
}

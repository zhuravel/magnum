package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// busyDue leaves #2 reviewed at b1 with a live agent that never stops
// working (the shell loop of a cut round), pushes b2 past the re-review
// interval and lets the push quiet period end, so #2's re-review is due and
// dispatch skips it at every tick. It returns the PR and the agent's
// session once the wait says so.
func (h *harness) busyDue() (store.PR, store.Session) {
	h.t.Helper()
	pr := h.reviewedPR(2, "b1")
	s := h.liveSessionOf(pr.ID, "claude-simplify")
	if err := h.st.UpdateSession(h.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("agent_status", string(herdr.StatusWorking)) }); err != nil {
		h.t.Fatal(err)
	}
	pollPR(h, 40*time.Minute, 2, "b2")
	h.advance(6 * time.Minute)
	h.tick()
	if w := waitOf(h.t, h, 2); w.Reason != WaitOther || w.Detail != "an agent of the PR is working or blocked" {
		h.t.Fatalf("wait = %+v, want the busy agent's gate", w)
	}
	return h.wantState(2, store.PRRereviewPending), s
}

// overdueOf is PR n's stall (KVPROverdue); ok is false without one.
func overdueOf(h *harness, n int) (Overdue, bool) {
	h.t.Helper()
	v, ok := kvValue(h, KVPROverdue(h.pr(n).ID))
	if !ok {
		return Overdue{}, false
	}
	o, parsed := ParseOverdue(v)
	if !parsed {
		h.t.Fatalf("stall of #%d does not read: %q", n, v)
	}
	return o, true
}

// overdueRecords counts the round_overdue records of the alert spool in dir
// that name PR n, and the count of the last one.
func overdueRecords(t *testing.T, dir string, n int) (count int, hours int) {
	t.Helper()
	recs, _ := spooled(t, dir)
	for _, r := range recs {
		if r.Kind == "round_overdue" && r.PR != nil && *r.PR == n {
			count++
			if r.Count != nil {
				hours = *r.Count
			}
		}
	}
	return count, hours
}

// The 40-hour stall of 2026-12-13 replayed: #2's re-review is due, and an
// agent of the PR that never stops working holds it at every tick. Two
// hours after it came due the alarm goes off once: one urgent toast and one
// pr.round_overdue event that name the round, how long and the board's
// reason, and one round_overdue record of the alert spool; hours more of
// the same stall say nothing again. When the agent stops, the round starts,
// the stall is gone and a pr.round_overdue_ended event says so.
func TestARoundDueButHeldByABusyAgentAlarmsOnceAfterTwoHoursAndEndsWhenTheRoundStarts(t *testing.T) {
	h, dir := newSpoolHarness(t, noEveryReview)
	pr, s := h.busyDue()
	repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	due := h.clock.Now()
	o, ok := overdueOf(h, 2)
	if !ok || !o.Since.Equal(due) || o.Kind != "re-review" || o.Why != "an agent of the PR is working or blocked" || !o.Alerted.IsZero() {
		t.Fatalf("stall at its start = %+v (%v), want since the due tick, not alerted", o, ok)
	}
	for range 7 {
		h.advance(17 * time.Minute)
		h.tick()
	} // 2h less a minute
	if got := toastsWith(h, "overdue"); len(got) != 0 {
		t.Fatalf("toasted before two hours: %q", got)
	}
	if n := len(h.events("pr.round_overdue")); n != 0 {
		t.Fatalf("%d pr.round_overdue events before two hours", n)
	}
	h.advance(time.Minute)
	h.tick() // two hours
	want := "re-review due 2h ago and not started: an agent of the PR is working or blocked"
	got := toastsWith(h, "overdue")
	if len(got) != 1 || !strings.HasPrefix(got[0], "Magnum: "+repo.Name+"#2: re-review overdue | "+want) {
		t.Fatalf("toasts = %q, want one alarm saying %q", h.nh.shown(), want)
	}
	if evs := h.events("pr.round_overdue"); len(evs) != 1 || evs[0].Level != "warn" || evs[0].Message != want {
		t.Fatalf("pr.round_overdue events = %+v", evs)
	}
	if n, hours := overdueRecords(t, dir, 2); n != 1 || hours != 2 {
		t.Fatalf("round_overdue records = %d (count %d), want one of 2 hours", n, hours)
	}
	if got := spooledPRs(t, dir); len(got) != 1 || got[0].Kind != "round_overdue" || got[0].PR != 2 || got[0].URL != pr.URL ||
		got[0].Why != "Re-review due 2h ago and not started: an agent of the PR is working or blocked." {
		t.Fatalf("the PR's text %+v", got)
	}
	if o, _ := overdueOf(h, 2); !o.Since.Equal(due) || !o.Alerted.Equal(h.clock.Now()) {
		t.Fatalf("stall after the alarm = %+v", o)
	}
	for range 6 {
		h.advance(time.Hour)
		h.tick()
	}
	h.flush()
	if n := len(toastsWith(h, "overdue")); n != 1 {
		t.Fatalf("the alarm toasted %d times", n)
	}
	if n := len(h.events("pr.round_overdue")); n != 1 {
		t.Fatalf("%d pr.round_overdue events for one stall", n)
	}
	if n, _ := overdueRecords(t, dir, 2); n != 1 {
		t.Fatalf("%d round_overdue records for one stall", n)
	}

	if err := h.st.UpdateSession(h.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("agent_status", string(herdr.StatusIdle)) }); err != nil {
		t.Fatal(err)
	}
	before := len(h.rd.all())
	h.tick()
	if len(h.rd.all()) == before {
		t.Fatalf("no round started once the agent stopped (%+v)", waitOf(t, h, 2))
	}
	h.wantState(2, store.PRReviewed)
	h.advance(30 * time.Second)
	h.tick() // the tick after the round's start ends the stall
	if _, ok := overdueOf(h, 2); ok {
		t.Fatal("the stall outlived the round's start")
	}
	if evs := h.events("pr.round_overdue_ended"); len(evs) != 1 || !strings.Contains(evs[0].Message, "its round started") {
		t.Fatalf("pr.round_overdue_ended events = %+v", evs)
	}
}

// The stall's time inside [daemon] quiet_hours does not count: a re-review
// due at 10:51 and held through quiet hours 11:00-15:00 has counted 9
// minutes at 15:00 and goes off at 16:51, saying it came due 6h ago.
func TestTheRoundAlarmDoesNotCountQuietHours(t *testing.T) {
	h := newHarness(t, noEveryReview)
	h.cfg.Daemon.QuietHours = "11:00-15:00"
	h.busyDue()
	due := h.clock.Now()
	if got := due.Local().Format("15:04"); got != "10:51" {
		t.Fatalf("the round came due at %s; the test expects 10:51", got)
	}
	last := time.Date(due.Year(), due.Month(), due.Day(), 16, 50, 0, 0, time.Local)
	for h.clock.Now().Before(last) {
		h.advance(min(10*time.Minute, last.Sub(h.clock.Now())))
		h.tick()
	}
	if got := toastsWith(h, "overdue"); len(got) != 0 {
		t.Fatalf("toasted at %s, with less than two hours outside quiet hours: %q", h.clock.Now().Local().Format("15:04"), got)
	}
	h.advance(time.Minute) // 16:51: 9 minutes before quiet hours and 1h51m after
	h.tick()
	got := toastsWith(h, "overdue")
	if len(got) != 1 || !strings.Contains(got[0], "re-review due 6h ago and not started: an agent of the PR is working or blocked") {
		t.Fatalf("toasts = %q, want the alarm", h.nh.shown())
	}
}

// The second stall of 2026-12-12 replayed: every setup of #2's re-review
// fails as busy, which retries after a minute and charges no attempt, so
// the PR never needs attention. The first tick that sees it wait for the
// retry starts its stall, which lasts through every try (a setup in flight
// keeps it, and no round records a start), and goes off after two hours
// with the retry's cause.
func TestARoundWhoseSetupFailsUnchargedAtEveryTryAlarmsAfterTwoHours(t *testing.T) {
	h := newHarness(t, noEveryReview)
	pushedAfter(t, h, 40*time.Minute)
	h.ag.ensureErr = fmt.Errorf("start claude-review: %w", agents.ErrBusy)
	h.advance(6 * time.Minute)
	h.tick()
	for range 250 { // every poll_interval: a tick that sees the retry's minute starts the stall
		h.advance(30 * time.Second)
		h.tick()
	}
	pr := h.wantState(2, store.PRRereviewPending)
	if pr.Attempts >= maxAttempts {
		t.Fatalf("the busy setups were charged: attempts %d", pr.Attempts)
	}
	got := toastsWith(h, "overdue")
	if len(got) != 1 || !strings.Contains(got[0], "re-review due 2h ago and not started: a retry (attempt ") ||
		!strings.Contains(got[0], "agent busy") {
		t.Fatalf("toasts = %q, want one alarm naming the retry", h.nh.shown())
	}
}

// stalledRetry leaves #2's re-review due with a setup that fails as busy at
// every try, its stall begun, and returns the stall.
func (h *harness) stalledRetry() Overdue {
	h.t.Helper()
	pushedAfter(h.t, h, 40*time.Minute)
	h.ag.ensureErr = fmt.Errorf("start claude-review: %w", agents.ErrBusy)
	h.advance(6 * time.Minute)
	h.tick() // the first setup fails: a retry in a minute
	h.advance(30 * time.Second)
	h.tick() // the PR waits for its retry
	o, ok := overdueOf(h, 2)
	if !ok {
		h.t.Fatalf("no stall at the tick that saw the retry's wait (%+v)", waitOf(h.t, h, 2))
	}
	return o
}

// A setup runs beside the tick that dispatched it, so it can fail after the
// tick listed the waiting PRs (its PR claiming, so not among them) and
// before noteOverdue reads the PR, which waits again by then: the PR still
// waits, so its stall goes on. It ended, and the alarm's two hours started
// again (a gate of 2026-12-24 failed on it).
func TestAStallGoesOnWhenASetupFailsWhileTheTickNotesItsWaits(t *testing.T) {
	h := newHarness(t, noEveryReview)
	before := h.stalledRetry()
	h.advance(time.Minute) // the retry is due
	h.ag.ensureGate = make(chan struct{})
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.wantState(2, store.PRClaiming)
	waits, err := h.st.ListPRs(h.ctx, store.PRFilter{States: waitingStates})
	if err != nil || slices.ContainsFunc(waits, func(pr store.PR) bool { return pr.Number == 2 }) {
		t.Fatalf("the waiting PRs %+v, %v; want them without the claiming #2", waits, err)
	}
	close(h.ag.ensureGate) // the setup fails after that list
	h.settle()
	h.ag.ensureGate = nil
	h.wantState(2, store.PRRereviewPending)
	h.e.noteOverdue(h.ctx, nil, h.clock.Now())
	if o, ok := overdueOf(h, 2); !ok || !o.Since.Equal(before.Since) {
		t.Fatalf("stall = %+v (kept: %v), want it since %s", o, ok, before.Since)
	}
	h.advance(30 * time.Second)
	h.tick()
	if o, ok := overdueOf(h, 2); !ok || !o.Since.Equal(before.Since) {
		t.Fatalf("stall at the next tick = %+v (kept: %v), want it since %s", o, ok, before.Since)
	}
}

// A PR that waits again after its round started and ended while the tick
// noted its waits has a new wait: the stall before that round ends.
func TestAStallEndsWhenItsRoundStartedAndThePRWaitsAgain(t *testing.T) {
	h := newHarness(t, noEveryReview)
	before := h.stalledRetry()
	pr := h.wantState(2, store.PRRereviewPending)
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("last_round_started_at", before.Since.Add(time.Second)) }); err != nil {
		t.Fatal(err)
	}
	h.e.noteOverdue(h.ctx, nil, h.clock.Now())
	if o, ok := overdueOf(h, 2); ok {
		t.Fatalf("stall = %+v, want it ended by its round's start", o)
	}
}

// The stall lives in the registry, so a daemon restart does not start its
// clock again: an hour before and an hour after the restart set it off.
func TestTheRoundAlarmKeepsItsStallAcrossADaemonRestart(t *testing.T) {
	h := newHarness(t, noEveryReview)
	h.busyDue()
	h.advance(time.Hour)
	h.tick()
	h.e = New(h.d)
	h.startup()
	h.advance(59 * time.Minute)
	h.tick()
	if got := toastsWith(h, "overdue"); len(got) != 0 {
		t.Fatalf("toasted before two hours: %q", got)
	}
	h.advance(time.Minute)
	h.tick()
	if got := toastsWith(h, "overdue"); len(got) != 1 {
		t.Fatalf("toasts = %q, want the alarm two hours after the round came due", h.nh.shown())
	}
}

// A mute is the operator's: it ends the stall, so its clock starts again
// when the PR is unmuted and the agent still holds it.
func TestAMuteEndsTheStallAndItsClockStartsAgainAfterTheUnmute(t *testing.T) {
	h := newHarness(t, noEveryReview)
	pr, _ := h.busyDue()
	h.advance(90 * time.Minute)
	h.tick()
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("muted", true) }); err != nil {
		t.Fatal(err)
	}
	h.advance(time.Minute)
	h.tick()
	if _, ok := overdueOf(h, 2); ok {
		t.Fatal("a mute kept the stall")
	}
	h.advance(3 * time.Hour)
	h.tick()
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("muted", false) }); err != nil {
		t.Fatal(err)
	}
	h.advance(time.Minute)
	h.tick()
	unmuted := h.clock.Now()
	h.advance(119 * time.Minute)
	h.tick()
	if got := toastsWith(h, "overdue"); len(got) != 0 {
		t.Fatalf("toasted %s after the unmute: %q", h.clock.Now().Sub(unmuted), got)
	}
	h.advance(time.Minute)
	h.tick()
	if got := toastsWith(h, "overdue"); len(got) != 1 {
		t.Fatalf("toasts = %q, want the alarm two hours after the unmute", h.nh.shown())
	}
}

// round_overdue_after = 0 turns the alarm off: no stall is kept, and one
// kept before ends.
func TestRoundOverdueAfterZeroKeepsNoStall(t *testing.T) {
	h := newHarness(t, noEveryReview)
	h.busyDue()
	if _, ok := overdueOf(h, 2); !ok {
		t.Fatal("no stall with the alarm on")
	}
	h.cfg.Daemon.RoundOverdueAfter.Duration = 0
	for range 4 {
		h.advance(time.Hour)
		h.tick()
	}
	if _, ok := overdueOf(h, 2); ok {
		t.Fatal("a stall kept with the alarm off")
	}
	if got := toastsWith(h, "overdue"); len(got) != 0 {
		t.Fatalf("toasted with the alarm off: %q", got)
	}
}

// Which waits the alarm counts: every gate that holds a due round, unless
// it is the operator's own hold, a timing rule, or a wait that is expected
// or has an alert of its own; review capacity, the pool's free slots and
// quiet hours neither start a stall nor end one.
func TestTheRoundAlarmCountsOnlyTheWaitsThatAreNeitherTheOperatorsNorExpected(t *testing.T) {
	h := newHarness(t)
	pr := pushedAfter(t, h, 40*time.Minute)
	repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	now := h.clock.Now().Add(time.Hour)
	later := now.Add(10 * time.Minute)
	for _, tc := range []struct {
		name  string
		wait  Wait
		setup func(pr *store.PR) func()
		want  overdueClass
	}{
		{"the busy agent's gate", Wait{Reason: WaitOther, Detail: "an agent of the PR is working or blocked"}, nil, overdueCounts},
		{"details not read yet", Wait{Reason: WaitOther, Detail: "waiting for the PR's details from GitHub"}, nil, overdueCounts},
		{"nothing holds it", Wait{Reason: WaitNext}, nil, overdueCounts},
		{"a judge check of red CI", Wait{Reason: WaitCIRed}, nil, overdueCounts},
		{"a retry", Wait{Reason: WaitRetry, Until: later}, nil, overdueCounts},
		{"a request past its debounce", Wait{Reason: WaitRequested}, nil, overdueCounts},
		{"a broken slot", Wait{Reason: WaitSlot, Detail: "slot review1 is broken"}, nil, overdueCounts},
		{"a slot a guard holds", Wait{Reason: WaitSlot, Detail: "slot review1 is held: head_drift (magnum unpin \"review1\")"}, nil, overdueCounts},
		{"no free slot", Wait{Reason: WaitSlot, Detail: gateNoFreeSlot + "owner/repo pool"}, nil, overdueKeeps},
		{"review capacity", Wait{Reason: WaitCapacity}, nil, overdueKeeps},
		{"quiet hours", Wait{Reason: WaitQuietHours, Until: later}, nil, overdueKeeps},
		{"an older daemon's pin", Wait{Reason: WaitSlot, Detail: "slot review1 is pinned (magnum unpin)"}, nil, overdueEnds},
		{"a request's debounce", Wait{Reason: WaitRequested, Until: later}, nil, overdueEnds},
		{"you type in its panes", Wait{Reason: WaitOther, Detail: "human active in the PR's panes"}, func(pr *store.PR) func() {
			pr.HumanActiveAt = new(now.Add(-time.Minute))
			return func() { pr.HumanActiveAt = nil }
		}, overdueEnds},
		{"a paused watch", Wait{Reason: WaitOther, Detail: "watch owner paused: by you"}, func(*store.PR) func() {
			if err := h.st.SetKV(h.ctx, store.KVWatchPaused(repo.WatchOwner), "by you"); err != nil {
				t.Fatal(err)
			}
			return func() { _ = h.st.DeleteKV(h.ctx, store.KVWatchPaused(repo.WatchOwner)) }
		}, overdueEnds},
		{"a codex flag", Wait{Reason: WaitOther, Detail: "the factory's links cannot be read"}, func(pr *store.PR) func() {
			if err := h.st.SetKV(h.ctx, store.KVPRCodexFlag(pr.ID), `{"by":"you"}`); err != nil {
				t.Fatal(err)
			}
			return func() { _ = h.st.DeleteKV(h.ctx, store.KVPRCodexFlag(pr.ID)) }
		}, overdueEnds},
		{"an unwatched repository", Wait{Reason: WaitOther, Detail: "repository owner/repo is no longer watched (no [[watch]] covers it)"},
			func(*store.PR) func() {
				watches := h.cfg.Watches
				h.cfg.Watches = nil
				return func() { h.cfg.Watches = watches }
			}, overdueEnds},
		{"not eligible yet", Wait{Reason: WaitNext}, func(pr *store.PR) func() {
			pr.NextEligibleAt = new(later)
			return func() { pr.NextEligibleAt = nil }
		}, overdueEnds},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pr
			p.NextEligibleAt, p.HumanActiveAt = nil, nil
			if tc.setup != nil {
				defer tc.setup(&p)()
			}
			if got := h.e.overdueClass(h.ctx, p, tc.wait, now); got != tc.want {
				t.Fatalf("class = %d, want %d", got, tc.want)
			}
		})
	}
	for _, reason := range []string{WaitQuiet, WaitBurst, WaitInterval, WaitDraftInterval, WaitOwnInterval, WaitSnoozed, WaitCap,
		WaitDelta, WaitReplies, WaitReplyInterval, WaitMuted, WaitPaused, WaitDraining, WaitInfra, WaitHerdr, WaitKind, WaitBudget,
		WaitGitHub, WaitIdentity, WaitService, WaitMemory, WaitPinned, WaitFixing, WaitWhiteboard, WaitPanes} {
		p := pr
		p.NextEligibleAt = nil
		if got := h.e.overdueClass(h.ctx, p, Wait{Reason: reason, Until: later}, now); got != overdueEnds {
			t.Errorf("%s: class = %d, want the stall to end", reason, got)
		}
	}
}

// The alarm's sentence names the round, how long ago it came due and what
// holds it, as the board says it.
func TestTheRoundAlarmSaysTheRoundHowLongAndTheBoardsReason(t *testing.T) {
	storetest.Parallel(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		wait  Wait
		since time.Duration
		want  string
	}{
		{Wait{Reason: WaitOther, Rereview: true, Detail: "an agent of the PR is working or blocked"}, 40 * time.Hour,
			"re-review due 40h ago and not started: an agent of the PR is working or blocked"},
		{Wait{Reason: WaitNext, Forced: true}, 3 * time.Hour, "forced review due 3h ago and not started: nothing holds it, yet no dispatch started it"},
		{Wait{Reason: WaitRetry, Rereview: true, DeltaCheck: true, Detail: "a retry (attempt 2) after: agents: agent busy"}, 2*time.Hour + 30*time.Minute,
			"delta check due 2h ago and not started: a retry (attempt 2) after: agents: agent busy"},
		{Wait{Reason: WaitSlot, Detail: "slot review1 is broken"}, 50 * time.Hour, "review due 2d ago and not started: slot review1 is broken"},
	} {
		o := Overdue{Since: now.Add(-tc.since), Kind: overdueKind(tc.wait), Why: overdueWhy(tc.wait)}
		if got := o.Sentence(now); got != tc.want {
			t.Errorf("sentence = %q, want %q", got, tc.want)
		}
	}
}

// The page's words of a stall never hold a command's output: a retry's
// error, a slot's hold and what a gate quotes after ": " stay out.
func TestThePageOfAnOverdueRoundQuotesNoError(t *testing.T) {
	now := time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		w    Wait
		want string
	}{
		{Wait{Reason: WaitRetry, Detail: "a retry (attempt 2) after: exit status 1: secret"}, "its last try failed"},
		{Wait{Reason: WaitSlot, Detail: "slot a is broken: exit status 1: secret"}, "its review slot cannot be used now"},
		{Wait{Reason: WaitOther, Detail: "waits for git's check of the base merge: secret"}, "waits for git's check of the base merge"},
		{Wait{Reason: WaitNext}, "nothing holds it, yet no dispatch started it"},
	} {
		o := Overdue{Since: now.Add(-2 * time.Hour), Kind: "re-review", Why: overdueWhy(tc.w)}
		if got, want := overduePageWhy(o, tc.w, now), "Re-review due 2h ago and not started: "+tc.want+"."; got != want {
			t.Errorf("%s: %q, want %q", tc.w.Reason, got, want)
		}
	}
}

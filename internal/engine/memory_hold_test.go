package engine

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// memoryHeld is the memory hold the registry holds, if one.
func memoryHeld(h *harness) (MemoryHold, bool) {
	h.t.Helper()
	m, ok, err := readKVJSON[MemoryHold](h.ctx, h.e, KVMemoryHold, "memory hold")
	if err != nil {
		h.t.Fatal(err)
	}
	return m, ok
}

// memorySampler is a sample a minute after the last at level ("2\n"),
// with the swap of 2026-10-19 (49.1 of 50.0 GB used), recorded.
func memorySampler(h *harness, s *fakeSysctl) func(level string) {
	return func(level string) {
		h.t.Helper()
		s.prints(level, slowSwap)
		h.advance(time.Minute)
		memoryCheck(h)
	}
}

// holdBodies are the bodies of the memory hold's toasts.
func holdBodies(h *harness) []string {
	var out []string
	for _, toast := range h.nh.all() {
		if title, body, ok := strings.Cut(toast, " | "); ok && title == memoryHoldTitle {
			out = append(out, body)
		}
	}
	return out
}

// The 2026-12-12 case: the pressure stayed at warn for 86 minutes and
// nothing held new work. Ten minutes at warn hold new automatic rounds (a
// new PR past its quiet period waits, and says it waits for the memory),
// while a review request and `magnum review` still run; two normal samples
// in a row resume them, with the swap still 98% used, which is no gate.
// memory_hold_rounds 0 holds every automatic round at warn too, as the
// hold did before it.
func TestLastingMemoryPressureHoldsNewAutomaticRounds(t *testing.T) {
	s := newFakeSysctl()
	h := newHarness(t, s.install, func(h *harness) { h.cfg.Daemon.MemoryHoldRounds = 0 })
	sample := memorySampler(h, s)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick() // the first sync: #1 is the baseline

	for range 10 {
		sample("2\n") // warn from the first, 9 minutes after it at the tenth
	}
	if _, ok := memoryHeld(h); ok {
		t.Fatal("held after 9 minutes at warn")
	}
	sample("2\n")
	hold, ok := memoryHeld(h)
	if !ok || hold.Pressure != "warn" || hold.Since.Sub(hold.HighSince) != 10*time.Minute {
		t.Fatalf("hold after 10 minutes at warn = %+v (%v)", hold, ok)
	}
	if evs := h.events(EventMemoryHold); len(evs) != 1 || evs[0].Level != "warn" ||
		!strings.Contains(evs[0].Message, "new automatic review rounds held") {
		t.Fatalf("hold events = %+v", evs)
	}

	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"}, prSpec{n: 3, head: "c1"})
	h.tick()
	h.advance(10 * time.Minute) // past the quiet period: only the hold holds #2 and #3
	h.tick()
	reqWantRounds(t, h, 0)
	h.wantState(2, store.PRQueued)
	if w := waitOf(t, h, 2); w.Reason != WaitMemory || w.Short(h.clock.Now()) != "review · memory pressure" || !w.overridable() {
		t.Fatalf("PR #2 wait = %+v, want the memory hold", w)
	}

	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"},
		prSpec{n: 3, head: "c1", requests: []github.ReviewRequestEvent{reqAsk(h, "alice", askedPoll)}})
	h.tick()
	h.advance(time.Minute) // the request debounce
	h.tick()
	h.wantState(3, store.PRReviewed)
	h.advance(31 * time.Minute) // past min_warm: #3's slot is free for the next round
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 1}})
	h.tick() // evicts #3 from the pool's one slot
	h.tick() // the freed slot goes to #1, never to #2, which the hold holds
	h.wantState(1, store.PRReviewed)
	h.wantState(2, store.PRQueued)

	sample("1\n")
	if _, ok := memoryHeld(h); !ok {
		t.Fatal("one normal sample ended the hold")
	}
	sample("1\n")
	if _, ok := memoryHeld(h); ok {
		t.Fatal("still held after two normal samples")
	}
	if evs := h.events(EventMemoryHold); len(evs) != 2 || evs[1].Level != "info" ||
		!strings.Contains(evs[1].Message, "new automatic review rounds resume: 2 normal samples in a row") {
		t.Fatalf("hold events = %+v", evs)
	}
	h.advance(31 * time.Minute) // #1's slot is free for the next round
	h.tick()
	h.tick()
	h.wantState(2, store.PRReviewed)
}

// The hold's start sends one notice, a toast and the hold's record, that
// names the five process groups holding the most memory, the largest
// first, each with the pane it runs under or the round whose scratch
// folder it runs in, when magnum knows it; the hold's later samples send
// none, and a new hold sends its own.
func TestTheMemoryHoldsNoticeNamesTheLargestGroupsOnce(t *testing.T) {
	s := newFakeSysctl()
	f := newFakeProcs(t)
	h := newHarness(t, s.install, f.install, func(h *harness) { h.cfg.Daemon.StraySweep = false })
	sample := memorySampler(h, s)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()

	pane := "p-claude"
	if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: h.pr(1).ID, Role: "claude-review", State: store.SessionLive, HerdrPaneID: &pane}); err != nil {
		t.Fatal(err)
	}
	f.shells[pane] = 500
	f.add("", proc(500, 400, 500, "zsh", 0.01), proc(501, 500, 501, "claude", 0.8), proc(510, 501, 510, "vitest", 6.5), proc(511, 510, 510, "vitest", 6.5))
	folder := f.dir(t, "HHHH8888", true)
	scratchSession(h, "codex-review", store.SessionClosed, folder, store.RunEnded, h.clock.Now())
	f.add(f.dir(t, "HHHH8888", false, "own-head"), proc(600, 1, 600, "node", 4), proc(601, 1, 600, "node", 4), proc(602, 1, 600, "node", 4))
	f.add("/Users/alice", proc(700, 1, 700, "Safari", 3))
	f.add("", proc(710, 1, 710, "WindowServer", 2), proc(720, 1, 720, "Slack", 1.5), proc(730, 1, 730, "Notes", 0.5))
	zombie := proc(740, 1, 740, "node", 9)
	zombie.Zombie = true
	f.add("", zombie)

	for range 11 {
		sample("2\n")
	}
	h.e.health(h.ctx) // the check after the largest groups were read sends the notice
	h.settle()
	want := []string{
		"vitest ×2 13.0 GB (pgid 510, talkable/talkable#1 claude-review)",
		"node ×3 12.0 GB (pgid 600, talkable/talkable#1 codex-review)",
		"Safari 3.0 GB (pgid 700)",
		"WindowServer 2.0 GB (pgid 710)",
		"Slack 1.5 GB (pgid 720)",
	}
	bodies := holdBodies(h)
	// The words of what still runs at warn, when idle agents park and the
	// swap come first, so the toast's 400 characters cut the third group; the
	// record keeps them all.
	if len(bodies) != 1 || !strings.Contains(bodies[0], "Idle agents park after 2m. Memory now: swap 49.1 of 50.0 GB used. Largest: "+strings.Join(want[:2], ", ")+", ") ||
		!strings.HasPrefix(bodies[0], "Pressure warn or critical for 10m (since 10:01): new automatic reviews run 1 at a time at warn, none at critical, "+
			"until 2 normal samples in a row; requested ones and `magnum review` run.") {
		t.Fatalf("hold toasts = %q\nwant one naming %q", bodies, want)
	}
	if hold, ok := memoryHeld(h); !ok || !slices.Equal(hold.Largest, want) {
		t.Fatalf("recorded hold = %+v (%v), want its largest groups", hold, ok)
	}
	if got := f.asked(); len(got) != 1 || !slices.Equal(got[0], []int{600, 601, 602, 700, 710, 720}) {
		t.Fatalf("lsof was asked about %v, want the members of the groups no pane shell maps", got)
	}

	for range 3 {
		sample("2\n")
	}
	if n := len(holdBodies(h)); n != 1 {
		t.Fatalf("%d hold toasts while one hold lasts, want 1", n)
	}

	sample("1\n")
	sample("1\n")
	for range 11 {
		sample("2\n")
	}
	h.e.health(h.ctx)
	h.settle()
	if n := len(holdBodies(h)); n != 2 {
		t.Fatalf("%d hold toasts after a second hold, want 2", n)
	}
}

// The 2026-12-16 case: the pressure sat at warn for more than four hours on
// the operator's own apps, macOS kept the swap near full, and the hold held
// 24 PRs while magnum ran no agent at all, which relieved nothing. At warn
// the hold now starts an automatic round while fewer than
// memory_hold_rounds (default 1) review rounds run: one dispatch pass
// starts one of three waiting PRs although three slots are free, the others
// say they wait for the memory and what still runs, and nothing else starts
// while that round runs. `magnum review` still starts one past it. At
// critical nothing automatic starts, even with no round running, and back
// at warn the waiting PR starts.
func TestAtWarnTheMemoryHoldStillRunsOneAutomaticRoundAtATime(t *testing.T) {
	s := newFakeSysctl()
	h := newHarness(t, s.install, func(h *harness) { h.cfg.Pools[0].Max = 3 })
	pool := h.cfg.Pools[0]
	for n := 2; n <= 3; n++ {
		if _, err := h.st.CreateSlot(h.ctx, store.Slot{Name: pool.Slot(n), RepoFullName: pool.Repo, Kind: store.SlotKindPool,
			Path: pool.Path(n), MainClone: pool.MainClone, State: store.SlotFree}); err != nil {
			t.Fatal(err)
		}
	}
	sample := memorySampler(h, s)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick() // the first sync: #1 is the baseline
	for range 11 {
		sample("2\n")
	}
	if hold, ok := memoryHeld(h); !ok || hold.Rounds != 1 {
		t.Fatalf("hold after 10 minutes at warn = %+v (%v), want one that lets 1 round run at warn", hold, ok)
	}
	if evs := h.events(EventMemoryHold); len(evs) != 1 || !strings.Contains(evs[0].Message, "at warn 1 automatic round still runs at a time, at critical none") {
		t.Fatalf("hold events = %+v, want the start to say what still runs", evs)
	}

	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"}, prSpec{n: 3, head: "c1"}, prSpec{n: 4, head: "d1"})
	h.tick()
	h.advance(10 * time.Minute) // past the quiet period: only the hold holds #2, #3 and #4
	gate := make(chan struct{})
	h.rd.gate = gate
	released := false
	defer func() {
		if !released {
			close(gate)
			h.settle()
		}
	}()
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	if n := h.e.reviewRounds(); n != 1 {
		t.Fatalf("one dispatch pass at warn started %d rounds, want 1", n)
	}
	h.awaitRound(0)
	first := h.rd.all()[0].PR.Number
	var waiting []int
	for _, n := range []int{2, 3, 4} {
		if n != first {
			waiting = append(waiting, n)
		}
	}
	for _, n := range waiting {
		if w := waitOf(t, h, n); w.Reason != WaitMemory || !strings.Contains(w.Detail, "; at warn 1 automatic round still runs at a time, at critical none; ") {
			t.Fatalf("PR #%d wait = %+v, want the memory hold and what still runs", n, w)
		}
	}

	h.advance(time.Minute)
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	if n := h.e.reviewRounds(); n != 1 {
		t.Fatalf("%d rounds while one runs at warn, want 1", n)
	}
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: waiting[0]}})
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	if n := h.e.reviewRounds(); n != 2 {
		t.Fatalf("%d rounds after `magnum review` of #%d, want 2: the hold never holds a forced round", n, waiting[0])
	}
	h.awaitRound(1)
	close(gate)
	released = true
	h.settle()
	h.rd.gate = nil
	h.wantState(first, store.PRReviewed)
	h.wantState(waiting[0], store.PRReviewed)

	last := waiting[1]
	sample("4\n")
	sample("4\n") // critical counts once two samples in a row read it
	h.tick()
	reqWantRounds(t, h, 2)
	h.wantState(last, store.PRQueued)
	if w := waitOf(t, h, last); w.Reason != WaitMemory {
		t.Fatalf("PR #%d wait at critical = %+v, want the memory hold", last, w)
	}

	sample("2\n")
	sample("2\n")
	h.tick()
	h.wantState(last, store.PRReviewed)
	reqWantRounds(t, h, 3)
}

// The 2026-12-23 case: the daemon was restarted while the memory hold held,
// its first tick started 5 automatic rounds before any sample, and the hold
// came back only memory_hold_after later. The recorded hold now goes on from
// the first tick, with its own times and no second toast, while a requested
// and a forced round still start; a first sample at warn keeps it, and two
// normal samples in a row end it.
func TestAMemoryHoldGoesOnAcrossADaemonRestart(t *testing.T) {
	s := newFakeSysctl()
	h := newHarness(t, s.install, func(h *harness) { h.cfg.Daemon.MemoryHoldRounds = 0 })
	sample := memorySampler(h, s)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick() // the first sync: #1 is the baseline
	for range 11 {
		sample("2\n")
	}
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"}, prSpec{n: 3, head: "c1"})
	h.tick()
	h.advance(10 * time.Minute) // past the quiet period: only the hold holds #2 and #3
	h.tick()
	reqWantRounds(t, h, 0)
	before, ok := memoryHeld(h)
	if !ok {
		t.Fatal("not held before the restart")
	}
	toasts := len(holdBodies(h))

	restartDaemon(h)
	if h.e.mem.level != MemoryUnknown {
		t.Fatalf("level %d before the first sample", h.e.mem.level)
	}
	h.tick()
	reqWantRounds(t, h, 0)
	h.wantState(2, store.PRQueued)
	if w := waitOf(t, h, 2); w.Reason != WaitMemory {
		t.Fatalf("PR #2 wait at the first tick = %+v, want the memory hold", w)
	}
	evs := h.events(EventMemoryHold)
	if len(evs) != 2 || evs[1].Level != "info" || !strings.Contains(evs[1].Message, "the memory hold of the daemon that stopped goes on: ") {
		t.Fatalf("hold events after the restart = %+v, want one that says the hold goes on", evs)
	}

	sample("2\n")
	after, ok := memoryHeld(h)
	if !ok || !after.Since.Equal(before.Since) || !after.HighSince.Equal(before.HighSince) || !h.e.mem.hold.highSince.Equal(before.HighSince) {
		t.Fatalf("hold after a first sample at warn = %+v (%v), want the times of %+v", after, ok, before)
	}

	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"},
		prSpec{n: 3, head: "c1", requests: []github.ReviewRequestEvent{reqAsk(h, "alice", askedPoll)}})
	h.tick()
	h.advance(time.Minute) // the request debounce
	h.tick()
	h.wantState(3, store.PRReviewed)
	h.advance(31 * time.Minute) // past min_warm: #3's slot is free for the next round
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 1}})
	h.tick()
	h.tick()
	h.wantState(1, store.PRReviewed)
	h.wantState(2, store.PRQueued)
	if n := len(holdBodies(h)); n != toasts {
		t.Fatalf("%d hold toasts, want the %d from before the restart", n, toasts)
	}

	sample("1\n")
	if _, ok := memoryHeld(h); !ok {
		t.Fatal("one normal sample ended the hold")
	}
	sample("1\n")
	if _, ok := memoryHeld(h); ok {
		t.Fatal("still held after two normal samples")
	}
	h.advance(31 * time.Minute)
	h.tick()
	h.tick()
	h.wantState(2, store.PRReviewed)
}

// A daemon takes over only a hold it can read and may hold: with no record,
// with one that does not parse or has no times (deleted), and with memory_hold_after 0 (the
// hold ends at the start), the first tick starts the waiting round.
func TestADaemonStartsWithoutAMemoryHoldItCannotTakeOver(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name, record string
		after        time.Duration
		events       int
	}{
		{name: "no record", after: 10 * time.Minute},
		{name: "a record that does not parse", record: "{", after: 10 * time.Minute},
		{name: "a record without times", record: "{}", after: 10 * time.Minute},
		{name: "a null record", record: "null", after: 10 * time.Minute},
		{name: "memory_hold_after 0", record: `{"since":"2026-10-02T09:00:00Z","high_since":"2026-10-02T08:50:00Z","pressure":"warn"}`, events: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFakeSysctl()
			h := newHarness(t, s.install, func(h *harness) { h.cfg.Daemon.MemoryHoldAfter.Duration = tc.after })
			s.prints("2\n", slowSwap)
			h.open(prSpec{n: 1, head: "base1"})
			h.startup()
			h.tick()
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
			h.tick()
			h.advance(5 * time.Minute) // past the quiet period
			if tc.record != "" {
				if err := h.st.SetKV(h.ctx, KVMemoryHold, tc.record); err != nil {
					t.Fatal(err)
				}
			}
			restartDaemon(h)
			if v, ok := kvValue(h, KVMemoryHold); ok {
				t.Fatalf("recorded hold after the start = %q, want none", v)
			}
			h.tick()
			h.wantState(2, store.PRReviewed)
			if evs := h.events(EventMemoryHold); len(evs) != tc.events {
				t.Fatalf("hold events = %+v, want %d", evs, tc.events)
			}
		})
	}
}

// What the hold's early park took before a restart stays in its count: the
// record keeps it, and the hold's end says it.
func TestAMemoryHoldTakenOverKeepsWhatItsEarlyParkTook(t *testing.T) {
	h, _, sample := holdOverIdleReviewers(t, "2\n")
	sample("2\n") // the hold starts
	h.tick()
	before, ok := memoryHeld(h)
	if !ok || before.ParkedAgents != 2 || before.ParkedPRs != 1 {
		t.Fatalf("hold before the restart = %+v (%v), want 2 agents of 1 PR parked", before, ok)
	}

	restartDaemon(h)
	h.e.noteMemoryParked(h.ctx, 0, 0, true) // a failed park writes the record again
	if hold, ok := memoryHeld(h); !ok || hold.ParkedAgents != 2 || hold.ParkedPRs != 1 || hold.ParkFailures != 1 {
		t.Fatalf("hold after the restart = %+v (%v), want its count and one failure", hold, ok)
	}
	sample("1\n")
	sample("1\n")
	evs := h.events(EventMemoryHold)
	if last := evs[len(evs)-1]; !strings.Contains(last.Message, "its early park: 2 agents of 1 PR parked, 1 park failed") {
		t.Fatalf("hold end = %+v, want what it parked before the restart too", last)
	}
}

// With memory_hold_rounds 1 (the default) a hold taken over starts no
// automatic round before the first sample, since nobody read that the level
// is warn; once the sample reads warn, the one round starts.
func TestAMemoryHoldTakenOverStartsNoRoundBeforeTheFirstSample(t *testing.T) {
	s := newFakeSysctl()
	h := newHarness(t, s.install)
	sample := memorySampler(h, s)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	for range 11 {
		sample("2\n")
	}
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
	h.tick()
	h.advance(10 * time.Minute) // past the quiet period
	restartDaemon(h)
	h.tick()
	reqWantRounds(t, h, 0)
	sample("2\n")
	h.tick()
	h.wantState(2, store.PRReviewed)
}

// heldAtWarn is a daemon whose memory hold is on, eleven samples at warn in,
// under the config mod sets.
func heldAtWarn(t *testing.T, mod func(*harness)) (*harness, func(level string)) {
	t.Helper()
	s := newFakeSysctl()
	h := newHarness(t, s.install, mod)
	sample := memorySampler(h, s)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick() // the first sync: #1 is the baseline
	for range 11 {
		sample("2\n")
	}
	if _, ok := memoryHeld(h); !ok {
		t.Fatal("not held after 10 minutes at warn")
	}
	return h, sample
}

// A restart is how a changed config is applied: a hold taken over lets the
// new memory_hold_rounds run at warn, parks after the new
// memory_hold_park_after, and its record, which `magnum status` shows, says
// both.
func TestAMemoryHoldTakenOverFollowsTheConfigOfTheNewDaemon(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name               string
		fromRounds, rounds int
		fromPark, park     time.Duration
		parkAfter          string
		state              string
	}{
		{name: "one round at warn, no early park", rounds: 1, fromPark: 2 * time.Minute, state: store.PRReviewed},
		{name: "no round at warn, an early park", fromRounds: 1, park: 3 * time.Minute, parkAfter: "3m", state: store.PRQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, sample := heldAtWarn(t, func(h *harness) {
				h.cfg.Daemon.MemoryHoldRounds, h.cfg.Daemon.MemoryHoldParkAfter.Duration = tc.fromRounds, tc.fromPark
			})
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
			h.tick()
			h.advance(10 * time.Minute) // past the quiet period
			h.cfg.Daemon.MemoryHoldRounds, h.cfg.Daemon.MemoryHoldParkAfter.Duration = tc.rounds, tc.park
			restartDaemon(h)
			if hold, ok := memoryHeld(h); !ok || hold.Rounds != tc.rounds || hold.ParkAfter != tc.parkAfter {
				t.Errorf("recorded hold after the restart = %+v (%v), want rounds %d and park_after %q", hold, ok, tc.rounds, tc.parkAfter)
			}
			sample("2\n")
			h.tick()
			h.wantState(2, tc.state)
		})
	}
}

// A daemon that cannot read the pressure level would keep a hold it took
// over for good, restart after restart: the hold ends once no sample comes
// any more (no sysctl) or none read a level within memory_hold_after of the
// start, and the next hold counts from its own first sample.
func TestAMemoryHoldTakenOverEndsWhenNoLevelCanBeRead(t *testing.T) {
	h, sample := heldAtWarn(t, func(*harness) {})
	start := h.clock.Now()
	restartDaemon(h)
	for range 10 {
		sample("garbage\n") // the tenth, 10 minutes after the start
		if h.clock.Now().Sub(start) < 10*time.Minute {
			if _, ok := memoryHeld(h); !ok {
				t.Fatal("the hold ended before memory_hold_after")
			}
		}
	}
	wantEnd := func(why string) {
		t.Helper()
		if hold, ok := memoryHeld(h); ok || h.e.mem.hold.on.Load() != nil {
			t.Fatalf("still held with no level read: %+v", hold)
		}
		evs := h.events(EventMemoryHold)
		if last := evs[len(evs)-1]; last.Level != "info" || !strings.Contains(last.Message, "new automatic review rounds resume: "+why) {
			t.Fatalf("last hold event = %+v, want the end for %q", last, why)
		}
	}
	wantEnd("no memory pressure level read for 10m since the daemon started")
	sample("2\n")
	if _, ok := memoryHeld(h); ok {
		t.Fatal("one sample at warn started a hold")
	}

	for range 10 {
		sample("2\n")
	}
	if _, ok := memoryHeld(h); !ok {
		t.Fatal("no second hold")
	}
	h.d.MemoryRunner = &execx.Fake{Rules: []execx.Rule{{Prefix: []string{sysctlPath}, Fn: func(c execx.Cmd) (execx.Result, error) {
		return execx.Result{Code: -1}, &execx.RunError{Cmd: c, Err: fs.ErrNotExist}
	}}}}
	restartDaemon(h)
	memoryCheck(h)
	wantEnd("this daemon cannot read the memory pressure")
}

// A hold that began in this daemon stays on through samples without a level,
// however long they last.
func TestAMemoryHoldOfThisDaemonStaysThroughUnknownSamples(t *testing.T) {
	h, sample := heldAtWarn(t, func(*harness) {})
	for range 15 {
		sample("garbage\n")
	}
	if _, ok := memoryHeld(h); !ok {
		t.Fatal("unknown samples ended the hold")
	}
}

// The heavy worker's count of a park (noteMemoryParked) reads the hold and
// writes its record under recMu: the hold's end waits for it, so the record
// is not written back after the end deleted it, for the next daemon to take
// over. The test is the worker, which holds recMu while the end begins.
func TestAMemoryHoldThatEndedIsNotRecordedAgainByAPark(t *testing.T) {
	h, _ := heldAtWarn(t, func(*harness) {})
	w := &h.e.mem.hold
	w.recMu.Lock()
	on := *w.on.Load()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		h.e.endMemoryHold(h.ctx, MemorySample{Pressure: "normal", SampledAt: h.clock.Now()}, "2 normal samples in a row")
	}()
	for range 20 { // an end that does not wait for recMu deletes the record meanwhile
		if _, ok := kvValue(h, KVMemoryHold); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.e.writeMemoryHold(h.ctx, on)
	w.recMu.Unlock()
	<-ended
	if hold, ok := memoryHeld(h); ok {
		t.Fatalf("the ended hold is recorded again: %+v", hold)
	}
}

// A registry read that fails says nothing of the hold's record: the start
// takes nothing over and leaves the record for the next one. The table's
// value is NULL here, which the read cannot scan and a delete would remove.
func TestAFailedReadOfTheMemoryHoldKeepsItsRecord(t *testing.T) {
	h := newHarness(t, newFakeSysctl().install)
	for _, q := range []string{
		"ALTER TABLE kv RENAME TO kv_strict",
		"CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)",
		"INSERT INTO kv SELECT * FROM kv_strict",
		"INSERT INTO kv (key, value) VALUES ('" + KVMemoryHold + "', NULL)",
	} {
		if _, err := h.st.DB().ExecContext(h.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	h.e.takeOverMemoryHold(h.ctx)
	var n int
	if err := h.st.DB().QueryRowContext(h.ctx, "SELECT count(*) FROM kv WHERE key = ?", KVMemoryHold).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d records after a failed read (%v), want it kept", n, err)
	}
	if h.e.mem.hold.on.Load() != nil {
		t.Fatal("a hold nobody could read is on")
	}
}

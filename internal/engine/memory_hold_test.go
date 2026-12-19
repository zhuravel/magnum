package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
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

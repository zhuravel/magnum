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
func TestLastingMemoryPressureHoldsNewAutomaticRounds(t *testing.T) {
	s := newFakeSysctl()
	h := newHarness(t, s.install)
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
	// The swap comes first, so the toast's 400 characters cut the fifth
	// group; the record keeps them all.
	if len(bodies) != 1 || !strings.Contains(bodies[0], "Memory now: swap 49.1 of 50.0 GB used. Largest: "+strings.Join(want[:4], ", ")+", ") ||
		!strings.HasPrefix(bodies[0], "Pressure warn or critical for 10m (since 10:01): new automatic reviews wait for 2 normal samples in a row; requested ones and `magnum review` run.") {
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

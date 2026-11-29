package engine

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/store"
)

// The rows of the NOT GO review of e07619ed: what `magnum open` names and
// opens on a flagged PR, the flag read again at the open's sessions, the
// in-flight stop's second check, the whiteboard writer's last check, the
// clear's refusals, and a hand flag over a link's.

// OpenRole names the role the daemon's open opens: on a flagged PR the
// flag's fallback judge in the judge's place (asked stays the judge, which
// the request names), the judge itself without a fallback (the daemon then
// refuses), and no parked session of the flag's kind stands in for a judge
// whose session is gone.
func TestOpenRoleNamesTheFallbackJudgeOnAFlaggedPR(t *testing.T) {
	h := newHarness(t)
	parked := []store.Session{{Role: "codex-judge", State: store.SessionParked}}
	flag := CodexFlag{Kind: config.KindCodex, By: "round 1", Fallback: "claude-judge"}
	if asked, opened := OpenRoles(h.cfg, "talkable/talkable", nil, &flag, parked); asked != "codex-judge" || opened != "claude-judge" {
		t.Fatalf("OpenRoles on a flagged PR = %s, %s, want codex-judge asked and claude-judge opened", asked, opened)
	}
	if got := OpenRole(h.cfg, "talkable/talkable", nil, &flag, parked); got != "claude-judge" {
		t.Fatalf("OpenRole on a flagged PR = %s, want claude-judge", got)
	}
	if !OpenWouldRestoreAs(parked, "codex-judge", "claude-judge", OpenRestorableFor(h.cfg, "talkable/talkable", &flag)) {
		t.Fatal("an open of a flagged PR whose judge is parked does not restore it")
	}
	if got := OpenRole(h.cfg, "talkable/talkable", nil, nil, parked); got != "codex-judge" {
		t.Fatalf("OpenRole with no flag = %s, want codex-judge", got)
	}
	bare := CodexFlag{Kind: config.KindCodex, By: "round 1"}
	if got := OpenRole(h.cfg, "talkable/talkable", nil, &bare, parked); got != "codex-judge" {
		t.Fatalf("OpenRole on a flag with no fallback = %s, want codex-judge, which the daemon refuses", got)
	}
	standIn := []store.Session{{Role: "codex-judge", State: store.SessionClosed}, {Role: "codex-review", State: store.SessionParked}}
	if got := OpenRole(h.cfg, "talkable/talkable", nil, &flag, standIn); got != "claude-judge" {
		t.Fatalf("OpenRole with a parked Codex stand-in on a flagged PR = %s, want claude-judge", got)
	}
}

// A flag that comes while open claims the PR's slot (P3-1): open read the
// PR unflagged, its claim waits, and the PR is flagged meanwhile; the flag
// read again once the PR holds its checkout keeps Codex off: the fallback
// judge opens, and no Codex role starts.
func TestAFlagThatComesWhileOpenClaimsTheSlotStartsNoCodexRole(t *testing.T) {
	h := newHarness(t, codexAgentReview)
	pr := h.openRig()
	gate := make(chan struct{})
	h.sl.mu.Lock()
	h.sl.reserveGate = gate
	h.sl.mu.Unlock()
	before := len(h.ag.all())
	id := h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}})
	h.e.handleRequests(h.ctx)
	reserve := fmt.Sprintf("reserve:%d", pr.ID)
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(strings.Join(h.sl.all(), ","), reserve); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			close(gate)
			t.Fatal("the open never reached its claim")
		}
	}
	h.flagOwn(2)
	close(gate)
	h.settle()
	var started []string
	for _, c := range h.ag.all()[before:] {
		if parts := strings.SplitN(c, ":", 4); len(parts) == 4 && parts[0] == "start" && parts[1] == fmt.Sprint(pr.ID) {
			started = append(started, parts[2])
		}
	}
	wantOpened(t, h.request(id), started, []string{"claude-judge", "claude-review"}, "claude-judge pane")
}

// The in-flight stop's second check (P3-2): B's Codex round runs, A is
// flagged, and B's pipeline returns while the tick reads B's links (the
// read is the seam): the check under the lock sees the round past its
// pipeline, so nothing stops it and nothing tells its post "nothing of it
// posts".
func TestARoundWhosePipelineReturnsWhileItsFlagIsReadIsNotStopped(t *testing.T) {
	var hook atomic.Pointer[func()]
	h, fx := linkHarness(t, func(h *harness) {
		read := h.d.FactoryLinks
		h.d.FactoryLinks = func(ctx context.Context) (*factoryread.Links, error) {
			if f := hook.Swap(nil); f != nil {
				(*f)()
			}
			return read(ctx)
		}
	})
	fx.pair("PR-12996", "PR-12997")
	pr := h.runningRound(2, "b1", false)
	h.wantCodexRound(0)
	h.rawFlag(1)
	returned := func() { h.e.roundReturned(pr.ID) }
	hook.Store(&returned)
	h.e.stackLinks.reset() // the next tick's read
	h.e.stopLinkedRounds(h.ctx)
	h.e.mu.Lock()
	flagged := h.e.rounds[pr.ID] != nil && h.e.rounds[pr.ID].stop.flagged != nil
	h.e.mu.Unlock()
	h.rd.mu.Lock()
	close(h.rd.gate)
	h.rd.mu.Unlock()
	h.settle()
	if hook.Load() != nil {
		t.Fatal("the links were never read")
	}
	if flagged || len(h.events("round.stopped")) != 0 {
		t.Fatalf("a round whose pipeline returned while its flag was read was stopped: %+v", h.events("round.stopped"))
	}
}

// The whiteboard writer's last check comes before its pane (P3-4): the PR
// is flagged once prepareWhiteboard let the job go (the reservation is the
// seam): no writer runs, no pane is laid out for it, and no session of it
// is recorded.
func TestAFlagAfterTheWhiteboardsPreparationLaysOutNoWritersPane(t *testing.T) {
	var arm atomic.Bool
	var w *wbEnv
	w = wbHarness(t, false, codexWhiteboard, func(h *harness) {
		h.d.whiteboardReserved = func(prID int64) {
			if !arm.Swap(false) {
				return
			}
			if err := w.e.setCodexFlag(context.Background(), prID, CodexFlag{Kind: config.KindCodex, Role: "codex-judge", At: w.clock.Now(),
				By: "round 1", Fallback: "claude-judge"}); err != nil {
				w.t.Error(err)
			}
		}
	})
	wbWriter(w.harness, wbDone(wbSession))
	pr := w.wbReviewed()
	before := len(w.ag.all())
	arm.Store(true)
	id := w.wbRequest()
	w.wbAnswered(id)
	w.settle()
	if arm.Load() {
		t.Fatal("the job never reserved the PR")
	}
	for _, c := range w.ag.all()[before:] {
		if strings.Contains(c, "claude-whiteboard") {
			t.Fatalf("the writer's pane or agent was touched after the flag: %v", w.ag.all()[before:])
		}
	}
	if runs := w.wbRuns(pr.ID); len(runs) != 0 {
		t.Fatalf("whiteboard runs %+v after the flag", runs)
	}
	ss, err := w.st.SessionsByPR(w.ctx, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ss {
		if s.Role == "claude-whiteboard" {
			t.Fatalf("a session of the writer %+v after the flag", s)
		}
	}
}

// The clear's refusals while what it passes over cannot be read (P3-5): B
// flagged on its own with a held.json on its walk that does not parse, and
// B with no flag of its own while its links cannot be read: each clear is
// refused naming the held.json, B's flag stays, and no clear time is
// written.
func TestAClearWaitsWhileTheLinksItPassesOverCannotBeRead(t *testing.T) {
	h, fx := linkHarness(t)
	a, _ := fx.pair("PR-12998", "PR-12999")
	h.queuedPR(2, "b1")
	h.flagOwn(2)
	fx.file(a.ID, "held.json", `[{"on": `)
	h.wantClearRefused("PR-12998's held.json cannot be read")
	if _, ok := h.flagOf(2); !ok {
		t.Fatal("B's own flag went with a clear refused")
	}

	g, gx := linkHarness(t)
	ga, _ := gx.pair("PR-12900", "PR-12901")
	g.queuedPR(2, "b1")
	gx.file(ga.ID, "held.json", `[{"on": `)
	g.wantClearRefused("PR-12900's held.json cannot be read")

	// The older refusal in its own shape: the links read, but B's flag
	// through them cannot be told, its last clear's time unread in
	// magnum's registry (A flagged, B with no flag of its own).
	k, kx := linkHarness(t)
	kx.pair("PR-12904", "PR-12905")
	k.queuedPR(2, "b1")
	k.rawFlag(1)
	failKVRead(k, kvPRCodexFlagCleared(k.pr(2).ID))
	id := k.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, Clear: true})
	k.handle()
	if r := k.request(id); r.State != store.RequestFailed || !strings.Contains(deref(r.Result), "magnum's registry:") ||
		!strings.Contains(deref(r.Result), "clear it once that reads") {
		t.Fatalf("clear = %s %q, want it refused while B's flag through the links cannot be told", r.State, deref(r.Result))
	}
}

// wantClearRefused fails unless `magnum codex-flag clear` of PR #2 is
// refused naming what, saying it clears once that reads, and writes no
// clear time.
func (h *harness) wantClearRefused(what string) {
	h.t.Helper()
	id := h.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, Clear: true})
	h.handle()
	if r := h.request(id); r.State != store.RequestFailed || !strings.Contains(deref(r.Result), what) ||
		!strings.Contains(deref(r.Result), "clear it once that reads") {
		h.t.Fatalf("clear = %s %q, want it refused naming %q", r.State, deref(r.Result), what)
	}
	if _, ok := h.getKV(kvPRCodexFlagCleared(h.pr(2).ID)); ok {
		h.t.Fatal("a clear refused wrote its time")
	}
}

// A hand flag on a PR the links flagged takes the place of the links'
// (the review's note on concern 3): A's link flag is passed over by B, so
// after B's clear a hand flag on A, which `codex-flag set` left a no-op,
// now replaces it, and B is flagged again through the link, naming A.
func TestAHandFlagOnAPRTheLinksFlaggedFlagsItsLinkedPRsAgain(t *testing.T) {
	h, fx := linkHarness(t)
	a, _ := fx.pair("PR-12902", "PR-12903")
	fx.mark(a)
	h.advance(time.Minute)
	h.reviewedPR(2, "b1")
	h.wantLinkFlag(2, "PR-12902, a task the factory's stacks link it to")
	h.e.codexFlag(h.ctx, h.pr(1).ID) // a reader of A's flag: the links write it
	if f, ok := h.flagOf(1); !ok || f.By != linkFlagBy {
		t.Fatalf("A's flag = %+v, %v, want the links'", f, ok)
	}
	h.advance(time.Minute)
	h.clearB()
	h.advance(time.Minute)
	res := h.setFlag(1, "Codex warned about it elsewhere")
	if !strings.Contains(res, "flagged talkable/talkable#1") {
		t.Fatalf("the hand flag on A = %q, want A flagged", res)
	}
	if f, ok := h.flagOf(1); !ok || f.By != cliFlagBy {
		t.Fatalf("A's flag = %+v, %v, want the hand flag in the links' place", f, ok)
	}
	if evs := h.events("pr.codex_flagged"); !strings.Contains(evs[len(evs)-1].Message, "in place of the flag the factory's stack links set") {
		t.Fatalf("the hand flag's event %+v", evs[len(evs)-1])
	}
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2"})
	h.wantLinkFlag(2, "talkable/talkable#1, a PR the factory's stacks link it to, is flagged")
}

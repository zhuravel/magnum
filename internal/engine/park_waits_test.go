package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// What a park says of the sessions a restart of the pane server ended that
// wait to resume in their panes (bridge T4, the T3 review's P3-1, P3-4 and
// its note): every park ends their wait, the move's too, and its event says
// what the PR's rounds do with them; a park with nothing waiting says
// nothing.

// waitingAfterRestart gives reviewed PR #2 sessions a restart of the pane
// server ended that wait to resume in their panes (a held PR's resume job
// left them waiting).
func waitingAfterRestart(t *testing.T) (*harness, store.PR) {
	t.Helper()
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	restartLost(t, h, rh, 2, true, restartOf(at))
	if !h.e.reserveSlotWork(pr.ID, "a test's slot work") {
		t.Fatal("the PR is held")
	}
	h.tick() // the resume job finds the PR held: its sessions wait
	h.e.endEviction(pr.ID)
	if !h.e.restartWaits(pr.ID) {
		t.Fatal("no session waits to resume")
	}
	return h, pr
}

// A park of a PR none of whose sessions waits to resume writes no
// agent.resume_waits event: an eviction and a fresh start's park.
func TestAParkWithNothingWaitingSaysNothingOfResumes(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	if err := h.e.evictJob(h.cfg.Pools[0], h.slot("review1").ID)(h.ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.ag.all(), "park:"+itoa(pr.ID)) || !slices.Contains(h.ag.all(), fmt.Sprintf("close_panes:%d", pr.ID)) {
		t.Fatalf("no eviction's park and close: %v", h.ag.all())
	}
	if err := h.e.parkFresh(h.ctx, h.pr(2)); err != nil {
		t.Fatal(err)
	}
	if evs := h.events(evResumeWaits); len(evs) != 0 {
		t.Fatalf("%s events = %+v, want none: nothing waited", evResumeWaits, evs)
	}
}

// A fresh start's park ends the wait too, and its event says that the
// round starts the roles anew: it never says that the next round resumes
// their conversations, which the fresh start does not.
func TestAFreshStartsParkSaysItsRoundStartsTheRolesAnew(t *testing.T) {
	h, pr := waitingAfterRestart(t)
	if err := h.e.parkFresh(h.ctx, pr); err != nil {
		t.Fatal(err)
	}
	if h.e.restartWaits(pr.ID) {
		t.Fatal("the lost sessions still wait to resume in their panes")
	}
	evs := h.events(evResumeWaits)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "anew") || strings.Contains(evs[0].Message, "resumes") {
		t.Fatalf("%s events = %+v, want one that says the round starts the roles anew", evResumeWaits, evs)
	}
}

// The move's park (parkForMove) ends the wait as every park does, says that
// the PR's next round resumes the conversations, and closes the PR's
// retired panes.
func TestAMovesParkEndsTheWaitOfTheSessionsARestartEnded(t *testing.T) {
	h, pr := waitingAfterRestart(t)
	closed := len(slices.DeleteFunc(h.ag.all(), func(c string) bool { return c != fmt.Sprintf("close_panes:%d", pr.ID) }))
	if _, reason, err := h.e.parkForMove(h.ctx, pr.ID, reviewsPanes); reason != "" || err != nil {
		t.Fatalf("parkForMove = %q, %v; want it parked", reason, err)
	}
	if h.e.restartWaits(pr.ID) {
		t.Fatal("the lost sessions still wait to resume in their panes")
	}
	if n := len(slices.DeleteFunc(h.ag.all(), func(c string) bool { return c != fmt.Sprintf("close_panes:%d", pr.ID) })); n != closed+1 {
		t.Fatalf("closed the PR's retired panes %d times, want once", n-closed)
	}
	evs := h.events(evResumeWaits)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "next round resumes") {
		t.Fatalf("%s events = %+v, want one that says the next round resumes them", evResumeWaits, evs)
	}
}

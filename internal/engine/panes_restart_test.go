package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// restartHerdr is the engine's fake herdr with the count of restarts the
// terminal bridge keeps (herdrshim.Shim.Restarts).
type restartHerdr struct {
	*fakeHerdr
	mu sync.Mutex
	r  herdrshim.Restart
}

func (h *restartHerdr) Restarts() herdrshim.Restart {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.r
}

// restarted has the bridge count restart n, noticed at at for why.
func (h *restartHerdr) restarted(n int, at time.Time, why string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.r = herdrshim.Restart{N: n, At: at, Why: why}
}

// newRestartHarness is a harness whose panes are on a Rex binding, read
// through rh, with mods applied after.
func newRestartHarness(t *testing.T, mods ...func(*harness)) (*harness, *restartHerdr) {
	t.Helper()
	rh := &restartHerdr{fakeHerdr: &fakeHerdr{}}
	h := newHarness(t, append([]func(*harness){func(hs *harness) {
		hs.hd, hs.d.Herdr = rh.fakeHerdr, rh
		hs.cfg.Panes.Backend = terminal.BackendRex // set past Validate, which refuses it until S11
		hs.d.Binding = hs.cfg.ReviewPanes()
	}}, mods...)...)
	h.ag.resumeParked = true // ResumeID reads the registry, as agents.Manager's does
	return h, rh
}

// restartLost gives reviewed PR #n's live agent sessions a conversation
// each ("sid-<role>"), lists their panes as shells when listed, marks them
// lost as the agents manager does after a restart, and queues their lost
// observations naming restart r (nil: a loss of another cause). It returns
// the sessions, as they were before.
func restartLost(t *testing.T, h *harness, rh *restartHerdr, n int, listed bool, r *agents.PaneRestart) []store.Session {
	t.Helper()
	pr := h.pr(n)
	ss, err := h.st.SessionsByPR(h.ctx, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	var lost []store.Session
	var obs []agents.Observation
	for _, s := range ss {
		if s.State != store.SessionLive || deref(s.AgentName) == "" || deref(s.HerdrPaneID) == "" {
			continue
		}
		sid := "sid-" + s.Role
		if err := h.st.UpdateSession(h.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", sid) }); err != nil {
			t.Fatal(err)
		}
		s.SessionID = &sid
		if listed {
			rh.fakeHerdr.mu.Lock()
			rh.panes = append(rh.panes, herdr.Pane{ID: *s.HerdrPaneID, WorkspaceID: deref(s.HerdrWorkspaceID)})
			rh.fakeHerdr.mu.Unlock()
		}
		if err := h.st.TransitionSession(h.ctx, s.ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
			t.Fatal(err)
		}
		lost = append(lost, s)
		obs = append(obs, agents.Observation{Kind: agents.ObsLost, PRID: pr.ID, Role: agents.Role(s.Role), Session: s, Restart: r})
	}
	if len(lost) == 0 {
		t.Fatalf("PR #%d has no live agent session to lose", n)
	}
	h.ag.queueObs(obs...)
	return lost
}

// starts are the fake's StartAgent calls as "<role>:<resume>", for PR id.
func starts(h *harness, prID int64) []string {
	var out []string
	prefix := fmt.Sprintf("start:%d:", prID)
	for _, c := range h.ag.all() {
		if rest, ok := strings.CutPrefix(c, prefix); ok {
			out = append(out, rest)
		}
	}
	return out
}

// A restart of magnum's Rex server is said once (panes.restarted, a
// toast), and every session it ended on a PR no round holds resumes its own
// conversation in its own pane, a shell again: one start each, and its pane
// is not closed. The next ticks say nothing again and start nothing.
func TestAPanesRestartIsSaidOnceAndEachSessionItEndedResumesInItsPane(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})

	h.tick()
	h.tick()

	if evs := h.events(evPanesRestarted); len(evs) != 1 || !strings.Contains(evs[0].Message, "rex") ||
		!strings.Contains(evs[0].Message, herdrshim.WhyNewShells) {
		t.Fatalf("%s events = %+v, want one naming rex and the new shells", evPanesRestarted, evs)
	}
	if got := h.nh.titles("restarted"); len(got) != 1 {
		t.Fatalf("toasts %q, want one", got)
	}
	var want []string
	for _, s := range lost {
		want = append(want, s.Role+":sid-"+s.Role)
	}
	if got := starts(h, pr.ID)[before:]; !sameSet(got, want) {
		t.Fatalf("starts after the restart = %q, want each lost session resumed once %q", got, want)
	}
	for _, s := range lost {
		live := h.liveSessionOf(pr.ID, s.Role)
		if deref(live.HerdrPaneID) != deref(s.HerdrPaneID) {
			t.Fatalf("%s resumed in %s, want its own pane %s", s.Role, deref(live.HerdrPaneID), deref(s.HerdrPaneID))
		}
	}
	if slices.Contains(h.ag.all(), fmt.Sprintf("close_panes:%d", pr.ID)) {
		t.Fatalf("calls %q: the panes the sessions resume in were closed", h.ag.all())
	}
	if evs := h.events(evResumed); len(evs) != len(lost) {
		t.Fatalf("%s events = %+v, want one per resumed session", evResumed, evs)
	}

	// A second restart is said again, once.
	h.advance(time.Minute)
	rh.restarted(2, h.clock.Now(), herdrshim.WhyNewShells)
	h.tick()
	h.tick()
	if evs := h.events(evPanesRestarted); len(evs) != 2 {
		t.Fatalf("%s events after a second restart = %+v, want two", evPanesRestarted, evs)
	}
}

// A dry run resumes nothing a restart ended (the S11 review's P3-7, E10):
// resumeLostPanes, asked directly, queues no job and keeps no session to
// resume, so nothing starts an agent.
func TestADryRunResumesNothingARestartEnded(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})
	h.e.d.DryRun = true
	for _, s := range lost {
		h.e.resumeLostPanes(h.ctx, "talkable/talkable#2", pr.ID, s.ID)
	}
	h.settle()
	h.e.mu.Lock()
	waiting := len(h.e.restartLost[pr.ID])
	h.e.mu.Unlock()
	if got := starts(h, pr.ID)[before:]; len(got) != 0 || waiting != 0 {
		t.Fatalf("a dry run started %q and keeps %d sessions to resume, want nothing", got, waiting)
	}
}

// A session a restart ended whose pane is gone (herdr-core's holder lost
// every pane) is not started anywhere by the restart: the PR's next round
// lays out new panes and resumes it (ResumeID), and the event says so.
func TestASessionWhosePaneIsGoneWaitsForThePRsNextRound(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyPanesGone)
	lost := restartLost(t, h, rh, 2, false, &agents.PaneRestart{Backend: terminal.BackendHerdrCore, N: 1, At: at, Why: herdrshim.WhyPanesGone})

	h.tick()

	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts = %q, want none while the panes are gone", got)
	}
	if evs := h.events(evResumeWaits); len(evs) != len(lost) || !strings.Contains(evs[0].Message, "next round") {
		t.Fatalf("%s events = %+v, want one per lost session naming the next round", evResumeWaits, evs)
	}
	if evs := h.events(evPanesRestarted); len(evs) != 1 || !strings.Contains(evs[0].Message, "lost magnum's panes") ||
		!strings.Contains(evs[0].Message, "a review's with its PR's next round") {
		t.Fatalf("%s events = %+v, want one that says the panes are lost and a review's resume waits for its next round",
			evPanesRestarted, evs)
	}
}

// A session a restart ended whose conversation magnum could not read is not
// started in its pane: the event says the error, and the PR's next round
// starts the role.
func TestAResumeWhoseConversationCouldNotBeReadSaysWhyAndWaits(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	h.ag.mu.Lock()
	h.ag.resumeIDErr = errors.New("registry busy")
	h.ag.mu.Unlock()
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})

	h.tick()

	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts = %q, want none while the conversation cannot be read", got)
	}
	evs := h.events(evResumeWaits)
	if len(evs) != len(lost) {
		t.Fatalf("%s events = %+v, want one per lost session", evResumeWaits, evs)
	}
	for _, ev := range evs {
		if !strings.Contains(ev.Message, "registry busy") || !strings.Contains(ev.Message, "next round") {
			t.Fatalf("%s event %q, want the error and the next round", evResumeWaits, ev.Message)
		}
	}
}

// A session a restart ended that has no conversation of its own resumes
// none: an older conversation of its role (a parked session's) is not
// started in its pane, and the PR's next round starts the role.
func TestASessionWithNoConversationOfItsOwnResumesNone(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	ss, err := h.st.SessionsByPR(h.ctx, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	var judge store.Session
	for _, s := range ss {
		if s.State == store.SessionLive && deref(s.AgentName) != "" && s.Role == "codex-judge" {
			judge = s
		}
	}
	if judge.ID == 0 {
		t.Fatalf("PR #2 has no live judge: %+v", ss)
	}
	old := "mg-old-judge"
	if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: judge.Role, AgentName: &old, SessionID: new("sid-older"),
		State: store.SessionParked}); err != nil {
		t.Fatal(err)
	}
	rh.fakeHerdr.mu.Lock()
	rh.panes = append(rh.panes, herdr.Pane{ID: *judge.HerdrPaneID, WorkspaceID: deref(judge.HerdrWorkspaceID)})
	rh.fakeHerdr.mu.Unlock()
	h.advance(time.Second)
	// The judge's session, newer than the parked one, never told its id.
	name := deref(judge.AgentName)
	lost, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: judge.Role, AgentName: &name,
		HerdrPaneID: judge.HerdrPaneID, HerdrWorkspaceID: judge.HerdrWorkspaceID, State: store.SessionLost})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.TransitionSession(h.ctx, judge.ID, []string{store.SessionLive}, store.SessionClosed, nil); err != nil {
		t.Fatal(err)
	}
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	h.ag.queueObs(agents.Observation{Kind: agents.ObsLost, PRID: pr.ID, Role: agents.Role(judge.Role), Session: lost,
		Restart: &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells}})

	h.tick()

	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts = %q, want none: the older conversation is not the lost session's", got)
	}
	if evs := h.events(evResumeWaits); len(evs) != 1 || !strings.Contains(evs[0].Message, "no conversation of its own") {
		t.Fatalf("%s events = %+v, want one saying it has no conversation of its own", evResumeWaits, evs)
	}
}

// A resume job whose look at the panes fails keeps the sessions it was to
// resume: the reconcile after it resumes them.
func TestAResumeWhoseLookFailedWaitsForTheReconcile(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})
	for _, s := range lost {
		h.e.resumeLostPanes(h.ctx, "", pr.ID, s.ID)
	}
	rh.fakeHerdr.mu.Lock()
	rh.err = errors.New("rex: no answer")
	rh.fakeHerdr.mu.Unlock()
	h.e.drainHeavy(h.ctx)
	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts while the panes did not answer = %q", got)
	}
	rh.fakeHerdr.mu.Lock()
	rh.err = nil
	rh.fakeHerdr.mu.Unlock()

	h.e.closeLeftoverPanes(h.ctx)

	if got := starts(h, pr.ID)[before:]; len(got) != len(lost) {
		t.Fatalf("starts at the reconcile = %q, want each lost session resumed", got)
	}
}

// A restart's lost sessions on a PR that other slot work holds wait for it
// to let go: the reconcile that comes after resumes them in their panes,
// once, and a role a newer session took meanwhile (a round's own resume) is
// left alone.
func TestARestartsLostSessionsOnAHeldPRResumeAtTheReconcile(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})
	if !h.e.reserveSlotWork(pr.ID, "a test's slot work") {
		t.Fatal("the PR is held")
	}
	h.tick()
	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts while the PR is held = %q, want none", got)
	}
	// The first lost role is started meanwhile by what held the PR.
	taken := lost[0]
	name := "mg-held-" + taken.Role
	if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: taken.Role, AgentName: &name,
		HerdrPaneID: taken.HerdrPaneID, HerdrWorkspaceID: taken.HerdrWorkspaceID, State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
	h.e.endEviction(pr.ID)

	h.e.closeLeftoverPanes(h.ctx)
	h.e.closeLeftoverPanes(h.ctx)

	var want []string
	for _, s := range lost[1:] {
		want = append(want, s.Role+":sid-"+s.Role)
	}
	if got := starts(h, pr.ID)[before:]; !sameSet(got, want) {
		t.Fatalf("starts at the reconcile = %q, want the lost sessions no newer one took, once: %q", got, want)
	}
}

// A restart's lost sessions on a held PR that is evicted before the reconcile
// wait no more to resume in their panes (the T2 review's P3-3): the eviction
// parked the PR and released its slot, so the reconcile after it starts no
// agent in their old panes (one of a PR that holds no slot). The park says
// that they wait for the PR's next round, which resumes their conversations
// (ResumeID), and closes the PR's retired panes, theirs among them.
func TestARestartsLostSessionsOfAPRParkedSinceWaitForItsNextRound(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, restartOf(at))
	if !h.e.reserveSlotWork(pr.ID, "a test's slot work") {
		t.Fatal("the PR is held")
	}
	h.tick() // the resume job finds the PR held: its sessions wait
	h.e.endEviction(pr.ID)
	if !h.e.restartWaits(pr.ID) {
		t.Fatal("no session waits to resume")
	}
	closes := func() int {
		return len(slices.DeleteFunc(h.ag.all(), func(c string) bool { return c != fmt.Sprintf("close_panes:%d", pr.ID) }))
	}
	closed := closes()

	if err := h.e.evictJob(h.cfg.Pools[0], h.slot("review1").ID)(h.ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.ag.all(), "park:"+itoa(pr.ID)) || !slices.Contains(h.sl.all(), "release:review1:evicted") {
		t.Fatalf("no eviction: agents %v slots %v", h.ag.all(), h.sl.all())
	}
	h.e.closeLeftoverPanes(h.ctx)
	h.e.closeLeftoverPanes(h.ctx)

	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts after the eviction = %q, want none: the PR's next round resumes them", got)
	}
	if h.e.restartWaits(pr.ID) {
		t.Fatal("the lost sessions still wait to resume in their panes")
	}
	if n := closes() - closed; n < 1 {
		t.Fatalf("closed the PR's retired panes %d times after the park, want them closed", n)
	}
	var said bool
	for _, ev := range h.events(evResumeWaits) {
		if strings.Contains(ev.Message, "parked") && strings.Contains(ev.Message, "next round") {
			said = true
		}
	}
	if !said {
		t.Fatalf("%s events = %+v, want one that says the park leaves the %d sessions to the PR's next round", evResumeWaits, h.events(evResumeWaits), len(lost))
	}
}

// On herdr nothing changed: a lost session's observation names no restart,
// so its pane closes as before (close-panes), nothing resumes, and no
// restart is said.
func TestALostSessionOnHerdrClosesItsPaneAsBefore(t *testing.T) {
	h := newHarness(t)
	h.ag.resumeParked = true
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	restartLost(t, h, &restartHerdr{fakeHerdr: h.hd}, 2, true, nil)

	h.tick()

	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts = %q, want none", got)
	}
	if !slices.Contains(h.ag.all(), fmt.Sprintf("close_panes:%d", pr.ID)) {
		t.Fatalf("calls %q, want the lost session's pane closed", h.ag.all())
	}
	if evs := h.events(evPanesRestarted); len(evs) != 0 {
		t.Fatalf("%s events on herdr = %+v", evPanesRestarted, evs)
	}
}

// restartOf is the restart a test's lost observations name: rex's first,
// noticed at at, by its new shells.
func restartOf(at time.Time) *agents.PaneRestart {
	return &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells}
}

// lostObs is the observation of session s of PR prID lost to restart r.
func lostObs(prID int64, s store.Session, r *agents.PaneRestart) agents.Observation {
	return agents.Observation{Kind: agents.ObsLost, PRID: prID, Role: agents.Role(s.Role), Session: s, Restart: r}
}

// resumedRoles are the starts lost's sessions resume as, "<role>:sid-<role>".
func resumedRoles(lost []store.Session) []string {
	var out []string
	for _, s := range lost {
		out = append(out, s.Role+":sid-"+s.Role)
	}
	return out
}

// A restart that ends the reviewer and the judge of one PR resumes both in
// the job the first one's observation queued, though the second's arrives
// while that job runs and its own job is refused (the key runs): the job
// takes the sessions that wait again until none does, so none waits for
// the reconcile.
func TestASecondSessionARestartEndedResumesInTheJobThatRuns(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, restartOf(at))
	if len(lost) < 2 {
		t.Fatalf("lost %+v, want the reviewer and the judge", lost)
	}
	h.ag.mu.Lock()
	h.ag.obs = nil // they arrive one by one below
	var second sync.Once
	h.ag.onStart = func(config.Role, string) {
		second.Do(func() { h.e.onObservation(h.ctx, lostObs(pr.ID, lost[1], restartOf(at))) })
	}
	h.ag.mu.Unlock()

	h.e.onObservation(h.ctx, lostObs(pr.ID, lost[0], restartOf(at)))
	h.e.drainHeavy(h.ctx)

	if got := starts(h, pr.ID)[before:]; !sameSet(got, resumedRoles(lost[:2])) {
		t.Fatalf("starts = %q, want both lost sessions resumed in the one job, with no reconcile: %q", got, resumedRoles(lost[:2]))
	}
	if evs := h.events(evResumed); len(evs) != 2 {
		t.Fatalf("%s events = %+v, want two", evResumed, evs)
	}
}

// The sessions a restart ended on a PR whose repository is no longer
// watched do not resume, and an event says so (agent.resume_waits), as
// every other refusal does: none is dropped in silence.
func TestARestartsSessionsOfARepositoryNoLongerWatchedSayTheyDoNotResume(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, restartOf(at))
	h.cfg.Watches[0].Include = []string{"wordpress"} // talkable/talkable is no longer watched
	for _, s := range lost {
		h.e.resumeLostPanes(h.ctx, "", pr.ID, s.ID)
	}

	h.e.drainHeavy(h.ctx)

	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts = %q, want none: the repository is no longer watched", got)
	}
	evs := h.events(evResumeWaits)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "no longer watched") ||
		!strings.Contains(evs[0].Message, fmt.Sprintf("%d sessions", len(lost))) {
		t.Fatalf("%s events = %+v, want one that names the %d sessions and the repository no longer watched",
			evResumeWaits, evs, len(lost))
	}
}

// The sessions a restart ended on a PR whose sessions the registry cannot
// read do not resume, and an event says why and that the PR's next round
// starts them: none is dropped in silence.
func TestARestartsSessionsTheRegistryCannotReadSayTheyWaitForTheNextRound(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, restartOf(at))
	// A row of the PR's sessions the registry cannot read back.
	bad, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: "probe", State: store.SessionClosed})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.DB().ExecContext(h.ctx, "UPDATE sessions SET started_at = 'not a time' WHERE id = ?", bad.ID); err != nil {
		t.Fatal(err)
	}
	for _, s := range lost {
		h.e.resumeLostPanes(h.ctx, "", pr.ID, s.ID)
	}

	h.e.drainHeavy(h.ctx)

	if _, err := h.st.DB().ExecContext(h.ctx, "DELETE FROM sessions WHERE id = ?", bad.ID); err != nil {
		t.Fatal(err)
	}
	if got := starts(h, pr.ID)[before:]; len(got) != 0 {
		t.Fatalf("starts = %q, want none: the PR's sessions could not be read", got)
	}
	evs := h.events(evResumeWaits)
	if len(evs) != 1 || evs[0].Level != "warn" || !strings.Contains(evs[0].Message, "could not read the PR's sessions") ||
		!strings.Contains(evs[0].Message, fmt.Sprintf("%d sessions", len(lost))) || !strings.Contains(evs[0].Message, "next round") {
		t.Fatalf("%s events = %+v, want one warning that names the %d sessions, the failed read and the PR's next round",
			evResumeWaits, evs, len(lost))
	}
}

// A session a restart ended that is no longer lost when its resume runs (a
// park retired it meanwhile) is not resumed, though it is still the newest
// of its role and its conversation is its own: only the lost ones resume.
func TestASessionARestartEndedThatIsNoLongerLostIsNotResumed(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, restartOf(at))
	parked := lost[0]
	if err := h.st.TransitionSession(h.ctx, parked.ID, []string{store.SessionLost}, store.SessionParked, nil); err != nil {
		t.Fatal(err)
	}

	h.tick()

	if got := starts(h, pr.ID)[before:]; !sameSet(got, resumedRoles(lost[1:])) {
		t.Fatalf("starts = %q, want only the sessions still lost resumed %q: %s was parked",
			got, resumedRoles(lost[1:]), parked.Role)
	}
}

// A session a restart ended whose pane runs an agent again is not resumed
// into it: only a pane listed as a shell takes a resume, and an event says
// why the session waits for the PR's next round.
func TestASessionARestartEndedIsNotResumedIntoAPaneThatRunsAnAgent(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, restartOf(at))
	busy := lost[0]
	rh.fakeHerdr.mu.Lock()
	for i := range rh.panes {
		if rh.panes[i].ID == deref(busy.HerdrPaneID) {
			rh.panes[i].Agent = "claude"
		}
	}
	rh.fakeHerdr.mu.Unlock()

	h.tick()

	if got := starts(h, pr.ID)[before:]; !sameSet(got, resumedRoles(lost[1:])) {
		t.Fatalf("starts = %q, want %q: %s's pane runs an agent", got, resumedRoles(lost[1:]), busy.Role)
	}
	evs := h.events(evResumeWaits)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, busy.Role) || !strings.Contains(evs[0].Message, "runs an agent") ||
		!strings.Contains(evs[0].Message, "next round") {
		t.Fatalf("%s events = %+v, want one that says %s's pane runs an agent and the PR's next round starts it",
			evResumeWaits, evs, busy.Role)
	}
}

// The T6 fix-1 review's P2-3 (its probe 3): a pane server's restart that
// ended a Codex judge whose helper refused after every read of it (the PR
// not flagged) resumes nothing on Codex. The read before the resume
// (codexRefusal) finds the refusal and flags the PR, by the pane server's
// restart, at its head: with a fallback judge the PR goes on with it, else
// it is never reviewed again, as a refused round's flag. The event of the
// session that waits says why.
func TestAPaneRestartResumesNoRefusedCodexSession(t *testing.T) {
	storetest.Parallel(t)
	for _, fallback := range []bool{true, false} {
		t.Run(map[bool]string{true: "a fallback judge", false: "no fallback"}[fallback], func(t *testing.T) {
			var mods []func(*harness)
			if !fallback {
				mods = append(mods, noFallback)
			}
			h, rh := newRestartHarness(t, mods...)
			pr := h.reviewedPR(2, "b1")
			before := len(starts(h, pr.ID))
			at := h.clock.Now()
			rh.restarted(1, at, herdrshim.WhyNewShells)
			lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})
			refused := 0
			for _, s := range lost {
				if deref(s.AgentKind) == agents.KindCodex {
					h.refuseSession(2, s.Role, nestedRefusal)
					refused++
				}
			}
			if refused == 0 {
				t.Fatalf("lost sessions %+v: none of Codex", lost)
			}

			h.tick()
			h.tick()

			if got := codexStarts(h, starts(h, pr.ID)[before:]); len(got) != 0 {
				t.Fatalf("Codex starts after the restart = %q, want none: the judge's session holds a refusal", got)
			}
			f, ok := h.flagOf(2)
			want := ""
			if fallback {
				want = "claude-judge"
			}
			if !ok || f.Role != store.RoleJudge || f.By != "the pane server's restart" || f.Head != "b1" ||
				!strings.Contains(f.Detail, nestedRefusal.Helper) || f.Fallback != want {
				t.Fatalf("flag = %+v, %v; want the judge's session's refusal at b1, naming its helper, set by the pane server's "+
					"restart, fallback %q", f, ok, want)
			}
			if !h.hasEvent("pr:talkable/talkable#2", "pr.codex_flagged") {
				t.Error("no pr.codex_flagged event")
			}
			said := false
			for _, ev := range h.events(evResumeWaits) {
				said = said || strings.Contains(ev.Message, "Codex refusal") && strings.Contains(ev.Message, store.RoleJudge)
			}
			if !said {
				t.Fatalf("%s events = %+v, want one that says the judge does not resume over a Codex refusal", evResumeWaits,
					h.events(evResumeWaits))
			}
		})
	}
}

// With two Codex agent roles on the PR (codex-review an agent), one
// session's refusal keeps both from resuming after the restart, and the PR
// is flagged once: one toast. A read of the PR's Codex sessions that fails
// resumes no Codex role either, flags nothing, and says so: the PR's next
// round reads again.
func TestAPaneRestartResumesNoCodexRoleWithoutTheRead(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name   string
		unread string // the read that fails ("": none)
	}{{"two Codex roles, one refused", ""}, {"the sessions unread", "sessions"}, {"the clear unread", "cleared"}} {
		t.Run(tc.name, func(t *testing.T) {
			h, rh := newRestartHarness(t, noFallback, codexAgentReview)
			pr := h.reviewedPR(2, "b1")
			before := len(starts(h, pr.ID))
			at := h.clock.Now()
			rh.restarted(1, at, herdrshim.WhyNewShells)
			lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})
			var codex []string
			for _, s := range lost {
				if deref(s.AgentKind) == agents.KindCodex {
					codex = append(codex, s.Role)
				}
			}
			if len(codex) != 2 {
				t.Fatalf("lost Codex sessions %q, want codex-judge and codex-review", codex)
			}
			if tc.unread == "" {
				h.refuseSession(2, "codex-review", nestedRefusal)
			} else {
				defer h.failRefusalReads(tc.unread)()
			}

			h.tick()
			h.tick()

			if got := codexStarts(h, starts(h, pr.ID)[before:]); len(got) != 0 {
				t.Fatalf("Codex starts after the restart = %q, want none", got)
			}
			f, flagged := h.flagOf(2)
			if tc.unread != "" {
				if flagged {
					t.Fatalf("flag = %+v after a read that failed, want none", f)
				}
				unread := 0
				for _, ev := range h.events(evResumeWaits) {
					if strings.Contains(ev.Message, "could not read the PR's Codex sessions") {
						unread++
					}
				}
				if unread != 2 {
					t.Fatalf("%s events = %+v, want one per Codex role saying the read failed", evResumeWaits, h.events(evResumeWaits))
				}
				return
			}
			if !flagged || f.Role != "codex-review" || f.By != restartFlagBy {
				t.Fatalf("flag = %+v, %v; want codex-review's refusal, set by the pane server's restart", f, flagged)
			}
			if evs := h.events("pr.codex_flagged"); len(evs) != 1 {
				t.Fatalf("pr.codex_flagged events = %+v, want the one flag", evs)
			}
			h.wantToasts(flagToast, 1)
		})
	}
}

// The T6 fix-1 review's P3-1 at a pane server's restart: a Codex judge
// whose conversation holds a refusal from before the PR's flag was cleared
// by hand does not resume in its pane, though the clear lets prRefusal pass
// over it: nothing starts on Codex, the PR is not flagged again, the event
// says why, and the other roles resume their own conversations.
func TestAPaneRestartResumesNoConversationCodexRefusedBeforeAClear(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})
	h.refuseSession(2, store.RoleJudge, nestedRefusal)
	h.advance(time.Minute)
	if err := h.st.SetKV(h.ctx, kvPRCodexFlagCleared(pr.ID), store.FormatTime(h.clock.Now())); err != nil {
		t.Fatal(err)
	}

	h.tick()
	h.tick()

	got := starts(h, pr.ID)[before:]
	if c := codexStarts(h, got); len(c) != 0 {
		t.Fatalf("Codex starts after the restart = %q, want none: the judge's conversation holds a refusal", c)
	}
	others := slices.DeleteFunc(slices.Clone(lost), func(s store.Session) bool { return s.Role == store.RoleJudge })
	if !sameSet(got, resumedRoles(others)) {
		t.Fatalf("starts = %q, want %q: every other role resumed", got, resumedRoles(others))
	}
	if f, ok := h.flagOf(2); ok {
		t.Fatalf("flag = %+v: a refusal from before the clear flags the PR again", f)
	}
	said := false
	for _, ev := range h.events(evResumeWaits) {
		said = said || strings.Contains(ev.Message, store.RoleJudge) && strings.Contains(ev.Message, "from before the PR's flag was cleared")
	}
	if !said {
		t.Fatalf("%s events = %+v, want one that says the judge's conversation holds a refusal from before the clear",
			evResumeWaits, h.events(evResumeWaits))
	}
}

// The same when the conversation to resume, from before the PR's flag was
// cleared, cannot be read for a refusal (the T6 fix-2 review's mutant R8):
// it does not resume, nothing starts on Codex, and the event says the read
// failed.
func TestAPaneRestartResumesNoConversationWhoseRefusalsCannotBeRead(t *testing.T) {
	h, rh := newRestartHarness(t)
	pr := h.reviewedPR(2, "b1")
	before := len(starts(h, pr.ID))
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})
	ss := roleSessions(h, 2, store.RoleJudge)
	if len(ss) == 0 {
		t.Fatal("PR #2 has no judge session")
	}
	h.ag.mu.Lock()
	if h.ag.unread == nil {
		h.ag.unread = map[int64]error{}
	}
	h.ag.unread[ss[len(ss)-1].ID] = errors.New("permission denied")
	h.ag.mu.Unlock()
	h.advance(time.Minute)
	if err := h.st.SetKV(h.ctx, kvPRCodexFlagCleared(pr.ID), store.FormatTime(h.clock.Now())); err != nil {
		t.Fatal(err)
	}

	h.tick()
	h.tick()

	if c := codexStarts(h, starts(h, pr.ID)[before:]); len(c) != 0 {
		t.Fatalf("Codex starts after the restart = %q, want none: the judge's conversation cannot be read", c)
	}
	said := false
	for _, ev := range h.events(evResumeWaits) {
		said = said || strings.Contains(ev.Message, store.RoleJudge) && strings.Contains(ev.Message, "could not be read for a Codex refusal")
	}
	if !said {
		t.Fatalf("%s events = %+v, want one that says the judge's conversation could not be read", evResumeWaits, h.events(evResumeWaits))
	}
}

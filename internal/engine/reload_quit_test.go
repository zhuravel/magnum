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

// The quit before a checkout moves (reload_quit.go): PR #2 was reviewed on
// b1 by a claude-review session that reloads the checkout's project config,
// and b2 is pushed, so the re-review must quit that session before the
// checkout of b2. Its Quit fails as the agents package refuses or fails
// it; each test drives the setup's retries and checks what is charged, when
// the hard quit comes and that the round then goes on.

// reloadQuitPR sets the scene above with Quit failing with err and runs
// the ticks up to the re-review's first setup, which tries the quit once.
func reloadQuitPR(t *testing.T, err error) *harness {
	t.Helper()
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	reloadingClaude(h)
	h.setQuitErr(err)
	h.advance(30 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	h.tick()
	h.advance(5 * time.Minute)
	h.tick()
	if n := h.quitCalls("quit"); n != 1 {
		t.Fatalf("quits = %d after the first setup, want 1 (calls %v)", n, h.ag.all())
	}
	return h
}

func (h *harness) setQuitErr(err error) {
	h.ag.mu.Lock()
	h.ag.quitErr = err
	h.ag.mu.Unlock()
}

// quitCalls counts the fake agents' calls of kind ("quit", "quit_hard")
// for PR #2's claude-review.
func (h *harness) quitCalls(kind string) int {
	want := fmt.Sprintf("%s:%d:%s", kind, h.pr(2).ID, store.RoleClaude)
	n := 0
	for _, c := range h.ag.all() {
		if c == want {
			n++
		}
	}
	return n
}

// retryAfter moves the clock by d and ticks: the setup's next try once d
// covers its retry's wait.
func (h *harness) retryAfter(d time.Duration) {
	h.advance(d)
	h.tick()
}

// waitingUncharged checks PR #2 waits for its retry with no attempt
// charged, its error saying why in words that contain want, no round on b2
// started and no hard quit sent.
func waitingUncharged(t *testing.T, h *harness, want string) {
	t.Helper()
	pr := h.pr(2)
	if pr.Attempts != 0 || pr.State == store.PRNeedsAttention {
		t.Fatalf("PR %s, attempts %d (%s): want a wait that charges nothing", pr.State, pr.Attempts, deref(pr.LastError))
	}
	if !strings.Contains(deref(pr.LastError), want) {
		t.Fatalf("last error %q, want it to say %q", deref(pr.LastError), want)
	}
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("rounds = %d, want none on b2 yet", n)
	}
	if n := h.quitCalls("quit_hard"); n != 0 {
		t.Fatalf("hard quits = %d, want none yet", n)
	}
}

// proceeded checks the hard quit took claude-review once, the round on b2
// started with no attempt charged, the session resumed on the new head and
// the wait's key is gone.
func proceeded(t *testing.T, h *harness) {
	t.Helper()
	if n := h.quitCalls("quit_hard"); n != 1 {
		t.Fatalf("hard quits = %d, want 1 (calls %v)", n, h.ag.all())
	}
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d, want the re-review on b2", n)
	}
	if pr := h.pr(2); pr.Attempts != 0 {
		t.Fatalf("attempts = %d, want none charged", pr.Attempts)
	}
	if !slices.ContainsFunc(agentStarts(h), func(s string) bool { return strings.HasSuffix(s, ":uuid-claude") }) {
		t.Fatalf("starts %v: want claude-review resumed on the new head", agentStarts(h))
	}
	if evs := approvalEvents(t, h, 2, "round.project_reload_quit_hard"); len(evs) != 1 {
		t.Fatalf("hard quit events = %+v, want one", evs)
	}
	if v, ok := h.getKV(kvPRReloadQuit(h.pr(2).ID)); ok {
		t.Fatalf("wait %s left behind", v)
	}
}

// An agent still its pane's foreground after the quit's keys (two ctrl+c
// that an idle Claude with no id ignores, or its exit keys), its status
// idle: the next try would only repeat them, so the hard quit takes it in
// the same setup, and the round goes on uncharged. Before, each such setup
// was charged and three left the PR needing attention.
func TestAnAgentThatStayedAfterItsQuitIsQuitTheHardWayAtOnce(t *testing.T) {
	stayed := fmt.Errorf("agents: quit session 1: %w: %w", agents.ErrBusy,
		fmt.Errorf("herdr pane p9: shell not idle after 10s (foreground: 2.1.340): %w", herdr.ErrTimeout))
	h := reloadQuitPR(t, stayed)
	proceeded(t, h)
	evs := approvalEvents(t, h, 2, "round.project_reload_quit_hard")
	if !strings.Contains(evs[0].Message, "still its pane's foreground after its quit's keys") {
		t.Fatalf("event %q, want why the hard quit came", evs[0].Message)
	}
}

// A look before the quit's keys that sent none because nothing proves the
// pane runs the session's agent and conversation (no hook of it named its
// conversation, herdr no longer shows it, another agent in the pane) or
// its screen cannot be read: the setup waits uncharged, and once that
// lasted reloadQuitHardAfter over two tries the hard quit takes it and the
// round goes on. Before, each try was charged.
func TestALookThatSentNoKeyWaitsUnchargedThenTheHardQuitTakesIt(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range []struct {
		cause agents.QuitLook
		what  string
	}{
		{agents.LookUnproven, "pane p9 has no hook of claude-review's agent naming its conversation"},
		{agents.LookUnproven, "pane p9 no longer shows claude-review's conversation"},
		{agents.LookNoAgent, "pane p9 runs no claude agent"},
		{agents.LookUnreadable, "claude-review's screen is unreadable (herdr request timed out)"},
	} {
		t.Run(c.what, func(t *testing.T) {
			h := reloadQuitPR(t, &agents.QuitLookError{SessionID: 1, Cause: c.cause, What: c.what, When: "before its ctrl+c, no key sent"})
			waitingUncharged(t, h, "its look before the keys sent none")
			waitingUncharged(t, h, c.what)
			h.retryAfter(busyRetry)
			h.retryAfter(busyRetry)
			waitingUncharged(t, h, "quits it the hard way once that lasted 3m")
			h.retryAfter(reloadQuitHardAfter - 2*busyRetry)
			proceeded(t, h)
		})
	}
}

// A composer that holds text is cleared (the hard quit's ctrl+c) only once
// the same text stayed there for human_cooldown with no one typing: a
// prompt an interrupt put back, a paste no one sent. Until then the setup
// waits uncharged, and its error says so.
func TestAComposerThatHoldsTheSameTextIsClearedOnlyAfterTheCooldown(t *testing.T) {
	held := func(digest string) error {
		return &agents.QuitLookError{SessionID: 1, Cause: agents.LookComposer, What: "claude-review's composer is not bare",
			When: "before its ctrl+c, no key sent", Digest: digest}
	}
	h := reloadQuitPR(t, held("d1"))
	begun, stay := h.clock.Now(), h.cfg.Daemon.HumanCooldown.Duration
	for range int(stay/busyRetry) + 2 {
		if h.quitCalls("quit_hard") > 0 {
			break
		}
		waitingUncharged(t, h, "its composer holds text, the same since")
		h.retryAfter(busyRetry)
	}
	if took := h.clock.Now().Sub(begun); took < stay {
		t.Fatalf("the hard quit came %s after the text was first seen, want %s at least", took, stay)
	}
	proceeded(t, h)
}

// Text that changes from one try to the next (someone typing, or a screen
// magnum cannot compare) is never cleared: the setup waits uncharged for
// reloadQuitWaitFor, then each try is charged in plain words of what holds
// the checkout and what to do, and the PR needs attention after its
// attempts.
func TestAComposerWhoseTextChangesIsNeverClearedAndEndsInAttentionInPlainWords(t *testing.T) {
	held := func(n int) error {
		return &agents.QuitLookError{SessionID: 1, Cause: agents.LookComposer, What: "claude-review's composer is not bare",
			When: "before its ctrl+c, no key sent", Digest: fmt.Sprintf("d%d", n)}
	}
	h := reloadQuitPR(t, held(0))
	begun := h.clock.Now()
	for n := 1; h.clock.Now().Sub(begun) < reloadQuitWaitFor-5*time.Minute; n++ {
		h.setQuitErr(held(n))
		h.retryAfter(5 * time.Minute)
		waitingUncharged(t, h, "its composer holds text")
	}
	for n := 100; h.pr(2).State != store.PRNeedsAttention && n < 110; n++ {
		h.setQuitErr(held(n))
		h.retryAfter(5 * time.Minute)
	}
	pr := h.pr(2)
	if pr.State != store.PRNeedsAttention || pr.Attempts != maxAttempts {
		t.Fatalf("PR %s, attempts %d: want needs_attention after %d charged tries", pr.State, pr.Attempts, maxAttempts)
	}
	for _, want := range []string{"claude-review has not quit for", "so the checkout cannot move", "clear its composer or quit it in its pane"} {
		if !strings.Contains(deref(pr.LastError), want) {
			t.Fatalf("last error %q, want it to say %q", deref(pr.LastError), want)
		}
	}
	if n := h.quitCalls("quit_hard"); n != 0 {
		t.Fatalf("hard quits = %d, want none: the text kept changing", n)
	}
}

// Someone typing into the PR's panes keeps the hard quit away: a refusal
// the hard quit would take after reloadQuitHardAfter waits instead, as
// long as someone typed within human_cooldown.
func TestSomeoneTypingKeepsTheHardQuitAway(t *testing.T) {
	h := reloadQuitPR(t, &agents.QuitLookError{SessionID: 1, Cause: agents.LookUnproven,
		What: "pane p9 has no hook of claude-review's agent naming its conversation", When: "before its ctrl+c, no key sent"})
	h.ag.mu.Lock()
	h.ag.onQuit = func(store.Session) { // on the round's goroutine: no t.Fatal
		pr, err := h.lookupPR(2)
		if err == nil {
			err = h.st.TransitionPR(h.ctx, pr.ID, []string{pr.State}, pr.State, func(u *store.PRUpdate) { u.Set("human_active_at", h.clock.Now()) })
		}
		if err != nil {
			h.t.Error(err)
		}
	}
	h.ag.mu.Unlock()
	for range 2 {
		h.retryAfter(h.cfg.Daemon.HumanCooldown.Duration) // the rounds wait for the cooldown, then the setup tries again
	}
	if n := h.quitCalls("quit"); n != 3 {
		t.Fatalf("quits = %d, want 3", n)
	}
	waitingUncharged(t, h, "someone typed into this PR's panes within human_cooldown")
}

// A look that found the agent not at rest (at work, blocked, a status
// unknown) or a dialog on its screen, and a refusal that is no look's, is
// never forced: the setup waits uncharged for reloadQuitWaitFor, then each
// try is charged in plain words, and the PR needs attention after its
// attempts, as before but no longer within three minutes.
func TestARefusalNothingForcesWaitsThenEndsInAttentionInPlainWords(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range []struct {
		name      string
		err       error
		why, todo string
	}{
		{"an agent at work", &agents.QuitLookError{SessionID: 1, Cause: agents.LookNotIdle, What: "claude-review is working",
			When: "before its ctrl+c, no key sent"}, "its agent is not at rest", "quit it in its pane"},
		{"a dialog", &agents.QuitLookError{SessionID: 1, Cause: agents.LookDialog, What: "claude-review shows a dialog",
			When: "before its ctrl+c, no key sent"}, "its screen shows a dialog", "answer its dialog or quit it in its pane"},
		{"another refusal", fmt.Errorf("agents: quit session 1: %w: herdr shows its agent in another pane", agents.ErrBusy),
			"its quit was refused", "quit it in its pane"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := reloadQuitPR(t, c.err)
			begun := h.clock.Now()
			for h.clock.Now().Sub(begun) < reloadQuitWaitFor-5*time.Minute {
				h.retryAfter(5 * time.Minute)
				waitingUncharged(t, h, c.why)
			}
			for range 10 {
				if h.pr(2).State == store.PRNeedsAttention {
					break
				}
				h.retryAfter(5 * time.Minute)
			}
			pr := h.pr(2)
			if pr.State != store.PRNeedsAttention || pr.Attempts != maxAttempts {
				t.Fatalf("PR %s, attempts %d: want needs_attention after %d charged tries", pr.State, pr.Attempts, maxAttempts)
			}
			if msg := deref(pr.LastError); !strings.Contains(msg, "so the checkout cannot move: "+c.why) || !strings.Contains(msg, "; "+c.todo+" (last: ") {
				t.Fatalf("last error %q, want why (%q) and what to do (%q)", msg, c.why, c.todo)
			}
			if n := h.quitCalls("quit_hard"); n != 0 {
				t.Fatalf("hard quits = %d, want none", n)
			}
		})
	}
}

// The pane backend not answering (herdr-core's socket, a call's timeout
// outside a wait) is no fault of the round: the setup waits uncharged for
// reloadQuitOutageFor, then each try is charged, saying how long it has
// not answered.
func TestAPaneBackendThatDoesNotAnswerWaitsUnchargedThenIsCharged(t *testing.T) {
	down := fmt.Errorf("agents: quit session 1: the look at its pane before its ctrl+c, no key sent: hc terminal.get: %w: dial unix: connection refused",
		herdr.ErrUnavailable)
	h := reloadQuitPR(t, down)
	waitingUncharged(t, h, "the pane backend did not answer")
	for range 4 {
		h.retryAfter(2 * time.Minute)
		waitingUncharged(t, h, "the pane backend did not answer")
	}
	h.retryAfter(2 * time.Minute)
	pr := h.pr(2)
	if pr.Attempts != 1 || !strings.Contains(deref(pr.LastError), "the pane backend has not answered for 10m") {
		t.Fatalf("attempts %d, last error %q: want the outage charged once it lasted %s", pr.Attempts, deref(pr.LastError), reloadQuitOutageFor)
	}
	if n := h.quitCalls("quit_hard"); n != 0 {
		t.Fatalf("hard quits = %d, want none", n)
	}
}

// A hard quit refused too (a dialog it sends no exit keys into, a pane it
// may not close) waits uncharged, as a quit nothing forces, then is charged
// in plain words.
func TestAHardQuitRefusedWaitsUnchargedThenIsCharged(t *testing.T) {
	stayed := fmt.Errorf("agents: quit session 1: %w: %w", agents.ErrBusy,
		fmt.Errorf("herdr pane p9: shell not idle after 10s (foreground: 2.1.340): %w", herdr.ErrTimeout))
	h := newHarness(t)
	h.ag.mu.Lock()
	h.ag.quitHardErr = fmt.Errorf("agents: quit session 1: %w: %w; claude-review shows a dialog at its exit keys, no exit keys sent",
		agents.ErrBusy, herdr.ErrTimeout)
	h.ag.mu.Unlock()
	h.reviewedPR(2, "b1")
	reloadingClaude(h)
	h.setQuitErr(stayed)
	h.advance(30 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	h.tick()
	h.advance(5 * time.Minute)
	h.tick()
	if n := h.quitCalls("quit_hard"); n != 1 {
		t.Fatalf("hard quits = %d, want one with the first quit", n)
	}
	if pr := h.pr(2); pr.Attempts != 0 || !strings.Contains(deref(pr.LastError), "it did not quit the hard way either") {
		t.Fatalf("attempts %d, last error %q: want an uncharged wait", pr.Attempts, deref(pr.LastError))
	}
	begun := h.clock.Now()
	for h.clock.Now().Sub(begun) < reloadQuitWaitFor-5*time.Minute {
		h.retryAfter(5 * time.Minute)
		if pr := h.pr(2); pr.Attempts != 0 {
			t.Fatalf("attempts %d within %s, want none", pr.Attempts, reloadQuitWaitFor)
		}
	}
	h.retryAfter(5 * time.Minute)
	pr := h.pr(2)
	if pr.Attempts != 1 || !strings.Contains(deref(pr.LastError), "it did not quit the hard way either") ||
		!strings.Contains(deref(pr.LastError), "; quit it in its pane (last: ") {
		t.Fatalf("attempts %d, last error %q: want it charged in plain words after %s", pr.Attempts, deref(pr.LastError), reloadQuitWaitFor)
	}
}

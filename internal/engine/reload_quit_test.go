package engine

import (
	"fmt"
	"path/filepath"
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
	return reloadQuitPRHard(t, err, nil)
}

// reloadQuitPRHard is reloadQuitPR with each hard quit failing with hard
// (nil: it takes).
func reloadQuitPRHard(t *testing.T, err, hard error) *harness {
	t.Helper()
	return reloadQuitPRSet(t, err, func(h *harness) { h.ag.quitHardErr = hard })
}

// reloadQuitPRSet is reloadQuitPR with set run on the fake agents first,
// under their lock.
func reloadQuitPRSet(t *testing.T, err error, set func(h *harness)) *harness {
	t.Helper()
	h := newHarness(t)
	h.ag.mu.Lock()
	set(h)
	h.ag.mu.Unlock()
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
	terms := h.ag.terms()
	if len(terms) == 0 || slices.ContainsFunc(terms, func(t agents.ForceTerms) bool { return t.DraftDir != draftsOf(h) }) {
		t.Fatalf("hard quit terms %+v, want the drafts folder %s", terms, draftsOf(h))
	}
}

// draftsOf is PR #2's drafts folder, in its report folder.
func draftsOf(h *harness) string {
	return filepath.Join(h.d.Layout.PRReviews("talkable", "talkable", 2), "drafts")
}

// stayedAfterKeys is the plain quit of an agent still in its pane after its
// keys, which the hard quit takes at once.
func stayedAfterKeys() error {
	return fmt.Errorf("agents: quit session 1: %w: %w", agents.ErrBusy,
		fmt.Errorf("herdr pane p9: shell not idle after 10s (foreground: 2.1.340): %w", herdr.ErrTimeout))
}

// A session that was out of the way by the time the hard quit read its row
// again (retired since: ForceOutcome.Forced false, nothing done) is no hard
// quit: the round goes on uncharged, the wait ends, and no
// round.project_reload_quit_hard event claims one. Before, that event said
// the session quit the hard way.
func TestASessionRetiredBeforeItsHardQuitIsNoHardQuit(t *testing.T) {
	h := reloadQuitPRSet(t, stayedAfterKeys(), func(h *harness) {
		h.ag.hardOutcome = func(s store.Session) (agents.ForceOutcome, error) { // another path retired it
			return agents.ForceOutcome{}, h.st.TransitionSession(h.ctx, s.ID, []string{store.SessionLive}, store.SessionParked, nil)
		}
	})
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d, want the re-review on b2", n)
	}
	if pr := h.pr(2); pr.Attempts != 0 {
		t.Fatalf("attempts = %d, want none charged", pr.Attempts)
	}
	if evs := approvalEvents(t, h, 2, "round.project_reload_quit_hard"); len(evs) != 0 {
		t.Fatalf("hard quit events = %+v, want none: no hard quit ran", evs)
	}
	if v, ok := h.getKV(kvPRReloadQuit(h.pr(2).ID)); ok {
		t.Fatalf("wait %s left behind", v)
	}
}

// A hard quit that could not start (ErrBusy, ForceOutcome.Forced false: its
// session's row could not be read again, or another process group led its
// pane at its first ctrl+c) waits uncharged in words that say no key went,
// with no hard quit reported, and the next try goes on. Before, the failed
// read was charged, and a first key that another group's lead refused was
// told as a hard quit that went and did not take.
func TestAHardQuitThatCouldNotStartWaitsUncharged(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range []struct {
		name string
		err  error
	}{
		{"its row could not be read again", fmt.Errorf("agents: quit session 1: read it again before its hard quit, no key sent: database is locked: %w", agents.ErrBusy)},
		{"another group led its pane", fmt.Errorf("agents: quit session 1: pane p9 no longer shows claude-review's agent (pid 7311) leading its foreground at its ctrl+c, no key sent (process 7311 does not lead its foreground (8200 does)): %w; its pane showed no idle shell within 1s", agents.ErrBusy)},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := reloadQuitPRSet(t, stayedAfterKeys(), func(h *harness) {
				h.ag.hardOutcome = func(store.Session) (agents.ForceOutcome, error) { return agents.ForceOutcome{}, c.err }
			})
			waitingUncharged(t, h, "magnum could not start its hard quit and sent no key")
			if last := deref(h.pr(2).LastError); strings.Contains(last, "it did not quit the hard way either") {
				t.Fatalf("last error %q tells a hard quit that went", last)
			}
			if evs := approvalEvents(t, h, 2, "round.project_reload_quit_hard"); len(evs) != 0 {
				t.Fatalf("hard quit events = %+v, want none: no key went", evs)
			}
			h.ag.mu.Lock()
			h.ag.hardOutcome = nil
			h.ag.mu.Unlock()
			h.retryAfter(busyRetry)
			proceeded(t, h)
		})
	}
}

// A hard quit that could not start after a refused streak (a look that sent
// no key, over reloadQuitHardAfter) keeps that streak, its start and its
// tries: the next try goes on the hard way again. Before, the failed start
// began a held streak of its own, and the hard quit came only once a new
// refused streak lasted reloadQuitHardAfter again.
func TestAHardQuitThatCouldNotStartKeepsTheRefusedStreak(t *testing.T) {
	readFailed := fmt.Errorf("agents: quit session 1: read it again before its hard quit, no key sent: database is locked: %w", agents.ErrBusy)
	h := reloadQuitPRSet(t, &agents.QuitLookError{SessionID: 1, Cause: agents.LookUnproven,
		What: "pane p9 has no hook of claude-review's agent naming its conversation", When: "before its ctrl+c, no key sent"},
		func(h *harness) {
			h.ag.hardOutcome = func(store.Session) (agents.ForceOutcome, error) { return agents.ForceOutcome{}, readFailed }
		})
	h.retryAfter(busyRetry)
	h.retryAfter(busyRetry)
	h.retryAfter(reloadQuitHardAfter - 2*busyRetry)
	if n := len(h.ag.terms()); n != 1 {
		t.Fatalf("hard quits = %d, want one once the refusal lasted %s", n, reloadQuitHardAfter)
	}
	waitingUncharged(t, h, "magnum could not start its hard quit and sent no key")
	h.retryAfter(busyRetry)
	if n := len(h.ag.terms()); n != 2 {
		t.Fatalf("hard quits = %d, want the next try to go on the hard way again (last error %q)", n, deref(h.pr(2).LastError))
	}
}

// A draft the hard quit saved is toasted whatever its try then returned:
// its first ctrl+c cleared the text, its look again refused the next key,
// and the try waits; the next try takes with no draft of its own, and the
// toast stays one. Before, only a try that saved a draft and took toasted,
// so that file was never toasted, though the README says it is.
func TestADraftSavedByAHardQuitThatWaitedIsToasted(t *testing.T) {
	stopped := &agents.QuitLookError{SessionID: 1, Cause: agents.LookNotIdle, What: "claude-review is working",
		When: "before its second ctrl+c, no more keys sent"}
	var draft string
	h := reloadQuitPRSet(t, stayedAfterKeys(), func(h *harness) {
		draft = filepath.Join(draftsOf(h), "claude-review-"+fakeDraftAt+".txt")
		h.ag.hardOutcome = func(store.Session) (agents.ForceOutcome, error) {
			return agents.ForceOutcome{Forced: true, Draft: draft}, stopped
		}
	})
	waitingUncharged(t, h, draft)
	h.flush()
	if toasts := toastsWith(h, draft); len(toasts) != 1 {
		t.Fatalf("toasts %q, want one naming the draft %s while the quit waits", h.nh.shown(), draft)
	}
	h.ag.mu.Lock()
	h.ag.hardOutcome = nil
	h.ag.mu.Unlock()
	h.retryAfter(busyRetry)
	proceeded(t, h)
	h.flush()
	if toasts := toastsWith(h, draft); len(toasts) != 1 {
		t.Fatalf("toasts %q, want still one naming the draft %s", h.nh.shown(), draft)
	}
}

// A hard quit that saved the composer's text and then could not go on
// passes that file on to the next hard quit of the same text
// (ForceTerms.Draft), so agents saves no second copy: one draft and one
// toast per text, whatever the number of tries. Before, each try saved a
// copy of its own.
func TestAHardQuitPassesItsDraftOnToTheNextTryOfTheSameText(t *testing.T) {
	held := &agents.QuitLookError{SessionID: 1, Cause: agents.LookComposer, What: "claude-review's composer is not bare",
		When: "before its ctrl+c, no key sent", Digest: "d1"}
	refused := fmt.Errorf("agents: quit session 1: pane p9 no longer shows claude-review's agent (pid 7311) leading its foreground at its ctrl+c, no key sent: %w; its pane showed no idle shell within 1s", agents.ErrBusy)
	var draft string
	h := reloadQuitPRSet(t, held, func(h *harness) {
		draft = filepath.Join(draftsOf(h), "claude-review-"+fakeDraftAt+".txt")
		h.ag.hardOutcome = func(store.Session) (agents.ForceOutcome, error) {
			return agents.ForceOutcome{Draft: draft}, refused
		}
	})
	stay := h.cfg.Daemon.HumanCooldown.Duration
	for range int(stay/busyRetry) + 4 {
		if len(h.ag.terms()) >= 2 {
			break
		}
		h.retryAfter(busyRetry)
	}
	terms := h.ag.terms()
	if len(terms) < 2 || terms[0].Draft != "" || terms[1].Composer != "d1" || terms[1].Draft != draft {
		t.Fatalf("hard quit terms %+v, want the second of d1 to name the first's draft %s", terms, draft)
	}
	h.flush()
	if toasts := toastsWith(h, draft); len(toasts) != 1 {
		t.Fatalf("toasts %q, want one naming the draft %s", h.nh.shown(), draft)
	}
}

// A draft that the next hard quit of the same text reuses is toasted once:
// a try whose draft is the one the wait already names shows no toast again.
// Before, each try toasted it again, shown again once the toasts' dedupe
// window (10 minutes) passed.
func TestAReusedDraftIsToastedOnce(t *testing.T) {
	held := &agents.QuitLookError{SessionID: 1, Cause: agents.LookComposer, What: "claude-review's composer is not bare",
		When: "before its ctrl+c, no key sent", Digest: "d1"}
	refused := fmt.Errorf("agents: quit session 1: pane p9 no longer shows claude-review's agent (pid 7311) leading its foreground at its ctrl+c, no key sent: %w; its pane showed no idle shell within 1s", agents.ErrBusy)
	var draft string
	h := reloadQuitPRSet(t, held, func(h *harness) {
		draft = filepath.Join(draftsOf(h), "claude-review-"+fakeDraftAt+".txt")
		h.ag.hardOutcome = func(store.Session) (agents.ForceOutcome, error) {
			return agents.ForceOutcome{Draft: draft}, refused
		}
	})
	stay := h.cfg.Daemon.HumanCooldown.Duration
	for range int(stay/busyRetry) + 2 {
		if len(h.ag.terms()) > 0 {
			break
		}
		h.retryAfter(busyRetry)
	}
	h.flush()
	for range 2 {
		h.retryAfter(11 * time.Minute) // past the toasts' dedupe window
		h.flush()
	}
	if n := len(h.ag.terms()); n < 3 {
		t.Fatalf("hard quits = %d, want 3 or more", n)
	}
	if toasts := toastsWith(h, draft); len(toasts) != 1 {
		t.Fatalf("toasts %q, want one naming the draft %s", h.nh.shown(), draft)
	}
}

// A hard quit whose look again before its second ctrl+c or its exit keys
// refused (its agent at work after the first, a dialog, text typed in its
// composer, another group leading the pane: agents' relookAt,
// ForceOutcome.Forced true) waits uncharged in words that say its ctrl+c
// went and no more keys did. Before, no such look ran.
func TestAHardQuitStoppedBeforeItsSecondCtrlCSaysItsFirstWent(t *testing.T) {
	stopped := &agents.QuitLookError{SessionID: 1, Cause: agents.LookNotIdle, What: "claude-review is working",
		When: "before its second ctrl+c, no more keys sent"}
	h := reloadQuitPRSet(t, stayedAfterKeys(), func(h *harness) {
		h.ag.hardOutcome = func(store.Session) (agents.ForceOutcome, error) { return agents.ForceOutcome{Forced: true}, stopped }
	})
	waitingUncharged(t, h, "magnum looked again after the hard quit's ctrl+c and sent no more keys")
	if evs := approvalEvents(t, h, 2, "round.project_reload_quit_hard"); len(evs) != 0 {
		t.Fatalf("hard quit events = %+v, want none: it did not take", evs)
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
	if terms := h.ag.terms(); terms[0].Composer != "" {
		t.Fatalf("hard quit terms %+v, want no composer text allowed", terms)
	}
}

// A look before the quit's keys that sent none because nothing proves the
// pane runs the session's conversation (no hook of it named its
// conversation, herdr no longer shows it), its agent at rest with no dialog
// and a bare composer (agents' look reads all that first): the setup waits
// uncharged, and once that lasted reloadQuitHardAfter over two tries the
// hard quit takes it and the round goes on. Before, each try was charged.
func TestALookThatSentNoKeyWaitsUnchargedThenTheHardQuitTakesIt(t *testing.T) {
	storetest.Parallel(t)
	for _, what := range []string{
		"pane p9 has no hook of claude-review's agent naming its conversation",
		"pane p9 no longer shows claude-review's conversation",
	} {
		t.Run(what, func(t *testing.T) {
			h := reloadQuitPR(t, &agents.QuitLookError{SessionID: 1, Cause: agents.LookUnproven, What: what, When: "before its ctrl+c, no key sent"})
			waitingUncharged(t, h, "its look before the keys sent none")
			waitingUncharged(t, h, what)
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
	if terms := h.ag.terms(); terms[0].Composer != "d1" {
		t.Fatalf("hard quit terms %+v, want the text of digest d1 allowed", terms)
	}
	draft := filepath.Join(draftsOf(h), "claude-review-"+fakeDraftAt+".txt")
	if evs := approvalEvents(t, h, 2, "round.project_reload_quit_hard"); !strings.Contains(evs[0].Message, draft) {
		t.Fatalf("event %q, want it to name the draft %s", evs[0].Message, draft)
	}
	h.flush()
	if toasts := toastsWith(h, draft); len(toasts) != 1 {
		t.Fatalf("toasts %q, want one naming the draft %s", h.nh.shown(), draft)
	}
}

// Text the hard quit's own look found changed (another digest than the one
// it was allowed to clear) is someone typing: nothing is cleared, and the
// text must stay human_cooldown again from then, the setup waiting
// uncharged.
func TestAComposerThatChangedRightBeforeTheHardQuitWaitsAgain(t *testing.T) {
	held := func(digest string) error {
		return &agents.QuitLookError{SessionID: 1, Cause: agents.LookComposer, What: "claude-review's composer is not bare",
			When: "before its ctrl+c, no key sent", Digest: digest}
	}
	h := reloadQuitPR(t, held("d1"))
	h.ag.mu.Lock()
	h.ag.quitHardErr = fmt.Errorf("agents: quit session 1: %w", &agents.QuitLookError{SessionID: 1, Cause: agents.LookComposer,
		What: "claude-review's composer is not bare", When: "right before its hard quit, no key sent", Digest: "d2"})
	h.ag.mu.Unlock()
	stay := h.cfg.Daemon.HumanCooldown.Duration
	for range int(stay/busyRetry) + 2 {
		if h.quitCalls("quit_hard") > 0 {
			break
		}
		h.retryAfter(busyRetry)
	}
	if n := h.quitCalls("quit_hard"); n != 1 {
		t.Fatalf("hard quits = %d, want one once d1 stayed %s", n, stay)
	}
	changed := h.clock.Now()
	h.setQuitErr(held("d2"))
	for h.clock.Now().Sub(changed) < stay-busyRetry {
		h.retryAfter(busyRetry)
		if pr := h.pr(2); pr.Attempts != 0 || !strings.Contains(deref(pr.LastError), "its composer holds text, the same since") {
			t.Fatalf("attempts %d, last error %q: want an uncharged wait for d2", pr.Attempts, deref(pr.LastError))
		}
	}
	if n := h.quitCalls("quit_hard"); n != 1 {
		t.Fatalf("hard quits = %d within %s of the change, want none after the first", n, stay)
	}
}

// A hard quit whose own look, right before its first key, refused (a
// person's program in the pane after the agent quit, an agent at work, a
// dialog, a screen it cannot read) waits uncharged as a quit nothing
// forces, in words that say magnum looked again; and when it already saved
// the composer's text, every word of the wait names that file.
func TestAHardQuitItsOwnLookRefusedWaitsAndNamesItsDraft(t *testing.T) {
	storetest.Parallel(t)
	stayed := fmt.Errorf("agents: quit session 1: %w: %w", agents.ErrBusy,
		fmt.Errorf("herdr pane p9: shell not idle after 10s (foreground: 2.1.340): %w", herdr.ErrTimeout))
	for _, c := range []struct {
		name  string
		quit  error // the plain quit's failure
		hard  error // the hard quit's
		draft bool  // whether the hard quit saved a draft
		want  string
	}{
		{"a person's program", stayed, &agents.QuitLookError{SessionID: 1, Cause: agents.LookNoAgent,
			What: "pane p9 runs no claude program in its foreground", When: "right before its hard quit, no key sent"}, false,
			"magnum looked again right before the hard quit and sent no key"},
		{"a dialog after the draft was saved", &agents.QuitLookError{SessionID: 1, Cause: agents.LookComposer,
			What: "claude-review's composer is not bare", When: "before its ctrl+c, no key sent", Digest: "d1"},
			fmt.Errorf("agents: quit session 1: %w: %w; claude-review shows a dialog at its exit keys, no exit keys sent", agents.ErrBusy, herdr.ErrTimeout),
			true, "it did not quit the hard way either"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := reloadQuitPRHard(t, c.quit, c.hard)
			for range 20 {
				if h.quitCalls("quit_hard") > 0 {
					break
				}
				h.retryAfter(busyRetry)
			}
			pr := h.pr(2)
			if n := h.quitCalls("quit_hard"); n != 1 || pr.Attempts != 0 || !strings.Contains(deref(pr.LastError), c.want) {
				t.Fatalf("hard quits %d, attempts %d, last error %q: want one, refused, uncharged, saying %q", n, pr.Attempts, deref(pr.LastError), c.want)
			}
			draft := filepath.Join(draftsOf(h), "claude-review-"+fakeDraftAt+".txt")
			if named := strings.Contains(deref(pr.LastError), draft); named != c.draft {
				t.Fatalf("last error %q names the draft: %t, want %t", deref(pr.LastError), named, c.draft)
			}
			if !c.draft {
				return
			}
			begun := h.clock.Now()
			for h.clock.Now().Sub(begun) < reloadQuitWaitFor {
				h.retryAfter(5 * time.Minute)
			}
			if pr := h.pr(2); pr.Attempts == 0 || !strings.Contains(deref(pr.LastError), draft) {
				t.Fatalf("attempts %d, last error %q: want a charged try that still names the draft %s", pr.Attempts, deref(pr.LastError), draft)
			}
		})
	}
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

// Someone who sent a prompt in the PR's panes keeps the hard quit away: a
// refusal the hard quit would take after reloadQuitHardAfter waits
// instead, as long as someone sent one within human_cooldown
// (human_active_at, which a prompt magnum did not send sets; typing alone
// does not).
func TestSomeoneWhoSentAPromptKeepsTheHardQuitAway(t *testing.T) {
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
	waitingUncharged(t, h, "someone sent a prompt in this PR's panes within human_cooldown")
}

// A look that found the agent not at rest (at work, blocked, a status
// unknown), no agent of the session's kind leading its pane (another
// program, maybe a person's), a screen it cannot read or a dialog on it,
// and a refusal that is no look's, is never forced: the setup waits
// uncharged for reloadQuitWaitFor, then each try is charged in plain words,
// and the PR needs attention after its attempts, as before but no longer
// within three minutes.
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
		{"no agent of its kind", &agents.QuitLookError{SessionID: 1, Cause: agents.LookNoAgent, What: "pane p9 runs no claude agent",
			When: "before its ctrl+c, no key sent"}, "its pane does not show its agent", "see what runs in its pane and quit it there"},
		{"a screen it cannot read", &agents.QuitLookError{SessionID: 1, Cause: agents.LookUnreadable,
			What: "claude-review's screen is unreadable (herdr request timed out)", When: "before its ctrl+c, no key sent"},
			"its screen cannot be read", "quit it in its pane"},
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

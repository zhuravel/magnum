package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// blockedPR2 leaves PR #2 in needs_attention: its judge is blocked.
func (h *harness) blockedPR2() store.PR {
	h.t.Helper()
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeBlocked, Round: 1, Error: "x"}, nil
	}
	h.reviewedPRExpect(2, "b1", store.PRNeedsAttention)
	return h.pr(2)
}

// What stands without a record of its own (raised by an older build, while
// no phone was set, or by the factory) is owed to the phone too, after the
// nudge job's minute, also while no job says it sends, and never again
// before the next step when the job told of it already.
func TestAStandingCauseWithNoRecordReachesThePhone(t *testing.T) {
	storetest.Parallel(t)
	for name, c := range map[string]struct {
		raise func(h *harness)
		end   func(h *harness)
		key   string
		words string
	}{
		"login": {func(h *harness) {
			h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired)})
		}, func(h *harness) { h.e.clearToolPause(h.ctx, "claude") }, "pause:claude", "log in to claude: its login expired at "},
		"hooks": {func(h *harness) {
			h.e.setKV(h.ctx, store.KVToolPausedReason("codex"), HooksReviewPauseReason)
			h.e.toolPauseForTest(h.ctx, "codex")
		}, func(h *harness) { h.e.clearToolPause(h.ctx, "codex") }, "pause:codex", "codex"},
		"leak": {func(h *harness) { h.e.setKV(h.ctx, store.KVWatchPaused("talkable"), "identity leak on x") },
			func(h *harness) { h.e.delKV(h.ctx, store.KVWatchPaused("talkable")) }, "pause:watch:talkable", "its watch is paused"},
		"blocked PR": {func(h *harness) { h.blockedPR2() }, nil, "talkable/talkable#2", "needs you: its judge is blocked"},
		"the factory's attention": {func(h *harness) {
			h.reviewedPR(2, "b1")
			factoryOwns(h)
			if r := factoryRaise(h); r.State != store.RequestDone {
				h.t.Fatalf("the raise: %s %q", r.State, deref(r.Result))
			}
		}, nil, "talkable/talkable#2", "needs you: its fixer waits for you"},
	} {
		for _, job := range []string{"dead", "at work", "told of it"} {
			t.Run(name+", the job "+job, func(t *testing.T) {
				h := newHarness(t)
				h.e.cfg.Nudge.QuietHours = ""
				c.raise(h)
				h.settle()
				pushed := h.phone()
				h.clock.Add(time.Minute)
				switch job {
				case "dead": // or not claimed yet: both just started
					h.phoneAt(pushed, time.Second, 0)
					h.phoneAt(pushed, 58*time.Second, 0)
					h.phoneAt(pushed, 2*time.Second, 1)
					if got := pushed(); len(got) == 1 && !strings.Contains(got[0], c.words) {
						t.Errorf("said %q, want %q", got[0], c.words)
					}
					h.phoneAt(pushed, time.Second, 1)
				case "at work":
					h.nudgeJob(0, true)
					h.phoneAt(pushed, time.Second, 0)
					h.phoneAt(pushed, 30*time.Second, 0)
					h.phoneAt(pushed, 31*time.Second, 1)
				case "told of it":
					if err := h.st.RecordPhoneTries(h.ctx, []store.PhoneTry{{Alert: "x", Key: c.key, Try: 1, Result: "accepted"}}, false); err != nil {
						t.Fatal(err)
					}
					h.clock.Add(5 * time.Minute)
					h.phoneAt(pushed, time.Second, 0)
				}
				if c.end == nil {
					return
				}
				c.end(h)
				h.phoneAt(pushed, 5*time.Hour, len(pushed())) // an ended cause is owed to nobody
			})
		}
	}
}

// The list leaves out a PR whose fixer works or waits in line, so the daemon
// holds its message while one of the three records says so, but not on a
// record that does not read; once the hold ends, the nudge job has its
// minute again.
func TestAPRWhoseFixerWorksIsHeldNotEnded(t *testing.T) {
	storetest.Parallel(t)
	kv := func(key func(int64) string, v string) func(*harness, store.PR, *fakeLease) {
		return func(h *harness, pr store.PR, _ *fakeLease) { h.e.setKV(h.ctx, key(pr.ID), v) }
	}
	lease := func(l FixLease, err error) func(*harness, store.PR, *fakeLease) {
		return func(h *harness, _ store.PR, f *fakeLease) { factoryOwns(h); f.set(l, err) }
	}
	for name, c := range map[string]struct {
		set   func(*harness, store.PR, *fakeLease)
		muted bool
		held  bool
	}{
		"magnum's fixer works":          {kv(KVPRFix, `{"phase":"fixing"}`), false, true},
		"its loop waits for a review":   {kv(KVPRFix, `{"phase":"reviewing"}`), false, false},
		"its loop does not read":        {kv(KVPRFix, `{`), false, false},
		"a fix in line":                 {kv(KVPRFixHeld, `{"by":"zhuravel"}`), false, true},
		"autofix in line":               {kv(KVPRFixHeld, `{"by":"autofix"}`), false, true},
		"autofix in line on a muted PR": {kv(KVPRFixHeld, `{"by":"autofix"}`), true, false},
		"autofix in line, fixes off": {func(h *harness, pr store.PR, _ *fakeLease) {
			h.e.setKV(h.ctx, KVPRFixHeld(pr.ID), `{"by":"autofix"}`)
			h.e.setKV(h.ctx, KVPRFixOff(pr.ID), "1")
		}, false, false},
		"the factory's fixer works": {lease(FixLease{Fixing: true, Phase: FixPhaseFixing}, nil), false, true},
		"the factory's fix in line": {lease(FixLease{Queued: true}, nil), false, true},
		"held before the handover": {func(h *harness, pr store.PR, f *fakeLease) {
			h.e.setKV(h.ctx, KVPRFixHeld(pr.ID), `{"by":"autofix"}`)
			lease(FixLease{}, nil)(h, pr, f)
		}, false, false},
		"the factory's fixer does not": {lease(FixLease{}, nil), false, false},
		"its lease does not read":      {lease(FixLease{Fixing: true}, errors.New("no")), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeLease{}
			h := newHarness(t, func(h *harness) { h.d.FixLeaseOf = f.reader(h.clock.Now) })
			pr := h.blockedPR2()
			c.set(h, pr, f)
			if c.muted {
				if _, err := h.st.DB().ExecContext(h.ctx, "UPDATE prs SET muted = 1 WHERE id = ?", pr.ID); err != nil {
					t.Fatal(err)
				}
			}
			pushed := h.phone()
			if !c.held {
				h.phoneAt(pushed, time.Second, 0)
				h.phoneAt(pushed, time.Minute, 1)
				return
			}
			h.phoneAt(pushed, time.Second, 0)
			h.phoneAt(pushed, 10*time.Minute, 0)
			h.nudgeJob(0, true)
			h.e.delKV(h.ctx, KVPRFix(pr.ID), KVPRFixHeld(pr.ID))
			f.set(FixLease{}, nil)
			h.phoneAt(pushed, time.Second, 0)
			h.phoneAt(pushed, 30*time.Second, 0)
			h.phoneAt(pushed, 31*time.Second, 1)
		})
	}
}

// A fixer's call while its PR waits for the re-review is on no list, so only
// the daemon can tell of it: it does, though the PR is not in
// needs_attention.
func TestAFixersCallDuringTheReReviewIsTold(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	pushed := h.phone()
	h.nudgeJob(0, true)
	h.e.mustAct(h.ctx, phonePR("talkable/talkable", pr, attention.KindFix), "k", "T", "b", 0)
	h.phoneAt(pushed, 30*time.Second, 0)
	h.phoneAt(pushed, 31*time.Second, 1)
	h.phoneAt(pushed, 2*time.Hour, 1) // told once
}

// The first message left to the nudge job does not wait for a tick: a timer
// looks at it after the job's minute. It sends nothing the tick sent, and
// nothing once the daemon stops.
func TestATimerLooksAtTheMessageLeftToTheJob(t *testing.T) {
	storetest.Parallel(t)
	for _, name := range []string{"timer", "tick first", "stopped", "ended"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			pushed := h.phone()
			h.nudgeJob(0, true)
			var waits []time.Duration
			var fire func()
			stopped := false
			h.e.phoneAfter = func(d time.Duration, f func()) (stop func() bool) {
				waits, fire = append(waits, d), f
				return func() bool { stopped = true; return true }
			}
			h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired)})
			h.phoneAt(pushed, 20*time.Second, 0) // a tick between starts no second timer
			if len(waits) != 1 || waits[0] != phoneTakeover {
				t.Fatalf("timers %v, want one of %v", waits, phoneTakeover)
			}
			want := 1
			h.clock.Add(40 * time.Second)
			switch name {
			case "tick first":
				h.phoneAt(pushed, 0, 1)
			case "stopped":
				h.e.stopToasts()
				if want = 0; !stopped {
					t.Error("the stop leaves the timer")
				}
			case "ended":
				want = 0
				h.e.clearToolPause(h.ctx, "claude")
			}
			fire()
			h.wantPushes(pushed, "after the timer", want)
			if name != "stopped" {
				h.phoneAt(pushed, time.Second, want)
			}
		})
	}
}

// A stall's message that waits for its next tries does not hold the
// daemon's stop.
func TestAStallsWaitEndsWithTheDaemon(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	h.phone()
	h.phoneErr = &execx.ExitError{Code: 1}
	waiting := make(chan struct{}, 9)
	h.e.d.Notifier.Sleep = func(ctx context.Context, _ time.Duration) error {
		waiting <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	h.e.toastWait = time.Minute
	h.e.stallOnPhone()
	<-waiting
	done := make(chan struct{})
	go func() { h.e.stopToasts(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		h.e.toastStop()
		t.Error("the stop waits for the stall's message")
	}
}

// A stuck PR that is no longer open on GitHub waits on nobody, as in the
// list.
func TestAMergedPRIsOwedToNobody(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	pushed := h.phone()
	h.nudgeJob(0, true)
	pr := h.blockedPR2()
	if _, err := h.st.DB().ExecContext(h.ctx, "UPDATE prs SET gh_state = 'MERGED' WHERE id = ?", pr.ID); err != nil {
		t.Fatal(err)
	}
	h.phoneAt(pushed, 2*time.Minute, 0)
}

// The daemon that sends in the job's place follows the job's schedule for
// stuck PRs: all in one message, the new one first, one reminder, then one a
// day. A refused message is tried again as one.
func TestTheDaemonTellsOfAllStuckPRsInOneMessage(t *testing.T) {
	h := newHarness(t)
	h.e.cfg.Nudge.QuietHours = ""
	first := h.blockedPR2()
	stick := func(n int) { h.stickPR(first, n) }
	stick(3)
	pushed := h.phone()
	h.phoneErr = &execx.ExitError{Code: 1}
	h.phoneAt(pushed, time.Second, 0)
	h.phoneAt(pushed, time.Minute, 1)
	h.phoneErr = nil
	h.phoneAt(pushed, time.Minute, 2)
	h.phoneAt(pushed, 30*time.Minute, 2)
	stick(4)
	h.phoneAt(pushed, time.Second, 2)
	h.phoneAt(pushed, time.Minute, 3)
	h.phoneAt(pushed, 59*time.Minute, 3)
	h.phoneAt(pushed, time.Minute, 4)
	h.phoneAt(pushed, 23*time.Hour, 4)
	h.phoneAt(pushed, time.Hour, 5)
	h.phoneAt(pushed, time.Hour, 5)
	got := pushed()
	if want := "Magnum: 2 need you | talkable#2 needs you: its judge is blocked; talkable#3 needs you: an agent of its last round is stuck; "; !strings.HasPrefix(got[1], want) {
		t.Errorf("the first: %q, want %q", got[1], want)
	}
	if want := "Magnum: 3 need you | talkable#4 needs you: "; !strings.HasPrefix(got[2], want) {
		t.Errorf("the new one: %q, want %q", got[2], want)
	}
}

// Only the row the daemon made itself waits without a job: a pause that is
// raised again later goes out at once.
func TestARaiseAfterAnOwedAlertGoesAtOnce(t *testing.T) {
	h := newHarness(t)
	h.e.cfg.Nudge.QuietHours = ""
	pause := func() {
		h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired)})
	}
	pause()
	h.settle()
	pushed := h.phone()
	h.phoneAt(pushed, time.Second, 0)
	h.phoneAt(pushed, time.Minute, 1)
	h.e.clearToolPause(h.ctx, "claude")
	h.phoneAt(pushed, time.Second, 1)
	h.clock.Add(2 * time.Hour)
	pause()
	h.wantPushes(pushed, "raised again", 2)
}

// Also from the daemon in the job's place: the day's wait comes only after a
// reminder the phone got since the last news of the PR. Its return and the
// end of a fixer's hold are news, a refused reminder is none, and the first
// message about a PR stuck for days is not its reminder.
func TestTheDaemonWaitsADayOnlyAfterAStuckPRsReminder(t *testing.T) {
	storetest.Parallel(t)
	for name, c := range map[string]struct {
		age  time.Duration
		at   map[int]func(h *harness, pr store.PR, f *fakeLease) // by minute
		want []int                                               // the accepted messages, in minutes
	}{
		"it comes back": {0, map[int]func(*harness, store.PR, *fakeLease){
			65: func(h *harness, pr store.PR, _ *fakeLease) { h.setState(pr, store.PRReviewed) },
			90: func(h *harness, pr store.PR, _ *fakeLease) { h.setState(pr, store.PRNeedsAttention) },
		}, []int{1, 61, 121, 181, 1621}},
		"a fixer had it": {0, map[int]func(*harness, store.PR, *fakeLease){
			65:  func(_ *harness, _ store.PR, f *fakeLease) { f.set(FixLease{Fixing: true, Phase: FixPhaseFixing}, nil) },
			245: func(_ *harness, _ store.PR, f *fakeLease) { f.set(FixLease{}, nil) },
		}, []int{1, 61, 245, 305, 1745}},
		"its reminder is refused": {0, map[int]func(*harness, store.PR, *fakeLease){
			50: func(h *harness, _ store.PR, _ *fakeLease) { h.phoneErr = &execx.ExitError{Code: 1} },
			70: func(h *harness, _ store.PR, _ *fakeLease) { h.phoneErr = nil },
		}, []int{1, 125, 1565}},
		"stuck for days": {72 * time.Hour, nil, []int{1, 61, 1501}},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeLease{}
			h := newHarness(t, func(h *harness) { h.d.FixLeaseOf = f.reader(h.clock.Now) })
			h.e.cfg.Nudge.QuietHours = ""
			// The loop below looks every minute itself: a real minute's timer
			// would fire into its settle on a busy machine.
			h.e.phoneAfter = func(time.Duration, func()) (stop func() bool) { return func() bool { return true } }
			pr := h.blockedPR2()
			factoryOwns(h)
			h.settle()
			h.clock.Add(c.age)
			pushed := h.phone()
			var got []int
			n := 0
			for minute := range 1751 {
				if do := c.at[minute]; do != nil {
					do(h, pr, f)
				}
				h.e.sendPhone(h.ctx)
				if all := pushed(); len(all) > n {
					n = len(all)
					if h.phoneErr == nil {
						got = append(got, minute)
					}
				}
				h.clock.Add(time.Minute)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("messages at the minutes %v, want %v", got, c.want)
			}
		})
	}
}

// setState moves pr to state, as a round of its own does.
func (h *harness) setState(pr store.PR, state string) {
	h.t.Helper()
	if _, err := h.st.DB().ExecContext(h.ctx, "UPDATE prs SET state = ? WHERE id = ?", state, pr.ID); err != nil {
		h.t.Fatal(err)
	}
}

// stickPR adds PR n, stuck, to the repository of first.
func (h *harness) stickPR(first store.PR, n int) {
	h.t.Helper()
	up, err := h.st.UpsertPRFromGitHub(h.ctx, store.GitHubPR{RepoID: first.RepoID, NodeID: fmt.Sprintf("PR_%d", n), Number: n, HeadSHA: "c1",
		URL: fmt.Sprintf("https://github.com/talkable/talkable/pull/%d", n), GHState: store.GHOpen, InitialState: store.PRNeedsAttention, Identity: first.Identity})
	if err != nil {
		h.t.Fatal(err)
	}
	h.e.setKV(h.ctx, KVPRAttention(up.PR.ID), attention.KindAgentBusy)
}

// The daemon's next message names the stuck PRs its last one left out.
func TestTheDaemonNamesEveryStuckPRInTurn(t *testing.T) {
	h := newHarness(t)
	h.e.cfg.Nudge.QuietHours = ""
	first := h.blockedPR2()
	for n := 3; n <= 7; n++ {
		h.stickPR(first, n)
	}
	pushed := h.phone()
	h.phoneAt(pushed, time.Second, 0)
	h.phoneAt(pushed, time.Minute, 1)
	h.phoneAt(pushed, time.Hour, 2)
	got := strings.Join(pushed(), "\n")
	for n := 2; n <= 7; n++ {
		if c := strings.Count(got, fmt.Sprintf("talkable#%d ", n)); c != 1 {
			t.Errorf("#%d is named %d times, want once in:\n%s", n, c, got)
		}
	}
}

package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/usage"
)

// newClaudeLoginHarness is a harness whose Claude login is fl's (no
// .claude.json until set), and whose ResumeID answers the parked sessions'
// ids as agents does.
func newClaudeLoginHarness(t *testing.T) (*harness, *fakeLogin) {
	t.Helper()
	fl := &fakeLogin{err: usage.ErrNoClaudeLogin}
	h := newHarness(t, func(h *harness) { h.d.ClaudeLogin = func() (usage.Login, error) { return fl.read("") } })
	h.ag.resumeParked = true
	return h, fl
}

// claudeSessions are the live Claude sessions of the PR, by role.
func claudeSessions(h *harness, prID int64) []store.Session {
	h.t.Helper()
	var out []store.Session
	for _, role := range []string{"claude-review", "claude-simplify"} {
		out = append(out, h.liveSessionOf(prID, role))
	}
	return out
}

// TestAChangedClaudeLoginLiftsTheClaudeUsageLimitPauseAndRestartsOlderSessions:
// the operator switched Claude accounts (clauth) while Claude was paused at
// the old account's usage limit, days from its reset, and #2's Claude
// sessions were live: the pause is lifted, those sessions park (their next
// prompt resumes them in a new process), #2's Codex judge stays live, and
// it is said once (one claude.login_changed event and one toast). The kept
// login is the new fingerprint; the same login read again changes nothing.
func TestAChangedClaudeLoginLiftsTheClaudeUsageLimitPauseAndRestartsOlderSessions(t *testing.T) {
	h, fl := newClaudeLoginHarness(t)
	fl.set(loginOld, time.Time{})
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	claude := claudeSessions(h, pr.ID)
	judge := h.liveSessionOf(pr.ID, store.RoleJudge)
	if v, _ := kvValue(h, KVClaudeLogin); v != loginOld {
		t.Fatalf("kept Claude login %q, want %q", v, loginOld)
	}
	h.e.setToolPause(h.ctx, agents.KindClaude, string(agents.HealthUsageLimit), "You've hit your limit", h.clock.Now().Add(72*time.Hour))

	seen := changeLogin(h, fl, loginNew)
	h.tick()
	h.advance(30 * time.Second)
	h.tick()
	for _, s := range claude {
		if st := h.sessionState(s.ID); st != store.SessionParked {
			t.Fatalf("%s is %s, want parked", s.Role, st)
		}
	}
	if st := h.sessionState(judge.ID); st != store.SessionLive {
		t.Fatalf("the Codex judge is %s, want live", st)
	}
	if _, ok := h.e.toolPause(h.ctx, agents.KindClaude); ok {
		t.Fatal("the old account's usage-limit pause stayed")
	}
	if v, _ := kvValue(h, KVClaudeLogin); v != loginNew {
		t.Fatalf("kept login %q, want %q", v, loginNew)
	}
	if v, _ := kvValue(h, KVClaudeLoginAt); v != store.FormatTime(seen) {
		t.Fatalf("login first seen %q, want %v", v, seen)
	}
	want := "Claude login changed: 2 Claude sessions restart with the new one; the usage-limit pause of claude is lifted"
	if evs := h.events("claude.login_changed"); len(evs) != 1 || evs[0].Message != want {
		t.Fatalf("claude.login_changed events = %+v, want one %q", evs, want)
	}
	if evs := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "agent.restarted"); len(evs) != 1 ||
		!strings.Contains(evs[0].Message, "claude-review (the Claude login changed), claude-simplify (the Claude login changed)") {
		t.Fatalf("agent.restarted events = %+v", evs)
	}
	if _, err := h.e.batch.Flush(h.ctx); err != nil {
		t.Fatal(err)
	}
	if got := toastsWith(h, "Claude login changed"); len(got) != 1 {
		t.Fatalf("toasts %q, want one", h.nh.shown())
	}

	h.advance(time.Minute)
	fl.set(loginNew, time.Time{})
	h.tick()
	if evs := h.events("claude.login_changed"); len(evs) != 1 {
		t.Fatalf("claude.login_changed events = %d after the same login again", len(evs))
	}
}

// TestAnUnchangedClaudeLoginLiftsNothing: the same account read again (a
// token refresh rewrote the credentials, a Claude start rewrote
// .claude.json) keeps the Claude usage-limit pause and the live sessions.
func TestAnUnchangedClaudeLoginLiftsNothing(t *testing.T) {
	h, fl := newClaudeLoginHarness(t)
	fl.set(loginOld, time.Time{})
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	h.e.setToolPause(h.ctx, agents.KindClaude, string(agents.HealthUsageLimit), "You've hit your limit", h.clock.Now().Add(72*time.Hour))
	changeLogin(h, fl, loginOld)
	h.tick()
	if _, ok := h.e.toolPause(h.ctx, agents.KindClaude); !ok {
		t.Fatal("the usage-limit pause was lifted with the same account")
	}
	if n := h.earlyParks(pr.ID); n != 0 {
		t.Fatalf("parked %d times with the same account", n)
	}
	if evs := h.events("claude.login_changed"); len(evs) != 0 {
		t.Fatalf("claude.login_changed with the same account: %+v", evs)
	}
}

// TestTheFirstClaudeLoginReadWithoutASwitchTimeRestartsNothing: a daemon
// that kept no Claude login yet (the build before this one) reads one whose
// credentials file is no symlink (no switch time): it keeps the login and
// leaves every live session and the pause alone. With clauth's symlink
// changed after a session started, that session ran with an older login and
// restarts.
func TestTheFirstClaudeLoginReadWithoutASwitchTimeRestartsNothing(t *testing.T) {
	storetest.Parallel(t)
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%v", linked), func(t *testing.T) {
			h, fl := newClaudeLoginHarness(t)
			pr := h.reviewedPR(2, "b1") // no .claude.json account yet: no login kept
			h.withSessionIDs(pr.ID)
			switched := time.Time{}
			if linked {
				switched = h.clock.Now().Add(time.Minute)
			}
			h.advance(2 * time.Minute)
			fl.set(loginNew, switched)
			h.tick()
			h.advance(30 * time.Second)
			h.tick()
			parks := h.earlyParks(pr.ID)
			if v, _ := kvValue(h, KVClaudeLogin); v != loginNew {
				t.Fatalf("kept login %q, want %q", v, loginNew)
			}
			if !linked {
				if parks != 0 || len(h.events("claude.login_changed")) != 0 {
					t.Fatalf("a first read with no switch time parked %d and said %+v", parks, h.events("claude.login_changed"))
				}
				return
			}
			if parks == 0 || len(h.events("claude.login_changed")) != 1 {
				t.Fatalf("a first read after clauth's switch parked %d and said %+v", parks, h.events("claude.login_changed"))
			}
			if v, _ := kvValue(h, KVClaudeLoginAt); v != store.FormatTime(switched) {
				t.Fatalf("login since %q, want the switch %v", v, switched)
			}
		})
	}
}

// A usage limit that a Claude session started before the current Claude
// login hit is the old account's: Claude is not paused, the session is
// marked for a restart, and one claude.stale_usage_limit event says so.
func TestAStaleClaudeSessionsUsageLimitPausesNoKind(t *testing.T) {
	h, _ := newClaudeLoginHarness(t)
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	s := h.liveSessionOf(pr.ID, "claude-review")
	h.e.setKV(h.ctx, KVClaudeLoginAt, store.FormatTime(s.StartedAt.Add(time.Second)))
	run, err := h.st.CreateRun(h.ctx, store.Run{ID: "run-stale", PRID: pr.ID, Round: 9, Role: s.Role, SessionID: &s.ID, Kind: "rereview",
		TargetSHA: "b1", State: "working"})
	if err != nil {
		t.Fatal(err)
	}
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: agents.KindClaude, Kind: string(agents.HealthUsageLimit), RunID: run.ID,
		Until: h.clock.Now().Add(72 * time.Hour)})
	if _, paused := h.e.toolPause(h.ctx, agents.KindClaude); paused {
		t.Fatal("the old Claude login's usage limit paused claude")
	}
	evs := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "claude.stale_usage_limit")
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "before the current Claude login") {
		t.Fatalf("claude.stale_usage_limit events = %+v", evs)
	}
}

// A first Claude login read with no switch time keeps no time of the login:
// only one login was ever seen, so a session that was live before that read
// runs with it, and its usage limit pauses the kind as before this daemon
// read logins, with no claude.stale_usage_limit.
func TestAUsageLimitAfterAFirstClaudeLoginReadWithoutASwitchTimePausesTheKind(t *testing.T) {
	h, fl := newClaudeLoginHarness(t)
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	h.advance(2 * time.Minute)
	fl.set(loginNew, time.Time{})
	h.tick()
	if v, _ := kvValue(h, KVClaudeLogin); v != loginNew {
		t.Fatalf("kept login %q, want %q", v, loginNew)
	}
	if v, ok := kvValue(h, KVClaudeLoginAt); ok {
		t.Fatalf("a first read with no switch time kept the login's time %q", v)
	}
	s := h.liveSessionOf(pr.ID, "claude-review")
	run, err := h.st.CreateRun(h.ctx, store.Run{ID: "run-first", PRID: pr.ID, Round: 9, Role: s.Role, SessionID: &s.ID, Kind: "rereview",
		TargetSHA: "b1", State: "working"})
	if err != nil {
		t.Fatal(err)
	}
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: agents.KindClaude, Kind: string(agents.HealthUsageLimit), RunID: run.ID,
		Until: h.clock.Now().Add(72 * time.Hour)})
	if _, paused := h.e.toolPause(h.ctx, agents.KindClaude); !paused {
		t.Fatal("the one Claude login's usage limit did not pause claude")
	}
	if evs := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "claude.stale_usage_limit"); len(evs) != 0 {
		t.Fatalf("claude.stale_usage_limit events = %+v", evs)
	}
}

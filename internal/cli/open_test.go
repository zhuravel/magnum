package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
)

func TestOpenRoleLabelsAndAliases(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-codex-judge", "p_1", "w_1")
	h.session(pr.ID, store.RoleClaude, store.SessionLive, "mg-talkable-5-claude-review", "p_2", "w_1")
	h.session(pr.ID, store.RoleSimplify, store.SessionLive, "mg-talkable-5-claude-simplify", "p_4", "w_1")
	for role, want := range map[string]string{
		"codex-judge": "mg-talkable-5-codex-judge", "judge": "mg-talkable-5-codex-judge",
		"claude-review": "mg-talkable-5-claude-review", "claude": "mg-talkable-5-claude-review", "Claude-Review": "mg-talkable-5-claude-review",
		"claude-simplify": "mg-talkable-5-claude-simplify", "simplify": "mg-talkable-5-claude-simplify",
	} {
		h.hd.focused = nil
		h.out.Reset()
		if code := h.cmd("open", "5", "--role", role, "--no-reveal"); code != 0 {
			t.Fatalf("--role %s: exit %d: %s", role, code, h.errb.String())
		}
		if strings.Join(h.hd.focused, ",") != want {
			t.Errorf("--role %s focused %v, want %s", role, h.hd.focused, want)
		}
	}
	h.out.Reset()
	if code := h.cmd("open", "5", "--role", "claude", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "talkable#5 claude-review: focused mg-talkable-5-claude-review")
}

func TestOpenFocusesTheAgentThenReveals(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	h.session(pr.ID, store.RoleClaude, store.SessionLive, "mg-talkable-5-claude", "p_2", "w_1")

	if code := h.cmd("open", "talkable#5", "--role", "claude", "--new-window"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if strings.Join(h.hd.focused, ",") != "mg-talkable-5-claude" {
		t.Fatalf("focused %v", h.hd.focused)
	}
	if len(h.reveals) != 1 || !h.reveals[0].NewWindow {
		t.Fatalf("reveals %+v", h.reveals)
	}
	actContains(t, h.out.String(), "talkable#5 claude-review: focused mg-talkable-5-claude")

	h.out.Reset()
	if code := h.cmd("open", "5", "--no-reveal", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	var got actFocusResult
	if err := json.Unmarshal(h.out.Bytes(), &got); err != nil {
		t.Fatalf("json: %v\n%s", err, h.out.String())
	}
	if got.PR != "talkable#5" || got.Agent != "mg-talkable-5-judge" || got.PaneID != "p_1" || got.Reveal != nil || len(h.reveals) != 1 {
		t.Fatalf("json result %+v (reveals %d)", got, len(h.reveals))
	}
}

func TestOpenCodexPaneFallsBackToTheJudge(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewing)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	h.session(pr.ID, store.RoleCodexReview, store.SessionLive, "", "p_3", "w_1")
	h.hd.focusErr = map[string]error{"p_3": &herdr.Error{Method: "agent.focus", Code: herdr.CodeAgentNotFound, Message: "no agent"}}
	if code := h.cmd("open", "5", "--role", "codex"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if strings.Join(h.hd.focused, ",") != "mg-talkable-5-judge" {
		t.Fatalf("focused %v", h.hd.focused)
	}
	actContains(t, h.out.String(), "focused codex-judge beside the codex-review pane", string(reveal.ActionLaunched))
}

// TestOpenFocusesALivePaneWhenTheRolesPaneIsGone: magnum closes a retired
// session's pane (spec 58), and the operator can close a pane by hand.
// `magnum open` then focuses a live pane of the PR (the judge first) and
// says why: when the role's session is lost or closed with its pane gone,
// and when its session still reads live but herdr no longer has its agent.
// With no live pane left, it names the next round, which lays out new
// panes: herdr focuses agents only, so a workspace holding nothing but the
// operator's shell cannot be focused.
func TestOpenFocusesALivePaneWhenTheRolesPaneIsGone(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLost, "mg-talkable-5-judge", "p_1", "w_1")
	claude := h.session(pr.ID, store.RoleClaude, store.SessionLive, "mg-talkable-5-claude", "p_2", "w_1")
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if got := strings.Join(h.hd.focused, ","); got != "mg-talkable-5-claude" {
		t.Fatalf("focused %v, want claude-review's agent", h.hd.focused)
	}
	actContains(t, h.out.String(), "talkable#5 codex-judge: focused mg-talkable-5-claude",
		"the codex-judge session is lost and its pane gone; focused claude-review", "magnum review talkable#5")
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("requests %+v: a lost session has nothing to restore", reqs)
	}

	// The session reads live, but its pane was closed by hand: herdr has no
	// agent there any more.
	h.hd.focused = nil
	h.out.Reset()
	h.hd.focusErr = map[string]error{"mg-talkable-5-claude": &herdr.Error{Method: "agent.focus", Code: herdr.CodeAgentNotFound, Message: "no agent"}}
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_9", "w_1")
	if code := h.cmd("open", "5", "--role", "claude", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if got := strings.Join(h.hd.focused, ","); got != "mg-talkable-5-judge" {
		t.Fatalf("focused %v, want the judge's agent", h.hd.focused)
	}
	actContains(t, h.out.String(), "the claude-review pane is gone; focused codex-judge")

	// Nothing live: the next round lays out the panes.
	if err := h.st.TransitionSession(h.ctx, claude.ID, nil, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	judge, err := h.st.LiveSessionByPRRole(h.ctx, pr.ID, store.RoleJudge)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.TransitionSession(h.ctx, judge.ID, nil, store.SessionClosed, nil); err != nil {
		t.Fatal(err)
	}
	h.errb.Reset()
	if code := h.cmd("open", "5", "--no-reveal"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	actContains(t, h.errb.String(), "the codex-judge session of talkable#5 is closed", "magnum review talkable#5")
}

func TestOpenParkedPRWithoutDaemonPrintsTheManualResume(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	s := h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	if err := h.st.TransitionSession(h.ctx, s.ID, nil, store.SessionParked, func(u *store.SessionUpdate) {
		u.Set("session_id", "019a-uuid")
		u.Set("cwd", "/Users/x/Projects/talkable.review3")
		u.Set("agent_kind", "codex")
	}); err != nil {
		t.Fatal(err)
	}
	if code := h.cmd("open", "5"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, h.errb.String(), "talkable#5 is parked and no daemon is running", "resume by hand: cd /Users/x/Projects/talkable.review3 && codex resume 019a-uuid")
	// Nothing stays queued to restore and pin the PR whenever a daemon starts.
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("requests %+v", reqs)
	}
}

func TestOpenParkedPRWaitsForTheDaemon(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	s := h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	_ = h.st.TransitionSession(h.ctx, s.ID, nil, store.SessionParked, func(u *store.SessionUpdate) { u.Set("session_id", "u1") })
	h.pid = 99
	h.onSleep = func(h *actHarness) {
		if h.sleeps == 2 {
			h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_9", "w_9")
		}
	}
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if strings.Join(h.hd.focused, ",") != "mg-talkable-5-judge" {
		t.Fatalf("focused %v", h.hd.focused)
	}
	p := actDecode[engine.OpenPayload](t, h.requests()[0].Payload)
	if p.Repo != "talkable/talkable" || p.Number != 5 || p.Role != store.RoleJudge {
		t.Fatalf("open payload %+v", p)
	}
	actContains(t, h.errb.String(), "asked the daemon to restore its sessions")
}

func TestOpenParkedPRWhenTheDaemonCannotRestore(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	s := h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	_ = h.st.TransitionSession(h.ctx, s.ID, nil, store.SessionParked, func(u *store.SessionUpdate) { u.Set("session_id", "u1") })
	h.pid = 99
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestFailed, `unknown request kind "open"`) }
	if code := h.cmd("open", "5"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, h.errb.String(), "this daemon cannot restore parked sessions yet", "magnum review talkable#5", "codex resume u1")
}

func TestOpenWithoutSessionsAndUsage(t *testing.T) {
	h := newActHarness(t)
	h.seedPR("talkable/talkable", 5, store.PRQueued)
	if code := h.cmd("open", "5"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, h.errb.String(), "talkable#5 has no codex-judge session yet", "magnum review talkable#5")
	h.errb.Reset()
	if code := h.cmd("open", "5", "--role", "nope"); code != 2 || !strings.Contains(h.errb.String(), `unknown role "nope"`) {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	h.errb.Reset()
	if code := h.cmd("open", "99"); code != 1 || !strings.Contains(h.errb.String(), "magnum review 99") {
		t.Fatalf("unknown PR: exit %d: %s", code, h.errb.String())
	}
}

// TestOpenNamesTheAutomationPermission: when macOS refuses magnum's
// AppleScript (error -1743), `magnum open` says which permission and where to
// grant it, instead of reporting the terminal activated.
func TestOpenNamesTheAutomationPermission(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	run := &execx.Fake{Rules: []execx.Rule{
		{Prefix: []string{"/bin/ps"}, Result: execx.Result{Stdout: []byte("100 ttys050  herdr --session default\n")}},
		{Prefix: []string{"/usr/bin/osascript"}, Result: execx.Result{Code: 1,
			Stderr: []byte("execution error: Not authorized to send Apple events to iTerm. (-1743)\n")}},
		{Prefix: []string{"/usr/bin/open"}},
	}}
	h.d.Reveal = func(ctx context.Context, o reveal.Options) (reveal.Outcome, error) {
		return reveal.Reveal(ctx, run, config.Terminal{App: "iTerm2", Session: "default"}, "herdr", o)
	}
	if code := h.cmd("open", "5"); code != 1 {
		t.Fatalf("exit %d, want 1\nstdout %s\nstderr %s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.errb.String(), "focused mg-talkable-5-judge in herdr", "Automation", "-1743",
		"System Settings → Privacy & Security → Automation → allow iTerm")
	if s := h.errb.String() + h.out.String(); strings.Contains(s, "activated") || strings.Contains(s, "fix [terminal]") {
		t.Fatalf("names the wrong fix:\n%s", s)
	}
	if len(run.CallsWithPrefix("/usr/bin/open")) != 0 {
		t.Fatal("brought iTerm forward anyway")
	}
}

// While a fix loop's fixer works, `o` and `magnum open` without --role
// focus the fixer's pane, not the judge's (which may be parked or not even
// started); --role still picks any role, the fixer included.
func TestOpenFocusesTheFixerWhileItWorks(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	h.session(pr.ID, "claude-fix", store.SessionLive, "mg-talkable-5-fix", "p_4", "w_1")
	b, _ := json.Marshal(engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseFixing, Role: "claude-fix", Head: "abc1234", Since: "abc1234", By: "magnum fix"})
	if err := h.st.SetKV(context.Background(), engine.KVPRFix(pr.ID), string(b)); err != nil {
		t.Fatal(err)
	}
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "claude-fix: focused mg-talkable-5-fix")
	if code := h.cmd("open", "5", "--role", "codex-judge", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if code := h.cmd("open", "5", "--role", "claude-fix", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if got := strings.Join(h.hd.focused, ","); got != "mg-talkable-5-fix,mg-talkable-5-judge,mg-talkable-5-fix" {
		t.Fatalf("focused %v", h.hd.focused)
	}
}

// factoryOpen is a factory harness whose shop PR (pr) the factory fixes,
// with its fix work held (w; none when work is false), and whose factory
// panes are in the herdr session "fx-panes" on a socket of its own, apart
// from magnum's (amendment N1 of T7d): the clients made of the factory's
// session are recorded in sessions and focus through fake; magnum's judge
// and its own fixer of the PR, from before the flip, are live in magnum's
// session.
type factoryOpen struct {
	*factoryHarness
	pr       store.PR
	w        registry.PRWork
	fake     *actFakeHerdr
	sessions []herdr.Session
}

func newFactoryOpen(t *testing.T, work bool) *factoryOpen {
	t.Helper()
	fo := &factoryOpen{factoryHarness: newFactoryHarness(t), fake: &actFakeHerdr{}}
	fo.d.Cfg.Factory.HerdrSession, fo.d.Cfg.Factory.HerdrSocket = "fx-panes", filepath.Join(fo.home, "fx-panes.sock")
	fo.pr = fo.ownPR(store.PRReviewed)
	if work {
		fo.w = fo.f.work(trialRepo, 5, registry.PRWorkHeld, 1, nil)
	}
	fo.session(fo.pr.ID, "codex-judge", store.SessionLive, "mg-trial-5-judge", "p_1", "w_1")
	fo.session(fo.pr.ID, "claude-fix", store.SessionLive, "mg-trial-5-fix", "p_2", "w_1")
	fo.d.FactoryHerdr = func(s herdr.Session) actHerdr {
		fo.sessions = append(fo.sessions, s)
		return fo.fake
	}
	return fo
}

// namedPane gives session s of the agents store as its herdr agent, agent.
func namedPane(t *testing.T, as *store.Store, s store.Session, agent string) {
	t.Helper()
	if err := as.UpdateSession(context.Background(), s.ID, func(u *store.SessionUpdate) {
		u.Set("agent_name", agent)
		u.Set("herdr_pane_id", "fp_"+agent)
	}); err != nil {
		t.Fatal(err)
	}
}

// fixerAt is the factory's fixer session of the shop PR's fix work in the
// factory's agents store, in state, its herdr agent named agent ("" for
// none recorded).
func (fo *factoryOpen) fixerAt(t *testing.T, state, agent string) {
	t.Helper()
	as := fixerStore(t, fo.c.Layout)
	s := fixerPane(t, as, fo.w, config.FactoryFixerRole, state, herdr.StatusIdle)
	if agent != "" {
		namedPane(t, as, s, agent)
	}
}

// The twin of TestOpenFocusesTheFixerWhileItWorks for a PR the factory
// fixes: `magnum open` (and the board's o) with no --role, or with the
// factory's fixer named, shows the factory's fixer: its session on the
// owner row of the PR's fix work in the factory's agents store, focused
// through a client of the factory's herdr session, its socket and its
// name apart from magnum's (amendment N1), and that session revealed; never
// magnum's own fixer of the PR from before the flip, nor its judge, nor a
// live session of another role on the work's row that sorts first. A pane
// herdr no longer has, a fixer with no pane open, no agents store, and a PR
// the factory has no fix work of each say what is so and how to get the
// fixer back (here a loop held for you, whose new fix `magnum fix` starts:
// TestOpenOfAFactoryPRWithoutAFixerPaneSaysWhatBringsItBack has every
// phase), and queue nothing in either requests table: magnum's restore
// is never sent for such a PR. An owner row that does not parse is refused
// in ruling R3's words (amendment N2), and so is magnum's fix role named.
func TestOpenOfAFactoryPRFocusesTheFactorysFixerPane(t *testing.T) {
	const back = "its loop is held for you: `magnum status zhuravel/trial#5` says what; `magnum fix zhuravel/trial#5` starts a new fix in its place"
	live := func(t *testing.T, fo *factoryOpen) {
		t.Helper()
		fo.fixerAt(t, store.SessionLive, "fx-fix-trial-5")
	}
	for _, tc := range []struct {
		name  string
		args  []string
		work  bool // the factory has fix work of the PR (held)
		setup func(t *testing.T, fo *factoryOpen)
		code  int
		want  string
	}{
		{name: "a live pane", work: true, setup: live, code: 0, want: "zhuravel/trial#5 fx-fixer: focused fx-fix-trial-5"},
		{name: "the factory's fixer named", args: []string{"--role", "fx-fixer"}, work: true, setup: live, code: 0,
			want: "zhuravel/trial#5 fx-fixer: focused fx-fix-trial-5"},
		{name: "a gone pane", work: true, code: 1, want: "zhuravel/trial#5: the factory's fixer pane is gone (herdr's fx-panes session has no agent " +
			"fx-fix-trial-5); " + back,
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				live(t, fo)
				fo.fake.focusErr = map[string]error{"fx-fix-trial-5": &herdr.Error{Code: herdr.CodeAgentNotFound, Message: "no agent"}}
			}},
		{name: "a fixer not at work", work: true, code: 1, want: "zhuravel/trial#5: the factory's fixer fx-fixer is not at work: no pane of it is open; " +
			back, setup: func(t *testing.T, fo *factoryOpen) {
			t.Helper()
			fo.fixerAt(t, store.SessionParked, "")
		}},
		{name: "a fixer starting with no pane yet", work: true, code: 1, want: "the factory's fixer fx-fixer is not at work: no pane of it is open",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				fo.fixerAt(t, store.SessionStarting, "")
			}},
		// a live session of another role on the work's own row, older
		// (a lower id: LiveSessions orders by id), is not the fixer's
		{name: "another role's live session on the work's row", work: true, code: 0, want: "zhuravel/trial#5 fx-fixer: focused fx-fix-trial-5",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				as := fixerStore(t, fo.c.Layout)
				namedPane(t, as, fixerPane(t, as, fo.w, "fx-old-fixer", store.SessionLive, herdr.StatusIdle), "fx-old-trial-5")
				namedPane(t, as, fixerPane(t, as, fo.w, config.FactoryFixerRole, store.SessionLive, herdr.StatusIdle), "fx-fix-trial-5")
			}},
		{name: "a task's row numbered like the work", work: true, code: 1, want: "the factory's fixer fx-fixer is not at work",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				as := fixerStore(t, fo.c.Layout)
				_, task := inspSeedPR(t, as, "factory/tasks", int(fo.w.ID), store.PRReviewed, nil)
				namedPane(t, as, paneAt(t, as, task.ID, config.FactoryFixerRole, store.SessionLive, herdr.StatusWorking), "fx-task-agent")
			}},
		{name: "no agents store", work: true, code: 1,
			want: "zhuravel/trial#5: the factory's fixer fx-fixer has no pane: no agent of the factory ran here yet; " + back},
		{name: "no fix work of the factory's", code: 1, want: "zhuravel/trial#5: the factory's fixer fx-fixer has not worked on this PR: " +
			"`magnum fix zhuravel/trial#5` starts it"},
		{name: "an owner row that does not parse", work: true, code: 1,
			want: "zhuravel/trial#5: who fixes this PR cannot be read: its owner row does not parse",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				live(t, fo)
				fo.f.kv(fixwork.KVPRFixOwner(fo.pr.ID), "{not json")
			}},
		{name: "magnum's fix role named", args: []string{"--role", "claude-fix"}, work: true, setup: live, code: 1,
			want: "zhuravel/trial#5: the factory fixes this PR, so magnum's claude-fix has no pane of its fixes: the factory's fixer is fx-fixer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fo := newFactoryOpen(t, tc.work)
			if tc.setup != nil {
				tc.setup(t, fo)
			}
			if code := fo.cmd("open", append([]string{shopRef}, tc.args...)...); code != tc.code {
				t.Fatalf("exit %d, want %d: %s%s", code, tc.code, fo.out.String(), fo.errb.String())
			}
			actContains(t, fo.out.String()+fo.errb.String(), tc.want)
			if len(fo.hd.focused) != 0 {
				t.Errorf("magnum's herdr session focused %v: magnum's panes of a PR the factory fixes", fo.hd.focused)
			}
			if mreqs, freqs := fo.requests(), fo.freqs(); len(mreqs) != 0 || len(freqs) != 0 {
				t.Errorf("magnum's requests %+v and the factory's %v, want none queued", mreqs, freqKinds(freqs))
			}
			if tc.code != 0 {
				if len(fo.fake.focused) != 0 {
					t.Errorf("the factory's session focused %v", fo.fake.focused)
				}
				return
			}
			fs := fo.d.Cfg.FactoryHerdr()
			if len(fo.sessions) != 1 || fo.sessions[0] != fs || fs.Socket == fo.d.Cfg.Herdr.Socket || fs.Name != "fx-panes" {
				t.Errorf("the focus went through %+v, want the factory's session %+v, apart from magnum's socket %s", fo.sessions, fs,
					fo.d.Cfg.Herdr.Socket)
			}
			if !slices.Equal(fo.fake.focused, []string{"fx-fix-trial-5"}) {
				t.Errorf("the factory's session focused %v, want the fixer's agent", fo.fake.focused)
			}
			if len(fo.reveals) != 1 || fo.reveals[0].Session != "fx-panes" {
				t.Errorf("reveals %+v, want the factory's session revealed", fo.reveals)
			}
			actContains(t, fo.out.String(), "in the factory's herdr session fx-panes")
		})
	}
	t.Run("no agents store is made", func(t *testing.T) {
		fo := newFactoryOpen(t, true)
		if code := fo.cmd("open", shopRef); code != 1 {
			t.Fatalf("exit %d", code)
		}
		if fsx.Exists(fo.c.Layout.FactoryAgentsDB()) {
			t.Error("open made the factory's agents store")
		}
	})
}

// Without a test's client, the client of the factory's herdr session is
// herdr's own on that session's socket, never magnum's.
func TestTheFactorysHerdrClientIsOnTheFactorysSocket(t *testing.T) {
	d := &actDeps{Herdr: &herdr.Client{Socket: "/magnum.sock"}}
	c, ok := d.factoryHerdrOf(herdr.Session{Name: "fx-panes", Socket: "/fx-panes.sock"}).(*herdr.Client)
	if !ok || c.Socket != "/fx-panes.sock" {
		t.Fatalf("the factory's client %+v, want herdr's own on /fx-panes.sock", c)
	}
}

// --role naming one of magnum's review roles on a PR the factory fixes
// keeps open's rule for magnum's panes: magnum reviews the PR whoever fixes
// it, so its live judge is focused in magnum's session. Its restore is
// not: a parked review session of such a PR is refused, naming `magnum
// review`, and magnum's restore (ReqOpen), which would hold the PR in a
// slot of magnum's, is never queued.
func TestOpenOfAFactoryPRWithAReviewRoleOpensMagnumsPaneButRestoresNone(t *testing.T) {
	fo := newFactoryOpen(t, true)
	if code := fo.cmd("open", shopRef, "--role", "judge"); code != 0 {
		t.Fatalf("exit %d: %s", code, fo.errb.String())
	}
	if !slices.Equal(fo.hd.focused, []string{"mg-trial-5-judge"}) || len(fo.fake.focused) != 0 || len(fo.reveals) != 1 ||
		fo.reveals[0].Session == "fx-panes" {
		t.Fatalf("magnum's session focused %v, the factory's %v, reveals %+v; want magnum's judge in magnum's session", fo.hd.focused,
			fo.fake.focused, fo.reveals)
	}

	parked := newFactoryOpen(t, true)
	if _, err := parked.st.CreateSession(parked.ctx, store.Session{PRID: parked.pr.ID, Role: "claude-review", State: store.SessionParked,
		SessionID: new("u-claude"), StartedAt: parked.now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if code := parked.cmd("open", shopRef, "--role", "claude-review", "--yes"); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, parked.out.String())
	}
	actContains(t, parked.errb.String(), "the claude-review session of zhuravel/trial#5 is parked, and the factory fixes this PR: magnum restores "+
		"no session of it (the restore would hold the PR in a slot of magnum's); `magnum review zhuravel/trial#5` lays out new panes")
	if mreqs := parked.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want no restore queued", mreqs)
	}
}

// openGoneFixture seeds talkable#5 with its judge's session in state (lost or
// closed, its pane gone) and parked sessions of other roles, started the given
// duration ago; a daemon (pid 99) answers, and the pane of the role asked to
// restore comes up at the second poll.
func (h *actHarness) openGoneFixture(judge string, parked map[string]time.Duration) store.PR {
	h.t.Helper()
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, judge, "mg-talkable-5-codex-judge", "", "")
	for role, ago := range parked {
		_, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: role, State: store.SessionParked,
			SessionID: new("u-" + role), StartedAt: h.now.Add(-ago)})
		if err != nil {
			h.t.Fatal(err)
		}
	}
	h.pid = 99
	h.onSleep = func(h *actHarness) {
		for _, r := range h.requests() {
			p := actDecode[engine.OpenPayload](h.t, r.Payload)
			if live, err := h.st.LiveSessionByPRRole(h.ctx, pr.ID, p.Role); err != nil || store.Deref(live.HerdrPaneID) == "" {
				h.session(pr.ID, p.Role, store.SessionLive, "mg-talkable-5-"+p.Role, "p_9", "w_9")
			}
		}
	}
	return pr
}

// `magnum open` of a PR whose judge's session is closed used to refuse and send
// the operator to `magnum review`, with a parked conversation of another role
// one `--role` away from a restore (2026-10-27, a PR whose claude-review
// session was parked). Without --role it now restores through the newest
// parked session of any role (by started_at), the judge's own session lost
// as well as closed.
func TestOpenWithoutARoleRestoresThroughAParkedSessionWhenTheJudgesIsClosed(t *testing.T) {
	for _, judge := range []string{store.SessionClosed, store.SessionLost} {
		t.Run(judge, func(t *testing.T) {
			h := newActHarness(t)
			h.openGoneFixture(judge, map[string]time.Duration{
				store.RoleClaude:   10 * time.Minute, // the newest parked
				store.RoleSimplify: time.Hour,
			})
			if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
				t.Fatalf("exit %d: %s", code, h.errb.String())
			}
			reqs := h.requests()
			if len(reqs) != 1 || actDecode[engine.OpenPayload](t, reqs[0].Payload).Role != store.RoleClaude {
				t.Fatalf("requests %+v, want one open of the newest parked role %s", reqs, store.RoleClaude)
			}
			actContains(t, h.out.String(), "talkable#5 claude-review: focused mg-talkable-5-claude-review")
			actContains(t, h.errb.String(), "talkable#5 is parked; asked the daemon to restore its sessions")
			if strings.Contains(h.errb.String(), "starts a new round with fresh sessions") {
				t.Fatalf("refused anyway:\n%s", h.errb.String())
			}
		})
	}
}

// Nothing parked, nothing to restore through: today's refusal, and no request.
// A role named with --role is that role's own question: its closed session
// refuses even beside a parked one of another role.
func TestOpenOfAClosedJudgeRefusesWhenNoSessionIsParkedOrARoleIsNamed(t *testing.T) {
	h := newActHarness(t)
	pr := h.openGoneFixture(store.SessionClosed, nil)
	h.session(pr.ID, store.RoleClaude, store.SessionClosed, "mg-talkable-5-claude-review", "", "")
	if code := h.cmd("open", "5", "--no-reveal"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	actContains(t, h.errb.String(), "the codex-judge session of talkable#5 is closed", "starts a new round with fresh sessions")

	if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: store.RoleSimplify, State: store.SessionParked, SessionID: new("u-s")}); err != nil {
		t.Fatal(err)
	}
	h.errb.Reset()
	if code := h.cmd("open", "5", "--no-reveal", "--role", "codex-judge"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	actContains(t, h.errb.String(), "the codex-judge session of talkable#5 is closed", "starts a new round with fresh sessions")
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("requests %+v: nothing was to be restored", reqs)
	}
}

// A live pane of the PR is what an open focuses, as before: the restore
// replaces the refusal, not the focus.
func TestOpenOfAClosedJudgeFocusesALivePaneBeforeItRestoresAParkedOne(t *testing.T) {
	h := newActHarness(t)
	pr := h.openGoneFixture(store.SessionClosed, map[string]time.Duration{store.RoleClaude: time.Minute})
	h.session(pr.ID, store.RoleSimplify, store.SessionLive, "mg-talkable-5-claude-simplify", "p_4", "w_1")
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if got := strings.Join(h.hd.focused, ","); got != "mg-talkable-5-claude-simplify" {
		t.Fatalf("focused %v, want the live pane", h.hd.focused)
	}
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("requests %+v: a live pane needs no restore", reqs)
	}
}

// The board's o asks the question open decides: the parked session of another
// role restores the PR when the judge's is gone, as open does without --role
// (openRoleOf names that role, engine.OpenWouldRestore says it restores); a live
// session of the PR, no parked one and a judge that never had a session
// restore nothing.
func TestTheBoardsOpenFollowsTheParkedSessionWhenTheJudgesIsGone(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	judgeGone := store.Session{Role: store.RoleJudge, State: store.SessionClosed}
	lost := store.Session{Role: store.RoleJudge, State: store.SessionLost}
	older := store.Session{Role: store.RoleSimplify, State: store.SessionParked, StartedAt: h.now.Add(-time.Hour)}
	claude := store.Session{Role: store.RoleClaude, State: store.SessionParked, StartedAt: h.now}
	liveSimplify := store.Session{Role: store.RoleSimplify, State: store.SessionLive}
	for _, tc := range []struct {
		name string
		all  []store.Session
		role string // what the board's row says open opens
		want bool
	}{
		{"closed judge, parked claude-review", []store.Session{judgeGone, claude}, store.RoleClaude, true},
		{"the newest parked one, whatever the order", []store.Session{judgeGone, claude, older}, store.RoleClaude, true},
		{"lost judge, parked claude-review", []store.Session{lost, claude}, store.RoleClaude, true},
		{"a live session of the PR", []store.Session{judgeGone, claude, liveSimplify}, store.RoleJudge, false},
		{"no parked session", []store.Session{judgeGone}, store.RoleJudge, false},
		{"no judge session at all", []store.Session{claude}, store.RoleJudge, false},
	} {
		if got := engine.OpenWouldRestore(tc.all, store.RoleJudge, engine.OpenRestorable(h.d.Cfg, "talkable/talkable")); got != tc.want {
			t.Errorf("%s: OpenWouldRestore %v, want %v", tc.name, got, tc.want)
		}
		if got := openRoleOf(h.ctx, h.st, h.d.Cfg, pr.ID, "talkable/talkable", tc.all); got != tc.role {
			t.Errorf("%s: openRoleOf %s, want %s", tc.name, got, tc.role)
		}
	}
}

// Two parked sessions that started together (the registry keeps seconds):
// the later one, the higher id (SessionsByPR lists by id), stands in for the
// judge's, whichever role it is.
func TestOpenRestoreRoleTakesTheLaterOfTwoParkedSessionsThatStartedTogether(t *testing.T) {
	at := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	judge := store.Session{ID: 1, Role: store.RoleJudge, State: store.SessionClosed, StartedAt: at.Add(-time.Hour)}
	claude := store.Session{ID: 2, Role: store.RoleClaude, State: store.SessionParked, StartedAt: at}
	simplify := store.Session{ID: 3, Role: store.RoleSimplify, State: store.SessionParked, StartedAt: at}
	if got := engine.OpenRestoreRole([]store.Session{judge, claude, simplify}, store.RoleJudge, anyRole); got != store.RoleSimplify {
		t.Errorf("claude-review (id 2) and claude-simplify (id 3) parked together: %s, want %s", got, store.RoleSimplify)
	}
	simplify.ID, claude.ID = 2, 3
	if got := engine.OpenRestoreRole([]store.Session{judge, simplify, claude}, store.RoleJudge, anyRole); got != store.RoleClaude {
		t.Errorf("claude-simplify (id 2) and claude-review (id 3) parked together: %s, want %s", got, store.RoleClaude)
	}
}

// anyRole lets any parked role stand in (engine.OpenRestoreRole), as without a
// config.
func anyRole(string) bool { return true }

// Park parks every session with a session id, the fixer's (claude-fix) and
// the whiteboard writer's (claude-whiteboard) and a judge in reserve
// (claude-judge) too, and the daemon's open restores only the roles the
// watch runs (config.Config.RolesFor): the newest parked session of any role
// made open ask y/N and then fail with "unknown role", or keep the judge's
// refusal beside an older parked claude-review. Open, and the board's o,
// stand in only with a role the daemon's open takes: claude-review here,
// and with none parked the judge's refusal, no request and no question.
func TestOpenStandsInOnlyWithARoleTheDaemonRestores(t *testing.T) {
	h := newActHarness(t)
	pr := h.openGoneFixture(store.SessionClosed, map[string]time.Duration{
		"claude-fix":        time.Minute,
		"claude-whiteboard": 2 * time.Minute,
		"claude-judge":      3 * time.Minute,
		store.RoleClaude:    time.Hour, // the oldest parked, the only one the daemon restores
	})
	all, err := h.st.SessionsByPR(h.ctx, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := openRoleOf(h.ctx, h.st, h.d.Cfg, pr.ID, "talkable/talkable", all); got != store.RoleClaude {
		t.Errorf("openRoleOf = %s, want %s", got, store.RoleClaude)
	}
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	reqs := h.requests()
	if len(reqs) != 1 || actDecode[engine.OpenPayload](t, reqs[0].Payload).Role != store.RoleClaude {
		t.Fatalf("requests %+v, want one open of %s", reqs, store.RoleClaude)
	}
	actContains(t, h.out.String(), "talkable#5 claude-review: focused mg-talkable-5-claude-review")

	h2 := newActHarness(t)
	pr2 := h2.openGoneFixture(store.SessionClosed, map[string]time.Duration{"claude-fix": time.Minute, "claude-whiteboard": time.Hour})
	all2, err := h2.st.SessionsByPR(h2.ctx, pr2.ID)
	if err != nil {
		t.Fatal(err)
	}
	role := openRoleOf(h2.ctx, h2.st, h2.d.Cfg, pr2.ID, "talkable/talkable", all2)
	if restores := engine.OpenWouldRestore(all2, role, engine.OpenRestorable(h2.d.Cfg, "talkable/talkable")); role != store.RoleJudge || restores {
		t.Errorf("openRoleOf = %s (restores %v), want %s and no restore", role, restores, store.RoleJudge)
	}
	if code := h2.cmd("open", "5", "--no-reveal"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	actContains(t, h2.errb.String(), "the codex-judge session of talkable#5 is closed", "starts a new round with fresh sessions")
	if reqs := h2.requests(); len(reqs) != 0 {
		t.Fatalf("requests %+v: no parked session the daemon restores", reqs)
	}
}

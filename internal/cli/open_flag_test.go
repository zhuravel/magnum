package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/store"
)

// The rows of `magnum open` of a Codex-flagged PR (the NOT GO review of
// e07619ed): the daemon opens the fallback judge in the judge's place, so
// the CLI waits for and focuses that role's pane, never the Codex judge's
// that never starts, and prints no hint to resume a Codex conversation by
// hand.

// flagPR writes PR prID's Codex flag record, with claude-judge as its
// fallback when fallback is set.
func (h *actHarness) flagPR(prID int64, fallback bool) {
	h.t.Helper()
	f := engine.CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Run: "r-1", At: h.now, By: "round 1"}
	if fallback {
		f.Fallback = "claude-judge"
	}
	raw, err := json.Marshal(f)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.st.SetKV(h.ctx, store.KVPRCodexFlag(prID), string(raw)); err != nil {
		h.t.Fatal(err)
	}
}

// parkedCodexJudge is PR #5 reviewed with its codex-judge session parked.
func (h *actHarness) parkedCodexJudge() store.PR {
	h.t.Helper()
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	s := h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	if err := h.st.TransitionSession(h.ctx, s.ID, nil, store.SessionParked, func(u *store.SessionUpdate) {
		u.Set("session_id", "019a-uuid")
		u.Set("cwd", "/Users/x/Projects/talkable.review3")
		u.Set("agent_kind", "codex")
	}); err != nil {
		h.t.Fatal(err)
	}
	return pr
}

// The review's probe: the judge parked, the PR flagged with claude-judge as
// its fallback, and the daemon done with claude-judge live. open asks for
// the judge, waits for claude-judge's pane, focuses it and exits 0; the
// same when the flag comes with the restore (a link's, which the daemon
// writes at the open).
func TestOpenOfAFlaggedPRFocusesTheFallbackJudgeTheDaemonOpened(t *testing.T) {
	for _, late := range []bool{false, true} {
		h := newActHarness(t)
		pr := h.parkedCodexJudge()
		if !late {
			h.flagPR(pr.ID, true)
		}
		h.pid = 99
		h.onSleep = func(h *actHarness) {
			if h.sleeps == 2 {
				if late {
					h.flagPR(pr.ID, true)
				}
				h.session(pr.ID, "claude-judge", store.SessionLive, "mg-talkable-5-claude-judge", "p_9", "w_9")
				h.completePending(store.RequestDone, "restored talkable/talkable#5 in review1 at b1; claude-judge pane p_9")
			}
		}
		if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
			t.Fatalf("late %v: exit %d: %s", late, code, h.errb.String())
		}
		if strings.Join(h.hd.focused, ",") != "mg-talkable-5-claude-judge" {
			t.Fatalf("late %v: focused %v, want the fallback judge's pane", late, h.hd.focused)
		}
		if p := actDecode[engine.OpenPayload](t, h.requests()[0].Payload); p.Role != store.RoleJudge {
			t.Fatalf("late %v: open payload %+v, want the judge asked for", late, p)
		}
		actContains(t, h.out.String(), "talkable#5 claude-judge: focused mg-talkable-5-claude-judge")
	}
}

// No hint to resume a Codex conversation of a flagged PR by hand: not after
// the daemon's refusal that names the flag, not with no daemon running; a
// Claude session's hint stays.
func TestOpenOfAFlaggedPRPrintsNoCodexResumeHint(t *testing.T) {
	h := newActHarness(t)
	h.parkedCodexJudge()
	h.pid = 99
	h.onSleep = func(h *actHarness) {
		h.completePending(store.RequestFailed, "talkable/talkable#5: codex-judge runs on Codex: Codex flagged this PR as a possible "+
			"cybersecurity risk; "+engine.OpenFlagWords)
	}
	if code := h.cmd("open", "5", "--no-reveal"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, h.errb.String(), "the daemon could not restore talkable#5", engine.OpenFlagWords)
	if strings.Contains(h.errb.String(), "codex resume") {
		t.Fatalf("a Codex resume hint after the daemon's flag refusal: %s", h.errb.String())
	}

	g := newActHarness(t)
	gpr := g.parkedCodexJudge()
	g.flagPR(gpr.ID, false)
	if code := g.cmd("open", "5", "--no-reveal"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, g.errb.String(), "talkable#5 is parked and no daemon is running")
	if strings.Contains(g.errb.String(), "codex resume") {
		t.Fatalf("a Codex resume hint on a flagged PR with no daemon: %s", g.errb.String())
	}

	c := newActHarness(t)
	cpr := c.seedPR("talkable/talkable", 5, store.PRReviewed)
	s := c.session(cpr.ID, store.RoleClaude, store.SessionLive, "mg-talkable-5-claude-review", "p_2", "w_1")
	if err := c.st.TransitionSession(c.ctx, s.ID, nil, store.SessionParked, func(u *store.SessionUpdate) {
		u.Set("session_id", "c1a-uuid")
		u.Set("agent_kind", "claude")
	}); err != nil {
		t.Fatal(err)
	}
	c.flagPR(cpr.ID, true)
	if code := c.cmd("open", "5", "--role", "claude", "--no-reveal"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, c.errb.String(), "resume by hand:", "c1a-uuid")
}

// The rows of fix round 3 (the NOT GO review of a6f22502): `magnum open`
// reads the PR's flag as the daemon does, the factory's stack links too,
// and once the daemon is done focuses the fallback judge it started in the
// place of a Codex judge whose flag or links it could not read.

// factoryMarked writes the factory's registry beside the harness, its task
// key published as talkable/talkable#5 and marked never for Codex, and
// gives the command its read of the links.
func (h *actHarness) factoryMarked(key string) {
	h.t.Helper()
	reg := registrytest.OpenFile(h.t, h.d.Layout.FactoryDB(), registry.Options{})
	task, err := reg.CreateTask(h.ctx, registry.Task{JiraKey: key, Kind: "bug", Repo: "talkable/talkable", Title: key + " title",
		State: registry.TaskActive, Stage: "investigate", Branch: "zhuravel-" + key})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := reg.LinkPR(h.ctx, registry.PRLink{TaskID: task.ID, Repo: "talkable/talkable", Number: 5, Branch: task.Branch}); err != nil {
		h.t.Fatal(err)
	}
	if err := reg.TransitionTask(h.ctx, task.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) {
		u.Set("pr_number", 5)
		u.Set("codex_never", true)
	}); err != nil {
		h.t.Fatal(err)
	}
	layout := h.d.Layout
	h.d.FactoryLinks = func(ctx context.Context) (*factoryread.Links, error) { return factoryread.ReadLinks(ctx, layout) }
}

// The review's probe: the judge parked, no flag record (the daemon could
// not read the flag or the links, so it wrote none), and the daemon done
// with claude-judge live in the judge's place. open focuses claude-judge's
// pane and exits 0.
func TestOpenFocusesTheFallbackJudgeTheDaemonStartedForAFlagItCouldNotRead(t *testing.T) {
	h := newActHarness(t)
	pr := h.parkedCodexJudge()
	h.pid = 99
	h.onSleep = func(h *actHarness) {
		if h.sleeps == 2 {
			h.session(pr.ID, "claude-judge", store.SessionLive, "mg-talkable-5-claude-judge", "p_9", "w_9")
			h.completePending(store.RequestDone, "restored talkable/talkable#5 in review1 at b1; claude-judge pane p_9")
		}
	}
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if strings.Join(h.hd.focused, ",") != "mg-talkable-5-claude-judge" {
		t.Fatalf("focused %v, want the fallback judge's pane", h.hd.focused)
	}
	actContains(t, h.out.String(), "talkable#5 claude-judge: focused mg-talkable-5-claude-judge")
}

// With no daemon, open of a PR flagged only through the factory's stack
// links (its own task marked, the links' flag not yet written), or whose
// links cannot be read, prints no hint to resume its Codex judge by hand,
// as the daemon reads the flag; it writes no flag record either.
func TestOpenWithNoDaemonReadsTheLinksBeforeItPrintsAResumeHint(t *testing.T) {
	h := newActHarness(t)
	pr := h.parkedCodexJudge()
	h.factoryMarked("PR-12914")
	if code := h.cmd("open", "5", "--no-reveal"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, h.errb.String(), "talkable#5 is parked and no daemon is running")
	if strings.Contains(h.errb.String(), "codex resume") {
		t.Fatalf("a Codex resume hint on a PR the links flag: %s", h.errb.String())
	}
	if _, ok, err := h.st.GetKV(h.ctx, store.KVPRCodexFlag(pr.ID)); err != nil || ok {
		t.Fatalf("the CLI wrote a flag record (%v, %v): the daemon writes the links' flag", ok, err)
	}

	u := newActHarness(t)
	u.parkedCodexJudge()
	u.d.Cfg.Factory.Repos = append(u.d.Cfg.Factory.Repos, config.FactoryRepo{Repo: "talkable/talkable"})
	u.d.FactoryLinks = func(context.Context) (*factoryread.Links, error) { return nil, errors.New("database is locked") }
	if code := u.cmd("open", "5", "--no-reveal"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, u.errb.String(), "talkable#5 is parked and no daemon is running")
	if strings.Contains(u.errb.String(), "codex resume") {
		t.Fatalf("a Codex resume hint while the links cannot be read: %s", u.errb.String())
	}
}

// The board's o asks y/N on a flagged PR as the open does: codex-judge
// live and claude-judge, the flag's fallback, parked. Without the flag o
// focuses the live judge; with it o restores claude-judge, so it asks.
func TestBoardRowsOfAFlaggedPRSayOpenRestoresTheFallbackJudge(t *testing.T) {
	_, st, d, _ := statusFixture(t)
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, 11920) // its codex-judge live
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, store.Session{PRID: pr.ID, Role: "claude-judge", State: store.SessionParked, AgentKind: new("claude"),
		SessionID: new("c-9")}); err != nil {
		t.Fatal(err)
	}
	restores := func() bool {
		t.Helper()
		rows, err := prsSource(st, d.Config, store.BoardFilter{}, nil, d.Layout)(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Number == 11920 {
				return r.OpenRestores
			}
		}
		t.Fatal("no row of #11920")
		return false
	}
	if restores() {
		t.Fatal("o of an unflagged PR whose judge is live restores")
	}
	f := engine.CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Run: "r-1", At: time.Now(), By: "round 1", Fallback: "claude-judge"}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, store.KVPRCodexFlag(pr.ID), string(raw)); err != nil {
		t.Fatal(err)
	}
	if !restores() {
		t.Fatal("o of a flagged PR whose fallback judge is parked does not ask: it restores claude-judge")
	}
}

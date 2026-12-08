package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// The rows of the two starts of roles that asked no Codex flag (the GO
// review of 6085fd98): `magnum open` starts or resumes no role of a flagged
// PR's flag kind (its own flag, or the factory's stack links', read now),
// the fallback judge taking the judge's place, and the whiteboard job's
// writer of that kind never starts on such a PR.

// codexAgentReview makes codex-review a Codex agent that runs every round
// (it is a shell pane by default), for open's always-run agents of both
// kinds.
func codexAgentReview(h *harness) {
	for i := range h.cfg.Roles {
		if h.cfg.Roles[i].Name == "codex-review" {
			h.cfg.Roles[i].Kind, h.cfg.Roles[i].Tool, h.cfg.Roles[i].Mode = config.KindCodex, "", ""
		}
	}
}

// openRig is PR #2 reviewed and released, its judge, claude-review and
// codex-review sessions resumable, as `magnum open` restores them.
func (h *harness) openRig() store.PR {
	h.t.Helper()
	pr := h.parkedPR()
	h.ag.mu.Lock()
	h.ag.resumeIDs = map[agents.Role]string{"codex-judge": "uuid-judge", "claude-review": "uuid-claude", "codex-review": "uuid-codex"}
	h.ag.mu.Unlock()
	return pr
}

// openAs sends `magnum open` of PR #2 as role ("" = its judge) and returns
// the request and the roles it started or resumed.
func (h *harness) openAs(role string) (store.Request, []string) {
	h.t.Helper()
	before := len(h.ag.all())
	id := h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}, Role: role})
	h.tick()
	var started []string
	for _, c := range h.ag.all()[before:] {
		if parts := strings.SplitN(c, ":", 4); len(parts) == 4 && parts[0] == "start" && parts[1] == fmt.Sprint(h.pr(2).ID) {
			started = append(started, parts[2])
		}
	}
	return h.request(id), started
}

// flagOwn flags PR #n as a refused round of codex-judge does, with
// claude-judge as its fallback.
func (h *harness) flagOwn(n int) {
	h.t.Helper()
	if err := h.e.setCodexFlag(h.ctx, h.pr(n).ID, CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Run: "r-1", At: h.clock.Now(),
		By: "round 1", Fallback: "claude-judge"}); err != nil {
		h.t.Fatal(err)
	}
}

// wantOpened fails unless the open was done and started exactly want.
func wantOpened(t *testing.T, r store.Request, started, want []string, words string) {
	t.Helper()
	if r.State != store.RequestDone || !strings.Contains(deref(r.Result), words) {
		t.Fatalf("open = %s %q, want it done with %q", r.State, deref(r.Result), words)
	}
	if !slices.Equal(slices.Sorted(slices.Values(started)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("open started %v, want %v", started, want)
	}
}

// wantOpenRefused fails unless the open was refused naming words and
// started nothing.
func wantOpenRefused(t *testing.T, r store.Request, started []string, words string) {
	t.Helper()
	if r.State != store.RequestFailed || !strings.Contains(deref(r.Result), words) {
		t.Fatalf("open = %s %q, want it refused with %q", r.State, deref(r.Result), words)
	}
	if len(started) != 0 {
		t.Fatalf("a refused open started %v", started)
	}
}

// The control: with no flag, open resumes the judge and every always-run
// agent with a conversation, Codex's and Claude's.
func TestOpenOfAPRWithNoFlagResumesItsCodexRoles(t *testing.T) {
	h := newHarness(t, codexAgentReview)
	h.openRig()
	r, started := h.openAs("")
	wantOpened(t, r, started, []string{"codex-judge", "claude-review", "codex-review"}, "codex-judge pane")
}

// A PR flagged on its own: open starts and resumes no Codex role. The
// judge gives its place to claude-judge, the fallback, and an always-run
// Codex agent stays off, while Claude's is resumed; a named Codex role is
// refused in the flag's words; a named Claude role opens with the fallback
// judge. Without a fallback, the judge is refused, and a Claude role opens
// alone.
func TestOpenOfAFlaggedPRStartsNoRoleOfTheFlagsKind(t *testing.T) {
	h := newHarness(t, codexAgentReview)
	h.openRig()
	h.flagOwn(2)
	r, started := h.openAs("")
	wantOpened(t, r, started, []string{"claude-judge", "claude-review"}, "claude-judge pane")
	h.releaseOpened()
	r, started = h.openAs("codex-review")
	wantOpenRefused(t, r, started, "codex-review runs on Codex: Codex flagged this PR as a possible cybersecurity risk")
	r, started = h.openAs("claude-review")
	wantOpened(t, r, started, []string{"claude-judge", "claude-review"}, "claude-review pane") // with the fallback judge

	g := newHarness(t, codexAgentReview, noFallback)
	g.openRig()
	if err := g.e.setCodexFlag(g.ctx, g.pr(2).ID, CodexFlag{Kind: config.KindCodex, Role: "codex-judge", At: g.clock.Now(), By: "round 1"}); err != nil {
		t.Fatal(err)
	}
	r, started = g.openAs("")
	wantOpenRefused(t, r, started, "codex-judge runs on Codex: Codex flagged this PR")
	r, started = g.openAs("claude-review")
	wantOpened(t, r, started, []string{"claude-review"}, "claude-review pane")
}

// The T6 fix-1 review's P3-7: `magnum open` whose start of a Codex role
// finds a refusal in the PR's Codex sessions (the judge's, which no read
// saw) starts nothing on Codex, fails, and flags the PR, by `magnum open`,
// at its head: the next open gives the judge's place to the fallback.
func TestAnOpenThatFindsACodexRefusalFlagsThePR(t *testing.T) {
	h := newHarness(t)
	h.openRig()
	h.refuseSession(2, store.RoleJudge, nestedRefusal)
	r, started := h.openAs("")
	if r.State != store.RequestFailed || slices.Contains(started, "codex-judge") {
		t.Fatalf("open = %s %q, started %v; want it failed with no Codex judge", r.State, deref(r.Result), started)
	}
	if f, ok := h.flagOf(2); !ok || f.Role != store.RoleJudge || f.By != "magnum open" || f.Head != "b1" || f.Fallback != "claude-judge" {
		t.Fatalf("flag = %+v, %v; want the judge's refusal, set by magnum open at b1, claude-judge its fallback", f, ok)
	}
	h.releaseOpened()
	r, started = h.openAs("")
	wantOpened(t, r, started, []string{"claude-judge", "claude-review"}, "claude-judge pane")
}

// releaseOpened hands PR #2's slot back and parks its sessions, as after
// the open's hold, so the next open restores it again.
func (h *harness) releaseOpened() {
	h.t.Helper()
	if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("pinned", false) }); err != nil {
		h.t.Fatal(err)
	}
	if err := h.ag.Park(h.ctx, h.pr(2)); err != nil {
		h.t.Fatal(err)
	}
}

// A PR flagged through the factory's stack links (A's PR flagged, read at
// the open): open writes B's flag and starts no Codex role, the judge's
// place taken by claude-judge; a named Codex role is refused in the link
// flag's words. While the links cannot be read, the judge's place is the
// fallback's too and a named Codex role is refused, naming the source.
func TestOpenOfAPRFlaggedThroughALinkStartsNoCodexRole(t *testing.T) {
	h, fx := linkHarness(t, codexAgentReview)
	fx.pair("PR-12978", "PR-12979")
	h.openRig()
	h.rawFlag(1)
	r, started := h.openAs("")
	wantOpened(t, r, started, []string{"claude-judge", "claude-review"}, "claude-judge pane")
	h.wantLinkFlag(2, "talkable/talkable#1")
	h.releaseOpened()
	r, started = h.openAs("codex-review")
	wantOpenRefused(t, r, started, "codex-review runs on Codex: This PR is flagged for Codex through the factory's stack links")

	g, gx := linkHarness(t, codexAgentReview)
	a, _ := gx.pair("PR-12980", "PR-12981")
	g.openRig()
	gx.file(a.ID, "held.json", `[{"on": `)
	r, started = g.openAs("codex-review")
	wantOpenRefused(t, r, started, "PR-12980's held.json cannot be read")
	r, started = g.openAs("")
	wantOpened(t, r, started, []string{"claude-judge", "claude-review"}, "claude-judge pane")
}

// codexWhiteboard makes the whiteboard role run on Codex (the built-in one,
// claude-whiteboard, runs on Claude).
func codexWhiteboard(h *harness) {
	for i := range h.cfg.Roles {
		if h.cfg.Roles[i].Name == "claude-whiteboard" {
			h.cfg.Roles[i].Kind = config.KindCodex
		}
	}
}

// The whiteboard job's writer of the kind a PR's flag names never starts on
// it, the flag its own or the factory's stack links' (read now): the
// request is refused naming the flag and no writer runs; a Claude writer
// goes on, on the same flag.
func TestTheWhiteboardJobStartsNoWriterOfAFlaggedPRsKind(t *testing.T) {
	w := wbHarness(t, false, codexWhiteboard)
	wbWriter(w.harness, wbDone(wbSession))
	pr := w.wbReviewed()
	w.flagOwn(2)
	id := w.wbRequest()
	w.wbAnswered(id)
	w.wbFailed(id, "claude-whiteboard runs on Codex, and the PR is flagged (Codex flagged · judge claude-judge)")
	if runs := w.wbRuns(pr.ID); len(runs) != 0 {
		t.Fatalf("whiteboard runs %+v on a flagged PR", runs)
	}

	var fx *linkFactory
	l := wbHarness(t, false, codexWhiteboard, withLinks(&fx))
	fx.pair("PR-12982", "PR-12983")
	wbWriter(l.harness, wbDone(wbSession))
	lpr := l.wbReviewed()
	l.rawFlag(1)
	id = l.wbRequest()
	l.wbAnswered(id)
	l.wbFailed(id, "claude-whiteboard runs on Codex, and the PR is flagged (Codex flagged · judge claude-judge)")
	if runs := l.wbRuns(lpr.ID); len(runs) != 0 {
		t.Fatalf("whiteboard runs %+v on a PR flagged through a link", runs)
	}

	c := wbHarness(t, false)
	wbWriter(c.harness, wbDone(wbSession))
	cpr := c.wbReviewed()
	c.flagOwn(2)
	id = c.wbRequest()
	c.wbAnswered(id)
	c.settle()
	if res := c.wantDone(id); res != "writing the whiteboard of a1a1a1a in review1" {
		t.Fatalf("a Claude writer on a Codex-flagged PR = %q", res)
	}
	if runs := c.wbRuns(cpr.ID); len(runs) != 1 {
		t.Fatalf("whiteboard runs %+v, want the Claude writer's", runs)
	}
}

package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// coreHerdr is an evalHerdr as magnum's panes show through the bridge on
// herdr-core (herdrshim): a hint backend whose agents carry no
// agent_session, whose agent's pane shows the agent's own process group in
// the foreground (its shell stays the pane's) and Claude Code's bare
// composer on its screen, and whose agent quits at the enter that ends its
// exit keys; ctrl+c alone leaves it at its composer.
type coreHerdr struct {
	*evalHerdr
	group map[string]int // an agent's pane: its process group
}

var (
	_ agents.Herdr      = (*coreHerdr)(nil)
	_ agents.LeaderKeys = (*coreHerdr)(nil)
)

// coreShell is the pid of every pane's shell; coreComposer is Claude Code's
// screen at rest, its composer bare.
const (
	coreShell    = 10
	coreComposer = "⏺ Review written.\n\n──── PR #2 claude-review - talkable ─────────────────────\n❯ \n" +
		"────────────────────────────────────────────────────────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
)

func (h *coreHerdr) HintBackend() string { return terminal.BackendHerdrCore }

func (h *coreHerdr) AgentStart(ctx context.Context, o herdr.AgentStartOptions) (herdr.AgentStarted, error) {
	got, err := h.evalHerdr.AgentStart(ctx, o)
	if err != nil {
		return got, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.agents {
		if h.agents[i].PaneID == o.PaneID {
			h.agents[i].AgentSession = nil // the bridge reports none
		}
	}
	h.group[o.PaneID] = 4000 + len(h.starts)
	got.Agent.AgentSession = nil
	return got, nil
}

func (h *coreHerdr) PaneProcessInfo(_ context.Context, pane string) (herdr.ProcessInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if g, ok := h.group[pane]; ok {
		return herdr.ProcessInfo{PaneID: pane, ShellPID: coreShell, ForegroundPGID: g}, nil
	}
	return herdr.ProcessInfo{PaneID: pane, ShellPID: coreShell, ForegroundPGID: coreShell}, nil
}

func (h *coreHerdr) WaitIdleShell(ctx context.Context, pane string, timeout time.Duration) (herdr.ProcessInfo, error) {
	pi, _ := h.PaneProcessInfo(ctx, pane)
	if !herdr.IdleShell(pi) {
		return pi, fmt.Errorf("herdr-core pane %s: shell not idle after %s: %w", pane, timeout, herdr.ErrTimeout)
	}
	return pi, nil
}

// PaneGet is the pane with its agent and the agent's status, as the
// bridge gives them (herdrshim.paneOf), and no agent_session.
func (h *coreHerdr) PaneGet(ctx context.Context, pane string) (herdr.Pane, error) {
	p, err := h.evalHerdr.PaneGet(ctx, pane)
	if err != nil {
		return p, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.agents {
		if a.PaneID == pane {
			p.Agent, p.AgentStatus = a.Agent, a.AgentStatus
		}
	}
	return p, nil
}

// screen is pane's visible text: Claude's composer while its agent runs.
func (h *coreHerdr) screen(pane string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.group[pane]; ok {
		return coreComposer
	}
	return ""
}

func (h *coreHerdr) PaneRead(_ context.Context, pane string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	return herdr.ReadResult{PaneID: pane, Source: o.Source, Text: h.screen(pane)}, nil
}

func (h *coreHerdr) AgentRead(_ context.Context, target string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	h.mu.Lock()
	pane := ""
	for _, a := range h.agents {
		if a.Name == target || a.PaneID == target {
			pane = a.PaneID
		}
	}
	h.mu.Unlock()
	return herdr.ReadResult{PaneID: pane, Source: o.Source, Text: h.screen(pane)}, nil
}

// PaneSendKeys records the keys; an enter ends the pane's agent, whose
// shell is the pane's foreground again.
func (h *coreHerdr) PaneSendKeys(ctx context.Context, pane string, keys ...string) error {
	if err := h.evalHerdr.PaneSendKeys(ctx, pane, keys...); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Contains(keys, "enter") {
		delete(h.group, pane)
		h.agents = slices.DeleteFunc(h.agents, func(a herdr.AgentInfo) bool { return a.PaneID == pane })
	}
	return nil
}

// PaneSendKeysToLeader is the bridge's keys to a leader
// (agents.LeaderKeys): PaneSendKeys while the pane's agent's group is
// leader, else none (agent_not_ready).
func (h *coreHerdr) PaneSendKeysToLeader(ctx context.Context, pane string, leader int, keys ...string) error {
	h.mu.Lock()
	g, ok := h.group[pane]
	h.mu.Unlock()
	if !ok || g != leader {
		return &herdr.Error{Method: "pane.send_keys", Code: herdr.CodeAgentNotReady, Message: "another process leads the pane"}
	}
	return h.PaneSendKeys(ctx, pane, keys...)
}

// keysTo are the key presses sent to pane, one call per entry.
func (h *coreHerdr) keysTo(pane string) []string {
	var out []string
	for _, k := range h.sent() {
		if keys, ok := strings.CutPrefix(k, pane+":"); ok {
			out = append(out, keys)
		}
	}
	return out
}

// startOpts are the agent.start calls so far.
func (h *coreHerdr) startOpts() []herdr.AgentStartOptions {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.starts)
}

// newCoreHarness is a daemon whose agents are a real agents.Manager over a
// coreHerdr, their waits at once; git finds no change of a head (a PR's
// file list decides). It returns the harness, the view, the Manager and
// the agents' Claude config dir.
func newCoreHarness(t *testing.T) (*harness, *coreHerdr, *agents.Manager, string) {
	t.Helper()
	ch := &coreHerdr{evalHerdr: newEvalHerdr(), group: map[string]int{}}
	h, m, cli := newCoreHarnessOn(t, ch, ch, nil)
	return h, ch, m, cli
}

// newCoreHarnessOn is newCoreHarness over the view hd and hda (one value,
// as the engine and the agents take it), the agents' Deps changed by mod.
func newCoreHarnessOn(t *testing.T, hd Herdr, hda agents.Herdr, mod func(*agents.Deps)) (*harness, *agents.Manager, string) {
	t.Helper()
	var m *agents.Manager
	cli := t.TempDir()
	h := newHarness(t, func(hs *harness) {
		hs.d.Herdr = hd
		hs.d.Git = &projectGit{}
		run := &execx.Fake{Rules: []execx.Rule{
			{Prefix: []string{"codex", "login", "status"}, Result: execx.Result{Stdout: []byte("Logged in using ChatGPT\n")}},
			{Prefix: []string{"claude", "auth", "status"}, Result: execx.Result{Stdout: []byte(`{"loggedIn": true}`)}},
			{Prefix: []string{"zsh", "-ic", "whence -w codex"}, Result: execx.Result{Stdout: []byte("codex: function\n")}},
			{Prefix: []string{"zsh", "-ic", "whence -w claude"}, Result: execx.Result{Stdout: []byte("claude: function\n")}},
		}}
		d := agents.Deps{Herdr: hda, Store: hs.st, Refusals: agents.RegistryReader(hs.st), Runner: run, Config: hs.cfg, Layout: hs.layout,
			Clock: hs.clock.Now, CodexConfig: cli + "/codex.toml", ClaudeConfig: cli + "/claude.json",
			ClaudeSettings: cli + "/settings.json", ClaudeDir: cli, CodexHome: cli,
			Sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }}
		if mod != nil {
			mod(&d)
		}
		m = agents.New(d)
		hs.d.Agents = m
	})
	return h, m, cli
}

// claudeStarted is what the SessionStart hook of session s's Claude Code
// reports from its pane off herdr, its transcript written under the Claude
// config dir claudeDir: the start's adoption records conversation conv as
// the row's id, and the pane's proof (the conversation with the agent's
// process) is kept: the hook's ancestors (its shell 7390 first) name the
// pane's foreground, the agent that ran it.
func claudeStarted(t *testing.T, h *harness, ch *coreHerdr, m *agents.Manager, claudeDir string, s store.Session, conv string) {
	t.Helper()
	cwd := deref(s.Cwd)
	dir := filepath.Join(claudeDir, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(cwd, "-"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q}`+"\n", conv, cwd)
	if err := os.WriteFile(filepath.Join(dir, conv+".jsonl"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	pi, err := ch.PaneProcessInfo(h.ctx, deref(s.HerdrPaneID))
	if err != nil {
		t.Fatal(err)
	}
	m.Wake(h.ctx, agenthooks.Event{Agent: agents.KindClaude, Name: agenthooks.NameSessionStart, SessionID: conv,
		Source: "startup", PaneKey: deref(s.AgentName), Ancestors: []int{7390, pi.ForegroundPGID, 501}})
	got, err := h.st.SessionByID(h.ctx, s.ID)
	if err != nil || deref(got.SessionID) != conv {
		t.Fatalf("%s's row after its SessionStart hook = %+v, %v: want its conversation adopted", s.Role, got, err)
	}
}

// Off herdr (herdr-core, Rex) herdr reports no conversation of a pane, and
// the quit before the checkout moves sent no key, so every re-review whose
// head changed the agents' instructions failed its setup and never started.
// With the conversation named by the agent's own hooks from its pane, and
// the pane's agent the process that sent them, the quit reaches each Claude
// session (claude-review, claude-simplify) at its bare composer (ctrl+c,
// then /exit), parks its conversation while the slot has the reviewed
// head, and the round starts and resumes claude-review's on b2; the judge
// (Codex) does not reload its project config and gets no key.
func TestAReReviewOffHerdrQuitsClaudeBeforeTheCheckoutMovesAndTheRoundStarts(t *testing.T) {
	h, ch, m, claudeDir := newCoreHarness(t)
	h.reviewedPR(2, "b1")
	pr := h.pr(2)
	sessions, err := h.st.SessionsByPR(h.ctx, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	convs := map[int64]string{}
	for _, s := range sessions {
		if s.State == store.SessionLive && deref(s.AgentKind) == agents.KindClaude {
			convs[s.ID] = fmt.Sprintf("0d6f5a3e-7b1c-4f2a-9e8d-1c2b3a4d5e%02d", s.ID)
			claudeStarted(t, h, ch, m, claudeDir, s, convs[s.ID])
		}
	}
	if _, ok := convs[liveOf(t, h, pr, store.RoleClaude).ID]; !ok || len(convs) < 2 {
		t.Fatalf("Claude sessions %v: want claude-review's and another", convs)
	}
	judgePane := deref(liveOf(t, h, pr, store.RoleJudge).HerdrPaneID)

	h.advance(30 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2", files: []string{"app/models/order.rb", "CLAUDE.md"}})
	h.tick()
	h.advance(5 * time.Minute)
	h.tick()

	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d, want the re-review (last_error %q)", n, deref(h.pr(2).LastError))
	}
	for id, conv := range convs {
		old, err := h.st.SessionByID(h.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		pane := deref(old.HerdrPaneID)
		if got, want := ch.keysTo(pane), []string{"ctrl+c", "/+e+x+i+t+enter"}; !slices.Equal(got, want) {
			t.Fatalf("keys to %s's pane %s = %q, want %q", old.Role, pane, got, want)
		}
		if old.State != store.SessionParked || deref(old.SessionID) != conv {
			t.Fatalf("the quit %s session = %+v: want parked with its conversation", old.Role, old)
		}
		if old.Role == store.RoleClaude && !slices.ContainsFunc(ch.startOpts(), func(o herdr.AgentStartOptions) bool {
			return strings.Contains(o.Name, old.Role) && slices.Contains(o.Args, conv)
		}) {
			t.Fatalf("starts %+v: want claude-review resumed on b2 with its conversation", ch.startOpts())
		}
	}
	if evs := approvalEvents(t, h, 2, "round.project_reload_parked"); len(evs) != 1 ||
		!strings.HasPrefix(evs[0].Message, "claude-review, claude-simplify parked before the checkout moves") {
		t.Fatalf("round.project_reload_parked events = %+v, want one of both Claude sessions", evs)
	}
	if keys := ch.keysTo(judgePane); len(keys) != 0 {
		t.Fatalf("keys to the judge's pane: %q", keys)
	}
}

// liveOf is PR pr's live session of role.
func liveOf(t *testing.T, h *harness, pr store.PR, role string) store.Session {
	t.Helper()
	s, err := h.st.LiveSessionByPRRole(h.ctx, pr.ID, role)
	if err != nil {
		t.Fatalf("live %s of PR %d: %v", role, pr.ID, err)
	}
	return s
}

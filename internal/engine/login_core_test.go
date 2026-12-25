package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// loginCore is a coreHerdr with Claude Codes stuck on their login error:
// each is blocked for it, shows it above a bare composer, and leaves by no
// key at all, only by the signal to its process (end).
type loginCore struct {
	*coreHerdr
	stuck map[string]bool // by pane
}

var _ agents.LeaderKeys = (*loginCore)(nil)

const loginScreen = "  Please run /login · API Error: 401 Unauthorized\n\n"

func (h *loginCore) isStuck(pane string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stuck[pane]
}

// lose takes the login of pane's agent.
func (h *loginCore) lose(pane string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stuck[pane] = true
	for i := range h.agents {
		if h.agents[i].PaneID == pane {
			h.agents[i].AgentStatus, h.agents[i].BlockKind = herdr.StatusBlocked, herdr.BlockAuth
		}
	}
}

// end is a SIGTERM to process pid: the agent whose group it leads is gone,
// its pane a shell.
func (h *loginCore) end(pid int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for pane, g := range h.group {
		if g == pid {
			delete(h.group, pane)
			delete(h.stuck, pane)
			h.agents = slices.DeleteFunc(h.agents, func(a herdr.AgentInfo) bool { return a.PaneID == pane })
		}
	}
}

func (h *loginCore) PaneProcessInfo(ctx context.Context, pane string) (herdr.ProcessInfo, error) {
	pi, err := h.coreHerdr.PaneProcessInfo(ctx, pane)
	if err == nil && !herdr.IdleShell(pi) {
		pi.Foreground = []herdr.Process{{PID: pi.ForegroundPGID, Name: "2.1.336", Argv: []string{"claude"}}}
	}
	return pi, err
}

func (h *loginCore) PaneGet(ctx context.Context, pane string) (herdr.Pane, error) {
	p, err := h.coreHerdr.PaneGet(ctx, pane)
	if err == nil && h.isStuck(pane) {
		p.BlockKind = herdr.BlockAuth
	}
	return p, err
}

func (h *loginCore) PaneRead(ctx context.Context, pane string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	res, err := h.coreHerdr.PaneRead(ctx, pane, o)
	if h.isStuck(pane) {
		res.Text = loginScreen + res.Text
	}
	return res, err
}

func (h *loginCore) PaneSendKeys(ctx context.Context, pane string, keys ...string) error {
	if h.isStuck(pane) {
		return h.evalHerdr.PaneSendKeys(ctx, pane, keys...) // noted, and nothing comes of it
	}
	return h.coreHerdr.PaneSendKeys(ctx, pane, keys...)
}

func (h *loginCore) PaneSendKeysToLeader(ctx context.Context, pane string, leader int, keys ...string) error {
	if h.isStuck(pane) {
		return h.PaneSendKeys(ctx, pane, keys...)
	}
	return h.coreHerdr.PaneSendKeysToLeader(ctx, pane, leader, keys...)
}

// ps is this machine's process table: the panes' shell and their agents.
func (h *loginCore) ps(execx.Cmd) (execx.Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := fmt.Sprintf("%d 1 %d Ss Wed Oct 28 09:00:00 2026 /bin/zsh\n", coreShell, coreShell)
	for _, g := range h.group {
		out += fmt.Sprintf("%d %d %d S+ Wed Oct 28 10:15:00 2026 claude\n", g, coreShell, g)
	}
	return execx.Result{Stdout: []byte(out)}, nil
}

// The engine and the real agents.Manager together, over an agent that
// leaves only by the signal: its turn ends on the lost login, two pushes
// and a restart of the daemon come while it is gone, and once it is back
// one SIGTERM to its one process, and no key, ends it. The PR then gets one
// review, of the last push, and the agent's conversation is resumed.
func TestAnAgentThatOnlyASignalEndsIsReplacedByTheWholeDaemon(t *testing.T) {
	lc := &loginCore{coreHerdr: &coreHerdr{evalHerdr: newEvalHerdr(), group: map[string]int{}}, stuck: map[string]bool{}}
	var gone atomic.Bool
	var signals []string
	h, m, claudeDir := newCoreHarnessOn(t, lc, lc, func(d *agents.Deps) {
		run := d.Runner.(*execx.Fake)
		run.Rules = append([]execx.Rule{
			{Prefix: []string{"claude", "auth", "status"}, Fn: func(execx.Cmd) (execx.Result, error) {
				return execx.Result{Stdout: fmt.Appendf(nil, `{"loggedIn": %v}`, !gone.Load())}, nil
			}},
			{Prefix: []string{"ps"}, Fn: lc.ps},
		}, run.Rules...)
		d.Signal = func(pid int, sig syscall.Signal) error {
			lc.mu.Lock()
			signals = append(signals, fmt.Sprintf("%d %v", pid, sig))
			lc.mu.Unlock()
			if sig == syscall.SIGTERM {
				lc.end(pid)
			}
			return nil
		}
	})
	h.reviewedPR(2, "b1")
	pr := h.pr(2)
	s := liveOf(t, h, pr, store.RoleClaude)
	pane := deref(s.HerdrPaneID)
	const conv = "0d6f5a3e-7b1c-4f2a-9e8d-1c2b3a4d5e01"
	claudeStarted(t, h, lc.coreHerdr, m, claudeDir, s, conv)
	pid := lc.group[pane]

	// Its turn: magnum's prompt, then the error Claude Code records.
	h.advance(time.Minute)
	at := h.clock.Now()
	run, err := h.st.CreateRun(h.ctx, store.Run{PRID: pr.ID, Round: 1, Role: s.Role, SessionID: &s.ID, Kind: store.RunInitial,
		TargetSHA: "b1", Identity: pr.Identity, ReviewerLogin: "x", State: store.RunPending, PromptText: "Review the pull request."})
	if err == nil {
		err = h.st.TransitionRun(h.ctx, run.ID, nil, store.RunFailed, func(u *store.RunUpdate) {
			u.Set("submitted_at", at)
			u.Set("ended_at", at.Add(time.Minute))
			u.Set("outcome", pipeline.OutcomeLoginRequired)
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(claudeDir, "projects", "*", conv+".jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("transcripts %q, %v", files, err)
	}
	f, err := os.OpenFile(files[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, row := range []map[string]any{
		{"type": "user", "timestamp": at.Add(time.Second), "message": map[string]any{"role": "user", "content": run.PromptText}},
		{"type": "assistant", "timestamp": at.Add(time.Minute), "isApiErrorMessage": true, "error": "authentication_failed",
			"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "Please run /login"}}}},
	} {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	gone.Store(true)
	lc.lose(pane)
	h.e.PauseTool(h.ctx, pipeline.Pause{Kind: string(agents.HealthLoginRequired), Tool: agents.KindClaude, Detail: "login"})
	h.advance(2 * time.Minute)

	before := len(h.rd.all())
	h.ticks(20)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	h.ticks(20)
	h.restartDaemon()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b3"})
	h.ticks(20)
	if n := len(h.rd.all()) - before; n != 0 || len(signals) != 0 {
		t.Fatalf("while the login is gone: %d rounds, signals %q; want none", n, signals)
	}

	gone.Store(false)
	h.ticks(15)
	if want := []string{fmt.Sprintf("%d %v", pid, syscall.SIGTERM)}; !slices.Equal(signals, want) {
		t.Fatalf("signals %q, want %q (the PR is %s: %q)", signals, want, h.pr(2).State, deref(h.pr(2).LastError))
	}
	if keys := lc.keysTo(pane); len(keys) != 0 {
		t.Fatalf("keys to the stuck agent: %q, want none", keys)
	}
	rounds := h.rd.all()[before:]
	if len(rounds) != 1 || rounds[0].TargetSHA != "b3" {
		t.Fatalf("%d rounds after the login came back, want one, of b3: %+v", len(rounds), rounds)
	}
	h.wantState(2, store.PRReviewed)
	if !slices.ContainsFunc(lc.startOpts(), func(o herdr.AgentStartOptions) bool {
		return strings.Contains(o.Name, s.Role) && slices.Contains(o.Args, conv)
	}) {
		t.Fatalf("starts %+v: want its conversation resumed", lc.startOpts())
	}
}

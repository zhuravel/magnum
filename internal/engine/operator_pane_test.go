package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// hookedPanes is a fakePaneAgents whose sessions run the hooks of their
// settings file, as Claude does; without runs none does.
type hookedPanes struct {
	*fakePaneAgents
	runs     atomic.Bool
	once     bool   // the first session's alone run
	settings string // the last session's settings file
	args     []string
	cwd      string
}

func (f *hookedPanes) EnsureWorkspace(ctx context.Context, pr store.PR, cwd string, env map[string]string, label string,
	roles []config.Role) (agents.Workspace, error) {
	f.cwd = cwd
	return f.fakePaneAgents.EnsureWorkspace(ctx, pr, cwd, env, label, roles)
}

func (f *hookedPanes) StartAgent(ctx context.Context, pr store.PR, role config.Role, pane, resume string) error {
	f.args = role.Args
	if i := slices.Index(role.Args, "--settings"); i >= 0 {
		f.settings = role.Args[i+1]
	}
	if err := f.fakePaneAgents.StartAgent(ctx, pr, role, pane, resume); err != nil || !f.runs.Load() {
		return err
	}
	f.runs.Store(!f.once)
	return os.WriteFile(filepath.Join(filepath.Dir(f.settings), operatorReadyFile), nil, 0o600)
}

// says is what the Stop hook keeps of a turn.
func (f *hookedPanes) says(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.settings), operatorAnswerFile), []byte(text), 0o600); err != nil {
		t.Error(err)
	}
}

// operatorOnPanes is operatorSetup with the pane agent over ag.
func operatorOnPanes(t *testing.T, ag *hookedPanes) (*harness, *machineTools) {
	t.Helper()
	return operatorSetup(t, &fakeOperator{}, func(h *harness) {
		h.d.operatorAgents = paneOperators(paneDeps{
			Config: h.cfg, Layout: h.layout, Logger: h.d.Logger, Herdr: h.hd, Store: h.st, Now: h.clock.Now, OpenScratch: openScratch,
			Sleep: func(ctx context.Context, d time.Duration) error {
				if ag.runs.Load() {
					return sleepCtx(ctx, time.Millisecond)
				}
				h.advance(d + time.Second)
				return ctx.Err()
			},
			ObserveEvery: time.Millisecond, Poll: time.Millisecond, CloseWorkspace: h.hd.WorkspaceClose,
			Agents: func(st *store.Store, cfg *config.Config, layout paths.Layout, _ agents.WorkReader) paneAgents {
				ag.fakeAgents, ag.replies = &fakeAgents{st: st}, &h.replies
				ag.scratch, ag.cfg = layout.Scratch, cfg
				return ag
			},
		})
	})
}

// The agent starts with read tools alone, in an empty folder, with magnum's
// hooks as its only ones; its last message is its answer, and it is closed.
func TestTheOperatorAgentsPaneIsHeldToReads(t *testing.T) {
	ag := &hookedPanes{fakePaneAgents: &fakePaneAgents{}}
	ag.runs.Store(true)
	h, tools := operatorOnPanes(t, ag)
	ag.reply = func(n int, _ string) bool {
		if n == 1 {
			ag.says(t, opAnswer("repair review1"))
		} else {
			ag.says(t, opAnswer())
		}
		return true
	}
	n := len(tools.all())
	look(h)
	runs := operatorRunsOf(h)
	if len(runs) != 1 || runs[0].Outcome != "it answered" || len(runs[0].Steps) != 1 || len(tools.all()) != n+1 || len(ag.sent()) != 2 {
		t.Fatalf("runs %+v, tries %q, %d texts", runs, tools.all()[n:], len(ag.sent()))
	}
	line := strings.Join(ag.args, " ")
	for _, want := range []string{"--tools Read,Glob,Grep", "--setting-sources=", "--strict-mcp-config", "--disable-slash-commands", "--settings "} {
		if !strings.Contains(line, want) {
			t.Errorf("args %q have no %q", line, want)
		}
	}
	for _, not := range []string{"Bash", "Write", "Edit", "Task", "WebFetch", "--add-dir", "--mcp-config "} {
		if strings.Contains(line, not) {
			t.Errorf("args %q give it %s", line, not)
		}
	}
	if ag.cwd != filepath.Join(h.layout.Operator(), "desk") {
		t.Errorf("it works in %s", ag.cwd)
	}
	if ag.parks() != 1 {
		t.Errorf("%d parks, want its pane closed", ag.parks())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(ag.settings), learnScratch)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its scratch registry stays: %v", err)
	}

	var got struct {
		AutoMemoryEnabled, IncludeGitInstructions *bool
		Hooks                                     map[string][]struct {
			Matcher string
			Hooks   []struct{ Command, OnFailure string }
		}
	}
	b, err := os.ReadFile(ag.settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.AutoMemoryEnabled == nil || *got.AutoMemoryEnabled {
		t.Error("auto memory is on")
	}
	if got.IncludeGitInstructions == nil || *got.IncludeGitInstructions {
		t.Error("the git status of the folder it works in goes into its context")
	}
	if len(got.Hooks) != 3 {
		t.Fatalf("hooks %+v, want three", got.Hooks)
	}
	pre := got.Hooks["PreToolUse"][0]
	if c := pre.Hooks[0]; pre.Matcher != "*" || c.OnFailure != "block" || !strings.HasSuffix(c.Command, " || exit 2") ||
		!strings.Contains(c.Command, " operator-guard --own ") || strings.Contains(c.Command, h.slot("review1").Path) {
		t.Errorf("the guard is %+v", pre)
	}
	for _, ev := range []string{"Stop", "SessionStart"} {
		if c := got.Hooks[ev][0].Hooks[0]; c.OnFailure != "" || !strings.HasSuffix(c.Command, " || true") {
			t.Errorf("%s is %+v, want one that blocks nothing", ev, c)
		}
	}
}

// A session that does not prove its hooks runs without the guard: it gets no
// text and is closed.
func TestAnOperatorAgentWithoutItsHooksGetsNoText(t *testing.T) {
	ag := &hookedPanes{fakePaneAgents: &fakePaneAgents{}}
	h, _ := operatorOnPanes(t, ag)
	look(h)
	runs := operatorRunsOf(h)
	if len(runs) != 1 || !strings.Contains(runs[0].Outcome, "hooks did not run") || len(ag.sent()) != 0 || ag.parks() != 1 {
		t.Errorf("runs %+v, texts %q, %d parks; want none sent and it closed", runs, ag.sent(), ag.parks())
	}
	if !h.setupOf().Open() || h.setupOf().Operator != nil {
		t.Errorf("%+v, want the plain alert", h.setupOf())
	}
}

// The proof of the session before is none for the one after it.
func TestAnOperatorAgentThatStartsAgainProvesItsHooksAgain(t *testing.T) {
	ag := &hookedPanes{fakePaneAgents: &fakePaneAgents{}, once: true}
	ag.runs.Store(true)
	h, _ := operatorOnPanes(t, ag)
	h.cfg.Operator.Model, h.cfg.Operator.FallbackModels = "fable", []string{"opus"}
	ag.reply = func(int, string) bool { ag.setScreen(fableLimitScreen); return true }
	look(h)
	if runs := operatorRunsOf(h); len(runs) != 1 || !strings.Contains(runs[0].Outcome, "hooks did not run") || len(ag.sent()) != 1 {
		t.Errorf("runs %+v, %d texts; want one text and none to the second session", runs, len(ag.sent()))
	}
}

// Its model's own limit starts it again on the fallback, with the first text
// and its hooks proven anew; a turn that ends without a message is an empty
// answer, never the one before.
func TestTheOperatorAgentGoesOnOnItsFallback(t *testing.T) {
	ag := &hookedPanes{fakePaneAgents: &fakePaneAgents{}}
	ag.runs.Store(true)
	h, _ := operatorOnPanes(t, ag)
	h.cfg.Operator.Model, h.cfg.Operator.FallbackModels = "fable", []string{"opus"}
	ag.reply = func(n int, _ string) bool {
		switch n {
		case 1:
			ag.setScreen(fableLimitScreen)
		case 2:
			ag.setScreen("")
			ag.says(t, "prose")
		case 4:
			ag.says(t, opAnswer())
		}
		return true
	}
	look(h)
	sent := ag.sent()
	if len(sent) != 4 || sent[1] != sent[0] || !strings.Contains(sent[2], "not the JSON object") || !strings.Contains(sent[3], "there is no answer") {
		t.Fatalf("%d texts %q", len(sent), sent)
	}
	if got := with(ag.all(), "start_model:"); !slices.Equal(got, []string{"start_model:fable", "start_model:opus"}) {
		t.Errorf("models %q", got)
	}
	if runs := operatorRunsOf(h); runs[0].Outcome != "it answered" {
		t.Errorf("%+v", runs)
	}
}

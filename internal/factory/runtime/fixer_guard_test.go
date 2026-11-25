package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// Every step that starts, resumes, compacts or prompts a PR's fixer asks
// the engine's check first (GuardFixers; DECISIONS "The factory never runs
// Codex on a PR magnum flagged"), whatever step of the fix lane asked: a
// refusal starts, prompts and quits nothing and says why, and a wait (the
// flag cannot be read) is a *WaitError, as a pause's. Without a check the
// steps run as before.
func TestEveryFixerStepAsksTheEnginesCheckFirst(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	const head = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	g.fixRow(7, "example/shop", 41, head)
	role := g.role(config.FactoryFixerRole)
	role.Identity = "fixer-app"
	record := func(context.Context, store.Run) error { return nil }
	start := FixerStart{Work: 7, Key: "example/shop#41", Checkout: g.copy, Env: map[string]string{}, Role: role, Cycle: 1,
		Input: agents.FixPromptInput{HeadRef: "fix-totals", FixerLogin: "fixer-app[bot]", OwnPR: true}, Record: record}
	turn, err := g.r.StartFixer(g.ctx, start)
	if err != nil {
		t.Fatalf("StartFixer with no check: %v", err)
	}
	refused := errors.New("fx-fixer runs on Codex, and example/shop#41 is flagged (Codex flagged · judge claude-judge)")
	var asked []string
	g.r.GuardFixers(func(_ context.Context, work int64, r config.Role) error {
		if work != 7 {
			t.Errorf("the check was asked of PR work %d, want 7", work)
		}
		asked = append(asked, r.Name)
		return refused
	})
	prompts, starts := len(g.h.promptTexts()), len(g.h.startCalls())
	steps := []struct {
		name string
		run  func() error
	}{
		{"StartFixer", func() error { _, err := g.r.StartFixer(g.ctx, start); return err }},
		{"ResumeFixer", func() error {
			_, err := g.r.ResumeFixer(g.ctx, FixerResume{Work: 7, Key: start.Key, Checkout: g.copy, Env: start.Env, Role: role})
			return err
		}},
		{"PromptFixer", func() error { _, err := g.r.PromptFixer(g.ctx, start); return err }},
		{"ContinueFixer", func() error {
			_, err := g.r.ContinueFixer(g.ctx, FixerContinue{Work: 7, Key: start.Key, Role: role, Env: start.Env, Cycle: 1, Paused: turn.Run,
				Text: func(store.Run) string { return "go on" }, Record: record})
			return err
		}},
		{"FreshFixer", func() error { _, err := g.r.FreshFixer(g.ctx, 7, role); return err }},
		{"CompactFixer", func() error { return g.r.CompactFixer(g.ctx, 7, role.Name) }},
	}
	for _, s := range steps {
		if err := s.run(); !errors.Is(err, refused) {
			t.Errorf("%s with the check refusing = %v, want the refusal", s.name, err)
		}
	}
	if len(asked) != len(steps) {
		t.Fatalf("the check was asked %d times (%v), want once per step", len(asked), asked)
	}
	if p := g.h.promptTexts(); len(p) != prompts {
		t.Fatalf("prompts %q went out past a refusal", p[prompts:])
	}
	if s := g.h.startCalls(); len(s) != starts {
		t.Fatalf("agents %v started past a refusal", s[starts:])
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, g.fixRow(7, "example/shop", 41, head).ID, role.Name); err != nil || s.State != store.SessionLive {
		t.Fatalf("the fixer's session %+v, %v after a refused fresh start, want it live as it was", s, err)
	}

	g.r.GuardFixers(func(context.Context, int64, config.Role) error {
		return &WaitError{Who: "codex flag", What: "whether Codex flagged example/shop#41 cannot be read"}
	})
	var wait *WaitError
	if _, err := g.r.StartFixer(g.ctx, start); !errors.As(err, &wait) || wait.Who != "codex flag" {
		t.Fatalf("StartFixer while the check waits = %v, want its wait", err)
	}
}

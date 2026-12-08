package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// gateSID is the conversation of a PR's Codex session that refused after
// its last read (a helper's refusal no round read), with no flag set.
const gateSID = "019a0c0d-0000-7000-8000-0000000000aa"

// The T6 fix-2 review's probe R1 (P2-1 a): a merged PR whose Codex judge
// session holds a refusal no read saw, and no flag. The retro reads the
// PR's Codex sessions before it hands the PR's content to a Codex
// classifier: the classifier gets no job, and the PR is flagged, as a
// refusal met anywhere else flags it.
func TestARetroReadsAPRsCodexSessionsBeforeACodexClassifier(t *testing.T) {
	storetest.Parallel(t)
	fc := &fakeClassifier{}
	var fx *linkFactory
	h := newHarness(t, withLinks(&fx), withClassifier(fc), codexClassifier)
	pr := retroPR(h, 7, 24*time.Hour)
	seedRetroGitHub(h, 7)
	s, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: "codex-judge", AgentKind: new(agents.KindCodex),
		SessionID: new(gateSID), State: store.SessionClosed})
	if err != nil {
		t.Fatal(err)
	}
	h.ag.mu.Lock()
	h.ag.refusals = map[int64]agents.TurnError{s.ID: nestedRefusal}
	h.ag.mu.Unlock()
	h.requestRetro(RetroPayload{})
	h.settle()
	fc.mu.Lock()
	jobs := len(fc.jobs)
	fc.mu.Unlock()
	h.ag.mu.Lock()
	reads := h.ag.refusalReads
	h.ag.mu.Unlock()
	f, flagged := h.e.codexFlagNow(h.ctx, pr.ID)
	if jobs != 0 || reads == 0 || !flagged || f.By != "the retro" {
		t.Fatalf("Codex classifier jobs %d, refusal reads %d, flag %+v (%v); want no job, a read, and the PR flagged by the retro",
			jobs, reads, f, flagged)
	}
}

// gateClassifier is a harness mod: the retro's classifier is the pane
// agent (paneClassifiers) on a real agents manager over herdr eh, so its
// gate reads the live work of each job (paneClassifier.liveWork).
func gateClassifier(eh *evalHerdr) func(*harness) {
	return func(h *harness) {
		cli := h.t.TempDir()
		a := &app.App{Logger: h.d.Logger, Runner: &execx.Fake{Rules: []execx.Rule{
			{Prefix: []string{"codex", "login", "status"}, Result: execx.Result{Stdout: []byte("Logged in using ChatGPT\n")}},
			{Prefix: []string{"zsh", "-ic", "whence -w codex"}, Result: execx.Result{Stdout: []byte("codex: function\n")}},
		}}}
		h.d.Classifier = paneClassifiers(paneDeps{Config: h.cfg, Layout: h.layout, Logger: h.d.Logger, Herdr: eh, Store: h.st,
			Now: h.clock.Now, OpenScratch: openScratch, ObserveEvery: time.Millisecond, Poll: time.Millisecond,
			Sleep: func(ctx context.Context, _ time.Duration) error { return sleepCtx(ctx, time.Millisecond) },
			Keys:  eh.AgentSendKeys, CloseWorkspace: eh.WorkspaceClose,
			Agents: func(st *store.Store, cfg *config.Config, layout paths.Layout, refusals agents.WorkReader) paneAgents {
				ad := learnAgentDeps(eh, a, st, cfg, layout, refusals)
				ad.Clock = h.clock.Now
				ad.CodexConfig, ad.ClaudeConfig, ad.ClaudeSettings = filepath.Join(cli, "codex.toml"), filepath.Join(cli, "claude.json"),
					filepath.Join(cli, "settings.json")
				ad.ClaudeDir, ad.CodexHome = cli, cli
				ad.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
				return agents.New(ad)
			}})
	}
}

// The gate (P2-1 a through the agents manager): a PR whose Codex session
// in the live registry holds a refusal no read saw, which the retro's own
// early read misses (a read that says clear), goes to no Codex classifier
// all the same: the classifier's manager reads the PR's live sessions
// before it starts Codex, so no agent starts and nothing is typed, and the
// PR is flagged.
func TestTheRetroClassifiersManagerReadsTheLivePRsCodexSessions(t *testing.T) {
	storetest.Parallel(t)
	eh := newEvalHerdr()
	var fx *linkFactory
	h := newHarness(t, withLinks(&fx), gateClassifier(eh), codexClassifier)
	pr := retroPR(h, 7, 24*time.Hour)
	seedRetroGitHub(h, 7)
	home := t.TempDir()
	at := h.clock.Now().Add(-26 * time.Hour)
	if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: "codex-judge", AgentKind: new(agents.KindCodex),
		SessionID: new(gateSID), State: store.SessionClosed, StartedAt: at, Env: map[string]string{"CODEX_HOME": home}}); err != nil {
		t.Fatal(err)
	}
	agentstest.RefusedRollout(t, home, gateSID, at) // the fake's own read (h.ag) says clear: the early read passes
	h.requestRetro(RetroPayload{})
	h.settle()
	eh.mu.Lock()
	starts, prompts := slices.Clone(eh.starts), slices.Clone(eh.prompts)
	eh.mu.Unlock()
	if len(starts) != 0 || len(prompts) != 0 {
		t.Fatalf("starts %+v, prompts %v; want no Codex agent started and nothing typed", starts, prompts)
	}
	f, flagged := h.e.codexFlagNow(h.ctx, pr.ID)
	if !flagged || f.By != "the retro" || f.Role != "codex-judge" {
		t.Fatalf("flag %+v (%v); want the PR flagged by the retro for codex-judge's refusal", f, flagged)
	}
}

// A refusal the classifier's gate finds in a live PR's session is that PR's:
// with two PRs given to one session, the one whose session refused is the
// one flagged (refusedJob), and a refusal of another registry names no run
// of the retro's scratch one.
func TestARefusalTheClassifiersGateFindsIsOfThePRWhoseSessionHoldsIt(t *testing.T) {
	c := &paneClassifier{paneAgent: &paneAgent{}, prs: map[int64]ClassifyJob{7: {PR: store.PR{ID: 7}}, 8: {PR: store.PR{ID: 8}}},
		whose: map[string]int64{sessionKey(app.RegistryReview, 41): 7, sessionKey(app.RegistryReview, 42): 8}}
	next := ClassifyJob{PR: store.PR{ID: 9}}
	err := &agents.RefusedError{Session: 41, Role: "codex-judge", Registry: app.RegistryReview}
	if got := c.refusedJob(err, next); got.PR.ID != 7 {
		t.Fatalf("refusedJob = PR %d, want 7, whose session refused", got.PR.ID)
	}
	c.saw = &ClassifyJob{PR: store.PR{ID: 8}}
	if got := c.refusedJob(&agents.RefusedError{Session: 3, Role: "learn"}, next); got.PR.ID != 8 {
		t.Fatalf("refusedJob of the agent's own session = PR %d, want 8, which it saw last", got.PR.ID)
	}
	if got := c.refusedJob(errors.Join(&agents.RefusedError{Session: 99, Registry: app.RegistryFactory}), next); got.PR.ID != 9 {
		t.Fatalf("refusedJob of an unknown live session = PR %d, want the job's 9", got.PR.ID)
	}
}

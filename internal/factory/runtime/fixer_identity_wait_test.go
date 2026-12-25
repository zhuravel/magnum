package runtime

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// identityFails makes the rig's identities fail with what fails returns,
// nil for an env as before.
func (g *rig) identityFails() (set func(err error)) {
	env, fails := g.identityEnv, error(nil)
	g.identityEnv = func(name string) (map[string]string, error) {
		if fails != nil {
			return nil, fails
		}
		return env(name)
	}
	g.restart()
	return func(err error) { fails = err }
}

// errIdentityDown is the answer of an identity whose token request timed out.
var errIdentityDown = fmt.Errorf("identity fixer-app: %w: connection timed out", agents.ErrIdentityUnavailable)

// wantIdentityWait fails t unless err is the wait for the fixer's identity,
// in words that name the identity and the cause.
func wantIdentityWait(t *testing.T, what string, err error) {
	t.Helper()
	wait, ok := errors.AsType[*WaitError](err)
	if !ok || wait.Who != WaitIdentity || !wait.Outage() || !strings.Contains(wait.What, "identity fixer-app") || !strings.Contains(wait.What, "connection timed out") {
		t.Fatalf("%s with no token = %v, want a wait that names the identity and the cause", what, err)
	}
}

// The token request that fails once while the fixer's next turn is due holds
// the turn alone: nothing is sent and no run is made, and the next try goes
// on in the same session.
func TestAFixersNextTurnWaitsOutItsIdentitysOutage(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	fails := g.identityFails()
	first := g.startFixerTurn(5, 7)
	g.endFixerTurn(5, "fix-conversation")
	live, prompts := g.fixerLive(5), len(g.h.promptTexts())
	next := FixerContinue{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: g.fixerRole("fixer-app"), Cycle: 1, Paused: first.Run,
		Text: func(store.Run) string { return "Now push." }}

	fails(errIdentityDown)
	_, err := g.r.ContinueFixer(g.ctx, next)
	wantIdentityWait(t, "ContinueFixer", err)
	if n := len(g.h.promptTexts()); n != prompts || store.Deref(g.storeRun(first.Run).Outcome) == FixerContinued {
		t.Fatalf("the held turn sent %d prompts, its last run %+v; want none sent and the run as it was", n-prompts, g.storeRun(first.Run))
	}
	fails(nil)
	turn, err := g.r.ContinueFixer(g.ctx, next)
	if err != nil || turn.Run == "" || g.fixerLive(5).ID != live.ID {
		t.Fatalf("the next try = %+v, %v, want the turn in session %d", turn, err, live.ID)
	}
	if got := g.h.promptTexts(); len(got) != prompts+1 || got[prompts] != "Now push." {
		t.Fatalf("prompts %q, want the turn's one", got[prompts:])
	}
}

// Every other step of the fixer that needs its identity's env waits too: a
// first start (which parks no earlier fixer before it can start its own), a
// next cycle's resume and its prompt.
func TestEveryStepOfTheFixerWaitsOutItsIdentitysOutage(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	fails := g.identityFails()
	role := g.fixerRole("other-app")
	start := FixerStart{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: role, Cycle: 1,
		Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-2", OwnPR: true}}

	g.fixRow(6, "example/shop", 8, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	fresh := start
	fresh.Work, fresh.Key = 6, "example/shop#8"
	fails(errIdentityDown)
	_, err := g.r.StartFixer(g.ctx, fresh)
	wantIdentityWait(t, "StartFixer with no earlier fixer", err)
	if n := len(g.h.startCalls()); n != 0 {
		t.Fatalf("%d agents started with no identity", n)
	}

	fails(nil)
	g.startFixerTurn(5, 7) // an earlier loop's, as fixer-app
	g.endFixerTurn(5, "fix-conversation")
	left := g.fixerLive(5)
	fails(errIdentityDown)
	_, err = g.r.StartFixer(g.ctx, start)
	wantIdentityWait(t, "StartFixer", err)
	_, err = g.r.ResumeFixer(g.ctx, g.resumeOf(5, 7, nil, role))
	wantIdentityWait(t, "ResumeFixer", err)
	_, err = g.r.PromptFixer(g.ctx, start)
	wantIdentityWait(t, "PromptFixer", err)
	if s := g.fixerLive(5); s.ID != left.ID {
		t.Fatalf("the live fixer is session %d, want %d kept through the outage", s.ID, left.ID)
	}
	fails(nil)
	if turn, err := g.r.StartFixer(g.ctx, start); err != nil || !turn.Renewed {
		t.Fatalf("the start after the outage = %+v, %v, want it to say it parked another identity's fixer", turn, err)
	}
}

// A pane server that does not answer is an outage too, so the lane alerts
// once it lasts; no hold of the runtime's is one.
func TestAPaneServerThatDoesNotAnswerIsAnOutage(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	turn := g.startFixerTurn(5, 7)
	g.projectLoaded()
	g.endFixerTurn(5, "fix-conversation")
	if _, err := g.r.ParkReloading(g.ctx, 5); err != nil {
		t.Fatal(err)
	}
	g.h.mu.Lock()
	g.h.startErr = func(herdr.AgentStartOptions) error { return fmt.Errorf("herdr agent.start: %w", herdr.ErrUnavailable) }
	g.h.mu.Unlock()
	_, err := g.r.ContinueFixer(g.ctx, g.turnAfter(turn, g.fixerRole("fixer-app")))
	if wait, ok := errors.AsType[*WaitError](err); !ok || !wait.Outage() {
		t.Fatalf("the next turn with no pane server = %v, want an outage's wait", err)
	}
	for _, who := range []string{"memory", "restart", "daemon", pauseUsage, pauseLogin, pauseOverload, pauseAgent} {
		if (&WaitError{Who: who}).Outage() {
			t.Errorf("a wait for %s is an outage", who)
		}
	}
}

// A refusal of the credential, and an identity that is not declared, are no
// outage: the turn fails, with the cause in its words.
func TestAFixersTurnFailsOnAnIdentityNoLaterTryMakes(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"refused":      {errors.New("identity fixer-app: mint installation token: 401 Bad credentials"), "401 Bad credentials"},
		"not declared": {agents.ErrNoIdentity, "identity fixer-app does not resolve, so its pane would act as the posting identity"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.fixerIdentities(noreply("99"))
			fails := g.identityFails()
			first := g.startFixerTurn(5, 7)
			g.endFixerTurn(5, "fix-conversation")
			prompts := len(g.h.promptTexts())
			fails(tc.err)
			_, err := g.r.ContinueFixer(g.ctx, FixerContinue{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: g.fixerRole("fixer-app"), Cycle: 1,
				Paused: first.Run, Text: func(store.Run) string { return "Now push." }})
			if _, wait := errors.AsType[*WaitError](err); err == nil || wait || !strings.HasSuffix(err.Error(), tc.want) {
				t.Fatalf("ContinueFixer = %v, want a failure that ends %q", err, tc.want)
			}
			if n := len(g.h.promptTexts()); n != prompts {
				t.Fatalf("%d prompts sent without the identity", n-prompts)
			}
		})
	}
}

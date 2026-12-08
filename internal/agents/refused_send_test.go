package agents

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// typedSince is what magnum typed into any pane since the fake's counts
// in before: its prompts, its pane runs (commands) and its keys.
type typedCounts struct{ prompts, runs, keys int }

func (e *env) typedCounts() typedCounts {
	e.t.Helper()
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	return typedCounts{len(e.h.prompts), len(e.h.runs), len(e.h.keys)}
}

// refusedJudge is the judge's Codex session at work on run (codexTurn), on
// backend ("herdr", "rex", "herdr-core"), whose rollout holds the turn's
// prompt and a helper agent's refusal, written after the factory's or the
// round's last read of the session (the T4 fix-2 review's P2-1): no read of
// the session's has seen it. With limit, the helper's turn ended on a usage
// limit instead, before the turn.
func refusedJudge(t *testing.T, backend string, limit bool) (*env, store.Run) {
	t.Helper()
	e := newEnv(t)
	if backend != "herdr" {
		e = newHintEnv(t, backend)
	}
	home, run := e.codexTurn(true)
	const qa = "01a0fbf8-0000-7000-8000-0000000000b7"
	now := e.clock.Now()
	end := taskComplete(now.Add(-time.Second), cyberWords, CodexCyberPolicy)
	if limit {
		end = taskComplete(run.CreatedAt.Add(-time.Minute), "You've hit your usage limit. Try again at 4:05 PM.", "usage_limit_exceeded")
	}
	e.rolloutAt(home, now, codexUserMessage(run.CreatedAt.Add(time.Second), "review"),
		subAgentActivity(run.CreatedAt.Add(5*time.Second), "started", qa))
	helperRollout(t, home, qa, codexSID, run.CreatedAt.Add(5*time.Second), end)
	e.h.setAgentStatus(turnJudge, herdr.StatusIdle)
	e.observe()          // the prompt's record proven, where the records decide
	run = e.run1(run.ID) // as the observe pass left it
	return e, run
}

// refusedOf is the RefusedError err carries, naming the session's helper.
func refusedOf(t *testing.T, err error, s store.Session) {
	t.Helper()
	r, ok := errors.AsType[*RefusedError](err)
	if !ok || !errors.Is(err, ErrCodexRefused) || r.Session != s.ID || r.End.Info != CodexCyberPolicy ||
		r.End.Helper != "01a0fbf8-0000-7000-8000-0000000000b7" {
		t.Fatalf("err = %v, want the session's refusal (a *RefusedError of helper ...b7)", err)
	}
}

// Codex never goes on with content it refused (DECISIONS "A refused helper
// agent ends the round"): before magnum types anything into a Codex
// session with a known id, it reads the session's refusals
// (SessionRefusal), on herdr, Rex and herdr-core alike (the T4 fix-2
// review's P2-1). A refusal no read had seen types nothing, through every
// path a text takes: a prompt (Prompt, Submit), a note (Tell), magnum's
// own command (/compact). Each returns a *RefusedError carrying the
// refusal; Prompt abandons the run it made, and a Submit's run stays
// pending, as a run refused before its prompt left does.
func TestATextIntoACodexSessionThatRefusedTypesNothing(t *testing.T) {
	for _, backend := range []string{"herdr", "rex", "herdr-core"} {
		t.Run(backend+" prompt", func(t *testing.T) {
			e, _ := refusedJudge(t, backend, false)
			before := e.typedCounts()
			id, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunContinue, "go on")
			refusedOf(t, err, e.session(RoleJudge))
			if got := e.typedCounts(); got != before {
				t.Fatalf("typed %+v after %+v, want nothing", got, before)
			}
			if ds := e.deliveries(id); len(ds) != 0 {
				t.Fatalf("records %+v, want none", ds)
			}
			if r := e.run1(id); r.State != store.RunAbandoned {
				t.Fatalf("run %s, want abandoned", r.State)
			}
		})
		t.Run(backend+" submit", func(t *testing.T) {
			e, _ := refusedJudge(t, backend, false)
			before := e.typedCounts()
			run, err := e.m.NewRun(e.ctx, e.pr, RoleJudge, store.RunContinue, 1)
			if err != nil {
				t.Fatal(err)
			}
			refusedOf(t, e.m.Submit(e.ctx, run, "go on"), e.session(RoleJudge))
			if got := e.typedCounts(); got != before {
				t.Fatalf("typed %+v after %+v, want nothing", got, before)
			}
			if r := e.run1(run.ID); r.State != store.RunPending {
				t.Fatalf("run %s, want pending: nothing left", r.State)
			}
		})
		// The refusal read comes before any of Submit's own steps: no
		// /model, and no key to a dialog on the session's screen.
		t.Run(backend+" prompt, a dialog on screen", func(t *testing.T) {
			e, _ := refusedJudge(t, backend, false)
			e.h.mu.Lock()
			e.h.reads[turnJudge] = codexHooksScreen
			e.h.mu.Unlock()
			before := e.typedCounts()
			_, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunContinue, "go on")
			refusedOf(t, err, e.session(RoleJudge))
			if got := e.typedCounts(); got != before {
				t.Fatalf("typed %+v after %+v, want nothing, no key to the dialog either", got, before)
			}
		})
		// A refusal written while the prompt waits to be typed is read as
		// it is typed: nothing typed, the run still pending.
		t.Run(backend+" submit, the refusal written meanwhile", func(t *testing.T) {
			e, _ := refusedJudge(t, backend, true)
			helper := rolloutFile(t, e.m.d.CodexHome, "01a0fbf8-0000-7000-8000-0000000000b7")
			reads := 0
			e.h.mu.Lock()
			e.h.onRead = func(_ *fakeHerdr, _ string) { // Submit's look for a dialog, after its own refusal read
				if reads++; reads == 1 {
					appendRollout(t, helper, taskComplete(e.clock.Now(), cyberWords, CodexCyberPolicy))
				}
			}
			e.h.mu.Unlock()
			before := e.typedCounts()
			run, err := e.m.NewRun(e.ctx, e.pr, RoleJudge, store.RunContinue, 1)
			if err != nil {
				t.Fatal(err)
			}
			refusedOf(t, e.m.Submit(e.ctx, run, "go on"), e.session(RoleJudge))
			if got := e.typedCounts(); got.prompts != before.prompts || got.runs != before.runs {
				t.Fatalf("typed %+v after %+v, want nothing", got, before)
			}
			if r := e.run1(run.ID); r.State != store.RunPending {
				t.Fatalf("run %s, want pending: nothing left", r.State)
			}
		})
		t.Run(backend+" tell", func(t *testing.T) {
			e, run := refusedJudge(t, backend, false)
			before := e.typedCounts()
			refusedOf(t, e.m.Tell(e.ctx, run, "Time is up."), e.session(RoleJudge))
			if got := e.typedCounts(); got != before {
				t.Fatalf("typed %+v after %+v, want nothing (no interrupt either)", got, before)
			}
			if ds := e.deliveries(run.ID); slices.ContainsFunc(ds, func(d store.Delivery) bool { return d.What == store.DeliverTell }) {
				t.Fatalf("records %+v, want no note's", ds)
			}
		})
		t.Run(backend+" command", func(t *testing.T) {
			e, _ := refusedJudge(t, backend, false)
			s := e.session(RoleJudge)
			before := e.typedCounts()
			refusedOf(t, e.m.Compact(e.ctx, s), s)
			if got := e.typedCounts(); got != before {
				t.Fatalf("typed %+v after %+v, want nothing", got, before)
			}
		})
	}
}

// The T6 review's R3: a refusal in the session's own rollout, with no
// helper, holds a text as a helper's does: nothing typed, a *RefusedError
// that names no helper.
func TestATextIntoACodexSessionWhoseOwnTurnRefusedTypesNothing(t *testing.T) {
	e := newEnv(t)
	home, run := e.codexTurn(true)
	now := e.clock.Now()
	e.rolloutAt(home, now, codexUserMessage(run.CreatedAt.Add(time.Second), "review"),
		taskComplete(now.Add(-time.Second), cyberWords, CodexCyberPolicy))
	e.h.setAgentStatus(turnJudge, herdr.StatusIdle)
	e.observe()
	before := e.typedCounts()
	next, err := e.m.NewRun(e.ctx, e.pr, RoleJudge, store.RunContinue, 1)
	if err != nil {
		t.Fatal(err)
	}
	err = e.m.Submit(e.ctx, next, "go on")
	if r, ok := errors.AsType[*RefusedError](err); !ok || r.End.Info != CodexCyberPolicy || r.End.Helper != "" {
		t.Fatalf("Submit = %v, want the session's own refusal (a *RefusedError naming no helper)", err)
	}
	if got := e.typedCounts(); got != before {
		t.Fatalf("typed %+v after %+v, want nothing", got, before)
	}
}

// Only a refusal holds a text: a usage limit Codex recorded before the
// turn types the next prompt and note as ever.
func TestAnEarlierUsageLimitHoldsNoText(t *testing.T) {
	for _, backend := range []string{"herdr", "rex", "herdr-core"} {
		t.Run(backend, func(t *testing.T) {
			e, run := refusedJudge(t, backend, true)
			before := e.typedCounts()
			if err := e.m.Tell(e.ctx, run, "Time is up."); err != nil {
				t.Fatalf("Tell = %v, want typed", err)
			}
			if got := e.typedCounts(); got.prompts == before.prompts {
				t.Fatalf("typed %+v after %+v, want the note", got, before)
			}
		})
	}
}

// A helper the session names whose rollout Codex had not written at a read
// (the turn's end, here) is looked for again at the next read before a
// text, however soon (the T6 fix-1 review's P2-1): its refusal, written a
// minute after that read, holds the prompt two minutes after it, on herdr,
// Rex and herdr-core alike. Only an observe pass's read of an idle session
// waits rolloutListAge for it (IdleRefusal).
func TestAHelperWrittenAfterAReadHoldsTheNextText(t *testing.T) {
	const qa = "01a0fbf8-0000-7000-8000-0000000000c7"
	for _, backend := range []string{"herdr", "rex", "herdr-core"} {
		t.Run(backend, func(t *testing.T) {
			e := newEnv(t)
			if backend != "herdr" {
				e = newHintEnv(t, backend)
			}
			home, run := e.codexTurn(true)
			e.rolloutAt(home, e.clock.Now(), codexUserMessage(run.CreatedAt.Add(time.Second), "review"),
				subAgentActivity(run.CreatedAt.Add(5*time.Second), "started", qa))
			e.h.setAgentStatus(turnJudge, herdr.StatusIdle)
			e.observe()
			if te, found, _ := e.m.SessionRefusal(e.session(RoleJudge)); found { // as the turn's end reads it: qa's rollout is not there yet
				t.Fatalf("the first read found %+v, want none", te)
			}
			e.clock.Add(time.Minute)
			helperRollout(t, home, qa, codexSID, run.CreatedAt.Add(5*time.Second), taskComplete(e.clock.Now(), cyberWords, CodexCyberPolicy))
			e.clock.Add(time.Minute)
			before := e.typedCounts()
			_, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunContinue, "go on")
			if r, ok := errors.AsType[*RefusedError](err); !ok || r.End.Info != CodexCyberPolicy || r.End.Helper != qa {
				t.Fatalf("Prompt = %v, want helper %s's refusal (a *RefusedError), nothing typed", err, qa)
			}
			if got := e.typedCounts(); got != before {
				t.Fatalf("typed %+v after %+v, want nothing", got, before)
			}
		})
	}
}

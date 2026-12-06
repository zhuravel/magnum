package agents

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// hintFake is the herdr fake as a backend whose agents report their own
// status through the pane (herdrshim on Rex and herdr-core): its status is
// the pane's, a hint, stamped (StatusAt) by the env's clock at the first
// snapshot that shows it.
type hintFake struct {
	*fakeHerdr
	backend string
	seen    *hintSeen
}

// hintSeen is each agent's status as a hintFake's snapshots last showed
// it, and its stamp.
type hintSeen struct {
	mu     sync.Mutex
	status map[string]herdr.Status
	at     map[string]time.Time
}

func (h hintFake) HintBackend() string { return h.backend }

func (h hintFake) Snapshot(ctx context.Context) (herdr.Snapshot, error) {
	snap, err := h.fakeHerdr.Snapshot(ctx)
	now := h.clock.Now()
	h.seen.mu.Lock()
	defer h.seen.mu.Unlock()
	for i := range snap.Agents {
		a := &snap.Agents[i]
		if st, ok := h.seen.status[a.Name]; !ok || st != a.AgentStatus {
			h.seen.status[a.Name], h.seen.at[a.Name] = a.AgentStatus, now
		}
		a.StatusAt = h.seen.at[a.Name]
	}
	return snap, err
}

// newHintEnv is newEnv whose Manager drives the herdr fake as hint backend
// backend.
func newHintEnv(t *testing.T, backend string) *env {
	t.Helper()
	e := newEnv(t)
	d := e.m.d
	d.Herdr = hintFake{fakeHerdr: e.h, backend: backend, seen: &hintSeen{status: map[string]herdr.Status{}, at: map[string]time.Time{}}}
	sleep := e.m.sleep
	e.m = New(d)
	e.m.sleep = sleep
	return e
}

// tallyRows are the raw rows of the tally the registry holds.
func (e *env) tallyRows() []map[string]any {
	e.t.Helper()
	v, _, err := e.st.GetKV(e.ctx, store.KVHookAgreement)
	if err != nil {
		e.t.Fatal(err)
	}
	var rows []map[string]any
	if v != "" {
		if err := json.Unmarshal([]byte(v), &rows); err != nil {
			e.t.Fatalf("the tally %q: %v", v, err)
		}
	}
	return rows
}

// shadow flushes the passes' tally and reads the pane backends'.
func (e *env) shadow() []HookAgreement {
	e.t.Helper()
	e.m.FlushHookTally(e.ctx)
	got, err := ReadShadowAgreement(e.ctx, e.st, e.clock.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

// On a backend whose agents report their own status (a hint: herdr-core,
// Rex), each pass compares the hooks' state with the pane's status, per
// backend, kind and hour, apart from herdr's own tally, which the pass
// leaves alone: ReadHookAgreement reads nothing of it.
func TestOnAHintBackendThePassesCompareTheHooksWithThePane(t *testing.T) {
	e := newHintEnv(t, "herdr-core")
	e.started()
	e.wake(e.hookEv(RoleClaude, agenthooks.NameSessionStart, claudeSID))
	e.wake(e.hookEv(RoleJudge, agenthooks.NameUserPromptSubmit, codexSID)) // the pane shows the judge idle
	for range 3 {
		e.clock.Add(10 * time.Second)
		e.observe()
	}
	want := []HookAgreement{
		{Kind: KindClaude, Panes: "herdr-core", Pair: PairHooksPane, Agreed: 3},
		{Kind: KindCodex, Panes: "herdr-core", Pair: PairHooksPane, Differed: 3},
	}
	if got := e.shadow(); !slices.Equal(got, want) {
		t.Fatalf("shadow = %+v, want %+v", got, want)
	}
	if got, _ := ReadHookAgreement(e.ctx, e.st, e.clock.Now()); len(got) != 0 {
		t.Fatalf("herdr's tally = %+v, want nothing: no herdr status was read", got)
	}
	for _, r := range e.tallyRows() {
		if r["panes"] != "herdr-core" || r["pair"] != PairHooksPane {
			t.Fatalf("row %v, want the backend and the pair named", r)
		}
	}
}

// On herdr the tally is as before: its rows name no backend and no pair,
// no turn end is counted, and the pane backends' tally holds nothing.
func TestOnHerdrTheTallyKeepsItsRowsAndCountsNoTurnEnd(t *testing.T) {
	e := newEnv(t)
	tr := e.claudeTranscript()
	e.claudeTurnDone(tr)
	e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID)) // ends the run
	e.clock.Add(10 * time.Second)
	e.observe()
	if got := e.shadow(); len(got) != 0 {
		t.Fatalf("shadow on herdr = %+v, want nothing", got)
	}
	rows := e.tallyRows()
	if len(rows) == 0 {
		t.Fatal("herdr's pass counted nothing")
	}
	for _, r := range rows {
		if _, ok := r["pair"]; ok {
			t.Fatalf("herdr's row %v names a pair", r)
		}
		if _, ok := r["panes"]; ok {
			t.Fatalf("herdr's row %v names a backend", r)
		}
	}
}

// At each turn an observe pass or a hook's look ends on a hint backend, the
// pane's status and the hooks' own state (never one the transcript moved)
// count against the transcript: did the turn end after the prompt? Per
// kind and hour.
func TestATurnEndOnAHintBackendCountsTheHooksAndThePaneAgainstTheTranscript(t *testing.T) {
	t.Run("all three agree", func(t *testing.T) {
		e := newHintEnv(t, "rex")
		tr := e.claudeTranscript()
		id := e.claudeTurnDone(tr)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID)) // the look ends the run
		if r := e.run1(id); r.State != store.RunEnded {
			t.Fatalf("run %s, want ended by the Stop", r.State)
		}
		want := []HookAgreement{
			{Kind: KindClaude, Panes: "rex", Pair: PairHooksTranscript, Agreed: 1},
			{Kind: KindClaude, Panes: "rex", Pair: PairPaneTranscript, Agreed: 1},
		}
		if got := e.shadow(); !slices.Equal(got, want) {
			t.Fatalf("shadow = %+v, want %+v", got, want)
		}
	})
	t.Run("the pane's idle ends no turn the transcript goes on with", func(t *testing.T) {
		e := newHintEnv(t, "herdr-core")
		tr := e.claudeTranscript()
		id := e.promptClaude()
		prompted := e.clock.Now()
		e.wake(e.hookEv(RoleClaude, agenthooks.NameUserPromptSubmit, claudeSID))
		tr.add(userPrompt(prompted, "/code-review"), assistantSays(prompted.Add(5*time.Second), "Reading the diff."))
		e.idleTicks(2) // the pane says idle twice: the transcript (S9's decider) says the turn goes on
		if r := e.run1(id); r.State == store.RunEnded {
			t.Fatalf("run %s, want the turn going on", r.State)
		}
		tr.add(turnEnded(e.clock.Now()))
		e.idleTicks(2)
		if r := e.run1(id); r.State != store.RunEnded {
			t.Fatalf("run %s, want ended at the transcript's turn end", r.State)
		}
		got := e.shadow()
		if i := slices.IndexFunc(got, func(a HookAgreement) bool { return a.Pair == PairHooksPane }); i < 0 || got[i].Differed != 2 || got[i].Agreed != 2 {
			t.Fatalf("shadow = %+v, want the hooks' working against the pane's idle twice, then both idle (the transcript moved the hooks)", got)
		}
		if i := slices.IndexFunc(got, func(a HookAgreement) bool { return a.Pair == PairPaneTranscript }); i < 0 || got[i].Agreed != 1 {
			t.Fatalf("shadow = %+v, want the pane's end agreeing with the transcript's", got)
		}
	})
	t.Run("the transcript moved the hooks, which never said the turn ended", func(t *testing.T) {
		e := newHintEnv(t, "herdr-core")
		tr := e.claudeTranscript()
		id := e.promptClaude()
		prompted := e.clock.Now()
		e.wake(e.hookEv(RoleClaude, agenthooks.NameUserPromptSubmit, claudeSID))
		tr.add(userPrompt(prompted, "/code-review"), turnEnded(prompted.Add(20*time.Second)))
		e.clock.Add(30 * time.Second)
		e.idleTicks(2)
		if r := e.run1(id); r.State != store.RunEnded {
			t.Fatalf("run %s, want ended by the pane", r.State)
		}
		got := e.shadow()
		if i := slices.IndexFunc(got, func(a HookAgreement) bool { return a.Pair == PairHooksTranscript }); i < 0 || got[i].Differed != 1 {
			t.Fatalf("shadow = %+v, want the hooks' own working counted against the transcript's end", got)
		}
		if i := slices.IndexFunc(got, func(a HookAgreement) bool { return a.Pair == PairPaneTranscript }); i < 0 || got[i].Agreed != 1 {
			t.Fatalf("shadow = %+v, want the pane's end agreeing with the transcript's", got)
		}
	})
	t.Run("the rollout moved a Codex session's hooks", func(t *testing.T) {
		e := newHintEnv(t, "rex")
		home, run := e.codexTurn(true)
		e.wake(e.hookEv(RoleJudge, agenthooks.NameUserPromptSubmit, codexSID))
		done := func() {
			now := e.clock.Now()
			e.rolloutAt(home, now, taskComplete(now, "", ""))
		}
		if tick := e.codexIdleTicks(3, done); tick == 0 {
			t.Fatalf("run %s never ended", run.ID)
		}
		got := e.shadow()
		if i := slices.IndexFunc(got, func(a HookAgreement) bool { return a.Kind == KindCodex && a.Pair == PairHooksTranscript }); i < 0 || got[i].Differed != 1 {
			t.Fatalf("shadow = %+v, want the hooks' own working counted against the rollout's end", got)
		}
		if i := slices.IndexFunc(got, func(a HookAgreement) bool { return a.Kind == KindCodex && a.Pair == PairPaneTranscript }); i < 0 || got[i].Agreed != 1 {
			t.Fatalf("shadow = %+v, want the pane's end agreeing with the rollout's", got)
		}
	})
	t.Run("per hour", func(t *testing.T) {
		e := newHintEnv(t, "rex")
		tr := e.claudeTranscript()
		e.claudeTurnDone(tr)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
		e.m.FlushHookTally(e.ctx)
		e.clock.Add(time.Hour)
		id, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunInitial, "/code-review again")
		if err != nil {
			t.Fatal(err)
		}
		prompted := e.clock.Now()
		e.h.setAgentStatus(claudeAgent, herdr.StatusWorking)
		e.clock.Add(10 * time.Second)
		e.observe()
		tr.add(userPrompt(prompted, "/code-review again"), turnEnded(prompted.Add(15*time.Second)))
		e.clock.Add(10 * time.Second)
		e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
		if r := e.run1(id); r.State != store.RunEnded {
			t.Fatalf("second run %s, want ended", r.State)
		}
		e.m.FlushHookTally(e.ctx)
		hours := map[string]bool{}
		for _, r := range e.tallyRows() {
			if r["pair"] == PairPaneTranscript {
				hours[r["hour"].(string)] = true
			}
		}
		if len(hours) != 2 {
			t.Fatalf("turn-end rows in hours %v, want two hours", hours)
		}
		for _, a := range e.shadow() {
			if a.Pair == PairPaneTranscript && a.Agreed != 2 {
				t.Fatalf("pane/transcript = %+v, want the two hours summed", a)
			}
		}
	})
}

// Claude Code writes no turn_duration for some of its Stops. On a hint
// backend the turn-end tally reads the transcript as the decider does (the
// main thread's assistant entry that stopped on end_turn, no work after
// it, ends the turn), so a pane idle and the hooks' own Stop at such an end
// count as agreeing with it, never as a disagreement. On herdr the
// transcript ends a turn by its turn_duration alone, as before: an end_turn
// with none moves no hooks' state.
func TestAClaudeTurnEndWithNoTurnDurationCountsAsEndedInTheShadowTally(t *testing.T) {
	endTurn := func(at time.Time) tline { return stopped(assistantSays(at, "Report written."), "end_turn") }
	t.Run("on a hint backend", func(t *testing.T) {
		e := newHintEnv(t, "rex")
		tr := e.claudeTranscript()
		id := e.promptClaude()
		prompted := e.clock.Now()
		e.clock.Add(30 * time.Second)
		if o := e.observe()[RoleClaude]; o.Status != herdr.StatusWorking {
			t.Fatalf("working reading = %+v", o)
		}
		tr.add(userPrompt(prompted, "/code-review"), endTurn(prompted.Add(20*time.Second)))
		e.clock.Add(5 * time.Second)
		e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID)) // the look ends the run
		if r := e.run1(id); r.State != store.RunEnded {
			t.Fatalf("run %s, want ended by the Stop", r.State)
		}
		want := []HookAgreement{
			{Kind: KindClaude, Panes: "rex", Pair: PairHooksTranscript, Agreed: 1},
			{Kind: KindClaude, Panes: "rex", Pair: PairPaneTranscript, Agreed: 1},
		}
		if got := e.shadow(); !slices.Equal(got, want) {
			t.Fatalf("shadow = %+v, want %+v: the transcript's end_turn ended the turn", got, want)
		}
	})
	t.Run("on herdr", func(t *testing.T) {
		e := newEnv(t)
		tr := e.claudeTranscript()
		e.promptClaude()
		s := e.session(RoleClaude)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameUserPromptSubmit, claudeSID))
		said := e.clock.Now()
		tr.add(userPrompt(said, "/code-review"), endTurn(said.Add(20*time.Second)))
		e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
		e.clock.Add(30 * time.Second)
		e.observe()
		if got := e.m.hookStateOf(s.ID); got != HookWorking {
			t.Fatalf("hooks' state after an end_turn with no turn_duration on herdr: %q, want still working", got)
		}
	})
}

// On a hint backend a disagreement's event names the pane's status as what
// the hooks differed from, and the backend.
func TestOnAHintBackendADisagreementNamesThePane(t *testing.T) {
	e := newHintEnv(t, "herdr-core")
	e.started()
	e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
	e.h.setAgentStatus(claudeAgent, herdr.StatusWorking)
	for range 3 {
		e.clock.Add(10 * time.Second)
		e.observe()
	}
	e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
	e.clock.Add(10 * time.Second)
	e.observe()
	got := e.differs()
	if len(got) != 1 {
		t.Fatalf("events = %v, want one", got)
	}
	msg, _ := got[0]["message"].(string)
	if got[0]["panes"] != "herdr-core" || !strings.Contains(msg, "while its pane (herdr-core) said working") || strings.Contains(msg, "herdr's status") {
		t.Fatalf("event = %v", got[0])
	}
}

// The Manager over the terminal shim counts its agents' status as the
// pane's hint (New binds the shim to its names, the backend still named);
// over herdr's client it is herdr's.
func TestTheManagerOverTheShimIsAHintBackend(t *testing.T) {
	e, _ := newShimEnv(t)
	if got := e.m.hintBackend(); got != "rex" {
		t.Fatalf("over the shim: %q, want rex", got)
	}
	if got := newEnv(t).m.hintBackend(); got != "" {
		t.Fatalf("over herdr: %q, want none", got)
	}
}

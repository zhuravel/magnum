package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// shellStoppedKind is the event of a stop proven after its run ended.
const shellStoppedKind = "round.shell_stopped"

// paneAnswers sets whether the pane's server answers a read of pane: while
// it does not, a wait for the pane's idle shell fails with an error that is
// no timeout, so nothing says whether its command still runs.
func (e *env) paneAnswers(pane string, yes bool) {
	e.keys.mu.Lock()
	defer e.keys.mu.Unlock()
	if yes {
		delete(e.keys.waitErr, pane)
		return
	}
	if e.keys.waitErr == nil {
		e.keys.waitErr = map[string]error{}
	}
	e.keys.waitErr[pane] = fmt.Errorf("herdr pane.process_info: %w (hello: no reply in 10s)", herdr.ErrUnavailable)
}

// idleWaits is how often the round waited for pane's idle shell: once per
// try of a stop that found the pane's server away.
func (e *env) idleWaits(pane string) int {
	e.keys.mu.Lock()
	defer e.keys.mu.Unlock()
	n := 0
	for _, p := range e.keys.waits {
		if p == pane {
			n++
		}
	}
	return n
}

// waitTimesOut makes codex-review's run end as its wait for the done marker
// failing as a timeout (the case of 2026-12-24: one read of its pane timed
// out), with its pane's server away, so the stop after it proves nothing.
// It returns the pane.
func (e *env) waitTimesOut() string {
	pane := e.pane(agents.RoleCodexReview)
	e.ag.codex = func(f *fakeAgents, c codexCall) error {
		return fmt.Errorf("wait for %s: %w", c.Marker, agents.ErrTimeout)
	}
	e.paneAnswers(pane, false)
	return pane
}

// stillRunsWarnings are the round's warnings that a shell role's command
// still runs after its run ended.
func stillRunsWarnings(res RoundResult) []string {
	var out []string
	for _, w := range res.Warnings {
		if strings.Contains(w, "still runs after magnum ended its run") {
			out = append(out, w)
		}
	}
	return out
}

// A shell reviewer's command whose stop magnum could not prove (its pane's
// server answered nothing) is looked at again while the round waits for its
// other roles, every 30 seconds: on 2026-12-24 the command had in fact
// stopped, the pane's server answered again ten minutes later, and nothing
// looked until the operator aborted the round 26 minutes after. The try that
// proves the stop writes round.shell_stopped, with how long after the run's
// end.
func TestAnUnprovenShellStopIsTriedAgainWhileTheRoundRuns(t *testing.T) {
	e := newEnv(t)
	pane := e.waitTimesOut()
	var mu sync.Mutex
	var claude store.Run
	e.ag.behaviors[agents.RoleClaude] = []behavior{func(f *fakeAgents, run store.Run, text string) error {
		e.waitRun(agents.RoleCodexReview, target, store.RunFailed) // its stop was tried, and proved nothing
		e.paneAnswers(pane, true)
		mu.Lock()
		claude = run
		mu.Unlock()
		return nil // claude-review works on: the round waits for it
	}}
	e.ag.onStopShell = func(f *fakeAgents, run store.Run) error {
		mu.Lock()
		cur := claude
		mu.Unlock()
		return writeReport("## P2 something\n")(f, cur, "") // claude-review ends its turn once the stop is proven
	}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(911, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("result = %+v, %v; want posted", res, err)
	}
	if got := e.ag.stopped(); len(got) != 1 || got[0].Role != "codex-review" {
		t.Fatalf("StopShell calls = %+v, want the one of the try that found the pane's server back", got)
	}
	if n := e.idleWaits(pane); n != 2 {
		t.Errorf("%d waits for the pane's idle shell, want the run's stop and one try after it", n)
	}
	evs := e.eventsOf(shellStoppedKind)
	if len(evs) != 1 {
		t.Fatalf("%d %s events, want one: %+v", len(evs), shellStoppedKind, evs)
	}
	run := e.runOf(agents.RoleCodexReview, KindInitial)
	if want := "codex-review (run " + run.ID + "): its command is proven stopped 30s after its run ended"; evs[0].Level != "info" || evs[0].Message != want {
		t.Errorf("the event is %s %q, want info %q", evs[0].Level, evs[0].Message, want)
	}
	var data struct {
		Run, Role      string
		Seconds, Tries int
	}
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || data.Run != run.ID || data.Role != "codex-review" || data.Seconds != 30 || data.Tries != 1 {
		t.Errorf("the event's data = %+v (%v), want the run, its role, 30 seconds and one try", data, err)
	}
	if got := stillRunsWarnings(res); len(got) != 1 {
		t.Errorf("warnings %q, want the one of the run's own stop", got)
	}
	if run.State != store.RunFailed || store.Deref(run.Outcome) != ReportTimeout {
		t.Errorf("the run = %s %s, want it to keep its timeout", run.State, store.Deref(run.Outcome))
	}
}

// A stop still unproven when the round's roles are done is tried once more
// at the round's end, before the round's last event: a round whose other
// roles ended within the 30 seconds looks again all the same.
func TestAnUnprovenShellStopIsTriedAtTheRoundsEnd(t *testing.T) {
	e := newEnv(t)
	pane := e.waitTimesOut()
	post := e.judgePosts(912, "COMMENTED", "COMMENT").behavior(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{func(f *fakeAgents, run store.Run, text string) error {
		e.clock.Add(7 * time.Minute) // the judge's turn
		e.paneAnswers(pane, true)
		return post(f, run, text)
	}}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("result = %+v, %v; want posted", res, err)
	}
	if got := e.ag.stopped(); len(got) != 1 || got[0].Role != "codex-review" {
		t.Fatalf("StopShell calls = %+v, want the one at the round's end", got)
	}
	e.ag.mu.Lock()
	order := slices.Clone(e.ag.order)
	e.ag.mu.Unlock()
	if stop, judge := slices.Index(order, "stop:codex-review"), slices.Index(order, "submit:codex-judge"); judge < 0 || stop < judge {
		t.Errorf("calls %v, want the stop tried again after the judge's turn", order)
	}
	var kinds []string
	for _, ev := range e.events() {
		if ev.Kind == shellStoppedKind || ev.Kind == "round.end" {
			kinds = append(kinds, ev.Kind)
		}
	}
	if !slices.Equal(kinds, []string{shellStoppedKind, "round.end"}) {
		t.Fatalf("events %v, want the stop proven before the round's end is recorded", kinds)
	}
	if evs := e.eventsOf(shellStoppedKind); !strings.Contains(evs[0].Message, "proven stopped 7m0s after its run ended") {
		t.Errorf("the event says %q, want the 7 minutes since the run's end", evs[0].Message)
	}
}

// A round cut short (a shutdown, an abort) makes no last try: its roles get
// their one interrupt and the round ends at once, and the PR's next round
// looks at the pane before its checkout.
func TestARoundCutShortTriesNoStopAtItsEnd(t *testing.T) {
	e := newEnv(t)
	pane := e.waitTimesOut()
	e.ag.hangs = map[agents.Role]bool{agents.RoleClaude: true}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	cut := make(chan struct{})
	go func() {
		defer close(cut)
		e.waitRun(agents.RoleCodexReview, target, store.RunFailed)
		cancel()
	}()

	_, err := e.r.RunRound(ctx, e.input(KindInitial))
	<-cut
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunRound = %v, want the cancel", err)
	}
	if n := e.idleWaits(pane); n != 1 {
		t.Errorf("%d waits for the pane's idle shell, want only the run's own stop", n)
	}
	if evs := e.eventsOf(shellStoppedKind); len(evs) != 0 {
		t.Errorf("events %+v, want none: nothing proved the stop", evs)
	}
}

// A stop proven on a later try writes one event and no more: the tries that
// still prove nothing say nothing in the round's warnings, the event counts
// them and says how long after the run's end the stop was proven, and
// nothing looks at the run again, at the round's end either.
func TestAShellStopProvenLaterWritesOneEvent(t *testing.T) {
	e := newEnv(t)
	e.ag.codex = func(f *fakeAgents, c codexCall) error {
		return fmt.Errorf("wait for %s: %w", c.Marker, agents.ErrTimeout)
	}
	var mu sync.Mutex
	var claude store.Run
	stops := 0
	e.ag.behaviors[agents.RoleClaude] = []behavior{func(f *fakeAgents, run store.Run, text string) error {
		e.waitRun(agents.RoleCodexReview, target, store.RunFailed)
		mu.Lock()
		claude = run
		mu.Unlock()
		return nil // claude-review works on: the round waits for it
	}}
	// The pane is an idle shell, but a process of the command's job outlives
	// its signals until the fourth look (the run's own stop and three tries).
	e.ag.onStopShell = func(f *fakeAgents, run store.Run) error {
		mu.Lock()
		stops++
		n, cur := stops, claude
		mu.Unlock()
		if n < 4 {
			return errors.New("1 processes of its job still run after SIGKILL (sandbox-exec)")
		}
		return writeReport("## P2 something\n")(f, cur, "")
	}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(913, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("result = %+v, %v; want posted", res, err)
	}
	if n := len(e.ag.stopped()); n != 4 {
		t.Fatalf("%d StopShell calls, want the run's own stop and three tries, none after the stop was proven", n)
	}
	evs := e.eventsOf(shellStoppedKind)
	if len(evs) != 1 {
		t.Fatalf("%d %s events, want one: %+v", len(evs), shellStoppedKind, evs)
	}
	if !strings.Contains(evs[0].Message, "proven stopped 1m30s after its run ended") {
		t.Errorf("the event says %q, want the three tries' 30 seconds each", evs[0].Message)
	}
	var data struct{ Tries int }
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || data.Tries != 3 {
		t.Errorf("the event's data counts %d tries (%v), want 3", data.Tries, err)
	}
	if got := stillRunsWarnings(res); len(got) != 1 {
		t.Errorf("warnings %q, want one: a try that proves nothing adds none", got)
	}
}

package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// idleWaits is how often the round waited for pane's idle shell: a stop at
// a run's end and a restart's do, a later look never.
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
	return warningsWith(res, "still runs after magnum ended its run")
}

// warningsWith are the round's warnings that hold words.
func warningsWith(res RoundResult, words string) []string {
	var out []string
	for _, w := range res.Warnings {
		if strings.Contains(w, words) {
			out = append(out, w)
		}
	}
	return out
}

// errOutlivesKill is what a stop says while a process of the command's job
// outlives its signals.
var errOutlivesKill = errors.New("1 processes of its job still run after SIGKILL (sandbox-exec)")

// worksOn is claude-review at work for as long as the test likes: its turn
// goes on, so the round waits for it and looks again at codex-review's
// command, whose run it waits to see failed first. The func it returns ends
// claude-review's turn (it writes its report).
func (e *env) worksOn() func(f *fakeAgents) error {
	var mu sync.Mutex
	var claude store.Run
	e.ag.behaviors[agents.RoleClaude] = []behavior{func(f *fakeAgents, run store.Run, text string) error {
		e.waitRun(agents.RoleCodexReview, target, store.RunFailed) // its stop was tried, and proved nothing
		mu.Lock()
		claude = run
		mu.Unlock()
		return nil
	}}
	return func(f *fakeAgents) error {
		mu.Lock()
		cur := claude
		mu.Unlock()
		return writeReport("## P2 something\n")(f, cur, "")
	}
}

// gaps are the times between the looks, in order.
func gaps(looks []shellLook) []time.Duration {
	var out []time.Duration
	for i := 1; i < len(looks); i++ {
		out = append(out, looks[i].at.Sub(looks[i-1].at))
	}
	return out
}

// A shell reviewer's command whose stop magnum could not prove (its pane's
// server answered nothing) is looked at again while the round waits for its
// other roles, 30 seconds after the stop: on 2026-12-24 the command had in
// fact stopped, the pane's server answered again ten minutes later, and
// nothing looked until the operator aborted the round 26 minutes after. The
// look that proves the stop writes round.shell_stopped, with how long after
// the run's end. A look is no second stop: it waits for no idle shell and
// sends the pane no key.
func TestAnUnprovenShellStopIsTriedAgainWhileTheRoundRuns(t *testing.T) {
	e := newEnv(t)
	pane := e.waitTimesOut()
	done := e.worksOn()
	e.ag.onLook = func(ctx context.Context, f *fakeAgents, run store.Run) error {
		e.paneAnswers(pane, true) // the pane's server is back, and the pane is an idle shell
		return done(f)            // claude-review ends its turn once the stop is proven
	}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(911, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("result = %+v, %v; want posted", res, err)
	}
	if got := e.ag.looked(); len(got) != 1 || got[0].run.Role != "codex-review" {
		t.Fatalf("looks = %+v, want the one that found the pane's server back", got)
	}
	if got := e.ag.stopped(); len(got) != 0 {
		t.Errorf("StopShell calls = %+v, want none: herdr could not say at the run's end, and a look is no StopShell", got)
	}
	if n := e.idleWaits(pane); n != 1 {
		t.Errorf("%d waits for the pane's idle shell, want only the one of the run's own stop", n)
	}
	if got := e.paneSends(pane); len(got) != 1 {
		t.Errorf("the pane got %v, want only the ctrl+c of the run's end", got)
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
		t.Errorf("the event's data = %+v (%v), want the run, its role, 30 seconds and one look", data, err)
	}
	if got := stillRunsWarnings(res); len(got) != 1 {
		t.Errorf("warnings %q, want the one of the run's own stop", got)
	}
	if run.State != store.RunFailed || store.Deref(run.Outcome) != ReportTimeout {
		t.Errorf("the run = %s %s, want it to keep its timeout", run.State, store.Deref(run.Outcome))
	}
}

// A stop still unproven when the round's roles are done is looked at once
// more at the round's end, before the round's last event: a round whose
// other roles ended within the 30 seconds looks again all the same.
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
	if got := e.ag.looked(); len(got) != 1 || got[0].run.Role != "codex-review" {
		t.Fatalf("looks = %+v, want the one at the round's end", got)
	}
	e.ag.mu.Lock()
	order := slices.Clone(e.ag.order)
	e.ag.mu.Unlock()
	if look, judge := slices.Index(order, "look:codex-review"), slices.Index(order, "submit:codex-judge"); judge < 0 || look < judge {
		t.Errorf("calls %v, want the look after the judge's turn", order)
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
	if got := warningsWith(res, "at the round's end"); len(got) != 0 {
		t.Errorf("warnings %q, want none about a stop that was proven", got)
	}
}

// A run still unproven at the round's end says so once: one warning with
// its looks and the last look's cause, no event of a proven stop, and no
// second warning that its command still runs.
func TestARunStillUnprovenAtTheRoundsEndSaysSoOnce(t *testing.T) {
	e := newEnv(t)
	e.ag.codex = func(f *fakeAgents, c codexCall) error {
		return fmt.Errorf("wait for %s: %w", c.Marker, agents.ErrTimeout)
	}
	e.ag.onStopShell = func(*fakeAgents, store.Run) error { return errOutlivesKill }
	post := e.judgePosts(914, "COMMENTED", "COMMENT").behavior(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{func(f *fakeAgents, run store.Run, text string) error {
		e.clock.Add(4 * time.Minute) // the judge's turn
		return post(f, run, text)
	}}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("result = %+v, %v; want posted", res, err)
	}
	run := e.runOf(agents.RoleCodexReview, KindInitial)
	got := warningsWith(res, "at the round's end")
	if want := "codex-review (run " + run.ID + ") is still not proven stopped at the round's end, 4m0s after its run ended (1 look): " + errOutlivesKill.Error(); len(got) != 1 || got[0] != want {
		t.Fatalf("warnings %q, want the one %q", got, want)
	}
	if got := stillRunsWarnings(res); len(got) != 1 {
		t.Errorf("warnings %q, want the one of the run's own stop", got)
	}
	if evs := e.eventsOf(shellStoppedKind); len(evs) != 0 {
		t.Errorf("events %+v, want none: nothing proved the stop", evs)
	}
	if n := len(e.ag.stopped()); n != 1 {
		t.Errorf("%d StopShell calls, want the run's own alone", n)
	}
}

// A round cut short (a shutdown, an abort) makes no last look: its roles
// get their one interrupt and the round ends at once, and the PR's next
// round looks at the pane before its checkout.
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
	if n, looks := e.idleWaits(pane), e.ag.looked(); n != 1 || len(looks) != 0 {
		t.Errorf("%d waits for the pane's idle shell and looks %+v, want only the run's own stop", n, looks)
	}
	if evs := e.eventsOf(shellStoppedKind); len(evs) != 0 {
		t.Errorf("events %+v, want none: nothing proved the stop", evs)
	}
}

// A round that is cancelled while a look is in flight ends at once: the
// look runs under the round's context. The stop at a run's end ends even
// when the round does, and the looks ran as it did, so an abort or a
// shutdown waited for the pass, 10 to 40 seconds per unresolved run while
// the pane's server answered nothing, with the engine's shutdown wait at 30.
func TestARoundsCancelEndsALookAtOnce(t *testing.T) {
	e := newEnv(t)
	e.waitTimesOut()
	e.worksOn()
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	var outlived atomic.Bool
	// hung is a read of the pane whose server answers nothing: it ends when
	// its context does, and after 3 seconds says the context never did.
	hung := func(ctx context.Context) error {
		cancel() // the abort arrives while the look is in flight
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
			outlived.Store(true)
			return errors.New("the pane's server answers nothing")
		}
	}
	e.ag.onLook = func(ctx context.Context, f *fakeAgents, run store.Run) error { return hung(ctx) }
	e.keys.onWait = func(ctx context.Context, pane string, n int) error {
		if n == 1 {
			return nil // the stop at the run's end: it ends even when the round does
		}
		return hung(ctx)
	}

	began := time.Now()
	_, err := e.r.RunRound(ctx, e.input(KindInitial))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunRound = %v, want the cancel", err)
	}
	if outlived.Load() {
		t.Fatalf("the look outlived the round's cancel (the round took %s)", time.Since(began).Round(time.Millisecond))
	}
	if got := e.ag.looked(); len(got) != 1 {
		t.Fatalf("looks = %+v, want the one the cancel cut", got)
	}
	if evs := e.eventsOf(shellStoppedKind); len(evs) != 0 {
		t.Errorf("events %+v, want none: the look proved nothing", evs)
	}
	for _, ev := range e.eventsOf("round.warning") {
		if strings.Contains(ev.Message, "not proven stopped") {
			t.Errorf("the warning %q, want none from a look the cancel cut", ev.Message)
		}
	}
}

// A stop proven on a later look writes one event and no more: the looks
// that still prove nothing say nothing in the round's warnings, the event
// counts them and says how long after the run's end the stop was proven,
// and nothing looks at the run again, at the round's end either. The looks
// back off: 30 seconds after the run's stop, then 1 and 2 minutes apart,
// then every 5 minutes, so a process that outlives SIGKILL is not signalled
// twice a minute for the length of a judge's turn.
func TestAShellStopProvenLaterWritesOneEvent(t *testing.T) {
	e := newEnv(t)
	e.ag.codex = func(f *fakeAgents, c codexCall) error {
		return fmt.Errorf("wait for %s: %w", c.Marker, agents.ErrTimeout)
	}
	done := e.worksOn()
	// The pane is an idle shell, but a process of the command's job outlives
	// its signals until the fifth look.
	e.ag.onStopShell = func(*fakeAgents, store.Run) error { return errOutlivesKill }
	e.ag.onLook = func(ctx context.Context, f *fakeAgents, run store.Run) error {
		if len(f.looked()) < 5 {
			return errOutlivesKill
		}
		return done(f)
	}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(913, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("result = %+v, %v; want posted", res, err)
	}
	looks := e.ag.looked()
	if n := len(e.ag.stopped()); n != 1 || len(looks) != 5 {
		t.Fatalf("%d StopShell calls and %d looks, want the run's own stop and five looks, none after the stop was proven", n, len(looks))
	}
	if got, want := gaps(looks), []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 5 * time.Minute}; !slices.Equal(got, want) {
		t.Errorf("the looks came %v apart, want %v", got, want)
	}
	evs := e.eventsOf(shellStoppedKind)
	if len(evs) != 1 {
		t.Fatalf("%d %s events, want one: %+v", len(evs), shellStoppedKind, evs)
	}
	if !strings.Contains(evs[0].Message, "proven stopped 13m30s after its run ended") {
		t.Errorf("the event says %q, want 13m30s: the first look 30 seconds after the run's end, then 1, 2, 5 and 5 minutes", evs[0].Message)
	}
	var data struct{ Tries int }
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || data.Tries != 5 {
		t.Errorf("the event's data counts %d looks (%v), want 5", data.Tries, err)
	}
	if got := stillRunsWarnings(res); len(got) != 1 {
		t.Errorf("warnings %q, want one: a look that proves nothing adds none", got)
	}
	if got := warningsWith(res, "at the round's end"); len(got) != 0 {
		t.Errorf("warnings %q, want none about a stop that was proven", got)
	}
}

// A later look sends the pane no key and waits for no idle shell, whatever
// runs there: the run's end made its presses. A stop over again pressed
// ctrl+c twice more at every look, and for a custom role's line without the
// run token that key goes to whatever runs in the role's pane by then.
func TestALaterLookSendsNoKey(t *testing.T) {
	e := newEnv(t)
	pane := e.pane(agents.RoleCodexReview)
	e.ag.codex = func(f *fakeAgents, c codexCall) error {
		e.keys.run(c.Pane, 99) // the command goes on after every ctrl+c
		return fmt.Errorf("wait for %s: %w", c.Marker, agents.ErrTimeout)
	}
	done := e.worksOn()
	e.ag.onStopShell = func(*fakeAgents, store.Run) error { return errOutlivesKill }
	e.ag.onLook = func(ctx context.Context, f *fakeAgents, run store.Run) error {
		if len(f.looked()) < 3 {
			return errOutlivesKill
		}
		e.keys.run(pane, 0)
		return done(f)
	}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(915, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("result = %+v, %v; want posted", res, err)
	}
	if got := e.paneSends(pane); len(got) != shellStopPresses {
		t.Errorf("the pane got %d keys %v, want the %d ctrl+c of the run's end and none after", len(got), got, shellStopPresses)
	}
	if n := e.idleWaits(pane); n != shellStopPresses {
		t.Errorf("%d waits for the pane's idle shell, want the %d of the run's own stop", n, shellStopPresses)
	}
	if n := len(e.ag.stopped()); n != 1 {
		t.Errorf("%d StopShell calls, want the run's own alone", n)
	}
	if n := len(e.ag.looked()); n != 3 {
		t.Errorf("%d looks, want three", n)
	}
}

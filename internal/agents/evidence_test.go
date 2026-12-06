package agents

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// The decided state of an agent on a hint backend (evidence.go): one
// timeline per fact over the terminal fake, with fake transcripts. The
// shim's env stamps each report by its clock (shellBackend.stamp).

// hintPrompted prompts the claude-review agent over the shim, the agent
// reporting each of onPaste on the paste (none: the prompt stalls, the run
// submitted), with Claude's config dir in place and the session's id
// recorded, and returns its transcript, which holds nothing yet.
func hintPrompted(t *testing.T, onPaste []terminal.Status) (*env, *shellBackend, string, store.Run, *transcript) {
	t.Helper()
	var tx *transcript
	e, b, pane, run, _ := promptedOverShim(t, onPaste, func(e *env, _ *shellBackend, _ string) { tx = e.claudeTranscript() })
	if run.State != store.RunSubmitted && run.State != store.RunWorking {
		t.Fatalf("run %s after the prompt, want it in flight", run.State)
	}
	if err := e.st.UpdateSession(e.ctx, e.session(RoleClaude).ID, func(u *store.SessionUpdate) { u.Set("session_id", claudeSID) }); err != nil {
		t.Fatal(err)
	}
	run = e.run1(run.ID)
	return e, b, pane, run, tx
}

// passes runs n observe passes every gap and returns claude-review's
// observations.
func (e *env) passes(n int, gap time.Duration) []Observation {
	e.t.Helper()
	var out []Observation
	for range n {
		e.clock.Add(gap)
		out = append(out, e.observe()[RoleClaude])
	}
	return out
}

// keysTyped is what went into pane after its first n inputs, keys alone.
func keysTyped(b *shellBackend, pane string, n int) []string {
	return slices.DeleteFunc(slices.Clone(b.Typed(pane)[n:]), func(s string) bool { return !strings.HasPrefix(s, "key:") })
}

// A pane idle by a report from before the prompt ends no turn, however
// long it stays so: the agent may have stopped reporting. An idle it
// reports after the prompt, with the transcript showing nothing of the
// turn and the hooks silent, ends it after two readings CompletionGap
// apart, and an event says the transcript showed no end.
func TestAnOldPaneIdleEndsNoTurnOverTheShim(t *testing.T) {
	e, b, pane, run, _ := hintPrompted(t, nil) // no ack: the pane still says the idle of the start
	for _, o := range e.passes(6, 10*time.Second) {
		if o.Kind == ObsCompleted || o.Status == herdr.StatusIdle {
			t.Fatalf("observation %+v, want no idle: the pane's idle is from before the prompt", o)
		}
	}
	if r := e.run1(run.ID); r.State != store.RunSubmitted {
		t.Fatalf("run %s, want still submitted", r.State)
	}
	b.SetStatus(pane, KindClaude, terminal.StatusWorking)
	e.clock.Add(time.Second)
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	obs := e.passes(2, 5*time.Second)
	if obs[0].Kind == ObsCompleted || obs[1].Kind != ObsCompleted {
		t.Fatalf("observations %+v, want the second reading of a fresh idle to end the turn", obs)
	}
	evs := e.eventsOf("agent.transcript_missing")
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "showed no end of the turn") {
		t.Fatalf("events %+v, want one that says the transcript showed no end", evs)
	}
}

// A Stop hook with the transcript's turn end after the prompt, no work
// after it, ends the turn at once, though the pane still says working.
func TestAStopWithTheTranscriptsTurnEndEndsTheTurnAtOnceOverTheShim(t *testing.T) {
	e, _, _, run, tx := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
	at := e.clock.Now()
	tx.add(humanPrompt(at, "/code-review https://x high"), assistantSays(at.Add(2*time.Second), "Report written."),
		turnEnded(at.Add(3*time.Second)))
	e.clock.Add(5 * time.Second)
	e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
	if r := e.run1(run.ID); r.State != store.RunEnded {
		t.Fatalf("run %s after the Stop, want ended at once", r.State)
	}
	if evs := e.eventsOf("agent.transcript_missing"); len(evs) != 0 {
		t.Fatalf("events %+v, want none: the transcript ended the turn", evs)
	}
	got := e.shadow()
	if i := slices.IndexFunc(got, func(a HookAgreement) bool { return a.Pair == PairPaneTranscript }); i < 0 || got[i].Differed != 1 {
		t.Fatalf("shadow = %+v, want the pane's working counted against the transcript's end", got)
	}
}

// Claude Code writes no turn_duration for some of its Stops: the main
// thread's assistant entry that stopped on end_turn ends the turn all the
// same, so its Stop ends the turn at once, with no event that says the
// transcript showed no end; a task notification after that entry is work
// after the end, which the Stop does not end.
func TestAStopWithNoTurnDurationEndsTheTurnAtOnceOverTheShim(t *testing.T) {
	stopSummary := func(at time.Time) tline {
		return tline{"type": "system", "subtype": "stop_hook_summary", "timestamp": stamp(at), "sessionId": claudeSID}
	}
	t.Run("end_turn", func(t *testing.T) {
		e, b, pane, run, tx := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
		at := e.clock.Now()
		tx.add(humanPrompt(at, "/code-review https://x high"),
			stopped(assistantSays(at.Add(2*time.Second), "Report written."), "end_turn"), stopSummary(at.Add(3*time.Second)))
		e.clock.Add(5 * time.Second)
		b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
		if r := e.run1(run.ID); r.State != store.RunEnded {
			t.Fatalf("run %s after the Stop, want ended at once", r.State)
		}
		e.passes(3, 10*time.Second)
		if evs := e.eventsOf("agent.transcript_missing"); len(evs) != 0 {
			t.Fatalf("events %+v, want none: the transcript ended the turn", evs)
		}
	})
	t.Run("a task notification after it", func(t *testing.T) {
		e, b, pane, run, tx := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
		at := e.clock.Now()
		tx.add(humanPrompt(at, "/code-review https://x high"),
			stopped(assistantSays(at.Add(2*time.Second), "Checking."), "end_turn"), stopSummary(at.Add(3*time.Second)))
		tx.addAll(noticed(at.Add(4*time.Second), notificationText("toolu_x", "bgx", "completed")))
		e.clock.Add(5 * time.Second)
		b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
		if o := e.passes(1, time.Second)[0]; o.Kind == ObsCompleted || o.Status != herdr.StatusWorking {
			t.Fatalf("observation %+v, want working by the transcript", o)
		}
		if r := e.run1(run.ID); r.State == store.RunEnded {
			t.Fatalf("run %s, want still in flight", r.State)
		}
	})
}

// Claude ends its main turn (its Stop hook, the transcript's turn_duration)
// while background work it started runs, and works again with no new
// prompt (no UserPromptSubmit) once that work notifies it: neither the Stop
// nor the pane's idle ends the turn while the transcript shows it going on
// or the background work holds it; the turn ends at the turn end after the
// last work.
func TestAStopFollowedByMoreWorkEndsNoTurnOverTheShim(t *testing.T) {
	t.Run("work after the turn end", func(t *testing.T) {
		e, b, pane, run, tx := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
		e.wake(e.hookEv(RoleClaude, agenthooks.NameUserPromptSubmit, claudeSID))
		at := e.clock.Now()
		tx.add(humanPrompt(at, "/code-review https://x high"), assistantSays(at.Add(2*time.Second), "Checking."),
			turnEnded(at.Add(3*time.Second)))
		tx.addAll(noticed(at.Add(4*time.Second), notificationText("toolu_x", "bgx", "completed")))
		tx.add(assistantSays(at.Add(5*time.Second), "The specs passed; writing the report."))
		e.clock.Add(6 * time.Second)
		b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
		for _, o := range e.passes(4, 10*time.Second) {
			if o.Kind == ObsCompleted {
				t.Fatalf("observation %+v, want the turn going on", o)
			}
		}
		if r := e.run1(run.ID); r.State == store.RunEnded {
			t.Fatalf("run %s, want still in flight", r.State)
		}
		done := e.clock.Now()
		tx.add(assistantSays(done, "Report written."), turnEnded(done.Add(time.Second)))
		e.clock.Add(2 * time.Second)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
		if r := e.run1(run.ID); r.State != store.RunEnded {
			t.Fatalf("run %s after the last turn end and its Stop, want ended", r.State)
		}
	})
	t.Run("background work held", func(t *testing.T) {
		e, b, pane, run, tx := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
		at := e.clock.Now()
		tx.add(humanPrompt(at, "/code-review https://x high"))
		tx.addAll(bashInBackground(at.Add(time.Second), "toolu_bg", "bg1"))
		tx.add(assistantSays(at.Add(3*time.Second), "The specs run in the background."), turnEnded(at.Add(4*time.Second)))
		e.clock.Add(5 * time.Second)
		b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID))
		for _, o := range e.passes(4, 10*time.Second) {
			if o.Kind == ObsCompleted {
				t.Fatalf("observation %+v, want the background work to hold the turn", o)
			}
		}
		if r := e.run1(run.ID); r.State == store.RunEnded {
			t.Fatalf("run %s, want still in flight", r.State)
		}
	})
}

// A blocked pane, or the hooks' PermissionRequest, only starts a look at
// the screen: the composer with no dialog is no block and gets no key; a
// screen with neither is blocked by a dialog magnum does not know, which
// gets no key either; a permission prompt on screen is blocked and denied,
// also while the pane says working.
func TestAPaneBlockedWithNoDialogOnScreenSendsNoKeyOverTheShim(t *testing.T) {
	t.Run("the composer", func(t *testing.T) {
		e, b, pane, _, _ := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
		show(b, pane, claudeIdleScreen)
		b.SetStatus(pane, KindClaude, terminal.StatusBlocked)
		n := len(b.Typed(pane))
		o := e.passes(1, 10*time.Second)[0]
		if o.Kind == ObsBlocked || o.Status == herdr.StatusBlocked {
			t.Fatalf("observation %+v, want no block: the screen shows the composer and no dialog", o)
		}
		if keys := keysTyped(b, pane, n); len(keys) != 0 {
			t.Fatalf("keys %q, want none", keys)
		}
	})
	t.Run("neither", func(t *testing.T) {
		e, b, pane, _, _ := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
		show(b, pane, "Some screen magnum does not know\n  1. Go on\n  2. Stop\n")
		b.SetStatus(pane, KindClaude, terminal.StatusBlocked)
		n := len(b.Typed(pane))
		o := e.passes(1, 10*time.Second)[0]
		if o.Kind != ObsBlocked || o.Status != herdr.StatusBlocked {
			t.Fatalf("observation %+v, want blocked by a dialog magnum does not know", o)
		}
		if keys := keysTyped(b, pane, n); len(keys) != 0 {
			t.Fatalf("keys %q, want none", keys)
		}
	})
	t.Run("a permission prompt the hooks saw", func(t *testing.T) {
		e, b, pane, _, _ := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
		show(b, pane, claudeRmPrompt)
		e.wake(e.hookEv(RoleClaude, agenthooks.NamePermissionRequest, claudeSID))
		n := len(b.Typed(pane))
		o := e.passes(1, 10*time.Second)[0]
		if o.Status != herdr.StatusBlocked || (o.Kind != ObsPromptDenied && o.Kind != ObsBlocked) {
			t.Fatalf("observation %+v, want blocked by the prompt on screen", o)
		}
		if got := b.Typed(pane)[n:]; len(got) == 0 {
			t.Fatal("nothing typed, want the deny")
		}
	})
}

// With the pane reporting nothing (a CLI too old for OSC 7501, or one that
// stopped), the transcript's turn end still ends the turn, with no event:
// the transcript decided.
func TestWithThePaneSilentTheTranscriptEndsTheTurnOverTheShim(t *testing.T) {
	e, b, pane, run, tx := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
	b.SetStatus(pane, KindClaude, "")
	at := e.clock.Now()
	tx.add(humanPrompt(at, "/code-review https://x high"), assistantSays(at.Add(2*time.Second), "Report written."),
		turnEnded(at.Add(3*time.Second)))
	obs := e.passes(2, 5*time.Second)
	if obs[1].Kind != ObsCompleted {
		t.Fatalf("observations %+v, want the second reading to end the turn", obs)
	}
	if r := e.run1(run.ID); r.State != store.RunEnded {
		t.Fatalf("run %s, want ended", r.State)
	}
	if evs := e.eventsOf("agent.transcript_missing"); len(evs) != 0 {
		t.Fatalf("events %+v, want none", evs)
	}
}

// When the decided state and the pane's status differ for longer than an
// observe interval, one event says so when it ends, with the decider and
// the seconds; a short one, and herdr, write none.
func TestADisagreementWithThePaneIsWrittenOverTheShim(t *testing.T) {
	e, b, pane, _, tx := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
	e.wake(e.hookEv(RoleClaude, agenthooks.NameStop, claudeSID)) // the main turn's Stop: the hooks say idle
	at := e.clock.Now()
	tx.add(humanPrompt(at, "/code-review https://x high"))
	tx.addAll(bashInBackground(at.Add(time.Second), "toolu_bg", "bg1"))
	tx.add(assistantSays(at.Add(3*time.Second), "The specs run in the background."), turnEnded(at.Add(4*time.Second)))
	e.passes(4, 10*time.Second) // the transcript says the turn ended; the pane says working
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	e.passes(1, 10*time.Second)
	evs := e.eventsOf("agent.decided_differs")
	if len(evs) != 1 {
		t.Fatalf("events %+v, want one", evs)
	}
	if !strings.Contains(evs[0].Message, "decided idle (by the transcript) while its pane (rex) said working, for 30s") {
		t.Fatalf("event %q", evs[0].Message)
	}
	hooks := e.eventsOf(EventHookStateDiffers)
	if len(hooks) != 1 || !strings.Contains(hooks[0].Message, "its hooks said idle while its pane (rex) said working") {
		t.Fatalf("the hooks' events %+v, want one against the pane's own status", hooks)
	}
}

// On herdr nothing decides but herdr's status: the same timeline writes no
// disagreement and no missing transcript.
func TestOnHerdrTheDecidedStateIsNeverRead(t *testing.T) {
	e := newEnv(t)
	tr := e.claudeTranscript()
	id := e.promptClaude()
	at := e.clock.Now()
	tr.add(humanPrompt(at, "/code-review"), assistantSays(at.Add(2*time.Second), "Checking."))
	e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
	obs := e.passes(2, 5*time.Second)
	if obs[1].Kind != ObsCompleted || e.run1(id).State != store.RunEnded {
		t.Fatalf("observations %+v, want herdr's idle to end the turn the transcript goes on with", obs)
	}
	for _, kind := range []string{"agent.decided_differs", "agent.transcript_missing"} {
		if evs := e.eventsOf(kind); len(evs) != 0 {
			t.Fatalf("%s events %+v on herdr, want none", kind, evs)
		}
	}
}

// A Claude started over the shim waits for its composer with no dialog on
// screen, whatever its pane reports: a first-launch trust dialog shown with the
// pane idle is answered before the start returns, and the screen read again
// at once; a composer on screen lets the start go at once; a screen that
// never shows one gets the whole wait, the trust fallback at its end (a
// dialog that keeps coming back is answered codexReadyAnswers times, then
// once more), and the start goes on. A Codex start never waits here (its
// first prompt does), nor a start on herdr.
func TestAClaudeStartOverTheShimWaitsForItsComposer(t *testing.T) {
	t.Run("the trust dialog", func(t *testing.T) {
		e, b := newShimEnv(t)
		ws := e.workspace()
		pane := ws.Panes[RoleClaude]
		script(b, map[string]shimStart{KindClaude: {status: terminal.StatusIdle, screen: claudeTrustScreen}}, nil, func(p, key string) {
			switch key {
			case "down":
				show(b, p, claudeYesSelected)
			case "enter":
				show(b, p, claudeIdleScreen)
			}
		})
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), pane, ""); err != nil {
			t.Fatal(err)
		}
		if typed := b.Typed(pane); len(typed) != 3 || typed[1] != "key:down" || typed[2] != "key:enter" {
			t.Fatalf("typed %q, want the launch, then down and enter", typed)
		}
		if slices.Contains(e.slept, codexReadyPoll) {
			t.Fatalf("slept %v, want the screen read again at once after the answer", e.slept)
		}
	})
	t.Run("the composer", func(t *testing.T) {
		e, b := newShimEnv(t)
		script(b, atRest, nil, nil)
		ws := e.workspace()
		pane := ws.Panes[RoleClaude]
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), pane, ""); err != nil {
			t.Fatal(err)
		}
		if typed := b.Typed(pane); len(typed) != 1 {
			t.Fatalf("typed %q, want the launch alone", typed)
		}
		if len(e.slept) != 0 {
			t.Fatalf("slept %v, want no wait", e.slept)
		}
	})
	t.Run("no composer", func(t *testing.T) {
		e, b := newShimEnv(t)
		script(b, map[string]shimStart{KindClaude: {status: terminal.StatusIdle, screen: "Loading the plugins…\n"}}, nil, nil)
		ws := e.workspace()
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), ws.Panes[RoleClaude], ""); err != nil {
			t.Fatal(err)
		}
		if n := len(e.slept); n != int(CodexReadyTimeout/codexReadyPoll) || e.slept[0] != codexReadyPoll {
			t.Fatalf("slept %v, want a read every %s for %s", e.slept, codexReadyPoll, CodexReadyTimeout)
		}
		if s := e.session(RoleClaude); s.State != store.SessionLive {
			t.Fatalf("session %+v, want live: the start goes on", s)
		}
		e.logged(t, "showed no composer with no dialog within 30s")
	})
	t.Run("a trust dialog that comes back", func(t *testing.T) {
		e, b := newShimEnv(t)
		ws := e.workspace()
		pane := ws.Panes[RoleClaude]
		script(b, map[string]shimStart{KindClaude: {status: terminal.StatusIdle, screen: claudeTrustScreen}}, nil, func(p, key string) {
			switch key {
			case "down":
				show(b, p, claudeYesSelected)
			case "enter":
				show(b, p, claudeTrustScreen)
			}
		})
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), pane, ""); err != nil {
			t.Fatal(err)
		}
		if n := len(keysTyped(b, pane, 0)); n != 2*(codexReadyAnswers+1) {
			t.Fatalf("keys %q, want %d answers: the gate's and the fallback's at its bound", keysTyped(b, pane, 0), codexReadyAnswers+1)
		}
	})
	t.Run("codex", func(t *testing.T) {
		e, b := newShimEnv(t)
		script(b, map[string]shimStart{KindCodex: {status: terminal.StatusIdle, screen: "Loading…\n"}}, nil, nil)
		ws := e.workspace()
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], ""); err != nil {
			t.Fatal(err)
		}
		if len(e.slept) != 0 {
			t.Fatalf("slept %v, want no wait: Codex waits at its first prompt", e.slept)
		}
	})
	t.Run("herdr", func(t *testing.T) {
		e := newEnv(t)
		e.started()
		if len(e.slept) != 0 {
			t.Fatalf("slept %v, want no wait: herdr's start waits for the agent", e.slept)
		}
	})
}

// A prompt the pane acks as blocked is blocked only by a dialog on screen:
// with the composer and no dialog, Prompt says nothing of a block and the
// run is submitted for the observe pass to follow.
func TestABlockedAckWithNoDialogOnScreenIsNoBlockOverTheShim(t *testing.T) {
	_, b, _, run, err := promptedOverShim(t, []terminal.Status{terminal.StatusBlocked}, nil)
	if err != nil || run.State != store.RunSubmitted || sends(b) != 1 {
		t.Fatalf("Prompt = %v, run %+v after %d sends; want no error, submitted, one send", err, run, sends(b))
	}
}

// On herdr a prompt herdr acks as blocked is blocked by herdr's word,
// whatever the screen shows: the look at the screen is the hint backends'.
func TestOnHerdrABlockedAckIsABlockWhateverTheScreen(t *testing.T) {
	e := newEnv(t)
	e.started()
	e.h.promptStatus = herdr.StatusBlocked
	e.h.mu.Lock()
	e.h.reads[store.Deref(e.session(RoleJudge).AgentName)] = claudeIdleScreen
	e.h.mu.Unlock()
	id, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunInitial, "go")
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("Prompt = %v, want %v: herdr's ack", err, ErrBlocked)
	}
	if r := e.run1(id); r.State != store.RunSubmitted {
		t.Fatalf("run %s, want submitted", r.State)
	}
}

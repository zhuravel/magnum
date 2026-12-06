package agents

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// decided takes each fact from its decider (evidence.go): a dialog from the
// screen, the end of magnum's turn from the transcript (whatever the pane
// and the hooks say), and with the transcript showing no end and no growth
// the hooks working, or the pane by a report that answers the prompt; a
// pane's report from before the prompt decides nothing, and with no turn
// in flight the hooks working, else the pane.
func TestDecidedTakesEachFactFromItsDecider(t *testing.T) {
	type pane struct {
		st    herdr.Status
		fresh bool // reported after magnum began typing the prompt
	}
	cases := []struct {
		name    string
		pane    pane
		hooks   HookState
		lines   func(at time.Time) []tline // the transcript's
		stale   bool                       // the transcript last written long ago
		screen  string                     // "" leaves the composer
		noRead  bool                       // the screen cannot be read
		noRun   bool                       // no run of magnum's
		ran     string                     // the run's state ("" for submitted)
		kind    string                     // the session's kind ("" for claude)
		rollout bool                       // a Codex rollout ended under the session's id
		want    herdr.Status
		by      string
		missing bool
	}{
		{name: "the transcript's end over the pane at work", pane: pane{herdr.StatusWorking, true},
			lines: ended, want: herdr.StatusIdle, by: decidedByTranscript},
		{name: "an end_turn with no turn_duration over the pane at work", pane: pane{herdr.StatusWorking, true},
			lines: func(at time.Time) []tline {
				return []tline{humanPrompt(at, "/code-review"), stopped(assistantSays(at.Add(2*time.Second), "Report written."), "end_turn")}
			}, want: herdr.StatusIdle, by: decidedByTranscript},
		{name: "the transcript going on over the pane and the hooks idle", pane: pane{herdr.StatusIdle, true}, hooks: HookIdle,
			lines: going, want: herdr.StatusWorking, by: decidedByTranscript},
		{name: "work after the turn end", pane: pane{herdr.StatusIdle, true}, hooks: HookIdle,
			lines: func(at time.Time) []tline {
				return append(ended(at), noticed(at.Add(5*time.Second), notificationText("toolu_x", "bgx", "completed"))...)
			}, want: herdr.StatusWorking, by: decidedByTranscript},
		{name: "the hooks working, the transcript silent", pane: pane{herdr.StatusIdle, true}, hooks: HookWorking,
			want: herdr.StatusWorking, by: decidedByHooks},
		{name: "the pane working since the prompt", pane: pane{herdr.StatusWorking, true},
			want: herdr.StatusWorking, by: decidedByPane},
		{name: "the pane working from before the prompt", pane: pane{herdr.StatusWorking, false},
			want: herdr.StatusUnknown, by: decidedByNothing},
		{name: "the pane idle since the prompt", pane: pane{herdr.StatusIdle, true}, hooks: HookIdle,
			want: herdr.StatusIdle, by: decidedByPane, missing: true},
		{name: "the pane done since the prompt", pane: pane{herdr.StatusDone, true},
			want: herdr.StatusDone, by: decidedByPane, missing: true},
		{name: "the pane idle from before the prompt", pane: pane{herdr.StatusIdle, false},
			want: herdr.StatusUnknown, by: decidedByNothing},
		{name: "work the transcript stopped writing", pane: pane{herdr.StatusIdle, true}, lines: going, stale: true,
			want: herdr.StatusIdle, by: decidedByPane, missing: true},
		{name: "a kind with no transcript, whatever a rollout says", pane: pane{herdr.StatusIdle, true}, kind: KindDroid,
			rollout: true, want: herdr.StatusIdle, by: decidedByPane},
		{name: "no turn: the hooks working", pane: pane{herdr.StatusIdle, false}, hooks: HookWorking, noRun: true,
			want: herdr.StatusWorking, by: decidedByHooks},
		{name: "no turn: the pane", pane: pane{herdr.StatusIdle, false}, hooks: HookIdle, noRun: true,
			want: herdr.StatusIdle, by: decidedByPane},
		{name: "no turn: a run that ended, the pane working", pane: pane{herdr.StatusWorking, true}, lines: ended,
			ran: store.RunEnded, want: herdr.StatusWorking, by: decidedByPane},
		{name: "no turn: a run not typed yet", pane: pane{herdr.StatusIdle, true}, hooks: HookWorking, lines: ended,
			ran: store.RunPending, want: herdr.StatusWorking, by: decidedByHooks},
		{name: "blocked: the composer and no dialog", pane: pane{herdr.StatusBlocked, true}, lines: ended,
			want: herdr.StatusIdle, by: decidedByTranscript},
		{name: "blocked: a dialog", pane: pane{herdr.StatusBlocked, true}, lines: ended, screen: claudeRmPrompt,
			want: herdr.StatusBlocked, by: decidedByScreen},
		{name: "blocked: the trust dialog's cursor line", pane: pane{herdr.StatusBlocked, true}, lines: ended,
			screen: claudeTrustScreen, want: herdr.StatusBlocked, by: decidedByScreen},
		{name: "blocked: neither", pane: pane{herdr.StatusBlocked, true}, lines: ended, screen: "Pick one\n  1. Go on\n",
			want: herdr.StatusBlocked, by: decidedByScreen},
		{name: "no turn: blocked with the composer", pane: pane{herdr.StatusBlocked, true}, noRun: true,
			want: herdr.StatusUnknown, by: decidedByPane},
		{name: "blocked: no screen", pane: pane{herdr.StatusBlocked, true}, lines: ended, noRead: true,
			want: herdr.StatusBlocked, by: decidedByPane},
		{name: "the hooks blocked: a dialog", pane: pane{herdr.StatusWorking, true}, hooks: HookBlocked, screen: claudeRmPrompt,
			want: herdr.StatusBlocked, by: decidedByScreen},
		{name: "the hooks blocked: no screen", pane: pane{herdr.StatusWorking, true}, hooks: HookBlocked, noRead: true,
			want: herdr.StatusWorking, by: decidedByPane},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, b, paneID, run, tx := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
			s := e.session(RoleClaude)
			at := promptAt(s, run)
			if c.lines != nil {
				tx.add(c.lines(at)...)
			}
			if c.stale {
				old := e.clock.Now().Add(-time.Hour)
				if err := os.Chtimes(tx.path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			show(b, paneID, claudeIdleScreen)
			if c.screen != "" {
				show(b, paneID, c.screen)
			}
			if c.noRead {
				b.Fail("Read", errors.New("the server is gone"))
			}
			if c.hooks != "" {
				e.m.mu.Lock()
				e.m.hookStates[s.ID] = &hookShadow{kind: KindClaude, state: c.hooks, at: at, told: map[hookPair]bool{}}
				e.m.mu.Unlock()
			}
			if c.kind != "" {
				s.AgentKind = &c.kind
			}
			if c.rollout {
				home := t.TempDir()
				codexRolloutOf(t, home, claudeSID, at, taskComplete(at.Add(time.Second), "", ""))
				s.Env = map[string]string{"CODEX_HOME": home}
			}
			reportedAt := at.Add(time.Second)
			if !c.pane.fresh {
				reportedAt = run.CreatedAt.Add(-time.Second)
			}
			a := herdr.AgentInfo{PaneID: paneID, AgentStatus: c.pane.st, StatusAt: reportedAt}
			if c.ran != "" {
				run.State = c.ran
			}
			r := &run
			if c.noRun {
				r = nil
			}
			st, by, missing := e.m.decided(e.ctx, s, a, r, claudeSID, e.clock.Now())
			if st != c.want || by != c.by || missing != c.missing {
				t.Fatalf("decided = %s by %s (missing %v), want %s by %s (missing %v)", st, by, missing, c.want, c.by, c.missing)
			}
		})
	}
}

// ended is a turn the transcript shows ended after its prompt at at.
func ended(at time.Time) []tline {
	return []tline{humanPrompt(at, "/code-review"), assistantSays(at.Add(2*time.Second), "Report written."), turnEnded(at.Add(3 * time.Second))}
}

// going is a turn the transcript shows going on after its prompt at at.
func going(at time.Time) []tline {
	return []tline{humanPrompt(at, "/code-review"), assistantSays(at.Add(2*time.Second), "Reading the diff.")}
}

// The pane's reports answer a prompt from when magnum began typing it: the
// working that acks the prompt comes before the ack is taken (submitted_at,
// promptAt) and is the pane working since the prompt, also after a command
// magnum typed since (a rename); a report from before the typing is not,
// nor any after a daemon that did not type it started.
func TestThePanesAckIsAReportSinceThePrompt(t *testing.T) {
	e, _, _, run, _ := hintPrompted(t, []terminal.Status{terminal.StatusWorking})
	if o := e.passes(1, time.Second)[0]; o.Status != herdr.StatusWorking {
		t.Fatalf("observation %+v, want working by the ack's report", o)
	}
	s := e.session(RoleClaude)
	if err := e.m.typeText(e.ctx, s, "", store.DeliverCommand, "/rename review", func(func()) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if o := e.passes(1, time.Second)[0]; o.Status != herdr.StatusWorking {
		t.Fatalf("observation %+v after a command, want working by the ack's report still", o)
	}
	at := promptAt(s, run)
	typed := e.m.typingSince(s.ID, run, at)
	if !typed.Before(at) || typed.Before(run.CreatedAt) {
		t.Fatalf("typing since %s, want within the run (%s) and before its prompt's ack (%s)", typed, run.CreatedAt, at)
	}
	for _, other := range []time.Time{run.CreatedAt.Add(-time.Minute), at.Add(time.Second)} { // an earlier run's, a later text's
		e.m.mu.Lock()
		e.m.typing[s.ID] = other
		e.m.mu.Unlock()
		if got := e.m.typingSince(s.ID, run, at); !got.Equal(at) {
			t.Fatalf("typing since %s with the typing at %s, want the prompt's %s", got, other, at)
		}
	}
	if err := e.st.TransitionSession(e.ctx, s.ID, []string{store.SessionLive}, store.SessionParked, nil); err != nil {
		t.Fatal(err)
	}
	e.observe()
	e.m.mu.Lock()
	_, kept := e.m.typing[s.ID]
	e.m.mu.Unlock()
	if kept {
		t.Fatal("a parked session's typing time is kept, want it forgotten at the next pass")
	}
}

// What a transcript or rollout shows of the turn after its prompt at at:
// its newest entry that marks the turn decides (an end, or work), and one
// stamped at or before at says nothing; entries Claude Code writes itself
// around a command, a skill's body, a compaction's summary and a
// subagent's sidechain mark nothing.
func TestTheTurnPhaseOfATranscriptOrARollout(t *testing.T) {
	at := t0.Add(time.Minute)
	meta := userPrompt(at.Add(4*time.Second), "Base directory for this skill: /x")
	meta["isMeta"] = true
	summary := userPrompt(at.Add(4*time.Second), "This session is being continued.")
	summary["isCompactSummary"] = true
	side := assistantSays(at.Add(4*time.Second), "A subagent's work.")
	side["isSidechain"] = true
	apiError := assistantSays(at.Add(4*time.Second), "API Error: overloaded")
	apiError["isApiErrorMessage"] = true
	for _, c := range []struct {
		name  string
		lines []tline
		want  turnPhase
	}{
		{"nothing after the prompt", []tline{assistantSays(at.Add(-time.Second), "Ready.")}, turnSilent},
		{"the prompt stamped at it", []tline{humanPrompt(at, "/code-review")}, turnSilent},
		{"work", going(at), turnGoing},
		{"a turn end", ended(at), turnDone},
		{"a turn end before the prompt", []tline{turnEnded(at.Add(-time.Second))}, turnSilent},
		{"a notification after the end", append(ended(at), noticed(at.Add(4*time.Second), notificationText("t", "b", "completed"))...), turnGoing},
		{"a tool's result after the end", append(ended(at), toolResult(at.Add(4*time.Second), "t", "ok", nil, false)), turnGoing},
		{"esc's line", append(going(at), interruption(at.Add(4*time.Second), "p")), turnDone},
		{"an API error", append(going(at), apiError), turnDone},
		{"a command's record after the end", append(ended(at), userPrompt(at.Add(4*time.Second), "<command-name>/model</command-name>")), turnDone},
		{"a command's output after the end", append(ended(at), userPrompt(at.Add(4*time.Second), "<local-command-stdout>Set model</local-command-stdout>")), turnDone},
		{"a skill's body after the end", append(ended(at), meta), turnDone},
		{"a summary after the end", append(ended(at), summary), turnDone},
		{"a sidechain after the end", append(ended(at), side), turnDone},
	} {
		t.Run("claude: "+c.name, func(t *testing.T) {
			e := newEnv(t)
			tr := e.claudeTranscript()
			tr.add(c.lines...)
			if got, err := claudeTurnPhase(tr.path, at); err != nil || got != c.want {
				t.Fatalf("phase = %d (%v), want %d", got, err, c.want)
			}
		})
	}
	ts := func(d time.Duration) string { return at.Add(d).UTC().Format("2006-01-02T15:04:05.000Z") }
	event := func(d time.Duration, typ string) map[string]any {
		return map[string]any{"timestamp": ts(d), "type": "event_msg", "payload": map[string]any{"type": typ}}
	}
	for _, c := range []struct {
		name  string
		lines []map[string]any
		want  turnPhase
	}{
		{"nothing after the prompt", []map[string]any{event(-time.Second, "agent_message")}, turnSilent},
		{"work", []map[string]any{event(time.Second, "agent_message")}, turnGoing},
		{"a task_complete", []map[string]any{event(time.Second, "agent_message"), event(2*time.Second, "task_complete")}, turnDone},
		{"a turn_aborted", []map[string]any{event(time.Second, "agent_message"), event(2*time.Second, "turn_aborted")}, turnDone},
		{"a task_complete before the prompt", []map[string]any{event(-time.Second, "task_complete")}, turnSilent},
	} {
		t.Run("codex: "+c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			writeJSONL(t, path, c.lines)
			if got, err := codexTurnPhase(path, at); err != nil || got != c.want {
				t.Fatalf("phase = %d (%v), want %d", got, err, c.want)
			}
		})
	}
}

// writeJSONL writes lines, one JSON object each, to path.
func writeJSONL(t *testing.T, path string, lines []map[string]any) {
	t.Helper()
	tr := &transcript{t: t, path: path}
	for _, l := range lines {
		tr.add(tline(l))
	}
}

// A disagreement between the decided state and the pane is written once
// per session and pair, and only one that outlasted an observe interval;
// the sessions no longer live are forgotten.
func TestADisagreementIsWrittenOncePerPair(t *testing.T) {
	e, _ := newShimEnv(t)
	s := store.Session{ID: 7, PRID: 1, Role: string(RoleClaude)}
	at := e.clock.Now()
	read := func(st, pane herdr.Status, d time.Duration) {
		at = at.Add(d)
		e.m.compareDecided(e.ctx, s, st, decidedByTranscript, pane, at)
	}
	read(herdr.StatusIdle, herdr.StatusWorking, 0)
	read(herdr.StatusIdle, herdr.StatusWorking, time.Second)
	read(herdr.StatusIdle, herdr.StatusIdle, time.Second) // a short one ends
	if evs := e.eventsOf(EventDecidedDiffers); len(evs) != 0 {
		t.Fatalf("events %+v after a short disagreement, want none", evs)
	}
	for range 2 {
		read(herdr.StatusIdle, herdr.StatusWorking, time.Second)
		read(herdr.StatusIdle, herdr.StatusWorking, time.Minute)
		read(herdr.StatusWorking, herdr.StatusWorking, time.Second)
	}
	read(herdr.StatusWorking, herdr.StatusIdle, time.Second)
	read(herdr.StatusWorking, herdr.StatusIdle, time.Minute)
	read(herdr.StatusUnknown, herdr.StatusIdle, time.Second) // nothing to compare ends it
	evs := e.eventsOf(EventDecidedDiffers)
	if len(evs) != 2 {
		t.Fatalf("events %+v, want one per pair", evs)
	}
	e.m.forgetDecided([]store.Session{{ID: 8}})
	if len(e.m.decidedDiffs) != 0 {
		t.Fatalf("disagreements %v of sessions no longer live, want none", e.m.decidedDiffs)
	}
}

// A pane's report that its agent works counts as work since a time by its
// own stamp, not by when a pass saw it: a working report from before the
// typing, still shown, is no work since; one with no stamp (a backend that
// stamps none) counts from the snapshot that showed it. An idle report is no
// work at all.
func TestThePanesWorkCountsFromItsReportsStamp(t *testing.T) {
	e, _ := newShimEnv(t)
	typed := e.clock.Now()
	seen := typed.Add(time.Minute)
	for i, c := range []struct {
		name string
		a    herdr.AgentInfo
		want bool
	}{
		{"a working report from before the typing", herdr.AgentInfo{AgentStatus: herdr.StatusWorking, StatusAt: typed.Add(-time.Second)}, false},
		{"a working report since", herdr.AgentInfo{AgentStatus: herdr.StatusWorking, StatusAt: typed.Add(time.Second)}, true},
		{"a working report with no stamp", herdr.AgentInfo{AgentStatus: herdr.StatusWorking}, true},
		{"an idle report since", herdr.AgentInfo{AgentStatus: herdr.StatusIdle, StatusAt: typed.Add(time.Second)}, false},
	} {
		id := int64(i + 1)
		e.m.notePaneWork(id, c.a, seen)
		if got := e.m.paneWorkedSince(id, typed); got != c.want {
			t.Errorf("%s: worked since the typing = %v, want %v", c.name, got, c.want)
		}
	}
}

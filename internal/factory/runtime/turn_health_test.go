package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
)

// A finished turn's health reads only what that turn produced (bridge T4,
// the T3 review's P1-out): a usage limit, a logout or an overload an
// earlier turn left on the screen above the turn's prompt pauses nothing.
// The prompt's first line was cut with an ellipsis no screen shows, so the
// whole read was classified and its last health line won, an earlier
// turn's too.

// turnPrompt is a stage prompt as the factory's templates write one: a
// first line longer than any screen anchor, then more lines.
const turnPrompt = "You are an agent of the magnum factory, on the Jira issue PR-12345, a bug in talkable/talkable. " +
	"You work in the task's copy of the repository.\n\nYour role: reproduce the bug, and write what you found to findings-fx-repro.md."

// earlierLimit is a turn that ended on Claude's usage limit, as Claude Code
// shows it, and the blank line after it.
const earlierLimit = "⏺ I'll read the failing spec.\n  ⎿  You've hit your limit · resets 3pm (UTC)\n     /upgrade to increase your usage limit.\n\n"

// screenRule is a rule of Claude Code's composer.
var screenRule = strings.Repeat("─", 80)

// claudeAtRest is Claude Code's composer and status line under a turn
// that ended; codexAtRest Codex's.
var claudeAtRest = "\n" + screenRule + "\n❯ \n" + screenRule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"

const codexAtRest = "\n› Ask Codex to do anything\n\n  100% context left · ? for shortcuts\n"

// shown is prompt as an agent CLI shows it once submitted, after its mark
// (Claude Code's ">", Codex's "›"): its first line, the others indented;
// pasted, the placeholder the CLI shows for a paste in its place.
func shown(mark, prompt string, pasted bool) string {
	if pasted {
		if mark == "›" {
			return fmt.Sprintf("› [Pasted Content %d chars]\n", utf8.RuneCountInString(prompt))
		}
		return fmt.Sprintf("> [Pasted text #2 +%d lines]\n", strings.Count(prompt, "\n"))
	}
	lines := strings.Split(prompt, "\n")
	var b strings.Builder
	b.WriteString(mark + " " + lines[0] + "\n")
	for _, l := range lines[1:] {
		b.WriteString(strings.TrimRight("  "+l, " ") + "\n")
	}
	return b.String()
}

// onBackend is screen as a read of backend's pane gives it: herdr's with
// plain spaces; Rex's and herdr-core's raw, Claude Code's no-break space
// after its marks kept (❯, ⎿), Rex's lines padded to the pane's width.
func onBackend(backend, screen string) string {
	if backend == "herdr" {
		return screen
	}
	raw := strings.NewReplacer("❯ ", "❯\u00a0", "⎿  ", "⎿ \u00a0").Replace(screen)
	if backend != "rex" {
		return raw
	}
	lines := strings.Split(raw, "\n")
	for i, l := range lines {
		if n := utf8.RuneCountInString(l); n < 200 {
			lines[i] = l + strings.Repeat(" ", 200-n)
		}
	}
	return strings.Join(lines, "\n")
}

var screenBackends = []string{"herdr", "rex", "herdr-core"}

// The reviewer's case, for a task's agent: an earlier turn's "You've hit
// your limit" above the new turn's prompt (shown whole, or as Claude Code's
// paste placeholder) and its finished output, on the screens of herdr, Rex
// and herdr-core, is an end: no pause, the run ended, the role's next
// prompt goes out.
func TestAnEarlierTurnsLimitAboveAFinishedTurnPausesNothing(t *testing.T) {
	for _, backend := range screenBackends {
		for _, pasted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s pasted=%v", backend, pasted), func(t *testing.T) {
				g := newRig(t)
				g.launch("fx-repro")
				id := g.send("fx-repro", turnPrompt)
				g.observe()
				g.h.screen(g.agent("fx-repro"), onBackend(backend, earlierLimit+shown(">", turnPrompt, pasted)+
					"\n⏺ Reproduced: the spec fails on master.\n"+claudeAtRest))
				g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
				evs := g.observeN(2)

				want := Event{TaskID: g.task.ID, Role: "fx-repro", RunID: id, Kind: EventEnded}
				if !reflect.DeepEqual(evs, []Event{want}) {
					t.Fatalf("events %+v, want only %+v", evs, want)
				}
				if w := g.r.paused(agents.KindClaude); w != nil {
					t.Fatalf("claude is paused (%v) after a turn that ended well", w)
				}
				g.send("fx-repro", "go on")
			})
		}
	}
}

// A turn that really ended on a limit, a logout or an overload still pauses
// the kind as before, whether the screen shows the turn's prompt, its paste
// placeholder, or no longer shows it (the turn's output pushed it out of
// the read): the turn ended on the health line.
func TestATurnThatEndedOnALimitALoginOrAnOverloadStillPauses(t *testing.T) {
	ends := []struct {
		name, end, want string
	}{
		{"a usage limit", "  ⎿  You've hit your limit · resets 4pm (UTC)\n     /upgrade to increase your usage limit.\n",
			"usage: claude limit until 16:00"},
		{"a logout", "  ⎿  Login expired · Please run /login\n", "login: claude is logged out"},
		{"an overload", "  ⎿  API Error: 529 Overloaded. This is a server-side issue, usually temporary — try again in a moment.\n",
			"overload: claude is overloaded"},
	}
	for _, end := range ends {
		for _, backend := range screenBackends {
			for _, form := range []string{"shown", "pasted", "scrolled off"} {
				t.Run(end.name+" "+backend+" "+form, func(t *testing.T) {
					g := newRig(t)
					g.launch("fx-repro")
					id := g.send("fx-repro", turnPrompt)
					g.observe()
					screen := "⏺ Reading spec/models/user_spec.rb\n" + end.end + claudeAtRest
					if form != "scrolled off" {
						screen = "⏺ An earlier turn's answer.\n\n" + shown(">", turnPrompt, form == "pasted") + "\n" + screen
					}
					g.h.screen(g.agent("fx-repro"), onBackend(backend, screen))
					g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
					evs := g.observeN(2)
					if len(evs) != 1 || evs[0].Kind != EventPaused || evs[0].RunID != id || !strings.HasPrefix(evs[0].Reason, end.want) {
						t.Fatalf("events %+v, want the run paused as %q", evs, end.want)
					}
				})
			}
		}
	}
}

// The reviewer's case for a PR's fixer: its turn's prompt (the fix
// prompt, shown whole or pasted) under an earlier turn's limit, then its
// finished output, is the fix work's end, with no pause of its kind.
func TestAnEarlierTurnsLimitAboveAFixersFinishedTurnPausesNothing(t *testing.T) {
	for _, backend := range screenBackends {
		for _, pasted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s pasted=%v", backend, pasted), func(t *testing.T) {
				g := newRig(t)
				g.fixerIdentity()
				turn := g.startFixerTurn(5, 7)
				g.observe()
				prompt := g.storeRun(turn.Run).PromptText
				if utf8.RuneCountInString(strings.SplitN(prompt, "\n", 2)[0]) <= 60 {
					t.Fatalf("the fix prompt's first line %q is short: the case needs a long one", strings.SplitN(prompt, "\n", 2)[0])
				}
				name := fixerAgent(5)
				g.h.screen(name, onBackend(backend, earlierLimit+shown(">", prompt, pasted)+"\n⏺ Fixed the totals and pushed.\n"+claudeAtRest))
				g.h.setStatus(name, herdr.StatusIdle)
				evs := g.observeN(2)
				if len(evs) != 1 || evs[0].Kind != EventEnded || evs[0].Work != 5 || evs[0].RunID != turn.Run {
					t.Fatalf("events %+v, want the fix work 5's end", evs)
				}
				if w := g.r.paused(agents.KindClaude); w != nil {
					t.Fatalf("claude is paused (%v) after the fixer's turn ended well", w)
				}
			})
		}
	}
}

// The reviewer's case on a task's liaison's row: a Codex turn Ask started
// (a recommendation's) whose screen holds an earlier turn's refusal line
// and limit line above its prompt (shown whole or pasted) and its finished
// output is no refusal: no event, the session is not quit, the role keeps
// its kind. One that really ended on the refusal still is the task's.
func TestAnEarlierLineAboveAnAskedTurnIsNoRefusal(t *testing.T) {
	const refusal = "■ This content was flagged for possible cybersecurity risk.\n"
	for _, backend := range screenBackends {
		for _, pasted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s pasted=%v", backend, pasted), func(t *testing.T) {
				g := newRig(t)
				role := g.role("fx-cause")
				if _, err := g.r.Ask(g.ctx, g.task, role, askPrompt); err != nil {
					t.Fatalf("Ask: %v", err)
				}
				name := g.askAgent("fx-cause")
				g.observe()
				g.h.screen(name, onBackend(backend, earlierLimit+"• An earlier turn quoted it:\n\n"+refusal+"\n"+shown("›", askPrompt, pasted)+
					"\n• Wrote recommend-answers.json.\n"+codexAtRest))
				g.h.setStatus(name, herdr.StatusIdle)
				evs := g.observeN(3)
				if r := only(evs, EventRefused); len(r) != 0 {
					t.Fatalf("an earlier line refused the turn: %+v", r)
				}
				if _, err := g.st.LiveSessionByPRRole(g.ctx, g.liaisonRowOf().ID, "fx-cause"); err != nil {
					t.Fatalf("the session after a turn that ended well: %v, want it live", err)
				}
				if runAs, err := g.r.RunsAs(g.task, role); err != nil || runAs.Name != "fx-cause" {
					t.Fatalf("fx-cause runs as %q (%v), want itself", runAs.Name, err)
				}
				if w := g.r.paused(agents.KindCodex); w != nil {
					t.Fatalf("codex is paused (%v)", w)
				}
			})
		}
	}
	t.Run("a turn that ended on the refusal", func(t *testing.T) {
		g := newRig(t)
		if _, err := g.r.Ask(g.ctx, g.task, g.role("fx-cause"), askPrompt); err != nil {
			t.Fatalf("Ask: %v", err)
		}
		name := g.askAgent("fx-cause")
		g.observe()
		g.h.screen(name, shown("›", askPrompt, false)+"\n"+refusal+codexAtRest)
		g.h.setStatus(name, herdr.StatusIdle)
		if r := only(g.observeN(3), EventRefused); len(r) != 1 || r[0].Surface != SurfaceLiaison {
			t.Fatalf("refusals %+v, want the task's one on the liaison's surface", r)
		}
	})
}

// The turn's own record decides where the kind keeps one (a Claude
// transcript, a Codex rollout) and it shows the turn's end after its
// prompt: an earlier turn's limit (an API error Claude Code wrote) before
// the prompt pauses nothing, even with the limit line the last one on the
// screen; a turn whose record ends on a limit pauses, whatever the screen
// shows.
func TestTheTurnsTranscriptDecidesItsHealth(t *testing.T) {
	const sid = "6a1d5e0c-0000-4000-8000-000000000071"
	start := func(t *testing.T) (*rig, string, time.Time) {
		t.Helper()
		g := newRig(t)
		g.launch("fx-repro")
		g.h.setSession(g.agent("fx-repro"), sid)
		g.observe() // the row takes the session id
		sent := g.clock.Now()
		id := g.send("fx-repro", turnPrompt)
		g.observe()
		return g, id, sent
	}
	earlier := func(sent time.Time) []transcriptLine {
		return []transcriptLine{userLine(sent.Add(-time.Hour), "reproduce the bug"),
			apiErrorLine(sent.Add(-59*time.Minute), "You've hit your limit · resets 3pm (UTC)")}
	}
	t.Run("an earlier turn's limit", func(t *testing.T) {
		g, id, sent := start(t)
		g.writeTranscript(sid, append(earlier(sent), userLine(sent.Add(time.Second), turnPrompt),
			assistantLine(sent.Add(time.Minute), "Reproduced: the spec fails on master."), turnEndLine(sent.Add(time.Minute)))...)
		// The screen read whole would pause: its last health line is the earlier turn's.
		g.h.screen(g.agent("fx-repro"), "⏺ Reproduced.\n  ⎿  You've hit your limit · resets 3pm (UTC)\n")
		g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
		evs := g.observeN(2)
		if len(evs) != 1 || evs[0].Kind != EventEnded || evs[0].RunID != id {
			t.Fatalf("events %+v, want the run's end", evs)
		}
	})
	t.Run("the turn's own limit", func(t *testing.T) {
		g, id, sent := start(t)
		g.writeTranscript(sid, append(earlier(sent), userLine(sent.Add(time.Second), turnPrompt),
			assistantLine(sent.Add(30*time.Second), "I'll read the spec."),
			apiErrorLine(sent.Add(time.Minute), "You've hit your limit · resets 4pm (UTC)"))...)
		g.h.screen(g.agent("fx-repro"), "⏺ Reproduced: the spec fails on master.\n"+claudeAtRest)
		g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
		evs := g.observeN(2)
		if len(evs) != 1 || evs[0].Kind != EventPaused || evs[0].RunID != id || evs[0].Reason != "usage: claude limit until 16:00" {
			t.Fatalf("events %+v, want the run paused until 16:00", evs)
		}
	})
	t.Run("a record with no end of the turn yet", func(t *testing.T) {
		g, id, sent := start(t)
		g.writeTranscript(sid, append(earlier(sent), userLine(sent.Add(time.Second), turnPrompt))...)
		g.h.screen(g.agent("fx-repro"), shown(">", turnPrompt, false)+"\n⏺ Reproduced: the spec fails on master.\n"+claudeAtRest)
		g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
		evs := g.observeN(2)
		if len(evs) != 1 || evs[0].Kind != EventEnded || evs[0].RunID != id {
			t.Fatalf("events %+v, want the run's end from the screen", evs)
		}
	})
}

// apiErrorLine is the assistant entry Claude Code writes itself when it
// gives up on an API call at at, its text text.
func apiErrorLine(at time.Time, text string) transcriptLine {
	l := assistantLine(at, text)
	l.IsAPIErrorMessage = true
	return l
}

// turnEndLine is the entry Claude Code writes when a turn ends at at (its
// turn_duration).
func turnEndLine(at time.Time) transcriptLine {
	return transcriptLine{Type: "system", Subtype: "turn_duration", Timestamp: at}
}

// A Codex turn's rollout decides when it ends the turn on an error (a
// cybersecurity refusal is the task's refusal, whatever the screen shows);
// a turn it ends with no error is read from the screen's lines that turn
// produced, as Codex's record of a usage limit was never seen on this
// machine: an earlier turn's limit above the prompt pauses nothing, a
// limit the turn ended on still pauses.
func TestACodexTurnsRolloutDecidesItsErrorAndTheScreenTheRest(t *testing.T) {
	const sid = "6a1d5e0c-0000-4000-8000-000000000072"
	const codexLimit = "■ You've hit your usage limit. Upgrade to Pro or try again at 4:05 PM.\n"
	start := func(t *testing.T) (*rig, string, time.Time) {
		t.Helper()
		g := newRig(t)
		g.launch("fx-cause")
		g.h.setSession(g.agent("fx-cause"), sid)
		g.observe() // the row takes the session id
		sent := g.clock.Now()
		g.metaRollout(sid, sent.Add(-time.Hour))
		id := g.send("fx-cause", turnPrompt)
		g.observe()
		return g, id, sent
	}
	t.Run("a refusal the rollout records", func(t *testing.T) {
		g, id, sent := start(t)
		// The refusal is its codex_error_info, whatever its words say.
		g.addRollout(sid, rolloutUserMessage(sent.Add(time.Second), turnPrompt),
			rolloutTaskComplete(sent.Add(time.Minute), "This request was stopped by a safety check.", agents.CodexCyberPolicy))
		g.h.screen(g.agent("fx-cause"), shown("›", turnPrompt, false)+"\n• Read the spec.\n"+codexAtRest)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
		evs := g.observeN(2)
		if len(evs) != 1 || evs[0].Kind != EventRefused || evs[0].RunID != id {
			t.Fatalf("events %+v, want the run refused", evs)
		}
	})
	t.Run("an earlier turn's limit above a turn the rollout ends well", func(t *testing.T) {
		g, id, sent := start(t)
		g.addRollout(sid, rolloutUserMessage(sent.Add(-30*time.Minute), "find the cause"),
			rolloutTaskComplete(sent.Add(-29*time.Minute), "You've hit your usage limit.", "usage_limit_exceeded"),
			rolloutUserMessage(sent.Add(time.Second), turnPrompt), rolloutTaskComplete(sent.Add(time.Minute), "", ""))
		g.h.screen(g.agent("fx-cause"), codexLimit+"\n"+shown("›", turnPrompt, true)+"\n• Wrote cause.md.\n"+codexAtRest)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
		evs := g.observeN(2)
		if len(evs) != 1 || evs[0].Kind != EventEnded || evs[0].RunID != id {
			t.Fatalf("events %+v, want the run's end", evs)
		}
	})
	t.Run("a limit the turn ended on that the rollout does not record", func(t *testing.T) {
		g, id, sent := start(t)
		g.addRollout(sid, rolloutUserMessage(sent.Add(time.Second), turnPrompt), rolloutTaskComplete(sent.Add(time.Minute), "", ""))
		g.h.screen(g.agent("fx-cause"), shown("›", turnPrompt, false)+"\n• Read the spec.\n\n"+codexLimit+codexAtRest)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
		evs := g.observeN(2)
		if len(evs) != 1 || evs[0].Kind != EventPaused || evs[0].RunID != id || !strings.HasPrefix(evs[0].Reason, "usage: codex limit") {
			t.Fatalf("events %+v, want the run paused on Codex's limit", evs)
		}
	})
}

// addRollout appends lines to the rollout of Codex session sid that
// metaRollout wrote.
func (g *rig) addRollout(sid string, lines ...map[string]any) {
	g.t.Helper()
	paths, err := filepath.Glob(filepath.Join(g.codexHome, "sessions", "*", "*", "*", "rollout-*-"+sid+".jsonl"))
	if err != nil || len(paths) != 1 {
		g.t.Fatalf("the rollout of %s: %v %v", sid, paths, err)
	}
	f, err := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		g.t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			g.t.Fatal(err)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			g.t.Fatal(err)
		}
	}
}

func rolloutUserMessage(at time.Time, text string) map[string]any {
	return map[string]any{"timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
		"payload": map[string]any{"type": "user_message", "message": text}}
}

// rolloutTaskComplete is the end of a Codex turn at at, with its error when
// msg is not empty.
func rolloutTaskComplete(at time.Time, msg, info string) map[string]any {
	payload := map[string]any{"type": "task_complete", "turn_id": "t1", "last_agent_message": nil}
	if msg != "" {
		payload["error"] = map[string]any{"message": msg, "codex_error_info": info}
	}
	return map[string]any{"timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg", "payload": payload}
}

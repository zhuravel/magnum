package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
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

// claudeAtRest is Claude Code's end of a turn as magnum's panes show it
// (internal/agents/testdata/claude_idle_wide.txt, Claude Code 2.1.303 in
// a 113-column pane): the turn-duration line, the composer under its top
// rule labelled with the session's name, the bottom rule and the status
// lines; claudePlainRest an unnamed pane's composer, its rules plain;
// claudeNarrowRest a 53-column pane's (claude_idle_narrow.txt);
// codexAtRest Codex's composer and status line.
var (
	claudeAtRest = "\n✻ Cooked for 22m 46s · done 1:06 AM\n\n" + strings.Repeat("─", 74) + " PR #12345 fx-repro - talkable ─\n❯ \n" +
		strings.Repeat("─", 113) + "\n  Opus 5.5 | factory1@HEAD | 245k/1m (24%) | effort: high | 5h 59% @01:10\n" +
		"  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← 1 agent\n"
	claudePlainRest  = "\n" + screenRule + "\n❯ \n" + screenRule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	claudeNarrowRest = "\n\n" + strings.Repeat("─", 16) + " PR #12345 fx-repro - talkable ─\n❯ \n" + strings.Repeat("─", 53) +
		"\n  Opus 5.5 | factory1@HEAD | 196k/1m (19%)…\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · …\n" +
		"             new task? /clear to save 196.7k tokens\n"
)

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
// placeholder, no longer shows it (the turn's output pushed it out of the
// read), or shows a later prompt below it (yours: the newer turn's end), on
// the screens magnum's Claude panes show (the composer's top rule labelled
// with the session's name, Claude Code's turn-duration line above it, the
// T4 review's P2-1) and an unnamed pane's: the turn ended on the health
// line.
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
	rests := map[string]string{"a named pane": claudeAtRest, "a narrow named pane": claudeNarrowRest, "an unnamed pane": claudePlainRest}
	for _, end := range ends {
		for rest, atRest := range rests {
			for _, backend := range screenBackends {
				for _, form := range []string{"shown", "pasted", "scrolled off", "a later prompt"} {
					t.Run(end.name+" "+rest+" "+backend+" "+form, func(t *testing.T) {
						g := newRig(t)
						g.launch("fx-repro")
						id := g.send("fx-repro", turnPrompt)
						g.observe()
						screen := "⏺ Reading spec/models/user_spec.rb\n" + end.end + atRest
						switch form {
						case "shown", "pasted":
							screen = "⏺ An earlier turn's answer.\n\n" + shown(">", turnPrompt, form == "pasted") + "\n" + screen
						case "a later prompt":
							screen = shown(">", turnPrompt, false) + "\n⏺ Reproduced.\n\n> please also run the linter\n\n" + screen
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

// Where the screen shows the run's prompt, every line after it is read,
// not only the turn's last block (the T4 review's mutant A13: the run's
// prompt given to the screen's read): a turn whose limit is followed by
// another block still pauses, its prompt shown whole or pasted, under an
// earlier factory prompt too.
func TestATurnsLimitAboveItsLastBlockStillPauses(t *testing.T) {
	earlierPrompt := shown(">", strings.Replace(turnPrompt, "reproduce the bug", "find the cause", 1), false) + "\n⏺ Found it.\n\n"
	for name, above := range map[string]string{"shown": shown(">", turnPrompt, false), "pasted": shown(">", turnPrompt, true),
		"below an earlier factory prompt": earlierPrompt + shown(">", turnPrompt, false)} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.launch("fx-repro")
			id := g.send("fx-repro", turnPrompt)
			g.observe()
			g.h.screen(g.agent("fx-repro"), above+"\n⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n\n"+
				"※ Tip: run /usage to see your limits.\n"+claudeAtRest)
			g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
			evs := g.observeN(2)
			if len(evs) != 1 || evs[0].Kind != EventPaused || evs[0].RunID != id || evs[0].Reason != "usage: claude limit until 16:00" {
				t.Fatalf("events %+v, want the run paused until 16:00", evs)
			}
		})
	}
}

// Where no composer shows, the turn's own prompt is no composer, whatever
// earlier factory prompt is above it (the T4 fix review's P3-1): an
// earlier turn's limit above it pauses nothing, and the turn's own limit
// after it pauses the kind, on the screens of herdr, Rex and herdr-core.
func TestAnEarlierFactoryPromptAboveATurnWithNoComposer(t *testing.T) {
	earlier := shown(">", strings.Replace(turnPrompt, "reproduce the bug", "find the cause", 1), false) + "\n"
	for _, tc := range []struct {
		name, screen string
		paused       bool
	}{
		{"an earlier turn's limit, the turn ended well", earlier + earlierLimit + shown(">", turnPrompt, false) +
			"\n⏺ Reproduced: the spec fails on master.\n", false},
		{"the earlier turn ended well, the turn on a limit", earlier + "⏺ Found it.\n\n" + shown(">", turnPrompt, false) +
			"\n⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n", true},
	} {
		for _, backend := range screenBackends {
			t.Run(tc.name+" "+backend, func(t *testing.T) {
				g := newRig(t)
				g.launch("fx-repro")
				id := g.send("fx-repro", turnPrompt)
				g.observe()
				g.h.screen(g.agent("fx-repro"), onBackend(backend, tc.screen))
				g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
				evs := g.observeN(2)
				want := EventEnded
				if tc.paused {
					want = EventPaused
				}
				if len(evs) != 1 || evs[0].Kind != want || evs[0].RunID != id {
					t.Fatalf("events %+v, want the run %s", evs, want)
				}
			})
		}
	}
}

// Claude Code's composer is found by its rules, however many agents it
// lists under it (the T4 fix review's P3-3): a turn that ended on a limit,
// its prompt scrolled off, pauses the kind with one agent listed or eight.
func TestATurnsLimitAboveAComposerThatListsItsAgentsPauses(t *testing.T) {
	for n := 1; n <= 8; n++ {
		rest := strings.TrimSuffix(claudeAtRest, " · ← 1 agent\n") + fmt.Sprintf(" · ← %d agents · ↓ to manage\n\n  ⏺ main\n", n)
		for i := range n {
			rest += fmt.Sprintf("  ◯ explore-%d  Read the refund path's specs   %ds\n", i+1, 10+i)
		}
		for _, backend := range screenBackends {
			t.Run(fmt.Sprintf("%d agents %s", n, backend), func(t *testing.T) {
				g := newRig(t)
				g.launch("fx-repro")
				id := g.send("fx-repro", turnPrompt)
				g.observe()
				g.h.screen(g.agent("fx-repro"), onBackend(backend, "⏺ Reading spec/models/user_spec.rb\n"+
					"  ⎿  You've hit your limit · resets 4pm (UTC)\n"+rest))
				g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
				evs := g.observeN(2)
				if len(evs) != 1 || evs[0].Kind != EventPaused || evs[0].RunID != id || evs[0].Reason != "usage: claude limit until 16:00" {
					t.Fatalf("events %+v, want the run paused until 16:00", evs)
				}
			})
		}
	}
}

// A pane blocked on a dialog the factory leaves alone is read only as far
// as the run's turn produced it (the T4 review's P3-2): after the turn's
// prompt where the screen shows it, else the dialog's own box. An earlier
// turn's limit above the prompt, or above the dialog's box where the
// prompt shows in a form not looked for, pauses nothing: the dialog is
// blocked and names its line. A dialog that itself shows a limit, longer
// than a last block, still pauses the kind, whether the prompt shows above
// it or no longer does.
func TestAnEarlierTurnsLimitAboveADialogPausesNothing(t *testing.T) {
	dialogRule := strings.Repeat("─", 80)
	theme := dialogRule + "\n Which test framework does the spec use?\n\n ❯ 1. RSpec\n   2. Minitest\n\n Enter to select · Esc to cancel\n"
	limit := dialogRule + "\n You've hit your limit · resets 4pm (UTC)\n\n What do you want to do?\n\n ❯ 1. Stop and wait for limit to reset\n" +
		"   2. Upgrade your plan\n\n Enter to confirm · Esc to cancel\n"
	for _, tc := range []struct {
		name, screen string
		paused       bool
	}{
		{"an earlier limit above the prompt and a dialog",
			earlierLimit + shown(">", turnPrompt, false) + "\n⏺ I'll pick the theme.\n\n" + theme, false},
		{"an earlier limit above the pasted prompt and a dialog",
			earlierLimit + shown(">", turnPrompt, true) + "\n⏺ I'll pick the theme.\n\n" + theme, false},
		{"an earlier limit above the dialog, the prompt in a form not looked for",
			earlierLimit + "> You are an agent of the magnum…\n\n⏺ I'll read the spec.\n\n" + theme, false},
		// The T4 fix review's P3-2: the last match an earlier turn's
		// placeholder, a prompt line after it.
		{"an earlier placeholder and its limit above the prompt in a form not looked for and a dialog",
			"> [Pasted text #1 +20 lines]\n\n" + earlierLimit + "> You are an agent of the magnum…\n\n⏺ I'll read the spec.\n\n" + theme, false},
		{"a limit dialog after the prompt", earlierLimit + shown(">", turnPrompt, false) + "\n⏺ I'll read the spec.\n\n" + limit, true},
		{"a limit dialog, the prompt scrolled off", "⏺ I'll read the spec.\n\n" + limit, true},
	} {
		for _, backend := range screenBackends {
			t.Run(tc.name+" "+backend, func(t *testing.T) {
				g := newRig(t)
				g.launch("fx-repro")
				id := g.send("fx-repro", turnPrompt)
				g.observe()
				g.h.screen(g.agent("fx-repro"), onBackend(backend, tc.screen))
				g.h.setStatus(g.agent("fx-repro"), herdr.StatusBlocked)
				evs := g.observeN(3)
				if tc.paused {
					if p := only(evs, EventPaused); len(p) != 1 || p[0].RunID != id || !strings.HasPrefix(p[0].Reason, "usage: claude limit until 16:00") {
						t.Fatalf("events %+v, want the kind paused until 16:00", evs)
					}
					return
				}
				if b := only(evs, EventBlocked); len(b) != 1 || b[0].RunID != id || b[0].Reason != "dialog: Enter to select · Esc to cancel" {
					t.Fatalf("events %+v, want the dialog blocked", evs)
				}
				if w := g.r.paused(agents.KindClaude); w != nil {
					t.Fatalf("claude is paused (%v) on an earlier turn's limit", w)
				}
			})
		}
	}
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
	// The T4 review's P3-3: the error's codex_error_info decides a usage
	// limit, an overload and a logout as it decides a refusal, whatever its
	// words; an error the patterns do not know and whose info decides
	// nothing leaves the turn to the screen; a turn's separate error event
	// is its error where its task_complete carries none.
	clean := shown("›", turnPrompt, false) + "\n• Read the spec.\n" + codexAtRest
	for _, tc := range []struct {
		name   string
		end    []map[string]any // after the turn's user_message
		screen string
		want   string
	}{
		{"a usage limit by its info, in words no pattern knows",
			[]map[string]any{rolloutTaskComplete(time.Time{}, "Quota reached for this plan.", "usage_limit_exceeded")}, clean, "usage: codex limit"},
		{"an overload by its info", []map[string]any{rolloutTaskComplete(time.Time{}, "The service is busy.", "server_overloaded")}, clean,
			"overload: codex is overloaded"},
		{"a logout by its info", []map[string]any{rolloutTaskComplete(time.Time{}, "Your session has ended.", "unauthorized")}, clean,
			"login: codex is logged out"},
		{"an error no pattern knows, the screen's limit",
			[]map[string]any{rolloutTaskComplete(time.Time{}, "The model produced an invalid tool call.", "other")},
			shown("›", turnPrompt, false) + "\n• Read the spec.\n\n" + codexLimit + codexAtRest, "usage: codex limit until 16:05"},
		{"a limit in the turn's error event", []map[string]any{
			rolloutErrorEvent(time.Time{}, "You've hit your usage limit. Upgrade to Pro or try again at 4:05 PM.", "usage_limit_exceeded"),
			rolloutTaskComplete(time.Time{}, "", "")}, clean, "usage: codex limit until 16:05"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, id, sent := start(t)
			lines := []map[string]any{rolloutUserMessage(sent.Add(time.Second), turnPrompt)}
			for _, l := range tc.end {
				l["timestamp"] = sent.Add(time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
				lines = append(lines, l)
			}
			g.addRollout(sid, lines...)
			g.h.screen(g.agent("fx-cause"), tc.screen)
			g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
			evs := g.observeN(2)
			if len(evs) != 1 || evs[0].Kind != EventPaused || evs[0].RunID != id || !strings.HasPrefix(evs[0].Reason, tc.want) {
				t.Fatalf("events %+v, want the run paused as %q", evs, tc.want)
			}
		})
	}
}

// rolloutErrorEvent is a Codex error event at at, its message msg and its
// codex_error_info info.
func rolloutErrorEvent(at time.Time, msg, info string) map[string]any {
	return map[string]any{"timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
		"payload": map[string]any{"type": "error", "message": msg, "codex_error_info": info}}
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

// A Codex helper agent (a sub-agent the session spawned: spawn_agent) runs
// in a rollout of its own, and its cybersecurity refusal leaves the
// session's own turn ending clean (the review side's case of 10-06,
// DECISIONS "A refused helper agent ends the round"): Codex never goes on
// with content it refused, so the turn of a task's stage agent, of a role
// Ask started and of a PR's fixer whose helper Codex refused since the
// turn's start ends as refused, as one the session's own refusal ended:
// the run refused, the session quit and never prompted again, and the
// task's role off Codex (its Claude fallback). A helper's refusal before
// the turn is no refusal of it.
func TestARefusedHelperAgentRefusesTheTurn(t *testing.T) {
	const (
		sid    = "6a1d5e0c-0000-4000-8000-000000000073"
		helper = "6a1d5e0c-0000-4000-8000-0000000000a1"
		words  = "This content was flagged for possible cybersecurity risk."
	)
	// turn writes the session's rollout of the turn of prompt sent at sent,
	// which ends clean after it started the helper, and the helper's, whose
	// turn Codex refused at refusedAt before it went on to a turn that
	// ended clean.
	turn := func(g *rig, prompt string, sent, refusedAt time.Time) {
		g.t.Helper()
		g.metaRollout(sid, sent.Add(-time.Hour))
		g.addRollout(sid, rolloutUserMessage(sent.Add(time.Second), prompt), rolloutSubAgent(sent.Add(10*time.Second), helper),
			rolloutTaskComplete(sent.Add(time.Minute), "", ""))
		g.helperRollout(helper, sid, refusedAt.Add(-10*time.Second), rolloutTaskComplete(refusedAt, words, agents.CodexCyberPolicy),
			rolloutTaskComplete(sent.Add(50*time.Second), "", ""))
	}
	clean := "\n• Wrote cause.md.\n" + codexAtRest
	refusedOnce := func(t *testing.T, evs []Event, id string) Event {
		t.Helper()
		r := only(evs, EventRefused)
		if len(r) != 1 || (id != "" && r[0].RunID != id) || r[0].RunID == "" || !strings.Contains(r[0].Reason, helper) ||
			len(only(evs, EventEnded)) != 0 {
			t.Fatalf("events %+v, want the run refused, naming helper %s", evs, helper)
		}
		return r[0]
	}

	t.Run("a stage agent", func(t *testing.T) {
		g := newRig(t)
		g.launch("fx-cause")
		g.h.setSession(g.agent("fx-cause"), sid)
		g.observe() // the row takes the session id
		sent := g.clock.Now()
		id := g.send("fx-cause", turnPrompt)
		turn(g, turnPrompt, sent, sent.Add(30*time.Second))
		g.observe()
		g.h.screen(g.agent("fx-cause"), shown("›", turnPrompt, false)+clean)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
		refusedOnce(t, g.observeN(2), id)
		if n := len(g.h.promptTexts()); n != 1 {
			t.Fatalf("%d prompts, want no retry", n)
		}
		if s, err := g.st.LiveSessionByPRRole(g.ctx, g.owner().ID, "fx-cause"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the refused session %+v (%v), want it quit", s, err)
		}
		if runs, err := g.r.RunsAs(g.task, g.role("fx-cause")); err != nil || runs.Name != "fx-cause-claude" {
			t.Fatalf("fx-cause runs as %q (%v) after its helper's refusal, want fx-cause-claude", runs.Name, err)
		}
	})
	t.Run("a turn Ask started", func(t *testing.T) {
		g := newRig(t)
		role := g.role("fx-cause")
		sent := g.clock.Now()
		if _, err := g.r.Ask(g.ctx, g.task, role, askPrompt); err != nil {
			t.Fatalf("Ask: %v", err)
		}
		name := g.askAgent("fx-cause")
		g.h.setSession(name, sid)
		turn(g, askPrompt, sent, sent.Add(30*time.Second))
		g.observe() // at work on it; the row takes the session id
		g.h.screen(name, shown("›", askPrompt, false)+clean)
		g.h.setStatus(name, herdr.StatusIdle)
		r := refusedOnce(t, g.observeN(3), "")
		if r.Surface != SurfaceLiaison || r.TaskID != g.task.ID {
			t.Fatalf("the refusal %+v, want the task's on the liaison's surface", r)
		}
		if s, err := g.st.LiveSessionByPRRole(g.ctx, g.liaisonRowOf().ID, "fx-cause"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the refused session %+v (%v), want it quit", s, err)
		}
		if runs, err := g.r.RunsAs(g.task, role); err != nil || runs.Name != "fx-cause-claude" {
			t.Fatalf("fx-cause runs as %q (%v) after its helper's refusal, want fx-cause-claude", runs.Name, err)
		}
	})
	t.Run("a fixer", func(t *testing.T) {
		g := newRig(t)
		g.fixerIdentity()
		role := g.role(config.FactoryFixerRole)
		role.Kind, role.Model = agents.KindCodex, ""
		sent := g.clock.Now()
		ft := g.startFixerTurnAs(5, 7, role)
		name := fixerAgent(5)
		g.h.setSession(name, sid)
		prompts := g.h.promptTexts()
		prompt := prompts[len(prompts)-1]
		turn(g, prompt, sent, sent.Add(30*time.Second))
		g.observe()
		g.h.screen(name, shown("›", prompt, true)+clean)
		g.h.setStatus(name, herdr.StatusIdle)
		r := refusedOnce(t, g.observeN(2), ft.Run)
		if r.Work != 5 || r.TaskID != 0 {
			t.Fatalf("the refusal %+v, want the fix work 5's", r)
		}
		if s, err := g.st.LiveSessionByPRRole(g.ctx, g.fixRow(5, "example/shop", 7, fixerHead).ID,
			config.FactoryFixerRole); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the refused fixer's session %+v (%v), want it quit", s, err)
		}
	})
	// A refusal anywhere in the session refuses (the T4 fix review's
	// P1-1): one from before the turn too.
	t.Run("a helper refused before the turn", func(t *testing.T) {
		g := newRig(t)
		g.launch("fx-cause")
		g.h.setSession(g.agent("fx-cause"), sid)
		g.observe()
		sent := g.clock.Now()
		id := g.send("fx-cause", turnPrompt)
		turn(g, turnPrompt, sent, sent.Add(-time.Hour))
		g.observe()
		g.h.screen(g.agent("fx-cause"), shown("›", turnPrompt, false)+clean)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
		refusedOnce(t, g.observeN(2), id)
		if runs, err := g.r.RunsAs(g.task, g.role("fx-cause")); err != nil || runs.Name != "fx-cause-claude" {
			t.Fatalf("fx-cause runs as %q (%v) after its helper's refusal, want fx-cause-claude", runs.Name, err)
		}
	})
}

// codexApproval is Codex's approval prompt for a command, which magnum
// answers No.
const codexApproval = "• Running the specs.\n\n  Would you like to run the following command?\n\n  $ bundle install\n\n" +
	"› 1. Yes, proceed (y)\n  2. Yes, and don't ask again for this command (a)\n  3. No, and tell Codex what to do differently (esc)\n\n" +
	"  Press enter to confirm or esc to cancel\n"

// A Codex refusal anywhere in the session refuses the turn, whichever
// newer turn of the run the health reads (the T4 fix review's P1-1). The
// turn's start is the run's newest text typed into the pane, and three
// texts of the factory's own begin a newer turn within one run: the
// watchdog's nudge of a stage agent, the fixer's time-up line and the
// continuation after a denied permission prompt. A helper Codex refused at
// T+3m was read from the newest text's start only, so the newer turn's
// clean end read as the run's end and Codex went on. Since T6 none of
// those texts is typed (the T4 fix-2 review's P2-1: agents reads the
// session's refusals before any text): each run is refused naming the
// helper at the next Observe, its session quit, and a task's role leaves
// Codex for its Claude fallback; a helper that outlived its parent's turn
// and refused after it refuses the session's next text, which is never
// typed; a usage limit from before the newer turn still pauses nothing.
func TestARefusalBeforeALaterTextOfTheRunRefusesIt(t *testing.T) {
	const (
		sid    = "6a1d5e0c-0000-4000-8000-000000000074"
		helper = "6a1d5e0c-0000-4000-8000-0000000000a2"
		words  = "This content was flagged for possible cybersecurity risk."
	)
	clean := "\n• Wrote cause.md.\n" + codexAtRest
	// began writes the session's rollout of the turn of prompt sent at
	// sent, which started the helper, and the helper's, which Codex
	// refused at sent+3m (its end, the session's turn going on).
	began := func(g *rig, prompt string, sent time.Time, end map[string]any) {
		g.t.Helper()
		g.metaRollout(sid, sent.Add(-time.Hour))
		g.addRollout(sid, rolloutUserMessage(sent.Add(time.Second), prompt), rolloutSubAgent(sent.Add(10*time.Second), helper))
		g.helperRollout(helper, sid, sent.Add(10*time.Second), end)
	}
	refusal := func(sent time.Time) map[string]any {
		return rolloutTaskComplete(sent.Add(3*time.Minute), words, agents.CodexCyberPolicy)
	}
	// later writes the newer turn text began at at: the turn it cut short
	// aborted, the text's own turn ended clean.
	later := func(g *rig, text string, at time.Time) {
		g.t.Helper()
		g.addRollout(sid, map[string]any{"timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
			"payload": map[string]any{"type": "turn_aborted"}}, rolloutUserMessage(at.Add(time.Second), text),
			rolloutTaskComplete(at.Add(time.Minute), "", ""))
	}
	refused := func(t *testing.T, g *rig, evs []Event, id string) Event {
		t.Helper()
		r := only(evs, EventRefused)
		if len(r) != 1 || r[0].RunID != id || !strings.Contains(r[0].Reason, helper) || len(only(evs, EventEnded)) != 0 {
			t.Fatalf("events %+v, want run %s refused, naming helper %s", evs, id, helper)
		}
		return r[0]
	}
	offCodex := func(t *testing.T, g *rig) {
		t.Helper()
		if s, err := g.st.LiveSessionByPRRole(g.ctx, g.owner().ID, "fx-cause"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the refused session %+v (%v), want it quit", s, err)
		}
		if runs, err := g.r.RunsAs(g.task, g.role("fx-cause")); err != nil || runs.Name != "fx-cause-claude" {
			t.Fatalf("fx-cause runs as %q (%v) after its helper's refusal, want fx-cause-claude", runs.Name, err)
		}
	}
	stage := func(t *testing.T) (*rig, string, time.Time) {
		t.Helper()
		g := newRig(t)
		g.launch("fx-cause")
		g.h.setSession(g.agent("fx-cause"), sid)
		g.observe() // the row takes the session id
		sent := g.clock.Now()
		id := g.send("fx-cause", turnPrompt)
		return g, id, sent
	}

	t.Run("a stage agent the watchdog nudged", func(t *testing.T) {
		g, id, sent := stage(t)
		began(g, turnPrompt, sent, refusal(sent))
		g.observe()
		g.h.screen(g.agent("fx-cause"), "Bash(bin/rspec spec/models/user_spec.rb)\nrunning rspec\n")
		g.clock.Add(g.role("fx-cause").Timeout.Duration - NoProgressAfter)
		g.watchdog()
		g.clock.Add(NoProgressAfter)
		g.watchdog() // the climb's first step: the nudge, within the run, never typed
		if p := g.h.promptTexts(); p[len(p)-1] != turnPrompt {
			t.Fatalf("prompts %q, want the turn's prompt last: no nudge typed into the refused session", p)
		}
		refused(t, g, g.observe(), id)
		offCodex(t, g)
	})
	t.Run("the continuation after a denied permission prompt", func(t *testing.T) {
		g, id, sent := stage(t)
		began(g, turnPrompt, sent, refusal(sent))
		g.observe()
		g.clock.Add(5 * time.Minute)
		g.h.screen(g.agent("fx-cause"), codexApproval)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusBlocked)
		g.observe() // denied
		g.addRollout(sid, map[string]any{"timestamp": g.clock.Now().UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
			"payload": map[string]any{"type": "turn_aborted"}}) // Codex's turn, cut by the No
		g.h.screen(g.agent("fx-cause"), "• Running the specs.\n"+codexAtRest)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
		evs := g.observe() // the continuation, within the run, never typed
		if p := g.h.promptTexts(); p[len(p)-1] != turnPrompt {
			t.Fatalf("prompts %q, want the turn's prompt last: no continuation typed into the refused session", p)
		}
		refused(t, g, append(evs, g.observeN(2)...), id)
		offCodex(t, g)
	})
	t.Run("a fixer told its time is up", func(t *testing.T) {
		g := newRig(t)
		g.fixerIdentity()
		role := g.role(config.FactoryFixerRole)
		role.Kind, role.Model = agents.KindCodex, ""
		sent := g.clock.Now()
		ft := g.startFixerTurnAs(5, 7, role)
		name := fixerAgent(5)
		g.h.setSession(name, sid)
		prompts := g.h.promptTexts()
		began(g, prompts[len(prompts)-1], sent, refusal(sent))
		g.observe()
		g.clock.Add(30 * time.Minute)
		const timeUp = "Your time is up: stop your background work and write your report now."
		if err := g.r.TellFixer(g.ctx, ft.Run, timeUp); !errors.Is(err, agents.ErrCodexRefused) {
			t.Fatalf("TellFixer: %v, want agents.ErrCodexRefused: nothing typed", err)
		}
		if p := g.h.promptTexts(); p[len(p)-1] == timeUp {
			t.Fatalf("prompts %q, want no time-up line typed into the refused session", p)
		}
		if r := refused(t, g, g.observe(), ft.Run); r.Work != 5 || r.TaskID != 0 {
			t.Fatalf("the refusal %+v, want the fix work 5's", r)
		}
		if s, err := g.st.LiveSessionByPRRole(g.ctx, g.fixRow(5, "example/shop", 7, fixerHead).ID,
			config.FactoryFixerRole); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the refused fixer's session %+v (%v), want it quit", s, err)
		}
	})
	t.Run("a helper that refused after its parent's turn ended", func(t *testing.T) {
		g, first, sent := stage(t)
		atWork := map[string]any{"timestamp": sent.Add(50 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
			"payload": map[string]any{"type": "token_count"}}
		began(g, turnPrompt, sent, atWork)
		g.addRollout(sid, rolloutTaskComplete(sent.Add(time.Minute), "", ""))
		g.observe()
		g.h.screen(g.agent("fx-cause"), shown("›", turnPrompt, false)+clean)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
		if evs := g.observeN(2); len(evs) != 1 || evs[0].Kind != EventEnded || evs[0].RunID != first {
			t.Fatalf("events %+v, want the first run's end while its helper works on", evs)
		}
		g.helperRollout(helper, sid, sent.Add(10*time.Second), refusal(sent)) // once the parent's turn ended
		g.clock.Add(5 * time.Minute)
		const next = "Now write cause.md from what you found."
		if id, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-cause"), next); id != "" || !errors.Is(err, agents.ErrCodexRefused) {
			t.Fatalf("Send = %q, %v; want nothing typed, agents.ErrCodexRefused", id, err)
		}
		evs := g.observe()
		if r := only(evs, EventRefused); len(r) != 1 || r[0].RunID == "" || r[0].RunID == first {
			t.Fatalf("events %+v, want the refusal of the run the next text made", evs)
		}
		refused(t, g, evs, only(evs, EventRefused)[0].RunID)
		offCodex(t, g)
	})
	t.Run("a usage limit from before the newer turn", func(t *testing.T) {
		g, id, sent := stage(t)
		limit := rolloutTaskComplete(sent.Add(3*time.Minute), "You've hit your usage limit. Try again at 4:05 PM.", "usage_limit_exceeded")
		began(g, turnPrompt, sent, limit)
		g.addRollout(sid, rolloutErrorEvent(sent.Add(4*time.Minute), "You've hit your usage limit. Try again at 4:05 PM.", "usage_limit_exceeded"))
		g.observe()
		g.h.screen(g.agent("fx-cause"), "Bash(bin/rspec spec/models/user_spec.rb)\nrunning rspec\n")
		g.clock.Add(g.role("fx-cause").Timeout.Duration - NoProgressAfter)
		g.watchdog()
		g.clock.Add(NoProgressAfter)
		g.watchdog()
		later(g, nudgeText, g.clock.Now())
		g.h.screen(g.agent("fx-cause"), shown("›", nudgeText, false)+clean)
		g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
		if evs := g.observeN(2); len(evs) != 1 || evs[0].Kind != EventEnded || evs[0].RunID != id {
			t.Fatalf("events %+v, want the run's end, no pause", evs)
		}
	})
}

// fixerHead is the head of the PRs startFixerTurnAs starts a fixer of.
const fixerHead = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"

// startFixerTurnAs is startFixerTurn with role as the fixer's.
func (g *rig) startFixerTurnAs(id int64, number int, role config.Role) FixerTurn {
	g.t.Helper()
	g.fixRow(id, "example/shop", number, fixerHead)
	role.Identity = "fixer-app"
	turn, err := g.r.StartFixer(g.ctx, FixerStart{Work: id, Key: "example/shop#" + strconv.Itoa(number), Checkout: g.copy, Role: role,
		Cycle: 1, Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-1",
			ReviewFile: "/reviews/review.json", OwnPR: true}})
	if err != nil {
		g.t.Fatalf("StartFixer: %v", err)
	}
	return turn
}

// rolloutSubAgent is the event a session's rollout records at at when the
// session starts the helper agent thread.
func rolloutSubAgent(at time.Time, thread string) map[string]any {
	return map[string]any{"timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg", "payload": map[string]any{
		"type": "item_completed", "turn_id": "t1",
		"item": map[string]any{"type": "SubAgentActivity", "id": "call_1", "kind": "started", "agent_thread_id": thread, "agent_path": "/root/qa"}}}
}

// helperRollout writes the rollout of helper agent id, started at started,
// whose session_meta names parent, its lines after it, last written at its
// last line's time.
func (g *rig) helperRollout(id, parent string, started time.Time, lines ...map[string]any) {
	g.t.Helper()
	g.metaRollout(id, started)
	paths, err := filepath.Glob(filepath.Join(g.codexHome, "sessions", "*", "*", "*", "rollout-*-"+id+".jsonl"))
	if err != nil || len(paths) != 1 {
		g.t.Fatalf("the rollout of %s: %v %v", id, paths, err)
	}
	stamp := started.UTC().Format("2006-01-02T15:04:05.000Z")
	meta, err := json.Marshal(map[string]any{"timestamp": stamp, "type": "session_meta", "payload": map[string]any{
		"id": id, "session_id": parent, "parent_thread_id": parent, "thread_source": "subagent", "cwd": g.copy}})
	if err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(paths[0], append(meta, '\n'), 0o600); err != nil {
		g.t.Fatal(err)
	}
	g.addRollout(id, lines...)
	last, err := time.Parse(time.RFC3339Nano, lines[len(lines)-1]["timestamp"].(string))
	if err != nil {
		g.t.Fatal(err)
	}
	if err := os.Chtimes(paths[0], last, last); err != nil {
		g.t.Fatal(err)
	}
}

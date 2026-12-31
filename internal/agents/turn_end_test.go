package agents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// What a finished turn produced (turn_end.go): the screen's lines after the
// turn's prompt, or its last output above the composer, and the turn's own
// record in a Claude transcript or a Codex rollout.

// endPrompt is a factory stage prompt: a first line longer than 60 runes,
// then more lines.
const endPrompt = "You are an agent of the magnum factory, on the Jira issue PR-12345, a bug in talkable/talkable.\n\n" +
	"Your role: reproduce the bug, and write what you found to findings-fx-repro.md."

const (
	endEarlierLimit = "⏺ I'll read the failing spec.\n  ⎿  You've hit your limit · resets 3pm (UTC)\n     /upgrade to increase your usage limit.\n\n"
	endRule         = "────────────────────────────────────────────────────────────"
	endClaudeRest   = "\n" + endRule + "\n❯ \n" + endRule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	endCodexRest    = "\n› Ask Codex to do anything\n\n  100% context left · ? for shortcuts\n"
	endWhole        = "> You are an agent of the magnum factory, on the Jira issue PR-12345, a bug in talkable/talkable.\n\n" +
		"  Your role: reproduce the bug, and write what you found to findings-fx-repro.md.\n"
)

// endScreens are a screen as herdr reads it, as Rex reads it (Claude Code's
// no-break spaces kept, lines padded to the pane's width) and as
// herdr-core reads it (no-break spaces, CRLF line ends).
func endScreens(screen string) map[string]string {
	raw := strings.NewReplacer("❯ ", "❯\u00a0", "⎿  ", "⎿ \u00a0").Replace(screen)
	lines := strings.Split(raw, "\n")
	for i, l := range lines {
		lines[i] = l + strings.Repeat(" ", max(0, 160-utf8.RuneCountInString(l)))
	}
	return map[string]string{"herdr": screen, "rex": strings.Join(lines, "\n"), "herdr-core": strings.ReplaceAll(raw, "\n", "\r\n")}
}

func TestTurnOutputReadsOnlyTheLinesTheTurnProduced(t *testing.T) {
	for _, tc := range []struct {
		name, screen, prompt string
		limit                bool // the output holds the limit line
	}{
		{"an earlier turn's limit above the prompt shown whole",
			endEarlierLimit + endWhole + "\n⏺ Reproduced: the spec fails on master.\n" + endClaudeRest, endPrompt, false},
		{"an earlier turn's limit above Claude Code's paste placeholder",
			endEarlierLimit + "> [Pasted text #2 +2 lines]\n\n⏺ Reproduced: the spec fails on master.\n" + endClaudeRest, endPrompt, false},
		{"an earlier turn's limit above Codex's paste placeholder",
			endEarlierLimit + "› [Pasted Content 178 chars]\n\n• Reproduced.\n" + endCodexRest, endPrompt, false},
		{"the turn's own limit after its prompt",
			endEarlierLimit + endWhole + "\n⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n" + endClaudeRest, endPrompt, true},
		{"a prompt scrolled off, the turn ended on a limit",
			"⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n     /upgrade to increase your usage limit.\n" + endClaudeRest, endPrompt, true},
		{"a prompt shown in a form not looked for, the turn ended well",
			endEarlierLimit + "> You are an agent of the magnum…\n\n⏺ Reproduced: the spec fails on master.\n" + endClaudeRest, endPrompt, false},
		{"a later prompt below the turn's: the newer turn's end",
			endWhole + "\n⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n\n> go on\n\n⏺ Reproduced.\n" + endClaudeRest, endPrompt, false},
		{"a short prompt and an earlier paste placeholder",
			"> [Pasted text #1 +20 lines]\n\n" + endEarlierLimit + "> go on\n\n⏺ Reproduced.\n" + endClaudeRest, "go on", false},
		{"a draft in the composer",
			endWhole + "\n⏺ Reproduced.\n\n" + endRule + "\n❯ You've hit your limit, so wait for 4pm\n" + endRule + "\n", endPrompt, false},
		{"no composer, the turn's output last",
			endEarlierLimit + endWhole + "\n⏺ Reproduced: the spec fails on master.\n", endPrompt, false},
		{"a short prompt's words in the turn's own last output",
			"> go on\n\n⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n     Run /upgrade, or wait and go on.\n" + endClaudeRest,
			"go on", true},
	} {
		for backend, screen := range endScreens(tc.screen) {
			t.Run(tc.name+" "+backend, func(t *testing.T) {
				out := TurnOutput(screen, tc.prompt)
				if got := strings.Contains(out, "hit your limit"); got != tc.limit {
					t.Fatalf("the turn's output %q holds the limit: %v, want %v", out, got, tc.limit)
				}
				if tc.limit {
					if h := ClassifyAt(out, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)); h.Kind != HealthUsageLimit {
						t.Fatalf("the output's health %+v, want a usage limit", h)
					}
				}
			})
		}
	}
}

// realClaudeRests are Claude Code's end of a turn as magnum's panes show it
// (testdata: Claude Code 2.1.303 in a 113-column and a 53-column pane,
// 2.1.346 in a 37-column one, its top rule starting with the label at
// column 1): the composer's top rule labelled with the session's
// name, and above it, in the wide pane, the turn-duration line ("✻ Cooked
// for 22m 46s · done 1:06 AM"). Neither is the turn's output.
func realClaudeRests(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, f := range []string{"claude_idle_wide.txt", "claude_idle_narrow.txt", "claude_idle_37.txt"} {
		b, err := os.ReadFile(filepath.Join("testdata", f))
		if err != nil {
			t.Fatal(err)
		}
		out[f] = "\n" + string(b)
	}
	return out
}

// The turn's own end on a real Claude screen, a limit, a logout or an
// overload as its last block, is read where the prompt no longer shows
// and where a later prompt shows below it (the newer turn's end): the
// composer's labelled rule and Claude Code's turn-duration line under the
// turn are no output (the T4 review's P2-1). A turn that ended well under
// an earlier turn's limit reads clean on the same screens.
func TestTurnOutputReadsTheTurnsEndAboveARealComposer(t *testing.T) {
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	ends := []struct {
		name, end string
		want      HealthKind
	}{
		{"a usage limit", "  ⎿  You've hit your limit · resets 4pm (UTC)\n     /upgrade to increase your usage limit.\n", HealthUsageLimit},
		{"a logout", "  ⎿  Login expired · Please run /login\n", HealthLoginRequired},
		{"an overload", "  ⎿  API Error: 529 Overloaded. This is a server-side issue, usually temporary — try again in a moment.\n",
			HealthOverloaded},
	}
	forms := map[string]string{
		"no prompt shown":      "",
		"a later prompt shown": endWhole + "\n⏺ Reproduced.\n\n> please also run the linter\n\n",
	}
	for file, rest := range realClaudeRests(t) {
		for _, end := range ends {
			for form, above := range forms {
				screen := above + "⏺ Reading spec/models/user_spec.rb\n" + end.end + rest
				for backend, s := range endScreens(screen) {
					t.Run(file+" "+end.name+" "+form+" "+backend, func(t *testing.T) {
						out := TurnOutput(s, endPrompt)
						if h := ClassifyAt(out, at); h.Kind != end.want {
							t.Fatalf("TurnOutput = %q, its health %+v, want %s", out, h, end.want)
						}
					})
				}
			}
		}
		for backend, s := range endScreens(endEarlierLimit + endWhole + "\n⏺ Reproduced: the spec fails on master.\n" + rest) {
			t.Run(file+" an earlier turn's limit "+backend, func(t *testing.T) {
				if out := TurnOutput(s, endPrompt); strings.Contains(out, "hit your limit") {
					t.Fatalf("TurnOutput = %q holds the earlier turn's limit", out)
				}
			})
		}
	}
}

// A draft in the composer is never the turn's prompt, a paste placeholder
// there either (the T4 review's P3-1): Claude Code's on the composer's
// continuation line, Codex's on its composer line. The turn's output above
// the composer is read, after its prompt or, where the prompt no longer
// shows, its last block.
func TestAPastedDraftInTheComposerIsNeverThePrompt(t *testing.T) {
	claudeDraft := "\n" + endRule + "\n❯ \n  [Pasted text #3 +12 lines]\n" + endRule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	codexDraft := "\n› [Pasted Content 1250 chars]\n\n  100% context left · ? for shortcuts\n"
	const claudeEnd, codexEnd = "⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n",
		"• Reading the spec.\n\n■ You've hit your usage limit. Upgrade to Pro or try again at 4:05 PM.\n"
	for name, screen := range map[string]string{
		"claude, the prompt shown":        endWhole + "\n" + claudeEnd + claudeDraft,
		"claude, the prompt pasted":       "> [Pasted text #2 +2 lines]\n\n" + claudeEnd + claudeDraft,
		"claude, the prompt scrolled off": claudeEnd + claudeDraft,
		"codex, the prompt shown":         "› You are an agent of the magnum factory, on the Jira issue PR-12345, a bug in talkable/talkable.\n\n" + codexEnd + codexDraft,
		"codex, the prompt pasted":        "› [Pasted Content 178 chars]\n\n" + codexEnd + codexDraft,
		"codex, the prompt scrolled off":  codexEnd + codexDraft,
	} {
		for backend, s := range endScreens(screen) {
			t.Run(name+" "+backend, func(t *testing.T) {
				out := TurnOutput(s, endPrompt)
				if h := ClassifyAt(out, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)); h.Kind != HealthUsageLimit {
					t.Fatalf("TurnOutput = %q, its health %+v, want the turn's usage limit", out, h)
				}
			})
		}
	}
}

// A pane blocked on a dialog is read as far as the run's turn produced it
// (DialogOutput, the T4 review's P3-2): every line after the turn's prompt
// where it shows, else the dialog's own box: the lines under the nearest
// rule over it (a box's top border is one), its blank lines and a long
// dialog's every line included, its bottom border and the composer's
// labelled rule under it left out; with no rule within dialogLines lines,
// its last block. An earlier turn's limit above the box never counts.
func TestDialogOutputReadsOnlyTheTurnsDialog(t *testing.T) {
	rule := strings.Repeat("─", 80)
	limitDialog := " You've hit your limit · resets 4pm (UTC)\n\n What do you want to do?\n\n ❯ 1. Stop and wait for limit to reset\n" +
		"   2. Upgrade your plan\n\n Enter to confirm · Esc to cancel"
	ask := " Which test framework does the spec use?\n\n ❯ 1. RSpec\n   2. Minitest\n\n Enter to select · Esc to cancel"
	labelled := "───────────────────────────────────────── PR #8 claude-review - example ─"
	far := rule + "\n" + strings.TrimSuffix(endEarlierLimit, "\n") + "\n" + strings.Repeat("  more output\n", 40) // past dialogLines
	for _, tc := range []struct {
		name, screen, prompt, want string
	}{
		{"a long dialog under its rule", "⏺ I'll read the spec.\n\n" + rule + "\n" + limitDialog + "\n", endPrompt, limitDialog},
		{"an earlier limit above the rule", endEarlierLimit + rule + "\n" + ask + "\n", endPrompt, ask},
		{"a box", endEarlierLimit + "╭" + strings.Repeat("─", 60) + "╮\n│" + ask + "\n╰" + strings.Repeat("─", 60) + "╯\n", endPrompt, "│" + ask},
		{"the composer's labelled rule under it", endEarlierLimit + rule + "\n" + ask + "\n" + labelled + "\n", endPrompt, ask},
		{"no rule: the last block", endEarlierLimit + " Pick one\n ❯ 1. RSpec\n   2. Minitest\n", endPrompt, " Pick one\n ❯ 1. RSpec\n   2. Minitest"},
		{"a rule too far above: the last block", far + "\n Pick one\n ❯ 1. RSpec\n   2. Minitest\n", endPrompt,
			" Pick one\n ❯ 1. RSpec\n   2. Minitest"},
		{"the prompt shown: every line after it", endEarlierLimit + endWhole + "\n⏺ Reading.\n  ⎿  Login expired · Please run /login\n\n" + rule + "\n" + ask + "\n",
			endPrompt, "\n  Your role: reproduce the bug, and write what you found to findings-fx-repro.md.\n\n⏺ Reading.\n  ⎿  Login expired · Please run /login\n\n" +
				rule + "\n" + ask + "\n"},
		// A prompt line after the last match is a later prompt, or the
		// run's in a form not looked for: the match is an earlier turn's
		// placeholder, and the dialog's box alone is read (the T4 fix
		// review's P3-2), as TurnOutput falls back to the last output.
		{"an earlier placeholder and its limit above the prompt in a form not looked for",
			"> [Pasted text #1 +20 lines]\n\n" + endEarlierLimit + "> You are an agent of the magnum…\n\n⏺ I'll ask.\n\n" + rule + "\n" + ask + "\n",
			endPrompt, ask},
		{"an earlier placeholder and its limit above a short prompt",
			"> [Pasted text #1 +20 lines]\n\n" + endEarlierLimit + "> go on\n\n⏺ I'll ask.\n\n" + rule + "\n" + ask + "\n", "go on", ask},
		// A dialog with no options leaves the turn's prompt the last line
		// marked as input: what follows it, the turn's output, makes it the
		// prompt and not a composer (composerAt), so an earlier factory
		// prompt above, and its turn's limit, are never the read.
		{"the turn's prompt the last marked line over a dialog with no options",
			"> You are an agent of the magnum factory, on the Jira issue PR-12345, a bug in talkable/talkable.\n\n" +
				"  Your role: find the cause, and write it to cause.md.\n\n" + endEarlierLimit + endWhole + "\n⏺ I'll ask.\n\n" + rule +
				"\n Run bin/rspec spec/models/user_spec.rb now? (y/n)\n", endPrompt,
			"\n  Your role: reproduce the bug, and write what you found to findings-fx-repro.md.\n\n⏺ I'll ask.\n\n" + rule +
				"\n Run bin/rspec spec/models/user_spec.rb now? (y/n)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DialogOutput(tc.screen, tc.prompt); got != tc.want {
				t.Fatalf("DialogOutput = %q, want %q", got, tc.want)
			}
		})
	}
	for backend, s := range endScreens(endEarlierLimit + endWhole + "\n⏺ I'll ask.\n\n" + rule + "\n" + ask + "\n") {
		t.Run("an earlier limit above the prompt "+backend, func(t *testing.T) {
			if got := DialogOutput(s, endPrompt); strings.Contains(got, "hit your limit") || !strings.Contains(got, "Which test framework") {
				t.Fatalf("DialogOutput = %q, want the dialog without the earlier turn's limit", got)
			}
		})
	}
}

// The turn's last output is at most turnEndLines lines of its last block.
// A short labelled rule the turn wrote is output, as bareComposer reads a
// rule under composerRuleMin runes as content; the composer's own top rule
// and Claude Code's turn-duration line are not.
func TestTurnOutputReadsTheLastBlockWhereThePromptDoesNotShow(t *testing.T) {
	screen := "⏺ An earlier answer.\n\n⏺ Line 1\n  Line 2\n  Line 3\n  Line 4\n  Line 5\n  Line 6\n  Line 7\n" + endClaudeRest
	want := "  Line 2\n  Line 3\n  Line 4\n  Line 5\n  Line 6\n  Line 7"
	if got := TurnOutput(screen, endPrompt); got != want {
		t.Fatalf("TurnOutput = %q, want %q", got, want)
	}
	for file, rest := range realClaudeRests(t) {
		screen := "⏺ An earlier answer.\n\n⏺ Totals\n  12 specs, 0 failures\n─── done ─\n" + rest
		if got, want := TurnOutput(screen, endPrompt), "⏺ Totals\n  12 specs, 0 failures\n─── done ─"; got != want {
			t.Fatalf("%s: TurnOutput = %q, want %q", file, got, want)
		}
		// A line a spinner's mark begins that is no turn-duration line (a
		// list the turn wrote with "·" bullets) is output (the T4 fix
		// review's mutant M5).
		screen = "⏺ An earlier answer.\n\n⏺ The limits:\n· You've hit your limit · resets 4pm (UTC)\n" + rest
		if got, want := TurnOutput(screen, endPrompt), "⏺ The limits:\n· You've hit your limit · resets 4pm (UTC)"; got != want {
			t.Fatalf("%s: TurnOutput = %q, want %q", file, got, want)
		}
	}
}

// Where the prompt shows, whole or as a paste placeholder, every line the
// turn wrote after it up to the composer is read, not only its last block.
// The turn's health line is not in its last block here, so only the
// prompt's own line, found, reads it (the T4 review's mutants A5, A7, A8):
// a factory prompt's first line wrapped at the pane's width (only its
// first turnAnchorRunes runes are on one screen line), Codex's paste
// placeholder, and an earlier factory prompt above the turn's (every
// factory prompt's first line starts alike: the last line that shows it
// counts).
func TestTurnOutputReadsEveryLineAfterThePrompt(t *testing.T) {
	out := "\n⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n\n※ Tip: run /usage to see your limits."
	first, rest, _ := strings.Cut(endWhole, "\n")
	runes := []rune(first)
	if len(runes) <= 80 {
		t.Fatalf("the prompt's first line %q fits an 80-column pane: the wrapped case needs a longer one", first)
	}
	wrapped := string(runes[:80]) + "\n  " + strings.TrimSpace(string(runes[80:])) + "\n" + rest
	earlierPrompt := "> You are an agent of the magnum factory, on the Jira issue PR-12345, a bug in talkable/talkable.\n\n" +
		"  Your role: find the cause, and write it to cause.md.\n\n" + endEarlierLimit
	for _, tc := range []struct{ name, shown, rest string }{
		{"whole", endWhole, endClaudeRest},
		{"pasted", "> [Pasted text #2 +2 lines]\n", endClaudeRest},
		{"wrapped at the pane's width", wrapped, endClaudeRest},
		{"pasted into Codex", "› [Pasted Content 178 chars]\n", endCodexRest},
		{"below an earlier factory prompt", earlierPrompt + endWhole, endClaudeRest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := TurnOutput(endEarlierLimit+tc.shown+out+"\n"+tc.rest, endPrompt)
			if !strings.Contains(got, out) || strings.Contains(got, "resets 3pm") || strings.ContainsAny(got, "❯›") {
				t.Fatalf("TurnOutput = %q, want %q and nothing of the earlier turn or the composer", got, out)
			}
		})
	}
}

// Where no composer shows, composerLineOf takes the turn's own prompt for
// one, and whether that line is the composer or the prompt is read from
// what follows it, never from whether a line above shows the prompt too
// (the T4 fix review's P3-1): every factory prompt's first line starts
// alike, so an earlier factory prompt above made the earlier turn's output
// the read, its limit pausing a turn that ended well and a turn that ended
// on a limit reading clean. A real composer whose draft holds the prompt's
// first runes is still the composer, Claude Code's between its rules and
// Codex's above its status line: a limit above it is still read, whether
// the prompt shows or has scrolled off.
func TestTheTurnsPromptIsToldFromTheComposerByWhatFollowsIt(t *testing.T) {
	earlier := func(mark string) string {
		return mark + " You are an agent of the magnum factory, on the Jira issue PR-12345, a bug in talkable/talkable.\n\n" +
			"  Your role: find the cause, and write it to cause.md.\n\n"
	}
	const (
		claudeLimit = "⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n     /upgrade to increase your usage limit.\n"
		claudeClean = "⏺ Reproduced: the spec fails on master.\n"
		codexLimit  = "• Reading the spec.\n\n■ You've hit your usage limit. Upgrade to Pro or try again at 4:05 PM.\n"
		codexClean  = "• Reproduced: the spec fails on master.\n"
		draft       = "You are an agent of the magnum factory, on the Jira issue PR-12345, a bug in talkable/talkable."
	)
	codexWhole := "›" + strings.TrimPrefix(endWhole, ">")
	claudeDraft := "\n" + endRule + "\n❯ " + draft + "\n" + endRule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	codexDraft := "\n› " + draft + "\n\n  100% context left · ? for shortcuts\n"
	for _, tc := range []struct {
		name, screen string
		limit        bool
	}{
		{"claude, an earlier turn's limit, the turn ended well", earlier(">") + claudeLimit + "\n" + endWhole + "\n" + claudeClean, false},
		{"claude, the earlier turn ended well, the turn on a limit", earlier(">") + claudeClean + "\n" + endWhole + "\n" + claudeLimit, true},
		{"claude, the turn's limit right under its prompt", earlier(">") + claudeClean + "\n" + endWhole +
			"  ⎿  You've hit your limit · resets 4pm (UTC)\n", true},
		{"codex, an earlier turn's limit, the turn ended well", earlier("›") + codexLimit + "\n" + codexWhole + "\n" + codexClean, false},
		{"codex, the earlier turn ended well, the turn on a limit", earlier("›") + codexClean + "\n" + codexWhole + "\n" + codexLimit, true},
		{"claude, a draft holding the prompt, the prompt scrolled off", claudeLimit + claudeDraft, true},
		{"claude, a draft holding the prompt, the prompt shown", endWhole + "\n" + claudeLimit + claudeDraft, true},
		{"codex, a draft holding the prompt, the prompt scrolled off", codexLimit + codexDraft, true},
		{"codex, a draft holding the prompt, the prompt shown", codexWhole + "\n" + codexLimit + codexDraft, true},
		// A composer's box is a composer's frame: its border, and a
		// draft's next line inside it, are no output of a turn.
		{"an older composer's box, the prompt scrolled off", claudeLimit + "\n╭" + strings.Repeat("─", 40) + "╮\n│ >" +
			strings.Repeat(" ", 38) + "│\n╰" + strings.Repeat("─", 40) + "╯\n  ? for shortcuts\n", true},
		{"an older composer's box holding a two-line draft", claudeLimit + "\n╭" + strings.Repeat("─", 40) + "╮\n│ > go on, and" +
			strings.Repeat(" ", 27) + "│\n│   fix the spec" + strings.Repeat(" ", 24) + "│\n╰" + strings.Repeat("─", 40) + "╯\n", true},
		// Long rules in Codex's output frame no Claude composer: the line
		// under the upper one is the turn's, its limit read above Codex's
		// composer.
		{"codex, the turn's limit between two rules", "• Reading the spec.\n" + endRule + "\n■ You've hit your usage limit. " +
			"Upgrade to Pro or try again at 4:05 PM.\n" + endRule + "\n" + endCodexRest, true},
		// Only rules from the left edge and at least composerRuleMin runes
		// long frame Claude Code's composer: short ones, or long ones
		// indented in a turn's output, around the turn's prompt frame none,
		// and the turn's limit under its prompt is read.
		{"codex, short rules around the turn's prompt and its output", "───\n" + codexWhole + "\n" + codexLimit + "───\n" + endCodexRest, true},
		{"codex, indented rules around the turn's prompt and its output", "  " + endRule + "\n" + codexWhole + "\n" + codexLimit +
			"  " + endRule + "\n" + endCodexRest, true},
		// Any line at the left edge under a marked line makes it a prompt
		// the agent took (the T4 fix-2 review's mutant S7), Claude Code's
		// turn-duration line too: the turn under it ended well, and the
		// earlier turn's limit above it is no part of it.
		{"claude, an earlier turn's limit, the turn's prompt and its duration line", earlier(">") + claudeLimit + "\n" + endWhole +
			"\n✻ Cooked for 1m 3s\n", false},
		{"claude, the turn's prompt and its duration line, the prompt alone on the screen", claudeLimit + "\n" + endWhole +
			"\n✻ Worked for 22m 46s · done 1:06 AM\n", false},
	} {
		for backend, s := range endScreens(tc.screen) {
			t.Run(tc.name+" "+backend, func(t *testing.T) {
				out := TurnOutput(s, endPrompt)
				if h := ClassifyAt(out, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)); (h.Kind == HealthUsageLimit) != tc.limit {
					t.Fatalf("TurnOutput = %q, its health %+v; want a usage limit: %v", out, h, tc.limit)
				}
			})
		}
	}
}

// Claude Code's composer is found by its rules (the T4 fix review's
// P3-3), however long the list of its agents under it: with the prompt
// scrolled off, the turn's limit above the composer is read whether one
// agent is listed or eight. A count of lines from the screen's bottom lost
// the composer under five, and the read took the agent list for the turn's
// last output.
func TestAClaudeComposerAboveAnyListOfAgentsIsFound(t *testing.T) {
	for n := 1; n <= 8; n++ {
		rest := "\n" + strings.Repeat("─", 74) + " PR #12345 fx-repro - talkable ─\n❯ \n" + strings.Repeat("─", 113) +
			"\n  Opus 5.5 | factory1@HEAD | 245k/1m (24%) | effort: high\n" +
			fmt.Sprintf("  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← %d agents · ↓ to manage\n\n  ⏺ main\n", n)
		for i := range n {
			rest += fmt.Sprintf("  ◯ explore-%d  Read the refund path's specs   %ds\n", i+1, 10+i)
		}
		screen := "⏺ Reading spec/models/user_spec.rb\n  ⎿  You've hit your limit · resets 4pm (UTC)\n" + rest
		for backend, s := range endScreens(screen) {
			t.Run(fmt.Sprintf("%d agents %s", n, backend), func(t *testing.T) {
				out := TurnOutput(s, endPrompt)
				if h := ClassifyAt(out, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)); h.Kind != HealthUsageLimit {
					t.Fatalf("TurnOutput = %q, its health %+v; want the turn's usage limit", out, h)
				}
			})
		}
	}
}

// apiError is the assistant entry Claude Code writes itself when it gives
// up on an API call.
func apiError(at time.Time, text string) tline {
	l := assistantSays(at, text)
	l["isApiErrorMessage"] = true
	l["message"].(map[string]any)["stop_reason"] = "stop_sequence"
	return l
}

// Only an API call that failed on its way cut the turn off: Claude Code's
// class server_error with no HTTP status, whatever its words (every such
// text of three weeks of transcripts, 2026-12-31). An overload, a limit, a
// logout and a refused request are none: asking again would not help, or
// must not happen. Neither is an error the turn went on after.
func TestAClaudeTurnTheNetworkCutOffIsToldFromEveryOtherError(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	of := func(text string, class, status any) tline {
		l := apiError(at.Add(time.Minute), text)
		l["error"] = class
		if status != nil {
			l["apiErrorStatus"] = status
		}
		return l
	}
	nullStatus := of("API Error: Connection lost mid-response. The response above may be incomplete.", "server_error", nil)
	nullStatus["apiErrorStatus"] = nil
	for _, tc := range []struct {
		name string
		end  []any
		want bool
	}{
		{"no network", []any{of("API Error: Can't reach the API server — check your internet or DNS (ENOTFOUND)", "server_error", nil)}, true},
		{"a lost connection, its status null", []any{nullStatus}, true},
		{"a computer that slept", []any{of("API Error: Your computer went to sleep mid-response. The response above may be incomplete.", "server_error", nil)}, true},
		{"an answer that stopped", []any{of("API Error: The response stopped arriving. The response above may be incomplete.", "server_error", nil)}, true},
		{"an overload", []any{of("API Error: 529 Overloaded. This is a server-side issue, usually temporary", "server_error", 529)}, false},
		{"a usage limit", []any{of("You've hit your limit · resets 4pm (UTC)", "rate_limit", 429)}, false},
		{"a logout", []any{of("Login expired · Please run /login", "authentication_failed", nil)}, false},
		{"a refused request", []any{of("API Error: the model's safeguards flagged this message", "invalid_request", nil)}, false},
		{"an error with no class", []any{apiError(at.Add(time.Minute), "API Error: something else")}, false},
		{"an error the turn went on after", []any{of("API Error: The response stopped arriving.", "server_error", nil),
			assistantSays(at.Add(2*time.Minute), "Reproduced."), turnEnded(at.Add(2 * time.Minute))}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "t.jsonl")
			writeLines(t, path, append([]any{humanPrompt(at.Add(time.Second), endPrompt)}, tc.end...)...)
			end, ok, err := claudeTurnEnd(path, 0, at, PromptDigest(endPrompt))
			if err != nil || !ok || end.CutOff != tc.want {
				t.Fatalf("claudeTurnEnd = %+v, %v, %v; want an end with CutOff %v", end, ok, err, tc.want)
			}
		})
	}
}

func TestAClaudeTurnsEndIsReadFromItsOwnTranscript(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	const limit = "You've hit your limit · resets 4pm (UTC)"
	sidechain := func(l tline) tline { l["isSidechain"] = true; return l }
	for _, tc := range []struct {
		name  string
		lines []any
		ok    bool
		err   string
	}{
		{"an earlier turn's limit, the turn ended well", []any{humanPrompt(at.Add(-time.Hour), "reproduce the bug"),
			apiError(at.Add(-59*time.Minute), "You've hit your limit · resets 3pm (UTC)"),
			humanPrompt(at.Add(time.Second), endPrompt), assistantSays(at.Add(time.Minute), "Reproduced."), turnEnded(at.Add(time.Minute))}, true, ""},
		{"the turn ended on a limit", []any{humanPrompt(at.Add(time.Second), endPrompt),
			assistantSays(at.Add(30*time.Second), "I'll read the spec."), apiError(at.Add(time.Minute), limit)}, true, limit},
		{"a retry after the error ended well", []any{humanPrompt(at.Add(time.Second), endPrompt),
			apiError(at.Add(time.Minute), "API Error: 529 Overloaded"), assistantSays(at.Add(2*time.Minute), "Reproduced."),
			turnEnded(at.Add(2 * time.Minute))}, true, ""},
		{"the turn still works", []any{humanPrompt(at.Add(time.Second), endPrompt),
			toolUse(at.Add(time.Minute), "toolu_1", "Bash", map[string]any{"command": "bin/rspec"})}, false, ""},
		{"an end, then work again", []any{humanPrompt(at.Add(time.Second), endPrompt),
			apiError(at.Add(time.Minute), limit), toolUse(at.Add(2*time.Minute), "toolu_1", "Bash", map[string]any{"command": "bin/rspec"})}, false, ""},
		{"the prompt typed before the record", []any{humanPrompt(at.Add(-time.Minute), endPrompt),
			apiError(at.Add(-30*time.Second), limit)}, false, ""},
		{"no turn of the text", []any{humanPrompt(at.Add(time.Second), "something else"), apiError(at.Add(time.Minute), limit)}, false, ""},
		{"a newer prompt's turn", []any{humanPrompt(at.Add(time.Second), endPrompt), assistantSays(at.Add(time.Minute), "Done."),
			turnEnded(at.Add(time.Minute)), humanPrompt(at.Add(2*time.Minute), "go on"), apiError(at.Add(3*time.Minute), limit)}, true, limit},
		{"a subagent's error after the turn's end", []any{humanPrompt(at.Add(time.Second), endPrompt),
			assistantSays(at.Add(time.Minute), "Done."), turnEnded(at.Add(time.Minute)), sidechain(apiError(at.Add(2*time.Minute), limit))}, true, ""},
		{"a command after the turn's end", []any{humanPrompt(at.Add(time.Second), endPrompt), apiError(at.Add(time.Minute), limit),
			userPrompt(at.Add(2*time.Minute), "<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args></command-args>")},
			true, limit},
		{"a queued prompt taken into the turn", append(append([]any{humanPrompt(at.Add(-time.Minute), "reproduce the bug")},
			anyLines(absorbed(at.Add(time.Second), at.Add(2*time.Second), endPrompt))...), apiError(at.Add(time.Minute), limit)), true, limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "t.jsonl")
			writeLines(t, path, tc.lines...)
			end, ok, err := claudeTurnEnd(path, 0, at, PromptDigest(endPrompt))
			if err != nil || ok != tc.ok || (ok && end.Message != tc.err) {
				t.Fatalf("claudeTurnEnd = %+v, %v, %v; want ok %v, error %q", end, ok, err, tc.ok, tc.err)
			}
		})
	}
}

func anyLines(ls []tline) []any {
	out := make([]any, len(ls))
	for i, l := range ls {
		out[i] = l
	}
	return out
}

func TestACodexTurnsEndIsReadFromItsOwnRollout(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		lines     []any
		ok        bool
		err, info string
		fromEnd   bool // read from the file's end as it is written (a cursor)
	}{
		{"an earlier turn's limit, the turn ended well", []any{codexUserMessage(at.Add(-time.Hour), "find the cause"),
			taskComplete(at.Add(-59*time.Minute), "You've hit your usage limit.", "usage_limit_exceeded"),
			codexUserMessage(at.Add(time.Second), endPrompt), taskComplete(at.Add(time.Minute), "", "")}, true, "", "", false},
		{"the turn's refusal", []any{codexUserMessage(at.Add(time.Second), endPrompt),
			taskComplete(at.Add(time.Minute), "This content was flagged for possible cybersecurity risk.", CodexCyberPolicy)},
			true, "This content was flagged for possible cybersecurity risk.", CodexCyberPolicy, false},
		{"an interrupted turn", []any{codexUserMessage(at.Add(time.Second), endPrompt),
			map[string]any{"timestamp": stamp(at.Add(time.Minute)), "type": "event_msg", "payload": map[string]any{"type": "turn_aborted"}}},
			true, "", "", false},
		{"the turn still works", []any{codexUserMessage(at.Add(time.Second), endPrompt)}, false, "", "", false},
		{"the same text typed before the record", []any{codexUserMessage(at.Add(-time.Minute), endPrompt),
			taskComplete(at.Add(-30*time.Second), "You've hit your usage limit.", "usage_limit_exceeded")}, false, "", "", false},
		// The same text typed again (a retry after a pause) whose turn the
		// rollout does not hold yet: the read starts at the record's cursor,
		// past the earlier turn.
		{"only what the rollout holds after the cursor", []any{codexUserMessage(at.Add(time.Second), endPrompt),
			taskComplete(at.Add(time.Minute), "You've hit your usage limit.", "usage_limit_exceeded")}, false, "", "", true},
		// A newer prompt (yours, a task notification) begins a newer turn,
		// whose end is the pane's (the T4 review's mutant A2).
		{"a newer prompt's turn", []any{codexUserMessage(at.Add(time.Second), endPrompt), taskComplete(at.Add(time.Minute), "", ""),
			codexUserMessage(at.Add(2*time.Minute), "go on"), taskComplete(at.Add(3*time.Minute), "You've hit your usage limit.", "usage_limit_exceeded")},
			true, "You've hit your usage limit.", "usage_limit_exceeded", false},
		{"a newer prompt's turn still at work", []any{codexUserMessage(at.Add(time.Second), endPrompt), taskComplete(at.Add(time.Minute), "", ""),
			codexUserMessage(at.Add(2*time.Minute), "go on")}, false, "", "", false},
		// Codex's separate error events (the T4 review's P3-3): the turn's
		// error where its task_complete carries none.
		{"the turn's error event", []any{codexUserMessage(at.Add(time.Second), endPrompt),
			codexErrorEvent(at.Add(time.Minute), "You've hit your usage limit.", "usage_limit_exceeded"), taskComplete(at.Add(time.Minute), "", "")},
			true, "You've hit your usage limit.", "usage_limit_exceeded", false},
		{"an earlier turn's error event", []any{codexUserMessage(at.Add(-time.Hour), "find the cause"),
			codexErrorEvent(at.Add(-59*time.Minute), "You've hit your usage limit.", "usage_limit_exceeded"),
			taskComplete(at.Add(-59*time.Minute), "", ""), codexUserMessage(at.Add(time.Second), endPrompt), taskComplete(at.Add(time.Minute), "", "")},
			true, "", "", false},
		{"an error event of a turn interrupted", []any{codexUserMessage(at.Add(time.Second), endPrompt),
			codexErrorEvent(at.Add(time.Minute), "unexpected status 401 Unauthorized", "unauthorized"),
			map[string]any{"timestamp": stamp(at.Add(time.Minute)), "type": "event_msg", "payload": map[string]any{"type": "turn_aborted"}}},
			true, "unexpected status 401 Unauthorized", "unauthorized", false},
		{"the task_complete's own error first", []any{codexUserMessage(at.Add(time.Second), endPrompt),
			codexErrorEvent(at.Add(30*time.Second), "stream disconnected before completion", "other"),
			taskComplete(at.Add(time.Minute), "You've hit your usage limit.", "usage_limit_exceeded")},
			true, "You've hit your usage limit.", "usage_limit_exceeded", false},
		{"an error event without an info", []any{codexUserMessage(at.Add(time.Second), endPrompt),
			codexErrorEvent(at.Add(time.Minute), "stream disconnected before completion", nil), taskComplete(at.Add(time.Minute), "", "")},
			true, "stream disconnected before completion", "", false},
		// Two error events in one turn: the last counts (the T4 fix
		// review's mutant M14).
		{"the last of the turn's two error events", []any{codexUserMessage(at.Add(time.Second), endPrompt),
			codexErrorEvent(at.Add(30*time.Second), "stream disconnected before completion", "other"),
			codexErrorEvent(at.Add(time.Minute), "You've hit your usage limit.", "usage_limit_exceeded"), taskComplete(at.Add(time.Minute), "", "")},
			true, "You've hit your usage limit.", "usage_limit_exceeded", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "r.jsonl")
			writeLines(t, path, tc.lines...)
			var from int64
			if tc.fromEnd {
				fi, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				from = fi.Size()
			}
			end, ok, err := codexTurnEnd(path, from, at, PromptDigest(endPrompt))
			if err != nil || ok != tc.ok || (ok && (end.Message != tc.err || end.Info != tc.info)) {
				t.Fatalf("codexTurnEnd = %+v, %v, %v; want ok %v, error %q (%q)", end, ok, err, tc.ok, tc.err, tc.info)
			}
		})
	}
}

// codexErrorEvent is the error event a Codex rollout records at at (Codex's
// protocol: an event_msg of type error, its message and codex_error_info
// beside its type; info nil for none).
func codexErrorEvent(at time.Time, msg string, info any) map[string]any {
	payload := map[string]any{"type": "error", "message": msg}
	if info != nil {
		payload["codex_error_info"] = info
	}
	return map[string]any{"timestamp": stamp(at), "type": "event_msg", "payload": payload}
}

// A Codex turn whose helper agent's turn Codex refused ended in that
// refusal, whatever the session's own turn says (it ended clean, or it has
// no end yet), Helper naming the helper, a refusal before the turn too (the
// T4 fix review's P1-1: a refusal anywhere in the session refuses); the
// session's own refusal comes first; a helper's other error is not the
// turn's.
func TestACodexTurnsEndHoldsItsHelpersRefusal(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	run := e.codexRun(RoleJudge, nil)
	s, err := e.st.SessionByID(e.ctx, *run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	const qa = "01a0fbf8-0000-7000-8000-0000000000b1"
	refusal := "This content was flagged for possible cybersecurity risk."
	own := func(end ...map[string]any) {
		codexRollout(t, home, now.Add(-time.Hour), append([]map[string]any{codexUserMessage(now.Add(time.Second), run.PromptText),
			subAgentActivity(now.Add(10*time.Second), "started", qa)}, end...)...)
	}
	for _, tc := range []struct {
		name         string
		end          []map[string]any // the session's own turn's end
		helper       map[string]any   // the helper's turn's end
		ok           bool
		info, helped string
	}{
		{"a clean turn, its helper refused", []map[string]any{taskComplete(now.Add(time.Minute), "", "")},
			taskComplete(now.Add(30*time.Second), refusal, CodexCyberPolicy), true, CodexCyberPolicy, qa},
		{"a turn with no end yet, its helper refused", nil,
			taskComplete(now.Add(30*time.Second), refusal, CodexCyberPolicy), true, CodexCyberPolicy, qa},
		{"the session's own refusal first", []map[string]any{taskComplete(now.Add(time.Minute), refusal, CodexCyberPolicy)},
			taskComplete(now.Add(30*time.Second), refusal, CodexCyberPolicy), true, CodexCyberPolicy, ""},
		{"a helper's other error", []map[string]any{taskComplete(now.Add(time.Minute), "", "")},
			taskComplete(now.Add(30*time.Second), "unexpected status 404 Not Found", "other"), true, "", ""},
		{"a helper refused before the turn", []map[string]any{taskComplete(now.Add(time.Minute), "", "")},
			taskComplete(now.Add(-time.Hour), refusal, CodexCyberPolicy), true, CodexCyberPolicy, qa},
	} {
		t.Run(tc.name, func(t *testing.T) {
			own(tc.end...)
			helperRollout(t, home, qa, codexSID, now.Add(-2*time.Hour), tc.helper)
			end, ok := e.m.TurnEnd(e.ctx, s, run)
			if ok != tc.ok || end.Info != tc.info || end.Helper != tc.helped {
				t.Fatalf("TurnEnd = %+v, %v; want ok %v, info %q, helper %q", end, ok, tc.ok, tc.info, tc.helped)
			}
		})
	}
}

// A Codex cybersecurity refusal anywhere in the session refuses the turn,
// with no time bound (the T4 fix review's P1-1): in the session's own
// rollout or in any of its helpers', recorded by a turn's task_complete or
// an error event, from any earlier turn of any run. The factory quits a
// session on every refusal it reads, so a live session that holds one is a
// refusal it missed: a helper refused before a later text of the run (the
// watchdog's nudge, the fixer's time-up line, the continuation after a
// denied permission) began a newer turn that ended clean, a helper refused
// in an earlier run, a helper that outlived its parent's turn and refused
// after it. The pauses keep their turn's bound: a usage limit from before
// the turn, the session's or a helper's, is no end of it.
func TestACodexRefusalAnywhereInTheSessionRefusesTheTurn(t *testing.T) {
	const (
		qa      = "01a0fbf8-0000-7000-8000-0000000000c1"
		refusal = "This content was flagged for possible cybersecurity risk."
		prompt  = "find the cause of the failing refund spec"
		limit   = "You've hit your usage limit."
	)
	aborted := func(at time.Time) map[string]any {
		return map[string]any{"timestamp": stamp(at), "type": "event_msg", "payload": map[string]any{"type": "turn_aborted"}}
	}
	start := func(t *testing.T) sessionRig {
		t.Helper()
		e := newEnv(t)
		home := t.TempDir()
		e.m.d.CodexHome = home
		run := e.codexRun(RoleJudge, nil)
		s, err := e.st.SessionByID(e.ctx, *run.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		g := sessionRig{e: e, home: home, s: s, run: run, at: e.clock.Now()}
		g.deliver(t, run, store.DeliverPrompt, prompt)
		return g
	}
	end := func(t *testing.T, g sessionRig, run store.Run) (TurnError, bool) {
		t.Helper()
		return g.e.m.TurnEnd(g.e.ctx, g.s, run)
	}
	refused := func(t *testing.T, g sessionRig, run store.Run, helper string) {
		t.Helper()
		if te, ok := end(t, g, run); !ok || te.Info != CodexCyberPolicy || te.Helper != helper || !strings.Contains(te.Message, "cybersecurity risk") {
			t.Fatalf("TurnEnd = %+v, %v; want the refusal, helper %q", te, ok, helper)
		}
	}

	// The reviewer's probe: the run's helper refused at T+3m, a later text
	// of the run at T+30m, the turn it interrupted aborted, the text's
	// newer turn clean.
	for what, text := range map[string]string{
		store.DeliverTell:     "You seem stuck: if a command hangs, stop it and go on another way.",
		store.DeliverContinue: "magnum denied that command: go on another way.",
	} {
		t.Run("a helper refused before a later "+what+" of the run", func(t *testing.T) {
			g := start(t)
			helperRollout(t, g.home, qa, codexSID, g.at.Add(10*time.Second),
				taskComplete(g.at.Add(3*time.Minute), refusal, CodexCyberPolicy), taskComplete(g.at.Add(4*time.Minute), "", ""))
			g.e.clock.Add(30 * time.Minute)
			g.deliver(t, g.run, what, text)
			codexRollout(t, g.home, g.at.Add(-time.Hour), codexUserMessage(g.at.Add(time.Second), prompt),
				subAgentActivity(g.at.Add(10*time.Second), "started", qa), aborted(g.at.Add(30*time.Minute)),
				codexUserMessage(g.at.Add(30*time.Minute+time.Second), text), taskComplete(g.at.Add(31*time.Minute), "", ""))
			refused(t, g, g.run, qa)
		})
	}
	t.Run("a helper refused in an earlier run", func(t *testing.T) {
		g := start(t)
		helperRollout(t, g.home, qa, codexSID, g.at.Add(10*time.Second), taskComplete(g.at.Add(3*time.Minute), refusal, CodexCyberPolicy))
		g.e.clock.Add(time.Hour)
		later := g.e.runIn(RoleJudge, g.s)
		g.deliver(t, later, store.DeliverPrompt, "now write the fix")
		codexRollout(t, g.home, g.at.Add(-time.Hour), codexUserMessage(g.at.Add(time.Second), prompt),
			subAgentActivity(g.at.Add(10*time.Second), "started", qa), taskComplete(g.at.Add(5*time.Minute), "", ""),
			codexUserMessage(g.at.Add(time.Hour+time.Second), "now write the fix"), taskComplete(g.at.Add(time.Hour+2*time.Minute), "", ""))
		refused(t, g, later, qa)
	})
	t.Run("a helper that refused after its parent's turn ended", func(t *testing.T) {
		g := start(t)
		codexRollout(t, g.home, g.at.Add(-time.Hour), codexUserMessage(g.at.Add(time.Second), prompt),
			subAgentActivity(g.at.Add(10*time.Second), "started", qa), taskComplete(g.at.Add(time.Minute), "", ""))
		helperRollout(t, g.home, qa, codexSID, g.at.Add(10*time.Second),
			map[string]any{"timestamp": stamp(g.at.Add(50 * time.Second)), "type": "event_msg", "payload": map[string]any{"type": "token_count"}})
		if te, ok := end(t, g, g.run); !ok || te != (TurnError{}) {
			t.Fatalf("TurnEnd = %+v, %v; want the turn's clean end while its helper works on", te, ok)
		}
		// The helper's refusal, written once the turn ended: every later
		// read of the session sees it.
		helperRollout(t, g.home, qa, codexSID, g.at.Add(10*time.Second), taskComplete(g.at.Add(2*time.Minute), refusal, CodexCyberPolicy))
		refused(t, g, g.run, qa)
		g.e.clock.Add(time.Hour)
		later := g.e.runIn(RoleJudge, g.s)
		g.deliver(t, later, store.DeliverPrompt, "now write the fix")
		codexRollout(t, g.home, g.at.Add(-time.Hour), codexUserMessage(g.at.Add(time.Second), prompt),
			subAgentActivity(g.at.Add(10*time.Second), "started", qa), taskComplete(g.at.Add(time.Minute), "", ""),
			codexUserMessage(g.at.Add(time.Hour+time.Second), "now write the fix"), taskComplete(g.at.Add(time.Hour+2*time.Minute), "", ""))
		refused(t, g, later, qa)
	})
	t.Run("the session's own refusal of an earlier turn", func(t *testing.T) {
		g := start(t)
		codexRollout(t, g.home, g.at.Add(-2*time.Hour), codexUserMessage(g.at.Add(-time.Hour), "read the spec"),
			taskComplete(g.at.Add(-59*time.Minute), refusal, CodexCyberPolicy),
			codexUserMessage(g.at.Add(time.Second), prompt), taskComplete(g.at.Add(time.Minute), "", ""))
		refused(t, g, g.run, "")
	})
	t.Run("a refusal only an error event records", func(t *testing.T) {
		g := start(t)
		codexRollout(t, g.home, g.at.Add(-2*time.Hour), codexUserMessage(g.at.Add(-time.Hour), "read the spec"),
			codexErrorEvent(g.at.Add(-59*time.Minute), refusal, CodexCyberPolicy), taskComplete(g.at.Add(-59*time.Minute), "", ""),
			codexUserMessage(g.at.Add(time.Second), prompt), taskComplete(g.at.Add(time.Minute), "", ""))
		refused(t, g, g.run, "")
	})
	t.Run("a helper's refusal only an error event records", func(t *testing.T) {
		g := start(t)
		helperRollout(t, g.home, qa, codexSID, g.at.Add(10*time.Second),
			codexErrorEvent(g.at.Add(30*time.Second), refusal, map[string]any{CodexCyberPolicy: map[string]any{}}),
			taskComplete(g.at.Add(40*time.Second), "", ""))
		codexRollout(t, g.home, g.at.Add(-time.Hour), codexUserMessage(g.at.Add(time.Second), prompt),
			subAgentActivity(g.at.Add(10*time.Second), "started", qa), taskComplete(g.at.Add(time.Minute), "", ""))
		refused(t, g, g.run, qa)
	})
	t.Run("a refusal in the rollout of another session's helper", func(t *testing.T) {
		g := start(t)
		helperRollout(t, g.home, qa, "01a0fbf8-ffff-7000-8000-00000000000f", g.at.Add(10*time.Second),
			taskComplete(g.at.Add(30*time.Second), refusal, CodexCyberPolicy))
		codexRollout(t, g.home, g.at.Add(-time.Hour), codexUserMessage(g.at.Add(time.Second), prompt),
			subAgentActivity(g.at.Add(10*time.Second), "started", qa), taskComplete(g.at.Add(time.Minute), "", ""))
		if te, ok := end(t, g, g.run); !ok || te != (TurnError{}) {
			t.Fatalf("TurnEnd = %+v, %v; want the turn's clean end", te, ok)
		}
	})
	// A pause reads only the turn: a usage limit from before the turn's
	// text, the session's own or its helper's, is no end of it.
	t.Run("a usage limit from before the turn", func(t *testing.T) {
		g := start(t)
		helperRollout(t, g.home, qa, codexSID, g.at.Add(10*time.Second), taskComplete(g.at.Add(3*time.Minute), limit, "usage_limit_exceeded"))
		g.e.clock.Add(30 * time.Minute)
		g.deliver(t, g.run, store.DeliverTell, "go on")
		codexRollout(t, g.home, g.at.Add(-time.Hour), codexUserMessage(g.at.Add(time.Second), prompt),
			subAgentActivity(g.at.Add(10*time.Second), "started", qa), taskComplete(g.at.Add(5*time.Minute), limit, "usage_limit_exceeded"),
			codexUserMessage(g.at.Add(30*time.Minute+time.Second), "go on"), taskComplete(g.at.Add(31*time.Minute), "", ""))
		if te, ok := end(t, g, g.run); !ok || te != (TurnError{}) {
			t.Fatalf("TurnEnd = %+v, %v; want the newer turn's clean end, no earlier limit", te, ok)
		}
	})
}

// A read of the session's own turn that fails still has the session's
// refusals read, its helpers' too (the T4 fix review's P3-4): the screen
// never shows a helper's refusal, so TurnEnd returned "cannot tell" and
// the turn read clean. With no refusal, the failed read tells nothing.
func TestARefusalIsReadWhereTheTurnsOwnReadFails(t *testing.T) {
	storetest.Serial(t) // swaps codexTurnRead
	read := codexTurnRead
	codexTurnRead = func(string, int64, time.Time, string) (TurnError, bool, error) {
		return TurnError{}, false, errors.New("read rollout: input/output error")
	}
	t.Cleanup(func() { codexTurnRead = read })
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	run := e.codexRun(RoleJudge, nil)
	s, err := e.st.SessionByID(e.ctx, *run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	const qa = "01a0fbf8-0000-7000-8000-0000000000d1"
	codexRollout(t, home, now.Add(-time.Hour), codexUserMessage(now.Add(time.Second), run.PromptText),
		subAgentActivity(now.Add(10*time.Second), "started", qa), taskComplete(now.Add(time.Minute), "", ""))
	helperRollout(t, home, qa, codexSID, now.Add(10*time.Second), taskComplete(now.Add(20*time.Second), "", ""))
	if te, ok := e.m.TurnEnd(e.ctx, s, run); ok {
		t.Fatalf("TurnEnd = %+v, ok; want nothing told by a failed read", te)
	}
	helperRollout(t, home, qa, codexSID, now.Add(10*time.Second),
		taskComplete(now.Add(20*time.Second), "This content was flagged for possible cybersecurity risk.", CodexCyberPolicy))
	if te, ok := e.m.TurnEnd(e.ctx, s, run); !ok || te.Info != CodexCyberPolicy || te.Helper != qa {
		t.Fatalf("TurnEnd = %+v, %v; want helper %s's refusal", te, ok, qa)
	}
}

// sessionRig is a live Codex session of the judge's role and its run,
// whose prompt was typed at at, its rollouts under home.
type sessionRig struct {
	e    *env
	home string
	s    store.Session
	run  store.Run
	at   time.Time
}

// deliver writes the delivery record of text typed into run's session as
// what, at the clock's now, with no cursor (the rollout is read whole).
func (g sessionRig) deliver(t *testing.T, run store.Run, what, text string) {
	t.Helper()
	if _, err := g.e.st.OpenDelivery(g.e.ctx, store.Delivery{SessionID: g.s.ID, RunID: &run.ID, What: what, Backend: "herdr",
		Digest: PromptDigest(text)}, true); err != nil {
		t.Fatal(err)
	}
}

// A run's turn begins at the run's newest text typed into the pane, as its
// delivery record keeps it: the digest of the text as typed (never the
// run's stored prompt, which is redacted), the record's time and its
// cursor in this file; a text never typed is left out, and a cursor past
// the file's end (a file written anew) or in another file reads it whole.
func TestTheTurnOfARunBeginsAtItsNewestTypedText(t *testing.T) {
	e := newEnv(t)
	tr := e.claudeTranscript()
	id := e.promptClaude()
	run, err := e.st.RunByID(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	run.PromptText = "[redacted]"
	s := e.session(RoleClaude)
	tr.add(humanPrompt(e.clock.Now(), claudePrompt), turnEnded(e.clock.Now().Add(time.Minute)))
	fi, err := os.Stat(tr.path)
	if err != nil {
		t.Fatal(err)
	}

	digest, _, from := e.m.turnStart(e.ctx, run, tr.path)
	if digest != PromptDigest(claudePrompt) || from != 0 {
		t.Fatalf("turnStart = %s, %d; want the typed prompt's digest from the start", digest, from)
	}

	open := func(what, text string, size int64) store.Delivery {
		t.Helper()
		e.clock.Add(time.Minute)
		d, err := e.st.OpenDelivery(e.ctx, store.Delivery{SessionID: s.ID, RunID: &id, What: what, Backend: "herdr",
			Digest: PromptDigest(text), Cursor: store.DeliveryCursor{Path: tr.path, Size: size}}, true)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	goOn := open(store.DeliverContinue, "go on", fi.Size())
	never := open(store.DeliverTell, "stop", fi.Size())
	if err := e.st.SettleDelivery(e.ctx, never.ID, store.DeliveryNo, "", ""); err != nil {
		t.Fatal(err)
	}
	digest, since, from := e.m.turnStart(e.ctx, run, tr.path)
	if digest != PromptDigest("go on") || !since.Equal(goOn.CreatedAt.Add(-deliverySlack)) || from != fi.Size() {
		t.Fatalf("turnStart = %s, %v, %d; want the continuation's digest, its time less the slack, from %d",
			digest, since, from, fi.Size())
	}

	open(store.DeliverContinue, "go on", fi.Size()+1)
	if _, _, from := e.m.turnStart(e.ctx, run, tr.path); from != 0 {
		t.Fatalf("turnStart reads from %d of a file shorter than its cursor, want 0", from)
	}
	other := tr.path + ".other" // a conversation the session moved to, longer than the cursor
	if err := os.WriteFile(other, []byte(strings.Repeat("\n", int(fi.Size())+10)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, from := e.m.turnStart(e.ctx, run, other); from != 0 {
		t.Fatalf("turnStart reads from %d of a file its cursor does not name, want 0", from)
	}
}

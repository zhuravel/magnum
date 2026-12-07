package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/store"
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

// The turn's last output is at most turnEndLines lines of its last block.
func TestTurnOutputReadsTheLastBlockWhereThePromptDoesNotShow(t *testing.T) {
	screen := "⏺ An earlier answer.\n\n⏺ Line 1\n  Line 2\n  Line 3\n  Line 4\n  Line 5\n  Line 6\n  Line 7\n" + endClaudeRest
	want := "  Line 2\n  Line 3\n  Line 4\n  Line 5\n  Line 6\n  Line 7"
	if got := TurnOutput(screen, endPrompt); got != want {
		t.Fatalf("TurnOutput = %q, want %q", got, want)
	}
}

// Where the prompt shows, whole or as a paste placeholder, every line the
// turn wrote after it up to the composer is read, not only its last block.
func TestTurnOutputReadsEveryLineAfterThePrompt(t *testing.T) {
	out := "\n⏺ Reading the spec.\n  ⎿  You've hit your limit · resets 4pm (UTC)\n\n※ Tip: run /usage to see your limits."
	for name, shown := range map[string]string{"whole": endWhole, "pasted": "> [Pasted text #2 +2 lines]\n"} {
		t.Run(name, func(t *testing.T) {
			got := TurnOutput(endEarlierLimit+shown+out+"\n"+endClaudeRest, endPrompt)
			if !strings.Contains(got, out) || strings.Contains(got, "resets 3pm") || strings.Contains(got, "❯") {
				t.Fatalf("TurnOutput = %q, want %q and nothing of the earlier turn or the composer", got, out)
			}
		})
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

// A Codex turn whose helper agent's turn Codex refused since the turn
// began ended in that refusal, whatever the session's own turn says (it
// ended clean, or it has no end yet), Helper naming the helper; the
// session's own refusal comes first; a helper's other error, or a refusal
// before the turn, is not the turn's.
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
			taskComplete(now.Add(-time.Hour), refusal, CodexCyberPolicy), true, "", ""},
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

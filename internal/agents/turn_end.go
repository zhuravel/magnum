package agents

// What a finished turn produced, for the health of its end (bridge T4): a
// usage limit, a logout or an overload an earlier turn left behind never
// pauses anything. The factory cut a turn's screen after the prompt's first
// line clipped with an ellipsis no screen shows (and Claude Code may show a
// long paste as a placeholder), so it read the whole screen, earlier turns
// included, and the last health line in it won.
//
// Two sources, the first that can tell:
//   - TurnEnd: the turn's own record, a Claude transcript or a Codex
//     rollout, read from the delivery of the turn's text on (its record's
//     cursor), which knows where the turn began: the error the turn ended
//     with, or none. Claude Code writes a limit, a logout, an overload and a
//     model's limit as an assistant entry of its own (isApiErrorMessage:
//     "You've hit your limit · resets 3pm", "Login expired · Please run
//     /login", "API Error: 529 Overloaded…"), Codex the error of a turn in
//     its task_complete or an error event of the turn's. A Codex
//     cybersecurity refusal is read from the whole session instead, its
//     own rollout and its helper agents': it never lets Codex go on.
//   - TurnOutput: the screen, cut after the last line that shows the
//     turn's prompt (its first line's first runes, or the CLI's paste
//     placeholder) above the composer; where none shows, only the turn's
//     last output above the composer counts, never a line higher up.
//     DialogOutput reads a pane blocked on a dialog the same way, the
//     dialog's own box where the prompt does not show.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/store"
)

// TurnEnd reads how session s's turn of run ended from the session's own
// record (see the file's doc): the Claude transcript or Codex rollout of
// the conversation the session's id names, from where the file stood when
// the run's newest text was typed into the pane (a prompt, a continuation,
// a note: its delivery record). The turn begins at the last user turn
// holding that text (its digest, stamped at or after the record less
// deliverySlack), or a queued prompt with it that Claude Code took into its
// turn; a later prompt (yours, a task notification) begins a newer turn,
// and that one is read. The error is the API error Claude Code wrote
// itself when it is the turn's last assistant entry, or the error of a
// Codex turn (codexTurnEnd: its task_complete's, else its last error
// event's; TurnError: Message "" for a turn that ended without one).
// Codex never goes on with content it refused (DECISIONS "A refused helper
// agent ends the round"): a Codex turn ended in the cybersecurity refusal
// Codex recorded anywhere in the session (sessionRefusal), with no time
// bound, in its own rollout or in a helper agent's (Helper naming the
// helper; a refused helper leaves the session's turn ending clean), by any
// turn of any run, read first, so ok is then true whether or not the
// session's own turn shows its end or could be read. Only the turn's own
// end pauses: a usage limit, a logout or an overload from before the turn
// is none of it. Otherwise ok is false when the record cannot tell: a
// kind that keeps none, no session id, a file not found or not read, no
// turn of the text in it, or no end of that turn yet. With no delivery
// record of the run, the run's own prompt text (stored redacted) and its
// creation stand in.
func (m *Manager) TurnEnd(ctx context.Context, s store.Session, run store.Run) (TurnError, bool) {
	kind := m.sessionKind(s)
	sid := store.Deref(s.SessionID)
	if !keepsTranscript(kind) || sid == "" {
		return TurnError{}, false
	}
	path, err := m.conversationPath(s, sid)
	if err != nil {
		return TurnError{}, false
	}
	if kind == KindCodex {
		// Codex must never go on with content it refused: a refusal
		// anywhere in the session, read before the turn's own end, whose
		// read may fail (the T4 fix review's P1-1 and P3-4).
		if te, found := m.sessionRefusal(s, sid, path); found {
			return te, true
		}
	}
	digest, since, from := m.turnStart(ctx, run, path)
	read := claudeTurnEnd
	if kind == KindCodex {
		read = codexTurnRead
	}
	end, ok, err := read(path, from, since, digest)
	if err != nil {
		m.logErr(ctx, err, "agents: %s: read the end of run %s's turn: %v", s.Role, run.ID, err)
		return TurnError{}, false
	}
	return end, ok
}

// sessionRefusal is the cybersecurity refusal Codex recorded anywhere in
// session sid of s, with no time bound (TurnEnd): in the session's own
// rollout at path, else in that of one of its helper agents (Helper set),
// whichever turn of whichever run recorded it (refusalIn). A helper's
// rollout that does not name sid as its parent, or that cannot be found or
// read, holds none of the session's (logged). The factory quits a session
// on every refusal it reads, so a live session that holds one is a refusal
// it missed: a helper refused before a later text of the run (a nudge, the
// fixer's time-up line, the continuation after a deny) began a newer turn,
// or a helper that outlived its parent's turn refused after it.
func (m *Manager) sessionRefusal(s store.Session, sid, path string) (TurnError, bool) {
	te, found, helpers, err := refusalIn(path, "")
	if err != nil {
		m.logAt(slog.LevelWarn, "agents: %s: read the Codex rollout for a refusal: %v", s.Role, err)
	}
	if found {
		return te, true
	}
	home := m.codexHome(s)
	for _, id := range helpers {
		hp, err := rolloutIn(home, id)
		if err != nil {
			m.logAt(slog.LevelWarn, "agents: %s: helper agent %s: %v", s.Role, id, err)
			continue
		}
		te, found, _, err := refusalIn(hp, sid)
		if err != nil {
			m.logAt(slog.LevelWarn, "agents: %s: helper agent %s: %v", s.Role, id, err)
		}
		if found {
			te.Helper = id
			return te, true
		}
	}
	return TurnError{}, false
}

// refusalIn reads the whole rollout at path for the last cybersecurity
// refusal Codex recorded in it (refusalOf), of any turn, and lists the
// helper agents it started or messaged, each once, in order (as
// spawnedHelpers does). With parent set, a helper's rollout, its first line
// must be a session_meta naming parent as its parent session; one that
// does not holds nothing of parent's (an error).
func refusalIn(path, parent string) (te TurnError, found bool, helpers []string, err error) {
	first := parent != ""
	var orphan error
	err = eachRolloutLine(path, "", func(line []byte) bool {
		if first {
			first = false
			var ev rolloutEvent
			if json.Unmarshal(line, &ev) != nil || ev.Type != "session_meta" || ev.Payload.ParentThreadID != parent {
				orphan = fmt.Errorf("its rollout does not name session %s as its parent", parent)
				return false
			}
			return true
		}
		if !bytes.Contains(line, []byte(CodexCyberPolicy)) && !bytes.Contains(line, []byte(`"SubAgentActivity"`)) {
			return true // most lines: no JSON decoding
		}
		var ev rolloutEvent
		if json.Unmarshal(line, &ev) != nil {
			return true
		}
		if r, ok := refusalOf(ev); ok {
			te, found = r, true
		}
		if it := ev.Payload.Item; ev.Payload.Type == "item_completed" && it != nil && it.Type == "SubAgentActivity" &&
			rolloutID(it.Thread) && !slices.Contains(helpers, it.Thread) {
			helpers = append(helpers, it.Thread)
		}
		return true
	})
	if orphan != nil {
		return TurnError{}, false, nil, orphan
	}
	return te, found, helpers, err
}

// refusalOf is the cybersecurity refusal (cyber_policy) rollout event ev
// records, if it records one: a turn's task_complete with that error, or
// an error event (an event_msg of type error) with that codex_error_info.
func refusalOf(ev rolloutEvent) (TurnError, bool) {
	var te TurnError
	switch {
	case ev.Payload.Type == "task_complete" && ev.Payload.Error != nil:
		te = turnError(ev)
	case ev.Payload.Type == "error" && ev.Type == "event_msg":
		te = errorOf(ev.Payload.Message, ev.Payload.Info)
	}
	return te, te.Info == CodexCyberPolicy
}

// turnStart is where run's turn begins in the file at path: the digest of
// the run's newest text typed into the pane (its newest delivery record not
// settled as never typed; a command of magnum's has no run), that record's
// time less deliverySlack, and the size the file had then when the
// record's cursor names this file and the file is not shorter now (else
// 0). With no such record, the run's prompt text and creation, and 0.
func (m *Manager) turnStart(ctx context.Context, run store.Run, path string) (digest string, since time.Time, from int64) {
	digest, since = PromptDigest(run.PromptText), run.CreatedAt.Add(-deliverySlack)
	if m.d.Store == nil {
		return digest, since, 0
	}
	ds, err := m.d.Store.DeliveriesOfRun(ctx, run.ID)
	if err != nil {
		return digest, since, 0
	}
	for _, d := range slices.Backward(ds) {
		if d.State == store.DeliveryNo {
			continue
		}
		if d.Cursor.Path == path {
			if fi, err := os.Stat(path); err == nil && fi.Size() >= d.Cursor.Size {
				from = d.Cursor.Size
			}
		}
		return d.Digest, d.CreatedAt.Add(-deliverySlack), from
	}
	return digest, since, 0
}

// claudeTurnEnd reads the Claude transcript at path from byte from on for
// the end of the turn of the text of digest typed at or after since
// (TurnEnd). Only the conversation's own thread counts (a subagent's
// sidechain is not), a slash command's record and a command's output begin
// no turn, and claudeTurnMark tells an end from work.
func claudeTurnEnd(path string, from int64, since time.Time, digest string) (end TurnError, ok bool, err error) {
	found, ended := false, false
	err = eachLineFrom(path, from, "", func(line []byte) bool {
		var e struct {
			tEntry
			Subtype string `json:"subtype"`
		}
		if json.Unmarshal(line, &e) != nil || e.IsSidechain {
			return true
		}
		blocks := contentBlocks(e.Message.Content)
		text, begins := e.prompt(blocks)
		if begins {
			if _, cmd := SlashCommand(text); cmd || cliOutput(text) {
				begins = false
			}
		} else if _, taken := e.takenIn(); taken {
			a, _ := e.Attachment.(map[string]any)
			text, begins = str(a["prompt"]), true
		}
		if begins {
			if !e.Timestamp.Before(since) && PromptDigest(text) == digest {
				found = true
			}
			end, ended = TurnError{}, false // a turn begins: the run's, or a newer one
			return true
		}
		if !found {
			return true
		}
		if e.Type == "assistant" {
			end = TurnError{}
			if e.IsAPIErrorMessage {
				end.Message = detail(firstText(blocks))
			}
		}
		if mark, work := claudeTurnMark(&e.tEntry, e.Subtype); mark {
			ended = true
		} else if work {
			ended = false
		}
		return true
	})
	return end, found && ended, err
}

// firstText is the text of the first text block of blocks ("" for none).
func firstText(blocks []tBlock) string {
	for _, b := range blocks {
		if b.Type == "text" {
			return b.Text
		}
	}
	return ""
}

// codexTurnRead is how TurnEnd reads a Codex turn's end: codexTurnEnd, a
// test's read that fails in its place.
var codexTurnRead = codexTurnEnd

// codexTurnEnd reads the Codex rollout at path from byte from on for the
// end of the turn of the text of digest typed at or after since (TurnEnd):
// a task_complete or a turn_aborted after the turn's user_message, with
// the turn's error: its task_complete's, else the last error event the
// turn recorded (Codex's separate record of an error: an event_msg of type
// error, its message and codex_error_info beside its type), else none.
func codexTurnEnd(path string, from int64, since time.Time, digest string) (end TurnError, ok bool, err error) {
	found, ended := false, false
	var failed TurnError // the turn's last error event
	err = eachLineFrom(path, from, "", func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"user_message"`)) && !bytes.Contains(line, []byte(`"task_complete"`)) &&
			!bytes.Contains(line, []byte(`"turn_aborted"`)) && !bytes.Contains(line, []byte(`"error"`)) {
			return true // most lines: no JSON decoding
		}
		var ev rolloutEvent
		if json.Unmarshal(line, &ev) != nil {
			return true
		}
		switch ev.Payload.Type {
		case "user_message":
			if !ev.Timestamp.Before(since) && PromptDigest(ev.Payload.Message) == digest {
				found = true
			}
			end, ended, failed = TurnError{}, false, TurnError{} // a turn begins: the run's, or a newer one
		case "error":
			if ev.Type == "event_msg" {
				failed = errorOf(ev.Payload.Message, ev.Payload.Info)
			}
		case "task_complete", "turn_aborted":
			end, ended = failed, true
			if ev.Payload.Type == "task_complete" && ev.Payload.Error != nil {
				end = turnError(ev)
			}
		}
		return true
	})
	return end, found && ended, err
}

const (
	// turnAnchorRunes is how much of a prompt's first line TurnOutput looks
	// for on a screen: its first runes, which fit on one line of a pane
	// that is that wide and a little more (Claude Code and Codex wrap a
	// prompt they show at the pane's width, after their mark).
	turnAnchorRunes = 48
	// turnAnchorMin is the shortest first line, in bytes, that anchors: a
	// shorter one ("go on") could be any line of output.
	turnAnchorMin = 12
	// turnEndLines bounds the last output TurnOutput reads where no line
	// shows the prompt: a health line Claude Code or Codex ends a turn on
	// takes one to three lines, a long one wrapped in a narrow pane more.
	turnEndLines = 6
)

// pastePlaceholder is what a CLI shows in place of a long paste: Claude
// Code's "[Pasted text #2 +40 lines]" (or "[Pasted text #2]"), Codex's
// "[Pasted Content 1250 chars]".
var pastePlaceholder = regexp.MustCompile(`\[Pasted text #\d+(?: \+\d+ lines)?\]|\[Pasted Content \d+ chars\]`)

// turnDurationLine is the line Claude Code draws under a turn that ended,
// right above its composer: its spinner's mark, a verb and how long the
// turn took ("✻ Cooked for 22m 46s · done 1:06 AM", "✻ Crunched for 6m
// 57s · done 12:29 PM"), as a line's text trimmed. It is no output of the
// turn's.
var turnDurationLine = regexp.MustCompile(`^[·✢✳✶✻✽] \p{Lu}\p{Ll}+ for \d+[hms]\b`)

// TurnOutput is the part of text, a read of a pane's recent lines, that
// the turn of prompt produced, for the health of its end (see the file's
// doc), its lines as screenLines gives them and only those above the
// agent's composer (composerAt; the read's end where none shows): the
// lines after the last of them that shows the prompt, or the turn's last
// output (lastOutput) where none shows it or a line after it shows another
// prompt. A line shows the prompt when it holds the first turnAnchorRunes
// runes of the prompt's first line (cut on a rune, no ellipsis; none for a
// first line under turnAnchorMin bytes) or a paste placeholder; the last
// such line counts. The composer and what is below it never show the
// prompt: a draft there, a paste placeholder or the prompt's own first
// runes too, is not yet sent (the T4 review's P3-1). Where no composer
// shows, the turn's own prompt is no composer (composerAt reads it from
// what follows it), so it is found like any line above one. Another prompt
// is a line marked as one (promptStart): a later turn's, or this prompt's
// in a form not looked for below an earlier turn's placeholder (a CLI shows
// a placeholder after its mark too).
func TurnOutput(text, prompt string) string {
	lines := screenLines(text)
	end := len(lines)
	if at := composerAt(lines); at >= 0 {
		end = at
	}
	shown := promptShownAt(lines[:end], turnAnchor(prompt))
	out := lines[shown+1 : end]
	if shown < 0 || slices.ContainsFunc(out, promptStart.MatchString) {
		out = lastOutput(lines[:end])
	}
	return strings.Join(out, "\n")
}

// DialogOutput is the part of text, a read of a pane blocked on a dialog
// magnum leaves alone, that the turn of prompt produced, for the health
// the dialog shows (a limit, a logout or an overload pauses its kind as on
// a turn's end): the lines after the last one that shows the prompt (as
// TurnOutput finds it, above the composer where one shows), the dialog
// among them; where none shows, or a line after it shows another prompt
// (laterPrompt), as TurnOutput then falls back to the last output, the
// dialog's own box alone (dialogBox). A line from before the turn's prompt
// never counts (the T4 review's P3-2, the T4 fix review's P3-2).
func DialogOutput(text, prompt string) string {
	lines := screenLines(text)
	end := len(lines)
	if at := composerAt(lines); at >= 0 {
		end = at
	}
	if shown := promptShownAt(lines[:end], turnAnchor(prompt)); shown >= 0 && !slices.ContainsFunc(lines[shown+1:end], laterPrompt) {
		return strings.Join(lines[shown+1:], "\n")
	}
	return strings.Join(dialogBox(lines), "\n")
}

// laterPrompt reports whether line, one after the line a read found the
// prompt on, shows another prompt (promptStart), unless it is a dialog's
// option under its cursor, which takes a prompt's mark ("❯ 1. RSpec").
func laterPrompt(line string) bool {
	if !promptStart.MatchString(line) {
		return false
	}
	m := composerLine.FindStringSubmatch(stripBox(line))
	return m == nil || !optionText.MatchString(strings.TrimSpace(m[1]))
}

// composerAt is the line of the agent's composer in lines, a read of its
// pane, for what a turn produced (TurnOutput, DialogOutput); -1 for none.
// Claude Code's is found by its rules (framedComposerAt), so the list of
// its agents under it, of any length, never pushes it out of the read (the
// T4 fix review's P3-3). Elsewhere it is the input line composerLineOf
// finds, if what follows that line is a composer's (composerTail): a line
// marked as input that a turn's output follows is a prompt the agent took,
// the turn's own where no composer shows, whatever line above shows a
// prompt too (the T4 fix review's P3-1: every factory prompt's first line
// starts alike, and an earlier one above made the earlier turn's output
// the read).
func composerAt(lines []string) int {
	if at := framedComposerAt(lines); at >= 0 {
		return at
	}
	at, _ := composerLineOf(lines)
	if at >= 0 && !composerTail(lines[at+1:]) {
		return -1
	}
	return at
}

// framedComposerAt is the line of Claude Code's composer in lines, found by
// its rules as bareComposer finds them, from column 0 and at least
// composerRuleMin runes long: the last unlabelled one (plainRuleLine) is
// its bottom rule, the composer rule next above it (composerRuleLine) its
// top rule, and the line right under the top rule, an input line
// (composerLine), the composer; -1 where the lines show no such frame. Any
// number of lines may follow the bottom rule: the status lines and the
// list of the session's agents.
func framedComposerAt(lines []string) int {
	rule := func(i int, rx *regexp.Regexp) bool {
		l := strings.TrimRightFunc(lines[i], unicode.IsSpace)
		return utf8.RuneCountInString(l) >= composerRuleMin && rx.MatchString(l)
	}
	bottom := len(lines) - 1
	for bottom >= 0 && !rule(bottom, plainRuleLine) {
		bottom--
	}
	for top := bottom - 1; top >= 0; top-- {
		if rule(top, composerRuleLine) {
			if top+1 < bottom && composerLine.MatchString(strings.TrimRightFunc(lines[top+1], unicode.IsSpace)) {
				return top + 1
			}
			break
		}
	}
	return -1
}

// composerTail reports whether lines, those under a line marked as input,
// are a composer's: up to its first rule or box border (Claude Code's
// bottom rule, a composer's box), none but blank and indented lines (the
// rest of a draft, Codex's status line). A line of a turn's output before
// that makes the marked line a prompt the agent took: one at the left edge
// (Claude Code's "⏺" and its turn-duration line, Codex's "•" and "■") or
// one that begins with an output's connector under the prompt (Claude
// Code's "⎿", Codex's "└").
func composerTail(lines []string) bool {
	for _, l := range lines {
		t := strings.TrimSpace(l)
		lead, _ := utf8.DecodeRuneInString(t)
		switch {
		case t == "":
		case isRule(l) || strings.ContainsRune(boxSides, lead):
			return true
		case !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t"), strings.HasPrefix(t, "⎿"), strings.HasPrefix(t, "└"):
			return false
		}
	}
	return true
}

// boxSides are the box characters a line inside a box begins with (its
// borders are rules: isRule).
const boxSides = "│┃║"

// dialogLines bounds how far above a dialog's last line dialogBox looks
// for the rule over it: a permission dialog with its command or diff, the
// longest Claude Code draws, fits.
const dialogLines = 40

// dialogBox is the dialog at the bottom of lines, a blocked pane's: the
// lines below the nearest rule (isRule: Claude Code draws one over its
// dialogs, and a box's top border is one) above its last line, within
// dialogLines lines; blank and border lines and a composer rule
// (outputLine) under it are left out. Where no rule is that close, its
// last block (lastOutput).
func dialogBox(lines []string) []string {
	end := len(lines)
	for end > 0 && !outputLine(lines[end-1]) {
		end--
	}
	for i := end - 1; i >= max(0, end-dialogLines); i-- {
		if isRule(lines[i]) {
			return lines[i+1 : end]
		}
	}
	return lastOutput(lines[:end])
}

// turnAnchor is what of prompt TurnOutput looks for on a screen: the
// first turnAnchorRunes runes of its first line, trimmed, cut on a rune
// with no ellipsis; "" for a first line shorter than turnAnchorMin bytes.
func turnAnchor(prompt string) string {
	prompt = strings.TrimSpace(strings.ReplaceAll(screenText(prompt), "\r\n", "\n"))
	first, _, _ := strings.Cut(prompt, "\n")
	anchor := strings.TrimSpace(first)
	if utf8.RuneCountInString(anchor) > turnAnchorRunes {
		anchor = strings.TrimSpace(string([]rune(anchor)[:turnAnchorRunes]))
	}
	if len(anchor) < turnAnchorMin {
		return ""
	}
	return anchor
}

// promptShownAt is the index of the last of lines that shows the prompt
// whose anchor (turnAnchor) is anchor (TurnOutput), -1 for none.
func promptShownAt(lines []string, anchor string) int {
	at := -1
	for i, l := range lines {
		if (anchor != "" && strings.Contains(l, anchor)) || pastePlaceholder.MatchString(l) {
			at = i
		}
	}
	return at
}

// lastOutput is the turn's last output in lines, a screen's above its
// composer: the last run of output lines (outputLine), at most its last
// turnEndLines.
func lastOutput(lines []string) []string {
	end := len(lines)
	for end > 0 && !outputLine(lines[end-1]) {
		end--
	}
	start := end
	for start > 0 && end-start < turnEndLines && outputLine(lines[start-1]) {
		start--
	}
	return lines[start:end]
}

// outputLine reports whether line, a screen's above an agent's composer,
// may be a turn's output: it is neither blank, nor a rule or a box's
// border alone (stripBox), nor the composer's top rule labelled with the
// session's name ("──── PR #12 claude-review - talkable ─": composerRuleLine,
// at least composerRuleMin runes, as bareComposer reads it), nor Claude
// Code's turn-duration line (turnDurationLine), which magnum's Claude
// panes draw under every turn (the T4 review's P2-1).
func outputLine(line string) bool {
	t := strings.TrimSpace(line)
	switch {
	case stripBox(t) == "":
		return false
	case utf8.RuneCountInString(t) >= composerRuleMin && composerRuleLine.MatchString(t):
		return false
	}
	return !turnDurationLine.MatchString(t)
}

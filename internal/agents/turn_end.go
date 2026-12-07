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
//     its task_complete, and a helper agent's refusal in the helper's own
//     rollout.
//   - TurnOutput: the screen, cut after the last line that shows the
//     turn's prompt (its first line's first runes, or the CLI's paste
//     placeholder); where none shows, only the turn's last output above
//     the composer counts, never a line higher up.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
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
// Codex turn's task_complete (TurnError: Message "" for a turn that ended
// without one).
// A Codex turn one of whose session's helper agents ended a turn in a
// cybersecurity refusal at or after the turn's start (helperTurnError, as
// TurnError reads them) ended in that refusal, Helper naming the helper,
// unless the session's own turn ended in one: a refused helper leaves the
// session's turn ending clean, and Codex never goes on with content it
// refused (DECISIONS "A refused helper agent ends the round"); ok is then
// true whether or not the session's own turn shows its end. Otherwise ok
// is false when the record cannot tell: a kind that keeps none, no session
// id, a file not found or not read, no turn of the text in it, or no end
// of that turn yet. With no delivery record of the run, the run's own
// prompt text (stored redacted) and its creation stand in.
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
	digest, since, from := m.turnStart(ctx, run, path)
	read := claudeTurnEnd
	if kind == KindCodex {
		read = codexTurnEnd
	}
	end, ok, err := read(path, from, since, digest)
	if err != nil {
		m.logErr(ctx, err, "agents: %s: read the end of run %s's turn: %v", s.Role, run.ID, err)
		return TurnError{}, false
	}
	if kind == KindCodex && end.Info != CodexCyberPolicy {
		// A helper's refusal leaves the session's turn ending clean: Codex
		// must never go on with content it refused.
		if h, found := m.helperTurnError(s, sid, path, since); found && h.Info == CodexCyberPolicy {
			return h, true
		}
	}
	return end, ok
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

// codexTurnEnd reads the Codex rollout at path from byte from on for the
// end of the turn of the text of digest typed at or after since (TurnEnd):
// a task_complete (with its error, when it has one) or a turn_aborted after
// the turn's user_message.
func codexTurnEnd(path string, from int64, since time.Time, digest string) (end TurnError, ok bool, err error) {
	found, ended := false, false
	err = eachLineFrom(path, from, "", func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"user_message"`)) && !bytes.Contains(line, []byte(`"task_complete"`)) &&
			!bytes.Contains(line, []byte(`"turn_aborted"`)) {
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
			end, ended = TurnError{}, false // a turn begins: the run's, or a newer one
		case "task_complete", "turn_aborted":
			end, ended = TurnError{}, true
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

// TurnOutput is the part of text, a read of a pane's recent lines, that
// the turn of prompt produced, for the health of its end (see the file's
// doc), its lines as screenLines gives them and only those above the
// agent's composer (composerLineOf, when it shows below the prompt; the
// read's end otherwise): the lines after the last one that shows the
// prompt, or the turn's last output (lastOutput) where none shows it or a
// line after it shows another prompt. A line shows the prompt when it
// holds the first turnAnchorRunes runes of the prompt's first line (cut on
// a rune, no ellipsis; none for a first line under turnAnchorMin bytes) or
// a paste placeholder; the last such line counts. Another prompt is a line
// marked as one (promptStart): a later turn's, or this prompt's in a form
// not looked for below an earlier turn's placeholder (a CLI shows a
// placeholder after its mark too).
func TurnOutput(text, prompt string) string {
	lines := screenLines(text)
	shown := promptShownAt(lines, prompt)
	end := len(lines)
	if at, _ := composerLineOf(lines); at > shown {
		end = at
	}
	out := lines[shown+1 : end]
	if shown < 0 || slices.ContainsFunc(out, promptStart.MatchString) {
		out = lastOutput(lines[:end])
	}
	return strings.Join(out, "\n")
}

// promptShownAt is the index of the last of lines that shows prompt
// (TurnOutput), -1 for none.
func promptShownAt(lines []string, prompt string) int {
	prompt = strings.TrimSpace(strings.ReplaceAll(screenText(prompt), "\r\n", "\n"))
	first, _, _ := strings.Cut(prompt, "\n")
	anchor := strings.TrimSpace(first)
	if utf8.RuneCountInString(anchor) > turnAnchorRunes {
		anchor = strings.TrimSpace(string([]rune(anchor)[:turnAnchorRunes]))
	}
	if len(anchor) < turnAnchorMin {
		anchor = ""
	}
	at := -1
	for i, l := range lines {
		if (anchor != "" && strings.Contains(l, anchor)) || pastePlaceholder.MatchString(l) {
			at = i
		}
	}
	return at
}

// lastOutput is the turn's last output in lines, a screen's above its
// composer: the last run of lines that are neither blank nor a rule or a
// box's border alone (stripBox), at most its last turnEndLines.
func lastOutput(lines []string) []string {
	end := len(lines)
	for end > 0 && stripBox(lines[end-1]) == "" {
		end--
	}
	start := end
	for start > 0 && end-start < turnEndLines && stripBox(lines[start-1]) != "" {
		start--
	}
	return lines[start:end]
}

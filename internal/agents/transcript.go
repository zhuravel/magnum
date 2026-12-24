package agents

// The text of the turns a person gave an agent, read back from the CLI's own
// record of its session: a Claude Code transcript, a Codex rollout. The
// factory reads them to prove that a prompt it sent arrived, to record what
// the operator typed into its panes (with what the agent said before), and
// to count what the operator typed to a task's agents.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// UserTurn is a prompt typed into an agent's pane, by a person or by magnum
// through herdr, as its transcript records it.
type UserTurn struct {
	At   time.Time // when the CLI stamped it
	Text string
	// Origin is what began the turn, as Claude Code records it ("human" for a
	// typed prompt); "" when the transcript names none (an older Claude Code,
	// every Codex rollout).
	Origin string
	// Before is what the agent said in its two turns before this one, oldest
	// first, each turn's texts joined by a line break: the text of the
	// assistant's messages (Claude) or of the agent's (Codex, in either
	// shape a rollout holds them) between two prompts. A turn that said
	// nothing is skipped, and a session's first turns have fewer.
	// ClaudeUserTurns and CodexUserTurns read it in the same pass over the
	// file; ClaudeQueuedTurns leaves it nil.
	Before []string
}

// replies keeps what the agent said in its last two turns that said
// anything, as a transcript is read a line at a time (UserTurn.Before).
type replies struct {
	last [2]string // the older first
	cur  []string  // the texts of the turn in progress
}

// say adds a text of the agent's to the turn in progress.
func (r *replies) say(text string) {
	if strings.TrimSpace(text) != "" {
		r.cur = append(r.cur, text)
	}
}

// turn ends the agent's turn in progress at a new prompt and returns what
// the agent said in its two turns before that prompt, oldest first.
func (r *replies) turn() []string {
	if len(r.cur) > 0 {
		r.last[0], r.last[1] = r.last[1], strings.Join(r.cur, "\n")
		r.cur = nil
	}
	var out []string
	for _, s := range r.last {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ClaudeUserTurns reads the user turns of the Claude Code transcript at path
// that are stamped at or after since (the zero time: all of them), in order:
// the user entries that start a turn (a string, or the first text block, is
// the Text; a tool result and the line esc writes are no turns), not the
// entries of a subagent's own thread, not text Claude Code adds itself
// (isMeta), not task notifications or messages another Claude session sent
// (notTyped), and not what Claude Code writes as a
// command's output (a slash or bash-mode command's stdout and stderr, the
// caveat before them: cliOutputTags) or a compaction's summary
// (isCompactSummary); the command record a slash command leaves stays (see
// SlashCommand). Each carries the text of the
// assistant's messages in the agent's two turns before it (Before; a turn a
// task notification began is one of the agent's turns too). The whole file
// is read, a line at a time; a line that is no JSON, such as the
// half-written last one, is skipped. A prompt typed while the agent worked
// and taken into the turn it was in is an attachment entry, not a user
// entry, and is not returned.
func ClaudeUserTurns(path string, since time.Time) ([]UserTurn, error) {
	return claudeUserTurnsFrom(path, 0, since)
}

// claudeUserTurnsFrom is ClaudeUserTurns over what the transcript holds
// from byte from on (Before then knows only the turns after it).
func claudeUserTurnsFrom(path string, from int64, since time.Time) ([]UserTurn, error) {
	var out []UserTurn
	var said replies
	err := eachLineFrom(path, from, "", func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"user"`)) && !bytes.Contains(line, []byte(`"assistant"`)) {
			return true // most lines: no JSON decoding
		}
		var e tEntry
		if json.Unmarshal(line, &e) != nil || e.IsSidechain {
			return true
		}
		blocks := contentBlocks(e.Message.Content)
		if e.Type == "assistant" {
			for _, b := range blocks {
				if b.Type == "text" {
					said.say(b.Text)
				}
			}
			return true
		}
		text, ok := e.prompt(blocks)
		if !ok || cliOutput(text) {
			return true // no prompt, or one Claude Code wrote itself: no turn of anybody's
		}
		before := said.turn()
		if !e.notTyped(text) && !e.Timestamp.Before(since) {
			out = append(out, UserTurn{At: e.Timestamp, Text: text, Origin: e.originName(), Before: before})
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// pastedOpen opens a block Claude Code writes in a user entry for text that
// came as a paste (claudeTyped): `<pasted_content id="2772">` and a line
// break, its id a short hex string that its closing tag repeats.
var pastedOpen = regexp.MustCompile(`<pasted_content id="([0-9A-Za-z]+)">\n`)

// pastedGap is how many line breaks Claude Code puts on either side of a
// pasted block of its own (claudeTyped).
const pastedGap = 2

// claudeTyped is the text typed into a Claude Code pane, as its transcript
// records a user turn's (text), with Claude Code's own wrapping of a paste
// taken off: since 2.1.333 or so a prompt that came as a paste (every text
// magnum types is one) is recorded as
// "\n\n<pasted_content id=\"X\">\n" + the text + "\n</pasted_content id=\"X\">\n",
// and one whose bytes reached it in several reads of the terminal (1022
// bytes each, over herdr-core) as one such block per read, "\n\n\n" between
// two, and a last part too short for a block of its own after "\n\n", plain.
// Each block whose closing tag (a line break, then `</pasted_content
// id="X">`) repeats its opening's id becomes its content, and up to
// pastedGap line breaks right before its opening and right after its
// closing tag go with it, so the parts join as they were typed. A block
// that is not closed, or whose closing tag names another id, stays as it is,
// and so does text with no block. Every reader that compares a user turn
// with a text magnum typed (the delivery proof's FindPrompt, the run's
// TurnEnd) or tells magnum's turn from a person's (the turn watch) reads the
// turn through it, as ClaudeUserTurns and ClaudeQueuedTurns return it.
func claudeTyped(text string) string {
	if !strings.Contains(text, "<pasted_content id=") {
		return text
	}
	var b strings.Builder
	rest := text
	for {
		loc := pastedOpen.FindStringSubmatchIndex(rest)
		if loc == nil {
			break
		}
		closing := "\n</pasted_content id=\"" + rest[loc[2]:loc[3]] + "\">"
		end := strings.Index(rest[loc[1]:], closing)
		if end < 0 { // not closed with its own id: no block
			b.WriteString(rest[:loc[1]])
			rest = rest[loc[1]:]
			continue
		}
		b.WriteString(trimNewlines(rest[:loc[0]], pastedGap, strings.HasSuffix, strings.TrimSuffix))
		b.WriteString(rest[loc[1] : loc[1]+end])
		rest = trimNewlines(rest[loc[1]+end+len(closing):], pastedGap, strings.HasPrefix, strings.TrimPrefix)
	}
	b.WriteString(rest)
	return b.String()
}

// trimNewlines takes up to n line breaks off s at the end has and trim
// look at (strings.HasSuffix and TrimSuffix, or HasPrefix and TrimPrefix).
func trimNewlines(s string, n int, has func(string, string) bool, trim func(string, string) string) string {
	for range n {
		if !has(s, "\n") {
			break
		}
		s = trim(s, "\n")
	}
	return s
}

// cliOutputTags open the user entries Claude Code writes itself as a
// command's output: a slash command's (its stdout and stderr, and the caveat
// before them) and a bash-mode command's (its stdout and stderr).
var cliOutputTags = []string{"<local-command-stdout>", "<local-command-stderr>", "<local-command-caveat>", "<bash-stdout>", "<bash-stderr>"}

// cliOutput reports whether text, a user entry's, is a command's output that
// Claude Code wrote itself (cliOutputTags).
func cliOutput(text string) bool {
	text = strings.TrimSpace(text)
	return slices.ContainsFunc(cliOutputTags, func(tag string) bool { return strings.HasPrefix(text, tag) })
}

// SlashCommand is the slash command a user turn of a Claude Code transcript
// records, with its slash ("/model"): Claude Code files a slash command typed
// into the pane as a record of tags (<command-name>/model</command-name>,
// <command-message>, <command-args>), in no fixed order. ok is false for any
// other text.
func SlashCommand(text string) (name string, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<command-") {
		return "", false
	}
	_, rest, ok := strings.Cut(text, "<command-name>")
	if !ok {
		return "", false
	}
	name, _, ok = strings.Cut(rest, "</command-name>")
	if name = strings.TrimPrefix(strings.TrimSpace(name), "/"); !ok || name == "" {
		return "", false
	}
	return "/" + name, true
}

// MagnumCommands are the slash commands magnum types into an agent's pane
// outside any prompt, by name ("/model"): Compact's CompactCommand, and for
// every kind of cfg its switch_model and rename commands and the word its
// exit_keys type. They are the one list both sides of the factory's measure
// read: what the factory records of its panes, and the baseline of what
// the operator typed before it, drop their records (MagnumCommand), so a
// person's command of one of these names is dropped on both sides alike.
func MagnumCommands(cfg *config.Config) map[string]bool {
	cmds := map[string]bool{CompactCommand: true}
	for _, name := range cfg.KindNames() {
		k, _ := cfg.KindSpec(name)
		for _, cmd := range []string{k.SwitchModel, k.Rename, keysWord(k.ExitKeys)} {
			if word, _, _ := strings.Cut(strings.TrimSpace(cmd), " "); strings.HasPrefix(word, "/") && len(word) > 1 {
				cmds[word] = true
			}
		}
	}
	return cmds
}

// keysWord is the word keys type one printable key at a time, up to the
// first key that is no character ("/exit" of "/", "e", "x", "i", "t",
// "enter").
func keysWord(keys []string) string {
	var b strings.Builder
	for _, k := range keys {
		if utf8.RuneCountInString(k) != 1 {
			break
		}
		b.WriteString(k)
	}
	return b.String()
}

// MagnumCommand reports whether text, a user turn, is Claude Code's record of
// one of cmds (MagnumCommands).
func MagnumCommand(text string, cmds map[string]bool) bool {
	name, ok := SlashCommand(text)
	return ok && cmds[name]
}

// OriginQueued is the Origin of a prompt typed while the agent worked
// (ClaudeQueuedTurns).
const OriginQueued = "queued"

// ClaudeQueuedTurns reads the prompts typed into a Claude Code agent while
// it worked that the transcript at path records, stamped at or after since
// (the zero time: all of them), in order: the text of each queue-operation
// enqueue line, and the prompt of each queued_command attachment (the entry
// Claude Code writes when it takes a queued prompt into the turn it was in,
// stamped when the prompt was queued), task notifications left out. Origin
// is OriginQueued. ClaudeUserTurns returns neither, so what proves a prompt
// arrived, or counts what someone typed, reads both; one prompt may appear
// twice (queued, then taken in). Lines that are no JSON are skipped.
func ClaudeQueuedTurns(path string, since time.Time) ([]UserTurn, error) {
	return claudeQueuedTurnsFrom(path, 0, since)
}

// claudeQueuedTurnsFrom is ClaudeQueuedTurns over what the transcript holds
// from byte from on.
func claudeQueuedTurnsFrom(path string, from int64, since time.Time) ([]UserTurn, error) {
	var out []UserTurn
	err := eachLineFrom(path, from, `"queue`, func(line []byte) bool {
		var e tEntry
		if json.Unmarshal(line, &e) != nil || e.IsSidechain || e.Timestamp.Before(since) {
			return true
		}
		text := ""
		switch {
		case e.Type == "queue-operation" && e.Operation == "enqueue":
			text, _ = e.Content.(string)
			if text = claudeTyped(text); notTyped("", nil, "", text) {
				text = ""
			}
		case e.Type == "attachment":
			if _, ok := e.takenIn(); ok {
				text = e.queuedPrompt()
			}
		}
		if text != "" {
			out = append(out, UserTurn{At: e.Timestamp, Text: text, Origin: OriginQueued})
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// originName is what began the turn the entry starts: its turnOrigin, else
// its origin's kind, else "".
func (e *tEntry) originName() string {
	if o := str(e.TurnOrigin); o != "" {
		return o
	}
	o, _ := e.Origin.(map[string]any)
	return str(o["kind"])
}

// rolloutMessage is what a line of a Codex rollout records of the
// conversation: a text typed into the session, by a person or by magnum, or
// one the agent said.
type rolloutMessage struct {
	At   time.Time // the line's stamp
	User bool      // typed into the session; else the agent's
	Text string
	// item says the line is an item_completed event, the newer of the two
	// shapes; else it is a user_message or agent_message event, the older
	// (rolloutMessageOf).
	item bool
}

// rolloutMessageMarks are the names one of which a line that records a
// rolloutMessage holds: the two events of the older shape and the two items
// of the newer (rolloutMessageOf).
var rolloutMessageMarks = [][]byte{[]byte(`"user_message"`), []byte(`"agent_message"`), []byte(`"UserMessage"`), []byte(`"AgentMessage"`)}

// rolloutMessageLine reports whether line, a rollout's, may record a
// rolloutMessage: most lines record none and are never decoded.
func rolloutMessageLine(line []byte) bool {
	return slices.ContainsFunc(rolloutMessageMarks, func(mark []byte) bool { return bytes.Contains(line, mark) })
}

// rolloutMessageOf reads rollout event ev as a text typed into the session
// or one the agent said, in either shape Codex has written them: the one
// reader of both, for the user turns (CodexUserTurns), a turn's end
// (codexTurnEnd) and a first prompt Codex took (userMessageSince).
//   - The older (Codex 0.160 wrote it): an event of type user_message or
//     agent_message, the text its message.
//   - The newer (Codex 0.175.0 to 0.180.0 write it alone: on 2026-12-24
//     none of 996 of their rollouts held the older events, and no text
//     typed into a Codex pane since 12-07 had been proven; which version
//     dropped the events is not known): an item_completed event whose item
//     is a UserMessage or an AgentMessage, the text its content's text
//     parts joined (itemText).
//
// ok is false for any other event; a message with no text (an image alone)
// has Text "". Only an event is read (a line of type event_msg, as
// refusalOf reads an error): a response item is none whatever its payload
// calls itself, and rollouts of Codex 0.179 and 0.180 hold response items of
// payload type agent_message, the messages between agents, which nobody said
// to the session. The response items of role user are never read either:
// beside the typed text they hold what Codex adds itself (the environment's
// context, the instructions of AGENTS.md) and, in a helper's rollout forked
// from its parent's, the parent's prompt, which nobody typed here.
func rolloutMessageOf(ev rolloutEvent) (msg rolloutMessage, ok bool) {
	if ev.Type != "event_msg" {
		return msg, false
	}
	msg.At = ev.Timestamp
	switch it := ev.Payload.Item; {
	case ev.Payload.Type == "user_message":
		msg.User, msg.Text = true, ev.Payload.Message
	case ev.Payload.Type == "agent_message":
		msg.Text = ev.Payload.Message
	case ev.Payload.Type == "item_completed" && it != nil && (it.Type == "UserMessage" || it.Type == "AgentMessage"):
		msg.User, msg.Text, msg.item = it.Type == "UserMessage", itemText(it.Content), true
	default:
		return msg, false
	}
	return msg, true
}

// itemText is the text of the content of a UserMessage or AgentMessage item
// (rolloutMessageOf): its parts of type text (a UserMessage's "text", an
// AgentMessage's "Text"), joined with nothing between them, as Codex made
// the older events' message of them; an image or a mention is no text. ""
// for a content of another shape.
func itemText(content json.RawMessage) string {
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if strings.EqualFold(p.Type, "text") {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// rolloutMessages reads the messages of a rollout as its lines come, each
// once: a Codex that writes a message in both shapes (rolloutMessageOf)
// wrote one message. The record right after a message's, of the same side
// and the same text in the other shape, is that message again and is
// dropped; the same text in the same shape is typed, or said, twice.
type rolloutMessages struct {
	last *rolloutMessage // the last message returned, until its other shape came
}

// next reads ev (rolloutMessageOf) and reports whether it is a message not
// returned yet.
func (r *rolloutMessages) next(ev rolloutEvent) (rolloutMessage, bool) {
	msg, ok := rolloutMessageOf(ev)
	if !ok {
		return msg, false
	}
	if l := r.last; l != nil && l.User == msg.User && l.item != msg.item && l.Text == msg.Text {
		r.last = nil
		return msg, false
	}
	r.last = &msg
	return msg, true
}

// CodexUserTurns reads the user turns of the Codex rollout at path that are
// stamped at or after since (the zero time: all of them), in order: the
// texts typed into the session, in either shape Codex records them
// (rolloutMessageOf: a user_message event, or a UserMessage item), a turn
// written in both counted once (rolloutMessages), each with what the agent
// said in its two turns before it (Before). Unlike the tail scan TurnError
// makes, it reads the whole file, so a long turn's output never pushes a
// prompt out of reach. An empty message and a line that is no JSON are
// skipped.
func CodexUserTurns(path string, since time.Time) ([]UserTurn, error) {
	return codexUserTurnsFrom(path, 0, since)
}

// codexUserTurnsFrom is CodexUserTurns over what the rollout holds from
// byte from on.
func codexUserTurnsFrom(path string, from int64, since time.Time) ([]UserTurn, error) {
	var out []UserTurn
	var said replies
	var msgs rolloutMessages
	err := eachLineFrom(path, from, "", func(line []byte) bool {
		if !rolloutMessageLine(line) {
			return true // most lines: no JSON decoding
		}
		var ev rolloutEvent
		if json.Unmarshal(line, &ev) != nil {
			return true
		}
		msg, ok := msgs.next(ev)
		switch {
		case !ok, msg.Text == "":
		case !msg.User:
			said.say(msg.Text)
		default:
			before := said.turn()
			if !msg.At.Before(since) {
				out = append(out, UserTurn{At: msg.At, Text: msg.Text, Before: before})
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// TranscriptPath is the file the turns of session s are read from: the
// transcript of a Claude session (under the session's CLAUDE_CONFIG_DIR,
// else Deps.ClaudeDir; see transcriptPath), the rollout of a Codex session
// (under its CODEX_HOME, else Deps.CodexHome; see rolloutPath). It is an
// error for a shell pane, a kind with no such record, a session whose id is
// not recorded yet and a file that is not there.
func (m *Manager) TranscriptPath(ctx context.Context, s store.Session) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	kind := m.sessionKind(s)
	sid := store.Deref(s.SessionID)
	if sid == "" {
		return "", fmt.Errorf("agents: %s (session %d) has no session id", s.Role, s.ID)
	}
	switch kind {
	case KindClaude:
		return m.transcriptPath(s, sid)
	case KindCodex:
		return m.rolloutPath(s, sid)
	}
	return "", fmt.Errorf("agents: %s (session %d) is of kind %q, which keeps no transcript magnum reads", s.Role, s.ID, kind)
}

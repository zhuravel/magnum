package agents

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// The lines of a rollout as Codex 0.175 to 0.180 writes them. A typed turn
// is an item_completed event whose item is a UserMessage, after the
// response items the model gets (what Codex adds itself, then the text); a
// message of the agent's is an item_completed event whose item is an
// AgentMessage, before its response item. Neither a user_message nor an
// agent_message event is written.

// codexItem is an item_completed event of the turn turn-1 with item.
func codexItem(at time.Time, item map[string]any) map[string]any {
	return map[string]any{"timestamp": stamp(at), "type": "event_msg", "payload": map[string]any{"type": "item_completed",
		"thread_id": codexSID, "turn_id": "turn-1", "started_at_ms": at.UnixMilli(), "completed_at_ms": at.UnixMilli(), "item": item}}
}

// codexUserItem is the record of text typed into the session at at.
func codexUserItem(at time.Time, text string) map[string]any {
	return codexItem(at, map[string]any{"type": "UserMessage", "id": "item-user",
		"content": []any{map[string]any{"type": "text", "text": text, "text_elements": []any{}}}})
}

// codexAgentItem is the record of text the agent said at at.
func codexAgentItem(at time.Time, text string) map[string]any {
	return codexItem(at, map[string]any{"type": "AgentMessage", "id": "item-agent", "phase": "final_answer",
		"content": []any{map[string]any{"type": "Text", "text": text}}})
}

// codexResponse is the response item of a message of role with text.
func codexResponse(at time.Time, role, part, text string) map[string]any {
	return map[string]any{"timestamp": stamp(at), "type": "response_item", "payload": map[string]any{"type": "message", "role": role,
		"id": "msg-" + role, "content": []any{map[string]any{"type": part, "text": text}}}}
}

// codexTurn0180 is a whole turn of text typed at at that the agent answered
// with said ("" for a turn still at work) and ended a minute later.
func codexTurn0180(at time.Time, text, said string) []map[string]any {
	lines := []map[string]any{
		{"timestamp": stamp(at), "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": "turn-1"}},
		codexResponse(at, "developer", "input_text", "<permissions instructions>placeholder</permissions instructions>"),
		codexResponse(at, "user", "input_text", "<environment_context>\n  <cwd>/Users/x/Projects/talkable.review1</cwd>\n</environment_context>"),
		codexResponse(at, "user", "input_text", text),
		codexUserItem(at, text),
	}
	if said == "" {
		return lines
	}
	return append(lines,
		codexAgentItem(at.Add(30*time.Second), said),
		codexResponse(at.Add(30*time.Second), "assistant", "output_text", said),
		taskComplete(at.Add(time.Minute), "", ""))
}

// codexUserMessageOld is the record of text typed into the session at at as
// Codex wrote it before 0.175: a user_message event.
func codexUserMessageOld(at time.Time, text string) map[string]any {
	return map[string]any{"timestamp": stamp(at), "type": "event_msg", "payload": map[string]any{"type": "user_message", "message": text}}
}

// codexAgentMessageOld is what the agent said at at as Codex wrote it before
// 0.175: an agent_message event.
func codexAgentMessageOld(at time.Time, text string) map[string]any {
	return map[string]any{"timestamp": stamp(at), "type": "event_msg", "payload": map[string]any{"type": "agent_message", "message": text}}
}

// provenByRollout writes a record of text typed into a Codex session, then
// the lines turn gives for it into the session's rollout, has the records
// settled and returns the record and the rollout's path.
func provenByRollout(t *testing.T, text string, turn func(at time.Time) []map[string]any) (store.Delivery, string) {
	t.Helper()
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	s := e.liveSession(RoleJudge, KindCodex, codexSID)
	start := e.clock.Now().Add(-time.Hour)
	lines := []map[string]any{codexMeta(start)}
	codexRolloutOf(t, home, codexSID, start, lines...)
	path, err := e.m.rolloutPath(s, codexSID)
	if err != nil {
		t.Fatal(err)
	}
	d := e.record(s, text, path, "", true)
	codexRolloutOf(t, home, codexSID, start, append(lines, turn(e.clock.Now())...)...)
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	return e.deliveryOf(d.ID), path
}

// Since Codex 0.175 a rollout holds no user_message event, the one record
// magnum read a typed turn from: on herdr-core 2,098 of 2,111 records of a
// text typed into a Codex pane ended abandoned and none was proven, each
// holding its session's next text for 2 minutes. The turn is an
// item_completed event whose item is a UserMessage: it proves the record,
// and it is the rollout's one user turn (the context Codex adds as a
// response item of role user is none), with what the agent said before the
// next.
func TestARolloutInCodexs0180ShapeProvesATypedPrompt(t *testing.T) {
	const text = "Review the PR.\nPost the review."
	var at time.Time
	got, path := provenByRollout(t, text, func(now time.Time) []map[string]any {
		at = now
		return append(codexTurn0180(now, text, "The review is posted."), codexTurn0180(now.Add(2*time.Minute), "go on", "")...)
	})
	if got.State != store.DeliveryYes || proofOf(got) != store.ProofTranscript {
		t.Fatalf("record %s by %q, want yes by the transcript", got.State, proofOf(got))
	}
	turns, err := CodexUserTurns(path, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	want := []UserTurn{{At: at, Text: text}, {At: at.Add(2 * time.Minute), Text: "go on", Before: []string{"The review is posted."}}}
	same := func(a, b UserTurn) bool {
		return a.At.Equal(b.At.Truncate(time.Millisecond)) && a.Text == b.Text && a.Origin == b.Origin && slices.Equal(a.Before, b.Before)
	}
	if !slices.EqualFunc(turns, want, same) {
		t.Fatalf("turns = %+v\nwant   %+v", turns, want)
	}
}

// A rollout of a Codex before 0.175 records a typed turn as a user_message
// event: it proves a record as before.
func TestTheOldRolloutShapeStillProves(t *testing.T) {
	const text = "Review the PR.\nPost the review."
	got, path := provenByRollout(t, text, func(now time.Time) []map[string]any {
		return []map[string]any{codexUserMessageOld(now, text), codexAgentMessageOld(now.Add(30*time.Second), "The review is posted."),
			taskComplete(now.Add(time.Minute), "", ""), codexUserMessageOld(now.Add(2*time.Minute), "go on")}
	})
	if got.State != store.DeliveryYes || proofOf(got) != store.ProofTranscript {
		t.Fatalf("record %s by %q, want yes by the transcript", got.State, proofOf(got))
	}
	turns, err := CodexUserTurns(path, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[0].Text != text || turns[1].Text != "go on" || !slices.Equal(turns[1].Before, []string{"The review is posted."}) {
		t.Fatalf("turns = %+v, want the two typed turns, the second after what the agent said", turns)
	}
}

// A Codex that writes a turn in both shapes (the event and the item, either
// first) wrote one turn: it counts once, and so does what the agent said.
// The same text typed twice is two turns, in one shape or in both.
func TestATurnWrittenInBothShapesCountsOnce(t *testing.T) {
	at := t0
	path := filepath.Join(t.TempDir(), "r.jsonl")
	writeLines(t, path,
		codexUserItem(at, "find the cause"), codexUserMessageOld(at, "find the cause"),
		codexAgentMessageOld(at.Add(time.Second), "The cause is the refund job."), codexAgentItem(at.Add(time.Second), "The cause is the refund job."),
		taskComplete(at.Add(2*time.Second), "", ""),
		codexUserMessageOld(at.Add(time.Minute), "go on"), codexUserItem(at.Add(time.Minute), "go on"),
		codexUserMessageOld(at.Add(2*time.Minute), "go on"), codexUserItem(at.Add(2*time.Minute), "go on"),
		codexUserItem(at.Add(3*time.Minute), "thanks"), codexUserItem(at.Add(4*time.Minute), "thanks"),
	)
	turns, err := CodexUserTurns(path, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, turn := range turns {
		texts = append(texts, turn.Text)
	}
	if want := []string{"find the cause", "go on", "go on", "thanks", "thanks"}; !slices.Equal(texts, want) {
		t.Fatalf("turns = %q, want %q", texts, want)
	}
	if got, want := turns[1].Before, []string{"The cause is the refund job."}; !slices.Equal(got, want) {
		t.Fatalf("what the agent said before the second turn = %q, want %q", got, want)
	}
}

// rolloutShapes are a typed turn's record in each shape a rollout holds it
// in: Codex 0.175 to 0.180's item, and the user_message event before.
var rolloutShapes = map[string]func(at time.Time, text string) map[string]any{
	"0.180": codexUserItem,
	"old":   codexUserMessageOld,
}

// turnEndIn reads the ends of the turn of endPrompt from rollouts whose
// typed turns user writes: one that ended well after an earlier turn's
// limit, one that Codex refused, one still at work, and one a newer
// prompt's turn followed.
func turnEndIn(t *testing.T, user func(at time.Time, text string) map[string]any) {
	t.Helper()
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	const limit, limitInfo = "You've hit your usage limit.", "usage_limit_exceeded"
	for _, tc := range []struct {
		name      string
		lines     []any
		ok        bool
		err, info string
	}{
		{"an earlier turn's limit, the turn ended well", []any{user(at.Add(-time.Hour), "find the cause"),
			taskComplete(at.Add(-59*time.Minute), limit, limitInfo), user(at.Add(time.Second), endPrompt),
			taskComplete(at.Add(time.Minute), "", "")}, true, "", ""},
		{"the turn's limit", []any{user(at.Add(time.Second), endPrompt), taskComplete(at.Add(time.Minute), limit, limitInfo)},
			true, limit, limitInfo},
		{"the turn still works", []any{user(at.Add(time.Second), endPrompt)}, false, "", ""},
		{"a newer prompt's turn", []any{user(at.Add(time.Second), endPrompt), taskComplete(at.Add(time.Minute), "", ""),
			user(at.Add(2*time.Minute), "go on"), taskComplete(at.Add(3*time.Minute), limit, limitInfo)}, true, limit, limitInfo},
		{"a newer prompt's turn still at work", []any{user(at.Add(time.Second), endPrompt), taskComplete(at.Add(time.Minute), limit, limitInfo),
			user(at.Add(2*time.Minute), "go on")}, false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "r.jsonl")
			writeLines(t, path, tc.lines...)
			end, ok, err := codexTurnEnd(path, 0, at, PromptDigest(endPrompt))
			if err != nil || ok != tc.ok || (ok && (end.Message != tc.err || end.Info != tc.info)) {
				t.Fatalf("codexTurnEnd = %+v, %v, %v; want ok %v, error %q (%q)", end, ok, err, tc.ok, tc.err, tc.info)
			}
		})
	}
}

// The end of a Codex turn is read from the turn's typed text on, and since
// Codex 0.175 a rollout records that text as a UserMessage item: without it
// no turn was found, and a turn's limit, logout or overload was read from
// the screen alone.
func TestATurnsEndIsReadFromARolloutInCodexs0180Shape(t *testing.T) {
	turnEndIn(t, rolloutShapes["0.180"])
}

// A rollout of a Codex before 0.175 begins a turn with a user_message
// event: the turn's end is read from it as before.
func TestATurnsEndIsStillReadFromTheOldRolloutShape(t *testing.T) {
	turnEndIn(t, rolloutShapes["old"])
}

// firstPromptIn reads whether a rollout whose typed turn user writes shows
// that Codex took a first prompt: a turn typed at or after the look's
// start, never one from before it.
func firstPromptIn(t *testing.T, user func(at time.Time, text string) map[string]any) {
	t.Helper()
	at := t0
	path := filepath.Join(t.TempDir(), "r.jsonl")
	writeLines(t, path, codexMeta(at.Add(-time.Hour)), user(at.Add(-time.Minute), "an earlier turn"), taskComplete(at.Add(-30*time.Second), "", ""))
	if found, err := userMessageSince(path, at); err != nil || found {
		t.Fatalf("with a turn from before only: %v, %v; want none taken", found, err)
	}
	writeLines(t, path, codexMeta(at.Add(-time.Hour)), user(at.Add(-time.Minute), "an earlier turn"), taskComplete(at.Add(-30*time.Second), "", ""),
		user(at.Add(time.Second), "review"), codexAgentItem(at.Add(2*time.Second), "Reading the diff."))
	if found, err := userMessageSince(path, at); err != nil || !found {
		t.Fatalf("with the prompt's turn: %v, %v; want it taken", found, err)
	}
}

// A first prompt herdr did not see Codex take is taken when the rollout
// holds a typed turn since: since Codex 0.175 a UserMessage item.
func TestAFirstPromptCodexTookShowsInARolloutInIts0180Shape(t *testing.T) {
	firstPromptIn(t, rolloutShapes["0.180"])
}

// A rollout of a Codex before 0.175 shows a first prompt taken as a
// user_message event, as before.
func TestAFirstPromptCodexTookStillShowsInTheOldRolloutShape(t *testing.T) {
	firstPromptIn(t, rolloutShapes["old"])
}

// provesNothing writes a record of text typed into a Codex session, then the
// lines turn gives into the session's rollout, each stamped after the
// record, and fails when a read takes one of them for the text typed: the
// record's proof, a user turn, a first prompt Codex took, a turn's end.
func provesNothing(t *testing.T, text string, turn func(at time.Time) []map[string]any) {
	t.Helper()
	var at time.Time
	got, path := provenByRollout(t, text, func(now time.Time) []map[string]any {
		at = now
		return turn(now)
	})
	if got.State == store.DeliveryYes || proofOf(got) == store.ProofTranscript {
		t.Errorf("record %s by %q, want it left unproven", got.State, proofOf(got))
	}
	if turns, err := CodexUserTurns(path, time.Time{}); err != nil || len(turns) != 0 {
		t.Errorf("user turns = %+v, %v; want none", turns, err)
	}
	if found, err := userMessageSince(path, at.Add(-time.Minute)); err != nil || found {
		t.Errorf("a first prompt taken: %v, %v; want none", found, err)
	}
	if end, ok, err := codexTurnEnd(path, 0, at.Add(-time.Minute), PromptDigest(text)); err != nil || ok {
		t.Errorf("the turn's end = %+v, %v, %v; want no turn of the text found", end, ok, err)
	}
}

// Only an event (a line of type event_msg) records a text typed or said,
// whatever another line's payload calls itself. Rollouts of Codex 0.179 and
// 0.180 hold response items whose payload has the type agent_message (a
// message between agents: an author, a recipient and a content, no
// message), and a response item that held the prompt's text under a type
// the reader knows would prove a text nobody typed into the session.
func TestALineThatIsNoEventProvesNothing(t *testing.T) {
	const text = "Review the PR.\nPost the review."
	noEvent := func(at time.Time, payload map[string]any) map[string]any {
		return map[string]any{"timestamp": stamp(at), "type": "response_item", "payload": payload}
	}
	provesNothing(t, text, func(now time.Time) []map[string]any {
		return []map[string]any{
			noEvent(now, map[string]any{"type": "user_message", "message": text}),
			noEvent(now, codexUserItem(now, text)["payload"].(map[string]any)),
			taskComplete(now.Add(time.Minute), "", ""),
		}
	})

	// Nor is such a line what the agent said before the next turn.
	path := filepath.Join(t.TempDir(), "r.jsonl")
	writeLines(t, path,
		noEvent(t0, map[string]any{"type": "agent_message", "id": "msg-1", "author": "agent-a", "recipient": "agent-b",
			"message": "Between two agents.", "content": []any{map[string]any{"type": "input_text", "text": "Between two agents."}}}),
		noEvent(t0, codexAgentItem(t0, "Between two agents.")["payload"].(map[string]any)),
		codexUserItem(t0.Add(time.Minute), "go on"))
	turns, err := CodexUserTurns(path, time.Time{})
	if err != nil || len(turns) != 1 || turns[0].Text != "go on" || len(turns[0].Before) != 0 {
		t.Fatalf("turns = %+v, %v; want the one typed turn, with nothing the agent said before it", turns, err)
	}
}

// The prompt's exact text as a response item of role user is no typed turn,
// which is why the reader leaves the response items alone: a helper's
// rollout, forked from its parent's, holds the parent's prompt that way
// with a stamp of its own, as every rollout holds what Codex adds itself.
// Only a completed UserMessage item (or the older event) says the text was
// typed into this session: neither an item that only started, nor an item
// of another type that holds the text, nor a message between agents does.
func TestAPromptsTextAsAResponseItemAloneProvesNothing(t *testing.T) {
	const text = "Review the PR.\nPost the review."
	event := func(at time.Time, typ string, item map[string]any) map[string]any {
		return map[string]any{"timestamp": stamp(at), "type": "event_msg", "payload": map[string]any{"type": typ,
			"thread_id": codexSID, "turn_id": "turn-1", "item": item}}
	}
	parts := func(part string) []any { return []any{map[string]any{"type": part, "text": text}} }
	provesNothing(t, text, func(now time.Time) []map[string]any {
		return []map[string]any{
			{"timestamp": stamp(now), "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": "turn-1"}},
			codexResponse(now, "user", "input_text", text),
			{"timestamp": stamp(now), "type": "response_item", "payload": map[string]any{"type": "agent_message", "id": "msg-1",
				"author": "agent-a", "recipient": "agent-b", "content": parts("input_text")}},
			event(now, "item_started", map[string]any{"type": "UserMessage", "id": "item-user", "content": parts("text")}),
			event(now, "item_completed", map[string]any{"type": "CommandExecution", "id": "item-command", "command": "echo UserMessage",
				"content": parts("text")}),
			codexAgentItem(now.Add(30*time.Second), "The helper is done."),
			taskComplete(now.Add(time.Minute), "", ""),
		}
	})
}

// Package agentstest writes Codex rollouts for the tests of the packages
// that drive an agents.Manager: a conversation whose turn Codex refused
// (agents.CodexCyberPolicy), in a Codex home of the test's own, which the
// gate of the manager reads before a Codex session of the work starts or
// gets a text.
package agentstest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
)

// RefusalWords are the words of the refusal RefusedRollout writes.
const RefusalWords = "This content was flagged for possible cybersecurity risk."

// prompt is the text typed into the conversation RefusedRollout writes.
const prompt = "review"

// RefusedRollout writes, under Codex home home, the rollout of conversation
// sid started at at, as Codex 0.175 to 0.180 writes one: its day folder,
// its file name, a typed turn (the response item the model gets, then the
// item_completed event whose item is a UserMessage; no user_message event,
// which an older Codex wrote) and the turn's end with Codex's cybersecurity
// refusal.
func RefusedRollout(tb testing.TB, home, sid string, at time.Time) {
	tb.Helper()
	dir := filepath.Join(home, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		tb.Fatal(err)
	}
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
	lines := []map[string]any{
		{"timestamp": stamp(at.Add(time.Second)), "type": "response_item", "payload": map[string]any{"type": "message", "role": "user",
			"content": []any{map[string]any{"type": "input_text", "text": prompt}}}},
		{"timestamp": stamp(at.Add(time.Second)), "type": "event_msg", "payload": map[string]any{"type": "item_completed", "thread_id": sid,
			"turn_id": "t1", "item": map[string]any{"type": "UserMessage", "id": "item-1",
				"content": []any{map[string]any{"type": "text", "text": prompt, "text_elements": []any{}}}}}},
		{"timestamp": stamp(at.Add(time.Minute)), "type": "event_msg", "payload": map[string]any{"type": "task_complete", "turn_id": "t1",
			"last_agent_message": nil, "error": map[string]any{"message": RefusalWords, "codex_error_info": agents.CodexCyberPolicy}}},
	}
	var b strings.Builder
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			tb.Fatal(err)
		}
		b.Write(append(raw, '\n'))
	}
	name := "rollout-" + at.Format("2006-01-02T15-04-05") + "-" + sid + ".jsonl"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o600); err != nil {
		tb.Fatal(err)
	}
}

package agentstest

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
)

// The fixture wrote a user_message event while Codex 0.175 to 0.180 wrote
// none, so every test that read a typed turn passed on a rollout no Codex
// in use writes. RefusedRollout writes the turn as those versions do, a
// UserMessage item and no user_message event, and the reader of a rollout's
// user turns finds the one typed text in it: the response item of the same
// text is no second turn.
func TestRefusedRolloutWritesATypedTurnAsCodex0180Does(t *testing.T) {
	home := t.TempDir()
	const sid = "01a0fbf8-0c6b-7841-aee0-c7e77d668b42"
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	RefusedRollout(t, home, sid, at)
	paths, err := filepath.Glob(filepath.Join(home, "sessions", "2026", "12", "24", "rollout-*-"+sid+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("rollouts %q, %v; want one", paths, err)
	}
	raw, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"user_message"`)) {
		t.Fatalf("the rollout holds a user_message event, which Codex 0.175 to 0.180 does not write:\n%s", raw)
	}
	turns, err := agents.CodexUserTurns(paths[0], time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].Text != prompt || !turns[0].At.Equal(at.Add(time.Second)) {
		t.Fatalf("user turns = %+v, want the one turn of %q typed a second after the start", turns, prompt)
	}
}

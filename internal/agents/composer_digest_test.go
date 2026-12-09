package agents

import (
	"errors"
	"strings"
	"testing"
)

// A quit's look that finds text in Claude's composer says so with a digest
// of the composer's lines alone (QuitLookError.Digest): the same text
// shows the same digest whatever the status lines under the composer say,
// a change of the text shows another, and a screen with no composer to read
// shows none. The refusal stays ErrBusy, in the words it always had.
func TestTheComposersDigestTellsTextLeftThereFromTextTyped(t *testing.T) {
	screen := rawComposerScreen(t)
	typed := strings.Replace(screen, "\n❯ \n", "\n❯ fix the flaky spec\n", 1)
	more := strings.Replace(screen, "\n❯ \n", "\n❯ fix the flaky spec and\n", 1)
	if typed == screen {
		t.Fatal("the fixture's composer line is not where the test types")
	}
	if d := composerDigest(typed); d == "" || d == composerDigest(more) || d == composerDigest(screen) {
		t.Fatalf("digests %q, %q, %q; want three of their own", d, composerDigest(more), composerDigest(screen))
	}
	lines := strings.Split(strings.TrimRight(typed, "\n"), "\n")
	lines[len(lines)-1] += " 12s"
	if composerDigest(strings.Join(lines, "\n")) != composerDigest(typed) {
		t.Fatal("a status line under the composer moved the composer's digest")
	}
	if composerDigest("Working… (esc to interrupt)") != "" {
		t.Fatal("a screen with no composer has a digest")
	}
	err := error(&QuitLookError{SessionID: 7, Cause: LookComposer, What: "claude-review's composer is not bare", When: "before its ctrl+c, no key sent", Digest: composerDigest(typed)})
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "composer is not bare before its ctrl+c, no key sent: agent busy") {
		t.Fatalf("refusal %q, want ErrBusy in its old words", err)
	}
}

package rexterm

import (
	"strings"
	"testing"
)

// A value inside a longer one is redacted after it, so no part of the
// longer value shows; a value under 4 bytes is left, since it would blank
// Rex's own words.
func TestRedactHidesAValueInsideALongerOneWhole(t *testing.T) {
	e := &Error{Op: "do", Msg: "refused alice-review-bot and alice, at the env"}
	_ = redact(e, "alice", "alice-review-bot", "env")
	if strings.Contains(e.Msg, "alice") || strings.Contains(e.Msg, "review-bot") || !strings.Contains(e.Msg, "the env") {
		t.Fatalf("redacted message = %q", e.Msg)
	}
}

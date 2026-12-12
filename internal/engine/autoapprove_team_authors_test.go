package engine

import (
	"strings"
	"testing"
)

// teamReason is why auto-approval refuses a PR whose author gets the strict
// review: outside the team_authors that applies (the card's and the JSON's
// words, never GitHub's).
const teamReason = "the author is not in team_authors"

// A clean review of a PR whose author is outside the watch's team_authors
// (the strict review) posts no approval as the operator: the refusal is
// recorded for the card with its own words, and nothing on GitHub names the
// list. A team author's PR on the same watch is approved as before.
func TestAStrictAuthorsPRIsNeverAutoApproved(t *testing.T) {
	h, _ := newAutoHarness(t, func(h *harness) {
		h.cfg.Watches[0].AutoApprove = []string{"*"}
		h.cfg.Watches[0].TeamAuthors = []string{"bob-rev"}
	})
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"}, prSpec{n: 3, head: "c1", author: "Bob-Rev"})
	h.tick()
	h.reviewTo(2, "b1")
	h.reviewTo(3, "c1")
	h.flush()
	h.flush()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@c1:") {
		t.Fatalf("posted = %q, want bob-rev's PR approved and alice's not", got)
	}
	if got := h.autoRefused(2); got != teamReason {
		t.Fatalf("alice's PR held back for %q, want %q", got, teamReason)
	}
	if got := h.autoRefused(3); got != "" {
		t.Fatalf("bob-rev's PR held back for %q", got)
	}
	for _, c := range h.created() {
		if strings.Contains(c, "team_authors") {
			t.Fatalf("a review on GitHub names the list: %q", c)
		}
	}
}

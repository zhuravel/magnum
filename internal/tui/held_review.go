package tui

// The strict review magnum holds for you (the engine's held_review.go), as
// the board shows it: its wait on you ("review held: split"), P's question
// that posts it, bound to its head, and T's that has its judge edit it.

import "github.com/zhuravel/magnum/internal/textx"

// HeldReviewWait is the short wait of a PR whose strict review magnum
// holds for you with scope (ReviewNeeds): "review held: split", the
// engine's HeldReviewWords.
func HeldReviewWait(scope string) string { return "review held: " + scope }

// heldPostQuestion is P's question on label's held review of scope at head.
func heldPostQuestion(label, scope, head string) string {
	return "Post the " + HeldReviewWait(scope) + " of " + label + " at " + textx.ShortSHA(head) +
		" as magnum's identity for the PR? A push since refuses it"
}

// heldEditQuestion is T's question on label's held review of scope.
func heldEditQuestion(label, scope string) string {
	return "Edit the " + HeldReviewWait(scope) + " of " + label + " with its judge? Its pane opens; the judge rewrites the review and posts nothing (P posts it)"
}

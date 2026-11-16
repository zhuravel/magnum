package factory

// Your move on an open PR that needs you follows the reason magnum's look,
// or the factory's, gave, in one place (reasonMove), for your own PRs and
// for a published task's: a fixed "b or f" sent you to the fixer for a
// check that never ran, and to a pair of keys when one step was the
// answer. The reason is read from the registries alone: the fresh verdict
// that needs you (the typed reason of each of its needs,
// fixwork.OpenNeed.Reason, never its words), the attention and the fixer's
// report, the stalemate. f is offered only where the fixer has work, open
// findings it can take: it reads no CI, so a check that did not run or that
// failed is no move for it, nor is a stalemate or a reason nothing here
// knows (then the PR's page is the move). A failed required check is c's,
// magnum's CI fix, unless its reason says the CI fix may not take it
// (fixwork.ReasonCIYours). A need with no reason (a verdict a build before
// the typed reasons wrote) gives the PR's page, never a wrong key.

import (
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// moveWords is your move on a PR that needs you: the step in words and its
// short form, which fits the YOUR MOVE column of a narrow screen.
type moveWords struct{ long, short string }

// The moves, by reason. The keys are those of the PR's card and of home's
// row (b the PR's page, c magnum's CI fix, e the fixer's report, f magnum's
// fixer, r magnum's review, P the push of a merge magnum holds for your y,
// which the card's hint bar offers).
var (
	moveRerunCI  = moveWords{"b: re-run CI on GitHub, or push", "b re-run CI"}
	moveFailedCI = moveWords{"b opens its CI", "b CI"}
	moveCIFix    = moveWords{"c fixes its CI, b opens it", "c CI fix"}
	moveThreads  = moveWords{"b opens the threads", "b threads"}
	moveReport   = moveWords{"e opens the report, b the PR", "e report · b PR"}
	moveFixes    = moveWords{"f fixes, b opens it", "f fix · b PR"}
	moveReview   = moveWords{"r reviews it", "r review"}
	moveOpen     = moveWords{"b opens it", "b PR"}
	moveHeld     = moveWords{"P pushes it, e the diff", "P push · e diff"}
)

// What a need of a verdict that needs you asks, as one move: a class of
// OpenNeed.Reason (reasonClass).
const (
	needMixed     = "mixed" // needs of more than one class: no single step
	needOther     = "other" // a reason with no step of its own, or none (the PR's page is the move)
	needCIMissing = "ci_missing"
	needCIFailed  = "ci_failed" // a failed required check the CI fix may not take
	needCIFix     = "ci_fix"    // a failed required check c, the CI fix, may take
	needThreads   = "threads"
	needReview    = "review"
	needFix       = "fix"
)

// reasonMove is your move on open PR st that needs you, by why it does:
// a required check that did not run (re-run it on GitHub, or push), one
// that failed (c, the CI fix; b opens its CI where its reason says the CI
// fix may not take it), magnum stopped arguing in threads (the threads are
// yours), the fixer left you items (e opens its report), magnum's review
// late or missing (r reviews it), open findings the fixer can take (f), the
// day's loops used up with a CI fix as the work (c), else the PR's page. An
// attention keeps its own words and takes the fixer's report when it has one.
func reasonMove(st PRState) moveWords {
	class := needClass(st)
	attention := st.State == store.PRNeedsAttention
	switch {
	case class == needCIMissing:
		return moveRerunCI
	case class == needCIFailed:
		return moveFailedCI
	case class == needCIFix:
		return moveCIFix
	case attention && st.HeldMerge != "": // the merge magnum holds for your y: P pushes it
		return moveHeld
	case attention && st.FixReport != "":
		return moveReport
	case attention:
		return moveOpen
	case class == needThreads, class == "" && st.Stalemate:
		return moveThreads
	case class == needReview:
		return moveReview
	case class == needFix:
		return moveFixes
	}
	return moveOpen
}

// reasonWait is w, a wait on you that gives no move of its own, with the
// move of its reason (reasonMove): a verdict that needs you, an attention
// or a stalemate. A wait with a move (a merge, an answer) keeps it.
func reasonWait(st PRState, w prWait) prWait {
	if w.move == "" {
		m := reasonMove(st)
		w.move, w.moveShort = m.long, m.short
	}
	return w
}

// needClass is what the needs of st's fresh verdict that needs you ask:
// "" for none (no verdict, a stale one, one that needs nothing of you, or
// without needs), a class when they all ask the same step, else needMixed.
func needClass(st PRState) string {
	if !st.HasOpen || st.Stale || st.Open.Verdict != engine.OpenNeedsYou {
		return ""
	}
	class := ""
	for _, n := range st.Open.Needs {
		c := reasonClass(n.Reason)
		if class != "" && c != class {
			return needMixed
		}
		class = c
	}
	return class
}

// reasonClass is the class of a need of reason: what step it asks of you.
// A remark, a conflict, a start the fix job refused and a need with no
// reason have no step of their own (needOther: the PR's page).
func reasonClass(reason fixwork.NeedReason) string {
	switch reason {
	case fixwork.ReasonCIMissing:
		return needCIMissing
	case fixwork.ReasonCIYours:
		return needCIFailed
	case fixwork.ReasonCIFix, fixwork.ReasonLoopsUsedCI: // the day's loops used up with a CI fix as the work: c starts it
		return needCIFix
	case fixwork.ReasonThread, fixwork.ReasonReply:
		return needThreads
	case fixwork.ReasonNoReview, fixwork.ReasonMagnumLate:
		return needReview
	case fixwork.ReasonFindings, fixwork.ReasonLoopsUsed:
		return needFix
	}
	return needOther
}

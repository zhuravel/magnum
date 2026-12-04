package factory

// Every row on home carries the class of its wait (waits.Class) and its
// why lines (waits.WhyLines), which the why panel under the list draws for
// the row under the cursor: whom it waits on since when with its cause,
// why magnum did not do it (or what the one who acts does now), and what
// follows the move. A PR's wait names its class where the screen decides
// it (prWait.class); a task's class comes from its state and its wait
// (taskClass), and for a task the factory moved to you, from the cause it
// recorded then (the span's reason, Engine.toOperator's because), which is
// also its why's first cause.

import (
	"cmp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// whyOf sets row's class c and its why lines at now: cause is what the
// first says, "" for its first blocker's What; who is that blocker's, and
// since when it waits its onset, else its Since.
func whyOf(row *tui.FactoryRow, c waits.Class, cause string, now time.Time) {
	var who, what string
	if len(row.WaitsOn) > 0 {
		who, what = row.WaitsOn[0].Who, row.WaitsOn[0].What
	}
	row.Class = string(c)
	row.Why = waits.WhyLines(c, waits.WhyFacts{Who: who, Cause: cmp.Or(cause, what), Since: row.Waited(), Began: row.BeganWhat,
		Move: row.Move}, now)
}

// taskWhy sets task v's row's class and why lines (whyOf): its PR's wait's
// for a published task whose PR magnum read; else the task's own
// (taskClass), whose cause is, for a task on you, the cause the factory
// recorded when it moved it to you (onYouReason) when the row's first
// blocker is that wait.
func (s *screen) taskWhy(v *taskView, row *tui.FactoryRow) {
	if v.pr != nil {
		whyOf(row, v.pr.class, v.pr.cause, s.now)
		return
	}
	cause := ""
	if waitsOnYou(v.t) && v.prov == 0 {
		cause = onYouReason(v.spans)
	}
	whyOf(row, s.taskClass(v), cause, s.now)
}

// onYouReason is why the factory last moved a task with spans to you: the
// reason of the newest of its spans on you, within the run of them that
// ends the list; "" when none of them recorded one.
func onYouReason(spans []registry.Span) string {
	for i := len(spans) - 1; i >= 0 && spans[i].OnYou; i-- {
		if spans[i].Reason != "" {
			return spans[i].Reason
		}
	}
	return ""
}

// taskClass is the class of task v's own wait (a published task's PR has
// its own, prWait.class): done; published, its PR closed past its grace on
// you, else magnum's review of it to come; its questions on you (or coding
// going on one of them); its ready card; another cause on you (operatorClass
// of the span's reason); the factory's own work; else by whom it waits on
// (waitClass), a hold that stops its every stage, an agent at work, the
// factory's own step.
func (s *screen) taskClass(v *taskView) waits.Class {
	t := v.t
	switch {
	case t.State == registry.TaskDone:
		return waits.ClassDone
	case t.State == registry.TaskPublished && waitsOnYou(t):
		return waits.ClassClosed
	case t.State == registry.TaskPublished:
		return waits.ClassReviewNext
	case v.prov > 0 || s.onQuestions(v):
		return waits.ClassQuestions
	case waitsOnYou(t) && v.card != nil:
		return waits.ClassReadyCard
	case waitsOnYou(t):
		return operatorClass(onYouReason(v.spans))
	case v.own != nil:
		return waits.ClassTaskWorks
	case t.WaitsWho != "":
		return waitClass(t)
	}
	if _, held := StoppingHold(s.holds, t); held {
		if _, works := s.agentBlocker(v, true); !works {
			return waits.ClassFactoryHeld
		}
	}
	if t.State == registry.TaskQueued {
		return waits.ClassQueued
	}
	return waits.ClassTaskWorks
}

// waitHeavy is a task's wait for the heavy slot, which another task's
// heavy stage holds (holds.go).
const waitHeavy = "heavy"

// waitClass is the class of task t's wait on someone else than you, by who:
// a copy, an agent CLI's limit or login, a hold of the factory (and the
// heavy slot, a drain, a reboot, a Codex flag), the issue's tracker before
// the task starts, a person asked in the issue (a waiting task's other
// wait), else the task's own work.
func waitClass(t registry.Task) waits.Class {
	switch who := t.WaitsWho; {
	case who == waitCopy:
		return waits.ClassQueued
	case who == waitUsage || who == waitLogin || who == waitOverload:
		return waits.ClassAgentLimit
	case heldWait(who) || who == HoldDrain || who == HoldReboot || who == waitHeavy || who == waitCodexFlag:
		return waits.ClassFactoryHeld
	case waitsForTracker(who):
		return waits.ClassTrackerWait
	case t.State == registry.TaskWaiting:
		return waits.ClassAskedInJira
	}
	return waits.ClassTaskWorks
}

// operatorClass is the class of a task the factory moved to you for reason
// (toOperator's because): one class per cause it names, a cause of a later
// build's its own.
func operatorClass(reason string) waits.Class {
	switch {
	case reason == "questions wait for your answers":
		return waits.ClassQuestions
	case reason == "the ready card":
		return waits.ClassReadyCard
	case reason == "an agent needs you":
		return waits.ClassAgentPrompt
	case reason == "a stage that keeps failing":
		return waits.ClassStageFailed
	case reason == "GitHub does not answer":
		return waits.ClassGitHubDown
	case strings.HasSuffix(reason, " left changes for you"), strings.HasSuffix(reason, " left changes the factory did not make"):
		return waits.ClassLeftChanges
	case strings.HasSuffix(reason, " is off"), strings.HasSuffix(reason, " refused the key"), strings.HasSuffix(reason, " did not answer"),
		reason == "its tracker is read no more":
		return waits.ClassTracker
	case reason == "no login for the branch":
		return waits.ClassNoLogin
	case reason == "its key has a task":
		return waits.ClassKeyTaken
	case reason == "a claim's switch was refused":
		return waits.ClassClaimRefused
	case strings.HasPrefix(reason, "QA "), strings.HasPrefix(reason, "QA's "), strings.Contains(reason, "QA's defects"):
		return waits.ClassQA
	case strings.Contains(reason, "local review"), strings.HasPrefix(reason, "second_judge"):
		return waits.ClassReviewStop
	case strings.Contains(reason, "prompt"):
		return waits.ClassUnknown
	case reason == "panic":
		return waits.ClassFailedTwice
	}
	return waits.ClassTaskYours
}

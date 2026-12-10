package factory

// Every row on home carries the class of its wait (waits.Class) and its
// why lines (waits.WhyLines), which the why panel under the list draws for
// the row under the cursor: whom it waits on since when with its cause,
// why magnum did not do it (or what the one who acts does now), and what
// follows the move. A PR's wait names its class where the screen decides
// it (prWait.class); a task's class comes from its state and its wait
// (taskClass), and for a task the factory moved to you, from the because
// it recorded then (the span's reason, read back exactly: onYouClass).
// The first line says the help line's words, which the panel takes the
// place of: a stage's error and its fix, a task's first question, a PR's
// long wait, every item the fixer left.

import (
	"cmp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// whyOf sets row's class c and its why lines at now, once its help line is
// set: cause is what the first says, "" for the help line's words
// (whyCause), and since when it waits its onset, else its Since.
func whyOf(row *tui.FactoryRow, c waits.Class, cause string, now time.Time) {
	who, words := whyCause(row, waits.Info(c).Actor)
	row.Class = string(c)
	row.Why = waits.WhyLines(c, waits.WhyFacts{Who: who, Cause: cmp.Or(cause, words), Since: row.Waited(), Began: row.BeganWhat,
		Move: row.Move}, now)
}

// whyCause is whom row, whose class's actor is actor, waits on and its help
// line's words, as the why's first line says them. A blocker that names a
// person or a plain actor (you, magnum, CI, a reviewer or the person you
// asked) is named, and the help line says the rest after its "who: "; the
// reviewers as a whole are the actor's words ("the reviewers"); a column
// word (agent, copy, usage, a hold) gives way to the actor's words ("the
// factory") and stays in the help line, which is said whole ("copy: starts
// after PR-12388"). With no help line, the blocker's long form or words.
func whyCause(row *tui.FactoryRow, actor waits.Actor) (who, cause string) {
	if len(row.WaitsOn) == 0 {
		return "", row.Help
	}
	b := row.WaitsOn[0]
	words := cmp.Or(b.Long, b.What)
	person := b.Who == waitsYou || b.Who == "magnum" || b.Who == waitCI ||
		(actor == waits.ActorReviewers || actor == waits.ActorAuthor) && b.Who != waitReviewers
	switch {
	case b.Who == "":
		return "", cmp.Or(row.Help, words)
	case !person && b.Who != waitReviewers:
		return "", cmp.Or(row.Help, blockerWords(b, words))
	}
	if person {
		who = b.Who
	}
	if rest, ok := strings.CutPrefix(row.Help, b.Who+": "); ok {
		return who, rest
	}
	return who, cmp.Or(row.Help, words)
}

// taskWhy sets task v's row's class and why lines (whyOf): its PR's wait's
// for a published task whose PR magnum read (with the mute of a muted PR
// whose merge is yours: mutedWhy); else the task's own (taskClass), whose
// words are its help line's.
func (s *screen) taskWhy(v *taskView, row *tui.FactoryRow) {
	if v.pr != nil {
		whyOf(row, v.pr.class, v.pr.cause, s.now)
		mutedWhy(row, *v.pr)
		return
	}
	whyOf(row, s.taskClass(v), "", s.now)
}

// onYouClass is the class of the wait on you of a task with spans: the
// class of the because that last moved it to you (OnYouReason), and the
// generic class for a run with no declared words (operatorClass).
func onYouClass(spans []registry.Span) waits.Class {
	return operatorClass(OnYouReason(spans))
}

// OnYouReason is the words of the because that last moved a task with
// spans to you: the newest of its spans on you whose reason a because
// declares, within the run of them that ends the list. A span of the run
// with other words (a stay that marks Codex never, a wait a hold set) does
// not change it; a run with no declared words, or a task that does not wait
// on you, has none (""). `magnum factory retry --same-reason` retries the
// tasks of a repository that wait on you for the same words.
func OnYouReason(spans []registry.Span) string {
	for i := len(spans) - 1; i >= 0 && spans[i].OnYou; i-- {
		if _, ok := classOfWords[spans[i].Reason]; ok {
			return spans[i].Reason
		}
	}
	return ""
}

// taskClass is the class of task v's own wait (a published task's PR has
// its own, prWait.class): done; published, its PR closed past its grace on
// you, else magnum's review of it to come; its questions on you (or coding
// going on one of them); its ready card; another cause on you (onYouClass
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
		return onYouClass(v.spans)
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

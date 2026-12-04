package factory

// Why the factory moves a task to you is a because: its words, which the
// task's span keeps as its reason (registry.Span.Reason, read by the screen
// alone), and the class of the wait they name (waits.Class), whose words
// the why panel says. Every because is declared here, once, and every
// move to you passes one of them: Engine.toOperator, the local review's
// stops (stopForYou, stopWith, raiseStop, moveForStop, stopOnFindings),
// QA's fix loop's (qaFixStopForYou), an agents stage's needsYou, an end
// problem of yours (operatorProblem), and the moves to you that set the
// wait themselves (toYou). A go/ast test (because_test.go) fails a move
// that passes anything else, and the screen reads the class back from the
// words by an exact lookup (operatorClass, onYouClass): no text is
// matched. A span whose words this build does not declare (an older
// build's, or none) reads as the generic class, whose words claim nothing
// it cannot know.

import (
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/waits"
)

// because is why the factory moved a task to you: the class of the wait,
// and the words the task's span keeps.
type because struct {
	class waits.Class
	words string
}

// The becauses: questions and the ready card.
var (
	becauseQuestions = because{waits.ClassQuestions, "questions wait for your answers"}
	becauseReadyCard = because{waits.ClassReadyCard, "the ready card"}
)

// The becauses of an agents stage: an agent's dialog the factory does not
// answer, an agent whose recoveries ran out, an agent's file not valid
// after its nudge or questions the factory cannot read, the writer's merge
// of the base that did not take, Codex sessions the factory could not quit
// (after the stage failures' tries, or with you in a pane past
// human_cooldown), a prompt whose delivery is unknown, a prompt you let go
// whose turn's file or commit is not there yet (the factory does not watch
// that turn), and a stop the factory knows no safe next step for.
var (
	becauseAgentDialog     = because{waits.ClassAgentDialog, "an agent shows a dialog the factory does not answer"}
	becauseAgentStuck      = because{waits.ClassAgentStuck, "an agent is stuck"}
	becauseAgentFile       = because{waits.ClassAgentFile, "an agent's file is not valid after its nudge"}
	becauseQuestionsUnread = because{waits.ClassAgentFile, "the factory cannot read an agent's questions"}
	becauseMergeUndone     = because{waits.ClassBaseMerge, "the writer did not merge the base"}
	becauseCodexQuit       = because{waits.ClassStageFailed, "the factory could not quit the task's Codex sessions"}
	becauseCodexInPane     = because{waits.ClassTaskYours, "the Codex sessions' quit waits past human_cooldown"}
	becauseDelivery        = because{waits.ClassUnknown, "a prompt's delivery is unknown"}
	becauseLetGo           = because{waits.ClassLetGo, "a prompt you let go is not watched"}
	becauseStageStopped    = because{waits.ClassTaskYours, "an agents stage stopped"}
)

// The becauses of the factory's steps: a stage, the publish or the checks
// that kept failing, a check's failure that is yours (the factory knows no
// safe next step for it), GitHub that did not answer, changes left in the copy
// (by a check, a base run, a round, or kept for you), a copy not as the
// stage needs it or a file of yours in the way, a config or a machine that
// lacks what the step needs (a review watch, a stage, a judge, a role's
// run, an identity, macOS's access to the copy's volume, a check's key or
// command), a branch or a card that changed after your push, a PR on
// GitHub that is not the one you approved, a step before the stage that
// did not pass, the base the writer could not merge, a stacked task whose
// lower task is not pushed or lacks a commit of the base its branch holds,
// and that base check when it cannot be made.
var (
	becauseStageFailing   = because{waits.ClassStageFailed, "a stage that keeps failing"}
	becausePublishFailing = because{waits.ClassStageFailed, "the publish keeps failing"}
	becauseChecksFailing  = because{waits.ClassChecksFailed, "the factory's checks keep failing to run"}
	becauseCheckYours     = because{waits.ClassTaskYours, "a check's failure is yours"}
	becauseGitHubDown     = because{waits.ClassGitHubDown, "GitHub does not answer"}
	becauseCheckLeft      = because{waits.ClassLeftChanges, "a check left changes for you"}
	becauseBaseRunLeft    = because{waits.ClassLeftChanges, "a base run left changes the factory did not make"}
	becauseKept           = because{waits.ClassLeftChanges, "changes a check left stay in the copy"}
	becauseRoundLeft      = because{waits.ClassLeftChanges, "a round of the local review left changes"}
	becauseCopyState      = because{waits.ClassCopyState, "the copy is not as the stage needs it"}
	becauseFileInWay      = because{waits.ClassCopyState, "a file of yours is in the way of the branch"}
	becauseSetup          = because{waits.ClassSetup, "the config lacks what the step needs"}
	becauseNoIdentity     = because{waits.ClassSetup, "no gh identity to open the PR as"}
	becauseVolumeDenied   = because{waits.ClassSetup, "macOS denies the factory the copy's volume"}
	becauseCheckConfig    = because{waits.ClassSetup, "a check's key or command cannot run"}
	becauseBranchMoved    = because{waits.ClassBranchMoved, "the branch or the card changed after your push"}
	becausePRDiffers      = because{waits.ClassPRDiffers, "the PR is not the one you approved"}
	becauseNotReady       = because{waits.ClassStepMissing, "a step before the stage did not pass"}
	becauseBaseConflict   = because{waits.ClassBaseMerge, "the writer could not merge the base"}
	becauseStackOrder     = because{waits.ClassStackOrder, "the task below is not pushed or lacks a base commit"}
	becauseStackUnchecked = because{waits.ClassTaskYours, "the stack's base check cannot be made"}
)

// The becauses of the intake and of the factory's own guards: the issue's
// tracker (off, refused the key, did not answer for 6 hours, read no
// more), no login for the branch, a key that already has a task, a claim's
// switch refused, a data file the factory could not write, its own code
// that panicked twice on the task, and a published task's PR closed
// without a merge.
var (
	becauseTrackerOff     = because{waits.ClassTracker, "the issue's tracker is off"}
	becauseTrackerRefused = because{waits.ClassTracker, "the issue's tracker refused the key"}
	becauseTrackerSilent  = because{waits.ClassTracker, "the issue's tracker did not answer"}
	becauseTrackerGone    = because{waits.ClassTracker, "its tracker is read no more"}
	becauseNoLogin        = because{waits.ClassNoLogin, "no login for the branch"}
	becauseKeyTaken       = because{waits.ClassKeyTaken, "its key has a task"}
	becauseClaimRefused   = because{waits.ClassClaimRefused, "a claim's switch was refused"}
	becauseDataFile       = because{waits.ClassTaskYours, "a data file failed"}
	becausePanic          = because{waits.ClassFailedTwice, "the factory's code panicked twice"}
	becausePRClosed       = because{waits.ClassClosed, "its PR closed without a merge"}
)

// The becauses of QA: it could not judge the change or run, it stopped for
// you (told after a restart), and its fix loop's stops: the writer declined
// its defects, they outlasted the writer's fix turns, or the stop told
// after a restart.
var (
	becauseQAUnjudged   = because{waits.ClassQA, "QA could not judge the change"}
	becauseQAUnrun      = because{waits.ClassQA, "QA could not run"}
	becauseQAStopped    = because{waits.ClassQA, "QA stopped for you"}
	becauseQADeclined   = because{waits.ClassQADefects, "the writer declined QA's defects"}
	becauseQAOutlasted  = because{waits.ClassQADefects, "QA's defects outlasted the writer's fix turns"}
	becauseQAFixStopped = because{waits.ClassQADefects, "QA's fix loop stopped for you"}
)

// The becauses of the local review: its failures (it cannot run, did not
// finish, went without a reviewer twice) and its stops (its cap, its round
// limit, your end, a stop told after a restart, your accept that left the
// stop unsafe).
var (
	becauseReviewCannotRun  = because{waits.ClassReviewFailed, "the local review cannot run"}
	becauseReviewUnfinished = because{waits.ClassReviewFailed, "the local review did not finish"}
	becauseReviewNoReport   = because{waits.ClassReviewFailed, "the local review went without a reviewer twice"}
	becauseReviewCap        = because{waits.ClassReviewStop, "the local review's cap"}
	becauseRoundLimit       = because{waits.ClassReviewStop, "the local review's round limit"}
	becauseYouEnded         = because{waits.ClassReviewStop, "you ended the local review"}
	becauseReviewStopped    = because{waits.ClassReviewStop, "the local review stopped for you"}
	becauseStopUnsafe       = because{waits.ClassReviewStop, "your accept left the local review's stop unsafe"}
)

// becauses are every declared because, which the exact lookup reads
// (operatorClass) and the tests hold to the declarations.
var becauses = []because{
	becauseQuestions, becauseReadyCard,
	becauseAgentDialog, becauseAgentStuck, becauseAgentFile, becauseQuestionsUnread, becauseMergeUndone, becauseCodexQuit,
	becauseCodexInPane, becauseDelivery, becauseLetGo, becauseStageStopped,
	becauseStageFailing, becausePublishFailing, becauseChecksFailing, becauseCheckYours, becauseGitHubDown, becauseCheckLeft,
	becauseBaseRunLeft,
	becauseKept, becauseRoundLeft, becauseCopyState, becauseFileInWay, becauseSetup, becauseNoIdentity, becauseVolumeDenied,
	becauseCheckConfig, becauseBranchMoved, becausePRDiffers, becauseNotReady, becauseBaseConflict, becauseStackOrder,
	becauseStackUnchecked,
	becauseTrackerOff, becauseTrackerRefused, becauseTrackerSilent, becauseTrackerGone, becauseNoLogin, becauseKeyTaken,
	becauseClaimRefused, becauseDataFile, becausePanic, becausePRClosed,
	becauseQAUnjudged, becauseQAUnrun, becauseQAStopped, becauseQADeclined, becauseQAOutlasted, becauseQAFixStopped,
	becauseReviewCannotRun, becauseReviewUnfinished, becauseReviewNoReport, becauseReviewCap, becauseRoundLimit, becauseYouEnded,
	becauseReviewStopped, becauseStopUnsafe,
}

// classOfWords is the class of each declared because's words.
var classOfWords = func() map[string]waits.Class {
	m := make(map[string]waits.Class, len(becauses))
	for _, b := range becauses {
		m[b.words] = b.class
	}
	return m
}()

// operatorClass is the class of a task the factory moved to you for reason
// (the words of the because it passed, as its span keeps them): the exact
// class of a declared because, else the generic class, whose words claim
// nothing it cannot know (an older build's words, or none).
func operatorClass(reason string) waits.Class {
	if c, ok := classOfWords[reason]; ok {
		return c
	}
	return waits.ClassTaskYours
}

// toYou sets the update u of a move to you: the wait on you for what,
// and b's words as the span's reason. Every move to you goes through it.
func toYou(u *registry.TaskUpdate, what string, b because) {
	u.Set("waits_who", waitsYou)
	u.Set("waits_what", what)
	u.Because(b.words)
}

// problemBecause is the because of end problem p, which the task waits on
// you for: its own when it is the configuration's or the machine's (an
// operator problem), the base the writer did not merge, a change the
// writer's fix turns did not get past the checks, else a file not valid
// after its nudge.
func problemBecause(p *endProblem) because {
	switch {
	case p.operator && p.b.words != "":
		return p.b
	case p.operator, p.change && p.merge == "":
		return becauseStageStopped
	case p.merge != "":
		return becauseMergeUndone
	}
	return becauseAgentFile
}

// letGoBecause is the because of end problem p of a role whose turn was a
// prompt you let go: a problem of the turn's change keeps its own
// (problemBecause): a change the factory's checks refused, a base the
// writer did not merge, changes the turn left uncommitted, a copy on
// another branch, a branch with no commit of its own, or a review fix
// turn that made no commit since the reviewed head; any other problem is
// that turn's file or commit not there yet, which the factory cannot see
// coming: it does not watch that turn, and it never nudges it.
func letGoBecause(p *endProblem) because {
	if p.change {
		return problemBecause(p)
	}
	return becauseLetGo
}

// checksBecause is the because of the factory's checks res whose failure is
// yours: a check's key or command that cannot run (denied, missing, not
// executable, a precheck.specs or table_stats the config lacks) is the
// config's or the machine's; any other is a stop the factory knows no
// safe next step for.
func checksBecause(res checkResult) because {
	if res.setup() {
		return becauseCheckConfig
	}
	return becauseCheckYours
}

// eventBecause is the because of the runtime's event of kind on role r,
// which the task waits on you for: an agent's dialog, a stuck agent, a
// volume macOS denies, the end of r's run (the because its end set, r's
// stopBy), else a stop the factory knows no safe next step for.
func eventBecause(kind runtime.EventKind, r *stageRole) because {
	switch kind {
	case runtime.EventBlocked, runtime.EventHooksTrust:
		return becauseAgentDialog
	case runtime.EventStuck:
		return becauseAgentStuck
	case runtime.EventVolumeDenied:
		return becauseVolumeDenied
	case runtime.EventEnded:
		if r != nil && r.stopBy.words != "" {
			return r.stopBy
		}
	}
	return becauseStageStopped
}

// endBecause is the because of the local review's end that stops for you:
// yours (byYou), else its round limit.
func endBecause(byYou bool) because {
	if byYou {
		return becauseYouEnded
	}
	return becauseRoundLimit
}

// toldStopBecause is the because of a stop of the local review told after
// a restart, by its cycle's exit: a round that did not finish, else a stop.
func toldStopBecause(exit string) because {
	if exit == registry.ExitUnavailable {
		return becauseReviewUnfinished
	}
	return becauseReviewStopped
}

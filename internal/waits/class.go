package waits

// The class table (spec 5.2): every wait the factory screen draws is of one
// class, and each class is one row of the table, with who acts now, why
// magnum did not do it by itself (a class on you), what the one who acts
// does now (a class on someone else), what happens after the move and who
// acts next, and whether magnum leaves the entry alone (rule 3 of 5.3: no
// "you:", no since). The classes are today's causes, one each: the
// factory's moves of a task to you (Engine.toOperator), its holds and its
// queue, and every wait a PR's row says (the screen's magnumWait, the merge
// judge's classes, the staging deploy before the merge). Slice 3 moves the
// precedence that picks a class into waits.Decide; until then the screen
// names the class where it decides the wait.

// Class is the kind of a wait: one row of the table (Info).
type Class string

// Actor is who acts now on a wait of a class.
type Actor string

// The actors.
const (
	ActorYou       Actor = "you"
	ActorMagnum    Actor = "magnum"
	ActorFactory   Actor = "factory"
	ActorCI        Actor = "ci"
	ActorGitHub    Actor = "github"
	ActorReviewers Actor = "reviewers"
	ActorAuthor    Actor = "author"
	ActorNobody    Actor = "nobody"
)

// ClassInfo is a class's row of the table: who acts now (Actor); on you,
// the rule that keeps magnum from doing it (NotAuto: "magnum never
// merges"); on anyone else, what they do now (Now); what happens after the
// move and who acts next (After; "" for a wait with nothing after it, as a
// task that is done); and whether magnum leaves the entry alone (LeftAlone:
// it waits on nobody, and NotAuto says why magnum leaves it).
type ClassInfo struct {
	Actor     Actor
	NotAuto   string
	Now       string
	After     string
	LeftAlone bool
}

// The classes of a task's wait. On you, as the factory's moves to you name
// their cause (toOperator's because): its questions, its ready card, an
// agent that needs you, a stage that keeps failing, GitHub that did not
// answer for 30 minutes, changes a check or a base run left, the issue's
// tracker, no login for the branch, a key that already has a task, a
// claim's switch refused, QA, the local review's stop, a prompt whose
// delivery is unknown after a restart, a task the factory failed twice on,
// a cause this build does not name, and a task the screen cannot read. On
// others: the task at work, a hold of the factory, the queue for a copy,
// an agent CLI's limit or login, the issue's tracker that has not answered
// yet, a question you asked someone in the issue (its author, mostly), and
// a task that is done.
const (
	ClassQuestions    Class = "task_questions"
	ClassReadyCard    Class = "ready_card"
	ClassAgentPrompt  Class = "agent_needs_you"
	ClassStageFailed  Class = "stage_failed"
	ClassGitHubDown   Class = "github_down"
	ClassLeftChanges  Class = "left_changes"
	ClassTracker      Class = "tracker"
	ClassNoLogin      Class = "no_login"
	ClassKeyTaken     Class = "key_taken"
	ClassClaimRefused Class = "claim_refused"
	ClassQA           Class = "qa_needs_you"
	ClassReviewStop   Class = "review_stop"
	ClassUnknown      Class = "unknown_delivery"
	ClassFailedTwice  Class = "failed_twice"
	ClassTaskYours    Class = "task_needs_you"
	ClassUnreadable   Class = "task_unreadable"

	ClassTaskWorks   Class = "task_works"
	ClassFactoryHeld Class = "factory_held"
	ClassQueued      Class = "queued"
	ClassAgentLimit  Class = "agent_limit"
	ClassTrackerWait Class = "tracker_wait"
	ClassAskedInJira Class = "asked_in_issue"
	ClassDone        Class = "done"
)

// The classes of a PR's wait: magnum's registry not read, a PR magnum has
// not picked up, closed (on you, or within its grace for a reopen), in a
// repository magnum does not watch; left alone (muted, a draft, a head in a
// fork, your own PR a watch leaves out, open before magnum's first sync,
// one magnum does not review); magnum's daemon down, its look owed, its
// round, its review to come, its fix loop at work, re-reviewing its push,
// starting, or held in line; an attention, a stalemate, the items and the
// calls the fixer left you; a verdict that needs you by its reason (a check
// that did not run, a failed one the CI fix may or may not take, threads,
// magnum's review owed, findings, the day's loops used, any other); CI that
// runs or is not read yet; the reviewers (no approval read yet, asked,
// asked again after their changes), changes asked of you, no reviewer
// asked; the look's own waits (settling, hands off); the merge judge's
// classes; and the staging deploy before the merge, or under way.
const (
	ClassUnread    Class = "registry_unread"
	ClassNotPicked Class = "not_picked_up"
	ClassClosed    Class = "pr_closed"
	ClassClosing   Class = "pr_closing"
	ClassUnwatched Class = "repo_unwatched"

	ClassMuted       Class = "muted"
	ClassDraft       Class = "draft"
	ClassFork        Class = "fork"
	ClassNotWatched  Class = "not_watched"
	ClassBaseline    Class = "baseline"
	ClassNotReviewed Class = "not_reviewed"

	ClassDaemonDown  Class = "daemon_down"
	ClassLooking     Class = "looking"
	ClassReviewing   Class = "reviewing"
	ClassReviewNext  Class = "review_next"
	ClassFixing      Class = "fixing"
	ClassRereview    Class = "rereview"
	ClassFixStarting Class = "fix_starting"
	ClassFixHeld     Class = "fix_held"

	ClassAttention  Class = "attention"
	ClassStalemate  Class = "stalemate"
	ClassFixerItems Class = "fixer_items"
	ClassFixerCalls Class = "fixer_calls"
	ClassCIMissing  Class = "ci_missing"
	ClassCIFix      Class = "ci_fix"
	ClassCIYours    Class = "ci_yours"
	ClassThreads    Class = "threads"
	ClassReviewOwed Class = "review_owed"
	ClassFindings   Class = "findings"
	ClassLoopsUsed  Class = "loops_used"
	ClassVerdictYou Class = "verdict_needs_you"
	ClassFixerTakes Class = "fixer_takes"
	ClassCIRuns     Class = "ci_runs"
	ClassCIUnread   Class = "ci_unread"
	ClassCIStarting Class = "ci_starting"
	ClassNoApproval Class = "no_approval_yet"
	ClassAsked      Class = "reviewers_asked"
	ClassAskedAgain Class = "changes_asked_again"
	ClassChanges    Class = "changes_requested"
	ClassNoneAsked  Class = "no_reviewer_asked"
	ClassSettling   Class = "settling"
	ClassLookWaits  Class = "look_waits"

	ClassMergeYours       Class = "merge_yours"
	ClassMergePast        Class = "merge_past"
	ClassNewApproval      Class = "new_approval"
	ClassNewApprovalAsked Class = "new_approval_asked"
	ClassChecksOwed       Class = "checks_owed"
	ClassConflicts        Class = "conflicts"
	ClassBlockedUnknown   Class = "blocked_unknown"
	ClassReviewWanted     Class = "review_wanted"

	ClassDeployFirst Class = "deploy_first"
	ClassDeploying   Class = "deploying"
)

// The words both merges left to you share.
const (
	neverMerges = "magnum never merges"
	merged      = "GitHub merges the PR, and nothing more waits on it"
	neverAsks   = "magnum never asks a reviewer for a review by itself"
)

// classTable is the table, in the order Classes lists it.
var classTable = []struct {
	c Class
	i ClassInfo
}{
	{ClassQuestions, ClassInfo{Actor: ActorYou,
		NotAuto: "the factory answers a question only from your past answers, and they did not answer this one",
		After:   "the factory goes on with your answers"}},
	{ClassReadyCard, ClassInfo{Actor: ActorYou,
		NotAuto: "a push waits for your y, unless push_when_recommended is on and the card recommends it",
		After:   "the factory pushes the branch and opens the PR; magnum reviews it"}},
	{ClassAgentPrompt, ClassInfo{Actor: ActorYou, NotAuto: "magnum never answers an agent's prompt or dialog for you",
		After: "the agent goes on, or r runs the stage again"}},
	{ClassStageFailed, ClassInfo{Actor: ActorYou, NotAuto: "the factory stops a stage that failed 5 times in a row",
		After: "the factory runs the stage again"}},
	{ClassGitHubDown, ClassInfo{Actor: ActorYou, NotAuto: "the factory stops a stage that waited 30 minutes for GitHub",
		After: "the factory runs the stage again once GitHub answers"}},
	{ClassLeftChanges, ClassInfo{Actor: ActorYou, NotAuto: "the factory never commits changes it did not make",
		After: "the factory runs the stage again on a clean copy"}},
	{ClassTracker, ClassInfo{Actor: ActorYou, NotAuto: "the factory cannot read the task's issue",
		After: "the factory reads the issue again and goes on"}},
	{ClassNoLogin, ClassInfo{Actor: ActorYou, NotAuto: "the config names no login for the task's branch",
		After: "the factory names the branch and goes on"}},
	{ClassKeyTaken, ClassInfo{Actor: ActorYou, NotAuto: "one issue key has one task, and the factory stops neither by itself",
		After: "the other task goes on alone"}},
	{ClassClaimRefused, ClassInfo{Actor: ActorYou, NotAuto: "the factory never forces a claim's switch",
		After: "the factory tries the claim again"}},
	{ClassQA, ClassInfo{Actor: ActorYou, NotAuto: "QA could not judge the change by itself",
		After: "QA walks it again, or what you accept goes to the ready card"}},
	{ClassReviewStop, ClassInfo{Actor: ActorYou, NotAuto: "the local review stops for you at its round limit, or at a stop that is not safe",
		After: "the review goes on, or the ready card comes"}},
	{ClassUnknown, ClassInfo{Actor: ActorYou, NotAuto: "magnum cannot tell whether a prompt arrived, and never sends one twice by itself",
		After: "the factory goes on at the stage"}},
	{ClassFailedTwice, ClassInfo{Actor: ActorYou, NotAuto: "the factory stops a task it failed on twice",
		After: "the factory tries the task again"}},
	{ClassTaskYours, ClassInfo{Actor: ActorYou, NotAuto: "the factory stopped the task for your word",
		After: "the task goes on"}},
	{ClassUnreadable, ClassInfo{Actor: ActorYou, NotAuto: "the screen cannot read the task",
		After: "the task card says what the screen read"}},

	{ClassTaskWorks, ClassInfo{Actor: ActorFactory, Now: "the factory works on the task; nothing waits on you",
		After: "the task goes on to its next stage"}},
	{ClassFactoryHeld, ClassInfo{Actor: ActorFactory, Now: "a hold of the factory stops the task's next step",
		After: "the task goes on by itself once the hold lifts"}},
	{ClassQueued, ClassInfo{Actor: ActorFactory, Now: "the task waits for a free copy",
		After: "the task starts once a copy frees"}},
	{ClassTrackerWait, ClassInfo{Actor: ActorFactory, Now: "the factory reads the task's issue until its tracker answers",
		After: "the task starts, or needs you if the tracker does not answer"}},
	{ClassAskedInJira, ClassInfo{Actor: ActorAuthor, Now: "the person you asked answers in the issue",
		After: "the factory reads the answer and goes on"}},
	{ClassAgentLimit, ClassInfo{Actor: ActorFactory, Now: "an agent CLI's limit or login holds the task",
		After: "the task goes on once the CLI runs again"}},
	{ClassDone, ClassInfo{Actor: ActorNobody, Now: "nothing waits on it"}},

	{ClassUnread, ClassInfo{Actor: ActorMagnum, Now: "the screen cannot read magnum's registry; it reads it again at the next refresh",
		After: "the row says what the PR waits on"}},
	{ClassNotPicked, ClassInfo{Actor: ActorYou, NotAuto: "magnum's poll has not found the PR",
		After: "magnum reviews the PR"}},
	{ClassClosed, ClassInfo{Actor: ActorYou, NotAuto: "magnum never reopens a PR",
		After: "magnum reviews the reopened PR, or the task is dropped"}},
	{ClassClosing, ClassInfo{Actor: ActorMagnum, Now: "the task waits for a reopen of its PR",
		After: "past the wait the task needs you"}},
	{ClassUnwatched, ClassInfo{Actor: ActorYou, NotAuto: "magnum watches no PR of the task's repository",
		After: "x drops the task once you merged or closed the PR"}},

	{ClassMuted, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "magnum starts no review or fix on a muted PR",
		After: "magnum reviews the PR again once you unmute it"}},
	{ClassDraft, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "magnum's look leaves a draft alone",
		After: "magnum looks at the PR once it is ready"}},
	{ClassFork, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "magnum fixes nothing in a fork",
		After: "its feedback stays yours"}},
	{ClassNotWatched, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "its watch leaves your own PRs out (include_own)",
		After: "magnum reviews your PRs once the watch includes them"}},
	{ClassBaseline, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "magnum leaves alone a PR open before it first synced the repository",
		After: "magnum reviews it when you ask (r)"}},
	{ClassNotReviewed, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "magnum does not review this PR",
		After: "magnum reviews it when you ask (r)"}},

	{ClassDaemonDown, ClassInfo{Actor: ActorMagnum, Now: "nothing looks at the PR while magnum's daemon is down",
		After: "magnum reads the PR again once its daemon runs"}},
	{ClassLooking, ClassInfo{Actor: ActorMagnum, Now: "magnum reads the PR and decides what it waits on",
		After: "the row says what the PR waits on"}},
	{ClassReviewing, ClassInfo{Actor: ActorMagnum, Now: "magnum's round reviews the head",
		After: "magnum posts its review, and the row says what comes next"}},
	{ClassReviewNext, ClassInfo{Actor: ActorMagnum, Now: "magnum reviews the head next",
		After: "magnum posts its review, and the row says what comes next"}},
	{ClassFixing, ClassInfo{Actor: ActorMagnum, Now: "magnum's fixer works on the PR",
		After: "magnum re-reviews the fixer's push"}},
	{ClassRereview, ClassInfo{Actor: ActorMagnum, Now: "magnum re-reviews the fixer's push",
		After: "the fix loop goes on, or ends"}},
	{ClassFixStarting, ClassInfo{Actor: ActorFactory, Now: "the factory's fix loop is starting",
		After: "its fixer works on the PR"}},
	{ClassFixHeld, ClassInfo{Actor: ActorMagnum, Now: "the fix you asked for waits in line",
		After: "magnum's fixer takes the PR"}},

	{ClassAttention, ClassInfo{Actor: ActorYou, NotAuto: "magnum stopped its work on the PR and asks you first",
		After: "magnum goes on with the PR"}},
	{ClassStalemate, ClassInfo{Actor: ActorYou, NotAuto: "magnum stops arguing in a thread after its replies",
		After: "magnum reviews the next push"}},
	{ClassFixerItems, ClassInfo{Actor: ActorYou, NotAuto: "the fixer left these items to you",
		After: "magnum reviews the PR again"}},
	{ClassFixerCalls, ClassInfo{Actor: ActorYou, NotAuto: "the fixer leaves a decision call to you",
		After: "your reply posts in its thread, and the fixer builds it"}},
	{ClassCIMissing, ClassInfo{Actor: ActorYou, NotAuto: "magnum starts a check that did not run only through ci_dispatch, and that did not run it",
		After: "the check runs at the head, and magnum reads it"}},
	{ClassCIFix, ClassInfo{Actor: ActorYou, NotAuto: "magnum's CI fix starts on your c",
		After: "magnum's fixer fixes the check and pushes"}},
	{ClassCIYours, ClassInfo{Actor: ActorYou, NotAuto: "magnum's CI fix may not take this failure",
		After: "the check passes at the head, and magnum reads it"}},
	{ClassThreads, ClassInfo{Actor: ActorYou, NotAuto: "magnum answers no reviewer's thread for you",
		After: "magnum reads the threads again"}},
	{ClassReviewOwed, ClassInfo{Actor: ActorYou, NotAuto: "no review of magnum's stands at the head",
		After: "magnum reviews the head"}},
	{ClassFindings, ClassInfo{Actor: ActorYou, NotAuto: "no fix loop takes the open findings",
		After: "magnum's fixer works on them and pushes"}},
	{ClassLoopsUsed, ClassInfo{Actor: ActorYou, NotAuto: "magnum's fixer used its loops for today",
		After: "magnum's fixer works on one more loop"}},
	{ClassVerdictYou, ClassInfo{Actor: ActorYou, NotAuto: "magnum's look leaves this to you",
		After: "magnum looks at the PR again"}},
	{ClassFixerTakes, ClassInfo{Actor: ActorMagnum, Now: "magnum's fixer takes the open findings",
		After: "magnum re-reviews the fixer's push"}},
	{ClassCIRuns, ClassInfo{Actor: ActorCI, Now: "CI runs at the head",
		After: "magnum reads the result, and the row says what comes next"}},
	{ClassCIUnread, ClassInfo{Actor: ActorCI, Now: "magnum reads the head's checks at its next poll",
		After: "the row says what the checks say"}},
	{ClassCIStarting, ClassInfo{Actor: ActorCI, Now: "a required check has not started at the head yet",
		After: "the check runs, or it needs you once it did not"}},
	{ClassNoApproval, ClassInfo{Actor: ActorReviewers, Now: "magnum has not read GitHub's reviews yet",
		After: "the row says whom the PR waits on"}},
	{ClassAsked, ClassInfo{Actor: ActorReviewers, Now: "the reviewers asked review the PR",
		After: "the merge is yours once GitHub reads an approval"}},
	{ClassAskedAgain, ClassInfo{Actor: ActorReviewers, Now: "the reviewers who asked for changes review again",
		After: "the merge is yours once they approve"}},
	{ClassChanges, ClassInfo{Actor: ActorYou, NotAuto: neverAsks + " again",
		After: "the reviewer reviews again"}},
	{ClassNoneAsked, ClassInfo{Actor: ActorYou, NotAuto: neverAsks,
		After: "the reviewer you ask reviews the PR"}},
	{ClassSettling, ClassInfo{Actor: ActorReviewers, Now: "magnum waits for the PR to settle after its latest activity",
		After: "magnum's look decides what the PR waits on"}},
	{ClassLookWaits, ClassInfo{Actor: ActorMagnum, Now: "magnum's look waits, as its words say",
		After: "magnum's look decides again"}},

	{ClassMergeYours, ClassInfo{Actor: ActorYou, NotAuto: neverMerges, After: merged}},
	{ClassMergePast, ClassInfo{Actor: ActorYou, NotAuto: neverMerges, After: merged}},
	{ClassNewApproval, ClassInfo{Actor: ActorYou, NotAuto: neverAsks + " again",
		After: "the reviewer approves the head, and the merge is yours"}},
	{ClassNewApprovalAsked, ClassInfo{Actor: ActorReviewers, Now: "the reviewers asked approve the head",
		After: "the merge is yours once a branch rule's approval is of the head"}},
	{ClassChecksOwed, ClassInfo{Actor: ActorCI, Now: "a check the branch rules require has not passed at the head",
		After: "the merge is yours once it passes"}},
	{ClassConflicts, ClassInfo{Actor: ActorYou, NotAuto: "a merge of the base into your branch waits for your word",
		After: "magnum reviews the merge, and the merge is yours"}},
	{ClassBlockedUnknown, ClassInfo{Actor: ActorYou, NotAuto: "magnum cannot tell that you can merge past GitHub's block",
		After: "GitHub's merge box names what blocks it"}},
	{ClassReviewWanted, ClassInfo{Actor: ActorReviewers, Now: "GitHub still wants a review of the PR",
		After: "the merge is yours once GitHub reads an approval"}},

	{ClassDeployFirst, ClassInfo{Actor: ActorYou, NotAuto: "a staging deploy of a PR's own new migration needs your word",
		After: "magnum deploys the head; once a staging ran its migrations, the merge is yours"}},
	{ClassDeploying, ClassInfo{Actor: ActorMagnum, Now: "magnum deploys the head to a staging",
		After: "the merge is yours once a staging ran its migrations"}},
}

// Classes are every class of the table, in its order.
func Classes() []Class {
	out := make([]Class, len(classTable))
	for i, r := range classTable {
		out[i] = r.c
	}
	return out
}

// Info is class c's row of the table; the zero ClassInfo for a class the
// table does not know.
func Info(c Class) ClassInfo {
	for _, r := range classTable {
		if r.c == c {
			return r.i
		}
	}
	return ClassInfo{}
}

// MergeWaitClass is the class of a wait at the merge step that the merge
// judge's class m decides: asked says a reviewer was asked since, so a new
// approval waits on the reviewers, not on you.
func MergeWaitClass(m MergeClass, asked bool) Class {
	switch m {
	case MergeYours:
		return ClassMergeYours
	case MergePast:
		return ClassMergePast
	case NewApproval:
		if asked {
			return ClassNewApprovalAsked
		}
		return ClassNewApproval
	case ChecksOwed:
		return ClassChecksOwed
	case Conflicts:
		return ClassConflicts
	case NoApproval:
		return ClassReviewWanted
	}
	return ClassBlockedUnknown
}

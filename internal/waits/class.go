package waits

import "strings"

// The class table (spec 5.2): every wait the factory screen draws is of one
// class, and each class is one row of the table, with who acts now, why
// magnum did not do it by itself (a class on you), what the one who acts
// does now (a class on someone else), what happens after the move and who
// acts next, and whether magnum leaves the entry alone (rule 3 of 5.3: no
// "you:", no since). The classes are today's causes, each class one truth:
// the factory's moves of a task to you (each because it declares names its
// class), its holds and its queue, and every wait a PR's row says (the
// screen's magnumWait, the merge judge's classes by their cause, the
// staging deploy before the merge). Slice 3 moves the precedence that picks
// a class into waits.Decide; until then the screen names the class where
// it decides the wait.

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

// Words is actor a as the why's first line names it ("waits on the
// factory"): a plain word, never a column's.
func (a Actor) Words() string {
	switch a {
	case ActorFactory:
		return "the factory"
	case ActorCI:
		return "CI"
	case ActorGitHub:
		return "GitHub"
	case ActorReviewers:
		return "the reviewers"
	case ActorAuthor:
		return "the person you asked"
	}
	return string(a)
}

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

// The classes of a task's wait. On you, each as true as the stops it
// stands for: its questions, its ready card, an agent's dialog the factory
// does not answer, an agent whose recoveries ran out, a step that kept
// failing, the factory's checks that kept crashing, GitHub that did not
// answer for 30 minutes, changes a check, a base run or a round left, a
// copy not as a stage needs it, a config or a machine that lacks what a
// step needs, a branch or a card that changed after your push, a PR on
// GitHub that is not the one you approved, a step before the stage that
// did not pass, the base the writer could not merge, a stacked task whose
// lower task is not pushed or lacks a commit of the base its branch holds,
// an agent's file not valid after its nudge, the issue's tracker, no login
// for the branch, a key that already has a task, a claim's switch refused,
// QA that could not run or judge, QA's defects the writer did not fix, the
// local review that could not run or finish, its stop, a prompt whose
// delivery is unknown, a prompt you let go (whose turn the factory does not
// watch), a task the factory's code panicked on twice, a stop the factory
// knows no safe next step for (and a cause this build does not name), and a
// task the screen cannot read. On others: the task at work (its agents or
// steps, or its next step until you leave a pane of it), a hold of the
// factory, the queue for a copy, an agent CLI's limit or login, the issue's
// tracker that has not answered yet, a question you asked someone in the
// issue (its author, mostly), and a task that is done.
const (
	ClassQuestions    Class = "task_questions"
	ClassReadyCard    Class = "ready_card"
	ClassAgentDialog  Class = "agent_dialog"
	ClassAgentStuck   Class = "agent_stuck"
	ClassStageFailed  Class = "stage_failed"
	ClassChecksFailed Class = "checks_failed"
	ClassGitHubDown   Class = "github_down"
	ClassLeftChanges  Class = "left_changes"
	ClassCopyState    Class = "copy_state"
	ClassSetup        Class = "setup_missing"
	ClassBranchMoved  Class = "branch_moved"
	ClassPRDiffers    Class = "pr_differs"
	ClassStepMissing  Class = "step_missing"
	ClassBaseMerge    Class = "base_merge"
	ClassStackOrder   Class = "stack_order"
	ClassAgentFile    Class = "agent_file"
	ClassTracker      Class = "tracker"
	ClassNoLogin      Class = "no_login"
	ClassKeyTaken     Class = "key_taken"
	ClassClaimRefused Class = "claim_refused"
	ClassQA           Class = "qa_needs_you"
	ClassQADefects    Class = "qa_defects"
	ClassReviewFailed Class = "review_failed"
	ClassReviewStop   Class = "review_stop"
	ClassUnknown      Class = "unknown_delivery"
	ClassLetGo        Class = "let_go"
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
// round, its review to come, its fix loop at work (magnum's, or the
// factory's on a PR it fixes), re-reviewing its push, starting, its start
// that failed 3 times in a row for one cause (on you), or held in line; an
// attention, a stalemate, the items and the calls the fixer left
// you; a verdict that needs you by its reason (a check that did not run, a
// failed one the CI fix may or may not take, threads, a reply of magnum's,
// magnum's review owed or late, findings, the loops used, any other); CI
// that runs or is not read yet; the reviewers (no approval read yet,
// asked, asked again after their changes), changes asked of you, no
// reviewer asked; the look's own waits (settling, a step that moves by
// itself); the merge judge's classes, its block by cause (behind the base,
// a merge state not read at the head, a draft, a rule magnum cannot read);
// the staging deploy before the merge, or under way; and the factory's
// staging QA of your own PR that waits on you.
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

	ClassDaemonDown       Class = "daemon_down"
	ClassLooking          Class = "looking"
	ClassReviewing        Class = "reviewing"
	ClassReviewNext       Class = "review_next"
	ClassFixing           Class = "fixing"
	ClassFactoryFixing    Class = "factory_fixing"
	ClassRereview         Class = "rereview"
	ClassFixStarting      Class = "fix_starting"
	ClassFixStartFails    Class = "fix_start_fails"
	ClassFixHeld          Class = "fix_held"
	ClassAttention        Class = "attention"
	ClassStalemate        Class = "stalemate"
	ClassFixerItems       Class = "fixer_items"
	ClassFixerCalls       Class = "fixer_calls"
	ClassCIMissing        Class = "ci_missing"
	ClassCIFix            Class = "ci_fix"
	ClassCIYours          Class = "ci_yours"
	ClassThreads          Class = "threads"
	ClassReply            Class = "reply_waits"
	ClassReviewOwed       Class = "review_owed"
	ClassReviewLate       Class = "review_late"
	ClassFindings         Class = "findings"
	ClassLoopsUsed        Class = "loops_used"
	ClassVerdictYou       Class = "verdict_needs_you"
	ClassFixerTakes       Class = "fixer_takes"
	ClassCIRuns           Class = "ci_runs"
	ClassCIUnread         Class = "ci_unread"
	ClassCIStarting       Class = "ci_starting"
	ClassNoApproval       Class = "no_approval_yet"
	ClassAsked            Class = "reviewers_asked"
	ClassAskedAgain       Class = "changes_asked_again"
	ClassChanges          Class = "changes_requested"
	ClassNoneAsked        Class = "no_reviewer_asked"
	ClassSettling         Class = "settling"
	ClassLookWaits        Class = "look_waits"
	ClassMergeYours       Class = "merge_yours"
	ClassMergePast        Class = "merge_past"
	ClassNewApproval      Class = "new_approval"
	ClassNewApprovalAsked Class = "new_approval_asked"
	ClassChecksOwed       Class = "checks_owed"
	ClassConflicts        Class = "conflicts"
	ClassBehind           Class = "behind_base"
	ClassMergeUnread      Class = "merge_unread"
	ClassMergeDraft       Class = "merge_draft"
	ClassBlockedUnknown   Class = "blocked_unknown"
	ClassReviewWanted     Class = "review_wanted"

	ClassDeployFirst Class = "deploy_first"
	ClassDeploying   Class = "deploying"

	ClassStagingQA Class = "staging_qa"
)

// The words several classes share.
const (
	neverMerges = "magnum never merges"
	merged      = "GitHub merges the PR, and nothing more waits on it"
	neverAsks   = "magnum never asks a reviewer for a review by itself"
	judges      = "magnum judges the merge once "
	// retried is what follows your retry of a task the factory stopped:
	// it goes on at its stage, which checks again what stopped it (the
	// retry's own words).
	retried = "the task goes on at its stage, which checks again what stopped it"
	// qaAgain is what follows your word on a task QA stopped.
	qaAgain = "QA walks it again, or what you accept goes to the ready card"
)

// classTable is the table, in the order Classes lists it.
var classTable = []struct {
	c Class
	i ClassInfo
}{
	{ClassQuestions, ClassInfo{Actor: ActorYou,
		NotAuto: "the factory answers a question by itself only from your past answers, never a stop's question or one on the never-list",
		After:   "the factory goes on with your answers"}},
	{ClassReadyCard, ClassInfo{Actor: ActorYou,
		NotAuto: "a push waits for your y, unless push_when_recommended is on and the card recommends it",
		After:   "the factory pushes the branch and opens the PR; magnum reviews it"}},
	{ClassAgentDialog, ClassInfo{Actor: ActorYou,
		NotAuto: "the factory answers only the dialogs it knows (folder trust, its own /model, your own hooks), and not this one",
		After:   retried}},
	{ClassAgentStuck, ClassInfo{Actor: ActorYou, NotAuto: "the runtime's recoveries of a stuck agent ran out",
		After: "the stage goes on, and the agent's recoveries start over"}},
	{ClassStageFailed, ClassInfo{Actor: ActorYou, NotAuto: "the factory stops a step that failed 5 times in a row, or kept failing for 5 minutes",
		After: "the factory runs the stage again"}},
	{ClassChecksFailed, ClassInfo{Actor: ActorYou, NotAuto: "the factory stops its checks after 3 runs that crashed or did not run to their end",
		After: "the factory's checks run again at the head"}},
	{ClassGitHubDown, ClassInfo{Actor: ActorYou, NotAuto: "the factory stops a stage that waited 30 minutes for GitHub, and retries it only on your word",
		After: "the stage runs again once GitHub answers"}},
	{ClassLeftChanges, ClassInfo{Actor: ActorYou, NotAuto: "the factory never commits or discards changes a check, a base run or a round left",
		After: "the stage goes on, on the copy as you left it"}},
	{ClassCopyState, ClassInfo{Actor: ActorYou,
		NotAuto: "the factory never commits, undoes, switches or writes over what is in a copy by itself",
		After:   "the stage reads the copy again and goes on"}},
	{ClassSetup, ClassInfo{Actor: ActorYou, NotAuto: "the config or the machine lacks what this step needs, and the factory changes neither",
		After: "the stage runs again with what you set"}},
	{ClassBranchMoved, ClassInfo{Actor: ActorYou,
		NotAuto: "the factory publishes only the head and the card you pushed, to a new branch or one at that head, and that no longer holds",
		After:   retried}},
	{ClassPRDiffers, ClassInfo{Actor: ActorYou,
		NotAuto: "the factory publishes only a PR of yours, ready for review, on the base and head you approved, and this PR differs",
		After:   retried}},
	{ClassStepMissing, ClassInfo{Actor: ActorYou, NotAuto: "a stage runs only once the steps before it passed at the task's head, and one did not",
		After: retried}},
	{ClassBaseMerge, ClassInfo{Actor: ActorYou,
		NotAuto: "the writer's merge of the base did not take, and the factory never resolves a conflict itself",
		After:   "the factory's checks run again at the head you committed"}},
	{ClassStackOrder, ClassInfo{Actor: ActorYou,
		NotAuto: "a stacked task publishes only once the task under it is pushed and holds every commit of the base its branch holds",
		After:   retried}},
	{ClassAgentFile, ClassInfo{Actor: ActorYou, NotAuto: "an agent's file was still not valid after its one nudge",
		After: retried}},
	{ClassTracker, ClassInfo{Actor: ActorYou, NotAuto: "the factory cannot read the task's issue",
		After: "the factory reads the issue again and goes on"}},
	{ClassNoLogin, ClassInfo{Actor: ActorYou, NotAuto: "the config names no login for the task's branch",
		After: "the factory names the branch and goes on"}},
	{ClassKeyTaken, ClassInfo{Actor: ActorYou, NotAuto: "one issue key has one task, and the factory stops neither by itself",
		After: "you stop this task; the task that holds the key goes on as it did"}},
	{ClassClaimRefused, ClassInfo{Actor: ActorYou, NotAuto: "the factory never forces a claim's switch",
		After: "the factory tries the claim again"}},
	{ClassQA, ClassInfo{Actor: ActorYou, NotAuto: "QA could not run, or could not judge the change, by itself",
		After: qaAgain}},
	{ClassQADefects, ClassInfo{Actor: ActorYou,
		NotAuto: "QA's fix loop stops when its defects outlast the writer's fix turns, or the writer declines them",
		After:   qaAgain}},
	{ClassReviewFailed, ClassInfo{Actor: ActorYou,
		NotAuto: "the local review could not run or finish, and the factory runs a round again by itself once at most",
		After:   "the local review runs again"}},
	{ClassReviewStop, ClassInfo{Actor: ActorYou,
		NotAuto: "the local review stops for you at a stop that is not safe, or at a safe cap once cap_go_on is used",
		After:   "the review goes on, or the ready card comes"}},
	{ClassUnknown, ClassInfo{Actor: ActorYou,
		NotAuto: "magnum cannot tell whether a prompt arrived, and sends it again only once a read proves it never did",
		After:   "the factory goes on at the stage"}},
	{ClassLetGo, ClassInfo{Actor: ActorYou,
		NotAuto: "the factory does not watch the turn of a prompt you let go, so it cannot tell when that turn wrote its file or commit",
		After:   retried}},
	{ClassFailedTwice, ClassInfo{Actor: ActorYou, NotAuto: "the factory's own code panicked twice on this task since the daemon started",
		After: "the factory tries the task again"}},
	{ClassTaskYours, ClassInfo{Actor: ActorYou, NotAuto: "the factory stopped here and knows no safe next step by itself",
		After: retried}},
	{ClassUnreadable, ClassInfo{Actor: ActorYou, NotAuto: "the screen cannot read the task",
		After: "the task card says what the screen read"}},

	{ClassTaskWorks, ClassInfo{Actor: ActorFactory, Now: "the factory works on the task",
		After: "the task goes on to its next stage"}},
	{ClassFactoryHeld, ClassInfo{Actor: ActorFactory, Now: "a hold of the factory stops the task's next step",
		After: "the task goes on by itself once the hold lifts"}},
	{ClassQueued, ClassInfo{Actor: ActorFactory, Now: "the task waits for a free copy",
		After: "the task starts once a copy frees"}},
	{ClassTrackerWait, ClassInfo{Actor: ActorFactory, Now: "the factory reads the task's issue until its tracker answers, at most 6 hours",
		After: "the task starts, or needs you if the tracker does not answer"}},
	{ClassAskedInJira, ClassInfo{Actor: ActorAuthor, Now: "the person you asked answers in the issue (once you posted the drafted comment)",
		After: "you give their answer (magnum factory answer), and the factory goes on"}},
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
		After: "magnum reviews the head once you unmute it, unless it reviewed that head already or a watch rule or a Codex flag " +
			"holds it"}},
	{ClassDraft, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "magnum's look leaves a draft alone",
		After: "magnum looks at the PR once it is ready"}},
	{ClassFork, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "magnum fixes nothing in a fork and, by default, does not review it",
		After: "the PR stays with its author and reviewers"}},
	{ClassNotWatched, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "its watch leaves your own PRs out (include_own)",
		After: "magnum reviews your PRs once the watch includes them"}},
	{ClassBaseline, ClassInfo{Actor: ActorNobody, LeftAlone: true, NotAuto: "magnum leaves alone a PR open before it first synced the repository",
		After: "magnum reviews it after a push, or when you ask (r)"}},
	{ClassNotReviewed, ClassInfo{Actor: ActorNobody, LeftAlone: true,
		NotAuto: "a Codex flag or a watch rule (a bot, a skipped author, label or path, a manual repository) keeps magnum from reviewing it",
		After:   "magnum reviews it when you ask (r), unless a Codex flag holds it"}},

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
	{ClassFactoryFixing, ClassInfo{Actor: ActorFactory, Now: "the factory's fixer works on the PR",
		After: "magnum re-reviews the fixer's push"}},
	{ClassRereview, ClassInfo{Actor: ActorMagnum, Now: "magnum re-reviews the fixer's push",
		After: "the fix loop goes on, or ends"}},
	{ClassFixStarting, ClassInfo{Actor: ActorFactory, Now: "the factory's fix loop is starting",
		After: "its fixer works on the PR"}},
	{ClassFixStartFails, ClassInfo{Actor: ActorYou,
		NotAuto: "autofix tries the start again after its backoff, but 3 failures in a row of one cause need your look",
		After:   "the fix loop starts and its fixer works on the PR, or autofix leaves it to you"}},
	{ClassFixHeld, ClassInfo{Actor: ActorMagnum, Now: "the fix you asked for waits in line",
		After: "magnum's fixer takes the PR"}},

	{ClassAttention, ClassInfo{Actor: ActorYou, NotAuto: "magnum stopped its work on the PR and asks you first",
		After: "magnum goes on with the PR"}},
	{ClassStalemate, ClassInfo{Actor: ActorYou, NotAuto: "magnum stops arguing in a thread after its replies",
		After: "magnum reviews the next push"}},
	{ClassFixerItems, ClassInfo{Actor: ActorYou, NotAuto: "the fixer left these items to you",
		After: "magnum reviews the PR again"}},
	{ClassFixerCalls, ClassInfo{Actor: ActorYou,
		NotAuto: "the fixer takes a safe default by itself, but not here (new storage, your earlier decision, two reviewers who disagree)",
		After:   "your reply posts in its thread, and the fixer builds it"}},
	{ClassCIMissing, ClassInfo{Actor: ActorYou,
		NotAuto: "magnum starts a check that did not run only through ci_dispatch or a re-run of a run that started no job, and neither ran it",
		After:   "the check runs at the head, and magnum reads it"}},
	{ClassCIFix, ClassInfo{Actor: ActorYou,
		NotAuto: `magnum's CI fix starts by itself once per head, and only under autofix = "open"; else c starts it`,
		After:   "magnum's fixer fixes the check and pushes"}},
	{ClassCIYours, ClassInfo{Actor: ActorYou, NotAuto: "magnum's CI fix may not take this failure",
		After: "the check passes at the head, and magnum reads it"}},
	{ClassThreads, ClassInfo{Actor: ActorYou, NotAuto: "the fixer handed this thread to you, or answered it twice and answers it no more",
		After: "magnum reads the threads again"}},
	{ClassReply, ClassInfo{Actor: ActorYou, NotAuto: "magnum's reply in the thread waits for yours, and magnum never answers for you",
		After: "magnum reads the thread again"}},
	{ClassReviewOwed, ClassInfo{Actor: ActorYou, NotAuto: "no review of magnum's stands at the head",
		After: "magnum reviews the head"}},
	{ClassReviewLate, ClassInfo{Actor: ActorYou, NotAuto: "magnum's review of the head is past magnum_late_after",
		After: "magnum reviews the head"}},
	{ClassFindings, ClassInfo{Actor: ActorYou, NotAuto: "autofix is never, fix is off, or the loop's own starts did not take them",
		After: "magnum's fixer works on them and pushes"}},
	{ClassLoopsUsed, ClassInfo{Actor: ActorYou, NotAuto: "magnum's fixer used its loops on this PR in 24 hours",
		After: "magnum's fixer works on one more loop"}},
	{ClassVerdictYou, ClassInfo{Actor: ActorYou,
		NotAuto: "magnum's look leaves you a step it does not take by itself (a reviewer's remark, a refused start, needs of several kinds)",
		After:   "magnum looks at the PR again"}},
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
		After: judges + "GitHub reads an approval"}},
	{ClassAskedAgain, ClassInfo{Actor: ActorReviewers, Now: "the reviewers who asked for changes review again",
		After: judges + "they approve"}},
	{ClassChanges, ClassInfo{Actor: ActorYou, NotAuto: "magnum asks a reviewer again only after its fixer answered their review",
		After: "the reviewer reviews again"}},
	{ClassNoneAsked, ClassInfo{Actor: ActorYou, NotAuto: neverAsks,
		After: "the reviewer you ask reviews the PR"}},
	{ClassSettling, ClassInfo{Actor: ActorReviewers, Now: "magnum waits for the PR to settle after its latest activity",
		After: "magnum's look decides what the PR waits on"}},
	{ClassLookWaits, ClassInfo{Actor: ActorMagnum,
		Now:   "magnum's look waits for a step that moves by itself (CI, the GitHub budget, the fixer's pause, a fix in line)",
		After: "magnum's look decides again"}},

	{ClassMergeYours, ClassInfo{Actor: ActorYou, NotAuto: neverMerges, After: merged}},
	{ClassMergePast, ClassInfo{Actor: ActorYou, NotAuto: neverMerges, After: merged}},
	{ClassNewApproval, ClassInfo{Actor: ActorYou, NotAuto: neverAsks + " again",
		After: "the reviewer approves the head, and magnum judges the merge again"}},
	{ClassNewApprovalAsked, ClassInfo{Actor: ActorReviewers, Now: "the reviewers asked approve the head",
		After: judges + "a branch rule's approval is of the head"}},
	{ClassChecksOwed, ClassInfo{Actor: ActorCI, Now: "a check the branch rules require has not passed at the head",
		After: judges + "it passes"}},
	{ClassConflicts, ClassInfo{Actor: ActorYou,
		NotAuto: `magnum's fixer merges the base only in a fix loop (autofix = "open" starts one, else f does), and this one was left to you`,
		After:   "magnum reviews the merge, then judges the merge again"}},
	{ClassBehind, ClassInfo{Actor: ActorYou, NotAuto: "magnum never updates a branch with its base by itself",
		After: "magnum reviews the update, then judges the merge again"}},
	{ClassMergeUnread, ClassInfo{Actor: ActorMagnum, Now: "magnum reads the merge state at the head again in a few minutes",
		After: "magnum judges the merge again"}},
	{ClassMergeDraft, ClassInfo{Actor: ActorYou, NotAuto: "GitHub merges no draft, and magnum never marks a PR ready",
		After: "magnum judges the merge again"}},
	{ClassBlockedUnknown, ClassInfo{Actor: ActorYou, NotAuto: "magnum cannot tell that you can merge past GitHub's block",
		After: "GitHub's merge box names what blocks it"}},
	{ClassReviewWanted, ClassInfo{Actor: ActorReviewers, Now: "GitHub still wants a review of the PR",
		After: judges + "GitHub reads an approval"}},

	{ClassDeployFirst, ClassInfo{Actor: ActorYou, NotAuto: "a staging deploy of a PR's own new migration needs your word",
		After: "magnum deploys the head; once a staging ran its migrations, the merge is yours"}},
	{ClassDeploying, ClassInfo{Actor: ActorMagnum, Now: "magnum deploys the head to a staging",
		After: "the merge is yours once a staging ran its migrations"}},

	{ClassStagingQA, ClassInfo{Actor: ActorYou,
		NotAuto: "staging QA stops for you when a walk could not finish or judge the PR, or its bugs outlast its fixes or reach no fixer",
		After:   "QA walks the env again, or what you accepted or skipped lets the next env go on"}},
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

// otherHeadLead is how OtherHeadFmt's words begin.
var otherHeadLead, _, _ = strings.Cut(OtherHeadFmt, "%s")

// MergeWaitClass is the class of a wait at the merge step that the merge
// judge's verdict v decides: asked says a reviewer was asked since, so a
// new approval waits on the reviewers, not on you. A merge the judge cannot
// leave to you takes the class of its cause: a branch behind its base, a
// merge state GitHub is still computing or magnum read at another head, a
// draft, a block whose rule magnum cannot read.
func MergeWaitClass(v MergeVerdict, asked bool) Class {
	switch v.Class {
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
	switch {
	case v.Why == BehindWhy:
		return ClassBehind
	case v.Why == UnknownWhy, strings.HasPrefix(v.Why, otherHeadLead):
		return ClassMergeUnread
	case v.Why == DraftWhy:
		return ClassMergeDraft
	}
	return ClassBlockedUnknown
}

package waits

import (
	"slices"
	"strconv"
	"strings"
)

// The merge line: one line that answers "can I merge?" of your own PR, the
// same on every surface that shows it (the PR's status comment on GitHub,
// the board's tag and card, `magnum status <pr>`). It says the answer, who
// works on the PR now, what blocks the merge and how many optional items
// are left:
//
//	line     = "**Merge:** " answer ". " work [": " blocks] ". " [optional "."]
//	answer   = "yes" | "not yet" | "not known yet"
//	work     = "Magnum reviews `<sha7>` now" | "Magnum's review of `<sha7>` waits in line"
//	         | "The fixer works on it now (cycle N of M)"
//	         | "The fixer pushed `<sha7>` and Magnum reviews it now (cycle N of M)"
//	         | "The fixer waits in line" | "The fixer waits for Magnum's restart (cycle N of M)"
//	         | "Nobody works on it" | "Magnum cannot tell who works on it"
//	         | "Magnum's facts of this PR are not current"
//	blocks   = up to three, joined by ", ", in this order: the author's decision, the loop's stop,
//	           open problems, CI, approval, conflicts, the staging deploy
//	optional = "N optional left" | "No optional left"
//
// "yes" needs all of it read and clear (MergeLineOf), and one positive proof
// that no review and no fixer can still start (mergeAtRest); a known block
// says "not yet", and anything unread, unparsed, stale or of a word this
// build does not know says "not known yet", never "yes"; facts that are not
// current say that alone, in the place of the work. A fixer is named only
// while one works, waits in line or is due by itself: a loop that stopped (for the author's decision, at its cap, by
// the author's stop, on an error, with fixes off or paused, at its own end,
// for want of a fixer) is nobody at work, the line says why only while a
// problem or a call is left for it, and the answer follows what blocks. Every
// word is fixed here: a sha, a count and the link of a thread fill them. No
// form holds a clock or a duration, so the line changes only when the PR's
// state does. GitHub's form (Public) says "the author" and never carries
// the fixer's words; the local form (Local) says "you", leads with what
// blocks the merge first, says "waits for you" where the next step is
// yours alone (a call, a loop that stopped, a staging deploy) and quotes
// the call's question; Short is the board's word.

// MergeAnswer is the line's answer to "can I merge?".
type MergeAnswer string

// The answers.
const (
	MergeYes      MergeAnswer = "yes"
	MergeNotYet   MergeAnswer = "not yet"
	MergeNotKnown MergeAnswer = "not known yet"
)

// MergeRound is the review round of the PR's head: none, one that waits to
// start (due: queued, or a reply its judge has not re-decided), one in
// flight, or a state of the PR this build does not know (unknown).
type MergeRound string

// The rounds.
const (
	MergeRoundNone    MergeRound = ""
	MergeRoundDue     MergeRound = "due"
	MergeRoundRuns    MergeRound = "runs"
	MergeRoundUnknown MergeRound = "unknown"
)

// MergeFixState is where the PR's fix loop is, as the line says it.
type MergeFixState string

// The fix loop's states. MergeFixNone: no loop, or one that ended with
// nothing to say. MergeFixWorks: its fixer works on the PR now.
// MergeFixPushed: its fixer pushed and the loop waits for magnum's
// re-review. MergeFixQueued: it waits in line (its first cycle, its next
// one, or a start that waits). MergeFixHeld: it stopped for the author's
// decision.
// MergeFixCapped: it stopped at its limit of cycles. MergeFixStopped: the
// author stopped it, and no loop starts by itself while that stop holds.
// MergeFixFailed: it stopped on an error. MergeFixOff: automatic fixes are
// off for the PR (the author's opt-out, or the fixes of the daemon that
// fixes it switched off). MergeFixPaused: the daemon that fixes the PR is
// paused, so a loop that would be due starts none until the pause ends; a
// loop that is asked or queued already is MergeFixQueued under a pause too. MergeFixEnded: the loop ended, and the daemon that fixes
// the PR starts no other on the head's review (a review of the loop's own
// push). MergeFixNoFixer: no fixer can work on the PR (none set up for its
// repository, or its kind is off the PR). MergeFixDailyCap: the loops the
// daemon that fixes the PR may start on it in a day are used up, so it
// starts no other until one of them is a day old. MergeFixRestart: its next
// cycle waits for magnum's restart (a drain held it). MergeFixUnread: its
// record does not read. MergeFixStale: its records say that it works, waits
// or pushed, and the daemon that keeps them no longer looks; under either
// of the last two magnum cannot tell who works on the PR.
const (
	MergeFixNone     MergeFixState = ""
	MergeFixWorks    MergeFixState = "works"
	MergeFixPushed   MergeFixState = "pushed"
	MergeFixQueued   MergeFixState = "queued"
	MergeFixHeld     MergeFixState = "held"
	MergeFixCapped   MergeFixState = "capped"
	MergeFixStopped  MergeFixState = "stopped"
	MergeFixFailed   MergeFixState = "failed"
	MergeFixOff      MergeFixState = "off"
	MergeFixPaused   MergeFixState = "paused"
	MergeFixEnded    MergeFixState = "ended"
	MergeFixNoFixer  MergeFixState = "no_fixer"
	MergeFixDailyCap MergeFixState = "daily_cap"
	MergeFixRestart  MergeFixState = "restart"
	MergeFixUnread   MergeFixState = "unread"
	MergeFixStale    MergeFixState = "stale"
)

// MergeFix is the PR's fix loop: its state, its cycle of at most Cap (0:
// not known) and, for MergeFixPushed, the head its fixer pushed ("": the
// PR's head). Optional says of a loop held for the author (MergeFixHeld)
// that every call it left is on an optional item: those are counted among
// the optional items, never as a decision, and block no merge.
type MergeFix struct {
	State      MergeFixState
	Cycle, Cap int
	Head       string
	Optional   bool
}

// MergeCall is a call the fix loop left the author on a problem (never one
// on an optional item, which the optional count holds): the link of its
// thread ("" when not known) and the fixer's question in one sentence (""
// for none), which only the local form shows.
type MergeCall struct {
	URL, Question string
}

// MergeCI is the required checks at the PR's head, as magnum's CI wait
// reads them.
type MergeCI string

// The CI states. MergeCIUnknown: the head's checks are not read.
// MergeCINone: the head has no check to pass. MergeCIMissing: a required
// check has no run at the head.
const (
	MergeCIUnknown MergeCI = ""
	MergeCIPassed  MergeCI = "passed"
	MergeCINone    MergeCI = "none"
	MergeCIFailed  MergeCI = "failed"
	MergeCIRuns    MergeCI = "runs"
	MergeCIMissing MergeCI = "missing"
)

// MergeStaging is the staging deploy the PR owes before its merge.
type MergeStaging string

// The staging states. MergeStagingNone: no deploy comes before the merge.
// MergeStagingFirst: the head changes a migration no staging env holds.
// MergeStagingDeploying: a deploy of the head is on its way.
// MergeStagingRetrying: magnum's own deploy waits to try again.
// MergeStagingUnread: magnum cannot read the stagings yet, so it cannot
// tell whether a deploy comes first. MergeStagingUnlisted: magnum has no
// whole list of the files the head changes (none, another head's, one cut
// at its limit, or one that did not read), so it cannot tell whether the
// head changes a migration.
const (
	MergeStagingNone      MergeStaging = ""
	MergeStagingFirst     MergeStaging = "first"
	MergeStagingDeploying MergeStaging = "deploying"
	MergeStagingRetrying  MergeStaging = "retrying"
	MergeStagingUnread    MergeStaging = "unread"
	MergeStagingUnlisted  MergeStaging = "unlisted"
)

// MergeLook is what the PR's automatic fix says of the head: the look of
// autofix = "open" (its verdict), or autofix = "own"'s start of a loop on
// magnum's review.
type MergeLook string

// The looks. MergeLookNone: no loop comes by itself: no automatic fix
// covers the PR, or what it says is the loop's own stop, which the loop's
// state says (the author's stop, a pause, fixes off, a loop held for the
// author). MergeLookIdle: it decided on the head, after magnum's review of
// it, and nothing is open. MergeLookDue: a loop is due by itself (it starts
// one, or work waits for a start that comes with no move of the author's:
// the settle, quiet hours, a start's backoff).
// MergeLookWaits: it waits for something that moves by itself, with no work
// for the fixer yet. MergeLookNeedsYou: only the author can move the PR.
// MergeLookUnknown: it has not decided on this head since magnum's review,
// or magnum cannot tell what it decided.
const (
	MergeLookNone     MergeLook = ""
	MergeLookIdle     MergeLook = "idle"
	MergeLookDue      MergeLook = "due"
	MergeLookWaits    MergeLook = "waits"
	MergeLookNeedsYou MergeLook = "needs_you"
	MergeLookUnknown  MergeLook = "unknown"
)

// MergeLineFacts are what MergeLineOf decides from: the PR's head; whether
// magnum's last review is of it, with a result that reads (Reviewed; a
// review of the head whose result does not read is ReviewUnread) and a
// blocking verdict (Blocking); the review round of the head (Round); the
// fix loop (Fix) and what the automatic fix says of the head (Look); the
// open P0 to P2 the last review recorded beyond the calls (Problems) and
// its optional items (Optional: the P3s, new or still open, and the
// simplifications, the number the status comment's posted line says); the
// calls the loop left the author (Calls); the checks at the head (CI);
// GitHub's review decision (Decision: APPROVED, REVIEW_REQUIRED,
// CHANGES_REQUESTED, "" when the base requires no review; GateUnread while
// magnum has not read it) and the merge judge's verdict over the same facts
// (Verdict); the staging deploy before the merge (Staging); and whether the
// reads worked (Fresh: false when the registry or the factory's registry
// failed, which a later read mends; a record that does not parse is a fact
// of its own, never this).
type MergeLineFacts struct {
	Head         string
	Reviewed     bool
	ReviewUnread bool
	Blocking     bool
	Round        MergeRound
	Fix          MergeFix
	Look         MergeLook
	Problems     int
	Optional     int
	Calls        []MergeCall
	CI           MergeCI
	Decision     string
	GateUnread   bool
	Verdict      MergeVerdict
	Staging      MergeStaging
	Fresh        bool
}

// MergeLine is the merge line in its forms: the answer, GitHub's form
// (Public, markdown, in the third person), the long local form (Local, in
// the second person, for the board's card and `magnum status`), the
// board's word (Short: "yes", "review", "fixing 2/5", "fixing", "your
// call", "needs you", "cap 5/5", "cap", "stopped", "off", "paused",
// "ended", "no fixer", "daily cap", "2 to fix", "to fix", "blocking", "CI
// red", "CI runs", "no CI", "approval", "changes", "conflicts", "draft",
// "behind", "deploy", "deploying", "retrying", "waits", "looking"), never
// longer than MergeShortMax.
type MergeLine struct {
	Answer MergeAnswer
	Public string
	Local  string
	Short  string
}

// MergeShortMax is the room the board's tag has for the line's word
// (MergeLine.Short), in cells: its narrowest title column (18) less
// "merge: " and the mark of a cut title. A word whose number would not fit
// leaves the number out, never a part of it (mergeFit): "fixing 10" for
// cycle 10 of 12, "to fix" and "cap" for counts that long.
const MergeShortMax = 10

// mergeFit is the first of words that fits the board's tag
// (MergeShortMax), from the fullest to the barest; the last one is a fixed
// word that always fits.
func mergeFit(words ...string) string {
	for _, w := range words {
		if len([]rune(w)) <= MergeShortMax {
			return w
		}
	}
	return words[len(words)-1]
}

// mergeBlocksMax is how many blocks a line names.
const mergeBlocksMax = 3

// mergeQuestionMax bounds the call's question the local form quotes
// (runes, its cut mark included).
const mergeQuestionMax = 120

// mergeBlock is one thing the line names after its work: GitHub's words
// (public), the local form's when it leads (lead, with who it waits for
// where that is certain) and after another (then), and the board's word.
type mergeBlock struct {
	public, lead, then, short string
}

// MergeLineOf is the merge line of f. "yes" needs all of these read and
// clear: the head reviewed with a verdict that is not blocking, no round in
// flight or due, no loop at work, in line or due, a loop record that reads
// and is current, a look that decided on the head with nothing open (where
// an automatic fix covers the PR), no call open, no P0 to P2 open, the
// checks passed (or none to pass), the review gate read, the merge the
// author's by the merge judge, no staging deploy first, and fresh facts. That
// no review and no fixer can still start is one positive proof (mergeAtRest):
// a state it does not list is never "yes".
// While magnum reviews the head, or waits to, the line names no block and
// no optional count: that review says them. A loop that stopped (for the
// author's decision on optional items alone, at its cap, by the author's
// stop, on an error, with fixes off or paused, at its own end, for want of
// a fixer, at the day's cap of loops) is named only while a problem or a
// call is left for it and nobody works on the PR: with only optional items
// left the answer is "yes". Facts that are not fresh say nothing of the PR:
// the line is not known yet, and names neither who works on it nor a block,
// which may be over.
func MergeLineOf(f MergeLineFacts) MergeLine {
	if !f.Fresh {
		return MergeLine{Answer: MergeNotKnown, Public: "**Merge:** not known yet. Magnum's facts of this PR are not current.",
			Local: "merge: not known yet · magnum's facts of this PR are not current", Short: "looking"}
	}
	sha := short(f.Head)
	work, localWork, workShort := mergeWork(f, sha)
	reviewing := f.Round == MergeRoundDue || f.Round == MergeRoundRuns || f.Fix.State == MergeFixPushed && !mergePosted(f)
	nobody := "Magnum cannot tell who works on it"
	if f.Round == MergeRoundNone && (mergeStopped(f.Fix.State) || f.Fix.State == MergeFixHeld) && slices.Contains([]MergeLook{MergeLookNone,
		MergeLookIdle, MergeLookDue, MergeLookWaits, MergeLookNeedsYou, MergeLookUnknown}, f.Look) {
		nobody = "Nobody works on it"
	}
	var blocks, unknown []mergeBlock
	if !reviewing {
		blocks, unknown = mergeBlocks(f, sha, work == ""), mergeUnknown(f, sha)
	}
	out := MergeLine{Answer: MergeNotKnown}
	switch {
	case work != "" || len(blocks) > 0:
		out.Answer = MergeNotYet
	case len(unknown) == 0 && mergeAtRest(f): // the one way to a "yes"
		out.Answer = MergeYes
	default:
		blocks = unknown
	}
	blocks = blocks[:min(len(blocks), mergeBlocksMax)]
	optional := ""
	if f.Reviewed && !reviewing {
		optional = "No optional left"
		if f.Optional > 0 {
			optional = strconv.Itoa(f.Optional) + " optional left"
		}
	}

	public := []string{}
	for _, b := range blocks {
		public = append(public, b.public)
	}
	local := []string{"merge: " + string(out.Answer)}
	switch {
	case work != "":
		out.Short = workShort
		local = append(local, localWork)
		if len(blocks) > 0 {
			local = append(local, joinThen(blocks))
		}
	case out.Answer == MergeYes:
		work, out.Short = nobody, "yes"
		passed := mergeClear(f)
		public = []string{passed}
		local = append(local, "nobody works on it", strings.ReplaceAll(passed, "Magnum", "magnum"))
	case out.Answer == MergeNotKnown:
		work, out.Short = nobody, "looking"
		local = append(local, strings.ToLower(nobody[:1])+nobody[1:], joinThen(blocks))
	default:
		work, out.Short = nobody, blocks[0].short
		local = append(local, blocks[0].lead)
		if len(blocks) > 1 {
			local = append(local, "then "+joinThen(blocks[1:]))
		}
	}
	out.Public = "**Merge:** " + string(out.Answer) + ". " + work
	if len(public) > 0 {
		out.Public += ": " + strings.Join(public, ", ")
	}
	out.Public += "."
	if optional != "" {
		out.Public += " " + optional + "."
		local = append(local, strings.ToLower(optional[:1])+optional[1:])
	}
	out.Local = strings.Join(local, " · ")
	return out
}

// mergeAtRest is the one proof behind every "yes" that nobody still comes to
// the PR: it lists the states in which no review round and no fixer can
// start by itself or by an earlier request, and every state it does not list
// is none, also one a later build adds. The round: none. The fix loop: none,
// or one that stopped (mergeStopped), or one held for calls on optional items
// alone. The look: none (no automatic fix covers the PR, or what holds it is
// the loop's own state), or idle (it decided that nothing is open).
func mergeAtRest(f MergeLineFacts) bool {
	loop := mergeStopped(f.Fix.State) || f.Fix.State == MergeFixHeld && f.Fix.Optional
	look := f.Look == MergeLookNone || f.Look == MergeLookIdle
	return f.Round == MergeRoundNone && loop && look
}

// mergeStopped reports whether state is a fix loop with no fixer at work, in
// line or due, for a reason that waits for no decision: none, at its cap,
// stopped by the author, on an error, off, paused, at its own end, without a
// fixer, or at the day's cap of loops.
func mergeStopped(state MergeFixState) bool {
	switch state {
	case MergeFixNone, MergeFixCapped, MergeFixStopped, MergeFixFailed, MergeFixOff, MergeFixPaused, MergeFixEnded, MergeFixNoFixer,
		MergeFixDailyCap:
		return true
	}
	return false
}

// joinThen is the local words of blocks after the line's lead.
func joinThen(blocks []mergeBlock) string {
	words := make([]string, len(blocks))
	for i, b := range blocks {
		words[i] = b.then
	}
	return strings.Join(words, ", ")
}

// mergeWork is who works on f's PR now, in GitHub's words and the local
// ones, with the board's word; all "" when nobody does.
func mergeWork(f MergeLineFacts, sha string) (public, local, word string) {
	cycle := ""
	switch {
	case f.Fix.Cycle > 0 && f.Fix.Cap > 0:
		cycle = " (cycle " + strconv.Itoa(f.Fix.Cycle) + " of " + strconv.Itoa(f.Fix.Cap) + ")"
	case f.Fix.Cycle > 0:
		cycle = " (cycle " + strconv.Itoa(f.Fix.Cycle) + ")"
	}
	pushed := sha
	if f.Fix.Head != "" {
		pushed = short(f.Fix.Head)
	}
	switch {
	case f.Fix.State == MergeFixPushed && f.Round == MergeRoundRuns:
		return "The fixer pushed `" + pushed + "` and Magnum reviews it now" + cycle,
			"the fixer pushed " + pushed + " and magnum reviews it now" + cycle, "review"
	case f.Fix.State == MergeFixPushed && f.Round == MergeRoundNone && mergePosted(f):
		// The review of the pushed head is posted: it wins over a loop's
		// record that still waits for it, and the fixer takes it next.
		return "The fixer waits in line", "the fixer waits in line", mergeFixing(f.Fix)
	case f.Fix.State == MergeFixPushed:
		return "The fixer pushed `" + pushed + "` and Magnum's review of it waits in line" + cycle,
			"the fixer pushed " + pushed + " and magnum's review of it waits in line" + cycle, "review"
	case f.Round == MergeRoundRuns:
		return "Magnum reviews `" + sha + "` now", "magnum reviews " + sha + " now", "review"
	case f.Round == MergeRoundDue:
		return "Magnum's review of `" + sha + "` waits in line", "magnum's review of " + sha + " waits in line", "review"
	case f.Fix.State == MergeFixWorks:
		return "The fixer works on it now" + cycle, "the fixer works on it now" + cycle, mergeFixing(f.Fix)
	case f.Fix.State == MergeFixRestart:
		return "The fixer waits for Magnum's restart" + cycle, "the fixer waits for magnum's restart" + cycle, mergeFixing(f.Fix)
	case f.Fix.State == MergeFixQueued:
		return "The fixer waits in line", "the fixer waits in line", mergeFixing(f.Fix)
	case f.Look == MergeLookDue && f.Fix.State != MergeFixUnread && f.Fix.State != MergeFixStale:
		return "The fixer waits in line", "the fixer waits in line", mergeFixing(f.Fix)
	}
	return "", "", ""
}

// mergePosted reports whether magnum's review of the head f's fixer pushed
// is posted: its last review is of the PR's head, which is that push.
func mergePosted(f MergeLineFacts) bool {
	return f.Reviewed && (f.Fix.Head == "" || f.Fix.Head == f.Head)
}

// mergeFixing is the board's word of a loop at work, in line or due:
// "fixing 2/5", "fixing 2" for a cap that is not known or that would not
// fit the tag (MergeShortMax), "fixing" for a loop that has no record yet
// or whose cycle alone would not fit; a first cycle in line counts as the
// first.
func mergeFixing(fix MergeFix) string {
	if fix.Cycle <= 0 && fix.Cap <= 0 {
		return "fixing"
	}
	word := "fixing " + strconv.Itoa(max(fix.Cycle, 1))
	if fix.Cap <= 0 {
		return mergeFit(word, "fixing")
	}
	return mergeFit(word+"/"+strconv.Itoa(fix.Cap), word, "fixing")
}

// mergeBlocks are what blocks f's merge, in the line's order: the author's
// decision (the calls, else a look that says only the author can move the
// PR), the loop's stop (while a problem or a call is left for it and nobody
// works on the PR, idle: a fixer at work, in line or due is who the line
// names, and a stop its record still says is over), the open problems (a
// blocking review that counts none says that it blocks), CI, the approval,
// the conflicts (a draft and a branch behind its base with them), the
// staging deploy; and, when none of these says why a look waits, that it
// waits.
func mergeBlocks(f MergeLineFacts, sha string, idle bool) []mergeBlock {
	var out []mergeBlock
	if b, ok := mergeCallBlock(f); ok {
		out = append(out, b)
	} else if f.Look == MergeLookNeedsYou {
		out = append(out, mergeBlock{public: "the PR waits for the author", lead: "waits for you", then: "it waits for you", short: "needs you"})
	}
	if idle && (f.Problems > 0 || len(f.Calls) > 0) {
		if b, ok := mergeStopBlock(f.Fix); ok {
			out = append(out, b)
		}
	}
	switch {
	case f.Problems > 0:
		out = append(out, mergeSame(count(f.Problems, "problem", "problems")+" to fix", mergeFit(strconv.Itoa(f.Problems)+" to fix", "to fix")))
	case f.Blocking:
		out = append(out, mergeBlock{public: "Magnum's review of `" + sha + "` is blocking", lead: "magnum's review of " + sha + " is blocking",
			then: "magnum's review of " + sha + " is blocking", short: "blocking"})
	}
	switch f.CI {
	case MergeCIFailed:
		out = append(out, mergeBlock{public: "CI failed at `" + sha + "`", lead: "CI failed at " + sha, then: "CI failed at " + sha,
			short: "CI red"})
	case MergeCIRuns:
		out = append(out, mergeBlock{public: "CI runs at `" + sha + "`", lead: "waits for CI: it runs at " + sha,
			then: "CI runs at " + sha, short: "CI runs"})
	case MergeCIMissing:
		out = append(out, mergeBlock{public: "CI has not run at `" + sha + "`", lead: "CI has not run at " + sha,
			then: "CI has not run at " + sha, short: "no CI"})
	}
	switch {
	case f.Decision == "CHANGES_REQUESTED":
		words := decisionWords(f.Decision)
		out = append(out, mergeBlock{public: words, lead: words, then: "a reviewer's change request", short: "changes"})
	case f.Decision != "" && f.Decision != "APPROVED":
		words := decisionWords(f.Decision)
		out = append(out, mergeBlock{public: words, lead: "waits for a reviewer: " + words, then: words, short: "approval"})
	case f.Verdict.Class == NewApproval:
		const words = "GitHub wants a new approval after the last push"
		out = append(out, mergeBlock{public: words, lead: "waits for a reviewer: " + words, then: words, short: "approval"})
	}
	switch {
	case f.Verdict.Class == Conflicts:
		out = append(out, mergeSame("the branch conflicts with its base", "conflicts"))
	case f.Verdict.Class == BlockedUnknown && f.Verdict.Why == DraftWhy:
		out = append(out, mergeSame("the PR is a draft", "draft"))
	case f.Verdict.Class == BlockedUnknown && f.Verdict.Why == BehindWhy:
		out = append(out, mergeSame("the branch is behind its base", "behind"))
	}
	switch f.Staging {
	case MergeStagingFirst:
		out = append(out, mergeBlock{public: "a staging deploy comes before the merge", lead: "waits for you: deploy to a staging before the merge",
			then: "a staging deploy before the merge", short: "deploy"})
	case MergeStagingDeploying, MergeStagingRetrying:
		const words = "a staging deploy of the head is on its way"
		out = append(out, mergeBlock{public: words, lead: "waits for staging: a deploy of the head is on its way", then: words,
			short: string(f.Staging)})
	}
	if len(out) == 0 && f.Look == MergeLookWaits {
		out = append(out, mergeBlock{public: "Magnum waits before it decides on a fix of `" + sha + "`",
			lead: "magnum waits before it decides on a fix of " + sha, then: "magnum waits before it decides on a fix of " + sha, short: "waits"})
	}
	return out
}

// mergeSame is a block said in the same words on every form.
func mergeSame(words, word string) mergeBlock {
	return mergeBlock{public: words, lead: words, then: words, short: word}
}

// mergeYours is a block whose next step is yours alone, said in the same
// words on every form: the local one leads with "waits for you".
func mergeYours(words, word string) mergeBlock {
	return mergeBlock{public: words, lead: "waits for you: " + words, then: words, short: word}
}

// mergeCallBlock is the block of the author's decision: the calls f's loop
// left, counted, with the link of the first thread that has one, and for a
// loop held for them said as its wait; one held with no call that reads
// still waits for the decision, and one held for calls on optional items
// alone (MergeFix.Optional) only while a problem is left. The local form
// quotes the first question.
func mergeCallBlock(f MergeLineFacts) (mergeBlock, bool) {
	n, held := len(f.Calls), f.Fix.State == MergeFixHeld
	if n == 0 {
		if !held || f.Fix.Optional && f.Problems == 0 {
			return mergeBlock{}, false
		}
		const words = "the fix loop waits for the author's decision"
		return mergeBlock{public: words, lead: "waits for you: the fix loop waits for your decision", then: "your decision for the fix loop",
			short: "your call"}, true
	}
	findings, url, question := count(n, "finding", "findings"), "", ""
	for _, c := range f.Calls {
		if url == "" {
			url = c.URL
		}
		if question == "" {
			question = mergeQuestion(c.Question)
		}
	}
	linked := findings
	if url != "" {
		linked = "[" + findings + "](" + url + ")"
	}
	b := mergeBlock{short: "your call", then: "your decision on " + findings, lead: "waits for you: decide " + findings}
	if question != "" {
		b.lead = `waits for you: decide "` + question + `"`
		if n > 1 {
			b.lead += " and " + strconv.Itoa(n-1) + " more"
		}
	}
	switch {
	case held:
		b.public = "the fix loop waits for the author's decision on " + linked
	case n == 1:
		b.public = linked + " waits for the author's decision"
	default:
		b.public = linked + " wait for the author's decision"
	}
	return b, true
}

// mergeQuestion is a call's question as the local form quotes it: on one
// line, its control characters and runs of spaces single spaces, its
// quotes plain, cut at mergeQuestionMax runes.
func mergeQuestion(q string) string {
	q = strings.Join(strings.FieldsFunc(q, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '\u0085' || r == '\u2028' || r == '\u2029' }), " ")
	q = strings.ReplaceAll(q, `"`, "'")
	if r := []rune(q); len(r) > mergeQuestionMax {
		q = strings.TrimSpace(string(r[:mergeQuestionMax-1])) + "…"
	}
	return q
}

// mergeStopBlock is the block of a loop that stopped: at its limit of
// cycles, by the author's stop, on an error, with automatic fixes off or
// paused, at its own end, for want of a fixer, or at the day's cap of
// loops.
func mergeStopBlock(fix MergeFix) (mergeBlock, bool) {
	switch fix.State {
	case MergeFixCapped:
		words, word := "the fix loop stopped at its limit of cycles", "cap"
		if fix.Cap > 0 {
			words = "the fix loop stopped at its limit of " + count(fix.Cap, "cycle", "cycles")
			word = mergeFit("cap "+strconv.Itoa(max(fix.Cycle, fix.Cap))+"/"+strconv.Itoa(fix.Cap), "cap")
		}
		return mergeYours(words, word), true
	case MergeFixStopped:
		return mergeBlock{public: "the author stopped the fix loop", lead: "waits for you: you stopped the fix loop",
			then: "you stopped the fix loop", short: "stopped"}, true
	case MergeFixFailed:
		return mergeYours("the fix loop stopped on an error", "stopped"), true
	case MergeFixOff:
		return mergeYours("automatic fixes are off for this PR", "off"), true
	case MergeFixPaused:
		return mergeSame("automatic fixes are paused", "paused"), true
	case MergeFixEnded:
		return mergeYours("the fix loop ended", "ended"), true
	case MergeFixNoFixer:
		return mergeYours("no fixer can work on this PR", "no fixer"), true
	case MergeFixDailyCap:
		return mergeYours("automatic fixes reached their daily limit of loops", "daily cap"), true
	}
	return mergeBlock{}, false
}

// mergeUnknown is what of f magnum has not read, each as a block of a line
// that is not known yet: a loop whose record does not read or is not
// current, a head it has not reviewed (or whose review's result does not
// read), an automatic fix that has not decided on the head, the head's
// checks, GitHub's review decision, whether GitHub allows the merge (a
// merge state it cannot judge, or a check the judge owes that the CI read
// does not show), the stagings, and whether the head changes a migration a
// staging must take first. A state of the checks or of the staging deploy it
// does not know is unread too, and where none of these says why, a round, a
// loop or a look that is not proven at rest (mergeAtRest) is.
func mergeUnknown(f MergeLineFacts, sha string) []mergeBlock {
	var out []mergeBlock
	add := func(public, local string) {
		out = append(out, mergeBlock{public: public, lead: local, then: local, short: "looking"})
	}
	switch f.Fix.State {
	case MergeFixUnread:
		add("the fix loop's record does not read", "the fix loop's record does not read")
	case MergeFixStale:
		add("the fixer's records are not current", "the fixer's records are not current")
	}
	switch {
	case f.Reviewed:
	case f.ReviewUnread:
		add("Magnum cannot read the result of its review of `"+sha+"`", "magnum cannot read the result of its review of "+sha)
	default:
		add("Magnum has not reviewed `"+sha+"`", "magnum has not reviewed "+sha)
	}
	if f.Look == MergeLookUnknown {
		add("the fixer has not looked at `"+sha+"` yet", "the fixer has not looked at "+sha+" yet")
	}
	owed := f.Verdict.Class == ChecksOwed && (f.CI == MergeCIPassed || f.CI == MergeCINone)
	if owed || !slices.Contains([]MergeCI{MergeCIPassed, MergeCINone, MergeCIFailed, MergeCIRuns, MergeCIMissing}, f.CI) {
		add("Magnum has not read the checks of `"+sha+"`", "magnum has not read the checks of "+sha)
	}
	if f.GateUnread {
		add("Magnum has not read GitHub's review decision yet", "magnum has not read GitHub's review decision yet")
	}
	switch c := f.Verdict.Class; {
	case c.Yours(), c == ChecksOwed, c == NoApproval, c == NewApproval, c == Conflicts:
	case c == BlockedUnknown && (f.Verdict.Why == DraftWhy || f.Verdict.Why == BehindWhy):
	default:
		add("Magnum cannot tell yet whether GitHub allows the merge", "magnum cannot tell yet whether GitHub allows the merge")
	}
	switch f.Staging {
	case MergeStagingNone, MergeStagingFirst, MergeStagingDeploying, MergeStagingRetrying:
	case MergeStagingUnread:
		add("Magnum cannot read the staging environments yet", "magnum cannot read the staging environments yet")
	default: // MergeStagingUnlisted
		add("Magnum cannot tell whether the PR needs a staging deploy first", "magnum cannot tell whether the PR needs a staging deploy first")
	}
	if len(out) == 0 && !mergeAtRest(f) {
		add("Magnum cannot tell whether a review or a fix of `"+sha+"` still comes", "magnum cannot tell whether a review or a fix of "+sha+" still comes")
	}
	return out
}

// mergeClear is what a "yes" says in place of blocks: "no open problems,
// CI passed, approved", with "no checks to pass" for a head without checks
// and "no review required" for a base that requires none. Only a look that
// decided says "no open problems" of everyone's: where none does (no
// automatic fix covers the PR, or its loop stopped), magnum knows of its own
// review alone and says so.
func mergeClear(f MergeLineFacts) string {
	problems, ci, review := "no open problems of Magnum's review", "CI passed", "approved"
	if f.Look == MergeLookIdle {
		problems = "no open problems"
	}
	if f.CI == MergeCINone {
		ci = "no checks to pass"
	}
	if f.Decision == "" {
		review = "no review required"
	}
	return problems + ", " + ci + ", " + review
}

// count is n with its noun: "1 problem", "2 problems".
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

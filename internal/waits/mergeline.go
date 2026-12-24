package waits

import (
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
//	         | "The fixer waits in line" | "Nobody works on it"
//	         | "Magnum's facts of this PR are not current"
//	blocks   = up to three, joined by ", ", in this order: the author's decision, the loop's stop,
//	           open problems, CI, approval, conflicts, the staging deploy
//	optional = "N optional left" | "No optional left"
//
// "yes" needs all of it known and clear (MergeLineOf); a known block says
// "not yet", and anything unread says "not known yet", never "yes"; facts
// that are not current say that alone, in the place of the work. Every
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
// start (due: queued, or a reply its judge has not re-decided), or one in
// flight.
type MergeRound string

// The rounds.
const (
	MergeRoundNone MergeRound = ""
	MergeRoundDue  MergeRound = "due"
	MergeRoundRuns MergeRound = "runs"
)

// MergeFixState is where the PR's fix loop is, as the line says it.
type MergeFixState string

// The fix loop's states. MergeFixNone: no loop, or one that ended with
// nothing to say. MergeFixWorks: its fixer works on the PR now.
// MergeFixPushed: its fixer pushed and the loop waits for magnum's
// re-review. MergeFixQueued: it waits in line (its first cycle, its next
// one, or a start that waits; a paused factory's too, which no fixed field
// tells apart). MergeFixHeld: it stopped for the author's decision.
// MergeFixCapped: it stopped at its limit of cycles. MergeFixStopped: the
// author stopped it. MergeFixFailed: it stopped on an error. MergeFixOff:
// automatic fixes are off for the PR.
const (
	MergeFixNone    MergeFixState = ""
	MergeFixWorks   MergeFixState = "works"
	MergeFixPushed  MergeFixState = "pushed"
	MergeFixQueued  MergeFixState = "queued"
	MergeFixHeld    MergeFixState = "held"
	MergeFixCapped  MergeFixState = "capped"
	MergeFixStopped MergeFixState = "stopped"
	MergeFixFailed  MergeFixState = "failed"
	MergeFixOff     MergeFixState = "off"
)

// MergeFix is the PR's fix loop: its state, its cycle of at most Cap (0:
// not known) and, for MergeFixPushed, the head its fixer pushed ("": the
// PR's head).
type MergeFix struct {
	State      MergeFixState
	Cycle, Cap int
	Head       string
}

// MergeCall is a call the fix loop left the author: the link of its thread
// ("" when not known) and the fixer's question in one sentence ("" for
// none), which only the local form shows.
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
// tell whether a deploy comes first.
const (
	MergeStagingNone      MergeStaging = ""
	MergeStagingFirst     MergeStaging = "first"
	MergeStagingDeploying MergeStaging = "deploying"
	MergeStagingRetrying  MergeStaging = "retrying"
	MergeStagingUnread    MergeStaging = "unread"
)

// MergeLineFacts are what MergeLineOf decides from: the PR's head; whether
// magnum's last review is of it, with a result that reads (Reviewed); the
// review round of the head (Round); the fix loop (Fix); the open P0 to P2
// the last review recorded beyond the calls (Problems) and its optional
// items (Optional: the P3s, new or still open, and the simplifications, the
// number the status comment's posted line says); the calls the loop left
// the author (Calls); the required checks at the head (CI); GitHub's review
// decision (Decision: APPROVED, REVIEW_REQUIRED, CHANGES_REQUESTED, "" when
// the base requires no review) and the merge judge's verdict over the same
// facts (Verdict); the staging deploy before the merge (Staging); and
// whether all of it was read (Fresh: false when the registry, the factory's
// registry or a loop's record did not read).
type MergeLineFacts struct {
	Head     string
	Reviewed bool
	Round    MergeRound
	Fix      MergeFix
	Problems int
	Optional int
	Calls    []MergeCall
	CI       MergeCI
	Decision string
	Verdict  MergeVerdict
	Staging  MergeStaging
	Fresh    bool
}

// MergeLine is the merge line in its forms: the answer, GitHub's form
// (Public, markdown, in the third person), the long local form (Local, in
// the second person, for the board's card and `magnum status`), the
// board's word (Short: "yes", "review", "fixing 2/5", "your call", "cap
// 5/5", "stopped", "off", "2 to fix", "CI red", "CI runs", "no CI",
// "approval", "changes", "conflicts", "draft", "behind", "deploy",
// "deploying", "retrying", "looking"): the longest fits the board's
// narrowest title column beside "merge: ".
type MergeLine struct {
	Answer MergeAnswer
	Public string
	Local  string
	Short  string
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

// MergeLineOf is the merge line of f. "yes" needs all of these: the head
// reviewed, no round in flight or due, no loop at work or in line, no call
// open, no P0 to P2 open, the checks passed (or none to pass), the merge
// the author's by the merge judge, no staging deploy first, and fresh
// facts. While magnum reviews the head, or waits to, the line names no
// block and no optional count: that review says them. A loop that stopped
// (its cap, the author's stop, an error, fixes off) is named only while a
// problem or a call is left for it. Facts that are not fresh say nothing of
// the PR: the line is not known yet, and names neither who works on it nor
// a block, which may be over.
func MergeLineOf(f MergeLineFacts) MergeLine {
	if !f.Fresh {
		return MergeLine{Answer: MergeNotKnown, Public: "**Merge:** not known yet. Magnum's facts of this PR are not current.",
			Local: "merge: not known yet · magnum's facts of this PR are not current", Short: "looking"}
	}
	sha := short(f.Head)
	work, localWork, workShort := mergeWork(f, sha)
	reviewing := f.Round != MergeRoundNone || f.Fix.State == MergeFixPushed
	var blocks, unknown []mergeBlock
	if !reviewing {
		blocks, unknown = mergeBlocks(f, sha), mergeUnknown(f, sha)
	}
	out := MergeLine{Answer: MergeYes}
	switch {
	case work != "" || len(blocks) > 0:
		out.Answer = MergeNotYet
	case len(unknown) > 0:
		out.Answer, blocks = MergeNotKnown, unknown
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
		work, out.Short = "Nobody works on it", "yes"
		passed := mergeClear(f)
		public = []string{passed}
		local = append(local, "nobody works on it", passed)
	case out.Answer == MergeNotKnown:
		work, out.Short = "Nobody works on it", "looking"
		local = append(local, "nobody works on it", joinThen(blocks))
	default:
		work, out.Short = "Nobody works on it", blocks[0].short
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
	case f.Fix.State == MergeFixPushed:
		return "The fixer pushed `" + pushed + "` and Magnum's review of it waits in line" + cycle,
			"the fixer pushed " + pushed + " and magnum's review of it waits in line" + cycle, "review"
	case f.Round == MergeRoundRuns:
		return "Magnum reviews `" + sha + "` now", "magnum reviews " + sha + " now", "review"
	case f.Round == MergeRoundDue:
		return "Magnum's review of `" + sha + "` waits in line", "magnum's review of " + sha + " waits in line", "review"
	case f.Fix.State == MergeFixWorks:
		return "The fixer works on it now" + cycle, "the fixer works on it now" + cycle, mergeFixing(f.Fix)
	case f.Fix.State == MergeFixQueued:
		return "The fixer waits in line", "the fixer waits in line", mergeFixing(f.Fix)
	}
	return "", "", ""
}

// mergeFixing is the board's word of a loop at work or in line: "fixing
// 2/5", "fixing 2" for a cap that is not known; a first cycle in line
// counts as the first.
func mergeFixing(fix MergeFix) string {
	word := "fixing " + strconv.Itoa(max(fix.Cycle, 1))
	if fix.Cap > 0 {
		word += "/" + strconv.Itoa(fix.Cap)
	}
	return word
}

// mergeBlocks are what blocks f's merge, in the line's order: the author's
// decision, the loop's stop, the open problems, CI, the approval, the
// conflicts (a draft and a branch behind its base with them), the staging
// deploy.
func mergeBlocks(f MergeLineFacts, sha string) []mergeBlock {
	var out []mergeBlock
	if b, ok := mergeCallBlock(f); ok {
		out = append(out, b)
	}
	if f.Problems > 0 || len(f.Calls) > 0 {
		if b, ok := mergeStopBlock(f.Fix); ok {
			out = append(out, b)
		}
	}
	if f.Problems > 0 {
		out = append(out, mergeSame(count(f.Problems, "problem", "problems")+" to fix", strconv.Itoa(f.Problems)+" to fix"))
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
// still waits for the decision. The local form quotes the first question.
func mergeCallBlock(f MergeLineFacts) (mergeBlock, bool) {
	n, held := len(f.Calls), f.Fix.State == MergeFixHeld
	if n == 0 {
		if !held {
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
// cycles, by the author's stop, on an error, or with automatic fixes off.
func mergeStopBlock(fix MergeFix) (mergeBlock, bool) {
	switch fix.State {
	case MergeFixCapped:
		words, word := "the fix loop stopped at its limit of cycles", "cap"
		if fix.Cap > 0 {
			words = "the fix loop stopped at its limit of " + count(fix.Cap, "cycle", "cycles")
			word = "cap " + strconv.Itoa(max(fix.Cycle, fix.Cap)) + "/" + strconv.Itoa(fix.Cap)
		}
		return mergeYours(words, word), true
	case MergeFixStopped:
		return mergeBlock{public: "the author stopped the fix loop", lead: "waits for you: you stopped the fix loop",
			then: "you stopped the fix loop", short: "stopped"}, true
	case MergeFixFailed:
		return mergeYours("the fix loop stopped on an error", "stopped"), true
	case MergeFixOff:
		return mergeYours("automatic fixes are off for this PR", "off"), true
	}
	return mergeBlock{}, false
}

// mergeUnknown is what of f magnum has not read, each as a block of a line
// that is not known yet: a head it has not reviewed, the head's checks,
// whether GitHub allows the merge (a merge state it cannot judge, or a
// check the judge owes that the CI read does not show) and the stagings.
func mergeUnknown(f MergeLineFacts, sha string) []mergeBlock {
	var out []mergeBlock
	add := func(public, local string) {
		out = append(out, mergeBlock{public: public, lead: local, then: local, short: "looking"})
	}
	if !f.Reviewed {
		add("Magnum has not reviewed `"+sha+"`", "magnum has not reviewed "+sha)
	}
	if f.CI == MergeCIUnknown || (f.Verdict.Class == ChecksOwed && (f.CI == MergeCIPassed || f.CI == MergeCINone)) {
		add("Magnum has not read the checks of `"+sha+"`", "magnum has not read the checks of "+sha)
	}
	switch c := f.Verdict.Class; {
	case c.Yours(), c == ChecksOwed, c == NoApproval, c == NewApproval, c == Conflicts:
	case c == BlockedUnknown && (f.Verdict.Why == DraftWhy || f.Verdict.Why == BehindWhy):
	default:
		add("Magnum cannot tell yet whether GitHub allows the merge", "magnum cannot tell yet whether GitHub allows the merge")
	}
	if f.Staging == MergeStagingUnread {
		add("Magnum cannot read the staging environments yet", "magnum cannot read the staging environments yet")
	}
	return out
}

// mergeClear is what a "yes" says in place of blocks: "no open problems,
// CI passed, approved", with "no checks to pass" for a head without checks
// and "no review required" for a base that requires none.
func mergeClear(f MergeLineFacts) string {
	ci, review := "CI passed", "approved"
	if f.CI == MergeCINone {
		ci = "no checks to pass"
	}
	if f.Decision == "" {
		review = "no review required"
	}
	return "no open problems, " + ci + ", " + review
}

// count is n with its noun: "1 problem", "2 problems".
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

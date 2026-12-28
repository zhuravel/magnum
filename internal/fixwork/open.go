package fixwork

// DecideOpen is autofix = "open"'s decision, a pure function of the facts
// the engine's look gathered (Facts). The first of these rules that
// applies wins:
//
//  1. a PR the look does not cover (a draft, a fork, fix off, a muted PR, a
//     watch that leaves own PRs out, a baseline or ineligible PR) is off;
//  2. a PR that needs attention needs you, unless its attention is the
//     fixer's decision calls alone and the whole read shows your decision
//     in each one's thread (decided, fix_decide.go): the decisions are work;
//     or unless the calls you did not decide, each in another reviewer's
//     thread, wait beside other work (Calls, beside.go): the rules below
//     then decide without their threads, and a loop's start on that work,
//     what holds it (the day's cap of loops among them) or a loop that runs
//     beside the calls stands, naming them; or unless the attention is the
//     look's own raise of people's items (RaiseAside), which wait beside
//     other work the same way; or unless the attention is the
//     end of a fix loop held for you and a person's review work no loop was
//     handed is open, while nothing that loop left (Left: a local review's
//     finding, the description magnum's review does not ask for) is handed
//     to a new loop's fixer again (left.go): the rules below then decide
//     without the attention, and a loop's start on the work or what holds
//     it stands, naming what the held loop left; any other verdict is this
//     rule's, and names the person's review work open behind the attention
//     (Behind, which the factory's heartbeat asks you about);
//  3. a running fix loop is fixing; a held one waits; an unreadable one
//     needs you (`magnum abort` clears it);
//  4. a stalemate needs you;
//  5. magnum's review of the head waits, without a cap, until
//     magnum_late_after past the time its round was due (counted from the
//     end of each `magnum pause` and [daemon] quiet_hours window that began
//     before it was late, and never late inside one), when it needs you;
//     in a manual repository (Facts.Manual), where no round of magnum's
//     comes by itself, only a round of the head that is queued or running
//     (you asked for it, or a review request did) is waited for, and it is
//     never late, and no review of magnum's at the head needs you for
//     nothing: the other reviewers' items are the work (an older head's
//     review is none: magnum's threads are no item there, the look's facts
//     leave them out);
//  6. replies magnum has not re-decided wait, but in a manual repository;
//  7. without a whole read of GitHub since the PR changed, or while the
//     poll of its watch is behind (the PR's row may be old), it is unknown,
//     or waits for the GitHub budget; a read GitHub cut short needs you;
//  8. a handed item still open needs you: a person's, magnum's, a conflict,
//     a bot's thread, a finding the fixer skipped without a word, a thread
//     a fixer resolved with no answer, a thread with two fixer replies that
//     the reviewer answered again (a bot's receipt or note is seen and
//     drops out), unless every one of them is a person's and rule 9 has
//     work to start on: the person's items then wait, listed and named in
//     the verdict's words, while the loop works on the rest (its fixer
//     leaves them alone: FixState.Waits) and while that work waits for its
//     start, but at the daily cap they need you. A person's change request
//     made once one of their items waited for you counts as handed (their
//     pushback), and an item whose reviewer approved the PR after its
//     latest word waits for no one (fix_open_needs.go);
//  9. work (an item never handed, magnum's review no loop worked on) starts
//     a loop once settle allows, a person's handed items waiting or not:
//     never on magnum's rebuttals alone with no review work, at most
//     autofix_max_loops a day (but for the merge of the base alone, on a
//     conflict of the head with it: once a head, FreeConflict), never
//     under `magnum pause` or inside
//     [daemon] quiet_hours (the work waits for their end, spending no
//     start), never within hands_off_after_push of the operator's own push;
//     your stop of a loop and the day's cap name a person's review work
//     they hold (Behind, which the factory's heartbeat asks you about);
//  10. a head the reviewers have not settled on waits;
//  11. red required CI starts a CI fix on rule 9's terms where the failed
//     check passes on the base (ci_fix.go: findings first, at most 3 a PR,
//     none at a head a CI fix tried already, never one that changes its CI
//     config, once a required check no longer runs) and needs you
//     otherwise, with why; pending required CI waits; a required
//     check with no run at a head whose checks magnum read whole, where
//     GitHub requires it on the PR's base or the repository sets
//     ci_dispatch, waits while a check of the head runs and until
//     settle_max after the push, and then needs you (it did not run: a
//     workflow that runs only when the PR opens), never green; a merge
//     with the base the look could not check is unknown;
//  12. otherwise the PR is idle: nothing open at its head. It says whether
//     the merge is the operator's (OpenMergeIsYours: approved, or a base
//     that requires no review, and the merge judge, waits.JudgeMerge over
//     Facts.Merge, says the operator can merge: GitHub allows it, or
//     blocks it and the operator can merge past the block), else why not
//     in the judge's words, and names the operator's optional calls
//     still open (P3 author's calls a fixer left them, fix_optional.go),
//     which are never work and hold nothing. A migration that must go to a
//     staging before the merge keeps it idle: the screens put that deploy
//     first on their wait on the merge (StagingFirst), from the registry.
//
// Unknown is never idle.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/waits"
)

// Facts are what DecideOpen decides from, all gathered by the look:
// the time, the PR, why it is off ("" = the look covers it), its attention
// kind while it needs attention, its loop's row (FixBad: one that does not
// parse) and a held fix (why it is held, HeldFix.Why, or HeldRestart), the
// links of its stalemate, magnum's last review that stands at the head
// (nil: none), its pending replies, the read of GitHub (Whole: one since
// the PR changed; Failed: the last read failed; Low: the GitHub budget is
// below the floor; PollStale: the watch's poll is behind (pollBehind);
// Cut: what the read lacked), the items, the ledger, the settle's keys,
// CI, the approval and the commits after it, the base whose merge with
// the head could not be checked, and `magnum pause`.
type Facts struct {
	Now       time.Time
	PR        store.PR
	Off       string
	Attention string
	Fix       *FixState
	FixBad    bool
	Held      string
	// HeldWhy is what a queued fix of the factory's waits for (Held
	// HeldQueued): "when one of 2 fix loops is free (…)"; "" when nothing
	// holds it.
	HeldWhy   string
	Stalemate []string
	Sum       *store.ReviewSummary
	// NoResult is the run of the head's last review of magnum's when it
	// was posted but stored no result (store.PostedNoResult), so no review
	// stands at the head (Sum nil); "" otherwise.
	NoResult string
	// Unjudged are the links of magnum's optional findings at the head that
	// nobody answered and no verdict could be had for: rule 12's words name
	// them.
	Unjudged   []string
	Pending    int
	Raised     bool // the look's own raise holds it (Ledger.RaisedHere), not a loop's or a round's Needs you
	Whole      bool
	Failed     bool
	Low        bool
	PollStale  bool
	Cut        []string
	Items      []Item
	Ledger     Ledger
	Settle     Settle
	CI         OpenCI
	Approved   string
	AfterCount int
	// MergeUnchecked is the base whose merge with the head the look's last
	// check could not check ("" = checked, or not looked at this head).
	MergeUnchecked string
	// Pause is `magnum pause`'s words ("" = none: userPause), and
	// PauseUntil its end (zero: until `magnum resume`); Pauses are the
	// pauses that ended (openPauses), oldest first.
	Pause      string
	PauseUntil time.Time
	Pauses     []Hold
	// CIWorkflow is [[repo]] ci_dispatch where a required check did not
	// run at the head ("" = magnum starts none), and CIStart the look's
	// start of it at the head (zero: none; fix_open_ci.go).
	CIWorkflow string
	CIStart    CIStart
	// CIRerun is the look's read of the runs at the head and its re-run of
	// the one that started no job, where a required check did not run at
	// the head (zero: none; ci_rerun.go).
	CIRerun CIRerun
	// CILow: the identity [[repo]] ci_dispatch_as names, which starts
	// CIWorkflow, is below the GitHub budget floor (Low is the poll
	// identity's).
	CILow bool
	// Decided: the attention is the fixer's decision calls alone, and the
	// whole read shows your decision in each one's thread (callsDecided),
	// so it stops no start (rule 2).
	Decided bool
	// Calls are the fixer's decision calls of the attention, each in
	// another reviewer's thread, that the whole read shows you have not
	// decided, when the attention is those calls alone (CallsBeside): they
	// wait beside a loop on other work (rule 2), which the engine carries
	// them through to its end.
	Calls []attention.FixCall
	// RaiseAside: the attention is the look's own raise of what loops left
	// (Raised), with no call beside it but Calls and those you decided: the
	// raised items wait beside a loop on other work as Calls do (rule 2; the
	// factory's look sets it).
	RaiseAside bool
	// Left is what the fix loop held for you left (its calls and entries,
	// as its record carries them), when the attention is that loop's end
	// (the factory's look sets it; magnum's own look never does): beside a
	// person's review work no loop was handed it waits aside of a loop on
	// that work, which carries it to its end (rule 2, decideLeft, left.go).
	Left []FixCarry
	// Optional are the operator's optional calls the whole read shows open
	// (openOptional, fix_optional.go): no work, and named at the merge;
	// OptionalP3 counts them against Sum's P3s (OptionalSplit).
	Optional   []OptionalCall
	OptionalP3 P3Calls
	// Described: magnum's review that stands at the head has a
	// `Description: ✗` line (reviewDescribes), which is review work.
	Described bool
	// CIFix is what the look knows of a CI fix of the head's failed
	// required checks (ci_fix.go; zero: nothing).
	CIFix CIFixFacts
	// Manual: the PR's repository is in its watch's manual_repos, where
	// magnum reviews a PR only when you ask (the factory's look sets it;
	// the engine's never does): rules 5 and 6 wait only for a round of the
	// head that is queued or running (manualDue), never late, and no
	// review of magnum's at the head (Sum nil) needs you for nothing.
	Manual bool
	// Ref is the PR as magnum's commands name it (owner/name#N; the
	// factory's look sets it), which words that send you to a command name
	// (a manual repository's red CI: `magnum review <Ref>`); "" names none.
	Ref string
	// Merge are the facts of the PR's merge that GitHub's review gate does
	// not tell (GitHub's merge state, the approvals, the checks at the head,
	// the branch rules and whether you can merge past GitHub's block, as
	// magnum's poll recorded them: engine.ReadMergeFacts); rule 12 judges
	// them (OpenMerge), taking the decision, the head and the draft from
	// PR. Zero facts are an earlier build's: no merge state, so the review
	// decision alone decides, as before.
	Merge waits.MergeFacts
}

// Settle are the [pipeline] keys of autofix = "open".
type Settle struct {
	Quiet, Max, Late, HandsOff time.Duration
	Checks                     []string
	MaxLoops                   int
	// QuietHours is [daemon] quiet_hours ("" = none).
	QuietHours string
}

// OpenCI is what the head's required checks say (openCIOf): what failed
// ("required check rspec", "required workflow CI", "CI" for the rollup;
// "" for nothing), whether one still runs or the rollup has not started
// (beside a failure too), the required entries that name no run on the
// head (Missing: whose checks magnum read whole, openMissingCI), and,
// beside those, whether a check of the head has not finished (Running: a
// job GitHub creates only once the jobs it needs end has no run until
// then); the failed required checks a CI fix may fix (FailedRuns, ci_fix.go;
// none for the rollup's failure) and how a run of magnum's ended where it
// decided the failure (How, ciShape3).
type OpenCI struct {
	Failed     string
	Pending    bool
	Missing    []string
	Running    bool
	FailedRuns []CIFailedCheck
	How        string
}

// Hold is a span that held a round nobody forced: a `magnum pause`
// that ended, or a window of [daemon] quiet_hours.
type Hold struct{ From, To time.Time }

// DecideOpen decides the verdict of f's PR by the rules of this file's
// comment, and returns it with the work a loop would start on (only for
// the fixing verdict of rule 9, a start) and what needs the operator.
func DecideOpen(f Facts) (OpenVerdict, []Item, []Item) {
	v := OpenVerdict{Head: f.PR.HeadSHA, At: f.Now, ReadAt: f.Ledger.Read.At, Approved: f.Approved, AfterApproval: f.AfterCount}
	if v.Approved == "" {
		v.AfterApproval = 0
	}
	v.Counted = countOpen(f)
	if f.Off != "" {
		v.Off = f.Off
		v.Verdict, v.Why = OpenOff, offWords(f.Off)
		return v, nil, nil
	}
	if f.Attention != "" && !f.Decided { // rule 2
		if bv, work, needs, ok := decideBeside(f, v); ok {
			return bv, work, needs
		}
		if bv, work, needs, ok := decideLeft(f, v); ok { // left.go: a person's review starts beside what a held loop left
			return bv, work, needs
		}
		work, needs := openWorkOf(f)
		v.Open, v.Needs = len(work)+len(needs), openNeeds(needs)
		v.Verdict, v.Why, v.Aside = OpenNeedsYou, AttentionWhy(f.Attention), asideAlone(f, v)
		holdBehind(&v, work, BehindAttention) // a person's review work waits behind the attention
		return v, nil, needs
	}
	v, work, needs, _ := decideOn(f, v)
	return v, work, needs
}

// countOpen counts what is open on f's PR (OpenCount), by the ledger as the
// rules read it (SortOpen) and whatever verdict they come to; nil where the
// items are not known: no whole read of GitHub since the PR changed, a
// failed or a cut one, or a poll that is behind.
func countOpen(f Facts) *OpenCount {
	if !f.Whole || f.Failed || f.PollStale || len(f.Cut) > 0 {
		return nil
	}
	c := &OpenCount{Outside: f.Ledger.Read.Outside}
	if f.Sum != nil {
		c.Magnum = f.Sum.Counts[0] + f.Sum.Counts[1] + f.Sum.Counts[2] + f.Sum.OpenProblems()
	}
	threads := slices.Clone(f.Stalemate) // magnum's, where it stopped arguing
	work, needs := SortOpen(f.Items, f.Ledger)
	for _, it := range slices.Concat(work, needs) {
		switch {
		case it.Class == ClassPerson || it.Class == ClassBot:
			c.Others++
			c.URL = cmp.Or(c.URL, it.URL)
		case it.Kind == ItemConflict:
			c.Conflict = true
		case it.Kind == ItemMagnum && !slices.Contains(threads, it.URL):
			threads = append(threads, it.URL)
		}
	}
	c.Magnum += len(threads)
	return c
}

// AttentionWhy is rule 2's words for a PR whose attention of kind needs
// you: "needs your attention (fix)".
func AttentionWhy(kind string) string { return "needs your attention (" + kind + ")" }

// What decideOn's verdict is on, for a loop beside the fixer's calls
// (decideBeside): a fix loop that runs (onLoop), a loop's start on work or
// what holds it (onWork, decideWork), a CI fix's (onCI), or none of these
// (onNothing).
const (
	onNothing = iota
	onLoop
	onWork
	onCI
)

// decideBeside is rule 2's verdict on a PR whose attention is the fixer's
// calls alone, each in another reviewer's thread, that wait for you
// (f.Calls, beside.go), or the look's own raise of what loops left
// (f.RaiseAside: its items are needs, which rule 9 starts beside while they
// are a person's): the rules after it decide without them (their
// threads are neither work nor needs: withoutCalls), and their verdict
// stands when it is on a loop's start on work or what holds it (the day's
// cap of loops among them: the work and the calls need you then), or on a
// loop that runs beside the calls (besideLoop), with the calls named in
// its words and listed among its needs. ok is false for any other verdict
// (no work, a CI fix, what rule 8 raises, a stalemate, magnum's replies),
// which leaves rule 2's. v is DecideOpen's verdict so far.
func decideBeside(f Facts, v OpenVerdict) (OpenVerdict, []Item, []Item, bool) {
	if len(f.Calls) == 0 && !f.RaiseAside {
		return v, nil, nil, false
	}
	g := withoutAttention(f)
	bv, work, needs, on := decideOn(g, v)
	open, _ := openWorkOf(g)
	switch {
	case on == onWork:
	case on == onLoop && besideLoop(f.Fix, f.Calls) && (!f.RaiseAside || besideRaise(f.Fix, f.Ledger.Raised, open)):
	default:
		return v, nil, nil, false
	}
	if len(f.Calls) == 0 {
		return bv, work, needs, true
	}
	bv.Open += len(f.Calls)
	for _, c := range f.Calls {
		bv.Needs = append(bv.Needs, OpenNeed{Kind: ItemThread, Reason: ReasonThread, URL: c.URL})
	}
	bv.Why += "; " + callsWaitWords(f.Calls)
	return bv, work, needs, true
}

// withoutAttention is f as the rules after rule 2 read it beside what waits
// for you: no attention, and no item of the calls' threads.
func withoutAttention(f Facts) Facts {
	f.Attention, f.Items = "", withoutCalls(f.Items, f.Calls)
	return f
}

// asideAlone reports whether what waits for you aside (the calls, the items
// the look raised) is all that is open on f's PR: without it the PR would
// be idle (rule 12). An optional finding judged worth a fix may then become
// work, as on an idle PR (the factory's canPolish).
func asideAlone(f Facts, v OpenVerdict) bool {
	if len(f.Calls) == 0 && !f.RaiseAside {
		return false
	}
	g := withoutAttention(f)
	_, needs := openWorkOf(g)
	if !personsAlone(needs) {
		return false
	}
	g.Items = slices.DeleteFunc(slices.Clone(g.Items), func(it Item) bool {
		return slices.ContainsFunc(needs, func(n Item) bool { return n.Key == it.Key })
	})
	rest, _, _, _ := decideOn(g, v)
	return rest.Verdict == OpenIdle
}

// decideOn is DecideOpen's verdict by the rules after rule 2, v as
// DecideOpen made it so far, with what the verdict is on (onLoop, onWork,
// onCI or onNothing).
func decideOn(f Facts, v OpenVerdict) (OpenVerdict, []Item, []Item, int) {
	work, needs := openWorkOf(f)
	v.Open = len(work) + len(needs)
	v.Needs = openNeeds(needs)
	switch {
	case f.FixBad:
		v.Verdict, v.Why = OpenNeedsYou, fmt.Sprintf("the fix row of #%d cannot be read: `magnum abort` clears it", f.PR.Number)
		return v, nil, needs, onNothing
	case f.Fix != nil && f.Fix.Starting: // the factory's loop has not sent its first turn: it waits to start, and nobody fixes
		v.Verdict, v.Why = OpenWaits, StartingCycle(f.Fix.StartWait, f.Fix.Cycle, f.Fix.Cap)
		return v, nil, needs, onLoop
	case f.Fix != nil:
		v.Verdict, v.Why = OpenFixing, fixingWords(f)
		return v, nil, needs, onLoop
	}
	return decideAfterLoop(f, v, work, needs)
}

// fixingWords are rule 3's words on the fix loop that runs (f.Fix).
func fixingWords(f Facts) string {
	switch st := f.Fix; {
	case st.Phase == FixPhaseReviewing && st.Mode == FixModeCI:
		return "fixing, re-review of " + textx.ShortSHA(st.Head) + " (the CI fix's push)"
	case st.Phase == FixPhaseReviewing:
		return "fixing, re-review of " + textx.ShortSHA(st.Head)
	case st.Confirm != nil: // fix_confirm.go: GitHub does not answer the settle
		return "fixing, " + st.Confirming()
	case st.Mode == FixModeCI:
		return ciRunning(f)
	}
	return fmt.Sprintf("fixing, cycle %d of %d", f.Fix.Cycle, f.Fix.Cap)
}

// decideAfterLoop is decideOn's verdict on a PR with no loop's row (a held
// fix, rules 4 to 12), work and needs openWorkOf's; on is onWork for a
// verdict of decideWork's but magnum's replies alone (rule 9), and
// onNothing otherwise.
func decideAfterLoop(f Facts, v OpenVerdict, work, needs []Item) (OpenVerdict, []Item, []Item, int) {
	short := textx.ShortSHA(f.PR.HeadSHA)
	say := func(verdict, why string) OpenVerdict {
		v.Verdict, v.Why = verdict, why
		return v
	}
	switch {
	case f.Held == HeldBudget:
		return say(OpenWaits, "a fix waits for the GitHub budget"), nil, needs, onNothing
	case f.Held == HeldPause:
		return say(OpenWaits, "a fix waits for the fixer's pause to end"), nil, needs, onNothing
	case f.Held == HeldQueued: // the factory's queued fix, in the words of what it waits for
		return say(OpenWaits, QueuedFixWords+cmp.Or(f.HeldWhy, QueuedFixNextTick)), nil, needs, onNothing
	case f.Held != "":
		return say(OpenWaits, "a fix waits for the restart"), nil, needs, onNothing
	}
	if len(f.Stalemate) > 0 {
		v.Needs = append(v.Needs, linkNeeds("thread", ReasonThread, f.Stalemate)...)
		return say(OpenNeedsYou, fmt.Sprintf("magnum stopped arguing in %s", textx.Count(len(f.Stalemate), "thread", "threads"))), nil, needs, onNothing
	}
	if why, late, until := MagnumDue(f); why != "" {
		if late {
			v.Needs = append(v.Needs, OpenNeed{Kind: "magnum_late", Reason: ReasonMagnumLate, URL: f.PR.URL})
			v.Late = true
			return say(OpenNeedsYou, why), nil, needs, onNothing
		}
		v.Until = until
		return say(OpenWaits, why), nil, needs, onNothing
	}
	if f.Sum == nil && !f.Manual && f.NoResult != "" {
		if ask, wait := noResultWait(f); wait {
			v.ReReview = ask
			return say(OpenWaits, "magnum re-reviews "+short+": its posted review of it carries no result"), nil, needs, onNothing
		}
	}
	if f.Sum == nil && !f.Manual { // a manual repository's other reviewers wait for no review of magnum's
		v.Needs = append(v.Needs, OpenNeed{Kind: "magnum", Reason: ReasonNoReview, URL: f.PR.URL})
		return say(OpenNeedsYou, "no review of magnum's stands at "+short+": `magnum review` reviews it"), nil, needs, onNothing
	}
	if f.Pending > 0 && !f.Manual { // no reply round of magnum's comes by itself in a manual repository
		return say(OpenWaits, "magnum re-decides "+textx.Count(f.Pending, "reply", "replies")), nil, needs, onNothing
	}
	switch {
	case len(f.Cut) > 0:
		return say(OpenNeedsYou, "GitHub cut the read short ("+strings.Join(f.Cut, ", ")+"): answer the open items by hand"), nil, needs, onNothing
	case f.Low && (!f.Whole || f.Failed || f.PollStale):
		return say(OpenWaits, "GitHub budget: reading the PR waits for it"), nil, needs, onNothing
	case f.PollStale:
		return say(OpenUnknown, "the poll of GitHub is behind: the PR's row may be old"), nil, needs, onNothing
	case f.Failed:
		return say(OpenUnknown, "reading GitHub failed; trying again shortly"), nil, needs, onNothing
	case !f.Whole:
		return say(OpenUnknown, "reading GitHub"), nil, needs, onNothing
	}
	onlyRebuttals := len(work) > 0 && !slices.ContainsFunc(work, func(it Item) bool { return it.Kind != ItemMagnum }) &&
		(f.Sum == nil || !ReviewWork(*f.Sum, f.OptionalP3, f.Described)) // no review (Manual): none of its work
	if len(needs) > 0 && (len(work) == 0 || onlyRebuttals || !personsAlone(needs)) { // rule 8; a person's items alone wait beside work (rule 9)
		v.Leftovers = true
		return say(OpenNeedsYou, needsWords(needs)), nil, needs, onNothing
	}
	settled, until := settleDone(f)
	if len(work) > 0 {
		return decideWork(f, v, work, needs, onlyRebuttals, settled, until)
	}
	if !settled {
		v.Until = until
		return say(OpenWaits, "settling until "+WaitClock(until, f.Now)+": a reviewer can still be at work"), nil, needs, onNothing
	}
	switch {
	case f.CI.Failed != "": // ci_fix.go: no CI fix starts now
		c := ciFixSay(f, short)
		if c.verdict == OpenNeedsYou {
			v.Needs = append(v.Needs, OpenNeed{Kind: "ci", Reason: c.reason, URL: f.PR.URL})
		}
		v.Until, v.ReadCIBase, v.RecheckCIRead = c.until, c.readBase, c.recheck
		return say(c.verdict, c.why), nil, needs, onNothing
	case len(f.CI.Missing) > 0:
		return openMissingCI(f, v), nil, needs, onNothing
	case f.CI.Pending:
		return say(OpenWaits, "CI at "+short+ciAfter(f)), nil, needs, onNothing
	case f.MergeUnchecked != "":
		return say(OpenUnknown, "the merge with "+f.MergeUnchecked+" could not be checked; trying again shortly"), nil, needs, onNothing
	}
	why, optional := idleWords(f, short)
	v.Optional = optional
	return say(OpenIdle, why), nil, nil, onNothing
}

// openWorkOf sorts f's items into work and needs (SortOpen), none of
// either while the items are not known (no whole read, a failed one, or
// one GitHub cut short); red required CI is work once nothing else is
// open (CIWorkOf).
func openWorkOf(f Facts) (work, needs []Item) {
	work, needs = SortOpen(f.Items, f.Ledger)
	if !f.Whole || f.Failed || len(f.Cut) > 0 { // the items are not known: none counts
		work, needs = nil, nil
	} else if it, ok := CIWorkOf(f, work, needs); ok { // ci_fix.go: red required CI is work once nothing else is open
		work = append(work, it)
	}
	return work, needs
}

// decideWork is DecideOpen's verdict on open work, v as DecideOpen made it
// so far (rule 9 and what holds its start, in this order): magnum's
// replies alone wait for your answer, then your stop, the backoff after
// failed starts, the day's cap of loops (not on a conflict of the head
// with its base alone, once a head: FreeConflict), `magnum
// pause`, quiet hours, the hands off after your push and the settle
// (settled and until are settleDone's) hold the start; else a CI fix or a
// loop starts on work. A person's handed items (needs) wait beside the
// work, named in the words of each wait and of the loop's start. on is
// onCI for a CI fix's verdict, onNothing for magnum's replies alone, and
// onWork otherwise.
func decideWork(f Facts, v OpenVerdict, work, needs []Item, onlyRebuttals, settled bool, until time.Time) (OpenVerdict, []Item, []Item, int) {
	head := f.PR.HeadSHA
	short := textx.ShortSHA(head)
	say := func(verdict, why string) OpenVerdict {
		v.Verdict, v.Why = verdict, why
		return v
	}
	v.NoFixer = f.Ledger.WaitNoFixer // the last refusal stands until the next try of a start, also while a wait below holds it
	ww, ci, on := WorkWords(work), len(work) == 1 && work[0].Kind == ItemCI, onWork
	if ci {
		ww, on = ciWorkWords(f), onCI
	}
	handsOff := f.PR.HeadChangedAt.Add(f.Settle.HandsOff)
	quietEnd, quiet := quietHoursNow(f.Settle.QuietHours, f.Now)
	// waiting names a person's handed items beside the work, which wait
	// for the loop the work starts (rule 8's exception), as long as the
	// work itself waits too: raised now, they would hold the PR and no
	// loop would start on it.
	waiting := func(why string) string {
		if len(needs) == 0 {
			return why
		}
		return why + "; " + textx.Count(len(needs), "item waits", "items wait") + " for you: " + WorkWords(needs)
	}
	reviewed := time.Time{}
	if f.Sum != nil {
		reviewed = f.Sum.At
	}
	switch {
	case onlyRebuttals:
		v.Needs = append(v.Needs, openNeeds(work)...)
		return say(OpenNeedsYou, "magnum's reply waits for your answer: "+work[0].URL), nil, work, onNothing
	case f.Ledger.Stopped.Holds(head, reviewed): // your stop holds autofix off the head (a stopped CI fix's item is yours: no work)
		holdBehind(&v, work, BehindStop)
		return say(OpenWaits, waiting(f.Ledger.Stopped.Words())), nil, needs, on
	case f.Ledger.StartFail.Holds(head, f.Now): // the backoff after loops that failed before their first turn
		v.Until = f.Ledger.StartFail.Next
		return say(OpenWaits, waiting(f.Ledger.StartFail.Words(f.Now))), nil, needs, on
	case f.Ledger.StartsSince(f.Now.Add(-24*time.Hour)) >= f.Settle.MaxLoops && !FreeConflict(f, work, needs):
		holdBehind(&v, work, BehindCap)
		if len(needs) > 0 { // no loop starts today: rule 8, as with no work beside them
			v.Leftovers = true
			return say(OpenNeedsYou, needsWords(needs)), nil, needs, on
		}
		reason := ReasonLoopsUsed
		capped := fmt.Sprintf("%s today: f starts another", textx.Count(f.Settle.MaxLoops, "loop", "loops"))
		if ci { // c starts a CI fix by hand
			capped += ", c a CI fix"
			reason = ReasonLoopsUsedCI
		}
		v.Needs = append(v.Needs, OpenNeed{Kind: "loop", Reason: reason, URL: f.PR.URL})
		return say(OpenNeedsYou, capped), nil, needs, on
	case f.Pause != "" && f.PauseUntil.After(f.Now):
		v.Until = f.PauseUntil
		return say(OpenWaits, waiting(f.Pause+": "+ww+" waits until "+WaitClock(f.PauseUntil, f.Now))), nil, needs, on
	case f.Pause != "":
		return say(OpenWaits, waiting(f.Pause+": "+ww+" waits for `magnum resume`")), nil, needs, on
	case quiet:
		v.Until = quietEnd
		return say(OpenWaits, waiting(fmt.Sprintf("quiet hours (%s): %s waits until %s", f.Settle.QuietHours, ww,
			WaitClock(quietEnd, f.Now)))), nil, needs, on
	case !slices.Contains(f.Ledger.FixerHeads, head) && f.Now.Before(handsOff):
		v.Until = handsOff
		return say(OpenWaits, waiting(fmt.Sprintf("you pushed %s at %s; hands off until %s", short, WaitClock(f.PR.HeadChangedAt, f.Now),
			WaitClock(handsOff, f.Now)))), nil, needs, on
	case !settled:
		v.Until = until
		return say(OpenWaits, waiting("settling: "+ww+" waits until "+WaitClock(until, f.Now))), nil, needs, on
	case ci:
		return say(OpenFixing, fmt.Sprintf("starts a CI fix of %s at %s (CI fix %d of %d)", f.CI.Failed, short, f.CIFix.Starts+1, CIFixMax)), work, needs, on
	}
	return say(OpenFixing, waiting("starts a fix loop on "+WorkWords(work))), work, needs, on // the loop leaves the person's items alone
}

// FreeConflict reports whether the look's start of a loop on work, with
// needs beside it (DecideOpen's), is free of the day's cap of loops
// (autofix_max_loops): its whole work is a conflict of the head with its
// base, nothing waits for you beside it, magnum's review at the head (none:
// a manual repository's head) leaves the fixer nothing, so the start is the
// merge alone (the factory's ForMerge loop, the engine's forMerge job, which
// both start by the same test: ReviewWork with no calls), and no such loop
// started at the head yet (Ledger.ConflictLoop). A conflict comes from the
// base moving, not from a fixer that goes round in circles, and the bound is
// the head: a loop that ended final at the head was handed its conflict
// (rule 8: it needs you), and one that ended for a cause leaves the next
// loop on it to the cap. Such a start waits for every other hold of rule 9
// and counts in place of one of the day's starts as the head of
// Ledger.ConflictLoop.
func FreeConflict(f Facts, work, needs []Item) bool {
	alone := len(work) > 0 && !slices.ContainsFunc(work, func(it Item) bool { return it.Kind != ItemConflict })
	merge := f.Sum == nil || !ReviewWork(*f.Sum, P3Calls{}, f.Described)
	return alone && merge && len(needs) == 0 && f.Ledger.ConflictLoop != f.PR.HeadSHA
}

// idleWords are rule 12's words on a PR with nothing open: the head, who
// merges, the commits after the approval, the operator's optional calls
// (optional: their links, for the verdict) and the CI fix whose push made
// CI pass.
func idleWords(f Facts, short string) (why string, optional []string) {
	why = "nothing open at " + short
	m := OpenMerge(f)
	switch g := f.PR.ReviewGate; {
	case g == nil || g.Decision != "APPROVED" && g.Decision != "":
		why += " · no approval yet"
	case !OpenMergeIsYours(g, m): // the judge's words, never its facts: their clocks would move the verdict at every read
		why += " · " + m.Why
	default:
		yours := "approved, merge is yours"
		if g.Decision == "" { // the base requires no review
			yours = "no review required, merge is yours"
		}
		if m.Class == waits.MergePast {
			yours += ": " + m.Why
		}
		why += " · " + yours
	}
	if f.Approved != "" && f.AfterCount > 0 {
		why += " · " + textx.Count(f.AfterCount, "commit", "commits") + " after the approval"
	}
	if len(f.Optional) > 0 { // fix_optional.go: the operator's calls, seen at the merge
		optional = OptionalLinks(f.Optional)
		why += " · " + OptionalCallsWords(optional)
	}
	if len(f.Unjudged) > 0 {
		why += " · " + UnjudgedWords(f.Unjudged)
	}
	if c := f.CIFix; ciAfter(f) != "" && len(c.Last.Entries) > 0 { // ci_fix.go: the CI fix's push passed
		why += fmt.Sprintf(" · CI fix %d of %d made %s pass", c.LastN, CIFixMax, MissingWhat(c.Last.Entries))
	}
	return why, optional
}

// UnjudgedWords name the optional findings, by their links, that nobody
// answered and no verdict could be had for (Facts.Unjudged).
func UnjudgedWords(urls []string) string {
	return textx.Count(len(urls), "optional finding", "optional findings") + " open, not judged: " + strings.Join(urls, ", ")
}

// ciFailedAt is rule 11's failure in words: "required check Completion
// failed at a1a1a1a", with how a run of magnum's ended where it decided
// (ciShape3, ci_fix.go). The factory screen's move reads these words (kind
// ci), and its test reads this format here.
func ciFailedAt(f Facts, short string) string {
	s := fmt.Sprintf("%s failed at %s", f.CI.Failed, short)
	if f.CI.How != "" {
		s += " (" + f.CI.How + ")"
	}
	return s
}

// OpenMergeIsYours reports whether GitHub's review gate g and the merge
// judge's verdict m leave the merge of an own PR with nothing open to the
// operator (rule 12's "merge is yours"): approved, or read with no
// decision (a base that requires no review), and m says the operator can
// merge (waits.MergeYours, or waits.MergePast: past GitHub's block); not
// before magnum read the gate (nil), nor while it still wants a review or
// changes, nor while GitHub blocks the merge and magnum cannot read that
// the operator can merge past it. The board reads it with the look's idle
// verdict, as the factory screen's wait on your merge does, so the status
// and the rows agree.
func OpenMergeIsYours(g *store.ReviewGate, m waits.MergeVerdict) bool {
	return OpenApproved(g) && m.Class.Yours()
}

// OpenApproved reports whether GitHub's review gate g allows the merge of
// an own PR: approved, or read with no decision (a base that requires no
// review); never before magnum read the gate (nil). It is the PR's merge
// step whatever the merge judge says, where a staging deploy comes first
// (the desk's rule 8 before its rules 9 and 10).
func OpenApproved(g *store.ReviewGate) bool {
	return g != nil && (g.Decision == "APPROVED" || g.Decision == "")
}

// OpenMerge is the merge judge's verdict on f's PR at f.Now: f.Merge with
// the review decision, the head and the draft of f.PR.
func OpenMerge(f Facts) waits.MergeVerdict {
	return waits.JudgeMerge(MergeOf(f.Merge, f.PR), f.Now)
}

// MergeOf is m with the review decision (GitHub's gate's), the head and
// the draft of pr.
func MergeOf(m waits.MergeFacts, pr store.PR) waits.MergeFacts {
	m.Head, m.Draft, m.Decision = pr.HeadSHA, pr.IsDraft, ""
	if g := pr.ReviewGate; g != nil {
		m.Decision = g.Decision
	}
	return m
}

// offWords is why the look leaves a PR alone, by its off reason.
func offWords(off string) string {
	switch off {
	case OpenOffFixOff:
		return "fix is off (F)"
	case OpenOffDraft:
		return "a draft"
	case OpenOffFork:
		return "the head lives in a fork"
	case OpenOffIncludeOwn:
		return "its watch leaves your own PRs out (include_own)"
	case OpenOffMuted:
		return "muted: `magnum unmute` lets autofix work on it"
	case OpenOffBaseline:
		return "open before magnum first synced the repository"
	case OpenOffManual:
		return "a manual repository, which magnum reviews only when you ask: `magnum fix --handover <pr>` lets the factory answer its other " +
			"reviewers without magnum's review"
	}
	return "magnum does not review it"
}

// noResultWait is the look's wait on a head whose review of magnum's was
// posted but stored no result (Facts.NoResult): such a review has unknown
// findings, so it is neither "no review stands" (needs you) nor clean, and
// magnum's forced re-review of the head decides it. The look asks it once
// per head (ask, Ledger.NoResult), and waits while that re-review has not
// posted (the same run has no result, within magnum_late_after of the
// ask; 0: no bound); a re-review that posted with no result again, or
// never came, needs you as before (wait false).
func noResultWait(f Facts) (ask, wait bool) {
	a := f.Ledger.NoResult
	switch {
	case a.Head != f.PR.HeadSHA:
		return true, true
	case a.Run == f.NoResult && (f.Settle.Late <= 0 || f.Now.Before(a.At.Add(f.Settle.Late))):
		return false, true
	}
	return false, false
}

// MagnumDue is rule 5: magnum has not reviewed the head (its reviewed head
// is another, or a round is due or running): the wait's words, whether it
// is late (needs_you) and when it ends where known. "" when magnum is done
// at the head. The round is due at the later of the head's move and its
// next eligible time; under `magnum pause`, which holds every round nobody
// forced, and inside [daemon] quiet_hours it is never late (no needs you,
// so no toast at night or while you paused it), and the late clock counts
// from the end of every pause and quiet window that began before the
// review was late (heldSince): one that held the round from starting gives
// it magnum_late_after anew from its end, and a review late before one
// began is late again at its end. In a manual repository it is
// manualDue's.
func MagnumDue(f Facts) (why string, late bool, until time.Time) {
	if f.Manual {
		return manualDue(f)
	}
	pr := f.PR
	due, running := slices.Contains(store.DueStates, pr.State), slices.Contains(store.InFlightStates, pr.State)
	if f.Decided || len(f.Calls) > 0 || f.RaiseAside || len(f.Left) > 0 { // needs attention for the fixer's calls alone, which you decided or which wait beside work, or for what a held loop left: no round is due (rule 2)
		due = false
	}
	if store.Deref(pr.ReviewedSHA) == pr.HeadSHA && !due && !running {
		return "", false, time.Time{}
	}
	short := textx.ShortSHA(pr.HeadSHA)
	since := pr.HeadChangedAt
	if pr.NextEligibleAt != nil && pr.NextEligibleAt.After(since) {
		since = *pr.NextEligibleAt
	}
	if pr.NextEligibleAt != nil && pr.NextEligibleAt.After(f.Now) {
		until = *pr.NextEligibleAt
	}
	if !due {
		return "magnum reviews " + short, false, until
	}
	quietEnd, quiet := quietHoursNow(f.Settle.QuietHours, f.Now)
	if quiet {
		until = later(until, quietEnd)
	}
	switch { // never late while either holds the round
	case f.Pause != "" && !pr.Forced && f.PauseUntil.After(f.Now):
		until = later(until, f.PauseUntil)
		return fmt.Sprintf("%s: magnum's review of %s waits until %s", f.Pause, short, WaitClock(f.PauseUntil, f.Now)), false, until
	case f.Pause != "" && !pr.Forced:
		return f.Pause + ": magnum's review of " + short + " waits for `magnum resume`", false, until
	case quiet:
		return "magnum reviews " + short, false, until
	}
	if late := f.Settle.Late; late > 0 {
		holds := append(slices.Clone(f.Pauses), quietWindows(f.Settle.QuietHours, since, f.Now)...)
		slices.SortStableFunc(holds, func(a, b Hold) int { return a.From.Compare(b.From) })
		if since = heldSince(since, late, holds); !f.Now.Before(since.Add(late)) {
			return fmt.Sprintf("magnum has not reviewed %s since %s", short, WaitClock(since, f.Now)), true, time.Time{}
		}
	}
	return "magnum reviews " + short, false, until
}

// manualRounds are the states of a PR whose round of the head is queued,
// running or paused in a manual repository (you asked with `magnum review`
// or r, or a GitHub review request of magnum's login queued it): DueStates
// but an attention, which no round follows by itself.
var manualRounds = []string{store.PRQueued, store.PRRereviewPending, store.PRClaiming, store.PRReviewing, store.PRVerifying, store.PRPaused}

// manualDue is rule 5 in a manual repository (Facts.Manual): no round of
// magnum's comes there by itself, so only a round of the head that is
// queued or running is waited for ("magnum reviews a1b2c3d", naming no one
// who asked: the PR's state does not say whether you or a review request
// did), with its next eligible time when it is later; it is never late, so
// magnum_late_after never fires there. "" for any other PR, reviewed at
// its head or not.
func manualDue(f Facts) (string, bool, time.Time) {
	pr := f.PR
	if !slices.Contains(manualRounds, pr.State) {
		return "", false, time.Time{}
	}
	var until time.Time
	if pr.NextEligibleAt != nil && pr.NextEligibleAt.After(f.Now) {
		until = *pr.NextEligibleAt
	}
	return "magnum reviews " + textx.ShortSHA(pr.HeadSHA), false, until
}

// heldSince is a due review's late clock, due at since, moved past holds
// (oldest first, by from): each hold that began before the review was late
// (since+late) and ended after since moves since to its end.
func heldSince(since time.Time, late time.Duration, holds []Hold) time.Time {
	for _, h := range holds {
		if !h.From.Before(since.Add(late)) { // late before it began, and so before every later one
			break
		}
		since = later(since, h.To)
	}
	return since
}

// OpenHoldsBack is how far back rule 5 looks for the holds of a due
// review's round (heldSince).
const OpenHoldsBack = 30 * 24 * time.Hour

// quietHoursNow reports whether [daemon] quiet_hours (spec) hold a full
// round at now, as they hold the look's start of a loop, and when they end.
func quietHoursNow(spec string, now time.Time) (time.Time, bool) {
	if !QuietHoursHold(spec, now, false) {
		return time.Time{}, false
	}
	end := QuietHoursEnd(spec, now)
	return end, !end.IsZero()
}

// settleDone is rule 2 of the settle: the head is settled once the PR saw
// no activity for settle_quiet and every settle_checks check that exists
// at the head is done (one with checks of another head is not known yet,
// and waited for), both waited for at most settle_max after the head moved
// or, when it began later, after the PR's current spell of activity began
// (the ledger's Spell): on a head older than settle_max, a reviewer's
// first comment of several still waits for quiet. until is when the wait
// ends at the latest.
func settleDone(f Facts) (bool, time.Time) {
	pr := f.PR
	start := pr.HeadChangedAt
	if f.Ledger.Spell.Start.After(start) {
		start = f.Ledger.Spell.Start
	}
	capAt := start.Add(f.Settle.Max)
	if !f.Now.Before(capAt) {
		return true, time.Time{}
	}
	activity := lastActivity(pr)
	quietAt := activity.Add(f.Settle.Quiet)
	if f.Now.Before(quietAt) {
		if capAt.Before(quietAt) {
			return false, capAt
		}
		return false, quietAt
	}
	if checksPending(pr, f.Settle.Checks) {
		return false, capAt
	}
	return true, time.Time{}
}

// checksPending reports whether a check names lists (by check run or
// workflow name, any case) is still running at pr's head, or whether the
// head's checks are not known yet (stored for another commit, or none).
func checksPending(pr store.PR, names []string) bool {
	if len(names) == 0 {
		return false
	}
	if pr.CI == nil || pr.CI.SHA != pr.HeadSHA {
		return true
	}
	for _, c := range pr.CI.Checks {
		if c.State == store.CheckPending && slices.ContainsFunc(names, func(n string) bool {
			return strings.EqualFold(n, c.Name) || c.Workflow != "" && strings.EqualFold(n, c.Workflow)
		}) {
			return true
		}
	}
	return false
}

// personsAlone reports whether every item of needs is a person's (another
// reviewer who is not a bot): rule 8 lets rule 9 start beside them.
func personsAlone(needs []Item) bool {
	return !slices.ContainsFunc(needs, func(it Item) bool { return it.Class != ClassPerson })
}

// openNeeds are items as needs: kind, its reason and link only.
func openNeeds(items []Item) []OpenNeed {
	var out []OpenNeed
	for _, it := range items {
		out = append(out, OpenNeed{Kind: it.Kind, Reason: itemReason(it), URL: it.URL})
	}
	return out
}

// linkNeeds are urls as needs of kind, for reason.
func linkNeeds(kind string, reason NeedReason, urls []string) []OpenNeed {
	var out []OpenNeed
	for _, u := range urls {
		out = append(out, OpenNeed{Kind: kind, Reason: reason, URL: u})
	}
	return out
}

// itemNouns names each kind of item in the verdict's words.
var itemNouns = map[string][2]string{
	ItemThread:   {"thread", "threads"},
	ItemReview:   {"review body", "review bodies"},
	ItemComment:  {"comment", "comments"},
	ItemMagnum:   {"reply of magnum's", "replies of magnum's"},
	ItemFinding:  {"skipped finding", "skipped findings"},
	ItemFindings: {"review of magnum's", "reviews of magnum's"},
	ItemPolish:   {"small finding worth a fix", "small findings worth a fix"},
	ItemConflict: {"conflict with the base", "conflicts with the base"},
	ItemCI:       {"CI fix", "CI fixes"},
}

// WorkWords counts items by kind and class: "1 review of magnum's and 1
// thread of a person".
func WorkWords(items []Item) string {
	type group struct{ kind, class string }
	counts := map[group]int{}
	var order []group
	for _, it := range items {
		g := group{it.Kind, it.Class}
		if counts[g] == 0 {
			order = append(order, g)
		}
		counts[g]++
	}
	var parts []string
	for _, g := range order {
		noun := itemNouns[g.kind]
		s := textx.Count(counts[g], noun[0], noun[1])
		switch g.class {
		case ClassPerson:
			s += " of " + textx.Plural(counts[g], "a person", "people")
		case ClassBot:
			s += " of " + textx.Plural(counts[g], "a bot", "bots")
		}
		parts = append(parts, s)
	}
	return joinWords(parts)
}

// needsWords is the needs_you verdict of items left to the operator.
func needsWords(items []Item) string {
	return textx.Count(len(items), "item needs you", "items need you") + ": " + WorkWords(items)
}

// joinWords joins parts as a sentence does: "a", "a and b", "a, b and c".
func joinWords(parts []string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// QuietHoursHold reports whether [daemon] quiet_hours (spec) hold, at now, a
// round nobody forced; judgeAlone: it is a re-review of the judge alone,
// which they let start (eligibility.QuietHoursHold).
func QuietHoursHold(spec string, now time.Time, judgeAlone bool) bool {
	return spec != "" && eligibility.QuietHoursHold(spec, now.Local(), judgeAlone)
}

// QuietHoursEnd is the next local time quiet_hours ("HH:MM-HH:MM") end
// after now; zero when spec cannot be read.
func QuietHoursEnd(spec string, now time.Time) time.Time {
	w, ok, err := config.ParseQuietHours(spec)
	if err != nil || !ok {
		return time.Time{}
	}
	n := now.Local()
	at := time.Date(n.Year(), n.Month(), n.Day(), w.End/60, w.End%60, 0, 0, n.Location())
	if !at.After(n) {
		at = at.AddDate(0, 0, 1)
	}
	return at
}

// quietWindows are the windows of [daemon] quiet_hours (spec, local time)
// that ended after from and at or before to, oldest first, at most
// OpenHoldsBack before to; none when spec is empty or cannot be read.
func quietWindows(spec string, from, to time.Time) []Hold {
	w, ok, err := config.ParseQuietHours(spec)
	if err != nil || !ok {
		return nil
	}
	from = later(from, to.Add(-OpenHoldsBack))
	var out []Hold
	f := from.Local()
	for d := time.Date(f.Year(), f.Month(), f.Day()-1, 0, 0, 0, 0, f.Location()); !d.After(to); d = d.AddDate(0, 0, 1) {
		start := time.Date(d.Year(), d.Month(), d.Day(), w.Start/60, w.Start%60, 0, 0, d.Location())
		end := time.Date(d.Year(), d.Month(), d.Day(), w.End/60, w.End%60, 0, 0, d.Location())
		if !end.After(start) { // it crosses midnight
			end = end.AddDate(0, 0, 1)
		}
		if end.After(from) && !end.After(to) {
			out = append(out, Hold{From: start, To: end})
		}
	}
	return out
}

// WaitClock is t as a screen shows it relative to now: "14:09" today or
// within the next 24 hours (the cap's midnight is "00:00"), "Tue 14:09"
// within a week, else "Jan 2 14:09". A t within a minute is rounded up to
// the next whole minute: a wait that ends at 14:08:51 has not ended at
// 14:08, so it shows "14:09".
func WaitClock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if m := t.Truncate(time.Minute); m.Before(t) {
		t = m.Add(time.Minute)
	}
	ahead := t.Sub(now)
	switch y1, m1, d1 := t.Date(); {
	case y1 == now.Year() && m1 == now.Month() && d1 == now.Day(), ahead > 0 && ahead < 24*time.Hour:
		return t.Format("15:04")
	case ahead > 0 && ahead < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	}
	return t.Format("Jan 2 15:04")
}

// HeldRestart is a drain's held fix as Facts.Held carries it (its
// HeldFix.Why is "").
const HeldRestart = "restart"

// HeldQueued is the factory's queued fix as Facts.Held carries it (a
// pr_work row in phase queued: the factory's look), with what it waits for
// in Facts.HeldWhy. The engine's held fixes never carry it.
const HeldQueued = "queued"

// The verdict of a PR whose fix the factory holds in line (HeldQueued):
// QueuedFixWords, then when it starts (Facts.HeldWhy, else
// QueuedFixNextTick), which the screens read back as the place of the
// engine's HeldFixStarts (factoryread.FixLoop.Starts).
const (
	QueuedFixWords    = "a fix is queued: it starts "
	QueuedFixNextTick = "at the factory's next tick"
)

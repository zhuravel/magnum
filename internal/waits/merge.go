package waits

import (
	"fmt"
	"strings"
	"time"
)

// The merge judge (the desk's rules 9 and 10): "merge is yours" rests on
// what magnum reads beside GitHub's merge state, since GitHub reads BLOCKED
// on every approved PR of a repository whose rules its admins merge past.
// Rule 9 checks GitHub's review decision, the conflicts, every check the
// branch rules require at the head and the approval a rule on the last
// push wants; rule 10 then reads GitHub's merge state: one that allows the
// merge is yours, BLOCKED is yours only when magnum read, at the head and
// within MergePastBound, that you can merge past the block, with the rules
// read within RulesBound. Anything less is blocked and unknown, with the
// facts magnum has and when it read them, never an old "merge is yours".

// MergeFacts are what JudgeMerge decides from: GitHub's review decision
// (APPROVED, REVIEW_REQUIRED, CHANGES_REQUESTED; "" when the base requires
// no review), the head, GitHub's merge state at the head (CLEAN, BLOCKED,
// BEHIND, DIRTY, UNSTABLE, HAS_HOOKS, DRAFT, UNKNOWN; "" when GitHub did
// not say, as an earlier build's read), the latest approval of each
// reviewer with its commit, the checks at the head, the branch rules as
// magnum last read them and when (nil and zero: never), whether you can
// merge past GitHub's block (nil: not read), whether the PR is a draft,
// and NoOperator: the config declares no gh identity to read the merge
// past the block with.
type MergeFacts struct {
	Decision, Head, MergeState string
	Approvals                  []Approval
	Checks                     []Check
	Rules                      *RulesFacts
	RulesReadAt                time.Time
	MergePast                  *MergePastFacts
	Draft                      bool
	NoOperator                 bool
}

// Approval is a reviewer's latest approval: who, of which commit, when.
type Approval struct {
	Login, Commit string
	At            time.Time
}

// Check is one check at a PR's head as the merge judge reads it: its name
// (a check run's or a status's context), its state (passed, failed,
// pending or skipped, as magnum's registry keeps them) and when it ended,
// else started.
type Check struct {
	Name, State string
	At          time.Time
}

// The states of a Check that the merge counts.
const (
	CheckPassed  = "passed"
	CheckSkipped = "skipped"
)

// RulesFacts are the branch rules the judge reads: the checks a PR must
// pass, the approvals it needs, and whether the last push must be
// approved.
type RulesFacts struct {
	RequiredChecks   []string
	Approvals        int
	LastPushApproval bool
}

// MergePastFacts are magnum's read of whether you can merge a PR past
// GitHub's block: the head it was read at, the answer, when, and why the
// read failed ("" when it worked; a failed read says nothing).
type MergePastFacts struct {
	Head string
	Can  bool
	At   time.Time
	Err  string
}

// RulesBound is how old the branch rules may be for a merge past the
// block; MergePastBound how old the read that you can merge past it may be.
// Magnum reads each once an hour.
const (
	RulesBound     = 2 * time.Hour
	MergePastBound = 2 * time.Hour
)

// MergeClass is what JudgeMerge says of a PR's merge.
type MergeClass string

// The merge classes. MergeYours: GitHub allows the merge, and nothing magnum
// reads holds it. MergePast: GitHub blocks it, and you can merge past the
// block. NewApproval: a rule wants an approval the PR lacks (MergeVerdict.Login
// names whom to ask again). ChecksOwed: a check the branch rules require has
// not passed at the head. Conflicts: GitHub reads a conflict with the base.
// BlockedUnknown: GitHub blocks the merge and magnum cannot tell that you
// can merge past it. NoApproval: GitHub's review decision wants a review.
const (
	MergeYours     MergeClass = "merge_yours"
	MergePast      MergeClass = "merge_past"
	NewApproval    MergeClass = "new_approval"
	ChecksOwed     MergeClass = "checks_owed"
	Conflicts      MergeClass = "conflicts"
	BlockedUnknown MergeClass = "blocked_unknown"
	NoApproval     MergeClass = "no_approval"
)

// Yours reports whether the merge is the operator's: MergeYours or
// MergePast.
func (c MergeClass) Yours() bool { return c == MergeYours || c == MergePast }

// MergeVerdict is JudgeMerge's answer: the class, its words ("" for
// MergeYours, whose words are each surface's own "merge is yours"), the
// facts beside them (BlockedUnknown: what magnum read and when, the last
// one "magnum last read it at <clock>" when it read any), and the login
// the class names (NewApproval: whom to ask again).
type MergeVerdict struct {
	Class MergeClass
	Why   string
	Facts []string
	Login string
}

// Long is v's words with its facts after them, " · " between each: the
// long form of a wait on a merge the judge does not leave to you; "" for a
// verdict without facts.
func (v MergeVerdict) Long() string {
	if len(v.Facts) == 0 {
		return ""
	}
	return v.Why + " · " + strings.Join(v.Facts, " · ")
}

// The fixed words of the merge classes.
const (
	MergePastWhy   = "GitHub marks it blocked by a repository rule, and you can merge past it"
	BlockedWhy     = "GitHub blocks the merge; magnum cannot read which rule"
	BehindWhy      = "GitHub wants the branch brought up to date with its base before the merge"
	DraftWhy       = "GitHub merges no draft"
	ConflictsWhy   = "GitHub reads a conflict with the base"
	NewApprovalFmt = "%s's approval is of %s: the branch rules want an approval after the last push"
)

// JudgeMerge is the class of f's merge at now, with its words.
func JudgeMerge(f MergeFacts, now time.Time) MergeVerdict {
	fresh := f.Rules != nil && !f.RulesReadAt.IsZero() && now.Sub(f.RulesReadAt) <= RulesBound
	switch {
	case f.Draft || f.MergeState == "DRAFT":
		return MergeVerdict{Class: BlockedUnknown, Why: DraftWhy}
	case f.Decision != "APPROVED" && f.Decision != "":
		return MergeVerdict{Class: NoApproval, Why: decisionWords(f.Decision)}
	case f.MergeState == "DIRTY":
		return MergeVerdict{Class: Conflicts, Why: ConflictsWhy}
	}
	if fresh {
		if owed := OwedChecks(f.Rules.RequiredChecks, f.Checks); len(owed) > 0 {
			verb := " has not passed at "
			if len(owed) > 1 {
				verb = " have not passed at "
			}
			return MergeVerdict{Class: ChecksOwed, Why: andWords(owed) + verb + short(f.Head)}
		}
		if v, ok := lastPushVerdict(f); ok {
			return v
		}
	}
	switch f.MergeState {
	case "", "UNKNOWN", "CLEAN", "UNSTABLE", "HAS_HOOKS": // no merge state is an earlier build's read: the decision alone decides, as before
		return MergeVerdict{Class: MergeYours}
	case "BEHIND":
		return MergeVerdict{Class: BlockedUnknown, Why: BehindWhy, Facts: blockedFacts(f, now)}
	}
	if p := f.MergePast; f.MergeState == "BLOCKED" && fresh && p != nil && p.Head == f.Head && p.Err == "" && p.Can &&
		now.Sub(p.At) <= MergePastBound {
		return MergeVerdict{Class: MergePast, Why: MergePastWhy}
	}
	return MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy, Facts: blockedFacts(f, now)}
}

// lastPushVerdict is NewApproval when the rules want the last push approved
// and no approval is of the head: it names the newest approval's author.
func lastPushVerdict(f MergeFacts) (MergeVerdict, bool) {
	if !f.Rules.LastPushApproval || f.Decision != "APPROVED" || len(f.Approvals) == 0 {
		return MergeVerdict{}, false
	}
	var newest Approval
	for _, a := range f.Approvals {
		if a.Commit == f.Head {
			return MergeVerdict{}, false
		}
		if newest.Login == "" || a.At.After(newest.At) {
			newest = a
		}
	}
	return MergeVerdict{Class: NewApproval, Login: newest.Login, Why: fmt.Sprintf(NewApprovalFmt, newest.Login, short(newest.Commit))}, true
}

// blockedFacts are what magnum read of a merge GitHub blocks: the branch
// rules and whether you can merge past the block, each with when, and last
// when magnum last read either ("magnum last read it at <clock>"), when it
// read any.
func blockedFacts(f MergeFacts, now time.Time) []string {
	var facts []string
	var last time.Time
	switch {
	case f.Rules == nil || f.RulesReadAt.IsZero():
		facts = append(facts, "magnum has not read the branch rules yet")
	case now.Sub(f.RulesReadAt) > RulesBound:
		facts, last = append(facts, "magnum read the branch rules at "+clock(f.RulesReadAt, now)+", over 2 hours ago"), f.RulesReadAt
	default:
		facts, last = append(facts, "magnum read the branch rules at "+clock(f.RulesReadAt, now)), f.RulesReadAt
	}
	p := f.MergePast
	switch {
	case p == nil && f.NoOperator:
		facts = append(facts, "magnum has no gh identity to read whether you can merge past it")
	case p == nil:
		facts = append(facts, "magnum has not read whether you can merge past it")
	case p.Head != f.Head:
		facts = append(facts, "magnum read whether you can merge past it at "+short(p.Head)+", not at "+short(f.Head))
	case p.Err != "":
		facts = append(facts, "magnum's read of whether you can merge past it failed at "+clock(p.At, now))
	case !p.Can:
		facts = append(facts, "GitHub says you cannot merge past it (read at "+clock(p.At, now)+")")
	case now.Sub(p.At) > MergePastBound:
		facts = append(facts, "magnum read that you can merge past it at "+clock(p.At, now)+", over 2 hours ago")
	default:
		facts = append(facts, "magnum read that you can merge past it at "+clock(p.At, now))
	}
	if p != nil {
		last = later(last, p.At)
	}
	if !last.IsZero() {
		facts = append(facts, "magnum last read it at "+clock(last, now))
	}
	return facts
}

// decisionWords say a review decision that wants a review.
func decisionWords(d string) string {
	switch d {
	case "REVIEW_REQUIRED":
		return "GitHub still wants an approval"
	case "CHANGES_REQUESTED":
		return "a reviewer asked for changes"
	}
	return "GitHub's review decision is " + strings.ToLower(d)
}

// andWords lists items as "a", "a and b", "a, b and c".
func andWords(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// OwedChecks are the checks of required that have not passed among checks
// (the head's), in required's order: absent, failed or still running. A
// skipped check passes, as GitHub counts a skipped required job. Where a
// name has several runs, the latest (At) decides.
func OwedChecks(required []string, checks []Check) []string {
	var owed []string
	for _, name := range required {
		c, ok := latestCheck(name, checks)
		if !ok || c.State != CheckPassed && c.State != CheckSkipped {
			owed = append(owed, name)
		}
	}
	return owed
}

// latestCheck is the latest run of the check name among checks.
func latestCheck(name string, checks []Check) (Check, bool) {
	var best Check
	found := false
	for _, c := range checks {
		if c.Name == name && (!found || c.At.After(best.At)) {
			best, found = c, true
		}
	}
	return best, found
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

package waits

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// mergeNow is the judge's clock in the merge tests, in local time.
var mergeNow = time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)

const (
	mergeHead = "9f5d4720c7aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	oldCommit = "b908ceff3abbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// probeFacts are the facts of the probe of 2026-12-03 as magnum reads
// them: approved twice at the head, the required checks green there (they
// passed 4 hours ago), GitHub's merge BLOCKED, the rules read an hour ago,
// and the operator able to merge past the block at the head, read 20
// minutes ago.
func probeFacts() MergeFacts {
	return MergeFacts{Decision: "APPROVED", Head: mergeHead, MergeState: "BLOCKED",
		Approvals: []Approval{{Login: "alice", Commit: mergeHead, At: mergeNow.Add(-3 * time.Hour)}, {Login: "rev-ann", Commit: mergeHead, At: mergeNow.Add(-2 * time.Hour)}},
		CI:        RequiredCI{PassedAt: mergeNow.Add(-4 * time.Hour)},
		Rules:     &RulesFacts{Approvals: 1}, RulesReadAt: mergeNow.Add(-time.Hour),
		MergePast: &MergePastFacts{Head: mergeHead, Can: true, At: mergeNow.Add(-20 * time.Minute)}}
}

// One row per rule of the judge (the desk's rules 9 and 10): the review
// decision, the conflicts, the required checks magnum's CI wait reads at
// the head, an approval the last push rule wants, then GitHub's merge state,
// with BLOCKED a merge past the block only when magnum read that you can,
// at the head. The probe's case is a merge past the block.
func TestJudgeMerge(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*MergeFacts)
		class MergeClass
		why   string
	}{
		{"the probe: approved, green, blocked, you can merge past it", func(*MergeFacts) {}, MergePast,
			"GitHub marks it blocked by a repository rule, and you can merge past it"},
		{"GitHub allows the merge", func(f *MergeFacts) { f.MergeState = "CLEAN" }, MergeYours, ""},
		{"only a check no rule requires fails", func(f *MergeFacts) { f.MergeState = "UNSTABLE" }, MergeYours, ""},
		{"no review required, clean", func(f *MergeFacts) { f.Decision, f.MergeState = "", "CLEAN" }, MergeYours, ""},
		{"an earlier build's read: no merge state", func(f *MergeFacts) { f.MergeState, f.Rules, f.RulesReadAt, f.MergePast = "", nil, time.Time{}, nil }, MergeYours, ""},
		{"a review still wanted", func(f *MergeFacts) { f.Decision = "REVIEW_REQUIRED" }, NoApproval, "GitHub still wants an approval"},
		{"changes asked", func(f *MergeFacts) { f.Decision = "CHANGES_REQUESTED" }, NoApproval, "a reviewer asked for changes"},
		{"a draft", func(f *MergeFacts) { f.Draft = true }, BlockedUnknown, "GitHub merges no draft"},
		{"a conflict", func(f *MergeFacts) { f.MergeState = "DIRTY" }, Conflicts, "GitHub reads a conflict with the base"},
		{"a required check owed", func(f *MergeFacts) { f.CI = RequiredCI{Owed: []string{"Completion"}} }, ChecksOwed, "Completion has not passed at 9f5d472"},
		{"two required checks owed", func(f *MergeFacts) { f.CI = RequiredCI{Owed: []string{"Completion", "lint"}} }, ChecksOwed,
			"Completion and lint have not passed at 9f5d472"},
		{"a check owed with the branch rules unread", func(f *MergeFacts) {
			f.Rules, f.RulesReadAt, f.CI = nil, time.Time{}, RequiredCI{Owed: []string{"Completion"}}
		}, ChecksOwed, "Completion has not passed at 9f5d472"},
		{"you cannot merge past it", func(f *MergeFacts) { f.MergePast.Can = false }, BlockedUnknown, "GitHub blocks the merge; magnum cannot read which rule"},
		{"behind its base", func(f *MergeFacts) { f.MergeState = "BEHIND" }, BlockedUnknown,
			"GitHub wants the branch brought up to date with its base before the merge"},
	}
	for _, c := range cases {
		f := probeFacts()
		f.Rules = &RulesFacts{Approvals: f.Rules.Approvals}
		c.edit(&f)
		got := JudgeMerge(f, mergeNow)
		if got.Class != c.class || got.Why != c.why {
			t.Errorf("%s: %s %q, want %s %q", c.name, got.Class, got.Why, c.class, c.why)
		}
		if got.Class == BlockedUnknown && c.why == BlockedWhy && len(got.Facts) == 0 {
			t.Errorf("%s: no facts beside %q", c.name, got.Why)
		}
	}
}

// Review Focus 1: while GitHub says BLOCKED, a fact the merge past the
// block rests on that magnum has not read, read too long ago, or read for
// another head never gives a merge: the class is blocked and unknown, and
// its facts say what magnum last read and when.
func TestAnUnreadRuleNeverSaysMergeIsYoursWhileBlocked(t *testing.T) {
	cases := []struct {
		name string
		edit func(*MergeFacts)
		fact string
	}{
		{"rules unread", func(f *MergeFacts) { f.Rules, f.RulesReadAt = nil, time.Time{} }, "magnum has not read the branch rules yet"},
		{"the rules read never worked", func(f *MergeFacts) {
			f.Rules, f.RulesReadAt, f.RulesFailedAt = nil, time.Time{}, mergeNow.Add(-10*time.Minute)
		},
			"magnum's read of the branch rules failed at 14:50"},
		{"rules too old", func(f *MergeFacts) { f.RulesReadAt = mergeNow.Add(-2*time.Hour - time.Minute) },
			"magnum read the branch rules at 12:59, over 2 hours ago"},
		{"the merge-past read failed, no answer of the head", func(f *MergeFacts) {
			*f.MergePast = MergePastFacts{Head: mergeHead, TriedAt: mergeNow.Add(-20 * time.Minute), Err: "HTTP 502"}
		}, "magnum's read of whether you can merge past it failed at 14:40"},
		{"a kept answer too old, the reads since failed", func(f *MergeFacts) {
			f.MergePast.At, f.MergePast.TriedAt, f.MergePast.Err = mergeNow.Add(-2*time.Hour-time.Minute), mergeNow.Add(-5*time.Minute), "HTTP 502"
		}, "magnum's last read of it failed at 14:55"},
		{"no gh identity", func(f *MergeFacts) { f.MergePast, f.NoOperator = nil, true },
			"magnum has no gh identity to read whether you can merge past it"},
		{"the merge-past read not done", func(f *MergeFacts) { f.MergePast = nil }, "magnum has not read whether you can merge past it"},
		{"the merge past read for another head", func(f *MergeFacts) { f.MergePast.Head = oldCommit },
			"magnum read whether you can merge past it at b908cef, not at 9f5d472"},
		{"the merge past read too long ago", func(f *MergeFacts) { f.MergePast.At = mergeNow.Add(-2*time.Hour - time.Minute) },
			"magnum read that you can merge past it at 12:59, over 2 hours ago"},
	}
	for _, c := range cases {
		f := probeFacts()
		mp := *f.MergePast
		f.MergePast = &mp
		c.edit(&f)
		got := JudgeMerge(f, mergeNow)
		if got.Class == MergeYours || got.Class == MergePast {
			t.Errorf("%s: %s while GitHub says BLOCKED", c.name, got.Class)
			continue
		}
		if got.Class != BlockedUnknown || got.Why != BlockedWhy || !slices.Contains(got.Facts, c.fact) {
			t.Errorf("%s: %s %q %q, want %s %q with the fact %q", c.name, got.Class, got.Why, got.Facts, BlockedUnknown, BlockedWhy, c.fact)
		}
		if last := got.Facts[len(got.Facts)-1]; !strings.HasPrefix(last, "magnum last read it at ") {
			t.Errorf("%s: the facts end with %q, want what magnum last read and when", c.name, last)
		}
		if long := got.Long(); long != BlockedWhy+" · "+strings.Join(got.Facts, " · ") {
			t.Errorf("%s: the long form %q, want the words and the facts", c.name, long)
		}
	}
	if long := JudgeMerge(probeFacts(), mergeNow).Long(); long != "" {
		t.Errorf("a merge past the block has no facts to tell: %q", long)
	}
	none := probeFacts()
	none.Rules, none.RulesReadAt, none.MergePast, none.NoOperator = nil, time.Time{}, nil, true
	if got := JudgeMerge(none, mergeNow); got.Class != BlockedUnknown || slices.ContainsFunc(got.Facts, func(s string) bool {
		return strings.HasPrefix(s, "magnum last read it at ")
	}) {
		t.Errorf("nothing read: %s %q, want blocked with no last read", got.Class, got.Facts)
	}
}

// GitHub's merge state counts only when GitHub computed it at the head
// (the review of df217837, P3-6): UNKNOWN (GitHub is still computing it),
// or a state read at another head (the PR moved since the last read of its
// checks), is unknown to the judge, never a merge GitHub allows, and a
// conflict read at an older head is no conflict at the head. No merge
// state at all is an earlier build's read: the decision alone decides, as
// before.
func TestAMergeStateNotComputedAtTheHeadIsUnknown(t *testing.T) {
	for _, c := range []struct {
		name, state, at string
		class           MergeClass
		why             string
	}{
		{"GitHub still computing it", "UNKNOWN", mergeHead, BlockedUnknown, UnknownWhy},
		{"GitHub still computing it, no head read", "UNKNOWN", "", BlockedUnknown, UnknownWhy},
		{"clean at an older head", "CLEAN", oldCommit, BlockedUnknown, "magnum read GitHub's merge state at b908cef, not at 9f5d472"},
		{"a conflict at an older head", "DIRTY", oldCommit, BlockedUnknown, "magnum read GitHub's merge state at b908cef, not at 9f5d472"},
		{"blocked at an older head", "BLOCKED", oldCommit, BlockedUnknown, "magnum read GitHub's merge state at b908cef, not at 9f5d472"},
		{"clean at the head", "CLEAN", mergeHead, MergeYours, ""},
		{"a conflict at the head", "DIRTY", mergeHead, Conflicts, ConflictsWhy},
		{"an earlier build's read", "", "", MergeYours, ""},
	} {
		f := probeFacts()
		f.MergeState, f.MergeStateHead = c.state, c.at
		got := JudgeMerge(f, mergeNow)
		if got.Class != c.class || got.Why != c.why {
			t.Errorf("%s: %s %q, want %s %q", c.name, got.Class, got.Why, c.class, c.why)
		}
	}
	owed := probeFacts()
	owed.MergeState, owed.CI = "UNKNOWN", RequiredCI{Owed: []string{"Completion"}}
	if got := JudgeMerge(owed, mergeNow); got.Class != ChecksOwed {
		t.Errorf("a check owed while GitHub computes the merge: %s, want %s", got.Class, ChecksOwed)
	}
}

// The facts beside a block say what is true, never "yet" of a read magnum
// never makes (the review of df217837, P3-7): magnum reads the rules of the
// default branch alone, so a PR into another base says that magnum reads no
// rules of its base, and nothing of the merge past (which those rules
// decide); a PR whose base requires no review gets no read of the merge
// past, and its facts say nothing of it.
func TestTheFactsSayWhatMagnumDoesNotRead(t *testing.T) {
	other := probeFacts()
	other.Rules, other.RulesReadAt, other.MergePast, other.OtherBase = nil, time.Time{}, nil, "feature-x"
	if got, want := JudgeMerge(other, mergeNow), []string{"magnum reads no branch rules of the base feature-x"}; got.Class != BlockedUnknown ||
		!slices.Equal(got.Facts, want) {
		t.Errorf("another base: %s %q, want %s %q", got.Class, got.Facts, BlockedUnknown, want)
	}
	for _, noOp := range []bool{false, true} {
		none := probeFacts()
		none.Decision, none.MergePast, none.NoOperator = "", nil, noOp
		if got, want := JudgeMerge(none, mergeNow), []string{"magnum read the branch rules at 14:00", "magnum last read it at 14:00"}; got.Class != BlockedUnknown ||
			!slices.Equal(got.Facts, want) {
			t.Errorf("no review required (no gh identity %v): %s %q, want %s %q", noOp, got.Class, got.Facts, BlockedUnknown, want)
		}
	}
}

// A failed read never replaces a good answer of the same head: the record
// keeps the answer (Can, At) beside the failed try (TriedAt, Err), and the
// judge goes on reading the answer within its bound. Before, a failed read
// overwrote the answer, and a PR you could merge past read unknown until the
// next good read, an hour later.
func TestAFailedReadKeepsTheGoodAnswerOfTheHead(t *testing.T) {
	f := probeFacts()
	f.MergePast.TriedAt, f.MergePast.Err = mergeNow.Add(-5*time.Minute), "HTTP 502"
	if got := JudgeMerge(f, mergeNow); got.Class != MergePast {
		t.Errorf("a good answer beside a later failure: %s %q, want %s", got.Class, got.Facts, MergePast)
	}
	f.MergePast.Can = false
	got := JudgeMerge(f, mergeNow)
	if got.Class != BlockedUnknown || !slices.Contains(got.Facts, "GitHub says you cannot merge past it (read at 14:40)") ||
		!slices.Contains(got.Facts, "magnum's last read of it failed at 14:55") || got.Facts[len(got.Facts)-1] != "magnum last read it at 14:55" {
		t.Errorf("a kept no beside a later failure: %s %q", got.Class, got.Facts)
	}
}

// Under a rule that wants the last push approved, an approval of an older
// commit does not count, whatever GitHub's review decision says: the merge
// waits for a new approval, which names whom to ask again (the newest
// approval's author). One approval at the head is enough.
func TestAStaleApprovalUnderALastPushRuleNeedsANewApproval(t *testing.T) {
	f := probeFacts()
	f.Rules = &RulesFacts{Approvals: 1, LastPushApproval: true}
	f.Approvals = []Approval{{Login: "alice", Commit: oldCommit, At: mergeNow.Add(-5 * time.Hour)}, {Login: "rev-ann", Commit: oldCommit, At: mergeNow.Add(-4 * time.Hour)}}
	got := JudgeMerge(f, mergeNow)
	if got.Class != NewApproval || got.Login != "rev-ann" ||
		got.Why != "rev-ann's approval is of b908cef: the branch rules want an approval after the last push" {
		t.Errorf("stale approvals: %s %q %q", got.Class, got.Login, got.Why)
	}
	f.Approvals = append(f.Approvals, Approval{Login: "alice", Commit: mergeHead, At: mergeNow.Add(-time.Hour)})
	if got := JudgeMerge(f, mergeNow); got.Class != MergePast {
		t.Errorf("an approval at the head: %s, want %s", got.Class, MergePast)
	}
	f.Approvals = f.Approvals[:2]
	f.Rules.LastPushApproval = false
	if got := JudgeMerge(f, mergeNow); got.Class != MergePast {
		t.Errorf("no last push rule: %s, want %s", got.Class, MergePast)
	}
}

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

package waits

import (
	"regexp"
	"strings"
	"testing"
)

const (
	mlHead   = "a1b2c3d4e5f6a7b8"
	mlPushed = "b2c3d4e5f6a7b8c9"
	mlThread = "https://github.com/example/app/pull/7#discussion_r101"
)

// mlClean is example/app#7 with nothing left: magnum reviewed its head,
// nobody works on it, its checks passed, it is approved and the merge
// judge leaves the merge to its author.
func mlClean() MergeLineFacts {
	return MergeLineFacts{Head: mlHead, Reviewed: true, Optional: 2, CI: MergeCIPassed, Decision: "APPROVED",
		Verdict: MergeVerdict{Class: MergeYours}, Fresh: true}
}

// mlWith is mlClean changed by change.
func mlWith(change func(*MergeLineFacts)) MergeLineFacts {
	f := mlClean()
	change(&f)
	return f
}

// mlExamples are the ten lines of the design, each with the facts that give
// it, the long local form and the board's word.
var mlExamples = []struct {
	name   string
	facts  MergeLineFacts
	public string
	local  string
	short  string
}{
	{"the reviewer at work", MergeLineFacts{Head: mlHead, Round: MergeRoundRuns, Fresh: true},
		"**Merge:** not yet. Magnum reviews `a1b2c3d` now.",
		"merge: not yet · magnum reviews a1b2c3d now", "review"},
	{"the fixer at work", mlWith(func(f *MergeLineFacts) {
		f.Fix, f.Problems, f.Optional = MergeFix{State: MergeFixWorks, Cycle: 2, Cap: 5}, 3, 4
	}),
		"**Merge:** not yet. The fixer works on it now (cycle 2 of 5): 3 problems to fix. 4 optional left.",
		"merge: not yet · the fixer works on it now (cycle 2 of 5) · 3 problems to fix · 4 optional left", "fixing 2/5"},
	{"the re-review of the fixer's push", MergeLineFacts{Head: mlPushed, Round: MergeRoundRuns, Fresh: true,
		Fix: MergeFix{State: MergeFixPushed, Cycle: 2, Cap: 5, Head: mlPushed}},
		"**Merge:** not yet. The fixer pushed `b2c3d4e` and Magnum reviews it now (cycle 2 of 5).",
		"merge: not yet · the fixer pushed b2c3d4e and magnum reviews it now (cycle 2 of 5)", "review"},
	{"clean", mlClean(),
		"**Merge:** yes. Nobody works on it: no open problems, CI passed, approved. 2 optional left.",
		"merge: yes · nobody works on it · no open problems, CI passed, approved · 2 optional left", "yes"},
	{"held for the author's decision", mlWith(func(f *MergeLineFacts) {
		f.Fix, f.Optional = MergeFix{State: MergeFixHeld, Cycle: 2, Cap: 5}, 5
		f.Calls = []MergeCall{{URL: mlThread, Question: "Keep the old rate limit, or use the new one?"}}
		f.Decision, f.Verdict = "CHANGES_REQUESTED", MergeVerdict{Class: NoApproval, Why: "a reviewer asked for changes"}
	}),
		"**Merge:** not yet. Nobody works on it: the fix loop waits for the author's decision on [1 finding](" + mlThread +
			"), a reviewer asked for changes. 5 optional left.",
		`merge: not yet · waits for you: decide "Keep the old rate limit, or use the new one?" · then a reviewer's change request · 5 optional left`,
		"your call"},
	{"the cap reached", mlWith(func(f *MergeLineFacts) {
		f.Fix, f.Problems, f.Optional = MergeFix{State: MergeFixCapped, Cycle: 5, Cap: 5}, 2, 1
	}),
		"**Merge:** not yet. Nobody works on it: the fix loop stopped at its limit of 5 cycles, 2 problems to fix. 1 optional left.",
		"merge: not yet · waits for you: the fix loop stopped at its limit of 5 cycles · then 2 problems to fix · 1 optional left",
		"cap 5/5"},
	{"aborted", mlWith(func(f *MergeLineFacts) {
		f.Fix, f.Problems, f.Optional = MergeFix{State: MergeFixStopped, Cycle: 1, Cap: 5}, 1, 3
	}),
		"**Merge:** not yet. Nobody works on it: the author stopped the fix loop, 1 problem to fix. 3 optional left.",
		"merge: not yet · waits for you: you stopped the fix loop · then 1 problem to fix · 3 optional left", "stopped"},
	{"off", mlWith(func(f *MergeLineFacts) {
		f.Fix, f.Problems, f.Optional = MergeFix{State: MergeFixOff}, 2, 0
	}),
		"**Merge:** not yet. Nobody works on it: automatic fixes are off for this PR, 2 problems to fix. No optional left.",
		"merge: not yet · waits for you: automatic fixes are off for this PR · then 2 problems to fix · no optional left", "off"},
	{"CI red", mlWith(func(f *MergeLineFacts) {
		f.Head, f.CI, f.Verdict = mlPushed, MergeCIFailed, MergeVerdict{Class: ChecksOwed, Why: "rspec has not passed at b2c3d4e"}
	}),
		"**Merge:** not yet. Nobody works on it: CI failed at `b2c3d4e`. 2 optional left.",
		"merge: not yet · CI failed at b2c3d4e · 2 optional left", "CI red"},
	{"another reviewer", mlWith(func(f *MergeLineFacts) {
		f.Decision, f.Verdict = "REVIEW_REQUIRED", MergeVerdict{Class: NoApproval, Why: "GitHub still wants an approval"}
	}),
		"**Merge:** not yet. Nobody works on it: GitHub still wants an approval. 2 optional left.",
		"merge: not yet · waits for a reviewer: GitHub still wants an approval · 2 optional left", "approval"},
}

// The line answers "can I merge?" in the design's ten examples, word for
// word: who works on the PR now, what blocks the merge, how many optional
// items are left. GitHub's form says "the author"; the local form says
// "you", names the call's question and leads with what waits on you; the
// board's word is short.
func TestMergeLineExamples(t *testing.T) {
	for _, c := range mlExamples {
		got := MergeLineOf(c.facts)
		if got.Public != c.public {
			t.Errorf("%s: public\n  %s\nwant\n  %s", c.name, got.Public, c.public)
		}
		if got.Local != c.local {
			t.Errorf("%s: local\n  %s\nwant\n  %s", c.name, got.Local, c.local)
		}
		if got.Short != c.short {
			t.Errorf("%s: the board's word %q, want %q", c.name, got.Short, c.short)
		}
		if want := strings.TrimSuffix(strings.SplitN(strings.TrimPrefix(c.public, "**Merge:** "), ".", 2)[0], "."); string(got.Answer) != want {
			t.Errorf("%s: answer %q, want %q", c.name, got.Answer, want)
		}
	}
}

// No form of the line holds a clock or a duration, whatever the merge
// judge's verdict carries: an edit of the status comment follows a change
// of state, never the passing of time.
func TestMergeLineHasNoClock(t *testing.T) {
	clock := regexp.MustCompile(`\d{1,2}:\d{2}|\b(ago|UTC|since|minutes?|hours?|days?|seconds?|today|yesterday)\b`)
	facts := []MergeLineFacts{}
	for _, c := range mlExamples {
		facts = append(facts, c.facts)
	}
	timed := MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy,
		Facts: []string{"magnum read the branch rules at 14:20, over 2 hours ago", "magnum last read it at 14:20"}}
	facts = append(facts,
		mlWith(func(f *MergeLineFacts) { f.Verdict = timed }),
		mlWith(func(f *MergeLineFacts) {
			f.Verdict = MergeVerdict{Class: NewApproval, Login: "rev-ann", Why: "rev-ann's approval is of a1b2c3d: the branch rules want an approval after the last push"}
		}),
		mlWith(func(f *MergeLineFacts) { f.Fresh = false }),
		mlWith(func(f *MergeLineFacts) { f.Reviewed = false }),
		mlWith(func(f *MergeLineFacts) { f.Round = MergeRoundDue }),
		mlWith(func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixQueued, Cycle: 1, Cap: 5} }),
		mlWith(func(f *MergeLineFacts) {
			f.CI, f.Verdict = MergeCIRuns, MergeVerdict{Class: ChecksOwed, Why: "rspec has not passed at a1b2c3d"}
		}),
		mlWith(func(f *MergeLineFacts) { f.Staging = MergeStagingFirst }),
	)
	for _, f := range facts {
		l := MergeLineOf(f)
		for _, s := range []string{l.Public, l.Local, l.Short} {
			if m := clock.FindString(s); m != "" {
				t.Errorf("the line holds a clock or a duration (%q): %s", m, s)
			}
		}
	}
}

// "yes" needs all of it known and clear: the head reviewed, no round in
// flight or due, no problem open, no loop at work or in line, no call open,
// the checks passed, the merge the author's by the merge judge, no staging
// deploy first, and fresh facts. A known block says "not yet"; anything
// unread says "not known yet", never "yes".
func TestMergeLineSaysYesOnlyWhenAllIsKnown(t *testing.T) {
	if l := MergeLineOf(mlClean()); l.Answer != MergeYes {
		t.Fatalf("the clean PR: %s", l.Public)
	}
	noReview := mlWith(func(f *MergeLineFacts) { f.Decision = "" })
	if l := MergeLineOf(noReview); l.Public != "**Merge:** yes. Nobody works on it: no open problems, CI passed, no review required. 2 optional left." {
		t.Errorf("a base that requires no review: %s", l.Public)
	}
	noChecks := mlWith(func(f *MergeLineFacts) { f.CI, f.Optional = MergeCINone, 0 })
	if l := MergeLineOf(noChecks); l.Public != "**Merge:** yes. Nobody works on it: no open problems, no checks to pass, approved. No optional left." {
		t.Errorf("a head with no checks: %s", l.Public)
	}
	for _, c := range []struct {
		name   string
		change func(*MergeLineFacts)
		want   MergeAnswer
		public string // "" = only the answer is checked
		short  string
	}{
		{"the head is not reviewed", func(f *MergeLineFacts) { f.Reviewed = false }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: Magnum has not reviewed `a1b2c3d`.", "looking"},
		{"a round is due", func(f *MergeLineFacts) { f.Round = MergeRoundDue }, MergeNotYet,
			"**Merge:** not yet. Magnum's review of `a1b2c3d` waits in line.", "review"},
		{"a round runs", func(f *MergeLineFacts) { f.Round = MergeRoundRuns }, MergeNotYet, "", "review"},
		{"a problem is open", func(f *MergeLineFacts) { f.Problems = 1 }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: 1 problem to fix. 2 optional left.", "1 to fix"},
		{"the fixer works", func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixWorks, Cycle: 1, Cap: 5} }, MergeNotYet,
			"**Merge:** not yet. The fixer works on it now (cycle 1 of 5). 2 optional left.", "fixing 1/5"},
		{"the fixer waits in line", func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixQueued, Cycle: 0, Cap: 5} }, MergeNotYet,
			"**Merge:** not yet. The fixer waits in line. 2 optional left.", "fixing 1/5"},
		{"the fixer pushed and no round is due yet", func(f *MergeLineFacts) {
			f.Fix = MergeFix{State: MergeFixPushed, Cycle: 2, Cap: 5, Head: mlPushed}
		}, MergeNotYet, "**Merge:** not yet. The fixer pushed `b2c3d4e` and Magnum's review of it waits in line (cycle 2 of 5).", "review"},
		{"a call is open", func(f *MergeLineFacts) { f.Calls = []MergeCall{{URL: mlThread}, {}} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: [2 findings](" + mlThread + ") wait for the author's decision. 2 optional left.", "your call"},
		{"a held loop whose calls do not read", func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixHeld, Cycle: 2, Cap: 5} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: the fix loop waits for the author's decision. 2 optional left.", "your call"},
		{"the facts are not fresh", func(f *MergeLineFacts) { f.Fresh = false }, MergeNotKnown,
			"**Merge:** not known yet. Magnum's facts of this PR are not current.", "looking"},
		{"the facts are not fresh while a round runs", func(f *MergeLineFacts) { f.Fresh, f.Round = false, MergeRoundRuns }, MergeNotKnown,
			"**Merge:** not known yet. Magnum's facts of this PR are not current.", "looking"},
		{"the facts are not fresh and CI failed when they were", func(f *MergeLineFacts) { f.Fresh, f.CI = false, MergeCIFailed }, MergeNotKnown,
			"**Merge:** not known yet. Magnum's facts of this PR are not current.", "looking"},
		{"the checks are not read", func(f *MergeLineFacts) { f.CI = MergeCIUnknown }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: Magnum has not read the checks of `a1b2c3d`. 2 optional left.", "looking"},
		{"the checks run", func(f *MergeLineFacts) { f.CI, f.Verdict = MergeCIRuns, MergeVerdict{Class: ChecksOwed} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: CI runs at `a1b2c3d`. 2 optional left.", "CI runs"},
		{"a required check has no run", func(f *MergeLineFacts) { f.CI, f.Verdict = MergeCIMissing, MergeVerdict{Class: ChecksOwed} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: CI has not run at `a1b2c3d`. 2 optional left.", "no CI"},
		{"the judge owes a check the CI read does not show", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{Class: ChecksOwed} }, MergeNotKnown,
			"", "looking"},
		{"GitHub wants an approval", func(f *MergeLineFacts) {
			f.Decision, f.Verdict = "REVIEW_REQUIRED", MergeVerdict{Class: NoApproval}
		}, MergeNotYet, "", "approval"},
		{"a reviewer asked for changes", func(f *MergeLineFacts) {
			f.Decision, f.Verdict = "CHANGES_REQUESTED", MergeVerdict{Class: NoApproval}
		}, MergeNotYet, "**Merge:** not yet. Nobody works on it: a reviewer asked for changes. 2 optional left.", "changes"},
		{"the rules want the last push approved", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{Class: NewApproval, Login: "rev-ann"} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: GitHub wants a new approval after the last push. 2 optional left.", "approval"},
		{"a conflict", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{Class: Conflicts, Why: ConflictsWhy} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: the branch conflicts with its base. 2 optional left.", "conflicts"},
		{"a draft", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{Class: BlockedUnknown, Why: DraftWhy} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: the PR is a draft. 2 optional left.", "draft"},
		{"a branch behind its base", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{Class: BlockedUnknown, Why: BehindWhy} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: the branch is behind its base. 2 optional left.", "behind"},
		{"GitHub still computes the merge", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{Class: BlockedUnknown, Why: UnknownWhy} }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: Magnum cannot tell yet whether GitHub allows the merge. 2 optional left.", "looking"},
		{"a block magnum cannot read", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy} }, MergeNotKnown,
			"", "looking"},
		{"no verdict of the judge", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{} }, MergeNotKnown, "", "looking"},
		{"a staging deploy comes first", func(f *MergeLineFacts) { f.Staging = MergeStagingFirst }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: a staging deploy comes before the merge. 2 optional left.", "deploy"},
		{"a staging deploy is on its way", func(f *MergeLineFacts) { f.Staging = MergeStagingDeploying }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: a staging deploy of the head is on its way. 2 optional left.", "deploying"},
		{"a staging deploy waits to try again", func(f *MergeLineFacts) { f.Staging = MergeStagingRetrying }, MergeNotYet, "", "retrying"},
		{"the stagings do not read", func(f *MergeLineFacts) { f.Staging = MergeStagingUnread }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: Magnum cannot read the staging environments yet. 2 optional left.", "looking"},
	} {
		l := MergeLineOf(mlWith(c.change))
		if l.Answer != c.want || l.Answer == MergeYes {
			t.Errorf("%s: answer %q, want %q: %s", c.name, l.Answer, c.want, l.Public)
		}
		if !strings.HasPrefix(l.Public, "**Merge:** "+string(c.want)+". ") || !strings.HasPrefix(l.Local, "merge: "+string(c.want)+" · ") {
			t.Errorf("%s: the forms do not lead with %q:\n  %s\n  %s", c.name, c.want, l.Public, l.Local)
		}
		if c.public != "" && l.Public != c.public {
			t.Errorf("%s: public\n  %s\nwant\n  %s", c.name, l.Public, c.public)
		}
		if l.Short != c.short {
			t.Errorf("%s: the board's word %q, want %q", c.name, l.Short, c.short)
		}
	}
	// A loop that stopped with nothing left to fix blocks no merge.
	for _, st := range []MergeFixState{MergeFixCapped, MergeFixStopped, MergeFixFailed, MergeFixOff} {
		if l := MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Fix = MergeFix{State: st, Cycle: 5, Cap: 5} })); l.Answer != MergeYes {
			t.Errorf("a loop that ended %s with nothing open: %s", st, l.Public)
		}
	}
}

// The blocks come in one order, at most three of them: the author's
// decision, the loop's stop, the open problems, CI, the approval, the
// conflicts, then the staging deploy.
func TestMergeLineOrdersItsBlocks(t *testing.T) {
	all := func(f *MergeLineFacts) {
		f.Fix, f.Problems = MergeFix{State: MergeFixCapped, Cycle: 5, Cap: 5}, 2
		f.Calls = []MergeCall{{URL: mlThread}}
		f.CI, f.Decision, f.Verdict = MergeCIFailed, "CHANGES_REQUESTED", MergeVerdict{Class: Conflicts, Why: ConflictsWhy}
		f.Staging = MergeStagingFirst
	}
	call := "[1 finding](" + mlThread + ") waits for the author's decision"
	stop, problems, ci := "the fix loop stopped at its limit of 5 cycles", "2 problems to fix", "CI failed at `a1b2c3d`"
	changes, conflicts, staging := "a reviewer asked for changes", "the branch conflicts with its base", "a staging deploy comes before the merge"
	for _, c := range []struct {
		name string
		drop func(*MergeLineFacts)
		want []string
	}{
		{"all of them", func(*MergeLineFacts) {}, []string{call, stop, problems}},
		{"no call", func(f *MergeLineFacts) { f.Calls = nil }, []string{stop, problems, ci}},
		{"no call and no loop", func(f *MergeLineFacts) { f.Calls, f.Fix = nil, MergeFix{} }, []string{problems, ci, changes}},
		{"nothing of the review", func(f *MergeLineFacts) { f.Calls, f.Fix, f.Problems = nil, MergeFix{}, 0 }, []string{ci, changes, conflicts}},
		{"green checks", func(f *MergeLineFacts) { f.Calls, f.Fix, f.Problems, f.CI = nil, MergeFix{}, 0, MergeCIPassed },
			[]string{changes, conflicts, staging}},
	} {
		l := MergeLineOf(mlWith(func(f *MergeLineFacts) { all(f); c.drop(f) }))
		want := "**Merge:** not yet. Nobody works on it: " + strings.Join(c.want, ", ") + ". 2 optional left."
		if l.Public != want {
			t.Errorf("%s:\n  %s\nwant\n  %s", c.name, l.Public, want)
		}
	}
	// A held loop words the decision as its wait.
	held := MergeLineOf(mlWith(func(f *MergeLineFacts) {
		all(f)
		f.Fix = MergeFix{State: MergeFixHeld, Cycle: 2, Cap: 5}
	}))
	if want := "**Merge:** not yet. Nobody works on it: the fix loop waits for the author's decision on [1 finding](" + mlThread + "), " +
		problems + ", " + ci + ". 2 optional left."; held.Public != want {
		t.Errorf("a held loop:\n  %s\nwant\n  %s", held.Public, want)
	}
}

// The local form names what waits on you first, quotes the call's question
// in one line of bounded length, and counts the calls beyond it; a call
// with no question and no link is counted.
func TestMergeLineLocalFormNamesTheCall(t *testing.T) {
	long := strings.Repeat("Should the import keep the rows of a closed account? ", 5)
	l := MergeLineOf(mlWith(func(f *MergeLineFacts) {
		f.Fix = MergeFix{State: MergeFixHeld, Cycle: 2, Cap: 5}
		f.Calls = []MergeCall{{URL: mlThread, Question: " Keep the\told\nrate limit? "}, {URL: mlThread + "2", Question: long}}
	}))
	if want := `merge: not yet · waits for you: decide "Keep the old rate limit?" and 1 more · 2 optional left`; l.Local != want {
		t.Errorf("local\n  %s\nwant\n  %s", l.Local, want)
	}
	l = MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Calls = []MergeCall{{Question: long}} }))
	q := strings.TrimSuffix(strings.TrimPrefix(l.Local, `merge: not yet · waits for you: decide "`), `" · 2 optional left`)
	if n := len([]rune(q)); n > mergeQuestionMax || !strings.HasSuffix(q, "…") || strings.ContainsAny(q, "\n\t") {
		t.Errorf("a long question is %d runes: %q", n, q)
	}
	if want := "**Merge:** not yet. Nobody works on it: 1 finding waits for the author's decision. 2 optional left."; l.Public != want {
		t.Errorf("a call with no link:\n  %s\nwant\n  %s", l.Public, want)
	}
	l = MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Calls = []MergeCall{{}, {}} }))
	if want := "merge: not yet · waits for you: decide 2 findings · 2 optional left"; l.Local != want {
		t.Errorf("calls with no question:\n  %s\nwant\n  %s", l.Local, want)
	}
	// The question is the fixer's words: it never reaches GitHub's form.
	if strings.Contains(MergeLineOf(mlExamples[4].facts).Public, "rate limit") {
		t.Errorf("the public form holds the call's question")
	}
}

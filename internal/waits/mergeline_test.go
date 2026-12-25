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
// nobody works on it, the look counted nothing open, its checks passed, it is
// approved and the merge judge leaves the merge to its author.
func mlClean() MergeLineFacts {
	return MergeLineFacts{Head: mlHead, Reviewed: true, Proof: MergeProofCounted, Optional: 2, CI: MergeCIPassed, Decision: "APPROVED",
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
// flight or due, nothing open, no loop at work or in line, no call open,
// the checks passed, the merge the author's by the merge judge, no staging
// deploy first, and fresh facts. A known block says "not yet", anything a
// daemon still reads "not known yet", and a head magnum never reviewed is
// the author's call.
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
		{"the head is not reviewed", func(f *MergeLineFacts) { f.Reviewed = false }, MergeYourCall,
			"**Merge:** the author's call. Magnum has not reviewed `a1b2c3d`, CI passed, approved.", "your call"},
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
		{"a block magnum cannot read", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy} }, MergeYourCall,
			"**Merge:** the author's call. Magnum's review has no open problem, CI passed, approved. GitHub blocks the merge and does not say why. 2 optional left.",
			"your call"},
		{"a block magnum cannot read beside a red check", func(f *MergeLineFacts) {
			f.CI, f.Verdict = MergeCIFailed, MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy}
		}, MergeNotYet, "**Merge:** not yet. Nobody works on it: CI failed at `a1b2c3d`. 2 optional left.", "CI red"},
		{"a block magnum cannot read on a PR nobody approved", func(f *MergeLineFacts) {
			f.Decision, f.Verdict = "", MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy}
		}, MergeNotYet, "**Merge:** not yet. Nobody works on it: GitHub blocks the merge and does not say why. 2 optional left.", "blocked"},
		{"the head's file list is cut", func(f *MergeLineFacts) { f.Staging = "cut" }, MergeYourCall,
			"**Merge:** the author's call. Magnum's review has no open problem, CI passed, approved. " +
				"Magnum read only a part of the list of its files, which can miss a migration that needs a staging deploy first. 2 optional left.", "your call"},
		{"no verdict of the judge", func(f *MergeLineFacts) { f.Verdict = MergeVerdict{} }, MergeNotKnown, "", "looking"},
		{"a staging deploy comes first", func(f *MergeLineFacts) { f.Staging = MergeStagingFirst }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: a staging deploy comes before the merge. 2 optional left.", "deploy"},
		{"a staging deploy is on its way", func(f *MergeLineFacts) { f.Staging = MergeStagingDeploying }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: a staging deploy of the head is on its way. 2 optional left.", "deploying"},
		{"a staging deploy waits to try again", func(f *MergeLineFacts) { f.Staging = MergeStagingRetrying }, MergeNotYet, "", "retrying"},
		{"the stagings do not read", func(f *MergeLineFacts) { f.Staging = MergeStagingUnread }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: Magnum cannot read the staging environments yet. 2 optional left.", "looking"},
		{"the head's file list does not read", func(f *MergeLineFacts) { f.Staging = MergeStagingUnlisted }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: Magnum cannot tell whether the PR needs a staging deploy first. 2 optional left.", "looking"},
	} {
		l := MergeLineOf(mlWith(c.change))
		if l.Answer != c.want || l.Answer == MergeYes {
			t.Errorf("%s: answer %q, want %q: %s", c.name, l.Answer, c.want, l.Public)
		}
		public := string(c.want)
		if c.want == MergeYourCall { // GitHub's form is read by others too
			public = "the author's call"
		}
		if !strings.HasPrefix(l.Public, "**Merge:** "+public+". ") || !strings.HasPrefix(l.Local, "merge: "+string(c.want)+" · ") {
			t.Errorf("%s: the forms do not lead with %q:\n  %s\n  %s", c.name, c.want, l.Public, l.Local)
		}
		if c.public != "" && l.Public != c.public {
			t.Errorf("%s: public\n  %s\nwant\n  %s", c.name, l.Public, c.public)
		}
		if l.Short != c.short {
			t.Errorf("%s: the board's word %q, want %q", c.name, l.Short, c.short)
		}
	}
}

// A loop that stopped, whatever stopped it (the author's decision on
// optional items, its cap, the author's stop, an error, fixes off, a pause,
// no fixer, the day's loops used up), leaves the answer to
// what blocks the merge: with only optional items left the line is "yes",
// and with a problem left it is "not yet", says that nobody works on the PR
// and why in the loop's own words, and never names a fixer in line.
func TestMergeLineOfAStoppedLoopFollowsWhatBlocks(t *testing.T) {
	const yes = "**Merge:** yes. Nobody works on it: no open problems, CI passed, approved. 2 optional left."
	for _, c := range []struct {
		name               string
		fix                MergeFix
		public, lead, word string
	}{
		{"held for calls on optional items alone", MergeFix{State: MergeFixHeld, Cycle: 2, Cap: 5, Optional: true},
			"the fix loop waits for the author's decision", "waits for you: the fix loop waits for your decision", "your call"},
		{"at its cap", MergeFix{State: MergeFixCapped, Cycle: 5, Cap: 5},
			"the fix loop stopped at its limit of 5 cycles", "waits for you: the fix loop stopped at its limit of 5 cycles", "cap 5/5"},
		{"stopped by the author", MergeFix{State: MergeFixStopped, Cycle: 2, Cap: 5},
			"the author stopped the fix loop", "waits for you: you stopped the fix loop", "stopped"},
		{"stopped on an error", MergeFix{State: MergeFixFailed, Cycle: 2, Cap: 5},
			"the fix loop stopped on an error", "waits for you: the fix loop stopped on an error", "stopped"},
		{"fixes off", MergeFix{State: MergeFixOff},
			"automatic fixes are off for this PR", "waits for you: automatic fixes are off for this PR", "off"},
		{"fixes paused", MergeFix{State: MergeFixPaused, Cycle: 1, Cap: 5}, "automatic fixes are paused", "automatic fixes are paused", "paused"},
		{"no fixer for the PR", MergeFix{State: MergeFixNoFixer},
			"no fixer can work on this PR", "waits for you: no fixer can work on this PR", "no fixer"},
		{"the day's loops used up", MergeFix{State: MergeFixDailyCap},
			"automatic fixes reached their daily limit of loops", "waits for you: automatic fixes reached their daily limit of loops", "daily cap"},
	} {
		l := MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Fix = c.fix }))
		if l.Public != yes || l.Short != "yes" {
			t.Errorf("%s, only optional items left: %q, the board's word %q\nwant %q", c.name, l.Public, l.Short, yes)
		}
		l = MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Fix, f.Problems = c.fix, 1 }))
		if want := "**Merge:** not yet. Nobody works on it: " + c.public + ", 1 problem to fix. 2 optional left."; l.Public != want {
			t.Errorf("%s, a problem left:\n  %s\nwant\n  %s", c.name, l.Public, want)
		}
		if want := "merge: not yet · " + c.lead + " · then 1 problem to fix · 2 optional left"; l.Local != want || l.Short != c.word {
			t.Errorf("%s, a problem left: local\n  %s, the board's word %q\nwant\n  %s, %q", c.name, l.Local, l.Short, want, c.word)
		}
	}
	// A loop that is due is who works on the PR: the stop its record still
	// names is over, and the line does not say it.
	due := MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Fix, f.Due, f.Problems = MergeFix{State: MergeFixStopped}, true, 1 }))
	if want := "**Merge:** not yet. The fixer waits in line: 1 problem to fix. 2 optional left."; due.Public != want {
		t.Errorf("a loop due after a stop:\n  %s\nwant\n  %s", due.Public, want)
	}
	// A loop held with no call that reads still waits for the decision: the
	// line cannot tell that it is optional.
	held := MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixHeld, Cycle: 2, Cap: 5} }))
	if want := "**Merge:** not yet. Nobody works on it: the fix loop waits for the author's decision. 2 optional left."; held.Public != want {
		t.Errorf("a held loop whose calls do not read:\n  %s\nwant\n  %s", held.Public, want)
	}
}

// The blocks come in one order, at most three of them: the author's
// decision, the loop's stop, the open problems, the other reviewers' items,
// CI, the approval, the conflicts, then the staging deploy.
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
		{"no call and no loop, and an item of another reviewer", func(f *MergeLineFacts) { f.Calls, f.Fix, f.Open.Others = nil, MergeFix{}, 1 },
			[]string{problems, "1 open item of other reviewers", ci}},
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

// "yes" needs every fact read and clean: a fix loop that is due, a PR that
// waits for its author, an open item of anyone, a count that is not proven,
// a blocking review, a review result, a review gate or a loop record that
// does not read, and a fixer whose records are old each give another
// answer, and the line names who works on the PR only where magnum can tell.
func TestMergeLineNeverSaysYesOverWhatItCannotTell(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*MergeLineFacts)
		want   MergeAnswer
		public string
		short  string
	}{
		{"a fix loop is due", func(f *MergeLineFacts) { f.Due = true }, MergeNotYet,
			"**Merge:** not yet. The fixer waits in line. 2 optional left.", "fixing"},
		{"the PR waits for its author", func(f *MergeLineFacts) { f.Author = true }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: the PR waits for the author. 2 optional left.", "needs you"},
		{"the PR waits for its author for a call", func(f *MergeLineFacts) { f.Author, f.Calls = true, []MergeCall{{URL: mlThread}} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: [1 finding](" + mlThread + ") waits for the author's decision. 2 optional left.", "your call"},
		{"a look is still to come", func(f *MergeLineFacts) { f.Proof = MergeProofSoon }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: Magnum has not looked at the PR's last activity yet. 2 optional left.", "looking"},
		{"no look comes", func(f *MergeLineFacts) { f.Proof = MergeProofNone }, MergeYourCall,
			"**Merge:** the author's call. Magnum's review has no open problem, CI passed, approved. Threads of other reviewers were not checked. 2 optional left.", "your call"},
		{"open items of other reviewers", func(f *MergeLineFacts) { f.Open = MergeOpen{Others: 2, URL: mlThread} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: [2 open items of other reviewers](" + mlThread + "). 2 optional left.", "2 threads"},
		{"open items of other reviewers behind a stop", func(f *MergeLineFacts) {
			f.Open, f.Fix = MergeOpen{Others: 1}, MergeFix{State: MergeFixStopped}
		}, MergeNotYet, "**Merge:** not yet. Nobody works on it: the author stopped the fix loop, 1 open item of other reviewers. 2 optional left.", "stopped"},
		{"an open thread of magnum's", func(f *MergeLineFacts) { f.Open = MergeOpen{Magnum: 1} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: 1 open item of Magnum's review. 2 optional left.", "1 thread"},
		{"a conflict the look counted", func(f *MergeLineFacts) { f.Open = MergeOpen{Conflict: true} }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: the branch conflicts with its base. 2 optional left.", "conflicts"},
		{"a blocking review that counts nothing", func(f *MergeLineFacts) { f.Blocking = true }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: Magnum's review of `a1b2c3d` is blocking. 2 optional left.", "blocking"},
		{"a blocking review with problems", func(f *MergeLineFacts) { f.Blocking, f.Problems = true, 2 }, MergeNotYet,
			"**Merge:** not yet. Nobody works on it: 2 problems to fix. 2 optional left.", "2 to fix"},
		{"a review whose result does not read", func(f *MergeLineFacts) { f.Reviewed, f.ReviewUnread = false, true }, MergeYourCall,
			"**Merge:** the author's call. Magnum cannot read the result of its review of `a1b2c3d`, CI passed, approved.", "your call"},
		{"a review gate magnum has not read", func(f *MergeLineFacts) { f.GateUnread, f.Decision = true, "" }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: Magnum has not read GitHub's review decision yet. 2 optional left.", "looking"},
		{"a loop record that does not read", func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixUnread} }, MergeNotYet,
			"**Merge:** not yet. Magnum cannot tell who works on it: the fix loop's record does not read. 2 optional left.", "unread"},
		{"an activity that has not settled", func(f *MergeLineFacts) { f.Proof = "settling" }, MergeNotKnown,
			"**Merge:** not known yet. Nobody works on it: a reviewer can still be at work after the PR's last activity. 2 optional left.", "looking"},
		{"a fixer whose records are old", func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixStale, Cycle: 2, Cap: 5} }, MergeNotKnown,
			"**Merge:** not known yet. Magnum cannot tell who works on it: the fixer's records are not current. 2 optional left.", "looking"},
		{"a loop record that does not read beside red CI", func(f *MergeLineFacts) {
			f.Fix, f.CI = MergeFix{State: MergeFixUnread}, MergeCIFailed
		}, MergeNotYet, "**Merge:** not yet. Magnum cannot tell who works on it: the fix loop's record does not read, CI failed at `a1b2c3d`. 2 optional left.", "unread"},
		{"a loop held for a restart", func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixRestart, Cycle: 2, Cap: 5} }, MergeNotYet,
			"**Merge:** not yet. The fixer waits for Magnum's restart (cycle 2 of 5). 2 optional left.", "fixing 2/5"},
		{"the fixer pushed the head and its review is posted", func(f *MergeLineFacts) {
			f.Fix = MergeFix{State: MergeFixPushed, Cycle: 2, Cap: 5, Head: mlHead}
		}, MergeNotYet, "**Merge:** not yet. The fixer waits in line. 2 optional left.", "fixing 2/5"},
		{"the fixer pushed a head magnum has not reviewed", func(f *MergeLineFacts) {
			f.Fix = MergeFix{State: MergeFixPushed, Cycle: 2, Cap: 5, Head: mlPushed}
		}, MergeNotYet, "**Merge:** not yet. The fixer pushed `b2c3d4e` and Magnum's review of it waits in line (cycle 2 of 5).", "review"},
	} {
		l := MergeLineOf(mlWith(c.change))
		if l.Answer != c.want || l.Public != c.public || l.Short != c.short {
			t.Errorf("%s: %q, the board's word %q\nwant %q, %q", c.name, l.Public, l.Short, c.public, c.short)
		}
		if !strings.HasPrefix(l.Local, "merge: "+string(c.want)+" · ") {
			t.Errorf("%s: the local form does not lead with %q: %s", c.name, c.want, l.Local)
		}
	}
}

// mlEveryWord is the board's word of every state the line can be in, each
// reached from the clean PR by one fact (and, for a loop that stopped, the
// problem that names it), with two-digit cycles and a three-digit count.
func mlEveryWord() map[string]string {
	words := map[string]string{}
	add := func(change func(*MergeLineFacts)) {
		l := MergeLineOf(mlWith(change))
		words[l.Short] = l.Public
	}
	add(func(*MergeLineFacts) {})
	for _, r := range []MergeRound{MergeRoundDue, MergeRoundRuns} {
		add(func(f *MergeLineFacts) { f.Round = r })
	}
	for _, st := range []MergeFixState{MergeFixWorks, MergeFixPushed, MergeFixQueued, MergeFixRestart, MergeFixHeld, MergeFixCapped, MergeFixStopped,
		MergeFixFailed, MergeFixOff, MergeFixPaused, MergeFixNoFixer, MergeFixDailyCap, MergeFixUnread, MergeFixStale} {
		for _, problems := range []int{0, 123, 12345} {
			for _, fix := range []MergeFix{{State: st, Cycle: 10, Cap: 12}, {State: st, Cycle: 12, Cap: 12}, {State: st, Cycle: 2, Cap: 5}, {State: st},
				{State: st, Cycle: 9, Cap: 10}, {State: st, Cycle: 100, Cap: 100}, {State: st, Cycle: 12345, Cap: 123456}} {
				add(func(f *MergeLineFacts) { f.Fix, f.Problems = fix, problems })
			}
		}
	}
	for _, proof := range []MergeProof{MergeProofNone, MergeProofSoon, "settling"} {
		add(func(f *MergeLineFacts) { f.Proof = proof })
	}
	for _, n := range []int{1, 2, 123, 12345} {
		add(func(f *MergeLineFacts) { f.Open.Others = n })
		add(func(f *MergeLineFacts) { f.Open.Magnum = n })
	}
	add(func(f *MergeLineFacts) { f.Due = true })
	add(func(f *MergeLineFacts) { f.Author = true })
	for _, ci := range []MergeCI{MergeCIUnknown, MergeCINone, MergeCIFailed, MergeCIRuns, MergeCIMissing} {
		add(func(f *MergeLineFacts) { f.CI = ci })
	}
	for _, d := range []string{"", "REVIEW_REQUIRED", "CHANGES_REQUESTED"} {
		add(func(f *MergeLineFacts) { f.Decision = d })
	}
	for _, v := range []MergeVerdict{{}, {Class: MergePast}, {Class: NewApproval}, {Class: ChecksOwed}, {Class: Conflicts}, {Class: NoApproval},
		{Class: BlockedUnknown, Why: DraftWhy}, {Class: BlockedUnknown, Why: BehindWhy}, {Class: BlockedUnknown, Why: BlockedWhy}} {
		add(func(f *MergeLineFacts) { f.Verdict = v })
	}
	for _, s := range []MergeStaging{MergeStagingFirst, MergeStagingDeploying, MergeStagingRetrying, MergeStagingUnread, MergeStagingUnlisted, "cut"} {
		add(func(f *MergeLineFacts) { f.Staging = s })
	}
	add(func(f *MergeLineFacts) {
		f.Decision, f.Verdict = "", MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy}
	})
	add(func(f *MergeLineFacts) { f.Calls = []MergeCall{{URL: mlThread}} })
	add(func(f *MergeLineFacts) { f.Blocking = true })
	add(func(f *MergeLineFacts) { f.Reviewed = false })
	add(func(f *MergeLineFacts) { f.Reviewed, f.ReviewUnread = false, true })
	add(func(f *MergeLineFacts) { f.GateUnread = true })
	add(func(f *MergeLineFacts) { f.Fresh = false })
	return words
}

// Every word the board's tag can say fits its room (MergeShortMax cells),
// also with two-digit cycles and counts of any size: a cap or a count that
// would not fit is left out of the word, never cut.
func TestMergeLineWordsFitTheBoardsTag(t *testing.T) {
	words := mlEveryWord()
	for word, line := range words {
		if n := len([]rune(word)); n == 0 || n > MergeShortMax {
			t.Errorf("the word %q is %d cells, over the %d the board's tag has room for: %s", word, n, MergeShortMax, line)
		}
	}
	for _, want := range []string{"yes", "review", "fixing 2/5", "fixing 10", "fixing 9", "fixing", "your call", "cap 12/12", "cap", "stopped", "off",
		"paused", "no fixer", "daily cap", "1 thread", "2 threads", "threads",
		"123 to fix", "to fix", "CI red", "CI runs", "no CI", "approval", "changes", "conflicts", "draft", "behind", "deploy", "deploying", "retrying",
		"blocking", "blocked", "unread", "needs you", "looking"} {
		if _, ok := words[want]; !ok {
			t.Errorf("no state says the word %q", want)
		}
	}
	if l := MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixWorks, Cycle: 10, Cap: 12} })); l.Short != "fixing 10" ||
		l.Public != "**Merge:** not yet. The fixer works on it now (cycle 10 of 12). 2 optional left." {
		t.Errorf("a two-digit cycle: the word %q of %s", l.Short, l.Public)
	}
	if MergeShortMax != 10 {
		t.Errorf("the tag's room is %d cells, want 10: the board's narrowest title column (18) less \"merge: \" and the mark of a cut title", MergeShortMax)
	}
}

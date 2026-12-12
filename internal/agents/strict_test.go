package agents

import (
	"strings"
	"testing"
)

// The strict review's first words in the prompts: judge-shared.md's
// strict-scope and strict-voice blocks, and the claude reviewer's paragraph.
const (
	strictScope = "Strict review, the scope:"
	strictVoice = "Strict review, the body and the voice:"
	strictRole  = "Report these as findings too, never as style-only"
	strictHold  = "Strict review, the scope verdict:"
)

// strictJudge is d for a PR whose author gets the strict review (the
// goldens judge_*_strict).
func strictJudge(d JudgeData) JudgeData {
	d.Strict = true
	return d
}

// strictReviewer is d for a PR whose author gets the strict review (the golden
// claude_initial_strict).
func strictReviewer(d RoleData) RoleData {
	d.Strict = true
	return d
}

// A PR whose author gets the strict review (JudgeData.Strict) carries the
// why-first scope in the own pass and the initial, rereview and recovery
// prompts, the body and voice in the initial, rereview, recovery and continue
// prompts, and the claude reviewer's paragraph in its initial, rereview and
// restart prompts; every other prompt, and every prompt of a PR without it,
// carries none of them; the scope verdict and its hold flag (strict-hold)
// go in the prompts that post alone, the initial, rereview and recovery
// prompts, and never in a dry run (the goldens pin the bytes: judge_*_strict,
// claude_initial_strict, and every other golden unchanged). The texts name
// neither the config key nor a tier, so nothing a reviewer might quote names
// how the review was chosen.
func TestTheStrictReviewRendersOnlyForAStrictAuthor(t *testing.T) {
	ownPass := func(d JudgeData) JudgeData {
		d.Mode, d.Phase, d.OwnFindings, d.Reports = "initial", PhaseOwnPass, "/state/reviews/"+OwnFindingsFile, nil
		return d
	}
	restart := func(d RoleData) RoleData {
		d.Mode, d.RestartedFrom = ModeRestart, "f1cc4f9e0d1c2b3a4f5e6d7c8b9a0f1e2d3c4b5a"
		return d
	}
	dryRun := func(d JudgeData) JudgeData {
		d.DryRun = true
		return d
	}
	all := []string{strictScope, strictVoice, strictRole, strictHold}
	for _, tc := range []struct {
		name         string
		strict, none any
		want         []string
	}{
		{"judge-initial.md", strictJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictHold}},
		{"judge-rereview.md", strictJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictHold}},
		{"judge-recovery.md", strictJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictHold}},
		{"judge-initial.md", strictJudge(dryRun(judgeFixture())), dryRun(judgeFixture()), []string{strictScope, strictVoice}},
		{"judge-own-pass.md", strictJudge(ownPass(judgeFixture())), ownPass(judgeFixture()), []string{strictScope}},
		{"judge-continue.md", strictJudge(judgeFixture()), judgeFixture(), []string{strictVoice}},
		{"judge-nudge.md", strictJudge(judgeFixture()), judgeFixture(), nil},
		{"claude-review.md", strictReviewer(roleFixture()), roleFixture(), []string{strictRole}},
		{"claude-rereview.md", strictReviewer(roleFixture()), roleFixture(), []string{strictRole}},
		{"claude-restart.md", strictReviewer(restart(roleFixture())), restart(roleFixture()), []string{strictRole}},
		{"claude-simplify.md", strictReviewer(roleFixture()), roleFixture(), nil},
		{"claude-review-local.md", strictReviewer(localReviewer()), localReviewer(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RenderPrompt(prompt(t, tc.name), tc.strict)
			if err != nil {
				t.Fatalf("RenderPrompt(%s): %v", tc.name, err)
			}
			for _, words := range all {
				want := strings.Contains(strings.Join(tc.want, "\n"), words)
				if strings.Count(got, words) != map[bool]int{true: 1, false: 0}[want] {
					t.Errorf("%s of a strict author carries %q %d times, want it %v once:\n%s", tc.name, words, strings.Count(got, words), want, got)
				}
			}
			for _, leak := range []string{"team_authors", "tier", "Tier"} {
				if strings.Contains(got, leak) {
					t.Errorf("%s of a strict author names %q:\n%s", tc.name, leak, got)
				}
			}
			none, err := RenderPrompt(prompt(t, tc.name), tc.none)
			if err != nil {
				t.Fatalf("RenderPrompt(%s): %v", tc.name, err)
			}
			if strings.Contains(none, "Strict review") || strings.Contains(none, strictRole) {
				t.Errorf("%s of another author carries the strict review:\n%s", tc.name, none)
			}
		})
	}
}

// A post-merge round of a strict author (PostMerge) keeps the body and voice
// but drops the why-first scope and the claude reviewer's paragraph: a split,
// a ticket or a new start asked for after the merge only adds noise.
func TestAPostMergeRoundOfAStrictAuthorKeepsOnlyTheVoice(t *testing.T) {
	judge := func(d JudgeData) JudgeData {
		d.Strict, d.PostMerge = true, true
		return d
	}
	ownPass := func(d JudgeData) JudgeData {
		d.Mode, d.Phase, d.OwnFindings, d.Reports = "initial", PhaseOwnPass, "/state/reviews/"+OwnFindingsFile, nil
		return d
	}
	role := func(d RoleData) RoleData {
		d.Strict, d.PostMerge = true, true
		return d
	}
	restart := func(d RoleData) RoleData {
		d.Mode, d.RestartedFrom = ModeRestart, "f1cc4f9e0d1c2b3a4f5e6d7c8b9a0f1e2d3c4b5a"
		return d
	}
	for _, tc := range []struct {
		name  string
		data  any
		voice bool
	}{
		{"judge-initial.md", judge(judgeFixture()), true},
		{"judge-rereview.md", judge(judgeFixture()), true},
		{"judge-recovery.md", judge(judgeFixture()), true},
		{"judge-own-pass.md", judge(ownPass(judgeFixture())), false},
		{"judge-continue.md", judge(judgeFixture()), true},
		{"claude-review.md", role(roleFixture()), false},
		{"claude-rereview.md", role(roleFixture()), false},
		{"claude-restart.md", role(restart(roleFixture())), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RenderPrompt(prompt(t, tc.name), tc.data)
			if err != nil {
				t.Fatalf("RenderPrompt(%s): %v", tc.name, err)
			}
			if strings.Contains(got, strictScope) || strings.Contains(got, strictRole) {
				t.Errorf("%s of a strict author's post-merge round asks the why-first questions:\n%s", tc.name, got)
			}
			if strings.Contains(got, strictVoice) != tc.voice {
				t.Errorf("%s of a strict author's post-merge round carries the voice %v, want %v:\n%s", tc.name, !tc.voice, tc.voice, got)
			}
		})
	}
}

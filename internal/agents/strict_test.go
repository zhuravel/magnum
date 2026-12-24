package agents

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/config"
)

// The strict review's first words in the prompts: judge-shared.md's
// strict-scope and strict-voice blocks, and the claude reviewer's paragraph.
const (
	strictScope = "Strict review, the scope:"
	strictVoice = "Strict review, the body and the voice:"
	strictRole  = "Report these as findings too, never as style-only"
	// strictHold is the scope verdict of [pipeline] strict_hold = true,
	// strictPost the line that tells the judge to post at once (the default),
	// strictScopeLine the scope definitions only the hold needs.
	strictHold      = "Strict review, the scope verdict:"
	strictPost      = "Strict review, posting:"
	strictScopeLine = "Scope: then choose the review's scope."
)

// strictJudge is d for a PR whose author gets the strict review (the
// goldens judge_*_strict).
func strictJudge(d JudgeData) JudgeData {
	d.Strict = true
	return d
}

// holdingJudge is d for a PR whose author gets the strict review while the
// operator's [pipeline] strict_hold is on (the goldens judge_*_strict_hold).
func holdingJudge(d JudgeData) JudgeData {
	d.Strict, d.StrictHold = true, true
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
// carries none of them; the strict-hold block goes in the prompts that post
// alone, the initial, rereview and recovery prompts, and never in a dry run.
// By default it tells the judge to post at once and never to hold; with
// [pipeline] strict_hold (JudgeData.StrictHold) it is the scope verdict and
// its hold flag, and the strict-scope block carries the scope definitions
// too (the goldens pin the bytes: judge_*_strict, judge_initial_strict_hold,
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
	all := []string{strictScope, strictVoice, strictRole, strictHold, strictPost, strictScopeLine}
	for _, tc := range []struct {
		name         string
		strict, none any
		want         []string
	}{
		{"judge-initial.md", strictJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictPost}},
		{"judge-rereview.md", strictJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictPost}},
		{"judge-recovery.md", strictJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictPost}},
		{"judge-initial.md", holdingJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictHold, strictScopeLine}},
		{"judge-rereview.md", holdingJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictHold, strictScopeLine}},
		{"judge-recovery.md", holdingJudge(judgeFixture()), judgeFixture(), []string{strictScope, strictVoice, strictHold, strictScopeLine}},
		{"judge-initial.md", strictJudge(dryRun(judgeFixture())), dryRun(judgeFixture()), []string{strictScope, strictVoice}},
		{"judge-initial.md", holdingJudge(dryRun(judgeFixture())), dryRun(judgeFixture()), []string{strictScope, strictVoice, strictScopeLine}},
		{"judge-own-pass.md", strictJudge(ownPass(judgeFixture())), ownPass(judgeFixture()), []string{strictScope}},
		{"judge-own-pass.md", holdingJudge(ownPass(judgeFixture())), ownPass(judgeFixture()), []string{strictScope, strictScopeLine}},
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

// strict_hold is the operator's policy for a strict review, and a PR whose
// author gets the usual review has none: the flag alone renders no strict
// text in any judge prompt.
func TestStrictHoldAloneRendersNothingForAnAuthorOnTheTeam(t *testing.T) {
	for _, name := range []string{"judge-initial.md", "judge-rereview.md", "judge-recovery.md", "judge-continue.md"} {
		d := judgeFixture()
		d.StrictHold = true
		got, err := RenderPrompt(prompt(t, name), d)
		if err != nil {
			t.Fatalf("RenderPrompt(%s): %v", name, err)
		}
		none, err := RenderPrompt(prompt(t, name), judgeFixture())
		if err != nil {
			t.Fatalf("RenderPrompt(%s): %v", name, err)
		}
		if got != none {
			t.Errorf("%s with only StrictHold set differs from the one without:\n%s", name, got)
		}
	}
}

// The strict scope asks for a split only when one part must be live before
// another can ship (a migration, a manual data change or infrastructure
// apply, code an outside system must reach first, a mixed-release rollout,
// for which it asks first for a compatible change inside the PR and reports
// the problem at its own priority), never for size alone, a mix of kinds of
// change or a later contract change's retest, and keeps feature switches as
// the way to stage a release; the voice explains
// a split by the deploy order, and a new start by the precedent, never by
// the size. The rule reads the same with the hold on and off.
func TestTheStrictSplitRuleAsksOnlyForADeployOrder(t *testing.T) {
	for name, d := range map[string]JudgeData{"default": strictJudge(judgeFixture()), "strict_hold": holdingJudge(judgeFixture())} {
		t.Run(name, func(t *testing.T) {
			got, err := RenderPrompt(prompt(t, "judge-initial.md"), d)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"ask for a split only when one part must be live before another can ship",
				"a migration that must be deployed first, a manual data change, a manual infrastructure apply, code that an outside system must reach first",
				"a mixed-release rollout: during a deploy, web and workers (or old and new pods) run different releases side by side",
				"job arguments, stored grid or export attributes, cache entries, serialized params, webhook payloads",
				"an old Sidekiq worker raises `UnknownAttributeError` on it; pending exports fail again after a rollback",
				"first ask for a compatible change inside this PR (the writer leaves out a new key while it is blank or unused, the reader tolerates unknown keys, a new job class, a versioned payload)",
				"report the problem as a finding at its own priority; it can be P1",
				"Ask for a split, readers first and writers second, only when no compatible change inside the PR can work, and say why in one line",
				"Never ask for a split for size alone, because the PR mixes kinds of change, or so that a later contract change is easier to retest",
				"a feature switch is the way to stage a release",
				"the order of the deploys is the reason, never the author's effort or the size of the PR",
				"When you ask for a new start, say once that the precedent is the reason",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("the strict prompt lacks %q:\n%s", want, got)
				}
			}
			for _, gone := range []string{"a PR that mixes kinds of change gets one body finding", "one small PR per kind", "the size is the problem"} {
				if strings.Contains(got, gone) {
					t.Errorf("the strict prompt still says %q", gone)
				}
			}
		})
	}
}

// The mixed-release rollout rule lives in the committed texts, never in a
// local memory: the strict scope's split rule, the review skill (every
// review, strict or not) and the factory's prompts (its merges block and the
// writer's) give the same reasons. During a deploy the old and new releases
// run side by side, so what the new one writes the old one must read: the
// fix is a compatible change inside the PR (a key left out while it is blank
// or unused, unknown keys accepted, a versioned payload or a new job class),
// and a split is for the case where none can work.
func TestTheMixedReleaseRuleReadsTheSameInTheStrictScopeTheSkillAndTheFactory(t *testing.T) {
	strict, err := RenderPrompt(prompt(t, "judge-initial.md"), strictJudge(judgeFixture()))
	if err != nil {
		t.Fatal(err)
	}
	factory := func(name string) string {
		p, err := config.Defaults().ResolvePrompt(name)
		if err != nil {
			t.Fatalf("ResolvePrompt(%s): %v", name, err)
		}
		return p.Shared + p.Text // the merges block sits in factory-shared.md, the writer's paragraph in its own file
	}
	skill := string(magnum.Skill)
	reasons := []string{"job arguments", "cache entries", "serialized params", "webhook payloads", "side by side", "versioned payload", "new job class", "unknown keys"}
	for name, text := range map[string]string{"the strict scope": strict, "the review skill": skill, "the factory's writer": factory("factory-writer.md")} {
		for _, want := range reasons {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	for name, text := range map[string]string{"the strict scope": strict, "the review skill": skill} {
		for _, want := range []string{"stored grid or export attributes", "UnknownAttributeError", "a compatible change inside"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	for name, text := range map[string]string{"the strict scope": strict, "the factory's merges block": factory("factory-judge.md")} {
		for _, want := range []string{"a manual data change", "a mixed-release rollout", "no compatible change"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
		if !strings.Contains(text, "infrastructure apply") || !strings.Contains(text, "an outside system must reach first") {
			t.Errorf("%s lacks the manual infrastructure apply or the outside system's code", name)
		}
	}
}

// The strict review's way forward promises a re-review only where one comes
// by itself: with JudgeData.NoRereview it says that the next review must be
// requested, in every prompt that carries the voice. The prompts of an
// author without the strict review do not change with it.
func TestTheStrictReviewPromisesNoReReviewThatWillNotCome(t *testing.T) {
	const promise, request = "and that you will review again.", "and that the next review must be requested: a new push starts none"
	for _, name := range []string{"judge-initial.md", "judge-rereview.md", "judge-recovery.md", "judge-continue.md"} {
		for _, none := range []bool{false, true} {
			d := strictJudge(judgeFixture())
			d.NoRereview = none
			got, err := RenderPrompt(prompt(t, name), d)
			if err != nil {
				t.Fatalf("RenderPrompt(%s): %v", name, err)
			}
			if strings.Contains(got, promise) == none || strings.Contains(got, request) != none {
				t.Errorf("%s with NoRereview %v: promises a re-review %v, names the request %v", name, none,
					strings.Contains(got, promise), strings.Contains(got, request))
			}
		}
		d := judgeFixture()
		plain, err := RenderPrompt(prompt(t, name), d)
		if err != nil {
			t.Fatal(err)
		}
		d.NoRereview = true
		if got, err := RenderPrompt(prompt(t, name), d); err != nil || got != plain {
			t.Errorf("%s of another author changes with NoRereview (%v)", name, err)
		}
	}
}

package agents

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// retakeShotsSentence is what the fix prompt says when the factory retakes
// the screenshots of the PR description that the fixer's commits made
// untrue (RoleData.RetakeShots).
const retakeShotsSentence = " The factory retakes the screenshots of the PR description: a screenshot there that your commits made untrue is the " +
	"factory's to retake, never the author's. List it under `## Stale screenshots` (the skill's sections 5 and 7), one line per image, " +
	"`<image URL> <page path> <state>: <what your commit changed on it>`, never under `## Needs you`, and leave its line in the description as it is."

// A stale screenshot is agent work, never the operator's (2026-12-09): the
// fixer's skill sent every line of the description that no command settles,
// "New screenshots are yours to take." among them, to the author under
// Needs you. The factory's fix prompt now says that the factory retakes
// them, so the fixer lists each under "## Stale screenshots" and leaves its
// line as it is. A prompt without that word, the engine's and any factory
// turn that does not retake, names no such section: it renders as before.
func TestTheFixPromptAsksForStaleScreenshotsOnlyWhenTheFactoryRetakes(t *testing.T) {
	render := func(retake bool) string {
		t.Helper()
		e := newEnv(t)
		role := Role(config.RoleClaudeFix)
		run, err := e.m.NewRun(e.ctx, e.pr, role, store.RunFix, 2)
		if err != nil {
			t.Fatal(err)
		}
		got, err := e.m.FixPrompt(e.pr, role, run, FixPromptInput{
			HeadRef: "feature/coupon-expiry", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-4100000001",
			ReviewFile: "/state/review.json", ReviewerLogin: "zhuravel",
			DBLockCommand: "/opt/magnum/bin/magnum db-lock --", FixReplyCommand: "/opt/magnum/bin/magnum fix-reply",
			OwnPR: true, RetakeShots: retake,
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	with, without := render(true), render(false)
	if !strings.Contains(with, retakeShotsSentence) {
		t.Errorf("the fix prompt of a factory that retakes lacks %q:\n%s", retakeShotsSentence, with)
	}
	if strings.Contains(without, "Stale screenshots") || strings.Contains(without, "retake") {
		t.Errorf("a fix prompt without the word names the stale screenshots:\n%s", without)
	}
	if !strings.Contains(with, retakeShotsSentence+" The PR head `") {
		t.Errorf("the sentence does not stand right before the PR head's:\n%s", with)
	}
}

// The skill says the same in sections 5 and 7: when the prompt says the
// factory retakes the screenshots, one that the fixer's commits made untrue
// is listed, never left to the author and never edited; a reason, a plan or
// a decision of the description stays the author's, and without the word in
// the prompt the old wording holds. The section's place is between the
// defaults and the other reviewers, and the example block, which the other
// skill tests pin, is as it was.
func TestTheFixSkillListsAStaleScreenshotForTheFactoryToRetake(t *testing.T) {
	skill := string(magnum.FixSkill)
	for _, want := range []string{
		"A line your commits made untrue that no command settles (a reason, a plan, a decision) stays the author's: put it under `## Needs you`.",
		"When the prompt says that the factory retakes the screenshots of the PR description, a screenshot that your commits made untrue " +
			"(an image of a page whose look or words a commit of yours changed) is not the author's: it is the factory's to retake. " +
			"List it under `## Stale screenshots` (section 7) and do not edit its line: the factory takes the new shot and swaps its URL in. " +
			"A reason, a plan or a decision in the description stays the author's, as above. " +
			"Without that sentence in the prompt, such a screenshot is a line no command settles, and the paragraph above holds.",
		"and, when the prompt says that the factory retakes the screenshots of the PR description, `## Stale screenshots` " +
			"between `## Defaults taken` and `## Other reviewers`",
		"2. In the copy, change only the lines that the findings and items name and the lines your commits made untrue. " +
			"A screenshot that the factory retakes is no such line (above): leave it. Keep every other line as it is.",
		"- `## Stale screenshots`: only when the prompt says that the factory retakes the screenshots of the PR description (section 5): " +
			"one line per screenshot of it that your commits made untrue, starting with `- `: its image URL as the description holds it, " +
			"its page path from `/`, the page's state in a few words, a colon and what your commit changed on it, " +
			"as `- https://github.com/user-attachments/assets/0f1e2d3c-... /login with the passkey button shown: the button's label changed`.",
		"If there is none, write `none`. Without that sentence in the prompt, leave the section out.",
		"- A finding of the factory's local review is listed in any of these sections as `<id> <severity> <path>:<line>`, exactly as " +
			"`review-<n>.json` gives them, in the place of a comment id, as `F1 P2 app/models/offer.rb:19`.",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("the fix skill lacks %q", want)
		}
	}
	stale := strings.Index(skill, "\n- `## Stale screenshots`:")
	defaults := strings.Index(skill, "\n- `## Defaults taken`:")
	others := strings.Index(skill, "\n- `## Other reviewers`:")
	if defaults < 0 || stale < 0 || others < 0 || !(defaults < stale && stale < others) {
		t.Errorf("the stale screenshots' bullet is not between the defaults' and the other reviewers' (%d, %d, %d)", defaults, stale, others)
	}
}

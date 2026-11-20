package agents

import (
	"strings"
	"testing"
)

// The fix prompt's turn without magnum's review (FixPromptInput.NoReview,
// the factory's loop in a manual repository: DECISIONS "A person's review
// on your own PR in a manual repository").

// noReviewBranch cuts the no-review branch out of the fix prompt's text:
// the prompt as it rendered before the branch.
func noReviewBranch(t *testing.T, text string) string {
	t.Helper()
	const open, next = "{{else if .NoReview}}", "{{else if .NoFindings}}"
	i := strings.Index(text, open)
	j := strings.Index(text, next)
	if i < 0 || j < i {
		t.Fatalf("the fix prompt has no %s branch before %s", open, next)
	}
	return text[:i] + text[j:]
}

// The engine never sets NoReview, so every fix prompt it renders (its
// review's findings, a review that found nothing, a conflict, the merge
// alone, a fixer App, a held push, the parent's merge, a CI fix, a merged
// parent) renders the same bytes with the branch as without it.
func TestTheEnginesFixPromptsRenderTheSameBytesWithTheNoReviewBranch(t *testing.T) {
	p := prompt(t, "fix.md")
	before := p
	before.Text = noReviewBranch(t, p.Text)
	noFindings, conflict, app, merged := fixFixture(), fixFixture(), fixFixture(), fixFixture()
	noFindings.NoFindings = true
	conflict.ConflictBase, conflict.ConflictSHA = "master", "c0ffee1a2b3c4d5e6f708192a3b4c5d6e7f80912"
	conflict.ConflictPaths, conflict.ConflictFiles = []string{"app/models/offer.rb"}, 1
	mergeOnly := conflict
	mergeOnly.MergeOnly, mergeOnly.ReviewURL, mergeOnly.ReviewFile, mergeOnly.ExternalFile = true, "", "", ""
	app.FixerLogin, app.PushCommand = "example-fixer[bot]", PushLine(app.Magnum, app.Checkout, "master")
	hold := app
	hold.HoldPush = true
	merged.MergedBase, merged.MergedSHA = "master", "c0ffee1a2b3c4d5e6f708192a3b4c5d6e7f80912"
	for name, d := range map[string]RoleData{"findings": fixFixture(), "found nothing": noFindings, "conflict": conflict, "merge alone": mergeOnly,
		"app": app, "held push": hold, "merged parent": merged, "ci": fixCIFixture()} {
		got, err := RenderPrompt(p, d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want, err := RenderPrompt(before, d)
		if err != nil {
			t.Fatalf("%s, before the branch: %v", name, err)
		}
		if got != want {
			t.Errorf("%s: the prompt changed with the no-review branch\n--- got ---\n%s\n--- before ---\n%s", name, got, want)
		}
	}
}

// The turn without a review names the external file and the head alone:
// no review, review file or reviewer, whatever the input still holds, and
// it says no re-review follows the push.
func TestTheFixPromptWithoutAReviewNamesTheExternalFileAndTheHeadAlone(t *testing.T) {
	d := fixFixture()
	d.NoReview = true // ReviewURL, ReviewFile and ReviewerLogin still set: the branch names none of them
	got, err := RenderPrompt(prompt(t, "fix.md"), d)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{d.ExternalFile, "`" + d.HeadSHA + "`", "magnum has not reviewed the head of " + d.URL,
		"no re-review of magnum's follows your push", "the skill's turn without a review"} {
		if !strings.Contains(got, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, got)
		}
	}
	for _, leak := range []string{d.ReviewURL, d.ReviewFile, d.ReviewerLogin, "found nothing", "Fix the findings"} {
		if strings.Contains(got, leak) {
			t.Errorf("the prompt names %q:\n%s", leak, got)
		}
	}
}

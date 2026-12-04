package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// mergeClasses edit the probe's merge facts (probeMerge) into each class
// the merge judge decides for an approved PR, with the words the judge
// then says of it ("" for a merge it leaves to you).
func mergeClasses() map[string]func(*waits.MergeFacts) {
	older := strings.Repeat("b9", 20)
	return map[string]func(*waits.MergeFacts){
		"magnum cannot read the merge past": func(f *waits.MergeFacts) { f.MergePast = nil },
		"a new approval": func(f *waits.MergeFacts) {
			f.Rules.LastPushApproval = true
			f.Approvals = []waits.Approval{{Login: "rev-ann", Commit: older, At: mergeReadAt}}
		},
		"you can merge past the block":    func(*waits.MergeFacts) {},
		"you cannot merge past the block": func(f *waits.MergeFacts) { f.MergePast.Can = false },
		"CI red":                          ciRed,
		"conflicts":                       func(f *waits.MergeFacts) { f.MergeState = "DIRTY" },
	}
}

// Rule 8 comes before rules 9 and 10 (spec 5.3): an approved PR that
// changes a migration no staging ran deploys to a staging first, whatever
// the merge judge says of its merge. The row leads with staging's words,
// keeps the judge's after them, needs you, and E is its move. Before, only
// a merge the judge left to you deployed first, so a merge magnum could not
// judge sent you to GitHub's button without the deploy.
func TestTheDeployComesFirstWhateverTheMergeJudgeSays(t *testing.T) {
	words := staging.DeployBeforeMergeWords([]string{theMigration})
	for name, edit := range mergeClasses() {
		r := stagedRig(t)
		var why string
		r.own(91, 4601, func(v *PRState) {
			f := probeMerge()
			edit(&f)
			judged := f
			judged.Head, judged.Decision = prHead, "APPROVED"
			why = waits.JudgeMerge(judged, screenNow).Why
			approvedWith(v, f, "nothing open at a1b2c3d")
			v.Files = []string{"app/models/metric.rb", theMigration}
			v.Stagings = []engine.StagingEnv{{Env: "void", State: "none"}, {Env: "bart", State: "none"}, {Env: "bastion", State: "none"}}
		})
		row := rowOf(t, r.data(time.Time{}), "#4601")
		on := row.WaitsOn[0]
		if !row.DeployFirst || row.Move != deployMove || row.Group != tui.GroupNeedsYou || !on.OnYou || !strings.HasPrefix(on.What, words) {
			t.Errorf("%s: %+v, move %q, group %v; want the staging deploy first, on you, with E", name, on, row.Move, row.Group)
		}
		if !strings.Contains(on.What, why) {
			t.Errorf("%s: %q drops the judge's words %q", name, on.What, why)
		}
	}
}

// The same for the PR of a published task, whose row goes through
// taskDeployFirst (your own PRs' through deployWait directly): its change is
// the ready card's, and a merge the judge leaves to you is not what puts the
// deploy first, the approval is. An approved PR whose merge the judge does
// not leave to you (magnum cannot read the merge past, a new approval, CI
// red, a conflict) still leads with staging's words, needs you, and E is its
// move; the judge's words follow.
func TestAPublishedTasksDeployComesFirstWhateverTheMergeJudgeSays(t *testing.T) {
	words := staging.DeployBeforeMergeWords([]string{theMigration})
	for name, edit := range mergeClasses() {
		t.Run(name, func(t *testing.T) {
			r := stagedRig(t)
			task := r.publishedTask("PR-12325", 4602)
			r.changes(task.ID, "app/models/metric.rb", theMigration)
			r.stagingRecord(4602, "none", "none", "none")
			var why string
			r.pr(4602, func(v *PRState) {
				f := probeMerge()
				edit(&f)
				judged := f
				judged.Head, judged.Decision = prHead, "APPROVED"
				why = waits.JudgeMerge(judged, screenNow).Why
				approvedWith(v, f, "nothing open at a1b2c3d")
			})
			row := rowOf(t, r.data(time.Time{}), "PR-12325")
			if len(row.WaitsOn) == 0 {
				t.Fatalf("the row %+v waits on nothing", row)
			}
			on := row.WaitsOn[0]
			if !row.DeployFirst || row.Move != deployMove || row.Group != tui.GroupNeedsYou || !on.OnYou || !strings.HasPrefix(on.What, words) {
				t.Errorf("%+v, move %q, group %v; want the staging deploy first, on you, with E", on, row.Move, row.Group)
			}
			if !strings.Contains(on.What, why) {
				t.Errorf("%q drops the judge's words %q", on.What, why)
			}
		})
	}
}

// ciRed makes the probe's required check fail at the head.
func ciRed(f *waits.MergeFacts) { f.CI = waits.RequiredCI{Owed: []string{"Completion"}} }

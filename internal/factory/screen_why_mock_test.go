package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// TestDeskWhyMockData writes home's data as the factory's screen builds it
// for the desk's Part C mock, into the directory MAGNUM_DESK_MOCK names
// (skipped without it): whyRig's tasks and PRs, tasks on you for an agent's
// dialog, a branch that moved and a gh identity, a task's PR whose migration
// no staging env ran (a staging deploy before the merge), and your PRs whose
// CI failed, that nobody was asked to review, whose CI runs and whose
// reviewer was asked, on the staging envs staging-a, staging-b and
// staging-c. The tui's TestFactoryDeskWhyMock draws it with the real
// screen (data.json: the clock and the data).
func TestDeskWhyMockData(t *testing.T) {
	dir := os.Getenv("MAGNUM_DESK_MOCK")
	if dir == "" {
		t.Skip("MAGNUM_DESK_MOCK names no directory")
	}
	envs := []config.FactoryStaging{{Name: "staging-a", Branch: "staging-a"}, {Name: "staging-b", Branch: "staging-b"},
		{Name: "staging-c", Branch: "staging-c"}}
	r := newScreenRig(t)
	r.cfg.Factory.Repos[0].Staging = envs
	whyRigOn(r)
	r.at(25 * time.Minute)
	for _, m := range []struct {
		key, title, what string
		b                because
	}{
		{"PR-12360", "Points on copy", "the fx-writer agent shows a prompt the factory does not know: Allow this edit of db/seeds.rb?",
			becauseAgentDialog},
		{"PR-12361", "Cart totals", "origin/PR-12361 moved after your push: its head is 9f8e7d6, not a1b2c3d", becauseBranchMoved},
		{"PR-12362", "Widget copy", "gh acts as alice, not zhuravel: run gh auth switch, then r", becauseNoIdentity},
	} {
		task := r.task(m.key, "bug", m.title, registry.TaskActive, "publish", "", "")
		r.move(task, registry.TaskNeedsYou, waitsYou, m.what, func(u *registry.TaskUpdate) { u.Because(m.b.words) })
	}
	record := func(pr int, states ...string) {
		r.stagingRecord(pr, states...)
		for i := range r.stagings[pr] {
			r.stagings[pr][i].Env = envs[i].Name
		}
	}
	task := r.publishedTask("PR-12350", 4550)
	r.changes(task.ID, "app/models/metric.rb", theMigration, "spec/models/metric_spec.rb")
	record(4550, "none", "outdated", "none")
	r.pr(4550, approvedIdle)
	r.own(31, 4651, func(v *PRState) {
		reviewedAt(v, [4]int{0, 0, 0, 2}, store.VerdictNonBlocking)
		v.CI = &tui.CIInfo{State: "failed", Failed: 1, Required: []tui.CheckState{{Name: "Completion", Label: "Completion", State: "failed"}}}
	})
	r.own(32, 4652, func(v *PRState) {
		reviewedAt(v, [4]int{}, store.VerdictClean)
		v.Gate = &store.ReviewGate{Decision: "REVIEW_REQUIRED"}
	})
	r.own(33, 4653, func(v *PRState) {
		reviewedAt(v, [4]int{}, store.VerdictClean)
		v.CI = &tui.CIInfo{State: "pending", Total: 41, Passed: 25, Pending: 16}
	})
	r.own(34, 4654, func(v *PRState) {
		reviewedAt(v, [4]int{}, store.VerdictClean)
		v.Gate = &store.ReviewGate{Decision: "REVIEW_REQUIRED"}
		v.Asked = []ReviewAsk{{Who: "rev-ann", At: screenNow.Add(-2 * time.Hour)}}
	})
	d := r.data(time.Time{})
	out, err := json.MarshalIndent(struct {
		Now  time.Time
		Data tui.FactoryData
	}{screenNow, d}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
}

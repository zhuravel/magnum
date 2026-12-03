package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/tui"
)

// theSecondMigration is the second migration of the live shape's PR.
const theSecondMigration = "db/migrate/20261109010204_backfill_metric_rows.rb"

// heldA is the older commit of the PR every env of the live shape holds.
const heldA = "5e6f7a8a0c0ffee0000000000000000000000000"

// ranCells writes staging.json as the factory daemon does: task id's PR
// number pr outdated on each of theStagings, holding heldA one commit
// behind the head, with ran of the head's migrations run there
// (staging.EnvStatus.Ran), each seen an hour ago.
func (r *screenRig) ranCells(id int64, pr, ran int) {
	r.t.Helper()
	e := stagingScreenTask{PR: pr}
	for _, s := range theStagings {
		e.Cells = append(e.Cells, stagingFileCell{Name: s.Name, State: "outdated", Seen: screenNow.Add(-time.Hour), In: heldA, Behind: 1, Ran: ran})
	}
	b, err := json.Marshal(stagingScreen{Tasks: map[int64]stagingScreenTask{id: e}})
	if err != nil {
		r.t.Fatal(err)
	}
	p := r.layout.FactoryStaging()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// ranRecord is the review daemon's record of your PR in the live shape:
// outdated on each of theStagings, holding heldA one commit behind the
// head, with ran of the head's migrations run there.
func ranRecord(ran int) []engine.StagingEnv {
	out := make([]engine.StagingEnv, len(theStagings))
	for i, s := range theStagings {
		out[i] = engine.StagingEnv{Env: s.Name, State: "outdated", InTip: heldA, Behind: 1, Ran: ran}
	}
	return out
}

// The live shape: the PR added two migrations, every env took its older
// commit A (outdated: one commit behind), and the push after A changed no
// migration, so the staging read says each env ran the head's migrations
// there (Ran 2). The rule is satisfied: a published task's row and your own
// PR's keep the merge words, with no deploy first, and their card's cells
// carry staging's words of each env ("holds 5e6f7a8, one commit behind;
// both migrations ran here"), which its STAGINGS line says. An env whose
// read says Ran 0 (the head edited, added or removed a migration, or the
// comparison could not be read) keeps today's line, its words and E first,
// and no words on the card. While a deploy of the head runs, an env that
// ran the head's migrations leaves the merge words too. Before, the line
// came back after every push.
func TestAPRWhoseMigrationsRanAtAnOlderCommitKeepsTheMergeWords(t *testing.T) {
	const ran = "holds 5e6f7a8, one commit behind; both migrations ran here"
	paths := []string{"app/controllers/metrics_controller.rb", theMigration, theSecondMigration}
	words := staging.DeployBeforeMergeWords([]string{theMigration, theSecondMigration})
	cardRan := func(t *testing.T, cells []tui.StagingCell, want string) {
		t.Helper()
		if len(cells) != len(theStagings) {
			t.Fatalf("the card's cells %+v, want one per env", cells)
		}
		for _, c := range cells {
			if c.State != "outdated" || c.Ran != want {
				t.Errorf("the card's %s: %s, ran %q; want outdated, ran %q", c.Name, c.State, c.Ran, want)
			}
		}
	}
	t.Run("a task, its migrations ran", func(t *testing.T) {
		r := stagedRig(t)
		task := r.publishedTask("PR-12324", 4534)
		r.changes(task.ID, paths...)
		r.ranCells(task.ID, 4534, 2)
		r.pr(4534, approvedIdle)
		d := r.data(time.Time{})
		wantMerge(t, rowOf(t, d, "PR-12324"))
		cardRan(t, d.Cards[task.ID].Task.Stagings, ran)
	})
	t.Run("a task, its migrations differ or cannot be told", func(t *testing.T) {
		r := stagedRig(t)
		task := r.publishedTask("PR-12324", 4534)
		r.changes(task.ID, paths...)
		r.ranCells(task.ID, 4534, 0)
		r.pr(4534, approvedIdle)
		d := r.data(time.Time{})
		row := rowOf(t, d, "PR-12324")
		want := tui.WaitsOn{Who: tui.WaitsOnYou, What: words + " · " + approvedWhy, Short: "deploy to a staging before the merge", OnYou: true}
		if row.Group != tui.GroupNeedsYou || row.WaitsOn[0] != want || row.Move != "E deploys to a staging" || !row.DeployFirst {
			t.Errorf("the row: %+v, want %+v and E's deploy first", row, want)
		}
		cardRan(t, d.Cards[task.ID].Task.Stagings, "")
	})
	t.Run("your PR, its migrations ran", func(t *testing.T) {
		r := stagedRig(t)
		r.own(91, 4601, func(v *PRState) {
			approvedIdle(v)
			v.Files, v.Stagings = paths, ranRecord(2)
		})
		d := r.data(time.Time{})
		row := rowOf(t, d, "#4601")
		if row.Group != tui.GroupNeedsYou || row.Move != "merge #4601 on GitHub" || row.DeployFirst || row.WaitsOn[0].What != approvedWhy {
			t.Errorf("the row: %+v, want the merge", row)
		}
		cardRan(t, d.Cards[-91].Task.Stagings, ran)
	})
	t.Run("your PR, its migrations differ or cannot be told", func(t *testing.T) {
		r := stagedRig(t)
		r.own(91, 4601, func(v *PRState) {
			approvedIdle(v)
			v.Files, v.Stagings = paths, ranRecord(0)
		})
		d := r.data(time.Time{})
		row := rowOf(t, d, "#4601")
		if row.Group != tui.GroupNeedsYou || row.Move != "E deploys to a staging" || !row.DeployFirst || !strings.HasPrefix(row.WaitsOn[0].What, words) {
			t.Errorf("the row: %+v, want the line with E first", row)
		}
		cardRan(t, d.Cards[-91].Task.Stagings, "")
	})
	t.Run("a deploy of the head runs: its migrations ran, so the merge", func(t *testing.T) {
		r := stagedRig(t)
		task := r.publishedTask("PR-12324", 4534)
		r.changes(task.ID, paths...)
		r.ranCells(task.ID, 4534, 2)
		r.pr(4534, func(v *PRState) { approvedIdle(v); v.DeployingHead = true })
		wantMerge(t, rowOf(t, r.data(time.Time{}), "PR-12324"))
	})
	t.Run("no factory daemon: every cell unknown, no words", func(t *testing.T) {
		r := stagedRig(t)
		task := r.publishedTask("PR-12324", 4534)
		r.changes(task.ID, paths...)
		r.ranCells(task.ID, 4534, 2)
		r.pr(4534, approvedIdle)
		d, err := ScreenData(r.ctx, r.reg, r.agents, screenNow, time.Time{}, ScreenOptions{Config: r.cfg, Layout: r.layout, Magnum: r.magnum,
			DaemonDown: true})
		if err != nil {
			t.Fatal(err)
		}
		wantMerge(t, rowOf(t, d, "PR-12324"))
		for _, c := range d.Cards[task.ID].Task.Stagings {
			if c.State != "unknown" || c.Ran != "" {
				t.Errorf("the card's %s while no daemon runs: %s, ran %q; want unknown, no words", c.Name, c.State, c.Ran)
			}
		}
	})
}

package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// theSecondMigration is the second migration of the live shape's PR.
const theSecondMigration = "db/migrate/20261109010204_backfill_metric_rows.rb"

// heldA is the older commit of the PR every env of the live shape holds.
const heldA = "5e6f7a8a0c0ffee0000000000000000000000000"

// ranCells makes the review daemon's staging record of PR number pr the
// live shape (ranRecord(ran)), which the rig's pr gives it.
func (r *screenRig) ranCells(pr, ran int) {
	r.t.Helper()
	if r.stagings == nil {
		r.stagings = map[int][]engine.StagingEnv{}
	}
	r.stagings[pr] = ranRecord(ran)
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
		r.ranCells(4534, 2)
		r.pr(4534, approvedIdle)
		d := r.data(time.Time{})
		wantMerge(t, rowOf(t, d, "PR-12324"))
		cardRan(t, d.Cards[task.ID].Task.Stagings, ran)
	})
	t.Run("a task, its migrations differ or cannot be told", func(t *testing.T) {
		r := stagedRig(t)
		task := r.publishedTask("PR-12324", 4534)
		r.changes(task.ID, paths...)
		r.ranCells(4534, 0)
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
		r.ranCells(4534, 2)
		r.pr(4534, func(v *PRState) { approvedIdle(v); v.DeployingHead = true })
		wantMerge(t, rowOf(t, r.data(time.Time{}), "PR-12324"))
	})
	t.Run("no factory daemon: the cells are still the review daemon's record", func(t *testing.T) {
		r := stagedRig(t)
		task := r.publishedTask("PR-12324", 4534)
		r.changes(task.ID, paths...)
		r.ranCells(4534, 2)
		r.pr(4534, approvedIdle)
		d, err := ScreenData(r.ctx, r.reg, r.agents, screenNow, time.Time{}, ScreenOptions{Config: r.cfg, Layout: r.layout, Magnum: r.magnum,
			DaemonDown: true})
		if err != nil {
			t.Fatal(err)
		}
		wantMerge(t, rowOf(t, d, "PR-12324"))
		cardRan(t, d.Cards[task.ID].Task.Stagings, ran)
	})
}

// The head check holds for a task's row as for your own PR's: a record the
// review daemon wrote for an older head, which says every env ran both
// migrations, is shown unknown ("the head moved since the last read"),
// with no Ran words and no facts of the old head, and asks no deploy
// before the merge until the daemon reads the new head. Before, a task's
// cells were the factory's own file, which no read tied to a head.
func TestATasksCellsOfARecordOfAnOlderHeadAreUnknown(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	head, older := strings.Repeat("ab", 20), strings.Repeat("cd", 20)
	cfg := selfConfig()
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", Base: "master", Staging: theStagings}}
	paths := []string{theMigration, theSecondMigration}
	pr := magnumPR(t, st, 7, head, func(g *store.GitHubPR) { g.Files = &store.PRFiles{HeadSHA: head, Paths: paths} })
	setKV(t, st, store.KVDaemonLastTick, store.FormatTime(time.Now()))
	old := ranRecord(2)
	for i := range old {
		old[i].Live, old[i].After, old[i].AfterN, old[i].AfterRead = true, []string{"app/a.rb"}, 1, true
	}
	setKV(t, st, engine.KVPRStaging(pr.ID), engine.StagingRecord{Head: older, Envs: old})
	ref := PRRef{Repo: "example/shop", Number: 7}
	states, err := NewMagnum(l, cfg).PRStates(ctx, []PRRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	cells := taskCells(cfg, ref, states[ref], true)
	if len(cells) != len(theStagings) {
		t.Fatalf("cells %+v, want one per env", cells)
	}
	for _, c := range cells {
		if c.Facts == nil || c.Facts.State != waits.StateUnknown || c.Facts.Why != "the head moved since the last read" || c.Ran != "" ||
			c.Facts.Ran != 0 || c.Facts.Holds != "" || c.Facts.After != nil {
			t.Errorf("%s: %+v, facts %+v; want unknown, the head moved, nothing of the old head", c.Name, c, c.Facts)
		}
	}
	if _, needed := staging.DeployBeforeMerge(paths, recordEnvs(states[ref].Stagings)); needed {
		t.Error("a record of an older head asks the deploy before the merge")
	}

	setKV(t, st, engine.KVPRStaging(pr.ID), engine.StagingRecord{Head: head, Envs: old}) // the daemon read the new head
	if states, err = NewMagnum(l, cfg).PRStates(ctx, []PRRef{ref}); err != nil {
		t.Fatal(err)
	}
	for _, c := range taskCells(cfg, ref, states[ref], true) {
		if c.Facts == nil || c.Facts.State != waits.StateOutdated || c.Facts.Ran != 2 || c.Ran == "" {
			t.Errorf("%s of a record of the head: %+v, facts %+v; want outdated, both migrations ran", c.Name, c, c.Facts)
		}
	}
}

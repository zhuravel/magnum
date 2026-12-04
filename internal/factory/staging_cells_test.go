package factory

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// cellStagings are this file's repository's three staging environments,
// in the config's order: placeholders, not the follow rig's theStagings.
var cellStagings = []config.FactoryStaging{{Name: "staging-a", Branch: "staging-a"}, {Name: "staging-b", Branch: "staging-b"},
	{Name: "staging-c", Branch: "staging-c"}}

// deskRecord is a review daemon's record of a PR at head on cellStagings:
// the first env holds an older commit one behind (live, what came after it
// read, pushed by you, magnum's own deploys off), the second the head live,
// the third none, the PR going to the first env first.
func deskRecord(head, older string, at time.Time) []engine.StagingEnv {
	return []engine.StagingEnv{
		{Env: cellStagings[0].Name, State: "outdated", InTip: older, Behind: 1, Ran: 1, Live: true, DeployedAt: at, PushedAt: at.Add(-time.Minute),
			After: []string{"app/models/metric.rb"}, AfterN: 1, AfterRead: true, By: "you", ByAt: at, Auto: waits.AutoOff},
		{Env: cellStagings[1].Name, State: "latest", InTip: head, Live: true, DeployedAt: at, PushedAt: at.Add(-time.Minute), By: "magnum", ByAt: at},
		{Env: cellStagings[2].Name, State: "none", Auto: waits.AutoFirst, AutoWhy: cellStagings[0].Name},
	}
}

// A published task's row and your own PR's row draw their staging cells
// from one record: the review daemon's (kv pr.<id>.staging), read by
// PRStates for a task's PR and by OwnPRs for yours alike, each env's facts
// the record's (what it holds, what came after, who pushed it, magnum's
// own deploy's mark). On the screen, a task's PR and your own PR with the
// same record have the same cells, row and card. Nothing the cells keep is
// relative to a clock ("3m ago"): the painter draws ages from its own.
// Before, a task's cells were the factory daemon's own staging.json, a
// second source with no head check and no reasons.
func TestATaskRowAndAnOwnRowReadTheSameStagingRecord(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	head, older := strings.Repeat("ab", 20), strings.Repeat("cd", 20)
	at := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	cfg := selfConfig()
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", Base: "master", Staging: cellStagings}}
	pr := magnumPR(t, st, 7, head, func(g *store.GitHubPR) {
		g.Files = &store.PRFiles{HeadSHA: head, Paths: []string{"app/a.rb", theMigration}}
	})
	setKV(t, st, store.KVDaemonLastTick, store.FormatTime(time.Now()))
	rec := deskRecord(head, older, at)
	setKV(t, st, engine.KVPRStaging(pr.ID), engine.StagingRecord{Head: head, Envs: rec})
	ref := PRRef{Repo: "example/shop", Number: 7}
	own, err := NewMagnum(l, cfg).OwnPRs(ctx)
	if err != nil || len(own) != 1 {
		t.Fatalf("OwnPRs = %+v, %v; want #7", own, err)
	}
	states, err := NewMagnum(l, cfg).PRStates(ctx, []PRRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	task := states[ref]
	if !reflect.DeepEqual(task.Stagings, own[0].Stagings) {
		t.Fatalf("PRStates' record %+v, OwnPRs' %+v: want one", task.Stagings, own[0].Stagings)
	}
	if !reflect.DeepEqual(own[0].Stagings, rec) {
		t.Errorf("the record read %+v, want the review daemon's %+v", own[0].Stagings, rec)
	}
	taskCells, ownCells := taskCells(cfg, ref, task, true), recordCells(own[0])
	if !reflect.DeepEqual(taskCells, ownCells) {
		t.Errorf("a task's cells %+v, your PR's %+v: want the same", taskCells, ownCells)
	}
	f := taskCells[0].Facts
	if f == nil || f.Holds != older || f.By != "you" || f.Auto != waits.AutoOff || !f.Live || !f.AfterRead || !slices.Equal(f.After, rec[0].After) ||
		!f.OwnRead || !slices.Equal(f.PROwnMigrations, []string{theMigration}) || !f.OnAnother {
		t.Errorf("the first env's facts %+v, want the record's with the PR's own migration and the PR on another env", f)
	}
	if why, _ := waits.EnvReason(*f); why != waits.WhyAutoOff {
		t.Errorf("the first env's reason %s, want %s", why, waits.WhyAutoOff)
	}
	relative := regexp.MustCompile(`\bago\b|\b\d+[smhd]\b`)
	for _, c := range taskCells {
		if s := fmt.Sprintf("%+v %+v", c, *c.Facts); relative.MatchString(s) {
			t.Errorf("%s keeps a relative time: %s", c.Name, s)
		}
	}

	r := stagedRig(t)
	task4534 := r.publishedTask("PR-12324", 4534)
	r.stagings = map[int][]engine.StagingEnv{4534: rec}
	r.pr(4534, func(v *PRState) { v.Files = []string{"app/a.rb", theMigration} })
	r.own(91, 4601, func(v *PRState) { v.Files, v.Stagings = []string{"app/a.rb", theMigration}, rec })
	d := r.data(time.Time{})
	taskRow, ownRow := rowOf(t, d, "PR-12324"), rowOf(t, d, "#4601")
	if len(taskRow.Stagings) != len(cellStagings) || !reflect.DeepEqual(taskRow.Stagings, ownRow.Stagings) {
		t.Errorf("the task's row cells %+v, your PR's %+v: want the same record's", taskRow.Stagings, ownRow.Stagings)
	}
	if !reflect.DeepEqual(d.Cards[task4534.ID].Task.Stagings, d.Cards[-91].Task.Stagings) {
		t.Errorf("the task's card cells %+v, your PR's %+v: want the same", d.Cards[task4534.ID].Task.Stagings, d.Cards[-91].Task.Stagings)
	}
}

// A published task whose PR magnum cannot tell has every env of its
// repository unknown, saying why: magnum does not watch the PR's
// repository (it keeps no staging record there), its registry has no row
// of the PR yet, its read of the registry failed, or it has no record of
// the PR. Before, such a task's cells were the factory daemon's own read,
// which no surface of magnum's showed.
func TestAnUnwatchedTasksCellsSayMagnumDoesNotWatchIt(t *testing.T) {
	for name, c := range map[string]struct {
		set func(r *screenRig)
		why string
	}{
		"not watched": {func(r *screenRig) { r.pr(4534, func(v *PRState) { v.Watched, v.OpenWatch = false, false }) }, "magnum does not watch #4534"},
		"not found":   {func(r *screenRig) { r.pr(4534, func(v *PRState) { v.Found = false }) }, "magnum has not read #4534 yet"},
		"read failed": {func(r *screenRig) { r.magnum.setPRErr(errors.New("database is locked")) }, "magnum's registry could not be read"},
		"no record":   {func(r *screenRig) { r.pr(4534, nil) }, "not read yet"},
	} {
		t.Run(name, func(t *testing.T) {
			r := stagedRig(t)
			task := r.publishedTask("PR-12324", 4534)
			c.set(r)
			d := r.data(time.Time{})
			row := rowOf(t, d, "PR-12324")
			if len(row.Stagings) != len(theStagings) { // the shared rig's envs (stagedRig)
				t.Fatalf("cells %+v, want one per env", row.Stagings)
			}
			for i, cell := range row.Stagings {
				if cell.Name != theStagings[i].Name || cell.State != "unknown" || cell.Facts == nil || cell.Facts.State != waits.StateUnknown ||
					cell.Facts.Why != c.why {
					t.Errorf("cell %d: %+v, facts %+v; want %s unknown: %q", i, cell, cell.Facts, theStagings[i].Name, c.why)
				}
			}
			if !reflect.DeepEqual(d.Cards[task.ID].Task.Stagings, row.Stagings) {
				t.Errorf("the card's cells %+v, want the row's", d.Cards[task.ID].Task.Stagings)
			}
		})
	}
	r := stagedRig(t)
	r.cfg.Factory.Repos[0].Staging = nil
	r.publishedTask("PR-12324", 4534)
	r.pr(4534, func(v *PRState) { v.Watched = false })
	if cells := rowOf(t, r.data(time.Time{}), "PR-12324").Stagings; cells != nil {
		t.Errorf("a repository without staging envs: cells %+v, want none", cells)
	}
}

// A deploy of the head that runs on an env (PRState.DeployingEnvs, from
// the live deploy records) makes that env's cell say deploying, whatever
// the env still holds, and no other env's; the record's word stays its
// state.
func TestADeployOfTheHeadReadsDeployingOnItsEnv(t *testing.T) {
	st := PRState{Files: []string{theMigration}, DeployingEnvs: []string{cellStagings[0].Name},
		Stagings: deskRecord(prHead, olderHead, screenNow.Add(-time.Hour))}
	cells := recordCells(st)
	if k := waits.KindOf(*cells[0].Facts); k != waits.KindDeploying || cells[0].State != "outdated" {
		t.Errorf("the env a deploy of the head runs on: %s (%s), want deploying over outdated", k, cells[0].State)
	}
	if why, words := waits.EnvReason(*cells[0].Facts); why != "" || words != "" {
		t.Errorf("it says why it is behind: %s %q", why, words)
	}
	for _, c := range cells[1:] {
		if c.Facts.HeadDeploying {
			t.Errorf("%s: deploying, want only %s", c.Name, cellStagings[0].Name)
		}
	}

	// You pushed and pressed E at once: the record is still of the older
	// head (each env unknown, as engine.StagingShown shows it), and the
	// env the deploy of the new head runs on says deploying all the same.
	moved := make([]engine.StagingEnv, len(cellStagings))
	for i, s := range cellStagings {
		moved[i] = engine.StagingEnv{Env: s.Name, State: "unknown", Why: staging.HeadMoved}
	}
	cells = recordCells(PRState{Files: []string{theMigration}, DeployingEnvs: []string{cellStagings[0].Name}, Stagings: moved})
	if k := waits.KindOf(*cells[0].Facts); k != waits.KindDeploying || cells[0].State != "unknown" {
		t.Errorf("a deploy of the head over a record of an older head: %s (%s), want deploying over unknown", k, cells[0].State)
	}
	if k := waits.KindOf(*cells[1].Facts); k != waits.KindUnknown {
		t.Errorf("an env no deploy runs on, of an older head's record: %s, want unknown", k)
	}
}

// A cell keeps when its env was last read well (the record's ReadAt), so
// the card draws a stale read's age at paint time, not the age the tick
// wrote into its why.
func TestACellKeepsTheTimeOfItsEnvsLastGoodRead(t *testing.T) {
	at := screenNow.Add(-40 * time.Minute)
	cells := recordCells(PRState{Stagings: []engine.StagingEnv{
		{Env: cellStagings[0].Name, State: "unknown", Why: waits.StaleWords(10 * time.Minute), ReadAt: at}}})
	if f := cells[0].Facts; f == nil || !f.ReadAt.Equal(at) {
		t.Fatalf("the cell's facts %+v, want the read time %v", f, at)
	}
	if got, want := waits.EnvLine(cellStagings[0].Name, *cells[0].Facts, screenNow), waits.StaleWords(40*time.Minute); !strings.Contains(got, want) {
		t.Errorf("the card's line %q, want %q", got, want)
	}
}

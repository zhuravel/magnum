package factory

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/pipeline"
)

// A fix cycle's local round runs under its PR work (<PR work>/local-review)
// and may write nothing at its folder's top for hours: the factory
// registry's open review cycle of the PR work keeps its round folders
// however old, and the sweep takes them once the cycle ended.
func TestTheFactorysSweepKeepsAFixCyclesLocalRoundInFlightHoweverOld(t *testing.T) {
	r := newReviewRig(t, result())
	w, err := r.reg.EnsurePRWork(r.ctx, "example/shop", 4530)
	if err != nil {
		t.Fatal(err)
	}
	cy, err := r.reg.BeginWorkCycle(r.ctx, w.ID, "abc1234", "skill")
	if err != nil {
		t.Fatal(err)
	}
	round := filepath.Join(r.e.workDir(w), "local-review", "1-local-cccccc")
	head := filepath.Join(round, "reviews", "example", "shop", "900003", "abc1234def56")
	leftInReport(t, head)
	ageTree(t, round, r.e.now().Add(-3*time.Hour))
	r.e.sweepLocalReports(r.ctx, r.e.now())
	if !present(filepath.Join(head, "own-head")) {
		t.Fatal("the sweep took the folder of a fix cycle's local round in flight three hours quiet")
	}
	if err := r.reg.EndCycle(r.ctx, cy.ID, "abc1234", "", registry.ExitClean, 0); err != nil {
		t.Fatal(err)
	}
	r.e.sweepLocalReports(r.ctx, r.e.now())
	if present(filepath.Join(head, "own-head")) || !present(filepath.Join(head, pipeline.FactoryRoundDir)) {
		t.Fatalf("once its cycle ended: own-head there %v, local-round there %v; want only local-round",
			present(filepath.Join(head, "own-head")), present(filepath.Join(head, pipeline.FactoryRoundDir)))
	}
}

// A sweep that cannot read the PR work of an open review cycle cannot tell
// where that cycle's local rounds run: it removes nothing, not even an ended
// task's round folder two hours quiet.
func TestTheFactorysSweepRemovesNothingWhenItCannotReadAnOpenCyclesPRWork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factory.db")
	h := newHarness(t, func(d *Deps) { d.Registry = registrytest.OpenFile(t, path, registry.Options{Clock: d.Clock}) })
	ended := filepath.Join(h.layout.FactoryTaskDir(7), "local-review", "1-local-aaaaaa")
	head := filepath.Join(ended, "reviews", "example", "shop", "900001", "abc1234def56")
	leftInReport(t, head)
	ageTree(t, ended, h.e.now().Add(-2*time.Hour))
	w, err := h.reg.EnsurePRWork(h.ctx, "example/shop", 4530)
	if err != nil {
		t.Fatal(err)
	}
	cy, err := h.reg.BeginWorkCycle(h.ctx, w.ID, "abc1234", "skill")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`UPDATE review_cycles SET pr_work_id = ? WHERE id = ?`, w.ID+1000, cy.ID); err != nil {
		t.Fatal(err) // the cycle names a PR work the registry cannot give
	}
	if _, err := h.reg.PRWorkByID(h.ctx, w.ID+1000); err == nil {
		t.Fatal("the PR work of the open cycle can be read")
	}
	h.e.sweepLocalReports(h.ctx, h.e.now())
	if !present(filepath.Join(head, "own-head")) {
		t.Fatal("a sweep that could not read an open cycle's PR work removed an ended task's round folder")
	}
}

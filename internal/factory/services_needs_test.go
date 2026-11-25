package factory

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/services"
)

// pgAddr is the Postgres a listed postgres checks when no env names one.
const pgAddr = "127.0.0.1:5432"

// pgKey is the key of the machine's Postgres's hold.
var pgKey = serviceHoldKey(services.Service{Kind: services.KindPostgres, Network: "tcp", Addr: pgAddr})

// needsRig is a harness on a check of a fake machine, all of whose services
// answer, with a live task of example/shop and one of example/web at a stage
// that never passes; edit sets the sections of the config.
type needsRig struct {
	*taskRig
	web registry.Task
}

func newNeedsRig(t *testing.T, edit func(cfg *config.Config)) *needsRig {
	t.Helper()
	r := &needsRig{taskRig: &taskRig{m: &machine{down: map[string]bool{}}, runs: &calls{}}}
	r.harness = newHarness(t, withServices(r.m, &r.check))
	edit(r.cfg)
	r.live = r.task("PR-12340", registry.TaskActive, "investigate")
	web, err := r.reg.CreateTask(r.ctx, registry.Task{JiraKey: "PR-12500", Kind: "bug", Repo: "example/web", Title: "web",
		State: registry.TaskActive, Stage: "investigate"})
	if err != nil {
		t.Fatal(err)
	}
	r.web = web
	r.stage(config.FactoryStageAgents, func(_ context.Context, t registry.Task, _ config.FactoryStage) (bool, error) {
		r.runs.add(t.ID, r.clock.Now())
		return false, nil
	})
	return r
}

// ran is how many times task id's stage ran.
func (r *needsRig) ran(id int64) int {
	return len(slices.DeleteFunc(r.runs.list(), func(x int64) bool { return x != id }))
}

// A Postgres that is down stops the tasks of the repositories that need it
// alone: a task of example/web, which needs none, goes on. Only the MySQL's
// hold (and one with no service) stops every stage.
func TestAPostgresHoldLeavesAnotherRepositorysTaskGoing(t *testing.T) {
	r := newNeedsRig(t, func(cfg *config.Config) {
		cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", CopyName: "factory{n}", MaxCopies: 1, Services: []string{"postgres"}},
			{Repo: "example/web", CopyName: "web{n}", MaxCopies: 1}}
	})
	r.run(time.Minute)
	shop, web := r.ran(r.live.ID), r.ran(r.web.ID)
	r.m.set(pgAddr, true)
	r.run(10 * time.Minute)
	if n := r.ran(r.web.ID); n < web+10 {
		t.Fatalf("example/web's stage ran %d times while example/shop's Postgres refuses, want it going", n-web)
	}
	if n := r.ran(r.live.ID); n > shop+1 {
		t.Fatalf("example/shop's stage ran %d times while its Postgres refuses, want none past the first failed probe", n-shop)
	}
	if h := r.e.holds[pgKey]; h == nil || h.Reason != "Postgres on 127.0.0.1:5432 refuses" || h.Waits != "example/shop" || h.StopsEveryStage() {
		t.Fatalf("the hold %+v, want Postgres's, holding example/shop alone", h)
	}
	if b := r.e.Blocking(); len(b) != 1 || !strings.HasPrefix(b[0], "Postgres on 127.0.0.1:5432 refuses since ") ||
		!strings.HasSuffix(b[0], ": start it in your database app; the tasks and fixes of example/shop wait for it") {
		t.Fatalf("the blockers %q, want Postgres's line", b)
	}
}

// The factory's work of a repository whose [[pool]] lists postgres holds
// while Postgres refuses: the factory's needs take the pool's list too, as
// the review side's take the [[factory.repo]]'s.
func TestTheFactoryHoldsTheWorkOfARepositoryWhosePoolListsPostgres(t *testing.T) {
	r := newNeedsRig(t, func(cfg *config.Config) {
		cfg.Pools = []config.Pool{{Repo: "example/shop", SlotName: "review{n}", Max: 1, Services: []string{"postgres"}}}
		cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", CopyName: "factory{n}", MaxCopies: 1}}
	})
	r.run(time.Minute)
	shop := r.ran(r.live.ID)
	r.m.set(pgAddr, true)
	r.run(10 * time.Minute)
	if h := r.e.holds[pgKey]; h == nil || h.Waits != "example/shop" {
		t.Fatalf("the hold %+v, want Postgres's for example/shop", h)
	}
	if n := r.ran(r.live.ID); n > shop+1 {
		t.Fatalf("example/shop's stage ran %d times while the Postgres its pool lists refuses", n-shop)
	}
	r.m.set(pgAddr, false)
	r.run(2 * time.Minute)
	if h := r.e.holds[pgKey]; h != nil {
		t.Fatalf("the hold %+v once Postgres answers, want it lifted", h)
	}
	if n := r.ran(r.live.ID); n <= shop+1 {
		t.Fatal("example/shop's stage did not run again once Postgres answered")
	}
}

// At a start, the fix claim of a repository whose [[pool]] lists postgres,
// and whose [[factory.repo]] needs nothing by itself, waits for Postgres's
// first check: the start-up gate (serviceHold) takes the repository's
// services from the one map (services.ForFactoryRepo, the union), so it
// claims nothing while the probe it started has not answered, its fix.waits
// says it waits for the first check, nobody is told it needs them, and the
// loop starts once Postgres answers up. Mutant: the gate reads the factory
// block alone.
func TestAFixClaimWaitsAtAStartForThePostgresItsRepositorysPoolLists(t *testing.T) {
	r := newServiceRig(t)
	r.cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", CopyName: "factory{n}", MaxCopies: 2}}
	r.cfg.Pools = []config.Pool{{Repo: "example/shop", SlotName: "review{n}", Max: 1, Services: []string{config.ServicePostgres}}}
	r.fixes.handOver(shopPR)
	r.fixTick()
	r.m.holdDials(t)
	r.queueFix(shopPR, headA)
	r.tick()
	r.e.waitBackground()
	if n := r.copies.fixClaims(); n != 0 {
		t.Fatalf("%d claims before Postgres's first answer, want none", n)
	}
	if evs := r.eventsWith("fix.waits", "waits for the first check of Postgres on <host>:5432"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want one naming Postgres's first check", r.events(0, "fix.waits"))
	}
	noNeedsYou(t, r.harness, "before Postgres's first answer")
	r.m.answer()
	r.check.Wait()
	r.minute()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once Postgres answered up, want the loop's turn", n)
	}
}

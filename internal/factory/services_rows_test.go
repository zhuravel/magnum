package factory

import (
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// Rows of the factory's behaviours with a service of the machine down that
// no row pinned (P3-3 of dbdown's review: each mutant survived the whole
// package). None of them leans on the clone-wait fixture.

// runsOf is how many times task id's stage ran.
func (r *taskRig) runsOf(id int64) int {
	n := 0
	for _, ran := range r.runs.list() {
		if ran == id {
			n++
		}
	}
	return n
}

// fixReleases are the PR work ids whose fix checkouts the fake copies
// released (or tried to).
func (r *taskRig) fixReleases() []int64 {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	return slices.Clone(r.copies.fix.released)
}

// A down period keeps its service probed after the work that needed it
// ended: the task stops while MySQL is down past the grace (its blocker
// stands), and MySQL's answer still lifts the blocker and the hold, with the
// lift's alert. Mutant: the period no longer keeps the service wanted (no
// probe runs once the task stopped, and the blocker stands for good).
func TestABlockerWhoseWorkEndedLiftsWhenItsServiceAnswers(t *testing.T) {
	r := newTaskRig(t)
	r.m.set(mysqlAddr, true)
	r.run(4 * time.Minute)
	if b := r.e.Blocking(); len(b) != 1 {
		t.Fatalf("the blockers %q, want MySQL's", b)
	}
	if err := r.reg.TransitionTask(r.ctx, r.live.ID, nil, registry.TaskStopped, nil); err != nil {
		t.Fatal(err)
	}
	r.run(2 * time.Minute)
	r.m.set(mysqlAddr, false)
	r.run(2 * time.Minute)
	if h, b := r.e.holds[mysqlKey], r.e.Blocking(); h != nil || len(b) != 0 {
		t.Fatalf("the hold %+v and blockers %q once MySQL answered, want them lifted", h, b)
	}
	if evs := r.eventsWith("alert", "answers again after"); len(evs) != 1 {
		t.Fatalf("lift alerts %+v, want one", evs)
	}
}

// A fix checkout's release is not tried while a service its repository
// needs is down (its schema check would fail on it, with an event for each
// try): it waits, untried, and goes once the service answers. Mutant:
// payFixDebts tries it under the hold.
func TestAFixCheckoutsReleaseIsNotTriedWhileItsServiceIsDown(t *testing.T) {
	r := newTaskRig(t)
	r.m.set(mysqlAddr, true)
	r.run(3 * time.Minute) // MySQL's hold stands
	r.copies.mu.Lock()
	r.copies.fix.reserved = []FixReservation{{WorkID: 999, Checkout: "factory3", Repo: "example/shop", Number: 9}} // its work is gone
	r.copies.fix.releaseErr = errDBRefused
	r.copies.mu.Unlock()
	r.run(30 * time.Minute)
	if got := r.fixReleases(); len(got) != 0 {
		t.Fatalf("%d tries of the fix checkout's release while MySQL refuses, want none", len(got))
	}
	if evs := r.events(0, "fix.release"); len(evs) != 0 {
		t.Fatalf("fix.release events %+v while MySQL refuses, want none", evs)
	}
	r.copies.mu.Lock()
	r.copies.fix.releaseErr = nil
	r.copies.mu.Unlock()
	r.m.set(mysqlAddr, false)
	r.run(2 * time.Minute)
	if got := r.fixReleases(); len(got) == 0 {
		t.Fatal("the fix checkout was not released once MySQL answered")
	}
}

// A task's copy is not released while a service its repository needs is
// down: the done task's release waits, untried, and goes once the service
// answers. Mutant: payReleaseDebts tries it under the hold.
func TestATasksCopyReleaseIsNotTriedWhileItsServiceIsDown(t *testing.T) {
	r := newTaskRig(t)
	r.m.set(mysqlAddr, true)
	r.run(3 * time.Minute) // MySQL's hold stands
	done := r.task("PR-12345", registry.TaskDone, "publish")
	r.copies.reserve(done.ID, "factory2")
	r.copies.setReleaseErr(errDBRefused)
	r.run(30 * time.Minute)
	if got := r.copies.releases(); len(got) != 0 {
		t.Fatalf("%d tries of the done task's copy release while MySQL refuses, want none", len(got))
	}
	r.copies.setReleaseErr(nil)
	r.m.set(mysqlAddr, false)
	r.run(2 * time.Minute)
	if got := r.copies.releases(); !slices.Contains(got, done.ID) {
		t.Fatalf("released %v once MySQL answered, want the done task's copy", got)
	}
}

// redisRig is a task rig with a live task of example/web beside example/shop's
// (example/web needs no service of the machine) and example/shop's Redis down
// past the grace: its hold stands.
func redisRig(t *testing.T) (*taskRig, registry.Task) {
	t.Helper()
	r := newTaskRig(t)
	r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/web", CopyName: "web{n}", MaxCopies: 1})
	web, err := r.reg.CreateTask(r.ctx, registry.Task{JiraKey: "PR-12500", Kind: "bug", Repo: "example/web", Title: "web",
		State: registry.TaskActive, Stage: "investigate"})
	if err != nil {
		t.Fatal(err)
	}
	r.run(time.Minute)
	r.m.set(redisAddr, true)
	r.run(3 * time.Minute)
	if h := r.e.holds[serviceHoldKey(redisService)]; h == nil || h.Unchecked {
		t.Fatalf("the holds %v, want example/shop's Redis down", r.e.holds)
	}
	return r, web
}

// A Redis that is down stops the stages of the tasks of the repositories
// that need it alone: example/web's task goes on. Mutant: a Redis hold stops
// every task.
func TestARedisHoldLeavesAnotherRepositorysTasksGoing(t *testing.T) {
	r, web := redisRig(t)
	before := r.runsOf(web.ID)
	r.run(10 * time.Minute)
	if r.runsOf(web.ID) <= before {
		t.Fatal("example/web's stage did not run while example/shop's Redis was down")
	}
}

// A Redis that is down stops the stages of the tasks of the repositories
// that need it: example/shop's task runs no stage while it is down. Mutant:
// a Redis hold stops no task.
func TestARedisHoldStopsItsOwnRepositorysTasks(t *testing.T) {
	r, _ := redisRig(t)
	before := r.runsOf(r.live.ID)
	r.run(10 * time.Minute)
	if n := r.runsOf(r.live.ID) - before; n != 0 {
		t.Fatalf("example/shop's stage ran %d times while its Redis was down", n)
	}
}

// pingRig is a task rig whose ticks also ping MySQL (Deps.MySQL), the
// machine and the ping both up, a minute in.
func pingRig(t *testing.T) (*taskRig, *mysqlPing) {
	t.Helper()
	p := &mysqlPing{}
	r := newTaskRig(t, func(d *Deps) { d.MySQL = p.ping })
	r.run(time.Minute)
	return r, p
}

// A failed ping of MySQL whose fresh probe finds the server down is the
// service's hold, from now, never the infrastructure hold of a ping
// (causeMySQL) beside it: the server stopped between two probes, and the
// check's answer of 45 seconds before still said up. Mutant: the failed ping
// is causeMySQL's hold as before the check.
func TestAFailedPingWhoseFreshProbeFindsMySQLDownIsTheServicesHold(t *testing.T) {
	r, p := pingRig(t)
	p.set(true)
	r.m.set(mysqlAddr, true)
	r.clock.Add(15 * time.Second) // no probe is due: the answer is 45 seconds old
	r.tick()
	r.check.Wait()
	if h := r.e.holds[mysqlKey]; h == nil || !h.Since.Equal(r.clock.Now()) {
		t.Fatalf("the service's hold %+v, want MySQL's from the failed ping at %s", h, r.clock.Now())
	}
	if h := r.e.holds[HoldInfra]; h != nil {
		t.Fatalf("an infrastructure hold %+v beside the service's", h)
	}
}

// An older infrastructure hold of a failed ping (causeMySQL: the ping failed
// while the check's connect answered, a refused login) folds into the
// service's hold once the check finds MySQL down: one outage is one hold.
// Mutant: the ping's hold kept beside the service's.
func TestAnOlderMySQLPingHoldFoldsIntoTheServicesHold(t *testing.T) {
	r, p := pingRig(t)
	p.set(true)
	r.clock.Add(15 * time.Second)
	r.tick()
	r.check.Wait()
	if h := r.e.holds[HoldInfra]; h == nil || h.Reason != causeMySQL {
		t.Fatalf("the infrastructure hold %+v, want the failed ping's", h)
	}
	r.m.set(mysqlAddr, true) // then the server stops too
	r.run(2 * time.Minute)
	if h := r.e.holds[HoldInfra]; h != nil {
		t.Fatalf("the ping's hold %+v kept beside the service's", h)
	}
	hs, err := ReadHolds(r.layout)
	if err != nil || len(hs) != 1 || hs[0].Service.Kind == "" {
		t.Fatalf("holds.json %+v (%v), want the service's hold alone", hs, err)
	}
}

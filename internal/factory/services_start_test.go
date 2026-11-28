package factory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/services"
)

// The start-up gate (services.go, serviceHold): the factory's work that
// needs a service of the machine waits while the service's answer is
// unknown (none since the daemon started, or one too old), from the tick in
// which the work wants it, which starts its probe, until the next tick reads
// the answer; it is never said as needing you.

// redisService is example/shop's Redis as the check dials it.
var redisService = services.Service{Kind: services.KindRedis, Network: "tcp", Addr: redisAddr}

// noNeedsYou fails the test on a blocker or an alert of the factory's: an
// unknown service needs nobody.
func noNeedsYou(t *testing.T, h *harness, when string) {
	t.Helper()
	if b := h.e.Blocking(); len(b) != 0 {
		t.Fatalf("%s: blockers %q, want none", when, b)
	}
	if evs := h.events(0, "alert"); len(evs) != 0 {
		t.Fatalf("%s: alerts %+v, want none", when, evs)
	}
}

// The factory's cached "up" older than 2 × services.Interval is no answer:
// example/shop's MySQL and Redis answered 3 minutes ago, when other work
// wanted them, and no work wanted them since, so the fix queued now waits
// for a fresh check (its fix.waits says so) and claims nothing while the
// probe it started has not answered; it starts once that probe answers up.
// Before, the claim went by the old answer, and met a refusal the check had
// not seen.
func TestACachedUpOlderThanTwoIntervalsHoldsAFixClaimUntilAFreshProbeAnswers(t *testing.T) {
	r := newServiceRig(t)
	r.fixes.handOver(shopPR)
	r.fixTick()
	r.check.Check(r.ctx, mysqlService, redisService) // up, 3 minutes before the fix: other work wanted them then
	r.check.Wait()
	r.clock.Add(3 * time.Minute)
	r.fixTick() // nothing wants them: nothing probes them
	r.m.holdDials(t)
	r.queueFix(shopPR, headA)
	r.tick()
	r.e.waitBackground()
	if n := r.copies.fixClaims(); n != 0 {
		t.Fatalf("%d claims on an answer 3 minutes old, want none before a fresh check", n)
	}
	if evs := r.eventsWith("fix.waits", "waits for a fresh check of MySQL on <host>:3306"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want one naming the fresh check", r.events(0, "fix.waits"))
	}
	noNeedsYou(t, r.harness, "while the fresh check runs")
	r.m.answer()
	r.check.Wait()
	r.minute()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once the fresh check answered up, want the loop's turn", n)
	}
}

// A release debt waits at a start until the first answer: a done task's
// copy of example/shop, whose release reads schema_migrations over MySQL
// (and whose databases are on its Redis), is not released while the first
// probes have not answered (holds.json and the title say it waits for the
// first checks, nobody is told it needs you), and is released once they
// answer up.
func TestAReleaseDebtWaitsAtAStartUntilTheFirstAnswer(t *testing.T) {
	m := &machine{down: map[string]bool{}}
	var check *services.Checker
	h := newHarness(t, withServices(m, &check))
	h.cfg.Factory.Repos = append(h.cfg.Factory.Repos, shopRepo())
	m.holdDials(t)
	done := h.task("PR-12345", registry.TaskDone, "publish")
	h.copies.reserve(done.ID, "factory1")
	h.tick()
	if got := h.copies.releases(); len(got) != 0 {
		t.Fatalf("released %v before the first answers", got)
	}
	hs, err := ReadHolds(h.layout)
	if err != nil || len(hs) != 2 || !hs[0].Unchecked || !hs[1].Unchecked || hs[0].NeedsYou || hs[1].NeedsYou {
		t.Fatalf("holds.json %+v (%v), want the waits for the first checks of MySQL and Redis", hs, err)
	}
	if short, long := blockingLines(hs, h.clock.Now()); len(short) != 2 ||
		long[0] != "held: waits for the first check of MySQL on 127.0.0.1:3306" ||
		long[1] != "held: waits for the first check of Redis on 127.0.0.1:6379" || strings.Contains(strings.Join(long, " "), "start it") {
		t.Fatalf("the title %q / %q", short, long)
	}
	noNeedsYou(t, h, "before the first answers")
	m.answer()
	check.Wait()
	h.tick()
	if got := h.copies.releases(); len(got) != 1 || got[0] != done.ID {
		t.Fatalf("released %v once MySQL and Redis answered, want the done task's copy", got)
	}
	if hs, err := ReadHolds(h.layout); err != nil || len(hs) != 0 {
		t.Fatalf("holds.json %+v (%v) once they answered, want none", hs, err)
	}
}

// A loop whose claim waits on a service whose answer is unknown (the
// daemon's check knows nothing yet: a start) waits on the factory's hold
// (fixwork.StartWaitHold, "the factory holds new fixers for now"), never on
// a service that does not answer (StartWaitService), whose words on GitHub
// would be false before the first check; once MySQL and Redis answer, the
// claim goes on. Before the start the check knew both services' answers,
// so the loop's first wait is its checkout's alone: with none yet, its
// first minute would wait for the first checks too, unless the probes its
// tick starts off the loop happened to answer before the claim looked.
func TestALoopsStartWaitOnAnUnknownServiceIsTheFactorysHold(t *testing.T) {
	r := newServiceRig(t)
	r.fixes.handOver(shopPR)
	r.check.Check(r.ctx, mysqlService, redisService) // probes that answer: the check says up (other work asked for them)
	r.check.Wait()
	r.busyClaims(true) // the loop starts, and waits for a checkout
	w := r.queueFix(shopPR, headA)
	r.minute()
	r.minute()
	if l, ok, err := r.e.readLoop(r.work(w.ID)); err != nil || !ok || l.StartWait != fixwork.StartWaitCheckout {
		t.Fatalf("the loop's start wait %q (%v, %v), want the checkout's", l.StartWait, ok, err)
	}
	r.check = services.New(r.m.dial, "", r.clock.Now) // a start: the check knows nothing yet
	r.e.d.Services = r.check
	r.m.holdDials(t)
	r.busyClaims(false)
	r.clock.Add(5 * time.Minute) // past the busy claim's backoff: the claim is tried again
	claims := r.copies.fixClaims()
	r.tick()
	r.e.waitBackground()
	l, ok, err := r.e.readLoop(r.work(w.ID))
	if err != nil || !ok || l.StartWait != fixwork.StartWaitHold {
		t.Fatalf("the loop's start wait %q (%v, %v) before the first answers, want the factory's hold", l.StartWait, ok, err)
	}
	if n := r.copies.fixClaims(); n != claims {
		t.Fatalf("%d claims before the first answers, want none", n-claims)
	}
	if evs := r.eventsWith("fix.waits", "waits for the first check of MySQL on <host>:3306"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want one naming the first check", r.events(0, "fix.waits"))
	}
	noNeedsYou(t, r.harness, "before the first answers")
	r.m.answer()
	r.check.Wait()
	r.minute()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once MySQL and Redis answered, want the loop's turn", n)
	}
}

// Every stage waits at a start until MySQL's first answer, as it does while
// MySQL is down (its hold stops every stage): example/web's task, whose
// repository needs no service of its own, runs no stage while the MySQL
// example/shop needs has not answered yet, and its row says it waits for the
// first check; the stage runs once MySQL answers up.
func TestEveryStageWaitsAtAStartForMySQLsFirstAnswer(t *testing.T) {
	m := &machine{down: map[string]bool{}}
	var check *services.Checker
	h := newHarness(t, withServices(m, &check))
	h.cfg.Factory.Repos = append(h.cfg.Factory.Repos, shopRepo(), config.FactoryRepo{Repo: "example/web", CopyName: "web{n}", MaxCopies: 1})
	web, err := h.reg.CreateTask(h.ctx, registry.Task{JiraKey: "PR-12500", Kind: "bug", Repo: "example/web", Title: "web",
		State: registry.TaskActive, Stage: "investigate"})
	if err != nil {
		t.Fatal(err)
	}
	var runs calls
	h.stage(config.FactoryStageAgents, func(_ context.Context, t registry.Task, _ config.FactoryStage) (bool, error) {
		runs.add(t.ID, h.clock.Now())
		return false, nil
	})
	m.holdDials(t)
	h.clock.Add(30 * time.Second)
	h.tick()
	if n := len(runs.list()); n != 0 {
		t.Fatalf("the stage ran %d times before MySQL's first answer", n)
	}
	hs, err := ReadHolds(h.layout)
	if err != nil {
		t.Fatal(err)
	}
	hold, held := StoppingHold(hs, h.reload(web.ID))
	if who, what := HoldWait(hold, h.clock.Now()); !held || who+": "+what != "held: waits for the first check of MySQL on 127.0.0.1:3306" {
		t.Fatalf("example/web's row waits on %q (%v), want MySQL's first check", who+": "+what, held)
	}
	noNeedsYou(t, h, "before the first answer")
	m.answer()
	check.Wait()
	h.clock.Add(30 * time.Second)
	h.tick()
	if n := len(runs.list()); n == 0 {
		t.Fatal("the stage did not run once MySQL answered")
	}
}

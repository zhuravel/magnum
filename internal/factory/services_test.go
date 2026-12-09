package factory

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/textx"
)

// The machine's services the factory's work needs, as a test drives them:
// no test dials a real port (the machine's MySQL and Redis may be up or
// down), so the check dials a fake machine.

const (
	mysqlAddr = "127.0.0.1:3306"
	redisAddr = "127.0.0.1:6379"
)

// machine is the services a fake dial reaches: a refused connect for each
// address it holds down, else a connection that may only be closed (a read
// or a write panics on its nil Conn and fails the test).
type machine struct {
	mu   sync.Mutex
	down map[string]bool
	held chan struct{} // holdDials: each dial waits for it to close
}

type closeOnly struct{ net.Conn }

func (closeOnly) Close() error { return nil }

func (m *machine) set(addr string, down bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down[addr] = down
}

func (m *machine) dial(_ context.Context, _, addr string) (net.Conn, error) {
	m.mu.Lock()
	held := m.held
	m.mu.Unlock()
	if held != nil {
		<-held
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down[addr] {
		return nil, errors.New("dial tcp " + addr + ": connect: connection refused")
	}
	return closeOnly{}, nil
}

// holdDials makes each dial wait until answer: no probe answers meanwhile,
// as in a daemon that just started, before its first answer. The test's
// cleanup answers them, before the engine's stop waits for its probes.
func (m *machine) holdDials(t *testing.T) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.held = make(chan struct{})
	t.Cleanup(m.answer)
}

// answer lets the held dials go on.
func (m *machine) answer() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held != nil {
		close(m.held)
		m.held = nil
	}
}

// shopRepo is example/shop's [[factory.repo]]: databases on the machine's
// MySQL, copies on the Redis its env names.
func shopRepo() config.FactoryRepo {
	return config.FactoryRepo{Repo: "example/shop", CopyName: "factory{n}", MaxCopies: 2, Databases: []string{"shop_{env}"},
		Env: map[string]string{"REDIS_URL": "redis://" + redisAddr + "/0", "REDIS_DB_OFFSET": "{n*16}"}}
}

// withServices wires a check of the fake machine m into the deps, and gives
// h's engine and the test the checker through check.
func withServices(m *machine, check **services.Checker) func(d *Deps) {
	return func(d *Deps) {
		*check = services.New(m.dial, "", d.Clock)
		d.Services = *check
	}
}

// serviceRig is the fix lane's settle rig on a check of a fake machine, all
// of whose services answer, with example/shop's [[factory.repo]].
type serviceRig struct {
	*settleRig
	m     *machine
	check *services.Checker
}

func newServiceRig(t *testing.T) *serviceRig {
	t.Helper()
	r := &serviceRig{m: &machine{down: map[string]bool{}}}
	r.settleRig = newSettleRig(t, withServices(r.m, &r.check))
	r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, shopRepo())
	return r
}

// minute moves the clock a minute and runs the fix lane's ticks, then lets
// the probes they started end, so the next tick reads their answers.
func (r *serviceRig) minute() {
	r.t.Helper()
	r.clock.Add(time.Minute)
	r.fixTick()
	r.check.Wait()
}

// down makes the machine's MySQL refuse, and the fix claims with it (the
// release of their copy reads schema_migrations: the live case's failure).
func (r *serviceRig) mysql(down bool) {
	r.m.set(mysqlAddr, down)
	var err error
	if down {
		err = errDBRefused
	}
	r.copies.mu.Lock()
	r.copies.fix.claimErr = err
	r.copies.mu.Unlock()
}

// noFailedStart fails the test on a failed start of the shop PR's loop: a
// fix.failed event, the ledger's backoff, an alert that its loop ended early.
func (r *serviceRig) noFailedStart(when string, w registry.PRWork) {
	r.t.Helper()
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		r.t.Fatalf("%s: fix.failed %+v, want none: a down service is a wait", when, evs)
	}
	if f := r.work(w.ID).Ledger.StartFail; f != nil {
		r.t.Fatalf("%s: the backoff %+v, want none", when, f)
	}
	if evs := r.eventsWith("alert", endedEarlyLead); len(evs) != 0 {
		r.t.Fatalf("%s: alerts %+v, want no fix failed", when, evs)
	}
}

// mysqlKey is the key of the machine's MySQL's hold.
var mysqlKey = serviceHoldKey(mysqlService)

// mysqlService is the machine's MySQL as the check dials it.
var mysqlService = services.Service{Kind: services.KindMySQL, Network: "tcp", Addr: mysqlAddr}

// A fix claim on a repository whose MySQL is down waits, at no cost to the
// fix (no failed start, no backoff, no "fix failed" alert), and starts its
// turn once MySQL answers. Before, each claim ended its loop as failed
// before its fixer's turn and autofix backed off.
func TestAFixClaimOnARepositoryWhoseMySQLIsDownWaitsAndStartsWhenItAnswers(t *testing.T) {
	r := newServiceRig(t)
	r.fixes.handOver(shopPR)
	r.mysql(true)
	w := r.queueFix(shopPR, headA)
	for range 10 {
		r.minute()
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixer starts while MySQL refuses", n)
	}
	r.noFailedStart("while MySQL refuses", w)
	if h := r.e.holds[mysqlKey]; h == nil || h.Reason != "MySQL on 127.0.0.1:3306 refuses" || h.Waits != "example/shop" {
		t.Fatalf("the hold %+v, want MySQL's, holding example/shop", h)
	}
	if evs := r.eventsWith("fix.waits", "MySQL on <host>:3306 refuses since"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want one naming the service", r.events(0, "fix.waits"))
	}
	r.mysql(false)
	r.minute()
	r.minute()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once MySQL answers, want the loop's turn", n)
	}
	r.noFailedStart("after MySQL answered", w)
}

// The race of the first minute: a claim meets a refusal while the check
// still said MySQL answers. One fresh probe decides: it is down, so the
// claim waits under the hold, which starts now, with no failed start and
// no backoff; the loop's start words name the service (fixed words), and it
// starts once MySQL answers. The check said up for both services the shop
// needs, its Redis too: a service with no answer yet would hold the claim
// for its first check (serviceHold) unless its probe, which the fix's tick
// starts off the loop, happened to answer before the claim looked.
func TestAFixClaimThatMeetsARefusalWhileTheCheckSaidUpWaits(t *testing.T) {
	r := newServiceRig(t)
	r.fixes.handOver(shopPR)
	r.minute()
	r.check.Check(r.ctx, mysqlService, redisService) // probes that answer: the check says up (other work asked for them)
	r.check.Wait()
	r.clock.Add(30 * time.Second)
	r.mysql(true)
	at := r.clock.Now()
	w := r.queueFix(shopPR, headA)
	r.fixTick()
	r.noFailedStart("after the claim met the refusal", w)
	h := r.e.holds[mysqlKey]
	if h == nil || !h.Since.Equal(at) {
		t.Fatalf("the hold %+v, want MySQL's from the claim's refusal at %s", h, at)
	}
	l, ok, err := r.e.readLoop(r.work(w.ID))
	if err != nil || !ok || l.StartWait != fixwork.StartWaitService {
		t.Fatalf("the loop's start wait %q (%v, %v), want the service's", l.StartWait, ok, err)
	}
	if got := fixwork.StartWaitWords(l.StartWait); strings.Contains(got, "MySQL") || strings.Contains(got, "3306") {
		t.Fatalf("the start words %q name the service: they reach GitHub", got)
	}
	r.mysql(false)
	r.minute()
	r.minute()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once MySQL answers, want the loop's turn", n)
	}
	r.noFailedStart("after MySQL answered", w)
}

// A fix of a repository that needs no service that is down claims as
// before: example/web's MySQL hold (a task of example/web keeps the check
// on) holds no fix of example/shop, whose copies need neither MySQL nor
// Redis.
func TestAFixOfARepositoryThatNeedsNoDownServiceClaims(t *testing.T) {
	r := newServiceRig(t)
	r.cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/web", CopyName: "web{n}", MaxCopies: 1, Databases: []string{"web_{env}"}}}
	if _, err := r.reg.CreateTask(r.ctx, registry.Task{JiraKey: "PR-12500", Kind: "bug", Repo: "example/web", Title: "web",
		State: registry.TaskActive, Stage: "investigate"}); err != nil {
		t.Fatal(err)
	}
	r.stage(config.FactoryStageAgents, idleStage)
	r.fixes.handOver(shopPR)
	r.m.set(mysqlAddr, true)
	r.minute()
	r.minute()
	if h := r.e.holds[mysqlKey]; h == nil || h.Waits != "example/web" {
		t.Fatalf("the hold %+v, want MySQL's for example/web", h)
	}
	r.queueFix(shopPR, headA)
	r.minute()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts of example/shop's fix while example/web's MySQL is down, want its turn", n)
	}
}

// taskRig is a harness with one live task of example/shop at a stage that
// never passes, on a check of a fake machine, all of whose services answer.
type taskRig struct {
	*harness
	m     *machine
	check *services.Checker
	runs  *calls
	live  registry.Task
}

func newTaskRig(t *testing.T, edit ...func(d *Deps)) *taskRig {
	t.Helper()
	r := &taskRig{m: &machine{down: map[string]bool{}}, runs: &calls{}}
	r.harness = newHarness(t, append([]func(d *Deps){withServices(r.m, &r.check)}, edit...)...)
	r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, shopRepo())
	r.live = r.task("PR-12340", registry.TaskActive, "investigate")
	r.stage(config.FactoryStageAgents, func(_ context.Context, t registry.Task, _ config.FactoryStage) (bool, error) {
		r.runs.add(t.ID, r.clock.Now())
		return false, nil
	})
	return r
}

// for ticks every 30 seconds for d, letting each tick's probes end.
func (r *taskRig) run(d time.Duration) {
	r.t.Helper()
	for end := r.clock.Now().Add(d); r.clock.Now().Before(end); {
		r.clock.Add(30 * time.Second)
		r.tick()
		r.check.Wait()
	}
}

// saidDown are the factory's alerts that the MySQL needs you.
func (r *taskRig) saidDown() []registry.Event {
	return r.eventsWith("alert", "factory: you: MySQL on <host>:3306 refuses since")
}

// A service down past the grace is said once per down period: one blocker
// event and one alert, however long it stays down, none within the grace.
// Its hold stops every stage meanwhile (the MySQL's, as the infrastructure
// hold of a MySQL ping did), at no cost to the task.
func TestAServiceDownPastTheGraceIsSaidOncePerDownPeriod(t *testing.T) {
	r := newTaskRig(t)
	r.run(time.Minute)
	ran := len(r.runs.list())
	r.m.set(mysqlAddr, true)
	r.run(90 * time.Second)
	if evs := r.saidDown(); len(evs) != 0 {
		t.Fatalf("alerts %+v within the grace", evs)
	}
	r.run(time.Hour)
	if evs := r.saidDown(); len(evs) != 1 {
		t.Fatalf("%d alerts in an hour down, want one", len(evs))
	}
	if evs := r.eventsWith("blocker", "MySQL on"); len(evs) != 1 {
		t.Fatalf("blocker events %+v, want one", evs)
	}
	if n := len(r.runs.list()); n > ran+1 {
		t.Fatalf("the stage ran %d times under the hold, want none past the first failed probe", n-ran)
	}
	if got := r.reload(r.live.ID).State; got != registry.TaskActive {
		t.Fatalf("the task is %s under the hold, want still active: it costs the task nothing", got)
	}
}

// The factory's toast and its status say the service needs you: the toast
// counts its blocker ("factory: 1 needs you"), never "nothing needs you",
// the home screen's NEEDS YOU (Blocking) and holds.json carry its line.
func TestTheFactorysToastAndStatusSayTheServiceNeedsYou(t *testing.T) {
	r := newTaskRig(t)
	r.m.set(mysqlAddr, true)
	r.run(4 * time.Minute)
	want := "MySQL on 127.0.0.1:3306 refuses since"
	if b := r.e.Blocking(); len(b) != 1 || !strings.HasPrefix(b[0], want) ||
		!strings.HasSuffix(b[0], ": start it in your database app; every task and the fixes of example/shop wait for it") {
		t.Fatalf("the blockers %q, want the service's line", b)
	}
	hs, err := ReadHolds(r.layout)
	if err != nil || len(hs) != 1 || hs[0].Service.Kind != services.KindMySQL || hs[0].Reason != "MySQL on 127.0.0.1:3306 refuses" {
		t.Fatalf("holds.json %+v (%v), want MySQL's hold", hs, err)
	}
	if short, long := blockingLines(hs, r.clock.Now()); len(short) != 1 || short[0] != "MySQL down: start it in your database app" ||
		!strings.HasPrefix(long[0], want) {
		t.Fatalf("the screen's lines %q / %q", short, long)
	}
	tasks, err := r.reg.Tasks(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	evs := r.saidDown()
	if len(evs) != 1 {
		t.Fatalf("alerts %+v", r.events(0, "alert"))
	}
	title, body := alertToastText(r.e.needsOf(r.ctx, tasks, []*pendingAlert{{ev: evs[0]}}), nil, nil)
	if title != "factory: 1 needs you" {
		t.Fatalf("the toast's title %q (%q), want the service counted", title, body)
	}
	rec, ok, err := ReadNeeds(r.layout)
	if err != nil || !ok || len(rec.Items) != 1 {
		t.Fatalf("needs.json %+v (%v, %v), want the service's blocker alone", rec, ok, err)
	}
	if it := rec.Items[0]; it.Kind != NeedFactory || !strings.HasPrefix(it.Key, NeedFactory+":") || it.Since.IsZero() ||
		!strings.HasPrefix(it.Words, "factory: you: MySQL on ") || !strings.HasSuffix(it.Words, "wait for it") ||
		!strings.HasPrefix(it.Line, "factory MySQL") {
		t.Fatalf("needs.json's item %+v, want the blocker's key, words and start", it)
	}
	if b, err := os.ReadFile(r.layout.FactoryNeeds()); err != nil || strings.Contains(string(b), "127.0.0.1") {
		t.Fatalf("needs.json %s (%v) names the service's host, want it scrubbed as the alert's words are", b, err)
	}
}

// A service that answers again lifts its line by itself: its hold and its
// blocker go, the stages run again, and one hold event and one alert say it
// answers again and how long it was down.
func TestAServiceThatAnswersAgainLiftsTheLineAndSaysHowLongItWasDown(t *testing.T) {
	r := newTaskRig(t)
	r.m.set(mysqlAddr, true)
	r.run(30 * time.Second) // the first failed probe, at 30s
	r.run(12 * time.Minute)
	ran := len(r.runs.list())
	r.m.set(mysqlAddr, false)
	r.run(2 * time.Minute)
	if h, b := r.e.holds[mysqlKey], r.e.Blocking(); h != nil || len(b) != 0 {
		t.Fatalf("the hold %+v and blockers %q once MySQL answers, want them lifted", h, b)
	}
	if hs, err := ReadHolds(r.layout); err != nil || len(hs) != 0 {
		t.Fatalf("holds.json %+v (%v), want none", hs, err)
	}
	lift := r.eventsWith("hold", "MySQL on <host>:3306 answers again after 13 minutes")
	if len(lift) != 1 {
		t.Fatalf("hold events %+v, want one lift that says how long", r.events(0, "hold"))
	}
	if evs := r.eventsWith("alert", "answers again after"); len(evs) != 1 || !newsAlert(evs[0].Text) {
		t.Fatalf("alerts %+v, want one, news", evs)
	}
	if n := len(r.runs.list()); n <= ran {
		t.Fatal("the stage did not run again once MySQL answered")
	}
}

// A down that starts within 10 minutes of the lift belongs to the same
// period: it says nothing new (no alert, no blocker event), though its line
// stands again while it lasts.
func TestADownWithinTenMinutesOfALiftSaysNothingNew(t *testing.T) {
	r := newTaskRig(t)
	r.m.set(mysqlAddr, true)
	r.run(5 * time.Minute)
	r.m.set(mysqlAddr, false)
	r.run(2 * time.Minute)
	r.m.set(mysqlAddr, true)
	r.run(10 * time.Minute)
	if evs := r.saidDown(); len(evs) != 1 {
		t.Fatalf("%d alerts that MySQL needs you, want the first period's alone", len(evs))
	}
	if evs := r.eventsWith("blocker", "you: MySQL"); len(evs) != 1 {
		t.Fatalf("blocker events %+v, want one", evs)
	}
	if b := r.e.Blocking(); len(b) != 1 {
		t.Fatalf("the blockers %q, want the line again while it is down", b)
	}
	if evs := r.eventsWith("alert", "answers again after"); len(evs) != 1 {
		t.Fatalf("lift alerts %+v, want one", evs)
	}
}

// Five loops that wait for one down service send one alert, the service's:
// none of them raises a start trouble of its own after the hour (a PR
// attention and an alert each, before), while the line stands.
func TestFiveLoopsThatWaitForOneDownServiceSendOneAlert(t *testing.T) {
	r := newServiceRig(t)
	r.cfg.Factory.FixMaxActive = 5
	refs := []PRRef{shopPR}
	for n := 8; n <= 11; n++ {
		ref := PRRef{Repo: shopPR.Repo, Number: n}
		pr := r.fixes.prs[shopPR]
		pr.URL = fmt.Sprintf("https://github.com/example/shop/pull/%d", n)
		r.fixes.mu.Lock()
		r.fixes.prs[ref] = pr
		r.fixes.mu.Unlock()
		refs = append(refs, ref)
	}
	r.busyClaims(true) // the loops start, and wait for a checkout
	for _, ref := range refs {
		r.fixes.handOver(ref)
		r.queueFix(ref, headA)
	}
	r.minute()
	r.m.set(mysqlAddr, true)
	for range 75 {
		r.minute()
	}
	if evs := r.eventsWith("alert", "has waited 1 hour to start"); len(evs) != 0 {
		t.Fatalf("start trouble alerts %+v while the service's line stands, want none", evs)
	}
	alerts := r.events(0, "alert")
	if len(alerts) != 1 || !strings.Contains(alerts[0].Text, "MySQL on <host>:3306 refuses since") {
		t.Fatalf("alerts %+v, want the service's alone", alerts)
	}
	waits := 0
	for _, ref := range refs {
		w, err := r.reg.EnsurePRWork(r.ctx, ref.Repo, ref.Number)
		if err != nil {
			t.Fatal(err)
		}
		if l, ok, _ := r.e.readLoop(w); ok && l.StartWait == fixwork.StartWaitService {
			waits++
		}
	}
	if waits != len(refs) {
		t.Fatalf("%d of %d loops wait for the service", waits, len(refs))
	}
}

// From the first failed probe until the grace ends, a service that is down
// holds the work that needs it and says it is held: holds.json carries the
// hold, not yet needing you, and the screen's title and `magnum factory
// status` say "held: MySQL on 127.0.0.1:3306 refuses (since …)", with no
// fix to start it, no blocker and no alert. Past the grace (here at 3
// minutes) the same hold needs you, its line names the fix, and its alert
// goes out once. Before, the needs-you words showed at once.
func TestAServiceDownWithinTheGraceIsHeldAndPastItNeedsYou(t *testing.T) {
	r := newTaskRig(t)
	r.run(time.Minute)
	r.m.set(mysqlAddr, true)
	r.run(90 * time.Second)
	hs, err := ReadHolds(r.layout)
	if err != nil || len(hs) != 1 || hs[0].Service.Kind != services.KindMySQL {
		t.Fatalf("holds.json %+v (%v) at 90 seconds, want MySQL's hold", hs, err)
	}
	h, now := hs[0], r.clock.Now()
	if h.NeedsYou || h.ServiceLine(now) != "" {
		t.Fatalf("the hold %+v needs you within the grace (line %q)", h, h.ServiceLine(now))
	}
	held := "held: MySQL on 127.0.0.1:3306 refuses (since " + textx.Clock(h.Since, now) + ")"
	if short, long := blockingLines(hs, now); len(short) != 1 || short[0] != "held: MySQL on 127.0.0.1:3306 refuses" ||
		long[0] != held {
		t.Fatalf("the screen's title %q / %q at 90 seconds, want %q", short, long, held)
	}
	if who, what := HoldWait(h, now); who+": "+what != held {
		t.Fatalf("the status says %q, want %q", who+": "+what, held)
	}
	if b, evs := r.e.Blocking(), r.saidDown(); len(b) != 0 || len(evs) != 0 {
		t.Fatalf("blockers %q and alerts %+v within the grace, want none", b, evs)
	}
	r.run(90 * time.Second)
	if hs, err = ReadHolds(r.layout); err != nil || len(hs) != 1 || !hs[0].NeedsYou {
		t.Fatalf("holds.json %+v (%v) at 3 minutes, want the hold needing you", hs, err)
	}
	now = r.clock.Now()
	line := hs[0].ServiceLine(now)
	if !strings.HasPrefix(line, "MySQL on 127.0.0.1:3306 refuses since ") || !strings.Contains(line, ": start it in your database app") {
		t.Fatalf("the needs-you line %q at 3 minutes", line)
	}
	if short, long := blockingLines(hs, now); len(short) != 1 || short[0] != "MySQL down: start it in your database app" || long[0] != line {
		t.Fatalf("the screen's title %q / %q at 3 minutes, want the needs-you line", short, long)
	}
	if evs := r.saidDown(); len(evs) != 1 {
		t.Fatalf("%d alerts past the grace, want one", len(evs))
	}
}

package engine

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The machine's services the review side's slots need, as a test drives
// them: no test dials a real port, so the check dials a fake machine.

const (
	mysqlAddr = "127.0.0.1:3306"
	redisAddr = "127.0.0.1:6379"
)

// machine is the services a fake dial reaches: a refused connect for each
// address it holds down, else a connection that may only be closed.
type machine struct {
	mu    sync.Mutex
	down  map[string]bool
	dials map[string]int
	held  chan struct{} // holdDials: each dial waits for it to close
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
	m.dials[addr]++
	if m.down[addr] {
		return nil, errors.New("dial tcp " + addr + ": connect: connection refused")
	}
	return closeOnly{}, nil
}

// holdDials makes each dial wait until answer: no probe answers meanwhile,
// as in a daemon that just started, before its first answer. The test's
// cleanup answers them.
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

func (m *machine) dialed(addr string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dials[addr]
}

// serviceHarness is the engine's harness on a check of a fake machine, all
// of whose services answer; without databases, its pool names none (the harness's names two).
func serviceHarness(t *testing.T, databases bool, mods ...func(*harness)) (*harness, *machine, *services.Checker) {
	t.Helper()
	m := &machine{down: map[string]bool{}, dials: map[string]int{}}
	var c *services.Checker
	h := newHarness(t, append([]func(*harness){func(h *harness) {
		if !databases { // the harness's pool names its databases
			h.cfg.Pools[0].Databases = nil
		}
		c = services.New(m.dial, "", h.clock.Now)
		h.d.Services = c
	}}, mods...)...)
	return h, m, c
}

// tickUnanswered runs a tick whose probes the machine holds unanswered
// (holdDials), and settles all else it started.
func tickUnanswered(h *harness) {
	h.t.Helper()
	if err := h.e.Tick(h.ctx); err != nil {
		h.t.Fatalf("tick: %v", err)
	}
	h.settleWork()
}

// tickProbed runs a tick, lets its probes end, and runs another that reads
// them.
func tickProbed(h *harness, c *services.Checker) {
	h.t.Helper()
	h.tick()
	c.Wait()
	h.tick()
}

// A review round of a repository whose MySQL is down does not start: it
// waits, as a round waits for a free slot, and the board says why in a word
// ("MySQL down"); a round of another repository (a per-PR worktree, which
// needs no service) goes on. Once MySQL answers, the round starts.
func TestARoundOfARepositoryWhoseMySQLIsDownDoesNotStart(t *testing.T) {
	h, m, c := serviceHarness(t, true)
	m.set(mysqlAddr, true)
	h.open(prSpec{n: 1, head: "base1"})
	h.gh.set("zhuravel/trial", prSpec{n: 1, head: "x1", updated: h.clock.Now()})
	h.startup()
	tickProbed(h, c)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
	h.gh.set("zhuravel/trial", prSpec{n: 1, head: "x1", updated: h.clock.Now()}, prSpec{n: 2, head: "y1", updated: h.clock.Now()})
	tickProbed(h, c)
	h.advance(5 * time.Minute)
	tickProbed(h, c)
	if got := h.pr(2).State; got != store.PRQueued {
		t.Fatalf("talkable#2 is %s while MySQL refuses, want it queued", got)
	}
	raw, _ := h.e.getKV(h.ctx, KVPRWait(h.pr(2).ID))
	w, ok := ParseWait(raw)
	if !ok || w.Reason != WaitService || w.Short(h.clock.Now()) != "review · MySQL down" ||
		!strings.HasPrefix(w.Sentence("talkable#2", h.clock.Now()), "review waits: MySQL on 127.0.0.1:3306 refuses since ") {
		t.Fatalf("the wait %+v (%q), want the service's", w, w.Sentence("talkable#2", h.clock.Now()))
	}
	if words := statusWaitWords(w, h.clock.Now()); words != "held on Magnum's side" {
		t.Fatalf("the status comment says %q: GitHub never gets the service's words", words)
	}
	repo, err := h.st.RepoByFullName(h.ctx, "zhuravel/trial")
	if err != nil {
		t.Fatal(err)
	}
	if pr, err := h.st.PRByRepoNumber(h.ctx, repo.ID, 2); err != nil || pr.State != store.PRReviewed {
		t.Fatalf("zhuravel/trial#2 = %s (%v), want it reviewed: its worktree needs no service", pr.State, err)
	}
	m.set(mysqlAddr, false)
	h.advance(time.Minute)
	tickProbed(h, c)
	h.tick()
	h.wantState(2, store.PRReviewed)
}

// A round in the PR's own held slot waits too: it runs readiness and its
// reset in that slot, as a round that claims a new one does.
func TestARoundInThePRsOwnHeldSlotWaitsForADownMySQL(t *testing.T) {
	h, m, c := serviceHarness(t, true)
	h.reviewedPR(2, "b1")
	rounds := len(h.rd.all())
	m.set(mysqlAddr, true)
	h.advance(time.Minute)
	tickProbed(h, c)
	h.push(2, "b2")
	for range 4 {
		h.advance(10 * time.Minute)
		tickProbed(h, c)
	}
	if n := len(h.rd.all()); n != rounds {
		t.Fatalf("%d rounds ran in the PR's own slot while MySQL refuses", n-rounds)
	}
	if sl := h.slot("review1"); sl.State != store.SlotHeld || deref(sl.PRID) != h.pr(2).ID {
		t.Fatalf("the slot %s (pr %v), want it held for the PR", sl.State, sl.PRID)
	}
}

// A slot's release on a repository whose MySQL is down writes no event a
// minute: no eviction for a PR that waits for a slot, no resumed release of
// a slot that stalled, and nothing released until MySQL answers.
func TestASlotsReleaseOnARepositoryWhoseMySQLIsDownWritesNoEventAMinute(t *testing.T) {
	h, m, c := serviceHarness(t, true)
	h.reviewedPR(2, "b1")
	releaseStalledSlot(h, "review1")
	m.set(mysqlAddr, true)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"}, prSpec{n: 3, head: "c1"})
	for range 60 {
		h.advance(time.Minute)
		tickProbed(h, c)
	}
	if got := releasesOf(h); len(got) != 0 {
		t.Fatalf("releases %v while MySQL refuses", got)
	}
	for _, kind := range []string{"slot.evict", "slot.evict_failed", "slot.release_resumed", "pool.provision"} {
		if evs := h.events(kind); len(evs) != 0 {
			t.Fatalf("%s events %+v while MySQL refuses", kind, evs)
		}
	}
	m.set(mysqlAddr, false)
	for range 3 {
		h.advance(time.Minute)
		tickProbed(h, c)
	}
	if got := releasesOf(h); len(got) == 0 {
		t.Fatal("no release once MySQL answers")
	}
}

// needSlot, which dispatch, `magnum open`, the engine's fix and the staging
// resolve call for a pool with no free slot, neither provisions nor evicts
// for a pool whose MySQL is down, and says why its callers wait.
func TestNeedSlotDoesNothingForAPoolWhoseServiceIsDown(t *testing.T) {
	h, m, c := serviceHarness(t, true)
	h.reviewedPR(2, "b1")
	m.set(mysqlAddr, true)
	h.advance(time.Minute)
	tickProbed(h, c)
	why := h.e.needSlot(h.ctx, h.cfg.Pools[0], "talkable#3")
	h.settle()
	if !strings.HasPrefix(why, "MySQL on 127.0.0.1:3306 refuses since ") {
		t.Fatalf("needSlot says %q, want the service", why)
	}
	if got := releasesOf(h); len(got) != 0 {
		t.Fatalf("releases %v", got)
	}
}

// resetRig is a harness whose pool reloads the schema of a round's checkout
// before its reviewers (reset_db), with databases on the MySQL and the
// Redis of its repository's [[factory.repo]].
func resetRig(t *testing.T) (*harness, *machine, *services.Checker) {
	t.Helper()
	return serviceHarness(t, true, func(h *harness) {
		p := &h.cfg.Pools[0]
		p.SchemaPaths, p.ResetDB = []string{"db/"}, []string{"bin/rails db:schema:load"}
		h.cfg.Factory.Repos = append(h.cfg.Factory.Repos, config.FactoryRepo{Repo: "talkable/talkable", CopyName: "factory{n}", MaxCopies: 1,
			Env: map[string]string{"REDIS_URL": "redis://" + redisAddr + "/0", "REDIS_DB_OFFSET": "{n*16}"}})
	})
}

// A round whose reset_db fails while the pool's Redis is down (a fresh
// probe at the failure decides: the check said up when the round started)
// counts nothing toward the slot's break, sends no "schema reset failing"
// toast, whose fix would be the wrong one, and says once which service it
// was; a reset that fails while every service answers still counts.
func TestAResetThatFailsWhileTheRedisIsDownCountsNothing(t *testing.T) {
	storetest.Parallel(t)
	const cause = "Redis::CannotConnectError: Connection refused - connect(2) for 127.0.0.1:6379"
	for _, tc := range []struct {
		name    string
		down    bool
		counted int
	}{
		{"the Redis is down", true, 0},
		{"every service answers", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, m, _ := resetRig(t)
			for i := range 2 {
				if i == 0 {
					h.reviewedPR(2, "b1")
				} else {
					h.push(2, "b2")
					h.reviewTo(2, "b2")
				}
				rd := h.rd.all()[i].Readiness
				if rd.ResetFailed == nil {
					t.Fatalf("round %d reloads the schema without ResetFailed", i+1)
				}
				m.set(redisAddr, tc.down) // it stops after the round started
				h.advance(services.FreshAfter)
				rd.ResetFailed(h.ctx, cause)
				m.set(redisAddr, false)
				h.advance(time.Minute)
			}
			h.e.toastWG.Wait()
			if got := len(h.events("slot.schema_reset_failed")); got != tc.counted {
				t.Fatalf("slot.schema_reset_failed events = %d, want %d", got, tc.counted)
			}
			counted := slices.DeleteFunc(h.sl.all(), func(c string) bool { return !strings.HasPrefix(c, "reset_failed:") })
			if got := len(counted); got != tc.counted {
				t.Fatalf("the slot counted %d failed resets, want %d", got, tc.counted)
			}
			toasts := slices.DeleteFunc(h.nh.all(), func(s string) bool { return !strings.Contains(s, "schema reset") })
			if tc.down && len(toasts) != 0 {
				t.Fatalf("toasts %q while the Redis was down, want none", toasts)
			}
			if waits := h.events("slot.schema_reset_waits"); tc.down != (len(waits) == 2) ||
				tc.down && !strings.Contains(waits[0].Message, "Redis on 127.0.0.1:6379 refuses") {
				t.Fatalf("slot.schema_reset_waits %+v", waits)
			}
		})
	}
}

// A pool whose repository's [[factory.repo]] names a Redis waits for that
// Redis; a pool with no databases and no factory repository waits for
// nothing, and says nothing of a down service.
func TestAPoolWaitsForTheRedisItsFactoryRepoNames(t *testing.T) {
	storetest.Parallel(t)
	t.Run("the factory repository's Redis", func(t *testing.T) {
		h, m, c := resetRig(t)
		h.cfg.Pools[0].Databases = nil
		m.set(redisAddr, true)
		h.startup()
		tickProbed(h, c)
		if sh, held := h.e.poolServiceHold(h.ctx, h.cfg.Pools[0]); !held || sh.unchecked || !strings.HasPrefix(sh.words, "Redis on 127.0.0.1:6379 refuses since ") {
			t.Fatalf("the pool's services %+v, want its Redis down", sh)
		}
		if m.dialed(mysqlAddr) != 0 {
			t.Fatal("the check dialed a MySQL the pool does not need")
		}
	})
	t.Run("no databases, no factory repository", func(t *testing.T) {
		h, m, c := serviceHarness(t, false)
		m.set(mysqlAddr, true)
		m.set(redisAddr, true)
		h.startup()
		for range 10 {
			h.advance(time.Minute)
			tickProbed(h, c)
		}
		if g := h.e.serviceGate(h.ctx, h.cfg.Pools[0]); g.text != "" {
			t.Fatalf("the pool waits for %q", g.text)
		}
		if m.dialed(mysqlAddr)+m.dialed(redisAddr) != 0 {
			t.Fatal("the check dialed a service no watched repository needs")
		}
		if evs := h.events("daemon.service_down"); len(evs) != 0 {
			t.Fatalf("daemon.service_down %+v for a service nothing needs", evs)
		}
		if raw, ok := h.e.getKV(h.ctx, KVServices); ok {
			t.Fatalf("kv %s = %s", KVServices, raw)
		}
	})
}

// The review daemon says a service down past the grace once per down
// period: one event, one urgent toast and the record `magnum status` and
// the titles show, however long it stays down; when it answers, the record
// goes and one event and one info toast say how long it was down.
func TestTheReviewDaemonSaysAServiceDownOnceAndItsLift(t *testing.T) {
	h, m, c := serviceHarness(t, true)
	h.startup()
	tickProbed(h, c)
	m.set(mysqlAddr, true)
	for range 90 {
		h.advance(time.Minute)
		tickProbed(h, c)
	}
	if evs := h.events("daemon.service_down"); len(evs) != 1 || evs[0].Level != "warn" ||
		!strings.Contains(evs[0].Message, ": start it in your database app; reviews of talkable/talkable wait for it") {
		t.Fatalf("daemon.service_down %+v, want one", evs)
	}
	h.e.toastWG.Wait()
	toasts := slices.DeleteFunc(h.nh.all(), func(s string) bool { return !strings.Contains(s, "MySQL is down") })
	if len(toasts) != 1 {
		t.Fatalf("toasts %q, want one", toasts)
	}
	raw, _ := h.e.getKV(h.ctx, KVServices)
	recs := ParseServiceRecords(raw)
	if len(recs) != 1 || !recs[0].Period.Stands() || !strings.HasPrefix(recs[0].Line(h.clock.Now()), "MySQL on 127.0.0.1:3306 refuses since ") {
		t.Fatalf("the records %+v, want MySQL's line", recs)
	}
	m.set(mysqlAddr, false)
	h.advance(time.Minute)
	tickProbed(h, c)
	if evs := h.events("daemon.service_up"); len(evs) != 1 || !strings.Contains(evs[0].Message, "answers again after 1 hour 30 minutes") {
		t.Fatalf("daemon.service_up %+v, want one that says how long", evs)
	}
	raw, _ = h.e.getKV(h.ctx, KVServices)
	if recs := ParseServiceRecords(raw); len(recs) != 1 || recs[0].Period.Stands() {
		t.Fatalf("the records %+v after the answer, want the line lifted (kept for the flap rule)", recs)
	}
	for range 12 {
		h.advance(time.Minute)
		tickProbed(h, c)
	}
	if _, ok := h.e.getKV(h.ctx, KVServices); ok {
		t.Fatal("the record outlived the flap window")
	}
}

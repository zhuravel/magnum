package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// pgAddr is the Postgres a listed postgres checks when no env names one.
const pgAddr = "127.0.0.1:5432"

// A pool whose services lists postgres holds its rounds while Postgres
// refuses, as a down MySQL holds a pool that names databases: the round
// waits ("review · Postgres down") and starts once Postgres answers.
func TestAPoolThatListsPostgresWaitsWhileItRefuses(t *testing.T) {
	h, m, c := serviceHarness(t, false, func(h *harness) { h.cfg.Pools[0].Services = []string{config.ServicePostgres} })
	m.set(pgAddr, true)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	tickProbed(h, c)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
	tickProbed(h, c)
	h.advance(5 * time.Minute)
	tickProbed(h, c)
	if got := h.pr(2).State; got != store.PRQueued {
		t.Fatalf("talkable#2 is %s while Postgres refuses, want it queued", got)
	}
	raw, _ := h.e.getKV(h.ctx, KVPRWait(h.pr(2).ID))
	w, ok := ParseWait(raw)
	if !ok || w.Reason != WaitService || w.Short(h.clock.Now()) != "review · Postgres down" ||
		!strings.HasPrefix(w.Sentence("talkable#2", h.clock.Now()), "review waits: Postgres on 127.0.0.1:5432 refuses since ") {
		t.Fatalf("the wait %+v (%q), want Postgres's", w, w.Sentence("talkable#2", h.clock.Now()))
	}
	if m.dialed(mysqlAddr) != 0 {
		t.Fatal("the check dialed a MySQL the pool does not need")
	}
	m.set(pgAddr, false)
	h.advance(time.Minute)
	tickProbed(h, c)
	h.tick()
	h.wantState(2, store.PRReviewed)
}

// The review side's needs take the [[factory.repo]]'s list: a pool with no
// list and no databases waits for the Postgres its repository's factory
// section lists.
func TestAPoolWaitsForThePostgresItsFactoryRepoLists(t *testing.T) {
	h, m, c := serviceHarness(t, false, func(h *harness) {
		h.cfg.Factory.Repos = []config.FactoryRepo{{Repo: h.cfg.Pools[0].Repo, CopyName: "factory{n}", MaxCopies: 1,
			Services: []string{config.ServicePostgres}}}
	})
	m.set(pgAddr, true)
	h.startup()
	tickProbed(h, c)
	if sh, held := h.e.poolServiceHold(h.ctx, h.cfg.Pools[0]); !held || sh.unchecked || sh.svc.String() != "Postgres on "+pgAddr {
		t.Fatalf("the pool's services: %+v held %v, want the Postgres its factory repository lists, down", sh, held)
	}
}

// services = [] on a pool that names databases checks nothing for it: no
// MySQL dial, no wait, no line, though MySQL refuses.
func TestAPoolThatListsNoServicesChecksNothing(t *testing.T) {
	h, m, c := serviceHarness(t, true, func(h *harness) { h.cfg.Pools[0].Services = []string{} })
	m.set(mysqlAddr, true)
	h.startup()
	for range 5 {
		h.advance(time.Minute)
		tickProbed(h, c)
	}
	if g := h.e.serviceGate(h.ctx, h.cfg.Pools[0]); g.text != "" {
		t.Fatalf("the pool waits for %q", g.text)
	}
	if n := m.dialed(mysqlAddr); n != 0 {
		t.Fatalf("%d dials of a MySQL the pool lists none of", n)
	}
	if evs := h.events("daemon.service_down"); len(evs) != 0 {
		t.Fatalf("daemon.service_down %+v", evs)
	}
}

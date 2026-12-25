package engine

import (
	"testing"

	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A round that reloads its slot's schema can ask whether the services of
// that slot's pool answer (ReadinessPlan.ServicesDown, a fresh probe each
// time): after a reset that lost its connection the pipeline waits on it,
// then runs the reset once more. A daemon with no check finds none down.
func TestARoundThatReloadsTheSchemaAsksWhetherItsServicesAnswer(t *testing.T) {
	h, m, _ := resetRig(t)
	h.reviewedPR(2, "b1")
	rd := h.rd.all()[0].Readiness
	if len(rd.ResetDB) == 0 || rd.ServicesDown == nil {
		t.Fatalf("the round reloads the schema (%q) without ServicesDown", rd.ResetDB)
	}
	for _, tc := range []struct {
		addr string
		want string
	}{{mysqlAddr, "MySQL on 127.0.0.1:3306 refuses"}, {redisAddr, "Redis on 127.0.0.1:6379 refuses"}} {
		m.set(tc.addr, true)
		h.advance(services.FreshAfter)
		if got := rd.ServicesDown(h.ctx); got != tc.want {
			t.Fatalf("ServicesDown = %q while %s refuses, want %q", got, tc.addr, tc.want)
		}
		m.set(tc.addr, false)
		h.advance(services.FreshAfter)
		if got := rd.ServicesDown(h.ctx); got != "" {
			t.Fatalf("ServicesDown = %q once every service answers, want none", got)
		}
	}
	if rd.NoServices {
		t.Fatal("NoServices for a pool with a MySQL and a Redis")
	}
	h.e.d.Services = nil
	if got := rd.ServicesDown(h.ctx); got != "" {
		t.Fatalf("ServicesDown = %q without a check, want none", got)
	}
}

// A plan says when magnum has no service of the pool to ask: a pool that
// lists none, and a daemon with no check.
func TestARoundThatReloadsTheSchemaSaysWhenItHasNoServiceToAsk(t *testing.T) {
	storetest.Parallel(t)
	for name, mod := range map[string]func(*harness){
		"the pool lists none": func(h *harness) { h.cfg.Pools[0].Services = []string{} },
		"no check":            func(h *harness) { h.d.Services = nil },
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := serviceHarness(t, true, func(h *harness) {
				p := &h.cfg.Pools[0]
				p.SchemaPaths, p.ResetDB = []string{"db/"}, []string{"bin/rails db:schema:load"}
				mod(h)
			})
			h.reviewedPR(2, "b1")
			if rd := h.rd.all()[0].Readiness; rd.ServicesDown == nil || !rd.NoServices {
				t.Fatalf("NoServices = %v (ServicesDown set: %v), want the plan to say there is none to ask", rd.NoServices, rd.ServicesDown != nil)
			}
		})
	}
}

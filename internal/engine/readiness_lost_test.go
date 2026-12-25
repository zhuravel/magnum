package engine

import (
	"testing"

	"github.com/zhuravel/magnum/internal/services"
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
	h.e.d.Services = nil
	if got := rd.ServicesDown(h.ctx); got != "" {
		t.Fatalf("ServicesDown = %q without a check, want none", got)
	}
}

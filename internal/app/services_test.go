package app

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/services"
)

// An App made with a check of the machine's services gives its slots a
// ServiceDown that answers for a down service, so a release whose reload
// failed twice while the pool's MySQL refuses breaks no slot (the slots'
// TestAReleaseWhoseReloadFailsWhileAServiceIsDownBreaksNothing); an App with
// no check (the CLI, a dry run) asks nothing. Mutant: app.wire leaves the
// slots' ServiceDown nil (P3-3 of dbdown's review: no row had it).
func TestAnAppWithACheckGivesItsSlotsTheServiceDown(t *testing.T) {
	refused := func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial tcp 127.0.0.1:3306: connect: connection refused")
	}
	pool := config.Pool{Repo: "talkable/talkable", Databases: []string{"talkable_development__{slug}"}}
	a, _ := testApp(t, Options{Services: services.New(refused, "", nil)})
	if got := a.Slots.ServiceDown(context.Background(), pool); got != "MySQL on 127.0.0.1:3306 refuses" {
		t.Fatalf("the slots' ServiceDown says %q of a pool whose MySQL refuses, want the service", got)
	}
	plain, _ := testApp(t, Options{})
	if got := plain.Slots.ServiceDown(context.Background(), pool); got != "" {
		t.Fatalf("an App with no check: the slots' ServiceDown says %q, want nothing asked", got)
	}
}

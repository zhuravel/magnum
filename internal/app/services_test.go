package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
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

// The review daemon says once, at its start, that the check of the
// machine's services probes no MySQL off this Mac's loopback, and why; it
// names no password. With the MySQL on loopback it says nothing.
func TestTheDaemonSaysAtItsStartThatItProbesNoMySQLOffLoopback(t *testing.T) {
	noDial := func(context.Context, string, string) (net.Conn, error) {
		t.Error("the check dialed at the App's start")
		return nil, errors.New("no dial")
	}
	for _, c := range []struct {
		dsn  string
		says bool
	}{{"root:hunter2secret@tcp(192.0.2.10:3306)/", true}, {"root:hunter2secret@tcp(127.0.0.1:3306)/", false}} {
		var log bytes.Buffer
		testApp(t, Options{MySQLDSN: c.dsn, Services: services.New(noDial, c.dsn, nil), Logger: slog.New(slog.NewTextHandler(&log, nil))})
		said := strings.Count(log.String(), "the check of the machine's services does not probe the MySQL")
		if c.says && (said != 1 || !strings.Contains(log.String(), "MySQL on 192.0.2.10:3306 is off this Mac's loopback")) ||
			!c.says && said != 0 || strings.Contains(log.String(), "hunter2secret") {
			t.Fatalf("%s: the start's log says it %d times, want %v, with no password:\n%s", c.dsn, said, c.says, log.String())
		}
	}
}

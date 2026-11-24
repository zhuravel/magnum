package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/services"
)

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

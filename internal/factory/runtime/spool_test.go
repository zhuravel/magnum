package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/alertspool"
)

// spooled is "kind tool reason until?" of each record in dir, oldest first.
func spooled(t *testing.T, dir string) []string {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".") && !strings.HasPrefix(e.Name(), "heartbeat-") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names) // every name of these years starts with 19 digits
	var out []string
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := alertspool.Check(b); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var r struct {
			Daemon, Kind string
			Tool, Reason *string
			Until        *string
		}
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		line := r.Daemon + " " + r.Kind + " " + *r.Tool + " " + *r.Reason
		if r.Until != nil {
			line += " until"
		}
		out = append(out, line)
	}
	return out
}

// A factory login pause writes one kind_paused record however often a
// launch finds the kind logged out again, and its lift one kind_resumed; a
// usage pause past its reset writes kind_resumed when a launch finds it
// ended.
func TestAFactoryLoginPauseWritesOneRecordAndItsLiftOne(t *testing.T) {
	g := newRig(t)
	dir := filepath.Join(t.TempDir(), "alerts")
	g.alerts = alertspool.New(dir, alertspool.Factory)
	g.restart()
	g.r.pause(g.ctx, agents.KindClaude, pauseLogin, time.Time{})
	g.r.pause(g.ctx, agents.KindClaude, pauseLogin, time.Time{})
	g.r.lift(agents.KindClaude, "its login check passes", pauseLogin)
	g.r.pause(g.ctx, agents.KindCodex, pauseUsage, g.clock.Now().Add(time.Hour))
	g.r.pause(g.ctx, agents.KindCodex, pauseUsage, g.clock.Now().Add(time.Hour))
	g.clock.Add(time.Hour)
	if w := g.r.paused(agents.KindCodex); w != nil {
		t.Fatalf("the usage pause past its reset still holds: %v", w)
	}
	want := []string{
		"factory kind_paused claude login_required",
		"factory kind_resumed claude login_required",
		"factory kind_paused codex usage_limit until",
		"factory kind_resumed codex usage_limit",
	}
	if got := spooled(t, dir); !slices.Equal(got, want) {
		t.Fatalf("records\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

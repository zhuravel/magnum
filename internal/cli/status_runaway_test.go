package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/runaway"
)

// `magnum status` shows what the runaway guard stopped and left alone in the
// last 24 hours from the guard's own file, the newest first, and nothing
// for a file that is missing or empty.
func TestStatusShowsTheRunawayGuardsStopsAndWarnings(t *testing.T) {
	_, _, d, now := statusFixture(t)
	status := func() (statusReport, string) {
		t.Helper()
		r, err := statusGather(context.Background(), d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		return r, b.String()
	}
	write := func(rs ...runaway.Record) {
		t.Helper()
		var b []byte
		for _, r := range rs {
			line, _ := json.Marshal(r)
			b = append(append(b, line...), '\n')
		}
		if err := os.MkdirAll(filepath.Dir(d.Layout.Runaways()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(d.Layout.Runaways(), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const guard = "runaway:  guard set to stop an agents' process group at 400 processes or 50% of the memory under pressure\n"
	if _, out := status(); strings.Count(out, "runaway") != 1 || !strings.Contains(out, guard) {
		t.Fatalf("want the guard's limits alone without a file:\n%s", out)
	}
	write()
	if _, out := status(); strings.Count(out, "runaway") != 1 {
		t.Fatalf("a runaway record for an empty file:\n%s", out)
	}

	stopped := runaway.Record{At: now.Add(-2 * time.Hour), Kind: runaway.KindStopped, Rule: runaway.RuleCount, PGID: 5000, Procs: 2039,
		Names: "node x2039", PR: "talkable/talkable#11940", Folder: "/Volumes/Work/.ms/r/abcdefgh", Killed: 2037, Left: 2, Accepted: 3, Tries: 2, Why: "the guard panicked"}
	kept := runaway.Record{At: now.Add(-time.Hour), Kind: runaway.KindKept, Rule: runaway.RuleMemory, PGID: 6000, Procs: 1, MemoryBytes: 33 << 30,
		Names: "no\x1b[31mde x1", Folder: "/Volumes/Work/.ms/f/abcdefgh", Why: "process 6001 (sh) cannot be proven"}
	old := stopped
	old.At, old.PGID = now.Add(-25*time.Hour), 4000
	write(old, stopped, kept)
	r, out := status()
	want := guard + "runaway:  left 1 process of /Volumes/Work/.ms/f/abcdefgh alone at " + inspClock(now, kept.At) + " (no [31mde x1; 33.0 GB; pgid 6000): process 6001 (sh) cannot be proven\n" +
		"runaway:  stopped 2039 processes of talkable/talkable#11940 at " + inspClock(now, stopped.At) + " (node x2039; 3 accepted by parentage; try 2; pgid 5000): 2037 killed, 2 still there; the guard panicked\n"
	if !strings.Contains(out, want) || strings.Contains(out, "4000") {
		t.Fatalf("status:\n%s\nwant\n%s", out, want)
	}
	if len(r.Runaways) != 2 {
		t.Fatalf("the report has %+v, want the two of the last 24 hours", r.Runaways)
	}
	write(stopped, stopped, stopped, stopped, stopped, stopped, stopped)
	if _, out := status(); strings.Count(out, "runaway:  stopped") != 5 || !strings.Contains(out, "runaway:  2 more in the last 24 hours") {
		t.Fatalf("seven records:\n%s", out)
	}
}

func TestStatusSaysTheRunawayGuardsLimits(t *testing.T) {
	for want, limits := range map[string][2]int{
		"guard off": {0, 0},
		"guard set to stop an agents' process group at 700 processes":                    {700, 0},
		"guard set to stop an agents' process group at 60% of the memory under pressure": {0, 60},
	} {
		cfg := config.Defaults()
		cfg.Daemon.RunawayProcs, cfg.Daemon.RunawayMemoryPercent = limits[0], limits[1]
		if got := statusRunawayGuard(cfg); got != want {
			t.Errorf("%v: %q, want %q", limits, got, want)
		}
	}
}

// The daemon's guard takes [daemon]'s limits, the layout's file and ps's
// resident memory.
func TestTheRunawayGuardTakesTheConfigsLimits(t *testing.T) {
	cfg := config.Defaults()
	cfg.Daemon.RunawayProcs, cfg.Daemon.RunawayMemoryPercent = 700, 60
	l := paths.Layout{Home: t.TempDir()}
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"ps"}, Result: execx.Result{
		Stdout: []byte("  501     1   500 2048 S    Thu Dec 24 10:00:00 2026     node\n")}}}}
	o := runawayOptions(cfg, l, run, nil)
	if o.Procs != 700 || o.MemoryPercent != 60 || o.File != l.Runaways() || len(o.Roles) == 0 {
		t.Fatalf("options %+v", o)
	}
	if rss, err := o.RSS(t.Context()); err != nil || rss[501] != 2<<20 {
		t.Fatalf("resident memory %v, %v; want 2 MiB for pid 501", rss, err)
	}
}

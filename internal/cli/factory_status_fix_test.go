package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// `magnum factory status` lists the fix loops at work in its in-flight line
// (R7 of the engine owner's review of T3a): a PR work row in fixing,
// local_review or pushing is what `factory install` waits for beside the
// daemon's own work, so the status names it, from the factory's registry
// (read only), in its words and its JSON; a queued or held loop is none.
func TestFactoryStatusListsTheFixLoopsInFlight(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250})
	reg, id := fixLoopIn(t, dt, registry.PRWorkFixing)
	held, err := reg.EnsurePRWork(t.Context(), "example/shop", 8)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpdatePRWork(t.Context(), held.ID, nil, registry.PRWorkHeld, func(u *registry.PRWorkUpdate) { u.Set("cycle", 1) }); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "status"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "in flight: fix loop of example/shop#7 (fixing, cycle 1")
	if strings.Contains(dt.stdout.String(), "example/shop#8") {
		t.Fatalf("the status lists the held loop: %s", dt.stdout)
	}

	dt.stdout.Reset()
	if code := dt.run("factory", "status", "--json"); code != 0 {
		t.Fatalf("--json: exit %d, stderr %s", code, dt.stderr)
	}
	var got struct {
		Daemon struct {
			Work []struct{ Kind, What string } `json:"work"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, dt.stdout)
	}
	if len(got.Daemon.Work) != 1 || got.Daemon.Work[0].Kind != "fix" {
		t.Fatalf("the JSON's work %+v, want the fix loop of PR work %d", got.Daemon.Work, id)
	}
}

// `magnum factory status` says what keeps autofix off a PR the factory fixes,
// from the look's ledger, with its end: your stop's hold of a head and a
// failed start's backoff while it runs (one that ran out is not said).
func TestFactoryStatusSaysWhatHoldsAutofix(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250})
	reg, id := fixLoopIn(t, dt, registry.PRWorkIdle)
	now := time.Now()
	head := strings.Repeat("a", 40)
	l := fixwork.Ledger{Stopped: &fixwork.StopHold{Head: head, At: now.Add(-time.Minute)},
		StartFail: &fixwork.StartFail{Head: head, Fails: 2, Cause: "the machine's database refuses", At: now, Next: now.Add(10 * time.Minute)}}
	if err := reg.UpdatePRWork(t.Context(), id, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "status"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out := dt.stdout.String()
	actContains(t, out, "autofix holds example/shop#7: you stopped its fix loop at aaaaaaa: autofix starts none until the head moves",
		"autofix holds example/shop#7: the fix loop's start failed at aaaaaaa (the machine's database refuses; 2 failures in a row): "+
			"autofix starts it again at")
}

// A loop in phase fixing that has sent no turn yet (its loop record's
// unstarted) waits to start: `magnum factory status` says so in the one word,
// with why from the record, never that it is fixing.
func TestFactoryStatusSaysAnUnstartedLoopWaitsToStart(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250})
	fixLoopIn(t, dt, registry.PRWorkFixing)
	dir := dt.ctx.Layout.FactoryPRWork("example/shop", 7)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "loop.json"), []byte(`{"work": 1, "unstarted": true, "start_wait": "checkout"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "status"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out := dt.stdout.String()
	actContains(t, out, "fix loop of example/shop#7 (starting, cycle 1: its checkout is not free yet)")
	if strings.Contains(out, "(fixing, cycle 1") {
		t.Fatalf("the status says the unstarted loop is fixing: %s", out)
	}
}

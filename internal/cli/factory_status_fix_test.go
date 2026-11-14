package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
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

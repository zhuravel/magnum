package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/textx"
)

// The daemon's memory hold (engine.KVMemoryHold) shows on the memory line,
// which says since when new automatic rounds are held, and as a line that
// needs you, naming the largest process groups with what to do; --json has
// memory.hold. Without a hold neither says one.
func TestStatusShowsTheMemoryHold(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	sample, err := json.Marshal(engine.MemorySample{Level: engine.MemoryWarn, Pressure: "warn", SampledAt: now.Add(-20 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVMachineMemory, string(sample)); err != nil {
		t.Fatal(err)
	}
	render := func() (string, statusReport) {
		t.Helper()
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		return b.String(), r
	}
	if out, _ := render(); strings.Contains(out, "held since") || strings.Contains(out, "largest") {
		t.Fatalf("a hold shown without one:\n%s", out)
	}

	since, high := now.Add(-5*time.Minute), now.Add(-15*time.Minute)
	hold := engine.MemoryHold{Since: since, HighSince: high, Pressure: "warn",
		Largest: []string{"vitest ×9 40.5 GB (pgid 812, example/shop#7 claude-review)", "Safari 3.0 GB (pgid 700)"}}
	raw, err := json.Marshal(hold)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVMemoryHold, string(raw)); err != nil {
		t.Fatal(err)
	}
	out, r := render()
	held := "new automatic rounds held since " + textx.Clock(since, now) + " (warn or critical since " + textx.Clock(high, now) + ")"
	actContains(t, out,
		"memory:   pressure warn, swap unknown, 1 agent live (0 working), sampled 20s ago; "+held+"\n",
		"needs you: memory pressure: "+held+"; largest: vitest ×9 40.5 GB (pgid 812, example/shop#7 claude-review), Safari 3.0 GB (pgid 700)\n",
		"fix: stop what you do not need among the largest process groups (`kill -- -<pgid>`); "+
			"new automatic rounds resume after two normal samples in a row, and `magnum review <ref>` runs one now")
	js, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Memory struct {
			Hold *engine.MemoryHold `json:"hold"`
		} `json:"memory"`
	}
	if err := json.Unmarshal(js, &got); err != nil || got.Memory.Hold == nil || len(got.Memory.Hold.Largest) != 2 || !got.Memory.Hold.Since.Equal(since) {
		t.Fatalf("json memory.hold = %+v (%v)", got.Memory.Hold, err)
	}
}

// The needs-you line of the hold says what holds the memory as the daemon
// last read it: the swap, the three processes with the largest footprint
// (compressed memory included), and the Docker stacks magnum's agents
// started that are still up, each with its round, and its fix says how to
// end a stack; --json has them in memory.hold. A hold that still runs
// rounds at warn (memory_hold_rounds) says how many on both lines, and
// --json has them as memory.hold.rounds.
func TestStatusNamesTheMemoryHoldsSwapTopProcessesAndDockerStacks(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	sample, err := json.Marshal(engine.MemorySample{Level: engine.MemoryWarn, Pressure: "warn", SampledAt: now.Add(-20 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVMachineMemory, string(sample)); err != nil {
		t.Fatal(err)
	}
	since, high := now.Add(-5*time.Minute), now.Add(-15*time.Minute)
	hold := engine.MemoryHold{Since: since, HighSince: high, Pressure: "warn", Rounds: 1,
		Swap:    &engine.MemorySwap{UsedBytes: 169 * (1 << 30) / 10, TotalBytes: 174 * (1 << 30) / 10},
		Top:     []string{"OrbStack Helper 7.5 GB", "hook-server 5.1 GB", "WindowServer 3.8 GB"},
		Stacks:  []string{"shop-e2e (3 containers, example/shop#7 claude-review)"},
		Largest: []string{"Safari 3.0 GB (pgid 700)"}}
	raw, err := json.Marshal(hold)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVMemoryHold, string(raw)); err != nil {
		t.Fatal(err)
	}
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	statusRender(&b, r)
	held := "new automatic rounds held since " + textx.Clock(since, now) + " (warn or critical since " + textx.Clock(high, now) +
		"; at warn 1 automatic round still runs at a time, at critical none)"
	actContains(t, b.String(),
		"sampled 20s ago; "+held+"\n",
		"needs you: memory pressure: "+held+"; swap 16.9 of 17.4 GB used; top: OrbStack Helper 7.5 GB, hook-server 5.1 GB, WindowServer 3.8 GB; "+
			"1 Docker stack magnum's agents started is still up: shop-e2e (3 containers, example/shop#7 claude-review); largest: Safari 3.0 GB (pgid 700)\n",
		"fix: stop what you do not need among the largest process groups (`kill -- -<pgid>`) and end a Docker stack you do not need "+
			"(`docker compose -p <project> down -v`); new automatic rounds resume after two normal samples in a row, and `magnum review <ref>` runs one now")
	js, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Memory struct {
			Hold *engine.MemoryHold `json:"hold"`
		} `json:"memory"`
	}
	if err := json.Unmarshal(js, &got); err != nil || got.Memory.Hold == nil || len(got.Memory.Hold.Top) != 3 ||
		len(got.Memory.Hold.Stacks) != 1 || got.Memory.Hold.Swap == nil || got.Memory.Hold.Rounds != 1 {
		t.Fatalf("json memory.hold = %+v (%v)", got.Memory.Hold, err)
	}
}

// A hold whose early park is on (memory_hold_park_after) says when idle
// agents park and what the park took and failed so far, on the memory line
// and the needs-you line; --json has them as memory.hold.park_after,
// parked_agents, parked_prs and park_failures.
func TestStatusSaysWhenTheMemoryHoldParksIdleAgentsAndWhatItParked(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	sample, err := json.Marshal(engine.MemorySample{Level: engine.MemoryWarn, Pressure: "warn", SampledAt: now.Add(-20 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVMachineMemory, string(sample)); err != nil {
		t.Fatal(err)
	}
	since, high := now.Add(-5*time.Minute), now.Add(-15*time.Minute)
	hold := engine.MemoryHold{Since: since, HighSince: high, Pressure: "warn", ParkAfter: "2m", ParkedAgents: 3, ParkedPRs: 2, ParkFailures: 1}
	raw, err := json.Marshal(hold)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVMemoryHold, string(raw)); err != nil {
		t.Fatal(err)
	}
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	statusRender(&b, r)
	held := "new automatic rounds held since " + textx.Clock(since, now) + " (warn or critical since " + textx.Clock(high, now) +
		"; idle agents park after 2m, a judge only at critical; 3 agents of 2 PRs parked, 1 park failed so far)"
	actContains(t, b.String(), "sampled 20s ago; "+held+"\n", "needs you: memory pressure: "+held)
	js, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Memory struct {
			Hold *engine.MemoryHold `json:"hold"`
		} `json:"memory"`
	}
	if err := json.Unmarshal(js, &got); err != nil || got.Memory.Hold == nil || got.Memory.Hold.ParkAfter != "2m" ||
		got.Memory.Hold.ParkedAgents != 3 || got.Memory.Hold.ParkedPRs != 2 || got.Memory.Hold.ParkFailures != 1 {
		t.Fatalf("json memory.hold = %+v (%v)", got.Memory.Hold, err)
	}
}

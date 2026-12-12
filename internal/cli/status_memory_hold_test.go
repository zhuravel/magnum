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

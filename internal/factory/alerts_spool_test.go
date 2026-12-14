package factory

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/store"
)

// withSpool gives the factory an alert spool in dir.
func withSpool(dir string) func(*Deps) {
	return func(d *Deps) { d.Alerts = alertspool.New(dir, alertspool.Factory) }
}

type spoolRec struct {
	Daemon string  `json:"daemon"`
	Kind   string  `json:"kind"`
	Tool   *string `json:"tool"`
	Until  *string `json:"until"`
	Count  *int    `json:"count"`
}

// spooled are the spool's records, oldest first, each checked against the
// contract.
func spooled(t *testing.T, dir string) []spoolRec {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "heartbeat-") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	nano := func(name string) int64 {
		n, _ := strconv.ParseInt(name[:strings.IndexByte(name, '-')], 10, 64)
		return n
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(nano(a), nano(b)) })
	var out []spoolRec
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := alertspool.Check(b); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var r spoolRec
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func spoolKinds(recs []spoolRec) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.Kind
	}
	return out
}

// heartbeat is the factory's heartbeat's tick, 0 when there is none.
func heartbeat(t *testing.T, dir string) uint64 {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "heartbeat-factory.json"))
	if err != nil {
		return 0
	}
	if err := alertspool.CheckHeartbeat(b); err != nil {
		t.Fatal(err)
	}
	var hb struct {
		Tick uint64 `json:"tick"`
	}
	if err := json.Unmarshal(b, &hb); err != nil {
		t.Fatal(err)
	}
	return hb.Tick
}

// Each factory tick ends by replacing the heartbeat with its own number,
// in the loop (Run) as at a single tick.
func TestBeatRunsOncePerTickInTheFactoryLoop(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "alerts")
	h := newHarness(t, withSpool(dir))
	sigs := h.captureSignals()
	done := make(chan error, 1)
	go func() { done <- h.e.Run(h.ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for heartbeat(t, dir) < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	h.e.Kick()
	for heartbeat(t, dir) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	(<-sigs) <- syscall.SIGTERM
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after SIGTERM")
	}
	n := heartbeat(t, dir)
	if n < 2 || n != h.e.ticks {
		t.Fatalf("heartbeat of tick %d after %d ticks, want the last one, 2 or more", n, h.e.ticks)
	}
	h.tick()
	if m := heartbeat(t, dir); m != n+1 {
		t.Fatalf("heartbeat after one more tick: %d, want %d", m, n+1)
	}
}

// The number of what waits on you writes factory_needs_you at the first
// count after the start (0 included: an earlier daemon's count may stand)
// and at each change, not at a tick that keeps it.
func TestTheNumberOfWaitsOnYouWritesOnChange(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "alerts")
	h := newHarness(t, withSpool(dir))
	h.e.spoolNeeds(0)
	h.e.spoolNeeds(0)
	h.e.spoolNeeds(2)
	h.e.spoolNeeds(2)
	h.e.spoolNeeds(0)
	recs := spooled(t, dir)
	var counts []int
	for _, r := range recs {
		if r.Kind != "factory_needs_you" || r.Count == nil || r.Daemon != "factory" {
			t.Fatalf("record %+v", r)
		}
		counts = append(counts, *r.Count)
	}
	if !slices.Equal(counts, []int{0, 2, 0}) {
		t.Fatalf("counts %v, want 0, 2, 0", counts)
	}
	h.tick() // the tick's saveNeeds counts 0 again: nothing new
	if got := len(spooled(t, dir)); got != 3 {
		t.Fatalf("%d records after a tick with no wait, want 3", got)
	}
}

// A NEEDS YOU blocker of the machine writes its record once: the panes'
// hold panes_down, the disk's disk_low, a service's service_down with its
// kind, an infrastructure hold infra_paused; a blocker the contract has no
// kind for writes none.
func TestAMachineBlockerWritesItsRecordOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "alerts")
	h := newHarness(t, withSpool(dir))
	now := h.clock.Now()
	h.e.holds[HoldInfra] = &Hold{Kind: HoldInfra, Reason: "dns", Since: now, Next: now.Add(5 * time.Minute)}
	h.e.holds["service:mysql"] = &Hold{Kind: HoldInfra, Service: services.Service{Kind: "MySQL", Network: "tcp", Addr: "127.0.0.1:3306"}, Since: now}
	for range 2 {
		h.e.raiseBlocker(h.ctx, HoldHerdr, "herdr does not answer")
		h.e.raiseBlocker(h.ctx, HoldDisk, "disk: 3.1 GB free, below half of 15 GB")
		h.e.raiseBlocker(h.ctx, "service:mysql", "MySQL on 127.0.0.1:3306 refuses")
		h.e.raiseBlocker(h.ctx, HoldInfra, "dns: lookup github.com: no such host")
		h.e.raiseBlocker(h.ctx, HoldReboot, "the drain for a reboot still holds")
	}
	recs := spooled(t, dir)
	if got := spoolKinds(recs); !slices.Equal(got, []string{"panes_down", "disk_low", "service_down", "infra_paused"}) {
		t.Fatalf("records %v", got)
	}
	if store.Deref(recs[2].Tool) != "mysql" || store.Deref(recs[3].Until) == "" {
		t.Fatalf("records %+v", recs)
	}
}

// The factory's stall watchdog writes daemon_stalled and daemon_recovered.
func TestAFactoryStallAndItsRecoveryWriteTheirRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "alerts")
	h := newHarness(t, withSpool(dir))
	h.e.loopStalled(h.ctx, 10*time.Minute)
	h.e.loopRecovered(12 * time.Minute)
	if got := spoolKinds(spooled(t, dir)); !slices.Equal(got, []string{"daemon_stalled", "daemon_recovered"}) {
		t.Fatalf("records %v", got)
	}
}

// No spool, no file: a factory with [alerts] off writes nothing.
func TestAFactoryWithoutASpoolWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.e.raiseBlocker(h.ctx, HoldDisk, "disk low")
	h.e.spoolNeeds(3)
	if h.e.needsSpooled != nil {
		t.Fatal("an off spool counted the waits")
	}
}

// A runtime pause that ends while the factory holds for herdr ends on that
// tick: the hold skips the runtime's observe pass, so the engine ends the
// expired pauses itself (Runtime.EndPauses), and their kind_resumed is not
// late by the length of the outage.
func TestAPauseThatEndsDuringAHerdrHoldEndsOnThatTick(t *testing.T) {
	h := newHarness(t)
	h.e.holds[HoldHerdr] = &Hold{Kind: HoldHerdr, Reason: "herdr does not answer", Since: h.clock.Now()}
	h.e.observe(h.ctx)
	if n := h.rt.endPausesCount(); n != 1 {
		t.Fatalf("EndPauses ran %d times on a tick held for herdr, want once", n)
	}
	if n := h.rt.observeCount(); n != 0 {
		t.Fatalf("the runtime's observe pass ran %d times while herdr is held", n)
	}
}

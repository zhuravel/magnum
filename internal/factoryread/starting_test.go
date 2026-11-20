package factoryread

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
)

// The readers of the factory's fix loops say a loop in phase fixing that
// has sent no turn yet (its loop record's unstarted) waits to start, in the
// one word, with why from its record: the board's cell, what it does, its
// state for the status card, FixJobs and the lease magnum reads (LeaseIn,
// which still holds the round: Fixing). A loop record that does not read
// says nothing of it.
func TestTheReadersSayAnUnstartedLoopIsStarting(t *testing.T) {
	path := fixture(t, workRow("example/shop", 7, "fixing", 1, "factory 100", time.Now().Add(time.Hour), "", "", ""))
	l := layoutOf(path)
	dir := l.FactoryPRWork("example/shop", 7)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, loopRecordFile)
	if err := os.WriteFile(record, []byte(`{"unstarted": true, "start_wait": "checkout"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	loops, err := ReadFixLoops(ctx, l, []PR{{Repo: "example/shop", Number: 7}})
	if err != nil {
		t.Fatal(err)
	}
	fl, ok := loops.Of("example/shop", 7)
	if !ok || !fl.Starting() {
		t.Fatalf("the loop %+v, want it starting", fl)
	}
	if got, want := fl.Short("fx-fixer"), fmt.Sprintf("starting %d/%d", fl.Cycle, fl.Cap); got != want {
		t.Errorf("the board's cell = %q, want starting", got)
	}
	if got := fl.Doing(); got != "starting: its checkout is not free yet" {
		t.Errorf("Doing = %q", got)
	}
	if st := fl.State("fx-fixer"); !st.Starting || st.StartWait != fixwork.StartWaitCheckout || StateDoing(st) != "starting: its checkout is not free yet" {
		t.Errorf("State = %+v", st)
	}
	jobs, err := FixJobs(ctx, l)
	if err != nil || len(jobs) != 1 || !jobs[0].Starting || jobs[0].StartWait != fixwork.StartWaitCheckout {
		t.Errorf("FixJobs = %+v, %v; want the loop starting, waiting for its checkout", jobs, err)
	}
	lease, err := LeaseIn(ctx, l, "Example/Shop", 7)
	if err != nil || !lease.Fixing || !lease.Starting || lease.StartWait != fixwork.StartWaitCheckout {
		t.Errorf("LeaseIn = %+v, %v; want the lease held, starting", lease, err)
	}

	if err := os.WriteFile(record, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if lease, err := LeaseIn(ctx, l, "example/shop", 7); err != nil || lease.Starting || !lease.Fixing {
		t.Errorf("LeaseIn over a record that does not read = %+v, %v; want the lease, not starting", lease, err)
	}
	if jobs, err := FixJobs(ctx, l); err != nil || len(jobs) != 1 || jobs[0].Starting {
		t.Errorf("FixJobs over a record that does not read = %+v, %v", jobs, err)
	}
}

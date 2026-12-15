package engine

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/dockerx"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
)

// fakeWhy is what holds the memory as the hold reads it: the processes by
// footprint (top) and the machine's Docker stacks, each read counted.
type fakeWhy struct {
	mu     sync.Mutex
	top    []execx.Footprint
	stacks []dockerx.Stack
	tops   int
	lists  int
}

func (f *fakeWhy) readTop(context.Context) ([]execx.Footprint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tops++
	return slices.Clone(f.top), nil
}

func (f *fakeWhy) readStacks(context.Context) ([]dockerx.Stack, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return slices.Clone(f.stacks), nil
}

func (f *fakeWhy) reads() (tops, lists int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tops, f.lists
}

// gb is n GiB in bytes.
func gb(n float64) int64 { return int64(n * (1 << 30)) }

// upStack is a compose project of n containers in dir, running ones first.
func upStack(project, dir string, n, running int) dockerx.Stack {
	s := dockerx.Stack{Project: project, Dir: dir}
	for i := range n {
		state := "exited"
		if i < running {
			state = "running"
		}
		s.Containers = append(s.Containers, dockerx.Container{Name: project + "-" + string(rune('a'+i)), State: state, Dir: dir})
	}
	return s
}

// The 2026-12-15 case: the hold held 16 PRs for 2.5 hours and every row said
// only "re-review waits for the memory pressure to ease (warn or critical
// since 14:24; ...)", so nobody could tell why. A third-party hook server
// held 5 GB and a compose stack an agent started six days before held 7.5
// GB in the Docker VM, which ps's resident memory does not show. Now the
// hold's words name the swap and the three processes with the largest
// footprint, compressed memory included, and the Docker stacks magnum's
// agents started that are still up: the wait of every held row (the stacks
// counted, `magnum status` naming them), its toast and its record.
func TestTheMemoryHoldNamesTheSwapTheTopProcessesAndTheAgentsDockerStacks(t *testing.T) {
	s := newFakeSysctl()
	f := newFakeProcs(t)
	why := &fakeWhy{top: []execx.Footprint{
		{PID: 10762, Name: "OrbStack Helper", Bytes: gb(7.5)},
		{PID: 45710, Name: "hook-server", Bytes: gb(5.1)},
		{PID: 452, Name: "WindowServer", Bytes: gb(3.8)},
	}}
	h := newHarness(t, s.install, func(h *harness) {
		h.cfg.Daemon.StraySweep = false
		h.d.MachineProcs = MachineProcs{Top: why.readTop, Stacks: why.readStacks, Folder: f.folder}
	})
	sample := memorySampler(h, s)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()

	ended := f.dir(t, "abcdefgh", false, "shop") // its folder went with the round; its stack did not
	scratchSession(h, "claude-review", store.SessionClosed, f.dir(t, "abcdefgh", false), store.RunEnded, h.clock.Now().Add(-6*24*time.Hour))
	why.stacks = []dockerx.Stack{
		upStack("shop-e2e", ended, 3, 3),
		upStack("nobody9", f.dir(t, "bcdefghi", true, "app"), 2, 1),
		upStack("stopped1", f.dir(t, "cdefghij", true), 2, 0), // nothing running: holds no memory
		upStack("mine", "/Users/alice/mine", 2, 2),            // the operator's own
	}

	for range 11 {
		sample("2\n")
	}
	hold, ok := memoryHeld(h)
	if !ok {
		t.Fatal("no hold after 10 minutes at warn")
	}
	wantTop := []string{"OrbStack Helper 7.5 GB", "hook-server 5.1 GB", "WindowServer 3.8 GB"}
	wantStacks := []string{"shop-e2e (3 containers, " + h.repo().FullName() + "#1 claude-review)", "nobody9 (1 container in " + strayPath(f.dir(t, "bcdefghi", false)) + ")"}
	if !slices.Equal(hold.Top, wantTop) || !slices.Equal(hold.Stacks, wantStacks) || hold.Swap == nil || hold.Swap.UsedBytes == 0 {
		t.Fatalf("recorded hold = %+v, want its swap, %q and %q", hold, wantTop, wantStacks)
	}
	w, held := h.e.memoryWait()
	if !held {
		t.Fatal("no wait while the hold is on")
	}
	for _, want := range []string{
		"swap 49.1 of 50.0 GB used; top: OrbStack Helper 7.5 GB, hook-server 5.1 GB, WindowServer 3.8 GB",
		"2 Docker stacks magnum's agents started are still up (`magnum status` names them)",
		"new automatic rounds resume after 2 normal samples in a row",
	} {
		if !strings.Contains(w.Detail, want) {
			t.Fatalf("wait detail %q does not say %q", w.Detail, want)
		}
	}
	bodies := holdBodies(h)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "Memory now: swap 49.1 of 50.0 GB used; top: "+strings.Join(wantTop, ", ")+".") ||
		!strings.Contains(bodies[0], "2 Docker stacks magnum's agents started are still up: shop-e2e, nobody9.") {
		t.Fatalf("hold toasts = %q, want one naming the swap, the top processes and the stacks", bodies)
	}

	why.mu.Lock()
	why.top[0] = execx.Footprint{PID: 10762, Name: "OrbStack Helper", Bytes: gb(1.2)}
	why.stacks = why.stacks[1:] // the stack was ended by hand
	why.mu.Unlock()
	sample("2\n")
	if hold, _ := memoryHeld(h); hold.Top[0] != "OrbStack Helper 1.2 GB" || len(hold.Stacks) != 1 {
		t.Fatalf("hold a minute later = %+v, want the new reading", hold)
	}
	if w, _ := h.e.memoryWait(); !strings.Contains(w.Detail, "1 Docker stack magnum's agents started is still up") {
		t.Fatalf("wait detail a minute later = %q", w.Detail)
	}
	if n := len(holdBodies(h)); n != 1 {
		t.Fatalf("%d hold toasts, want the one of its start", n)
	}
}

// The processes and the stacks are read only when the hold starts or holds,
// with the memory sample (at most once a minute, off the tick), never per
// row or per tick, and never at normal pressure.
func TestTheMemoryHoldReadsWhatHoldsTheMemoryOnlyWhileItHoldsAndAtMostOnceAMinute(t *testing.T) {
	s := newFakeSysctl()
	f := newFakeProcs(t)
	why := &fakeWhy{top: []execx.Footprint{{PID: 1, Name: "OrbStack Helper", Bytes: gb(7.5)}}}
	h := newHarness(t, s.install, func(h *harness) {
		h.cfg.Daemon.StraySweep = false
		h.d.MachineProcs = MachineProcs{Top: why.readTop, Stacks: why.readStacks, Folder: f.folder}
	})
	sample := memorySampler(h, s)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()

	sample("1\n")
	for range 10 {
		sample("2\n") // warn: the tenth is 9 minutes into it, no hold yet
	}
	if tops, lists := why.reads(); tops != 0 || lists != 0 {
		t.Fatalf("read the top processes %d times and the stacks %d before a hold, want none", tops, lists)
	}
	sample("2\n") // the hold starts
	if tops, lists := why.reads(); tops != 1 || lists != 1 {
		t.Fatalf("reads at the hold's start = %d, %d, want 1, 1", tops, lists)
	}
	for range 5 {
		h.tick()
		h.e.memoryWait()
		h.e.health(h.ctx)
	}
	h.e.memWG.Wait()
	if tops, _ := why.reads(); tops != 1 {
		t.Fatalf("ticks and waits within the minute read the top processes %d times, want 1", tops)
	}
	sample("2\n")
	sample("1\n") // a normal sample reads nothing; the hold still holds
	if tops, _ := why.reads(); tops != 2 {
		t.Fatalf("top processes read %d times after two more samples, want 2", tops)
	}
	sample("1\n") // the hold ends
	sample("1\n")
	if tops, _ := why.reads(); tops != 2 {
		t.Fatalf("top processes read %d times after the hold, want 2", tops)
	}
}

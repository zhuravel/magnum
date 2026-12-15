package engine

// What holds the memory while the memory hold holds (DECISIONS "The memory
// hold says what holds the memory"): on 2026-12-15 the hold held new
// automatic rounds for 2.5 hours, and the board's 16 held rows said only
// "re-review waits for the memory pressure to ease (warn or critical since
// 14:24; ...)". A third-party hook server held 5 GB and a compose stack an
// agent had started six days before held 7.5 GB in the Docker VM, whose
// helper's resident memory (the hold's largest groups) leaves out what macOS
// compressed. Now a memory sample at warn or critical, while the hold holds
// or as it starts, also reads the memoryHoldTop processes with the largest
// footprint (top's MEM, compressed memory included) and the Docker stacks
// magnum's agents started in a scratch folder that are still up, on the
// sample's goroutine, so at most once a minute and never on the tick or per
// row; the hold keeps the newest reading with the swap, which its wait, its
// toast and `magnum status` say.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/dockerx"
	"github.com/zhuravel/magnum/internal/textx"
)

// memoryHoldTop is how many processes the hold names by footprint.
const memoryHoldTop = 3

// memoryWhy is a sample's read of what holds the memory: the top processes
// and the Docker stacks of magnum's agents that are up, in the hold's words
// (MemoryHold.Top, Stacks), and the read that failed of each (nil: read,
// or not asked); Docker not running is no failure, and no stack.
type memoryWhy struct {
	top, stacks       []string
	topErr, stacksErr error
}

// memoryWhyDue reports, on the tick, whether the sample that starts at now
// reads what holds the memory (once its level reads warn or critical): the
// hold holds, or this sample starts it (memory_hold_after since the run's
// first sample), and the daemon can read the top processes or the stacks.
func (e *Engine) memoryWhyDue(now time.Time) bool {
	p := e.d.MachineProcs
	if p.Top == nil && p.Stacks == nil {
		return false
	}
	w := &e.mem.hold
	after := e.cfg.Daemon.MemoryHoldAfter.Duration
	return w.on.Load() != nil || (after > 0 && !w.highSince.IsZero() && now.Sub(w.highSince) >= after)
}

// readMemoryWhy reads what holds the memory, off the tick: the top
// processes by footprint (MachineProcs.Top), and the stacks
// (MachineProcs.Stacks) with a container running whose containers all
// started in one scratch folder (MachineProcs.Folder), each with the pane or
// round of the folder when the registry knows it, else the folder: "nobody9
// (1 container in /Volumes/Work/.ms/r/abcdefgh)".
func (e *Engine) readMemoryWhy(ctx context.Context) memoryWhy {
	var w memoryWhy
	p := e.d.MachineProcs
	if p.Top != nil {
		top, err := p.Top(ctx)
		w.topErr = err
		for _, f := range top {
			w.top = append(w.top, strayName(f.Name)+" "+memSizeText(f.Bytes))
		}
	}
	if p.Stacks == nil || p.Folder == nil {
		return w
	}
	stacks, err := p.Stacks(ctx)
	if !errors.Is(err, dockerx.ErrNotRunning) {
		w.stacksErr = err
	}
	owners := strayOwners{e: e, ctx: ctx, now: e.now()}
	for _, st := range stacks {
		folder, ok := p.Folder(st.Dir)
		if st.Running() == 0 || !ok || !st.Within(folder) {
			continue
		}
		up := textx.Count(st.Running(), "container", "containers")
		if who := owners.of(folder).words(); who != "" {
			w.stacks = append(w.stacks, fmt.Sprintf("%s (%s, %s)", strayName(st.Project), up, who))
		} else {
			w.stacks = append(w.stacks, fmt.Sprintf("%s (%s in %s)", strayName(st.Project), up, strayPath(folder)))
		}
	}
	return w
}

// apply sets h's swap from sample s and, from the read (nil: none), its top
// processes and stacks, each only when its read worked: a read that failed
// keeps the last.
func (w *memoryWhy) apply(h *MemoryHold, s MemorySample) {
	if s.Swap != nil {
		h.Swap = s.Swap
	}
	if w == nil {
		return
	}
	if w.topErr == nil {
		h.Top = w.top
	}
	if w.stacksErr == nil {
		h.Stacks = w.stacks
	}
}

// renewMemoryHold renews the hold that is on with a sample at warn or
// critical that read what holds the memory (why; nil: the sample read
// nothing, and the hold stays as it is), and records it.
func (e *Engine) renewMemoryHold(ctx context.Context, s MemorySample, why *memoryWhy) {
	on := e.mem.hold.on.Load()
	if why == nil || on == nil {
		return
	}
	h := *on
	why.apply(&h, s)
	e.mem.hold.on.Store(&h)
	e.recordMemoryHold(ctx, h)
}

// warnMemoryWhy warns, once per kind since the daemon started (the memory
// sample's warned), about a read of what holds the memory that failed; a
// later one is a debug line.
func (e *Engine) warnMemoryWhy(why *memoryWhy) {
	if why == nil {
		return
	}
	for _, f := range []struct {
		key, msg string
		err      error
	}{
		{"hold:top", "memory hold: cannot read the processes by memory; the hold names none", why.topErr},
		{"hold:docker", "memory hold: cannot list the Docker stacks; the hold names none", why.stacksErr},
	} {
		switch {
		case f.err == nil:
		case e.mem.warned[f.key]:
			e.log.Debug(f.msg, "err", f.err)
		default:
			if e.mem.warned == nil {
				e.mem.warned = map[string]bool{}
			}
			e.mem.warned[f.key] = true
			e.log.Warn(f.msg, "err", f.err)
		}
	}
}

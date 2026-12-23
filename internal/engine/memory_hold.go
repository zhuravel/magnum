package engine

// The memory hold (DECISIONS "Lasting memory pressure holds new automatic
// review rounds"): on 2026-12-12 the pressure stayed at warn for 86 minutes
// while nine orphaned test workers held about 40 GB, and nothing held new
// work, because the memory samples only measured. Once the level stays at
// warn or critical for [daemon] memory_hold_after, dispatch starts no new
// automatic review round (a requested round and `magnum review` still run)
// until two samples in a row read normal, and the hold's start sends one
// notice, a toast and the needs-you line of `magnum status`, which names the
// largest process groups by resident memory with the pane or round each came
// from. The swap is no gate: macOS shrinks its swap files, so their use
// stays over 90% at normal pressure.
//
// At warn the hold still lets [daemon] memory_hold_rounds rounds run at a
// time (DECISIONS "At warn the memory hold still runs one automatic round
// at a time"): on 2026-12-16 the pressure sat at warn for more than four
// hours on the operator's own apps, macOS kept the swap near full, and the
// hold held 24 PRs while magnum ran no agent at all, which relieved
// nothing. At critical it holds every automatic round.
//
// The hold also parks idle agents early (DECISIONS "While the memory hold
// holds, idle agents park after memory_hold_park_after"): the idle park
// takes a session that idled park_idle_after (15m), and on a machine short of
// memory that wait is memory held for nothing, so while the hold is on a
// session parks after [daemon] memory_hold_park_after (2m) of idling. The
// guards of the idle park stay, a judge keeps judge_fresh_after except at
// critical, and the hold's record counts what the early park took.
//
// A hold that is on when the daemon stops goes on in the next one (DECISIONS
// "The memory hold goes on across a daemon restart"): on 2026-12-23 a restart
// at warn started 5 automatic rounds at its first tick, before any sample, and
// the hold came back only 10 minutes later (takeOverMemoryHold).

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// KVMemoryHold holds the memory hold while it lasts (MemoryHold, JSON),
// which `magnum status` shows on its memory line and as a needs-you line, and
// which the daemon's start takes over (takeOverMemoryHold); the hold's end
// deletes it.
const KVMemoryHold = "machine.memory_hold"

// EventMemoryHold is recorded when the memory hold starts (warn), goes on in
// a daemon that starts (info) and ends (info).
const EventMemoryHold = "machine.memory_hold"

const (
	// memoryHoldNormals is how many normal samples in a row end the hold.
	memoryHoldNormals = 2
	// memoryHoldLargest is how many process groups its notice names.
	memoryHoldLargest = 5
	// memoryHoldTitle is its toast's title.
	memoryHoldTitle = "magnum: new reviews held for memory"
)

// MemoryHold is a hold of new automatic review rounds on lasting memory
// pressure: when it began (Since), the first sample of the run of warn and
// critical that started it (HighSince), that sample's level and the largest
// process groups by resident memory, each with the pane or round it came
// from when magnum knows it (empty until they were read, or when the process
// table could not be). Swap, Top and Stacks say what holds the memory as
// the newest sample at warn or critical of the hold read it, at most once a
// minute (memory_hold_why.go): the swap; the memoryHoldTop processes with
// the largest footprint, compressed memory included, as top shows it
// ("OrbStack Helper 7.5 GB"); and the Docker Compose stacks with a container
// running that magnum's agents started in a scratch folder ("shop-e2e (3
// containers, example/shop#7 claude-review)"). Each is empty when it could
// not be read. Rounds is [daemon] memory_hold_rounds as the hold began, or as
// the daemon that took it over started: how many review rounds may run at a
// time while the pressure is at warn (0: a hold of every automatic round, as a
// record of an older daemon reads). ParkAfter is [daemon]
// memory_hold_park_after as of the same time ("2m"): how long an agent idles
// before the hold's early park takes it (empty: none, as a record of an older
// daemon reads), and ParkedAgents, ParkedPRs and ParkFailures what that park
// took and failed since the hold began (ParkedPRs counts each PR once, and
// once more when it parks again after a daemon restart).
type MemoryHold struct {
	Since        time.Time   `json:"since"`
	HighSince    time.Time   `json:"high_since"`
	Pressure     string      `json:"pressure"`
	Rounds       int         `json:"rounds,omitempty"`
	ParkAfter    string      `json:"park_after,omitempty"`
	ParkedAgents int         `json:"parked_agents,omitempty"`
	ParkedPRs    int         `json:"parked_prs,omitempty"`
	ParkFailures int         `json:"park_failures,omitempty"`
	Largest      []string    `json:"largest,omitempty"`
	Swap         *MemorySwap `json:"swap,omitempty"`
	Top          []string    `json:"top,omitempty"`
	Stacks       []string    `json:"stacks,omitempty"`
}

// Line is the hold as the memory line says it: "new automatic rounds held
// since 09:17 (warn or critical since 09:07; at warn 1 automatic round
// still runs at a time, at critical none; idle agents park after 2m, a judge
// only at critical; 3 agents of 2 PRs parked so far, 1 park failed)", each
// part after the first without its own words when Rounds or ParkAfter is 0.
func (h MemoryHold) Line(now time.Time) string {
	since := "warn or critical since " + textx.Clock(h.HighSince, now)
	for _, part := range []string{memoryHoldFloor(h.Rounds), h.parkWords()} {
		if part != "" {
			since += "; " + part
		}
	}
	return fmt.Sprintf("new automatic rounds held since %s (%s)", textx.Clock(h.Since, now), since)
}

// parkWords says when the hold's early park takes an idle agent and what it
// took so far: "idle agents park after 2m, a judge only at critical; 3
// agents of 2 PRs parked so far, 1 park failed" ("" without ParkAfter).
func (h MemoryHold) parkWords() string {
	words := h.parkPolicy()
	if words == "" {
		return ""
	}
	if sum := memoryHoldParkedSum(h.ParkedAgents, h.ParkedPRs, h.ParkFailures); sum != "" {
		words += "; " + sum + " so far"
	}
	return words
}

// parkPolicy is "idle agents park after 2m, a judge only at critical" ("" for
// a hold without the early park).
func (h MemoryHold) parkPolicy() string {
	if h.ParkAfter == "" {
		return ""
	}
	return fmt.Sprintf("idle agents park after %s, a judge only at critical", h.ParkAfter)
}

// memoryHoldParkedSum is what the early park took and failed: "3 agents of 2
// PRs parked, 1 park failed" ("" for none of either).
func memoryHoldParkedSum(agents, prs, failures int) string {
	var parts []string
	if agents > 0 {
		parts = append(parts, fmt.Sprintf("%s of %s parked", textx.Count(agents, "agent", "agents"), textx.Count(prs, "PR", "PRs")))
	}
	if failures > 0 {
		parts = append(parts, textx.Count(failures, "park", "parks")+" failed")
	}
	return strings.Join(parts, ", ")
}

// memoryHoldFloor says what still runs while a hold with rounds holds: "at
// warn 1 automatic round still runs at a time, at critical none" ("" for
// 0).
func memoryHoldFloor(rounds int) string {
	if rounds <= 0 {
		return ""
	}
	verb := "runs"
	if rounds > 1 {
		verb = "run"
	}
	return fmt.Sprintf("at warn %s still %s at a time, at critical none", textx.Count(rounds, "automatic round", "automatic rounds"), verb)
}

// LargestText is its largest process groups as one line: "largest: vitest
// ×9 40.5 GB (pgid 812, example/shop#7 claude-review), ...", "" when none
// were read.
func (h MemoryHold) LargestText() string {
	if len(h.Largest) == 0 {
		return ""
	}
	return "largest: " + strings.Join(h.Largest, ", ")
}

// Why is the swap and the processes that hold the most memory, as the
// wait, the toast and the needs-you line say them: "swap 16.9 of 17.4 GB
// used; top: OrbStack Helper 7.5 GB, hook-server 5.1 GB, WindowServer 3.8 GB"
// ("" when neither was read).
func (h MemoryHold) Why() string {
	var parts []string
	if h.Swap != nil {
		parts = append(parts, MemorySample{Swap: h.Swap}.SwapText())
	}
	if len(h.Top) > 0 {
		parts = append(parts, "top: "+strings.Join(h.Top, ", "))
	}
	return strings.Join(parts, "; ")
}

// StacksText names the Docker stacks magnum's agents started that are still
// up: "2 Docker stacks magnum's agents started are still up: shop-e2e (3
// containers, example/shop#7 claude-review), ..." ("" for none).
func (h MemoryHold) StacksText() string {
	if len(h.Stacks) == 0 {
		return ""
	}
	return h.stacksUp() + ": " + strings.Join(h.Stacks, ", ")
}

// stacksUp counts the stacks: "1 Docker stack magnum's agents started is
// still up".
func (h MemoryHold) stacksUp() string {
	if len(h.Stacks) == 1 {
		return "1 Docker stack magnum's agents started is still up"
	}
	return fmt.Sprintf("%d Docker stacks magnum's agents started are still up", len(h.Stacks))
}

// memoryHoldWatch is the hold's state (memoryWatch.hold): the tick's alone,
// but on, which waitFor reads off the tick too (a re-review that follows a
// round).
type memoryHoldWatch struct {
	// highSince is the first sample of the current run of warn and
	// critical (zero: none), a taken over hold's HighSince at the daemon's
	// start, which two normal samples in a row end;
	// normals counts the normal samples in a row.
	highSince time.Time
	normals   int
	// takenOver is this daemon's start while the hold that is on is one it
	// took over (takeOverMemoryHold); zero for a hold of its own and for
	// none.
	takenOver time.Time
	// on is the hold while it lasts.
	on atomic.Pointer[MemoryHold]
	// critical says the level that counts is critical (memoryWatch.level,
	// which the tick alone reads): the heavy worker's park plans read it.
	critical atomic.Bool
	// recMu orders the writes and the delete of the hold's record, the end's
	// Swap of on with its delete included, and guards parked, what
	// the early park took since the hold began: the park jobs add to it on
	// the heavy worker.
	recMu  sync.Mutex
	parked memoryHoldParked
	// names is the read of the largest process groups for the notice of
	// the hold that began at its since; nil when none is in flight.
	names chan memoryHoldNames
}

// memoryHoldParked is what the hold's early park took and failed; earlierPRs
// counts the PRs it parked before a daemon restart, whose ids the hold's
// record does not name.
type memoryHoldParked struct {
	agents, failures, earlierPRs int
	prs                          map[int64]bool
}

// prCount is how many PRs the early park took agents of.
func (p memoryHoldParked) prCount() int { return p.earlierPRs + len(p.prs) }

// memoryHoldNames are the largest process groups read for the notice of the
// hold that began at since; stopped says the daemon's stop cut the read.
type memoryHoldNames struct {
	since   time.Time
	largest []string
	stopped bool
}

// memoryHolds reports, on the tick, whether the memory hold holds pr's
// next round: a hold is on, the round is automatic, neither forced (`magnum
// review`) nor requested (pendingRequest), and the hold lets no more
// automatic rounds start (memoryHoldFull).
func (e *Engine) memoryHolds(ctx context.Context, pr store.PR) bool {
	h := e.mem.hold.on.Load()
	if h == nil || pr.Forced {
		return false
	}
	if _, requested := e.pendingRequest(ctx, pr); requested {
		return false
	}
	return e.memoryHoldFull(*h)
}

// memoryHoldFull reports, on the tick, whether hold h lets no automatic
// round start now: the level that counts (memoryWatch.level, which a
// single sample does not move) is not warn, or h.Rounds review rounds run
// already, counted as max_concurrent_reviews counts them, so a round this
// dispatch started counts and one pass starts no more than the hold lets.
func (e *Engine) memoryHoldFull(h MemoryHold) bool {
	return e.mem.level != MemoryWarn || e.reviewRounds()+e.plannedRounds() >= h.Rounds
}

// memoryWait is the Wait of a round the memory hold holds.
func (e *Engine) memoryWait() (Wait, bool) {
	h := e.mem.hold.on.Load()
	if h == nil {
		return Wait{}, false
	}
	parts := []string{"warn or critical since " + textx.Clock(h.HighSince, e.now())}
	if why := h.Why(); why != "" {
		parts = append(parts, why)
	}
	if len(h.Stacks) > 0 {
		parts = append(parts, h.stacksUp()+" (`magnum status` names them)")
	}
	if f := memoryHoldFloor(h.Rounds); f != "" {
		parts = append(parts, f)
	}
	parts = append(parts, fmt.Sprintf("new automatic rounds resume after %d normal samples in a row", memoryHoldNormals))
	return Wait{Reason: WaitMemory, Detail: "the memory pressure to ease (" + strings.Join(parts, "; ") + ")"}, true
}

// memoryParkAfter is how long a session idles before the idle park takes it
// while the memory hold is on (ok false: the hold is not on, or
// memory_hold_park_after is 0, and the park keeps its own thresholds): [daemon]
// memory_hold_park_after, for a judge only at critical. It runs on the heavy
// worker as well as on the tick.
func (e *Engine) memoryParkAfter(judge bool) (after time.Duration, ok bool) {
	w := &e.mem.hold
	after = e.cfg.Daemon.MemoryHoldParkAfter.Duration
	if after <= 0 || w.on.Load() == nil || (judge && !w.critical.Load()) {
		return 0, false
	}
	return after, true
}

// memoryParking reports whether the hold's early park is on: a PR that waits
// for the hold's end has no round to keep its agents warm for (waitsLong).
func (e *Engine) memoryParking() bool {
	_, ok := e.memoryParkAfter(false)
	return ok
}

// noteMemoryParked adds what a park job took of PR prID under the hold (n
// agents; failed: the park failed, with or beside the agents it took) to the
// hold's count and records it, while the hold is on.
func (e *Engine) noteMemoryParked(ctx context.Context, prID int64, n int, failed bool) {
	w := &e.mem.hold
	w.recMu.Lock()
	defer w.recMu.Unlock()
	if n > 0 {
		if w.parked.prs == nil {
			w.parked.prs = map[int64]bool{}
		}
		w.parked.agents += n
		w.parked.prs[prID] = true
	}
	if failed {
		w.parked.failures++
	}
	if h := w.on.Load(); h != nil {
		e.writeMemoryHold(ctx, *h)
	}
}

// takeOverMemoryHold puts on, at the daemon's start, the hold that was on when
// the last daemon stopped (KVMemoryHold), with its times, what held the memory
// and what its early park took, under this daemon's config (memoryHoldPolicy).
// So the first tick holds what that daemon held; until the first sample reads
// a level it lets no automatic round start (memoryHoldFull). It ends as any
// hold ends (noteMemoryHold), at once with memory_hold_after 0, and also when
// this daemon cannot read the level (endUnreadMemoryHold). It sends no notice:
// the one of a daemon that stopped between the hold's start and its notice
// (takeMemoryHoldNames) is lost, since the record does not say whether it went
// out. A record that does not parse, or has no Since, is deleted; a failed
// read of the registry leaves it. A daemon that takes no samples (checkMemory)
// takes no hold over.
func (e *Engine) takeOverMemoryHold(ctx context.Context) {
	if e.d.DryRun || e.d.MemoryRunner == nil {
		return
	}
	raw, ok, err := e.st.GetKV(ctx, KVMemoryHold) // not readKVJSON, whose error does not tell a failed read from a bad record
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the memory hold of the daemon that stopped; it does not go on")
		return
	}
	if !ok {
		return
	}
	var h MemoryHold
	if err := json.Unmarshal([]byte(raw), &h); err != nil || h.Since.IsZero() {
		e.log.Warn("the memory hold of the daemon that stopped has no readable record; dropping it", "err", err)
		e.delKV(ctx, KVMemoryHold)
		return
	}
	e.memoryHoldPolicy(&h)
	w := &e.mem.hold
	now := e.now()
	w.highSince, w.takenOver = h.HighSince, now
	w.recMu.Lock()
	w.parked = memoryHoldParked{agents: h.ParkedAgents, failures: h.ParkFailures, earlierPRs: h.ParkedPRs}
	w.recMu.Unlock()
	w.on.Store(&h)
	if e.cfg.Daemon.MemoryHoldAfter.Duration <= 0 {
		e.endMemoryHold(ctx, unreadMemory(now), "[daemon] memory_hold_after is 0")
		return
	}
	e.recordMemoryHold(ctx, h)
	e.event(ctx, "info", "", EventMemoryHold, "the memory hold of the daemon that stopped goes on: "+h.Line(now),
		map[string]any{"pressure": h.Pressure, "since": h.Since, "high_since": h.HighSince})
}

// unreadMemory is a sample at now that read nothing.
func unreadMemory(now time.Time) MemorySample {
	return MemorySample{Pressure: PressureName(MemoryUnknown), SampledAt: now}
}

// memoryHoldPolicy sets what h lets run and when it parks to [daemon]
// memory_hold_rounds and memory_hold_park_after.
func (e *Engine) memoryHoldPolicy(h *MemoryHold) {
	h.Rounds, h.ParkAfter = e.cfg.Daemon.MemoryHoldRounds, ""
	if after := e.cfg.Daemon.MemoryHoldParkAfter.Duration; after > 0 {
		h.ParkAfter = humanDuration(after)
	}
}

// endUnreadMemoryHold ends, on the tick, a hold taken over at the start that
// no sample of this daemon could end: the probing stopped (memoryWatch.off),
// or no sample read a level within memory_hold_after of the start. Without it
// a machine whose level cannot be read holds its automatic rounds restart
// after restart. It waits for the sample in flight, and the run of warn and
// critical ends with the hold, since nobody read that it went on. A hold that
// began in this daemon stays.
func (e *Engine) endUnreadMemoryHold(ctx context.Context) {
	w := &e.mem.hold
	if w.takenOver.IsZero() || e.mem.inflight || e.mem.started.IsZero() {
		return
	}
	now, after := e.now(), e.cfg.Daemon.MemoryHoldAfter.Duration
	why := ""
	switch {
	case e.mem.off:
		why = "this daemon cannot read the memory pressure and samples it no more until it restarts"
	case e.mem.level == MemoryUnknown && now.Sub(w.takenOver) >= after:
		why = fmt.Sprintf("no memory pressure level read for %s since the daemon started", humanDuration(after))
	default:
		return
	}
	w.highSince, w.normals = time.Time{}, 0
	e.endMemoryHold(ctx, unreadMemory(now), why)
}

// noteMemoryHold follows the level of a recorded sample: a sample at warn or
// critical starts or extends the run, and memory_hold_after into it the hold
// starts (startMemoryHold); while the hold lasts, such a sample's read of
// what holds the memory (why, nil when not read) renews the hold's
// (renewMemoryHold); two normal samples in a row end the run and the hold.
// An unknown sample changes nothing here (endUnreadMemoryHold ends a hold
// taken over that only such samples follow), and with memory_hold_after 0 no
// hold starts and one that is on ends.
func (e *Engine) noteMemoryHold(ctx context.Context, s MemorySample, why *memoryWhy) {
	w := &e.mem.hold
	after := e.cfg.Daemon.MemoryHoldAfter.Duration
	switch s.Level {
	case MemoryUnknown:
		return
	case MemoryNormal:
		if w.normals++; w.normals >= memoryHoldNormals {
			w.highSince = time.Time{}
			e.endMemoryHold(ctx, s, fmt.Sprintf("%d normal samples in a row", memoryHoldNormals))
		}
		return
	}
	w.normals = 0
	if w.highSince.IsZero() {
		w.highSince = s.SampledAt
	}
	switch {
	case after <= 0:
		e.endMemoryHold(ctx, s, "[daemon] memory_hold_after is 0")
	case w.on.Load() == nil && s.SampledAt.Sub(w.highSince) >= after:
		e.startMemoryHold(ctx, s, why)
	case w.on.Load() != nil:
		e.renewMemoryHold(ctx, s, why) // memory_hold_why.go
	}
}

// startMemoryHold starts the hold at sample s, with what holds the memory as
// the sample read it (why: memoryWhy.apply): it records it (KVMemoryHold,
// EventMemoryHold) and reads the largest process groups for its notice on a
// goroutine of its own (memWG; takeMemoryHoldNames sends the notice), or
// sends the notice at once without a process table.
func (e *Engine) startMemoryHold(ctx context.Context, s MemorySample, why *memoryWhy) {
	w := &e.mem.hold
	h := &MemoryHold{Since: s.SampledAt, HighSince: w.highSince, Pressure: s.Pressure}
	e.memoryHoldPolicy(h)
	why.apply(h, s)
	w.recMu.Lock()
	w.parked = memoryHoldParked{} // the early park's count starts again
	w.recMu.Unlock()
	w.on.Store(h)
	e.recordMemoryHold(ctx, *h)
	policy := ""
	for _, part := range []string{memoryHoldFloor(h.Rounds), h.parkPolicy()} {
		if part != "" {
			policy += part + "; "
		}
	}
	e.event(ctx, "warn", "", EventMemoryHold, fmt.Sprintf("new automatic review rounds held: the memory pressure has been warn or critical since %s (%s now); "+
		"%srequested rounds and `magnum review` still run, and %d normal samples in a row resume them", textx.Clock(h.HighSince, s.SampledAt), s.Pressure, policy, memoryHoldNormals),
		map[string]any{"pressure": s.Pressure, "high_since": h.HighSince, "after": e.cfg.Daemon.MemoryHoldAfter.String(), "rounds": h.Rounds, "park_after": h.ParkAfter})
	if e.d.MachineProcs.Table == nil {
		e.noticeMemoryHold(*h)
		return
	}
	names := make(chan memoryHoldNames, 1) // its one send never blocks, even when a later hold replaced it
	w.names = names
	since := h.Since
	e.memWG.Go(func() {
		read := memoryHoldNames{since: since, stopped: true}
		defer func() { names <- read }()
		e.safely(ctx, "memory hold's largest processes", "", func() {
			largest := e.largestGroups(ctx)
			read = memoryHoldNames{since: since, largest: largest, stopped: ctx.Err() != nil}
		}, nil)
	})
}

// takeMemoryHoldNames takes the largest process groups read for the hold's
// notice, once the read finished: it records them with the hold and sends
// the notice. A read the stop cut, or of a hold that ended meanwhile, sends
// nothing.
func (e *Engine) takeMemoryHoldNames(ctx context.Context) {
	w := &e.mem.hold
	if w.names == nil {
		return
	}
	var r memoryHoldNames
	select {
	case r = <-w.names:
		w.names = nil
	default:
		return
	}
	h := w.on.Load()
	if r.stopped || h == nil || !h.Since.Equal(r.since) {
		return
	}
	held := *h
	held.Largest = r.largest
	w.on.Store(&held)
	e.recordMemoryHold(ctx, held)
	e.noticeMemoryHold(held)
}

// endMemoryHold ends the hold that is on, if one is, at sample s, for why.
func (e *Engine) endMemoryHold(ctx context.Context, s MemorySample, why string) {
	w := &e.mem.hold
	// One step under recMu: a park job that counts what it took
	// (noteMemoryParked) reads on and writes the record under it too, and
	// would otherwise write the record back after the delete, for the next
	// daemon to take over. memoryParkedSum below takes recMu itself.
	w.recMu.Lock()
	h := w.on.Swap(nil)
	if h != nil {
		e.delKV(ctx, KVMemoryHold)
	}
	w.recMu.Unlock()
	if h == nil {
		return
	}
	w.names, w.takenOver = nil, time.Time{}
	msg := fmt.Sprintf("new automatic review rounds resume: %s (held since %s)", why, textx.Clock(h.Since, s.SampledAt))
	if sum := e.memoryParkedSum(); sum != "" {
		msg += "; its early park: " + sum
	}
	e.event(ctx, "info", "", EventMemoryHold, msg, map[string]any{"pressure": s.Pressure, "since": h.Since})
}

// memoryParkedSum is what the hold's early park took and failed since the
// hold began, as the hold's end says it ("3 agents of 2 PRs parked, 1 park
// failed"; "" for none).
func (e *Engine) memoryParkedSum() string {
	w := &e.mem.hold
	w.recMu.Lock()
	defer w.recMu.Unlock()
	return memoryHoldParkedSum(w.parked.agents, w.parked.prCount(), w.parked.failures)
}

// recordMemoryHold writes h to KVMemoryHold, with what the early park took
// so far.
func (e *Engine) recordMemoryHold(ctx context.Context, h MemoryHold) {
	w := &e.mem.hold
	w.recMu.Lock()
	defer w.recMu.Unlock()
	e.writeMemoryHold(ctx, h)
}

// writeMemoryHold is recordMemoryHold under recMu.
func (e *Engine) writeMemoryHold(ctx context.Context, h MemoryHold) {
	p := e.mem.hold.parked
	h.ParkedAgents, h.ParkedPRs, h.ParkFailures = p.agents, p.prCount(), p.failures
	if err := writeKVJSON(ctx, e, KVMemoryHold, "memory hold", h); err != nil {
		e.warnUnlessStopped(ctx, err, "record the memory hold")
	}
}

// noticeMemoryHold is the hold's one toast (keyed by its start): what it
// holds, what still runs (at warn its Rounds), when it ends, the swap and
// the top processes, the projects of the Docker stacks magnum's agents left
// up, then the largest process groups, which a toast's length may cut (the
// hold's record keeps them whole, and `magnum status` says them).
func (e *Engine) noticeMemoryHold(h MemoryHold) {
	wait := fmt.Sprintf("new automatic reviews wait for %d normal samples in a row", memoryHoldNormals)
	if h.Rounds > 0 { // the floor's words kept short: the largest groups come after them
		wait = fmt.Sprintf("new automatic reviews run %d at a time at warn, none at critical, until %d normal samples in a row", h.Rounds, memoryHoldNormals)
	}
	body := fmt.Sprintf("Pressure warn or critical for %s (since %s): %s; requested ones and `magnum review` run.",
		humanDuration(e.cfg.Daemon.MemoryHoldAfter.Duration), textx.Clock(h.HighSince, h.Since), wait)
	if h.ParkAfter != "" { // short: the swap and the stacks come after it, and the toast's length cuts the end
		body += " Idle agents park after " + h.ParkAfter + "."
	}
	if why := h.Why(); why != "" {
		body += " Memory now: " + why + "."
	}
	if len(h.Stacks) > 0 {
		projects := make([]string, len(h.Stacks))
		for i, s := range h.Stacks {
			projects[i], _, _ = strings.Cut(s, " (")
		}
		body += " " + h.stacksUp() + ": " + strings.Join(projects, ", ") + "."
	}
	if l := h.LargestText(); l != "" {
		body += " L" + l[1:] + "."
	}
	e.urgent(fmt.Sprintf("memory:hold:%d", h.Since.Unix()), memoryHoldTitle, body, memoryToastWindow)
}

// procGroup is a process group of the table, its resident memory summed.
type procGroup struct {
	pgid    int
	rss     int64
	members []execx.Process
}

// largestGroups names the memoryHoldLargest process groups that hold the
// most resident memory, the largest first, each with its names, its size and
// the pane or round it came from when magnum knows it: a member under a live
// session's pane shell, else a member's working directory in a scratch
// folder a session names: "vitest ×9 40.5 GB (pgid 812, example/shop#7
// claude-review)". A table it cannot read names none; a
// shell or a working directory it cannot read leaves its group unnamed.
func (e *Engine) largestGroups(ctx context.Context) []string {
	p := e.d.MachineProcs
	table, err := p.Table(ctx)
	if err != nil {
		e.log.Info("memory hold: cannot read the process table; its notice names no process", "err", err)
		return nil
	}
	byGroup := map[int]*procGroup{}
	for _, m := range table {
		if m.Zombie || m.PGID <= 0 {
			continue
		}
		g := byGroup[m.PGID]
		if g == nil {
			g = &procGroup{pgid: m.PGID}
			byGroup[m.PGID] = g
		}
		g.rss += m.RSS
		g.members = append(g.members, m)
	}
	groups := slices.SortedFunc(maps.Values(byGroup), func(a, b *procGroup) int { return cmp.Or(cmp.Compare(b.rss, a.rss), cmp.Compare(a.pgid, b.pgid)) })
	groups = groups[:min(memoryHoldLargest, len(groups))]
	owners := strayOwners{e: e, ctx: ctx, now: e.now()}
	from := e.groupsFrom(ctx, table, groups, &owners)
	out := make([]string, 0, len(groups))
	for _, g := range groups {
		where := fmt.Sprintf("pgid %d", g.pgid)
		if f := from[g.pgid]; f != "" {
			where += ", " + f
		}
		out = append(out, fmt.Sprintf("%s %s (%s)", strings.Join(strayNameList(g.members, 2), ", "), memSizeText(g.rss), where))
	}
	return out
}

// groupsFrom maps each of groups to the pane or round it came from, by pgid
// ("example/shop#7 claude-review"): the live session under whose pane shell
// a member runs (groupsUnderPanes), else the owner of the scratch folder a
// member's working directory is in (groupsInScratch).
func (e *Engine) groupsFrom(ctx context.Context, table []execx.Process, groups []*procGroup, owners *strayOwners) map[int]string {
	from := map[int]string{}
	groupsUnderPanes(table, groups, owners, from)
	e.groupsInScratch(ctx, groups, owners, from)
	return from
}

// groupsUnderPanes maps to its session each group of which a member runs
// under a live session's pane shell (strayOwners.panes).
func groupsUnderPanes(table []execx.Process, groups []*procGroup, owners *strayOwners, from map[int]string) {
	for shell, s := range owners.panes() {
		under := execx.Descendants(table, shell)
		for _, g := range groups {
			if from[g.pgid] == "" && slices.ContainsFunc(g.members, func(m execx.Process) bool { return slices.ContainsFunc(under, m.Same) }) {
				from[g.pgid] = strayOwner{subject: owners.subject(s.PRID), role: s.Role}.words()
			}
		}
	}
}

// groupsInScratch maps to the owner of its scratch folder each group still
// unmapped of which a member's working directory is in one, as
// MachineProcs.Cwds reads those groups' members (lsof within
// strayCwdTimeout on macOS, /proc's links on Linux).
func (e *Engine) groupsInScratch(ctx context.Context, groups []*procGroup, owners *strayOwners, from map[int]string) {
	p := e.d.MachineProcs
	if p.Cwds == nil || p.Folder == nil {
		return
	}
	var pids []int
	for _, g := range groups {
		if from[g.pgid] == "" {
			for _, m := range g.members {
				pids = append(pids, m.PID)
			}
		}
	}
	if len(pids) == 0 {
		return
	}
	cwds, err := p.Cwds(ctx, pids)
	if err != nil {
		e.log.Info("memory hold: cannot read the working directories of the largest process groups", "err", err)
		return
	}
	for _, g := range groups {
		for _, m := range g.members {
			if from[g.pgid] != "" {
				break
			}
			if folder, ok := p.Folder(cwds[m.PID]); ok {
				from[g.pgid] = owners.of(folder).words()
			}
		}
	}
}

// Package stall makes a daemon's loop that stopped ticking loud and named.
// Each daemon beats a Heartbeat as its loop ticks, and a Watchdog on a
// goroutine of its own reads it: no tick for After(interval) is a stall,
// said once (a toast and a WARN), and the next tick ends it (a line that
// says how long it lasted). daemon-restart and `factory install` wait
// FirstTickWait for the new daemon's first tick, and `magnum status` reads
// the daemons' last ticks by the same threshold.
//
// The cause it names is macOS's: a program that has not been allowed
// "Removable Volumes" access blocks in every open() on such a volume until
// you answer the prompt. A rebuilt bin/magnum signed ad hoc, or with an
// identity that is not valid for code signing, is a new program to macOS,
// asked again (`make build` signs it with a keychain identity, which keeps
// the grant while the identity is valid). Detector names the volumes other than the boot
// volume that configured paths are on, from the kernel's mount table and
// the boot volume's own links, never opening or looking at anything on
// those volumes. It imports only the standard library and textx.
package stall

import (
	"cmp"
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhuravel/magnum/internal/textx"
)

// MinAfter is the shortest stall: a loop that has not ticked for this long
// (and for three of its intervals) is stalled.
const MinAfter = 5 * time.Minute

// LookEvery is how often a Watchdog looks at the heartbeat.
const LookEvery = 30 * time.Second

// FirstTickWait is how long daemon-restart and `factory install` wait for
// the new daemon's first tick.
const FirstTickWait = 90 * time.Second

// After is the stall threshold of a loop that ticks every interval: three
// ticks, and never under MinAfter.
func After(interval time.Duration) time.Duration { return max(MinAfter, 3*interval) }

// Heartbeat is when a loop last ticked, safe for concurrent use: the loop
// beats it, the watchdog reads it, and neither waits for the other. A beat
// is any sign of life (a tick's start or end); End also records that a
// tick ended, which alone ends a stall.
type Heartbeat struct{ at, ended atomic.Pointer[time.Time] }

// Beat records a tick at t.
func (h *Heartbeat) Beat(t time.Time) { h.at.Store(&t) }

// End records a tick's end at t, which is a beat too.
func (h *Heartbeat) End(t time.Time) {
	h.ended.Store(&t)
	h.Beat(t)
}

// Ended is the last tick's end (zero for none).
func (h *Heartbeat) Ended() time.Time {
	if t := h.ended.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

// Last is the last tick (zero for none).
func (h *Heartbeat) Last() time.Time {
	if t := h.at.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

// Watch is w looking at h: its Last is h's last beat and its Ended h's
// last tick's end, so only a tick's end ends a stall. A daemon builds its
// watchdog with it.
func (h *Heartbeat) Watch(w Watchdog) *Watchdog {
	w.Last, w.Ended = h.Last, h.Ended
	return &w
}

// Seams are a daemon's watchdog seams. Now is its clock and its
// heartbeat's (nil: time.Now, whose monotonic reading a sleep of the Mac
// stops, so a sleep is never a stall); Wait its wait between two looks
// (nil: a timer); Volumes the volumes other than the boot volume the
// daemon's slots or copies are on, read when a stall is said (nil: none
// named).
type Seams struct {
	Now     func() time.Time
	Wait    func(ctx context.Context, d time.Duration) error
	Volumes func() []string
	// NameWithin bounds the lookup of Volumes (0: NameWithin).
	NameWithin time.Duration
}

// Clock is the time on Now, else time.Now.
func (s Seams) Clock() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// NameWithin is how long a stall's words wait for the volumes they name:
// the lookup reads the mount table and lstats folders of the boot volume,
// and a folder macOS guards could hold even that, so past it the stall is
// said without them.
const NameWithin = 2 * time.Second

// Named are the volumes Volumes names (none without it), looked up within
// NameWithin (or the seam's own bound): none when the lookup takes longer,
// which then ends on its own goroutine.
func (s Seams) Named() []string {
	if s.Volumes == nil {
		return nil
	}
	got := make(chan []string, 1)
	go func() { got <- s.Volumes() }()
	bound := time.NewTimer(cmp.Or(s.NameWithin, NameWithin))
	defer bound.Stop()
	select {
	case v := <-got:
		return v
	case <-bound.C:
		return nil
	}
}

// Watchdog looks at a loop's heartbeat every LookEvery, on its own
// goroutine (Run): a loop whose last beat is After old or older is stalled,
// and Stalled is called once with its age; the next beat (with Ended, the
// next tick's end: a tick that begins may block again) ends the stall, and
// Recovered is called once with the time from the last beat before it to
// the one that ended it. A loop that never beat is not looked at. Now
// and the beats must be read off one clock: time.Now's monotonic reading in
// a daemon, so a sleep of the Mac (which stops it) is never a stall.
type Watchdog struct {
	Last      func() time.Time
	After     time.Duration
	Now       func() time.Time
	Stalled   func(age time.Duration)
	Recovered func(stalled time.Duration)
	// Ended is the last tick's end, which alone ends a stall (nil: any
	// beat does).
	Ended func() time.Time
	// Wait waits d between two looks, and returns ctx's error once it
	// ends; nil: a timer.
	Wait func(ctx context.Context, d time.Duration) error

	stalled bool
	since   time.Time // the last beat before the stall
}

// Run looks at the heartbeat every LookEvery until ctx ends.
func (w *Watchdog) Run(ctx context.Context) {
	for {
		if err := w.wait(ctx, LookEvery); err != nil {
			return
		}
		w.Look()
	}
}

// Look is one look at the heartbeat, at Now.
func (w *Watchdog) Look() {
	last := w.Last()
	if w.stalled {
		end := last
		if w.Ended != nil {
			end = w.Ended()
		}
		if end.After(w.since) {
			w.stalled = false
			w.Recovered(end.Sub(w.since))
		}
		return
	}
	if last.IsZero() {
		return
	}
	if age := w.Now().Sub(last); age >= w.After {
		w.stalled, w.since = true, last
		w.Stalled(age)
	}
}

func (w *Watchdog) wait(ctx context.Context, d time.Duration) error {
	if w.Wait != nil {
		return w.Wait(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Stalled says that the daemon name ("review", "factory") has not ticked
// for age, and, when vols names volumes, why it may be: "the review daemon
// has not ticked in 2 hours 6 minutes; macOS may be waiting for you to
// allow magnum access to /Volumes/Work: …".
func Stalled(name string, age time.Duration, vols []string) string {
	s := "the " + name + " daemon has not ticked in " + textx.DurationWords(age)
	if w := Waiting(vols); w != "" {
		s += "; " + w
	}
	return s
}

// Waiting is the cause of a stall of a daemon whose slots or copies are on
// vols ("" for none): "macOS may be waiting for you to allow magnum access
// to /Volumes/Work: look for a prompt, or System Settings > Privacy &
// Security > Files and Folders".
func Waiting(vols []string) string {
	if len(vols) == 0 {
		return ""
	}
	return "macOS may be waiting for you to allow magnum access to " + list(vols) +
		": look for a prompt, or System Settings > Privacy & Security > Files and Folders"
}

// Rebuild is doctor's warning for a binary whose signature keeps no grant
// across rebuilds (ad hoc, or an identity that is not valid for code
// signing) while slots or copies are on vols: "each rebuild makes macOS ask
// again for access to /Volumes/Work; the daemons block until you allow it".
func Rebuild(vols []string) string {
	return "each rebuild makes macOS ask again for access to " + list(vols) + "; the daemons block until you allow it"
}

// Grant is the fix for a program macOS holds from reading a volume other
// than the boot volume: "allow Rex Server under System Settings > Privacy &
// Security > Files and Folders > Removable Volumes".
func Grant(program string) string {
	return "allow " + program + " under System Settings > Privacy & Security > Files and Folders > Removable Volumes"
}

// list joins vols as a sentence does: "a", "a and b", "a, b and c".
func list(vols []string) string {
	if len(vols) < 2 {
		return strings.Join(vols, "")
	}
	return strings.Join(vols[:len(vols)-1], ", ") + " and " + vols[len(vols)-1]
}

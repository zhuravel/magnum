package factory

// The watchdog of the factory daemon's loop (internal/stall), as the review
// daemon's (engine/stall.go): RunLocked beats the loop's heartbeat at its
// start and Tick at its start and its end, and a goroutine of its own looks
// at it. A loop that has not ticked for stall.After of [factory] poll (5
// minutes at least) is stalled: one urgent toast and a WARN say so, with
// the cause macOS gives such a stall when the copies are on a volume it has
// not let this build into, and the tick that ends it logs how long it
// lasted. The watchdog reads the heartbeat alone (no lock the loop holds, no
// registry), and its toast goes to herdr's socket or osascript with no
// folder of its own and no dedupe key in a store, so nothing it does opens a
// file on that volume or waits for the loop. Each tick also writes
// tick.json as it begins: the CLI's read of the loop (status, install).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/stall"
)

// TickRecord is tick.json (paths.Layout.FactoryTick): the pid of the
// factory daemon that wrote it, when its last tick began and, once that
// tick ended, when (zero while it runs: a tick may block inside its
// stages, so `factory install` waits for the new daemon's first tick to
// end).
type TickRecord struct {
	PID   int       `json:"pid"`
	At    time.Time `json:"at"`
	Ended time.Time `json:"ended,omitzero"`
}

// ReadTick reads the factory daemon's last tick in layout l; ok is false
// when no daemon of this build has ticked there.
func ReadTick(l paths.Layout) (TickRecord, bool, error) {
	var r TickRecord
	b, err := os.ReadFile(l.FactoryTick())
	if errors.Is(err, fs.ErrNotExist) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return TickRecord{}, false, fmt.Errorf("%s: %w", filepath.Base(l.FactoryTick()), err)
	}
	return r, true, nil
}

// saveTick writes tick.json for the tick that began at at and, once it
// ended, ended at ended (zero while it runs); a write that fails is logged
// once, until one works again.
func (e *Engine) saveTick(at, ended time.Time) {
	rec := TickRecord{PID: os.Getpid(), At: at.Round(0).UTC()}
	if !ended.IsZero() {
		rec.Ended = ended.Round(0).UTC()
	}
	b, _ := json.Marshal(rec)
	path := e.d.Layout.FactoryTick()
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = fsx.WriteFileAtomic(path, append(b, '\n'), 0o600)
	}
	switch {
	case err != nil && !e.tickUnsaved:
		e.tickUnsaved = true
		e.log.Warn("save the last tick for the CLI", "err", err)
	case err == nil:
		e.tickUnsaved = false
	}
}

// beat records that the loop is alive now.
func (e *Engine) beat() { e.loopBeat.Beat(e.d.Stall.Clock()) }

// endTick records that the tick that began at at ended: tick.json's end,
// which `factory install` waits for (a tick that began may block inside its
// stages), and the heartbeat's end, which alone ends a stall.
func (e *Engine) endTick(at time.Time) {
	e.saveTick(at, e.now())
	e.loopBeat.End(e.d.Stall.Clock())
	e.spoolBeat() // alerts_spool.go
}

// goStallWatch starts the watchdog on a goroutine of its own and returns
// its stop, which ends it and waits for it.
func (e *Engine) goStallWatch(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	w := e.loopBeat.Watch(stall.Watchdog{
		After:     stall.After(e.poll()),
		Now:       e.d.Stall.Clock,
		Wait:      e.d.Stall.Wait,
		Stalled:   func(age time.Duration) { e.loopStalled(ctx, age) },
		Recovered: e.loopRecovered,
	})
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				e.log.Error("panic recovered in the loop watchdog; it looks no more", "panic", fmt.Sprint(r))
			}
		}()
		w.Run(ctx)
	})
	return func() { cancel(); wg.Wait() }
}

// loopStalled says a stall of age: a WARN and one urgent toast (none
// without a notifier), with the volumes the copies are on.
func (e *Engine) loopStalled(ctx context.Context, age time.Duration) {
	vols := e.d.Stall.Named()
	msg := stall.Stalled("factory", age, vols)
	e.log.Warn(msg, "age", age.Round(time.Second), "volumes", vols)
	e.spool(alertspool.Record{Kind: alertspool.DaemonStalled}) // alerts_spool.go
	if e.d.Notifier == nil {
		return
	}
	if _, err := e.d.Notifier.ToastMustAct(ctx, "", "magnum: factory daemon stalled", msg,
		"the factory daemon runs but does no work", 0, func(try int, r notify.PhoneResult, _ bool) {
			e.log.Info("the stall's phone alert", "try", try, "result", string(r))
		}); err != nil && ctx.Err() == nil {
		e.log.Warn("the stall's toast failed", "err", err)
	}
}

// loopRecovered logs the end of a stall that lasted gap.
func (e *Engine) loopRecovered(gap time.Duration) {
	e.log.Info("the factory daemon's loop was stalled for "+gap.Round(time.Second).String()+" and has recovered", "stalled", gap.Round(time.Second))
	e.spool(alertspool.Record{Kind: alertspool.DaemonRecovered})
}

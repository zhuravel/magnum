package engine

// The watchdog of the daemon's loop (internal/stall): Run beats the loop's
// heartbeat at its start and Tick at its start and its end, and a goroutine
// of its own looks at it. A loop that has not ticked for stall.After of the
// poll interval (5 minutes at least) is stalled: one urgent toast and a
// WARN say so, with the cause macOS gives such a stall when the slots are on
// a volume it has not let this build into, and the tick that ends it logs
// how long it lasted. The watchdog reads the heartbeat alone (no lock the
// loop holds, no registry), and its toast goes to herdr's socket or
// osascript with no folder of its own and no dedupe key in the registry, so
// nothing it does opens a file on that volume or waits for the loop.

import (
	"context"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
)

// stallNow is the watchdog's clock and the heartbeat's.
func (e *Engine) stallNow() time.Time { return e.d.Stall.Clock() }

// beat records that the loop is alive now.
func (e *Engine) beat() { e.loopBeat.Beat(e.stallNow()) }

// endTick records that a tick ended: daemon.tick_ended in the registry,
// which daemon-restart waits for (a tick that began may block inside its
// work), and the heartbeat's end, which alone ends a stall.
func (e *Engine) endTick(ctx context.Context) {
	e.setKV(ctx, store.KVDaemonTickEnded, store.FormatTime(e.now()))
	e.loopBeat.End(e.stallNow())
	e.spoolPhone(ctx) // alerts.go
	e.spoolBeat()
}

// goStallWatch starts the watchdog on a goroutine of its own and returns
// its stop, which ends it and waits for it.
func (e *Engine) goStallWatch(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	w := e.loopBeat.Watch(stall.Watchdog{
		After:     stall.After(e.cfg.Daemon.PollInterval.Duration),
		Now:       e.stallNow,
		Wait:      e.d.Stall.Wait,
		Stalled:   e.loopStalled,
		Recovered: e.loopRecovered,
	})
	var wg sync.WaitGroup
	wg.Go(func() {
		e.safely(ctx, "loop watchdog", "", func() { w.Run(ctx) }, nil)
	})
	return func() { cancel(); wg.Wait() }
}

// loopStalled says a stall of age: a WARN and one urgent toast, with the
// volumes the slots are on.
func (e *Engine) loopStalled(age time.Duration) {
	vols := e.d.Stall.Named()
	msg := stall.Stalled("review", age, vols)
	e.log.Warn(msg, "age", age.Round(time.Second), "volumes", vols)
	e.toastAside("", "Magnum: review daemon stalled", msg, func(ctx context.Context) error {
		_, err := e.d.Notifier.ToastMustAct(ctx, "", "Magnum: review daemon stalled", msg, 0)
		return err
	})
	e.stallOnPhone()                                           // phone.go
	e.spool(alertspool.Record{Kind: alertspool.DaemonStalled}) // alerts.go
}

// loopRecovered logs the end of a stall that lasted gap.
func (e *Engine) loopRecovered(gap time.Duration) {
	e.log.Info("the review daemon's loop was stalled for "+gap.Round(time.Second).String()+" and has recovered", "stalled", gap.Round(time.Second))
	e.spool(alertspool.Record{Kind: alertspool.DaemonRecovered})
}

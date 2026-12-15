package engine

// review_needs_you, the factory_needs_you of the review side: the number of
// the items of `magnum needs` that come from the review daemon, written to
// the alert spool ([alerts] spool_dir, alerts.go) each time it changes, the
// first count after the start included (0 too: the watcher keeps paging
// while the latest count is above 0). The count is the CLI's own read of
// the list (Deps.ReviewNeeds), which reads magnum's and the factory's
// registries and local files only; the engine bounds it by
// reviewNeedsTimeout, so a slow read never holds the tick.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
)

// reviewNeedsTimeout bounds one read of the count; tests shorten it.
var reviewNeedsTimeout = 5 * time.Second

// errNeedsInFlight is the read of a tick whose last read, past its
// timeout, has not returned yet: no second read starts beside it.
var errNeedsInFlight = errors.New("the last read, past its timeout, has not returned yet")

// spoolNeeds writes review_needs_you when the count (readNeeds) differs
// from the one this engine last wrote, the first count after the start
// included; the count is held to the contract's 10000. A read that fails
// or runs out of time writes nothing that tick, never a 0, and keeps the
// last count; it is warned once until its error changes. A write that
// fails is tried again on the next tick, warned the same way. Off the
// spool, or in a dry run, the count is not read.
func (e *Engine) spoolNeeds(ctx context.Context) {
	if e.d.DryRun || !e.d.Alerts.On() || e.d.ReviewNeeds == nil {
		return
	}
	n, err := e.readNeeds(ctx)
	if ctx.Err() != nil {
		return // the daemon stops
	}
	if e.warnUntilChanged("alerts.needs.read", err, "alert spool: what waits on you not read; no review_needs_you record this tick") {
		return
	}
	n = min(max(n, 0), 10000)
	if e.needsSpooled != nil && *e.needsSpooled == n {
		return
	}
	err = e.d.Alerts.Write(alertspool.Record{At: e.now(), Kind: alertspool.ReviewNeedsYou, Count: new(n)})
	if e.warnUntilChanged("alerts.needs.write", err, "alert spool: review_needs_you not written; tried again on the next tick") {
		return
	}
	e.needsSpooled = new(n)
}

// readNeeds is one read of the count, within reviewNeedsTimeout: a read
// that has not returned by then is an error, and while it still runs
// (Deps.ReviewNeeds ignored its context) the next ticks' reads are
// errNeedsInFlight. A read that returned after its deadline is an error
// too, even with a count.
func (e *Engine) readNeeds(ctx context.Context) (int, error) {
	if !e.needsReading.CompareAndSwap(false, true) {
		return 0, errNeedsInFlight
	}
	ctx, cancel := context.WithTimeout(ctx, reviewNeedsTimeout)
	defer cancel()
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	read := e.d.ReviewNeeds
	go func() {
		defer e.needsReading.Store(false)
		n, err := read(ctx)
		done <- result{n, err}
	}()
	select {
	case r := <-done:
		if r.err == nil && ctx.Err() != nil {
			r.err = ctx.Err()
		}
		return r.n, r.err
	case <-ctx.Done():
		return 0, fmt.Errorf("no answer within %s: %w", reviewNeedsTimeout, ctx.Err())
	}
}

// warnUntilChanged warns msg with err once until err's text changes, and
// forgets it once err is nil (the next error warns again); it reports
// whether err is set.
func (e *Engine) warnUntilChanged(key string, err error, msg string) bool {
	text := ""
	if err != nil {
		text = err.Error()
	}
	if e.changed(key, text) && err != nil {
		e.log.Warn(msg, "err", err)
	}
	return err != nil
}

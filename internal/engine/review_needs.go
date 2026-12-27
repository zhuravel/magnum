package engine

// review_needs_you, the factory_needs_you of the review side: the number of
// the items of `magnum needs` that come from the review daemon, written to
// the alert spool ([alerts] spool_dir, alerts.go) each time it changes, the
// first count after the start included (0 too: the watcher keeps paging
// while the latest count is above 0), and needs-review.json, what those
// items are (alertspool.PutNeeds), which a write off the tick replaces each
// time they change. The count is the CLI's own read of
// the list (Deps.ReviewNeeds), which reads magnum's and the factory's
// registries and local files only; the engine bounds it by
// reviewNeedsTimeout, so a slow read never holds the tick.

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/execx"
)

// reviewNeedsTimeout bounds one read of the count; tests shorten it.
var reviewNeedsTimeout = 5 * time.Second

// needsFlush bounds a stop's wait for the last state of needs-review.json.
const needsFlush = 5 * time.Second

// errNeedsSlow is a read of the count that did not answer within
// reviewNeedsTimeout: one that ran out of time, one that answered past it,
// and the next ticks' read while such a read still runs (no second one
// starts beside it). The three are one error, so a slow read is warned
// once.
func errNeedsSlow() error {
	return fmt.Errorf("no answer within %s: %w", reviewNeedsTimeout, context.DeadlineExceeded)
}

// needsPanic is a read of the count that panicked: the panic's value and
// the stack of the read's goroutine, which the warning carries.
type needsPanic struct {
	value string
	stack []byte
}

func (p *needsPanic) Error() string { return "the read panicked: " + p.value }

// spoolNeeds writes review_needs_you when the count (readNeeds) differs
// from the one this engine last wrote, the first count after the start
// included; the count is held to the contract's 10000. A read that fails,
// panics or runs out of time writes nothing that tick, never a 0, and
// keeps the last count. A write that fails is tried again on the next
// tick; a record whose prune alone failed is in place and counts as
// written (alertspool.WriteLogged). A read or a write that keeps failing
// is warned once, again only when its failure changes kind, and its end
// once (alertspool.Failing). Off the spool, or in a dry run, the count is
// not read.
func (e *Engine) spoolNeeds(ctx context.Context) {
	if e.d.DryRun || !e.d.Alerts.On() || e.d.ReviewNeeds == nil {
		return
	}
	needs, err := e.readNeeds(ctx)
	if ctx.Err() != nil {
		return // the daemon stops
	}
	var attrs []any
	if p, ok := errors.AsType[*needsPanic](err); ok {
		attrs = []any{"stack", execx.Redact(string(p.stack))}
	}
	if e.needsRead.Log(e.log, err, "alert spool: what waits on you not read; no review_needs_you record this tick",
		"alert spool: what waits on you read again", attrs...) {
		return
	}
	needs.At, needs.Count = e.now(), min(max(needs.Count, 0), 10000)
	if n := needs.Count; e.needsSpooled == nil || *e.needsSpooled != n {
		err = e.d.Alerts.WriteLogged(e.log, alertspool.Record{At: needs.At, Kind: alertspool.ReviewNeedsYou, Count: new(n)})
		if e.needsWrite.Log(e.log, err, "alert spool: review_needs_you not written; tried again on the next tick",
			"alert spool: review_needs_you written again") {
			return
		}
		e.needsSpooled, e.needsSpooledAt = new(n), needs.At
	}
	e.d.Alerts.PutNeeds(e.log, e.needsSpooledAt, func() alertspool.Needs { return needs }) // off the tick, and nothing when nothing changed
}

// readNeeds is one read of the count, within reviewNeedsTimeout: a read
// that has not returned by then is errNeedsSlow, and while it still runs
// (Deps.ReviewNeeds ignored its context) the next ticks' reads are too. A
// read that returned at or after its deadline is errNeedsSlow too, with a
// count or with its own error (a read that keeps to its context ends with
// the context's as the deadline fires). The read runs on a goroutine of
// its own, where the tick cannot recover a panic, so it recovers its own:
// a needsPanic.
func (e *Engine) readNeeds(ctx context.Context) (alertspool.Needs, error) {
	if !e.needsReading.CompareAndSwap(false, true) {
		return alertspool.Needs{}, errNeedsSlow()
	}
	ctx, cancel := context.WithTimeout(ctx, reviewNeedsTimeout)
	defer cancel()
	type result struct {
		n   alertspool.Needs
		err error
	}
	done := make(chan result, 1)
	read := e.d.ReviewNeeds
	go func() {
		// One deferred func, so the flag is clear before the answer goes:
		// a read the tick starts right after this one answered never finds
		// it still set.
		r := result{err: errNeedsSlow()}
		defer func() {
			if p := recover(); p != nil {
				r = result{err: &needsPanic{value: oneLine(fmt.Sprint(p), 300), stack: debug.Stack()}}
			}
			e.needsReading.Store(false)
			done <- r
		}()
		n, err := read(ctx)
		r = result{n, err}
	}()
	select {
	case r := <-done:
		if ctx.Err() != nil {
			return alertspool.Needs{}, errNeedsSlow() // its count or its error came at or past its deadline
		}
		return r.n, r.err
	case <-ctx.Done():
		return alertspool.Needs{}, errNeedsSlow()
	}
}

package factory

// The alert spool ([alerts] spool_dir, internal/alertspool), the factory's
// side: a NEEDS YOU blocker of the machine (infrastructure, the panes, the
// disk, a service), a stall of the loop and its recovery, and each change of
// the number of what waits on you write one record; each tick ends by
// replacing the factory's heartbeat. The runtime writes its kinds' pauses
// (runtime/health.go). Records carry no free text (what waits on you, in
// words, goes into a file of its own: needs_file.go), and the factory has no
// dry run. A spool that is off (the default) writes nothing.

import (
	"github.com/zhuravel/magnum/internal/alertspool"
)

// spool writes r (its time the engine's now when unset); a failed write is
// a warning, a failed prune after a record in place one warning while it
// keeps failing (alertspool.WriteLogged).
func (e *Engine) spool(r alertspool.Record) {
	if !e.d.Alerts.On() {
		return
	}
	if r.At.IsZero() {
		r.At = e.now()
	}
	if err := e.d.Alerts.WriteLogged(e.log, r); err != nil {
		e.log.Warn("alert spool: record not written", "kind", r.Kind, "err", err)
	}
}

// blockerRecord is the record of the blocker raised under key, false for
// a blocker the contract has no kind for (the drain for a reboot, a move of
// the panes): the panes' hold is panes_down, the disk's disk_low, a
// service's service_down with the service's kind, an infrastructure hold
// (the machine's or a repository's) infra_paused.
func (e *Engine) blockerRecord(key string) (alertspool.Record, bool) {
	h := e.holds[key]
	switch {
	case key == HoldHerdr:
		return alertspool.Record{Kind: alertspool.PanesDown}, true
	case key == HoldDisk:
		return alertspool.Record{Kind: alertspool.DiskLow}, true
	case h != nil && h.Service.Kind != "":
		return alertspool.Record{Kind: alertspool.ServiceDown, Tool: alertspool.ToolOf(h.Service.Kind)}, true
	case key == HoldInfra || (h != nil && h.Kind == HoldInfra):
		r := alertspool.Record{Kind: alertspool.InfraPaused}
		if h != nil && h.Next.After(e.now()) {
			r.Until = h.Next
		}
		return r, true
	}
	return alertspool.Record{}, false
}

// spoolNeeds writes factory_needs_you when the number of what waits on you
// differs from the one it last wrote, the first count after the start
// included (the watcher keeps paging while the latest count is above 0). A
// write that fails is tried again at the next count, each tick; a record
// whose prune alone failed is in place and counts as written
// (alertspool.WriteLogged). A write that keeps failing is warned once,
// again only when its failure changes kind, and its end once
// (alertspool.Failing).
func (e *Engine) spoolNeeds(n int) {
	if !e.d.Alerts.On() || (e.needsSpooled != nil && *e.needsSpooled == n) {
		return
	}
	at := e.now()
	err := e.d.Alerts.WriteLogged(e.log, alertspool.Record{At: at, Kind: alertspool.FactoryNeedsYou, Count: new(min(n, 10000))})
	if e.needsFailing.Log(e.log, err, "alert spool: factory_needs_you not written; tried again on the next tick",
		"alert spool: factory_needs_you written again") {
		return
	}
	e.needsSpooled, e.needsSpooledAt = new(n), at
}

// spoolBeat replaces the factory's heartbeat with the tick that ended; a
// heartbeat that keeps failing is warned once, again only when its failure
// changes kind, and its end once (alertspool.Failing).
func (e *Engine) spoolBeat() {
	if !e.d.Alerts.On() {
		return
	}
	e.beatFailing.Log(e.log, e.d.Alerts.Beat(e.now(), e.ticks), "alert spool: heartbeat not written", "alert spool: heartbeat written again")
}

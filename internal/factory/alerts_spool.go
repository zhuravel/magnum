package factory

// The alert spool ([alerts] spool_dir, internal/alertspool), the factory's
// side: a NEEDS YOU blocker of the machine (infrastructure, the panes, the
// disk, a service), a stall of the loop and its recovery, and each change of
// the number of what waits on you write one record; each tick ends by
// replacing the factory's heartbeat. The runtime writes its kinds' pauses
// (runtime/health.go). Records carry no free text, and the factory has no
// dry run. A spool that is off (the default) writes nothing.

import (
	"github.com/zhuravel/magnum/internal/alertspool"
)

// spool writes r (its time the engine's now when unset); a failed write is
// a warning.
func (e *Engine) spool(r alertspool.Record) {
	if !e.d.Alerts.On() {
		return
	}
	if r.At.IsZero() {
		r.At = e.now()
	}
	if err := e.d.Alerts.Write(r); err != nil {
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
// included (the watcher keeps paging while the latest count is above 0).
func (e *Engine) spoolNeeds(n int) {
	if !e.d.Alerts.On() || (e.needsSpooled != nil && *e.needsSpooled == n) {
		return
	}
	e.needsSpooled = new(n)
	e.spool(alertspool.Record{Kind: alertspool.FactoryNeedsYou, Count: new(min(n, 10000))})
}

// spoolBeat replaces the factory's heartbeat with the tick that ended; a
// failure is warned once until it changes.
func (e *Engine) spoolBeat() {
	if !e.d.Alerts.On() {
		return
	}
	msg := ""
	if err := e.d.Alerts.Beat(e.now(), e.ticks); err != nil {
		msg = err.Error()
	}
	if msg != "" && msg != e.beatErr {
		e.log.Warn("alert spool: heartbeat not written", "err", msg)
	}
	e.beatErr = msg
}

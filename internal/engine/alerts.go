package engine

// The alert spool ([alerts] spool_dir, internal/alertspool): on a machine
// whose toasts reach no one, the daemon writes a fixed-shape record of each
// change of state that needs the operator, and its heartbeat at the end of
// each tick, for the machine's watcher to post. A record is written once per
// change (the call sites below decide it where the toast or the event of the
// change is decided), whatever [herdr] notify, the quiet hours and the
// screens' focus, and never in a dry run. It carries no free text: a kind's
// name, an enum, numbers and times. A spool that is off (the default) writes
// nothing.

import (
	"context"
	"math"
	"strconv"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/usage"
)

// kvAlertsSoftWindow is the Codex budget window (its reset, Unix seconds)
// whose crossing of codex_soft the spool has a record of, so a restarted
// daemon writes it once per window too.
const kvAlertsSoftWindow = "alerts.codex_soft_window"

// spool writes r (its time the engine's now when unset) unless this is a dry
// run or the spool is off. A failed write is a warning: the spool is the
// watcher's, and the daemon's work goes on without it.
func (e *Engine) spool(r alertspool.Record) {
	if e.d.DryRun || !e.d.Alerts.On() {
		return
	}
	if r.At.IsZero() {
		r.At = e.now()
	}
	if err := e.d.Alerts.Write(r); err != nil {
		e.log.Warn("alert spool: record not written", "kind", r.Kind, "err", err)
	}
}

// spoolPause writes the record of a kind's new pause: kind_paused, or
// kind_held for the hold on new Codex sessions for the hooks review.
func (e *Engine) spoolPause(kind alertspool.Kind, tool, reason string, until time.Time, pct, capPct *float64) {
	e.spool(alertspool.Record{Kind: kind, Tool: tool, Reason: alertspool.ReasonOf(reason), Until: e.spoolUntil(until), Pct: pct, Cap: capPct})
}

// spoolUntil is until for a record: a time ahead of now, else none.
func (e *Engine) spoolUntil(until time.Time) time.Time {
	if until.After(e.now()) {
		return until
	}
	return time.Time{}
}

// spoolPct is a percentage for a record, held to 0..100 (Codex can report
// a window past 100% used).
func spoolPct(v float64) *float64 { return new(min(max(v, 0), 100)) }

// leftPct is the percent of a window's limit of GitHub points that is
// left, to one decimal: github_low's pct.
func leftPct(remaining, limit int) *float64 {
	if limit <= 0 {
		return nil
	}
	return spoolPct(math.Round(float64(remaining)*1000/float64(limit)) / 10)
}

// spoolSoftCap writes one codex_budget record (reason soft) per budget
// window once its use reaches codex_soft (level Soft or Hard; an overruled
// reading is OK and writes nothing): what is used, the cap and the window's
// reset. kvAlertsSoftWindow keeps the window it wrote for.
func (e *Engine) spoolSoftCap(ctx context.Context, level usage.Level, snap usage.Snapshot) {
	soft := e.cfg.Usage.CodexSoft
	if e.d.DryRun || !e.d.Alerts.On() || level == usage.OK || soft <= 0 || snap.Used() < soft {
		return
	}
	w := bindingWindow(snap)
	window := strconv.FormatInt(w.ResetsAt.Unix(), 10)
	if kept, _ := e.getKV(ctx, kvAlertsSoftWindow); kept == window {
		return
	}
	e.setKV(ctx, kvAlertsSoftWindow, window)
	e.spoolPause(alertspool.CodexBudget, agents.KindCodex, string(alertspool.ReasonSoft), w.ResetsAt, spoolPct(snap.Used()), spoolPct(soft))
}

// spoolNeeds writes review_needs_you, the mirror of the factory's
// factory_needs_you, when the number of what waits on the operator on the
// review side (Deps.ReviewNeeds: the review daemon's part of `magnum
// needs`) differs from the one this engine last wrote, the first count
// after the start included, 0 too: the watcher keeps paging while the
// latest count is above 0. The count is held to the contract's 10000. A
// read that fails writes nothing and keeps the last count, and so does a
// write that fails, which the next tick tries again (warned once until its
// error changes). Off the spool, or in a dry run, the count is not read.
func (e *Engine) spoolNeeds(ctx context.Context) {
	if e.d.DryRun || !e.d.Alerts.On() || e.d.ReviewNeeds == nil {
		return
	}
	n, ok := e.d.ReviewNeeds(ctx)
	if !ok {
		return
	}
	n = min(max(n, 0), 10000)
	if e.needsSpooled != nil && *e.needsSpooled == n {
		return
	}
	err := e.d.Alerts.Write(alertspool.Record{At: e.now(), Kind: alertspool.ReviewNeedsYou, Count: new(n)})
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if e.changed("alerts.needs", msg) && err != nil {
		e.log.Warn("alert spool: record not written; tried again on the next tick", "kind", alertspool.ReviewNeedsYou, "err", err)
	}
	if err == nil {
		e.needsSpooled = new(n)
	}
}

// spoolBeat replaces the daemon's heartbeat at the end of a tick, with the
// tick's number; a failure is warned once until it changes.
func (e *Engine) spoolBeat() {
	if e.d.DryRun || !e.d.Alerts.On() {
		return
	}
	err := e.d.Alerts.Beat(e.now(), uint64(e.tickSeq.Load())) //nolint:gosec // G115: a count of ticks begun, never negative
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if e.changed("alerts.beat", msg) && err != nil {
		e.log.Warn("alert spool: heartbeat not written", "err", err)
	}
}

// spoolLowDisk writes disk_low when provisioning a slot of repo first meets
// a disk below its floor since the last provision that did not, and forgets
// it once one does (low false). The heavy worker calls it.
func (e *Engine) spoolLowDisk(repo string, low bool) {
	e.alertMu.Lock()
	was := e.lowDisk[repo]
	if low {
		if e.lowDisk == nil {
			e.lowDisk = map[string]bool{}
		}
		e.lowDisk[repo] = true
	} else {
		delete(e.lowDisk, repo)
	}
	e.alertMu.Unlock()
	if low && !was {
		e.spool(alertspool.Record{Kind: alertspool.DiskLow})
	}
}

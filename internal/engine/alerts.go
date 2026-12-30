package engine

// The alert spool ([alerts] spool_dir, internal/alertspool): on a machine
// whose toasts reach no one, the daemon writes a fixed-shape record of each
// change of state that needs the operator, and its heartbeat at the end of
// each tick, for the machine's watcher to post. A record is written once per
// change (the call sites below decide it where the toast or the event of the
// change is decided), whatever [herdr] notify, the quiet hours and the
// screens' focus, and never in a dry run. It carries no free text: a kind's
// name, an enum, numbers and times; what a record that names a PR is about
// is in a file beside it (spoolPR). A spool that is off (the default) writes
// nothing.

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/usage"
)

// kvAlertsSoftWindow is the Codex budget window (its reset, Unix seconds)
// whose crossing of codex_soft the spool has a record of, so a restarted
// daemon writes it once per window too.
const kvAlertsSoftWindow = "alerts.codex_soft_window"

// spool writes r (its time the engine's now when unset) unless this is a dry
// run or the spool is off. A failed write is a warning: the spool is the
// watcher's, and the daemon's work goes on without it. It reports whether
// the record was written.
func (e *Engine) spool(r alertspool.Record) bool {
	if e.d.DryRun || !e.d.Alerts.On() {
		return false
	}
	if r.At.IsZero() {
		r.At = e.now()
	}
	if err := e.d.Alerts.WriteLogged(e.log, r); err != nil { // a failed prune alone is logged once there
		e.log.Warn("alert spool: record not written", "kind", r.Kind, "err", err)
		return false
	}
	return true
}

// spoolPR is spool of a record that names pr of the repository full, with
// what a page says of it (alertspool.PRText): its title, author and page,
// and why the record was written, one sentence with no error's text. The
// texts are cleaned, then scrubbed: a character that shows nothing would
// split a secret the scrub looks for.
func (e *Engine) spoolPR(r alertspool.Record, full string, pr store.PR, why string) {
	if e.d.DryRun || !e.d.Alerts.On() {
		return
	}
	r.PR = new(pr.Number)
	if r.At.IsZero() {
		r.At = e.now()
	}
	clean := func(s string) string { return scrub.Text(alertspool.Clean(s)) }
	if err := e.d.Alerts.WriteAbout(e.log, r, alertspool.PRText{Repo: full, Title: clean(deref(pr.Title)),
		Author: github.Account(deref(pr.AuthorLogin), deref(pr.AuthorType)), URL: pr.URL, Why: clean(why)}); err != nil {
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

// kvAlertsPhone is since when the phone channel fails and the time of the
// spool's last phone_failed, as "<since> <at>" (an older build wrote
// "<since>" alone): the spool has that record, and phone_recovered is due
// when the channel takes a message again.
const kvAlertsPhone = "alerts.phone_failed"

// phoneAgainAfter is how long after the failure of the last phone_failed a
// message that failed is said again. It is an hour less than a day: the calm reminders go every 24
// hours, and one that comes a moment before the day is over would be left out,
// so that every second one is said.
const phoneAgainAfter = 23 * time.Hour

// spoolPhone writes phone_failed when the phone channel ([herdr]
// urgent_push) began to fail, whoever sent the message (the registry's
// store.KVPhoneFailed: this daemon, the nudge job), and phone_recovered once
// it took one again: the channel cannot say of itself that it is dead. While
// it goes on failing, a later message that failed too is said again, about
// once a day (phoneAgainAfter): whoever pairs the phone again passes over the
// failures from before, and hears of the new one only so. The time that
// passes alone says nothing, since the last failure may be older than the
// pairing, and a record has its failure's own time for the same reason. What was said is kept, also across a restart, only once its record
// is written, so a failed write is made again at the next tick. While the key
// is unset nothing is said, and what was said stays.
func (e *Engine) spoolPhone(ctx context.Context) {
	if e.d.DryRun || !e.d.Alerts.On() || !e.phoneOn() {
		return
	}
	said, _, saidErr := e.st.GetKV(ctx, kvAlertsPhone)
	v, _, err := e.st.GetKV(ctx, store.KVPhoneFailed)
	if saidErr != nil || err != nil {
		return // read again at the next tick
	}
	failure, fails := store.ParsePhoneFailure(v)
	switch {
	case fails && phoneFailureDue(failure, said):
		at := failure.Last
		if at.IsZero() {
			at = e.now()
		}
		if e.spool(alertspool.Record{At: at, Kind: alertspool.PhoneFailed, Reason: alertspool.ReasonOf(failure.Result)}) {
			e.setKV(ctx, kvAlertsPhone, store.FormatTime(failure.Since)+" "+store.FormatTime(at))
		}
	case !fails && said != "":
		if e.spool(alertspool.Record{Kind: alertspool.PhoneRecovered}) {
			e.delKV(ctx, kvAlertsPhone)
		}
	}
}

// phoneFailureDue says whether f is one that said (kvAlertsPhone's value)
// does not cover: another failure, or a last step phoneAgainAfter or more
// after the one of the record. Without the record's time the failure's start stands for
// it.
func phoneFailureDue(f store.PhoneFailure, said string) bool {
	since, at, _ := strings.Cut(said, " ")
	if since != store.FormatTime(f.Since) {
		return true
	}
	saidAt, err := store.ParseTime(at)
	if err != nil {
		saidAt = f.Since
	}
	return f.Last.Sub(saidAt) >= phoneAgainAfter
}

// spoolBeat replaces the daemon's heartbeat at the end of a tick, with the
// tick's number; a heartbeat that keeps failing is warned once, again only
// when its failure changes kind, and its end once (alertspool.Failing).
func (e *Engine) spoolBeat() {
	if e.d.DryRun || !e.d.Alerts.On() {
		return
	}
	err := e.d.Alerts.Beat(e.now(), uint64(e.tickSeq.Load())) //nolint:gosec // G115: a count of ticks begun, never negative
	e.beatFailing.Log(e.log, err, "alert spool: heartbeat not written", "alert spool: heartbeat written again")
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

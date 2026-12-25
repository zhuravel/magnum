package cli

// The daemons' lines of `magnum status`, `magnum factory status`, the
// titles of the board and the dashboard, and the factory screen's blocker
// line (control.go has their state): one line per daemon, with `magnum
// pause`'s pause and a drain in force, loud while a drain holds.

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// statusFactoryControl is the factory daemon's line for `magnum status`
// (statusDeps.Factory): shown while its launchd job is installed (under
// systemd: its unit, the one cfg names, loaded), it runs, or a pause or a
// drain of its holds.
func statusFactoryControl(l paths.Layout, cfg *config.Config) func(ctx context.Context) (daemonControl, bool) {
	return func(ctx context.Context) (daemonControl, bool) {
		pid, _ := controlSys.FactoryPID(ctx, l)
		dc := factoryControlOf(l, pid)
		installed, _ := controlSys.factoryInstalled(ctx, l, func() *config.Config { return cfg }) // a failed read shows it while it runs
		return dc, pid > 0 || dc.Pause != nil || dc.Drain != nil || installed || fsx.Exists(l.FactoryWork())
	}
}

// statusGatherControls fills the report's daemons: the review daemon's from
// its kv rows and the daemon block, the factory daemon's when the deps read
// it.
func statusGatherControls(ctx context.Context, d statusDeps, r *statusReport) {
	review := reviewControlOf(storeKV(ctx, d.Store), r.Daemon.Running, r.Daemon.PID)
	// status_stall.go: a loop that stopped ticking, beside the pause and the drain.
	review.Stall = reviewStall(r.Daemon.Running, d.Config, r.GeneratedAt, d.Volumes, r.Daemon.LastTick, r.Daemon.TickEnded, r.Daemon.StartedAt)
	r.Daemons = []daemonControl{review}
	if v, _ := storeKV(ctx, d.Store)(store.KVPhoneFailed); d.Config != nil && d.Config.Herdr.UrgentPush != "" {
		if f, ok := store.ParsePhoneFailure(v); ok {
			r.PhoneFailed = &f
		}
	}
	if d.Factory != nil {
		if dc, ok := d.Factory(ctx); ok {
			if dc.Running {
				dc.Stall = factoryStall(d.Layout, dc.PID, d.Config, r.GeneratedAt, d.Volumes)
			}
			r.Daemons = append(r.Daemons, dc)
		}
	}
}

// statusRenderDaemons prints one line per daemon, and one of the phone
// channel while it fails.
func statusRenderDaemons(w io.Writer, r statusReport) {
	for _, dc := range r.Daemons {
		fmt.Fprintln(w, statusSafe(dc.line(r.GeneratedAt), 0))
	}
	if f := r.PhoneFailed; f != nil {
		fmt.Fprintf(w, "%-8s %s\n", "phone", statusSafe(needyou.PhonePause(f.Result, f.Since, r.GeneratedAt).Line, 0))
	}
}

// screenControlFacts are the titles' facts of the daemons' controls: a drain
// for a reboot of either daemon ("review draining since 14:02: magnum resume
// ends it"), and the factory's pause (the review daemon's is the Paused
// fact).
func screenControlFacts(ctx context.Context, d statusDeps, r statusReport, now time.Time) []tui.ControlFact {
	dcs := []daemonControl{reviewControlOf(storeKV(ctx, d.Store), r.Daemon.Running, r.Daemon.PID)}
	dcs[0].Pause = nil
	if dcs[0].Drain != nil && dcs[0].Drain.For != drainForReboot {
		dcs[0].Drain = nil // the Draining fact says a restart's
	}
	if d.Factory != nil {
		if dc, ok := d.Factory(ctx); ok {
			dcs = append(dcs, dc)
		}
	}
	var out []tui.ControlFact
	for _, dc := range dcs {
		full := dc.holdText(now, false)
		if full == "" {
			continue
		}
		short := dc.Name + " paused"
		if dc.Drain != nil {
			short = dc.Name + " draining"
		}
		out = append(out, tui.ControlFact{Full: dc.Name + " " + full, Short: short})
	}
	return out
}

// screenFactoryControl is the factory daemon's line for the screens'
// titles: its pidfile checked with a signal 0 (no ps with every refresh).
func screenFactoryControl(l paths.Layout) func(ctx context.Context) (daemonControl, bool) {
	return func(context.Context) (daemonControl, bool) {
		dc := factoryControlOf(l, controlSys.FactoryAlive(l))
		return dc, dc.Pause != nil || dc.Drain != nil
	}
}

// factoryScreenControlLines are the factory screen's blocker lines of the
// daemons with a pause or a drain, short and long, the review daemon's read
// from its registry read-only, the factory daemon's (fpid: 0 when none
// runs) from its files.
func factoryScreenControlLines(ctx context.Context, c *Context, fpid int, now time.Time) (short, long []string) {
	dcs := []daemonControl{reviewControlRO(ctx, c), factoryControlOf(c.Layout, fpid)}
	return controlHoldLines(dcs, now)
}

// factoryStatusDaemons are `magnum factory status`'s daemons: the review
// daemon's from its registry read-only, the factory's from its files.
func factoryStatusDaemons(ctx context.Context, c *Context, pid int) []daemonControl {
	return []daemonControl{reviewControlRO(ctx, c), factoryControlOf(c.Layout, pid)}
}

// factoryHoldShown reports whether factory status prints hold h on a line
// of its own: the pause and the drain for a reboot are the daemons' lines.
func factoryHoldShown(h factory.Hold) bool {
	return h.Kind != factory.HoldPause && h.Kind != factory.HoldReboot
}

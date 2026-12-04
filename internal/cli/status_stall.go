package cli

// A running daemon whose loop has stopped ticking, on its line of `magnum
// status` and `magnum factory status`, beside its pause and its drain: on
// 2026-12-04 both daemons ran and sat blocked for two hours while status
// said only "last tick 1h51m ago". A daemon's loop is quiet since its last
// tick, or its start when it has not ticked since (a startup that blocks);
// quiet for longer than stall.After of its tick interval (three ticks, five
// minutes at least) is a stall, said with the volumes its slots or copies
// are on, where macOS may be holding it.

import (
	"context"
	"os"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// controlStall is a stall of a running daemon's loop: since when it has
// not ticked (its last tick, or its start when later) and the volumes other
// than the boot volume its slots or copies are on.
type controlStall struct {
	Since   time.Time `json:"since"`
	Volumes []string  `json:"volumes,omitempty"`
}

// text is the stall as the daemon name's line says it: "stalled: the
// review daemon has not ticked in 1 hour 51 minutes (since 05:52); macOS
// may be waiting for you to allow magnum access to /Volumes/Work: …".
func (s controlStall) text(name string, now time.Time) string {
	t := "stalled: the " + name + " daemon has not ticked in " + textx.DurationWords(now.Sub(s.Since)) + " (since " + inspClock(now, s.Since) + ")"
	if w := stall.Waiting(s.Volumes); w != "" {
		t += "; " + w
	}
	return t
}

// stallOf is the stall of a loop quiet since last (zero: unknown, none) at
// now, which ticks every interval; vols names the volumes of its work,
// read only for a stall.
func stallOf(last time.Time, interval time.Duration, now time.Time, vols func() []string) *controlStall {
	if last.IsZero() || now.Sub(last) <= stall.After(interval) {
		return nil
	}
	return &controlStall{Since: last, Volumes: vols()}
}

// reviewStall is the review daemon's stall: quiet since the latest of
// marks, the times its last tick began and ended and it started
// (daemon.last_tick, daemon.tick_ended, daemon.started_at; nil for one not
// written), under [daemon] poll_interval; nil when it does not run. So a
// stuck tick that ended ends the stall before the next one begins.
func reviewStall(running bool, cfg *config.Config, now time.Time, volumes func([]string) []string, marks ...*time.Time) *controlStall {
	if !running {
		return nil
	}
	var last time.Time
	for _, t := range marks {
		if t != nil && t.After(last) {
			last = *t
		}
	}
	var interval time.Duration
	if cfg != nil {
		interval = cfg.Daemon.PollInterval.Duration
	}
	return stallOf(last, interval, now, func() []string { return namedVolumes(volumes, cfg.ReviewWorkPaths()) })
}

// factoryStall is the factory daemon pid's stall: quiet since its last tick
// began or ended (tick.json, when pid wrote it) or its start (its pidfile's
// time), whichever is latest, under [factory] poll; nil when it does not
// run, and when no tick.json is there (a build before it, which writes
// none).
func factoryStall(l paths.Layout, pid int, cfg *config.Config, now time.Time, volumes func([]string) []string) *controlStall {
	if pid <= 0 {
		return nil
	}
	rec, ok, err := factory.ReadTick(l)
	if err != nil || !ok {
		return nil
	}
	var last time.Time
	if rec.PID == pid {
		last = rec.At
		if rec.Ended.After(last) {
			last = rec.Ended
		}
	}
	if fi, err := os.Stat(l.FactoryPid()); err == nil && fi.ModTime().After(last) {
		last = fi.ModTime()
	}
	return stallOf(last, factory.Poll(cfg), now, func() []string { return namedVolumes(volumes, cfg.FactoryWorkPaths()) })
}

// namedVolumes are the volumes volumes names for ps (none without it).
func namedVolumes(volumes func([]string) []string, ps []string) []string {
	if volumes == nil {
		return nil
	}
	return volumes(ps)
}

// factoryStatusStalls fills the stalls of `magnum factory status`'s
// daemons (factoryStatusDaemons: the review daemon's first, the factory's
// second), the review daemon's from its registry read-only.
func factoryStatusStalls(ctx context.Context, c *Context, dcs []daemonControl, now time.Time) {
	review, fac := &dcs[0], &dcs[1]
	cfg := loadedConfig(c) // the intervals and the work paths: none named without a config
	if review.Running {
		rows := map[string]string{}
		if db, err := c.registryReadOnly(); err == nil && db != nil {
			readControlKV(ctx, db, rows)
			db.Close()
		}
		review.Stall = reviewStall(true, cfg, now, daemonSys.volumes,
			rowTime(rows, store.KVDaemonLastTick), rowTime(rows, store.KVDaemonTickEnded), rowTime(rows, store.KVDaemonStartedAt))
	}
	fac.Stall = factoryStall(c.Layout, fac.PID, cfg, now, daemonSys.volumes)
}

// rowTime is the time in rows' key (nil when absent or unreadable).
func rowTime(rows map[string]string, key string) *time.Time {
	v, ok := rows[key]
	if !ok {
		return nil
	}
	t, err := store.ParseTime(v)
	if err != nil {
		return nil
	}
	return &t
}

package cli

// The wait of daemon-restart and `factory install` for the new daemon's
// first tick. A daemon that launchd runs may still never tick: on
// 2026-12-04 both daemons started on a new build and blocked for two hours
// in an open() on the external volume their slots and copies are on, while
// macOS waited for someone to allow the new build's access to it, and the
// restart said "restarted … running". So after the start the command reads
// the new daemon's last tick (the review daemon's daemon.last_tick and
// daemon.tick_ended in its registry, the factory's tick.json) every
// daemonPollEvery. Its first tick must begin within stall.FirstTickWait
// (the incident's daemons blocked in their startup, before it), and then
// end within the stall threshold of the daemon's interval from its start
// (a tick that began may block inside its work, as the incident's review
// daemon's did later; an ordinary first tick takes a minute or more: its
// poll, the rounds it starts, the status comments). Its end ends the wait;
// none is a warning, with the volumes macOS may be holding, and exitNoTick.
// The restart itself stays as it is: nothing is rolled back or tried again.

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// exitNoTick is the exit status of daemon-restart and `factory install`
// whose new daemon runs but began no tick within stall.FirstTickWait, or
// did not end its first tick within the stall threshold of its start: the
// restart is done, and the daemon's loop may be blocked.
const exitNoTick = 3

// firstTick is the daemon a restart waits for: its name ("review",
// "factory"), its log, its tick interval, the paths its work opens
// (config.Config.ReviewWorkPaths, FactoryWorkPaths), and tick, when the
// new daemon's last tick since began began and ended (zero for none).
type firstTick struct {
	name     string
	log      string
	tick     func(ctx context.Context, began time.Time) (start, end time.Time)
	interval func(*config.Config) time.Duration
	work     func(*config.Config) []string
}

// reviewFirstTick is the review daemon's: daemon.last_tick and
// daemon.tick_ended in its registry, once daemon.started_at says a daemon
// started after began, under a daemon.pid none of old (the daemons the
// restart stopped). Only a begin and an end after that start count: the
// old daemon may end a tick after began, before launchd stops it, and the
// new daemon writes its pid at its start, before its startup's work.
func reviewFirstTick(c *Context, old ...int) firstTick {
	return firstTick{name: daemonReview, log: c.Layout.DaemonLog(), interval: reviewPoll, work: (*config.Config).ReviewWorkPaths,
		tick: func(ctx context.Context, began time.Time) (time.Time, time.Time) {
			t, err := daemonSys.reviewTick(ctx, c)
			if err != nil || !t.Started.After(began) || slices.Contains(old, t.PID) {
				return time.Time{}, time.Time{}
			}
			return after(t.Began, t.Started), after(t.Ended, t.Started)
		}}
}

// factoryFirstTick is the factory daemon's: its tick.json, written after
// began by a pid other than old (the daemon the install stopped), which
// holds when its last tick began and, once it did, ended.
func factoryFirstTick(c *Context, old int) firstTick {
	return firstTick{name: daemonFactory, log: c.Layout.FactoryLog(), interval: factory.Poll, work: (*config.Config).FactoryWorkPaths,
		tick: func(_ context.Context, began time.Time) (time.Time, time.Time) {
			rec, ok, err := daemonSys.factoryTick(c.Layout)
			if err != nil || !ok || rec.PID == old || !rec.At.After(began) {
				return time.Time{}, time.Time{}
			}
			return rec.At, rec.Ended
		}}
}

// after is t when it is after from, else zero.
func after(t, from time.Time) time.Time {
	if t.After(from) {
		return t
	}
	return time.Time{}
}

// reviewPoll is the review daemon's tick interval, [daemon] poll_interval
// (0 without a config: stall.After's floor).
func reviewPoll(cfg *config.Config) time.Duration {
	if cfg == nil {
		return 0
	}
	return cfg.Daemon.PollInterval.Duration
}

// awaitFirstTick waits for d's first tick after began, the moment the
// restart of cmd began, and returns cmd's exit status: 0 once the tick
// ended (or a later one began, which only an end allows), and when ctrl+c
// ends the wait (the restart is done); exitNoTick, with a warning on
// stderr, when none began within stall.FirstTickWait, or the one that
// began did not end within stall.After of d's interval from when the wait
// saw it begin.
func awaitFirstTick(ctx context.Context, c *Context, cmd string, d firstTick, began time.Time) int {
	limit := stall.After(d.interval(loadedConfig(c)))
	var first time.Time    // the first tick's start, once seen
	var seen time.Duration // the wait's time then
	for waited := time.Duration(0); ; waited += daemonPollEvery {
		start, end := d.tick(ctx, began)
		if !end.IsZero() || (!first.IsZero() && start.After(first)) {
			fmt.Fprintf(c.Stdout, "the new %s daemon ticked\n", d.name)
			return 0
		}
		if first.IsZero() && !start.IsZero() {
			first, seen = start, waited
			fmt.Fprintf(c.Stdout, "the new %s daemon began its first tick; waiting for it to end\n", d.name)
		}
		switch {
		case first.IsZero() && waited >= stall.FirstTickWait:
			return noFirstTick(c, cmd, d, fmt.Sprintf("the new daemon has not ticked in %ds", int(stall.FirstTickWait/time.Second)))
		case !first.IsZero() && waited-seen >= limit:
			return noFirstTick(c, cmd, d, "the new daemon began its first tick but has not ended it in "+textx.DurationWords(limit))
		}
		if err := daemonSys.Sleep(ctx, daemonPollEvery); err != nil {
			fmt.Fprintf(c.Stdout, "stopped waiting for the new %s daemon's first tick; `magnum status` shows its last tick\n", d.name)
			return 0
		}
	}
}

// noFirstTick warns that d's first tick did not come (what), with the
// volumes macOS may be holding, and returns exitNoTick.
func noFirstTick(c *Context, cmd string, d firstTick, what string) int {
	fmt.Fprintf(c.Stderr, "magnum %s: warning: %s\n", cmd, what)
	if w := stall.Waiting(daemonSys.volumes(d.work(loadedConfig(c)))); w != "" {
		fmt.Fprintln(c.Stderr, w)
		// doctor_signature.go: a build signed ad hoc or by an identity that
		// is not valid keeps no answer of macOS's across rebuilds.
		fmt.Fprintln(c.Stderr, "`magnum doctor` says whether bin/magnum's signature keeps that access across rebuilds")
	}
	fmt.Fprintf(c.Stderr, "fix: `magnum status` shows its last tick, and %s what it does; the restart stays done\n", d.log)
	return exitNoTick
}

// loadedConfig is c's config, loaded for the paths when the command has
// not loaded it (nil when it does not load: no volume is named then).
func loadedConfig(c *Context) *config.Config {
	if c.Config == nil {
		_ = c.LoadConfig()
	}
	return c.Config
}

// reviewTick is the review daemon's last tick as the registry records it:
// when it began and ended (daemon.last_tick, daemon.tick_ended), and the
// start and the pid of the daemon running then (daemon.started_at,
// daemon.pid), which a daemon writes at its start, before its first tick.
type reviewTick struct {
	Began, Ended time.Time
	Started      time.Time
	PID          int
}

// reviewTick reads the review daemon's last tick (ReviewTick, else
// readReviewTick).
func (s daemonGroupSys) reviewTick(ctx context.Context, c *Context) (reviewTick, error) {
	if s.ReviewTick != nil {
		return s.ReviewTick(ctx, c)
	}
	return readReviewTick(ctx, c)
}

// factoryTick reads the factory daemon's last tick (FactoryTick, else
// factory.ReadTick).
func (s daemonGroupSys) factoryTick(l paths.Layout) (factory.TickRecord, bool, error) {
	if s.FactoryTick != nil {
		return s.FactoryTick(l)
	}
	return factory.ReadTick(l)
}

// volumes names the volumes other than the boot volume that ps are on
// (Volumes, else this machine's).
func (s daemonGroupSys) volumes(ps []string) []string {
	if s.Volumes != nil {
		return s.Volumes(ps)
	}
	return stall.System().Volumes(ps)
}

// readReviewTick is the review daemon's last tick: daemon.last_tick,
// daemon.tick_ended, daemon.started_at and daemon.pid in its registry
// opened read-only (zero when there are none, or no registry).
func readReviewTick(ctx context.Context, c *Context) (reviewTick, error) {
	db, err := c.registryReadOnly()
	if db == nil || err != nil {
		return reviewTick{}, err
	}
	defer db.Close()
	rows := map[string]string{}
	readControlKV(ctx, db, rows)
	var t reviewTick
	for key, at := range map[string]*time.Time{store.KVDaemonLastTick: &t.Began, store.KVDaemonTickEnded: &t.Ended, store.KVDaemonStartedAt: &t.Started} {
		if v, ok := rows[key]; ok {
			if *at, err = store.ParseTime(v); err != nil {
				return reviewTick{}, err
			}
		}
	}
	t.PID, _ = strconv.Atoi(rows[store.KVDaemonPid])
	return t, nil
}

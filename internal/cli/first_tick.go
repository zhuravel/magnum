package cli

// The wait of daemon-restart and `factory install` for the new daemon's
// first tick. A daemon that launchd runs may still never tick: on
// 2026-12-04 both daemons started on a new build and blocked for two hours
// in an open() on the external volume their slots and copies are on, while
// macOS waited for someone to allow the new build's access to it, and the
// restart said "restarted … running". So after the start the command reads
// the daemon's last tick (the review daemon's daemon.tick_ended in its
// registry, the factory's tick.json) every daemonPollEvery, for
// stall.FirstTickWait. A tick of the new daemon that ended after the
// restart began ends the wait (one that only began may block inside its
// work: the review daemon's first tick blocked so); none
// is a warning, with the volumes macOS may be holding, and exitNoTick. The
// restart itself stays as it is: nothing is rolled back or tried again.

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
)

// exitNoTick is the exit status of daemon-restart and `factory install`
// whose new daemon runs but did not tick within stall.FirstTickWait: the
// restart is done, and the daemon's loop may be blocked.
const exitNoTick = 3

// firstTick is the daemon a restart waits for: its name ("review",
// "factory"), its log, whether it ticked after began, and the paths its
// work opens (config.Config.ReviewWorkPaths, FactoryWorkPaths).
type firstTick struct {
	name   string
	log    string
	ticked func(ctx context.Context, began time.Time) bool
	work   func(*config.Config) []string
}

// reviewFirstTick is the review daemon's: daemon.tick_ended in its
// registry, under a daemon.pid none of old (the daemons the restart
// stopped). A tick counts once it ended: one that only began may block
// inside its work, on the volume macOS holds.
func reviewFirstTick(c *Context, old ...int) firstTick {
	return firstTick{name: daemonReview, log: c.Layout.DaemonLog(), work: (*config.Config).ReviewWorkPaths,
		ticked: func(ctx context.Context, began time.Time) bool {
			t, err := daemonSys.reviewTick(ctx, c)
			return err == nil && t.Ended.After(began) && !slices.Contains(old, t.PID)
		}}
}

// factoryFirstTick is the factory daemon's: a tick of its tick.json that
// ended, written by a pid other than old (the daemon the install stopped).
func factoryFirstTick(c *Context, old int) firstTick {
	return firstTick{name: daemonFactory, log: c.Layout.FactoryLog(), work: (*config.Config).FactoryWorkPaths,
		ticked: func(_ context.Context, began time.Time) bool {
			rec, ok, err := daemonSys.factoryTick(c.Layout)
			return err == nil && ok && rec.Ended.After(began) && rec.PID != old
		}}
}

// awaitFirstTick waits for d's first tick after began, the moment the
// restart of cmd began, and returns cmd's exit status: 0 once it ticked,
// and when ctrl+c ends the wait (the restart is done); exitNoTick, with a
// warning on stderr, when none came within stall.FirstTickWait.
func awaitFirstTick(ctx context.Context, c *Context, cmd string, d firstTick, began time.Time) int {
	for waited := time.Duration(0); ; waited += daemonPollEvery {
		if d.ticked(ctx, began) {
			fmt.Fprintf(c.Stdout, "the new %s daemon ticked\n", d.name)
			return 0
		}
		if waited >= stall.FirstTickWait {
			break
		}
		if err := daemonSys.Sleep(ctx, daemonPollEvery); err != nil {
			fmt.Fprintf(c.Stdout, "stopped waiting for the new %s daemon's first tick; `magnum status` shows its last tick\n", d.name)
			return 0
		}
	}
	fmt.Fprintf(c.Stderr, "magnum %s: warning: the new daemon has not ticked in %ds\n", cmd, int(stall.FirstTickWait/time.Second))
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
// when it ended, and the pid of the daemon that wrote it (as its start
// recorded it).
type reviewTick struct {
	Ended time.Time
	PID   int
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

// readReviewTick is the review daemon's last tick, daemon.tick_ended and
// daemon.pid in its registry opened read-only (zero when there are none, or
// no registry).
func readReviewTick(ctx context.Context, c *Context) (reviewTick, error) {
	db, err := c.registryReadOnly()
	if db == nil || err != nil {
		return reviewTick{}, err
	}
	defer db.Close()
	rows := map[string]string{}
	readControlKV(ctx, db, rows)
	var t reviewTick
	if v, ok := rows[store.KVDaemonTickEnded]; ok {
		if t.Ended, err = store.ParseTime(v); err != nil {
			return reviewTick{}, err
		}
	}
	t.PID, _ = strconv.Atoi(rows[store.KVDaemonPid])
	return t, nil
}

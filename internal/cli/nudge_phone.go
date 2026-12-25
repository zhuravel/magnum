package cli

// What `magnum nudge run` sends to the phone through [herdr] urgent_push:
// what only you can end, and a daemon that stopped or stands still, which
// that daemon cannot say itself. The planner (nudge.PlanPush, nudge.Watch)
// says what and when; here each message is one checked try
// (notify.Alert), recorded in magnum's registry (store.WritePhoneTries).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
)

// pushPhone sends to the phone what pass p owes it, whatever holds the
// voice, one try of each message, all at once: the job may wait a minute for
// them, never a minute each. A try the shutdown cut short is not counted.
// Without a program it keeps no schedule, so setting the key sends at the
// next pass.
func (n *nudgeLoop) pushPhone(ctx context.Context, p nudge.Pass) {
	n.rec.Phone = n.phone != ""
	if n.phone == "" {
		n.rec.State.Pushes = nil
		return
	}
	pushes := nudge.PlanPush(n.set, &n.rec.State, p)
	results := make([]notify.PhoneResult, len(pushes))
	phone := notify.Notifier{Runner: n.run, Enabled: true, UrgentPush: n.phone}
	var wg sync.WaitGroup
	for i, u := range pushes {
		wg.Go(func() { results[i] = phone.Alert(ctx, u.Title, u.Message) })
	}
	wg.Wait()
	for i, u := range pushes {
		r := results[i]
		if r == notify.PhoneCut {
			continue
		}
		gaveUp := nudge.Pushed(&n.rec.State, u, p.Now, r == notify.PhoneAccepted)
		tries, keys := make([]store.PhoneTry, len(u.Alerts)), make([]string, len(u.Alerts))
		for j, a := range u.Alerts {
			tries[j], keys[j] = store.PhoneTry{Alert: a.Kind, Key: a.Key, Try: a.Try, Result: string(r)}, a.Key
		}
		if r == notify.PhoneAccepted {
			n.log.Info("nudge: pushed to the phone", "items", len(keys), "keys", keys)
		} else {
			n.log.Warn("nudge: a push to the phone failed", "keys", keys, "result", string(r), "gave_up", gaveUp)
		}
		if err := n.c.recordPhone(ctx, p.Now, tries, gaveUp); err != nil {
			n.warn(p.Now, "phone record", "nudge: the pushes to the phone are not recorded in magnum's registry", "err", execx.Redact(err.Error()))
		}
	}
}

// recordPhone writes tries of one message to the registry, opened without
// creating or migrating it.
func (c *Context) recordPhone(ctx context.Context, at time.Time, tries []store.PhoneTry, gaveUp bool) error {
	if len(c.Config.Nudge.NeedsCommand) > 0 {
		return nil // the registry is on the other machine: the log alone says it
	}
	return c.withRegistry(context.WithoutCancel(ctx), func(ctx context.Context, db *sql.DB) error {
		return store.WritePhoneTries(ctx, db, at, tries, gaveUp)
	})
}

// alarms are the daemons of this Mac that stopped or stand still at now;
// none without a phone, nor with [nudge] needs_command, whose daemons run
// on another machine.
func (n *nudgeLoop) alarms(ctx context.Context, now time.Time) []nudge.Alarm {
	if n.phone == "" || len(n.cfg.NeedsCommand) > 0 {
		n.rec.State.Down = nil
		return nil
	}
	look := nudgeSys.Daemons
	if look == nil {
		look = nudgeDaemons
	}
	return nudge.Watch(&n.rec.State, now, n.rec.At, look(ctx, n.c, now))
}

// nudgeDaemons is what a pass at now sees of the review and the factory
// daemon.
func nudgeDaemons(ctx context.Context, c *Context, now time.Time) []nudge.DaemonLook {
	return []nudge.DaemonLook{nudgeReviewLook(ctx, c, now), nudgeFactoryLook(ctx, c, now)}
}

// nudgeReviewLook reads the review daemon's pidfile and its ticks from the
// registry, read-only.
func nudgeReviewLook(ctx context.Context, c *Context, now time.Time) nudge.DaemonLook {
	l := nudge.DaemonLook{Daemon: needyou.DaemonReview}
	pid, err := daemonSys.DaemonPID(c.Layout)
	if err != nil {
		l.Unknown = true
		return l
	}
	l.Running = pid > 0 && !errors.Is(daemonSys.Kill(pid, 0), syscall.ESRCH)
	rows := map[string]string{}
	if db, err := c.registryReadOnly(); err == nil && db != nil {
		readControlKV(ctx, db, rows)
		db.Close()
	}
	began, ended := rowTime(rows, store.KVDaemonLastTick), rowTime(rows, store.KVDaemonTickEnded)
	for _, t := range []*time.Time{began, ended} {
		if t != nil && t.After(l.LastTick) {
			l.LastTick = *t
		}
	}
	if l.Running {
		l.Unknown = began == nil && rowTime(rows, store.KVDaemonStartedAt) == nil // a registry that does not read
		l.Ticking = !l.LastTick.IsZero() && now.Sub(l.LastTick) <= stall.After(reviewPoll(c.Config))
		l.Stalled = reviewStall(true, c.Config, now, nil, began, ended, rowTime(rows, store.KVDaemonStartedAt)) != nil
		return l
	}
	drain, draining := engine.ParseDrain(rows[engine.KVDaemonDraining])
	l.Excused = draining && nudgeDrainer(drain.PID) || nudgeRebooting(ctx, rows[engine.KVDaemonRebootDrain]) ||
		!nudgeJobLoaded(ctx, launchd.DefaultLabel)
	return l
}

// nudgeFactoryLook reads the factory daemon's pidfile and its tick.json.
func nudgeFactoryLook(ctx context.Context, c *Context, now time.Time) nudge.DaemonLook {
	l := nudge.DaemonLook{Daemon: needyou.DaemonFactory}
	pid := controlSys.FactoryAlive(c.Layout)
	l.Running = pid > 0
	rec, ok, err := factory.ReadTick(c.Layout)
	if ok && err == nil {
		l.LastTick = rec.At
		if rec.Ended.After(rec.At) {
			l.LastTick = rec.Ended
		}
	}
	if l.Running {
		l.Unknown = !ok || err != nil // a build that keeps no record, or one that does not read
		l.Ticking = rec.PID == pid && now.Sub(l.LastTick) <= stall.After(factory.Poll(c.Config))
		l.Stalled = factoryStall(c.Layout, pid, c.Config, now, nil) != nil
		return l
	}
	drain, _ := factory.ReadDrain(c.Layout)
	d, draining := factory.ParseDrain(drain)
	reboot, _ := factory.ReadRebootDrain(c.Layout)
	l.Excused = draining && nudgeDrainer(d.PID) || nudgeRebooting(ctx, reboot) || !nudgeJobLoaded(ctx, factory.LaunchLabel)
	return l
}

// nudgeDrainer reports whether pid, the command that drains a daemon for a
// restart, still runs: the restart is under way. One that is gone, or that
// the drain does not name, restarts nothing.
func nudgeDrainer(pid int) bool {
	alive := engine.DrainerAlive
	if nudgeSys.DrainerAlive != nil {
		alive = nudgeSys.DrainerAlive
	}
	return pid > 0 && alive(pid)
}

// nudgeRebooting reports whether record is a drain for a reboot (`magnum
// drain`) that the machine has not done yet: you are about to restart it.
// After the reboot the daemon should run again, whatever the record says.
func nudgeRebooting(ctx context.Context, record string) bool {
	d, ok := engine.ParseRebootDrain(record)
	if !ok {
		return false
	}
	boot, err := controlSys.Boot(ctx)
	return err != nil || !boot.Other(d.Boot)
}

// nudgeJobLoaded reports whether launchd knows the job label: `magnum
// daemon-stop` and an uninstall unload it, so a job that is not loaded was
// stopped by you (or never installed). An answer launchctl cannot give
// counts as loaded, since the daemon does not run. Off macOS systemd's admin
// decides what runs, so no daemon there is an alarm.
func nudgeJobLoaded(ctx context.Context, label string) bool {
	if daemonSys.underSystemd() {
		return false
	}
	st, err := launchd.Status(ctx, nudgeSys.runner(), daemonSys.UID(), label)
	return err != nil || st.Loaded()
}

// nudgeTestPhone sends the test message to the phone as a must-act alert and
// says how it ended: true when the server took it, which also ends a
// failure of the channel on record.
func nudgeTestPhone(ctx context.Context, c *Context, prog string) bool {
	phone := notify.Notifier{Runner: nudgeSys.runner(), Enabled: true, UrgentPush: prog}
	r := phone.Alert(ctx, "magnum nudge", nudgeTestText)
	if r == notify.PhoneCut {
		return false
	}
	_ = c.recordPhone(ctx, nudgeSys.now(), []store.PhoneTry{{Alert: needyou.AlertTest, Key: needyou.AlertTest, Try: 1, Result: string(r)}}, false)
	if r == notify.PhoneAccepted {
		return true
	}
	fmt.Fprintf(c.Stderr, "magnum nudge test: [herdr] urgent_push: %s\n", strings.ReplaceAll(string(r), "_", " "))
	return false
}

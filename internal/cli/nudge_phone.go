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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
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
// next pass. review says the pass read the review daemon's list: only then
// does the job claim the daemon's alerts (nudgeRecord.Phone).
func (n *nudgeLoop) pushPhone(ctx context.Context, p nudge.Pass, review bool) {
	n.rec.Phone = n.phone != "" && review
	if n.phone == "" {
		n.rec.State.Pushes = nil
		return
	}
	p.Heard = n.heard(ctx, p.Now)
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

// heard is when the phone's server took a message about each key in the last
// day, the daemons' messages too; nil when the registry does not say.
func (n *nudgeLoop) heard(ctx context.Context, now time.Time) map[string][]time.Time {
	heard, err := n.c.phoneHeard(ctx, now)
	if err != nil {
		n.warn(now, "phone heard", "nudge: magnum's record of the phone's messages is not read", "err", execx.Redact(err.Error()))
	}
	return heard
}

// phoneHeard is when the phone's server took a message about each key in the
// day before now, read from the registry opened read-only.
func (c *Context) phoneHeard(ctx context.Context, now time.Time) (map[string][]time.Time, error) {
	if len(c.Config.Nudge.NeedsCommand) > 0 {
		return nil, nil // the registry is on the other machine
	}
	db, err := c.registryReadOnly()
	if err != nil || db == nil {
		return nil, err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, completeTimeout)
	defer cancel()
	return store.PhoneHeard(ctx, db, now.Add(-nudge.PushDay))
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
	n.rec.Watches = false
	if n.phone == "" || len(n.cfg.NeedsCommand) > 0 {
		n.rec.State.Down = nil
		return nil
	}
	look := nudgeSys.Daemons
	if look == nil {
		look = nudgeDaemons
	}
	looks := look(ctx, n.c, now)
	n.rec.Watches = !slices.ContainsFunc(looks, func(l nudge.DaemonLook) bool { return l.Unknown })
	return nudge.Watch(&n.rec.State, now, n.rec.At, looks)
}

// nudgePollTimeout bounds one call of a daemon's poll (identity's GitHub
// client): a tick the Mac's sleep cut waits that long before the next one.
const nudgePollTimeout = 30 * time.Second

// nudgeDaemons is what a pass at now sees of the review and the factory
// daemon.
func nudgeDaemons(ctx context.Context, c *Context, now time.Time) []nudge.DaemonLook {
	return []nudge.DaemonLook{nudgeReviewLook(ctx, c, now), nudgeFactoryLook(ctx, c, now)}
}

// nudgeReviewLook reads the review daemon's pidfile and its ticks from the
// registry, read-only.
func nudgeReviewLook(ctx context.Context, c *Context, now time.Time) nudge.DaemonLook {
	l := nudge.DaemonLook{Daemon: needyou.DaemonReview, Chance: reviewPoll(c.Config) + nudgePollTimeout}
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
		nudgeStopped(ctx, c, l.Daemon, launchd.DefaultLabel, l.LastTick)
	return l
}

// nudgeFactoryLook reads the factory daemon's pidfile and its tick.json.
func nudgeFactoryLook(ctx context.Context, c *Context, now time.Time) nudge.DaemonLook {
	l := nudge.DaemonLook{Daemon: needyou.DaemonFactory, Chance: factory.Poll(c.Config) + nudgePollTimeout}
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
	l.Excused = draining && nudgeDrainer(d.PID) || nudgeRebooting(ctx, reboot) ||
		nudgeStopped(ctx, c, l.Daemon, factory.LaunchLabel, l.LastTick)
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

// nudgeStopped reports whether the daemon, which does not run, was stopped
// by you or never installed. launchd not knowing its job label proves
// neither: an install that failed or was killed between unloading and
// loading it leaves the same. So your stop is the mark that `magnum
// daemon-stop` and the uninstalls write (markStopped), and never installed
// is no plist and no tick on record. An answer launchctl cannot give counts
// as loaded. Off macOS systemd's admin decides what runs, so no daemon there
// is an alarm.
func nudgeStopped(ctx context.Context, c *Context, daemon, label string, lastTick time.Time) bool {
	if daemonSys.underSystemd() {
		return true
	}
	if st, err := launchd.Status(ctx, nudgeSys.runner(), daemonSys.UID(), label); err != nil || st.Loaded() {
		return false
	}
	if fsx.Exists(c.Layout.DaemonStopped(daemon)) {
		return true
	}
	home, err := daemonSys.UserHome()
	return err == nil && lastTick.IsZero() && !fsx.Exists(launchd.AgentPath(home, label))
}

// markStopped records that you stopped the daemon (needyou.DaemonReview or
// needyou.DaemonFactory), so its silence is no alarm, until a command loads
// its job again (unmarkStopped).
func markStopped(c *Context, daemon string) {
	path := c.Layout.DaemonStopped(daemon)
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = fsx.WriteFileAtomic(path, []byte(store.FormatTime(time.Now())+"\n"), 0o600)
	}
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum: warning: your stop is not recorded, so the nudges may say that the %s daemon stopped: %v\n", daemon, err)
	}
}

// unmarkStopped removes markStopped's record, right before an install or a
// reload unloads the job to load it: from then on the daemon is to run. A
// start of the daemon by hand keeps the record, so its end is no alarm.
func unmarkStopped(c *Context, daemon string) { _ = os.Remove(c.Layout.DaemonStopped(daemon)) }

// nudgeTestPhone sends the test message to the phone as a must-act alert and
// says how it ended: true when the server took it and the registry has that,
// which also ends a failure of the channel on record.
func nudgeTestPhone(ctx context.Context, c *Context, prog string) bool {
	phone := notify.Notifier{Runner: nudgeSys.runner(), Enabled: true, UrgentPush: prog}
	r := phone.Alert(ctx, "magnum nudge", nudgeTestText)
	if r == notify.PhoneCut {
		return false
	}
	err := c.recordPhone(ctx, nudgeSys.now(), []store.PhoneTry{{Alert: needyou.AlertTest, Key: needyou.AlertTest, Try: 1, Result: string(r)}}, false)
	if r == notify.PhoneAccepted {
		if err != nil {
			fmt.Fprintf(c.Stderr, "magnum nudge test: sent a marked message to the phone, and its server took it, but magnum could not record that: %s\n"+
				"fix: run the test again; until its result is recorded, magnum needs still lists an earlier failure of the phone\n", execx.Redact(err.Error()))
		}
		return err == nil
	}
	fmt.Fprintf(c.Stderr, "magnum nudge test: [herdr] urgent_push: %s\n", strings.ReplaceAll(string(r), "_", " "))
	return false
}

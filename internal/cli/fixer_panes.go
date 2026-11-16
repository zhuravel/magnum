package cli

// A PR's fixer at work, as the board's fix cell and `magnum status`' card
// show it (DECISIONS "The board says fixing while a PR's fixer pane
// works"): the fixer's pane of a PR may work on a prompt no loop sent, a
// person's typed into it after the loop ended needing them, and the cell
// says "fixing" then as it does while a loop's fixer works. The signal is
// the fixer session's own status as the observe pass of the daemon that
// owns the session records it (sessions.agent_status of the PR's open
// session of the fixer role: magnum's registry for a PR magnum fixes, the
// factory's agents store for a PR the factory fixes), held while that
// daemon still looks: agent_status_at moves only when the status changes,
// so a fixer that worked for an hour has an hour-old one, and what bounds
// the status is the daemon's own clock, magnum's last tick (its observe
// pass runs in every tick) under [daemon] poll_interval, the factory's last
// look (look.json, once a tick) under [factory] poll, within
// fixwork.OpenStalePolls of them, as a verdict's reader bounds a verdict. A
// daemon that stopped leaves its last "working" behind, which then says
// nothing. One refresh reads magnum's live sessions once and opens the
// factory's agents store once, read only and never migrated, for the PRs
// the factory fixes alone; no herdr call.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// daemonClock is what says whether a daemon still looks: the start of its
// last pass (magnum's last tick, the factory's last look; zero for none)
// and its poll.
type daemonClock struct {
	at   time.Time
	poll time.Duration
}

// looks reports whether c's daemon passed within fixwork.OpenStalePolls of
// its polls before now, so what it recorded still holds; a clock with no
// pass never looks.
func (c daemonClock) looks(now time.Time) bool {
	return now.Sub(c.at) <= fixwork.OpenStalePolls*c.poll
}

// magnumClock is magnum's daemon's clock: its last tick (lastTick, as
// store.KVDaemonLastTick holds it) under [daemon] poll_interval.
func magnumClock(cfg *config.Config, lastTick time.Time) daemonClock {
	c := daemonClock{at: lastTick}
	if cfg != nil {
		c.poll = cfg.Daemon.PollInterval.Duration
	}
	return c
}

// factoryClock is the factory daemon's clock in layout l: its last look
// (look.json) under [factory] poll (factory.LastLook).
func factoryClock(l paths.Layout, cfg *config.Config) daemonClock {
	at, poll := factory.LastLook(l, cfg)
	return daemonClock{at: at, poll: poll}
}

// fixerPanes are the panes at work of one refresh: by magnum's PR id, the
// roles of its open sessions at work in magnum's registry, and, by the
// factory's pr_work id, those of the open sessions at work on the owner
// rows of the factory's PR work in its agents store.
type fixerPanes struct {
	magnum, factory map[int64]map[string]bool
}

// readLiveSessions reads the open sessions of a store (store.LiveSessions:
// starting or live; a parked, lost or closed one has no pane at work); a
// variable, so that a test counts the reads one refresh makes.
var readLiveSessions = func(ctx context.Context, st *store.Store) ([]store.Session, error) { return st.LiveSessions(ctx) }

// openFactoryAgents opens the factory's agents store of layout l
// (Layout.FactoryAgentsDB, magnum's schema) read only, never made and
// never migrated, as the factory screen's read of magnum's registry opens
// it: nil, with no error, while it does not exist; an error for a file
// that is no database or a store at another schema than this build's. A
// variable, so that a test counts the opens one refresh makes.
var openFactoryAgents = func(l paths.Layout) (*store.Store, error) {
	path := l.FactoryAgentsDB()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return store.OpenWith(path, store.Options{QueryOnly: true, BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("the factory's agents store is at schema %d and this build reads %d", from, to)
	}})
}

// readFixerPanes reads the panes at work of one refresh: magnum's open
// sessions in st, once, while magnum's daemon looks (mc), and the
// factory's in its agents store of layout l, opened once, while the
// factory's look holds (owners.look, read only when the factory has work
// of a PR of the refresh). What does not read gives no pane at work: the
// rows then say what the rest of their state says.
func readFixerPanes(ctx context.Context, st *store.Store, l paths.Layout, owners fixOwners, mc daemonClock, now time.Time) fixerPanes {
	var p fixerPanes
	if st != nil && mc.looks(now) {
		if ss, err := readLiveSessions(ctx, st); err == nil {
			p.magnum = atWork(ss, func(s store.Session) (int64, bool) { return s.PRID, true })
		}
	}
	if owners.look.looks(now) {
		p.factory = readFactoryFixers(ctx, l)
	}
	return p
}

// readFactoryFixers reads the factory's open sessions at work on the owner
// rows of its PR work (each named by its node id, runtime.FixNode of its
// pr_work id, apart from the tasks' rows), by pr_work id, from its agents
// store of layout l, opened once: its open sessions in one read, and the
// row of each one at work; none when the store does not exist or does not
// read.
func readFactoryFixers(ctx context.Context, l paths.Layout) map[int64]map[string]bool {
	as, err := openFactoryAgents(l)
	if err != nil || as == nil {
		return nil
	}
	defer as.Close()
	ss, err := as.LiveSessions(ctx)
	if err != nil {
		return nil
	}
	work := map[int64]int64{} // owner row id → pr_work id
	return atWork(ss, func(s store.Session) (int64, bool) {
		if id, ok := work[s.PRID]; ok {
			return id, true
		}
		pr, err := as.PRByID(ctx, s.PRID)
		if err != nil {
			return 0, false
		}
		id, ok := runtime.FixWorkOf(pr.NodeID)
		if ok {
			work[s.PRID] = id
		}
		return id, ok
	})
}

// atWork are the roles of the sessions of ss whose agent works (herdr's
// working, as the observe pass recorded it), by the key of each (key: a
// session it gives none is left out); key is asked of those at work alone.
func atWork(ss []store.Session, key func(store.Session) (int64, bool)) map[int64]map[string]bool {
	out := map[int64]map[string]bool{}
	for _, s := range ss {
		if store.Deref(s.AgentStatus) != string(herdr.StatusWorking) {
			continue
		}
		k, ok := key(s)
		if !ok {
			continue
		}
		if out[k] == nil {
			out[k] = map[string]bool{}
		}
		out[k][s.Role] = true
	}
	return out
}

// byMagnum reports whether magnum's fixer of PR id works: its open session
// of role, the fixer role the config names for the PR's watch
// (magnumFixer), is at work. A review role at work is a review, never the
// fixer.
func (p fixerPanes) byMagnum(id int64, role string) bool { return p.magnum[id][role] }

// byFactory reports whether the factory's fixer of the PR of PR work id
// works: its open session of role (config.FactoryFixerFor) on the work's
// owner row is at work.
func (p fixerPanes) byFactory(work int64, role string) bool { return p.factory[work][role] }

// fixerAtWork is the board's state cell of a PR whose fixer of role works
// with no loop at work (a prompt of yours): "fixing · claude-fix", as a
// loop's fixer at work says "fixing 1/3 · claude-fix".
func fixerAtWork(role string) string { return "fixing · " + role }

// magnumFixer is magnum's fixer role of repo's PRs (config.FixRoleFor of
// its watch): the role whose pane says "fixing" while it works; "" when
// the config names none, which no session has.
func magnumFixer(cfg *config.Config, repo string) string {
	if cfg == nil {
		return ""
	}
	r, ok := cfg.FixRoleFor(cfg.WatchFor(repo))
	if !ok {
		return ""
	}
	return r.Name
}

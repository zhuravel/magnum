package cli

// Who fixes a PR, as the CLI's readers show its fix loop (DECISIONS "The
// screens read the factory's fix loop of a PR it fixes"): the board's rows,
// `magnum status` and its dashboard read the factory's loop of a PR whose
// owner row names the factory (its phase, cycle and cap, your opt-out of
// its fixes, its fixer and the merge it holds for your y), and magnum's
// rows of every other PR. One refresh reads every owner row once and the
// factory's registry once, for the PRs it fixes alone (fixOwnersOf). The
// readers change no action: until the CLI's fix commands reach the
// factory, the keys they offer on such a PR still go to magnum, which
// refuses them in its own words.

import (
	"context"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// readFactoryLoops reads the factory's fix loops of the PRs it fixes
// (factoryread.ReadFixLoops); a variable, so that a test counts the reads
// one refresh makes.
var readFactoryLoops = factoryread.ReadFixLoops

// fixPR is a PR as fixOwnersOf reads who fixes it: magnum's id of it, its
// repository (owner/name) and its number.
type fixPR struct {
	id     int64
	repo   string
	number int
}

// fixOwners are who fixes each PR of one refresh, and the factory's loops
// of those it fixes: owned (by magnum's id) are the PRs whose owner rows a
// reader takes as the factory's (fixwork.FactoryFixed), loops their loops
// in the factory's registry, and err why that registry could not be read
// (each such PR then says so, never magnum's rows of it). look is the
// factory's clock (its last look under its poll, fixer_panes.go), which
// its verdicts and its fixers' statuses are read by, read with the loops
// when the factory has work of a PR of the refresh; zero (a clock that
// never looks) otherwise.
type fixOwners struct {
	owned map[int64]bool
	loops *factoryread.FixLoops
	err   error
	look  daemonClock
}

// fixOwnersOf reads who fixes each of prs: every owner row of st in one
// read (a registry that cannot say leaves every PR magnum's, as a PR whose
// row does not parse is: fixwork.FactoryFixes), then the factory's loops of
// the PRs it fixes in one read of its registry in layout l
// (readFactoryLoops), none when it fixes none of them, and, when it has
// work of one of them, its clock under cfg (factoryClock).
func fixOwnersOf(ctx context.Context, st *store.Store, l paths.Layout, cfg *config.Config, prs []fixPR) fixOwners {
	var o fixOwners
	if st == nil {
		return o
	}
	vals, err := st.KVValues(ctx, fixwork.KVPRFixOwnerGlob)
	if err != nil {
		return o
	}
	o.owned = fixwork.FactoryFixed(vals)
	var asked []factoryread.PR
	for _, p := range prs {
		if o.owned[p.id] {
			asked = append(asked, factoryread.PR{Repo: p.repo, Number: p.number})
		}
	}
	if len(asked) > 0 {
		o.loops, o.err = readFactoryLoops(ctx, l, asked)
	}
	if o.loops.Len() > 0 {
		o.look = factoryClock(l, cfg)
	}
	return o
}

// of is who fixes PR id (number of repo): factory reports whether the
// factory does, with its loop there (the zero loop when it has no work of
// the PR) and, when the factory's registry or its record of the loop cannot
// be read, the words that say so (unread).
func (o fixOwners) of(id int64, repo string, number int) (loop factoryread.FixLoop, factory bool, unread string) {
	if !o.owned[id] {
		return factoryread.FixLoop{}, false, ""
	}
	if o.err != nil {
		return factoryread.FixLoop{}, true, factoryread.Unreadable(o.err)
	}
	loop, _ = o.loops.Of(repo, number)
	return loop, true, loop.Unread
}

// factoryFixer is the factory's fixer of repo's PRs (config.FactoryFixerFor
// of its watch): its role's name and the login it pushes and replies as;
// "" for what the config does not say.
func factoryFixer(cfg *config.Config, repo string) (role, login string) {
	if cfg == nil {
		return "", ""
	}
	r, ok := cfg.FactoryFixerFor(cfg.WatchFor(repo))
	if !ok {
		return "", ""
	}
	if id := cfg.IdentityByName(r.Identity); id != nil {
		login = id.Login
	}
	return r.Name, login
}

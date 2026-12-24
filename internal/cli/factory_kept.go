package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
)

// The commits the factory kept of the PRs it fixes, as `magnum factory
// status` lists them (DECISIONS "A stop names the commit it kept").

// factoryKeptCommits are the commits the factory kept of the PRs it fixes
// and has not pruned, one line each, from the look's ledger in the
// factory's registry (read only; fixwork.Ledger.Kept, which the factory
// holds to the clone's refs: a record goes once its ref is gone or the PR's
// head holds the commit): "example/shop#7: 1 commit on no remote as
// refs/magnum/factory-kept/7/<sha>: `git -C ~/Projects/shop cherry-pick
// <sha>` takes it" (for a merge, `git merge <sha>` on the PR's branch). A
// registry that cannot be read names none.
func factoryKeptCommits(c *Context) []string {
	if !fsx.Exists(c.Layout.FactoryDB()) {
		return nil
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		return nil
	}
	defer reg.Close()
	ws, err := reg.PRWorkIn(context.Background(), registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		return nil
	}
	var out []string
	for _, w := range ws {
		for _, k := range w.Ledger.Kept {
			out = append(out, fmt.Sprintf("%s#%d: %s", w.Repo, w.Number, k.Line(keptClone(k.Clone))))
		}
	}
	return out
}

// keptClone is a main clone's path as the git command of a kept commit names
// it on your screen: ~/… for a clone under your home whose path a shell
// takes as it is (the shell expands the ~ only outside quotes), and the
// path quoted for a shell otherwise.
func keptClone(path string) string {
	if short := inspTilde(path); short != path {
		if rest := strings.TrimPrefix(short, "~"); execx.ShellQuote(rest) == rest {
			return short
		}
	}
	return execx.ShellQuote(path)
}

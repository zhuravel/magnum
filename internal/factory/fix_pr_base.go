package factory

// The base of a PR as an agent of its fix work needs it (DECISIONS "An
// agent of the factory compares the project config with its own repository's
// base"): the PR's base branch and its repository's default branch, which
// magnum's registry has. Every PR's fix row is of one repository row of the agents
// store, factory-fix/fix, whose default branch can be only one.

import (
	"context"
	"log/slog"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// PRBase answers the base branch of PR number of repo (owner/name) and its
// repository's default branch, "" for each it does not know.
type PRBase = func(ctx context.Context, repo string, number int) (base, def string)

// PRBaseOf is PRBase from magnum's registry (MagnumFixes.FixPR), which the
// runtime (runtime.Deps.PRBase) and the copies (NewCopies) take; a read
// that fails is logged to log and answers "" for both, as a PR magnum does
// not have.
func PRBaseOf(fixes MagnumFixes, log *slog.Logger) PRBase {
	return func(ctx context.Context, repo string, number int) (base, def string) {
		pr, err := fixes.FixPR(ctx, PRRef{Repo: repo, Number: number})
		if err != nil {
			log.Warn("read a PR's base in magnum's registry", "repo", repo, "pr", number, "err", err)
			return "", ""
		}
		return pr.BaseRef, pr.DefaultBranch
	}
}

// fixBase is the base branch of PR work w for its owner row, nil when
// nothing says it, which keeps the row's.
func (c *copySet) fixBase(ctx context.Context, w registry.PRWork) *string {
	if c.prBase == nil {
		return nil
	}
	if base, _ := c.prBase(ctx, w.Repo, w.Number); base != "" {
		return &base
	}
	return nil
}

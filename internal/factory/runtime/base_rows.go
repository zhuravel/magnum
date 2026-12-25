package runtime

import (
	"context"

	"github.com/zhuravel/magnum/internal/store"
)

// defaultBranch is the default branch of the repository that owner row pr
// stands for (agents.Deps.DefaultBranch), which an agent's start compares
// the checkout's project config with: a repository row of the agents store
// is shared by every PR's fix row, and by the tasks of two owners'
// repositories of one name, so its own default branch can be another
// repository's. A task's is the base its row carries (owner), a PR's fix
// work's what magnum's registry has (Deps.PRBase); "" for any other row,
// and one nothing can say, which keeps the repository row's.
func (r *Runtime) defaultBranch(ctx context.Context, pr store.PR) string {
	if _, ok := OwnerTask(pr.NodeID); ok {
		return store.Deref(pr.BaseRef)
	}
	id, ok := FixWorkOf(pr.NodeID)
	if !ok || r.d.PRBase == nil {
		return ""
	}
	w, err := r.reg.PRWorkByID(ctx, id)
	if err != nil {
		r.log.Warn("read the PR of a fix row for its repository's default branch", "work", id, "err", err)
		return ""
	}
	_, def := r.d.PRBase(ctx, w.Repo, w.Number)
	return def
}

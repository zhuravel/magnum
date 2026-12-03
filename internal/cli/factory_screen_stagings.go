package cli

// The staging envs the factory screen flags: those that take pushes but
// record no deployment (stalledEnvs), read from the review daemon's record
// of its once-a-minute staging read, with no read of GitHub of the
// screen's own. The rows' staging cells are the factory's
// (factory.ScreenData, staging_cells.go there): the CLI adds nothing to
// them.

import (
	"context"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// stalledEnvs are the staging envs of cfg's staging repositories that, as
// the review daemon's last read of them says (engine.KVStagingEnvs), have
// recorded no deployment for over a day while their branch took pushes
// since (engine.StagingEnvRead.Stalled), at now; none without a record.
func stalledEnvs(ctx context.Context, st *store.Store, cfg *config.Config, now time.Time) []tui.StalledEnv {
	if st == nil || len(engine.StagingRepos(cfg)) == 0 {
		return nil
	}
	v, ok, err := st.GetKV(ctx, engine.KVStagingEnvs)
	if err != nil || !ok {
		return nil
	}
	var out []tui.StalledEnv
	for _, r := range engine.ParseStagingEnvs(v) {
		if r.Stalled(now) {
			out = append(out, tui.StalledEnv{Repo: r.Repo, Env: r.Env, Since: r.DeployedAt, FirstPushAt: r.FirstPushAt, PushedAt: r.TipAt})
		}
	}
	return out
}

package cli

// What the factory screen's staging cells take from magnum's records
// besides the staging read (prFacts): a deploy of the row's PR that runs
// or that ended pushed but unconfirmed (deployCells), and the staging envs
// that take pushes but record no deployment (stalledEnvs), read from the
// review daemon's record of its once-a-minute staging read: no read of
// GitHub of the screen's own.

import (
	"context"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// deployCells is cells, a row's staging cells, with what its PR's staging
// deploys ds say of head, the PR's head: an env a deploy of head runs on
// says deploying where the staging read has not seen the push yet
// (outdated, none, unknown); one whose newest ended deploy of head is done
// with no deployment that confirms it (the confirm step gave up: pushed,
// not confirmed) says unconfirmed where the read says deploying, since no
// deployment is on its way. Every other cell stays as the read says it.
func deployCells(cells []tui.StagingCell, ds []tui.StagingDeploy, head string) []tui.StagingCell {
	if head == "" || len(ds) == 0 || len(cells) == 0 {
		return cells
	}
	out := slices.Clone(cells)
	for i, c := range out {
		live, newest := false, -1
		for j, d := range ds {
			switch {
			case d.Env != c.Name || d.Head != head:
			case d.Live:
				live = true
			case newest < 0 || d.At.After(ds[newest].At):
				newest = j
			}
		}
		switch {
		case live && (c.State == "outdated" || c.State == "none" || c.State == "unknown" || c.State == ""):
			out[i].State, out[i].Seen = "deploying", time.Time{}
		case !live && newest >= 0 && ds[newest].State == "done" && ds[newest].Unconfirmed && c.State == "deploying":
			out[i].State, out[i].Seen = "unconfirmed", ds[newest].At
		}
	}
	return out
}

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

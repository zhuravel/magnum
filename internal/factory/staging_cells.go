package factory

// The staging cells of a PR's row on home, a published task's and your own
// alike, come from one source: the review daemon's staging record of the PR
// (PRState.Stagings: kv pr.<id>.staging as engine.StagingShown shows it,
// every env unknown, with why, for a record of another head, none, or one
// magnum's daemon no longer keeps current). Each cell carries the env's
// facts (tui.StagingCell.Facts), which the painter says in internal/waits'
// words, with what the screen adds: whether a deploy of the head runs there
// (PRState.DeployingEnvs), the migrations the PR itself changes (its head's
// paths, PRState.Files) and whether the PR is on another env. A task whose
// PR magnum does not watch, has not read, or whose read failed has every
// env of its repository unknown, saying which. The factory daemon's own
// staging.json no longer feeds a row (its writer stays, for the PR's status
// file and staging QA); nothing here runs git or reads GitHub.

import (
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// The why of an env a published task's row cannot read from magnum's
// record: the PR's repository is in no watch of magnum's (it keeps no
// record), magnum's registry has no row of the PR yet, or the read of the
// registry failed. stagingNotRead is StagingShown's own word for no record.
const (
	stagingUnwatched = "magnum does not watch #%d"
	stagingUnfound   = "magnum has not read #%d yet"
	stagingUnread    = "magnum's registry could not be read"
	stagingNotRead   = "not read yet"
)

// taskCells are the staging cells of published task PR ref as magnum's
// registry tells it (st; read false when that read failed): none in a
// repository without staging envs in cfg; each env unknown when the read
// failed, the PR's repository is in no watch, or magnum has no row of it;
// else its record's (recordCells), each env not read yet without one.
func taskCells(cfg *config.Config, ref PRRef, st PRState, read bool) []tui.StagingCell {
	switch {
	case len(cfg.Stagings(ref.Repo)) == 0:
		return nil
	case !read:
		return unknownCells(cfg, ref.Repo, stagingUnread)
	case !st.Watched:
		return unknownCells(cfg, ref.Repo, fmt.Sprintf(stagingUnwatched, ref.Number))
	case !st.Found:
		return unknownCells(cfg, ref.Repo, fmt.Sprintf(stagingUnfound, ref.Number))
	}
	if cells := recordCells(st); cells != nil {
		return cells
	}
	return unknownCells(cfg, ref.Repo, stagingNotRead)
}

// unknownCells are repo's staging envs in cfg's order, each unknown for
// why.
func unknownCells(cfg *config.Config, repo, why string) []tui.StagingCell {
	var out []tui.StagingCell
	for _, s := range cfg.Stagings(repo) {
		out = append(out, tui.StagingCell{Name: s.Name, State: string(staging.StateUnknown),
			Facts: &waits.EnvFacts{State: waits.StateUnknown, Why: why}})
	}
	return out
}

// recordCells are PR st's staging cells from the review daemon's record of
// it (st.Stagings), one per env in its order: the state in the painter's
// words (stagingState), staging's words for an outdated one whose env ran
// the head's migrations (tui.StagingCell.Ran), and its facts (envFacts)
// with a live deploy of the head there (st.DeployingEnvs), the PR's own
// migrations (those among st.Files; not read without the list) and
// whether the PR is on another env. None without a record.
func recordCells(st PRState) []tui.StagingCell {
	if len(st.Stagings) == 0 {
		return nil
	}
	envs := engine.StagingStatusesOf(st.Stagings)
	own, _ := staging.DeployBeforeMerge(st.Files, nil)
	out := make([]tui.StagingCell, len(envs))
	for i, e := range envs {
		out[i] = tui.StagingCell{Name: e.Env.Name, State: stagingState(e)}
		if e.State == staging.StateOutdated {
			out[i].Ran = staging.RanWords(e.InTip, e.Behind, e.Ran)
		}
		f := envFacts(st.Stagings[i], e.State)
		f.HeadDeploying = slices.Contains(st.DeployingEnvs, e.Env.Name)
		f.PROwnMigrations, f.OwnRead = slices.Clone(own), st.Files != nil
		f.OnAnother = slices.ContainsFunc(envs, func(o staging.EnvStatus) bool {
			return o.Env.Name != e.Env.Name && (o.State == staging.StateLatest || o.State == staging.StatePushed || o.State == staging.StateOutdated)
		})
		out[i].Facts = &f
	}
	return out
}

// envFacts are the facts the review daemon's record e keeps of an env
// (the time of its last good read included), its state state (as
// engine.StagingStatusesOf reads it: a word this build does not know is
// unknown), as internal/waits takes them; copies, so no cell shares a
// slice with the record.
func envFacts(e engine.StagingEnv, state staging.State) waits.EnvFacts {
	return waits.EnvFacts{State: string(state), Detail: e.Detail, Holds: e.InTip, Behind: e.Behind,
		After: slices.Clone(e.After), AfterN: e.AfterN, AfterMigrations: slices.Clone(e.AfterMigrations), AfterRead: e.AfterRead,
		Live: e.Live, Ran: e.Ran, By: e.By, ByAt: e.ByAt, DeployedAt: e.DeployedAt, PushedAt: e.PushedAt,
		Auto: e.Auto, AutoWhy: e.AutoWhy, AutoMigrations: slices.Clone(e.AutoMigrations), LastClass: e.LastClass, LastWhy: e.LastWhy,
		Why: e.Why, ReadAt: e.ReadAt}
}

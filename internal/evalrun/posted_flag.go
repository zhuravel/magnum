package evalrun

// The replay of a posted case whose PR is flagged: magnum's rounds go on
// with such a PR without Codex (the watch's judge_fallback in the judge's
// place: engine.FlaggedRoles), so `magnum eval run` (Options.WithoutCodex)
// replays its case with the same roles, and refuses it as before when they
// would still run a Codex role.

import (
	"context"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
)

// noCodex is how a posted case of a flagged PR replays (flaggedReplay): with
// the roles magnum's rounds of the PR run, none of which runs on Codex.
type noCodex struct {
	roles   []string // their names, the case's watch's roles list
	judge   string   // the judge among them
	why     string   // why the PR counts as flagged
	refusal string   // the refusal of a replay that may not go without Codex (Refused)
}

// watch is w running the roles of nc alone.
func (nc *noCodex) watch(w *config.Watch) *config.Watch {
	out := *w
	out.Roles = slices.Clone(nc.roles)
	return &out
}

// flaggedReplay is how posted case ec replays when its PR is flagged, or
// why it is not replayed (flagged: the runs root's eval.FlaggedFile); nil
// and "" for a PR that is not, which replays as configured. A PR counts as
// flagged when the live registry holds a Codex flag for it (prFlag) or an
// earlier replay of it was refused (eval.FlaggedCase), which goes as the
// flag a refusal by Codex would set (the watch's judge_fallback in the
// judge's place). Its case replays with the roles magnum's rounds of the PR
// run under d's config (engine.FlaggedRoles), when the flag names a
// fallback judge and none of those roles, as the round's watch names them,
// runs on Codex (codexRoles); otherwise it is refused as before, with the
// earlier refusal, else the flag's sentence, and so is a case whose PR no
// watch covers. A registry that cannot say whether the PR is flagged
// refuses the case too.
func flaggedReplay(ctx context.Context, d Deps, ec eval.Case, flagged map[string]eval.Flagged) (*noCodex, string) {
	rec, recorded := eval.FlaggedCase(flagged, ec)
	live, isLive, err := prFlag(ctx, d, ec.Owner, ec.Repo, ec.Number)
	nc := &noCodex{}
	switch {
	case recorded:
		nc.refusal = rec.Refusal()
		nc.why = "an earlier replay of " + ec.PR + " was refused (run " + rec.Run + ")"
	case err != nil:
		return nil, flagUnread(ec, err)
	case isLive:
		nc.refusal = live.Sentence(ec.PR)
	default:
		return nil, ""
	}
	if err != nil {
		return nil, nc.refusal // a flag that cannot be read counts
	}
	cfg := d.Config
	if cfg == nil {
		return nil, nc.refusal
	}
	w := cfg.WatchFor(ec.Owner + "/" + ec.Repo)
	if w == nil {
		return nil, nc.refusal
	}
	f := live
	if isLive {
		nc.why = ec.PR + " is flagged for " + live.Who()
	} else {
		f = engine.CodexFlag{Kind: config.KindCodex}
		if fb, ok := cfg.JudgeFallbackFor(w); ok {
			f.Fallback = fb.Name
		}
	}
	roles, ok := engine.FlaggedRoles(cfg, w, f)
	if !ok {
		return nil, nc.refusal // no fallback judge: magnum holds the PR
	}
	for _, r := range roles {
		nc.roles = append(nc.roles, r.Name)
	}
	var run []string // what the round runs: the watch's roles list as RolesFor reads it
	for _, r := range cfg.RolesFor(nc.watch(w)) {
		run = append(run, r.Name)
		if r.Judge {
			nc.judge = r.Name
		}
	}
	if len(codexRoles(cfg, run)) > 0 {
		return nil, nc.refusal
	}
	return nc, ""
}

// ReplayInputs are the inputs a replay of posted case ec records now with
// d's config, as `magnum eval run` replays it (Options.WithoutCodex), which
// eval.Baselines matches its stored replays on (eval.CaseInputs): Inputs, or,
// for a case of a flagged PR that replays without Codex, its own
// (noCodexInputs), which no replay with Codex has.
func ReplayInputs(ctx context.Context, d Deps, ec eval.Case) string {
	nc, _ := refusal(ctx, d, ec, true)
	if nc == nil {
		return Inputs(d.Config)
	}
	return noCodexInputs(d.Config, nc.watch(d.Config.WatchFor(ec.Owner+"/"+ec.Repo)))
}

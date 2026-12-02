package engine

// The review daemon deploys your own PRs to their stagings by itself (the
// operator's decisions of 2026-11-26 and 2026-12-02: magnum deploys a head
// by itself only when its merge adds no migration; one that adds a
// migration still needs E and y). [staging] auto_deploy, on by default,
// turns it off. Each tick's staging pass (tellStagings) decides it for each
// of your open PRs right after it told the PR's status, and writes what it
// does into that same record (StagingEnv.Auto and AutoWhy):
//
//   - Keep current: every env whose status is outdated (an older head of
//     the PR is in its history) gets the new head.
//   - First deploy: a PR on no env at all goes to the first env of its
//     repository's [[factory.repo.staging]] entries, in config order,
//     alone; the others only by keeping current (an env you deployed it to
//     by hand).
//   - Only a settled head (stagingAutoWait): the PR is yours (ownPR, the
//     rule E applies), open, not a draft, its head can deploy
//     (StagingNeverDeploys), its CI passed at the head (a check passed and
//     none fails or runs, as magnum reads them), no fix loop works on it
//     (magnum's, the factory's, or one held to start), and no staging
//     effect of it is queued or running. While the default branch's CI
//     runs at its tip in the mirror (masterCIRunning: a production deploy
//     may be building, and every staging build on the shared Jenkins slows
//     it) the plan waits: nobody is there to weigh that warning.
//   - Never a migration: the target envs are planned first, and only those
//     whose merge takes (clean, or a conflict the resolver merges, as for
//     E), adds no migration, changes none it does not add (an edit of a
//     migration that ran there, which would never run again) and changes no
//     .github/workflows are deployed, by staging.ByAuto with a Seen that
//     names each env and nothing else, so stagingPlanRefusal stays the last
//     guard. An env left out is recorded for that head
//     (kvPRStagingAuto): it is not planned again at that head, and its E
//     stays yours, the record saying why.
//   - Once per head and env: an env where a deploy of the head ended
//     failed, stopped for you or cancelled, whoever started it, is left to
//     you at that head; a new head starts over.
//   - Not a flood: an env where an automatic effect of any PR is queued or
//     running takes no other; one plan per repository at a time, off the
//     tick, on the staging goroutines the daemon's stop waits for.
//
// The board and the factory screen read the record: a PR one of whose envs
// reads StagingAutoDeploys is deploying, a wait on others, never E in needs
// you. The pass runs after the poll and before the look in the tick, so the
// look's verdict that leaves the merge to you is never written before the
// mark that says magnum deploys the head.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The words of StagingEnv.Auto.
const (
	// StagingAutoDeploys: magnum deploys the PR's head to the env by itself.
	StagingAutoDeploys = "deploys"
	// StagingAutoLeft: magnum leaves the env to you at this head
	// (StagingEnv.AutoWhy says why).
	StagingAutoLeft = "left"
)

const (
	// stagingAutoTimeout bounds one automatic deploy's plan and start, as
	// a deploy you ask for is bounded.
	stagingAutoTimeout = StagingDeployWait
	// stagingAutoMasterWait is how long a repository's automatic deploys
	// wait before they look at its default branch's CI again.
	stagingAutoMasterWait = 2 * time.Minute
)

// kvStagingAutos matches every kvPRStagingAuto in one KVValues read.
const kvStagingAutos = "pr.*.staging_auto"

// kvPRStagingAuto holds the envs magnum's own deploy left to you at a head
// of the PR (stagingAutoRecord as JSON), written once its plan said so,
// dropped once the PR is no longer open; a record of an older head counts
// for nothing.
func kvPRStagingAuto(prID int64) string { return fmt.Sprintf("pr.%d.staging_auto", prID) }

// stagingAutoRecord is a PR's kvPRStagingAuto: the head and, by env, why
// magnum left the env to you at it.
type stagingAutoRecord struct {
	Head string            `json:"head"`
	Left map[string]string `json:"left"`
}

// parseStagingAutoRecord reads a kvPRStagingAuto value; false when it
// cannot be read or names no head.
func parseStagingAutoRecord(v string) (stagingAutoRecord, bool) {
	var r stagingAutoRecord
	if v == "" || json.Unmarshal([]byte(v), &r) != nil || r.Head == "" {
		return stagingAutoRecord{}, false
	}
	return r, true
}

// StagingAutoDeploying reports whether magnum deploys the head by itself on
// one of shown's envs (a PR's record as StagingShown shows it: none for
// another head, or a daemon that stopped ticking): the screens read the
// PR as deploying, never as a deploy you owe.
func StagingAutoDeploying(shown []StagingEnv) bool {
	return slices.ContainsFunc(shown, func(e StagingEnv) bool { return e.Auto == StagingAutoDeploys })
}

// StagingAutoLeftWords say which of shown's envs magnum left to you at the
// head and why, for the line that asks the deploy of you: "magnum leaves
// void to you: its merge adds db/migrate/a.rb"; "" for none.
func StagingAutoLeftWords(shown []StagingEnv) string {
	var parts []string
	for _, e := range shown {
		if e.Auto == StagingAutoLeft && e.AutoWhy != "" {
			parts = append(parts, e.Env+": "+e.AutoWhy)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "magnum leaves it to you, " + strings.Join(parts, "; ")
}

// stagingAutoPass is one tick's automatic deploys of a repository's PRs:
// its effects (one read of their journals), the envs magnum left to you
// (autos: every kvPRStagingAuto value), the envs an automatic effect holds
// (busy), whether a plan may start (free: none of the repository's runs,
// and its wait for the default branch's CI is over), and the one it starts
// (job). Nil when the automatic deploys are off.
type stagingAutoPass struct {
	e       *Engine
	repo    store.Repo
	envs    []staging.Env
	effects []staging.Effect
	autos   map[string]string
	busy    map[string]bool
	free    bool
	job     *stagingAutoJob
}

// stagingAutoJob is one automatic deploy to plan and start: PR pr of repo,
// at its head, to envs.
type stagingAutoJob struct {
	repo store.Repo
	pr   store.PR
	envs []staging.Env
}

// newStagingAutoPass is repository r's pass this tick, its envs envs; nil
// when [staging] auto_deploy is off.
func (e *Engine) newStagingAutoPass(s Staging, r store.Repo, envs []staging.Env, autos map[string]string) *stagingAutoPass {
	if !e.cfg.Staging.AutoDeploy || len(envs) == 0 {
		return nil
	}
	p := &stagingAutoPass{e: e, repo: r, envs: envs, effects: s.Effects(r.FullName()), autos: autos, busy: map[string]bool{}}
	for _, f := range p.effects {
		if f.Kind == "" && f.By == staging.ByAuto && stagingLive(f.State) {
			p.busy[f.Env.Name] = true
		}
	}
	k := strings.ToLower(r.FullName())
	e.stagingMu.Lock()
	p.free = !e.stagingAutoBusy[k] && !e.now().Before(e.stagingAutoNext[k])
	e.stagingMu.Unlock()
	return p
}

// stagingLive reports whether an effect in state still runs: queued or
// running.
func stagingLive(state string) bool {
	return state == staging.EffectQueued || state == staging.EffectRunning
}

// mark decides PR pr, whose statuses rec holds as just told, and writes
// what magnum's own deploy does with its head into rec's envs: deploys on
// an env its automatic effect of the head runs on, and on each target env
// (stagingAutoTargets) of a settled head (stagingAutoWait) that it did not
// leave to you; left, with why, on a target env it left to you. The first
// PR of the pass with a target env no automatic effect holds becomes its
// job, when a plan may start (the pass tells open PRs alone). A PR that is
// not yours or that can never deploy gets no mark.
func (p *stagingAutoPass) mark(ctx context.Context, pr store.PR, rec *StagingRecord) {
	if p == nil || !p.e.ownPR(pr) || StagingNeverDeploys(pr) {
		return
	}
	targets := stagingAutoTargets(rec.Envs)
	left := p.left(pr)
	var want []string
	for i := range rec.Envs {
		env := &rec.Envs[i]
		switch {
		case p.deploying(pr, env.Env):
			env.Auto = StagingAutoDeploys
		case !slices.Contains(targets, env.Env):
		case left[env.Env] != "":
			env.Auto, env.AutoWhy = StagingAutoLeft, stagingClean(left[env.Env])
		default:
			want = append(want, env.Env)
		}
	}
	if len(want) == 0 || p.e.stagingAutoWait(ctx, p.repo.FullName(), pr, p.effects) != "" {
		return
	}
	var free []staging.Env
	for i := range rec.Envs {
		if !slices.Contains(want, rec.Envs[i].Env) {
			continue
		}
		rec.Envs[i].Auto = StagingAutoDeploys
		if j := slices.IndexFunc(p.envs, func(e staging.Env) bool { return e.Name == rec.Envs[i].Env }); j >= 0 && !p.busy[p.envs[j].Name] {
			free = append(free, p.envs[j])
		}
	}
	if p.free && p.job == nil && len(free) > 0 {
		p.job = &stagingAutoJob{repo: p.repo, pr: pr, envs: free}
	}
}

// stagingAutoTargets are the envs of a PR's statuses envs (in the config's
// order) magnum deploys a settled head to: every outdated one, or, when
// the PR is on none (every env none), the first alone.
func stagingAutoTargets(envs []StagingEnv) []string {
	var out []string
	none := len(envs) > 0
	for _, e := range envs {
		if e.State == string(staging.StateOutdated) {
			out = append(out, e.Env)
		}
		none = none && e.State == string(staging.StateNone)
	}
	if none {
		return []string{envs[0].Env}
	}
	return out
}

// deploying reports whether an automatic effect of pr at its head is
// queued or running on env.
func (p *stagingAutoPass) deploying(pr store.PR, env string) bool {
	return slices.ContainsFunc(p.effects, func(f staging.Effect) bool {
		return f.Kind == "" && f.By == staging.ByAuto && f.PR.Number == pr.Number && strings.EqualFold(f.PR.Head, pr.HeadSHA) &&
			f.Env.Name == env && stagingLive(f.State)
	})
}

// left is why magnum leaves each env to you at pr's head, by env: what its
// plan found (kvPRStagingAuto, of that head), and an env whose newest
// deploy of the head ended failed, stopped for you or cancelled, whoever
// asked for it.
func (p *stagingAutoPass) left(pr store.PR) map[string]string {
	out := map[string]string{}
	if r, ok := parseStagingAutoRecord(p.autos[kvPRStagingAuto(pr.ID)]); ok && strings.EqualFold(r.Head, pr.HeadSHA) {
		maps.Copy(out, r.Left)
	}
	newest := map[string]staging.Effect{}
	for _, f := range p.effects {
		if f.Kind != "" || f.PR.Number != pr.Number || !strings.EqualFold(f.PR.Head, pr.HeadSHA) {
			continue
		}
		if n, ok := newest[f.Env.Name]; !ok || f.Updated.After(n.Updated) {
			newest[f.Env.Name] = f
		}
	}
	for env, f := range newest {
		if why := stagingEndedWhy(f); why != "" && out[env] == "" {
			out[env] = why
		}
	}
	return out
}

// stagingEndedWhy is why a deploy that ended without its push confirmed
// leaves its env to you at its head: "magnum's deploy <effect> failed:
// <why>" (stopped for you, was cancelled); "" for one that runs or is done.
func stagingEndedWhy(f staging.Effect) string {
	var end string
	switch f.State {
	case staging.EffectFailed:
		end = "failed"
	case staging.EffectNeedsYou:
		end = "stopped for you"
	case staging.EffectCancelled:
		end = "was cancelled"
	default:
		return ""
	}
	who := "the deploy "
	if f.By == staging.ByAuto {
		who = "magnum's deploy "
	}
	why := who + string(f.ID) + " " + end
	if f.Why != "" {
		why += ": " + oneLine(f.Why, 200)
	}
	return why
}

// stagingAutoWait is why PR pr of repository full is not settled for
// magnum's own deploy, "" when it is: a draft, its CI not passed at its
// head, a staging effect of it queued or running among effects, a fix
// loop at work.
func (e *Engine) stagingAutoWait(ctx context.Context, full string, pr store.PR, effects []staging.Effect) string {
	switch {
	case pr.IsDraft:
		return "it is a draft"
	case !e.stagingCIPassed(full, pr):
		return "its CI has not passed at its head"
	case slices.ContainsFunc(effects, func(f staging.Effect) bool { return f.PR.Number == pr.Number && stagingLive(f.State) }):
		return "a staging effect of it is queued or running"
	case e.stagingFixAtWork(ctx, pr):
		return "a fix loop works on it"
	}
	return ""
}

// stagingCIPassed reports whether pr's CI passed at its head, as magnum
// reads its checks (seenPR: the checks ignore_checks names are absent):
// they were read at the head, one passed and none failed or runs, GitHub's
// rollup of them says SUCCESS, and so does the rollup the poll read since
// (CIState). No checks at all is no pass: right after a push GitHub may
// list none yet.
func (e *Engine) stagingCIPassed(full string, pr store.PR) bool {
	pr = e.seenPR(full, pr)
	ci := pr.CI
	return ci != nil && ci.SHA == pr.HeadSHA && ci.Passed > 0 && ci.Failed == 0 && ci.Pending == 0 && !ci.AllSkipped &&
		strings.EqualFold(ci.State, "SUCCESS") && pr.CIState != nil && strings.EqualFold(*pr.CIState, "SUCCESS")
}

// stagingFixAtWork reports whether a fix loop works on pr, read only: a
// row of magnum's loop in any phase (one that waits for its re-review
// pushes again after it) or one that cannot be read, a fix held to start,
// or the factory's fix of it at work or waiting for magnum's re-review of
// its push, or whose lease cannot be read.
func (e *Engine) stagingFixAtWork(ctx context.Context, pr store.PR) bool {
	if _, ok, err := e.fixState(ctx, pr.ID); err != nil || ok {
		return true
	}
	if _, held, err := e.st.GetKV(ctx, KVPRFixHeld(pr.ID)); err != nil || held {
		return true
	}
	v, ok := e.leaseOf(ctx, pr)
	return ok && (v.err != nil || (v.owned && (v.lease.Fixing || v.lease.Phase != "")))
}

// start starts the pass's job, if any, off the tick.
func (p *stagingAutoPass) start(ctx context.Context, s Staging) {
	if p == nil || p.job == nil {
		return
	}
	p.e.startStagingAuto(ctx, s, *p.job)
}

// startStagingAuto plans and starts job on a goroutine of its own
// (stagingWG, cut by the stop), unless a plan of its repository runs.
func (e *Engine) startStagingAuto(ctx context.Context, s Staging, job stagingAutoJob) {
	k := strings.ToLower(job.repo.FullName())
	e.stagingMu.Lock()
	if e.stagingAutoBusy[k] || ctx.Err() != nil || e.stagingCtx.Err() != nil {
		e.stagingMu.Unlock()
		return
	}
	e.stagingAutoBusy[k] = true
	e.stagingMu.Unlock()
	e.stagingWG.Go(func() {
		defer func() {
			e.stagingMu.Lock()
			delete(e.stagingAutoBusy, k)
			e.stagingMu.Unlock()
		}()
		e.safely(ctx, "staging auto deploy", prSubject(job.repo, job.pr.Number), func() {
			rctx, cancel := context.WithTimeout(ctx, stagingAutoTimeout)
			defer cancel()
			defer context.AfterFunc(e.stagingCtx, cancel)()
			e.autoDeploy(rctx, s, job)
		}, nil)
	})
}

// autoDeploy plans job's PR on its envs and deploys it, by staging.ByAuto,
// to those its plan lets magnum deploy by itself (stagingAutoRefusal),
// leaving the others to you at that head (leaveStagingAuto). It checks the
// PR again first: a head that moved, or a PR E would refuse, waits for the
// next tick's decision; while the default branch's CI runs, the
// repository's plans wait stagingAutoMasterWait. A failure to plan or to
// start leaves the envs to you at that head, saying why.
func (e *Engine) autoDeploy(ctx context.Context, s Staging, job stagingAutoJob) {
	repo, full := job.repo, job.repo.FullName()
	label := fmt.Sprintf("%s#%d", full, job.pr.Number)
	pr, err := e.st.PRByID(ctx, job.pr.ID)
	if err != nil || e.stagingDeployRefusal(pr, label, StagingDeployPayload{Head: job.pr.HeadSHA}) != "" { // E's refusal, the moved head's among them
		return
	}
	if w := e.masterCIRunning(ctx, repo); w != "" {
		e.stagingMu.Lock()
		e.stagingAutoNext[strings.ToLower(full)] = e.now().Add(stagingAutoMasterWait)
		e.stagingMu.Unlock()
		e.log.Info("staging: magnum's own deploy waits for the default branch's CI", "pr", label, "why", w)
		return
	}
	names := make([]string, len(job.envs))
	for i, env := range job.envs {
		names[i] = env.Name
	}
	id, _, err := e.stagingFixer(full)
	if err != nil {
		e.leaveStagingAuto(ctx, repo, pr, leftAll(names, "magnum cannot push it: "+oneLine(err.Error(), 300)), "warn")
		return
	}
	plan, err := s.Plan(ctx, staging.PR{Repo: full, Number: pr.Number, Head: pr.HeadSHA, Base: deref(pr.BaseRef), HeadRef: deref(pr.HeadRef)}, job.envs)
	if err != nil {
		if ctx.Err() == nil {
			e.leaveStagingAuto(ctx, repo, pr, leftAll(names, "its plan failed: "+oneLine(err.Error(), 300)), "warn")
		}
		return
	}
	take, shown, left := e.stagingAutoTakes(plan)
	e.leaveStagingAuto(ctx, repo, pr, left, "info")
	if len(take) == 0 {
		return
	}
	e.startAutoEffects(ctx, s, repo, pr, plan, take, shown, id.Login)
}

// startAutoEffects starts the effects of take, the envs of plan magnum
// deploys by itself (shown, as the answer to a deploy carries them), by
// staging.ByAuto, pushed as pusher, after stagingPlanRefusal with a seen
// that names each env and nothing else (the last guard: a merge that adds
// or changes a migration or changes a workflow is refused), and records
// it.
func (e *Engine) startAutoEffects(ctx context.Context, s Staging, repo store.Repo, pr store.PR, plan staging.DeployPlan,
	take []staging.EnvPlan, shown []StagingPlanEnv, pusher string) {
	names := make([]string, len(shown))
	seen := make([]StagingSeen, len(shown))
	for i, pe := range shown {
		names[i], seen[i] = pe.Env, StagingSeen{Env: pe.Env}
	}
	if why := stagingPlanRefusal(shown, seen); why != "" {
		e.leaveStagingAuto(ctx, repo, pr, leftAll(names, why), "warn")
		return
	}
	plan.Envs = take
	ids, err := s.Deploy(ctx, plan, staging.ByAuto)
	if err != nil {
		if ctx.Err() == nil {
			e.leaveStagingAuto(ctx, repo, pr, leftAll(names, "its deploy did not start: "+oneLine(err.Error(), 300)), "warn")
		}
		return
	}
	effects := make([]string, len(ids))
	for i, id := range ids {
		effects[i] = string(id)
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	e.event(ctx, "info", prSubject(repo, pr.Number), "staging.deploy_auto",
		"magnum deploys "+label+" at "+textx.ShortSHA(pr.HeadSHA)+" to "+andList(names)+" by itself, pushed as "+pusher+": "+
			strings.Join(effects, ", "),
		map[string]any{"envs": names, "head": pr.HeadSHA, "effects": effects, "pusher": pusher, "by": staging.ByAuto})
}

// leftAll is why, for each of envs.
func leftAll(envs []string, why string) map[string]string {
	out := make(map[string]string, len(envs))
	for _, env := range envs {
		out[env] = why
	}
	return out
}

// stagingAutoTakes splits plan's envs into those magnum deploys by itself
// (take, and shown: the same as the answer to a deploy carries them) and
// why it leaves each other one to you (left, by env).
func (e *Engine) stagingAutoTakes(plan staging.DeployPlan) (take []staging.EnvPlan, shown []StagingPlanEnv, left map[string]string) {
	left = map[string]string{}
	for _, ep := range plan.Envs {
		pe := stagingPlanEnvOf(ep, e.d.stagingResolver != nil)
		if why := stagingAutoRefusal(pe); why != "" {
			left[pe.Env] = why
			continue
		}
		take, shown = append(take, ep), append(shown, pe)
	}
	return take, shown, left
}

// stagingAutoRefusal is why magnum's own deploy leaves env plan pe to you:
// it takes no merge (the plan's why, or a conflict no resolver merges),
// its merge adds a migration, changes one it does not add (one that ran
// there never runs again), or changes .github/workflows; "" when magnum
// deploys it.
func stagingAutoRefusal(pe StagingPlanEnv) string {
	switch {
	case !pe.Deployable():
		return stagingPlanSays(pe)
	case len(pe.Migrations) > 0:
		return "its merge adds " + textx.Count(len(pe.Migrations), "migration", "migrations") + ": " + listedPaths(pe.Migrations)
	case len(pe.Edits) > 0:
		return "its merge " + StagingEditWords(pe.Edits)
	case pe.Workflows:
		return "its merge changes .github/workflows"
	}
	return ""
}

// leaveStagingAuto records that magnum leaves each env of left to you at
// pr's head, with why (kvPRStagingAuto, beside what it left there before
// at that head), and says so in an event per env at level: the next tick
// marks the env left, and E stays yours.
func (e *Engine) leaveStagingAuto(ctx context.Context, repo store.Repo, pr store.PR, left map[string]string, level string) {
	if len(left) == 0 {
		return
	}
	k := kvPRStagingAuto(pr.ID)
	r, ok := stagingAutoRecord{}, false
	if v, found := e.getKV(ctx, k); found {
		r, ok = parseStagingAutoRecord(v)
	}
	if !ok || !strings.EqualFold(r.Head, pr.HeadSHA) {
		r = stagingAutoRecord{Head: pr.HeadSHA}
	}
	if r.Left == nil {
		r.Left = map[string]string{}
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	for _, env := range slices.Sorted(maps.Keys(left)) {
		why := stagingClean(left[env])
		r.Left[env] = why
		e.event(ctx, level, prSubject(repo, pr.Number), "staging.auto_left",
			"magnum leaves "+label+" at "+textx.ShortSHA(pr.HeadSHA)+" on "+env+" to you: "+why,
			map[string]any{"env": env, "head": pr.HeadSHA, "why": why})
	}
	if b, err := json.Marshal(r); err == nil {
		e.setKV(ctx, k, string(b))
	}
}

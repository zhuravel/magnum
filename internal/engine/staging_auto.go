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
//   - Only your own work (stagingAutoBase): the PR is yours (ownPR, the
//     rule E applies), and its base is the repository's default branch, or
//     another open PR of yours whose own base chain ends there through
//     your PRs alone. A stacked PR carries its base's unmerged commits into
//     the env, so a chain through a coworker's branch, or any other
//     branch, leaves the PR to you, saying why.
//   - Only a settled head (stagingAutoWait): open, not a draft, its head
//     can deploy (StagingNeverDeploys), its CI passed at the head as the
//     approval's CI gate reads it (staging_auto_ci.go: a check passed and
//     none fails or runs, a required check read outside the rollup
//     included, none missing; where the repository sets ci_dispatch, no
//     start of that workflow owed or running and no run of it at the head
//     that runs or did not succeed), no fix loop works on it (magnum's, the
//     factory's, or one held to start), and no staging effect of it is
//     queued or running. A head that waits is marked waits, with why
//     (StagingAutoWaits), never left to you.
//   - Never while held (stagingAutoHeld): a drain (for a restart, a reboot
//     or a move of the panes) or your `magnum pause` starts no plan and no
//     deploy, and marks nothing deploying; the effects already live go on.
//     The job reads the hold again before its plan and right before its
//     deploy starts, so a hold that begins while its plan is in flight
//     stops it too, with nothing recorded: the first tick after the lift
//     decides again. A reboot's drain counts the job as work meanwhile
//     (stagingAutosInFlight).
//   - Never a migration: an env is planned before it is marked deploying.
//     Only an env whose merge takes (clean, or a conflict the resolver
//     merges, as for E), adds no migration, changes none it does not add
//     (an edit of a migration that ran there, which would never run again)
//     and changes no .github/workflows is deployed, by staging.ByAuto with
//     a Seen that names each env and nothing else, so stagingPlanRefusal
//     stays the last guard. An env left out is recorded for that head
//     (kvPRStagingAuto): it is not planned again at that head, and its E
//     stays yours, the record saying why. A clean answer is kept with the
//     tip it was planned on: the PR reads deploying while it waits for its
//     turn, and a moved tip plans again. Plan is read only, so a PR is
//     planned as soon as the repository's plan slot is free, its env busy
//     or not; the default branch's CI (masterCIRunning: a production
//     deploy may be building, and every staging build on the shared
//     Jenkins slows it) holds the deploy alone, stagingAutoMasterWait at a
//     time: nobody is there to weigh that warning, and a read of its
//     checks that fails holds it alike (masterCI), read again after the
//     wait.
//   - A failure that may pass (the pusher, the plan or the deploy's start
//     failed) is tried again after stagingAutoBackoff's waits; the try
//     after the last leaves the env to you at that head, with the error.
//   - Once per head and env: an env where a deploy of the head ended
//     failed, stopped for you or cancelled, whoever started it, is left to
//     you at that head; a new head starts over.
//   - Not a flood: an env where an automatic effect of any PR is queued or
//     running takes no other; one plan per repository at a time, off the
//     tick, on the staging goroutines the daemon's stop waits for.
//   - Only on what is read: a tick whose read of the repository's journals
//     fails (Staging.Effects) decides nothing there and keeps each PR's
//     marks of the tick before, since an automatic effect it cannot see
//     may run.
//
// The board and the factory screen read the record: a PR one of whose envs
// reads StagingAutoDeploys is deploying, a wait on others, never E in needs
// you, unless another of its envs reads StagingAutoLeft: that env's E and
// words show at once, beside the deploy (StagingAutoLeftWords). The pass
// runs after the poll and before the look in the tick, so the look's
// verdict that leaves the merge to you is never written before the mark
// that says magnum deploys the head.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/waits"
)

// The words of StagingEnv.Auto.
const (
	// StagingAutoDeploys: magnum deploys the PR's head to the env by itself.
	StagingAutoDeploys = waits.AutoDeploys
	// StagingAutoLeft: magnum leaves the env to you at this head
	// (StagingEnv.AutoWhy says why).
	StagingAutoLeft = waits.AutoLeft
	// StagingAutoWaits: magnum's own deploy of the head to the env waits,
	// StagingEnv.AutoWhy saying why (its CI has not passed at its head, a
	// draft, a fix loop at work, a staging effect of it running); a re-run,
	// the wait's end or a new head decides again. The env is not left to
	// you.
	StagingAutoWaits = waits.AutoWaits
	// StagingAutoOff: [staging] auto_deploy is off: magnum would deploy the
	// head to the env, but deploys nothing by itself.
	StagingAutoOff = waits.AutoOff
	// StagingAutoHeld: a drain or your `magnum pause` holds magnum's own
	// deploys; AutoWhy names which, and since when.
	StagingAutoHeld = waits.AutoHeld
	// StagingAutoRetry: a try of magnum's own deploy of the head to the env
	// failed in a way that may pass; AutoWhy says when it tries again and
	// why the try failed.
	StagingAutoRetry = waits.AutoRetry
	// StagingAutoFirst: the PR is on no env, and magnum deploys it to the
	// first env alone (AutoWhy names it); the others only keep current.
	StagingAutoFirst = waits.AutoFirst
	// StagingAutoMasterCI: the plan was clean, and the deploy waits for
	// the default branch's CI (AutoWhy: the branch and the commit whose CI
	// runs, or why its checks cannot be read).
	StagingAutoMasterCI = waits.AutoMasterCI
)

// stagingAutoOffWords are StagingAutoOff's AutoWhy.
const stagingAutoOffWords = "magnum's own deploys are off ([staging] auto_deploy = false)"

// stagingSlotWords are the AutoWhy of an env waiting for the repository's
// plan slot: another PR's plan runs, and one PR is planned at a time.
const stagingSlotWords = "magnum plans one PR of the repository at a time, and another one's plan runs"

// stagingMasterWait is a repository's wait for its default branch's CI:
// until when its automatic deploys start nothing, and why.
type stagingMasterWait struct {
	until time.Time
	why   string
}

const (
	// stagingAutoTimeout bounds one automatic deploy's plan and start, as
	// a deploy you ask for is bounded.
	stagingAutoTimeout = StagingDeployWait
	// stagingAutoMasterWait is how long a repository's automatic deploys
	// wait before they look at its default branch's CI again.
	stagingAutoMasterWait = 2 * time.Minute
)

// stagingAutoBackoff are the waits after the failures in a row of magnum's
// own deploy of a head on an env that may pass (its pusher, its plan or its
// start failed) before it tries again: three tries again within half an
// hour; the failure after the last leaves the env to you at that head.
var stagingAutoBackoff = []time.Duration{2 * time.Minute, 8 * time.Minute, 20 * time.Minute}

// kvStagingAutos matches every kvPRStagingAuto in one KVValues read.
const kvStagingAutos = "pr.*.staging_auto"

// kvPRStagingAuto holds what magnum's own deploy found of a head of the PR
// (stagingAutoRecord as JSON), written by its plans and starts, dropped
// once the PR is no longer open; a record of an older head counts for
// nothing.
func kvPRStagingAuto(prID int64) string { return fmt.Sprintf("pr.%d.staging_auto", prID) }

// stagingAutoRecord is a PR's kvPRStagingAuto at its head, by env: why
// magnum left the env to you (Left), the tip its plan was clean on, which
// it deploys at its turn (Clean), the failures in a row that may pass
// (Retry), and the migrations the plan's merge adds or changes on an env
// it left to you for them (Migrations).
type stagingAutoRecord struct {
	Head       string                      `json:"head"`
	Left       map[string]string           `json:"left,omitempty"`
	Clean      map[string]string           `json:"clean,omitempty"`
	Retry      map[string]stagingAutoRetry `json:"retry,omitempty"`
	Migrations map[string][]string         `json:"migrations,omitempty"`
}

// stagingAutoRetry is an env's failures in a row that may pass: how many,
// when the next try may start, and the last one's words.
type stagingAutoRetry struct {
	Fails int       `json:"fails"`
	At    time.Time `json:"at"`
	Why   string    `json:"why"`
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

// stagingAutoRecordAt is the record v holds of head, its maps made; an
// empty one of head when v holds none, or one of another head.
func stagingAutoRecordAt(v, head string) stagingAutoRecord {
	r, ok := parseStagingAutoRecord(v)
	if !ok || !strings.EqualFold(r.Head, head) {
		r = stagingAutoRecord{Head: head}
	}
	if r.Left == nil {
		r.Left = map[string]string{}
	}
	if r.Clean == nil {
		r.Clean = map[string]string{}
	}
	if r.Retry == nil {
		r.Retry = map[string]stagingAutoRetry{}
	}
	if r.Migrations == nil {
		r.Migrations = map[string][]string{}
	}
	return r
}

// cleanOn reports whether env's plan was clean on tip, the env's tip as
// the status read it ("" when the read gave none: the answer stands).
func (r stagingAutoRecord) cleanOn(env, tip string) bool {
	at := r.Clean[env]
	return at != "" && (tip == "" || strings.EqualFold(at, tip))
}

// StagingAutoDeploying reports whether magnum deploys the head by itself on
// one of shown's envs (a PR's record as StagingShown shows it: none for
// another head, or a daemon that stopped ticking): the screens read the
// PR as deploying, never as a deploy you owe. A deploy whose clean plan
// waits for the default branch's CI (StagingAutoMasterCI), and one that
// tries again after a failure that may pass (StagingAutoRetry, minutes
// away), are on their way too; the screens say what those wait for
// (StagingAutoWaiting).
func StagingAutoDeploying(shown []StagingEnv) bool {
	return slices.ContainsFunc(shown, func(e StagingEnv) bool {
		return e.Auto == StagingAutoDeploys || e.Auto == StagingAutoMasterCI || e.Auto == StagingAutoRetry
	})
}

// StagingAutoWaiting is the env of shown whose mark says what magnum's own
// deploy of the head waits for while no deploy of it runs (none on live,
// the envs where one is queued or running, and no env marked
// StagingAutoDeploys): a retry after a failed try (StagingAutoRetry, its
// AutoWhy saying when and which try) before the default branch's CI
// (StagingAutoMasterCI); false for none. The board and the factory say it
// in its own words, a retry never as plain deploying.
func StagingAutoWaiting(shown []StagingEnv, live ...string) (StagingEnv, bool) {
	if len(live) > 0 || slices.ContainsFunc(shown, func(e StagingEnv) bool { return e.Auto == StagingAutoDeploys }) {
		return StagingEnv{}, false
	}
	for _, auto := range []string{StagingAutoRetry, StagingAutoMasterCI} {
		if i := slices.IndexFunc(shown, func(e StagingEnv) bool { return e.Auto == auto }); i >= 0 {
			return shown[i], true
		}
	}
	return StagingEnv{}, false
}

// StagingAutoLeftWords say which of shown's envs magnum left to you at the
// head and why, for the line that asks the deploy of you: "magnum leaves
// it to you, void: its merge adds 1 migration: db/migrate/a.rb"; "" for
// none. An env of live, where a deploy of the head is queued or running
// (yours, say), is not named: E would only say it already deploys there.
func StagingAutoLeftWords(shown []StagingEnv, live ...string) string {
	var parts []string
	for _, e := range shown {
		if e.Auto == StagingAutoLeft && e.AutoWhy != "" && !slices.Contains(live, e.Env) {
			parts = append(parts, e.Env+": "+e.AutoWhy)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "magnum leaves it to you, " + strings.Join(parts, "; ")
}

// stagingAutoPass is one tick's automatic deploys of a repository's PRs:
// its open PRs (prs, for the base chains), its effects (one read of their
// journals; blind when that read failed: mark keeps the marks of the tick
// before and decides nothing), every kvPRStagingAuto value (autos), the
// envs an automatic effect holds (busy), whether [staging] auto_deploy is
// off (off: mark marks the envs it would deploy and decides nothing), why a
// drain or a pause holds it (held: mark marks the envs it would deploy
// held and decides nothing), whether a plan may start (free: no job of the
// repository runs), the PR whose job runs now (planning,
// stagingAutoJobKey), why the default branch's CI holds its deploys
// (waitCI, "" for no wait), and the job it starts. Nil for a repository
// with no staging env.
type stagingAutoPass struct {
	e        *Engine
	repo     store.Repo
	envs     []staging.Env
	prs      []store.PR
	effects  []staging.Effect
	blind    bool
	autos    map[string]string
	busy     map[string]bool
	off      bool
	held     string
	free     bool
	planning string
	waitCI   string
	job      *stagingAutoJob
}

// stagingAutoJob is one automatic plan and deploy: PR pr of repo, at its
// head, planned on envs and deployed to those of them deploy names that
// the plan finds clean; fresh says one of envs has no answer at that head
// yet (it is planned even while the default branch's CI holds the
// deploys).
type stagingAutoJob struct {
	repo   store.Repo
	pr     store.PR
	envs   []staging.Env
	deploy []string
	fresh  bool
}

// stagingAutoJobKey names pr's job at its head in Engine.stagingAutoBusy.
func stagingAutoJobKey(pr store.PR) string {
	return fmt.Sprintf("%d@%s", pr.Number, strings.ToLower(pr.HeadSHA))
}

// newStagingAutoPass is repository r's pass this tick, its envs envs and
// its open PRs prs; nil when it has no env. With [staging] auto_deploy off
// the pass marks and never deploys (off). A read of its journals that
// fails makes it blind, which the log says once per cause.
func (e *Engine) newStagingAutoPass(ctx context.Context, s Staging, r store.Repo, envs []staging.Env, prs []store.PR, autos map[string]string) *stagingAutoPass {
	if len(envs) == 0 {
		return nil
	}
	k := strings.ToLower(r.FullName())
	effects, err := s.Effects(r.FullName())
	e.noteStagingAutoEffects(k, r.FullName(), err)
	p := &stagingAutoPass{e: e, repo: r, envs: envs, prs: prs, effects: effects, blind: err != nil, autos: autos, busy: map[string]bool{},
		off: !e.cfg.Staging.AutoDeploy}
	if !p.off {
		p.held = e.stagingHeldWhy(ctx)
	}
	for _, f := range p.effects {
		if f.Kind == "" && f.By == staging.ByAuto && stagingLive(f.State) {
			p.busy[f.Env.Name] = true
		}
	}
	e.stagingMu.Lock()
	if job, ok := e.stagingAutoBusy[k]; ok {
		p.planning = stagingAutoJobKey(job.pr)
	}
	if w := e.stagingAutoNext[k]; e.now().Before(w.until) {
		p.waitCI = cmp.Or(w.why, "the default branch's CI runs")
	}
	e.stagingMu.Unlock()
	p.free = p.planning == ""
	return p
}

// noteStagingAutoEffects logs a failed read of repository full's journals
// (k its key) once while its cause stays the same, and that they read
// again after one.
func (e *Engine) noteStagingAutoEffects(k, full string, err error) {
	msg := ""
	if err != nil {
		msg = execx.Redact(err.Error())
	}
	e.stagingMu.Lock()
	last := e.stagingAutoLogged[k]
	if msg == "" {
		delete(e.stagingAutoLogged, k)
	} else {
		e.stagingAutoLogged[k] = msg
	}
	e.stagingMu.Unlock()
	switch {
	case msg != "" && msg != last:
		e.log.Warn("staging: magnum's own deploys decide nothing while the journals cannot be read", "repo", full, "err", msg)
	case msg == "" && last != "":
		e.log.Info("staging: the journals read again", "repo", full)
	}
}

// stagingAutosInFlight are the automatic jobs that run now, for a reboot's
// drain: "magnum's own staging plan of talkable/talkable#12" (the start of
// its deploy follows the plan).
func (e *Engine) stagingAutosInFlight() []string {
	e.stagingMu.Lock()
	defer e.stagingMu.Unlock()
	var out []string
	for _, k := range slices.Sorted(maps.Keys(e.stagingAutoBusy)) {
		job := e.stagingAutoBusy[k]
		out = append(out, fmt.Sprintf("magnum's own staging plan of %s#%d", job.repo.FullName(), job.pr.Number))
	}
	return out
}

// stagingDrainHold is stagingHeldWhy's words for a drain it does not name.
const stagingDrainHold = "the daemon drains"

// stagingAutoHeld reports whether magnum's own deploys hold, as the other
// automatic work does: a drain (draining: for a restart, a reboot or a
// move of the panes, each of which waits for the deploys that run) or your
// `magnum pause`. The effects already live go on.
func (e *Engine) stagingAutoHeld(ctx context.Context) bool {
	return e.stagingHeldWhy(ctx) != ""
}

// stagingHeldWhy is what holds magnum's own deploys now (stagingAutoHeld),
// "" for nothing: a move of the panes, a drain for a reboot, a drain for a
// restart (since when it began) or your `magnum pause` (with its reason),
// as draining and userPause read them; a drain draining tells that none
// of these names (one added there later) holds them too, in words of its
// own, so this copy of draining's cases never lets a deploy start in one.
func (e *Engine) stagingHeldWhy(ctx context.Context) string {
	if w := e.panesMoving(); w != "" {
		return w
	}
	if e.rebootDraining(ctx) {
		return rebootDrainHold
	}
	if v, ok := e.getKV(ctx, KVDaemonDraining); ok && v != "" {
		w := "draining for a restart (magnum daemon-restart --drain)"
		if d, ok := ParseDrain(v); ok && !d.Since.IsZero() {
			w += " since " + waitClock(d.Since, e.now())
		}
		return w
	}
	if e.draining(ctx) {
		return stagingDrainHold
	}
	if e.userPause(ctx) == "" {
		return ""
	}
	w := "your magnum pause"
	if r, _ := e.getKV(ctx, store.KVDaemonPausedReason); strings.TrimSpace(r) != "" {
		w += ": " + oneLine(strings.TrimSpace(r), 200)
	}
	return w
}

// stagingLive reports whether an effect in state still runs: queued or
// running.
func stagingLive(state string) bool {
	return state == staging.EffectQueued || state == staging.EffectRunning
}

// mark decides PR pr, whose statuses ss and record rec were just told, and
// writes what magnum's own deploy does with its head into rec's envs:
// deploys on an env its automatic effect of the head runs on; left, with
// why (and the migrations its plan's merge brings there), on a target env
// (stagingAutoTargets) it left to you; first on each other env of a PR on
// none (the first env alone is its target); off on every other target env
// while [staging] auto_deploy is off, held, with what holds it, while a
// drain or a pause holds the deploys; waits, with why, on them for a head
// that is not settled (stagingAutoWait); and, for a settled head, left on
// them when its base chain is not yours (stagingAutoBase), else deploys,
// retry, master_ci or waits as its plan and tries stand (decide). A PR
// that is not yours or that can never deploy gets no mark. A blind pass
// decides nothing: rec keeps the marks of prev, the record the tick before
// wrote, when it is of the same head.
func (p *stagingAutoPass) mark(ctx context.Context, pr store.PR, ss []staging.EnvStatus, rec *StagingRecord, prev string) {
	if p == nil || !p.e.ownPR(pr) || StagingNeverDeploys(pr) {
		return
	}
	if p.blind {
		keepStagingAutoMarks(rec, prev)
		return
	}
	targets, others := stagingAutoTargets(rec.Envs), stagingAutoOthers(rec.Envs)
	kept := stagingAutoRecordAt(p.autos[kvPRStagingAuto(pr.ID)], pr.HeadSHA)
	left := p.left(pr, kept)
	var open []string
	for i := range rec.Envs {
		env := &rec.Envs[i]
		switch {
		case p.deploying(pr, env.Env):
			env.Auto = StagingAutoDeploys
		case !slices.Contains(targets, env.Env) && !slices.Contains(others, env.Env):
		case left[env.Env] != "":
			env.Auto, env.AutoWhy = StagingAutoLeft, stagingClean(left[env.Env])
			env.AutoMigrations = stagingCleanPaths(kept.Migrations[env.Env])
		case slices.Contains(others, env.Env) && !p.off:
			env.Auto, env.AutoWhy = StagingAutoFirst, stagingClean(rec.Envs[0].Env)
		default:
			open = append(open, env.Env)
		}
	}
	switch {
	case len(open) == 0:
		return
	case p.off:
		markOpen(rec, open, StagingAutoOff, stagingAutoOffWords)
		return
	case p.held != "":
		markOpen(rec, open, StagingAutoHeld, p.held)
		return
	}
	if why := p.e.stagingAutoWait(ctx, p.repo.FullName(), pr, p.effects); why != "" {
		markOpen(rec, open, StagingAutoWaits, why) // not left to you: a re-run or a new head decides again
		return
	}
	if why := p.stagingAutoBase(pr); why != "" {
		markOpen(rec, open, StagingAutoLeft, why)
		return
	}
	p.decide(pr, ss, rec, kept, open)
}

// markOpen marks each env of rec that open names auto, with why.
func markOpen(rec *StagingRecord, open []string, auto, why string) {
	for i := range rec.Envs {
		if slices.Contains(open, rec.Envs[i].Env) {
			rec.Envs[i].Auto, rec.Envs[i].AutoWhy = auto, stagingClean(why)
		}
	}
}

// decide marks PR pr's open target envs (settled, nothing holds them) and
// picks the pass's job: an env whose plan was clean on its tip reads
// deploys (it waits for its turn) and is deployed once its env is free, no
// failure waits for its next try and the default branch's CI does not
// hold it; one whose plan is on its way reads deploys; one not planned at
// this head (or whose tip moved) is planned. The first PR of the pass with
// an env to plan or to deploy becomes its job, when the plan slot is free,
// and its envs it plans read deploys.
func (p *stagingAutoPass) decide(pr store.PR, ss []staging.EnvStatus, rec *StagingRecord, kept stagingAutoRecord, open []string) {
	now := p.e.now()
	flying := p.planning == stagingAutoJobKey(pr)
	var plan, deploy, unplanned []string
	for _, env := range open {
		rt := kept.Retry[env]
		waits := rt.At.After(now)
		switch {
		case waits:
			markOpen(rec, []string{env}, StagingAutoRetry, stagingRetryWords(rt, now))
		case kept.cleanOn(env, stagingTipOf(ss, env)) && p.waitCI != "":
			markOpen(rec, []string{env}, StagingAutoMasterCI, p.waitCI)
		case kept.cleanOn(env, stagingTipOf(ss, env)):
			markStagingAuto(rec, env)
			if !p.busy[env] {
				plan, deploy = append(plan, env), append(deploy, env)
			}
		case flying:
			markStagingAuto(rec, env)
		default:
			plan, unplanned = append(plan, env), append(unplanned, env)
			if !p.busy[env] && p.waitCI == "" {
				deploy = append(deploy, env)
			}
		}
	}
	if !p.free || p.job != nil || len(plan) == 0 {
		markOpen(rec, unplanned, StagingAutoWaits, stagingSlotWords) // planned once the slot is free
		return
	}
	job := &stagingAutoJob{repo: p.repo, pr: pr, deploy: deploy, fresh: len(unplanned) > 0}
	for _, env := range p.envs {
		if slices.Contains(plan, env.Name) {
			job.envs = append(job.envs, env)
		}
	}
	p.job = job
	for _, env := range unplanned {
		markStagingAuto(rec, env) // its plan is on its way
	}
}

// keepStagingAutoMarks copies the marks of prev, a KVPRStaging value, into
// rec's envs when prev is of rec's head.
func keepStagingAutoMarks(rec *StagingRecord, prev string) {
	old, ok := ParseStagingRecord(prev)
	if !ok || !strings.EqualFold(old.Head, rec.Head) {
		return
	}
	for i := range rec.Envs {
		if j := slices.IndexFunc(old.Envs, func(e StagingEnv) bool { return e.Env == rec.Envs[i].Env }); j >= 0 {
			rec.Envs[i].Auto, rec.Envs[i].AutoWhy = old.Envs[j].Auto, old.Envs[j].AutoWhy
		}
	}
}

// markStagingAuto marks env of rec deploys.
func markStagingAuto(rec *StagingRecord, env string) {
	if i := slices.IndexFunc(rec.Envs, func(e StagingEnv) bool { return e.Env == env }); i >= 0 {
		rec.Envs[i].Auto, rec.Envs[i].AutoWhy = StagingAutoDeploys, ""
	}
}

// stagingTipOf is env's tip as ss read it; "" when ss has none.
func stagingTipOf(ss []staging.EnvStatus, env string) string {
	if i := slices.IndexFunc(ss, func(s staging.EnvStatus) bool { return s.Env.Name == env }); i >= 0 {
		return ss[i].Tip
	}
	return ""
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

// stagingAutoOthers are the envs of a PR's statuses envs past the first
// when the PR is on none (every env none): magnum deploys it to the first
// alone, and these only keep current later.
func stagingAutoOthers(envs []StagingEnv) []string {
	var out []string
	for i, e := range envs {
		if e.State != string(staging.StateNone) {
			return nil
		}
		if i > 0 {
			out = append(out, e.Env)
		}
	}
	return out
}

// stagingRetryWords are the AutoWhy of an env whose automatic deploy tries
// again after rt's failure, in waits' words (waits.RetryWords): how many
// tries failed in a row, when the next starts (a clock, as at now), which
// try that is of the tries in all (stagingAutoTries) and why the last
// failed: "magnum's deploy failed once; it tries again at 14:20 (try 2 of
// 4): its plan failed: exit 1".
func stagingRetryWords(rt stagingAutoRetry, now time.Time) string {
	return waits.RetryWords(rt.Fails, stagingAutoTries, waitClock(rt.At, now), oneLine(rt.Why, 200))
}

// stagingAutoTries is how many tries magnum's own deploy of a head on an
// env makes in all before it leaves the env to you: the first, and one
// after each of stagingAutoBackoff's waits.
var stagingAutoTries = len(stagingAutoBackoff) + 1

// stagingCleanPaths are paths with their words made safe for a terminal,
// in a new slice; nil for none.
func stagingCleanPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = stagingClean(p)
	}
	return out
}

// stagingAutoBase is why magnum leaves pr to you for its base, "" when it
// may deploy it (every one starts with waits.LeftForBase, so the screens
// tell it from the other envs left to you): the PR merges into the
// repository's default branch, or
// into another open PR of yours (one whose head branch, in this
// repository, is pr's base) whose own base does, the chain read from the
// open PRs the pass knows. A stacked PR carries its base's unmerged
// commits into the env, and the operator's rule is never a coworker's
// work: a base that another author's PR heads, a branch no open PR heads,
// or a chain that loops leaves it to you.
func (p *stagingAutoPass) stagingAutoBase(pr store.PR) string {
	def := p.repo.DefaultBranch
	if def == "" {
		return waits.LeftForBase + " cannot be told yet: the repository's default branch is not known"
	}
	seen := map[int]bool{pr.Number: true}
	for base := deref(pr.BaseRef); base != def; {
		var next *store.PR
		for i := range p.prs {
			q := &p.prs[i]
			if q.IsCrossRepo || q.Number == pr.Number || deref(q.HeadRef) != base {
				continue
			}
			if !p.e.ownPR(*q) {
				return fmt.Sprintf("its base is %s's branch %s (#%d), not yours", oneLine(deref(q.AuthorLogin), 60), oneLine(base, 100), q.Number)
			}
			if next == nil {
				next = q
			}
		}
		switch {
		case base == "":
			return "its base branch is not known"
		case next == nil:
			return "its base " + oneLine(base, 100) + " is neither the default branch nor an open PR of yours"
		case seen[next.Number]:
			return fmt.Sprintf("its bases loop (#%d)", next.Number)
		}
		seen[next.Number] = true
		base = deref(next.BaseRef)
	}
	return ""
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
// plans and tries found (kept, of that head), and an env whose newest
// deploy of the head ended failed, stopped for you or cancelled, whoever
// asked for it.
func (p *stagingAutoPass) left(pr store.PR, kept stagingAutoRecord) map[string]string {
	out := maps.Clone(kept.Left)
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
// head (stagingCIWait: as the approval's CI gate reads it), a staging
// effect of it queued or running among effects, a fix loop at work, or,
// where the repository sets ci_dispatch, that workflow at the head
// (stagingDispatchWait: a start owed or running, a run that has not ended
// or did not succeed), read last, since it may read GitHub.
func (e *Engine) stagingAutoWait(ctx context.Context, full string, pr store.PR, effects []staging.Effect) string {
	if pr.IsDraft {
		return "it is a draft"
	}
	if why := e.stagingCIWait(ctx, full, pr); why != "" {
		return stagingCIWords + ": " + why
	}
	switch {
	case slices.ContainsFunc(effects, func(f staging.Effect) bool { return f.PR.Number == pr.Number && stagingLive(f.State) }):
		return "a staging effect of it is queued or running"
	case e.stagingFixAtWork(ctx, pr):
		return "a fix loop works on it"
	}
	if why := e.stagingDispatchWait(ctx, full, pr); why != "" {
		return stagingCIWords + ": " + why
	}
	return ""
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
// (stagingWG, cut by the stop), unless a job of its repository runs.
func (e *Engine) startStagingAuto(ctx context.Context, s Staging, job stagingAutoJob) {
	k := strings.ToLower(job.repo.FullName())
	e.stagingMu.Lock()
	if _, busy := e.stagingAutoBusy[k]; busy || ctx.Err() != nil || e.stagingCtx.Err() != nil {
		e.stagingMu.Unlock()
		return
	}
	e.stagingAutoBusy[k] = job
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

// stagingAutoStopped reports whether ctx, a job's, ended because the
// daemon stops (cancelled), not because the job ran out its time: a stop
// records nothing, a timeout is a failure that may pass.
func stagingAutoStopped(ctx context.Context) bool {
	return ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// autoDeploy plans job's PR on its envs, keeps each env's answer at that
// head (clean on its tip, or left to you: stagingAutoRefusal), and
// deploys, by staging.ByAuto, the clean envs job.deploy names. It checks
// the PR again first: a head that moved, or a PR E would refuse, waits for
// the next tick's decision; and so does a drain or a pause
// (stagingAutoHeld), read again before the plan and, once it returns,
// right before its answers are kept and the deploy starts, so that one
// that began while the plan was in flight starts nothing and records
// nothing, a plan that failed under it included. While the default branch's CI runs, or its checks cannot be
// read, the repository's deploys wait stagingAutoMasterWait (a job with
// nothing to plan waits before it plans). A failure that may pass
// (stagingAutoFailed) is tried again later; the daemon's stop records
// nothing.
func (e *Engine) autoDeploy(ctx context.Context, s Staging, job stagingAutoJob) {
	repo, full := job.repo, job.repo.FullName()
	label := fmt.Sprintf("%s#%d", full, job.pr.Number)
	pr, err := e.st.PRByID(ctx, job.pr.ID)
	if err != nil || e.stagingDeployRefusal(pr, label, StagingDeployPayload{Head: job.pr.HeadSHA}) != "" { // E's refusal, the moved head's among them
		return
	}
	if e.stagingAutoHeld(ctx) { // a hold that began since the tick chose the job: no plan
		return
	}
	if !job.fresh && e.stagingAutoWaitCI(ctx, repo, label) {
		return // every env's plan was clean: nothing to plan before the deploy may start
	}
	names := make([]string, len(job.envs))
	for i, env := range job.envs {
		names[i] = env.Name
	}
	id, _, err := e.stagingFixer(full)
	if err != nil {
		e.stagingAutoFailed(ctx, repo, pr, names, "magnum cannot push it: "+oneLine(err.Error(), 300))
		return
	}
	plan, err := s.Plan(ctx, staging.PR{Repo: full, Number: pr.Number, Head: pr.HeadSHA, Base: deref(pr.BaseRef), HeadRef: deref(pr.HeadRef)}, job.envs)
	if err != nil {
		if !stagingAutoStopped(ctx) && !e.stagingAutoHeldNow(ctx, label) {
			e.stagingAutoFailed(ctx, repo, pr, names, "its plan failed: "+oneLine(err.Error(), 300))
		}
		return
	}
	take, shown, left := e.stagingAutoTakes(plan)
	var now []staging.EnvPlan
	var nowShown []StagingPlanEnv
	for i, ep := range take {
		if slices.Contains(job.deploy, ep.Env.Name) {
			now, nowShown = append(now, ep), append(nowShown, shown[i])
		}
	}
	if len(now) > 0 && job.fresh && e.stagingAutoWaitCI(ctx, repo, label) {
		if !e.stagingAutoHeldNow(ctx, label) { // the plan's answers are kept for the deploy after the wait
			e.keepStagingAutoPlan(ctx, repo, pr, plan, take, left)
		}
		return
	}
	if e.stagingAutoHeldNow(ctx, label) {
		return
	}
	e.keepStagingAutoPlan(ctx, repo, pr, plan, take, left)
	if len(now) > 0 {
		e.startAutoEffects(ctx, s, repo, pr, plan, now, nowShown, id.Login)
	}
}

// stagingAutoHeldNow reports whether a drain or a pause holds magnum's own
// deploys now (stagingAutoHeld), once the plan of label's job returned: the
// job then records nothing and starts nothing, saying so in the log, and
// the first tick after the lift decides again.
func (e *Engine) stagingAutoHeldNow(ctx context.Context, label string) bool {
	if !e.stagingAutoHeld(ctx) {
		return false
	}
	e.log.Info("staging: a drain or a pause began while magnum's own plan ran: nothing starts", "pr", label)
	return true
}

// stagingAutoWaitCI reports whether repo's default branch's CI runs, or its
// checks cannot be read (masterCI), and then holds the repository's
// automatic deploys stagingAutoMasterWait, saying so in the log.
func (e *Engine) stagingAutoWaitCI(ctx context.Context, repo store.Repo, label string) bool {
	w, err := e.masterCI(ctx, repo)
	switch {
	case err != nil:
		w = "the default branch's checks cannot be read: " + oneLine(execx.Redact(err.Error()), 200)
	case w == "":
		return false
	}
	e.stagingMu.Lock()
	e.stagingAutoNext[strings.ToLower(repo.FullName())] = stagingMasterWait{until: e.now().Add(stagingAutoMasterWait), why: stagingClean(w)}
	e.stagingMu.Unlock()
	e.log.Info("staging: magnum's own deploy waits for the default branch's CI", "pr", label, "why", w)
	return true
}

// startAutoEffects starts the effects of take, the envs of plan magnum
// deploys by itself now (shown, as the answer to a deploy carries them),
// by staging.ByAuto, pushed as pusher, after stagingPlanRefusal with a
// seen that names each env and nothing else (the last guard: a merge that
// adds or changes a migration or changes a workflow is refused, and left
// to you), and records it; a start that fails may pass
// (stagingAutoFailed).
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
		if !stagingAutoStopped(ctx) {
			e.stagingAutoFailed(ctx, repo, pr, names, "its deploy did not start: "+oneLine(err.Error(), 300))
		}
		return
	}
	e.updateStagingAuto(ctx, pr, func(r *stagingAutoRecord) {
		for _, env := range names {
			delete(r.Retry, env)
		}
	})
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

// updateStagingAuto applies edit to pr's kvPRStagingAuto at its head (an
// empty one when it holds another head's) and writes it.
func (e *Engine) updateStagingAuto(ctx context.Context, pr store.PR, edit func(r *stagingAutoRecord)) {
	k := kvPRStagingAuto(pr.ID)
	v, _ := e.getKV(ctx, k)
	r := stagingAutoRecordAt(v, pr.HeadSHA)
	edit(&r)
	if b, err := json.Marshal(r); err == nil {
		e.setKV(ctx, k, string(b))
	}
}

// keepStagingAutoPlan keeps plan's answers at pr's head: each env of take
// was clean on its tip, and each env of left is left to you
// (leaveStagingAuto), with the migrations its merge adds or changes there.
func (e *Engine) keepStagingAutoPlan(ctx context.Context, repo store.Repo, pr store.PR, plan staging.DeployPlan, take []staging.EnvPlan, left map[string]string) {
	migs := map[string][]string{}
	for _, ep := range plan.Envs {
		if m := slices.Concat(ep.Migrations, ep.MigrationEdits); left[ep.Env.Name] != "" && len(m) > 0 {
			slices.Sort(m)
			migs[ep.Env.Name] = slices.Compact(m)
		}
	}
	if len(take) > 0 || len(migs) > 0 {
		e.updateStagingAuto(ctx, pr, func(r *stagingAutoRecord) {
			for _, ep := range take {
				r.Clean[ep.Env.Name] = ep.Tip
			}
			maps.Copy(r.Migrations, migs)
		})
	}
	e.leaveStagingAuto(ctx, repo, pr, left, "info")
}

// leaveStagingAuto records that magnum leaves each env of left to you at
// pr's head, with why (kvPRStagingAuto, beside what it found there before
// at that head), and says so in an event per env at level: the next tick
// marks the env left, and E stays yours.
func (e *Engine) leaveStagingAuto(ctx context.Context, repo store.Repo, pr store.PR, left map[string]string, level string) {
	if len(left) == 0 {
		return
	}
	e.updateStagingAuto(ctx, pr, func(r *stagingAutoRecord) {
		for env, why := range left {
			r.Left[env] = stagingClean(why)
			delete(r.Clean, env)
			delete(r.Retry, env)
		}
	})
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	for _, env := range slices.Sorted(maps.Keys(left)) {
		why := stagingClean(left[env])
		e.event(ctx, level, prSubject(repo, pr.Number), "staging.auto_left",
			"magnum leaves "+label+" at "+textx.ShortSHA(pr.HeadSHA)+" on "+env+" to you: "+why,
			map[string]any{"env": env, "head": pr.HeadSHA, "why": why})
	}
}

// stagingAutoFailed records a failure of magnum's own deploy of pr's head
// on each of envs that may pass (why): the env's failures in a row grow by
// one, and its next try waits stagingAutoBackoff's wait for them; the
// failure after the last wait leaves the env to you at that head, with
// why and the tries. Each says so in an event.
func (e *Engine) stagingAutoFailed(ctx context.Context, repo store.Repo, pr store.PR, envs []string, why string) {
	why = stagingClean(why)
	now := e.now()
	tries := map[string]stagingAutoRetry{}
	e.updateStagingAuto(ctx, pr, func(r *stagingAutoRecord) {
		for _, env := range envs {
			rt := r.Retry[env]
			rt.Fails++
			rt.Why = why
			if rt.Fails > len(stagingAutoBackoff) {
				delete(r.Retry, env)
			} else {
				rt.At = now.Add(stagingAutoBackoff[rt.Fails-1])
				r.Retry[env] = rt
			}
			tries[env] = rt
		}
	})
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	gave := map[string]string{}
	for _, env := range slices.Sorted(maps.Keys(tries)) {
		rt := tries[env]
		if rt.Fails > len(stagingAutoBackoff) {
			gave[env] = fmt.Sprintf("%s (%s)", why, textx.Count(rt.Fails, "try", "tries"))
			continue
		}
		e.event(ctx, "info", prSubject(repo, pr.Number), "staging.auto_retry",
			fmt.Sprintf("magnum tries its deploy of %s at %s to %s again at %s (try %d failed): %s", label, textx.ShortSHA(pr.HeadSHA), env,
				waitClock(rt.At, now), rt.Fails, why),
			map[string]any{"env": env, "head": pr.HeadSHA, "why": why, "fails": rt.Fails, "at": rt.At})
	}
	e.leaveStagingAuto(ctx, repo, pr, gave, "warn")
}

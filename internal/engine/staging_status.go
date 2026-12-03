package engine

// The review daemon's read side of internal/staging: where each open PR of
// a repository with staging environments (its [[factory.repo.staging]]
// entries, a [[watch]] covering it) stands on each of them. FromApp makes
// one client (Deps.Staging) when any such repository exists, none
// otherwise, and then nothing here runs. Each tick starts every such
// repository's Refresh on a goroutine of its own, at most one per
// repository at a time (the first one clones the mirror and a later one
// fetches: never inline in the tick), with the open PRs' numbers and bases,
// and tells every open PR's Status, a pure lookup over the last Refresh,
// once the repository's first Refresh in this daemon returned. A PR's
// status is kept compactly under KVPRStaging, written when it changed and
// dropped once the PR is no longer open, so the board and `magnum staging`
// read it without git. The stop ends the Refreshes in flight, waits for
// them and then closes the client (shutdown).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
)

// Staging is the read side of internal/staging the review daemon runs on:
// *staging.Client.
type Staging interface {
	Refresh(ctx context.Context, repo string, open []staging.OpenPR) error
	Status(pr staging.PR, envs []staging.Env) []staging.EnvStatus
	// The deploy side (staging_deploy.go): a plan of a PR's merge per env,
	// the effects that deploy it on the operator's word, a step of every
	// live effect, the effects of a repository, and a cancel.
	Plan(ctx context.Context, pr staging.PR, envs []staging.Env) (staging.DeployPlan, error)
	Deploy(ctx context.Context, plan staging.DeployPlan, by string) ([]staging.EffectID, error)
	Step(ctx context.Context) error
	Effects(repo string) ([]staging.Effect, error)
	Cancel(ctx context.Context, id staging.EffectID) error
	// The stale resolutions' (staging_cleanup.go): their records kept and
	// checked, their cleanups started, after each Step; and the operator's
	// word for a cleanup that waits for it.
	Tend(ctx context.Context, repos []string) error
	ConfirmCleanup(ctx context.Context, id staging.EffectID) error
	// EnvReads is each env as the last Refresh of a repository read it
	// (its branch's last push, its newest deployment): a pure lookup.
	EnvReads(repo string, envs []staging.Env) []staging.EnvRead
	Close()
}

// stagingRefreshTimeout bounds one Refresh in the daemon. A first clone
// runs in the background on a context of its own, so this one only bounds
// a fetch and GitHub's reads.
const stagingRefreshTimeout = 10 * time.Minute

// The backoff of a repository whose Refresh panicked: a minute after the
// first panic in a row, twice as long after each next one, at most
// stagingPanicMax (the factory daemon's rule), so a bug costs no panic
// event per tick.
const (
	stagingPanicFirst = time.Minute
	stagingPanicMax   = 30 * time.Minute
)

// stagingEnvTimeout bounds the poll identity's git env of a fetch (an App
// mints a token for it).
const stagingEnvTimeout = time.Minute

// StagingRepos lists the repositories with staging environments a [[watch]]
// covers, as their [[factory.repo]] names them, in config order: the ones
// the review daemon tells the staging status of.
func StagingRepos(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	for _, r := range cfg.Factory.Repos {
		if len(r.Staging) > 0 && cfg.WatchFor(r.Repo) != nil &&
			!slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, r.Repo) }) {
			out = append(out, r.Repo)
		}
	}
	return out
}

// StagingEnvs is repo's staging environments (config.Stagings) as
// internal/staging names them, in config order; nil for none.
func StagingEnvs(cfg *config.Config, repo string) []staging.Env {
	if cfg == nil {
		return nil
	}
	var out []staging.Env
	for _, s := range cfg.Stagings(repo) {
		out = append(out, staging.Env{Name: s.Name, Branch: s.Branch})
	}
	return out
}

// KVPRStaging holds where the PR stands on its repository's staging envs
// as the review daemon last told it (StagingRecord as JSON): written when
// it changes, dropped once the PR is no longer open. The board and
// `magnum staging` read it (StagingShown); the daemon alone writes it.
func KVPRStaging(prID int64) string { return fmt.Sprintf("pr.%d.staging", prID) }

// StagingRecord is a PR's KVPRStaging: the head its envs were told for and,
// in the config's order, each env's state.
type StagingRecord struct {
	Head string       `json:"head"`
	Envs []StagingEnv `json:"envs"`
}

// StagingEnv is a PR's state on one staging env (staging.EnvStatus, what
// the board and the CLI show of it): shas, times, a run URL and the
// package's own words, never PR text.
type StagingEnv struct {
	Env    string `json:"env"`
	State  string `json:"state"`            // staging.State: latest, pushed, outdated, none, unknown
	Detail string `json:"detail,omitempty"` // pushed: staging.Detail (ci_running, ci_failed_ours, ...)
	// InTip is the PR commit staging-<env>'s tip holds: the head, or for
	// outdated an older one, Behind commits before the head.
	InTip  string `json:"in,omitempty"`
	Behind int    `json:"behind,omitempty"`
	// Ran is, for outdated, how many migrations the PR changes when InTip
	// has every one of them as the head has it (staging.EnvStatus.Ran): the
	// env ran the head's migrations, so it satisfies the deploy before the
	// merge (StagingFirst); 0 otherwise, and in a record of an older build.
	Ran int `json:"ran,omitempty"`
	// PushedAt is when the merge that brought InTip in was made, and
	// DeployedAt, for latest, when the deployment that holds it was.
	PushedAt   time.Time `json:"pushed_at,omitzero"`
	DeployedAt time.Time `json:"deployed_at,omitzero"`
	RunURL     string    `json:"run,omitempty"` // ci.yml's run on that merge
	Why        string    `json:"why,omitempty"` // unknown, or what could not be told
	// Auto is what magnum's own deploy (staging_auto.go) does with the head
	// on this env, told with the state: StagingAutoDeploys while it deploys
	// the head here by itself (the head is settled, nothing holds the
	// deploys, and the env is its target: its plan on its way, its plan
	// clean on the env's tip while it waits for its turn, or its effect
	// queued or running), StagingAutoLeft when it leaves the env to you at
	// this head, AutoWhy saying why (its merge adds or changes a migration,
	// a deploy of the head there ended failed, stopped for you or
	// cancelled, its tries failed, its base is not your own),
	// StagingAutoWaits when the env is its target but the head is not
	// settled, AutoWhy saying why (its CI has not passed at its head, with
	// the reason; a draft; a fix loop at work; a staging effect of it
	// running), never left to you; "" otherwise, while a drain or a pause
	// holds the deploys, and for a PR that is not yours.
	Auto    string `json:"auto,omitempty"`
	AutoWhy string `json:"auto_why,omitempty"`
	// AutoMigrations are, for an env magnum left to you at this head, the
	// migrations its plan's merge adds or changes there (a migration the
	// PR's base brought counts as much as one of the PR's own: the env
	// lacks it).
	AutoMigrations []string `json:"auto_migrations,omitempty"`
	// Live: the env's newest successful deployment holds InTip (latest, or
	// outdated with staging.EnvStatus.InTipLive), whose DeployedAt the
	// record then keeps.
	Live bool `json:"live,omitempty"`
	// After are, for outdated, the first paths (byte order) the commits
	// after InTip change, AfterN how many there are, AfterMigrations every
	// migration among them, and AfterRead whether that diff was read at
	// all (staging.EnvStatus.After...).
	After           []string `json:"after,omitempty"`
	AfterN          int      `json:"after_n,omitempty"`
	AfterMigrations []string `json:"after_migrations,omitempty"`
	AfterRead       bool     `json:"after_read,omitempty"`
	// By is who pushed InTip to the env, from the PR's last deploy there
	// (KVStagingLast) when that deploy pushed InTip: "you" (E, `magnum
	// staging deploy`), "magnum" (its own deploy) or staging's By (liaison,
	// factory); ByAt when that deploy ended, after its CI and confirmation
	// (the cards say the push's own time, PushedAt, not this). "" when no
	// kept deploy did.
	By   string    `json:"by,omitempty"`
	ByAt time.Time `json:"by_at,omitzero"`
	// LastClass is how the PR's last deploy of its head to the env ended
	// (StagingLast.Class: done, unconfirmed, failed, cancelled,
	// runner_lost, resolver_gave_up, needs_you), LastWhy its words; ""
	// when no kept deploy was of the head.
	LastClass string `json:"last_class,omitempty"`
	LastWhy   string `json:"last_why,omitempty"`
	// ReadAt is the repository's last good read (staging.EnvStatus.ReadAt:
	// a read that failed does not move it): a screen
	// draws a stale read's age from it at its own clock
	// (waits.ShownWhy). The record is not written again for it alone
	// (tellStagings), so it may be older on a record whose facts did not
	// change; a read that goes stale is written with the last good read,
	// which stays while it is stale. Zero in a record of an older build.
	ReadAt time.Time `json:"read_at,omitzero"`
}

// ParseStagingRecord reads a KVPRStaging value; false when it cannot be
// read or names no head.
func ParseStagingRecord(v string) (StagingRecord, bool) {
	var r StagingRecord
	if json.Unmarshal([]byte(v), &r) != nil || r.Head == "" {
		return StagingRecord{}, false
	}
	return r, true
}

// stagingRecordOf is the record of the statuses ss told for head, with
// what the PR's last deploy to each env left (lasts, by env: KVStagingLast).
func stagingRecordOf(head string, ss []staging.EnvStatus, lasts map[string]StagingLast) StagingRecord {
	r := StagingRecord{Head: head, Envs: make([]StagingEnv, 0, len(ss))}
	for _, s := range ss {
		e := StagingEnv{Env: s.Env.Name, State: string(s.State), Detail: string(s.Detail), Why: s.Why, ReadAt: s.ReadAt}
		switch s.State {
		case staging.StateLatest, staging.StatePushed, staging.StateOutdated:
			e.InTip, e.Behind, e.PushedAt, e.RunURL = s.InTip, s.Behind, s.PushedAt, s.RunURL
		}
		switch s.State {
		case staging.StateLatest:
			e.DeployedAt, e.Live = s.DeployedAt, true
		case staging.StateOutdated:
			e.Ran, e.Live = s.Ran, s.InTipLive
			if e.Live {
				e.DeployedAt = s.DeployedAt
			}
			e.After, e.AfterN, e.AfterMigrations, e.AfterRead = slices.Clone(s.After), s.AfterN, slices.Clone(s.AfterMigrations), s.AfterRead
		}
		if l, ok := lasts[s.Env.Name]; ok {
			if l.Pushed && e.InTip != "" && strings.EqualFold(l.Head, e.InTip) {
				e.By, e.ByAt = l.By, l.At
			}
			if strings.EqualFold(l.Head, head) {
				e.LastClass, e.LastWhy = l.Class, l.Why
			}
		}
		r.Envs = append(r.Envs, cleanStagingEnv(e))
	}
	return r
}

// stagings is the tick's part: every staging repository's Refresh started
// off the tick, every open PR's status told and written when it changed,
// and the records of the PRs no longer open dropped. Nothing without a
// staging client.
func (e *Engine) stagings(ctx context.Context) {
	s := e.d.Staging
	if s == nil {
		return
	}
	repos := StagingRepos(e.cfg)
	if len(repos) == 0 {
		return
	}
	e.tendStagingDeploys(ctx, s)  // staging_events.go
	e.tendStagingResolves(ctx, s) // staging_resolve.go
	records, err := e.st.KVValues(ctx, "pr.*.staging")
	if err != nil {
		e.warnUnlessStopped(ctx, err, "staging: read the records")
		return
	}
	autos, err := e.st.KVValues(ctx, kvStagingAutos) // staging_auto.go: the envs magnum's own deploys left to you
	if err != nil {
		e.warnUnlessStopped(ctx, err, "staging: read the automatic deploys' records")
		return
	}
	lasts, err := e.st.KVValues(ctx, KVStagingLasts) // staging_events.go: each PR's last deploy to each env
	if err != nil {
		e.warnUnlessStopped(ctx, err, "staging: read the last deploys")
		return
	}
	keep, sweep := map[string]bool{}, true
	for _, repo := range repos {
		r, err := e.st.RepoByFullName(ctx, repo)
		if errors.Is(err, store.ErrNotFound) {
			continue // not polled yet: no PR to tell
		}
		if err == nil {
			var prs []store.PR
			if prs, err = e.st.ListPRs(ctx, store.PRFilter{RepoID: r.ID, GHOpen: true}); err == nil {
				e.tellStagings(ctx, s, r, prs, stagingReads{records: records, autos: autos, lasts: lasts}, keep)
				continue
			}
		}
		e.warnUnlessStopped(ctx, err, "staging: read the open PRs", "repo", repo)
		sweep = false // its PRs are not known: drop nothing this tick
	}
	e.keepStagingEnvs(ctx, s, repos)
	if !sweep {
		return
	}
	for _, k := range slices.Sorted(maps.Keys(records)) {
		var id int64
		if _, err := fmt.Sscanf(k, "pr.%d.staging", &id); err == nil && KVPRStaging(id) == k && !keep[k] {
			e.delKV(ctx, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(autos)) {
		var id int64
		if _, err := fmt.Sscanf(k, "pr.%d.staging_auto", &id); err == nil && kvPRStagingAuto(id) == k && !keep[k] {
			e.delKV(ctx, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(lasts)) {
		if !keep[k] {
			e.delKV(ctx, k)
		}
	}
}

// stagingReads are a tick's reads of the staging records, by key: the PRs'
// statuses (KVPRStaging), what magnum's own deploys found
// (kvPRStagingAuto) and each PR's last deploy to each env (KVStagingLast).
type stagingReads struct {
	records, autos, lasts map[string]string
}

// KVStagingEnvs holds the staging envs as the review daemon's last Refresh
// of each staging repository read them (a list of StagingEnvRead as JSON,
// in the config's order): when each branch's tip was made and when its
// newest deployment was, so the factory screen flags an env that takes
// pushes but records no deployment (StagingEnvRead.Stalled), Jenkins
// stuck, with no read of GitHub of its own. Written when it changes; a
// repository whose Refresh has not returned in this daemon keeps the
// entries a restart left. The daemon alone writes it.
const KVStagingEnvs = "staging.envs"

// StagingStallAfter is how old an env's newest deployment may be while
// its branch takes pushes before the env is stalled (StagingEnvRead.Stalled).
const StagingStallAfter = 24 * time.Hour

// StagingStallGrace is how long after the first push since an env's newest
// deployment the env may still record none before it is stalled: twice
// the deploy's confirm bound (staging.ConfirmAfterCI, 50 minutes), since
// Jenkins waits up to that long for ci.yml and the confirm step then waits
// as long again for the deployment. A deploy on its normal path records
// its deployment within it, so it never reads as stalled meanwhile.
const StagingStallGrace = 2 * staging.ConfirmAfterCI

// StagingEnvRead is a staging env as KVStagingEnvs keeps it: its
// repository and name, when its branch's tip was made (its last push, near
// enough), when its newest deployment was created, whatever its status
// (zero: none listed), and when the first push after that deployment was
// made (zero: none since).
type StagingEnvRead struct {
	Repo        string    `json:"repo"`
	Env         string    `json:"env"`
	TipAt       time.Time `json:"tip_at,omitzero"`
	DeployedAt  time.Time `json:"deployed_at,omitzero"`
	FirstPushAt time.Time `json:"first_push_at,omitzero"`
}

// Stalled reports whether r's env, at now, has recorded no deployment for
// more than StagingStallAfter and none since a push that is older than
// StagingStallGrace: nothing deploys it, so a deploy there stays pushed
// and unconfirmed, whatever magnum does. A deploy on its way (its push
// younger than the grace) never stalls an env that was idle for long.
func (r StagingEnvRead) Stalled(now time.Time) bool {
	return !r.DeployedAt.IsZero() && now.Sub(r.DeployedAt) > StagingStallAfter && r.FirstPushAt.After(r.DeployedAt) &&
		now.Sub(r.FirstPushAt) > StagingStallGrace
}

// ParseStagingEnvs reads a KVStagingEnvs value; nil when it cannot be read.
func ParseStagingEnvs(v string) []StagingEnvRead {
	var out []StagingEnvRead
	if json.Unmarshal([]byte(v), &out) != nil {
		return nil
	}
	return out
}

// keepStagingEnvs writes KVStagingEnvs from s's last read of each of repos
// whose Refresh returned in this daemon (the others keep what the record
// held), its envs whose deployments are readable alone, when it changed.
func (e *Engine) keepStagingEnvs(ctx context.Context, s Staging, repos []string) {
	old, _, err := e.st.GetKV(ctx, KVStagingEnvs)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "staging: read the envs' record")
		return
	}
	prev := ParseStagingEnvs(old)
	out := []StagingEnvRead{}
	for _, repo := range repos {
		e.stagingMu.Lock()
		read := e.stagingRead[strings.ToLower(repo)]
		e.stagingMu.Unlock()
		if !read {
			out = append(out, slices.DeleteFunc(slices.Clone(prev), func(p StagingEnvRead) bool { return !strings.EqualFold(p.Repo, repo) })...)
			continue
		}
		for _, r := range s.EnvReads(repo, StagingEnvs(e.cfg, repo)) {
			if r.Readable {
				out = append(out, StagingEnvRead{Repo: repo, Env: r.Env.Name, TipAt: r.TipAt.UTC(), DeployedAt: r.DeployedAt.UTC(),
					FirstPushAt: r.FirstPushAt.UTC()})
			}
		}
	}
	if b, err := json.Marshal(out); err == nil && string(b) != old {
		e.setKV(ctx, KVStagingEnvs, string(b))
	}
}

// tellStagings starts repo's Refresh with its open PRs and, once one
// returned in this daemon, writes each PR's status that changed from
// reads' records, with who pushed what each env holds and how the PR's
// last deploy of its head there ended (reads' lasts), and what magnum's own
// deploy does with its head on each env (staging_auto.go: reads' autos are
// the envs it left to you), and starts the one automatic deploy this pass
// may start, off the tick; every PR's keys go into keep.
func (e *Engine) tellStagings(ctx context.Context, s Staging, r store.Repo, prs []store.PR, reads stagingReads, keep map[string]bool) {
	repo := r.FullName()
	e.startStagingRefresh(ctx, s, repo, prs)
	e.stagingMu.Lock()
	read := e.stagingRead[strings.ToLower(repo)]
	e.stagingMu.Unlock()
	envs := StagingEnvs(e.cfg, repo)
	var auto *stagingAutoPass
	if read {
		auto = e.newStagingAutoPass(ctx, s, r, envs, prs, reads.autos)
	}
	for _, pr := range prs {
		k := KVPRStaging(pr.ID)
		keep[k], keep[kvPRStagingAuto(pr.ID)] = true, true
		for _, env := range envs {
			keep[KVStagingLast(repo, pr.Number, env.Name)] = true
		}
		if !read { // "no refresh yet" on every env: the record a restart left stands
			continue
		}
		ss := s.Status(staging.PR{Repo: repo, Number: pr.Number, Head: pr.HeadSHA, Base: deref(pr.BaseRef)}, envs)
		rec := stagingRecordOf(pr.HeadSHA, ss, stagingLastsOf(reads.lasts, repo, pr.Number, envs))
		auto.mark(ctx, pr, ss, &rec, reads.records[k])
		if v, changed := stagingRecordChanged(rec, reads.records[k]); changed {
			e.setKV(ctx, k, v)
		}
	}
	auto.start(ctx, s)
}

// stagingRecordChanged is rec as KVPRStaging's value, and whether it
// differs from prev, the value the registry holds, in more than its read
// times: a new read that tells the same writes nothing, so the records are
// not written again at every Refresh.
func stagingRecordChanged(rec StagingRecord, prev string) (string, bool) {
	b, err := json.Marshal(rec)
	if err != nil {
		return "", false
	}
	v := string(b)
	if v == prev {
		return v, false
	}
	old, ok := ParseStagingRecord(prev)
	if !ok || len(old.Envs) != len(rec.Envs) {
		return v, true
	}
	same := rec
	same.Envs = slices.Clone(rec.Envs)
	for i := range same.Envs {
		same.Envs[i].ReadAt = old.Envs[i].ReadAt
	}
	if b, err := json.Marshal(same); err == nil && string(b) == prev {
		return v, false
	}
	return v, true
}

// startStagingRefresh starts repo's Refresh with prs on a goroutine of its
// own, on ctx bounded by stagingRefreshTimeout, unless one runs; when it
// returns, the repository counts as read, and a failure is logged once
// per cause.
func (e *Engine) startStagingRefresh(ctx context.Context, s Staging, repo string, prs []store.PR) {
	k := strings.ToLower(repo)
	e.stagingMu.Lock()
	if e.stagingBusy[k] || ctx.Err() != nil || e.stagingCtx.Err() != nil || e.now().Before(e.stagingRetryAt[k]) {
		e.stagingMu.Unlock()
		return
	}
	e.stagingBusy[k] = true
	e.stagingMu.Unlock()
	open := make([]staging.OpenPR, 0, len(prs))
	for _, p := range prs {
		open = append(open, staging.OpenPR{Number: p.Number, Base: deref(p.BaseRef)})
	}
	e.stagingWG.Go(func() {
		defer func() {
			e.stagingMu.Lock()
			delete(e.stagingBusy, k)
			e.stagingRead[k] = true
			e.stagingMu.Unlock()
		}()
		panicked := e.safely(ctx, "staging refresh", repo, func() {
			rctx, cancel := context.WithTimeout(ctx, stagingRefreshTimeout)
			defer cancel()
			defer context.AfterFunc(e.stagingCtx, cancel)()
			e.noteStagingRefresh(rctx, repo, s.Refresh(rctx, repo, open))
		}, nil)
		e.stagingMu.Lock()
		defer e.stagingMu.Unlock()
		if !panicked {
			delete(e.stagingPanics, k)
			delete(e.stagingRetryAt, k)
			return
		}
		e.stagingPanics[k]++
		e.stagingRetryAt[k] = e.now().Add(stagingBackoff(e.stagingPanics[k]))
	})
}

// noteStagingRefresh logs repo's failed Refresh once while its cause stays
// the same, and that it reads again after one.
func (e *Engine) noteStagingRefresh(ctx context.Context, repo string, err error) {
	k := strings.ToLower(repo)
	if err != nil && isStop(ctx, err) {
		return
	}
	msg := ""
	if err != nil {
		msg = execx.Redact(err.Error())
	}
	e.stagingMu.Lock()
	last := e.stagingLogged[k]
	if msg == "" {
		delete(e.stagingLogged, k)
	} else {
		e.stagingLogged[k] = msg
	}
	e.stagingMu.Unlock()
	switch {
	case msg != "" && msg != last:
		e.log.Warn("staging: the status refresh failed; the PRs' staging status says why", "repo", repo, "err", msg)
	case msg == "" && last != "":
		e.log.Info("staging: the status refresh reads again", "repo", repo)
	}
}

// stopStaging ends the Refreshes in flight, waits for them at most wait,
// and then closes the client: its background clones end, and its env
// flocks are let go. No Refresh starts after it.
func (e *Engine) stopStaging(wait time.Duration) {
	e.stagingStop()
	defer e.closeMerges()
	if e.d.Staging == nil {
		return
	}
	done := make(chan struct{})
	go func() { e.stagingWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(wait):
		e.log.Warn("staging: a status refresh did not stop in time; closing the client under it", "wait", wait)
	}
	e.d.Staging.Close()
}

// stagingFromApp is the review daemon's staging client (FromApp) on
// stagingDepsOf's deps, b's parts bound to the engine once it exists, when
// a watched repository has staging environments; nil otherwise, for a dry
// run and for a tagged App (a replay, the factory's local review).
func stagingFromApp(a *app.App, b *stagingBound) Staging {
	cfg := a.Config
	if cfg == nil || a.DryRun || a.AgentTag != "" || a.Runner == nil || len(StagingRepos(cfg)) == 0 {
		return nil
	}
	return staging.New(stagingDepsOf(a, b))
}

// mergesFromApp is the review daemon's check of base merges in the
// repositories' mirrors (Deps.Merges, base_merge_git.go) under [staging]
// mirror_dir, which Load sets to <state dir>/staging when the config names
// none: the staging client s when there is one, else a client of its own
// on the same mirrors, its git (stagingRunner), its fetch's env (each
// repository's poll identity's) and b's reader of where a head's links
// lead (Steering), which serves only Merge: a watched repository's mirror
// is cloned there at its first base merge. nil for a dry run (git's merge
// writes objects into the mirror) and for a tagged App (a replay, the
// factory's local review), and without a mirror_dir (no valid layout).
// owned: the client is its own, which the daemon's stop closes.
func mergesFromApp(a *app.App, s Staging, b *stagingBound) (m BaseMerges, owned bool) {
	cfg := a.Config
	if cfg == nil || cfg.Staging.MirrorDir == "" || a.DryRun || a.AgentTag != "" || a.Runner == nil {
		return nil, false
	}
	if s != nil {
		if m, ok := s.(BaseMerges); ok {
			return m, false
		}
	}
	ids := &stagingIDs{a: a, warned: map[string]string{}}
	return staging.New(staging.Deps{
		Git:        staging.NewGit(stagingRunner{a.Runner}),
		Mirror:     staging.MirrorDir(cfg.Staging.MirrorDir),
		MirrorRoot: staging.MirrorRoot(cfg.Staging.MirrorDir),
		GitEnv:     ids.gitEnv,
		Steering:   steeringOf(b.kinds),
		Log:        a.Logger,
	}), true
}

// closeMerges closes the client of base merges' checks when FromApp made
// it for them alone (Deps.mergesOwned): its background clones end. The
// staging client's own close (stopStaging) covers the one they share.
func (e *Engine) closeMerges() {
	if c, ok := e.d.Merges.(interface{ Close() }); ok && e.d.mergesOwned {
		c.Close()
	}
}

// stagingRunner runs the mirrors' git in the C locale, since
// internal/staging reads git's English answers ("not a git repository"),
// and quiet (logged at Debug), since it runs every minute and Refresh
// reports its failures itself.
type stagingRunner struct{ execx.Runner }

func (r stagingRunner) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	env := make(map[string]string, len(c.Env)+1)
	maps.Copy(env, c.Env)
	env["LC_ALL"] = "C"
	c.Env, c.Quiet = env, true
	return r.Runner.Run(ctx, c)
}

// stagingIDs are the poll identities the staging status reads as: the
// watch's poll_identity (else its identity) of each repository.
type stagingIDs struct {
	a      *app.App
	mu     sync.Mutex
	warned map[string]string // by repository: the cause last logged
}

// identity is repo's poll identity's name ("" = no watch covers it).
func (s *stagingIDs) identity(repo string) string {
	if w := s.a.Config.WatchFor(repo); w != nil {
		return cmp.Or(w.PollIdentity, w.Identity)
	}
	return ""
}

// client is repo's poll identity's GitHub client; nil for none.
func (s *stagingIDs) client(repo string) *github.Client {
	if s.a.GitHub == nil {
		return nil
	}
	return s.a.GitHub(s.identity(repo))
}

// gitEnv is staging.Deps.GitEnv: repo's poll identity's env (an App's gh
// config dir with a fresh token, GH_HOST pinned), which gh, git's only
// credential helper there, reads its login from; nil when there is none,
// and the fetch then reads nothing (logged once per cause).
func (s *stagingIDs) gitEnv(repo string) map[string]string {
	name := s.identity(repo)
	src := s.a.Identities[name]
	if src == nil {
		s.warn(repo, fmt.Errorf("identity %q is not configured", name))
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), stagingEnvTimeout)
	defer cancel()
	env, err := src.Env(ctx)
	if err != nil {
		s.warn(repo, err)
		return nil
	}
	s.mu.Lock()
	delete(s.warned, repo)
	s.mu.Unlock()
	return env
}

func (s *stagingIDs) warn(repo string, err error) {
	msg := execx.Redact(err.Error())
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.warned[repo] == msg {
		return
	}
	s.warned[repo] = msg
	if s.a.Logger != nil {
		s.a.Logger.Warn("staging: no git env for the status fetch", "repo", repo, "err", msg)
	}
}

// StagingShown is what a reader shows of a PR's staging status, per env of
// envs (the config's, in its order; nil without any): the env's state in
// rec, or unknown, Why saying so, when there is no record (ok false) or
// the record lacks the env (not read yet), it was told for another head
// than head (the head moved since; the daemon's next tick tells it), or
// the daemon's last tick (lastTick; zero: it never ran) is more than
// staging.StaleAfter before now, so the record no longer follows staging.
func StagingShown(rec StagingRecord, ok bool, envs []staging.Env, head string, lastTick, now time.Time) []StagingEnv {
	if len(envs) == 0 {
		return nil
	}
	why := StagingStale(lastTick, now)
	switch {
	case why != "":
	case !ok:
		why = "not read yet"
	case rec.Head != head:
		why = staging.HeadMoved
	}
	out := make([]StagingEnv, len(envs))
	for i, env := range envs {
		j := slices.IndexFunc(rec.Envs, func(e StagingEnv) bool { return e.Env == env.Name })
		switch {
		case why != "":
			out[i] = StagingEnv{Env: env.Name, State: string(staging.StateUnknown), Why: why}
		case j < 0:
			out[i] = StagingEnv{Env: env.Name, State: string(staging.StateUnknown), Why: "not read yet"}
		default:
			out[i] = cleanStagingEnv(rec.Envs[j])
		}
	}
	return out
}

// StagingFirst is the migrations a PR at head must take to a staging
// before its merge: staging.DeployBeforeMerge over files, the head's file
// list (store.PRFilesOf, which the poll writes from GitHub's Details), and
// shown, the envs as StagingShown shows them (unknown, and a state word
// this build does not know, hold nothing back; an outdated one whose Ran
// says it ran the head's migrations holds nothing back either), every one
// in byte order and its control characters spaces; nil when it need not,
// or files is another head's or not listed (listed false). The board says it in
// staging.DeployBeforeMergeWords on the wait on your merge the look's idle
// verdict leaves (OpenMergeIsYours), as the factory screen does from the
// same rows.
func StagingFirst(files store.PRFiles, listed bool, head string, shown []StagingEnv) []string {
	if !listed || files.HeadSHA != head || len(shown) == 0 {
		return nil
	}
	ms, needed := staging.DeployBeforeMerge(files.Paths, StagingStatusesOf(shown))
	if !needed {
		return nil
	}
	// ms is the rule's own list, in byte order of the raw paths. Cleaning can
	// make two hostile paths one name or reorder them: only the look of the
	// words changes, never whether a deploy is asked.
	for i, m := range ms {
		ms[i] = stagingClean(m)
	}
	return ms
}

// StagingUnread is staging's line for a PR at head whose deploy before the
// merge StagingFirst does not ask only because envs magnum cannot read may
// hold the head (staging.UnreadBeforeMerge over files and shown, its
// control characters spaces): "it changes db/migrate/a.rb; magnum cannot
// read the stagings yet (the head moved since the last read), so it cannot
// tell whether the migration ran on one". "" otherwise, and when files is
// another head's or not listed. The board's card and the factory's card
// say it.
func StagingUnread(files store.PRFiles, listed bool, head string, shown []StagingEnv) string {
	if !listed || files.HeadSHA != head || len(shown) == 0 {
		return ""
	}
	return stagingClean(staging.UnreadBeforeMerge(files.Paths, StagingStatusesOf(shown)))
}

// StagingStatusesOf are shown, a PR's envs as StagingShown shows them, as
// internal/staging's statuses for its rules (DeployBeforeMerge,
// UnreadBeforeMerge): a state word this build does not know is unknown,
// keeping its why; an outdated one keeps the older commit its env holds
// and how many of the head's migrations ran there (Ran).
func StagingStatusesOf(shown []StagingEnv) []staging.EnvStatus {
	out := make([]staging.EnvStatus, len(shown))
	for i, s := range shown {
		st := staging.State(s.State)
		switch st {
		case staging.StateLatest, staging.StatePushed, staging.StateOutdated, staging.StateNone:
		default:
			st = staging.StateUnknown
		}
		out[i] = staging.EnvStatus{Env: staging.Env{Name: s.Env}, State: st, Detail: staging.Detail(s.Detail), Why: s.Why}
		if st == staging.StateOutdated {
			out[i].InTip, out[i].Behind, out[i].Ran = s.InTip, s.Behind, s.Ran
		}
	}
	return out
}

// cleanStagingEnv is e with no control character in its words (a failing
// job's paths come from the PR's files) and its run only as an https page.
func cleanStagingEnv(e StagingEnv) StagingEnv {
	clean := stagingClean
	e.Env, e.State, e.Detail, e.InTip, e.Why = clean(e.Env), clean(e.State), clean(e.Detail), clean(e.InTip), clean(e.Why)
	e.Auto, e.AutoWhy = clean(e.Auto), clean(e.AutoWhy)
	e.By, e.LastClass, e.LastWhy = clean(e.By), clean(e.LastClass), clean(e.LastWhy)
	for _, l := range [][]string{e.AutoMigrations, e.After, e.AfterMigrations} {
		for i, p := range l {
			l[i] = clean(p)
		}
	}
	if u := clean(e.RunURL); u != e.RunURL || !strings.HasPrefix(u, "https://") || strings.ContainsAny(u, " ") {
		e.RunURL = ""
	}
	return e
}

// stagingClean is s with every control character a space: staging's
// words may name a PR's paths.
func stagingClean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// StagingStale is why the daemon's staging records no longer follow
// staging at now, its last tick being lastTick: "the daemon has not run"
// (zero), "stale: the daemon's last tick is 1h old" (more than
// staging.StaleAfter ago); "" while they do.
func StagingStale(lastTick, now time.Time) string {
	age := now.Sub(lastTick)
	switch {
	case lastTick.IsZero():
		return "the daemon has not run"
	case age <= staging.StaleAfter:
		return ""
	}
	s := strings.TrimSuffix(age.Round(time.Minute).String(), "0s")
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return "stale: the daemon's last tick is " + s + " old"
}

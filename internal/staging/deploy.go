package staging

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/execx"
)

// A staging deploy, on the operator's confirmed word: Plan shows what it
// would do on each env, Deploy starts one effect per env, and Step advances
// every live effect one step a tick. An effect is a journal beside the
// mirror (<mirror_dir>/<owner>/<repo>.deploys/<id>.json), the source of
// truth: each step writes begin, does its work and writes ok or fail, and a
// restart resumes at the recorded step, whose guard runs again before it
// acts. The steps:
//
//  1. claim: the env's flock (<env>.lock in the deploys dir), held across
//     processes for the effect's life: one effect per repository and env
//     runs at a time; the others wait, queued.
//  2. plan: the tip and the PR's head again. A head that moved fails it; a
//     head the tip holds already is done, "already there".
//  3. merge: `git merge-tree --write-tree <tip> <head>`. When the tip moved
//     since the operator's plan and the merge adds migrations, changes
//     migrations it does not add, or changes .github/workflows paths, the
//     plan did not show, it stops: needs you.
//     Clean, `git commit-tree` makes [tip, head] with the bot as author and
//     committer (CommitIdentity); a conflict goes to the Resolver (at most 2
//     tries), whose merge enters the mirror by its objects, never a fetch.
//  4. verify: the merge is a commit whose parents are exactly [tip, head]
//     and whose tree is a fresh merge-tree's of them, or differs from it
//     only in its conflicted paths; the head is still the plan's; a tip that
//     moved on merges again (at most 2 times, push's included).
//  5. push: PushEnv, then verify's checks again from what the remote and
//     the mirror say right then (never the journal alone), the allowlist
//     again, and the plain push `git push origin
//     <sha>:refs/heads/staging-<env>`, never forced. A rejection because the
//     tip moved merges again; a branch that already holds the merge is not
//     pushed again.
//  6. watch: ci.yml's run on the merge; a failure fails the effect.
//  7. confirm: a deployment of the env whose history holds the merge ends
//     it done; none ConfirmAfterCI after CI passed ends it done, "pushed,
//     not confirmed".
//
// A passing failure at a step (a fetch, a git command, a read of GitHub or
// of the resolver, a push) tries again after 30 s, 1, 2, 4 and 8 minutes; a
// step still failing failBudget after its first failure ends the effect
// (failed before the push, "pushed, not confirmed" after it). A definite
// failure (a merge the mirror lacks or that verify refuses, the allowlist,
// the commit identity, PushEnv's refusal) ends it at once, and a resolver's
// job or ci.yml that runs too long ends its wait: no effect holds its env
// for ever. A cancel stops an effect at once and it never pushes
// after; a cancel after the push stops only the watching: a deploy never
// reverts a push.
//
// The resolver's merge is handed off, not fetched: a fetch from its full
// clone sends a thin pack whose deltas are against blobs the treeless
// mirror never had, which it may not fetch lazily, so it cannot index it.
// The hand-off only reads the resolver's repository (cat-file and ls-tree,
// no hook, no lazy fetch, no optional lock): the commit, whose parents must
// be [tip, head] before anything is written, its tree, and its mode and
// blob at each path merge-tree's merge of the tip and the head conflicts
// in. It writes those blobs into the mirror (each id checked), builds
// merge-tree's tree with them in a temporary index in the mirror's own
// directory (gone after, before when a killed run left it, and when the
// effect ends), and only when that tree is the commit's does it write the
// commit's own bytes, the same sha, and hold it at the effect's resolved
// ref. No command of the hand-off in the mirror fetches lazily. A merge
// whose tree differs changed a path beyond the conflicts: it is refused,
// naming the paths, nothing pushed. It needs git 2.51 or later (cat-file's
// %(objectmode)): an older git, by its `git version` (or, unread, by
// cat-file's failure), ends the effect at once.

// EffectID names a deploy effect: <env>-<pr>-<time>-<random>, lower-case
// letters, digits and dashes.
type EffectID string

// The steps of an effect, in order (Effect.Step).
const (
	StepClaim   = "claim"
	StepPlan    = "plan"
	StepMerge   = "merge"
	StepVerify  = "verify"
	StepPush    = "push"
	StepWatch   = "watch"
	StepConfirm = "confirm"
	// StepBuild is a cleanup's, where a deploy has merge: its commit made
	// in the mirror (cleanup.go).
	StepBuild = "build"
)

// KindCleanup is the kind of an effect that cleans a stale resolution
// (cleanup.go).
const KindCleanup = "cleanup"

// The phases of a step, as Deps.Event gets them.
const (
	PhaseBegin = "begin"
	PhaseOK    = "ok"
	PhaseFail  = "fail"
)

// The states of an effect (Effect.State). Queued and running are live; the
// others end it.
const (
	// EffectQueued: another effect runs on the env; this one waits.
	EffectQueued = "queued"
	// EffectRunning: it holds the env and advances a step at each Step.
	EffectRunning = "running"
	// EffectNeedsYou: it stopped before anything was pushed, for the
	// operator: the tip moved and the merge now brings migrations or
	// workflow changes the plan did not show. A new plan and Deploy of the
	// same PR and head resumes it.
	EffectNeedsYou = "needs you"
	// EffectFailed: it ended on a failure, Why says which; before the push
	// step nothing was pushed.
	EffectFailed = "failed"
	// EffectCancelled: the operator cancelled it; a push before the cancel
	// stands.
	EffectCancelled = "cancelled"
	// EffectDone: pushed, CI passed, and a deployment holds the merge, or
	// Why starts with NotConfirmed.
	EffectDone = "done"
)

// NotConfirmed starts the Why of an effect done without a deployment that
// holds its merge: none ConfirmAfterCI after ci.yml passed, or the
// deployments are not readable.
const NotConfirmed = "pushed, not confirmed"

// Who asks for a deploy (Deploy's by), recorded in the journal and every
// Event; never inferred.
const (
	ByCLI     = "cli"
	ByLiaison = "liaison"
	ByFactory = "factory"
	// ByMagnum is magnum itself: a stale resolution's cleanup (cleanup.go).
	ByMagnum = "magnum"
	// ByAuto is the review daemon's own decision to deploy: the settled
	// head of the operator's own PR, to an env that held an older head of
	// it (or to the first env, for a PR on none), on a plan that adds and
	// changes no migration (the engine's staging_auto.go).
	ByAuto = "auto"
)

// The states of a resolver's job (ResolveResult.State).
const (
	ResolveRunning = "running"
	ResolveDone    = "done"
	ResolveFailed  = "failed"
)

// ResolvePhaseAgent is the phase of a running resolver job from the start of
// its agent on, once the merge is prepared (the engine's phases).
const ResolvePhaseAgent = "agent"

// KVResolves matches the rows of the resolver's jobs in the review registry's
// kv (KVResolve), for one KVValues read. The engine writes them (its
// resolveJob).
const KVResolves = "staging.resolve.*"

// KVResolve is the key of job id's row.
func KVResolve(id string) string { return "staging.resolve." + id }

// ResolverPanes is the pane of the agent of each running resolver job by the
// id of the job's slot, among values (a KVValues read of KVResolves): "" while
// the agent starts, before the job records its run and its pane. A job that
// still prepares its merge has no agent, so it is not named. The agent's
// session is in a registry of the job's own, so the review registry's sessions
// do not name its pane.
func ResolverPanes(values map[string]string) map[int64]string {
	panes := map[int64]string{}
	for k, v := range values {
		var j struct {
			ID     string `json:"id"`
			State  string `json:"state"`
			Phase  string `json:"phase"`
			SlotID int64  `json:"slot_id"`
			Pane   string `json:"pane"`
			Run    string `json:"run"`
		}
		if json.Unmarshal([]byte(v), &j) != nil || KVResolve(j.ID) != k || j.State != ResolveRunning || j.SlotID == 0 {
			continue
		}
		if j.Pane != "" || j.Phase == ResolvePhaseAgent && j.Run == "" {
			panes[j.SlotID] = j.Pane
		}
	}
	return panes
}

// The bounds of a deploy.
const (
	// maxRemerges is how many times an effect merges again after the tip
	// moved, verify's and push's together; one more move fails it.
	maxRemerges = 2
	// maxResolves is how many resolver jobs an effect starts at most.
	maxResolves = 2
	// lockWait is how long a step waits for the mirror's flock (a Refresh's
	// fetch) before it tries again at the next Step.
	lockWait = 2 * time.Minute
	// keepEnded is how long an ended effect's journal is kept.
	keepEnded = 30 * 24 * time.Hour
	// maxListed is how many paths a Why names; the rest are counted.
	maxListed = 10
	// maxIdent bounds the commit identity's name and email, in bytes.
	maxIdent = 200
	// maxWhy bounds a Why taken from another component (the resolver).
	maxWhy = 200
	// failBudget is how long a step may keep failing (a fetch, a git
	// command, a read of GitHub or of the resolver, a push), trying again
	// after each of retryWaits, before its next failure ends the effect.
	failBudget = 15 * time.Minute
	// resolveWait is how long a resolver's job may run before the effect
	// fails, the job cancelled.
	resolveWait = 2 * time.Hour
	// watchFor is how long after the push watch waits for ci.yml to end
	// before it goes on to confirm.
	watchFor = 2 * time.Hour
	// maxStored is how many conflicted paths a journal keeps; maxPlanPaths
	// how many migrations a plan may show (the journal keeps them all).
	maxStored    = 100
	maxPlanPaths = 1000
	// envNameMax bounds an env's name so its effect ids stay ids (idRe).
	envNameMax = 32
)

// DeployPlan is what a deploy of PR would do on each env, for the operator
// to confirm before Deploy.
type DeployPlan struct {
	PR   PR
	Envs []EnvPlan
	At   time.Time
}

// EnvPlan is a deploy's plan on one env: the branch's tip, whether the PR's
// head merges into it cleanly (else the conflicted paths), the migrations
// the merge adds (db/migrate files it adds against the tip), the ones it
// changes without adding them (MigrationEdits: an edit, a removal or a
// type change of a migration file the tip has, which an older head of the
// PR or another merge brought there: Jenkins ran it, and a migration that
// ran never runs again, so the env's database would keep the old version),
// and whether it changes any .github/workflows path. Why says why the env has no plan (no
// such branch, the merge could not be read, the head is on the branch
// already: "already there"); Deploy refuses such an env. The paths are as
// git lists them, not made safe for a terminal. Stale names the env's stale
// resolutions (resolution.go) and whether magnum's cleanup runs first or
// they wait for the operator; "" for none.
type EnvPlan struct {
	Env            Env
	Tip            string
	Clean          bool
	Conflicts      []string
	Migrations     []string
	MigrationEdits []string
	Workflows      bool
	Why            string
	Stale          string
}

// Effect is a deploy effect as the screens see it: its step and state, why,
// the merge's sha once made, ci.yml's run, and Try, the merge's try (1, and
// one more after each move of the tip). Seq is the journal write it was
// read at: each write counts one more. With an Event it is the write that
// recorded the event, so (ID, Seq, step, phase) keys a delivery: Deps.Event
// is at least once, and a repeat carries the same key.
//
// Kind is "" for a deploy and KindCleanup for the cleanup of a stale
// resolution (cleanup.go), whose PR is the PR its resolved merge deployed
// (Number 0 when not known), whose Merge is its own commit once built, and
// which also carries the merge it cleans (Cleans), the record's PRs, the
// paths it changes, whether it waits for the operator's word (Await) and
// how ci.yml ended on its commit (CI: "passed", "failed", watch's note, or
// "" before).
type Effect struct {
	ID               EffectID
	Kind             string
	Repo             string
	Env              Env
	PR               PR
	By               string
	Step, State, Why string
	Merge, RunURL    string
	Try              int
	Started, Updated time.Time
	Seq              int
	Cleans           string
	PRs              []int
	Paths            []string
	Await            bool
	CI               string
}

// Resolver resolves a deploy's merge conflict in a repository of its own.
// Result on a job it does not know answers failed.
type Resolver interface {
	// Start starts a job and returns at once.
	Start(ctx context.Context, r ResolveRequest) (job string, err error)
	// Result is the job's state: running, done (MergeSHA in Dir) or failed
	// (Why).
	Result(ctx context.Context, job string) (ResolveResult, error)
	// Cancel stops the job: the deploy stopped, or merges again.
	Cancel(ctx context.Context, job string) error
}

// ResolveRequest asks for the merge of Head into Target (staging-<env>) at
// TargetTip, as [TargetTip, Head]: Ref is owner/repo#N, Effect the effect's
// id, Try 1 or 2.
type ResolveRequest struct {
	Repo, Ref, Target, TargetTip, Head, Effect string
	Try                                        int
}

// ResolveResult is a job's state. Done: MergeSHA is the merge, a commit in
// the local repository at Dir (an absolute path, its git dir or its work
// tree), which Deploy only reads: it writes the merge's blobs at the
// conflicted paths and its commit into the mirror once merge-tree's tree
// with those blobs is the commit's, never fetching from Dir. The resolver
// keeps the commit there until the effect is past verify or cancelled. Why
// also carries what the resolver checked. Failed with Again: the job asks
// for the effect's next try, which the deploy starts on the same tip and
// head while it has one left (maxResolves), instead of ending: its agent
// gave up on what the next try does not meet (MySQL's 3730 in its schema
// load, which the next try's emptied databases cannot meet).
type ResolveResult struct {
	State, MergeSHA, Why, Dir string
	Again                     bool
}

// PushEnv is called right before each push of mergeSHA to target
// (staging-<env>): it refuses by its own rules (a merge's .github/workflows
// paths) or returns the push's env, the bot's credentials.
type PushEnv func(ctx context.Context, repo, mergeSHA, target string) (map[string]string, error)

// errNotDeployable is what Plan and Deploy answer when the Git cannot
// deploy (no deployGit).
var errNotDeployable = errors.New("staging: this git cannot deploy")

// checkPR refuses a PR a deploy cannot name exactly: owner/name, a number
// and a full head sha.
func checkPR(pr PR) error {
	owner, name, ok := strings.Cut(pr.Repo, "/")
	switch {
	case !ok || !validPart(owner) || !validPart(name):
		return fmt.Errorf("staging: %q is not owner/name", pr.Repo)
	case pr.Number <= 0:
		return fmt.Errorf("staging: PR number %d", pr.Number)
	case !isOID(pr.Head):
		return fmt.Errorf("staging: PR #%d's head %q is no full sha", pr.Number, pr.Head)
	}
	return nil
}

// deployPR is pr as a deploy keeps it: no commit list.
func deployPR(pr PR) PR {
	pr.Commits = nil
	return pr
}

// deployDeps is the repository's mirror dir and the deploy's git.
func (c *Client) deployDeps(repo string) (string, deployGit, error) {
	g, ok := c.d.Git.(deployGit)
	if !ok {
		return "", nil, errNotDeployable
	}
	if c.d.GitHub == nil {
		return "", nil, errors.New("staging: no GitHub configured")
	}
	dir, ok := c.d.Mirror(repo)
	if !ok {
		if dir != "" {
			return "", nil, errors.New("staging " + repo + ": " + WhyVolumeNotMounted)
		}
		return "", nil, errors.New("staging " + repo + ": no staging mirror is configured")
	}
	return dir, g, nil
}

// gitEnv is the fetch's env of repo (GitEnv), or why there is none.
func (c *Client) gitEnv(repo string) (map[string]string, error) {
	var env map[string]string
	if c.d.GitEnv != nil {
		env = c.d.GitEnv(repo)
	}
	if env == nil {
		return nil, errors.New("no git env for the fetch: the poll identity's credentials are not configured")
	}
	return env, nil
}

// errMirrorBusy is underMirror's error when the mirror's flock stayed
// taken (a Refresh's fetch, a clone) for the whole wait: no failure of the
// step, which waits for it.
var errMirrorBusy = errors.New("the mirror's lock is busy (a Refresh's fetch or a clone holds it)")

// underMirror runs fn under the mirror's flock, waiting for it at most the
// client's lock wait (lockWait). Only git runs under it: never a call to
// GitHub, the resolver, PushEnv or CommitIdentity, which would hold up
// every Refresh.
func (c *Client) underMirror(ctx context.Context, dir string, fn func() error) error {
	return c.underMirrorFor(ctx, dir, cmp.Or(c.lockWait, lockWait), fn)
}

// underMirrorFor is underMirror waiting at most wait.
func (c *Client) underMirrorFor(ctx context.Context, dir string, wait time.Duration, fn func() error) error {
	lctx, cancel := context.WithTimeout(ctx, wait)
	unlock, err := lockMirror(lctx, dir, nil)
	cancel()
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return errMirrorBusy
	case err != nil:
		return fmt.Errorf("the mirror's lock: %w", err)
	}
	defer unlock()
	return fn()
}

// envNameRe is a staging env's name as an effect id carries it.
var envNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,` + strconv.Itoa(envNameMax-1) + `}$`)

// allowed checks env against the allowlist: one of Stagings(repo) by name
// and branch, the name a slug of at most envNameMax lower-case letters,
// digits and dashes (not led by a dash: an effect id carries it), the
// branch staging-<name>, and never master, main, the remote's default
// branch (base, the mirror's HEAD) or production* (the name or the branch,
// case ignored).
func (c *Client) allowed(repo string, env Env, base string) error {
	refused := func(why string) error {
		return fmt.Errorf("staging: %s (%s) is refused: %s", oneLine(env.Name), oneLine(env.Branch), why)
	}
	switch b := strings.ToLower(env.Branch); {
	case !envNameRe.MatchString(env.Name):
		return refused(fmt.Sprintf("the name is not a slug of at most %d lower-case letters, digits and dashes", envNameMax))
	case env.Branch != "staging-"+env.Name || !stagingBranchRe.MatchString(env.Branch):
		return refused("the branch is not staging-<name>")
	case b == "master" || b == "main" || base == "" || strings.EqualFold(env.Branch, base):
		return refused("the remote's default branch, master and main are never staging")
	case strings.HasPrefix(strings.ToLower(env.Name), "production") || strings.HasPrefix(b, "production"):
		return refused("production is never staging")
	case c.d.Stagings == nil:
		return refused("no staging environments are configured")
	case !slices.Contains(c.d.Stagings(repo), env):
		return refused("not one of the repository's [[factory.repo.staging]] entries")
	}
	return nil
}

// tipsOf fetches the branches and, for number > 0, the PR's pull ref into
// the mirror, and returns the branches' tips (a branch the remote lacks is
// absent) and the PR's head. The caller holds the mirror's flock.
func (c *Client) tipsOf(ctx context.Context, dir string, env map[string]string, branches []string, number int) (map[string]string, string, error) {
	specs := map[string]string{}
	for _, b := range branches {
		specs["refs/heads/"+b] = "+refs/heads/" + b + ":refs/heads/" + b
	}
	if number > 0 {
		specs[pullRef(number)] = "+" + pullRef(number) + ":" + pullRef(number)
	}
	for range len(branches) + 1 {
		if len(specs) == 0 {
			break
		}
		err := c.d.Git.Fetch(ctx, dir, env, slices.Sorted(maps.Values(specs)))
		miss, isMiss := errors.AsType[*MissingRefError](err)
		switch {
		case isMiss && miss.Ref == pullRef(number):
			return nil, "", fmt.Errorf("PR #%d has no pull ref on the remote (%s)", number, miss.Ref)
		case isMiss && specs[miss.Ref] != "":
			delete(specs, miss.Ref) // a branch the remote lacks: its tip is absent
			continue
		case err != nil:
			return nil, "", fmt.Errorf("the fetch failed: %s", gitReason(err))
		}
		break
	}
	names := slices.Sorted(maps.Keys(specs))
	if len(names) == 0 {
		return map[string]string{}, "", nil
	}
	refs, err := c.d.Git.Refs(ctx, dir, names...)
	if err != nil {
		return nil, "", fmt.Errorf("the mirror's refs could not be read: %s", gitReason(err))
	}
	tips := map[string]string{}
	for _, b := range branches {
		if sha := refs["refs/heads/"+b]; isOID(sha) {
			tips[b] = sha
		}
	}
	head := ""
	if number > 0 {
		head = refs[pullRef(number)]
	}
	return tips, head, nil
}

// mergeRead is what a merge of head into tip would be: merge-tree's tree,
// its conflicted paths, the migrations it adds, the migrations it changes
// without adding them (edits) and the workflow paths it changes.
type mergeRead struct {
	tree       string
	conflicts  []string
	migrations []string
	edits      []string
	workflows  []string
}

// migrationFileRe is a migration's file name: a version, "_", its name and
// .rb (20261111090000_add_x_to_credits.rb).
var migrationFileRe = regexp.MustCompile(`^[0-9]+_[^/]*\.rb$`)

// isMigration reports whether path is a migration: a file whose name is a
// version, "_", a name and .rb at any depth under a db directory's child
// whose name holds "migrate" (db/migrate, db/sharded_migrate,
// db/data_migrate), the root's or an engine's, never under a spec or test
// directory (spec/db/reporting_migrate holds the specs of migrations), and
// no README or helper without a version in such a folder. Jenkins runs every
// such kind on a staging deploy, so missing one is not safe. It is a copy of
// config.MigrationFolder's rule, which this package does not import, and
// gives its answer for every path (TestStagingsMigrationRuleIsTheConfigs).
func isMigration(path string) bool {
	parts := strings.Split(path, "/")
	if !migrationFileRe.MatchString(parts[len(parts)-1]) {
		return false
	}
	for i := 0; i+2 < len(parts); i++ {
		switch {
		case parts[i] == "spec" || parts[i] == "test":
			return false
		case parts[i] == "db" && strings.Contains(parts[i+1], "migrate"):
			return true
		}
	}
	return false
}

// isWorkflow reports whether path is under .github/workflows.
func isWorkflow(path string) bool { return strings.HasPrefix(path, ".github/workflows/") }

// readMerge merges head into tip in the mirror (merge-tree) and reads what
// the merge changes against tip. The caller holds the mirror's flock.
func readMerge(ctx context.Context, g deployGit, dir string, env map[string]string, tip, head string) (mergeRead, error) {
	tree, conflicts, err := g.mergeTree(ctx, dir, env, tip, head)
	if err != nil {
		return mergeRead{}, fmt.Errorf("merge-tree: %s", gitReason(err))
	}
	changes, err := g.treeDiff(ctx, dir, env, tip, tree)
	if err != nil {
		return mergeRead{}, fmt.Errorf("the merge's changes: %s", gitReason(err))
	}
	m := mergeRead{tree: tree, conflicts: conflicts}
	for _, ch := range changes {
		switch {
		case !isMigration(ch.Path):
		case ch.Status == 'A':
			m.migrations = append(m.migrations, ch.Path)
		default: // modified, deleted or a type change (no rename detection: a rename is a delete and an add)
			m.edits = append(m.edits, ch.Path)
		}
		if isWorkflow(ch.Path) {
			m.workflows = append(m.workflows, ch.Path)
		}
	}
	return m, nil
}

// alreadyThere is the Why of a head the branch holds already.
func alreadyThere(number int, branch string) string {
	return fmt.Sprintf("already there: %s holds PR #%d's head", branch, number)
}

// Plan reads, never writes a journal or pushes: for each env, the current
// tip, whether the PR's head merges cleanly into it (merge-tree in the
// mirror), the migrations the merge adds and whether it changes any
// .github/workflows path. It fetches the env branches and the PR's pull ref
// into the mirror, under its flock. Every env must pass the allowlist, and
// the remote's pull ref must be the PR's head; an env whose branch is absent,
// whose merge cannot be read or whose tip holds the head already has Why.
// The caller shows the plan to the operator before Deploy.
func (c *Client) Plan(ctx context.Context, pr PR, envs []Env) (DeployPlan, error) {
	if err := checkPR(pr); err != nil {
		return DeployPlan{}, err
	}
	if len(envs) == 0 {
		return DeployPlan{}, errors.New("staging: a plan needs an env")
	}
	dir, g, err := c.deployDeps(pr.Repo)
	if err != nil {
		return DeployPlan{}, err
	}
	env, err := c.gitEnv(pr.Repo)
	if err != nil {
		return DeployPlan{}, fmt.Errorf("staging %s: %w", pr.Repo, err)
	}
	plan := DeployPlan{PR: deployPR(pr), At: c.d.Now()}
	err = c.underMirror(ctx, dir, func() error {
		base, err := c.d.Git.Base(ctx, dir, pr.Repo)
		if err != nil {
			return fmt.Errorf("the mirror: %w", err)
		}
		branches := make([]string, 0, len(envs))
		for _, e := range envs {
			if err := c.allowed(pr.Repo, e, base); err != nil {
				return err
			}
			branches = append(branches, e.Branch)
		}
		tips, head, err := c.tipsOf(ctx, dir, env, branches, pr.Number)
		if err != nil {
			return err
		}
		if head != pr.Head {
			return fmt.Errorf("PR #%d's head on the remote is %s, not %s: plan with its head", pr.Number, short(head), short(pr.Head))
		}
		for _, e := range envs {
			plan.Envs = append(plan.Envs, planEnv(ctx, g, dir, env, e, tips[e.Branch], pr))
		}
		return nil
	})
	if err != nil {
		return DeployPlan{}, fmt.Errorf("staging %s: plan: %w", pr.Repo, err)
	}
	if root, err := openDeploys(dir, false); err == nil {
		for i := range plan.Envs {
			plan.Envs[i].Stale = staleWords(root, plan.Envs[i].Env)
		}
		root.Close()
	}
	return plan, nil
}

// planEnv is the plan of pr on env at tip.
func planEnv(ctx context.Context, g deployGit, dir string, env map[string]string, e Env, tip string, pr PR) EnvPlan {
	ep := EnvPlan{Env: e, Tip: tip}
	if tip == "" {
		ep.Why = "the remote has no branch " + e.Branch
		return ep
	}
	there, err := g.isAncestor(ctx, dir, pr.Head, tip)
	switch {
	case err != nil:
		ep.Why = "the branch's history could not be read: " + gitReason(err)
		return ep
	case there:
		ep.Why = alreadyThere(pr.Number, e.Branch)
		return ep
	}
	m, err := readMerge(ctx, g, dir, env, tip, pr.Head)
	if err != nil {
		ep.Why = "the merge could not be read: " + err.Error()
		return ep
	}
	ep.Clean, ep.Conflicts, ep.Migrations, ep.Workflows = len(m.conflicts) == 0, m.conflicts, m.migrations, len(m.workflows) > 0
	ep.MigrationEdits = m.edits
	return ep
}

// Deploy starts, on the operator's confirmed plan, one effect per env, or
// resumes the one of the same PR and head that needs you there; by is who
// asked (ByCLI, ByLiaison, ByFactory, or ByAuto: the review daemon's own
// decision). It starts all or none: every env is
// checked first (on the allowlist, with a plan: no Why, a tip, at most
// maxPlanPaths migrations; no live effect of the same PR at the same head),
// and every journal is written, under the deploys dir's flock, before any
// claim; a write that fails takes the others back. Each effect is written
// queued and claims its env when no other effect holds or waits for it; it
// returns at once, after the claim: Step does the rest.
func (c *Client) Deploy(ctx context.Context, plan DeployPlan, by string) ([]EffectID, error) {
	pr := deployPR(plan.PR)
	if err := checkPR(pr); err != nil {
		return nil, err
	}
	switch {
	case by != ByCLI && by != ByLiaison && by != ByFactory && by != ByAuto:
		return nil, fmt.Errorf("staging: a deploy asked by %q: by is cli, liaison, factory or auto", by)
	case len(plan.Envs) == 0:
		return nil, errors.New("staging: the plan has no env")
	}
	dir, _, err := c.deployDeps(pr.Repo)
	if err != nil {
		return nil, err
	}
	var base string
	if err := c.underMirror(ctx, dir, func() error {
		base, err = c.d.Git.Base(ctx, dir, pr.Repo)
		return err
	}); err != nil {
		return nil, fmt.Errorf("staging %s: the mirror: %w", pr.Repo, err)
	}
	root, err := openDeploys(dir, true)
	if err != nil {
		return nil, fmt.Errorf("staging %s: the deploys' directory: %w", pr.Repo, err)
	}
	defer root.Close()
	ids, err := c.writeEffects(ctx, root, plan, pr, by, base)
	if err != nil {
		return nil, err
	}
	for i, ep := range plan.Envs {
		if _, _, err := c.claim(ctx, pr.Repo, dir, root, ep.Env.Name); err != nil {
			c.d.Log.Warn("staging: a deploy's env not claimed", "repo", pr.Repo, "env", ep.Env.Name, "err", errLine(err))
		}
		c.announceQueued(ctx, pr.Repo, dir, root, ids[i])
	}
	return ids, nil
}

// announceQueued says, in one event, that effect id waits for its env
// behind another effect: its claim did not take the env. Its journal keeps
// its step and phase, so the claim that comes later begins as any other.
// The event lets the review daemon record the queued deploy at once, for
// every by, so the views show the PR's head deploying before its claim. An
// effect no longer queued (its claim took the env, or another client's
// since) says nothing.
func (c *Client) announceQueued(ctx context.Context, repo, dir string, root *os.Root, id EffectID) {
	f, _, err := flockIn(ctx, root, effectLockName(id), true)
	if err != nil {
		c.d.Log.Warn("staging: a queued deploy not announced", "repo", repo, "effect", id, "err", errLine(err))
		return
	}
	j, err := readJournal(root, id)
	if err != nil || j.State != EffectQueued {
		unflock(f)
		return
	}
	r := &stepRun{c: c, repo: repo, dir: dir, root: root, j: j}
	r.loaded()
	r.event(StepClaim, PhaseBegin, "queued: waiting for "+j.Env.Name)
	err = r.save()
	unflock(f)
	if err != nil {
		if !errors.Is(err, errHook) {
			c.d.Log.Warn("staging: a queued deploy not announced", "repo", repo, "effect", id, "err", errLine(err))
		}
		return
	}
	r.flush()
}

// writeEffects checks the plan's envs and writes their journals, queued,
// under the deploys dir's flock: all or none.
func (c *Client) writeEffects(ctx context.Context, root *os.Root, plan DeployPlan, pr PR, by, base string) ([]EffectID, error) {
	f, _, err := flockIn(ctx, root, dirLockName, true)
	if err != nil {
		return nil, err
	}
	defer unflock(f)
	all := readJournals(root)
	seen := map[string]bool{}
	resume := map[string]*journal{}
	for _, ep := range plan.Envs {
		e := ep.Env
		switch {
		case seen[e.Name]:
			return nil, fmt.Errorf("staging: the plan names %s twice", e.Name)
		case ep.Why != "":
			return nil, fmt.Errorf("staging: %s has no plan: %s", oneLine(e.Name), oneLine(ep.Why))
		case !isOID(ep.Tip):
			return nil, fmt.Errorf("staging: the plan for %s names no tip", oneLine(e.Name))
		case len(ep.Migrations) > maxPlanPaths:
			return nil, fmt.Errorf("staging: the plan for %s shows %d migrations, over %d", e.Name, len(ep.Migrations), maxPlanPaths)
		case len(ep.MigrationEdits) > maxPlanPaths:
			return nil, fmt.Errorf("staging: the plan for %s shows %d migration edits, over %d", e.Name, len(ep.MigrationEdits), maxPlanPaths)
		}
		seen[e.Name] = true
		if err := c.allowed(pr.Repo, e, base); err != nil {
			return nil, err
		}
		for _, j := range all {
			if j.Kind != "" || j.Env.Name != e.Name || j.PR.Number != pr.Number || j.PR.Head != pr.Head || !strings.EqualFold(j.Repo, pr.Repo) {
				continue
			}
			if j.live() {
				return nil, fmt.Errorf("staging: PR #%d at %s is already deploying to %s (%s, %s)", pr.Number, short(pr.Head), e.Name, j.ID, j.State)
			}
			if j.State == EffectNeedsYou {
				resume[e.Name] = j
			}
		}
	}
	now := c.d.Now()
	type written struct{ j, old *journal }
	var done []written
	undo := func() {
		for _, w := range slices.Backward(done) {
			if w.old != nil {
				_ = c.writeLocked(ctx, root, w.old)
			} else {
				_ = root.Remove(journalName(w.j.ID))
				_ = root.Remove(effectLockName(w.j.ID))
			}
		}
	}
	for _, ep := range plan.Envs {
		j := &journal{V: journalVersion, ID: newID(ep.Env.Name, pr.Number, now), Repo: pr.Repo, Env: ep.Env, PR: pr, Started: now}
		old := resume[ep.Env.Name]
		if old != nil {
			// A fresh start on the same id: the operator's new word.
			kept := *old
			// Its Seq goes on (no event of the new run repeats a key of the
			// old one's), and so does its outbox.
			j = &journal{V: journalVersion, ID: old.ID, Repo: old.Repo, Env: old.Env, PR: pr, Started: old.Started,
				Seq: old.Seq, Pending: slices.Clone(old.Pending)}
			old = &kept
		}
		if !validID(j.ID) {
			undo()
			return nil, fmt.Errorf("staging: the effect id %q is no id", j.ID)
		}
		j.By, j.Step, j.State, j.Why = by, StepClaim, EffectQueued, "waiting for the env"
		j.PlanTip, j.PlanMigrations, j.PlanWorkflows, j.PlanAt = ep.Tip, slices.Clone(ep.Migrations), ep.Workflows, plan.At
		j.PlanEdits = slices.Clone(ep.MigrationEdits)
		j.Updated = now
		err := c.writeLocked(ctx, root, j)
		if err == nil && c.hook != nil {
			err = c.hook(j.ID, "deploy", "written")
		}
		if err != nil {
			if old == nil {
				done = append(done, written{j: j})
			}
			undo()
			return nil, fmt.Errorf("staging %s: the journal of %s: %w", pr.Repo, j.ID, err)
		}
		done = append(done, written{j: j, old: old})
	}
	ids := make([]EffectID, len(done))
	for i, w := range done {
		ids[i] = w.j.ID
	}
	return ids, nil
}

// writeLocked writes j under its effect flock.
func (c *Client) writeLocked(ctx context.Context, root *os.Root, j *journal) error {
	f, _, err := flockIn(ctx, root, effectLockName(j.ID), true)
	if err != nil {
		return err
	}
	defer unflock(f)
	return writeJournal(root, j)
}

// claim takes env's flock for this client when no one holds it, and claims
// the env's next live effect: the oldest running one (its runner stopped),
// else the oldest queued; it reads the journals under the deploys dir's
// flock. It reports the effect it holds the env for. A flock this client
// holds for an effect no longer running goes first.
func (c *Client) claim(ctx context.Context, repo, dir string, root *os.Root, env string) (EffectID, bool, error) {
	id, held, next, err := c.pick(ctx, repo, dir, root, env)
	if err != nil || held || next == "" {
		return id, held, err
	}
	f, ok, err := flockIn(ctx, root, envLockName(env), false)
	if err != nil || !ok {
		return "", false, err
	}
	r, err := c.claimed(ctx, repo, dir, root, env, next)
	if r == nil || err != nil {
		unflock(f)
		if r != nil && !errors.Is(err, errHook) {
			r.flush()
		}
		return "", false, err
	}
	c.mu.Lock()
	c.envLocks[envKey(dir, env)] = &envLock{f: f, id: next}
	c.mu.Unlock()
	r.flush()
	return next, true, nil
}

// pick reads the journals under the deploys dir's flock: the effect this
// client holds env for (held), or the next one to claim, if any. A flock
// this client holds for an effect no longer running goes.
func (c *Client) pick(ctx context.Context, repo, dir string, root *os.Root, env string) (EffectID, bool, EffectID, error) {
	df, _, err := flockIn(ctx, root, dirLockName, true)
	if err != nil {
		return "", false, "", err
	}
	defer unflock(df)
	all := readJournals(root)
	if id, held := c.heldFor(dir, env); held {
		if slices.ContainsFunc(all, func(j *journal) bool { return j.ID == id && j.State == EffectRunning }) {
			return id, true, "", nil
		}
		c.release(dir, env)
	}
	var next *journal
	for _, j := range all {
		if j.Env.Name != env || !j.live() || !strings.EqualFold(j.Repo, repo) {
			continue
		}
		if next == nil || j.State == EffectRunning && next.State != EffectRunning {
			next = j
		}
	}
	if next == nil {
		return "", false, "", nil
	}
	return "", false, next.ID, nil
}

// claimed claims effect id under its flock, the env's held: a queued one
// starts running, a running one (its runner stopped) resumes. It returns
// the run, whose events the caller delivers after the unlock; nil when the
// effect is no longer live.
func (c *Client) claimed(ctx context.Context, repo, dir string, root *os.Root, env string, id EffectID) (*stepRun, error) {
	ef, _, err := flockIn(ctx, root, effectLockName(id), true)
	if err != nil {
		return nil, err
	}
	defer unflock(ef)
	j, err := readJournal(root, id)
	if err != nil || !j.live() {
		return nil, err
	}
	r := &stepRun{c: c, repo: repo, dir: dir, root: root, j: j}
	r.loaded() // a crash may have cut them
	if j.State == EffectQueued {
		if err := r.begin(StepClaim, false, "claiming "+env); err != nil {
			return r, err
		}
		j.State = EffectRunning
		if err := r.ok(StepPlan, "claimed "+env); err != nil {
			return r, err
		}
	} else {
		c.d.Log.Info("staging: resuming a deploy whose runner stopped", "repo", repo, "effect", j.ID, "step", j.Step)
	}
	return r, nil
}

// root is mirror_dir, Deps.MirrorRoot's; "" when there is none or its
// volume is not mounted.
func (c *Client) root() string {
	if c.d.MirrorRoot == nil {
		return ""
	}
	dir, ok := c.d.MirrorRoot()
	if !ok || dir == "" {
		return ""
	}
	return dir
}

// deployRepos lists the repositories that have a deploys dir under
// mirror_dir (Deps.MirrorRoot), from their journals: each journal's repository must name, by
// Deps.Mirror, the deploys dir it was found in (a journal elsewhere is passed
// over). A fresh client finds every effect so, whoever started it.
func (c *Client) deployRepos() []string {
	root := c.root()
	if root == "" {
		return nil
	}
	seen := map[string]string{}
	for _, dd := range deployDirs(root) {
		r, err := os.OpenRoot(dd)
		if err != nil {
			continue
		}
		for _, j := range readJournals(r) {
			if dir, ok := c.d.Mirror(j.Repo); ok && deploysDir(dir) == dd {
				seen[key(j.Repo)] = j.Repo
			}
		}
		r.Close()
	}
	return slices.Sorted(maps.Values(seen))
}

// Step advances every live effect under mirror_dir one step: per env, the
// effect this client holds the env for, or the next one it can claim (an
// env another process holds is left to it). It finds the effects itself
// (deployRepos), so a deploy one daemon started resumes in the other with
// no wiring. It never blocks on an agent or on CI, only on git in the
// mirror (a fetch, a merge, a push); a Step while another runs on the same
// client returns at once. A daemon calls it each tick.
func (c *Client) Step(ctx context.Context) error {
	if !c.stepping.TryLock() {
		return nil
	}
	defer c.stepping.Unlock()
	var errs []error
	for _, repo := range c.deployRepos() {
		if err := c.stepRepo(ctx, repo); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// stepRepo advances repo's effects, an env at a time, and drops the
// journals of effects that ended over keepEnded ago.
func (c *Client) stepRepo(ctx context.Context, repo string) error {
	dir, ok := c.d.Mirror(repo)
	if !ok {
		return nil
	}
	root, err := openDeploys(dir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("staging %s: the deploys' directory: %w", repo, err)
	}
	defer root.Close()
	now := c.d.Now()
	envs := map[string]bool{}
	for _, j := range readJournals(root) {
		switch {
		case !strings.EqualFold(j.Repo, repo):
		case !j.live() && (len(j.Pending) > 0 || j.Held):
			// An ended run's outbox (a kill before its flush) and its refs
			// (a mirror busy at its end).
			if err := c.settle(ctx, repo, dir, root, j.ID); err != nil {
				c.d.Log.Warn("staging: an ended deploy not settled", "repo", repo, "effect", j.ID, "err", errLine(err))
			}
		case j.live() && !envNameRe.MatchString(j.Env.Name):
			// Never a lock named after it: Cancel still ends it by id.
			c.noteOnce(deploysDir(dir)+"/"+journalName(j.ID), "staging: a live deploy journal passed over: its env's name fails the id rule",
				"repo", repo, "file", journalName(j.ID))
		case j.live():
			envs[j.Env.Name] = true
		case now.Sub(j.Updated) > keepEnded:
			_ = root.Remove(journalName(j.ID))
			_ = root.Remove(effectLockName(j.ID))
		}
	}
	c.mu.Lock()
	for k := range c.envLocks {
		if d, env, _ := strings.Cut(k, "\x00"); d == deploysDir(dir) {
			envs[env] = true
		}
	}
	c.mu.Unlock()
	var errs []error
	for _, env := range slices.Sorted(maps.Keys(envs)) {
		if err := c.stepEnv(ctx, repo, dir, root, env); err != nil {
			errs = append(errs, fmt.Errorf("staging %s %s: %w", repo, env, err))
		}
	}
	return errors.Join(errs...)
}

// stepEnv advances env's effect one step: the one this client holds the
// env for, else the next it claims; the flock goes once it ended.
func (c *Client) stepEnv(ctx context.Context, repo, dir string, root *os.Root, env string) error {
	id, ok, err := c.claim(ctx, repo, dir, root, env)
	if err != nil || !ok {
		return err
	}
	live, err := c.advance(ctx, repo, dir, root, id)
	if !live {
		c.release(dir, env)
	}
	return err
}

// advance runs effect id's step once, under its flock (each step takes the
// mirror's around its git alone); it reports whether the effect is still
// live. An effect whose env or PR is not its id's fails at once.
func (c *Client) advance(ctx context.Context, repo, dir string, root *os.Root, id EffectID) (bool, error) {
	r, live, err := c.advanceLocked(ctx, repo, dir, root, id)
	if r != nil && !errors.Is(err, errHook) {
		r.flush()
	}
	return live, err
}

// advanceLocked is advance under the effect's flock; it returns the run,
// whose events the caller delivers after the unlock.
func (c *Client) advanceLocked(ctx context.Context, repo, dir string, root *os.Root, id EffectID) (*stepRun, bool, error) {
	f, _, err := flockIn(ctx, root, effectLockName(id), true)
	if err != nil {
		return nil, true, err
	}
	defer unflock(f)
	j, err := readJournal(root, id)
	if err != nil {
		return nil, false, err
	}
	if j.State != EffectRunning || j.RetryAt.After(c.d.Now()) {
		// Queued, or waiting for its next try: its outbox goes out all the
		// same.
		r := &stepRun{c: c, repo: repo, dir: dir, root: root, j: j}
		r.loaded()
		return r, j.live(), nil
	}
	_, g, err := c.deployDeps(repo)
	if err != nil {
		return nil, true, err
	}
	r := &stepRun{c: c, repo: repo, dir: dir, root: root, g: g, j: j}
	r.loaded()
	if env, n, ok := idOf(j.ID); !ok || env != j.Env.Name || n != j.PR.Number {
		err = r.end(ctx, EffectFailed, fmt.Sprintf("the journal's env %s or PR #%d is not its id's: nothing was pushed", oneLine(j.Env.Name), j.PR.Number))
	} else {
		err = r.run(ctx)
	}
	if err != nil && j.live() && !errors.Is(err, errHook) && ctx.Err() == nil {
		// The mirror's lock, or a write: the step fails this time.
		err = errors.Join(err, r.failed(ctx, j.Step, "the step could not run", err))
	}
	if !j.live() && j.Held && !errors.Is(err, errHook) {
		r.dropRefs(ctx)
	}
	return r, j.live(), err
}

// settle delivers an ended effect's outbox (the events of a run a kill cut
// before its flush) and drops the refs its end could not (the mirror was
// busy): it reads the journal under the effect's flock, delivers what this
// client has not after the unlock, then, under the flock again and with the
// effect still ended, drops the refs (a short wait for the mirror's flock;
// a busy mirror leaves them for the next Step) and the delivered events with
// one write that changes nothing else: not the step, the state, the why,
// the Seq or the time.
func (c *Client) settle(ctx context.Context, repo, dir string, root *os.Root, id EffectID) error {
	r, err := c.endedRun(ctx, repo, dir, root, id)
	if r == nil {
		return err
	}
	r.flush()
	f, _, err := flockIn(ctx, root, effectLockName(id), true)
	if err != nil {
		return err
	}
	defer unflock(f)
	j, err := readJournal(root, id)
	if err != nil || j.live() {
		return err
	}
	changed := false
	if j.Held && r.g != nil {
		if err := c.underMirrorFor(ctx, dir, cmp.Or(c.busyLockWait, busyLockWait), func() error {
			return errors.Join(r.g.deleteRef(ctx, dir, mergeRef(id)), r.g.deleteRef(ctx, dir, resolvedRef(id)))
		}); err == nil {
			j.Held, changed = false, true
		}
	}
	sent := c.sentUpTo(id)
	kept := slices.DeleteFunc(slices.Clone(j.Pending), func(ev pendingEvent) bool { return ev.Seq > 0 && ev.Seq <= sent })
	if len(kept) != len(j.Pending) {
		j.Pending, changed = kept, true
	}
	if !changed {
		return nil
	}
	return writeJournal(root, j)
}

// endedRun reads ended effect id under its flock for settle; nil when it
// is live (its runner delivers it).
func (c *Client) endedRun(ctx context.Context, repo, dir string, root *os.Root, id EffectID) (*stepRun, error) {
	f, _, err := flockIn(ctx, root, effectLockName(id), true)
	if err != nil {
		return nil, err
	}
	defer unflock(f)
	j, err := readJournal(root, id)
	if err != nil || j.live() {
		return nil, err
	}
	_, g, _ := c.deployDeps(repo)
	r := &stepRun{c: c, repo: repo, dir: dir, root: root, g: g, j: j}
	r.loaded()
	return r, nil
}

// Effects lists repo's effects, the newest first, from their journals:
// those of every process that deploys from the same mirror_dir. None, with
// no error, for a repository without a mirror or whose mirror has no
// deploys directory yet (nothing was ever deployed from it); an error when
// that directory is there but cannot be opened or listed, so a caller can
// tell "no effect" from "not read". A journal it cannot read is passed
// over.
func (c *Client) Effects(repo string) ([]Effect, error) {
	dir, ok := c.d.Mirror(repo)
	if !ok {
		return nil, nil
	}
	root, err := openDeploys(dir, false)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("staging: the deploys of %s: %w", repo, err)
	}
	defer root.Close()
	journals, err := listJournals(root)
	if err != nil {
		return nil, fmt.Errorf("staging: the deploys of %s: %w", repo, err)
	}
	var out []Effect
	for _, j := range slices.Backward(journals) {
		if strings.EqualFold(j.Repo, repo) {
			out = append(out, j.effect())
		}
	}
	return out, nil
}

// Cancel stops effect id at once: a queued or running effect ends
// cancelled, its resolver job is cancelled, and it never pushes after (a
// step in flight finishes first, under the effect's flock). A cancel after
// the push stops only the watching: the push stands, a deploy never
// reverts. An effect that already ended stays as it is. It finds the effect
// under mirror_dir, whoever started it.
func (c *Client) Cancel(ctx context.Context, id EffectID) error {
	if !validID(id) {
		return fmt.Errorf("staging: %q is no effect id", id)
	}
	for _, repo := range c.deployRepos() {
		dir, ok := c.d.Mirror(repo)
		if !ok {
			continue
		}
		root, err := openDeploys(dir, false)
		if err != nil {
			continue
		}
		found, err := c.cancelIn(ctx, repo, dir, root, id)
		root.Close()
		if found {
			return err
		}
	}
	return fmt.Errorf("staging: no deploy effect %s", id)
}

// cancelIn cancels id when its journal is in root.
func (c *Client) cancelIn(ctx context.Context, repo, dir string, root *os.Root, id EffectID) (bool, error) {
	switch _, err := root.Lstat(journalName(id)); {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return true, err
	}
	r, env, err := c.cancelLocked(ctx, repo, dir, root, id)
	if r != nil {
		r.flush()
	}
	if held, ok := c.heldFor(dir, env); env != "" && ok && held == id {
		c.release(dir, env)
	}
	return true, err
}

// cancelLocked is cancelIn under the effect's flock; it returns the run,
// whose events the caller delivers after the unlock, and the effect's env.
func (c *Client) cancelLocked(ctx context.Context, repo, dir string, root *os.Root, id EffectID) (*stepRun, string, error) {
	f, _, err := flockIn(ctx, root, effectLockName(id), true)
	if err != nil {
		return nil, "", err
	}
	defer unflock(f)
	j, err := readJournal(root, id)
	if err != nil || !j.live() {
		return nil, "", err
	}
	why := "cancelled: nothing was pushed"
	if !j.PushedAt.IsZero() {
		why = "cancelled after the push: the watching stops, the push stands (a deploy never reverts)"
	}
	_, g, _ := c.deployDeps(repo)
	r := &stepRun{c: c, repo: repo, dir: dir, root: root, g: g, j: j}
	r.loaded()
	err = r.end(ctx, EffectCancelled, why)
	if err == nil && j.Held {
		r.dropRefs(ctx) // when the mirror's lock is busy, the scan drops them later (settle)
	}
	return r, j.Env.Name, err
}

// without is the paths of a that b lacks.
func without(a, b []string) []string {
	var out []string
	for _, p := range a {
		if !slices.Contains(b, p) {
			out = append(out, p)
		}
	}
	return out
}

// safePath is a repository path as a Why, an event or a log may carry it:
// quoted, with its control characters escaped, when it holds one or is not
// UTF-8.
func safePath(p string) string {
	if !utf8.ValidString(p) || strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f || !unicode.IsPrint(r) && r != ' ' }) {
		return strconv.Quote(p)
	}
	return p
}

// listed names at most maxListed paths, made safe, and counts the rest.
func listed(paths []string) string {
	out := make([]string, 0, min(len(paths), maxListed))
	for _, p := range paths[:min(len(paths), maxListed)] {
		out = append(out, safePath(p))
	}
	s := strings.Join(out, ", ")
	if len(paths) > maxListed {
		s += fmt.Sprintf(" and %d more", len(paths)-maxListed)
	}
	return s
}

// minutes is d in whole minutes, for a Why.
func minutes(d time.Duration) string {
	if d >= time.Hour && d%time.Hour == 0 {
		return strconv.Itoa(int(d.Hours())) + " hours"
	}
	return strconv.Itoa(int(d.Minutes())) + " minutes"
}

// shorts is shas cut for a Why.
func shorts(shas []string) string {
	out := make([]string, len(shas))
	for i, s := range shas {
		out[i] = short(s)
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// oneLine is s's first line without control characters, cut to maxWhy
// bytes: another component's words in a Why.
func oneLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len(s) > maxWhy {
		s = strings.ToValidUTF8(s[:maxWhy], "") + "…"
	}
	return s
}

// gitReason is why a git command failed, for a Why: the lines of its
// stderr (already redacted) that say it (fatal:, error:, the remote's
// remote: lines, a ref's rejection), never the command line with its
// options; another error's first line otherwise.
func gitReason(err error) string {
	ee, ok := errors.AsType[*execx.ExitError](err)
	if !ok {
		return errLine(err)
	}
	var lines []string
	for line := range strings.Lines(ee.Stderr) {
		line = strings.TrimSpace(line)
		switch {
		case line == "", strings.HasPrefix(line, "hint:"), strings.HasPrefix(line, "To "),
			strings.HasPrefix(line, "error: failed to push some refs"):
			continue
		}
		lines = append(lines, oneLine(line))
	}
	if len(lines) == 0 {
		return fmt.Sprintf("git exited %d", ee.Code)
	}
	return oneLine(strings.Join(lines, "; "))
}

// Package staging tells, for each open PR and each staging environment of
// its repository, whether the PR is live there (latest), pushed but not yet
// confirmed by a deployment (pushed), on staging at an older commit
// (outdated), absent (none), or unknown.
//
// It reads a treeless bare mirror of the repository (`git clone --bare
// --filter=tree:0`), GitHub's deployments of each environment and ci.yml's
// runs. A staging deploy is a two-parent merge, [staging tip, PR head],
// pushed to staging-<env>; Jenkins deploys a tip once its ci.yml passes and
// then records a deployment of the environment whose ref is that tip. So a
// PR is on staging at commit X when X is the newest PR commit that is an
// ancestor of a second parent of the branch's first-parent chain (within a
// window), and live when the newest successful deployment's history holds
// the merge that brought it in. Ancestry decides, never sha equality.
//
// Status, Refresh and Effects only read: Status never pushes, and every git
// command runs in the package's own mirror directory. Refresh fetches and
// reads GitHub at most once a minute per repository across processes (a
// flock and a state file beside the mirror); Status is a pure lookup over
// the last Refresh.
//
// The deploy (deploy.go) is the one writer: on the operator's confirmed
// word, Deploy merges a PR into a shared staging-<env> branch as that
// two-parent merge and pushes it with a plain push, through a resumable
// effect whose journal sits beside the mirror (<mirror_dir>/<owner>/<repo>.deploys).
// Plan shows the operator what a deploy would do first; Step advances the
// effects a tick at a time; Cancel stops one. A deploy never force-pushes,
// never pushes after a cancel, and never reverts a push.
//
// The other writer is the cleanup of a stale resolution (resolution.go,
// cleanup.go): Tend records each resolver's merge a deploy pushed (and,
// once per env, the older ones it finds in a full clone: backfill.go), and
// when every PR of a record landed in the default branch, which the env
// then took in, while the env still holds the lines the resolution wrote
// of its own, it takes them out with one commit on the env's tip, an
// effect of the same journal pushed as a deploy is, by magnum itself unless
// [staging] stale_cleanup says otherwise. It is the one push no word of
// the operator's precedes.
package staging

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
)

// Env is a staging environment: its name, which is also the GitHub
// deployment environment, and its branch, staging-<name>.
type Env struct{ Name, Branch string }

// State is where a PR stands on one environment.
type State string

// The states.
const (
	// StateLatest: the PR's head is on the branch, and the newest successful
	// deployment of the environment holds the merge that brought it in.
	StateLatest State = "latest"
	// StatePushed: the head is on the branch, but no deployment confirms it
	// yet; Detail says why.
	StatePushed State = "pushed"
	// StateOutdated: an older commit of the PR is on the branch, the head is
	// not; Behind counts the commits after it.
	StateOutdated State = "outdated"
	// StateNone: no commit of the PR is on the branch within the window.
	StateNone State = "none"
	// StateUnknown: the mirror is absent, a fetch failed, or there was no
	// Refresh; Why says which.
	StateUnknown State = "unknown"
)

// Detail is why a pushed PR is not confirmed yet.
type Detail string

// The details of StatePushed.
const (
	// DetailCIRunning: ci.yml runs on the merge (or has not started yet).
	DetailCIRunning Detail = "ci_running"
	// DetailCIFailedOurs: ci.yml failed, and a failing job names a path the
	// PR changes, or a job failed on the PR's merge's own run that passed on
	// the branch's tip right before it ("new against" it: a flaky job reads
	// the same).
	DetailCIFailedOurs Detail = "ci_failed_ours"
	// DetailCIFailedNotOurs: ci.yml failed, but neither: no failing job names
	// a path the PR changes, and the same jobs failed on the tip before, or
	// the run covers more first-parent commits or is a later merge's, or it
	// cannot be told (Why says so).
	DetailCIFailedNotOurs Detail = "ci_failed_not_ours"
	// DetailCIRunnerLost: ci.yml failed, and every failing job lost its
	// runner (RunnerLostRun): a spot interruption, nobody's code. Why names
	// the jobs.
	DetailCIRunnerLost Detail = "ci_runner_lost"
	// DetailWaitingJenkins: ci.yml passed, and the deploy has not recorded a
	// deployment yet, less than ConfirmWait after the push.
	DetailWaitingJenkins Detail = "waiting_jenkins"
	// DetailNotConfirmed: ci.yml passed but no deployment holds the merge
	// ConfirmWait after the push, or the deployments are not readable.
	DetailNotConfirmed Detail = "not_confirmed"
)

// The fixed numbers of the rules.
const (
	// Window and WindowAge bound the first-parent walk from a branch's tip:
	// the last Window first-parent commits, or WindowAge, whichever ends
	// first. A PR merged before it is none.
	Window    = 400
	WindowAge = 90 * 24 * time.Hour
	// ConfirmWait is Status's: how long after the push (the merge's
	// committer time) a passed ci.yml waits for a deployment before the PR
	// is "not confirmed".
	ConfirmWait = 45 * time.Minute
	// ConfirmAfterCI is a deploy's: how long after ci.yml passed on its
	// merge the confirm step waits for a deployment that holds the merge
	// before the effect ends done, "pushed, not confirmed" (Jenkins waits up
	// to 50 minutes for ci.yml, then migrates and deploys).
	ConfirmAfterCI = 50 * time.Minute
	// RefreshEvery is how often Refresh fetches and reads GitHub for a
	// repository at most, across every process that shares the mirror.
	RefreshEvery = time.Minute
	// StaleAfter is how old the last good Refresh may be before Status says
	// unknown, "stale": Refreshes that keep failing or being cut never leave
	// an old answer standing.
	StaleAfter = 10 * time.Minute
	// Workflow is the workflow file whose run on a merge says its CI.
	Workflow = "ci.yml"
)

// WhyNotReadable is EnvStatus.Why of a pushed PR whose environment's
// deployments GitHub refuses (a 403 or 404): not readable is never "none".
const WhyNotReadable = "deployments not readable (Deployments: read on the poll App)"

// WhyVolumeNotMounted is EnvStatus.Why while the mirror's volume (a
// /Volumes/<name> disk) is not mounted.
const WhyVolumeNotMounted = "the mirror's volume is not mounted"

// OpenPR is an open PR a Refresh fetches: its number and its base branch
// ("" = the remote's default branch). A stacked PR's base is the branch of
// the PR under it.
type OpenPR struct {
	Number int
	Base   string
}

// PR is the PR Status answers for.
type PR struct {
	Repo   string // owner/name
	Number int
	Head   string
	Base   string // the base ref, for example master ("" = the remote's default branch)
	// HeadRef is the PR's head branch, optional: a deploy names it in its
	// merge's message ("Merge branch '<HeadRef>' into staging-<env>"). ""
	// (or a name that is no plain branch name) makes the deploy read it from
	// GitHub, and when that fails too the message is "Merge pull request #N
	// into staging-<env>". Status ignores it.
	HeadRef string
	// Commits are the PR's commits, oldest first. When nil, Status takes
	// the ones the last Refresh derived in the mirror, rev-list
	// Base..refs/pull/N/head, for a PR it had open on that Base.
	Commits []string
}

// EnvStatus is a PR's state on one environment.
type EnvStatus struct {
	Env         Env
	State       State
	Detail      Detail
	Tip         string    // staging-<env>'s tip
	DeployedTip string    // the newest successful deployment's ref, "" if not readable
	DeployedAt  time.Time // when that deployment was created
	InTip       string    // the PR commit found in the tip: the head, or for outdated the older one
	Behind      int       // outdated: the PR's commits after InTip that the tip lacks
	PushedAt    time.Time // the merge commit that brought InTip in: its committer time
	RunURL      string    // ci.yml's run on that merge commit (pushed, any detail), "" if none
	Why         string    // unknown, not_confirmed because deployments are not readable, or what could not be told
	// Ran is, for outdated, how many migrations the PR changes when the
	// env's newest successful deployment holds the merge that brought InTip
	// in and InTip has every one of them as the head has it (the same
	// paths, the same contents): the env ran the head's migrations when it
	// deployed InTip, so it satisfies DeployBeforeMerge (HeadMigrationsRan).
	// 0 when the PR changes none, when a migration was added, removed or
	// edited between InTip and the head, when that merge is on the branch
	// but no successful deployment holds it (never deployed, or its CI or
	// deploy failed), when the deployments are not readable, and when a read
	// the comparison needs is missing or failed (heldMigrations): what
	// cannot be told is never a yes.
	Ran int
	// InTipLive says the env runs InTip: its deployments are readable and
	// the newest successful one holds the merge that brought InTip in. True
	// for latest; for outdated, whether the older commit the env holds is
	// live there; false otherwise.
	InTipLive bool
	// After, AfterN, AfterMigrations and AfterRead say, for outdated, what
	// the commits after InTip change (git diff --name-only InTip...head, a
	// merge of the base into the PR included): at most afterShown of the
	// paths in byte order, how many there are, every migration among them
	// in byte order, and whether the diff was read at all (false: it failed
	// or was not read, and the other three are empty).
	After           []string
	AfterN          int
	AfterMigrations []string
	AfterRead       bool
	// ReadAt is the last good read of the repository, which a stale
	// status's why names the age of (StaleWhy), so a screen can draw that
	// age at its own clock. A read that failed does not move it: a status
	// told from one keeps the read before it. Zero while no Refresh read
	// the repository well.
	ReadAt time.Time
}

// afterShown is how many of the paths changed after an outdated env's
// commit EnvStatus.After keeps.
const afterShown = 3

// HeadMigrationsRan reports whether s's env ran the head's migrations at
// the older commit of the PR it holds: outdated, and Ran says a successful
// deployment holds that commit and the PR's migrations there are the
// head's.
func (s EnvStatus) HeadMigrationsRan() bool { return s.State == StateOutdated && s.Ran > 0 }

// Commit is a commit as the mirror lists it.
type Commit struct {
	SHA     string
	Parents []string
	At      time.Time // committer time (FirstParent only)
}

// Git is the git the package runs, always on the mirror directory dir,
// named to git (never found by git's search, which could walk up into a
// repository around it). NewGit is the real one.
type Git interface {
	// Base returns the branch the mirror's HEAD names: the remote's default
	// branch. dir must be a bare repository of its own (HEAD, objects/ and
	// refs/, and git calls it one) whose origin is repo's and treeless. Only
	// a definite answer that it is none (absent, laid out otherwise, git's
	// "not a git repository", not bare, another repository's origin or
	// none), with ctx not done, wraps ErrNoMirror; anything else is a plain
	// error, and the dir stays as it is.
	Base(ctx context.Context, dir, repo string) (string, error)
	// Clone makes dir, which must be absent, a treeless bare mirror of repo
	// (owner/name), its HEAD the remote's default branch.
	Clone(ctx context.Context, dir, repo string, env map[string]string) error
	// Fetch fetches refspecs (forced, explicit) from the mirror's origin
	// with the tree:0 filter. A refspec whose source the remote lacks fails
	// with a *MissingRefError.
	Fetch(ctx context.Context, dir string, env map[string]string, refspecs []string) error
	// Refs lists the mirror's refs under the prefixes (such as
	// "refs/heads/"), by full name.
	Refs(ctx context.Context, dir string, prefixes ...string) (map[string]string, error)
	// FirstParent lists at most limit commits of rev's first-parent chain,
	// newest first, with their parents and committer times.
	FirstParent(ctx context.Context, dir, rev string, limit int) ([]Commit, error)
	// Graph lists the commits reachable from include and from none of
	// exclude, with their parents, every commit before its parents (no
	// times). One process, whatever the number of revisions.
	Graph(ctx context.Context, dir string, include, exclude []string) ([]Commit, error)
	// ChangedPaths lists the paths head changes since its merge base with
	// base (`git diff --name-only base...head`); in a treeless mirror it
	// fetches the two trees it needs.
	ChangedPaths(ctx context.Context, dir string, env map[string]string, base, head string) ([]string, error)
}

// ErrNoMirror is what Git.Base's error wraps when dir is no mirror: Refresh
// moves such a dir aside and clones the mirror again.
var ErrNoMirror = errors.New("no mirror")

// MissingRefError is Git.Fetch's error when the remote has no Ref.
type MissingRefError struct{ Ref string }

func (e *MissingRefError) Error() string { return "the remote has no " + e.Ref }

// ErrNotReadable is what GitHub.DeploymentsOf's error wraps on a 403 or a
// 404: the token may not read deployments, which never means "none".
var ErrNotReadable = errors.New("not readable")

// Deployment is a GitHub deployment of an environment.
type Deployment struct {
	ID        int64
	SHA       string // the commit GitHub resolved the deployment's ref to
	Ref       string // the ref as created (the deploy records the tip's sha)
	CreatedAt time.Time
	Success   bool // it has a success status
}

// Deployments is one read of an environment's deployments.
type Deployments struct {
	// ETag is the answer's ETag, to send as If-None-Match next time.
	ETag string
	// NotModified: GitHub answered 304 to the etag sent; List is empty and
	// the last list stands.
	NotModified bool
	// List is the deployments, newest first (a page is enough: the newest
	// successful one is what counts).
	List []Deployment
}

// Run is a workflow run on a commit.
type Run struct {
	ID         int64
	URL        string
	Status     string // queued, in_progress, completed, ...
	Conclusion string // once completed: success, failure, cancelled, timed_out, skipped, ...
	CreatedAt  time.Time
	// Failed are the failing jobs of a completed run that did not succeed;
	// nil when they were not read.
	Failed []Job
}

// Job is a failing job of a run.
type Job struct {
	Name string
	// Paths are the repository paths its failure names (its check run's
	// annotations); empty = it names none, or they could not be read, so
	// whether the failure is a PR's cannot be told from it.
	Paths []string
	// RunnerLost: an annotation of its check run tied to no file says its
	// runner went away (github.Annotations): the machine failed, not the
	// code. False when the annotations were not read.
	RunnerLost bool
}

// RunnerLost is the words of a run whose every failing job lost its runner
// (a spot interruption), before the jobs' names: an effect's Why says
// "ci.yml failed on the merge: the runner was lost (<job>)".
const RunnerLost = "the runner was lost"

// ResolverGaveUp starts the Why of every deploy that ended because the
// resolver did not merge its conflict: it had its tries, did not start,
// ran over its time, failed or answered what no deploy takes.
const ResolverGaveUp = "conflict: the resolver"

// RunnerLostRun reports whether the run failed on lost runners alone: its
// failing jobs were read, there is one at least, and every one lost its
// runner. One red job beside a lost runner may be the code's.
func RunnerLostRun(r *Run) bool {
	return len(r.Failed) > 0 && !slices.ContainsFunc(r.Failed, func(j Job) bool { return !j.RunnerLost })
}

// lostJobsShown is how many job names runnerLostWhy names.
const lostJobsShown = 3

// runnerLostWhy is RunnerLost with the names of the run's failing jobs,
// lostJobsShown at most, "+N" for the rest.
func runnerLostWhy(r *Run) string {
	names := make([]string, 0, lostJobsShown)
	for _, j := range r.Failed[:min(lostJobsShown, len(r.Failed))] {
		names = append(names, oneLine(j.Name))
	}
	if n := len(r.Failed) - lostJobsShown; n > 0 {
		names = append(names, "+"+strconv.Itoa(n))
	}
	return RunnerLost + " (" + strings.Join(names, ", ") + ")"
}

// GitHub is what the package reads from GitHub as the poll identity.
type GitHub interface {
	// DeploymentsOf reads the environment's deployments, newest first, each
	// with whether it has a success status, sending etag as If-None-Match
	// ("" = none). A 403 or 404 is an error that wraps ErrNotReadable.
	DeploymentsOf(ctx context.Context, repo, environment, etag string) (Deployments, error)
	// RunsOf lists the runs of the workflow file (Workflow) on the commit
	// sha, newest first; the newest, when it failed, carries its failing
	// jobs.
	RunsOf(ctx context.Context, repo, workflow, sha string) ([]Run, error)
}

// Deps is what a Client runs on.
type Deps struct {
	Git    Git
	GitHub GitHub
	// Mirror is the repository's mirror dir; ok false = not configured or
	// its volume is absent (dir, when not "", says which: MirrorDir).
	Mirror func(repo string) (dir string, ok bool)
	// GitEnv is the environment of the fetch (the poll identity's git env:
	// its GH_CONFIG_DIR, the credential helper's login); gh is git's only
	// credential helper, so the operator's own credentials never answer
	// implicitly. Nil, or nil for a repository, and nothing is fetched.
	// MirrorRoot is mirror_dir, where a deploy finds every effect (Step and
	// Cancel scan <mirror_dir>/*/*.deploys); ok false = not configured or
	// its volume is not mounted, and nothing is scanned (MirrorRoot).
	MirrorRoot func() (dir string, ok bool)
	GitEnv     func(repo string) map[string]string
	Now        func() time.Time
	Log        *slog.Logger

	// The deploy's (deploy.go).

	// Stagings lists the staging environments a repository may be deployed
	// to: its [[factory.repo.staging]] entries (config.Stagings). Nil, or no
	// entry for an environment, refuses every deploy to it; the structural
	// rules (the branch is staging-<name>, never master, main, the remote's
	// default branch or production*) apply as well.
	Stagings func(repo string) []Env
	// Resolver resolves a deploy's merge conflict; nil = none: a conflict
	// ends the effect failed, "conflict: resolver not configured".
	Resolver Resolver
	// PushEnv is called right before each push: it applies its own rules
	// (a merge that changes .github/workflows) and returns the env of the
	// push (the bot's credentials); nil = push not configured: the effect
	// ends failed at push.
	PushEnv PushEnv
	// CommitIdentity is the bot's name and email, the author and the
	// committer of a deploy's merge commit. Nil, or an error, ends the
	// effect at merge, "commit identity not configured", with no commit.
	CommitIdentity func(ctx context.Context, repo string) (name, email string, err error)
	// Event records each step's begin, ok and fail (phase) of an effect, by
	// whom it was asked (Effect.By); text holds shas, counts, the effect's
	// own words and paths made safe, never PR text. Nil = not recorded. An
	// event is written in the journal with the state it records and handed
	// to Event after that write, and after the deploys dir's and the
	// effect's flocks are let go (the env's, held for the effect's life and
	// only ever tried, may be held), so a crash between the two hands it on
	// when the effect next loads: at least once. A repeat (a crash, or another
	// client loading the same write) has the same key, (e.ID, e.Seq, step,
	// phase), which the registry dedupes on; e is the effect as that write
	// left it. Each flush delivers in Seq order, but two flushes can
	// interleave (two clients, or a Step beside a Cancel or a Deploy of one
	// client): order a deploy's events by Seq, never by arrival. An ended
	// deploy's outbox is delivered by the next Step's scan (settle). A
	// failure the step tries again records none; the end it leads to records
	// one.
	Event func(e Effect, step, phase, text string)

	// The stale resolutions' (resolution.go, cleanup.go, backfill.go), which
	// Tend keeps.

	// StaleCleanup is [staging] stale_cleanup: CleanupPush ("" too) pushes a
	// stale resolution's cleanup by itself, CleanupAsk writes it waiting for
	// the operator's word (ConfirmCleanup), CleanupOff only reports it.
	StaleCleanup string
	// PRStates answers the states of repo's PRs by number (open, merged
	// with the commit its merge put on the base branch, closed); a number
	// it cannot tell is absent. Nil: no record is ever checked.
	PRStates func(ctx context.Context, repo string, numbers []int) (map[int]PRState, error)
	// FullClone is a full (not shallow, not partial) clone of repo the
	// backfill reads old merges in (the main clone magnum's slots use);
	// ok false: no backfill.
	FullClone func(repo string) (dir string, ok bool)
	// FetchLock takes the fetch lock of FullClone's clone, which the
	// backfill holds while it fetches there: the lock the slots' fetches
	// of that clone take (gitx's, per clone, in this process), so no two
	// fetches write packs or run gc in it at once. It waits while ctx lets
	// it and returns the release. Nil: no lock.
	FetchLock func(ctx context.Context, clone string) (unlock func(), err error)
	// FindPR names the PR whose head branch is branch (its head head when
	// it says so), for a backfilled merge whose message names the branch
	// alone; 0 when it cannot tell. Nil: such a merge's PR is not known.
	FindPR func(ctx context.Context, repo, branch, head string) (int, error)

	// The base merges' checks' (merge_check.go).

	// Steering says where the links and imports of a tree that steer the
	// review agents lead (the review daemon's resolveConfigTargets), each
	// target with its label: tree is a head's, listed in the mirror, and
	// read reads its files there. A merge check reads it for a merge that
	// is not the head's tree, clean or with conflicts
	// (MergeAnswer.Steering). Nil: not read, and the answer says so
	// (SteeringErr).
	Steering func(ctx context.Context, tree gitx.Tree, read func(paths []string) (map[string]string, error)) (map[string]string, error)
	// MergeTimeout bounds one merge check run by Merge (0: two minutes;
	// tests shorten it).
	MergeTimeout time.Duration
}

// Client answers staging status from what Refresh read. It is safe for
// concurrent use.
type Client struct {
	d Deps

	mu      sync.Mutex
	data    map[string]*state    // by repository, lower case
	cloning map[string]time.Time // the mirrors this client clones, by dir: since when
	noted   map[string]bool      // the dirs noteOnce logged
	closed  bool                 // Close ran: no clone starts
	// bg runs the background clones, on life (tests wait for them); Close
	// ends life.
	bg   sync.WaitGroup
	life context.Context
	end  context.CancelFunc

	// The deploy's state: the env flocks this client holds, by deploys dir
	// and env; the journal write whose events it delivered last, by effect;
	// stepping keeps Steps one at a time.
	envLocks map[string]*envLock
	sent     map[EffectID]int
	// lockWait, when set, is how long a step waits for the mirror's flock
	// (lockWait's default; tests shorten it).
	lockWait     time.Duration
	busyLockWait time.Duration // busyLockWait's, when set (tests shorten it)
	// mergeLockWait is how long a merge check waits for the mirror's
	// flock, when set (mergeLockWait's default; tests shorten it).
	mergeLockWait time.Duration
	stepping      sync.Mutex
	// hook, in tests, runs at the named points of a step; an error it
	// returns ends the Step there, as a killed process would.
	hook func(id EffectID, step, point string) error
	// checked is when Tend last checked each repository's records, by
	// repository in lower case.
	checked map[string]time.Time
	// merges are the merge checks Merge started, by repository and query,
	// and mergeBusy the repositories (lower case) one runs in.
	merges    map[mergeKey]*mergeEntry
	mergeBusy map[string]bool
}

// New returns a Client on d.
func New(d Deps) *Client {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	life, end := context.WithCancel(context.Background())
	return &Client{d: d, data: map[string]*state{}, cloning: map[string]time.Time{}, noted: map[string]bool{}, life: life, end: end,
		envLocks: map[string]*envLock{}, sent: map[EffectID]int{}, checked: map[string]time.Time{},
		merges: map[mergeKey]*mergeEntry{}, mergeBusy: map[string]bool{}}
}

// Close stops the client's background clones and waits for them: their
// context ends, so execx ends each git's process group (SIGTERM, then
// SIGKILL), and the half clone is removed; a clone it cut counts as no
// failure. A closed client starts no clone, whatever Refresh it races. It
// also lets go of the env flocks of the deploys it runs: their journals
// stand, and the next client resumes them. The daemons' wiring is to call
// it when a daemon stops.
func (c *Client) Close() {
	c.mu.Lock()
	c.closed = true
	c.end()
	c.mu.Unlock()
	c.bg.Wait()
	c.releaseAll()
}

// key is the repository's key in Client.data.
func key(repo string) string { return strings.ToLower(repo) }

// get returns the repository's last data, nil before any Refresh.
func (c *Client) get(repo string) *state {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data[key(repo)]
}

// set makes st the repository's data.
func (c *Client) set(repo string, st *state) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st != nil { // a failed read keeps the last good read's time
		st.keepGoodAt(c.data[key(repo)])
	}
	c.data[key(repo)] = st
}

// short is a sha cut to 12 characters, for a Why.
func short(sha string) string { return sha[:min(12, len(sha))] }

// errLine is err's first line, redacted and cut to 200 bytes, for a Why or
// a log line.
func errLine(err error) string {
	s, _, _ := strings.Cut(execx.Redact(err.Error()), "\n")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

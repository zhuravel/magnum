// Package evalrun replays one case of an eval corpus (internal/eval) as a
// blind dry-run round and scores it: what `magnum eval run` does for each
// case, in a package the daemon can call too. Each case runs in its own
// scratch layout (registry, reports, a copy of the notes) under the run's
// directory and in a detached worktree of the repository's clone, prepared
// as a per-PR review checkout of the repository is (its copy_files and
// setup, then its teardown), with agents tagged for the run, so the live
// registry, the PR's own agents, another run's agents and the PR's reports
// are never touched. A candidate directory (WithCandidate) replays another
// checkout's prompts and skill.
package evalrun

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/dblock"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/usage"
)

// Case outcomes of RunCase besides the round's (pipeline.Outcome*).
const (
	// OutcomeFlagged: the case is not replayed: an earlier replay of it or
	// of its PR was refused (eval.FlaggedCase), or the live registry holds
	// a Codex flag for its PR, and it may not replay without Codex
	// (RefusedFor).
	OutcomeFlagged = eval.OutcomeFlagged
	// OutcomeBudget: the Codex budget is at or past [usage] codex_soft
	// (Options.Force runs anyway); no later case should start either.
	OutcomeBudget = eval.OutcomeBudget
	// OutcomeError: the case could not run (the round's error outcome).
	OutcomeError = pipeline.OutcomeError
)

// ReleaseTimeout bounds closing a case's agents after its round.
const ReleaseTimeout = 2 * time.Minute

// ErrNoFullReplay is a judge-only replay's error when it finds no scored
// full replay of its case at the same head whose reviewers read what its own
// would to take the reviewers' reports from, or the one it finds left none.
var ErrNoFullReplay = errors.New("no full replay to take the reviewers' reports from")

// RunsRoot is where a layout's eval runs live: <state>/eval/<run id>/, with
// the flagged cases (eval.FlaggedFile) and the cases' worktrees (wt/)
// (paths.Layout.Eval).
func RunsRoot(l paths.Layout) string { return l.Eval() }

// lockPoll is how often a replay waiting for another replay of its case
// tries the case's lock again (lockCase).
var lockPoll = 5 * time.Second

// caseLock is the lock file of case name's replays: RunsRoot/locks/<name>.lock
// (a case name is a file name: eval's idPattern).
func caseLock(l paths.Layout, name string) string {
	return filepath.Join(RunsRoot(l), "locks", name+".lock")
}

// lockCase takes the exclusive lock of case name's replays (caseLock, a
// dblock flock, so a replay that crashes or is killed frees it) for the run
// of o: two replays of one case share its herdr workspace label and, under
// one runs root, its worktree, and destroy each other. While another
// replay holds it, it tries again every lockPoll, saying once that it
// waits and for whom (d.warn: the holder's pid and run); ctx ends the wait.
func lockCase(ctx context.Context, d Deps, o Options, name string) (*dblock.Lock, error) {
	path := caseLock(d.Layout, name)
	me := dblock.Holder{Command: "run " + filepath.Base(o.RunDir), PID: os.Getpid()}
	waiting := false
	for {
		l, err := dblock.Acquire(ctx, path, me, 0, nil)
		var held *dblock.TimeoutError
		if !errors.As(err, &held) {
			return l, err
		}
		if !waiting {
			d.warn("case %s: waiting for another replay of it to end (%s)", name, held.Holder)
			waiting = true
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for another replay of case %s to end (%s): %w", name, held.Holder, ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}

// Deps is what a replay works with.
type Deps struct {
	// Layout is the install's: its logs, locks and gh config directories,
	// the live notes a case copies and the runs root (RunsRoot). A case's
	// scratch layout is a copy of it with Scratch set.
	Layout paths.Layout
	// Config is the config the case reviews with (WithCandidate's for
	// Options.Candidate is applied by RunCase).
	Config *config.Config
	// Store is the live registry, read for the PR's Codex flag and its
	// Codex sessions only (the case's agents manager's gate reads them
	// before every Codex start and text: app.PRSessions); nil = the
	// registry file at Layout.DB(), opened read-only for each read (never
	// created).
	Store *store.Store
	// Logger is the case app's logger (nil = warnings and errors as text to
	// Stderr).
	Logger *slog.Logger
	// Stderr receives the case app's human-readable logs (app.Options).
	Stderr io.Writer
	// Now is the case's clock (nil = time.Now).
	Now func() time.Time
	// Runner replaces the case app's subprocess runner (app.Options; nil =
	// the real one).
	Runner execx.Runner
	// Progress reports a step of the case ("fetching ...", "reviewing in
	// ..."), Warn a problem that does not end it (a worktree left behind,
	// agents that stay open); nil = none.
	Progress func(format string, args ...any)
	Warn     func(format string, args ...any)
	// Scratch is the scratch space of a local round's panes (RunLocal's
	// app: app.Options.Scratch): the factory daemon's own, so its sweep
	// never takes a folder a round of its holds. nil = none (`magnum eval`,
	// the skill gate's replays: their panes keep the TMPDIR they inherit).
	Scratch *scratch.Space
	// Docker has a local round's agents end the Docker stacks they started
	// in their scratch folders before the folders go (app.Options.Docker):
	// the factory daemon's, with Scratch. false = never (an eval replay).
	Docker bool
	// Panes is the destination of the case's panes in a trial of another
	// backend than herdr (`magnum eval run --panes`): herdr-core's space
	// eval in magnum's core session, or Rex's session eval on magnum's own
	// server, never the review or factory panes (app.Options.Panes). A
	// trial's case listens for its agents' hooks (listenHooks) and records
	// its shadow tally (eval.CaseRun.Shadow). Zero = the configured review
	// panes, as before: the daemon's skill gate and the factory's local
	// review leave it zero.
	Panes terminal.Endpoint
	// backends opens a trial's backend (app.Options.Backends; nil = the
	// adapters): the tests' seam.
	backends app.Backends
	// localRound replaces a local round's engine (RunLocal; nil = the
	// real one, runLocalRound): the tests' seam.
	localRound localRoundFunc
	// evalRound replaces a posted case's engine (RunCase; nil = the real
	// one, runEvalRound): the tests' seam.
	evalRound evalRoundFunc
	// runLocal replaces the engine's RunLocal of a local round's app in
	// runLocalRound (nil = the engine's), which still makes the app,
	// listens for the hooks, releases the agents and flushes the tally:
	// the tests' seam.
	runLocal func(ctx context.Context, a *app.App, lr engine.LocalRound) (pipeline.RoundResult, store.PR, error)
	// lookPath finds mise for a case worktree's commands
	// (slots.Deps.LookPath; nil = exec.LookPath): the tests' seam.
	lookPath func(file string) (string, error)
	// localWork is the work a local round reviews outside its own
	// registry (RunLocal's localWork), which its app's agents manager
	// reads before every Codex start and text (app.Options.Work).
	localWork func(ctx context.Context) ([]agents.WorkSession, error)
}

// evalRoundFunc runs a posted case's round: the engine of app a (on the
// case's scratch layout) replays c, then its agents are released. name is
// the case's, for the warnings. Deps.evalRound replaces it in tests.
type evalRoundFunc func(ctx context.Context, a *app.App, name string, c engine.EvalCase) (pipeline.RoundResult, error)

// runEvalRound is a posted case's engine (evalRoundFunc): a's engine's
// RunEval of c, then the close of the round's agents and workspace,
// whatever it answered (a judge still at work is interrupted first).
func (d Deps) runEvalRound(ctx context.Context, a *app.App, name string, c engine.EvalCase) (pipeline.RoundResult, error) {
	e := engine.FromApp(a)
	res, pr, err := e.RunEval(ctx, c)
	if pr.ID != 0 {
		// A judge still at work is interrupted, then the workspace closed;
		// the error names each workspace that stays open.
		d.release(ctx, name, c.Repo, c.Number, func(ctx context.Context) error { return e.ReleaseEval(ctx, pr) })
	}
	return res, err
}

// Options are a case's settings, the run's.
type Options struct {
	// Candidate replays a candidate directory's prompts and skill
	// (WithCandidate); "" = Config's.
	Candidate string
	// JudgeOnly runs the judge alone on the reviewers' reports of the
	// case's newest full replay at the same head whose reviewers read what
	// this replay's would (eval.FullReplayFor: ReviewerInputs of the config
	// the case reviews with, and NoNotes), copied into the case's report
	// directory (engine.EvalCase.JudgeOnly); a case without one, or whose
	// full replay left no reviewer report, fails with ErrNoFullReplay before
	// it reads GitHub or checks anything out.
	JudgeOnly bool
	// NoNotes withholds the repository notes from every role; Keep leaves
	// the case's worktree in place; Force runs past [usage] codex_soft.
	NoNotes, Keep, Force bool
	// WithoutCodex replays a posted case whose PR is flagged the way magnum
	// reviews a flagged PR, without Codex (RefusedFor), as `magnum eval
	// run` does; false refuses it, as the skill gate's replays do: the
	// gate leaves flagged PRs out and compares with replays that ran Codex.
	WithoutCodex bool
	// AgentTag tags the case's agents (agents.Deps.Tag), the run's own;
	// required, so the agents are never named as the PR's own.
	AgentTag string
	// RunDir is the run's directory (RunsRoot/<run id>), an absolute path:
	// the case's scratch tree is RunDir/cases/<case>, and a refused replay
	// is flagged under the run's id, its base name.
	RunDir string
	// Worktrees is the directory the case's worktree goes in,
	// Worktrees/<case> (caseWorktree); "" = `magnum eval run`'s, [eval]
	// worktrees/eval, else RunsRoot/wt. The daemon's gate gives its own
	// (GateWorktrees), so the two never replace each other's worktree of a
	// case.
	Worktrees string
}

// caseWorktree is where case name's worktree goes: o.Worktrees/<name>, else
// [eval] worktrees/eval/<name> (d.Config's), else RunsRoot/wt/<name>.
func caseWorktree(d Deps, o Options, name string) string {
	dir := o.Worktrees
	if dir == "" {
		dir = filepath.Join(RunsRoot(d.Layout), "wt")
		if root := worktreesRoot(d.Config); root != "" {
			dir = filepath.Join(root, "eval")
		}
	}
	return filepath.Join(dir, name)
}

// GateWorktrees is the directory of the skill gate's case worktrees, its
// replays' Options.Worktrees: [eval] worktrees/learn, else
// paths.Layout.LearnEvalWorktrees; never `magnum eval run`'s
// (caseWorktree).
func GateWorktrees(l paths.Layout, cfg *config.Config) string {
	if root := worktreesRoot(cfg); root != "" {
		return filepath.Join(root, "learn")
	}
	return l.LearnEvalWorktrees()
}

// worktreesRoot is cfg's [eval] worktrees ("" = none, or no config).
func worktreesRoot(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return cfg.Eval.Worktrees
}

func (d Deps) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

func (d Deps) progress(format string, args ...any) {
	if d.Progress != nil {
		d.Progress(format, args...)
	}
}

func (d Deps) warn(format string, args ...any) {
	if d.Warn != nil {
		d.Warn(format, args...)
	}
}

// Refused says why case ec is not replayed ("" = it may be): an earlier
// replay of it or of its PR, under any case name, was refused (the runs
// root's eval.FlaggedFile, which cannot be read refuses too), or the live
// registry holds a Codex flag for its PR (liveFlag). A local case, whose
// synthetic PR is in no registry, is refused for Codex's sake instead when
// its round ran a Codex role on a task Codex must not see again
// (localCodexRefusal). It is RefusedFor a replay that may not go without
// Codex, the skill gate's: RefusedFor names no refusal for a posted case
// that replays without Codex.
func Refused(ctx context.Context, d Deps, ec eval.Case) string {
	return RefusedFor(ctx, d, ec, Options{})
}

// RefusedFor is Refused for a replay with o's settings: with
// Options.WithoutCodex, a posted case whose PR is flagged (its live flag, or
// an earlier refused replay of it) is not refused when the roles magnum's
// rounds of the PR run hold no Codex role (flaggedReplay), and RunCase
// replays it with those roles.
func RefusedFor(ctx context.Context, d Deps, ec eval.Case, o Options) string {
	_, why := refusal(ctx, d, ec, o.WithoutCodex)
	return why
}

// refusal is RefusedFor (withoutCodex: Options.WithoutCodex) with, for a
// posted case of a flagged PR that replays without Codex, how it replays
// (nil for any other case).
func refusal(ctx context.Context, d Deps, ec eval.Case, withoutCodex bool) (*noCodex, string) {
	flagged, err := eval.LoadFlagged(RunsRoot(d.Layout))
	if err != nil {
		return nil, "the flagged replays cannot be read (" + err.Error() + "), so the case is not replayed"
	}
	if ec.Local() {
		if f, ok := eval.FlaggedCase(flagged, ec); ok {
			return nil, f.Refusal()
		}
		return nil, localCodexRefusal(ctx, d, ec, flagged)
	}
	nc, why := flaggedReplay(ctx, d, ec, flagged)
	if nc != nil && !withoutCodex {
		return nil, nc.refusal
	}
	return nc, why
}

// RunCase replays case ec and scores it. Every failure becomes the case's
// outcome (OutcomeError, OutcomeBudget, OutcomeFlagged or the round's); a
// refused replay is flagged (eval.MarkFlagged) so that it never runs again.
// It starts nothing for options without an absolute RunDir or an AgentTag
// (checked first), for a case RefusedFor names, of a repository no watch
// covers, or whose candidate is no candidate. A posted case of a flagged PR
// that o lets go without Codex (Options.WithoutCodex) replays with the roles
// magnum's rounds of the PR run (flaggedReplay), says so once (Progress) and
// records the judge and its own inputs (eval.CaseRun.NoCodexJudge,
// noCodexInputs). One replay of a case runs at
// a time, whoever starts it (`magnum eval run`, eval-at.sh through it, the
// daemon's gate): it holds the case's lock (lockCase) from its first check
// to the end of its cleanup, a second replay of the case waiting for it, and
// Started is when it took the lock. Its worktree is prepared as a per-PR
// review checkout of the repository for the PR's number and torn down
// before it goes (addCaseWorktree): a setup that fails ends the case
// eval.OutcomeEnvironment, never scored. A local case (eval.KindLocal)
// replays its round from its frozen inputs (replayLocal) after the same
// checks, the budget's included.
func RunCase(ctx context.Context, d Deps, ec eval.Case, o Options) (out eval.CaseRun) {
	cr := eval.CaseRun{Case: ec.Name, Kind: ec.Kind, PR: ec.PR, Head: ec.Head}
	fail := func(outcome string, err error) eval.CaseRun {
		if cr.Started.IsZero() {
			cr.Started = d.now()
		}
		cr.Outcome, cr.Error = outcome, err.Error()
		return cr
	}
	switch {
	case !filepath.IsAbs(o.RunDir):
		return fail(OutcomeError, fmt.Errorf("evalrun: case %q needs its run's directory as an absolute path (Options.RunDir), not %q", ec.Name, o.RunDir))
	case o.AgentTag == "":
		return fail(OutcomeError, fmt.Errorf("evalrun: case %q needs its run's agent tag (Options.AgentTag), so its agents are never the PR's own", ec.Name))
	}
	lock, err := lockCase(ctx, d, o, ec.Name)
	if err != nil {
		return fail(OutcomeError, err)
	}
	defer lock.Release() // deferred first, so it runs after every other cleanup: the worktree's removal, the app's close
	cr.Started = d.now()
	nc, why := refusal(ctx, d, ec, o.WithoutCodex)
	if why != "" {
		return fail(OutcomeFlagged, errors.New(why))
	}
	cfg := d.Config
	if o.Candidate != "" {
		var err error
		if cfg, err = WithCandidate(cfg, o.Candidate); err != nil {
			return fail(OutcomeError, err)
		}
	}
	full := ec.Owner + "/" + ec.Repo
	w := cfg.WatchFor(full)
	if w == nil {
		return fail(OutcomeError, fmt.Errorf("%s is not watched: add it to a [[watch]] so magnum knows its roles and identity", full))
	}
	if nc != nil {
		// A flagged PR's case: the roles magnum's rounds of it run, under inputs of its own.
		w = nc.watch(w)
		cr.NoCodexJudge, cr.Inputs = nc.judge, eval.TrialInputs(noCodexInputs(cfg, w), d.panes())
		d.progress("%s, so the case replays as magnum reviews a flagged PR: without Codex, with %s as judge", nc.why, nc.judge)
	}
	var local LocalInputs // a local case's frozen inputs
	if ec.Local() {
		var outcome string
		if local, outcome, err = localCaseInputs(d, cfg, w, ec, o); err != nil {
			return fail(outcome, err)
		}
	}
	var stored eval.CaseRun // the full replay whose reviewer reports a judge-only replay takes
	if o.JudgeOnly {
		runs, err := eval.ListRuns(RunsRoot(d.Layout))
		if err != nil {
			return fail(OutcomeError, err)
		}
		// A trial takes a full trial of its own backend alone (eval.Run.ReviewedOtherwise), whose
		// reviewer inputs name the backend (eval.TrialInputs).
		like := eval.Run{ReviewerInputs: eval.TrialInputs(ReviewerInputs(cfg), d.panes()), NoNotes: o.NoNotes, Panes: d.panes()}
		r, fc, ok := eval.FullReplayFor(runs, ec.Name, ec.Head, &like)
		if !ok || fc.ReportDir == "" {
			why := "has no scored full replay"
			if other, _, ok := eval.FullReplayFor(runs, ec.Name, ec.Head, nil); ok && other.ReviewedOtherwise(like) != "" {
				why += fmt.Sprintf(" whose reviewers read what this replay's would (the newest, run %s, does not count: %s)", other.ID, other.ReviewedOtherwise(like))
			}
			return fail(OutcomeError, fmt.Errorf("%w: case %q at %s %s; run `%s` first", ErrNoFullReplay, ec.Name, textx.ShortSHA(ec.Head), why, d.fullReplayCommand(ec, o)))
		}
		stored, cr.JudgeOnly, cr.ReportsRun = fc, true, r.ID
	}
	if why := budget(ctx, cfg, o.Force); why != "" {
		return fail(OutcomeBudget, errors.New(why))
	}
	cr.CodexBefore = codexUsed(ctx, cfg) // the points the case uses
	defer func() { out.CodexAfter = codexUsed(context.WithoutCancel(ctx), cfg) }()
	if ec.Local() {
		// What its round reads, not the run's (the posted reviewer prompt); a trial's inputs name its backend.
		cr.Inputs = eval.TrialInputs(LocalReviewInputs(cfg), d.panes())
		return d.replayLocal(ctx, cfg, w, ec, local, o, cr)
	}

	scratch := filepath.Join(o.RunDir, "cases", ec.Name)
	layout := d.Layout // logs, locks and the gh config dirs stay the install's
	layout.Scratch = scratch
	if err := layout.EnsureDirs(); err != nil {
		return fail(OutcomeError, err)
	}
	notes := !o.NoNotes
	if notes {
		if err := copyNotes(d.Layout, layout, ec.Owner, ec.Repo); err != nil {
			return fail(OutcomeError, fmt.Errorf("copy the repository notes: %w", err))
		}
		cr.Notes = notesHashes(layout, ec.Owner, ec.Repo)
	}
	var reports []agents.Report
	if o.JudgeOnly {
		var err error
		if reports, err = copyReports(cfg, w, stored.ReportDir, layout.ReviewDir(ec.Owner, ec.Repo, ec.Number, ec.Head)); err != nil {
			return fail(OutcomeError, fmt.Errorf("copy the reviewers' reports of run %s: %w", cr.ReportsRun, err))
		}
		if !slices.ContainsFunc(reports, func(r agents.Report) bool { return r.Status == pipeline.ReportOK }) {
			return fail(OutcomeError, fmt.Errorf("%w: run %s left no reviewer report in %s (removed since?); run `%s` first",
				ErrNoFullReplay, cr.ReportsRun, tilde(stored.ReportDir), d.fullReplayCommand(ec, o)))
		}
	}
	logger := d.Logger
	if logger == nil {
		logger = app.NewLogger(nil, d.Stderr, slog.LevelWarn)
	}
	a, err := app.New(cfg, layout, app.Options{AgentTag: o.AgentTag, Stderr: d.Stderr, Logger: logger, Runner: d.Runner,
		Work: func(ctx context.Context) ([]agents.WorkSession, error) {
			return app.PRSessions(ctx, d.Store, d.Layout, full, ec.Number)
		},
		Panes: d.Panes, Backends: d.backends})
	if err != nil {
		return fail(OutcomeError, err)
	}
	defer a.Close()

	mainClone, err := clone(ctx, a.Git, cfg, w, ec)
	if err != nil {
		return fail(OutcomeError, err)
	}
	gh := a.GitHub(w.PollIdentity)
	if gh == nil {
		return fail(OutcomeError, fmt.Errorf("no GitHub client for poll identity %q", w.PollIdentity))
	}
	details, _, err := gh.Details(ctx, ec.Owner, ec.Repo, []int{ec.Number})
	if err != nil {
		return fail(OutcomeError, fmt.Errorf("read %s from GitHub: %w", ec.PR, err))
	}
	pd, ok := details[ec.Number]
	if !ok {
		return fail(OutcomeError, fmt.Errorf("%s not found on GitHub", ec.PR))
	}
	d.progress("fetching %s into %s", ec.Head[:12], tilde(mainClone))
	if err := a.Git.FetchCommit(ctx, mainClone, ec.Head, ec.Number); err != nil {
		return fail(OutcomeError, err)
	}
	prep, done, outcome, err := d.addCaseWorktree(ctx, cfg, a.Git, a.Runner, o, ec.Name, full, ec.Number, mainClone, ec.Head,
		cmp.Or(ec.Base, pd.BaseRefName))
	defer done()
	if err != nil {
		return fail(outcome, err)
	}
	wt := prep.wt
	worktrees := filepath.Dir(wt)

	round := d.evalRound
	if round == nil {
		round = d.runEvalRound
	}
	d.progress("reviewing in %s, agents tagged %s (blind, nothing is posted)", d.where(ec.Repo, ec.Number), a.AgentTag)
	stopHooks := d.listenHooks(ctx, a, a.AgentTag)
	defer stopHooks()
	res, runErr := round(ctx, a, ec.Name, engine.EvalCase{
		Owner: ec.Owner, Repo: ec.Repo, Number: ec.Number, URL: cmp.Or(pd.URL, fmt.Sprintf("https://github.com/%s/pull/%d", full, ec.Number)),
		Head: ec.Head, BaseRef: cmp.Or(ec.Base, pd.BaseRefName), DefaultBranch: cmp.Or(ec.Base, pd.BaseRefName),
		Title: pd.Title, Author: pd.AuthorLogin, AuthorType: pd.AuthorType,
		Checkout: wt, CheckoutEnv: prep.plan.Env, Worktrees: worktrees, MainClone: mainClone, Watch: *w, Identity: w.Identity, Notes: notes,
		JudgeOnly: o.JudgeOnly, Reports: reports,
	})
	stopHooks()
	cr.Shadow = d.caseShadow(context.WithoutCancel(ctx), a)
	cr.ReportDir = res.ReportDir
	cr.Outcome = cmp.Or(res.Outcome, pipeline.OutcomeError)
	if runErr != nil {
		cr.Error = runErr.Error()
	} else if res.Error != "" {
		cr.Error = res.Error
	}
	if cr.Outcome == pipeline.OutcomeRefused {
		if err := eval.MarkFlagged(RunsRoot(d.Layout), eval.Flagged{Case: ec.Name, PR: ec.PR, Head: ec.Head, Run: filepath.Base(o.RunDir),
			Reason: cr.Error, At: d.now()}); err != nil {
			d.warn("%v", err)
		}
	}
	if res.ReportDir == "" {
		return cr
	}
	cr.ResultFile = filepath.Join(res.ReportDir, judgeReport(cfg, w))
	data, err := os.ReadFile(cr.ResultFile)
	if err != nil {
		cr.Error = cmp.Or(cr.Error, "no judge result: "+err.Error())
		return cr
	}
	result, err := eval.ParseResult(data)
	if err != nil {
		cr.Error = cmp.Or(cr.Error, err.Error())
		return cr
	}
	score := eval.ScoreCase(ec, result)
	cr.Score = &score
	return cr
}

// fullReplayCommand is the `magnum eval run` that makes the full replay a
// judge-only replay of ec with o's settings can take its reports from: the
// same candidate and notes setting, and in a trial the same panes (Panes),
// without --judge-only.
func (d Deps) fullReplayCommand(ec eval.Case, o Options) string {
	cmd := "magnum eval run --case " + ec.Name
	if o.Candidate != "" {
		cmd += " --candidate " + tilde(o.Candidate)
	}
	if o.NoNotes {
		cmd += " --no-notes"
	}
	if d.trial() {
		cmd += " --panes " + d.panes()
	}
	return cmd
}

// budget says why no case may start now ("" = it may): the Codex budget at
// or past [usage] codex_soft, which real reviews need more, unless force.
func budget(ctx context.Context, cfg *config.Config, force bool) string {
	soft := cfg.Usage.CodexSoft
	if force || soft <= 0 {
		return ""
	}
	snap, err := usage.Codex(ctx, cfg.Usage.CodexHome, time.Now())
	if err != nil {
		return "" // no gauge: the round's own health checks stop at a limit
	}
	if used := snap.Used(); used >= soft {
		return fmt.Sprintf("Codex budget at %.0f%%, past [usage] codex_soft %.0f%%: real reviews come first (--force to run anyway)", used, soft)
	}
	return ""
}

// codexUsed is the Codex budget used now (usage.Codex: the newest snapshot
// of the account's sessions), nil when there is none to read.
func codexUsed(ctx context.Context, cfg *config.Config) *float64 {
	snap, err := usage.Codex(ctx, cfg.Usage.CodexHome, time.Now())
	if err != nil {
		return nil
	}
	used := snap.Used()
	return &used
}

// clone is the clone a case's worktree is added to: the pool's main clone,
// else the existing clone under the watch's clone_root. A replay never
// clones.
func clone(ctx context.Context, g *gitx.Client, cfg *config.Config, w *config.Watch, ec eval.Case) (string, error) {
	full := ec.Owner + "/" + ec.Repo
	if p := cfg.PoolFor(full); p != nil {
		return p.MainClone, nil
	}
	dir, err := g.FindClone(ctx, w.CloneRoot, ec.Owner, ec.Repo)
	if err != nil {
		return "", fmt.Errorf("no clone of %s under %s: %w\nfix: gh repo clone %s %s", full, tilde(w.CloneRoot), err,
			full, filepath.Join(tilde(w.CloneRoot), ec.Repo))
	}
	return dir, nil
}

// judgeReport is the file name of the watch's judge result.
func judgeReport(cfg *config.Config, w *config.Watch) string {
	for _, role := range cfg.RolesFor(w) {
		if role.Judge {
			return role.ReportFile()
		}
	}
	return "codex-judge.json"
}

// copyNotes copies the live notes of owner/repo (the .md file and its
// harness directory) into the scratch layout, so the judge reads what a real
// round would and its rewrite stays in the scratch tree. No notes: nothing.
func copyNotes(live, scratch paths.Layout, owner, repo string) error {
	src, dst := engine.NotesPath(live, owner, repo), engine.NotesPath(scratch, owner, repo)
	if src == "" || dst == "" {
		return nil
	}
	if err := copyFile(src, dst); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	srcDir, dstDir := engine.NotesDir(live, owner, repo), engine.NotesDir(scratch, owner, repo)
	return filepath.WalkDir(srcDir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(srcDir, p)
		if de.IsDir() {
			return os.MkdirAll(filepath.Join(dstDir, rel), 0o700)
		}
		if !de.Type().IsRegular() {
			return nil
		}
		return copyFile(p, filepath.Join(dstDir, rel))
	})
}

// copyReports copies the reviewer reports of a full replay (its report
// directory from) into a judge-only replay's (to) and lists them for the
// round (engine.EvalCase.Reports): one per reviewer of the watch that a
// replay's round runs (config.Role.ShouldRun of a first round), with the
// copy when the full replay left its report, else missing, as the judge of
// the full replay was told.
func copyReports(cfg *config.Config, w *config.Watch, from, to string) ([]agents.Report, error) {
	var out []agents.Report
	for _, role := range cfg.RolesFor(w) {
		if role.Judge || !role.ShouldRun(false, false) {
			continue
		}
		src, dst := filepath.Join(from, role.ReportFile()), filepath.Join(to, role.ReportFile())
		st, err := os.Stat(src)
		switch {
		case errors.Is(err, fs.ErrNotExist) || err == nil && st.Size() == 0:
			out = append(out, agents.Report{Role: role.Name, Status: pipeline.ReportMissing, Missing: true})
			continue
		case err != nil:
			return nil, err
		}
		if err := copyFile(src, dst); err != nil {
			return nil, err
		}
		out = append(out, agents.Report{Role: role.Name, Path: dst, Status: pipeline.ReportOK})
	}
	return out, nil
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}

// notesHashes is what notes a case's judge reads: the hashes of the scratch
// copy of owner/repo's notes (eval.HashNotes), taken before the round can
// rewrite them; nil when they cannot be read.
func notesHashes(scratch paths.Layout, owner, repo string) map[string]string {
	file := engine.NotesPath(scratch, owner, repo)
	if file == "" {
		return nil
	}
	m, err := eval.HashNotes(file, engine.NotesDir(scratch, owner, repo))
	if err != nil {
		return nil
	}
	return m
}

// liveFlag is why case ec is not replayed when the live registry holds a
// Codex flag for its PR (store.KVPRCodexFlag, read by prFlag; "" = none):
// the flag's sentence, or why the registry could not say, which refuses the
// case too (a flag that cannot be read counts).
func liveFlag(ctx context.Context, d Deps, ec eval.Case) string {
	f, ok, err := prFlag(ctx, d, ec.Owner, ec.Repo, ec.Number)
	switch {
	case err != nil:
		return flagUnread(ec, err)
	case !ok:
		return ""
	}
	return f.Sentence(ec.PR)
}

// flagUnread is why case ec is not replayed when the live registry cannot
// say whether its PR is flagged (prFlag's err).
func flagUnread(ec eval.Case, err error) string {
	return "the registry cannot say whether Codex flagged " + ec.PR + " (" + err.Error() + "), so the case is not replayed"
}

// prFlag is the Codex flag the live registry holds for PR number of
// owner/repo (store.KVPRCodexFlag; ok false: none), read only: Deps.Store's,
// else the registry file opened read-only, never created. A registry that
// is not there, or does not know the repository or the PR, holds no flag; a
// record that cannot be parsed is a flag still (engine.ParseCodexFlag); an
// error is a read that failed, which its callers take as a flag they could
// not read.
func prFlag(ctx context.Context, d Deps, owner, repo string, number int) (engine.CodexFlag, bool, error) {
	if d.Store != nil {
		r, err := d.Store.RepoByFullName(ctx, owner+"/"+repo)
		if errors.Is(err, store.ErrNotFound) {
			return engine.CodexFlag{}, false, nil
		}
		if err != nil {
			return engine.CodexFlag{}, false, err
		}
		pr, err := d.Store.PRByRepoNumber(ctx, r.ID, number)
		if errors.Is(err, store.ErrNotFound) {
			return engine.CodexFlag{}, false, nil
		}
		if err != nil {
			return engine.CodexFlag{}, false, err
		}
		v, ok, err := d.Store.GetKV(ctx, store.KVPRCodexFlag(pr.ID))
		if err != nil || !ok {
			return engine.CodexFlag{}, false, err
		}
		return engine.ParseCodexFlag(v), true, nil
	}
	path := d.Layout.DB()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return engine.CodexFlag{}, false, nil
	}
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		return engine.CodexFlag{}, false, err
	}
	defer db.Close()
	var id int64
	err = db.QueryRowContext(ctx, `SELECT p.id FROM prs p JOIN repos r ON r.id = p.repo_id
WHERE lower(r.owner) = lower(?) AND lower(r.name) = lower(?) AND p.number = ?`, owner, repo, number).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return engine.CodexFlag{}, false, nil
	}
	if err != nil {
		return engine.CodexFlag{}, false, err
	}
	var v string
	err = db.QueryRowContext(ctx, "SELECT value FROM kv WHERE key = ?", store.KVPRCodexFlag(id)).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return engine.CodexFlag{}, false, nil
	}
	if err != nil {
		return engine.CodexFlag{}, false, err
	}
	return engine.ParseCodexFlag(v), true, nil
}

// registryKV reads key of the live registry, read only: Deps.Store's, else
// the registry file's as prFlag opens it. A registry that is not there holds
// no key.
func (d Deps) registryKV(ctx context.Context, key string) (string, bool, error) {
	if d.Store != nil {
		return d.Store.GetKV(ctx, key)
	}
	path := d.Layout.DB()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		return "", false, err
	}
	defer db.Close()
	var v string
	err = db.QueryRowContext(ctx, "SELECT value FROM kv WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// readOnlyDSN opens the registry at path read-only, never creating it.
func readOnlyDSN(path string) string {
	u := url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(1000)&_pragma=temp_store(MEMORY)"}
	return u.String()
}

// tilde shortens a path under $HOME to ~/...
func tilde(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || p == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if rel, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~/" + rel
	}
	return p
}

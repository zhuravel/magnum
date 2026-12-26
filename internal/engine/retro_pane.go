package engine

// The retro's classifier (DECISIONS "Learning loop: daily retro"): one
// interactive agent per retro, in a herdr pane, prompted once per PR. It is
// driven the way `magnum eval` drives a replay: a scratch registry under the
// retro's run directory holds its session and runs, a Manager tagged
// "learn" starts it (its name hashes the tag, so it never meets a PR's own
// agents), and a scratch engine observes herdr for it while it works
// (observeEvery), so trust dialogs, permission prompts (answered No), the
// hooks review and the end of a turn (agents.ObserveSnapshotAt, two idle
// observations) behave exactly as in rounds. The daemon's own observation
// never sees it: its sessions live in the scratch registry. The live
// registry gets only what the retro job stores. The notes curator
// (notes_curate.go) is the same kind of agent: a paneAgent with its own
// paneSpec.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/learn"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

const (
	// LearnAgentTag tags the retro's agent (agents.Deps.Tag), as "eval"
	// tags a replay's.
	LearnAgentTag = "learn"
	// learnWorkspace labels its herdr workspace.
	learnWorkspace = "learn retro"
	// learnScratch is the scratch registry's directory in a run directory,
	// removed when the retro ends with its agent closed.
	learnScratch = ".scratch"
	// learnRepoOwner, learnRepoName and learnNumber name the scratch row
	// the agent's session hangs on; with the tag they make its herdr name
	// (agents.TaggedAgentName), the same for every retro.
	learnRepoOwner = "magnum"
	learnRepoName  = "retro"
	learnNumber    = 1
	// learnPoll is how often a turn's run row is read.
	learnPoll = 2 * time.Second
)

// RetroObserveEvery is how often the retro's agent is observed.
var RetroObserveEvery = 10 * time.Second

// paneBlockedWait is how long a pane agent's turn may show herdr's blocked
// status (a dialog magnum does not answer, such as Claude Code's consent
// before it bills Fable to usage credits) before wait ends the turn: escape,
// and its screen is read as for any turn without an answer.
const paneBlockedWait = 2 * time.Minute

// paneQuietWait bounds a pane agent's wait at Close for herdr to show the
// agent it interrupted idle (release). It is half a round's stop's wait
// (abortQuietWait), so that with Park's tries after it (abortParkTries, 2 s
// apart) and a Quit's own wait (ctrl+c, 1 s, ctrl+c, agents.QuitIdleTimeout)
// the Close of an agent that stays at work fits in the wait of the daemon
// stop (shutdownWait) that closes a retro, a curator, a critic or an editor
// mid-turn: the stop does not leave while the Close still ends the agent.
// It is agents.StopQuietWait, the factory's stop of a fix loop's bound too.
const paneQuietWait = agents.StopQuietWait

// paneProofWait is how long a session has to prove its hooks (proof).
const paneProofWait = 2 * time.Minute

// paneAgents is the part of *agents.Manager the retro's classifier drives.
type paneAgents interface {
	Agents
	PreflightRole(ctx context.Context, role config.Role) error
	Quit(ctx context.Context, s store.Session) error
	NewRun(ctx context.Context, pr store.PR, role agents.Role, kind string, round int) (store.Run, error)
	Submit(ctx context.Context, run store.Run, text string) error
	ReadRecent(ctx context.Context, s store.Session, lines int) (string, error)
	// NoteModelLimit records a session's model limit in the scratch
	// registry, so the next launch there starts on a fallback.
	NoteModelLimit(ctx context.Context, s store.Session, h agents.Health) (agents.ModelLimit, error)
}

var _ paneAgents = (*agents.Manager)(nil)

// paneDeps are the pane classifier's collaborators.
type paneDeps struct {
	Config *config.Config
	Layout paths.Layout
	Logger *slog.Logger
	// Herdr takes the snapshots the scratch engine observes; Keys sends
	// keys to an agent (a turn past [learn] timeout is interrupted with esc,
	// a leftover agent quit with ctrl+c) and CloseWorkspace closes a herdr
	// workspace (the agent's, when Park could not).
	Herdr          Herdr
	Keys           func(ctx context.Context, target string, keys ...string) error
	CloseWorkspace func(ctx context.Context, id string) error
	// Agents makes the agents manager over the scratch registry
	// (agents.New with the live herdr client, tagged LearnAgentTag), its
	// gate reading the work through refusals (agents.Deps.Refusals: the
	// scratch registry's sessions and those of the live work the agent's
	// texts carry, paneAgent.refusals).
	Agents func(st *store.Store, cfg *config.Config, layout paths.Layout, refusals agents.WorkReader) paneAgents
	// Store is the daemon's live registry, which holds the per-model limits
	// rounds and pane jobs share: a pane agent's scratch registry starts
	// with its kind's limits (agents.CopyModelLimits), and a limit the agent
	// hits is recorded there too. nil: a job's limits stay in the job.
	Store *store.Store
	// Hooks is the daemon's router of its agents' hook events (hooks.go): a
	// pane agent's manager registers there while it runs, so the events of
	// its pane reach it. nil, or a daemon that does not listen: none do.
	Hooks *hookRouter
	// Now and Sleep as in Deps (nil = the real ones); ObserveEvery and Poll
	// default to RetroObserveEvery and learnPoll.
	Now          func() time.Time
	Sleep        func(ctx context.Context, d time.Duration) error
	ObserveEvery time.Duration
	Poll         time.Duration
	// OpenScratch opens the job's scratch registry at path, a new file the
	// first time (nil = store.Open, which migrates it); tests open one
	// seeded from a migrated image.
	OpenScratch func(path string) (*store.Store, error)
}

// withDefaults fills d's optional fields.
func (d paneDeps) withDefaults() paneDeps {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = sleepCtx
	}
	if d.ObserveEvery <= 0 {
		d.ObserveEvery = RetroObserveEvery
	}
	if d.Poll <= 0 {
		d.Poll = learnPoll
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.OpenScratch == nil {
		d.OpenScratch = store.Open
	}
	return d
}

// paneSpec says which pane agent a paneAgent is: what it is called in logs
// and errors, the label of its herdr workspace, the scratch row its session
// hangs on (with LearnAgentTag they make its herdr name, the same for every
// run) and the role it runs as. closeBusy: an agent that neither Park nor
// Quit ends at Close, still at work after its interrupt, is ended by closing
// its workspace when that is its own (ownWorkspace: the spec's label, its
// pane alone): the staging resolver's, whose slot goes back right after its
// Close. The retro, the curator, the critic and the editor never force it at
// their Close; an agent that stays is the tick's to end once no job runs
// (sweepLearnPanes).
type paneSpec struct {
	what        string
	workspace   string
	owner, name string
	role        func(*config.Config) config.Role
	closeBusy   bool
}

// retroPane is the retro's classifier.
var retroPane = paneSpec{what: "retro", workspace: learnWorkspace, owner: learnRepoOwner, name: learnRepoName,
	role: (*config.Config).LearnRole}

// paneClassifiers is Deps.Classifier for the pane agent: a classifier per
// retro run, which sets itself up at its first PR.
func paneClassifiers(d paneDeps) func(context.Context, RetroRun) (Classifier, error) {
	d = d.withDefaults()
	return func(_ context.Context, run RetroRun) (Classifier, error) {
		c := &paneClassifier{paneAgent: &paneAgent{d: d, spec: retroPane, dir: run.Dir, id: run.ID}, run: run,
			prs: map[int64]ClassifyJob{}, whose: map[string]int64{}}
		c.work = c.liveWork
		return c, nil
	}
}

// paneClassifier is one retro's agent.
type paneClassifier struct {
	*paneAgent
	run RetroRun
	// saw is the job whose text the agent's session was given last: a
	// Codex refusal its next text meets (agents.RefusedError) is of that
	// job's PR, which a first text of the next PR's job finds.
	saw *ClassifyJob
	// prs are the jobs whose PRs' content the agent's session was given or
	// is about to be, by the live PR's id, whose Codex sessions its
	// manager's gate reads before every start and text (liveWork); whose
	// is the live PR of each session the last such read found (by its
	// registry and row id), which a refusal there is of (refusedJob). mu
	// guards both: the gate reads them on the manager's goroutines.
	mu    sync.Mutex
	prs   map[int64]ClassifyJob
	whose map[string]int64
}

// liveWork is the agent's work (paneAgent.work): the Codex sessions of every
// PR its session was given or is about to be (prs) in the live registry and
// in the factory's agents store (app.PRSessions), so its manager never
// starts or types into a Codex session whose work, any of it, a Codex
// session refused.
func (c *paneClassifier) liveWork(ctx context.Context) ([]agents.WorkSession, error) {
	c.mu.Lock()
	jobs := slices.Collect(maps.Values(c.prs))
	c.mu.Unlock()
	var out []agents.WorkSession
	whose := map[string]int64{}
	for _, j := range jobs {
		ws, err := app.PRSessions(ctx, c.d.Store, c.d.Layout, j.Repo.FullName(), j.PR.Number)
		if err != nil {
			return nil, fmt.Errorf("%s#%d: %w", j.Repo.FullName(), j.PR.Number, err)
		}
		for _, w := range ws {
			whose[sessionKey(w.Registry, w.Session.ID)] = j.PR.ID
		}
		out = append(out, ws...)
	}
	c.mu.Lock()
	maps.Copy(c.whose, whose)
	c.mu.Unlock()
	return out, nil
}

// sessionKey names session id of registry registry ("" for the manager's
// own).
func sessionKey(registry string, id int64) string {
	return registry + "\x00" + strconv.FormatInt(id, 10)
}

// refusedJob is the job whose PR the refusal err holds is of: the live PR
// whose session holds it (whose), else, for one in the agent's own
// session, the job its session was given last (saw), else job.
func (c *paneClassifier) refusedJob(err error, job ClassifyJob) ClassifyJob {
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	if ok && !rerr.Own() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if j, ok := c.prs[c.whose[sessionKey(rerr.Registry, rerr.Session)]]; ok {
			return j
		}
		return job
	}
	if c.saw != nil {
		return *c.saw
	}
	return job
}

// retroRefusal is Codex's refusal the retro's agent met before a text, of
// job's PR (the job its session was given last), in its run run of the
// retro's scratch registry.
type retroRefusal struct {
	job ClassifyJob
	run string
	err error
}

func (r *retroRefusal) Error() string { return r.err.Error() }
func (r *retroRefusal) Unwrap() error { return r.err }

// paneAgent is one interactive agent of a run (a retro, a curation),
// prompted turn by turn.
type paneAgent struct {
	d    paneDeps
	spec paneSpec
	dir  string // the run's directory: the scratch registry is in it, the agent works in its parent
	id   string // the run's id
	// cwd, when set, is where the agent works instead of dir's parent (the
	// skill editor: its worktree). env, when set, is its workspace's env
	// (the staging resolver's: the slot's, with no credentials).
	cwd string
	env map[string]string
	// title, when set, is the scratch row's title, which names the agent in
	// its pane label and title in place of "PR #1" (scratchOwner): the
	// staging resolver's deploy.
	title string
	// work reads the Codex sessions of the live work the agent's texts
	// carry, which its manager's gate reads beside the scratch registry's
	// before every Codex start and text (refusals): the retro's the PRs its
	// jobs named (paneClassifier.liveWork), the staging resolver's its PR.
	// nil for none: the curator, the critic and the editor read no PR's
	// content.
	work func(ctx context.Context) ([]agents.WorkSession, error)
	// proof, when set, is the file a hook of the agent's session writes when
	// it begins (the operator agent's): no text is sent before it is there,
	// since a session without it runs without the guard's hooks.
	proof string

	scratch string // the scratch registry's directory
	cfg     *config.Config
	role    config.Role
	st      *store.Store
	mgr     paneAgents
	obs     *Engine   // observes herdr for mgr
	hook    *hookSink // mgr in the daemon's hook router (nil: not registered)
	pr      store.PR  // the scratch registry's row the agent's session hangs on
	turns   int
	// restarted: the agent started again on a fallback model once
	// (afterTurn); a second model limit stops the job.
	restarted bool

	stopObserving context.CancelFunc
	observed      chan struct{}
}

// paneTurn is how a prompted turn ended.
type paneTurn struct {
	run store.Run
	err error // nil: the turn ended (the agent went idle)
	// down: the turn never reached the agent (the prompt was refused
	// before it was sent) or the agent went away (its session was lost).
	down bool
	// timedOut: the role's timeout passed before the turn ended (it was
	// interrupted and its run abandoned).
	timedOut bool
	// screen, set when the session showed herdr's blocked status for
	// paneBlockedWait (a dialog nobody answers; the turn was interrupted and
	// its run abandoned), is the pane as it stood before the escape, which
	// health classifies.
	screen string
}

// Classify prompts the agent with job's paths (prompts/retro.md) and waits
// for its turn to end; an answer that is missing or invalid gets one nudge,
// after which one that is only partly valid is taken (learn.SalvageOutput).
// A model limit starts the agent again on a fallback model with the first
// prompt (afterTurn). A usage limit, a logout, an overload or a model limit
// with no fallback left on the agent's screen (or a logout at preflight) is
// a Pause. An agent that cannot be set up or started, or that a turn could
// not reach, is ErrClassifierDown: no nudge, and the retro stops without
// blaming the PR. So is a text that met Codex's refusal (nothing typed),
// naming the job whose PR the session saw last (retroRefusal), which the
// retro flags. The result's Model is the model the answer came from.
func (c *paneClassifier) Classify(ctx context.Context, job ClassifyJob) (ClassifyResult, error) {
	c.mu.Lock()
	c.prs[job.PR.ID] = job // the gate reads its PR's live sessions from now on (liveWork)
	c.mu.Unlock()
	if err := c.setup(ctx); err != nil {
		return ClassifyResult{}, fmt.Errorf("%w: set up: %w", ErrClassifierDown, err)
	}
	if pause, err := c.ensureAgent(ctx); err != nil {
		switch {
		case pause != nil || ctx.Err() != nil:
			return ClassifyResult{Pause: pause}, err
		case errors.Is(err, agents.ErrCodexRefused): // nothing started: the refused content's PR is flagged
			return ClassifyResult{}, fmt.Errorf("%w: start: %w", ErrClassifierDown, &retroRefusal{job: c.refusedJob(err, job), err: err})
		}
		return ClassifyResult{}, fmt.Errorf("%w: start: %w", ErrClassifierDown, err)
	}
	first, err := c.prompt(job)
	if err != nil { // the prompt file, not the PR
		return ClassifyResult{}, fmt.Errorf("%w: %w", ErrClassifierDown, err)
	}
	_ = os.Remove(job.OutputPath)
	text := first
	for attempt := 0; ; attempt++ {
		t := c.turn(ctx, attempt, text)
		if errors.Is(t.err, agents.ErrCodexRefused) { // nothing typed: the refused content's PR is flagged (refusedJob)
			return ClassifyResult{}, fmt.Errorf("%w: %w", ErrClassifierDown, &retroRefusal{job: c.refusedJob(t.err, job), run: t.run.ID, err: t.err})
		}
		c.saw = &job
		missing, valid := answered(job)
		if valid {
			return ClassifyResult{Model: c.currentModel(ctx)}, nil
		}
		switch restarted, p, err := c.afterTurn(ctx, t, job.OutputPath); {
		case p != nil:
			return ClassifyResult{Pause: p}, fmt.Errorf("the retro's agent stopped: %s", p.Kind)
		case err != nil && ctx.Err() == nil:
			return ClassifyResult{}, fmt.Errorf("%w: %w", ErrClassifierDown, err)
		case restarted: // a fresh session: the first prompt, the nudge count kept
			text, attempt = first, attempt-1
			continue
		}
		what := "is not valid"
		if missing {
			what = "was not written"
		}
		switch {
		case ctx.Err() != nil:
			return ClassifyResult{}, ctx.Err()
		case t.down:
			return ClassifyResult{}, fmt.Errorf("%w: %w", ErrClassifierDown, t.err)
		case attempt > 0 && !missing && salvageable(job):
			return ClassifyResult{Model: c.currentModel(ctx)}, nil
		case attempt > 0:
			return ClassifyResult{}, errors.Join(fmt.Errorf("%s %s after a nudge", learn.OutputFile, what), t.err)
		}
		if t.err != nil {
			c.d.Logger.Warn("retro: the agent's turn did not end well; nudging", "run", c.run.ID, "err", t.err)
		}
		text = retroNudge(job, missing)
	}
}

// answered reads job's answer file: whether it is missing, and whether it
// is a valid answer for job's candidates and own threads.
func answered(job ClassifyJob) (missing, valid bool) {
	data, err := os.ReadFile(job.OutputPath)
	if err != nil {
		return true, false
	}
	_, _, err = learn.ParseOutput(data, job.Candidates, job.Rejected, job.Threads)
	return false, err == nil
}

// salvageable reports whether job's answer file, invalid as a whole, still
// has items to keep (learn.SalvageOutput).
func salvageable(job ClassifyJob) bool {
	data, err := os.ReadFile(job.OutputPath)
	if err != nil {
		return false
	}
	_, _, _, err = learn.SalvageOutput(data, job.Candidates, job.Rejected, job.Threads)
	return err == nil
}

// retroNudge is the one reminder after a turn without a valid answer: paths
// and the ids of the candidates and own threads only, never the
// classifier's text.
func retroNudge(job ClassifyJob, missing bool) string {
	what := "does not follow the answer format of the first prompt"
	if missing {
		what = "was not written"
	}
	ids := make([]string, 0, len(job.Candidates))
	for _, c := range job.Candidates {
		ids = append(ids, c.ID)
	}
	threads := ""
	if len(job.Threads) > 0 {
		tids := make([]string, 0, len(job.Threads))
		for _, t := range job.Threads {
			tids = append(tids, t.ID)
		}
		threads = fmt.Sprintf(" It also needs \"threads\": [...] with exactly one item per entry of its threads (%s), each with "+
			"\"id\" and \"outcome\" (fixed, declined, deferred, argued, question or unrelated), a \"verdict\" for declined and "+
			"argued, and \"lesson\", \"scope\" and \"match\" for a wrong, over_ranked or missing_context verdict.", strings.Join(tids, ", "))
	}
	return fmt.Sprintf("`%s` %s. Write it now: {\"items\": [...]} with exactly one item per candidate of `%s` (%s), "+
		"each with \"id\" and \"class\" (miss, not_issue, style or outside, or summary for a review summary with inline comments), "+
		"for a miss \"severity\", \"title\", \"lesson\", \"scope\", \"lines\" and \"match\" as the first prompt describes, "+
		"and for a not_issue \"because\" (wrong, question, or the <path>:<line> of the code that handles it).%s Write `%s.tmp`, move it to `%s`, then stop.",
		job.OutputPath, what, job.CandidatesPath, strings.Join(ids, ", "), threads, job.OutputPath, job.OutputPath)
}

// prompt renders the retro prompt for job.
func (c *paneClassifier) prompt(job ClassifyJob) (string, error) {
	p, err := c.cfg.ResolvePrompt(c.cfg.Learn.Prompt)
	if err != nil {
		return "", fmt.Errorf("the retro prompt cannot be read: %w", err)
	}
	return agents.RenderPrompt(p, retroData{URL: job.PR.URL, ReviewedSHAs: job.ReviewedSHAs, Candidates: job.CandidatesPath,
		Files: filepath.Join(job.Dir, learn.FilesDir), Output: job.OutputPath, Count: len(job.Candidates), Threads: len(job.Threads),
		Factory: job.Factory})
}

// setup makes, once, the scratch registry under the run directory with the
// row the agent's session hangs on and the per-model limits of the agent's
// kind the live registry holds (agents.CopyModelLimits: a launch skips a
// model rounds or an earlier job found limited; a copy that fails is
// logged), the agents manager over it with the agent's role ([learn],
// [notes]) as its only role, and the engine that observes herdr for it.
func (c *paneAgent) setup(ctx context.Context) error {
	if c.mgr != nil {
		return nil
	}
	c.scratch = filepath.Join(c.dir, learnScratch)
	layout := c.d.Layout // logs, locks and the gh config dirs stay the install's
	layout.Scratch = c.scratch
	if err := os.MkdirAll(c.scratch, 0o700); err != nil {
		return err
	}
	st, err := c.d.OpenScratch(layout.DB())
	if err != nil {
		return err
	}
	st.Clock = c.d.Now
	cfg := *c.d.Config
	c.role = c.spec.role(&cfg)
	cfg.Roles = []config.Role{c.role} // the agents manager knows the role by name
	node := "learn:" + c.spec.name
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: node, Owner: c.spec.owner, Name: c.spec.name,
		WatchOwner: c.spec.owner, Mode: store.RepoModePerPR})
	if err == nil {
		var up store.PRUpsert
		gh := store.GitHubPR{RepoID: repo.ID, NodeID: node + "#1", Number: learnNumber,
			URL: "file://" + c.dir, HeadSHA: c.id, GHState: store.GHOpen, InitialState: store.PRClaiming, Identity: LearnAgentTag}
		if c.title != "" {
			gh.Title = &c.title // scratchOwner: the agent's pane label and title
		}
		up, err = st.UpsertPRFromGitHub(ctx, gh)
		c.pr = up.PR
	}
	if err != nil {
		st.Close()
		_ = os.RemoveAll(c.scratch)
		return fmt.Errorf("seed the scratch registry: %w", err)
	}
	if c.d.Store != nil {
		if err := agents.CopyModelLimits(ctx, c.d.Store, st, c.role.AgentKind(), c.d.Now()); err != nil {
			c.d.Logger.Warn(c.spec.what+": the model limits the live registry holds were not all copied", "err", err)
		}
	}
	c.cfg, c.st = &cfg, st
	c.mgr = c.d.Agents(st, &cfg, layout, c.refusals(st))
	c.bindNames()
	c.hook = c.d.Hooks.add(c.spec.what, st, c.mgr) // hooks.go: its pane's hook events wake mgr
	c.obs = New(Deps{Config: &cfg, Layout: layout, Store: st, Logger: c.d.Logger, Now: c.d.Now, Sleep: c.d.Sleep,
		Herdr: c.d.Herdr, Agents: c.mgr})
	return nil
}

// refusals is the gate's reader of the agent's manager over scratch
// registry st (agents.Deps.Refusals): the scratch row's Codex sessions, and
// those of the live work the agent's texts carry (work), so a refusal in a
// live session of that work starts and types nothing on Codex. A read of
// the live work that fails is the reader's error, which the gate never
// takes as clear.
func (c *paneAgent) refusals(st *store.Store) agents.WorkReader {
	own := agents.RegistryReader(st)
	return func(ctx context.Context, prID int64) ([]agents.WorkSession, error) {
		ws, err := own(ctx, prID)
		if err != nil || c.work == nil {
			return ws, err
		}
		live, err := c.work(ctx)
		if err != nil {
			return nil, fmt.Errorf("the live work's Codex sessions: %w", err)
		}
		return append(ws, live...), nil
	}
}

// ensureAgent starts the agent unless its session is live: a preflight of
// its CLI (a logout is a Pause, as for a round), then observation, the end
// of an agent an earlier run left behind (clearLeftover), its workspace
// and the agent itself. The agent works in the directory that holds every
// run, one path across runs: the CLIs trust the directory they start in
// (EnsureTrust), and a new path per run would add an entry to their config
// every day.
func (c *paneAgent) ensureAgent(ctx context.Context) (*pipeline.Pause, error) {
	if s, err := c.st.LiveSessionByPRRole(ctx, c.pr.ID, c.role.Name); err == nil && s.State == store.SessionLive {
		return nil, nil
	}
	if err := c.mgr.PreflightRole(ctx, c.role); err != nil {
		if errors.Is(err, agents.ErrLoginRequired) {
			return &pipeline.Pause{Kind: string(agents.HealthLoginRequired), Tool: c.role.AgentKind(),
				Detail: execx.Redact(err.Error())}, err
		}
		return nil, err
	}
	c.observe(ctx)
	if err := c.clearLeftover(ctx); err != nil {
		return nil, err
	}
	cwd := cmp.Or(c.cwd, filepath.Dir(c.dir))
	ws, err := c.mgr.EnsureWorkspace(ctx, c.pr, cwd, c.env, c.spec.workspace, []config.Role{c.role})
	if err != nil {
		return nil, err
	}
	pane := ws.Panes[agents.Role(c.role.Name)]
	if pane == "" {
		return nil, fmt.Errorf("the %q workspace has no pane for the agent", c.spec.workspace)
	}
	if c.proof != "" { // an earlier session's
		if err := os.Remove(c.proof); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if err := c.mgr.StartAgent(ctx, c.pr, c.role, pane, ""); err != nil {
		return nil, err
	}
	return nil, c.awaitProof(ctx)
}

// awaitProof waits, up to paneProofWait, for the file the agent's session
// proves its hooks with (proof).
func (c *paneAgent) awaitProof(ctx context.Context) error {
	if c.proof == "" {
		return nil
	}
	for deadline := c.d.Now().Add(paneProofWait); ; {
		if _, err := os.Stat(c.proof); err == nil {
			return nil
		}
		if !c.d.Now().Before(deadline) {
			return fmt.Errorf("the %s's hooks did not run within %s, so it gets no text", c.spec.what, paneProofWait)
		}
		if err := c.d.Sleep(ctx, c.d.Poll); err != nil {
			return err
		}
	}
}

// bindNames points the job's snapshots, keys and closes at its manager's
// view (agents.Manager.Herdr) where the herdr it was given names no agents
// of its own: the terminal bridge off herdr, which names an agent only from
// a registry, here the job's scratch one. On herdr the view is the client
// itself, so nothing changes there.
func (c *paneAgent) bindNames() {
	_, named := c.d.Herdr.(interface {
		ForNames(n herdrshim.Names) *herdrshim.Shim
	})
	if _, routed := c.d.Herdr.(agents.NamedRouter); !named && !routed { // the router names its bridges' agents too
		return
	}
	v, ok := c.mgr.(interface{ Herdr() agents.Herdr })
	if !ok {
		return
	}
	h := v.Herdr()
	c.d.Herdr, c.d.Keys, c.d.CloseWorkspace = h, h.AgentSendKeys, h.WorkspaceClose
}

// clearLeftover ends an agent with the run's tagged name that is not in
// this run's registry (a crash, a workspace an earlier run could not
// close): StartAgent would adopt it, its old conversation and all, and
// leave this run's new workspace empty. Its workspace is closed when it is
// one of the spec's ("learn retro") holding nothing else; otherwise the
// agent is quit (ctrl+c twice) and the workspace left to whoever split it.
func (c *paneAgent) clearLeftover(ctx context.Context) error {
	if c.d.Herdr == nil {
		return nil
	}
	name := agents.TaggedAgentName(LearnAgentTag, c.spec.owner+"/"+c.spec.name, learnNumber, agents.Role(c.role.Name))
	for attempt := range 5 {
		snap, err := c.d.Herdr.Snapshot(ctx)
		if err != nil {
			return err
		}
		a, ok := snap.AgentByName(name)
		if !ok {
			return nil
		}
		if attempt == 0 {
			c.d.Logger.Warn(c.spec.what+": ending an agent an earlier run left behind", "agent", name, "workspace", a.WorkspaceID)
			err = paneEnds{Keys: c.d.Keys, CloseWorkspace: c.d.CloseWorkspace}.end(ctx, c.d.Sleep, snap, a, c.spec.workspace)
			if err != nil && !herdrGone(err) {
				return fmt.Errorf("end the leftover agent %s: %w", name, err)
			}
		}
		if err := c.d.Sleep(ctx, time.Second); err != nil {
			return err
		}
	}
	return fmt.Errorf("the agent %s an earlier run left behind is still running", name)
}

// ownWorkspace reports whether workspace ws is a pane agent's own: labelled
// label and holding no pane but pane.
func ownWorkspace(snap herdr.Snapshot, ws, pane, label string) bool {
	if ws == "" || !slices.ContainsFunc(snap.Workspaces, func(w herdr.Workspace) bool { return w.ID == ws && w.Label == label }) {
		return false
	}
	return !slices.ContainsFunc(snap.Panes, func(p herdr.Pane) bool { return p.WorkspaceID == ws && p.ID != pane })
}

// herdrGone reports whether herdr says the target no longer exists.
func herdrGone(err error) bool {
	return herdr.IsCode(err, herdr.CodeWorkspaceNotFound) || herdr.IsCode(err, herdr.CodePaneNotFound) ||
		herdr.IsCode(err, herdr.CodeAgentNotFound)
}

// observe starts observing herdr for the agent until Close (or ctx ends):
// nothing else tells its turns that they ended.
func (c *paneAgent) observe(ctx context.Context) {
	if c.observed != nil {
		return
	}
	octx, stop := context.WithCancel(ctx)
	c.stopObserving, c.observed = stop, make(chan struct{})
	go func() {
		defer close(c.observed)
		c.obs.safely(octx, "pane observer", "", func() { c.obs.observeEvery(octx, c.d.ObserveEvery) }, nil)
	}()
}

// turn sends text as a new run and waits until the run ends, fails, loses
// its session, ctx ends or [learn] timeout passes (the turn is then
// interrupted). A run Submit left pending is abandoned; one it submitted is
// observed, never sent again.
func (c *paneAgent) turn(ctx context.Context, attempt int, text string) paneTurn {
	kind := store.RunInitial
	if attempt > 0 {
		kind = store.RunNudge
	}
	c.turns++
	run, err := c.mgr.NewRun(ctx, c.pr, agents.Role(c.role.Name), kind, c.turns)
	if err != nil {
		return paneTurn{err: err, down: true}
	}
	if err := c.mgr.Submit(ctx, run, text); err != nil {
		cur, rerr := c.st.RunByID(context.WithoutCancel(ctx), run.ID)
		switch {
		case rerr != nil:
			return paneTurn{run: run, err: errors.Join(err, rerr), down: true}
		case cur.State == store.RunPending:
			c.finish(ctx, cur.ID, err)
			return paneTurn{run: cur, err: err, down: true}
		case cur.State == store.RunFailed || cur.State == store.RunAbandoned:
			return paneTurn{run: cur, err: err, down: true}
		}
		c.d.Logger.Warn(c.spec.what+": the prompt was not acknowledged as working; waiting for the turn", "run", run.ID, "err", err)
	}
	return c.wait(ctx, run.ID)
}

// wait polls run id until it ends (the observation saw the agent idle
// twice), fails, loses its session, ctx ends or the role's timeout passes.
// A session that shows herdr's blocked status for paneBlockedWait (a dialog
// that magnum does not answer, which would hold the turn until the
// timeout) ends the turn too: the screen is read, escape sent and the run
// abandoned.
func (c *paneAgent) wait(ctx context.Context, id string) paneTurn {
	deadline := c.d.Now().Add(c.role.Timeout.Duration)
	for {
		run, err := c.st.RunByID(ctx, id)
		if err != nil {
			return paneTurn{run: run, err: err}
		}
		switch run.State {
		case store.RunEnded, store.RunVerified:
			return paneTurn{run: run}
		case store.RunFailed, store.RunAbandoned:
			return paneTurn{run: run, err: fmt.Errorf("run %s is %s: %s", run.ID, run.State, store.Deref(run.Error))}
		}
		if run.SessionID != nil {
			if s, err := c.st.SessionByID(ctx, *run.SessionID); err == nil {
				if s.State != store.SessionLive && s.State != store.SessionStarting {
					return paneTurn{run: run, err: fmt.Errorf("the agent's session is %s", s.State), down: true}
				}
				if blockedSince(s, c.d.Now()) >= paneBlockedWait {
					screen, _ := c.mgr.ReadRecent(context.WithoutCancel(ctx), s, agents.HealthLines)
					c.interrupt(ctx, run)
					err := fmt.Errorf("the agent waited on a dialog for %s", paneBlockedWait)
					c.finish(ctx, run.ID, err)
					return paneTurn{run: run, err: err, screen: screen}
				}
			}
		}
		if !c.d.Now().Before(deadline) {
			c.interrupt(ctx, run)
			err := fmt.Errorf("no answer within %s", c.role.Timeout.Duration)
			c.finish(ctx, run.ID, err)
			return paneTurn{run: run, err: err, timedOut: true}
		}
		if err := c.d.Sleep(ctx, c.d.Poll); err != nil {
			return paneTurn{run: run, err: err}
		}
	}
}

// interrupt stops the agent's turn (esc), so it neither writes late nor
// keeps the workspace busy. It reports whether the esc was sent.
func (c *paneAgent) interrupt(ctx context.Context, run store.Run) bool {
	if run.SessionID == nil {
		return false
	}
	s, err := c.st.SessionByID(context.WithoutCancel(ctx), *run.SessionID)
	if err != nil {
		return false
	}
	return c.interruptSession(ctx, s, run.ID)
}

// escTimeout bounds the esc: a pane server that does not answer must not keep
// the workspace from its close.
const escTimeout = 10 * time.Second

// interruptSession sends session s's agent the esc, for run (the log's: ""
// for none). It reports whether the esc was sent.
func (c *paneAgent) interruptSession(ctx context.Context, s store.Session, run string) bool {
	if c.d.Keys == nil {
		return false
	}
	target := store.Deref(s.AgentName)
	if target == "" {
		target = store.Deref(s.HerdrPaneID)
	}
	if target == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), escTimeout)
	defer cancel()
	if err := c.d.Keys(ctx, target, "esc"); err != nil {
		c.d.Logger.Warn(c.spec.what+": interrupt the agent", "run", run, "err", err)
		return false
	}
	return true
}

// finish abandons a run that will not be waited for any more.
func (c *paneAgent) finish(ctx context.Context, id string, why error) {
	err := c.st.TransitionRun(context.WithoutCancel(ctx), id,
		[]string{store.RunPending, store.RunSubmitted, store.RunWorking, store.RunEnded}, store.RunAbandoned,
		func(u *store.RunUpdate) {
			u.Set("error", execx.Redact(why.Error()))
			u.Set("ended_at", c.d.Now())
		})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		c.d.Logger.Warn(c.spec.what+": abandon a run", "run", id, "err", err)
	}
}

// blockedSince is how long session s has shown herdr's blocked status, as
// the observation recorded it (0 when it does not).
func blockedSince(s store.Session, now time.Time) time.Duration {
	if herdr.Status(store.Deref(s.AgentStatus)) != herdr.StatusBlocked || s.AgentStatusAt == nil {
		return 0
	}
	return now.Sub(*s.AgentStatusAt)
}

// health classifies the agent's screen after a turn without a valid answer,
// with its kind's health patterns, after the prompt (which names the answer
// file): the screen a blocked turn left (paneTurn.screen), else the pane as
// it is now. HealthOK when there is nothing to read.
func (c *paneAgent) health(ctx context.Context, t paneTurn, anchor string) agents.Health {
	none := agents.Health{Kind: agents.HealthOK}
	if t.run.SessionID == nil {
		return none
	}
	text := t.screen
	if text == "" {
		s, err := c.st.SessionByID(context.WithoutCancel(ctx), *t.run.SessionID)
		if err != nil {
			return none
		}
		if text, err = c.mgr.ReadRecent(context.WithoutCancel(ctx), s, agents.HealthLines); err != nil {
			return none
		}
	}
	if i := strings.LastIndex(text, anchor); i >= 0 {
		text = text[i+len(anchor):]
	}
	h := agents.ClassifyAt(text, c.d.Now())
	if k, ok := c.cfg.KindSpec(c.role.AgentKind()); ok {
		if rx, err := k.HealthPatterns.Compile(); err == nil {
			h = agents.ClassifyWith(rx, text, c.d.Now())
		}
	}
	return h
}

// afterTurn is what every pane job's driver (paneClassifier, paneCurator,
// paneEditor, and any later one) calls after a turn that left no valid
// answer, before it nudges, with that turn and the anchor of its prompt
// (the answer file the prompt names). It reads the agent's screen (health):
//
//   - A usage limit, a logout or an overload is pause, of that kind: the
//     driver stops the job with it, and its caller pauses the kind for the
//     first two only, as rounds do.
//   - The model's own limit is recorded in the live registry and the
//     scratch one (recordLimit). When the job has not started again yet and
//     a fresh launch would start on a fallback model that is not limited
//     (agents.LaunchModel over the scratch registry: the role's
//     fallback_models, else its kind's), the agent is released (release: its
//     open run interrupted and abandoned, then parked, else quit and its
//     workspace closed) and started again (ensureAgent: a new session on the
//     fallback, which StartAgent picks; never a resume of the parked
//     conversation), and restarted is true: the driver sends its first
//     prompt again (the job's inputs are files) and keeps its nudge count.
//     A second model limit in the job, or no fallback to start on, is pause
//     of kind model_limit, which stops the job without pausing the kind
//     (only usage_limit and login_required pause it).
//   - err is a release or a start again that failed (with pause too for a
//     logout at the preflight): the driver stops the job as when its agent
//     is down.
//   - Anything else returns nothing: the driver nudges or gives up.
//
// currentModel then names the model a later answer comes from.
func (c *paneAgent) afterTurn(ctx context.Context, t paneTurn, anchor string) (restarted bool, pause *pipeline.Pause, err error) {
	h := c.health(ctx, t, anchor)
	switch h.Kind {
	case agents.HealthUsageLimit, agents.HealthLoginRequired, agents.HealthOverloaded:
		p := &pipeline.Pause{Kind: string(h.Kind), Tool: c.role.AgentKind(), Detail: h.Detail}
		if h.ResetAt != nil {
			p.Until = *h.ResetAt
		}
		return false, p, nil
	case agents.HealthModelLimit:
		return c.restartOnFallback(ctx, t, h)
	}
	return false, nil, nil
}

// restartOnFallback is afterTurn for a model limit h on the turn t's
// session.
func (c *paneAgent) restartOnFallback(ctx context.Context, t paneTurn, h agents.Health) (bool, *pipeline.Pause, error) {
	model, until := c.recordLimit(ctx, t, h)
	stop := func(why string) *pipeline.Pause {
		return &pipeline.Pause{Kind: string(agents.HealthModelLimit), Tool: c.role.AgentKind(), Until: until,
			Detail: execx.Redact(why + ": " + h.Detail)}
	}
	if c.restarted {
		return false, stop(model + " is limited too, after the job started again on it"), nil
	}
	next, fallback, _ := agents.LaunchModel(ctx, c.st, c.cfg, c.role, c.d.Now())
	if !fallback {
		return false, stop(model + " is limited and no fallback model is free"), nil
	}
	if err := ctx.Err(); err != nil {
		return false, nil, err
	}
	c.restarted = true
	c.d.Logger.Warn(c.spec.what+": the agent's model is limited; it starts again on a fallback", "run", c.id, "model", model,
		"until", until, "fallback", next)
	if err := c.release(ctx); err != nil {
		return false, nil, fmt.Errorf("release the agent on the limited %s: %w", model, err)
	}
	if pause, err := c.ensureAgent(ctx); err != nil {
		return false, pause, fmt.Errorf("start the agent again on %s: %w", next, err)
	}
	return true, nil, nil
}

// recordLimit records the model limit h of turn t's session, the model h
// names, else the one the session runs (sessionModel): in the live registry
// first (agents.RecordModelLimit: rounds and later jobs read it, and a limit
// hit again within a day lasts longer), with a kind.model_limited event
// there, and a session on the CLI's default model teaches the live registry
// which model that is, as agents.Manager.NoteModelLimit does; then in the
// scratch registry with the live end (the scratch manager's NoteModelLimit),
// so the next launch here skips the model. It returns the model and when
// its limit ends. Failures are logged: the job goes on with what was
// recorded.
func (c *paneAgent) recordLimit(ctx context.Context, t paneTurn, h agents.Health) (string, time.Time) {
	ctx = context.WithoutCancel(ctx)
	now, kind := c.d.Now(), c.role.AgentKind()
	var s *store.Session
	if t.run.SessionID != nil {
		if x, err := c.st.SessionByID(ctx, *t.run.SessionID); err == nil {
			s = &x
		}
	}
	running, switched := c.sessionModel(ctx, s)
	model := cmp.Or(strings.ToLower(strings.TrimSpace(cmp.Or(h.Model, running))), agents.UnknownModel)
	cooldown := c.cfg.Daemon.ModelLimitCooldown.Duration
	until := now.Add(cmp.Or(max(cooldown, 0), agents.DefaultModelLimitCooldown))
	if h.ResetAt != nil && h.ResetAt.After(now) {
		until = *h.ResetAt
	}
	if live := c.d.Store; live != nil {
		if u, err := agents.RecordModelLimit(ctx, live, kind, model, h.ResetAt, cooldown, now); err != nil {
			c.d.Logger.Warn(c.spec.what+": the model limit was not recorded in the live registry", "model", model, "err", err)
		} else {
			until = u
			if h.Model != "" && c.cfg.RoleModel(c.role) == "" && !switched {
				if err := live.SetKV(ctx, agents.KVKindCLIModel(kind), model); err != nil {
					c.d.Logger.Warn(c.spec.what+": the CLI's default model was not recorded", "err", err)
				}
			}
			c.liveEvent(ctx, "tool:"+kind, agents.EventModelLimited,
				fmt.Sprintf("%s: %s limited until %s (the %s's agent): %s", kind, model, until.Local().Format("15:04"), c.spec.what, h.Detail),
				map[string]any{"kind": kind, "model": model, "until": store.FormatTime(until), "job": c.spec.what})
		}
	}
	if s != nil {
		h.ResetAt = &until
		if _, err := c.mgr.NoteModelLimit(ctx, *s, h); err != nil {
			c.d.Logger.Warn(c.spec.what+": the model limit was not recorded in the scratch registry", "model", model, "err", err)
		}
	}
	return model, until
}

// liveEvent appends a warn event to the live registry (best effort: a
// failure is logged).
func (c *paneAgent) liveEvent(ctx context.Context, subject, kind, msg string, data map[string]any) {
	raw, _ := json.Marshal(data)
	if _, err := c.d.Store.AppendEvent(ctx, store.Event{Level: "warn", Subject: &subject, Kind: kind, Message: execx.Redact(msg),
		Data: raw}); err != nil {
		c.d.Logger.Warn(c.spec.what+": event "+kind, "err", err)
	}
}

// sessionModel is the model session s of the agent runs (s nil: the one a
// new session runs), read from the scratch registry: the model StartAgent
// started it on or SwitchModel switched it to (agents.KVSessionModel;
// switched true), else the role's configured model (Config.RoleModel), else
// the CLI's default as a limit message named it (agents.KVKindCLIModel); ""
// when unknown.
func (c *paneAgent) sessionModel(ctx context.Context, s *store.Session) (model string, switched bool) {
	if s != nil {
		if v, ok, _ := c.st.GetKV(ctx, agents.KVSessionModel(s.ID)); ok && v != "" {
			return v, true
		}
	}
	if m := c.cfg.RoleModel(c.role); m != "" {
		return m, false
	}
	v, _, _ := c.st.GetKV(ctx, agents.KVKindCLIModel(c.role.AgentKind()))
	return v, false
}

// currentModel is the model the agent's current session runs (sessionModel
// of the role's live session in the scratch registry): the model a driver's
// answer came from, which its result carries as Model. "" before the agent
// is set up or when the model is unknown.
func (c *paneAgent) currentModel(ctx context.Context) string {
	if c.st == nil {
		return ""
	}
	ctx = context.WithoutCancel(ctx)
	s, err := c.st.LiveSessionByPRRole(ctx, c.pr.ID, c.role.Name)
	if err != nil {
		m, _ := c.sessionModel(ctx, nil)
		return m
	}
	m, _ := c.sessionModel(ctx, &s)
	return m
}

// detach stops observing and taking hook events and closes the scratch
// registry, and leaves the agent as it is, at work or not, with the
// registry's file that records it: a daemon that stops lets go of the
// staging resolver's agent so, and its next start finds it again (setup
// reopens the registry).
func (c *paneAgent) detach() {
	if c.stopObserving != nil {
		c.stopObserving()
		<-c.observed
		c.stopObserving, c.observed = nil, nil
	}
	c.d.Hooks.remove(c.hook)
	c.hook = nil
	if c.st != nil {
		_ = c.st.Close()
	}
	c.mgr, c.st, c.obs = nil, nil, nil
}

// Close stops observing and taking hook events and closes the agent: a turn still in flight (a
// shutdown mid-turn, a Cancel) is interrupted and abandoned, and herdr is
// watched until it shows the agent idle (release), then the agent is parked
// with its workspace (agents.Manager.Park); when Park refuses a busy agent,
// the agent, which is ours by its tagged name, is quit and its workspace
// closed; when Quit refuses too, a spec with closeBusy (the staging
// resolver's) closes the agent's own workspace with it (closeOwn). Only then
// is the scratch registry removed; if the agent stays, the registry stays
// too, where its session is recorded, and the error says why first, then
// where. The run directory keeps the inputs and the answers either way.
func (c *paneAgent) Close(ctx context.Context) error {
	if c.stopObserving != nil {
		c.stopObserving()
		<-c.observed
	}
	c.d.Hooks.remove(c.hook) // before the registry closes: no hook event wakes mgr after
	c.hook = nil
	if c.mgr == nil {
		return nil
	}
	if err := c.release(ctx); err != nil {
		_ = c.st.Close()
		c.d.Logger.Warn(c.spec.what+": the agent was not closed; its scratch registry stays", "registry", c.scratch,
			"workspace", c.spec.workspace, "err", err)
		// Why first: a caller that clips the words (the resolver's Why) keeps it.
		return fmt.Errorf("%w; the %q workspace may still run the agent, and its registry stays at %s", err, c.spec.workspace, c.scratch)
	}
	var errs []error
	if err := c.st.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := os.RemoveAll(c.scratch); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// release ends the agent's runs, each after an esc, then parks it as a
// stop parks an agent it interrupted (agents.ParkStopped: the wait for
// herdr to show it idle, waitAgentsQuietFor up to paneQuietWait, and Park's
// tries; with no turn in flight, one esc when Park finds the agent busy all
// the same: its answer was read while it still ran background tasks, as
// the curation of 2026-12-12 ended "ready" with eight of them, or a
// timed-out or blocked turn's run was abandoned with its esc a moment ago),
// else quits it and closes its workspace: Park, and a Claude's Quit, refuse
// an agent herdr shows working. What still stays after the Quit is the
// sweep's (pane_leftovers.go).
func (c *paneAgent) release(ctx context.Context) error {
	runs, err := c.st.RunsByPR(ctx, c.pr.ID)
	if err != nil {
		return err
	}
	interrupted := false
	for _, r := range runs {
		switch r.State {
		case store.RunPending, store.RunSubmitted, store.RunWorking:
			interrupted = c.interrupt(ctx, r) || interrupted
			c.finish(ctx, r.ID, errors.New("the "+c.spec.what+" ended"))
		}
	}
	perr := agents.ParkStopped(ctx, paneStop{c}, interrupted)
	if perr == nil {
		return nil
	}
	s, err := c.st.LiveSessionByPRRole(ctx, c.pr.ID, c.role.Name)
	if errors.Is(err, store.ErrNotFound) {
		return perr // nothing live to quit: Park's reason stands
	}
	if err != nil {
		return errors.Join(perr, err)
	}
	if qerr := c.mgr.Quit(ctx, s); qerr != nil {
		if !c.spec.closeBusy {
			return errors.Join(perr, qerr)
		}
		if cerr := c.closeOwn(ctx, s); cerr != nil {
			return errors.Join(perr, qerr, cerr)
		}
		c.d.Logger.Warn(c.spec.what+": the agent neither parked nor quit; it was ended with its own workspace",
			"workspace", store.Deref(s.HerdrWorkspaceID), "err", errors.Join(perr, qerr))
		return nil
	}
	ws := store.Deref(s.HerdrWorkspaceID)
	if ws == "" || c.d.CloseWorkspace == nil {
		return nil
	}
	if snap, err := c.d.Herdr.Snapshot(ctx); err != nil || !ownWorkspace(snap, ws, store.Deref(s.HerdrPaneID), c.spec.workspace) {
		return nil // the agent is gone; a workspace someone split stays theirs
	}
	if err := c.d.CloseWorkspace(ctx, ws); err != nil && !herdrGone(err) {
		return err
	}
	return nil
}

// closeOwn ends session s's agent, which neither Park nor Quit ended, by
// closing its workspace when that is its own (ownWorkspace: labelled the
// spec's workspace, holding the agent's pane alone), and closes the session;
// otherwise it says why the agent stays. Only a spec with closeBusy calls it.
func (c *paneAgent) closeOwn(ctx context.Context, s store.Session) error {
	ws := store.Deref(s.HerdrWorkspaceID)
	if ws == "" || c.d.Herdr == nil || c.d.CloseWorkspace == nil {
		return errors.New("no workspace of the agent's is known to close")
	}
	snap, err := c.d.Herdr.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("its workspace %s stays open: %w", ws, err)
	}
	switch {
	case !slices.ContainsFunc(snap.Workspaces, func(w herdr.Workspace) bool { return w.ID == ws && w.Label == c.spec.workspace }):
		return fmt.Errorf("herdr shows no %q workspace %s to close", c.spec.workspace, ws)
	case !ownWorkspace(snap, ws, store.Deref(s.HerdrPaneID), c.spec.workspace):
		return fmt.Errorf("its workspace %s holds a pane beside the agent's, so it stays open", ws)
	}
	if err := c.d.CloseWorkspace(ctx, ws); err != nil && !herdrGone(err) {
		return fmt.Errorf("close its workspace %s: %w", ws, err)
	}
	if err := c.st.TransitionSession(ctx, s.ID, []string{store.SessionLive, store.SessionStarting}, store.SessionClosed, nil); err != nil &&
		!errors.Is(err, store.ErrConflict) {
		c.d.Logger.Warn(c.spec.what+": close the session of the agent its workspace ended with", "session", s.ID, "err", err)
	}
	return nil
}

// paneStop is pane agent c as release's park drives it
// (agents.ParkStopped): its role's live session interrupted, the wait for
// herdr to show it idle, its Park, never hard (the hard park refuses a
// working agent too), and the daemon's sleep.
type paneStop struct{ c *paneAgent }

func (p paneStop) Interrupt(ctx context.Context) bool {
	s, err := p.c.st.LiveSessionByPRRole(ctx, p.c.pr.ID, p.c.role.Name)
	return err == nil && p.c.interruptSession(ctx, s, "")
}

func (p paneStop) WaitQuiet(ctx context.Context) {
	c := p.c
	if c.d.Herdr != nil && !c.obs.waitAgentsQuietFor(ctx, c.pr.ID, paneQuietWait) {
		c.d.Logger.Warn(c.spec.what+": the agent still works after its interrupt", "run", c.id, "waited", paneQuietWait)
	}
}

func (p paneStop) Park(ctx context.Context) error { return p.c.mgr.Park(ctx, p.c.pr) }

func (p paneStop) Sleep(ctx context.Context, d time.Duration) error { return p.c.d.Sleep(ctx, d) }

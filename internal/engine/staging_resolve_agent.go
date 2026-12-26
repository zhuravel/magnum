package engine

// A staging resolver job's agent (staging_resolve.go): the fix role's kind,
// model, effort and launch (resolveRole), in a magnum pane of its own (the
// herdr workspace "staging merge", one job at a time; the pane's label and
// the agent's title name the deploy, "learn talkable#12204 void claude-fix",
// while its herdr name is the one every job shares, so a job's start ends an
// agent an earlier job left) that works in the
// job's slot, driven as the skill editor's is (retro_pane.go's paneAgent:
// a scratch registry in the job's directory, an observer of its own). The
// pane's env (resolvePaneEnv) carries no GitHub token and no gh login, and
// leaves git no way to push or fetch as the operator: no git config but
// the checkout's, no credential helper (the checkout's included), no
// askpass, git's ssh transport /usr/bin/false and every GitHub push URL a
// path that does not exist; it marks the pane, so magnum's commands that
// act for the operator refuse to run there. It needs no credential, since
// it never pushes. The env cannot undo what the pane's shell exports from
// its rc files nor what the operator's files hold (the agent runs as the
// operator, with their HOME): "never push" rests on the prompt and these
// blocks. Its
// prompt (prompts/staging-resolve.md) names the conflicted paths, the
// db-lock line its specs run through, the lines that load the merge's schema
// into the slot's databases before them (the repository's prepare commands,
// else its pool's reset_db, in a pool slot whose pool reloads on a schema
// change: resolveLoads; none, it loads nothing and gives up on specs the
// slot's schema fails, as before), the result
// file and, on a second try, why the first one failed; it carries shas and
// paths, never PR text.
// The result file is data, read strictly (readResolveResult): whether the
// agent resolved the conflicts or gave up, why, the specs it ran and how
// they ended. A missing or invalid one gets one nudge.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// StagingResolvePrompt is the staging resolver's prompt file.
const StagingResolvePrompt = "staging-resolve.md"

// stagingWorkspace labels the herdr workspace of the resolver's agent.
const stagingWorkspace = "staging merge"

// resolveResultName is the result file's name in the job's directory.
const resolveResultName = "result.json"

// maxResolveResult bounds the result file.
const maxResolveResult = 16 << 10

// The outcomes a result file names.
const (
	resolveOutcomeResolved = "resolved"
	resolveOutcomeGaveUp   = "gave_up"
)

// The specs' results a result file names.
const (
	resolveSpecsPassed = "passed"
	resolveSpecsFailed = "failed"
	resolveSpecsNotRun = "not_run"
)

// stagingAgent is a job's agent (paneStagingAgent).
type stagingAgent interface {
	// Prompt starts the agent unless it runs and sends it text as a new
	// turn; it answers where the agent runs and the turn's run.
	Prompt(ctx context.Context, text string) (stagingAgentAt, error)
	// Wait waits for the turn run to end, at most until until (timedOut:
	// it was interrupted then).
	Wait(ctx context.Context, run string, until time.Time) (timedOut bool, err error)
	// Resume finds the agent an earlier daemon left at work (a restart):
	// true when it still runs, and Wait goes on with its run.
	Resume(ctx context.Context) (bool, error)
	// Close stops the agent and closes its workspace.
	Close(ctx context.Context) error
	// Detach lets go of the agent without stopping it (the daemon stops:
	// the next start finds it again).
	Detach()
}

// stagingAgentAt is where a job's agent runs: its herdr name and pane, and
// the run of its turn.
type stagingAgentAt struct{ Name, Pane, Run string }

// stagingAgentJob is what a job's agent is made from: the job's id and
// directory, the slot it works in, its role, its pane's env and the deploy
// it works for (Title, resolveJob.agentOwner: "talkable#12204 void"), which
// names its pane and its title in herdr. Work reads the Codex sessions of
// the PR it resolves, in the live registry and the factory's agents store,
// which its manager's gate reads before every Codex start and text
// (paneAgent.work).
type stagingAgentJob struct {
	ID, Dir, Cwd string
	Role         config.Role
	Env          map[string]string
	Title        string
	Work         func(ctx context.Context) ([]agents.WorkSession, error)
}

// resolveResultFile is what the agent writes: resolved or gave up, why,
// the specs it ran and their result.
type resolveResultFile struct {
	Outcome     string   `json:"outcome"`
	Why         string   `json:"why"`
	Specs       []string `json:"specs"`
	SpecsResult string   `json:"specs_result"`
}

// specsWords names the specs that passed, for a done job's Why.
func (r resolveResultFile) specsWords() string {
	return "specs passed: " + listedPaths(r.Specs)
}

// readResolveResult reads the result file at path strictly: one JSON
// object of at most maxResolveResult bytes with exactly its fields, an
// outcome and a specs result it knows, one-line words, a resolution that
// ran specs and saw them pass, and a give-up that says why. Its words are
// the agent's: they reach a Why one line long and cut.
func readResolveResult(path string) (resolveResultFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return resolveResultFile{}, fmt.Errorf("the result file %s was not written", path)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxResolveResult+1))
	if err != nil {
		return resolveResultFile{}, err
	}
	if len(b) > maxResolveResult {
		return resolveResultFile{}, fmt.Errorf("the result file is over %d bytes", maxResolveResult)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var r resolveResultFile
	if err := dec.Decode(&r); err != nil {
		return resolveResultFile{}, fmt.Errorf("the result file is no result: %s", oneLine(err.Error(), 120))
	}
	if dec.More() {
		return resolveResultFile{}, errors.New("the result file holds more than one object")
	}
	lines := append([]string{r.Outcome, r.Why, r.SpecsResult}, r.Specs...)
	for _, s := range lines {
		if strings.ContainsAny(s, "\n\r") || len(s) > 300 {
			return resolveResultFile{}, errors.New("the result file's words must be one line each, at most 300 bytes")
		}
	}
	switch {
	case len(r.Specs) > 50:
		return resolveResultFile{}, errors.New("the result file names more than 50 specs")
	case r.Outcome != resolveOutcomeResolved && r.Outcome != resolveOutcomeGaveUp:
		return resolveResultFile{}, fmt.Errorf("the result file's outcome %q is not %s or %s", oneLine(r.Outcome, 40), resolveOutcomeResolved, resolveOutcomeGaveUp)
	case r.SpecsResult != resolveSpecsPassed && r.SpecsResult != resolveSpecsFailed && r.SpecsResult != resolveSpecsNotRun:
		return resolveResultFile{}, fmt.Errorf("the result file's specs_result %q is not %s, %s or %s", oneLine(r.SpecsResult, 40),
			resolveSpecsPassed, resolveSpecsFailed, resolveSpecsNotRun)
	case r.Outcome == resolveOutcomeResolved && (len(r.Specs) == 0 || r.SpecsResult != resolveSpecsPassed):
		return resolveResultFile{}, errors.New("a resolution needs the specs it ran, passed: nothing unverified goes to a staging")
	case r.Outcome == resolveOutcomeGaveUp && strings.TrimSpace(r.Why) == "":
		return resolveResultFile{}, errors.New("a give-up needs its why")
	}
	r.Why = oneLine(r.Why, 200)
	return r, nil
}

// resolveData feeds the resolver's prompt (prompts/staging-resolve.md):
// shas, paths and magnum's own words, never PR text.
type resolveData struct {
	Ref           string   // owner/name#N
	Target        string   // the staging branch
	TargetTip     string   // its tip, checked out (detached)
	Head          string   // the PR's head, merged into it
	Checkout      string   // the slot
	Conflicts     []string // the conflicted paths
	DBLockCommand string   // the line every command that touches the databases runs through
	// SchemaLoad are the lines that load the merge's schema into the
	// checkout's databases, in order (resolveLoadLines); none when
	// resolveLoads offers no load command for the slot, and the agent loads
	// none.
	SchemaLoad []string
	ResultFile string // where the agent writes its result
	Try        int    // 1 or 2
	LastWhy    string // on try 2: why try 1 failed
}

// resolvePrompt renders the job's prompt in slot, the job's: with the load
// lines of the repository's load commands when the job offers them
// (SchemaLoad).
func (e *Engine) resolvePrompt(job resolveJob, slot store.Slot, result, lastWhy string) (string, error) {
	p, err := e.cfg.ResolvePrompt(StagingResolvePrompt)
	if err != nil {
		return "", fmt.Errorf("the staging resolver's prompt cannot be read: %w", err)
	}
	lock := agents.DBLockLine(e.d.Layout.Binary(), slot.Path, "staging-resolve")
	var loads []string
	if job.SchemaLoad {
		loads = e.resolveLoadLines(lock, job.Repo, slot)
	}
	return agents.RenderPrompt(p, resolveData{Ref: job.label(), Target: job.Target, TargetTip: job.TargetTip, Head: job.Head,
		Checkout: slot.Path, Conflicts: job.Conflicts, DBLockCommand: lock, SchemaLoad: loads, ResultFile: result, Try: job.Try, LastWhy: lastWhy})
}

// resolveLoads are the commands that load the merge's schema into slot, a
// job's slot of repo, offered only in a pool slot whose pool's rounds
// reload a slot's databases on a schema change (slots.LazySchema): the job
// forgets the slot's schema first (forgetSchema), so the slot's next round,
// a fix job (fixSchema) and the next claim of the slot once it is free
// reload them from their own checkout with the pool's reset_db, whatever
// the commands left there. First the repository's readiness prepare
// commands (config.ReadinessFor: its [[repo]] block's, else its
// [[pool]]'s), which every round runs in its slot before the reviewers so
// that its checks work. Else, for a repository with none, its pool's
// reset_db, all of it (reset: true): it loads and seeds the development
// database too, which is safe for the same reason. A pool that reloads at
// its release only, or a per-PR worktree, would leave the PR's next rounds
// on the staging branch's schema (a prepare that migrates rather than
// reloads keeps the staging branch's migrations there): none, and the
// agent loads nothing (noLoadWhy).
func (e *Engine) resolveLoads(repo string, slot store.Slot) (commands []string, reset bool) {
	pool := e.cfg.PoolFor(repo)
	if slot.Kind != store.SlotKindPool || pool == nil || !slots.LazySchema(*pool) {
		return nil, false
	}
	if prepare := e.cfg.ReadinessFor(repo).Prepare; len(prepare) > 0 {
		return prepare, false
	}
	return pool.ResetDB, true
}

// resolveEmpties reports whether a job in slot, a slot of repo, empties the
// slot's databases before its agent starts (emptyDatabases): its load is
// the pool's reset_db (resolveLoads), which loads them from nothing as the
// release and a round's reload after MySQL's 3730 do, and the pool lists
// them (Databases), so the emptying names the slot's own. The repository's
// prepare commands may expect a schema there already: a job that offers
// them empties nothing.
func (e *Engine) resolveEmpties(repo string, slot store.Slot) bool {
	commands, reset := e.resolveLoads(repo, slot)
	pool := e.cfg.PoolFor(repo)
	return len(commands) > 0 && reset && pool != nil && len(pool.Databases) > 0
}

// noLoadWhy says why resolveLoads gives a job in slot, a slot of repo, no
// command, for the Why of a job whose agent gave up on red specs: the slot
// that no round reloads, else the keys that would give it one.
func (e *Engine) noLoadWhy(repo string, slot store.Slot) string {
	pool := e.cfg.PoolFor(repo)
	prepare := len(e.cfg.ReadinessFor(repo).Prepare) > 0
	switch {
	case slot.Kind == store.SlotKindPerPR:
		return "slot " + slot.Name + " is a per-PR worktree: no round reloads its databases on a schema change"
	case slot.Kind != store.SlotKindPool:
		return "slot " + slot.Name + " is no pool slot: no round reloads its databases on a schema change"
	case prepare:
		return repo + " configures prepare, but its pool does not reload a slot's databases on a schema change"
	case pool != nil && len(pool.ResetDB) > 0:
		return repo + " configures no prepare, and its pool's reset_db runs at release only"
	}
	return repo + " configures neither prepare nor reset_db"
}

// resolveMise is the mise executable a reset_db load line runs: the
// pane's, on its PATH, as the daemon's own is (app.Options.Mise unset).
const resolveMise = "mise"

// resolveLoadLines are the lines the agent runs repo's load commands
// (resolveLoads) with in slot, in order, each through the db-lock line
// lock. A prepare command runs in the shell a round's readiness runs it in
// (`<login shell> -lc`, execx.LoginShell: zsh on macOS, the user's own
// elsewhere), single-quoted whole, so a command that sets a variable first
// runs as the round runs it. A reset_db command runs as
// the release and a round run it (slots.MiseExecArgs: `mise -C <slot> exec
// -- env <the slot's env> /bin/sh -c <command>`): in a login shell mise's
// shims would apply the checkout's local mise file's [env] over the slot's.
func (e *Engine) resolveLoadLines(lock, repo string, slot store.Slot) []string {
	commands, reset := e.resolveLoads(repo, slot)
	pool := e.cfg.PoolFor(repo)
	out := make([]string, 0, len(commands))
	for _, c := range commands {
		if reset && pool != nil {
			out = append(out, lock+" "+execx.Cmd{Name: resolveMise, Args: slots.MiseExecArgs(slot.Path, pool.SlotEnv(slot.Name), c)}.ShellLine())
			continue
		}
		out = append(out, lock+" "+execx.LoginShell()+" -lc '"+strings.ReplaceAll(c, "'", `'\''`)+"'")
	}
	return out
}

// resolveNudge is the one reminder after a turn without a valid result:
// magnum's own words and the file's path.
func resolveNudge(result string, problem error) string {
	return fmt.Sprintf("The result file %s is not valid yet: %s. Write it as the first prompt says (write %s.tmp first, then move it into place), then stop.",
		result, oneLine(problem.Error(), 200), result)
}

// resolvePaneMarker marks the resolver's pane: the CLI's commands that act
// for the operator refuse to run where it is set, as in a review agent's
// pane (internal/cli's agentPaneEnv).
const resolvePaneMarker = "MAGNUM_STAGING_RESOLVE"

// resolveNoPush is where a push from the resolver's pane goes: the push URL
// of every GitHub remote, ssh or https, is rewritten to start with it
// (url.<it>.pushInsteadOf), a path that does not exist.
const resolveNoPush = "/nonexistent/"

// resolveBlanked are the variables the agent's pane gets empty: the
// GitHub tokens gh and git read, and the SSH agent's socket.
var resolveBlanked = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "SSH_AUTH_SOCK"}

// resolvePaneEnv is the agent's pane env: the slot's own (its databases),
// with no GitHub token (resolveBlanked), an empty gh config dir under the
// job's directory, no global or system git config (no credential helper
// of yours), no askpass and no SSH agent; on top of it, git's own config
// from the env (GIT_CONFIG_COUNT, above the checkout's) resets the
// credential helpers and sends every push to resolveNoPush, and git's ssh
// command is /usr/bin/false, which the pane's shell does not set again as
// it may set the SSH agent's socket. resolvePaneMarker marks the pane.
func resolvePaneEnv(dir string, slotEnv map[string]string) map[string]string {
	env := map[string]string{}
	maps.Copy(env, slotEnv)
	for _, k := range resolveBlanked {
		env[k] = ""
	}
	maps.Copy(env, map[string]string{ //nolint:gosec // G101: the names of git's askpass variables, no credential
		"GH_CONFIG_DIR":     filepath.Join(dir, "gh"),
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0",
		"GIT_ASKPASS": "/usr/bin/false", "SSH_ASKPASS": "/usr/bin/false",
		"GIT_SSH_COMMAND": "/usr/bin/false", "GIT_SSH": "/usr/bin/false",
		resolvePaneMarker: "1",
	})
	config := [][2]string{{"credential.helper", ""}}
	for _, from := range []string{"git@github.com:", "ssh://git@github.com/", "ssh://github.com/", "https://github.com/", "http://github.com/", "git://github.com/"} {
		config = append(config, [2]string{"url." + resolveNoPush + ".pushInsteadOf", from})
	}
	env["GIT_CONFIG_COUNT"] = strconv.Itoa(len(config))
	for i, kv := range config {
		env["GIT_CONFIG_KEY_"+strconv.Itoa(i)], env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = kv[0], kv[1]
	}
	return env
}

// ResolvePaneEnv is the resolver's pane env (resolvePaneEnv), for the
// reverse rehome's check of the variables magnum writes into a pane.
func ResolvePaneEnv(dir string, slotEnv map[string]string) map[string]string {
	return resolvePaneEnv(dir, slotEnv)
}

// newAgent makes the job's agent (Deps.stagingAgents), in its slot.
func (w *resolveWork) newAgent() (stagingAgent, error) {
	job, e := w.job, w.e
	if e.d.stagingAgents == nil {
		return nil, resolveFail("no agent: the daemon has no herdr for the resolver's pane")
	}
	slot, err := e.st.SlotByID(context.Background(), job.SlotID)
	if err != nil {
		return nil, err
	}
	until := max(job.Began.Add(resolveRunFor).Sub(e.now()), time.Minute)
	role, err := e.resolveRole(context.Background(), job.Repo, job.Number, until)
	if err != nil {
		return nil, err
	}
	dir := e.resolveDir(job.ID)
	if err := os.MkdirAll(filepath.Join(dir, "gh"), 0o700); err != nil {
		return nil, err
	}
	var env map[string]string
	if repo, err := e.st.RepoByFullName(context.Background(), job.Repo); err == nil {
		env = e.slotEnv(&roundJob{repo: repo, pool: e.cfg.PoolFor(job.Repo), slot: slot, pr: store.PR{Number: job.Number}})
	}
	return e.d.stagingAgents(stagingAgentJob{ID: job.ID, Dir: dir, Cwd: slot.Path, Role: role, Env: resolvePaneEnv(dir, env),
		Title: job.agentOwner(), Work: func(ctx context.Context) ([]agents.WorkSession, error) {
			return app.PRSessions(ctx, e.st, e.d.Layout, job.Repo, job.Number)
		}})
}

// resolveWithAgent has the agent resolve the conflicts: a restart's job
// goes on with the agent it left at work, else the agent starts and gets
// the prompt (on try 2 with try 1's why); a turn without a valid result
// gets one nudge. It answers the result file.
func (w *resolveWork) resolveWithAgent(ctx context.Context, deadline time.Time) (resolveResultFile, error) {
	job, e := w.job, w.e
	slot, err := e.st.SlotByID(ctx, job.SlotID)
	if err != nil {
		return resolveResultFile{}, err
	}
	result := filepath.Join(e.resolveDir(job.ID), resolveResultName)
	if w.agent == nil {
		if w.agent, err = w.newAgent(); err != nil {
			return resolveResultFile{}, err
		}
	}
	over := resolveFail("ran over %s; its agent was stopped and nothing was resolved", textx.DurationWords(resolveRunFor))
	turn := func(text string) error {
		at, err := w.agent.Prompt(ctx, text)
		if err != nil {
			return err
		}
		job.Agent, job.Pane, job.Run = at.Name, at.Pane, at.Run
		if err := w.say(ctx, fmt.Sprintf("the agent resolves %s in slot %s: pane %s of the herdr workspace %q",
			textx.Count(len(job.Conflicts), "conflicted path", "conflicted paths"), slot.Name, at.Pane, stagingWorkspace)); err != nil {
			return err
		}
		timedOut, err := w.agent.Wait(ctx, at.Run, deadline)
		switch {
		case timedOut || err == nil && !e.now().Before(deadline):
			return over
		case err != nil:
			return err
		}
		return nil
	}
	if job.Run != "" { // a restart: the agent goes on, or is gone
		alive, err := w.agent.Resume(ctx)
		switch {
		case err != nil:
			return resolveResultFile{}, err
		case !alive:
			return resolveResultFile{}, resolveFail("its agent is gone: the daemon restarted while it worked, and its pane %s no longer runs it", cmpPane(job.Pane))
		}
		timedOut, err := w.agent.Wait(ctx, job.Run, deadline)
		switch {
		case timedOut || err == nil && !e.now().Before(deadline):
			return resolveResultFile{}, over
		case err != nil:
			return resolveResultFile{}, err
		}
	} else {
		if err := os.Remove(result); err != nil && !errors.Is(err, os.ErrNotExist) {
			return resolveResultFile{}, err
		}
		text, err := e.resolvePrompt(*job, slot, result, w.lastWhy(ctx))
		if err != nil {
			return resolveResultFile{}, resolveFail("%s", oneLine(err.Error(), 200))
		}
		if err := turn(text); err != nil {
			return resolveResultFile{}, err
		}
	}
	res, err := readResolveResult(result)
	if err == nil {
		return res, nil
	}
	if err := turn(resolveNudge(result, err)); err != nil {
		return resolveResultFile{}, err
	}
	if res, err = readResolveResult(result); err != nil {
		return resolveResultFile{}, resolveFail("the agent wrote no valid result after a nudge: %s", oneLine(err.Error(), 200))
	}
	return res, nil
}

// cmpPane names a pane for a Why ("its pane" when none is known).
func cmpPane(pane string) string {
	if pane == "" {
		return "(unknown)"
	}
	return pane
}

// lastWhy is the Why the effect's try 1 ended with (resolved, and the
// branch's tip moved since; or failed), for try 2's prompt ("" for a first
// try, or when the journal no longer holds it).
func (w *resolveWork) lastWhy(ctx context.Context) string {
	if w.job.Try < 2 {
		return ""
	}
	jobs, err := w.e.resolveJobs(ctx)
	if err != nil {
		return ""
	}
	why := ""
	for _, j := range jobs { // the oldest first: the latest ended try 1 wins
		if j.Effect == w.job.Effect && j.Try == w.job.Try-1 && !j.live() {
			why = j.Why
		}
	}
	return oneLine(why, 300)
}

// stagingPaneSpec is the resolver's pane agent for role. Its Close ends an
// agent still at work with its own workspace (closeBusy): the job's slot goes
// back right after, and nothing may write there then.
func stagingPaneSpec(role config.Role) paneSpec {
	return paneSpec{what: "staging resolver", workspace: stagingWorkspace, owner: learnRepoOwner, name: "staging",
		role: func(*config.Config) config.Role { return role }, closeBusy: true}
}

// paneStagingAgents is Deps.stagingAgents for the pane agent.
func paneStagingAgents(d paneDeps) func(stagingAgentJob) (stagingAgent, error) {
	d = d.withDefaults()
	return func(j stagingAgentJob) (stagingAgent, error) {
		return &paneStagingAgent{paneAgent: &paneAgent{d: d, spec: stagingPaneSpec(j.Role), dir: j.Dir, id: j.ID, cwd: j.Cwd, env: j.Env, work: j.Work,
			title: j.Title}}, nil
	}
}

// paneStagingAgent is one job's agent.
type paneStagingAgent struct{ *paneAgent }

func (a *paneStagingAgent) Prompt(ctx context.Context, text string) (stagingAgentAt, error) {
	if err := a.setup(ctx); err != nil {
		return stagingAgentAt{}, fmt.Errorf("the agent could not be set up: %w", err)
	}
	if pause, err := a.ensureAgent(ctx); err != nil {
		if pause != nil {
			return stagingAgentAt{}, resolveFail("the agent could not start: %s %s", pause.Tool, pause.Kind)
		}
		return stagingAgentAt{}, fmt.Errorf("the agent could not start: %w", err)
	}
	a.observe(ctx)
	kind := store.RunInitial
	if a.turns > 0 {
		kind = store.RunNudge
	}
	a.turns++
	run, err := a.mgr.NewRun(ctx, a.pr, agents.Role(a.role.Name), kind, a.turns)
	if err != nil {
		return stagingAgentAt{}, err
	}
	if err := a.mgr.Submit(ctx, run, text); err != nil {
		cur, rerr := a.st.RunByID(context.WithoutCancel(ctx), run.ID)
		switch {
		case rerr != nil:
			return stagingAgentAt{}, errors.Join(err, rerr)
		case cur.State == store.RunPending, cur.State == store.RunFailed, cur.State == store.RunAbandoned:
			a.finish(ctx, run.ID, err)
			return stagingAgentAt{}, fmt.Errorf("the prompt did not reach the agent: %w", err)
		}
		a.d.Logger.Warn("staging resolver: the prompt was not acknowledged as working; waiting for the turn", "run", run.ID, "err", err)
	}
	at := stagingAgentAt{Run: run.ID}
	if s, err := a.st.LiveSessionByPRRole(ctx, a.pr.ID, a.role.Name); err == nil {
		at.Name, at.Pane = store.Deref(s.AgentName), store.Deref(s.HerdrPaneID)
	}
	return at, nil
}

func (a *paneStagingAgent) Wait(ctx context.Context, run string, until time.Time) (bool, error) {
	a.role.Timeout = config.Duration{Duration: max(until.Sub(a.d.Now()), time.Second)}
	t := a.wait(ctx, run)
	return t.timedOut, t.err
}

func (a *paneStagingAgent) Resume(ctx context.Context) (bool, error) {
	if err := a.setup(ctx); err != nil {
		return false, err
	}
	s, err := a.st.LiveSessionByPRRole(ctx, a.pr.ID, a.role.Name)
	if errors.Is(err, store.ErrNotFound) || err == nil && s.State != store.SessionLive {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if a.d.Herdr == nil {
		return false, nil
	}
	snap, err := a.d.Herdr.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	if _, ok := snap.AgentByName(store.Deref(s.AgentName)); !ok {
		return false, nil
	}
	a.observe(ctx)
	return true, nil
}

func (a *paneStagingAgent) Detach() { a.detach() }

// Close stops the agent. A job a restart found has its scratch registry
// reopened first, so the agent it records is parked or quit and its
// workspace closed.
func (a *paneStagingAgent) Close(ctx context.Context) error {
	if a.mgr == nil {
		if _, err := os.Stat(filepath.Join(a.dir, learnScratch)); err == nil {
			if err := a.setup(ctx); err != nil {
				return err
			}
		}
	}
	return a.paneAgent.Close(ctx)
}

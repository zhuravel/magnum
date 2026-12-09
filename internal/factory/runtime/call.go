package runtime

// The call liaison of a PR (DECISIONS "A PR's call liaison talks with you
// about its calls and posts your decision alone"): the agent you talk with about the calls a PR's fixer left you, one
// per PR, on a row of its own in the factory's agents store, apart from the
// tasks' rows, their liaisons' and the fixers': repository
// factory-call/<owner>.<name>, numbered by the PR's number (node id
// factory:call:<owner>/<name>#<N>, in lower case), its URL its folder
// (Layout.FactoryCallDir) and its head c<N>, no attempt's. ownerOf takes it
// for a liaison's row (errLiaisonRow), so no event, recovery or watchdog
// step of a task's takes it for one of a task's roles, and its turns settle
// as a liaison's do. It runs in the factory's herdr session, in a workspace
// of its own named for the PR (callLabel), whose working directory is its
// folder, never the PR's copy or checkout, with a PreToolUse hook of
// Claude's (callGuard: `magnum factory call-guard`) that lets its shell run
// nothing but `magnum fix <its PR> --decide`, a post only after you picked
// "Post it" in a question that showed it (its PostToolUse hook keeps your
// answer); its role's tools are reads, its shell and the question dialog. TalkCall starts it or finds it, as Talk
// does a task's liaison; ParkCalls parks it once its PR's calls are
// answered, the PR closed or merged, or it idled for its role's timeout.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/callguard"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
)

// CallLiaisonRole is the factory role of a PR's call liaison
// (config.FactoryCallLiaisonRole); no stage names it.
const CallLiaisonRole = config.FactoryCallLiaisonRole

// The call liaisons' rows: their repositories' owner and the node id prefix
// of a row (CallNode).
const (
	CallRowOwner   = "factory-call"
	CallNodePrefix = "factory:call:"
)

// CallKey is PR number of repo as the call liaisons name it: owner/name#N,
// the repository in lower case.
func CallKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// CallNode is the node id of the call liaison row of PR number of repo.
func CallNode(repo string, number int) string { return CallNodePrefix + CallKey(repo, number) }

// CallPR is the PR a call liaison row's node id names (CallNode): its
// repository (owner/name, lower case) and number; false for a row that is
// no call liaison's.
func CallPR(nodeID string) (repo string, number int, ok bool) {
	rest, ok := strings.CutPrefix(nodeID, CallNodePrefix)
	if !ok {
		return "", 0, false
	}
	repo, num, ok := strings.Cut(rest, "#")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || n <= 0 || !strings.Contains(repo, "/") {
		return "", 0, false
	}
	return repo, n, true
}

// liaisonNodeOf reports whether node id names a liaison's row: a task's
// (LiaisonTask) or a PR's call liaison's (CallPR).
func liaisonNodeOf(nodeID string) bool {
	if _, ok := LiaisonTask(nodeID); ok {
		return true
	}
	_, _, ok := CallPR(nodeID)
	return ok
}

// callLabel is the herdr workspace label of the call liaison of the PR key
// names (CallKey): "factory call owner/name#N". No attempt's, liaison's or
// fixer's label reads as it, so SettleWorkspaces leaves it alone.
func callLabel(key string) string { return Tag + " call " + key }

// callRepoName is the name of the call liaison rows' repository of repo
// (owner/name): owner.name, in lower case. A GitHub owner holds no ".", so
// no two repositories share one.
func callRepoName(repo string) string {
	return strings.Replace(strings.ToLower(strings.TrimSpace(repo)), "/", ".", 1)
}

// callRow upserts the call liaison row of PR number of repo: repository
// factory-call/<owner>.<name>, number the PR's, URL file://<dir> (the
// liaison's folder), head c<N>, its title the PR's key (CallKey), which
// names its agent in titles and labels.
func (r *Runtime) callRow(ctx context.Context, repo string, number int, dir string) (store.PR, error) {
	key := CallKey(repo, number)
	name := callRepoName(repo)
	rp, err := r.st.UpsertRepo(ctx, store.Repo{NodeID: CallRowOwner + ":" + name, Owner: CallRowOwner, Name: name,
		WatchOwner: ownerRepo, Mode: store.RepoModePerPR})
	if err != nil {
		return store.PR{}, fmt.Errorf("the call liaison of %s: %w", key, err)
	}
	up, err := r.st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: rp.ID, NodeID: CallNode(repo, number), Number: number,
		URL: "file://" + dir, HeadSHA: "c" + strconv.Itoa(number), Title: &key, GHState: store.GHOpen, InitialState: store.PRClaiming,
		Identity: ownerIdentity})
	if err != nil {
		return store.PR{}, fmt.Errorf("the call liaison of %s: %w", key, err)
	}
	return up.PR, nil
}

// callRowIn is the call liaison row of PR number of repo in st as it is
// (store.ErrNotFound before its first talk).
func callRowIn(ctx context.Context, st *store.Store, repo string, number int) (store.PR, error) {
	pr, err := st.PRByNodeID(ctx, CallNode(repo, number))
	if err != nil {
		return store.PR{}, fmt.Errorf("the call liaison of %s: %w", CallKey(repo, number), err)
	}
	return pr, nil
}

// CallLiaisonSession is the live session of the call liaison of PR number
// of repo in st, the agent you step into after a talk: store.ErrNotFound
// before the PR's first talk and once its liaison is parked.
func CallLiaisonSession(ctx context.Context, st *store.Store, repo string, number int) (store.Session, error) {
	pr, err := callRowIn(ctx, st, repo, number)
	if err != nil {
		return store.Session{}, err
	}
	return st.LiveSessionByPRRole(ctx, pr.ID, CallLiaisonRole)
}

// callLock is the lock of the PR key names: a TalkCall of it holds it for
// its whole run, a park of its liaison only tries it, as talkLock does a
// task's.
func (r *Runtime) callLock(key string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.talkCalls[key]
	if !ok {
		if r.talkCalls == nil {
			r.talkCalls = map[string]*sync.Mutex{}
		}
		m = &sync.Mutex{}
		r.talkCalls[key] = m
	}
	return m
}

// CallTalk is a talk about a PR's calls as the engine hands it to TalkCall:
// the PR (Repo, owner/name, and Number), the liaison's folder (Dir, where
// the engine wrote the PR's files) and its first prompt.
type CallTalk struct {
	Repo   string
	Number int
	Dir    string
	Prompt string
}

// TalkCall starts or finds the call liaison of PR c (CallLiaisonRole, on a
// row of its own: callRow) and returns its pane, as Talk does a task's
// liaison: a live liaison herdr shows in its pane is kept, a row herdr does
// not show so is reconciled first (agents.Manager.Recover), and otherwise
// the liaison gets a workspace of its own in the factory's session
// (callLabel) whose working directory is c.Dir, with its guard (callGuard)
// and the env of callEnv, and resumes the role's newest parked or lost
// conversation. Either way the conversation gets c.Prompt once, as its
// first (store.RunInitial), while no prompt of it ever went out; a
// conversation that had one gets nothing, and the talk is you in its pane
// (the row's human_active_at). A prompt that fails leaves the liaison live:
// the pane comes back with the error, and the next talk sends it. The role
// must be of the claude kind: its fences are Claude's.
func (r *Runtime) TalkCall(ctx context.Context, c CallTalk) (string, error) {
	key := CallKey(c.Repo, c.Number)
	r.talkMu.Lock()
	defer r.talkMu.Unlock()
	cl := r.callLock(key)
	cl.Lock()
	defer cl.Unlock()
	role, ok := r.d.Config.FactoryRole(CallLiaisonRole)
	switch {
	case !ok:
		return "", fmt.Errorf("the call liaison of %s: no factory role %s", key, CallLiaisonRole)
	case role.AgentKind() != agents.KindClaude:
		return "", fmt.Errorf("the call liaison of %s: %s runs on %s, and its fences are Claude's", key, CallLiaisonRole, role.AgentKind())
	}
	pr, err := r.callRow(ctx, c.Repo, c.Number, c.Dir)
	if err != nil {
		return "", err
	}
	s, live, err := r.liveLiaison(ctx, pr, role.Name)
	if err == nil && !live && s.ID != 0 { // a row herdr does not show in its pane
		if _, err = r.mgr.Recover(ctx, pr); err == nil {
			s, live, err = r.liveLiaison(ctx, pr, role.Name)
		}
	}
	if err != nil {
		return "", fmt.Errorf("the call liaison of %s: %w", key, err)
	}
	if !live {
		if s, err = r.startCall(ctx, key, pr, role, c.Dir); err != nil {
			return "", fmt.Errorf("the call liaison of %s: %w", key, err)
		}
	}
	pane := store.Deref(s.HerdrPaneID)
	due, err := r.firstPromptDue(ctx, pr, s)
	if err != nil {
		return pane, fmt.Errorf("the call liaison of %s: %w", key, err)
	}
	if due {
		if _, err := r.mgr.Prompt(ctx, pr, agents.Role(role.Name), store.RunInitial, c.Prompt); err != nil {
			return pane, fmt.Errorf("the call liaison of %s: its first prompt: %w", key, err)
		}
		return pane, nil
	}
	if err := r.st.UpdatePR(ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", r.now()) }); err != nil {
		r.log.Warn("note you in a PR's call liaison after a talk", "pr", key, "err", err)
	}
	return pane, nil
}

// startCall starts role, the call liaison of the PR key names, on its row
// pr: its guard written to its folder dir (callGuard) and named to Claude
// (--settings), your last answer to its questions voided (a started or
// resumed agent posts on a new one alone), its workspace in dir, its agent
// resumed from the role's newest parked or lost conversation when it has
// one. It returns the live session.
func (r *Runtime) startCall(ctx context.Context, key string, pr store.PR, role config.Role, dir string) (store.Session, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return store.Session{}, err
	}
	if err := os.Remove(filepath.Join(dir, callguard.AskedFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return store.Session{}, fmt.Errorf("its last answer: %w", err)
	}
	guard, err := r.writeCallGuard(dir, key)
	if err != nil {
		return store.Session{}, fmt.Errorf("its guard: %w", err)
	}
	role.Args = append(slices.Clone(role.Args), "--settings", guard)
	ws, err := r.mgr.EnsureWorkspace(ctx, pr, dir, r.callEnv(key), callLabel(key), []config.Role{role})
	if err != nil {
		return store.Session{}, err
	}
	resume, err := r.mgr.ResumeID(ctx, pr.ID, agents.Role(role.Name))
	if err != nil {
		return store.Session{}, err
	}
	if err := r.mgr.StartAgent(ctx, pr, role, ws.Panes[agents.Role(role.Name)], resume); err != nil {
		return store.Session{}, err
	}
	r.log.Info("started a PR's call liaison", "pr", key, "resumed", resume != "")
	return r.st.LiveSessionByPRRole(ctx, pr.ID, role.Name)
}

// CallGuardFile is the name of the call liaison's guard in its folder: the
// Claude settings (--settings) that hold its PreToolUse hook.
const CallGuardFile = ".call-guard.json"

// CallGuardTimeout is how long Claude waits for the guard's answer (the
// hook's timeout, in seconds), long enough for a slow disk: a check that
// does not answer within it refuses the tool call (the hook's onFailure
// "block", Claude Code 2.1.295 or later).
const CallGuardTimeout = 30

// CallGuardCommand is the PreToolUse hook command of the call liaison of
// the PR key names, whose folder is dir: `<magnum> factory call-guard --pr
// <key> --bin <magnum> --dir <dir>`, its binary bin (the factory daemon's
// own build), each value shell-quoted. Any failure of the check that is no
// answer of its own (no binary, a crash) exits 2 too, which Claude takes as
// a refusal: the guard fails closed.
func CallGuardCommand(bin, key, dir string) string {
	return guardCommand(bin, "", key, dir)
}

// CallRecordCommand is the PostToolUse hook command of the call liaison of
// the PR key names after each of its questions: CallGuardCommand's with
// --record, which keeps your answer in dir (callguard.Record) for the post
// it lets through.
func CallRecordCommand(bin, key, dir string) string {
	return guardCommand(bin, "--record ", key, dir)
}

// guardCommand is the call guard's command line, flag (with its trailing
// blank) before its rule.
func guardCommand(bin, flag, key, dir string) string {
	q := execx.ShellQuote(bin)
	return q + " factory call-guard " + flag + "--pr " + execx.ShellQuote(key) + " --bin " + q + " --dir " + execx.ShellQuote(dir) +
		" || exit 2"
}

// writeCallGuard writes the call liaison's guard to its folder dir
// (CallGuardFile): Claude settings with one PreToolUse hook on every tool
// ("*"), CallGuardCommand for the PR key names, which lets through the
// reads of dir, the question dialog and, of the shell, only `magnum fix
// <key> --decide`, a post only on your answer (internal/factory/callguard),
// and one PostToolUse hook on the question dialog, CallRecordCommand, which
// keeps that answer. Both block when they fail or time out. It returns the
// file's path.
func (r *Runtime) writeCallGuard(dir, key string) (string, error) {
	type hook struct {
		Type      string `json:"type"`
		Command   string `json:"command"`
		Timeout   int    `json:"timeout"`
		OnFailure string `json:"onFailure"`
	}
	type matcher struct {
		Matcher string `json:"matcher"`
		Hooks   []hook `json:"hooks"`
	}
	bin := r.binary()
	settings := map[string]any{"hooks": map[string][]matcher{
		"PreToolUse": {{Matcher: "*", Hooks: []hook{{Type: "command", Command: CallGuardCommand(bin, key, dir),
			Timeout: CallGuardTimeout, OnFailure: "block"}}}},
		"PostToolUse": {{Matcher: "AskUserQuestion", Hooks: []hook{{Type: "command", Command: CallRecordCommand(bin, key, dir),
			Timeout: CallGuardTimeout, OnFailure: "block"}}}},
	}}
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, CallGuardFile)
	if err := fsx.WriteFileAtomic(path, append(b, '\n'), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// binary is the factory daemon's own build, which the call liaison's guard
// and its commands run ("magnum" when the layout names none).
func (r *Runtime) binary() string {
	if b := r.d.Layout.Binary(); b != "" {
		return b
	}
	return "magnum"
}

// callEnv is the env of the call liaison's pane of the PR key names:
// MAGNUM_FACTORY_CALL, its PR, and what its `magnum fix` needs to read the
// daemons' registries and config as the daemon does: MAGNUM_HOME under the
// checkout layout (as liaisonEnv) and MAGNUM_CONFIG when the daemon runs on
// a config file of its own (config.Config.BaseFile): `magnum fix` loads the
// config, where the task liaison's commands load none.
func (r *Runtime) callEnv(key string) map[string]string {
	env := map[string]string{"MAGNUM_FACTORY_CALL": key}
	if l := r.d.Layout; l.CheckoutLayout() && l.Home != "" {
		env["MAGNUM_HOME"] = l.Home
	}
	if f := r.d.Config.BaseFile(); f != "" && f != r.d.Layout.Config() {
		env["MAGNUM_CONFIG"] = f
	}
	return env
}

// LiveCall is a PR whose call liaison is live: its repository (owner/name,
// lower case) and number.
type LiveCall struct {
	Repo   string
	Number int
}

// Key is the PR's key (CallKey).
func (c LiveCall) Key() string { return CallKey(c.Repo, c.Number) }

// LiveCalls are the PRs whose call liaison has a live session, by key: the
// ones ParkCalls may park.
func (r *Runtime) LiveCalls(ctx context.Context) ([]LiveCall, error) {
	live, err := r.st.LiveSessions(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []LiveCall
	for _, s := range live {
		if s.Role != CallLiaisonRole {
			continue
		}
		pr, err := r.st.PRByID(ctx, s.PRID)
		if err != nil {
			continue
		}
		repo, number, ok := CallPR(pr.NodeID)
		if !ok || seen[CallKey(repo, number)] {
			continue
		}
		seen[CallKey(repo, number)] = true
		out = append(out, LiveCall{Repo: repo, Number: number})
	}
	slices.SortFunc(out, func(a, b LiveCall) int { return strings.Compare(a.Key(), b.Key()) })
	return out, nil
}

// ParkCalls parks the live call liaisons that are owed a park: one whose PR
// owed says it is (its calls all answered, the PR closed or merged: the
// engine reads that), and one that idled for its role's timeout (the
// liaison's, 24h by default). Either is parked only once it has been idle
// for the human cooldown (liaisonIdleSince: what you asked it last, and the
// decide it ran, end in its turn), and never while a talk of its PR works on
// it (callLock), you are in its pane (operatorOn) or herdr shows its agent at
// work (agents.ErrBusy): such a liaison stays live, and a later call tries
// again. It returns the PRs whose liaison it parked; a park that fails is
// logged once per PR and daemon start.
func (r *Runtime) ParkCalls(ctx context.Context, owed func(LiveCall) bool) []LiveCall {
	live, err := r.st.LiveSessions(ctx)
	if err != nil {
		if r.first("calls-park") {
			r.log.Warn("park the call liaisons", "err", err)
		}
		return nil
	}
	role, _ := r.d.Config.FactoryRole(CallLiaisonRole)
	now := r.now()
	var parked []LiveCall
	tried := map[string]bool{}
	for _, s := range live {
		if s.Role != CallLiaisonRole {
			continue
		}
		pr, err := r.st.PRByID(ctx, s.PRID)
		if err != nil {
			continue
		}
		repo, number, ok := CallPR(pr.NodeID)
		c := LiveCall{Repo: repo, Number: number}
		if !ok || tried[c.Key()] {
			continue
		}
		tried[c.Key()] = true
		since, idle, err := r.liaisonIdleSince(ctx, pr, s, now)
		if err != nil {
			r.callParkFailed(c, err)
			continue
		}
		timedOut := role.Timeout.Duration > 0 && !now.Before(since.Add(role.Timeout.Duration))
		if !idle || now.Before(r.cfg.Daemon.CooldownUntil(&since)) || (!timedOut && (owed == nil || !owed(c))) {
			continue
		}
		switch left, err := r.parkCall(ctx, c, pr); {
		case err != nil:
			r.callParkFailed(c, err)
		case left == "":
			why := "its PR's calls are answered, or the PR closed"
			if timedOut {
				why = "it idled for " + role.Timeout.Duration.String()
			}
			r.log.Info("parked a PR's call liaison", "pr", c.Key(), "why", why)
			parked = append(parked, c)
		}
	}
	return parked
}

// parkCall parks the call liaison of PR c on its row pr unless a talk of
// the PR works on it (callLock), you are in its pane (operatorOn) or its
// agent is at work (agents.ErrBusy): left says why it stayed.
func (r *Runtime) parkCall(ctx context.Context, c LiveCall, pr store.PR) (left string, err error) {
	cl := r.callLock(c.Key())
	if !cl.TryLock() {
		return "a talk is starting it", nil
	}
	defer cl.Unlock()
	if r.operatorOn(ctx, pr, CallLiaisonRole) {
		return "you are in its pane", nil
	}
	err = r.mgr.Park(ctx, pr)
	if errors.Is(err, agents.ErrBusy) {
		return "it is at work (" + err.Error() + ")", nil
	}
	return "", err
}

// callParkFailed logs that the park of PR c's call liaison failed with err,
// once per PR per daemon start: each call tries again.
func (r *Runtime) callParkFailed(c LiveCall, err error) {
	if r.first("call-park:" + c.Key()) {
		r.log.Warn("park a PR's call liaison", "pr", c.Key(), "err", err)
	}
}

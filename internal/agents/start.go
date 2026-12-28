package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// StartAgent launches (or adopts) the agent of an agent role in paneID and
// marks its session live. The role's kind (role.AgentKind(), a declared
// [kinds.<name>]) says how:
//
//   - First, a launch that never came up which herdr lists under the role's
//     name over an idle shell (launch_pending or status unknown) has its
//     pane closed (clearDeadLaunch, EventLaunchCleared): herdr would refuse
//     the name with agent_name_taken for as long as that pane lives. When
//     that pane is paneID the agent starts in the replacement split from it
//     (ErrBusy when none could be made: the session is lost and the next
//     attempt's workspace lays a pane out); a paneID magnum replaced so
//     earlier forwards to its replacement.
//   - An agent already carrying the role's name is adopted as is, when it
//     is of the role's kind and its pane works in the PR's checkout (the
//     session's cwd, else paneID's); otherwise StartAgent fails, since the
//     name is taken. A fresh start (resume "") never adopts one whose
//     conversation magnum parked for the role (parkedConversation: herdr
//     still lists an agent Quit just stopped): ErrBusy, as when the
//     sessions cannot be read to tell. No start adopts the agent of a
//     session magnum ended (adoptable, endedAgent): one it closed within
//     endedAgentMemory, or, while a session of the name it closed or
//     marked lost exists, one that never came up (status unknown, no
//     conversation: a launch herdr never registered). Such an agent in
//     paneID is launched anew there; one in another pane is ErrBusy.
//   - With resume set (ignored for a kind with session_source "none"), a
//     pane whose agent_session.value equals resume (herdr restored it) is
//     adopted instead of starting a second copy, and the agent is renamed to
//     the role's name so the conversation is never forked; a restored
//     agent of another kind or checkout is not adopted (logged) and the
//     conversation is resumed in paneID instead.
//   - An adopted agent was not launched with magnum's args, so it counts as
//     one with the checkout's project config loaded (ReloadsProject).
//   - Otherwise it waits for an idle shell (ErrBusy after IdleShellTimeout),
//     resolves the kind's wrapper mode (Wrapper), trusts the session's cwd in
//     the CLI's config (EnsureTrust; a failure is only logged; a no-op for
//     kinds other than codex and claude) and runs agent.start with
//     Name=AgentName, Kind=the kind, Timeout AgentStartTimeout and the args
//     Kind.Argv builds: resume args, name args with Title (claude --name;
//     kinds without name args but with a rename command are named later, by
//     ObserveSnapshot), the role's model, effort and subagent-cap args, the
//     args that turn off the MCP servers of the Codex config (the kind's
//     mcp_off, read at every launch: codexOff), the args that keep the
//     checkout's project config (Codex's .codex/, Claude's .claude/ and
//     .mcp.json) out when the PR changes it, or Codex's servers under
//     project_mcp "off" (checkoutProject against origin/<the PR's base>,
//     recorded by recordProject and, for the session, noteSessionProject,
//     which ReloadsProject reads), the kind's start
//     args, its args only when it is not a wrapper, then role.Args. While
//     the role's model is limited (NoteModelLimit), the model args name the
//     kind's first fallback model that is not, and the session records it
//     (KVSessionModel, an agent.model_switched event).
//   - An agent that comes up blocked (agent.start agent_not_ready, timeout,
//     or status blocked, also when adopted) gets the trust-dialog fallback:
//     within TrustWindow of its start and before its first prompt, a
//     Codex/Claude first-launch trust dialog on screen is answered and the
//     agent awaited until idle (see AnswerTrustDialog); Codex's "Folder
//     access" for a checkout the session treats as untrusted is opened
//     restricted at any time; any other dialog is left for the human.
//
// herdr's agent.start takes no environment: the role's env
// (Config.RoleEnv) reaches the agent through its pane, which EnsureWorkspace
// or EnsurePane created with it.
//
// The session row (created by EnsureWorkspace, or here if missing) gets the
// pane, agent name, agent_kind = the kind, session_id/resumed_from = resume,
// started_at = the launch (an agent launched here) and state live. A fresh session's id appears only after the first prompt;
// Prompt, Observe and RecordSessionID record it then. Preflight is the
// caller's job.
//
// A Claude Code that never reports its status, on a backend that types only
// into an agent that does (herdr-core), is ended (awaitReport), and the start
// runs once more, whole, with the same arguments (EventSilentRestart); silent
// again, the start fails with ErrNeverReported, its pane a shell.
func (m *Manager) StartAgent(ctx context.Context, pr store.PR, role config.Role, paneID, resume string) error {
	err := m.startAgent(ctx, pr, role, paneID, resume)
	silent, ok := errors.AsType[*silentStart](err)
	if !ok {
		return err
	}
	m.event(ctx, m.prSubject(ctx, pr.ID), "info", EventSilentRestart,
		fmt.Sprintf("%s ran for %s and never reported its status, so it could take no prompt: ended, and started once more", role.Name, silent.waited),
		map[string]any{"role": role.Name, "session": silent.session, "pane": silent.pane, "waited_seconds": int(silent.waited.Seconds())})
	return m.startAgent(ctx, pr, role, paneID, resume)
}

// startAgent is one start of StartAgent's.
func (m *Manager) startAgent(ctx context.Context, pr store.PR, role config.Role, paneID, resume string) error {
	r := Role(role.Name)
	if role.IsShell() {
		return fmt.Errorf("agents: start pr %d %s: %w", pr.Number, r, ErrNotAgent)
	}
	kindName := role.AgentKind()
	kind, ok := m.kindSpec(kindName)
	if !ok {
		return fmt.Errorf("agents: start pr %d %s: unknown agent kind %q", pr.Number, r, kindName)
	}
	if kind.SessionSource == config.SessionNone {
		resume = ""
	}
	if resume != "" && !config.SessionArgOK(resume) {
		// An id an agent's hook could have planted: the CLI might read it
		// as a flag (the id itself is the agent's word, so it is not logged).
		m.logAt(slog.LevelWarn, "agents: start pr %d %s: the session id to resume is no id a resume can pass; the role starts fresh", pr.Number, r)
		resume = ""
	}
	if err := m.codexWork(ctx, kindName, pr.ID, nil, resume); err != nil { // gate.go: nothing of the start happens
		return fmt.Errorf("agents: start pr %d %s: %w", pr.Number, r, err)
	}
	repo, err := m.d.Store.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return fmt.Errorf("agents: repo of pr %d: %w", pr.Number, err)
	}
	name, title := TaggedAgentName(m.d.Tag, repo.Owner+"/"+repo.Name, pr.Number, r), m.agentTitle(pr, repo.Name, r)
	paneID = m.replacement(paneID)
	snap, err := m.d.Herdr.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("agents: start %s: %w", name, err)
	}
	m.forgetGoneAnswers(snap)
	if on := unlistedOn(snap, paneID); len(on) > 0 {
		return fmt.Errorf("agents: start %s: %w", name, errUnlisted(on))
	}
	switch closed, repl, err := m.clearDeadLaunch(ctx, pr, r, snap, name, paneID); {
	case err != nil:
		return fmt.Errorf("agents: start %s: %w", name, err)
	case closed != "" && closed == paneID && repl == "":
		return fmt.Errorf("agents: start %s: closed pane %s, where a launch that never came up held the name, and no session recorded "+
			"the environment of a pane to take its place; the next attempt lays one out: %w", name, paneID, ErrBusy)
	case closed != "":
		if closed == paneID {
			paneID = repl
		}
		if snap, err = m.d.Herdr.Snapshot(ctx); err != nil {
			return fmt.Errorf("agents: start %s: %w", name, err)
		}
	}
	sess, err := m.d.Store.LiveSessionByPRRole(ctx, pr.ID, role.Name)
	if errors.Is(err, store.ErrNotFound) {
		x := store.Session{PRID: pr.ID, Role: role.Name, AgentName: &name, AgentKind: new(kindName),
			HerdrPaneID: nonEmpty(paneID), State: store.SessionStarting}
		if p, ok := paneIndex(snap)[paneID]; ok {
			x.HerdrWorkspaceID, x.HerdrTabID, x.Cwd = nonEmpty(p.WorkspaceID), nonEmpty(p.TabID), nonEmpty(p.Cwd)
		}
		sess, err = m.d.Store.CreateSession(ctx, x)
	}
	if err != nil {
		return fmt.Errorf("agents: start %s: %w", name, err)
	}
	m.ensureScratch(ctx, sess) // a pane whose folder an earlier session's retire removed

	checkout := store.Deref(sess.Cwd)
	if checkout == "" {
		checkout = paneIndex(snap)[paneID].Cwd
	}
	a, named := snap.AgentByName(name)
	restored := false
	if resume != "" {
		_, restored = snap.PaneBySession(resume)
	}
	var ended []store.Session
	if named || restored {
		if ended, err = m.endedSessions(ctx, pr.ID, role.Name, sess.ID); err != nil { // fail closed: it may be one magnum ended
			return fmt.Errorf("agents: start %s: cannot tell whether herdr lists the agent of a session magnum ended: %w: %w", name, ErrBusy, err)
		}
	}
	now := m.now()
	if named {
		err := adoptable(snap, a, kindName, checkout, ended, now)
		ea, isEnded := errors.AsType[*endedAgentError](err)
		switch {
		case isEnded && a.PaneID != "" && a.PaneID == paneID:
			// Herdr still lists, in the very pane this start launches
			// in, an agent of a session magnum ended: launch anew.
			m.logf("start %s: not adopting the agent in pane %s: %v; launching it anew", name, a.PaneID, ea)
			named = false
		case isEnded:
			return fmt.Errorf("agents: start %s: %w: %w", name, ea, ErrBusy)
		case err != nil:
			return fmt.Errorf("agents: start %s: the name is taken: %w", name, err)
		}
	}
	if named {
		if resume == "" {
			switch parked, err := m.parkedConversation(ctx, pr.ID, role.Name, a); {
			case err != nil: // fail closed: it may be the parked conversation
				return fmt.Errorf("agents: start %s: cannot tell whether the agent in pane %s carries a conversation magnum parked: %w: %w",
					name, a.PaneID, ErrBusy, err)
			case parked:
				return fmt.Errorf("agents: start %s: herdr still lists the agent of a conversation magnum parked (pane %s): %w", name, a.PaneID, ErrBusy)
			}
		}
		if a.AgentStatus == herdr.StatusBlocked {
			if b, ok := m.startAfterTrustDialog(ctx, pr.ID, r, kindName, paneRef{name: name, pane: a.PaneID}, checkout, sessionGate(sess)); ok {
				a = b
			}
		}
		m.noteSessionProject(ctx, sess.ID, kindName, projectScope{}) // not launched here: its project config may be loaded
		return m.markStarted(ctx, sess, a, name, kindName, store.Deref(sess.ResumedFrom), time.Time{})
	}
	if resume != "" {
		if p, ok := snap.PaneBySession(resume); ok {
			a := herdr.AgentInfo{PaneID: p.ID, WorkspaceID: p.WorkspaceID, TabID: p.TabID, Agent: p.Agent,
				AgentStatus: p.AgentStatus, AgentSession: p.AgentSession}
			for _, x := range snap.Agents {
				if x.PaneID == p.ID {
					a = x
				}
			}
			if err := adoptable(snap, a, kindName, checkout, ended, now); err != nil {
				m.logErr(ctx, err, "agents: start %s: not adopting conversation %s restored in pane %s: %v", name, resume, p.ID, err)
			} else {
				agentName := name
				if a.Name != name {
					if err := m.d.Herdr.AgentRename(ctx, p.ID, name); err != nil {
						agentName = "" // address it by pane id instead
					}
				}
				m.noteSessionProject(ctx, sess.ID, kindName, projectScope{}) // restored without magnum's flags
				return m.markStarted(ctx, sess, a, agentName, kindName, resume, time.Time{})
			}
		}
	}

	wrapper, err := m.launchShell(ctx, kindName, name, paneID, checkout)
	if err != nil {
		return err
	}
	noDaemon := m.noDaemonFor(ctx, pr, r, kindName, sess, snap)
	dir := cmp.Or(store.Deref(sess.Cwd), paneIndex(snap)[paneID].Cwd)
	if dir != "" {
		if err := m.EnsureTrust(ctx, kindName, dir); err != nil {
			m.logErr(ctx, err, "%v (the trust dialog fallback still applies)", err)
		}
	}
	ref := paneRef{name: name, pane: paneID}
	model, onFallback := m.startModel(ctx, role, kind)
	repo = m.withDefaultBranch(ctx, pr, repo) // project.go: the factory's rows share a repository row
	base := cmp.Or(store.Deref(pr.BaseRef), repo.DefaultBranch)
	project := m.checkoutProject(ctx, role, dir, ProjectBase(pr, repo, "origin/"+strings.TrimPrefix(base, "origin/")), "")
	servers, plugins := m.codexOff(role)
	args := kind.Argv(config.LaunchArgs{Session: resume, Title: title, Model: model, Effort: role.Effort,
		Subagents: role.MaxSubagents, MCPServers: servers, Plugins: plugins, ProjectServers: project.servers, Untrusted: project.paths, DocsOff: project.docsOff,
		Wrapper: wrapper, NoDaemon: noDaemon, Extra: role.Args})
	m.recordProject(ctx, pr.ID, role, dir, project)
	m.noteSessionProject(ctx, sess.ID, kindName, project)
	opts := herdr.AgentStartOptions{Name: name, Kind: kindName, PaneID: paneID, Timeout: AgentStartTimeout, Args: args}
	l := launch{sess: sess, role: r, kind: kindName, ref: ref, dir: dir, checkout: checkout, opts: opts, noDaemon: noDaemon, at: m.now()}
	a, err = m.launchAgent(ctx, l, trustGate{since: l.at}) // a fresh agent was never prompted
	if err != nil {
		return err
	}
	if err := m.markStarted(ctx, sess, a, name, kindName, resume, l.at); err != nil {
		return err
	}
	if onFallback {
		m.startedOnFallback(ctx, sess, role, model)
	}
	return nil
}

// launchShell waits for the idle shell of paneID, where agent name of kind is
// about to be launched, and reports whether the kind runs through a shell
// wrapper there (Wrapper; one under wrapper "bypass" is removed first).
func (m *Manager) launchShell(ctx context.Context, kind, name, paneID, checkout string) (wrapper bool, err error) {
	if _, err := m.d.Herdr.WaitIdleShell(ctx, paneID, IdleShellTimeout); err != nil {
		if herdr.IsTimeout(err) {
			return false, fmt.Errorf("agents: start %s: pane %s: %w: %w", name, paneID, ErrBusy, m.volumeHint(ctx, err, paneID, checkout))
		}
		return false, fmt.Errorf("agents: start %s: pane %s: %w", name, paneID, err)
	}
	wrapper, err = m.Wrapper(ctx, kind)
	if err != nil {
		return false, err
	}
	if err := m.bypassWrapper(ctx, kind, paneID); err != nil {
		return false, fmt.Errorf("agents: start %s: %w", name, m.volumeHint(ctx, err, paneID, checkout))
	}
	return wrapper, nil
}

// launch is what a start launches: the agent of its session, role and kind
// at ref, in the folder dir of the PR's checkout, with opts, whose args keep
// the kind's daemon off when noDaemon, launched at at.
type launch struct {
	sess          store.Session
	role          Role
	kind          string
	ref           paneRef
	dir, checkout string
	opts          herdr.AgentStartOptions
	noDaemon      bool
	at            time.Time
}

// launchAgent starts l's agent, takes it through its startup dialogs (gate)
// and waits for its first report where one is needed (awaitReport).
func (m *Manager) launchAgent(ctx context.Context, l launch, gate trustGate) (a herdr.AgentInfo, err error) {
	name, paneID, opts, prID := l.ref.name, l.ref.pane, l.opts, l.sess.PRID
	res, err := m.agentStart(ctx, opts)
	// agent_pane_busy or agent_start_input_failed right after the idle-shell
	// check is a race with the shell's startup (rc files, mise hooks): wait
	// and try the same start again rather than letting the caller fall back
	// to a fresh conversation.
	for attempt := 1; err != nil && shellStarting(err) && attempt <= startBusyRetries && ctx.Err() == nil; attempt++ {
		if herdr.IsCode(err, codeAgentStartInputFailed) {
			m.logf("start %s: pane %s did not take its launch line (attempt %d/%d; its shell has no prompt yet), retrying",
				name, paneID, attempt, startBusyRetries)
		} else {
			m.logf("start %s: pane %s busy (attempt %d/%d), retrying", name, paneID, attempt, startBusyRetries)
		}
		if serr := m.sleep(ctx, startBusyDelay); serr != nil {
			break
		}
		if _, werr := m.d.Herdr.WaitIdleShell(ctx, paneID, IdleShellTimeout); werr != nil {
			break
		}
		res, err = m.agentStart(ctx, opts)
	}
	first := m.silentProcess(ctx, paneID, l.kind)
	if err != nil {
		if l.noDaemon { // the CLI's own error line, never herdr's message, which may echo the launch line
			m.noDaemonDied(ctx, l.kind, m.paneError(ctx, paneID))
		}
		// agent_not_ready: blocked during startup, e.g. at a trust dialog.
		if ctx.Err() == nil && (herdr.IsCode(err, codeAgentNotReady) || herdr.IsCode(err, herdr.CodeAgentBlocked) || herdr.IsTimeout(err)) {
			if a, ok := m.startAfterTrustDialog(ctx, prID, l.role, l.kind, l.ref, l.dir, gate); ok {
				return m.awaitReport(ctx, l, first, m.composerGate(ctx, prID, l.role, l.kind, l.ref, l.dir, gate, withPane(a, paneID)))
			}
		}
		return a, fmt.Errorf("agents: start %s in %s: %w", name, paneID, m.volumeHint(ctx, mapHerdr(err), paneID, l.checkout))
	}
	a = withPane(res.Agent, paneID)
	if a.AgentStatus == herdr.StatusBlocked {
		if b, ok := m.startAfterTrustDialog(ctx, prID, l.role, l.kind, l.ref, l.dir, gate); ok {
			a = withPane(b, paneID)
		}
	}
	return m.awaitReport(ctx, l, first, m.composerGate(ctx, prID, l.role, l.kind, l.ref, l.dir, gate, a))
}

// agentStart is the backend's AgentStart of opts. A failure after the
// pane's shell answered the shim's probe (herdrshim.ShellAnswered, a long
// launch line) records the shell's proof (noteAnswered), on every attempt.
func (m *Manager) agentStart(ctx context.Context, opts herdr.AgentStartOptions) (herdr.AgentStarted, error) {
	res, err := m.d.Herdr.AgentStart(ctx, opts)
	if herdrshim.ShellAnswered(err) {
		m.noteAnswered(ctx, opts.PaneID)
	}
	return res, err
}

// volumeHint is err, of a launch's wait on pane's fresh shell, with its
// likely cause and fix when the wait timed out on a hint backend (Rex,
// herdr-core) in a pane whose folder dir is on a volume other than the boot
// volume (Deps.HeldVolume): macOS holds the server's reads there until you
// allow its program. In the S13 trial on Rex, zsh's path_helper blocked in
// open() of the folder, and the shell never came up. herdr asks for its own
// grant, as the app it is. Any other err is returned as it is, and so is
// one whose ctx ended (the round's own deadline, not the shell's wait), and
// one in a pane whose shell answered (noteAnswered: the bypass wrapper's
// echo, the shim's probe before a long launch line, an agent launched
// there): that shell is past its startup files, so its waits after it (the
// wrapper's own, the agent's start) and a later launch in the pane time out
// for another reason, which stays first in the attention line (the T1
// review's P3-1). An idle shell's process alone is no answer: in the trial
// the first wait passed while the shell hung. herdr's panes are never
// looked at.
func (m *Manager) volumeHint(ctx context.Context, err error, pane, dir string) error {
	if err == nil || ctx.Err() != nil || !herdr.IsTimeout(err) || m.d.HeldVolume == nil || dir == "" {
		return err
	}
	backend := m.hintAt(pane)
	if backend == "" || m.shellAnswered(ctx, pane) {
		return err
	}
	volume, program, ok := m.d.HeldVolume(backend, dir)
	if !ok {
		return err
	}
	return fmt.Errorf("%w; the pane's folder %s is on %s, and macOS may hold %s from reading it until you %s",
		err, dir, volume, program, stall.Grant(program))
}

// shellProof is a pane's shell's answer to magnum (noteAnswered): the last
// restart of the pane's server its view had counted then (restartsAt), and
// the pid of the pane's shell where its process read one (0 where not).
type shellProof struct {
	restart herdrshim.Restart
	shell   int
}

// noteAnswered records that pane's shell answered magnum (answered), on a
// hint backend: herdr's panes never get the grant's hint the proof keeps
// away.
func (m *Manager) noteAnswered(ctx context.Context, pane string) {
	if pane == "" || m.hintAt(pane) == "" {
		return
	}
	p := shellProof{shell: m.shellPID(ctx, pane)}
	p.restart, _ = m.restartsAt(pane)
	m.mu.Lock()
	m.answered[pane] = p
	m.mu.Unlock()
}

// shellAnswered reports whether pane's shell answered magnum (answered):
// the proof is of the shell that answered, so it is gone once the pane's
// server counted a restart since (herdr-core's new core state, whose
// terminals take the old ids from t1 again; Rex's new shells), or once the
// pane's process shows another shell's pid (the T2 review's P3-1). A
// process that cannot be read now leaves the proof to the restarts alone.
func (m *Manager) shellAnswered(ctx context.Context, pane string) bool {
	m.mu.Lock()
	p, ok := m.answered[pane]
	m.mu.Unlock()
	if !ok {
		return false
	}
	r, _ := m.restartsAt(pane)
	same := r.N == p.restart.N && r.At.Equal(p.restart.At)
	if pid := m.shellPID(ctx, pane); same && p.shell > 0 && pid > 0 && pid != p.shell {
		same = false
	}
	if !same {
		m.mu.Lock()
		if m.answered[pane] == p { // not a newer proof noted meanwhile
			delete(m.answered, pane)
		}
		m.mu.Unlock()
	}
	return same
}

// shellPID is the pid of pane's shell, 0 when its process cannot be read.
func (m *Manager) shellPID(ctx context.Context, pane string) int {
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	if err != nil {
		return 0
	}
	return pi.ShellPID
}

// forgetGoneAnswers forgets the shells' answers of the panes snap does not
// list: the proof is of a pane, and a pane that comes back under a gone
// one's id (herdr-core numbers a wiped state's terminals from t1 again) has
// a shell of its own. A pane of a destination that did not answer this look
// loses its proof too, which only brings the hint back.
func (m *Manager) forgetGoneAnswers(snap herdr.Snapshot) {
	listed := make(map[string]bool, len(snap.Panes))
	for _, p := range snap.Panes {
		listed[p.ID] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.answered, func(pane string, _ shellProof) bool { return !listed[pane] })
}

// composerGate holds the start of a Claude agent on a hint backend, whose
// pane's idle is no proof that Claude is ready, until its screen at ref
// shows the composer and no dialog (composerShown, dialogShown), read every
// codexReadyPoll for up to CodexReadyTimeout. A trust dialog or the question
// at the resume of a long session (answerResume) found on the way is answered by the trust fallback (startAfterTrustDialog with gate),
// at most codexReadyAnswers times; after the bound the start goes into that
// fallback once more, as a start herdr timed out does, and then on as
// before (logged). It returns a, or the agent as an answered fallback left
// it. Other kinds never wait here (Codex waits at its first prompt:
// codexPromptReady), nor does herdr, whose start waits for the agent.
func (m *Manager) composerGate(ctx context.Context, prID int64, role Role, kind string, ref paneRef, dir string, gate trustGate, a herdr.AgentInfo) herdr.AgentInfo {
	if kind != KindClaude || m.hintAt(ref.pane) == "" {
		return a
	}
	fallback := func() {
		if b, ok := m.startAfterTrustDialog(ctx, prID, role, kind, ref, dir, gate); ok {
			a = withPane(b, ref.pane)
		}
	}
	answers := 0
	for range int(CodexReadyTimeout / codexReadyPoll) {
		text, err := m.readVisible(ctx, ref)
		_, trust := detectTrustDialog(text)
		_, resume := detectResumeDialog(text)
		switch {
		case err == nil && !dialogShown(text) && composerShown(text):
			return a
		case err == nil && (trust || resume) && answers < codexReadyAnswers:
			answers++
			fallback()
			continue // the answer waited for the agent: read again at once
		}
		if m.sleep(ctx, codexReadyPoll) != nil {
			return a
		}
	}
	m.logf("agents: start %s: its screen showed no composer with no dialog within %s: the trust fallback, then the start goes on",
		ref, CodexReadyTimeout)
	fallback()
	return a
}

// parkedConversation reports whether running agent a carries a
// conversation magnum parked for the PR's role (a parked session's
// session_id): herdr may still list an agent Quit just stopped, and a fresh
// start must not adopt it. An agent that reports no conversation cannot
// tell (false). A failed read of the sessions is the error, never false.
func (m *Manager) parkedConversation(ctx context.Context, prID int64, role string, a herdr.AgentInfo) (bool, error) {
	if a.AgentSession == nil || a.AgentSession.Value == "" {
		return false, nil
	}
	sessions, err := m.d.Store.SessionsByPR(ctx, prID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(sessions, func(s store.Session) bool {
		return s.Role == role && s.State == store.SessionParked && store.Deref(s.SessionID) == a.AgentSession.Value
	}), nil
}

// endedAgentMemory is how long after magnum closed a session an agent herdr
// lists under that session's name counts as that session's (adoptable): a
// Codex judge that never came up was still listed 90 s after its session
// was closed, and gone 13 s later.
const endedAgentMemory = 10 * time.Minute

// adoptable checks that running agent a may serve a role of kind in the PR's
// checkout: it is of that kind (when herdr names one), its pane works in
// checkout (both directories known), and it is no agent of a session magnum
// ended (endedAgent; ended are the role's sessions magnum closed or marked
// lost, now the time of the start): an *endedAgentError then.
func adoptable(snap herdr.Snapshot, a herdr.AgentInfo, kind, checkout string, ended []store.Session, now time.Time) error {
	if a.Agent != "" && a.Agent != kind {
		return fmt.Errorf("pane %s runs a %s agent, the role runs %s", a.PaneID, a.Agent, kind)
	}
	p, ok := paneIndex(snap)[a.PaneID]
	switch {
	case checkout == "":
		return errors.New("the PR's checkout is unknown")
	case !ok || p.Cwd == "":
		return fmt.Errorf("the working directory of pane %s is unknown", a.PaneID)
	case !sameTree(p.Cwd, checkout):
		return fmt.Errorf("pane %s works in %s, not in the PR's checkout %s", a.PaneID, p.Cwd, checkout)
	}
	if s, why, ok := endedAgent(a, ended, now); ok {
		return &endedAgentError{pane: a.PaneID, session: s.ID, why: why}
	}
	return nil
}

// endedAgentError is adoptable's refusal of an agent herdr still lists for
// a session magnum ended.
type endedAgentError struct {
	pane    string
	session int64
	why     string
}

func (e *endedAgentError) Error() string {
	return fmt.Sprintf("herdr still lists in pane %s the agent of session %d, %s", e.pane, e.session, e.why)
}

// endedAgent finds the session of ended (the role's sessions magnum closed
// or marked lost) whose agent a, listed under its name, still is: one magnum
// closed within endedAgentMemory, whatever a carries, or, when a carries no
// conversation id and herdr never saw it come up (status unknown), any of
// them (a launch that never registered: herdr keeps its name for minutes).
// An agent of such a name that is up, or that has a conversation, after
// endedAgentMemory is adoptable as before: a launch the daemon never
// recorded, a conversation herdr restored.
func endedAgent(a herdr.AgentInfo, ended []store.Session, now time.Time) (store.Session, string, bool) {
	if a.Name == "" {
		return store.Session{}, "", false
	}
	conversation := a.AgentSession != nil && a.AgentSession.Value != ""
	up := a.AgentStatus != "" && a.AgentStatus != herdr.StatusUnknown
	for _, s := range ended {
		if store.Deref(s.AgentName) != a.Name {
			continue
		}
		if s.State == store.SessionClosed && s.ClosedAt != nil && now.Sub(*s.ClosedAt) < endedAgentMemory {
			return s, fmt.Sprintf("which magnum closed %s ago", now.Sub(*s.ClosedAt).Round(time.Second)), true
		}
		if !conversation && !up {
			verb := "closed"
			if s.State == store.SessionLost {
				verb = "marked lost"
			}
			return s, "which magnum " + verb + "; the agent never came up and has no conversation", true
		}
	}
	return store.Session{}, "", false
}

// endedSessions are the sessions of the PR's role other than cur that
// magnum closed or marked lost (adoptable weighs an agent herdr lists
// against them).
func (m *Manager) endedSessions(ctx context.Context, prID int64, role string, cur int64) ([]store.Session, error) {
	sessions, err := m.d.Store.SessionsByPR(ctx, prID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sessions, func(s store.Session) bool {
		return s.ID == cur || s.Role != role || s.State != store.SessionClosed && s.State != store.SessionLost
	}), nil
}

func withPane(a herdr.AgentInfo, paneID string) herdr.AgentInfo {
	if a.PaneID == "" {
		a.PaneID = paneID
	}
	return a
}

// markStarted records a running agent of kind on its session row and makes
// it live. An empty name clears agent_name (the agent is addressed by pane
// id). launched is when StartAgent launched the agent (zero for an adopted
// one): it becomes started_at, the start the trust-dialog window and the
// human-activity grace count from. An agent launched here came up, so its
// pane's shell ran the launch line (noteAnswered).
func (m *Manager) markStarted(ctx context.Context, sess store.Session, a herdr.AgentInfo, name, kind, resume string, launched time.Time) error {
	if !launched.IsZero() {
		m.noteAnswered(ctx, a.PaneID)
	}
	now := m.now()
	sid := resume
	if id := reportedID(a.AgentSession); id != "" {
		sid = id
	}
	if sid != "" && !m.keepFormer(ctx, sess, store.Deref(sess.SessionID), sid) { // refusal_read.go: an adopted row's old conversation stays in the reads
		sid = "" // the row keeps its conversation until the move is recorded
	}
	err := m.d.Store.TransitionSession(ctx, sess.ID, liveStates, store.SessionLive, func(u *store.SessionUpdate) {
		u.Set("agent_name", nonEmpty(name))
		u.Set("agent_kind", nonEmpty(kind))
		u.Set("herdr_pane_id", a.PaneID)
		if a.WorkspaceID != "" {
			u.Set("herdr_workspace_id", a.WorkspaceID)
		}
		if a.TabID != "" {
			u.Set("herdr_tab_id", a.TabID)
		}
		if sid != "" {
			u.Set("session_id", sid)
		}
		if resume != "" {
			u.Set("resumed_from", resume)
		}
		u.Set("idle_ticks", 0)
		if a.AgentStatus != "" {
			u.Set("agent_status", string(a.AgentStatus))
			u.Set("agent_status_at", now)
		}
		if !launched.IsZero() {
			u.Set("started_at", launched)
		}
	})
	if err != nil {
		return fmt.Errorf("agents: mark session %d live: %w", sess.ID, err)
	}
	if !launched.IsZero() {
		m.noteLaunch(sess.ID, launched) // its Codex reads hooks.json now (forgetStaleTrustOf)
	}
	m.markedLive(sess.ID, now)
	// A fresh conversation of a kind without name args (codex) starts
	// untitled and would show as "Codex" in herdr until its first turn; the
	// rename command works on an idle fresh thread (probe 21), so type it
	// now. The namer repeats it during the first turn, when codex titles the
	// thread itself. A resumed conversation keeps its name.
	if resume == "" && a.AgentStatus == herdr.StatusIdle && a.PaneID != "" {
		if cur, err := m.d.Store.SessionByID(ctx, sess.ID); err == nil {
			m.nameAgent(ctx, cur, a.PaneID, a.TerminalTitleStripped)
		}
	}
	return nil
}

// Wrapper reports whether the kind's command is a shell wrapper function
// (or alias) that supplies its own flags, per [kinds.<kind>] wrapper:
// "true" and "false" are taken as is, "bypass" is false (bypassWrapper
// removes the function from the pane before the launch); "auto" (or empty)
// probes the login shell (WrapperProbe: `zsh -ic 'whence -w <kind>'` on
// macOS) once per kind and caches the answer. A probe that cannot tell is
// retried next time, and meanwhile counts as a wrapper on macOS (the M0
// finding: the operator's zsh wraps codex) but as none elsewhere: on a
// server a missed wrapper fails loud (Codex refuses a flag given twice, at
// once) while a wrapper wrongly assumed fails silent (the agent runs with
// none of magnum's args). A login shell magnum cannot ask is no wrapper. An
// undeclared kind is an error.
func (m *Manager) Wrapper(ctx context.Context, kind string) (bool, error) {
	k, ok := m.kindSpec(kind)
	if !ok {
		return false, fmt.Errorf("agents: wrapper: unknown agent kind %q", kind)
	}
	switch mode := strings.ToLower(strings.TrimSpace(k.Wrapper)); mode {
	case config.WrapperTrue:
		return true, nil
	case config.WrapperFalse, config.WrapperBypass:
		return false, nil
	case "", config.WrapperAuto:
	default:
		return false, fmt.Errorf("agents: kinds.%s.wrapper = %q: want auto, true or false", kind, k.Wrapper)
	}
	m.mu.Lock()
	v, ok := m.wrapper[kind]
	m.mu.Unlock()
	if ok {
		return v, nil
	}
	shell := execx.LoginShell()
	probe, ok := WrapperProbe(shell, kind)
	if !ok {
		m.logf("agents: the %s wrapper probe: the login shell %s is neither zsh nor bash; no wrapper assumed", kind, shell)
		return false, nil
	}
	res, _ := m.d.Runner.Run(ctx, execx.Cmd{Name: shell, Args: []string{"-ic", probe},
		Timeout: WrapperProbeTimeout, NoTTY: true, Label: "probe " + kind + " wrapper"})
	v, ok = parseWhence(string(res.Stdout), kind)
	if !ok {
		if execx.OnMac() {
			return true, nil
		}
		m.logf("agents: the %s wrapper probe in %s could not tell; no wrapper assumed, asked again at the next launch", kind, shell)
		return false, nil
	}
	m.mu.Lock()
	m.wrapper[kind] = v
	m.mu.Unlock()
	return v, nil
}

// bypassWait is how long bypassWrapper waits for the shell to echo its
// marker back before it types the line again; bypassAttempts is how often.
const (
	bypassWait     = 15 * time.Second
	bypassAttempts = 3
)

// bypassWrapper removes the shell function or alias named like the kind
// from the pane's shell before a launch, for a kind whose wrapper mode is
// "bypass": herdr types the kind's command into that shell, where the
// operator's `codex()` function would add its own flags (a `--search` the
// launch repeats makes Codex exit at once with "cannot be used multiple
// times"). The line ends in an echo of a marker, and the removal counts
// only once the shell printed it: a line typed into a shell still starting
// (rc files, mise hooks) is lost, so it is typed again, bypassAttempts
// times, before the start fails. The shell keeps the removal for the
// pane's life, so running it before every launch and resume is idempotent.
// Any other mode is a no-op.
func (m *Manager) bypassWrapper(ctx context.Context, kind, paneID string) error {
	k, ok := m.kindSpec(kind)
	if !ok || strings.ToLower(strings.TrimSpace(k.Wrapper)) != config.WrapperBypass {
		return nil
	}
	fail := func(err error) error { return fmt.Errorf("bypass the %s wrapper in pane %s: %w", kind, paneID, err) }
	if !kindShellNameRe.MatchString(kind) {
		return fail(fmt.Errorf("%q is no shell command name", kind))
	}
	marker := fmt.Sprintf("magnum-bypass-%s-%d", kind, m.now().UnixNano())
	// The typed line splits the marker (bypass:""…), so only the shell's
	// output matches the anchored pattern, never the terminal's echo of the
	// line itself; it goes after one space (terminal.SpaceFirst), out of the
	// user's history.
	line := terminal.SpaceFirst("unset -f " + kind + " 2>/dev/null; unalias " + kind + ` 2>/dev/null; echo bypass:""` + marker)
	wait := herdr.WaitOutputOptions{Match: `(?m)^bypass:` + regexp.QuoteMeta(marker) + `[ \t]*$`, Regex: true,
		Source: herdr.SourceRecentUnwrapped, Timeout: bypassWait}
	for attempt := 1; ; attempt++ {
		if err := m.d.Herdr.PaneSendKeys(ctx, paneID, "ctrl+u"); err != nil {
			return fail(fmt.Errorf("clear the line: %w", err))
		}
		if err := m.d.Herdr.PaneRun(ctx, paneID, line); err != nil {
			return fail(err)
		}
		_, err := m.d.Herdr.PaneWaitOutput(ctx, paneID, wait)
		if err == nil {
			m.noteAnswered(ctx, paneID)
			break
		}
		if ctx.Err() != nil || !herdr.IsTimeout(err) || attempt >= bypassAttempts {
			return fail(fmt.Errorf("the shell did not echo the removal (attempt %d/%d): %w", attempt, bypassAttempts, mapHerdr(err)))
		}
		m.logf("bypass the %s wrapper in pane %s: no echo within %s (attempt %d/%d), typing it again", kind, paneID, bypassWait, attempt, bypassAttempts)
	}
	if _, err := m.d.Herdr.WaitIdleShell(ctx, paneID, IdleShellTimeout); err != nil {
		if herdr.IsTimeout(err) {
			return fail(fmt.Errorf("%w: %w", ErrBusy, err))
		}
		return fail(err)
	}
	m.logf("bypass: the %s wrapper is out of pane %s", kind, paneID)
	return nil
}

// kindShellNameRe is a kind name bypassWrapper may put on a shell line.
var kindShellNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// WrapperProbe is the line an interactive shell (`<shell> -ic`, which reads
// the rc file a wrapper lives in) answers "<kind>: <type>" to: zsh's `whence -w <kind>`, bash's `type -t`
// in the same shape ("codex: function", "codex: file", "codex: " for
// nothing of the name); ok is false for another shell. The wrapper probe
// and doctor ask it.
func WrapperProbe(shell, kind string) (line string, ok bool) {
	switch filepath.Base(shell) {
	case "zsh":
		return "whence -w " + kind, true
	case "bash":
		q := execx.ShellQuote(kind)
		return `printf '%s: %s\n' ` + q + ` "$(type -t ` + q + `)"`, true
	}
	return "", false
}

// parseWhence reads WrapperProbe's output ("codex: function"); ok is false
// when no line names kind (the shell failed, noisy rc output only).
func parseWhence(out, kind string) (wrapper, ok bool) {
	for line := range strings.SplitSeq(out, "\n") {
		rest, found := strings.CutPrefix(strings.TrimSpace(line), kind+":")
		if !found {
			continue
		}
		switch strings.TrimSpace(rest) {
		case "function", "alias":
			return true, true
		default: // command, builtin, none, ...
			return false, true
		}
	}
	return false, false
}

// RecordSessionID reads the session's pane and stores agent_session.value
// as session_id when herdr reports one (after the first prompt) and it
// differs. It returns the id now known ("" before the first prompt).
func (m *Manager) RecordSessionID(ctx context.Context, s store.Session) (string, error) {
	pane := store.Deref(s.HerdrPaneID)
	if pane == "" {
		return store.Deref(s.SessionID), nil
	}
	p, err := m.d.Herdr.PaneGet(ctx, pane)
	if err != nil {
		return store.Deref(s.SessionID), fmt.Errorf("agents: session id of %s: %w", pane, err)
	}
	id := reportedID(p.AgentSession)
	if id == "" {
		return store.Deref(s.SessionID), nil
	}
	if err := m.setSessionID(ctx, s, id); err != nil {
		return store.Deref(s.SessionID), err
	}
	return id, nil
}

func (m *Manager) setSessionID(ctx context.Context, s store.Session, id string) error {
	if !config.SessionArgOK(id) || id == store.Deref(s.SessionID) {
		return nil // no id, or none a row may hold (reportedID)
	}
	m.herdrSessionID(s, id)
	if !m.keepFormer(ctx, s, store.Deref(s.SessionID), id) { // refusal_read.go: a move keeps the old conversation in the reads
		return fmt.Errorf("agents: record session id %d: %w", s.ID, errFormerUnrecorded)
	}
	if err := m.d.Store.UpdateSession(ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", id) }); err != nil {
		return fmt.Errorf("agents: record session id %d: %w", s.ID, err)
	}
	return nil
}

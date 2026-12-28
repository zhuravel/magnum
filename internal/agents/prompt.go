package agents

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// NewRun inserts a pending run for pr's role (a configured role name or
// alias; the run gets the name): id = NewRunID, target_sha = pr.HeadSHA,
// prev_reviewed_sha = pr.ReviewedSHA, identity = pr.Identity,
// reviewer_login from the identity config, report_path =
// Layout.ReviewDir(...)/<the role's ReportFile> (OwnFindingsFile for the
// judge's own pass, kind store.RunOwnPass), session_id = the role's live
// session when there is one. Create the run first when the prompt must
// quote its id (judge templates), then Submit.
func (m *Manager) NewRun(ctx context.Context, pr store.PR, role Role, kind string, round int) (store.Run, error) {
	spec, ok := m.roleSpec(role)
	if !ok {
		return store.Run{}, fmt.Errorf("agents: new run: unknown role %q", role)
	}
	role = Role(spec.Name)
	repo, err := m.d.Store.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return store.Run{}, fmt.Errorf("agents: new run pr %d: %w", pr.Number, err)
	}
	login := ""
	if id := m.d.Config.IdentityByName(pr.Identity); id != nil {
		login = id.Login
	}
	if round < 1 {
		round = 1
	}
	report := spec.ReportFile()
	if kind == store.RunOwnPass {
		report = OwnFindingsFile
	}
	r := store.Run{
		PRID: pr.ID, Round: round, Role: string(role), Kind: kind, TargetSHA: pr.HeadSHA,
		PrevReviewedSHA: pr.ReviewedSHA, Identity: pr.Identity, ReviewerLogin: login, State: store.RunPending,
		ReportPath: new(filepath.Join(m.d.Layout.ReviewDir(repo.Owner, repo.Name, pr.Number, pr.HeadSHA), report)),
	}
	if s, err := m.d.Store.LiveSessionByPRRole(ctx, pr.ID, string(role)); err == nil {
		r.SessionID = &s.ID
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.Run{}, fmt.Errorf("agents: new run pr %d: %w", pr.Number, err)
	}
	for attempt := 1; ; attempt++ {
		r.ID = NewRunID(m.now())
		created, err := m.d.Store.CreateRun(ctx, r)
		if err == nil {
			return created, nil
		}
		if !errors.Is(err, store.ErrConflict) || attempt == runIDAttempts {
			return store.Run{}, fmt.Errorf("agents: new run pr %d %s: %w", pr.Number, role, err)
		}
	}
}

// runIDAttempts bounds NewRun's retries on an id collision.
const runIDAttempts = 3

// NewRunID is a run id: "r-<UTC yyyymmddThhmmss>-<6 random hex digits>",
// sortable by creation second. The judge's review carries it as its
// magnum:run marker, and a review with the marker posted by another login is
// an identity leak, so the random part keeps outsiders from guessing it.
func NewRunID(now time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return fmt.Sprintf("r-%s-%s", now.UTC().Format("20060102T150405"), hex.EncodeToString(b[:]))
}

// LatestRound is the highest run round of a PR (0 when it has no runs).
func (m *Manager) LatestRound(ctx context.Context, prID int64) (int, error) {
	runs, err := m.d.Store.RunsByPR(ctx, prID)
	if err != nil {
		return 0, fmt.Errorf("agents: rounds of pr %d: %w", prID, err)
	}
	n := 0
	for _, r := range runs {
		n = max(n, r.Round)
	}
	return n, nil
}

// Prompt creates a run of kind (store.RunInitial, RunRereview, RunContinue,
// RunNudge, RunRecovery) in the PR's latest round (1 when none) and submits
// text to the role's live agent (see Submit). It returns the run id, also
// when Submit fails after the run was created; a run refused before sending
// (ErrNoSession, ErrHumanActive, ErrBusy, ErrCodexRefused) is marked
// abandoned. Start a new
// round, or quote the run id in the text, with NewRun + Submit.
func (m *Manager) Prompt(ctx context.Context, pr store.PR, role Role, kind, text string) (string, error) {
	if m.shellRole(role) {
		return "", fmt.Errorf("agents: prompt pr %d %s: %w", pr.Number, role, ErrNotAgent)
	}
	round, err := m.LatestRound(ctx, pr.ID)
	if err != nil {
		return "", err
	}
	run, err := m.NewRun(ctx, pr, role, kind, round)
	if err != nil {
		return "", err
	}
	err = m.Submit(ctx, run, text)
	if errors.Is(err, ErrNoSession) || errors.Is(err, ErrHumanActive) || errors.Is(err, ErrBusy) || errors.Is(err, ErrCodexRefused) {
		// Refused before sending: the run this call created must not linger
		// as pending (it would count as in flight).
		aerr := m.d.Store.TransitionRun(ctx, run.ID, []string{store.RunPending}, store.RunAbandoned, func(u *store.RunUpdate) {
			u.Set("error", err.Error())
			u.Set("ended_at", m.now())
		})
		if aerr != nil && !errors.Is(aerr, store.ErrConflict) {
			m.logErr(ctx, aerr, "agents: abandon run %s: %v", run.ID, aerr)
		}
	}
	return run.ID, err
}

// Submit sends text to the live agent of run's role and records the outcome.
// The run must be pending (a run once submitted is observed, never re-sent:
// store.ErrConflict). It refuses with ErrHumanActive inside
// daemon.human_cooldown after a human typed into the session, and with
// ErrNoSession unless the role's session is live, and it holds a prompt to
// a judge still finishing the turn of its last run until herdr shows the
// agent no longer working (awaitTail; ErrBusy after tailWait), and, on a
// backend whose delivery records decide (Rex, herdr-core), a prompt to a
// session whose last text is not proven yet until it is (awaitDelivery;
// ErrDeliveryOpen after DeliveryWait), and it types nothing into a Codex
// session that holds a refusal (a *RefusedError, ErrCodexRefused: read
// first, and again as the prompt is typed, typeText); each refusal leaves
// the run pending for the caller to retry or abandon (a refused session:
// end the run, never retry). Every send writes its delivery
// record first (agentPrompt): on those backends a record that cannot be
// written types nothing (agent_not_ready); on herdr the record is shadow,
// and its failure is only logged. A role whose
// newest session is lost while a fresh herdr snapshot still shows its agent
// gets that session back live (rebindLost) instead of a refusal. Before
// sending, a session on a limited model switches to a fallback, and one
// magnum switched earlier switches back once its role's model is no longer
// limited (ensureModel). The first prompt of a Codex session (a new or
// resumed one, never prompted) waits until its screen shows the composer
// and no startup dialog for CodexPromptSettle, answering the hooks review
// and the folder access it finds (codexPromptReady); a later prompt to a
// Codex session answers them first. The prompt waits for the agent to
// reach working or blocked (PromptAckTimeout):
//
//   - working: run working (submitted_at, working_seen_at).
//   - blocked after submission: run submitted, ErrBlocked.
//   - herdr agent_blocked (rejected before sending): run failed, ErrBlocked.
//     Within TrustWindow of the session's start and before its first
//     prompt, a first-launch trust dialog on screen is answered first
//     (AnswerTrustDialog) and the prompt re-sent once. Both ErrBlocked
//     come with ErrLoginRequired when the agent waits for its login and
//     not on a dialog (LoggedOut).
//   - agent_prompt_stalled: run submitted with error, ErrStalled. The
//     first prompt of a Codex session is checked first (codexRetry): one
//     a startup dialog ate is sent again once, after the dialog is
//     answered, and one that is lost again fails the run, ErrNotTaken.
//   - timeout, or ctx ending while the prompt was in flight: run submitted
//     with error (the text may have arrived), ErrTimeout or ctx's error.
//   - anything else (herdr unavailable, agent gone): run failed.
//
// Once the prompt was sent, the run and session rows are recorded even when
// ctx ends meanwhile, so a delivered prompt never stays pending.
//
// The session gets last_prompt_at, idle_ticks 0, the acked status and, once
// herdr reports it, session_id. prompt_text is stored redacted. An agent
// named by a rename command (codex) acked as working is named right away
// when its title lacks Title (nameAgent). A shell role refuses with
// ErrNotAgent (see RunShell).
func (m *Manager) Submit(ctx context.Context, run store.Run, text string) error {
	role := Role(run.Role)
	if m.shellRole(role) {
		return fmt.Errorf("agents: submit %s: %w", run.ID, ErrNotAgent)
	}
	if run.State != store.RunPending {
		return fmt.Errorf("agents: submit %s: state %s: %w", run.ID, run.State, store.ErrConflict)
	}
	sess, err := m.submitSession(ctx, run)
	if err != nil {
		return err
	}
	pr, err := m.d.Store.PRByID(ctx, run.PRID)
	if err != nil {
		return fmt.Errorf("agents: submit %s: %w", run.ID, err)
	}
	now := m.now()
	if until := m.d.Config.Daemon.CooldownUntil(pr.HumanActiveAt); now.Before(until) {
		return fmt.Errorf("agents: submit %s: until %s: %w", run.ID, until.Format(time.RFC3339), ErrHumanActive)
	}
	if err := m.awaitTurn(ctx, sess); err != nil {
		return fmt.Errorf("agents: submit %s: %w", run.ID, err) // nothing sent: the run stays pending
	}
	m.ensureModel(ctx, sess)
	// Attach the run to the session before prompting, so Observe never takes
	// the agent's reaction for a human.
	if err := m.d.Store.TransitionRun(ctx, run.ID, []string{store.RunPending}, "", func(u *store.RunUpdate) {
		u.Set("session_id", sess.ID)
		u.Set("prompt_text", execx.Redact(text))
	}); err != nil {
		return fmt.Errorf("agents: submit %s: %w", run.ID, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("agents: submit %s: %w", run.ID, err) // nothing sent: the run stays pending
	}

	// A Codex started with its checkout untrusted opens on its restricted
	// "Folder access", and one started or resumed after its hooks changed
	// shows its hooks review; either would eat the prompt. The first prompt
	// of a Codex session waits for its composer with no startup dialog,
	// answering the dialogs it finds (codexPromptReady); a later one answers
	// what is on screen first (openRestricted, answerHooks).
	codexFirst := false
	ref := paneRef{name: store.Deref(sess.AgentName), pane: store.Deref(sess.HerdrPaneID)}
	if kind := m.sessionKind(sess); kind == KindCodex && sess.LastPromptAt == nil {
		codexFirst = true
		m.codexPromptReady(ctx, run, sess, ref)
	} else if kind == KindCodex {
		if _, err := m.openRestricted(ctx, run.PRID, role, ref); err != nil {
			m.logErr(ctx, err, "agents: submit %s: restricted folder: %v", run.ID, err)
		}
		if _, err := m.answerHooks(ctx, run.PRID, role, kind, ref, store.Deref(sess.Cwd)); err != nil {
			m.logErr(ctx, err, "agents: submit %s: hooks review: %v", run.ID, err)
		}
	}
	wait := &herdr.PromptWait{Until: []herdr.Status{herdr.StatusWorking, herdr.StatusBlocked}, Timeout: PromptAckTimeout}
	info, perr := m.agentPrompt(ctx, sess, run.ID, deliverWhat(run), text, wait)
	if codexFirst && perr != nil && ctx.Err() == nil && herdr.IsCode(perr, herdr.CodeAgentPromptStalled) {
		// herdr did not see Codex take its first prompt: a startup dialog
		// that came after the wait may have eaten it (codexRetry).
		info, perr = m.codexRetry(ctx, run, sess, ref, text, wait, perr)
	}
	if perr != nil && ctx.Err() == nil && herdr.IsCode(perr, herdr.CodeAgentBlocked) && m.trustRetry(ctx, run.ID, sess) {
		// Rejected before sending: answering a first-launch trust dialog
		// makes the one re-send safe.
		info, perr = m.agentPrompt(ctx, sess, run.ID, deliverWhat(run), text, wait)
	}
	if perr != nil && ctx.Err() == nil && herdr.IsCode(perr, codeAgentNotReady) && !terminalStarting(perr) && m.waitRegistered(ctx, sess) {
		// Rejected before sending: herdr had not registered the agent yet (a
		// resumed Claude Code takes a moment to show up as a named agent).
		info, perr = m.agentPrompt(ctx, sess, run.ID, deliverWhat(run), text, wait)
	}
	if perr != nil && ctx.Err() == nil && (herdr.IsCode(perr, codeAgentNotReady) || herdr.IsCode(perr, herdr.CodeAgentNotFound)) {
		// The agent is gone: a CLI that died at its launch said why in the
		// pane, which herdr's code does not carry.
		if line := m.paneError(ctx, store.Deref(sess.HerdrPaneID)); line != "" {
			perr = fmt.Errorf("%w"+paneShows+"%s", perr, line) // PaneErrorOf reads it back
			m.noDaemonDied(ctx, m.sessionKind(sess), line)
		}
	}
	// The prompt may have been delivered: record it whatever ctx does now.
	cut := ctx.Err() != nil // ctx ended while the prompt was in flight
	bctx := context.WithoutCancel(ctx)
	now = m.now()
	if errors.Is(perr, ErrCodexRefused) {
		return fmt.Errorf("agents: submit %s: %w", run.ID, perr) // nothing typed: the run stays pending
	}
	if perr != nil {
		mapped := m.loginBlocked(bctx, sess, mapHerdr(perr))
		state := store.RunFailed
		if errors.Is(mapped, ErrStalled) || errors.Is(mapped, ErrTimeout) || cut && !typedNothing(perr) {
			state = store.RunSubmitted // the text may be in the agent: observe it, never re-send
		}
		if err := m.d.Store.TransitionRun(bctx, run.ID, []string{store.RunPending}, state, func(u *store.RunUpdate) {
			u.Set("error", execx.Redact(perr.Error()))
			if state == store.RunSubmitted {
				u.Set("submitted_at", now)
			} else {
				u.Set("ended_at", now)
			}
		}); err != nil {
			return errors.Join(fmt.Errorf("agents: prompt %s: %w", target(sess), mapped), err)
		}
		if state == store.RunSubmitted {
			m.promptedSession(bctx, sess, herdr.AgentInfo{}, now)
		}
		return fmt.Errorf("agents: prompt %s: %w", target(sess), mapped)
	}

	m.promptedSession(bctx, sess, info, now)
	state := store.RunSubmitted
	if info.AgentStatus == herdr.StatusWorking {
		state = store.RunWorking
	}
	if err := m.d.Store.TransitionRun(bctx, run.ID, []string{store.RunPending}, state, func(u *store.RunUpdate) {
		u.Set("submitted_at", now)
		if state == store.RunWorking {
			u.Set("working_seen_at", now)
		}
	}); err != nil {
		return fmt.Errorf("agents: submit %s: %w", run.ID, err)
	}
	if state == store.RunWorking {
		pane := info.PaneID
		if pane == "" {
			pane = store.Deref(sess.HerdrPaneID)
		}
		m.nameAgent(ctx, sess, pane, terminalTitle(info, herdr.Pane{}))
	}
	if m.ackBlocked(ctx, sess, info) {
		return fmt.Errorf("agents: prompt %s: acked as blocked: %w", target(sess), m.loginBlocked(bctx, sess, ErrBlocked))
	}
	return nil
}

// ackBlocked reports whether an agent whose prompt was acked (info) waits
// at a dialog: never when the ack says another status; on herdr by herdr's
// word, on a hint backend only when the screen shows one (blockedLook);
// there the composer with no dialog is no block, and the observe pass
// follows the run.
func (m *Manager) ackBlocked(ctx context.Context, sess store.Session, info herdr.AgentInfo) bool {
	switch {
	case info.AgentStatus != herdr.StatusBlocked:
		return false
	case m.hintOf(sess) == "":
		return true
	}
	ref := paneRef{name: store.Deref(sess.AgentName), pane: cmp.Or(info.PaneID, store.Deref(sess.HerdrPaneID))}
	blocked, _ := m.blockedLook(ctx, ref, true)
	return blocked
}

// deliverWhat is what a delivery record calls run's prompt: a continuation
// for a run of kind continue, else a prompt.
func deliverWhat(run store.Run) string {
	if run.Kind == store.RunContinue {
		return store.DeliverContinue
	}
	return store.DeliverPrompt
}

// awaitTurn holds a prompt until session s may take it: the turn of its
// judge's last run ended (awaitTail), and, where the delivery records
// decide, the last text typed to it is proven (awaitDelivery).
func (m *Manager) awaitTurn(ctx context.Context, s store.Session) error {
	if err := m.awaitTail(ctx, s); err != nil {
		return err
	}
	return m.awaitDelivery(ctx, s)
}

// awaitTail holds a prompt to a judge whose agent is still finishing the
// turn of its last run (turnTail): it asks herdr (PaneGet) every tailPoll
// until the agent no longer works, so nothing is typed into that turn, and
// refuses with ErrBusy after tailWait. An agent idle, blocked or gone goes
// on to the prompt, which finds out the rest.
func (m *Manager) awaitTail(ctx context.Context, s store.Session) error {
	if !m.turnTail(ctx, s) {
		return nil
	}
	pane := store.Deref(s.HerdrPaneID)
	for poll := 0; ; poll++ {
		p, err := m.d.Herdr.PaneGet(ctx, pane)
		if err != nil || p.AgentStatus != herdr.StatusWorking {
			return nil
		}
		if time.Duration(poll)*tailPoll >= tailWait {
			return fmt.Errorf("%s still finishes its last turn after %s: %w", s.Role, tailWait, ErrBusy)
		}
		if err := m.sleep(ctx, tailPoll); err != nil {
			return err
		}
	}
}

// promptedSession records a prompt on the session row (best effort: the run
// row is the authority; a failure is logged).
func (m *Manager) promptedSession(ctx context.Context, sess store.Session, info herdr.AgentInfo, now time.Time) {
	move := reportedID(info.AgentSession)
	if move != "" && !m.keepFormer(ctx, sess, store.Deref(sess.SessionID), move) { // refusal_read.go: a move keeps the old conversation in the reads
		move = "" // the row keeps its conversation until the move is recorded
	}
	err := m.d.Store.UpdateSession(ctx, sess.ID, func(u *store.SessionUpdate) {
		u.Set("last_prompt_at", now)
		u.Set("idle_ticks", 0)
		if info.AgentStatus != "" {
			u.Set("agent_status", string(info.AgentStatus))
			u.Set("agent_status_at", now)
		}
		if move != "" && move != store.Deref(sess.SessionID) {
			u.Set("session_id", move)
		}
	})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		m.logErr(ctx, err, "agents: record the prompt on the %s session %d: %v", sess.Role, sess.ID, err)
	}
}

// ShellStatusUnknown is RunShell's status when the done marker carried no
// exit status (a full-line template that echoes the bare marker).
const ShellStatusUnknown = -1

// RunShell types line (see ShellLine) into the pane of a shell role and
// blocks until the done marker (DoneMarker(runID)) appears on a line of its
// own, optionally followed by the command's exit status, or timeout
// (ErrTimeout). It returns that status (ShellStatusUnknown without one).
// The pane must be an idle shell (readyShell): one an earlier run of the
// role still holds is stopped at once (StopShell's steps), and one
// something else keeps busy past IdleShellTimeout is left for a new pane
// with the session's environment, where the line runs (ErrBusy without
// one). Like Submit it refuses
// with ErrHumanActive inside daemon.human_cooldown after a human typed into
// the PR's panes. The shell's line editor is cleared (ctrl+u) first, so text
// a human left there never joins the command, and the line goes after one
// space (terminal.SpaceFirst), so a shell with HIST_IGNORE_SPACE keeps it
// out of the user's history. The match is a line-anchored regex on
// unwrapped output, so the echoed command line itself never matches. The
// role's session (agent_kind "shell") becomes live with
// last_prompt_at; the run row is the caller's. An agent role is refused with
// an error.
func (m *Manager) RunShell(ctx context.Context, pr store.PR, role config.Role, paneID, line, marker string, timeout time.Duration) (int, error) {
	fail := func(err error) (int, error) {
		return ShellStatusUnknown, fmt.Errorf("agents: run %s pr %d: %w", role.Name, pr.Number, err)
	}
	if !role.IsShell() {
		return fail(fmt.Errorf("not a shell role (kind %q)", role.Kind))
	}
	if marker == "" {
		return fail(errors.New("empty marker"))
	}
	if err := m.codexWork(ctx, role.AgentKind(), pr.ID, nil, ""); err != nil { // gate.go: a shell role whose tool is Codex runs Codex on the PR
		return fail(err)
	}
	if cur, err := m.d.Store.PRByID(ctx, pr.ID); err == nil {
		if until := m.d.Config.Daemon.CooldownUntil(cur.HumanActiveAt); m.now().Before(until) {
			return fail(fmt.Errorf("until %s: %w", until.Format(time.RFC3339), ErrHumanActive))
		}
	}
	paneID, err := m.readyShell(ctx, pr, role, paneID, strings.TrimPrefix(marker, donePrefix))
	if err != nil {
		return fail(err)
	}
	if err := m.d.Herdr.PaneSendKeys(ctx, paneID, "ctrl+u"); err != nil {
		return fail(fmt.Errorf("clear the line of pane %s: %w", paneID, err))
	}
	runID := strings.TrimPrefix(marker, donePrefix)
	m.markLaunched(runID, lineTagged(line, runID)) // a run that failed may have typed it
	if err := m.d.Herdr.PaneRun(ctx, paneID, terminal.SpaceFirst(line)); err != nil {
		return fail(err)
	}
	if s, err := m.d.Store.LiveSessionByPRRole(ctx, pr.ID, role.Name); err == nil && store.Deref(s.HerdrPaneID) == paneID {
		err := m.d.Store.TransitionSession(ctx, s.ID, liveStates, store.SessionLive, func(u *store.SessionUpdate) {
			u.Set("last_prompt_at", m.now())
		})
		if err != nil && !errors.Is(err, store.ErrConflict) {
			m.logErr(ctx, err, "agents: record the run on the %s session %d: %v", role.Name, s.ID, err)
		}
	}
	match, err := m.d.Herdr.PaneWaitOutput(ctx, paneID, herdr.WaitOutputOptions{
		Match:   `(?m)^` + regexp.QuoteMeta(marker) + `(?:[ \t]+\d+)?[ \t]*$`,
		Regex:   true,
		Source:  herdr.SourceRecentUnwrapped,
		Timeout: timeout,
	})
	if err != nil {
		return fail(fmt.Errorf("wait for %s: %w", marker, mapHerdr(err)))
	}
	m.shellDone(runID) // its command ended
	return doneStatus(match.MatchedLine, marker), nil
}

// doneStatus reads the exit status from a done-marker line ("<marker> 1").
func doneStatus(line, marker string) int {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), marker)
	if !ok {
		return ShellStatusUnknown
	}
	n, err := strconv.Atoi(strings.TrimSpace(rest))
	if err != nil {
		return ShellStatusUnknown
	}
	return n
}

// submitSession is the live agent session Submit types run's prompt into
// (a lost one rebound first, rebindLost): ErrNoSession when the role has
// none, ErrNotAgent when it runs no agent, and a *RefusedError when it is
// a Codex session whose work holds a refusal (the gate: codexWork), and an
// error of ErrRefusalUnknown when that read cannot tell. Each leaves the run
// pending, with nothing sent and no /model switch.
func (m *Manager) submitSession(ctx context.Context, run store.Run) (store.Session, error) {
	sess, err := m.d.Store.LiveSessionByPRRole(ctx, run.PRID, run.Role)
	if errors.Is(err, store.ErrNotFound) {
		if s, ok := m.rebindLost(ctx, run.PRID, run.Role); ok {
			sess, err = s, nil
		}
	}
	if errors.Is(err, store.ErrNotFound) || (err == nil && sess.State != store.SessionLive) {
		return sess, fmt.Errorf("agents: submit %s: pr %d %s: %w", run.ID, run.PRID, Role(run.Role), ErrNoSession)
	}
	if err != nil {
		return sess, fmt.Errorf("agents: submit %s: %w", run.ID, err)
	}
	if !m.isAgentSession(sess) {
		return sess, fmt.Errorf("agents: submit %s: %w", run.ID, ErrNotAgent)
	}
	if err := m.codexWork(ctx, m.sessionKind(sess), sess.PRID, &sess, ""); err != nil {
		return sess, fmt.Errorf("agents: submit %s: %s: %w", run.ID, sess.Role, err)
	}
	return sess, nil
}

// rebindLost makes the role's newest session live again when it is lost but
// a fresh herdr snapshot still shows its agent (an observe tick judged it
// from a snapshot that predated the agent). It reports the session row
// after the rebind; false when there is nothing to rebind.
func (m *Manager) rebindLost(ctx context.Context, prID int64, role string) (store.Session, bool) {
	sessions, err := m.d.Store.SessionsByPR(ctx, prID)
	if err != nil {
		return store.Session{}, false
	}
	s, ok := latest(sessions, Role(role), func(store.Session) bool { return true })
	if !ok || s.State != store.SessionLost || !m.isAgentSession(s) {
		return store.Session{}, false
	}
	snap, err := m.d.Herdr.Snapshot(ctx)
	if err != nil {
		return store.Session{}, false
	}
	a, found := findAgent(snap, s)
	if !found || len(unlistedOn(snap, a.PaneID, store.Deref(s.HerdrPaneID))) > 0 { // a stale view's agent is no news
		return store.Session{}, false
	}
	now := m.now()
	err = m.d.Store.TransitionSession(ctx, s.ID, []string{store.SessionLost}, store.SessionLive, func(u *store.SessionUpdate) {
		if a.PaneID != "" {
			u.Set("herdr_pane_id", a.PaneID)
		}
		if a.AgentStatus != "" {
			u.Set("agent_status", string(a.AgentStatus))
			u.Set("agent_status_at", now)
		}
		u.Set("idle_ticks", 0)
	})
	if err != nil {
		m.logErr(ctx, err, "agents: rebind %s session %d: %v", role, s.ID, err)
		return store.Session{}, false
	}
	m.markedLive(s.ID, now)
	m.event(ctx, m.prSubject(ctx, prID), "info", EventRebound,
		fmt.Sprintf("%s session %d was lost but its agent is present: live again", role, s.ID),
		map[string]any{"session": s.ID, "role": role, "agent": a.Name, "pane": a.PaneID})
	fresh, err := m.d.Store.SessionByID(ctx, s.ID)
	if err != nil {
		return store.Session{}, false
	}
	return fresh, true
}

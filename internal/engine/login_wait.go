package engine

// A lost login is a wait (DECISIONS "A lost login is a wait: no dialog, no
// failed round"). On 2026-12-24 a kind's login was lost for an hour. One
// judge of it refused its next prompt, blocked for that login: its round
// ended blocked, the stale-agent look and two retries raised the PR to
// needs_attention, its status comment said that the review failed, and the
// restart the changed login brought waited for ever for an agent it took to
// be on a dialog. An agent on its login error (agents.Manager.LoggedOut) is
// on no dialog:
//   - it does not count as an agent of its PR at work or on a dialog
//     (observe, planStale, restartBlocked, planPark, the reboot drain);
//   - once its kind is paused for no login, it restarts, whatever brought
//     the login back (restartLoggedOut on each tick for one its pane shows
//     blocked, restartAfterLogin at the pause's end for one at rest too),
//     the hard way when it does not go as an idle agent does
//     (quitLoggedOut);
//   - a PR a round left in needs_attention only for it goes back in line
//     then (requeueLoginBlocked; an agent_busy one through endStale).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	// restartLoginBack is why a session on its login error restarts
	// (restartMark.Why).
	restartLoginBack = "it sat on a login error, and the login is back"

	// eventLoginBack is recorded (info) under a PR that went back in line
	// because only a lost login had parked it (requeueLoginBlocked; data to,
	// kind). eventRestartForced is recorded (warn) under the PR of a session
	// on its login error that quit only the hard way (quitLoggedOut; data
	// role, session, draft).
	eventLoginBack     = "pr.login_back"
	eventRestartForced = "agent.restart_forced"

	// loginBlock is how the refusal of a prompt says that its agent is
	// blocked for its login (herdrshim's agent_blocked).
	loginBlock = "is blocked (" + herdr.BlockAuth + ")"

	// loginWaitWords is what the status comment of a PR that waits for a
	// login says (waitsForLogin): fixed words, no account and no CLI.
	loginWaitWords = "waits for the reviewer's login; it runs by itself once the login is back"
)

// LoginPaused reports whether agent kind is paused for a lost login
// (Runner.LoginPaused), until a login check lifts the pause (health).
func (e *Engine) LoginPaused(ctx context.Context, kind string) bool {
	p, ok := e.toolPause(ctx, kind)
	return ok && p.Reason == string(agents.HealthLoginRequired)
}

// onLoginError reports whether live session s, which its row shows blocked,
// is so for its lost login (Agents.LoggedOut reads its pane now): false for
// any other status, with no read, and for a pane that cannot be read, which
// stays a dialog.
func (e *Engine) onLoginError(ctx context.Context, s store.Session) bool {
	return herdr.Status(deref(s.AgentStatus)) == herdr.StatusBlocked && e.sitsOnLogin(ctx, s)
}

// sitsOnLogin is onLoginError of a session at rest too.
func (e *Engine) sitsOnLogin(ctx context.Context, s store.Session) bool {
	if e.d.Agents == nil || s.State != store.SessionLive {
		return false
	}
	out, err := e.d.Agents.LoggedOut(ctx, s)
	if err != nil {
		e.log.Debug("is a session logged out", "session", s.ID, "err", err)
	}
	return err == nil && out
}

// atWork reports whether session s's agent works or waits on a dialog, as
// its row says; one on its login error does neither.
func (e *Engine) atWork(ctx context.Context, s store.Session) bool {
	switch herdr.Status(deref(s.AgentStatus)) {
	case herdr.StatusWorking:
		return true
	case herdr.StatusBlocked:
		return !e.onLoginError(ctx, s)
	}
	return false
}

// sessionKind is the agent kind session s runs: its recorded one, else its
// role's.
func (e *Engine) sessionKind(s store.Session) string {
	if k := deref(s.AgentKind); k != "" {
		return k
	}
	if r, ok := e.cfg.RoleByNameOrAlias(nil, s.Role); ok {
		return r.AgentKind()
	}
	return ""
}

// restartLoggedOut marks for a restart, on each tick before
// restartSessions, every session the tick found blocked on its login error
// (ts.loggedOut) whose kind is paused for no login: the login is back, or
// was never gone for a new process. It covers a pause that ended while the
// daemon was down, and an agent whose round ended long ago. A PR a round or
// job holds and a pinned one are left alone.
func (e *Engine) restartLoggedOut(ctx context.Context, ts tickState) {
	if e.d.DryRun {
		return
	}
	for prID, ss := range ts.loggedOut {
		if e.roundActive(prID) {
			continue
		}
		if pinned, err := prPinned(ctx, e.st, prID); err != nil || pinned {
			continue
		}
		e.markLoginBack(ctx, slices.DeleteFunc(slices.Clone(ss), func(s store.Session) bool { return e.LoginPaused(ctx, e.sessionKind(s)) }))
	}
}

// restartAfterLogin marks for a restart, as the login pause of kind ends,
// every live session of it that sits on its login error, blocked or at
// rest: the process may keep the lost login, whether the account changed or
// not. Pinned PRs' sessions stay (RestartableSessions).
func (e *Engine) restartAfterLogin(ctx context.Context, kind string) {
	if e.d.Agents == nil || e.d.DryRun {
		return
	}
	sessions, _, err := RestartableSessions(ctx, e.st, e.cfg, kind, 0)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "the login is back: live sessions", "tool", kind)
		return
	}
	e.markLoginBack(ctx, slices.DeleteFunc(sessions, func(s store.Session) bool { return !e.sitsOnLogin(ctx, s) }))
}

// markLoginBack marks sessions for a restart now that their login is back;
// a PR it marks one of anew forgets its earlier failed parks, whose wait is
// not this restart's.
func (e *Engine) markLoginBack(ctx context.Context, sessions []store.Session) {
	added := e.markRestart(ctx, sessions, restartLoginBack)
	for _, s := range sessions {
		if slices.Contains(added, s.ID) {
			e.parkWorked(s.PRID)
		}
	}
}

// loginGate is why pr, some of whose agents sit on their login error
// (sessions), waits: a restart that cannot come while the PR is pinned (the
// zero gate when none sits there, or its kind's pause is what holds the
// round). Without it a round would prompt that agent, refuse and pause the
// kind again each minute.
func (e *Engine) loginGate(ctx context.Context, sessions []store.Session) gate {
	for _, s := range sessions {
		if !e.LoginPaused(ctx, e.sessionKind(s)) {
			return otherGate(s.Role + " sits on its login error and must restart first")
		}
	}
	return gate{}
}

// quitLoggedOut goes on where the early park of sessions failed with err,
// for those of them on their login error: such an agent never leaves by
// itself. Each is quit again and then the hard way (Agents.QuitOrForce), a
// composer's text cleared only once it stayed, and saved to the PR's drafts
// folder first, as before a checkout moves (reload_quit.go); one whose
// screen shows no composer to press a key in (a login menu) is quit hard,
// its pane closed, once that lasted reloadQuitHardAfter. It returns the
// sessions it quit, and err or its own failures for the others. The
// caller's checks hold: no round, no pin, no person active in the panes.
func (e *Engine) quitLoggedOut(ctx context.Context, pr store.PR, sessions []store.Session, err error) ([]store.Session, error) {
	if ctx.Err() != nil || backendDown(err) {
		return nil, err
	}
	var quit []store.Session
	var errs []error
	other := false // err is of a session not on its login error
	for _, s := range sessions {
		if !e.sitsOnLogin(ctx, s) {
			other = true
			continue
		}
		if qerr := e.forceLoggedOut(ctx, pr, s); qerr != nil {
			errs = append(errs, qerr)
			continue
		}
		quit = append(quit, s)
	}
	if other {
		errs = append(errs, err)
	}
	return quit, errors.Join(errs...)
}

// forceLoggedOut quits session s of pr, on its login error, as
// quitLoggedOut says.
func (e *Engine) forceLoggedOut(ctx context.Context, pr store.PR, s store.Session) error {
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return err
	}
	now := e.now()
	w := e.loginQuit(s.ID, now)
	out, err := e.d.Agents.QuitOrForce(ctx, s, func(qerr error) (agents.ForceTerms, bool) {
		terms := agents.ForceTerms{DraftDir: e.d.Layout.PRDrafts(repo.Owner, repo.Name, pr.Number)}
		if backendDown(qerr) {
			return terms, false
		}
		look, isLook := errors.AsType[*agents.QuitLookError](qerr)
		if !isLook {
			return terms, agentStayed(qerr)
		}
		if look.Cause == agents.LookComposer {
			w.composer(look.Digest, true, now)
			w.note(reloadRefused, now)
			if composerStayed(w, now, e.cfg.Daemon.HumanCooldown.Duration) {
				terms.Composer = w.Composer
				return terms, true
			}
			return terms, false
		}
		return terms, look.Cause == agents.LookUnproven
	})
	forced := out.Forced
	if look, ok := errors.AsType[*agents.QuitLookError](err); ok && look.Cause == agents.LookComposer && look.Digest == "" &&
		w.Tries > 1 && now.Sub(w.Since) >= reloadQuitHardAfter {
		forced, err = true, e.d.Agents.QuitHard(ctx, s)
	}
	if err != nil {
		e.saveLoginQuit(s.ID, w)
		return err
	}
	e.forgetLoginQuit(s.ID)
	if forced {
		msg := s.Role + " sat on its login error and did not leave as an idle agent does: quit the hard way"
		if out.Draft != "" {
			msg += "; what its composer held is saved in " + out.Draft
		}
		e.event(ctx, "warn", prSubject(repo, pr.Number), eventRestartForced, msg,
			map[string]any{"role": s.Role, "session": s.ID, "draft": out.Draft})
	}
	return nil
}

// loginQuit is the wait of session id's quit (forceLoggedOut), a new one
// begun at now when there is none. It lives in memory: after a daemon's
// restart a composer's text waits again.
func (e *Engine) loginQuit(id int64, now time.Time) reloadWait {
	e.restartMu.Lock()
	defer e.restartMu.Unlock()
	if w, ok := e.loginQuits[id]; ok {
		return w
	}
	return reloadWait{Session: id, Begun: now}
}

func (e *Engine) saveLoginQuit(id int64, w reloadWait) {
	e.restartMu.Lock()
	defer e.restartMu.Unlock()
	if e.loginQuits == nil {
		e.loginQuits = map[int64]reloadWait{}
	}
	e.loginQuits[id] = w
}

func (e *Engine) forgetLoginQuit(id int64) {
	e.restartMu.Lock()
	defer e.restartMu.Unlock()
	delete(e.loginQuits, id)
}

// loginBlocked reports whether pr sits in needs_attention only because its
// round ended blocked on a lost login: the round's own word (the kind
// blocked, an agent's refusal, not a blocker the judge wrote) with the
// refusal saying the login, or its judge's session on its login error now.
// kind is the judge's agent kind.
func (e *Engine) loginBlocked(ctx context.Context, pr store.PR) (kind string, ok bool) {
	if pr.State != store.PRNeedsAttention || !strings.Contains(deref(pr.LastError), agents.ErrBlocked.Error()) {
		return "", false
	}
	if why, _ := e.getKV(ctx, KVPRAttention(pr.ID)); why != pipeline.OutcomeBlocked {
		return "", false
	}
	judge := e.judgeOf(ctx, pr.ID)
	if r, found := e.cfg.RoleByNameOrAlias(nil, judge); found {
		kind = r.AgentKind()
	}
	if strings.Contains(deref(pr.LastError), loginBlock) {
		return kind, true
	}
	s, err := e.st.LiveSessionByPRRole(ctx, pr.ID, judge)
	return kind, err == nil && e.onLoginError(ctx, s)
}

// requeueLoginBlocked puts back in line, at each health check (the first
// tick's after a start included), every open PR that only a lost login
// keeps in needs_attention (loginBlocked), once its judge's kind is paused
// for no login: back where it waits for a round, its attempts as they are,
// not forced, with one pr.login_back event. A PR with a Codex flag, a muted
// one and one its watch no longer accepts stay.
func (e *Engine) requeueLoginBlocked(ctx context.Context) {
	if e.d.DryRun {
		return
	}
	prs, err := e.st.ListPRs(ctx, store.PRFilter{States: []string{store.PRNeedsAttention}})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the PRs a lost login parked")
		return
	}
	now := e.now()
	for _, pr := range prs {
		if pr.GHState != store.GHOpen || pr.Muted || e.roundActive(pr.ID) {
			continue
		}
		kind, ok := e.loginBlocked(ctx, pr)
		if !ok || e.LoginPaused(ctx, kind) {
			continue
		}
		if _, flagged := e.codexFlag(ctx, pr.ID); flagged {
			continue
		}
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			continue
		}
		w := e.cfg.WatchFor(repo.FullName())
		if w == nil || !e.classify(ctx, *w, pr, now).Eligible {
			continue
		}
		to, err := e.requeueParked(ctx, pr, *w, now, pr.Attempts)
		if err != nil {
			e.log.Info("put a PR back in line after a lost login: the PR moved on", "pr", pr.ID, "err", err)
			continue
		}
		e.event(ctx, "info", prSubject(repo, pr.Number), eventLoginBack,
			fmt.Sprintf("back in line: its round ended only because the login of %s was gone, and it is back (%s → %s)", kind, store.PRNeedsAttention, to),
			map[string]any{"to": to, "kind": kind})
	}
}

// waitsForLogin reports whether pr's review waits for a login and nothing
// else, for its status comment: a round paused for it (PRPaused), a PR in
// line behind the pause of a kind its round runs (w, its wait), or one an
// older round left blocked on it (loginBlocked).
func (e *Engine) waitsForLogin(ctx context.Context, pr store.PR, w Wait) bool {
	switch pr.State {
	case store.PRPaused:
		return strings.HasPrefix(deref(pr.LastError), pipeline.OutcomeLoginRequired+":")
	case store.PRQueued, store.PRRereviewPending:
		return w.Reason == WaitKind && e.LoginPaused(ctx, w.Subject)
	}
	_, ok := e.loginBlocked(ctx, pr)
	return ok
}

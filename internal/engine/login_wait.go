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
//     (observe, planStale), and a reboot's drain names it for what it is;
//   - once its login is back, one at rest restarts as an idle agent does
//     (restartAfterLogin), and a blocked one, which leaves by no key, is
//     replaced once, on proof (login_repair.go);
//   - a PR a round left in needs_attention only for it goes back in line
//     then (requeueLoginBlocked; an agent_busy one through endStale).
//
// Every wait here has an owner and an end. A review that waits for a login
// (reviewWaitsForLogin) is held by its kind's login pause, and by nothing
// of its own: it goes on once a login check ends that pause (health; after
// loginStampHold also with the login file unchanged), once you end it
// (`magnum resume --tool`), and never when the PR closes first, which takes
// it out of line as it does any waiting PR (poll).

import (
	"context"
	"encoding/json"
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
	// kind).
	eventLoginBack = "pr.login_back"

	// loginBlock is how the refusal of a prompt says that its agent is
	// blocked for its login (herdrshim's agent_blocked).
	loginBlock = "is blocked (" + herdr.BlockAuth + ")"

	// loginWaitWords is what the status comment of a PR that waits for a
	// login says (reviewWaitsForLogin): fixed words, no account and no CLI.
	loginWaitWords = "waits for the reviewer's login; it runs by itself once the login is back"

	// loginRestartWords is what it says once the login is back while an
	// agent of the PR still sits on its login error, until magnum replaced
	// it or the person did who was asked (loginRestartDue).
	loginRestartWords = "waits for a restart of the reviewer, which lost its login"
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

// restartAfterLogin marks for a restart, as the login pause of kind ends,
// every live session of it at rest that sits on its login error: the
// process may keep the lost login, whether the account changed or not. One
// blocked there takes no key, so it is login_repair.go's. Pinned PRs'
// sessions stay (RestartableSessions).
func (e *Engine) restartAfterLogin(ctx context.Context, kind string) {
	if e.d.Agents == nil || e.d.DryRun {
		return
	}
	sessions, _, err := RestartableSessions(ctx, e.st, e.cfg, kind, 0)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "the login is back: live sessions", "tool", kind)
		return
	}
	sessions = slices.DeleteFunc(sessions, func(s store.Session) bool {
		return herdr.Status(deref(s.AgentStatus)) == herdr.StatusBlocked || !e.sitsOnLogin(ctx, s)
	})
	added := e.markRestart(ctx, sessions, restartLoginBack)
	for _, s := range sessions {
		if slices.Contains(added, s.ID) {
			e.parkWorked(s.PRID) // its earlier failed parks' wait is not this restart's
		}
	}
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

// reviewWaitsForLogin reports whether pr's review waits for a login and
// nothing else: a round paused for it (PRPaused) while its judge's kind
// still is (after that something else holds it, as a pin does), a PR in line behind the
// login pause of a kind its round runs (its wait, KVPRWait), or one an
// older round left blocked on it (loginBlocked). It is the one place that
// says so; the status comment reads it.
func (e *Engine) reviewWaitsForLogin(ctx context.Context, pr store.PR) bool {
	switch pr.State {
	case store.PRPaused:
		judge, ok := e.cfg.RoleByNameOrAlias(nil, e.judgeOf(ctx, pr.ID))
		return pausedForLogin(pr) && ok && e.LoginPaused(ctx, judge.AgentKind())
	case store.PRQueued, store.PRRereviewPending:
		raw, _ := e.getKV(ctx, KVPRWait(pr.ID))
		w, ok := ParseWait(raw)
		return ok && w.Reason == WaitKind && e.LoginPaused(ctx, w.Subject)
	}
	_, ok := e.loginBlocked(ctx, pr)
	return ok
}

// loginRestartDue reports whether pr's review waits for the end of an agent
// that sits on its login error (login_repair.go): its round is paused, or
// the incident raised the PR. The status comment says so
// (loginRestartWords), and not that the review failed or is under way.
func (e *Engine) loginRestartDue(ctx context.Context, pr store.PR) bool {
	return (pr.State == store.PRPaused || e.loginRaised(ctx, pr)) &&
		slices.ContainsFunc(e.loginIncidents(ctx), func(in loginIncident) bool { return in.PR == pr.ID })
}

// pausedHeld reports whether pr's paused round waits for its slot, pinned or
// held, as its last dispatch said: no part of it is under way.
func (e *Engine) pausedHeld(ctx context.Context, pr store.PR) bool {
	raw, _ := e.getKV(ctx, kvPRGateReason(pr.ID))
	var c gateCode
	return pr.State == store.PRPaused && json.Unmarshal([]byte(raw), &c) == nil && (c.Reason == WaitPinned || c.Reason == WaitSlot)
}

// statusLoginWait writes into v what the status comment says of pr while its
// paused round, or the incident or the old block that raised it, waits for a
// login (loginWaitWords), for the end of an agent stuck on its login error
// (loginRestartWords) or, paused, for its slot: a review to come, neither
// failed nor under way. false for every other PR, a muted one's included,
// with v untouched.
func (e *Engine) statusLoginWait(ctx context.Context, pr store.PR, v *statusView, last store.ReviewSummary, now time.Time) bool {
	paused := pr.State == store.PRPaused
	if !paused && pr.State != store.PRNeedsAttention || pr.Muted && !(paused && pr.Forced) {
		return false
	}
	switch {
	case e.reviewWaitsForLogin(ctx, pr):
		v.wait = loginWaitWords
	case e.loginRestartDue(ctx, pr):
		v.wait = loginRestartWords
	case e.pausedHeld(ctx, pr):
		v.wait = statusWaitWords(Wait{Reason: WaitOther}, now)
	default:
		return false
	}
	v.stage = statusScheduled
	e.statusEarlier(ctx, pr, v, last)
	v.asked = paused && pr.IsDraft && e.reviewAsked(ctx, pr)
	return true
}

// pausedForLogin reports whether pr's round paused for a lost login.
func pausedForLogin(pr store.PR) bool {
	return pr.State == store.PRPaused && strings.HasPrefix(deref(pr.LastError), pipeline.OutcomeLoginRequired+":")
}

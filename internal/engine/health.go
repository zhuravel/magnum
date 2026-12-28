package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// Pause timing.
const (
	loginRecheck = 60 * time.Second // logged-out CLI: preflight again after this
	// loginStampHold caps how long a proven login pause holds on an
	// unchanged login file while the login check passes: a login pattern
	// that matched a failed run's own output (a 401 in a reviewer's stdout
	// on a PR about authentication) costs one wasted run every 2h, not the
	// kind for good.
	loginStampHold    = 2 * time.Hour
	usageFallback     = time.Hour // usage limit without a parsed reset: 1h, doubling
	usageFallbackMax  = 8 * time.Hour
	attentionWindow   = 30 * time.Minute // dedupe window of attention toasts
	identityToastSpan = 6 * time.Hour
)

// tickState is what one tick learned from herdr.
type tickState struct {
	herdrUp      bool
	snap         herdr.Snapshot
	workingCodex int
	busyPR       map[int64]bool // a live agent of the PR is working or blocked on a dialog
	// busy are those live sessions, by PR (busy_stale.go).
	busy map[int64][]store.Session
	// loggedOut are the live sessions blocked on their login error, by PR:
	// they wait for a login, at work on nothing (login_wait.go).
	loggedOut map[int64][]store.Session
}

// observe takes the tick's herdr snapshot and feeds agents.ObserveSnapshotAt
// with the time it was taken (the completion signal rounds poll the store
// for; a session started after the snapshot is not judged lost from it),
// under the observe lock the observe clock's passes take too
// (lockObserve). A snapshot that finds the bound place gone (herdr-core's
// core in a new state) has the daemon ask at once whether it is
// (checkGone).
func (e *Engine) observe(ctx context.Context) tickState {
	ts := tickState{busyPR: map[int64]bool{}, busy: map[int64][]store.Session{}, loggedOut: map[int64][]store.Session{}}
	if e.d.Herdr == nil {
		return ts
	}
	snap, err := e.observePass(ctx)
	e.checkGone(ctx, err) // pane_move.go
	e.noteHerdr(ctx, err)
	if err != nil {
		return ts
	}
	ts.herdrUp, ts.snap = true, snap
	ts.workingCodex = agents.CountWorking(snap.Agents, agents.KindCodex) + e.yoursWorkingCodex(ctx)
	if live, err := e.st.LiveSessions(ctx); err == nil {
		for _, s := range live {
			switch herdr.Status(deref(s.AgentStatus)) {
			case herdr.StatusWorking, herdr.StatusBlocked:
				if e.onLoginError(ctx, s) {
					ts.loggedOut[s.PRID] = append(ts.loggedOut[s.PRID], s)
					continue
				}
				ts.busyPR[s.PRID] = true
				ts.busy[s.PRID] = append(ts.busy[s.PRID], s)
			}
		}
	}
	return ts
}

// observePass is the tick's observe pass: the snapshot, and, unless the
// run is dry, a restart of the pane server said (notePanesRestart), the
// agents' observation of it and its observations handled, all under the
// observe lock.
func (e *Engine) observePass(ctx context.Context) (herdr.Snapshot, error) {
	defer e.lockObserve("the tick")()
	capturedAt := e.now()
	snap, err := e.d.Herdr.Snapshot(ctx)
	if err != nil || e.d.DryRun || e.d.Agents == nil {
		return snap, err
	}
	e.notePanesRestart(ctx) // panes_restart.go
	obs, err := e.d.Agents.ObserveSnapshotAt(ctx, snap, capturedAt)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "observe agents")
	}
	for _, o := range obs {
		e.onObservation(ctx, o)
	}
	return snap, nil
}

// yoursWorkingCodex counts the Codex agents working in your herdr session
// while magnum's panes are in another (Deps.Yours): max_total_working_codex
// caps them all, your own included, as it did while the panes were in
// yours. Without a cap it reads nothing. Your session not answering, or not
// running, counts none: the cap then counts the panes' session alone, and
// herdr is not down for it.
func (e *Engine) yoursWorkingCodex(ctx context.Context) int {
	if e.d.Yours == nil || e.cfg.Daemon.MaxTotalWorkingCodex <= 0 {
		return 0
	}
	snap, err := e.d.Yours.Snapshot(ctx)
	if err != nil {
		e.log.Debug("your herdr session: the Codex cap counts the panes' session only", "err", err)
		return 0
	}
	return agents.CountWorking(snap.Agents, agents.KindCodex)
}

// noteHerdr logs herdr going down or coming back once per transition, and
// opens the panes' session while it is down (openHerdr). A snapshot that
// failed because the daemon is stopping (isStop) says nothing about herdr:
// nothing is noted, and the next live tick decides.
func (e *Engine) noteHerdr(ctx context.Context, err error) {
	if err != nil && isStop(ctx, err) {
		e.log.Debug("herdr snapshot cut short", "err", err)
		return
	}
	if err != nil {
		e.openHerdr(ctx, err)
	}
	up := err == nil
	if e.herdrUp != nil && *e.herdrUp == up {
		return
	}
	seen := e.herdrUp != nil // the first reading since the start changes nothing it saw
	e.herdrUp = &up
	if up {
		e.setKV(ctx, store.KVHerdrUp, "1")
		e.log.Info("herdr reachable")
		if seen {
			e.spool(alertspool.Record{Kind: alertspool.PanesUp}) // alerts.go
		}
		return
	}
	e.setKV(ctx, store.KVHerdrUp, "0")
	e.event(ctx, "warn", "", "herdr.down", fmt.Sprintf("herdr unreachable: %v; dispatch waits", err), nil)
	e.spool(alertspool.Record{Kind: alertspool.PanesDown})
}

// herdrOpenGap keeps the daemon's opens of the panes' herdr session to at
// most two an hour, as the factory's of its own (herdrRevealGap).
const herdrOpenGap = 30 * time.Minute

// openHerdr opens a client of the herdr session magnum's panes are in
// while no server runs there (openPaneSession), for dispatch. Never while a
// move takes the panes away from it (panesMoving): the move opens it itself
// when it has panes to park there (moveNoServer).
func (e *Engine) openHerdr(ctx context.Context, cause error) {
	if e.panesMoving() != "" {
		return
	}
	e.openPaneSession(ctx, cause, "dispatch waits for it")
}

// openPaneSession opens a client of the herdr session magnum's panes are
// in, in a new terminal window (Deps.OpenHerdr), when cause says that no
// server runs there (herdr.NoServer): at once, which starts its server
// (after a reboot, say) and shows the session, then at most every
// herdrOpenGap while it stays down, each with a herdr.opened event that
// says what waits for it. A server that runs but does not answer (a
// timeout, one that accepts nothing) is never opened: a client of it may be
// open already, which the open would bring to the front, and a new client
// would not make it answer. Never your own session: FromApp sets no opener
// while the panes are there.
func (e *Engine) openPaneSession(ctx context.Context, cause error, waits string) {
	if e.d.OpenHerdr == nil || e.d.DryRun || !herdr.NoServer(cause) {
		return
	}
	now := e.now()
	if !e.herdrOpened.IsZero() && now.Sub(e.herdrOpened) < herdrOpenGap {
		return
	}
	e.herdrOpened = now
	name := e.d.Binding.Name
	if err := e.d.OpenHerdr(ctx); err != nil {
		e.event(ctx, "warn", "", "herdr.opened",
			fmt.Sprintf("could not open `herdr --session %s`, the herdr session of magnum's panes, where no server runs (%v): %v; it is tried again in %s",
				name, cause, err, humanDuration(herdrOpenGap)), nil)
		return
	}
	e.event(ctx, "info", "", "herdr.opened",
		fmt.Sprintf("opened `herdr --session %s` in a new terminal window: no server ran in the herdr session of magnum's panes (%v); %s",
			name, cause, waits), nil)
}

// paneWhere is where pane is, in the words of a toast: "in herdr", "in Rex"
// or "in herdr-core", the backend its route prefix names or, with none, the
// daemon's own binding's; "in its pane" for a prefix or a backend this build
// does not know (the trial on Rex, bridge T1: every toast said herdr).
func (e *Engine) paneWhere(pane string) string {
	backend, _, err := terminal.Route(pane)
	if err != nil {
		return "in its pane"
	}
	switch cmp.Or(backend, e.d.Binding.BackendName()) {
	case terminal.BackendHerdr:
		return "in herdr"
	case terminal.BackendRex:
		return "in Rex"
	case terminal.BackendHerdrCore:
		return "in herdr-core"
	}
	return "in its pane"
}

func (e *Engine) onObservation(ctx context.Context, o agents.Observation) {
	if o.Status != "" && o.Status != herdr.StatusBlocked { // "": its pane was not seen
		delete(e.dialogSaid, o.Session.ID)
	}
	if o.Kind == "" {
		return
	}
	subject := fmt.Sprintf("pr:%d", o.PRID)
	label := fmt.Sprintf("PR %d", o.PRID)
	if pr, err := e.st.PRByID(ctx, o.PRID); err == nil {
		if repo, err := e.st.RepoByID(ctx, pr.RepoID); err == nil {
			subject = prSubject(repo, pr.Number)
			label = fmt.Sprintf("%s#%d", repo.Name, pr.Number)
		}
	}
	switch o.Kind {
	case agents.ObsBlocked:
		if !e.dialogSaid[o.Session.ID] { // once per dialog, not once per tick
			if e.dialogSaid == nil {
				e.dialogSaid = map[int64]bool{}
			}
			e.dialogSaid[o.Session.ID] = true
			e.log.Warn("agent waits on a dialog", "subject", subject, "role", o.Role)
		}
		key := fmt.Sprintf("blocked:%d", o.Session.ID)
		e.urgent(key, "Magnum: "+label+" "+o.Role.Label()+" needs you",
			"The agent waits on a dialog "+e.paneWhere(store.Deref(o.Session.HerdrPaneID))+" (magnum open "+label+").", attentionWindow)
		sess := o.Session
		e.revealAttention(ctx, o.PRID, &sess, "", key)
	case agents.ObsLost:
		if o.Restart != nil { // panes_restart.go: its pane, a shell again, takes its conversation back
			e.event(ctx, "warn", subject, "agent.lost", fmt.Sprintf("%s session lost: %s; it resumes its conversation", o.Role.Label(), o.Restart),
				map[string]any{"restart": o.Restart.N, "why": o.Restart.Why})
			e.resumeLostPanes(ctx, subject, o.PRID, o.Session.ID)
			return
		}
		e.event(ctx, "warn", subject, "agent.lost", fmt.Sprintf("%s session lost (pane or agent gone)", o.Role.Label()), nil)
		e.closeLostPanes(o.PRID) // retired_panes.go: its pane, a shell now, closes unless a round holds the PR
	case agents.ObsHumanActive:
		e.log.Info("someone is typing into a magnum pane; prompts wait", "subject", subject, "role", o.Role,
			"cooldown", e.cfg.Daemon.HumanCooldown.Duration)
		if !o.CooldownUntil.IsZero() { // a new cooldown, not one this tick extends
			e.event(ctx, "warn", subject, agents.EventHumanActive,
				fmt.Sprintf("%s works with no magnum prompt in flight, taken for someone typing: prompts to this PR wait until %s (human_cooldown %s)",
					o.Role.Label(), o.CooldownUntil.Local().Format("15:04:05"), humanDuration(e.cfg.Daemon.HumanCooldown.Duration)),
				map[string]any{"role": string(o.Role), "until": store.FormatTime(o.CooldownUntil)})
		}
	case agents.ObsCompleted:
		e.log.Debug("agent turn completed", "subject", subject, "role", o.Role)
	}
}

// toolPause is one tool's pause record.
type toolPause struct {
	Until  time.Time
	Reason string
	Detail string
}

func (e *Engine) toolPause(ctx context.Context, tool string) (toolPause, bool) {
	until, ok := e.kvTime(ctx, store.KVToolPausedUntil(tool))
	if !ok {
		return toolPause{}, false
	}
	reason, _ := e.getKV(ctx, store.KVToolPausedReason(tool))
	detail, _ := e.getKV(ctx, store.KVToolPausedDetail(tool))
	return toolPause{Until: until, Reason: reason, Detail: detail}, true
}

// PauseTool is pauseTool for the pipeline (Runner.OnPause): a reviewer's
// run that proved its kind logged out or over its limit pauses the kind
// while the round goes on.
func (e *Engine) PauseTool(ctx context.Context, p pipeline.Pause) { e.pauseTool(ctx, p) }

// pauseTool pauses an agent kind (pipeline.Pause.Tool) after a health
// failure: usage limits until the parsed reset (else 1h, doubling), logins
// for loginRecheck (re-checked with a preflight; a login pause a run proved
// also waits for the kind's login file to change, stampLogin), overload for
// the fallback backoff. A pause of the same reason still running is kept,
// without a second event or toast and without touching the backoff, and
// extended only to a later reset the new pause names: the round's settle
// pauses again what a reviewer's failure paused at once, and doubling the
// fallback for it paused one failure for 2.5h instead of 1h (2026-10-12).
// A usage limit that a Codex session older than the current Codex login hit
// pauses nothing: that session restarts instead (staleLimit, restartStale).
func (e *Engine) pauseTool(ctx context.Context, p pipeline.Pause) {
	if s, stale := e.staleLimit(ctx, p); stale {
		e.restartStale(ctx, s, p) // codex_login.go
		return
	}
	tool := p.Tool
	if tool == "" {
		tool = agents.KindCodex
	}
	now := e.now()
	proven := p.Proven && p.Kind == string(agents.HealthLoginRequired)
	if prev, had := e.toolPause(ctx, tool); had && prev.Reason == p.Kind && prev.Until.After(now) {
		if p.Until.After(prev.Until) {
			e.setKV(ctx, store.KVToolPausedUntil(tool), store.FormatTime(p.Until))
		}
		if proven {
			e.stampLogin(ctx, tool, p.ProvenAt)
		}
		return
	}
	until := p.Until
	switch p.Kind {
	case string(agents.HealthLoginRequired):
		until = now.Add(loginRecheck)
	default:
		if until.IsZero() || !until.After(now) {
			d := usageFallback
			if v, ok := e.getKV(ctx, store.KVToolBackoff(tool)); ok {
				if prev, err := time.ParseDuration(v); err == nil && prev > 0 {
					d = min(prev*2, usageFallbackMax)
				}
			}
			e.setKV(ctx, store.KVToolBackoff(tool), d.String())
			until = now.Add(d)
		}
	}
	// A new pause holds on its own proof: a stamp an earlier pause left
	// (`magnum resume` keeps it) is not this one's.
	stale := []string{store.KVToolPausedLogin(tool), kvToolPausedLoginAt(tool)}
	if p.Kind == string(agents.HealthUsageLimit) { // nor is the start (KVSince) of a usage limit that ran out; a login hold goes on past its recheck
		stale = append(stale, store.KVToolPausedReason(tool))
	}
	e.delKV(ctx, stale...)
	e.setToolPause(ctx, tool, p.Kind, p.Detail, until)
	if proven {
		e.stampLogin(ctx, tool, p.ProvenAt)
	}
	e.event(ctx, "warn", "tool:"+tool, "tool.paused", fmt.Sprintf("%s paused (%s) until %s: %s", tool, p.Kind, until.Local().Format("15:04"), p.Detail), nil)
	title, body := toolToast(tool, p.Kind, until)
	if key := "pause:" + tool + ":" + p.Kind; p.Kind == needyou.CauseLogin {
		e.mustAct(ctx, phoneLogin(tool, now), key, title, body, time.Hour)
	} else {
		e.urgent(key, title, body, time.Hour)
	}
	e.spoolPause(alertspool.KindPaused, tool, p.Kind, recordUntil(p.Kind, until), nil, nil) // alerts.go
}

// recordUntil is the until of a new pause's spool record: none for a login
// pause, which ends at a passing login check, not at its recheck.
func recordUntil(reason string, until time.Time) time.Time {
	if reason == string(agents.HealthLoginRequired) {
		return time.Time{}
	}
	return until
}

// setToolPause records a tool's pause where dispatch reads it
// (kindPauseReason) and status shows it.
func (e *Engine) setToolPause(ctx context.Context, tool, reason, detail string, until time.Time) {
	e.setKV(ctx, store.KVToolPausedUntil(tool), store.FormatTime(until))
	e.setKV(ctx, store.KVToolPausedReason(tool), reason)
	e.setKV(ctx, store.KVToolPausedDetail(tool), detail)
}

func toolToast(tool, kind string, until time.Time) (string, string) {
	name := strings.ToUpper(tool[:1]) + tool[1:]
	switch kind {
	case string(agents.HealthLoginRequired):
		cmd, ok := map[string]string{agents.KindCodex: "codex login", agents.KindClaude: "claude auth login"}[tool]
		if !ok {
			return "Magnum: " + name + " needs a login", "Reviews are paused until " + name + " is logged in again."
		}
		return "Magnum: " + name + " needs `" + cmd + "`", "Reviews are paused until " + name + " is logged in again."
	case string(agents.HealthUsageLimit):
		return "Magnum: " + name + " usage limit", "Reviews resume at " + until.Local().Format("15:04") + "."
	}
	return "Magnum: " + name + " " + kind, "Reviews pause until " + until.Local().Format("15:04") + "."
}

// clearToolPause ends tool's pause, whatever its reason; one that was
// there writes kind_resumed to the alert spool (alerts.go), and the end of
// a login's restarts the agents that sit on its error (restartAfterLogin).
func (e *Engine) clearToolPause(ctx context.Context, tool string) {
	reason, paused := e.getKV(ctx, store.KVToolPausedReason(tool))
	paused = paused && reason != ""
	e.delKV(ctx, toolPauseKeys(tool)...)
	if paused {
		e.toolPauseEnded(ctx, tool, reason)
	}
	if paused && reason == string(agents.HealthLoginRequired) {
		e.restartAfterLogin(ctx, tool)
	}
}

// toolPauseKeys are the kv keys of tool's pause.
func toolPauseKeys(tool string) []string {
	return []string{store.KVToolPausedUntil(tool), store.KVToolPausedReason(tool), store.KVToolPausedDetail(tool),
		store.KVToolPausedLogin(tool), kvToolPausedLoginAt(tool)}
}

// toolPauseEnded follows the end of tool's pause for reason: the next one
// toasts at once, and the alert spool gets kind_resumed.
func (e *Engine) toolPauseEnded(ctx context.Context, tool, reason string) {
	e.forgetSend(ctx, "pause:"+tool+":"+reason)
	e.spoolPause(alertspool.KindResumed, tool, reason, time.Time{}, nil, nil)
}

// noteLift records that tool's pause is lifted now on purpose
// (store.KVToolPauseLiftedAt): `magnum resume --tool` and, for the kinds
// Codex backs, a change of Codex login; never a pause that expires or a
// login check that passes. A reviewer's failure from before pauses the kind
// no more at a round's settle (overruledFailure).
func (e *Engine) noteLift(ctx context.Context, tool string) {
	e.setKV(ctx, store.KVToolPauseLiftedAt(tool), store.FormatTime(e.now()))
}

// liftedSince is when tool's pause was last lifted on purpose (noteLift),
// true when that was at failed, the time a health failure happened, or
// later. A zero failed (not known) is after every lift.
func (e *Engine) liftedSince(ctx context.Context, tool string, failed time.Time) (time.Time, bool) {
	if failed.IsZero() {
		return time.Time{}, false
	}
	lifted, ok := e.kvTime(ctx, store.KVToolPauseLiftedAt(tool))
	return lifted, ok && !failed.After(lifted)
}

// kvToolPausedLoginAt holds when the login stamp (store.KVToolPausedLogin)
// was recorded (store.FormatTime): where the hold loginStampHold caps began.
func kvToolPausedLoginAt(tool string) string { return tool + ".paused_login_at" }

// stampLogin records the tool's login file stamp (Agents.LoginStamp) for a
// login pause a run proved at provenAt (zero: now), once per pause, with the
// time it was recorded (kvToolPausedLoginAt): health lifts the pause only
// after the stamp changes (the operator logged in again, or a refresh got
// through) or loginStampHold passed, since the login check alone says logged
// in while a revoked refresh token fails every call (2026-10-12: two rounds
// posted without codex-review, and the pause that followed ended on the next
// check). A login file written after provenAt makes the proof stale, and
// nothing is recorded, so the login check decides: the round's settle
// paused Codex again half an hour after the failure, after the operator had
// logged in and health had lifted the first pause, stamped the new login,
// and held Codex until someone touched auth.json (2026-10-12).
func (e *Engine) stampLogin(ctx context.Context, tool string, provenAt time.Time) {
	if e.d.Agents == nil {
		return
	}
	if _, ok := e.getKV(ctx, store.KVToolPausedLogin(tool)); ok {
		return
	}
	s := e.d.Agents.LoginStamp(tool)
	if s == "" {
		return
	}
	now := e.now()
	if provenAt.IsZero() {
		provenAt = now
	}
	if changed, ok := loginStampTime(s); ok && changed.After(provenAt) {
		e.log.Info("login file changed after the run that proved the login gone; the preflight decides", "tool", tool,
			"proven_at", provenAt, "changed_at", changed)
		return
	}
	e.setKV(ctx, store.KVToolPausedLogin(tool), s)
	e.setKV(ctx, kvToolPausedLoginAt(tool), store.FormatTime(now))
}

// loginStampTime is the login file's mtime a LoginStamp names ("<mtime unix
// nanos>:<size>"); false for "absent" and anything else.
func loginStampTime(stamp string) (time.Time, bool) {
	ns, _, ok := strings.Cut(stamp, ":")
	if !ok {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(ns, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, n), true
}

// forgetSend drops a toast's dedup record once its condition cleared.
func (e *Engine) forgetSend(ctx context.Context, key string) {
	if e.d.DryRun {
		return
	}
	if err := e.st.ForgetSend(ctx, key); err != nil {
		e.log.Warn("forget notification", "key", key, "err", err)
	}
}

// revealAttention brings a PR that needs a human to the front when
// [terminal] reveal_on_attention is on: it focuses the session's agent (sess,
// else the PR's live agent of the role the attention's kind names,
// attentionRole) in herdr and reveals the herdr client in the terminal, at
// most once per key and attentionWindow (the daemon must not keep stealing
// focus). Dry runs, a missing herdr client and a PR without a live session
// do nothing. Off herdr (no Focus) it shows the session's pane by its id
// through the backend instead (showAttention), under the same rule. Off
// macOS it does nothing and logs nothing: no app shows a pane on a
// server's screen.
func (e *Engine) revealAttention(ctx context.Context, prID int64, sess *store.Session, kind, key string) {
	if !e.cfg.Terminal.RevealOnAttention || e.d.DryRun || !execx.OnMac() || e.d.Focus == nil && e.d.Show == nil && e.d.ShowRouted == nil {
		return
	}
	if sess == nil {
		s, err := e.st.LiveSessionByPRRole(ctx, prID, e.attentionRole(ctx, prID, kind))
		if err != nil {
			return
		}
		sess = &s
	}
	if pane := deref(sess.HerdrPaneID); routedWorkspace(pane) { // watch_move.go: a watch's routed destination's pane
		if e.d.ShowRouted == nil {
			return
		}
		if ok, err := e.st.ShouldSend(ctx, "reveal:"+key, attentionWindow); err == nil && ok {
			e.showAttentionWith(ctx, e.d.ShowRouted, prID, pane)
		}
		return
	}
	if e.d.Focus == nil && e.d.Show == nil {
		return
	}
	target := cmp.Or(deref(sess.AgentName), deref(sess.HerdrPaneID))
	if e.d.Focus == nil {
		target = deref(sess.HerdrPaneID) // off herdr a pane is found by its id alone
	}
	if target == "" {
		return
	}
	if ok, err := e.st.ShouldSend(ctx, "reveal:"+key, attentionWindow); err != nil || !ok {
		return
	}
	if e.d.Focus == nil {
		e.showAttention(ctx, prID, target)
		return
	}
	if err := e.d.Focus(ctx, target); err != nil {
		e.log.Warn("reveal on attention: focus", "target", target, "err", err)
		return
	}
	if e.d.Reveal != nil {
		if err := e.d.Reveal(ctx); err != nil {
			e.log.Warn("reveal on attention: terminal", "err", err)
			return
		}
	}
	e.log.Info("revealed a PR that needs attention", "pr", prID, "target", target)
}

// showAttention is revealAttention off herdr: pane shown through the
// backend (Deps.Show), and where it is logged with what was done. A pane
// that could not be found is a warning; a focus or a raise that could not
// be done is in the note, and a pane that was not focused was not
// revealed: the log says where it is and why.
func (e *Engine) showAttention(ctx context.Context, prID int64, pane string) {
	e.showAttentionWith(ctx, e.d.Show, prID, pane)
}

// showAttentionWith is showAttention through show (Deps.Show, or
// Deps.ShowRouted for a routed destination's pane).
func (e *Engine) showAttentionWith(ctx context.Context, show func(context.Context, string) (app.Shown, error), prID int64, pane string) {
	s, err := show(ctx, pane)
	if err != nil {
		e.log.Warn("reveal on attention: find the pane", "pane", pane, "err", err)
		return
	}
	if !s.Focused {
		e.log.Info("reveal on attention: shown where it is, not focused", "pr", prID, "where", s.Where.String(), "note", s.Note)
		return
	}
	e.log.Info("revealed a PR that needs attention", "pr", prID, "where", s.Where.String(), "raised", s.Raised, "note", s.Note)
}

// attentionRole is the role whose pane shows why the PR needs the operator,
// by the attention's kind: the fix role of the PR's watch for the fix job's
// (attention.KindFix: the fixer's report and work), else the PR's judge.
func (e *Engine) attentionRole(ctx context.Context, prID int64, kind string) string {
	if kind == attention.KindAgentBusy {
		if r, ok := e.staleRecOf(ctx, prID); ok {
			return r.Role // busy_stale.go: the finished round's agent that holds the PR
		}
		if role := e.loginStuckRole(ctx, prID); role != "" {
			return role // login_repair.go: the agent stuck on its login error
		}
	}
	if kind == attention.KindFix {
		if pr, err := e.st.PRByID(ctx, prID); err == nil {
			if repo, err := e.st.RepoByID(ctx, pr.RepoID); err == nil {
				if role, ok := e.cfg.FixRoleFor(e.cfg.WatchFor(repo.FullName())); ok {
					return role.Name
				}
			}
		}
	}
	return e.judgeOf(ctx, prID)
}

// health ends expired pauses: a logged-out CLI must pass its preflight
// first, and a login pause a run proved also needs its login file changed
// (stampLogin), or loginStampHold passed on an unchanged one; usage limits
// are lifted optimistically (the next round pauses again, with a doubled
// fallback, if the limit still holds); the hooks review's pause is
// checkCodexHooksTrust's to renew and end. It then puts back in line the
// PRs only a lost login parked, once it is back (requeueLoginBlocked), and
// tells the phone what only you can end (sendPhone). It also reads the agent
// CLIs' versions (checkCLIVersions), says when PRs' launches end the same
// way and holds their kind (noteSharedFailures), settles the probes of held
// kinds (checkKindHolds), puts back in line the PRs whose judge's late
// review landed (checkLateResults), samples the machine's memory
// (checkMemory) and sweeps the stray test processes (checkStrays).
func (e *Engine) health(ctx context.Context) {
	now := e.now()
	for _, tool := range e.kinds() {
		p, ok := e.toolPause(ctx, tool)
		if !ok || now.Before(p.Until) {
			continue
		}
		if p.Reason == BudgetPauseReason && e.budgetKnown() {
			continue // checkBudget lifts it once the budget is below the cap
		}
		if p.Reason == HooksReviewPauseReason {
			continue // checkCodexHooksTrust renews it and lifts it once the hooks are trusted
		}
		if e.d.DryRun {
			e.rec.Record(ctx, "tool:"+tool, "resume", "pause ("+p.Reason+") expired")
			continue
		}
		if p.Reason == string(agents.HealthLoginRequired) && e.d.Agents != nil {
			if err := e.d.Agents.Preflight(ctx, tool); err != nil {
				if errors.Is(err, agents.ErrLoginRequired) {
					e.setKV(ctx, kvLoginLost(tool), store.FormatTime(now)) // login_repair.go: a check that passes later found it changed
				}
				e.setKV(ctx, store.KVToolPausedUntil(tool), store.FormatTime(now.Add(loginRecheck)))
				e.log.Info("still paused", "tool", tool, "reason", p.Reason, "err", err)
				continue
			}
			if stamp, ok := e.getKV(ctx, store.KVToolPausedLogin(tool)); ok && stamp != "" && e.d.Agents.LoginStamp(tool) == stamp {
				since, known := e.kvTime(ctx, kvToolPausedLoginAt(tool))
				if !known { // a stamp recorded without its time: the hold counts from now
					since = now
					e.setKV(ctx, kvToolPausedLoginAt(tool), store.FormatTime(now))
				}
				if now.Sub(since) < loginStampHold {
					e.setKV(ctx, store.KVToolPausedUntil(tool), store.FormatTime(now.Add(loginRecheck)))
					e.log.Info("still paused", "tool", tool, "reason", p.Reason, "err", "the login file has not changed since a run proved the login gone")
					continue
				}
				e.clearToolPause(ctx, tool)
				e.event(ctx, "warn", "tool:"+tool, "tool.resumed", fmt.Sprintf("%s pause (%s) lifted after %s with the login file unchanged: the preflight passes; a run that fails again pauses it again",
					tool, p.Reason, humanDuration(loginStampHold)), nil)
				continue
			}
		}
		e.clearToolPause(ctx, tool)
		e.event(ctx, "info", "tool:"+tool, "tool.resumed", fmt.Sprintf("%s pause (%s) ended", tool, p.Reason), nil)
	}
	e.requeueLoginBlocked(ctx) // login_wait.go: the PRs only a lost login parked, before the phone tells of them
	e.sendPhone(ctx)           // phone.go: what only you can end, once the pauses that ended are lifted
	if until, ok := e.kvTime(ctx, store.KVDaemonPausedUntil); ok && !now.Before(until) {
		e.delKV(ctx, store.KVDaemonPaused, store.KVDaemonPausedReason, store.KVDaemonPausedUntil, KVDaemonPausedAt, KVDaemonPausedHeld)
		e.event(ctx, "info", "", "daemon.resumed", "automation pause ended", nil)
	}
	e.checkDrain(ctx)
	e.continueAfterDrain(ctx)
	e.continueSlowWhiteboards(ctx) // whiteboard_pending.go
	e.probeInfra(ctx)
	e.checkCodexLogin(ctx)  // codex_login.go: before the budget, whose reading a change overrules
	e.checkClaudeLogin(ctx) // claude_login.go
	e.checkCodexHook(ctx)   // codex_session_hook.go: the sessions' ids and hooks.json, once a minute
	e.checkBudget(ctx)
	e.checkCLIVersions(ctx)   // cli_version.go
	e.noteSharedFailures(ctx) // shared_failure.go: after the versions it names
	e.checkKindHolds(ctx)     // kind_hold.go: the probes of the kinds a shared failure holds
	e.checkLateResults(ctx)   // late_result.go: a judge's review posted after its round gave up
	e.checkMemory(ctx)        // memory.go: at most once a minute
	e.checkStrays(ctx)        // strays.go: at most once a minute, or after a round emptied its scratch
}

// userPause is `magnum pause` ("" = none): it holds automatic reviews,
// while a review the user asks for (a forced PR: `magnum review`, the board,
// the picker) still runs.
func (e *Engine) userPause(ctx context.Context) string {
	if v, ok := e.getKV(ctx, store.KVDaemonPaused); ok && v == "1" {
		r, _ := e.getKV(ctx, store.KVDaemonPausedReason)
		return strings.TrimSpace("daemon paused " + r)
	}
	return ""
}

// stopping says why the daemon starts nothing new now ("" = it may): a
// shutdown cancelled ctx, the daemon's (a registry read then fails, so a
// pause, a drain or the day's retro already done would all read as absent,
// and a retro started on that stopped at once), it drains for a restart, or
// it is to move magnum's panes to another herdr session, which ends with a
// restart too (panesMoving).
func (e *Engine) stopping(ctx context.Context) string {
	if ctx.Err() != nil {
		return "the daemon is stopping"
	}
	if v, ok := e.getKV(ctx, KVDaemonDraining); ok && v != "" {
		return "draining for a restart (magnum daemon-restart --drain)"
	}
	if e.rebootDraining(ctx) {
		return rebootDrainHold
	}
	return e.panesMoving()
}

// holdReason holds every new round, forced or not, and every retro and notes
// curation ("" = none): a shutdown or a drain for a restart (stopping), or
// an infrastructure pause.
func (e *Engine) holdReason(ctx context.Context) string {
	if why := e.stopping(ctx); why != "" {
		return why
	}
	return e.infraHold(ctx)
}

// refusingHold is holdReason less the drain ("" = none): a shutdown or an
// infrastructure pause, which `magnum retro` and `magnum notes --curate`
// refuse, since nobody can say when either ends. A drain for a restart ends
// with the restart, so those requests wait it out in their queues
// (drainStarts), as `magnum fix` waits it out held (holdFix).
func (e *Engine) refusingHold(ctx context.Context) string {
	if ctx.Err() != nil {
		return "the daemon is stopping"
	}
	return e.infraHold(ctx)
}

// infraHold is the infrastructure pause as a hold ("" = none).
func (e *Engine) infraHold(ctx context.Context) string {
	if p, ok := e.infraPause(ctx); ok {
		return fmt.Sprintf("infrastructure paused (%s), next probe %s", p.Reason, p.Until.Local().Format("15:04"))
	}
	return ""
}

// drainStarts is when a request queued or held behind a drain for a
// restart starts, for its answer and its event.
const drainStarts = "starts after the restart (the daemon is draining)"

// configDirEnsurer is implemented by *identity.App.
type configDirEnsurer interface {
	EnsureConfigDir(ctx context.Context) (string, error)
}

type expirer interface{ Expiry() time.Time }

// warmIdentities runs every identity's health Check (all when full, else
// only unhealthy ones) and records the verdict (checkIdentity: one that
// could not reach GitHub is retried before it counts).
func (e *Engine) warmIdentities(ctx context.Context, full bool) {
	if e.d.DryRun {
		return
	}
	for _, name := range e.identityNames() {
		if !full {
			if ok, _ := e.identityHealthy(ctx, name); ok {
				continue
			}
		}
		e.checkIdentity(ctx, name)
	}
}

// recordIdentityVerdict stores an identity check's verdict where dispatch
// reads it (store.KVIdentityCheck "pass" or "fail", store.KVIdentityError the
// reason). A fail that turns into a pass forgets the "identity unhealthy"
// toast's dedup record, so the next failure notifies at once; a new failure
// reason is logged as identity.unhealthy. The daemon's own checks
// (checkIdentity, from warmIdentities and retryIdentities) and `magnum
// identities check` (ReqIdentityVerdict) both record through it.
func (e *Engine) recordIdentityVerdict(ctx context.Context, name string, pass bool, reason string) {
	if pass {
		if prev, _ := e.getKV(ctx, store.KVIdentityCheck(name)); prev == "fail" {
			e.forgetSend(ctx, "identity:"+name)
		}
		e.setKV(ctx, store.KVIdentityCheck(name), "pass")
		e.delKV(ctx, store.KVIdentityError(name))
		return
	}
	if reason == "" {
		reason = "check failed"
	}
	prev, _ := e.getKV(ctx, store.KVIdentityError(name))
	if check, _ := e.getKV(ctx, store.KVIdentityCheck(name)); check != "fail" {
		e.spool(alertspool.Record{Kind: alertspool.IdentityFailed}) // alerts.go: a pass, or none yet, turned into a fail
	}
	e.setKV(ctx, store.KVIdentityCheck(name), "fail")
	e.setKV(ctx, store.KVIdentityError(name), reason)
	if prev != reason {
		e.event(ctx, "warn", "identity:"+name, "identity.unhealthy", "identity "+name+" unhealthy: "+reason, nil)
	}
}

func firstFail(rep identity.Report) string {
	for _, l := range rep.Lines {
		if after, ok := strings.CutPrefix(l, "FAIL "); ok {
			return after
		}
	}
	return "check failed"
}

// refreshIdentities keeps App tokens and GH_CONFIG_DIR files fresh (every
// tick, so long-lived panes never see an expired token). A refresh that
// could not reach GitHub is retried on its backoff (identity_net.go), not
// every tick.
func (e *Engine) refreshIdentities(ctx context.Context) {
	if e.d.DryRun {
		return
	}
	now := e.now()
	for _, name := range e.identityNames() {
		d, ok := e.d.Identities[name].(configDirEnsurer)
		if !ok {
			continue
		}
		if next, ok := e.netNext(netTokenKey(name)); ok && now.Before(next) {
			continue
		}
		if _, err := d.EnsureConfigDir(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			e.tokenFailed(ctx, name, err)
			continue
		}
		e.netEnded(netTokenKey(name))
		if _, had := e.getKV(ctx, store.KVIdentityTickError(name)); had {
			e.forgetSend(ctx, "identity-token:"+name)
			e.delKV(ctx, store.KVIdentityTickError(name))
		}
		if x, ok := e.d.Identities[name].(expirer); ok && !x.Expiry().IsZero() {
			e.setKV(ctx, store.KVIdentityTokenExpiry(name), store.FormatTime(x.Expiry()))
		}
	}
}

// tokenFailed records a failed token refresh of name where dispatch reads it
// (store.KVIdentityTickError), with the "token refresh failed" toast: a real
// failure at once, a connection-class one only once it lasted
// identityNetGrace (netRetrying).
func (e *Engine) tokenFailed(ctx context.Context, name string, err error) {
	msg := err.Error()
	key := netTokenKey(name)
	prev, had := e.getKV(ctx, store.KVIdentityTickError(name))
	if cause := github.ConnectionCause(msg); cause != "" {
		r, retried := e.netRetrying(ctx, name, "token refresh", key, cause, msg, had)
		if retried {
			return
		}
		msg = r
	} else {
		e.netEnded(key)
	}
	if prev != msg {
		e.setKV(ctx, store.KVIdentityTickError(name), msg)
		e.event(ctx, "warn", "identity:"+name, "identity.token_error", "token refresh failed: "+msg, nil)
	}
	if !had {
		e.spool(alertspool.Record{Kind: alertspool.IdentityFailed}) // alerts.go: the first failed refresh since one passed
	}
	e.urgent("identity-token:"+name, "Magnum: identity "+name+" token refresh failed", msg, identityToastSpan)
}

func (e *Engine) identityNames() []string {
	var out []string
	for n := range e.d.Identities {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// identityHealthy reports whether name may post (no failed check, no token
// refresh failure) and why not.
func (e *Engine) identityHealthy(ctx context.Context, name string) (bool, string) {
	if _, ok := e.d.Identities[name]; !ok && len(e.d.Identities) > 0 {
		return false, "identity " + name + " is not configured"
	}
	if v, _ := e.getKV(ctx, store.KVIdentityCheck(name)); v == "fail" {
		r, _ := e.getKV(ctx, store.KVIdentityError(name))
		return false, "identity " + name + " unhealthy: " + r
	}
	if v, ok := e.getKV(ctx, store.KVIdentityTickError(name)); ok {
		return false, "identity " + name + " token refresh failed: " + v
	}
	return true, ""
}

// isLogin reports a login-required error from Preflight.
func isLogin(err error) bool { return errors.Is(err, agents.ErrLoginRequired) }

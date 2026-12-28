package engine

// Claude Code's login (DECISIONS "A change of Claude login lifts the Claude
// usage-limit pause and restarts the Claude sessions that ran with the old
// one"), as codex_login.go does for Codex: a Claude usage limit pauses the
// kind until the reset the pane named, which can be days away, and a switch
// of account (clauth) did not lift it. Once a minute the tick reads the
// login's account (usage.ClaudeLogin: a fingerprint of .claude.json's
// account and organization ids, never a token); when it changes, the live
// Claude sessions started before restart in new processes, the usage-limit
// pause of each kind Claude backs, the old account's, is lifted, and a
// usage limit a session older than the change hits pauses no kind
// (staleLimit). There is no Claude budget reading to overrule.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/usage"
)

// kv keys of Claude's login.
const (
	// KVClaudeLogin is the fingerprint of Claude Code's login (usage.Login),
	// the only thing of .claude.json magnum keeps of it.
	KVClaudeLogin = "claude.login"
	// KVClaudeLoginAt is when the daemon first saw that login
	// (store.FormatTime), or, at the first read with none kept, when
	// clauth last repointed .credentials.json: the Claude sessions started
	// before it run with an older login.
	KVClaudeLoginAt = "claude.login_at"
)

// The reasons a Claude session is marked for a restart (restartMark.Why).
const (
	restartClaudeLoginChanged = "the Claude login changed"
	restartClaudeStaleLimit   = "a usage limit of the Claude login before the current one"
)

// ClaudeKinds are cfg's declared agent kinds backed by Claude Code, whose
// usage-limit pause a change of Claude login lifts.
func ClaudeKinds(cfg *config.Config) []string {
	if slices.Contains(cfg.KindNames(), agents.KindClaude) {
		return []string{agents.KindClaude}
	}
	return nil
}

// claudeKinds is ClaudeKinds of the engine's config.
func (e *Engine) claudeKinds() []string { return ClaudeKinds(e.cfg) }

// checkClaudeLogin reads Claude's login once a minute (usageEvery) when a
// kind Claude backs is declared, and acts on a change (claudeLoginChanged):
// a fingerprint other than the kept one, or, at the first read with none
// kept, live Claude sessions started before clauth last repointed
// .credentials.json. A first read with no such time keeps the login, but
// not its time (KVClaudeLoginAt), and restarts nothing: until a real
// change, a usage limit pauses the kind as before (staleLimit). No
// .claude.json, or one without an account (clauth empties it at a switch
// until a Claude Code process starts), changes nothing. The first login read
// after a switch that magnum made (kvClaudeSwitched) is only kept.
func (e *Engine) checkClaudeLogin(ctx context.Context) {
	kinds := e.claudeKinds()
	if e.d.ClaudeLogin == nil || len(kinds) == 0 {
		return
	}
	now := e.now()
	if !e.claudeLoginRead.IsZero() && now.Sub(e.claudeLoginRead) < usageEvery {
		return
	}
	if e.switching(ctx, agents.KindClaude) {
		return
	}
	e.claudeLoginRead = now
	login, err := e.d.ClaudeLogin()
	switch {
	case errors.Is(err, usage.ErrNoClaudeLogin):
		e.log.Debug("claude login: none", "err", err)
		return
	case err != nil:
		if e.changed("claude.login", err.Error()) {
			e.log.Warn("claude login", "err", err)
		}
		return
	}
	kept, had := e.getKV(ctx, KVClaudeLogin)
	same := had && kept == login.Fingerprint
	at, switched := e.kvTime(ctx, kvClaudeSwitched)
	if switched && (!same || now.Sub(at) > switchLookFor) { // an old process may write the old account once more
		e.delKV(ctx, kvClaudeSwitched)
	}
	if same {
		return
	}
	if switched { // account_switch.go did the rest at the switch, whose time stays the login's
		e.setKV(ctx, KVClaudeLogin, login.Fingerprint)
		return
	}
	since := now // the new login is first seen now
	if !had && !login.ChangedAt.IsZero() && login.ChangedAt.Before(now) {
		since = login.ChangedAt
	}
	var stale []store.Session
	if had || !login.ChangedAt.IsZero() {
		stale = e.sessionsBefore(ctx, kinds, since, "claude login")
	}
	if !had && len(stale) == 0 {
		if !login.ChangedAt.IsZero() { // with no switch time, a live session ran with the one login seen: staleLimit compares nothing
			e.setKV(ctx, KVClaudeLoginAt, store.FormatTime(since))
		}
		e.setKV(ctx, KVClaudeLogin, login.Fingerprint)
		return
	}
	e.claudeLoginChanged(ctx, login, since, stale, had, kinds)
}

// claudeLoginChanged acts on a new Claude login first seen (or, at the
// first read, made) at since: it keeps the login, marks stale for a
// restart, lifts a usage-limit pause of each kind Claude backs (a lift a
// settle honours whether a pause was there or not, noteLift), and says so in
// one claude.login_changed event and one toast. A dry run only records it.
func (e *Engine) claudeLoginChanged(ctx context.Context, login usage.Login, since time.Time, stale []store.Session, had bool, kinds []string) {
	what := claudeRestartCount(len(stale))
	if e.d.DryRun {
		if e.changed("claude.login_dry_run", login.Fingerprint) {
			e.rec.Record(ctx, "tool:"+agents.KindClaude, "restart", "Claude login changed: "+what)
		}
		return
	}
	e.setKV(ctx, KVClaudeLoginAt, store.FormatTime(since))
	e.setKV(ctx, KVClaudeLogin, login.Fingerprint)
	e.markRestart(ctx, stale, restartClaudeLoginChanged)
	var lifted []string
	for _, kind := range kinds {
		e.noteLift(ctx, kind)
		if p, ok := e.toolPause(ctx, kind); ok && p.Reason == string(agents.HealthUsageLimit) {
			e.clearToolPause(ctx, kind)
			e.event(ctx, "info", "tool:"+kind, "tool.resumed", fmt.Sprintf("%s pause (%s) lifted: the Claude login changed", kind, p.Reason), nil)
			lifted = append(lifted, kind)
		}
	}
	msg := "Claude login changed: " + what
	if len(lifted) > 0 {
		msg += fmt.Sprintf("; the usage-limit pause of %s is lifted", lifted[0])
	}
	e.event(ctx, "info", "tool:"+agents.KindClaude, "claude.login_changed", msg,
		map[string]any{"sessions": len(stale), "first_read": !had, "lifted": lifted, "since": store.FormatTime(since)})
	e.info(notify.Item{Key: "claude-login:" + store.FormatTime(since), Title: "magnum: Claude login changed", Body: what + ".",
		Line: "Claude login changed: " + what})
}

// claudeRestartCount is the toast's "N Claude sessions restart with the new one".
func claudeRestartCount(n int) string {
	switch n {
	case 0:
		return "no live Claude session ran with the old one"
	case 1:
		return "1 Claude session restarts with the new one"
	}
	return fmt.Sprintf("%d Claude sessions restart with the new one", n)
}

// sessionsBefore are the live sessions of kinds, any role that runs an
// agent, started before since, but those of pinned PRs
// (RestartableSessions); what names the read in a warning.
func (e *Engine) sessionsBefore(ctx context.Context, kinds []string, since time.Time, what string) []store.Session {
	var out []store.Session
	for _, kind := range kinds {
		sessions, _, err := RestartableSessions(ctx, e.st, e.cfg, kind, 0)
		if err != nil {
			e.warnUnlessStopped(ctx, err, what+": live sessions")
			return nil
		}
		for _, s := range sessions {
			if s.StartedAt.Before(since) {
				out = append(out, s)
			}
		}
	}
	return out
}

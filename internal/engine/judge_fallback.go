package engine

// A PR whose judge's kind refused a round goes on without that kind
// (DECISIONS "A refused PR goes on with the fallback judge"): its flag
// names the judge role that took over (CodexFlag.Fallback, from [pipeline]
// judge_fallback or the watch's), and every place that picks a round's
// roles asks rolesForPR, which drops the flagged kind's roles (the judge,
// Codex's own review, any other role of that kind) and puts the fallback
// where the judge was. The fallback's first round finds no conversation to
// resume, so it starts fresh through the recovery path (startRoles), which
// reads the earlier reviews and threads from GitHub. A flag whose fallback
// is no longer a declared judge of another kind holds the PR as a flag
// without one does (flagHolds).

import (
	"context"
	"errors"

	"github.com/zhuravel/magnum/internal/config"
)

// fallbackRole is the judge role f's PR runs with: f.Fallback when it names
// a declared judge, an agent session, of another kind than the one that
// refused. ok is false for a flag without a fallback, one whose role is
// gone from the configuration, and one magnum could not read.
func (e *Engine) fallbackRole(f CodexFlag) (config.Role, bool) { return flagFallback(e.cfg, f) }

// flagFallback is fallbackRole under cfg, which the CLI's open shares
// (OpenFlaggedRole).
func flagFallback(cfg *config.Config, f CodexFlag) (config.Role, bool) {
	if f.Fallback == "" || f.unread || cfg == nil {
		return config.Role{}, false
	}
	for _, r := range cfg.Judges() {
		if r.Name == f.Fallback && r.IsAgent() && r.AgentKind() != f.Kind {
			return r, true
		}
	}
	return config.Role{}, false
}

// refusalFallback is the judge that takes over the PR after a refusal by
// kind: the watch's judge_fallback when it is of another kind (so a
// refusal by the fallback itself names none, and the PR is held), "" when
// none is set.
func (e *Engine) refusalFallback(w *config.Watch, kind string) string {
	fb, ok := e.cfg.JudgeFallbackFor(w)
	if !ok || !fb.IsAgent() || fb.AgentKind() == kind {
		return ""
	}
	return fb.Name
}

// rolesForPR is the roles a round of the PR runs: the watch's
// (Config.RolesFor), or, for a PR whose flag names a fallback judge, those
// without the flagged kind's roles and with the fallback in the judge's
// place; a PR without a flag runs them under the holds of their kinds
// (heldRoles).
//
// A flag that cannot be read (its row, or the factory's stack links:
// codex_links.go) drops the roles of the kind it would name too, with the
// watch's fallback judge, when it has one, in the judge's place: no caller
// gets a Codex role while it is unread (a round's setup refuses to start
// then: setupRoles).
func (e *Engine) rolesForPR(ctx context.Context, w *config.Watch, prID int64) []config.Role {
	f, ok := e.codexFlag(ctx, prID)
	return e.rolesFlagged(ctx, w, prID, f, ok)
}

// rolesFlagged is rolesForPR for the PR's flag f (flagged: it has one).
func (e *Engine) rolesFlagged(ctx context.Context, w *config.Watch, prID int64, f CodexFlag, flagged bool) []config.Role {
	roles, _ := e.rolesNoted(ctx, w, prID, f, flagged)
	return roles
}

// rolesNoted is rolesFlagged with what the Codex hard cap changed in a PR
// without a flag (budget_fallback.go: cappedRoles, before the holds).
func (e *Engine) rolesNoted(ctx context.Context, w *config.Watch, prID int64, f CodexFlag, flagged bool) ([]config.Role, withoutCodex) {
	roles := e.cfg.RolesFor(w)
	if !flagged {
		capped, wc := e.cappedRoles(ctx, w, roles)
		return e.heldRoles(ctx, w, prID, capped), wc // kind_hold.go: a shared launch failure's hold of a kind
	}
	return e.rolesOfFlag(w, roles, f), withoutCodex{}
}

// rolesOfFlag is roles for a PR whose flag is f (rolesFlagged).
func (e *Engine) rolesOfFlag(w *config.Watch, roles []config.Role, f CodexFlag) []config.Role {
	fb, ok := e.fallbackRole(f)
	if f.unread {
		fb, ok = e.fallbackRole(CodexFlag{Kind: f.Kind, Fallback: e.refusalFallback(w, f.Kind)})
		return withoutKind(roles, f.Kind, fb, ok)
	}
	if !ok {
		return roles
	}
	return withoutKind(roles, f.Kind, fb, true)
}

// withoutKind is roles without those of kind, and with fb in the judge's
// place when it has one (has), else without a judge of kind either.
func withoutKind(roles []config.Role, kind string, fb config.Role, has bool) []config.Role {
	out := make([]config.Role, 0, len(roles))
	for _, r := range roles {
		switch {
		case r.Judge && has:
			out = append(out, fb)
		case r.AgentKind() == kind:
			// dropped: the kind that refused never sees the PR again
		default:
			out = append(out, r)
		}
	}
	return out
}

// setupRoles is the roles a round's setup starts (rolesForPR, its flag and
// the factory's stack links read now: codexFlagNow), with what the Codex
// hard cap changed in them (cappedRoles), or why the round may not start
// now: a flag that cannot be read (the PR's Codex work waits, its words
// naming what cannot be read), or one with no fallback judge to take the
// round (dispatch then holds the PR, holdFlagged). Either way the setup is
// no attempt of the PR's and is tried again a minute later.
func (e *Engine) setupRoles(ctx context.Context, w *config.Watch, prID int64) ([]config.Role, withoutCodex, *setupError) {
	f, flagged := e.codexFlagNow(ctx, prID)
	if flagged {
		if _, ok := e.fallbackRole(f); !ok {
			return nil, withoutCodex{}, &setupError{err: errors.New(f.SkipReason()), noCharge: true, retryAt: e.now().Add(busyRetry)}
		}
	}
	roles, wc := e.rolesNoted(ctx, w, prID, f, flagged)
	return roles, wc, nil
}

// judgeForPR is the judge a round of the PR runs (rolesForPR); the zero
// Role when the watch has none.
func (e *Engine) judgeForPR(ctx context.Context, w *config.Watch, prID int64) config.Role {
	for _, r := range e.rolesForPR(ctx, w, prID) {
		if r.Judge {
			return r
		}
	}
	return config.Role{}
}

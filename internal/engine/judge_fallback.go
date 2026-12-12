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
	if !flagged {
		capped, wc := e.cappedRoles(ctx, w, e.cfg.RolesFor(w))
		return e.heldRoles(ctx, w, prID, capped), wc // kind_hold.go: a shared launch failure's hold of a kind
	}
	return e.rolesOfFlag(w, f), withoutCodex{}
}

// rolesOfFlag is the roles of watch w for a PR whose flag is f
// (rolesFlagged): FlaggedRoles, the watch's own for a flag without a
// fallback judge (which holds the PR: setupRoles).
func (e *Engine) rolesOfFlag(w *config.Watch, f CodexFlag) []config.Role {
	if f.unread {
		fb, ok := e.fallbackRole(CodexFlag{Kind: f.Kind, Fallback: e.refusalFallback(w, f.Kind)})
		return withoutKind(e.cfg.RolesFor(w), f.Kind, fb, ok)
	}
	if roles, ok := FlaggedRoles(e.cfg, w, f); ok {
		return roles
	}
	return e.cfg.RolesFor(w)
}

// FlaggedRoles is the roles a round of a PR of watch w runs under cfg while
// the PR holds flag f, as the daemon's rounds take them (rolesOfFlag): the
// watch's (Config.RolesFor) without the roles of the flag's kind, the
// flag's fallback judge in the judge's place. ok is false when the flag
// names no fallback judge (none, one gone from cfg, one of the flagged kind,
// a record that could not be parsed), which holds the PR: no round of it
// runs (setupRoles). `magnum eval run` replays a flagged PR's case with
// these roles (evalrun).
func FlaggedRoles(cfg *config.Config, w *config.Watch, f CodexFlag) ([]config.Role, bool) {
	fb, ok := flagFallback(cfg, f)
	if !ok {
		return nil, false
	}
	return withoutKind(cfg.RolesFor(w), f.Kind, fb, true), true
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

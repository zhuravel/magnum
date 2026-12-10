package factory

// At the Codex hard cap with [usage] codex_hard_fallback on, magnum's
// review rounds run without Codex (the engine's budget_fallback.go). The
// factory's local review, a task's and a fix cycle's, yields to magnum's
// reviews at codex_soft (codexSoft) and so waited out the hard cap too,
// for days on a weekly window, with the fixer's commits held. At the hard
// cap it now runs as magnum's rounds do: its roles are chosen with Codex
// off (localRoles), the watch's judge_fallback judging and the Codex
// reviewers sitting out, so no Codex role holds the round at the budget's
// wait, and the round says so in an info event of its own. A Codex judge
// that no judge of another kind replaces keeps the roles, and the round
// waits as before. Between the caps nothing changes: the local review
// still yields its Codex to magnum's reviews.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/usage"
)

// Event kinds of a local round that runs without Codex at the hard cap: a
// task's (review.go) and a fix cycle's (fix_local.go).
const (
	eventReviewWithoutCodex   = "review.without_codex"
	eventFixLocalWithoutCodex = "fix.local_without_codex"
)

// codexCapped reports whether local rounds run without Codex now: [usage]
// codex_hard_fallback and codex_hard are on and Codex's reading is at or
// past the hard cap, with no overrule of yours covering it (`magnum resume
// --tool codex`, until Codex reports again). A read that fails is no cap.
func (e *Engine) codexCapped(ctx context.Context) (usage.Snapshot, bool) {
	u := e.cfg.Usage
	if !u.CodexHardFallback || u.CodexHard <= 0 {
		return usage.Snapshot{}, false
	}
	snap, err := e.codexUsage(ctx)
	if err != nil || usage.Decide(snap, u.CodexSoft, u.CodexHard) != usage.Hard || e.overrule.Covers(ctx, snap) {
		return snap, false
	}
	return snap, true
}

// cappedRoles are the roles of round `round` of a local review of watch w
// at the hard cap (codexCapped), when roles run Codex: localRoles with
// Codex off besides off, when a judge of another kind takes a Codex
// judge's place; else roles as they are. why says it for the round's event
// ("" when nothing changed).
func (e *Engine) cappedRoles(ctx context.Context, w *config.Watch, round int, off []string, second bool, roles []string) (out []string, why string) {
	if !e.runsCodex(roles) {
		return roles, ""
	}
	snap, capped := e.codexCapped(ctx)
	if !capped {
		return roles, ""
	}
	out, gone := e.localRoles(w, round, append(slices.Clip(off), config.KindCodex), second)
	if gone != "" {
		return roles, ""
	}
	return out, fmt.Sprintf("codex at %.0f%%, at or past [usage] codex_hard %g%%: the round runs without Codex ([usage] codex_hard_fallback): %s",
		snap.Used(), e.cfg.Usage.CodexHard, strings.Join(out, ", "))
}

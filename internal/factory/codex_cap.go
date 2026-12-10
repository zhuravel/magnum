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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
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

// withoutCodexFile records the latest cycle of a task whose local round ran
// without Codex at the hard cap, with that round's judge: the second
// opinion, which that judge would give, does not run after it
// (ranWithoutCodex).
const withoutCodexFile = "without-codex.json"

// withoutCodexRound is withoutCodexFile's record.
type withoutCodexRound struct {
	Cycle int    `json:"cycle"`
	Round int    `json:"round"`
	Judge string `json:"judge"`
}

// noteWithoutCodex says, when why is set (cappedRoles), that round `round`
// of task t, in cycle cy, runs without Codex, judged by judge: the task's
// event, and the record that its second opinion reads.
func (e *Engine) noteWithoutCodex(ctx context.Context, t registry.Task, cy registry.Cycle, round int, judge, why string) error {
	if why == "" {
		return nil
	}
	rec := withoutCodexRound{Cycle: cy.N, Round: round, Judge: judge}
	if err := writeJSON(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), withoutCodexFile), rec); err != nil {
		return err
	}
	e.event(ctx, t.ID, eventReviewWithoutCodex, registry.PhaseInfo, fmt.Sprintf("round %d (cycle %d): %s", round, cy.N, why))
	return nil
}

// ranWithoutCodex reports whether the round of cycle n in the task dir ran
// without Codex at the hard cap, judged by judge.
func ranWithoutCodex(dir string, n int, judge string) bool {
	b, err := os.ReadFile(filepath.Join(dir, withoutCodexFile))
	if err != nil {
		return false
	}
	var rec withoutCodexRound
	return json.Unmarshal(b, &rec) == nil && rec.Cycle == n && rec.Judge == judge
}

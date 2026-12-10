package engine

// At the Codex hard cap ([usage] codex_hard) the kinds backed by Codex pause
// (checkBudget). With [usage] codex_hard_fallback on, a review round goes
// on without Codex instead of waiting out the pause, often days on a weekly
// window: the watch's judge_fallback judges in a Codex judge's place, as it
// does while a shared launch failure holds the kind (kind_hold.go), and the
// Codex reviewers sit out, shell roles such as codex-review's `codex review`
// too, since they spend the same budget. A round whose Codex judge has no
// judge_fallback of another kind keeps its roles and waits for the pause,
// as before. Each round that starts so says it in a round.without_codex
// event on its PR, which `magnum status` lists while the window lasts.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
)

// EventRoundWithoutCodex is the info event on a PR whose round started
// without Codex at the hard cap: what ran in the Codex roles' place and
// what sat out (cappedRoles), with {"judge", "fallback", "skipped"}.
const EventRoundWithoutCodex = "round.without_codex"

// cappedKinds are the kinds of BudgetKinds the hard cap pauses now when
// [usage] codex_hard_fallback is on (nil when it is off or none is paused
// for the cap): rounds run without them (cappedRoles). The pause, not the
// reading, decides, so `magnum resume --tool codex`, which lifts it, gives
// rounds their Codex roles back.
func (e *Engine) cappedKinds(ctx context.Context) []string {
	if !e.cfg.Usage.CodexHardFallback {
		return nil
	}
	var out []string
	now := e.now()
	for _, k := range e.budgetKinds() {
		if p, ok := e.toolPause(ctx, k); ok && p.Reason == BudgetPauseReason && now.Before(p.Until) {
			out = append(out, k)
		}
	}
	return out
}

// withoutCodex is what a round of roles runs without Codex at the hard
// cap (cappedRoles): the judge replaced and its fallback (both "" when the
// judge stays), and the roles that sit out.
type withoutCodex struct {
	Judge, Fallback string
	Skipped         []string
}

// changed reports whether the cap changed the round's roles.
func (w withoutCodex) changed() bool { return w.Fallback != "" || len(w.Skipped) > 0 }

// sentence says it for the round's event: "claude-judge judges in
// codex-judge's place; codex-review sits out".
func (w withoutCodex) sentence() string {
	var parts []string
	if w.Fallback != "" {
		parts = append(parts, fmt.Sprintf("%s judges in %s's place", w.Fallback, w.Judge))
	}
	switch len(w.Skipped) {
	case 0:
	case 1:
		parts = append(parts, w.Skipped[0]+" sits out")
	default:
		parts = append(parts, strings.Join(w.Skipped, ", ")+" sit out")
	}
	return strings.Join(parts, "; ")
}

// cappedRoles is roles for a round of watch w while the hard cap pauses
// Codex and [usage] codex_hard_fallback is on (cappedKinds): a judge of a
// capped kind is replaced by the watch's judge_fallback when that is of a
// kind not capped, and every other role of a capped kind, agent or shell,
// is left out. A judge of a capped kind without such a fallback keeps roles
// as they are, and dispatch waits for the pause (kindPause).
func (e *Engine) cappedRoles(ctx context.Context, w *config.Watch, roles []config.Role) ([]config.Role, withoutCodex) {
	capped := e.cappedKinds(ctx)
	if len(capped) == 0 {
		return roles, withoutCodex{}
	}
	var (
		fallback *config.Role
		wc       withoutCodex
	)
	for _, r := range roles {
		if !r.Judge || !slices.Contains(capped, r.AgentKind()) {
			continue
		}
		fb, ok := e.fallbackRole(CodexFlag{Kind: r.AgentKind(), Fallback: e.refusalFallback(w, r.AgentKind())})
		if !ok || slices.Contains(capped, fb.AgentKind()) {
			return roles, withoutCodex{}
		}
		fallback, wc.Judge, wc.Fallback = &fb, r.Name, fb.Name
	}
	out := make([]config.Role, 0, len(roles))
	for _, r := range roles {
		switch {
		case r.Judge && fallback != nil:
			out = append(out, *fallback)
		case slices.Contains(capped, r.AgentKind()):
			wc.Skipped = append(wc.Skipped, r.Name)
		default:
			out = append(out, r)
		}
	}
	return out, wc
}

// withoutCodexShort is the judge prompt's fixed words for a round that runs
// without Codex (approvalGatesDue): such a round never approves, as the
// App or as the operator (withoutCodexRefusal).
const withoutCodexShort = "Codex did not review it: Codex is at the [usage] codex_hard cap"

// withoutCodexRefusal is why auto-approval refuses the review of a round
// that ran without Codex (kvPRWithoutCodex).
const withoutCodexRefusal = "Magnum's review ran without Codex at the [usage] codex_hard cap: approve by hand"

// kvPRWithoutCodex records the head the PR's latest round without Codex
// reviewed; a later round that runs a Codex role clears it.
func kvPRWithoutCodex(prID int64) string { return fmt.Sprintf("pr.%d.without_codex_head", prID) }

// withoutCodexHead reports whether the PR's round of head ran without
// Codex (kvPRWithoutCodex), which auto-approval refuses (autoGateRefusal).
func (e *Engine) withoutCodexHead(ctx context.Context, prID int64, head string) bool {
	v, _ := e.getKV(ctx, kvPRWithoutCodex(prID))
	return v != "" && v == head
}

// noteWithoutCodex records that the round of pr starts without Codex (wc,
// from its setup's roles, which run): one info event with the reading, and
// the head it reviews (kvPRWithoutCodex). A round that runs a Codex role
// clears that record.
func (e *Engine) noteWithoutCodex(ctx context.Context, subject string, prID int64, head string, roles []config.Role, wc withoutCodex) {
	if !wc.changed() {
		if slices.ContainsFunc(roles, func(r config.Role) bool { return slices.Contains(e.budgetKinds(), r.AgentKind()) }) {
			e.delKV(ctx, kvPRWithoutCodex(prID))
		}
		return
	}
	e.setKV(ctx, kvPRWithoutCodex(prID), head)
	_, snap := e.budgetLevel()
	msg := fmt.Sprintf("Codex at the hard cap (%.0f%% used, [usage] codex_hard %g%%), so the round runs without it: %s",
		snap.Used(), e.cfg.Usage.CodexHard, wc.sentence())
	e.event(ctx, "info", subject, EventRoundWithoutCodex, msg,
		map[string]any{"judge": wc.Judge, "fallback": wc.Fallback, "skipped": wc.Skipped})
}

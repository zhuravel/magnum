package factory

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// A refusal the read of a fix cycle's work finds chooses the round's roles
// again at once, without Codex (fixRolesClear): the round that starts on
// this tick runs no Codex role, whatever a later tick's choice would be.
func TestAFixRoundsRefusedWorkChoosesItsRolesWithoutCodexAtOnce(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	gateRuntime(t, r.harness)
	liveRefusedJudge(t, r.harness)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	watch := r.cfg.WatchFor(w.Repo)
	roles, gone := r.e.fixRoles(watch, 1, nil)
	if gone != "" || !r.e.runsCodex(roles) {
		t.Fatalf("the round's roles before the read %v (gone %q), want a Codex role", roles, gone)
	}
	out, gone, ok := r.e.fixRolesClear(r.ctx, w, watch, 1, nil, roles)
	if !ok || gone != "" || r.e.runsCodex(out) || !slices.Contains(out, "claude-judge") {
		t.Fatalf("fixRolesClear = %v, %q, %v; want Claude's roles alone with the fallback judge", out, gone, ok)
	}
}

// A read of the PR work's sessions that cannot tell holds the fix cycle's
// local round: no round runs, the fix lane's note names the read and its
// way out (`magnum codex-flag set`), and the work is not marked.
func TestAFixCyclesLocalRoundWhoseWorkCannotBeReadWaits(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.rt.setWork(unreadWork{})
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d local rounds, want none while the work cannot be read", n)
	}
	if evs := r.eventsWith("fix.waits", "magnum codex-flag set example/shop#7"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the read's hold with its way out", r.events(0, "fix.waits"))
	}
	if m := r.work(w.ID).CodexMark; m != nil {
		t.Fatalf("the work's mark %+v, want none: a work that cannot be read is no refusal", m)
	}
}

// A local round with no Codex role reads nothing of its work before it
// starts: the read is for a Codex role's start alone.
func TestALocalReviewWithoutACodexRoleReadsNoWork(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12396")
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	r.rt.setWork(unreadWork{})
	r.run(6, func() bool { return len(r.rv.calls()) > 0 })
	calls := r.rv.calls()
	if len(calls) == 0 {
		t.Fatalf("no round ran; the task waits %q", r.reload(task.ID).WaitsWhat)
	}
	if r.e.runsCodex(calls[0].Roles) {
		t.Fatalf("the round's roles %v, want Claude's alone", calls[0].Roles)
	}
	if reads := r.rt.workReads(); slices.Contains(reads, "task "+strconv.FormatInt(task.ID, 10)) {
		t.Fatalf("the work's reads %v, want none before a round with no Codex role", reads)
	}
}

// The T6 fix-4 review's V18b: the same for a fix cycle's local round: a
// stop that cancels the tick while the PR work's sessions are read starts
// no round (with its Codex roles or any other), writes no wait note and no
// mark.
func TestAFixRoundsReadCutByAStopStartsNothingAndWaitsOnNothing(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	gateRuntime(t, r.harness)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	watch := r.cfg.WatchFor(w.Repo)
	roles, gone := r.e.fixRoles(watch, 1, nil)
	if gone != "" || !r.e.runsCodex(roles) {
		t.Fatalf("the round's roles before the read %v (gone %q), want a Codex role", roles, gone)
	}
	for name, end := range map[string]func(context.Context) (context.Context, context.CancelFunc){
		"cancelled": context.WithCancel,
		"expired": func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Unix(1, 0))
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := end(r.ctx)
			cancel()
			notes := len(r.events(0, "fix.waits"))
			out, gone, ok := r.e.fixRolesClear(ctx, w, watch, 1, nil, roles)
			if ok || len(out) != 0 || gone != "" {
				t.Fatalf("fixRolesClear = %v, %q, %v; want no round", out, gone, ok)
			}
			if got := r.events(0, "fix.waits"); len(got) != notes {
				t.Fatalf("fix.waits %+v, want no note at a stop", got)
			}
			if m := r.work(w.ID).CodexMark; m != nil {
				t.Fatalf("the work's mark %+v, want none", m)
			}
		})
	}
}

// The T6 fix-3 review's P3-4: a stop that cancels the tick while a local
// round's work is read is the stop, never a read that cannot tell: the
// round does not start, and the task gets no "codex refusal" wait naming
// `magnum factory codex-never`, a mark nothing lifts.
func TestALocalRoundsReadCutByAStopIsNoWait(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12397")
	gateRuntime(t, r.harness)
	w := r.cfg.WatchFor(task.Repo)
	roles, err := r.e.reviewRoles(task, w, 1, false)
	if err != nil || !r.e.runsCodex(roles) {
		t.Fatalf("the round's roles %v (%v), want a Codex role", roles, err)
	}
	for name, end := range map[string]func(context.Context) (context.Context, context.CancelFunc){
		"cancelled": context.WithCancel,
		"expired": func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Unix(1, 0))
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := end(r.ctx)
			cancel()
			cur := r.reload(task.ID)
			_, _, err := r.e.localRolesClear(ctx, &cur, w, nil, 1, false, roles, false)
			if !errors.Is(err, ctx.Err()) || errors.Is(err, agents.ErrRefusalUnknown) {
				t.Fatalf("localRolesClear = %v, want %v and no unknown read", err, ctx.Err())
			}
			if _, held := errors.AsType[heldError](err); held {
				t.Fatalf("localRolesClear = %v, want no hold", err)
			}
			if got := r.reload(task.ID); got.WaitsWho == waitCodexRefusal || got.CodexNever {
				t.Fatalf("the task waits %q: %q (marked %v), want no codex refusal wait", got.WaitsWho, got.WaitsWhat, got.CodexNever)
			}
		})
	}
}

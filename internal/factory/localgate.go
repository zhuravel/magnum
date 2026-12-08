package factory

// The local rounds' read of their work before a Codex role starts (DECISIONS
// "The agents manager reads a work's Codex sessions before every Codex start
// and text"): a round's own agents manager reads the work's Codex sessions
// before every Codex start and text, which is the safety; the engine reads
// the same work before it launches a round with a Codex role, so a refusal
// one of those sessions holds marks the task (or the PR's work) and the
// round's roles are chosen again without Codex: the round then runs, Claude
// only, where the gate would have refused its Codex judge's start. A read
// that cannot tell holds the round with its reason.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/textx"
)

// waitCodexRefusal is who a round waits on while its work's Codex sessions
// cannot be read for a refusal (the runtime's own wait's word).
const waitCodexRefusal = "codex refusal"

// readWorkRefusal reads, before a local round of roles starts on the work of
// task or PR work work (0 for none), that work's Codex sessions for a
// refusal (Runtime.WorkRefusal), when roles run a Codex role: the refusal
// when one holds it; why, a wait's words, when the read cannot tell;
// stopped, the context's error, when a stop ended the read (the daemon's
// stop, a tick's end: no wait, the round starts at the next tick's read);
// nil, "" and nil when it is clear, when no Codex role runs, or with no
// runtime.
func (e *Engine) readWorkRefusal(ctx context.Context, task, work int64, roles []string) (refusal *agents.RefusedError, why string, stopped error) {
	if e.d.Runtime == nil || !e.runsCodex(roles) {
		return nil, "", nil
	}
	err := e.d.Runtime.WorkRefusal(ctx, task, work)
	if err == nil {
		return nil, "", nil
	}
	if rerr, ok := errors.AsType[*agents.RefusedError](err); ok {
		return rerr, "", nil
	}
	if ctx.Err() != nil {
		return nil, "", err
	}
	return nil, "whether a Codex session of its work holds a refusal cannot be read (" + textx.Clip(textx.FirstLine(scrub.Text(err.Error())), 300) +
		"); its round with a Codex role waits", nil
}

// refusalWhy is why a refusal the read of a round's work found marks it.
func refusalWhy(ref *agents.RefusedError) string {
	return fmt.Sprintf("Codex refused %s in a session of the work (%s)", cmp.Or(ref.Role, "an agent"), cmp.Or(ref.Registry, "the factory's agents store"))
}

// localRolesClear is startRound's read of task t's work before its round of
// roles (chosen by reviewRoles and narrowRoles for watch w, round, the
// cycle cy and second) starts: a refusal marks the task never for Codex
// (markCodexNever) and the roles are chosen again from the marked task, so
// without Codex; a read that cannot tell holds the round (a heldError, the
// task waiting with the reason and its way out); a read a stop ended is the
// context's error, with no wait. It returns the round's roles and whether
// it narrows.
func (e *Engine) localRolesClear(ctx context.Context, t *registry.Task, w *config.Watch, cy *registry.Cycle, round int, second bool,
	roles []string, narrow bool) ([]string, bool, error) {
	ref, why, stopped := e.readWorkRefusal(ctx, t.ID, 0, roles)
	switch {
	case stopped != nil:
		return nil, false, stopped
	case ref != nil:
		if err := e.markCodexNever(ctx, *t, refusalWhy(ref)); err != nil {
			return nil, false, err
		}
		t.CodexNever = true
		out, err := e.reviewRoles(*t, w, round, second)
		if err != nil {
			return nil, false, e.stageFailed(ctx, *t, err)
		}
		out, narrow = e.narrowRoles(*t, cy, out, second)
		return out, narrow, nil
	case why != "":
		what := "the local review: " + why + "; " + runtime.CodexNeverHint
		e.waitOn(ctx, *t, waitCodexRefusal, what)
		return nil, false, heldError{who: waitCodexRefusal, what: what}
	}
	return roles, narrow, nil
}

// fixRolesClear is startFixRound's read of PR work w's work before its
// round of roles starts: a refusal marks the work (markCodex: Codex never
// works on the PR again, and magnum is asked to flag it) and the roles are
// chosen again without Codex (fixRoles for watch, round and the kinds off
// besides); false, with the work's note, when the mark cannot be written or
// the read cannot tell, and the round waits; false with no note when a stop
// ended the read.
func (e *Engine) fixRolesClear(ctx context.Context, w registry.PRWork, watch *config.Watch, round int, off []string,
	roles []string) (out []string, gone string, ok bool) {
	ref, why, stopped := e.readWorkRefusal(ctx, 0, w.ID, roles)
	switch {
	case stopped != nil:
		return nil, "", false
	case ref != nil:
		m := fixwork.CodexMark{Kind: config.KindCodex, Role: ref.Role, Head: w.Head, Detail: textx.Clip(refusalWhy(ref), 300), At: e.now().UTC()}
		if err := e.markCodex(ctx, w, m); err != nil {
			e.fixNote(ctx, w, "local wait: codex mark", "the fix's local round waits: a Codex refusal of its work cannot be marked ("+
				textx.Clip(err.Error(), 200)+")")
			return nil, "", false
		}
		out, gone = e.fixRoles(watch, round, append(slices.Clip(off), config.KindCodex))
		return out, gone, true
	case why != "":
		e.fixNote(ctx, w, "local wait: codex refusal unread", "the fix's local round waits: "+why+"; `magnum codex-flag set "+workKey(w)+
			"` takes Codex off the PR for good")
		return nil, "", false
	}
	return roles, "", true
}

// workSessionsOf is a local round's read of the Codex sessions of its work,
// task's or PR work work's (evalrun.LocalCase.Sessions: Runtime.WorkSessions),
// which its agents manager reads before every Codex start and text; nil with
// no runtime (the round reads the task's in the factory's agents store
// itself).
func (e *Engine) workSessionsOf(task, work int64) func(context.Context) ([]agents.WorkSession, error) {
	rt := e.d.Runtime
	if rt == nil {
		return nil
	}
	return func(ctx context.Context) ([]agents.WorkSession, error) { return rt.WorkSessions(ctx, task, work) }
}

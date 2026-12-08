package factory

// `magnum factory codex-never <task>`: your mark of a task never for Codex
// (the factory's counterpart of `magnum codex-flag set`), through the
// requests table: the way out of a read of the task's Codex sessions that
// stays unknown (a marked line past the read's cap, a day folder the daemon
// may not list), whose wait names it (runtime.CodexNeverHint), and your
// word that Codex never works on the task again for any reason of yours.
// The mark is the one a refusal sets (markCodexNever): the task's Codex
// roles run as their fallbacks from its next pass, a local round with a
// Codex role in flight is cancelled and runs again without it, the tasks
// that hold its code are marked too, and magnum is asked to flag the PRs
// the task is tied to. Nothing lifts it.

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/textx"
)

// ReqCodexNever is your mark of a task never for Codex.
const ReqCodexNever = "codex_never"

// CodexNeverPayload is a ReqCodexNever: task TaskID is marked never for
// Codex, for Why (your words, "" for none). Surface is where you asked.
type CodexNeverPayload struct {
	TaskID       int64
	Why, Surface string
}

// codexNeverRequest marks task p.TaskID never for Codex (the file's doc):
// a task marked already is left as it is, and the answer says so; a wait
// on the read of its Codex sessions ends with the mark.
func (e *Engine) codexNeverRequest(ctx context.Context, p CodexNeverPayload) (string, error) {
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	if t.CodexNever {
		return TaskKey(t) + " is marked never for Codex already", nil
	}
	why := "you marked it never for Codex"
	if w := strings.TrimSpace(p.Why); w != "" {
		why += ": " + textx.Clip(textx.FirstLine(w), 200)
	}
	if err := e.markCodexNever(ctx, t, why); err != nil {
		return "", err
	}
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return "", err
	}
	if cur.WaitsWho == waitCodexRefusal { // the read's wait: the mark is its way out
		e.waitOn(ctx, cur, "", "")
	}
	_ = e.askTaskFlags(ctx, cur, "", "", cmp.Or(cur.HeadSHA, t.HeadSHA)) // once per task and PR; a failure is said in its event
	e.Kick()
	return fmt.Sprintf("marked %s never for Codex: its Codex roles run as their fallbacks, and magnum is asked to flag its PRs", TaskKey(t)), nil
}

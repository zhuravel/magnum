package slots

import (
	"context"
	"sync"
)

// ScriptRuns are the script lists of a pool (setup, post_checkout, reset_db)
// that really ran in one call of the Manager, in order: a step that found
// nothing to do, or that an earlier call completed, is not among them. The
// engine reads them to tell a step that passed from one that was skipped.
type ScriptRuns struct {
	mu     sync.Mutex
	runs   []ScriptRun
	parent *ScriptRuns // the watch around this one, which sees its runs too
}

// ScriptRun is one run of a script list and its error.
type ScriptRun struct {
	Step string // "setup", "deps" (post_checkout, by a provisioning too) or "reset_db"
	Err  error
}

type scriptRunsKey struct{}

// WatchScripts is ctx for one call of the Manager whose script runs are
// noted.
func WatchScripts(ctx context.Context) (context.Context, *ScriptRuns) {
	r := &ScriptRuns{}
	r.parent, _ = ctx.Value(scriptRunsKey{}).(*ScriptRuns)
	return context.WithValue(ctx, scriptRunsKey{}, r), r
}

// NoteScripts notes a run of step's scripts for the watcher of ctx, if any.
func NoteScripts(ctx context.Context, step string, err error) {
	r, _ := ctx.Value(scriptRunsKey{}).(*ScriptRuns)
	if step == "post_checkout" {
		step = "deps"
	}
	for ; r != nil; r = r.parent {
		r.mu.Lock()
		r.runs = append(r.runs, ScriptRun{step, err})
		r.mu.Unlock()
	}
}

// Last is each step's last run.
func (r *ScriptRuns) Last() map[string]error {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]error{}
	for _, run := range r.runs {
		out[run.Step] = run.Err
	}
	return out
}

// Failed is the step whose run ended the call, "" when none failed last.
func (r *ScriptRuns) Failed() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.runs); n > 0 && r.runs[n-1].Err != nil {
		return r.runs[n-1].Step
	}
	return ""
}

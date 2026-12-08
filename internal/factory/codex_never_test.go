package factory

import (
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The T6 fix-2 review's P3-2: a read of a task's Codex sessions that stays
// unknown holds the task's Codex roles; your `magnum factory codex-never`
// is its way out. The request marks the task never for Codex with your
// words (a codex_never event), ends the read's wait, and is answered; a
// task marked already is left as it is.
func TestYourCodexNeverMarksTheTaskAndEndsTheReadsWait(t *testing.T) {
	h := newHarness(t)
	task := h.task("PR-12394", registry.TaskActive, "investigate")
	if err := h.reg.TransitionTask(h.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) {
		u.Set("waits_who", waitCodexRefusal)
		u.Set("waits_what", "the Codex sessions of PR-12394 cannot be read for a refusal: permission denied")
	}); err != nil {
		t.Fatal(err)
	}
	q := h.ask(ReqCodexNever, CodexNeverPayload{TaskID: task.ID, Why: "its marked line is past the read's cap", Surface: "cli"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "marked PR-12394 never for Codex") {
		t.Fatalf("request %s: %q, want the mark's answer", q.State, q.Result)
	}
	got := h.reload(task.ID)
	if !got.CodexNever || got.WaitsWho == waitCodexRefusal {
		t.Fatalf("task marked %v, waits %q: %q; want it marked and the read's wait ended", got.CodexNever, got.WaitsWho, got.WaitsWhat)
	}
	evs := h.events(task.ID, "codex_never")
	if !slices.ContainsFunc(evs, func(ev registry.Event) bool {
		return strings.Contains(ev.Text, "you marked it never for Codex: its marked line is past the read's cap")
	}) {
		t.Fatalf("codex_never events %+v, want your words", evs)
	}
	q = h.ask(ReqCodexNever, CodexNeverPayload{TaskID: task.ID, Surface: "cli"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "already") || len(h.events(task.ID, "codex_never")) != len(evs) {
		t.Fatalf("a second mark: %s %q, want it left as it is", q.State, q.Result)
	}
}

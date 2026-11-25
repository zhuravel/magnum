package factory

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// codexPlanner makes fx-cause, a Codex role, the planner of the rig's bug
// kind (its report stage's role), so a recommendation turn asks it; without
// fallback it has no codex_fallback.
func (h *harness) codexPlanner(fallback bool) {
	h.t.Helper()
	k := h.cfg.Factory.Kinds["bug"]
	k.Stages = slices.Clone(k.Stages)
	for i, st := range k.Stages {
		if st.Type == config.FactoryStageAgents && st.End == config.FactoryEndReport {
			k.Stages[i].Roles = []string{"fx-cause"}
		}
	}
	h.cfg.Factory.Kinds["bug"] = k
	if r, ok := h.cfg.FactoryRole("fx-cause"); !ok || r.AgentKind() != config.KindCodex {
		h.t.Fatalf("fx-cause is %+v, want a Codex role", r)
	}
	if !fallback {
		delete(h.cfg.Factory.CodexFallback, "fx-cause")
	}
}

// markNever marks task never for Codex, as a refusal does.
func (h *harness) markNever(task registry.Task) registry.Task {
	h.t.Helper()
	if err := h.reg.TransitionTask(h.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		h.t.Fatal(err)
	}
	return h.reload(task.ID)
}

// formsEvents are task's events of a recommendation turn that began.
func (h *harness) formsEvents(task registry.Task) []registry.Event {
	h.t.Helper()
	var out []registry.Event
	for _, ev := range h.events(task.ID, "questions") {
		if strings.Contains(ev.Text, " forms the recommendation, up to ") {
			out = append(out, ev)
		}
	}
	return out
}

// A recommendation turn honors the Codex rules through codexflag's one
// check: on a task marked never for Codex, a planner of Codex kind with no
// codex_fallback starts no turn, and the card says why, once, in place of
// "forming"; no later tick starts it.
func TestARecommendationRoleOffForTheTaskStartsNoTurn(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion))
	r.codexPlanner(false)
	task, _ := r.reviewTask("PR-12631")
	task = r.markNever(task)
	r.toStopAtLimit(task, 1)
	if asks := r.rt.askCalls(); len(asks) != 0 {
		t.Fatalf("asks %+v, want none: fx-cause is off for the task", asks)
	}
	want := "fx-cause is off for this task (it runs on Codex, which never works on PR-12631 again, and [factory] codex_fallback names no role for it)"
	if forming, why, rec := r.cardQuestion(task); forming != "" || rec != -1 || why != want {
		t.Fatalf("the card forms %q, recommends %d (%q), want no turn and why: %q", forming, rec, why, want)
	}
	if evs := r.formsEvents(task); len(evs) != 0 {
		t.Fatalf("a turn began: %+v", evs)
	}
	r.run(3, nil)
	if asks := r.rt.askCalls(); len(asks) != 0 || len(r.formsEvents(task)) != 0 {
		t.Fatalf("asks %+v after more ticks, want none: a question gets one turn", asks)
	}
	if got := r.reload(task.ID); got.WaitsWhat != stopWait {
		t.Errorf("task waits %q, want the question", got.WaitsWhat)
	}
}

// A Codex refusal of the recommendation turn (its Codex role, on the
// task's liaison's row: the runtime's refusal on the liaison's surface)
// marks the task never for Codex as a stage agent's refusal does, asks
// magnum to flag each PR the task is tied to, once, and ends the turn at
// the next tick, the card saying why and the role's session parked; no
// stage takes it as a run of its own.
func TestACodexRefusalOfTheRecommendationTurnMarksTheTaskAndAsksForItsPRsFlags(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion))
	reqs := &fakeMagnumRequests{}
	r.deps.MagnumRequests, r.e.d.MagnumRequests = reqs, reqs
	r.codexPlanner(true)
	task, _ := r.reviewTask("PR-12632")
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 7}); err != nil {
		t.Fatal(err)
	}
	w, err := r.reg.EnsurePRWork(r.ctx, "example/shop", 8)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(task.ID) }); err != nil {
		t.Fatal(err)
	}
	r.toStopAtLimit(task, 1)
	if asks := r.rt.askCalls(); len(asks) != 1 || asks[0].role != "fx-cause" {
		t.Fatalf("asks %+v, want one of fx-cause", asks)
	}
	r.rt.mu.Lock()
	r.rt.events = append(r.rt.events, runtime.Event{TaskID: task.ID, Role: "fx-cause", RunID: "r-recommend-1", Kind: runtime.EventRefused,
		Reason: "codex: this content was flagged for possible cybersecurity risk", Surface: runtime.SurfaceLiaison})
	r.rt.mu.Unlock()
	r.e.observe(r.ctx)
	r.rt.mu.Lock()
	r.rt.events = nil
	r.rt.mu.Unlock()
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the refused turn's task is not marked never for Codex")
	}
	if box := r.e.inbox[task.ID]; len(box) != 0 {
		t.Fatalf("the task's inbox %+v, want the refusal kept from its stage", box)
	}
	flagRequests := func() []engine.CodexFlagPayload {
		var out []engine.CodexFlagPayload
		for _, q := range reqs.ofKind(engine.ReqCodexFlag) {
			var p engine.CodexFlagPayload
			if err := json.Unmarshal([]byte(q.payload), &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
		return out
	}
	got := flagRequests()
	if len(got) != 2 {
		t.Fatalf("codex-flag requests %+v, want one for each of the task's two PRs", got)
	}
	for i, n := range []int{7, 8} {
		if q := got[i]; q.Repo != "example/shop" || q.Number != n || q.By != codexFlagBy || q.Role != "fx-cause" || q.Run != "r-recommend-1" {
			t.Fatalf("the request for #%d is %+v, want the factory's naming fx-cause's refused run", n, q)
		}
	}
	r.run(1, nil)
	want := "fx-cause is off for this task (it runs on Codex, which never works on PR-12632 again: the task's mark never for Codex stays for good)"
	if forming, why, rec := r.cardQuestion(task); forming != "" || rec != -1 || why != want {
		t.Fatalf("the card forms %q, recommends %d (%q), want the turn ended: %q", forming, rec, why, want)
	}
	if ends := r.rt.endAskCalls(); !slices.Contains(ends, itoa(task.ID)+"/fx-cause") {
		t.Fatalf("parks %q, want the refused role's", ends)
	}
	r.run(2, nil)
	if n := len(flagRequests()); n != 2 {
		t.Errorf("%d codex-flag requests after more ticks, want the first two", n)
	}
	if n := len(r.rt.askCalls()); n != 1 {
		t.Errorf("%d asks, want the one: a question gets one turn", n)
	}
}

// The engine gives the runtime its one check of the roles Ask starts
// (New): a Codex role for a task whose PR magnum flagged is off for the
// task, naming the flag; one of Claude passes; an unreadable flag holds the
// Codex one (a wait); and on a task marked never for Codex, a Codex role is
// off.
func TestTheEngineGuardsTheRuntimesAsks(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	guard := r.rt.askGuardOf()
	if guard == nil {
		t.Fatal("New gave the runtime no check of its asks")
	}
	task := r.task("PR-99080", registry.TaskActive, "local_review")
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: shopPR.Repo, Number: shopPR.Number}); err != nil {
		t.Fatal(err)
	}
	codexRole := config.Role{Name: "fx-cause", Kind: config.KindCodex}
	claudeRole := config.Role{Name: "fx-judge", Kind: config.KindClaude}
	if err := guard(r.ctx, task, codexRole); err != nil {
		t.Fatalf("a Codex role for a task whose PR has no flag: %v", err)
	}
	r.magnum.flag(shopPR, &magnumFlag)
	var off *offForTask
	err := guard(r.ctx, task, codexRole)
	if !errors.As(err, &off) || !strings.HasPrefix(err.Error(), "fx-cause is off for this task (it runs on Codex, and example/shop#7 is flagged "+
		"(Codex flagged · judge claude-judge): Codex never works on it again; magnum's flag keeps it off") {
		t.Fatalf("a Codex role for a task whose PR is flagged: %v, want it off naming the flag", err)
	}
	if err := guard(r.ctx, task, claudeRole); err != nil {
		t.Fatalf("a Claude role for a task whose PR is Codex-flagged: %v", err)
	}
	r.magnum.flag(shopPR, nil)
	r.magnum.failFlags(errors.New("database is locked"))
	var wait *runtime.WaitError
	if err := guard(r.ctx, task, codexRole); !errors.As(err, &wait) {
		t.Fatalf("a Codex role while the flag cannot be read: %v, want a wait", err)
	}
	if err := guard(r.ctx, task, claudeRole); err != nil {
		t.Fatalf("a Claude role while the flag cannot be read: %v", err)
	}
	r.magnum.failFlags(nil)
	if err := guard(r.ctx, r.markNever(task), codexRole); !errors.As(err, &off) || !strings.Contains(err.Error(), "never works on PR-99080 again") {
		t.Fatalf("a Codex role for a task marked never for Codex: %v, want it off", err)
	}
}

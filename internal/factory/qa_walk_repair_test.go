package factory

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// oldVerdictStop is an older build's stop on the verdict of task's newest
// run: "the fx-qa agent wrote no valid <run>/verdict.json", with no why.
func oldVerdictStop(run qaRun) string {
	return "the fx-qa agent wrote no valid " + path.Join(run.Dir, qaVerdictFile)
}

// stopOnOldVerdict is a QA walk an older build refused: the walker saved
// the pages of v (probes names each one's fixture) and wrote v as its
// verdict, and the factory sent the task to you with that build's words,
// which name the verdict alone; the stop's teardown recorded the run
// interrupted by its task. edit, when set, changes the run's folder before
// the verdict is written.
func (r *qaRig) stopOnOldVerdict(key string, v QAVerdict, probes map[string]string, edit func(runPath string, run qaRun)) (registry.Task, qaRun) {
	r.t.Helper()
	task, _ := r.qaTask(key)
	r.toWalker(task)
	run := r.savePages(task, v, probes)
	if edit != nil {
		edit(r.runDir(task.ID, run.N, run.Head), run)
	}
	r.writeVerdict(task, run, v)
	r.e.toOperator(r.ctx, r.reload(task.ID), oldVerdictStop(run), "an agent needs you")
	if res := r.qaResult(task.ID, run.N, run.Head); res.Outcome != QAOutcomeInterrupted || res.Cut != qaCutTask {
		r.t.Fatalf("run %d's result %+v, want interrupted by its task", run.N, res)
	}
	got := r.reload(task.ID)
	if got.State != registry.TaskNeedsYou || got.WaitsWhat != oldVerdictStop(run) {
		r.t.Fatalf("task %s waits %q, want an older build's stop on its verdict", got.State, got.WaitsWhat)
	}
	return got, run
}

// walkRepaired reports whether task id's folder holds the live repair's mark.
func (r *qaRig) walkRepaired(id int64) bool {
	_, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(id), qaWalkRepairFile))
	return err == nil
}

// walkRepairEvent is what the live repair's go-on says, once per go-on.
const walkRepairEvent = "that an older build refused and that reads valid now: the factory lets it go on once by itself"

// The live repair: a task an older build sent to you on its walker's
// verdict, whose verdict reads valid now (the factory's own Chrome profile
// that pushed its count over 30 was deleted with the stop), goes on once at
// the new build's first tick, with an event naming the evidence and a mark
// in its folder, and QA decides from that walk: a clean one passes the
// stage with no walk more. A task stopped so after that tick waits for the
// next start's first tick.
func TestAQAWalkAnOlderBuildRefusedGoesOnOnceAtTheFirstTick(t *testing.T) {
	r := newQARig(t)
	task, run := r.stopOnOldVerdict("PR-12464", oneSecurityPage(), map[string]string{"P1": "clean-tooltip.json"}, nil)
	walks, servers := len(r.rt.promptsTo("fx-qa")), len(r.copies.log().started)
	r.restartDaemon()
	r.tick()
	if got := r.reload(task.ID); got.State == registry.TaskNeedsYou {
		t.Fatalf("the task still needs you: %q", got.WaitsWhat)
	}
	if !r.walkRepaired(task.ID) {
		t.Fatal("no mark of the repair")
	}
	if texts := r.qaEventTexts(task.ID); !hasText(texts, "QA run 1's walker wrote a verdict.json of 1 page "+walkRepairEvent) {
		t.Fatalf("qa events %q, want the go-on naming its evidence", texts)
	}
	dir := r.layout.FactoryTaskDir(task.ID)
	if sum, ok := readQASummary(dir); !ok || sum.Run != run.N || sum.Outcome != QAOutcomeClean || sum.Head != run.Head {
		t.Fatalf("qa-summary.json %+v (%v), want run %d's walk clean", sum, ok, run.N)
	}
	r.run(6, func() bool { return r.reload(task.ID).Stage != "qa" })
	if got := r.reload(task.ID); got.Stage == "qa" || got.State == registry.TaskNeedsYou {
		t.Fatalf("task %s at %s waits %q, want past QA", got.State, got.Stage, got.WaitsWhat)
	}
	if n, m := len(r.rt.promptsTo("fx-qa")), len(r.copies.log().started); n != walks || m != servers {
		t.Fatalf("the walker got %d prompts and %d servers started, want %d and %d: no walk more", n, m, walks, servers)
	}

	// Another task stopped so after this start's first tick: no later tick of
	// the start lets it go on, the next start's first tick does.
	other, _ := r.stopOnOldVerdict("PR-12465", oneSecurityPage(), map[string]string{"P1": "clean-tooltip.json"}, nil)
	for range 2 {
		r.tick()
	}
	if got := r.reload(other.ID); got.State != registry.TaskNeedsYou || r.walkRepaired(other.ID) {
		t.Fatalf("task %s waits %q, want it still needing you, unmarked: the repair lists at a start's first tick", got.State, got.WaitsWhat)
	}
	r.restartDaemon()
	r.tick()
	if got := r.reload(other.ID); got.State == registry.TaskNeedsYou || !r.walkRepaired(other.ID) {
		t.Fatalf("task %s waits %q, want it gone on at the next start's first tick", got.State, got.WaitsWhat)
	}
}

// The walk the repair takes is decided as its end would have been: one that
// could not reach a state goes back to you with QA's own reason, and one
// with a defect that blocks hands it to the writer; neither walks again.
func TestTheLiveRepairDecidesQAFromTheWalkThatStopped(t *testing.T) {
	r := newQARig(t)
	v := oneSecurityPage()
	v.Blocked = []QABlocked{{What: "the passkey autofill list", Why: "headless Chrome draws no autofill", Check: "A1"}}
	task, run := r.stopOnOldVerdict("PR-12466", v, map[string]string{"P1": "clean-tooltip.json"}, nil)
	walks := len(r.rt.promptsTo("fx-qa"))
	r.restartDaemon()
	r.tick()
	if !r.walkRepaired(task.ID) || !hasText(r.qaEventTexts(task.ID), walkRepairEvent) {
		t.Fatal("the repair did not let the task go on")
	}
	got := r.toYou(task)
	for _, want := range []string{"QA could not reach 1 state", "the passkey autofill list (headless Chrome draws no autofill)",
		fmt.Sprintf("`magnum factory retry %d` walks once more", task.ID)} {
		if !strings.Contains(got.WaitsWhat, want) {
			t.Errorf("the task waits %q, want %q in it", got.WaitsWhat, want)
		}
	}
	if res := r.qaResult(task.ID, run.N, run.Head); res.Outcome != QAOutcomeUnavailable || len(res.Blocked) != 1 || res.Pages != 1 {
		t.Fatalf("run %d's result %+v, want its walk unavailable with the state it missed", run.N, res)
	}
	if n := len(r.rt.promptsTo("fx-qa")); n != walks {
		t.Fatalf("the walker got %d prompts, want %d: no walk more", n, walks)
	}

	c := newQARig(t)
	defects, drun := c.stopOnOldVerdict("PR-12467", oneSecurityPage(), map[string]string{"P1": "escaped-tooltip.json"}, nil)
	cwalks := len(c.rt.promptsTo("fx-qa"))
	c.restartDaemon()
	c.run(6, func() bool { return len(c.rt.promptsTo("fx-writer")) > 0 })
	if res := c.qaResult(defects.ID, drun.N, drun.Head); res.Outcome != QAOutcomeDefects || len(res.Blocking) == 0 {
		t.Fatalf("run %d's result %+v, want its walk's defects", drun.N, res)
	}
	if len(c.rt.promptsTo("fx-writer")) == 0 || len(c.rt.promptsTo("fx-qa")) != cwalks {
		t.Fatalf("the writer got %d prompts and the walker %d, want the writer's fix and no walk more",
			len(c.rt.promptsTo("fx-writer")), len(c.rt.promptsTo("fx-qa")))
	}
}

// A stop the repair cannot take stays yours, unmarked: a verdict that still
// does not read (a probe of another run), a stop of this build (its words
// name why: you saw it), and a task an earlier start repaired.
func TestAQAStopTheLiveRepairCannotTakeStaysYours(t *testing.T) {
	r := newQARig(t)
	v := oneSecurityPage()
	probes := map[string]string{"P1": "clean-tooltip.json"}
	invalid, _ := r.stopOnOldVerdict("PR-12468", v, probes, func(runPath string, run qaRun) {
		b, err := os.ReadFile(filepath.Join(runPath, v.Pages[0].Probe))
		if err != nil {
			t.Fatal(err)
		}
		r.runFile(runPath, v.Pages[0].Probe, strings.Replace(string(b), `"`+run.Nonce+`"`, `"0ther"`, 1))
	})
	ours, run := r.stopOnOldVerdict("PR-12469", v, probes, nil)
	now := oldVerdictStop(run) + ": 41 shots in its folder: at most 30"
	if err := r.reg.TransitionTask(r.ctx, ours.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("waits_what", now) }); err != nil {
		t.Fatal(err)
	}
	marked, _ := r.stopOnOldVerdict("PR-12470", v, probes, nil)
	r.taskFile(marked.ID, qaWalkRepairFile, `{"run": 1}`)
	r.restartDaemon()
	for range 2 {
		r.tick()
	}
	for _, task := range []registry.Task{invalid, ours, marked} {
		if got := r.reload(task.ID); got.State != registry.TaskNeedsYou {
			t.Errorf("task %s is %s waiting %q, want it still needing you", task.JiraKey, got.State, got.WaitsWhat)
		}
		if hasText(r.qaEventTexts(task.ID), walkRepairEvent) {
			t.Errorf("task %s went on by the repair", task.JiraKey)
		}
	}
	for _, task := range []registry.Task{invalid, ours} {
		if r.walkRepaired(task.ID) {
			t.Errorf("task %s is marked as repaired", task.JiraKey)
		}
	}
	if got := r.reload(ours.ID).WaitsWhat; got != now {
		t.Errorf("task %s waits %q, want %q kept", ours.JiraKey, got, now)
	}
}

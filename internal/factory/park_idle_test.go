package factory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// movedTo puts task t in state, waiting on who for what, and returns it.
func (h *harness) movedTo(t registry.Task, state, who, what string) registry.Task {
	h.t.Helper()
	if err := h.reg.TransitionTask(h.ctx, t.ID, nil, state, func(u *registry.TaskUpdate) {
		u.Set("waits_who", who)
		u.Set("waits_what", what)
	}); err != nil {
		h.t.Fatal(err)
	}
	return h.reload(t.ID)
}

// A task that waits on you, or on nothing the factory runs (its PR open, a
// usage limit's reset), has its idle agents parked after [factory]
// park_idle_after; a task the factory works on, queued or ended does not.
// The runtime decides who is idle (runtime ParkIdle): the engine only picks
// the tasks and says so when something parked.
func TestTheIdleParkIsAskedOfTheTasksThatWaitAndOfNoOther(t *testing.T) {
	h := newHarness(t)
	h.stage(config.FactoryStageAgents, idleStage)
	needsYou := h.movedTo(h.task("PR-1", "active", "investigate"), registry.TaskNeedsYou, "you", "3 questions")
	published := h.movedTo(h.task("PR-2", "active", "investigate"), registry.TaskPublished, "", "")
	usageWait := h.movedTo(h.task("PR-3", "active", "investigate"), registry.TaskActive, "usage", "claude is paused until 14:00")
	usageWaiting := h.movedTo(h.task("PR-4", "active", "investigate"), registry.TaskWaiting, "login", "claude is logged out")
	h.task("PR-5", "active", "investigate") // at work
	h.movedTo(h.task("PR-6", "active", "investigate"), registry.TaskWaiting, "copy", "no copy free")
	h.movedTo(h.task("PR-7", "active", "investigate"), registry.TaskWaiting, "precheck", "the factory's checks run")
	h.movedTo(h.task("PR-8", "active", "investigate"), registry.TaskDone, "", "")
	h.movedTo(h.task("PR-9", "active", "investigate"), registry.TaskStopped, "", "")

	h.tick()

	var asked []int64
	for _, c := range h.rt.idleParkCalls() {
		if c.after != 15*time.Minute {
			t.Errorf("ParkIdle(task %d) asked for %v, want [factory] park_idle_after (15m)", c.task, c.after)
		}
		asked = append(asked, c.task)
	}
	slices.Sort(asked)
	want := []int64{needsYou.ID, published.ID, usageWait.ID, usageWaiting.ID}
	slices.Sort(want)
	if !slices.Equal(asked, want) {
		t.Fatalf("ParkIdle asked of tasks %v, want %v (needs you, published, and the two waiting on a limit or a login)", asked, want)
	}
}

// park_idle_after 0 turns the idle park off: nothing is asked.
func TestAZeroParkIdleAfterAsksNothing(t *testing.T) {
	h := newHarness(t)
	h.stage(config.FactoryStageAgents, idleStage)
	h.cfg.Factory.ParkIdleAfter.Duration = 0
	h.movedTo(h.task("PR-1", "active", "investigate"), registry.TaskNeedsYou, "you", "3 questions")

	h.tick()

	if got := h.rt.idleParkCalls(); len(got) != 0 {
		t.Fatalf("ParkIdle asked %v with park_idle_after 0", got)
	}
}

// A park that took a session is an event of its task, with the idle time
// and what the task waits on; a call that parked nothing says nothing; one
// that met an agent at work (agents.ErrBusy) is tried again at the next
// tick without a word; any other failure is said once for as long as it
// goes on.
func TestTheIdleParkSaysWhatItParkedAndAFailureOnce(t *testing.T) {
	h := newHarness(t)
	h.stage(config.FactoryStageAgents, idleStage)
	task := h.movedTo(h.task("PR-1", "active", "investigate"), registry.TaskNeedsYou, "you", "3 questions")

	h.tick() // parks nothing
	h.rt.setIdlePark(false, fmt.Errorf("park: %w", agents.ErrBusy))
	h.clock.Add(time.Minute)
	h.tick()
	if evs := h.events(task.ID, "park"); len(evs) != 0 {
		t.Fatalf("park events %+v while nothing parked or an agent worked", evs)
	}

	h.rt.setIdlePark(false, errors.New("herdr could not close the workspace"))
	for range 3 {
		h.clock.Add(time.Minute)
		h.tick()
	}
	evs := h.events(task.ID, "park")
	if len(evs) != 1 || evs[0].Phase != registry.PhaseFail || !strings.Contains(evs[0].Text, "herdr could not close the workspace") {
		t.Fatalf("park events %+v over three failing ticks, want the failure said once", evs)
	}

	h.rt.setIdlePark(true, nil)
	h.clock.Add(time.Minute)
	h.tick()
	evs = h.events(task.ID, "park")
	if len(evs) != 2 || evs[1].Phase != registry.PhaseOK || !strings.Contains(evs[1].Text, "idle for 15 minutes") ||
		!strings.Contains(evs[1].Text, "waits on you") {
		t.Fatalf("park events %+v, want an ok one naming the idle time and the wait", evs)
	}

	h.rt.setIdlePark(false, errors.New("herdr could not close the workspace"))
	h.clock.Add(time.Minute)
	h.tick()
	if evs = h.events(task.ID, "park"); len(evs) != 3 || evs[2].Phase != registry.PhaseFail {
		t.Fatalf("park events %+v, want a failure after a park that worked said again", evs)
	}
}

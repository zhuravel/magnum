package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
)

// fixLoop writes the factory's registry with a fix loop at work on
// example/shop#7 (its PR work row in phase fixing, cycle 1) and returns the
// registry and the row's id.
func fixLoop(t *testing.T, dt *daemonGroupTest) (*registry.Registry, int64) {
	t.Helper()
	return fixLoopIn(t, dt, registry.PRWorkFixing)
}

// fixLoopIn is fixLoop with the loop in phase.
func fixLoopIn(t *testing.T, dt *daemonGroupTest, phase string) (*registry.Registry, int64) {
	t.Helper()
	reg := registrytest.OpenFile(t, dt.ctx.Layout.FactoryDB(), registry.Options{})
	w, err := reg.EnsurePRWork(t.Context(), "example/shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpdatePRWork(t.Context(), w.ID, []string{registry.PRWorkIdle}, phase, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 3)
	}); err != nil {
		t.Fatal(err)
	}
	return reg, w.ID
}

// A restart of the factory daemon lands in the middle of a fix only while
// the loop holds an agent or a push: fixing (the fixer's turn),
// local_review (a local round of the fix cycle) and pushing (the push and
// its confirmation). There `factory install` refuses and `--drain` waits
// until the loop leaves the phase. A loop that is queued (for
// fix_max_active or a copy), waits for magnum's re-review or waits for you
// (held) holds neither, so install goes on and the drain does not wait for
// it, and idle is no work.
func TestTheDrainWaitsOnlyForAPhaseWithAnAgentOrAPush(t *testing.T) {
	for _, tc := range []struct {
		phase string
		waits bool
	}{
		{registry.PRWorkIdle, false}, {registry.PRWorkQueued, false}, {registry.PRWorkFixing, true}, {registry.PRWorkLocalReview, true},
		{registry.PRWorkPushing, true}, {registry.PRWorkReviewing, false}, {registry.PRWorkHeld, false},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			named := "fix loop of example/shop#7 (" + tc.phase + ", cycle 1"
			dt, _ := factoryInstallTest(t)
			writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
			fixLoopIn(t, dt, tc.phase)
			code := dt.run("factory", "install")
			switch {
			case tc.waits && (code != 1 || !strings.Contains(dt.stderr.String(), named)):
				t.Fatalf("install: exit %d, stderr %s; want the refusal naming %q", code, dt.stderr, named)
			case !tc.waits && (code != 0 || reloads(dt) != 1):
				t.Fatalf("install: exit %d, %d reloads, stderr %s; want the job reloaded at once", code, reloads(dt), dt.stderr)
			}

			dt, _ = factoryInstallTest(t)
			l := dt.ctx.Layout
			writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
			reg, id := fixLoopIn(t, dt, tc.phase)
			sleeps := 0
			daemonSys.Sleep = func(context.Context, time.Duration) error {
				sleeps++
				v, _ := factory.ReadDrain(l)
				switch sleeps {
				case 1: // the daemon's tick took the drain
					writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v, Work: []factory.WorkItem{}})
				case 3: // the loop left its phase
					if err := reg.UpdatePRWork(t.Context(), id, nil, registry.PRWorkReviewing, nil); err != nil {
						t.Errorf("the loop's move: %v", err)
					}
				}
				return nil
			}
			if code := dt.run("factory", "install", "--drain"); code != 0 || reloads(dt) != 1 {
				t.Fatalf("install --drain: exit %d, %d reloads, stderr %s", code, reloads(dt), dt.stderr)
			}
			out := dt.stdout.String()
			if tc.waits {
				actContains(t, out, named, "drained after 15s: nothing in flight")
				return
			}
			actContains(t, out, "drained after 5s: nothing in flight")
			if strings.Contains(out, "fix loop") {
				t.Fatalf("the drain named a loop that holds no agent and no push:\n%s", out)
			}
		})
	}
}

// A fix loop on one of your PRs is work in flight: `factory install
// --drain` waits for it, as for a local review round, and reloads the job
// only once the daemon holds the drain and the loop's PR work row is idle
// again; the progress names the loop.
func TestInstallDrainWaitsForAFixJob(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	l := dt.ctx.Layout
	writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
	reg, id := fixLoop(t, dt)
	sleeps := 0
	daemonSys.Sleep = func(context.Context, time.Duration) error {
		sleeps++
		v, _ := factory.ReadDrain(l)
		switch sleeps {
		case 1: // the daemon's tick took the drain; the fixer is at work
			writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v, Work: []factory.WorkItem{}})
		case 3: // the loop ended at its cycle's end
			if err := reg.UpdatePRWork(t.Context(), id, nil, registry.PRWorkIdle, nil); err != nil {
				t.Errorf("the loop's end: %v", err)
			}
		}
		if sleeps < 3 && reloads(dt) != 0 {
			t.Errorf("sleep %d: the job was reloaded while the fix loop ran", sleeps)
		}
		return nil
	}

	if code := dt.run("factory", "install", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "waiting for 1 background job(s) in flight", "fix loop of example/shop#7 (fixing, cycle 1",
		"drained after 15s: nothing in flight")
	if reloads(dt) != 1 {
		t.Fatalf("bootstrap calls %d, want the job reloaded once", reloads(dt))
	}

	// The merge of a PR's parent at work, off the loop (the engine's reboot
	// drain test's merge half): the drain waits for it and names it.
	t.Run("a merge of the parent", func(t *testing.T) {
		dt, _ := factoryInstallTest(t)
		l := dt.ctx.Layout
		merge := []factory.WorkItem{{Kind: factory.WorkMerge, What: "merge of the parent of example/shop#7", Since: time.Now()}}
		writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Work: merge})
		reg, id := fixLoop(t, dt)
		sleeps := 0
		daemonSys.Sleep = func(context.Context, time.Duration) error {
			sleeps++
			v, _ := factory.ReadDrain(l)
			switch sleeps {
			case 1: // the daemon's tick took the drain; the merge runs
				writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v, Work: merge})
			case 3: // the merge ended, and its loop with it
				writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v, Work: []factory.WorkItem{}})
				if err := reg.UpdatePRWork(t.Context(), id, nil, registry.PRWorkIdle, nil); err != nil {
					t.Errorf("the loop's end: %v", err)
				}
			}
			if sleeps < 3 && reloads(dt) != 0 {
				t.Errorf("sleep %d: the job was reloaded while the merge ran", sleeps)
			}
			return nil
		}
		if code := dt.run("factory", "install", "--drain"); code != 0 {
			t.Fatalf("exit %d, stderr %s", code, dt.stderr)
		}
		actContains(t, dt.stdout.String(), "merge of the parent of example/shop#7", "drained after 15s: nothing in flight")
		if reloads(dt) != 1 {
			t.Fatalf("bootstrap calls %d, want the job reloaded once", reloads(dt))
		}
	})

	// The push of a merge held for your y, off the loop in phase pushing
	// (T4c.2, the engine's reboot drain test of the held push): the drain
	// waits for it and names it.
	t.Run("the push of a held merge", func(t *testing.T) {
		dt, _ := factoryInstallTest(t)
		l := dt.ctx.Layout
		push := []factory.WorkItem{{Kind: factory.WorkMerge, What: "push of the held merge of example/shop#7 (Workflows token)", Since: time.Now()}}
		writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Work: push})
		reg, id := fixLoopIn(t, dt, registry.PRWorkPushing)
		sleeps := 0
		daemonSys.Sleep = func(context.Context, time.Duration) error {
			sleeps++
			v, _ := factory.ReadDrain(l)
			switch sleeps {
			case 1: // the daemon's tick took the drain; the push runs
				writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v, Work: push})
			case 3: // the push ended, and its phase with it
				writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v, Work: []factory.WorkItem{}})
				if err := reg.UpdatePRWork(t.Context(), id, nil, registry.PRWorkHeld, nil); err != nil {
					t.Errorf("the push's end: %v", err)
				}
			}
			if sleeps < 3 && reloads(dt) != 0 {
				t.Errorf("sleep %d: the job was reloaded while the held merge's push ran", sleeps)
			}
			return nil
		}
		if code := dt.run("factory", "install", "--drain"); code != 0 {
			t.Fatalf("exit %d, stderr %s", code, dt.stderr)
		}
		actContains(t, dt.stdout.String(), "push of the held merge of example/shop#7 (Workflows token)", "drained after 15s: nothing in flight")
		if reloads(dt) != 1 {
			t.Fatalf("bootstrap calls %d, want the job reloaded once", reloads(dt))
		}
	})
}

// While a fix loop runs, plain install refuses and names it; a registry
// whose fix loops cannot be read fails closed, as a missing record does,
// and --now goes on.
func TestFactoryInstallRefusesWhileAFixLoopRuns(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
	fixLoop(t, dt)
	if code := dt.run("factory", "install"); code != 1 {
		t.Fatalf("exit %d, want 1; stdout %s stderr %s", code, dt.stdout, dt.stderr)
	}
	actContains(t, dt.stderr.String(), "magnum factory install: 1 background job(s) in flight: fix loop of example/shop#7 (fixing, cycle 1",
		"fix: `magnum factory install --drain` starts nothing new and waits for these, --now interrupts them")
	if reloads(dt) != 0 {
		t.Fatal("the refusal reloaded the job")
	}

	dt, _ = factoryInstallTest(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
	if err := os.WriteFile(dt.ctx.Layout.FactoryDB(), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "install"); code != 1 {
		t.Fatalf("an unreadable registry: exit %d, want 1; stderr %s", code, dt.stderr)
	}
	actContains(t, dt.stderr.String(), "cannot tell what the factory daemon (pid 250) runs (reading", "factory.db", "pass --now")
	if code := dt.run("factory", "install", "--now"); code != 0 || reloads(dt) != 1 {
		t.Fatalf("--now: exit %d, %d reloads; stderr %s", code, reloads(dt), dt.stderr)
	}
}

// A fix loop that waits on the drain itself holds no drain (the review of
// T5a, its P3-4): its next local round or its fixer's next prompt, which
// the drain holds back. The factory daemon names it in its record while it
// waits (factory.DrainWait: its PR work in the phase it waits in), and
// `factory install --drain` ends at once, saying the restarted daemon goes
// on with it, its PR work row left in its phase. A loop the record names in
// another phase than the registry's (it went on since), one the record does
// not name (its round or its turn runs) and one of another PR work are in
// flight, and the drain waits for each; a record of another pid is not the
// daemon's, and install cannot tell.
func TestInstallDrainLeavesOutOnlyALoopThatWaitsOnTheDrainItself(t *testing.T) {
	const goesOn = "magnum factory install: the fix loop of example/shop#7 waits for the drain (%s): the restarted factory daemon goes " +
		"on with it"
	for _, tc := range []struct {
		name       string
		phase      string // the loop's phase in the factory's registry
		namedPhase string // the phase the record names it in ("": not named)
		what       string
		otherWork  bool // the record names another PR work
		ends       bool // the drain ends at once
	}{
		{name: "its local round waits", phase: registry.PRWorkLocalReview, namedPhase: registry.PRWorkLocalReview,
			what: "round 1 of its local review", ends: true},
		{name: "its paused turn waits", phase: registry.PRWorkFixing, namedPhase: registry.PRWorkFixing, what: "the fixer's paused turn",
			ends: true},
		{name: "it went on since", phase: registry.PRWorkFixing, namedPhase: registry.PRWorkLocalReview, what: "round 1 of its local review"},
		{name: "another PR work", phase: registry.PRWorkLocalReview, namedPhase: registry.PRWorkLocalReview, what: "round 1 of its local review",
			otherWork: true},
		{name: "its round runs", phase: registry.PRWorkLocalReview},
		{name: "its turn runs", phase: registry.PRWorkFixing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dt, _ := factoryInstallTest(t)
			l := dt.ctx.Layout
			reg, id := fixLoopIn(t, dt, tc.phase)
			rec := factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}}
			if tc.namedPhase != "" {
				work := id
				if tc.otherWork {
					work = id + 1
				}
				rec.DrainWaits = []factory.DrainWait{{Work: work, Repo: "example/shop", Number: 7, Phase: tc.namedPhase, What: tc.what,
					Since: time.Now()}}
			}
			writeFactoryWork(t, l, rec)
			sleeps := 0
			daemonSys.Sleep = func(context.Context, time.Duration) error {
				sleeps++
				v, _ := factory.ReadDrain(l)
				switch sleeps {
				case 1: // the daemon's tick took the drain
					rec.Drain = v
					writeFactoryWork(t, l, rec)
				case 3: // the loop left its phase
					if err := reg.UpdatePRWork(t.Context(), id, nil, registry.PRWorkReviewing, nil); err != nil {
						t.Errorf("the loop's move: %v", err)
					}
				}
				return nil
			}
			if code := dt.run("factory", "install", "--drain"); code != 0 || reloads(dt) != 1 {
				t.Fatalf("install --drain: exit %d, %d reloads, stderr %s", code, reloads(dt), dt.stderr)
			}
			out := dt.stdout.String()
			if !tc.ends {
				actContains(t, out, "fix loop of example/shop#7 ("+tc.phase+", cycle 1", "drained after 15s: nothing in flight")
				return
			}
			actContains(t, out, "drained after 5s: nothing in flight", fmt.Sprintf(goesOn, tc.what))
			if strings.Contains(out, "fix loop of example/shop#7 (") {
				t.Fatalf("the drain waited for a loop that waits on it:\n%s", out)
			}
			w, err := reg.PRWorkByID(t.Context(), id)
			if err != nil || w.Phase != tc.phase {
				t.Fatalf("the loop after the drain: %s, %v; want it kept in %s for the next daemon", w.Phase, err, tc.phase)
			}
		})
	}

	t.Run("a record of another pid", func(t *testing.T) {
		dt, _ := factoryInstallTest(t)
		_, id := fixLoopIn(t, dt, registry.PRWorkLocalReview)
		writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 251, Work: []factory.WorkItem{}, DrainWaits: []factory.DrainWait{{Work: id,
			Repo: "example/shop", Number: 7, Phase: registry.PRWorkLocalReview, What: "round 1 of its local review", Since: time.Now()}}})
		if code := dt.run("factory", "install", "--drain"); code != 1 || reloads(dt) != 0 {
			t.Fatalf("install --drain: exit %d, %d reloads; want the refusal", code, reloads(dt))
		}
		actContains(t, dt.stderr.String(), "cannot tell what the factory daemon (pid 250) runs")
	})
}

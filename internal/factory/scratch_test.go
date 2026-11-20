package factory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// sparseAt makes a file of size bytes at path without writing them.
func sparseAt(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

// leftInReport fills a local round's report folder as its agents left it: a
// copy of the head past the cap, magnum's own copies of reports, a probe the
// judge's result names and a report at the top.
func leftInReport(t *testing.T, dir string) {
	t.Helper()
	sparseAt(t, filepath.Join(dir, "own-head", "node_modules", "pack.bin"), 70<<20)
	sparseAt(t, filepath.Join(dir, pipeline.FactoryRoundDir, "codex-review.md"), 20<<20)
	sparseAt(t, filepath.Join(dir, "own-probe", "out.bin"), 20<<20)
	sparseAt(t, filepath.Join(dir, "claude-review.md"), 20<<20)
	if err := os.WriteFile(filepath.Join(dir, "codex-judge.json"), []byte(`{"environment_failures":[{"cmd":"node own-probe/x.js"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func present(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestALocalRoundsEndRemovesTheLargeFolderItsAgentsLeft(t *testing.T) {
	var dir string
	r := newReviewRig(t, func(c evalrun.LocalCase) evalrun.LocalResult {
		res := result()(c)
		res.ReportDir = dir
		leftInReport(t, dir)
		return res
	})
	dir = filepath.Join(r.layout.FactoryTasks(), "local-review-scratch", "reviews", "example", "shop", "900001", "abc1234def56")
	task, _ := r.reviewTask("PR-12361")
	r.run(8, func() bool { return len(r.rv.calls()) > 0 && r.reload(task.ID).Stage != "local_review" })
	if len(r.rv.calls()) == 0 {
		t.Fatal("no local round ran")
	}
	if present(filepath.Join(dir, "own-head")) {
		t.Fatal("the round's agents' copy of the head is still in its report folder")
	}
	for _, kept := range []string{pipeline.FactoryRoundDir, "own-probe", "claude-review.md", "codex-judge.json"} {
		if !present(filepath.Join(dir, kept)) {
			t.Fatalf("%s is gone", kept)
		}
	}
	var freed bool
	for _, ev := range r.events(task.ID, scratchEvent) {
		freed = freed || strings.Contains(ev.Text, filepath.Join(dir, "own-head")+": 70M freed")
	}
	if !freed {
		t.Fatalf("no scratch event names the folder and its size: %+v", r.events(task.ID, scratchEvent))
	}
}

func TestAFixCyclesEndTidiesItsFixersScratch(t *testing.T) {
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	before, _ := r.rt.scratchCalls()
	r.fixTick()
	if tidied, _ := r.rt.scratchCalls(); len(tidied) <= len(before) || tidied[len(tidied)-1] != w.ID {
		t.Fatalf("tidied %v (%v before the settle), want the work %d", tidied, before, w.ID)
	}
}

// ageTree sets the modification time of root and of everything under it to
// at.
func ageTree(t *testing.T, root string, at time.Time) {
	t.Helper()
	if err := filepath.WalkDir(root, func(p string, _ os.DirEntry, _ error) error { return os.Chtimes(p, at, at) }); err != nil {
		t.Fatal(err)
	}
}

// A local round in flight may write nothing at its folder's top for hours
// (its pipeline waits out a usage limit): the factory registry's open cycle
// keeps the folders of its task's local rounds however old, and the sweep
// takes them once the cycle ended.
func TestTheFactorysSweepKeepsALocalRoundInFlightHoweverOld(t *testing.T) {
	r := newReviewRig(t, result())
	task, err := r.reg.CreateTask(r.ctx, registry.Task{JiraKey: "PR-12372", Kind: "bug", Repo: "example/shop", Title: "A title"})
	if err != nil {
		t.Fatal(err)
	}
	cy, err := r.reg.BeginCycle(r.ctx, task.ID, "abc1234", "skill")
	if err != nil {
		t.Fatal(err)
	}
	paused := filepath.Join(evalrun.LocalRoot(r.layout, task.ID), "1-local-cccccc")
	head := filepath.Join(paused, "reviews", "example", "shop", "900003", "abc1234def56")
	leftInReport(t, head)
	ageTree(t, paused, r.e.now().Add(-3*time.Hour))
	if err := r.e.startup(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.e.waitBackground() // the sweep runs off the loop
	if !present(filepath.Join(head, "own-head")) {
		t.Fatal("the startup's sweep took the folder of a local round in flight three hours quiet")
	}
	if err := r.reg.EndCycle(r.ctx, cy.ID, "abc1234", "", registry.ExitClean, 0); err != nil {
		t.Fatal(err)
	}
	r.e.sweepLocalReports(r.ctx, r.e.now())
	if present(filepath.Join(head, "own-head")) || !present(filepath.Join(head, pipeline.FactoryRoundDir)) {
		t.Fatalf("once its cycle ended: own-head there %v, local-round there %v; want only local-round",
			present(filepath.Join(head, "own-head")), present(filepath.Join(head, pipeline.FactoryRoundDir)))
	}
}

// A sweep that cannot read the factory registry cannot tell which local
// rounds are in flight: it removes nothing, not even a folder an hour quiet.
func TestTheFactorysSweepRemovesNothingWhenItCannotReadItsRegistry(t *testing.T) {
	r := newReviewRig(t, result())
	ended := filepath.Join(r.layout.FactoryTasks(), "7", "local-review", "1-local-aaaaaa")
	head := filepath.Join(ended, "reviews", "example", "shop", "900001", "abc1234def56")
	leftInReport(t, head)
	ageTree(t, ended, r.e.now().Add(-2*time.Hour))
	if err := r.reg.Close(); err != nil {
		t.Fatal(err)
	}
	r.e.sweepLocalReports(r.ctx, r.e.now())
	if !present(filepath.Join(head, "own-head")) {
		t.Fatal("a sweep that could not read the registry removed a local round's folder")
	}
}

// The factory's sweep walks and sizes every local round's report folder: it
// runs off the loop (the startup and the ticks go on while it walks), one
// at a time (a tick while one runs starts none), and on the engine's own
// context, so a stop ends it before it removes anything more.
func TestTheFactorysScratchSweepRunsOffTheLoopOneAtATimeAndStopsWithTheDaemon(t *testing.T) {
	r := newReviewRig(t, result())
	ended := filepath.Join(r.layout.FactoryTasks(), "7", "local-review", "1-local-aaaaaa")
	head := filepath.Join(ended, "reviews", "example", "shop", "900001", "abc1234def56")
	leftInReport(t, head)
	ageTree(t, ended, r.e.now().Add(-2*time.Hour))
	gate, started := make(chan struct{}), make(chan struct{}, 4)
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release) // before the rig's cleanup, which waits for the work off the loop
	r.rt.mu.Lock()
	r.rt.sweepGate, r.rt.sweepStarted = gate, started
	before := len(r.rt.swept)
	r.rt.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- r.e.startup(r.ctx) }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the startup started no sweep")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the startup waited for the sweep it started")
	}
	r.e.lastSweep = r.e.lastSweep.Add(-scratchSweepEvery)
	r.tick()       // a day later, the sweep still runs
	r.e.bgCancel() // the daemon stops
	release()
	waited := make(chan struct{})
	go func() { r.e.waitBackground(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep did not end once the daemon stopped")
	}
	if _, swept := r.rt.scratchCalls(); len(swept) != before+1 {
		t.Fatalf("%d sweeps ran, want one: a tick started a second while the first ran", len(swept)-before)
	}
	if !present(filepath.Join(head, "own-head")) {
		t.Fatal("a sweep whose daemon stopped went on to remove a local round's agents' copy of the head")
	}
}

func TestTheFactorySweepsAtTheStartupThenDailyAndKeepsARoundInFlight(t *testing.T) {
	r := newReviewRig(t, result())
	ended := filepath.Join(r.layout.FactoryTasks(), "7", "local-review", "1-local-aaaaaa")
	running := filepath.Join(r.layout.FactoryTasks(), "8", "local-review", "1-local-bbbbbb")
	endedHead := filepath.Join(ended, "reviews", "example", "shop", "900001", "abc1234def56")
	runningHead := filepath.Join(running, "reviews", "example", "shop", "900002", "fed4321cba65")
	leftInReport(t, endedHead)
	leftInReport(t, runningHead)
	if err := os.WriteFile(filepath.Join(running, "magnum.db-wal"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := r.e.now()
	age := func(root string, at time.Time) {
		if err := filepath.WalkDir(root, func(p string, _ os.DirEntry, _ error) error { return os.Chtimes(p, at, at) }); err != nil {
			t.Fatal(err)
		}
	}
	age(ended, now.Add(-2*time.Hour))
	age(running, now.Add(-2*time.Hour))
	if err := os.Chtimes(filepath.Join(running, "magnum.db-wal"), now.Add(-time.Minute), now.Add(-time.Minute)); err != nil {
		t.Fatal(err) // the round in flight writes its registry
	}
	_, before := r.rt.scratchCalls()
	if err := r.e.startup(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.e.waitBackground() // the sweep runs off the loop
	_, swept := r.rt.scratchCalls()
	if len(swept) != len(before)+1 || !slices.Equal(swept[len(swept)-1], slots.FactoryCheckouts(r.cfg, r.layout)) {
		t.Fatalf("sweeps %v, want one more over the factory's checkouts %v", swept, slots.FactoryCheckouts(r.cfg, r.layout))
	}
	if present(filepath.Join(endedHead, "own-head")) || !present(filepath.Join(endedHead, pipeline.FactoryRoundDir)) {
		t.Fatalf("the ended round's folder: own-head there %v, local-round there %v; want only local-round",
			present(filepath.Join(endedHead, "own-head")), present(filepath.Join(endedHead, pipeline.FactoryRoundDir)))
	}
	if !present(filepath.Join(runningHead, "own-head")) {
		t.Fatal("a round in flight lost its agents' folder")
	}
	r.tick()
	r.e.waitBackground()
	if _, again := r.rt.scratchCalls(); len(again) != len(swept) {
		t.Fatalf("a tick right after the startup swept again (%d sweeps)", len(again))
	}
	r.e.lastSweep = r.e.lastSweep.Add(-scratchSweepEvery)
	r.tick()
	r.e.waitBackground()
	if _, daily := r.rt.scratchCalls(); len(daily) != len(swept)+1 {
		t.Fatalf("a day later: %d sweeps, want %d", len(daily), len(swept)+1)
	}
}

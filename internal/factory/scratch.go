package factory

// The factory's side of the agents' scratch (DECISIONS "Agents' scratch
// work goes to a folder on the checkout's volume that magnum removes";
// internal/scratch): its panes' folders live under the factory's own root
// ("f") on each copy's volume, a space its local review rounds' apps share
// (evalrun.Deps.Scratch), so a sweep never takes a folder a round holds. A
// fix cycle's end tidies its fixer's folder (Runtime.TidyFixer); a local
// round's end removes the large folders its agents left in its report folder
// (the round's own panes' folders went with their release); the startup,
// once the recovery read the live panes, and then a tick a day sweep the
// scratch roots (Runtime.SweepScratch) and the report folders of the local
// rounds that ended. Every removal is work a restart would cut (WorkScratch),
// which `magnum factory install --drain` waits for, and a drain holds the
// sweep's back (scratchWork).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/slots"
)

// scratchSweepEvery is how often a tick sweeps after the startup's: daily.
const scratchSweepEvery = 24 * time.Hour

// scratchEvent is the kind of the factory's events of a scratch removal.
const scratchEvent = "scratch"

// tidyFixer tidies the scratch folder of PR work w's fixer at its cycle's
// end (Runtime.TidyFixer); a failure is a log line.
func (e *Engine) tidyFixer(ctx context.Context, w registry.PRWork) {
	if e.d.Runtime == nil {
		return
	}
	if err := e.d.Runtime.TidyFixer(ctx, w.ID); err != nil {
		e.log.Warn("scratch: tidy the fixer's folder", "work", w.ID, "err", err)
	}
}

// tidyLocalReport is a local round's end for its report folder dir
// (tidyLocalFolders): the round ended, its agents were released.
func (e *Engine) tidyLocalReport(ctx context.Context, taskID int64, dir string) {
	e.tidyLocalFolders(ctx, taskID, dir, false)
}

// tidyLocalFolders removes the folders a local round's agents left in its
// report folder dir that may go (scratch.AgentFolders over
// pipeline.ReportDirs), each a step with its events on task taskID's
// record (0: the daemon's) and work a restart would cut (scratchWork; sweep:
// the sweep's, which a drain holds back). Once ctx ends (the sweep's: the
// engine's own) it begins no removal more; one it began records its end
// past ctx. It reports whether the sweep goes on: false once ctx ended or a
// drain held a removal back.
func (e *Engine) tidyLocalFolders(ctx context.Context, taskID int64, dir string, sweep bool) bool {
	if dir == "" {
		return true
	}
	folders, total, err := scratch.AgentFolders(dir, pipeline.ReportDirs)
	if err != nil {
		e.log.Warn("scratch: read a local round's report folder", "path", dir, "err", err)
		return true
	}
	if total > scratch.ReportCap && len(folders) > 0 {
		e.event(ctx, taskID, scratchEvent, registry.PhaseInfo, fmt.Sprintf("the local round's report folder %s holds %s, past %s: "+
			"its agents left %d folders there, which the round's end removes", dir, scratch.Human(total), scratch.Human(scratch.ReportCap), len(folders)))
	}
	steps := e.scratchSteps(context.WithoutCancel(ctx), taskID)
	work := func(what, path string) (func(), bool) { return e.scratchWork(what, path, sweep) }
	for _, f := range folders {
		if ctx.Err() != nil {
			return false
		}
		switch err := scratch.RemoveReportFolder(dir, f, work, steps); {
		case errors.Is(err, scratch.ErrHeld):
			return false
		case err != nil:
			e.log.Warn("scratch: remove an agent's folder in a local round's report folder", "path", f.Path, "err", err)
		}
	}
	return true
}

// spaceWork is the factory's hook on the removals of its scratch space,
// which its runtime's and its local rounds' agents managers share
// (scratch.Space.SetWork, which New sets from Deps.Scratch): scratchWork,
// the sweep's removals (scratch.WhatSweep) the ones a drain holds back.
func (e *Engine) spaceWork(what, path string) (func(), bool) {
	return e.scratchWork(what, path, what == scratch.WhatSweep)
}

// scratchWork is the factory's one hook on its removals of scratch
// (scratch.Work): a fix cycle's end's, a retire's, a local round's end's and
// the sweep's, of the panes' folders and of the local rounds' report
// folders' agents' folders alike. Each is work a restart would cut
// (WorkScratch) from its begin to its end, which `magnum factory install
// --drain` waits for. A removal of a sweep (sweep) begins only while
// nothing holds a drain (drainsHeld: the drain install asked for, a drain
// for a reboot, the stop): under one it is held back, the sweep ends there,
// and the next tick without a drain sweeps again (sweepAgain), so a drain
// waits for the one removal under way and no other. The work is recorded
// before the drain is read: a drain the tick takes after that read finds the
// removal in the record it writes.
func (e *Engine) scratchWork(what, path string, sweep bool) (end func(), ok bool) {
	end = e.beginWork(WorkScratch, 0, fmt.Sprintf("scratch %s of %s", what, path))
	if sweep && e.drainsHeld() {
		end()
		e.sweepAgain.Store(true)
		return nil, false
	}
	return end, true
}

// scratchSteps records each step of a removal as an event of task taskID
// (0: the daemon's): its path and size, never its contents.
func (e *Engine) scratchSteps(ctx context.Context, taskID int64) scratch.Steps {
	return func(st scratch.Step) {
		if e.scratchSeen != nil {
			e.scratchSeen(st)
		}
		switch st.Phase {
		case scratch.PhaseBegin:
			e.event(ctx, taskID, scratchEvent, registry.PhaseBegin, fmt.Sprintf("scratch %s of %s (%s)", st.What, st.Path, scratch.Human(st.Bytes)))
		case scratch.PhaseOK:
			e.event(ctx, taskID, scratchEvent, registry.PhaseInfo, fmt.Sprintf("scratch %s of %s: %s freed", st.What, st.Path, scratch.Human(st.Bytes)))
		case scratch.PhaseFail, scratch.PhaseRefused:
			e.event(ctx, taskID, scratchEvent, registry.PhaseFail, fmt.Sprintf("scratch %s of %s: %v", st.What, st.Path, st.Err))
		}
	}
}

// sweepScratch is the factory's sweep: at the startup (force, after the
// recovery read the live panes) and then once a day from a tick, the
// scratch roots of the factory's checkouts (slots.FactoryCheckouts) and of
// its live sessions' folders (Runtime.SweepScratch), and the report
// folders of its local rounds that ended (sweepLocalReports). It walks and
// sizes every local round's report folder, so it runs off the loop
// (goBackground, on the engine's own context, which a drain or the stop
// cancels and waits for), one at a time (sweeping: a tick while one runs
// starts none and tries again at the next): once the daemon stops it begins
// no removal more, and one it began still records its end. While a drain
// holds the daemon no sweep starts, and one under way begins no removal
// more (scratchWork): the next tick without a drain sweeps again
// (sweepAgain).
func (e *Engine) sweepScratch(force bool) {
	now := e.now()
	if e.d.Runtime == nil || (!force && !e.lastSweep.IsZero() && now.Sub(e.lastSweep) < scratchSweepEvery && !e.sweepAgain.Load()) {
		return
	}
	if e.drainsHeld() || !e.sweeping.CompareAndSwap(false, true) {
		return
	}
	e.lastSweep = now
	e.sweepAgain.Store(false)
	checkouts := slots.FactoryCheckouts(e.cfg, e.d.Layout)
	e.goBackground("scratch sweep", func(ctx context.Context) {
		defer e.sweeping.Store(false)
		err := e.d.Runtime.SweepScratch(ctx, checkouts)
		switch {
		case errors.Is(err, scratch.ErrHeld): // a drain: the next tick without one sweeps again
			return
		case err != nil && ctx.Err() == nil:
			e.log.Warn("scratch: sweep the scratch roots", "err", err)
		}
		e.sweepLocalReports(ctx, now)
	})
}

// localReportHead matches a round's report folder in a local round's reviews
// (paths.Layout.ReviewDir: the head's first 12 hex digits).
var localReportHead = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// sweepLocalReports tidies the report folders of the local rounds that
// ended: a round folder (a task's <task>/local-review/<round>-<tag>, or a
// fix cycle's under its PR work) whose task or PR work has no review cycle
// open in the registry (localRoundsInFlight: a round in flight may write
// nothing for hours while it waits out a usage limit) and that saw no
// change at its top within scratch.MinAge (a round in flight writes its
// registry there as it works), until ctx ends or a drain holds a removal
// back. A registry that cannot be read removes nothing.
func (e *Engine) sweepLocalReports(ctx context.Context, now time.Time) {
	inFlight, err := e.localRoundsInFlight(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Warn("scratch: the local rounds in flight cannot be read; the local rounds' report folders stay", "err", err)
		}
		return
	}
	tasks := e.d.Layout.FactoryTasks()
	work := filepath.Join(filepath.Dir(tasks), "pr-work")
	var rounds []string
	for _, pattern := range []string{filepath.Join(tasks, "*", "local-review", "*"), filepath.Join(work, "*", "*", "*", "local-review", "*")} {
		m, _ := filepath.Glob(pattern)
		rounds = append(rounds, m...)
	}
	slices.Sort(rounds)
	for _, round := range rounds {
		if ctx.Err() != nil {
			return
		}
		if inFlight[filepath.Dir(round)] {
			continue
		}
		if fi, err := os.Lstat(round); err != nil || !fi.IsDir() || now.Sub(newestTop(round)) < scratch.MinAge {
			continue
		}
		heads, _ := filepath.Glob(filepath.Join(round, "reviews", "*", "*", "*", "*"))
		for _, dir := range heads {
			if fi, err := os.Lstat(dir); err == nil && fi.IsDir() && localReportHead.MatchString(filepath.Base(dir)) &&
				!e.tidyLocalFolders(ctx, 0, dir, true) {
				return
			}
		}
	}
}

// localRoundsInFlight are the folders of the local rounds
// (evalrun.LocalRoot, a fix cycle's <PR work>/local-review) of the tasks and
// PR works with a review cycle open in the registry (registry.OpenCycles):
// a round that runs, or one set aside to run again in its cycle. A read
// that fails is an error, never an empty set.
func (e *Engine) localRoundsInFlight(ctx context.Context) (map[string]bool, error) {
	open, err := e.reg.OpenCycles(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, cy := range open {
		switch {
		case cy.TaskID != 0:
			out[evalrun.LocalRoot(e.d.Layout, cy.TaskID)] = true
		case cy.WorkID != 0:
			w, err := e.reg.PRWorkByID(ctx, cy.WorkID)
			if err != nil {
				return nil, fmt.Errorf("the PR work of review cycle %d: %w", cy.ID, err)
			}
			out[filepath.Join(e.workDir(w), "local-review")] = true
		}
	}
	return out, nil
}

// newestTop is the newest modification time of dir and its top entries.
func newestTop(dir string) time.Time {
	var newest time.Time
	if fi, err := os.Lstat(dir); err == nil {
		newest = fi.ModTime()
	}
	es, err := os.ReadDir(dir)
	if err != nil {
		return newest
	}
	for _, e := range es {
		if fi, err := e.Info(); err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
	}
	return newest
}

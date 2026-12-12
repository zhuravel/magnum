package engine

// The review daemon's side of the agents' scratch (DECISIONS "Agents'
// scratch work goes to a folder on the checkout's volume that magnum
// removes"; internal/scratch): a round's end and a fix cycle's end tidy the
// PR's panes' folders (Agents.TidyScratch), a round's end removes the large
// folders its agents left in its report folder (warning when the folder
// passed scratch.ReportCap), and the reconcile, at the daemon's start (after
// it read the live panes) and then daily, sweeps the scratch roots and the
// report folders of the rounds that ended. Every removal is work in flight
// that a drain and a restart wait for, and a drain holds the sweep's back
// (scratchWork).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// EventReportCap is the warning of a round whose report folder passed
// scratch.ReportCap at its end: it names the agents' folders the round's end
// removes, with their sizes.
const EventReportCap = "round.report_cap"

// scratchSweepEvery is how often the reconcile sweeps after the daemon's
// start: daily.
const scratchSweepEvery = 24 * time.Hour

// headDir matches the name of a round's report folder in a PR's report root
// (paths.Layout.ReviewDir: the head's first 12 hex digits), never the root's
// other folders (the slots' saves).
var headDir = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// tidyScratch tidies the scratch folders of pr's panes at the end of its
// round or fix cycle (Agents.TidyScratch; a failure is a log line) and asks
// for a stray sweep at the next health check.
func (e *Engine) tidyScratch(ctx context.Context, pr store.PR) {
	if e.d.Agents == nil || e.d.DryRun {
		return
	}
	if err := e.d.Agents.TidyScratch(ctx, pr); err != nil {
		e.log.Warn("scratch: tidy the panes' folders", "pr", pr.ID, "err", err)
	}
	e.sweepStraysSoon() // strays.go: a process its agents left in a folder now gone
}

// tidyRound is a round's end for its scratch: the panes' folders
// (tidyScratch) and the agents' large folders in the round's report folder
// for target (tidyReportFolder). A round a usage limit, a login or an
// overload stopped, which a continue resumes, leaves both as they are: its
// judge's merged-tree worktree or scratch package is still its work, and
// the continue's own end tidies them. A round a shutdown cut (whose judge
// may still be at work) or that ends beside a run of the PR still in
// flight leaves its report folder as it is: the sweep takes it once it
// ended.
func (e *Engine) tidyRound(ctx context.Context, job *roundJob, target, outcome string, cancelled bool) {
	switch outcome {
	case pipeline.OutcomeUsageLimit, pipeline.OutcomeLoginRequired, pipeline.OutcomeOverloaded:
		return
	}
	e.tidyScratch(ctx, job.pr)
	if cancelled || e.d.DryRun || target == "" || e.prAtWork(ctx, job.pr.ID) {
		return
	}
	e.tidyReportFolder(ctx, prSubject(job.repo, job.pr.Number), e.d.Layout.ReviewDir(job.repo.Owner, job.repo.Name, job.pr.Number, target), true)
}

// prAtWork reports whether a run of the PR is pending, submitted or working
// (or the registry cannot say).
func (e *Engine) prAtWork(ctx context.Context, prID int64) bool {
	runs, err := e.st.ActiveRuns(ctx)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(runs, func(r store.Run) bool { return r.PRID == prID && r.State != store.RunEnded })
}

// tidyReportFolder removes the folders the agents left in report folder dir
// that may go (scratch.AgentFolders: none of magnum's own names, named by no
// result, over scratch.ReportFloor), each a step with its events and work
// in flight (scratchWork). atEnd, a round's end, first warns
// (EventReportCap) when the folder passed scratch.ReportCap; otherwise it is
// the sweep's, whose removals a drain holds back. Once ctx ends (the
// sweep's: the daemon's) it begins no removal more; one it began records its
// end past ctx. It reports whether the sweep goes on: false once ctx ended
// or a drain held a removal back.
func (e *Engine) tidyReportFolder(ctx context.Context, subject, dir string, atEnd bool) bool {
	folders, total, err := scratch.AgentFolders(dir, pipeline.ReportDirs)
	if err != nil {
		e.log.Warn("scratch: read the report folder", "path", dir, "err", err)
		return true
	}
	if atEnd && total > scratch.ReportCap && len(folders) > 0 {
		names := make([]string, 0, len(folders))
		list := make([]map[string]any, 0, len(folders))
		for _, f := range folders {
			names = append(names, fmt.Sprintf("%s (%s)", f.Name, scratch.Human(f.Bytes)))
			list = append(list, map[string]any{"path": f.Path, "bytes": f.Bytes})
		}
		e.event(ctx, "warn", subject, EventReportCap, fmt.Sprintf("the round's report folder holds %s, past %s: the agents left %s there, "+
			"which the round's end removes", scratch.Human(total), scratch.Human(scratch.ReportCap), strings.Join(names, ", ")),
			map[string]any{"path": dir, "bytes": total, "folders": list})
	}
	steps := e.scratchSteps(context.WithoutCancel(ctx), subject)
	work := func(what, path string) (func(), bool) { return e.scratchWork(what, path, !atEnd) }
	for _, f := range folders {
		if ctx.Err() != nil {
			return false
		}
		switch err := scratch.RemoveReportFolder(dir, f, work, steps); {
		case errors.Is(err, scratch.ErrHeld):
			return false
		case err != nil:
			e.log.Warn("scratch: remove an agent's folder in the report folder", "path", f.Path, "err", err)
		}
	}
	return true
}

// spaceWork is the review daemon's hook on the removals of its agents
// manager's scratch space (scratch.Space.SetWork, which FromApp sets):
// scratchWork, the sweep's removals (scratch.WhatSweep) the ones a drain
// holds back.
func (e *Engine) spaceWork(what, path string) (func(), bool) {
	return e.scratchWork(what, path, what == scratch.WhatSweep)
}

// scratchWork is the review daemon's one hook on its removals of scratch
// (scratch.Work): the round ends', the retires' and the sweep's, of the
// panes' folders and of the report folders' agents' folders alike. Each is
// work in flight from its begin to its end (beginWork, KVDaemonWork), which
// `magnum daemon-restart --drain` and the restart's guards wait for. A
// removal of a sweep (sweep) begins only while no drain holds the daemon
// (draining): under one it is held back, the sweep ends there, and the
// next reconcile without a drain sweeps again (sweepAgain), so a drain
// waits for the one removal under way and no other. The work is recorded
// before the drain is read: a drain set after that read finds the removal
// in the work it waits for.
func (e *Engine) scratchWork(what, path string, sweep bool) (end func(), ok bool) {
	end = e.beginWork(fmt.Sprintf("scratch %s of %s", what, path))
	if sweep && e.draining(context.Background()) {
		end()
		e.sweepAgain.Store(true)
		return nil, false
	}
	return end, true
}

// scratchSteps records each step of a report folder's removal as an event
// of subject, with the agents' scratch events' kinds.
func (e *Engine) scratchSteps(ctx context.Context, subject string) scratch.Steps {
	return func(st scratch.Step) {
		if e.scratchSeen != nil {
			e.scratchSeen(st)
		}
		data := map[string]any{"path": st.Path, "bytes": st.Bytes, "what": st.What}
		size := scratch.Human(st.Bytes)
		switch st.Phase {
		case scratch.PhaseBegin:
			e.event(ctx, "info", subject, agents.EventScratchBegin, fmt.Sprintf("scratch %s of %s (%s)", st.What, st.Path, size), data)
		case scratch.PhaseOK:
			e.event(ctx, "info", subject, agents.EventScratchOK, fmt.Sprintf("scratch %s of %s: %s freed", st.What, st.Path, size), data)
		case scratch.PhaseFail, scratch.PhaseRefused:
			kind := agents.EventScratchFail
			if st.Phase == scratch.PhaseRefused {
				kind = agents.EventScratchRefused
			}
			data["error"] = st.Err.Error()
			e.event(ctx, "warn", subject, kind, fmt.Sprintf("scratch %s of %s: %v", st.What, st.Path, st.Err), data)
		}
	}
}

// livePRReviews are the report roots (paths.Layout.PRReviews) of the PRs
// with a round or a fix in flight: a run of theirs not yet settled, or the
// PR claimed or reviewing.
func (e *Engine) livePRReviews(ctx context.Context) (map[string]bool, error) {
	ids := map[int64]bool{}
	runs, err := e.st.ActiveRuns(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		ids[r.PRID] = true
	}
	prs, err := e.st.ListPRs(ctx, store.PRFilter{States: []string{store.PRClaiming, store.PRReviewing}})
	if err != nil {
		return nil, err
	}
	for _, pr := range prs {
		ids[pr.ID] = true
	}
	out := map[string]bool{}
	for id := range ids {
		pr, err := e.st.PRByID(ctx, id)
		if err != nil {
			continue
		}
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			continue
		}
		out[e.d.Layout.PRReviews(repo.Owner, repo.Name, pr.Number)] = true
	}
	return out, nil
}

// sweepScratch is the reconcile's sweep, at the daemon's start (the first
// reconcile, after it read the live panes) and then once a day: the scratch
// roots of the review daemon's checkouts and its sessions' folders
// (Agents.SweepScratch), and the report folders of the rounds that ended
// (sweepReportFolders). It walks and sizes every report folder, so it runs
// off the reconcile on a goroutine of its own (sweepWG, which the stop waits
// for), one at a time (sweeping: a reconcile while one runs starts none and
// tries again at the next), on ctx, the daemon's: once the daemon stops it
// begins no removal more, and one it began still records its end. While a
// drain holds the daemon no sweep starts, and one under way begins no
// removal more (scratchWork): the next reconcile without a drain sweeps
// again (sweepAgain). A dry run sweeps nothing.
func (e *Engine) sweepScratch(ctx context.Context) {
	if e.d.DryRun || e.d.Agents == nil {
		return
	}
	now := e.now()
	if !e.lastSweep.IsZero() && now.Sub(e.lastSweep) < scratchSweepEvery && !e.sweepAgain.Load() {
		return
	}
	if e.draining(ctx) || !e.sweeping.CompareAndSwap(false, true) {
		return
	}
	e.lastSweep = now
	e.sweepAgain.Store(false)
	checkouts := slots.ReviewCheckouts(e.cfg)
	e.sweepWG.Go(func() {
		defer e.sweeping.Store(false)
		e.safely(ctx, "scratch sweep", "", func() {
			err := e.d.Agents.SweepScratch(ctx, checkouts)
			switch {
			case errors.Is(err, scratch.ErrHeld): // a drain: the next reconcile without one sweeps again
				return
			case err != nil && ctx.Err() == nil:
				e.log.Warn("scratch: sweep the scratch roots", "err", err)
			}
			e.sweepReportFolders(ctx, now)
		}, nil)
	})
}

// waitScratchSweep is the stop's wait for the scratch sweep in flight
// (shutdown's, within shutdownWait): it returns once the sweep ended, so a
// removal the sweep began records its end before the process ends, and at
// once when none runs. It tells sweepWaiting, a test's seam, as it begins
// to wait and sweepWaited once the wait ended, so a stop that never calls
// it tells neither, and a wait cut from between them tells sweepWaited
// while the sweep still runs.
func (e *Engine) waitScratchSweep() {
	if e.sweepWaiting != nil {
		e.sweepWaiting()
	}
	e.sweepWG.Wait()
	if e.sweepWaited != nil {
		e.sweepWaited()
	}
}

// sweepReportFolders tidies every round's report folder
// (<reviews>/<owner>/<repo>/<number>/<head>) whose PR has no round or fix in
// flight (livePRReviews) and in which nothing at its top changed within
// scratch.MinAge (a round of the factory's, which the registry does not
// see, writes there as it runs), until ctx ends or a drain holds a removal
// back.
func (e *Engine) sweepReportFolders(ctx context.Context, now time.Time) {
	live, err := e.livePRReviews(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Warn("scratch: the PRs with a round in flight", "err", err)
		}
		return
	}
	for _, f := range reportFolders(e.d.Layout.Reviews(), live) {
		if ctx.Err() != nil {
			return
		}
		if now.Sub(newestTop(f.dir)) < scratch.MinAge {
			continue
		}
		if !e.tidyReportFolder(ctx, f.subject, f.dir, false) {
			return
		}
	}
}

// reportFolder is one round's report folder and its PR's subject.
type reportFolder struct{ subject, dir string }

// reportFolders are the rounds' report folders under root
// (<owner>/<repo>/<number>/<hex head>), but those of the PRs whose report
// roots live names.
func reportFolders(root string, live map[string]bool) []reportFolder {
	var out []reportFolder
	for _, owner := range subdirs(root) {
		for _, repo := range subdirs(filepath.Join(root, owner)) {
			for _, number := range subdirs(filepath.Join(root, owner, repo)) {
				prDir := filepath.Join(root, owner, repo, number)
				if live[prDir] {
					continue
				}
				for _, head := range slices.DeleteFunc(subdirs(prDir), func(n string) bool { return !headDir.MatchString(n) }) {
					out = append(out, reportFolder{subject: fmt.Sprintf("pr:%s/%s#%s", owner, repo, number), dir: filepath.Join(prDir, head)})
				}
			}
		}
	}
	return out
}

// subdirs are the names of the real directories in dir (no symlink), sorted.
func subdirs(dir string) []string {
	es, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range es {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	return out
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

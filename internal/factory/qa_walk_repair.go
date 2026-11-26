package factory

// The live repair of a QA walk an older build stopped on a verdict it
// refused (DECISIONS "QA's cap of 30 shots counts the walker's PNGs alone,
// and a stop on a file that is not valid says why"). An older build counted
// the PNGs of the factory's own Chrome profile toward the walker's cap of 30
// shots, and sent the task to NEEDS YOU on "the fx-qa agent wrote no valid
// qa/<run>/verdict.json" when the walker could not bring the count down. The
// teardown at that stop deleted the profile, so the run's verdict reads
// valid now. The stage itself would start a fresh run after your retry (the
// teardown recorded the run interrupted, qaDecide), and walk every page
// again; this repair decides QA from the walk that stopped instead, once.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// qaWalkRepairFile marks, in the task's folder, the task the live repair
// let go on from a QA walk an older build refused (repairQAWalks).
const qaWalkRepairFile = "qa-walk-repair.json"

// qaWalkRepair is qaWalkRepairFile: when the live repair let the task go
// on, the QA run whose verdict it read, and the outcome that verdict and the
// factory's checks of its pages decided ("" when the decision failed, and
// the stage walked again).
type qaWalkRepair struct {
	At      time.Time `json:"at"`
	Run     int       `json:"run"`
	Pages   int       `json:"pages"`
	Outcome string    `json:"outcome"`
}

// repairQAWalks lets go on, once, each task whose QA walk an older build
// stopped on a verdict that reads valid now. The first tick of each daemon
// start lists them (qaWalkCandidate), and that tick and the ones after it
// try each one until it went on (repairQAWalkOf): a go-on that fails tries
// again at the next tick, and one that no longer qualifies (you let it go
// on) is dropped. No later tick lists a task: a stop of this build names
// why, and is yours.
func (e *Engine) repairQAWalks(ctx context.Context, tasks []registry.Task) {
	if e.qaWalkRepairs == nil { // this start's first tick
		e.qaWalkRepairs = map[int64]bool{}
		for _, t := range tasks {
			if _, _, ok := e.qaWalkCandidate(t); ok {
				e.qaWalkRepairs[t.ID] = true
			}
		}
	}
	if len(e.qaWalkRepairs) == 0 {
		return
	}
	listed := make(map[int64]bool, len(tasks))
	for _, t := range tasks {
		listed[t.ID] = true
		if !e.qaWalkRepairs[t.ID] {
			continue
		}
		if run, v, ok := e.qaWalkCandidate(t); !ok || e.repairQAWalkOf(ctx, t, run, len(v.Pages)) {
			delete(e.qaWalkRepairs, t.ID)
		}
	}
	maps.DeleteFunc(e.qaWalkRepairs, func(id int64, _ bool) bool { return !listed[id] })
}

// qaWalkCandidate is task t's newest QA run and that run's verdict when t is
// one repairQAWalks lets go on, all of it read from the task and its folder:
// t needs you at a qa stage on an older build's words for its walker's
// verdict of that run (qaOldVerdictStop), the run ended as interrupted by
// the stop's own teardown (qaCutTask) at the task's head and passed no
// stage, its verdict reads valid now (readQAVerdict, against the run's head,
// nonce, port and page cap and the task's acceptance checks), and t's folder
// holds no mark of an earlier repair (nor a mark that cannot be read: never
// twice).
func (e *Engine) qaWalkCandidate(t registry.Task) (qaRun, QAVerdict, bool) {
	if t.State != registry.TaskNeedsYou {
		return qaRun{}, QAVerdict{}, false
	}
	if st, ok := e.stageOf(t, t.Stage); !ok || st.Type != config.FactoryStageQA {
		return qaRun{}, QAVerdict{}, false
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	run, ok := readQARun(dir)
	if !ok || run.Nonce == "" || run.Head != t.HeadSHA || !qaOldVerdictStop(t.WaitsWhat, run) {
		return qaRun{}, QAVerdict{}, false
	}
	if _, err := os.Lstat(filepath.Join(dir, qaWalkRepairFile)); !errors.Is(err, fs.ErrNotExist) {
		return qaRun{}, QAVerdict{}, false
	}
	if res, ended := readQAResult(dir, run); !ended || res.Outcome != QAOutcomeInterrupted || res.Cut != qaCutTask {
		return qaRun{}, QAVerdict{}, false
	}
	if sum, ok := readQASummary(dir); ok && sum.Run == run.N && sum.Head == run.Head {
		return qaRun{}, QAVerdict{}, false
	}
	checks, p := qaAcceptanceChecks(dir)
	if p != nil {
		return qaRun{}, QAVerdict{}, false
	}
	v, p := readQAVerdict(dir, run.Dir, time.Time{}, qaWantOf(run, checks))
	return run, v, p == nil
}

// qaOldVerdictStop reports whether wait is an older build's stop on the
// walker's verdict of run: "the <role> agent wrote no valid
// <run's folder>/verdict.json", with no why after it (noValidFile of this
// build names one).
func qaOldVerdictStop(wait string, run qaRun) bool {
	role, file, ok := strings.Cut(strings.TrimPrefix(wait, "the "), " agent wrote no valid ")
	return ok && role != "" && !strings.ContainsAny(role, " :") && file == path.Join(run.Dir, qaVerdictFile) &&
		wait == noValidPrefix(role, file)
}

// repairQAWalkOf lets task t go on (goOn) from its QA stop on run, whose
// verdict of pages pages reads valid now (qaWalkCandidate), then decides QA
// from that walk as its end would have (decideOldWalk), with no walk more.
// It reports whether t is settled: it went on. A go-on that fails settles
// nothing and marks nothing; a decision that fails after the go-on leaves
// the run as the stop recorded it, so the stage's next pass walks again, as
// your retry would.
func (e *Engine) repairQAWalkOf(ctx context.Context, t registry.Task, run qaRun, pages int) bool {
	because := fmt.Sprintf("QA run %d's walker wrote a verdict.json of %s that an older build refused and that reads valid now: "+
		"the factory lets it go on once by itself, and QA decides from that walk, with no walk more", run.N, plural(pages, "page"))
	if err := e.goOn(ctx, t, because); err != nil {
		e.log.Warn("let a task whose QA walk an older build refused go on; the next tick tries again", "task", t.ID, "err", err)
		return false
	}
	e.event(ctx, t.ID, "qa", registry.PhaseInfo, because)
	outcome, err := e.decideOldWalk(ctx, t, run)
	if err != nil {
		e.log.Warn("decide QA from a walk an older build refused; the stage walks again", "task", t.ID, "run", run.N, "err", err)
	}
	mark := filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), qaWalkRepairFile)
	if err := writeJSON(mark, qaWalkRepair{At: e.now(), Run: run.N, Pages: pages, Outcome: outcome}); err != nil {
		// It went on, so it is no candidate while it works: nothing to try again.
		e.log.Warn("mark a task whose QA walk an older build refused, which went on", "task", t.ID, "err", err)
	}
	return true
}

// decideOldWalk decides task t's QA run from its walker's verdict as endWalk
// does once a walk ends, the session already gone: the factory's checks of
// the saved pages (evaluateQA), then the run's result in place of the one
// the stop recorded. Clean passes the stage (passQA: the summary, then the
// result); defects that block are the result, which the stage's next pass
// hands the writer (qaFixPhase, as runQA starts); a walk that reached its
// pages and missed only the states the walk before it missed passes it
// flagged (passBlocked); any other walk QA cannot judge sends the task to
// you with QA's own reason (qaYouWhat). It returns the outcome.
func (e *Engine) decideOldWalk(ctx context.Context, t registry.Task, run qaRun) (string, error) {
	res, err := e.evaluateQA(ctx, t, run)
	if err != nil {
		return "", err
	}
	res = e.qaResultOf(run, res)
	if res.Outcome == QAOutcomeClean {
		return res.Outcome, e.passQA(ctx, t, run, res)
	}
	if err := e.writeQAResult(ctx, t, run, res); err != nil {
		return "", err
	}
	if res.Outcome == QAOutcomeDefects {
		return res.Outcome, nil
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	if n := qaRowAt(dir, run.Head, qaBlockedOnly); qaBlockedOnly(res) && n >= qaInARow && qaSameStops(dir, run, res) {
		return res.Outcome, e.passBlocked(ctx, t, run, res, n)
	}
	e.toOperator(ctx, t, qaYouWhat(t, dir, res), "QA could not judge the change")
	return res.Outcome, nil
}

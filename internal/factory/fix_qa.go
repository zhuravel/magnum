package factory

// The factory's QA-only fix (stagingqa slice 1; DECISIONS "Staging QA,
// slice 1"): the bugs the factory's staging QA found on an environment of a
// published task's PR (staging_qa.go), handed to the PR's fixer as a fix
// loop whose first cycle fixes them alone, a mirror of the CI fix's CI-only
// mode (fix_ci.go). Staging QA hands them with queueQAFix, which refuses as
// any fix ask does (fixWorkAskable: a PR magnum fixes, a fixer of a kind off
// the PR's work, a loop at work, the fix lane switched off) and otherwise
// keeps the ask in qa-fix.json in the PR work's folder, the bugs file
// copied beside it, and queues the loop's first cycle at the head QA walked.
// The start (fixStartable) needs no finding of magnum's, only that head: a
// head that moved since drops it, as any queued fix's. The loop's record
// takes the ask (fixLoop.QAHead, QAEnv, QABugs; beginLoop), and its first
// turn's prompt is the fix prompt's QA-only mode (prompts/fix.md), which
// names qa-bugs.json beside the report (copied there as the run is
// recorded: a turn without it gets no prompt) and the environment, asks for
// a failing spec first, and pushes with the plain push line, which magnum's
// forced re-review follows. A decline goes under Needs you with its risk,
// which ends the loop held for you. The next cycles fix the re-review's
// findings as any loop's.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/textx"
)

// The files of a QA-only fix: its ask in the PR work's folder, and the bugs
// file, which the ask keeps under qa/<head>/ there and the fixer reads beside
// its report.
const (
	qaFixFile  = "qa-fix.json"
	QABugsFile = "qa-bugs.json"
)

// qaFixBy is who asks a QA-only fix (the loop's By).
const qaFixBy = "staging QA"

// qaFixAsk is a QA-only fix as staging QA hands it and qa-fix.json keeps it
// until its loop begins: the task whose QA found the bugs, the staging env,
// the head QA walked, the run that found them, the bugs file in the PR
// work's folder and when it was handed. Your own PR without a task (Task
// 0) names its PR instead (Repo, Number), whose QA record is in its PR
// work's folder (staging_qa_own.go).
type qaFixAsk struct {
	Task   int64     `json:"task"`
	Repo   string    `json:"repo,omitempty"`
	Number int       `json:"number,omitempty"`
	Env    string    `json:"env"`
	Head   string    `json:"head"`
	Run    int       `json:"run"`
	Bugs   string    `json:"bugs"`
	At     time.Time `json:"at"`
}

// qaFixPath is PR work w's QA-only fix ask.
func (e *Engine) qaFixPath(w registry.PRWork) string { return filepath.Join(e.workDir(w), qaFixFile) }

// queueQAFix hands the bugs of staging QA's run run on env at head (the
// file bugs, qa-bugs.json in the run's folder) of task id's PR ref (id 0: your own PR without a task) to the
// PR's fixer: refused as fixWorkAskable refuses a fix ask (its words name
// the Codex flag that keeps the fixer's kind off the PR, among the rest), by
// a fix lane switched off or missing, a drain, or a fix already queued (a
// refusal only your move clears carries its class, fixRefusal: the
// handover, the owner, your fix off, the lane off, the kind off, a bugs
// file that cannot be read; the rest clear by themselves);
// else the ask and its bugs file are written in the PR work's folder and the
// loop's first cycle is queued at head, which waits in line as any fix does.
// It returns the words of the queued fix.
func (e *Engine) queueQAFix(ctx context.Context, id int64, ref PRRef, env, head string, run int, bugs string) (string, error) {
	label := prLabel(ref)
	switch {
	case e.d.Fixes == nil || e.d.Runtime == nil:
		return "", refusedFix(fixRefusedLaneOff, errors.New("this factory daemon has no fix lane"))
	case !e.cfg.Factory.Fixes():
		return "", refusedFix(fixRefusedLaneOff, errors.New(`the factory's fix lane is off ([factory] fix = "off")`))
	case e.drainsHeld():
		return "", errors.New("the factory daemon drains for a restart: the QA fix is handed after it")
	}
	w, err := e.fixWorkAskable(ctx, ref)
	if err != nil {
		return "", err
	}
	if w.Phase == registry.PRWorkQueued {
		return "", fmt.Errorf("a fix of %s is queued: the QA fix is handed after it", label)
	}
	b, err := os.ReadFile(bugs)
	if err != nil { // no tick writes it again: only a walk again does (fixRefusedBugs)
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			err = pe.Err // the words name no path
		}
		return "", refusedFix(fixRefusedBugs, fmt.Errorf("staging QA's bugs file of run %d cannot be read (%w)", run, err))
	}
	dst := filepath.Join(e.workDir(w), "qa", head, QABugsFile)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	if err := fsx.WriteFileAtomic(dst, b, 0o600); err != nil {
		return "", err
	}
	ask := qaFixAsk{Task: id, Env: env, Head: head, Run: run, Bugs: dst, At: e.now().UTC()}
	if id <= 0 { // your own PR without a task: the drop's mark finds its record by the PR
		ask.Repo, ask.Number = ref.Repo, ref.Number
	}
	if err := writeJSON(e.qaFixPath(w), ask); err != nil {
		return "", fmt.Errorf("the QA fix could not be recorded before its start (%w); nothing started", err)
	}
	cycles := e.fixCap(ref.Repo)
	e.dropAsk(w) // fix_open_start.go: the fix is the QA fix, no other's
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("head", head)
		u.Set("cycle", 1)
		u.Set("cap", cycles)
	}); err != nil {
		e.dropQAFix(w)
		return "", err
	}
	delete(e.fixNotes, w.ID)
	words := fmt.Sprintf("%s: a QA fix of staging QA's bugs on %s at %s is queued (cycle 1 of %d)", workKey(w), env, textx.ShortSHA(head), cycles)
	e.event(ctx, w.TaskID, "fix.queued", registry.PhaseInfo, words)
	e.Kick()
	return words, nil
}

// queuedQAFix is the QA-only fix PR work w's queued first cycle is: its ask
// at w's head (ok false: no ask, another head's, or a next cycle).
func (e *Engine) queuedQAFix(w registry.PRWork) (qaFixAsk, bool) {
	if w.Cycle > 1 {
		return qaFixAsk{}, false
	}
	b, err := os.ReadFile(e.qaFixPath(w))
	if err != nil {
		return qaFixAsk{}, false
	}
	var a qaFixAsk
	if json.Unmarshal(b, &a) != nil || a.Head == "" || a.Bugs == "" || !e.sameHead(w, a.Head, w.Head) {
		return qaFixAsk{}, false
	}
	return a, true
}

// dropQAFix removes PR work w's QA-only fix ask: its loop took it, or it
// left the queue.
func (e *Engine) dropQAFix(w registry.PRWork) {
	if err := os.Remove(e.qaFixPath(w)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.log.Warn("fix lane: drop a QA fix's ask", "work", w.ID, "err", err)
	}
}

// qaFixDropped is dropQAFix of a QA fix the fix lane drops before its loop
// began, for why (dropQueued, dropStart): staging QA's record of the task
// marks that hand dropped (markQAFixDropped), so it counts toward none of
// the env's stagingQAFixMax, and the env says why and waits on you. Your
// stop of the loop, or its begin, is no drop: dropQAFix.
func (e *Engine) qaFixDropped(w registry.PRWork, why string) {
	if b, err := os.ReadFile(e.qaFixPath(w)); err == nil {
		var a qaFixAsk
		if json.Unmarshal(b, &a) == nil && (a.Task > 0 || a.Number > 0) && a.Env != "" {
			e.markQAFixDropped(a, why)
		}
	}
	e.dropQAFix(w)
}

// copyQABugs copies the loop's bugs file (its record's QABugs) into dir, the
// fixer's run's folder, as QABugsFile: false when it cannot be read or
// written, and the turn then gets no prompt.
func copyQABugs(from, dir string) bool {
	b, err := os.ReadFile(from)
	if err != nil {
		return false
	}
	return os.MkdirAll(dir, 0o700) == nil && fsx.WriteFileAtomic(filepath.Join(dir, QABugsFile), b, 0o600) == nil
}

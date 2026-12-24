package factory

// autofix = "own" in the factory (DECISIONS "The look's starts"; the port
// of the engine's autofix after a round, fix_loop.go). Each tick, with
// [factory] fix on, a review magnum posted with findings at the head of a
// PR the factory fixes (beyond P3s in the code of earlier fixes,
// store.ReviewSummary.WorkFindings), whose watch's autofix is "own" and
// whose event is no approval, queues one loop by autofix, once per review (autofix.json in
// the PR work's folder, written before the queue moves). Never under
// "open" (the look's), never over your opt-out, never without a fixer role
// (said once per PR), never over a loop record that does not read, never
// on a review a loop of the factory's already fixed (cycles.json), nor on a
// loop's own re-review (a review of a head the factory pushed: the loop's
// cycles take those), nor while a loop is at work, queued or held on the
// PR. Its refusals are logged, never alerted: nobody asked it. The queued
// fix starts as yours does (fixStartable: magnum's review of the head with
// findings), counted as autofix's (fixAsk.By), and is dropped quietly when
// the PR moved off its head. A review it refuses for a reason that does not
// clear by itself (the loop's own push, a review a cycle fixed, no fixer
// that can start on the PR) is recorded in autofix.json with that reason
// (autofixRefuse), which the review side's merge line reads: it then stops
// saying that the fixer waits in line.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/textx"
)

// autofixFile holds, in a PR work's folder, the review of magnum's that
// autofix = "own" last queued a loop on, and the one it refuses
// (autofixRecord); factoryread reads it under the same name.
const autofixFile = factoryread.AutofixFile

// autofixRecord is autofix.json: the run of magnum's review autofix =
// "own" queued a loop on, and when; and the run of the review it refuses
// for a reason that does not clear by itself (Refused), with the reason
// (Why: factoryread.AutofixOwnPush, AutofixNoFixer), until it queues again.
type autofixRecord struct {
	Review  string    `json:"review"`
	At      time.Time `json:"at"`
	Refused string    `json:"refused,omitempty"`
	Why     string    `json:"why,omitempty"`
}

// autofixPath is autofix.json of PR work w.
func (e *Engine) autofixPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), autofixFile)
}

// autofixOwn is the tick's autofix = "own" (the file's doc), over the PRs
// whose work is idle.
func (e *Engine) autofixOwn(ctx context.Context) {
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle)
	if err != nil {
		e.log.Warn("fix lane: autofix: read the PRs' work", "err", err)
		return
	}
	for _, w := range rows {
		if ctx.Err() != nil {
			return
		}
		watch := e.cfg.WatchFor(w.Repo)
		if w.ImportedAt.IsZero() || watch == nil || e.cfg.AutofixFor(watch) != config.AutofixOwn || w.FixOff != nil {
			continue
		}
		e.autofixOwnPR(ctx, w, watch)
	}
}

// autofixOwnPR queues PR work w's loop by autofix when magnum's last review
// asks it (the file's doc).
func (e *Engine) autofixOwnPR(ctx context.Context, w registry.PRWork, watch *config.Watch) {
	ref := PRRef{Repo: w.Repo, Number: w.Number}
	fp, err := e.d.Fixes.FixPR(ctx, ref)
	if err != nil || !fp.Found || !fp.Open || !fp.HasReview {
		return
	}
	r := fp.Review
	if r.SHA != fp.Head || r.WorkFindings() == 0 || approval(r.Event) || e.autofixDone(w, r.RunID) {
		return
	}
	if slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == r.SHA }) || // a loop's own re-review: its cycles take it
		e.cycleFixed(w, r.RunID) { // a loop of the factory's fixed it already
		e.autofixRefuse(w, r.RunID, factoryread.AutofixOwnPush)
		return
	}
	if _, _, err := e.readLoop(w); err != nil { // never over a loop record that does not read
		e.log.Info("fix lane: autofix: no fix loop starts over a loop record that does not read", "pr", prLabel(ref), "err", err)
		return
	}
	if _, why := e.fixerRoleOf(watch, w.Repo); why != "" {
		e.autofixRefuse(w, r.RunID, factoryread.AutofixNoFixer)
		if !e.autofixNoRole[w.ID] {
			e.autofixNoRole[w.ID] = true
			e.log.Info("fix lane: autofix: no fixer for "+w.Repo, "pr", prLabel(ref), "why", why)
		}
		return
	}
	work := w
	w, err = e.fixWorkAskable(ctx, ref) // magnum's owner row now, the import, your opt-out, no loop at work, a held merge
	if err != nil {
		if c := fixRefusalClass(err); c == fixRefusedLaneOff || c == fixRefusedKindOff { // no fixer can start on it
			e.autofixRefuse(work, r.RunID, factoryread.AutofixNoFixer)
		}
		e.log.Info("fix lane: autofix: no fix loop queued", "pr", prLabel(ref), "why", err.Error())
		return
	}
	now := e.now().UTC()
	if err := e.writeAutofix(w, autofixRecord{Review: r.RunID, At: now}); err != nil { // once per review: recorded before the queue
		e.log.Warn("fix lane: autofix: record the review it starts on", "pr", prLabel(ref), "err", err)
		return
	}
	if err := e.writeAsk(w, fixAsk{Head: fp.Head, At: now, By: engine.AutofixBy}); err != nil {
		e.log.Warn("fix lane: autofix: record its ask", "pr", prLabel(ref), "err", err)
		return
	}
	e.dropConflictAsk(w)
	e.dropMergeAsk(w)
	cycles := e.fixCap(w.Repo)
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkIdle}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("head", fp.Head)
		u.Set("cycle", 1)
		u.Set("cap", cycles)
	}); err != nil {
		e.log.Warn("fix lane: autofix: queue a fix", "pr", prLabel(ref), "err", err)
		return
	}
	delete(e.fixNotes, w.ID)
	e.event(ctx, w.TaskID, "fix.queued", registry.PhaseInfo, fmt.Sprintf("%s: autofix queues a fix of magnum's review at %s, which found %s "+
		"(cycle 1 of %d)", workKey(w), textx.ShortSHA(fp.Head), textx.Count(r.WorkFindings(), "finding", "findings"), cycles))
}

// approval reports whether event is a review's approval, in GitHub's and
// magnum's words.
func approval(event string) bool {
	e := strings.ToUpper(event)
	return e == "APPROVE" || e == "APPROVED"
}

// readAutofix is PR work w's autofix.json; zero for none, and for one that
// does not read.
func (e *Engine) readAutofix(w registry.PRWork) autofixRecord {
	var rec autofixRecord
	if b, err := os.ReadFile(e.autofixPath(w)); err != nil || json.Unmarshal(b, &rec) != nil {
		return autofixRecord{}
	}
	return rec
}

// autofixDone reports whether autofix = "own" queued PR work w's loop on
// magnum's review run already (autofix.json; one that does not read counts
// as none).
func (e *Engine) autofixDone(w registry.PRWork, run string) bool {
	return e.readAutofix(w).Review == run
}

// autofixRefuse records that autofix = "own" queues no loop on magnum's
// review run of PR work w, for a reason that does not clear by itself (why,
// factoryread.Autofix*), beside the review it last queued on: once per
// review and reason, so a tick that refuses again writes nothing.
func (e *Engine) autofixRefuse(w registry.PRWork, run, why string) {
	rec := e.readAutofix(w)
	if rec.Refused == run && rec.Why == why {
		return
	}
	rec.Refused, rec.Why = run, why
	if err := e.writeAutofix(w, rec); err != nil {
		e.log.Warn("fix lane: autofix: record the review it refuses", "work", w.ID, "err", err)
	}
}

// writeAutofix records rec for PR work w (autofix.json).
func (e *Engine) writeAutofix(w registry.PRWork, rec autofixRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.autofixPath(w)), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.autofixPath(w), b, 0o600)
}

// cycleFixed reports whether a cycle of the factory's on PR work w fixed
// magnum's review run (cycles.json; a record that does not read counts as
// one that did: autofix starts nothing over it).
func (e *Engine) cycleFixed(w registry.PRWork, run string) bool {
	rec, err := readCycles(e.cyclesPath(w))
	return err != nil || slices.ContainsFunc(rec.Cycles, func(c lookCycle) bool { return c.Review == run })
}

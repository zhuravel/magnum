package factory

// A fix loop goes on beside a reversal (DECISIONS "A fix loop goes on
// beside a reversal, and the look's raise keeps the loop's calls"; the
// operator's rule of 2026-11-19: a pending call or an oscillation never
// stops work that does not depend on it). A reversal (fix_escapes.go: a
// finding of magnum's re-review on the lines a local round had the fixer
// change in the cycle) holds only its own thread. At the posted end of a
// re-review that has one (continueLoop):
//
//   - The work. Magnum's last review counts the reversals among its
//     findings. When it is the posted round's review (the same review on
//     GitHub: store.ReviewSummary.ReviewID, PostedRound.ReviewID, neither
//     0), its counts by priority, one less at each reversal's, are the
//     findings beyond them (foundBeside); with its `Description: ✗` line
//     they are the work the loop may go on with, as the next cycle's rule
//     reads it (earlier findings still open alone are no such work).
//   - With that work and cycles left the loop goes on to its next cycle
//     (fix.reversal says so), each reversal carried as a call and its
//     thread held for you (carryHolds). At the cap with that work it ends
//     as capped: the cap's words first, then the reversal's, then the
//     calls. With no such work, or another review than the posted round's,
//     it ends needing you in the reversal's words, as before.
//   - The thread. A reversal's thread is magnum's own whose first comment
//     the posted review made at the reversal's path and line, in the one
//     read of the PR's threads the loop's end makes (reversalHolds). One not
//     found, or found twice, ends the loop as before: the loop never
//     carries a call that nothing can decide.
//   - The carry. The reversal is an author's call of magnum's P0 to P2 in
//     its thread (an entry in the factory's words under the loop's Carried,
//     never the finding's), placed in magnum's thread by the threads file
//     of the loop's holds (holds/review-threads.json in the PR work's
//     folder), its thread among the loop's Calls (dated at the carry, so
//     your word there after it is your decision) and its Holds. Every next
//     cycle's external file names the held threads (fixwork.ExternalItems.
//     Held; writeExternal), and the fix skill has the fixer leave them
//     alone: no fix, no reply, no change of their lines either way. Your
//     decision in one lifts its hold: that cycle's file lists it under
//     decisions, the fixer builds it, and the loop carries it no more
//     (handOthers). No attention is raised while the loop runs (startFix
//     would refuse its next cycle): its status and the factory screen's
//     loop row name the calls it carries.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// holdsDir is the folder, in a PR work's folder, whose threads file places
// the threads the loop holds in magnum's own (carryHolds), as a round's
// threads file places its threads beside a fixer's report.
const holdsDir = "holds"

// holdsReport is the name a carried reversal's group gives as its report
// (fixwork.FixCarry.Report): no file, only the folder its threads file is
// in (fixwork.ReadThreadOwners reads the files beside a report).
const holdsReport = "reversals.md"

// continueBeside takes PR work w's loop l, whose re-review of head posted
// the reversals of check, to its next step (the file's doc): left is what
// that review leaves beyond them (reviewLeftOf: foundBeside's counts and
// whether it is the posted round's); fp is magnum's PR, its last review the
// re-review's; described says that review has a `Description: ✗` line;
// read is the loop end's one read of the PR's threads. l's calls are fresh
// (freshCalls).
func (e *Engine) continueBeside(ctx context.Context, w registry.PRWork, l fixLoop, check fixEscapeCheck, left reviewLeft, fp FixPR, head string,
	described bool, read func() ([]github.Thread, error)) {
	key, prURL := workKey(w), e.prURLOf(ctx, w)
	why := reversalWords(check)
	asBefore := func() {
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: withCalls(why, l, prURL, key)})
	}
	found, matched := left.found, left.matched // fix_defaults.go: reviewLeftOf, foundBeside's counts
	if !matched || found == 0 && !described {
		asBefore()
		return
	}
	work := besideWork(found, described)
	if w.Cycle >= w.Cap { // the cap's words first: the cap holds the look's start (fix_beside.go)
		msg := e.capWords(w, l, work+" left") + "; " + strings.TrimPrefix(why, attention.KindFix+": ")
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.capped", cause: causeCapped, msg: withCalls(msg, l, prURL, key)})
		return
	}
	w.FixOff = e.offNow(ctx, w)
	if w.FixOff.EndsLoop(l.StartedAt) { // you took the PR out after the loop started: no next cycle, the reversal yours as before
		msg := offWords(w, l, work+" left") + "; " + strings.TrimPrefix(why, attention.KindFix+": ")
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: withCalls(msg, l, prURL, key)})
		return
	}
	holds, ok := e.reversalHolds(w, fp, check, read)
	if !ok || !e.carryHolds(w, &l, holds, e.now().UTC()) {
		asBefore()
		return
	}
	places := reversalPlaces(check)
	e.event(ctx, w.TaskID, "fix.reversal", registry.PhaseInfo, fmt.Sprintf("%s: magnum's re-review of %s posted %s on the lines of a local "+
		"finding the fixer fixed in the cycle, an oscillation: the loop goes on with %s; %s for you at %s (%s held: the next cycles leave %s "+
		"alone until you decide which way %s)", key, textx.ShortSHA(head), textx.Count(len(places), "finding", "findings"), work,
		textx.Count(len(places), "reversal waits", "reversals wait"), strings.Join(places, ", "), textx.Plural(len(places), "its thread is",
			"their threads are"), textx.Plural(len(places), "it", "them"), textx.Plural(len(places), "it goes", "they go")))
	e.nextCycle(ctx, w, l, head)
}

// foundBeside is how many findings magnum's last review sum posted beyond
// the reversals of check, its posted round's: matched when sum is that
// round's review on GitHub (the same review id, which neither may lack),
// and then its counts by priority that are work (sum.WorkCounts: no P3 in
// the loop's own fixes) less one at each reversal's priority.
func foundBeside(sum store.ReviewSummary, check fixEscapeCheck) (int, bool) {
	if sum.ReviewID == 0 || sum.ReviewID != check.ReviewID {
		return 0, false
	}
	counts := sum.WorkCounts()
	for _, r := range check.Reversals {
		if i := slices.Index([]string{"P0", "P1", "P2", "P3"}, r.Priority); i >= 0 && counts[i] > 0 {
			counts[i]--
		}
	}
	return counts[0] + counts[1] + counts[2] + counts[3], true
}

// besideWork names the work a loop goes on with beside a reversal: found
// findings, and the description finding when described ("1 finding", "the
// description finding", "2 findings and the description finding").
func besideWork(found int, described bool) string {
	switch {
	case found == 0:
		return "the description finding"
	case described:
		return textx.Count(found, "finding", "findings") + " and the description finding"
	}
	return textx.Count(found, "finding", "findings")
}

// reversalHolds are the threads of check's reversals: for each, magnum's
// own thread (its first comment by one of magnum's logins on PR work w,
// magnumLogins) that the posted review (check.ReviewID) started at the
// reversal's path and line (the line GitHub shows, else the one it was
// started on), as read, the loop end's one read of the PR's threads, lists
// them. ok is false when the check names no review, the read fails, or a
// reversal has no such thread or more than one.
func (e *Engine) reversalHolds(w registry.PRWork, fp FixPR, check fixEscapeCheck, read func() ([]github.Thread, error)) ([]fixwork.HeldThread,
	bool) {
	if check.ReviewID == 0 {
		return nil, false
	}
	threads, err := read()
	if err != nil {
		return nil, false
	}
	own := e.magnumLogins(w, fp)
	isOwn := func(c github.ThreadComment) bool {
		a := github.Account(c.AuthorLogin, c.AuthorType)
		return slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, a) })
	}
	out := make([]fixwork.HeldThread, 0, len(check.Reversals))
	for _, r := range check.Reversals {
		var found []fixwork.HeldThread
		for _, t := range threads {
			all := t.AllComments()
			if len(all) == 0 || !isOwn(all[0]) || all[0].ReviewID != check.ReviewID || t.Path != r.Path ||
				t.Line != r.EndLine && t.OriginalLine != r.EndLine {
				continue
			}
			found = append(found, fixwork.HeldThread{CommentID: all[0].ID, URL: all[0].URL, Path: r.Path, Line: r.EndLine, Priority: r.Priority})
		}
		if len(found) != 1 {
			return nil, false
		}
		out = append(out, found[0])
	}
	return out, true
}

// heldEntry is the "## Needs you" entry, in the factory's words, by which
// the loop carries the reversal in held thread h: an author's call of magnum's
// finding at its place, which the loop's calls name "decide magnum's P2 on
// <place>: …" (fixwork.LoopCalls).
func heldEntry(h fixwork.HeldThread) string {
	return fmt.Sprintf("%d %s %s:%d: not fixed. The author's call: magnum's re-review asks to change the lines a local round had the fixer "+
		"change, and the fixer leaves them until you decide which way they go.", h.CommentID, h.Priority, h.Path, h.Line)
}

// carryHolds carries holds, the threads of the reversals loop l of PR work
// w goes on beside, in l at now (the file's doc): each an author's call the
// loop carries (heldEntry, a group of its own under Carried beside the
// holds' threads file, writeHolds, which places it in magnum's thread),
// its thread among the loop's Calls (dated now unless the record dates it)
// and among its Holds. false, with l as it was, when an entry would not
// read as such a call (a place in other characters than a path's) or the
// threads file cannot be written: nothing could decide that call.
func (e *Engine) carryHolds(w registry.PRWork, l *fixLoop, holds []fixwork.HeldThread, now time.Time) bool {
	all := slices.Clone(l.Holds)
	entries := make([]string, 0, len(holds))
	for _, h := range holds {
		entry := heldEntry(h)
		if n, ok := fixwork.ReadNeedsYouEntry(entry); !ok || !n.AuthorsCall || n.ID != strconv.FormatInt(h.CommentID, 10) {
			return false
		}
		entries = append(entries, entry)
		if !slices.ContainsFunc(all, func(x fixwork.HeldThread) bool { return x.CommentID == h.CommentID }) {
			all = append(all, h)
		}
	}
	report, err := e.writeHolds(w, all)
	if err != nil {
		e.log.Warn("fix lane: record the threads a loop holds", "work", w.ID, "err", err)
		return false
	}
	l.Carried = append(slices.Clone(l.Carried), fixwork.FixCarry{Report: report, NeedsYou: entries})
	l.Holds = all
	if l.Calls == nil {
		l.Calls = map[string]time.Time{}
	}
	for _, h := range holds {
		if id := strconv.FormatInt(h.CommentID, 10); l.Calls[id].IsZero() {
			l.Calls[id] = now
		}
	}
	return true
}

// writeHolds writes the threads file of PR work w's holds (holdsDir: each
// held thread as magnum's own, at its place), and returns the report its
// carried group names (holdsReport, beside it).
func (e *Engine) writeHolds(w registry.PRWork, holds []fixwork.HeldThread) (string, error) {
	dir := filepath.Join(e.workDir(w), holdsDir)
	threads := make([]agents.ReviewThread, 0, len(holds))
	for _, h := range holds {
		threads = append(threads, agents.ReviewThread{CommentID: h.CommentID, URL: h.URL, Location: h.Path + ":" + strconv.Itoa(h.Line)})
	}
	b, err := json.MarshalIndent(threads, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := fsx.WriteFileAtomic(filepath.Join(dir, pipeline.ThreadsFile), b, 0o600); err != nil {
		return "", err
	}
	return filepath.Join(dir, holdsReport), nil
}

// liftHolds is loop l without its holds of decided (your decision in each
// lifted it: the fixer builds it, and a decision it does not build goes
// back to you, decisionsLeft), nor the carried calls of those threads.
func liftHolds(l fixLoop, decided []fixwork.HeldThread) fixLoop {
	lifted := map[string]bool{}
	for _, h := range decided {
		lifted[strconv.FormatInt(h.CommentID, 10)] = true
	}
	l.Holds = slices.DeleteFunc(slices.Clone(l.Holds), func(h fixwork.HeldThread) bool { return lifted[strconv.FormatInt(h.CommentID, 10)] })
	var carried []fixwork.FixCarry
	for _, c := range l.Carried {
		kept := slices.DeleteFunc(slices.Clone(c.NeedsYou), func(entry string) bool {
			n, ok := fixwork.ReadNeedsYouEntry(entry)
			return ok && lifted[n.ID]
		})
		if len(kept) > 0 {
			carried = append(carried, c.Kept(kept, c.AnsweredSet()))
		}
	}
	l.Carried = carried
	return l
}

// keptHolds are the threads earlier loop prev held for you that a new loop
// keeps holding (nextLoop): those whose calls it still asks (calls: the
// held end's while its attention stands, or what a start that did not go
// out started from), with the entries prev carried for them (heldEntry,
// carryHolds' group), so the new loop's fixer leaves them alone and its end
// asks them again until your decision in one lifts its hold (handOthers).
// A thread whose call it no longer asks (`magnum fix --done` lifted it, or
// your push and magnum's re-review replaced it) is held no more.
func keptHolds(prev fixLoop, calls map[string]time.Time) ([]fixwork.HeldThread, []fixwork.FixCarry) {
	kept := map[string]bool{}
	var holds []fixwork.HeldThread
	for _, h := range prev.Holds {
		id := strconv.FormatInt(h.CommentID, 10)
		if _, asked := calls[id]; asked {
			kept[id] = true
			holds = append(holds, h)
		}
	}
	var carried []fixwork.FixCarry
	for _, c := range prev.Carried {
		entries := slices.DeleteFunc(slices.Clone(c.NeedsYou), func(entry string) bool {
			n, ok := fixwork.ReadNeedsYouEntry(entry)
			return !ok || !kept[n.ID]
		})
		if len(entries) > 0 {
			carried = append(carried, c.Kept(entries, c.AnsweredSet()))
		}
	}
	return holds, carried
}

// heldDecideRefusal is a decide's refusal of a thread the PR's fix loop
// holds while it runs (runningHolds): the loop asks you for that thread at
// its end, where `magnum fix --decide` takes it. nil for any other decide.
func (e *Engine) heldDecideRefusal(ctx context.Context, p FixDecidePayload) error {
	w, holds := e.runningHolds(ctx, p.PRRef)
	for _, d := range p.Decide {
		if slices.ContainsFunc(holds, func(h fixwork.HeldThread) bool { return h.CommentID == d.Thread }) {
			return fmt.Errorf("the fix loop on %s runs (cycle %d of %d, %s) and holds thread %d for you beside its work: wait for the loop's end, "+
				"which asks you for it, then run `magnum fix --decide` on it; nothing was posted", prLabel(p.PRRef), w.Cycle, w.Cap, w.Phase,
				d.Thread)
		}
	}
	return nil
}

// runningHolds are the threads PR pr's fix loop holds while it runs (at
// work, in magnum's re-review of its push, or its next cycle in line), with
// its work; none when the loop does not run, and when the PR's work or its
// loop's record does not read (the decide's own checks come next).
func (e *Engine) runningHolds(ctx context.Context, pr PRRef) (registry.PRWork, []fixwork.HeldThread) {
	w, err := e.reg.PRWorkOf(ctx, pr.Repo, pr.Number)
	switch {
	case err != nil:
		return registry.PRWork{}, nil
	case !registry.PRWorkBusy(w.Phase) && w.Phase != registry.PRWorkReviewing && (w.Phase != registry.PRWorkQueued || w.Cycle <= 1):
		return w, nil
	}
	if l, ok, err := e.readLoop(w); err == nil && ok {
		return w, l.Holds
	}
	return w, nil
}

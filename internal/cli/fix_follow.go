package cli

// `magnum fix --wait` and `magnum merge-parent --wait` on a PR the factory
// fixes (DECISIONS "`magnum fix --wait` and `magnum open` on a PR the
// factory fixes"): the factory's answer started or queued its loop, and
// the follower follows that loop from the factory's own records, read
// only, as fixWatch follows magnum's from magnum's: where the loop is
// (pr_work's phase and cycle), its record (loop.json: the attention its
// end raised, what of the other reviewers' items its last fixer did not
// get) and the work's events after the follower's start (the factory's
// audit log, factoryread.FixEventsAfter, by an id cursor read before the
// request went out). Magnum's own PR states and runs show as they do for
// magnum's loop (the factory's re-review is magnum's round); its loop row
// and fix events, from before the flip, are never read. The loop is over
// when its work rests (idle, or held for you) and an end event of the
// factory's came after it did; it is said in magnum's words where the end
// is the same (ruling R5 of T7), in the factory's own where only the
// factory has it.

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixEndNotStarted is the end of a fix the factory queued that never
// started: dropped at its start (the PR moved off the head it was asked
// at, the review it fixes no longer stands) or refused there (no fixer
// starts). Only the factory's loop has it: magnum's fix that does not
// start is refused in the request's answer, or held.
const fixEndNotStarted = "not_started"

// factoryEndWait bounds how long the follower waits, while a factory daemon
// runs, for the end of a loop whose work it found at rest with no end after
// it. The factory rests the work first and writes the end's event last
// (endFixLoop, stopFix), after what each bounds on its own: for a failed or
// capped end, the read of the PR's threads on GitHub its words keep your
// decisions from (fixThreadsReadFor, 30 s); the fixer's park (two ctrl+c 1 s
// apart, then agents.QuitIdleTimeout, 10 s); and the checkout's release, a
// fetch of the PR (gitx's fetch timeout, 5 min) and then a reset of the copy
// or a worktree's removal (gitx's worktree timeout, 5 min). Their sum is 10
// min 42 s, so 11 minutes. --timeout, when shorter, still stops it first.
const factoryEndWait = 11 * time.Minute

// readFactoryEvents reads the factory's events of a PR's fix work after an
// id (factoryread.FixEventsAfter); a variable, so that a test sees what
// each poll reads.
var readFactoryEvents = factoryread.FixEventsAfter

// factoryWatch is the end of the follower of the factory's fix loop of a
// PR it fixes.
type factoryWatch struct {
	f    *reviewFollower
	role string // the factory's fixer role of the PR, in the loop's lines
	// cursor is the id of the newest of the factory's events read; events
	// the work's events after the follower's start, in order.
	cursor int64
	events []factoryread.FixEvent
	// phase and cycle are the loop's as last said, unread the words of a
	// read that failed as last said.
	phase  string
	cycle  int
	unread string
	// gone counts the polls that found the loop at rest and no end after it,
	// the first of them at restAt; down counts the last of them in a row
	// that found no factory daemon running, and waitSaid is that the wait
	// for the end was said.
	gone     int
	restAt   time.Time
	down     int
	waitSaid bool
	ending   *fixEnding // how the loop ended, once it did
}

// factoryFollow follows the factory's fix loop of PR t, which the request
// just answered started or queued: cursor is the newest of the factory's
// events before the request went out, start when it went out (magnum's
// runs at or after it show, the re-review's).
func factoryFollow(ctx context.Context, c *Context, d *actDeps, t actTarget, label string, cursor int64, start time.Time, o fixOpts, out fixJSON) int {
	w := &factoryWatch{cursor: cursor}
	w.role, _ = factoryFixer(d.Cfg, t.full())
	w.f = &reviewFollower{c: c, d: d, t: t, label: label, start: start, o: reviewOpts{timeout: o.timeout}, reqDone: true,
		progress: fixProgress(c, o), runs: map[string]string{}, verb: "fix", end: w.done,
		goesOn: fmt.Sprintf("the fix loop goes on (`magnum status %s` shows it, `magnum abort %s` stops it)", label, label)}
	code := w.f.run(ctx)
	out.State, out.Error = cmp.Or(w.f.out.State, out.State), w.f.out.Error
	if w.ending != nil {
		out.End = w.ending
		if code != 0 {
			out.Error = w.ending.Text
		}
	}
	if o.json {
		_ = writeJSON(c.Stdout, out)
	}
	return code
}

// done is the follower's completion: it says where the loop is when that
// changed and what its queued fix waits for, and the loop is over once its
// work rests and an end of it came after (factoryEndOf). The end event
// follows the work's rest, after the park and the release, so a rest with
// no end yet is waited on (noEnd); a registry that does not read is no end.
func (w *factoryWatch) done(ctx context.Context, _ store.PR) (code int, done bool) {
	f := w.f
	loop, err := factoryLoopOf(ctx, f.d, f.t)
	if err != nil {
		w.say(factoryread.Unreadable(err))
		return 0, false
	}
	w.read(ctx, loop)
	if loop.Running() || loop.Queued() {
		w.gone, w.down, w.waitSaid = 0, 0, false
		w.sayPhase(loop)
		return 0, false
	}
	end, found := factoryEndOf(w.events, loop, f.t)
	if !found {
		if end, found = w.noEnd(ctx); !found {
			return 0, false
		}
	}
	w.ending = &end
	why, ok := factoryEndAttention(loop, f.label)
	return sayFixEnd(f, end, why, ok), true
}

// noEnd is a poll that found the loop's work at rest with no end of the
// factory's after it. The factory writes that end only after it parks the
// fixer and releases the checkout, so it may come minutes after the rest:
// while a factory daemon runs, or whether one runs cannot be read, the
// follower waits for it up to factoryEndWait from the first such poll,
// saying once what it waits for when magnum's grace of fixEndGrace polls has
// passed. With no factory daemon running (actDeps.factoryRunning: pid 0)
// none can come, so fixEndGrace such polls in a row end it, saying so. over
// reports that the wait ended with no end, end the factory's words for it.
func (w *factoryWatch) noEnd(ctx context.Context) (end fixEnding, over bool) {
	f := w.f
	now := f.d.now()
	if w.gone++; w.gone == 1 {
		w.restAt = now
	}
	gone := "the fix loop ended, but the factory recorded no end for it"
	status := fmt.Sprintf(" (`magnum status %s` shows what it left)", f.label)
	if pid, err := f.d.factoryRunning(ctx); err == nil && pid == 0 {
		if w.down++; w.down >= fixEndGrace {
			return fixEnding{Kind: fixEndGone, Text: gone + ", and no factory daemon runs to record one" + status}, true
		}
	} else {
		w.down = 0 // one runs, or the check failed: an end may still come
	}
	if now.Sub(w.restAt) >= factoryEndWait {
		return fixEnding{Kind: fixEndGone, Text: gone + status}, true
	}
	if w.gone >= fixEndGrace && w.down == 0 && !w.waitSaid {
		w.waitSaid = true
		fmt.Fprintf(f.progress, "%s  %s: waiting up to %s for it\n", actClock(now), factoryEndWaitWords, factoryEndWait)
	}
	return fixEnding{}, false
}

// factoryEndWaitWords say what the follower waits for when the factory's
// end of a loop at rest has not come within magnum's grace.
const factoryEndWaitWords = "the fix loop rests, and the factory records its end after it parks the fixer and releases the checkout"

// read reads the work's events after the cursor (the PR's repository as
// the factory stores it, loop.PR, once its row is read) and says each
// fix.waits among them, what the queued fix waits for; a read that fails
// is said and tried again at the next poll.
func (w *factoryWatch) read(ctx context.Context, loop factoryread.FixLoop) {
	pr := factoryread.PR{Repo: cmp.Or(loop.PR.Repo, w.f.t.full()), Number: w.f.t.PR.Number}
	evs, err := readFactoryEvents(ctx, w.f.d.Layout, pr, w.cursor)
	if err != nil {
		w.say("the factory's events cannot be read (" + textx.Clip(err.Error(), 200) + ")")
		return
	}
	for _, ev := range evs {
		w.cursor = ev.ID
		w.events = append(w.events, ev)
		if ev.Kind == "fix.waits" {
			fmt.Fprintf(w.f.progress, "%s  waiting: %s\n", actClock(w.f.d.now()), actClean(ev.Text))
		}
	}
}

// say prints what keeps the follower from reading the factory's loop,
// once while it stays the same.
func (w *factoryWatch) say(what string) {
	if what == w.unread {
		return
	}
	w.unread = what
	fmt.Fprintf(w.f.progress, "%s  %s\n", actClock(w.f.d.now()), what)
}

// sayPhase prints where the loop is when its phase or cycle changed:
// "fx-fixer fix cycle 1 of 3: fixing", the factory's own words for its
// local review, its push and a cycle in line, "magnum's re-review" while
// the loop waits for it.
func (w *factoryWatch) sayPhase(loop factoryread.FixLoop) {
	if loop.Phase == w.phase && loop.Cycle == w.cycle {
		return
	}
	w.phase, w.cycle = loop.Phase, loop.Cycle
	doing := loop.Doing()
	switch {
	case doing != "":
	case loop.Phase == registry.PRWorkQueued:
		doing = "in line"
	case loop.Phase == registry.PRWorkReviewing:
		doing = "magnum's re-review"
	default:
		doing = loop.Phase
	}
	fmt.Fprintf(w.f.progress, "%s    %s fix cycle %d of %d: %s\n", actClock(w.f.d.now()), cmp.Or(w.role, "the fixer"), loop.Cycle, loop.Cap, doing)
}

// factoryEndOf reads how the factory's loop of PR t ended from the work's
// events evs: the latest of its ends that came once the work rested
// (loop.PhaseAt: a cycle's fix.needs_you after a push comes before the
// re-review, while the loop is at work, and ends nothing), in magnum's
// words where the end is the same: clean after the loop's cycles (with what
// of the other reviewers' items its last fixer did not get, from its
// record), pushed nothing (the fixer's replies of the cycle, PushedNothingEnd
// in the factory's end), needs you, the merge of the parent, ended, aborted
// (the factory's stop serves `magnum abort` and `magnum ignore` alike); and
// in the factory's own for a queued fix that never started.
func factoryEndOf(evs []factoryread.FixEvent, loop factoryread.FixLoop, t actTarget) (fixEnding, bool) {
	var end fixEnding
	found := false
	replied := ""
	for _, ev := range evs {
		msg := actClean(ev.Text)
		if ev.Kind == "fix.replied" {
			replied = msg
			continue
		}
		if ev.At.Before(loop.PhaseAt) {
			continue
		}
		var e fixEnding
		switch ev.Kind {
		case "fix.done":
			e = fixEnding{fixEndClean, "clean"}
			if loop.Cycle > 0 {
				e.Text += " after " + textx.Count(loop.Cycle, "fix cycle", "fix cycles")
			}
			if loop.OthersUnread != "" {
				e.Text += fmt.Sprintf(" for magnum's findings; the other reviewers' threads and comments were %s: `magnum fix %s#%d` reads them again",
					actClean(loop.OthersUnread), t.full(), t.PR.Number)
			}
		case "fix.needs_you", "fix.capped":
			e = fixEnding{fixEndNeedsYou, "needs you: " + strings.TrimPrefix(msg, "fix: ")}
		case "fix.ended":
			if rest, ok := strings.CutPrefix(msg, fixMergeEnds); ok {
				e = fixEnding{fixEndMerged, rest}
				break
			}
			if strings.HasPrefix(ev.Text, factory.PushedNothingEnd) {
				e = fixEnding{fixEndNothing, "pushed nothing: " + cmp.Or(replied, msg)}
				break
			}
			fallthrough
		case "fix.failed":
			for _, prefix := range []string{"fix loop ended: ", "the fix loop ends: "} {
				msg = strings.TrimPrefix(msg, prefix)
			}
			e = fixEnding{fixEndEnded, "ended: " + msg}
		case "fix.stopped":
			e = fixEnding{fixEndAborted, "aborted"}
		case "fix.dropped", "fix.refused":
			e = fixEnding{fixEndNotStarted, "not started: " + msg}
		default:
			continue
		}
		end, found = e, true
	}
	return end, found
}

// factoryEndAttention is the attention the end of the factory's loop left
// you, as magnum's row of the PR says it once the factory raised it there
// (the fix kind's words of loop.json's attention): only an attention raised
// once the work rested, which is this end's, never one an earlier loop's
// end left in a record no new loop rewrote (a fix that never started).
func factoryEndAttention(loop factoryread.FixLoop, label string) (attention.Reason, bool) {
	a := loop.Attention
	if a == nil || a.Why == "" || a.At.Before(loop.PhaseAt) {
		return attention.Reason{}, false
	}
	return attention.Explain(attention.KindFix, fixwork.AttentionMessage(a.Why), label), true
}

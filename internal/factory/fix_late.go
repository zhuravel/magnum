package factory

// A fixer that works past its limit (DECISIONS "A fixer that finishes just
// after its limit keeps its result"). Three things keep the work of a turn
// that needed longer than it had:
//
//   - The limit follows the merge. A turn whose prompt names a conflict with
//     the base has fixConflictTime more per conflicting file, at most its
//     role's timeout again (turnTime).
//   - A line that does not arrive ends no turn. A fixer that its time-up line
//     could not reach (it did not come to rest after its interrupt) is still
//     at work: the turn waits pipeline.TimeUpGrace for its end, asks once
//     more, and waits as long again (timeUp).
//   - The next loop takes up a kept merge. A loop that starts after a turn
//     that failed, at the head that turn worked on, and finds the head in
//     conflict with its base, looks at the commits that turn left on no
//     remote (fixwork.Ledger.Kept): one whose first commit after the head is
//     a merge of the base's tip, or of an earlier tip of it, is that merge.
//     The step of the merge of the parent moves the checkout to it
//     (Copies.SwitchFix), and the prompt says that the merge is made and asks
//     the fixer to check it, not to make it again. The head the cycle fixes
//     stays the PR's head on GitHub, so the cycle's local review reads the
//     merge as it reads one the fixer made in its own turn, and it goes out
//     as every held commit does, always after a round. Only a loop that holds its push
//     for that review takes one up.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixConflictTime is what one conflicting file adds to the time of a turn
// that merges the base.
const fixConflictTime = 2 * time.Minute

// lateWork is what the loop's record keeps of the loop before it, whose last
// turn failed: the head that turn worked on (Head), when it started (Since)
// and the checkout's HEAD at its end (After).
type lateWork struct {
	Head  string    `json:"head"`
	Since time.Time `json:"since"`
	After string    `json:"after,omitempty"`
}

// lateOf is what a new loop of PR work w keeps of the last one's failed turn:
// its turn record's, which the start retires; with none (a loop whose fixer
// never started), what that loop kept, and so for a loop that went back in
// line before its fixer started. nil after a loop that ended otherwise, your
// stop above all, and for a turn whose prompt never went out.
func (e *Engine) lateOf(w registry.PRWork) *lateWork {
	l := e.loopOf(w)
	switch {
	case l.LateLeft:
		return nil
	case l.Ended == "" && l.Unstarted:
		return l.Late
	case l.Ended != causeFailed:
		return nil
	}
	t, ok, err := e.readTurn(w)
	switch {
	case err != nil:
		return nil
	case !ok:
		return l.Late
	case t.Outcome != settledFailed || t.HeadBefore == "" || t.Run == "" || t.Started.IsZero():
		return nil
	}
	return &lateWork{Head: t.HeadBefore, Since: t.Started, After: t.HeadAfter}
}

// keepLate is lateOf for the loop that starts on PR work w now, written in
// the last loop's record first: a start cut between the turn record's removal
// and the new loop's record finds it there.
func (e *Engine) keepLate(w registry.PRWork) (*lateWork, error) {
	l, ok, err := e.readLoop(w)
	if err != nil {
		return nil, keptAsItIs(err)
	}
	late := e.lateOf(w)
	if !ok || late == nil && l.Late == nil {
		return late, nil
	}
	l.Stray = l.Stray || l.Late != nil // nextLoop
	l.Late = late
	if err := e.writeLoop(w, l); err != nil {
		return nil, fmt.Errorf("the last loop's record cannot keep its failed turn (%w)", err)
	}
	return late, nil
}

// lateKept are the kept commits of PR work w that its loop l may take up in
// checkout fc, newest first: the ones kept since the failed turn started at
// this head, and the one it ended at; a ref found in the clone with no time of
// its keep says nothing of whose it is. None for a loop whose push waits for
// no local review, and for a fix of the CI's or QA's alone.
func (e *Engine) lateKept(ctx context.Context, w registry.PRWork, l fixLoop, fc FixCheckout) []fixwork.KeptCommit {
	if !e.lateTakes(w, l, fc) {
		return nil
	}
	if cur, err := e.reg.PRWorkByID(ctx, w.ID); err == nil { // the claim may have kept one since w was read
		w = cur
	}
	return e.lateOnes(*l.Late, w.Ledger.Kept)
}

// lateTakes reports whether loop l of PR work w may take up a kept merge in
// checkout fc.
func (e *Engine) lateTakes(w registry.PRWork, l fixLoop, fc FixCheckout) bool {
	return l.Late != nil && l.Late.Head == fc.Head && w.Cycle <= 1 && e.localReviewOn() && l.CIHead == "" && l.QAHead == "" && l.Mode != FixModeMerge
}

// lateOnes are the commits of kept that the turn late left, newest first, but
// for one the checkout could not move to.
func (e *Engine) lateOnes(late lateWork, kept []fixwork.KeptCommit) []fixwork.KeptCommit {
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	var out []fixwork.KeptCommit
	for _, k := range slices.Backward(kept) {
		if k.SHA != "" && !e.keptLeft[k.SHA] && (k.SHA == late.After || !k.At.IsZero() && !k.At.Before(late.Since)) {
			out = append(out, k)
		}
	}
	return out
}

// keptMoveError is a move of the checkout to a kept merge, or back from it,
// that failed: one that something holds waits (mergeMoveWaits).
type keptMoveError struct{ error }

func (k keptMoveError) Unwrap() error { return k.error }

// takeKept moves the checkout of the step in to the merge of c's base that an
// earlier turn made and the factory kept (among in.kept, or under one of
// them), and names it in rec (Kept, KeptTip); rec as it is when there is none
// the fixer of the step could push.
// A move that something holds waits (keptMoveError). A checkout that cannot be
// moved goes back to the head, and the fixer merges the base itself.
func (e *Engine) takeKept(ctx context.Context, git MergeGit, in parentIn, rec parentRecord, c fixwork.Conflict) (parentRecord, error) {
	_, who, app := e.fixerSignature(in.role.Identity)
	if !app { // a fixer that commits as you: its merge and one of yours read the same
		return rec, nil
	}
	for _, k := range in.kept {
		if at, err := git.RevParse(ctx, cmp.Or(k.Clone, in.fc.Path), k.Ref); err != nil || at != k.SHA { // you deleted it since
			continue
		}
		merge, tip := keptMerge(ctx, git, in.fc.Path, in.fc.Head, k.SHA, who.Email, c)
		if merge == "" {
			continue
		}
		moved, err := e.d.Copies.SwitchFix(ctx, in.w, merge)
		e.keptAfter(in.w, moved.Kept)
		if err == nil {
			rec.Kept, rec.KeptTip = merge, tip
			e.event(ctx, in.w.TaskID, "fix.kept_taken", registry.PhaseInfo, fmt.Sprintf("%s: the fixer starts from %s, the merge of %s at %s "+
				"that an earlier turn made and did not push: it checks the merge, and the local review reads it before the push", in.label(),
				textx.ShortSHA(merge), c.Base, textx.ShortSHA(tip)))
			return rec, nil
		}
		if ctx.Err() != nil {
			return rec, ctx.Err()
		}
		if claimWaitWhat(err) != "" {
			return rec, keptMoveError{err}
		}
		e.event(ctx, in.w.TaskID, "fix.kept_left", registry.PhaseInfo, fmt.Sprintf("%s: the checkout could not move to the kept merge %s (%s): "+
			"the fixer merges %s itself", in.label(), textx.ShortSHA(merge), textx.Clip(textx.FirstLine(startFailRedact(err.Error())), 200), c.Base))
		e.claimMu.Lock()
		e.keptLeft[k.SHA] = true // a move back that waits runs the step again: straight back then
		e.claimMu.Unlock()
		_, err = e.switchBack(ctx, in)
		return rec, err
	}
	return rec, nil
}

// switchBack moves the checkout of the step in to the PR's head again, and
// returns the commits its guard kept. The
// step of a loop after a failed one starts with it: a step cut short, or a
// move back that waited, may have left the checkout at a kept merge, or its
// databases half loaded, and the claim after it takes its own steps as done.
func (e *Engine) switchBack(ctx context.Context, in parentIn) ([]fixwork.KeptCommit, error) {
	back, err := e.d.Copies.SwitchFix(ctx, in.w, in.fc.Head)
	e.keptAfter(in.w, back.Kept)
	if err != nil {
		return back.Kept, keptMoveError{fmt.Errorf("the checkout %s back to %s: %w", in.fc.Name, textx.ShortSHA(in.fc.Head), err)}
	}
	return back.Kept, nil
}

// keptMerge is the merge of c's base into head that the kept commit sha is or
// is built on, and the tip it merged, read from git in a repository of the
// factory's own on the checkout at dir's objects, as heldMerge reads a
// fixer's: the first commit after head on sha's first-parent chain, when it
// merges c's tip or an ancestor of it into head. The commits after it are
// left: the prompt and the review name the merge. "" for any other commit,
// one not by the email by (the fixer App's, whose push takes its own commits
// alone), one whose remerge diff git cannot make (nobody could review its
// resolution), and one git cannot read.
func keptMerge(ctx context.Context, git MergeGit, dir, head, sha, by string, c fixwork.Conflict) (merge, tip string) {
	if err := git.Isolated(ctx, dir, func(iso string) error {
		chain, err := git.FirstParentIdentities(ctx, iso, head, sha)
		if err != nil || len(chain) == 0 {
			return err
		}
		first := chain[len(chain)-1] // newest first
		if len(first.Parents) != 2 || first.Parents[0] != head {
			return nil
		}
		if !strings.EqualFold(first.AuthorEmail, by) || !strings.EqualFold(first.CommitterEmail, by) {
			return nil
		}
		on := strings.EqualFold(first.Parents[1], c.SHA)
		if !on {
			if on, err = git.IsAncestor(ctx, iso, first.Parents[1], c.SHA); err != nil {
				return err
			}
			// a workflow the PR lacks goes out in a lone merge of the tip of now alone (magnum push)
			if flows, err := git.ChangedPaths(ctx, iso, head, c.SHA, fixwork.WorkflowsPath); err != nil || len(flows) > 0 {
				return err
			}
		}
		if on {
			if _, err := remergeOf(ctx, git, iso, first.SHA); err != nil {
				return err
			}
			merge, tip = first.SHA, first.Parents[1]
		}
		return nil
	}); err != nil {
		return "", ""
	}
	return merge, tip
}

// remergeOf is the remerge diff of merge, read in the repository iso of the
// factory's own; "" for a merge that is git's own.
func remergeOf(ctx context.Context, git MergeGit, iso, merge string) (string, error) {
	files, err := git.RemergeFiles(ctx, iso, merge)
	if err != nil || len(files) == 0 {
		return "", err
	}
	return git.RemergeDiff(ctx, iso, merge, files...)
}

// wholeMerges are the merges of the base that a cycle whose rounds review
// from its base (cycleLocal.Full, or a carry) may hold: the kept one, and the
// fixer's own ones that a carry took out of Merge.
func (l cycleLocal) wholeMerges() []string {
	var out []string
	for _, m := range append([]string{l.Kept}, l.Carriers...) {
		if m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// keptRemerge is the remerge diffs of those merges that the head still holds:
// the change from the base does not show what a merge dropped of the base's
// side.
func (e *Engine) keptRemerge(ctx context.Context, dir string, lc cycleLocal) (diff string, err error) {
	git := e.mergeGit()
	if git == nil {
		return "", errors.New("no git reads the kept merge")
	}
	err = git.Isolated(ctx, dir, func(iso string) error {
		for _, m := range lc.wholeMerges() {
			held, err := git.IsAncestor(ctx, iso, m, lc.Head)
			if err != nil {
				return err
			}
			if !held {
				continue
			}
			d, err := remergeOf(ctx, git, iso, m)
			if err != nil {
				return err
			}
			diff += d
		}
		return nil
	})
	return diff, err
}

// keptRefused reports whether the fixer of a cycle that started from a kept
// merge says that a conflict needs you (rep) while its head still holds that
// merge: it could not drop it, so nothing of it may go out.
func (e *Engine) keptRefused(ctx context.Context, dir string, lc cycleLocal, rep fixwork.FixReport, head string) bool {
	return lc.Kept != "" && saysConflict(rep) && e.holdsCommit(ctx, dir, lc.Kept, head)
}

// saysConflict reports whether a fixer's report lists a conflict under Needs
// you, as the skill words one.
func saysConflict(rep fixwork.FixReport) bool {
	return slices.ContainsFunc(rep.NeedsYou, func(n string) bool { return strings.HasPrefix(n, "conflict:") })
}

// holdsCommit reports whether head has sha in its history; a read that fails
// says that it has.
func (e *Engine) holdsCommit(ctx context.Context, dir, sha, head string) bool {
	git := e.mergeGit()
	if git == nil {
		return true
	}
	held, err := git.IsAncestor(ctx, dir, sha, head)
	return err != nil || held
}

// holdKept notes that this daemon moved the checkout PR work w holds to the
// kept merge (atKept).
func (e *Engine) holdKept(w registry.PRWork, merge string) {
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	if h, ok := e.fixHeld[w.ID]; ok && h.cycle == w.Cycle {
		h.kept = merge
		e.fixHeld[w.ID] = h
	}
}

// atKept reports whether the checkout at dir of PR work w is where rec's step
// left it: at the kept merge it took up, for one that took one up. A new
// claim (after a restart) sets the checkout's row to the PR's head, so the
// step runs again after one, and decides again whether the loop may.
func (e *Engine) atKept(ctx context.Context, w registry.PRWork, rec parentRecord, dir string) bool {
	if rec.Kept == "" {
		return true
	}
	e.claimMu.Lock()
	held := e.fixHeld[w.ID].kept
	e.claimMu.Unlock()
	if held != rec.Kept || e.d.Git == nil {
		return false
	}
	head, err := e.d.Git.RevParse(ctx, dir, "HEAD")
	return err == nil && head == rec.Kept
}

// turnTime is the time a turn of PR work w's cycle has: role's timeout, and
// for a conflict its prompt asks the fixer to merge fixConflictTime more per
// file, at most that timeout again. A merge an earlier turn made (takeKept)
// adds nothing: the fixer only checks it.
func (e *Engine) turnTime(w registry.PRWork, timeout time.Duration) time.Duration {
	rec, ok := e.cycleParent(w)
	c := rec.conflict()
	if !ok || c.SHA == "" || rec.Kept != "" && strings.EqualFold(rec.KeptTip, c.SHA) {
		return timeout
	}
	return timeout + min(time.Duration(len(c.Paths))*fixConflictTime, timeout)
}

// timeUp tells the fixer of turn t on PR work w, whose time is up now, to
// write its report, and waits pipeline.TimeUpGrace for the end of its turn
// from then (fix.time_up). A line that does not reach it (Untold) ends no
// turn: a fixer at work may be about to finish, and its run's end is settled
// as any other. One that may have arrived counts as arrived, and the ask is
// recorded before it goes out, so a restart right after it types it no second
// time. again: the second and last ask of such a turn, after that wait.
func (e *Engine) timeUp(ctx context.Context, w registry.PRWork, t fixerTurn, now time.Time, again bool) {
	words := textx.DurationWords(t.Timeout)
	t.TimeUp, t.Asked, t.Untold = now, again, "" // the ask: the line's own wait counts against the grace, as a round's does
	if err := e.writeTurn(w, t); err != nil {
		e.fixNote(ctx, w, "turn record", "its turn's record cannot be written ("+err.Error()+"): the word that its time is up waits")
		return
	}
	err := e.d.Runtime.TellFixer(ctx, t.Run, fmt.Sprintf(fixTimeUpTextLocal, words, t.Report, agents.ReportMarker(t.Run)))
	said := "asked it to write its report now, waiting"
	switch {
	case err != nil && !agents.ToldNothing(err): // it may have arrived: never typed twice
		said = "it may not have got the word to write its report now (" + textx.Clip(err.Error(), 300) + "), waiting"
	case err != nil:
		t.Untold = textx.Clip(err.Error(), 300)
		said = "it could not be asked for its report (" + t.Untold + ") and may still finish by itself, waiting"
		if err := e.writeTurn(w, t); err != nil {
			e.log.Warn("fix lane: record a fixer's unheard time-up", "work", w.ID, "err", err)
		}
	}
	e.event(ctx, w.TaskID, "fix.time_up", registry.PhaseInfo, fmt.Sprintf("%s: the fixer ran out of its %s: %s %s more (run %s)", workKey(w),
		words, said, textx.DurationWords(pipeline.TimeUpGraceLeft(e.now().Sub(now))), t.Run))
}

// timeUpOver ends the wait that timeUp began for turn t on PR work w: a turn
// its line did not reach is asked once more, any other fails.
func (e *Engine) timeUpOver(ctx context.Context, w registry.PRWork, t fixerTurn, now time.Time) {
	words, grace := textx.DurationWords(t.Timeout), textx.DurationWords(pipeline.TimeUpGrace)
	after := ""
	if t.Asked {
		after = ", after the second word to write it"
	}
	switch {
	case t.Untold == "":
		e.endTurn(ctx, w, t, turnFailed, fmt.Sprintf("it ran out of its %s and wrote no report in %s more", words, grace)+after)
	case !t.Asked:
		e.timeUp(ctx, w, t, now, true)
	default:
		e.endTurn(ctx, w, t, turnFailed, fmt.Sprintf("it ran out of its %s, could not be asked for its report twice, and did not end its turn in %s "+
			"more: %s", words, textx.DurationWords(2*pipeline.TimeUpGrace), t.Untold))
	}
}

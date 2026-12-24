package engine

// The merge line: one line that answers "can I merge?" of the operator's
// own PR (waits.MergeLineOf): who works on the PR now, what blocks the
// merge and how many optional items are left. MergeLineFacts gathers what
// it says from magnum's registry, the merge facts the poll recorded
// (ReadMergeFacts) and one read of the factory's fix loops
// (factoryread.ReadFixLoops, ReadEveryFixLoop), never from GitHub, so the
// tick asks it of every own PR and the board of every own row. The status
// comment carries GitHub's form right after its marker line (writeStatus),
// with a sum of its own (kvPRMergeLine) beside the body's and the factory
// part's: an equal sum edits nothing, a new one edits the comment under
// the same spacing (statusEvery, statusWritesPerTick), and the comment's
// last edit drops the line, which answers nothing on a PR that is over.
// Where magnum's own lines have nothing new to say of the PR (a head it
// does not review), the line still follows the head (followMergeLine): it
// never stays "yes" for an older one. The board's tag and card and `magnum
// status <pr>` show the same line from the same facts.
//
// A fixer is in the line only while one works, waits in line or is due by
// itself. What keeps a loop from starting is read as a fact, never taken
// for a loop in line (mergeFix.settle): the author's stop of the loop (the
// look's ledger), a pause of the daemon that fixes the PR, the factory's
// fixes switched off, a review the factory refuses for good (its
// autofix.json), and a look that needs the author only for the loop's own
// end. Then nobody works on the PR, the loop's state says why, and the
// answer follows what is left to fix.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/waits"
)

// kvPRMergeLine holds the sum (statusSum) of the merge line the PR's status
// comment last carried; absent: none.
func kvPRMergeLine(prID int64) string { return fmt.Sprintf("pr.%d.merge_line", prID) }

// kvPRMergeRest holds the text the PR's status comment last carried under
// its merge line (statusText of magnum's lines and the factory part): what
// an edit of the line alone writes back when magnum's lines have nothing
// new to say (followMergeLine). Absent with kvPRMergeLine.
func kvPRMergeRest(prID int64) string { return fmt.Sprintf("pr.%d.merge_rest", prID) }

// kvPRFixAfter holds the id of the review whose round's end is over for the
// PR's fix loop (fixDecided): fixAfterRound returned, with a loop of
// magnum's own started or none. The merge line of autofix = "own" reads it:
// before it names the head's review, a loop may still start. Absent: no
// round of this build ended on the PR.
func kvPRFixAfter(prID int64) string { return fmt.Sprintf("pr.%d.fix_after", prID) }

// fixDecided records that the end of the round that posted review (its id;
// 0 for a round that posted none) is over for the PR's fix loop: launch
// calls it once fixAfterRound returned, or was skipped for a round a stop
// ended, which starts no loop.
func (e *Engine) fixDecided(ctx context.Context, prID, review int64) {
	if review != 0 && ctx.Err() == nil {
		e.setKV(ctx, kvPRFixAfter(prID), strconv.FormatInt(review, 10))
	}
}

// fixDecidedOn reports whether the end of the round that posted review is
// over for pr's fix loop: kvPRFixAfter names the review, or the daemon
// started after the review was posted (store.KVDaemonStartedAt), so no
// round's end is still to come for it.
func fixDecidedOn(ctx context.Context, st *store.Store, prID int64, review store.ReviewSummary) (bool, error) {
	v, ok, err := st.GetKV(ctx, kvPRFixAfter(prID))
	if err != nil || ok && v == strconv.FormatInt(review.ReviewID, 10) {
		return err == nil, err
	}
	v, ok, err = st.GetKV(ctx, store.KVDaemonStartedAt)
	if err != nil || !ok {
		return false, err
	}
	started, err := store.ParseTime(v)
	return err == nil && review.At.Before(started), nil
}

// MergeFactory is one read of the factory for the merge lines: its fix
// loops (factoryread.ReadFixLoops, ReadEveryFixLoop) and whether its daemon
// still looks at the PRs it fixes (Looks: its last look, look.json, within
// fixwork.OpenStalePolls of its polls). Records of a factory that no longer
// looks say what was, not what is: a loop they show at work, in line or
// under review is not known then, and so is a loop its look would start; a
// loop they show stopped still is, and so is a verdict that nothing is
// open: a factory that does not look starts no fix. Paused is whether a
// pause is asked of it (FactoryPaused): it starts no loop until that ends.
type MergeFactory struct {
	Loops  *factoryread.FixLoops
	Looks  bool
	Paused bool
}

// FactoryPaused reports whether a pause is asked of the factory daemon of
// layout l at now (pause.json, `magnum pause`): one with no end, one whose
// end is still to come, or a record that does not read, over which the
// factory holds a pause too. No file, or an empty one, is no pause.
func FactoryPaused(l paths.Layout, now time.Time) bool {
	b, err := os.ReadFile(l.FactoryPause())
	if err != nil || strings.TrimSpace(string(b)) == "" {
		return err != nil && !errors.Is(err, fs.ErrNotExist)
	}
	var p struct {
		Since time.Time `json:"since"`
		Until time.Time `json:"until"`
	}
	if json.Unmarshal(b, &p) != nil || p.Since.IsZero() {
		return true
	}
	return p.Until.IsZero() || p.Until.After(now)
}

// MergeLoops gives the factory's read (MergeFactory) to MergeLineFacts,
// which asks only for a PR the factory fixes: a caller with several PRs
// answers every call from one read of the factory's registry (a tick's, a
// refresh's). Its error is why that registry could not be read: the PR then
// reads "not known yet", never by magnum's rows of it, which are from
// before the flip. A nil MergeLoops read nothing: a PR the factory fixes is
// not known then either.
type MergeLoops func() (MergeFactory, error)

// MergeLineFacts are the facts of the merge line (waits.MergeLineOf) of pr
// in repository full ("owner/name") at now, from magnum's registry st, the
// merge facts the poll recorded there and loops, the caller's read of the
// factory; it calls GitHub for none of them. The round is the PR's state (a
// round under way, or one that waits: queued, a re-review pending,
// claimed). The counts are those of magnum's last review when it is of the
// head and its result reads (store.LastReviewSummaries; a review of the
// head without one is ReviewUnread): the open P0 to P2, new and still open,
// without the calls that are among them, the optional items the status
// comment's posted line counts, and whether its verdict is blocking. The
// fix loop is the factory's of a PR it fixes (its owner row,
// fixwork.FactoryFixes), else magnum's own rows, and the look what the
// watch's automatic fix says of the head (mergeLook), which also reads what
// keeps a loop from starting into the loop's state. The calls are those on
// problems: a call on an optional item is among the optional items, never
// both. The checks are the head's as the merge judge reads the required
// ones, then its rollup (mergeLineCI); the review gate is unread while the
// registry holds none; the verdict is the judge's (waits.JudgeMerge over
// ReadMergeFacts), and the staging deploy what the registry's staging
// record and the head's file list say comes before the merge
// (mergeLineStaging). Fresh is false when a read failed, the factory's
// registry included; a record that does not parse is a fact of its own
// (waits.MergeFixUnread, waits.MergeLookUnknown), never that.
func MergeLineFacts(ctx context.Context, st *store.Store, cfg *config.Config, loops MergeLoops, full string, pr store.PR,
	now time.Time) waits.MergeLineFacts {
	f := waits.MergeLineFacts{Head: pr.HeadSHA, Round: mergeRound(pr), GateUnread: pr.ReviewGate == nil, Fresh: true}
	problems := 0
	var review *store.ReviewSummary
	if pr.HeadSHA != "" && deref(pr.ReviewedSHA) == pr.HeadSHA {
		sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
		last, ok := sums[pr.ID]
		switch {
		case err != nil:
			f.Fresh = false
		case ok && last.ReviewID != 0 && last.ReviewID == deref(pr.LastReviewID):
			f.Reviewed, f.Blocking, review = true, last.Verdict == store.VerdictBlocking, &last
			problems = last.Counts[0] + last.Counts[1] + last.Counts[2] + last.OpenProblems()
			f.Optional = last.Counts[3] + last.Simplifications
			if last.OpenCounts != nil {
				f.Optional += last.OpenCounts[3]
			}
		default:
			f.ReviewUnread = true
		}
	}
	fix := mergeFixOf(ctx, st, cfg, loops, full, pr, review)
	look, read := mergeLook(ctx, st, cfg, full, pr, &fix, review)
	f.Fix, f.Calls, f.Fresh = fix.fix, fix.calls, f.Fresh && fix.read && read
	f.Problems, f.Look = max(problems-fix.problems, 0), look
	m, err := ReadMergeFacts(ctx, st, cfg, full, pr)
	if err != nil {
		f.Fresh = false
	}
	f.Decision, f.Verdict = m.Decision, waits.JudgeMerge(m, now)
	if f.CI, err = mergeLineCI(ctx, st, cfg, full, pr); err != nil {
		f.Fresh = false
	}
	f.Staging = mergeLineStaging(ctx, st, cfg, full, pr, now)
	return f
}

// mergeLook is what the automatic fix of pr's watch says of the head
// (waits.MergeLook), by its autofix: none for "never", and for a
// repository cfg does not watch. Under "open" it is the look's verdict,
// magnum's (KVPROpen) or, for a PR the factory fixes, the factory's
// (FixLoop.Verdict), read by mergeLookOf and settled against what holds a
// start (mergeFix.settle): the author's stop of the loop (the ledger's
// hold, which the factory's is read from here), a pause, the factory's
// fixes off, a factory that no longer looks. Under "own" a loop starts by
// itself on a review of the head with fix work that is no approval, on a
// PR whose loop neither runs nor is held or off (mergeOwnLook). It may
// change fix: the state of a loop that does not start says why. read is
// false when magnum's registry failed.
func mergeLook(ctx context.Context, st *store.Store, cfg *config.Config, full string, pr store.PR, fix *mergeFix,
	review *store.ReviewSummary) (look waits.MergeLook, read bool) {
	if cfg == nil {
		return waits.MergeLookNone, true
	}
	w := cfg.WatchFor(full)
	if w == nil {
		return waits.MergeLookNone, true
	}
	switch cfg.AutofixFor(w) {
	case config.AutofixOpen:
		var v OpenVerdict
		ok := false
		switch {
		case !fix.factory:
			raw, found, err := st.GetKV(ctx, KVPROpen(pr.ID))
			if err != nil {
				return waits.MergeLookUnknown, false
			}
			if found {
				v, ok = ParseOpenVerdict(raw)
			}
		case fix.loop != nil && fix.loop.Verdict != nil:
			v, ok = *fix.loop.Verdict, true
			reviewed := time.Time{}
			if review != nil {
				reviewed = review.At
			}
			fix.stop = fix.loop.Look.Stopped.Holds(pr.HeadSHA, reviewed)
		}
		return fix.settle(mergeLookOf(v, ok, pr, fix)), true
	case config.AutofixOwn:
		return mergeOwnLook(ctx, st, pr, fix, review)
	}
	return waits.MergeLookNone, true
}

// mergeOwnLook is mergeLook under autofix = "own" for a review of the head
// with fix work that is no approval, on a PR whose loop may start (none,
// or one the author stopped before this review). Magnum's own loop starts
// at the end of the review's round, after the PR's row says reviewed: until
// that end is over for this review (fixDecidedOn) magnum cannot tell, and
// after it its rows say the loop. The factory queues its own at its next
// tick: the fixer is in line until the factory's work on the PR moved after
// the review (PhaseAt), or its record says that it refuses this review for
// good (FixLoop.Autofix: the loop's state then says why), and what holds a
// start is settled as under "open".
func mergeOwnLook(ctx context.Context, st *store.Store, pr store.PR, fix *mergeFix, review *store.ReviewSummary) (waits.MergeLook, bool) {
	state := &fix.fix.State
	startable := *state == waits.MergeFixNone || *state == waits.MergeFixStopped
	if !startable || review == nil || review.WorkFindings() == 0 || strings.HasPrefix(strings.ToUpper(review.Event), "APPROVE") {
		return waits.MergeLookNone, true
	}
	if !fix.factory {
		switch decided, err := fixDecidedOn(ctx, st, pr.ID, *review); {
		case err != nil:
			return waits.MergeLookUnknown, false
		case !decided:
			return waits.MergeLookUnknown, true
		}
		return waits.MergeLookNone, true
	}
	if l := fix.loop; l != nil {
		switch {
		case !l.PhaseAt.Before(review.At):
			return waits.MergeLookNone, true // its work on the PR moved after the review: it decided
		case l.Autofix.Refused == "":
		case l.Autofix.Refused == review.RunID && *state == waits.MergeFixNone:
			*state = waits.MergeFixEnded
			if l.Autofix.Why == factoryread.AutofixNoFixer {
				*state = waits.MergeFixNoFixer
			}
			return waits.MergeLookNone, true
		case l.Autofix.Refused == review.RunID:
			return waits.MergeLookNone, true
		}
	}
	return fix.settle(waits.MergeLookDue), true
}

// mergeLookOf is the look's verdict v (ok: one that reads) as the merge
// line takes it, beside the loop fix. A verdict of another head, or one
// decided before magnum's review of the head was posted, has not decided on
// what the line shows: unknown, as none is. Off is a PR the look does not
// cover: no loop comes by itself. Fixing is a loop that runs or starts:
// due. Waits is due while it holds work for the fixer (the settle, quiet
// hours, a start's backoff). One that says the author's stop in the hold's
// own words (fixwork.StopHold.Words) marks fix as stopped, which
// mergeFix.settle reads, and so does one that names no end of its wait
// (Until) over a loop the author stopped, on a daemon that is not held and
// a PR with no reply for magnum's judge: every wait a loop comes after
// names its end, and only the stop and a pause with no end do not. Waits
// with no work is a wait with nothing to fix yet. Needs you is the
// author's, but for the loop's own end (rule 2's words for a fix job's
// attention, with no need of its own, over a loop that is held, at its cap
// or failed): the loop's state says that, and no loop comes by itself. Nor
// does one while the day's loops are used up and that is the look's only
// need (mergeLoopsUsed): a loop would be due, and the cap holds its start
// as a pause does (fix.hold, which mergeFix.settle reads).
func mergeLookOf(v OpenVerdict, ok bool, pr store.PR, fix *mergeFix) waits.MergeLook {
	reviewed := pr.ReviewedAt != nil && deref(pr.ReviewedSHA) == pr.HeadSHA
	switch {
	case !ok, v.Head != pr.HeadSHA, reviewed && v.At.Before(*pr.ReviewedAt):
		return waits.MergeLookUnknown
	case v.Verdict == OpenOff:
		return waits.MergeLookNone
	case v.Verdict == OpenIdle:
		return waits.MergeLookIdle
	case v.Verdict == OpenFixing:
		return waits.MergeLookDue
	case v.Verdict == OpenWaits && v.Open > 0:
		fix.stop = fix.stop || strings.HasPrefix(v.Why, (&fixwork.StopHold{Head: v.Head}).Words()) ||
			fix.fix.State == waits.MergeFixStopped && v.Until.IsZero() && fix.hold == "" && len(pr.PendingReplies()) == 0
		return waits.MergeLookDue
	case v.Verdict == OpenWaits:
		return waits.MergeLookWaits
	case v.Verdict == OpenNeedsYou:
		switch fix.fix.State {
		case waits.MergeFixHeld, waits.MergeFixCapped, waits.MergeFixFailed:
			if len(v.Needs) == 0 && v.Why == fixwork.AttentionWhy(attention.KindFix) {
				return waits.MergeLookNone
			}
		case waits.MergeFixNone, waits.MergeFixStopped:
			if mergeLoopsUsed(v.Needs) {
				fix.hold = cmp.Or(fix.hold, waits.MergeFixDailyCap)
				return waits.MergeLookDue
			}
		}
		return waits.MergeLookNeedsYou
	}
	return waits.MergeLookUnknown
}

// mergeLoopsUsed reports whether needs, a look's, are the day's cap of
// loops alone (fixwork.ReasonLoopsUsed, ReasonLoopsUsedCI): the look would
// start a loop on the PR and has none left today. A person's item beside
// it is another need, and the author's.
func mergeLoopsUsed(needs []OpenNeed) bool {
	for _, n := range needs {
		if n.Reason != fixwork.ReasonLoopsUsed && n.Reason != fixwork.ReasonLoopsUsedCI {
			return false
		}
	}
	return len(needs) > 0
}

// mergeRound is the review round of pr's head, by its state: one under
// way (reviewing, verifying, paused), one that waits to start (queued, a
// re-review pending, which a reply its judge has not re-decided is too,
// or claimed), or none.
func mergeRound(pr store.PR) waits.MergeRound {
	switch pr.State {
	case store.PRReviewing, store.PRVerifying, store.PRPaused:
		return waits.MergeRoundRuns
	case store.PRQueued, store.PRRereviewPending, store.PRClaiming:
		return waits.MergeRoundDue
	}
	return waits.MergeRoundNone
}

// mergeFix is a PR's fix loop as the merge line reads it: the loop, the
// calls it left the author on problems (a call on an optional item is left
// to the optional count), how many of those calls are open P0 to P2 of
// magnum's (problems: the line counts them as the decision, not as
// problems to fix), and whether the registries read; for a PR the factory
// fixes (factory), its loop there (nil: it has no work of the PR) and
// whether the factory still looks. stop says that the author's stop of the
// loop holds automatic fixes off the head (the look's ledger, or its
// verdict in the hold's words), and hold why the daemon that fixes the PR
// starts no loop now (waits.MergeFixPaused: its pause; waits.MergeFixOff:
// the factory's fixes are off; waits.MergeFixDailyCap: the day's loops are
// used up; "": it does).
type mergeFix struct {
	fix      waits.MergeFix
	calls    []waits.MergeCall
	problems int
	read     bool
	factory  bool
	looks    bool
	loop     *factoryread.FixLoop
	stop     bool
	hold     waits.MergeFixState
}

// held is f with a fix in line under what holds its start (hold) said as
// that hold: the daemon starts none of it now, so no fixer waits in line.
func (f mergeFix) held() mergeFix {
	if f.fix.State == waits.MergeFixQueued && f.hold != "" {
		f.fix.State = f.hold
	}
	return f
}

// settle is look, what the automatic fix says of the head, against what
// keeps a loop from starting, read into f's state. A loop that is due on a
// PR whose loop can start (none, or one the author stopped; one already
// held is the same) is none where the author's stop holds the head (the
// loop then reads as stopped) or the daemon starts no loop now (as paused,
// off, or at the day's cap): no loop comes by itself, and nobody is in
// line. It is not known where the factory no longer looks. Else it is due,
// and a stop the loop's record still names is over. Every other look stays.
func (f *mergeFix) settle(look waits.MergeLook) waits.MergeLook {
	state := &f.fix.State
	startable := *state == waits.MergeFixNone || *state == waits.MergeFixStopped || f.hold != "" && *state == f.hold
	switch {
	case look != waits.MergeLookDue || !startable:
		return look
	case f.stop:
		*state = waits.MergeFixStopped
		return waits.MergeLookNone
	case f.hold != "":
		*state = f.hold
		return waits.MergeLookNone
	case f.factory && !f.looks:
		return waits.MergeLookUnknown
	}
	*state = waits.MergeFixNone
	return waits.MergeLookDue
}

// mergeFixOf is pr's fix loop by who fixes the PR: the factory's (loops)
// for a PR whose owner row names the factory, magnum's rows for every
// other; review is magnum's review of the head (nil: none that reads). An
// owner row the registry cannot read is not read, and neither is the loop
// of a PR the factory fixes when the caller read no factory (nil loops) or
// its read failed. What holds the owner's starts goes with it (hold):
// magnum's pause (store.KVDaemonPaused) for its own loop; for the factory's,
// its fixes switched off in cfg ([factory] fix), then its pause.
func mergeFixOf(ctx context.Context, st *store.Store, cfg *config.Config, loops MergeLoops, full string, pr store.PR,
	review *store.ReviewSummary) mergeFix {
	raw, found, err := st.GetKV(ctx, fixwork.KVPRFixOwner(pr.ID))
	if err != nil {
		return mergeFix{}
	}
	ref := full + "#" + strconv.Itoa(pr.Number)
	if !fixwork.FactoryFixes(raw, found) {
		out := magnumMergeFix(ctx, st, pr, ref, review)
		switch v, ok, err := st.GetKV(ctx, store.KVDaemonPaused); {
		case err != nil:
			out.read = false
		case ok && v == "1":
			out.hold = waits.MergeFixPaused
		}
		return out.held()
	}
	if loops == nil {
		return mergeFix{factory: true} // nobody read the factory: its loop of the PR is not known
	}
	fac, err := loops()
	if err != nil {
		return mergeFix{factory: true}
	}
	out := mergeFix{read: true, factory: true, looks: fac.Looks}
	if fl, ok := fac.Loops.Of(full, pr.Number); ok { // else the factory has no work of the PR yet
		out = factoryMergeFix(fl, pr, ref, fac.Looks, review)
	}
	switch {
	case cfg != nil && !cfg.Factory.Fixes():
		out.hold = waits.MergeFixOff
	case fac.Paused:
		out.hold = waits.MergeFixPaused
	}
	return out.held()
}

// factoryMergeFix is the factory's loop fl of pr as the merge line reads
// it. A loop that waits to start, or in line, waits in line (mergeFixOf
// says a pause of the factory, or its fixes off, in its place:
// mergeFix.held); one that holds an agent or a push is the fixer at work;
// one that waits for magnum's re-review pushed, until that review (review,
// of the head it pushed) is posted: the posted review wins over the record,
// and the fixer is in line for the next cycle while the review left work
// and cycles are left, else nobody is; one held for you stopped at its cap,
// on an error, or for your decision; an idle one is off when you switched
// its fixes off, stopped when you stopped it. A record that does not read
// whole is unread, and one
// that shows the fixer at work, in line or under review while the factory
// no longer looks (looks) is stale: magnum cannot tell who works on the PR.
// The calls are the loop's own while it is not idle (fixwork.LoopCalls:
// the last cycle's and those it carries, each once), else those the look's
// raise names (fixwork.Ledger.LookCalls), each with the question the
// fixer's details give it; a call on a P3 is left out of them, the optional
// count holds it, and a loop held for such calls alone says so
// (waits.MergeFix.Optional).
func factoryMergeFix(fl factoryread.FixLoop, pr store.PR, ref string, looks bool, review *store.ReviewSummary) mergeFix {
	out := mergeFix{fix: waits.MergeFix{Cycle: fl.Cycle, Cap: fl.Cap, Head: fl.Head}, read: true, factory: true, looks: looks, loop: &fl}
	switch {
	case fl.Unread != "":
		out.fix.State = waits.MergeFixUnread
		return out
	case fl.Starting(), fl.Phase == registry.PRWorkQueued:
		out.fix.State = waits.MergeFixQueued
	case fl.Busy():
		out.fix.State = waits.MergeFixWorks
	case fl.Phase == registry.PRWorkReviewing && review != nil && (fl.Head == "" || fl.Head == pr.HeadSHA):
		if (review.WorkFindings() > 0 || review.OpenProblems() > 0 || review.Verdict == store.VerdictBlocking) && (fl.Cap <= 0 || fl.Cycle < fl.Cap) {
			out.fix.State = waits.MergeFixQueued
		}
	case fl.Phase == registry.PRWorkReviewing:
		out.fix.State = waits.MergeFixPushed
	case fl.Phase == registry.PRWorkHeld:
		out.fix.State = waits.MergeFixHeld
		switch fl.Ended {
		case "capped":
			out.fix.State = waits.MergeFixCapped
		case "failed":
			out.fix.State = waits.MergeFixFailed
		}
	case fl.Off != nil:
		out.fix.State = waits.MergeFixOff
	case fl.Ended == "stopped":
		out.fix.State = waits.MergeFixStopped
	}
	if !looks {
		switch out.fix.State {
		case waits.MergeFixWorks, waits.MergeFixQueued, waits.MergeFixPushed:
			out.fix.State = waits.MergeFixStale
		}
	}
	questions := map[string]string{}
	for _, c := range fl.Carried {
		for id, d := range c.Details {
			questions[id] = d.Question
		}
	}
	for _, c := range fl.Look.LookCalls {
		if c.Detail != nil {
			questions[strconv.FormatInt(c.Thread, 10)] = c.Detail.Question
		}
	}
	if fl.Phase == registry.PRWorkIdle || fl.Phase == "" {
		for _, c := range fl.Look.LookCalls {
			if mergeOptionalEntry(c.Entry) {
				continue
			}
			out.calls = append(out.calls, waits.MergeCall{URL: c.URL, Question: questions[strconv.FormatInt(c.Thread, 10)]})
			out.problems++
		}
		return out
	}
	calls, left := fixwork.LoopCalls(fl.Carried, fl.NeedsYou, fixwork.FixState{Answered: fl.Answered}.AnsweredSet(), fl.Report, pr.URL, ref)
	optional := out.addCalls(calls, questions)
	for _, entry := range left {
		if mergeOptionalEntry(entry) {
			optional++
			continue
		}
		out.calls = append(out.calls, waits.MergeCall{})
	}
	out.fix.Optional = out.fix.State == waits.MergeFixHeld && len(out.calls) == 0 && optional > 0
	return out
}

// mergeOptionalEntry reports whether entry, a fixer's "## Needs you" entry,
// is a call on an optional item: one that reads with the priority P3.
func mergeOptionalEntry(entry string) bool {
	n, ok := fixwork.ReadNeedsYouEntry(entry)
	return ok && n.Priority == "P3"
}

// addCalls adds calls, a loop's calls in fixwork's words, to f with their
// questions by thread, and counts those that are an open P0 to P2 of
// magnum's: a decision in one of magnum's threads. A decision on a P3 of
// magnum's is no call of the line: the optional count holds that item, and
// optional is how many of them calls held.
func (f *mergeFix) addCalls(calls []attention.FixCall, questions map[string]string) (optional int) {
	for _, c := range calls {
		if strings.HasPrefix(c.Action, "decide magnum's P3 ") {
			optional++
			continue
		}
		f.calls = append(f.calls, waits.MergeCall{URL: c.URL, Question: questions[c.Thread]})
		if strings.HasPrefix(c.Action, "decide magnum's ") {
			f.problems++
		}
	}
	return optional
}

// magnumMergeFix is magnum's own fix loop of pr (a PR the factory does not
// fix) as the merge line reads it: its loop row while it runs (KVPRFix: the
// fixer at work, its push under re-review, a next cycle a drain held for
// the restart, with the calls it carries; a row that does not parse is
// unread), a fix held in line (KVPRFixHeld; a drain's waits for the
// restart), the attention its end left (the PR parked with the kind fix,
// by the words the engine stored with it, magnumFixEnd: its cap, an error,
// or the author's calls, with those its message names), your stop of its
// loop at this head (the look's ledger, kvPRFixSeen) and your opt-out
// (KVPRFixOff). review is magnum's review of the head (nil: none).
func magnumMergeFix(ctx context.Context, st *store.Store, pr store.PR, ref string, review *store.ReviewSummary) mergeFix {
	out := mergeFix{read: true}
	get := func(key string) (string, bool) {
		v, ok, err := st.GetKV(ctx, key)
		if err != nil {
			out.read = false
		}
		return v, ok && err == nil
	}
	if raw, ok := get(KVPRFix(pr.ID)); ok {
		s, ok := ParseFixState(raw)
		if !ok {
			out.fix.State = waits.MergeFixUnread
			return out
		}
		out.fix = waits.MergeFix{State: waits.MergeFixWorks, Cycle: s.Cycle, Cap: s.Cap, Head: s.Head}
		switch {
		case s.Phase == FixPhaseReviewing && s.Held:
			out.fix.State = waits.MergeFixRestart
		case s.Phase == FixPhaseReviewing:
			out.fix.State = waits.MergeFixPushed
		case s.Starting:
			out.fix.State = waits.MergeFixQueued
		}
		out.addCalls(fixwork.FixCalls(s, pr.URL, ref), nil)
		return out
	}
	if raw, ok := get(KVPRFixHeld(pr.ID)); ok {
		out.fix = waits.MergeFix{State: waits.MergeFixQueued, Cycle: 1}
		if heldWhyOf(raw) == heldRestart {
			out.fix.State = waits.MergeFixRestart
		}
		return out
	}
	if kind, _ := get(KVPRAttention(pr.ID)); pr.State == store.PRNeedsAttention && kind == attention.KindFix {
		msg := deref(pr.LastError)
		state, cycles := magnumFixEnd(msg)
		out.fix = waits.MergeFix{State: state, Cycle: cycles, Cap: cycles}
		if calls, ok := attention.FixDecisionCalls(msg); ok {
			out.addCalls(calls, nil)
		}
		return out
	}
	if raw, ok := get(kvPRFixSeen(pr.ID)); ok {
		var l openLedger
		reviewed := time.Time{}
		if review != nil {
			reviewed = review.At
		}
		if json.Unmarshal([]byte(raw), &l) == nil && l.Stopped.Holds(pr.HeadSHA, reviewed) {
			out.fix.State, out.stop = waits.MergeFixStopped, true
		}
	}
	if _, ok := get(KVPRFixOff(pr.ID)); ok {
		out.fix.State = waits.MergeFixOff
	}
	return out
}

// magnumFixCapRe is the cap's message of magnum's own loop (capMessage):
// "5 fix cycles (14 on this PR), 3 findings left: …", with the cycles the
// loop ran.
var magnumFixCapRe = regexp.MustCompile(`^(\d+) fix cycles?(?: \(\d+ on this PR\))?, `)

// magnumFixEnd is how magnum's own loop ended, from msg, the message the
// engine stored with the fix job's attention (the PR's last_error, with its
// "fix: " or without): at its cap, with the cycles it ran (capMessage's
// words), for the author (the calls its fixer left, a held merge's y/N, the
// look's raise: waits.MergeFixHeld), or, for every other message (a failed
// run, a re-review that did not post, a cycle that did not start), on an
// error.
func magnumFixEnd(msg string) (state waits.MergeFixState, cycles int) {
	line := strings.TrimPrefix(textx.FirstLine(msg), attention.KindFix+": ")
	if m := magnumFixCapRe.FindStringSubmatch(line); m != nil {
		n, _ := strconv.Atoi(m[1])
		return waits.MergeFixCapped, n
	}
	if attention.FixAsks(msg) || attention.MergeReady(msg) || attention.MergeDropped(msg) || attention.LookRaise(msg) {
		return waits.MergeFixHeld, 0
	}
	return waits.MergeFixFailed, 0
}

// mergeLineCI is the checks at pr's head as the merge line says them. The
// required ones come first, read as the merge judge's CI is (mergeCI:
// fixwork.HeadCI over the registry's lists, with the checks read outside
// the rollup): failed, running, or missing (a required check with no run
// at the head). Where they say nothing, also because no check is required,
// the head's rollup decides, without the checks ignore_checks names: red is
// failed and pending runs, whether the check is required or not, so a
// "passed" is a green rollup alone; none when the head has no check; and
// unknown before the poll saw the rollup, or for one magnum cannot read.
func mergeLineCI(ctx context.Context, st *store.Store, cfg *config.Config, full string, pr store.PR) (waits.MergeCI, error) {
	var configured, ignore []string
	dispatch := false
	if cfg != nil {
		configured, ignore, dispatch = cfg.RequiredChecks(full), cfg.IgnoreChecks(full), cfg.CIDispatch(full) != ""
	}
	outside, err := st.HeadChecksOf(ctx, pr.ID)
	if err != nil {
		return waits.MergeCIUnknown, err
	}
	pr.CI = store.WithHeadChecks(pr.CI, pr.HeadSHA, outside)
	required, err := st.RequiredChecks(ctx, full, configured)
	if err != nil {
		return waits.MergeCIUnknown, err
	}
	g, _, err := st.GitHubRequiredChecks(ctx, full)
	if err != nil {
		return waits.MergeCIUnknown, err
	}
	switch ci := fixwork.HeadCI(pr, required, g, ignore, dispatch); {
	case ci.Failed != "" || len(ci.FailedRuns) > 0:
		return waits.MergeCIFailed, nil
	case ci.Pending || ci.Running:
		return waits.MergeCIRuns, nil
	case len(ci.Missing) > 0:
		return waits.MergeCIMissing, nil
	}
	rollup := pr.IgnoringChecks(ignore).CIState
	if rollup == nil {
		return waits.MergeCIUnknown, nil
	}
	switch strings.ToUpper(*rollup) {
	case "":
		return waits.MergeCINone, nil
	case "SUCCESS":
		return waits.MergeCIPassed, nil
	case "FAILURE", "ERROR":
		return waits.MergeCIFailed, nil
	case "PENDING", "EXPECTED":
		return waits.MergeCIRuns, nil
	}
	return waits.MergeCIUnknown, nil
}

// mergeLineStaging is the staging deploy pr owes before its merge, from the
// registry alone: the PR's staging record (KVPRStaging, as StagingShown
// shows it at now under the daemon's last tick) and its head's file list
// (store.PRFilesOf). Magnum's own deploy that waits to try again, then one
// on its way, then a migration no env holds (StagingFirst), then stagings
// magnum cannot read yet (StagingUnread); none for a repository without
// staging envs and for a PR that can never deploy to one. A list that says
// nothing of the head's migrations is unlisted, never none: one that did
// not read, none yet, another head's, and one cut at its limit
// (store.PRFiles.Truncated) that names no migration to deploy first.
func mergeLineStaging(ctx context.Context, st *store.Store, cfg *config.Config, full string, pr store.PR, now time.Time) waits.MergeStaging {
	envs := StagingEnvs(cfg, full)
	if len(envs) == 0 || StagingNeverDeploys(pr) {
		return waits.MergeStagingNone
	}
	var rec StagingRecord
	raw, ok, err := st.GetKV(ctx, KVPRStaging(pr.ID))
	if ok = ok && err == nil; ok {
		rec, ok = ParseStagingRecord(raw)
	}
	var lastTick time.Time
	if v, found, err := st.GetKV(ctx, store.KVDaemonLastTick); err == nil && found {
		lastTick, _ = store.ParseTime(v)
	}
	shown := StagingShown(rec, ok, envs, pr.HeadSHA, lastTick, now)
	if e, waiting := StagingAutoWaiting(shown); waiting && e.Auto == StagingAutoRetry {
		return waits.MergeStagingRetrying
	}
	if StagingAutoDeploying(shown) {
		return waits.MergeStagingDeploying
	}
	files, listed, err := st.PRFilesOf(ctx, pr.ID)
	switch {
	case err != nil || !listed || files.HeadSHA != pr.HeadSHA:
		return waits.MergeStagingUnlisted
	case len(StagingFirst(files, listed, pr.HeadSHA, shown)) > 0:
		return waits.MergeStagingFirst
	case StagingUnread(files, listed, pr.HeadSHA, shown) != "":
		return waits.MergeStagingUnread
	case files.Truncated:
		return waits.MergeStagingUnlisted
	}
	return waits.MergeStagingNone
}

// mergeTick is the last read of the factory's fix loops a tick made for
// its merge lines: one entry, since a daemon runs one engine, and a tick
// hands every writeStatus the same now. It lives here, apart from the
// engine's fields, with the rest of the merge line.
var mergeTick struct {
	sync.Mutex
	e   *Engine
	at  time.Time
	fac MergeFactory
	err error
}

// mergeLoops is the factory as the tick at now read it: one read of its
// registry per tick (factoryread.ReadEveryFixLoop; the folders of the loops
// asked for alone), of its last look (factoryLooks) and of its pause
// (FactoryPaused), made when the tick's first own PR that the factory fixes
// asks, and none in a tick without one.
func (e *Engine) mergeLoops(ctx context.Context, now time.Time) MergeLoops {
	return func() (MergeFactory, error) {
		mergeTick.Lock()
		defer mergeTick.Unlock()
		if mergeTick.e != e || !mergeTick.at.Equal(now) {
			loops, err := factoryread.ReadEveryFixLoop(ctx, e.d.Layout)
			mergeTick.e, mergeTick.at, mergeTick.err = e, now, err
			mergeTick.fac = MergeFactory{Loops: loops, Looks: e.factoryLooks(now), Paused: FactoryPaused(e.d.Layout, now)}
		}
		return mergeTick.fac, mergeTick.err
	}
}

// factoryLooks reports whether the factory daemon still looks at the PRs
// it fixes at now: its last look (look.json in the factory's folder, which
// its look writes when it ran) is within fixwork.OpenStalePolls of its
// polls ([factory] poll, 45 seconds when unset, as the factory reads it).
// No look, or a record that does not read, is none.
func (e *Engine) factoryLooks(now time.Time) bool {
	b, err := os.ReadFile(e.d.Layout.FactoryLook())
	if err != nil {
		return false
	}
	var rec struct {
		At time.Time `json:"at"`
	}
	if json.Unmarshal(b, &rec) != nil || rec.At.IsZero() {
		return false
	}
	poll := 45 * time.Second
	if e.cfg != nil && e.cfg.Factory.Poll.Duration > 0 {
		poll = e.cfg.Factory.Poll.Duration
	}
	return now.Sub(rec.At) <= fixwork.OpenStalePolls*poll
}

// statusMergeLine is the merge line of a PR's status comment at one look: the
// line in GitHub's form ("" when the comment carries none), its sum, the
// sum the comment last carried (kvPRMergeLine), and whether a read of its
// facts failed (unread): the line alone then asks for no edit.
type statusMergeLine struct {
	line, sum, shown string
	unread           bool
}

// statusMergeLine is the merge line pr's status comment carries at now (v:
// what the comment says): GitHub's form of waits.MergeLineOf over
// MergeLineFacts, on the operator's own PR that GitHub has open; none on
// another's PR, nor on the comment's last edit, which drops the line. A
// read that failed (a registry that erred in this tick) leaves the line the
// comment carries: it edits nothing by itself, so one bad read never flips
// the line and back, and only an edit the comment's other parts ask for
// writes that the facts are not current.
func (e *Engine) statusMergeLine(ctx context.Context, repo store.Repo, pr store.PR, v statusView, now time.Time) statusMergeLine {
	var m statusMergeLine
	m.shown, _ = e.getKV(ctx, kvPRMergeLine(pr.ID))
	if v.ends || pr.GHState != store.GHOpen || !e.ownPR(pr) {
		return m
	}
	f := MergeLineFacts(ctx, e.st, e.cfg, e.mergeLoops(ctx, now), repo.FullName(), pr, now)
	m.line, m.unread = waits.MergeLineOf(f).Public, !f.Fresh
	m.sum = statusSum(m.line)
	return m
}

// changed reports whether the comment must be edited for its merge line:
// the line's sum is not the one the comment last carried, and its facts
// read.
func (m statusMergeLine) changed() bool { return m.sum != m.shown && !m.unread }

// lead is text, a whole status comment (statusText), with the merge line
// right after its marker line and a blank line under it; text itself when
// the comment carries none.
func (m statusMergeLine) lead(text string) string {
	rest, ok := strings.CutPrefix(text, statusMarker+"\n")
	if m.line == "" || !ok {
		return text
	}
	return statusMarker + "\n" + m.line + "\n\n" + rest
}

// saveMergeShown records m's sum as the merge line's the PR's comment now
// carries, when it is not the one recorded, and rest, the text the comment
// carries under the line (kvPRMergeRest), while it carries one.
func (e *Engine) saveMergeShown(ctx context.Context, prID int64, m statusMergeLine, rest string) {
	switch m.sum {
	case m.shown:
	case "":
		e.delKV(ctx, kvPRMergeLine(prID))
	default:
		e.setKV(ctx, kvPRMergeLine(prID), m.sum)
	}
	switch kept, _ := e.getKV(ctx, kvPRMergeRest(prID)); {
	case m.sum == "" && kept != "":
		e.delKV(ctx, kvPRMergeRest(prID))
	case m.sum != "" && kept != rest:
		e.setKV(ctx, kvPRMergeRest(prID), rest)
	}
}

// followMergeLine edits the merge line of pr's status comment when magnum's
// own lines have nothing to say of the PR now (statusFor: a head it does
// not review, a claimed round that has not started), so the line follows
// the head and never stays "yes" for an older one: the comment that stands
// (rec) gets the line of this tick over the text it last carried under it
// (kvPRMergeRest), under the comment's spacing (statusEvery), and the
// caller counts the write (statusWritesPerTick). It reports whether it
// called GitHub. Nothing is written for a comment that carries no line (a
// colleague's PR, one from before the line), for a PR GitHub no longer has
// open (its last edit drops the line), for an unchanged line, or over
// facts that did not read; nor while a dry run is asked for the PR
// (hasDryRun: it says nothing on GitHub, its round's "Magnum reviews"
// included). A comment someone deleted is left to the next change of
// magnum's lines, as an edit of its factory part alone leaves it
// (statusRecord.Repost).
func (e *Engine) followMergeLine(ctx context.Context, repo store.Repo, pr store.PR, rec statusRecord, now time.Time) bool {
	if rec.ID == 0 || pr.GHState != store.GHOpen || (pr.Forced && e.hasDryRun(ctx, pr.ID)) {
		return false
	}
	m := e.statusMergeLine(ctx, repo, pr, statusView{}, now)
	rest, ok := e.getKV(ctx, kvPRMergeRest(pr.ID))
	if m.line == "" || m.shown == "" || !ok || !m.changed() || (!rec.At.IsZero() && now.Sub(rec.At) < statusEvery) {
		return false
	}
	rec.At = now
	ident := cmp.Or(rec.Identity, pr.Identity)
	err := e.statusCall(ident, func(gh GitHub) error {
		_, err := gh.EditIssueComment(ctx, repo.Owner, repo.Name, rec.ID, m.lead(rest))
		return err
	})
	switch {
	case errors.Is(err, github.ErrNotFound):
		rec.Gone++
		rec.ID, rec.Stage, rec.Failed, rec.Repost = 0, "", false, true
		if rec.Gone > 1 {
			rec.Repost, rec.Sum, rec.Off = false, "", pr.HeadSHA
		}
		e.delKV(ctx, kvPRMergeLine(pr.ID))
		e.delKV(ctx, kvPRMergeRest(pr.ID))
		e.log.Info("status comment deleted: its merge line goes with it", "pr", pr.ID)
	case err != nil:
		if isStop(ctx, err) {
			return true // the stop is no failure; the next start writes it
		}
		rec.Failed = true
		e.log.Warn("status comment: the merge line's edit failed; a later tick tries again", "pr", pr.ID, "err", err)
	default:
		rec.Failed = false
		e.saveMergeShown(ctx, pr.ID, m, rest)
		e.event(ctx, "info", prSubject(repo, pr.Number), "pr.status_comment", "status comment updated: its merge line follows the head",
			map[string]any{"comment_id": rec.ID, "head_sha": pr.HeadSHA, "identity": ident, "posted": false})
	}
	e.saveStatus(ctx, pr.ID, rec)
	return true
}

package engine

// The merge line: one line that answers "can I merge?" of the operator's
// own PR (waits.MergeLineOf): who works on the PR now, what blocks the
// merge and how many optional items are left. MergeLineFacts gathers what
// it says from magnum's registry, the merge facts the poll recorded
// (ReadMergeFacts) and one read of the factory's fix loops
// (factoryread.ReadFixLoops, ReadEveryFixLoop), never from GitHub, so the
// tick asks it of every own PR and the board of every own row. The status
// comment carries GitHub's form right after its marker line (writeStatus),
// and is kept (kvPRMergeLine) beside the sums of the body and the factory
// part: an equal line edits nothing, a new one edits the comment under
// the same spacing (statusEvery, statusWritesPerTick), and the comment's
// last edit drops the line, which answers nothing on a PR that is over.
// Where magnum's own lines have nothing new to say of the PR (a head it
// does not review), the line still follows the head (followMergeLine): it
// never stays "yes" for an older one. The board's tag and card and `magnum
// status <pr>` show the same line from the same facts.
//
// "Yes" has one source (mergeSays.proof): the look's count of what is open
// on the PR (fixwork.OpenCount), in a verdict of the head whose read of
// GitHub is not older than the PR's last activity, once that has settled. Neither the verdict's word nor the loop's
// state can stand in for it, and without it the answer is the author's.
//
// A fixer is in the line only while one works, waits in line or is due by
// itself. What keeps a loop from starting is read as a fact (mergeFix.start):
// the author's stop of the loop (the look's ledger), a pause of the daemon
// that fixes the PR, the factory's fixes switched off, the day's loops used
// up, a start refused until the author moves (OpenVerdict.NoFixer) and a
// factory that no longer looks. Then nobody works on the PR, and the line
// says why while something is left to fix.
//
// The reads and the decision are apart: readMergeSays asks the registry what
// the automatic fix says, and mergeSays.decide, which reads nothing, makes
// the facts of it.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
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

// kvPRMergeLine holds the merge line the PR's status comment last carried;
// absent: none.
func kvPRMergeLine(prID int64) string { return fmt.Sprintf("pr.%d.merge_line", prID) }

// kvPRMergeRest holds the text the PR's status comment last carried under
// its merge line (statusText of magnum's lines and the factory part): what
// an edit of the line alone writes back when magnum's lines have nothing
// new to say (followMergeLine). Absent with kvPRMergeLine.
func kvPRMergeRest(prID int64) string { return fmt.Sprintf("pr.%d.merge_rest", prID) }

// MergeFactory is one read of the factory for the merge lines: its fix
// loops (factoryread.ReadFixLoops, ReadEveryFixLoop) and whether its daemon
// still looks at the PRs it fixes (Looks: its last look, look.json, within
// fixwork.OpenStalePolls of its polls). Records of a factory that no longer
// looks say what was, not what is: a loop they show at work, in line or
// under review is not known then, and it starts no loop. Paused is whether a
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
// head without one is ReviewUnread; one that `magnum approve` or `magnum
// request-changes` posted has none of its own, and the last run's of the
// same head goes on: mergeReview): the open P0 to P2, new and still open,
// without the calls that are among them, the optional items the status
// comment's posted line counts, and whether its verdict is blocking. The
// fix loop is the factory's of a PR it fixes (its owner row,
// fixwork.FactoryFixes), else magnum's own rows, and what its look counted
// open, with whether that proves the count, comes from the look's verdict
// (readMergeSays, mergeSays.decide), which also reads what keeps a loop from
// starting into the loop's state. The calls are those on
// problems: a call on an optional item is among the optional items, never
// both. The checks are the head's as the merge judge reads the required
// ones, then its rollup (mergeLineCI); the review gate is unread while the
// registry holds none; the verdict is the judge's (waits.JudgeMerge over
// ReadMergeFacts; MergeUnread while what a block rests on is not read yet:
// mergeReadsDue), and the staging deploy what the registry's staging
// record and the head's file list say comes before the merge
// (mergeLineStaging). Fresh is false when a read failed, the factory's
// registry included; a record that does not parse is a fact of its own
// (waits.MergeFixUnread), or none, never that.
func MergeLineFacts(ctx context.Context, st *store.Store, cfg *config.Config, loops MergeLoops, full string, pr store.PR,
	now time.Time) waits.MergeLineFacts {
	f := waits.MergeLineFacts{Head: pr.HeadSHA, GateUnread: pr.ReviewGate == nil, Fresh: true}
	problems := 0
	var review *store.ReviewSummary
	if pr.HeadSHA != "" && deref(pr.ReviewedSHA) == pr.HeadSHA {
		last, blocking, err := mergeReview(ctx, st, pr)
		switch {
		case err != nil:
			f.Fresh = false
		case last != nil:
			f.Reviewed, f.Blocking, review = true, blocking, last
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
	says, read := readMergeSays(ctx, st, cfg, full, pr, fix)
	says.decide(&f, pr, &fix, review, now)
	f.Fix, f.Calls, f.Fresh = fix.fix, fix.calls, f.Fresh && fix.read && read
	f.Problems = max(problems-fix.problems, 0)
	f.Open.Magnum = max(f.Open.Magnum-fix.problems, 0) // the calls name them
	f.Open.Others = max(f.Open.Others-len(fix.calls)+fix.problems, 0)
	m, err := ReadMergeFacts(ctx, st, cfg, full, pr)
	if err != nil {
		f.Fresh = false
	}
	f.Decision, f.Verdict, f.MergeUnread = m.Decision, waits.JudgeMerge(m, now), mergeReadsDue(cfg, full, pr, m)
	if f.CI, err = mergeLineCI(ctx, st, cfg, full, pr); err != nil {
		f.Fresh = false
	}
	f.Staging = mergeLineStaging(ctx, st, cfg, full, pr, now)
	return f
}

// mergeReadsDue reports whether the poll still brings by itself, for the
// first time, what the merge of pr past a block of GitHub's rests on (m, the
// facts of its merge): the rules of its base branch (keepRepoRules), then,
// of an approved PR blocked at its head, whether the operator can merge past
// the block (keepMergePasts; the judge names an unpassed check before it).
// Nothing is due of a repository no watch covers, of a base whose rules
// magnum does not read, with no gh identity to ask as, or once a read was
// tried: a failed one may fail for good.
func mergeReadsDue(cfg *config.Config, full string, pr store.PR, m waits.MergeFacts) bool {
	switch {
	case cfg == nil || cfg.WatchFor(full) == nil || deref(pr.BaseRef) == "" || m.OtherBase != "" || m.MergeState != "BLOCKED" ||
		m.MergeStateHead != m.Head:
		return false
	case m.RulesReadAt.IsZero():
		return m.RulesFailedAt.IsZero()
	}
	return m.Decision == "APPROVED" && !m.NoOperator && (m.MergePast == nil || m.MergePast.Head != m.Head)
}

// mergeReview is magnum's review of pr's head as the merge line counts it
// (store.LastReviewSummaries), and whether its verdict is blocking; nil for
// one whose result does not read. A review `magnum approve` or `magnum
// request-changes` posted (KVPRManualVerdict) has no run, so the findings
// are the last run's while it reviewed the same head, and the verdict is
// yours: the request blocks, the approval does not.
func mergeReview(ctx context.Context, st *store.Store, pr store.PR) (review *store.ReviewSummary, blocking bool, err error) {
	sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
	last, ok := sums[pr.ID]
	posted := deref(pr.LastReviewID)
	switch {
	case err != nil || !ok || last.ReviewID == 0 || posted == 0:
		return nil, false, err
	case last.ReviewID == posted:
		return &last, last.Verdict == store.VerdictBlocking, nil
	case last.SHA != pr.HeadSHA:
		return nil, false, nil
	}
	manual, _, err := st.GetKV(ctx, KVPRManualVerdict(pr.ID))
	if err != nil || manual != strconv.FormatInt(posted, 10) {
		return nil, false, err
	}
	return &last, deref(pr.LastReviewEvent) == "CHANGES_REQUESTED", nil
}

// mergeSays is what the registries say of a PR's automatic fix, as
// readMergeSays read it: the autofix of its watch (config.AutofixNever for a
// repository no watch covers, "" with no configuration read), the look's
// verdict under "open" (looked: one that reads), the kind of the attention
// the PR is parked with (attention, "" when none is recorded), and how long
// after an activity a reviewer can still be at work (settle: [pipeline]
// settle_quiet).
type mergeSays struct {
	autofix   string
	verdict   OpenVerdict
	looked    bool
	attention string
	settle    time.Duration
}

// readMergeSays reads mergeSays of pr in repository full: the verdict is
// magnum's (KVPROpen) or, for a PR the factory fixes, the factory's
// (FixLoop.Verdict). read is false when magnum's registry failed.
func readMergeSays(ctx context.Context, st *store.Store, cfg *config.Config, full string, pr store.PR, fix mergeFix) (s mergeSays, read bool) {
	if cfg != nil {
		s.autofix, s.settle = config.AutofixNever, cfg.Pipeline.SettleQuiet.Duration
		if w := cfg.WatchFor(full); w != nil {
			s.autofix = cfg.AutofixFor(w)
		}
	}
	var err, failed error
	if pr.State == store.PRNeedsAttention {
		s.attention, _, failed = st.GetKV(ctx, KVPRAttention(pr.ID))
	}
	switch {
	case s.autofix != config.AutofixOpen:
	case fix.factory:
		if fix.loop != nil && fix.loop.Verdict != nil {
			s.verdict, s.looked = *fix.loop.Verdict, true
		}
	default:
		var raw string
		var found bool
		if raw, found, err = st.GetKV(ctx, KVPROpen(pr.ID)); err == nil && found {
			s.verdict, s.looked = ParseOpenVerdict(raw)
		}
	}
	return s, err == nil && failed == nil
}

// decide writes into f what comes to pr by itself and what is proven of it,
// with no read of its own: the review round of its head (mergeRound), the
// look's count and what it proves (proof), and whether a fix loop is due
// (due), which may change fix: the state of a loop that does not start says
// why. Where no round, loop or start is the answer, a PR that waits for its
// author does so for an attention that is not its fix loop's end, or for a
// reply to magnum's review that no round re-decides (one that a round takes
// puts the PR in line in the poll that reads it) and no look counted: one
// that still looks takes it in soon. A count of a PR whose last activity has
// not settled proves nothing yet (waits.MergeProofSettling), whoever looks.
func (s mergeSays) decide(f *waits.MergeLineFacts, pr store.PR, fix *mergeFix, review *store.ReviewSummary, now time.Time) {
	f.Round = mergeRound(pr)
	s.proof(f, pr, fix)
	f.Due = s.due(pr, fix, review, now)
	pending := pr.PendingReplies()
	replies := len(pending) > 0
	switch newer := func(r store.Reply) bool { return r.At.After(s.verdict.ReadAt) }; {
	case !replies || s.verdict.Verdict == OpenOff:
	case f.Proof == waits.MergeProofCounted && !slices.ContainsFunc(pending, newer):
		replies = false // the look counted with them
	case s.looks(fix):
		f.Proof, f.Moved, replies = waits.MergeProofSoon, s.current(pr), false
	}
	if f.Proof == waits.MergeProofCounted && pr.ActivityAt != nil && now.Sub(*pr.ActivityAt) < s.settle {
		f.Proof = waits.MergeProofSettling
	}
	f.Author = f.Round == waits.MergeRoundNone && !f.Due && !fix.moves() && (replies || pr.State == store.PRNeedsAttention && !fix.parked(s.attention))
}

// looks reports whether a look reads the PR by itself: its watch's autofix
// is "open", and the daemon that fixes it still looks.
func (s mergeSays) looks(fix *mergeFix) bool {
	return s.autofix == config.AutofixOpen && (!fix.factory || fix.looks)
}

// current reports whether the look decided on pr's head since magnum's
// review of it.
func (s mergeSays) current(pr store.PR) bool {
	reviewed := pr.ReviewedAt != nil && deref(pr.ReviewedSHA) == pr.HeadSHA
	return s.looked && s.verdict.Head == pr.HeadSHA && !(reviewed && s.verdict.At.Before(*pr.ReviewedAt))
}

// proof writes into f what the look counted open on pr (fixwork.OpenCount)
// and whether that proves the count: only a verdict on the head that is not
// older than magnum's review of it, that holds the count, and whose read of
// GitHub is not older than the PR's last activity, whatever it says and
// whether its daemon still runs. The read's time counts and not the
// decision's: a look decides again on the read it has, which knows nothing
// of a thread the poll has not brought yet. One that an activity followed is
// counted again soon where the daemon looks (Moved). What it counted open on
// this head blocks also when it is stale (magnum's own items only until its
// next review, which says them); a stale zero says nothing. A verdict that leaves the PR alone,
// needs the author or was idle in a build that kept no count brings none by
// itself; every other one without a count (GitHub not read yet) is decided
// again soon.
func (s mergeSays) proof(f *waits.MergeLineFacts, pr store.PR, fix *mergeFix) {
	v, current := s.verdict, s.current(pr)
	as := v.At
	if v.Counted != nil {
		as = v.ReadAt
	}
	fresh := current && !as.Before(deref(pr.ActivityAt))
	switch {
	case fresh && v.Counted != nil:
		f.Proof = waits.MergeProofCounted
	case s.looks(fix) && !(fresh && (v.Verdict == OpenOff || v.Verdict == OpenNeedsYou || v.Verdict == OpenIdle)):
		f.Proof, f.Moved = waits.MergeProofSoon, current
	}
	if c := v.Counted; c != nil && s.looked && v.Head == pr.HeadSHA {
		f.Open = waits.MergeOpen{Others: c.Others, Outside: c.Outside, URL: c.URL, Conflict: c.Conflict}
		if current {
			f.Open.Magnum = c.Magnum
		}
	}
}

// mergeOwnStart is how long after magnum's review a loop of autofix = "own"
// is due: magnum starts its own at the end of the review's round, and the
// factory queues one at its next tick. One that did not come by then was
// refused, and nobody works on the PR.
const mergeOwnStart = fixwork.OpenStalePolls * time.Minute

// due reports whether a fix loop that has not begun starts on pr by itself
// (mergeFix.start weighs what holds it): under "open" the look starts one,
// or work waits for a start (the settle, quiet hours, a start's backoff), or
// only the day's cap of loops keeps it (mergeLoopsUsed); under "own" magnum
// just posted a review of the head with fix work that is no approval, and no
// loop moved since. A verdict from before the factory's loop moved last starts
// none: what it names is what that loop had; what holds the next start is
// said all the same (mergeFix.rests). No other autofix starts one.
func (s mergeSays) due(pr store.PR, fix *mergeFix, review *store.ReviewSummary, now time.Time) bool {
	switch s.autofix {
	case config.AutofixOpen:
		v := s.verdict
		if !s.current(pr) {
			return false
		}
		if fix.loop != nil {
			reviewed := time.Time{}
			if review != nil {
				reviewed = review.At
			}
			fix.stop = fix.loop.Look.Stopped.Holds(pr.HeadSHA, reviewed)
			if fix.loop.PhaseAt.After(v.At) {
				fix.rests()
				return false
			}
		}
		switch {
		case v.Verdict == OpenFixing, v.Verdict == OpenWaits && v.Open > 0:
			fix.stop = fix.stop || strings.HasPrefix(v.Why, (&fixwork.StopHold{Head: v.Head}).Words())
			if v.NoFixer {
				fix.hold = cmp.Or(fix.hold, waits.MergeFixNoFixer)
			}
			return fix.start()
		case v.Verdict == OpenNeedsYou && mergeLoopsUsed(v.Needs):
			fix.hold = cmp.Or(fix.hold, waits.MergeFixDailyCap)
			return fix.start()
		}
	case config.AutofixOwn:
		if review == nil || review.SHA != pr.HeadSHA || review.WorkFindings() == 0 || strings.HasPrefix(strings.ToUpper(review.Event), "APPROVE") ||
			now.Sub(review.At) >= mergeOwnStart || fix.ended() || fix.loop != nil && !fix.loop.PhaseAt.Before(review.At) {
			return false
		}
		if fix.factory && fix.hold == waits.MergeFixPaused { // it queues under a pause too
			fix.hold = ""
		}
		return fix.start()
	}
	return false
}

// mergeLoopsUsed reports whether needs, a look's, are the day's cap of
// loops alone (fixwork.ReasonLoopsUsed, ReasonLoopsUsedCI): the look would
// start a loop on the PR and has none left today.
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
// or claimed; a round paused for a lost login waits too, as the comment's
// own lines say: login_wait.go), or none, for the states listed as such and for a paused round
// of a muted PR, which goes on for nobody; a state it does not list is
// unknown.
func mergeRound(pr store.PR) waits.MergeRound {
	if pr.State == store.PRPaused && pr.Muted {
		return waits.MergeRoundNone
	}
	if pausedForLogin(pr) {
		return waits.MergeRoundDue
	}
	switch pr.State {
	case store.PRReviewing, store.PRVerifying, store.PRPaused:
		return waits.MergeRoundRuns
	case store.PRQueued, store.PRRereviewPending, store.PRClaiming:
		return waits.MergeRoundDue
	case store.PRReviewed, store.PRNeedsAttention, store.PRIneligible, store.PRBaseline:
		return waits.MergeRoundNone
	}
	return waits.MergeRoundUnknown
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
// used up; waits.MergeFixNoFixer: only the author's move frees the start;
// "": it does).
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

// held is f with a fix in line said as off where the factory's fixes are
// switched off: it starts none of it then. Under a pause a fix that is asked
// or queued stays in line: it is one that still comes, by an earlier request
// or by itself, so nobody says that no fixer works on the PR.
func (f mergeFix) held() mergeFix {
	if f.fix.State == waits.MergeFixQueued && f.hold == waits.MergeFixOff {
		f.fix.State = f.hold
	}
	return f
}

// moves reports whether a fixer works on the PR, waits in line or pushed, or
// magnum cannot tell: the line says that, and nothing else of the PR.
func (f mergeFix) moves() bool {
	switch f.fix.State {
	case waits.MergeFixWorks, waits.MergeFixPushed, waits.MergeFixQueued, waits.MergeFixRestart, waits.MergeFixUnread, waits.MergeFixStale:
		return true
	}
	return false
}

// ended reports whether f's loop is held for the author's decision, at its
// cap or on an error: an end the PR is parked with, and that stands beside
// whatever the look finds next.
func (f mergeFix) ended() bool {
	return slices.Contains([]waits.MergeFixState{waits.MergeFixHeld, waits.MergeFixCapped, waits.MergeFixFailed}, f.fix.State)
}

// parked reports whether the PR's attention of kind is the end of f's loop
// itself, which the loop's state says.
func (f mergeFix) parked(kind string) bool { return f.ended() && kind == attention.KindFix }

// start reports whether a loop that is due starts by itself: not while the
// author's stop holds the head, the daemon that fixes the PR starts none
// (hold), or it no longer looks. What holds it becomes f's state, which says
// why nobody works on the PR, unless the loop's own end says that; a stop
// the record still names is over once a loop is due.
func (f *mergeFix) start() bool {
	state := &f.fix.State
	switch *state {
	case waits.MergeFixNone, waits.MergeFixStopped, waits.MergeFixOff:
	default:
		return f.ended() && !f.stop && f.hold == "" && (!f.factory || f.looks)
	}
	switch {
	case *state == waits.MergeFixOff:
		return false
	case f.stop:
		*state = waits.MergeFixStopped
		return false
	case f.hold != "":
		*state = f.hold
		return false
	}
	*state = waits.MergeFixNone
	return !f.factory || f.looks
}

// rests gives a loop that ended with nothing to say, before the look decided
// again, what holds the next one: your stop, or what the daemon that fixes
// the PR starts none for (hold).
func (f *mergeFix) rests() {
	switch {
	case f.fix.State != waits.MergeFixNone:
	case f.stop:
		f.fix.State = waits.MergeFixStopped
	default:
		f.fix.State = f.hold
	}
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
// says the factory's fixes off in its place: mergeFix.held); one that holds an agent or a push is the fixer at work;
// one that waits for magnum's re-review pushed, until that review (review,
// of the head it pushed) is posted: the posted review wins over the record,
// and the fixer is in line for the next cycle while the review left work
// and cycles are left, else nobody is; one held for you stopped at its cap,
// on an error, or for your decision; an idle one is off when you switched
// its fixes off, stopped when you stopped it (factoryFixState). A record that
// does not read whole, or one in a phase this build does not know, is unread,
// and one that shows the fixer at work, in line or under review while the factory
// no longer looks (looks) is stale: magnum cannot tell who works on the PR.
// The calls are the loop's own while it is not idle (fixwork.LoopCalls:
// the last cycle's and those it carries, each once), else those the look's
// raise names (fixwork.Ledger.LookCalls), each with the question the
// fixer's details give it; a call on a P3 is left out of them, the optional
// count holds it, and a loop held for such calls alone says so
// (waits.MergeFix.Optional).
func factoryMergeFix(fl factoryread.FixLoop, pr store.PR, ref string, looks bool, review *store.ReviewSummary) mergeFix {
	out := mergeFix{fix: waits.MergeFix{Cycle: fl.Cycle, Cap: fl.Cap, Head: fl.Head}, read: true, factory: true, looks: looks, loop: &fl}
	out.fix.State = factoryFixState(fl, pr, review)
	if out.fix.State == waits.MergeFixUnread {
		return out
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

// factoryFixState is the state of the factory's loop fl of pr
// (factoryMergeFix says each); review is magnum's posted review of the head.
func factoryFixState(fl factoryread.FixLoop, pr store.PR, review *store.ReviewSummary) waits.MergeFixState {
	switch {
	case fl.Unread != "":
		return waits.MergeFixUnread
	case fl.Starting(), fl.Phase == registry.PRWorkQueued:
		return waits.MergeFixQueued
	case fl.Busy():
		return waits.MergeFixWorks
	case fl.Phase == registry.PRWorkReviewing && review != nil && (fl.Head == "" || fl.Head == pr.HeadSHA):
		work := review.WorkFindings() > 0 || review.OpenProblems() > 0 || review.Verdict == store.VerdictBlocking
		if work && (fl.Cap <= 0 || fl.Cycle < fl.Cap) {
			return waits.MergeFixQueued
		}
		return waits.MergeFixNone
	case fl.Phase == registry.PRWorkReviewing:
		return waits.MergeFixPushed
	case fl.Phase == registry.PRWorkHeld && fl.Ended == "capped":
		return waits.MergeFixCapped
	case fl.Phase == registry.PRWorkHeld && fl.Ended == "failed":
		return waits.MergeFixFailed
	case fl.Phase == registry.PRWorkHeld:
		return waits.MergeFixHeld
	case fl.Phase != registry.PRWorkIdle && fl.Phase != "": // a later build's
		return waits.MergeFixUnread
	case fl.Off != nil:
		return waits.MergeFixOff
	case fl.Ended == "stopped":
		return waits.MergeFixStopped
	}
	return waits.MergeFixNone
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
// nothing of the head's migrations is never none: one that did not read,
// none yet and another head's are unlisted, and one cut at its limit
// (store.PRFiles.Truncated) that names no migration to deploy first is cut.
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
		return waits.MergeStagingCut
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
// line in GitHub's form ("" when the comment carries none), the line the
// comment last carried (kvPRMergeLine), and whether a read of its facts
// failed (unread): the line alone then asks for no edit.
type statusMergeLine struct {
	line, shown string
	unread      bool
}

// statusMergeLine is the merge line pr's status comment carries at now (v:
// what the comment says): GitHub's form of waits.MergeLineOf over
// MergeLineFacts, on the operator's own PR that GitHub has open; none on
// another's PR, nor on the comment's last edit, which drops the line. A
// read that failed (a registry that erred in this tick) leaves the line the
// comment carries: it edits nothing by itself, so one bad read never flips
// the line and back, and only an edit the comment's other parts ask for
// writes that the facts are not current. While the line waits for nothing
// but the look at the PR's last activity (waits.MergeLine.Keeps), a posted
// line that names nobody at work and does not leave the merge to the author
// stands (waits.MergeStands): a comment then costs one edit, never two. A
// line that names a review or a fixer is over by then, so the line that is
// true now takes its place.
func (e *Engine) statusMergeLine(ctx context.Context, repo store.Repo, pr store.PR, v statusView, now time.Time) statusMergeLine {
	var m statusMergeLine
	m.shown, _ = e.getKV(ctx, kvPRMergeLine(pr.ID))
	if v.ends || pr.GHState != store.GHOpen || !e.ownPR(pr) {
		return m
	}
	f := MergeLineFacts(ctx, e.st, e.cfg, e.mergeLoops(ctx, now), repo.FullName(), pr, now)
	l := waits.MergeLineOf(f)
	m.line, m.unread = l.Public, !f.Fresh
	if l.Keeps && waits.MergeStands(m.shown) {
		m.line = m.shown
	}
	return m
}

// changed reports whether the comment must be edited for its merge line:
// the line is not the one the comment last carried, and its facts read.
func (m statusMergeLine) changed() bool { return m.line != m.shown && !m.unread }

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

// saveMergeShown records m's line as the one the PR's comment now carries,
// when it is not the one recorded, and rest, the text the comment
// carries under the line (kvPRMergeRest), while it carries one.
func (e *Engine) saveMergeShown(ctx context.Context, prID int64, m statusMergeLine, rest string) {
	switch m.line {
	case m.shown:
	case "":
		e.delKV(ctx, kvPRMergeLine(prID))
	default:
		e.setKV(ctx, kvPRMergeLine(prID), m.line)
	}
	switch kept, _ := e.getKV(ctx, kvPRMergeRest(prID)); {
	case m.line == "" && kept != "":
		e.delKV(ctx, kvPRMergeRest(prID))
	case m.line != "" && kept != rest:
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

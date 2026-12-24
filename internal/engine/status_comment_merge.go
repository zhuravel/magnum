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
// The board's tag and card and `magnum status <pr>` show the same line
// from the same facts.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// kvPRMergeLine holds the sum (statusSum) of the merge line the PR's status
// comment last carried; absent: none.
func kvPRMergeLine(prID int64) string { return fmt.Sprintf("pr.%d.merge_line", prID) }

// MergeLoops gives the factory's fix loops (factoryread.ReadFixLoops,
// ReadEveryFixLoop) to MergeLineFacts, which asks only for a PR the factory
// fixes: a caller with several PRs answers every call from one read of the
// factory's registry (a tick's, a refresh's). Its error is why that
// registry could not be read: the PR then reads "not known yet", never by
// magnum's rows of it, which are from before the flip. nil: no loops.
type MergeLoops func() (*factoryread.FixLoops, error)

// MergeLineFacts are the facts of the merge line (waits.MergeLineOf) of pr
// in repository full ("owner/name") at now, from magnum's registry st, the
// merge facts the poll recorded there and loops, the caller's read of the
// factory's fix loops; it calls GitHub for none of them. The round is the
// PR's state (a round under way, or one that waits: queued, a re-review
// pending, claimed). The counts are those of magnum's last review when it
// is of the head and its result reads (store.LastReviewSummaries): the
// open P0 to P2, new and still open, without the calls that are among
// them, and the optional items the status comment's posted line counts.
// The fix loop is the factory's of a PR it fixes (its owner row,
// fixwork.FactoryFixes), else magnum's own rows. The checks are the
// required checks at the head as the merge judge reads them, the verdict
// the judge's (waits.JudgeMerge over ReadMergeFacts), and the staging
// deploy what the registry's staging record and the head's file list say
// comes before the merge. Fresh is false when a read failed, the factory's
// registry or a loop's record included.
func MergeLineFacts(ctx context.Context, st *store.Store, cfg *config.Config, loops MergeLoops, full string, pr store.PR,
	now time.Time) waits.MergeLineFacts {
	f := waits.MergeLineFacts{Head: pr.HeadSHA, Round: mergeRound(pr), Fresh: true}
	problems := 0
	if pr.HeadSHA != "" && deref(pr.ReviewedSHA) == pr.HeadSHA {
		sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
		last, ok := sums[pr.ID]
		switch {
		case err != nil:
			f.Fresh = false
		case ok && last.ReviewID != 0 && last.ReviewID == deref(pr.LastReviewID):
			f.Reviewed = true
			problems = last.Counts[0] + last.Counts[1] + last.Counts[2] + last.OpenProblems()
			f.Optional = last.Counts[3] + last.Simplifications
			if last.OpenCounts != nil {
				f.Optional += last.OpenCounts[3]
			}
		}
	}
	fix := mergeFixOf(ctx, st, loops, full, pr)
	f.Fix, f.Calls, f.Fresh = fix.fix, fix.calls, f.Fresh && fix.read
	f.Problems = max(problems-fix.problems, 0)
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
// calls it left the author, how many of those calls are open P0 to P2 of
// magnum's (problems: the line counts them as the decision, not as
// problems to fix), and whether all of it read.
type mergeFix struct {
	fix      waits.MergeFix
	calls    []waits.MergeCall
	problems int
	read     bool
}

// mergeFixOf is pr's fix loop by who fixes the PR: the factory's (loops)
// for a PR whose owner row names the factory, magnum's rows for every
// other. An owner row the registry cannot read is not read.
func mergeFixOf(ctx context.Context, st *store.Store, loops MergeLoops, full string, pr store.PR) mergeFix {
	raw, found, err := st.GetKV(ctx, fixwork.KVPRFixOwner(pr.ID))
	if err != nil {
		return mergeFix{}
	}
	ref := full + "#" + strconv.Itoa(pr.Number)
	if !fixwork.FactoryFixes(raw, found) {
		return magnumMergeFix(ctx, st, pr, ref)
	}
	if loops == nil {
		return mergeFix{read: true}
	}
	read, err := loops()
	if err != nil {
		return mergeFix{}
	}
	fl, ok := read.Of(full, pr.Number)
	if !ok {
		return mergeFix{read: true} // the factory has no work of the PR yet
	}
	return factoryMergeFix(fl, pr.URL, ref)
}

// factoryMergeFix is the factory's loop fl as the merge line reads it. A
// loop that waits to start, or in line, waits in line (a paused factory's
// too: no fixed field of the loop says the pause); one that holds an agent
// or a push is the fixer at work; one that waits for magnum's re-review
// pushed; one held for you stopped at its cap, on an error, or for your
// decision; an idle one is off when you switched its fixes off, stopped
// when you stopped it. The calls are the loop's own while it is not idle
// (fixwork.LoopCalls: the last cycle's and those it carries, each once),
// else those the look's raise names (fixwork.Ledger.LookCalls), each with
// the question the fixer's details give it.
func factoryMergeFix(fl factoryread.FixLoop, prURL, ref string) mergeFix {
	out := mergeFix{fix: waits.MergeFix{Cycle: fl.Cycle, Cap: fl.Cap, Head: fl.Head}, read: fl.Unread == ""}
	switch {
	case fl.Starting(), fl.Phase == registry.PRWorkQueued:
		out.fix.State = waits.MergeFixQueued
	case fl.Busy():
		out.fix.State = waits.MergeFixWorks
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
			out.calls = append(out.calls, waits.MergeCall{URL: c.URL, Question: questions[strconv.FormatInt(c.Thread, 10)]})
			if n, ok := fixwork.ReadNeedsYouEntry(c.Entry); !ok || n.Priority != "P3" {
				out.problems++
			}
		}
		return out
	}
	calls, left := fixwork.LoopCalls(fl.Carried, fl.NeedsYou, fixwork.FixState{Answered: fl.Answered}.AnsweredSet(), fl.Report, prURL, ref)
	out.addCalls(calls, questions)
	out.calls = append(out.calls, make([]waits.MergeCall, len(left))...)
	return out
}

// addCalls adds calls, a loop's calls in fixwork's words, to f with their
// questions by thread, and counts those that are an open P0 to P2 of
// magnum's: a decision in one of magnum's threads that is no P3's.
func (f *mergeFix) addCalls(calls []attention.FixCall, questions map[string]string) {
	for _, c := range calls {
		f.calls = append(f.calls, waits.MergeCall{URL: c.URL, Question: questions[c.Thread]})
		if strings.HasPrefix(c.Action, "decide magnum's ") && !strings.HasPrefix(c.Action, "decide magnum's P3 ") {
			f.problems++
		}
	}
}

// magnumMergeFix is magnum's own fix loop of pr (a PR the factory does not
// fix) as the merge line reads it: its loop row while it runs (KVPRFix: the
// fixer at work, or its push under re-review, with the calls it carries), a
// fix held in line (KVPRFixHeld), the attention its end left (the PR parked
// with the kind fix: held for your decision, with the calls its message
// names), and your opt-out (KVPRFixOff).
func magnumMergeFix(ctx context.Context, st *store.Store, pr store.PR, ref string) mergeFix {
	out := mergeFix{read: true}
	get := func(key string) (string, bool) {
		v, ok, err := st.GetKV(ctx, key)
		if err != nil {
			out.read = false
		}
		return v, ok && err == nil
	}
	if raw, ok := get(KVPRFix(pr.ID)); ok {
		if s, ok := ParseFixState(raw); ok {
			out.fix = waits.MergeFix{State: waits.MergeFixWorks, Cycle: s.Cycle, Cap: s.Cap, Head: s.Head}
			switch {
			case s.Phase == FixPhaseReviewing:
				out.fix.State = waits.MergeFixPushed
			case s.Starting:
				out.fix.State = waits.MergeFixQueued
			}
			out.addCalls(fixwork.FixCalls(s, pr.URL, ref), nil)
			return out
		}
	}
	if _, ok := get(KVPRFixHeld(pr.ID)); ok {
		out.fix = waits.MergeFix{State: waits.MergeFixQueued, Cycle: 1}
		return out
	}
	if kind, _ := get(KVPRAttention(pr.ID)); pr.State == store.PRNeedsAttention && kind == attention.KindFix {
		out.fix.State = waits.MergeFixHeld
		calls, _ := attention.FixDecisionCalls(deref(pr.LastError))
		out.addCalls(calls, nil)
		return out
	}
	if _, ok := get(KVPRFixOff(pr.ID)); ok {
		out.fix.State = waits.MergeFixOff
	}
	return out
}

// mergeLineCI is the required checks at pr's head as the merge line says
// them, read as the merge judge's CI is (mergeCI: fixwork.HeadCI over the
// registry's lists, with the checks read outside the rollup): failed,
// running, missing (a required check with no run at the head), else passed,
// none when the head has no check, and unknown before the poll saw the
// head's rollup.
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
	case pr.CIState == nil:
		return waits.MergeCIUnknown, nil
	case *pr.CIState == "":
		return waits.MergeCINone, nil
	}
	return waits.MergeCIPassed, nil
}

// mergeLineStaging is the staging deploy pr owes before its merge, from the
// registry alone: the PR's staging record (KVPRStaging, as StagingShown
// shows it at now under the daemon's last tick) and its head's file list
// (store.PRFilesOf). Magnum's own deploy that waits to try again, then one
// on its way, then a migration no env holds (StagingFirst), then stagings
// magnum cannot read yet (StagingUnread); none for a repository without
// staging envs, for a PR that can never deploy to one, and when the
// registry cannot say.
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
	case err != nil:
	case len(StagingFirst(files, listed, pr.HeadSHA, shown)) > 0:
		return waits.MergeStagingFirst
	case StagingUnread(files, listed, pr.HeadSHA, shown) != "":
		return waits.MergeStagingUnread
	}
	return waits.MergeStagingNone
}

// mergeTick is the last read of the factory's fix loops a tick made for
// its merge lines: one entry, since a daemon runs one engine, and a tick
// hands every writeStatus the same now. It lives here, apart from the
// engine's fields, with the rest of the merge line.
var mergeTick struct {
	sync.Mutex
	e     *Engine
	at    time.Time
	loops *factoryread.FixLoops
	err   error
}

// mergeLoops is the factory's fix loops as the tick at now read them: one
// read of the factory's registry per tick (factoryread.ReadEveryFixLoop;
// the folders of the loops asked for alone), made when the tick's first
// own PR that the factory fixes asks, and none in a tick without one.
func (e *Engine) mergeLoops(ctx context.Context, now time.Time) MergeLoops {
	return func() (*factoryread.FixLoops, error) {
		mergeTick.Lock()
		defer mergeTick.Unlock()
		if mergeTick.e != e || !mergeTick.at.Equal(now) {
			loops, err := factoryread.ReadEveryFixLoop(ctx, e.d.Layout)
			mergeTick.e, mergeTick.at, mergeTick.loops, mergeTick.err = e, now, loops, err
		}
		return mergeTick.loops, mergeTick.err
	}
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
// carries, when it is not the one recorded.
func (e *Engine) saveMergeShown(ctx context.Context, prID int64, m statusMergeLine) {
	switch m.sum {
	case m.shown:
	case "":
		e.delKV(ctx, kvPRMergeLine(prID))
	default:
		e.setKV(ctx, kvPRMergeLine(prID), m.sum)
	}
}

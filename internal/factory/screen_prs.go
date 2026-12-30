package factory

// A published task's row on home says what its PR waits on, from magnum's
// registry (Magnum.PRStates, read once per frame): a merge is done, a close
// waits for a reopen and then needs you, and an open PR shows the autofix =
// "open" verdict magnum keeps for it, never idle unless that says so. A
// verdict the look owes (one gone stale, or one still to come) is magnum
// looking at the PR only while that is true (lookOwed: four of magnum's
// polls, with its daemon ticking); past that, and without a verdict (the
// watch does not run autofix = "open"), the row says what magnum's row says
// (rowWait): its fix loop, its attention or stalemate, magnum's review to
// come, else magnum's outcome at the head and whom it waits on next, never
// a bare "reviewed". A PR magnum's look leaves alone, or magnum does not
// review, is LEFT ALONE, as your PR in that state (offOf); fix off is not
// that. A PR magnum has not read is magnum looking at it until
// it should have found it (pickupFor), then it needs you; a registry that
// cannot be read is magnum looking. A fix attention whose loop left you
// items says the fixer's own items from its report (fixerWait). The row's
// WAITED counts from when the PR began to wait as it does (the verdict's
// Since), so a PR that came to need you while you were away is new for
// you; a merge counts from its onset (prWait.began: the fact that made it
// yours, or the push that wants a new approval), which no restart moves.
// Without a Magnum the row keeps its words: magnum reviews the PR.

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// prWait is what a published task waits on, by its PR: its group and mark
// on home, its blocker, the links of what needs you, your move, and since
// when the PR has waited so (zero: not known, the task's last span tells).
// merge says the move is your merge (an approval, or no review required,
// and the merge judge leaves the merge to you); approved says the PR is at
// its merge step whatever the judge says (its review gate allows the
// merge), where a staging deploy comes first (deployFirst: deploy says it
// does): the desk's rule 8 comes before rules 9 and 10.
// A fix attention adds the fixer's report (report, which e opens) and,
// when the fixer left you items, those items (needs), the help line that
// lists them (help) and the card's WAITING FOR (card); "" keeps the
// blocker's words there (fixerWait). calls is the call card of the
// decision calls the fixer left you (callCard; nil for none), which the
// row's card slot of questions takes.
type prWait struct {
	// class is the wait's row of the class table (waits.Class), and cause
	// what its why lines say first, when that is not the blocker's What
	// (whyOf): the merge's words without magnum's side, the judge's long
	// form of a block.
	class           waits.Class
	cause           string
	group           tui.FactoryGroup
	mark            tui.FactoryMark
	on              tui.WaitsOn
	links           []string
	move, moveShort string
	since           time.Time
	// sinceKept says since is the wait's record's alone (an attention's
	// raise, a stalemate's flag): zero when no record keeps it, which the row
	// never fills in from the PR's activity or its row's last write
	// (rowSince).
	sinceKept bool
	// began is the onset of the wait (spec 5.4: the time of the fact that
	// made it true, which a restart cannot move) and beganWhat that fact
	// ("rev-ann approved"); zero and "" for a wait without one (the merge
	// waits have one: PRState.mergeOnset, waits.NewApprovalOnset).
	began      time.Time
	beganWhat  string
	report     string
	needs      []string
	help, card string
	calls      *tui.QuestionCard
	// options are your moves on the wait, one a line with its key, and
	// the factory's pick last, which the card lists under WAITING FOR
	// (tui.TaskCard.Options: failed starts that wait on you,
	// startFailWait); none for any other wait.
	options []string
	// cells are the PR's CI, FINDINGS and APPR cells (prCells).
	cells prCells
	// pr is the PR as the row's f, F and K act on it (screenPR), and info
	// its lines on the task's card (cardPR); nil when magnum's registry has
	// no open PR of it.
	pr   *tui.FactoryPR
	info *tui.CardPR
	// stagings are the PR's staging cells, from the review daemon's record
	// of it (taskCells): unknown, saying why, where magnum cannot tell.
	stagings []tui.StagingCell
	// merge, approved and deploy: see above.
	merge, approved, deploy bool
	// unread is staging's line of a wait on your merge that asks no deploy
	// first only because magnum cannot read the stagings yet (deployFirst,
	// staging.UnreadBeforeMerge), for the card's STAGINGS; "" for none.
	unread string
	// muted is the why's clause of a muted PR whose merge is yours
	// (mutedNote, which ends its not automatic line: mutedWhy): the mute
	// holds magnum's work, not your merge; "" for any other wait.
	muted string
}

// prCells are an open PR's cells on its row: its CI, magnum's findings and
// the people's reviews, as magnum's registry tells them.
type prCells struct {
	ci        *tui.CIInfo
	findings  *tui.FindingsInfo
	approvals *tui.FactoryApprovals
}

// cellsOf are open PR st's cells; none for a PR magnum does not have or
// that is no longer open.
func cellsOf(st PRState) prCells {
	if !st.Found || st.GHState != store.GHOpen {
		return prCells{}
	}
	return prCells{ci: st.CI, findings: st.Findings, approvals: approvalsOf(st)}
}

// approvalsOf counts st's people's reviews as GitHub's merge gate does
// (its latest opinion per reviewer with write access), with the approvals
// the base branch's rules want as magnum last read them (st.Merge.Rules,
// which the merge judge reads); nil before magnum read the gate.
func approvalsOf(st PRState) *tui.FactoryApprovals {
	if st.Gate == nil {
		return nil
	}
	a := &tui.FactoryApprovals{Decision: st.Gate.Decision}
	if r := st.Merge.Rules; r != nil {
		a.Wanted, a.RulesRead = r.Approvals, true
	}
	for _, o := range st.Gate.Opinions {
		switch o.State {
		case "APPROVED":
			a.Approved++
			if o.CommitSHA != st.Head {
				a.Stale++
			}
		case "CHANGES_REQUESTED":
			a.Changes++
		}
	}
	return a
}

// fill sets row's PR cells.
func (c prCells) fill(row *tui.FactoryRow) {
	row.CI, row.Findings, row.Approvals = c.ci, c.findings, c.approvals
}

// prRef is the PR of task view v as magnum's registry names it.
func prRef(v *taskView) PRRef {
	return PRRef{Repo: cmp.Or(v.link.Repo, v.t.Repo), Number: cmp.Or(v.link.Number, v.t.PRNumber)}
}

// readPRs reads, once, from magnum's registry the PRs of the published
// views and of the tasks done today or since lastSeen (the digest's, when
// there is one). It sets each published view's wait and group (prWaitOf),
// and since when it waits so: the later of the task's last span (its
// publish, a reopen) and when its PR began to wait as it does. A done
// task's PR says when it merged (merged): the tick made the task done
// when it saw the merge, maybe days later (the first tick after an
// install), so home drops a done task whose PR merged before today. Without
// a Magnum, or with no such task, it reads nothing; a read that fails
// leaves the done tasks at the time the tick saw the merge.
func (s *screen) readPRs(m Magnum, lastSeen time.Time) error {
	if m == nil {
		return nil
	}
	var refs []PRRef
	views := map[int64]*taskView{}
	for _, v := range s.views {
		views[v.t.ID] = v
		if v.t.State == registry.TaskPublished && prRef(v).Number > 0 {
			refs = append(refs, prRef(v))
		}
	}
	done := map[int64]PRRef{}
	for _, t := range s.tasks {
		if t.State != registry.TaskDone || !sameDay(t.Updated, s.now) && !(s.away(lastSeen) && t.Updated.After(lastSeen)) {
			continue
		}
		v, ok := views[t.ID]
		if !ok {
			l, err := s.reg.LinkedPR(s.ctx, t.ID)
			if err != nil && !errors.Is(err, registry.ErrNotFound) {
				return err
			}
			v = &taskView{t: t, link: l}
		}
		if ref := prRef(v); ref.Number > 0 {
			done[t.ID] = ref
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	states, err := m.PRStates(s.ctx, refs)
	if err == nil {
		s.merged = map[int64]time.Time{}
		for id, ref := range done {
			if st := states[ref]; st.GHState == store.GHMerged && st.MergedAt != nil {
				s.merged[id] = *st.MergedAt
			}
		}
		s.views = slices.DeleteFunc(s.views, func(v *taskView) bool {
			at, ok := s.merged[v.t.ID]
			return ok && !sameDay(at, s.now)
		})
	}
	for _, v := range s.views {
		if v.t.State != registry.TaskPublished || prRef(v).Number <= 0 {
			continue
		}
		st, ok := states[prRef(v)]
		s.noteBuild(st)
		w := s.prWaitOf(v, st, ok && err == nil, err)
		if ok && err == nil {
			w.cells, w.pr, w.info = cellsOf(st), screenPR(st, s.clock()), cardPR(st, s.clock())
		}
		w.stagings = taskCells(s.cfg, prRef(v), st, ok && err == nil)
		v.pr = &w
		v.group = w.group
		if w.since.After(v.since) {
			v.since = w.since
		}
	}
	return nil
}

// noteBuild keeps the old build magnum's daemon runs, as PR st's read
// says it (PRState.OldBuild), for home's title line (oldBuildLines).
func (s *screen) noteBuild(st PRState) {
	if st.OldBuild != nil && s.oldBuild == nil {
		s.oldBuild = st.OldBuild
	}
}

// oldBuildLines are home's blocker lines, short and long, for magnum's
// daemon on an older build than the one on disk: its look may write no
// verdict the screen reads until it restarts. None when no PR's read says
// so.
func (s *screen) oldBuildLines() (short, long string) {
	b := s.oldBuild
	if b == nil {
		return "", ""
	}
	long = "magnum's daemon runs " + b.Label()
	if !b.StartedAt.IsZero() {
		long += " since " + when(b.StartedAt, s.now)
	}
	return "magnum's daemon runs an old build", long + ": verdicts wait for `magnum daemon-restart --drain`"
}

// doneAt is when done task t's PR merged, as magnum's registry tells it
// (readPRs), else when the tick saw the merge.
func (s *screen) doneAt(t registry.Task) time.Time {
	if at, ok := s.merged[t.ID]; ok {
		return at
	}
	return t.Updated
}

// The words of who a published task's PR waits on besides you, magnum and
// its fixer at work (waitMagnum, waitAgent): the PR's reviewers, its CI,
// and nothing once it merged. The PR's status file maps them to its own
// words (whoOf).
const (
	waitReviewers = "reviewers"
	waitCI        = "CI"
	waitNothing   = "nothing"
)

// prWaitOf is the wait of published task v whose PR magnum's registry
// tells as st (read false: it could not be read, err says why), with since
// when the PR has waited so where magnum's registry tells it: a verdict's
// Since (its At in a row of an older build), a loop's start, the close and
// the grace's end, the attention's row change (magnum's row changed then
// last); a wait on your merge says a staging deploy first where its task's
// change needs one (taskDeployFirst).
func (s *screen) prWaitOf(v *taskView, st PRState, read bool, err error) prWait {
	t := v.t
	looking := fmt.Sprintf("looking at #%d", prRef(v).Number)
	switch {
	case !read && waitsOnYou(t): // the tick's own wait on you (a close past the grace) stands
		return youWait(waits.ClassClosed, t.WaitsWhat, clauseShort(t.WaitsWhat), "")
	case !read:
		why := "magnum's registry cannot be read"
		if err != nil {
			why += ": " + textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200)
		}
		return waitsWait(waits.ClassUnread, waitMagnum, looking, "", looking+": "+why)
	case !st.Found && st.Watched && st.DaemonUp && !v.since.IsZero() && s.now.Sub(v.since) > pickupFor(s.clock()):
		// published long enough ago that magnum's poll should have found it
		ref := prRef(v)
		what := fmt.Sprintf("magnum has not picked #%d up since %s", ref.Number, when(v.since, s.now))
		w := youWait(waits.ClassNotPicked, fmt.Sprintf("%s: `magnum review %s#%d` asks for it", what, ref.Repo, ref.Number), what, "")
		w.move, w.moveShort = fmt.Sprintf("magnum review %s#%d", ref.Repo, ref.Number), "magnum review"
		return w
	}
	return s.taskDeployFirst(v, st, publishedWait(t, prRef(v), st, s.clock()))
}

// prClock is when a PR's wait is read and the timings of magnum's daemon it
// is read by: [daemon] close_grace, poll_interval (30s unset), and
// [pipeline] settle_max (20m unset), how long a required check may take to
// start after a push before it did not run.
type prClock struct {
	now                 time.Time
	grace, poll, settle time.Duration
}

// clockOf is cfg's prClock at now.
func clockOf(cfg *config.Config, now time.Time) prClock {
	c := prClock{now: now, poll: 30 * time.Second, settle: 20 * time.Minute}
	if cfg != nil {
		c.grace, c.poll = cfg.Daemon.CloseGrace.Duration, cmp.Or(cfg.Daemon.PollInterval.Duration, c.poll)
		c.settle = cmp.Or(cfg.Pipeline.SettleMax.Duration, c.settle)
	}
	return c
}

// clock is the screen's prClock.
func (s *screen) clock() prClock { return clockOf(s.cfg, s.now) }

// publishedWait is the wait of published task t whose PR ref magnum's
// registry tells as st, at c: a repository no watch covers is yours, a
// merge waits on nothing, a close waits c.grace for a reopen and then on
// you, and an open PR waits as magnum tells it (magnumWait). The screen's
// row (prWaitOf) and the PR's status file (nowOf) both say it.
func publishedWait(t registry.Task, ref PRRef, st PRState, c prClock) prWait {
	n := ref.Number
	closedYou := func() prWait {
		w := youWait(waits.ClassClosed, fmt.Sprintf("PR #%d closed without a merge", n), "", fmt.Sprintf("PR #%d closed without a merge: %s", n, reopenMove))
		w.move, w.moveShort = reopenMove, "reopen or x"
		return w
	}
	switch {
	case !st.Found && !st.Watched: // nothing tells the task when you did
		what := fmt.Sprintf("magnum does not watch %s: merge or close #%d yourself, then x drops the task", ref.Repo, n)
		w := youWait(waits.ClassUnwatched, what, clauseShort(what), "")
		w.move, w.moveShort = fmt.Sprintf("merge or close #%d, then x drops the task", n), "then x"
		return w
	case st.GHState == store.GHMerged:
		return prWait{class: waits.ClassDone, group: tui.GroupDone, mark: tui.MarkDone,
			on: tui.WaitsOn{Who: waitNothing, What: "merged " + clock(cmp.Or(store.Deref(st.MergedAt), t.Updated))}}
	case st.GHState == store.GHClosed:
		closed := cmp.Or(store.Deref(st.ClosedAt), t.Updated)
		until := closed.Add(c.grace)
		if waitsOnYou(t) { // the tick's span says since when
			return closedYou()
		}
		if !c.now.Before(until) { // the tick has not marked it yet
			w := closedYou()
			w.since = until
			return w
		}
		what := fmt.Sprintf("#%d closed %s; the task waits until %s for a reopen", n, clock(closed), clock(until))
		w := waitsWait(waits.ClassClosing, waitMagnum, what, clauseShort(what), "")
		w.since = closed
		return w
	}
	return magnumWait(st, n, c)
}

// magnumWait is the wait of open PR #n as magnum's registry tells it (st):
// left alone when magnum's look leaves it alone or magnum does not review
// it (offOf: LEFT ALONE, a task's PR as yours, asking nothing), its daemon
// down, the PR not read yet, its fix loop (the loop's row, which a start
// writes at once, before the look's next verdict says fixing), its
// attention or stalemate with a fix in line (the fixer's, heldFixWait),
// its attention or stalemate before a fresh verdict that leaves it alone, fix
// off (magnum still reviews the PR: what magnum's row says, rowWait, with
// fix off named), a fresh verdict of your mute that offOf does not leave
// alone (your merge: mutedWait, judged without the review magnum will not
// do; a round you forced, a fix you asked for: rowWait), the factory's
// failed starts that wait on you while fix is on (startFailWait: its
// verdict still says the backoff, which goes on), its fresh verdict
// (verdictWait), its attention or stalemate (attentionWait), your merge of
// a PR your mute holds without a fresh verdict (mutedWait), a verdict the
// look owes (a stale one, or one still to come: magnum looking at the PR,
// while that is true, lookOwed; past it what magnum's row says, with the
// look named), else what magnum's row says (rowWait). A PR the factory
// fixes whose loop cannot be read (PRState.FixUnread) says so after it, on
// the long form and the help line, and the defaults its fixers took
// (PRState.Defaults) end the long form, as information, with their links
// (fixwork.DefaultsWords), those on the local review's findings after them
// with the fixer's report (fixwork.LocalDefaultsWords), and what its Codex flag means (PRState.CodexFlag) ends
// both, as the board names it. A muted PR
// whose merge is yours says the mute on its why's not automatic line
// (prWait.muted).
func magnumWait(st PRState, n int, c prClock) prWait {
	w := magnumWaitOf(st, n, c)
	if w.merge && mutedOff(st) {
		w.muted = mutedNote(n)
	}
	if st.FixUnread != "" {
		w.on.Long = cmp.Or(w.on.Long, w.on.What) + " · " + st.FixUnread
		if w.help != "" {
			w.help += " · " + st.FixUnread
		}
	}
	if len(st.Defaults) > 0 { // fix_defaults.go: the defaults the factory's fixers took, as information
		w.on.Long = cmp.Or(w.on.Long, w.on.What) + " · " + fixwork.DefaultsWords(st.Defaults, fmt.Sprintf("%s#%d", st.Ref.Repo, n))
		w.links = append(w.links, fixwork.DefaultLinks(st.Defaults)...)
	}
	if len(st.LocalDefaults) > 0 { // fix_defaults.go: those on the local review's findings, which no thread carries
		w.on.Long = cmp.Or(w.on.Long, w.on.What) + " · " + fixwork.LocalDefaultsWords(st.LocalDefaults)
	}
	if st.CodexFlag != "" { // codex_off.go: the PR's Codex flag, as the board's row says it
		w.on.Long = cmp.Or(w.on.Long, w.on.What) + " · " + st.CodexFlag
		if w.help != "" {
			w.help += " · " + st.CodexFlag
		}
	}
	return w
}

// magnumWaitOf is magnumWait without the words of a fix loop that cannot be
// read.
func magnumWaitOf(st PRState, n int, c prClock) prWait {
	looking := fmt.Sprintf("looking at #%d", n)
	fresh := st.HasOpen && !st.Stale
	off := offOf(st, c)
	if w, ok := offChangesWait(st, n, c); ok && off == "" && st.Found {
		switch { // before magnum's own work and a daemon that is down, which answer no review; a fix you asked for does
		case offFixRuns(st):
			return fixingSince(st, n)
		case st.FixHeld != "":
			return heldFixWait(st, n)
		}
		return w
	}
	switch {
	case off != "":
		w := aloneWait(offClassOf(st), off)
		if fresh {
			w.since = cmp.Or(st.Open.Since, st.Open.At)
		}
		return w
	case !st.DaemonUp:
		return waitsWait(waits.ClassDaemonDown, "magnum", "daemon down", "", fmt.Sprintf("magnum's daemon is down: nothing looks at #%d", n))
	case !st.Found:
		return waitsWait(waits.ClassLooking, "magnum", looking, "", "")
	case st.Fixing && !st.FixOff && st.StartFail.OnYou(st.Head) && (!fresh || st.Open.Verdict != engine.OpenOff):
		// fix_start_trouble.go: autofix tries the loop again (queued, claiming) while its failed starts wait on you: the row
		// stays in NEEDS YOU, as needs.json keeps it, for the minutes the claim takes
		return startFailWait(st, n, c)
	case st.Fixing:
		return fixingSince(st, n)
	case (st.State == store.PRNeedsAttention || st.Stalemate) && st.FixHeld != "":
		// the fix you asked for (your replies' too) waits in line: the
		// fixer takes the PR, not you (magnum's held fix, the factory's
		// queued first cycle)
		return heldFixWait(st, n)
	case st.State == store.PRNeedsAttention && (!st.HasOpen || st.Stale):
		// magnum's own row says it needs you: a verdict to come or one gone
		// stale never hides it as "looking at".
		return attentionWait(st, n)
	case fresh && st.Open.Verdict == engine.OpenOff && (st.State == store.PRNeedsAttention || st.Stalemate):
		return attentionWait(st, n) // the look leaves it alone before it reads the attention
	case fresh && st.Open.Verdict == engine.OpenOff && st.Open.Off == engine.OpenOffFixOff:
		return rowWait(st, n, c) // by your recorded opt-out: this verdict may be from before F
	case fresh && st.Open.Verdict == engine.OpenOff && st.Open.Off == engine.OpenOffMuted:
		if mutedOff(st) { // offOf leaves the PR to you only for your merge
			return mutedWait(st, n, c)
		}
		return rowWait(st, n, c) // a round you forced or a fix you asked for (offOf): magnum's row says it
	case st.loopNeeds && (!fresh || st.Open.Verdict != engine.OpenNeedsYou):
		// the factory's loop held for you left you calls or items that magnum's row does not hold yet (fillLoopNeeds); a
		// fresh verdict that needs you says them below, with its own words
		return loopNeedsWait(st, n)
	case !st.FixOff && st.StartFail.OnYou(st.Head):
		// fix_start_trouble.go: the factory's loop failed to start 3 times in a row for one cause; its verdict still
		// says the backoff, which goes on
		return startFailWait(st, n, c)
	case st.HasOpen && !st.Stale:
		w := verdictWait(st, n, c)
		// an idle verdict's words stay while you ask a reviewer: the PR waits
		// on them since the ask, when it is the later (nextWait's since)
		w.since = later(cmp.Or(st.Open.Since, st.Open.At), w.since)
		return w
	case st.State == store.PRNeedsAttention || st.Stalemate:
		return attentionWait(st, n)
	case mutedOff(st): // offOf leaves the PR to you only for your merge
		return mutedWait(st, n, c)
	case st.HasOpen || st.OpenWatch: // the look owes a verdict: a stale one, or one still to come
		owed, why := lookOwed(st, c)
		if why == "" {
			w := waitsWait(waits.ClassLooking, waitMagnum, looking, "", "")
			w.since = owed
			return w
		}
		w := rowWait(st, n, c)
		note := fmt.Sprintf("magnum's look has not decided #%d", n)
		if !owed.IsZero() {
			note += " since " + when(owed, c.now)
		}
		if why != lookLate {
			note += ": " + why
		}
		w.on.Long = cmp.Or(w.on.Long, w.on.What) + " · " + note
		if w.help != "" {
			w.help += " · " + note
		}
		return w
	}
	return rowWait(st, n, c)
}

// lookLate is lookOwed's why for a look past its polls with magnum's
// daemon ticking.
const lookLate = "late"

// lookOwed is since when magnum's look owes PR st a verdict (the later of
// its stale verdict's decision and the row's last change, the row's last
// change for one still to come), and why "looking at" is no longer true:
// "" while it is (four of magnum's polls since then, OpenVerdict.Stale's
// count, with magnum's daemon ticking), magnum's daemon on an older build
// than the one on disk (its look may predate the verdict it owes), one that
// stopped ticking, else lookLate.
func lookOwed(st PRState, c prClock) (time.Time, string) {
	owed := st.UpdatedAt
	if st.HasOpen {
		owed = later(owed, st.Open.At)
	}
	look := lookPolls * c.poll
	switch {
	case c.now.Sub(owed) > look && st.OldBuild != nil:
		return owed, "magnum's daemon runs an old build (`magnum daemon-restart --drain`)"
	case !st.LastTick.IsZero() && c.now.Sub(st.LastTick) > look:
		return owed, "magnum's daemon has not ticked since " + when(st.LastTick, c.now)
	case c.now.Sub(owed) > look:
		return owed, lookLate
	}
	return owed, ""
}

// lookPolls is how many of magnum's polls its look may owe a verdict
// before "looking at" is no longer true: OpenVerdict.Stale's count.
const lookPolls = 4

// pickupMin is the least a published PR may wait for magnum's poll to find
// it before it needs you (pickupFor).
const pickupMin = 10 * time.Minute

// pickupFor is how long a published PR may wait for magnum's poll to find
// it: lookPolls of its polls, at least pickupMin.
func pickupFor(c prClock) time.Duration { return max(lookPolls*c.poll, pickupMin) }

// when is t as a wait at now says it: its clock today, with its day
// before.
func when(t, now time.Time) string {
	if sameDay(t, now) {
		return clock(t)
	}
	return t.Local().Format("Jan 2 15:04")
}

// rowWait is what open PR #n waits on by magnum's row alone (st), with no
// verdict that tells it: magnum's round under way, magnum's review of the
// head to come (a round you forced on a head magnum reviewed already
// too: `magnum review` queues it as rereview_pending, and magnum's last
// outcome is not what the PR waits on; the review of 94f895e2, P3-4), else
// magnum's outcome at the head (outcomeWait). With fix off, the long form
// and the help line say so, by whom, and that F turns it on.
func rowWait(st PRState, n int, c prClock) prWait { return withFixOff(st, n, rowWaitOf(st, n, c)) }

// offFixRuns reports whether a fixer works on the PR though its fixes are off:
// one you asked for. The factory's at work is one under a lease that has not
// run out (PRState.fixLeased), whatever magnum's daemon does: the row of a
// factory that stopped says "fixing" for good.
func offFixRuns(st PRState) bool {
	switch {
	case !st.Fixing || st.Fix.Phase == engine.FixPhaseReviewing:
		return false
	case st.owned && registry.PRWorkBusy(st.Fix.Phase):
		return st.fixLeased
	}
	return st.DaemonUp
}

// offChangesWait is the wait of PR #n (st) whose reviewer asked for changes
// while fix is off for it (ok false for any other PR): yours, whatever
// magnum's review, its re-review of the fixer's last push, CI, a round under
// way or a daemon that is down says, since no fixer answers the review and
// no review of magnum's lifts it. The words say both, the long
// form who switched the fixes off, and F is the move. The findings magnum
// keeps open there said only "3 findings open", for four days, on a PR whose
// fixes an agent session had switched off. A review its reviewer was asked
// for again waits on them (changesWait). A PR magnum leaves alone never
// gets here (offOf), and one a fix you asked for works on, or waits in line
// for, waits on that (magnumWaitOf). It reads your opt-out alone, never the
// look's last verdict: right after F that still says off, and F would switch
// the fixes off again. What the fixer left you stays: its report, its items
// and its call card, which enter opens.
func offChangesWait(st PRState, n int, c prClock) (prWait, bool) {
	if !st.FixOff || st.Gate == nil ||
		!slices.ContainsFunc(st.Gate.Opinions, func(o store.LatestReview) bool { return o.State == "CHANGES_REQUESTED" }) {
		return prWait{}, false
	}
	w := changesWait(st, func(next string) string { return next }, c)
	if w.class != waits.ClassChanges {
		return prWait{}, false
	}
	asked := w.on.What
	w.on.What, w.on.Short = asked+", and fixes are off", asked+", fixes are off"
	if st.Stalemate { // the row's other wait, which this one stands before
		w.on.What, w.on.Short = w.on.What+"; a thread magnum stopped arguing in is yours too", w.on.Short+", a thread is yours too"
	}
	w.move, w.moveShort = "F turns the fixes on, or "+w.move, "F fixes on"
	if left := fixerWait(st, w); left.report != "" {
		w.report, w.needs, w.calls = left.report, left.needs, left.calls
		switch {
		case left.class == waits.ClassFixerCalls && st.owned: // the factory takes no answer while the fixes are off (fixWorkAskable)
			w.move = "F turns the fixes on, then " + left.move
		case w.calls != nil:
			w.move, w.moveShort = left.move+"; "+w.move, left.moveShort
		}
	}
	w.since = asksSince(st)
	return withFixOff(st, n, w), true
}

// fixingSince is fixingWait since the loop's start.
func fixingSince(st PRState, n int) prWait {
	w := fixingWait(st, n)
	w.since = st.Fix.StartedAt
	return w
}

// asksSince is when the first of the changes requests PR st owes an answer
// to was submitted: one that stands, of a reviewer who was not asked again
// since (changesWait names the same). Zero when none says.
func asksSince(st PRState) time.Time {
	var since time.Time
	for _, o := range st.Gate.Opinions {
		if o.State != "CHANGES_REQUESTED" || o.SubmittedAt == nil ||
			st.Gate.Complete && slices.ContainsFunc(st.Asked, func(a ReviewAsk) bool { return github.SameAccount(a.Who, o.Login) }) {
			continue
		}
		if since.IsZero() || o.SubmittedAt.Before(since) {
			since = *o.SubmittedAt
		}
	}
	return since
}

// withFixOff is wait w of PR #n (st) with fix off named, when it is: on
// its long form and its help line, by whom, with F to turn it on.
func withFixOff(st PRState, n int, w prWait) prWait {
	if st.FixOff {
		note := offWait(engine.OpenOffFixOff, n, "")
		if st.OffBy != nil {
			note = fmt.Sprintf("fix is off for #%d: %s (F turns it on)", n, offSince(st.OffBy))
		}
		w.on.Long = cmp.Or(w.on.Long, w.on.What) + " · " + note
		if w.help != "" {
			w.help += " · " + note
		}
	}
	return w
}

// rowWaitOf is rowWait without its fix off note.
func rowWaitOf(st PRState, n int, c prClock) prWait {
	short := textx.ShortSHA(st.Head)
	switch {
	case st.State == store.PRBaseline || st.State == store.PRIneligible:
		why := staleOff(st)
		return aloneWait(offClass(why), offWait(why, n, st.SkipReason))
	case slices.Contains(store.InFlightStates, st.State):
		w := waitsWait(waits.ClassReviewing, waitMagnum, "magnum reviews "+short+" now", "", "")
		w.since = st.HeadChangedAt
		return w
	case st.ReviewedSHA == "" || st.ReviewedSHA != st.Head,
		st.Forced && (st.State == store.PRQueued || st.State == store.PRRereviewPending):
		return waitsWait(waits.ClassReviewNext, waitMagnum, fmt.Sprintf("review of #%d", n), "", "")
	}
	return outcomeWait(st, n, c)
}

// outcomeWait is what open PR #n waits on after magnum's review of its
// head (st): magnum's outcome there (outcomeOf), never a bare "reviewed",
// with what comes next and whom it waits on. Problems magnum's fixer takes
// wait on magnum (fixerTakes); the others wait on you, which the row's f
// fixes. A head clean on magnum's side waits as nextWait says, on the
// reviewers, CI or you, never on magnum.
func outcomeWait(st PRState, n int, c prClock) prWait {
	what, count, problems := outcomeOf(st)
	since := st.HeadChangedAt
	if st.Review != nil && st.Review.SHA == st.Head && st.Review.At.After(since) {
		since = st.Review.At
	}
	var w prWait
	switch takes, ok := fixerTakes(st, c); {
	case problems && ok:
		w = waitsWait(waits.ClassFixerTakes, waitMagnum, what+" · magnum's fixer takes them"+takes, count, "")
	case problems:
		w = youWait(waits.ClassFindings, what+" · f fixes them", count, "")
		w.move, w.moveShort = "f fixes them", "f"
	default:
		w = nextWait(st, n, what, true, c)
		if w.since.After(since) {
			since = w.since
		}
	}
	w.since = since
	return w
}

// fixerTakes says whether magnum's fixer takes the problems open at PR
// st's head, with when (" when the GitHub budget recovers"; "" for now):
// never with fix off; a fix magnum holds for the PR, when it starts;
// autofix = "open", whose look starts a loop over them; autofix = "own"
// only for lookPolls of magnum's polls after its review of the head, the
// time its loop takes to start (autofix starts one right after a round
// that posted findings, and the loop's row then says it works). Past that
// nothing takes them: a K stopped the loop, or its start was refused.
func fixerTakes(st PRState, c prClock) (string, bool) {
	switch {
	case st.FixOff:
		return "", false
	case st.FixHeld != "":
		return " " + st.FixHeld, true
	case st.Autofix == config.AutofixOpen:
		return "", true
	case st.Autofix == config.AutofixOwn:
		return "", st.Review != nil && st.Review.SHA == st.Head && c.now.Sub(st.Review.At) <= lookPolls*c.poll
	}
	return "", false
}

// outcomeOf is magnum's review of st's head in words: the findings it
// keeps open there by priority, new and earlier ones ("4 findings open at
// a1b2c3d (P1 P2×3)"), only optional ones ("no problems at a1b2c3d, 2
// optional (P3×2)"), the earlier ones all fixed ("all 3 findings fixed at
// a1b2c3d"), magnum's approval or none ("magnum approved a1b2c3d", "no
// findings at a1b2c3d"); a review whose result magnum did not keep says
// what it posted. count is the short form of open findings ("4 findings
// open", "" for none), and problems says a P0 to P2 is open (or, without
// its result, that magnum asked for changes).
func outcomeOf(st PRState) (what, count string, problems bool) {
	short := textx.ShortSHA(st.Head)
	r := st.Review
	if r == nil || r.SHA != st.Head {
		switch st.ReviewEvent {
		case "APPROVED":
			return "magnum approved " + short, "", false
		case "CHANGES_REQUESTED":
			return "magnum asked for changes at " + short, "changes asked", true
		case "COMMENTED":
			return "magnum commented at " + short, "", false
		}
		return "magnum's review of " + short + " (its findings not kept)", "", false
	}
	all, unknown := r.Counts, 0
	if r.OpenCounts != nil {
		for i, n := range r.OpenCounts {
			all[i] += n
		}
	} else {
		unknown = r.Open // earlier findings still open, of priorities the result did not give
	}
	var list []string
	total := unknown
	for i, n := range all {
		total += n
		switch {
		case n == 1:
			list = append(list, fmt.Sprintf("P%d", i))
		case n > 1:
			list = append(list, fmt.Sprintf("P%d×%d", i, n))
		}
	}
	if unknown > 0 {
		list = append(list, fmt.Sprintf("%d earlier", unknown))
	}
	switch {
	case all[0]+all[1]+all[2]+unknown > 0:
		count = plural(total, "finding") + " open"
		return fmt.Sprintf("%s at %s (%s)", count, short, strings.Join(list, " ")), count, true
	case all[3] > 0:
		return fmt.Sprintf("no problems at %s, %d optional (%s)", short, all[3], strings.Join(list, " ")), "", false
	case r.Fixed == 1:
		return "1 finding fixed at " + short, "", false
	case r.Fixed > 1:
		return fmt.Sprintf("all %d findings fixed at %s", r.Fixed, short), "", false
	case st.ReviewEvent == "APPROVED" || r.Event == "APPROVE" || r.Event == "APPROVED":
		return "magnum approved " + short, "", false
	}
	return "no findings at " + short, "", false
}

// nextWait is what a PR clean on magnum's side (clean says so: "nothing
// open at a1b2c3d", "magnum approved a1b2c3d") waits on next: with ci, its
// CI first (failed: you; running, or a required check that has not run:
// CI, until c.settle after the push, when it did not run and is yours to
// start, as the look's rule 11 has it); then GitHub's review gate: approved or no review required, your
// merge as the merge judge has it (mergeWait); changes asked, your answer, or the reviewers who asked for them
// once you asked each again (changesWait); the reviewers asked, with how
// long ago; nobody asked, you to ask one. A gate magnum has not read waits
// on the reviewers. since is the newest ask of the reviewers it waits on.
func nextWait(st PRState, n int, clean string, ci bool, c prClock) prWait {
	with := func(next string) string { return clean + " · " + next }
	if ci && st.CI != nil {
		switch state, name, progress := ciOf(st.CI); state {
		case "failed":
			next := "CI failed"
			if name != "" {
				next += ": " + name
			}
			w := youWait(waits.ClassCIFix, with(next), next, "")
			w.move, w.moveShort = "fix the CI", "fix CI"
			return w
		case "pending":
			next := "CI runs"
			if p := cmp.Or(progress, name); p != "" {
				next += ": " + p
			}
			return waitsWait(waits.ClassCIRuns, waitCI, with(next), next, "")
		case "stale":
			next := "CI of " + textx.ShortSHA(st.Head) + " not read yet"
			return waitsWait(waits.ClassCIUnread, waitCI, with(next), next, "")
		case "missing":
			if c.now.Sub(st.HeadChangedAt) > c.settle { // nothing starts it but you (the look's rule 11 does under autofix = "open")
				next := name + " did not run at " + textx.ShortSHA(st.Head) + ": run its workflow on the PR's branch, or push"
				w := youWait(waits.ClassCIMissing, with(next), name+" did not run", "")
				w.move, w.moveShort = "run its workflow, or push", "run its CI"
				return w
			}
			next := name + " has not run at " + textx.ShortSHA(st.Head)
			return waitsWait(waits.ClassCIStarting, waitCI, with(next), name+" has not run", "")
		}
	}
	g := st.Gate
	switch {
	case g == nil:
		return waitsWait(waits.ClassNoApproval, waitReviewers, with("no approval yet"), "no approval yet", "")
	case g.Decision == "APPROVED":
		if by := opinionsOf(g, "APPROVED"); by != "" {
			return mergeWait(st, n, "approved by "+by+", merge is yours", with, c)
		}
		return mergeWait(st, n, "approved, merge is yours", with, c)
	case g.Decision == "CHANGES_REQUESTED":
		return changesWait(st, with, c)
	case g.Decision == "":
		w := mergeWait(st, n, "no review required, merge is yours", with, c)
		if w.merge {
			w.on.Short = "merge is yours"
		}
		return w
	case len(st.Asked) > 0:
		next, since := askedWords(st.Asked, c.now)
		w := waitsWait(waits.ClassAsked, waitReviewers, with(next), next, "")
		w.since = since
		return w
	}
	w := youWait(waits.ClassNoneAsked, with("no reviewer asked"), "no reviewer asked", "")
	w.move, w.moveShort = "ask a reviewer", "ask one"
	return w
}

// askedWords are the reviewers asked (asked) in words, each with how long
// ago at now when the timeline names the ask ("asked rev-ann 40m ago"),
// and the newest ask (zero when none is dated).
func askedWords(asked []ReviewAsk, now time.Time) (string, time.Time) {
	names := make([]string, len(asked))
	var since time.Time
	for i, a := range asked {
		names[i] = a.Who
		if !a.At.IsZero() {
			names[i] += " " + shortAge(max(now.Sub(a.At), 0)) + " ago"
			since = later(since, a.At)
		}
	}
	return "asked " + andList(names), since
}

// mergeWait is the wait of PR #n whose review gate leaves the merge to you
// (words: "approved by rev-ann, merge is yours"; with puts magnum's side
// before them), as the merge judge has it (PRState.judgeMerge, spec 5.3
// rules 9 and 10): your merge, the move "merge #n on GitHub" (merge: a
// staging deploy may come first), when GitHub allows it or you can merge
// past its block, the words then saying why the block does not hold you;
// otherwise the judge's own wait (blockedMergeWait), never "merge is
// yours".
func mergeWait(st PRState, n int, words string, with func(string) string, c prClock) prWait {
	v := st.judgeMerge(c.now)
	if !v.Class.Yours() {
		w := blockedMergeWait(st, v, with, c)
		w.approved = true // rule 8: a staging deploy comes first whatever the judge says
		return w
	}
	if v.Class == waits.MergePast {
		words += ": " + v.Why
	}
	w := youWait(waits.MergeWaitClass(v, false), with(words), "approved, merge is yours", "")
	w.cause = words
	if v.Class == waits.MergePast { // the block you can merge past is the cause; the move says the merge
		w.cause = v.Why
	}
	w.move, w.moveShort, w.merge, w.approved = fmt.Sprintf("merge #%d on GitHub", n), "merge it", true, true
	w.began, w.beganWhat = st.mergeOnset()
	return w
}

// blockedMergeWait is the wait of a PR whose review gate allows the merge
// while the merge judge's verdict v does not leave it to you (with puts
// magnum's side before the judge's words): a new approval (newApprovalWait),
// a required check that has not passed at the head (on CI), a review
// GitHub still wants (on the reviewers), a conflict with the base (yours),
// a merge state GitHub is still computing or magnum read at another head
// (on magnum, which reads it again in a few minutes), and a merge GitHub
// blocks that magnum cannot tell you can merge past, in the class of its
// cause (waits.MergeWaitClass: a branch behind its base, a draft, a rule
// magnum cannot read): yours, its long form the facts magnum read and
// when, b opening the PR.
func blockedMergeWait(st PRState, v waits.MergeVerdict, with func(string) string, c prClock) prWait {
	switch v.Class {
	case waits.NewApproval:
		return newApprovalWait(st, v, with, c)
	case waits.ChecksOwed:
		return waitsWait(waits.ClassChecksOwed, waitCI, with(v.Why), v.Why, "")
	case waits.NoApproval:
		return waitsWait(waits.ClassReviewWanted, waitReviewers, with(v.Why), v.Why, "")
	case waits.Conflicts:
		w := youWait(waits.ClassConflicts, with(v.Why), v.Why, "")
		w.move, w.moveShort = "resolve the conflicts with the base", "fix conflicts"
		return w
	}
	class := waits.MergeWaitClass(v, false)
	if class == waits.ClassMergeUnread {
		return waitsWait(class, "magnum", with(v.Why), clauseShort(v.Why), v.Long())
	}
	w := youWait(class, with(v.Why), clauseShort(v.Why), v.Long())
	w.cause = cmp.Or(v.Long(), v.Why)
	w.move, w.moveShort = moveOpen.long, moveOpen.short
	return w
}

// newApprovalWait is the wait of a PR whose branch rules want an approval
// after its last push, which no approval is of (waits.NewApproval; v.Login
// approved an older commit): with nobody asked, yours to ask v.Login again;
// else on the reviewers asked, since the newest ask. Either began at the
// first push after the approved commit (waits.NewApprovalOnset).
func newApprovalWait(st PRState, v waits.MergeVerdict, with func(string) string, c prClock) prWait {
	f := st.Merge
	f.Head = st.Head
	var w prWait
	if len(st.Asked) == 0 {
		w = youWait(waits.ClassNewApproval, with(v.Why), clauseShort(v.Why), "")
		w.move, w.moveShort = "ask "+v.Login+" again", "ask again"
	} else {
		next, since := askedWords(st.Asked, c.now)
		w = waitsWait(waits.ClassNewApprovalAsked, waitReviewers, with(v.Why+" · "+next), next, "")
		w.since = since
	}
	w.began, w.beganWhat = waits.NewApprovalOnset(f, v.Login, st.Pushes)
	return w
}

// changesWait is what PR st waits on while GitHub's review gate asks for
// changes (with puts magnum's side before the words). Once you asked each
// reviewer whose latest opinion asks for changes for a review again (in
// st.Asked: GitHub drops a reviewer from the requested reviewers when they
// review, so one listed there was asked after their changes request), in a
// gate GitHub returned whole, it waits on them ("rev-ann asked for changes
// · asked again 40m ago", the age of the newest ask when the timeline names
// it; short "asked rev-ann again"), since that ask. Otherwise it waits on
// your answer: to those not asked again when some were, else to every one
// (a gate cut short may hide a changes request nobody asked again). Logins
// match as accounts (github.SameAccount: in any case, an App's "[bot]"
// kept, as the poll writes both lists), so an App and the user of its name
// are two reviewers; a ghost is never asked again.
func changesWait(st PRState, with func(string) string, c prClock) prWait {
	g := st.Gate
	var again, left []string
	missed := false
	var since time.Time
	for _, o := range g.Opinions {
		if o.State != "CHANGES_REQUESTED" {
			continue
		}
		switch i := slices.IndexFunc(st.Asked, func(a ReviewAsk) bool { return github.SameAccount(a.Who, o.Login) }); {
		case i >= 0:
			again = append(again, o.Login)
			since = later(since, st.Asked[i].At)
		case o.Login != "":
			left, missed = append(left, o.Login), true
		default: // a ghost's: nobody asks it again
			missed = true
		}
	}
	by := opinionsOf(g, "CHANGES_REQUESTED")
	switch {
	case g.Complete && len(again) > 0 && !missed:
		who := andList(again)
		next := who + " asked for changes · asked again"
		if !since.IsZero() {
			next += " " + shortAge(max(c.now.Sub(since), 0)) + " ago"
		}
		w := waitsWait(waits.ClassAskedAgain, waitReviewers, with(next), "asked "+who+" again", "")
		w.since = since
		return w
	case g.Complete && len(again) > 0:
		by = andList(left)
	}
	by = cmp.Or(by, "a reviewer")
	w := youWait(waits.ClassChanges, with(by+" asked for changes"), by+" asked for changes", "")
	w.move, w.moveShort = "answer "+by, "answer them"
	return w
}

// ciOf is CI c's state as a wait reads it: "stale" (the checks are an
// older commit's: the head's are not read yet), "failed" (with the failing
// required check's name, else the first failing check's), "pending" (with
// the running required check's name, else the progress, "25/41"),
// "missing" (a required check that has not run at the head, by name), else
// "passed" or "none".
func ciOf(c *tui.CIInfo) (state, name, progress string) {
	if c.Stale {
		return "stale", "", ""
	}
	for _, r := range c.Required {
		if r.State == store.CheckFailed {
			return "failed", cmp.Or(r.Label, r.Name), ""
		}
	}
	if c.State == "failed" {
		if len(c.Failing) > 0 {
			name = c.Failing[0]
		}
		return "failed", name, ""
	}
	for _, r := range c.Required {
		if r.State == store.CheckPending {
			return "pending", cmp.Or(r.Label, r.Name), ""
		}
	}
	if c.State == "pending" {
		if c.Total > 0 {
			progress = fmt.Sprintf("%d/%d", c.Total-c.Pending, c.Total)
		}
		return "pending", "", progress
	}
	for _, r := range c.Required {
		if r.State == "missing" {
			return "missing", cmp.Or(r.Label, r.Name), ""
		}
	}
	return c.State, "", ""
}

// opinionsOf are the reviewers whose latest opinion in gate g is state, in
// words ("rev-ann and rev-bob"); "" for none.
func opinionsOf(g *store.ReviewGate, state string) string {
	var who []string
	for _, o := range g.Opinions {
		if o.State == state && o.Login != "" {
			who = append(who, o.Login)
		}
	}
	return andList(who)
}

// andList joins items as a sentence does: "a", "a and b", "a, b and c".
func andList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// attentionWait is the wait on you of PR #n that magnum's row (st) says
// needs you: its attention, in magnum's words, since it went up, else its
// stalemate (magnum stopped arguing in a thread), since magnum flagged it;
// with no start when no record says when either began (sinceKept), never
// since the row last changed, which every poll moves. Its move is the
// reason's (reasonMove).
func attentionWait(st PRState, n int) prWait {
	var w prWait
	if st.State == store.PRNeedsAttention {
		msg := cmp.Or(st.AttentionMsg, st.Attention, "needs attention")
		w = fixerWait(st, youWait(waits.ClassAttention, "magnum: "+msg, "magnum: "+firstClause(msg), ""))
		w.since = st.AttentionSince
	} else {
		what := fmt.Sprintf("magnum stopped arguing on #%d: the thread is yours", n)
		w = youWait(waits.ClassStalemate, what, clauseShort(what), "")
		w.since = st.StalemateSince
	}
	w.sinceKept = true
	return reasonWait(st, w)
}

// loopNeedsWait is the wait on you of PR #n whose factory loop held for
// you left you calls or items that magnum's row does not hold yet
// (PRState.loopNeeds): the fixer's, as an attention's (fixerWait), since
// the loop's raise.
func loopNeedsWait(st PRState, n int) prWait {
	what := fmt.Sprintf("the factory's fixer left you what it could not do on #%d", n)
	w := fixerWait(st, youWait(waits.ClassAttention, what, firstClause(what), ""))
	w.since = st.loopNeedsAt
	return reasonWait(st, w)
}

// rowSince is the Since of your own PR st's row that waits as w: w's since,
// else the PR's last activity, else its row's last write, but for a wait
// whose start only its record keeps (prWait.sinceKept), which has none
// without it.
func rowSince(w prWait, st PRState) time.Time {
	if w.sinceKept {
		return w.since
	}
	return cmp.Or(w.since, st.ActivityAt, st.UpdatedAt)
}

// The runes of the fixer's first item a row draws, by its form (100, 140
// and 200 columns): the wide form names the fixer before it.
const (
	fixerItemShort = 32
	fixerItemWhat  = 64
	fixerItemLong  = 120
)

// fixerItemRe is the comment id that starts an entry of the fixer's Needs
// you ("2101 P1 app/a.rb:42: …"), which a row and a card leave out.
var fixerItemRe = regexp.MustCompile(`^\d{1,20}\s+`)

// fixerWait is w, the wait on you of PR st's attention or of its verdict
// that needs you, with what the fix job's attention keeps of the fixer
// (PRState.FixReport, FixNeeds): its report, which e opens, and, when the
// fixer left you items, the first one on the row in its own words without
// its comment id (cut to fit the row's form; the wide form names the fixer
// before it, and " · 1 more" counts the rest), every one on the help line
// and the card's list, and on the card's WAITING FOR who left how many and
// that e opens the report. The decision calls and the other items the
// fixer left you (PRState.Calls, its own words of the loop held for you
// too while magnum's row holds none: loopNeeds) are its call card
// (callCard), whose class and move say which (cardMove): none
// while a fix runs on the PR or waits in line (Fixing, FixHeld: the fixer
// takes them, and the PR waits on it, magnumWaitOf). Any other attention,
// and a fix attention without a report, keep w; its links and since stay,
// and its move without a call card.
func fixerWait(st PRState, w prWait) prWait {
	if st.State != store.PRNeedsAttention && !st.loopNeeds || st.FixReport == "" {
		return w
	}
	w.report = st.FixReport
	fixer := strings.TrimSuffix(filepath.Base(st.FixReport), ".md")
	if !st.Fixing && st.FixHeld == "" {
		if w.calls = callCard(st, fixer); w.calls != nil {
			w.class, w.move, w.moveShort = cardMove(w.calls)
		}
	}
	if len(st.FixNeeds) == 0 {
		return w
	}
	items := make([]string, len(st.FixNeeds))
	for i, e := range st.FixNeeds {
		items[i] = cmp.Or(fixerItemRe.ReplaceAllString(e, ""), e)
	}
	more := ""
	if n := len(items) - 1; n > 0 {
		more = fmt.Sprintf(" · %d more", n)
	}
	look, class := w.on, w.class
	if w.calls == nil {
		w.class = waits.ClassFixerItems
	}
	w.on = tui.WaitsOn{Who: waitsYou, OnYou: true, Short: textx.Clip(items[0], fixerItemShort),
		What: textx.Clip(items[0], fixerItemWhat) + more, Long: fixer + ": " + textx.Clip(items[0], fixerItemLong) + more}
	left := fmt.Sprintf("%s: %s left you %s", waitsYou, fixer, plural(len(items), "item"))
	w.needs, w.help, w.card = items, left+": "+strings.Join(items, " · "), left+": e opens its report"
	if st.heldBeside { // the look's raise beside a held loop's calls (fillOwnedFixer): its items stay the row's words, its lift their step
		w.on, w.help, w.class = look, look.What+": "+attention.LookLift+"; "+w.help, class
	}
	return w
}

// cardMove is the class and the move of call card c: its decision calls
// to answer (enter answers them), else, a card of items alone
// (CardQuestion.Item), the items the fixer left you to read and do, so the
// footer says the fixer left them to you, never "needs of several kinds".
func cardMove(c *tui.QuestionCard) (class waits.Class, move, short string) {
	calls := 0
	for _, q := range c.Questions {
		if q.Item == "" {
			calls++
		}
	}
	switch items := len(c.Questions) - calls; {
	case calls == 1:
		return waits.ClassFixerCalls, "enter answers its call", "enter call"
	case calls > 1:
		return waits.ClassFixerCalls, fmt.Sprintf("enter answers its %d calls", calls), "enter calls"
	case items == 1:
		return waits.ClassFixerItems, "enter shows the item it left you", "enter item"
	}
	return waits.ClassFixerItems, fmt.Sprintf("enter shows the %d items it left you", len(c.Questions)), "enter items"
}

// waitsWait is a wait of class c on others: who, and what in its three
// forms.
func waitsWait(c waits.Class, who, what, short, long string) prWait {
	return prWait{class: c, group: tui.GroupWaits, mark: tui.MarkWaits, on: tui.WaitsOn{Who: who, What: what, Short: short, Long: long}}
}

// youWait is a wait of class c on you: what in its three forms.
func youWait(c waits.Class, what, short, long string) prWait {
	return prWait{class: c, group: tui.GroupNeedsYou, mark: tui.MarkNeedsYou,
		on: tui.WaitsOn{Who: waitsYou, What: what, Short: short, Long: long, OnYou: true}}
}

// aloneWait is a wait of class c that magnum leaves alone (a class
// waits.Info says is LeftAlone: muted, a draft, a head in a fork, not
// watched, open before magnum's first sync, not reviewed), what saying
// why: LEFT ALONE, waiting on nobody, asking nothing of you, so its blocker
// names no one (no "you:", spec rule 3).
func aloneWait(c waits.Class, what string) prWait {
	return prWait{class: c, group: tui.GroupYours, mark: tui.MarkWaits, on: tui.WaitsOn{What: what, Short: clauseShort(what)}}
}

// blockerWords is blocker w as a help line or a card says it, with what
// for its words: "who: what", or what alone for a blocker that names no
// one (a PR magnum's look leaves alone).
func blockerWords(w tui.WaitsOn, what string) string {
	if w.Who == "" {
		return what
	}
	return w.Who + ": " + what
}

// fixingWait is the fix loop at work on PR #n (st.Fix: magnum's, or the
// factory's of a PR it fixes): an agent at work, the moving mark; one whose
// settle confirms the push while GitHub does not answer says so ("magnum
// fixes #4530, confirming the push of e6c1f37 (GitHub does not answer)"),
// and the factory's loop says the states only it has after its cycle
// ("magnum fixes #4530 (cycle 2 of 5, local review)", "…, pushing)", "…,
// waits in line)": factoryread.PhaseDoing). A loop that pushed and waits on
// magnum's re-review of its push waits on magnum, its fixer resting
// (rereviewWait). The factory's loop that has sent no turn yet waits to
// start (startingWait): no agent works. Its class names who acts: magnum's
// fixer, or the factory's on a PR it fixes (st.owned).
func fixingWait(st PRState, n int) prWait {
	if st.Fix.Phase == engine.FixPhaseReviewing {
		return rereviewWait(st, n)
	}
	if st.Fix.Starting {
		return startingWait(st, n)
	}
	what := fmt.Sprintf("magnum fixes #%d", n)
	doing := factoryread.StateDoing(st.Fix)
	switch {
	case st.Fix.Confirm != nil:
		what += ", " + st.Fix.Confirming()
	case st.Fix.Cycle > 0 && doing != "":
		what += fmt.Sprintf(" (cycle %d of %d, %s)", st.Fix.Cycle, st.Fix.Cap, doing)
	case st.Fix.Cycle > 0:
		what += fmt.Sprintf(" (cycle %d of %d)", st.Fix.Cycle, st.Fix.Cap)
	}
	what += carriedWaits(st) // fix_reversal.go: the calls the loop carries while it runs
	what += FixItemsLeft(st.Open, st.HasOpen && !st.Stale)
	class := waits.ClassFixing
	if st.owned {
		class = waits.ClassFactoryFixing
	}
	w := waitsWait(class, "agent", what, clauseShort(what), "")
	w.mark = tui.MarkWorking
	return w
}

// startingWait is the factory's fix loop on PR #n that has sent no turn
// yet (st.Fix.Starting): it waits on the factory, with why ("the fix loop
// of #4530 is starting, cycle 1 of 3: its checkout is not free yet"),
// never as an agent at work.
func startingWait(st PRState, n int) prWait {
	what := fmt.Sprintf("the fix loop of #%d is %s", n, fixwork.StartingCycle(st.Fix.StartWait, st.Fix.Cycle, st.Fix.Cap))
	return waitsWait(waits.ClassFixStarting, "factory", what, clauseShort(what), "")
}

// rereviewWait is the fix loop on PR #n (magnum's, or the factory's of a PR
// it fixes) in phase reviewing: it pushed st.Fix.Head and waits on magnum's
// re-review of it, so it waits on magnum, never on an agent (its fixer rests
// until the review ends, and the loop goes on by itself after it). The words
// lead with the review, whose first clause the narrow column keeps
// (clauseShort): "magnum re-reviews #4530 at b2c3d4e (fix cycle 1 of 5)"
// with the moving mark while magnum's round of it runs (rereviewRuns);
// without the mark, the review waits to start with the reason magnum's row
// tells ("magnum re-reviews #4530 at b2c3d4e next: magnum reviews a1b2c3d
// first (…)", the round of another head; "…: its round waits to start
// (…)", queued; "…: magnum's reviews are paused (…)"), and once magnum
// reviewed the head, the loop reads its review next ("magnum re-reviewed
// #4530 at b2c3d4e: the fix loop goes on at its next turn (…)").
func rereviewWait(st PRState, n int) prWait {
	at := textx.ShortSHA(rereviewAt(st))
	cycle := ""
	if st.Fix.Cycle > 0 {
		cycle = fmt.Sprintf(" (fix cycle %d of %d)", st.Fix.Cycle, st.Fix.Cap)
	}
	what := fmt.Sprintf("magnum re-reviews #%d at %s", n, at)
	switch {
	case rereviewRuns(st):
		w := waitsWait(waits.ClassRereview, waitMagnum, what+cycle+carriedWaits(st), clauseShort(what+cycle), "")
		w.mark = tui.MarkWorking
		return w
	case slices.Contains(store.InFlightStates, st.State):
		what += " next: magnum reviews " + textx.ShortSHA(st.Head) + " first"
	case st.State == store.PRQueued || st.State == store.PRRereviewPending:
		what += " next: its round waits to start"
	case st.State == store.PRPaused:
		what += " next: magnum's reviews are paused"
	case st.ReviewedSHA == rereviewAt(st):
		what = fmt.Sprintf("magnum re-reviewed #%d at %s: the fix loop goes on at its next turn", n, at)
	default:
		what += " next: its round waits to start"
	}
	return waitsWait(waits.ClassRereview, waitMagnum, what+cycle+carriedWaits(st), clauseShort(what+cycle), "")
}

// FixItemsLeft says, after the words of a fix loop at work on a PR whose
// look's verdict is v (fresh: it tells the PR's state now), what its fixers
// work and what a final cycle of an earlier loop left you (DECISIONS "The
// factory resolves people's reviews"): "; 6 items for its fixer, 1 left to
// you", from the verdict's open items and needs; "" while nothing is left
// to you, or the verdict is no loop's.
func FixItemsLeft(v fixwork.OpenVerdict, fresh bool) string {
	if !fresh || v.Verdict != fixwork.OpenFixing || len(v.Needs) == 0 {
		return ""
	}
	return fmt.Sprintf("; %s for its fixer, %d left to you", textx.Count(max(v.Open-len(v.Needs), 0), "item", "items"), len(v.Needs))
}

// carriedWaits says, after the words of PR st's fix loop at work, the calls
// the loop carries while it runs ("; 1 call waits for you": a reversal it
// goes on beside, fix_reversal.go, or the calls of its earlier cycles),
// counted by their threads, and the local review's findings it carries,
// which have no thread (what a held loop left beside a person's review,
// fix_open_left.go: "; 1 call and 1 finding wait for you"); "" for none.
func carriedWaits(st PRState) string {
	threads, findings := map[string]bool{}, map[string]bool{}
	for _, c := range st.Fix.Carried {
		for _, entry := range c.NeedsYou {
			if f, ok := fixwork.ReadLocalEntry(entry); ok {
				findings[f.ID] = true
			} else if n, ok := fixwork.ReadNeedsYouEntry(entry); ok && n.ID != "" {
				threads[n.ID] = true
			}
		}
	}
	var parts []string
	if len(threads) > 0 {
		parts = append(parts, textx.Count(len(threads), "call", "calls"))
	}
	if len(findings) > 0 {
		parts = append(parts, textx.Count(len(findings), "finding", "findings"))
	}
	if len(parts) == 0 {
		return ""
	}
	return "; " + strings.Join(parts, " and ") + " " + textx.Plural(len(threads)+len(findings), "waits", "wait") + " for you"
}

// rereviewAt is the head PR st's fix loop waits on magnum's re-review of:
// the loop's (st.Fix.Head), magnum's row's head when the loop names none.
func rereviewAt(st PRState) string { return cmp.Or(st.Fix.Head, st.Head) }

// rereviewRuns reports whether magnum's round of the re-review PR st's fix
// loop waits on runs now: its row is in a round (claiming, reviewing or
// verifying) at the loop's head.
func rereviewRuns(st PRState) bool {
	return slices.Contains(store.InFlightStates, st.State) && st.Head == rereviewAt(st)
}

// startFailWait is the wait on you of open PR #n (st) whose factory loop
// failed to start fixwork.StartFailsOnYou times in a row for one class at
// its head (st.StartFail, fix_start_trouble.go): in NEEDS YOU, its blocker
// the count and the class, its long form and card the run in words (since
// when, the error's first line, autofix's next try: the backoff goes on),
// since the run's first failure; its move the factory's pick
// (startFailOptions: D recreates the copy's databases for a reset of them
// that failed, else f retries now), and its card your moves with their keys
// and the pick (options). Your stop's hold of autofix off the run's head
// (st.StopHold) takes the next try's place in the words. While autofix's
// own claim of the loop runs (st.Fixing: queued, claiming), the factory
// refuses D and your fix waits for that claim, so the move is the pick
// after it (moveShort "wait") and the card's first option says so
// (startFailClaimRuns); recreateDBs offers no D then.
func startFailWait(st PRState, n int, c prClock) prWait {
	f := st.StartFail
	what := fmt.Sprintf("fix of #%d failed to start %s in a row (%s)", n, textx.Count(f.Run, "time", "times"), f.Cause)
	long := f.OnYouWords(c.now, st.StopHold)
	w := youWait(waits.ClassFixStartFails, what, startFailsShort, long)
	w.card, w.since = long, f.Since
	if st.Fixing {
		w.options = append(w.options, startFailClaimRuns)
	}
	opts, pick := startFailOptions(f.Cause)
	for _, o := range opts {
		w.options = append(w.options, fmt.Sprintf("(%d) %s %s", o.n, o.key, o.what))
		if o.n == pick {
			w.move, w.moveShort = o.key+" "+o.does, o.key
		}
	}
	if st.Fixing {
		w.move, w.moveShort = w.move+" after the claim autofix runs now", "wait"
	}
	w.options = append(w.options, fmt.Sprintf("the factory picks (%d): %s", pick, startFailPickWhy(f.Cause)))
	return w
}

// startFailClaimRuns is the first option on the card of failed starts that
// wait on you while autofix's own claim of the loop runs (startFailWait).
const startFailClaimRuns = "autofix's claim runs now: f and D wait until it ends, F and K act at once"

// heldFixWait is PR #n that needs your attention, or where magnum stopped
// arguing, while the fix asked of it waits in line (st.FixHeld: magnum's
// held fix, in engine.HeldFixStarts' words, or the factory's first cycle in
// line, factoryread.FixLoop.Starts'): it waits on the fixer, which takes it
// then, not on you ("magnum's fixer takes #4530 after the restart"). The
// factory queues a fix as it posts the replies of your calls, so without
// this the PR's call card would come back in NEEDS YOU until the loop
// starts.
func heldFixWait(st PRState, n int) prWait {
	what := fmt.Sprintf("magnum's fixer takes #%d %s", n, st.FixHeld)
	return waitsWait(waits.ClassFixHeld, waitMagnum, what, fmt.Sprintf("magnum's fixer takes #%d", n), "")
}

// reopenMove is your move on a task whose PR closed without a merge.
const reopenMove = "reopen it, or x drops the task"

// verdictWait is the wait of a PR whose verdict st.Open tells its state.
// An idle approved one is your merge in the verdict's words while they say
// the merge is yours and the merge judge agrees (PRState.judgeMerge);
// otherwise, and when no person approved it, it waits as nextWait says,
// once magnum read GitHub's review gate: on the merge as the judge has it,
// on the reviewers asked, else on you to ask one. One that needs you gives the move of its
// reason (reasonMove), and the class of its needs (needsClass).
func verdictWait(st PRState, n int, c prClock) prWait {
	o := st.Open
	short := clauseShort(o.Why)
	switch o.Verdict {
	case engine.OpenFixing:
		return fixingWait(st, n)
	case engine.OpenNeedsYou:
		w := youWait(needsClass(o.Needs), o.Why, short, "")
		for _, need := range o.Needs {
			if need.URL != "" {
				w.links = append(w.links, need.URL)
			}
		}
		return reasonWait(st, fixerWait(st, w))
	case engine.OpenIdle:
		// the look's words of the merge stand only while the merge judge
		// agrees: a later read rebuilds them (nextWait), never an old "merge is yours"
		if v := st.judgeMerge(c.now); st.Approved && v.Class.Yours() && strings.Contains(o.Why, "merge is yours") {
			w := youWait(waits.MergeWaitClass(v, false), o.Why, short, "")
			if _, merge, ok := strings.Cut(o.Why, " · "); ok { // the merge's words, without magnum's side
				w.cause = merge
				w.on.Short = firstClause(merge) // what is yours, as mergeWait's: "approved, merge is yours"
			}
			if v.Class == waits.MergePast { // the block you can merge past is the cause; the move says the merge
				w.cause = v.Why
			}
			w.move, w.moveShort, w.merge, w.approved = fmt.Sprintf("merge #%d on GitHub", n), "merge it", true, true
			w.began, w.beganWhat = st.mergeOnset()
			if len(o.Optional) > 0 { // the optional calls magnum's fixer left you, seen at the merge
				w.move += " · " + engine.OptionalCallsWords(o.Optional)
				w.links = append(w.links, o.Optional...)
			}
			return w
		}
		if st.Gate == nil {
			return waitsWait(waits.ClassNoApproval, waitReviewers, o.Why, short, "")
		}
		clean, _, _ := strings.Cut(o.Why, " · ")
		return nextWait(st, n, clean, false, c)
	case engine.OpenOff:
		return aloneWait(offClass(o.Off), offWait(o.Off, n, st.SkipReason))
	case engine.OpenWaits:
		who, class := "magnum", waits.ClassLookWaits
		switch {
		case strings.HasPrefix(o.Why, "CI "):
			who, class = waitCI, waits.ClassCIRuns
		case strings.HasPrefix(o.Why, "settling"):
			who, class = waitReviewers, waits.ClassSettling
		}
		return waitsWait(class, who, o.Why, short, "")
	}
	looking := fmt.Sprintf("looking at #%d", n) // unknown, or a verdict this build does not know
	return waitsWait(waits.ClassLooking, "magnum", looking, "", looking+": "+o.Why)
}

// needsClass is the class of a verdict that needs you for needs: the class
// of their reason when they all ask the same step (reasonClass's, and a
// conflict with the base), else a verdict that needs you (mixed needs, a
// remark, a refused start, or none).
func needsClass(needs []fixwork.OpenNeed) waits.Class {
	class := waits.Class("")
	for _, n := range needs {
		c := needClassOf(n.Reason)
		if class != "" && c != class {
			return waits.ClassVerdictYou
		}
		class = c
	}
	return cmp.Or(class, waits.ClassVerdictYou)
}

// needClassOf is the class of a need of reason.
func needClassOf(reason fixwork.NeedReason) waits.Class {
	switch reason {
	case fixwork.ReasonCIMissing:
		return waits.ClassCIMissing
	case fixwork.ReasonCIYours:
		return waits.ClassCIYours
	case fixwork.ReasonCIFix:
		return waits.ClassCIFix
	case fixwork.ReasonThread:
		return waits.ClassThreads
	case fixwork.ReasonReply:
		return waits.ClassReply
	case fixwork.ReasonNoReview:
		return waits.ClassReviewOwed
	case fixwork.ReasonMagnumLate:
		return waits.ClassReviewLate
	case fixwork.ReasonFindings:
		return waits.ClassFindings
	case fixwork.ReasonLoopsUsed, fixwork.ReasonLoopsUsedCI:
		return waits.ClassLoopsUsed
	case fixwork.ReasonConflict:
		return waits.ClassConflicts
	}
	return waits.ClassVerdictYou
}

// staleOff is why magnum's look leaves PR st alone as its row says it,
// without a fresh verdict to read: your mute first, as the look puts it
// (a mute stops every automatic round), then a PR from before magnum's
// first sync, else a PR magnum does not review.
func staleOff(st PRState) string {
	switch {
	case st.Muted:
		return engine.OpenOffMuted
	case st.State == store.PRBaseline:
		return engine.OpenOffBaseline
	}
	return engine.OpenOffIneligible
}

// offClass is the class of a PR magnum's look leaves alone for why
// (OpenVerdict.Off): left alone, each with its own words (fix off is no
// such reason: magnum still reviews the PR).
func offClass(why string) waits.Class {
	switch why {
	case engine.OpenOffMuted:
		return waits.ClassMuted
	case engine.OpenOffDraft:
		return waits.ClassDraft
	case engine.OpenOffFork:
		return waits.ClassFork
	case engine.OpenOffIncludeOwn:
		return waits.ClassNotWatched
	case engine.OpenOffBaseline:
		return waits.ClassBaseline
	}
	return waits.ClassNotReviewed
}

// offWait is why magnum's look leaves PR #n alone (OpenVerdict.Off): fix
// off, with its move (the row's F turns fix on); any other reason (a row
// LEFT ALONE) as a plain fact that asks nothing of you, a PR magnum does
// not review with skip, magnum's own words for why (PRState.SkipReason: the
// watch rule that skips it, or the Codex flag that holds it).
func offWait(off string, n int, skip string) string {
	switch off {
	case engine.OpenOffFixOff:
		return fmt.Sprintf("fix is off for #%d (F turns it on)", n)
	case engine.OpenOffDraft:
		return fmt.Sprintf("#%d is a draft: magnum looks at it once it is ready", n)
	case engine.OpenOffFork:
		return fmt.Sprintf("#%d's head is in a fork: magnum fixes nothing there", n)
	case engine.OpenOffIncludeOwn:
		return fmt.Sprintf("#%d is left out: its watch skips your own PRs (include_own)", n)
	case engine.OpenOffMuted:
		return fmt.Sprintf("#%d is muted", n)
	case engine.OpenOffBaseline:
		return fmt.Sprintf("#%d is from before magnum: it was open before magnum first synced the repository", n)
	}
	if skip = textx.Clip(oneLine(skip), 200); skip != "" {
		return fmt.Sprintf("magnum does not review #%d: %s", n, skip)
	}
	return fmt.Sprintf("magnum does not review #%d", n)
}

// firstClause is s up to its first clause's end (": ", "; ", " · " or "
// ("), s when it has one clause.
func firstClause(s string) string {
	end := len(s)
	for _, sep := range []string{": ", "; ", " · ", " ("} {
		if i := strings.Index(s, sep); i > 0 && i < end {
			end = i
		}
	}
	return s[:end]
}

// clauseShort is s's first clause as a blocker's Short: "" when s has only
// one, so the blocker keeps its What.
func clauseShort(s string) string {
	if c := firstClause(s); c != s {
		return c
	}
	return ""
}

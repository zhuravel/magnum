package factory

// Your own open PRs on home: from magnum's registry (Magnum.OwnPRs, read
// once per frame), one row each, whether the factory wrote them or you
// did. A PR a task that is not done or stopped has stays that task's row.
// A row says what a published task's row says of its PR (magnumWait), and
// that decides its group, as for a task's: a PR whose verdict needs you,
// whose findings no loop takes, that waits on your merge, or that needs
// your attention or where magnum stopped arguing (whatever its verdict
// says, and without one) is in NEEDS YOU; one that waits on others (its
// reviewers, CI, magnum, a fix loop at work) in WAITS ON OTHERS; one
// magnum's look leaves alone (a baseline, a mute), or without a verdict
// one magnum does not review, is drawn dim with why in a group of its own
// (tui.GroupYours, LEFT ALONE, where a task's PR in that state sits too),
// oldest first, and asks nothing. Fix off is no reason to leave a PR
// alone: magnum still reviews it. The rows are read
// only: f, F, K and o on them, as on a task's row with a PR (screenPR), run
// the board's own code, as the board's keys do. A PR the factory fixes
// shows the factory's loop, your opt-out of its fixes and its held merge
// (fillFactoryFixes), and its f, F, K and P go to the factory daemon (the
// CLI's fix route, cli/fix_route.go); o still opens magnum's pane.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// The blocker line of your PRs that could not be read, short and long.
const ownUnread = "your PRs not read"

// ownRows are the rows and cards of your own open PRs that magnum's
// registry lists (m.OwnPRs) and no task of the screen's has, and the
// decisions they owe you (a call of a call card each, as a question
// counts); an error is why they could not be read (none are drawn then).
func (s *screen) ownRows(m Magnum) ([]tui.FactoryRow, map[int64]tui.FactoryCards, int, error) {
	if m == nil {
		return nil, nil, 0, nil
	}
	prs, err := m.OwnPRs(s.ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	tasks := s.taskPRs()
	var rows []tui.FactoryRow
	cards := map[int64]tui.FactoryCards{}
	decisions := 0
	for _, st := range prs {
		s.noteBuild(st)
		if st.ID <= 0 || tasks[prKey(st.Ref)] {
			continue
		}
		row, c := s.ownRow(st)
		rows = append(rows, row)
		cards[row.ID] = c
		if c.Question != nil && row.Group == tui.GroupNeedsYou {
			decisions += len(c.Question.Questions)
		}
	}
	return rows, cards, decisions, nil
}

// taskPRs are the PRs the tasks carry (carriesPR, by prKey): their rows
// say what the PRs wait on, so your PRs' rows leave them out.
func (s *screen) taskPRs() map[string]bool {
	out := carriedPRs(s.tasks)
	for _, v := range s.views {
		if ref := prRef(v); carriesPR(v.t, ref) {
			out[prKey(ref)] = true
		}
	}
	return out
}

// carriesPR reports whether task t carries its PR ref: a PR number, and a
// task neither done nor stopped (a failed one too: its row shows the PR and
// what it waits on). The screen's rows (taskPRs), the staging QA of your
// own PRs (ownQAPRs) and what of it waits on you (ownQANeeds) ask it alone,
// so a PR the screen shows under a task is never walked or counted as
// yours.
func carriesPR(t registry.Task, ref PRRef) bool {
	return ref.Number > 0 && t.State != registry.TaskDone && t.State != registry.TaskStopped
}

// carriedPRs are the PRs tasks carry (carriesPR), by prKey.
func carriedPRs(tasks []registry.Task) map[string]bool {
	out := map[string]bool{}
	for _, t := range tasks {
		if ref := (PRRef{Repo: t.Repo, Number: t.PRNumber}); carriesPR(t, ref) {
			out[prKey(ref)] = true
		}
	}
	return out
}

// prKey is r as a key that ignores the case of the repository's name.
func prKey(r PRRef) string { return fmt.Sprintf("%s#%d", strings.ToLower(r.Repo), r.Number) }

// ownRow is your own PR st's row on home and its card (for b: its page),
// with its CI, FINDINGS and APPR cells, waiting since its wait began (the
// verdict's Since, a loop's start, an attention's raise or a stalemate's
// flag: attentionWait), else since
// its last activity on GitHub, never magnum's last write of its row. It
// is magnumWait's wait, as a published task's row says it: in NEEDS YOU
// when it is on you, in WAITS ON OTHERS when it waits on others, and dim
// in LEFT ALONE when magnum's look leaves it alone or magnum does not
// review it (offOf: a baseline, include_own = false, a mute; fix off is not
// that, magnum still reviews it). An attention or a stalemate needs you
// whatever the verdict says (a verdict decided before it is stale), unless
// a loop works on the PR or a fix waits in line for it (heldFixWait: the
// fixer takes it). Its move is the one its wait gives: your merge, your
// answer, the call card of the fixer's calls (enter), or else the move of
// the reason magnum's look gave (reasonMove), "b opens it" when nothing
// says. A wait on your merge says a staging deploy first where magnum's
// records of the PR say it needs one, and it waits on others while a
// deploy of its head runs (deployWait), and the row and card show where the
// PR stands on each staging env as the review daemon last told it
// (PRState.Stagings), with the factory's staging QA of the PR in them and
// on its card's STAGING QA lines, as a published task's row shows it
// (ownQARead); QA that waits on you puts it in NEEDS YOU (ownQAWait),
// whatever magnum's look says of it. Its cards are its PR's card (Task) and, while it
// needs you for them, the call card of the decision calls its fixer left
// you (Question, fixerWait).
func (s *screen) ownRow(st PRState) (tui.FactoryRow, tui.FactoryCards) {
	n, c := st.Ref.Number, s.clock()
	w := magnumWait(st, n, c)
	off := offOf(st, c)
	if (st.State == store.PRNeedsAttention || st.Stalemate) && !st.Fixing && st.FixHeld == "" && w.group != tui.GroupNeedsYou {
		w = attentionWait(st, n)
	}
	w = deployWait(w, st, st.Files, engine.StagingStatusesOf(st.Stagings))
	qa := ownQARead(s.cfg, s.l, st.Ref) // staging_qa_own_view.go: the factory's staging QA of the PR
	if on := ownQAOnYou(s.cfg, st.Ref, qa); len(on) > 0 && w.group != tui.GroupNeedsYou {
		w, off = ownQAWait(w, on), ""
	}
	key := s.ownKey(st.Ref)
	row := tui.FactoryRow{ID: -st.ID, Key: key, GitHub: fmt.Sprintf("#%d", n), Repo: st.Ref.Repo, Title: st.Title,
		WaitsOn: []tui.WaitsOn{w.on}, Since: rowSince(w, st), Group: tui.GroupYours, Mark: tui.MarkWaits}
	cellsOf(st).fill(&row)
	trackers := s.cfg.TrackersFor(st.Ref.Repo)
	row.Jira, _ = config.Issue(st.Title, trackers)
	row.PR, row.Stagings, row.DeployFirst = screenPR(st, c), withStagingQA(recordCells(st), s.cfg, st.Ref.Repo, qa), w.deploy
	row.Began, row.BeganWhat = w.began, w.beganWhat // the onset of the wait (spec 5.4)
	row.Lane = ownLane(st, w)
	switch {
	case off != "" || w.group == tui.GroupYours: // magnum leaves it alone: it asks nothing
	case w.group == tui.GroupNeedsYou:
		row.Group, row.Mark = tui.GroupNeedsYou, tui.MarkNeedsYou
		row.Move, row.MoveShort = cmp.Or(w.move, moveOpen.long), cmp.Or(w.moveShort, moveOpen.short)
	default: // it waits on others, as a published task's row that says the same
		row.Group, row.Mark = tui.GroupWaits, w.mark
	}
	row.Help = cmp.Or(w.help, blockerWords(w.on, cmp.Or(w.on.Long, w.on.What)))
	whyOf(&row, w.class, w.cause, s.now)
	mutedWhy(&row, w)
	card := tui.TaskCard{Key: key, Title: st.Title, Repo: st.Ref.Repo, PR: fmt.Sprintf("#%d", n), PRURL: cmp.Or(st.URL, githubPR(st.Ref)),
		WaitingFor: cmp.Or(w.card, blockerWords(w.on, w.on.What)), Links: w.links, FixNeeds: w.needs, Options: w.options, FixReport: w.report,
		PRInfo: cardPR(st, c), Stagings: row.Stagings, StagingUnread: w.unread, StagingQA: stagingQALines(s.cfg, st.Ref.Repo, qa)}
	card.Issue, card.IssueURL = config.Issue(st.Title, trackers)
	cards := tui.FactoryCards{Task: card}
	if w.calls != nil && row.Group == tui.GroupNeedsYou {
		q := *w.calls
		q.TaskKey = key
		cards.Question = &q
	}
	return row, cards
}

// ownLane is the lane of your own PR st's wait w (tui.FactoryRow.Lane):
// "qa" for the factory's staging QA of it, "fix" for what the factory's
// fixer left you on a PR it fixes (its report), "" for magnum's review
// daemon's.
func ownLane(st PRState, w prWait) string {
	switch {
	case w.class == waits.ClassStagingQA:
		return "qa"
	case st.owned && w.report != "":
		return "fix"
	}
	return ""
}

// screenPR is open PR st as a row's f, F, K and o act on it at c, your
// PR's or a task's: its reference, whether a fix loop runs on it (magnum's,
// or the factory's of a PR it fixes), whether that loop waits on magnum's
// re-review of its push and magnum's round of it runs (rereviewRuns), fix
// off (the factory's opt-out for such a PR), the attention the factory's
// loop kept for you that magnum's row does not hold (d lifts it), why
// magnum's look leaves it alone (offOf), whether magnum's open of it
// restores it in a slot (never for a PR the factory fixes: openFacts), and
// whether D recreates its fix copy's databases (recreateDBs).
func screenPR(st PRState, c prClock) *tui.FactoryPR {
	if !st.Found || st.GHState != store.GHOpen {
		return nil
	}
	fresh := st.HasOpen && !st.Stale
	rereview := st.Fixing && st.Fix.Phase == engine.FixPhaseReviewing
	return &tui.FactoryPR{Ref: fmt.Sprintf("%s#%d", st.Ref.Repo, st.Ref.Number), FixOff: st.FixOff, KeptAttention: st.KeptAttention, Off: offOf(st, c),
		Fixing: st.Fixing || fresh && st.Open.Verdict == engine.OpenFixing, Rereview: rereview, ReviewRuns: rereview && rereviewRuns(st),
		Restores: st.OpenRestores, Hold: st.OpenHold, RecreateDBs: recreateDBs(st)}
}

// recreateDBs reports whether failed starts of PR st's fix that wait on you
// are of the reset class, for which D recreates the fix copy's databases
// (fix_recreate.go): the moves of the row say it (startFailWait). While a
// claim of the loop runs (st.Fixing) the factory refuses it, so the row
// offers no D then.
func recreateDBs(st PRState) bool {
	return !st.FixOff && !st.Fixing && st.StartFail.OnYou(st.Head) && st.StartFail.Cause == startCauseResetDB
}

// offOf is why magnum's look leaves PR st alone at c, as its row says it:
// its fresh verdict's off, or without one a PR magnum does not review (a
// mute, whatever the row's state, as the look puts it first; a baseline, a
// watch rule or a Codex flag: staleOff); "" while a loop works on it, it
// needs your attention or magnum stopped arguing there, for fix off (magnum
// still reviews the PR, and its row says what it waits on), and when the
// look covers it. A mute keeps a reviewed PR's state, and autofix starts no
// loop on it, so its findings never read as the fixer's (the review of
// fd93cae8, P3-5). A mute that is the only reason (mutedOnly) leaves the
// PR alone only while it holds (mutedOff: no round you forced, no fix you
// asked for held; a PR ineligible for the mute stays alone with either,
// since neither runs there: a forced round never leaves a PR so, and a fix
// held there was asked at an older head, which its start drops) and your
// merge does not wait on the PR (mutedMerge): a mute hides magnum's own
// work, never what you asked of it or your merge (the reviews of 378e6cf0,
// P2-1 and P3-6, and of 94f895e2, P2-1).
func offOf(st PRState, c prClock) string {
	fresh := st.HasOpen && !st.Stale
	switch {
	case st.Fixing, st.State == store.PRNeedsAttention, st.Stalemate:
		return ""
	case mutedOnly(st) && !mutedOff(st) && st.State != store.PRIneligible:
		return "" // a round you forced, a fix you asked for: magnum's row says the work
	case mutedOff(st) && mutedMerge(st, c):
		return "" // your merge (mutedWait)
	case fresh && st.Open.Verdict == engine.OpenOff && st.Open.Off != engine.OpenOffFixOff:
		return offWait(st.Open.Off, st.Ref.Number, st.SkipReason)
	case !fresh && (st.Muted || st.State == store.PRIneligible || st.State == store.PRBaseline):
		return offWait(staleOff(st), st.Ref.Number, st.SkipReason)
	}
	return ""
}

// mutedOnly reports whether your mute is why magnum's look leaves PR st
// alone: its fresh verdict's off says the mute, or without one the PR is
// muted; and its row's state leaves it alone for nothing else: never a
// baseline, and ineligible only for the mute (eligibility.ReasonMuted: a
// push after the mute, or a mute while a round waited, leaves it so; the
// review of 94f895e2, P2-1), never for `magnum ignore`, which hides it on
// purpose, nor for a watch rule or a Codex flag.
func mutedOnly(st PRState) bool {
	switch {
	case st.HasOpen && !st.Stale:
		if st.Open.Verdict != engine.OpenOff || st.Open.Off != engine.OpenOffMuted {
			return false
		}
	case !st.Muted:
		return false
	}
	switch st.State {
	case store.PRBaseline:
		return false
	case store.PRIneligible:
		return st.SkipReason == eligibility.ReasonMuted
	}
	return true
}

// mutedOff reports whether your mute holds PR st (mutedOnly: the row's
// mute, or a fresh verdict's, which a change of the mute makes stale), as
// magnum's wait reads a mute (Muted && !Forced): no round you forced is
// queued or runs on it (`magnum review`, which a mute does not stop), and
// no fix you asked for is held for it (`magnum fix` held for the GitHub
// budget starts when the budget recovers, whatever the mute; an autofix
// held before the mute reads as none, fillMagnumFix).
func mutedOff(st PRState) bool { return mutedOnly(st) && !st.Forced && st.FixHeld == "" }

// mutedMerge reports whether muted PR st waits on your merge at c, as
// mutedWait judges it.
func mutedMerge(st PRState, c prClock) bool { return mutedWait(st, st.Ref.Number, c).merge }

// mutedWait is the wait of PR #n your mute holds (mutedOff), its merge
// judged without the review magnum will not do: a round under way says it
// (rowWait), magnum's outcome at a head it reviewed stands for magnum's
// side (outcomeWait), and at a head it did not review (a push after the
// mute) the mute does ("#4671 is muted"); then what nextWait says: CI,
// GitHub's review gate and the merge judge, so the merge that is yours
// says it. Fix off is named, as rowWait names it. magnumWaitOf draws it for
// a PR your mute holds that offOf leaves to you (no loop, attention or
// stalemate on it: your merge), the mute on its why's not automatic line
// (mutedWhy).
func mutedWait(st PRState, n int, c prClock) prWait {
	switch {
	case slices.Contains(store.InFlightStates, st.State):
		return rowWait(st, n, c)
	case st.ReviewedSHA != "" && st.ReviewedSHA == st.Head:
		return withFixOff(st, n, outcomeWait(st, n, c))
	}
	w := nextWait(st, n, offWait(engine.OpenOffMuted, n, ""), true, c)
	w.since = later(st.HeadChangedAt, w.since)
	return withFixOff(st, n, w)
}

// mutedNote is the clause that ends the why's not automatic line of muted
// PR #n whose merge is yours: the mute holds the rest.
func mutedNote(n int) string { return fmt.Sprintf(waits.WhyMutedFmt, n) }

// mutedWhy ends row's why's not automatic line with the mute of a PR whose
// merge is yours (prWait.muted), the first line kept for the cause (the
// review of 94f895e2, P3-2: on a merge past GitHub's block the first line
// went past the panel's 140 columns).
func mutedWhy(row *tui.FactoryRow, w prWait) {
	if w.muted != "" && len(row.Why) > 1 {
		row.Why[1] += w.muted
	}
}

// offClassOf is the class of PR st that magnum's look leaves alone (offOf
// says why): its fresh verdict's off, else a mute, a baseline or a PR
// magnum does not review (staleOff).
func offClassOf(st PRState) waits.Class {
	if st.HasOpen && !st.Stale && st.Open.Verdict == engine.OpenOff {
		return offClass(st.Open.Off)
	}
	return offClass(staleOff(st))
}

// ownKey is the key of your PR's row: its number ("#4512") when the
// factory has one repository and the PR is of it, else its repository's
// name before it ("shop#12", "widget#12"), so two repositories' PRs are
// told apart in a y/N, a more line and to a double click. On home the
// row's REPO column names the repository and its GitHub cell the number.
func (s *screen) ownKey(r PRRef) string {
	if repos := s.cfg.Factory.Repos; len(repos) == 1 && strings.EqualFold(repos[0].Repo, r.Repo) {
		return fmt.Sprintf("#%d", r.Number)
	}
	_, name, _ := strings.Cut(r.Repo, "/")
	return fmt.Sprintf("%s#%d", cmp.Or(name, r.Repo), r.Number)
}

// githubPR is r's page on GitHub.
func githubPR(r PRRef) string { return fmt.Sprintf("https://github.com/%s/pull/%d", r.Repo, r.Number) }

// ownUnreadLong is the long blocker line of your PRs that could not be
// read, with why.
func ownUnreadLong(err error) string {
	return ownUnread + " (" + textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200) + ")"
}

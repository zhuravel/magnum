package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// whyRig is home with a task or a PR in each of several classes, by key:
// the questions of a task, a stage that kept failing, a cause this build
// does not name, a hold, a question asked in the issue, a queue for a
// copy, an agent CLI's limit, an issue's tracker that has not answered, a
// merge left to you, a merge past GitHub's block, CI that runs, a merged
// PR, and your own PRs muted, a draft, needing your attention and fixed.
func whyRig(t *testing.T) (*screenRig, map[string]waits.Class) {
	t.Helper()
	r := newScreenRig(t)
	return r, whyRigOn(r)
}

// whyRigOn puts whyRig's tasks and PRs on rig r, and gives their classes.
func whyRigOn(r *screenRig) map[string]waits.Class {
	r.t.Helper()
	r.withMagnum()
	r.at(41 * time.Minute)
	asks := r.task("PR-12345", "feature", "Credit expiry reminder email", registry.TaskActive, "questions", "", "")
	asks = r.questions(asks, question("When does the reminder go out?", "Seven days before it expires"))
	r.move(asks, registry.TaskNeedsYou, waitsYou, "1 question before coding", func(u *registry.TaskUpdate) {
		u.Because(becauseQuestions.words)
	})
	r.at(2 * time.Hour)
	failing := r.task("PR-12346", "bug", "Coupon export", registry.TaskActive, "coding", "", "")
	r.move(failing, registry.TaskNeedsYou, waitsYou, "the coding stage failed 5 times in a row: boom; fix its cause", func(u *registry.TaskUpdate) {
		u.Because(becauseStageFailing.words)
	})
	odd := r.task("PR-12347", "bug", "Odd cause", registry.TaskActive, "coding", "", "")
	r.move(odd, registry.TaskNeedsYou, waitsYou, "something new", func(u *registry.TaskUpdate) { u.Because("a cause of a later build") })
	r.at(18 * time.Minute)
	r.task("PR-12388", "chore", "Weekly gem upgrades", registry.TaskQueued, "", waitMemory, "full, starts below 80% swap")
	r.task("PR-12330", "bug", "Advocate offer email locale", registry.TaskWaiting, "questions", "rev-ann", "a question in Jira")
	r.task("PR-12395", "bug", "Queued one", registry.TaskQueued, "", waitCopy, "all 3 in use")
	r.task("PR-12396", "bug", "Limited one", registry.TaskActive, "coding", waitUsage, "Codex's budget is used up")
	r.task("PR-12397", "bug", "Tracker one", registry.TaskWaiting, "", "Jira", "start when Jira answers")

	r.publishedTask("PR-12320", 4531)
	clean := probeMerge()
	clean.MergeState = "CLEAN"
	r.pr(4531, func(v *PRState) { approvedWith(v, clean, "nothing open at a1b2c3d · approved, merge is yours") })
	r.publishedTask("PR-12324", 4534)
	r.pr(4534, func(v *PRState) {
		approvedWith(v, probeMerge(), "nothing open at a1b2c3d · approved, merge is yours: "+waits.MergePastWhy)
	})
	r.publishedTask("PR-12325", 4535)
	r.pr(4535, func(v *PRState) { v.HasOpen, v.Open = true, verdict(engine.OpenWaits, "CI at a1b2c3d: 2 checks run") })
	r.publishedTask("PR-12326", 4536)
	r.pr(4536, func(v *PRState) { v.GHState, v.MergedAt = store.GHMerged, new(screenNow.Add(-time.Hour)) })

	off := func(why string) func(*PRState) {
		return func(v *PRState) {
			v.HasOpen, v.Open = true, verdict(engine.OpenOff, why)
			v.Open.Off = why
		}
	}
	r.own(11, 4601, off(engine.OpenOffMuted))
	r.own(12, 4602, off(engine.OpenOffDraft))
	r.own(13, 4603, func(v *PRState) {
		v.State, v.AttentionMsg = store.PRNeedsAttention, "judge blocked: the report is empty"
	})
	r.own(14, 4604, func(v *PRState) {
		v.HasOpen, v.Open = true, verdict(engine.OpenFixing, "fixing, cycle 1 of 5")
		v.Fixing, v.Fix = true, engine.FixState{Cycle: 1, Cap: 5, Phase: "fixing", Head: prHead}
	})
	return map[string]waits.Class{
		"PR-12345": waits.ClassQuestions, "PR-12346": waits.ClassStageFailed, "PR-12347": waits.ClassTaskYours,
		"PR-12388": waits.ClassFactoryHeld, "PR-12330": waits.ClassAskedInJira, "PR-12395": waits.ClassQueued,
		"PR-12396": waits.ClassAgentLimit, "PR-12397": waits.ClassTrackerWait,
		"PR-12320": waits.ClassMergeYours, "PR-12324": waits.ClassMergePast, "PR-12325": waits.ClassCIRuns, "PR-12326": waits.ClassDone,
		"#4601": waits.ClassMuted, "#4602": waits.ClassDraft, "#4603": waits.ClassAttention, "#4604": waits.ClassFixing,
	}
}

// Every row home draws carries the class of its wait, the one its cause
// makes: a task's from its state and the cause the factory recorded when it
// moved the task to you, a PR's from what magnum's registry says of it.
func TestEveryRowHasItsClass(t *testing.T) {
	r, want := whyRig(t)
	d := r.data(time.Time{})
	for key, c := range want {
		if got := rowOf(t, d, key).Class; got != string(c) {
			t.Errorf("%s: class %q, want %q", key, got, c)
		}
	}
	if len(d.Rows) != len(want) {
		t.Errorf("%d rows, want %d", len(d.Rows), len(want))
	}
}

// Every row that needs you has three why lines: whom it waits on (you) and
// since when, with its cause; why magnum did not do it; what follows your
// move. A row that waits on others says what they do now; a row left alone
// says nothing waits on you.
func TestEveryNeedsYouRowHasThreeWhyLines(t *testing.T) {
	r, _ := whyRig(t)
	for _, row := range r.data(time.Time{}).Rows {
		checkWhy(t, row)
	}
}

// checkWhy fails t when row's why lines do not say what its group and
// class say: on you, three lines (you since when, not automatic, after
// your move); on others, what they do now; left alone, that nothing waits
// on you; each line a class's words.
func checkWhy(t *testing.T, row tui.FactoryRow) {
	t.Helper()
	info := waits.Info(waits.Class(row.Class))
	if info.Actor == "" {
		t.Errorf("%s: class %q is not in the table", row.Key, row.Class)
		return
	}
	if len(row.Why) == 0 || len(row.Why) > 3 {
		t.Errorf("%s: %d why lines: %q", row.Key, len(row.Why), row.Why)
		return
	}
	switch row.Group {
	case tui.GroupNeedsYou:
		if len(row.Why) != 3 || !strings.HasPrefix(row.Why[0], "waits on you") || row.Why[1] != "not automatic: "+info.NotAuto ||
			row.Why[2] != "after "+row.Move+": "+info.After {
			t.Errorf("%s (%s) needs you, but its why lines are %q", row.Key, row.Class, row.Why)
		}
		if info.Actor != waits.ActorYou {
			t.Errorf("%s needs you, but its class %s waits on %s", row.Key, row.Class, info.Actor)
		}
		// a muted PR whose merge is yours says the mute after the help's words
		if first, _ := strings.CutSuffix(row.Why[0], " · "+row.GitHub+" is muted: magnum starts no review or fix on it"); !saysHelp(first, row.Help) {
			t.Errorf("%s: the why's first line %q does not say the help line's words %q", row.Key, row.Why[0], row.Help)
		}
	case tui.GroupYours:
		if !strings.HasPrefix(row.Why[0], "left alone: ") || !info.LeftAlone || slices.ContainsFunc(row.Why, saysYou) {
			t.Errorf("%s is left alone, but its why lines are %q (class %s)", row.Key, row.Why, row.Class)
		}
	case tui.GroupWaits:
		if len(row.Why) < 2 || row.Why[1] != "now: "+info.Now || info.Actor == waits.ActorYou {
			t.Errorf("%s waits on others, but its why lines are %q (class %s)", row.Key, row.Why, row.Class)
		}
	}
}

// A task on you says first in its why what its help line says, which the
// panel takes the place of: a failed stage's error and its fix, a task's
// first question. Its class is the one of the because the factory recorded
// when it moved the task to you (the span's reason), and a reason this
// build does not declare reads as the generic class, whose lines claim
// nothing it cannot know.
func TestATaskWhySaysItsHelpLinesWords(t *testing.T) {
	r, _ := whyRig(t)
	d := r.data(time.Time{})
	for _, c := range []struct {
		key, first string
		class      waits.Class
	}{
		{"PR-12346", "waits on you since 07:05: the coding stage failed 5 times in a row: boom; fix its cause", waits.ClassStageFailed},
		{"PR-12347", "waits on you since 07:05: something new", waits.ClassTaskYours},
		{"PR-12345", `waits on you since 08:24: 1 question before coding · first: "When does the reminder go out?"`, waits.ClassQuestions},
	} {
		row := rowOf(t, d, c.key)
		if len(row.Why) != 3 || row.Why[0] != c.first || row.Class != string(c.class) ||
			row.Why[1] != "not automatic: "+waits.Info(c.class).NotAuto {
			t.Errorf("%s: class %s, why %q; want %s, first %q", c.key, row.Class, row.Why, c.class, c.first)
		}
		if !strings.HasSuffix(row.Why[0], ": "+strings.TrimPrefix(row.Help, waitsYou+": ")) {
			t.Errorf("%s: the why's first line %q does not say the help line's words %q", c.key, row.Why[0], row.Help)
		}
	}
}

// A merge past GitHub's block says so in its why: GitHub marks it blocked
// by a repository rule, and you can merge past it, since the fact that
// made it yours; magnum never merges; after your merge on GitHub nothing
// waits on it.
func TestTheWhyOfAMergePastRowSaysYouCanMergePastTheBlock(t *testing.T) {
	r, _ := whyRig(t)
	row := rowOf(t, r.data(time.Time{}), "PR-12324")
	want := []string{"waits on you since 08:35 (CI passed at a1b2c3d): " + waits.MergePastWhy,
		"not automatic: magnum never merges", "after merge #4534 on GitHub: GitHub merges the PR, and nothing more waits on it"}
	if len(row.Why) != 3 || row.Why[0] != want[0] || row.Why[1] != want[1] || row.Why[2] != want[2] {
		t.Errorf("the merge past the block's why:\n got %q\nwant %q", row.Why, want)
	}
}

// A row magnum's look leaves alone never says "you:": nothing waits on you
// there. Its blocker names no one, its help line and card say why it is
// left alone, and its why says nothing waits on you: a muted PR, a draft,
// one opened before magnum watched the repository, one its watch leaves
// out (include_own), one magnum does not review, and a task's PR muted.
// Spec rule 3.
func TestALeftAloneRowNeverSaysYou(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	off := func(why string) func(*PRState) {
		return func(v *PRState) {
			v.HasOpen, v.Open = true, verdict(engine.OpenOff, why)
			v.Open.Off = why
		}
	}
	r.own(21, 4621, off(engine.OpenOffMuted))
	r.own(22, 4622, off(engine.OpenOffDraft))
	r.own(23, 4623, func(v *PRState) { v.State = store.PRBaseline })
	r.own(24, 4624, off(engine.OpenOffIncludeOwn))
	r.own(25, 4625, func(v *PRState) { v.State = store.PRIneligible })
	r.publishedTask("PR-12340", 4640)
	r.pr(4640, off(engine.OpenOffMuted))
	d := r.data(time.Time{})
	for _, key := range []string{"#4621", "#4622", "#4623", "#4624", "#4625", "PR-12340"} {
		row := rowOf(t, d, key)
		if row.Group != tui.GroupYours {
			t.Errorf("%s: group %v, want LEFT ALONE", key, row.Group)
			continue
		}
		for _, w := range row.WaitsOn {
			if w.Who == waitsYou || w.OnYou {
				t.Errorf("%s: its blocker %+v waits on you", key, w)
			}
		}
		card := d.Cards[row.ID].Task
		for what, text := range map[string]string{"help line": row.Help, "card": card.WaitingFor} {
			if strings.Contains(text, "you: ") || text == "" {
				t.Errorf("%s: its %s %q says you:", key, what, text)
			}
		}
		if len(row.Why) == 0 || !strings.HasPrefix(row.Why[0], "left alone: ") || slices.ContainsFunc(row.Why, saysYou) {
			t.Errorf("%s: its why %q", key, row.Why)
		}
		for _, l := range append([]string{row.Help, card.WaitingFor}, row.Why...) {
			for _, act := range []string{"yours to follow", "mark it ready", "unmutes it"} {
				if strings.Contains(l, act) {
					t.Errorf("%s: %q calls you to act (%q)", key, l, act)
				}
			}
		}
	}
}

// A PR magnum does not review says why in magnum's own words, as its row
// keeps them (the watch rule that skips it, or the Codex flag that holds
// it), from a stale look or a fresh one, never that a watch rule skips a
// PR a Codex flag holds; its not-automatic and then lines hold for both:
// r reviews it only where no Codex flag holds it.
func TestAPRMagnumDoesNotReviewSaysTheRuleOrTheFlagThatSkipsIt(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	const flag = "Codex flagged it as a possible cybersecurity risk: never reviewed again"
	skipped := func(why string, look bool) func(*PRState) {
		return func(v *PRState) {
			v.State, v.SkipReason = store.PRIneligible, why
			if look {
				v.HasOpen, v.Open = true, verdict(engine.OpenOff, engine.OpenOffIneligible)
				v.Open.Off = engine.OpenOffIneligible
			}
		}
	}
	r.own(26, 4626, skipped(`author "rev-bot" is in skip_authors`, false))
	r.own(27, 4627, skipped(flag, false))
	r.own(28, 4628, skipped("", false))
	r.own(29, 4629, skipped(flag, true))
	d := r.data(time.Time{})
	for key, says := range map[string]string{
		"#4626": `magnum does not review #4626: author "rev-bot" is in skip_authors`,
		"#4627": "magnum does not review #4627: " + flag,
		"#4628": "magnum does not review #4628",
		"#4629": "magnum does not review #4629: " + flag,
	} {
		row := rowOf(t, d, key)
		checkWhy(t, row)
		if row.Class != string(waits.ClassNotReviewed) || len(row.Why) != 3 || row.Why[0] != "left alone: "+says || row.Help != says {
			t.Errorf("%s: class %s, help %q, why %q; want %q", key, row.Class, row.Help, row.Why, says)
		}
	}
	info := waits.Info(waits.ClassNotReviewed)
	if !strings.Contains(info.NotAuto, "a watch rule") || !strings.Contains(info.NotAuto, "a Codex flag") ||
		!strings.HasSuffix(info.After, ", unless a Codex flag holds it") {
		t.Errorf("not reviewed: not automatic %q, then %q; want both causes named, and no review a flag refuses", info.NotAuto, info.After)
	}
}

// A PR you muted (or ignored) reads as muted without a fresh look too: a
// stale look, or none, says it is muted and gives the mute's lines, never
// a watch rule's or a Codex flag's, nor its findings' wait on a fixer that
// starts no loop on it; a fresh look says the same.
func TestAMutedPRWithoutAFreshLookSaysItIsMuted(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	muted := func(why string, look bool) func(*PRState) {
		return func(v *PRState) {
			v.State, v.SkipReason, v.Muted = store.PRIneligible, why, true
			if look {
				v.HasOpen, v.Open = true, verdict(engine.OpenOff, engine.OpenOffMuted)
				v.Open.Off = engine.OpenOffMuted
			}
		}
	}
	r.own(30, 4630, muted("muted", false))
	r.own(31, 4631, muted(engine.SkipIgnored, false))
	r.own(32, 4632, muted("muted", true))
	// A mute keeps a reviewed PR's state (the review of fd93cae8, P3-5): with
	// P0-P2 open and autofix open, it read "magnum's fixer takes them", though
	// autofix starts no loop on a muted PR.
	r.own(33, 4633, func(v *PRState) {
		reviewedAt(v, [4]int{0, 1, 3, 0}, store.VerdictBlocking)
		v.State, v.Autofix, v.Muted = store.PRReviewed, config.AutofixOpen, true
	})
	d := r.data(time.Time{})
	for _, key := range []string{"#4630", "#4631", "#4632", "#4633"} {
		row := rowOf(t, d, key)
		checkWhy(t, row)
		says := key + " is muted"
		if row.Class != string(waits.ClassMuted) || len(row.Why) != 3 || row.Why[0] != "left alone: "+says || row.Help != says ||
			row.Why[1] != "not automatic: "+waits.Info(waits.ClassMuted).NotAuto {
			t.Errorf("%s: class %s, help %q, why %q; want it muted: %q", key, row.Class, row.Help, row.Why, says)
		}
	}
}

// A mute stops magnum's automatic rounds, not the work you ask for: a
// review you forced (`magnum review`, queued or running) and a fix you
// asked for that waits for the GitHub budget go on, and the row says them,
// never "left alone ... once you unmute it" (the review of 378e6cf0, P2-1:
// every muted PR without a fresh look read muted, whatever ran on it).
func TestAMutedPRWithWorkYouAskedForSaysTheWork(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	r.own(40, 4640, func(v *PRState) { // queued, without a look (autofix never)
		v.State, v.Muted, v.Forced, v.OpenWatch, v.Autofix = store.PRQueued, true, true, false, config.AutofixNever
	})
	r.own(41, 4641, func(v *PRState) { // the forced round runs
		v.State, v.Muted, v.Forced, v.OpenWatch, v.Autofix = store.PRReviewing, true, true, false, config.AutofixNever
	})
	r.own(44, 4644, func(v *PRState) { // your `magnum fix`, held for the GitHub budget
		reviewedAt(v, [4]int{0, 1, 3, 0}, store.VerdictBlocking)
		v.FixHeld, v.Muted = "when the GitHub budget recovers", true
	})
	r.own(45, 4645, func(v *PRState) { // queued, while the look's fresh verdict says the mute
		v.State, v.Muted, v.Forced, v.Autofix = store.PRQueued, true, true, config.AutofixOpen
		v.HasOpen, v.Open = true, verdict(engine.OpenOff, engine.OpenOffMuted)
		v.Open.Off = engine.OpenOffMuted
	})
	d := r.data(time.Time{})
	for key, want := range map[string]struct {
		class waits.Class
		what  string
	}{
		"#4640": {waits.ClassReviewNext, "review of #4640"},
		"#4641": {waits.ClassReviewing, "magnum reviews a1b2c3d now"},
		"#4644": {waits.ClassFixerTakes, "4 findings open at a1b2c3d (P1 P2×3) · magnum's fixer takes them when the GitHub budget recovers"},
		"#4645": {waits.ClassReviewNext, "review of #4645"},
	} {
		row := rowOf(t, d, key)
		checkWhy(t, row)
		if row.Class != string(want.class) || row.Group != tui.GroupWaits || row.WaitsOn[0].What != want.what || row.PR == nil || rowOff(row) != "" {
			t.Errorf("%s: group %v, class %s, waits on %q, off %q; want it in WAITS ON OTHERS as %s: %q", key, row.Group, row.Class,
				row.WaitsOn[0].What, rowOff(row), want.class, want.what)
		}
	}
}

// Your mute hides only magnum's own work (his answer to the review of
// 378e6cf0, P3-6): a muted PR whose merge is yours stays in NEEDS YOU with
// the words, the move and the wait of the same PR unmuted, and its why says
// the mute, with or without a fresh look and on a task's PR too. A muted
// PR with findings stays LEFT ALONE, and f still fixes them there.
func TestAMutedPRWhoseMergeIsYoursStaysOnYou(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	mergeYours := func(v *PRState) {
		reviewedAt(v, [4]int{}, store.VerdictClean)
		v.Review, v.ReviewEvent = nil, "APPROVED"
		v.Gate = &store.ReviewGate{Decision: "APPROVED", Opinions: []store.LatestReview{{Login: "rev-ann", State: "APPROVED", CommitSHA: prHead}}}
	}
	r.own(50, 4650, mergeYours) // the twin, unmuted
	r.own(51, 4651, func(v *PRState) {
		mergeYours(v)
		v.Muted = true
	})
	r.own(52, 4652, func(v *PRState) { // the look's fresh verdict says the mute
		mergeYours(v)
		v.Muted, v.OpenWatch, v.Autofix = true, true, config.AutofixOpen
		v.HasOpen, v.Open = true, verdict(engine.OpenOff, engine.OpenOffMuted)
		v.Open.Off = engine.OpenOffMuted
	})
	r.own(53, 4653, func(v *PRState) {
		reviewedAt(v, [4]int{0, 1, 3, 0}, store.VerdictBlocking)
		v.Muted = true
	})
	r.publishedTask("PR-12360", 4654)
	r.pr(4654, func(v *PRState) {
		mergeYours(v)
		v.Muted = true
	})
	d := r.data(time.Time{})
	twin := rowOf(t, d, "#4650")
	if twin.Group != tui.GroupNeedsYou || twin.Class != string(waits.ClassMergeYours) {
		t.Fatalf("the unmuted twin: group %v, class %s; want your merge", twin.Group, twin.Class)
	}
	as := func(s, n string) string { return strings.ReplaceAll(s, "#4650", n) }
	for _, key := range []string{"#4651", "#4652"} {
		row := rowOf(t, d, key)
		checkWhy(t, row)
		w, tw := row.WaitsOn[0], twin.WaitsOn[0]
		if row.Group != tui.GroupNeedsYou || row.Class != twin.Class || w.Who != tw.Who || w.What != as(tw.What, key) ||
			w.Long != as(tw.Long, key) || w.Short != tw.Short || row.Move != as(twin.Move, key) || !row.Waited().Equal(twin.Waited()) ||
			row.Help != as(twin.Help, key) || row.PR == nil || rowOff(row) != "" {
			t.Errorf("%s: group %v, class %s, waits on %+v, move %q, waited %v, help %q, off %q; want the twin's: %+v, %q, %v, %q",
				key, row.Group, row.Class, w, row.Move, row.Waited(), row.Help, rowOff(row), tw, twin.Move, twin.Waited(), twin.Help)
		}
		want := as(twin.Why[0], key) + " · " + key + " is muted: magnum starts no review or fix on it"
		if len(row.Why) != 3 || row.Why[0] != want || row.Why[1] != twin.Why[1] || row.Why[2] != as(twin.Why[2], key) {
			t.Errorf("%s: why %q; want the twin's with the mute: %q", key, row.Why, want)
		}
		if n := 1 + len([]rune(row.Why[0])); n > 140 {
			t.Errorf("%s: the why's first line takes %d columns, more than the panel's 140: %q", key, n, row.Why[0])
		}
	}
	task := rowOf(t, d, "PR-12360")
	if task.Group != tui.GroupNeedsYou || task.Class != string(waits.ClassMergeYours) || len(task.Why) == 0 ||
		!strings.HasSuffix(task.Why[0], " · #4654 is muted: magnum starts no review or fix on it") {
		t.Errorf("a task's muted PR whose merge is yours: group %v, class %s, why %q; want your merge, the mute said", task.Group, task.Class,
			task.Why)
	}
	row := rowOf(t, d, "#4653")
	checkWhy(t, row)
	if row.Group != tui.GroupYours || row.Class != string(waits.ClassMuted) || row.PR == nil || rowOff(row) == "" {
		t.Errorf("#4653, muted with findings: group %v, class %s, PR %+v; want LEFT ALONE, muted, with its PR for f", row.Group, row.Class,
			row.PR)
	}
}

// rowOff is why magnum's look leaves row's PR alone ("" for none, and for a
// row without a PR).
func rowOff(row tui.FactoryRow) string {
	if row.PR == nil {
		return ""
	}
	return row.PR.Off
}

// A task whose next step waits for you to leave one of its panes (a
// prompt, a change of the copy, the local review) waits on the factory,
// which goes on once you leave: you need not act, and its why never says
// that nothing waits on you while its first line says you are in a pane.
func TestATaskWaitingForYouToLeaveAPaneNeverSaysNothingWaitsOnYou(t *testing.T) {
	r := newScreenRig(t)
	waitsFor := map[string]string{
		"PR-13002": "you're in the fx-writer pane; its prompt waits until you leave it",
		"PR-13003": "you're in the fx-writer pane; the factory changes the copy once you leave it",
		"PR-13004": "you're in a pane of factory1; the local review waits until you leave it",
	}
	for key, what := range waitsFor {
		r.task(key, "bug", "Credit points", registry.TaskActive, "coding", waitAgent, what)
	}
	d := r.data(time.Time{})
	for key := range waitsFor {
		row := rowOf(t, d, key)
		checkWhy(t, row)
		if row.Group != tui.GroupWaits || len(row.Why) < 2 || !strings.Contains(row.Why[0], "you're in") ||
			slices.ContainsFunc(row.Why, saysYou) {
			t.Errorf("%s: group %v, class %s, why %q: want it on the factory, its pane named, and no line on you", key, row.Group,
				row.Class, row.Why)
		}
	}
}

// saysHelp reports whether why's first line first says the words of the
// help line help as its cause (after "waits on you since …: "): all of them
// after the help's "you: ", or, for a merge or a deploy before it, the
// merge's or the deploy's own clauses of them, whose magnum side (its
// review at the head) the onset and the class say.
func saysHelp(first, help string) bool {
	help = strings.TrimPrefix(help, waitsYou+": ")
	for i := strings.Index(first, ": "); i >= 0; {
		if cause := first[i+2:]; cause == help || strings.Contains(help, cause) && strings.Contains(cause, "merge") {
			return true
		}
		j := strings.Index(first[i+2:], ": ")
		if j < 0 {
			break
		}
		i += 2 + j
	}
	return false
}

// saysYou reports whether line l names you as the one a wait is on.
func saysYou(l string) bool {
	return strings.Contains(l, "you:") || strings.Contains(l, "waits on you")
}

package factory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/gitx"
)

// reviewedQATask is a bug task at its qa stage after its local review: its
// round 1 at the writer's head (the rig's first answer, clean) passed the
// stage. head is the head the review passed.
func (r *qaRig) reviewedQATask(key string) (registry.Task, string) {
	r.t.Helper()
	task, head := r.reviewTask(key)
	r.taskFile(task.ID, acceptanceFile, qaAcceptance)
	if got := r.toQAAt(task, 1); got != head {
		r.t.Fatalf("QA at %s, want the head round 1 reviewed %s", short(got), short(head))
	}
	if sum := r.summary(task.ID); sum.Exit != registry.ExitClean || sum.Head != head {
		r.t.Fatalf("summary %+v, want the review's clean end at %s", sum, short(head))
	}
	return r.reload(task.ID), head
}

// toQAFix walks QA run 1 at head with the escaped tooltip and hands its
// defect to the writer: its fix turn is next.
func (r *qaRig) toQAFix(task registry.Task, head string) {
	r.t.Helper()
	n := len(r.rt.promptsTo("fx-writer")) + 1
	r.toWalker(task)
	r.walk(task, escapedWalk("/settings/security"), escapedProbes)
	r.toWriter(task, n)
	if rf := r.qaDefects(task.ID, 1, head); len(rf.Findings) != 1 {
		r.t.Fatalf("defects-1.json %+v, want the escaped tooltip", rf)
	}
}

// fixReviewOf is the task's fix-review.json.
func (r *qaRig) fixReviewOf(id int64) fixReview {
	r.t.Helper()
	rec, ok := readFixReview(r.layout.FactoryTaskDir(id))
	if !ok {
		r.t.Fatalf("no %s in the task's directory", fixReviewFile)
	}
	return rec
}

// A QA fix of one file gets a round of its range alone (the operator's
// choice of 2026-11-26: a whole-branch review after a fix took about a third
// of another factory's time, and one after a one-line fix made 28 changes in
// 26 files after QA): the round after the fix diffs from the head the local
// review passed and QA walked, never from where the change starts on GitHub,
// runs the watch's roles, and its description names the range before the
// plan. It is a cycle of the loop like any; its clean end passes the stage
// with the check in the summary, no second opinion follows it, and QA walks
// the fix next.
func TestAQAFixOfOneFileGetsARoundOfItsRangeAlone(t *testing.T) {
	r := newQARig(t)
	task, head := r.reviewedQATask("PR-12470")
	plan := "## Plan\n- count the activities\n- show the points on the security settings\n"
	r.taskFile(task.ID, reportFile, plan)
	r.toQAFix(task, head)
	r.writerFixesQA(task, 1, head, fixedCredit(1), nil)
	fix := r.toQAAt(task, 2)
	calls := r.rv.calls()
	first, again := calls[0], calls[1]
	if fix == head || again.HeadSHA != fix || again.BaseSHA != head || first.BaseSHA == head || again.Round != 1 ||
		!slices.Equal(again.Roles, first.Roles) {
		t.Fatalf("the round after the fix: base %s, head %s, round %d, roles %v; want %s..%s, round 1 of a fresh loop, the roles of "+
			"round 1 (%v, from %s)", short(again.BaseSHA), short(again.HeadSHA), again.Round, again.Roles, short(head), short(fix), first.Roles,
			short(first.BaseSHA))
	}
	for _, want := range []string{"QA's fix, reviewed alone", "from " + short(head) + " to " + short(fix), "QA run 1",
		"A step of the plan that this diff does not show is not missing: it is in the change up to " + short(head) + ", which the review read before."} {
		if !strings.Contains(again.Body, want) {
			t.Errorf("the round's description lacks %q:\n%s", want, again.Body)
		}
	}
	if !strings.HasSuffix(again.Body, "\n\n"+plan) {
		t.Errorf("the round's description does not end with the plan:\n%s", again.Body)
	}
	rec := r.fixReviewOf(task.ID)
	if c := rec.Check; rec.Run != 1 || rec.From != head || rec.Fix != fix || rec.Start != fix || c == nil || c.Kind != fixNarrow ||
		c.From != head || c.Head != fix || !slices.Equal(c.Files, []string{"app/credit.rb"}) || len(c.Unseen) != 0 ||
		rec.Carried.Head != head {
		t.Fatalf("%s %+v (check %+v), want QA run 1's fix checked narrow: app/credit.rb alone", fixReviewFile, rec, c)
	}
	cs := r.cycles(task.ID)
	if len(cs) != 2 || cs[1].HeadBefore != fix || cs[1].Exit != registry.ExitClean {
		t.Fatalf("cycles %+v, want the fix's round as cycle 2, clean", cs)
	}
	if sum := r.summary(task.ID); sum.Head != fix || sum.Exit != registry.ExitClean || sum.FixRange == nil || sum.FixRange.From != head ||
		sum.FixRange.Head != fix {
		t.Fatalf("summary %+v (fix range %+v), want the clean end at the fix with its range", sum, sum.FixRange)
	}
	begins := r.eventsWith(task.ID, "review", "(cycle 2) at "+short(fix))
	if len(begins) != 1 || !strings.Contains(begins[0], "; judge ") ||
		!strings.HasSuffix(begins[0], "; QA's fix alone: "+short(head)+".."+short(fix)) {
		t.Errorf("cycle 2's begin events %q, want one naming its judge, then the fix's range", begins)
	}
	if evs := r.eventsWith(task.ID, "review", "round 1 reviews "+short(head)+".."+short(fix)+" alone (1 file"); len(evs) != 1 {
		t.Errorf("review events %+v, want the check's", r.events(task.ID, "review"))
	}
	r.toWalker(task)
	r.walk(task, oneSecurityPage(), cleanProbes)
	r.run(4, func() bool { return r.reload(task.ID).Stage != "qa" })
	if got := r.reload(task.ID); got.Stage != "pr_body" || len(r.rv.calls()) != 2 {
		t.Fatalf("task %s at %s waits %q: %q after %d review rounds, want pr_body after 2", got.State, got.Stage, got.WaitsWho, got.WaitsWhat,
			len(r.rv.calls()))
	}
	r.qaFree(task.ID)
}

// A QA fix whose range passes the bound (here more than fixRangeLines code
// lines) is no fix's range: the round after it reviews the whole change,
// from where it starts on GitHub, as before, and an event says why.
func TestAQAFixPastTheBoundGetsTheWholeChangeReviewed(t *testing.T) {
	r := newQARig(t)
	task, head := r.reviewedQATask("PR-12471")
	r.toQAFix(task, head)
	big := fixedCredit(1)["app/credit.rb"]
	for i := range fixRangeLines + 10 {
		big += fmt.Sprintf("LIMIT_%d = %d\n", i, i)
	}
	r.writerFixesQA(task, 1, head, map[string]string{"app/credit.rb": big}, nil)
	fix := r.toQAAt(task, 2)
	calls := r.rv.calls()
	if again := calls[1]; again.HeadSHA != fix || again.BaseSHA != calls[0].BaseSHA || strings.Contains(again.Body, "QA's fix") {
		t.Fatalf("the round after the fix: %s..%s, want the whole change from %s", short(again.BaseSHA), short(again.HeadSHA),
			short(calls[0].BaseSHA))
	}
	want := fmt.Sprintf("it changes %d code lines, more than %d", fixRangeLines+10, fixRangeLines)
	if c := r.fixReviewOf(task.ID).Check; c == nil || c.Kind != fixFull || c.Why != want || c.Head != fix {
		t.Fatalf("the check %+v, want full: %s", c, want)
	}
	if evs := r.eventsWith(task.ID, "review", "reviews the whole change: "+want); len(evs) != 1 {
		t.Errorf("review events %+v, want one saying why the round reviews the whole change", r.events(task.ID, "review"))
	}
	if sum := r.summary(task.ID); sum.Head != fix || sum.FixRange != nil {
		t.Errorf("summary %+v, want the whole change's end at the fix, with no fix range", sum)
	}
}

// A QA fix that rewrites the head the local review passed (the writer
// amended its commit) leaves that head off the branch: the range from it
// is no fix's, so the round after it reviews the whole change.
func TestAQAFixThatRewritesTheReviewedHeadGetsTheWholeChangeReviewed(t *testing.T) {
	r := newQARig(t)
	task, head := r.reviewedQATask("PR-12472")
	r.toQAFix(task, head)
	r.write(r.copyDir, "app/credit.rb", fixedCredit(1)["app/credit.rb"])
	r.git(r.copyDir, "add", "--", "app/credit.rb")
	r.git(r.copyDir, "commit", "--quiet", "--amend", "--no-edit")
	r.writerFixesQA(task, 1, head, nil, nil)
	fix := r.toQAAt(task, 2)
	calls := r.rv.calls()
	if again := calls[1]; fix == head || again.HeadSHA != fix || again.BaseSHA != calls[0].BaseSHA || strings.Contains(again.Body, "QA's fix") {
		t.Fatalf("the round after the fix: %s..%s, want the whole change from %s", short(again.BaseSHA), short(again.HeadSHA),
			short(calls[0].BaseSHA))
	}
	want := short(head) + ", which the local review passed, is not an ancestor of " + short(fix)
	if c := r.fixReviewOf(task.ID).Check; c == nil || c.Kind != fixFull || c.Why != want {
		t.Fatalf("the check %+v, want full: %s", c, want)
	}
}

// The round of a fix's range is a round of the loop: its P2 blocks and goes
// to the writer as review-<n>.json, as any round's, and the next round
// reviews the range again, from the head the review passed to the writer's
// fix of the finding, which settles fixed there.
func TestANarrowRoundsP2GoesToTheWriterAsTheLoopsFindingsDo(t *testing.T) {
	answers := rounds(3, result()) // the review before QA, the fix's round (its P2 below), the round of its fix
	answers[1] = result(unitFinding)
	r := newQARig(t, answers...)
	task, head := r.reviewedQATask("PR-12473")
	r.toQAFix(task, head)
	r.writerFixesQA(task, 1, head, fixedCredit(1), nil)
	r.toWriter(task, 2)
	calls := r.rv.calls()
	fix := calls[1].HeadSHA
	if len(calls) != 2 || calls[1].BaseSHA != head {
		t.Fatalf("rounds %+v, want the fix's range %s..%s", calls, short(head), short(fix))
	}
	rf, ok, err := readReviewFile(r.layout.FactoryTaskDir(task.ID), 2)
	if err != nil || !ok || rf.Head != fix || len(rf.Findings) != 1 || rf.Findings[0].Title != unitFinding.Title {
		t.Fatalf("%s %+v (%v, %v), want the narrow round's P2 for the writer", reviewFile(2), rf, ok, err)
	}
	if ps := r.rt.promptsTo("fx-writer"); !strings.Contains(ps[1].Text, reviewFile(2)) {
		t.Fatalf("the writer's prompt does not name %s:\n%s", reviewFile(2), ps[1].Text)
	}
	r.writerFixes(task, 2, fixedCredit(2), nil)
	fix2 := r.toQAAt(task, 3)
	calls = r.rv.calls()
	if third := calls[2]; third.BaseSHA != head || third.HeadSHA != fix2 || third.Round != 2 ||
		!strings.Contains(third.Body, "from "+short(head)+" to "+short(fix2)) {
		t.Fatalf("round 2 of the fix's loop: %s..%s, round %d, want %s..%s, round 2", short(third.BaseSHA), short(third.HeadSHA), third.Round,
			short(head), short(fix2))
	}
	cs := r.cycles(task.ID)
	if len(cs) != 3 || cs[1].HeadBefore != fix || cs[1].HeadAfter != fix2 || cs[1].Exit != "" || cs[2].Exit != registry.ExitClean {
		t.Fatalf("cycles %+v, want the narrow round's fix, then its clean round", cs)
	}
	if f := r.findings(task.ID)[Fingerprint(unitFinding)]; f.Outcome != registry.FindingFixed {
		t.Errorf("the narrow round's finding %+v, want it fixed", f)
	}
	if sum := r.summary(task.ID); sum.Head != fix2 || sum.FixRange == nil || sum.FixRange.From != head || sum.FixRange.Head != fix2 {
		t.Errorf("summary %+v (fix range %+v), want the loop's clean end at %s on the fix's range", sum, sum.FixRange, short(fix2))
	}
}

// The bounds of a fix's range a round reviews alone: at most fixRangeFiles
// files and fixRangeLines code lines, of which at most fixRangeUnseen are
// outside the change the passed review read; a range of no file, or with a
// file git shows no line of, is the whole change's too.
func TestTheFixRangesBoundsAreItsFilesItsLinesAndTheFilesTheReviewNeverRead(t *testing.T) {
	lines := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("LIMIT_%d = %d", i, i)
		}
		return out
	}
	file := func(path string, n int) gitx.FileLines {
		return gitx.FileLines{Path: path, Status: 'M', Added: lines(n)}
	}
	files := func(n int, prefix string) []gitx.FileLines {
		out := make([]gitx.FileLines, n)
		for i := range out {
			out[i] = file(fmt.Sprintf("%s%d.rb", prefix, i), 1)
		}
		return out
	}
	seen := []gitx.FileChange{{Path: "app/credit.rb", Status: 'M'}}
	for i := range fixRangeFiles {
		seen = append(seen, gitx.FileChange{Path: fmt.Sprintf("app/seen%d.rb", i), Status: 'M'})
	}
	for _, tc := range []struct {
		name  string
		files []gitx.FileLines
		kind  string
		why   string
	}{
		{"one file", []gitx.FileLines{file("app/credit.rb", 3)}, fixNarrow, ""},
		{"the files' bound", files(fixRangeFiles, "app/seen"), fixNarrow, ""},
		{"past the files' bound", files(fixRangeFiles+1, "app/seen"), fixFull, "it changes 11 files, more than 10"},
		{"the lines' bound", []gitx.FileLines{file("app/credit.rb", fixRangeLines)}, fixNarrow, ""},
		{"past the lines' bound", []gitx.FileLines{file("app/credit.rb", fixRangeLines+1)}, fixFull, "it changes 201 code lines, more than 200"},
		{"the unseen files' bound", append(files(fixRangeUnseen, "spec/new"), file("app/credit.rb", 1)), fixNarrow, ""},
		{"past the unseen files' bound", files(fixRangeUnseen+1, "spec/new"), fixFull,
			"4 of its files are outside the change the local review passed, more than 3: spec/new0.rb, spec/new1.rb, spec/new2.rb and 1 more"},
		{"no file", nil, fixFull, "its commits change no file"},
		{"a file of no line", []gitx.FileLines{{Path: "app/credit.rb", Status: 'M'}}, fixFull, "git shows no line of a file of it (a binary or a mode)"},
	} {
		var fr FixRange
		kind, why := fixRangeKind(&fr, tc.files, seen)
		if kind != tc.kind || why != tc.why {
			t.Errorf("%s: %s (%q), want %s (%q)", tc.name, kind, why, tc.kind, tc.why)
		}
		if kind == fixNarrow && len(fr.Files) != len(tc.files) {
			t.Errorf("%s: the check names %v, want the range's %d files", tc.name, fr.Files, len(tc.files))
		}
	}
}

// The ready card's recommendation names a loop that reviewed QA's fix alone,
// with its range and its files.
func TestTheReadyCardNamesALoopThatReviewedQAsFixAlone(t *testing.T) {
	from, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	card := ReadyCardFile{Head: head, Review: ReviewSummary{Exit: registry.ExitClean, Rounds: 1, Head: head,
		FixRange: &FixRange{From: from, Head: head, Run: 1, Kind: fixNarrow, Files: []string{"app/credit.rb"}, Lines: 2}}}
	choice, why := readyRecommendation(card, nil)
	if want := "the local review re-reviewed QA's fix alone (" + short(from) + ".." + short(head) + ", 1 file); "; choice != ChoicePush ||
		!strings.HasPrefix(why, want) {
		t.Errorf("the card recommends %s: %q, want push, first %q", choice, why, want)
	}
	card.Review.FixRange = nil
	if _, why := readyRecommendation(card, nil); strings.Contains(why, "QA's fix") {
		t.Errorf("a card of a whole review names QA's fix: %q", why)
	}
}

// Your end of the loop of QA's fix between rounds (the writer fixed the
// narrow round's P2, and the next round waits) keeps what the review before
// the fix left, as the loop's other ends do: the summary, at the writer's
// fix that no round reviewed, keeps that review's P3 under KNOWN beside the
// P2 fixed after, and names the range the loop's last round reviewed, which
// the card says.
func TestEndingTheLoopOfQAsFixBetweenRoundsKeepsTheEarlierKnownAndTheRange(t *testing.T) {
	answers := rounds(3, result())
	answers[0], answers[1] = result(nitFinding), result(unitFinding) // round 1 leaves a P3; the fix's round finds a P2
	r := newQARig(t, answers...)
	task, head := r.reviewedQATask("PR-12474")
	r.toQAFix(task, head)
	r.writerFixesQA(task, 1, head, fixedCredit(1), nil)
	r.toWriter(task, 2)
	fix := r.rv.calls()[1].HeadSHA
	r.magnum.set("magnum reviews example/shop#9 now")
	r.writerFixes(task, 2, fixedCredit(2), nil)
	fixed := r.git(r.copyDir, "rev-parse", "HEAD")
	r.run(8, func() bool { return r.reload(task.ID).WaitsWho == waitMagnum })
	if got := r.reload(task.ID); got.HeadSHA != fixed || len(r.rv.calls()) != 2 {
		t.Fatalf("task at %s after %d rounds, want the next round waiting at the writer's fix %s", short(got.HeadSHA), len(r.rv.calls()),
			short(fixed))
	}
	r.finish(task.ID)
	r.magnum.set("")
	r.run(4, func() bool { return r.reload(task.ID).Stage != "local_review" })
	sum := r.summary(task.ID)
	if sum.Exit != exitByYou || sum.Head != fixed || !slices.Equal(titlesOf(sum.Leftovers), []string{nitFinding.Title}) ||
		!slices.Equal(titlesOf(sum.FixedAfter), []string{unitFinding.Title}) || sum.FixRange == nil || sum.FixRange.From != head ||
		sum.FixRange.Head != fix {
		t.Fatalf("summary %+v (fix range %+v), want your end at %s keeping round 1's P3 and the range %s..%s", sum, sum.FixRange,
			short(fixed), short(head), short(fix))
	}
	_, why := readyRecommendation(ReadyCardFile{Head: fixed, Review: sum}, nil)
	for _, want := range []string{"the local review re-reviewed QA's fix alone (" + short(head) + ".." + short(fix) + ", 1 file)",
		"with 1 finding still open, unfixed (KNOWN)"} {
		if !strings.Contains(why, want) {
			t.Errorf("the card's recommendation %q lacks %q", why, want)
		}
	}
}

// A clean end of the loop of QA's fix keeps what the review before the fix
// left: its round read the fix alone, so the earlier review's P3 stays under
// KNOWN beside the range.
func TestACleanEndOfTheLoopOfQAsFixKeepsTheEarlierKnown(t *testing.T) {
	r := newQARig(t, result(nitFinding), result()) // round 1 leaves a P3; the fix's round is clean
	task, head := r.reviewedQATask("PR-12475")
	r.toQAFix(task, head)
	r.writerFixesQA(task, 1, head, fixedCredit(1), nil)
	fix := r.toQAAt(task, 2)
	if sum := r.summary(task.ID); sum.Exit != registry.ExitClean || sum.Head != fix || sum.FixRange == nil ||
		!slices.Equal(titlesOf(sum.Leftovers), []string{nitFinding.Title}) {
		t.Fatalf("summary %+v (fix range %+v), want the clean end at %s keeping round 1's P3", sum, sum.FixRange, short(fix))
	}
}

// A loop of QA's fix whose check read the whole change once stays whole to
// its end: the writer's fix of the narrow round's P2 passes the bound, so the
// next round reviews the whole change, and the round after the writer took
// it back within the bound still does.
func TestALoopOfQAsFixThatWentWholeStaysWhole(t *testing.T) {
	answers := rounds(4, result())
	answers[1], answers[2] = result(capFinding(1, "P2")), result(capFinding(2, "P2"))
	r := newQARig(t, answers...)
	task, head := r.reviewedQATask("PR-12476")
	r.toQAFix(task, head)
	r.writerFixesQA(task, 1, head, fixedCredit(1), nil)
	r.toWriter(task, 2)
	big := fixedCredit(2)["app/credit.rb"]
	for i := range fixRangeLines + 10 {
		big += fmt.Sprintf("LIMIT_%d = %d\n", i, i)
	}
	r.writerFixes(task, 2, map[string]string{"app/credit.rb": big}, nil)
	r.toWriter(task, 3)
	r.writerFixes(task, 3, fixedCredit(3), nil)
	r.toQAAt(task, 4)
	calls := r.rv.calls()
	if calls[1].BaseSHA != head || calls[2].BaseSHA != calls[0].BaseSHA || calls[3].BaseSHA != calls[0].BaseSHA {
		t.Fatalf("the loop's rounds start at %s, %s, %s; want %s, then the whole change from %s twice", short(calls[1].BaseSHA),
			short(calls[2].BaseSHA), short(calls[3].BaseSHA), short(head), short(calls[0].BaseSHA))
	}
	if c := r.fixReviewOf(task.ID).Check; c == nil || c.Kind != fixFull || c.Head != calls[2].HeadSHA {
		t.Errorf("the newest check %+v, want round 2's, full", c)
	}
	if sum := r.summary(task.ID); sum.FixRange != nil {
		t.Errorf("summary %+v, want a whole end with no fix range", sum)
	}
}

// QA's fix commits followed by a merge (the writer merged the base after its
// fix) are no fix's range: the round after it reviews the whole change.
func TestAQAFixFollowedByAMergeGetsTheWholeChangeReviewed(t *testing.T) {
	r := newQARig(t)
	task, head := r.reviewedQATask("PR-12477")
	r.toQAFix(task, head)
	r.moveMaster("README", "shop, now with a base change\n")
	r.clock.Add(time.Minute)
	r.commit(task.JiraKey+" fixes what QA found", fixedCredit(1))
	r.git(r.copyDir, "fetch", "--quiet", "origin")
	r.git(r.copyDir, "merge", "--quiet", "--no-edit", "origin/master")
	r.writerFixesQA(task, 1, head, nil, nil)
	fix := r.toQAAt(task, 2)
	calls := r.rv.calls()
	if again := calls[1]; again.HeadSHA != fix || again.BaseSHA == head || strings.Contains(again.Body, "QA's fix") {
		t.Fatalf("the round after the fix: %s..%s, want the whole change, not from %s", short(again.BaseSHA), short(again.HeadSHA), short(head))
	}
	if c := r.fixReviewOf(task.ID).Check; c == nil || c.Kind != fixFull || !strings.Contains(c.Why, "hold a merge") {
		t.Fatalf("the check %+v, want full: a merge among its commits", c)
	}
}

// No second opinion follows a round of QA's fix alone, whatever weighs for
// one (second_judge "always", the watch's judge on Codex, no opinion spent):
// the change before the fix passed, and an event says so.
func TestNoSecondOpinionFollowsARoundOfQAsFixAlone(t *testing.T) {
	r := newQARig(t)
	task, head := r.reviewedQATask("PR-12478")
	r.cfg.Factory.LocalReview.SecondJudge = config.FactorySecondJudgeAlways
	r.toQAFix(task, head)
	r.writerFixesQA(task, 1, head, fixedCredit(1), nil)
	fix := r.toQAAt(task, 2)
	if calls := r.rv.calls(); len(calls) != 2 || calls[1].BaseSHA != head {
		t.Fatalf("rounds %+v, want the fix's range alone and no second opinion", roundsOf(calls))
	}
	want := "no second opinion after round 1 (cycle 2): it reviewed QA's fix alone (" + short(head) + ".." + short(fix) + ")"
	if evs := r.reviewEvents(task.ID, registry.PhaseInfo, want); len(evs) != 1 {
		t.Errorf("review events %+v, want one saying %q", r.events(task.ID, "review"), want)
	}
}

// A QA fix at a head the local review never passed (no review-summary.json
// there: QA ran with no loop of the review before it) has no passed review
// to start a range at: the round after it reviews the whole change, and no
// check of a range is made.
func TestAQAFixAtAHeadNoReviewPassedGetsTheWholeChangeReviewed(t *testing.T) {
	r := newQARig(t)
	task, head := r.qaTask("PR-12479")
	r.toQAFix(task, head)
	r.writerFixesQA(task, 1, head, fixedCredit(1), nil)
	fix := r.toQAAt(task, 1)
	if calls := r.rv.calls(); calls[0].HeadSHA != fix || calls[0].BaseSHA == head || strings.Contains(calls[0].Body, "QA's fix") {
		t.Fatalf("the round after the fix: %s..%s, want the whole change", short(calls[0].BaseSHA), short(calls[0].HeadSHA))
	}
	if rec := r.fixReviewOf(task.ID); rec.Start != "" || rec.Check != nil {
		t.Errorf("%s %+v, want QA's fix recorded and no range checked", fixReviewFile, rec)
	}
}

// A review that passed with fixes no round reviewed (here at the cap, past
// the task's go-ons: FIXED AFTER) passed no head clean: QA's fix after it
// gets the whole change reviewed, the writer's fixes at the cap with it,
// and the check says why.
func TestAQAFixAfterAPassWithFixesNoRoundReviewedGetsTheWholeChange(t *testing.T) {
	r := newQARig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...), result())
	r.shortCap(1)
	task, _ := r.reviewTask("PR-12480")
	r.taskFile(task.ID, acceptanceFile, qaAcceptance)
	first := r.toFixPrompt(task, 1)
	r.writerFixes(task, first.N, fixedCredit(1), nil)
	last := r.toFixPrompt(task, 2)
	r.writerFixes(task, last.N, fixedCredit(2), nil)
	fixed := r.toQAAt(task, 2)
	if sum := r.summary(task.ID); sum.Exit != exitCapFixed || sum.Head != fixed || len(sum.FixedAfter) != 2 {
		t.Fatalf("summary %+v, want the pass after the cap at %s with 2 findings fixed after", sum, short(fixed))
	}
	r.toQAFix(task, fixed)
	r.writerFixesQA(task, 1, fixed, fixedCredit(3), nil)
	fix := r.toQAAt(task, 3)
	if again := r.rv.calls()[2]; again.HeadSHA != fix || again.BaseSHA == fixed || strings.Contains(again.Body, "QA's fix") {
		t.Fatalf("the round after QA's fix: %s..%s, want the whole change, not from %s", short(again.BaseSHA), short(again.HeadSHA),
			short(fixed))
	}
	want := "the review passed at " + short(fixed) + " with 2 findings fixed after its last round (FIXED AFTER), which no round reviewed"
	if c := r.fixReviewOf(task.ID).Check; c == nil || c.Kind != fixFull || c.Why != want || c.Head != fix {
		t.Fatalf("the check %+v, want full: %s", c, want)
	}
	if evs := r.eventsWith(task.ID, "review", "reviews the whole change: "+want); len(evs) != 1 {
		t.Errorf("review events %+v, want one saying why the round reviews the whole change", r.events(task.ID, "review"))
	}
}

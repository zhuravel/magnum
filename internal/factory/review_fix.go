package factory

// A fix's re-review covers the fix (the operator's choice of 2026-11-26,
// after a comparison with another factory: whole-branch reviews after fixes
// took about a third of its time, and one such review after a one-line fix
// made 28 changes in 26 files after QA). After QA's fix the task goes back
// to the local review (closeQAFix, which records the fix: noteQAFix), and
// the rounds of the loop that starts there review the fix's range alone:
// the commits from the head the local review passed (review-summary.json,
// one of passedExits), the one QA walked, to the round's head. Such a round
// is a full round of the watch's review roles (later_without after the
// loop's first round) whose case starts at that head (LocalCase.BaseSHA),
// so every role's prompt takes `git diff <passed>..<head>` as the change
// and the review boundary, as a fix cycle's local rounds take a fixer's
// commits, and its description names the range in the factory's words
// before the plan (fixReviewBody). Its cycle, its findings, the loop's cap
// and max_rounds are a round's as any. Before each such round, once it may
// start (with the read of the base on GitHub: roundBase), the factory reads
// git in a repository of its own with the copy's objects (checkFixRange),
// and the round reviews the whole change, as before, with an event saying
// why, when the range is no fix's:
//   - the review passed with fixes no round reviewed (its summary's FIXED
//     AFTER: unreviewedFixes), so no round passed its head clean;
//   - the head the review passed is not an ancestor of the round's head, or
//     a merge is among the commits since;
//   - the range changes more than fixRangeFiles files or fixRangeLines code
//     lines (codeLines: the delta check's count), git shows no line of one
//     of its files (but a modified binary file), or it changes none;
//   - more than fixRangeUnseen of its files are outside the change the
//     passed review read (the files the passed head changes from where the
//     change starts on GitHub).
//
// A loop whose check read the whole change once stays whole to its end.
// fix-review.json records QA's fix and the loop's newest check before the
// round begins, so a restart and a round that runs again in its cycle
// decide alike. No second opinion follows a round of the range
// (decideSecond), and the loop's end keeps what the review before the fix
// left (withFix, through withSecond), with the check for the ready card.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/gitx"
)

// fixReviewFile is fix-review.json in the task's directory: QA's newest fix
// and the check of the loop that re-reviews it (fixReview).
const fixReviewFile = "fix-review.json"

// The bounds of a QA fix's range that a round reviews alone (fixRangeKind):
// at most this many files, code lines (codeLines) and files outside the
// change the passed review read.
const (
	fixRangeFiles  = 10
	fixRangeLines  = 200
	fixRangeUnseen = 3
)

// The kinds of a fix range's check (FixRange.Kind).
const (
	fixNarrow = "narrow" // the round reviews the range alone
	fixFull   = "full"   // the round reviews the whole change, as before
)

// FixRange is the check of a round of the local review after QA's fix
// (review_fix.go): the range from From, the head the local review passed
// and QA walked, to Head, the round's; Run, the QA run whose defects the fix
// fixed; what the check made of it (Kind: narrow, the round reviews the
// range alone, or full, the whole change); for a narrow one the range's
// Files, its code Lines and its files outside the change the passed review
// read (Unseen); and Why a full one is no fix's range.
type FixRange struct {
	From   string   `json:"from"`
	Head   string   `json:"head"`
	Run    int      `json:"run"`
	Kind   string   `json:"kind"`
	Files  []string `json:"files,omitempty"`
	Lines  int      `json:"lines,omitempty"`
	Unseen []string `json:"unseen,omitempty"`
	Why    string   `json:"why,omitempty"`
}

// fixReview is fix-review.json: QA's newest fix (noteQAFix: its Run, From,
// the head that run walked, and Fix, the fix's head), and the loop that
// re-reviews it: the head of its first round (Start, "" before it began),
// its newest round's check (Check) and the summary of the review that passed
// at From (Carried), which the loop's end keeps (withFix).
type fixReview struct {
	Run     int           `json:"run"`
	From    string        `json:"from"`
	Fix     string        `json:"fix"`
	Start   string        `json:"start,omitempty"`
	Check   *FixRange     `json:"check,omitempty"`
	Carried ReviewSummary `json:"carried"`
}

// readFixReview reads fix-review.json in dir; ok is false when there is
// none, or it does not parse, or it names no fix.
func readFixReview(dir string) (fixReview, bool) {
	var rec fixReview
	b, err := os.ReadFile(filepath.Join(dir, fixReviewFile))
	if err != nil || json.Unmarshal(b, &rec) != nil || rec.From == "" || rec.Fix == "" {
		return fixReview{}, false
	}
	return rec, true
}

// noteQAFix records QA's fix of run's defects at head fix in the task
// directory dir (closeQAFix), for the local review's next loop. A record of
// that fix is kept as it is, with its loop's check: a move to the review
// that was lost is made again.
func noteQAFix(dir string, run qaRun, fix string) error {
	if rec, ok := readFixReview(dir); ok && rec.Run == run.N && rec.From == run.Head && rec.Fix == fix {
		return nil
	}
	return writeJSON(filepath.Join(dir, fixReviewFile), fixReview{Run: run.N, From: run.Head, Fix: fix})
}

// fixRound is what QA's fix makes of a round of the local review: the
// record (rec), and either the check its loop made at the round's head
// already (decided: a restart before the round began, a round that runs
// again in its cycle) or a check to make (check), the loop's first when
// first; whole says why a first round's check is full before any read (the
// passed review left fixes no round reviewed: unreviewedFixes).
// The zero value: the round reviews the whole change, as before.
type fixRound struct {
	rec     fixReview
	decided *FixRange
	check   bool
	first   bool
	whole   string
}

// fixRoundOf is what QA's fix, recorded in the task directory dir, makes of
// the round to start at head in loop (its cycles so far, the round's own
// cycle among them when it runs again): a fresh loop's first round at the
// fix's head, while the review's end before it (review-summary.json, one of
// passedExits) is at the head QA walked, is checked (full at once when that
// review left fixes no round reviewed), and so is each later round of the
// loop that began there while the loop's newest check read the range alone.
func fixRoundOf(dir string, loop []registry.Cycle, head string) fixRound {
	rec, ok := readFixReview(dir)
	if !ok || head == "" {
		return fixRound{}
	}
	sum, passed := passedSummary(dir, rec.From)
	inLoop := len(loop) > 0 && rec.Start != "" && loop[0].HeadBefore == rec.Start
	first := len(loop) == 0 && rec.Fix == head && passed
	switch {
	case !inLoop && !first:
		return fixRound{}
	case rec.Check != nil && rec.Check.Head == head && (inLoop || rec.Start == head):
		c := *rec.Check
		return fixRound{rec: rec, decided: &c}
	case inLoop && (rec.Check == nil || rec.Check.Kind != fixNarrow):
		return fixRound{} // the loop read the whole change once: it stays whole
	}
	fx := fixRound{rec: rec, check: true, first: first}
	if first {
		fx.whole = unreviewedFixes(sum)
	}
	return fx
}

// passedSummary is review-summary.json in dir when the local review passed
// at head: it ends there with one of passedExits.
func passedSummary(dir, head string) (ReviewSummary, bool) {
	sum, ok := readSummary(dir)
	return sum, ok && head != "" && sum.Head == head && slices.Contains(passedExits, sum.Exit)
}

// unreviewedFixes says why a review that passed at its summary's head (sum)
// is no start of a fix's range ("" when it is): its loop ended on the
// writer's fixes of its last round's findings, which no round reviewed
// (FIXED AFTER: a pass after the cap, your end between rounds, or one a
// base merge's narrow round or a loop of QA's fix carried), so the head is
// one no round passed clean, and a range from it would leave those fixes
// unreviewed for good. The whole change is reviewed instead, those fixes
// with it, as every head after QA's fix was before.
func unreviewedFixes(sum ReviewSummary) string {
	if len(sum.FixedAfter) == 0 {
		return ""
	}
	return fmt.Sprintf("the review passed at %s with %s fixed after its last round (FIXED AFTER), which no round reviewed",
		short(sum.Head), plural(len(sum.FixedAfter), "finding"))
}

// baseAndFix is roundBase with QA's fix (fx: fixRoundOf) of round `round`
// of task t in copy c at head: the base the round's diff starts at on
// GitHub, and the check of the fix's range when the round reviews it alone
// (nil when it reviews the whole change). A check to make runs in the
// repository of the factory's own the base was read in (checkFixRange), or
// is full at once with its why (fx.whole), and is recorded with its event
// before the round begins (recordFixRange).
func (e *Engine) baseAndFix(ctx context.Context, t registry.Task, c Copy, repo config.FactoryRepo, fx fixRound, head string,
	round int) (string, *FixRange, error) {
	var checked *FixRange
	var also func(iso string, b gitHubBase) error
	if fx.check && fx.whole == "" {
		also = func(iso string, b gitHubBase) error {
			fr, err := e.checkFixRange(ctx, iso, b, fx.rec, head)
			checked = &fr
			return err
		}
	}
	base, err := e.roundBase(ctx, t, c, repo, head, round, also)
	if err != nil {
		return "", nil, err
	}
	if fx.check && fx.whole != "" {
		checked = &FixRange{From: fx.rec.From, Head: head, Run: fx.rec.Run, Kind: fixFull, Why: fx.whole}
	}
	if checked != nil {
		if err := e.recordFixRange(ctx, t, fx, *checked, round); err != nil {
			return "", nil, err
		}
		fx.decided = checked
	}
	if fx.decided == nil || fx.decided.Kind != fixNarrow {
		return base, nil, nil
	}
	return base, fx.decided, nil
}

// checkFixRange checks the range of rec's fix to head, the round's, in iso,
// a repository of the factory's own with the copy's objects, where b is
// where the change starts on GitHub (roundBase's read): see the file's
// comment. A read git cannot make is a full round with why; only the end of
// ctx is an error.
func (e *Engine) checkFixRange(ctx context.Context, iso string, b gitHubBase, rec fixReview, head string) (FixRange, error) {
	git := e.d.Git
	fr := FixRange{From: rec.From, Head: head, Run: rec.Run}
	full := func(why string, err error) (FixRange, error) {
		if ctx.Err() != nil {
			return fr, ctx.Err()
		}
		fr.Kind, fr.Why = fixFull, why
		if err != nil {
			fr.Why += ": " + roundError(err.Error())
		}
		return fr, nil
	}
	switch on, err := git.IsAncestor(ctx, iso, rec.From, head); {
	case err != nil:
		return full("git cannot tell whether "+short(rec.From)+" is an ancestor of "+short(head), err)
	case !on:
		return full(fmt.Sprintf("%s, which the local review passed, is not an ancestor of %s", short(rec.From), short(head)), nil)
	}
	commits, err := git.CommitsAfter(ctx, iso, rec.From, head, false)
	if err != nil {
		return full("git cannot list its commits since "+short(rec.From), err)
	}
	if i := slices.IndexFunc(commits, gitx.ListedCommit.Merge); i >= 0 {
		return full(fmt.Sprintf("its commits since %s hold a merge (%s)", short(rec.From), short(commits[i].SHA)), nil)
	}
	files, err := git.DiffLines(ctx, iso, rec.From, head)
	if err != nil {
		return full("git cannot read its diff since "+short(rec.From), err)
	}
	seen, err := git.ChangedFiles(ctx, iso, b.tip, rec.From)
	if err != nil {
		return full("git cannot list the files of the change the local review passed", err)
	}
	fr.Kind, fr.Why = fixRangeKind(&fr, files, seen)
	return fr, nil
}

// fixRangeKind decides check fr of a fix's range whose diff is files
// (gitx.DiffLines), when the change the passed review read changes seen:
// narrow within the bounds, with the range's files, code lines and files
// outside seen in fr, else full and why.
func fixRangeKind(fr *FixRange, files []gitx.FileLines, seen []gitx.FileChange) (kind, why string) {
	read := make(map[string]bool, len(seen))
	for _, f := range seen {
		read[f.Path] = true
	}
	var paths, unseen []string
	for _, f := range files {
		paths = append(paths, f.Path)
		if !read[f.Path] {
			unseen = append(unseen, f.Path)
		}
	}
	size := codeLines(files)
	switch {
	case len(files) == 0:
		return fixFull, "its commits change no file"
	case !size.Readable():
		return fixFull, "git shows no line of a file of it (a binary or a mode)"
	case len(files) > fixRangeFiles:
		return fixFull, fmt.Sprintf("it changes %d files, more than %d", len(files), fixRangeFiles)
	case size.Lines > fixRangeLines:
		return fixFull, fmt.Sprintf("it changes %d code lines, more than %d", size.Lines, fixRangeLines)
	case len(unseen) > fixRangeUnseen:
		return fixFull, fmt.Sprintf("%d of its files are outside the change the local review passed, more than %d: %s", len(unseen),
			fixRangeUnseen, filesWords(unseen))
	}
	fr.Files, fr.Lines, fr.Unseen = paths, size.Lines, unseen
	return fixNarrow, ""
}

// recordFixRange records check fr of round `round` of task t's loop of QA's
// fix (fx) before the round begins: fix-review.json with the check, and for
// the loop's first round the head it starts at and the summary of the
// review that passed before the fix, which its end keeps; then its event.
func (e *Engine) recordFixRange(ctx context.Context, t registry.Task, fx fixRound, fr FixRange, round int) error {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	rec := fx.rec
	if fx.first {
		sum, _ := readSummary(dir)
		rec.Start, rec.Carried = fr.Head, sum
	}
	rec.Check = &fr
	if err := writeJSON(filepath.Join(dir, fixReviewFile), rec); err != nil {
		return err
	}
	e.event(ctx, t.ID, "review", registry.PhaseInfo, fr.decided(round))
	return nil
}

// decided is the event of check fr of round `round`.
func (fr FixRange) decided(round int) string {
	what := fmt.Sprintf("QA's fix since %s, which the local review passed (QA run %d)", short(fr.From), fr.Run)
	if fr.Kind == fixNarrow {
		return fmt.Sprintf("%s: round %d reviews %s..%s alone (%s, %s, %d outside the change that review read)", what, round,
			short(fr.From), short(fr.Head), plural(len(fr.Files), "file"), plural(fr.Lines, "code line"), len(fr.Unseen))
	}
	return fmt.Sprintf("%s: round %d at %s reviews the whole change: %s", what, round, short(fr.Head), fr.Why)
}

// scope is what a round that reviews fr's range alone says it reviews, in
// its begin event and in the task's wait while it runs.
func (fr FixRange) scope() roundScope {
	what := fmt.Sprintf("QA's fix alone: %s..%s", short(fr.From), short(fr.Head))
	return roundScope{begin: "; " + what, wait: " (" + what + ")"}
}

// fixReviewBody is the description of a round that reviews QA's fix alone
// (fr, its check): the factory's words naming the range, then the plan of
// the whole change (plan), for context.
func fixReviewBody(fr FixRange, plan string) string {
	return fmt.Sprintf("QA's fix, reviewed alone. The factory's local review passed this change at %s. QA then walked its pages there "+
		"and found defects that block (QA run %d), and the writer fixed them: the commits from %s to %s are that fix, with the writer's "+
		"fixes of this review's findings when it had any, and they are this round's diff. The change up to %s passed the review; its "+
		"plan follows, for context. A step of the plan that this diff does not show is not missing: it is in the change up to %s, "+
		"which the review read before. This paragraph is the factory's.\n\n%s", short(fr.From), fr.Run, short(fr.From), short(fr.Head),
		short(fr.From), short(fr.From), plan)
}

// fixNarrowAt is the check of a round at head that reviewed QA's fix alone
// (fix-review.json's newest check names head, narrow); ok is false for any
// other round.
func fixNarrowAt(dir, head string) (FixRange, bool) {
	rec, ok := readFixReview(dir)
	if !ok || head == "" || rec.Check == nil || rec.Check.Head != head || rec.Check.Kind != fixNarrow {
		return FixRange{}, false
	}
	return *rec.Check, true
}

// withFix is sum, the end of a loop, with QA's fix whose range the loop's
// last round reviewed alone (fix-review.json: the loop began at the fix's
// head, and its newest check, at the head of the loop's last round, is
// narrow): the check, for the ready card, and what the review that passed
// before the fix left that sum lacks (keptFrom), since the loop read the fix
// alone. The check is read at the last round's head, never at sum's, so
// every end of the loop keeps them alike: a clean or an oscillating end, the
// round limit's or yours at a round's end (sum at the round's head), and
// yours between rounds or a pass after the cap (sum at the writer's fix of
// that round's findings, which no round reviewed). Any other sum is
// returned as it is.
func withFix(dir string, loop []registry.Cycle, sum ReviewSummary) ReviewSummary {
	rec, ok := readFixReview(dir)
	if !ok || len(loop) == 0 || rec.Start == "" || loop[0].HeadBefore != rec.Start {
		return sum
	}
	fr, ok := fixNarrowAt(dir, loop[len(loop)-1].HeadBefore)
	if !ok {
		return sum
	}
	sum = keptFrom(sum, rec.Carried)
	sum.FixRange = &fr
	return sum
}

// cardWords are the ready card's words of a loop that reviewed QA's fix
// alone (fr, nil for none): its range and its files.
func (fr *FixRange) cardWords() string {
	if fr == nil || fr.Kind != fixNarrow {
		return ""
	}
	return fmt.Sprintf("the local review re-reviewed QA's fix alone (%s..%s, %s)", short(fr.From), short(fr.Head), plural(len(fr.Files), "file"))
}

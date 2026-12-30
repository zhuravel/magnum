package engine

// The work a refused round leaves (DECISIONS "The fallback judge gets what a
// refused round finished"). A refusal flags the PR and ends its round before
// the judge posts (onRefused), and no round of the PR runs that kind's roles
// again, so what they had finished would reach nobody. keepRefused saves, as
// the refused round ends, what the next round would overwrite or empty: the
// judge's own pass and the files it wrote in its scratch folder. earlierWork
// then gives the PR's next round, on whatever head, the finished reports no
// judge has decided and that folder (pipeline.RoundInput.Earlier), until a
// judge that got them posts a review (settleEarlier).
//
// The kind that refused reads none of it: its roles stay out of every round
// of the flagged PR (withoutKind).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Events of the work a refused round left.
const (
	EventEarlierKept   = "round.earlier_kept"   // a refused round's work was saved for the fallback judge
	EventEarlierJudged = "round.earlier_judged" // a judge that got it posted a review
)

// ownPassLimit is the largest own pass of a judge that keepRefused copies.
const ownPassLimit = 1 << 20

// kvPREarlierJudged holds the refused run (CodexFlag.Run) whose round's work
// a later judge of the PR has decided.
func kvPREarlierJudged(prID int64) string { return fmt.Sprintf("pr.%d.earlier_judged", prID) }

// kvPREarlierFiles holds the refused run whose judge's files keepRefused put
// in pipeline.EarlierFilesDir: a folder of that name is nothing else's.
func kvPREarlierFiles(prID int64) string { return fmt.Sprintf("pr.%d.earlier_files", prID) }

// refusedWork is a refused round as the registry holds it.
type refusedWork struct {
	flag  CodexFlag
	round int
	runs  []store.Run // the PR's runs, oldest first
}

// refusedWorkOf is the round PR prID's own flag names, when a refusal in it
// set the flag and its judge posted nothing. ok is false for a PR without
// such a round: no flag, one set by hand, through the stack links or by a
// fix job, or a flag magnum could not read.
func (e *Engine) refusedWorkOf(ctx context.Context, prID int64) (refusedWork, bool) {
	f, ok := e.codexOwnFlag(ctx, prID)
	if !ok || f.unread || f.Run == "" {
		return refusedWork{}, false
	}
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read a refused round's runs", "pr", prID)
		return refusedWork{}, false
	}
	i := slices.IndexFunc(runs, func(r store.Run) bool { return r.ID == f.Run })
	if i < 0 || !ofReviewRound(runs[i].Kind) {
		return refusedWork{}, false
	}
	w := refusedWork{flag: f, round: runs[i].Round, runs: runs}
	if slices.ContainsFunc(runs, func(r store.Run) bool { return r.Round == w.round && e.isJudge(r.Role) && decided(r) }) {
		return refusedWork{}, false
	}
	return w, true
}

// began is when the refused round's first run was made: what its judge's
// scratch folder held before is not this round's.
func (w refusedWork) began() time.Time {
	i := slices.IndexFunc(w.runs, func(r store.Run) bool { return r.Round == w.round && ofReviewRound(r.Kind) })
	if i < 0 {
		return time.Time{}
	}
	return w.runs[i].CreatedAt
}

// ofReviewRound reports whether kind is a run of a review round.
func ofReviewRound(kind string) bool {
	switch kind {
	case pipeline.KindInitial, pipeline.KindRereview, pipeline.KindRecovery, pipeline.KindContinue, store.RunOwnPass, store.RunNudge:
		return true
	}
	return false
}

// decided reports whether judge run r ended its round with a verdict on the
// round's own reports: a refusal read later in its session flags the PR with
// a run whose round nothing was lost of.
func decided(r store.Run) bool {
	return r.Kind != store.RunOwnPass && r.State == store.RunVerified &&
		slices.Contains([]string{pipeline.OutcomePosted, pipeline.OutcomeReplied, pipeline.OutcomeHeld}, deref(r.Outcome))
}

// finished reports whether run r left a report its round verified.
func finished(r store.Run) bool {
	return r.State == store.RunVerified && deref(r.Outcome) == pipeline.ReportOK && deref(r.ReportPath) != ""
}

// reports are the reports the refused round finished: each reviewer's latest,
// unless its role ran again in a later round, and the judge's own pass where
// keepRefused saved it. A run's file is looked for in the report folder of
// its head as this machine names it (reviewDir), since a row can name
// another machine's.
func (w refusedWork) reports(e *Engine, reviewDir func(head string) string) []agents.Report {
	var out []agents.Report
	add := func(role, label, path, head string) {
		if path = pipeline.EarlierReportFile(path); path == "" {
			return
		}
		out = append(out, agents.Report{Role: role, Label: label, Path: path, Status: pipeline.ReportOK, Earlier: textx.ShortSHA(head)})
	}
	seen := map[string]bool{}
	for _, r := range slices.Backward(w.runs) { // the latest first
		judge := e.isJudge(r.Role)
		if !ofReviewRound(r.Kind) || judge != (r.Kind == store.RunOwnPass) || seen[r.Role] || r.Round < w.round {
			continue
		}
		if r.Round > w.round {
			seen[r.Role] = true // on the same head it wrote over the refused round's report
			continue
		}
		if !finished(r) {
			continue
		}
		seen[r.Role] = true
		if judge {
			add(r.Role, r.Role+"'s own pass", filepath.Join(reviewDir(r.TargetSHA), pipeline.EarlierOwnPass(r.Role)), r.TargetSHA)
			continue
		}
		add(r.Role, "", filepath.Join(reviewDir(r.TargetSHA), filepath.Base(*r.ReportPath)), r.TargetSHA)
	}
	slices.Reverse(out) // in the order the round started them
	return out
}

// earlierWork is what the PR's refused round left for the round job starts
// (RoundInput.Earlier); nil when it left nothing, or a later judge decided
// it. A replay, and the factory's round of its own copy, gets none. Nor does
// a round that answers one thing alone on an unchanged head (replies, a red
// CI, the reports that came late), or a continued one, whose judge goes on
// from the prompt it had: the next full round does.
func (e *Engine) earlierWork(ctx context.Context, job *roundJob, rs roundSetup) *pipeline.EarlierWork {
	if job.evalHead != "" || job.local != nil ||
		rs.replies > 0 || rs.ciRed || rs.complete != nil || rs.kind == kindContinue {
		return nil
	}
	w, ok := e.refusedWorkOf(ctx, job.pr.ID)
	if !ok {
		return nil
	}
	if done, _ := e.getKV(ctx, kvPREarlierJudged(job.pr.ID)); done == w.flag.Run {
		return nil
	}
	out := &pipeline.EarlierWork{Round: w.round, RunID: w.flag.Run, Reports: w.reports(e, e.reviewDirOf(job))}
	if run, _ := e.getKV(ctx, kvPREarlierFiles(job.pr.ID)); run == w.flag.Run {
		if dir := filepath.Join(e.reviewDirOf(job)(w.flag.Head), pipeline.EarlierFilesDir); isDir(dir) {
			out.Files = dir
		}
	}
	if len(out.Reports) == 0 && out.Files == "" {
		return nil
	}
	return out
}

// reviewDirOf gives the report folder of each head of job's PR.
func (e *Engine) reviewDirOf(job *roundJob) func(head string) string {
	return func(head string) string {
		return e.d.Layout.ReviewDir(job.repo.Owner, job.repo.Name, job.pr.Number, head)
	}
}

func isDir(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.IsDir()
}

// keepRefused saves what the next round of a PR a refusal just flagged (f)
// would lose, before its panes' scratch folders are emptied (tidyRound): the
// judge's finished own pass under a name no round writes
// (pipeline.EarlierOwnPass), and in pipeline.EarlierFilesDir the small text
// files of the judge's scratch folder with an own pass it did not finish.
// Only for a PR whose fallback judge goes on. Best effort: what cannot be
// saved is a log line, and the round's end goes on.
func (e *Engine) keepRefused(ctx context.Context, job *roundJob, f CodexFlag) {
	if f.Fallback == "" || job.evalHead != "" || job.local != nil || e.d.DryRun {
		return
	}
	w, ok := e.refusedWorkOf(ctx, job.pr.ID)
	if !ok || w.flag.Run != f.Run {
		return
	}
	reviewDir := e.reviewDirOf(job)
	files, free := e.keepFiles(ctx, job, w, reviewDir(f.Head))
	partial, err := e.keepOwnPasses(w, reviewDir, free)
	if err != nil {
		e.log.Warn("refused round: keep the judge's own pass", "pr", job.pr.ID, "err", err)
	}
	if partial {
		files++
	}
	if files > 0 {
		e.setKV(ctx, kvPREarlierFiles(job.pr.ID), f.Run)
	}
	reports := w.reports(e, reviewDir)
	if len(reports) == 0 && files == 0 {
		return
	}
	names := make([]string, 0, len(reports))
	for _, r := range reports {
		names = append(names, cmp.Or(r.Label, r.Role))
	}
	what := textx.Plural(files, "1 file of its judge", fmt.Sprintf("%d files of its judge", files))
	if len(names) > 0 {
		what = "the finished reports (" + strings.Join(names, ", ") + ") and " + what
	}
	e.event(ctx, "info", prSubject(job.repo, job.pr.Number), EventEarlierKept,
		fmt.Sprintf("round %d was refused before its judge posted: %s wait for %s", w.round, what, f.Fallback),
		map[string]any{"round": w.round, "run": f.Run, "head": f.Head, "reports": names, "files": files})
}

// keepFiles copies the small text files of the refused round's judge to
// pipeline.EarlierFilesDir of report folder dir, in place of whatever has
// that name, and returns how many. free is false when something of that name
// stays, so nothing may be added to it.
func (e *Engine) keepFiles(ctx context.Context, job *roundJob, w refusedWork, dir string) (files int, free bool) {
	if err := e.dropEarlierFiles(ctx, prSubject(job.repo, job.pr.Number), dir); err != nil {
		e.log.Warn("refused round: make room for the judge's files", "pr", job.pr.ID, "err", err)
		return 0, false
	}
	for _, r := range slices.Backward(w.runs) {
		if r.Round != w.round || !e.isJudge(r.Role) || r.SessionID == nil {
			continue
		}
		kept, err := e.d.Agents.KeepScratch(ctx, *r.SessionID, w.began(), dir, pipeline.EarlierFilesDir)
		if err != nil {
			e.log.Warn("refused round: keep the judge's files", "pr", job.pr.ID, "run", r.ID, "err", err)
		}
		return len(kept.Files), true
	}
	return 0, true
}

// dropEarlierFiles removes pipeline.EarlierFilesDir of report folder dir,
// itself and not what a link in its place names.
func (e *Engine) dropEarlierFiles(ctx context.Context, subject, dir string) error {
	if !isDir(dir) {
		return fmt.Errorf("%s is not a directory", dir)
	}
	work := func(what, path string) (func(), bool) { return e.scratchWork(what, path, false) }
	folder := scratch.Folder{Name: pipeline.EarlierFilesDir, Path: filepath.Join(dir, pipeline.EarlierFilesDir)}
	return scratch.RemoveReportFolder(dir, folder, work, e.scratchSteps(context.WithoutCancel(ctx), subject))
}

// keepOwnPasses copies the own passes of the refused round's judge out of the
// way of the next round's, which takes their file: the last one it finished,
// on whatever head of the round, beside that head's reports, and one it did
// not finish on the refused head among its files, when addFile allows it
// (partial). A head's file is its latest pass's.
func (e *Engine) keepOwnPasses(w refusedWork, reviewDir func(head string) string, addFile bool) (partial bool, err error) {
	var errs []error
	seen, kept := map[string]bool{}, false
	for _, r := range slices.Backward(w.runs) {
		if r.Round != w.round || r.Kind != store.RunOwnPass || !e.isJudge(r.Role) || seen[r.TargetSHA] {
			continue
		}
		seen[r.TargetSHA] = true
		dir, name := reviewDir(r.TargetSHA), pipeline.EarlierOwnPass(r.Role)
		switch {
		case finished(r) && !kept:
			kept = true
			_, err := copyOwnPass(dir, name, ownPassLimit, func(s string) string { return s })
			errs = append(errs, err)
		case !finished(r) && r.TargetSHA == w.flag.Head && addFile:
			ok, err := copyOwnPass(dir, filepath.Join(pipeline.EarlierFilesDir, name), scratch.KeepFile, scrub.Secrets)
			partial, errs = partial || ok, append(errs, err)
		}
	}
	return partial, errors.Join(errs...)
}

// copyOwnPass copies the own pass in report folder dir, at most limit bytes
// and passed through clean, to its file to; ok is false when there is none.
// What has to's name goes first, also when there is nothing to copy: it is no
// own pass of this judge.
func copyOwnPass(dir, to string, limit int64, clean func(string) string) (ok bool, err error) {
	if !isDir(dir) {
		return false, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if err := root.Remove(to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	text, err := scratch.ReadRegular(root, agents.OwnFindingsFile, limit)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(text) == 0) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := root.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return false, err
	}
	err = scratch.WriteNew(root, to, []byte(clean(string(text))))
	return err == nil, err
}

// settleEarlier ends the wait of a refused round's work once a judge that
// got it (res.Earlier) posted a review: the PR's next rounds do not get it
// again, and the copy of the refused judge's files goes. A round that ended
// otherwise (a held review a push can discard, replies alone, a failure)
// leaves both for the next one.
func (e *Engine) settleEarlier(ctx context.Context, job *roundJob, in pipeline.RoundInput, res pipeline.RoundResult) {
	if in.Earlier == nil || !res.Earlier || res.Outcome != pipeline.OutcomePosted {
		return
	}
	e.setKV(ctx, kvPREarlierJudged(job.pr.ID), in.Earlier.RunID)
	subject := prSubject(job.repo, job.pr.Number)
	e.event(ctx, "info", subject, EventEarlierJudged,
		fmt.Sprintf("round %d's judge decided what refused round %d left (%d finished reports)", res.Round, in.Earlier.Round, len(in.Earlier.Reports)),
		map[string]any{"round": res.Round, "refused_round": in.Earlier.Round, "run": in.Earlier.RunID, "reports": len(in.Earlier.Reports)})
	if in.Earlier.Files == "" {
		return
	}
	e.delKV(ctx, kvPREarlierFiles(job.pr.ID))
	if err := e.dropEarlierFiles(ctx, subject, filepath.Dir(in.Earlier.Files)); err != nil {
		e.log.Warn("remove a refused judge's files", "path", in.Earlier.Files, "err", err)
	}
}

package engine

// The self-improving loop's schedule (DECISIONS "Learn jobs run one at a
// time" and "The editor runs after a retro with new general evidence"), its
// fifth stage. The learn jobs, the retro, a notes curation, a skill edit
// and the gate of a skill proposal, each run in a goroutine of their own,
// one at a time: a start holds learnMu while it checks that no other learn
// job runs and marks its own running, so the daily retro waits for a
// curation (and the other way round) instead of both driving agents at
// once, and the gate replays nothing while an edit writes. The editor runs
// on its own at the loop's scan (every learnCheckEvery) once a retro stored
// new general evidence (KVLearnEvidence: a new general miss of P0 to P2 or
// a new general finding declined as wrong or over-ranked), at most once a
// local day (KVLearnEditDay), and only when nothing holds it (editWait).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/learn"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	// KVLearnEvidence marks new general evidence for the skill editor: the
	// time of the retro that stored a general miss of P0 to P2 or a general
	// finding declined as wrong or over-ranked that was not an input
	// before (store.FormatTime). The scheduled editor clears it when it
	// starts, and sets it again when its run stops short.
	KVLearnEvidence = "learn.evidence"
	// KVLearnEditDay is the local day (store.DayKey) the scheduled editor
	// last started on; it starts at most once a day.
	KVLearnEditDay = "learn.edit_day"
	// learnCheckEvery spaces the loop's scans (maybeLearnScan).
	learnCheckEvery = 10 * time.Minute
	// goProbeTimeout bounds the check that go runs in the checkout.
	goProbeTimeout = time.Minute
)

// learnRunning is the learn job running now, named, and when it started
// ("" = none): the retro, a notes curation, a notes critique, a skill edit
// (or revert) or the gate of a skill proposal.
func (e *Engine) learnRunning() (string, time.Time) {
	e.retroMu.Lock()
	retro, retroAt := e.retroCancel != nil, e.retroStarted
	e.retroMu.Unlock()
	if retro {
		return retroJob, retroAt
	}
	e.curateMu.Lock()
	curate, curateAt, repo := e.curateCancel != nil, e.curateStarted, e.curateRepo
	e.curateMu.Unlock()
	if curate {
		return "the notes curation of " + repo, curateAt
	}
	if critic, at := e.criticRunning(); critic != "" {
		return critic, at
	}
	if on, at := e.operatorRunning(); on {
		return operatorJobName, at
	}
	e.editMu.Lock()
	edit, editAt, what := e.editCancel != nil, e.editStarted, e.editWhat
	e.editMu.Unlock()
	if edit {
		return cmp.Or(what, "the skill edit"), editAt
	}
	e.gateMu.Lock()
	gate, gateAt, proposal := e.gateCancel != nil, e.gateStarted, e.gateProposal
	e.gateMu.Unlock()
	if gate {
		return fmt.Sprintf("the skill gate of proposal %d", proposal), gateAt
	}
	return "", time.Time{}
}

// learnBusy names the learn job running now ("" = none).
func (e *Engine) learnBusy() string {
	job, _ := e.learnRunning()
	return job
}

// learnOneAtATime is why a learn job may not start now, said for an
// answer: the other learn job that runs and since when ("" = none runs).
func (e *Engine) learnOneAtATime() string {
	job, since := e.learnRunning()
	if job == "" {
		return ""
	}
	return fmt.Sprintf("%s runs (started %s), and learn jobs run one at a time; ask again once it ends", job, since.Local().Format("15:04"))
}

// maybeLearnScan is the loop's scan, at most every learnCheckEvery: the
// proposals nobody decided within ProposalTTL, or that master moved under,
// expire (expireLearnProposals), a version that regressed gets a revert
// (maybeRegression, learn_revert.go), then the scheduled editor
// (maybeEdit). A dry run and `magnum daemon --once` scan nothing.
func (e *Engine) maybeLearnScan(ctx context.Context) {
	if e.d.DryRun || e.once {
		return
	}
	now := e.now()
	if !e.learnChecked.IsZero() && now.Sub(e.learnChecked) < learnCheckEvery {
		return
	}
	e.learnChecked = now
	e.expireLearnProposals(ctx)
	e.maybeRegression(ctx)
	e.maybeEdit(ctx)
}

// movedListed bounds the paths a proposal's expiry names when master moved
// under it (movedWords).
const movedListed = 6

// LearnProposalExpires is when a held or passed skill proposal expires
// unless decided (expireLearnProposals): ProposalTTL from when it began to
// wait so (WaitingSince; its making when later or unknown).
func LearnProposalExpires(p store.LearnProposal) time.Time {
	since := p.CreatedAt
	if p.WaitingSince != nil && p.WaitingSince.After(since) {
		since = *p.WaitingSince
	}
	return since.Add(ProposalTTL)
}

// expireLearnProposals expires the proposals held for the operator or
// passed for the landing that nobody can use any more, as a notes proposal
// expires: learn.expired, the worktree and the branch go, and the inputs
// stay as they are (new, for a later edit). Two things end one: nobody
// decided it within ProposalTTL of when it began to wait so
// (store.LearnProposal.WaitingSince; its making when later or unknown), and
// a master that moved under it, so that its commit no longer applies
// (masterMoved). The second expires it at this scan however young, with the
// conflicting files as its reason and in its event ("master moved:
// <files>"): the landing could only hold it again, and while it waits the
// editor does not run. A gating one is the gate's to decide; the registry
// keeps them all. One whose branch master holds already (a landing cut short
// after the fast-forward) is recorded as landed instead (learn_land.go). The
// scan, the landing tick and the operator's land request all run on the
// tick's goroutine, one after the other, so an expiry never cuts a landing
// short.
func (e *Engine) expireLearnProposals(ctx context.Context) {
	waiting, err := e.st.LearnProposals(ctx, []string{store.LearnHeld, store.LearnPassed})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "skill proposals: list the waiting ones to expire")
		return
	}
	now := e.now()
	for _, p := range waiting {
		reason, words := "nobody decided it within 7 days", p.State+" for 7 days and nobody decided it"
		var moved []string
		if now.Before(LearnProposalExpires(p)) {
			if moved = e.masterMoved(ctx, p); len(moved) == 0 {
				continue
			}
			reason = movedWords(moved)
			words = reason + "; its commit no longer applies"
		}
		if landed, ok, err := e.landedAlready(ctx, p); err != nil {
			e.warnUnlessStopped(ctx, err, "skill proposals: is an expiring one on master", "proposal", p.ID)
			continue
		} else if ok {
			if _, _, err := e.recordLanding(context.WithoutCancel(ctx), p, landed, false); err != nil {
				e.log.Warn("skill proposals: record a landing cut short", "proposal", p.ID, "err", err)
			}
			continue
		}
		got, err := e.st.DecideLearnProposal(ctx, p.ID, []string{store.LearnHeld, store.LearnPassed}, store.LearnExpired, reason, now, nil)
		if err != nil {
			if !errors.Is(err, store.ErrConflict) {
				e.log.Warn("skill proposals: expire one", "proposal", p.ID, "err", err)
			}
			continue
		}
		e.dropCandidate(ctx, p.Scratch, p.Branch)
		data := map[string]any{"proposal": got.ID, "was": p.State}
		if moved != nil {
			data["moved"] = moved
		}
		e.event(ctx, "info", learnSubject, "learn.expired", fmt.Sprintf("skill proposal %d expired: %s", p.ID, words), data)
	}
}

// masterMoved lists the paths where p's commit (its branch's tip) no longer
// applies to the checkout's master: the change it makes from its parent,
// replayed onto master, conflicts there (gitx.Client.ReplayConflicts, which
// moves no branch, index or work tree). The check runs in p's own worktree,
// never in the checkout. What it cannot try tells nothing about p: a
// worktree the loop does not own or that is gone, a branch that is not the
// loop's or is gone, and a check git fails (logged once an hour, as git
// older than 2.40 fails it); all give nil, as a proposal that still applies
// does.
func (e *Engine) masterMoved(ctx context.Context, p store.LearnProposal) []string {
	if e.landUnavailable() != "" || !e.ownWorktree(p.Scratch) || !strings.HasPrefix(p.Branch, learnBranchPrefix) {
		return nil
	}
	if _, err := os.Stat(p.Scratch); err != nil {
		return nil
	}
	git, checkout := e.d.LearnGit, e.d.Checkout
	tip, err := git.RevParse(ctx, checkout, "refs/heads/"+p.Branch)
	if errors.Is(err, gitx.ErrNoSuchRef) {
		return nil
	}
	var master string
	if err == nil {
		master, err = git.RevParse(ctx, checkout, "refs/heads/"+learnBase)
	}
	var files []string
	if err == nil {
		files, err = git.ReplayConflicts(ctx, p.Scratch, master, tip)
	}
	if err != nil {
		if e.logOnce("learn-moved-"+p.Branch, err.Error(), e.now()) {
			e.warnUnlessStopped(ctx, err, "skill proposals: does a waiting one still apply to master", "proposal", p.ID)
		}
		return nil
	}
	return files
}

// movedWords says that master moved under files, naming at most movedListed
// of them: "master moved: a, b" ("and N more" after the last named).
func movedWords(files []string) string {
	shown := files[:min(len(files), movedListed)]
	s := "master moved: " + strings.Join(shown, ", ")
	if more := len(files) - len(shown); more > 0 {
		s += fmt.Sprintf(" and %d more", more)
	}
	return s
}

// maybeEdit starts the scheduled editor when editWait lets it: it records
// the day (KVLearnEditDay) and clears the evidence mark first, so it runs
// once a day and only on evidence newer than its start.
func (e *Engine) maybeEdit(ctx context.Context) {
	if why := e.editWait(ctx); why != "" {
		return
	}
	e.setKV(ctx, KVLearnEditDay, store.DayKey(e.now()))
	e.delKV(ctx, KVLearnEvidence)
	e.startEdit(ctx, store.LearnTriggerEvidence)
}

// editWait is why the scheduled editor does not start now ("" = it may),
// in the order it checks them: [learn] editor off, nothing to run it
// (editUnavailable), no new general evidence since its last start, a start
// today already, another learn job running, a proposal that waits for the
// gate, the landing or the operator, a round of any repository in its
// judge stage (the judge is about to read its skill copy), a drain or an
// infrastructure pause, `magnum pause`, a pause of the editor's CLI, and
// go that does not run in the checkout (the format gate runs it there).
func (e *Engine) editWait(ctx context.Context) string {
	if !e.cfg.Learn.Editor {
		return "[learn] editor is off"
	}
	if why := e.editUnavailable(); why != "" {
		return why
	}
	if v, ok := e.getKV(ctx, KVLearnEvidence); !ok || v == "" {
		return "no new general miss or declined finding since the last edit"
	}
	if day, _ := e.getKV(ctx, KVLearnEditDay); day == store.DayKey(e.now()) {
		return "the editor ran today"
	}
	if job := e.learnBusy(); job != "" {
		return job + " runs"
	}
	waiting, err := e.st.LearnProposals(ctx, []string{store.LearnGating, store.LearnPassed, store.LearnHeld})
	if err != nil {
		return "the proposals cannot be read"
	}
	if len(waiting) > 0 {
		p := waiting[len(waiting)-1]
		return fmt.Sprintf("proposal %d is %s", p.ID, p.State)
	}
	if e.notesJudging(ctx, 0) {
		return "a round is in its judge stage"
	}
	if why := cmp.Or(e.holdReason(ctx), e.userPause(ctx), e.editToolPause(ctx)); why != "" {
		return why
	}
	return e.goMissing(ctx)
}

// goMissing is why go does not run in the checkout's environment, where the
// format gate runs `go test` ("" = it runs): `go version` through
// Deps.GoTest, logged once a while it fails.
func (e *Engine) goMissing(ctx context.Context) string {
	gctx, cancel := context.WithTimeout(ctx, goProbeTimeout)
	defer cancel()
	out, err := e.d.GoTest(gctx, e.d.Checkout, "go", "version")
	if err == nil {
		return ""
	}
	why := "go does not run in the checkout: " + oneLine(cmp.Or(strings.TrimSpace(lastLines(out, 1)), err.Error()), retroWhyRunes)
	if e.logOnce("learn-go", why, e.now()) {
		e.log.Warn("the scheduled skill edit waits: " + why)
	}
	return why
}

// scheduledEditStopped follows a scheduled editor run that ended with err:
// one that stopped short with inputs left (a limit, a shutdown, an agent
// that cannot start) marks the evidence again, so a later day's scan tries
// again; one that found nothing to learn from does not.
func (e *Engine) scheduledEditStopped(ctx context.Context, err error) {
	if err == nil || errors.Is(err, errNothingToLearn) {
		return
	}
	octx := context.WithoutCancel(ctx)
	if ids, ierr := e.generalEvidence(octx); ierr != nil || len(ids) == 0 {
		return
	}
	e.setKV(octx, KVLearnEvidence, store.FormatTime(e.now()))
}

// errNothingToLearn is an edit run that found no input.
var errNothingToLearn = errors.New("no new general miss or declined finding to learn from")

// generalEvidence lists the editor's inputs now (editWindow), by their
// inputs.json ids: a row no gate can replay is none, so a retro that stores
// only such rows marks no evidence and starts no edit.
func (e *Engine) generalEvidence(ctx context.Context) ([]string, error) {
	misses, declines, _, err := e.editWindow(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range misses {
		out = append(out, learn.MissInputID(m.ID))
	}
	for _, d := range declines {
		out = append(out, learn.DeclineInputID(d.ID))
	}
	return out, nil
}

// editWindow is the editor's evidence a gate can replay: editorEvidence's
// rows whose PR passes the corpus's test (noReplay: a watch covers its
// repository and Codex did not flag it), each list newest first, and the
// count of the rows that wait outside (LearnOutside). Those stay new, are
// never written to inputs.json and never count toward editInputCap: in
// proposal 30, 33 of the 40 inputs were on flagged PRs, whose lessons no
// gate could prove, while rows a gate could replay waited behind them. A row that
// makes no case for a reason of its own (a decline posted without a
// priority) passes the test and reaches the editor: it is evidence, and the
// proposal's other targets prove it.
func (e *Engine) editWindow(ctx context.Context) ([]store.Miss, []store.Decline, LearnOutside, error) {
	misses, declines, err := editorEvidence(ctx, e.st)
	if err != nil {
		return nil, nil, LearnOutside{}, err
	}
	test, err := e.noReplay(ctx)
	if err != nil {
		return nil, nil, LearnOutside{}, err
	}
	misses, declines, outside := insideEditor(misses, declines, test)
	return misses, declines, outside, nil
}

// editorEvidence is the editor's evidence now in st: the general misses of
// P0 to P2 and the general findings declined as wrong or over-ranked, still
// new, whether or not a gate can replay them (editWindow leaves out those
// none can). A miss whose point a thread covered already
// (store.Miss.Covered) is no evidence.
func editorEvidence(ctx context.Context, st *store.Store) ([]store.Miss, []store.Decline, error) {
	misses, err := st.Misses(ctx, store.MissFilter{Classes: []string{store.MissMiss}, Scopes: []string{store.MissScopeGeneral},
		States: []string{store.MissNew}})
	if err != nil {
		return nil, nil, err
	}
	declines, err := st.Declines(ctx, store.DeclineFilter{Verdicts: []string{store.VerdictWrong, store.VerdictOverRanked},
		Scopes: []string{store.MissScopeGeneral}, States: []string{store.MissNew}})
	if err != nil {
		return nil, nil, err
	}
	return slices.DeleteFunc(misses, func(m store.Miss) bool {
		return !slices.Contains(editSeverities, m.Severity) || m.Covered
	}), declines, nil
}

// LearnInputs counts what the jobs that learn from the retro will take now,
// as `magnum status` shows it: the skill editor's evidence a gate can replay
// (the editor's window: the general misses of P0 to P2 and the general
// findings declined as wrong or over-ranked, still new, on a PR Codex did
// not flag in a repository a watch covers) and the repository misses the
// notes curation takes (notesMissFilter). Outside is the editor's evidence
// that waits outside the window, by why, as `magnum learn` counts it
// (CountLearnOutside): the editor is never given those rows, so the line
// does not promise them. A general P3 miss, a declined finding that stands
// (verdict right: the author declined a correct finding) and a repository
// decline that is no miss feed no job; `magnum misses` lists them.
type LearnInputs struct {
	EditorMisses   int          `json:"editor_misses"`
	EditorDeclines int          `json:"editor_declines"`
	NotesMisses    int          `json:"notes_misses"`
	Outside        LearnOutside `json:"outside,omitzero"`
}

// CountLearnInputs counts LearnInputs in st for `magnum status`, which runs
// outside the daemon: the editor's rows by the corpus's test
// (storedReplayTest: cfg's watches, the refused replays under layout and
// the flags the registry records). Without a config (nil) no watch is
// known: every row of the editor's kinds counts, and none as outside. An
// error when the registry or the list of refused replays cannot be read.
func CountLearnInputs(ctx context.Context, st *store.Store, cfg *config.Config, layout paths.Layout) (LearnInputs, error) {
	misses, declines, err := editorEvidence(ctx, st)
	if err != nil {
		return LearnInputs{}, err
	}
	var in LearnInputs
	if cfg != nil {
		test, err := storedReplayTest(ctx, st, cfg, layout)
		if err != nil {
			return LearnInputs{}, err
		}
		misses, declines, in.Outside = insideEditor(misses, declines, test)
	}
	in.EditorMisses, in.EditorDeclines = len(misses), len(declines)
	if in.NotesMisses, err = st.CountMisses(ctx, notesMissFilter(0)); err != nil {
		return LearnInputs{}, err
	}
	return in, nil
}

// newEvidence counts the inputs of after that before lacks.
func newEvidence(before, after []string) int {
	n := 0
	for _, id := range after {
		if !slices.Contains(before, id) {
			n++
		}
	}
	return n
}

// markEvidence records that a retro stored n new general inputs for the
// editor (KVLearnEvidence), which wakes the scheduled editor.
func (e *Engine) markEvidence(ctx context.Context, run string, n int) {
	if n <= 0 {
		return
	}
	e.setKV(ctx, KVLearnEvidence, store.FormatTime(e.now()))
	e.log.Info("retro: new general evidence for the skill editor", "run", run, "inputs", n)
}

// EditNext says when the scheduled editor runs next, for `magnum learn`
// and its JSON: from [learn] editor, the evidence mark (KVLearnEvidence)
// and the day of its last start (KVLearnEditDay).
func EditNext(editor bool, evidence, editDay string, now time.Time) string {
	switch {
	case !editor:
		return "on request: [learn] editor is off, and `magnum learn --propose` runs the editor now"
	case evidence != "" && editDay == store.DayKey(now):
		return "tomorrow: new general evidence waits, and the editor ran today (`magnum learn --propose` runs it now)"
	case evidence != "":
		return "at the next scan (every " + humanDuration(learnCheckEvery) + ") once nothing holds it: new general evidence waits"
	}
	return "after a retro that stores a new general miss of P0 to P2 or a general finding declined as wrong or over-ranked, " +
		"at most once a day (`magnum learn --propose` runs it now)"
}

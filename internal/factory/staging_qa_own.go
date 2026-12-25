package factory

// Staging QA of your own PRs that no task carries (DECISIONS "Staging QA
// walks your own PRs too"). Each tick, after the tasks' walks, the factory
// reads your own open PRs from magnum's registry (Magnum.OwnPRs: not drafts,
// your logins, a watched repository) and walks each one that no task of the
// factory carries, in a repository with an env whose QA is on, as it walks a
// task's PR (staging_qa.go), with these differences:
//
//   - its record (staging-qa.json) and its runs are in the PR's work folder
//     (Layout.FactoryPRWork), not a task's; a PR gets one at the first tick
//     its head is on an env with QA on (latest, or pushed and on its way),
//     so a PR that never goes to a staging env leaves nothing;
//   - its gate is the head live on the env (latest, the head in the tip),
//     its deployment settled, and no fix loop at work on it (magnum's or the
//     factory's): a review's findings or a red CI do not hold it, as the
//     walk is how you see the PR on the env while you work on it;
//   - its QA site is named after the PR's issue (its key in the title, else
//     in the head branch: the repository's trackers, as a review round finds
//     it), magnum-qa-<key>, else magnum-qa-pr-<number>;
//   - its walker hangs on the PR work's fix row (Runtime.AskWalk), as the
//     retake's walker does, in the PR's work folder; the factory reads the
//     PR's issue into the run's folder (ticket.md) after the sign-in, and the
//     walker writes the run's acceptance checks from it (acceptance.json in
//     the run's folder), which the verdict's rows must cover;
//   - its bugs are handed to the PR's fixer as a task's are (queueQAFix,
//     task 0, at most stagingQAFixMax per env), which the fix lane refuses
//     while magnum fixes the PR (hand it over first: `magnum fix
//     --handover`): the env then shows the bugs with that refusal and waits
//     on you;
//   - its events are the factory's own (task 0), each starting with the
//     PR's key, and so are its alerts, which the delivery reads as the fix
//     lane's news of that PR (fix_alerts.go).
//
// A walk of a PR that leaves the list (merged, closed, a draft, a task's
// now) is cut, uncounted, as a task's that leaves published is.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/textx"
)

// qaSubject is what a staging walk walks: a published task's PR (t, its
// PR pr), or your own PR that no task carries (t's ID 0), with its PR
// work (work: made at its first walk, mayWalk) and the key of its issue
// (jira: from its title or its head branch, "" for none), and its title (tt).
type qaSubject struct {
	t    registry.Task
	pr   PRRef
	work registry.PRWork
	jira string
	tt   string
}

// taskSubject is task t's walk subject, its PR ref.
func taskSubject(t registry.Task, ref PRRef) *qaSubject {
	return &qaSubject{t: t, pr: ref, jira: t.JiraKey, tt: t.Title}
}

// title is q's title for its report: the task's, or the PR's as magnum
// read it ("" when the walk's subject was made without it).
func (q *qaSubject) title() string { return q.tt }

// taskless reports whether q is your own PR that no task carries.
func (q *qaSubject) taskless() bool { return q.t.ID == 0 }

// key names q as the screen, the events and the retry do: a task's key,
// or the PR's (owner/name#N).
func (q *qaSubject) key() string {
	if q.taskless() {
		return prLabel(q.pr)
	}
	return TaskKey(q.t)
}

// mem is q's key among the walks in the daemon's memory (stagingWalk.key).
func (q *qaSubject) mem() string {
	if q.taskless() {
		return "pr:" + strings.ToLower(prLabel(q.pr))
	}
	return "task:" + strconv.FormatInt(q.t.ID, 10)
}

// walkKey is q's walk of env in the daemon's memory (Engine.walks): a
// task's as walkKey names it.
func (q *qaSubject) walkKey(env string) string {
	if q.taskless() {
		return q.mem() + "/" + env
	}
	return walkKey(q.t.ID, env)
}

// name is q's part of the names of its walk's browser and browser session
// (stagingBrowser, stagingBrowserSession): a task's id, or pr-<number>-
// and 6 hex digits of the repository's name, which keep two repositories'
// PRs of one number apart in a short name of letters, digits and dashes.
func (q *qaSubject) name() string {
	if !q.taskless() {
		return strconv.FormatInt(q.t.ID, 10)
	}
	sum := sha256.Sum256([]byte(strings.ToLower(q.pr.Repo)))
	return "pr-" + strconv.Itoa(q.pr.Number) + "-" + hex.EncodeToString(sum[:3])
}

// repo is q's repository as the configuration names it: a task's, or the
// PR's.
func (q *qaSubject) repo() string {
	if q.taskless() {
		return q.pr.Repo
	}
	return q.t.Repo
}

// site is the QA site the walker makes its data in: magnum-qa- and the
// issue's key, lowercased, else task-<id> for a task, pr-<number> for your
// own PR.
func (q *qaSubject) site() string {
	if q.taskless() {
		return "magnum-qa-" + strings.ToLower(cmp.Or(q.jira, "pr-"+strconv.Itoa(q.pr.Number)))
	}
	return "magnum-qa-" + strings.ToLower(cmp.Or(q.t.JiraKey, "task-"+strconv.FormatInt(q.t.ID, 10)))
}

// noOpenPR is an env's wait words while magnum's registry has no open PR
// of q's.
func (q *qaSubject) noOpenPR() string {
	if q.taskless() {
		return "magnum's registry has no open PR " + prLabel(q.pr)
	}
	return "magnum's registry has no open PR of the task's"
}

// rowWords name the row q's walker hangs on: your own PR's fix row, or
// the task's.
func (q *qaSubject) rowWords() string {
	if q.taskless() {
		return "the PR's fix row"
	}
	return "the task's row"
}

// walkAskWaits reports whether err, a walker's ask that failed, is a wait
// rather than a walk that needs you: its row in use (a turn at work,
// agents.ErrBusy; you in a pane, agents.ErrHumanActive: the ask moved
// nothing) or a hold of starts (the drain, a hold of the engine's, a
// pause of the role's kind, the Mac's memory, a logged-out CLI), as the
// retake's walker takes them (retakeAskWaits).
func walkAskWaits(err error) bool { return retakeAskWaits(err) }

// qaDir is q's QA folder, where its record and its runs are: a task's
// folder, or your own PR's work folder.
func (e *Engine) qaDir(q *qaSubject) string {
	if q.taskless() {
		return e.d.Layout.FactoryPRWork(q.pr.Repo, q.pr.Number)
	}
	return e.d.Layout.FactoryTaskDir(q.t.ID)
}

// qaEvent writes a staging QA event of q: its task's, or for your own PR
// the factory's own (task 0), its words after the PR's key.
func (e *Engine) qaEvent(ctx context.Context, q *qaSubject, phase, words string) {
	if q.taskless() {
		e.event(ctx, 0, "staging_qa", phase, prLabel(q.pr)+": "+words)
		return
	}
	e.event(ctx, q.t.ID, "staging_qa", phase, words)
}

// signInOutOf is the path of the sign-in's output of q's walk of env, in
// signInDir: a task's as signInOut names it.
func (e *Engine) signInOutOf(q *qaSubject, env string) string {
	if q.taskless() {
		return filepath.Join(e.signInDir(), q.name()+"-"+env+".out")
	}
	return e.signInOut(q.t.ID, env)
}

// dropSignInAt removes the sign-in output at path (signInOutOf): its
// sign-in exited 0, and nothing reads it.
func (e *Engine) dropSignInAt(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.log.Warn("staging QA: remove the sign-in's output", "err", startWhy(err))
	}
}

// settledWhyOf is why st's head is not settled for q's QA, "" when it is:
// a task's as settledWhy reads it; for your own PR, only a fix loop at work
// on it (magnum's, or the factory's work row busy, queued or waiting on its
// re-review) or its retake's walk (which uses the PR's fix row in the fix
// copy) holds it, never its CI or its review.
func (e *Engine) settledWhyOf(ctx context.Context, q *qaSubject, st PRState) string {
	if !q.taskless() {
		return e.settledWhy(ctx, q.t, st)
	}
	if st.Fixing || st.FixHeld != "" {
		return "a fix loop works on the PR"
	}
	w, err := e.reg.PRWorkOf(ctx, q.pr.Repo, q.pr.Number)
	switch {
	case err != nil:
	case registry.PRWorkBusy(w.Phase) || w.Phase == registry.PRWorkQueued || w.Phase == registry.PRWorkReviewing:
		return "a fix loop works on the PR (" + w.Phase + ")"
	case e.retakeAtWork(w):
		return "the PR's retake walks its pages on the PR's fix row: the walk starts once it ends"
	}
	return ""
}

// ownTicketRead is, for your own PR whose issue key q names, the read of
// that issue into the run's folder runPath (ticket.md, as the tasks' are
// written), which the walk runs off the loop after its sign-in; nil for a
// task's walk (its ticket is the task's), a PR that names no key, or a
// key no reader is on for. A read that fails is logged, and the walker
// goes on without the ticket (its prompt says so).
func (e *Engine) ownTicketRead(q *qaSubject, runPath string) func(context.Context) {
	if !q.taskless() || q.jira == "" {
		return nil
	}
	r, ok := e.readerOf(q.pr.Repo, q.jira)
	if !ok || r.read == nil {
		return nil
	}
	key, label := q.jira, prLabel(q.pr)
	return func(ctx context.Context) {
		tk, err := r.read(ctx, key)
		if err == nil {
			err = fsx.WriteFileAtomic(filepath.Join(runPath, ticketFile), tk.Markdown(), 0o600)
		}
		if err != nil {
			e.log.Warn("staging QA: read your PR's issue", "pr", label, "key", key, "err", textx.FirstLine(execx.Redact(err.Error())))
		}
	}
}

// ownWalkerData is the staging walker's prompt data of your own PR q's
// walk in flight: the PR, its issue's key and tracker, its work folder as
// the task's folder, the run's ticket and acceptance checks in the run's
// folder, and the walk's fields (stagingPromptDataOf).
func (e *Engine) ownWalkerData(q *qaSubject) PromptData {
	dir := e.qaDir(q)
	d := PromptData{Key: q.jira, Repo: q.pr.Repo, TaskDir: dir, StagingPR: prLabel(q.pr), DBLockCommand: "true",
		Magnum: execx.ShellQuote(cmp.Or(e.d.Layout.Binary(), "magnum"))}
	if q.jira != "" && e.linearKey(q.pr.Repo, q.jira) {
		d.Tracker = "linear.app"
	}
	e.stagingPromptDataOf(&d, q, dir)
	if d.QARun != "" {
		d.Acceptance = filepath.Join(d.QARun, acceptanceFile)
		if _, err := os.Stat(filepath.Join(d.QARun, ticketFile)); err == nil {
			d.Ticket = filepath.Join(d.QARun, ticketFile)
		}
	}
	return d
}

// ownIssueKey is the key of the issue your own PR st names: the first key
// of one of its repository's trackers (Config.TrackersFor) in its title,
// else in its head branch, as a review round finds it; "" when neither
// names one.
func ownIssueKey(cfg *config.Config, st PRState) string {
	trackers := cfg.TrackersFor(st.Ref.Repo)
	if len(trackers) == 0 {
		return ""
	}
	for _, text := range []string{st.Title, st.HeadRef} {
		if key, _ := config.Issue(text, trackers); key != "" {
			return key
		}
	}
	return ""
}

// ownQAPRs are your own open PRs (Magnum.OwnPRs) that staging QA walks
// this tick, in the list's order: in a repository with an env whose QA is
// on, and carried by no task of tasks (carriedPRs: a task's PR is the
// task's walk, or none: a task that did not publish yet, or failed). ok is
// false when the list could not be read (logged once per cause): no walk
// of a PR starts or is cut then, and the walks in flight are tended from
// their records (tendOwnWalks).
func (e *Engine) ownQAPRs(ctx context.Context, tasks []registry.Task) (prs []PRState, ok bool) {
	if e.d.Magnum == nil || !e.anyQAOn() {
		return nil, true
	}
	own, err := e.d.Magnum.OwnPRs(ctx)
	if err != nil {
		if msg := textx.FirstLine(execx.Redact(err.Error())); msg != e.ownQAErr {
			e.ownQAErr = msg
			e.log.Warn("staging QA of your PRs: magnum's registry cannot be read; no walk of them starts", "err", msg)
		}
		return nil, false
	}
	e.ownQAErr = ""
	carried := carriedPRs(tasks)
	for _, st := range own {
		repo, found := e.cfg.FactoryRepo(st.Ref.Repo)
		if !found || len(stagingQAOn(repo)) == 0 || carried[prKey(st.Ref)] {
			continue
		}
		prs = append(prs, st)
	}
	return prs, true
}

// anyQAOn reports whether a [[factory.repo]] has an env whose QA is on.
func (e *Engine) anyQAOn() bool {
	return slices.ContainsFunc(e.cfg.Factory.Repos, func(r config.FactoryRepo) bool { return len(stagingQAOn(r)) > 0 })
}

// stagingQAOwnPass is the tick's staging QA of your own PRs own (ownQAPRs;
// listed false: the list could not be read), their staging statuses
// stagings (stagingPass): the walks of PRs no longer listed are cut first
// (endLeftOwnWalks), and the walkers a daemon that is gone left on such PRs
// ended (endLeftOwnWalkers), then each PR's QA steps as a task's does
// (stagingQASubject). A PR with no record yet gets one only once its head
// is on an env with QA on (onQAEnv). While the list cannot be read, the
// walks in flight go on from their records (tendOwnWalks).
func (e *Engine) stagingQAOwnPass(ctx context.Context, own []PRState, listed bool, stagings map[PRRef]taskStaging, mayStart bool) {
	if !listed {
		e.tendOwnWalks(ctx)
		return
	}
	e.endLeftOwnWalks(ctx, own)
	e.endLeftOwnWalkers(ctx, own) // staging_qa_left.go
	for _, st := range own {
		repo, _ := e.cfg.FactoryRepo(st.Ref.Repo)
		ts := stagings[st.Ref]
		q := &qaSubject{pr: st.Ref, jira: ownIssueKey(e.cfg, st), tt: st.Title}
		if _, err := os.Stat(filepath.Join(e.qaDir(q), stagingQAFile)); errors.Is(err, fs.ErrNotExist) && !onQAEnv(repo, ts, st.Head) {
			continue
		}
		if w, err := e.reg.PRWorkOf(ctx, st.Ref.Repo, st.Ref.Number); err == nil {
			q.work = w
		}
		e.stagingQASubject(ctx, q, st, ts, repo, mayStart)
	}
}

// onQAEnv reports whether head is on one of repo's envs whose QA is on, as
// statuses ts read it: latest there, or pushed to it.
func onQAEnv(repo config.FactoryRepo, ts taskStaging, head string) bool {
	if head == "" {
		return false
	}
	for _, env := range stagingQAOn(repo) {
		if s, ok := envStatusOf(ts, env.Name); ok && (s.State == staging.StateLatest || s.State == staging.StatePushed) {
			return true
		}
	}
	return false
}

// endLeftOwnWalks cuts each walk of your own PR in flight whose PR own no
// longer lists (merged, closed, a draft, carried by a task now), or whose
// env's QA is off now: interrupted, its record written, uncounted (cutWalk).
func (e *Engine) endLeftOwnWalks(ctx context.Context, own []PRState) {
	e.walkMu.Lock()
	walks := slices.Collect(maps.Values(e.walks))
	e.walkMu.Unlock()
	for _, w := range walks {
		if w.task != 0 {
			continue
		}
		q := ownSubjectOf(w)
		_, on := e.stagingEnvOf(w.pr.Repo, w.env)
		switch {
		case !ownLists(own, w.pr):
			e.cutWalk(ctx, q, w, ownLeftWords(w.pr)+": its walk ends", qaCutTask)
		case !on:
			e.cutWalk(ctx, q, w, "QA on "+w.env+" is off now: its walk ends", qaCutTask)
		}
	}
}

// ownLists reports whether own, your own PRs staging QA walks, lists pr.
func ownLists(own []PRState, pr PRRef) bool {
	return slices.ContainsFunc(own, func(st PRState) bool { return strings.EqualFold(prLabel(st.Ref), prLabel(pr)) })
}

// ownLeftWords say that your own PR pr left the list.
func ownLeftWords(pr PRRef) string {
	return prLabel(pr) + " is no longer an open PR of yours that no task carries"
}

// ownSubjectOf is the subject of walk w of your own PR, from what the walk
// keeps of it: the PR, its issue's key, its title and its work.
func ownSubjectOf(w *stagingWalk) *qaSubject {
	return &qaSubject{pr: w.pr, work: w.work, jira: w.jira, tt: w.title}
}

// tendOwnWalks tends each walk of your own PR in flight while magnum's
// registry cannot list your PRs (stagingQAOwnPass with listed false): no
// walk starts or is cut then, but each one in flight goes on from its
// record in the PR's work folder and what the walk keeps (ownSubjectOf),
// with the env's status as the staging client last read it for the walk's
// base. So its walker's start is seen to, its verdict is read and judged,
// and its cap ends a walker that wrote none, its browser stopped.
func (e *Engine) tendOwnWalks(ctx context.Context) {
	e.walkMu.Lock()
	walks := slices.Collect(maps.Values(e.walks))
	e.walkMu.Unlock()
	for _, w := range walks {
		if w.task != 0 {
			continue
		}
		repo, ok := e.cfg.FactoryRepo(w.pr.Repo)
		env, on := e.stagingEnvOf(w.pr.Repo, w.env)
		if !ok || !on { // QA off now: the cut waits for a tick that lists your PRs (endLeftOwnWalks)
			continue
		}
		q := ownSubjectOf(w)
		dir := e.qaDir(q)
		f := readStagingQA(dir)
		rec := f.env(w.env)
		run := rec.inFlight()
		if run == nil {
			continue
		}
		var s staging.EnvStatus
		sok := false
		if e.d.Staging != nil {
			pr := staging.PR{Repo: repo.Repo, Number: w.pr.Number, Base: cmp.Or(w.base, repo.Base)}
			s, sok = envStatusOf(taskStaging{ref: w.pr, envs: e.d.Staging.Status(pr, stagingEnvs(repo.Staging))}, w.env)
		}
		e.tendWalk(ctx, q, s, sok, env, rec, run)
		if err := writeStagingQA(dir, f); err != nil {
			e.log.Warn("staging QA: write its record", "pr", prLabel(q.pr), "err", err)
		}
	}
	e.dropEndedSignIns()
}

// ownStagings are the staging statuses of your own PRs own this tick (the
// staging client's Status of each in its repository's envs), by PR, and
// the open PRs they add to each repository's Refresh (stagingPass).
func (e *Engine) ownStagings(own []PRState, open map[string][]staging.OpenPR) map[PRRef]taskStaging {
	out := map[PRRef]taskStaging{}
	for _, st := range own {
		repo, ok := e.cfg.FactoryRepo(st.Ref.Repo)
		if !ok || len(repo.Staging) == 0 {
			continue
		}
		base := cmp.Or(st.BaseRef, repo.Base)
		if !slices.ContainsFunc(open[repo.Repo], func(o staging.OpenPR) bool { return o.Number == st.Ref.Number }) {
			open[repo.Repo] = append(open[repo.Repo], staging.OpenPR{Number: st.Ref.Number, Base: base})
		}
		envs := e.d.Staging.Status(staging.PR{Repo: repo.Repo, Number: st.Ref.Number, Base: base}, stagingEnvs(repo.Staging))
		out[st.Ref] = taskStaging{ref: st.Ref, envs: envs}
	}
	return out
}

// stagingOwnOf is your own PR pr's QA record, false for none (a PR the
// factory never walked).
func (e *Engine) stagingOwnOf(pr PRRef) (stagingQARecord, bool) {
	dir := e.d.Layout.FactoryPRWork(pr.Repo, pr.Number)
	if _, err := os.Stat(filepath.Join(dir, stagingQAFile)); err != nil {
		return stagingQARecord{}, false
	}
	return readStagingQA(dir), true
}

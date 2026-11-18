package staging

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

// A stale resolution's cleanup (resolution.go) is an effect of the deploy's
// own journal, kind KindCleanup, with the deploy's machinery: the env's
// flock (one effect per env at a time, so never while a deploy holds it),
// begin, ok and fail at each step, a restart resuming at the recorded step,
// the fail budget, Cancel and the events. Its steps:
//
//  1. claim: the env's flock, as a deploy's.
//  2. plan: the env's and the default branch's tips fetched again, and the
//     record judged again on them (SS1 and SS2): nothing stale any more
//     ends it done, pushing nothing; a record that needs the operator ends
//     it needs you, naming where the lines sit (ReadCleanup shows them).
//  3. build: each planned path's new file, the tip's without the
//     resolution's own lines, written into the mirror (its id the plan's),
//     the tip's tree with those files put in, built in a temporary index in
//     the mirror's directory as the hand-off builds its tree, and the commit
//     on the tip, one parent, by the bot (CommitIdentity): "Remove the stale
//     resolution of <merge> on staging-<env>: <paths> (<PRs>)".
//  4. verify: one parent, the tip; a tree that differs from the tip's only
//     in the planned paths, each at the planned blob, in its mode; no
//     migration and no workflow path.
//  5. push: PushEnv, the allowlist, the tip checked again right before, a
//     plain push, never forced; a branch that holds the commit already is
//     not pushed again. A moved tip (verify's, push's, or a rejection)
//     plans and builds once more; one more move gives up, nothing pushed,
//     until the record's next check.
//  6. watch and 7. confirm, as a deploy's.
//
// Tend writes it: queued (stale_cleanup = "push"), or waiting for the
// operator's word in state needs you (Await, "ask": ConfirmCleanup queues
// it), or, for "off" and for what the cleanup cannot take, a report: an
// effect that ended needs you at its plan, its event naming the paths
// and where the lines sit, never the lines (ReadCleanup shows them).

// Tend keeps repos' resolution records: it records each resolved merge a
// deploy pushed, backfills each env once from a full clone (backfill.go),
// and at most once a RefreshEvery per repository checks the records whose
// tip, PRs or statuses changed since their last check, starting the
// cleanups or writing the reports. It reads the PRs' states (Deps.PRStates)
// and the env's statuses from the last Refresh, never GitHub itself. A
// client whose git cannot deploy (the factory's) refuses, running no git.
// Magnum's daemon calls it after each Step; it runs one at a time with
// Step.
func (c *Client) Tend(ctx context.Context, repos []string) error {
	if _, ok := c.d.Git.(cleanGit); !ok {
		return errNotDeployable
	}
	if !c.stepping.TryLock() {
		return nil
	}
	defer c.stepping.Unlock()
	var errs []error
	for _, repo := range repos {
		if err := c.tendRepo(ctx, repo); err != nil {
			errs = append(errs, fmt.Errorf("staging %s: %w", repo, err))
		}
	}
	return errors.Join(errs...)
}

// tendRepo is Tend's work on repo.
func (c *Client) tendRepo(ctx context.Context, repo string) error {
	dir, g, err := c.cleanDeps(repo)
	if err != nil {
		return nil // no mirror, or its volume is away: nothing to keep
	}
	if _, err := os.Stat(dir); err != nil {
		return nil // not cloned yet
	}
	root, err := openDeploys(dir, true)
	if err != nil {
		return fmt.Errorf("the deploys' directory: %w", err)
	}
	defer root.Close()
	rr, err := openRecords(root, true)
	if err != nil {
		return fmt.Errorf("the records' directory: %w", err)
	}
	defer rr.Close()
	errs := []error{c.recordPushed(ctx, repo, dir, root, rr, g)}
	now := c.d.Now()
	c.mu.Lock()
	last := c.checked[key(repo)]
	due := last.IsZero() || now.Sub(last) >= RefreshEvery || now.Before(last)
	if due {
		c.checked[key(repo)] = now
	}
	c.mu.Unlock()
	if !due {
		return errors.Join(errs...)
	}
	errs = append(errs, c.backfillRepo(ctx, repo, dir, rr, g), c.checkRecords(ctx, repo, dir, root, rr, g))
	return errors.Join(slices.DeleteFunc(errs, func(err error) bool { return errors.Is(err, errMirrorBusy) })...)
}

// tendMirror runs fn, Tend's git, under the mirror's flock, waiting for it
// only busyLockWait: Tend runs after each Step on the same goroutine, and a
// Refresh's fetch that holds the mirror makes it try again at the next
// Step (errMirrorBusy, which Tend does not count as a failure).
func (c *Client) tendMirror(ctx context.Context, dir string, fn func() error) error {
	return c.underMirrorFor(ctx, dir, cmp.Or(c.busyLockWait, busyLockWait), fn)
}

// checkRecords checks repo's records that are due: open or needing the
// operator, or cleaning with an effect that ended; one whose effect still
// runs or waits for the operator's word is left to it. Each is judged only
// when its key (checkKey) changed since its last check.
func (c *Client) checkRecords(ctx context.Context, repo, dir string, root, rr *os.Root, g cleanGit) error {
	journals := readJournals(root)
	var due []*resolution
	ended := map[*resolution]bool{} // cleaning, its effect ended: a state to write
	now := c.d.Now()
	for _, rec := range readRecords(rr) {
		if rec.State == recClosed && now.Sub(cmp.Or(rec.CheckedAt, rec.At)) > keepClosed {
			_ = rr.Remove(recordName(rec.Env.Name, rec.Merge))
		}
		if rec.State == recClosed || !strings.EqualFold(rec.Repo, repo) {
			continue
		}
		if rec.State == recCleaning {
			i := slices.IndexFunc(journals, func(j *journal) bool { return j.ID == rec.Cleanup })
			if i >= 0 && (journals[i].live() || journals[i].Await && journals[i].State == EffectNeedsYou) {
				continue
			}
			rec.State, ended[rec] = recOpen, true
			if i >= 0 && journals[i].State == EffectNeedsYou {
				rec.State, rec.Why = recNeedsYou, journals[i].Why
			}
		}
		due = append(due, rec)
	}
	if len(due) == 0 || c.d.PRStates == nil {
		return nil
	}
	var numbers []int
	for _, rec := range due {
		for _, n := range rec.prs() {
			if n > 0 && !slices.Contains(numbers, n) {
				numbers = append(numbers, n)
			}
		}
	}
	slices.Sort(numbers)
	states := map[int]PRState{}
	if len(numbers) > 0 {
		var err error
		if states, err = c.d.PRStates(ctx, repo, numbers); err != nil {
			return fmt.Errorf("the PRs' states: %w", err)
		}
	}
	env, err := c.gitEnv(repo)
	if err != nil {
		return err
	}
	var refs map[string]string
	var base string
	if err := c.tendMirror(ctx, dir, func() error {
		var err error
		if base, err = c.d.Git.Base(ctx, dir, repo); err != nil {
			return err
		}
		refs, err = c.d.Git.Refs(ctx, dir, "refs/heads/")
		return err
	}); err != nil {
		return fmt.Errorf("the mirror's refs: %w", err)
	}
	st := c.get(repo)
	var errs []error
	for _, rec := range due {
		tip := refs["refs/heads/"+rec.Env.Branch]
		k := checkKey(rec, tip, states, st, now)
		if k == rec.Checked {
			if ended[rec] {
				errs = append(errs, writeRecord(rr, rec))
			}
			continue
		}
		var v verdict
		err := c.tendMirror(ctx, dir, func() error {
			var err error
			v, err = c.judge(ctx, g, dir, env, rec, tip, refs["refs/heads/"+base], states, st)
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("the record of %s's merge %s: %w", rec.Env.Name, short(rec.Merge), err))
			continue
		}
		if err := c.act(ctx, repo, dir, root, rec, v, tip); err != nil {
			errs = append(errs, err)
			continue
		}
		if !v.unread { // a read of staging settles it, whatever else changes
			rec.Checked, rec.CheckedAt = k, now
		}
		errs = append(errs, writeRecord(rr, rec))
	}
	return errors.Join(errs...)
}

// act does what v says of rec on tip: the record's state, and a cleanup
// effect or a report as the mode says.
func (c *Client) act(ctx context.Context, repo, dir string, root *os.Root, rec *resolution, v verdict, tip string) error {
	switch v.act {
	case actKeep:
		rec.State, rec.Why = recOpen, v.why
		return nil
	case actClose:
		rec.State, rec.Why = recClosed, v.why
		c.d.Log.Info("staging: a resolution's record closed", "repo", repo, "env", rec.Env.Name, "merge", short(rec.Merge), "why", v.why)
		return nil
	case actReport:
		return c.report(ctx, repo, dir, root, rec, v, v.why, v.needs)
	}
	switch cmp.Or(c.d.StaleCleanup, CleanupPush) {
	case CleanupPush:
		return c.startCleanup(ctx, repo, dir, root, rec, v, tip, false)
	case CleanupAsk:
		return c.startCleanup(ctx, repo, dir, root, rec, v, tip, true)
	}
	return c.report(ctx, repo, dir, root, rec, v, `stale; [staging] stale_cleanup is "off": magnum reports it and pushes nothing`, v.all)
}

// staleWhat names rec's stale resolution: "the stale resolution of
// abc1234 on staging-void (PRs #5 and #4)".
func staleWhat(rec *resolution) string {
	return "the stale resolution of " + sha7(rec.Merge) + " on " + rec.Env.Branch + " (" + rec.prList() + ")"
}

// report writes rec's report, unless the same words were reported last:
// an effect that ended needs you at its plan, its one event naming why,
// the paths and where the lines sit (words: staleFile.words), and the
// command that shows the lines.
func (c *Client) report(ctx context.Context, repo, dir string, root *os.Root, rec *resolution, v verdict, why string, words []string) error {
	text := oneLine(staleWhat(rec)+": "+why) + ": " + strings.Join(words, "; ")
	rec.State, rec.Why = recNeedsYou, why
	if rec.Reported == text {
		return nil
	}
	v.clean = nil // a report changes no path: its stale paths are all the operator's
	j := c.cleanupJournal(repo, rec, v, "")
	said := text + " (" + showHint(j.ID) + ")"
	j.State, j.Step, j.Phase, j.Why = EffectNeedsYou, StepPlan, PhaseFail, said
	if err := c.writeCleanup(ctx, repo, dir, root, j, StepPlan, PhaseFail, said); err != nil {
		return err
	}
	rec.Reported, rec.Cleanup = text, j.ID
	return nil
}

// startCleanup writes rec's cleanup effect, queued, or waiting for the
// operator's word when await; a queued one claims its env at once when it
// is free.
func (c *Client) startCleanup(ctx context.Context, repo, dir string, root *os.Root, rec *resolution, v verdict, tip string, await bool) error {
	j := c.cleanupJournal(repo, rec, v, tip)
	text := "removes " + staleWhat(rec) + ": " + listed(pathsOf(v.clean))
	if len(v.needs) > 0 {
		text += "; for you: " + strings.Join(v.needs, "; ") + " (" + showHint(j.ID) + ")"
	}
	step, phase := StepClaim, PhaseBegin
	if await {
		j.State, j.Step, j.Phase, j.Await = EffectNeedsYou, StepPlan, PhaseFail, true
		j.Why = "waits for your word (`magnum staging --clean " + string(j.ID) + "`): it " + text
		if len(v.needs) == 0 {
			j.Why += " (" + showHint(j.ID) + ")"
		}
		step, phase, text = StepPlan, PhaseFail, j.Why
	} else {
		j.State, j.Step, j.Why = EffectQueued, StepClaim, "waiting for the env"
		text = "magnum " + text
	}
	if err := c.writeCleanup(ctx, repo, dir, root, j, step, phase, text); err != nil {
		return err
	}
	rec.State, rec.Why, rec.Cleanup = recCleaning, v.why, j.ID
	if !await {
		if _, _, err := c.claim(ctx, repo, dir, root, rec.Env.Name); err != nil {
			c.d.Log.Warn("staging: a cleanup's env not claimed", "repo", repo, "env", rec.Env.Name, "err", errLine(err))
		}
	}
	return nil
}

// pathsOf are the planned paths.
func pathsOf(ps []cleanFile) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Path
	}
	return out
}

// cleanupJournal is a new cleanup effect's journal for rec, by magnum, on
// the plan v and tip.
func (c *Client) cleanupJournal(repo string, rec *resolution, v verdict, tip string) *journal {
	now := c.d.Now()
	var prs []int
	for _, n := range rec.prs() {
		if n > 0 {
			prs = append(prs, n)
		}
	}
	return &journal{V: journalVersion, ID: newID(rec.Env.Name, max(rec.PR, 0), now), Kind: KindCleanup, Repo: repo, Env: rec.Env,
		PR: PR{Repo: repo, Number: max(rec.PR, 0), Head: rec.Head, HeadRef: rec.HeadRef}, By: ByMagnum,
		Resolution: recordName(rec.Env.Name, rec.Merge), Cleans: rec.Merge, PRs: prs, Clean: slices.Clone(v.clean),
		Needs: slices.Clone(v.needs), Stale: slices.Clone(v.paths), PlanTip: tip, PlanAt: now, Started: now, Updated: now}
}

// writeCleanup writes j, a new cleanup effect, with its event (step, phase,
// text), under the deploys dir's flock, then delivers it.
func (c *Client) writeCleanup(ctx context.Context, repo, dir string, root *os.Root, j *journal, step, phase, text string) error {
	if !validID(j.ID) {
		return fmt.Errorf("the effect id %q is no id", j.ID)
	}
	f, _, err := flockIn(ctx, root, dirLockName, true)
	if err != nil {
		return err
	}
	r := &stepRun{c: c, repo: repo, dir: dir, root: root, j: j}
	r.event(step, phase, text)
	err = r.save()
	unflock(f)
	if err != nil {
		return fmt.Errorf("the journal of %s: %w", j.ID, err)
	}
	r.flush()
	c.d.Log.Info("staging: a stale resolution's cleanup written", "repo", repo, "effect", j.ID, "state", j.State, "cleans", short(j.Cleans))
	return nil
}

// ConfirmCleanup queues cleanup effect id, which waits for the operator's
// word (stale_cleanup = "ask"), and claims its env when it is free: its
// plan step judges the record again before anything is built. Any other
// effect is refused. It finds the effect under mirror_dir, whoever wrote
// it. A client whose git cannot deploy refuses.
func (c *Client) ConfirmCleanup(ctx context.Context, id EffectID) error {
	if _, ok := c.d.Git.(cleanGit); !ok {
		return errNotDeployable
	}
	if !validID(id) {
		return fmt.Errorf("staging: %q is no effect id", id)
	}
	for _, repo := range c.deployRepos() {
		dir, ok := c.d.Mirror(repo)
		if !ok {
			continue
		}
		root, err := openDeploys(dir, false)
		if err != nil {
			continue
		}
		found, err := c.confirmIn(ctx, repo, dir, root, id)
		root.Close()
		if found {
			return err
		}
	}
	return fmt.Errorf("staging: no cleanup effect %s", id)
}

// confirmIn confirms id when its journal is in root.
func (c *Client) confirmIn(ctx context.Context, repo, dir string, root *os.Root, id EffectID) (bool, error) {
	switch _, err := root.Lstat(journalName(id)); {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return true, err
	}
	r, err := c.confirmLocked(ctx, repo, dir, root, id)
	if r == nil || err != nil {
		return true, err
	}
	r.flush()
	if _, _, err := c.claim(ctx, repo, dir, root, r.j.Env.Name); err != nil {
		c.d.Log.Warn("staging: a confirmed cleanup's env not claimed", "repo", repo, "effect", id, "err", errLine(err))
	}
	return true, nil
}

// confirmLocked is confirmIn under the effect's flock.
func (c *Client) confirmLocked(ctx context.Context, repo, dir string, root *os.Root, id EffectID) (*stepRun, error) {
	f, _, err := flockIn(ctx, root, effectLockName(id), true)
	if err != nil {
		return nil, err
	}
	defer unflock(f)
	j, err := readJournal(root, id)
	switch {
	case err != nil:
		return nil, err
	case j.Kind != KindCleanup:
		return nil, fmt.Errorf("staging: %s is a deploy, not a cleanup", id)
	case !j.Await || j.State != EffectNeedsYou:
		return nil, fmt.Errorf("staging: cleanup %s does not wait for your word (%s: %s)", id, j.State, oneLine(j.Why))
	}
	r := &stepRun{c: c, repo: repo, dir: dir, root: root, j: j}
	r.loaded()
	j.Await, j.State, j.Step, j.Phase, j.Why = false, EffectQueued, StepClaim, "", "waiting for the env"
	r.event(StepClaim, PhaseBegin, "queued on your word")
	if err := r.save(); err != nil {
		return nil, err
	}
	return r, nil
}

// CleanupLines is a stale resolution's cleanup or report as `magnum
// staging --show <effect>` shows it (ReadCleanup): the effect, its
// repository and env, the merge it cleans and the record's PRs, its state
// and why, and each stale path with the resolution's own lines there.
type CleanupLines struct {
	Effect EffectID
	Repo   string
	Env    Env
	Cleans string
	PRs    []int
	State  string
	Why    string
	Paths  []CleanupPath
}

// CleanupPath is a stale path of a cleanup: whether its plan takes the
// resolution's own lines out (Cleaned; else they are the operator's), why
// they could not be told (Unread), and the lines as its record holds them.
type CleanupPath struct {
	Path    string
	Cleaned bool
	Unread  string
	Lines   []CodeLine
}

// CodeLine is one of a resolution's own lines: its 1-based line in the
// merge's file and the line itself, its newline cut. RepositoryCode is
// the repository's code as the merge holds it, untrusted and never made
// safe here: whoever prints it makes it safe for a terminal.
type CodeLine struct {
	Line           int
	RepositoryCode string
}

// ReadCleanup reads cleanup effect id beside the mirror at dir (Deps.Mirror's
// dir of its repository): its journal and the lines its record holds. It
// runs no git and takes no flock: the journal and the record are written
// whole. An error wraps fs.ErrNotExist when the effect is not there; an
// effect that is no cleanup, or whose record is gone, is refused. The
// lines are the one place the resolution's own lines leave the record:
// events, Whys, logs and toasts name where they sit, never what they say.
func ReadCleanup(dir string, id EffectID) (CleanupLines, error) {
	if !validID(id) {
		return CleanupLines{}, fmt.Errorf("staging: %q is no effect id", id)
	}
	root, err := openDeploys(dir, false)
	if err != nil {
		return CleanupLines{}, err
	}
	defer root.Close()
	j, err := readJournal(root, id)
	switch {
	case err != nil:
		return CleanupLines{}, err
	case j.Kind != KindCleanup:
		return CleanupLines{}, fmt.Errorf("staging: %s is a deploy, not a cleanup", id)
	}
	out := CleanupLines{Effect: j.ID, Repo: j.Repo, Env: j.Env, Cleans: j.Cleans, PRs: slices.Clone(j.PRs), State: j.State, Why: j.Why}
	// The effect is here: an error past it never reads as not here.
	rr, err := openRecords(root, false)
	if err != nil {
		return out, fmt.Errorf("staging: the records of %s cannot be read: %s", id, errLine(err))
	}
	defer rr.Close()
	rec, err := readRecord(rr, j.Resolution)
	if err != nil {
		return out, fmt.Errorf("staging: the record of %s (the merge %s) cannot be read: %s", id, sha7(j.Cleans), errLine(err))
	}
	paths := j.Stale
	if len(paths) == 0 {
		paths = pathsOf(j.Clean)
	}
	for _, p := range paths {
		i := slices.IndexFunc(rec.Paths, func(rp resolvedPath) bool { return rp.Path == p })
		if i < 0 {
			continue
		}
		cp := CleanupPath{Path: p, Cleaned: slices.ContainsFunc(j.Clean, func(c cleanFile) bool { return c.Path == p }), Unread: rec.Paths[i].Unread}
		for _, h := range rec.Paths[i].Hunks {
			for k, l := range h.Lines {
				cp.Lines = append(cp.Lines, CodeLine{Line: h.Line + k, RepositoryCode: strings.TrimSuffix(l, "\n")})
			}
		}
		out.Paths = append(out.Paths, cp)
	}
	return out, nil
}

// runCleanup runs a cleanup's step.
func (r *stepRun) runCleanup(ctx context.Context) error {
	g, ok := r.g.(cleanGit)
	if !ok {
		return r.end(ctx, EffectFailed, "this git cannot clean up: nothing was pushed")
	}
	switch r.j.Step {
	case StepClaim, StepPlan:
		return r.cleanPlan(ctx, g)
	case StepBuild:
		return r.cleanBuild(ctx, g)
	case StepVerify:
		return r.cleanVerify(ctx, g)
	case StepPush:
		return r.cleanPush(ctx, g)
	case StepWatch:
		return r.watch(ctx)
	case StepConfirm:
		return r.confirm(ctx)
	}
	return r.end(ctx, EffectFailed, "the journal names an unknown step "+strconv.Quote(oneLine(r.j.Step)))
}

// record is the cleanup's record, read again.
func (r *stepRun) record() (*resolution, error) {
	rr, err := openRecords(r.root, false)
	if err != nil {
		return nil, err
	}
	defer rr.Close()
	return readRecord(rr, r.j.Resolution)
}

// cleanPlan fetches the env's and the default branch's tips again and
// judges the record on them: the paths to clean, the tip.
func (r *stepRun) cleanPlan(ctx context.Context, g cleanGit) error {
	if err := r.begin(StepPlan, false, "judging "+sha7(r.j.Cleans)+"'s resolution on "+r.branch()+"'s tip again"); err != nil {
		return err
	}
	rec, err := r.record()
	if err != nil {
		return r.end(ctx, EffectFailed, "its record cannot be read: "+errLine(err)+"; nothing was pushed")
	}
	if r.c.d.PRStates == nil {
		return r.end(ctx, EffectFailed, "the PRs' states cannot be read here; nothing was pushed")
	}
	states, err := r.c.d.PRStates(ctx, r.repo, r.j.PRs)
	if err != nil {
		return r.retry(ctx, StepPlan, "the PRs' states could not be read: "+oneLine(errLine(err)))
	}
	env, err := r.c.gitEnv(r.repo)
	if err != nil {
		return r.retry(ctx, StepPlan, err.Error())
	}
	var v verdict
	var tip string
	err = r.git(ctx, func() error {
		base, err := r.c.d.Git.Base(ctx, r.dir, r.repo)
		if err != nil {
			return err
		}
		tips, _, err := r.c.tipsOf(ctx, r.dir, env, []string{r.branch(), base}, 0)
		if err != nil {
			return err
		}
		if tip = tips[r.branch()]; tip == "" {
			return errNoBranch
		}
		v, err = r.c.judge(ctx, g, r.dir, env, rec, tip, tips[base], states, r.c.get(r.repo))
		return err
	})
	if err != nil {
		return r.failed(ctx, StepPlan, "the cleanup could not be planned", err)
	}
	switch {
	case v.unread:
		// A restart's first Steps run before its first Refresh: wait for it,
		// within the fail budget.
		return r.retry(ctx, StepPlan, v.why)
	case v.act == actKeep || v.act == actClose:
		return r.end(ctx, EffectDone, "nothing to clean: "+v.why+"; nothing was pushed")
	case v.act == actReport:
		r.j.Clean, r.j.Needs, r.j.Stale = nil, v.needs, v.paths
		return r.end(ctx, EffectNeedsYou, oneLine(staleWhat(rec)+": "+v.why)+": "+strings.Join(v.needs, "; ")+" ("+showHint(r.j.ID)+")")
	}
	r.j.Tip, r.j.Clean, r.j.Needs, r.j.Stale = tip, v.clean, v.needs, v.paths
	text := "tip " + short(tip) + ": " + listed(pathsOf(v.clean))
	if tip != r.j.PlanTip && r.j.PlanTip != "" {
		text += ", moved since the check's " + short(r.j.PlanTip)
	}
	return r.ok(StepBuild, text)
}

// cleanMessage is the cleanup commit's message.
func (r *stepRun) cleanMessage() string {
	prs := make([]string, len(r.j.PRs))
	for i, n := range r.j.PRs {
		prs[i] = "#" + strconv.Itoa(n)
	}
	msg := "Remove the stale resolution of " + sha7(r.j.Cleans) + " on " + r.branch() + ": " + listed(pathsOf(r.j.Clean))
	if len(prs) > 0 {
		msg += " (PRs " + strings.Join(prs, ", ") + ")"
	}
	return oneLine(msg) + "\n\nThe resolved merge " + r.j.Cleans + " held lines in neither of its parents; its PRs landed in the " +
		"default branch with another combination, which this branch holds now. magnum takes those lines out."
}

// cleanBuild writes each planned path's file (the tip's without the
// resolution's own lines, its id the plan's), builds the tip's tree with
// them in a temporary index in the mirror, and commits it on the tip as the
// bot.
func (r *stepRun) cleanBuild(ctx context.Context, g cleanGit) error {
	if err := r.begin(StepBuild, false, "building the cleanup on "+short(r.j.Tip)); err != nil {
		return err
	}
	rec, err := r.record()
	if err != nil {
		return r.end(ctx, EffectFailed, "its record cannot be read: "+errLine(err)+"; nothing was pushed")
	}
	if r.c.d.CommitIdentity == nil {
		return r.end(ctx, EffectFailed, "commit identity not configured; nothing was pushed")
	}
	name, email, err := r.c.d.CommitIdentity(ctx, r.repo)
	if err == nil {
		err = checkIdentity(name, email)
	}
	if err != nil {
		return r.end(ctx, EffectFailed, "commit identity not configured: "+errLine(err)+"; nothing was pushed")
	}
	env, err := r.c.gitEnv(r.repo)
	if err != nil {
		return r.retry(ctx, StepBuild, err.Error())
	}
	var refused, sha string
	err = r.git(ctx, func() error {
		tree, _, err := g.commitInfo(ctx, r.dir, r.j.Tip)
		if err != nil {
			return err
		}
		var entries []treeEntry
		for _, cp := range r.j.Clean {
			data, why, err := r.cleaned(ctx, g, env, rec, cp)
			if err != nil || why != "" {
				refused = why
				return err
			}
			id, err := g.writeObject(ctx, r.dir, "blob", data)
			switch {
			case err != nil:
				return err
			case id != cp.New:
				refused = "the cleaned " + safePath(cp.Path) + " is " + short(id) + ", not the plan's " + short(cp.New)
				return nil
			}
			entries = append(entries, treeEntry{Mode: cp.Mode, Type: "blob", OID: id, Path: cp.Path})
		}
		built, err := g.buildTree(ctx, r.dir, resolvedIndex(r.dir, r.j.ID), tree, entries)
		if err != nil {
			return err
		}
		if sha, err = g.commitTree(ctx, r.dir, built, []string{r.j.Tip}, r.cleanMessage(), name, email); err != nil {
			return err
		}
		r.j.Held = true
		return g.keepMerge(ctx, r.dir, mergeRef(r.j.ID), sha)
	})
	switch {
	case err != nil:
		return r.failed(ctx, StepBuild, "the cleanup could not be built", err)
	case refused != "":
		return r.end(ctx, EffectFailed, refused+"; nothing was pushed")
	}
	r.j.Merge = sha
	return r.ok(StepVerify, "cleanup "+short(sha)+" on "+short(r.j.Tip))
}

// cleaned is cp's new file: the tip's, its blob the plan's, without the
// record's runs it finds there; why says why it is not the plan's.
func (r *stepRun) cleaned(ctx context.Context, g cleanGit, env map[string]string, rec *resolution, cp cleanFile) ([]byte, string, error) {
	b, err := g.blobAt(ctx, r.dir, env, r.j.Tip, cp.Path)
	switch {
	case err != nil:
		return nil, "", err
	case b.Absent || b.OID != cp.Old:
		return nil, "the tip's " + safePath(cp.Path) + " is not the plan's", nil
	}
	i := slices.IndexFunc(rec.Paths, func(p resolvedPath) bool { return p.Path == cp.Path })
	if i < 0 {
		return nil, safePath(cp.Path) + " is not in the record", nil
	}
	lines := splitLines(b.Data)
	var runs, lens []int
	for _, k := range cp.Hunks { // the plan's: those the default branch does not hold
		if k < 0 || k >= len(rec.Paths[i].Hunks) {
			return nil, "the plan names a hunk the record of " + safePath(cp.Path) + " lacks", nil
		}
		h := rec.Paths[i].Hunks[k]
		at, how := locate(lines, h)
		if how != hunkFound {
			return nil, "the resolution's lines are not where the plan found them in " + safePath(cp.Path), nil
		}
		runs, lens = append(runs, at), append(lens, len(h.Lines))
	}
	out, ok := withoutRuns(lines, runs, lens)
	if !ok {
		return nil, "the resolution's runs overlap in " + safePath(cp.Path), nil
	}
	return joinLines(out), "", nil
}

// checkCleanup checks the cleanup's commit against the tip just read: the
// tip it was built on (or a descendant: moved), the commit in the mirror,
// its one parent the tip, and its tree the tip's but the planned paths,
// each at its planned blob in its mode, none a migration or a workflow
// path. The caller holds the mirror's flock.
func (r *stepRun) checkCleanup(ctx context.Context, g cleanGit, tip string) (checked, error) {
	if !isOID(r.j.Merge) {
		return checked{fail: "the journal's cleanup " + strconv.Quote(oneLine(r.j.Merge)) + " is no sha"}, nil
	}
	if tip != r.j.Tip {
		on, err := g.isAncestor(ctx, r.dir, r.j.Tip, tip)
		switch {
		case err != nil:
			return checked{}, err
		case !on:
			return checked{fail: fmt.Sprintf("the branch's tip %s is not a descendant of %s, the tip the cleanup was built on", short(tip), short(r.j.Tip))}, nil
		}
		return checked{moved: tip}, nil
	}
	if typ, err := g.objectType(ctx, r.dir, r.j.Merge); err != nil || typ != "commit" {
		if err == nil {
			return checked{fail: "the cleanup " + short(r.j.Merge) + " is not in the mirror, or not a commit"}, nil
		}
		return checked{}, err
	}
	_, parents, err := g.commitInfo(ctx, r.dir, r.j.Merge)
	if err != nil {
		return checked{}, err
	}
	if !slices.Equal(parents, []string{tip}) {
		return checked{fail: fmt.Sprintf("the cleanup's parents are %s, not [tip %s]", shorts(parents), short(tip))}, nil
	}
	changes, err := g.treeDiffRaw(ctx, r.dir, tip, r.j.Merge)
	if err != nil {
		return checked{}, err
	}
	if len(changes) != len(r.j.Clean) {
		return checked{fail: fmt.Sprintf("the cleanup changes %d paths, not the plan's %d", len(changes), len(r.j.Clean))}, nil
	}
	for _, ch := range changes {
		i := slices.IndexFunc(r.j.Clean, func(cp cleanFile) bool { return cp.Path == ch.Path })
		switch {
		case i < 0:
			return checked{fail: "the cleanup changes " + safePath(ch.Path) + ", which the plan does not"}, nil
		case isMigration(ch.Path) || isWorkflow(ch.Path):
			return checked{fail: "the cleanup changes " + safePath(ch.Path) + ", a migration or a workflow path"}, nil
		case ch.Status != 'M' || ch.Old != r.j.Clean[i].Old || ch.New != r.j.Clean[i].New || ch.OldMode != ch.NewMode || ch.NewMode != r.j.Clean[i].Mode:
			return checked{fail: "the cleanup's " + safePath(ch.Path) + " is not the plan's"}, nil
		}
	}
	return checked{}, nil
}

// rebuild goes back to plan on the moved tip, at most maxRebuilds times;
// one more move gives up, nothing pushed, until the record's next check.
func (r *stepRun) rebuild(ctx context.Context, tip, why string) error {
	if r.j.Remerges >= maxRebuilds {
		return r.end(ctx, EffectFailed, fmt.Sprintf("%s again (to %s): it moved %d times while cleaning; nothing was pushed, the next check tries again",
			why, short(tip), maxRebuilds+1))
	}
	step := r.j.Step
	r.j.Remerges++
	r.j.Tip, r.j.Merge, r.j.Clean = "", "", nil
	r.clearFails()
	r.j.Step, r.j.Phase = StepPlan, ""
	r.j.Why = fmt.Sprintf("%s (to %s): planning and building again (try %d)", why, short(tip), 1+r.j.Remerges)
	r.event(step, PhaseFail, r.j.Why)
	return r.save()
}

// applyCleanup answers a checkCleanup that did not pass: it fails the
// effect or plans again on the moved tip; done reports it did.
func (r *stepRun) applyCleanup(ctx context.Context, ch checked, movedWhy string) (bool, error) {
	switch {
	case ch.fail != "":
		return true, r.end(ctx, EffectFailed, ch.fail+": nothing was pushed")
	case ch.moved != "":
		return true, r.rebuild(ctx, ch.moved, movedWhy)
	}
	return false, nil
}

// cleanVerify checks the cleanup's commit before any push.
func (r *stepRun) cleanVerify(ctx context.Context, g cleanGit) error {
	if err := r.begin(StepVerify, false, "verifying "+short(r.j.Merge)); err != nil {
		return err
	}
	var ch checked
	err := r.git(ctx, func() error {
		tip, _, err := r.tips(ctx, false)
		if err != nil {
			return err
		}
		ch, err = r.checkCleanup(ctx, g, tip)
		return err
	})
	if err != nil {
		return r.failed(ctx, StepVerify, "the cleanup could not be checked", err)
	}
	if done, err := r.applyCleanup(ctx, ch, "the tip moved before the push"); done {
		return err
	}
	return r.ok(StepPush, "cleanup "+short(r.j.Merge)+": one parent and "+listed(pathsOf(r.j.Clean))+" checked")
}

// cleanPush pushes the verified cleanup, once, as push pushes a deploy's
// merge: a branch that holds it already is not pushed again; PushEnv
// outside the mirror's flock; right before the push, under it, the tip,
// checkCleanup and the allowlist again; a rejection reads the tip again.
func (r *stepRun) cleanPush(ctx context.Context, g cleanGit) error {
	if err := r.begin(StepPush, false, "pushing "+short(r.j.Merge)+" to "+r.branch()); err != nil {
		return err
	}
	var landed bool
	var ch checked
	err := r.git(ctx, func() error {
		tip, _, err := r.tips(ctx, false)
		if err != nil {
			return err
		}
		if landed, err = r.landed(ctx, tip); err != nil || landed {
			return err
		}
		ch, err = r.checkCleanup(ctx, g, tip)
		return err
	})
	switch {
	case err != nil:
		return r.failed(ctx, StepPush, "the branch could not be read", err)
	case landed:
		return r.pushed(r.branch() + " holds " + short(r.j.Merge) + " already: no push")
	}
	if done, err := r.applyCleanup(ctx, ch, "the tip moved before the push"); done {
		return err
	}
	if r.c.d.PushEnv == nil {
		return r.end(ctx, EffectFailed, "push not configured: nothing was pushed")
	}
	env, err := r.c.d.PushEnv(ctx, r.repo, r.j.Merge, r.branch())
	if err != nil {
		return r.end(ctx, EffectFailed, "push refused: "+oneLine(errLine(err)))
	}
	var refused string
	var perr error
	err = r.git(ctx, func() error {
		tip, _, err := r.tips(ctx, false)
		if err != nil {
			return err
		}
		if landed, err = r.landed(ctx, tip); err != nil || landed {
			return err
		}
		if ch, err = r.checkCleanup(ctx, g, tip); err != nil || ch != (checked{}) {
			return err
		}
		base, err := r.c.d.Git.Base(ctx, r.dir, r.repo)
		if err != nil {
			return err
		}
		if err := r.c.allowed(r.repo, r.j.Env, base); err != nil {
			refused = errLine(err)
			return nil
		}
		allowed := func(branch string) bool { return branch == r.branch() && r.c.allowed(r.repo, r.j.Env, base) == nil }
		perr = g.push(ctx, r.dir, env, r.j.Merge, r.branch(), allowed)
		if err := r.at(StepPush, "pushed"); err != nil {
			return err
		}
		if perr == nil {
			return nil
		}
		if again, _, err := r.tips(ctx, false); err == nil {
			if landed, err = r.landed(ctx, again); err != nil || landed {
				return err
			}
			ch, err = r.checkCleanup(ctx, g, again)
			return err
		}
		return nil
	})
	switch {
	case errors.Is(err, errHook):
		return err
	case err != nil && perr == nil:
		return r.failed(ctx, StepPush, "the cleanup could not be checked before the push", err)
	case refused != "":
		return r.end(ctx, EffectFailed, refused+": nothing was pushed")
	case landed:
		return r.pushed(r.branch() + " holds " + short(r.j.Merge) + " already")
	case perr == nil:
		if done, err := r.applyCleanup(ctx, ch, "the tip moved before the push"); done {
			return err
		}
		return r.pushed("pushed " + short(r.j.Merge) + " to " + r.branch())
	}
	if done, err := r.applyCleanup(ctx, ch, "the push was rejected: the tip moved"); done {
		return err
	}
	return r.retry(ctx, StepPush, "the push failed: "+gitReason(perr))
}

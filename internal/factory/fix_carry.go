package factory

// The carry (DECISIONS "A push to the PR while the factory holds the
// fixer's commits is merged into them"; the operator's "merge and keep",
// 2026-11-18): while a fix cycle holds the fixer's push for its local
// review, someone else may push to the PR's branch (your own QA session,
// a colleague). The factory sees the PR's head move on GitHub at three
// places, and every one goes to the same code (carryMove, then tendCarry):
// a held turn's end (endTurn records GitHub's head, settleHeld), the step
// before the push turn's prompt goes out (carryBeforePush: a move while a
// round ran, or after a skip), and a push turn whose push GitHub rejected
// because the branch moved (its report says "push failed": carryRejected).
//
//   - Off the loop. The tick writes the carry in the turn's record
//     (cycleLocal.Carry) and starts it as one job of the PR work's
//     (carryJob, a parentJob of kind jobCarry: goParent, WorkMerge in the
//     record a restart reads, so `factory install --drain` waits for it as
//     it waits for the merge of the parent), at most one per PR work. While
//     it runs, the tick writes nothing of the work's (neither turn.json nor
//     the loop's record) and says once that the fixer waits; the job writes
//     its progress in a record of its own alone (carry.json, carryRecord:
//     the merge before the checkout moves to it), and the tick takes its end
//     from the job at the next tick and writes it in the turn (finishCarry,
//     askCarry, endCarry). A drain's or a stop's cut ends the job with its
//     context, and the next daemon goes on from the two records; a stop of
//     the loop (K) stops the job and drops its record (dropParent).
//   - Whose push. The held commits are the first-parent chain from the
//     cycle's base to the checkout's HEAD; GitHub's new head is fetched by
//     the PR's number into the fix ref of the main clone (the claim's
//     fetch) and must be the head GitHub named. A new head that holds one
//     of the held commits is the fixer's own push, which ends the loop as
//     before; one that lacks the cycle's base (a force-push, a rewrite)
//     gets no merge, and the cycle ends; any other is someone else's push.
//     A fixer that committed nothing holds nothing: the cycle takes the
//     new head as its base and goes on.
//   - The merge. In a repository of the factory's own whose objects are the
//     clone's (gitx IsolatedWrite: none of the checkout's config, hooks,
//     attributes, merge drivers or commit-graph, which the fixer's pane can
//     write), `git merge-tree` of the held head and the new head, then
//     `git commit-tree` with the held head first and the new head second,
//     by the fixer App's bot (fixerSignature), as the daemon's merge of the
//     parent is made; the held commits keep their SHAs. The checkout moves
//     to the merge as that merge moves it (Copies.MoveFix: a fix copy loads
//     a merged schema), its fixer waiting between turns; a move waits while
//     a run of the fixer's is in flight or you are in its pane (FixAtWork),
//     or while a fixer that reloads the checkout's project config cannot be
//     parked before it (fix_project_move.go; the next turn resumes it),
//     with one alert once it lasted 30 minutes (fix_carry_wait.go),
//     and one that fails is tried again a poll later, carryMoveTries times
//     in all, then the cycle ends. A conflict, or a fixer that is no fixer
//     App, gets one more held turn in the same conversation (carryText;
//     never for a push of project config its session reloads): the
//     fixer merges the new head as the skill's base merge merges the base,
//     and the factory reads the result from git: one merge of the held head
//     and the new head, else the cycle ends without a push.
//   - The record. The turn's Carry (old base, new head, held head) is
//     written before the job starts, and the job's record names the merge
//     before the checkout moves, so a restart resumes it and never makes a
//     second merge; a HEAD that is a merge of the held head and the new
//     head already is taken as it. The end moves the cycle's base, the
//     turn's HeadBefore (the move check, the fix-sync line's --from, the
//     handed merge and the late settle read it) and the local review's head
//     to the new head and the merge in one write.
//   - The next step. The step the cycle had stands when the fixer's change
//     on the new head (new head to merge) is the same patch as the change
//     the last ended round reviewed (gitx ChangePatchID, fixed flags);
//     otherwise it is decided again on the merge: the skip rule while no
//     round ran, else a round, which counts in the cycle's rounds, so a
//     cycle runs at most fixLocalRounds + fixCarryCap of them. After the
//     fixer's own merge a round always runs.
//   - The cap. At most fixCarryCap carries per cycle; a third move ends the
//     cycle, as an end that cannot carry does (a rewritten branch, a
//     checkout that is not clean at the held head, a conflict the fixer did
//     not resolve, a move that kept failing): the held head is kept under
//     refs/magnum/factory-kept/<N>/<sha> of the main clone (fixKeptRef),
//     which the event names, and which pruneKept deletes once both the keep
//     and the PR's close or merge are 14 days old.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// fixCarryCap bounds the moves of the PR's head one cycle carries.
	fixCarryCap = 2
	// localNextCarry is the next step of a cycle whose carry the fixer
	// merges itself (a conflict, or no fixer App): a held turn.
	localNextCarry = "carry"
	// jobCarry is the kind of a carry's job off the loop (parentJob).
	jobCarry = "carry"
	// carryFile is a carry job's record in the PR work's folder.
	carryFile = "carry.json"
	// carryMoveTries bounds the failed moves of the checkout to a carry's
	// merge in a row, a poll apart, as a stage's failures (stageFailLimit).
	carryMoveTries = stageFailLimit
	// carryWaitCause starts the causes of a carry's waits (fixNote).
	carryWaitCause = "carry wait: "
)

// Where a carry saw the PR's head move (localCarry.At).
const (
	carryHeld       = "held"        // at a held turn's end
	carryPush       = "push"        // before the push turn's prompt
	carryPushFailed = "push_failed" // the push turn's push GitHub rejected
)

// localCarry is a carry in progress (cycleLocal.Carry), which the tick
// writes before the carry's job starts: the cycle's base before the move
// (Base), the PR's head GitHub named (To), the checkout's HEAD it merges
// into (Held), where the move was seen (At), and for a merge the fixer
// makes (Asked) the paths that conflict. The job's progress, its merge
// among it, is in its own record (carryRecord).
type localCarry struct {
	Base  string   `json:"base"`
	To    string   `json:"to"`
	Held  string   `json:"held"`
	At    string   `json:"at"`
	Asked bool     `json:"asked,omitempty"`
	Paths []string `json:"paths,omitempty"`
}

// carryRecord is carry.json in the PR work's folder, the progress of the
// carry job of PR work Work's cycle Cycle, which only the job writes, but
// for Alerted: the carry it is of (Base, Held), the PR's head it fetched and
// merged (To), the factory's merge (Merge, written before the checkout moves
// to it), whether the move went through (Moved), the moves that failed in a
// row (Fails, the last at Failed, its words Why), and since when something
// has held the move (HeldSince; zero for nothing) and whether that wait
// alerted (fix_carry_wait.go).
type carryRecord struct {
	Work      int64     `json:"work"`
	Cycle     int       `json:"cycle"`
	Base      string    `json:"base"`
	Held      string    `json:"held"`
	To        string    `json:"to,omitempty"`
	Merge     string    `json:"merge,omitempty"`
	Moved     bool      `json:"moved,omitempty"`
	Fails     int       `json:"fails,omitempty"`
	Failed    time.Time `json:"failed,omitzero"`
	Why       string    `json:"why,omitempty"`
	HeldSince time.Time `json:"held_since,omitzero"`
	Alerted   bool      `json:"alerted,omitempty"`
	At        time.Time `json:"at"`
}

// carryPath is carry.json of PR work w.
func (e *Engine) carryPath(w registry.PRWork) string { return filepath.Join(e.workDir(w), carryFile) }

// readCarry is the record of PR work w's carry job of carry c (its cycle,
// base and held head); false for none, one of another carry's, or one that
// does not parse.
func (e *Engine) readCarry(w registry.PRWork, c localCarry) (carryRecord, bool) {
	b, err := os.ReadFile(e.carryPath(w))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("fix lane: read a carry's record", "work", w.ID, "err", err)
		}
		return carryRecord{}, false
	}
	var r carryRecord
	if json.Unmarshal(b, &r) != nil || r.Work != w.ID || r.Cycle != w.Cycle || r.Base != c.Base || r.Held != c.Held {
		return carryRecord{}, false
	}
	return r, true
}

// writeCarry writes record r of carry job job, unless the job was stopped:
// a stop's removal of the record wins over a write of the job it cut
// (parentMu orders the two, as writeParent's).
func (e *Engine) writeCarry(w registry.PRWork, job *parentJob, r carryRecord) error {
	e.parentMu.Lock()
	defer e.parentMu.Unlock()
	if job.stopped {
		return context.Canceled
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.carryPath(w)), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.carryPath(w), b, 0o600)
}

// carryMove starts the carry of the move of PR work w's head on GitHub to
// to, seen at at, in the fixer's turn t whose local review is lc (lc.Head
// the checkout's HEAD): written in the turn's record before anything is
// fetched or merged, then tended. A daemon with no git to tell whose push
// it is, or nothing to merge with, ends the loop as before.
func (e *Engine) carryMove(ctx context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal, to, at string) {
	if e.mergeGit() == nil || e.d.Copies == nil || e.d.Git == nil {
		e.failTurn(ctx, w, t, fmt.Sprintf("fix loop ended: GitHub shows %s as the PR's head %s, before the factory's local review of the "+
			"fixer's commits let it push, and this factory has no git to tell whose push it is or to merge it into them: no round reviewed "+
			"what went out", textx.ShortSHA(to), carrySeen(at)))
		return
	}
	lc.Pushing = false
	lc.Carry = &localCarry{Base: lc.Base, To: to, Held: lc.Head, At: at}
	t.State, t.Local = turnLocal, &lc
	if err := e.writeTurn(w, t); err != nil {
		e.fixNote(ctx, w, "turn record", "its turn's record cannot be written ("+err.Error()+"): the carry of the PR's new head waits")
		return
	}
	e.tendCarry(ctx, w, t)
}

// carrySeen is where a carry saw the move, in the events' words.
func carrySeen(at string) string {
	switch at {
	case carryPush:
		return "before the fixer's push turn"
	case carryPushFailed:
		return "after GitHub rejected the push turn's push"
	}
	return "after the fixer's held turn"
}

// pushLook is the read of GitHub's head that carryBeforePush made for the
// push turn of a cycle's turn (run, from: its run and HeadBefore), and
// whether a hold kept the push prompt back since (held).
type pushLook struct {
	run, from string
	held      bool
}

// pushHold is what keeps the push prompt of PR work w's cycle back now, as
// the engine sees it before its runtime does, "" for nothing: the drain or
// your pause, a hold of the machine, the pause of the fixer's kind.
func (e *Engine) pushHold(run *fixRun) string {
	if e.startsHeld() {
		return e.heldWhat()
	}
	if who, what, ok := e.mayLaunch(); !ok {
		return who + ": " + what
	}
	if w := e.d.Runtime.Paused(run.role.AgentKind()); w != nil {
		return w.Error()
	}
	return ""
}

// carryBeforePush reads GitHub's head of PR work w before the push turn's
// prompt of its turn t goes out (run: the loop's fixer): a head that moved
// off the turn's HeadBefore (while a round ran, or after the skip) is
// carried first (true: the prompt does not go out now). It reads at most
// twice a wait (P3-5 of the carry's review): once when the cycle comes to
// the push, and again only when the hold that kept the prompt back
// (pushHold: the drain, your pause, a hold of the machine, the fixer
// kind's pause) has lifted, so the read comes when the prompt is about to
// go out; the ticks in between read nothing (pushLooks, in memory: a
// restart reads once more). A read that fails waits, and the next tick
// reads again.
func (e *Engine) carryBeforePush(ctx context.Context, w registry.PRWork, t fixerTurn, run *fixRun) bool {
	if e.d.GitHub == nil || t.Local == nil || !t.Local.Hold {
		return false
	}
	held := e.pushHold(run) != ""
	look := pushLook{run: t.Run, from: t.HeadBefore, held: held}
	if last, ok := e.pushLooks[w.ID]; ok && last.run == look.run && last.from == look.from && (held || !last.held) {
		look.held = held || last.held
		e.pushLooks[w.ID] = look
		return false // read for this push already: the hold holds, or none lifted since
	}
	v, err := e.d.GitHub.ViewPR(ctx, w.Repo, w.Number)
	switch {
	case err != nil:
		e.fixNote(ctx, w, "carry look", "the PR's head on GitHub cannot be read before the fixer's push turn ("+readFailed("", err)+
			"): the next tick reads it again")
		return true
	case v.HeadSHA == "" || v.HeadSHA == t.HeadBefore:
		e.pushLooks[w.ID] = look
		return false
	}
	delete(e.pushLooks, w.ID)
	lc := *t.Local
	if head, err := e.d.Git.RevParse(ctx, t.CheckoutPath, "HEAD"); err == nil {
		lc.Head = head
	}
	e.carryMove(ctx, w, t, lc, v.HeadSHA, carryPush)
	return true
}

// carryRejected carries the move of PR work w's head when its push turn t
// reports that its push failed and GitHub shows another head (Pushed):
// only with the checkout back at the held head and its tree clean (fix-sync
// can leave a rebase), else the loop ends as a failed push does, the held
// head kept. false: no such turn, or no git, and the settle fails it as
// before.
func (e *Engine) carryRejected(ctx context.Context, w registry.PRWork, t fixerTurn) bool {
	lc := t.Local
	if lc == nil || !lc.Hold || !lc.Pushing || t.Pushed == "" || e.mergeGit() == nil || e.d.Copies == nil || e.d.Git == nil {
		return false
	}
	head, err := e.d.Git.RevParse(ctx, t.CheckoutPath, "HEAD")
	why := ""
	switch {
	case err != nil:
		why = "the checkout's HEAD cannot be read"
	case head != lc.Head:
		why = fmt.Sprintf("the checkout is at %s, not the held head %s", textx.ShortSHA(head), textx.ShortSHA(lc.Head))
	default:
		why = e.checkoutClean(ctx, t.CheckoutPath)
	}
	if why != "" {
		e.failTurn(ctx, w, t, "fix run failed: the fixer's push failed: "+t.Report+e.typedWords(ctx, t)+"; GitHub shows "+textx.ShortSHA(t.Pushed)+
			", and the factory merges nothing into the held commits: "+why+e.keptWords(ctx, w, lc.Base, lc.Head))
		return true
	}
	e.carryMove(ctx, w, t, *lc, t.Pushed, carryPushFailed)
	return true
}

// checkoutClean says why the checkout at dir is no place for a carry ("" when
// it is): tracked changes (`git status --porcelain --untracked-files=no`), or
// a merge, rebase, cherry-pick or revert in progress.
func (e *Engine) checkoutClean(ctx context.Context, dir string) string {
	switch op, err := e.d.Git.InProgress(ctx, dir); {
	case err != nil:
		return "the checkout cannot be read (" + textx.Clip(err.Error(), 200) + ")"
	case op != "":
		return "the checkout is in the middle of a " + op
	}
	switch st, err := e.d.Git.Status(ctx, dir); {
	case err != nil:
		return "the checkout cannot be read (" + textx.Clip(err.Error(), 200) + ")"
	case st.Tracked > 0:
		return "the checkout has uncommitted changes to tracked files"
	}
	return ""
}

// The kinds of a carry's look (carryLook) and of its job's end
// (carryResult).
const (
	carryMerged      = "merged"   // the factory merged the new head, the checkout at the merge
	carryConflict    = "conflict" // the fixer merges it: a conflict, or no fixer App
	carryNothing     = "nothing"  // nothing held: the new head is the base
	carryFixerPushed = "fixer"    // the new head holds a held commit: the fixer's push
	carryRewritten   = "rewrite"  // the new head lacks the cycle's base
	carryCapped      = "capped"   // someone else's push past the cycle's cap
	carryGoneBack    = "gone"     // GitHub is back at the cycle's base
	carryWait        = "wait"     // the job could not go on now (cause, words): the next tick tries again
	carryEnd         = "end"      // the carry cannot go on (words): the cycle ends
)

// carryResult is what a carry job found, which the tick takes (carryEnded):
// its kind (carry*), the PR's head it fetched and merged (to), the merge,
// the paths that conflict, a wait's cause and words or an end's words, and
// what holds the checkout's move (heldBy: the move's error, which
// claimWaitWhat names; nil for any other wait).
type carryResult struct {
	kind, to, merge string
	paths           []string
	cause, words    string
	heldBy          error
}

// carryWaits is a carry job's wait of cause (after carryWaitCause), in
// words.
func carryWaits(cause, words string) carryResult {
	return carryResult{kind: carryWait, cause: carryWaitCause + cause, words: words}
}

// carryIn is what PR work w's carry job works from, gathered on the loop
// before it starts: the carry (c), the checkout (dir), whether the cycle
// carried its cap already (capped), who the factory's merge is by and
// whether it may make one (app: a fixer App), the PR's branch, and the
// job's record a restart or a try before left (prior).
type carryIn struct {
	w      registry.PRWork
	c      localCarry
	dir    string
	capped bool
	who    gitx.Signature
	app    bool
	branch string
	prior  *carryRecord
}

// carryWhat names a carry's job in work.json, which `factory install
// --drain` and the drain for a reboot name.
func carryWhat(w registry.PRWork) string {
	return "merge of someone else's push into the held fix of " + workKey(w)
}

// carryRunsWords is what PR work w's turn waits for while carry c's job
// runs.
func carryRunsWords(c localCarry) string {
	return fmt.Sprintf("the carry of the PR's new head %s runs off the loop at the held head %s: the fixer waits", textx.ShortSHA(c.To),
		textx.ShortSHA(c.Held))
}

// tendCarry tends the carry in progress of PR work w's turn t (the file's
// doc) on the loop: while its job runs, it says so once and writes
// nothing; once the job ended, the tick takes its end (carryEnded); with
// none, it starts one (a carry just written, a restart, the next try after
// a wait), a failed move's next try a poll after it.
func (e *Engine) tendCarry(ctx context.Context, w registry.PRWork, t fixerTurn) {
	lc := *t.Local
	c := *lc.Carry
	git := e.mergeGit()
	if git == nil || e.d.Copies == nil || e.d.Git == nil {
		e.endCarry(ctx, w, t, "fix: this factory has no git to merge the PR's new head "+textx.ShortSHA(c.To)+" into the fixer's held commits")
		return
	}
	waited := strings.HasPrefix(e.fixNotes[w.ID], carryWaitCause) // a try after a wait keeps the wait's words
	if job := e.parentJobOf(w.ID, jobCarry, w.Cycle, c.Held); job != nil {
		if !job.ended() {
			if !waited {
				e.fixNote(ctx, w, "carry: runs", carryRunsWords(c))
			}
			return
		}
		e.forgetParentJob(w.ID, job)
		switch {
		case e.bgCtx.Err() != nil: // a drain cut it: the next daemon goes on from the records
			return
		case job.err != nil:
			e.endCarry(ctx, w, t, fmt.Sprintf("fix: the carry of the PR's new head %s into the fixer's held commits failed: %s, so the "+
				"factory pushes nothing", textx.ShortSHA(c.To), textx.Clip(textx.FirstLine(job.err.Error()), 300)))
			return
		}
		e.alertHeldMove(ctx, w, c, job) // fix_carry_wait.go
		e.carryEnded(ctx, w, t, c, job.carry)
		return
	}
	in := carryIn{w: w, c: c, dir: t.CheckoutPath, capped: lc.Carries >= fixCarryCap, branch: e.headRefOf(ctx, w)}
	_, in.who, in.app = e.fixerSignature(t.Identity)
	if rec, ok := e.readCarry(w, c); ok {
		if rec.Fails > 0 && e.now().Before(rec.Failed.Add(e.poll())) { // a failed move's next try comes a poll after it (its wait said)
			return
		}
		in.prior = &rec
	}
	if !waited {
		delete(e.fixNotes, w.ID)
	}
	e.goParent(w, jobCarry, c.Held, carryWhat(w), func(ctx context.Context, job *parentJob) error {
		var err error
		job.carry, err = e.carryJob(ctx, git, in, job)
		return err
	})
	if !waited {
		e.fixNote(ctx, w, "carry: runs", carryRunsWords(c))
	}
}

// carryEnded acts on the tick on res, the end of carry c's job of PR work
// w's turn t: a wait is said (the next tick tries again), and every other
// end is written in the turn (carryKind).
func (e *Engine) carryEnded(ctx context.Context, w registry.PRWork, t fixerTurn, c localCarry, res carryResult) {
	c.To = cmp.Or(res.to, c.To)
	switch res.kind {
	case carryWait:
		e.fixNote(ctx, w, res.cause, res.words)
	case carryEnd:
		e.endCarry(ctx, w, t, res.words)
	case carryGoneBack:
		e.carryGone(ctx, w, t, c)
	case carryMerged:
		e.finishCarry(ctx, w, t, c, res.merge, false)
	default:
		e.carryKind(ctx, w, t, c, res.kind, res.paths)
	}
}

// carryJob is the carry's job off the loop (the file's doc), of PR work
// in.w's carry in.c in the checkout at in.dir: a merge made before (its
// record) is moved to; else, with the checkout at the held head and clean,
// GitHub's head is read again, fetched into the main clone, looked at and
// merged (carryLook), the merge recorded before the move. Its end is the
// tick's to take (carryResult); an error is a stop that cut it, or a
// drain's.
func (e *Engine) carryJob(ctx context.Context, git MergeGit, in carryIn, job *parentJob) (carryResult, error) {
	c, w := in.c, in.w
	rec := carryRecord{Work: w.ID, Cycle: w.Cycle, Base: c.Base, Held: c.Held, To: c.To, At: e.now().UTC()}
	if in.prior != nil {
		rec = *in.prior
	}
	head, err := e.d.Git.RevParse(ctx, in.dir, "HEAD")
	if err != nil {
		return carryWaits("head", "the checkout's HEAD cannot be read for the carry ("+textx.Clip(err.Error(), 200)+"): the next tick reads it again"), nil
	}
	switch {
	case rec.Merge != "" && (head == rec.Merge || head == c.Held): // a restart, or a try, after the merge: move to it, once made
		return e.carryMoveTo(ctx, in, job, rec)
	case head != c.Held:
		if e.isCarryMerge(ctx, in.dir, head, c) { // a merge of the two checked out with no record of it: its data steps still run
			rec.To, rec.Merge, rec.Moved = c.To, head, false
			return e.recordAndMove(ctx, in, job, rec)
		}
		return carryResult{kind: carryEnd, words: fmt.Sprintf("fix: the checkout is at %s, not the fixer's held head %s, so the factory merges "+
			"nothing into it", textx.ShortSHA(head), textx.ShortSHA(c.Held))}, nil
	}
	if why := e.checkoutClean(ctx, in.dir); why != "" {
		return carryResult{kind: carryEnd, words: "fix: " + why + ", so the factory merges nothing into the fixer's held commits"}, nil
	}
	to, wait := e.carryHead(ctx, w, c)
	switch {
	case wait.kind != "":
		return wait, nil
	case to == c.Base: // GitHub is back at the cycle's base: nothing moved, the cycle goes on as it was
		return carryResult{kind: carryGoneBack, to: to}, nil
	}
	c.To = to
	kind, merge, paths, err := e.carryLook(ctx, git, in.dir, c, in.capped, in.who, in.app, in.branch)
	switch {
	case err != nil:
		return carryWaits("look", "the PR's new head "+textx.ShortSHA(to)+" cannot be merged into the fixer's held commits yet ("+
			textx.Clip(textx.FirstLine(err.Error()), 200)+"): the next tick tries again"), nil
	case kind == carryConflict:
		if why := e.carryBringsConfig(ctx, git, in, c); why != "" { // fix_project_move.go: never merged under a session that reloads it
			return carryResult{kind: carryEnd, to: to, words: why}, nil
		}
		return carryResult{kind: kind, to: to, paths: paths}, nil
	case kind != carryMerged:
		return carryResult{kind: kind, to: to, paths: paths}, nil
	}
	rec.To, rec.Merge, rec.Moved, rec.Fails, rec.Failed, rec.Why = to, merge, false, 0, time.Time{}, ""
	rec.HeldSince, rec.Alerted = time.Time{}, false
	return e.recordAndMove(ctx, in, job, rec)
}

// recordAndMove writes rec, a carry job's record that names its merge,
// before the checkout moves to it (carryMoveTo): a restart moves to this
// merge, never makes another.
func (e *Engine) recordAndMove(ctx context.Context, in carryIn, job *parentJob, rec carryRecord) (carryResult, error) {
	rec.At = e.now().UTC()
	if err := e.writeCarry(in.w, job, rec); err != nil {
		if errors.Is(err, context.Canceled) {
			return carryResult{}, err
		}
		return carryWaits("record", "the carry's record cannot be written ("+err.Error()+"): the carry waits"), nil
	}
	return e.carryMoveTo(ctx, in, job, rec)
}

// carryHead is GitHub's head of PR work w for carry c, read again (it may
// have moved since the carry began) and fetched into the main clone's fix
// ref by the PR's number, where the fetch must find it; a wait (its kind
// set) says why not. A head back at the carry's base is GitHub's still.
func (e *Engine) carryHead(ctx context.Context, w registry.PRWork, c localCarry) (string, carryResult) {
	to := c.To
	if e.d.GitHub != nil {
		v, err := e.d.GitHub.ViewPR(ctx, w.Repo, w.Number)
		if err != nil {
			return "", carryWaits("read", "the PR's head on GitHub cannot be read for the carry ("+readFailed("", err)+"): the next tick reads it again")
		}
		to = cmp.Or(v.HeadSHA, to)
	}
	clone, err := e.d.Copies.FixClone(ctx, w)
	if err != nil {
		return "", carryWaits("clone", "the main clone of the fix checkout cannot be found ("+textx.Clip(err.Error(), 200)+"): the carry waits")
	}
	got, err := e.mergeGit().FetchPRInto(ctx, clone, w.Number, fixRef(w.Number))
	switch {
	case err != nil:
		return "", carryWaits("fetch", "the PR's new head "+textx.ShortSHA(to)+" cannot be fetched ("+textx.Clip(textx.FirstLine(err.Error()), 200)+
			"): the next tick fetches it again")
	case got != to:
		return "", carryWaits("fetch: "+got, fmt.Sprintf("the fetch of the PR's head found %s, GitHub named %s: the next tick reads both again",
			textx.ShortSHA(got), textx.ShortSHA(to)))
	}
	return to, carryResult{}
}

// carryLook looks at carry c in a repository of the factory's own whose
// objects are the checkout at dir's (IsolatedWrite): the fixer's push (a
// held commit on the new head), a rewritten branch (the new head lacks the
// base), past the cap (capped), nothing held, a merge the fixer makes (no
// fixer App: app false; a conflict, its paths), else the factory's merge
// of the held head and the new head by who, on branch's history.
func (e *Engine) carryLook(ctx context.Context, git MergeGit, dir string, c localCarry, capped bool, who gitx.Signature, app bool,
	branch string) (kind, merge string, paths []string, err error) {
	err = git.IsolatedWrite(ctx, dir, func(iso string) error {
		if c.Held != c.Base {
			chain, err := git.FirstParentIdentities(ctx, iso, c.Base, c.Held)
			if err != nil {
				return err
			}
			for _, h := range chain {
				on, err := git.IsAncestor(ctx, iso, h.SHA, c.To)
				if err != nil {
					return err
				}
				if on {
					kind = carryFixerPushed
					return nil
				}
			}
		}
		has, err := git.IsAncestor(ctx, iso, c.Base, c.To)
		switch {
		case err != nil:
			return err
		case !has:
			kind = carryRewritten
			return nil
		case capped:
			kind = carryCapped
			return nil
		case c.Held == c.Base:
			kind = carryNothing
			return nil
		case !app:
			kind = carryConflict
			return nil
		}
		tree, conflicts, err := git.MergeTree(ctx, iso, c.Held, c.To)
		switch {
		case err != nil:
			return err
		case len(conflicts) > 0:
			kind, paths = carryConflict, conflicts
			return nil
		}
		merge, err = git.CommitTree(ctx, iso, tree, []string{c.Held, c.To}, carryMessage(c, branch), who)
		kind = carryMerged
		return err
	})
	return kind, merge, paths, err
}

// carryMessage is the message of the carry's merge: its own, so nothing
// that reads a merge of the base ("Merge branch '<base>' into …", the
// report's "Merge <base sha7>") takes it for one.
func carryMessage(c localCarry, branch string) string {
	return fmt.Sprintf("Merge %s, a push to %s, into the held fix", textx.ShortSHA(c.To), cmp.Or(branch, "the PR's branch"))
}

// isCarryMerge reports whether head, a commit in the checkout at dir, is a
// merge of carry c's held head and new head, its parents read in a
// repository of the factory's own.
func (e *Engine) isCarryMerge(ctx context.Context, dir, head string, c localCarry) bool {
	git := e.mergeGit()
	var parents []string
	err := git.Isolated(ctx, dir, func(iso string) error {
		var err error
		parents, err = git.Parents(ctx, iso, head)
		return err
	})
	return err == nil && slices.Equal(parents, []string{c.Held, c.To})
}

// carryMoveTo moves PR work in.w's checkout to the merge of carry record
// rec (MoveFix) off the loop, unless the record says it moved, and records
// the move. A move that waits for a pane in the checkout or a hold of it
// (claimWaitWhat: a run of the fixer's in flight, you in its pane, a
// guard) costs nothing and is tried again at the next tick (heldMove, which
// records since when, across the tries and a restart); one that fails
// counts in the record, its next try a poll later, and the carryMoveTries-
// th in a row ends the carry (P3-4 of the carry's review).
func (e *Engine) carryMoveTo(ctx context.Context, in carryIn, job *parentJob, rec carryRecord) (carryResult, error) {
	done := carryResult{kind: carryMerged, to: rec.To, merge: rec.Merge}
	if rec.Moved {
		return done, nil
	}
	fc, err := e.d.Copies.MoveFix(ctx, in.w, rec.Merge)
	e.keptAfter(in.w, fc.Kept) // fix_kept.go: what the move's guard kept, which the next tick records
	switch {
	case err == nil:
	case ctx.Err() != nil: // a drain or a stop cut it: the record goes on, and the move runs again from it
		return carryResult{}, ctx.Err()
	case claimWaitWhat(err) != "":
		return e.heldMove(in.w, job, rec, err)
	default:
		rec.HeldSince, rec.Alerted = time.Time{}, false
		rec.Fails, rec.Failed, rec.Why = rec.Fails+1, e.now().UTC(), textx.Clip(textx.FirstLine(err.Error()), 200)
		e.log.Warn("fix lane: move a fix checkout to a carry's merge", "work", in.w.ID, "merge", textx.ShortSHA(rec.Merge), "try", rec.Fails, "err", err)
		if werr := e.writeCarry(in.w, job, rec); errors.Is(werr, context.Canceled) {
			return carryResult{}, werr
		}
		if rec.Fails >= carryMoveTries {
			return carryResult{kind: carryEnd, words: fmt.Sprintf("fix: the checkout could not move to the factory's merge %s of the PR's new head "+
				"%s: %d tries in a row failed, the last with %s, so the factory pushes nothing", textx.ShortSHA(rec.Merge), textx.ShortSHA(rec.To),
				rec.Fails, rec.Why)}, nil
		}
		return carryWaits("move", fmt.Sprintf("the checkout cannot move to the merge %s of the PR's new head %s (%s): try %d of %d failed, and "+
			"the next comes a poll later", textx.ShortSHA(rec.Merge), textx.ShortSHA(rec.To), rec.Why, rec.Fails, carryMoveTries)), nil
	}
	rec.Moved, rec.Fails, rec.Failed, rec.Why, rec.HeldSince, rec.Alerted = true, 0, time.Time{}, "", time.Time{}, false
	if err := e.writeCarry(in.w, job, rec); errors.Is(err, context.Canceled) {
		return carryResult{}, err
	} else if err != nil { // the tick takes the move from the result; a restart moves again, which MoveFix's steps keep to nothing
		e.log.Warn("fix lane: record a carry's move", "work", in.w.ID, "err", err)
	}
	return done, nil
}

// carryGone drops carry c of PR work w's turn t, whose PR is back at the
// cycle's base on GitHub, and goes on as the cycle would have: a held turn's
// step decided on its held head, else the push turn (again, after a
// rejected push).
func (e *Engine) carryGone(ctx context.Context, w registry.PRWork, t fixerTurn, c localCarry) {
	lc := *t.Local
	lc.Carry = nil
	if c.At == carryHeld {
		e.heldStep(ctx, w, t, lc, c.Held)
		return
	}
	lc.Next = localNextPush
	e.tendLocal(ctx, w, e.settleLocal(ctx, w, t, lc))
}

// carryKind acts on what carryLook found of carry c of PR work w's turn t,
// but a merge (finishCarry).
func (e *Engine) carryKind(ctx context.Context, w registry.PRWork, t fixerTurn, c localCarry, kind string, paths []string) {
	lc := *t.Local
	switch kind {
	case carryFixerPushed:
		e.failTurn(ctx, w, t, fixerPushedWords(c, t.Report)+e.typedWords(ctx, t))
	case carryRewritten:
		e.endCarry(ctx, w, t, fmt.Sprintf("fix: the PR's branch was rewritten while the factory held the fixer's commits: GitHub's head %s "+
			"lacks the cycle's base %s, so the factory merges nothing into them and pushes nothing", textx.ShortSHA(c.To), textx.ShortSHA(c.Base)))
	case carryCapped:
		e.endCarry(ctx, w, t, fmt.Sprintf("fix: the PR's branch moved %d times during the fix, the last to %s by someone else's push: the "+
			"factory carries at most %d moves into the fixer's held commits in one cycle, so it pushes nothing", lc.Carries+1, textx.ShortSHA(c.To),
			fixCarryCap))
	case carryNothing:
		e.finishCarry(ctx, w, t, c, "", false)
	case carryConflict:
		e.askCarry(ctx, w, t, c, paths)
	default:
		e.endCarry(ctx, w, t, "fix: the carry of the PR's new head "+textx.ShortSHA(c.To)+" ended as "+kind+", which the factory does not know")
	}
}

// fixerPushedWords end a loop whose new head, seen by carry c, holds the
// fixer's held commits: a held turn's own push in today's words, a push
// turn's push that failed as a failed push does (report, its report).
func fixerPushedWords(c localCarry, report string) string {
	switch c.At {
	case carryPushFailed:
		return "fix run failed: the fixer's push failed: " + report
	case carryPush:
		return fmt.Sprintf("fix loop ended: GitHub shows %s as the PR's head before the fixer's push turn, with the fixer's commits on it: it "+
			"pushed before the factory's local review of its commits ended (its prompt held the push): no round reviewed what went out",
			textx.ShortSHA(c.To))
	}
	return fmt.Sprintf("fix loop ended: GitHub shows %s as the PR's head after the fixer's held turn, which pushed before the factory's local "+
		"review of its commits (its prompt held the push): no round reviewed what went out", textx.ShortSHA(c.To))
}

// askCarry asks the fixer of PR work w's turn t to merge carry c's new head
// itself (a conflict in paths, or no fixer App): the carry recorded as
// asked, its paths, the cycle's next step a held turn (carryText).
func (e *Engine) askCarry(ctx context.Context, w registry.PRWork, t fixerTurn, c localCarry, paths []string) {
	lc := *t.Local
	c.Asked, c.Paths = true, paths
	lc.Carry, lc.Next = &c, localNextCarry
	why := "the fix role's identity is no fixer App, so the fixer merges it"
	if len(paths) > 0 {
		why = fmt.Sprintf("their merge conflicts in %s, so the fixer merges it", textx.Count(len(paths), "file", "files"))
	}
	t = e.settleLocal(ctx, w, t, lc)
	e.event(ctx, w.TaskID, "fix.carry_conflict", registry.PhaseInfo, fmt.Sprintf("%s: someone else's push moved the PR's head from %s to %s %s, "+
		"while the factory held the fixer's commits at %s: %s in a held turn", workKey(w), textx.ShortSHA(c.Base), textx.ShortSHA(c.To),
		carrySeen(c.At), textx.ShortSHA(c.Held), why))
	e.tendLocal(ctx, w, t)
}

// carryAnswered reads, from git, the held turn t of PR work w in which the
// fixer merged the carry's new head (askCarry): one merge of the held head
// and the new head on top of the held head goes on (finishCarry, a round
// after it); a HEAD still at the held head (a conflict it could not
// resolve, which its report lists under Needs you) or anything else ends
// the cycle without a push.
func (e *Engine) carryAnswered(ctx context.Context, w registry.PRWork, t fixerTurn, rep fixwork.FixReport) {
	c := *t.Local.Carry
	head, err := e.d.Git.RevParse(ctx, t.CheckoutPath, "HEAD")
	switch {
	case err != nil:
		e.fixNote(ctx, w, "carry head", "the checkout's HEAD cannot be read after the fixer's merge ("+textx.Clip(err.Error(), 200)+"): the next tick reads it again")
	case head == c.Held:
		e.endCarry(ctx, w, t, fmt.Sprintf("fix: the fixer did not merge %s, someone else's push, into its held commits (its report %s says why "+
			"under Needs you), so nothing is pushed", textx.ShortSHA(c.To), t.Report))
	case saysConflict(rep): // a merge it says must not go out, and could not undo
		e.endCarry(ctx, w, t, fmt.Sprintf("fix: the fixer says under Needs you that its merge of %s, someone else's push, cannot go out, and the "+
			"checkout still holds it (its report %s), so nothing is pushed", textx.ShortSHA(c.To), t.Report))
	case e.mergeGit() == nil || !e.isCarryMerge(ctx, t.CheckoutPath, head, c):
		e.endCarry(ctx, w, t, fmt.Sprintf("fix: the fixer's turn left the checkout at %s, which is no merge of its held head %s and the PR's "+
			"new head %s alone, so nothing is pushed", textx.ShortSHA(head), textx.ShortSHA(c.Held), textx.ShortSHA(c.To)))
	default:
		if why := e.checkoutClean(ctx, t.CheckoutPath); why != "" {
			e.endCarry(ctx, w, t, fmt.Sprintf("fix: after the fixer's merge %s %s, so nothing is pushed", textx.ShortSHA(head), why))
			return
		}
		e.finishCarry(ctx, w, t, c, head, true)
	}
}

// finishCarry ends carry c of PR work w's turn t at merge (the factory's,
// the fixer's: fixerMerged, or none when nothing was held): one write moves
// the cycle's base, the turn's HeadBefore and the local review's head to
// the new head and the merge, counts the carry, keeps the merge (Carried)
// and drops the fixer's merge of the base (lc.Merge: the new head lacks it,
// so the change from it to the merge holds the base's side), and records
// the next step (carryStep); fix.carried says so, then the step runs.
func (e *Engine) finishCarry(ctx context.Context, w registry.PRWork, t fixerTurn, c localCarry, merge string, fixerMerged bool) {
	lc := *t.Local
	last := lc.last()
	reviewed := last != nil && last.Ended && last.Head == c.Held
	same := false
	if reviewed && merge != "" && !fixerMerged {
		same = e.samePatch(ctx, t.CheckoutPath, cmp.Or(last.Base, lc.from()), c.Held, c.To, merge)
	}
	switch conflict := e.cycleConflict(w); {
	case lc.Full != "":
	case conflict.SHA != "": // the new head lacks the fixer's merge of the base: the change from it holds the base's side
		lc.Full = fmt.Sprintf("the PR's head moved to %s, which lacks the fixer's merge of %s, so the change from it holds the base's side",
			textx.ShortSHA(c.To), conflict.Base)
	case fixerMerged: // a round always runs after the fixer's own merge
		lc.Full = fmt.Sprintf("the fixer merged %s, someone else's push, into its commits itself", textx.ShortSHA(c.To))
	}
	lc.Base, lc.Head, lc.Carry, lc.Carries = c.To, cmp.Or(merge, c.Held), nil, lc.Carries+1
	if lc.Merge != "" {
		lc.Carriers = append(slices.Clone(lc.Carriers), lc.Merge)
	}
	if fixerMerged && merge != "" { // its resolution can drop a line of the held side, which the change from the new head does not show
		lc.Carriers = append(slices.Clone(lc.Carriers), merge)
	}
	lc.Merge, lc.RemergeFiles, lc.Under = "", nil, ""
	if merge != "" {
		lc.Carried = merge
	}
	t.HeadBefore = c.To
	stop, words := e.carryStep(ctx, w, t, &lc, c, reviewed, same, fixerMerged)
	t = e.settleLocal(ctx, w, t, lc)
	e.event(ctx, w.TaskID, "fix.carried", registry.PhaseInfo, carriedWords(workKey(w), c, merge, fixerMerged, reviewed, same, words))
	if stop {
		e.stopAtLocalCap(ctx, w, t, lc, *lc.last(), "the fixer committed nothing on its findings")
		return
	}
	e.tendLocal(ctx, w, t)
}

// carryStep is the cycle's next step after carry c into lc (finishCarry):
// nothing held keeps the step (at a held turn's end, the push of nothing);
// the fixer's own merge gets a round; the same patch as the round that
// reviewed the held head keeps the step (stop: at a held turn's end, that
// round's cap); a cycle with no round yet gets the skip rule on the merge;
// anything else a round, Skipped and Stop cleared. words names it.
func (e *Engine) carryStep(ctx context.Context, w registry.PRWork, t fixerTurn, lc *cycleLocal, c localCarry, reviewed, same,
	fixerMerged bool) (stop bool, words string) {
	round := func() (bool, string) {
		lc.Next, lc.Skipped, lc.Stop = localNextRound, "", ""
		return false, "a local round reviews the merge"
	}
	if c.At == carryPushFailed { // the step the cycle had: its push turn, which runs again
		lc.Next = localNextPush
	}
	switch {
	case c.Held == c.Base:
		if c.At == carryHeld {
			lc.Next, lc.Skipped = localNextPush, "the fixer committed nothing, so its local review had nothing to review"
		}
		return false, "the fixer goes on to its push turn"
	case fixerMerged:
		return round()
	case reviewed && same && c.At == carryHeld:
		return true, "the cycle stops at its cap: the fixer committed nothing on the last round's findings"
	case reviewed && same:
		return false, "the fixer pushes"
	case len(lc.Rounds) == 0:
		if why := e.localSkip(ctx, w, t, *lc, lc.Head); why != "" {
			lc.Next, lc.Skipped, lc.Stop = localNextPush, why, ""
			return false, "the local round is skipped (" + why + "): the fixer pushes"
		}
	}
	return round()
}

// carriedWords is fix.carried's text of carry c (the factory's merge, the
// fixer's or none), whether a round had reviewed the held head and the
// patch stayed the same, and the next step's words.
func carriedWords(key string, c localCarry, merge string, fixerMerged, reviewed, same bool, next string) string {
	moved := fmt.Sprintf("%s: someone else's push moved the PR's head from %s to %s %s, while the factory held the fixer's commits at %s",
		key, textx.ShortSHA(c.Base), textx.ShortSHA(c.To), carrySeen(c.At), textx.ShortSHA(c.Held))
	var did string
	switch {
	case merge == "":
		did = "the fixer had committed nothing, so nothing is merged and the cycle goes on from the new head"
	case fixerMerged:
		did = "the fixer merged it into them as " + textx.ShortSHA(merge)
	case !reviewed:
		did = "the factory merged it into them as " + textx.ShortSHA(merge) + "; no local round had reviewed the held commits"
	case same:
		did = "the factory merged it into them as " + textx.ShortSHA(merge) + "; the fixer's change on the new head is the same patch the " +
			"local round reviewed"
	default:
		did = "the factory merged it into them as " + textx.ShortSHA(merge) + "; the fixer's change on the new head is another patch than " +
			"the local round reviewed"
	}
	return moved + ": " + did + ": " + next
}

// samePatch reports whether the fixer's change on the new head (to..merge)
// is the patch a local round reviewed (base..held), both read in a
// repository of the factory's own with fixed flags (ChangePatchID); a read
// that fails, or an empty change, is no same patch.
func (e *Engine) samePatch(ctx context.Context, dir, base, held, to, merge string) bool {
	git := e.mergeGit()
	var reviewed, now string
	err := git.Isolated(ctx, dir, func(iso string) error {
		var err error
		if reviewed, err = git.ChangePatchID(ctx, iso, base, held); err != nil {
			return err
		}
		now, err = git.ChangePatchID(ctx, iso, to, merge)
		return err
	})
	if err != nil {
		e.log.Info("fix lane: the patch ids of a carry; a round reviews the merge", "dir", dir, "err", err)
		return false
	}
	return reviewed != "" && reviewed == now
}

// endCarry ends PR work w's cycle, whose carry cannot go on (msg, "fix: …"),
// without a push: the held head kept under fixKeptRef in the main clone
// (keptWords), the turn settled as the local review's stop (needs you).
func (e *Engine) endCarry(ctx context.Context, w registry.PRWork, t fixerTurn, msg string) {
	held := t.Local.Head
	base := t.Local.Base
	if c := t.Local.Carry; c != nil {
		held, base = c.Held, c.Base
	}
	e.stopLocal(ctx, w, t, msg+e.keptWords(ctx, w, base, held))
}

// keptWords keeps held, the fixer's held head of PR work w, under
// fixKeptRef in the main clone, and says so ("; the held head … is kept as
// <ref> in <clone>"), or that it could not; "" when nothing is held (held
// is base). The keep is recorded on the PR's work as a release's is
// (noteKept, fix_kept.go), with the held commits counted from base along
// the first parents and the head's kind read with them (heldCommits). What
// a move of this carry noted off the loop is recorded first
// (noteKeptAfter): a move's guard that kept the same head under the same
// ref and then failed is that ref's one record and one event.
func (e *Engine) keptWords(ctx context.Context, w registry.PRWork, base, held string) string {
	if held == "" || held == base {
		return ""
	}
	git := e.mergeGit()
	if git == nil || e.d.Copies == nil {
		return "; the held head " + textx.ShortSHA(held) + " is in the fix checkout"
	}
	ref := fixKeptRef(w.Number, held)
	clone, err := e.d.Copies.FixClone(ctx, w)
	if err == nil {
		err = git.UpdateRef(ctx, clone, ref, held)
	}
	if err != nil {
		e.log.Warn("fix lane: keep a carry's held head", "work", w.ID, "ref", ref, "err", err)
		return "; the held head " + textx.ShortSHA(held) + " could not be kept under a ref (" + textx.Clip(err.Error(), 120) + ")"
	}
	e.noteKeptAfter(ctx)
	commits, merge := e.heldCommits(ctx, clone, base, held)
	e.noteKept(ctx, w, []fixwork.KeptCommit{{Ref: ref, SHA: held, Commits: commits, Merge: merge, Clone: clone, At: e.now().UTC()}})
	return fmt.Sprintf("; the held head %s is kept as %s in %s", textx.ShortSHA(held), ref, clone)
}

// heldCommits counts the fixer's held commits from base to held, the first
// parents alone (the chain the carry holds), in a repository of the
// factory's own on clone's objects, and says whether held is a merge (two
// parents or more, as the chain names them); 0 when they cannot be read,
// which the record says as a count not known.
func (e *Engine) heldCommits(ctx context.Context, clone, base, held string) (n int, merge bool) {
	git := e.mergeGit()
	if git == nil || base == "" {
		return 0, false
	}
	if err := git.Isolated(ctx, clone, func(iso string) error {
		chain, err := git.FirstParentIdentities(ctx, iso, base, held)
		n = len(chain)
		merge = slices.ContainsFunc(chain, func(c gitx.CommitIdentity) bool { return c.SHA == held && len(c.Parents) > 1 })
		return err
	}); err != nil {
		e.log.Info("fix lane: count a carry's held commits", "clone", clone, "err", err)
		return 0, false
	}
	return n, merge
}

// carryText is the prompt of the held turn in which the fixer of turn t
// merges the carry's new head (askCarry): the two SHAs, the paths that
// conflict (named, at most maxCarryPaths), the skill's base merge as the
// way, and the hold again; never a line of the PR's.
func carryText(t fixerTurn) func(report, marker string) string {
	c := t.Local.Carry
	conflict := ""
	if names := carryPaths(c.Paths); names != "" {
		conflict = " Its merge conflicts with your commits in " + names + "."
	}
	return func(report, marker string) string {
		return fmt.Sprintf("The PR's branch moved to %s by someone else's push while the factory held your commits for its local review.%s "+
			"Merge it into your held head %s as the skill's carry merge (section 2) says: `git merge --no-edit %s`, then resolve its conflicts "+
			"as the base merge resolves them, with the specs through the db-lock line; list a conflict that needs a product decision under "+
			"Needs you, with a line `- conflict: <path>: <why>`, and abort a merge whose specs fail, with such a line too (`git merge --abort`, or `git reset --keep %s` for a merge that committed itself). "+
			"The commits it brings are someone else's: never judge, fix or refactor them. Make no other commit, and again push nothing, post "+
			"no reply and leave the description as it is. Write your report to %s, its first line `%s`, as your last one, and end your turn: "+
			"the factory reviews your commits again.", textx.ShortSHA(c.To), conflict, textx.ShortSHA(c.Held), c.To, c.Held, report, marker)
	}
}

// maxCarryPaths bounds the conflicting paths carryText names.
const maxCarryPaths = 10

// carryPaths names paths as the prompt does (`a`, `b`, and n more), with
// none that a backtick or a control character would break out of; "" for
// none.
func carryPaths(paths []string) string {
	var named []string
	for _, p := range paths {
		if strings.ContainsFunc(p, func(r rune) bool { return r == '`' || r < ' ' || r == 0x7f }) || len(named) == maxCarryPaths {
			continue
		}
		named = append(named, "`"+p+"`")
	}
	if len(named) == 0 {
		return textx.Count(len(paths), "file", "files")
	}
	if more := len(paths) - len(named); more > 0 {
		return strings.Join(named, ", ") + fmt.Sprintf(" and %d more", more)
	}
	return strings.Join(named, ", ")
}

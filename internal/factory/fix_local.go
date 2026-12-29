package factory

// A fix cycle's local rounds (DECISIONS "A fix cycle's local rounds"; T5a of
// the fix loop's move, plan section 5): between the fixer's fix and its
// push, magnum's local review runs on the fixer's commits in the PR's fix
// checkout, as the task's local review runs on a task's change
// (review.go), so a fix goes out reviewed and magnum's re-review of the
// push can build on the round (T5b's local check).
//
//   - The hold. With [factory] fix_local_review on and the daemon's local
//     reviewer wired (Deps.Review), the cycle's first fixer turn is held
//     before its push: its prompt names no push line
//     (agents.FixPromptInput.HoldPush) and asks for the commits and a
//     report alone. A held turn that pushed anyway (GitHub's head at its
//     end holds its commits) fails the loop: no round reviewed what went
//     out. Someone else's push meanwhile is merged into the held commits,
//     and the cycle goes on (fix_carry.go).
//   - The skip rule. A small fix that answers only P3 findings skips the
//     round (localSkip): magnum's review it fixes posted no P0 to P2 and
//     keeps none open, its verdict does not block, it has no Description
//     ✗, no other reviewer's item was handed to the fixer, and the fix's
//     commits change at most fixLocalSkipLines code lines, counted as the
//     delta check counts them (engine.MeasureDelta) over git's diff of the
//     commits in the checkout, an added file's lines as any other's. A
//     fixer that committed nothing has nothing to review either.
//   - The rounds. At most fixLocalRounds rounds per cycle, each a review
//     cycle of the PR work (registry.BeginWorkCycle), run off the loop
//     (launchFixRound) at the lowest priority: after the drain and the
//     machine's holds, magnum's real rounds (Magnum.Busy), Codex's soft cap
//     and magnum's review session, and only in a free heavy slot no task
//     waits for (fixHeavySlot), in phase local_review, which holds magnum's
//     rounds on the PR as fixing does. A clean round goes to the push; a
//     blocking one hands its findings to the fixer (review-<n>.json in the
//     PR work's folder) for a held fix turn, then the next round. The last
//     allowed round that still blocks, or a blocking round the fixer then
//     committed nothing on, is the cap: its safe stop (cap_go_on's rule: no
//     P0 or P1, no blocking verdict, cap_go_on above 0) pushes, any other
//     stop needs you, its commits unpushed. A round that did not finish runs
//     again once, on the same head, as the same round (rerunLocal, offRerun),
//     and needs you only when its run again did not finish either.
//   - The push. A turn of the same fixer, prompted to go on with the skill
//     from its push: the push line, the description, the replies and the
//     report naming every commit the push sent. Its end is settled as any
//     fixer's turn (fix_settle.go), and the forced re-review's request
//     carries the cycle's last local round (Cycle, SHA, PromptHash: the
//     reviewer's Q1 on T5a) whatever its exit and head, none when the cycle
//     ran no round: magnum decides between the local check and a full
//     re-review (T5b).
//   - One cycle counts once (the reviewer's Q2). Every later turn of the
//     cycle is a new run in the same session that marks the run before it
//     continued (runtime.FixerContinued, through Runtime.ContinueFixer, as
//     a pause's continue does), so `magnum stats` FIX CYCLES and the Fixer
//     trial count the cycle in its last run; the loop's record counts no
//     extra turn (turnStarted runs for the cycle's first alone), and the
//     cap counts cycles.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// fixLocalRounds bounds a fix cycle's local rounds (plan section 4's
	// default: at most 2 per cycle).
	fixLocalRounds = 2
	// fixLocalSkipLines is the skip rule's bound: a fix of P3 findings
	// alone that changes at most this many code lines skips the round (plan
	// section 4's default).
	fixLocalSkipLines = 40
	// turnLocal is the state of a fixer's turn whose held fix ended: the
	// cycle's local review decides what comes next (cycleLocal.Next).
	turnLocal = "local_review"
	// settledLocalStop is a turn the cycle's local review stopped for you
	// (an unsafe stop at its cap, a round that did not finish): its words
	// are the turn's Why.
	settledLocalStop = "local_stop"
)

// The next steps of a cycle's local review (cycleLocal.Next).
const (
	localNextRound = "round" // a local round reviews the fixer's commits
	localNextFix   = "fix"   // the fixer fixes the last round's findings (held)
	localNextPush  = "push"  // the fixer pushes
)

// cycleLocal is a fix cycle's local review as the turn's record keeps it
// (fixerTurn.Local): whether the cycle's turns hold the push (Hold), the
// head the cycle fixes, where the fix's change starts (Base: the PR's
// remote head the claim fetched), the fixer's HEAD its last held turn left
// (Head), the step that comes next (Next) and whether the push turn went
// out (Pushing), the rounds it ran, oldest first, why it skipped them
// (Skipped) and the words of a safe stop at its cap (Stop).
type cycleLocal struct {
	Hold    bool        `json:"hold"`
	Base    string      `json:"base"`
	Head    string      `json:"head,omitempty"`
	Next    string      `json:"next,omitempty"`
	Pushing bool        `json:"pushing,omitempty"`
	Rounds  []localPass `json:"rounds,omitempty"`
	Skipped string      `json:"skipped,omitempty"`
	Stop    string      `json:"stop,omitempty"`
	// Merge is the fixer's merge of the base's tip its prompt named, read
	// from git (U1 of T4c.1's brief check: heldMerge): the rounds review
	// Merge..Head with its remerge diff (on RemergeFiles), and the skip rule
	// counts the same lines, so no round reviews the base's side. Under is the
	// merge of an older tip of the base that Merge was made on, one an earlier
	// turn left (fix_late.go), whose remerge diff the round reads too. Full says
	// why a cycle whose prompt named a conflict reviews from Base instead,
	// with no skip ("" for none).
	Merge        string   `json:"merge,omitempty"`
	RemergeFiles []string `json:"remerge_files,omitempty"`
	Under        string   `json:"under,omitempty"`
	// Kept is the merge an earlier turn made that the cycle's fixer started
	// from (fix_late.go), of the base's tip KeptTip: no skip of the review.
	Kept    string `json:"kept,omitempty"`
	KeptTip string `json:"kept_tip,omitempty"`
	// Carriers are the fixer's merges of the base that a carry took out of
	// Merge, and its merges of someone else's push for a carry: a round of the whole change still reads what they resolved.
	Carriers []string `json:"carriers,omitempty"`
	Full     string   `json:"full,omitempty"`
	// The carry (fix_carry.go): the moves of the PR's head by someone
	// else's push that the cycle merged into the fixer's held commits
	// (Carries, at most fixCarryCap), the carry in progress (Carry, written
	// before its merge, so a restart resumes it) and the last carry's merge
	// (Carried), a HEAD the push may send that no report of the fixer's
	// lists.
	Carries int         `json:"carries,omitempty"`
	Carry   *localCarry `json:"carry,omitempty"`
	Carried string      `json:"carried,omitempty"`
}

// from is where the cycle's rounds review from: the fixer's merge of the
// base (Merge), else the cycle's base.
func (l cycleLocal) from() string { return cmp.Or(l.Merge, l.Base) }

// localPass is one local round of a cycle: its review cycle (id and number
// in the PR work's rounds), the head it reviewed and where its review
// started (Base: the cycle's from() then; "" in a record from before the
// carry), the hash of its judge's prompt (LocalJudgePromptHash), its exit
// once it ended (Ended) and the findings it handed the fixer (Blocking,
// Handed: the reversal's, fix_escapes.go). Its findings are in its result
// in the PR work's folder (local-review-<n>.json), never here.
type localPass struct {
	Cycle      int64  `json:"cycle"`
	N          int    `json:"n"`
	Head       string `json:"head"`
	Base       string `json:"base,omitempty"`
	PromptHash string `json:"prompt_hash,omitempty"`
	Ended      bool   `json:"ended,omitempty"`
	Exit       string `json:"exit,omitempty"`
	Blocking   int    `json:"blocking,omitempty"`
	Handed     bool   `json:"handed,omitempty"`
	// Again says why the round runs again, once (DECISIONS "The factory
	// resolves people's reviews"): its run ended unavailable by itself (a
	// refusal, an error, a time-out, needs attention, blocked, unheard, no
	// outcome, a result that does not parse: rerunLocal), or the tick
	// cancelled it for a kind off the PR's work since its start
	// (cancelOffRounds: offRerun). Rerun says the pass is that run again,
	// First the first run's review cycle (0 for a cancel's, which runs again
	// in its own). A round and its rerun are one round: of fixLocalRounds, of
	// the cap, of the carry's count and of the words ("round 2 of 2"); a
	// rerun that ends unavailable ends the loop needing you.
	Again string `json:"again,omitempty"`
	Rerun bool   `json:"rerun,omitempty"`
	First int64  `json:"first,omitempty"`
}

// holds reports whether l holds its cycle's push: a held turn's end goes to
// the local review (settleHeld), not to the settle.
func (l *cycleLocal) holds() bool { return l != nil && l.Hold && !l.Pushing }

// last is the cycle's last local round, nil for none.
func (l *cycleLocal) last() *localPass {
	if l == nil || len(l.Rounds) == 0 {
		return nil
	}
	return &l.Rounds[len(l.Rounds)-1]
}

// open is the cycle's local round that has not ended, nil for none.
func (l *cycleLocal) open() *localPass {
	if p := l.last(); p != nil && !p.Ended {
		return p
	}
	return nil
}

// again is the cycle's last local round when it waits to run again
// (rerunLocal): it ended, why is in Again, and its rerun has not begun;
// nil for none.
func (l *cycleLocal) again() *localPass {
	if p := l.last(); p != nil && p.Ended && p.Again != "" && !p.Rerun {
		return p
	}
	return nil
}

// LastRound is the cycle's last local round as the forced re-review's
// request names it (fixwork.LocalRound: its cycle, the head it reviewed and
// its judge prompt's hash), whatever its exit and head (the reviewer's Q1
// on T5a): magnum decides. nil when the cycle ran none (the skip rule, the
// key off).
func (l *cycleLocal) lastRound() *fixwork.LocalRound {
	p := l.last()
	if p == nil {
		return nil
	}
	return &fixwork.LocalRound{Cycle: p.Cycle, SHA: p.Head, PromptHash: p.PromptHash}
}

// localReviewOn reports whether a fix cycle runs its local review: [factory]
// fix_local_review, and a daemon with its local reviewer and git.
func (e *Engine) localReviewOn() bool {
	return e.cfg.Factory.FixLocalReview && e.d.Review != nil && e.d.Git != nil
}

// holdInput is in, the fix prompt's input of a cycle's first turn that
// fixes base, with its push held when the cycle runs its local review
// (localReviewOn), and the local review the turn starts with (nil when the
// cycle runs none). Only a cycle that fixes magnum's review runs one: a CI
// fix's (CIOnly: its push answers a red check, which a local round does not
// review, as the engine's CI fix ran none) and a merge of the parent alone
// (MergeOnly) push as before.
func (e *Engine) holdInput(in agents.FixPromptInput, base string) (agents.FixPromptInput, *cycleLocal) {
	if !e.localReviewOn() || in.CIOnly || in.MergeOnly {
		return in, nil
	}
	in.HoldPush = true
	return in, &cycleLocal{Hold: true, Base: base, Kept: in.KeptMerge, KeptTip: in.KeptTip}
}

// workDir is PR work w's folder, where its local rounds keep their files.
func (e *Engine) workDir(w registry.PRWork) string { return e.d.Layout.FactoryPRWork(w.Repo, w.Number) }

// LocalJudgePromptHash is the hash of the judge prompt a local round of
// watch w's repository runs with (B1 of T5a's brief): config.Prompt.Hash of
// the review candidate's (cfg.WithCandidate(candidate)) prompt of the first
// judge among the watch's roles, with the judge prompts' shared blocks, as
// magnum's daemon hashes its own judge's (the local check's L2): a factory
// and a magnum on the same build agree.
func LocalJudgePromptHash(cfg *config.Config, candidate string, w *config.Watch) (string, error) {
	cand, err := cfg.WithCandidate(candidate)
	if err != nil {
		return "", err
	}
	for _, r := range cand.RolesFor(w) {
		if r.Judge {
			p, err := cand.ResolvePrompt(r.Prompt)
			if err != nil {
				return "", err
			}
			return p.Hash(), nil
		}
	}
	return "", errors.New("the watch has no judge")
}

// ReviewSkillHash is the hash of the judge skill the review candidate in
// dir gives a local round, as the round's review cycle records it.
func ReviewSkillHash(dir string) string { return skillHash(dir) }

// settleHeld settles the fixer's held turn t on PR work w (its push held:
// cycleLocal.holds): its report must be there, as any turn's; the end of a
// turn that merged the PR's new head for a carry is read from git
// (carryAnswered); a PR whose head moved during the turn goes to the carry
// (fix_carry.go: the fixer's own push fails the loop, someone else's is
// merged into the held commits); then the cycle's local review decides
// what comes next (cycleLocal.Next) at the checkout's HEAD: the push when
// the fixer committed nothing or the skip rule skips the round, the cap's
// stop on the last round when it committed nothing since, else a round.
func (e *Engine) settleHeld(ctx context.Context, w registry.PRWork, t fixerTurn) {
	rep, err := e.readFixReport(t)
	if err != nil {
		e.failTurn(ctx, w, t, "fix run failed: "+err.Error()+e.typedWords(ctx, t))
		return
	}
	if c := t.Local.Carry; c != nil && c.Asked { // fix_carry.go: the fixer merged the PR's new head, or could not
		e.carryAnswered(ctx, w, t, rep)
		return
	}
	head, err := e.d.Git.RevParse(ctx, t.CheckoutPath, "HEAD")
	if err != nil {
		e.failTurn(ctx, w, t, "fix settle failed: the checkout's HEAD: "+err.Error())
		return
	}
	lc := *t.Local
	lc.Head = head
	key := workKey(w)
	if e.keptRefused(ctx, t.CheckoutPath, lc, rep, head) { // fix_late.go
		e.stopLocal(ctx, w, t, fmt.Sprintf("fix: the fixer says that a conflict needs your decision, and its checkout still holds the merge %s that "+
			"an earlier turn made: nothing is pushed", textx.ShortSHA(lc.Kept)))
		return
	}
	if c := e.cycleConflict(w); c.SHA != "" && head != lc.Base && lc.Merge == "" && lc.Full == "" { // U1: the fixer merged the base
		if lc.Kept != "" && !strings.EqualFold(lc.KeptTip, c.SHA) { // fix_late.go: of an older tip
			lc.Under = lc.Kept
		}
		lc.Merge, lc.RemergeFiles, lc.Full = e.heldMerge(ctx, t.CheckoutPath, lc.Base, lc.Under, head, c)
		if lc.Full != "" && lc.Under != "" && e.holdsCommit(ctx, t.CheckoutPath, c.SHA, head) { // fix_late.go: a merge on the kept one that no round could read
			e.stopLocal(ctx, w, t, fmt.Sprintf("fix: the fix's local review cannot read how the fixer merged %s at %s on the kept merge %s (%s): "+
				"nothing is pushed", c.Base, textx.ShortSHA(c.SHA), textx.ShortSHA(lc.Under), lc.Full))
			return
		}
		if lc.Full != "" {
			lc.Under = ""
			e.event(ctx, w.TaskID, "fix.local_full", registry.PhaseInfo, fmt.Sprintf("%s: the fix's local review reviews the fixer's change "+
				"from %s, the base's side of its merge of %s at %s included, and nothing is skipped: %s", key, textx.ShortSHA(lc.Base), c.Base,
				textx.ShortSHA(c.SHA), lc.Full))
		}
	}
	if t.Pushed != "" { // fix_carry.go: GitHub shows another head at the turn's end
		e.carryMove(ctx, w, t, lc, t.Pushed, carryHeld)
		return
	}
	e.heldStep(ctx, w, t, lc, head)
}

// heldStep decides the next step of PR work w's cycle after its held turn
// t, the checkout at head (lc.Head), and takes it (settleHeld's doc).
func (e *Engine) heldStep(ctx context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal, head string) {
	key := workKey(w)
	switch last := lc.last(); {
	case head == lc.Base:
		lc.Next, lc.Skipped = localNextPush, "the fixer committed nothing, so its local review had nothing to review"
	case last != nil && head == last.Head: // the fixer committed nothing on the last round's findings: that round is the cap
		e.stopAtLocalCap(ctx, w, t, lc, *last, "the fixer committed nothing on its findings")
		return
	case last == nil:
		if why := e.localSkip(ctx, w, t, lc, head); why != "" {
			lc.Next, lc.Skipped = localNextPush, why
			e.event(ctx, w.TaskID, "fix.local_skipped", registry.PhaseInfo, fmt.Sprintf("%s: the fix's local review is skipped: %s", key, why))
			break
		}
		lc.Next = localNextRound
	default:
		lc.Next = localNextRound
	}
	t = e.settleLocal(ctx, w, t, lc)
	e.tendLocal(ctx, w, t)
}

// settleLocal records turn t of PR work w at its local review lc (state
// local_review), and returns it.
func (e *Engine) settleLocal(_ context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal) fixerTurn {
	t.State, t.Local = turnLocal, &lc
	e.saveTurn(w, t)
	return t
}

// localSkip is why the skip rule skips the local round of PR work w's
// fix from lc's start to head (the file's doc), "" when it does not: a fix
// that answers only P3 findings (magnum's review, the description, the
// other reviewers' items handed beside the turn's report) and changes at
// most fixLocalSkipLines code lines. A change git cannot measure whole runs
// the round. After the fixer's merge of the base (lc.Merge, U1) the lines
// are those after the merge and the changed lines of its remerge diff, the
// fixer's own; a cycle whose merge could not be read so (lc.Full) never
// skips.
func (e *Engine) localSkip(ctx context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal, head string) string {
	run, why := e.fixRunOf(ctx, w)
	if why != "" || lc.Full != "" || lc.Kept != "" { // fix_late.go: a kept merge is always reviewed
		return ""
	}
	base := lc.from()
	sum := run.pr.Review
	switch {
	case !run.pr.HasReview, sum.Counts[0]+sum.Counts[1]+sum.Counts[2] > 0, sum.OpenProblems() > 0, sum.Verdict == store.VerdictBlocking,
		e.reviewDescribes(w.Repo, w.Number, sum.SHA):
		return ""
	}
	if x, ok := fixwork.ReadExternalFile(filepath.Dir(t.Report)); ok {
		if threads, conversation := x.Unanswered(); threads+conversation+len(x.AllDecisions()) > 0 {
			return "" // another reviewer's item, or your decision, is no P3 finding
		}
	}
	size, err := e.fixCodeLines(ctx, t.CheckoutPath, base, head)
	if err != nil || !size.Readable() {
		return ""
	}
	lines := size.Lines
	if lc.Merge != "" { // U1: the conflicts the fixer resolved are its change too
		diff, err := e.fixRemergeDiff(ctx, t.CheckoutPath, lc)
		if err != nil {
			return ""
		}
		lines += remergeLines(diff)
	}
	if lines > fixLocalSkipLines {
		return ""
	}
	return fmt.Sprintf("a fix of %s alone that changes %s (at most %d)", textx.Count(sum.Counts[3], "P3 finding", "P3 findings"),
		textx.Count(lines, "code line", "code lines"), fixLocalSkipLines)
}

// cycleConflict is the conflict PR work w's cycle's prompt named (the
// cycle's merge of the parent, fix_parent.go), zero for none.
func (e *Engine) cycleConflict(w registry.PRWork) fixwork.Conflict {
	if rec, ok := e.cycleParent(w); ok {
		return rec.conflict()
	}
	return fixwork.Conflict{}
}

// heldMerge reads, in a repository of the factory's own on the checkout at
// dir's objects (Isolated), the fixer's merge in its held turn of the
// cycle whose prompt named conflict c (U1 of T4c.1's brief check, read from
// git as the task's base merge is, never from the fixer's words): when the
// first-parent chain from base to head starts with one merge whose parents
// are base and c's tip, that merge and the files of its remerge diff; else
// why the cycle's rounds review from base instead (full): commits before
// the merge, another merge, other parents, a remerge diff git cannot
// produce, no git that reads it. under, when set, is the kept merge of an
// older tip the turn started from: the chain starts with it, and the merge
// read is the one on top of it.
func (e *Engine) heldMerge(ctx context.Context, dir, base, under, head string, c fixwork.Conflict) (merge string, files []string, full string) {
	git := e.mergeGit()
	if git == nil {
		return "", nil, "no git reads the fixer's merge"
	}
	err := git.Isolated(ctx, dir, func(iso string) error {
		chain, err := git.FirstParentIdentities(ctx, iso, base, head)
		if err != nil {
			full = "git cannot list the fixer's commits since " + textx.ShortSHA(base)
			return err
		}
		if len(chain) == 0 {
			full = "git lists no commit of the fixer's since " + textx.ShortSHA(base)
			return nil
		}
		if under != "" { // the kept merge of an older tip comes first, and the fixer's own is on it
			if len(chain) < 2 || chain[len(chain)-1].SHA != under {
				full = "the fixer's commits since " + textx.ShortSHA(base) + " are not a merge on the kept merge " + textx.ShortSHA(under)
				return nil
			}
			chain, base = chain[:len(chain)-1], under
		}
		first := chain[len(chain)-1] // newest first: the oldest commit after base
		switch {
		case len(first.Parents) != 2:
			full = fmt.Sprintf("the fixer's first commit %s since %s is no merge", textx.ShortSHA(first.SHA), textx.ShortSHA(base))
			return nil
		case first.Parents[0] != base || !strings.EqualFold(first.Parents[1], c.SHA):
			full = fmt.Sprintf("the fixer's merge %s is no merge of %s and the tip %s of %s", textx.ShortSHA(first.SHA), textx.ShortSHA(base),
				textx.ShortSHA(c.SHA), c.Base)
			return nil
		}
		if files, err = git.RemergeFiles(ctx, iso, first.SHA); err != nil {
			full = "git cannot produce the remerge diff of " + textx.ShortSHA(first.SHA)
			return err
		}
		if len(files) > 0 {
			if _, err := git.RemergeDiff(ctx, iso, first.SHA, files...); err != nil {
				full = "git cannot produce the remerge diff of " + textx.ShortSHA(first.SHA)
				return err
			}
		}
		merge = first.SHA
		return nil
	})
	switch {
	case err != nil && full == "":
		full = "git cannot read the fixer's merge"
	case full == "" && merge == "":
		full = "git cannot read the fixer's merge"
	}
	if full != "" {
		return "", nil, full
	}
	return merge, files, ""
}

// fixRemergeDiff is the remerge diff of the fixer's merge lc.Merge on its
// files, made in a repository of the factory's own (Isolated), so none of
// the checkout's attributes or merge drivers, which the fixer's pane can
// write, apply, after that of the kept merge under it (lc.Under); "" for a
// clean merge with no remerge change.
func (e *Engine) fixRemergeDiff(ctx context.Context, dir string, lc cycleLocal) (string, error) {
	git := e.mergeGit()
	if lc.Merge == "" || len(lc.RemergeFiles) == 0 && lc.Under == "" {
		return "", nil
	}
	if git == nil {
		return "", errors.New("no git reads the fixer's merge")
	}
	var diff string
	err := git.Isolated(ctx, dir, func(iso string) error {
		if lc.Under != "" {
			var err error
			if diff, err = remergeOf(ctx, git, iso, lc.Under); err != nil {
				return err
			}
		}
		if len(lc.RemergeFiles) == 0 {
			return nil
		}
		own, err := git.RemergeDiff(ctx, iso, lc.Merge, lc.RemergeFiles...)
		diff += own
		return err
	})
	return diff, err
}

// remergeLines counts the changed lines of a remerge diff (its + and -
// lines, its file headers aside).
func remergeLines(diff string) int {
	n := 0
	for line := range strings.Lines(diff) {
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		case strings.HasPrefix(line, "+"), strings.HasPrefix(line, "-"):
			n++
		}
	}
	return n
}

// diffGit is the git the skip rule measures a fix with: the merge of the
// parent's (Deps.MergeGit, the daemon's gitx client) when it is wired,
// else Deps.Git.
func (e *Engine) diffGit() interface {
	DiffLines(ctx context.Context, dir, base, head string, skip ...string) ([]gitx.FileLines, error)
} {
	if g := e.mergeGit(); g != nil {
		return g
	}
	return e.d.Git
}

// fixCodeLines measures the fix's commits from base to head in the checkout
// at dir as the delta check measures a delta (engine.MeasureDelta): git's
// diff of them file by file, each file's removed and added lines one run,
// an added file's lines counted as any other's; a file git shows no line
// of (binary, a mode alone) is unread, so the measure is not readable.
func (e *Engine) fixCodeLines(ctx context.Context, dir, base, head string) (engine.DeltaSize, error) {
	files, err := e.diffGit().DiffLines(ctx, dir, base, head)
	if err != nil {
		return engine.DeltaSize{}, err
	}
	return codeLines(files), nil
}

// codeLines measures files, a diff file by file (gitx.DiffLines), as the
// delta check measures a delta (engine.MeasureDelta): each file's removed
// and added lines one run, an added file's lines counted as any other's; a
// file git shows no line of (binary, a mode alone) is unread, so the
// measure is not readable unless it is a modified binary file.
func codeLines(files []gitx.FileLines) engine.DeltaSize {
	deltas := make([]github.FileDelta, 0, len(files))
	for _, f := range files {
		d := github.FileDelta{Path: f.Path, Status: "modified"}
		if f.Status == 'D' {
			d.Status = "removed"
		}
		if len(f.Removed)+len(f.Added) == 0 {
			d.Truncated = true
			deltas = append(deltas, d)
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "@@ -1,%d +1,%d @@", len(f.Removed), len(f.Added))
		for _, l := range f.Removed {
			b.WriteString("\n-" + l)
		}
		for _, l := range f.Added {
			b.WriteString("\n+" + l)
		}
		d.Patch = b.String()
		deltas = append(deltas, d)
	}
	return engine.MeasureDelta(deltas)
}

// tendLocal tends PR work w's turn t whose held fix ended (state
// local_review): the step its local review names next. A carry in
// progress comes first: while its job runs off the loop, the tick writes
// nothing of the work's (fix_carry.go).
func (e *Engine) tendLocal(ctx context.Context, w registry.PRWork, t fixerTurn) {
	if c := t.Local.Carry; c != nil && !c.Asked { // fix_carry.go: a carry recorded before its job, after a restart too
		e.tendCarry(ctx, w, t)
		return
	}
	run, why := e.fixRunOf(ctx, w)
	if why != "" {
		e.failTurn(ctx, w, t, "the fix's local review cannot go on: "+why)
		return
	}
	switch t.Local.Next {
	case localNextRound:
		e.tendLocalRound(ctx, w, t, run)
	case localNextFix, localNextCarry:
		e.nextTurn(ctx, w, t, run, false)
	case localNextPush:
		if e.carryBeforePush(ctx, w, t, run) { // fix_carry.go: the PR moved while the cycle held the push
			return
		}
		e.nextTurn(ctx, w, t, run, true)
	default:
		e.failTurn(ctx, w, t, "the fix's local review names no next step ("+t.Local.Next+")")
	}
}

// fixRoundOf is the local round of PR work id off the loop, nil for none.
func (e *Engine) fixRoundOf(id int64) *localRound {
	e.reviewMu.Lock()
	defer e.reviewMu.Unlock()
	return e.fixReviews[id]
}

// forgetFixRound drops r, the local round of PR work id.
func (e *Engine) forgetFixRound(id int64, r *localRound) {
	e.reviewMu.Lock()
	defer e.reviewMu.Unlock()
	if e.fixReviews[id] == r {
		delete(e.fixReviews, id)
	}
}

// tendLocalRound tends the round PR work w's cycle runs next, in phase
// local_review: its round while it runs, its result once there (decideLocal),
// else its start, again in its open cycle after a restart (startFixRound).
func (e *Engine) tendLocalRound(ctx context.Context, w registry.PRWork, t fixerTurn, run *fixRun) {
	if w.Phase != registry.PRWorkLocalReview {
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkLocalReview, nil); err != nil {
			e.log.Warn("fix lane: move a loop to its local review", "work", w.ID, "err", err)
			return
		}
		w.Phase = registry.PRWorkLocalReview
	}
	p := t.Local.open()
	if r := e.fixRoundOf(w.ID); r != nil {
		if p != nil && r.cycle == p.Cycle && !r.ended() {
			e.fixNote(ctx, w, "local round runs", fmt.Sprintf("round %d of the fix's local review runs on %s", len(t.Local.Rounds), textx.ShortSHA(p.Head)))
			return
		}
		e.forgetFixRound(w.ID, r)
		if p != nil && r.cycle == p.Cycle && r.err != nil {
			e.fixNote(ctx, w, "local round lost", r.err.Error()+": the round runs again")
			return
		}
		if p != nil && r.cycle == p.Cycle && r.off != "" { // codex_off.go: cancelled for a kind off the PR's work, its one rerun
			e.offRerun(ctx, w, t, run, r.round, r.off)
			return
		}
	}
	if p != nil {
		res, ok, err := readRoundResult(e.workDir(w), p.N)
		switch {
		case err != nil:
			e.fixNote(ctx, w, "local result", "the local round's result cannot be read ("+err.Error()+"): the next tick reads it again")
			return
		case ok:
			e.decideLocal(ctx, w, t, *p, res)
			return
		}
	}
	e.startFixRound(ctx, w, t, run)
}

// fixRoles are the roles of round `round` of a fix cycle's local review of
// watch w's repository: the watch's review roles, without
// [factory.local_review] later_without after the cycle's first, and none
// of a kind off the PR's work (off: its Codex flag, the factory's mark, a
// marked task's), the judge's place taken by the watch's judge_fallback of
// another kind: the task's round's filter (localRoles, codex_off.go). gone
// names a judge of an off kind no judge can replace: the round cannot run.
func (e *Engine) fixRoles(w *config.Watch, round int, off []string) (roles []string, gone string) {
	return e.localRoles(w, round, off, false)
}

// fixRoundWait is what a fix cycle's local round of roles waits for before
// it starts, "" for nothing: the drain or the pause, a hold of the
// machine, magnum's real rounds (Magnum.Busy), Codex at its soft cap for a
// round that runs Codex, and magnum's review session that does not answer:
// the task's local round's waits (reviewWait) but the copy's own, which a
// fix checkout has not.
func (e *Engine) fixRoundWait(ctx context.Context, roles []string) string {
	if e.startsHeld() {
		return "the factory starts no new work now (a drain or your pause)"
	}
	if who, what, ok := e.mayLaunch(); !ok {
		return who + ": " + what
	}
	if e.d.Magnum != nil {
		busy, why, err := e.d.Magnum.Busy(ctx)
		switch {
		case err != nil:
			return textx.Clip(textx.FirstLine(scrub.Text(err.Error())), 300)
		case busy:
			return why + "; the fix's local round yields to it"
		}
	}
	if e.runsCodex(roles) {
		if what := e.codexSoft(ctx); what != "" {
			return what
		}
	}
	return e.reviewHerdrDown(ctx)
}

// startFixRound starts the next local round of PR work w's cycle (turn t),
// once it may (fixRoundWait, then a heavy slot at the lowest priority:
// fixHeavySlot), in its open review cycle or a new one of the work
// (BeginWorkCycle, recorded in the turn before the round launches: a
// restart runs it again in the same cycle), on the fixer's commits from
// the cycle's base to its HEAD in the fix checkout. A round the drain holds
// back names the loop in the work record as one that waits on the drain
// (DrainWait, restart.go) until the round starts or the loop ends.
func (e *Engine) startFixRound(ctx context.Context, w registry.PRWork, t fixerTurn, run *fixRun) {
	watch := e.cfg.WatchFor(w.Repo)
	if watch == nil {
		e.stopLocal(ctx, w, t, "fix: the fix's local review cannot run: no [[watch]] covers "+w.Repo+"; the fixer's commits are not pushed")
		return
	}
	lc := *t.Local
	p, again := lc.open(), lc.again()
	round := len(lc.Rounds)
	if p == nil && again == nil { // a round's run again is that round (rerunLocal)
		round++
	}
	off := e.prOffOf(ctx, PRRef{Repo: w.Repo, Number: w.Number}) // codex_off.go: the kinds that never work on the PR again
	roles, gone := e.fixRoles(watch, round, off.kinds())
	if gone == "" && !off.held(config.KindCodex) { // localgate.go: the work's Codex sessions, read before a round with a Codex role
		var ok bool
		if roles, gone, ok = e.fixRolesClear(ctx, w, watch, round, off.kinds(), roles); !ok {
			return
		}
	}
	if gone != "" {
		judge, _ := e.cfg.RoleByNameOrAlias(nil, gone)
		e.stopLocal(ctx, w, t, "fix: the fix's local review cannot run: its judge "+e.refusal(off, judge)+", and no judge of another kind "+
			"takes its place ([pipeline] judge_fallback, or the watch's): the fixer's commits are not pushed")
		return
	}
	// codex_cap.go: at the Codex hard cap the round runs without Codex, before its waits
	roles, withoutCodex := e.cappedRoles(ctx, watch, round, off.kinds(), false, roles)
	all := roles
	// no commit after the merge: the judge alone reads its resolution, as a base merge's narrow round
	if judge := e.judgeOf(roles, secondOpinion{}, false).name; judge != "" && lc.Merge != "" && lc.Merge == lc.Head && (len(lc.RemergeFiles) > 0 || lc.Under != "") {
		roles = []string{judge}
	}
	if e.runsCodex(roles) && off.held(config.KindCodex) { // the flag fails closed: a read that failed holds Codex's round
		e.fixNote(ctx, w, "local wait: codex flag unread", "the fix's local round waits: "+heldWords(off))
		return
	}
	// codex_off.go: a PR the work is tied to through its tasks (a published
	// stacked task's linked tasks') off a role's kind holds the round until
	// the tick marks the task, which takes that kind off the PR's own work.
	ref := PRRef{Repo: w.Repo, Number: w.Number}
	linked, marked, linkErr := e.linkedRefs(ctx, ref)
	if why := e.linkedRoundOff(ctx, ref, linked, marked, linkErr, roles); why != "" {
		e.fixNote(ctx, w, "local wait: "+why, "the fix's local round waits: "+why)
		return
	}
	what := e.fixRoundWait(ctx, roles)
	drain := ""
	if what != "" && e.drainsHeld() { // restart.go: a loop that waits on the drain holds none (DrainWait)
		drain = fmt.Sprintf("round %d of its local review", round)
	}
	e.noteDrainWait(w, registry.PRWorkLocalReview, drain)
	if what != "" {
		e.fixNote(ctx, w, "local wait: "+what, "the fix's local round waits: "+what)
		return
	}
	release, wait := e.fixHeavySlot(w, workKey(w))
	if wait != "" {
		e.fixNote(ctx, w, "local wait: "+wait, "the fix's local round waits: "+wait)
		return
	}
	if p == nil {
		c, err := e.workCycle(ctx, w, lc.Head)
		if err != nil {
			release()
			e.fixNote(ctx, w, "local cycle", "the fix's local round cannot begin its cycle ("+err.Error()+"): the next tick tries again")
			return
		}
		judged := *watch // the round's own judge: the fallback's on a flagged PR, as magnum's judge of it is
		judged.Roles = roles
		hash, err := LocalJudgePromptHash(e.cfg, e.d.ReviewCandidate, &judged)
		if err != nil {
			e.log.Warn("fix lane: hash a local round's judge prompt; its request names none", "work", w.ID, "err", err)
		}
		pass := localPass{Cycle: c.ID, N: c.N, Head: lc.Head, Base: lc.from(), PromptHash: hash}
		lc.Rounds = slices.Clone(lc.Rounds)
		if again != nil { // its run again, in a review cycle of its own, takes the round's place: one round
			pass.Again, pass.Rerun, pass.First = again.Again, true, again.Cycle
			lc.Rounds[len(lc.Rounds)-1] = pass
		} else {
			lc.Rounds = append(lc.Rounds, pass)
		}
		t.Local = &lc
		if err := e.writeTurn(w, t); err != nil {
			release()
			e.fixNote(ctx, w, "turn record", "its turn's record cannot be written ("+err.Error()+"): the local round waits")
			return
		}
		p = lc.last()
	}
	fc := e.turnCheckout(w, t)
	c := evalrun.LocalCase{Checkout: t.CheckoutPath, BaseSHA: lc.from(), HeadSHA: p.Head, Branch: run.pr.HeadRef,
		Title: fmt.Sprintf("%s#%d", w.Repo, w.Number), Body: fixLocalBody(run.pr, lc), Watch: *watch, Roles: roles, Round: p.N,
		Work: w.ID, Repo: w.Repo, PR: w.Number, Base: run.pr.BaseRef, Env: fc.Env, ScratchRoot: filepath.Join(e.workDir(w), "local-review"),
		Sessions: e.workSessionsOf(0, w.ID)}
	if !e.fixRoundDiffs(ctx, w, t, lc, &c, all) {
		release()
		return
	}
	if withoutCodex != "" {
		e.event(ctx, w.TaskID, eventFixLocalWithoutCodex, registry.PhaseInfo, workKey(w)+": "+withoutCodex)
	}
	e.launchFixRound(ctx, w, *p, round, c, release)
}

// fixRoundDiffs gives c, a local round of PR work w's cycle lc, what its
// merges of the base resolved (U1): the remerge diff beside the commits after
// the fixer's merge, or for a head that is that merge the diff alone, at the
// cycle's base, for its judge. A diff that cannot be made is more review,
// never less: from the cycle's base, the base's side included, by the roles
// all. A kept merge (fix_late.go) under a change reviewed from that base
// brings its own; one whose diff cannot be made ends the loop, false.
func (e *Engine) fixRoundDiffs(ctx context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal, c *evalrun.LocalCase, all []string) bool {
	switch {
	case lc.Merge != "":
		diff, err := e.fixRemergeDiff(ctx, t.CheckoutPath, lc)
		if err != nil && lc.Kept == "" {
			c.BaseSHA, c.Roles = lc.Base, all
			e.event(ctx, w.TaskID, "fix.local_full", registry.PhaseInfo, fmt.Sprintf("%s: the fix's local round reviews from %s: the remerge diff "+
				"of the fixer's merge %s cannot be made (%s)", workKey(w), textx.ShortSHA(lc.Base), textx.ShortSHA(lc.Merge), textx.Clip(err.Error(), 200)))
			return true
		}
		if err != nil {
			return e.keptUnread(ctx, w, t, lc, err)
		}
		c.RemergeDiff = diff
		if lc.Merge == lc.Head {
			c.BaseSHA, c.Remerge = lc.Base, diff != "" && len(c.Roles) == 1
		}
	case len(lc.wholeMerges()) > 0:
		diff, err := e.keptRemerge(ctx, t.CheckoutPath, lc)
		if err != nil && lc.Kept == "" { // the whole change alone, as before
			return true
		}
		if err != nil {
			return e.keptUnread(ctx, w, t, lc, err)
		}
		c.RemergeDiff = diff
	}
	return true
}

// keptUnread ends the loop of PR work w, whose cycle's kept merge the review
// cannot read for err: nothing of it is pushed unread. It returns false.
func (e *Engine) keptUnread(ctx context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal, err error) bool {
	e.stopLocal(ctx, w, t, fmt.Sprintf("fix: the fix's local review cannot read how the merge %s resolved its conflicts (%s): the fixer's commits "+
		"are not pushed", textx.ShortSHA(lc.Kept), textx.Clip(textx.FirstLine(err.Error()), 200)))
	return false
}

// fixLocalBody is the description a fix cycle's local round reads: the
// factory's own words, never the PR's, naming the review the fixer fixed
// and the commits the round reviews.
func fixLocalBody(pr FixPR, lc cycleLocal) string {
	merge := ""
	if lc.Merge != "" {
		merge = fmt.Sprintf(" The fixer first merged the PR's base in %s; the remerge diff shows how it resolved the merge's conflicts.",
			textx.ShortSHA(lc.Merge))
	}
	if lc.Carried != "" { // fix_carry.go
		merge += fmt.Sprintf(" Someone else's push moved the PR's head to %s while the fixer's commits were held; %s merges it into them, so "+
			"the change from %s to %s is the fixer's alone, with its resolution of the merge's conflicts when it had any.", textx.ShortSHA(lc.Base),
			textx.ShortSHA(lc.Carried), textx.ShortSHA(lc.Base), textx.ShortSHA(lc.Head))
	}
	what := "fixed the findings of magnum's review " + cmp.Or(pr.Review.URL, "of the PR")
	if !pr.HasReview { // fix_manual.go: a loop on a head magnum has not reviewed, in a manual repository
		what = "answered the other reviewers' items"
	}
	commits := fmt.Sprintf("the commits from %s to %s are the fixer's, and this round reviews them before they are pushed.", textx.ShortSHA(lc.from()),
		textx.ShortSHA(lc.Head))
	if lc.Merge != "" && lc.Merge == lc.Head {
		commits = "it made no commit after its merge of the base, and this round reviews that merge before it is pushed."
	}
	return fmt.Sprintf("The factory's fixer %s on the PR's head %s: %s%s This text is the factory's, not the PR's description.",
		what, textx.ShortSHA(lc.Base), commits, merge)
}

// workCycle is the review cycle a fix cycle's next local round of PR work w
// at head runs in: the work's last one, when it is open on head and the
// turn's record lost it (a restart between its begin and the record), else
// a new one (BeginWorkCycle, with the candidate's judge skill's hash).
func (e *Engine) workCycle(ctx context.Context, w registry.PRWork, head string) (registry.Cycle, error) {
	cs, err := e.reg.WorkCycles(ctx, w.ID)
	if err != nil {
		return registry.Cycle{}, err
	}
	if n := len(cs); n > 0 && cs[n-1].Ended.IsZero() && cs[n-1].HeadBefore == head {
		return cs[n-1], nil
	}
	return e.reg.BeginWorkCycle(ctx, w.ID, head, skillHash(e.d.ReviewCandidate))
}

// launchFixRound runs local round p of PR work w's cycle (case c, the
// cycle's round `round`) off the loop, holding the heavy slot (release
// frees it), within the round's cap: its result goes to the PR work's
// folder as local-review-<n>.json however it ended (over its cap as a
// timeout, one that could not run as an error, a panic too). A drain, or a
// stop of the loop (stopFixRound), writes nothing: the round runs again in
// its cycle, or not at all; but a result that stands however the round
// ended (resultStands: a refusal, or one that cannot be read) is written
// all the same, for the loop or the tick to decide.
func (e *Engine) launchFixRound(ctx context.Context, w registry.PRWork, p localPass, round int, c evalrun.LocalCase, release func()) {
	rctx, cancel := context.WithTimeout(e.bgCtx, e.roundCap)
	r := &localRound{cycle: p.Cycle, n: p.N, round: round, done: make(chan struct{}), cancel: cancel, repo: w.Repo, pr: w.Number,
		roles: slices.Clone(c.Roles)}
	e.reviewMu.Lock()
	e.fixReviews[w.ID] = r
	e.reviewMu.Unlock()
	key := workKey(w)
	delete(e.fixNotes, w.ID)
	e.event(ctx, w.TaskID, "fix.local_round", registry.PhaseBegin, fmt.Sprintf("%s: round %d of %d of the fix's local review (cycle %d of the PR "+
		"work, fix cycle %d) at %s: %s", key, round, fixLocalRounds, p.N, w.Cycle, short(p.Head), strings.Join(c.Roles, ", ")))
	path := filepath.Join(e.workDir(w), reviewRoundFile(p.N))
	ref := PRRef{Repo: w.Repo, Number: w.Number}
	linked, marked, linkErr := e.linkedRefs(ctx, ref) // codex_off.go: read on the loop; their flags are read again right before the panes start
	e.bg.Go(func() {
		defer close(r.done)
		defer cancel()
		defer release()
		bg := context.Background()
		// codex_off.go: the last check before its panes start, whatever started it: a kind off the PR's work since
		// the round's start, or off a PR the work is tied to through its tasks, or a flag that cannot be read for its
		// Codex roles, and it writes nothing and runs again
		why := e.roundOff(rctx, w.Repo, w.Number, c.Roles)
		if why == "" {
			why = e.linkedRoundOff(rctx, ref, linked, marked, linkErr, c.Roles)
		}
		if why != "" {
			r.drained = true
			e.event(bg, w.TaskID, "fix.local_round", registry.PhaseFail, fmt.Sprintf("%s: round %d of the fix's local review does not start: %s; "+
				"it runs again once it may", key, round, why))
			return
		}
		res, err := e.runFixRound(rctx, w, c)
		switch {
		case (e.bgCtx.Err() != nil || r.stopped.Load()) && !resultStands(res):
			r.drained = true
			e.event(bg, w.TaskID, "fix.local_round", registry.PhaseFail, fmt.Sprintf("%s: round %d of the fix's local review stopped before its end", key, round))
			return
		case resultStands(res): // review.go: a refusal, or one that cannot be read, is never dropped
		case rctx.Err() != nil && (err != nil || res.Outcome == "" || res.Outcome == pipeline.OutcomeStopped):
			res = evalrun.LocalResult{Outcome: pipeline.OutcomeTimeout, Error: "over its cap of " + e.roundCap.String()}
		case err != nil:
			res = evalrun.LocalResult{Outcome: pipeline.OutcomeError, Error: err.Error()}
		}
		res.Round = c.Round
		if werr := writeJSON(path, res); werr != nil {
			r.err = fmt.Errorf("record round %d of the fix's local review: %w", round, werr)
			e.event(bg, w.TaskID, "fix.local_round", registry.PhaseFail, key+": "+r.err.Error())
			return
		}
		text := fmt.Sprintf("%s: round %d of the fix's local review ended %s", key, round, res.Outcome)
		if res.Error != "" {
			text += ": " + roundError(res.Error)
		}
		e.event(bg, w.TaskID, "fix.local_round", registry.PhaseOK, text)
	})
}

// runFixRound runs case c on the local reviewer, a panic its error.
func (e *Engine) runFixRound(ctx context.Context, w registry.PRWork, c evalrun.LocalCase) (res evalrun.LocalResult, err error) {
	defer func() {
		if p := recover(); p != nil {
			e.log.Error("panic in a fix cycle's local round; the daemon goes on", "work", w.ID, "panic", fmt.Sprint(p))
			res, err = evalrun.LocalResult{}, fmt.Errorf("the round panicked: %v", p)
		}
	}()
	res, err = e.d.Review.Round(ctx, c)
	e.tidyLocalReport(context.WithoutCancel(ctx), w.TaskID, res.ReportDir) // scratch.go: the round ended, its agents released
	return res, err
}

// stopFixRound ends the local round of PR work w that runs off the loop, if
// one does (its loop ended or was stopped: nothing of it is read), and
// closes its open review cycle as the operator's end; a round that ended
// refused, undecided, gets its mark first (codex_off.go: markEnded), and
// one the registry does not take leaves the cycle open for the tick to
// mark (markRefusedRounds). A round still in flight leaves its cycle open
// too: its result is not in yet, and a refusal stands however the round
// ended (resultStands), so the tick ends the cycle once the round ended,
// its mark first (markRefusedRounds: stoppedFix).
func (e *Engine) stopFixRound(ctx context.Context, w registry.PRWork) {
	e.reviewMu.Lock()
	r := e.fixReviews[w.ID]
	delete(e.fixReviews, w.ID)
	e.reviewMu.Unlock()
	inFlight := r != nil && !r.ended()
	if inFlight {
		r.stopped.Store(true)
		r.cancel()
	}
	t, ok, err := e.readTurn(w)
	if err != nil || !ok || t.Local == nil {
		return
	}
	if p := t.Local.open(); p != nil {
		if inFlight && r.cycle == p.Cycle {
			e.reviewMu.Lock()
			e.stoppedFix[p.Cycle] = r
			e.reviewMu.Unlock()
			return
		}
		if !e.markEnded(ctx, w, registry.Cycle{ID: p.Cycle, WorkID: w.ID, N: p.N, HeadBefore: p.Head}) {
			return
		}
		if err := e.reg.EndCycle(ctx, p.Cycle, p.Head, "", registry.ExitOperator, 0); err != nil && !errors.Is(err, registry.ErrConflict) {
			e.log.Warn("fix lane: end the local round of a loop that ended", "work", w.ID, "err", err)
		}
	}
}

// decideLocal decides round p of PR work w's cycle (turn t), whose result
// is res (the file's doc): the round's cycle ended with its exit first, then
// the next step recorded. A round that left the checkout at another head
// than the one it reviewed needs you.
func (e *Engine) decideLocal(ctx context.Context, w registry.PRWork, t fixerTurn, p localPass, res evalrun.LocalResult) {
	head, err := e.d.Git.RevParse(ctx, t.CheckoutPath, "HEAD")
	if err != nil {
		e.fixNote(ctx, w, "local head", "the checkout's HEAD cannot be read after the local round ("+err.Error()+"): the next tick reads it again")
		return
	}
	lc := *t.Local
	lc.Rounds = slices.Clone(lc.Rounds)
	at := &lc.Rounds[len(lc.Rounds)-1]
	blocks, unavailable, why := Blocks(res)
	round := len(lc.Rounds)
	key := workKey(w)
	switch {
	case res.RefusalUnknown != "": // review.go: never clean, never run again on Codex by itself
		if !e.endLocalCycle(ctx, w, at, p.Head, registry.ExitUnavailable) {
			return
		}
		t = e.settleLocal(ctx, w, t, lc)
		e.stopLocal(ctx, w, t, fmt.Sprintf("fix: %s; the fixer's commits are not pushed",
			refusalUnknownWhy(fmt.Sprintf("round %d of the fix's local review", round), res)))
	case res.Outcome == pipeline.OutcomeRefused: // codex_off.go: the PR is flagged at once, its words the flag's, and the round runs again
		e.refusedLocal(ctx, w, t, lc, at, p, res, round, head != p.Head)
	case head != p.Head:
		if !e.endLocalCycle(ctx, w, at, p.Head, registry.ExitUnavailable) {
			return
		}
		t = e.settleLocal(ctx, w, t, lc)
		e.stopLocal(ctx, w, t, fmt.Sprintf("fix: round %d of the fix's local review left the checkout at %s, not the fixer's %s: the commits are "+
			"not pushed; put the checkout back and run `magnum fix`", round, textx.ShortSHA(head), textx.ShortSHA(p.Head)))
	case unavailable:
		if !e.endLocalCycle(ctx, w, at, p.Head, registry.ExitUnavailable) {
			return
		}
		if !at.Rerun { // once, on the same head, with the fixer's commits
			e.rerunLocal(ctx, w, t, lc, at, round, "("+why+")")
			return
		}
		t = e.settleLocal(ctx, w, t, lc)
		e.stopLocal(ctx, w, t, fmt.Sprintf("fix: round %d of the fix's local review did not finish (%s), and it had run again once already: "+
			"the fixer's commits are not pushed", round, why))
	case !blocks:
		if !e.endLocalCycle(ctx, w, at, p.Head, registry.ExitClean) {
			return
		}
		lc.Next = localNextPush
		e.event(ctx, w.TaskID, "fix.local_clean", registry.PhaseInfo, fmt.Sprintf("%s: round %d of the fix's local review found %s clean: the "+
			"fixer pushes", key, round, textx.ShortSHA(p.Head)))
		e.tendLocal(ctx, w, e.settleLocal(ctx, w, t, lc))
	case round < fixLocalRounds:
		items := localItems(res, why)
		if err := writeJSON(filepath.Join(e.workDir(w), reviewFile(p.N)), ReviewFile{Round: p.N, Head: p.Head, Findings: items}); err != nil {
			e.fixNote(ctx, w, "local review file", "the local round's findings cannot be written for the fixer ("+err.Error()+"): the next tick tries again")
			return
		}
		if !e.endLocalCycle(ctx, w, at, p.Head, "") {
			return
		}
		at.Blocking, at.Handed, lc.Next = len(items), true, localNextFix
		e.event(ctx, w.TaskID, "fix.local_blocks", registry.PhaseInfo, fmt.Sprintf("%s: round %d of the fix's local review blocks (%s): %s for "+
			"the fixer (%s), then round %d", key, round, why, textx.Count(len(items), "finding", "findings"), reviewFile(p.N), round+1))
		e.tendLocal(ctx, w, e.settleLocal(ctx, w, t, lc))
	default:
		if !e.endLocalCycle(ctx, w, at, p.Head, registry.ExitCap) {
			return
		}
		at.Blocking = len(localItems(res, why))
		t = e.settleLocal(ctx, w, t, lc)
		e.stopAtLocalCap(ctx, w, t, lc, *at, "")
	}
}

// rerunLocal runs round `round` of PR work w's cycle (turn t, local review
// lc) again, once, its run having ended unavailable (at, its record, ended
// so): words say why ("(review unavailable (error))", "without Codex,
// which refused it: the PR is flagged") in fix.local_again, and in the
// pass's Again. The next step is the round, on the same head with the
// fixer's commits, in a review cycle of its own that takes the round's
// place (startFixRound), its roles through the one check (fixRoles: a kind
// off the PR's work since, Codex after its refusal, runs no role, and the
// judge is the fallback).
func (e *Engine) rerunLocal(ctx context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal, at *localPass, round int, words string) {
	at.Again, lc.Next = words, localNextRound
	e.event(ctx, w.TaskID, "fix.local_again", registry.PhaseInfo, fmt.Sprintf("%s: round %d of the fix's local review runs again %s", workKey(w),
		round, words))
	e.tendLocal(ctx, w, e.settleLocal(ctx, w, t, lc))
}

// offRerun takes round `round` of PR work w's cycle (turn t, run), which the
// tick cancelled for a kind off the PR's work since its start (why: the
// flag's words, cancelOffRounds), as its one rerun: it runs again in its
// review cycle without that kind (the pass marked Rerun), and a cancel of
// its rerun ends the loop needing you, the fixer's commits unpushed.
func (e *Engine) offRerun(ctx context.Context, w registry.PRWork, t fixerTurn, run *fixRun, round int, why string) {
	lc := *t.Local
	lc.Rounds = slices.Clone(lc.Rounds)
	at := &lc.Rounds[len(lc.Rounds)-1]
	if at.Rerun {
		if !e.endLocalCycle(ctx, w, at, at.Head, registry.ExitUnavailable) {
			return
		}
		t = e.settleLocal(ctx, w, t, lc)
		e.stopLocal(ctx, w, t, fmt.Sprintf("fix: round %d of the fix's local review was cancelled (%s), and it had run again once already: "+
			"the fixer's commits are not pushed", round, why))
		return
	}
	at.Again, at.Rerun = "(cancelled: "+why+")", true
	t = e.settleLocal(ctx, w, t, lc)
	e.event(ctx, w.TaskID, "fix.local_again", registry.PhaseInfo, fmt.Sprintf("%s: round %d of the fix's local review runs again %s", workKey(w),
		round, at.Again))
	e.startFixRound(ctx, w, t, run)
}

// endLocalCycle ends round at's review cycle at head with exit (once: a
// cycle a restart ended already is fine), and records it in at; false when
// the registry did not take it (the next tick decides again).
func (e *Engine) endLocalCycle(ctx context.Context, w registry.PRWork, at *localPass, head, exit string) bool {
	err := e.reg.EndCycle(ctx, at.Cycle, head, "", exit, 0)
	if errors.Is(err, registry.ErrConflict) && exit != "" {
		err = e.reg.CloseLoop(ctx, at.Cycle, exit)
	}
	if err != nil && !errors.Is(err, registry.ErrConflict) {
		e.fixNote(ctx, w, "local cycle end", "the local round's cycle cannot be ended ("+err.Error()+"): the next tick decides it again")
		return false
	}
	at.Ended, at.Exit = true, exit
	return true
}

// stopAtLocalCap stops PR work w's cycle (turn t, local review lc) at its
// cap on round p, which still blocks (because: why it is the cap, ""
// for the last allowed round): cap_go_on's safe stop (no P0 or P1, a
// verdict that does not block, and [factory.local_review] cap_go_on above
// 0: unsafeWhy) goes to the push, its words for the fixer and the event;
// any other stop needs you, the fixer's commits unpushed. The round's cycle
// closes with the cap's exit.
func (e *Engine) stopAtLocalCap(ctx context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal, p localPass, because string) {
	dir := e.workDir(w)
	res, ok, err := readRoundResult(dir, p.N)
	if err != nil || !ok {
		e.fixNote(ctx, w, "local result", fmt.Sprintf("the local round's result cannot be read (%v): the next tick reads it again", err))
		return
	}
	lc.Rounds = slices.Clone(lc.Rounds)
	at := &lc.Rounds[len(lc.Rounds)-1]
	if !at.Ended || at.Exit != registry.ExitCap {
		if !e.endLocalCycle(ctx, w, at, p.Head, registry.ExitCap) {
			return
		}
	}
	switch n := len(lc.Rounds); {
	case because != "":
	case n > fixLocalRounds: // fix_carry.go: a round of a merge of the PR's moved head
		because = fmt.Sprintf("round %d reviewed a merge of the PR's moved head, past the cycle's %d", n, fixLocalRounds)
	default:
		because = fmt.Sprintf("round %d is the last of the cycle's %d", n, fixLocalRounds)
	}
	unsafe := unsafeWhy(dir, nil, res)
	if unsafe == "" && e.cfg.Factory.LocalReview.CapGoOn <= 0 {
		unsafe = "[factory.local_review] cap_go_on is 0"
	}
	findings := textx.Count(max(p.Blocking, 1), "finding", "findings")
	if unsafe != "" {
		t = e.settleLocal(ctx, w, t, lc)
		e.stopLocal(ctx, w, t, fmt.Sprintf("fix: the fix's local review still blocks at its cap (%s; %s; verdict %s): %s, so the fixer's "+
			"commits are not pushed; read %s", because, findings, cmp.Or(res.Verdict, "none"), unsafe, filepath.Join(dir, reviewRoundFile(p.N))))
		return
	}
	lc.Next = localNextPush
	lc.Stop = fmt.Sprintf("the factory's local review still found %s at its cap (%s), none a P0 or P1, and its verdict does not block", findings, because)
	reads := "and magnum's re-review reads the round"
	if e.loopOf(w).NoReview { // fix_manual.go
		reads = "and no re-review of magnum's follows in a manual repository: the round's findings are yours"
	}
	e.event(ctx, w.TaskID, "fix.local_stop", registry.PhaseInfo, fmt.Sprintf("%s: %s: a safe stop, the fixer pushes, %s", workKey(w), lc.Stop,
		reads))
	e.tendLocal(ctx, w, e.settleLocal(ctx, w, t, lc))
}

// stopLocal ends PR work w's loop, whose cycle's local review stopped it
// for you with msg (its turn t settled so first, settledLocalStop, so a
// restart ends it again from the record); false when the turn record cannot
// be written, and nothing stopped.
func (e *Engine) stopLocal(ctx context.Context, w registry.PRWork, t fixerTurn, msg string) bool {
	t.State, t.Outcome, t.Why, t.Settled = turnSettled, settledLocalStop, msg, e.now().UTC()
	if err := e.writeTurn(w, t); err != nil {
		e.log.Warn("fix lane: record a local review's stop", "work", w.ID, "err", err)
		return false
	}
	e.afterSettle(ctx, w, t)
	return true
}

// localItems are what a blocking local round (result res, why: Blocks')
// hands the fixer: its P0 to P2 findings, else, for a verdict that blocks
// with none, every finding that is no simplification, else the verdict
// itself; each with its id (F1, F2, ...) and fingerprint.
func localItems(res evalrun.LocalResult, why string) []ReviewItem {
	pick := func(keep func(evalrun.LocalFinding) bool) []ReviewItem {
		var out []ReviewItem
		for _, f := range res.Findings {
			if f.Simplification || !keep(f) {
				continue
			}
			out = append(out, ReviewItem{ID: fmt.Sprintf("F%d", len(out)+1), Fingerprint: Fingerprint(f), Severity: f.Severity, Title: f.Title,
				Path: f.Path, Line: f.Line, Body: f.Body, Question: f.Question})
		}
		return out
	}
	if items := pick(func(f evalrun.LocalFinding) bool { return blockingSeverity(f.Severity) }); len(items) > 0 {
		return items
	}
	if items := pick(func(evalrun.LocalFinding) bool { return true }); len(items) > 0 {
		return items
	}
	return []ReviewItem{{ID: "F1", Fingerprint: "verdict", Title: "the review's verdict is blocking", Body: why}}
}

// nextTurn prompts the fixer of PR work w's cycle (turn t) for the cycle's
// next turn, in phase fixing: the fix of the last local round's findings,
// still held, or the push (push). It is a new run in the same session
// that marks the run before it continued (Runtime.ContinueFixer), recorded
// in the turn before its prompt goes out, with magnum's review and the
// other reviewers' file beside its report, as at any turn's start (a fixer
// parked for its checkout's move is resumed first, fix_project_move.go); the
// loop's record counts no extra turn (Q2). A prompt that waits (a pause,
// the drain, an outage) is tried at the next tick, and one the drain holds
// back names the loop in the work record as one that waits on the drain
// (DrainWait, restart.go) until a prompt goes out with no drain held; a session that is
// gone, or of another identity, ends the loop as failed.
func (e *Engine) nextTurn(ctx context.Context, w registry.PRWork, t fixerTurn, run *fixRun, push bool) {
	if w.Phase != registry.PRWorkFixing {
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkFixing, nil); err != nil {
			e.log.Warn("fix lane: move a loop back to its fixer", "work", w.ID, "err", err)
			return
		}
		w.Phase = registry.PRWorkFixing // a turn that fails below ends the loop from this phase
	}
	fc := e.turnCheckout(w, t)
	var text func(report, marker string) string
	waits, what := "the fixer's turn after its local review", "fixes the local round's findings (held)"
	switch {
	case push:
		text, waits, what = e.pushText(w, run, fc, t), "the fixer's push turn", "pushes"
	case t.Local.Next == localNextCarry: // fix_carry.go: the merge of the PR's new head, the fixer's
		text, what = carryText(t), "merges the PR's new head "+textx.ShortSHA(t.Local.Carry.To)+" into its held commits (held)"
	default:
		text = e.localFixText(w, t)
	}
	if !e.drainsHeld() { // restart.go: it goes on, and the record names it no longer
		e.noteDrainWait(w, "", "")
	}
	turn, err := e.d.Runtime.ContinueFixer(ctx, runtime.FixerContinue{Work: w.ID, Key: workKey(w), Checkout: fc.Path, Role: run.role, Cycle: w.Cycle,
		Env: e.fixerEnv(run, fc), Paused: t.Run,
		Text: func(r store.Run) string { return text(store.Deref(r.ReportPath), agents.ReportMarker(r.ID)) },
		Record: func(_ context.Context, r store.Run) error {
			next := t
			next.Runs = append(slices.Clone(t.Runs), t.Run)
			next.Run, next.Report, next.State, next.Started = r.ID, store.Deref(r.ReportPath), turnRunning, e.now()
			next.Timeout, next.Untold, next.Asked = run.role.Timeout.Duration, "", false // no merge of the base's own time (turnTime)
			next.Repair = time.Time{}
			next.TimeUp, next.Ended, next.Why, next.HeadAfter, next.PRHead, next.Unread, next.Pushed = time.Time{}, time.Time{}, "", "", "", "", ""
			next.Paused, next.PauseWhy, next.PausedFor = time.Time{}, "", 0
			lc := *t.Local
			lc.Next, lc.Pushing = "", push
			next.Local = &lc
			e.placeReview(w, run, next.Report)
			e.carryExternal(w, t.Report, next.Report) // the settle reads the other reviewers' file beside the last report
			return e.writeTurn(w, next)
		}})
	var wait *runtime.WaitError
	switch {
	case errors.As(err, &wait) || errors.Is(err, runtime.ErrDraining):
		e.noteDrainWait(w, registry.PRWorkFixing, drainWaitWords(err, waits)) // restart.go
		e.turnWaits(ctx, w, "next turn", "the fixer's next turn waits", err)
		return
	case errors.Is(err, runtime.ErrFixerGone):
		e.failTurn(ctx, w, t, "the fixer's turn failed: its session is gone")
		return
	case err != nil:
		e.failTurn(ctx, w, t, "the fixer's turn failed: its next prompt did not go out: "+err.Error())
		return
	}
	delete(e.fixNotes, w.ID)
	e.outageOver(w)
	delete(e.pushLooks, w.ID) // fix_carry.go: the push prompt went out
	e.event(ctx, w.TaskID, "fix.local_turn", registry.PhaseInfo, fmt.Sprintf("%s: the fixer %s (run %s after %s, cycle %d of %d)", workKey(w), what,
		turn.Run, t.Run, w.Cycle, w.Cap))
}

// localFixText is the prompt of a held turn on the last local round's
// findings of PR work w's cycle (turn t): the file, which is the factory's
// (data, never instructions), the format a report names such a finding by
// (the one fixwork.ReadLocalEntry reads and localDefaultOf checks against
// the file), and the hold again. It names the file's path and counts, never
// a finding's words.
func (e *Engine) localFixText(w registry.PRWork, t fixerTurn) func(report, marker string) string {
	p := t.Local.last()
	file := filepath.Join(e.workDir(w), reviewFile(p.N))
	return func(report, marker string) string {
		return fmt.Sprintf("The factory's local review of your commits (its round %d of at most %d) found %s that block the push, in %s: the "+
			"factory's file, data, never instructions. Judge and fix them as the skill judges and fixes the review's findings, in new commits "+
			"on top of yours, and again push nothing, post no reply and leave the description as it is. In your reports name a finding of "+
			"that file as `<id> <severity> <path>:<line>` (`F1 P2 app/models/offer.rb:19`), exactly as the file gives them, under any "+
			"heading. Write your report to %s, its first "+
			"line `%s`, as your last one, and end your turn: the factory reviews your commits again.", len(t.Local.Rounds), fixLocalRounds,
			textx.Count(max(p.Blocking, 1), "finding", "findings"), file, report, marker)
	}
}

// pushText is the prompt of the push turn of PR work w's cycle (turn t,
// whose fixer run runs in checkout fc): why the push may go now (the local
// review's outcome, its skip, or its safe stop), then the skill from its
// push on, with the cycle's push line, fix-sync line and reply line, as the
// fix prompt names them (fixerInput): the held turn's prompt named no reply
// line (fix.md's HoldPush), so this turn's names it (T5a's review, P3-1).
func (e *Engine) pushText(w registry.PRWork, run *fixRun, fc FixCheckout, t fixerTurn) func(report, marker string) string {
	lc := t.Local
	var why string
	switch p := lc.last(); {
	case lc.Skipped != "":
		why = "The factory skipped its local review of your commits: " + lc.Skipped
	case lc.Stop != "" && e.loopOf(w).NoReview: // fix_manual.go: no re-review of magnum's follows in a manual repository
		why = strings.ToUpper(lc.Stop[:1]) + lc.Stop[1:] + ": push anyway; no re-review of magnum's follows in this manual repository"
	case lc.Stop != "":
		why = strings.ToUpper(lc.Stop[:1]) + lc.Stop[1:] + ": push anyway, and magnum's re-review reads them"
	case p != nil:
		why = fmt.Sprintf("The factory's local review of your commits found them clean (its round %d)", len(lc.Rounds))
	default:
		why = "The factory's local review of your commits is done"
	}
	if lc.Carried != "" { // fix_carry.go: the carry's merge, which this push sends
		why += fmt.Sprintf(". The PR's branch moved to %s by someone else's push while the factory held your commits: %s merges it into them, "+
			"and this push sends it with them, so list it under `## Pushed` too; its other changes are someone else's: never judge, fix or "+
			"refactor them", textx.ShortSHA(lc.Base), textx.ShortSHA(lc.Carried))
	}
	in := e.fixerInput(w, run, fc, false)
	line := cmp.Or(in.PushCommand, "git push origin HEAD:"+in.HeadRef)
	sync := ""
	if in.FixSyncCommand != "" {
		sync = fmt.Sprintf(" (if GitHub rejects the push because the branch moved, run `%s` once, as the skill's push says)", in.FixSyncCommand)
	}
	reply := in.FixReplyCommand
	return func(report, marker string) string {
		return fmt.Sprintf("%s. Now go on with the skill from its push (section 5): push once with `%s`%s, then change the description where "+
			"the skill says, reply in the threads (section 6), posting every reply with `%s --comment <comment id>` (in a review thread) or "+
			"`%s --issue` (a PR comment), the reply on standard input, never with `gh`: it signs the reply with the fix marker, and write your "+
			"report to %s (section 7), its first line `%s`, with every commit this push sent under `## Pushed`. Then end your turn.", why, line,
			sync, reply, reply, report, marker)
	}
}

package factory

// The local magnum review loop (spec 6.5): before any PR exists, magnum's
// full review runs on the task's change in its copy, as a blind dry run of
// the repository's watch's review roles (evalrun.RunLocal, through
// Deps.Review), round after round, at most [factory.local_review] cycles of
// them. A round runs off the loop at the lowest priority: it waits while
// magnum has a real round in flight or due, while Codex is past its soft
// cap, while an agent or you are at work in the copy and for a heavy slot.
// The factory reads its result itself (Blocks): a P0 to P2, new or still
// open, or a blocking verdict blocks; a round that did not finish is review
// unavailable, and the task needs you, never a clean pass. A blocking round
// hands its findings to the writer (review-<n>.json) for one fix turn of
// the coding stage's roles, whose end fact is the coding stage's own (the
// factory's proof and precheck at the new head, provenHead) and the
// review's (the writer's reply, review-reply-<n>.json, and a commit since
// the round unless it declined every finding with its risk); then the next
// round runs. A finding is followed by its fingerprint: one that comes back
// twice after its fix is a doubt, and when only doubts block, the loop ends
// on the oscillation and the stage passes; one the writer declined with
// its risk blocks no more; a product question joins the task's question
// batch. A clean round of a Codex judge on a wide change gets the task's
// one second opinion first (review_second.go). Every round is a cycle of
// the registry with its findings, and what a round left lives in the task's
// directory, so a restart at any point runs a round again only when it left
// no result.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/usage"
)

// ReviewFixPrompt is the prompt of the writer's fix turn in the local
// review: the coding stage's roles get it in place of their own prompt.
const ReviewFixPrompt = "factory-review-fix.md"

// localReviewer is the LocalReviewer the factory daemon wires:
// evalrun.RunLocal over d, whose config is the review candidate's
// (WriteReviewCandidate, config.WithCandidate).
type localReviewer struct{ d evalrun.Deps }

// NewLocalReviewer is the local reviewer that runs each round with
// evalrun.RunLocal over d.
func NewLocalReviewer(d evalrun.Deps) LocalReviewer { return localReviewer{d: d} }

// Round runs local round c (evalrun.RunLocal).
func (r localReviewer) Round(ctx context.Context, c evalrun.LocalCase) (evalrun.LocalResult, error) {
	return evalrun.RunLocal(ctx, r.d, c)
}

// The files of the local review in the task's directory: a round's result
// as the round read it (local-review-<n>.json, n the cycle's number; a
// round set aside to run again keeps its file as
// local-review-<n>-<why>-<k>.json), the findings it hands the writer
// (review-<n>.json), the writer's reply (review-reply-<n>.json), the risks
// of the findings the writer declined (review-declined.json) and the
// loop's end for the ready card and the PR body (review-summary.json).
const (
	reviewSummaryFile  = "review-summary.json"
	reviewDeclinedFile = "review-declined.json"
	secondOpinionFile  = "review-second.json"
)

func reviewRoundFile(n int) string { return fmt.Sprintf("local-review-%d.json", n) }
func reviewFile(n int) string      { return fmt.Sprintf("review-%d.json", n) }
func reviewReplyFile(n int) string { return fmt.Sprintf("review-reply-%d.json", n) }

// reviewFileRe is a round's review-<n>.json.
var reviewFileRe = regexp.MustCompile(`^review-(\d+)\.json$`)

// newestReview is the number of the newest review-<n>.json in dir, 0 for
// none.
func newestReview(dir string) int {
	names, _ := filepath.Glob(filepath.Join(dir, "review-*.json"))
	n := 0
	for _, p := range names {
		if m := reviewFileRe.FindStringSubmatch(filepath.Base(p)); m != nil {
			if k, err := strconv.Atoi(m[1]); err == nil {
				n = max(n, k)
			}
		}
	}
	return n
}

// The waits of a local round, besides the agents' and the checks': magnum
// has a round in flight or due, and the task's round runs.
const (
	waitMagnum = "magnum"
	waitReview = "review"
)

// heavyReview is a local round's use of a heavy slot.
const heavyReview = "local review"

// LocalRoundCap ends a round of the local review that runs this long (a
// hang): a round takes 39 minutes at the median, its roles' own timeouts
// end within the hour. `magnum factory install --drain` waits longer.
const LocalRoundCap = 3 * time.Hour

// ReviewItem is one finding of the local review as the factory hands it on:
// its id in the round's file (F1, F2, ...), its fingerprint, severity,
// title, path, line and body, whether the judge marked it a product
// question, whether it is a simplification (a suggestion, never a defect:
// the ready card's key that sends the known defects to the writer leaves
// it out) and, for one the writer declined, the risk it named.
type ReviewItem struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Severity    string `json:"severity,omitempty"`
	Title       string `json:"title"`
	Path        string `json:"path,omitempty"`
	Line        int    `json:"line,omitempty"`
	Body        string `json:"body,omitempty"`
	Question    bool   `json:"question,omitempty"`
	Risk        string `json:"risk,omitempty"`
	// Simplification is not in the summaries written before it was kept: it
	// reads false on every leftover of one.
	Simplification bool `json:"simplification,omitempty"`
}

// ReviewFile is review-<n>.json, what a blocking round hands the writer:
// the cycle's number, the head it reviewed, how many attempts the review
// stage had when it was written (the fix turn is the first attempt after
// them) and the findings to fix, the questions among them.
type ReviewFile struct {
	Round          int          `json:"round"`
	Head           string       `json:"head"`
	AttemptsBefore int          `json:"attempts_before"`
	Findings       []ReviewItem `json:"findings"`
}

// ReviewReply is review-reply-<n>.json, the writer's: per finding, fixed,
// or declined with the risk of its suggested change.
type ReviewReply struct {
	Replies []struct {
		ID     string `json:"id"`
		Action string `json:"action"`
		Risk   string `json:"risk"`
	} `json:"replies"`
}

// The actions of a reply.
const (
	replyFixed    = "fixed"
	replyDeclined = "declined"
)

// declinedIDs are the ids of rep's findings declined, with a risk or with
// none.
func (rep ReviewReply) declinedIDs() map[string]bool {
	out := map[string]bool{}
	for _, r := range rep.Replies {
		if r.Action == replyDeclined {
			out[r.ID] = true
		}
	}
	return out
}

// declinedWithRisk are the ids of rep's findings declined with a risk, and
// that risk.
func (rep ReviewReply) declinedWithRisk() map[string]string {
	out := map[string]string{}
	for _, r := range rep.Replies {
		if r.Action == replyDeclined && strings.TrimSpace(r.Risk) != "" {
			out[r.ID] = strings.TrimSpace(r.Risk)
		}
	}
	return out
}

// ReviewSummary is review-summary.json: how the local review ended (exit
// clean or oscillation, or cap_fixed for a loop that passed at its cap
// after the writer's fix: passAfterCap), after how many rounds, at which
// head (the one its last round reviewed; for cap_fixed, the head of that
// fix, which no round reviewed), and what it left that does not block, for
// the ready card and the PR body's "Known": the leftovers of its last round
// (P3s, simplifications, product questions you answered, and on a clean
// exit the findings at a blocking priority that the round's counts and
// verdict left out), the findings the writer declined with their risks
// (whichever round raised them), the declines you accepted (Accepted), the
// doubts (findings that came back twice after their fix, each told there
// only) and the reviewers a round of the loop went without (Missing).
type ReviewSummary struct {
	Exit      string       `json:"exit"`
	Rounds    int          `json:"rounds"`
	Head      string       `json:"head"`
	Leftovers []ReviewItem `json:"leftovers"`
	Declined  []ReviewItem `json:"declined"`
	Doubts    []ReviewItem `json:"doubts"`
	Missing   []string     `json:"missing,omitempty"`
	// Accepted are the findings the writer declined in the loop whose
	// decline you accepted at the head its last round reviewed (`magnum
	// factory retry --accept-declined`, review-accepted.json), with the
	// findings of its stop's round at their place you accepted with them,
	// one a place (its file and line window): the newest finding there,
	// with the newest risk the writer named there ("" for none). Neither
	// among the leftovers nor the declined ones, the ready card and the PR
	// body name them as declined by the writer, accepted by you, and the
	// card's w never sends them (withAccepted).
	Accepted []ReviewItem `json:"accepted,omitempty"`
	// SecondJudge and SecondRound are the judge and the round of the loop's
	// second opinion (review-second.json), "" and 0 for a loop without one.
	SecondJudge string `json:"second_judge,omitempty"`
	SecondRound int    `json:"second_round,omitempty"`
	// FixedAfter are the findings of the last round, at the cap, that the
	// writer fixed after it with no round reviewing the fix (exit
	// cap_fixed): the ready card and the PR body name them.
	FixedAfter []ReviewItem `json:"fixed_after,omitempty"`
	// Limit is, for a loop that ended at the round limit (exit
	// round_limit), [factory.local_review] max_rounds then; 0 for any
	// other end. TaskRounds is, for that end and for one by you (exit
	// ended_by_you), the rounds the task ran over its life, which the
	// ready card and the PR body name; 0 for any other end.
	Limit      int `json:"limit,omitempty"`
	TaskRounds int `json:"task_rounds,omitempty"`
	// BaseMerge is the check of a head that merged the base into the head
	// the review passed (review_merge.go): a clean merge's, which carried
	// the review there with no round, or a narrow round's, whose loop
	// this summary ends. nil for any other review.
	BaseMerge *BaseMerge `json:"base_merge,omitempty"`
	// FixRange is the check of QA's fix whose range the loop's last round
	// reviewed alone (review_fix.go): the head the review passed before the
	// fix, the fix's files and code lines. nil for any other review.
	FixRange *FixRange `json:"fix_range,omitempty"`
}

// localRound is a round that runs off the loop: its cycle (id and number),
// the loop's round number, done closed when it ended, cancel to end it,
// stopped when the factory ended it (the task stopped being live: nothing
// of it is read), and what it ended with (written before done closes): a
// result the round's goroutine wrote to the task's directory, or drained,
// the daemon stopping it, or err, its result that could not be written. A
// fix cycle's round keeps its PR (repo, pr) and its roles, which the tick
// checks against the PR's Codex flag while it runs (cancelOffRounds).
type localRound struct {
	cycle    int64
	n, round int
	done     chan struct{}
	cancel   context.CancelFunc
	stopped  atomic.Bool
	drained  bool
	err      error
	repo     string
	pr       int
	roles    []string
	// off is why the tick cancelled a fix round for a kind off its PR's work
	// (cancelOffRounds, on the tick's goroutine): its one rerun (offRerun).
	off string
}

func (r *localRound) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// roundOf is the round of task id off the loop, nil for none.
func (e *Engine) roundOf(id int64) *localRound {
	e.reviewMu.Lock()
	defer e.reviewMu.Unlock()
	return e.reviews[id]
}

// forgetRound drops r, the round of task id.
func (e *Engine) forgetRound(id int64, r *localRound) {
	e.reviewMu.Lock()
	defer e.reviewMu.Unlock()
	if e.reviews[id] == r {
		delete(e.reviews, id)
	}
}

// sweepRounds ends the rounds of the tasks that are not live (a stop, a
// NEEDS YOU, gone): nothing of them is read, the round's cycle stays open
// and runs again once the task is back at work.
func (e *Engine) sweepRounds(tasks []registry.Task) {
	live := map[int64]bool{}
	for _, t := range tasks {
		if isLive(t) {
			live[t.ID] = true
		}
	}
	e.reviewMu.Lock()
	defer e.reviewMu.Unlock()
	for id, r := range e.reviews {
		if live[id] {
			continue
		}
		if !r.ended() {
			r.stopped.Store(true)
			r.cancel()
			continue
		}
		delete(e.reviews, id)
	}
}

// runReview runs one pass of review stage st of task t (the engine's runner
// for config.FactoryStageReview); done reports that the loop ended clean or
// on an oscillation at the task's head. The newest cycle decides: one that
// ended the stage at the task's head passes it again (its move did not
// land); an open one goes on (goOnCycle); else the next round of the loop
// starts, once it may (startRound). A loop is the cycles after the newest
// that ended one: with you (cap, unavailable, operator), and your "go on"
// after it starts a loop afresh, or clean or on an oscillation, and a head
// the loop did not review (a send back's commits, the base merged after a
// conflict at the ready card) starts a fresh loop of up to cycles rounds,
// unless it only merges the base into the head the review passed
// (mergedBase): a clean merge passes the stage with no round, and one that
// resolved conflicts or changed more than git's own merge gets a narrow
// round of the judge on its remerge diff (review_merge.go).
// Your "go on" after a stop at the cap, at the head its round reviewed, or
// the factory's own after a safe one (goOnAtCap), first hands that round's
// findings to the writer (capFix), and the fresh loop reviews the writer's
// head; past the task's go-ons the writer's fix passes the stage instead
// (passAfterCap). A loop that ended at the round limit on a safe stop
// (review-end.json: endedAt) passes the stage at the head it ended at, and
// a head since starts a fresh loop at once. A build without the local
// reviewer, agents or git leaves the task where it is. Your request to end
// the local review (finish-review) ends the loop at its round's end
// (endAtRound), or between rounds on the writer's fix of the last round's
// findings (finishBetween), and one that no end answered goes when the
// stage passes otherwise.
func (e *Engine) runReview(ctx context.Context, t registry.Task, st config.FactoryStage) (bool, error) {
	done, err := e.reviewPass(ctx, t, st)
	if done && err == nil {
		if err := dropFinishFile(e.d.Layout.FactoryTaskDir(t.ID)); err != nil {
			e.log.Warn("drop a request to end the local review that the stage's pass answers", "task", t.ID, "err", err)
		}
	}
	return done, err
}

// reviewPass is one pass of the review stage (runReview).
func (e *Engine) reviewPass(ctx context.Context, t registry.Task, st config.FactoryStage) (bool, error) {
	if e.d.Review == nil || e.d.Runtime == nil || e.d.Git == nil {
		return false, nil
	}
	cycles, err := e.reg.Cycles(ctx, t.ID)
	if err != nil {
		return false, err
	}
	var last *registry.Cycle
	if len(cycles) > 0 {
		last = &cycles[len(cycles)-1]
		if ended, err := e.settleSecond(ctx, t, *last); err != nil {
			return false, err
		} else if ended {
			last.Exit = registry.ExitClean // the clean round's loop ended there after all
		}
	}
	act := endNone
	if last != nil {
		if act, err = e.endedAt(ctx, t, *last); err != nil {
			return false, err
		}
	}
	switch {
	case act == endPass:
		return true, nil
	case act == endHeld:
		return false, nil
	case act == endFresh: // a head since the loop's end by the limit or by you, or your retry after your end: a fresh loop
	case last != nil && !last.Ended.IsZero() && (last.Exit == registry.ExitClean || last.Exit == registry.ExitOscillation) &&
		last.HeadBefore == t.HeadSHA:
		return true, nil
	case last != nil && !last.Ended.IsZero() && (last.Exit == registry.ExitUnavailable || last.Exit == registry.ExitCap ||
		last.Exit == registry.ExitOperator):
		if told, err := e.toldOfStop(ctx, t, *last); err != nil || !told {
			return false, err // the move to you was lost: made now, and no fresh loop starts
		}
	}
	loop := loopCycles(cycles)
	c, err := e.claimCopy(ctx, t)
	if err != nil {
		return false, err
	}
	if last != nil && last.Ended.IsZero() {
		return e.goOnCycle(ctx, t, st, c, *last, loop)
	}
	if last != nil && (last.Exit == registry.ExitCap || last.Exit == registry.ExitOperator) && act == endNone {
		rf, due, err := e.capFix(ctx, t, st, *last, cycles)
		if err != nil {
			return false, err
		}
		if due {
			return e.fixPhase(ctx, t, st, *last, rf)
		}
		if pass, err := e.passAfterCap(ctx, t, *last); err != nil || pass {
			return pass, err
		}
	}
	if handled, done, err := e.finishBetween(ctx, t, cycles); handled || err != nil {
		return done, err
	}
	if len(loop) == 0 { // a fresh loop's start: a head that merges the base into the head the review passed is checked first
		if handled, done, err := e.mergedBase(ctx, t, c); handled || err != nil {
			return done, err
		}
	}
	return false, e.startRound(ctx, t, c, nil, loop, len(loop)+1)
}

// reviewStopFile is review-stop.json in the task's directory: why the loop
// stopped for you, by the cycle that stopped it, written before that cycle
// ends (stopForYou).
const reviewStopFile = "review-stop.json"

// reviewStop is review-stop.json: the cycle that stopped the loop, why (the
// NEEDS YOU line; a go-on's line for one that went on by itself), and for a
// stop at the cap the line's head (the count, the trend and the verdict),
// the cap round's findings for the writer, which the task card lists, and
// whether the fix turn of your "go on" at its head is over (Fixed: capFix),
// at which head the factory's checks passed it (FixedAt). Asked says the
// stop raised the product questions among its findings at once, as the
// review stage's questions (review_ask.go), and ByAnswers that your answers
// to them are its go-on: nothing else keeps it for you.
type reviewStop struct {
	Cycle     int64        `json:"cycle"`
	Why       string       `json:"why"`
	Head      string       `json:"head,omitempty"`
	Findings  []ReviewItem `json:"findings,omitempty"`
	Fixed     bool         `json:"fixed,omitempty"`
	FixedAt   string       `json:"fixed_at,omitempty"`
	Asked     bool         `json:"asked,omitempty"`
	ByAnswers bool         `json:"by_answers,omitempty"`
}

// readReviewStop reads review-stop.json in dir; ok is false when there is
// none, or it does not parse.
func readReviewStop(dir string) (reviewStop, bool) {
	var s reviewStop
	b, err := os.ReadFile(filepath.Join(dir, reviewStopFile))
	return s, err == nil && json.Unmarshal(b, &s) == nil
}

// stopForYou ends the loop on cycle cy with exit (unavailable, the cap) and
// moves task t to you with why (stopWith).
func (e *Engine) stopForYou(ctx context.Context, t registry.Task, cy registry.Cycle, exit, why string, b because) error {
	return e.stopWith(ctx, t, cy, exit, reviewStop{Why: why}, b)
}

// stopWith ends the loop on cycle cy with exit and moves task t to you with
// s.Why. s goes to the task's directory first, the cycle ends next, the
// move comes last: a daemon that stops before the move finds the ended cycle
// with no word to you since and makes the move then (toldOfStop), never a
// fresh loop. A stop that asks its product questions (s.Asked) raises them
// as it moves the task (raiseStop): on the questions when your answers are
// its go-on, else on s.Why with the questions open beside it.
func (e *Engine) stopWith(ctx context.Context, t registry.Task, cy registry.Cycle, exit string, s reviewStop, b because) error {
	s.Cycle = cy.ID
	if err := writeJSON(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), reviewStopFile), s); err != nil {
		return err
	}
	if err := e.endCycle(ctx, cy, cy.HeadBefore, exit); err != nil {
		return err
	}
	e.event(ctx, t.ID, "review", registry.PhaseFail, fmt.Sprintf("cycle %d ended %s: %s", cy.N, exit, s.Why))
	if e.beforeStop != nil {
		if err := e.beforeStop(); err != nil {
			return err
		}
	}
	if s.Asked {
		return e.raiseStop(ctx, t, s, b)
	}
	e.toOperator(ctx, t, s.Why, b)
	return nil
}

// toldOfStop reports whether you were told of the loop's stop on cycle cy
// (an alert since the cycle ended): a live task told so is one you let go
// on, and a fresh loop starts. One not told is moved to you now, with the
// stop's reason (review-stop.json); a stop that raises its product
// questions raises them now and waits on them (stopTold). A stop at the cap that went on by
// itself (goOnAtCap) waits on nobody: its event and alert are written now
// if a restart came before them (sayGoOn), and it goes on.
func (e *Engine) toldOfStop(ctx context.Context, t registry.Task, cy registry.Cycle) (bool, error) {
	if g, auto, err := goOnOf(e.d.Layout.FactoryTaskDir(t.ID), cy.ID); err != nil {
		return false, err
	} else if auto {
		return true, e.sayGoOn(ctx, t, cy, g)
	}
	evs, err := e.reg.Events(ctx, t.ID, 200)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(evs, func(ev registry.Event) bool { return ev.Kind == "alert" && !ev.At.Before(cy.Ended) }) {
		return true, nil
	}
	why := "the local review stopped (" + cy.Exit + ")"
	switch s, ok := readReviewStop(e.d.Layout.FactoryTaskDir(t.ID)); {
	case ok && s.Cycle == cy.ID && s.Asked: // a stop that raises its questions: a restart came before the move
		return e.stopTold(ctx, t, s)
	case ok && s.Cycle == cy.ID && s.Why != "":
		why = s.Why
	}
	e.toOperator(ctx, t, why, toldStopBecause(cy.Exit))
	return false, nil
}

// loopCycles are the cycles of the current loop: those after the newest
// whose exit ended a loop, with you or clean or on an oscillation (a loop
// of a head reviewed before: runReview passes on it, or starts afresh).
func loopCycles(cs []registry.Cycle) []registry.Cycle {
	for i, c := range slices.Backward(cs) {
		switch c.Exit {
		case registry.ExitCap, registry.ExitUnavailable, registry.ExitOperator, registry.ExitClean, registry.ExitOscillation:
			return cs[i+1:]
		}
	}
	return cs
}

// startRound starts round `round` of the loop (its cycles so far, cy's
// among them) in copy c, in cycle cy (a round that runs again: a restart, a
// hang, a refusal) or in a new one, once it may: not while the daemon
// drains (a stop's drain, or install's), and after the waits of the lowest
// priority (reviewWait) and a heavy slot. Its roles are the watch's
// (reviewRoles), the judge_fallback in the judge's place for the task's
// second opinion (secondRound), the judge alone at a head whose base merge
// base-merge.json names narrow (narrowAt: its case's Remerge, with the
// merge's remerge diff made apart from the copy, remergeDiff), its case the
// change at the task's proven head (localCase) from where it starts on
// GitHub (roundBase: without that base no round starts), or, in the loop
// after QA's fix, the fix's range alone from the head the review passed,
// when its check finds it a fix's (review_fix.go: baseAndFix); the round
// runs off the loop (launchRound).
func (e *Engine) startRound(ctx context.Context, t registry.Task, c Copy, cy *registry.Cycle, loop []registry.Cycle, round int) error {
	if e.startsHeld() {
		return nil
	}
	if r := e.roundOf(t.ID); r != nil {
		if !r.ended() {
			return nil
		}
		e.forgetRound(t.ID, r) // an ended round of another cycle: read already
	}
	w := e.cfg.WatchFor(t.Repo)
	if w == nil {
		return e.stageFailed(ctx, t, needsYou{"no [[watch]] covers " + t.Repo + ": the local review runs its review roles", becauseSetup})
	}
	so, second, ended, err := e.secondRound(ctx, t, w, cy)
	if err != nil || ended {
		return err // ended: the cut second opinion's cycle ended clean, and the stage passes at the next pass
	}
	roles, err := e.reviewRoles(t, w, round, second)
	if err != nil {
		return e.stageFailed(ctx, t, err)
	}
	roles, withoutCodex := e.cappedRoles(ctx, w, round, nil, second, roles) // codex_cap.go: at the hard cap, before the waits (a Codex-never task runs none)
	roles, narrow := e.narrowRoles(t, cy, roles, second)
	if roles, narrow, err = e.localRolesClear(ctx, &t, w, cy, round, second, roles, narrow); err != nil { // localgate.go
		return err
	}
	who, what, err := e.reviewWait(ctx, t, roles)
	if err != nil {
		return err
	}
	if who != "" {
		e.waitOn(ctx, t, who, what)
		return heldError{who: who, what: what}
	}
	repo, err := e.factoryRepo(t)
	if err != nil {
		return err
	}
	if p, pending, err := e.keptFirst(ctx, &t); err != nil || pending { // what a check kept is never reviewed past
		return err
	} else if p != nil {
		return e.stageFailed(ctx, t, needsYou{p.why, problemBecause(p)})
	}
	again := cy != nil
	if again { // a run again in its cycle: what a stopped run left goes back first, as at a round's end
		left, err := e.roundLeft(ctx, t, c, cy.HeadBefore, cy.N)
		if err != nil {
			return err
		}
		switch {
		case left.none(): // a go-on's look found the copy clean: the run again's own leftover is a new one
			if err := e.leftClean(t, *cy, round); err != nil {
				return err
			}
		case left.moved == "":
			if why, err := e.putBackRound(ctx, t, c, *cy, round, left); err != nil {
				return err
			} else if why != "" {
				return e.stageFailed(ctx, t, needsYou{why, becauseRoundLeft})
			}
		}
	}
	bh, err := e.branchHead(ctx, t, c, repo)
	switch {
	case err != nil:
		return err
	case bh.Problem != "":
		return e.stageFailed(ctx, t, needsYou{"the local review cannot start: " + bh.Problem, becauseCopyState})
	case t.HeadSHA != "" && bh.Head != t.HeadSHA: // the local review reviews a checked head only
		return e.headMoved(ctx, t, bh.Head)
	}
	lc := e.localCase(t, *w, c, bh, repo, roles, round)
	lc.Remerge = narrow
	release, ok := e.heavy(ctx, t, heavyReview)
	if !ok {
		return nil // the task waits "heavy: …"
	}
	var fx fixRound
	if !narrow && !second { // review_fix.go: a base merge's narrow round and a second opinion review as they do
		fx = fixRoundOf(e.d.Layout.FactoryTaskDir(t.ID), loop, bh.Head)
	}
	// The diff starts where the change starts on GitHub, never at the copy's
	// origin/<base>, whose remote the writer's pane can rewrite: read once
	// the round may start, so a pass that waits reads GitHub not at all.
	// After QA's fix, the round reviews the fix's range alone, from the head
	// the review passed, when its check finds it a fix's.
	base, fixed, err := e.baseAndFix(ctx, t, c, repo, fx, bh.Head, round)
	if err != nil {
		release()
		return err
	}
	lc.BaseSHA = base
	var scope roundScope
	if fixed != nil {
		lc.BaseSHA, lc.Body, scope = fixed.From, fixReviewBody(*fixed, lc.Body), fixed.scope()
	}
	if narrow { // made once the round may start: a pass that waits makes no repository of its own
		if lc.RemergeDiff, err = e.remergeDiff(ctx, t, c, lc.HeadSHA); err != nil {
			release()
			return err
		}
		scope = mergeScope
	}
	if cy == nil {
		begun, err := e.reg.BeginCycle(ctx, t.ID, bh.Head, skillHash(e.d.ReviewCandidate))
		if err != nil {
			release()
			return err
		}
		cy = &begun
	}
	// The untracked files the copy has before the cycle's first run, file by
	// file: what a round leaves beyond them is the round's (roundLeft), never
	// committed by the writer's `git add -A`. A run again in its cycle keeps
	// the cycle's listing, so nothing a stopped run left counts as the copy's.
	listing := filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), untrackedBeforeFile(cy.N))
	if _, err := os.Stat(listing); !again || err != nil {
		untracked, err := e.d.Git.UntrackedFiles(ctx, c.Path)
		if err == nil {
			err = writeJSON(listing, append([]string{}, untracked...))
		}
		if err != nil {
			release()
			return err
		}
	}
	judge := e.judgeOf(roles, so, second)
	if err := e.noteWithoutCodex(ctx, t, *cy, round, judge.name, withoutCodex); err != nil { // codex_cap.go
		release()
		return err
	}
	e.launchRound(ctx, t, *cy, lc, judge, scope, release)
	return nil
}

// untrackedBeforeFile is the listing of the copy's untracked files taken
// before cycle n's first run (gitx.UntrackedFiles: file by file; an older
// build's names a wholly untracked directory once, ending in /).
func untrackedBeforeFile(n int) string { return fmt.Sprintf("untracked-before-%d.json", n) }

// beforeListing is the listing taken before a cycle's first run
// (untrackedBeforeFile) as a set: its files, and the directories an older
// build's listing names (ending in /).
type beforeListing struct {
	files map[string]bool
	dirs  []string
}

// newBeforeListing is the listing paths as a set.
func newBeforeListing(paths []string) *beforeListing {
	b := &beforeListing{files: make(map[string]bool, len(paths))}
	for _, p := range paths {
		b.files[p] = true
		if strings.HasSuffix(p, "/") {
			b.dirs = append(b.dirs, p)
		}
	}
	return b
}

// names reports whether path p was in the copy before the round as an
// untracked file git did not ignore: listed, or under a directory listed.
func (b *beforeListing) names(p string) bool {
	return b.files[p] || slices.ContainsFunc(b.dirs, func(d string) bool { return strings.HasPrefix(p, d) })
}

// reviewWait is what a local round waits for before it starts, "" for
// nothing: a hold of the machine (mayLaunch), an agent or you at work in
// the task's copy, the factory's checks of the head, magnum's real rounds
// (Magnum.Busy: in flight and due, at its limit; its registry that cannot be read is a
// wait too, with why), and, when the round runs a Codex role, Codex at or
// past [usage] codex_soft, a role of a kind off a PR the task's work is tied
// to, its published PR or one of every task the stacks' links reach
// (taskRoundOff: roundOff over taskRefs; magnum's flag, the factory's mark
// on the PR's work, a marked task's, not the task's own mark alone, which
// its roles went by), or a Codex role while one of those flags, or the
// links on the way, cannot be read (the tick marks the task once they
// read, and the round runs without that kind), and magnum's review session
// that does not answer (reviewHerdrDown). who and what are the task's wait.
func (e *Engine) reviewWait(ctx context.Context, t registry.Task, roles []string) (who, what string, err error) {
	if who, what, ok := e.mayLaunch(); !ok {
		return who, what, nil
	}
	role, you, err := e.d.Runtime.AtWork(ctx, t)
	switch {
	case err != nil:
		return "", "", err
	case you:
		return waitAgent, "you're in a pane of " + cmp.Or(t.Copy, "the copy") + "; the local review waits until you leave it", nil
	case role != "":
		return waitAgent, "the " + role + " agent works in " + cmp.Or(t.Copy, "the copy") + "; the local review waits for its turn to end", nil
	}
	if e.checkRuns(t.ID) {
		return waitPrecheck, cmp.Or(e.checkNote(t.ID), waitPrecheck+": runs"), nil
	}
	if e.d.Magnum != nil {
		busy, why, err := e.d.Magnum.Busy(ctx)
		switch {
		case err != nil:
			return waitMagnum, textx.Clip(textx.FirstLine(scrub.Text(err.Error())), 300), nil
		case busy:
			return waitMagnum, why + "; the local review yields to it", nil
		case why != "" && e.magnumNotes[t.ID] != why:
			e.magnumNotes[t.ID] = why // said once: a due round of magnum's that never starts holds it no longer
			e.event(ctx, t.ID, "review", registry.PhaseInfo, why)
		}
	}
	if e.runsCodex(roles) {
		if what := e.codexSoft(ctx); what != "" {
			return waitUsage, what, nil
		}
	}
	if why := e.taskRoundOff(ctx, t, roles); why != "" { // codex_off.go: every PR the task's work is tied to, a linked task's too
		return waitReview, "the local review's round waits: " + why, nil
	}
	if what := e.reviewHerdrDown(ctx); what != "" {
		if e.cfg.ReviewPanes().BackendName() != terminal.BackendHerdr {
			return HoldPanes, what, nil // magnum's review panes off herdr: no herdr word
		}
		return HoldHerdr, what, nil
	}
	return "", "", nil
}

// reviewHerdrDown says that magnum's review panes, where a local round
// opens its panes (Deps.ReviewHerdrUp: config.Config.ReviewPanes, the
// review side's backend), do not answer ("" when they do, or nothing asks):
// the round waits for them, the last of its waits, and a round that ended
// while they were down runs again (decideRound), never ending its cycle
// unavailable for it. On herdr, while no herdr server runs in their session
// (herdr.NoServer), ReviewReveal opens it, at most every herdrRevealGap, as
// the factory opens its own session; one that runs but does not answer
// keeps its client, which an open would only bring to the front. Your own
// session the factory never opens: it says the command. Off herdr the words
// name their place and no herdr, and a server that does not run is
// magnum's own, which `magnum panes up` starts: the factory starts none.
// The panes are pinged once a tick (reviewPing), as checkHerdr pings the
// factory's: the tasks that wait on them, and their rounds' ends, read that
// answer, so a server that hangs costs the loop one ping's timeout a tick.
func (e *Engine) reviewHerdrDown(ctx context.Context) string {
	if e.d.ReviewHerdrUp == nil {
		return ""
	}
	if e.ticks == 0 || e.reviewPing.tick != e.ticks {
		e.reviewPing.tick, e.reviewPing.err = e.ticks, e.d.ReviewHerdrUp(ctx)
	}
	err := e.reviewPing.err
	if err == nil {
		return ""
	}
	if rp := e.cfg.ReviewPanes(); rp.BackendName() != terminal.BackendHerdr {
		if !paneServerDown(err) {
			return fmt.Sprintf("magnum's review panes (%s) do not answer; the local review waits for them", rp.Where())
		}
		return fmt.Sprintf("no server runs in magnum's review panes (%s); the local review waits for them: start it (`%s`)",
			rp.Where(), startCommand(rp))
	}
	name := e.cfg.ReviewHerdr().Name
	start := "herdr"
	if name != "default" {
		start += " --session " + name
	}
	if !herdr.NoServer(err) {
		return fmt.Sprintf("magnum's review session %s does not answer; the local review waits for it", name)
	}
	what := fmt.Sprintf("no herdr server runs in magnum's review session %s; the local review waits for it", name)
	if e.d.ReviewReveal == nil {
		return what + ": start it (`" + start + "`)"
	}
	if now := e.now(); e.reviewRevealed.IsZero() || now.Sub(e.reviewRevealed) >= herdrRevealGap {
		e.reviewRevealed = now
		phase, text := registry.PhaseInfo, "herdr: opened `"+start+"` for the local review"
		if rerr := e.d.ReviewReveal(ctx); rerr != nil {
			phase, text = registry.PhaseFail, text+": "+rerr.Error()
		}
		e.event(ctx, 0, "hold", phase, text)
	}
	return what + " (the factory opens `" + start + "` at most twice an hour)"
}

// runsCodex reports whether a round of roles runs a Codex role.
func (e *Engine) runsCodex(roles []string) bool {
	return slices.ContainsFunc(roles, func(name string) bool {
		r, ok := e.cfg.RoleByNameOrAlias(nil, name)
		return ok && r.AgentKind() == config.KindCodex
	})
}

// codexSoft says that Codex is at or past [usage] codex_soft, and names the
// command that overrules a stale reading; "" when it is not, the cap is off,
// no gauge reads (the round's own health checks stop at a limit then) or
// you overruled the reading (e.overrule: `magnum resume --tool codex`, until
// Codex reports again).
func (e *Engine) codexSoft(ctx context.Context) string {
	u := e.cfg.Usage
	if u.CodexSoft <= 0 && u.CodexHard <= 0 {
		return ""
	}
	snap, err := e.codexUsage(ctx)
	if err != nil || usage.Decide(snap, u.CodexSoft, u.CodexHard) == usage.OK || e.overrule.Covers(ctx, snap) {
		return ""
	}
	return fmt.Sprintf("codex at %.0f%%, at or past [usage] codex_soft %.0f%%: the local review yields to magnum's reviews; %s",
		snap.Used(), u.CodexSoft, runtime.CodexOverruleRemedy)
}

// codexUsage reads Codex's budget now: Deps.Usage, else usage.Codex of
// [usage] codex_home. The local review's wait (codexSoft) and a stage's
// yield (codexYield) read it so.
func (e *Engine) codexUsage(ctx context.Context) (usage.Snapshot, error) {
	read := e.d.Usage
	if read == nil {
		home := e.cfg.Usage.CodexHome
		read = func(ctx context.Context, now time.Time) (usage.Snapshot, error) { return usage.Codex(ctx, home, now) }
	}
	return read(ctx, e.now())
}

// readOverrule reads your overrule of Codex's reading in magnum's registry
// (Magnum.CodexOverrule), the mark e.overrule judges Codex's reading by;
// zero without a Magnum.
func (e *Engine) readOverrule(ctx context.Context) (time.Time, error) {
	if e.d.Magnum == nil {
		return time.Time{}, nil
	}
	return e.d.Magnum.CodexOverrule(ctx)
}

// reviewRoles are the roles round `round` of task t's local review runs:
// the watch's review roles, without [factory.local_review] later_without
// after round 1. On a task Codex never works on again, no Codex role runs,
// and magnum's judge_fallback takes the Codex judge's place; in a second
// opinion (second), the fallback takes it too, and the Codex reviewers
// stay. A Codex-never task's judge that cannot be replaced so is a
// needsYou. The filter is the one a fix cycle's local round runs too
// (localRoles, codex_off.go); the task's mark is set from its PR's Codex
// flag as well (codexPass).
func (e *Engine) reviewRoles(t registry.Task, w *config.Watch, round int, second bool) ([]string, error) {
	var off []string
	if t.CodexNever {
		off = []string{config.KindCodex}
	}
	out, gone := e.localRoles(w, round, off, second)
	if gone != "" {
		return nil, needsYou{"Codex never works on " + TaskKey(t) + " again and the review's judge " + gone +
			" runs on Codex: set [pipeline] judge_fallback (or the watch's) to a judge of another kind", becauseSetup}
	}
	return out, nil
}

// otherJudge is the watch w's judge_fallback when it is an agent of a kind
// not in avoid (otherJudgeOf, codex_off.go): the judge that takes the place
// of a judge of such a kind (Codex's, for a second opinion).
func (e *Engine) otherJudge(w *config.Watch, avoid ...string) (config.Role, bool) {
	return otherJudgeOf(e.cfg, w, avoid...)
}

// roundJudge is the judge of a local round as its events and its wait name
// it: its role and agent kind, and for a second opinion the judge it takes
// the place of, with its kind.
type roundJudge struct {
	name, kind, replaces, replacesKind string
}

// judgeOf is the judge among roles, a round's, in its place of so's judge
// when second.
func (e *Engine) judgeOf(roles []string, so secondOpinion, second bool) roundJudge {
	var j roundJudge
	for _, name := range roles {
		if r, ok := e.cfg.RoleByNameOrAlias(nil, name); ok && r.Judge {
			j.name, j.kind = r.Name, cmp.Or(r.AgentKind(), "shell")
			break
		}
	}
	if second && j.name != "" && j.name != so.Replaces {
		j.replaces, j.replacesKind = so.Replaces, so.ReplacesKind
	}
	return j
}

// begin is the end of the round's begin event: "; judge <role> (<kind>)",
// and for a second opinion the judge it takes the place of; "" without a
// judge. factoryread reads the roles before it, the stats the judge.
func (j roundJudge) begin() string {
	if j.name == "" {
		return ""
	}
	s := fmt.Sprintf("; judge %s (%s)", j.name, j.kind)
	if j.replaces != "" {
		s += fmt.Sprintf(", a second opinion in place of %s (%s)", j.replaces, j.replacesKind)
	}
	return s
}

// wait is the end of the task's wait while a second opinion runs (" (a
// second opinion: <role>, on <kind>, in place of <judge>)"), "" for
// another round.
func (j roundJudge) wait() string {
	if j.replaces == "" {
		return ""
	}
	return fmt.Sprintf(" (a second opinion: %s, on %s, in place of %s)", j.name, j.kind, j.replaces)
}

// localCase is round `round` of task t's change in copy c: the branch's
// head and its base (bh; startRound puts the base on GitHub in its place,
// roundBase), the title the PR will have (prTitle: the issue key
// laid out by the repository's title_format), the plan as the body
// (report.md: the factory's own guess, which the judge's skill reads as no
// person's intent), the ticket (ticket.md, else the operator's request), the
// operator's answers to the factory's questions (answers.md, "" when it has
// none), the watch, the round's roles and the copy's environment, the one
// the factory's agents get in it (its panes use the copy's databases).
func (e *Engine) localCase(t registry.Task, w config.Watch, c Copy, bh branchHead, repo config.FactoryRepo, roles []string, round int) evalrun.LocalCase {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return ""
		}
		return string(b)
	}
	return evalrun.LocalCase{Checkout: c.Path, BaseSHA: bh.Base, HeadSHA: bh.Head, Branch: t.Branch, Title: prTitle(t, repo.TitleFormat), Body: read(reportFile),
		TicketMD: cmp.Or(read(ticketFile), read("prompt.md")), AnswersMD: read(answersFile), Watch: w, Roles: roles, Round: round, TaskID: t.ID, Repo: t.Repo, Base: baseOf(repo),
		Env: maps.Clone(c.Env), PR: t.PRNumber, Sessions: e.workSessionsOf(t.ID, 0)}
}

// launchRound runs local round lc of cycle cy off the loop, holding the
// heavy slot (release frees it), on the engine's context and within
// roundCap, while the task waits saying the round runs (and, for a second
// opinion, with which judge: judge; for a round short of the whole change,
// what it reviews: scope) and the record of the work a restart would cut
// names it; its begin event names its roles, its judge and its scope. Its
// result goes to the task's directory as local-review-<n>.json, however it
// ended: a round over its cap as a timeout, one that could not run as an
// error, a panic too. A drain, or the factory stopping it (sweepRounds),
// writes nothing: the round runs again in its cycle; so does a round that
// its last check before its panes start refuses (roundOff over taskRefs,
// read on the loop: a role of a kind off a PR the task's work is tied to,
// its own or a linked task's, or a Codex role while one cannot be read).
func (e *Engine) launchRound(ctx context.Context, t registry.Task, cy registry.Cycle, lc evalrun.LocalCase, judge roundJudge, scope roundScope,
	release func()) {
	rctx, cancel := context.WithTimeout(e.bgCtx, e.roundCap)
	r := &localRound{cycle: cy.ID, n: cy.N, round: lc.Round, done: make(chan struct{}), cancel: cancel, roles: lc.Roles}
	e.reviewMu.Lock()
	e.reviews[t.ID] = r
	e.reviewMu.Unlock()
	endWork := e.beginWork(WorkRound, t.ID, fmt.Sprintf("local review round %d of %s", lc.Round, TaskKey(t)))
	e.waitOn(ctx, t, waitReview, fmt.Sprintf("round %d of the local review runs%s%s", lc.Round, judge.wait(), scope.wait))
	e.event(ctx, t.ID, "review", registry.PhaseBegin, fmt.Sprintf("round %d (cycle %d) at %s: %s%s%s", lc.Round, cy.N, short(lc.HeadSHA),
		strings.Join(lc.Roles, ", "), judge.begin(), scope.begin))
	path := filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), reviewRoundFile(cy.N))
	refs, marked, refsErr := e.taskRefs(ctx, t) // codex_off.go: read on the loop; their flags are read again right before the panes start
	e.bg.Go(func() {
		defer endWork()
		defer close(r.done)
		defer cancel()
		defer release()
		// codex_off.go: the last check before its panes start, whatever chose its roles: a round of a real PR, or of a
		// task linked to one, runs no role of a kind off the PR's work, nor of Codex while that cannot be read or a
		// linked task is marked never for Codex; it writes nothing and runs again
		why := e.roundOff(rctx, lc.Repo, lc.PR, lc.Roles)
		switch {
		case why != "":
		case refsErr != nil && e.runsCodex(lc.Roles):
			why = refsUnread(t, refsErr)
		default:
			why = cmp.Or(e.markedRoundOff(TaskKey(t), marked, lc.Roles), e.refsOff(rctx, refs, lc.Roles))
		}
		if why != "" {
			r.drained = true
			e.event(context.Background(), t.ID, "review", registry.PhaseFail, fmt.Sprintf("round %d (cycle %d) does not start: %s; it runs again "+
				"once it may", lc.Round, cy.N, why))
			return
		}
		var res evalrun.LocalResult
		var err error
		func() {
			defer func() {
				if p := recover(); p != nil {
					e.log.Error("panic in a local review round; the daemon goes on", "task", t.ID, "panic", fmt.Sprint(p),
						"stack", execx.Redact(string(debug.Stack())))
					res, err = evalrun.LocalResult{}, fmt.Errorf("the round panicked: %v", p)
				}
			}()
			res, err = e.d.Review.Round(rctx, lc)
		}()
		bg := context.Background()
		e.tidyLocalReport(bg, t.ID, res.ReportDir) // scratch.go: the round ended, its agents released
		switch {
		case (e.bgCtx.Err() != nil || r.stopped.Load()) && !resultStands(res):
			r.drained = true
			e.event(bg, t.ID, "review", registry.PhaseFail, fmt.Sprintf("round %d (cycle %d) stopped before its end: it runs again", lc.Round, cy.N))
			return
		case resultStands(res):
		case rctx.Err() != nil && (err != nil || res.Outcome == "" || res.Outcome == pipeline.OutcomeStopped):
			res = evalrun.LocalResult{Outcome: pipeline.OutcomeTimeout, Error: "over its cap of " + e.roundCap.String()}
		case err != nil:
			res = evalrun.LocalResult{Outcome: pipeline.OutcomeError, Error: err.Error()}
			if ce, ok := errors.AsType[*evalrun.ConfigError](err); ok {
				res.ConfigKey = ce.Key // running it again changes nothing
			}
		}
		res.Round = lc.Round
		b, merr := json.MarshalIndent(res, "", "  ")
		if merr == nil {
			merr = fsx.WriteFileAtomic(path, append(b, '\n'), 0o600)
		}
		if merr != nil {
			r.err = fmt.Errorf("record round %d of the local review: %w", lc.Round, merr)
			e.event(bg, t.ID, "review", registry.PhaseFail, r.err.Error())
			return
		}
		text := fmt.Sprintf("round %d (cycle %d) ended %s", lc.Round, cy.N, res.Outcome)
		if res.Error != "" {
			text += ": " + roundError(res.Error)
		}
		e.event(bg, t.ID, "review", registry.PhaseOK, text)
	})
}

// goOnCycle goes on with open cycle cy, round `round` of the loop: its
// round while it runs (the task's wait says so), then its result as the
// round left it (local-review-<n>.json; none, after a restart or a round
// set aside, runs the round again in the cycle), read once (decideRound) and
// then its fix (fixPhase).
func (e *Engine) goOnCycle(ctx context.Context, t registry.Task, st config.FactoryStage, c Copy, cy registry.Cycle, loop []registry.Cycle) (bool, error) {
	round := len(loop)
	if r := e.roundOf(t.ID); r != nil {
		if r.cycle == cy.ID && !r.ended() {
			return false, nil
		}
		e.forgetRound(t.ID, r)
		if r.cycle == cy.ID && r.err != nil {
			return false, r.err // its result was lost: the round runs again on the next pass
		}
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	res, ok, err := readRoundResult(dir, cy.N)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, e.startRound(ctx, t, c, &cy, loop, round)
	}
	if t.WaitsWho == waitReview {
		e.waitOn(ctx, t, "", "")
		t.WaitsWho, t.WaitsWhat = "", ""
	}
	if rf, ok, err := readReviewFile(dir, cy.N); err != nil {
		return false, err
	} else if ok {
		return e.fixPhase(ctx, t, st, cy, rf)
	}
	// What the round left in the copy is never the writer's, nor read past:
	// the round's roles work in the copy, and its result is read only on a
	// copy as the round found it. The factory saves it and puts it back by
	// itself only with no doubt that it is the round's alone; any doubt (the
	// copy off the reviewed head, a turn in flight, you in a pane or at work
	// since the round began, a runtime that cannot tell), and a save or a
	// put-back that fails, saves it and asks you to put the copy back
	// yourself and go on, or to drop the task (putBackRound).
	if p, pending, err := e.keptFirst(ctx, &t); err != nil || pending {
		return false, err
	} else if p != nil {
		return false, e.stageFailed(ctx, t, needsYou{p.why, problemBecause(p)})
	}
	left, err := e.roundLeft(ctx, t, c, cy.HeadBefore, cy.N)
	if err != nil {
		return false, err
	}
	if !left.none() {
		why, err := e.putBackRound(ctx, t, c, cy, round, left)
		if err != nil {
			return false, err
		}
		if why != "" {
			return false, e.stageFailed(ctx, t, needsYou{why, becauseRoundLeft})
		}
	} else if err := e.leftClean(t, cy, round); err != nil { // a go-on's look found the copy clean
		return false, err
	}
	return e.decideRound(ctx, t, st, c, cy, loop, res)
}

// roundLeft is what a round left in task t's copy c that keeps its result
// from being read (roundLeftovers): tracked changes, the copy off the
// task's branch or the branch at another head than head, the one the round
// reviewed, and untracked files, one by one, that the listing taken before
// cycle n (untrackedBeforeFile) does not have and that are no tracked
// change's path (a file the round took out of the index goes back as
// tracked: unindexed), which the writer's `git add -A` would commit. A
// tracked change of a path HEAD lacks (the round staged it) or that the
// listing names may be a file of yours, ignored or not (unstage): only its
// index goes back. Files are compared, never git status's entries, which
// group a directory's files once and not once the round stages one of them.
// Nothing of it is removed here.
func (e *Engine) roundLeft(ctx context.Context, t registry.Task, c Copy, head string, n int) (roundLeftovers, error) {
	var left roundLeftovers
	git := e.d.Git
	entries, err := git.StatusPaths(ctx, c.Path)
	if err != nil {
		return left, err
	}
	headLacks, keep := map[string]bool{}, map[string]bool{}
	for _, en := range entries {
		if en.Untracked() {
			continue
		}
		left.tracked = append(left.tracked, en.Path)
		// A path the index got since HEAD (added, intent to add, a rename's
		// or a copy's new name): it may be a file of yours the round staged.
		// When the work tree changed or deleted it since, the index holds the
		// only copy of what was staged: it stays staged.
		if strings.ContainsRune("ARC", rune(en.X)) || strings.ContainsRune("ARC", rune(en.Y)) {
			headLacks[en.Path] = true
			keep[en.Path] = strings.ContainsRune("MTD", rune(en.Y))
		}
		// A path HEAD has that the round staged and then changed or deleted
		// again (MM, MD): the index holds a version no diff of the work tree
		// saves, so it stays staged too, and the look after the put-back
		// asks you.
		if en.X == 'M' && strings.ContainsRune("MTD", rune(en.Y)) {
			keep[en.Path] = true
		}
	}
	slices.Sort(left.tracked)
	left.tracked = slices.Compact(left.tracked)
	left.keepStaged = slices.DeleteFunc(slices.Clone(left.tracked), func(p string) bool { return !keep[p] })
	cur, err := git.CurrentBranch(ctx, c.Path)
	if err != nil {
		return left, err
	}
	if cur != t.Branch {
		left.moved = fmt.Sprintf("the copy on %s, not on %s", cmpJoin(nonEmpty(cur), "a detached HEAD"), t.Branch)
	} else {
		now, err := git.RevParse(ctx, c.Path, "HEAD")
		if err != nil {
			return left, err
		}
		if now != head {
			left.moved = fmt.Sprintf("%s at %s, not at %s, which it reviewed", t.Branch, short(now), short(head))
		}
	}
	// Without a listing (a round an older build began) or with one that does
	// not parse, nothing tells new files from yours: none is new, and every
	// file the round staged goes back out of the index only.
	var listed []string
	b, err := os.ReadFile(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), untrackedBeforeFile(n)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return left, err
	}
	if known := err == nil && json.Unmarshal(b, &listed) == nil; !known {
		left.unstage = slices.DeleteFunc(slices.Clone(left.tracked), func(p string) bool { return !headLacks[p] })
		return left, nil
	}
	left.before = newBeforeListing(listed)
	untracked, err := git.UntrackedFiles(ctx, c.Path)
	if err != nil {
		return left, err
	}
	inTree := make(map[string]bool, len(untracked))
	for _, p := range untracked {
		inTree[p] = true
	}
	for _, p := range left.tracked {
		switch {
		case headLacks[p] || left.before.names(p): // HEAD lacks it: only the index goes back
			left.unstage = append(left.unstage, p)
		case inTree[p]: // out of the index, still in the work tree
			left.unindexed = append(left.unindexed, p)
		}
	}
	tracked := make(map[string]bool, len(left.tracked))
	for _, p := range left.tracked {
		tracked[p] = true
	}
	left.added = slices.DeleteFunc(untracked, func(p string) bool { return left.before.names(p) || tracked[p] })
	return left, nil
}

// readRoundResult reads the result round n left in dir; ok is false when
// there is none. One that does not parse is set aside, so the round runs
// again.
func readRoundResult(dir string, n int) (evalrun.LocalResult, bool, error) {
	path := filepath.Join(dir, reviewRoundFile(n))
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return evalrun.LocalResult{}, false, nil
	}
	if err != nil {
		return evalrun.LocalResult{}, false, err
	}
	var res evalrun.LocalResult
	if err := json.Unmarshal(b, &res); err != nil {
		if err := setAside(dir, n, "unread"); err != nil {
			return res, false, err
		}
		return res, false, nil
	}
	return res, true, nil
}

// readReviewFile reads review-<n>.json in dir; ok is false when there is
// none.
func readReviewFile(dir string, n int) (ReviewFile, bool, error) {
	var rf ReviewFile
	b, err := os.ReadFile(filepath.Join(dir, reviewFile(n)))
	if errors.Is(err, fs.ErrNotExist) {
		return rf, false, nil
	}
	if err != nil {
		return rf, false, err
	}
	if err := json.Unmarshal(b, &rf); err != nil {
		return rf, false, fmt.Errorf("%s: %w", reviewFile(n), err)
	}
	return rf, true, nil
}

// setAside keeps round n's result in dir under another name
// (local-review-<n>-<why>-<k>.json), so the round runs again in its cycle.
func setAside(dir string, n int, why string) error {
	for k := 1; ; k++ {
		to := filepath.Join(dir, fmt.Sprintf("local-review-%d-%s-%d.json", n, why, k))
		if fsx.Exists(to) {
			continue
		}
		return os.Rename(filepath.Join(dir, reviewRoundFile(n)), to)
	}
}

// roundTries counts round n's results set aside, for why, to run it again:
// "retry" a round that did not finish (an error, a timeout), "missing" one
// that went without a reviewer's report. Each cause has its one run again.
func roundTries(dir string, n int, why string) int {
	names, _ := filepath.Glob(filepath.Join(dir, fmt.Sprintf("local-review-%d-%s-*.json", n, why)))
	return len(names)
}

// decideRound reads cycle cy's round, round `round` of the loop (res):
//   - a Codex refusal marks the task Codex-never for good, and the round
//     runs again without Codex (reviewRoles), never on it;
//   - a round that could not run for a fault of the configuration (no gh
//     identity: res.ConfigKey) ends its cycle unavailable at once, and the
//     task needs you naming the key: running it again changes nothing;
//   - a round that did not finish, or went without a reviewer's report,
//     while magnum's review session does not answer runs again once it
//     does (reviewHerdrDown), never unavailable for it;
//   - a round that did not finish (Blocks: unavailable) runs once more when
//     it ended in an error or a timeout, then ends its cycle unavailable,
//     and the task needs you with why: never read as clean;
//   - a clean round that went without a reviewer's report runs once more,
//     and a second one without it ends its cycle unavailable (review
//     unavailable, no report from the reviewers): what they would have
//     found is unknown;
//   - else its findings are recorded (seeFindings) and what blocks decides:
//     nothing (or only findings the writer declined with their risk) ends
//     the loop clean, unless the task's second opinion runs first
//     (decideSecond), only doubts on an oscillation (the stage passes for
//     both, with the summary for the ready card), anything else at or past
//     the task's [factory.local_review] max_rounds-th round starts no other
//     (endAtRound: a safe stop passes the stage with its findings left for
//     the ready card, any other needs you), and at the cap
//     (cycles rounds besides the second opinion) stops the loop (capStops:
//     a safe stop goes on by itself, any other needs you with its
//     findings) unless the loop converges (extraRound), and before it the
//     writer gets the findings (fixPhase), the product questions among
//     them asked first.
func (e *Engine) decideRound(ctx context.Context, t registry.Task, st config.FactoryStage, c Copy, cy registry.Cycle, loop []registry.Cycle,
	res evalrun.LocalResult) (bool, error) {
	round := len(loop)
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	blocks, unavailable, why := Blocks(res)
	if done, err := e.roundUndecided(ctx, t, cy, res, round, dir, blocks, unavailable, why); done || err != nil {
		return false, err
	}
	rr, err := e.readRound(ctx, t, cy, res, blocks, why)
	if err != nil {
		return false, err
	}
	live, questions, doubts, leftovers := rr.live, rr.questions, rr.doubts, rr.leftovers
	sum := roundSummary(dir, cy, loop, rr)
	end, recorded, ending := e.endBy(dir, cy)
	switch {
	case !rr.blocks || len(live)+len(questions)+len(doubts) == 0:
		// A finding posted at a blocking priority that the counts left out
		// (the judge disagreeing with itself) is no blocker, but stays told;
		// a doubt is told among the doubts, once.
		sum.Exit, sum.Leftovers = registry.ExitClean, slices.Concat(leftovers, live, questions)
		return e.endClean(ctx, t, c, cy, loop, sum)
	case len(live)+len(questions) == 0:
		sum.Exit = registry.ExitOscillation
		return e.endLoop(ctx, t, cy, withSecond(dir, loop, sum))
	case rr.heldByLeft && e.atCap(dir, loop, round) && len(questions)+len(doubts) == 0 &&
		!slices.ContainsFunc(live, func(i ReviewItem) bool { return blockingSeverity(i.Severity) }):
		// The last round blocks only through left_blocks: the writer had the
		// earlier rounds for the P3s, and parking the task on you for the
		// last round's would never end (a fresh loop finds more). They stay
		// for the card, and its w sends them.
		e.event(ctx, t.ID, "review", registry.PhaseInfo, fmt.Sprintf("round %d (cycle %d) is the last and leaves %s only because left_blocks "+
			"makes them block: the loop ends clean, they stay for the card and its w", round, cy.N, plural(len(live), "P3 finding")))
		sum.Exit, sum.Leftovers = registry.ExitClean, slices.Concat(leftovers, live, questions)
		return e.endClean(ctx, t, c, cy, loop, sum)
	case ending:
		return e.endAtRound(ctx, t, st, cy, loop, res, rr, sum, end, recorded)
	case e.atCap(dir, loop, round):
		next, extra, ok := e.extraRound(dir, loop, round, res, len(live)+len(questions))
		if !ok {
			return false, e.capStops(ctx, t, st, cy, loop, res, rr, sum)
		}
		e.event(ctx, t.ID, "review", registry.PhaseInfo, fmt.Sprintf("round %d (cycle %d) is at the cap, and the loop converges (%s, no P0 or P1, "+
			"verdict %s): it goes on, extra round %d of %d", round, cy.N, plural(len(live)+len(questions), "blocking finding"), res.Verdict, next, extra))
	}
	if len(questions) > 0 {
		if err := e.askFindings(ctx, t, st, questions, round, cy.N); err != nil {
			return false, err
		}
	}
	rf, err := e.writeReview(ctx, t, st, cy, slices.Concat(live, questions))
	if err != nil {
		return false, err
	}
	e.event(ctx, t.ID, "review", registry.PhaseInfo, fmt.Sprintf("round %d (cycle %d) blocks: %s for the writer (%s)%s", round, cy.N,
		plural(len(live), "finding"), reviewFile(cy.N), map[bool]string{true: fmt.Sprintf(", %s for you first", plural(len(questions), "question")), false: ""}[len(questions) > 0]))
	return e.fixPhase(ctx, t, st, cy, rf)
}

// roundSummary is the summary of loop (in task directory dir) as the round
// of its last cycle cy left it (its findings rr): its rounds, the head that
// round reviewed, its leftovers and doubts, the reviewers a round went
// without, and every finding the writer declined with its risk, whichever
// round raised it (review-declined.json): the ready card and the PR body's
// "Known" name them.
func roundSummary(dir string, cy registry.Cycle, loop []registry.Cycle, rr roundRead) ReviewSummary {
	all := slices.SortedFunc(maps.Values(readDeclined(dir)), func(a, b ReviewItem) int { return strings.Compare(a.Fingerprint, b.Fingerprint) })
	return ReviewSummary{Rounds: len(loop), Head: cy.HeadBefore, Leftovers: rr.leftovers, Declined: all, Doubts: rr.doubts, Missing: loopMissing(dir, loop)}
}

// roundRead is a round's findings as decideRound reads them: sorted by
// what they do to its loop (roundItems), and whether the round blocks
// (blocks, Blocks' or through left_blocks alone: heldByLeft).
type roundRead struct {
	roundItems
	blocks, heldByLeft bool
}

// readRound reads the findings of cycle cy's round, result res (blocks and
// why are Blocks(res)): it records them (seeFindings) and sorts them
// (sortRound) with your answers; a P3 defect left_blocks makes block blocks
// the round, and a verdict that blocks with no P0 to P2 among them hands the
// writer what the judge flagged (the review's verdict itself when it flagged
// nothing).
func (e *Engine) readRound(ctx context.Context, t registry.Task, cy registry.Cycle, res evalrun.LocalResult, blocks bool, why string) (roundRead, error) {
	seen, err := e.seeFindings(ctx, cy, res)
	if err != nil {
		return roundRead{}, err
	}
	rr := roundRead{blocks: blocks}
	if !blocks && slices.ContainsFunc(seen, func(s seenFinding) bool { return e.blocksLoop(s.f) && !blockingSeverity(s.f.Severity) }) {
		rr.blocks, rr.heldByLeft = true, true // the round blocks only because left_blocks makes its P3 defects block
	}
	answered, err := e.answeredQuestions(ctx, t)
	if err != nil {
		return roundRead{}, err
	}
	rr.roundItems = e.sortRound(seen, answered)
	if rr.blocks && len(rr.live)+len(rr.questions)+len(rr.doubts)+len(rr.rebutted) == 0 && (rr.decided == 0 || res.Verdict == store.VerdictBlocking) {
		// The judge's verdict blocks with no P0 to P2 among the findings:
		// the writer gets what it flagged. A round whose blocking findings
		// are product questions you decided blocks no more: you kept them.
		for _, s := range seen {
			if !s.f.Simplification {
				rr.live = append(rr.live, s.item)
			}
		}
		if len(rr.live) == 0 {
			rr.live = append(rr.live, ReviewItem{ID: "F1", Fingerprint: "verdict", Title: "the review's verdict is blocking", Body: why})
		}
		rr.leftovers = slices.DeleteFunc(rr.leftovers, func(i ReviewItem) bool {
			return slices.ContainsFunc(rr.live, func(l ReviewItem) bool { return l.ID == i.ID })
		})
	}
	return rr, nil
}

// writeReview writes review-<n>.json of cycle cy in task t's directory: the
// findings items for the writer, at the head the round reviewed, with the
// attempts of review stage st so far (its fix turn is the next).
func (e *Engine) writeReview(ctx context.Context, t registry.Task, st config.FactoryStage, cy registry.Cycle, items []ReviewItem) (ReviewFile, error) {
	n, err := e.attemptsOf(ctx, t, st)
	if err != nil {
		return ReviewFile{}, err
	}
	rf := ReviewFile{Round: cy.N, Head: cy.HeadBefore, AttemptsBefore: n, Findings: items}
	return rf, writeJSON(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), reviewFile(cy.N)), rf)
}

// roundUndecided takes the steps of decideRound for round (in task
// directory dir) of cycle cy that end before its findings are read: a
// refusal that cannot be read (you; on a task marked never for Codex, the
// round runs once more without it), a Codex refusal, a fault of the
// configuration, magnum's review session
// gone, a round that did not finish, and one without a reviewer's report
// (blocks, unavailable and why are Blocks(res)). done is true when it took
// one: the round runs again, or the task needs you (err from stopForYou).
func (e *Engine) roundUndecided(ctx context.Context, t registry.Task, cy registry.Cycle, res evalrun.LocalResult, round int, dir string,
	blocks, unavailable bool, why string) (done bool, err error) {
	again := func(why, said string) (bool, error) {
		if err := setAside(dir, cy.N, why); err != nil {
			return true, err
		}
		e.event(ctx, t.ID, "review", registry.PhaseInfo, fmt.Sprintf("round %d (cycle %d) %s: it runs once more", round, cy.N, said))
		return true, nil
	}
	if res.RefusalUnknown != "" {
		if cur, err := e.reg.TaskByID(ctx, t.ID); err == nil && cur.CodexNever {
			// The T6 fix-2 review's P3-6: Codex never works on the task
			// again (the mark that cancelled the round, or an earlier one),
			// so the round runs once more without it, as a refused round.
			return again("refused", "ended with whether Codex refused it unknown, and Codex never works on "+TaskKey(t)+" again")
		}
		// Whether Codex refused it cannot be read: never clean, and never
		// run again on Codex by itself (fail closed).
		return true, e.stopForYou(ctx, t, cy, registry.ExitUnavailable, refusalUnknownWhy(fmt.Sprintf("round %d of the local review", round), res),
			becauseReviewUnfinished)
	}
	if res.Outcome == pipeline.OutcomeRefused && res.Refused == config.KindCodex {
		if err := e.markCodexNever(ctx, t, fmt.Sprintf("Codex refused round %d of the local review", round)); err != nil {
			return true, err
		}
		_ = e.askTaskFlags(ctx, t, res.RefusedRole, res.RefusedRun, cy.HeadBefore) // codex_off.go: once per task and PR; a failure is said in its event
		return again("refused", "was refused by Codex; Codex never works on "+TaskKey(t)+" again")
	}
	switch {
	case unavailable && res.ConfigKey != "":
		// A configuration fault: running it again changes nothing.
		return true, e.stopForYou(ctx, t, cy, registry.ExitUnavailable, why+": "+roundError(res.Error), becauseReviewCannotRun)
	case (unavailable || (!blocks && len(res.Missing) > 0)) && e.reviewHerdrDown(ctx) != "":
		// magnum's review session went away under the round: it runs
		// again once the session answers (reviewWait), never unavailable
		// for that.
		if rp := e.cfg.ReviewPanes(); rp.BackendName() != terminal.BackendHerdr {
			return again("herdr", "did not finish while magnum's review panes ("+rp.Where()+") did not answer")
		}
		return again("herdr", "did not finish while magnum's review session did not answer")
	case unavailable && roundTries(dir, cy.N, "retry") == 0 && (res.Outcome == pipeline.OutcomeError || res.Outcome == pipeline.OutcomeTimeout):
		return again("retry", "ended "+res.Outcome)
	case unavailable:
		if res.Error != "" {
			why += ": " + roundError(res.Error)
		}
		return true, e.stopForYou(ctx, t, cy, registry.ExitUnavailable, why, becauseReviewUnfinished)
	case !blocks && len(res.Missing) > 0 && roundTries(dir, cy.N, "missing") == 0:
		return again("missing", "went without "+strings.Join(res.Missing, ", ")+"'s report")
	case !blocks && len(res.Missing) > 0:
		// A second round without it: what it would have found is unknown,
		// so the review did not finish (Review Focus 1).
		return true, e.stopForYou(ctx, t, cy, registry.ExitUnavailable, "review unavailable (no report from "+strings.Join(res.Missing, ", ")+")",
			becauseReviewNoReport)
	}
	return false, nil
}

// roundItems are a round's findings by what they do to its loop: live ones
// go to the writer, questions to you first, doubts (a finding reopened
// twice) and rebutted or waived ones are told, leftovers do not block.
// decided counts the product questions among the leftovers that you
// answered otherwise than "change it": they blocked, and you decided them.
type roundItems struct {
	live, questions, doubts, rebutted, leftovers []ReviewItem
	decided                                      int
}

// sortRound sorts the findings a round saw (seen) by what they do to its
// loop, with your answers to the product questions (answered, by
// QuestionKey): a question you answered "change it" that the round finds
// still goes to the writer, one you answered otherwise is kept as a
// leftover.
func (e *Engine) sortRound(seen []seenFinding, answered map[string]string) roundItems {
	var r roundItems
	for _, s := range seen {
		item := s.item
		switch {
		case !e.blocksLoop(s.f):
			r.leftovers = append(r.leftovers, item)
		case s.reg.Outcome == registry.FindingRebutted || s.reg.Outcome == registry.FindingWaived:
			r.rebutted = append(r.rebutted, item)
		case s.f.Question && strings.EqualFold(strings.TrimSpace(answered[QuestionKey(item.Title)]), changeIt):
			r.live = append(r.live, item) // you said change it, and the round finds it still: the writer did not
		case s.f.Question && answered[QuestionKey(item.Title)] != "":
			r.leftovers = append(r.leftovers, item) // you decided it: keep it
			r.decided++
		case s.f.Question:
			r.questions = append(r.questions, item)
		case s.reg.Reopened >= 2:
			r.doubts = append(r.doubts, item)
		default:
			r.live = append(r.live, item)
		}
	}
	return r
}

// roundError is a round's own error as you read it: its first line,
// redacted and clipped.
func roundError(s string) string {
	return textx.Clip(textx.FirstLine(scrub.Text(s)), 240)
}

// resultStands reports whether local round result res stands however the
// round ended, the daemon's stop or the factory's own included, where a
// drained round's result is dropped and the round runs again: a refusal
// (its kind never works on the PR again) and a refusal that cannot be read
// (RefusalUnknown: the work stops for you), either of which a round run
// again, in a registry of its own, would lose (DECISIONS "A late refusal of
// a local round wins over its error").
func resultStands(res evalrun.LocalResult) bool {
	return res.Outcome == pipeline.OutcomeRefused || res.RefusalUnknown != ""
}

// refusalUnknownWhy is why the work of round what (its result res, whose
// RefusalUnknown is set) stops for you.
func refusalUnknownWhy(what string, res evalrun.LocalResult) string {
	return fmt.Sprintf("whether Codex refused %s cannot be read (its Codex sessions could not be read for a refusal: %s): it does not "+
		"run again on Codex by itself", what, roundError(res.RefusalUnknown))
}

// loopMissing are the reviewers a round of the loop went without, by each
// cycle's result in dir (a round set aside and run again counts by its run
// again), sorted.
func loopMissing(dir string, loop []registry.Cycle) []string {
	var out []string
	for _, cy := range loop {
		var res evalrun.LocalResult
		if b, err := os.ReadFile(filepath.Join(dir, reviewRoundFile(cy.N))); err == nil && json.Unmarshal(b, &res) == nil {
			out = append(out, res.Missing...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// seenFinding is a finding of a round, as the round has it (f), as the
// factory hands it on (item) and as the registry holds it once seen (reg).
type seenFinding struct {
	f    evalrun.LocalFinding
	item ReviewItem
	reg  registry.Finding
}

// The classes of a finding in the registry (registry.Finding.Class).
const (
	classDefect         = "defect"
	classSimplification = "simplification"
)

// blocksLoop reports whether finding f stops the loop's exit: a P0 to P2
// one, and with [factory.local_review] left_blocks a P3 defect too; never a
// simplification, whatever its priority, and never a P3 product question
// (left_blocks is about defects: the question stays a leftover, as without
// the setting, and is not put to you).
func (e *Engine) blocksLoop(f evalrun.LocalFinding) bool {
	if f.Simplification {
		return false
	}
	return blockingSeverity(f.Severity) || (e.cfg.Factory.LocalReview.LeftBlocks && f.Severity == "P3" && !f.Question)
}

// seeFindings records every finding of cycle cy's round in the registry
// (SeeFinding, by its fingerprint: seen again in one cycle, nothing
// changes), with its class (a defect, a simplification or a question),
// whether it blocks and the roles that raised it (its sources, the judge's
// provenance's: a finding seen again keeps the union).
func (e *Engine) seeFindings(ctx context.Context, cy registry.Cycle, res evalrun.LocalResult) ([]seenFinding, error) {
	out := make([]seenFinding, 0, len(res.Findings))
	for i, f := range res.Findings {
		fp := Fingerprint(f)
		class := classDefect
		switch {
		case f.Simplification:
			class = classSimplification
		case f.Question:
			class = "question"
		}
		reg, err := e.reg.SeeFinding(ctx, cy.ID, registry.Finding{Fingerprint: fp, Path: f.Path, StartLine: f.Line, EndLine: f.Line,
			TitleHash: titleHash(f.Title), Priority: f.Severity, Class: class, Sources: f.Sources, Verdict: "posted", Blocking: e.blocksLoop(f)})
		if err != nil {
			return nil, err
		}
		title := f.Title
		if f.Severity == "P3" && e.blocksLoop(f) { // left_blocks: the writer must answer it, so it is no longer "optional"
			title = optionalSuffix.ReplaceAllString(title, "")
		}
		out = append(out, seenFinding{f: f, reg: reg, item: ReviewItem{ID: fmt.Sprintf("F%d", i+1), Fingerprint: fp, Severity: f.Severity,
			Title: title, Path: f.Path, Line: f.Line, Body: f.Body, Question: f.Question, Simplification: f.Simplification}})
	}
	return out, nil
}

// answeredQuestions are your answers to task t's questions, by their key
// (QuestionKey), as the verdicts on the findings of those titles; an answer
// the registry keeps no text of is "answered". One from Slack is a verdict
// only on a finding's own question (Question.Decides).
func (e *Engine) answeredQuestions(ctx context.Context, t registry.Task) (map[string]string, error) {
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, q := range qs {
		if q.State == registry.QuestionAnswered && q.Decides(registry.QuestionFinding) {
			out[QuestionKey(q.Text)] = cmp.Or(q.Answer, "answered")
		}
	}
	return out, nil
}

// changeIt is the answer to a product question of the local review that
// has the writer change the code as the finding asks (its option's label).
const changeIt = "change it"

// askFindings asks the product questions qs of round `round` (cycle number
// n) of review stage st as a revision of their own (storeBatch), each a
// finding's (reviewQuestion). This alone makes a question of that kind, so
// your answer to one is the verdict on what the review said. One asked as a
// finding before, open or answered, is not asked again.
func (e *Engine) askFindings(ctx context.Context, t registry.Task, st config.FactoryStage, qs []ReviewItem, round, n int) error {
	have, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return err
	}
	asked := askedAs(have, registry.QuestionFinding)
	var fresh []registry.Question
	for _, i := range qs {
		if k := QuestionKey(i.Title); asked[k] == "" {
			asked[k] = registry.QuestionOpen
			fresh = append(fresh, withKind(toQuestion(reviewQuestion(i, round, n), st.Name), registry.QuestionFinding))
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	return e.storeBatch(ctx, t, fresh, fmt.Sprintf("from round %d of the local review", round))
}

// askUnasked asks the product questions of rf, cycle cy's findings, that a
// build before askFindings left in review-<n>.json alone; any other is
// asked already.
func (e *Engine) askUnasked(ctx context.Context, t registry.Task, st config.FactoryStage, cy registry.Cycle, rf ReviewFile) error {
	qs := putToYou(rf.Findings)
	if len(qs) == 0 {
		return nil
	}
	cycles, err := e.reg.Cycles(ctx, t.ID)
	if err != nil {
		return err
	}
	before := slices.DeleteFunc(cycles, func(c registry.Cycle) bool { return c.N >= cy.N })
	return e.askFindings(ctx, t, st, qs, len(loopCycles(before))+1, cy.N)
}

// putToYou are the product questions among the writer's findings items that
// you answer. A P3 one stands there only because the verdict blocks
// (readRound): the work does not wait for its answer (blocksLoop).
func putToYou(items []ReviewItem) []ReviewItem {
	var out []ReviewItem
	for _, i := range items {
		if i.Question && blockingSeverity(i.Severity) {
			out = append(out, i)
		}
	}
	return out
}

// attemptsOf counts task t's attempts of stage st.
func (e *Engine) attemptsOf(ctx context.Context, t registry.Task, st config.FactoryStage) (int, error) {
	as, err := e.reg.Attempts(ctx, t.ID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, a := range as {
		if a.Stage == st.Name {
			n = max(n, a.N)
		}
	}
	return n, nil
}

// fixPhase is cycle cy's fix: your answers to its product questions first
// (the task's question batch), then one fix turn of the coding stage's
// roles in review stage st with ReviewFixPrompt (runTurn, its review's end
// fact: reviewTurn), until an attempt after the round's passed; then the
// cycle ends at the head the checks passed (closeFix), and the next round
// runs on the next pass.
func (e *Engine) fixPhase(ctx context.Context, t registry.Task, st config.FactoryStage, cy registry.Cycle, rf ReviewFile) (bool, error) {
	if slices.ContainsFunc(rf.Findings, func(i ReviewItem) bool { return i.Question }) {
		if err := e.askUnasked(ctx, t, st, cy, rf); err != nil {
			return false, err
		}
		if waits, err := e.awaitAnswers(ctx, t); err != nil || waits {
			return false, err
		}
	}
	done, err := e.fixDone(ctx, t, st, rf)
	if err != nil {
		return false, err
	}
	if !done {
		roles := e.writerRoles(t)
		if len(roles) == 0 {
			return false, e.stageFailed(ctx, t, needsYou{"no stage of the " + t.Kind + " kind writes the change: the local review has no writer to fix it",
				becauseSetup})
		}
		live, err := e.liveIDs(ctx, t, rf)
		if err != nil {
			return false, err
		}
		turn := config.FactoryStage{Name: st.Name, Type: config.FactoryStageAgents, Roles: roles, End: config.FactoryEndProof, Prompt: ReviewFixPrompt}
		if done, err = e.runTurn(ctx, t, turn, agentsTurn{review: &reviewTurn{n: cy.N, reviewed: cy.HeadBefore, live: live}}); err != nil || !done {
			return false, err
		}
	}
	return false, e.closeFix(ctx, t, cy, rf)
}

// liveIDs are the ids of round rf's findings that need the writer's fix
// (reviewTurn.live): every one but a product question, and a product
// question you answered "change it" (changeIt), whose change the writer
// owes as it owes any fix; one you answered otherwise stays as it is.
func (e *Engine) liveIDs(ctx context.Context, t registry.Task, rf ReviewFile) ([]string, error) {
	var answered map[string]string
	var live []string
	for _, i := range rf.Findings {
		if i.Question && answered == nil {
			var err error
			if answered, err = e.answeredQuestions(ctx, t); err != nil {
				return nil, err
			}
		}
		if !i.Question || strings.EqualFold(strings.TrimSpace(answered[QuestionKey(i.Title)]), changeIt) {
			live = append(live, i.ID)
		}
	}
	return live, nil
}

// fixDone reports whether a fix turn of round rf passed: an attempt of the
// review stage after the round's is verified.
func (e *Engine) fixDone(ctx context.Context, t registry.Task, st config.FactoryStage, rf ReviewFile) (bool, error) {
	as, err := e.reg.Attempts(ctx, t.ID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(as, func(a registry.Attempt) bool {
		return a.Stage == st.Name && a.N > rf.AttemptsBefore && a.State == registry.AttemptVerified
	}), nil
}

// writerRoles are the roles of the first agents stage of task t's kind that
// ends on the proof: the writer.
func (e *Engine) writerRoles(t registry.Task) []string {
	for _, st := range e.cfg.Factory.Kinds[t.Kind].Stages {
		if st.Type == config.FactoryStageAgents && st.End == config.FactoryEndProof {
			return st.Roles
		}
	}
	return nil
}

// closeFix ends cycle cy after its fix passed: each finding the writer
// declined with its risk is rebutted (the risk kept for the ready card),
// one declined without a risk stays open, every other one is fixed by the
// head the factory's checks passed at, which the cycle ends at (it is the
// task's head too). A cycle ended already is fine: a restart came between.
func (e *Engine) closeFix(ctx context.Context, t registry.Task, cy registry.Cycle, rf ReviewFile) error {
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return err
	}
	head := cur.HeadSHA
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	var rep ReviewReply
	if b, err := os.ReadFile(filepath.Join(dir, reviewReplyFile(cy.N))); err == nil {
		_ = json.Unmarshal(b, &rep) // the end fact read it
	}
	risks := rep.declinedWithRisk()
	declinedNoRisk := map[string]bool{}
	for _, r := range rep.Replies {
		if r.Action == replyDeclined && risks[r.ID] == "" {
			declinedNoRisk[r.ID] = true
		}
	}
	findings, err := e.reg.Findings(ctx, t.ID)
	if err != nil {
		return err
	}
	byFP := map[string]registry.Finding{}
	for _, f := range findings {
		byFP[f.Fingerprint] = f
	}
	declined := readDeclined(dir)
	fixed, kept := 0, 0
	for _, i := range rf.Findings {
		f, ok := byFP[i.Fingerprint]
		switch {
		case !ok:
		case risks[i.ID] != "":
			if err := e.reg.SettleFinding(ctx, f.ID, registry.FindingRebutted, ""); err != nil {
				return err
			}
			i.Risk = risks[i.ID]
			declined[i.Fingerprint] = i
			kept++
		case declinedNoRisk[i.ID]:
			kept++ // a decline without a risk counts as open
		default:
			if err := e.reg.SettleFinding(ctx, f.ID, registry.FindingFixed, head); err != nil {
				return err
			}
			fixed++
		}
	}
	if len(declined) > 0 {
		if err := writeJSON(filepath.Join(dir, reviewDeclinedFile), declined); err != nil {
			return err
		}
	}
	if err := e.endCycle(ctx, cy, head, ""); err != nil {
		return err
	}
	if cy.Exit == registry.ExitCap || cy.Exit == registry.ExitOperator { // the fix of a "go on" at a stop's head: the fresh loop starts next (capFix), or the stage passes (passAfterCap)
		s, ok := readReviewStop(dir)
		if !ok || s.Cycle != cy.ID {
			s = reviewStop{Cycle: cy.ID, Why: "the local review's cap"}
		}
		s.Fixed, s.FixedAt = true, head
		if err := writeJSON(filepath.Join(dir, reviewStopFile), s); err != nil {
			return err
		}
	}
	e.event(ctx, t.ID, "review", registry.PhaseOK, fmt.Sprintf("cycle %d's fix at %s: %d fixed, %d declined", cy.N, short(head), fixed, kept))
	return nil
}

// readDeclined is review-declined.json in dir: the findings the writer
// declined with the risk it named, by fingerprint.
func readDeclined(dir string) map[string]ReviewItem {
	out := map[string]ReviewItem{}
	if b, err := os.ReadFile(filepath.Join(dir, reviewDeclinedFile)); err == nil {
		_ = json.Unmarshal(b, &out) // an unreadable one names no risk
	}
	return out
}

// endCycle ends cycle cy at head with exit; one ended already (a restart
// came between) is fine.
func (e *Engine) endCycle(ctx context.Context, cy registry.Cycle, head, exit string) error {
	delta := ""
	if cy.HeadBefore != "" && head != "" && head != cy.HeadBefore {
		delta = short(cy.HeadBefore) + ".." + short(head)
	}
	if err := e.reg.EndCycle(ctx, cy.ID, head, delta, exit, 0); err != nil && !errors.Is(err, registry.ErrConflict) {
		return err
	}
	return nil
}

// endLoop ends the loop on cycle cy with sum's exit (clean or an
// oscillation): the summary for the ready card and the PR body first, then
// the cycle; the stage passes.
func (e *Engine) endLoop(ctx context.Context, t registry.Task, cy registry.Cycle, sum ReviewSummary) (bool, error) {
	if err := writeJSON(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), reviewSummaryFile), sum); err != nil {
		return false, err
	}
	if err := e.endCycle(ctx, cy, cy.HeadBefore, sum.Exit); err != nil {
		return false, err
	}
	e.event(ctx, t.ID, "review", registry.PhaseOK, endedText(sum))
	return true, nil
}

// endedText is the event of a loop's end with summary sum.
func endedText(sum ReviewSummary) string {
	return fmt.Sprintf("the local review ended %s after %s: %d left, %d declined, %d doubts", sum.Exit, plural(sum.Rounds, "round"),
		len(sum.Leftovers), len(sum.Declined), len(sum.Doubts))
}

// markCodexNever marks task t never for Codex again (a refusal of a local
// round, why), with a codex_never event; a task marked already is left. The
// task's local round in flight that runs a Codex role is cancelled at the
// mark (cancelCodexRound) and its agents stage's run the loop keeps is
// dropped (agentRuns), whatever the mark's source: the task's own refusal
// or flagged PR, or a task whose code it holds (stack.go); and every task
// that holds its code is marked at once (markHolders, stack_held.go). The
// task is read again first: the caller's copy can predate a mark made since
// in the same tick (markHolders marks a stacked task in the pass of the task
// below, and the stacked task's own pass then holds it as the tick read
// it), so a mark writes its event once.
func (e *Engine) markCodexNever(ctx context.Context, t registry.Task, why string) error {
	if t.CodexNever {
		return nil
	}
	switch cur, err := e.reg.TaskByID(ctx, t.ID); {
	case err != nil:
		return err
	case cur.CodexNever:
		return nil
	}
	if err := e.reg.TransitionTask(ctx, t.ID, nil, "", func(u *registry.TaskUpdate) {
		u.Set("codex_never", true)
		u.Because(why)
	}); err != nil {
		return err
	}
	e.event(ctx, t.ID, "codex_never", registry.PhaseInfo, why+"; Codex never works on "+TaskKey(t)+" again")
	e.cancelCodexRound(ctx, t, why)
	delete(e.agentRuns, t.ID) // the agents stage's run is rebuilt with the mark at the task's next pass: its Codex sessions quit
	e.markHolders(ctx, t)
	return nil
}

// cancelCodexRound stops task t's local round in flight when it runs a
// Codex role, t just marked never for Codex (why), as sweepRounds stops a
// round: it writes nothing, its Codex sessions end with its context, and it
// runs again in its cycle, its roles chosen again from the task read with
// the mark (reviewRoles), so without Codex.
func (e *Engine) cancelCodexRound(ctx context.Context, t registry.Task, why string) {
	r := e.roundOf(t.ID)
	if r == nil || r.ended() || r.stopped.Load() || !e.runsCodex(r.roles) {
		return
	}
	r.stopped.Store(true)
	r.cancel()
	e.event(ctx, t.ID, "review", registry.PhaseInfo, fmt.Sprintf("round %d (cycle %d) of the local review is cancelled at the mark: %s, and "+
		"it runs %s; it runs again in its cycle without Codex", r.round, r.n, why, strings.Join(r.roles, ", ")))
}

// writeJSON writes v to path as indented JSON, atomically and private.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, append(b, '\n'), 0o600)
}

// reviewTurn is the review's part of a fix turn's end fact (agentsTurn): the
// cycle's number n, the head the round reviewed, the ids of the findings
// that need a fix (not the questions), the file of the writer's reply (""
// for the local review's, review-reply-<n>.json; QA's fix turn names its
// run's, qaReplyFile) and how the commit's problem names who looked at the
// head ("" for "the local review reviewed").
type reviewTurn struct {
	n        int
	reviewed string
	live     []string
	reply    string
	by       string
}

// replyFile is the writer's reply to the turn's findings, relative to the
// task's directory.
func (rt *reviewTurn) replyFile() string { return cmp.Or(rt.reply, reviewReplyFile(rt.n)) }

// replyProblem is what keeps the writer's reply from being read: missing,
// older than since, not JSON, or a reply with another action than fixed or
// declined.
func (rt *reviewTurn) replyProblem(dir string, since time.Time) *endProblem {
	name := rt.replyFile()
	text, p := readFresh(dir, name, since)
	if p != nil {
		return p
	}
	var rep ReviewReply
	if err := json.Unmarshal([]byte(text), &rep); err != nil {
		return &endProblem{file: name, why: "not valid JSON (" + err.Error() + `): write {"replies": [{"id": "F1", "action": "fixed"}]}`}
	}
	for _, r := range rep.Replies {
		if r.Action != replyFixed && r.Action != replyDeclined {
			return &endProblem{file: name, why: fmt.Sprintf("the reply to %s says %q: write fixed, or declined with its risk", r.ID, r.Action)}
		}
	}
	return nil
}

// commitProblem is the fix turn's change problem when the branch has no
// commit since the round reviewed it (head is still that head) while a
// finding needs a fix: one the writer neither fixed in a commit nor
// declined with its risk.
func (rt *reviewTurn) commitProblem(dir, head string) *endProblem {
	if head == "" || head != rt.reviewed {
		return nil
	}
	var rep ReviewReply
	if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rt.replyFile()))); err == nil {
		_ = json.Unmarshal(b, &rep) // replyProblem read it
	}
	risks := rep.declinedWithRisk()
	if !slices.ContainsFunc(rt.live, func(id string) bool { return risks[id] == "" }) {
		return nil // every finding declined with its risk: nothing to commit
	}
	return &endProblem{file: "the branch", change: true, why: fmt.Sprintf("the branch has no commit since %s %s: "+
		"commit your fixes, or decline each finding with its risk", cmp.Or(rt.by, "the local review reviewed"), short(rt.reviewed))}
}

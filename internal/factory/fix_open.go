package factory

// The factory's look at the PRs it fixes (DECISIONS "The factory's open
// verdict"; the port of the engine's fix_open.go, whose rules are fixwork's
// DecideOpen). Each tick the fix lane looks at every PR whose owner row in
// magnum's registry, read now, names the factory, whose records are
// imported for that flip, that GitHub has open and whose watch's autofix is
// "open": with [factory] fix "on" after the import and before the starts,
// with it off beside the CI workflow after a push (the look writes its
// verdict and its ledger with the key off too). A PR whose watch is not
// "open" gets no verdict, and the one an earlier look wrote is removed.
//
// The look gathers the facts (fixwork.Facts) from magnum's registry, read
// only (MagnumFixes.FixLook per PR, LookPass once per tick), and from the
// PR's work in the factory's own registry (your opt-out, its loop, its CI
// records, its optional calls); reads GitHub as the PR's watch's poll
// identity (readExternal) only while the read can move the verdict
// (readWanted), when due (the PR changed, 30 minutes passed, or 5 minutes
// after a failed read), above the GitHub floor and at most openReadsPerTick
// PRs a tick, the oldest read first; checks the head against its base off
// the loop (fix_open_base.go); learns of the factory's own loops from its
// own records (fix_open_loops.go); decides (fixwork.DecideOpen); and
// writes, once at the end of its step, the verdict to open.json in the PR
// work's folder and the ledger to pr_work.ledger_json, each only when it
// changed. Its needs you go to magnum by request (fix_open_needs.go:
// lookLift and lookRaise, with magnum's answer read in the facts), and its
// Actions calls go over one batch per step (fix_open_runs.go: lookRuns
// reads the head's runs and re-runs one that started no job, lookDispatch
// starts the CI workflow), released before its start of a fix loop
// (fix_open_start.go: lookStart queues the loop the verdict decides, by
// autofix, its CI fix included, and the queued fix decides again at its
// start, lookStands, with no read, fetch, act or write). The CI fix's reads
// (fix_open_ci.go: lookCIBase reads the base's CI of the failed checks,
// lookCIRead why they failed, over the request's shared reads,
// fix_ci_read.go) come before the acts.
//
// The look reads the PR work's records through lookInput alone (the
// opt-out, the ledger, the CI records, the optional calls, the loop's
// phase), so `magnum factory fix --compare` (T4d.6) can run the same step
// on magnum's rows as the import reads them (FixImport, fixwork's types),
// with no write and no GitHub read.

import (
	"bytes"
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
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// openReadsPerTick caps the PRs whose GitHub read one tick makes.
	openReadsPerTick = 4
	// openReadEvery is the safety read of an unchanged PR.
	openReadEvery = 30 * time.Minute
	// openReadRetry is how soon a failed read, or a failed check of the
	// merge, is tried again.
	openReadRetry = 5 * time.Minute
	// openConflictEvery is how often a PR's head is checked against its base.
	openConflictEvery = 30 * time.Minute
	// openFixerHeadsMax is how many of the factory's pushed heads the
	// ledger keeps.
	openFixerHeadsMax = 10
	// openReviewsMax is how many reviews a loop worked on the ledger keeps.
	openReviewsMax = 20
	// fixOpenFile is the look's verdict in the PR work's folder.
	fixOpenFile = "open.json"
)

// lookInput is what the look reads of a PR's work (the --compare seam): the
// row as the factory's registry has it (its opt-out, phase, cycle, cap,
// head, pushed heads, CI records and the ledger), the loop's record and
// whether it reads (loop, hasLoop, loopErr), the fixer's turn (turn,
// hasTurn) and the optional calls the PR's fixers left you (optional:
// the loop's, else those the import took).
type lookInput struct {
	w        registry.PRWork
	loop     fixLoop
	hasLoop  bool
	loopErr  error
	turn     fixerTurn
	hasTurn  bool
	optional []fixwork.OptionalCall
}

// openCand is a PR the look covers this tick: its work, its watch and what
// magnum's registry says of it.
type openCand struct {
	in    lookInput
	watch *config.Watch
	look  FixLook
}

// lookStep is the look's step on one PR (lookOpenPR): the candidate, the
// facts, the ledger as the step changes it, the verdict with the work and
// the needs it decided, the waits of a loop it would start (LoopWaits),
// the PR's read fingerprint (openPrint), what a loop beside your calls
// would carry of them (beside: besideCarry), this tick's read of GitHub
// (read; nil when none was made), and the step's batch of Actions calls
// (acts: nil until the CI hooks ask one; fix_open_runs.go). The hooks
// change it in memory; the step writes it once, at its end (lookWrite).
// again marks the decision a queued fix of the look's makes again at its
// start (lookStands): no read of GitHub, no check of the base and no write.
// raised says the step recorded the raise magnum took (lookRaised), which
// looks up the calls it names (lookCalls). attn is the message of the PR's
// attention the facts' Attention is: magnum's row's last_error, or the
// attention the end of a loop held for you kept (keptAttention,
// fix_manual.go); "" for none.
type lookStep struct {
	again       bool
	raised      bool
	c           *openCand
	attn        string
	f           fixwork.Facts
	l           fixwork.Ledger
	v           fixwork.OpenVerdict
	work, needs []fixwork.Item
	waits       []string
	fp          string
	beside      []fixwork.FixCarry
	read        *externalRead
	acts        *ciBatch
}

// decide decides the verdict on the step's facts (fixwork.DecideOpen). A
// verdict that needs you for the attention a loop's end kept, which
// magnum's row of the PR does not hold (keptAttention, fix_manual.go), says
// what it is and your move (keptWhy), from the loop's record of it whole
// (magnum's form of it, the step's attn, is clipped to 500 runes and can
// lose the file it names): no other line does, as magnum's status and the
// screens explain only an attention on magnum's row.
func (s *lookStep) decide() {
	s.v, s.work, s.needs = fixwork.DecideOpen(s.f)
	if s.v.Verdict == fixwork.OpenNeedsYou && s.v.Why == fixwork.AttentionWhy(s.f.Attention) && s.attn != "" &&
		s.f.PR.State != store.PRNeedsAttention {
		msg := s.attn
		if s.c != nil && s.c.in.hasLoop && s.c.in.loop.Attention != nil && s.c.in.loop.Attention.Why != "" {
			msg = s.c.in.loop.Attention.Why
		}
		s.v.Why = keptWhy(s.f.Attention, msg, s.f.Ref)
	}
	if n := s.f.Unjudged; len(n) > 0 && (s.v.Verdict == fixwork.OpenNeedsYou || s.v.Verdict == fixwork.OpenOff) {
		s.v.Why += " · " + fixwork.UnjudgedWords(n) // the idle verdict's words name them themselves
	}
}

// keptWhyRunes bounds the kept attention's own words in the verdict, but
// for the file it names.
const keptWhyRunes = 400

// keptWhy is the verdict's words for the attention of kind a fix loop's
// end kept for you on PR ref (msg, the loop's record of it): rule 2's words,
// what the end left (its first line, its list of findings cut by whole
// findings, saying how many it left out: clipFindings), the file it names to
// read ("(read …/local-review-<n>.json)", kept whole at the end), and the
// move: deal with it, then `magnum fix --done` (d on the screens) lifts it,
// as for an attention on magnum's row.
func keptWhy(kind, msg, ref string) string {
	// The redaction of the text it reads in place of (fixwork.AttentionMessage's).
	what := oneLine(strings.TrimPrefix(textx.FirstLine(execx.Redact(msg)), attention.KindFix+": "))
	read := ""
	if i := strings.LastIndex(what, " (read "); i >= 0 && strings.HasSuffix(what, ")") {
		what, read = what[:i], what[i:]
	}
	return fmt.Sprintf("%s: %s%s; deal with it, then `magnum fix --done %s` (d on the screens) lifts it", fixwork.AttentionWhy(kind),
		clipFindings(what, keptWhyRunes), read, ref)
}

// findingsSep parts the findings an end lists (localLeftWords' quoted
// titles hold no double quote).
const findingsSep = `", `

// clipFindings is s cut to about n runes: an end's words that list its findings
// after their first ": " (each `P2 path:line "title"`, findingsSep between
// them) keep whole findings while they fit and say how many they left out
// ("and 3 more"); any other text is clipped (textx.Clip).
func clipFindings(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	head, list, ok := strings.Cut(s, ": ")
	items := strings.Split(list, findingsSep)
	if !ok || len(items) < 2 {
		return textx.Clip(s, n)
	}
	for i := range items[:len(items)-1] {
		items[i] += `"`
	}
	// The end names a few findings and counts the rest ("and 2 more", its
	// list's last entry): those are left out too.
	extra := 0
	if m := moreRe.FindStringSubmatch(items[len(items)-1]); m != nil {
		extra, _ = strconv.Atoi(m[1])
		items = items[:len(items)-1]
	}
	kept, k := head+": "+items[0], 1
	for ; k < len(items); k++ {
		more := ""
		if left := len(items) - k - 1 + extra; left > 0 {
			more = fmt.Sprintf(" and %d more", left)
		}
		if utf8.RuneCountInString(kept+", "+items[k]+more) > n {
			break
		}
		kept += ", " + items[k]
	}
	if left := len(items) - k + extra; left > 0 {
		kept += fmt.Sprintf(" and %d more", left)
	}
	return kept
}

// moreRe is the last entry of an end's list of findings that counts the
// ones it does not name (localLeft's "and 2 more").
var moreRe = regexp.MustCompile(`^and (\d+) more$`)

// factoryLedger is a copy of l as the factory's fix lane reads and writes
// it (fixwork.Ledger.Resolves; DECISIONS "The factory resolves people's
// reviews"): its fixers resolve people's reviews, so no change request
// waits for you by pushback, and the reviewers a ledger of magnum's, or of
// an earlier build of the factory, remembered as waiting (Waited) are
// dropped. The look writes it at its first step on the PR.
func factoryLedger(l fixwork.Ledger) fixwork.Ledger {
	c := l.Clone()
	c.Resolves, c.Waited = true, nil
	return c
}

// lookPass is what the look reads once per tick (MagnumFixes.LookPass):
// the watches' poll records and magnum's pauses that ended; none when the
// read failed, which makes every poll behind.
type lookPass struct {
	polls  map[string]engine.WatchPoll
	pauses []fixwork.Hold
}

// allPRWorkPhases are every phase of a PR's work, to list them all.
var allPRWorkPhases = []string{registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
	registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld}

// lookOpen is the tick's look (this file's doc).
func (e *Engine) lookOpen(ctx context.Context) {
	rows, err := e.reg.PRWorkIn(ctx, allPRWorkPhases...)
	if err != nil {
		e.log.Warn("fix lane: the look: read the PRs' work", "err", err)
		return
	}
	now := e.now()
	e.lookQueued = 0 // fix_open_start.go: the fixes this tick's look queued
	var cands []openCand
	owners := map[string]bool{}
	for _, w := range rows {
		if c, ok := e.lookCand(ctx, w); ok {
			cands = append(cands, c)
			owners[c.watch.Owner] = true
		}
	}
	e.noteLook(now)
	if len(cands) == 0 {
		return
	}
	slices.SortStableFunc(cands, func(a, b openCand) int { return a.in.w.Ledger.Read.At.Compare(b.in.w.Ledger.Read.At) })
	pass := e.lookPassOf(ctx, slices.Sorted(maps.Keys(owners)), now)
	reads := 0
	for i := range cands {
		if ctx.Err() != nil {
			return
		}
		e.lookOpenPR(ctx, &cands[i], pass, &reads)
	}
}

// lookCand is PR work w as the look covers it this tick (ok false: it does
// not): imported, its watch's autofix "open" (else its verdict is removed),
// its owner row read now naming the factory with the flip the work
// imported, and GitHub having it open in magnum's registry. A PR GitHub
// merged or closed has its verdict removed too: no look writes one again,
// and the last one it wrote ("needs your attention", a required check
// that did not run) would say forever that a PR that waits on nobody waits
// on you (`magnum factory status` lists every work's verdict). A read of
// magnum's registry that fails gives the PR no look in this tick. A PR the
// look leaves (autofix not "open", merged or closed, handed back to magnum)
// leaves autofix's backoff after failed starts too, with the wait on you it
// may make and your ask to recreate the copy's databases (lookLeaves), and
// so does every PR while the factory's fixes are off ([factory] fix), which
// the look still covers: autofix starts nothing then, and the factory
// refuses each move of the wait's card (the reviewer's P3-3 on 8ef4cf3f).
func (e *Engine) lookCand(ctx context.Context, w registry.PRWork) (openCand, bool) {
	if w.ImportedAt.IsZero() {
		return openCand{}, false
	}
	if !e.cfg.Factory.Fixes() {
		e.lookLeaves(ctx, w)
		w.Ledger.StartFail, w.Ledger.Recreate = nil, nil
	}
	watch := e.cfg.WatchFor(w.Repo)
	if watch == nil || e.cfg.AutofixFor(watch) != config.AutofixOpen {
		e.dropOpen(ctx, w, "the look no longer covers the PR: its watch's autofix is not open")
		e.lookLeaves(ctx, w)
		return openCand{}, false
	}
	look, err := e.d.Fixes.FixLook(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	switch {
	case err != nil:
		e.log.Info("fix lane: the look: no look at the PR in this tick", "work", w.ID, "err", err)
		return openCand{}, false
	case look.Found && prClosed(look.PR.GHState): // fix_held_merge.go: merged or closed on GitHub
		e.dropOpen(ctx, w, "the look no longer covers the PR: GitHub merged or closed it")
		e.lookLeaves(ctx, w)
		return openCand{}, false
	case !look.HasOwner || !look.Owner.Factory() || !w.FlippedAt.Equal(look.Owner.At):
		e.lookLeaves(ctx, w)
		return openCand{}, false
	case !look.Found || look.PR.GHState != store.GHOpen:
		return openCand{}, false
	}
	w.FixOff = e.offNow(ctx, w)
	return openCand{in: e.lookInputOf(w), watch: watch, look: look}, true
}

// lookLeaves ends PR work w's backoff after failed starts and your ask to
// recreate its fix copy's databases when the look no longer looks at the
// PR (lookCand): the backoff is autofix's, so its wait on you would stand
// stale in needs.json and on the screen (the reviewer's P2-2 on W0.5). A
// ledger with neither costs no read.
func (e *Engine) lookLeaves(ctx context.Context, w registry.PRWork) {
	if w.Ledger.StartFail != nil || w.Ledger.Recreate != nil {
		e.endStartFail(ctx, w) // fix_start_trouble.go
	}
}

// lookInputOf reads what the look reads of PR work w's records (lookInput).
func (e *Engine) lookInputOf(w registry.PRWork) lookInput {
	in := lookInput{w: w}
	in.loop, in.hasLoop, in.loopErr = e.readLoop(w)
	if t, ok, err := e.readTurn(w); err == nil {
		in.turn, in.hasTurn = t, ok
	}
	switch {
	case in.hasLoop:
		in.optional = in.loop.Optional
	case in.loopErr == nil:
		if imp, ok := e.importedCalls(w); ok {
			in.optional = imp.Optional
		}
	}
	return in
}

// lookPassOf reads the tick's pass (lookPass) for the watches of owners,
// the pauses that ended within fixwork.OpenHoldsBack of now.
func (e *Engine) lookPassOf(ctx context.Context, owners []string, now time.Time) lookPass {
	p, err := e.d.Fixes.LookPass(ctx, owners, now.Add(-fixwork.OpenHoldsBack))
	if err != nil {
		e.log.Warn("fix lane: the look: magnum's polls and pauses", "err", err)
		return lookPass{}
	}
	return lookPass{polls: p.Polls, pauses: p.Pauses}
}

// lookOpenPR is the look's step on one PR, in the engine's lookOpen's
// order: the facts and the read, the repair of what an earlier build's
// loops handed at an end for a cause (once: lookRepair), the 24-hour prune
// of Starts, lookLift, openPrune and the spell, the decision, the CI and
// runs hooks (each followed by the decision again), the acts' hooks,
// LoopWaits, lookStart, and the write. The step's ledger is the factory's
// (factoryLedger): its fixers resolve people's reviews, so no reviewer
// waits by pushback (the engine's SeedWaited and NoteWaited note nothing
// there).
func (e *Engine) lookOpenPR(ctx context.Context, c *openCand, pass lookPass, reads *int) {
	s := &lookStep{c: c, l: factoryLedger(c.in.w.Ledger)} // the step changes it in place, and lookWrite compares it with the one read
	defer s.endActs()                                     // fix_open_runs.go: no token outlives the step
	e.lookFacts(ctx, s, pass, reads)
	e.lookRepair(ctx, s) // fix_open_repair.go: once, what an earlier build's loops handed at an end for a cause
	s.pruneStarts()
	e.lookLift(ctx, s) // fix_open_needs.go
	e.lookDecide(s)
	if s.v.ReadCIBase && e.lookCIBase(ctx, s) { // fix_open_ci.go
		s.decide()
	}
	if (s.v.ReadRuns || s.v.Rerun) && e.lookRuns(ctx, s) { // fix_open_runs.go
		s.decide()
	}
	if (s.ciWork() || s.v.RecheckCIRead) && e.lookCIRead(ctx, s) { // fix_open_ci.go
		s.decide()
	}
	switch {
	case (s.v.Leftovers || s.v.Late) && e.lookRaise(ctx, s): // fix_open_needs.go
		s.decide()
	case s.v.Dispatch && e.lookDispatch(ctx, s): // fix_open_runs.go
		s.decide()
	}
	if s.v.ReReview {
		e.lookNoResult(ctx, s) // fix_open_no_result.go
	}
	s.endActs() // fix_open_runs.go: the batch's token is released before a fixer starts
	s.waits = s.l.LoopWaits(s.f.Items, s.needs)
	e.lookStart(ctx, s) // fix_open_start.go
	e.lookCalls(ctx, s) // fix_look_calls.go: the calls the raise names
	e.lookWrite(ctx, s)
}

// pruneStarts drops from the step's ledger the look's starts of more than
// 24 hours ago.
func (s *lookStep) pruneStarts() {
	now := s.f.Now
	s.l.Starts = slices.DeleteFunc(s.l.Starts, func(at time.Time) bool { return now.Sub(at) >= 24*time.Hour })
}

// lookDecide is the step's decision on its facts (lookOpenPR, and a queued
// fix's at its start, lookStands): a whole read prunes the handed and raised
// keys, pushback counts from a loop's hand-off (SeedWaited: nothing in the
// factory's ledger, which Resolves; the compare's second decision, on
// magnum's ledger as imported, seeds as magnum's look does, which tells
// the differences its pushback rule makes: pushbackExplains), the spell of
// activity moves on, rule 11's CI fix
// facts are read from the PR work's CI record, and fixwork.DecideOpen
// decides.
func (e *Engine) lookDecide(s *lookStep) {
	now, pr := s.f.Now, s.f.PR
	if s.f.Whole && !s.f.Failed && len(s.f.Cut) == 0 {
		openPrune(&s.l, s.f.Items)
	}
	s.l.SeedWaited(s.f.Items) // the compare's decision on magnum's ledger: pushback counts from the loop's hand-off, however late the look reads it
	gap := max(s.f.Settle.Quiet, fixwork.OpenStalePolls*e.cfg.Daemon.PollInterval.Duration)
	s.l.Spell = s.l.Spell.Next(pr, s.f.Settle.Quiet, gap, now, s.f.Fix != nil || s.f.FixBad || s.f.Held != "")
	reviewed := time.Time{}
	if s.f.Sum != nil {
		reviewed = s.f.Sum.At
	}
	s.l.DropStaleHolds(pr.HeadSHA, reviewed) // fix_autofix_holds.go: your stop's hold and the backoff of the head now alone
	s.f.Ledger = s.l
	e.lookCIFixFacts(s) // fix_open_ci.go
	s.decide()
}

// ciWork reports whether the step's verdict starts a CI fix: fixing, on
// the CI item alone.
func (s *lookStep) ciWork() bool {
	return s.v.Verdict == fixwork.OpenFixing && len(s.work) == 1 && s.work[0].Kind == fixwork.ItemCI
}

// lookFacts gathers the step's facts (the port of the first half of the
// engine's lookOpen): rule 11's CI from magnum's registry with the PR
// work's CI records (ciFacts' rules, no GitHub read), the settle's keys,
// why the look leaves the PR alone, its loop (lookLoop), its attention,
// stalemate and replies, magnum's review that stands at the head, the
// factory's pause (rule 9's) and magnum's pauses that ended (rule 5's late
// clock), the poll and the budget, the read and the base check with the
// items (lookRead), and the approval.
func (e *Engine) lookFacts(ctx context.Context, s *lookStep, pass lookPass, reads *int) {
	c := s.c
	w, look, pr := c.in.w, c.look, c.look.PR
	f := &s.f
	*f = e.lookCI(ctx, look.FixCIPR, w)
	f.Manual = e.manualRepo(w.Repo) // fix_manual.go: no round of magnum's comes by itself there
	f.Ref = workKey(w)
	f.Now, f.PR, f.Settle, f.Off = e.now(), pr, e.openSettle(), openOff(w, pr, *c.watch, f.Manual && e.manualCovered(w.Repo, pr))
	e.lookLoop(ctx, s) // fix_open_loops.go
	switch kept := keptAttention(c.in, pr); {
	case pr.State == store.PRNeedsAttention:
		f.Attention, s.attn = cmp.Or(look.Attention, "attention"), store.Deref(pr.LastError)
	case kept != "": // fix_manual.go: the attention a loop's end kept, which magnum's row of the PR does not take
		f.Attention, s.attn = attention.KindFix, kept
	}
	f.Stalemate = look.Stalemate
	f.Pending = len(pr.PendingReplies())
	if !s.again { // a queued fix's decision at its start acts on no answer: the next look reads it, writes it and says it once
		e.lookAnswer(ctx, s) // fix_open_needs.go: magnum's answer to the look's raise or lift
	}
	f.Raised = s.l.RaisedHere(pr, f.Attention) // fix_open_needs.go
	f.Sum, f.NoResult = look.Stands, look.NoResult
	f.Unjudged = e.unjudgedOf(w, pr.HeadSHA) // verdicts.go
	if p := e.ctl.pause.Load(); p != nil {   // the factory's own pause holds its starts (rule 9)
		f.Pause, f.PauseUntil = p.Words(), p.Until
	}
	f.Pauses = pass.pauses
	s.fp = openPrint(pr)
	f.PollStale = e.pollBehind(pass, *c.watch, f.Now)
	e.lookRead(ctx, s, reads)
	if cf := s.l.Conflict; cf.Unchecked && cf.Head == pr.HeadSHA {
		f.MergeUnchecked = cf.Base
	}
	if !s.again { // the approval moves no start
		f.Approved, f.AfterCount = e.openApproval(ctx, s)
	}
	f.Merge = look.Merge // rule 12's merge judge, over the facts magnum read
}

// lookCI is rule 11's facts of the CI of magnum's PR ci for PR work w
// (ciFacts' rules): the head's required CI with a check that did not run
// failed where the run magnum's look, or the factory's, started or re-ran
// at the head ended failure, the poll identity's budget, and the budget of
// the identity that reads the head's runs, re-runs and starts the CI
// workflow (CILow: [[repo]] ci_dispatch_as, else the poll identity, as the
// start after the factory's push reads it: identityLow).
func (e *Engine) lookCI(ctx context.Context, ci FixCIPR, w registry.PRWork) fixwork.Facts {
	var f fixwork.Facts
	full := ci.Repo.FullName()
	e.ciHeadFacts(ci, w, &f) // fix_ci_read.go
	if e.d.Threads != nil {
		_, f.Low = e.threadsLow(ctx, w)
	}
	_, f.CILow = e.identityLow(ctx, cmp.Or(e.cfg.CIDispatchAs(full), e.pollIdentity(w))) // fix_open_runs.go's batch's identity
	return f
}

// openSettle are the configuration's keys of autofix = "open".
func (e *Engine) openSettle() fixwork.Settle {
	p := e.cfg.Pipeline
	return fixwork.Settle{Quiet: p.SettleQuiet.Duration, Max: p.SettleMax.Duration, Late: p.MagnumLateAfter.Duration,
		HandsOff: p.HandsOffAfterPush.Duration, Checks: p.SettleChecks, MaxLoops: cmp.Or(p.AutofixMaxLoops, config.DefaultAutofixMaxLoops),
		QuietHours: e.cfg.Daemon.QuietHours}
}

// quietRules are the configuration's ([pipeline] quiet_logins and
// quiet_markers).
func (e *Engine) quietRules() fixwork.QuietRules {
	return fixwork.QuietRules{Logins: e.cfg.Pipeline.QuietLogins, Markers: e.cfg.Pipeline.QuietMarkers}
}

// openOff is why the look leaves PR pr of work w alone ("" = it covers
// it): a draft, a fork, a watch that reviews no own PRs, a muted PR (a mute
// stops every automatic round), a baseline or ineligible PR, your opt-out
// of the factory's fixes. manual says pr is ineligible for its manual
// repository alone (manualCovered, fix_manual.go: your own PR its watch's
// other filters let through), which the look covers.
func openOff(w registry.PRWork, pr store.PR, watch config.Watch, manual bool) string {
	switch {
	case pr.IsDraft:
		return fixwork.OpenOffDraft
	case pr.IsCrossRepo:
		return fixwork.OpenOffFork
	case !watch.OwnIncluded():
		return fixwork.OpenOffIncludeOwn
	case pr.Muted:
		return fixwork.OpenOffMuted
	case pr.State == store.PRBaseline:
		return fixwork.OpenOffBaseline
	case pr.State == store.PRIneligible && !manual:
		return fixwork.OpenOffIneligible
	case w.FixOff != nil:
		return fixwork.OpenOffFixOff
	}
	return ""
}

// pollBehind reports whether the poll of watch (magnum's, as its record in
// the tick's pass says) is behind, so that the PR rows of its PRs may not
// show what happened on GitHub since and the look starts nothing on them
// (the engine's pollBehind): no good poll known (none recorded, or the
// pass not read), two
// polls in a row failed, or the last good one is over
// fixwork.OpenStalePolls of magnum's poll intervals old. One failed poll
// is not.
func (e *Engine) pollBehind(pass lookPass, watch config.Watch, now time.Time) bool {
	p, ok := pass.polls[strings.ToLower(watch.Owner)]
	return !ok || p.LastOK.IsZero() || p.Failures >= 2 ||
		now.Sub(p.LastOK) > fixwork.OpenStalePolls*e.cfg.Daemon.PollInterval.Duration
}

// openPrint is pr's read fingerprint: what moves when anything happens on
// the PR (its head, GitHub's updatedAt, its activity, magnum's last review).
func openPrint(pr store.PR) string {
	at := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	var review int64
	if pr.LastReviewID != nil {
		review = *pr.LastReviewID
	}
	return fmt.Sprintf("%s|%s|%s|%d", pr.HeadSHA, at(pr.GHUpdatedAt), at(pr.ActivityAt), review)
}

// openApproval is the newest approval of the step's PR by a person (not one
// of magnum's logins), as its short SHA, and the commits on the head after
// it (rule A3; -1 when they cannot be counted: no checkout the PR's work
// holds, or no git). The count is kept in the ledger by approved commit and
// head, so an unchanged PR costs no git call.
func (e *Engine) openApproval(ctx context.Context, s *lookStep) (string, int) {
	w, pr := s.c.in.w, s.f.PR
	own := e.magnumLogins(w, s.c.look.fixPR())
	var best *store.LatestReview
	for i, r := range pr.LatestReviews {
		if r.State != "APPROVED" || r.CommitSHA == "" || slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, r.Login) }) {
			continue
		}
		if best == nil || r.SubmittedAt != nil && (best.SubmittedAt == nil || r.SubmittedAt.After(*best.SubmittedAt)) {
			best = &pr.LatestReviews[i]
		}
	}
	if best == nil {
		s.l.Approval = fixwork.ApprovalCount{}
		return "", 0
	}
	short := textx.ShortSHA(best.CommitSHA)
	if best.CommitSHA == pr.HeadSHA {
		return short, 0
	}
	if a := s.l.Approval; a.SHA == best.CommitSHA && a.Head == pr.HeadSHA {
		return short, a.After
	}
	n := -1
	if dir := e.lookCheckout(ctx, s.c.in); dir != "" && e.d.Git != nil {
		if cs, err := e.d.Git.CommitsAfter(ctx, dir, best.CommitSHA, pr.HeadSHA, true); err == nil {
			n = len(cs)
		}
	}
	s.l.Approval = fixwork.ApprovalCount{SHA: best.CommitSHA, Head: pr.HeadSHA, After: n}
	return short, n
}

// lookCheckout is the checkout PR work in holds now (Copies.FixReserved),
// as its fixer's last turn names its path; "" for none.
func (e *Engine) lookCheckout(ctx context.Context, in lookInput) string {
	if e.d.Copies == nil || !in.hasTurn || in.turn.CheckoutPath == "" {
		return ""
	}
	res, err := e.d.Copies.FixReserved(ctx)
	if err != nil || !slices.ContainsFunc(res, func(r FixReservation) bool { return r.WorkID == in.w.ID }) {
		return ""
	}
	if !fsx.Exists(in.turn.CheckoutPath) {
		return ""
	}
	return in.turn.CheckoutPath
}

// openPath is the look's verdict of PR work w (open.json in its folder).
func (e *Engine) openPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixOpenFile)
}

// dropOpen removes PR work w's verdict, so a watch switched back from
// "open" leaves no stale one, and ends the look's last span of the work with
// an off span that says why (registry.NotePRWorkLook), once, when it removed
// a verdict: a look that begins again later starts a span of its own.
func (e *Engine) dropOpen(ctx context.Context, w registry.PRWork, why string) {
	err := os.Remove(e.openPath(w))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		e.log.Warn("fix lane: the look: remove a verdict", "work", w.ID, "err", err)
	default:
		if err := e.reg.NotePRWorkLook(ctx, w.ID, fixwork.OpenVerdict{Verdict: fixwork.OpenOff, Why: why, At: e.now()}); err != nil {
			e.log.Warn("fix lane: the look: end the verdict's span", "work", w.ID, "err", err)
		}
	}
}

// readOpenFile is the verdict at path (open.json); false for none, or one
// that does not read.
func readOpenFile(path string) (fixwork.OpenVerdict, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return fixwork.OpenVerdict{}, false
	}
	return fixwork.ParseOpenVerdict(string(b))
}

// lookWrite writes the step's ledger when it changed (worked_at with it
// when the change is a memory of the factory's work: ledgerWorked) and its
// verdict when it says something else, or the PR's row changed after it (a
// reader takes such a verdict as stale): an unchanged PR costs no write.
// The verdict keeps the stored one's Since while it goes on saying the same
// (GoesOn), and begins at its own time otherwise; one whose verdict or why
// the PR's work's last look span did not say is a span of it
// (registry.NotePRWorkLook).
func (e *Engine) lookWrite(ctx context.Context, s *lookStep) {
	w, pr := s.c.in.w, s.f.PR
	before, err1 := json.Marshal(w.Ledger)
	after, err2 := json.Marshal(s.l)
	if err1 == nil && err2 == nil && !bytes.Equal(before, after) {
		worked := ledgerWorked(w.Ledger, s.l)
		if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
			u.Ledger(s.l)
			if worked {
				u.Worked()
			}
		}); err != nil {
			e.log.Warn("fix lane: the look: write the ledger", "work", w.ID, "err", err)
		}
	}
	v := s.v
	v.Since = v.At
	path := e.openPath(w)
	if prev, ok := readOpenFile(path); ok {
		if v.GoesOn(prev) {
			v.Since = cmp.Or(prev.Since, prev.At)
		}
		if prev.SameAs(v) && !pr.UpdatedAt.After(prev.At) {
			if !e.lookNoted[w.ID] { // the first look since the start: a verdict a build before the spans wrote gets its span
				e.noteLookSpan(ctx, w, prev)
			}
			return
		}
	}
	e.noteLookSpan(ctx, w, v)
	b, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = fsx.WriteFileAtomic(path, b, 0o600)
	}
	if err != nil {
		e.log.Warn("fix lane: the look: write the verdict", "work", w.ID, "err", err)
	}
}

// noteLookSpan writes verdict v of PR work w as a span when it says
// something new (registry.NotePRWorkLook: what held the PR, and how long),
// and notes that this daemon did (lookNoted).
func (e *Engine) noteLookSpan(ctx context.Context, w registry.PRWork, v fixwork.OpenVerdict) {
	if err := e.reg.NotePRWorkLook(ctx, w.ID, v); err != nil {
		e.log.Warn("fix lane: the look: write the verdict's span", "work", w.ID, "err", err)
		return
	}
	if e.lookNoted == nil {
		e.lookNoted = map[int64]bool{}
	}
	e.lookNoted[w.ID] = true
}

// ledgerWorked reports whether the ledger's change from before to after is
// a memory of the factory's work, which marks the PR worked (worked_at): a
// key handed, a review worked on, a head the factory pushed, a key raised
// or a start added. A change of the read's cache alone (the read, the base
// check, the spell, the approval's count, the failed reads, the waits and
// refusals), the factory's own switch (Resolves, with the waited reviewers
// a ledger of magnum's held, factoryLedger) does not, nor does a prune:
// else the first look at a flipped PR would mark it worked, and it could
// never go back to magnum.
func ledgerWorked(before, after fixwork.Ledger) bool {
	grew := func(old, cur []string) bool {
		return slices.ContainsFunc(cur, func(k string) bool { return !slices.Contains(old, k) })
	}
	return grew(slices.Collect(maps.Keys(before.Handed)), slices.Collect(maps.Keys(after.Handed))) ||
		grew(before.Reviews, after.Reviews) || grew(before.FixerHeads, after.FixerHeads) || grew(before.Raised, after.Raised) ||
		slices.ContainsFunc(after.Starts, func(at time.Time) bool { return !slices.ContainsFunc(before.Starts, at.Equal) })
}

// lookRecord is look.json: when the look last ran (lookOpen), which a
// reader of its verdicts takes their staleness by.
type lookRecord struct {
	At time.Time `json:"at"`
}

// noteLook records the look's pass at now (look.json), once per tick.
func (e *Engine) noteLook(now time.Time) {
	b, err := json.Marshal(lookRecord{At: now.UTC()})
	path := e.d.Layout.FactoryLook()
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = fsx.WriteFileAtomic(path, b, 0o600)
	}
	if err != nil {
		e.log.Warn("fix lane: the look: record its pass", "err", err)
	}
}

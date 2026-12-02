package engine

// Delta checks (DECISIONS "A small re-review delta gets a judge-only
// check"): a push during the judge's turn swapped two images and changed 4
// lines in two templates; the review approved the older commit, magnum
// dismissed that approval 30 seconds later, and the 4 lines waited under
// rereview_min_lines for rereview_max_wait (2h), then got a full round of
// every reviewer (20 to 30 agent-minutes). A re-review whose delta is that
// small (eligibility.DeltaCheck) now runs after the quiet period as a round
// of the judge alone, in its own session at its rereview effort, without
// triage or reruns; the judge's prompt asks for a short review of those
// commits. An App's approval of the older commit stands until the check
// posts (approval.go).
//
// A judge without its conversation (a lost session, an identity migration,
// fresh sessions requested) checks the delta in a fresh session (DECISIONS
// "A delta check whose judge lost its session runs with a fresh one"): a
// recovery round of the judge alone at its rereview effort, whose prompt has
// it read its previous review and threads first (checkFresh). Only when no
// review of the PR's identities is on record to build on does the round run
// in full.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// KVPRDeltaCheck holds the delta check a PR's round in flight runs
// (DeltaCheckRound as JSON), which `magnum status` reads while the PR is
// in flight; the round's end deletes it.
func KVPRDeltaCheck(prID int64) string { return fmt.Sprintf("pr.%d.delta_check", prID) }

// DeltaCheckRound is a delta check in flight (KVPRDeltaCheck).
type DeltaCheckRound struct {
	Lines  int    `json:"lines"`  // the delta's changed code lines
	Files  int    `json:"files"`  // its files
	Target string `json:"target"` // the commit the check reviews
}

// ParseDeltaCheckRound reads a KVPRDeltaCheck value; ok is false for "" or
// a value it cannot read.
func ParseDeltaCheckRound(s string) (DeltaCheckRound, bool) {
	var d DeltaCheckRound
	if s == "" || json.Unmarshal([]byte(s), &d) != nil || d.Target == "" {
		return DeltaCheckRound{}, false
	}
	return d, true
}

// deltaCheckLabel is how events name a delta check of lines
// changed code lines: "delta check (4 lines)".
func deltaCheckLabel(lines int) string {
	return "delta check (" + textx.Count(lines, "line", "lines") + ")"
}

// deltaCheckDue reports whether pr's next round is a delta check: a
// re-review whose delta (f, with deltaFacts) gets one under w
// (eligibility.DeltaCheck), unless it is forced, requested (a review
// request: requested), names roles (`magnum review --role`, a simplify
// request) or reviews a merged PR. Those run in full.
func (e *Engine) deltaCheckDue(ctx context.Context, w config.Watch, pr store.PR, f eligibility.PRFacts, requested bool) bool {
	if pr.Forced || requested || postMerge(pr) || !eligibility.DeltaCheck(e.cfg.ThrottleFor(&w), f) {
		return false
	}
	return len(e.requestedRoles(ctx, pr.ID)) == 0
}

// confirmDeltaCheck measures, for a round dispatched as a delta check, the
// commits it reviews: the reviewed commit to target, the commit the
// checkout found (measureRange as the watch's poll identity, this tick's
// comparison when the gate made one, and after a base merge git's answer
// as the gate had it: withGit). nil, with an event, when they no
// longer make a delta check (the checkout found a newer head that grew past
// it), cannot be measured, or are a base merge whose git check has no final
// outcome (gitWait held the round for it at dispatch; a newer head or an
// answer dropped since meets one all the same): the round then runs in
// full.
func (e *Engine) confirmDeltaCheck(ctx context.Context, job *roundJob, target string) *pipeline.DeltaCheck {
	ctx = github.WithOp(ctx, opDeltaCheck) // github_cost.go
	reviewed := deref(job.pr.ReviewedSHA)
	subject := prSubject(job.repo, job.pr.Number)
	drop := func(why string) *pipeline.DeltaCheck {
		e.event(ctx, "info", subject, "round.delta_check_dropped", "a full round instead of the delta check: "+why,
			map[string]any{"reviewed_sha": reviewed, "target_sha": target})
		return nil
	}
	gh := e.gh(job.watch.PollIdentity)
	switch {
	case reviewed == "" || reviewed == target:
		return drop("no commits since the review to check")
	case gh == nil:
		return drop("no GitHub client to measure the commits")
	}
	m, err := e.measureRange(ctx, gh, job.repo, job.diffBase(), reviewed, target)
	if err != nil {
		return drop("the commits since the review could not be measured: " + oneLine(err.Error(), triageWhyRunes))
	}
	e.withGit(job.repo, &m, reviewed, target) // base_merge_git.go: a base merge as the gate measured it
	if m.git != nil && m.git.pending {
		// gitWait held the round until git answered; a newer head the
		// checkout found, or an answer dropped since, has none: the strict
		// side, never a check of the PR's own diff's files.
		return drop(fmt.Sprintf("git's check of the base merge up to %s has no answer yet", textx.ShortSHA(target)))
	}
	size := m.size()
	f := eligibility.PRFacts{ReviewedSHA: reviewed, DeltaReadable: size.Readable(), DeltaLines: size.Lines, DeltaAddedFiles: size.AddedFiles}
	if !eligibility.DeltaCheck(e.cfg.ThrottleFor(&job.watch), f) {
		return drop(fmt.Sprintf("the commits since the review up to %s are not a small delta (%d lines, %d added files)",
			textx.ShortSHA(target), size.Lines, size.AddedFiles))
	}
	dc := &pipeline.DeltaCheck{Lines: size.Lines}
	for _, fd := range m.files() {
		dc.Files = append(dc.Files, pipeline.DeltaFile{Path: fd.Path, Status: fd.Status, Binary: slices.Contains(size.Binaries, fd.Path)})
	}
	return dc
}

// roundDeltaSize is the size of the commits a re-review or a recovery round
// reviewed since the PR's reviewed commit (roundDelta), as the round's start
// event records it.
type roundDeltaSize struct {
	Lines   int  // changed code lines, as a delta check counts them (DeltaSize.Lines)
	Files   int  // the files of the range, or of the PR's own diff change after a base merge
	Partial bool // a file had no patch GitHub sends in full: Lines is a lower bound
}

// roundDelta measures, for the start event of a re-review or a recovery
// round that is no delta check, the commits it reviews: the reviewed commit
// to the commit the checkout found, measured as a delta check measures them
// (measureRange as the watch's poll identity, so a push that merged the base
// branch in counts the PR's own change, and the comparison is usually this
// tick's, which baseMerged made first). Without a reviewed commit to measure
// from (a first review, an eval's replay, a round on the reviewed commit
// itself), a client or a comparison, it reports false and the event records
// no delta size.
func (e *Engine) roundDelta(ctx context.Context, job *roundJob, rs *roundSetup) (roundDeltaSize, bool) {
	ctx = github.WithOp(ctx, opDeltaCheck) // github_cost.go
	reviewed := deref(job.pr.ReviewedSHA)
	if !sinceReview(rs.kind) || job.evalHead != "" || reviewed == "" || reviewed == rs.target {
		return roundDeltaSize{}, false
	}
	gh := e.gh(job.watch.PollIdentity)
	if gh == nil {
		return roundDeltaSize{}, false
	}
	m, err := e.measureRange(ctx, gh, job.repo, job.diffBase(), reviewed, rs.target)
	if err != nil {
		e.log.Info("round delta: compare failed; the round's start records no delta size", "pr", job.pr.ID, "err", err)
		return roundDeltaSize{}, false
	}
	e.withGit(job.repo, &m, reviewed, rs.target)
	size := m.size()
	return roundDeltaSize{Lines: size.Lines, Files: len(m.files()), Partial: !size.Readable()}, true
}

// hasOwnReview reports whether a review of pr by login, the identity
// posting now, or by one of its former identities is on record
// (previousReview): what a judge in a fresh session builds on.
func (e *Engine) hasOwnReview(ctx context.Context, pr store.PR, login string) bool {
	return e.previousReview(ctx, pr, login, e.formerLogins(ctx, pr)).ID != 0
}

// checkFresh settles a delta check, a local check (local_check.go) or a
// re-review of the same head (same_head.go) whose judge started without its
// conversation (the round's kind became a recovery; why says what made the
// session fresh): with a review of the PR's identities on record to build
// on (effort is effortCheck, hasOwnReview) the judge runs alone with the
// fresh session, which reads that review and its threads first (the
// recovery prompt with delta_check: round.delta_check_fresh;
// round.local_check_fresh; round.same_head_fresh). Without one it reports
// false, with round.delta_check_dropped (round.local_check_dropped,
// round.same_head_dropped): the round runs in full.
func (e *Engine) checkFresh(ctx context.Context, job *roundJob, rs *roundSetup, effort startEffort, why string) bool {
	subject := prSubject(job.repo, job.pr.Number)
	data := map[string]any{"kind": rs.kind, "reason": why}
	fresh, dropped, what, alone := "round.delta_check_fresh", "round.delta_check_dropped", "delta check", "the delta check"
	switch {
	case rs.delta != nil:
	case rs.localCheck:
		fresh, dropped, what, alone = "round.local_check_fresh", "round.local_check_dropped", "local check", "the local check"
	default:
		fresh, dropped, what, alone = "round.same_head_fresh", "round.same_head_dropped", "same head", "the judge alone"
	}
	if effort == effortCheck && rs.kind == pipeline.KindRecovery {
		e.event(ctx, "info", subject, fresh, what+" with a fresh judge session: "+why, data)
		return true
	}
	e.event(ctx, "info", subject, dropped,
		"a full round instead of "+alone+": the judge starts in a fresh session ("+why+"), with no review of this PR's identities on record to build on", data)
	return false
}

// judgeAlone is the first judge of roles (the one a round runs), alone.
func judgeAlone(roles []config.Role) []config.Role {
	if i := slices.IndexFunc(roles, func(r config.Role) bool { return r.Judge }); i >= 0 {
		return []config.Role{roles[i]}
	}
	return nil
}

// noteDeltaCheckRound records the delta check the PR's round runs
// (KVPRDeltaCheck), or that it runs none.
func (e *Engine) noteDeltaCheckRound(ctx context.Context, prID int64, dc *pipeline.DeltaCheck, target string) {
	if dc == nil {
		e.delKV(ctx, KVPRDeltaCheck(prID))
		return
	}
	if b, err := json.Marshal(DeltaCheckRound{Lines: dc.Lines, Files: len(dc.Files), Target: target}); err == nil {
		e.setKV(ctx, KVPRDeltaCheck(prID), string(b))
	}
}

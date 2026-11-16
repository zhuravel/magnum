package factory

// The look's CI workflow and re-run (DECISIONS "The factory's look starts
// the CI workflow and re-runs a run that started no job"; the port of the
// engine's fix_open_ci.go and ci_rerun.go, whose verdicts are fixwork's
// openMissingCI and openRerunVerdict). Where rule 11 finds that a required
// check did not run at the head of a PR the factory fixes, past settle_max
// with nothing running there, the look starts [[repo]] ci_dispatch's
// workflow on the PR's branch once for the head (lookDispatch, through the
// start after the factory's push shares: startCI, with R47's refusals, its
// record before the call and its identity, never the fixer's pane), and
// waits for its run, which the fix lane's tick reads (ciAwaitRun). The look's
// Actions calls for one PR in a tick go over one batch (ciBatch) as [[repo]]
// ci_dispatch_as, else the watch's poll identity, had at its first call
// (where a dedicated fixer App mints the batch's token) and released before
// the look's start of a fixer, and at its step's end at the latest. With
// [factory] fix off, or no CI client, the look starts nothing.

import (
	"cmp"
	"context"
	"fmt"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/textx"
)

// ciBatch is one batch of Actions calls as identity as, over ci (the
// engine's ciActions): its client is had at its first call (PRCI.Actions,
// where a dedicated fixer App mints a token for the batch), at most once,
// and end releases it (the minted token revoked). It runs on one goroutine.
type ciBatch struct {
	ci      PRCI
	as      string
	asked   bool
	gh      CIActionsClient
	err     error
	release func()
}

// client is the batch's client, had at its first call; later calls return
// the first's, so a batch mints once.
func (b *ciBatch) client(ctx context.Context) (CIActionsClient, error) {
	if b.asked {
		return b.gh, b.err
	}
	b.asked = true
	b.gh, b.release, b.err = b.ci.Actions(ctx, b.as)
	return b.gh, b.err
}

// end releases the batch's client (revokes the token minted for it), if it
// had one.
func (b *ciBatch) end() {
	if b.release != nil {
		b.release()
		b.release = nil
	}
}

// lookActs is the step's batch of Actions calls (ciBatch), as [[repo]]
// ci_dispatch_as, else the PR's watch's poll identity, begun at its first
// ask; nil without a CI client (Deps.CI), where the look calls no Actions
// API.
func (e *Engine) lookActs(s *lookStep) *ciBatch {
	if e.d.CI == nil {
		return nil
	}
	if s.acts == nil {
		w := s.c.in.w
		s.acts = &ciBatch{ci: e.d.CI, as: cmp.Or(e.cfg.CIDispatchAs(w.Repo), e.pollIdentity(w))}
	}
	return s.acts
}

// endActs ends the step's batch of Actions calls, if it began one: before
// the look starts a fixer (lookStart), and at the step's end.
func (s *lookStep) endActs() {
	if s.acts != nil {
		s.acts.end()
	}
}

// lookRuns reads the head's runs and re-runs the one that started no job
// when the verdict asks it (ReadRuns, Rerun; the engine's openCIRerun,
// about line 265 of its fix_open.go) and reports whether it acted, for the
// decision again. It does nothing yet and reports false.
func (e *Engine) lookRuns(context.Context, *lookStep) bool { return false }

// lookDispatch starts [[repo]] ci_dispatch's workflow on the branch of the
// step's PR, a required check of whose head did not run (the verdict's
// Dispatch, in the acts; the engine's openStartCI), in the step's batch,
// and reports whether it decided, for the decision again: startCI's start,
// its refusals (a PR that changes its own workflows or actions, a file list
// GitHub cut short, an unknown branch) and its record before the call, with
// the look's events (fix.open_ci_dispatch, _failed: GitHub's status alone,
// a 403 naming what the identity needs; _refused). Nothing starts with
// [factory] fix off, or without a CI client; a head whose file list magnum
// has not read yet is asked again at a later look.
func (e *Engine) lookDispatch(ctx context.Context, s *lookStep) bool {
	acts := e.lookActs(s)
	if acts == nil || !e.cfg.Factory.Fixes() {
		return false
	}
	w, wf := &s.c.in.w, s.f.CIWorkflow
	lead := fmt.Sprintf("%s: %s did not run at %s", workKey(*w), fixwork.MissingWhat(s.f.CI.Missing), textx.ShortSHA(s.f.PR.HeadSHA))
	if !e.startCI(ctx, w, s.c.look.FixCIPR, acts.client, acts.as, wf, ciWords{
		kind: "fix.open_ci_dispatch",
		refused: func(why string) string {
			return fmt.Sprintf("%s; the factory does not start %s as %s: %s", lead, wf, acts.as, why)
		},
		failed: func(why string) string {
			return fmt.Sprintf("%s; the factory's start of %s as %s failed: %s", lead, wf, acts.as, why)
		},
		started: func() string {
			return fmt.Sprintf("%s; the factory started %s on the PR's branch as %s", lead, wf, acts.as)
		},
	}) {
		return false
	}
	s.f.CIStart = w.CIDispatch
	return true
}

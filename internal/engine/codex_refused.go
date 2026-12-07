package engine

// A Codex refusal read before a Codex session of a PR starts or is renewed
// (DECISIONS "A Codex session starts on a PR only after its Codex sessions
// are read"): Codex never sees a PR again once it refused content of it
// (codex_flag.go). The pipeline reads a refusal at each turn's end
// (pipeline's helperRefusal, through agents' SessionRefusal) and the agents
// manager before each text (agents.RefusedError), but a session that gets
// no next text has no other reader: a helper that refused after its
// session's turn ended, then a cold judge (judge_fresh.go), a rotation after
// max_session_rounds (session_rotate.go) or a failed resume, and a new Codex
// session would see the PR again. So before a Codex role of a PR starts,
// resumed or fresh (ensureAgent, a failed resume's fresh start too), and
// before a Codex session is quit to be renewed (quitToRenew), every Codex
// session of the PR is read, in any state (prRefusal). A refusal there
// starts nothing: a round's setup ends refused (setupRefused) and the PR is
// flagged (onRefused). A session from before the PR's flag was last cleared by
// hand is not read: the clear is the operator's word that Codex may review
// the PR again.

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// prRefusal reads PR prID's Codex sessions of any state (Agents.SessionRefusal)
// and returns the first refusal one holds as an *agents.RefusedError, the
// refused session's row and role (nil: none). A session started before the
// PR's flag was last cleared by hand is not read. A registry that cannot be
// read is an error, so nothing starts on Codex without the read.
func (e *Engine) prRefusal(ctx context.Context, prID int64) error {
	ss, err := e.st.SessionsByPR(ctx, prID)
	if err != nil {
		return fmt.Errorf("read the PR's Codex sessions for a refusal: %w", err)
	}
	cleared, err := e.flagClearedAt(ctx, prID)
	if err != nil {
		return fmt.Errorf("read when the PR's Codex flag was cleared: %w", err)
	}
	for _, s := range ss {
		if !cleared.IsZero() && s.StartedAt.Before(cleared) {
			continue // the clear stands
		}
		if te, found := e.d.Agents.SessionRefusal(s); found {
			return &agents.RefusedError{Session: s.ID, Role: s.Role, End: te}
		}
	}
	return nil
}

// codexRefusal is prRefusal for a start of role on PR prID: only a Codex
// role reads (a role of another kind is the fallback Codex's refusal
// hands the work to).
func (e *Engine) codexRefusal(ctx context.Context, prID int64, kind string) error {
	if kind != agents.KindCodex {
		return nil
	}
	return e.prRefusal(ctx, prID)
}

// prRefusalOf is the Refusal err stands for when it holds an
// *agents.RefusedError (prRefusal's, or a text the agents manager did not
// type): the refused session's role, its newest run of PR prID, and the
// refusal's words (pipeline.RefusalOf). ok is false for any other error.
func (e *Engine) prRefusalOf(ctx context.Context, prID int64, err error) (pipeline.Refusal, bool) {
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	if !ok {
		return pipeline.Refusal{}, false
	}
	return pipeline.RefusalOf(err, e.sessionRun(ctx, prID, rerr.Session))
}

// sessionRun is the id of the newest run of PR prID that session id took
// ("" when none, or the runs cannot be read).
func (e *Engine) sessionRun(ctx context.Context, prID, id int64) string {
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		return ""
	}
	var last *store.Run
	for i := range runs {
		r := &runs[i]
		if r.SessionID != nil && *r.SessionID == id && (last == nil || r.CreatedAt.After(last.CreatedAt)) {
			last = r
		}
	}
	if last == nil {
		return ""
	}
	return last.ID
}

// setupRefused ends a round whose setup found a refusal in one of the PR's
// Codex sessions (prRefusal: before a Codex role started, or before a Codex
// session was quit to be renewed) as a round Codex refused: nothing started
// on Codex, the round's result is refused, and onRefused flags the PR.
func (e *Engine) setupRefused(ctx context.Context, job *roundJob, ref pipeline.Refusal) pipeline.RoundResult {
	pr, err := e.st.PRByID(ctx, job.pr.ID)
	if err != nil {
		pr = job.pr
	}
	head := cmp.Or(job.target, pr.HeadSHA)
	res := pipeline.RoundResult{Outcome: pipeline.OutcomeRefused, TargetSHA: head, Refusal: &ref, Error: ref.Sentence()}
	e.event(ctx, "warn", prSubject(job.repo, pr.Number), "engine.setup_refused",
		fmt.Sprintf("round setup: %s holds a Codex refusal (%s): no Codex session starts, and the round ends refused", ref.Role, ref.Detail),
		map[string]any{"role": ref.Role, "run": ref.RunID})
	e.onRefused(ctx, job, pr, pipeline.RoundInput{TargetSHA: head}, res, []string{store.PRClaiming, store.PRReviewing})
	return res
}

// CodexRefusal is the refusal one of PR prID's Codex sessions holds, read
// as before a Codex session of the PR starts (prRefusal): the refused
// session's role, its newest run and the refusal's words. evalrun reads it
// once a local round's agents are closed. ok is false when none holds one;
// a registry that cannot be read is an error.
func (e *Engine) CodexRefusal(ctx context.Context, prID int64) (pipeline.Refusal, bool, error) {
	err := e.prRefusal(ctx, prID)
	if err == nil {
		return pipeline.Refusal{}, false, nil
	}
	if ref, ok := e.prRefusalOf(ctx, prID, err); ok {
		return ref, true, nil
	}
	return pipeline.Refusal{}, false, err
}

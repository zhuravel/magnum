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
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// prRefusal reads PR prID's Codex sessions of any state (Agents.SessionRefusal)
// and returns the first refusal one holds as an *agents.RefusedError, the
// refused session's row and role (nil: none). A session started before the
// PR's flag was last cleared by hand is not read. A registry that cannot be
// read is an error, so nothing starts on Codex without the read, and so is
// a session whose refusals cannot be read (agents' SessionRefusal's error:
// a rollout that cannot be read; the T6 fix-1 review's P3-4) when no other
// holds a refusal.
func (e *Engine) prRefusal(ctx context.Context, prID int64) error {
	ss, err := e.st.SessionsByPR(ctx, prID)
	if err == nil {
		err = e.readFault("sessions")
	}
	if err != nil {
		return fmt.Errorf("read the PR's Codex sessions for a refusal: %w", err)
	}
	cleared, err := e.flagClearedAt(ctx, prID)
	if err == nil {
		err = e.readFault("cleared")
	}
	if err != nil {
		return fmt.Errorf("read when the PR's Codex flag was cleared: %w", err)
	}
	var unread error
	for _, s := range ss {
		if !cleared.IsZero() && s.StartedAt.Before(cleared) {
			continue // the clear stands
		}
		te, found, err := e.d.Agents.SessionRefusal(s)
		if found {
			return &agents.RefusedError{Session: s.ID, Role: s.Role, End: te}
		}
		if err != nil && unread == nil {
			unread = fmt.Errorf("whether %s's Codex session %d holds a refusal is unknown: %w", s.Role, s.ID, err)
		}
	}
	return unread
}

// readFault is the store error a test injects into read, one of
// prRefusal's reads (refusalFault): nil in a daemon.
func (e *Engine) readFault(read string) error {
	e.flagMu.Lock()
	f := e.refusalFault
	e.flagMu.Unlock()
	if f == nil {
		return nil
	}
	return f(read)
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

// resumeHoldsRefusal reports whether conversation resume ("" for none),
// which Codex role role of PR prID would resume, holds a Codex refusal:
// the role's sessions that name it are read (Agents.SessionRefusal)
// whatever the PR's flag says now. prRefusal passes over a session from
// before a clear of the flag, the operator's word that Codex may work on
// the PR again; that word never reopens the conversation Codex refused, so
// the role starts fresh instead (the T6 fix-1 review's P3-1). A registry
// that cannot be read is an error, and so is such a session whose
// refusals cannot be read.
func (e *Engine) resumeHoldsRefusal(ctx context.Context, prID int64, role config.Role, resume string) (bool, error) {
	if resume == "" || role.AgentKind() != agents.KindCodex {
		return false, nil
	}
	ss, err := e.st.SessionsByPR(ctx, prID)
	if err == nil {
		err = e.readFault("sessions")
	}
	if err != nil {
		return false, fmt.Errorf("read the conversation to resume for a Codex refusal: %w", err)
	}
	var unread error
	for _, s := range ss {
		if s.Role != role.Name || deref(s.SessionID) != resume {
			continue
		}
		_, found, err := e.d.Agents.SessionRefusal(s)
		if found {
			return true, nil
		}
		if err != nil && unread == nil {
			unread = fmt.Errorf("whether the conversation to resume holds a Codex refusal is unknown: %w", err)
		}
	}
	return false, unread
}

// prRefusalOf is the Refusal err stands for when it holds an
// *agents.RefusedError (prRefusal's, or a text the agents manager did not
// type): the refused session's role, its newest run of PR prID, the
// refusal's words and, for a session that is not one of the PR's own rows,
// where it is (pipeline.RefusalOf: the PR a stack links to it, or the
// other registry and the session's id there). A session of another
// registry (the factory's agents store, which the agents manager's gate
// reads too, or this registry's row of a linked PR, which the review
// daemon's reader names so) names no run of the PR. ok is false for any
// other error.
func (e *Engine) prRefusalOf(ctx context.Context, prID int64, err error) (pipeline.Refusal, bool) {
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	if !ok {
		return pipeline.Refusal{}, false
	}
	run := ""
	if rerr.Own() {
		run = e.sessionRun(ctx, prID, rerr.Session)
	}
	return pipeline.RefusalOf(err, run)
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
// session was quit to be renewed; the agents manager's gate, which reads
// the PR's whole work) as a round Codex refused: nothing started on Codex,
// the round's result is refused, and onRefused flags the PR. Its event
// names where the refused session is when it is not one of the PR's own
// rows (Refusal.Who: the T6 fix-5 review's P3-1).
func (e *Engine) setupRefused(ctx context.Context, job *roundJob, ref pipeline.Refusal) pipeline.RoundResult {
	pr, err := e.st.PRByID(ctx, job.pr.ID)
	if err != nil {
		pr = job.pr
	}
	head := cmp.Or(job.target, pr.HeadSHA)
	res := pipeline.RoundResult{Outcome: pipeline.OutcomeRefused, TargetSHA: head, Refusal: &ref, Error: ref.Sentence()}
	e.event(ctx, "warn", prSubject(job.repo, pr.Number), "engine.setup_refused",
		fmt.Sprintf("round setup: %s holds a Codex refusal (%s): no Codex session starts, and the round ends refused", ref.Who(), ref.Detail),
		map[string]any{"role": ref.Role, "run": ref.RunID, "where": ref.Where})
	e.onRefused(ctx, job, pr, pipeline.RoundInput{TargetSHA: head}, res, []string{store.PRClaiming, store.PRReviewing})
	return res
}

// refusedJob flags PR pr for ref, Codex's refusal met by a job outside a
// review round (by: the fix loop, the whiteboard, the staging resolver, the
// retro) at head: a Codex agent's start that found it in the PR's Codex
// sessions (codexRefusal), or a text the agents manager did not type
// (agents.RefusedError). The flag is a refused round's (onRefused), so
// Codex never works on the PR again: the job ends as on any failure, and
// the tick it asks for takes a waiting PR out of line (holdFlagged) and
// parks the PR's agents (releaseFlagged). A flag it cannot write is kept in
// memory and written again every tick, as onRefused's.
func (e *Engine) refusedJob(ctx context.Context, repo store.Repo, w *config.Watch, pr store.PR, head, by string, ref pipeline.Refusal) {
	ctx = context.WithoutCancel(ctx)
	f := CodexFlag{Kind: ref.Kind, Role: ref.Role, Run: ref.RunID, Head: head, Detail: ref.DetailWhere(), At: e.now().UTC(),
		By: by, Fallback: e.refusalFallback(w, ref.Kind)}
	if err := e.setCodexFlag(ctx, pr.ID, f); err != nil {
		e.keepUnwritten(pr.ID, f)
		e.log.Warn("flag a refused PR: the write failed; the flag holds the PR and is written again every tick", "pr", pr.ID, "err", err)
	}
	defer e.Kick()
	who := ref.Who()
	if ref.RunID != "" {
		who += ", run " + ref.RunID
	}
	e.sayFlagged(ctx, repo, pr, f, fmt.Sprintf("%s refused %s's work: content flagged as a cybersecurity risk (%s)", f.Who(), by, who))
}

// retroRefused flags the PR of err's refusal, which the retro's classifier
// met classifying job: the PR of the job whose text its session was given
// last (retroRefusal), else job's, at its newest reviewed commit. The
// classifier's runs are in the retro's scratch registry.
func (e *Engine) retroRefused(ctx context.Context, job ClassifyJob, err error) {
	of, run := job, ""
	if rr, ok := errors.AsType[*retroRefusal](err); ok {
		of, run = rr.job, rr.run
	}
	ref, ok := pipeline.RefusalOf(err, run)
	if !ok {
		return
	}
	head := of.PR.HeadSHA
	if n := len(of.ReviewedSHAs); n > 0 {
		head = of.ReviewedSHAs[n-1]
	}
	e.refusedJob(ctx, of.Repo, e.cfg.WatchFor(of.Repo.FullName()), of.PR, head, "the retro", ref)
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

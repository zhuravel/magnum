package pipeline

// A refusal (agents.HealthRefused; DECISIONS "A Codex safety warning ends
// the round and flags the PR"): a role's turn ended on its provider's safety
// warning about the content, Codex's "This content was flagged for possible
// cybersecurity risk" (the kind's health_patterns refused, read from the
// pane after the turn's prompt; when the pane scrolled past it, from the
// turn's error in the session's Codex rollout, Agents.TurnError). Codex
// may block an account it takes for a cyber abuser, so nothing about the
// PR is tried again: the round ends at once, whoever was refused. A refused
// reviewer or own pass cancels the stages with a *refusedError (the other
// roles are interrupted and their runs abandoned, as a lost judge's round
// does), a refused judge turn (candidates, single prompt, continue) is a
// final verdict with no nudge, and RoundResult.Refusal names the role and
// the run. The engine flags the PR (engine.CodexFlag).
//
// A helper agent (a Codex sub-agent the role's session spawned) runs in a
// rollout of its own, and its refusal leaves the session's turn ending ok:
// every ended turn of a reviewer, the own pass and the judge is checked for
// one first (helperRefusal), so a refused helper ends the round as its
// session's refusal would, whatever report or review the turn left. A
// helper that refused after its session's last turn is read before the
// session's next text, which the agents manager then never types
// (agents.RefusedError): a prompt, a time-up or a judge's turn refused so
// ends the round as refused too (sendRefusal).
//
// A read of a session's refusals that cannot tell (its rollouts cannot be
// read: agents.ErrRefusalUnknown, or SessionRefusal's error) is never
// clear (the T6 fix-1 review's P3-4): at a turn's end, or as a text the
// agents manager did not type, it ends the round with an error
// (refusalUnknownError, ReportRefusalUnknown), so no other Codex role goes
// on with the PR, and nothing flags it: the next round's setup reads the
// PR's Codex sessions again before any Codex role starts.

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
)

// Refusal is who was refused in which run (RoundResult.Refusal).
type Refusal struct {
	Role   string // the role whose turn was refused
	Kind   string // its agent kind (config.Role.AgentKind): whose provider refused it
	RunID  string // the refused turn's run
	Detail string // the pane line, or the rollout's message (redacted)
	// Where names where the refused session is when it is not a row of the
	// PR's own in the reading manager's registry (agents.RefusedError.Where):
	// the PR a stack links to it ("of talkable/talkable#7, which a stack
	// links to it"), else another registry and the session's id there
	// ("(session 3 in the factory's agents store)", a factory row of a task
	// that published the PR too, whose session the PR's clear passes over);
	// "" for a row of the PR's own in that registry (the T9 review's P3-5).
	Where string
}

// Who is the refused role, and where its session is when Where names it:
// "codex-judge of talkable/talkable#7, which a stack links to it".
func (r Refusal) Who() string {
	if r.Where == "" {
		return r.Role
	}
	return r.Role + " " + r.Where
}

// DetailWhere is the refusal's words (Detail) after where the refused
// session is when Where names it (Who), the words the PR's flag keeps (the
// T6 fix-5 review's P3-1).
func (r Refusal) DetailWhere() string {
	if r.Where == "" {
		return r.Detail
	}
	return r.Who() + ": " + r.Detail
}

// Sentence is the round's error and the PR's last error: "Codex refused the
// review: content flagged as a cybersecurity risk (codex-judge, run r-…)".
func (r Refusal) Sentence() string {
	if r.RunID == "" { // a refusal read before a start (RefusalOf): no run of the session's names it
		return fmt.Sprintf("%s refused the review: content flagged as a cybersecurity risk (%s)", agents.KindName(r.Kind), r.Who())
	}
	return fmt.Sprintf("%s refused the review: content flagged as a cybersecurity risk (%s, run %s)", agents.KindName(r.Kind), r.Who(), r.RunID)
}

// RefusalOf is the Refusal err stands for when it holds an
// *agents.RefusedError: a text, or a start of a Codex role (the engine's
// read of a PR's Codex sessions before one starts), that never reached
// Codex because a Codex session of the PR holds a refusal. It names the
// refused session's role, run runID ("" when none is known), the
// refusal's words, a helper's naming the helper (sendRefusal), and where
// the session is when it is not a row of the PR's own in the reading
// manager's registry (RefusedError.Where). ok is false for any other error.
func RefusalOf(err error, runID string) (Refusal, bool) {
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	if !ok {
		return Refusal{}, false
	}
	h, _ := sendRefusal(err)
	return Refusal{Role: rerr.Role, Kind: agents.KindCodex, RunID: runID, Detail: h.Detail, Where: rerr.Where()}, true
}

// refusedError is the cause of a stage context a refused turn cancelled,
// and what reviewers returns then: the round ends refused.
type refusedError struct{ r Refusal }

func (e *refusedError) Error() string { return e.r.Sentence() }

// refusalUnknownError is the cause of a stage context a role's turn
// cancelled when whether Codex refused in its session is unknown
// (ReportRefusalUnknown), and what reviewers returns then: the round ends
// with this error.
type refusalUnknownError struct{ role, detail string }

func (e *refusalUnknownError) Error() string {
	return fmt.Sprintf("whether Codex refused %s's work is unknown (%s): the round ends, and Codex gets nothing more of it", e.role, e.detail)
}

// unknownOf is the refusalUnknownError of rep, a report whose session's
// refusals could not be read.
func unknownOf(rep RoleReport) *refusalUnknownError {
	return &refusalUnknownError{role: rep.Role, detail: rep.Detail}
}

// refusal is the Refusal of role's run runID, refused as h says.
func refusal(role config.Role, runID string, h agents.Health) Refusal {
	return Refusal{Role: role.Name, Kind: role.AgentKind(), RunID: runID, Detail: h.Detail}
}

// reportRefusal is the Refusal a refused report stands for.
func reportRefusal(rep RoleReport) Refusal {
	return Refusal{Role: rep.Role, Kind: rep.Kind, RunID: rep.RunID, Detail: rep.Detail}
}

// refuseStages cancels the round's stages when rep is a refusal, or a
// turn whose session's refusals could not be read, so the round ends at
// once (the first refusal is the one named).
func refuseStages(cancel context.CancelCauseFunc, rep RoleReport) {
	if cancel == nil {
		return
	}
	switch rep.Status {
	case string(agents.HealthRefused):
		cancel(&refusedError{reportRefusal(rep)})
	case ReportRefusalUnknown:
		cancel(unknownOf(rep))
	}
}

// rolloutRefusal reads the error role's ended turn (run) recorded in its
// Codex rollout, or one of a helper agent the session spawned
// (Agents.TurnError): a refusal when its codex_error_info is cyber_policy
// or its message matches the kind's refused patterns. ok is false otherwise
// (no rollout, another error, none).
func (rd *round) rolloutRefusal(ctx context.Context, role config.Role, run store.Run) (agents.Health, bool) {
	te, ok := rd.r.Agents.TurnError(context.WithoutCancel(ctx), run)
	if !ok {
		return agents.Health{}, false
	}
	return rd.turnRefusal(role, te)
}

// turnRefusal is the refusal te stands for, if it is one; the detail names
// the helper agent it came from.
func (rd *round) turnRefusal(role config.Role, te agents.TurnError) (agents.Health, bool) {
	h := agents.Health{Kind: agents.HealthRefused, Detail: execx.Redact(te.Message)}
	if te.Info != agents.CodexCyberPolicy {
		if h = rd.classify(role.AgentKind(), te.Message); h.Kind != agents.HealthRefused {
			return agents.Health{}, false
		}
	}
	if te.Helper != "" {
		h.Detail = "helper agent " + te.Helper + ": " + h.Detail
	}
	return h, true
}

// sendRefusal is the refusal err stands for when the agents manager typed
// nothing into a role's Codex session because the session holds one
// (agents.RefusedError: a helper agent that refused after the session's
// last turn, which no read had seen; DECISIONS "Nothing is typed into a
// Codex session that holds a refusal"): the round ends refused as the
// turn's own refusal would. ok is false for any other error.
func sendRefusal(err error) (agents.Health, bool) {
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	if !ok {
		return agents.Health{}, false
	}
	return refusedHealth(rerr.End), true
}

// refusedHealth is the refused Health of Codex's refusal te, read outside
// the turn's own error: its words, redacted, a helper's naming the helper.
func refusedHealth(te agents.TurnError) agents.Health {
	h := agents.Health{Kind: agents.HealthRefused, Detail: execx.Redact(te.Message)}
	if te.Helper != "" {
		h.Detail = "helper agent " + te.Helper + ": " + h.Detail
	}
	return h
}

// sendRefused makes rep, the report of a role's turn whose text Submit or
// Tell did not type, a refusal when err is one (sendRefusal), and reports
// whether it did. (A text not typed because whether the session holds a
// refusal is unknown is ReportRefusalUnknown already: refusedStatus.)
func sendRefused(err error, rep *RoleReport) bool {
	h, ok := sendRefusal(err)
	if !ok {
		return false
	}
	rep.Status, rep.Detail, rep.Health = string(h.Kind), h.Detail, &h
	return true
}

// sendHeld reports whether err is a text the agents manager did not type
// into a Codex session for its refusals: one it holds
// (agents.ErrCodexRefused), or whether it holds one is unknown
// (agents.ErrRefusalUnknown). Either ends the round.
func sendHeld(err error) bool {
	return errors.Is(err, agents.ErrCodexRefused) || errors.Is(err, agents.ErrRefusalUnknown)
}

// helperRefusal reads the rollouts of the helper agents (Codex sub-agents)
// the session of role's run spawned for a refusal of a turn one of them
// ended within the run (DECISIONS "A refused helper agent ends the round"):
// a refused helper leaves the session's own turn ending ok, so a turn whose
// report or review is there is still a refused one. The turn's error read
// (Agents.TurnError) knows the run's own helpers alone, so the session's
// refusals are read too (Agents.SessionRefusal): a helper's own helper
// refused within the turn, at any depth, or a refusal of the session no
// read saw before (DECISIONS "A Codex session starts on a PR only after its
// Codex sessions are read"). ok is false for a session of another kind, a
// run without helpers, and a session that holds no refusal. unread is set,
// with ok false, when the session's refusals could not be read
// (Agents.SessionRefusal's error): whether Codex refused is unknown.
func (rd *round) helperRefusal(ctx context.Context, role config.Role, run store.Run) (h agents.Health, ok bool, unread error) {
	if te, ok := rd.r.Agents.TurnError(context.WithoutCancel(ctx), run); ok && te.Helper != "" {
		if h, ok := rd.turnRefusal(role, te); ok {
			return h, true, nil
		}
	}
	return rd.sessionRefusal(ctx, role, run)
}

// sessionRefusal is the refusal Codex recorded anywhere in the session of
// run (Agents.SessionRefusal), as a refused Health whose detail names the
// helper it came from; ok is false for a run with no session, a session of
// another kind and one that holds none, and unread is the read's error
// when it cannot tell. For a Codex role, a registry read of the run or its
// session that fails (any error but not found) cannot tell either.
func (rd *round) sessionRefusal(ctx context.Context, role config.Role, run store.Run) (h agents.Health, ok bool, unread error) {
	codex := role.AgentKind() == agents.KindCodex
	if run.SessionID == nil {
		cur, err := rd.r.Store.RunByID(context.WithoutCancel(ctx), run.ID)
		if err != nil && codex && !errors.Is(err, store.ErrNotFound) {
			return agents.Health{}, false, fmt.Errorf("read run %s for its Codex session: %w", run.ID, err)
		}
		if err == nil {
			run = cur
		}
	}
	if run.SessionID == nil {
		return agents.Health{}, false, nil
	}
	s, err := rd.r.Store.SessionByID(context.WithoutCancel(ctx), *run.SessionID)
	switch {
	case err == nil:
	case codex && !errors.Is(err, store.ErrNotFound):
		return agents.Health{}, false, fmt.Errorf("read the Codex session %d: %w", *run.SessionID, err)
	default: // no session of the run's, or no Codex one: no read to make
		return agents.Health{}, false, nil
	}
	te, found, err := rd.r.Agents.SessionRefusal(s)
	if !found {
		return agents.Health{}, false, err
	}
	return refusedHealth(te), true, nil
}

// helperRefused makes rep, the report of role's ended run, a refusal when
// a helper agent of it was refused (helperRefusal), or a turn whose
// session's refusals could not be read (ReportRefusalUnknown), and reports
// whether it did: checkReport's first check, for the reviewers and the
// judge's own pass, whose report file a refused helper does not keep from
// being written.
func (rd *round) helperRefused(ctx context.Context, role config.Role, run store.Run, rep *RoleReport) bool {
	h, ok, unread := rd.helperRefusal(ctx, role, run)
	switch {
	case ok:
		rep.Status, rep.Detail, rep.Health = string(h.Kind), h.Detail, &h
	case unread != nil:
		rep.Status, rep.Detail = ReportRefusalUnknown, execx.Redact(unread.Error())
	}
	return ok || unread != nil
}

// helperRefusedVerdict is the final verdict of a judge turn t that was
// sent when a helper agent of it was refused (helperRefusal): the round
// ends refused before verification looks for the review, which a judge may
// post after its helper's refusal (it stays posted). When whether Codex
// refused is unknown, the round ends with that error, nothing flagged.
func (rd *round) helperRefusedVerdict(ctx context.Context, t turn) (verdict, bool) {
	h, ok, unread := rd.helperRefusal(ctx, rd.judge, t.run)
	switch {
	case ok:
		ref := refusal(rd.judge, t.run.ID, h)
		return verdict{final: true, outcome: OutcomeRefused, refusal: &ref, err: &refusedError{ref}}, true
	case unread != nil:
		err := &refusalUnknownError{role: rd.judge.Name, detail: execx.Redact(unread.Error())}
		return verdict{final: true, outcome: OutcomeError, err: err}, true
	}
	return verdict{}, false
}

// shellRefusal reads a shell role's output for its tool's refusal: the pane
// after this run's command line, then the last lines of a captured stdout
// (a refusal printed by a command that still exited 0 is no report).
func (rd *round) shellRefusal(ctx context.Context, role config.Role, run store.Run, path, anchor string) (agents.Health, bool) {
	if h := rd.paneHealth(ctx, role, run, anchor); h.Kind == agents.HealthRefused {
		return h, true
	}
	if role.Capture != config.CaptureStdout {
		return agents.Health{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return agents.Health{}, false
	}
	if h := rd.classify(role.AgentKind(), tailLines(string(b), transcriptTail)); h.Kind == agents.HealthRefused {
		return h, true
	}
	return agents.Health{}, false
}

// refused ends the round on a refusal the stages found (a reviewer, the
// judge's own pass).
func (rd *round) refused(ctx context.Context, r Refusal) (RoundResult, error) {
	rd.mu.Lock()
	rd.res.Refusal = &r
	rd.mu.Unlock()
	rd.refusedEvent(ctx, r)
	return rd.done(ctx, OutcomeRefused, &refusedError{r})
}

// refusedEvent records the refusal (round.refused).
func (rd *round) refusedEvent(ctx context.Context, r Refusal) {
	rd.event(ctx, "error", "round.refused",
		fmt.Sprintf("%s: %s; the round ends, nothing about the PR is tried again", r.Sentence(), r.Detail),
		map[string]any{"role": r.Role, "kind": r.Kind, "run": r.RunID})
}

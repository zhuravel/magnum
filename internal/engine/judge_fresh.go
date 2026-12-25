package engine

// A judge whose prompt cache has gone cold starts fresh (DECISIONS "A cold
// judge starts in a fresh session"): Codex's prompt cache lasts about 1.5
// hours and sessions parked after 2 then, so 25 of 39 resumed judge turns
// started cold, their first turn re-reading the whole conversation uncached
// (4.7M tokens in 2.3 days); the idle park now takes a live judge at
// judge_fresh_after (park.go). A judge whose last turn on the PR ended
// longer than [pipeline] judge_fresh_after ago starts the next round in a
// fresh session instead, through the path a lost session takes: a
// re-review becomes a recovery, whose prompt reads the earlier reviews and
// threads from GitHub, and a delta check or a same-head re-review runs with
// a fresh judge (checkFresh). Only the judge; the reviewers keep their
// conversations, and a continue finishes its paused turn where it was.

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// coldJudge reports whether the round's judge starts in a fresh session
// because its conversation's prompt cache has gone cold: judge_fresh_after
// is set, the round is not a continue, the judge has a conversation to
// resume (a live session, or ResumeID's) and its last turn on the PR ended
// longer than judge_fresh_after ago (judgeLastTurn). A live judge is quit
// first, which parks its conversation, and starts fresh once herdr no
// longer lists the quit agent (quitAgentGone); an agent that works or is
// blocked and one Quit cannot stop are resumed as before. One herdr keeps
// listing fails the setup as busy (agents.ErrBusy: retried after
// busyRetry, uncharged), since resuming the judge would adopt the quitting
// agent under the role's name and lose it, the loss quitAgentGone exists
// for. A cold re-review's judge starts and works at its rereview effort
// (judgeEffort, pipeline.RoundInput.ColdJudge). why says why, for
// checkFresh; the decision is a round.judge_fresh_cold event with the idle
// time.
//
// A live Codex judge that never took a prompt (agents' TookNoPrompt: no
// session id and no rollout longer than agents.RecoverIDAfter after its
// last prompt) is cold whatever its idle time and judge_fresh_after
// (DECISIONS "A Codex judge that never took a prompt starts fresh"): its
// prompts stall the same way again, and with no rollout no turn runs in it
// that the quit could cut. Its event says why, with reason no_rollout.
func (e *Engine) coldJudge(ctx context.Context, job *roundJob, rs *roundSetup) (cold bool, why string, err error) {
	if job.kind == kindContinue || e.d.Agents == nil {
		return false, "", nil
	}
	i := slices.IndexFunc(rs.toRun, func(r config.Role) bool { return r.Judge && r.IsAgent() })
	if i < 0 {
		return false, "", nil
	}
	judge, pr := rs.toRun[i], job.pr
	live, err := e.st.LiveSessionByPRRole(ctx, pr.ID, judge.Name)
	isLive := err == nil && live.State == store.SessionLive && deref(live.AgentName) != ""
	if isLive && e.d.Agents.TookNoPrompt(ctx, live) {
		return e.blindJudge(ctx, job, live)
	}
	after := e.cfg.Pipeline.JudgeFreshAfter.Duration
	if after <= 0 {
		return false, "", nil
	}
	last := e.judgeLastTurn(ctx, pr.ID, judge)
	idle := e.now().Sub(last)
	if last.IsZero() || idle <= after {
		return false, "", nil
	}
	if !isLive {
		if id, _ := e.d.Agents.ResumeID(ctx, pr.ID, agents.Role(judge.Name)); id == "" {
			return false, "", nil // nothing to resume: the judge starts fresh anyway
		}
	} else if quit, err := e.quitToRenew(ctx, live, "cold judge"); !quit || err != nil {
		return false, "", err
	}
	ended := fmt.Sprintf("last turn ended %s ago (judge_fresh_after %s)", humanDuration(idle.Round(time.Minute)), humanDuration(after))
	e.event(ctx, "info", prSubject(job.repo, pr.Number), "round.judge_fresh_cold",
		"the judge starts in a fresh session: its "+ended+", so its prompt cache is cold",
		map[string]any{"idle_seconds": int64(idle.Seconds()), "last_turn_at": last.UTC().Format(time.RFC3339),
			"fresh_after": after.String(), "kind": job.kind, "was_live": isLive})
	return true, "the judge's " + ended, nil
}

// blindJudge is coldJudge for live judge session s, which never took a
// prompt: it is quit (quitToRenew; a refusal keeps it for the round, as a
// cold judge's) and the round starts a fresh one.
func (e *Engine) blindJudge(ctx context.Context, job *roundJob, s store.Session) (bool, string, error) {
	if quit, err := e.quitToRenew(ctx, s, "cold judge"); !quit || err != nil {
		return false, "", err
	}
	sent := e.now().Sub(*s.LastPromptAt)
	e.event(ctx, "info", prSubject(job.repo, job.pr.Number), "round.judge_fresh_cold",
		fmt.Sprintf("the judge starts in a fresh session: its Codex session never took a prompt (no session id and no rollout %s after its last prompt)",
			humanDuration(sent.Round(time.Minute))),
		map[string]any{"reason": "no_rollout", "session": s.ID, "last_prompt_at": s.LastPromptAt.UTC().Format(time.RFC3339),
			"kind": job.kind, "was_live": true})
	return true, "the judge's Codex session never took a prompt", nil
}

// quitToRenew quits the live agent of session s so that its role starts in
// a fresh session (coldJudge, rotateSessions); Quit parks the conversation,
// history kept. It reports false, the session kept for the round, when the
// agent works or is blocked, or Quit cannot stop it (logged); an error
// (agents.ErrBusy: the setup is retried after busyRetry, uncharged) when
// herdr keeps listing the quit agent, which a start under the role's name
// would adopt and lose (quitAgentGone); an *agents.RefusedError, nothing
// quit, when s is a Codex session and one of the PR's Codex sessions holds
// a refusal (prRefusal: the round ends refused). what names the caller in
// the log and the error.
func (e *Engine) quitToRenew(ctx context.Context, s store.Session, what string) (bool, error) {
	// codex_refused.go: a Codex session is renewed only once none of the
	// PR's Codex sessions holds a refusal; one that does ends the round.
	if err := e.codexRefusal(ctx, s.PRID, deref(s.AgentKind)); err != nil {
		return false, err
	}
	switch herdr.Status(deref(s.AgentStatus)) {
	case herdr.StatusWorking, herdr.StatusBlocked:
		return false, nil
	}
	if err := e.d.Agents.Quit(ctx, s); err != nil {
		e.log.Warn(what+": quit failed; resuming it", "pr", s.PRID, "role", s.Role, "err", err)
		return false, nil
	}
	if !e.quitAgentGone(ctx, s) {
		return false, fmt.Errorf("%s: herdr still lists the agent %s it quit, which a start would adopt: %w", what, deref(s.AgentName), agents.ErrBusy)
	}
	return true, nil
}

// How long quitToRenew waits for herdr to drop the agent it quit
// (quitAgentGone): quitGoneChecks snapshots quitGonePoll apart, about 10 s.
const (
	quitGonePoll   = 500 * time.Millisecond
	quitGoneChecks = 20
)

// quitAgentGone waits until herdr no longer lists the agent of session s,
// which Quit just stopped. herdr may still list a quitting agent for a
// moment, and a fresh start under the same name adopts it
// (agents.StartAgent): of the 3 cold judges that were live, 2 adopted the
// quitting agent and lost it within a minute. A name still listed after
// quitGoneChecks snapshots may be held by a launch that never came up
// (talkable#11932: launch_pending over an idle shell, for hours), which
// herdr drops only with its pane: the agents clear it then
// (agents.Manager.ClearDeadLaunch, which replaces s's pane when the launch
// held it). It reports false when the name is still listed and nothing was
// cleared, or herdr could not say: the caller fails the setup as busy, and
// the round's next attempt finds the judge parked.
func (e *Engine) quitAgentGone(ctx context.Context, s store.Session) bool {
	name := deref(s.AgentName)
	if name == "" || e.d.Herdr == nil {
		return true
	}
	for i := 1; ; i++ {
		if snap, err := e.d.Herdr.Snapshot(ctx); err == nil {
			if snap.Unknown(deref(s.HerdrPaneID)) {
				return false // its destination did not answer: herdr could not say
			}
			if _, listed := snap.AgentByName(name); !listed {
				return true
			}
		}
		if i >= quitGoneChecks {
			break
		}
		if e.d.Sleep(ctx, quitGonePoll) != nil {
			return false
		}
	}
	cleared, err := e.d.Agents.ClearDeadLaunch(ctx, s)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "clear a launch that never came up", "pr", s.PRID, "role", s.Role)
	}
	return cleared
}

// judgeLastTurn is when the PR's last turn of judge ended (its run rows'
// ended_at, under the role's name or an alias); zero when none ended. Only
// a run that reached the judge (submitted_at) is a turn: a prompt refused
// before it was sent ends its run too, and the conversation it never
// reached stays as cold as it was.
func (e *Engine) judgeLastTurn(ctx context.Context, prID int64, judge config.Role) time.Time {
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		e.log.Warn("cold judge: runs", "pr", prID, "err", err)
		return time.Time{}
	}
	var last time.Time
	for _, r := range runs {
		if r.SubmittedAt != nil && r.EndedAt != nil && r.EndedAt.After(last) && judge.Matches(r.Role) {
			last = *r.EndedAt
		}
	}
	return last
}

package engine

// A round can fail on a fault of its agent rather than of the PR: herdr
// never registered the judge its start launched (agent_not_ready), or the
// agent or its pane went away. On 2026-12-09 talkable#12230's rounds failed
// that way three times on one head, the PR parked in needs_attention, and
// it waited 456 minutes overnight until a push moved its head: nothing
// tried again. retryParked does not, as the build, config and prompts were
// the same. So such a park gets one more round in fresh sessions once the
// daemon restarted or 30 minutes passed since its last attempt, at most
// once per head (DECISIONS "A round parked on an agent fault runs once
// more").

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
)

// eventAgentFaultRetried is recorded (info) under a PR that a failed round
// parked on an agent fault when it goes back in line for one more round.
const eventAgentFaultRetried = "pr.retried_agent_fault"

// agentFaultWait is how long after its last attempt failed a PR parked on
// an agent fault waits for its one more round without a restart.
const agentFaultWait = 30 * time.Minute

// kvPRAgentFaultRetry holds the head a PR's agent-fault retry ran on: one
// per head.
func kvPRAgentFaultRetry(prID int64) string { return fmt.Sprintf("pr.%d.agent_fault_retry", prID) }

// agentFaults are the marks of an agent's fault in a round's error: herdr's
// codes for an agent that never came up or went away, and the errors of a
// session or pane that is gone.
var agentFaults = []string{herdr.CodeAgentNotReady, herdr.CodeAgentNotFound, herdr.CodePaneNotFound,
	agents.ErrNoSession.Error(), terminal.ErrGone.Error()}

// agentFaultOf is the agent fault msg, the message of a failed round's park
// (retryOrAttention: "3 attempts on <head>: <outcome>: <error>"), names on
// head; "" when msg parks another head or names no such fault.
func agentFaultOf(msg, head string) string {
	if !strings.Contains(msg, " attempts on "+textx.ShortSHA(head)+": ") {
		return ""
	}
	for _, f := range agentFaults {
		if strings.Contains(msg, f) {
			return f
		}
	}
	return ""
}

// retryAgentFaults puts back in line, for one more round in fresh sessions,
// each open PR a failed round parked (attention.KindFailed) on an agent
// fault of its head (agentFaultOf), once restarted (the start) or once
// agentFaultWait passed since its last round failed (attentionRun.At), and only once per
// head (kvPRAgentFaultRetry): it goes back with one attempt left, so a
// second fault parks it again. One eventAgentFaultRetried per PR. A PR with
// a Codex flag and one the watch no longer accepts stay parked.
func (e *Engine) retryAgentFaults(ctx context.Context, restarted bool) {
	if e.d.DryRun {
		return
	}
	prs, err := e.st.ListPRs(ctx, store.PRFilter{States: []string{store.PRNeedsAttention}})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "retry PRs parked on an agent fault")
		return
	}
	now := e.now()
	for _, pr := range prs {
		if why, _ := e.getKV(ctx, KVPRAttention(pr.ID)); why != attention.KindFailed || pr.GHState != store.GHOpen {
			continue
		}
		fault := agentFaultOf(deref(pr.LastError), pr.HeadSHA)
		if fault == "" {
			continue
		}
		if done, _ := e.getKV(ctx, kvPRAgentFaultRetry(pr.ID)); done == pr.HeadSHA {
			continue
		}
		since := "the daemon restarted"
		if !restarted {
			var parked attentionRun
			raw, _ := e.getKV(ctx, kvPRAttentionRun(pr.ID))
			if json.Unmarshal([]byte(raw), &parked) != nil || parked.At.IsZero() || now.Sub(parked.At) < agentFaultWait {
				continue
			}
			since = fmt.Sprintf("%d minutes passed", int(now.Sub(parked.At).Minutes()))
		}
		if _, flagged := e.codexFlag(ctx, pr.ID); flagged {
			continue
		}
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			continue
		}
		w := e.cfg.WatchFor(repo.FullName())
		if w == nil || !e.classify(ctx, *w, pr, now).Eligible {
			continue
		}
		to, err := e.requeueParked(ctx, pr, *w, now, maxAttempts-1)
		if err != nil {
			e.warnUnlessStopped(ctx, err, "retry a PR parked on an agent fault", "pr", pr.ID)
			continue
		}
		e.setKV(ctx, kvPRAgentFaultRetry(pr.ID), pr.HeadSHA)
		e.setKV(ctx, store.KVPRFresh(pr.ID), "1")
		e.event(ctx, "info", prSubject(repo, pr.Number), eventAgentFaultRetried,
			fmt.Sprintf("one more round in fresh sessions on %s: its rounds failed on an agent fault (%s), and %s since the last attempt (%s → %s); once per head",
				textx.ShortSHA(pr.HeadSHA), fault, since, store.PRNeedsAttention, to),
			map[string]any{"to": to, "fault": fault, "head": pr.HeadSHA, "restarted": restarted})
	}
}

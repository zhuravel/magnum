package pipeline

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
)

// The T6 fix-1 review's P3-4 in a round: a read of a role's Codex session
// for a refusal that cannot tell (its rollouts cannot be read) is never
// clear. At the turn's end, or as a text the agents manager did not type
// (agents.ErrRefusalUnknown), it ends the round with an error, so no other
// Codex role goes on with the PR (the judge gets no prompt after a
// reviewer, no nudge after its own turn), and nothing is flagged.

// errUnreadRollout is why a session's refusals cannot be read.
var errUnreadRollout = errors.New("read the Codex rollout rollout-x.jsonl: open: permission denied")

// unknownText is what the agents manager answers for a text it did not
// type because whether role's Codex session holds a refusal is unknown.
func unknownText(role agents.Role) error {
	return fmt.Errorf("agents: submit r-1: %s: %w (%w); nothing typed, the next text reads it again", role, agents.ErrRefusalUnknown, errUnreadRollout)
}

// wantUnknown checks a round that an unknown refusal read ended (RunRound's
// res and err): an error round, no refusal, the error saying whether Codex
// refused is unknown.
func wantUnknown(t *testing.T, res RoundResult, err error) {
	t.Helper()
	if _, ok := errors.AsType[*refusalUnknownError](err); !ok {
		t.Fatalf("RunRound error = %v, want whether Codex refused is unknown", err)
	}
	if res.Outcome != OutcomeError || res.Refusal != nil || !strings.Contains(res.Error, "unknown") {
		t.Fatalf("result = %s %q, refusal %+v; want an error round, Codex's refusal unknown", res.Outcome, res.Error, res.Refusal)
	}
	if res.Nudged {
		t.Error("the round nudged the judge after an unknown read")
	}
}

// Each place a round reads a Codex session's refusals ends the round on a
// read that cannot tell: a reviewer's prompt and time-up the agents
// manager did not type, a reviewer's, the judge's and the own pass's turn
// end.
func TestAnUnknownRefusalReadEndsTheRound(t *testing.T) {
	t.Run("a reviewer's prompt", func(t *testing.T) {
		e := newEnv(t)
		e.codexReviewer()
		e.ag.refuse[agents.RoleClaude] = unknownText(agents.RoleClaude)
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		wantUnknown(t, res, err)
		if rep := res.Reports[agents.RoleClaude]; rep.Status != ReportRefusalUnknown {
			t.Errorf("claude-review report = %+v, want refusal_unknown", rep)
		}
		wantRun(t, e.runOf(agents.RoleClaude, store.RunInitial), store.RunAbandoned, ReportRefusalUnknown)
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 0 {
			t.Errorf("judge submits = %d, want none", n)
		}
	})
	t.Run("a reviewer's time-up", func(t *testing.T) {
		e := newEnv(t)
		e.codexReviewer()
		e.ag.behaviors[agents.RoleClaude] = []behavior{hang()}
		e.ag.tellErr = unknownText(agents.RoleClaude)
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		wantUnknown(t, res, err)
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 0 {
			t.Errorf("judge submits = %d, want none", n)
		}
	})
	t.Run("a reviewer's turn end", func(t *testing.T) {
		e := newEnv(t)
		e.codexReviewer()
		e.ag.unread = map[agents.Role]error{agents.RoleClaude: errUnreadRollout}
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		wantUnknown(t, res, err)
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 0 {
			t.Errorf("judge submits = %d, want none", n)
		}
	})
	t.Run("the judge's turn end", func(t *testing.T) {
		e := newEnv(t)
		e.ag.reads[agents.RoleJudge] = "Done.\n"
		e.ag.unread = map[agents.Role]error{agents.RoleJudge: errUnreadRollout}
		e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(611, "COMMENTED", "COMMENT").behavior(t)}
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		wantUnknown(t, res, err)
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 1 {
			t.Errorf("judge submits = %d, want 1", n)
		}
	})
	t.Run("the own pass's turn end", func(t *testing.T) {
		e := newEnv(t)
		e.ag.unread = map[agents.Role]error{agents.RoleJudge: errUnreadRollout}
		e.ag.behaviors[agents.RoleJudge] = []behavior{writeOwn(), endSilently()}
		e.ag.hangs = map[agents.Role]bool{agents.RoleClaude: true} // at work until the round cancels it
		res, err := e.r.RunRound(e.ctx, e.ownInput(KindInitial))
		wantUnknown(t, res, err)
		if rep := res.Reports[agents.RoleClaude]; rep.Status != ReportCancelled {
			t.Errorf("claude-review report = %+v, want it cut at once (cancelled)", rep)
		}
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 1 {
			t.Errorf("judge submits = %d, want the own pass alone", n)
		}
		if own := e.runOf(agents.RoleJudge, store.RunOwnPass); own.State == store.RunEnded && store.Deref(own.Outcome) == "ok" {
			t.Errorf("own pass run = %+v, want it not ok", own)
		}
	})
}

// spoilSessionRow makes the session rows of role's runs on the env's PR
// unreadable (a scan error, not "not found") at the first TurnError call
// for role, the read just before a turn end reads the session's refusals.
func spoilSessionRow(t *testing.T, e *env, role agents.Role) {
	t.Helper()
	var once sync.Once
	e.ag.onTurnError = func(run store.Run) {
		if agents.Role(run.Role) != role {
			return
		}
		once.Do(func() {
			if _, err := e.st.DB().ExecContext(e.ctx, "UPDATE sessions SET generation = 'x' WHERE pr_id = ? AND role = ?", e.pr.ID, run.Role); err != nil {
				t.Errorf("spoil %s's session row: %v", role, err)
			}
		})
	}
}

// A Codex role's turn end whose session row the registry cannot read (any
// error but not found) cannot tell whether Codex refused either: the
// round ends with an error, no other Codex role goes on. A Claude role's
// session row is no Codex read, and its failure ends nothing.
func TestAnUnreadSessionRowOfACodexTurnEndsTheRound(t *testing.T) {
	t.Run("a Codex reviewer's", func(t *testing.T) {
		e := newEnv(t)
		e.codexReviewer()
		spoilSessionRow(t, e, agents.RoleClaude)
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		wantUnknown(t, res, err)
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 0 {
			t.Errorf("judge submits = %d, want none", n)
		}
	})
	t.Run("the Codex judge's", func(t *testing.T) {
		e := newEnv(t)
		e.ag.reads[agents.RoleJudge] = "Done.\n"
		spoilSessionRow(t, e, agents.RoleJudge)
		e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(611, "COMMENTED", "COMMENT").behavior(t)}
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		wantUnknown(t, res, err)
	})
	t.Run("a Claude reviewer's", func(t *testing.T) {
		e := newEnv(t)
		spoilSessionRow(t, e, agents.RoleClaude)
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		if _, ok := errors.AsType[*refusalUnknownError](err); ok || strings.Contains(res.Error, "unknown") {
			t.Fatalf("RunRound = %s %q, %v; want no unknown refusal read for a Claude role", res.Outcome, res.Error, err)
		}
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n == 0 {
			t.Error("the judge got no prompt after a Claude reviewer")
		}
	})
}

// A switch to a fallback model after a model's limit that the agents
// manager did not type, whether the judge's session holds a refusal being
// unknown, ends the round with an error too, never a usage limit.
func TestAnUnknownRefusalReadAtAModelSwitchEndsTheRound(t *testing.T) {
	e := newEnv(t)
	k := e.cfg.Kinds["codex"]
	k.SwitchModel, k.FallbackModels = "/model {model}", []string{"gpt-5"}
	e.cfg.Kinds["codex"] = k
	e.ag.switchErr = unknownText(agents.RoleJudge)
	e.ag.behaviors[agents.RoleJudge] = []behavior{hitsLimit(fableLimitPane)}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err == nil || res.Outcome != OutcomeError || res.Refusal != nil || !strings.Contains(res.Error, "unknown") {
		t.Fatalf("RunRound = %s %q, %v, refusal %+v; want an error round, Codex's refusal unknown", res.Outcome, res.Error, err, res.Refusal)
	}
	if res.Pause != nil {
		t.Errorf("pause = %+v, want none: an unknown read is no usage limit", res.Pause)
	}
	if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 1 {
		t.Errorf("judge submits = %d, want the prompt alone", n)
	}
}

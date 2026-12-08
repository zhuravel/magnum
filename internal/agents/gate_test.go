package agents

import (
	"errors"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// The gate (gate.go): before every start of a Codex session and every text
// into one, the Manager reads every Codex session that ever ran on the
// work, in any state, not only the session it types into (the T6 fix-2
// review's P2-1 and P2-2: callers that read only a flag).

// neighbourSID is a closed Codex session of the same PR as the judge's.
const neighbourSID = "01a0fbf8-0000-7000-8000-0000000000d1"

// refusedNeighbour records, beside the judge's session, a closed Codex
// session of the same PR whose own rollout under home holds a refusal no
// read saw: a session of the work other than the one a text goes into.
func refusedNeighbour(t *testing.T, e *env, home string) store.Session {
	t.Helper()
	at := e.clock.Now().Add(-2 * time.Hour)
	s, err := e.st.CreateSession(e.ctx, store.Session{PRID: e.pr.ID, Role: string(RoleJudge), AgentKind: new(KindCodex),
		SessionID: new(neighbourSID), State: store.SessionClosed, StartedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	codexRolloutOf(t, home, neighbourSID, at, codexUserMessage(at.Add(time.Second), "review"),
		taskComplete(at.Add(time.Minute), cyberWords, CodexCyberPolicy))
	return s
}

// lastRun is the newest run of the env's PR.
func (e *env) lastRun() store.Run {
	e.t.Helper()
	runs, err := e.st.RunsByPR(e.ctx, e.pr.ID)
	if err != nil || len(runs) == 0 {
		e.t.Fatalf("runs %+v, %v", runs, err)
	}
	return runs[len(runs)-1]
}

// refusedBy checks that err is a *RefusedError of session s.
func refusedBy(t *testing.T, err error, s store.Session) {
	t.Helper()
	r, ok := errors.AsType[*RefusedError](err)
	if !ok || !errors.Is(err, ErrCodexRefused) || r.Session != s.ID || r.End.Info != CodexCyberPolicy {
		t.Fatalf("err = %v, want session %d's refusal (a *RefusedError)", err, s.ID)
	}
}

// A text into a Codex session whose own rollouts are clean types nothing
// while another Codex session of the same work holds a refusal: through a
// prompt, a submit, a note and a command of magnum's.
func TestATextIntoACodexSessionReadsItsWorksOtherCodexSessions(t *testing.T) {
	for _, path := range []string{"prompt", "submit", "tell", "command"} {
		t.Run(path, func(t *testing.T) {
			e, _ := cleanJudge(t) // its own rollouts hold no refusal
			run := e.lastRun()
			other := refusedNeighbour(t, e, e.m.d.CodexHome)
			before := e.typedCounts()
			var err error
			switch path {
			case "prompt":
				_, err = e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunContinue, "go on")
			case "submit":
				_, err = e.submitNext("go on")
			case "tell":
				err = e.m.Tell(e.ctx, run, "Time is up.")
			case "command":
				err = e.m.Compact(e.ctx, e.session(RoleJudge))
			}
			refusedBy(t, err, other)
			if got := e.typedCounts(); got != before {
				t.Fatalf("typed %+v after %+v, want nothing", got, before)
			}
		})
	}
}

// A start of a Codex role reads the work's Codex sessions first, a resume
// too: a refusal in one starts nothing, and the pane is left as it was. A
// role of another kind reads nothing and starts.
func TestAStartOfACodexRoleReadsItsWorksCodexSessions(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	other := refusedNeighbour(t, e, home)
	ws := e.workspace()
	for _, resume := range []string{"", neighbourSID} {
		before := e.typedCounts()
		err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], resume)
		refusedBy(t, err, other)
		if len(e.h.starts) != 0 || e.typedCounts() != before {
			t.Fatalf("resume %q: starts %+v, typed %+v after %+v; want nothing", resume, e.h.starts, e.typedCounts(), before)
		}
	}
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), ws.Panes[RoleClaude], ""); err != nil || len(e.h.starts) != 1 {
		t.Fatalf("claude: err %v, starts %+v; want it started", err, e.h.starts)
	}
}

// A shell role whose tool is Codex (codex-review) runs Codex on the PR: its
// line is typed only once the work's Codex sessions are read.
func TestAShellRoleOnCodexReadsItsWorksCodexSessions(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	other := refusedNeighbour(t, e, home)
	ws := e.workspace()
	e.h.waitLine = "MAGNUM_DONE_r-1 0"
	_, err := e.m.RunShell(e.ctx, e.pr, e.spec(RoleCodexReview), ws.Panes[RoleCodexReview], "codex review", DoneMarker("r-1"), time.Minute)
	refusedBy(t, err, other)
	if len(e.h.runs) != 0 {
		t.Fatalf("pane runs %+v, want none", e.h.runs)
	}
}

// A Manager built without a reader of its work's sessions fails closed: no
// Codex session starts and none gets a text (ErrRefusalUnknown), while a
// Claude role starts as before.
func TestAManagerWithoutAReaderStartsAndTypesNothingOnCodex(t *testing.T) {
	unread := func(t *testing.T) *env {
		t.Helper()
		e := newEnv(t)
		sleep := e.m.sleep
		e.m = New(Deps{Herdr: e.h, Store: e.st, Runner: e.run, Config: e.cfg, Layout: e.m.d.Layout, Clock: e.clock.Now,
			CodexConfig: e.codexConfig, ClaudeConfig: e.claudeConfig, Log: e.logs, Signal: e.sigs.send})
		e.m.sleep = sleep
		e.m.d.CodexHome = t.TempDir()
		return e
	}
	t.Run("starts", func(t *testing.T) {
		e := unread(t)
		ws := e.workspace()
		err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], "")
		if !errors.Is(err, ErrRefusalUnknown) || len(e.h.starts) != 0 {
			t.Fatalf("codex start: err %v, starts %+v; want ErrRefusalUnknown and none", err, e.h.starts)
		}
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), ws.Panes[RoleClaude], ""); err != nil || len(e.h.starts) != 1 {
			t.Fatalf("claude start: err %v, starts %+v; want it started", err, e.h.starts)
		}
	})
	t.Run("a text", func(t *testing.T) {
		e := unread(t)
		e.codexRun(RoleJudge, nil)
		if typed, err := e.submitNext("go on"); typed || !errors.Is(err, ErrRefusalUnknown) {
			t.Fatalf("codex text: typed %v, err %v; want ErrRefusalUnknown and nothing typed", typed, err)
		}
	})
}

package agents

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The gate's reader (gate.go): one that cannot read, the work's sessions
// in another registry, the operator's clear, and the cost of a call.

// A reader that cannot read the work's sessions starts nothing on Codex
// and types nothing into a Codex session: whether one holds a refusal is
// unknown.
func TestAReaderThatCannotReadStartsAndTypesNothingOnCodex(t *testing.T) {
	failing := func(context.Context, int64) ([]WorkSession, error) { return nil, errors.New("database is locked") }
	t.Run("a start", func(t *testing.T) {
		e := newEnv(t)
		e.m.d.Refusals = failing
		ws := e.workspace()
		err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], "")
		if !errors.Is(err, ErrRefusalUnknown) || len(e.h.starts) != 0 {
			t.Fatalf("err %v, starts %+v; want ErrRefusalUnknown and none", err, e.h.starts)
		}
	})
	t.Run("a text", func(t *testing.T) {
		e, _ := cleanJudge(t)
		e.m.d.Refusals = failing
		if typed, err := e.submitNext("go on"); typed || !errors.Is(err, ErrRefusalUnknown) {
			t.Fatalf("typed %v, err %v; want ErrRefusalUnknown and nothing typed", typed, err)
		}
	})
}

// otherRegistry is a registry of another daemon's with one PR row and a
// closed Codex session on it, its id sid and its former conversations
// formers: the factory's agents store, as magnum's reader reads it.
func otherRegistry(t *testing.T, sid string, formers ...string) (*store.Store, store.PR, store.Session) {
	t.Helper()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "factory", "agents.db"))
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "factory:talkable", Owner: "factory", Name: "talkable", WatchOwner: "factory",
		Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "factory:task:7", Number: 7, URL: "file:///tmp/7",
		HeadSHA: "t7", GHState: store.GHOpen, InitialState: store.PRClaiming, Identity: "factory"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := st.CreateSession(ctx, store.Session{PRID: up.PR.ID, Role: "fx-cause", AgentKind: new(KindCodex), SessionID: &sid,
		State: store.SessionClosed})
	if err != nil {
		t.Fatal(err)
	}
	if len(formers) > 0 {
		if _, err := addFormer(ctx, st, s.ID, formers[0], nil); err != nil {
			t.Fatal(err)
		}
	}
	return st, up.PR, s
}

// The gate reads the sessions of the same work in another registry, each
// with the former conversations that registry records, and a refusal there
// names that registry; a session there with the id of one of the
// Manager's own is read as its own, apart.
func TestTheGateReadsTheWorksSessionsInAnotherRegistry(t *testing.T) {
	const theirs, former = "01a0fbf8-0000-7000-8000-0000000000e1", "01a0fbf8-0000-7000-8000-0000000000e2"
	e, _ := cleanJudge(t)
	home := e.m.d.CodexHome
	st, pr, s := otherRegistry(t, theirs, former)
	at := e.clock.Now().Add(-3 * time.Hour)
	codexRolloutOf(t, home, theirs, at, codexUserMessage(at.Add(time.Second), "fix"), taskComplete(at.Add(time.Minute), "", ""))
	codexRolloutOf(t, home, former, at, codexUserMessage(at.Add(time.Second), "fix"),
		taskComplete(at.Add(time.Minute), cyberWords, CodexCyberPolicy))
	own := RegistryReader(e.st)
	e.m.d.Refusals = func(ctx context.Context, prID int64) ([]WorkSession, error) {
		ws, err := own(ctx, prID)
		if err != nil {
			return nil, err
		}
		other, err := RegistrySessions(ctx, st, "the factory's registry", pr.ID)
		return append(ws, other...), err
	}
	typed, err := e.submitNext("go on")
	r, ok := errors.AsType[*RefusedError](err)
	if typed || !ok || r.Own() || r.Registry != "the factory's registry" || r.Session != s.ID || r.Role != "fx-cause" {
		t.Fatalf("typed %v, err %v; want the refusal of the factory's session %d, named so", typed, err, s.ID)
	}
	if !strings.Contains(err.Error(), "in the factory's registry") {
		t.Fatalf("err %q does not name the registry", err)
	}
}

// The operator's clear (`magnum codex-flag clear`) puts a session out of
// the reads, but for the conversation a start resumes, which it never
// reopens.
func TestAClearedSessionIsReadOnlyAsTheConversationToResume(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	other := refusedNeighbour(t, e, home)
	own := RegistryReader(e.st)
	e.m.d.Refusals = func(ctx context.Context, prID int64) ([]WorkSession, error) {
		ws, err := own(ctx, prID)
		for i := range ws {
			ws[i].Cleared = ws[i].Session.ID == other.ID
		}
		return ws, err
	}
	ws := e.workspace()
	refusedBy(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], neighbourSID), other)
	if len(e.h.starts) != 0 {
		t.Fatalf("starts %+v, want none: the conversation to resume holds the refusal", e.h.starts)
	}
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], ""); err != nil || len(e.h.starts) != 1 {
		t.Fatalf("fresh start: err %v, starts %+v; want it started, the clear standing", err, e.h.starts)
	}
}

// The cost of a gate call (the rulings' measure): a PR with 10 Codex
// sessions, closed, each with a rollout and a helper, in a Codex home of
// 365 day folders. The first call lists the day folders once for all of
// them; a later call lists none and reads only what the rollouts gained.
func TestTheGateListsTheDayFoldersOncePerCall(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	start := e.clock.Now().Add(-365 * 24 * time.Hour)
	for d := range 365 {
		day := start.Add(time.Duration(d) * 24 * time.Hour)
		codexRolloutOf(t, home, fmt.Sprintf("01a0fbf8-0000-7000-8000-%012d", 900000+d), day, codexUserMessage(day, "other work"))
	}
	for i := range 10 {
		sid, helper := fmt.Sprintf("01a0fbf8-0000-7000-8000-%012d", 100+i), fmt.Sprintf("01a0fbf8-0000-7000-8000-%012d", 200+i)
		day := start.Add(time.Duration(30*i) * 24 * time.Hour)
		codexRolloutOf(t, home, sid, day, codexUserMessage(day, "review"), subAgentActivity(day.Add(time.Second), "started", helper),
			taskComplete(day.Add(time.Minute), "", ""))
		helperRollout(t, home, helper, sid, day.Add(time.Second), taskComplete(day.Add(time.Minute), "", ""))
		if _, err := e.st.CreateSession(e.ctx, store.Session{PRID: e.pr.ID, Role: fmt.Sprintf("codex-%d", i), AgentKind: new(KindCodex),
			SessionID: new(sid), State: store.SessionClosed, StartedAt: day}); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []int{1, 0} {
		began := time.Now()
		if err := e.m.WorkRefusal(e.ctx, e.pr.ID); err != nil {
			t.Fatalf("WorkRefusal: %v", err)
		}
		took := time.Since(began)
		before, listings := e.readCounts()
		e.m.refusals.mu.Lock()
		e.m.refusals.listings, e.m.refusals.globs = 0, 0
		e.m.refusals.mu.Unlock()
		t.Logf("gate call %d: %d looks, %d listings of 385 rollouts in 365 day folders, %s", i+1, before, listings, took)
		if listings != want {
			t.Fatalf("gate call %d listed the day folders %d times, want %d", i+1, listings, want)
		}
	}
}

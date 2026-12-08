package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A tagged App whose caller's work cannot be read starts and types
// nothing on Codex: the gate's ErrRefusalUnknown, never clear.
func TestATaggedAppWhoseWorkCannotBeReadStartsNothingOnCodex(t *testing.T) {
	_, l := testAppSeeded(t, testConfig, Options{}, nil)
	scratch := l
	scratch.Scratch = t.TempDir()
	storetest.Seed(t, scratch.DB())
	a, err := newTestApp(t, scratch, Options{AgentTag: "eval", Work: func(context.Context) ([]agents.WorkSession, error) {
		return nil, errors.New("database is locked")
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	row := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
	if err := a.Agents.WorkRefusal(t.Context(), row.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
		t.Fatalf("WorkRefusal = %v, want ErrRefusalUnknown", err)
	}
}

// PRSessions marks each session of magnum's registry that started before
// the PR's flag was last cleared by hand, as it marks the factory's: the
// gate reads those only as the conversation a start resumes.
func TestPRSessionsMarkMagnumsSessionsBeforeYourClear(t *testing.T) {
	a, l := testAppSeeded(t, testConfig, Options{}, nil)
	ctx := t.Context()
	home := t.TempDir()
	pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
	cleared := time.Now().Add(-time.Hour)
	before := codexSession(t, a.Store, pr, "codex-judge", reviewSID, home, cleared.Add(-time.Hour))
	after := codexSession(t, a.Store, pr, "codex-review", factorySID, home, cleared.Add(time.Minute))
	if err := a.Store.SetKV(ctx, store.KVPRCodexFlagCleared(pr.ID), store.FormatTime(cleared)); err != nil {
		t.Fatal(err)
	}
	ws, err := PRSessions(ctx, a.Store, l, "talkable/talkable", 8)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]bool{}
	for _, w := range ws {
		got[w.Session.ID] = w.Cleared
	}
	if want := map[int64]bool{before.ID: true, after.ID: false}; len(got) != 2 || got[before.ID] != want[before.ID] || got[after.ID] != want[after.ID] {
		t.Fatalf("cleared marks %v, want %v (the judge started before your clear)", got, want)
	}
}

// FactoryTaskSessions are the Codex sessions of the task's owner row and
// of its liaison's, whom you talk with about the task.
func TestFactoryTaskSessionsReadTheTasksLiaisonToo(t *testing.T) {
	home := t.TempDir()
	at := time.Now().Add(-2 * time.Hour)
	_, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		factoryTask(t, l, home, factorySID, at)
		st, err := store.Open(l.FactoryAgentsDB())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		row := prRow(t, st, "factory-liaison", "liaison", "factory:liaison:1", 1)
		codexSession(t, st, row, "fx-liaison", reviewSID, home, at)
	})
	ws, err := FactoryTaskSessions(t.Context(), l, 1)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, w := range ws {
		roles = append(roles, w.Registry+"/"+w.Session.Role)
	}
	slices.Sort(roles)
	if want := []string{RegistryFactory + "/fx-cause", RegistryFactory + "/fx-liaison"}; !slices.Equal(roles, want) {
		t.Fatalf("the task's sessions %v, want %v", roles, want)
	}
}

package evalrun

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// flaggedWidgets seeds the live registry of d's layout with example/widgets#3
// and returns a function that sets its Codex flag record to raw.
func flaggedWidgets(t *testing.T, d Deps) func(raw string) {
	t.Helper()
	if err := d.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	st := storetest.OpenFile(t, d.Layout.DB())
	ctx := context.Background()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_widgets", Owner: "example", Name: "widgets", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_3", Number: 3, URL: "https://github.com/example/widgets/pull/3",
		HeadSHA: strings.Repeat("ab", 20), GHState: store.GHOpen, InitialState: store.PRIneligible, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	return func(raw string) {
		t.Helper()
		if err := st.SetKV(ctx, store.KVPRCodexFlag(up.PR.ID), raw); err != nil {
			t.Fatal(err)
		}
	}
}

// The local round's runner is the last step before a round's panes start
// (DECISIONS "The factory never runs Codex on a PR magnum flagged"): a round
// of a real PR's work (LocalCase.PR) with a role of the kind the PR's Codex
// flag names never starts, whatever asked for it, and says the flag; a flag
// record that does not parse is Codex's; the same round without a Codex
// role, a round of another PR, and one that names no PR start as before.
func TestTheRunnerRefusesACodexRoleOnAFlaggedPR(t *testing.T) {
	d, runs := localFixture(t, cleanResult)
	set := flaggedWidgets(t, d)
	c := localCase(t, 1)
	c.Work, c.TaskID, c.ScratchRoot, c.PR = 5, 0, t.TempDir(), 3
	if _, err := RunLocal(t.Context(), d, c); err != nil { // no flag yet: the watch's roles run
		t.Fatalf("an unflagged PR's round: %v", err)
	}
	b, _ := json.Marshal(engine.CodexFlag{Kind: "codex", Role: "codex-judge", Run: "r-1", At: time.Date(2026, 11, 19, 9, 30, 0, 0, time.UTC),
		Fallback: "claude-judge"})
	for name, raw := range map[string]string{"a flag": string(b), "a record that does not parse": "{not json"} {
		set(raw)
		c.Round++
		_, err := RunLocal(t.Context(), d, c)
		if err == nil || !strings.Contains(err.Error(), "does not start: its codex-judge runs on Codex, and example/widgets#3 is flagged (Codex flagged") {
			t.Fatalf("%s: a round with Codex roles on a flagged PR = %v, want it refused naming the flag", name, err)
		}
	}
	if len(*runs) != 1 {
		t.Fatalf("rounds run %d, want only the one before the flag", len(*runs))
	}
	alone := c
	alone.Roles, alone.Round = []string{"claude-review", "claude-judge"}, c.Round+1
	if _, err := RunLocal(t.Context(), d, alone); err != nil {
		t.Fatalf("the flagged PR's round without Codex: %v", err)
	}
	other := c
	other.PR, other.Round = 4, c.Round+2
	if _, err := RunLocal(t.Context(), d, other); err != nil {
		t.Fatalf("a round of another PR: %v", err)
	}
	none := c
	none.PR, none.Round = 0, c.Round+3
	if _, err := RunLocal(t.Context(), d, none); err != nil {
		t.Fatalf("a round that names no PR: %v", err)
	}
	if len(*runs) != 4 {
		t.Fatalf("rounds run %d, want 4", len(*runs))
	}
}

// A registry that cannot say whether the PR is flagged holds a round with a
// Codex role (the flag fails closed) and lets one without start.
func TestTheRunnerHoldsACodexRoleWhenTheFlagCannotBeRead(t *testing.T) {
	d, runs := localFixture(t, cleanResult)
	flaggedWidgets(t, d)
	st := storetest.OpenFile(t, d.Layout.DB()+"-broken")
	st.Close() // a closed store: every read fails
	d.Store = st
	c := localCase(t, 1)
	c.Work, c.TaskID, c.ScratchRoot, c.PR = 5, 0, t.TempDir(), 3
	_, err := RunLocal(t.Context(), d, c)
	if err == nil || !strings.Contains(err.Error(), "whether Codex flagged example/widgets#3 cannot be read") {
		t.Fatalf("a round with Codex roles while the flag cannot be read = %v, want it held", err)
	}
	c.Roles = []string{"claude-review", "claude-judge"}
	if _, err := RunLocal(t.Context(), d, c); err != nil {
		t.Fatalf("a round without Codex while the flag cannot be read: %v", err)
	}
	if len(*runs) != 1 {
		t.Fatalf("rounds run %d, want the one without Codex", len(*runs))
	}
}

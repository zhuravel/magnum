package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
)

// routedPR is a PR of zhuravel/sandbox whose one session records ids ws
// and pane.
func routedPR(t *testing.T, st *store.Store, n int, ws, pane string) {
	t.Helper()
	ctx := context.Background()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_sandbox", Owner: "zhuravel", Name: "sandbox", Mode: store.RepoModePool,
		WatchOwner: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: fmt.Sprintf("PR_sandbox_%d", n), Number: n,
		URL: fmt.Sprintf("https://github.com/zhuravel/sandbox/pull/%d", n), HeadSHA: "s1", AuthorLogin: new("alice"),
		AuthorType: new("User"), InitialState: store.PRReviewed, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, store.Session{PRID: res.PR.ID, Role: store.RoleClaude, HerdrWorkspaceID: &ws,
		HerdrPaneID: &pane, State: store.SessionParked}); err != nil {
		t.Fatal(err)
	}
}

// HoldsRouted, the router's Holds in production, reads the registry's
// rows: a routed destination holds while a row of any state records an id
// that carries its prefix, never on the own binding's unprefixed ids or
// another destination's. A destination down that held none would add an
// empty view, and its panes would read as gone (the S13 review's P3-1).
func TestHoldsRoutedReadsTheRegistrysRowsOfItsOwnPrefix(t *testing.T) {
	st := storetest.Open(t, filepath.Join(t.TempDir(), "magnum.db"))
	ctx := context.Background()
	holds := func(backend string) bool {
		t.Helper()
		ok, err := HoldsRouted(ctx, st, backend)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if holds(terminal.BackendRex) || holds(terminal.BackendHerdrCore) {
		t.Fatal("an empty registry holds a routed destination's ids")
	}
	routedPR(t, st, 1, "w1", "w1:p1") // the own binding's
	routedPR(t, st, 2, "hc:space:1", "hc:t7")
	if holds(terminal.BackendRex) {
		t.Fatal("Rex holds rows of the own binding's and herdr-core's ids")
	}
	if !holds(terminal.BackendHerdrCore) {
		t.Fatal("herdr-core does not hold the row of its own prefix")
	}
	routedPR(t, st, 3, "rex:window:1", "rex:block:2")
	if !holds(terminal.BackendRex) {
		t.Fatal("Rex does not hold the row of its own prefix")
	}
}

// RecordedRouted reads the bound place of a routed destination: none when
// nothing is recorded, the place when its record names its backend, and an
// error for a record of another backend's (the ids could be any server's)
// or one that names no destination (the S13 review's P3-1).
func TestRecordedRoutedRefusesARecordOfAnotherBackend(t *testing.T) {
	st := storetest.Open(t, filepath.Join(t.TempDir(), "magnum.db"))
	ctx := context.Background()
	if _, ok, err := RecordedRouted(ctx, st, terminal.BackendRex); ok || err != nil {
		t.Fatalf("no record: %v, %v; want none", ok, err)
	}
	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "magnum-reviews", Socket: "/tmp/magnum-rex.sock", Scope: "session:0000-a"}
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/tmp/magnum-hc.sock", Scope: "space:1", Instance: "core-c1"}
	put := func(b terminal.Endpoint) {
		t.Helper()
		raw, err := json.Marshal(b.Recorded())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(ctx, store.KVRoutedPanes(terminal.BackendRex), string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	put(rex)
	if got, ok, err := RecordedRouted(ctx, st, terminal.BackendRex); !ok || err != nil || got != rex.Recorded() {
		t.Fatalf("Rex's record: %+v, %v, %v; want its place", got, ok, err)
	}
	put(hc)
	if got, ok, err := RecordedRouted(ctx, st, terminal.BackendRex); ok || err == nil {
		t.Fatalf("Rex's key holding herdr-core's place: %+v, %v, %v; want an error", got, ok, err)
	}
	if err := st.SetKV(ctx, store.KVRoutedPanes(terminal.BackendRex), "{}"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := RecordedRouted(ctx, st, terminal.BackendRex); ok || err == nil {
		t.Fatalf("a record that names no destination: %v, %v; want an error", ok, err)
	}
}

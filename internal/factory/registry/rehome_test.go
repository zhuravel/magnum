package registry_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The factory registry's rehome: the requests that wait are failed and,
// on the way back, the push decisions made after the frozen registry match
// no card any more, so the card asks again; the ones before it keep their
// hashes. One event per table names it. Run again, it changes nothing.
func TestRehomeFailsRequestsAndHoldsTheDecisionsMadeSince(t *testing.T) {
	clk := storetest.NewClock(t0)
	path := filepath.Join(t.TempDir(), "factory", "factory.db")
	r := registrytest.OpenFile(t, path, registry.Options{Clock: clk.Now})
	ctx := t.Context()
	task := createTask(t, r, "PR-1")
	before := registry.Decision{TaskID: task.ID, Kind: "ready_push", Choice: "push", HeadSHA: "h1", ReportHash: "r1", DiffHash: "d1"}
	if err := r.RecordDecision(ctx, before); err != nil {
		t.Fatal(err)
	}
	ro, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	frozenMax, err := registry.MaxDecisionID(ctx, ro)
	ro.Close()
	if err != nil || frozenMax != 1 {
		t.Fatalf("MaxDecisionID = %d, %v", frozenMax, err)
	}
	clk.Add(time.Hour)
	after := before
	after.HeadSHA, after.ReportHash, after.DiffHash = "h2", "r2", "d2"
	if err := r.RecordDecision(ctx, after); err != nil {
		t.Fatal(err)
	}
	if _, err := r.EnqueueRequest(ctx, "start", map[string]string{"text": "x"}); err != nil {
		t.Fatal(err)
	}

	counts, err := r.Rehome(ctx, registry.RehomeFactory{From: "/home/magnum/.local/share/magnum", To: "/Users/alice/.local/share/magnum", HoldAfter: frozenMax})
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 2 || counts[0].Table != "requests" || counts[0].Rows != 1 || counts[1].Table != "decisions" || counts[1].Rows != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	ds, err := r.Decisions(ctx, task.ID)
	if err != nil || len(ds) != 2 {
		t.Fatalf("Decisions = %+v, %v", ds, err)
	}
	if ds[0].HeadSHA != "h1" || ds[0].ReportHash != "r1" || ds[0].DiffHash != "d1" {
		t.Errorf("the decision before the frozen registry = %+v, want its hashes kept", ds[0])
	}
	if ds[1].HeadSHA != "" || ds[1].ReportHash != "" || ds[1].DiffHash != "" || ds[1].Choice != "push" {
		t.Errorf("the decision made since = %+v, want its hashes cleared, its choice kept", ds[1])
	}
	pending, _ := r.PendingRequests(ctx, 0)
	if len(pending) != 0 {
		t.Errorf("pending requests = %+v", pending)
	}
	events, _ := r.Events(ctx, 0, 0)
	var rehomes []registry.Event
	for _, e := range events {
		if e.Kind == registry.KindRehome {
			rehomes = append(rehomes, e)
		}
	}
	if len(rehomes) != 2 || !strings.Contains(rehomes[0].Text, ": requests: 1 pending ones failed") ||
		!strings.Contains(rehomes[1].Text, ": decisions: 1 made after") || strings.Contains(rehomes[0].Text, "decisions") {
		t.Fatalf("rehome events = %+v, want one per table", rehomes)
	}
	again, err := r.Rehome(ctx, registry.RehomeFactory{HoldAfter: frozenMax})
	if err != nil || len(again) != 0 {
		t.Fatalf("second rehome = %+v, %v; want no change", again, err)
	}
}

// A freshly migrated factory registry's schema is the one a registry of
// this build has.
func TestFreshSchemaIsAMigratedRegistrys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factory.db")
	registrytest.OpenFile(t, path, registry.Options{})
	ro, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	got, err := store.SchemaObjects(t.Context(), ro)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := registry.FreshSchema(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if d := store.SchemaDiff(got, fresh); len(d) != 0 || len(got) == 0 {
		t.Fatalf("diff = %v (%d objects)", d, len(got))
	}
}

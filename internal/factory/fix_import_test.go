package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The import of magnum's fix records runs once per handover (plan section
// 3): one effect keyed by the flip. The PR's work row takes the open
// ledger, the CI records and the flip in one write, the calls go to
// imported.json in the PR work's folder, and worked_at stays unset (the
// import is no work: the PR may go back to magnum). A restart reads
// nothing again; a new handover after a return imports again, and a PR put
// back under its first flip does not.
func TestTheImportRunsOnceAcrossARestart(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	called := t0.Add(-2 * time.Hour)
	fixes.imports[shopPR] = FixImport{
		Ledger:   &fixwork.Ledger{Reviews: []string{"r-review"}, FixerHeads: []string{headB}},
		CIFix:    &fixwork.CIFixRecord{Starts: []fixwork.CIFixStart{{Head: headB, Entries: []string{"Completion"}, At: called, By: "autofix"}}},
		CIRerun:  &fixwork.CIRerun{Head: headB, ReadAt: called},
		Calls:    map[string]time.Time{"4302866759": called},
		Optional: []fixwork.OptionalCall{{Thread: 4302866800, URL: "https://github.com/example/shop/pull/7#discussion_r4302866800", At: called}},
	}
	h.tick()
	w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if !w.FlippedAt.Equal(flipAt) || w.ImportedAt.IsZero() || !w.WorkedAt.IsZero() || w.Phase != registry.PRWorkIdle {
		t.Fatalf("the imported row: flipped %v, imported %v, worked %v, phase %s", w.FlippedAt, w.ImportedAt, w.WorkedAt, w.Phase)
	}
	if len(w.Ledger.Reviews) != 1 || w.Ledger.FixerHeads[0] != headB || len(w.CIFix.Starts) != 1 || w.CIFix.Starts[0].Entries[0] != "Completion" ||
		w.CIRerun.Head != headB || w.FixOff != nil {
		t.Fatalf("the imported records: ledger %+v, ci_fix %+v, ci_rerun %+v, off %+v", w.Ledger, w.CIFix, w.CIRerun, w.FixOff)
	}
	b, err := os.ReadFile(filepath.Join(h.layout.FactoryPRWork(shopPR.Repo, shopPR.Number), fixImportedFile))
	if err != nil {
		t.Fatal(err)
	}
	var in fixImported
	if err := json.Unmarshal(b, &in); err != nil || !in.Calls["4302866759"].Equal(called) || len(in.Optional) != 1 || !in.Flipped.Equal(flipAt) {
		t.Fatalf("imported.json = %s (%v)", b, err)
	}
	if fixes.imported != 1 || len(h.events(0, "fix.imported")) != 1 {
		t.Fatalf("%d imports, %d fix.imported events; want one each", fixes.imported, len(h.events(0, "fix.imported")))
	}

	h.restart()
	h.tick()
	h.tick()
	if fixes.imported != 1 || len(h.events(0, "fix.imported")) != 1 {
		t.Fatalf("after a restart: %d imports, %d events; want the one before it", fixes.imported, len(h.events(0, "fix.imported")))
	}

	fixes.mu.Lock()
	fixes.owners[shopPR] = fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flipAt, By: "magnum fix --handover", Flipped: flipAt} // put back under its first flip
	fixes.mu.Unlock()
	h.tick()
	if fixes.imported != 1 {
		t.Fatalf("a PR put back under its first flip imported again (%d)", fixes.imported)
	}
	again := flipAt.Add(30 * time.Minute)
	fixes.mu.Lock()
	fixes.owners[shopPR] = fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: again, By: "magnum fix --handover"}
	fixes.mu.Unlock()
	h.tick()
	if w := h.work(w.ID); fixes.imported != 2 || !w.FlippedAt.Equal(again) {
		t.Fatalf("a second handover: %d imports, flipped %v; want a second import of the new flip", fixes.imported, w.FlippedAt)
	}
}

// A held fix left at the switch (magnum's pr.<id>.fix_held, which the flip
// keeps for the import) becomes a queued fix at the head it was asked at,
// and starts as any queued fix does (the port of the engine's
// TestAFixAskedDuringADrainStartsAfterTheRestartWhenTheReviewStands); with
// your opt-out imported beside it, it is not queued.
func TestAHeldFixLeftAtTheSwitchIsImportedAsAQueuedFix(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	fixes.imports[shopPR] = FixImport{Held: &fixwork.HeldFix{At: flipAt.Add(-time.Minute), Head: headA, By: "magnum fix"}}
	h.tick()
	w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if w.Phase != registry.PRWorkQueued && w.Phase != registry.PRWorkFixing {
		t.Fatalf("the held fix imported as %s, want queued", w.Phase)
	}
	if w.Head != headA || w.Cycle != 1 || w.Cap != 3 {
		t.Fatalf("the queued fix: head %s, cycle %d of %d", w.Head, w.Cycle, w.Cap)
	}
	if evs := h.eventsWith("fix.imported", "the held fix is queued at aaaaaaa"); len(evs) != 1 {
		t.Fatalf("fix.imported %+v", h.events(0, "fix.imported"))
	}
	h.fixTick()
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers for the imported held fix, want it started", n)
	}

	h, fixes = fixHarness(t)
	fixes.handOver(shopPR)
	fixes.imports[shopPR] = FixImport{Off: &fixwork.FixOff{Since: flipAt, By: "magnum fix --off"},
		Held: &fixwork.HeldFix{At: flipAt, Head: headA, By: "autofix"}}
	h.tick()
	w, _ = h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if w.Phase != registry.PRWorkIdle || w.FixOff == nil || w.FixOff.By != "magnum fix --off" {
		t.Fatalf("a held fix with your opt-out: phase %s, off %+v; want idle with the opt-out", w.Phase, w.FixOff)
	}
}

// magnum's registry as the fix lane reads it (MagnumFixes over magnum's
// registry file, read only): the owner row afresh (none, the factory's, one
// that does not parse), the PRs handed to the factory, and the records the
// import takes in fixwork's types, a record that does not decode named in
// the error; no registry is no PR and no owner.
func TestTheFixLaneReadsMagnumsRecordsReadOnly(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", DefaultBranch: "master", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_7", Number: 7, URL: "https://github.com/example/shop/pull/7",
		HeadSHA: headA, HeadRef: new("fix-totals"), BaseRef: new("master"), GHState: store.GHOpen, InitialState: store.PRReviewed,
		Identity: "talkable-app"})
	if err != nil {
		t.Fatal(err)
	}
	pr := up.PR
	m := NewMagnum(l, config.Defaults()).(MagnumFixes)
	if _, ok, err := m.FixOwner(ctx, shopPR); ok || err != nil {
		t.Fatalf("FixOwner with no row = %v, %v", ok, err)
	}
	owner, _ := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flipAt, By: "magnum fix --handover"}.Value()
	for k, v := range map[string]string{
		fixwork.KVPRFixOwner(pr.ID):      owner,
		fixRecordKey(pr.ID, "fix_seen"):  `{"reviews":["r-review"],"read":{},"conflict":{}}`,
		fixRecordKey(pr.ID, "ci_fix"):    `{"starts":[{"head":"` + headB + `","at":"2026-11-04T08:00:00Z"}]}`,
		fixRecordKey(pr.ID, "fix_calls"): `{"4302866759":"2026-11-04T07:00:00Z"}`,
		fixRecordKey(pr.ID, "fix_held"):  `{"at":"2026-11-04T07:30:00Z","head":"` + headA + `","by":"magnum fix"}`,
		fixRecordKey(pr.ID, "fix_off"):   `{"since":"2026-11-04T07:00:00Z","by":"magnum fix --off"}`,
		fixRecordKey(pr.ID, "ci_rerun"):  `{"head":"` + headB + `","read_at":"2026-11-04T07:00:00Z"}`,
	} {
		if err := st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	o, ok, err := m.FixOwner(ctx, shopPR)
	if err != nil || !ok || !o.Factory() || !o.At.Equal(flipAt) {
		t.Fatalf("FixOwner = %+v, %v, %v", o, ok, err)
	}
	owned, err := m.FactoryOwned(ctx)
	if err != nil || len(owned) != 1 || owned[0].Ref != shopPR {
		t.Fatalf("FactoryOwned = %+v, %v", owned, err)
	}
	in, err := m.FixImport(ctx, shopPR)
	if err != nil {
		t.Fatal(err)
	}
	if in.Ledger == nil || in.Ledger.Reviews[0] != "r-review" || in.CIFix == nil || in.CIFix.Starts[0].Head != headB || in.Held == nil ||
		in.Held.Head != headA || in.Off == nil || in.Off.By != "magnum fix --off" || len(in.Calls) != 1 || in.CIRerun == nil || in.CIDispatch != nil {
		t.Fatalf("FixImport = %+v", in)
	}
	fp, err := m.FixPR(ctx, shopPR)
	if err != nil || !fp.Found || !fp.Open || fp.HeadRef != "fix-totals" || fp.DefaultBranch != "master" || fp.Identity != "talkable-app" {
		t.Fatalf("FixPR = %+v, %v", fp, err)
	}

	if err := st.SetKV(ctx, fixRecordKey(pr.ID, "ci_fix"), `{"starts":`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.FixImport(ctx, shopPR); err == nil || !strings.Contains(err.Error(), "ci_fix record of example/shop#7 does not read") {
		t.Fatalf("FixImport of a record that does not decode = %v", err)
	}
	if err := st.SetKV(ctx, fixwork.KVPRFixOwner(pr.ID), `{"owner":"someone"}`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.FixOwner(ctx, shopPR); err == nil {
		t.Fatal("FixOwner of a row that does not parse: no error")
	}
	if owned, err := m.FactoryOwned(ctx); err != nil || len(owned) != 0 {
		t.Fatalf("FactoryOwned with the row unparsed = %+v, %v; want none listed", owned, err)
	}
}

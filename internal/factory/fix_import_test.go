package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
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

// writeCycles writes ref's cycles record (cycles.json) straight into the
// PR work's folder of layout l, as a record an earlier flip left there is
// on disk: cs, oldest first, and the last one's sequence.
func writeCycles(t *testing.T, l paths.Layout, ref PRRef, cs ...lookCycle) {
	t.Helper()
	rec := lookCycles{Cycles: cs}
	if n := len(cs); n > 0 {
		rec.Seq = cs[n-1].Seq
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	writeCyclesRaw(t, l, ref, string(b))
}

// writeCyclesRaw writes raw as ref's cycles record in layout l.
func writeCyclesRaw(t *testing.T, l paths.Layout, ref PRRef, raw string) {
	t.Helper()
	dir := l.FactoryPRWork(ref.Repo, ref.Number)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fixCyclesFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

// oldThread is the thread the earlier flip's fixer got and left
// unanswered (its external file), and its key.
var oldThread = fixwork.ThreadKey(4322458360, 4322458360)

// wantNothingOfTheOldCycles fails unless the shop PR's ledger holds none
// of what the earlier flip's cycle had (its review, the thread its fixer
// left unanswered), its cursor at the record's last cycle, seq, and the
// look decided to fix the thread, as work again.
func (r *lookRig) wantNothingOfTheOldCycles(seq int64) {
	r.t.Helper()
	l := r.ledger()
	_, thread := l.Handed[oldThread]
	_, review := l.Handed[fixwork.ReviewKey("r-old")]
	if thread || review || slices.Contains(l.Reviews, fixwork.ReviewKey("r-old")) || l.Cycles != seq {
		r.t.Errorf("ledger: handed %v, reviews %v, cycles %d; want nothing of the earlier flip's cycle, the cursor at %d", l.Handed, l.Reviews,
			l.Cycles, seq)
	}
	r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a person")
}

// A PR the factory fixed, that went back to magnum and that is handed over
// again, hands nothing of the earlier flip's cycles at the first look after
// its new import (the reviewer's P3-2 on T4d.6): the import sets the
// cursor of the ledger the row holds after it (magnum's, or, magnum having
// none, the one the row keeps) at the cycles record's last cycle. So the
// thread the earlier flip's fixer left unanswered is work again, never a
// leftover that needs you, and the review it fixed is no review a loop
// worked on. The record is written straight into the folder before the
// import, as one on disk before this build is. And `magnum factory fix
// --imported` finds no difference in fix_seen: its digest leaves out the
// cursor, the factory's own, on both sides (nor does it name the kind as
// moved since, with magnum's ledger).
func TestAPRHandedOverAgainHandsNothingOfItsEarlierFlipsCycles(t *testing.T) {
	for _, magnums := range []bool{true, false} {
		t.Run(map[bool]string{true: "magnum's ledger", false: "magnum has none: the row keeps the factory's"}[magnums], func(t *testing.T) {
			r := newLookRig(t) // the first flip, imported
			r.tick()           // its looks: nothing open
			r.clock.Add(time.Minute)
			r.cycleWith("run-old", "r-old", r.clock.Now(), fileWith(fileThread(4322458360))) // a cycle of the first flip
			r.fixes.mu.Lock()
			delete(r.fixes.owners, shopPR) // back to magnum
			r.fixes.mu.Unlock()
			r.clock.Add(time.Hour)
			r.tick()

			again := r.clock.Now()
			in := FixImport{}
			if magnums {
				in.Ledger = &fixwork.Ledger{Since: flipAt.Add(-time.Hour)}
			}
			r.fixes.mu.Lock()
			r.fixes.owners[shopPR] = fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: again, By: "magnum fix --handover"}
			r.fixes.imports[shopPR] = in
			r.fixes.mu.Unlock()
			r.threads.set(7, r.colleagueThread(4322458360))
			r.touch(shopPR)
			r.e.importFixes(r.ctx)
			if w := r.work(r.w.ID); !w.FlippedAt.Equal(again) || w.ImportedAt.IsZero() || !w.WorkedAt.IsZero() {
				t.Fatalf("the second import: flipped %v, imported %v, worked %v", w.FlippedAt, w.ImportedAt, w.WorkedAt)
			}
			got, err := r.e.checkImports(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			p, listed := importedPR(got, shopPR)
			if got.Differences != 0 || len(p.Diffs) != 0 || magnums && listed {
				t.Fatalf("--imported after the second import: %d differences, %+v (listed %v), apart %+v; want none, fix_seen as magnum has it",
					got.Differences, p, listed, got.Apart)
			}

			r.tick() // the first look after the import
			r.wantNothingOfTheOldCycles(1)
		})
	}
}

// A cycles record on disk before a PR's first import in the factory's
// registry (a build before this one, or a registry made again) hands
// nothing at the first look after the import either: the import's cursor
// covers a record it did not see written.
func TestACyclesRecordOnDiskBeforeTheImportHandsNothing(t *testing.T) {
	r := newLookRig(t)
	report := filepath.Join(t.TempDir(), "run-old", "fix-report.md") // its fixer's external file lists the thread, unanswered
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fixwork.WriteExternalFile(filepath.Join(filepath.Dir(report), fixwork.ExternalFile), *fileWith(fileThread(4322458360))); err != nil {
		t.Fatal(err)
	}
	r.fixes.mu.Lock()
	delete(r.fixes.owners, shopPR)
	r.fixes.mu.Unlock()
	writeCycles(t, r.layout, cartPR, lookCycle{Seq: 1, Run: "run-gone", Cycle: 1, Review: "r-gone", At: t0.Add(-2 * time.Hour)},
		lookCycle{Seq: 3, Run: "run-old", Cycle: 2, Report: report, Review: "r-old", At: t0.Add(-time.Hour)})
	r.fixes.handOver(cartPR)
	r.fixes.mu.Lock()
	r.fixes.imports[cartPR] = FixImport{Ledger: &fixwork.Ledger{Since: t0.Add(-3 * time.Hour)}}
	r.fixes.looks[cartPR] = r.lookPR(cartPR, headA)
	r.fixes.prs[cartPR] = r.fixes.looks[cartPR].fixPR()
	r.fixes.mu.Unlock()
	r.threads.set(8, r.colleagueThread(4322458360))
	r.tick()
	l := r.cart().Ledger
	if len(l.Handed) != 0 || len(l.Reviews) != 0 || l.Cycles != 3 {
		t.Fatalf("ledger: handed %v, reviews %v, cycles %d; want nothing of the cycles on disk, the cursor at 3", l.Handed, l.Reviews, l.Cycles)
	}
	if v, ok := r.verdictOf(cartPR); !ok || v.Verdict != fixwork.OpenFixing || !strings.Contains(v.Why, "starts a fix loop on 1 thread of a person") {
		t.Fatalf("verdict %+v, %v; want the thread fixed as work again", v, ok)
	}
}

// A first flip with no cycles record imports as before: the row's ledger is
// magnum's as it was (its cursor 0), and the factory's own first cycle
// after it is the look's to hand.
func TestAFirstFlipWithNoCyclesRecordImportsAsBefore(t *testing.T) {
	r := newLookRig(t)
	r.fixes.mu.Lock()
	delete(r.fixes.owners, shopPR)
	r.fixes.mu.Unlock()
	mag := fixwork.Ledger{Since: t0.Add(-3 * time.Hour), Reviews: []string{fixwork.ReviewKey("r-review")}}
	r.fixes.handOver(cartPR)
	r.fixes.mu.Lock()
	r.fixes.imports[cartPR] = FixImport{Ledger: &mag}
	r.fixes.looks[cartPR] = r.lookPR(cartPR, headA)
	r.fixes.prs[cartPR] = r.fixes.looks[cartPR].fixPR()
	r.fixes.mu.Unlock()
	r.e.importFixes(r.ctx)
	got, _ := json.Marshal(r.cart().Ledger)
	if want, _ := json.Marshal(mag); string(got) != string(want) {
		t.Fatalf("the imported ledger %s, want magnum's as it was, %s", got, want)
	}
	writeCycles(t, r.layout, cartPR, lookCycle{Seq: 1, Run: "run-f1", Cycle: 1, Review: "r-new", At: r.clock.Now()})
	r.tick()
	if l := r.cart().Ledger; !slices.Contains(l.Reviews, fixwork.ReviewKey("r-new")) || l.Handed[fixwork.ReviewKey("r-new")].IsZero() || l.Cycles != 1 {
		t.Fatalf("ledger: reviews %v, handed %v, cycles %d; want the factory's cycle after the import handed", l.Reviews, l.Handed, l.Cycles)
	}
}

// A cycles record that does not read holds the import (where the look's
// cursor stands cannot be told): the PR imports nothing and says why once,
// and imports once the record reads, its cursor at the record's last
// cycle.
func TestACyclesRecordThatDoesNotReadHoldsTheImport(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	fixes.imports[shopPR] = FixImport{Ledger: &fixwork.Ledger{Since: flipAt}}
	writeCyclesRaw(t, h.layout, shopPR, "{not json")
	h.tick()
	w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if !w.ImportedAt.IsZero() || len(h.eventsWith("fix.waits", "the factory's record of its cycles on the PR does not read")) != 1 {
		t.Fatalf("imported %v, fix.waits %+v; want no import, said why once", w.ImportedAt, h.events(0, "fix.waits"))
	}
	writeCycles(t, h.layout, shopPR, lookCycle{Seq: 2, Run: "run-old", Cycle: 1, Review: "r-old", At: flipAt})
	h.tick()
	if w := h.work(w.ID); w.ImportedAt.IsZero() || w.Ledger.Cycles != 2 {
		t.Fatalf("imported %v, cursor %d; want the import once the record reads, its cursor at 2", w.ImportedAt, w.Ledger.Cycles)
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

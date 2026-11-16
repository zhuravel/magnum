package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// `magnum factory fix --imported` (fix_imported.go): magnum's records of
// each PR the factory fixes, kind by kind, against what the import took of
// them for that flip (imported.json's took, read back from what it wrote).

// cartPR and offPR are two more PRs of yours, handed over and imported
// through the fix lane's own import.
var (
	cartPR = PRRef{Repo: "example/shop", Number: 8}
	offPR  = PRRef{Repo: "example/shop", Number: 9}
)

// cartRecords are magnum's records of cartPR, which the look covers: the
// open ledger, a CI fix, the look's start and re-run of the CI, a call you
// were asked and an optional call.
func cartRecords(at time.Time) FixImport {
	return FixImport{
		Ledger: &fixwork.Ledger{Reviews: []string{"r-review"}, FixerHeads: []string{headB}, Since: at.Add(-time.Hour),
			Handed: map[string]time.Time{"rv:r-review": at}},
		CIFix:      &fixwork.CIFixRecord{Starts: []fixwork.CIFixStart{{Head: headB, Entries: []string{"Completion"}, At: at, By: engine.AutofixBy}}},
		CIDispatch: &fixwork.CIStart{Head: headB, Workflow: "ci.yml", At: at},
		CIRerun:    &fixwork.CIRerun{Head: headB, ReadAt: at},
		Calls:      map[string]time.Time{"4302866759": at},
		Optional:   []fixwork.OptionalCall{{Thread: 4302866800, URL: "https://github.com/example/shop/pull/8#discussion_r4302866800", At: at}},
	}
}

// offRecords are magnum's records of offPR: your opt-out, and a held fix,
// which the import so drops.
func offRecords(at time.Time) FixImport {
	return FixImport{Off: &fixwork.FixOff{Since: at, By: "you"}, Held: &fixwork.HeldFix{Head: headA, At: at, By: engine.AutofixBy}}
}

// importedRig is the look's rig with the PRs of recs handed over and
// imported through the fix lane's import of magnum's records of them, and
// covered by the look (magnum's facts of each at headA, clean): one tick
// ran. The rig's own shop PR, imported by hand (no import ran), goes back
// to magnum.
func importedRig(t *testing.T, recs map[PRRef]FixImport) *lookRig {
	t.Helper()
	r := newLookRig(t)
	r.fixes.mu.Lock()
	delete(r.fixes.owners, shopPR)
	r.fixes.mu.Unlock()
	for ref, rec := range recs {
		r.fixes.handOver(ref)
		r.fixes.mu.Lock()
		r.fixes.imports[ref] = rec
		r.fixes.looks[ref] = r.lookPR(ref, headA)
		r.fixes.prs[ref] = r.fixes.looks[ref].fixPR()
		r.fixes.mu.Unlock()
	}
	r.tick()
	return r
}

// cart is cartPR's work.
func (r *lookRig) cart() registry.PRWork {
	r.t.Helper()
	w, err := r.reg.PRWorkOf(r.ctx, cartPR.Repo, cartPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

// kindCount is kind's counts in got (magnum's, the import's).
func kindCount(got ImportCheck, kind string) (int, int) {
	i := slices.IndexFunc(got.Kinds, func(k ImportKind) bool { return k.Kind == kind })
	if i < 0 {
		return -1, -1
	}
	return got.Kinds[i].Magnum, got.Kinds[i].Imported
}

// importedPR is PR ref as got lists it (ok false: not listed).
func importedPR(got ImportCheck, ref PRRef) (ImportedPR, bool) {
	i := slices.IndexFunc(got.PRs, func(p ImportedPR) bool { return p.PR == prLabel(ref) })
	if i < 0 {
		return ImportedPR{}, false
	}
	return got.PRs[i], true
}

// The import takes each of magnum's records, kind by kind, and the check
// finds each of them as the import took it: one of each kind, magnum 1 and
// imported 1, and no difference, after the factory's look ran on the
// imported PR (its ledger written, the base's CI and the failed jobs read
// into its CI record, the runs magnum named ran again: none of it marks
// the PR worked). The kinds the factory's own records moved since are
// named, never counted: what the import took stands.
func TestTheImportedRecordsMatchMagnumsRowsKindByKind(t *testing.T) {
	r := importedRig(t, map[PRRef]FixImport{cartPR: cartRecords(t0.Add(-2 * time.Hour)), offPR: offRecords(t0.Add(-2 * time.Hour))})
	w := r.cart()
	if w.ImportedAt.IsZero() || !w.WorkedAt.IsZero() || w.Phase != registry.PRWorkIdle {
		t.Fatalf("the imported row: imported %v, worked %v, phase %s", w.ImportedAt, w.WorkedAt, w.Phase)
	}
	if _, ok := r.verdictOf(cartPR); !ok {
		t.Fatal("the look wrote no verdict of the imported PR: it did not run on it")
	}
	if err := r.e.updateCIFix(r.ctx, &w, func(c *fixwork.CIFixRecord) bool { // the look's reads of the base's CI and the failed jobs
		c.Base = fixwork.CIBaseRead{Head: headA, Key: "Completion", Tip: headB, At: r.clock.Now()}
		c.Read = fixwork.CIFailRead{Head: headA, Key: "Completion", At: r.clock.Now(), File: "ci-read.md"}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { // the runs magnum named ran again (noteRunMoved)
		s, rr := w.CIDispatch, w.CIRerun
		s.Moved, rr.Moved = r.clock.Now(), r.clock.Now()
		u.CIDispatch(s)
		u.CIRerun(rr)
	}); err != nil {
		t.Fatal(err)
	}
	if w := r.cart(); !w.WorkedAt.IsZero() {
		t.Fatalf("the look's moves marked the PR worked (%v)", w.WorkedAt)
	}

	got, err := r.e.checkImports(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Differences != 0 {
		t.Fatalf("%d differences: %+v", got.Differences, got.PRs)
	}
	for _, kind := range ImportKinds {
		if m, i := kindCount(got, kind); m != 1 || i != 1 {
			t.Errorf("%s: magnum %d, imported %d; want 1 and 1", kind, m, i)
		}
	}
	p, ok := importedPR(got, cartPR)
	if !ok || len(p.Diffs) != 0 || !slices.Equal(p.Moved, []string{"fix_seen", "ci_fix", "ci_dispatch", "ci_rerun"}) {
		t.Fatalf("#8: %+v (listed %v); want no difference, the ledger and the CI records named as moved since the import", p, ok)
	}
}

// An import that lost one of magnum's records (here it read no CI re-run,
// which magnum's registry holds) is named: that kind's counts differ, and
// the PR is listed with it, both sides said.
func TestAnImportThatLostARecordIsNamed(t *testing.T) {
	recs := cartRecords(t0.Add(-2 * time.Hour))
	lost := recs
	lost.CIRerun = nil
	r := importedRig(t, map[PRRef]FixImport{cartPR: lost})
	r.fixes.mu.Lock()
	r.fixes.imports[cartPR] = recs // magnum's rows, still there: the import only reads them
	r.fixes.mu.Unlock()
	got, err := r.e.checkImports(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m, i := kindCount(got, "ci_rerun"); m != 1 || i != 0 || got.Differences != 1 {
		t.Fatalf("ci_rerun: magnum %d, imported %d, %d differences; want 1, 0 and 1", m, i, got.Differences)
	}
	p, ok := importedPR(got, cartPR)
	if !ok || len(p.Diffs) != 1 || p.Diffs[0].Kind != "ci_rerun" || p.Diffs[0].Magnum == "" || p.Diffs[0].Imported != "" {
		t.Fatalf("#8: %+v (listed %v); want ci_rerun named: magnum's, none taken", p, ok)
	}
}

// A PR handed over with none of magnum's records of the eight kinds (a
// quiet PR on a watch whose autofix is not "open", where magnum's look
// keeps no ledger) shows no difference: the import took nothing, and its
// record says so (imported.json's took is {}, never null or left out).
// A record with no took key, as an import of a build before T4d.6 kept
// it, is still no record of what the import took: it stops the check.
func TestAPRHandedOverWithNoRecordsShowsNoDifference(t *testing.T) {
	r := importedRig(t, map[PRRef]FixImport{cartPR: {}})
	path := filepath.Join(r.layout.FactoryPRWork(cartPR.Repo, cartPR.Number), fixImportedFile)
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), `"took": {}`) {
		t.Fatalf("imported.json = %s (%v); want what the import took, nothing, written as {}", b, err)
	}
	got, err := r.e.checkImports(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := importedPR(got, cartPR); got.Differences != 0 || len(got.Apart) != 0 || len(p.Diffs) != 0 { // the look's ledger is named as moved
		t.Fatalf("%d differences, apart %+v, %+v; want none for a PR that had no records", got.Differences, got.Apart, p)
	}
	for _, kind := range ImportKinds {
		if m, i := kindCount(got, kind); m != 0 || i != 0 {
			t.Errorf("%s: magnum %d, imported %d; want 0 and 0", kind, m, i)
		}
	}

	if err := os.WriteFile(path, []byte(`{"flipped":"`+flipAt.Format(time.RFC3339)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = r.e.checkImports(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := importApart(got, cartPR); !a.Fails || !strings.Contains(a.Why, "kept no record of what it took") || got.Differences != 1 {
		t.Fatalf("apart %+v, %d differences; want a record with no took key a failure, as before", a, got.Differences)
	}
}

// A PR the factory worked since its import is listed apart and not
// compared: its records moved on with the work. One not imported for its
// handover yet, and one whose import kept no record of what it took (an
// import of a build before), stop the check.
func TestAPRWorkedSinceItsImportIsNotCompared(t *testing.T) {
	r := importedRig(t, map[PRRef]FixImport{cartPR: cartRecords(t0.Add(-2 * time.Hour)), offPR: offRecords(t0.Add(-2 * time.Hour))})
	w := r.cart()
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		l := w.Ledger
		l.Handed = map[string]time.Time{"rv:r-later": r.clock.Now()}
		u.Ledger(l)
		u.Worked()
	}); err != nil {
		t.Fatal(err)
	}
	r.fixes.mu.Lock()
	r.fixes.imports[cartPR] = FixImport{} // magnum's rows differ from what the import took: no matter, the records moved on
	r.fixes.mu.Unlock()
	got, err := r.e.checkImports(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if why := importApart(got, cartPR); !strings.Contains(why.Why, "worked since its import") || why.Fails || got.Differences != 0 {
		t.Fatalf("#8: apart %+v, %d differences; want it apart, worked since its import, not counted", why, got.Differences)
	}
	if _, listed := importedPR(got, cartPR); listed {
		t.Fatal("#8, worked since its import, was compared")
	}
	if m, i := kindCount(got, "fix_seen"); m != 0 || i != 0 {
		t.Fatalf("fix_seen: magnum %d, imported %d; want a PR apart left out of the counts", m, i)
	}

	other := PRRef{Repo: "example/shop", Number: 10}
	r.fixes.handOver(other) // handed over, its import still to come
	got, err = r.e.checkImports(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := importApart(got, other); !a.Fails || !strings.Contains(a.Why, "not imported for its handover") || got.Differences != 1 {
		t.Fatalf("#10: apart %+v, %d differences; want a failure, not imported yet", a, got.Differences)
	}
	r.fixes.mu.Lock()
	r.fixes.owners[offPR] = fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flipAt.Add(time.Hour), By: "magnum fix --handover"} // a new flip
	r.fixes.mu.Unlock()
	got, err = r.e.checkImports(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := importApart(got, offPR); !a.Fails || !strings.Contains(a.Why, "not imported for its handover") {
		t.Fatalf("#9, handed over again since its import: apart %+v; want a failure, its new flip not imported yet", a)
	}

	r.fixes.handOver(shopPR) // imported by hand, as a build before kept it
	path := filepath.Join(r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number), fixImportedFile)
	b, err := json.Marshal(fixImported{Flipped: flipAt})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = r.e.checkImports(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := importApart(got, shopPR); !a.Fails || !strings.Contains(a.Why, "kept no record of what it took") {
		t.Fatalf("#7, imported by hand with no record of what it took: apart %+v; want a failure", a)
	}
}

// importApart is PR ref as got lists it apart (zero: it does not).
func importApart(got ImportCheck, ref PRRef) ApartPR {
	i := slices.IndexFunc(got.Apart, func(a ApartPR) bool { return a.PR == prLabel(ref) })
	if i < 0 {
		return ApartPR{}
	}
	return got.Apart[i]
}

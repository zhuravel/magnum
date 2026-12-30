package factory

// `magnum factory fix --imported` (DECISIONS "The switch day's tools"; plan
// section 8, step 7: once every own PR flipped, the imported records must
// match magnum's counts, else the day stops). The import of a PR's records
// (importFix) writes down, kind by kind, what it took (imported.json's
// Took: the digest of each record as it wrote it, read back from the PR
// work's row and the file), and the check sets magnum's rows, which the
// import only reads and which are still there, beside it: magnum's
// fix_off, fix_seen, ci_fix, ci_dispatch, ci_rerun, fix_calls,
// optional_calls and fix_held of each PR the factory fixes, against what
// the import took of each for that flip. What the import took stands
// however the factory's look moved its own records since (the ledger's
// read, spell, conflict and approval; the CI records' reads and moved
// runs), which mark no PR worked: such a kind is named as moved, never
// counted. A PR worked since its import is listed apart: its records moved
// on with the work. A PR not imported for its handover, or whose import
// kept no record of what it took, stops the day.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
)

// ImportKinds are the kinds of magnum's records the import takes, by
// magnum's key (pr.<id>.<kind>), in the order the check prints them.
var ImportKinds = []string{"fix_off", "fix_seen", "ci_fix", "ci_dispatch", "ci_rerun", "fix_calls", "optional_calls", "fix_held"}

// ImportCheck is `magnum factory fix --imported`'s answer: per kind, how
// many of the PRs it compared have the record in magnum's registry and
// how many the import took; each PR with a difference or a record the
// factory moved since its import; each PR listed apart and why; and the
// differences, a failure apart included (the command exits 1 on any).
type ImportCheck struct {
	Kinds       []ImportKind `json:"kinds"`
	PRs         []ImportedPR `json:"prs"`
	Apart       []ApartPR    `json:"apart"`
	Differences int          `json:"differences"`
}

// ImportKind is one kind's counts: the PRs magnum has the record of, and
// those the import took it of.
type ImportKind struct {
	Kind     string `json:"kind"`
	Magnum   int    `json:"magnum"`
	Imported int    `json:"imported"`
}

// ImportedPR is one PR the check compared (owner/name#N): the kinds whose
// record magnum has otherwise than the import took it, and the kinds whose
// record the factory's own work moved since (Moved: named, not counted).
type ImportedPR struct {
	PR    string       `json:"pr"`
	Diffs []ImportDiff `json:"diffs,omitempty"`
	Moved []string     `json:"moved,omitempty"`
}

// ImportDiff is one kind magnum has otherwise than the import took it: the
// digest of each side's record ("" for none).
type ImportDiff struct {
	Kind     string `json:"kind"`
	Magnum   string `json:"magnum"`
	Imported string `json:"imported"`
}

// recordDigest is the digest of a record v as JSON (fixwork's types, so a
// record keeps its form across the import): the first 16 hex digits of
// its SHA-256.
func recordDigest(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "unreadable"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// ledgerDigested is ledger l as its digest takes it: without the look's
// cursor of the factory's cycles (Cycles), the factory's own, which the
// import sets (atCycles) and a ledger of magnum's never holds, so the
// ledger the import wrote is magnum's on both sides of the check (E1 of
// the brief check of T4d.6's follow-up). nil for none.
func ledgerDigested(l *fixwork.Ledger) *fixwork.Ledger {
	if l == nil {
		return nil
	}
	c := *l
	c.Cycles = 0
	return &c
}

// tookOf are the digests, by kind, of the records of in that it has (a
// kind it lacks is absent): magnum's rows, as the check reads them now.
func tookOf(in FixImport) map[string]string {
	out := map[string]string{}
	add := func(kind string, has bool, v any) {
		if has {
			out[kind] = recordDigest(v)
		}
	}
	add("fix_off", in.Off != nil, in.Off)
	add("fix_seen", in.Ledger != nil, ledgerDigested(in.Ledger))
	add("ci_fix", in.CIFix != nil, in.CIFix)
	add("ci_dispatch", in.CIDispatch != nil, in.CIDispatch)
	add("ci_rerun", in.CIRerun != nil, in.CIRerun)
	add("fix_calls", len(in.Calls) > 0, in.Calls)
	add("optional_calls", len(in.Optional) > 0, in.Optional)
	add("fix_held", in.Held != nil, in.Held)
	return out
}

// noteTook records in imported.json what the import of PR work w in o's
// flip took of magnum's records in (queue: it queued the held fix), kind
// by kind, read back from what it wrote: the row's records and the file's
// calls, optional calls and queued held fix. A held fix it did not queue
// (your opt-out, a loop at work) is taken all the same: its drop is the
// import's word on it (fix.imported says why). A write that fails is
// logged: the import stands, and the check stops on the PR, whose import
// kept no record of what it took.
func (e *Engine) noteTook(ctx context.Context, w registry.PRWork, o FixOwned, in FixImport, queue bool) {
	path := filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixImportedFile)
	rec := fixImported{Flipped: o.Owner.At.UTC()}
	if b, err := os.ReadFile(path); err == nil { // what the import wrote first, of this flip
		var prev fixImported
		if json.Unmarshal(b, &prev) == nil && prev.Flipped.Equal(rec.Flipped) {
			rec = prev
		}
	}
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil {
		e.log.Warn("fix lane: the import's record of what it took", "work", w.ID, "err", err)
		return
	}
	held := in.Held
	if queue {
		held = rec.Held
	}
	rec.Took = tookOf(FixImport{Off: cur.FixOff, Ledger: &cur.Ledger, CIFix: &cur.CIFix, CIDispatch: &cur.CIDispatch, CIRerun: &cur.CIRerun,
		Calls: rec.Calls, Optional: rec.Optional, Held: held})
	for _, r := range []struct {
		kind string
		has  bool
	}{{"fix_off", in.Off != nil}, {"fix_seen", in.Ledger != nil}, {"ci_fix", in.CIFix != nil}, {"ci_dispatch", in.CIDispatch != nil},
		{"ci_rerun", in.CIRerun != nil}, {"fix_calls", len(in.Calls) > 0}, {"optional_calls", len(in.Optional) > 0}, {"fix_held", in.Held != nil}} {
		if !r.has { // a kind magnum had none of: the import took none, whatever the row held before
			delete(rec.Took, r.kind)
		}
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = fsx.WriteFileAtomic(path, b, 0o600)
	}
	if err != nil {
		e.log.Warn("fix lane: the import's record of what it took", "work", w.ID, "err", err)
	}
}

// CheckImports is `magnum factory fix --imported` over the registries of
// layout l, configured by cfg (the file's doc). It opens magnum's registry
// read only and the factory's with mode=ro (registry.OpenReadOnly), never
// migrating either, reads no GitHub and writes nothing, so it runs beside
// both daemons. No factory registry has imported nothing.
func CheckImports(ctx context.Context, l paths.Layout, cfg *config.Config) (ImportCheck, error) {
	var reg *registry.Registry
	if fsx.Exists(l.FactoryDB()) {
		var err error
		if reg, err = registry.OpenReadOnly(l.FactoryDB()); err != nil {
			return ImportCheck{}, err
		}
		defer reg.Close()
	}
	m := &magnumRegistry{l: l, cfg: cfg, now: time.Now, dueSince: map[int64]time.Time{}}
	e := New(Deps{Config: cfg, Layout: l, Fixes: m, Registry: reg})
	defer e.bgCancel()
	return e.checkImports(ctx)
}

// checkImports is the check (the file's doc) over the engine's magnum
// registry (Fixes) and its own (reg; nil: none).
func (e *Engine) checkImports(ctx context.Context) (ImportCheck, error) {
	owned, err := e.d.Fixes.FactoryOwned(ctx)
	if err != nil {
		return ImportCheck{}, err
	}
	out := ImportCheck{PRs: []ImportedPR{}, Apart: []ApartPR{}}
	counts := map[string]*ImportKind{}
	for _, k := range ImportKinds {
		out.Kinds = append(out.Kinds, ImportKind{Kind: k})
	}
	for i := range out.Kinds {
		counts[out.Kinds[i].Kind] = &out.Kinds[i]
	}
	for _, o := range owned {
		label := prLabel(o.Ref)
		apart := func(why string, fails bool) {
			out.Apart = append(out.Apart, ApartPR{PR: label, Why: why, Fails: fails})
			if fails {
				out.Differences++
			}
		}
		w, took, why, fails, err := e.importedOf(ctx, o)
		switch {
		case err != nil:
			return ImportCheck{}, err
		case why != "":
			apart(why, fails)
			continue
		}
		in, err := e.d.Fixes.FixImport(ctx, o.Ref)
		if err != nil {
			apart("magnum's records of it do not read: "+err.Error(), true)
			continue
		}
		if _, over := e.offOver(ctx, w, in.Off); over && took["fix_off"] == "" {
			in.Off = nil // fix_off.go: a session's that was over at the import, which left it out
		}
		mag := tookOf(in)
		p := ImportedPR{PR: label}
		for _, k := range ImportKinds {
			if mag[k] != "" {
				counts[k].Magnum++
			}
			if took[k] != "" {
				counts[k].Imported++
			}
			if mag[k] != took[k] {
				p.Diffs = append(p.Diffs, ImportDiff{Kind: k, Magnum: mag[k], Imported: took[k]})
				out.Differences++
			}
		}
		p.Moved = movedSince(w, took)
		if len(p.Diffs) > 0 || len(p.Moved) > 0 {
			out.PRs = append(out.PRs, p)
		}
	}
	return out, nil
}

// importedOf is PR o's work as the check reads it: its row and what its
// import took (imported.json's Took), or why it is listed apart (fails: it
// stops the day): not imported for o's flip, worked since its import (not
// compared), or an import that kept no record of what it took.
func (e *Engine) importedOf(ctx context.Context, o FixOwned) (registry.PRWork, map[string]string, string, bool, error) {
	notYet := "not imported for its handover of " + o.Owner.At.Local().Format("Jan 2 15:04") + " yet: the factory imports it at its next " +
		"tick with [factory] fix on; run the check again then"
	if e.reg == nil {
		return registry.PRWork{}, nil, notYet, true, nil
	}
	w, err := e.reg.PRWorkOf(ctx, o.Ref.Repo, o.Ref.Number)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return w, nil, notYet, true, nil
	case err != nil:
		return w, nil, "", false, fmt.Errorf("the factory's registry: %w", err)
	case w.ImportedAt.IsZero() || !w.FlippedAt.Equal(o.Owner.At):
		return w, nil, notYet, true, nil
	case !w.WorkedAt.IsZero():
		return w, nil, "worked since its import (" + w.WorkedAt.Local().Format("Jan 2 15:04") + "): its records moved on with the work", false, nil
	}
	rec, ok := tookRecord(filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixImportedFile), o.Owner.At)
	if !ok {
		return w, nil, "its import kept no record of what it took (an import of a build before, or its record could not be written): " +
			"compare its records by hand", true, nil
	}
	return w, rec.Took, "", false, nil
}

// tookRecord is imported.json at path when it is flip's and says what the
// import took; ok false for none, one that does not read, another flip's,
// or one an import before T4d.6 wrote.
func tookRecord(path string, flip time.Time) (fixImported, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return fixImported{}, false
	}
	var rec fixImported
	if json.Unmarshal(b, &rec) != nil || !rec.Flipped.Equal(flip) || rec.Took == nil {
		return fixImported{}, false
	}
	return rec, true
}

// movedSince are the kinds of PR work w's row whose record the factory's
// own records moved since the import took took (fix_off, fix_seen, ci_fix,
// ci_dispatch, ci_rerun: the look's reads mark no PR worked); the calls,
// the optional calls and the held fix stay in imported.json as taken.
func movedSince(w registry.PRWork, took map[string]string) []string {
	now := map[string]string{}
	add := func(kind string, v, zero any) {
		if recordDigest(v) != recordDigest(zero) {
			now[kind] = recordDigest(v)
		}
	}
	add("fix_off", w.FixOff, (*fixwork.FixOff)(nil))
	add("fix_seen", ledgerDigested(&w.Ledger), &fixwork.Ledger{}) // as the import took it: the cursor the import set is no move
	add("ci_fix", &w.CIFix, &fixwork.CIFixRecord{})
	add("ci_dispatch", &w.CIDispatch, &fixwork.CIStart{})
	add("ci_rerun", &w.CIRerun, &fixwork.CIRerun{})
	var out []string
	for _, k := range []string{"fix_off", "fix_seen", "ci_fix", "ci_dispatch", "ci_rerun"} {
		if now[k] != took[k] {
			out = append(out, k)
		}
	}
	return out
}

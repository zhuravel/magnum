package factory

// The import of magnum's fix records (plan section 3; DECISIONS "The
// factory's fix lane up to the fixer's turn"): once per handover of a PR to
// the factory (its owner row's flip, FixOwner.At), the factory reads the
// records of magnum's fix loop that carry your intent and the loop's caps
// (your opt-out fix_off, the open ledger fix_seen, the CI fixes ci_fix,
// the look's starts and re-runs of the PR's CI ci_dispatch and ci_rerun,
// the times of the fixer's calls fix_calls and the optional calls
// optional_calls) with internal/fixwork's types, so each keeps its format,
// and a held fix left at the switch (fix_held) becomes a queued fix, whose
// start keeps magnum's rule of a held fix's start (fixStartable: it is
// dropped once the PR moved off the head it was held at). The
// import is one effect keyed by the flip: the PR's work row takes the
// records, flipped_at (the flip) and imported_at in one write, so a restart
// before it reads them again and one after it finds the flip imported and
// reads nothing. The calls, which the row has no column for, go first to
// imported.json in the PR work's folder (the settle's, T4a.2), and so does
// the held fix it queues (queuedHeld, its start's); after its write, the
// file takes what it took of each kind, read back from what it wrote
// (noteTook, for `magnum factory fix --imported`). The import
// only reads magnum's rows, which stay as they are (the one-way rollback),
// and never sets worked_at: a PR the factory has not worked since may go
// back to magnum. A PR handed over again after a return has a new flip, and
// imports again; one put back under its first flip (FixOwner.Flipped) does
// not. The ledger the row holds after the import (magnum's, or with none of
// magnum's the one it keeps) has the look's cursor of the factory's cycles
// at the last one the PR's cycles.json holds (atCycles; the reviewer's P3-2
// on T4d.6): the record is never removed, and its cycles of an earlier
// flip, or of a build before, hand nothing at the first look after a new
// flip. A record that does not read refuses the import.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixImportedFile holds, in a PR work's folder, the records of magnum's the
// pr_work row has no column for: the times of the fixer's calls and the
// optional calls, as magnum wrote them, and the held fix the import
// queued (when it was asked, on which head, by whom), with the flip they
// came with.
const fixImportedFile = "imported.json"

// fixImported is fixImportedFile's content: the flip, the calls, the
// optional calls and the held fix it queued, and what the import took of
// magnum's records (Took: by kind, ImportKinds, the digest of the record as
// it wrote it, recordDigest; a kind it took nothing of is absent), which
// `magnum factory fix --imported` compares magnum's rows with. Took is
// written even when the import took nothing ({}: magnum had none of the
// kinds), so that it stays apart from no record of what was taken (null,
// or no key: an import of a build before T4d.6).
type fixImported struct {
	Flipped  time.Time              `json:"flipped"`
	Calls    map[string]time.Time   `json:"calls,omitempty"`
	Optional []fixwork.OptionalCall `json:"optional,omitempty"`
	Held     *fixwork.HeldFix       `json:"held,omitempty"`
	Took     map[string]string      `json:"took"`
}

// importedCalls are the calls and optional calls the import took of
// magnum's records of PR work w (imported.json: fix_calls by thread, and
// optional_calls); false for none, or a file that does not read.
func (e *Engine) importedCalls(w registry.PRWork) (fixImported, bool) {
	b, err := os.ReadFile(filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixImportedFile))
	if err != nil {
		return fixImported{}, false
	}
	var in fixImported
	if json.Unmarshal(b, &in) != nil || (len(in.Calls) == 0 && len(in.Optional) == 0) {
		return fixImported{}, false
	}
	return in, true
}

// queuedHeld is the held fix magnum left at the switch when PR work w's
// queued fix is that fix (the import queued it, fixImported.Held), nil when
// it is another: one of a file from an earlier flip, one you asked on
// another head since (fixQueue moves a queued fix to the newest head), and
// every fix after the factory first worked the PR. Its start keeps
// magnum's rule of a held fix's start (fixStartable).
func (e *Engine) queuedHeld(w registry.PRWork) (*fixwork.HeldFix, error) {
	if !w.WorkedAt.IsZero() {
		return nil, nil
	}
	path := filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixImportedFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var in fixImported
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if in.Held == nil || !in.Flipped.Equal(w.FlippedAt) || in.Held.Head != w.Head {
		return nil, nil
	}
	return in.Held, nil
}

// importFixes imports, once per flip, the records of each PR magnum handed
// to the factory (the file's doc). A PR whose read fails is left for the
// next tick, with a fix.import_failed event once while it fails; its fix
// starts only once it imported (ownerRefusal).
func (e *Engine) importFixes(ctx context.Context) {
	owned, err := e.d.Fixes.FactoryOwned(ctx)
	if err != nil {
		e.log.Warn("fix lane: read the PRs magnum handed over", "err", err)
		return
	}
	for _, o := range owned {
		w, err := e.reg.EnsurePRWork(ctx, o.Ref.Repo, o.Ref.Number)
		if err != nil {
			e.log.Warn("fix lane: the work of a PR handed over", "pr", prLabel(o.Ref), "err", err)
			continue
		}
		if w.FlippedAt.Equal(o.Owner.At) && !w.ImportedAt.IsZero() {
			continue // imported for this flip
		}
		if err := e.importFix(ctx, w, o); err != nil {
			e.fixNote(ctx, w, "import: "+err.Error(), "the records magnum kept of its fix loop on the PR do not import ("+err.Error()+
				"): the factory starts no fix on it until they do")
			e.log.Warn("fix lane: import a PR's fix records", "pr", prLabel(o.Ref), "err", err)
		}
	}
}

// importFix imports the records of PR work w that magnum handed over in
// o's flip (importFixes).
func (e *Engine) importFix(ctx context.Context, w registry.PRWork, o FixOwned) error {
	in, err := e.d.Fixes.FixImport(ctx, o.Ref)
	if err != nil {
		return err
	}
	ledger, setLedger, err := e.importedLedger(w, in)
	if err != nil {
		return err
	}
	ledger.Kept = w.Ledger.Kept // fix_kept.go: the commits the factory kept before this flip are still in the clone
	ended := ""
	if why, over := e.offOver(ctx, w, in.Off); over { // fix_off.go: a session's that ended on the way holds nothing back
		ended = fmt.Sprintf("no opt-out, since %s's was over (%s)", in.Off.Who(), why)
		in.Off = nil
	}
	queue := in.Held != nil && in.Off == nil && w.Phase == registry.PRWorkIdle
	if len(in.Calls) > 0 || len(in.Optional) > 0 || queue {
		dir := e.d.Layout.FactoryPRWork(w.Repo, w.Number)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		rec := fixImported{Flipped: o.Owner.At.UTC(), Calls: in.Calls, Optional: in.Optional}
		if queue {
			rec.Held = in.Held
		}
		b, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return err
		}
		if err := fsx.WriteFileAtomic(filepath.Join(dir, fixImportedFile), b, 0o600); err != nil {
			return err
		}
	}
	from, to := []string(nil), ""
	if queue {
		from, to = []string{registry.PRWorkIdle}, registry.PRWorkQueued
		e.dropAsk(w) // fix_open_start.go: the held fix is magnum's, asked as it held it
	}
	cycles := e.fixCap(w.Repo)
	err = e.reg.UpdatePRWork(ctx, w.ID, from, to, func(u *registry.PRWorkUpdate) {
		u.FixOff(in.Off)
		if setLedger {
			u.Ledger(ledger)
		}
		if in.CIFix != nil {
			u.CIFix(*in.CIFix)
		}
		if in.CIDispatch != nil {
			u.CIDispatch(*in.CIDispatch)
		}
		if in.CIRerun != nil {
			u.CIRerun(*in.CIRerun)
		}
		u.Set("flipped_at", o.Owner.At)
		u.Set("imported_at", e.now())
		if queue {
			u.Set("head", in.Held.Head)
			u.Set("cycle", 1)
			u.Set("cap", cycles)
		}
	})
	if err != nil {
		return err
	}
	e.noteTook(ctx, w, o, in, queue) // fix_imported.go: what it took, read back from what it wrote
	delete(e.fixNotes, w.ID)
	var got []string
	for _, r := range []struct {
		name string
		has  bool
	}{{"the opt-out " + in.Off.Who() + " made", in.Off != nil}, {ended, ended != ""},
		{"the open ledger", in.Ledger != nil}, {"the CI fixes", in.CIFix != nil},
		{"the CI start", in.CIDispatch != nil}, {"the CI re-run", in.CIRerun != nil}, {fmt.Sprintf("%d call(s) you were asked", len(in.Calls)),
			len(in.Calls) > 0}, {fmt.Sprintf("%d optional call(s)", len(in.Optional)), len(in.Optional) > 0},
		{"a held fix", in.Held != nil}} {
		if r.has {
			got = append(got, r.name)
		}
	}
	what := "nothing"
	if len(got) > 0 {
		what = strings.Join(got, ", ")
	}
	text := fmt.Sprintf("%s: imported magnum's fix records of its handover at %s: %s", workKey(w),
		o.Owner.At.Local().Format("Jan 2 15:04"), what)
	switch {
	case queue:
		text += fmt.Sprintf("; the held fix is queued at %s", textx.ShortSHA(in.Held.Head))
	case in.Held != nil && in.Off != nil:
		text += "; the held fix is not queued: " + offWhy(in.Off)
	case in.Held != nil:
		text += fmt.Sprintf("; the held fix is not queued: the PR's fix work is %s", w.Phase)
	}
	e.event(ctx, w.TaskID, "fix.imported", registry.PhaseInfo, text)
	return nil
}

// importedLedger is the ledger PR work w's row holds after the import of in
// (the file's doc): magnum's, or, magnum having none, the one the row
// keeps, with the look's cursor of the factory's cycles at the last one
// the PR's record holds; set is false when the row keeps its own as it is
// (magnum has none, and its cursor stands there already). A record that
// does not read is an error.
func (e *Engine) importedLedger(w registry.PRWork, in FixImport) (l fixwork.Ledger, set bool, err error) {
	seq, err := cyclesSeq(e.d.Layout, w.Repo, w.Number)
	if err != nil {
		return fixwork.Ledger{}, false, err
	}
	from := in.Ledger
	if from == nil {
		if w.Ledger.Cycles == seq {
			return fixwork.Ledger{}, false, nil
		}
		from = &w.Ledger
	}
	return *atCycles(from, seq), true, nil
}

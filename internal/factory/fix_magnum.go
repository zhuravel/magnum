package factory

// What the fix lane reads of magnum's registry (DECISIONS "The factory's fix
// lane up to the fixer's turn"), read only and never migrated, as every read
// of it (magnum.go): who fixes a PR (its owner row, read afresh at each
// start, never from a poll's cache: the fixer side fails closed), the PRs
// magnum handed over (the import's list), the records the import reads
// once per flip with internal/fixwork's types, and the PR as the fixer's
// pane needs it.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// MagnumFixes is magnum's registry as the fix lane reads it: FixOwner, the
// PR's owner row (ok false: none, so magnum fixes the PR; an error: a read
// that failed or a row that does not parse, which refuses a start),
// FactoryOwned, the PRs whose row names the factory, with their flips,
// FixImport, the records of magnum's fix loop the import takes once per
// flip, and FixPR, the PR as the fixer's start reads it.
type MagnumFixes interface {
	FixOwner(ctx context.Context, ref PRRef) (fixwork.FixOwner, bool, error)
	FactoryOwned(ctx context.Context) ([]FixOwned, error)
	FixImport(ctx context.Context, ref PRRef) (FixImport, error)
	FixPR(ctx context.Context, ref PRRef) (FixPR, error)
}

// magnum's registry is the fix lane's: the factory daemon wires Deps.Fixes
// from NewMagnum's value by this interface, so a method it loses fails the
// build rather than leaving the lane unwired.
var _ MagnumFixes = (*magnumRegistry)(nil)

// FixOwned is a PR magnum handed to the factory: the PR and its owner row.
type FixOwned struct {
	Ref   PRRef
	Owner fixwork.FixOwner
}

// FixImport are the records of magnum's fix loop on a PR that the factory
// imports once per flip (plan section 3), each in fixwork's type and nil or
// zero when magnum has none: your opt-out (fix_off), the open ledger
// (fix_seen), the CI fixes (ci_fix), the look's starts and re-runs of the
// PR's CI (ci_dispatch, ci_rerun), when the fixer made each call you were
// asked to decide (fix_calls: a thread's first comment id, as magnum keys
// it, and the time) and the optional calls (optional_calls), and a held fix
// left at the switch (fix_held), which becomes a queued fix.
type FixImport struct {
	Off        *fixwork.FixOff
	Ledger     *fixwork.Ledger
	CIFix      *fixwork.CIFixRecord
	CIDispatch *fixwork.CIStart
	CIRerun    *fixwork.CIRerun
	Calls      map[string]time.Time
	Optional   []fixwork.OptionalCall
	Held       *fixwork.HeldFix
}

// FixPR is one of your PRs as magnum's registry says it, for the fixer's
// start: whether magnum has it (Found) and GitHub has it open, its URL, its
// head and branches, its repository's default branch, and magnum's last
// posted review (HasReview: its summary, with the reviewed head and its
// URL), which the fixer fixes.
type FixPR struct {
	Found, Open                 bool
	URL, Head, HeadRef, BaseRef string
	DefaultBranch, Author       string
	Identity                    string
	HasReview                   bool
	Review                      store.ReviewSummary
}

// The keys of magnum's fix records on PR prID (engine's kvPR*, as magnum
// writes them; KVPRFixOwner is fixwork's).
func fixRecordKey(prID int64, record string) string {
	return "pr." + strconv.FormatInt(prID, 10) + "." + record
}

// magnumFixPR is PR ref's row in st, with its repository; ok false when magnum
// has neither.
func magnumFixPR(ctx context.Context, st *store.Store, ref PRRef) (store.Repo, store.PR, bool, error) {
	repo, err := st.RepoByFullName(ctx, ref.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return store.Repo{}, store.PR{}, false, nil
	} else if err != nil {
		return store.Repo{}, store.PR{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, ref.Number)
	if errors.Is(err, store.ErrNotFound) {
		return repo, store.PR{}, false, nil
	} else if err != nil {
		return store.Repo{}, store.PR{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	return repo, pr, true, nil
}

// FixOwner reads PR ref's owner row in magnum's registry, now: false for no
// row, no PR and no registry (magnum fixes the PR, or nobody does), an
// error for a read that failed and a row that does not parse.
func (m *magnumRegistry) FixOwner(ctx context.Context, ref PRRef) (fixwork.FixOwner, bool, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return fixwork.FixOwner{}, false, err
	}
	defer st.Close()
	_, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return fixwork.FixOwner{}, false, err
	}
	raw, ok, err := st.GetKV(ctx, fixwork.KVPRFixOwner(pr.ID))
	if err != nil {
		return fixwork.FixOwner{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	if !ok {
		return fixwork.FixOwner{}, false, nil
	}
	o, err := fixwork.ParseFixOwner(raw)
	if err != nil {
		return fixwork.FixOwner{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	return o, true, nil
}

// FactoryOwned lists the PRs whose owner row in magnum's registry names the
// factory, oldest PR first; a row that does not parse, or names a PR
// magnum no longer has, is left out (its start reads it afresh and
// refuses). No registry lists none.
func (m *magnumRegistry) FactoryOwned(ctx context.Context) ([]FixOwned, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return nil, err
	}
	defer st.Close()
	vals, err := st.KVValues(ctx, "pr.*.fix_owner")
	if err != nil {
		return nil, fmt.Errorf("magnum's registry: %w", err)
	}
	var out []FixOwned
	repos := map[int64]store.Repo{}
	for key, raw := range vals {
		var id int64
		if _, err := fmt.Sscanf(key, "pr.%d.", &id); err != nil || fixwork.KVPRFixOwner(id) != key {
			continue
		}
		o, err := fixwork.ParseFixOwner(raw)
		if err != nil || !o.Factory() {
			continue
		}
		pr, err := st.PRByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("magnum's registry: %w", err)
		}
		repo, ok := repos[pr.RepoID]
		if !ok {
			if repo, err = st.RepoByID(ctx, pr.RepoID); err != nil {
				return nil, fmt.Errorf("magnum's registry: %w", err)
			}
			repos[pr.RepoID] = repo
		}
		out = append(out, FixOwned{Ref: PRRef{Repo: repo.FullName(), Number: pr.Number}, Owner: o})
	}
	slices.SortFunc(out, func(a, b FixOwned) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Ref.Repo), strings.ToLower(b.Ref.Repo)), cmp.Compare(a.Ref.Number, b.Ref.Number))
	})
	return out, nil
}

// FixImport reads the records of magnum's fix loop on PR ref that the
// import takes, each with fixwork's type. A record that does not decode is
// an error naming it, never a record left out: an import that took some
// would answer your items twice or forget your opt-out. No PR and no
// registry have none.
func (m *magnumRegistry) FixImport(ctx context.Context, ref PRRef) (FixImport, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return FixImport{}, err
	}
	defer st.Close()
	_, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return FixImport{}, err
	}
	var out FixImport
	for _, r := range []struct {
		record string
		into   func(raw string) error
	}{
		{"fix_off", func(raw string) error {
			o, ok := fixwork.ParseFixOff(raw)
			if !ok {
				return errors.New("no opt-out")
			}
			out.Off = &o
			return nil
		}},
		{"fix_seen", func(raw string) error { out.Ledger = &fixwork.Ledger{}; return json.Unmarshal([]byte(raw), out.Ledger) }},
		{"ci_fix", func(raw string) error {
			out.CIFix = &fixwork.CIFixRecord{}
			return json.Unmarshal([]byte(raw), out.CIFix)
		}},
		{"ci_dispatch", func(raw string) error {
			out.CIDispatch = &fixwork.CIStart{}
			return json.Unmarshal([]byte(raw), out.CIDispatch)
		}},
		{"ci_rerun", func(raw string) error {
			out.CIRerun = &fixwork.CIRerun{}
			return json.Unmarshal([]byte(raw), out.CIRerun)
		}},
		{"fix_calls", func(raw string) error { return json.Unmarshal([]byte(raw), &out.Calls) }},
		{"optional_calls", func(raw string) error { return json.Unmarshal([]byte(raw), &out.Optional) }},
		{"fix_held", func(raw string) error {
			out.Held = &fixwork.HeldFix{}
			if err := json.Unmarshal([]byte(raw), out.Held); err != nil {
				return err
			}
			if out.Held.At.IsZero() {
				return errors.New("no time")
			}
			return nil
		}},
	} {
		raw, ok, err := st.GetKV(ctx, fixRecordKey(pr.ID, r.record))
		if err != nil {
			return FixImport{}, fmt.Errorf("magnum's registry: %w", err)
		}
		if !ok {
			continue
		}
		if err := r.into(raw); err != nil {
			return FixImport{}, fmt.Errorf("magnum's %s record of %s#%d does not read: %w", r.record, ref.Repo, ref.Number, err)
		}
	}
	return out, nil
}

// FixPR reads PR ref as the fixer's start needs it (FixPR); no PR and no
// registry are a PR not found.
func (m *magnumRegistry) FixPR(ctx context.Context, ref PRRef) (FixPR, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return FixPR{}, err
	}
	defer st.Close()
	repo, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return FixPR{}, err
	}
	out := FixPR{Found: true, Open: pr.GHState == store.GHOpen, URL: pr.URL, Head: pr.HeadSHA, HeadRef: store.Deref(pr.HeadRef),
		BaseRef: store.Deref(pr.BaseRef), DefaultBranch: repo.DefaultBranch, Author: store.Deref(pr.AuthorLogin), Identity: pr.Identity}
	sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
	if err != nil {
		return FixPR{}, fmt.Errorf("magnum's registry: %w", err)
	}
	out.Review, out.HasReview = sums[pr.ID]
	return out, nil
}

package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// trialRepo is the repository of the factory-owned PRs in the readers'
// tests: the fixture's [[watch]] of zhuravel covers it.
const trialRepo = "zhuravel/trial"

// fixFactory is a factory's registry in layout l with its fix work rows and
// the PR work's files, and magnum's owner rows in st, for the readers of a
// PR the factory fixes.
type fixFactory struct {
	t   *testing.T
	st  *store.Store
	l   paths.Layout
	reg *registry.Registry
}

// newFixFactory opens a factory registry at l's path beside magnum's st.
func newFixFactory(t *testing.T, st *store.Store, l paths.Layout) *fixFactory {
	t.Helper()
	return &fixFactory{t: t, st: st, l: l, reg: registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})}
}

// own writes PR pr's owner row: the factory fixes it, since an hour ago.
func (f *fixFactory) own(pr store.PR) {
	f.t.Helper()
	f.ownRow(pr, fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour), By: "magnum fix --handover"})
}

// ownRow writes o as PR pr's owner row.
func (f *fixFactory) ownRow(pr store.PR, o fixwork.FixOwner) {
	f.t.Helper()
	v, err := o.Value()
	if err != nil {
		f.t.Fatal(err)
	}
	f.kv(fixwork.KVPRFixOwner(pr.ID), v)
}

// kv writes the raw row key of magnum's registry.
func (f *fixFactory) kv(key string, v any) {
	f.t.Helper()
	s, ok := v.(string)
	if !ok {
		b, err := json.Marshal(v)
		if err != nil {
			f.t.Fatal(err)
		}
		s = string(b)
	}
	if err := f.st.SetKV(context.Background(), key, s); err != nil {
		f.t.Fatal(err)
	}
}

// work puts the factory's fix work of PR n of repo in phase, at cycle of
// cap 3, with the edits of set.
func (f *fixFactory) work(repo string, n int, phase string, cycle int, set func(*registry.PRWorkUpdate)) registry.PRWork {
	f.t.Helper()
	ctx := context.Background()
	w, err := f.reg.EnsurePRWork(ctx, repo, n)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.reg.UpdatePRWork(ctx, w.ID, nil, phase, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", cycle)
		u.Set("cap", 3)
		u.Set("head", "c3c3c3c3c3c3")
		if set != nil {
			set(u)
		}
	}); err != nil {
		f.t.Fatal(err)
	}
	if w, err = f.reg.PRWorkByID(ctx, w.ID); err != nil {
		f.t.Fatal(err)
	}
	return w
}

// file writes name in the PR work's folder of PR n of repo: v as JSON, or v
// itself when it is a string; its path.
func (f *fixFactory) file(repo string, n int, name string, v any) string {
	f.t.Helper()
	dir := f.l.FactoryPRWork(repo, n)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	b, ok := v.(string)
	if !ok {
		raw, err := json.Marshal(v)
		if err != nil {
			f.t.Fatal(err)
		}
		b = string(raw)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(b), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return path
}

// held writes the merge of the parent the factory holds for your y on PR n
// of repo: its record and its held-merge.diff, whose path it returns.
func (f *fixFactory) held(repo string, n int) string {
	f.t.Helper()
	f.file(repo, n, "held-merge.json", fixwork.HeldMerge{Repo: repo, Number: n, Merge: heldMergeSHA, Head: heldAsked.Head, Base: "master",
		Tip: heldAsked.Tip, Workflows: []string{".github/workflows/ci.yml"}, Role: "fx-fixer", Diff: "/elsewhere/held-merge.diff"})
	return f.file(repo, n, fixwork.HeldMergeFile, "Held merge d3d3d3d…\n")
}

// withFactoryFixer has cfg's factory fixer act as an App of its own
// (fixer-app[bot]), apart from magnum's fixer of the watch (zhuravel), so
// a row names whose fixer it is.
func withFactoryFixer(t *testing.T, cfg *config.Config) {
	t.Helper()
	cfg.Identities = append(cfg.Identities, config.Identity{Name: "fixer-app", Kind: "app", Login: "fixer-app[bot]"})
	i := slices.IndexFunc(cfg.Factory.Roles, func(r config.Role) bool { return r.Name == config.FactoryFixerRole })
	if i < 0 {
		t.Fatalf("no factory role %s", config.FactoryFixerRole)
	}
	cfg.Factory.Roles[i].Identity = "fixer-app"
}

// countLoopReads counts the reads of the factory's fix loops (readFactoryLoops)
// and the PRs each asked for.
func countLoopReads(t *testing.T) *[][]factoryread.PR {
	t.Helper()
	var calls [][]factoryread.PR
	prev := readFactoryLoops
	readFactoryLoops = func(ctx context.Context, l paths.Layout, prs []factoryread.PR) (*factoryread.FixLoops, error) {
		calls = append(calls, slices.Clone(prs))
		return prev(ctx, l, prs)
	}
	t.Cleanup(func() { readFactoryLoops = prev })
	return &calls
}

// fixRow writes magnum's fix loop row of PR pr in phase at cycle, as its
// daemon does.
func (f *fixFactory) fixRow(pr store.PR, phase string, cycle int) {
	f.t.Helper()
	f.kv(engine.KVPRFix(pr.ID), engine.FixState{Cycle: cycle, Cap: 3, Phase: phase, Since: pr.HeadSHA, Head: pr.HeadSHA, By: "magnum fix",
		Report: "/state/reviews/zhuravel/trial/claude-fix.md", StartedAt: time.Now().Add(-time.Hour), Role: "claude-fix"})
}

// writeDiffAt writes a held-merge.diff at path, its folder made.
func writeDiffAt(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("Held merge d3d3d3d…\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

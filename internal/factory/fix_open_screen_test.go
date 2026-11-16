package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// writeFactoryVerdict writes v as the factory's verdict of ref (open.json in
// the PR work's folder of layout l) and its look's pass at lookAt
// (look.json).
func writeFactoryVerdict(t *testing.T, l paths.Layout, ref PRRef, v fixwork.OpenVerdict, lookAt time.Time) {
	t.Helper()
	dir := l.FactoryPRWork(ref.Repo, ref.Number)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := fsx.WriteFileAtomic(filepath.Join(dir, fixOpenFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(lookRecord{At: lookAt}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(l.FactoryLook()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fsx.WriteFileAtomic(l.FactoryLook(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The factory's screens read the factory's verdict of a PR the factory
// fixes (its owner row in magnum's registry names the factory): open.json
// in the PR work's folder, never magnum's row of it, stale by the factory's
// own last look (look.json) as magnum's verdict is by magnum's last tick;
// a PR it fixes with no verdict of the factory's yet has none. Every other
// PR keeps magnum's verdict.
func TestTheFactoryScreenShowsTheFactorysVerdictOfAPRItFixes(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	now := time.Now()
	head := strings.Repeat("ab", 20)
	fixed, kept, fresh := magnumPR(t, st, 7, head, nil), magnumPR(t, st, 8, head, nil), magnumPR(t, st, 9, head, nil)
	setKV(t, st, store.KVDaemonLastTick, store.FormatTime(now))
	for _, pr := range []store.PR{fixed, kept, fresh} {
		setKV(t, st, engine.KVPROpen(pr.ID), engine.OpenVerdict{Verdict: engine.OpenIdle, Why: "magnum's verdict", Head: head, At: now.Add(time.Minute)})
	}
	for _, pr := range []store.PR{fixed, fresh} {
		setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: now.Add(-time.Hour), By: "magnum fix --handover"})
	}
	seven, eight, nine := PRRef{"example/shop", 7}, PRRef{"example/shop", 8}, PRRef{"example/shop", 9}
	writeFactoryVerdict(t, l, seven, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "the factory's verdict", Head: head, At: now.Add(time.Minute)}, now)
	m := NewMagnum(l, openWatchConfig())
	read := func() map[PRRef]PRState {
		t.Helper()
		views, err := m.PRStates(ctx, []PRRef{seven, eight, nine})
		if err != nil {
			t.Fatal(err)
		}
		return views
	}
	views := read()
	if v := views[seven]; !v.HasOpen || v.Open.Why != "the factory's verdict" || v.Stale {
		t.Errorf("the PR the factory fixes: verdict %+v (has %v, stale %v), want the factory's, fresh", v.Open, v.HasOpen, v.Stale)
	}
	if v := views[eight]; !v.HasOpen || v.Open.Why != "magnum's verdict" || v.Stale {
		t.Errorf("a PR magnum fixes: verdict %+v (has %v, stale %v), want magnum's, fresh", v.Open, v.HasOpen, v.Stale)
	}
	if v := views[nine]; v.HasOpen {
		t.Errorf("a PR the factory fixes with no verdict of its own yet: %+v, want none (never magnum's)", v.Open)
	}
	writeFactoryVerdict(t, l, seven, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "the factory's verdict", Head: head, At: now.Add(time.Minute)},
		now.Add(-time.Hour))
	if v := read()[seven]; !v.Stale {
		t.Errorf("the factory's verdict with its last look an hour ago: %+v, want stale", v)
	}
	if v := read()[eight]; v.Stale {
		t.Errorf("magnum's verdict went stale by the factory's look: %+v", v)
	}
}

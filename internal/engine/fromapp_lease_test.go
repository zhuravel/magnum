package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The daemon's wiring reads the factory's lease (FromApp sets
// Deps.FixLeaseOf: factoryread.LeaseOf over the factory's registry), and
// it reads it only for a PR whose owner row names the factory or returning:
// with no PR handed over, which is the live configuration while [factory]
// fix stays off, the review daemon reads no factory registry at all. The
// factory's registry here cannot be read, so a read would show: a PR with
// no owner row reads nothing and fails nothing, and the same PR once it
// has an owner row reads the registry and gets its error.
func TestAWiredLeaseReaderReadsNoFactoryRegistryForAnUnownedPR(t *testing.T) {
	home := t.TempDir()
	cfgText := strings.ReplaceAll(testConfigTOML, "HOME", home)
	cfgText = strings.Replace(cfgText, "[herdr]\n", "[herdr]\nsocket = \""+filepath.Join(home, "no.sock")+"\"\n", 1)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	layout := paths.Layout{Home: home}
	cfg, err := config.Load(layout, filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	storetest.OpenFile(t, layout.DB()).Close()
	if err := os.MkdirAll(filepath.Dir(layout.FactoryDB()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.FactoryDB(), []byte("not a database, and no factory registry either\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := app.New(cfg, layout, app.Options{DryRun: true, Runner: &execx.Fake{}, Stderr: &bytes.Buffer{},
		MySQLDSN: "root:@tcp(127.0.0.1:1)/?timeout=1s"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	e := FromApp(a)
	if e.d.FixLeaseOf == nil {
		t.Fatal("FromApp wires no lease reader")
	}
	ctx := context.Background()
	if _, err := e.d.FixLeaseOf(ctx, "talkable/talkable", 7); err == nil {
		t.Fatal("the wired reader reads a registry that is no database: the test's registry must fail a read")
	}
	repo, err := a.Store.UpsertRepo(ctx, store.Repo{NodeID: "R_1", Owner: "talkable", Name: "talkable", WatchOwner: "talkable", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := a.Store.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_7", Number: 7,
		URL: "https://github.com/talkable/talkable/pull/7", HeadSHA: strings.Repeat("b", 40), GHState: store.GHOpen,
		InitialState: store.PRQueued, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	pr := up.PR
	if v, ok := e.leaseOf(ctx, pr); !ok || v.owned || v.err != nil {
		t.Fatalf("the lease of a PR with no owner row = %+v (wired %v): it read the factory's registry", v, ok)
	}
	if _, ok := e.leaseUnreadOf(ctx, pr.ID); ok {
		t.Fatal("a failed read was recorded for a PR the factory does not fix")
	}
	owner, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now(), By: "magnum fix --handover"}.Value()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.SetKV(ctx, fixwork.KVPRFixOwner(pr.ID), owner); err != nil {
		t.Fatal(err)
	}
	if v, ok := e.leaseOf(ctx, pr); !ok || !v.owned || v.err == nil {
		t.Fatalf("the lease of the PR once the factory owns it = %+v: the wired reader was not asked", v)
	}
	// The poll's read of the factory's CI records is wired the same way
	// (factoryread.CIOf, P3-7 of T4b's review).
	if e.d.FactoryCIOf == nil {
		t.Fatal("FromApp wires no reader of the factory's CI records")
	}
	if _, err := e.d.FactoryCIOf(ctx, "talkable/talkable", 7); err == nil {
		t.Fatal("the wired reader of the factory's CI records reads a registry that is no database")
	}
}

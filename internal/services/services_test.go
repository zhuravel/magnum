package services

import (
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
)

// The MySQL of the DSN both daemons open is its network and address, never
// its user or password; a DSN on a network the check cannot dial checks no
// MySQL.
func TestMySQLAtIsTheDSNsServerAlone(t *testing.T) {
	s, err := MySQLAt("root:hunter2secret@tcp(127.0.0.1:3306)/?timeout=5s")
	if err != nil || s != (Service{Kind: KindMySQL, Network: "tcp", Addr: "127.0.0.1:3306"}) || s.String() != "MySQL on 127.0.0.1:3306" {
		t.Fatalf("MySQLAt = %+v (%s), %v", s, s, err)
	}
	if s, err := MySQLAt(""); err != nil || s.Addr != "127.0.0.1:3306" {
		t.Fatalf("the default DSN's MySQL = %+v, %v", s, err)
	}
	for _, dsn := range []string{"root:hunter2secret@bogus", "root:hunter2secret@pipe(x)/"} {
		if s, err := MySQLAt(dsn); err == nil || s.Valid() || strings.Contains(err.Error(), "hunter2secret") {
			t.Errorf("MySQLAt(%q) = %+v, %v, want a refusal that names no password", dsn, s, err)
		}
	}
}

var (
	mysql     = Service{Kind: KindMySQL, Network: "tcp", Addr: "127.0.0.1:3306"}
	shopRedis = Service{Kind: KindRedis, Network: "tcp", Addr: "127.0.0.1:6379"}
)

// needsConfig watches example; example/shop has a pool with databases and a
// factory repository whose copies use the Redis its env names, example/web a
// pool with neither databases nor a factory repository, example/docs a
// factory repository that uses Redis but names none, and other/api a pool
// with databases nobody watches.
func needsConfig() *config.Config {
	cfg := config.Defaults()
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}}}
	cfg.Pools = []config.Pool{
		{Repo: "example/shop", Databases: []string{"shop_{env}"}},
		{Repo: "example/web"},
		{Repo: "other/api", Databases: []string{"api_{env}"}},
	}
	cfg.Factory.Repos = []config.FactoryRepo{
		{Repo: "example/shop", CopyName: "factory{n}", MaxCopies: 2, Databases: []string{"shop_{env}"},
			Env: map[string]string{"REDIS_URL": "redis://127.0.0.1:6379/{n*16}", "REDIS_DB_OFFSET": "{n*16}"}},
		{Repo: "example/docs", CopyName: "docs{n}", MaxCopies: 1, Env: map[string]string{"REDIS_DB_OFFSET": "{n*16}"}},
	}
	return cfg
}

// A pool needs the MySQL when it names databases, and the Redis its
// repository's [[factory.repo]] names, whose copies share it with the
// slots; a pool with no databases and no factory repository needs nothing,
// and a repository that uses Redis but names none checks none. Only watched
// pools count on the review side.
func TestWhatARepositoryNeeds(t *testing.T) {
	cfg := needsConfig()
	if got := ForPool(cfg, cfg.Pools[0], mysql); !slices.Equal(got, []Service{mysql, shopRedis}) {
		t.Fatalf("example/shop's pool needs %v, want its MySQL and its factory repository's Redis", got)
	}
	if got := ForPool(cfg, cfg.Pools[1], mysql); len(got) != 0 {
		t.Fatalf("example/web's pool needs %v, want nothing: no databases, no factory repository", got)
	}
	if got := ForPool(cfg, cfg.Pools[0], Service{}); !slices.Equal(got, []Service{shopRedis}) {
		t.Fatalf("with no MySQL to dial example/shop's pool needs %v, want its Redis alone", got)
	}
	if got := ForFactoryRepo(cfg, cfg.Factory.Repos[0], mysql); !slices.Equal(got, []Service{mysql, shopRedis}) {
		t.Fatalf("example/shop's copies need %v", got)
	}
	if got := ForFactoryRepo(cfg, cfg.Factory.Repos[1], mysql); len(got) != 0 {
		t.Fatalf("example/docs's copies need %v, want nothing: they name no Redis and no databases", got)
	}
	want := []Need{{Service: mysql, Repos: []string{"example/shop"}}, {Service: shopRedis, Repos: []string{"example/shop"}}}
	if got := PoolNeeds(cfg, mysql); !equalNeeds(got, want) {
		t.Fatalf("the review side needs %+v, want example/shop's alone (other/api is not watched)", got)
	}
	if got := FactoryNeeds(cfg, mysql); !equalNeeds(got, want) {
		t.Fatalf("the factory needs %+v", got)
	}
}

func equalNeeds(a, b []Need) bool {
	return slices.EqualFunc(a, b, func(x, y Need) bool { return x.Service == y.Service && slices.Equal(x.Repos, y.Repos) })
}

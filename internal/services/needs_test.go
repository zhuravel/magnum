package services

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
)

var (
	postgres     = Service{Kind: KindPostgres, Network: "tcp", Addr: "127.0.0.1:5432"}
	pgListed     = []string{config.ServicePostgres}
	noneListed   = []string{}
	shopDatabase = []string{"shop_{env}"}
)

// shopConfig watches example and has example/shop's [[pool]] (its edit
// given) and, when repo is set, example/shop's [[factory.repo]] (repo's edit).
func shopConfig(pool func(*config.Pool), repo func(*config.FactoryRepo)) *config.Config {
	cfg := config.Defaults()
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}}}
	p := config.Pool{Repo: "example/shop", SlotName: "review{n}", Max: 2}
	pool(&p)
	cfg.Pools = []config.Pool{p}
	if repo != nil {
		r := config.FactoryRepo{Repo: "example/shop", CopyName: "factory{n}", MaxCopies: 2}
		repo(&r)
		cfg.Factory.Repos = []config.FactoryRepo{r}
	}
	return cfg
}

// A section's services key replaces its own inference: unset, a pool with
// databases needs the MySQL (dbdown's inference); [] needs nothing, though
// it names databases; a list needs what it lists.
func TestASectionsServicesReplaceItsInference(t *testing.T) {
	for _, c := range []struct {
		name string
		pool func(*config.Pool)
		want []Service
	}{
		{"unset", func(p *config.Pool) { p.Databases = shopDatabase }, []Service{mysql}},
		{"none", func(p *config.Pool) { p.Databases, p.Services = shopDatabase, noneListed }, nil},
		{"postgres", func(p *config.Pool) { p.Databases, p.Services = shopDatabase, pgListed }, []Service{postgres}},
		{"all", func(p *config.Pool) { p.Services = []string{"postgres", "redis", "mysql"} }, []Service{postgres, shopRedis, mysql}},
	} {
		cfg := shopConfig(c.pool, nil)
		if got := ForPool(cfg, cfg.Pools[0], mysql); !slices.Equal(got, c.want) {
			t.Errorf("%s: the pool needs %v, want %v", c.name, got, c.want)
		}
	}
	cfg := shopConfig(func(p *config.Pool) { p.Databases, p.Services = shopDatabase, noneListed }, nil)
	if got := PoolNeeds(cfg, mysql); len(got) != 0 {
		t.Fatalf("services = [] on a pool with databases: the review side needs %+v, want nothing", got)
	}
}

// A repository needs the union of what its two sections need: a
// [[factory.repo]]'s list reaches its repository's pool, and a pool's list
// reaches the factory's work of the repository. Each section's list
// replaces its own inference alone.
func TestARepositoryNeedsTheUnionOfItsSections(t *testing.T) {
	cfg := shopConfig(func(*config.Pool) {}, func(r *config.FactoryRepo) { r.Services = pgListed })
	if got := ForPool(cfg, cfg.Pools[0], mysql); !slices.Equal(got, []Service{postgres}) {
		t.Fatalf("the pool needs %v, want the Postgres its factory repository lists", got)
	}
	if got := PoolNeeds(cfg, mysql); !equalNeeds(got, []Need{{Service: postgres, Repos: []string{"example/shop"}}}) {
		t.Fatalf("the review side needs %+v", got)
	}
	cfg = shopConfig(func(p *config.Pool) { p.Services = pgListed }, func(r *config.FactoryRepo) { r.Databases = shopDatabase })
	if got := ForFactoryRepo(cfg, cfg.Factory.Repos[0], mysql); !slices.Equal(got, []Service{mysql, postgres}) {
		t.Fatalf("the copies need %v, want their MySQL (inferred) and the Postgres the pool lists", got)
	}
	if got := FactoryNeeds(cfg, mysql); !equalNeeds(got, []Need{{Service: mysql, Repos: []string{"example/shop"}},
		{Service: postgres, Repos: []string{"example/shop"}}}) {
		t.Fatalf("the factory needs %+v", got)
	}
	cfg = shopConfig(func(p *config.Pool) { p.Databases, p.Services = shopDatabase, noneListed },
		func(r *config.FactoryRepo) { r.Databases = shopDatabase })
	if got := ForPool(cfg, cfg.Pools[0], mysql); !slices.Equal(got, []Service{mysql}) {
		t.Fatalf("services = [] on the pool alone: it needs %v, want the MySQL its factory repository infers", got)
	}
}

// A listed service always gets an address: a Redis no env of its repository
// names is the one on 127.0.0.1:6379, and the check dials it. The factory's
// flush still refuses to guess (config.RedisOf).
func TestAListedRedisNoEnvNamesIsCheckedOn6379(t *testing.T) {
	cfg := shopConfig(func(p *config.Pool) { p.Services = []string{config.ServiceRedis} },
		func(r *config.FactoryRepo) { r.Env = map[string]string{"REDIS_DB_OFFSET": "{n*16}"} })
	got := ForPool(cfg, cfg.Pools[0], mysql)
	if !slices.Equal(got, []Service{shopRedis}) {
		t.Fatalf("the pool needs %v, want the Redis on 127.0.0.1:6379", got)
	}
	d, clk := newFakeDialer(t), &clock{now: t0}
	check(New(d.dial, "", clk.Now), got...)
	if d.count(shopRedis.Addr) != 1 {
		t.Fatalf("dials %v, want one of 127.0.0.1:6379", d.dials)
	}
}

// A listed Redis that its own section's env does not name is the one its
// repository's other section's env names, before the default: a pool that
// lists redis, with no Redis in [pool.env], checks the Redis on
// 127.0.0.1:6390 its [[factory.repo]]'s env names, though that repository
// uses no Redis offsets (so nothing infers its Redis); and a
// [[factory.repo]] that lists redis checks the one its pool's env names.
// Mutant: a listed Redis reads its own section's env alone (127.0.0.1:6379).
func TestAListedRedisTakesTheAddressItsRepositorysOtherSectionNames(t *testing.T) {
	other := []Service{{Kind: KindRedis, Network: "tcp", Addr: "127.0.0.1:6390"}}
	env := map[string]string{"REDIS_HOST": "127.0.0.1", "REDIS_PORT": "6390"}
	cfg := shopConfig(func(p *config.Pool) { p.Services = []string{config.ServiceRedis} },
		func(r *config.FactoryRepo) { r.Env = env })
	if got := ForPool(cfg, cfg.Pools[0], mysql); !slices.Equal(got, other) {
		t.Fatalf("the pool needs %v, want the Redis its factory repository's env names", got)
	}
	cfg = shopConfig(func(p *config.Pool) { p.Env = env },
		func(r *config.FactoryRepo) { r.Services = []string{config.ServiceRedis} })
	if got := ForFactoryRepo(cfg, cfg.Factory.Repos[0], mysql); !slices.Equal(got, other) {
		t.Fatalf("the copies need %v, want the Redis their pool's env names", got)
	}
}

// PGHOST and PGPORT of the section's env set a listed Postgres's address,
// else those of its repository's other section's env, else 127.0.0.1:5432.
func TestPGHOSTAndPGPORTSetAListedPostgressAddress(t *testing.T) {
	pg := func(addr string) []Service { return []Service{{Kind: KindPostgres, Network: "tcp", Addr: addr}} }
	for _, c := range []struct {
		name       string
		pool, repo map[string]string
		want       []Service
	}{
		{"the pool's", map[string]string{"PGHOST": "db.local", "PGPORT": "5433"}, map[string]string{"PGPORT": "5434"}, pg("db.local:5433")},
		{"the factory repository's", nil, map[string]string{"PGPORT": "5434"}, pg("127.0.0.1:5434")},
		{"none", nil, nil, pg("127.0.0.1:5432")},
	} {
		cfg := shopConfig(func(p *config.Pool) { p.Services, p.Env = pgListed, c.pool }, func(r *config.FactoryRepo) { r.Env = c.repo })
		if got := ForPool(cfg, cfg.Pools[0], mysql); !slices.Equal(got, c.want) {
			t.Errorf("%s: the pool needs %v, want %v", c.name, got, c.want)
		}
	}
}

// netDialer records each dial's network and address, and answers with a
// connection that may only be closed.
type netDialer struct {
	t     *testing.T
	mu    sync.Mutex
	dials []string
}

func (d *netDialer) dial(_ context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dials = append(d.dials, network+" "+addr)
	return fakeConn{t: d.t, d: newFakeDialer(d.t)}, nil
}

// A PGHOST that is a path is the directory of the server's socket: the
// check dials its socket file over unix, as libpq connects.
func TestAPGHOSTPathDialsTheSocketFile(t *testing.T) {
	cfg := shopConfig(func(p *config.Pool) { p.Services, p.Env = pgListed, map[string]string{"PGHOST": "/tmp/pg"} }, nil)
	d, clk := &netDialer{t: t}, &clock{now: t0}
	check(New(d.dial, "", clk.Now), ForPool(cfg, cfg.Pools[0], mysql)...)
	if !slices.Equal(d.dials, []string{"unix /tmp/pg/.s.PGSQL.5432"}) {
		t.Fatalf("dials %q, want the socket file over unix", d.dials)
	}
}

// The check never reads DATABASE_URL: a stray one may name a production
// copy (and carry its password), and the daemons would dial it once a
// minute. A listed Postgres with no PGHOST is the local one.
func TestDatabaseURLIsNeverRead(t *testing.T) {
	url := map[string]string{"DATABASE_URL": "postgres://alice:s3cret@db.example:6543/app"}
	cfg := shopConfig(func(p *config.Pool) { p.Services, p.Env = pgListed, url }, func(r *config.FactoryRepo) { r.Env = url })
	if got := ForPool(cfg, cfg.Pools[0], mysql); !slices.Equal(got, []Service{postgres}) {
		t.Fatalf("the pool needs %v, want the Postgres on 127.0.0.1:5432", got)
	}
}

// The Postgres probe is the check's: a connect and a close, no byte sent
// (the fake connection fails the test on a read or a write), so Postgres
// logs nothing and needs no password.
func TestThePostgresProbeSendsNoByte(t *testing.T) {
	d, clk := newFakeDialer(t), &clock{now: t0}
	c := New(d.dial, "", clk.Now)
	check(c, postgres)
	if d.count(postgres.Addr) != 1 || d.closes != 1 {
		t.Fatalf("dials %v, closes %d: want one connect and one close", d.dials, d.closes)
	}
	if st := c.State(postgres); !st.Known || st.Down || postgres.String() != "Postgres on 127.0.0.1:5432" {
		t.Fatalf("an answering %s is %+v", postgres, st)
	}
	d.set(postgres.Addr, refused)
	clk.add(FreshAfter)
	if got := c.PoolDown(context.Background(), shopConfig(func(p *config.Pool) { p.Services = pgListed }, nil), config.Pool{
		Repo: "example/shop", Services: pgListed}); got != "Postgres on 127.0.0.1:5432 refuses" {
		t.Fatalf("a refusing Postgres: %q", got)
	}
}

// A MySQL over tcp off this Mac's loopback is never connect-probed: there a
// connect closed before the handshake counts toward max_connect_errors in
// the server's host cache, and two daemons once a minute would get this Mac
// blocked. The check then needs no MySQL (a pool with databases waits for
// none), and MySQLAt says why, naming the address and never the password. A
// loopback address or a Unix socket keeps the probe.
func TestAMySQLOffLoopbackIsNeverConnectProbed(t *testing.T) {
	const remote = "root:hunter2secret@tcp(192.0.2.10:3306)/"
	d, clk := newFakeDialer(t), &clock{now: t0}
	c := New(d.dial, remote, clk.Now)
	cfg := shopConfig(func(p *config.Pool) { p.Databases = shopDatabase }, nil)
	check(c, ForPool(cfg, cfg.Pools[0], c.MySQL())...)
	if n := d.count("192.0.2.10:3306"); n != 0 || c.MySQL().Valid() {
		t.Fatalf("%d dials of a MySQL off loopback (the check's MySQL %+v), want none", n, c.MySQL())
	}
	_, err := MySQLAt(remote)
	if err == nil || !strings.Contains(err.Error(), "MySQL on 192.0.2.10:3306 is off this Mac's loopback") ||
		strings.Contains(err.Error(), "hunter2secret") {
		t.Fatalf("MySQLAt(a remote DSN) = %v, want why, with no password", err)
	}
	for _, dsn := range []string{"root:pw@tcp(127.0.0.1:3306)/", "root:pw@tcp(127.0.0.2:3307)/", "root:pw@tcp(localhost:3306)/",
		"root:pw@tcp([::1]:3306)/", "root:pw@unix(/tmp/mysql.sock)/"} {
		if s, err := MySQLAt(dsn); err != nil || !s.Valid() {
			t.Errorf("MySQLAt(%q) = %+v, %v; want the MySQL probed", dsn, s, err)
		}
	}
}

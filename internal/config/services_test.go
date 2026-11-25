package config

import (
	"strings"
	"testing"
)

// The Redis a copy's env names: REDIS_URL (its host, port, user and
// password), else REDIS_HOST and REDIS_PORT; an env that names none, or a
// value that does not parse, is refused (the factory's flush, the load and
// the check all read it).
func TestRedisOfReadsTheRedisTheEnvNames(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want RedisEndpoint
	}{
		{map[string]string{"REDIS_URL": "redis://redis.local:6390/3"}, RedisEndpoint{Host: "redis.local", Port: "6390"}},
		{map[string]string{"REDIS_URL": "rediss://alice:s3cret@redis.local"}, RedisEndpoint{Host: "redis.local", Port: "6379", User: "alice",
			Pass: "s3cret", TLS: true}},
		{map[string]string{"REDIS_URL": "redis://:s3cret@127.0.0.1:6381"}, RedisEndpoint{Host: "127.0.0.1", Port: "6381", Pass: "s3cret"}},
		{map[string]string{"REDIS_HOST": "redis.local"}, RedisEndpoint{Host: "redis.local", Port: "6379"}},
		{map[string]string{"REDIS_PORT": "6382"}, RedisEndpoint{Host: "127.0.0.1", Port: "6382"}},
	} {
		if got, err := RedisOf(c.env); err != nil || got != c.want {
			t.Errorf("RedisOf(%v) = %+v, %v; want %+v", c.env, got, err, c.want)
		}
	}
	for _, env := range []map[string]string{{}, {"REDIS_URL": "http://redis.local"}, {"REDIS_URL": "redis://"}, {"REDIS_PORT": "six"},
		{"REDIS_URL": "redis://redis.local:65536"}, {"REDIS_URL": "redis://:s3cret@redis.local:0"}} {
		got, err := RedisOf(env)
		if err == nil {
			t.Errorf("RedisOf(%v) = %+v, want it refused", env, got)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("RedisOf(%v): %v names the password", env, err)
		}
	}
}

// The Postgres an env names is libpq's PGHOST and PGPORT: the first host and
// the first port of a list, 127.0.0.1 and 5432 for the one unset, and a
// host that is a path dials the server's socket file in that directory.
// DATABASE_URL is never read: an env with it alone names no Postgres.
func TestPostgresOfReadsPGHOSTAndPGPORT(t *testing.T) {
	for _, c := range []struct {
		env           map[string]string
		network, addr string
	}{
		{map[string]string{"PGHOST": "db.local"}, "tcp", "db.local:5432"},
		{map[string]string{"PGPORT": "5433"}, "tcp", "127.0.0.1:5433"},
		{map[string]string{"PGHOST": "db.local, db2.local", "PGPORT": "5434,5435"}, "tcp", "db.local:5434"},
		{map[string]string{"PGHOST": "::1"}, "tcp", "[::1]:5432"},
		{map[string]string{"PGHOST": "/tmp/pg", "PGPORT": "5433"}, "unix", "/tmp/pg/.s.PGSQL.5433"},
		{map[string]string{"PGHOST": "/tmp/pg/", "DATABASE_URL": "postgres://alice:s3cret@db.example:6543/app"}, "unix", "/tmp/pg/.s.PGSQL.5432"},
	} {
		if network, addr, err := PostgresOf(c.env); err != nil || network != c.network || addr != c.addr {
			t.Errorf("PostgresOf(%v) = %s %s, %v; want %s %s", c.env, network, addr, err, c.network, c.addr)
		}
	}
	for _, env := range []map[string]string{{}, {"DATABASE_URL": "postgres://alice:s3cret@db.example:6543/app"}, {"PGHOST": " "}} {
		if network, addr, err := PostgresOf(env); err == nil {
			t.Errorf("PostgresOf(%v) = %s %s, want no Postgres named", env, network, addr)
		}
	}
	for _, port := range []string{"five", "0", "5432,x"} {
		if _, _, err := PostgresOf(map[string]string{"PGPORT": port}); err == nil || !strings.Contains(err.Error(), "PGPORT") {
			t.Errorf("PostgresOf(PGPORT=%q) = %v, want it refused, naming PGPORT", port, err)
		}
	}
}

// servicesConfig is a config that watches example, with the blocks given
// after it.
func servicesConfig(blocks string) map[string]string {
	return map[string]string{"config.toml": `
[[identity]]
name = "z"
kind = "gh"
login = "z"
[[watch]]
owner = "example"
include = ["*"]
identity = "z"
` + blocks}
}

const (
	shopPool = `
[[pool]]
repo = "example/shop"
main_clone = "/p/shop"
slot_name = "review{n}"
slot_path = "/p/shop.review{n}"
max = 2
`
	shopFactory = `
[[factory.repo]]
repo = "example/shop"
main_clone = "/p/shop"
copies = "/p/shop.factory{n}"
max_copies = 2
`
)

// services unset is nil, the inference; services = [] is an empty list, no
// service: the load keeps the two apart.
func TestTheServicesKeyKeepsUnsetApartFromEmpty(t *testing.T) {
	cfg := mustLoad(t, servicesConfig(shopPool+`services = []
`+shopFactory))
	if p := cfg.Pools[0]; p.Services == nil || len(p.Services) != 0 {
		t.Fatalf("the pool's services = %#v, want an empty list", p.Services)
	}
	if r := cfg.Factory.Repos[0]; r.Services != nil {
		t.Fatalf("the factory repository's services = %#v, want unset", r.Services)
	}
}

// A name the services key does not take, or one named twice, is refused at
// load, naming the section, the name and the names it takes.
func TestAnUnknownOrTwiceNamedServiceIsRefusedAtLoad(t *testing.T) {
	for name, c := range map[string]struct {
		blocks string
		want   []string
	}{
		"unknown on a pool": {shopPool + `services = ["pg"]`, []string{`[[pool]] example/shop: services names "pg", which is no service: ` +
			"use mysql, redis or postgres"}},
		"uppercase": {shopPool + `services = ["Postgres"]`, []string{`[[pool]] example/shop: services names "Postgres", which is no service`}},
		"twice on a factory repository": {shopFactory + `services = ["postgres", "redis", "postgres"]`,
			[]string{`[[factory.repo]] example/shop: services names "postgres" twice`}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadFiles(t, t.TempDir(), servicesConfig(c.blocks))
			wantError(t, err, c.want...)
		})
	}
	for _, list := range []string{`[]`, `["mysql", "redis", "postgres"]`} {
		if _, err := loadFiles(t, t.TempDir(), servicesConfig(shopPool+"services = "+list+"\n"+shopFactory+"services = "+list)); err != nil {
			t.Errorf("services = %s: %v", list, err)
		}
	}
}

// A listed Redis's or Postgres's address that does not parse is refused at
// load, naming the section and the key, whether its own env or its
// repository's other section's names it: the check would otherwise dial
// nothing for a service you listed. Unlisted, the same env loads (the
// inference reads it, and doctor names it).
func TestAListedServiceWhoseAddressDoesNotParseIsRefusedAtLoad(t *testing.T) {
	for name, c := range map[string]struct {
		blocks string
		want   []string
	}{
		"PGPORT in the pool's env": {shopPool + "services = [\"postgres\"]\n[pool.env]\nPGPORT = \"five\"\n",
			[]string{`[[pool]] example/shop: services lists postgres, and in its env PGPORT "five" is no port`}},
		"REDIS_PORT in the factory repository's env, listed on the pool": {shopPool + "services = [\"redis\"]\n" + shopFactory +
			"[factory.repo.env]\nREDIS_PORT = \"six\"\n",
			[]string{`[[pool]] example/shop: services lists redis, and in [[factory.repo]] example/shop's env REDIS_PORT "six" is no port`}},
		// The factory block's check reads its pool's env too (mutant: its own env alone).
		"PGPORT in the pool's env, listed on the factory repository": {shopPool + "[pool.env]\nPGPORT = \"five\"\n" + shopFactory +
			"services = [\"postgres\"]\n",
			[]string{`[[factory.repo]] example/shop: services lists postgres, and in [[pool]] example/shop's env PGPORT "five" is no port`}},
		"REDIS_URL in the factory repository's own env": {shopFactory + "services = [\"redis\"]\n[factory.repo.env]\n" +
			"REDIS_URL = \"http://alice:s3cret@redis.local\"\n",
			[]string{`[[factory.repo]] example/shop: services lists redis, and in its env REDIS_URL is not a redis:// or rediss:// URL`}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadFiles(t, t.TempDir(), servicesConfig(c.blocks))
			wantError(t, err, c.want...)
			if strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("the refusal %v names the password", err)
			}
		})
	}
	if _, err := loadFiles(t, t.TempDir(), servicesConfig(shopPool+"[pool.env]\nPGPORT = \"five\"\nREDIS_PORT = \"six\"\n")); err != nil {
		t.Fatalf("an env no listed service reads: %v", err)
	}
	if _, err := loadFiles(t, t.TempDir(), servicesConfig(shopPool+"services = [\"redis\"]\n[pool.env]\nREDIS_PORT = \"6380\"\n"+
		shopFactory+"[factory.repo.env]\nREDIS_PORT = \"six\"\n")); err != nil {
		t.Fatalf("a listed Redis its own env names: %v, want the other section's env unread", err)
	}
}

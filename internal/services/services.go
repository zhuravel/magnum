// Package services is the check of the machine's services that both daemons'
// work needs: the MySQL the review slots and the factory's copies use, the
// Redis of a repository whose copies use Redis, and any service a [[pool]] or
// a [[factory.repo]] lists (Postgres among them). Only the operator can start
// them (in the database app); the daemons never start, stop or restart one, and
// the check never sends a byte to one: a probe is a connect and a close
// (Checker, a Dialer the daemons' builders wire and every test fakes), at most
// once a minute for each service in each daemon, off the daemon's loop, its
// answer cached. A daemon says a service down once per down period, past a
// short grace (Period), and holds the work that needs it until it answers.
//
// What a repository needs (ForPool and ForFactoryRepo, the one map both
// daemons read): the union of what its [[pool]] and its [[factory.repo]] each
// need by itself. A section that lists services (its services key: mysql,
// redis, postgres) needs those; one that does not needs what it infers:
//   - MySQL: a [[pool]] or a [[factory.repo]] whose databases is not empty (a
//     pool's release reads schema_migrations, its reset_db loads into it).
//   - Redis: a [[factory.repo]] whose copies use Redis offsets (UsesRedis), at
//     the address its env names; a repository that uses Redis and names none
//     checks none. Its [[pool]]'s slots share that Redis, through the union.
//   - Postgres: none (no key of a section names it); only a list does.
//
// Where each listens:
//   - MySQL: the DSN both daemons open ($MAGNUM_MYSQL_DSN, else
//     mysqlx.DefaultDSN: MySQLAt), on loopback or a Unix socket alone: one
//     off loopback is never probed, and each daemon says so at its start.
//   - Redis: config.RedisOf (REDIS_URL, else REDIS_HOST and REDIS_PORT) of the
//     section's env, else, when listed, of the other section's, else
//     127.0.0.1:6379.
//   - Postgres: config.PostgresOf (PGHOST and PGPORT, never DATABASE_URL) of
//     the section's env, else of the other section's, else 127.0.0.1:5432.
//
// It imports neither daemon's engine, nor the slots.
package services

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/mysqlx"
)

// The kinds of service the check knows (Service.Kind).
const (
	KindMySQL    = "MySQL"
	KindRedis    = "Redis"
	KindPostgres = "Postgres"
)

// Service is one service of the machine: its kind (KindMySQL, KindRedis,
// KindPostgres) and where it listens, a network (tcp or unix) and an address
// (host:port, or a socket's path).
type Service struct {
	Kind    string `json:"kind"`
	Network string `json:"network"`
	Addr    string `json:"addr"`
}

// String names the service as the words say it: "MySQL on 127.0.0.1:3306".
func (s Service) String() string { return s.Kind + " on " + s.Addr }

// Valid reports whether the check can dial s: a kind, an address, and tcp or
// unix.
func (s Service) Valid() bool {
	return s.Kind != "" && s.Addr != "" && (s.Network == "tcp" || s.Network == "unix")
}

// MySQLAt is the MySQL server dsn names (mysqlx.Endpoint: "" is
// mysqlx.DefaultDSN), never its user or password. An error, in fixed words,
// for a DSN the driver refuses or one on a network the check cannot dial,
// and one, naming the address, for a server over tcp off this Mac's loopback,
// which the check never probes: there a connect closed before the handshake
// counts toward max_connect_errors (100 by default) in the server's host
// cache, and two daemons probing once a minute, with no login between,
// would get this Mac's host blocked within an hour. A loopback address or a
// Unix socket keeps the probe: the server keeps no host cache for those.
func MySQLAt(dsn string) (Service, error) {
	network, addr, err := mysqlx.Endpoint(dsn)
	if err != nil {
		return Service{}, err
	}
	s := Service{Kind: KindMySQL, Network: network, Addr: addr}
	switch {
	case !s.Valid():
		return Service{}, errors.New("the MySQL DSN names a network the check cannot dial (tcp or unix)")
	case network == "tcp" && !loopback(addr):
		return Service{}, fmt.Errorf("%s is off this Mac's loopback, so the check does not probe it: a connect closed "+
			"before the handshake counts as a failed one there, and enough of them block this Mac at the server", s)
	}
	return s, nil
}

// loopback reports whether addr (host:port) is on this Mac's loopback:
// localhost, 127.0.0.0/8 or ::1.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// redisAt is the Redis ep as the check dials it: its address alone.
func redisAt(ep config.RedisEndpoint) Service {
	return Service{Kind: KindRedis, Network: "tcp", Addr: net.JoinHostPort(ep.Host, ep.Port)}
}

// The addresses a listed Redis and a listed Postgres take when no env of
// their repository names one.
const (
	defaultRedis    = "127.0.0.1:6379"
	defaultPostgres = "127.0.0.1:5432"
)

// redisListed is the Redis a section lists: the first of envs that names one
// (config.RedisOf: the section's own env, then its repository's other
// section's), else defaultRedis. Only the check takes the default: the
// factory's flush still refuses a Redis no env names.
func redisListed(envs ...map[string]string) Service {
	for _, env := range envs {
		if ep, err := config.RedisOf(env); err == nil {
			return redisAt(ep)
		}
	}
	return Service{Kind: KindRedis, Network: "tcp", Addr: defaultRedis}
}

// postgresListed is the Postgres a section lists: the first of envs that
// names one (config.PostgresOf: PGHOST and PGPORT, never DATABASE_URL), else
// defaultPostgres.
func postgresListed(envs ...map[string]string) Service {
	for _, env := range envs {
		if network, addr, err := config.PostgresOf(env); err == nil {
			return Service{Kind: KindPostgres, Network: network, Addr: addr}
		}
	}
	return Service{Kind: KindPostgres, Network: "tcp", Addr: defaultPostgres}
}

// section is one section of a repository's config as the map reads it: the
// services it lists (nil: unset), what it needs when it lists none (its
// inference), and its env.
type section struct {
	listed   []string
	inferred []Service
	env      map[string]string
}

// poolSection is pool's section: it infers mysql when it names databases.
func poolSection(pool config.Pool, mysql Service) section {
	s := section{listed: pool.Services, env: pool.ServiceEnv()}
	if len(pool.Databases) > 0 && mysql.Valid() {
		s.inferred = append(s.inferred, mysql)
	}
	return s
}

// factorySection is r's section: it infers mysql when it names databases,
// and the Redis its env names when its copies use Redis offsets (none when
// the env names none).
func factorySection(r config.FactoryRepo, mysql Service) section {
	s := section{listed: r.Services, env: r.ServiceEnv()}
	if len(r.Databases) > 0 && mysql.Valid() {
		s.inferred = append(s.inferred, mysql)
	}
	if r.UsesRedis() {
		if ep, err := config.RedisOf(s.env); err == nil {
			s.inferred = append(s.inferred, redisAt(ep))
		}
	}
	return s
}

// own is what s needs by itself: the services it lists, each at its address
// (mysql for mysql, a zero one being none; a Redis or a Postgres from s's
// env, else other's, the repository's other section's, else the default),
// or, when it lists none, its inference.
func (s section) own(mysql Service, other map[string]string) []Service {
	if s.listed == nil {
		return s.inferred
	}
	var out []Service
	for _, name := range s.listed {
		var svc Service
		switch name {
		case config.ServiceMySQL:
			svc = mysql
		case config.ServiceRedis:
			svc = redisListed(s.env, other)
		case config.ServicePostgres:
			svc = postgresListed(s.env, other)
		}
		out = join(out, []Service{svc})
	}
	return out
}

// both is what a repository with sections a and b needs: the union of each
// one's own, a's first. A repository with no b has a zero one, which needs
// nothing.
func both(a, b section, mysql Service) []Service {
	return join(a.own(mysql, b.env), b.own(mysql, a.env))
}

// join adds to out each of svcs it lacks that the check can dial.
func join(out, svcs []Service) []Service {
	for _, s := range svcs {
		if s.Valid() && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// ForFactoryRepo is what r's copies need: its repository's services, those r
// needs by itself (its services, else its inference) joined with those its
// repository's [[pool]] needs by itself. mysql is the machine's MySQL (zero,
// a DSN the check cannot dial, is none).
func ForFactoryRepo(cfg *config.Config, r config.FactoryRepo, mysql Service) []Service {
	var pool section
	if p := cfg.PoolFor(r.Repo); p != nil {
		pool = poolSection(*p, mysql)
	}
	return both(factorySection(r, mysql), pool, mysql)
}

// ForPool is what pool's slots need: its repository's services, those the
// pool needs by itself (its services, else its inference) joined with those
// its repository's [[factory.repo]] needs by itself, whose Redis the slots
// share.
func ForPool(cfg *config.Config, pool config.Pool, mysql Service) []Service {
	var repo section
	if r, ok := cfg.FactoryRepo(pool.Repo); ok {
		repo = factorySection(r, mysql)
	}
	return both(poolSection(pool, mysql), repo, mysql)
}

// Need is a service and the repositories whose work needs it, in the
// config's order.
type Need struct {
	Service Service
	Repos   []string
}

// PoolNeeds are the services the review side's pools need, of the watched
// repositories only (a [[watch]] covers the pool's repository), each with its
// repositories.
func PoolNeeds(cfg *config.Config, mysql Service) []Need {
	var out []Need
	for _, p := range cfg.Pools {
		if cfg.WatchFor(p.Repo) == nil {
			continue
		}
		out = addNeeds(out, p.Repo, ForPool(cfg, p, mysql))
	}
	return out
}

// FactoryNeeds are the services the factory's repositories need (their
// [[pool]]'s among them), each with its repositories.
func FactoryNeeds(cfg *config.Config, mysql Service) []Need {
	var out []Need
	for _, r := range cfg.Factory.Repos {
		out = addNeeds(out, r.Repo, ForFactoryRepo(cfg, r, mysql))
	}
	return out
}

// addNeeds adds repo to the need of each service of svcs.
func addNeeds(needs []Need, repo string, svcs []Service) []Need {
	for _, s := range svcs {
		i := slices.IndexFunc(needs, func(n Need) bool { return n.Service == s })
		if i < 0 {
			needs = append(needs, Need{Service: s})
			i = len(needs) - 1
		}
		if !slices.Contains(needs[i].Repos, repo) {
			needs[i].Repos = append(needs[i].Repos, repo)
		}
	}
	return needs
}

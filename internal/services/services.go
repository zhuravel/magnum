// Package services is the check of the machine's services that both daemons'
// work needs: the MySQL the review slots and the factory's copies use, and the
// Redis of a repository whose copies use Redis. Only the operator can start
// them (in the database app); the daemons never start, stop or restart one, and
// the check never sends a byte to one: a probe is a connect and a close
// (Checker, a Dialer the daemons' builders wire and every test fakes), at most
// once a minute for each service in each daemon, off the daemon's loop, its
// answer cached. A daemon says a service down once per down period, past a
// short grace (Period), and holds the work that needs it until it answers.
//
// What a repository needs (DD3 of the brief, ForPool and ForFactoryRepo):
//   - MySQL: a [[pool]] whose databases is not empty (its release reads
//     schema_migrations, its reset_db loads into it), a [[factory.repo]] whose
//     databases is not empty; at the address of the DSN both daemons open
//     ($MAGNUM_MYSQL_DSN, else mysqlx.DefaultDSN: MySQLAt).
//   - Redis: a [[factory.repo]] whose copies use Redis offsets (UsesRedis), at
//     the address its env names (RedisOf: REDIS_URL, else REDIS_HOST and
//     REDIS_PORT); and a [[pool]] of the same repository, whose slots share
//     that Redis (the review side names no Redis of its own). A repository
//     that uses Redis and names none checks none.
//
// It imports neither daemon's engine, nor the slots.
package services

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/mysqlx"
)

// The kinds of service the check knows (Service.Kind).
const (
	KindMySQL = "MySQL"
	KindRedis = "Redis"
)

// Service is one service of the machine: its kind (KindMySQL, KindRedis) and
// where it listens, a network (tcp or unix) and an address (host:port, or a
// socket's path).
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
// for a DSN the driver refuses or one on a network the check cannot dial.
func MySQLAt(dsn string) (Service, error) {
	network, addr, err := mysqlx.Endpoint(dsn)
	if err != nil {
		return Service{}, err
	}
	s := Service{Kind: KindMySQL, Network: network, Addr: addr}
	if !s.Valid() {
		return Service{}, errors.New("the MySQL DSN names a network the check cannot dial (tcp or unix)")
	}
	return s, nil
}

// RedisEndpoint is a Redis server: its host and port, the user and the
// password a URL gives, and whether it takes TLS (rediss://).
type RedisEndpoint struct {
	Host, Port, User, Pass string
	TLS                    bool
}

// Addr is the Redis as host:port.
func (ep RedisEndpoint) Addr() string { return ep.Host + ":" + ep.Port }

// Service is the Redis as the check dials it.
func (ep RedisEndpoint) Service() Service {
	return Service{Kind: KindRedis, Network: "tcp", Addr: net.JoinHostPort(ep.Host, ep.Port)}
}

// RedisOf is the Redis a copy's env names: REDIS_URL (redis:// or rediss://,
// its host and port, 6379 by default, and its user and password), else
// REDIS_HOST and REDIS_PORT (one of them at least; the other is 127.0.0.1 or
// 6379). An env that names none, or a value that does not parse, is an error:
// a flush of a Redis the factory cannot name could empty the databases of
// another Redis's tenants, magnum's review slots among them.
func RedisOf(env map[string]string) (RedisEndpoint, error) {
	port := func(p string) (string, error) {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("%q is no port", p)
		}
		return p, nil
	}
	if raw := strings.TrimSpace(env["REDIS_URL"]); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" {
			return RedisEndpoint{}, errors.New("REDIS_URL in the copy's env is not a redis:// or rediss:// URL with a host")
		}
		ep := RedisEndpoint{Host: u.Hostname(), Port: "6379", TLS: u.Scheme == "rediss"}
		if p := u.Port(); p != "" {
			if ep.Port, err = port(p); err != nil {
				return RedisEndpoint{}, fmt.Errorf("REDIS_URL in the copy's env: %w", err)
			}
		}
		if u.User != nil {
			ep.User = u.User.Username()
			ep.Pass, _ = u.User.Password()
		}
		return ep, nil
	}
	host, p := strings.TrimSpace(env["REDIS_HOST"]), strings.TrimSpace(env["REDIS_PORT"])
	if host == "" && p == "" {
		return RedisEndpoint{}, errors.New("the copy's env names no Redis: set REDIS_URL (or REDIS_HOST and REDIS_PORT) in its " +
			"[[factory.repo]] env, the Redis its databases are on")
	}
	ep := RedisEndpoint{Host: cmp.Or(host, "127.0.0.1"), Port: "6379"}
	if p != "" {
		var err error
		if ep.Port, err = port(p); err != nil {
			return RedisEndpoint{}, fmt.Errorf("REDIS_PORT in the copy's env: %w", err)
		}
	}
	return ep, nil
}

// ForFactoryRepo is what r's copies need: mysql when r names databases (a
// zero mysql, a DSN the check cannot dial, is none), and the Redis its
// highest copy's env names when its copies use Redis offsets (none when the
// env names no Redis).
func ForFactoryRepo(r config.FactoryRepo, mysql Service) []Service {
	var out []Service
	if len(r.Databases) > 0 && mysql.Valid() {
		out = append(out, mysql)
	}
	if r.UsesRedis() {
		if ep, err := RedisOf(r.CopyEnv(r.LastCopy())); err == nil {
			out = append(out, ep.Service())
		}
	}
	return out
}

// ForPool is what pool's slots need: mysql when the pool names databases,
// and the Redis the [[factory.repo]] of the same repository names, when its
// copies use Redis: the slots share it (the pool names no Redis of its own).
func ForPool(cfg *config.Config, pool config.Pool, mysql Service) []Service {
	var out []Service
	if len(pool.Databases) > 0 && mysql.Valid() {
		out = append(out, mysql)
	}
	for _, r := range cfg.Factory.Repos {
		if !strings.EqualFold(r.Repo, pool.Repo) || !r.UsesRedis() {
			continue
		}
		if ep, err := RedisOf(r.CopyEnv(r.LastCopy())); err == nil && !slices.Contains(out, ep.Service()) {
			out = append(out, ep.Service())
		}
	}
	return out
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

// FactoryNeeds are the services the factory's repositories need, each with
// its repositories.
func FactoryNeeds(cfg *config.Config, mysql Service) []Need {
	var out []Need
	for _, r := range cfg.Factory.Repos {
		out = addNeeds(out, r.Repo, ForFactoryRepo(r, mysql))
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

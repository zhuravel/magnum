package config

// The machine services a [[pool]] or a [[factory.repo]] lists in its
// services key (Pool.Services, FactoryRepo.Services), and the addresses an
// env names for them: the check of the machine's services (internal/services)
// turns a section into the services it dials, and Validate refuses at load a
// name it does not know, a name listed twice, and a listed service's address
// that does not parse. The parse is here, below both, so the load and the
// check read an env the same way.

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The names the services key of a [[pool]] or a [[factory.repo]] takes.
const (
	ServiceMySQL    = "mysql"
	ServiceRedis    = "redis"
	ServicePostgres = "postgres"
)

// serviceNames are the names services takes, in the order the refusal says
// them.
var serviceNames = []string{ServiceMySQL, ServiceRedis, ServicePostgres}

// ServiceEnv is the env the check of the machine's services reads the
// pool's addresses from: [pool.env] as its highest slot renders it.
func (p Pool) ServiceEnv() map[string]string { return p.SlotEnv(p.Slot(max(p.Max, 1))) }

// ServiceEnv is the env the check of the machine's services reads the
// repository's addresses from: its highest copy's (CopyEnv), whose Redis its
// claims flush.
func (r FactoryRepo) ServiceEnv() map[string]string { return r.CopyEnv(r.LastCopy()) }

// RedisEndpoint is a Redis server: its host and port, the user and the
// password a URL gives, and whether it takes TLS (rediss://).
type RedisEndpoint struct {
	Host, Port, User, Pass string
	TLS                    bool
}

// Addr is the Redis as host:port.
func (ep RedisEndpoint) Addr() string { return ep.Host + ":" + ep.Port }

// errNoRedis is RedisOf's error for an env that names no Redis.
var errNoRedis = errors.New("the copy's env names no Redis: set REDIS_URL (or REDIS_HOST and REDIS_PORT) in its " +
	"[[factory.repo]] env, the Redis its databases are on")

// RedisOf is the Redis env names: REDIS_URL (redis:// or rediss://, its host
// and port, 6379 by default, and its user and password), else REDIS_HOST and
// REDIS_PORT (one of them at least; the other is 127.0.0.1 or 6379). An env
// that names none, or a value that does not parse, is an error that names
// the key, never REDIS_URL's value (it may hold a password): a flush of a
// Redis the factory cannot name could empty the databases of another Redis's
// tenants, magnum's review slots among them.
func RedisOf(env map[string]string) (RedisEndpoint, error) {
	if raw := strings.TrimSpace(env["REDIS_URL"]); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" {
			return RedisEndpoint{}, errors.New("REDIS_URL is not a redis:// or rediss:// URL with a host")
		}
		ep := RedisEndpoint{Host: u.Hostname(), Port: "6379", TLS: u.Scheme == "rediss"}
		if p := u.Port(); p != "" {
			if !isPort(p) {
				return RedisEndpoint{}, fmt.Errorf("REDIS_URL's port %q is no port", p)
			}
			ep.Port = p
		}
		if u.User != nil {
			ep.User = u.User.Username()
			ep.Pass, _ = u.User.Password()
		}
		return ep, nil
	}
	host, p := strings.TrimSpace(env["REDIS_HOST"]), strings.TrimSpace(env["REDIS_PORT"])
	if host == "" && p == "" {
		return RedisEndpoint{}, errNoRedis
	}
	ep := RedisEndpoint{Host: cmp.Or(host, "127.0.0.1"), Port: "6379"}
	if p != "" {
		if !isPort(p) {
			return RedisEndpoint{}, fmt.Errorf("REDIS_PORT %q is no port", p)
		}
		ep.Port = p
	}
	return ep, nil
}

// errNoPostgres is PostgresOf's error for an env that names no Postgres.
var errNoPostgres = errors.New("the env names no Postgres (PGHOST or PGPORT)")

// PostgresOf is the Postgres env names, as libpq reads PGHOST and PGPORT:
// the first host of a list (127.0.0.1 when only PGPORT is set) and the first
// port of a list (5432 when PGPORT is unset), over tcp; a host that is a path
// is the directory of the server's socket file, <PGHOST>/.s.PGSQL.<port>,
// over unix. It never reads DATABASE_URL, nor any URL: one may carry a
// password, and a stray one may name another machine's database. An env that
// names neither, or a PGPORT with an entry that is no port, is an error that
// names the key.
func PostgresOf(env map[string]string) (network, addr string, err error) {
	host, ports := firstEntry(env["PGHOST"]), strings.TrimSpace(env["PGPORT"])
	if host == "" && ports == "" {
		return "", "", errNoPostgres
	}
	port := "5432"
	if ports != "" {
		for p := range strings.SplitSeq(ports, ",") {
			if !isPort(strings.TrimSpace(p)) {
				return "", "", fmt.Errorf("PGPORT %q is no port", ports)
			}
		}
		port = firstEntry(ports)
	}
	if strings.HasPrefix(host, "/") {
		return "unix", filepath.Join(host, ".s.PGSQL."+port), nil
	}
	return "tcp", net.JoinHostPort(cmp.Or(host, "127.0.0.1"), port), nil
}

// firstEntry is the first entry of a comma-separated list, trimmed.
func firstEntry(v string) string {
	first, _, _ := strings.Cut(v, ",")
	return strings.TrimSpace(first)
}

// isPort reports whether p is a port, 1 to 65535.
func isPort(p string) bool {
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

// serviceEnv is an env a listed service's address may come from, and whose
// it is as the refusal says it ("its", "[[factory.repo]] example/shop's").
type serviceEnv struct {
	whose string
	env   map[string]string
}

// validateServices checks the services a section lists (where names the
// section: "[[pool]] example/shop"): each a name it takes, none twice, and a
// listed Redis's or Postgres's address, read from the first of envs that
// names one (the section's own, then its repository's other section's), one
// that parses. An env that names none leaves the check its default address.
func validateServices(where string, list []string, envs ...serviceEnv) []error {
	var errs []error
	seen := map[string]bool{}
	for _, name := range list {
		switch {
		case !slices.Contains(serviceNames, name):
			errs = append(errs, fmt.Errorf("%s: services names %q, which is no service: use %s or %s", where, name,
				strings.Join(serviceNames[:len(serviceNames)-1], ", "), serviceNames[len(serviceNames)-1]))
			continue
		case seen[name]:
			errs = append(errs, fmt.Errorf("%s: services names %q twice", where, name))
			continue
		}
		seen[name] = true
		var parse func(map[string]string) error
		switch name {
		case ServiceRedis:
			parse = func(env map[string]string) error { _, err := RedisOf(env); return err }
		case ServicePostgres:
			parse = func(env map[string]string) error { _, _, err := PostgresOf(env); return err }
		default: // mysql: the DSN both daemons open, no key of the section's
			continue
		}
		for _, e := range envs {
			err := parse(e.env)
			if errors.Is(err, errNoRedis) || errors.Is(err, errNoPostgres) {
				continue
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: services lists %s, and in %s env %w", where, name, e.whose, err))
			}
			break
		}
	}
	return errs
}

// validatePoolServices checks pool p's services: the env of its
// repository's [[factory.repo]] comes after its own.
func (c *Config) validatePoolServices(p Pool) []error {
	envs := []serviceEnv{{"its", p.ServiceEnv()}}
	if r, ok := c.FactoryRepo(p.Repo); ok {
		envs = append(envs, serviceEnv{"[[factory.repo]] " + r.Repo + "'s", r.ServiceEnv()})
	}
	return validateServices("[[pool]] "+p.Repo, p.Services, envs...)
}

// validateFactoryServices checks repository r's services: the env of its
// repository's [[pool]] comes after its own.
func (c *Config) validateFactoryServices(r FactoryRepo) []error {
	envs := []serviceEnv{{"its", r.ServiceEnv()}}
	if p := c.PoolFor(r.Repo); p != nil {
		envs = append(envs, serviceEnv{"[[pool]] " + p.Repo + "'s", p.ServiceEnv()})
	}
	return validateServices("[[factory.repo]] "+r.Repo, r.Services, envs...)
}

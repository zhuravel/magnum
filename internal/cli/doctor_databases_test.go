package cli

import (
	"context"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
)

// pgConfig has two repositories whose copies list postgres: one at the
// default address, one at the PGHOST and PGPORT of its env.
func pgConfig() *config.Config {
	return &config.Config{Factory: config.Factory{Repos: []config.FactoryRepo{
		{Repo: "example/app", Services: []string{config.ServicePostgres}},
		{Repo: "example/api", Services: []string{config.ServicePostgres}, Env: map[string]string{"PGHOST": "127.0.0.1", "PGPORT": "5433"}},
	}}}
}

// dialer answers a connect to each address of up and refuses the rest,
// recording what it dialed.
type dialer struct {
	mu     sync.Mutex
	up     []string
	dialed []string
}

func (f *dialer) dial(_ context.Context, network, addr string) (net.Conn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialed = append(f.dialed, network+" "+addr)
	if slices.Contains(f.up, addr) {
		a, b := net.Pipe()
		_ = b.Close()
		return a, nil
	}
	return nil, &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
}

// Each PostgreSQL a repository's services list is probed with a connect
// closed at once: one that answers passes, one that refuses fails with the
// start (native or its container) as the fix. None listed is a SKIP that
// dials nothing, and a doctor that cannot dial probes nothing.
func TestDoctorProbesEachPostgresTheWorkNeeds(t *testing.T) {
	dial := &dialer{up: []string{"127.0.0.1:5432"}}
	d, _ := toolsDeps(pgConfig())
	d.Dial = dial.dial
	m := doctorByName(doctorServiceProbes(t.Context(), d, doctorServiceNeeds(d)))
	if c := m["postgres 127.0.0.1:5432"]; c.Status != doctorPass || !strings.Contains(c.Detail, "needed by example/app") {
		t.Errorf("the default Postgres, up = %+v", c)
	}
	c := m["postgres 127.0.0.1:5433"]
	if c.Status != doctorFail || !strings.Contains(c.Detail, "refuses") || !strings.Contains(c.Detail, "example/api") ||
		!strings.Contains(c.Fix, "Docker container") || !strings.Contains(c.Fix, "PGHOST") {
		t.Errorf("the env's Postgres, down = %+v, want a FAIL with the start as its fix", c)
	}
	if slices.Sort(dial.dialed); !slices.Equal(dial.dialed, []string{"tcp 127.0.0.1:5432", "tcp 127.0.0.1:5433"}) {
		t.Errorf("dialed %v", dial.dialed)
	}

	d.Dial = nil
	if c := doctorByName(doctorServiceProbes(t.Context(), d, doctorServiceNeeds(d)))["postgres 127.0.0.1:5432"]; c.Status != doctorSkip {
		t.Errorf("no dialer = %+v, want a SKIP", c)
	}
	none := &dialer{}
	d, _ = toolsDeps(&config.Config{Factory: config.Factory{Repos: []config.FactoryRepo{{Repo: "example/app"}}}})
	d.Dial = none.dial
	if cs := doctorServiceProbes(t.Context(), d, doctorServiceNeeds(d)); len(cs) != 1 || cs[0].Name != "postgres" || cs[0].Status != doctorSkip ||
		len(none.dialed) != 0 {
		t.Errorf("no Postgres listed = %+v (dialed %v), want one SKIP", cs, none.dialed)
	}
}

// Docker is checked where the config needs it: a command of the config
// runs docker (a FAIL when it does not answer), or a needed database's port
// is a container's (a WARN when that container has no restart policy, with
// the update as the fix). Docker that does not answer while nothing runs it
// is a SKIP, and so is Docker with no container of a needed database.
func TestDoctorChecksDockerWhereADatabaseOrACommandUsesIt(t *testing.T) {
	down := execx.Rule{Prefix: []string{"docker"}, Err: &execx.ExitError{Code: 1, Stderr: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock."}}
	version := execx.Rule{Prefix: []string{"docker", "version"}, Result: out("29.1.2\n")}
	ps := execx.Rule{Prefix: []string{"docker", "ps"}, Result: out("pg\tpostgres:17\t0.0.0.0:5432->5432/tcp, [::]:5432->5432/tcp\n" +
		"web\tnginx\t80/tcp\n")}
	policy := func(p string) execx.Rule {
		return execx.Rule{Prefix: []string{"docker", "inspect", "--format", "{{.HostConfig.RestartPolicy.Name}}", "--", "pg"}, Result: out(p + "\n")}
	}
	check := func(cfg *config.Config, rules ...execx.Rule) doctorCheck {
		t.Helper()
		d, _ := toolsDeps(cfg, rules...)
		return doctorDocker(t.Context(), d, doctorServiceNeeds(d))
	}
	if c := check(pgConfig(), down); c.Status != doctorSkip {
		t.Errorf("Docker down, no command runs it = %+v, want a SKIP", c)
	}
	runs := pgConfig()
	runs.Factory.Repos[0].Setup = []string{"docker compose up -d db"}
	if c := check(runs, down); c.Status != doctorFail || !strings.Contains(c.Detail, "the setup of example/app's [[factory.repo]] runs docker") ||
		!strings.Contains(c.Fix, "start Docker") {
		t.Errorf("Docker down, a setup runs it = %+v, want a FAIL", c)
	}
	if c := check(pgConfig(), version, ps, policy("no")); c.Status != doctorWarn ||
		!strings.Contains(c.Detail, "Postgres on 127.0.0.1:5432 in pg (postgres:17)") || c.Fix != "docker update --restart unless-stopped pg" {
		t.Errorf("a needed Postgres in a container with no restart policy = %+v, want a WARN with the update", c)
	}
	if c := check(pgConfig(), version, ps, policy("unless-stopped")); c.Status != doctorPass || !strings.Contains(c.Detail, "Docker 29.1.2 runs") {
		t.Errorf("a needed Postgres in a container that restarts = %+v, want a PASS", c)
	}
	other := &config.Config{Factory: config.Factory{Repos: []config.FactoryRepo{{Repo: "example/app",
		Services: []string{config.ServicePostgres}, Env: map[string]string{"PGHOST": "127.0.0.1", "PGPORT": "5499"}}}}}
	if c := check(other, version, ps); c.Status != doctorSkip {
		t.Errorf("no container of a needed database = %+v, want a SKIP", c)
	}
	// Nothing in the config runs docker and no database is needed: doctor
	// asks Docker nothing.
	d, f := toolsDeps(&config.Config{}, version, ps)
	if c := doctorDocker(t.Context(), d, doctorServiceNeeds(d)); c.Status != doctorSkip || len(f.Calls) != 0 {
		t.Errorf("nothing needs Docker = %+v after %v, want a SKIP that runs nothing", c, f.Calls)
	}
}

// The host ports of `docker ps`'s Ports column are what comes before each
// arrow: a port exposed but not published is none.
func TestDockerHostPortsAreThePublishedOnes(t *testing.T) {
	for col, want := range map[string][]string{
		"0.0.0.0:5432->5432/tcp, [::]:5432->5432/tcp": {"5432"},
		"127.0.0.1:6380->6379/tcp":                    {"6380"},
		"80/tcp":                                      nil,
		"":                                            nil,
	} {
		if got := dockerHostPorts(col); !slices.Equal(got, want) {
			t.Errorf("dockerHostPorts(%q) = %v, want %v", col, got, want)
		}
	}
}

// Only a command whose words run docker counts: a word that merely holds
// "docker" does not.
func TestDoctorDockerCommandNamesTheFirstCommandThatRunsDocker(t *testing.T) {
	cfg := &config.Config{Pools: []config.Pool{{Repo: "example/app", Setup: []string{"bin/setup --skip-dockerfile"},
		ResetDB: []string{"/usr/local/bin/docker exec db psql -c 'select 1'"}}}}
	if got := doctorDockerCommand(cfg); got != "the reset_db of example/app's [[pool]]" {
		t.Errorf("doctorDockerCommand = %q", got)
	}
	cfg.Pools[0].ResetDB = nil
	if got := doctorDockerCommand(cfg); got != "" {
		t.Errorf("a word holding docker = %q, want none", got)
	}
}

// A Redis that a [[pool]] lists in its services gets the connect probe
// Postgres gets: one that refuses fails with the start as its fix, one that
// answers passes. A Redis the redis rows already read (a [[factory.repo]]'s
// with Redis offsets) gets no second row.
func TestDoctorProbesEachRedisAPoolListsThatNoRedisRowReads(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Pools = slices.Clone(cfg.Pools)
	cfg.Pools[0].Services = []string{config.ServiceRedis}
	cfg.Pools[0].Env = map[string]string{"REDIS_URL": "redis://127.0.0.1:6390/0"}
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/cache", Copies: "/p/cache{n}", CopyName: "cache{n}", MaxCopies: 1,
		Env: map[string]string{"REDIS_HOST": "127.0.0.1", "REDIS_PORT": "6381", "CACHE_DB": "{n*16}"}}}
	d.Config = &cfg
	dial := &dialer{}
	d.Dial = dial.dial
	m := doctorByName(doctorDatabases(t.Context(), d))
	c := m["redis 127.0.0.1:6390"]
	if c.Status != doctorFail || !strings.Contains(c.Detail, "Redis on 127.0.0.1:6390 refuses") || !strings.Contains(c.Detail, "talkable/talkable") ||
		!strings.Contains(c.Fix, "start Redis at 127.0.0.1:6390") || !strings.Contains(c.Fix, "REDIS_URL") {
		t.Errorf("a pool's Redis, down = %+v, want a FAIL with the start", c)
	}
	if c, ok := m["redis 127.0.0.1:6381"]; ok {
		t.Errorf("the factory's Redis with offsets got a second row: %+v", c)
	}
	if c := m["postgres"]; c.Status != doctorSkip {
		t.Errorf("no Postgres = %+v, want its SKIP", c)
	}
	dial.up = []string{"127.0.0.1:6390"}
	d.Dial = (&dialer{up: dial.up}).dial
	if c := doctorByName(doctorDatabases(t.Context(), d))["redis 127.0.0.1:6390"]; c.Status != doctorPass ||
		!strings.Contains(c.Detail, "Redis on 127.0.0.1:6390 answers a connect") {
		t.Errorf("a pool's Redis, up = %+v, want a PASS", c)
	}
}

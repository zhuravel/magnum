package cli

// Doctor's checks of the databases beside MySQL's and Redis's own checks
// (doctor_mysql.go, doctor_redis.go): the PostgreSQL each repository whose
// work needs one lists (internal/services: a [[pool]] or [[factory.repo]]
// whose services key names postgres), and each Redis the work needs that
// no redis row reads, with the same connect-and-close probe the daemons
// run, and Docker, when a command of the config runs docker or a database
// the work needs may run in one of its containers.

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/textx"
)

// doctorDatabases is the group of the databases: the connect probes
// (doctorServiceProbes), then Docker's check, which says which needed
// database runs in a container.
func doctorDatabases(ctx context.Context, d doctorDeps) []doctorCheck {
	needs := doctorServiceNeeds(d)
	var out []doctorCheck
	var wg sync.WaitGroup
	var docker doctorCheck
	wg.Go(func() { docker = doctorDocker(ctx, d, needs) })
	out = doctorServiceProbes(ctx, d, needs)
	wg.Wait()
	return append(out, docker)
}

// doctorServiceNeeds are the services the work of the configuration needs,
// each with its repositories: the review side's pools (services.PoolNeeds)
// and the factory's repositories (services.FactoryNeeds), joined, with
// the MySQL the DSN names ($MAGNUM_MYSQL_DSN, else the default).
func doctorServiceNeeds(d doctorDeps) []services.Need {
	if d.Config == nil {
		return nil
	}
	dsn := ""
	if d.Getenv != nil {
		dsn = d.Getenv("MAGNUM_MYSQL_DSN")
	}
	mysql, _ := services.MySQLAt(dsn) // one the check cannot dial is none
	out := services.PoolNeeds(d.Config, mysql)
	for _, n := range services.FactoryNeeds(d.Config, mysql) {
		i := slices.IndexFunc(out, func(o services.Need) bool { return o.Service == n.Service })
		if i < 0 {
			out = append(out, n)
			continue
		}
		for _, r := range n.Repos {
			if !slices.Contains(out[i].Repos, r) {
				out[i].Repos = append(out[i].Repos, r)
			}
		}
	}
	return out
}

// doctorRedisRead are the addresses of the Redis the redis rows read
// (doctorRedis: each [[factory.repo]] with Redis offsets), which the
// connect probes leave to them.
func doctorRedisRead(cfg *config.Config) []string {
	var out []string
	for _, r := range cfg.Factory.Repos {
		if !r.UsesRedis() {
			continue
		}
		if _, addr, err := factory.RedisDatabasesProbe(r, 0); err == nil && !slices.Contains(out, addr) {
			out = append(out, addr)
		}
	}
	return out
}

// doctorServiceProbes probes, at once, each PostgreSQL the configuration's
// work needs (doctorServiceNeeds) and each Redis that no redis row reads
// (doctorRedisRead: a [[pool]]'s, or a [[factory.repo]]'s with no offsets),
// with a connect closed at once, as the daemons' check does
// (services.Checker, with doctorDeps.Dial; nothing is sent). One that
// answers passes; one that refuses or does not answer fails, since the
// daemons hold the work that needs it until it does. No Postgres needed is
// a SKIP of its own; no Redis to probe adds no row.
func doctorServiceProbes(ctx context.Context, d doctorDeps, needs []services.Need) []doctorCheck {
	read := doctorRedisRead(d.Config)
	var probe []services.Need
	pg := false
	for _, n := range needs {
		switch {
		case n.Service.Kind == services.KindPostgres:
			pg = true
			probe = append(probe, n)
		case n.Service.Kind == services.KindRedis && !slices.Contains(read, n.Service.Addr):
			probe = append(probe, n)
		}
	}
	var out []doctorCheck
	if !pg {
		out = append(out, doctorSkipped("postgres", "no [[pool]] or [[factory.repo]] lists postgres in its services: magnum checks no PostgreSQL"))
	}
	check := services.New(d.Dial, "", nil)
	rows := make([]doctorCheck, len(probe))
	var wg sync.WaitGroup
	for i, n := range probe {
		wg.Go(func() { rows[i] = doctorServiceOne(ctx, check, n) })
	}
	wg.Wait()
	return append(out, rows...)
}

// doctorServiceOne is the check of one needed PostgreSQL or Redis.
func doctorServiceOne(ctx context.Context, check *services.Checker, n services.Need) doctorCheck {
	row, label, env := "postgres ", "PostgreSQL", "PGHOST and PGPORT"
	if n.Service.Kind == services.KindRedis {
		row, label, env = "redis ", "Redis", "REDIS_URL (or REDIS_HOST and REDIS_PORT)"
	}
	name, at := row+n.Service.Addr, label+" on "+n.Service.Addr
	who := "needed by " + strings.Join(n.Repos, ", ")
	if check == nil {
		return doctorSkipped(name, at+" is not probed here ("+who+")")
	}
	st := check.Fresh(ctx, n.Service)
	if !st.Known {
		return doctorWarned(name, "the probe of "+at+" was cut short ("+who+")", "run `magnum doctor` again")
	}
	if st.Down {
		return doctorFailed(name, fmt.Sprintf("%s %s: the daemons hold the work of %s until it answers", at, st.Cause, strings.Join(n.Repos, ", ")),
			"start "+label+" at "+n.Service.Addr+" (natively, or its Docker container), or point "+env+" in the env of "+
				"the repository's [[pool]] or [[factory.repo]] at the one it uses; then run `magnum doctor` again")
	}
	return doctorOK(name, fmt.Sprintf("%s answers a connect (%s)", at, who))
}

// doctorDockerCommand names the config's first command that runs docker (a
// pool's or a repository's setup, teardown, reset_db, post_checkout,
// prepare or ready, or a repository's server); "" for none.
func doctorDockerCommand(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	runsDocker := func(cmds []string) bool {
		return slices.ContainsFunc(cmds, func(c string) bool {
			return slices.ContainsFunc(strings.Fields(c), func(w string) bool {
				w = strings.Trim(w, `"'(`)
				return w == "docker" || w == "docker-compose" || strings.HasSuffix(w, "/docker")
			})
		})
	}
	for _, p := range cfg.Pools {
		for _, c := range []struct {
			key  string
			cmds []string
		}{{"setup", p.Setup}, {"teardown", p.Teardown}, {"reset_db", p.ResetDB}, {"post_checkout", p.PostCheckout},
			{"prepare", p.Prepare}, {"ready", p.Ready}} {
			if runsDocker(c.cmds) {
				return "the " + c.key + " of " + p.Repo + "'s [[pool]]"
			}
		}
	}
	for _, r := range cfg.Factory.Repos {
		for _, c := range []struct {
			key  string
			cmds []string
		}{{"setup", r.Setup}, {"teardown", r.Teardown}, {"reset_db", r.ResetDB}, {"post_checkout", r.PostCheckout}, {"server", []string{r.Server}}} {
			if runsDocker(c.cmds) {
				return "the " + c.key + " of " + r.Repo + "'s [[factory.repo]]"
			}
		}
	}
	return ""
}

// doctorContainer is a running container as `docker ps` lists it: its name,
// its image, and the host ports it publishes.
type doctorContainer struct {
	name, image string
	ports       []string
}

// doctorDocker checks Docker when the config needs it: a command of the
// config runs docker (doctorDockerCommand), or a database the work needs
// (needs) listens on a port a running container publishes. `docker version`
// says whether its daemon answers and `docker ps` which containers publish
// which ports, each within doctorToolTimeout, read only. A database in a
// container whose restart policy is "no" warns: after a reboot it stays
// down. Docker not on PATH, or not answering, with no command of the config
// running it, is a SKIP: the databases run natively, and their own checks
// say whether they answer.
func doctorDocker(ctx context.Context, d doctorDeps, needs []services.Need) doctorCheck {
	const name = "docker"
	named := doctorDockerCommand(d.Config)
	if named == "" && !slices.ContainsFunc(needs, func(n services.Need) bool { return n.Service.Network == "tcp" }) {
		return doctorSkipped(name, "no command of the config runs docker, and the work needs no database on a port a container could publish")
	}
	fix := "start Docker (Docker Desktop or OrbStack on macOS; on a server its service, which the admin starts), then run `magnum doctor` again"
	out, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, "docker", "version", "--format", "{{.Server.Version}}")
	switch {
	case err != nil && named != "":
		return doctorFailed(name, named+" runs docker, which does not answer: "+err.Error(), fix)
	case err != nil:
		return doctorSkipped(name, "Docker does not answer here, and no command of the config runs it: the checks of the databases say whether each answers")
	}
	label := "Docker"
	if v := textx.Version(textx.FirstLine(out)); v != "" {
		label += " " + v
	}
	list, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, "docker", "ps", "--format", "{{.Names}}\t{{.Image}}\t{{.Ports}}")
	if err != nil {
		return doctorWarned(name, label+" answers, but `docker ps` failed: "+err.Error(), fix)
	}
	held := doctorContainersOf(list, needs)
	if len(held) == 0 {
		if named != "" {
			return doctorOK(name, label+" answers ("+named+" runs docker)")
		}
		return doctorSkipped(name, label+" answers, and no container publishes the port of a database the work needs: they run natively")
	}
	var parts, norestart []string
	for _, h := range held {
		parts = append(parts, fmt.Sprintf("%s in %s (%s)", h.svc, h.c.name, h.c.image))
		if policy, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, "docker", "inspect", "--format",
			"{{.HostConfig.RestartPolicy.Name}}", "--", h.c.name); err == nil && (policy == "no" || policy == "") {
			norestart = append(norestart, h.c.name)
		}
	}
	detail := label + " runs " + strings.Join(parts, ", ")
	if len(norestart) > 0 {
		return doctorWarned(name, detail+": "+strings.Join(norestart, ", ")+" "+textx.Plural(len(norestart), "has", "have")+
			" no restart policy, so after a reboot the work that needs "+textx.Plural(len(norestart), "it", "them")+" waits",
			"docker update --restart unless-stopped "+strings.Join(norestart, " "))
	}
	return doctorOK(name, detail)
}

// doctorHeld is a needed database a container holds: the service in words
// and the container.
type doctorHeld struct {
	svc string
	c   doctorContainer
}

// doctorContainersOf reads `docker ps`'s lines (name, image and ports, tab
// apart) and returns the needed services over tcp each container publishes
// the port of.
func doctorContainersOf(list string, needs []services.Need) []doctorHeld {
	var out []doctorHeld
	for line := range strings.Lines(list) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(f) != 3 {
			continue
		}
		c := doctorContainer{name: f[0], image: f[1], ports: dockerHostPorts(f[2])}
		for _, n := range needs {
			if n.Service.Network != "tcp" {
				continue
			}
			if _, port, err := net.SplitHostPort(n.Service.Addr); err == nil && slices.Contains(c.ports, port) {
				out = append(out, doctorHeld{n.Service.Kind + " on " + n.Service.Addr, c})
			}
		}
	}
	return out
}

// dockerHostPorts are the host ports of a `docker ps` Ports column
// ("0.0.0.0:5432->5432/tcp, [::]:5432->5432/tcp"): what comes before each
// arrow, after its last colon. A port a container exposes without
// publishing it (no arrow) is none.
func dockerHostPorts(col string) []string {
	var out []string
	for p := range strings.SplitSeq(col, ",") {
		host, _, ok := strings.Cut(strings.TrimSpace(p), "->")
		if !ok {
			continue
		}
		if i := strings.LastIndex(host, ":"); i >= 0 {
			host = host[i+1:]
		}
		if host != "" && !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	return out
}

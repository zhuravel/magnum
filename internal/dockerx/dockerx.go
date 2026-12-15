// Package dockerx reads and ends the Docker Compose stacks that agents start
// in their scratch folders (DECISIONS "magnum ends the Docker stacks its
// agents started in a scratch folder before the folder goes"): the
// containers by compose's labels, through the docker CLI (execx), and a
// project's `docker compose down --volumes`.
//
// Every command goes to the socket the CLI would pick (Endpoint), and only
// once a connect to that socket worked: a socket that is not there, or that
// nothing listens on (Docker Desktop or OrbStack stopped, no Docker at all),
// runs no command, so magnum never wakes a stopped Docker VM. A host that is
// no unix socket (tcp, ssh) counts as not running: magnum checks only a
// local socket.
package dockerx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// The labels compose puts on every container of a project.
const (
	LabelProject     = "com.docker.compose.project"
	LabelWorkingDir  = "com.docker.compose.project.working_dir"
	LabelConfigFiles = "com.docker.compose.project.config_files"
)

const (
	// listTimeout bounds the list (`docker ps` answers in tens of
	// milliseconds); downTimeout a down, whose containers get stopWait
	// seconds each after their TERM, stopped side by side.
	listTimeout = 10 * time.Second
	downTimeout = 2 * time.Minute
	stopWait    = "10"
	// dialTimeout bounds the socket check.
	dialTimeout = time.Second
	// defaultSocket is the default context's socket.
	defaultSocket = "/var/run/docker.sock"
)

// ErrNotRunning is a Docker daemon that does not answer on its socket, or a
// host that is no local socket: no command ran.
var ErrNotRunning = errors.New("dockerx: no Docker daemon answers on a local socket")

// projectRe is a project name compose makes: lowercase letters, digits,
// dashes and underscores, starting with a letter or a digit (never a flag).
var projectRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// psFormat prints one JSON object per container: its id, name and state and
// compose's three labels, each escaped by the template's json.
const psFormat = `{"id":{{json .ID}},"name":{{json .Names}},"state":{{json .State}},` +
	`"project":{{json (.Label "` + LabelProject + `")}},"dir":{{json (.Label "` + LabelWorkingDir + `")}},` +
	`"files":{{json (.Label "` + LabelConfigFiles + `")}}}`

// Container is one container of a compose project: its name, its state
// ("running", "exited", ...), its project's working directory and compose
// files as its labels name them.
type Container struct {
	ID, Name, State string
	Dir             string
	Files           []string
}

// Stack is a compose project and its containers, sorted by name; Dir is the
// working directory of the first that names one, else the folder of its
// first compose file.
type Stack struct {
	Project    string
	Dir        string
	Containers []Container
}

// Names are its containers' names.
func (s Stack) Names() []string {
	out := make([]string, len(s.Containers))
	for i, c := range s.Containers {
		out[i] = c.Name
	}
	return out
}

// Running counts its running containers.
func (s Stack) Running() int {
	n := 0
	for _, c := range s.Containers {
		if c.State == "running" {
			n++
		}
	}
	return n
}

// Within reports whether every container of s has its working directory or
// one of its compose files in dir (dir itself included); a stack with no
// container is within nothing.
func (s Stack) Within(dir string) bool {
	if len(s.Containers) == 0 {
		return false
	}
	dir = filepath.Clean(dir)
	for _, c := range s.Containers {
		if !inside(c.Dir, dir) && !slices.ContainsFunc(c.Files, func(f string) bool { return inside(f, dir) }) {
			return false
		}
	}
	return true
}

// inside reports whether path, an absolute path, is dir or under it.
func inside(path, dir string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	path = filepath.Clean(path)
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// Client runs the docker CLI through an execx runner, each command only
// after its socket check.
type Client struct {
	run execx.Runner
	// endpoint is the socket the commands go to (Endpoint of this
	// process's env and home); dial checks that it answers (dialUnix).
	endpoint func() (string, error)
	dial     func(ctx context.Context, path string) error
}

// New is a Client that runs docker through run.
func New(run execx.Runner) *Client {
	return &Client{run: run, dial: dialUnix, endpoint: func() (string, error) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return Endpoint(os.Getenv, home)
	}}
}

// dialUnix connects to the unix socket at path within dialTimeout and closes
// the connection: nil when a daemon listens there.
func dialUnix(ctx context.Context, path string) error {
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return err
	}
	return conn.Close()
}

// live is the socket of a daemon that answers (ErrNotRunning otherwise).
func (c *Client) live(ctx context.Context) (string, error) {
	sock, err := c.endpoint()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotRunning, err)
	}
	if err := c.dial(ctx, sock); err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrNotRunning, sock, err)
	}
	return sock, nil
}

// cmd is a docker command on socket sock: the CLI's context, compose's
// project file and name in this process's env left out, so neither picks
// another daemon or project. Its caller reports a failure (Quiet).
func cmd(sock, label string, timeout time.Duration, args ...string) execx.Cmd {
	return execx.Cmd{Name: "docker", Args: args, Label: label, Timeout: timeout, Quiet: true,
		Env:   map[string]string{"DOCKER_HOST": "unix://" + sock},
		Unset: []string{"DOCKER_CONTEXT", "COMPOSE_FILE", "COMPOSE_PROJECT_NAME"}}
}

// psRow is one container as psFormat prints it.
type psRow struct {
	ID, Name, State, Project, Dir, Files string
}

// Stacks lists the compose projects whose containers the daemon has,
// running or not (`docker ps -a` filtered on LabelProject), by project
// name. A daemon that does not answer is ErrNotRunning, with no command run;
// a line that does not parse is skipped.
func (c *Client) Stacks(ctx context.Context) ([]Stack, error) {
	sock, err := c.live(ctx)
	if err != nil {
		return nil, err
	}
	res, err := c.run.Run(ctx, cmd(sock, "docker ps compose stacks", listTimeout,
		"ps", "-a", "--filter", "label="+LabelProject, "--format", psFormat))
	if err != nil {
		return nil, fmt.Errorf("dockerx: list the compose containers: %w", err)
	}
	byProject := map[string]*Stack{}
	for line := range strings.Lines(string(res.Stdout)) {
		var r psRow
		if json.Unmarshal([]byte(line), &r) != nil || r.Project == "" {
			continue
		}
		s := byProject[r.Project]
		if s == nil {
			s = &Stack{Project: r.Project}
			byProject[r.Project] = s
		}
		ct := Container{ID: r.ID, Name: r.Name, State: r.State, Dir: r.Dir}
		for f := range strings.SplitSeq(r.Files, ",") {
			if f = strings.TrimSpace(f); f != "" {
				ct.Files = append(ct.Files, f)
			}
		}
		s.Containers = append(s.Containers, ct)
	}
	out := make([]Stack, 0, len(byProject))
	for _, s := range byProject {
		slices.SortFunc(s.Containers, func(a, b Container) int { return strings.Compare(a.Name, b.Name) })
		s.Dir = stackDir(s.Containers)
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b Stack) int { return strings.Compare(a.Project, b.Project) })
	return out, nil
}

// stackDir is the working directory of the first of cs that names one, else
// the folder of the first compose file one names; "" for neither.
func stackDir(cs []Container) string {
	for _, c := range cs {
		if c.Dir != "" {
			return c.Dir
		}
	}
	for _, c := range cs {
		if len(c.Files) > 0 {
			return filepath.Dir(c.Files[0])
		}
	}
	return ""
}

// Down ends project s.Project: `docker compose -p <project> down --volumes
// --remove-orphans --timeout 10`, run from / so that compose reads no
// compose file (it finds the project's containers, networks and volumes by
// their labels), on the socket it checked. A name compose would never make
// is refused, and a daemon that does not answer is ErrNotRunning; neither
// runs a command.
func (c *Client) Down(ctx context.Context, s Stack) error {
	if !projectRe.MatchString(s.Project) {
		return fmt.Errorf("dockerx: %q is no compose project name", s.Project)
	}
	sock, err := c.live(ctx)
	if err != nil {
		return err
	}
	down := cmd(sock, "docker compose down "+s.Project, downTimeout,
		"compose", "-p", s.Project, "down", "--volumes", "--remove-orphans", "--timeout", stopWait)
	down.Dir, down.Mutates = "/", true
	if _, err := c.run.Run(ctx, down); err != nil {
		return fmt.Errorf("dockerx: end the compose project %s: %w", s.Project, err)
	}
	return nil
}

// Endpoint is the unix socket the docker CLI talks to, picked as the CLI
// picks it: DOCKER_HOST; else the context that DOCKER_CONTEXT, or else the
// currentContext of config.json (in DOCKER_CONFIG, else <home>/.docker),
// names, whose endpoint its contexts/meta/<sha256 of the name>/meta.json
// holds; else the default context's /var/run/docker.sock. A host that is no
// unix socket, or a context that cannot be read, is an error.
func Endpoint(getenv func(string) string, home string) (string, error) {
	if host := getenv("DOCKER_HOST"); host != "" {
		return unixPath(host)
	}
	dir := getenv("DOCKER_CONFIG")
	if dir == "" {
		dir = filepath.Join(home, ".docker")
	}
	name := getenv("DOCKER_CONTEXT")
	if name == "" {
		var cfg struct {
			CurrentContext string `json:"currentContext"`
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
			_ = json.Unmarshal(raw, &cfg) // a config that does not parse names no context: the CLI's default
		}
		name = cfg.CurrentContext
	}
	if name == "" || name == "default" {
		return defaultSocket, nil
	}
	sum := sha256.Sum256([]byte(name))
	raw, err := os.ReadFile(filepath.Join(dir, "contexts", "meta", hex.EncodeToString(sum[:]), "meta.json"))
	if err != nil {
		return "", fmt.Errorf("docker context %s: %w", name, err)
	}
	var meta struct {
		Endpoints struct {
			Docker struct {
				Host string `json:"Host"`
			} `json:"docker"`
		} `json:"Endpoints"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", fmt.Errorf("docker context %s: %w", name, err)
	}
	return unixPath(meta.Endpoints.Docker.Host)
}

// unixPath is the path of a unix:// host; any other host is an error.
func unixPath(host string) (string, error) {
	path, ok := strings.CutPrefix(host, "unix://")
	if !ok || !filepath.IsAbs(path) {
		return "", fmt.Errorf("the docker host %q is no local unix socket", host)
	}
	return filepath.Clean(path), nil
}

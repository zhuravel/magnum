package dockerx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
)

// fakeClient is a Client whose socket is sock and answers when up, with the
// docker commands answered by run.
func fakeClient(run *execx.Fake, sock string, up bool) *Client {
	c := New(run)
	c.endpoint = func() (string, error) { return sock, nil }
	c.dial = func(_ context.Context, path string) error {
		if !up || path != sock {
			return syscall.ECONNREFUSED
		}
		return nil
	}
	return c
}

// psLine is one container as the list's `docker ps --format` prints it.
func psLine(id, name, state, project, dir, files string) string {
	return `{"id":"` + id + `","name":"` + name + `","state":"` + state + `","project":"` + project + `","dir":"` + dir + `","files":"` + files + `"}`
}

// The list reads every container compose labelled, running or not, from the
// socket it checked (DOCKER_HOST, no context), and groups them by project,
// each with its containers sorted by name and the working directory of the
// first.
func TestStacksGroupsTheComposeContainersByProjectFromTheCheckedSocket(t *testing.T) {
	out := strings.Join([]string{
		psLine("c3", "shop-e2e-redis-1", "running", "shop-e2e", "/Volumes/Work/.ms/r/abcdefgh/shop", "/Volumes/Work/.ms/r/abcdefgh/shop/compose.yml"),
		psLine("c1", "shop-e2e-app-1", "running", "shop-e2e", "/Volumes/Work/.ms/r/abcdefgh/shop", "/Volumes/Work/.ms/r/abcdefgh/shop/compose.yml"),
		psLine("c2", "shop-e2e-db-1", "exited", "shop-e2e", "/Volumes/Work/.ms/r/abcdefgh/shop", "/Volumes/Work/.ms/r/abcdefgh/shop/compose.yml"),
		psLine("c9", "mine-web-1", "running", "mine", "/Users/alice/mine", "/Users/alice/mine/a.yml,/Users/alice/mine/b.yml"),
		"not json",
		"",
	}, "\n")
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"docker", "ps"}, Result: execx.Result{Stdout: []byte(out)}}}}
	stacks, err := fakeClient(run, "/Users/alice/.orbstack/run/docker.sock", true).Stacks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(stacks) != 2 || stacks[0].Project != "mine" || stacks[1].Project != "shop-e2e" {
		t.Fatalf("stacks = %+v, want mine and shop-e2e, by name", stacks)
	}
	a := stacks[1]
	if got := a.Names(); !slices.Equal(got, []string{"shop-e2e-app-1", "shop-e2e-db-1", "shop-e2e-redis-1"}) {
		t.Fatalf("containers = %v", got)
	}
	if a.Dir != "/Volumes/Work/.ms/r/abcdefgh/shop" || a.Running() != 2 {
		t.Fatalf("stack = %+v (running %d), want its dir and 2 running", a, a.Running())
	}
	if got := stacks[0].Containers[0].Files; !slices.Equal(got, []string{"/Users/alice/mine/a.yml", "/Users/alice/mine/b.yml"}) {
		t.Fatalf("config files = %v", got)
	}
	calls := run.CallsWithPrefix("docker")
	if len(calls) != 1 {
		t.Fatalf("%d docker commands, want 1", len(calls))
	}
	c := calls[0]
	if c.Env["DOCKER_HOST"] != "unix:///Users/alice/.orbstack/run/docker.sock" || !slices.Contains(c.Unset, "DOCKER_CONTEXT") || c.Timeout <= 0 || c.Mutates {
		t.Fatalf("list command = %+v, want the checked socket, no context, a timeout and no mutation", c)
	}
	if !slices.Contains(c.Args, "-a") || !slices.Contains(c.Args, "label="+LabelProject) {
		t.Fatalf("list args = %v, want every container compose labelled", c.Args)
	}
}

// A daemon that does not answer on its socket (Docker Desktop or OrbStack
// stopped, no Docker at all) runs no docker command: neither the list nor a
// down, so magnum never wakes a stopped Docker VM.
func TestNoDockerCommandRunsWhenTheSocketDoesNotAnswer(t *testing.T) {
	run := &execx.Fake{}
	c := fakeClient(run, "/Users/alice/.docker/run/docker.sock", false)
	if _, err := c.Stacks(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Stacks: %v, want ErrNotRunning", err)
	}
	if err := c.Down(context.Background(), Stack{Project: "shop-e2e"}); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Down: %v, want ErrNotRunning", err)
	}
	c.endpoint = func() (string, error) { return "", errors.New("DOCKER_HOST is tcp://10.0.0.5:2376, no unix socket") }
	if _, err := c.Stacks(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Stacks on a remote host: %v, want ErrNotRunning", err)
	}
	if len(run.Calls) != 0 {
		t.Fatalf("ran %v, want nothing", run.Calls)
	}
}

// The socket check connects to the socket: a listener answers; a socket file
// left by a daemon that stopped, and a path with nothing at it, do not.
func TestTheSocketCheckConnectsToTheUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "dx") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's 104 bytes on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := dialUnix(ctx, sock); err != nil {
		t.Fatalf("a listening socket: %v", err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("the stale socket file is gone: %v", err)
	}
	if err := dialUnix(ctx, sock); err == nil {
		t.Fatal("a socket nothing listens on answered")
	}
	if err := dialUnix(ctx, filepath.Join(dir, "none.sock")); err == nil {
		t.Fatal("a missing socket answered")
	}
}

// The endpoint is the one the docker CLI picks: DOCKER_HOST, else the
// context DOCKER_CONTEXT or config.json's currentContext names (its
// meta.json under the sha256 of its name, in DOCKER_CONFIG or ~/.docker),
// else the default socket; a host that is no unix socket is an error.
func TestTheEndpointIsTheOneTheDockerCLIPicks(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".docker")
	writeContext := func(dir, name, host string) {
		t.Helper()
		sum := sha256.Sum256([]byte(name))
		meta := filepath.Join(dir, "contexts", "meta", hex.EncodeToString(sum[:]))
		if err := os.MkdirAll(meta, 0o700); err != nil {
			t.Fatal(err)
		}
		body := `{"Name":"` + name + `","Endpoints":{"docker":{"Host":"` + host + `"}}}`
		if err := os.WriteFile(filepath.Join(meta, "meta.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeContext(cfgDir, "orbstack", "unix://"+home+"/.orbstack/run/docker.sock")
	writeContext(cfgDir, "remote", "ssh://alice@example.com")
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(`{"auths":{},"currentContext":"orbstack"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(home, "other")
	writeContext(other, "desktop", "unix://"+home+"/.docker/run/docker.sock")
	if err := os.WriteFile(filepath.Join(other, "config.json"), []byte(`{"currentContext":"desktop"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		env  map[string]string
		home string
		want string
		bad  bool
	}{
		{name: "DOCKER_HOST", env: map[string]string{"DOCKER_HOST": "unix:///run/user/1000/docker.sock", "DOCKER_CONTEXT": "orbstack"}, home: home, want: "/run/user/1000/docker.sock"},
		{name: "a tcp DOCKER_HOST", env: map[string]string{"DOCKER_HOST": "tcp://10.0.0.5:2376"}, home: home, bad: true},
		{name: "DOCKER_CONTEXT", env: map[string]string{"DOCKER_CONTEXT": "orbstack"}, home: home, want: home + "/.orbstack/run/docker.sock"},
		{name: "an ssh context", env: map[string]string{"DOCKER_CONTEXT": "remote"}, home: home, bad: true},
		{name: "config.json's current context", home: home, want: home + "/.orbstack/run/docker.sock"},
		{name: "DOCKER_CONFIG", env: map[string]string{"DOCKER_CONFIG": other}, home: home, want: home + "/.docker/run/docker.sock"},
		{name: "the default context", env: map[string]string{"DOCKER_CONTEXT": "default"}, home: home, want: "/var/run/docker.sock"},
		{name: "no config", home: t.TempDir(), want: "/var/run/docker.sock"},
		{name: "a context with no meta.json", env: map[string]string{"DOCKER_CONTEXT": "gone"}, home: home, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Endpoint(func(k string) string { return tc.env[k] }, tc.home)
			switch {
			case tc.bad && err == nil:
				t.Fatalf("Endpoint = %q, want an error", got)
			case !tc.bad && (err != nil || got != tc.want):
				t.Fatalf("Endpoint = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// A down ends the project by its name alone, with its volumes and orphans,
// from / (no compose file of the folder, nor COMPOSE_FILE, is read), on
// the checked socket, as a mutating command with a timeout.
func TestDownEndsTheProjectByNameWithItsVolumesFromOutsideItsFolder(t *testing.T) {
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"docker", "compose"}}}}
	c := fakeClient(run, "/var/run/docker.sock", true)
	if err := c.Down(context.Background(), Stack{Project: "shop-e2e", Dir: "/Volumes/Work/.ms/r/abcdefgh/shop"}); err != nil {
		t.Fatal(err)
	}
	calls := run.CallsWithPrefix("docker", "compose")
	if len(calls) != 1 {
		t.Fatalf("%d compose commands, want 1", len(calls))
	}
	got := calls[0]
	want := []string{"compose", "-p", "shop-e2e", "down", "--volumes", "--remove-orphans", "--timeout", "10"}
	if !slices.Equal(got.Args, want) || got.Dir != "/" || !got.Mutates || got.Timeout <= 0 ||
		got.Env["DOCKER_HOST"] != "unix:///var/run/docker.sock" || !slices.Contains(got.Unset, "COMPOSE_FILE") {
		t.Fatalf("down = %+v, want %v from / on the checked socket", got, want)
	}
}

// A project name compose would never make (one that reads as a flag, a path)
// is refused before any command runs.
func TestDownRefusesAProjectNameComposeWouldNeverMake(t *testing.T) {
	run := &execx.Fake{}
	c := fakeClient(run, "/var/run/docker.sock", true)
	for _, name := range []string{"", "-v", "--file=/etc/x", "a/b", "Upper"} {
		if err := c.Down(context.Background(), Stack{Project: name}); err == nil {
			t.Fatalf("Down(%q) ran", name)
		}
	}
	if len(run.Calls) != 0 {
		t.Fatalf("ran %v, want nothing", run.Calls)
	}
}

// A stack is within a folder only when every container's working directory
// or one of its compose files is in it: a sibling whose name only starts
// the same is not, and one container outside keeps the whole stack out.
func TestAStackIsWithinAFolderOnlyWhenEveryContainerIsInIt(t *testing.T) {
	in := Container{Name: "a-app-1", Dir: "/v/.ms/r/abcdefgh/shop"}
	byFile := Container{Name: "a-db-1", Dir: "/Users/alice", Files: []string{"/v/.ms/r/abcdefgh/compose.yml"}}
	sibling := Container{Name: "a-redis-1", Dir: "/v/.ms/r/abcdefghij/shop"}
	for _, tc := range []struct {
		name string
		s    Stack
		want bool
	}{
		{"the working directory", Stack{Containers: []Container{in}}, true},
		{"a compose file", Stack{Containers: []Container{byFile}}, true},
		{"both", Stack{Containers: []Container{in, byFile}}, true},
		{"a sibling folder", Stack{Containers: []Container{sibling}}, false},
		{"one container outside", Stack{Containers: []Container{in, sibling}}, false},
		{"no container", Stack{}, false},
		{"the folder itself", Stack{Containers: []Container{{Dir: "/v/.ms/r/abcdefgh"}}}, true},
	} {
		if got := tc.s.Within("/v/.ms/r/abcdefgh"); got != tc.want {
			t.Errorf("%s: Within = %v, want %v", tc.name, got, tc.want)
		}
	}
}

package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
)

// A gh identity with gh_config_dir is checked in its own dir; when every
// gh identity has one, gh's default login (empty on a server) is not
// checked at all.
func TestDoctorChecksAGhIdentityInItsOwnDir(t *testing.T) {
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "self-acme", Kind: "gh", Login: "alice", GHConfigDir: "/gh/acme"},
		{Name: "self-other", Kind: "gh", Login: "alice", GHConfigDir: "/gh/other"}}
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api", "user"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if c.Env["GH_CONFIG_DIR"] == "/gh/acme" && c.Env["GH_TOKEN"] == "" {
			return execx.Result{Stdout: []byte("alice\n")}, nil
		}
		return execx.Result{Stdout: []byte("bob\n")}, nil
	}}}}
	m := doctorByName(doctorGH(context.Background(), doctorDeps{Config: cfg, Run: f}))
	if c := m["gh self-acme"]; c.Status != doctorPass || !strings.Contains(c.Detail, "alice in /gh/acme") {
		t.Errorf("gh self-acme = %+v", c)
	}
	if c := m["gh self-other"]; c.Status != doctorFail || !strings.Contains(c.Detail, "logged in as bob in /gh/other") ||
		!strings.Contains(c.Fix, "GH_CONFIG_DIR=/gh/other gh auth login") {
		t.Errorf("gh self-other = %+v", c)
	}
	if _, ok := m["gh"]; ok || len(f.Calls) != 2 {
		t.Errorf("checks %v, calls %d: want gh's default login unchecked", m, len(f.Calls))
	}
}

// A former identity is never checked: doctor passes it with what it is for,
// `magnum identities` lists it as former, and `identities check --name` on
// it checks nothing.
func TestAFormerIdentityIsNeverCheckedAndSaysSo(t *testing.T) {
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "old-app", Kind: "app", Login: "old-app[bot]", Former: true}}
	m := doctorByName(doctorIdentities(context.Background(), doctorDeps{Config: cfg}))
	if c := m["identity old-app"]; c.Status != doctorPass || !strings.Contains(c.Detail, "former: declared for the reviews its login posted") {
		t.Errorf("identity old-app = %+v", c)
	}
	f := newInspFixture(t)
	st := f.store()
	if code := identitiesList(context.Background(), f.Ctx, st, cfg); code != 0 {
		t.Fatalf("list code %d err %s", code, f.Err.String())
	}
	if out := f.Out.String(); !strings.Contains(out, "former (never checked)") || strings.Contains(out, "never (run") {
		t.Errorf("list:\n%s", out)
	}
}

// The login the fix of a gh_config_dir check asks for keeps the token in
// that dir's hosts.yml: on macOS gh keeps keyring tokens per host and user,
// not per config dir, so a login without --insecure-storage could replace
// the default login's keychain token.
func TestDoctorGHDirFixLogsInWithInsecureStorage(t *testing.T) {
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "self-other", Kind: "gh", Login: "alice", GHConfigDir: "/gh/other"}}
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api", "user"}, Result: execx.Result{Stdout: []byte("bob\n")}}}}
	c := doctorByName(doctorGH(context.Background(), doctorDeps{Config: cfg, Run: f}))["gh self-other"]
	want := "GH_CONFIG_DIR=/gh/other gh auth login --hostname github.com --with-token --insecure-storage"
	if c.Status != doctorFail || !strings.Contains(c.Fix, want) || !strings.Contains(c.Fix, "alice") {
		t.Errorf("fix = %q, want it to contain %q", c.Fix, want)
	}
}

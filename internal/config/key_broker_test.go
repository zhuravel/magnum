package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// brokerApp is an App identity whose tokens the key broker mints: its
// socket instead of a key, narrowed as the broker requires.
func brokerApp(name string) Identity {
	return Identity{Name: name, Kind: "app", Login: name + "[bot]", AppID: 7, InstallationID: 8, ClientID: "Iv1.kb",
		KeyBroker: "/run/magnum-keys/keys.sock", TokenRepositories: []string{"example-repo"},
		TokenPermissions: map[string]string{"contents": "read", "pull_requests": "write"}}
}

// An App whose key the key broker holds names the broker's socket instead
// of a key: it loads with no private_key_file or private_key_env, and keeps
// its socket path as written.
func TestAKeyBrokerAppNeedsNoKeyOfItsOwn(t *testing.T) {
	cfg := validPipelineConfig()
	cfg.Identities = append(cfg.Identities, brokerApp("kb"))
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	if got := cfg.IdentityByName("kb").KeyBroker; got != "/run/magnum-keys/keys.sock" {
		t.Errorf("key_broker = %q", got)
	}
}

// key_broker is a key source of its own: an App names it or a key, never
// both; it is an absolute socket path; the broker refuses a mint that is
// not narrowed, so it needs token_repositories and token_permissions; it
// never mints Workflows, administration, secrets or an organization
// permission, so token_permissions names none of them; and it is for an
// App, neither your own gh login nor a former App.
func TestAKeyBrokerAppIsCheckedAsTheBrokerRequires(t *testing.T) {
	for name, tc := range map[string]struct {
		id   Identity
		want []string
	}{
		"and a key file": {func() Identity { i := brokerApp("kb"); i.PrivateKeyFile = "/k.pem"; return i }(),
			[]string{"identity kb: an App names one source of its key: key_broker, or private_key_file (or private_key_env), not both"}},
		"and a key env": {func() Identity { i := brokerApp("kb"); i.PrivateKeyEnv = "KB_KEY"; return i }(),
			[]string{"identity kb: an App names one source of its key"}},
		"a relative socket": {func() Identity { i := brokerApp("kb"); i.KeyBroker = "keys.sock"; return i }(),
			[]string{"identity kb: key_broker must be an absolute socket path: keys.sock"}},
		"no repositories": {func() Identity { i := brokerApp("kb"); i.TokenRepositories = nil; return i }(),
			[]string{"identity kb: key_broker needs token_repositories and token_permissions: the key broker refuses a mint that does not narrow both"}},
		"no permissions": {func() Identity { i := brokerApp("kb"); i.TokenPermissions = nil; return i }(),
			[]string{"identity kb: key_broker needs token_repositories and token_permissions"}},
		"workflows": {func() Identity { i := brokerApp("kb"); i.TokenPermissions["workflows"] = "write"; return i }(),
			[]string{"identity kb: token_permissions workflows: the key broker never mints it (workflows, administration, secrets, organization_*)"}},
		"an organization permission": {func() Identity {
			i := brokerApp("kb")
			i.TokenPermissions["organization_projects"] = "read"
			return i
		}(), []string{"token_permissions organization_projects: the key broker never mints it"}},
		"administration": {func() Identity { i := brokerApp("kb"); i.TokenPermissions["administration"] = "read"; return i }(),
			[]string{"token_permissions administration: the key broker never mints it"}},
		"a permission outside the broker's allowlist": {func() Identity { i := brokerApp("kb"); i.TokenPermissions["packages"] = "read"; return i }(),
			[]string{"identity kb: token_permissions packages: the key broker mints only actions, checks, contents, deployments, issues, " +
				"members, metadata, pull_requests and statuses"}},
		"a level above the broker's allowlist": {func() Identity { i := brokerApp("kb"); i.TokenPermissions["statuses"] = "write"; return i }(),
			[]string{`identity kb: token_permissions statuses = "write": the key broker mints it at read at most`}},
		"a gh login": {Identity{Name: "kb", Kind: "gh", Login: "kb", KeyBroker: "/run/magnum-keys/keys.sock"},
			[]string{"identity kb: key_broker is for kind app (magnum mints no token for your own gh login)"}},
		"a former App": {func() Identity { i := formerApp("kb"); i.KeyBroker = "/run/magnum-keys/keys.sock"; return i }(),
			[]string{"identity kb: a former identity is never minted or polled: it takes only name, kind and login, not key_broker"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validPipelineConfig()
			cfg.Identities = append(cfg.Identities, tc.id)
			cfg.Normalize()
			wantError(t, cfg.Validate(), tc.want...)
		})
	}
}

// key_broker's ~ is your home, as every path of the config's; a path
// relative to the config's directory is no socket path and stays refused.
func TestAKeyBrokerSocketExpandsTilde(t *testing.T) {
	cfg, _, err := loadUser(t, `
[[identity]]
name = "kb"
kind = "app"
login = "kb[bot]"
app_id = 7
installation_id = 8
client_id = "Iv1.kb"
key_broker = "~/keys.sock"
token_repositories = ["example-repo"]
token_permissions = { contents = "read", pull_requests = "write" }
[[watch]]
owner = "example"
include = ["*"]
identity = "kb"
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.IdentityByName("kb").KeyBroker; !filepath.IsAbs(got) || !strings.HasSuffix(got, "/keys.sock") {
		t.Errorf("key_broker = %q, want ~ expanded to an absolute path", got)
	}
}

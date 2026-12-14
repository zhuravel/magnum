package cli

import (
	"log/slog"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
)

// The factory daemon's fetches ([github] fetch_as_poll) go as each
// repository's poll identity, made as a fixer pane's env: a gh identity in
// its own gh_config_dir; an owner no watch names, and a former identity,
// fetch as before.
func TestTheFactoryFetchesAsTheOwnersPollIdentity(t *testing.T) {
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "self", Kind: "gh", Login: "alice", GHConfigDir: "/state/gh-self/talkable"},
		{Name: "old-app", Kind: "app", Login: "old-app[bot]", Former: true}}
	cfg.Watches = []config.Watch{{Owner: "talkable", Identity: "self"}, {Owner: "old", Identity: "old-app"}}
	ids := newFixerIdentities(cfg, paths.Layout{Home: t.TempDir()}, &execx.Fake{}, slog.New(slog.DiscardHandler))
	env, ok, err := ids.fetchAs(t.Context(), "talkable", "some-gem")
	if err != nil || !ok || env["GH_CONFIG_DIR"] != "/state/gh-self/talkable" || env["GH_TOKEN"] != "" {
		t.Fatalf("fetchAs(talkable) = %v, %v, %v; want the identity's own dir", env, ok, err)
	}
	for _, owner := range []string{"stranger", "old"} {
		if env, ok, err := ids.fetchAs(t.Context(), owner, "repo"); ok || err != nil || env != nil {
			t.Errorf("fetchAs(%s) = %v, %v, %v; want no identity", owner, env, ok, err)
		}
	}
}

package evalrun

import (
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
)

// A local round, and the factory's PR open, run as the watch's gh
// identity; for a watch that posts and polls as an App, as your own
// account for that watch: its auto_approve_as, the owner's gh identity
// where each owner has one of its own (gh_config_dir), never the first gh
// identity of the config, whose token may be another owner's. Without a
// gh identity tied to the owner, gh's default login (a gh identity without
// gh_config_dir), else a ConfigError that says to name yours.
func TestALocalRoundRunsAsTheOwnersGhIdentity(t *testing.T) {
	cfg := &config.Config{Identities: []config.Identity{
		{Name: "self-acme", Kind: "gh", Login: "alice", GHConfigDir: "/gh/acme"},
		{Name: "self-other", Kind: "gh", Login: "alice", GHConfigDir: "/gh/other"},
		{Name: "other-app", Kind: "app", Login: "other-app[bot]"},
	}}
	for name, tc := range map[string]struct {
		w    config.Watch
		want string
	}{
		"a gh identity posts":          {config.Watch{Owner: "other", Identity: "self-other"}, "self-other"},
		"an App posts and polls":       {config.Watch{Owner: "other", Identity: "other-app", PollIdentity: "other-app", AutoApproveAs: "self-other"}, "self-other"},
		"an App posts, a gh one polls": {config.Watch{Owner: "other", Identity: "other-app", PollIdentity: "self-other"}, "self-other"},
	} {
		got, err := LocalIdentity(cfg, &tc.w)
		if err != nil || got != tc.want {
			t.Errorf("%s: LocalIdentity = %q, %v; want %q", name, got, err, tc.want)
		}
	}
	for name, w := range map[string]config.Watch{
		"no gh identity of the watch": {Owner: "other", Identity: "other-app", PollIdentity: "other-app"},
		"no watch":                    {},
	} {
		got, err := LocalIdentity(cfg, &w)
		if ce, ok := errors.AsType[*ConfigError](err); !ok || got != "" || ce.Key != "watch "+w.Owner+": auto_approve_as" {
			t.Errorf("%s: LocalIdentity = %q, %v; want a ConfigError on the watch's auto_approve_as, never another owner's dir", name, got, err)
		}
	}
	withDefault := *cfg
	withDefault.Identities = append([]config.Identity{}, cfg.Identities...)
	withDefault.Identities = append(withDefault.Identities, config.Identity{Name: "me", Kind: "gh", Login: "alice"})
	if got, err := LocalIdentity(&withDefault, &config.Watch{Owner: "other", Identity: "other-app", PollIdentity: "other-app"}); err != nil || got != "me" {
		t.Errorf("LocalIdentity with gh's default login declared = %q, %v; want me", got, err)
	}
	_, err := LocalIdentity(&config.Config{}, &config.Watch{})
	if _, ok := errors.AsType[*ConfigError](err); !ok {
		t.Errorf("LocalIdentity without a gh identity = %v, want a ConfigError", err)
	}
}

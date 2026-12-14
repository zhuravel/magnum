package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
)

// doctor warns when a watch polls as an App and no gh identity is declared
// to stand for the operator (config.OperatorIdentity): review requests to
// his login start no round and his own PRs do not count as his. A gh poll
// identity, or a gh identity beside the App, warns nothing.
func TestDoctorWarnsWhenAnAppPollerLeavesNoOperatorLogin(t *testing.T) {
	const name = "identity of watch talkable"
	for _, tc := range []struct {
		name  string
		mod   func(cfg *config.Config)
		warns bool
	}{
		{"a gh poll identity", func(*config.Config) {}, false},
		{"an App polls, a gh identity is declared", func(cfg *config.Config) {
			cfg.Watches[0].PollIdentity = "talkable-app"
		}, false},
		{"an App polls, no gh identity is declared", func(cfg *config.Config) {
			cfg.Watches = cfg.Watches[:1]
			cfg.Watches[0].PollIdentity = "talkable-app"
			cfg.Identities = slices.DeleteFunc(cfg.Identities, func(id config.Identity) bool { return id.Kind == "gh" })
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d, _, _ := doctorFixture(t)
			cfg := *d.Config
			cfg.Watches = slices.Clone(cfg.Watches)
			cfg.Identities = slices.Clone(cfg.Identities)
			tc.mod(&cfg)
			d.Config = &cfg
			c, ok := doctorByName(doctorIdentities(context.Background(), d))[name]
			if !tc.warns {
				if ok {
					t.Fatalf("%s = %+v, want no such check", name, c)
				}
				return
			}
			if !ok || c.Status != doctorWarn ||
				!strings.Contains(c.Detail, "watch talkable polls as the App talkable-app and no gh identity is declared") ||
				!strings.Contains(c.Detail, "review requests to your login start no round") ||
				!strings.Contains(c.Fix, `kind = "gh"`) {
				t.Fatalf("%s = %+v (found %v)", name, c, ok)
			}
		})
	}
}

// On a server whose gh identities each hold another owner's gh_config_dir,
// doctor warns of an App-polled watch no gh identity is tied to: its login
// is known, but its local round, the factory's PR open and fix --decide
// have no token of yours for the owner. Naming yours as auto_approve_as
// clears it.
func TestDoctorWarnsWhenNoGhIdentityIsTiedToAnAppPolledOwner(t *testing.T) {
	const name = "identity of watch talkable"
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Watches = slices.Clone(cfg.Watches[:1])
	cfg.Watches[0].PollIdentity = "talkable-app"
	cfg.Identities = slices.DeleteFunc(slices.Clone(cfg.Identities), func(id config.Identity) bool { return id.Kind == "gh" })
	cfg.Identities = append(cfg.Identities, config.Identity{Name: "self-other", Kind: "gh", Login: "zhuravel", GHConfigDir: "/gh/other"})
	d.Config = &cfg
	c, ok := doctorByName(doctorIdentities(context.Background(), d))[name]
	if !ok || c.Status != doctorWarn || !strings.Contains(c.Detail, "no gh identity is tied to talkable") ||
		strings.Contains(c.Detail, "review requests to your login start no round") || !strings.Contains(c.Fix, "auto_approve_as") {
		t.Fatalf("%s = %+v (found %v), want the untied owner's warning", name, c, ok)
	}
	cfg.Identities = append(cfg.Identities, config.Identity{Name: "self-talkable", Kind: "gh", Login: "zhuravel", GHConfigDir: "/gh/talkable"})
	cfg.Watches[0].AutoApproveAs = "self-talkable"
	if c, ok := doctorByName(doctorIdentities(context.Background(), d))[name]; ok {
		t.Fatalf("%s = %+v with talkable's gh identity named, want no such check", name, c)
	}
}

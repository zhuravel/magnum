package app

import (
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/paths"
)

// An App identity with key_broker asks the broker from the daemons' units
// the config names ([daemon] and [factory] systemd_unit), so a daemon
// under a unit of another name still gets its tokens; unset, the defaults.
func TestAnAppOfTheKeyBrokerAllowsTheConfiguredUnits(t *testing.T) {
	id := config.Identity{Name: "talkable-app", Kind: "app", Login: "talkable[bot]", KeyBroker: "/run/magnum-keys/keys.sock"}
	for _, c := range []struct {
		name           string
		review, factor string
		want           []string
	}{
		{"configured", "example-review.service", "example-factory.service", []string{"example-review.service", "example-factory.service"}},
		{"defaults", "", "", []string{"magnum-review.service", "magnum-factory.service"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.Config{Identities: []config.Identity{id}}
			cfg.GitHub.Transport = "direct"
			cfg.Daemon.SystemdUnit, cfg.Factory.SystemdUnit = c.review, c.factor
			src, _ := NewIdentity(cfg, paths.Layout{Home: t.TempDir()}, &execx.Fake{}, id)
			a, ok := src.(*identity.App)
			if !ok || a.Broker() == nil {
				t.Fatalf("identity = %T, broker %v", src, ok)
			}
			if got := a.Broker().Units(); !slices.Equal(got, c.want) {
				t.Errorf("broker units = %v, want %v", got, c.want)
			}
		})
	}
}

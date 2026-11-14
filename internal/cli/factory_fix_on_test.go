package cli

import (
	"bytes"
	"log/slog"
	"os"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// This build starts the factory's fixer and leaves its ended turn for a
// settle that lands with the next build of the fix lane (T4a.2), while the
// fixer's pane pushes (`magnum push`) and replies (`magnum fix-reply`)
// inside its own turn. So it refuses [factory] fix = "on" (the reviewer's
// P2 on T4a.1): `magnum config`, which daemon-restart, install and factory
// install run with the build that will run, fails on it with words that
// say why, and a daemon that starts on it anyway (a crash restart by
// launchd) treats the key as off and says so in its log.
func TestThisBuildRefusesFixOnUntilTheSettleLands(t *testing.T) {
	storetest.Serial(t)
	f := newInspFixture(t)
	on := config.Defaults()
	on.Factory.Fix = config.FactoryFixOn
	c := &Context{Version: "test", Layout: f.Ctx.Layout, preset: on, Stdout: f.Out, Stderr: f.Err}
	if code := execute(c, []string{"config"}); code != 1 {
		t.Fatalf("magnum config with [factory] fix = \"on\": exit %d, want 1 (stderr %q)", code, f.Err.String())
	}
	actContains(t, f.Err.String(), `[factory] fix = "on" is refused by this build`, "settle", `set it to "off"`)

	home := t.TempDir()
	cfg := config.Defaults()
	cfg.Factory.Fix = config.FactoryFixOn
	dc := &Context{Version: "test", Layout: paths.Layout{Home: home}, Config: cfg, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	storetest.Seed(t, dc.Layout.FactoryAgentsDB())
	registrytest.Seed(t, dc.Layout.FactoryDB())
	d, err := buildFactoryDaemon(dc, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not build: %v", err)
	}
	defer d.Close()
	if dc.Config.Factory.Fixes() {
		t.Fatal("the factory daemon fixes PRs on a build that refuses [factory] fix = \"on\"")
	}
	b, err := os.ReadFile(dc.Layout.FactoryLog())
	if err != nil {
		t.Fatal(err)
	}
	actContains(t, string(b), `"level":"WARN"`, `refused by this build`, "treats it as off")
}

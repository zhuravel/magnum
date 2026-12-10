package cli

import (
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The CLI hands [github] bots to github's bot check (github.SetBots) as it
// loads the config, so every command, both daemons and the screens among
// them, counts the logins it lists as bots; a config that lists none
// clears the list.
func TestLoadingTheConfigSetsTheBotsItLists(t *testing.T) {
	storetest.Serial(t) // github's list is the package's own
	t.Cleanup(func() { github.SetBots(nil) })
	cfg := config.Defaults()
	cfg.GitHub.Bots = []string{"example-bot"}
	if err := (&Context{preset: cfg}).LoadConfig(); err != nil {
		t.Fatal(err)
	}
	if !github.IsBot("User", "example-bot") {
		t.Fatal("a login [github] bots lists is no bot after the config loaded")
	}
	if err := (&Context{preset: config.Defaults()}).LoadConfig(); err != nil {
		t.Fatal(err)
	}
	if github.IsBot("User", "example-bot") {
		t.Error("a config that lists no bot kept the earlier list")
	}
}

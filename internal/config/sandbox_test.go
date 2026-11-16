package config

import (
	"testing"

	"github.com/BurntSushi/toml"
)

// [[watch]] sandbox marks the switch day's trial watch alone (default
// false): SandboxFor is true for a repository that watch covers, and false
// for another watch's and for one no watch covers.
func TestTheSandboxMarkIsItsWatchsAlone(t *testing.T) {
	var cfg Config
	if _, err := toml.Decode(`
[[watch]]
owner = "zhuravel"
include = ["trial"]
sandbox = true

[[watch]]
owner = "example"
include = ["*"]
`, &cfg); err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]bool{"zhuravel/trial": true, "zhuravel/other": false, "example/shop": false, "talkable/talkable": false} {
		if got := cfg.SandboxFor(repo); got != want {
			t.Errorf("SandboxFor(%s) = %v, want %v", repo, got, want)
		}
	}
	if Defaults().SandboxFor("zhuravel/trial") {
		t.Error("the defaults mark a sandbox")
	}
}

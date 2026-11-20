package slots

import (
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/paths"
)

// The scratch sweep and doctor read the places the agents work in from the
// config: every pool slot up to its max and every watch's clone_root for
// the review daemon; every copy up to the last (the fix copies too) and the
// fix loop's checkouts for the factory.
func TestTheConfiguredCheckoutsAreEverySlotCloneRootAndCopy(t *testing.T) {
	cfg := &config.Config{
		Pools:   []config.Pool{{Repo: "example/shop", SlotPath: "/Volumes/Work/pools/shop{n}", Max: 2}},
		Watches: []config.Watch{{Owner: "example", CloneRoot: "/Volumes/Work/Projects"}, {Owner: "zhuravel", CloneRoot: "/Volumes/Work/Projects"}},
	}
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", Copies: "/Volumes/Work/copies/shop-{n}", MaxCopies: 1, FixCopies: 1}}
	want := []string{"/Volumes/Work/pools/shop1", "/Volumes/Work/pools/shop2", "/Volumes/Work/Projects"}
	if got := ReviewCheckouts(cfg); !slices.Equal(got, want) {
		t.Fatalf("ReviewCheckouts = %v, want %v", got, want)
	}
	l := paths.Layout{Home: "/Users/zhuravel/magnum"}
	want = []string{"/Volumes/Work/copies/shop-1", "/Volumes/Work/copies/shop-2", l.FactoryCheckouts()}
	if got := FactoryCheckouts(cfg, l); !slices.Equal(got, want) {
		t.Fatalf("FactoryCheckouts = %v, want %v", got, want)
	}
}

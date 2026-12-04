package config

import (
	"slices"
	"testing"
)

func TestTheReviewWorkPathsAreEachPoolsFirstSlotAndMainClone(t *testing.T) {
	c := Defaults()
	c.Pools = []Pool{
		{Repo: "example/shop", SlotPath: "/Volumes/Work/shop.review{n}", MainClone: "/Users/alice/Projects/shop"},
		{Repo: "example/blog", SlotPath: "/Users/alice/Projects/blog.review{n}"},
	}
	c.Factory.Repos = []FactoryRepo{{Repo: "example/shop", Copies: "/Volumes/T7/shop.factory{n}", MainClone: "/Volumes/T7/shop"}}
	want := []string{"/Volumes/Work/shop.review1", "/Users/alice/Projects/shop", "/Users/alice/Projects/blog.review1"}
	if got := c.ReviewWorkPaths(); !slices.Equal(got, want) {
		t.Fatalf("ReviewWorkPaths = %v, want %v", got, want)
	}
	if got, want := c.FactoryWorkPaths(), []string{"/Volumes/T7/shop.factory1", "/Volumes/T7/shop"}; !slices.Equal(got, want) {
		t.Fatalf("FactoryWorkPaths = %v, want %v", got, want)
	}
	var none *Config
	if got := none.ReviewWorkPaths(); got != nil {
		t.Fatalf("a nil config's paths = %v", got)
	}
}

// TestTheWorkPathsIncludeTheCloneRootsAndTheStagingMirrors: the review
// daemon also clones under each [[watch]]'s clone_root and keeps its base
// merges' mirrors in [staging] mirror_dir, and the factory clones a fix's
// copy under a watch's clone_root and reads the mirrors for its stagings,
// so a volume either is on is one macOS may ask magnum's access to.
func TestTheWorkPathsIncludeTheCloneRootsAndTheStagingMirrors(t *testing.T) {
	c := Defaults()
	c.Pools = []Pool{{Repo: "example/shop", SlotPath: "/Users/alice/Projects/shop.review{n}"}}
	c.Watches = []Watch{{Owner: "example", CloneRoot: "/Volumes/Work/clones"}, {Owner: "talkable", CloneRoot: "/Users/alice/Projects"}}
	c.Staging.MirrorDir = "/Volumes/Work/magnum-staging"
	want := []string{"/Users/alice/Projects/shop.review1", "/Volumes/Work/clones", "/Users/alice/Projects", "/Volumes/Work/magnum-staging"}
	if got := c.ReviewWorkPaths(); !slices.Equal(got, want) {
		t.Fatalf("ReviewWorkPaths = %v, want %v", got, want)
	}

	c.Factory.Repos = []FactoryRepo{{Repo: "example/shop", Copies: "/Users/alice/Projects/shop.factory{n}"}}
	want = []string{"/Users/alice/Projects/shop.factory1", "/Volumes/Work/clones", "/Users/alice/Projects"}
	if got := c.FactoryWorkPaths(); !slices.Equal(got, want) {
		t.Fatalf("FactoryWorkPaths without a staging env = %v, want %v", got, want)
	}
	c.Factory.Repos[0].Staging = []FactoryStaging{{Name: "void", Branch: "staging-void"}}
	want = append(want, "/Volumes/Work/magnum-staging")
	if got := c.FactoryWorkPaths(); !slices.Equal(got, want) {
		t.Fatalf("FactoryWorkPaths with a staging env = %v, want %v", got, want)
	}
}

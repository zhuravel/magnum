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

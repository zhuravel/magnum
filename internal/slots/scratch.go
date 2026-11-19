package slots

import (
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/paths"
)

// ReviewCheckouts are the places the review daemon's agents work in, as the
// config lays them out: every pool slot (1 to max, at its slot_path) and
// every watch's clone_root, under which its per-PR worktrees go. The scratch
// sweep takes their volumes' roots (agents.Manager.SweepScratch), and
// doctor checks which disk each is on.
func ReviewCheckouts(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, p := range cfg.Pools {
		for n := 1; n <= max(p.Max, p.Min, 1); n++ {
			add(p.Path(n))
		}
	}
	for _, w := range cfg.Watches {
		add(CloneRoot(w))
	}
	return out
}

// FactoryCheckouts are the places the factory's agents work in: every copy
// of a [[factory.repo]] (1 to its last, the fix copies included) and the
// fix loop's checkouts in the data directory (l.FactoryCheckouts).
func FactoryCheckouts(cfg *config.Config, l paths.Layout) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	for _, r := range cfg.Factory.Repos {
		p := r.Pool()
		for n := 1; n <= r.LastCopy(); n++ {
			if path := p.Path(n); path != "" && !slices.Contains(out, path) {
				out = append(out, path)
			}
		}
	}
	if l.Valid() {
		out = append(out, l.FactoryCheckouts())
	}
	return out
}

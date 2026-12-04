package config

import "slices"

// ReviewWorkPaths are the paths the review daemon's work opens: each
// [[pool]]'s first slot and its main clone, each [[watch]]'s clone_root
// (where it clones a repository it has no clone of) and [staging]
// mirror_dir (its base merges' mirrors), in the order they are configured
// ("" left out; nil for a nil config). Their volumes are what macOS asks
// magnum's access to (internal/stall).
func (c *Config) ReviewWorkPaths() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, p := range c.Pools {
		out = appendPaths(out, p.Path(1), p.MainClone)
	}
	out = c.appendCloneRoots(out)
	return appendPaths(out, c.Staging.MirrorDir)
}

// FactoryWorkPaths are the paths the factory daemon's work opens: each
// [[factory.repo]]'s first copy and its main clone, each [[watch]]'s
// clone_root (where a fix's claim clones a repository) and, when a
// repository has a staging env, [staging] mirror_dir, as ReviewWorkPaths.
func (c *Config) FactoryWorkPaths() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, r := range c.Factory.Repos {
		p := r.Pool()
		out = appendPaths(out, p.Path(1), p.MainClone)
	}
	out = c.appendCloneRoots(out)
	if slices.ContainsFunc(c.Factory.Repos, func(r FactoryRepo) bool { return len(r.Staging) > 0 }) {
		out = appendPaths(out, c.Staging.MirrorDir)
	}
	return out
}

// appendCloneRoots appends each watch's clone_root.
func (c *Config) appendCloneRoots(out []string) []string {
	for _, w := range c.Watches {
		out = appendPaths(out, w.CloneRoot)
	}
	return out
}

// appendPaths appends the paths that are set.
func appendPaths(out []string, paths ...string) []string {
	for _, p := range paths {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

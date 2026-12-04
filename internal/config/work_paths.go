package config

// ReviewWorkPaths are the paths the review daemon's work opens: each
// [[pool]]'s first slot and its main clone, in the order they are
// configured ("" left out; nil for a nil config). Their volumes are what
// macOS asks magnum's access to (internal/stall).
func (c *Config) ReviewWorkPaths() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, p := range c.Pools {
		out = appendPaths(out, p.Path(1), p.MainClone)
	}
	return out
}

// FactoryWorkPaths are the paths the factory daemon's work opens: each
// [[factory.repo]]'s first copy and its main clone, as ReviewWorkPaths.
func (c *Config) FactoryWorkPaths() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, r := range c.Factory.Repos {
		p := r.Pool()
		out = appendPaths(out, p.Path(1), p.MainClone)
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

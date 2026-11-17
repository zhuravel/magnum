package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/slots"
)

// cloneOf is where a watched repository's main clone is, as a round finds it
// (doctorClonePaths).
type cloneOf struct {
	repo  string // owner/name
	path  string
	root  string // the watch's clone_root; "" for a pool's main_clone
	found bool   // a clone whose origin is the repository, or a pool's main_clone
}

// doctorKnownRepos are the watched repositories magnum knows: the pools',
// the names in a watch's include (not a glob) and manual_repos, and the
// registry's, each only while a watch covers it.
func doctorKnownRepos(ctx context.Context, d doctorDeps) ([]string, error) {
	cfg := d.Config
	var cands []string
	for _, p := range cfg.Pools {
		cands = append(cands, p.Repo)
	}
	for _, w := range cfg.Watches {
		for _, n := range slices.Concat(w.Include, w.ManualRepos) {
			if !strings.ContainsAny(n, `*?[\`) {
				cands = append(cands, w.Owner+"/"+n)
			}
		}
	}
	var err error
	if d.Store != nil {
		var repos []string
		rs, lerr := d.Store.ListRepos(ctx)
		for _, r := range rs {
			repos = append(repos, r.FullName())
		}
		cands, err = append(cands, repos...), lerr
	}
	var out []string
	for _, full := range cands {
		if cfg.WatchFor(full) != nil && !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, full) }) {
			out = append(out, full)
		}
	}
	return out, err
}

// doctorClonePaths maps each watched repository magnum knows
// (doctorKnownRepos) to its main clone as a round finds it: a pool's
// main_clone, else the clone under the watch's clone_root whose origin is the
// repository, else the folder a clone goes into (slots.FindMainClone). One
// clone never serves two repositories, so it warns about two repositories
// that map to one clone path, with the fix: a clone_root per watch, or an
// exclude. It runs the per-PR clone step's own check (slots.CheckClone) on a
// folder that is there but is no clone of its repository, which a round of
// that repository would refuse, and warns in its words with its fix, so you
// see it before a round fails. A pool's main_clone is configured by hand and
// no round checks its origin, so neither does this; it only counts among the
// paths (its reachability is doctorClones').
func doctorClonePaths(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "clone paths"
	if d.Config == nil || d.Run == nil {
		return nil
	}
	repos, err := doctorKnownRepos(ctx, d)
	var out []doctorCheck
	if err != nil {
		out = append(out, doctorWarned(name, "could not list the registry's repositories: "+err.Error(),
			"run `magnum doctor` again; the clone paths below cover the configuration's repositories alone"))
	}
	if len(repos) == 0 {
		return out
	}
	git := gitx.New(d.Run)
	var clones []cloneOf
	for _, full := range repos {
		if p := d.Config.PoolFor(full); p != nil {
			clones = append(clones, cloneOf{repo: full, path: paths.Expand(p.MainClone), found: true})
			continue
		}
		w := d.Config.WatchFor(full)
		path, found, err := slots.FindMainClone(ctx, git, *w, full)
		if err != nil {
			out = append(out, doctorWarned("clone origin "+full, "could not find the clone of "+full+": "+err.Error(),
				"check clone_root "+inspTilde(slots.CloneRoot(*w))+" of watch "+w.Owner))
			continue
		}
		clones = append(clones, cloneOf{repo: full, path: path, root: slots.CloneRoot(*w), found: found})
	}
	groups := map[string][]cloneOf{}
	var keys []string
	for _, c := range clones {
		k := strings.ToLower(fsx.Canon(c.path)) // GitHub's names and macOS's disk ignore case
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], c)
	}
	warned := len(out)
	for _, k := range keys {
		if g := groups[k]; len(g) > 1 {
			out = append(out, doctorSharedClone(g))
		} else if c, ok := doctorRefusedClone(ctx, git, g[0]); ok {
			out = append(out, c)
		}
	}
	if len(out) == warned {
		out = append(out, doctorOK(name, fmt.Sprintf("every watched repository magnum knows (%d) maps to a clone path of its own", len(clones))))
	}
	return out
}

// doctorRefusedClone is the WARN for a folder at c's clone path that the
// clone step of a round of c.repo refuses (slots.CheckClone); ok is false
// when there is none (a clone of c.repo, a pool's main_clone, or no folder).
func doctorRefusedClone(ctx context.Context, git *gitx.Client, c cloneOf) (doctorCheck, bool) {
	if c.found || c.root == "" || !fsx.Exists(c.path) {
		return doctorCheck{}, false
	}
	err := slots.CheckClone(ctx, git, c.root, c.repo, c.path)
	if err == nil {
		return doctorCheck{}, false
	}
	what, fix := err.Error(), ""
	if r, ok := errors.AsType[*slots.CloneRefusal](err); ok {
		what, fix = r.What, r.Fix
	}
	return doctorWarned("clone origin "+c.repo, "a round of "+c.repo+" refuses its clone: "+what, fix), true
}

// doctorSharedClone is the WARN for repositories that map to one clone path.
func doctorSharedClone(g []cloneOf) doctorCheck {
	var names, roots, owners []string
	for _, c := range g {
		names = append(names, c.repo)
		r := "a [[pool]]'s main_clone"
		if c.root != "" {
			r = "clone_root " + inspTilde(c.root)
		}
		if !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
		if owner, _, _ := strings.Cut(c.repo, "/"); !slices.Contains(owners, owner) {
			owners = append(owners, owner)
		}
	}
	path := inspTilde(g[0].path)
	detail := fmt.Sprintf("%s map to one clone path, %s (%s), and one clone never serves two repositories: a round of each that is not its origin fails its setup",
		actJoinAnd(names), path, strings.Join(roots, ", "))
	fix := fmt.Sprintf("give one of the watches (%s) a clone_root of its own, or exclude one of the repositories in its [[watch]]",
		strings.Join(owners, ", "))
	return doctorWarned("clone path "+path, detail, fix)
}

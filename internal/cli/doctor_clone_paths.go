package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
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
// paths (its reachability is doctorClones'). Last come the repositories
// whose recorded main clone is not their worktrees' (doctorRecordedClones).
func doctorClonePaths(ctx context.Context, d doctorDeps) []doctorCheck {
	if d.Config == nil || d.Run == nil {
		return nil
	}
	out, clones := doctorMappedClones(ctx, d)
	return append(out, doctorRecordedClones(ctx, d, clones)...)
}

// doctorMappedClones are doctorClonePaths' checks of where each repository
// maps to, and the clones it mapped them to.
func doctorMappedClones(ctx context.Context, d doctorDeps) (out []doctorCheck, clones []cloneOf) {
	const name = "clone paths"
	repos, err := doctorKnownRepos(ctx, d)
	if err != nil {
		out = append(out, doctorWarned(name, "could not list the registry's repositories: "+err.Error(),
			"run `magnum doctor` again; the clone paths below cover the configuration's repositories alone"))
	}
	if len(repos) == 0 {
		return out, nil
	}
	git := gitx.New(d.Run)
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
	return out, clones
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

// doctorRecordedClones warns of each per-PR repository a watch covers whose
// recorded main clone (repos.clone_path, which the poll finds under the
// watch's clone_root) is not the main clone of its worktrees (its per-PR
// slots that are not removed), or that records none while it has
// worktrees: a round fetches a PR's head into its worktree's main clone,
// and a PR that holds no worktree is read in the recorded one (the gates'
// read of a head's links, a look at a PR without a slot), so there its
// head is missing, and with none recorded it has no clone to be read in.
// Four repositories recorded the folder of an older
// clone_root for five weeks, and nothing said so. The fix depends on what
// the poll does about it (doctorRecordedClone), which the clone mapped
// tells: the one doctorMappedClones found for the repository under its
// watch's clone_root, as the poll's discovery and the rounds find it.
// Nothing is said of a repository without worktrees, nor of a pool's, whose
// main clone is the config's.
func doctorRecordedClones(ctx context.Context, d doctorDeps, mapped []cloneOf) []doctorCheck {
	if d.Config == nil || d.Store == nil {
		return nil
	}
	repos, err := d.Store.ListRepos(ctx)
	if err != nil {
		return nil // doctorMappedClones said so
	}
	worktrees, err := d.Store.ListSlots(ctx, store.SlotFilter{Kind: store.SlotKindPerPR})
	if err != nil {
		return []doctorCheck{doctorWarned("recorded clones", "could not list the registry's slots: "+err.Error(), "run `magnum doctor` again")}
	}
	var out []doctorCheck
	for _, r := range repos {
		full := r.FullName()
		w := d.Config.WatchFor(full)
		if w == nil || d.Config.PoolFor(full) != nil || r.Mode != store.RepoModePerPR {
			continue
		}
		recorded := store.Deref(r.ClonePath)
		byMain := map[string][]store.Slot{} // a main clone that is not the recorded one -> its worktrees
		var mains []string
		for _, sl := range worktrees {
			if !strings.EqualFold(sl.RepoFullName, full) || sl.State == store.SlotRemoved || sl.MainClone == "" ||
				(recorded != "" && doctorSameFolder(sl.MainClone, recorded)) {
				continue
			}
			if _, ok := byMain[sl.MainClone]; !ok {
				mains = append(mains, sl.MainClone)
			}
			byMain[sl.MainClone] = append(byMain[sl.MainClone], sl)
		}
		found := "" // the clone of the repository that discovery finds under the watch's clone_root
		if i := slices.IndexFunc(mapped, func(c cloneOf) bool { return c.found && strings.EqualFold(c.repo, full) }); i >= 0 {
			found = mapped[i].path
		}
		for _, main := range mains {
			out = append(out, doctorRecordedClone(*w, full, recorded, main, found, byMain[main]))
		}
	}
	return out
}

// doctorRecordedClone is the WARN for repository full of watch w, whose
// recorded main clone ("" for none) is not main, the main clone of its
// worktrees of. found is the clone discovery finds under the watch's
// clone_root ("" for none, or when the doctor could not look there, which
// it said): the poll records that one, and a round makes a PR's worktree of
// it. The fix says what the review daemon does by itself and what is yours:
//
//   - The worktrees are of the found clone, and the poll does not keep the
//     recorded folder (none, no repository, or one outside the root): its
//     next poll records the found clone, and there is nothing to do.
//   - The worktrees are of the found clone, but the recorded folder is a
//     second repository under the root, which the poll keeps (engine's
//     clonePath). Removing the worktrees ends nothing: the next rounds make
//     theirs of the found clone again. The recorded folder is yours to move
//     out of the root or to remove, and the next poll then records the
//     found clone.
//   - The worktrees are of another clone (outside the root, or one under it
//     that discovery does not find, so the poll never records it): they are
//     yours to remove, and for a clone in another folder the clone_root is
//     yours to point there instead.
func doctorRecordedClone(w config.Watch, full, recorded, main, found string, of []store.Slot) doctorCheck {
	records, cost := "no main clone of "+full, "has no clone to be read in"
	if recorded != "" {
		records = inspTilde(paths.Expand(recorded)) + " as the main clone of " + full
		cost = "is read in the recorded clone, where no round fetches its head"
	}
	trees := "worktree " + of[0].Name + " is"
	if len(of) > 1 {
		trees = fmt.Sprintf("%d worktrees are", len(of))
	}
	detail := fmt.Sprintf("the registry records %s, but its %s of %s: a PR that holds no worktree %s", records, trees, inspTilde(main), cost)
	root := slots.CloneRoot(w)
	picked := found != "" && doctorSameFolder(main, found)
	kept := recorded != "" && gitx.IsRepo(paths.Expand(recorded)) && doctorUnder(paths.Expand(recorded), root)
	var fix string
	switch {
	case picked && !kept:
		fix = fmt.Sprintf("nothing to do while the review daemon runs (`magnum status`): its next poll of %s records %s, the clone under clone_root %s",
			full, inspTilde(main), inspTilde(root))
	case picked:
		fix = fmt.Sprintf("move %s out of clone_root %s, or remove it: the review daemon keeps a recorded repository under that root, and once the folder is gone its next poll of %s records %s, the clone it finds there",
			inspTilde(paths.Expand(recorded)), inspTilde(root), full, inspTilde(main))
	default:
		fix = fmt.Sprintf("remove the worktrees (`magnum cleanup --slot <name> --remove`): the next rounds make theirs of the clone found under clone_root %s of watch %s",
			inspTilde(root), w.Owner)
		if dir := filepath.Dir(filepath.Clean(main)); !doctorSameFolder(dir, root) {
			fix += "; to keep the worktrees' clone, set that clone_root to " + inspTilde(dir) + " instead"
		}
	}
	return doctorWarned("recorded clone "+full, detail, fix)
}

// doctorSameFolder reports whether a and b name one folder, as
// doctorMappedClones tells two repositories on one clone path: with
// symlinks resolved, in any letter case (GitHub's names and macOS's disk
// ignore case).
func doctorSameFolder(a, b string) bool {
	key := func(p string) string { return strings.ToLower(fsx.Canon(paths.Expand(p))) }
	return key(a) == key(b)
}

// doctorUnder reports whether dir is root or a folder below it, as written
// or with symlinks resolved ("" never is), in the letter case given: the
// engine's own test of a recorded clone under a clone_root (dirUnder), line
// for line. It answers what the poll does with the recorded clone, so it
// takes the poll's rule, not doctorSameFolder's any-case compare: to the
// poll a recorded folder spelled in another case is outside the root, and
// it records the clone it finds under the root in its place.
func doctorUnder(dir, root string) bool {
	if dir == "" || root == "" {
		return false
	}
	within := func(d, r string) bool {
		rel, err := filepath.Rel(r, d)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return within(filepath.Clean(dir), filepath.Clean(root)) || within(fsx.Canon(dir), fsx.Canon(root))
}

package staging

// A base merge's exact check (DECISIONS "git's own merge decides whether a
// review stands after a base merge"): the review daemon asks whether a
// push that merged the PR's base branch in (or rebased onto it) added
// anything beyond git's plain merge of the reviewed commit with the base
// commit the new head is built on. MergeCheck answers it in the
// repository's mirror, which every other reader of it shares: under its
// flock, after fetching the three commits the mirror lacks by their ids,
// with `git merge-tree --write-tree` (git finds the merge base) and, when
// that tree is not the head's, the head's tree against it as a diff. It
// writes nothing but objects into the mirror (merge-tree's trees and
// blobs, what its lazy fetches bring), and never waits on a clone: a
// repository without a mirror gets one cloned in the background, as a
// Refresh starts it, and the check fails until it is there.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/github"
)

// MergeQuery is what MergeCheck asks of a repository's mirror. Each is a
// full commit id.
type MergeQuery struct {
	// Reviewed is the commit the last review covered.
	Reviewed string
	// Base is the base branch's commit the new head is built on (the merge
	// base of the head and the base branch, which GitHub's comparison of
	// the two reports).
	Base string
	// Head is the new head.
	Head string
}

// MergeAnswer is git's answer to a MergeQuery.
type MergeAnswer struct {
	// Tree is `git merge-tree --write-tree` of Reviewed and Base, git
	// finding their merge base: the plain merge, with git's conflict
	// markers in each of Conflicts.
	Tree string
	// HeadTree is Head's tree.
	HeadTree string
	// Conflicts are the paths the merge could not merge, in git's order;
	// nil when it merged cleanly.
	Conflicts []string
	// Files are what Head's tree changes against Tree, as GitHub lists a
	// comparison's files: status (added, removed, modified, or changed for
	// a mode or type change), path, the new blob and the patch's hunks ("",
	// with no hunks, for a binary file or one with no line to show);
	// renames are a removal and an addition. Nil when the trees are the
	// same.
	Files []github.FileDelta
}

// Same reports whether the merge is clean and is the head's tree: the push
// added nothing beyond git's plain merge.
func (a MergeAnswer) Same() bool { return len(a.Conflicts) == 0 && a.Tree == a.HeadTree }

// The bounds of a merge check: at most mergeCheckTimeout in all, whatever
// the caller's context allows, and at most mergeLockWait of it waiting for
// the mirror's flock (a Refresh's fetch holds it a few seconds a minute).
const (
	mergeCheckTimeout = 2 * time.Minute
	mergeLockWait     = 20 * time.Second
)

// mergeGit is the git a merge check runs in the mirror (execGit).
type mergeGit interface {
	// objectType is the type of the object sha in the mirror, "" when the
	// mirror lacks it; it never fetches it.
	objectType(ctx context.Context, dir, sha string) (string, error)
	// fetchCommits fetches the commits shas (full ids) from origin with
	// the tree:0 filter, writing no ref.
	fetchCommits(ctx context.Context, dir string, env map[string]string, shas []string) error
	// mergeTree is `git merge-tree --write-tree` of a and b: the tree and
	// the conflicted paths, nil when it merges cleanly.
	mergeTree(ctx context.Context, dir string, env map[string]string, a, b string) (tree string, conflicts []string, err error)
	// commitInfo reads a commit's tree and parents.
	commitInfo(ctx context.Context, dir, sha string) (tree string, parents []string, err error)
	// treeFiles is what tree b changes against tree a (MergeAnswer.Files).
	treeFiles(ctx context.Context, dir string, env map[string]string, a, b string) ([]github.FileDelta, error)
}

var _ mergeGit = (*execGit)(nil)

// MergeCheck asks the mirror of repo (owner/name) whether q's head adds
// anything beyond git's merge of q's reviewed commit with its base commit
// (MergeAnswer). It fails, saying why, when git cannot answer now: no
// mirror is configured or its volume is not mounted, the mirror is being
// cloned (the first check of a repository starts that clone in the
// background, as a Refresh does, and returns at once), its flock stayed
// busy for mergeLockWait, a commit cannot be fetched (the reviewed commit
// after a force push, say), or a git command fails or runs out of time
// (ctx's, at most mergeCheckTimeout).
func (c *Client) MergeCheck(ctx context.Context, repo string, q MergeQuery) (MergeAnswer, error) {
	for _, sha := range []string{q.Reviewed, q.Base, q.Head} {
		if !isOID(sha) {
			return MergeAnswer{}, fmt.Errorf("%q is no full commit id", sha)
		}
	}
	g, ok := c.d.Git.(mergeGit)
	if !ok {
		return MergeAnswer{}, errors.New("this git cannot check a merge")
	}
	dir, ok := c.d.Mirror(repo)
	if !ok {
		if dir != "" {
			return MergeAnswer{}, errors.New(WhyVolumeNotMounted)
		}
		return MergeAnswer{}, errors.New("no mirror is configured ([staging] mirror_dir)")
	}
	if since, busy := c.clonesInto(dir); busy {
		return MergeAnswer{}, fmt.Errorf("the mirror is being cloned (since %s)", since.Format("15:04"))
	}
	env, err := c.gitEnv(repo)
	if err != nil {
		return MergeAnswer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, mergeCheckTimeout)
	defer cancel()
	now := c.d.Now()
	unlock, err := c.lockForCheck(ctx, dir, now)
	if err != nil {
		return MergeAnswer{}, err
	}
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	switch _, err := c.d.Git.Base(ctx, dir, repo); {
	case ctx.Err() != nil:
		return MergeAnswer{}, ctx.Err()
	case errors.Is(err, ErrNoMirror):
		why, started := c.cloneForCheck(ctx, repo, dir, env, unlock, err, now)
		locked = !started
		return MergeAnswer{}, errors.New(why)
	case err != nil:
		return MergeAnswer{}, fmt.Errorf("the mirror could not be read: %s", errLine(err))
	}
	clearStaleLocks(dir, now, c.d.Log)
	var a MergeAnswer
	if err = fetchMissing(ctx, g, dir, env, q); err == nil {
		a, err = checkMerge(ctx, g, dir, env, q)
	}
	if err != nil && ctx.Err() != nil {
		return MergeAnswer{}, ctx.Err() // whichever git ran when the time ran out
	}
	return a, err
}

// lockForCheck takes the mirror's flock for a merge check, waiting at most
// mergeLockWait; another process's clone (its state file says so) ends the
// wait at once.
func (c *Client) lockForCheck(ctx context.Context, dir string, now time.Time) (func(), error) {
	cloningElsewhere := func() bool {
		st := readState(dir, c.d.Log)
		return st != nil && st.Cloning && now.Sub(st.At) < cloneTimeout
	}
	lctx, cancel := context.WithTimeout(ctx, cmp.Or(c.mergeLockWait, mergeLockWait))
	defer cancel()
	unlock, err := lockMirror(lctx, dir, cloningElsewhere)
	switch {
	case err == nil:
		return unlock, nil
	case errors.Is(err, errCloning):
		return nil, errors.New("the mirror is being cloned by another process")
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return nil, errMirrorBusy
	}
	return nil, fmt.Errorf("the mirror's lock: %s", errLine(err))
}

// cloneForCheck answers a merge check that found no mirror at dir (why):
// as a Refresh, it leaves a dir that is not magnum's alone and otherwise
// starts the clone in the background (prepareClone, startClone), which
// takes the flock over (started). It returns the check's why.
func (c *Client) cloneForCheck(ctx context.Context, repo, dir string, env map[string]string, unlock func(), why error, now time.Time) (string, bool) {
	if c.life.Err() != nil {
		return "the mirror is absent and its client is closed", false
	}
	if _, serr := os.Lstat(dir); serr == nil && !hasMarker(dir) {
		c.noteOnce(dir, "staging: the dir at the mirror's path is not magnum's mirror; left alone", "why", errLine(why))
		return dir + " is not magnum's mirror (no " + markerFile + " in it)", false
	}
	st, ok := c.prepareClone(repo, dir, nil, readState(dir, c.d.Log), why, now)
	if !ok {
		return st.Err, false
	}
	c.startClone(ctx, repo, dir, env, unlock, st)
	return "the mirror is being cloned (it was absent)", true
}

// fetchMissing fetches the commits of q the mirror lacks, by their ids, in
// one fetch, and checks that each is there after it.
func fetchMissing(ctx context.Context, g mergeGit, dir string, env map[string]string, q MergeQuery) error {
	names := map[string]string{q.Reviewed: "the reviewed commit", q.Base: "the base commit", q.Head: "the head"}
	var missing []string
	for _, sha := range []string{q.Reviewed, q.Base, q.Head} {
		if slices.Contains(missing, sha) {
			continue
		}
		typ, err := g.objectType(ctx, dir, sha)
		if err != nil {
			return fmt.Errorf("the mirror's objects could not be read: %s", gitReason(err))
		}
		if typ != "commit" {
			missing = append(missing, sha)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	named := func(shas []string) string {
		var out []string
		for _, s := range shas {
			out = append(out, short(s)+" ("+names[s]+")")
		}
		return strings.Join(out, ", ")
	}
	if err := g.fetchCommits(ctx, dir, env, missing); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("the mirror cannot fetch %s: %s", named(missing), gitReason(err))
	}
	var still []string
	for _, sha := range missing {
		if typ, err := g.objectType(ctx, dir, sha); err != nil || typ != "commit" {
			still = append(still, sha)
		}
	}
	if len(still) > 0 {
		return fmt.Errorf("the mirror has no commit %s after the fetch", named(still))
	}
	return nil
}

// checkMerge merges q's reviewed commit with its base commit and compares
// the result with the head's tree. The caller holds the mirror's flock.
func checkMerge(ctx context.Context, g mergeGit, dir string, env map[string]string, q MergeQuery) (MergeAnswer, error) {
	tree, conflicts, err := g.mergeTree(ctx, dir, env, q.Reviewed, q.Base)
	if err != nil {
		if ctx.Err() != nil {
			return MergeAnswer{}, ctx.Err()
		}
		return MergeAnswer{}, fmt.Errorf("merge-tree: %s", gitReason(err))
	}
	headTree, _, err := g.commitInfo(ctx, dir, q.Head)
	if err != nil {
		return MergeAnswer{}, fmt.Errorf("the head's tree: %s", gitReason(err))
	}
	a := MergeAnswer{Tree: tree, HeadTree: headTree, Conflicts: conflicts}
	if a.Same() {
		return a, nil
	}
	if a.Files, err = g.treeFiles(ctx, dir, env, tree, headTree); err != nil {
		if ctx.Err() != nil {
			return MergeAnswer{}, ctx.Err()
		}
		return MergeAnswer{}, fmt.Errorf("the head against the merge: %s", gitReason(err))
	}
	return a, nil
}

func (g *execGit) fetchCommits(ctx context.Context, dir string, env map[string]string, shas []string) error {
	for _, sha := range shas {
		if !isOID(sha) {
			return fmt.Errorf("%q is no full commit id", sha)
		}
	}
	args := slices.Concat([]string{"fetch", "--quiet", "--filter=tree:0", "--no-tags", "--no-write-fetch-head", "origin"}, shas)
	_, err := g.run.Run(ctx, g.cmd(dir, "fetch commits", fetchTimeout, true, true, env, args...))
	return err
}

func (g *execGit) treeFiles(ctx context.Context, dir string, env map[string]string, a, b string) ([]github.FileDelta, error) {
	if err := checkRevs(a, b); err != nil {
		return nil, err
	}
	res, err := g.run.Run(ctx, g.cmd(dir, "tree changes", mergeTimeout, false, true, env,
		"diff-tree", "-r", "-z", "--no-renames", "--raw", "--end-of-options", a, b))
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, errors.New("diff-tree's list was cut")
	}
	raw, err := parseRaw(res.Stdout)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	// Paths with no byte git quotes come out as they are in the patch's
	// headers (core.quotePath off), which parsePatch checks against the raw
	// list; no diff driver or text conversion of the mirror's runs.
	res, err = g.run.Run(ctx, g.cmd(dir, "tree patch", mergeTimeout, false, true, env,
		"-c", "core.quotePath=false", "diff-tree", "-r", "-p", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color",
		"--end-of-options", a, b))
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, errors.New("the patch is too large to read")
	}
	return parsePatch(raw, res.Stdout)
}

// parsePatch splits `git diff-tree -p` into one file per raw entry, in
// order: a type change is two sections (the old file removed, the new one
// added), every other entry one. A section whose header does not name its
// entry's path (a path git quotes) fails the read.
func parsePatch(raw []rawChange, out []byte) ([]github.FileDelta, error) {
	var sections [][]string
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "diff --git ") {
			sections = append(sections, []string{line})
			continue
		}
		if len(sections) == 0 {
			return nil, fmt.Errorf("the patch starts with %q", oneLine(line))
		}
		sections[len(sections)-1] = append(sections[len(sections)-1], line)
	}
	files := make([]github.FileDelta, 0, len(raw))
	next := 0
	for _, r := range raw {
		n := 1
		if r.Status == 'T' {
			n = 2
		}
		if next+n > len(sections) {
			return nil, errors.New("the patch has fewer files than diff-tree listed")
		}
		var hunks []string
		for _, s := range sections[next : next+n] {
			if s[0] != "diff --git a/"+r.Path+" b/"+r.Path {
				return nil, fmt.Errorf("the patch's header %q is not %s's", oneLine(s[0]), oneLine(r.Path))
			}
			hunks = append(hunks, sectionHunks(s)...)
		}
		next += n
		files = append(files, github.FileDelta{Path: r.Path, Status: rawStatus(r), BlobSHA: r.New, Patch: strings.Join(hunks, "\n"),
			Lines: patchLines(hunks)})
	}
	if next != len(sections) {
		return nil, errors.New("the patch has more files than diff-tree listed")
	}
	return files, nil
}

// sectionHunks is a file's section of a patch without its header lines:
// from its first hunk header on, as GitHub's patch of the file reads.
func sectionHunks(s []string) []string {
	for i, l := range s {
		if strings.HasPrefix(l, "@@ ") {
			return s[i:]
		}
	}
	return nil
}

// patchLines counts the added and removed lines of a patch's hunks.
func patchLines(hunks []string) int {
	n := 0
	for _, l := range hunks {
		if strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-") {
			n++
		}
	}
	return n
}

// rawStatus is a raw entry's status as GitHub names it: a modification
// that also changes the file's mode, and a type change, are "changed",
// which is never trivial.
func rawStatus(r rawChange) string {
	switch r.Status {
	case 'A':
		return "added"
	case 'D':
		return "removed"
	case 'M':
		if r.OldMode != r.NewMode {
			return "changed"
		}
		return "modified"
	}
	return "changed"
}

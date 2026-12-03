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
// Refresh starts it, and the check fails until it is there. When the
// merge is clean and not the head's tree, it also reads, in the mirror,
// where the head's links and imports that steer the review agents lead
// (Deps.Steering), so the caller can tell whether the change touches them.
//
// The review daemon never runs a check on its tick: Merge starts each one
// in the background, on the client's group (as clones are), at most one
// per repository at a time, keeps its outcome, and the daemon reads the
// kept outcome at a later tick (DECISIONS "git's own merge decides whether
// a review stands after a base merge", fix round 1).

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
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
	// HeadTree is Head's tree, and HeadParents its parents in order (two
	// when Head is a merge commit); "" and nil when it could not be read
	// after the merge reported Conflicts (FilesErr).
	HeadTree    string
	HeadParents []string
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
	// FilesErr says why Files could not be read after the merge reported
	// Conflicts (the head's tree or its patch: a patch over the read's
	// cap, a path git quotes, a lazy fetch that failed, the check's time
	// spent mid-read): the conflicts stand, the change beyond them is
	// unknown. Only with Conflicts: a clean merge whose change cannot be
	// read is no answer (MergeCheck fails).
	FilesErr string
	// Steering is where the links and imports of Head's tree that steer
	// the review agents lead (Deps.Steering over the head's tree in the
	// mirror), each target with its label, read for a merge that is not
	// the head's tree, clean or with conflicts (a resolution the engine
	// lets stand must not touch what such a link leads to); SteeringErr
	// says why they could not be read (no Deps.Steering, a tree too large
	// to list, a git that failed).
	Steering    map[string]string
	SteeringErr string
}

// Same reports whether the merge is clean and is the head's tree: the push
// added nothing beyond git's plain merge.
func (a MergeAnswer) Same() bool { return len(a.Conflicts) == 0 && a.Tree == a.HeadTree }

// The bounds of a merge check: at most mergeCheckTimeout in all
// (Deps.MergeTimeout when set), whatever the caller's context allows, the
// identity's git env read included, and at most mergeLockWait of it
// waiting for the mirror's flock (a Refresh's fetch holds it a few seconds
// a minute). A check that could not run yet (the mirror being cloned, its
// flock busy) is tried again by a Merge at least mergeRetryAfter later, at
// most mergeTries times in all; Merge keeps at most mergeKeep outcomes.
const (
	mergeCheckTimeout = 2 * time.Minute
	mergeLockWait     = 20 * time.Second
	mergeRetryAfter   = time.Minute
	mergeTries        = 5
	mergeKeep         = 256
)

// notYet is a check's failure that a later check may not meet: the mirror
// being cloned, its flock busy.
type notYet struct{ msg string }

func (e notYet) Error() string { return e.msg }

// MergeResult is a merge check's outcome as Merge keeps it.
type MergeResult struct {
	Answer MergeAnswer
	// Err is why git could not answer; nil with an answer.
	Err error
	// Final: the answer, or a failure no later Merge tries again; a
	// failure that is not final (the mirror being cloned, its flock busy)
	// is tried again by a Merge after mergeRetryAfter, at most mergeTries
	// times, the last of them final whatever its cause.
	Final bool
}

// mergeKey names one check: the repository (lower case) and its query.
type mergeKey struct {
	repo string
	q    MergeQuery
}

// mergeEntry is a check Merge started: its last outcome (done), how many
// times it ran and when it last ended.
type mergeEntry struct {
	res   MergeResult
	done  bool
	tries int
	at    time.Time
}

// Merge is the outcome of the check of q in repo's mirror when it is final
// (done); otherwise it starts the check in the background (MergeCheck on
// the client's group, its own deadline, which Close ends) if none of the
// repository's runs and none was tried within mergeRetryAfter, and returns
// at once with done false and, after a try that could not run yet, its
// failure. It never waits on git: the review daemon calls it on its tick.
func (c *Client) Merge(repo string, q MergeQuery) (res MergeResult, done bool) {
	k := mergeKey{key(repo), q}
	now := c.d.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.merges[k]
	switch {
	case e != nil && e.done && e.res.Final:
		return e.res, true
	case e != nil && !e.done, c.mergeBusy[k.repo], c.closed:
		return c.pendingResult(e), false
	case e != nil && now.Sub(e.at) < mergeRetryAfter:
		return e.res, false
	}
	if e == nil {
		if len(c.merges) >= mergeKeep {
			maps.DeleteFunc(c.merges, func(_ mergeKey, e *mergeEntry) bool { return e.done })
		}
		e = &mergeEntry{}
		c.merges[k] = e
	}
	e.done, e.tries = false, e.tries+1
	c.mergeBusy[k.repo] = true
	timeout := cmp.Or(c.d.MergeTimeout, mergeCheckTimeout)
	c.bg.Go(func() {
		ctx, cancel := context.WithTimeout(c.life, timeout)
		defer cancel()
		a, err := c.MergeCheck(ctx, repo, q)
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && c.life.Err() == nil {
			err = fmt.Errorf("git did not answer within %s", timeout)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.mergeBusy, k.repo)
		_, later := errors.AsType[notYet](err)
		e.res = MergeResult{Answer: a, Err: err, Final: err == nil || !later || e.tries >= mergeTries}
		e.done, e.at = true, c.d.Now()
		if err != nil && c.life.Err() != nil {
			// Close cut it: no outcome; a next client checks again.
			delete(c.merges, k)
		}
	})
	return c.pendingResult(e), false
}

// pendingResult is what Merge says of a check not final yet: its last
// try's failure, if any.
func (c *Client) pendingResult(e *mergeEntry) MergeResult {
	if e == nil {
		return MergeResult{}
	}
	return MergeResult{Err: e.res.Err}
}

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
	// headTree lists rev's tree from its top: its links with their texts
	// and its regular files (gitx.Tree), its trees and the links' blobs
	// fetched lazily.
	headTree(ctx context.Context, dir string, env map[string]string, rev string) (gitx.Tree, error)
	// filesAt reads paths in rev's tree (gitx.Client.Blobs): each regular
	// file or link found with its content; a path rev lacks is left out.
	filesAt(ctx context.Context, dir string, env map[string]string, rev string, paths []string) (map[string]string, error)
}

var _ mergeGit = (*execGit)(nil)

// MergeCheck asks the mirror of repo (owner/name) whether q's head adds
// anything beyond git's merge of q's reviewed commit with its base commit
// (MergeAnswer), and runs git while it does: Merge calls it in the
// background. It fails, saying why, when git cannot answer now: no mirror
// is configured or its volume is not mounted, the mirror is being cloned
// (the first check of a repository starts that clone in the background,
// as a Refresh does, and returns at once) or its flock stayed busy for
// mergeLockWait (both a notYet a later check may not meet), a commit
// cannot be fetched (the reviewed commit after a force push, say), or a
// git command fails or runs out of time (ctx's, at most
// mergeCheckTimeout, the identity's git env read included), except the
// reads of the head after a merge that conflicts (its tree, its patch
// against the merge): the conflicts stand (MergeAnswer.FilesErr).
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
		return MergeAnswer{}, notYet{"the mirror is being cloned (since " + since.Format("15:04") + ")"}
	}
	ctx, cancel := context.WithTimeout(ctx, mergeCheckTimeout)
	defer cancel()
	env, err := c.gitEnv(repo)
	switch {
	case ctx.Err() != nil:
		return MergeAnswer{}, ctx.Err()
	case err != nil:
		return MergeAnswer{}, err
	}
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
		if started {
			return MergeAnswer{}, notYet{why}
		}
		return MergeAnswer{}, errors.New(why)
	case err != nil:
		return MergeAnswer{}, fmt.Errorf("the mirror could not be read: %s", errLine(err))
	}
	clearStaleLocks(dir, now, c.d.Log)
	var a MergeAnswer
	if err = fetchMissing(ctx, g, dir, env, q); err == nil {
		a, err = checkMerge(ctx, g, dir, env, q)
	}
	if err == nil && !a.Same() {
		a.Steering, a.SteeringErr = c.headSteering(ctx, g, dir, env, q.Head)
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
		return nil, notYet{"the mirror is being cloned by another process"}
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return nil, notYet{errMirrorBusy.Error()}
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
		// One fetch failed for all: each alone tells which the remote
		// refuses.
		var refused []string
		why := gitReason(err)
		for _, sha := range missing {
			if err := g.fetchCommits(ctx, dir, env, []string{sha}); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				refused, why = append(refused, sha), gitReason(err)
			}
		}
		if len(refused) > 0 {
			return fmt.Errorf("the mirror cannot fetch %s: %s", named(refused), why)
		}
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
// the result with the head's tree. The caller holds the mirror's flock. A
// conflict merge-tree reported stands when the head's tree or the head
// against the merge cannot be read after it (FilesErr, unreadHead): the
// resolution is a delta whatever its patch holds.
func checkMerge(ctx context.Context, g mergeGit, dir string, env map[string]string, q MergeQuery) (MergeAnswer, error) {
	tree, conflicts, err := g.mergeTree(ctx, dir, env, q.Reviewed, q.Base)
	if err != nil {
		if ctx.Err() != nil {
			return MergeAnswer{}, ctx.Err()
		}
		return MergeAnswer{}, fmt.Errorf("merge-tree: %s", gitReason(err))
	}
	a := MergeAnswer{Tree: tree, Conflicts: conflicts}
	if a.HeadTree, a.HeadParents, err = g.commitInfo(ctx, dir, q.Head); err != nil {
		return unreadHead(ctx, a, "the head's tree", err)
	}
	if a.Same() {
		return a, nil
	}
	if a.Files, err = g.treeFiles(ctx, dir, env, tree, a.HeadTree); err != nil {
		return unreadHead(ctx, a, "the head against the merge", err)
	}
	return a, nil
}

// unreadHead is checkMerge's outcome when git could not read the head
// beyond the merge a (what it read, and its error err): conflicts git
// named stand, the resolution's size unknown (FilesErr), whichever read
// failed, the head's tree or its changes against the merge (the GO review
// of ad9f8198, P3-5: a failed read of the head's tree dropped them, and the
// PR's own diff could settle a resolution as base); without conflicts, the
// check failed.
func unreadHead(ctx context.Context, a MergeAnswer, what string, err error) (MergeAnswer, error) {
	why := gitReason(err)
	if ctx.Err() != nil {
		why = "the check's time ran out while git read it"
	}
	if len(a.Conflicts) > 0 {
		a.Files, a.FilesErr = nil, what+": "+why
		return a, nil
	}
	if ctx.Err() != nil {
		return MergeAnswer{}, ctx.Err()
	}
	return MergeAnswer{}, fmt.Errorf("%s: %s", what, why)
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

// headSteering is where the links and imports of head's tree that steer
// the review agents lead (Deps.Steering over the tree listed in the
// mirror, its files read there), or why it cannot be told.
func (c *Client) headSteering(ctx context.Context, g mergeGit, dir string, env map[string]string, head string) (map[string]string, string) {
	if c.d.Steering == nil {
		return nil, "nothing reads where the head's links lead"
	}
	tree, err := g.headTree(ctx, dir, env, head)
	if err != nil {
		return nil, "the head's tree: " + gitReason(err)
	}
	read := func(paths []string) (map[string]string, error) { return g.filesAt(ctx, dir, env, head, paths) }
	targets, err := c.d.Steering(ctx, tree, read)
	if err != nil {
		return nil, "where the head's links lead: " + errLine(err)
	}
	return targets, ""
}

func (g *execGit) headTree(ctx context.Context, dir string, env map[string]string, rev string) (gitx.Tree, error) {
	if err := checkRevs(rev); err != nil {
		return gitx.Tree{}, err
	}
	res, err := g.run.Run(ctx, g.cmd(dir, "head tree", mergeTimeout, false, true, env, "ls-tree", "-r", "-z", "--full-tree", "--end-of-options", rev))
	if err != nil {
		return gitx.Tree{}, err
	}
	if res.Truncated {
		return gitx.Tree{}, gitx.ErrTreeTooLarge
	}
	// Each entry is "<mode> SP <type> SP <oid> TAB <path>" NUL.
	var t gitx.Tree
	var links []string
	for rec := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if rec == "" {
			continue
		}
		meta, file, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		switch {
		case !ok || len(f) != 3 || file == "":
			return gitx.Tree{}, fmt.Errorf("ls-tree printed %q", oneLine(rec))
		case f[0] == "120000":
			links = append(links, file)
		case f[0] == "100644" || f[0] == "100755":
			t.Files = append(t.Files, file)
		}
	}
	texts, err := g.filesAt(ctx, dir, env, rev, links)
	if err != nil {
		return gitx.Tree{}, err
	}
	t.Links = map[string]string{}
	for _, l := range links {
		text, ok := texts[l]
		if !ok {
			return gitx.Tree{}, fmt.Errorf("the link %s could not be read", oneLine(l))
		}
		t.Links[l] = text
	}
	return t, nil
}

func (g *execGit) filesAt(ctx context.Context, dir string, env map[string]string, rev string, paths []string) (map[string]string, error) {
	if err := checkRevs(rev); err != nil {
		return nil, err
	}
	out := map[string]string{}
	if len(paths) == 0 {
		return out, nil
	}
	var in bytes.Buffer
	for _, p := range paths {
		if p == "" || strings.ContainsAny(p, "\n\r\x00") {
			return nil, fmt.Errorf("path %q refused", p)
		}
		in.WriteString(rev + ":" + p + "\n")
	}
	c := g.cmd(dir, "head files", mergeTimeout, false, true, env, "cat-file", "--batch")
	c.Stdin = in.Bytes()
	res, err := g.run.Run(ctx, c)
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, gitx.ErrTreeTooLarge
	}
	// Each object is "<oid> SP <type> SP <size> LF <content> LF", or
	// "<name> SP missing LF", in the order asked.
	data := res.Stdout
	for _, p := range paths {
		header, rest, ok := bytes.Cut(data, []byte("\n"))
		if !ok {
			return nil, errors.New("cat-file's answer ended early")
		}
		if string(header) == rev+":"+p+" missing" {
			data = rest
			continue
		}
		f := strings.Fields(string(header))
		if len(f) != 3 {
			return nil, fmt.Errorf("cat-file printed %q", oneLine(string(header)))
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("cat-file's size of %s", oneLine(p))
		}
		if f[1] == "blob" {
			out[p] = string(rest[:size])
		}
		data = rest[size+1:]
	}
	return out, nil
}

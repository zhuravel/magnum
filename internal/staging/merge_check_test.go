package staging

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
)

// checkRunner records the commands a merge check runs and, for a
// subcommand named block, waits for the command's context to end instead
// of running it (a git that hangs).
type checkRunner struct {
	execx.Runner
	mu    sync.Mutex
	cmds  []execx.Cmd
	block string
}

func (r *checkRunner) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	r.mu.Lock()
	r.cmds = append(r.cmds, c)
	block := r.block
	r.mu.Unlock()
	if block != "" && slices.Contains(c.Args, block) {
		<-ctx.Done()
		return execx.Result{}, ctx.Err()
	}
	return r.Runner.Run(ctx, c)
}

// with lists the recorded commands whose args hold arg.
func (r *checkRunner) with(arg string) []execx.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []execx.Cmd
	for _, c := range r.cmds {
		if slices.Contains(c.Args, arg) {
			out = append(out, c)
		}
	}
	return out
}

// mergeRig is an origin in a temp dir (master, and a PR branch merged with
// master as a test builds it) and a client whose mirror of it is cloned by
// the first check.
type mergeRig struct {
	t      *testing.T
	r      *execx.Real
	origin string
	mirror string
	run    *checkRunner
	c      *Client
}

func newMergeRig(t *testing.T) *mergeRig {
	t.Helper()
	r := hermetic(t)
	g := &mergeRig{t: t, r: r, origin: t.TempDir(), mirror: filepath.Join(t.TempDir(), "example", "repo.git")}
	g.git("init", "-q", "-b", "master")
	g.git("config", "uploadpack.allowFilter", "true")
	g.git("config", "uploadpack.allowAnySHA1InWant", "true")
	g.run = &checkRunner{Runner: r}
	g.c = New(Deps{
		Git:    newGit(g.run, func(string) string { return "file://" + g.origin }),
		Mirror: func(string) (string, bool) { return g.mirror, true },
		GitEnv: func(string) map[string]string { return map[string]string{} },
	})
	t.Cleanup(g.c.Close)
	return g
}

func (g *mergeRig) git(args ...string) string {
	g.t.Helper()
	return gitIn(g.t, g.r, g.origin, args...)
}

// commit writes files (path to text) on the current branch and commits.
func (g *mergeRig) commit(msg string, files map[string]string) string {
	g.t.Helper()
	for p, text := range files {
		writeIn(g.t, g.origin, p, text)
	}
	g.git("add", "-A")
	g.git("commit", "-qm", msg)
	return g.git("rev-parse", "HEAD")
}

// merge merges master into the PR branch pr (checked out), as an author
// does; ok false on a conflict, left for the test to resolve.
func (g *mergeRig) merge() bool {
	g.t.Helper()
	_, err := g.r.Run(context.Background(), execx.Cmd{Name: "git", Args: []string{"-C", g.origin, "merge", "-q", "--no-edit", "master"}, Probe: true})
	return err == nil
}

// cloned runs a first check, which starts the mirror's clone in the
// background and fails saying so, and waits for the clone.
func (g *mergeRig) cloned(q MergeQuery) {
	g.t.Helper()
	// The clone takes the origin's HEAD alone, as GitHub's default branch.
	prev := g.git("rev-parse", "--abbrev-ref", "HEAD")
	g.git("checkout", "-q", "master")
	defer g.git("checkout", "-q", prev)
	if _, err := g.c.MergeCheck(context.Background(), "example/repo", q); err == nil || !strings.Contains(err.Error(), "being cloned") {
		g.t.Fatalf("first check: %v, want the clone started", err)
	}
	g.c.bg.Wait()
}

// basePR is master at b1 with app/rate.rb, a PR branch whose commit h1 adds
// a method to it, and master's commit b2, which adds one at the file's
// other end.
func basePR(g *mergeRig) (b1, h1, b2 string) {
	rate := "class Rate\n  def initialize\n    @value = 0.1\n  end\n\n  def value\n    @value\n  end\nend\n"
	b1 = g.commit("b1", map[string]string{"app/rate.rb": rate})
	g.git("checkout", "-qb", "pr")
	h1 = g.commit("h1", map[string]string{"app/rate.rb": strings.Replace(rate, "    @value\n  end\nend\n",
		"    @value\n  end\n\n  # The default when a rate is wrong.\n  def fallback\n    0.1\n  end\nend\n", 1)})
	g.git("checkout", "-q", "master")
	b2 = g.commit("b2", map[string]string{"app/rate.rb": strings.Replace(rate, "class Rate\n", "# Rates of a campaign.\nclass Rate\n", 1)})
	g.git("checkout", "-q", "pr")
	return b1, h1, b2
}

// A push that is git's plain merge of the reviewed commit and master is
// the head's tree: the first check of a repository starts the mirror's
// clone in the background and fails at once, the next answers.
func TestAMergeCheckOfAPlainMergeIsTheHeadsTree(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, h1, b2 := basePR(g)
	if !g.merge() {
		t.Fatal("the merge conflicts")
	}
	q := MergeQuery{Reviewed: h1, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	a, err := g.c.MergeCheck(context.Background(), "example/repo", q)
	if err != nil || !a.Same() || a.Files != nil || a.Conflicts != nil {
		t.Fatalf("answer %+v (%v), want the head's tree", a, err)
	}
	if want := g.git("rev-parse", q.Head+"^{tree}"); a.Tree != want || a.HeadTree != want {
		t.Fatalf("trees %s and %s, want %s", a.Tree, a.HeadTree, want)
	}
}

// What the head adds beyond the plain merge (a changed comment in the
// merge commit) is a real patch of the file, as GitHub would list it.
func TestAMergeCheckListsWhatTheHeadAddsBeyondTheMerge(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, h1, b2 := basePR(g)
	if !g.merge() {
		t.Fatal("the merge conflicts")
	}
	text := gitIn(t, g.r, g.origin, "show", "HEAD:app/rate.rb")
	writeIn(t, g.origin, "app/rate.rb", strings.Replace(text+"\n", "# The default when a rate is wrong.", "# The default for a wrong rate.", 1))
	g.git("commit", "-q", "--amend", "--no-edit", "-a")
	q := MergeQuery{Reviewed: h1, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	a, err := g.c.MergeCheck(context.Background(), "example/repo", q)
	if err != nil || a.Same() || a.Conflicts != nil {
		t.Fatalf("answer %+v (%v), want a change beyond the merge", a, err)
	}
	want := []github.FileDelta{{Path: "app/rate.rb", Status: "modified", BlobSHA: g.git("rev-parse", q.Head+":app/rate.rb"), Lines: 2,
		Patch: "@@ -8,7 +8,7 @@ class Rate\n     @value\n   end\n \n-  # The default when a rate is wrong.\n+  # The default for a wrong rate.\n   def fallback\n     0.1\n   end"}}
	if !slices.Equal(a.Files, want) {
		t.Fatalf("files %+v\nwant %+v", a.Files, want)
	}
}

// A merge git cannot make cleanly names its conflicted paths, and the
// author's resolution is the head against git's merge with its markers.
func TestAMergeCheckNamesTheConflicts(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	rate := "class Rate\n  def value\n    0.1\n  end\nend\n"
	g.commit("b1", map[string]string{"app/rate.rb": rate})
	g.git("checkout", "-qb", "pr")
	h1 := g.commit("h1", map[string]string{"app/rate.rb": strings.Replace(rate, "0.1", "0.2", 1)})
	g.git("checkout", "-q", "master")
	b2 := g.commit("b2", map[string]string{"app/rate.rb": strings.Replace(rate, "0.1", "0.15", 1)})
	g.git("checkout", "-q", "pr")
	if g.merge() {
		t.Fatal("the merge is clean")
	}
	writeIn(t, g.origin, "app/rate.rb", strings.Replace(rate, "0.1", "0.2 + 0.15", 1))
	g.git("commit", "-qam", "merge master")
	q := MergeQuery{Reviewed: h1, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	a, err := g.c.MergeCheck(context.Background(), "example/repo", q)
	if err != nil || a.Same() || !slices.Equal(a.Conflicts, []string{"app/rate.rb"}) {
		t.Fatalf("answer %+v (%v), want the conflict", a, err)
	}
	if len(a.Files) != 1 || a.Files[0].Path != "app/rate.rb" || !strings.Contains(a.Files[0].Patch, "-<<<<<<< ") ||
		!strings.Contains(a.Files[0].Patch, "+    0.2 + 0.15") {
		t.Fatalf("files %+v, want the resolution against the markers", a.Files)
	}
}

// The check fetches only the commits the mirror lacks, by their ids, and
// writes no ref; a second check of the same commits fetches nothing.
func TestAMergeCheckFetchesOnlyTheCommitsItLacks(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, h1, b2 := basePR(g)
	g.merge()
	q := MergeQuery{Reviewed: h1, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q) // master, b2 included, is in the clone
	if _, err := g.c.MergeCheck(context.Background(), "example/repo", q); err != nil {
		t.Fatal(err)
	}
	fetches := g.run.with("fetch")
	if len(fetches) != 1 {
		t.Fatalf("fetches %d, want 1", len(fetches))
	}
	if args := fetches[0].Args; !slices.Equal(args[slices.Index(args, "origin"):], []string{"origin", h1, q.Head}) {
		t.Fatalf("fetch args %q, want the reviewed commit and the head by id, no refspec", args)
	}
	refs := gitIn(t, g.r, g.mirror, "for-each-ref", "--format=%(refname)")
	if refs != "refs/heads/master" {
		t.Fatalf("mirror refs %q, want master's alone", refs)
	}
	if _, err := g.c.MergeCheck(context.Background(), "example/repo", q); err != nil {
		t.Fatal(err)
	}
	if n := len(g.run.with("fetch")); n != 1 {
		t.Fatalf("fetches %d after the second check, want still 1", n)
	}
}

// A commit the remote does not have (the reviewed commit after a force
// push, gone) fails the check, naming it.
func TestAMergeCheckOfACommitTheRemoteLacksSaysWhich(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, _, b2 := basePR(g)
	g.merge()
	gone := strings.Repeat("ab", 20)
	q := MergeQuery{Reviewed: gone, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	_, err := g.c.MergeCheck(context.Background(), "example/repo", q)
	if err == nil || !strings.Contains(err.Error(), "the mirror cannot fetch abababababab (the reviewed commit)") {
		t.Fatalf("err %v, want the reviewed commit named", err)
	}
}

// A git that does not answer is cut at the caller's deadline.
func TestAMergeCheckEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, h1, b2 := basePR(g)
	g.merge()
	q := MergeQuery{Reviewed: h1, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	g.run.mu.Lock()
	g.run.block = "merge-tree"
	g.run.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := g.c.MergeCheck(ctx, "example/repo", q); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the deadline", err)
	}
}

// A mirror that is not configured, or whose volume is not mounted, fails
// the check at once, saying which; and one whose flock stays busy fails
// after the check's wait for it.
func TestAMergeCheckWithoutItsMirrorSaysWhy(t *testing.T) {
	t.Parallel()
	q := MergeQuery{Reviewed: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), Head: strings.Repeat("c", 40)}
	for _, tc := range []struct {
		dir, want string
	}{
		{"", "no mirror is configured ([staging] mirror_dir)"},
		{"/Volumes/Gone/m/example/repo.git", WhyVolumeNotMounted},
	} {
		c := New(Deps{Git: newGit(&checkRunner{}, nil), Mirror: func(string) (string, bool) { return tc.dir, false }})
		if _, err := c.MergeCheck(context.Background(), "example/repo", q); err == nil || err.Error() != tc.want {
			t.Errorf("mirror %q: err %v, want %q", tc.dir, err, tc.want)
		}
		c.Close()
	}
	g := newMergeRig(t)
	unlock, err := lockMirror(context.Background(), g.mirror, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	g.c.mergeLockWait = 100 * time.Millisecond
	if _, err := g.c.MergeCheck(context.Background(), "example/repo", q); !errors.Is(err, errMirrorBusy) {
		t.Fatalf("err %v, want the busy lock", err)
	}
}

// Nothing of the repository's steers git: every command of a check runs
// with no hook, no global or system config and no config from the
// environment (gitOptions, base), merge-tree and the diff with no driver
// or text conversion the mirror could name.
func TestAMergeCheckRunsGitWithoutHooksOrOutsideConfig(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, h1, b2 := basePR(g)
	g.merge()
	q := MergeQuery{Reviewed: h1, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	text := gitIn(t, g.r, g.origin, "show", "HEAD:app/rate.rb")
	writeIn(t, g.origin, "app/rate.rb", text+"\n# more\n")
	g.git("commit", "-q", "--amend", "--no-edit", "-a")
	q.Head = g.git("rev-parse", "HEAD")
	if _, err := g.c.MergeCheck(context.Background(), "example/repo", q); err != nil {
		t.Fatal(err)
	}
	g.run.mu.Lock()
	defer g.run.mu.Unlock()
	for _, c := range g.run.cmds {
		if !slices.Contains(c.Args, "core.hooksPath=/dev/null") || c.Env["GIT_CONFIG_GLOBAL"] != "/dev/null" || c.Env["GIT_CONFIG_NOSYSTEM"] != "1" ||
			!slices.Contains(c.Unset, "GIT_CONFIG_COUNT") {
			t.Errorf("%s ran with args %q env %v unset %q", c.Label, c.Args, c.Env, c.Unset)
		}
		if slices.Contains(c.Args, "-p") && (!slices.Contains(c.Args, "--no-ext-diff") || !slices.Contains(c.Args, "--no-textconv")) {
			t.Errorf("the patch ran with args %q", c.Args)
		}
	}
}

// The patch of the head against the merge splits by the raw list: a type
// change is its two sections in one file, a mode change and a type change
// are "changed", a binary file has no patch, and a header that does not
// name its path (git quoted it) fails the read.
func TestParsePatchFollowsTheRawList(t *testing.T) {
	t.Parallel()
	raw := []rawChange{
		{OldMode: "100644", NewMode: "100755", New: "n1", Status: 'M', Path: "bin/run"},
		{OldMode: "100644", NewMode: "120000", New: "n2", Status: 'T', Path: "link"},
		{OldMode: "100644", NewMode: "100644", New: "n3", Status: 'M', Path: "logo.png"},
		{OldMode: "000000", NewMode: "100644", New: "n4", Status: 'A', Path: "new.rb"},
	}
	patch := "diff --git a/bin/run b/bin/run\nold mode 100644\nnew mode 100755\nindex 1..2\n--- a/bin/run\n+++ b/bin/run\n@@ -1 +1,2 @@\n a\n+b\n" +
		"diff --git a/link b/link\ndeleted file mode 100644\n--- a/link\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n" +
		"diff --git a/link b/link\nnew file mode 120000\n--- /dev/null\n+++ b/link\n@@ -0,0 +1 @@\n+f\n\\ No newline at end of file\n" +
		"diff --git a/logo.png b/logo.png\nindex 3..4 100644\nBinary files a/logo.png and b/logo.png differ\n" +
		"diff --git a/new.rb b/new.rb\nnew file mode 100644\n--- /dev/null\n+++ b/new.rb\n@@ -0,0 +1 @@\n+class New; end\n"
	got, err := parsePatch(raw, []byte(patch))
	if err != nil {
		t.Fatal(err)
	}
	want := []github.FileDelta{
		{Path: "bin/run", Status: "changed", BlobSHA: "n1", Patch: "@@ -1 +1,2 @@\n a\n+b", Lines: 1},
		{Path: "link", Status: "changed", BlobSHA: "n2", Patch: "@@ -1 +0,0 @@\n-x\n@@ -0,0 +1 @@\n+f\n\\ No newline at end of file", Lines: 2},
		{Path: "logo.png", Status: "modified", BlobSHA: "n3"},
		{Path: "new.rb", Status: "added", BlobSHA: "n4", Patch: "@@ -0,0 +1 @@\n+class New; end", Lines: 1},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("files %+v\nwant %+v", got, want)
	}
	quoted := []rawChange{{OldMode: "100644", NewMode: "100644", Status: 'M', Path: "a\"b"}}
	if _, err := parsePatch(quoted, []byte("diff --git \"a/a\\\"b\" \"b/a\\\"b\"\n@@ -1 +1 @@\n-a\n+b\n")); err == nil {
		t.Error("a quoted header was read")
	}
	if _, err := parsePatch(raw[:1], []byte(patch)); err == nil {
		t.Error("more sections than the raw list were read")
	}
}

package staging

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
)

// checkRunner records the commands a merge check runs and, for a
// subcommand named block, waits until release closes (then runs it) or
// the command's context ends (a git that hangs).
type checkRunner struct {
	execx.Runner
	mu      sync.Mutex
	cmds    []execx.Cmd
	block   string
	release chan struct{}
}

func (r *checkRunner) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	r.mu.Lock()
	r.cmds = append(r.cmds, c)
	block, release := r.block, r.release
	r.mu.Unlock()
	if block != "" && slices.Contains(c.Args, block) {
		select {
		case <-ctx.Done():
			return execx.Result{}, ctx.Err()
		case <-release:
		}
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

// isNotYet reports whether err is a failure a later check may not meet.
func isNotYet(err error) bool {
	_, ok := errors.AsType[notYet](err)
	return ok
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
// author's resolution is the head against git's merge with its markers;
// the answer names the head's parents, whether it is the merge commit.
// Where the head's links that steer the agents lead is read for it too, as
// for a clean merge that is not the head's tree: the engine lets some
// resolutions stand, and one a link leads to steers the review agents.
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
	g.c.d.Steering = func(_ context.Context, tree gitx.Tree, _ func([]string) (map[string]string, error)) (map[string]string, error) {
		if !slices.Contains(tree.Files, "app/rate.rb") {
			t.Errorf("tree %+v, want the head's", tree)
		}
		return map[string]string{"app": "AGENTS.md"}, nil
	}
	g.cloned(q)
	a, err := g.c.MergeCheck(context.Background(), "example/repo", q)
	if err != nil || a.Same() || !slices.Equal(a.Conflicts, []string{"app/rate.rb"}) {
		t.Fatalf("answer %+v (%v), want the conflict", a, err)
	}
	if !slices.Equal(a.HeadParents, []string{h1, b2}) {
		t.Fatalf("the head's parents %q, want the merge commit's: the reviewed commit, then master's", a.HeadParents)
	}
	if a.SteeringErr != "" || a.Steering["app"] != "AGENTS.md" {
		t.Fatalf("steering %q (%q), want the head's targets", a.Steering, a.SteeringErr)
	}
	if len(a.Files) != 1 || a.Files[0].Path != "app/rate.rb" || !strings.Contains(a.Files[0].Patch, "-<<<<<<< ") ||
		!strings.Contains(a.Files[0].Patch, "+    0.2 + 0.15") {
		t.Fatalf("files %+v, want the resolution against the markers", a.Files)
	}
}

// headReads is a git whose merge-tree answers with conflicts (or none) and
// whose read of the head after it, its tree (commitInfo) or its patch
// against the merge (treeFiles), fails as fails names; the other mergeGit
// methods are never called by checkMerge.
type headReads struct {
	mergeGit
	conflicts []string
	fails     string
	err       error
}

func (g headReads) mergeTree(context.Context, string, map[string]string, string, string) (string, []string, error) {
	return "merged", g.conflicts, nil
}

func (g headReads) commitInfo(context.Context, string, string) (string, []string, error) {
	if g.fails == "tree" {
		return "", nil, g.err
	}
	return "head", []string{"parent"}, nil
}

func (g headReads) treeFiles(context.Context, string, map[string]string, string, string) ([]github.FileDelta, error) {
	if g.fails == "patch" {
		return nil, g.err
	}
	return []github.FileDelta{{Path: "app/rate.rb", Status: "modified"}}, nil
}

// A conflict git's merge named stands when git cannot read the head after
// it, its tree or its patch against the merge, also when the check's time
// runs out there: the answer keeps the conflicts and says why the change
// beyond them is unknown (FilesErr), so the PR's own diff never decides
// the resolution (the GO review of ad9f8198, P3-5: a failed read of the
// head's tree dropped them). Without conflicts the check fails.
func TestAConflictStandsWhenGitCannotReadTheHeadAfterIt(t *testing.T) {
	t.Parallel()
	bad := errors.New("fatal: bad object")
	q := MergeQuery{Reviewed: "r", Base: "b", Head: "h"}
	for _, tc := range []struct {
		name, fails string
		conflicts   []string
		ended       bool
		want        MergeAnswer
		wantErr     string
	}{
		{name: "the head's tree", fails: "tree", conflicts: []string{"app/rate.rb"},
			want: MergeAnswer{Tree: "merged", Conflicts: []string{"app/rate.rb"}, FilesErr: "the head's tree: fatal: bad object"}},
		{name: "the head's tree at the check's end", fails: "tree", conflicts: []string{"app/rate.rb"}, ended: true,
			want: MergeAnswer{Tree: "merged", Conflicts: []string{"app/rate.rb"}, FilesErr: "the head's tree: the check's time ran out while git read it"}},
		{name: "the head against the merge", fails: "patch", conflicts: []string{"app/rate.rb"},
			want: MergeAnswer{Tree: "merged", HeadTree: "head", Conflicts: []string{"app/rate.rb"}, FilesErr: "the head against the merge: fatal: bad object"}},
		{name: "the head's tree of a clean merge", fails: "tree", wantErr: "the head's tree: fatal: bad object"},
		{name: "the head against a clean merge", fails: "patch", wantErr: "the head against the merge: fatal: bad object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, err := context.Background(), bad
			if tc.ended {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 0)
				defer cancel()
				err = ctx.Err()
			}
			a, gotErr := checkMerge(ctx, headReads{conflicts: tc.conflicts, fails: tc.fails, err: err}, "", nil, q)
			if tc.wantErr != "" {
				if gotErr == nil || gotErr.Error() != tc.wantErr || a.Tree != "" || a.Conflicts != nil {
					t.Fatalf("answer %+v (%v), want no answer and %q", a, gotErr, tc.wantErr)
				}
				return
			}
			if gotErr != nil || a.Tree != tc.want.Tree || a.HeadTree != tc.want.HeadTree || !slices.Equal(a.Conflicts, tc.want.Conflicts) ||
				a.Files != nil || a.FilesErr != tc.want.FilesErr {
				t.Fatalf("answer %+v (%v)\nwant %+v", a, gotErr, tc.want)
			}
		})
	}
}

// When the one fetch of every missing commit fails, the check names the
// commits the remote refuses, each fetched alone, never the ones it serves.
func TestAMergeCheckNamesOnlyTheCommitsTheRemoteRefuses(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, _, b2 := basePR(g)
	g.merge()
	gone := strings.Repeat("ab", 20)
	q := MergeQuery{Reviewed: gone, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	_, err := g.c.MergeCheck(context.Background(), "example/repo", q)
	if err == nil || !strings.Contains(err.Error(), "cannot fetch abababababab (the reviewed commit):") || strings.Contains(err.Error(), "(the head)") {
		t.Fatalf("err %v, want the reviewed commit alone named", err)
	}
	if n := len(g.run.with("fetch")); n != 3 {
		t.Fatalf("fetches %d, want the one of both and one of each", n)
	}
}

// Merge never waits on git: it starts the check in the background and
// returns at once, at most one check of a repository at a time (another
// query of it starts at a Merge after that check ends), and keeps the
// final outcome; a check Close cuts leaves none.
func TestMergeRunsTheCheckInTheBackground(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, h1, b2 := basePR(g)
	g.merge()
	q := MergeQuery{Reviewed: h1, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	hold := func() {
		g.run.mu.Lock()
		g.run.block, g.run.release = "merge-tree", make(chan struct{})
		g.run.mu.Unlock()
	}
	let := func() {
		g.run.mu.Lock()
		close(g.run.release)
		g.run.block = ""
		g.run.mu.Unlock()
	}
	hold()
	if _, done := g.c.Merge("example/repo", q); done {
		t.Fatal("Merge answered at once")
	}
	other := q
	other.Reviewed = b2
	if _, done := g.c.Merge("example/repo", other); done {
		t.Fatal("another query answered")
	}
	let()
	g.c.bg.Wait()
	if n := len(g.run.with("merge-tree")); n != 1 {
		t.Fatalf("merge-trees %d, want the first query's alone: one check of a repository at a time", n)
	}
	if res, done := g.c.Merge("example/repo", q); !done || res.Err != nil || !res.Answer.Same() {
		t.Fatalf("outcome %+v done %v, want the kept answer", res, done)
	}
	if _, done := g.c.Merge("example/repo", other); done {
		t.Fatal("the other query answered before its check")
	}
	g.c.bg.Wait()
	if _, done := g.c.Merge("example/repo", other); !done {
		t.Fatal("the other query has no outcome after its check")
	}
	third := q
	third.Reviewed = h1
	third.Head = h1
	hold()
	g.c.Merge("example/repo", third)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if len(g.run.with("merge-tree")) == 3 {
			break // the third check holds the repository
		}
	}
	g.c.Close() // ends the held check: its outcome is not kept
	if _, done := g.c.Merge("example/repo", third); done {
		t.Fatal("a check Close cut is an outcome")
	}
}

// A check that could not run yet (the mirror's flock busy) is no final
// outcome: Merge tries it again after mergeRetryAfter, and the last of
// mergeTries tries is final whatever its cause.
func TestMergeTriesACheckThatCouldNotRunAgain(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, h1, b2 := basePR(g)
	g.merge()
	q := MergeQuery{Reviewed: h1, Base: b2, Head: g.git("rev-parse", "HEAD")}
	g.cloned(q)
	now := time.Now()
	g.c.d.Now = func() time.Time { return now }
	g.c.mergeLockWait = 50 * time.Millisecond
	unlock, err := lockMirror(context.Background(), g.mirror, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	settle := func() (MergeResult, bool) {
		t.Helper()
		g.c.bg.Wait()
		return g.c.Merge("example/repo", q)
	}
	g.c.Merge("example/repo", q)
	for try := 1; try < mergeTries; try++ {
		res, done := settle()
		if done || !isNotYet(res.Err) {
			t.Fatalf("try %d: %+v done %v, want a busy lock to try again", try, res, done)
		}
		if _, done := settle(); done || len(g.run.with("merge-tree")) != 0 {
			t.Fatalf("try %d: tried again before mergeRetryAfter", try)
		}
		now = now.Add(mergeRetryAfter)
		g.c.Merge("example/repo", q)
	}
	if res, done := settle(); !done || !isNotYet(res.Err) {
		t.Fatalf("after %d tries: %+v done %v, want the busy lock final", mergeTries, res, done)
	}
}

// For a clean merge that is not the head's tree, the check reads in the
// mirror where the head's links that steer the agents lead (Deps.Steering
// over the head's tree, its files read there): a link master added is
// there with its text.
func TestAMergeCheckReadsWhereTheHeadsLinksLead(t *testing.T) {
	t.Parallel()
	g := newMergeRig(t)
	_, h1, _ := basePR(g)
	g.git("checkout", "-q", "master")
	writeIn(t, g.origin, ".agents/skills/x/SKILL.md", "# Skill\n")
	g.git("add", "-A")
	if err := os.Symlink("../.agents/skills", filepath.Join(g.origin, ".claude", "skills")); err != nil {
		if err := os.MkdirAll(filepath.Join(g.origin, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../.agents/skills", filepath.Join(g.origin, ".claude", "skills")); err != nil {
			t.Fatal(err)
		}
	}
	g.git("add", "-A")
	g.git("commit", "-qm", "b3")
	b3 := g.git("rev-parse", "HEAD")
	g.git("checkout", "-q", "pr")
	g.merge()
	writeIn(t, g.origin, ".agents/skills/x/SKILL.md", "# Skill\n\nRun every spec.\n")
	g.git("commit", "-qam", "edit")
	q := MergeQuery{Reviewed: h1, Base: b3, Head: g.git("rev-parse", "HEAD")}
	var seen gitx.Tree
	g.c.d.Steering = func(_ context.Context, tree gitx.Tree, read func([]string) (map[string]string, error)) (map[string]string, error) {
		seen = tree
		files, err := read([]string{".agents/skills/x/SKILL.md", "no/such.md"})
		if err != nil || files[".agents/skills/x/SKILL.md"] != "# Skill\n\nRun every spec.\n" || len(files) != 1 {
			t.Errorf("read %q (%v)", files, err)
		}
		return map[string]string{".agents/skills": ".claude/skills"}, nil
	}
	g.cloned(q)
	a, err := g.c.MergeCheck(context.Background(), "example/repo", q)
	if err != nil || a.SteeringErr != "" || a.Steering[".agents/skills"] != ".claude/skills" {
		t.Fatalf("answer %+v (%v), want the head's targets", a, err)
	}
	if seen.Links[".claude/skills"] != "../.agents/skills" || !slices.Contains(seen.Files, ".agents/skills/x/SKILL.md") {
		t.Fatalf("tree %+v, want the head's link and files", seen)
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
	if _, err := g.c.MergeCheck(context.Background(), "example/repo", q); !isNotYet(err) || err.Error() != errMirrorBusy.Error() {
		t.Fatalf("err %v, want the busy lock, which a later check may not meet", err)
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

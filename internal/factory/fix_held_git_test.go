package factory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
)

// The held merge's reads with a real git in a temporary directory (J1 and
// J2 of the engine's fourth review round), and the factory's held refs
// beside magnum's in one clone.

// heldGitRepo is a real git repository of the held merge's shape: master's
// tip (tip) and the PR's head (head) changed .github/workflows/ci.yml from
// one commit, and merge resolves their conflict with a NUL in it.
type heldGitRepo struct {
	t                *testing.T
	run              *execx.Real
	git              *gitx.Client
	dir              string
	head, tip, merge string
}

func newHeldGitRepo(t *testing.T) *heldGitRepo {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &heldGitRepo{t: t, dir: dir, run: &execx.Real{BaseEnv: []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "LC_ALL=C",
	}}}
	r.git = gitx.New(r.run)
	r.do("init", "-q", "-b", "master")
	r.commit("jobs: base0\n", "the base")
	r.do("checkout", "-q", "-b", "feature")
	r.head = r.commit("jobs: pr\n", "the PR's own workflow change")
	r.do("checkout", "-q", "master")
	r.tip = r.commit("jobs: base\n", "the base's workflow change")
	r.do("checkout", "-q", "feature")
	_, _ = r.run.Run(t.Context(), execx.Cmd{Name: "git", Args: []string{"-C", dir, "merge", "-q", "--no-commit", "master"}}) // it conflicts
	r.merge = r.commit("jobs: resolved\x00\n", "Merge branch 'master' into feature")
	return r
}

// do runs git args in the repository.
func (r *heldGitRepo) do(args ...string) string {
	r.t.Helper()
	res, err := r.run.Run(r.t.Context(), execx.Cmd{Name: "git", Args: append([]string{"-C", r.dir}, args...)})
	if err != nil {
		r.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(res.Out())
}

// commit writes ci.yml as content and commits it, returning the commit.
func (r *heldGitRepo) commit(content, message string) string {
	r.t.Helper()
	path := filepath.Join(r.dir, ".github", "workflows", "ci.yml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.do("add", ".github")
	r.do("commit", "-q", "-m", message)
	return r.do("rev-parse", "HEAD")
}

// writeGit writes a file under the repository's .git.
func (r *heldGitRepo) writeGit(name, content string) {
	r.t.Helper()
	path := filepath.Join(r.dir, ".git", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// The clone's objects and settings are the fixer's pane's to write, while
// git push sends the real objects (J1, J2): a refs/replace/ of the merge's
// workflow blob by the tip's (with it, the merge's workflow files look as
// the tip's), an info/grafts that gives the merge one parent, a -diff
// attribute of the workflow files in info/attributes and a NUL in the
// resolved file. The factory's reads of a held merge see the real objects:
// held-merge.diff shows the merge's real text (its NUL escaped, never
// "Binary files … differ"), the push's decision (DifferingPaths in
// pushMerge) finds the PR's own workflow change, so nothing goes out with
// the Workflows token and the merge is one to hold, and the parents the
// push after the y checks are the head and the tip.
func TestTheFactorysHeldMergeReadsIgnoreReplaceObjectsAndAttributes(t *testing.T) {
	g := newHeldGitRepo(t)
	tipBlob := g.do("rev-parse", g.tip+":.github/workflows/ci.yml")
	mergeBlob := g.do("rev-parse", g.merge+":.github/workflows/ci.yml")
	g.do("replace", "-f", mergeBlob, tipBlob)
	g.writeGit("info/grafts", g.merge+" "+g.head+"\n")
	g.writeGit("info/attributes", ".github/workflows/* -diff\n")
	if got := g.do("show", g.merge+":.github/workflows/ci.yml"); got != "jobs: base" {
		t.Fatalf("a plain git shows %q, want the replaced blob: the rig would prove nothing", got)
	}

	r := merging(t)
	r.e.d.MergeGit, r.deps.MergeGit = g.git, g.git
	r.details.set(func(d *fakeDetails) { d.tip = g.tip })
	role, why := r.e.fixerRoleOf(r.cfg.WatchFor("example/shop"), "example/shop")
	if why != "" {
		t.Fatal(why)
	}
	id, _, _ := r.e.fixerSignature(role.Identity)
	in := parentIn{w: r.shopWork(), role: role, pr: FixPR{HeadRef: "feature", BaseRef: "master", DefaultBranch: "main"},
		fc: FixCheckout{Path: g.dir, MainClone: g.dir}, as: "talkable-app"}
	b := fixwork.Conflict{Base: "master", SHA: g.tip}

	_, refused, err := r.e.pushMerge(r.ctx, g.git, in, id, g.head, g.merge, b)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(refused.Own, []string{".github/workflows/ci.yml"}) || r.pushes.released != 0 {
		t.Fatalf("pushMerge refused %+v with %d tokens: want the PR's own workflow change found, nothing minted", refused, r.pushes.released)
	}

	held, why := r.e.holdMerge(r.ctx, g.git, in, id, g.head, g.merge, b, refused, false)
	if why != "" || held == nil {
		t.Fatalf("holdMerge = %+v, %q; want it held", held, why)
	}
	diff, err := os.ReadFile(held.Diff)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(diff); !strings.Contains(s, "+jobs: resolved\\x00") || strings.Contains(s, "Binary files") || strings.Contains(s, "+jobs: base") {
		t.Errorf("held-merge.diff = %q, want the merge's real text, its NUL escaped", s)
	}
	if got := g.do("rev-parse", factoryHeldRef(r.shopWork().ID)); got != g.merge {
		t.Errorf("the held ref = %s, want the merge", got)
	}

	parents, err := fixwork.WorkflowRead(r.ctx, g.git, g.dir, []string{g.head, g.tip, g.merge}, func(iso string) ([]string, error) {
		return g.git.Parents(r.ctx, iso, g.merge)
	})
	if err != nil || !slices.Equal(parents, []string{g.head, g.tip}) {
		t.Errorf("the merge's parents = %v, %v; want the head and the tip, the graft ignored", parents, err)
	}
}

// A per-PR checkout's main clone is shared with magnum's slots, whose
// startup sweep deletes every ref under refs/magnum/held/ no row of
// magnum's names. The factory's held ref is under refs/magnum/factory-held/:
// a listing of refs/magnum/held/ (magnum's sweep) does not hold it, and the
// factory's own sweep deletes no ref of magnum's, only its own that no
// record names.
func TestTheFactorysHeldRefIsOutsideMagnumsSweep(t *testing.T) {
	g := newHeldGitRepo(t)
	r := holdMerged(t)
	r.e.d.MergeGit, r.deps.MergeGit = g.git, g.git
	r.copies.mu.Lock()
	r.copies.fix.clone = g.dir
	r.copies.mu.Unlock()
	r.setHeld(func(h *fixwork.HeldMerge) { h.Clone = g.dir })
	own := factoryHeldRef(r.shopWork().ID)
	for ref, sha := range map[string]string{"refs/magnum/held/12": g.head, own: g.merge, factoryHeldRef(77): g.tip} {
		if err := g.git.UpdateRef(r.ctx, g.dir, ref, sha); err != nil {
			t.Fatal(err)
		}
	}
	if refs, err := g.git.RefsUnder(r.ctx, g.dir, "refs/magnum/held/"); err != nil || !slices.Equal(refs, []string{"refs/magnum/held/12"}) {
		t.Errorf("magnum's sweep lists %v, %v; want its own ref alone", refs, err)
	}
	r.e.sweepHeldMerges(r.ctx)
	if got := g.do("for-each-ref", "--format=%(refname)", "refs/magnum/"); got != "refs/magnum/factory-held/"+strings.TrimPrefix(own, factoryHeldPrefix)+
		"\nrefs/magnum/held/12" {
		t.Errorf("refs after the factory's sweep:\n%s\nwant the held merge's and magnum's, the orphan gone", got)
	}
}

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// projectIn gives the rig's checkout dir a team's AGENTS.md and CLAUDE.md
// and a git that answers the start's compare of them.
func (g *rig) projectIn(dir string) {
	g.t.Helper()
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("the team's rules\n"), 0o600); err != nil {
			g.t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /nowhere\n"), 0o600); err != nil { // a worktree's, as a copy's
		g.t.Fatal(err)
	}
	git := func(sub ...string) []string { return append([]string{"git", "-C", dir}, sub...) }
	g.run.Rules = append(g.run.Rules,
		execx.Rule{Prefix: git("merge-base"), Result: execx.Result{Stdout: []byte("c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3\n")}},
		execx.Rule{Prefix: git()})
}

// comparedWith are the bases the starts in dir compared the checkout's
// project config with, each once, in order.
func (g *rig) comparedWith(dir string) (bases []string) {
	g.t.Helper()
	for _, c := range g.run.CallsWithPrefix("git", "-C", dir, "merge-base", "HEAD") {
		if b := c.Args[len(c.Args)-1]; !slices.Contains(bases, b) {
			bases = append(bases, b)
		}
	}
	return bases
}

// An agent of a task whose repository's base is main compares the copy's
// project config with origin/main: the owner row's repository says main is
// its default branch, not the store's master, against which main read as a
// stacked PR's base and the compare asked for an origin/master the
// repository does not have. A repository on master compares as before.
func TestOwnerRowOfAMainBasedRepositoryComparesWithOriginMain(t *testing.T) {
	for base, want := range map[string]string{"main": "main", "": "master", "master": "master"} {
		t.Run("base "+base, func(t *testing.T) {
			g := newRig(t)
			g.cfg.Factory.Repos[0].Base = base
			g.restart()
			g.projectIn(g.copy)
			g.launch("fx-repro")
			if got := g.comparedWith(g.copy); !slices.Equal(got, []string{"origin/" + want}) {
				t.Errorf("the start compared the project config with %v, want origin/%s", got, want)
			}
			repo, err := g.st.RepoByID(g.ctx, g.owner().RepoID)
			if err != nil || repo.DefaultBranch != want {
				t.Errorf("the owner row's repository has the default branch %q (%v), want %s", repo.DefaultBranch, err, want)
			}
		})
	}
}

// Two owners' repositories of one name share a row (factory/<name>): each
// task compares with its own base, whichever task's row was written last.
func TestOwnerRowsOfOneNameCompareWithTheirOwnBase(t *testing.T) {
	g := newRig(t)
	g.cfg.Factory.Repos = append(g.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/talkable", Base: "main"})
	g.restart()
	g.projectIn(g.copy)
	mine := g.owner()
	other, err := g.reg.CreateTask(g.ctx, registry.Task{JiraKey: "PR-12346", Kind: "bug", Repo: "example/talkable", State: registry.TaskActive})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := g.r.Owner(g.ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if mine.RepoID != theirs.RepoID {
		t.Fatalf("the rows are of the repositories %d and %d, want one shared", mine.RepoID, theirs.RepoID)
	}
	if got := g.r.defaultBranch(g.ctx, mine); got != "master" {
		t.Errorf("the task of the master-based repository has the default branch %q, want master", got)
	}
	if got := g.r.defaultBranch(g.ctx, theirs); got != "main" {
		t.Errorf("the task of the main-based repository has the default branch %q, want main", got)
	}
}

// A PR's fixer compares with its own repository's default branch (magnum's
// registry's: Deps.PRBase), since every PR's fix row shares one repository
// row: a PR on main in a main-based repository with origin/main, a stacked
// one with origin/main too (its base branch is another PR's head), a
// master-based one as before; and so does the walker of a row it makes.
func TestAFixRowsAgentComparesWithItsRepositorysDefaultBranch(t *testing.T) {
	for name, c := range map[string]struct{ base, def, want string }{
		"main":              {"main", "main", "origin/main"},
		"stacked on main":   {"alice/part-1", "main", "origin/main"},
		"master":            {"master", "master", "origin/master"},
		"stacked on master": {"alice/part-1", "master", "origin/master"},
		"not in magnum":     {"", "", "origin/master"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.prBase = func(_ context.Context, repo string, number int) (string, string) {
				if repo != "example/shop" || number != 41 {
					t.Errorf("the base of %s#%d was asked, want example/shop#41's", repo, number)
				}
				return c.base, c.def
			}
			g.restart()
			w, err := g.reg.EnsurePRWork(g.ctx, "example/shop", 41)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			g.projectIn(dir)
			if _, err := g.r.AskWalk(g.ctx, w, headOfAsk, g.role(askFixRole), askFixPrompt, dir, nil); err != nil {
				t.Fatal(err)
			}
			if got := g.comparedWith(dir); !slices.Equal(got, []string{c.want}) {
				t.Errorf("the start compared the project config with %v, want %s", got, c.want)
			}
			pr, err := fixRowIn(g.ctx, g.st, w.ID)
			if err != nil || store.Deref(pr.BaseRef) != c.base {
				t.Errorf("the fix row's base is %q (%v), want %q", store.Deref(pr.BaseRef), err, c.base)
			}
		})
	}
}

// headOfAsk is the PR's head of the asks above.
const headOfAsk = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"

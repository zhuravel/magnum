package staging

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// The PR of the comparison's rows: at A it adds two migrations and a
// controller.
const (
	ranFirst  = "db/migrate/20261201000001_add_widgets.rb"
	ranSecond = "db/migrate/20261201000002_add_widget_index.rb"
)

// ranOrigin is an origin whose PR #1 added ranFirst, ranSecond and a
// controller at commit a, which staging-void took by a two-parent merge,
// and whose head b is what push makes on top of a (git runs in the
// origin's work tree, on the PR's branch pr1); its HEAD is master.
func ranOrigin(t *testing.T, r *execx.Real, push func(git func(args ...string) string, dir string)) (origin, a, b string) {
	t.Helper()
	origin = t.TempDir()
	git := func(args ...string) string { t.Helper(); return gitIn(t, r, origin, args...) }
	git("init", "-q", "-b", "master")
	git("config", "uploadpack.allowFilter", "true")
	git("config", "uploadpack.allowAnySHA1InWant", "true")
	writeIn(t, origin, "app/models/widget.rb", "class Widget; end\n")
	git("add", ".")
	git("commit", "-qm", "c1")
	git("branch", "staging-void")
	git("checkout", "-qb", "pr1")
	writeIn(t, origin, ranFirst, "class AddWidgets < ActiveRecord::Migration[7.1]; end\n")
	writeIn(t, origin, ranSecond, "class AddWidgetIndex < ActiveRecord::Migration[7.1]; end\n")
	writeIn(t, origin, "app/controllers/widgets_controller.rb", "class WidgetsController; end\n")
	git("add", ".")
	git("commit", "-qm", "A")
	a = git("rev-parse", "HEAD")
	git("checkout", "-q", "staging-void")
	git("merge", "-q", "--no-ff", "-m", "Merge branch 'pr1' into staging-void", "pr1")
	git("checkout", "-q", "pr1")
	push(git, origin)
	b = git("rev-parse", "HEAD")
	git("update-ref", "refs/pull/1/head", b)
	git("checkout", "-q", "master")
	return origin, a, b
}

// ranStatus is PR #1's status on void at head, read from a real treeless
// mirror of origin, whose staging-void tip (the merge of A) void's newest
// successful deployment holds.
func ranStatus(t *testing.T, r *execx.Real, origin, head string) EnvStatus {
	t.Helper()
	mirror := filepath.Join(t.TempDir(), "acme", "app.git")
	now := time.Now()
	gh := newFakeGitHub()
	tip := gitIn(t, r, origin, "rev-parse", "staging-void")
	gh.deploys["void"] = []Deployment{{ID: 1, SHA: tip, Ref: tip, CreatedAt: now.Add(-time.Minute), Success: true}}
	c := New(Deps{
		Git:    newGit(r, func(string) string { return "file://" + origin }),
		GitHub: gh,
		Mirror: func(string) (string, bool) { return mirror, true },
		GitEnv: func(string) map[string]string { return map[string]string{} },
		Now:    func() time.Time { return now },
	})
	refreshCloned(t, c, OpenPR{Number: 1, Base: "master"})
	return one(c, PR{Repo: "acme/app", Number: 1, Head: head, Base: "master"})
}

// An env that holds an older commit of the PR (outdated) ran the head's
// migrations when the PR's migration files are the same at that commit and
// at the head: the same paths, the same contents. The live shape: the PR
// added two migrations at A, every env took A, and the author pushed B,
// which changed only a controller and its spec; every env read outdated,
// and the board and the factory asked for a deploy before the merge after
// every push, the migrations having run on every env. Now such an env
// satisfies the rule. A head that edits one of the migrations, adds a third
// or removes one is a change of the PR's migrations: the env has not run the
// head's, and the deploy is needed as before. A merge of the base into the
// PR between them brings the base's migration, which is not the PR's and
// changes nothing. Read on real commits in a treeless mirror: git's diff
// between the two commits tells a migration whose contents changed.
func TestAnEnvThatRanTheHeadsMigrationsAtAnOlderCommitSatisfiesTheRule(t *testing.T) {
	t.Parallel()
	both := []string{ranFirst, ranSecond}
	for _, tc := range []struct {
		name   string
		push   func(git func(args ...string) string, dir string)
		head   []string // the migrations GitHub lists at the head
		ran    int
		behind int
	}{
		{"the head changes a controller and its spec", func(git func(...string) string, dir string) {
			writeIn(t, dir, "app/controllers/widgets_controller.rb", "class WidgetsController; def create; end; end\n")
			writeIn(t, dir, "spec/controllers/widgets_controller_spec.rb", "describe WidgetsController do; end\n")
			git("add", ".")
			git("commit", "-qm", "B")
		}, both, 2, 1},
		{"the head edits a migration", func(git func(...string) string, dir string) {
			writeIn(t, dir, ranFirst, "class AddWidgets < ActiveRecord::Migration[7.1]; def change; end; end\n")
			git("add", ".")
			git("commit", "-qm", "B")
		}, both, 0, 1},
		{"the head adds a third migration", func(git func(...string) string, dir string) {
			writeIn(t, dir, "db/migrate/20261201000003_add_widget_owner.rb", "class AddWidgetOwner < ActiveRecord::Migration[7.1]; end\n")
			git("add", ".")
			git("commit", "-qm", "B")
		}, append(slices.Clone(both), "db/migrate/20261201000003_add_widget_owner.rb"), 0, 1},
		{"the head removes a migration", func(git func(...string) string, dir string) {
			git("rm", "-q", ranSecond)
			git("commit", "-qm", "B")
		}, []string{ranFirst}, 0, 1},
		{"the head merges the base, which added a migration of its own", func(git func(...string) string, dir string) {
			git("checkout", "-q", "master")
			writeIn(t, dir, "db/migrate/20261130000000_add_owner_to_accounts.rb", "class AddOwnerToAccounts < ActiveRecord::Migration[7.1]; end\n")
			git("add", ".")
			git("commit", "-qm", "c2")
			git("checkout", "-q", "pr1")
			git("merge", "-q", "--no-ff", "-m", "Merge branch 'master' into pr1", "master")
			writeIn(t, dir, "app/controllers/widgets_controller.rb", "class WidgetsController; def create; end; end\n")
			git("add", ".")
			git("commit", "-qm", "B")
		}, both, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := hermetic(t)
			origin, a, b := ranOrigin(t, r, tc.push)
			got := ranStatus(t, r, origin, b)
			if got.State != StateOutdated || got.InTip != a || got.Behind != tc.behind || got.Ran != tc.ran {
				t.Fatalf("void: %s at %.7s, %d behind, ran %d (why %q); want outdated at A (%.7s), %d behind, ran %d",
					got.State, got.InTip, got.Behind, got.Ran, got.Why, a, tc.behind, tc.ran)
			}
			paths := append([]string{"app/controllers/widgets_controller.rb"}, tc.head...)
			if _, needed := DeployBeforeMerge(paths, []EnvStatus{got}); needed != (tc.ran == 0) {
				t.Errorf("DeployBeforeMerge needed %v, want %v", needed, tc.ran == 0)
			}
		})
	}
}

// ranScene is the fakes' PR #7 with p1 on void, by a merge void's newest
// successful deployment is, and p2 its head, which change the two
// migrations: GitHub's and the mirror's paths at the head name them and a
// controller, and so do the PR's paths at p1; between p1 and p2 only the
// controller changed. Every read the comparison needs works, unless a row
// takes it away.
func ranScene(t *testing.T) *scene {
	t.Helper()
	s := newScene(t)
	s.deployed(s.push(10*time.Minute, s.p1))
	paths := []string{"app/controllers/widgets_controller.rb", ranFirst, ranSecond}
	s.git.diffs["refs/heads/master..."+s.p2] = paths
	s.git.diffs["refs/heads/master..."+s.p1] = paths
	s.git.diffs[s.p1+"..."+s.p2] = []string{"app/controllers/widgets_controller.rb"}
	return s
}

// A comparison that cannot be read is no yes: each of its three reads
// failing (the head's paths, what changed since the older commit, the
// older commit's paths) leaves the env outdated with Ran 0, and the deploy
// needed as before. An env that holds no commit of the PR is none, needed as
// before. A Refresh within pathsRetry of a failed read reads nothing again,
// and one with every read kept reads nothing at all: the comparison costs
// git a read per commit, never one per Refresh.
func TestAComparisonThatCannotBeReadDoesNotSatisfyTheRule(t *testing.T) {
	t.Parallel()
	paths := []string{"app/controllers/widgets_controller.rb", ranFirst, ranSecond}
	t.Run("every read works", func(t *testing.T) {
		t.Parallel()
		s := ranScene(t)
		c := s.client()
		s.refresh(c, 7)
		got := one(c, s.pr())
		if got.State != StateOutdated || got.InTip != s.p1 || got.Ran != 2 {
			t.Fatalf("void: %s at %q, ran %d; want outdated at p1, ran 2", got.State, got.InTip, got.Ran)
		}
		if _, needed := DeployBeforeMerge(paths, []EnvStatus{got}); needed {
			t.Error("the deploy is needed though void ran the head's migrations")
		}
		before := s.git.n("ChangedPaths")
		s.now = s.now.Add(RefreshEvery)
		s.refresh(c, 7)
		if n := s.git.n("ChangedPaths") - before; n != 0 {
			t.Errorf("a second Refresh read %d diffs again, want none: each is kept while its commits are in use", n)
		}
		if got := one(c, s.pr()); got.Ran != 2 {
			t.Errorf("after the second Refresh: ran %d, want 2", got.Ran)
		}
	})
	for name, key := range map[string]func(s *scene) string{
		"the head's paths":                    func(s *scene) string { return "refs/heads/master..." + s.p2 },
		"what changed since the older commit": func(s *scene) string { return s.p1 + "..." + s.p2 },
		"the older commit's paths":            func(s *scene) string { return "refs/heads/master..." + s.p1 },
	} {
		t.Run(name+" fails", func(t *testing.T) {
			t.Parallel()
			s := ranScene(t)
			s.git.diffs[key(s)] = nil
			c := s.client()
			s.refresh(c, 7)
			got := one(c, s.pr())
			if got.State != StateOutdated || got.Ran != 0 {
				t.Fatalf("void: %s, ran %d; want outdated, ran 0", got.State, got.Ran)
			}
			if _, needed := DeployBeforeMerge(paths, []EnvStatus{got}); !needed {
				t.Error("the deploy is not needed though the comparison could not be read")
			}
			before := s.git.n("ChangedPaths")
			s.now = s.now.Add(RefreshEvery)
			s.refresh(c, 7)
			if n := s.git.n("ChangedPaths") - before; n != 0 {
				t.Errorf("a Refresh a minute later read %d diffs again, want none within pathsRetry", n)
			}
		})
	}
	t.Run("the env holds no commit of the PR", func(t *testing.T) {
		t.Parallel()
		s := newScene(t)
		s.git.diffs["refs/heads/master..."+s.p2] = paths
		c := s.client()
		s.refresh(c, 7)
		got := one(c, s.pr())
		if got.State != StateNone || got.Ran != 0 {
			t.Fatalf("void: %s, ran %d; want none", got.State, got.Ran)
		}
		if _, needed := DeployBeforeMerge(paths, []EnvStatus{got}); !needed {
			t.Error("the deploy is not needed though no env holds the PR")
		}
	})
}

// The migrations ran on an env only where a deploy of the merge that
// brought the older commit in succeeded: an env whose newest successful
// deployment holds that merge (it, or a later tip with the merge in its
// history) ran them, and satisfies the rule. One whose merge is on the
// branch but no successful deployment holds it (never deployed: the
// newest success is the tip before it; or its deploy failed, as when its
// ci.yml failed) did not run them, and one whose deployments are not
// readable cannot tell, nor can an env named otherwise than its branch
// (staging-void read as qa), whose deployments no Refresh reads: each
// keeps the deploy needed and Ran 0, and on void reads no diff. Before,
// such an env read "both migrations ran here".
func TestOnlyADeployedOlderCommitRanTheHeadsMigrations(t *testing.T) {
	t.Parallel()
	paths := []string{"app/controllers/widgets_controller.rb", ranFirst, ranSecond}
	for _, tc := range []struct {
		name string
		set  func(s *scene)
		env  Env // "" = void
		ran  int
	}{
		{"a later tip that holds the merge is deployed", func(s *scene) {
			s.deployed(s.push(5*time.Minute, s.commit(6*time.Minute, s.m1)))
		}, Env{}, 2},
		{"on the branch, never deployed", func(s *scene) {
			s.gh.deploys["void"] = nil
			s.deployed(s.s0)
		}, Env{}, 0},
		{"on the branch, its deploy failed", func(s *scene) {
			m := s.git.refs["refs/heads/staging-void"]
			s.gh.deploys["void"] = nil
			s.deployed(s.s0)
			s.gh.deploys["void"] = append([]Deployment{{ID: 9, SHA: m, Ref: m, CreatedAt: s.now.Add(-time.Minute)}}, s.gh.deploys["void"]...)
		}, Env{}, 0},
		{"the deployments are not readable", func(s *scene) {
			s.gh.deployErr["void"] = fmt.Errorf("gh api: HTTP 403: %w", ErrNotReadable)
		}, Env{}, 0},
		{"the env's deployments are not its branch's", func(*scene) {}, Env{Name: "qa", Branch: "staging-void"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := ranScene(t)
			tc.set(s)
			c := s.client()
			s.refresh(c, 7)
			got := c.Status(s.pr(), []Env{cmp.Or(tc.env, void)})[0]
			if got.State != StateOutdated || got.InTip != s.p1 || got.Ran != tc.ran || got.HeadMigrationsRan() != (tc.ran > 0) {
				t.Fatalf("void: %s at %q, ran %d; want outdated at p1, ran %d", got.State, got.InTip, got.Ran, tc.ran)
			}
			if _, needed := DeployBeforeMerge(paths, []EnvStatus{got}); needed != (tc.ran == 0) {
				t.Errorf("DeployBeforeMerge needed %v, want %v", needed, tc.ran == 0)
			}
			// what changed since the older commit is read for every outdated
			// env (EnvStatus.After); the comparison's own reads only where a
			// merge of the PR was deployed
			if n := s.git.n("ChangedPaths"); tc.ran == 0 && tc.env == (Env{}) && n != 1 {
				t.Errorf("%d diffs read for an env that deployed no merge of the PR, want what changed since alone", n)
			}
		})
	}
}

// A PR that changes no migration costs the comparison one read, the head's
// paths: nothing to compare, Ran 0. What changed since the older commit
// is read besides, once, for the env's facts (EnvStatus.After).
func TestAnOutdatedPRWithoutAMigrationReadsOnlyItsHeadsPaths(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	s.deployed(s.push(10*time.Minute, s.p1))
	s.git.diffs["refs/heads/master..."+s.p2] = []string{"app/controllers/widgets_controller.rb"}
	c := s.client()
	if err := c.Refresh(context.Background(), "acme/app", []OpenPR{{Number: 7, Base: "master"}}); err != nil {
		t.Fatal(err)
	}
	if got := one(c, s.pr()); got.State != StateOutdated || got.Ran != 0 {
		t.Errorf("void: %s, ran %d; want outdated, ran 0", got.State, got.Ran)
	}
	if n := s.git.n("ChangedPaths"); n != 2 {
		t.Errorf("%d diffs read, want the head's paths and what changed since the older commit", n)
	}
}

// The words of an env that ran the head's migrations at an older commit
// say the commit it holds, how far behind, and how many migrations ran
// there; an env that did not run them (ran 0) has none.
func TestRanWordsSayWhatTheEnvHoldsAndThatTheMigrationsRanThere(t *testing.T) {
	const sha = "5e6f7a8a0c0ffee0000000000000000000000000"
	for _, tc := range []struct {
		inTip       string
		behind, ran int
		want        string
	}{
		{sha, 1, 2, "holds 5e6f7a8, one commit behind; both migrations ran here"},
		{sha, 3, 1, "holds 5e6f7a8, 3 commits behind; its migration ran here"},
		{sha, 1, 4, "holds 5e6f7a8, one commit behind; all 4 migrations ran here"},
		{sha, 0, 2, "holds 5e6f7a8; both migrations ran here"},
		{"", 1, 2, "holds an older commit, one commit behind; both migrations ran here"},
		{sha, 1, 0, ""},
	} {
		if got := RanWords(tc.inTip, tc.behind, tc.ran); got != tc.want {
			t.Errorf("RanWords(%.7q, %d, %d) = %q, want %q", tc.inTip, tc.behind, tc.ran, got, tc.want)
		}
	}
}

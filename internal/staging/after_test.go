package staging

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// envA is the placeholder env of the rows that say what an env holds.
var envA = Env{Name: "a", Branch: "staging-a"}

// heldScene is the scene on envA with the PR's older commit p1 on it, by a
// merge its newest successful deployment holds, and what changed between
// p1 and the head p2 (nil: the read fails).
func heldScene(t *testing.T, since []string) *scene {
	t.Helper()
	s := newSceneOn(t, envA)
	s.deployed(s.push(10*time.Minute, s.p1))
	s.git.diffs[s.p1+"..."+s.p2] = since
	return s
}

// statusOn is the PR's status on the scene's env after a Refresh.
func statusOn(t *testing.T, s *scene) EnvStatus {
	t.Helper()
	c := s.client()
	s.refresh(c, 7)
	return c.Status(s.pr(), []Env{s.env})[0]
}

// An env that holds an older commit of the PR says what the commits after
// it change: the first three paths in byte order, how many there are, and
// that the diff was read. Before, the factory's cell said "outdated" and
// nothing of what the env lacks.
func TestAnOutdatedEnvSaysWhatTheCommitsAfterItChange(t *testing.T) {
	t.Parallel()
	got := statusOn(t, heldScene(t, []string{"spec/x_spec.rb", "app/x.rb", "app/views/x.html.erb", "lib/y.rb", "app/a.rb"}))
	if got.State != StateOutdated || got.Behind != 1 {
		t.Fatalf("a: %s, %d behind; want outdated, 1 behind", got.State, got.Behind)
	}
	if want := []string{"app/a.rb", "app/views/x.html.erb", "app/x.rb"}; !slices.Equal(got.After, want) || got.AfterN != 5 || !got.AfterRead {
		t.Errorf("after: %q (%d, read %v), want %q (5, read)", got.After, got.AfterN, got.AfterRead, want)
	}
	if len(got.AfterMigrations) != 0 {
		t.Errorf("migrations since: %q, want none", got.AfterMigrations)
	}
	if !got.InTipLive {
		t.Error("the older commit is not live, though the newest successful deployment holds its merge")
	}
}

// The migrations changed since the commit the env holds are listed, every
// one, whoever's they are: a migration of the PR's own or one a merge of
// the base brought (the reason's words tell them apart).
func TestTheMigrationsSinceTheHeldCommitAreListed(t *testing.T) {
	t.Parallel()
	const m = "db/migrate/20261201000000_add_x.rb"
	got := statusOn(t, heldScene(t, []string{"spec/x_spec.rb", m, "app/x.rb"}))
	if !slices.Equal(got.AfterMigrations, []string{m}) {
		t.Errorf("migrations since: %q, want %q", got.AfterMigrations, []string{m})
	}
	if got.AfterN != 3 || len(got.After) != 3 {
		t.Errorf("after: %q (%d), want all three", got.After, got.AfterN)
	}
}

// An env whose branch took the older commit's merge but whose newest
// successful deployment does not hold it (the merge was never deployed) is
// not live there and ran nothing.
func TestAnOutdatedEnvWhoseMergeWasNeverDeployedIsNotLive(t *testing.T) {
	t.Parallel()
	s := heldScene(t, []string{"app/x.rb"})
	s.gh.deploys[envA.Name] = nil
	s.deployed(s.s0)
	got := statusOn(t, s)
	if got.State != StateOutdated || got.InTipLive || got.Ran != 0 {
		t.Errorf("a: %s, live %v, ran %d; want outdated, not live, ran 0", got.State, got.InTipLive, got.Ran)
	}
	if !got.AfterRead || got.AfterN != 1 {
		t.Errorf("after: %q (%d, read %v), want the one path, read", got.After, got.AfterN, got.AfterRead)
	}
}

// Deployments that cannot be read cannot say the older commit is live, nor
// can those of another env: one named otherwise than its branch, whose
// deployments no Refresh reads (the branch's own env's deployed the
// merge).
func TestAnOutdatedEnvWithUnreadableDeploymentsIsNotLive(t *testing.T) {
	t.Parallel()
	s := heldScene(t, []string{"app/x.rb"})
	s.gh.deployErr[envA.Name] = fmt.Errorf("gh api: HTTP 403: %w", ErrNotReadable)
	if got := statusOn(t, s); got.State != StateOutdated || got.InTipLive {
		t.Errorf("a: %s, live %v; want outdated, not live", got.State, got.InTipLive)
	}
	s = heldScene(t, []string{"app/x.rb"})
	c := s.client()
	s.refresh(c, 7)
	if got := c.Status(s.pr(), []Env{{Name: "b", Branch: envA.Branch}})[0]; got.State != StateOutdated || got.InTipLive {
		t.Errorf("b on %s: %s, live %v; want outdated, not live", envA.Branch, got.State, got.InTipLive)
	}
}

// A diff that cannot be read says nothing of what changed since: no paths,
// no count, not read. A later Refresh within pathsRetry reads it no more.
func TestAFailedDiffReadLeavesTheAfterFactsUnread(t *testing.T) {
	t.Parallel()
	s := heldScene(t, nil)
	c := s.client()
	s.refresh(c, 7)
	got := c.Status(s.pr(), []Env{envA})[0]
	if got.State != StateOutdated || got.AfterRead || got.After != nil || got.AfterN != 0 || got.AfterMigrations != nil {
		t.Errorf("a: %s, after %q (%d, read %v), migrations %q; want outdated with nothing read", got.State, got.After,
			got.AfterN, got.AfterRead, got.AfterMigrations)
	}
	before := s.git.n("ChangedPaths")
	s.now = s.now.Add(RefreshEvery)
	s.refresh(c, 7)
	if n := s.git.n("ChangedPaths") - before; n != 0 {
		t.Errorf("a Refresh a minute later read %d diffs again, want none within pathsRetry", n)
	}
}

// The latest env is live; one the head is pushed to but no deployment
// holds is not.
func TestALatestEnvIsLiveAndAPushedOneIsNot(t *testing.T) {
	t.Parallel()
	s := newSceneOn(t, envA)
	s.deployed(s.push(10*time.Minute, s.p2))
	if got := statusOn(t, s); got.State != StateLatest || !got.InTipLive || got.AfterRead {
		t.Errorf("a: %s, live %v, after read %v; want latest, live, nothing after", got.State, got.InTipLive, got.AfterRead)
	}
	s = newSceneOn(t, envA)
	s.deployed(s.s0)
	s.push(5*time.Minute, s.p2)
	if got := statusOn(t, s); got.State != StatePushed || got.InTipLive {
		t.Errorf("a: %s, live %v; want pushed, not live", got.State, got.InTipLive)
	}
}

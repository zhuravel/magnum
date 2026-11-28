package engine

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/staging"
)

// The tick keeps each staging env as its repository's last Refresh read it
// (KVStagingEnvs): when its branch's tip was made, when its newest
// deployment was and when the first push since it was, from the read the
// daemon already makes, so the factory screen tells an env that takes
// pushes and records no deployment with no read of GitHub of its own.
// Until the repository's first Refresh in this daemon returns, the entries
// a restart left stand; an env whose deployments are not readable is left
// out; the record is written when it changes, never on every tick.
func TestTheTickKeepsEachStagingEnvsLastPushAndDeployment(t *testing.T) {
	now := time.Date(2026, 11, 26, 21, 0, 0, 0, time.UTC)
	f := &fakeStaging{gate: make(chan struct{}), envReads: map[string][]staging.EnvRead{"talkable/talkable": {
		{Env: staging.Env{Name: "void", Branch: "staging-void"}, TipAt: now.Add(-time.Hour), DeployedAt: now.Add(-6 * 24 * time.Hour),
			FirstPushAt: now.Add(-2 * time.Hour), Readable: true},
		{Env: staging.Env{Name: "bart", Branch: "staging-bart"}, TipAt: now.Add(-time.Hour)},
	}}}
	h := newHarness(t, withStagings(f))
	left := `[{"repo":"talkable/talkable","env":"bastion","tip_at":"2026-11-20T10:00:00Z","deployed_at":"2026-11-20T09:00:00Z"}]`
	if err := h.st.SetKV(h.ctx, KVStagingEnvs, left); err != nil {
		t.Fatal(err)
	}
	h.open(prSpec{n: 1, head: "aaa1111"})
	h.stagingTick()
	awaitRefreshes(t, f, 1)
	h.stagingTick()
	if v, _ := h.kvOf(KVStagingEnvs); v != left {
		t.Fatalf("before the first Refresh returned the record is %s, want the one a restart left", v)
	}
	close(f.gate)
	h.e.stagingWG.Wait()
	h.stagingTick()
	v, _ := h.kvOf(KVStagingEnvs)
	got := ParseStagingEnvs(v)
	want := []StagingEnvRead{{Repo: "talkable/talkable", Env: "void", TipAt: now.Add(-time.Hour), DeployedAt: now.Add(-6 * 24 * time.Hour),
		FirstPushAt: now.Add(-2 * time.Hour)}}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("record %s, want %+v (bart's deployments are not readable)", v, want)
	}
	if !got[0].Stalled(now) {
		t.Errorf("void, first pushed 2 h ago with no deployment for six days, is not stalled")
	}

	// Written when it changes: more ticks with the same reads leave the
	// record as the first write made it, its time included.
	written := kvUpdatedAt(t, h, KVStagingEnvs)
	h.advance(time.Minute)
	h.stagingTick()
	h.stagingTick()
	if at := kvUpdatedAt(t, h, KVStagingEnvs); at != written {
		t.Errorf("the record was written again with the same reads: updated %s, then %s", written, at)
	}
}

// kvUpdatedAt is when key's value was last written in h's registry.
func kvUpdatedAt(t *testing.T, h *harness, key string) string {
	t.Helper()
	var at string
	if err := h.st.DB().QueryRowContext(h.ctx, "SELECT updated_at FROM kv WHERE key = ?", key).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// An env is stalled only when nothing deploys it: its newest deployment is
// over a day old and a push since it is older than the deploy's own bound
// (StagingStallGrace, twice the confirm step's 50 minutes). A deploy on its
// normal path to an env idle for days (pushed 5 minutes ago, its CI and the
// deployment still to come) is no stall; the first push since, not the
// newest, starts the grace, so a later push never hides a stall; a push
// with a deployment after it, and an env with no deployment listed, are
// none.
func TestAStagingEnvStallsOnlyPastTheDeploysOwnBound(t *testing.T) {
	now := time.Date(2026, 11, 26, 21, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, c := range []struct {
		name    string
		r       StagingEnvRead
		stalled bool
	}{
		{"a deploy on its way", StagingEnvRead{TipAt: now.Add(-5 * time.Minute), DeployedAt: now.Add(-2 * day), FirstPushAt: now.Add(-5 * time.Minute)}, false},
		{"first pushed 2 h ago, pushed again since", StagingEnvRead{TipAt: now.Add(-5 * time.Minute), DeployedAt: now.Add(-2 * day),
			FirstPushAt: now.Add(-2 * time.Hour)}, true},
		{"a day-old push with a deployment after it", StagingEnvRead{TipAt: now.Add(-31 * time.Hour), DeployedAt: now.Add(-30 * time.Hour)}, false},
		{"deployed within the day", StagingEnvRead{TipAt: now.Add(-time.Hour), DeployedAt: now.Add(-2 * time.Hour), FirstPushAt: now.Add(-time.Hour)}, false},
		{"no deployment listed", StagingEnvRead{TipAt: now.Add(-3 * time.Hour)}, false},
	} {
		if got := c.r.Stalled(now); got != c.stalled {
			t.Errorf("%s: stalled %v, want %v", c.name, got, c.stalled)
		}
	}
}

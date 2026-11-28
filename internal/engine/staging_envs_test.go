package engine

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/staging"
)

// The tick keeps each staging env as its repository's last Refresh read it
// (KVStagingEnvs): when its branch's tip was made and when its newest
// deployment was, from the read the daemon already makes, so the factory
// screen tells an env that takes pushes and records no deployment with no
// read of GitHub of its own. Until the repository's first Refresh in this
// daemon returns, the entries a restart left stand; an env whose
// deployments are not readable is left out. Stalled is a day with no
// deployment after a push.
func TestTheTickKeepsEachStagingEnvsLastPushAndDeployment(t *testing.T) {
	now := time.Date(2026, 11, 26, 21, 0, 0, 0, time.UTC)
	f := &fakeStaging{gate: make(chan struct{}), envReads: map[string][]staging.EnvRead{"talkable/talkable": {
		{Env: staging.Env{Name: "void", Branch: "staging-void"}, TipAt: now.Add(-time.Hour), DeployedAt: now.Add(-6 * 24 * time.Hour), Readable: true},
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
	want := []StagingEnvRead{{Repo: "talkable/talkable", Env: "void", TipAt: now.Add(-time.Hour), DeployedAt: now.Add(-6 * 24 * time.Hour)}}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("record %s, want %+v (bart's deployments are not readable)", v, want)
	}
	if !got[0].Stalled(now) {
		t.Errorf("void, pushed an hour ago with no deployment for six days, is not stalled")
	}
	for _, r := range []StagingEnvRead{
		{TipAt: now.Add(-time.Hour), DeployedAt: now.Add(-2 * time.Hour)},               // deployed within the day
		{TipAt: now.Add(-3 * 24 * time.Hour), DeployedAt: now.Add(-2 * 24 * time.Hour)}, // no push since its deployment
		{TipAt: now.Add(-time.Hour)}, // no deployment listed
	} {
		if r.Stalled(now) {
			t.Errorf("%+v is stalled", r)
		}
	}
}

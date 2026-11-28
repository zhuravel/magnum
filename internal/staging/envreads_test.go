package staging

import (
	"testing"
	"time"
)

// An environment as the last Refresh read it, from that read alone: when
// its branch's tip was made, when its newest deployment was created,
// whatever its status, and when the first push after that deployment was, so a reader tells an environment that took pushes
// but records no deployment (Jenkins stuck) with no GitHub call of its own.
// An env with no branch is left out; before a Refresh, and once the read is
// stale, there is none.
func TestEnvReadsSayTheTipAndTheNewestDeployment(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	bart := Env{Name: "bart", Branch: "staging-bart"}
	if got := s.client().EnvReads("acme/app", []Env{void}); got != nil {
		t.Fatalf("EnvReads before a Refresh = %+v, want none", got)
	}
	first := s.push(3*time.Hour, s.p1)
	merge := s.push(20*time.Minute, s.p2)
	s.gh.deploys["void"] = []Deployment{
		{ID: 2, SHA: s.s0, Ref: s.s0, CreatedAt: s.now.Add(-2 * 24 * time.Hour)}, // no success status: it counts all the same
		{ID: 1, SHA: s.s0, Ref: s.s0, CreatedAt: s.now.Add(-6 * 24 * time.Hour), Success: true},
	}
	c := s.client()
	s.refresh(c, 7)
	got := c.EnvReads("acme/app", []Env{void, bart})
	if len(got) != 1 {
		t.Fatalf("EnvReads = %+v, want void alone (the remote has no staging-bart)", got)
	}
	r := got[0]
	if r.Env != void || !r.Readable || !r.TipAt.Equal(s.git.commits[merge].At) || !r.DeployedAt.Equal(s.now.Add(-2*24*time.Hour)) {
		t.Errorf("void read %+v, want the tip's time %v and the newest deployment's %v", r, s.git.commits[merge].At, s.now.Add(-2*24*time.Hour))
	}
	if !r.FirstPushAt.Equal(s.git.commits[first].At) {
		t.Errorf("void's first push since its deployment %v, want the older of the two pushes since, %v", r.FirstPushAt, s.git.commits[first].At)
	}
	s.now = s.now.Add(StaleAfter + time.Second)
	if got := c.EnvReads("acme/app", []Env{void}); got != nil {
		t.Errorf("EnvReads of a stale read = %+v, want none", got)
	}
}

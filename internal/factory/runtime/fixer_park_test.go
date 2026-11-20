package runtime

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// ParkLeft parks the fixer an earlier loop left once nobody is at work in
// it, through the real park (agents.Manager.Park: its conversation kept):
// while its run is in flight it names the fixer at work, and while you
// are in its pane it names you, parking nothing either time. It parks the
// PR's own fixer alone: another PR's session in the same checkout stays
// live. A fixer of another identity than the new loop's is Renewed, and a
// work with no live fixer parks nothing.
func TestParkLeftParksTheIdleFixerAloneAndWaitsForWhoeverIsAtWork(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	g.startFixerTurn(5, 7) // the earlier loop's, as fixer-app, its run in flight
	left := FixerLeft{Work: 5, Key: "example/shop#7", Role: g.fixerRole("other-app")}
	if got, err := g.r.ParkLeft(g.ctx, left); err != nil || got.Parked || got.AtWork != config.FactoryFixerRole || got.You {
		t.Fatalf("ParkLeft while the fixer's run works = %+v, %v; want the fixer at work, nothing parked", got, err)
	}
	g.endFixerTurn(5, "fix-conversation")
	pr, err := fixRowIn(g.ctx, g.st, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.st.UpdatePR(g.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", g.clock.Now()) }); err != nil {
		t.Fatal(err)
	}
	if got, err := g.r.ParkLeft(g.ctx, left); err != nil || got.Parked || !got.You {
		t.Fatalf("ParkLeft while you are in the fixer's pane = %+v, %v; want you, nothing parked", got, err)
	}
	if s := g.fixerLive(5); s.State != store.SessionLive {
		t.Fatalf("the fixer is %s while you are in its pane, want live", s.State)
	}
	g.clock.Add(g.cfg.Daemon.HumanCooldown.Duration + time.Second)
	old := g.fixerLive(5)
	other, err := g.st.CreateSession(g.ctx, store.Session{PRID: g.owner().ID, Role: "fx-writer", State: store.SessionLive, Cwd: new(g.copy)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := g.r.ParkLeft(g.ctx, left)
	if err != nil || !got.Parked || !got.Renewed || got.AtWork != "" {
		t.Fatalf("ParkLeft with nobody at work = %+v, %v; want it parked, renewed (another identity)", got, err)
	}
	if s, err := g.st.SessionByID(g.ctx, old.ID); err != nil || s.State != store.SessionParked || store.Deref(s.SessionID) != "fix-conversation" {
		t.Fatalf("the earlier fixer is %s (%v), want parked with its conversation kept", s.State, err)
	}
	if s, err := g.st.SessionByID(g.ctx, other.ID); err != nil || s.State != store.SessionLive {
		t.Fatalf("another PR's session in the checkout is %s (%v), want still live", s.State, err)
	}
	if got, err := g.r.ParkLeft(g.ctx, left); err != nil || got.Parked {
		t.Fatalf("ParkLeft with no live fixer = %+v, %v; want nothing parked, no error", got, err)
	}
	if got, err := g.r.ParkLeft(g.ctx, FixerLeft{Work: 6, Key: "example/shop#8"}); err != nil || got.Parked {
		t.Fatalf("ParkLeft of a work with no owner row = %+v, %v; want nothing", got, err)
	}
}

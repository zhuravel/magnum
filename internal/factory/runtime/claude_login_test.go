package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
)

// A changed Claude account lifts the factory's Claude usage pause (the old
// account's limit); the same account read again lifts nothing.
func TestAChangedClaudeLoginLiftsTheFactorysClaudeUsagePause(t *testing.T) {
	g := newRig(t)
	g.mu.Lock()
	g.claudeFP = "acct-a"
	g.mu.Unlock()
	g.r.checkLogin(g.ctx) // the first read: kept, nothing lifted
	g.r.pause(g.ctx, agents.KindClaude, pauseUsage, g.clock.Now().Add(72*time.Hour))
	g.clock.Add(loginEvery)
	g.r.checkLogin(g.ctx)
	if g.r.paused(agents.KindClaude) == nil {
		t.Fatal("the same Claude account lifted the usage pause")
	}
	g.mu.Lock()
	g.claudeFP = "acct-b"
	g.mu.Unlock()
	g.clock.Add(loginEvery)
	g.r.checkLogin(g.ctx)
	if w := g.r.paused(agents.KindClaude); w != nil {
		t.Fatalf("another Claude account kept the old one's usage pause: %v", w)
	}
}

// A click in Slack switched the account of a CLI (Deps.AccountSwitched, from
// magnum's registry): the factory's older usage pause of that kind lifts,
// also while no login shows the new account; a newer one, another kind's and
// a login hold stay, and a read that fails lifts nothing.
func TestASwitchFromSlackLiftsTheFactorysOlderUsagePauseAlone(t *testing.T) {
	g := newRig(t)
	switched, fails := map[string]time.Time{}, errors.New("no registry")
	g.r.d.AccountSwitched = func(_ context.Context, kind string) (time.Time, bool, error) { return switched[kind], false, fails }
	look := func() (claude, codex bool) {
		g.clock.Add(loginEvery)
		g.r.checkLogin(g.ctx)
		return g.r.paused(agents.KindClaude) != nil, g.r.paused(agents.KindCodex) != nil
	}
	g.r.pause(g.ctx, agents.KindClaude, pauseUsage, g.clock.Now().Add(72*time.Hour))
	g.r.pause(g.ctx, agents.KindCodex, pauseUsage, g.clock.Now().Add(72*time.Hour))
	switched[agents.KindClaude] = g.clock.Now().Add(-time.Second)
	if claude, codex := look(); !claude || !codex {
		t.Error("a read that fails lifted a pause")
	}
	fails = nil
	if claude, codex := look(); !claude || !codex {
		t.Error("a switch from before the pause lifted it")
	}
	switched[agents.KindClaude] = g.clock.Now()
	if claude, codex := look(); claude || !codex {
		t.Errorf("after the switch Claude is paused: %v, Codex: %v; want Codex alone", claude, codex)
	}
	g.r.pause(g.ctx, agents.KindClaude, pauseLogin, g.clock.Now().Add(72*time.Hour))
	switched[agents.KindClaude] = g.clock.Now().Add(time.Second)
	g.clock.Add(time.Minute)
	g.r.checkSwitched(g.ctx)
	if g.r.paused(agents.KindClaude) == nil {
		t.Error("a switch lifted a login hold")
	}
}

// A login hold after a switch from Slack is of the new account: the login that
// shows then lifts none, and one that somebody changed by hand does.
func TestTheLoginOfASwitchFromSlackLiftsNoLoginHold(t *testing.T) {
	g := newRig(t)
	var at time.Time
	g.r.d.AccountSwitched = func(context.Context, string) (time.Time, bool, error) { return at, false, nil }
	look := func(login string) bool {
		g.mu.Lock()
		g.claudeFP = login
		g.mu.Unlock()
		g.r.checkClaudeLogin(g.ctx)
		return g.r.paused(agents.KindClaude) != nil
	}
	look("acct-a")
	at = g.clock.Now()
	g.clock.Add(time.Minute)
	g.r.pause(g.ctx, agents.KindClaude, pauseLogin, g.clock.Now().Add(72*time.Hour))
	if !look("acct-b") {
		t.Error("the switch's login lifted the hold")
	}
	if look("acct-c") {
		t.Error("another account later left the hold")
	}
}

// The login that shows after a switch from Slack is the switch's: it lifts
// only a usage pause from before it, and while the switch runs none. The next
// change is somebody's own, and lifts whatever pause there is.
func TestTheLoginOfASwitchFromSlackLiftsNoNewerPause(t *testing.T) {
	for _, kind := range []string{agents.KindClaude, agents.KindCodex} {
		g := newRig(t)
		var at time.Time
		runs := false
		g.r.d.AccountSwitched = func(_ context.Context, k string) (time.Time, bool, error) {
			if k != kind {
				return time.Time{}, false, nil
			}
			return at, runs, nil
		}
		look := func(login string) bool {
			g.mu.Lock()
			g.claudeFP, g.loginFP = login, login
			g.mu.Unlock()
			g.clock.Add(loginEvery)
			g.r.checkLogin(g.ctx)
			return g.r.paused(kind) != nil
		}
		look("acct-a")
		runs = true
		g.clock.Add(time.Minute)
		began := g.clock.Now()
		g.clock.Add(time.Second)
		g.r.pause(g.ctx, kind, pauseUsage, g.clock.Now().Add(72*time.Hour)) // the new account's, while clauth still works
		if !look("acct-b") {
			t.Errorf("%s: a login lifted the pause while the switch runs", kind)
		}
		at, runs = began, false
		for range 2 {
			if !look("acct-b") {
				t.Errorf("%s: the switch's login lifted the pause that began after it", kind)
			}
		}
		if look("acct-c") {
			t.Errorf("%s: another account later left the pause", kind)
		}
	}
}

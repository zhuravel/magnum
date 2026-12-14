package runtime

import (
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

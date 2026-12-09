package runtime

import (
	"errors"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// AskWalk makes the PR work's fix row when the work has none (your own PR
// whose fix never claimed a checkout), as the copies' claim makes it, then
// asks the walker on it as AskFix does; a row that is there keeps its head.
func TestAskWalkMakesTheFixRowAWorkLacks(t *testing.T) {
	g := newRig(t)
	w := registry.PRWork{ID: 12, Repo: "example/shop", Number: 77}
	head := "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	pane, err := g.r.AskWalk(g.ctx, w, head, g.role(askFixRole), askFixPrompt, t.TempDir(), nil)
	if err != nil || pane == "" {
		t.Fatalf("AskWalk = %q, %v", pane, err)
	}
	pr, err := fixRowIn(g.ctx, g.st, 12)
	if err != nil || pr.HeadSHA != head || pr.URL != "https://github.com/example/shop/pull/77" {
		t.Fatalf("the fix row %+v (%v), want one at the PR's head", pr, err)
	}
	if s := g.h.startCalls(); len(s) != 1 || s[0].Name != askFixAgent(12, askFixRole) {
		t.Fatalf("agents started %+v, want the walker on the fix row", s)
	}

	g2 := newRig(t)
	w2, _ := g2.askFixWork(7, 41)
	if _, err := g2.r.AskWalk(g2.ctx, w2, head, g2.role(askFixRole), askFixPrompt, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	if pr, err := fixRowIn(g2.ctx, g2.st, 7); err != nil || pr.HeadSHA == head {
		t.Fatalf("the claim's fix row %+v (%v), want its head kept", pr, err)
	}
}

// AskFixAgain sends its text to the live walker on the fix row, and to no
// session when none is live.
func TestAskFixAgainNudgesTheLiveWalkerOnly(t *testing.T) {
	g := newRig(t)
	w, _ := g.askFixWork(7, 41)
	err := g.r.AskFixAgain(g.ctx, w, g.role(askFixRole), "write the verdict again")
	if err == nil || !strings.Contains(err.Error(), "no live session") {
		t.Fatalf("AskFixAgain with no session = %v, want a refusal", err)
	}
	if _, err := g.r.AskFix(g.ctx, w, g.role(askFixRole), askFixPrompt, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	if err := g.r.AskFixAgain(g.ctx, w, g.role(askFixRole), "write the verdict again"); err != nil {
		t.Fatal(err)
	}
	if p := g.h.promptTexts(); len(p) != 2 || p[1] != "write the verdict again" {
		t.Fatalf("prompts %q, want the ask's, then the nudge", p)
	}
	none := registry.PRWork{ID: 99, Repo: "example/shop", Number: 5}
	if err := g.r.AskFixAgain(g.ctx, none, g.role(askFixRole), "x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("AskFixAgain of a work with no fix row = %v, want store.ErrNotFound", err)
	}
}

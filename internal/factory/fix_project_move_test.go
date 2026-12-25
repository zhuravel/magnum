package factory

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// A move of a fix checkout parks the live fixer that reloads the project
// config before HEAD moves, never after: the settings and hooks a push to
// the PR brings would load in the session that runs. One that cannot be
// parked now holds the move, HEAD where it was, as a wait that costs
// nothing; a park that fails otherwise fails the move (real git).
func TestAMoveOfAFixCheckoutParksTheFixerThatReloadsItsConfigFirst(t *testing.T) {
	r := newFixRig(t, 2, 0)
	shop := r.addShop()
	r.pushPR(shop, 5, "fix.txt", "v1\n")
	w := r.prWork("example/shop", 5)
	fc := r.claimFix(w)
	clone := filepath.Join(r.root, "shop")
	merge := r.mergeOnPR(shop, clone, 5, "2026_12_25_000000")

	r.parkReloading = func() ([]string, error) {
		return nil, fmt.Errorf("agents: park sessions of pr 5: fixer works: %w", agents.ErrBusy)
	}
	_, err := r.c.MoveFix(r.ctx, w, merge)
	if !errors.Is(err, ErrPaneInCopy) || !strings.Contains(claimWaitWhat(err), "reloads the checkout's project config") {
		t.Fatalf("MoveFix with a fixer that cannot be parked = %v (wait %q), want a wait that says why", err, claimWaitWhat(err))
	}
	r.parkReloading = func() ([]string, error) { return nil, errors.New("no conversation to resume") }
	if _, err := r.c.MoveFix(r.ctx, w, merge); err == nil || claimWaitWhat(err) != "" {
		t.Fatalf("MoveFix after a park that failed = %v, want a failure, no wait", err)
	}
	if got, _ := r.head(fc.Path); got != fc.Head {
		t.Fatalf("the held move left the checkout at %s, want it still at %s", got, fc.Head)
	}

	var at string
	r.parkReloading = func() ([]string, error) {
		at, _ = r.head(fc.Path)
		return []string{config.FactoryFixerRole}, nil
	}
	if moved, err := r.c.MoveFix(r.ctx, w, merge); err != nil || moved.Head != merge {
		t.Fatalf("MoveFix = %+v, %v; want the checkout at the merge", moved, err)
	}
	if at != fc.Head {
		t.Errorf("the fixer was parked with HEAD at %q, want %s, before the move", at, fc.Head)
	}
}

// A push that brings project config of the fixer's agent and conflicts with
// the held commits is not the fixer's to merge while its session reloads
// that config: its own `git merge` would bring the push's hooks under it.
// The cycle ends with the held commits kept. Any other conflict is the
// fixer's, and so is this one when its session never loaded the config.
func TestAConflictingPushOfProjectConfigIsNotMergedInALiveFixer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reloads []string
		changed string
		asked   bool
	}{
		{"its config, loaded", []string{config.KindClaude}, ".claude/settings.json", false},
		{"instructions below the root", []string{config.KindClaude}, "app/CLAUDE.md", false},
		{"other files", []string{config.KindClaude}, "app/models/offer.rb", true},
		{"its config, left out", nil, ".claude/settings.json", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCarryRig(t, cleanRound)
			w, run := r.start()
			r.rt.mu.Lock()
			r.rt.fixReloads = tc.reloads
			r.rt.mu.Unlock()
			r.git.set(func(g *fakeMergeGit) {
				g.conflicts = []string{"app/models/offer.rb"}
				g.changed = []string{"README.md", tc.changed}
			})
			r.setPRHead(theirHead, nil)
			r.heldTurn(run, headB)
			if n := len(r.continues()); (n == 1) != tc.asked || n > 1 {
				t.Fatalf("later turns %q, want the fixer asked to merge: %v", r.continues(), tc.asked)
			}
			if tc.asked {
				return
			}
			if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
				t.Errorf("the loop is %s, want held for you", got)
			}
			if evs := r.eventsWith("fix.needs_you", "changes the project config its fixer's session reloads"); len(evs) != 1 {
				t.Errorf("fix.needs_you %+v, want the reason", r.events(0, "fix.needs_you"))
			}
			if got := r.git.heldRefs()[shopClone+" "+fixKeptRef(7, headB)]; got != headB {
				t.Errorf("the held head's ref is at %q, want it kept", got)
			}
		})
	}
}

// The checkout's move to the daemon's merge of the parent waits when
// something holds it, after the merge went out: the loop claims its checkout
// again, at the merge GitHub has, and its fixer starts from it. It failed.
func TestAHeldMoveToTheParentsMergeWaitsAndClaimsAgain(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	r.copies.mu.Lock()
	r.copies.fix.moveErr = fmt.Errorf("move pr-7: %w: the fixer could not be parked", ErrPaneInCopy)
	r.copies.mu.Unlock()
	r.fixes.handOver(shopPR)
	w := r.queueFix(shopPR, headA)
	for range 4 {
		r.fixTick()
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the loop is %s while the move is held, want fixing", got)
	}
	if evs := r.eventsWith("fix.waits", "the fixer could not be parked"); len(evs) != 1 {
		t.Errorf("fix.waits %+v, want the held move said once", r.events(0, "fix.waits"))
	}
	r.copies.mu.Lock()
	r.copies.fix.moveErr = nil
	r.copies.fix.claimed.Head = parentMerge // the claim fetches GitHub's head
	r.copies.mu.Unlock()
	r.clock.Add(2 * time.Minute)
	for range 4 {
		r.fixTick()
	}
	if commits, pushes := r.git.made(); len(commits) != 1 || len(pushes) != 1 {
		t.Fatalf("commits %v, pushes %v; want the one merge", commits, pushes)
	}
	if moves := r.copies.fixMoves(); !slices.Equal(moves, []string{parentMerge, parentMerge}) {
		t.Errorf("moves %v, want the held one and its next try", moves)
	}
	if turn, ok, _ := r.e.readTurn(r.work(w.ID)); !ok || turn.HeadBefore != parentMerge {
		t.Errorf("the fixer's turn %+v, %v; want it from the merge", turn, ok)
	}
}

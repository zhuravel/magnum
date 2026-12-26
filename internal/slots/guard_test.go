package slots

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

func TestGuardHerdrCases(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	pr := h.pr(h.repo().ID, 7, h.shaPR7, store.PRQueued)
	if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: store.RoleCodexReview,
		HerdrWorkspaceID: new("wOurs"), HerdrPaneID: new("wOurs:p3"), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(sl.Path, "app", "models")
	busy := herdr.ProcessInfo{ShellPID: 10, ForegroundPGID: 22, Foreground: []herdr.Process{{PID: 22, Name: "ruby", Argv: []string{"bin/rails", "c"}}}}

	cases := []struct {
		name   string
		panes  []herdr.Pane
		agents []herdr.AgentInfo
		procs  map[string]herdr.ProcessInfo
		snapEr error
		hold   string // "" = allowed
		isErr  bool
	}{
		{name: "empty session"},
		{
			name:   "foreign agent working",
			panes:  []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Cwd: sl.Path, Agent: "codex", AgentStatus: herdr.StatusWorking}},
			agents: []herdr.AgentInfo{{PaneID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusWorking, Cwd: sl.Path}},
			hold:   HoldForeignAgent,
		},
		{
			name:   "foreign agent blocked in a subdirectory",
			agents: []herdr.AgentInfo{{PaneID: "w1:p1", Name: "bohdan", Agent: "claude", AgentStatus: herdr.StatusBlocked, Cwd: sub}},
			hold:   HoldForeignAgent,
		},
		{
			// A human's idle session still holds the slot.
			name:   "foreign agent idle",
			panes:  []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Cwd: sl.Path, Agent: "codex", AgentStatus: herdr.StatusIdle}},
			agents: []herdr.AgentInfo{{PaneID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusIdle, Cwd: sl.Path}},
			procs:  map[string]herdr.ProcessInfo{"w1:p1": busy},
			hold:   HoldForeignAgent,
		},
		{
			name:  "idle agent pane missing from the agents list",
			panes: []herdr.Pane{{ID: "w1:p4", WorkspaceID: "w1", Cwd: sub, Agent: "claude"}},
			hold:  HoldForeignAgent,
		},
		{
			name:   "magnum agent working",
			panes:  []herdr.Pane{{ID: "w2:p1", WorkspaceID: "w2", Cwd: sl.Path, Agent: "codex", AgentStatus: herdr.StatusWorking}},
			agents: []herdr.AgentInfo{{PaneID: "w2:p1", Name: "mg-talkable-7-judge", Agent: "codex", AgentStatus: herdr.StatusWorking, Cwd: sl.Path}},
		},
		{
			name:  "shell running a foreground process",
			panes: []herdr.Pane{{ID: "w1:p2", WorkspaceID: "w1", Cwd: sub, AgentStatus: herdr.StatusUnknown}},
			procs: map[string]herdr.ProcessInfo{"w1:p2": busy},
			hold:  HoldForegroundProcess,
		},
		{
			name:  "idle shell",
			panes: []herdr.Pane{{ID: "w1:p2", WorkspaceID: "w1", Cwd: sl.Path, AgentStatus: herdr.StatusUnknown}},
		},
		{
			name:  "foreground cwd under the slot",
			panes: []herdr.Pane{{ID: "w1:p2", WorkspaceID: "w1", Cwd: "/tmp", ForegroundCwd: sl.Path}},
			procs: map[string]herdr.ProcessInfo{"w1:p2": busy},
			hold:  HoldForegroundProcess,
		},
		{
			name:   "sibling slot with a shared prefix is ignored",
			panes:  []herdr.Pane{{ID: "w1:p2", WorkspaceID: "w1", Cwd: sl.Path + "0"}},
			agents: []herdr.AgentInfo{{PaneID: "w1:p9", Agent: "codex", AgentStatus: herdr.StatusWorking, Cwd: sl.Path + "0/x"}},
			procs:  map[string]herdr.ProcessInfo{"w1:p2": busy},
		},
		{
			name:  "pane of a magnum session",
			panes: []herdr.Pane{{ID: "wOurs:p3", WorkspaceID: "wOurs", Cwd: sl.Path}},
			procs: map[string]herdr.ProcessInfo{"wOurs:p3": busy},
		},
		{
			name:  "other pane in a magnum workspace",
			panes: []herdr.Pane{{ID: "wOurs:p9", WorkspaceID: "wOurs", Cwd: sl.Path}},
			procs: map[string]herdr.ProcessInfo{"wOurs:p9": busy},
		},
		{name: "herdr unavailable", snapEr: herdr.ErrUnavailable, isErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.snap = herdr.Snapshot{Panes: tc.panes, Agents: tc.agents}
			h.snapErr = tc.snapEr
			h.procs = tc.procs
			if h.procs == nil {
				h.procs = map[string]herdr.ProcessInfo{}
			}
			err := h.m.Guard(h.ctx, sl)
			switch {
			case tc.isErr:
				var hold ErrHold
				if err == nil || errors.As(err, &hold) {
					t.Fatalf("err = %v, want a non-hold error", err)
				}
				if !errors.Is(err, herdr.ErrUnavailable) {
					t.Fatalf("err = %v, want it to wrap herdr.ErrUnavailable", err)
				}
			case tc.hold == "":
				if err != nil {
					t.Fatalf("Guard: %v", err)
				}
			default:
				wantHold(t, err, tc.hold)
				// Live holds are transient: nothing is persisted as hold_reason.
				if got := h.slot(sl.Name); got.HoldReason != nil {
					t.Fatalf("hold_reason persisted for a transient hold: %q", *got.HoldReason)
				}
			}
		})
	}
}

func TestGuardHeadDriftPersistsHold(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.claimedCheckout(8, h.shaPR8)
	if store.Deref(sl.CheckedOutSHA) != h.shaPR8 {
		t.Fatalf("checked_out_sha = %v", store.Deref(sl.CheckedOutSHA))
	}
	if err := h.m.Guard(h.ctx, sl); err != nil {
		t.Fatalf("Guard on a clean checkout: %v", err)
	}
	// Someone commits in the slot.
	writeFile(t, filepath.Join(sl.Path, "README"), "human edit\n")
	gitT(t, sl.Path, "commit", "--quiet", "-am", "human")

	hold := wantHold(t, h.m.Guard(h.ctx, sl), HoldHeadDrift)
	if !strings.Contains(hold.Detail, h.shaPR8[:7]) {
		t.Fatalf("detail %q does not name the expected sha", hold.Detail)
	}
	got := h.slot(sl.Name)
	if store.Deref(got.HoldReason) != HoldHeadDrift {
		t.Fatalf("hold_reason = %q, want head_drift", store.Deref(got.HoldReason))
	}
	// The persisted hold keeps refusing, and blocks claims.
	wantHold(t, h.m.Guard(h.ctx, got), HoldHeadDrift)

	// Unpin acknowledges the drift: hold cleared, HEAD becomes the new baseline.
	if err := h.m.Unpin(h.ctx, got); err != nil {
		t.Fatal(err)
	}
	got = h.slot(sl.Name)
	if got.HoldReason != nil || got.Pinned {
		t.Fatalf("after Unpin: hold=%v pinned=%v", store.Deref(got.HoldReason), got.Pinned)
	}
	head := gitT(t, sl.Path, "rev-parse", "HEAD")
	if store.Deref(got.CheckedOutSHA) != head {
		t.Fatalf("checked_out_sha = %s, want new HEAD %s", store.Deref(got.CheckedOutSHA), head)
	}
	if err := h.m.Guard(h.ctx, got); err != nil {
		t.Fatalf("Guard after Unpin: %v", err)
	}
}

// A HEAD that is the PR's pushed head is no drift: on 2026-10-17 a fix ended
// "needs your call", the operator went on in the pane and pushed, and the
// next round's setup held the slot for head_drift though that commit was
// already the PR's head on GitHub (two forced reviews, two releases and an
// unpin, 41 minutes). The guard records such a HEAD as checked out when the
// tree is clean and nothing is unpushed; a HEAD that is not the PR's head,
// an unpushed commit or a dirty tree still holds.
func TestAHeadThatIsThePRsPushedHeadIsNoDrift(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pushed bool // a remote-tracking ref holds the new HEAD
		prHead bool // the PR's row has the new HEAD as its head
		dirty  bool // a tracked file changed since
		hold   bool
	}{
		{"the PR's pushed head on a clean tree", true, true, false, false},
		{"not the PR's head", true, false, false, true},
		{"unpushed", false, true, false, true},
		{"a dirty tree", true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			sl, _ := h.claimedCheckout(8, h.shaPR8)
			head := humanCommit(t, sl.Path)
			if tc.pushed { // what the push leaves: origin's branch at HEAD
				gitT(t, sl.Path, "update-ref", "refs/remotes/origin/feature-8", head)
			}
			if tc.prHead { // the poll read the push
				h.pr(h.repo().ID, 8, head, store.PRQueued)
			}
			if tc.dirty {
				writeFile(t, filepath.Join(sl.Path, "README"), "still editing\n")
			}
			err := h.m.Guard(h.ctx, h.slot(sl.Name))
			got := h.slot(sl.Name)
			if tc.hold {
				wantHold(t, err, HoldHeadDrift)
				if store.Deref(got.CheckedOutSHA) != h.shaPR8 {
					t.Fatalf("checked_out_sha = %s, want magnum's checkout kept", store.Deref(got.CheckedOutSHA))
				}
				return
			}
			if err != nil {
				t.Fatalf("Guard = %v, want the pushed head taken", err)
			}
			if store.Deref(got.CheckedOutSHA) != head || got.HoldReason != nil {
				t.Fatalf("checked_out_sha = %s hold %v; want %s recorded, no hold", store.Deref(got.CheckedOutSHA), store.Deref(got.HoldReason), head)
			}
			if !h.hasEvent("slot.head_recorded") {
				t.Fatal("no slot.head_recorded event")
			}
		})
	}
}

// Unpin clears the last_error the hold wrote ("slots: held: …", which
// `magnum slots` shows), and only that: another failure stays until the next
// operation clears it.
func TestUnpinClearsTheHoldsLastError(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.claimedCheckout(8, h.shaPR8)
	humanCommit(t, sl.Path)
	wantHold(t, h.m.Guard(h.ctx, sl), HoldHeadDrift)
	if got := h.slot(sl.Name); !strings.Contains(store.Deref(got.LastError), "held: head_drift") {
		t.Fatalf("last_error = %q, want the hold", store.Deref(got.LastError))
	}
	if err := h.m.Unpin(h.ctx, h.slot(sl.Name)); err != nil {
		t.Fatal(err)
	}
	if got := h.slot(sl.Name); got.LastError != nil || got.HoldReason != nil {
		t.Fatalf("after Unpin: last_error %q hold %v", store.Deref(got.LastError), store.Deref(got.HoldReason))
	}

	const other = "slots: deps review1: bundle install: exit 1"
	if err := h.st.UpdateSlotFields(h.ctx, sl.ID, func(u *store.SlotUpdate) {
		u.Set("pinned", true)
		u.Set("last_error", other)
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Unpin(h.ctx, h.slot(sl.Name)); err != nil {
		t.Fatal(err)
	}
	if got := h.slot(sl.Name); store.Deref(got.LastError) != other || got.Pinned {
		t.Fatalf("after Unpin: last_error %q pinned %v; want the failure kept", store.Deref(got.LastError), got.Pinned)
	}
}

func TestGuardUnpushedCommitsOnFreeSlot(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	if err := h.m.Guard(h.ctx, sl); err != nil {
		t.Fatalf("Guard on a fresh slot: %v", err)
	}
	writeFile(t, filepath.Join(sl.Path, "README"), "human edit\n")
	gitT(t, sl.Path, "commit", "--quiet", "-am", "human")
	wantHold(t, h.m.Guard(h.ctx, sl), HoldUnpushed)
	if got := h.slot(sl.Name); store.Deref(got.HoldReason) != HoldUnpushed {
		t.Fatalf("hold_reason = %q", store.Deref(got.HoldReason))
	}
	// A held slot is not claimable.
	pr := h.pr(h.repo().ID, 7, h.shaPR7, store.PRQueued)
	if _, err := h.m.Claim(h.ctx, pr, h.pool); !errors.Is(err, ErrNoFreeSlot) {
		t.Fatalf("Claim of a held slot: err = %v, want ErrNoFreeSlot", err)
	}
}

// Release resets the placeholder branch (git switch -C) wherever HEAD is, so a
// free slot whose HEAD sits on a pushed commit but whose placeholder branch
// holds local commits must be held, or the reset would orphan them.
func TestGuardUnpushedCommitsOnPlaceholderBranch(t *testing.T) {
	// parkHead commits on the placeholder branch, then detaches HEAD onto the
	// pushed base, leaving that commit reachable only from the branch.
	parkHead := func(t *testing.T, h *harness, sl store.Slot) string {
		t.Helper()
		writeFile(t, filepath.Join(sl.Path, "README"), "human edit\n")
		gitT(t, sl.Path, "commit", "--quiet", "-am", "human")
		gitT(t, sl.Path, "switch", "--quiet", "--detach", "origin/"+h.pool.Base)
		return placeholder(sl)
	}

	t.Run("held", func(t *testing.T) {
		h := newHarness(t)
		sl := h.provisioned(1)
		branch := parkHead(t, h, sl)
		if n, err := h.m.git.Unpushed(h.ctx, sl.Path); err != nil || n != 0 {
			t.Fatalf("Unpushed(HEAD) = %d, %v; the fixture needs a pushed HEAD", n, err)
		}
		hold := wantHold(t, h.m.Guard(h.ctx, sl), HoldUnpushed)
		if !strings.Contains(hold.Detail, "branch "+branch) || !strings.Contains(hold.Detail, "1 commit(s)") {
			t.Fatalf("detail %q does not name the branch and its commits", hold.Detail)
		}
		if got := h.slot(sl.Name); store.Deref(got.HoldReason) != HoldUnpushed {
			t.Fatalf("hold_reason = %q, want %q", store.Deref(got.HoldReason), HoldUnpushed)
		}
		// Release refuses before it resets (and so before it orphans the commit).
		if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "test"); err == nil {
			t.Fatal("Release of a slot with an unpushed placeholder branch succeeded")
		}
		if gitT(t, sl.Path, "rev-list", "--count", "origin/"+h.pool.Base+".."+branch) != "1" {
			t.Fatal("the placeholder branch lost its commit")
		}
	})

	t.Run("branch gone", func(t *testing.T) {
		h := newHarness(t)
		sl := h.provisioned(1)
		branch := parkHead(t, h, sl)
		gitT(t, sl.Path, "branch", "-D", "--quiet", branch)
		if err := h.m.Guard(h.ctx, sl); err != nil {
			t.Fatalf("Guard with no placeholder branch: %v", err)
		}
	})

	t.Run("branch pushed", func(t *testing.T) {
		h := newHarness(t)
		sl := h.provisioned(1)
		branch := placeholder(sl)
		gitT(t, sl.Path, "switch", "--quiet", "--detach", "origin/"+h.pool.Base)
		if err := h.m.Guard(h.ctx, sl); err != nil {
			t.Fatalf("Guard with %s at the pushed base: %v", branch, err)
		}
	})

	t.Run("HEAD on the branch costs one rev-list", func(t *testing.T) {
		h := newHarness(t)
		sl := h.provisioned(1)
		h.run.reset()
		if err := h.m.Guard(h.ctx, sl); err != nil {
			t.Fatalf("Guard on a fresh slot: %v", err)
		}
		if got := len(h.run.gitCalls("rev-list")); got != 1 {
			t.Fatalf("rev-list ran %d times, want 1 (HEAD is the placeholder branch)", got)
		}
	})
}

func TestGuardPinnedAndManualHold(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	if err := h.m.Pin(h.ctx, sl); err != nil {
		t.Fatal(err)
	}
	wantHold(t, h.m.Guard(h.ctx, sl), HoldPinned)
	if err := h.m.Unpin(h.ctx, sl); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Guard(h.ctx, sl); err != nil {
		t.Fatalf("Guard after Unpin: %v", err)
	}
	if err := h.st.UpdateSlotFields(h.ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("hold_reason", "manual") }); err != nil {
		t.Fatal(err)
	}
	wantHold(t, h.m.Guard(h.ctx, sl), "manual")
}

// A review request hands a pinned slot back with ClearPin: the pin goes, a
// hold a guard persisted (a person's changes, commits or drift) stays, so the
// guard still refuses the slot and the head stays where the person left it.
func TestClearPinKeepsAPersistedHold(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	if err := h.m.Pin(h.ctx, sl); err != nil {
		t.Fatal(err)
	}
	if err := h.st.UpdateSlotFields(h.ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("hold_reason", HoldDirtyWorktree) }); err != nil {
		t.Fatal(err)
	}
	before := h.slot(sl.Name)
	if err := h.m.ClearPin(h.ctx, before); err != nil {
		t.Fatal(err)
	}
	after := h.slot(sl.Name)
	if after.Pinned || store.Deref(after.HoldReason) != HoldDirtyWorktree || store.Deref(after.CheckedOutSHA) != store.Deref(before.CheckedOutSHA) {
		t.Fatalf("after ClearPin: pinned %v hold %q checked_out %q (was %q)", after.Pinned, store.Deref(after.HoldReason),
			store.Deref(after.CheckedOutSHA), store.Deref(before.CheckedOutSHA))
	}
	wantHold(t, h.m.Guard(h.ctx, after), HoldDirtyWorktree)

	// Without a hold, the slot goes back to automation.
	if err := h.m.Unpin(h.ctx, after); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Pin(h.ctx, after); err != nil {
		t.Fatal(err)
	}
	if err := h.m.ClearPin(h.ctx, h.slot(sl.Name)); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Guard(h.ctx, h.slot(sl.Name)); err != nil {
		t.Fatalf("Guard after ClearPin of a slot without a hold: %v", err)
	}
}

func TestGuardMissingDirectorySkipsGit(t *testing.T) {
	h := newHarness(t)
	sl := store.Slot{Name: "ghost", Path: filepath.Join(h.root, "nope"), CheckedOutSHA: new(h.shaPR7)}
	if err := h.m.Guard(h.ctx, sl); err != nil {
		t.Fatalf("Guard on a missing dir: %v", err)
	}
}

// A human's agent in the PR's herdr workspace holds the slot even when its
// cwd is elsewhere; a workspace of another PR does not.
func TestGuardForeignAgentInThePRWorkspace(t *testing.T) {
	h := newHarness(t)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	other := h.pr(h.repo().ID, 7, h.shaPR7, store.PRQueued)
	for _, s := range []store.Session{
		{PRID: pr.ID, Role: store.RoleCodexReview, HerdrWorkspaceID: new("wPR8"), HerdrPaneID: new("wPR8:p1"), State: store.SessionLive},
		{PRID: other.ID, Role: store.RoleCodexReview, HerdrWorkspaceID: new("wPR7"), HerdrPaneID: new("wPR7:p1"), State: store.SessionLive},
	} {
		if _, err := h.st.CreateSession(h.ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	elsewhere := filepath.Join(h.root, "elsewhere")
	for _, tc := range []struct {
		ws   string
		hold bool
	}{{"wPR8", true}, {"wPR7", false}, {"w1", false}} {
		h.snap = herdr.Snapshot{
			Panes:  []herdr.Pane{{ID: tc.ws + ":p2", WorkspaceID: tc.ws, Cwd: elsewhere, Agent: "claude"}},
			Agents: []herdr.AgentInfo{{PaneID: tc.ws + ":p2", WorkspaceID: tc.ws, Agent: "claude", Name: "example", Cwd: elsewhere}},
		}
		err := h.m.Guard(h.ctx, sl)
		if !tc.hold {
			if err != nil {
				t.Fatalf("%s: Guard: %v", tc.ws, err)
			}
			continue
		}
		hold := wantHold(t, err, HoldForeignAgent)
		if !strings.Contains(hold.Detail, "workspace wPR8") {
			t.Fatalf("detail %q does not name the workspace", hold.Detail)
		}
		// The agents list may miss it: the pane alone holds too.
		h.snap.Agents = nil
		wantHold(t, h.m.Guard(h.ctx, sl), HoldForeignAgent)
	}
}

// GuardChanges is Guard without its look at HEAD (C1 of T3b's third check):
// a person's agent in the slot holds it, and the tracked changes in its tree
// are theirs too, saved as the slot's dirty_worktree hold, so they stay held
// once the person leaves and no later step discards them. A clean tree is a
// transient hold only, and a HEAD that moved is no reason to refuse or save
// anything.
func TestGuardChangesSavesDirtyWorktreeUnderALiveHold(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.claimedCheckout(8, h.shaPR8)
	person := herdr.Snapshot{
		Panes:  []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Cwd: sl.Path, Agent: "claude", AgentStatus: herdr.StatusIdle}},
		Agents: []herdr.AgentInfo{{PaneID: "w1:p1", Name: "alice", Agent: "claude", AgentStatus: herdr.StatusIdle, Cwd: sl.Path}},
	}

	// A clean tree: the person holds the slot while they are there, and
	// nothing is saved.
	h.snap = person
	wantHold(t, h.m.GuardChanges(h.ctx, sl), HoldForeignAgent)
	if got := h.slot(sl.Name); got.HoldReason != nil {
		t.Fatalf("hold_reason = %q on a clean tree, want none", store.Deref(got.HoldReason))
	}

	// A HEAD that moved is no reason to refuse once they left.
	h.snap = herdr.Snapshot{}
	moved := fixerCommit(t, sl.Path, "one")
	if err := h.m.GuardChanges(h.ctx, sl); err != nil {
		t.Fatalf("GuardChanges over a moved HEAD: %v", err)
	}
	if got := h.slot(sl.Name); got.HoldReason != nil || store.Deref(got.CheckedOutSHA) != h.shaPR8 {
		t.Fatalf("hold_reason %q, checked_out_sha %s: want nothing saved or recorded for HEAD %s", store.Deref(got.HoldReason),
			store.Deref(got.CheckedOutSHA), moved)
	}

	// Their tracked changes under the live hold are saved as the slot's hold.
	strayEdit(t, sl.Path)
	h.snap = person
	hold := wantHold(t, h.m.GuardChanges(h.ctx, sl), HoldDirtyWorktree)
	if !strings.Contains(hold.Detail, "1 tracked change") || !strings.Contains(hold.Detail, "alice") {
		t.Fatalf("detail %q names neither the changes nor the person", hold.Detail)
	}
	if got := h.slot(sl.Name); store.Deref(got.HoldReason) != HoldDirtyWorktree {
		t.Fatalf("hold_reason = %q, want the dirty worktree hold saved", store.Deref(got.HoldReason))
	}

	// They left: the hold stays, and so do their changes.
	h.snap = herdr.Snapshot{}
	wantHold(t, h.m.GuardChanges(h.ctx, sl), HoldDirtyWorktree)
	if !strings.Contains(readFile(t, filepath.Join(sl.Path, "Gemfile.lock")), "stray") {
		t.Fatal("the person's change is gone")
	}
}

func TestChangesOf(t *testing.T) {
	entries := []gitx.StatusEntry{
		{X: ' ', Y: 'M', Path: "db/schema.rb"},
		{X: '?', Y: '?', Path: "notes with space.txt"},
		{X: 'R', Y: ' ', Path: "new.rb", OrigPath: "old.rb"},
		{X: '!', Y: '!', Path: "tmp/cache"},
		{X: 'A', Y: ' ', Path: "added.rb"},
	}
	ch := changesOf(entries)
	// A rename counts once, by its destination; ignored files not at all.
	if want := []string{"db/schema.rb", "new.rb", "added.rb"}; !slices.Equal(ch.tracked, want) {
		t.Fatalf("tracked = %q, want %q", ch.tracked, want)
	}
	if want := []string{"notes with space.txt"}; !slices.Equal(ch.untracked, want) {
		t.Fatalf("untracked = %q, want %q", ch.untracked, want)
	}
	if got := ch.describe(false); got != "3 tracked change(s)" {
		t.Fatalf("describe(false) = %q", got)
	}
	if got := ch.describe(true); got != "3 tracked change(s) and 1 untracked file(s)" {
		t.Fatalf("describe(true) = %q", got)
	}
	if got := changesOf(nil); len(got.paths(true)) != 0 {
		t.Fatalf("empty status = %+v", got)
	}
}

// worktreeChanges runs gitx.StatusPaths on a real work tree: a rename (staged
// with git mv) is one tracked change, a new file and a wholly untracked
// directory are untracked, and an ignored file is not a change.
func TestWorktreeChangesReal(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	gitT(t, sl.Path, "mv", "README", "README.md")
	writeFile(t, filepath.Join(sl.Path, "notes with space.txt"), "x\n")
	writeFile(t, filepath.Join(sl.Path, "scratch", "a.txt"), "x\n")
	writeFile(t, filepath.Join(sl.Path, ".mise.local.toml"), "# ignored by the repo\n")
	h.run.reset()
	ch, err := h.m.worktreeChanges(h.ctx, sl.Path)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"README.md"}; !slices.Equal(ch.tracked, want) {
		t.Fatalf("tracked = %q, want %q", ch.tracked, want)
	}
	slices.Sort(ch.untracked)
	if want := []string{"notes with space.txt", "scratch/"}; !slices.Equal(ch.untracked, want) {
		t.Fatalf("untracked = %q, want %q", ch.untracked, want)
	}
	calls := h.run.gitCalls("status")
	if len(calls) != 1 || calls[0].Env["GIT_OPTIONAL_LOCKS"] != "0" || calls[0].Env["GIT_TERMINAL_PROMPT"] != "0" ||
		!slices.Equal(calls[0].Unset, gitx.ScrubbedEnv()) {
		t.Fatalf("status calls = %+v, want one read-only call with the scrubbed env", calls)
	}
}

// The local mise file magnum renders is its own: untracked when the PR's
// .gitignore names only the other spelling, it does not hold a per-PR
// worktree's removal after a human typed into the PR's panes. A file of the
// same name without magnum's marker does.
func TestRemovePRWorktreeGuardSkipsTheRenderedMiseFile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string // "" = as magnum rendered it
		held    bool
	}{
		{"rendered by magnum", "", false},
		{"without the marker", "[env]\nMINE = \"1\"\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPerPR(t, true)
			h := f.h
			writeFile(t, filepath.Join(f.main, MiseLocal), "[env]\nA = \"1\"\n")
			sl, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
			if err != nil {
				t.Fatal(err)
			}
			local := filepath.Join(sl.Path, MiseLocal)
			if tc.content != "" {
				writeFile(t, local, tc.content)
			}
			if ch, err := h.m.worktreeChanges(h.ctx, sl.Path); err != nil || !slices.Equal(ch.untracked, []string{MiseLocal}) {
				t.Fatalf("untracked = %q, %v; want only %s (the fixture's .gitignore names only %s)", ch.untracked, err, MiseLocal, MiseLocalDotted)
			}
			h.humanTyped(f.pr.ID, h.now.Add(time.Minute))
			err = h.m.RemovePRWorktree(h.ctx, h.slot(sl.Name), false)
			if tc.held {
				wantHold(t, err, HoldDirtyWorktree)
				if readFile(t, local) != tc.content {
					t.Fatal("the person's file was changed")
				}
				return
			}
			if err != nil {
				t.Fatalf("RemovePRWorktree: %v", err)
			}
			if got := h.slot(sl.Name); got.State != store.SlotRemoved || fsx.Exists(sl.Path) {
				t.Fatalf("state %s, directory left %v; want removed", got.State, fsx.Exists(sl.Path))
			}
		})
	}
}

// A pool slot's removal guard (untracked files counted) skips the local mise
// file magnum rendered under a spelling the checkout does not ignore, and
// still counts a file of that name without magnum's marker.
func TestRemoveGuardSkipsTheRenderedMiseFile(t *testing.T) {
	h := newHarness(t)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	if err := os.Rename(filepath.Join(h.main, MiseLocalDotted), filepath.Join(h.main, MiseLocal)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.renderMise(h.ctx, sl, h.pool); err != nil {
		t.Fatal(err)
	}
	if ch, err := h.m.worktreeChanges(h.ctx, sl.Path); err != nil || !slices.Equal(ch.untracked, []string{MiseLocal}) {
		t.Fatalf("untracked = %q, %v; want only %s", ch.untracked, err, MiseLocal)
	}
	h.humanTyped(pr.ID, h.now.Add(time.Minute))
	if err := h.m.removeGuard(h.ctx, h.slot(sl.Name), false); err != nil {
		t.Fatalf("removeGuard with magnum's rendered file: %v", err)
	}
	writeFile(t, filepath.Join(sl.Path, MiseLocal), "[env]\nMINE = \"1\"\n")
	hold := wantHold(t, h.m.removeGuard(h.ctx, h.slot(sl.Name), false), HoldDirtyWorktree)
	if !strings.Contains(hold.Detail, "1 untracked file(s)") {
		t.Fatalf("hold = %+v", hold)
	}
}

// The slot of a PR whose panes are on a destination the router could not
// list (herdr.Snapshot.Unlisted, the S13 review's P3-2) holds, as on a
// herdr that does not answer: an agent of yours in the PR's workspace there
// could not be seen. The slot of a PR whose panes are elsewhere goes on,
// another PR's panes there notwithstanding.
func TestGuardHoldsTheSlotOfAPRWhosePanesAreNotListed(t *testing.T) {
	h := newHarness(t)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	other := h.pr(h.repo().ID, 7, h.shaPR7, store.PRQueued)
	for _, s := range []store.Session{
		{PRID: pr.ID, Role: store.RoleCodexReview, HerdrWorkspaceID: new("wPR8"), HerdrPaneID: new("wPR8:p1"), State: store.SessionLive},
		{PRID: other.ID, Role: store.RoleCodexReview, HerdrWorkspaceID: new("rex:g7"), HerdrPaneID: new("rex:p7"), State: store.SessionLive},
	} {
		if _, err := h.st.CreateSession(h.ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	h.snap = herdr.Snapshot{Unlisted: []string{"rex:"}}
	if err := h.m.Guard(h.ctx, sl); err != nil {
		t.Fatalf("Guard of a slot whose PR's panes are listed, another PR's on Rex not: %v, want it to go on", err)
	}
	if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: store.RoleClaude, HerdrWorkspaceID: new("rex:g8"),
		HerdrPaneID: new("rex:p8"), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Guard(h.ctx, sl); !errors.Is(err, herdr.ErrUnavailable) || !strings.Contains(err.Error(), "rex:") {
		t.Fatalf("Guard of the slot of a PR on Rex while Rex is not listed = %v, want it held as unread, naming Rex", err)
	}
	h.snap = herdr.Snapshot{}
	if err := h.m.Guard(h.ctx, sl); err != nil {
		t.Fatalf("Guard once Rex is listed again: %v", err)
	}
}

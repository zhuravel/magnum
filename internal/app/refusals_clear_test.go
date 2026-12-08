package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// clearPR writes `magnum codex-flag clear`'s time for PR row pr in st:
// now.
func clearPR(t *testing.T, st *store.Store, pr store.PR) {
	t.Helper()
	if err := st.SetKV(context.Background(), store.KVPRCodexFlagCleared(pr.ID), store.FormatTime(time.Now())); err != nil {
		t.Fatal(err)
	}
}

// The T6 fix-4 review's P2-1: a clear by hand is the operator's word about
// the PR it names. `magnum codex-flag clear #8` passes over the sessions
// the rows of #8 hold (magnum's of #8, the factory's of #8's own task),
// never a session of the work a stack links to #8: magnum's sessions of
// #7 take #7's clear alone, and the factory's rows of the task below (A,
// #7's) take none. After #8's clear, a refusal there still refuses Codex
// on #8, on the review side (the gate, an eval replay's PRSessions) as on
// the factory side (task B's work, TaskSessions).
func TestAClearOfAStackedTasksPRNeverPassesOverTheWorkBelow(t *testing.T) {
	t.Run("the factory's session of the task below", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-2 * time.Hour)
		a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryStack(t, l, home, at, true)
		})
		agentstest.RefusedRollout(t, home, factorySID, at)
		ctx := t.Context()
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
		clearPR(t, a.Store, pr)
		err := a.Agents.WorkRefusal(ctx, pr.ID)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory || rerr.Role != "fx-cause" {
			t.Fatalf("the gate of #8 after #8's clear = %v, want A's fx-cause refusal", err)
		}
		for name, live := range map[string]*store.Store{"live": a.Store, "read only": nil} {
			ws, err := PRSessions(ctx, live, l, "talkable/talkable", 8)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Agents.ReadWork(ctx, ws); !errors.As(err, new(*agents.RefusedError)) {
				t.Fatalf("PRSessions of #8 (%s) after #8's clear, read: %v, want A's refusal", name, err)
			}
		}
		ws, err := TaskSessions(ctx, a.Store, l, 2)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Agents.ReadWork(ctx, ws); !errors.As(err, new(*agents.RefusedError)) {
			t.Fatalf("task B's work after #8's clear, read: %v, want A's refusal", err)
		}
	})
	t.Run("magnum's session of the task below's PR", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-2 * time.Hour)
		a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryStack(t, l, home, at, false)
		})
		ctx := t.Context()
		seven := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
		below := codexSession(t, a.Store, seven, "codex-judge", reviewSID, home, at)
		agentstest.RefusedRollout(t, home, reviewSID, at)
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
		clearPR(t, a.Store, pr)
		err := a.Agents.WorkRefusal(ctx, pr.ID)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryReview || rerr.Linked != "talkable/talkable#7" ||
			rerr.Session != below.ID {
			t.Fatalf("the gate of #8 after #8's clear = %v, want the refusal of #7's codex-judge, named so", err)
		}
		for name, live := range map[string]*store.Store{"live": a.Store, "read only": nil} {
			ws, err := PRSessions(ctx, live, l, "talkable/talkable", 8)
			if err != nil {
				t.Fatal(err)
			}
			err = a.Agents.ReadWork(ctx, ws)
			if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Linked != "talkable/talkable#7" {
				t.Fatalf("PRSessions of #8 (%s) after #8's clear, read: %v, want #7's refusal, named so", name, err)
			}
		}
		clearPR(t, a.Store, seven) // #7's own clear passes over #7's sessions
		if err := a.Agents.WorkRefusal(ctx, pr.ID); err != nil {
			t.Fatalf("the gate of #8 after #7's clear = %v, want none", err)
		}
	})
	t.Run("the factory's session of the PR's own task", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-2 * time.Hour)
		a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryStack(t, l, home, at, false)
			st, err := store.Open(l.FactoryAgentsDB())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			codexSession(t, st, prRow(t, st, "magnum-factory", "talkable", "factory:task:2", 2), "fx-plan", factorySID, home, at)
		})
		agentstest.RefusedRollout(t, home, factorySID, at)
		ctx := t.Context()
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
		if err := a.Agents.WorkRefusal(ctx, pr.ID); !errors.As(err, new(*agents.RefusedError)) {
			t.Fatalf("the gate of #8 before its clear = %v, want B's fx-plan refusal", err)
		}
		clearPR(t, a.Store, pr)
		if err := a.Agents.WorkRefusal(ctx, pr.ID); err != nil {
			t.Fatalf("the gate of #8 after #8's clear = %v, want none: #8's clear passes over #8's own task's sessions", err)
		}
	})
}

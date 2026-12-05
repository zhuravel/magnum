package factory

import (
	"fmt"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// The start settles the delivery records its agents left open
// (runtime.Runtime.ReconcileRecords) once, right before it reads the
// ledger's prompts of unknown delivery, so those reads find each record as
// the transcript left it.
func TestTheStartSettlesTheDeliveryRecordsBeforeTheLedgersReads(t *testing.T) {
	h := newHarness(t)
	h.stage(config.FactoryStageAgents, idleStage)
	active := h.task("PR-12401", registry.TaskActive, "investigate")
	a, err := h.reg.BeginAttempt(h.ctx, active.ID, "investigate")
	if err != nil {
		t.Fatal(err)
	}
	e, err := h.reg.AppendLedger(h.ctx, registry.LedgerEntry{TaskID: active.ID, AttemptID: a.ID, Role: "fx-repro", RunID: "run-9",
		Hash: runtime.PromptHash("reproduce the bug"), Text: "reproduce the bug"})
	if err != nil {
		t.Fatal(err)
	}
	h.restart()
	h.startup()
	calls := h.rt.callList()
	h.rt.mu.Lock()
	records, at := h.rt.records, h.rt.recordsAt
	h.rt.mu.Unlock()
	if records != 1 || at != slices.Index(calls, fmt.Sprintf("reconcile %d", e.ID)) {
		t.Fatalf("the records were settled %d times, after %d of the calls %q; want once, right before the ledger's read", records, at, calls)
	}
}

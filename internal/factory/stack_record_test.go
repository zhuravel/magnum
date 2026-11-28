package factory

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
)

// The rows of a stack whose request ends failed after the stack took (the
// review of 956779fc, P3-1): the request handled again for a pair already
// stacked is done, and the stack's record in the registry names the pair
// whatever the request's end.

// recordHarness is the harness on a registry file the test can reach with
// its own SQL (db), and tasks A (key ka, at its ready card) and B (key kb,
// at its investigation) of one repository.
func recordHarness(t *testing.T, ka, kb string) (h *harness, db *sql.DB, a, b registry.Task) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "factory.db")
	h = newHarness(t, func(d *Deps) { d.Registry = registrytest.OpenFile(t, path, registry.Options{Clock: d.Clock}) })
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a = h.kindTask(ka, "bug", "ready")
	h.taskFile(a.ID, readyCardFile, `{"revision": 1, "head": "`+headA+`"}`)
	b = h.kindTask(kb, "bug", "investigate")
	return h, db, a, b
}

// loseStackAnswers makes every completion of a stack request fail, as a
// write the disk refuses does: the request stays pending.
func loseStackAnswers(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TRIGGER lose_stack_answers BEFORE UPDATE ON requests WHEN OLD.kind = 'stack' AND NEW.state <> 'pending'
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
}

// dropHeld removes the held.json files of tasks ids.
func (h *harness) dropHeld(ids ...int64) {
	h.t.Helper()
	for _, id := range ids {
		if err := os.Remove(filepath.Join(h.layout.FactoryTaskDir(id), heldFile)); err != nil {
			h.t.Fatal(err)
		}
	}
}

// A stack request whose answer was lost (its completion failed once) is
// handled again at the next pass of the requests and answered done, the
// stack standing, never refused as stacked already; with both held.json
// files gone, a mark of A still reaches B.
func TestAStackRequestHandledAgainAfterALostAnswerIsDone(t *testing.T) {
	h, db, a, b := recordHarness(t, "PR-12720", "PR-12721")
	loseStackAnswers(t, db)
	id, err := h.reg.EnqueueRequest(h.ctx, ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"})
	if err != nil {
		t.Fatal(err)
	}
	h.e.handleRequests(h.ctx)
	if q := h.request(id); q.State != registry.RequestPending {
		t.Fatalf("the request %s after its completion failed, want it pending", q.State)
	}
	if _, ok := readStack(h.layout.FactoryTaskDir(b.ID)); !ok {
		t.Fatal("the stack did not take before its completion failed")
	}
	execSQL(t, db, `DROP TRIGGER lose_stack_answers`)
	h.e.handleRequests(h.ctx)
	if q := h.request(id); q.State != registry.RequestDone || !strings.Contains(q.Result, "PR-12721 is stacked on PR-12720 already") {
		t.Fatalf("the request handled again: %s %q, want it done, the stack standing", q.State, q.Result)
	}
	h.dropHeld(a.ID, b.ID)
	if err := h.e.markCodexNever(h.ctx, h.reload(a.ID), "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B is not marked in the call that marked A")
	}
}

// A stack whose request never ends done (every completion fails) stays
// linked by its record in the registry: with both held.json files gone, a
// mark of B reaches A, which B is stacked on, in the same call.
func TestAStackWhoseRequestNeverEndsDoneStaysLinkedByItsRecord(t *testing.T) {
	h, db, a, b := recordHarness(t, "PR-12722", "PR-12723")
	loseStackAnswers(t, db)
	id, err := h.reg.EnqueueRequest(h.ctx, ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"})
	if err != nil {
		t.Fatal(err)
	}
	h.e.handleRequests(h.ctx)
	if q := h.request(id); q.State == registry.RequestDone {
		t.Fatal("the request ended done: its completion was to fail")
	}
	h.dropHeld(a.ID, b.ID)
	if err := h.e.markCodexNever(h.ctx, h.reload(b.ID), "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !h.reload(a.ID).CodexNever {
		t.Fatal("A, which B is stacked on, is not marked in the call that marked B: the stack's record does not name the pair")
	}
}

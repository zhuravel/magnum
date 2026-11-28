package factory

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// The rows of a stack's record left begun (the review of e12e4c74, P3-3 and
// P3-4): a begun record links the pair as an ended one does, a start ends
// it once its request no longer runs and says so once, and the record links
// both ways.

// failStackRecords makes every end of a stack's record fail, as a write
// the disk refuses does: the record stays begun.
func failStackRecords(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TRIGGER fail_stack_records BEFORE UPDATE ON effects WHEN OLD.kind = 'stack_link' AND NEW.state <> 'begin'
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
}

// stackLeftBegun sends the stack of task b on task a while its record
// cannot be ended (failStackRecords) and answers it: both links are
// written, and the record is left begun. It returns the request's id.
func (h *harness) stackLeftBegun(db *sql.DB, a, b registry.Task) int64 {
	h.t.Helper()
	failStackRecords(h.t, db)
	id, err := h.reg.EnqueueRequest(h.ctx, ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"})
	if err != nil {
		h.t.Fatal(err)
	}
	h.e.handleRequests(h.ctx)
	if ef := h.effect(stackLinkKey(b.ID, a.ID)); ef.State != registry.EffectBegin {
		h.t.Fatalf("the stack's record is %s, want it left begun", ef.State)
	}
	return id
}

// effect is the effect under key as the registry holds it.
func (h *harness) effect(key string) registry.Effect {
	h.t.Helper()
	ef, err := h.reg.EffectByKey(h.ctx, key)
	if err != nil {
		h.t.Fatal(err)
	}
	return ef
}

// startWords are task id's effect events that name the record key.
func (h *harness) startWords(id int64, key string) []registry.Event {
	h.t.Helper()
	var out []registry.Event
	for _, ev := range h.events(id, "effect") {
		if strings.Contains(ev.Text, key) {
			out = append(out, ev)
		}
	}
	return out
}

// A stack refused because its record cannot be written says that the two
// are linked already and that a stack sent again takes, never "move it
// aside"; its record left begun, with both held.json files gone, still
// links the pair: a mark of either reaches the other in the same call.
func TestABegunStackRecordLinksThePairWithBothHeldJSONGone(t *testing.T) {
	for _, marked := range []string{"A", "B"} {
		t.Run(marked+" marked", func(t *testing.T) {
			h, db, a, b := recordHarness(t, "PR-12754", "PR-12755")
			q := h.request(h.stackLeftBegun(db, a, b))
			if q.State != registry.RequestFailed || !strings.Contains(q.Result, "the stack's record cannot be written") ||
				!strings.Contains(q.Result, "so they stay linked; send the stack again") || strings.Contains(q.Result, "move it aside") {
				t.Fatalf("the stack request: %s %q, want it refused with the record's own words", q.State, q.Result)
			}
			if _, ok := readStack(h.layout.FactoryTaskDir(b.ID)); ok {
				t.Fatal("stack.json was written by a stack whose record failed")
			}
			h.dropHeld(a.ID, b.ID)
			mark, other := a, b
			if marked == "B" {
				mark, other = b, a
			}
			if err := h.e.markCodexNever(h.ctx, h.reload(mark.ID), "Codex refused round 1 of the local review"); err != nil {
				t.Fatal(err)
			}
			if !h.reload(other.ID).CodexNever {
				t.Fatalf("%s is not marked in the call that marked %s: the begun record does not link the pair", TaskKey(other), TaskKey(mark))
			}
		})
	}
}

// A begun record whose stack request ended (refused here) is ended at the
// start, said once, never again at the next start, and still links the
// pair once both held.json files are gone.
func TestABegunStackRecordWhoseRequestEndedIsEndedOnceAtTheStart(t *testing.T) {
	h, db, a, b := recordHarness(t, "PR-12756", "PR-12757")
	h.stackLeftBegun(db, a, b)
	execSQL(t, db, `DROP TRIGGER fail_stack_records`)
	key := stackLinkKey(b.ID, a.ID)
	h.e.openEffects(h.ctx)
	if ef := h.effect(key); ef.State != registry.EffectOK {
		t.Fatalf("the record is %s after the start, want it ended ok", ef.State)
	}
	if evs := h.startWords(b.ID, key); len(evs) != 1 || !strings.Contains(evs[0].Text,
		"its stack request no longer runs (it ended, or expired): the record is ended now") {
		t.Fatalf("the start's events %+v, want one saying the record is ended", evs)
	}
	h.e.openEffects(h.ctx)
	if evs := h.startWords(b.ID, key); len(evs) != 1 {
		t.Fatalf("the start's events %+v after a second start, want the record named once", evs)
	}
	h.dropHeld(a.ID, b.ID)
	if err := h.e.markCodexNever(h.ctx, h.reload(b.ID), "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !h.reload(a.ID).CodexNever {
		t.Fatal("A is not marked in the call that marked B: the ended record does not link the pair")
	}
}

// A begun record whose stack request is still pending is left begun at the
// start, with words naming the request; the request, taken again, ends it
// and stacks the two, and the next start names it no more.
func TestABegunStackRecordWhoseRequestIsPendingIsLeftToTheRequest(t *testing.T) {
	h, db, a, b := recordHarness(t, "PR-12758", "PR-12759")
	loseStackAnswers(t, db)
	id := h.stackLeftBegun(db, a, b)
	if q := h.request(id); q.State != registry.RequestPending {
		t.Fatalf("the request %s after its completion failed, want it pending", q.State)
	}
	key := stackLinkKey(b.ID, a.ID)
	execSQL(t, db, `DROP TRIGGER fail_stack_records`)
	h.e.openEffects(h.ctx)
	if ef := h.effect(key); ef.State != registry.EffectBegin {
		t.Fatalf("the record is %s after the start, want it left begun to its pending request", ef.State)
	}
	if evs := h.startWords(b.ID, key); len(evs) != 1 || !strings.Contains(evs[0].Text,
		fmt.Sprintf("its stack request %d is still pending, and ends the record", id)) {
		t.Fatalf("the start's events %+v, want one naming the pending request %d", evs, id)
	}
	execSQL(t, db, `DROP TRIGGER lose_stack_answers`)
	h.e.handleRequests(h.ctx)
	if q := h.request(id); q.State != registry.RequestDone {
		t.Fatalf("the request taken again: %s %q, want it done", q.State, q.Result)
	}
	if ef := h.effect(key); ef.State != registry.EffectOK {
		t.Fatalf("the record is %s after its request was taken again, want it ended ok", ef.State)
	}
	h.e.openEffects(h.ctx)
	if evs := h.startWords(b.ID, key); len(evs) != 1 {
		t.Fatalf("the start's events %+v after the request ended the record, want none more", evs)
	}
}

// The record links B to A too (the review of e12e4c74, P3-4): its request
// never ended done, B unstacked (stack.json removed) and B's held.json
// lost, a mark of A reaches B in the same call.
func TestAStackRecordLinksTheStackedTaskAfterItsUnstackAndLostHeldJSON(t *testing.T) {
	h, db, a, b := recordHarness(t, "PR-12760", "PR-12761")
	loseStackAnswers(t, db)
	id, err := h.reg.EnqueueRequest(h.ctx, ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"})
	if err != nil {
		t.Fatal(err)
	}
	h.e.handleRequests(h.ctx)
	if q := h.request(id); q.State == registry.RequestDone {
		t.Fatal("the request ended done: its completion was to fail")
	}
	if err := os.Remove(filepath.Join(h.layout.FactoryTaskDir(b.ID), stackFile)); err != nil {
		t.Fatal(err)
	}
	h.dropHeld(b.ID)
	if err := h.e.markCodexNever(h.ctx, h.reload(a.ID), "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B, unstacked from A with its held.json lost, is not marked in the call that marked A: the record does not link B to A")
	}
}

// A begun record whose stack request is still pending at the start but past
// its time-to-live (the review of 8983b56c, M8): the next pass of the
// requests lets it expire, so nothing would end the record; the start ends
// it, saying the request no longer runs.
func TestABegunStackRecordWhoseRequestOutlivedItsTimeIsEndedAtTheStart(t *testing.T) {
	h, db, a, b := recordHarness(t, "PR-12797", "PR-12798")
	loseStackAnswers(t, db)
	id := h.stackLeftBegun(db, a, b)
	if q := h.request(id); q.State != registry.RequestPending {
		t.Fatalf("the request %s after its completion failed, want it pending", q.State)
	}
	execSQL(t, db, `DROP TRIGGER fail_stack_records`)
	h.clock.Add(requestTTL + time.Minute)
	key := stackLinkKey(b.ID, a.ID)
	h.e.openEffects(h.ctx)
	if ef := h.effect(key); ef.State != registry.EffectOK {
		t.Fatalf("the record is %s after the start, want it ended: its request is past its time-to-live", ef.State)
	}
	if evs := h.startWords(b.ID, key); len(evs) != 1 || !strings.Contains(evs[0].Text,
		"its stack request no longer runs (it ended, or expired): the record is ended now") {
		t.Fatalf("the start's events %+v, want one saying the request no longer runs", evs)
	}
}

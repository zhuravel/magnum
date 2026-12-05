package runtime

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// The ledger reads the agents' delivery records of a prompt's run (by its
// hash) to tell a prompt never typed from one typed and not proven.

// recordOf writes the delivery record of text within the run of ledger
// entry e to role's session, in state (store.Delivery*).
func (g *rig) recordOf(e registry.LedgerEntry, role, text, state string) store.Delivery {
	g.t.Helper()
	s := g.session(role)
	d, err := g.st.OpenDelivery(g.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, RunID: &e.RunID,
		What: store.DeliverPrompt, Backend: "herdr", Pane: store.Deref(s.HerdrPaneID), Digest: PromptHash(text), Bytes: len(text)}, true)
	if err != nil {
		g.t.Fatal(err)
	}
	switch state {
	case store.DeliveryIntent:
	case store.DeliverySent:
		if err := g.st.DeliverySent(g.ctx, d.ID); err != nil {
			g.t.Fatal(err)
		}
	default:
		if err := g.st.SettleDelivery(g.ctx, d.ID, state, "", ""); err != nil {
			g.t.Fatal(err)
		}
	}
	return d
}

// The records' verdict on a prompt whose send said nothing certain: never
// typed (no) is DeliveredNo, proven (yes) DeliveredYes, typed and not
// proven (intent, sent, unknown, abandoned) DeliveredUnknown, and no record
// on herdr (shadow) DeliveredUnknown; a record of another text says nothing.
func TestTheLedgerReadsThePromptsDeliveryRecord(t *testing.T) {
	const text = "reproduce the bug"
	for _, c := range []struct {
		state, text, want string
	}{
		{store.DeliveryNo, text, registry.DeliveredNo},
		{store.DeliveryYes, text, registry.DeliveredYes},
		{store.DeliveryUnknown, text, registry.DeliveredUnknown},
		{store.DeliveryAbandoned, text, registry.DeliveredUnknown},
		{store.DeliveryIntent, text, registry.DeliveredUnknown},
		{store.DeliverySent, text, registry.DeliveredUnknown},
		{store.DeliveryNo, "another text", registry.DeliveredUnknown},
		{"", text, registry.DeliveredUnknown},
	} {
		t.Run(c.state+" "+c.text, func(t *testing.T) {
			g := newRig(t)
			g.launch("fx-repro")
			e := g.pendingPrompt("fx-repro", text, false)
			if c.state != "" {
				g.recordOf(e, "fx-repro", c.text, c.state)
			}
			if got := g.r.recorded(g.ctx, e.RunID, e.Hash); got != c.want {
				t.Fatalf("recorded = %s, want %s", got, c.want)
			}
		})
	}
}

// A send whose own bookkeeping failed after herdr took the prompt (the
// run's record of it refused) is delivered, as the prompt's record (acked)
// proves, never unknown.
func TestASendTheRecordProvesIsDeliveredDespiteItsError(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	if _, err := g.st.DB().ExecContext(g.ctx, "CREATE TRIGGER no_submit BEFORE UPDATE ON runs WHEN NEW.state <> 'pending' "+
		"BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-repro"), "reproduce the bug"); err == nil {
		t.Fatal("Send = nil, want the run's record error")
	}
	if got := g.ledger()[0].Delivered; got != registry.DeliveredYes {
		t.Fatalf("the entry is %s, want yes: the prompt's record proves it", got)
	}
}

// Letting a prompt of unknown delivery go settles its open record too,
// abandoned by you: where the records decide, the role's next prompt would
// wait for it otherwise.
func TestLettingAPromptGoSettlesItsRecord(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	text := "reproduce the bug"
	e := g.pendingPrompt("fx-repro", text, false)
	d := g.recordOf(e, "fx-repro", text, store.DeliveryUnknown)
	if n, err := g.r.LetGo(g.ctx, g.task, "fx-repro"); err != nil || n != 1 {
		t.Fatalf("LetGo = %d, %v", n, err)
	}
	got, err := g.st.DeliveryByID(g.ctx, d.ID)
	if err != nil || got.State != store.DeliveryAbandoned || store.Deref(got.Proof) != store.ProofOperator {
		t.Fatalf("record %+v (%v), want abandoned by you", got, err)
	}
}

// A prompt of unknown delivery whose record says it was never typed is no
// at the first read, with no second read RedeliverAfter later, and its run
// is abandoned: it may go again.
func TestAPromptItsRecordSaysWasNeverTypedIsNoAtOnce(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	text := "reproduce the bug"
	e := g.pendingPrompt("fx-repro", text, false)
	g.recordOf(e, "fx-repro", text, store.DeliveryNo)
	if got, err := g.r.Reconcile(g.ctx, e); err != nil || got != registry.DeliveredNo {
		t.Fatalf("Reconcile = %s, %v; want no at the first read", got, err)
	}
	if r := g.storeRun(e.RunID); r.State != store.RunAbandoned {
		t.Fatalf("run %s, want abandoned", r.State)
	}
}

// The factory's proof of a miss (two reads RedeliverAfter apart with no
// such turn) settles the prompt's open record no by the transcript too.
func TestTheProofOfAMissSettlesTheRecordNo(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.observe()
	text := "reproduce the bug"
	e := g.pendingPrompt("fx-repro", text, false)
	d := g.recordOf(e, "fx-repro", text, store.DeliverySent)
	g.writeTranscript("sid-1", assistantLine(e.Sent.Add(30*time.Second), "the agent wrote after the prompt left"))
	for range 3 {
		if _, err := g.r.Reconcile(g.ctx, e); err != nil {
			t.Fatal(err)
		}
		g.clock.Add(time.Minute)
	}
	if got := g.ledger()[0].Delivered; got != registry.DeliveredNo {
		t.Fatalf("the entry is %s, want no", got)
	}
	got, err := g.st.DeliveryByID(g.ctx, d.ID)
	if err != nil || got.State != store.DeliveryNo || store.Deref(got.Proof) != store.ProofTranscript {
		t.Fatalf("record %+v (%v), want no by the transcript", got, err)
	}
}

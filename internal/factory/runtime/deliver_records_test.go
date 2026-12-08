package runtime

import (
	"cmp"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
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
// typed (no, or no record of the text: every text gets one before its
// first byte) is DeliveredNo where the records decide (Rex, herdr-core),
// proven (yes) DeliveredYes, typed and not proven (intent, sent, unknown,
// abandoned) DeliveredUnknown. On herdr, whose records are shadow, only a
// proof counts: no record says nothing, and a no may speak for a resend
// whose own record was not written (herdr types a text whose record
// fails), so both are unknown, as before the records.
func TestTheLedgerReadsThePromptsDeliveryRecord(t *testing.T) {
	const text = "reproduce the bug"
	for _, c := range []struct {
		state, text, want string
		herdr             bool
	}{
		{store.DeliveryNo, text, registry.DeliveredNo, false},
		{store.DeliveryNo, text, registry.DeliveredUnknown, true},
		{store.DeliveryYes, text, registry.DeliveredYes, false},
		{store.DeliveryYes, text, registry.DeliveredYes, true},
		{store.DeliveryUnknown, text, registry.DeliveredUnknown, false},
		{store.DeliveryAbandoned, text, registry.DeliveredUnknown, false},
		{store.DeliveryIntent, text, registry.DeliveredUnknown, false},
		{store.DeliverySent, text, registry.DeliveredUnknown, true},
		{store.DeliveryNo, "another text", registry.DeliveredUnknown, true},
		{"", text, registry.DeliveredNo, false}, // every text gets a record before its first byte
		{"", text, registry.DeliveredUnknown, true},
	} {
		where := "rex"
		if c.herdr {
			where = "herdr"
		}
		t.Run(where+" "+c.state+" "+c.text, func(t *testing.T) {
			g := newRig(t)
			if !c.herdr {
				g.onHint()
			}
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

// A send whose record proves the prompt arrived while the run's own update
// to working failed has its run submitted, as the transcript's proof does
// (reconcile): left pending, the run's turn would never be observed, and
// the watchdog would nudge a role that is at work.
func TestASendTheRecordProvesHasItsRunSubmitted(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	if _, err := g.st.DB().ExecContext(g.ctx, "CREATE TRIGGER no_working BEFORE UPDATE ON runs WHEN NEW.state = 'working' "+
		"BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END"); err != nil {
		t.Fatal(err)
	}
	id, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-repro"), "reproduce the bug")
	if err == nil || id == "" {
		t.Fatalf("Send = %q, %v; want the run and its record error", id, err)
	}
	if got := g.ledger()[0].Delivered; got != registry.DeliveredYes {
		t.Fatalf("the entry is %s, want yes", got)
	}
	if r := g.storeRun(id); r.State != store.RunSubmitted || r.SubmittedAt == nil || r.SessionID == nil {
		t.Fatalf("run %s (submitted at %v, session %v), want submitted to its session", r.State, r.SubmittedAt, r.SessionID)
	}
}

// hintHerdr is the rig's herdr as a backend whose delivery records decide
// (Rex, herdr-core: agents.Manager reads HintBackend), named name ("" =
// rex).
type hintHerdr struct {
	*fakeHerdr
	name string
}

func (h hintHerdr) HintBackend() string { return cmp.Or(h.name, "rex") }

// onHint has the rig's runtime read its panes as a hint backend's.
func (g *rig) onHint() {
	g.t.Helper()
	g.hint = true
	g.restart()
}

// onBackend has the rig's runtime read its panes as backend's: "herdr",
// "rex" or "herdr-core".
func (g *rig) onBackend(backend string) {
	g.t.Helper()
	if backend != "herdr" {
		g.hint, g.hintAs = true, backend
		g.restart()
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
// is abandoned: it may go again. That holds where the records decide; on
// herdr, whose records are shadow, the record's no proves nothing, and the
// prompt stays unknown for the transcript's two reads.
func TestAPromptItsRecordSaysWasNeverTypedIsNoAtOnce(t *testing.T) {
	for _, onHerdr := range []bool{false, true} {
		g := newRig(t)
		if !onHerdr {
			g.onHint()
		}
		g.launch("fx-repro")
		text := "reproduce the bug"
		e := g.pendingPrompt("fx-repro", text, false)
		g.recordOf(e, "fx-repro", text, store.DeliveryNo)
		got, err := g.r.Reconcile(g.ctx, e)
		switch {
		case onHerdr && (err != nil || got != registry.DeliveredUnknown):
			t.Fatalf("Reconcile on herdr = %s, %v; want unknown: a shadow record's no proves nothing", got, err)
		case onHerdr:
			continue
		case err != nil || got != registry.DeliveredNo:
			t.Fatalf("Reconcile = %s, %v; want no at the first read", got, err)
		}
		if r := g.storeRun(e.RunID); r.State != store.RunAbandoned {
			t.Fatalf("run %s, want abandoned", r.State)
		}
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

// Where the records decide, a prompt whose ack stalled (its entry unknown,
// its run submitted) and that the agent then worked on in a way its
// transcript's digest does not show is never proven missed: the agents'
// proof of a miss, two looks at the agent at rest at an empty composer with
// its transcript written past the record, finds its run moved to working
// since and settles the record unknown, so the ledger never reads no and
// the prompt never goes again.
func TestAStalledPromptTheAgentWorkedOnIsNeverProvenMissed(t *testing.T) {
	g := newRig(t)
	g.onHint()
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.observe()
	const text = "reproduce the bug"
	g.h.promptErr = func(string) error {
		return &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentPromptStalled, Message: "no working within 5s"}
	}
	id, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-repro"), text)
	if id == "" || err == nil {
		t.Fatalf("Send = %q, %v; want the run and the stalled ack", id, err)
	}
	g.h.promptErr = nil
	e := g.ledger()[0]
	if e.Delivered != registry.DeliveredUnknown || g.storeRun(id).State != store.RunSubmitted {
		t.Fatalf("entry %s, run %s; want unknown and submitted", e.Delivered, g.storeRun(id).State)
	}
	// The agent works, on something its transcript does not show as the
	// prompt, then rests at an empty composer.
	g.writeTranscript("sid-1", assistantLine(e.Sent.Add(5*time.Second), "Looking at the failing spec."))
	g.h.setStatus(g.agent("fx-repro"), herdr.StatusWorking)
	g.observe()
	if r := g.storeRun(id); r.State != store.RunWorking {
		t.Fatalf("run %s after a pass saw the agent at work, want working", r.State)
	}
	g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
	g.h.screen(g.agent("fx-repro"), "╭────────────╮\n│ >          │\n╰────────────╯\n")
	for range 4 {
		g.clock.Add(agents.MissAfter)
		g.observe()
		got, err := g.r.Reconcile(g.ctx, g.ledger()[0])
		if err != nil {
			t.Fatal(err)
		}
		if got == registry.DeliveredNo {
			t.Fatal("Reconcile = no: the proof of a miss settled a prompt the agent may have taken")
		}
	}
	ds, err := g.st.DeliveriesOfRun(g.ctx, id)
	if err != nil || len(ds) != 1 || ds[0].State != store.DeliveryUnknown {
		t.Fatalf("records %+v (%v), want the prompt's unknown", ds, err)
	}
	if got := g.ledger()[0].Delivered; got != registry.DeliveredUnknown {
		t.Fatalf("the entry is %s, want unknown", got)
	}
	if prompts := g.h.promptTexts(); len(prompts) != 1 {
		t.Fatalf("prompts %q, want the one send", prompts)
	}
}

// The runtime prunes its agents store's settled delivery records past the
// keep it is given, and keeps an open one.
func TestTheRuntimePrunesItsSettledDeliveryRecords(t *testing.T) {
	const text = "reproduce the bug"
	g := newRig(t)
	g.launch("fx-repro")
	e := g.pendingPrompt("fx-repro", text, false)
	settled := g.recordOf(e, "fx-repro", text, store.DeliveryYes)
	g.clock.Add(48 * time.Hour)
	open := g.recordOf(e, "fx-repro", "another text", store.DeliverySent)
	g.clock.Add(time.Hour)
	if n, err := g.r.PruneDeliveries(g.ctx, 24*time.Hour); err != nil || n != 1 {
		t.Fatalf("PruneDeliveries = %d, %v; want the settled record", n, err)
	}
	if _, err := g.st.DeliveryByID(g.ctx, settled.ID); err == nil {
		t.Fatal("the settled record is kept, want pruned")
	}
	if _, err := g.st.DeliveryByID(g.ctx, open.ID); err != nil {
		t.Fatalf("the open record: %v, want kept", err)
	}
}

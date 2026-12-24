package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// From 2026-12-07 on no text magnum typed into a Codex pane was proven by
// its rollout (Codex 0.175 to 0.180 wrote the typed turn in a shape magnum
// did not read): 2,098 of 2,111 records ended abandoned, each session's
// next text waited 2 minutes and was refused, and nothing said so for 17
// days.
// Doctor warns when the last 24 hours hold five or more Codex texts whose
// record settled and not one of the newest of them is proven by its rollout,
// and names the Codex version the daemon read. It counts the records only a
// rollout proves: a command, a record on herdr (its ack settles it) and a
// Claude record are none. Fewer than five say too little, a proven record
// among the newest passes, and with no such record there is no check.
func TestDoctorWarnsWhenNoCodexPromptOfTheDayIsProvenByTranscript(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	st := storetest.Open(t, filepath.Join(home, "state", "magnum.db"))
	d := doctorDeps{Layout: paths.Layout{Home: home}, Store: st}
	if got := doctorCodexProof(ctx, d); len(got) != 0 {
		t.Fatalf("with no record: %+v, want no check", got)
	}

	_, pr := inspSeedPR(t, st, "talkable/talkable", 11940, store.PRReviewing, nil)
	judge := statusDeliverySession(t, st, 11940, "codex-judge")
	second := statusDeliverySession(t, st, 11940, "codex-review")
	reviewer, err := st.CreateSession(ctx, store.Session{PRID: pr.ID, Role: "claude-review", State: store.SessionLive,
		AgentKind: new("claude"), HerdrPaneID: new("p-claude")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	abandoned := func(n int, at time.Time) {
		t.Helper()
		for range n {
			statusDeliveryRecord(t, st, judge, "herdr-core", store.DeliverPrompt, at, store.DeliveryAbandoned, "")
		}
	}
	check := func() doctorCheck {
		t.Helper()
		got := doctorCodexProof(ctx, d)
		if len(got) != 1 || got[0].Name != "codex proof" {
			t.Fatalf("checks %+v, want the one of the Codex proof", got)
		}
		return got[0]
	}

	// What no rollout proves, and what is not of the day, never counts.
	statusDeliveryRecord(t, st, judge, "herdr-core", store.DeliverCommand, now.Add(-time.Hour), store.DeliveryYes, store.ProofAck)
	statusDeliveryRecord(t, st, judge, "herdr", store.DeliverPrompt, now.Add(-time.Hour), store.DeliveryYes, store.ProofAck)
	statusDeliveryRecord(t, st, reviewer, "herdr-core", store.DeliverPrompt, now.Add(-time.Hour), store.DeliveryYes, store.ProofTranscript)
	abandoned(9, now.Add(-25*time.Hour))
	if got := doctorCodexProof(ctx, d); len(got) != 0 {
		t.Fatalf("with no Codex text of the day: %+v, want no check", got)
	}

	abandoned(4, now.Add(-2*time.Hour))
	if c := check(); c.Status != doctorSkip || !strings.Contains(c.Detail, "4 texts") {
		t.Fatalf("four records: %+v, want a SKIP that counts them", c)
	}

	abandoned(1, now.Add(-time.Hour))
	statusDeliveryRecord(t, st, second, "herdr-core", store.DeliverPrompt, now.Add(-time.Minute), store.DeliverySent, "") // still open: not settled
	c := check()
	if c.Status != doctorWarn || c.Fix == "" {
		t.Fatalf("five records, none proven: %+v, want a WARN with its fix", c)
	}
	for _, want := range []string{"none of the last 5 texts", "Codex", "proven by its rollout", "version not recorded", "waits 2 minutes"} {
		if !strings.Contains(c.Detail, want) {
			t.Fatalf("the warning %q does not say %q", c.Detail, want)
		}
	}
	if err := st.SetKV(ctx, engine.KVKindVersion("codex"), `{"version":"codex-cli 0.180.0"}`); err != nil {
		t.Fatal(err)
	}
	if c := check(); c.Status != doctorWarn || !strings.Contains(c.Detail, "codex-cli 0.180.0") {
		t.Fatalf("the warning %+v does not name the Codex version the daemon read", c)
	}

	statusDeliveryRecord(t, st, judge, "herdr-core", store.DeliverContinue, now.Add(-30*time.Second), store.DeliveryYes, store.ProofTranscript)
	if c := check(); c.Status != doctorPass || !strings.Contains(c.Detail, "1 of the last 6 texts") {
		t.Fatalf("one proven record: %+v, want a PASS that counts it", c)
	}
}

// One proven record anywhere in the day kept the check green. A Codex that
// updates at 10:00 to a shape magnum does not read leaves the records proven
// before 10:00 in the day's count until 10:00 of the next day, while every
// text typed since stays unproven. The check judges by the newest records
// that settled, 20 at most: one proven among them passes, and with none it
// warns, of "the last 20".
func TestDoctorJudgesTheCodexProofByTheNewestSettledRecords(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	st := storetest.Open(t, filepath.Join(home, "state", "magnum.db"))
	d := doctorDeps{Layout: paths.Layout{Home: home}, Store: st}
	inspSeedPR(t, st, "talkable/talkable", 11940, store.PRReviewing, nil)
	judge := statusDeliverySession(t, st, 11940, "codex-judge")
	second := statusDeliverySession(t, st, 11940, "codex-review")
	now := time.Now()
	records := func(n int, at time.Time, state, proof string) {
		t.Helper()
		for range n {
			statusDeliveryRecord(t, st, judge, "herdr-core", store.DeliverPrompt, at, state, proof)
		}
	}
	check := func() doctorCheck {
		t.Helper()
		got := doctorCodexProof(ctx, d)
		if len(got) != 1 || got[0].Name != "codex proof" {
			t.Fatalf("checks %+v, want the one of the Codex proof", got)
		}
		return got[0]
	}

	records(30, now.Add(-10*time.Hour), store.DeliveryYes, store.ProofTranscript) // before the update
	records(doctorCodexProofNewest-1, now.Add(-2*time.Hour), store.DeliveryAbandoned, "")
	if c := check(); c.Status != doctorPass || !strings.Contains(c.Detail, "1 of the last 20 texts") {
		t.Fatalf("one proven record among the newest 20: %+v, want a PASS that counts it", c)
	}

	records(1, now.Add(-time.Hour), store.DeliveryAbandoned, "")
	statusDeliveryRecord(t, st, second, "herdr-core", store.DeliverPrompt, now.Add(-time.Minute), store.DeliverySent, "") // still open: not settled
	c := check()
	if c.Status != doctorWarn || c.Fix == "" || !strings.Contains(c.Detail, "none of the last 20 texts") {
		t.Fatalf("the newest 20 settled records unproven, 30 proven before them: %+v, want a WARN of the last 20", c)
	}

	records(1, now.Add(-30*time.Second), store.DeliveryYes, store.ProofTranscript) // the reader reads the shape again
	if c := check(); c.Status != doctorPass || !strings.Contains(c.Detail, "1 of the last 20 texts") {
		t.Fatalf("a proven record after them: %+v, want a PASS", c)
	}
}

// Doctor runs the check of the Codex proof among its checks.
func TestDoctorRunsTheCodexProofCheck(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	inspSeedPR(t, d.Store, "talkable/talkable", 11940, store.PRReviewing, nil)
	judge := statusDeliverySession(t, d.Store, 11940, "codex-judge")
	for range doctorCodexProofMin {
		statusDeliveryRecord(t, d.Store, judge, "rex", store.DeliverPrompt, time.Now().Add(-time.Hour), store.DeliveryAbandoned, "")
	}
	got := doctorByName(doctorRun(context.Background(), d))["codex proof"]
	if got.Status != doctorWarn {
		t.Fatalf("doctor's checks hold %+v for the Codex proof, want its WARN", got)
	}
}

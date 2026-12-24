package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// statusDeliverySession is a live session of role on PR number of
// talkable/talkable, which statusFixture seeds.
func statusDeliverySession(t *testing.T, st *store.Store, number int, role string) store.Session {
	t.Helper()
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, number)
	if err != nil {
		t.Fatal(err)
	}
	s, err := st.CreateSession(ctx, store.Session{PRID: pr.ID, Role: role, State: store.SessionLive, AgentKind: new("codex"),
		HerdrPaneID: new("p-" + role)})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// statusDeliveryRecord writes a record of what to session s on backend at
// at, and settles it to state with proof (an open state leaves it open).
func statusDeliveryRecord(t *testing.T, st *store.Store, s store.Session, backend, what string, at time.Time, state, proof string) {
	t.Helper()
	ctx := context.Background()
	st.Clock = func() time.Time { return at }
	defer func() { st.Clock = nil }()
	d, err := st.OpenDelivery(ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, What: what, Backend: backend,
		Pane: "p", Digest: strings.Repeat("a", 64), Bytes: 12}, true)
	if err != nil {
		t.Fatal(err)
	}
	switch state {
	case store.DeliveryIntent:
	case store.DeliverySent:
		err = st.DeliverySent(ctx, d.ID)
	default:
		err = st.SettleDelivery(ctx, d.ID, state, proof, "")
	}
	if err != nil {
		t.Fatal(err)
	}
}

// statusDeliveryLines gathers status as `magnum status` does and returns
// the report and its lines of the delivery records.
func statusDeliveryLines(t *testing.T, d statusDeps, o statusOptions) (statusReport, []string) {
	t.Helper()
	r, err := statusGather(context.Background(), d, o)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	statusRender(&b, r)
	var lines []string
	in := false
	for line := range strings.SplitSeq(b.String(), "\n") {
		switch {
		case strings.HasPrefix(line, "deliveries"):
			in = true
		case in && strings.HasPrefix(line, "  "):
		default:
			in = false
		}
		if in {
			lines = append(lines, line)
		}
	}
	return r, lines
}

// `magnum status` says how the delivery records of the last 24 hours
// settled (proven by the transcript, by herdr's ack, abandoned, unknown; an
// ack of another backend is in --json alone) and names each
// record still open a minute after it was written, with the wait it holds
// where the backend holds the session's next text (every backend but
// herdr); a record older than the window and a younger open one say
// nothing, and with no record there is no line. --json carries the counts
// and the open records.
func TestStatusCountsTheDeliveryRecordsOfTheLastDay(t *testing.T) {
	_, st, d, now := statusFixture(t)
	o := statusOptions{Deliveries: true}
	if r, lines := statusDeliveryLines(t, d, o); r.Daemon.Deliveries != nil || len(lines) != 0 {
		t.Fatalf("no records: %+v, %q", r.Daemon.Deliveries, lines)
	}
	reviewer := statusDeliverySession(t, st, 11940, "claude-reviewer")
	judge := statusDeliverySession(t, st, 11940, "codex-judge")
	fixer := statusDeliverySession(t, st, 11950, "claude-fix")
	young := statusDeliverySession(t, st, 11931, "codex-judge")

	statusDeliveryRecord(t, st, reviewer, "herdr", store.DeliverPrompt, now.Add(-25*time.Hour), store.DeliveryYes, store.ProofTranscript)
	statusDeliveryRecord(t, st, reviewer, "herdr", store.DeliverPrompt, now.Add(-3*time.Hour), store.DeliveryYes, store.ProofAck)
	statusDeliveryRecord(t, st, reviewer, "herdr", store.DeliverTell, now.Add(-20*time.Hour), store.DeliveryUnknown, "")
	statusDeliveryRecord(t, st, judge, "rex", store.DeliverPrompt, now.Add(-2*time.Hour), store.DeliveryYes, store.ProofTranscript)
	statusDeliveryRecord(t, st, judge, "rex", store.DeliverPrompt, now.Add(-time.Hour), store.DeliveryYes, store.ProofTranscript)
	statusDeliveryRecord(t, st, fixer, "rex", store.DeliverCommand, now.Add(-90*time.Minute), store.DeliveryNo, store.ProofScreen)
	statusDeliveryRecord(t, st, fixer, "rex", store.DeliverCommand, now.Add(-80*time.Minute), store.DeliveryYes, store.ProofAck)
	statusDeliveryRecord(t, st, judge, "rex", store.DeliverContinue, now.Add(-5*time.Minute), store.DeliverySent, "")
	statusDeliveryRecord(t, st, young, "rex", store.DeliverPrompt, now.Add(-30*time.Second), store.DeliveryIntent, "")

	r, lines := statusDeliveryLines(t, d, o)
	clock := func(at time.Time) string { return at.Local().Format("15:04") }
	want := []string{
		"deliveries (24 h): 2 proven by transcript, 1 by ack (herdr), 0 abandoned, 1 unknown",
		"  talkable/talkable#11940 claude-reviewer: a note typed at " + clock(now.Add(-20*time.Hour)) + " is not proven yet",
		"  talkable/talkable#11940 codex-judge: a continuation typed at " + clock(now.Add(-5*time.Minute)) +
			" is not proven yet; its next prompt waits",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	js, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		`"deliveries":{"counts":{"proven":{"ack":2,"transcript":2},"herdr_acks":1,"no":1,"abandoned":0,"unknown":1,"pending":2}`,
		`{"pr":"talkable/talkable#11940","role":"codex-judge","what":"continue","state":"sent","backend":"rex",`,
		`"holds":true}`,
	} {
		if !strings.Contains(string(js), part) {
			t.Fatalf("--json lacks %s: %s", part, js)
		}
	}
}

// From 2026-12-07 on, 2,098 of 2,111 records of a text typed into a Codex
// pane ended abandoned, none proven, and the line said "0 unknown" of them
// for 17 days: it counted the proven and the unknown records and left the
// abandoned ones to --json. The line counts them too.
func TestStatusCountsTheAbandonedDeliveryRecords(t *testing.T) {
	_, st, d, now := statusFixture(t)
	judge := statusDeliverySession(t, st, 11940, "codex-judge")
	reviewer := statusDeliverySession(t, st, 11940, "claude-reviewer")
	statusDeliveryRecord(t, st, judge, "herdr-core", store.DeliverPrompt, now.Add(-3*time.Hour), store.DeliveryAbandoned, "")
	statusDeliveryRecord(t, st, judge, "herdr-core", store.DeliverTell, now.Add(-2*time.Hour), store.DeliveryAbandoned, "")
	statusDeliveryRecord(t, st, reviewer, "herdr-core", store.DeliverPrompt, now.Add(-time.Hour), store.DeliveryYes, store.ProofTranscript)
	statusDeliveryRecord(t, st, judge, "herdr-core", store.DeliverPrompt, now.Add(-25*time.Hour), store.DeliveryAbandoned, "")

	_, lines := statusDeliveryLines(t, d, statusOptions{Deliveries: true})
	if want := []string{"deliveries (24 h): 1 proven by transcript, 0 by ack (herdr), 2 abandoned, 0 unknown"}; !slices.Equal(lines, want) {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// The delivery records are read for `magnum status` and --json alone: a
// gather for the screens (the dashboard and the board) leaves them out,
// records or not.
func TestTheScreensReadNoDeliveryRecords(t *testing.T) {
	_, st, d, now := statusFixture(t)
	judge := statusDeliverySession(t, st, 11940, "codex-judge")
	statusDeliveryRecord(t, st, judge, "rex", store.DeliverPrompt, now.Add(-5*time.Minute), store.DeliverySent, "")
	if r, _ := statusDeliveryLines(t, d, statusOptions{Deliveries: true}); r.Daemon.Deliveries == nil {
		t.Fatal("status reads no records")
	}
	if r, lines := statusDeliveryLines(t, d, statusScreenOptions(statusOptions{Deliveries: true})); r.Daemon.Deliveries != nil || len(lines) != 0 {
		t.Fatalf("a screen's gather read the records: %+v, %q", r.Daemon.Deliveries, lines)
	}
}

// `magnum status` and its --json print the delivery records: the command
// gathers them.
func TestStatusPrintsTheDeliveriesLine(t *testing.T) {
	f := newInspFixture(t)
	st := f.store()
	inspSeedPR(t, st, "talkable/talkable", 11940, store.PRReviewing, nil)
	judge := statusDeliverySession(t, st, 11940, "codex-judge")
	at := time.Now().Add(-5 * time.Minute)
	statusDeliveryRecord(t, st, judge, "rex", store.DeliverPrompt, at, store.DeliverySent, "")
	st.Close()
	if code := f.run("status"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	for _, want := range []string{"deliveries (24 h): 0 proven by transcript, 0 by ack (herdr), 0 abandoned, 0 unknown\n",
		"  talkable/talkable#11940 codex-judge: a prompt typed at " + at.Local().Format("15:04") + " is not proven yet; its next prompt waits\n"} {
		if !strings.Contains(f.Out.String(), want) {
			t.Fatalf("status lacks %q:\n%s", want, f.Out.String())
		}
	}
	if code := f.run("status", "--json"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	var r statusReport
	if err := json.Unmarshal(f.Out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if d := r.Daemon.Deliveries; d == nil || d.Counts.Pending != 1 || len(d.Open) != 1 || d.Open[0].Role != "codex-judge" {
		t.Fatalf("--json deliveries = %+v", d)
	}
}

package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// spoolRec is a record of the alert spool as the watcher reads it.
type spoolRec struct {
	At     string   `json:"at"`
	Daemon string   `json:"daemon"`
	Kind   string   `json:"kind"`
	Tool   *string  `json:"tool"`
	Reason *string  `json:"reason"`
	Until  *string  `json:"until"`
	Pct    *float64 `json:"pct"`
	Cap    *float64 `json:"cap"`
	Count  *int     `json:"count"`
	PR     *int     `json:"pr"`
}

// withSpool gives the harness an alert spool in a directory of its own.
func withSpool(dir *string) func(*harness) {
	return func(h *harness) {
		*dir = filepath.Join(h.t.TempDir(), "alerts")
		h.d.Alerts = alertspool.New(*dir, alertspool.Review)
	}
}

func newSpoolHarness(t *testing.T, mods ...func(*harness)) (*harness, string) {
	t.Helper()
	var dir string
	h := newHarness(t, append([]func(*harness){withSpool(&dir)}, mods...)...)
	return h, dir
}

// spooled are the spool's records, oldest first, each checked against the
// contract; raw holds their bytes together. A directory at a record's name
// (unprunable's) is no record.
func spooled(t *testing.T, dir string) (recs []spoolRec, raw []byte) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), "heartbeat-") && !strings.HasPrefix(e.Name(), "needs-") && !strings.HasPrefix(e.Name(), "prs-") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	nano := func(name string) int64 {
		n, _ := strconv.ParseInt(name[:strings.IndexByte(name, '-')], 10, 64)
		return n
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(nano(a), nano(b)) })
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := alertspool.Check(b); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var r spoolRec
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, r)
		raw = append(raw, b...)
	}
	return recs, raw
}

// kinds are the records' kinds, in order.
func kinds(recs []spoolRec) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.Kind
	}
	return out
}

func str(p *string) string { return deref(p) }

// readOnlySpool makes the spool's directory dir with mode 0555: every
// record and heartbeat written into it fails, each try naming a new
// temporary file. writable gives it back its 0755.
func readOnlySpool(t *testing.T, dir string) (writable func()) {
	t.Helper()
	skipAsRoot(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writable = func() {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	return writable
}

// unprunable leaves in the spool's directory dir an old record that no
// prune can remove (a directory with a file in it, at a record's name), as
// a record of another user in a shared folder would be.
func unprunable(t *testing.T, dir string) {
	t.Helper()
	old := filepath.Join(dir, "1-factory-kind_paused.json")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "held"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A heartbeat that keeps failing (a spool folder of the wrong owner) is
// warned once, not on each tick, though each try names a new temporary
// file, and its end once. Before, the warning was keyed on the error's
// text, so on the server it came 2,880 times a day.
func TestAHeartbeatThatKeepsFailingIsWarnedOnce(t *testing.T) {
	logs := &syncBuffer{}
	h, dir := newSpoolHarness(t, func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	writable := readOnlySpool(t, dir)
	for range 4 {
		h.tick()
	}
	if n := strings.Count(logs.String(), "alert spool: heartbeat not written"); n != 1 {
		t.Fatalf("%d warnings of the heartbeat in 4 ticks, want 1:\n%s", n, logs.String())
	}
	writable()
	h.tick()
	h.tick()
	if n := strings.Count(logs.String(), "alert spool: heartbeat written again"); n != 1 {
		t.Fatalf("%d lines of the heartbeat's recovery, want 1:\n%s", n, logs.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "heartbeat-review.json")); err != nil {
		t.Fatalf("no heartbeat once the folder is writable: %v", err)
	}
}

// A record whose prune failed is in place, so the spool does not warn
// that it was not written; the failed prune is warned once, not at each
// record.
func TestARecordWhosePruneFailedIsWrittenAndThePruneWarnedOnce(t *testing.T) {
	logs := &syncBuffer{}
	h, dir := newSpoolHarness(t, func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	unprunable(t, dir)
	h.e.loopStalled(10 * time.Minute)
	h.e.loopRecovered(12 * time.Minute)
	h.e.spoolLowDisk("talkable/talkable", true)
	recs, _ := spooled(t, dir)
	if got := kinds(recs); !slices.Equal(got, []string{"daemon_stalled", "daemon_recovered", "disk_low"}) {
		t.Fatalf("records %v", got)
	}
	if strings.Contains(logs.String(), "record not written") {
		t.Fatalf("a record in place was warned as not written:\n%s", logs.String())
	}
	if n := strings.Count(logs.String(), "alert spool: old records not pruned"); n != 1 {
		t.Fatalf("%d warnings of the prune, want 1:\n%s", n, logs.String())
	}
}

// A kind's pause writes one kind_paused record, however often the same
// pause is reported again while it runs, with the kind, the reason and
// the end, and none of the pane's words.
func TestARepeatedPauseOfOneKindWritesOneRecord(t *testing.T) {
	h, dir := newSpoolHarness(t)
	until := h.clock.Now().Add(5 * time.Hour)
	p := pipeline.Pause{Tool: agents.KindClaude, Kind: string(agents.HealthUsageLimit), Detail: "You've hit your limit · resets 5pm", Until: until}
	h.e.pauseTool(h.ctx, p)
	h.advance(time.Minute)
	h.e.pauseTool(h.ctx, p)
	recs, raw := spooled(t, dir)
	if len(recs) != 1 {
		t.Fatalf("records %v, want one kind_paused", kinds(recs))
	}
	r := recs[0]
	if r.Kind != "kind_paused" || str(r.Tool) != "claude" || str(r.Reason) != "usage_limit" || r.Daemon != "review" ||
		str(r.Until) != until.UTC().Format(time.RFC3339) {
		t.Fatalf("record %+v", r)
	}
	if bytes.Contains(raw, []byte("hit your limit")) {
		t.Fatalf("the pane's line reached the spool: %s", raw)
	}
}

// Clearing a pause writes kind_resumed with the pause's reason, once: a
// clear with no pause (a `magnum resume --tool` of a kind that runs)
// writes nothing.
func TestClearingAPauseWritesKindResumed(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: agents.KindCodex, Kind: string(agents.HealthLoginRequired)})
	h.e.clearToolPause(h.ctx, agents.KindCodex)
	h.e.clearToolPause(h.ctx, agents.KindCodex)
	recs, _ := spooled(t, dir)
	if got := kinds(recs); !slices.Equal(got, []string{"kind_paused", "kind_resumed"}) {
		t.Fatalf("records %v", got)
	}
	if r := recs[1]; str(r.Tool) != "codex" || str(r.Reason) != "login_required" || r.Until != nil {
		t.Fatalf("kind_resumed %+v", r)
	}
}

// A login pause's record has no until: the pause ends at a passing login
// check, not at the 60-second recheck kept in kv, so the watcher shows no
// end time for it.
func TestALoginPauseRecordHasNoUntil(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: agents.KindClaude, Kind: string(agents.HealthLoginRequired)})
	recs, _ := spooled(t, dir)
	if len(recs) != 1 || recs[0].Kind != "kind_paused" || str(recs[0].Reason) != "login_required" {
		t.Fatalf("records %v", kinds(recs))
	}
	if recs[0].Until != nil {
		t.Fatalf("the login pause's record has until %q", *recs[0].Until)
	}
}

// A run of low GitHub budget writes one github_low record with its end and
// the percent of the window's budget left (300 of 5,000 points: 6); later
// ticks of the run write nothing more.
func TestALowGitHubBudgetWritesOneRecordWithThePercentLeft(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.startup()
	reset := h.clock.Now().Add(30 * time.Minute)
	h.metered("zhuravel", opRound, 1, 4800, reset)
	h.tick()
	h.metered("zhuravel", opRound, 4500, 300, reset)
	h.tick()
	h.tick()
	var lows []spoolRec
	recs, raw := spooled(t, dir)
	for _, r := range recs {
		if r.Kind == "github_low" {
			lows = append(lows, r)
		}
	}
	if len(lows) != 1 {
		t.Fatalf("records %v, want one github_low", kinds(recs))
	}
	if r := lows[0]; r.Pct == nil || *r.Pct != 6 || str(r.Until) != reset.UTC().Format(time.RFC3339) || r.Tool != nil {
		t.Fatalf("github_low %+v", r)
	}
	if bytes.Contains(raw, []byte("zhuravel")) {
		t.Fatalf("the identity reached the spool: %s", raw)
	}
}

// Codex's budget at codex_soft writes one codex_budget record (soft) per
// window: a later reading of the same window, and one above, write none; the
// next window crossing it writes another.
func TestTheSoftCapWritesOncePerWindow(t *testing.T) {
	var dir string
	h, u := newBudgetHarnessWith(t, withSpool(&dir))
	resets := h.clock.Now().Add(72 * time.Hour)
	u.set(85, resets)
	h.startup()
	h.tick()
	h.advance(time.Minute)
	u.set(88, resets)
	h.tick()
	recs, _ := spooled(t, dir)
	if len(recs) != 1 {
		t.Fatalf("records %v, want one codex_budget", kinds(recs))
	}
	if r := recs[0]; r.Kind != "codex_budget" || str(r.Reason) != "soft" || r.Pct == nil || *r.Pct != 85 || r.Cap == nil ||
		*r.Cap != h.cfg.Usage.CodexSoft || str(r.Until) != resets.UTC().Format(time.RFC3339) {
		t.Fatalf("record %+v", r)
	}
	h.advance(time.Minute)
	u.set(85, resets.Add(7*24*time.Hour))
	h.tick()
	if recs, _ := spooled(t, dir); len(recs) != 2 || recs[1].Kind != "codex_budget" {
		t.Fatalf("records after a new window %v, want a second codex_budget", kinds(recs))
	}
}

// Codex's budget at codex_hard pauses Codex with one kind_paused
// (budget_cap) and one codex_budget (hard) record; the renewed pause writes
// nothing more, and its end writes kind_resumed.
func TestTheHardCapWritesItsPauseOnceAndItsEnd(t *testing.T) {
	var dir string
	h, u := newBudgetHarnessWith(t, withSpool(&dir))
	resets := h.clock.Now().Add(72 * time.Hour)
	u.set(97, resets)
	h.startup()
	h.tick()
	h.advance(time.Minute)
	h.tick()
	recs, _ := spooled(t, dir)
	if got := kinds(recs); !slices.Equal(got, []string{"codex_budget", "kind_paused", "codex_budget"}) {
		t.Fatalf("records %v, want the soft crossing, the pause and the hard crossing", got)
	}
	if r := recs[1]; str(r.Reason) != "budget_cap" || str(r.Tool) != "codex" || *r.Pct != 97 || *r.Cap != h.cfg.Usage.CodexHard {
		t.Fatalf("kind_paused %+v", r)
	}
	if r := recs[2]; str(r.Reason) != "hard" {
		t.Fatalf("codex_budget %+v", r)
	}
	h.advance(time.Minute)
	u.set(50, resets)
	h.tick()
	if recs, _ := spooled(t, dir); len(recs) != 4 || recs[3].Kind != "kind_resumed" || str(recs[3].Reason) != "budget_cap" {
		t.Fatalf("records after the budget fell %v", kinds(recs))
	}
}

// The hold on new Codex sessions for the hooks review writes kind_held when
// it begins, nothing while the check renews it, and kind_resumed when it
// ends.
func TestTheHooksHoldWritesKindHeldOnce(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.e.holdForHooks(h.ctx, []string{"~/.codex/hooks.json has 1 hook without a trust entry"})
	h.advance(time.Minute)
	h.e.holdForHooks(h.ctx, []string{"~/.codex/hooks.json has 1 hook without a trust entry"})
	h.e.holdForHooks(h.ctx, nil)
	recs, raw := spooled(t, dir)
	if got := kinds(recs); !slices.Equal(got, []string{"kind_held", "kind_resumed"}) {
		t.Fatalf("records %v", got)
	}
	if str(recs[0].Reason) != "hooks_review" || str(recs[1].Reason) != "hooks_review" || bytes.Contains(raw, []byte("hooks.json")) {
		t.Fatalf("records %+v (%s)", recs, raw)
	}
}

// herdr going down writes panes_down once however many ticks it stays
// down, and coming back writes panes_up; herdr up at the daemon's first
// reading writes nothing.
func TestAHerdrOutageWritesPanesDownAndUp(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.startup()
	h.tick()
	h.hd.mu.Lock()
	h.hd.err = errors.New("herdr unavailable")
	h.hd.mu.Unlock()
	h.tick()
	h.tick()
	h.hd.mu.Lock()
	h.hd.err = nil
	h.hd.mu.Unlock()
	h.tick()
	recs, _ := spooled(t, dir)
	if got := kinds(recs); !slices.Equal(got, []string{"panes_down", "panes_up"}) {
		t.Fatalf("records %v", got)
	}
}

// The stall watchdog's stall and recovery each write their record.
func TestAStallAndItsRecoveryWriteTheirRecords(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.e.loopStalled(10 * time.Minute)
	h.e.loopRecovered(12 * time.Minute)
	recs, _ := spooled(t, dir)
	if got := kinds(recs); !slices.Equal(got, []string{"daemon_stalled", "daemon_recovered"}) {
		t.Fatalf("records %v", got)
	}
}

// Each tick ends by replacing the heartbeat with its own number, in the
// loop (Run) as at a single tick: after the loop stops, the heartbeat names
// the last tick it began.
func TestBeatRunsOncePerTickInTheLoop(t *testing.T) {
	h, dir := newSpoolHarness(t)
	beat := func() (tick uint64, at string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, "heartbeat-review.json"))
		if err != nil {
			return 0, ""
		}
		if err := alertspool.CheckHeartbeat(b); err != nil {
			t.Fatal(err)
		}
		var hb struct {
			Tick uint64 `json:"tick"`
			At   string `json:"at"`
		}
		if err := json.Unmarshal(b, &hb); err != nil {
			t.Fatal(err)
		}
		return hb.Tick, hb.At
	}
	h.open(prSpec{n: 1, head: "a1"})
	ctx, cancel := context.WithCancel(h.ctx)
	done := h.goRun(ctx, Options{NoSignals: true})
	deadline := time.Now().Add(5 * time.Second)
	for n, _ := beat(); n < 1 && time.Now().Before(deadline); n, _ = beat() {
		time.Sleep(10 * time.Millisecond)
	}
	h.e.Kick()
	for n, _ := beat(); n < 2 && time.Now().Before(deadline); n, _ = beat() {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	n, _ := beat()
	if n < 2 || n != uint64(h.e.tickSeq.Load()) {
		t.Fatalf("heartbeat of tick %d after %d ticks, want the last one, 2 or more", n, h.e.tickSeq.Load())
	}
	h.tick()
	if m, at := beat(); m != n+1 || at != h.clock.Now().UTC().Format(time.RFC3339) {
		t.Fatalf("heartbeat after one more tick: %d at %s, want %d now", m, at, n+1)
	}
}

// A dry run writes nothing to the spool: no record, no heartbeat, no
// directory.
func TestADryRunWritesNothingToTheSpool(t *testing.T) {
	h, dir := newSpoolHarness(t, func(h *harness) { h.d.DryRun = true })
	h.startup()
	h.tick()
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: agents.KindCodex, Kind: string(agents.HealthUsageLimit), Until: h.clock.Now().Add(time.Hour)})
	h.e.loopStalled(10 * time.Minute)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a dry run made the spool (%v)", err)
	}
}

// The machine stops write their record once per change of state: an
// infrastructure pause (not again while it runs), a service down, an
// identity's failure (not again until it passed), critical memory (not
// again until it was normal), a low disk (not again until a provision
// passed).
func TestTheMachineStopsWriteOncePerChange(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.e.pauseInfra(h.ctx, "dns", errors.New("lookup github.com: no such host"), "")
	h.e.pauseInfra(h.ctx, "dns", errors.New("lookup github.com: no such host"), "")
	now := h.clock.Now()
	h.e.sayServiceDown(h.ctx, ServiceRecord{Service: services.Service{Kind: "MySQL", Network: "tcp", Addr: "127.0.0.1:3306"},
		Period: services.Period{Since: now.Add(-5 * time.Minute)}}, now)
	h.e.recordIdentityVerdict(h.ctx, "alice-app", false, "401 Bad credentials")
	h.e.recordIdentityVerdict(h.ctx, "alice-app", false, "401 Bad credentials again")
	h.e.recordIdentityVerdict(h.ctx, "alice-app", true, "")
	h.e.recordIdentityVerdict(h.ctx, "alice-app", false, "401 Bad credentials")
	h.e.noteMemoryLevel(h.ctx, MemorySample{Level: MemoryCritical, Pressure: "critical"})
	h.e.noteMemoryLevel(h.ctx, MemorySample{Level: MemoryCritical, Pressure: "critical"})
	h.e.spoolLowDisk("talkable/talkable", true)
	h.e.spoolLowDisk("talkable/talkable", true)
	h.e.spoolLowDisk("talkable/talkable", false)
	h.e.spoolLowDisk("talkable/talkable", true)
	recs, raw := spooled(t, dir)
	want := []string{"infra_paused", "service_down", "identity_failed", "identity_failed", "memory_critical", "disk_low", "disk_low"}
	if got := kinds(recs); !slices.Equal(got, want) {
		t.Fatalf("records %v, want %v", got, want)
	}
	if recs[0].Until == nil || str(recs[1].Tool) != "mysql" {
		t.Fatalf("records %+v", recs)
	}
	for _, text := range []string{"github.com", "alice", "talkable", "credentials", "127.0.0.1"} {
		if bytes.Contains(raw, []byte(text)) {
			t.Errorf("%q reached the spool: %s", text, raw)
		}
	}
}

// An approval magnum posts as the operator's own account writes one
// self_approved record with the PR's number, and the flushes after it none.
func TestAnAutoApprovalWritesOneSelfApprovedRecord(t *testing.T) {
	var dir string
	h, _ := newAutoHarness(t, withSpool(&dir))
	h.reviewedPR(2, "b1")
	h.tick()
	h.flush()
	h.flush()
	var approved []spoolRec
	recs, _ := spooled(t, dir)
	for _, r := range recs {
		if r.Kind == "self_approved" {
			approved = append(approved, r)
		}
	}
	if len(approved) != 1 || approved[0].PR == nil || *approved[0].PR != 2 {
		t.Fatalf("self_approved records %+v (all %v)", approved, kinds(recs))
	}
	pr := h.pr(2)
	want := prText{Kind: "self_approved", Repo: "talkable/talkable", PR: 2, Title: deref(pr.Title), Author: deref(pr.AuthorLogin), URL: pr.URL,
		Why: "Magnum's review found nothing that must be fixed (the approval is of " + textx.ShortSHA(pr.HeadSHA) + "), and no check that counts failed or still ran."}
	if got := spooledPRs(t, dir); len(got) != 1 || got[0] != want {
		t.Fatalf("the PR's text %+v, want %+v", got, want)
	}
}

// prText is an item of prs-review.json, its record's number aside.
type prText struct {
	Kind, Repo, Title, Author, URL, Why string
	PR                                  int
}

// spooledPRs are the items of prs-review.json in dir, checked against the
// contract, each with its record in the spool: the same number, kind and PR.
func spooledPRs(t *testing.T, dir string) []prText {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, alertspool.PRsName(alertspool.Review)))
	if err != nil {
		t.Fatal(err)
	}
	if err := alertspool.CheckPRs(b); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	var w struct {
		Items []struct {
			Record string
			prText
		}
	}
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	var out []prText
	for _, it := range w.Items {
		rec, err := os.ReadFile(filepath.Join(dir, it.Record+"-review-"+it.Kind+".json"))
		if err != nil || !bytes.Contains(rec, fmt.Appendf(nil, `"pr":%d}`, it.PR)) {
			t.Fatalf("item %+v: its record %s (%v)", it, rec, err)
		}
		out = append(out, it.prText)
	}
	return out
}

// What allowed an approval says no more than the gates read.
func TestApprovedWhySaysWhatTheGatesRead(t *testing.T) {
	const review = "Magnum's review found nothing that must be fixed (the approval is of a1b2c3d)"
	for _, tc := range []struct {
		ci      string
		ignored bool
		want    string
	}{
		{pipeline.CIGreen, false, review + ", and no check that counts failed or still ran."},
		{pipeline.CIGreen, true, review + ", and none of the checks set as required in Magnum failed or still ran (another check failed)."},
		{pipeline.CIRedLikeBase, true, review + ", and each check set as required in Magnum that failed also fails on the base branch (another check failed too)."},
		{pipeline.CIRedLikeBase, false, review + ", and each check that failed and counts also fails on the base branch."},
		{pipeline.CIUnknown, false, review + "."},
		{"", false, review + "."},
	} {
		if got := approvedWhy("a1b2c3d4e5f6", tc.ci, tc.ignored); got != tc.want {
			t.Errorf("%q, ignored %v: %q, want %q", tc.ci, tc.ignored, got, tc.want)
		}
	}
}

// A secret in a PR's title never reaches the spool, one split by a
// character that shows nothing included.
func TestTheTextOfAPRIsScrubbed(t *testing.T) {
	h, dir := newSpoolHarness(t)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	pr := store.PR{Number: 7, URL: "https://github.com/example/shop/pull/7", Title: new("use " + token[:9] + "\u200b" + token[9:])}
	h.e.spoolPR(alertspool.Record{Kind: alertspool.SelfApproved}, "example/shop", pr, "it passed")
	got := spooledPRs(t, dir)
	if len(got) != 1 || !strings.HasPrefix(got[0].Title, "use ") || strings.Contains(got[0].Title, "a1B2") || got[0].Author != "" {
		t.Fatalf("the PR's text %+v", got)
	}
}

// newBudgetHarnessWith is newBudgetHarness with mods applied after its own.
func newBudgetHarnessWith(t *testing.T, mods ...func(*harness)) (*harness, *fakeUsage) {
	t.Helper()
	u := &fakeUsage{}
	h := newHarness(t, append([]func(*harness){func(h *harness) { h.d.Usage, h.d.UsageAt = u.read, u.readAt }}, mods...)...)
	return h, u
}

// The phone channel cannot say of itself that it is dead: the spool says once
// that its messages fail, with how the last one ended, also after a restart,
// and once that one was taken again. Nothing is said of a channel you
// turned off.
func TestTheSpoolSaysOnceThatThePhoneFails(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.phone()
	try := func(result string, gaveUp bool) {
		t.Helper()
		if err := h.st.RecordPhoneTries(h.ctx, []store.PhoneTry{{Alert: "test", Key: "test", Try: 3, Result: result}}, gaveUp); err != nil {
			t.Fatal(err)
		}
		h.e.spoolPhone(h.ctx)
		h.e.spoolPhone(h.ctx)
		h.clock.Add(time.Minute)
	}
	try("refused", false) // the first try alone: it is made again
	try("refused", true)
	try("timed_out", true) // the same failure goes on, on the same day
	try("accepted", false)
	try("program_missing", true)
	push := h.e.d.Notifier.UrgentPush
	h.e.d.Notifier.UrgentPush = "" // turned off, then on again: a failure from then is said now
	try("program_missing", true)
	try("accepted", false)
	try("refused", true)
	if recs, _ := spooled(t, dir); len(recs) != 3 {
		t.Fatalf("%d records with the channel turned off, want the 3 from before", len(recs))
	}
	h.e.d.Notifier.UrgentPush = push
	try("refused", true)
	recs, _ := spooled(t, dir)
	if got, want := kinds(recs), []string{"phone_failed", "phone_recovered", "phone_failed", "phone_failed"}; !slices.Equal(got, want) {
		t.Fatalf("records %v, want %v", got, want)
	}
	if a, b := str(recs[0].Reason), str(recs[2].Reason); a != "refused" || b != "program_missing" {
		t.Fatalf("reasons %q and %q", a, b)
	}
}

// While the phone still fails, a later message that fails too is said again,
// at most once a day, with how that one ended: a watcher that passed over the
// first record, since it was older than the pairing, would never hear of it.
// Time alone says nothing: only a message that failed does, and the record
// has its time, not the tick's, so one from before a pairing reads as such.
func TestTheSpoolSaysAgainThatThePhoneStillFails(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.phone()
	start := h.clock.Now()
	at := func(after time.Duration) { h.clock.Add(start.Add(after).Sub(h.clock.Now())) }
	var said, failed time.Time // the failure of the last record, the last one
	fail := func(result string) {
		t.Helper()
		failed = h.clock.Now()
		if err := h.st.RecordPhoneTries(h.ctx, []store.PhoneTry{{Alert: "test", Key: "test", Try: 3, Result: result}}, true); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when string, reasons ...string) {
		t.Helper()
		h.e.spoolPhone(h.ctx)
		h.e.spoolPhone(h.ctx)
		recs, _ := spooled(t, dir)
		var got []string
		for _, r := range recs {
			got = append(got, r.Kind+" "+str(r.Reason))
		}
		if at, err := store.ParseTime(recs[len(recs)-1].At); err != nil || !at.Equal(said) {
			t.Errorf("%s: the last record is of %s, want the failure's own time %s", when, at, said)
		}
		if !slices.Equal(got, reasons) {
			t.Fatalf("%s: records %q, want %q", when, got, reasons)
		}
	}
	fail("refused")
	h.clock.Add(20 * time.Second) // the tick ends after the step
	said = failed
	want("the first failure", "phone_failed refused")
	at(5 * time.Hour)
	fail("timed_out")
	want("a failure on the same day", "phone_failed refused")
	at(30 * time.Hour)
	want("a day later with no message since", "phone_failed refused")
	fail("timed_out")
	h.clock.Add(3 * time.Hour) // the daemon was down: the day counts from the failure, not from its record
	said = failed
	want("a failure a day later", "phone_failed refused", "phone_failed timed_out")
	at(54 * time.Hour) // the calm reminders go every 24 hours, to the second
	fail("refused")
	said = failed
	want("the next day's reminder", "phone_failed refused", "phone_failed timed_out", "phone_failed refused")
}

// What an older build said has no time of its record: the failure's start
// stands for it, so the next message that fails is said, and not before.
func TestWhatAnOlderBuildSaidOfThePhoneIsSaidAgainAtTheNextFailure(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.phone()
	since := h.clock.Now().Add(-48 * time.Hour).UTC()
	h.e.setKV(h.ctx, store.KVPhoneFailed, `{"since":"`+since.Format(time.RFC3339Nano)+`","result":"refused"}`)
	h.e.setKV(h.ctx, kvAlertsPhone, store.FormatTime(since))
	h.e.spoolPhone(h.ctx)
	if recs, _ := spooled(t, dir); len(recs) != 0 {
		t.Fatalf("records %v at the start of the new build, want none", kinds(recs))
	}
	if err := h.st.RecordPhoneTries(h.ctx, []store.PhoneTry{{Alert: "test", Key: "test", Try: 3, Result: "refused"}}, true); err != nil {
		t.Fatal(err)
	}
	h.e.spoolPhone(h.ctx)
	h.e.spoolPhone(h.ctx)
	if recs, _ := spooled(t, dir); !slices.Equal(kinds(recs), []string{"phone_failed"}) {
		t.Fatalf("records %v after a message that failed, want one phone_failed", kinds(recs))
	}
}

// A record that could not be written is made again at the next tick.
func TestAPhoneRecordNotWrittenIsMadeAgain(t *testing.T) {
	h, dir := newSpoolHarness(t)
	h.phone()
	if err := h.st.RecordPhoneTries(h.ctx, []store.PhoneTry{{Alert: "test", Key: "test", Try: 3, Result: "refused"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil { // no directory can be made there
		t.Fatal(err)
	}
	h.e.spoolPhone(h.ctx)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	h.e.spoolPhone(h.ctx)
	h.e.spoolPhone(h.ctx)
	recs, _ := spooled(t, dir)
	if got, want := kinds(recs), []string{"phone_failed"}; !slices.Equal(got, want) {
		t.Fatalf("records %v, want %v", got, want)
	}
}

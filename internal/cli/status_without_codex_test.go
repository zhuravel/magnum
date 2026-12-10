package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
)

// withoutCodexReport gathers a report at 97% of a weekly window that
// resets in 72 hours (so it began 96 hours ago), with codex paused at the
// hard cap and the round.without_codex events of PR subjects at the times
// given, and the [usage] codex_hard_fallback fallback.
func withoutCodexReport(t *testing.T, fallback bool, rounds map[string]time.Duration) (statusReport, time.Time) {
	t.Helper()
	_, st, d, now := statusFixture(t)
	d.Config.Usage.CodexHardFallback = fallback
	ctx := context.Background()
	for k, v := range map[string]string{engine.KVUsageCodexPercent: "97", engine.KVUsageCodexPlan: "pro", engine.KVUsageCodexWindow: "10080",
		engine.KVUsageCodexResetsAt:       store.FormatTime(now.Add(72 * time.Hour)),
		store.KVToolPausedUntil("codex"):  store.FormatTime(now.Add(72 * time.Hour)),
		store.KVToolPausedReason("codex"): engine.BudgetPauseReason,
		store.KVToolPausedDetail("codex"): "Codex budget 97% used (hard cap 95%)",
	} {
		if err := st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	for subject, ago := range rounds {
		if _, err := st.AppendEvent(ctx, store.Event{At: now.Add(-ago), Level: "info", Subject: new(subject), Kind: engine.EventRoundWithoutCodex,
			Message: "Codex at the hard cap (97% used, [usage] codex_hard 95%), so the round runs without it: claude-judge judges in codex-judge's place"}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Codex == nil {
		t.Fatal("no codex usage in the report")
	}
	return r, now
}

// At the hard cap with [usage] codex_hard_fallback on, the codex line says
// that rounds run without Codex and names those that did in the current
// window, newest first (a round before the window began is left out), and
// the codex pause's fix says what runs in its place; the JSON carries the
// key and the rounds. With the key off the line says rounds pause, as before.
func TestStatusNamesTheRoundsThatRanWithoutCodex(t *testing.T) {
	r, now := withoutCodexReport(t, true, map[string]time.Duration{
		"pr:talkable/talkable#2": 2 * time.Hour,
		"pr:talkable/talkable#5": time.Hour,
		"pr:talkable/talkable#9": 100 * time.Hour,  // before the window began, 96 hours ago
		"repo:talkable/talkable": 30 * time.Minute, // not a PR's
	})
	u := *r.Codex
	if !u.HardFallback || len(u.WithoutCodex) != 2 || u.WithoutCodex[0].PR != "talkable/talkable#5" || u.WithoutCodex[1].PR != "talkable/talkable#2" {
		t.Fatalf("codex = %+v, want the fallback on and #5, #2", u)
	}
	text := statusCodexText(u, now)
	want := "at the hard cap 95%: rounds run without Codex, the judge_fallback judging; 2 rounds ran without Codex since the reset: talkable/talkable#5 " +
		inspClock(now, now.Add(-time.Hour)) + ", talkable/talkable#2 " + inspClock(now, now.Add(-2*time.Hour))
	if !strings.HasSuffix(text, want) {
		t.Fatalf("text = %q, want suffix %q", text, want)
	}
	var pause *statusPause
	for i := range r.Pauses {
		if r.Pauses[i].Scope == "codex" && r.Pauses[i].Reason == engine.BudgetPauseReason {
			pause = &r.Pauses[i]
		}
	}
	if pause == nil || !strings.HasPrefix(pause.Fix, "rounds run without Codex while it lasts ([usage] codex_hard_fallback)") ||
		!strings.Contains(pause.Fix, "a watch without a judge_fallback waits") {
		t.Fatalf("codex pause = %+v", pause)
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(r); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"hard_fallback":true`, `"without_codex":[{"pr":"talkable/talkable#5"`} {
		if !strings.Contains(buf.String(), key) {
			t.Errorf("json lacks %s: %s", key, buf.String())
		}
	}

	r, now = withoutCodexReport(t, false, nil)
	if text := statusCodexText(*r.Codex, now); !strings.HasSuffix(text, "at the hard cap 95%: rounds that need Codex pause") {
		t.Fatalf("text with the fallback off = %q", text)
	}
}

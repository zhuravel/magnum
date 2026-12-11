package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum factory spans <owner/name#N>` prints what held the PR's fix work,
// and for how long: each span oldest first, its kind, state, who it waited
// on, how long it lasted (or that it lasts) and the look's why; --json gives
// the same spans. A PR the factory has no fix work of, and no PR, fail.
func TestFactorySpansSaysWhatHeldAPRAndForHowLong(t *testing.T) {
	storetest.Serial(t)
	dt := newFactoryStartTest(t, 250, nil)
	clk := storetest.NewClock(time.Date(2026, 12, 10, 15, 40, 0, 0, time.UTC))
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{Clock: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	w, err := reg.EnsurePRWork(t.Context(), "talkable/talkable", 12230)
	if err == nil {
		err = reg.NotePRWorkLook(t.Context(), w.ID, fixwork.OpenVerdict{Verdict: fixwork.OpenNeedsYou, Why: "the loop's call F1 needs you",
			Head: "da474640afbc", At: clk.Now()})
	}
	if err == nil {
		clk.Add(32*time.Minute + 48*time.Second)
		err = reg.UpdatePRWork(t.Context(), w.ID, []string{registry.PRWorkIdle}, registry.PRWorkFixing, func(u *registry.PRWorkUpdate) {
			u.Set("cycle", 1)
			u.Set("head", "da474640afbc")
		})
	}
	if err == nil {
		err = reg.NotePRWorkLook(t.Context(), w.ID, fixwork.OpenVerdict{Verdict: fixwork.OpenFixing, Why: "a fix loop runs", Head: "da474640afbc",
			At: clk.Now()})
	}
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}

	if code := dt.run("factory", "spans", "talkable/talkable#12230"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out := dt.stdout.String()
	start := time.Date(2026, 12, 10, 15, 40, 0, 0, time.UTC)
	line := func(at time.Time, kind, state, who, lasted, why string) string { // lasted's column is as wide as its longest, "32 minutes"
		return strings.TrimRight(fmt.Sprintf("  %s  %-5s  %-12s  %-12s  %-10s  %s", at.Local().Format("Jan 2 15:04"), kind, state, who, lasted, why), " ")
	}
	moved := start.Add(32*time.Minute + 48*time.Second)
	for _, want := range []string{
		"talkable/talkable#12230: 3 spans, oldest first\n",
		line(start, "look", "needs_you", "you", "32 minutes", "the loop's call F1 needs you") + "\n",
		line(moved, "phase", "fixing", "fixer", "lasts", "") + "\n",
		line(moved, "look", "fixing", "fixer", "lasts", "a fix loop runs") + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the spans lack %q:\n%s", want, out)
		}
	}
	dt.stdout.Reset()
	if code := dt.run("factory", "spans", "talkable/talkable#12230", "--json"); code != 0 {
		t.Fatalf("--json: exit %d, stderr %s", code, dt.stderr)
	}
	var got []factorySpan
	if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil || len(got) != 3 || got[0].State != fixwork.OpenNeedsYou ||
		!got[0].Until.Equal(start.Add(32*time.Minute+48*time.Second)) || !got[2].Until.IsZero() {
		t.Fatalf("--json = %s (%v)", dt.stdout, err)
	}
	if code := dt.run("factory", "spans", "talkable/talkable#1"); code != 1 || !strings.Contains(dt.stderr.String(), "no fix work") {
		t.Errorf("a PR with no fix work: exit %d, stderr %s", code, dt.stderr)
	}
	if code := dt.run("factory", "spans"); code == 0 {
		t.Error("spans with no PR went through")
	}
}

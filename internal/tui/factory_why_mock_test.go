package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/waits"
)

// TestFactoryDeskWhyMock writes the desk's Part C frames for the operator
// to look at, into the directory MAGNUM_DESK_MOCK names (skipped without
// it), from the data the factory's TestDeskWhyMockData wrote there
// (data.json), drawn by the real screen: home at 100, 140 and 200 columns,
// the why panel on a merge past GitHub's block, on a staging deploy before a
// merge, on a task's questions, on a stage that failed, on an agent's
// dialog, on a branch that moved, on a cause this build does not declare
// and on a row left alone, home on a short screen (no panel), the help's
// words, and every class's why lines (classes.txt).
func TestFactoryDeskWhyMock(t *testing.T) {
	dir := os.Getenv("MAGNUM_DESK_MOCK")
	if dir == "" {
		t.Skip("MAGNUM_DESK_MOCK names no directory")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "data.json"))
	if err != nil {
		t.Fatalf("%v (run the factory's TestDeskWhyMockData with MAGNUM_DESK_MOCK first)", err)
	}
	var in struct {
		Now  time.Time
		Data FactoryData
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	write := func(name, frame string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(ansi.Strip(frame)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tall := len(in.Data.Rows) + 16
	for _, w := range []int{100, 140, 200} {
		h := mockFactory(t, in.Data, in.Now, w, tall)
		write(fmt.Sprintf("home-%d.txt", w), h.view())
		for name, key := range map[string]string{"merge-past": "PR-12324", "staging": "PR-12350", "question": "PR-12345", "left-alone": "#4601",
			"stage-failed": "PR-12346", "agent-dialog": "PR-12360", "branch-moved": "PR-12361", "generic": "PR-12347"} {
			h.selectMock(key, len(in.Data.Rows))
			write(fmt.Sprintf("why-%s-%d.txt", name, w), h.view())
		}
		short := mockFactory(t, in.Data, in.Now, w, 12)
		write(fmt.Sprintf("short-12-%d.txt", w), short.view())
	}
	h := mockFactory(t, in.Data, in.Now, 140, tall)
	write("help-140.txt", strings.Join(h.m.helpContent(140), "\n"))
	write("classes.txt", classesListing(in.Now))
}

// mockFactory is the screen at w x h over data, its clock at now.
func mockFactory(t *testing.T, data FactoryData, now time.Time, w, h int) *factoryHarness {
	t.Helper()
	clk := &testClock{at: now}
	src := &fakeFactorySource{data: data}
	act := &fakeFactoryActions{}
	hs := &factoryHarness{t: t, src: src, act: act, clock: clk,
		m: newFactoryModel(t.Context(), src, act, FactoryOptions{Now: clk.now, Tick: instantTick})}
	hs.feed(tea.WindowSizeMsg{Width: w, Height: h})
	hs.run(hs.m.Init())
	return hs
}

// selectMock moves the cursor from the top to the row keyed key, of n.
func (h *factoryHarness) selectMock(key string, n int) {
	h.t.Helper()
	h.press("g")
	for range n {
		if r, ok := h.m.selectedRow(); ok && r.Key == key {
			return
		}
		h.press("j")
	}
	h.t.Fatalf("no row %s on home:\n%s", key, h.view())
}

// classesListing is every class of waits' table with its actor and its why
// lines for a wait that began an hour before now, on its actor (in the
// actor's words), for the cause "<cause>" and the move "<your move>".
func classesListing(now time.Time) string {
	var b strings.Builder
	for _, c := range waits.Classes() {
		info := waits.Info(c)
		f := waits.WhyFacts{Cause: "<cause>", Since: now.Add(-time.Hour), Move: "<your move>"}
		fmt.Fprintf(&b, "%s (%s)\n", c, info.Actor)
		for _, l := range waits.WhyLines(c, f, now) {
			fmt.Fprintf(&b, "  %s\n", l)
		}
	}
	return b.String()
}

package factory

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// A card whose carried items came from a report outside magnum's reviews
// directory (a record written by hand, a path that leads elsewhere) never
// hands e that path: each question's report is the loop's last report, the
// one under the reviews directory that the attention names, and a call
// found by its thread alone has none. Mutants: the report kept as the
// record names it.
func TestACardNeverOpensACarriedReportOutsideMagnumsReviews(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	_, carried := carriedCycle(t, l)
	outside := filepath.Join(t.TempDir(), "elsewhere", "fx-fixer.md")
	writeReport(t, outside, reportText("r-cycle-1", carriedLocal, carriedDesc))
	carried[0].Report = outside
	pr, last := factoryCallsPR(t, l, st, reg, 22, carried, authorsEntry)
	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 3 {
		t.Fatalf("the card %+v, want the call and both carried items", c)
	}
	for _, q := range c.Questions {
		if q.Report != last {
			t.Errorf("the question %q opens %q, want the last report %q under magnum's reviews", q.Item, q.Report, last)
		}
	}
}

// A card of one item alone is the fixer's items, not a call: the row's
// class is fixer_items and its move says "the item it left you"; a call
// beside items is still the calls'. Mutant: the single item's class the
// calls'.
func TestACardOfOneItemAloneHasTheItemsClassAndMove(t *testing.T) {
	item := tui.CardQuestion{Item: "description"}
	call := tui.CardQuestion{Thread: 4100}
	for _, tc := range []struct {
		name  string
		qs    []tui.CardQuestion
		class waits.Class
		move  string
	}{
		{"one item", []tui.CardQuestion{item}, waits.ClassFixerItems, "enter shows the item it left you"},
		{"two items", []tui.CardQuestion{item, item}, waits.ClassFixerItems, "enter shows the 2 items it left you"},
		{"a call and an item", []tui.CardQuestion{call, item}, waits.ClassFixerCalls, "enter answers its call"},
	} {
		class, move, _ := cardMove(&tui.QuestionCard{Questions: tc.qs})
		if class != tc.class || move != tc.move {
			t.Errorf("%s: class %s, move %q; want %s, %q", tc.name, class, move, tc.class, tc.move)
		}
	}
}

// A judgment that a remark asks for nothing goes with the remark: once a
// whole read shows its key no longer open (answered, deleted, or edited
// into a new key) the look drops it from the ledger's Nothing, as it drops
// a handed key, while a judgment made after the read stays, as the read
// may predate the item. Mutant: openPrune leaves Nothing alone.
func TestAWholeReadDropsTheJudgmentsOfRemarksThatAreNoLongerOpen(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := &fixwork.Ledger{Read: fixwork.LedgerRead{At: now},
		Nothing: map[string]time.Time{"remark:1": now.Add(-time.Hour), "remark:2": now.Add(-time.Hour), "remark:3": now.Add(time.Minute)}}
	openPrune(l, []fixwork.Item{{Key: "remark:2"}})
	if _, ok := l.Nothing["remark:1"]; ok || len(l.Nothing) != 2 || strings.Join(sortedKeys(l.Nothing), " ") != "remark:2 remark:3" {
		t.Fatalf("nothing %v, want the judgment on the remark no longer open dropped, the open and the later one kept", l.Nothing)
	}
}

func sortedKeys(m map[string]time.Time) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

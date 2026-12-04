package tui

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/waits"
)

// The desk's merge rows (Part B of slice 1): a merge past GitHub's block,
// a block magnum cannot read, a new approval with nobody asked and with
// rev-ann asked, and a required check owed, each in the words the factory's
// waits give them (internal/factory's mergeWait, blockedMergeWait and
// newApprovalWait, over waits' words), WAITED counted from the onset where
// the wait has one.

// mergeMockHead and mergeMockOlder are the PRs' head and the commit
// rev-ann approved.
const (
	mergeMockHead  = "a1b2c3dbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	mergeMockOlder = "b9b9b9baaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// fixtureMergeDesk is home with a row of each merge class after
// fixtureHome's rows, the cursor on the block magnum cannot read.
func fixtureMergeDesk() factoryFrame {
	ago := func(d time.Duration) time.Time { return factoryNow.Add(-d) }
	read := ago(30 * time.Minute)
	probe := waits.MergeFacts{Decision: "APPROVED", Head: mergeMockHead, MergeState: "BLOCKED", RulesReadAt: read,
		Rules:     &waits.RulesFacts{RequiredChecks: []string{"Completion"}, Approvals: 1},
		Checks:    []waits.Check{{Name: "Completion", State: waits.CheckPassed, At: ago(3 * time.Hour)}},
		Approvals: []waits.Approval{{Login: "rev-ann", Commit: mergeMockHead, At: ago(2 * time.Hour)}},
		MergePast: &waits.MergePastFacts{Head: mergeMockHead, Can: true, At: read}}
	unread := probe
	unread.MergePast = &waits.MergePastFacts{Head: mergeMockHead, At: read, Err: "HTTP 502"}
	blocked := waits.JudgeMerge(unread, factoryNow)
	stale := probe
	stale.Rules = &waits.RulesFacts{RequiredChecks: []string{"Completion"}, Approvals: 1, LastPushApproval: true}
	stale.Approvals = []waits.Approval{{Login: "rev-ann", Commit: mergeMockOlder, At: ago(5 * time.Hour)}}
	again := waits.JudgeMerge(stale, factoryNow)
	pushes := []waits.Push{{Head: mergeMockOlder, At: ago(6 * time.Hour)}, {Head: "c0ffee1" + mergeMockOlder[7:], At: ago(3 * time.Hour)}}
	pushedAt, pushedWhat := waits.NewApprovalOnset(stale, "rev-ann", pushes)
	owed := probe
	owed.Checks = nil
	checks := waits.JudgeMerge(owed, factoryNow)
	mergedAt, mergedWhat := waits.MergeOnset(probe, probe.Rules.RequiredChecks, ago(4*time.Hour))
	clean := "nothing open at a1b2c3d · "
	row := func(id int64, n int, title string, g FactoryGroup, w WaitsOn, move, short string, since, began time.Time, what string) FactoryRow {
		mark := MarkWaits
		if g == GroupNeedsYou {
			mark = MarkNeedsYou
		}
		return FactoryRow{ID: id, Key: fmt.Sprintf("PR-%d", 12300+n%100), GitHub: fmt.Sprintf("#%d", n), Title: title, Group: g, Mark: mark,
			WaitsOn: []WaitsOn{w}, Move: move, MoveShort: short, Since: since, Began: began, BeganWhat: what,
			Help: w.Who + ": " + cmp.Or(w.Long, w.What)}
	}
	past := clean + "approved, merge is yours: " + waits.MergePastWhy
	f := fixtureHome()
	f.Rows = append(f.Rows,
		row(31, 4631, "Reminder email for expiring credits", GroupNeedsYou,
			WaitsOn{Who: WaitsOnYou, What: past, Short: "nothing open at a1b2c3d", OnYou: true},
			"merge #4631 on GitHub", "merge it", ago(20*time.Minute), mergedAt, mergedWhat),
		row(32, 4632, "Archive campaigns past their end date", GroupNeedsYou,
			WaitsOn{Who: WaitsOnYou, What: clean + blocked.Why, Short: "GitHub blocks the merge", Long: blocked.Long(), OnYou: true},
			"b opens it", "b PR", ago(25*time.Minute), time.Time{}, ""),
		row(33, 4633, "Referral link on the receipt page", GroupNeedsYou,
			WaitsOn{Who: WaitsOnYou, What: clean + again.Why, Short: "rev-ann's approval is of b9b9b9b", OnYou: true},
			"ask rev-ann again", "ask again", ago(15*time.Minute), pushedAt, pushedWhat),
		row(34, 4634, "Coupon cache warm-up", GroupWaits,
			WaitsOn{Who: "reviewers", What: clean + again.Why + " · asked rev-ann 40m ago", Short: "asked rev-ann 40m ago"},
			"", "", ago(40*time.Minute), pushedAt, pushedWhat),
		row(35, 4635, "Loyalty tier badge", GroupWaits,
			WaitsOn{Who: "CI", What: clean + checks.Why, Short: checks.Why},
			"", "", ago(10*time.Minute), time.Time{}, ""),
	)
	for i, r := range f.Rows {
		if r.ID == 32 {
			f.Cursor = i
		}
	}
	return f
}

// The merge rows are drawn whole at every width the desk keeps: no line
// wider than the screen, the block's facts on the help line of its row.
func TestTheMergeRowsFitTheScreen(t *testing.T) {
	for _, w := range []int{100, 140, 200} {
		frame, _ := factoryFrameOf(fixtureMergeDesk(), w, 40, true, IconsUnicode, factoryNow)
		plain := ansi.Strip(frame)
		for i, line := range strings.Split(plain, "\n") {
			if ansi.StringWidth(line) > w {
				t.Errorf("%d columns: line %d is %d wide: %q", w, i, ansi.StringWidth(line), line)
			}
		}
		if !strings.Contains(plain, "GitHub blocks the merge") {
			t.Errorf("%d columns: the blocked row's words are not drawn:\n%s", w, plain)
		}
	}
}

// TestFactoryDeskMergeMock writes the desk's merge rows for the operator
// to look at, into the directory MAGNUM_DESK_MOCK names (skipped without
// it): home at 200, 140 and 100 columns, 40 lines, the cursor on the block
// magnum cannot read, whose help line lists what magnum read and when.
func TestFactoryDeskMergeMock(t *testing.T) {
	dir := os.Getenv("MAGNUM_DESK_MOCK")
	if dir == "" {
		t.Skip("MAGNUM_DESK_MOCK names no directory")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, w := range []int{200, 140, 100} {
		frame, _ := factoryFrameOf(fixtureMergeDesk(), w, 40, true, IconsUnicode, factoryNow)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("home-%d.txt", w)), []byte(ansi.Strip(frame)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

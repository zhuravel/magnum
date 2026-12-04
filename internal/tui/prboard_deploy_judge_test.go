package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// The board's staging deploy before the merge comes before the merge
// judge, as the factory's row puts it (the desk's rule 8 before rules 9 and
// 10): your approved PR, idle, whose merge the judge does not leave to you
// (GitHub blocks it and magnum cannot read that you can merge past the
// block), still needs you for the deploy first, in yellow with E, and its
// tag says so. Before, only a merge the judge left to you did.
func TestTheBoardsDeployComesFirstWhateverTheMergeJudgeSays(t *testing.T) {
	m, _ := snoozeBoard(t, snzOpen, time.Time{})
	p := m.painter()
	const words = "deploy to a staging before the merge (it changes db/migrate/20261109_a.rb)"
	r := deployFirstRow(words)
	r.Open = &PROpen{Verdict: "idle", Why: "nothing open at abc1234 · GitHub blocks the merge; magnum cannot read which rule", Head: "abc1234",
		Approved: true}
	if !r.DeployNeedsYou() || r.MergeIsYours() {
		t.Fatalf("needs you %v, merge yours %v; want the deploy on you and the merge not yours", r.DeployNeedsYou(), r.MergeIsYours())
	}
	if title := ansi.Strip(p.titleCell(r).render(nil)); !strings.Contains(title, "open: needs you") {
		t.Errorf("the title cell = %q, want the needs-you tag", title)
	}
}

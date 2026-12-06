package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// A PR whose watch runs its review panes on another destination than the
// daemon's binding ([[watch]] panes, bridge S13) carries one short tag
// before its title, the destination's backend, and its row stays one
// line; a PR waiting for its watch's move says so in its state cell. A PR
// on the daemon's binding, or one GitHub merged or closed, carries no tag.
func TestPRBoardTagsAPRWhoseWatchRunsItsPanesElsewhere(t *testing.T) {
	m, _, _ := newBoard(t, 160, 24, PRBoardOptions{})
	rows := boardRows()
	for i := range rows {
		switch rows[i].Number {
		case 11931, 11800:
			rows[i].Panes = "rex"
		case 11950:
			rows[i].Panes = "rex"
			rows[i].Wait = "re-review · panes moving"
			rows[i].WaitDetail = "re-review waits: its panes move with its watch's: its round is reviewing"
		}
	}
	next, _ := m.Update(prbDataMsg{rows: rows})
	m = next.(prBoardModel)
	v := viewOf(m)
	for _, c := range []struct {
		number, has string
	}{
		{"#11931", "rex Bump rails"},
		{"#11950", "rex Add OAuth"},
		{"#11950", "panes moving"},
	} {
		if line := rowLineOf(t, v, c.number); !strings.Contains(ansi.Strip(line), c.has) {
			t.Errorf("row %s = %q, want %q", c.number, ansi.Strip(line), c.has)
		}
	}
	for _, n := range []string{"#11920", "#11902"} {
		if line := ansi.Strip(rowLineOf(t, v, n)); strings.Contains(line, "rex ") {
			t.Errorf("row %s on the daemon's binding = %q, want no tag", n, line)
		}
	}
	p := m.painter()
	for _, r := range rows {
		if r.Number != 11800 {
			continue
		}
		if title := ansi.Strip(p.titleCell(r).render(nil)); strings.Contains(title, "rex") {
			t.Errorf("a merged PR's title = %q, want no tag", title)
		}
	}
	lines := 0
	for l := range strings.SplitSeq(ansi.Strip(v), "\n") {
		if strings.Contains(l, "#11931") || strings.Contains(l, "#11950") {
			lines++
			t.Log(l) // the mock in the report: the real painter at 160 columns
		}
	}
	if lines != 2 {
		t.Fatalf("%d lines hold the two tagged rows, want one each", lines)
	}
}

// herdr-core's tag is "hc", the short mark of its name, never the ten
// cells of the backend's name (the S13 review's P3-4); Rex's and herdr's
// are their names.
func TestPRBoardTagsAPRWhosePanesAreOnHerdrCoreHC(t *testing.T) {
	m, _, _ := newBoard(t, 160, 24, PRBoardOptions{})
	rows := boardRows()
	for i := range rows {
		if rows[i].Number == 11931 {
			rows[i].Panes = "herdr-core"
		}
	}
	next, _ := m.Update(prbDataMsg{rows: rows})
	m = next.(prBoardModel)
	line := ansi.Strip(rowLineOf(t, viewOf(m), "#11931"))
	if !strings.Contains(line, "hc Bump rails") || strings.Contains(line, "herdr-core") {
		t.Fatalf("row #11931 on herdr-core = %q, want the tag hc", line)
	}
}

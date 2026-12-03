package fixwork

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
)

// detailedReport is a fixer's report in the shape a live one had: a commit
// line as a bullet with indented details under it (specs, guards, words),
// "None." for a section with no entry, and every later section.
const detailedReport = `

## Pushed

- a1b2c3d Refuse personal codes in a draft (review comment 4100000021)
  - Specs: ` + "`spec/models/offer_spec.rb`" + `, 12 examples, 0 failures.
  - Guards proven: with the guard out, offer_spec.rb:40 fails. It passes again once restored.
  - Not on GitHub yet: this cycle pushes nothing.

## Replied

0 threads (0 fixed, 0 already fixed, 0 not a bug, 0 won't fix)

## Needs you

None.

## Optional calls

None.

## Defaults taken

- 4100000021 P2 app/models/offer.rb:42: took (a) keep the codes live-only; the other option: (b) copy the list

## Other reviewers

- 4100000007 alice app/views/offers/show.haml:11: no reply: answered already
`

// The indented lines under a "## Pushed" commit line are its details,
// which magnum ignores, as it reads a bullet before the commit line and a
// "None." for none: the live shape reads, with its one commit, no Needs you
// entry, its default and the other reviewer's line. An indented commit
// line is a commit still, and an indented line after "nothing" fits
// nothing.
func TestParseFixReportReadsTheDetailsUnderACommitLine(t *testing.T) {
	got, err := ParseFixReport(agents.ReportMarker(fixRun)+detailedReport, fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	want := []FixCommit{{SHA: "a1b2c3d", Message: "Refuse personal codes in a draft (review comment 4100000021)"}}
	if !slices.Equal(got.Pushed, want) || len(got.NeedsYou) != 0 || len(got.Optional) != 0 || len(got.Defaults) != 1 || len(got.Others) != 1 {
		t.Errorf("report = %+v", got)
	}
	two, err := ParseFixReport(fixReportText("b2b2b2b First\n  - Specs: 3 examples\n  c3c3c3c Second", "0 threads", "none"), fixRun)
	if err != nil || len(two.Pushed) != 2 || two.Pushed[1].SHA != "c3c3c3c" {
		t.Errorf("an indented commit line: %+v, %v; want it read as the second commit", two.Pushed, err)
	}
	if _, err := ParseFixReport(fixReportText("nothing\n  - Specs: 3 examples", "0 threads", "none"), fixRun); err == nil {
		t.Error("an indented line after nothing was read")
	}
}

// ReportDefect names where a report does not fit the skill's format by its
// place alone: a line that does not fit by its number and section, a
// partial report by its own words. A report that reads, and one of another
// run, have no defect a rewrite mends. ReportError, a settle's failure,
// names the place and never quotes the line.
func TestReportDefectNamesThePlaceNotTheLine(t *testing.T) {
	stray := fixReportText("nothing\nSpecs passed.", "0 threads", "none")
	_, err := ParseFixReport(stray, fixRun)
	if where, ok := ReportDefect(stray, err); !ok || where != "line 4, under ## Pushed" {
		t.Errorf("a stray line: %q, %v", where, ok)
	}
	if e := ReportError("/r/fix.md", stray, err); e == nil || !strings.Contains(e.Error(), "(line 4, under ## Pushed)") ||
		strings.Contains(e.Error(), "Specs passed") {
		t.Errorf("ReportError = %v", e)
	}
	empty := agents.ReportMarker(fixRun) + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\n\n"
	_, err = ParseFixReport(empty, fixRun)
	if where, ok := ReportDefect(empty, err); !ok || where != "## Needs you is empty" {
		t.Errorf("a partial report: %q, %v", where, ok)
	}
	if e := ReportError("/r/fix.md", empty, err); !errors.Is(e, ErrFixReportPartial) {
		t.Errorf("ReportError of a partial report = %v", e)
	}
	other := strings.Replace(stray, fixRun, "run-fix-0", 1)
	_, err = ParseFixReport(other, fixRun)
	if _, ok := ReportDefect(other, err); ok {
		t.Error("another run's report has a defect a rewrite mends")
	}
	good := fixReportText("nothing", "0 threads", "none")
	_, err = ParseFixReport(good, fixRun)
	if _, ok := ReportDefect(good, err); ok {
		t.Error("a report that reads has a defect")
	}
	path := filepath.Join(t.TempDir(), "fix.md")
	if _, ok := ReportFileDefect(path, fixRun); ok {
		t.Error("a report never written has a defect")
	}
	if err := os.WriteFile(path, []byte(stray), 0o600); err != nil {
		t.Fatal(err)
	}
	if where, ok := ReportFileDefect(path, fixRun); !ok || where != "line 4, under ## Pushed" {
		t.Errorf("the stray report on disk: %q, %v", where, ok)
	}
	if text := RepairText("/r/fix.md", fixRun, "line 4, under ## Pushed"); !strings.Contains(text, "/r/fix.md") ||
		!strings.Contains(text, "line 4, under ## Pushed") || !strings.Contains(text, agents.ReportMarker(fixRun)) ||
		!strings.Contains(text, "push nothing") {
		t.Errorf("RepairText = %q", text)
	}
}

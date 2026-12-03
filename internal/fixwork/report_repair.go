package fixwork

// The repair of a fixer's report whose only defect is its format. Both
// daemons settle a fixer's run through ParseFixReport; a report it refuses
// for a line that does not fit its section, or for a section missing, empty
// or out of order, is no failure at once: the settle tells the same fixer,
// within its run, where the report does not fit and to rewrite it in the
// skill's format, changing nothing else (RepairText), reads the report again
// once that turn ends, and fails the run as before, naming the place
// (ReportError), when it still does not read. One repair per run. A report
// that is not there, or that is another run's, is no format defect: no
// rewrite mends it.

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
)

// ReportDefect says where report text, which ParseFixReport refused with
// err, does not fit the fix skill's format, by its place alone, never the
// fixer's words (which may carry the PR's): "line 7, under ## Pushed" for a
// line that does not fit its section, else the partial report's own words
// ("## Needs you is empty", "no ## Replied", "found ## Needs you where
// ## Replied was due"). ok is false for a report a rewrite does not mend:
// one that reads (err nil), and one of another run, or of none
// (ErrFixReportMarker).
func ReportDefect(text string, err error) (string, bool) {
	var line *FixReportLineError
	switch {
	case err == nil, errors.Is(err, ErrFixReportMarker):
		return "", false
	case errors.As(err, &line):
		if n := lineOf(text, line.Heading, line.Line); n > 0 {
			return fmt.Sprintf("line %d, under %s", n, line.Heading), true
		}
		return "a line under " + line.Heading, true
	case errors.Is(err, ErrFixReportPartial):
		return strings.TrimPrefix(err.Error(), ErrFixReportPartial.Error()+": "), true
	}
	return "", false
}

// ReportFileDefect is ReportDefect of the report at path of run runID, as
// the settle would read it; ok is false too for a report that cannot be
// read (none was written), which the settle fails as before.
func ReportFileDefect(path, runID string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	_, perr := ParseFixReport(string(b), runID)
	return ReportDefect(string(b), perr)
}

// lineOf is the number (from 1) of the first line of text, past the line
// heading, that reads line once trimmed; 0 for none.
func lineOf(text, heading, line string) int {
	lines := strings.Split(text, "\n")
	from := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == heading })
	if from < 0 {
		return 0
	}
	for i := from + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == line {
			return i + 1
		}
	}
	return 0
}

// RepairText is what the settle tells the fixer of run runID, within its
// run, when its report at path does not fit the skill's format (defect,
// ReportDefect's place): rewrite the report in that format with the same
// content, and change nothing else.
func RepairText(path, runID, defect string) string {
	return fmt.Sprintf("Your report at %s does not fit the fix skill's report format: %s. Rewrite that report now in the format "+
		"section 7 of the skill gives (its first line: `%s`), with the same content: one line per commit under `## Pushed` "+
		"and nothing under a commit line, and `none` under a section with no entry. Change nothing else: make no commit, "+
		"post no reply and push nothing. Then end your turn.", path, defect, agents.ReportMarker(runID))
}

// ReportError is the error a settle fails a fixer's run with when
// ParseFixReport refused its report at path (text) with err: a missing or
// partial report's own error with the path, and a line that does not fit
// named by its place (ReportDefect), never quoted.
func ReportError(path, text string, err error) error {
	if errors.Is(err, ErrFixReportMarker) || errors.Is(err, ErrFixReportPartial) {
		return fmt.Errorf("%w: %s", err, path)
	}
	where, _ := ReportDefect(text, err)
	return fmt.Errorf("the report at %s has a line that does not fit the fix skill's format (%s)", path, where)
}

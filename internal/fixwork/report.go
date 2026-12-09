package fixwork

// The fixer's report. The fix job's agent writes it last, after the push and
// the replies (skills/magnum-fix/SKILL.md, section 7): the run's marker on
// the first line, then three sections, all always present, in this order:
//
//	<!-- magnum:run=<run id> -->
//	## Pushed
//	<sha7> <message>              one line per commit on GitHub, the merge of
//	                              the base first when the PR conflicted with
//	                              it ("<sha7> Merge <base sha7>: <specs>"),
//	                              a "- " bullet before it read too, and the
//	                              indented lines under it its details,
//	                              which magnum ignores;
//	                              or "nothing";
//	                              or "push failed: <git's first error line>";
//	description: <what changed>   a change to the PR description, beside the
//	                              commits or alone
//	## Replied
//	N threads (a fixed, b already fixed, c not a bug, d won't fix)
//	## Needs you
//	- <comment id> <priority> <path>:<line>: fixed in <sha7>. <why>   or "none";
//	- <comment id> <priority> <path>:<line>: not fixed. <reason>      the words
//	                              after the place say what the fixer did
//	                              (calls.go reads them); another
//	                              reviewer's item has no priority, and a
//	                              review body's or comment's place is
//	                              "review" or "comment"
//	- conflict: <path>, <path>: <the decision it needs>
//	                              a conflict of the base merge the fixer
//	                              aborted: no id (needsYouEntryRe)
//	## Optional calls
//	- <comment id> P3 <path>:<line>: <its options>   or "none"; a P3 whose
//	                              Fix leaves the choice to the author
//	                              (fix_optional.go)
//	## Defaults taken
//	- <comment id> <priority> <path>:<line>: <the option it took>; …
//	                              or "none"; an author's call whose clearly
//	                              smaller and safer option the fixer took
//	                              by default (DefaultCall): it holds nothing
//	## Stale screenshots
//	- <image URL> <page path> <state>: <what the commit changed on it>
//	                              or "none"; a screenshot of the PR
//	                              description that the fixer's commits made
//	                              untrue, which the factory retakes
//	                              (ReadStaleShot); only a fixer whose prompt
//	                              says so writes it
//
// The optional calls and the defaults taken may be left out: a report from
// before them is still whole. A "## Needs you" with nothing under it reads
// as "none" once every later heading (the optional calls, the defaults
// taken, the other reviewers) follows it, since the fixer then finished
// writing; before them it is a report still being written. The stale
// screenshots (after the defaults taken, before the other reviewers) are
// no such heading: a fixer that is not told to list them (every report from
// before them, and magnum's engine fix job) never writes the section, so
// its absence never keeps a report from being whole, and its presence
// never makes one whole. A last section, "## Other reviewers", follows: one
// line per item of the external file (fix_external.go) and what the fixer
// did with it. Magnum reads only the fixer's judgment of a review body
// there (JudgedReviews), and a report without it (one from before the
// external file) is still whole.
//
// "## Call details" (call_details.go) may come anywhere after "## Needs
// you", the skill's place for it the end: one fenced block per author's
// call under Needs you, which only the factory screen's call card draws.
// A report without it is whole, a block that does not read is no detail,
// and the section never makes a report fail. A build from before it stops
// reading at its heading, which the skill puts last for that reason.
//
// ParseFixReport reads it the way the engine's reportProblem reads a
// reviewer's report: strict about the marker and the headings, lenient
// about whitespace.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/textx"
)

var (
	// ErrFixReportMarker is the error for a report whose first line is not the
	// marker of the run asked for: another run wrote it, or none did.
	ErrFixReportMarker = errors.New("fix report: the first line is not the run's marker")
	// ErrFixReportPartial is the error for a report with a section missing,
	// empty or out of order, as when the fixer ran out of time before it
	// finished writing.
	ErrFixReportPartial = errors.New("fix report: a section is missing")
)

// FixCommit is a commit the fixer says it pushed.
type FixCommit struct {
	SHA     string // 7 to 40 hex digits, as the fixer wrote it
	Message string
}

// FixReport is what the fixer reports.
type FixReport struct {
	// Pushed are the commits on GitHub, none for "nothing".
	Pushed []FixCommit
	// Replied is the line that counts the threads the fixer replied in, as
	// written ("N threads (a fixed, b already fixed, c not a bug, d won't
	// fix)").
	Replied string
	// NeedsYou are the findings that need the author, one entry per line
	// without its "- " (`<comment id> <priority> <path>:<line>: <reason>`),
	// none for "none".
	NeedsYou []string
	// PushFailed: the fixer says its push failed ("push failed: …").
	PushFailed bool
	// Description are the changes to the PR description ("description:
	// <what changed>" lines under "## Pushed"), what changed per line.
	Description []string
	// Optional are the optional calls the fixer left the author (the P3s
	// whose Fix leaves the choice to the author), one entry per line of
	// "## Optional calls" without its "- ", in the shape of a Needs you
	// entry; none for "none" or a report without the section.
	Optional []string
	// Defaults are the author's calls whose clearly smaller and safer
	// option the fixer took by default (skills/magnum-fix/SKILL.md, section
	// 4, step 7), one entry per line of "## Defaults taken" without its
	// "- ", in the shape of a Needs you entry (DefaultEntry); none for
	// "none" or a report without the section.
	Defaults []string
	// Stale are the screenshots of the PR description that the fixer's
	// commits made untrue, which the factory retakes (the fix skill's
	// section 5 and 7), one entry per line of "## Stale screenshots" without
	// its "- " (`<image URL> <page path> <state>: <what the commit changed
	// on it>`, ReadStaleShot); none for "none" or a report without the
	// section, which only a fixer whose prompt says so writes.
	Stale []string
	// Others are the lines of "## Other reviewers" without their "- ":
	// what the fixer did with each item of the external file, in its own
	// words but for the fixed ones magnum reads (JudgedReviews); none for a
	// report without the section. A line that is no bullet is left out.
	Others []string
	// Details are the fixer's details of its author's calls ("## Call
	// details", ReadCallDetails), by comment id: the parts the call card
	// draws, each block that reads and holds its bounds; nil for a report
	// without the section.
	Details map[string]CallDetail
}

// The report's sections, in the order they come.
const (
	fixSectionPushed = iota
	fixSectionReplied
	fixSectionNeedsYou
	fixSections
)

var fixHeadings = [fixSections]string{"## Pushed", "## Replied", "## Needs you"}

// fixCommitLine is a "## Pushed" line for a commit: 7 to 40 hex digits and,
// as the format says, the message (a commit without one is still read).
var fixCommitLine = regexp.MustCompile(`^([0-9a-f]{7,40})(?:\s+(.*))?$`)

// maxQuotedFixLine bounds a malformed line quoted in an error: the line is
// the fixer's text, which may carry anything the PR did.
const maxQuotedFixLine = 120

// ParseFixReport reads the fixer's report of the run runID.
//
// The first line must be the run's marker (agents.ReportMarker), else the
// error is ErrFixReportMarker. The three sections must all follow, in order,
// each with something under its heading, else the error is
// ErrFixReportPartial; text before the first heading is ignored. An empty
// "## Needs you" followed by every later heading but the stale screenshots'
// (tailHeadings: the fixer finished writing) reads as "none"; an empty "## Pushed" or "## Replied"
// never does, as a commit list or a count left out may hide what the fixer
// did. The first two sections run to the next heading. "## Needs you" runs
// to the next heading or, after a blank line, to the first line that is not
// a "- " entry, so a loose list (a blank line between entries) keeps all of
// its entries and a closing remark after the sections is ignored. Any other
// line that does not fit its section is an error that quotes the line (not a
// sentinel).
func ParseFixReport(text string, runID string) (FixReport, error) {
	got, rest := agents.ReportRun([]byte(text))
	if runID == "" || got != runID {
		return FixReport{}, ErrFixReportMarker
	}
	bodies, tail, details, err := fixSectionBodies(string(rest))
	if err != nil {
		return FixReport{}, err
	}

	rep := FixReport{Details: ReadCallDetails(details)}
	if err := rep.readPushed(bodies[fixSectionPushed]); err != nil {
		return FixReport{}, err
	}
	if replied := bodies[fixSectionReplied]; len(replied) != 1 {
		return FixReport{}, malformedFixLine(fixSectionReplied, replied[1])
	}
	rep.Replied = bodies[fixSectionReplied][0]
	if err := rep.readNeedsYou(bodies[fixSectionNeedsYou]); err != nil {
		return FixReport{}, err
	}
	if rep.Optional, err = readEntries(optionalHeading, tail[tailOptional]); err != nil {
		return FixReport{}, err
	}
	if rep.Defaults, err = readEntries(defaultsHeading, tail[tailDefaults]); err != nil {
		return FixReport{}, err
	}
	if rep.Stale, err = readEntries(staleHeading, tail[tailStale]); err != nil {
		return FixReport{}, err
	}
	for _, line := range tail[tailOthers] {
		if entry, ok := strings.CutPrefix(line, "- "); ok && strings.TrimSpace(entry) != "" {
			rep.Others = append(rep.Others, strings.TrimSpace(entry))
		}
	}
	return rep, nil
}

const (
	// optionalHeading starts the section of the optional calls, which may
	// follow "## Needs you" (FixReport.Optional).
	optionalHeading = "## Optional calls"
	// defaultsHeading starts the section of the defaults the fixer took,
	// which may follow them (FixReport.Defaults).
	defaultsHeading = "## Defaults taken"
	// staleHeading starts the section of the stale screenshots, which may
	// follow them (FixReport.Stale).
	staleHeading = "## Stale screenshots"
	// othersHeading starts the section of the other reviewers' items, which
	// may follow them (FixReport.Others).
	othersHeading = "## Other reviewers"
)

// The sections that may follow "## Needs you", in their order.
const (
	tailOptional = iota
	tailDefaults
	tailStale
	tailOthers
	tailSections
)

var tailHeadings = [tailSections]string{optionalHeading, defaultsHeading, staleHeading, othersHeading}

// tailRequired reports whether the fixer finished writing only once the
// heading of tail section i came: every one but the stale screenshots, which
// a fixer writes only when its prompt says the factory retakes them.
func tailRequired(i int) bool { return i != tailStale }

// fixSectionBodies splits the report after its marker into the non-blank
// lines (trimmed) under each heading, and checks that every heading came
// once, in order, with something under it, but for "## Needs you" when
// every heading of tailHeadings but the stale screenshots' (tailRequired)
// came after it (whole: the fixer finished writing, and an empty Needs you
// reads as "none"). tail are the lines under each section that may follow
// "## Needs you" (tailHeadings: the optional calls, the defaults taken,
// the stale screenshots, the other reviewers), each read when
// its heading comes after the ones before it, by the same rule as Needs
// you's (nil for one that does not come). details are the lines of "##
// Call details" (detailsSection), wherever it comes after Needs you: the
// section ends at the first line outside its blocks that is neither blank
// nor a fence, or at a heading of the report's own (which also ends a
// block never closed), and that line is read as it would be without the
// section, so the sections and entries around it read as if it were not
// there.
func fixSectionBodies(rest string) (bodies [fixSections][]string, tail [tailSections][]string, details []string, err error) {
	next := fixSectionPushed    // the section whose heading is due
	in := -1                    // the section being read, -1 before the first heading
	gap := false                // a blank line follows the last section's list so far
	after := -1                 // the section after Needs you being read, -1 for Needs you's own
	var came [tailSections]bool // which headings of tailHeadings came
	var calls detailsSection    // "## Call details", in any place after Needs you
	for raw := range strings.SplitSeq(rest, "\n") {
		line := strings.TrimSpace(raw)
		if in == fixSectionNeedsYou {
			if calls.take(line) {
				continue
			}
			list := &bodies[in]
			if after >= 0 {
				list = &tail[after]
			}
			if i := slices.Index(tailHeadings[:], line); i > after {
				after, gap, came[i] = i, false, true
				continue
			}
			if strings.HasPrefix(line, "## ") || (gap && line != "" && !strings.HasPrefix(line, "- ")) {
				break // the last section ends; what follows is ignored
			}
			if line == "" {
				gap = len(*list) > 0
				continue
			}
			gap = false
			if after >= 0 {
				tail[after] = append(tail[after], line)
				continue
			}
		}
		if i := slices.Index(fixHeadings[:], line); i >= 0 {
			if i != next {
				return bodies, tail, nil, fmt.Errorf("%w: found %s where %s was due", ErrFixReportPartial, fixHeadings[i], fixHeadings[next])
			}
			in, next = i, next+1
			continue
		}
		if in == fixSectionPushed && commitDetail(raw, line, bodies[in]) {
			continue // a detail of the commit line above it: specs, guards, words
		}
		if in >= 0 && line != "" {
			bodies[in] = append(bodies[in], line)
		}
	}
	if next < fixSections {
		return bodies, tail, nil, fmt.Errorf("%w: no %s", ErrFixReportPartial, fixHeadings[next])
	}
	whole := true // the fixer finished writing: every heading it is always asked for came
	for i, c := range came {
		whole = whole && (c || !tailRequired(i))
	}
	for i, b := range bodies {
		if len(b) == 0 && (i != fixSectionNeedsYou || !whole) {
			return bodies, tail, nil, fmt.Errorf("%w: %s is empty", ErrFixReportPartial, fixHeadings[i])
		}
	}
	return bodies, tail, calls.lines, nil
}

// commitDetail reports whether raw, a "## Pushed" line as written (line,
// trimmed), is a detail of the commit line before it: indented (two spaces
// or a tab) under a commit line (the last of above, the lines kept so
// far), and no commit line itself. A fixer may list what it ran and proved
// under a commit that way; magnum ignores it.
func commitDetail(raw, line string, above []string) bool {
	indented := strings.HasPrefix(raw, "  ") || strings.HasPrefix(raw, "\t")
	return indented && line != "" && len(above) > 0 && commitLine(above[len(above)-1]) != nil && commitLine(line) == nil
}

// commitLine is fixCommitLine's match of line, a "## Pushed" line, with a
// "- " bullet before it read too; nil for no commit line.
func commitLine(line string) []string {
	return fixCommitLine.FindStringSubmatch(strings.TrimPrefix(line, "- "))
}

// isWord reports whether line is word ("nothing", "none"), in any case,
// with a period after it or none.
func isWord(line, word string) bool {
	return strings.EqualFold(strings.TrimSuffix(line, "."), word)
}

// readPushed reads the "## Pushed" lines: commits, a failed push,
// description changes, or the one line "nothing".
func (r *FixReport) readPushed(lines []string) error {
	nothing := false
	for i, line := range lines {
		m := commitLine(line)
		switch {
		case nothing:
			return malformedFixLine(fixSectionPushed, line)
		case i == 0 && isWord(line, "nothing"):
			nothing = true
		case strings.HasPrefix(strings.ToLower(line), "push failed"):
			r.PushFailed = true
		case strings.HasPrefix(strings.ToLower(line), "description:") && strings.TrimSpace(line[len("description:"):]) != "":
			r.Description = append(r.Description, strings.TrimSpace(line[len("description:"):]))
		case m != nil:
			r.Pushed = append(r.Pushed, FixCommit{SHA: m[1], Message: strings.TrimSpace(m[2])})
		default:
			return malformedFixLine(fixSectionPushed, line)
		}
	}
	return nil
}

// readNeedsYou reads the "## Needs you" lines: bullets, or the one line
// "none".
func (r *FixReport) readNeedsYou(lines []string) error {
	entries, err := readEntries(fixHeadings[fixSectionNeedsYou], lines)
	r.NeedsYou = entries
	return err
}

// readEntries reads the lines under heading, a list of entries: bullets
// (their text without "- "), or the one line "none".
func readEntries(heading string, lines []string) ([]string, error) {
	var entries []string
	none := false
	for i, line := range lines {
		entry, bullet := strings.CutPrefix(line, "- ")
		entry = strings.TrimSpace(entry)
		switch {
		case none:
			return nil, malformedLine(heading, line)
		case i == 0 && isWord(line, "none"):
			none = true
		case bullet && entry != "":
			entries = append(entries, entry)
		default:
			return nil, malformedLine(heading, line)
		}
	}
	return entries, nil
}

// malformedFixLine is the error for a line that does not fit its section.
func malformedFixLine(section int, line string) error {
	return malformedLine(fixHeadings[section], line)
}

// malformedLine is the error for a line that does not fit the section under
// heading.
func malformedLine(heading, line string) error {
	return &FixReportLineError{Heading: heading, Line: line}
}

// FixReportLineError is ParseFixReport's error for a line of a report that
// does not fit its section: the section's heading and the line, trimmed.
// Its text quotes the line, cut to maxQuotedFixLine; ReportDefect names it
// by its place alone.
type FixReportLineError struct {
	Heading, Line string
}

func (e *FixReportLineError) Error() string {
	return fmt.Sprintf("fix report: %s: unexpected line %q", e.Heading, textx.Clip(e.Line, maxQuotedFixLine))
}

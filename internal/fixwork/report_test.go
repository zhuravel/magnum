package fixwork

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
)

const fixRun = "run-fix-1"

// fixReportText is a report of fixRun built from its three bodies.
func fixReportText(pushed, replied, needs string) string {
	return agents.ReportMarker(fixRun) + "\n## Pushed\n" + pushed + "\n## Replied\n" + replied + "\n## Needs you\n" + needs + "\n"
}

func TestParseFixReportReadsTheThreeSections(t *testing.T) {
	text := fixReportText(
		"3fa9c1d Guard the nil owner in the lookup\nabcdef0123456789abcdef0123456789abcdef01 Rename the helper",
		"3 threads (2 fixed, 0 already fixed, 1 not a bug, 0 won't fix)",
		"- 2101 P1 app/models/offer.rb:42: the finding wants a schema change the author owns\n- 2102 P2 app/lib/x.rb:7: contested")
	got, err := ParseFixReport(text, fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	want := FixReport{
		Pushed: []FixCommit{
			{SHA: "3fa9c1d", Message: "Guard the nil owner in the lookup"},
			{SHA: "abcdef0123456789abcdef0123456789abcdef01", Message: "Rename the helper"},
		},
		Replied: "3 threads (2 fixed, 0 already fixed, 1 not a bug, 0 won't fix)",
		NeedsYou: []string{
			"2101 P1 app/models/offer.rb:42: the finding wants a schema change the author owns",
			"2102 P2 app/lib/x.rb:7: contested",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("report = %+v\nwant     %+v", got, want)
	}
}

func TestParseFixReportReadsNothingPushedAndNoOneNeeded(t *testing.T) {
	got, err := ParseFixReport(fixReportText("nothing", "0 threads (0 fixed, 0 already fixed, 0 not a bug, 0 won't fix)", "none"), fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	if len(got.Pushed) != 0 || got.PushFailed || len(got.NeedsYou) != 0 || got.Replied == "" {
		t.Errorf("report = %+v, want nothing pushed, no push failure, nobody needed, the replied line kept", got)
	}
}

func TestParseFixReportReadsAFailedPush(t *testing.T) {
	got, err := ParseFixReport(fixReportText("push failed: ! [rejected] HEAD -> feature (non-fast-forward)", "0 threads (0 fixed, 0 already fixed, 0 not a bug, 0 won't fix)",
		"- 2101 P1 app/models/offer.rb:42: could not push"), fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	if !got.PushFailed || len(got.Pushed) != 0 {
		t.Errorf("report = %+v, want a failed push with no commits", got)
	}
	if len(got.NeedsYou) != 1 {
		t.Errorf("NeedsYou = %q, want the one entry", got.NeedsYou)
	}
}

func TestParseFixReportIsLenientAboutWhitespaceAndWhatFollows(t *testing.T) {
	marker := agents.ReportMarker(fixRun)
	cases := map[string]string{
		"blank lines between the sections":                  marker + "\n\n## Pushed\n\nnothing\n\n## Replied\n\n0 threads\n\n## Needs you\n\nnone\n",
		"no trailing newline":                               marker + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\nnone",
		"windows line endings":                              strings.ReplaceAll(marker+"\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\nnone\n", "\n", "\r\n"),
		"indented lines and a marker with blanks before it": "\n\n" + marker + "\n  ## Pushed  \n  nothing  \n## Replied\n  0 threads\n## Needs you\n  none\n",
		"text after the sections":                           marker + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\nnone\n\nDone. Anything else?\n",
		"another heading after the sections":                marker + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\n- 7 P2 a.rb:1: why\n## Notes\nfree text\n",
		"text before the first heading":                     marker + "\nFixed what I could.\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\nnone\n",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseFixReport(text, fixRun)
			if err != nil {
				t.Fatalf("ParseFixReport: %v", err)
			}
			if got.Replied != "0 threads" || len(got.Pushed) != 0 {
				t.Errorf("report = %+v", got)
			}
		})
	}
}

// A loose Markdown list puts a blank line between its items, and every item
// is a commit or a finding the author must hear about.
func TestParseFixReportReadsEveryItemOfALooseList(t *testing.T) {
	text := agents.ReportMarker(fixRun) + `
## Pushed
3fa9c1d Guard the nil owner

abcdef0 Rename the helper

## Replied
2 threads (2 fixed, 0 already fixed, 0 not a bug, 0 won't fix)

## Needs you

- 2101 P1 a.rb:1: first

- 2102 P2 b.rb:2: second
- 2103 P3 c.rb:3: third

Closing remark, not an entry.
- 9 P1 z.rb:9: after the remark
`
	got, err := ParseFixReport(text, fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	wantPushed := []FixCommit{{SHA: "3fa9c1d", Message: "Guard the nil owner"}, {SHA: "abcdef0", Message: "Rename the helper"}}
	if !reflect.DeepEqual(got.Pushed, wantPushed) {
		t.Errorf("Pushed = %+v, want %+v", got.Pushed, wantPushed)
	}
	wantNeeds := []string{"2101 P1 a.rb:1: first", "2102 P2 b.rb:2: second", "2103 P3 c.rb:3: third"}
	if !reflect.DeepEqual(got.NeedsYou, wantNeeds) {
		t.Errorf("NeedsYou = %q, want %q", got.NeedsYou, wantNeeds)
	}
}

func TestParseFixReportRefusesAPartialReport(t *testing.T) {
	marker := agents.ReportMarker(fixRun)
	cases := map[string]string{
		"Needs you missing":       marker + "\n## Pushed\nnothing\n## Replied\n0 threads\n",
		"Replied missing":         marker + "\n## Pushed\nnothing\n## Needs you\nnone\n",
		"Pushed missing":          marker + "\n## Replied\n0 threads\n## Needs you\nnone\n",
		"only the marker":         marker + "\n",
		"headings out of order":   marker + "\n## Pushed\nnothing\n## Needs you\nnone\n## Replied\n0 threads\n",
		"a heading twice":         marker + "\n## Pushed\nnothing\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\nnone\n",
		"an empty Pushed":         marker + "\n## Pushed\n## Replied\n0 threads\n## Needs you\nnone\n",
		"an empty Replied":        marker + "\n## Pushed\nnothing\n## Replied\n\n## Needs you\nnone\n",
		"an empty Needs you":      marker + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\n\n",
		"a heading of other case": marker + "\n## pushed\nnothing\n## Replied\n0 threads\n## Needs you\nnone\n",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseFixReport(text, fixRun)
			if !errors.Is(err, ErrFixReportPartial) {
				t.Errorf("err = %v, want ErrFixReportPartial", err)
			}
			if errors.Is(err, ErrFixReportMarker) {
				t.Errorf("err = %v is also ErrFixReportMarker", err)
			}
		})
	}
}

// wholeTail is every heading that may follow "## Needs you", each with
// "none": a fixer that wrote it finished its report.
const wholeTail = "## Optional calls\nnone\n## Defaults taken\nnone\n## Other reviewers\nnone\n"

// A fixer that pushed its fix and took a default wrote "## Needs you" with
// nothing under it, then every later heading: it finished its report, and
// nothing needs the author. The report reads as whole, with no Needs you
// entry, instead of failing the run as partial (the skill still asks for
// "none" there).
func TestParseFixReportReadsAnEmptyNeedsYouOfAFinishedReportAsNone(t *testing.T) {
	const def = "2101 P2 app/models/offer.rb:42: kept the base's behavior; the other option: support blank names"
	text := agents.ReportMarker(fixRun) + "\n## Pushed\nb2b2b2b Keep blank names out of the export\n" +
		"## Replied\n1 thread (1 fixed, 0 already fixed, 0 not a bug, 0 won't fix)\n## Needs you\n\n" +
		"## Optional calls\nnone\n## Defaults taken\n- " + def + "\n## Other reviewers\nnone\n"
	got, err := ParseFixReport(text, fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	if len(got.NeedsYou) != 0 || len(got.Pushed) != 1 || got.Pushed[0].SHA != "b2b2b2b" || !slices.Equal(got.Defaults, []string{def}) {
		t.Errorf("report = %+v, want the push, the default and no Needs you entry", got)
	}
}

// An empty "## Needs you" before every later heading came is a report
// still being written, cut after it or after some of the later headings:
// partial, as before. An empty "## Pushed" or "## Replied" stays partial
// in a finished report too: a commit list or a count left out may hide
// what the fixer did.
func TestParseFixReportKeepsAnEmptyNeedsYouPartialUntilTheReportIsFinished(t *testing.T) {
	marker := agents.ReportMarker(fixRun)
	head := marker + "\n## Pushed\nnothing\n## Replied\n0 threads\n"
	cases := map[string]string{
		"cut after Needs you":             head + "## Needs you\n",
		"cut after the optional calls":    head + "## Needs you\n## Optional calls\nnone\n",
		"cut after the defaults taken":    head + "## Needs you\n## Optional calls\nnone\n## Defaults taken\nnone\n",
		"the optional calls left out":     head + "## Needs you\n## Defaults taken\nnone\n## Other reviewers\nnone\n",
		"an empty Pushed, then the rest":  marker + "\n## Pushed\n## Replied\n0 threads\n## Needs you\nnone\n" + wholeTail,
		"an empty Replied, then the rest": marker + "\n## Pushed\nnothing\n## Replied\n\n## Needs you\nnone\n" + wholeTail,
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseFixReport(text, fixRun); !errors.Is(err, ErrFixReportPartial) {
				t.Errorf("err = %v, want ErrFixReportPartial", err)
			}
		})
	}
}

// An empty "## Needs you" stays partial when only the defaults taken are left
// out of the later headings: a fixer that did not write them did not finish.
// Mutant: the defaults not among the headings a whole report needs.
func TestParseFixReportKeepsAnEmptyNeedsYouPartialWhenTheDefaultsTakenAreLeftOut(t *testing.T) {
	text := agents.ReportMarker(fixRun) + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\n\n" +
		"## Optional calls\nnone\n## Other reviewers\nnone\n"
	if _, err := ParseFixReport(text, fixRun); !errors.Is(err, ErrFixReportPartial) {
		t.Errorf("err = %v, want ErrFixReportPartial", err)
	}
}

func TestParseFixReportRefusesAReportOfAnotherRun(t *testing.T) {
	body := "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\nnone\n"
	cases := map[string]string{
		"another run's marker": agents.ReportMarker("run-fix-0") + body,
		"no marker":            body,
		"a marker mid-report":  "## Pushed\n" + agents.ReportMarker(fixRun) + body,
		"an empty report":      "",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseFixReport(text, fixRun)
			if !errors.Is(err, ErrFixReportMarker) {
				t.Errorf("err = %v, want ErrFixReportMarker", err)
			}
		})
	}
	if _, err := ParseFixReport(agents.ReportMarker("")+body, ""); !errors.Is(err, ErrFixReportMarker) {
		t.Errorf("a report asked for no run: err = %v, want ErrFixReportMarker", err)
	}
}

func TestParseFixReportQuotesAMalformedLine(t *testing.T) {
	good := func(pushed, replied, needs string) string { return fixReportText(pushed, replied, needs) }
	cases := map[string]struct{ text, quoted string }{
		"a commit without a hash":      {good("fixed the thing", "0 threads", "none"), "fixed the thing"},
		"a hash too short":             {good("abc12 Short hash", "0 threads", "none"), "abc12 Short hash"},
		"nothing next to a commit":     {good("nothing\n3fa9c1d A commit", "0 threads", "none"), "3fa9c1d A commit"},
		"two replied lines":            {good("nothing", "1 threads (1 fixed)\nand a second line", "none"), "and a second line"},
		"a needs-you line, no bullet":  {good("nothing", "0 threads", "- 7 P2 a.rb:1: why\n7 P2 a.rb:2: no bullet"), "7 P2 a.rb:2: no bullet"},
		"none next to an entry":        {good("nothing", "0 threads", "none\n- 7 P2 a.rb:1: why"), "- 7 P2 a.rb:1: why"},
		"none, a blank line, an entry": {good("nothing", "0 threads", "none\n\n- 7 P2 a.rb:1: why"), "- 7 P2 a.rb:1: why"},
		"a bullet with nothing in it":  {good("nothing", "0 threads", "-"), "-"},
		"an unknown heading in Pushed": {good("3fa9c1d A commit\n## Notes", "0 threads", "none"), "## Notes"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseFixReport(c.text, fixRun)
			if err == nil {
				t.Fatal("ParseFixReport succeeded, want an error")
			}
			if errors.Is(err, ErrFixReportMarker) || errors.Is(err, ErrFixReportPartial) {
				t.Errorf("err = %v, want a plain error, not a sentinel", err)
			}
			if !strings.Contains(err.Error(), `"`+c.quoted+`"`) {
				t.Errorf("err = %q, want the line %q quoted", err, c.quoted)
			}
		})
	}
}

func TestParseFixReportClipsALongMalformedLine(t *testing.T) {
	long := strings.Repeat("x", 500)
	_, err := ParseFixReport(fixReportText(long, "0 threads", "none"), fixRun)
	if err == nil || len(err.Error()) > 300 {
		t.Errorf("err = %v (%d bytes), want a short error", err, len(err.Error()))
	}
}

// A "## Pushed" line "description: <what changed>" records a change to the
// PR description, beside the commits or alone; "nothing" still means nothing
// at all.
func TestParseFixReportReadsADescriptionChange(t *testing.T) {
	marker := agents.ReportMarker("r-1")
	rep, err := ParseFixReport(marker+"\n## Pushed\n1a2b3c4 Fix the total\ndescription: the Deploy section lists the four migrations\n## Replied\n2 threads (2 fixed, 0 already fixed, 0 not a bug, 0 won't fix)\n## Needs you\nnone\n", "r-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Pushed) != 1 || !slices.Equal(rep.Description, []string{"the Deploy section lists the four migrations"}) {
		t.Errorf("report = %+v", rep)
	}
	rep, err = ParseFixReport(marker+"\n## Pushed\ndescription: the Deploy section lists the four migrations\n## Replied\n1 threads (1 fixed, 0 already fixed, 0 not a bug, 0 won't fix)\n## Needs you\nnone\n", "r-1")
	if err != nil || len(rep.Pushed) != 0 || len(rep.Description) != 1 {
		t.Errorf("description alone: %+v, %v", rep, err)
	}
	if _, err = ParseFixReport(marker+"\n## Pushed\nnothing\ndescription: x\n## Replied\nnone\n## Needs you\nnone\n", "r-1"); err == nil {
		t.Error("nothing followed by a description line is not an error")
	}
}

// A P3 whose Fix leaves the choice to the author is optional: the fixer
// lists it under "## Optional calls", after "## Needs you" (2026-11-08).
// The section comes after Needs you, holds "- " entries or "none", and a
// report without it, written before it or by a fixer that skipped it, is
// still whole; what follows it ("## Other reviewers") is not read.
func TestParseFixReportReadsTheOptionalCalls(t *testing.T) {
	const optional = "4302866759 P3 app/models/offer.rb:42: option A keeps the cap, option B lifts it"
	text := fixReportText("nothing", "0 threads (0 fixed, 0 already fixed, 0 not a bug, 0 won't fix)", "- 2102 P2 app/lib/x.rb:7: not fixed. contested") +
		"## Optional calls\n- " + optional + "\n\n## Other reviewers\n- 4100 rev-ann lib/a.rb:1: replied: Answer\n"
	got, err := ParseFixReport(text, fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	if !slices.Equal(got.NeedsYou, []string{"2102 P2 app/lib/x.rb:7: not fixed. contested"}) || !slices.Equal(got.Optional, []string{optional}) {
		t.Errorf("needs you %q, optional %q", got.NeedsYou, got.Optional)
	}
	for name, text := range map[string]string{
		"none":       fixReportText("nothing", "0 threads", "none") + "## Optional calls\nnone\n",
		"no section": fixReportText("nothing", "0 threads", "none") + "## Other reviewers\nnone\n",
	} {
		if got, err := ParseFixReport(text, fixRun); err != nil || len(got.Optional) != 0 || len(got.NeedsYou) != 0 {
			t.Errorf("%s: report %+v, %v; want no optional call", name, got, err)
		}
	}
	if _, err := ParseFixReport(fixReportText("nothing", "0 threads", "none")+"## Optional calls\nnone\n- 1 P3 a.rb:1: x\n", fixRun); err == nil {
		t.Error("an entry after none parses")
	}
}

// The fixer lists the author's calls whose safer option it took by default
// under "## Defaults taken" (skills/magnum-fix/SKILL.md, section 4, step 7),
// after its optional calls, and what it did with each other reviewer's item
// under "## Other reviewers", whose judgment of a review body the look reads
// (JudgedReviews): both are read, either may be left out, and a report
// before them reads as before.
func TestParseFixReportReadsTheDefaultsTakenAndTheOtherReviewers(t *testing.T) {
	text := fixReportText("nothing", "1 thread (0 fixed, 0 already fixed, 0 not a bug, 1 won't fix)",
		"- 2102 P2 app/lib/x.rb:7: not fixed. The author's call: a column or a flag") +
		"## Optional calls\nnone\n" +
		"## Defaults taken\n- 2101 P2 app/models/offer.rb:42: kept the base's behavior; the other option: support blank names\n" +
		"## Other reviewers\n- 4100000007 alice review: no reply: asks for nothing\n- 4100000008 rev-ann app/a.rb:3: replied: Fixed in 1a2b3c4\n" +
		"- 4100000009 alice review: no reply: waits for the author\n- 4100000010 rev-ann review: no reply: under Needs you\n"
	got, err := ParseFixReport(text, fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	if want := []string{"2101 P2 app/models/offer.rb:42: kept the base's behavior; the other option: support blank names"}; !slices.Equal(got.Defaults, want) {
		t.Errorf("Defaults = %q, want %q", got.Defaults, want)
	}
	if len(got.NeedsYou) != 1 || len(got.Optional) != 0 || len(got.Others) != 4 {
		t.Errorf("report = %+v, want the call under Needs you alone and the four other reviewers' lines", got)
	}
	nothing, other := JudgedReviews(got.Others)
	if !slices.Equal(nothing, []int64{4100000007}) || !slices.Equal(other, []int64{4100000010}) {
		t.Errorf("JudgedReviews = %v, %v; want 4100000007 asking for nothing, 4100000010 judged otherwise, the waiting one in neither", nothing, other)
	}
	if n, id, ok := DefaultEntry(got.Defaults[0]); !ok || id != 2101 || n.Priority != "P2" || n.Place != "app/models/offer.rb:42" {
		t.Errorf("DefaultEntry = %+v, %d, %v", n, id, ok)
	}
	for _, bad := range []string{"conflict: a.rb: which side", "4100 review: the summary", "2101 P2 description: words"} {
		if _, _, ok := DefaultEntry(bad); ok {
			t.Errorf("DefaultEntry(%q) took it as a default", bad)
		}
	}
	before, err := ParseFixReport(fixReportText("nothing", "0 threads", "none")+"## Optional calls\nnone\n## Other reviewers\nnone\n", fixRun)
	if err != nil || len(before.Defaults) != 0 || len(before.Others) != 0 {
		t.Errorf("a report without the defaults: %+v, %v", before, err)
	}
	if _, err := ParseFixReport(fixReportText("nothing", "0 threads", "none")+"## Defaults taken\nkept it\n", fixRun); err == nil {
		t.Error("a default that is no entry was read")
	}
}

// The fixer lists a screenshot of the PR description that its commits made
// untrue under "## Stale screenshots" (skills/magnum-fix/SKILL.md, section 7)
// when the prompt says the factory retakes them: never under "## Needs you",
// which asks the author. The section comes after "## Defaults taken" and
// before "## Other reviewers", and reads like the defaults: bullets or
// "none".
func TestTheReportReadsStaleScreenshots(t *testing.T) {
	const shot = "https://github.com/user-attachments/assets/0f1e2d3c-1111-4222-8333-444455556666 /login with the passkey button shown: the button's label changed"
	text := fixReportText("1a2b3c4 Rename the passkey button", "1 thread (1 fixed, 0 already fixed, 0 not a bug, 0 won't fix)",
		"- 2102 P2 app/lib/x.rb:7: not fixed. The author's call: a column or a flag") +
		"## Optional calls\nnone\n## Defaults taken\nnone\n" +
		"## Stale screenshots\n- " + shot + "\n- https://github.com/user-attachments/assets/aaaabbbb-1111-4222-8333-444455556666 /offers an empty list: the list's title changed\n" +
		"## Other reviewers\n- 4100000007 alice review: no reply: asks for nothing\n"
	got, err := ParseFixReport(text, fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	if len(got.Stale) != 2 || got.Stale[0] != shot {
		t.Errorf("Stale = %q, want the two entries without their bullets", got.Stale)
	}
	if len(got.NeedsYou) != 1 || len(got.Others) != 1 || len(got.Defaults) != 0 {
		t.Errorf("report = %+v, want the call, the other reviewer and no default beside the stale screenshots", got)
	}
	if s, ok := ReadStaleShot(got.Stale[0]); !ok || s.Page != "/login" || s.State != "with the passkey button shown" {
		t.Errorf("ReadStaleShot(%q) = %+v, %v", got.Stale[0], s, ok)
	}
	none, err := ParseFixReport(fixReportText("nothing", "0 threads", "none")+"## Stale screenshots\nnone\n", fixRun)
	if err != nil || len(none.Stale) != 0 {
		t.Errorf("a section that says none: %+v, %v", none, err)
	}
}

// Old reports and magnum's engine fix job never write the new section: a
// report without it reads exactly as before, and its absence never keeps an
// empty "## Needs you" from reading as "none" (whole): the heading is not one
// the fixer must write to have finished.
func TestAReportWithoutTheStaleSectionStillReadsWholeWithAnEmptyNeedsYou(t *testing.T) {
	marker := agents.ReportMarker(fixRun)
	head := marker + "\n## Pushed\nb2b2b2b Keep blank names out of the export\n## Replied\n1 thread (1 fixed, 0 already fixed, 0 not a bug, 0 won't fix)\n## Needs you\n\n"
	cases := map[string]string{
		"the tail as before": head + wholeTail,
		"the section out of its place, after the tail, is not read": head + wholeTail + "## Stale screenshots\n- https://github.com/user-attachments/assets/0f1e2d3c-1111-4222-8333-444455556666 /login a state: a label changed\n",
		"the section in its place":                                  head + "## Optional calls\nnone\n## Defaults taken\nnone\n## Stale screenshots\nnone\n## Other reviewers\nnone\n",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseFixReport(text, fixRun)
			if err != nil {
				t.Fatalf("ParseFixReport: %v", err)
			}
			if len(got.NeedsYou) != 0 || len(got.Pushed) != 1 {
				t.Errorf("report = %+v, want the push and no Needs you entry", got)
			}
		})
	}
	// a report from before the section is the same report it was
	old, err := ParseFixReport(head+wholeTail, fixRun)
	if err != nil || old.Stale != nil {
		t.Errorf("a report without the section: Stale = %q, %v; want nil", old.Stale, err)
	}
}

// The new heading is not required, but the old ones still are: an empty
// "## Needs you" whose tail was cut, with or without the stale section,
// stays a report still being written, as before.
func TestAnEmptyNeedsYouStaysPartialWhenTheTailIsCutWhateverTheStaleSection(t *testing.T) {
	marker := agents.ReportMarker(fixRun)
	head := marker + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\n"
	cases := map[string]string{
		"cut after the stale screenshots":          head + "## Optional calls\nnone\n## Defaults taken\nnone\n## Stale screenshots\nnone\n",
		"the stale section alone":                  head + "## Stale screenshots\nnone\n",
		"the defaults left out, the section there": head + "## Optional calls\nnone\n## Stale screenshots\nnone\n## Other reviewers\nnone\n",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseFixReport(text, fixRun); !errors.Is(err, ErrFixReportPartial) {
				t.Errorf("err = %v, want ErrFixReportPartial", err)
			}
		})
	}
}

// A line of the stale section that is no bullet and no "none" is a line
// that does not fit its section, as under the defaults: the error quotes it.
func TestAStaleScreenshotsLineThatIsNoBulletIsAMalformedLine(t *testing.T) {
	base := fixReportText("nothing", "0 threads", "none")
	for name, body := range map[string]string{
		"a bare line":         "/login: the label changed",
		"none next to a line": "none\n- https://github.com/user-attachments/assets/0f1e2d3c-1111-4222-8333-444455556666 /login a: b",
		"an empty bullet":     "-",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseFixReport(base+"## Stale screenshots\n"+body+"\n", fixRun)
			var line *FixReportLineError
			if !errors.As(err, &line) || line.Heading != "## Stale screenshots" {
				t.Errorf("err = %v, want a FixReportLineError under ## Stale screenshots", err)
			}
		})
	}
}

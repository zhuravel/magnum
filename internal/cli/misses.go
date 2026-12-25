package cli

// `magnum misses`: what the retro found other reviewers caught on PRs magnum
// reviewed and its own review did not (the registry's misses table, written
// by the daemon's retro), and with --declines how the authors answered
// magnum's own findings (declines). Read-only: it never asks GitHub or the
// daemon.

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const missesUsage = "[<ref>] [--all] [--class miss|not_issue|style|outside|unclassified] [--factory] [--declines] [--json]"

const (
	// missesLessonRunes cuts the lesson when stdout is not a terminal.
	missesLessonRunes = 120
	// missesDefaultWidth is the terminal width when it cannot be read.
	missesDefaultWidth = 160
	// missesMinLesson keeps a narrow terminal from cutting the lesson to nothing.
	missesMinLesson = 30
	// missesTitleRunes and missesWhereRunes cut the other long columns.
	missesTitleRunes = 40
	missesWhereRunes = 44
)

// missesClass is a --class value with what it means.
type missesClass struct{ name, desc string }

// missesClasses are the --class values.
var missesClasses = []missesClass{
	{store.MissMiss, "a real defect a careful reviewer should have reported"},
	{store.MissNotIssue, "the comment is wrong, already handled or a question"},
	{store.MissStyle, "taste or naming, no effect on behaviour"},
	{store.MissOutside, "about code magnum did not review or the PR did not change, or a product choice; or no miss after all (caught, summary)"},
	{store.MissUnclassified, "stored without a classifier"},
}

func newMissesCmd(c *Context) *cobra.Command {
	var f missesFlags
	cmd := newCommand(groupInspect, "misses "+missesUsage, "what other reviewers caught on closed PRs that magnum's review did not",
		"List what other reviewers commented on pull requests magnum reviewed, as the retro classified it (`magnum "+
			"retro` runs one now; [learn] enabled = true runs one daily). Comments magnum had already posted never "+
			"appear, except on a PR the factory published, where one the factory's local review missed is a "+
			"factory-origin miss (RAISED posted). By default it shows the real misses nobody drew a lesson from yet "+
			"(class miss, state new), the posted ones left out: they teach magnum's review nothing; --class picks "+
			"another class and --all lists every class and every state (with --class: that class in every state), "+
			"the posted ones included. --factory lists only the factory-origin misses, the posted ones included. A "+
			"<ref> shows one PR's.\n\n"+
			"STATE (with --all) is new until a notes curation used the miss (a proposal accounting for it was applied) "+
			"or it was dismissed (in two rejected proposals; one a skill proposal dismissed says why and which, "+
			"\"dismissed: found at the baseline (skill proposal 12)\", as a decline's does); a miss of class miss and scope repo goes to its "+
			"repository's next notes curation. PROPOSAL, when one is, is the latest notes proposal a miss was given to "+
			"and where that stands (`magnum notes <repo> --review`). RAISED says what magnum did with the point: rejected:<reason> when its judge "+
			"raised a similar finding and rejected it, posted when its posted round caught it (a factory-origin miss only), "+
			"blank when it never raised it. ORIGIN, when a row has one, is factory for a comment on a PR the factory "+
			"published that its local review round missed, with the stage the retro's agent placed it at: factory:plan "+
			"(the ticket or your answers decided the point, or the factory should have asked), factory:code (the plan was "+
			"right, the code is wrong) or factory:review (its local review should have caught it). CLASS says why a comment is outside: "+
			"outside:before_review (made before magnum's first review of the PR), :file_changed (on a later push that "+
			"changed its file), :not_descendant (on a commit that does not descend from the one magnum reviewed), "+
			":no_compare (GitHub could not compare the two), :body_unreviewed (a review summary on a commit magnum did "+
			"not review) or :classifier (the retro's agent said so); --json has it as outside_reason, with comment_sha, "+
			"the commit the comment was made on, and origin, stage and posted_caught. WHERE is path:line, or - for a review summary. The lesson is cut to fit "+
			"the terminal.\n\n"+
			"--declines lists instead how the authors answered magnum's own findings, as the retro classified their "+
			"replies: by default the findings they declined or argued that no lesson was drawn from yet (state new), "+
			"with --all every answer in every state. PRIO is the finding's priority as posted; OUTCOME is fixed, "+
			"declined, deferred, argued, question or unrelated; VERDICT, for a declined or argued finding, says whether "+
			"magnum was wrong, ranked it too high (over_ranked), lacked the repository's context (missing_context, "+
			"which with SCOPE repo also became a miss for the repository's notes) or was right; a wrong, over-ranked "+
			"or missing-context finding has a lesson.",
		func(pos []string) int { return runMisses(c, f, pos) })
	fs := cmd.Flags()
	fs.BoolVar(&f.all, "all", false, "every class and every state (not only new misses); with --declines, every answer")
	fs.StringVar(&f.class, "class", "", "only this `class`: miss, not_issue, style, outside or unclassified (default: miss)")
	fs.BoolVar(&f.factory, "factory", false, "only the misses of PRs the factory published that its local review missed")
	fs.BoolVar(&f.declines, "declines", false, "how authors answered magnum's own findings (default: the declined and argued ones still new)")
	fs.BoolVar(&f.json, "json", false, "print JSON")
	_ = cmd.RegisterFlagCompletionFunc("class", completeFlag(completeMissClasses))
	cmd.ValidArgsFunction = completeFirst(c.completeClosedPRs)
	return cmd
}

// missesFlags are the parsed `magnum misses` flags.
type missesFlags struct {
	all, json, declines, factory bool
	class                        string
}

// completeMissClasses offers the --class values.
func completeMissClasses(string) []cobra.Completion {
	out := make([]cobra.Completion, 0, len(missesClasses))
	for _, k := range missesClasses {
		out = append(out, cobra.CompletionWithDesc(k.name, k.desc))
	}
	return out
}

func runMisses(c *Context, f missesFlags, pos []string) int {
	if len(pos) > 1 {
		return inspUsage(c, "misses", "at most one <ref>", missesUsage)
	}
	class := strings.ToLower(strings.TrimSpace(f.class))
	if class != "" && !slices.ContainsFunc(missesClasses, func(k missesClass) bool { return k.name == class }) {
		return inspUsage(c, "misses", fmt.Sprintf("--class %q: want miss, not_issue, style, outside or unclassified", f.class), missesUsage)
	}
	if f.declines && (f.class != "" || f.factory) {
		return inspUsage(c, "misses", "--class and --factory pick misses; --declines lists answers to magnum's findings", missesUsage)
	}
	a, err := inspOpenApp(c, false)
	if err != nil {
		return cmdFail(c, "misses", err)
	}
	defer a.Close()
	ctx, cancel := signalContext()
	defer cancel()

	var prID int64
	if len(pos) == 1 {
		pr, err := retroLookupPR(ctx, a.Store, a.Refs(), pos[0])
		if err != nil {
			return cmdFail(c, "misses", err)
		}
		prID = pr.ID
	}
	if f.declines {
		return runDeclines(ctx, c, f, a.Store, defaultRepo(a.Config), prID)
	}
	filter := missesFilter(class, f.all, f.factory)
	filter.PRID = prID
	ms, err := a.Store.Misses(ctx, filter)
	if err != nil {
		return cmdFail(c, "misses", err)
	}
	if f.json {
		if ms == nil {
			ms = []store.Miss{}
		}
		if err := writeJSON(c.Stdout, ms); err != nil {
			return cmdFail(c, "misses", err)
		}
		return 0
	}
	if len(ms) == 0 {
		fmt.Fprintln(c.Stdout, missesNone(class, f.all, f.factory))
		return 0
	}
	missesRender(c.Stdout, ms, defaultRepo(a.Config), missesTermWidth(c.Stdout), len(filter.States) != 1)
	return 0
}

// missesFilter is the registry query: class miss and state new, unless --class
// names another class or --all lifts the state (and, without --class, the
// class). The misses only magnum's posted round caught (factory-origin
// misses only) come with --all, and with --factory, which keeps only the
// factory-origin misses.
func missesFilter(class string, all, factory bool) store.MissFilter {
	f := store.MissFilter{WithPostedCaught: all || factory}
	if factory {
		f.Origins = []string{store.MissOriginFactory}
	}
	switch {
	case class != "":
		f.Classes = []string{class}
	case !all:
		f.Classes = []string{store.MissMiss}
	}
	if !all {
		f.States = []string{store.MissNew}
	}
	return f
}

// missesNone explains an empty list.
func missesNone(class string, all, factory bool) string {
	what, more := "no new misses", "; --all lists every class and state"
	switch {
	case factory && all:
		what, more = "no factory-origin comments recorded", ""
	case factory:
		what = "no new factory-origin misses"
	case all && class == "":
		what, more = "no misses recorded", ""
	case all:
		what, more = "no "+class+" comments recorded", ""
	case class != "" && class != store.MissMiss:
		what = "no new " + class + " comments"
	}
	return what + " yet (`magnum retro` runs a retro now; [learn] enabled = true schedules one daily" + more + ")"
}

// missesTermWidth is the width in columns of w when it is a terminal, else 0
// (tests replace it): $COLUMNS when set, then the terminal's own answer, else
// missesDefaultWidth.
var missesTermWidth = func(w io.Writer) int {
	f, ok := w.(*os.File)
	if !ok || !actTerminal(f) {
		return 0
	}
	if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n > 0 {
		return n
	}
	if cols, _, err := term.GetSize(f.Fd()); err == nil && cols > 0 {
		return cols
	}
	return missesDefaultWidth
}

// missesRender prints the table. Everything from GitHub or the classifier
// goes through statusSafe. STATE is shown when the listing's states vary
// (states), PROPOSAL when a miss listed was given to a notes proposal,
// ORIGIN when one has an origin (missesOrigin). The lesson is the last
// column and is cut to the terminal's width (width > 0) or to
// missesLessonRunes.
func missesRender(w io.Writer, ms []store.Miss, defRepo string, width int, states bool) {
	proposals := slices.ContainsFunc(ms, func(m store.Miss) bool { return m.ProposalID != nil })
	origins := slices.ContainsFunc(ms, func(m store.Miss) bool { return m.Origin != "" })
	header := []string{"PR", "REVIEWER", "WHERE", "CLASS", "SEV"}
	if states {
		header = append(header, "STATE")
	}
	header = append(header, "RAISED")
	if proposals {
		header = append(header, "PROPOSAL")
	}
	if origins {
		header = append(header, "ORIGIN")
	}
	header = append(header, "TITLE")
	rows := make([][]string, 0, len(ms))
	lessons := make([]string, 0, len(ms))
	for _, m := range ms {
		row := []string{
			actRefLabel(defRepo, m.Repo, m.Number),
			inspOrDash(statusSafe(m.Reviewer, 0)),
			missesWhere(m),
			missesClassCell(m),
			inspOrDash(statusSafe(m.Severity, 0)),
		}
		if states {
			row = append(row, missesState(m.State, m.Dismissed, m.DismissedBy))
		}
		row = append(row, missesRaised(m))
		if proposals {
			row = append(row, missesProposal(m))
		}
		if origins {
			row = append(row, missesOrigin(m))
		}
		rows = append(rows, append(row, inspOrDash(statusSafe(m.Title, missesTitleRunes))))
		lessons = append(lessons, statusSafe(m.Lesson, 0))
	}
	missesTable(w, header, rows, lessons, width)
}

// missesState is a row's STATE: its state, and for one a skill proposal's
// decision dismissed, why and which ("dismissed: found at the baseline
// (skill proposal 12)").
func missesState(state, dismissed string, by *int64) string {
	s := statusSafe(state, 0)
	if state != store.MissDismissed || dismissed == "" || by == nil {
		return s
	}
	return fmt.Sprintf("%s: %s (skill proposal %d)", s, statusSafe(dismissed, 0), *by)
}

// missesProposal is the latest notes proposal the miss was given to and its
// state ("12 applied"), blank when none.
func missesProposal(m store.Miss) string {
	if m.ProposalID == nil {
		return ""
	}
	return strconv.FormatInt(*m.ProposalID, 10) + " " + statusSafe(m.ProposalState, 0)
}

// missesPlace is the comment's place, path:line ("" for a review summary).
func missesPlace(m store.Miss) string {
	if m.Path == "" {
		return ""
	}
	s := statusSafe(m.Path, 0)
	if m.Line > 0 {
		s += ":" + strconv.Itoa(m.Line)
	}
	return s
}

// missesWhere is the comment's place, path:line, "-" for a review summary;
// a long path keeps its tail.
func missesWhere(m store.Miss) string {
	s := missesPlace(m)
	if s == "" {
		return "-"
	}
	if r := []rune(s); len(r) > missesWhereRunes {
		s = "…" + string(r[len(r)-missesWhereRunes+1:])
	}
	return s
}

// declinesFilter is the registry query of --declines: the findings authors
// declined or argued that are still new, unless --all lifts both.
func declinesFilter(all bool, prID int64) store.DeclineFilter {
	f := store.DeclineFilter{PRID: prID}
	if !all {
		f.Outcomes = []string{store.DeclineDeclined, store.DeclineArgued}
		f.States = []string{store.MissNew}
	}
	return f
}

// runDeclines is `magnum misses --declines`: the answers to magnum's own
// findings (store.Declines), of one PR when prID is set.
func runDeclines(ctx context.Context, c *Context, f missesFlags, st *store.Store, defRepo string, prID int64) int {
	ds, err := st.Declines(ctx, declinesFilter(f.all, prID))
	if err != nil {
		return cmdFail(c, "misses", err)
	}
	if f.json {
		if ds == nil {
			ds = []store.Decline{}
		}
		if err := writeJSON(c.Stdout, ds); err != nil {
			return cmdFail(c, "misses", err)
		}
		return 0
	}
	if len(ds) == 0 {
		what, more := "no new declined or argued findings", "; --all lists every answer"
		if f.all {
			what, more = "no answers to magnum's findings recorded", ""
		}
		fmt.Fprintln(c.Stdout, what+" yet (`magnum retro` runs a retro now; [learn] enabled = true schedules one daily"+more+")")
		return 0
	}
	declinesRender(c.Stdout, ds, defRepo, missesTermWidth(c.Stdout))
	return 0
}

// declinesRender prints the --declines table, as missesRender does the
// misses: every text through statusSafe, the lesson last and cut to the
// terminal's width (width > 0) or to missesLessonRunes.
func declinesRender(w io.Writer, ds []store.Decline, defRepo string, width int) {
	header := []string{"PR", "PRIO", "WHERE", "OUTCOME", "VERDICT", "SCOPE", "STATE", "TITLE"}
	rows := make([][]string, 0, len(ds))
	lessons := make([]string, 0, len(ds))
	for _, d := range ds {
		where := missesWhere(store.Miss{Path: d.Path, Line: d.Line})
		rows = append(rows, []string{
			actRefLabel(defRepo, d.Repo, d.Number),
			inspOrDash(statusSafe(d.Priority, 0)),
			where,
			statusSafe(d.Outcome, 0),
			inspOrDash(statusSafe(d.Verdict, 0)),
			inspOrDash(statusSafe(d.Scope, 0)),
			missesState(d.State, d.Dismissed, d.DismissedBy),
			inspOrDash(statusSafe(d.Title, missesTitleRunes)),
		})
		lessons = append(lessons, statusSafe(d.Lesson, 0))
	}
	missesTable(w, header, rows, lessons, width)
}

// missesTable prints header and rows with the lessons as a last LESSON
// column, cut to what the terminal's width leaves (width > 0) or to
// missesLessonRunes.
func missesTable(w io.Writer, header []string, rows [][]string, lessons []string, width int) {
	budget := missesLessonRunes
	if width > 0 {
		// tabwriter pads every column to its widest cell plus two.
		used := 0
		for i := range header {
			cell := utf8.RuneCountInString(header[i])
			for _, r := range rows {
				cell = max(cell, utf8.RuneCountInString(r[i]))
			}
			used += cell + 2
		}
		budget = max(width-used, missesMinLesson)
	}
	tw := inspTable(w)
	fmt.Fprintln(tw, strings.Join(header, "\t")+"\tLESSON")
	for i, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t")+"\t"+inspOrDash(textx.Clip(lessons[i], budget)))
	}
	_ = tw.Flush()
}

// missesClassCell is a row's CLASS: its class, and for an outside comment
// why it is outside (outside:before_review), when the row says.
func missesClassCell(m store.Miss) string {
	if m.OutsideReason == "" {
		return statusSafe(m.Class, 0)
	}
	return statusSafe(m.Class, 0) + ":" + statusSafe(m.OutsideReason, 0)
}

// missesOrigin is a row's ORIGIN: factory, with the stage when the retro's
// agent gave one (factory:plan), blank for a comment of no origin.
func missesOrigin(m store.Miss) string {
	if m.Origin == "" || m.Stage == "" {
		return statusSafe(m.Origin, 0)
	}
	return statusSafe(m.Origin, 0) + ":" + statusSafe(m.Stage, 0)
}

// missesRaised is what magnum did with the point: rejected:<reason>,
// covered when it had the point in time and dropped it as a duplicate of a
// thread that has it (store.Miss.Covered: no wrong rejection), posted when its
// posted round caught it (a factory-origin miss only), or blank when it
// never raised it.
func missesRaised(m store.Miss) string {
	if m.PostedCaught {
		return "posted"
	}
	if m.Covered {
		return "covered"
	}
	if m.Raised != store.MissRaisedRejected {
		return ""
	}
	if m.ReasonCode == "" {
		return store.MissRaisedRejected
	}
	return store.MissRaisedRejected + ":" + statusSafe(m.ReasonCode, 0)
}

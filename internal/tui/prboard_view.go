package tui

import (
	"cmp"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/textx"
)

// RenderPRBoard renders the board once, for output that is not
// interactive and for tests: the title bar, the state summary, the column
// headings and every row of opts.DefaultView and opts.DefaultOwner (in
// opts.DefaultSort order, largest first), fitted to width (0 = no limit). It uses the dark palette and no cursor;
// ages count from opts.Now.
func RenderPRBoard(rows []PRBoardRow, width int, opts PRBoardOptions) string {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Title == "" {
		opts.Title = defaultBoardTitle
	}
	by := opts.DefaultSort
	if !by.valid() {
		by = SortUpdated
	}
	view := opts.DefaultView
	if !view.valid() {
		view = ViewAll
	}
	scoped := scopeRows(rows, opts.Repo)
	owner := strings.TrimSpace(opts.DefaultOwner)
	if owned := ownedBy(scoped, owner); len(owned) > 0 {
		scoped = owned
	} else {
		owner = "" // an owner without PRs shows every owner, as on the live board
	}
	st := defaultStyles
	p := newPRBPainter(st, newPRBPalette(st), newGlyphs(opts.Icons), opts.Now(), selfSet(opts.SelfLogins), scoped, by, true)
	p.judge = opts.Judge
	sorted := SortPRBoard(FilterPRBoard(scoped, view, opts.SelfLogins), by, true)
	lay := p.layout(scoped, width)
	w := width
	if w <= 0 {
		w = lay.total()
	}
	lines := []string{p.titleLine(w, opts.Title, opts.Repo, owner, view, len(sorted), "", len(sorted), 0, "", "", nil), p.summaryLine(w), p.headerLine(lay, w), p.rule(w, 0, false)}
	section := slices.IndexFunc(sorted, func(r PRBoardRow) bool { return r.Recent })
	for i, r := range sorted {
		if i == section {
			lines = append(lines, p.recentHeading(w, opts.RecentClosed, len(sorted)-section))
		}
		lines = append(lines, p.rowLine(r, lay, w, false, false))
	}
	if len(sorted) == 0 {
		lines = append(lines, "  "+st.Dim.Render("no open pull requests"))
	}
	return strings.Join(lines, "\n")
}

// prbPalette is the board's own looks on top of styles: state pills,
// verdict colors and the cursor row's background. 16 ANSI colors only.
type prbPalette struct {
	rule, mine, num, add, del, green, red, yellow, tag, sorted, bold lipgloss.Style

	ruleColor, dim, selBg color.Color
	pills, dots           map[string]lipgloss.Style
	slotDots              map[string]lipgloss.Style // a slot state's color (dashboard)
	// named are the colors a badge may ask for ([board] badges color):
	// red, green, yellow, blue, magenta, cyan and gray, as the pills use them.
	named map[string]lipgloss.Style
	// rainbow are the shimmer's colors, in bold, in the order they slide
	// across the state cell of a PR that needs the operator (needsMeCell).
	rainbow []lipgloss.Style
	// auto is the pill of a PR magnum approved as the operator (autoCell).
	auto lipgloss.Style
}

func newPRBPalette(st styles) prbPalette {
	pick := lipgloss.LightDark(st.dark)
	faint := pick(lipgloss.White, lipgloss.BrightBlack)
	dim := pick(lipgloss.BrightBlack, lipgloss.White)
	green := pick(lipgloss.Green, lipgloss.BrightGreen)
	red := pick(lipgloss.Red, lipgloss.BrightRed)
	yellow := pick(lipgloss.Yellow, lipgloss.BrightYellow)
	blue := pick(lipgloss.Blue, lipgloss.BrightBlue)
	magenta := pick(lipgloss.Magenta, lipgloss.BrightMagenta)
	fg := func(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }
	// A pill is the state's color in reverse video: the color fills the
	// badge and the text takes the terminal's own background, which reads
	// on every theme (a fixed black or white text does not).
	pill := func(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Bold(true).Foreground(c).Reverse(true) }
	yellowPill, redPill := pill(yellow), pill(red)
	gone := fg(dim).Italic(true)
	cyan := pick(lipgloss.Cyan, lipgloss.BrightCyan)
	return prbPalette{
		named: map[string]lipgloss.Style{"red": fg(red), "green": fg(green), "yellow": fg(yellow), "blue": fg(blue),
			"magenta": fg(magenta), "cyan": fg(cyan), "gray": fg(dim), "grey": fg(dim)},
		rainbow: []lipgloss.Style{fg(red).Bold(true), fg(yellow).Bold(true), fg(green).Bold(true),
			fg(cyan).Bold(true), fg(blue).Bold(true), fg(magenta).Bold(true)},
		auto: pill(cyan),
		rule: fg(faint), mine: fg(magenta), num: lipgloss.NewStyle().Bold(true),
		add: fg(green), del: fg(red), green: fg(green), red: fg(red), yellow: fg(yellow),
		tag:       fg(dim).Italic(true),
		sorted:    lipgloss.NewStyle().Bold(true).Foreground(st.Accent.GetForeground()),
		bold:      lipgloss.NewStyle().Bold(true),
		ruleColor: faint, dim: dim, selBg: faint,
		pills: map[string]lipgloss.Style{
			"queued": yellowPill, "rereview_pending": yellowPill,
			"reviewing":       pill(blue),
			"reviewed":        pill(green),
			"needs_attention": redPill, "paused": redPill,
			"baseline": fg(dim), "ineligible": gone, "ignored": gone, "closed": gone, "released": gone,
			"merged": gone, "merged_unreviewed": redPill,
		},
		dots: map[string]lipgloss.Style{
			"queued": fg(yellow), "rereview_pending": fg(yellow), "reviewed": fg(green),
			"claiming": fg(blue), "reviewing": fg(blue), "verifying": fg(blue),
			"needs_attention": fg(red), "paused": fg(red),
			"baseline": fg(dim), "ineligible": fg(dim), "ignored": fg(dim), "closed": fg(dim), "releasing": fg(dim), "released": fg(dim),
			"merged": fg(dim), "merged_unreviewed": fg(red),
		},
		slotDots: map[string]lipgloss.Style{
			"free": fg(green), "claimed": fg(blue), "busy": fg(blue), "held": fg(magenta),
			"provisioning": fg(yellow), "releasing": fg(yellow), "dirty_schema": fg(yellow),
			"broken": fg(red), "lost": fg(red), "observed": lipgloss.NewStyle(), "removing": fg(dim), "removed": fg(dim),
		},
	}
}

// prbStateLabels are the state names the board shows.
var prbStateLabels = map[string]string{
	"rereview_pending": "re-review", "needs_attention": "attention",
	// baseline: open before magnum began watching the repository (the card says what starts a review)
	"baseline": "not reviewed",
	// ineligible: the configuration skips it (SkipReason says why)
	"ineligible": "skipped",
}

func stateLabel(state string) string {
	s := normState(state)
	if l, ok := prbStateLabels[s]; ok {
		return l
	}
	return strings.ReplaceAll(s, "_", " ")
}

// verdictSeparators turns a verdict's dashes and spaces into underscores;
// built once, as normVerdict runs twice per comparison of the reviewers'
// sort.
var verdictSeparators = strings.NewReplacer("-", "_", " ", "_")

// normVerdict folds GitHub's review events and magnum's verdicts into
// approved, changes_requested, commented, dismissed or pending.
func normVerdict(s string) string {
	v := verdictSeparators.Replace(strings.ToLower(strings.TrimSpace(s)))
	switch v {
	case "approved", "approve":
		return "approved"
	case "changes_requested", "request_changes", "changes":
		return "changes_requested"
	case "commented", "comment":
		return "commented"
	case "dismissed":
		return "dismissed"
	case "", "pending", "requested", "review_requested":
		return "pending"
	}
	return v
}

// verdictRank orders reviewers: blockers first, then approvals, comments,
// dismissed reviews and finally reviews still to come.
func verdictRank(v string) int {
	switch v {
	case "changes_requested":
		return 0
	case "approved":
		return 1
	case "commented":
		return 2
	case "dismissed":
		return 3
	case "pending":
		return 5
	}
	return 4
}

// seg is a run of text in one style. Cells are built from segs so a row
// overlay (the cursor's background, a muted row's dim) reaches every run:
// a style rendered around already styled text would end at its first reset.
type seg struct {
	text string
	st   lipgloss.Style
}

type cell []seg

func (c cell) width() int {
	w := 0
	for _, s := range c {
		w += ansi.StringWidth(s.text)
	}
	return w
}

// fit cuts c to w cells, ending in an ellipsis when it had to cut.
func (c cell) fit(w int) cell { return c.fitWhole(w, 0) }

// fitWhole is fit that never cuts the first whole runs: one that does not
// fit is left out, the ellipsis taking its place.
func (c cell) fitWhole(w, whole int) cell {
	if w <= 0 {
		return nil
	}
	if c.width() <= w {
		return c
	}
	room := w - 1
	var out cell
	var last lipgloss.Style
	for i, s := range c {
		last = s.st
		if sw := ansi.StringWidth(s.text); sw <= room {
			out = append(out, s)
			room -= sw
			continue
		}
		if i >= whole {
			if cut := strings.TrimRight(ansi.Truncate(s.text, room, ""), " "); cut != "" {
				out = append(out, seg{cut, s.st})
			}
		}
		break
	}
	return append(out, seg{"…", last})
}

// fitLeft cuts c to w cells from the LEFT, keeping its tail and starting
// with an ellipsis when it had to cut: a PR reference keeps "#N" and the end
// of a long repository name rather than losing the number.
func (c cell) fitLeft(w int) cell {
	if w <= 0 {
		return nil
	}
	if c.width() <= w {
		return c
	}
	room := w - 1
	var out cell
	var first lipgloss.Style
	for _, s := range slices.Backward(c) {

		first = s.st
		if sw := ansi.StringWidth(s.text); sw <= room {
			out = append(cell{s}, out...)
			room -= sw
			continue
		}
		if room > 0 {
			if cut := strings.TrimLeft(ansi.TruncateLeft(s.text, ansi.StringWidth(s.text)-room, ""), " "); cut != "" {
				out = append(cell{{cut, s.st}}, out...)
			}
		}
		break
	}
	return append(cell{{"…", first}}, out...)
}

// render styles each run, passing its style through ov first (nil = as is).
func (c cell) render(ov func(lipgloss.Style) lipgloss.Style) string {
	var b strings.Builder
	for _, s := range c {
		if s.text == "" {
			continue
		}
		st := s.st
		if ov != nil {
			st = ov(st)
		}
		b.WriteString(st.Render(s.text))
	}
	return b.String()
}

func spaces(n int) string { return strings.Repeat(" ", max(n, 0)) }

// spread puts left and right on one line of width cells, right-aligned;
// left gives way first.
func spread(left, right string, width int) string {
	lw, rw := ansi.StringWidth(left), ansi.StringWidth(right)
	switch {
	case width <= 0:
		return left + "  " + right
	case rw == 0:
		return truncate(left, width)
	case lw+1+rw > width:
		if width-rw-1 < 12 {
			return truncate(left, width)
		}
		left = truncate(left, width-rw-1)
		lw = ansi.StringWidth(left)
	}
	return left + spaces(width-lw-rw) + right
}

// shortAge renders an age for a narrow column: "now", "7m", "3h", "2d",
// "3w", "5mo", "2y".
func shortAge(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < day:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d < 14*day:
		return fmt.Sprintf("%dd", int(d/day))
	case d < 60*day:
		return fmt.Sprintf("%dw", int(d/(7*day)))
	case d < 365*day:
		return fmt.Sprintf("%dmo", int(d/(30*day)))
	}
	return fmt.Sprintf("%dy", int(d/(365*day)))
}

// compactNum renders a count in at most four cells: "41", "1.2k", "12k",
// "1.3M".
func compactNum(n int) string {
	switch {
	case n < 1000:
		return strconv.Itoa(n)
	case n < 10_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1000), ".0") + "k"
	case n < 1_000_000:
		return fmt.Sprintf("%dk", n/1000)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1e6), ".0") + "M"
}

// prbCol is a table column.
type prbCol int

const (
	colRef prbCol = iota // the repository (owner/ shown when the board spans several owners)
	colNum               // the PR number
	colTitle
	colAuthor
	colAssignee
	colUpdated
	colRequested // when a review was last requested, starred when from me
	colState
	colLastReview
	colFindings
	colCI
	colStaging // one glyph per staging env (STAGE); shown only when a row in scope has any
	colSince
	colReviewers
	prbNumCols
)

var prbColTitles = [prbNumCols]string{"REPO", "#", "TITLE", "AUTHOR", "ASSIGNEE", "UPDATED", "REQUESTED", "STATE", "LAST REVIEW", "FINDINGS", "CI", "STAGE", "SINCE REVIEW", "REVIEWERS"}

// dropStage stands in prbDropOrder for the stage of a running round's state
// cell ("simplify · 17m" becomes "17m"): it gives way where it stands, its
// time only when the column is narrower still. It is no column.
const dropStage = prbNumCols

var (
	// prbDropOrder is which columns give way, in turn, on a narrow screen.
	prbDropOrder = []prbCol{colAssignee, colSince, colStaging, colAuthor, colRequested, colUpdated, dropStage, colCI, colLastReview, colReviewers, colFindings}
	// prbFlexMin is the narrowest the flexible columns get; the others
	// keep their content's width (up to prbCap).
	prbFlexMin = map[prbCol]int{colTitle: 18, colReviewers: 12}
	prbCap     = map[prbCol]int{colRef: 28, colNum: 7, colAuthor: 14, colAssignee: 14, colRequested: 10, colLastReview: 22, colFindings: 22, colCI: 24, colReviewers: 44}
	// prbRichFindingsCap is the findings' cap when priorities carry marks
	// (two cells each) and the verdict is an emoji.
	prbRichFindingsCap = 32
)

const prbMarkW = 2 // the cursor mark before each row

func prbRightAligned(c prbCol) bool { return c == colUpdated || c == colNum }

func sortColumn(s PRSort) prbCol {
	switch s {
	case SortLastReview:
		return colLastReview
	case SortReviewerActivity:
		return colReviewers
	case SortRequested:
		return colRequested
	case SortChanges:
		return colSince
	case SortState:
		return colState
	}
	return colUpdated
}

// prbPainter draws the board's parts for one frame.
type prbPainter struct {
	st      styles
	pal     prbPalette
	g       glyphs
	now     time.Time
	self    map[string]bool
	all     []PRBoardRow // every row in scope: counts and column widths
	owners  bool         // rows span several owners, so refs name them
	anyMine bool         // some last review is mine: that column keeps room for ★
	anyAsk  bool         // some review was requested from me: the requested column keeps room for ★
	sort    PRSort
	desc    bool
	judge   string // PRBoardOptions.Judge
	frame   int    // the frame of the reviewing pills' spinner (glyphs.working)
	// shimmer is the frame of the needs-you cells' shimmer (0 = still);
	// colorless draws those cells in bold reverse video instead (NO_COLOR,
	// a terminal without colors).
	shimmer   int
	colorless bool
	// anyStaging: some row carries a staging status, so the STAGE column
	// shows.
	anyStaging bool
}

func newPRBPainter(st styles, pal prbPalette, g glyphs, now time.Time, self map[string]bool, all []PRBoardRow, by PRSort, desc bool) prbPainter {
	p := prbPainter{st: st, pal: pal, g: g, now: now, self: self, all: all, sort: by, desc: desc}
	owners := map[string]bool{}
	for _, r := range all {
		if o, _, _ := prRefParts(r); o != "" {
			owners[strings.ToLower(o)] = true
		}
		if r.LastReview != nil && p.isMine(r.LastReview.Login, r.LastReview.Mine) {
			p.anyMine = true
		}
		if q := r.RequestedToMe; q != nil && !q.At.IsZero() {
			p.anyAsk = true
		}
		if len(r.Stagings) > 0 {
			p.anyStaging = true
		}
	}
	p.owners = len(owners) > 1
	return p
}

// glyphW is the widest verdict glyph.
func (p *prbPainter) glyphW() int {
	w := 0
	for _, g := range []string{p.g.approved, p.g.changes, p.g.commented, p.g.pending, p.g.dismissed, p.g.other} {
		w = max(w, ansi.StringWidth(g))
	}
	return w
}

func (p *prbPainter) isMine(login string, mine bool) bool {
	return mine || p.self[textx.FoldLogin(login)]
}

func (p *prbPainter) dash() cell { return cell{{p.g.dash, p.st.Dim}} }

func (p *prbPainter) arrow() string {
	if p.desc {
		return p.g.sortDesc
	}
	return p.g.sortAsc
}

func (p *prbPainter) colTitle(c prbCol) string {
	if c == sortColumn(p.sort) {
		return prbColTitles[c] + " " + p.arrow()
	}
	return prbColTitles[c]
}

// prbCells are one row's cells; the reviewers are chips joined only once
// the column's width is known. stateAlt are the state cell's narrower
// forms, widest first (a running round's without its stage, then without
// its time, keeping its kind's mark, then the pill alone); none when it has
// no other.
type prbCells struct {
	c        [prbNumCols]cell
	revs     []cell
	stateAlt []cell
	// lastAlt are the LAST REVIEW cell's narrower forms, widest first (the
	// replies marker stays, the age and the stale mark go); none when it has
	// no other.
	lastAlt []cell
}

func (p *prbPainter) cells(r PRBoardRow, since [3]int) prbCells {
	var cs prbCells
	cs.c[colRef] = p.refCell(r)
	cs.c[colNum] = p.numCell(r)
	cs.c[colTitle] = p.titleCell(r)
	cs.c[colAuthor] = p.loginCell(r.Author)
	cs.c[colAssignee] = p.assigneeCell(r.Assignees)
	cs.c[colUpdated] = p.ageCell(r.ActivityAt)
	cs.c[colRequested] = p.requestedCell(r)
	cs.c[colState] = p.stateWaitCell(r)
	switch {
	case fixingShown(r):
		cs.stateAlt = []cell{p.fixingNarrow(r.Fixing)}
	case flagShown(r):
		cs.stateAlt = []cell{p.flagNarrow(r.CodexFlag)}
	case roundProgress(r) != nil:
		cs.stateAlt = []cell{p.stateWaitDetail(r, stateTime), p.stateWaitDetail(r, stateBare)}
		// A column dragged narrower than the pill and the round's kind
		// keeps the pill whole.
		if pill := p.stateCell(rowState(r)); cs.stateAlt[1].width() > pill.width() {
			cs.stateAlt = append(cs.stateAlt, pill)
		}
	case r.WaitNarrow != "" && r.WaitNarrow != r.Wait: // a retry without its cause
		narrow := r
		narrow.Wait = r.WaitNarrow
		cs.stateAlt = []cell{p.stateWaitCell(narrow)}
	}
	cs.c[colLastReview] = p.lastReviewCell(r)
	if r.Replies > 0 {
		cs.lastAlt = p.lastReviewForms(r)[1:]
	}
	cs.c[colFindings] = p.findingsCell(r.Findings)
	cs.c[colCI] = p.ciCell(r.CI)
	cs.c[colStaging] = p.stagingCell(r.Stagings)
	cs.c[colSince] = p.sinceCell(r.SinceReview, since)
	cs.revs = p.reviewerChips(r.Reviewers)
	return cs
}

// stateFit is the state cell at width w: its widest form that fits (a
// running round's drops its stage, then its time), else its narrowest cut.
func (cs prbCells) stateFit(w int) cell {
	c := cs.c[colState]
	for _, alt := range cs.stateAlt {
		if c.width() <= w {
			break
		}
		c = alt
	}
	return c.fit(w)
}

// lastFit is the LAST REVIEW cell at width w: its widest form that fits,
// else its narrowest cut.
func (cs prbCells) lastFit(w int) cell {
	c := cs.c[colLastReview]
	for _, alt := range cs.lastAlt {
		if c.width() <= w {
			break
		}
		c = alt
	}
	return c.fit(w)
}

func (p *prbPainter) refCell(r PRBoardRow) cell {
	owner, repo, n := prRefParts(r)
	if repo == "" || n <= 0 {
		if ref := prRef(r); ref != "" {
			return cell{{ref, p.pal.num}}
		}
		return p.dash()
	}
	var c cell
	if p.owners && owner != "" {
		c = append(c, seg{owner + "/", p.st.Dim})
	}
	return append(c, seg{repo, p.st.Dim})
}

// numCell is the PR number, its own right-aligned column so a long
// repository name can never hide it.
func (p *prbPainter) numCell(r PRBoardRow) cell {
	_, repo, n := prRefParts(r)
	if repo == "" || n <= 0 {
		return p.dash()
	}
	return cell{{"#" + strconv.Itoa(n), p.pal.num}}
}

// titleCell is the title after the row's tags: ✪ starred, 📌 pinned, !
// failed or stalemated (a thread magnum stopped arguing in), the label
// badges, draft, muted, fix off (switched out of autofix), the backend its
// watch runs its review panes on off the daemon's binding (an open PR's
// alone). The title is the last run (the cursor row bolds it; titleFit
// cuts only it).
func (p *prbPainter) titleCell(r PRBoardRow) cell {
	var c cell
	if r.Starred {
		c = append(c, seg{p.g.star + " ", p.pal.yellow})
	}
	if r.Pinned {
		c = append(c, seg{p.g.pin + " ", p.pinStyle()})
	}
	if r.LastError != "" || len(r.Stalemate) > 0 { // a stalemate waits for you as an error does
		c = append(c, seg{p.g.errMark + " ", p.st.Err})
	}
	for _, b := range r.Badges {
		c = append(c, seg{b.Text, p.pal.named[b.Color]}, seg{" ", lipgloss.Style{}})
	}
	if r.Draft {
		c = append(c, seg{"draft", p.pal.tag}, seg{" ", lipgloss.Style{}})
	}
	if r.Muted && normState(r.State) != "ignored" { // the state column says ignored
		c = append(c, seg{"muted", p.pal.tag}, seg{" ", lipgloss.Style{}})
	}
	if r.FixOff {
		c = append(c, seg{"fix off", p.pal.tag}, seg{" ", lipgloss.Style{}})
	}
	if tag, st, ok := p.mergeTag(r); ok {
		c = append(c, seg{tag, st}, seg{" ", lipgloss.Style{}})
	}
	if r.Panes != "" && !mergedOnGitHub(r) && !closedUnmerged(r) {
		c = append(c, seg{panesTag(r.Panes), p.pal.tag}, seg{" ", lipgloss.Style{}})
	}
	title := oneLine(r.Title)
	if title == "" {
		return append(c, seg{"(no title)", p.st.Dim})
	}
	if normState(r.State) == "ignored" {
		return append(c, seg{title, lipgloss.NewStyle().Strikethrough(true)}) // greyed by the muted overlay
	}
	return append(c, seg{title, lipgloss.Style{}})
}

// panesTag is the board's short mark of the backend a PR's review panes
// run on (PRBoardRow.Panes): herdr-core's is "hc", its CLI's name, the
// others' their names (the S13 review's P3-4).
func panesTag(backend string) string {
	if backend == "herdr-core" {
		return "hc"
	}
	return oneLine(backend)
}

// mergeTag is the tag that marks your own PR with its merge line's word
// (PROpen.Short): "merge: yes", "merge: review", "merge: fixing 2/5",
// "merge: your call", "merge: cap 5/5", "merge: blocking", "merge: CI red",
// "merge: approval", "merge: 2 threads", "merge: looking" while magnum cannot
// tell. Every word fits the title column's floor beside "merge: " and the
// mark of a cut title (waits.MergeShortMax), so the tag is whole at every
// width. It is the short answer to
// "can I merge?": the card says the line in full, and the PR's status
// comment says it on GitHub. The tag is yellow on a row that waits on you
// by the needs line's rule (reviewWait: a fresh verdict that needs you, or
// a staging deploy before the merge that is yours, DeployNeedsYou), as the
// tag was before it said the merge word. None on another's PR, on a PR
// GitHub merged or closed, and where the row says the same already and
// does not wait on you: the fixer's cell (fixing) and the fix off tag.
func (p *prbPainter) mergeTag(r PRBoardRow) (string, lipgloss.Style, bool) {
	o := r.Open
	if o == nil || mergedOnGitHub(r) || closedUnmerged(r) {
		return "", lipgloss.Style{}, false
	}
	word := o.mergeWord()
	switch {
	case !o.Stale && o.Verdict == "needs_you", r.DeployNeedsYou():
		return "merge: " + word, p.pal.yellow, true
	case strings.HasPrefix(word, "fixing") && fixingShown(r), word == "off" && r.FixOff:
		return "", lipgloss.Style{}, false
	}
	return "merge: " + word, p.pal.tag, true
}

// pinStyle colors a pin that is a word or a monochrome icon; 📌 brings
// its own colors.
func (p *prbPainter) pinStyle() lipgloss.Style {
	if p.g.pinAccent {
		return p.st.Accent
	}
	return lipgloss.Style{}
}

func (p *prbPainter) loginStyle(login string, mine bool) lipgloss.Style {
	if p.isMine(login, mine) {
		return p.pal.mine
	}
	return lipgloss.Style{}
}

func (p *prbPainter) loginCell(login string) cell {
	if strings.TrimSpace(login) == "" {
		return p.dash()
	}
	return cell{{p.loginText(login), p.loginStyle(login, false)}}
}

// loginText is a login for the narrow columns: a bot's "[bot]" gives way to
// the bot mark before the name ("🤖zhuravel"), so an App stays apart from the
// user it is named after; without a mark (ASCII) the suffix stays.
func (p *prbPainter) loginText(login string) string {
	short := shortLogin(login)
	switch {
	case !strings.HasSuffix(strings.TrimSpace(login), "[bot]"):
		return short
	case p.g.bot == "":
		return short + "[bot]"
	}
	return p.g.bot + p.g.gap + short
}

func (p *prbPainter) assigneeCell(as []string) cell {
	if len(as) == 0 {
		return p.dash()
	}
	first := as[0]
	for _, a := range as { // me first
		if p.isMine(a, false) {
			first = a
			break
		}
	}
	c := cell{{p.loginText(first), p.loginStyle(first, false)}}
	if len(as) > 1 {
		c = append(c, seg{fmt.Sprintf(" +%d", len(as)-1), p.st.Dim})
	}
	return c
}

func (p *prbPainter) ageCell(t time.Time) cell {
	if t.IsZero() {
		return p.dash()
	}
	d := max(p.now.Sub(t), 0)
	st := lipgloss.Style{}
	if d >= 24*time.Hour {
		st = p.st.Dim
	}
	return cell{{shortAge(d), st}}
}

// requestedCell is when a review was last requested: the star and the age of
// the latest request to me ("★ 2h"), else the age of the latest request to
// anyone, dimmed (and indented past the star when some other row has one, so
// the ages line up); a dash when the PR shows none.
func (p *prbPainter) requestedCell(r PRBoardRow) cell {
	q, ok := shownRequest(r)
	if !ok {
		return p.dash()
	}
	age := shortAge(max(p.now.Sub(q.At), 0))
	if r.RequestedToMe != nil && !r.RequestedToMe.At.IsZero() {
		return cell{{p.g.mine + " ", p.pal.mine}, {age, lipgloss.Style{}}}
	}
	c := cell{{age, p.st.Dim}}
	if p.anyAsk {
		c = append(cell{{spaces(ansi.StringWidth(p.g.mine) + 1), lipgloss.Style{}}}, c...)
	}
	return c
}

// stateDetail is how much of a running round's progress the state cell
// shows: its stage and time, the time alone, or neither.
type stateDetail int

const (
	stateBare stateDetail = iota
	stateTime
	stateFull
)

// stateWaitCell is the state pill followed, for a PR waiting for a round,
// by what holds it and until when, dimmed ("quiet → 14:09"), for a round in
// flight by its kind's mark and its stage and time ("∆ judge · 4m",
// kindMark, progressText; d says how much of them: "∆ 4m", "∆ "), and for a
// skipped PR by why in a word ("· bot"), as for a PR that needs attention
// (its cause: "· failed", attentionCause) and a reviewed one with a thread
// magnum stopped arguing in ("· argued", arguedShown). A merged PR in a
// post-merge round says so, before the mark when the round runs:
// "post-merge · next tick", "post-merge ∆ judge · 4m"; so does a delta
// check that waits: "delta check · quiet → 14:09". A PR an open holds, or a
// snoozed one, with nothing else there says until when: "held → 03:21"
// (openHeldShown, before a snooze), "snoozed → 18:00".
func (p *prbPainter) stateWaitCell(r PRBoardRow) cell { return p.stateWaitDetail(r, stateFull) }

// stateWaitDetail is stateWaitCell with d of a running round's progress.
// A PR whose fixer works (fixingCell), Codex flagged (flagCell), magnum
// approved as the operator (autoCell) or that needs them (needsMeCell) says
// so instead.
func (p *prbPainter) stateWaitDetail(r PRBoardRow, d stateDetail) cell {
	if fixingShown(r) {
		return p.fixingCell(r.Fixing)
	}
	if flagShown(r) {
		return p.flagCell(r.CodexFlag)
	}
	if autoShown(r) {
		return p.autoCell()
	}
	if needsMeShown(r) {
		return p.needsMeCell(r.NeedsMe)
	}
	c := p.stateCell(rowState(r))
	_, rest, held := strings.Cut(r.Wait, " · ")
	if g := roundProgress(r); g != nil && d > stateBare {
		rest, held = progressText(*g, p.now, d == stateFull), true
	}
	if (!held || rest == "") && openHeldShown(r, p.now) {
		rest, held = "held → "+untilClock(r.HeldUntil, p.now), true
	}
	if (!held || rest == "") && snoozeShown(r, p.now) {
		rest, held = "snoozed → "+untilClock(r.SnoozedUntil, p.now), true
	}
	cause := attentionCause(r)
	switch mark := p.kindMark(r); {
	case mark != "": // a plain space after the mark, whatever follows it
		if postMergeRound(r) {
			c = append(c, seg{" post-merge", p.st.Dim})
		}
		c = append(c, seg{" " + mark, p.pal.dots["reviewing"]})
		tail := " "
		if held && rest != "" {
			tail += rest
		}
		c = append(c, seg{tail, p.st.Dim})
	case postMergeRound(r):
		c = append(c, seg{" post-merge", p.st.Dim})
		if held && rest != "" {
			c = append(c, seg{" · " + rest, p.st.Dim})
		}
	case deltaCheckRound(r): // one that waits: a running one has its mark
		c = append(c, seg{" delta check", p.st.Dim})
		if held && rest != "" {
			c = append(c, seg{" · " + rest, p.st.Dim})
		}
	case cause != "": // over a snooze: the parked PR waits for the operator, whose card says both
		c = append(c, seg{"· " + cause, p.st.Dim})
	case held && rest != "":
		c = append(c, seg{" " + rest, p.st.Dim})
	case arguedShown(r): // a wait, a round or a snooze keeps the cell
		c = append(c, seg{"· argued", p.st.Dim})
	}
	if why := skipWord(r); why != "" {
		c = append(c, seg{"· " + why, p.st.Dim})
	}
	return c
}

// fixingShown reports whether r's state cell says that its fixer works
// (PRBoardRow.Fixing): on a PR GitHub has not merged or closed.
func fixingShown(r PRBoardRow) bool {
	return r.Fixing != "" && !mergedOnGitHub(r) && !closedUnmerged(r)
}

// fixingCell is the state cell of a PR whose fixer works, its loop in the
// pill of a round at work: "fixing 1/3 · claude-fix".
func (p *prbPainter) fixingCell(text string) cell {
	return cell{{" " + text + " ", p.pal.pills["reviewing"]}}
}

// fixingNarrow is fixingCell for a narrow state cell: "fixing 1/3".
func (p *prbPainter) fixingNarrow(text string) cell {
	short, _, _ := strings.Cut(text, " · ")
	return p.fixingCell(short)
}

// flagShown reports whether r's state cell says that Codex flagged it
// (PRBoardRow.CodexFlag): an open PR with no round running (one set by
// hand while a round ran shows that round until it ends).
func flagShown(r PRBoardRow) bool {
	return r.CodexFlag != "" && !workingState(rowState(r)) && !mergedOnGitHub(r) && !closedUnmerged(r)
}

// flagCell is the state cell of a PR Codex flagged, its one line in a red
// pill: "Codex flagged · never reviewed again".
func (p *prbPainter) flagCell(text string) cell {
	return cell{{" " + text + " ", p.pal.pills["needs_attention"]}}
}

// flagNarrow is flagCell for a narrow state cell: "Codex flagged".
func (p *prbPainter) flagNarrow(text string) cell {
	short, _, _ := strings.Cut(text, " · ")
	return p.flagCell(short)
}

// snoozeShown reports whether r's snooze holds at now and its state cell may
// say so: no round runs (its stage takes the cell).
func snoozeShown(r PRBoardRow, now time.Time) bool {
	return r.SnoozedUntil.After(now) && !workingState(rowState(r))
}

// openHeldShown reports whether an open's hold keeps r at now and its state
// cell may say so (PRBoardRow.HeldUntil): no round runs.
func openHeldShown(r PRBoardRow, now time.Time) bool {
	return r.Pinned && r.HeldUntil.After(now) && !workingState(rowState(r))
}

// roundProgress is the round r runs, as its state cell shows it; nil when
// its pill does not spin or its progress is unknown.
func roundProgress(r PRBoardRow) *RoundProgress {
	if r.Progress == nil || r.Progress.StartedAt.IsZero() || !workingState(rowState(r)) {
		return nil
	}
	return r.Progress
}

// kindMark is the kind of the round r runs as its state cell marks it
// after the pill (roundKindOf): the mode's mark (glyphs.roundMark), or the
// word of a continue, a nudge or a reply round, or "local check" for a local
// check (never the re-review's mark its kind would give it); "" when no
// round runs, its kind is not known yet (runningRoundWhy) or is one magnum
// does not know.
func (p *prbPainter) kindMark(r PRBoardRow) string {
	w := runningRoundWhy(r)
	if w == nil {
		return ""
	}
	switch k := roundKindOf(*w); k {
	case roundContinue, roundNudge, roundReplies:
		return string(k)
	case roundLocalCheck: // its words, as a continue's: never the re-review's mark
		return "local check"
	default:
		return p.g.roundMark[k]
	}
}

// deltaCheckRound reports whether r waits for a delta check or runs one
// (runningRoundWhy: never while the running round's kind is not known yet).
func deltaCheckRound(r PRBoardRow) bool {
	switch normState(r.State) {
	case "queued", "rereview_pending":
		return r.DeltaCheck
	case "reviewing", "verifying":
		w := runningRoundWhy(r)
		return w != nil && w.DeltaCheck
	}
	return false
}

// skipped reports whether the configuration skips r (state ineligible).
func skipped(r PRBoardRow) bool { return normState(r.State) == "ineligible" }

// skipWord is why the configuration skips r in a word or two, from its
// SkipReason: manual, bot, author, label, draft, fork or left org; "" when
// the reason says none of them.
func skipWord(r PRBoardRow) string {
	if !skipped(r) {
		return ""
	}
	why := strings.ToLower(r.SkipReason)
	for _, w := range []struct{ word, short string }{
		// The setting names come first: an author "dependabot" in
		// skip_authors is skipped as an author, a label "draft" as a label.
		{"manual_repos", "manual"}, {"departed", "left org"}, {" left ", "left org"}, {"skip_authors", "author"}, {"skip_labels", "label"},
		{"bot", "bot"}, {"draft", "draft"}, {"fork", "fork"}, {"label", "label"}, {"author", "author"},
	} {
		if strings.Contains(why, w.word) {
			return w.short
		}
	}
	return ""
}

// attentionCauses are the words the attention pill names a reason kind by
// (PRBoardRow.AttentionKind, attention.Kind*): each asks something else of
// the operator (r retries a failure, a fix reads the fixer's report, blocked
// frees the judge's pane). fix covers a fix call and a capped fix loop alike,
// which share the kind.
var attentionCauses = map[string]string{
	"failed": "failed", "overloaded": "overload", "blocked": "blocked", "needs_attention": "no review",
	"identity_error": "identity", "identity_leak": "identity", "fix": "fix", "shell_hold": "shell", "review_held": "held",
	"agent_busy": "busy",
}

// attentionCause is the word after the attention pill of r ("failed"): its
// reason kind's, while it needs attention, and "merge ready" for a merge
// of the parent magnum holds for your y (mergeReadyShown); "" for any
// other state, or a kind the board does not know (the pill alone).
func attentionCause(r PRBoardRow) string {
	switch {
	case normState(rowState(r)) != "needs_attention":
		return ""
	case mergeReadyShown(r): // held_merge.go: a fixer's merge magnum holds for your y
		return mergeReadyCause
	}
	return attentionCauses[r.AttentionKind]
}

// arguedShown reports whether r's state cell says "reviewed · argued": a
// reviewed PR with threads where magnum stopped arguing (PRBoardRow.Stalemate),
// which wait for the operator's decision; the title's "!" marks it too.
func arguedShown(r PRBoardRow) bool {
	return len(r.Stalemate) > 0 && normState(rowState(r)) == "reviewed"
}

// needsMeShown reports whether r's state cell says it needs the operator
// (PRBoardRow.NeedsMe): a round in flight, due, paused or needing attention
// shows its own pill instead (the operator's approval waits on it), and an
// approval magnum posted as them says "✓ auto".
func needsMeShown(r PRBoardRow) bool {
	return r.NeedsMe != "" && !workingState(rowState(r)) && !ownPillState(rowState(r)) && !autoShown(r)
}

// ownPillState reports whether a PR in state s keeps its state's pill over
// the needs-you one: a round waits for it (queued, rereview_pending), it is
// paused, or it needs attention.
func ownPillState(s string) bool {
	switch normState(s) {
	case "queued", "rereview_pending", "paused", "needs_attention":
		return true
	}
	return false
}

// autoShown reports whether r's state cell says magnum approved it as the
// operator (PRBoardRow.AutoApproved): while it is reviewed; a round due or
// in flight shows its own pill.
func autoShown(r PRBoardRow) bool {
	return r.AutoApproved != nil && normState(rowState(r)) == "reviewed"
}

// autoCell is the state cell of a PR magnum approved as the operator,
// "✔ auto" (the approved icon), in a pill of its own color (it does not shimmer: nothing waits
// for the operator).
func (p *prbPainter) autoCell() cell { return cell{{" " + p.g.approved + " auto ", p.pal.auto}} }

// shimmerSpan is how many cells each color of the shimmer covers;
// shimmerCycle (the number of colors times shimmerSpan) is how many frames
// the gradient takes to slide by its whole length, one cell a frame.
const shimmerSpan = 2

func (pal prbPalette) shimmerCycle() int { return max(len(pal.rainbow)*shimmerSpan, 1) }

// needsMeCell is the state cell of a PR magnum approved that waits for the
// operator: "✔ needs you", or "✔ lift your ✗" (the approved and the
// changes-requested icons of the glyph set) when their own changes
// request is the only one blocking it, in bold with a rainbow that slides
// one cell to the right every frame (p.shimmer), and in bold reverse video
// on a terminal without colors.
func (p *prbPainter) needsMeCell(kind string) cell {
	text := " " + p.g.approved + " needs you "
	if kind == NeedsMeLift {
		text = " " + p.g.approved + " lift your " + p.g.changes + " "
	}
	if p.colorless || len(p.pal.rainbow) == 0 {
		return cell{{text, lipgloss.NewStyle().Bold(true).Reverse(true)}}
	}
	cycle := p.pal.shimmerCycle()
	var c cell
	last := -1
	for i, r := range []rune(text) {
		k := ((i-p.shimmer)%cycle + cycle) % cycle / shimmerSpan
		if k == last {
			c[len(c)-1].text += string(r)
			continue
		}
		c, last = append(c, seg{string(r), p.pal.rainbow[k]}), k
	}
	return c
}

func (p *prbPainter) stateCell(state string) cell {
	s := normState(state)
	if s == "" {
		return p.dash()
	}
	label := stateLabel(s)
	if s == "merged_unreviewed" {
		label = "merged" + p.g.sep + "unreviewed"
	}
	return cell{{" " + marked(p.stateIcon(s), label) + " ", p.pal.pills[s]}}
}

// rowState is the state r's pill shows: what GitHub did to a PR it merged
// or closed (merged, closed, or merged_unreviewed when it merged before
// magnum reviewed its last push), else magnum's state. A merged PR whose
// post-merge review waits or runs (postMergeRound) shows that round's state.
func rowState(r PRBoardRow) string {
	switch {
	case postMergeRound(r):
		return r.State
	case mergedOnGitHub(r):
		if r.MergedUnreviewed {
			return "merged_unreviewed"
		}
		return "merged"
	case closedUnmerged(r):
		return "closed"
	}
	return r.State
}

// recentHeading is the line before the recently closed rows: "merged or
// closed in the last 24h (3)" on a rule. window is [board] recent_closed.
func (p *prbPainter) recentHeading(width int, window time.Duration, n int) string {
	text := "merged or closed recently"
	if window > 0 {
		text = "merged or closed in the last " + recentWindow(window)
	}
	label := " " + p.st.Dim.Render(text) + " " + p.pal.bold.Render(fmt.Sprintf("(%d)", n)) + " "
	lead := p.pal.rule.Render(strings.Repeat(p.g.rule, prbMarkW))
	if width <= 0 {
		return lead + label
	}
	fill := max(width-ansi.StringWidth(lead)-ansi.StringWidth(label), 0)
	return truncate(lead+label+p.pal.rule.Render(strings.Repeat(p.g.rule, fill)), width)
}

// recentWindow is a window as [board] recent_closed would write it: "24h",
// "3d", "90m".
func recentWindow(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d > day && d%day == 0:
		return fmt.Sprintf("%dd", d/day)
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return d.String()
}

// stateIcon is a PR state's icon: the spinner's frame while a round runs
// (glyphs.working), else the pill's icon ("" in modes without one).
func (p *prbPainter) stateIcon(s string) string {
	if workingState(s) && len(p.g.working) > 0 {
		return p.g.working[p.frame%len(p.g.working)]
	}
	return p.g.stateIcon[normState(s)]
}

// stateMark is a PR state's mark outside its pill (the dashboard, the
// legends): the pill's icon in the state's color, in the modes with pill
// icons; "" in the others.
func stateMark(g glyphs, pal prbPalette, state string) string {
	s := normState(state)
	if icon := g.stateIcon[s]; icon != "" {
		return pal.dots[s].Render(icon)
	}
	return ""
}

// slotMark is a slot state's mark: the mark dot in the state's color, in
// the modes with one; "" for a state without a color.
func slotMark(g glyphs, pal prbPalette, state string) string {
	st, ok := pal.slotDots[state]
	if g.markDot == "" || !ok {
		return ""
	}
	return st.Render(g.markDot)
}

// workingState reports whether a PR in state s has a review round running:
// its pill spins.
func workingState(s string) bool {
	switch normState(s) {
	case "claiming", "reviewing", "verifying":
		return true
	}
	return false
}

// findingsCell is the latest review's verdict glyph, its findings by
// priority ("P1 P2×3", each behind its mark in the nerd mode: "🔴P1"), the
// earlier ones it keeps open after them ("P3×3 +P2"), or "3 open" when it
// posted none new but earlier ones stay open, and its simplifications
// ("✂4"): what the review concluded, also where it could only comment. A review that held its approval (FindingsInfo.Held) says
// "held" in place of "clean", in the yellow of a wait, before whatever else
// it left ("✔ held ✂2").
func (p *prbPainter) findingsCell(f *FindingsInfo) cell {
	if f == nil {
		return p.dash()
	}
	glyph, vst := p.findingsVerdict(f.Verdict)
	c := cell{{glyph + " ", vst}}
	if f.Held {
		c = append(c, seg{"held", p.pal.yellow})
	}
	listed := false
	for i, n := range f.Counts {
		if n <= 0 {
			continue
		}
		if listed || f.Held {
			c = append(c, seg{" ", lipgloss.Style{}})
		}
		listed = true
		c = append(c, seg{p.priorityMark(i) + p.priorityCount(i, n), p.priorityStyle(i)})
	}
	switch {
	case listed && f.Open > 0:
		// Earlier findings stay open beside the new ones: the verdict
		// counts them too, so each priority follows behind a plus, in its
		// color without its mark (the plus sets it apart, and the busiest
		// cell keeps within the column's cap), or their number when the
		// result gives no priorities.
		open := cell{}
		if f.OpenCounts != nil {
			for i, n := range f.OpenCounts {
				if n > 0 {
					open = append(open, seg{" +" + p.priorityCount(i, n), p.priorityStyle(i)})
				}
			}
		}
		if len(open) == 0 {
			open = cell{{" +" + strconv.Itoa(f.Open) + " open", vst}}
		}
		c = append(c, open...)
	case !listed && f.Open > 0:
		// Nothing new, but earlier findings stay open: they decide the
		// verdict, so say so rather than "clean" beside its glyph.
		open := strconv.Itoa(f.Open) + " open"
		if f.Held {
			open = " " + open
		}
		c = append(c, seg{open, vst})
	case !listed && !f.Held:
		c = append(c, seg{"clean", p.pal.green})
	}
	if f.Simplifications > 0 {
		c = append(c, seg{" " + p.g.simplify + p.g.gap + strconv.Itoa(f.Simplifications), p.st.Dim})
	}
	return c
}

// findingsVerdict is the glyph and the color of what a review concluded:
// blocking, non-blocking or clean.
func (p *prbPainter) findingsVerdict(v string) (string, lipgloss.Style) {
	switch findingsVerdictWord(v) {
	case "blocking":
		return p.g.changes, p.pal.red
	case "non_blocking":
		return p.g.nonBlocking, p.pal.yellow
	}
	return p.g.ok, p.pal.green
}

// priorityStyle is the color of findings of priority P<i>.
// priorityMark is the mark before "P<i>" and the gap after it; "" in the
// modes without one.
func (p *prbPainter) priorityMark(i int) string {
	if m := p.g.priority[min(max(i, 0), 3)]; m != "" {
		return m + p.g.gap
	}
	return ""
}

// priorityCount is "P<i>", with "×n" when there are more than one.
func (p *prbPainter) priorityCount(i, n int) string {
	t := fmt.Sprintf("P%d", i)
	if n > 1 {
		t += p.g.times + strconv.Itoa(n)
	}
	return t
}

func (p *prbPainter) priorityStyle(i int) lipgloss.Style {
	return [4]lipgloss.Style{p.pal.red, p.pal.red, p.pal.yellow, p.st.Dim}[min(max(i, 0), 3)]
}

// ciCell is the head's CI: with required checks, the worst one's state
// and name ("✗ Completion +1": one more required check; one that did not
// run or was skipped says so: "– Completion not run", "⊘ Completion
// skipped"); otherwise the counts ("✓ 65/65", "✗ 2 failed", "◌ 40/65"
// done while pending, "– not run" when every check skipped). ⟳ marks a CI
// of an older commit than the head.
func (p *prbPainter) ciCell(ci *CIInfo) cell {
	if ci == nil {
		return p.dash()
	}
	var c cell
	if worst, ok := ci.worstRequired(); ok {
		l := p.ciLook(worst.State)
		c = cell{{marked(l.glyph, ""), l.glyphSt}, {orDash(cmp.Or(worst.Label, worst.Name)), l.textSt}}
		if s := normCI(worst.State); s == "missing" || s == "skipped" {
			c = append(c, seg{" " + l.word, l.textSt})
		} else if n := worst.Count(); n != "" {
			c = append(c, seg{" " + n, l.textSt})
		}
		if n := len(ci.Required) - 1; n > 0 {
			c = append(c, seg{" +" + strconv.Itoa(n), p.st.Dim})
		}
	} else {
		l := p.ciLook(ci.State)
		switch normCI(ci.State) {
		case "passed", "pending":
			done := l.word
			if ci.Total > 0 {
				done = fmt.Sprintf("%d/%d", ci.Total-ci.Pending, ci.Total)
			}
			c = cell{{marked(l.glyph, done), l.textSt}}
		case "failed":
			n := l.word
			if ci.Failed > 0 {
				n = strconv.Itoa(ci.Failed) + " failed"
			}
			c = cell{{marked(l.glyph, n), l.textSt}}
		case "skipped":
			c = cell{{marked(p.g.ciMissing, "not run"), p.st.Dim}}
		default:
			c = p.dash()
		}
	}
	if ci.Stale {
		c = append(c, seg{" " + p.g.stale, p.pal.yellow})
	}
	return c
}

// stagingLook is how a staging env's state draws: its glyph's word
// (glyphs.stage), its style, and its words on the card. A pushed env whose
// CI failed on the PR's changes is failed; one whose CI failed on what the
// PR does not change, or cannot be told, stays pushed.
func (p *prbPainter) stagingLook(s StagingInfo) (word string, st lipgloss.Style, words string) {
	words = stagingStateWords(s)
	switch normCI(s.State) {
	case "latest":
		return "live", p.pal.green, words
	case "pushed":
		if normCI(s.Detail) == "ci_failed_ours" {
			return "failed", p.pal.red, words
		}
		return "pushed", p.pal.yellow, words
	case "outdated":
		return "outdated", p.pal.named["magenta"], words
	case "none":
		return "none", p.st.Dim, words
	}
	return "unknown", p.st.Dim, words
}

// stagingCell is the STAGE column's cell: one glyph per env, in the
// config's order; a dash for a PR without staging envs.
func (p *prbPainter) stagingCell(ss []StagingInfo) cell {
	if len(ss) == 0 {
		return p.dash()
	}
	c := make(cell, 0, len(ss))
	for _, s := range ss {
		word, st, _ := p.stagingLook(s)
		c = append(c, seg{p.g.stage[word], st})
	}
	return c
}

// normCI folds a check state's case and spaces.
func normCI(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// ciRank orders check states worst first: failed, not run, skipped,
// pending, passed.
func ciRank(state string) int {
	if i := slices.Index([]string{"failed", "missing", "skipped", "pending", "passed"}, normCI(state)); i >= 0 {
		return i
	}
	return 5
}

// Count is "done/total" for a passed or pending required check that matched
// several checks ("3/3", "1/3"); "" otherwise (one check, none, or a failure
// the card names).
func (c CheckState) Count() string {
	if s := normCI(c.State); c.Total < 2 || (s != "passed" && s != "pending") {
		return ""
	}
	return strconv.Itoa(c.Done) + "/" + strconv.Itoa(c.Total)
}

// ciStyle is how a check state draws: its glyph, the glyph's and the
// text's colors and the word for it.
type ciStyle struct {
	glyph           string
	glyphSt, textSt lipgloss.Style
	word            string
}

// ciLook is a check state's looks: failed red, pending and skipped
// yellow, not run (missing: it never ran on the head) a yellow mark on
// dim text, passed green; no glyph for anything else.
func (p *prbPainter) ciLook(state string) ciStyle {
	switch s := normCI(state); s {
	case "failed":
		return ciStyle{p.g.ciFail, p.pal.red, p.pal.red, s}
	case "pending":
		return ciStyle{p.g.ciPending, p.pal.yellow, p.pal.yellow, s}
	case "skipped":
		return ciStyle{p.g.ciSkip, p.pal.yellow, p.pal.yellow, s}
	case "missing":
		return ciStyle{p.g.ciMissing, p.pal.yellow, p.st.Dim, "not run"}
	case "passed":
		return ciStyle{p.g.ciPass, p.pal.green, p.pal.green, s}
	default:
		return ciStyle{"", p.st.Dim, p.st.Dim, s}
	}
}

// verdict is a verdict's glyph, its short and long names and its color.
func (p *prbPainter) verdict(v string) (glyph, short, long string, st lipgloss.Style) {
	switch v {
	case "approved":
		return p.g.approved, "approved", "approved", p.pal.green
	case "changes_requested":
		return p.g.changes, "changes", "changes requested", p.pal.red
	case "commented":
		return p.g.commented, "commented", "commented", p.pal.yellow
	case "dismissed":
		return p.g.dismissed, "dismissed", "dismissed", p.st.Dim
	case "pending":
		return p.g.pending, "pending", "pending", p.st.Dim
	}
	return p.g.other, v, v, lipgloss.Style{}
}

// lastReviewCell is "★ ✔ approved 2h": whose (★ mine), the verdict and its
// age; a stale review (the head moved since) is dimmed and marked ⟳; replies
// magnum's judge has not re-decided follow as "↩2" (see lastReviewForms).
func (p *prbPainter) lastReviewCell(r PRBoardRow) cell { return p.lastReviewForms(r)[0] }

// lastReviewForms are the LAST REVIEW cell's forms, widest first. A row with
// replies waiting has the marker after everything else and gives up the age,
// then the stale mark, before the marker when the column is too narrow; any
// other row has one form, which the column cuts.
func (p *prbPainter) lastReviewForms(r PRBoardRow) []cell {
	li := r.LastReview
	mark := p.repliesMark(r.Replies)
	if li == nil {
		if mark == "" {
			return []cell{p.dash()}
		}
		return []cell{{{mark, p.pal.yellow}}}
	}
	glyph, short, _, vst := p.verdict(normVerdict(li.Event))
	if li.Stale {
		vst = p.st.Dim
	}
	var lead cell
	switch {
	case p.isMine(li.Login, li.Mine):
		mst := p.pal.mine
		if li.Stale {
			mst = p.st.Dim
		}
		lead = cell{{p.g.mine + " ", mst}}
	case p.anyMine:
		lead = cell{{spaces(ansi.StringWidth(p.g.mine) + 1), lipgloss.Style{}}}
	}
	// Glyphs differ in width (💬 takes two cells): pad so the names align.
	verdict := cell{{glyph + spaces(p.glyphW()-ansi.StringWidth(glyph)), vst}, {" " + short, vst}}
	var age, stale, replies cell
	if !li.SubmittedAt.IsZero() {
		age = cell{{" " + shortAge(max(p.now.Sub(li.SubmittedAt), 0)), p.st.Dim}}
	}
	if li.Stale {
		stale = cell{{" " + p.g.stale, p.pal.yellow}}
	}
	if mark != "" {
		replies = cell{{" " + mark, p.pal.yellow}}
	}
	join := func(parts ...cell) cell {
		var c cell
		for _, part := range parts {
			c = append(c, part...)
		}
		return c
	}
	if mark == "" {
		return []cell{join(lead, verdict, age, stale)}
	}
	forms := []cell{join(lead, verdict, age, stale, replies)}
	if age != nil {
		forms = append(forms, join(lead, verdict, stale, replies))
	}
	if stale != nil {
		forms = append(forms, join(lead, verdict, replies))
	}
	return forms
}

// repliesMark is "↩2": n replies on magnum's review wait for its judge; ""
// for none.
func (p *prbPainter) repliesMark(n int) string {
	if n <= 0 {
		return ""
	}
	return p.g.reply + strconv.Itoa(n)
}

// sinceParts are the commits, additions and deletions of a delta.
func (p *prbPainter) sinceParts(d *ReviewDelta) (commits, adds, dels string) {
	commits = compactNum(d.Commits) + "c"
	if d.Truncated {
		commits = p.g.atLeast + commits
	}
	return commits, "+" + compactNum(d.Additions), p.g.minus + compactNum(d.Deletions)
}

// sinceWidths are the widest commits, additions and deletions parts, so
// the numbers line up across rows.
func (p *prbPainter) sinceWidths(rows []PRBoardRow) [3]int {
	var w [3]int
	for _, r := range rows {
		if r.SinceReview == nil {
			continue
		}
		c, a, d := p.sinceParts(r.SinceReview)
		w[0], w[1], w[2] = max(w[0], ansi.StringWidth(c)), max(w[1], ansi.StringWidth(a)), max(w[2], ansi.StringWidth(d))
	}
	return w
}

// sinceCell is "3c +41 −7" since the last review, right-aligned part by
// part; against the base branch (no review yet) it is dimmed.
func (p *prbPainter) sinceCell(d *ReviewDelta, w [3]int) cell {
	if d == nil {
		return p.dash()
	}
	c, a, del := p.sinceParts(d)
	cst, ast, dst := lipgloss.Style{}, p.pal.add, p.pal.del
	if d.Commits == 0 {
		cst = p.st.Dim
	}
	if d.Additions == 0 {
		ast = p.st.Dim
	}
	if d.Deletions == 0 {
		dst = p.st.Dim
	}
	if isBaseDelta(d) {
		cst, ast, dst = p.st.Dim, p.st.Dim, p.st.Dim
	}
	padL := func(s string, n int) string { return spaces(n-ansi.StringWidth(s)) + s }
	out := cell{{padL(c, w[0]), cst}, {" " + padL(a, w[1]), ast}, {" " + padL(del, w[2]), dst}}
	if d.MergedBase != "" {
		out = append(out, seg{" " + p.g.merge, p.st.Dim}) // the base branch's merge is left out
	}
	return out
}

func isBaseDelta(d *ReviewDelta) bool {
	return strings.Contains(strings.ToLower(d.Base), "base")
}

// reviewerChips are "login✔" chips: mine first (★), then blockers,
// approvals, comments, dismissals and requested reviews (◌).
func (p *prbPainter) reviewerChips(list []ReviewerInfo) []cell {
	revs := slices.Clone(list)
	slices.SortStableFunc(revs, func(a, b ReviewerInfo) int {
		ma, mb := p.isMine(a.Login, a.Mine), p.isMine(b.Login, b.Mine)
		if ma != mb {
			if ma {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(verdictRank(normVerdict(a.Verdict)), verdictRank(normVerdict(b.Verdict))); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login))
	})
	chips := make([]cell, 0, len(revs))
	for _, v := range revs {
		verdict := normVerdict(v.Verdict)
		glyph, _, _, vst := p.verdict(verdict)
		mine := p.isMine(v.Login, v.Mine)
		lst := p.loginStyle(v.Login, v.Mine)
		if verdict == "pending" || v.Stale {
			lst, vst = p.st.Dim, p.st.Dim
		}
		var c cell
		if mine {
			c = append(c, seg{p.g.mine + p.g.gap, lst})
		}
		c = append(c, seg{p.loginText(v.Login), lst}, seg{p.g.chipSep + glyph, vst})
		if v.Stale {
			c = append(c, seg{p.g.gap + p.g.stale, p.pal.yellow})
		}
		chips = append(chips, c)
	}
	return chips
}

func chipsWidth(chips []cell) int {
	w := max(len(chips)-1, 0)
	for _, c := range chips {
		w += c.width()
	}
	return w
}

// fitChips joins as many chips as fit in w cells and counts the rest as
// "+N".
func (p *prbPainter) fitChips(chips []cell, w int) cell {
	if len(chips) == 0 {
		return p.dash()
	}
	var out cell
	used := 0
	for i, ch := range chips {
		sep := min(i, 1)
		more := 0
		if rest := len(chips) - i - 1; rest > 0 {
			more = 1 + len("+"+strconv.Itoa(rest))
		}
		if used+sep+ch.width()+more <= w {
			if sep > 0 {
				out = append(out, seg{" ", lipgloss.Style{}})
			}
			out = append(out, ch...)
			used += sep + ch.width()
			continue
		}
		left := len(chips) - i
		if i == 0 { // not even one chip fits: cut it
			if left == 1 {
				return ch.fit(w)
			}
			tag := " +" + strconv.Itoa(left-1)
			return append(ch.fit(max(w-len(tag), 1)), seg{tag, p.st.Dim})
		}
		return append(out, seg{" +" + strconv.Itoa(left), p.st.Dim})
	}
	return out
}

// prbLayout is which columns show and how wide they are, and how wide a
// drag may make each (the most it can take before a column would give way).
type prbLayout struct {
	cols   []prbCol
	widths []int
	maxW   []int
	since  [3]int
}

func (l prbLayout) total() int {
	t := prbMarkW + len(colGap)*max(len(l.cols)-1, 0)
	for _, w := range l.widths {
		t += w
	}
	return t
}

// prbWidths are the column widths the user dragged; 0 is automatic.
type prbWidths [prbNumCols]int

// prbColNames name the columns for ColumnWidths.
var prbColNames = [prbNumCols]string{"repo", "num", "title", "author", "assignee", "updated", "requested", "state", "last_review", "findings", "ci", "staging", "since_review", "reviewers"}

// prbWidthsFrom reads kept widths by column name.
func prbWidthsFrom(m map[string]int) prbWidths {
	var w prbWidths
	for c, name := range prbColNames {
		if v := m[name]; v > 0 {
			w[c] = max(v, minColWidth)
		}
	}
	return w
}

// named is w by column name, for ColumnWidths.
func (w prbWidths) named() map[string]int {
	out := map[string]int{}
	for c, v := range w {
		if v > 0 {
			out[prbColNames[c]] = v
		}
	}
	return out
}

// prbNatural is what the layout needs from the rows: each column's
// content width (capped), the state column's width once running rounds
// drop their stage (stateless) and the since-review parts' widths.
type prbNatural struct {
	nat       [prbNumCols]int
	stateless int
	since     [3]int
}

// natural measures rows; it is the costly part of a layout.
func (p *prbPainter) natural(rows []PRBoardRow) prbNatural {
	n := prbNatural{since: p.sinceWidths(rows)}
	for c := range prbNumCols {
		n.nat[c] = ansi.StringWidth(p.colTitle(c))
	}
	n.stateless = n.nat[colState]
	for _, r := range rows {
		cs := p.cells(r, n.since)
		for c := range prbNumCols {
			w := cs.c[c].width()
			switch c {
			case colReviewers:
				w = chipsWidth(cs.revs)
			case colLastReview: // a row with replies waiting shows its narrower form within the cap
				w = cs.lastFit(prbCap[colLastReview]).width()
			}
			n.nat[c] = max(n.nat[c], w)
		}
		w := cs.c[colState].width()
		if len(cs.stateAlt) > 0 {
			w = cs.stateAlt[0].width()
		}
		n.stateless = max(n.stateless, w)
	}
	for c, limit := range prbCap {
		if c == colFindings && p.g.rich {
			limit = prbRichFindingsCap
		}
		n.nat[c] = min(n.nat[c], max(limit, ansi.StringWidth(p.colTitle(c))))
	}
	return n
}

// layout sizes the columns to rows' content (see fit).
func (p *prbPainter) layout(rows []PRBoardRow, width int) prbLayout {
	return p.fit(p.natural(rows), width, prbWidths{})
}

// fit sizes the columns to their content and hides the least important
// ones (assignee, since review, author, ...) until the table fits width
// (0 = no limit); in their turn (dropStage) running rounds' state cells
// give up their stage. Extra room goes to the stage first, then the title
// and the reviewers. A dragged width (over) replaces a column's content
// width; the title, the reviewers and the stage still give way down to
// their minimum on a narrow screen.
func (p *prbPainter) fit(n prbNatural, width int, over prbWidths) prbLayout {
	lay := prbLayout{since: n.since}
	nat := n.nat
	for c, v := range over {
		if v > 0 {
			nat[c] = max(v, minColWidth)
			if width > 0 {
				nat[c] = min(nat[c], max(width-prbMarkW, minColWidth))
			}
		}
	}
	stageless := false
	minW := func(c prbCol) int {
		if f, ok := prbFlexMin[c]; ok {
			return min(nat[c], f)
		}
		if c == colState && stageless {
			return min(nat[c], n.stateless)
		}
		return nat[c]
	}
	need := func(cols []prbCol) int {
		t := prbMarkW + len(colGap)*(len(cols)-1)
		for _, c := range cols {
			t += minW(c)
		}
		return t
	}
	cols := []prbCol{colRef, colNum, colTitle, colAuthor, colAssignee, colUpdated, colRequested, colState, colLastReview, colFindings, colCI, colStaging, colSince, colReviewers}
	if !p.anyStaging { // no repository in scope has stagings: no column
		cols = slices.DeleteFunc(cols, func(c prbCol) bool { return c == colStaging })
	}
	for _, d := range prbDropOrder {
		if width <= 0 || need(cols) <= width {
			break
		}
		if d == dropStage {
			stageless = true
			continue
		}
		cols = slices.DeleteFunc(cols, func(c prbCol) bool { return c == d })
	}
	lay.cols = cols
	lay.widths = make([]int, len(cols))
	lay.maxW = make([]int, len(cols))
	total := need(cols)
	for i, c := range cols {
		lay.widths[i] = nat[c]
		lay.maxW[i] = nat[c]
		if width <= 0 {
			continue
		}
		lay.widths[i] = minW(c)
		if _, flex := prbFlexMin[c]; flex {
			lay.maxW[i] = max(width-prbMarkW, minColWidth)
		} else {
			lay.maxW[i] = max(width-(total-minW(c)), minColWidth)
		}
	}
	if width <= 0 {
		return lay
	}
	extra := width - total
	want := func(c prbCol) int {
		if i := slices.Index(cols, c); i >= 0 {
			return nat[c] - lay.widths[i]
		}
		return 0
	}
	give := func(c prbCol, n int) {
		if i := slices.Index(cols, c); i >= 0 && n > 0 {
			lay.widths[i] += n
			extra -= n
		}
	}
	give(colState, min(want(colState), extra))
	give(colReviewers, min(want(colReviewers), extra/3))
	give(colTitle, min(want(colTitle), extra))
	give(colReviewers, min(want(colReviewers), extra))
	return lay
}

// colAt is the column of lay at x on the heading line (see colAtWidths).
func (l prbLayout) colAt(x int) (i int, gap bool) { return colAtWidths(l.widths, prbMarkW, x) }

func (p *prbPainter) headerLine(lay prbLayout, width int) string {
	var b strings.Builder
	b.WriteString(spaces(prbMarkW))
	for i, c := range lay.cols {
		w := lay.widths[i]
		t := truncate(p.colTitle(c), w)
		st := p.st.Header
		if c == sortColumn(p.sort) {
			st = p.pal.sorted
		}
		pad := spaces(w - ansi.StringWidth(t))
		if i > 0 {
			b.WriteString(colGap)
		}
		switch {
		case prbRightAligned(c):
			b.WriteString(pad + st.Render(t))
		case i < len(lay.cols)-1:
			b.WriteString(st.Render(t) + pad)
		default:
			b.WriteString(st.Render(t))
		}
	}
	return truncate(b.String(), width)
}

// overlay is the cursor row's background and a muted row's dim, laid over
// every run of the row.
func (p *prbPainter) overlay(selected, muted bool) func(lipgloss.Style) lipgloss.Style {
	if !selected && !muted {
		return nil
	}
	return func(s lipgloss.Style) lipgloss.Style {
		if muted {
			s = s.UnsetBackground().UnsetReverse().Foreground(p.pal.dim)
		}
		if _, none := s.GetBackground().(lipgloss.NoColor); selected && none && !s.GetReverse() {
			s = s.Background(p.pal.selBg)
		}
		return s
	}
}

// rowLine renders one PR; the cursor row gets the mark, a background to
// the edge and a bold title, and a row whose action waits for the daemon's
// answer (queued) the queued mark after the cursor's cell.
func (p *prbPainter) rowLine(r PRBoardRow, lay prbLayout, width int, selected, queued bool) string {
	cs := p.cells(r, lay.since)
	line := cell{{spaces(prbMarkW), lipgloss.Style{}}}
	if selected {
		line = cell{{p.g.cursor + spaces(prbMarkW-ansi.StringWidth(p.g.cursor)), p.st.Accent}}
	}
	if queued {
		lead := " "
		if selected {
			lead = p.g.cursor
		}
		line = cell{{lead, p.st.Accent}, {p.g.queued, p.st.Warn}}
	}
	keep := [2]int{-1, -1} // the segs of a flag the row's dim leaves alone
	for i, c := range lay.cols {
		w := lay.widths[i]
		var cl cell
		switch c {
		case colReviewers:
			cl = p.fitChips(cs.revs, w)
		case colTitle:
			cl = cs.c[c].fitWhole(w, len(cs.c[c])-1) // a badge or a tag shows whole or not at all
		case colRef:
			cl = cs.c[c].fitLeft(w) // keep the distinctive end of a long repository name
		case colState:
			cl = cs.stateFit(w)
		case colLastReview:
			cl = cs.lastFit(w)
		default:
			cl = cs.c[c].fit(w)
		}
		if selected && c == colTitle {
			cl = slices.Clone(cl)
			for j := range cl {
				if _, plain := cl[j].st.GetForeground().(lipgloss.NoColor); plain {
					cl[j].st = cl[j].st.Bold(true)
				}
			}
		}
		if i > 0 {
			line = append(line, seg{colGap, lipgloss.Style{}})
		}
		pad := seg{spaces(w - cl.width()), lipgloss.Style{}}
		if c == colState && (r.MergedUnreviewed || needsMeShown(r) || flagShown(r)) {
			keep = [2]int{len(line), len(line) + len(cl)}
			if prbRightAligned(c) {
				keep = [2]int{len(line) + 1, len(line) + 1 + len(cl)}
			}
		}
		switch {
		case prbRightAligned(c):
			line = append(append(line, pad), cl...)
		case i < len(lay.cols)-1 || selected:
			line = append(append(line, cl...), pad)
		default:
			line = append(line, cl...)
		}
	}
	if width > 0 {
		if selected {
			line = append(line, seg{spaces(width - line.width()), lipgloss.Style{}})
		}
		line = line.fit(width)
	}
	ov := p.overlay(selected, r.Muted || skipped(r) || r.Recent)
	if keep[0] < 0 || keep[1] > len(line) { // no flag, or cut off by the width
		return line.render(ov)
	}
	return line[:keep[0]].render(ov) + line[keep[0]:keep[1]].render(p.overlay(selected, false)) + line[keep[1]:].render(ov)
}

// rule is a full-width separator; n > 0 marks "▲ n more" (up) or "▼ n
// more" near its right end.
func (p *prbPainter) rule(width, n int, up bool) string {
	if n <= 0 {
		return p.pal.rule.Render(strings.Repeat(p.g.rule, max(width, 1)))
	}
	arrow := p.g.down
	if up {
		arrow = p.g.up
	}
	tag := fmt.Sprintf(" %s %d more ", arrow, n)
	tail := min(2, max(width-ansi.StringWidth(tag), 0))
	head := max(width-ansi.StringWidth(tag)-tail, 0)
	return p.pal.rule.Render(strings.Repeat(p.g.rule, head)) + p.st.Dim.Render(tag) + p.pal.rule.Render(strings.Repeat(p.g.rule, tail))
}

// footerRule is the rule above the key hints, carrying msg (already
// styled) on its left and the rows below the screen on its right.
func (p *prbPainter) footerRule(width int, msg string, below int) string {
	if msg == "" {
		return p.rule(width, below, false)
	}
	tag := ""
	if below > 0 {
		tag = p.st.Dim.Render(fmt.Sprintf(" %s %d more ", p.g.down, below)) + p.pal.rule.Render(strings.Repeat(p.g.rule, 2))
	}
	lead := p.pal.rule.Render(strings.Repeat(p.g.rule, 2)) + " "
	room := width - ansi.StringWidth(lead) - ansi.StringWidth(tag) - 1
	msg = truncate(msg, max(room, 1))
	fill := room - ansi.StringWidth(msg)
	return truncate(lead+msg+" "+p.pal.rule.Render(strings.Repeat(p.g.rule, max(fill, 0)))+tag, width)
}

// titleLine is the title bar: the title, the repository scope, the open
// count, the owner scope ("all owners" when the rows span several), the
// view (with inView, its row count), the sort and the filter, with the
// daemon's facts (facts.go), spin (the spinner while loading) and clock (the
// refresh time) on the right.
func (p *prbPainter) titleLine(width int, title, repo, owner string, view PRView, inView int, filter string, shown, hidden int,
	spin, clock string, facts []fact) string {
	scope := "all repos"
	if repo != "" {
		scope = repo
	}
	open := 0
	for _, r := range p.all {
		if isOpen(r) {
			open++
		}
	}
	sorted := p.st.Accent.Render(p.sort.label() + " " + p.arrow())
	match := ""
	if filter != "" {
		match = p.st.Accent.Render(fmt.Sprintf("%d match %q", shown, filter))
	}
	rights := p.titleRights(spin, clock, facts)
	// From the fullest to the barest: narrow screens drop the "all repos"
	// and "all owners" scopes, then the "sorted by" and "owner" words, then
	// the facts give way (titleRights), before anything is cut.
	var left, right string
	for _, full := range []bool{true, false} {
		parts := []string{p.st.Title.Render(title)}
		if full || repo != "" {
			parts = append(parts, scope)
		}
		parts = append(parts, p.pal.bold.Render(strconv.Itoa(open))+" open")
		switch {
		case owner != "" && full:
			parts = append(parts, p.st.Dim.Render("owner ")+p.st.Accent.Render(owner))
		case owner != "":
			parts = append(parts, p.st.Accent.Render(owner))
		case full && p.owners:
			parts = append(parts, "all owners")
		}
		viewName := p.st.Accent.Render(string(view))
		if view != ViewAll {
			viewName += " " + p.pal.bold.Render(strconv.Itoa(inView))
		}
		if full {
			parts = append(parts, p.st.Dim.Render("view ")+viewName)
		} else {
			parts = append(parts, viewName)
		}
		if full {
			parts = append(parts, p.st.Dim.Render("sorted by ")+sorted)
		} else {
			parts = append(parts, sorted)
		}
		if match != "" {
			parts = append(parts, match)
		}
		if hidden > 0 {
			parts = append(parts, p.st.Dim.Render(fmt.Sprintf("%d hidden (h)", hidden)))
		}
		left = " " + strings.Join(parts, p.st.Dim.Render(p.g.sep))
		tries := rights[:1]
		if !full {
			tries = rights
		}
		for _, right = range tries {
			if width <= 0 || ansi.StringWidth(left)+1+ansi.StringWidth(right) <= width {
				return spread(left, right, width)
			}
		}
	}
	return spread(left, right, width)
}

// titleRights are the ways to draw the title's right side, from the
// fullest to the barest: the facts whole, then short, then without the
// refresh time (the spinner stays), then the least pressing facts left out.
func (p *prbPainter) titleRights(spin, clock string, facts []fact) []string {
	compose := func(f string, withClock bool) string {
		var parts []string
		for _, s := range []string{f, spin} {
			if s != "" {
				parts = append(parts, s)
			}
		}
		if withClock && clock != "" {
			parts = append(parts, clock)
		}
		if len(parts) == 0 {
			return ""
		}
		return strings.Join(parts, "  ") + " "
	}
	vs := p.st.factVariants(facts, "   ")
	if len(facts) == 0 {
		return []string{compose("", true)}
	}
	out := []string{compose(vs[0], true), compose(vs[1], true)}
	for _, f := range vs[1:] {
		out = append(out, compose(f, false))
	}
	return out
}

// summaryLine counts the rows per state, most urgent first, with the
// stale reviews, failures, pins (an open's holds apart) and stars on the
// right.
func (p *prbPainter) summaryLine(width int) string {
	if len(p.all) == 0 {
		return " " + p.st.Dim.Render("no pull requests yet")
	}
	counts := map[string]int{}
	var stale, failing, pinned, pinnedClosed, openHeld, starred int
	for _, r := range p.all {
		if r.Starred {
			starred++
		}
		counts[normState(r.State)]++
		if r.LastReview != nil && r.LastReview.Stale {
			stale++
		}
		if r.LastError != "" {
			failing++
		}
		switch {
		case r.Pinned && !r.HeldUntil.IsZero(): // ends by itself: never one on a closed PR for long
			openHeld++
		case r.Pinned:
			pinned++
			if rowClosed(r) {
				pinnedClosed++
			}
		}
	}
	var chips []string
	// A chip leads with the state's pill icon (nerd: the spinner while a
	// round runs) or a dot, in the state's color.
	chip := func(state string, dot lipgloss.Style, n int, label string) {
		s := p.pal.bold.Render(strconv.Itoa(n)) + " " + p.st.Dim.Render(label)
		switch icon := p.stateIcon(state); {
		case p.g.rich && icon != "":
			s = dot.Render(icon) + " " + s
		case p.g.dot != "":
			s = dot.Render(p.g.dot) + " " + s
		}
		chips = append(chips, s)
	}
	known := 0
	for _, s := range prStateOrder {
		if n := counts[s]; n > 0 {
			chip(s, p.pal.dots[s], n, stateLabel(s))
			known += n
		}
	}
	if other := len(p.all) - known; other > 0 {
		chip("", p.st.Dim, other, "other")
	}
	var right []string
	unreviewed := 0
	for _, r := range p.all {
		if r.Recent && r.MergedUnreviewed {
			unreviewed++
		}
	}
	if unreviewed > 0 { // first: the one count that means something was missed
		right = append(right, p.pal.pills["merged_unreviewed"].Render(" "+marked(p.g.stateIcon["merged_unreviewed"], fmt.Sprintf("%d merged unreviewed", unreviewed))+" "))
	}
	if stale > 0 {
		right = append(right, p.pal.yellow.Render(p.g.stale)+" "+p.pal.bold.Render(strconv.Itoa(stale))+" "+p.st.Dim.Render("stale"))
	}
	if failing > 0 {
		right = append(right, p.st.Err.Render(p.g.errMark)+" "+p.pal.bold.Render(strconv.Itoa(failing))+" "+p.st.Dim.Render("failing"))
	}
	if pinned > 0 || openHeld > 0 {
		var parts []string
		if pinned > 0 {
			parts = append(parts, p.pal.bold.Render(strconv.Itoa(pinned))+" "+p.st.Dim.Render("pinned"))
		}
		if pinnedClosed > 0 { // a pin never lapses: it holds the slot of a PR that is gone
			parts = append(parts, p.pal.bold.Render(strconv.Itoa(pinnedClosed))+" "+p.st.Dim.Render("on closed PRs"))
		}
		if openHeld > 0 { // magnum open's holds, which end by themselves
			parts = append(parts, p.pal.bold.Render(strconv.Itoa(openHeld))+" "+p.st.Dim.Render("held"))
		}
		right = append(right, p.pinStyle().Render(p.g.pin)+" "+strings.Join(parts, p.st.Dim.Render(p.g.sep)))
	}
	if starred > 0 {
		right = append(right, p.pal.yellow.Render(p.g.star)+" "+p.pal.bold.Render(strconv.Itoa(starred))+" "+p.st.Dim.Render("starred"))
	}
	for _, b := range badgeCounts(p.all) {
		right = append(right, p.pal.named[b.color].Render(b.text)+" "+p.pal.bold.Render(strconv.Itoa(b.n)))
	}
	r := strings.Join(right, "   ")
	if r != "" {
		r += " "
	}
	// Whole chips only: the ones that do not fit become "…".
	room := width - ansi.StringWidth(r) - 2
	left := ""
	for i, c := range chips {
		next := left + "   " + c
		if i == 0 {
			next = " " + c
		}
		reserve := 0 // room for the "…" when more chips follow
		if i < len(chips)-1 {
			reserve = 3
		}
		if width > 0 && ansi.StringWidth(next)+reserve > room {
			left += p.st.Dim.Render("  …")
			break
		}
		left = next
	}
	return spread(left, r, width)
}

// rowClosed reports whether GitHub merged or closed the row's PR.
func rowClosed(r PRBoardRow) bool {
	switch strings.ToUpper(strings.TrimSpace(r.GHState)) {
	case "MERGED", "CLOSED":
		return true
	}
	return false
}

// badgeCount is how many rows carry a badge text, drawn in the color its
// first badge asks for.
type badgeCount struct {
	text, color string
	n           int
}

// badgeCounts counts the rows carrying each badge text (a row once per
// text), in the order the texts first appear.
func badgeCounts(rows []PRBoardRow) []badgeCount {
	var out []badgeCount
	for _, r := range rows {
		var seen []string
		for _, b := range r.Badges {
			if slices.Contains(seen, b.Text) {
				continue
			}
			seen = append(seen, b.Text)
			if i := slices.IndexFunc(out, func(c badgeCount) bool { return c.text == b.Text }); i >= 0 {
				out[i].n++
			} else {
				out = append(out, badgeCount{b.Text, b.Color, 1})
			}
		}
	}
	return out
}

// flow packs styled items into lines of at most width cells, sep
// between them on a line.
func flow(items []string, sep string, width int) []string {
	var lines []string
	cur := ""
	for _, it := range items {
		switch next := cur + sep + it; {
		case cur == "":
			cur = it
		case ansi.StringWidth(next) <= width:
			cur = next
		default:
			lines = append(lines, cur)
			cur = it
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

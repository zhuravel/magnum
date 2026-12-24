package tui

// The PR board's details card and help overlay.

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/waits"
)

// boardNavHints are the keys of the help's "Move and view" section.
func boardNavHints() []hint {
	return []hint{
		{"j/k ↑/↓", "move"}, {"g / G", "first / last PR"}, {"pgup/pgdn", "a page up / down"},
		{"enter / a", "details card / jump to what needs you"}, {boardWaitsKey, "oldest wait on you (red line), then next"},
		{nudgeSnoozeKey, "snooze the nudges 1h (asks y/N)"},
		{"s / S", "next sort / reverse it"}, {"/", "filter (fuzzy)"},
		{"v / O", "next view / next owner (all, then each)"},
		{"esc", "back, clear the filter, quit"}, {"ctrl+r / F5", "refresh now"}, {"tab", "status dashboard"},
		{settingsKey, "settings (esc comes back here)"},
		{"h / W", "hide ignored and skipped / reset widths"}, {"? / " + logKey, "this help / the action log"},
		{"q", "quit"},
	}
}

// boardActHints are the keys of the help's "Act on the PR" section; judge
// names the judge role.
func boardActHints(judge string) []hint {
	return []hint{
		{"r", "review now (asks y/N); post-merge if merged"}, {"R", "fresh review in new agent sessions (asks y/N)"},
		{"i", "review with /simplify (asks y/N)"}, {"f / F", "fix as the fixer / fix off or on (asks y/N)"},
		{"d / P", "fix loop's calls done / merge base (asks y/N)"},
		{heldMergeKey, "a held merge's diff in the pager; P pushes it"},
		{"T / P", "edit held review with judge / post (asks y/N)"},
		{"c / E", "fix CI / deploy to staging (choose, y/N)"},
		{"o", "open the " + judgeName(judge) + " pane"},
		{"b / t", "open the PR / its issue in the browser"}, {"w", "open the PR's whiteboard (asks y/N)"},
		{"p / u", "pin / unpin / acknowledge a hold"}, {"*", "star or unstar: starred PRs lead their section"},
		{"M / U", "mute / unmute (asks y/N); merged: dismiss flag"},
		{"x / z", "release (asks y/N) / snooze 2h or lift it"}, {"K", "kill the running or queued review (asks y/N)"},
		{"I", "ignore: kill, mute, free slot; U undoes"}, {"A / C", "approve / request changes (asks y/N)"},
		{"D", "withdraw magnum's approval as you (asks y/N)"},
		{"y", "answer yes; any other key, enter too, cancels"},
	}
}

// BoardHelpKeys are the key labels the PR board's help lists ("g / G",
// "ctrl+r / F5"): the keys the help of `magnum tui` has to name.
func BoardHelpKeys() []string {
	return hintKeys(boardNavHints(), boardActHints(""))
}

// DashboardHelpKeys are the key labels the status dashboard's help lists
// ("j/k ↑/↓", "enter, o"): the keys the help of `magnum status` has to name.
func DashboardHelpKeys() []string {
	return hintKeys(dashboardKeys(""))
}

// hintKeys are the keys of the hints, in order.
func hintKeys(sets ...[]hint) []string {
	var keys []string
	for _, hs := range sets {
		for _, h := range hs {
			keys = append(keys, h.key)
		}
	}
	return keys
}

// helpContent is the keys and the legend, at most width-6 cells wide (the
// box adds a border and padding): two columns of keys when they fit.
func (p *prbPainter) helpContent(width int) []string {
	inner := max(width-6, 10)
	section := func(title string, hs []hint) string {
		keyW := 0
		for _, h := range hs {
			keyW = max(keyW, ansi.StringWidth(h.key))
		}
		lines := []string{p.st.Section.Render(title)}
		for _, h := range hs {
			lines = append(lines, p.st.Key.Render(h.key)+spaces(keyW-ansi.StringWidth(h.key)+2)+h.desc)
		}
		return strings.Join(lines, "\n")
	}
	nav := section("Move and view", boardNavHints())
	acts := section("Act on the PR", boardActHints(p.judge))
	keys := lipgloss.JoinHorizontal(lipgloss.Top, nav, "     ", acts)
	if lipgloss.Width(keys) > inner {
		keys = nav + "\n\n" + acts
	}
	lines := strings.Split(keys, "\n")
	lines = append(lines, "", p.st.Section.Render("Views and filter"))
	for _, l := range []string{
		"magnum: reviewed or reviewing, or your review requested · mine: assigned to you or your review requested",
		"ready: approved on the head, no changes requested, magnum not blocking, required checks passed, not a draft, no staging deploy first or on its way",
		"/ words match fuzzily; state:<s> assignee:<login> author:<login> (@me: you) review:requested narrow it; " +
			"a,b lists alternatives",
		"O shows one owner's PRs; the factory screen's O is the same scope: both screens open in the one you left",
	} {
		lines = append(lines, strings.Split(p.st.Dim.Width(inner).Render(l), "\n")...)
	}
	lines = append(lines, "")
	lines = append(lines, strings.Split(section("Mouse", mouseHelp(true, "opens the card")), "\n")...)
	lines = append(lines, strings.Split(p.st.Dim.Width(inner).Render(mouseSelectNote), "\n")...)

	g := p.g
	lines = append(lines, "", p.st.Section.Render("Legend"))
	lines = append(lines, flow([]string{
		p.pal.green.Render(g.approved) + " approved", p.pal.red.Render(g.changes) + " changes requested",
		p.pal.yellow.Render(g.commented) + " commented", p.st.Dim.Render(g.pending) + " requested",
		p.st.Dim.Render(g.dismissed) + " dismissed", p.pal.yellow.Render(g.stale) + " stale: the head moved since",
		p.pal.mine.Render(g.mine) + " yours", p.pinStyle().Render(g.pin) + " pinned", p.st.Err.Render(g.errMark) + " last round failed or stalemate",
		p.pal.tag.Render("muted") + " dimmed row",
	}, "   ", inner)...)
	lines = append(lines, flow([]string{
		p.pal.yellow.Render(g.star) + " starred: floats to the top, " + p.st.Key.Render(rowActDefs[actStar].key) + " toggles; " +
			p.pal.mine.Render(g.mine) + " is still yours",
		p.stateCell("merged_unreviewed").render(nil) + " GitHub merged it before magnum reviewed its last push",
		p.st.Dim.Render("merged or closed in the last …") + " the recently closed PRs, dimmed, newest first ([board] recent_closed)",
	}, "   ", inner)...)
	// The marks after a running round's pill (kindMark).
	kind := func(k roundKind, word string) string {
		return p.pal.dots["reviewing"].Render(g.roundMark[k]) + " " + word
	}
	lines = append(lines, flow([]string{"Rounds: " + kind(roundFirst, "first"), kind(roundRereview, "re-review"),
		kind(roundRecovery, "recovery"), kind(roundDelta, "delta")}, " · ", inner)...)
	lines = append(lines, flow([]string{kind(roundFull, "full"), kind(roundFullBeforeApproval, "full before approval"),
		kind(roundAudit, "audit") + "; post-merge prefixes the kind"}, " · ", inner)...)
	lines = append(lines, strings.Split(lipgloss.NewStyle().Width(inner).Render(
		p.st.Key.Render("Enter")+" shows the round's roles and why it ran"), "\n")...)
	// The words after the attention and the reviewed pills (attentionCause,
	// arguedShown), drawn as the rows draw them.
	for _, l := range []string{
		p.stateWaitCell(PRBoardRow{State: "needs_attention", AttentionKind: "failed"}).render(nil) +
			" or blocked, identity, fix, merge ready, overload, no review",
		p.stateWaitCell(PRBoardRow{State: "reviewed", Stalemate: []string{"-"}}).render(nil) +
			" magnum stopped arguing in a thread: you decide",
	} {
		lines = append(lines, strings.Split(lipgloss.NewStyle().Width(inner).Render(l), "\n")...)
	}
	prios := make([]string, len(g.priority))
	for i := range prios {
		prios[i] = p.priorityStyle(i).Render(p.priorityMark(i) + fmt.Sprintf("P%d", i))
	}
	lines = append(lines, flow([]string{
		p.st.Header.Render("FINDINGS"), p.pal.red.Render(g.changes) + " blocking", p.pal.yellow.Render(g.nonBlocking) + " non-blocking",
		p.pal.green.Render(g.ok) + " clean", p.pal.green.Render(g.ok) + " " + p.pal.yellow.Render("held") + " clean, the approval waits for a full pass",
		strings.Join(prios, " ") + " by priority, " + g.times + "n how many",
		p.st.Dim.Render(g.simplify) + " simplifications",
	}, "   ", inner)...)
	lines = append(lines, flow([]string{
		p.st.Header.Render("CI"), p.pal.green.Render(g.ciPass) + " passed", p.pal.red.Render(g.ciFail) + " failed",
		p.pal.yellow.Render(g.ciPending) + " pending", p.pal.yellow.Render(g.ciMissing) + " not run", p.pal.yellow.Render(g.ciSkip) + " skipped",
		"65/65 checks done", "Completion +1: the worst required check and how many more", p.pal.yellow.Render(g.stale) + " of an older commit",
	}, "   ", inner)...)
	lines = append(lines, flow([]string{
		p.st.Header.Render("STAGE"), p.pal.green.Render(g.stage["live"]) + " live", p.pal.yellow.Render(g.stage["pushed"]) + " pushed: CI or Jenkins",
		p.pal.red.Render(g.stage["failed"]) + " CI failed on the PR's changes", p.pal.named["magenta"].Render(g.stage["outdated"]) + " an older head",
		p.st.Dim.Render(g.stage["none"]) + " not there", p.st.Dim.Render(g.stage["unknown"]) + " unknown",
		"one per staging env, in the config's order",
	}, "   ", inner)...)
	lines = append(lines, flow([]string{
		p.st.Header.Render("REQUESTED"), p.pal.mine.Render(g.mine) + " 2h: a review asked of you 2h ago",
		p.st.Dim.Render("3d") + " the latest ask of someone else",
	}, "   ", inner)...)
	ex := &ReviewDelta{Base: "reviewed", Commits: 3, Additions: 41, Deletions: 7}
	since := p.sinceCell(ex, p.sinceWidths([]PRBoardRow{{SinceReview: ex}})).render(nil) +
		"  commits, lines added and removed since the last review " + p.st.Dim.Render("(dim: the whole PR, never reviewed)")
	lines = append(lines, strings.Split(lipgloss.NewStyle().Width(inner).Render(since), "\n")...)
	var pills []string
	for _, st := range prStateOrder {
		pills = append(pills, p.stateCell(st).render(nil))
	}
	sep := " "
	if g.rich { // the marks need room to tell the pills apart
		sep = "   "
	}
	lines = append(lines, flow(pills, sep, inner)...)
	for i, l := range lines {
		lines[i] = truncate(strings.TrimRight(l, " "), inner)
	}
	return lines
}

// help is the help box centered in width x height, its content scrolled
// by scroll lines; below counts the lines out of view.
func (p *prbPainter) help(width, height, scroll int) ([]string, int) {
	return p.box(p.helpContent(width), width, height, scroll)
}

// cardInner is the card's text width inside its border and padding.
func cardInner(width int) int { return max(width-4, 4) }

// card is the details of r in a bordered box of width x height, its
// content scrolled by scroll lines; below counts the lines out of view.
func (p *prbPainter) card(r PRBoardRow, width, height, scroll int) ([]string, int) {
	lines := p.cardContent(r, cardInner(width))
	room := max(height-2, 1)
	scroll = min(max(scroll, 0), max(len(lines)-room, 0))
	end := min(scroll+room, len(lines))
	box := p.st.Box.BorderForeground(p.pal.ruleColor).Width(max(width, 8))
	return strings.Split(box.Render(strings.Join(lines[scroll:end], "\n")), "\n"), len(lines) - end
}

// lookLine is the card's line under the merge line: the look's own word
// and reason (PROpen.Verdict and Why, the words `magnum prs --json` has
// in open.why), which the merge line does not repeat. It is yellow for a
// verdict that needs you, whose reason may be no part of the merge (a
// thread of a person, a stalemate), and plain for one that waits (why the
// look does not start a fix yet), that fixes (what the fixer works on) or
// that is off (why automatic fixes are off for the PR). None for an idle
// look and one that could not tell, which the merge line says in full, for
// a stale verdict (its reason is of another state of the PR) and for a
// look that gave no reason.
func (p *prbPainter) lookLine(o PROpen) (string, lipgloss.Style, bool) {
	why := oneLine(o.Why)
	if o.Stale || why == "" {
		return "", lipgloss.Style{}, false
	}
	switch o.Verdict {
	case "needs_you":
		return "needs you: " + why, p.pal.yellow, true
	case "waits", "fixing", "off":
		return o.Verdict + ": " + why, lipgloss.Style{}, true
	}
	return "", lipgloss.Style{}, false
}

// cardContent is the card's lines, each at most inner cells wide.
func (p *prbPainter) cardContent(r PRBoardRow, inner int) []string {
	var lines []string
	add := func(s ...string) {
		for _, l := range s {
			lines = append(lines, truncate(l, inner))
		}
	}
	dash := p.st.Dim.Render(p.g.dash)
	orDim := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return dash
		}
		return s
	}

	head := p.st.Title.Render(orDim(prRef(r))) + "  " + p.stateCell(rowState(r)).render(nil)
	if fixingShown(r) {
		head += " " + p.fixingCell(r.Fixing).render(nil)
	}
	if flagShown(r) {
		head += " " + p.flagCell(r.CodexFlag).render(nil)
	}
	if needsMeShown(r) { // still: only the table's cells shimmer
		head += " " + p.needsMeCell(r.NeedsMe).render(nil)
	}
	if autoShown(r) {
		head += " " + p.autoCell().render(nil)
	}
	var flags []string
	if r.Pinned {
		pinned := " pinned"
		switch {
		case !r.HeldUntil.IsZero(): // an open's hold, which ends by itself
			pinned = " held by open until " + untilClock(r.HeldUntil, p.now) +
				" (" + rowActDefs[actUnpin].key + " hands it back, " + rowActDefs[actPin].key + " keeps it)"
		case r.PinWait: // a round waits on the pin: say whose it is and how it goes
			if r.PinnedBy != "" {
				pinned += " by " + r.PinnedBy
			}
			pinned += " (" + rowActDefs[actUnpin].key + " unpins)"
		}
		flags = append(flags, p.pinStyle().Render(p.g.pin)+pinned)
	}
	for _, b := range r.Badges {
		flags = append(flags, strings.TrimSpace(p.pal.named[b.Color].Render(b.Text)+" "+b.Label))
	}
	if r.Draft {
		flags = append(flags, p.pal.tag.Render("draft"))
	}
	if r.Muted {
		flags = append(flags, p.pal.tag.Render("muted"))
	}
	if r.FixOff {
		flags = append(flags, p.pal.tag.Render("fix off"))
	}
	if r.Whiteboard != nil { // the head it describes: the PR's may have moved since
		flags = append(flags, p.pal.tag.Render("whiteboard "+textx.ShortSHA(r.Whiteboard.Head)))
	}
	if gh := strings.ToUpper(strings.TrimSpace(r.GHState)); gh != "" && gh != "OPEN" {
		flags = append(flags, p.st.Warn.Render(strings.ToLower(gh)))
	}
	if len(flags) > 0 {
		head += "  " + strings.Join(flags, p.st.Dim.Render(p.g.sep))
	}
	add(head)
	if r.Muted && r.MuteReason != "" {
		add(p.st.Dim.Render(truncate("muted: "+oneLine(r.MuteReason), inner)))
	}
	if r.FixUnread != "" { // the fix loop's fields say nothing of it
		for l := range strings.SplitSeq(lipgloss.NewStyle().Width(max(inner, 10)).Render("fix: "+oneLine(r.FixUnread)), "\n") {
			add(p.pal.yellow.Render(l))
		}
	}
	if o := r.Open; o != nil && !mergedOnGitHub(r) && !closedUnmerged(r) {
		// The merge line in full (PROpen.Line), wrapped: the call's question
		// is long. Under it, the look's own reason (lookLine).
		line := cmp.Or(oneLine(o.Line), "merge: not known yet")
		add(strings.Split(lipgloss.NewStyle().Width(max(inner, 10)).Render(line), "\n")...)
		if why, st, ok := p.lookLine(*o); ok {
			add(st.Render(truncate(why, inner)))
		}
	}
	title := lipgloss.NewStyle().Bold(true).Width(inner).Render(orDim(oneLine(r.Title)))
	tl := strings.Split(title, "\n")
	if len(tl) > 3 {
		tl = append(tl[:2], truncate(tl[2]+" …", inner))
	}
	add(tl...)
	if url := prURL(r); url != "" {
		add(p.st.Accent.Render(url))
	}
	if r.Starred {
		add(p.starLine(r))
	}
	if r.MergedUnreviewed {
		for l := range strings.SplitSeq(lipgloss.NewStyle().Width(inner).Render(p.mergedUnreviewedSentence(r)), "\n") {
			add(p.pal.red.Render(l))
		}
	}
	if r.FlagDismissed {
		add(p.st.Dim.Render(truncate(flagDismissedNote, inner)))
	}
	if a := r.AutoApproved; a != nil {
		line := "Approved as you by magnum on " + textx.ShortSHA(a.Head)
		if !a.At.IsZero() {
			line += " " + shortAge(max(p.now.Sub(a.At), 0)) + " ago"
		}
		add(p.pal.named["cyan"].Render(truncate(line+" (D withdraws it and stops it approving this PR)", inner)))
	}
	if r.AutoStopped != "" {
		add(p.st.Dim.Render(truncate("magnum no longer approves it as you: "+oneLine(r.AutoStopped)+" (magnum unapprove --resume)", inner)))
	} else if line := autoOffForAuthorLine(r); line != "" {
		add(p.st.Dim.Render(truncate(line, inner))) // the operator's own setting, not a hold to clear
	} else if r.AutoRefused != "" && r.AutoApproved == nil {
		add(p.pal.yellow.Render(truncate("magnum does not approve it as you: "+oneLine(r.AutoRefused), inner)))
	} else if r.NeedsMe != "" && r.NeedsMeReason != "" { // its clean review is a comment the approval's gates asked for
		add(p.pal.yellow.Render(truncate(oneLine(r.NeedsMeReason), inner)))
	}
	if r.DeployFirst != "" { // staging's line: yours to act on (E), or a quiet note on a colleague's PR
		line, style := oneLine(r.DeployFirst), p.st.Dim
		if r.Open != nil || p.isMine(r.Author, false) { // E deploys your own PRs only: another's merge is its author's
			line += " (" + rowActDefs[actStaging].key + " deploys it)"
		}
		if r.DeployNeedsYou() {
			style = p.pal.yellow
		}
		for l := range strings.SplitSeq(lipgloss.NewStyle().Width(inner).Render(line), "\n") { // wrapped: a migration's path is long, and the offer comes last
			add(style.Render(l))
		}
	}
	if r.StagingUnread != "" { // why no deploy-first line asks yet: a note, never a step of yours
		for l := range strings.SplitSeq(lipgloss.NewStyle().Width(inner).Render(oneLine(r.StagingUnread)), "\n") {
			add(p.st.Dim.Render(l))
		}
	}
	if r.NeedsMe != "" && r.ApproveAs == nil { // A refuses: no auto_approve_as to approve as
		add(p.pal.yellow.Render(truncate(onlyYourApproval(rowActDefs[actBrowser].key), inner)))
	}
	if r.SnoozedUntil.After(p.now) {
		add(p.pal.yellow.Render(truncate(p.snoozeSentence(r), inner)))
	}
	if r.CodexFlagSentence != "" {
		for l := range strings.SplitSeq(lipgloss.NewStyle().Width(inner).Render(oneLine(r.CodexFlagSentence)), "\n") {
			add(p.pal.red.Render(l))
		}
	}
	add("")

	// Facts, in two columns when there is room.
	when := func(t time.Time) string {
		if t.IsZero() {
			return dash
		}
		return t.Local().Format("Jan 2 15:04") + p.st.Dim.Render(" · "+HumanAgo(max(p.now.Sub(t), time.Second)))
	}
	logins := func(ls []string) string {
		if len(ls) == 0 {
			return dash
		}
		out := make([]string, len(ls))
		for i, l := range ls {
			out[i] = p.loginStyle(l, false).Render(l)
		}
		return strings.Join(out, ", ")
	}
	next := dash
	if t := r.NextEligibleAt; !t.IsZero() {
		if t.After(p.now) {
			next = "in " + HumanDuration(t.Sub(p.now)) + p.st.Dim.Render(" · "+t.Local().Format("15:04"))
		} else {
			next = p.st.OK.Render("eligible now")
		}
	}
	if _, rest, ok := strings.Cut(r.Wait, " · "); ok && rest != "" {
		next = rest
	}
	gh := orDim(strings.ToLower(r.GHState))
	if r.Draft {
		gh += p.st.Dim.Render(" · draft")
	}
	labels := dash
	if len(r.Labels) > 0 {
		labels = p.st.Accent.Render(strings.Join(r.Labels, ", "))
	}
	issue := dash
	if r.IssueURL != "" {
		issue = p.st.Accent.Render(r.Issue) + p.st.Dim.Render(" · "+r.IssueURL)
	}
	facts := [][2]string{
		{"Author", logins([]string{r.Author})},
		{"Assignees", logins(r.Assignees)},
		{"Labels", labels},
		{"Issue", issue},
		{"Updated", when(r.ActivityAt)},
		{"GitHub", gh},
		{"Head", orDim(textx.ShortSHA(r.HeadSHA))},
		{"Slot", orDim(r.Slot)},
		{"Notes", map[bool]string{true: "yes", false: "no"}[r.Notes]},
		{"Next review", next},
		{"Rounds today", strconv.Itoa(r.RoundsToday)},
		{spendLabel(r.Spend), orDim(spendCell(r.Spend))},
	}
	if r.Author == "" {
		facts[0][1] = dash
	}
	const labelW = 14
	fact := func(f [2]string, w int) string {
		return fit(p.st.Header.Render(f[0])+spaces(labelW-ansi.StringWidth(f[0]))+f[1], w)
	}
	if inner >= 96 {
		colW := (inner - 4) / 2
		half := (len(facts) + 1) / 2
		for i := range half {
			l := fact(facts[i], colW)
			if j := i + half; j < len(facts) {
				l += "    " + fact(facts[j], colW)
			}
			add(strings.TrimRight(l, " "))
		}
	} else {
		for _, f := range facts {
			add(strings.TrimRight(fact(f, inner), " "))
		}
	}

	if r.WaitDetail != "" {
		add("", p.st.Section.Render(p.g.headed("WAITING")))
		for l := range strings.SplitSeq(lipgloss.NewStyle().Width(max(inner-2, 10)).Render(r.WaitDetail), "\n") {
			add("  " + l)
		}
	}

	add("", p.st.Section.Render(p.g.headed("SINCE REVIEW")))
	for _, l := range p.sinceSentence(r) {
		add("  " + l)
	}
	add("", p.st.Section.Render(p.g.headed("LAST REVIEW")))
	for _, l := range p.lastReviewSentence(r) {
		add("  " + l)
	}
	if r.Replies > 0 {
		add("  " + p.st.Dim.Render(p.repliesSentence(r.Replies)))
	}
	if r.Note != "" {
		add("  " + p.st.Dim.Render(r.Note))
	}
	if r.ProjectNote != "" {
		for l := range strings.SplitSeq(lipgloss.NewStyle().Width(max(inner-2, 10)).Render(r.ProjectNote), "\n") {
			add("  " + p.pal.yellow.Render(l))
		}
	}
	if f := r.Findings; f != nil {
		add("", p.st.Section.Render(p.g.headed("FINDINGS")))
		for _, l := range p.findingsLines(*f) {
			for w := range strings.SplitSeq(lipgloss.NewStyle().Width(max(inner-2, 10)).Render(l), "\n") {
				add("  " + w)
			}
		}
	}
	if ci := r.CI; ci != nil {
		head := p.st.Section.Render(p.g.headed("CI"))
		if ci.Stale {
			head += " " + p.pal.yellow.Render("(older commit)")
		}
		add("", head)
		for _, l := range p.ciLines(*ci) {
			for w := range strings.SplitSeq(lipgloss.NewStyle().Width(max(inner-2, 10)).Render(l), "\n") {
				add("  " + w)
			}
		}
	}
	if len(r.Stagings) > 0 {
		add("", p.st.Section.Render(p.g.headed("STAGINGS")))
		for _, l := range p.stagingLines(r.Stagings, r.StagingDeploys, max(inner-2, 10)) {
			add("  " + l)
		}
	}
	if skipped(r) && r.CodexFlag == "" { // a flagged PR's sentence is under its title
		add("", p.st.Section.Render(p.g.headed("SKIPPED")))
		why := "magnum's configuration skips this PR"
		if r.SkipReason != "" {
			why += ": " + r.SkipReason
		}
		for w := range strings.SplitSeq(lipgloss.NewStyle().Width(max(inner-2, 10)).Render(why), "\n") {
			add("  " + w)
		}
		add("  " + p.st.Key.Render("R") + " reviews it anyway (asks y/N)")
	}
	if normState(r.State) == "baseline" {
		add("", p.st.Section.Render(p.g.headed("NOT REVIEWED")))
		for w := range strings.SplitSeq(lipgloss.NewStyle().Width(max(inner-2, 10)).Render(notReviewedSentence), "\n") {
			add("  " + w)
		}
	}
	// A round in flight shows its roles' timeline in place of the stage
	// timings, which were measured when the rows were read, and why it runs
	// once that is known (runningRoundWhy), never the previous round's.
	why, g := r.RoundWhy, roundProgress(r)
	if g != nil {
		why = runningRoundWhy(r)
	}
	if t := r.LastRound; t != nil || why != nil || g != nil {
		head := p.g.headed("LAST ROUND")
		if t != nil {
			head += fmt.Sprintf(" (%d", t.Round)
			if t.Kind != "" {
				head += ", " + t.Kind
			}
			head += ")"
		}
		add("", p.st.Section.Render(head))
		if why != nil {
			for _, l := range p.roundWhyLines(*why) {
				for w := range strings.SplitSeq(lipgloss.NewStyle().Width(max(inner-2, 10)).Render(l), "\n") {
					add("  " + strings.TrimRight(w, " "))
				}
			}
		}
		switch {
		case g != nil:
			for _, l := range p.progressLines(*g) {
				add("  " + l)
			}
		case t != nil:
			for _, l := range flow(p.timingParts(*t), p.st.Dim.Render(" · "), max(inner-2, 10)) {
				add("  " + l)
			}
		}
	}

	add("", p.st.Section.Render(fmt.Sprintf("%s (%d)", p.g.headed("REVIEWERS"), len(r.Reviewers))))
	if len(r.Reviewers) == 0 {
		add("  " + p.st.Dim.Render("nobody yet"))
	} else {
		add(p.reviewerTable(r, inner)...)
	}
	if lines := p.requestLines(r, inner); len(lines) > 0 {
		add("")
		add(lines...)
	}

	wrap := func(s string) []string {
		return strings.Split(lipgloss.NewStyle().Width(max(inner-2, 10)).Render(oneLine(s)), "\n")
	}
	if len(r.Stalemate) > 0 { // magnum stopped arguing: the operator decides (an error's NEEDS YOU shares the heading)
		add("", p.st.Err.Render(p.g.headed("NEEDS YOU")))
		for _, l := range wrap(stalemateSentence(r.Stalemate)) {
			add("  " + p.st.Warn.Render(l))
		}
		for i, u := range r.Stalemate[1:] {
			if i == maxStalemateURLs {
				add("    " + p.st.Dim.Render(fmt.Sprintf("… and %d more", len(r.Stalemate)-1-i)))
				break
			}
			add("    " + p.st.Dim.Render(u))
		}
	}
	if r.LastError != "" {
		title := "LAST ERROR"
		if normState(r.State) == "needs_attention" {
			title = "NEEDS YOU"
		}
		if title != "NEEDS YOU" || len(r.Stalemate) == 0 {
			add("", p.st.Err.Render(p.g.headed(title)))
		}
		for _, l := range wrap(r.LastError) {
			add("  " + p.pal.red.Render(l))
		}
		if r.ErrorFix != "" {
			for i, l := range wrap("fix: " + r.ErrorFix) {
				if i > 0 {
					l = "     " + l
				}
				add("  " + l)
			}
		}
		if len(r.ErrorDetail) > 0 {
			add("  " + p.st.Dim.Render("output:"))
			for _, l := range r.ErrorDetail {
				add("    " + p.st.Dim.Render(truncate(oneLine(l), max(inner-4, 10))))
			}
		}
	}

	// The actions that can run on the PR, by the predicate its keys check.
	acts := append(actionCard(boardActs, boardActRow(r, "", p.now)), hint{"esc", "back"})
	add("", p.st.Section.Render(p.g.headed("ACTIONS")))
	for _, l := range p.st.wrapHints(inner-2, acts...) {
		add("  " + l)
	}
	return lines
}

// snoozeSentence says until when r is snoozed, since when and by whom, and
// how to lift it: "Snoozed until 18:00 · set 15:58 by the board: no
// automatic review starts (z lifts it)".
func (p *prbPainter) snoozeSentence(r PRBoardRow) string {
	s := "Snoozed until " + untilClock(r.SnoozedUntil, p.now)
	if !r.SnoozedAt.IsZero() || r.SnoozedBy != "" {
		s += " · set"
		if !r.SnoozedAt.IsZero() {
			s += " " + factClock(p.now, r.SnoozedAt)
		}
		if r.SnoozedBy != "" {
			s += " by " + r.SnoozedBy
		}
	}
	return s + ": no automatic review starts (" + rowActDefs[actSnooze].key + " lifts it)"
}

// starLine is the card's line on a starred PR: when it was starred and the
// key that unstars it ("✪ starred 2h ago (* unstars)").
func (p *prbPainter) starLine(r PRBoardRow) string {
	s := "starred"
	if !r.StarredAt.IsZero() {
		if age := shortAge(max(p.now.Sub(r.StarredAt), 0)); age == "now" {
			s += " just now"
		} else {
			s += " " + age + " ago"
		}
	}
	return p.pal.yellow.Render(p.g.star) + " " + s + p.st.Dim.Render(" ("+rowActDefs[actStar].key+" unstars)")
}

// maxStalemateURLs is how many threads after the first the card lists.
const maxStalemateURLs = 4

// stalemateSentence says that magnum stopped arguing in the threads at urls
// and what the operator can do; the card lists the rest of the threads
// under it.
func stalemateSentence(urls []string) string {
	return StalemateWhat(urls) + "; decide it (r has the judge re-decide, A/C post your verdict)"
}

// StalemateWhat says that magnum stopped arguing in the threads at urls,
// naming the first: the card's NEEDS YOU (stalemateSentence) and the
// attention line `magnum status` and the dashboard give such a PR.
func StalemateWhat(urls []string) string {
	s := "magnum stopped arguing after two rebuttals in " + textx.Count(len(urls), "thread", "threads")
	if len(urls) > 0 && urls[0] != "" {
		s += ": " + urls[0]
		if len(urls) > 1 {
			s += "…"
		}
	}
	return s
}

// repliesSentence says that n replies on magnum's review wait for its judge
// (the LAST REVIEW cell's "↩n").
func (p *prbPainter) repliesSentence(n int) string {
	s := textx.Count(n, "reply", "replies") + " not re-decided yet"
	if p.g.mode == IconsASCII {
		return s
	}
	return p.g.reply + " " + s
}

// flagDismissedNote is what the card of a merged PR muted after it merged
// unreviewed says in place of the merged-unreviewed sentence.
const flagDismissedNote = "merged-unreviewed flag dismissed (M restores it)"

// autoSkipAuthorsKey is the setting a refusal of auto-approval names when
// the PR's author is on the list (engine's "the author is in
// auto_approve_skip_authors"), and autoNotAllowedAuthor the words of one
// whose author the allowlist that applies leaves out (engine's "the author
// is not in auto_approve_authors").
const (
	autoSkipAuthorsKey   = "auto_approve_skip_authors"
	autoNotAllowedAuthor = "not in auto_approve_authors"
)

// autoOffForAuthorLine is the card's line, in place of the refusal's
// sentence, when magnum does not approve r as the operator for its author:
// auto_approve_skip_authors lists it, or the auto_approve_authors that
// applies does not (A still approves it: the operator is the person its PRs
// wait for); "" otherwise.
func autoOffForAuthorLine(r PRBoardRow) string {
	switch {
	case r.AutoApproved != nil:
		return ""
	case strings.Contains(r.AutoRefused, autoSkipAuthorsKey):
		return "auto-approval: off for this author (" + autoSkipAuthorsKey + ")"
	case strings.Contains(r.AutoRefused, autoNotAllowedAuthor):
		return "auto-approval: off for this author (" + autoNotAllowedAuthor + ")"
	}
	return ""
}

// mergedUnreviewedSentence says that GitHub merged r before magnum reviewed
// its last push: when, the commit magnum reviewed last and the merged head.
func (p *prbPainter) mergedUnreviewedSentence(r PRBoardRow) string {
	when := "on GitHub"
	if !r.ClosedAt.IsZero() {
		when = r.ClosedAt.Local().Format("Jan 2 15:04") + " (" + HumanAgo(max(p.now.Sub(r.ClosedAt), time.Second)) + ")"
	}
	last := "never reviewed"
	if li := r.LastReview; li != nil && li.CommitSHA != "" {
		last = "last review on " + textx.ShortSHA(li.CommitSHA)
	}
	return fmt.Sprintf("Merged %s before magnum reviewed its last push: %s, merged head %s", when, last, cmp.Or(textx.ShortSHA(r.HeadSHA), "unknown"))
}

// sinceSentence says what changed since the review, with a second line
// when the counts are lower bounds.
func (p *prbPainter) sinceSentence(r PRBoardRow) []string {
	d := r.SinceReview
	if d == nil {
		return []string{p.st.Dim.Render("unknown: no compare yet")}
	}
	a, del := "+"+strconv.Itoa(d.Additions), p.g.minus+strconv.Itoa(d.Deletions) // exact in the card
	nums := textx.Count(d.Commits, "commit", "commits") + p.st.Dim.Render(" · ") + textx.Count(d.Files, "file", "files") +
		p.st.Dim.Render(" · ") + p.pal.add.Render(a) + " " + p.pal.del.Render(del)
	var s string
	switch {
	case isBaseDelta(d):
		s = nums + p.st.Dim.Render(" against the base branch: never reviewed")
	case d.Commits == 0 && d.Additions == 0 && d.Deletions == 0:
		s = p.st.OK.Render("nothing new") + p.st.Dim.Render(" since the reviewed head "+textx.ShortSHA(d.BaseSHA))
	default:
		s = nums + p.st.Dim.Render(" since the reviewed head "+textx.ShortSHA(d.BaseSHA))
	}
	switch {
	case isBaseDelta(d):
	case d.MergedBase != "":
		s += p.st.Dim.Render(" (excluding a merge of " + d.MergedBase + ")")
	case d.RawBase != "":
		s += p.st.Dim.Render(" (raw: including a merge of " + d.RawBase + ")")
	}
	if d.Truncated {
		return []string{s, p.st.Dim.Render("at least: GitHub truncated the compare")}
	}
	return []string{s}
}

// lastReviewSentence is who reviewed, the verdict, when and on which
// commit, with a second line when the head moved since.
func (p *prbPainter) lastReviewSentence(r PRBoardRow) []string {
	li := r.LastReview
	if li == nil {
		return []string{p.st.Dim.Render("none yet")}
	}
	glyph, _, long, vst := p.verdict(normVerdict(li.Event))
	who := p.loginStyle(li.Login, li.Mine).Render(orDash(li.Login))
	if p.isMine(li.Login, li.Mine) {
		who = p.pal.mine.Render(p.g.mine+" ") + who
	}
	s := who + "  " + vst.Render(glyph+" "+long)
	if !li.SubmittedAt.IsZero() {
		s += "  " + li.SubmittedAt.Local().Format("Jan 2 15:04") + p.st.Dim.Render(" · "+HumanAgo(max(p.now.Sub(li.SubmittedAt), time.Second)))
	}
	if li.CommitSHA != "" {
		s += p.st.Dim.Render("  on ") + textx.ShortSHA(li.CommitSHA)
	}
	if !li.Stale {
		return []string{s}
	}
	moved := "the head moved since"
	if r.HeadSHA != "" {
		moved = "the head moved to " + textx.ShortSHA(r.HeadSHA) + " since"
	}
	return []string{s, p.pal.yellow.Render(p.g.stale + " stale: " + moved)}
}

// reviewerTable lists every reviewer: login, verdict, when, on which
// commit and whether it is stale or requested.
func (p *prbPainter) reviewerTable(r PRBoardRow, inner int) []string {
	chipsOrder := slices.Clone(r.Reviewers)
	slices.SortStableFunc(chipsOrder, func(a, b ReviewerInfo) int {
		ma, mb := p.isMine(a.Login, a.Mine), p.isMine(b.Login, b.Mine)
		if ma != mb {
			if ma {
				return -1
			}
			return 1
		}
		return cmp.Compare(verdictRank(normVerdict(a.Verdict)), verdictRank(normVerdict(b.Verdict)))
	})
	cols := []column{{title: "LOGIN", min: 8}, {title: "VERDICT", min: 9}, {title: "SUBMITTED", min: 9, flex: true}, {title: "COMMIT", min: 7}, {title: "NOTE", min: 6, flex: true}}
	rows := make([][]string, len(chipsOrder))
	for i, v := range chipsOrder {
		verdict := normVerdict(v.Verdict)
		glyph, _, long, vst := p.verdict(verdict)
		if verdict == "pending" && v.Requested {
			long = "requested"
		}
		login := p.loginStyle(v.Login, v.Mine).Render(v.Login)
		if p.isMine(v.Login, v.Mine) {
			login = p.pal.mine.Render(p.g.mine+" ") + login
		}
		submitted := p.st.Dim.Render(p.g.dash)
		if !v.SubmittedAt.IsZero() {
			submitted = v.SubmittedAt.Local().Format("Jan 2 15:04") + p.st.Dim.Render(" · "+shortAge(max(p.now.Sub(v.SubmittedAt), 0)))
		}
		commit := p.st.Dim.Render(p.g.dash)
		if v.CommitSHA != "" {
			commit = textx.ShortSHA(v.CommitSHA)
			if r.HeadSHA != "" && !strings.HasPrefix(r.HeadSHA, v.CommitSHA) && !strings.HasPrefix(v.CommitSHA, r.HeadSHA) {
				commit = p.st.Dim.Render(commit)
			}
		}
		var notes []string
		if v.Stale {
			notes = append(notes, p.pal.yellow.Render(p.g.stale+" stale"))
		}
		if v.Requested {
			notes = append(notes, p.st.Dim.Render("review requested"))
		}
		rows[i] = []string{login, vst.Render(glyph + " " + long), submitted, commit, strings.Join(notes, p.st.Dim.Render(", "))}
	}
	widths := layoutColumns(cols, rows, inner, 2)
	out := []string{"  " + p.st.headerRow(cols, widths)}
	for _, row := range rows {
		out = append(out, "  "+renderRow(row, widths))
	}
	return out
}

// requestLines say when each reviewer was last asked for a review and by
// whom, newest first, mine starred ("Requested: ★ zhuravel by alice 2h ago ·
// bob by alice 3d ago"), wrapped under the label; none when the PR shows no
// request.
func (p *prbPainter) requestLines(r PRBoardRow, inner int) []string {
	if len(r.Requests) == 0 {
		return nil
	}
	label := p.st.Header.Render("Requested:") + " "
	indent := spaces(ansi.StringWidth(label))
	items := make([]string, len(r.Requests))
	for i, q := range r.Requests {
		item := p.loginStyle(q.To, q.Mine).Render(q.To)
		if p.isMine(q.To, q.Mine) {
			item = p.pal.mine.Render(p.g.mine+" ") + item
		}
		if q.By != "" {
			item += p.st.Dim.Render(" by ") + q.By
		}
		if !q.At.IsZero() {
			item += p.st.Dim.Render(" " + requestAgo(max(p.now.Sub(q.At), 0)))
		}
		items[i] = item
	}
	lines := flow(items, p.st.Dim.Render(p.g.sep), max(inner-2-ansi.StringWidth(label), 10))
	for i, l := range lines {
		if i == 0 {
			lines[i] = "  " + label + l
		} else {
			lines[i] = "  " + indent + l
		}
	}
	return lines
}

// requestAgo is how long ago a request was made, in words: "2h ago".
func requestAgo(d time.Duration) string {
	if s := shortAge(d); s != "now" {
		return s + " ago"
	}
	return "just now"
}

// timingParts are the round's stages and its total, styled: a running
// stage in the accent color, a failed one in red.
func (p *prbPainter) timingParts(t RoundTimings) []string {
	part := func(name string, d time.Duration, running, failed bool) string {
		v := StageDuration(d)
		switch {
		case running:
			v = p.st.Accent.Render(v + " running")
		case failed:
			v = p.pal.red.Render(v + " failed")
		}
		return p.st.Dim.Render(name+" ") + v
	}
	out := make([]string, 0, len(t.Stages)+1)
	for _, s := range t.Stages {
		out = append(out, part(s.Name, s.Duration, s.Running, s.Failed))
	}
	return append(out, part("total", t.Total, t.Running, false))
}

// notReviewedSentence explains a baseline PR on its card.
const notReviewedSentence = "Open before magnum began watching this repository, so magnum has not reviewed it. " +
	"A push, a review request for you or a posting identity, or R (fresh review) starts one."

// findingsLines say what the latest review concluded: the decision (and
// what was posted instead, when the repository only lets it comment, or that
// the approval is held for a full pass), the findings by priority with the
// simplifications, and the earlier findings.
// The nerd mode marks the decision with its verdict and each priority.
func (p *prbPainter) findingsLines(f FindingsInfo) []string {
	decision := map[string]string{
		"blocking":     "request changes",
		"non_blocking": "comment (nothing blocks the merge)",
		"clean":        "approve",
	}[f.Verdict]
	if decision == "" {
		decision = f.Verdict
	}
	want := map[string]string{"blocking": "REQUEST_CHANGES", "non_blocking": "COMMENT", "clean": "APPROVE"}[f.Verdict]
	line := "Decision: " + decision
	if p.g.rich {
		glyph, st := p.findingsVerdict(f.Verdict)
		line = st.Render(glyph) + " " + line
	}
	// Posted is a review state (COMMENTED), want a request's event (COMMENT):
	// normVerdict folds both, as the pipeline's normalizeEvent does. A review
	// that held its approval posts its clean verdict as a comment by design,
	// so it says so and offers no A, which would approve what the hold
	// postpones.
	switch {
	case f.Held:
		line += "; held: posted as a comment, the approval waits for the full pass"
	case f.Posted != "" && want != "" && normVerdict(f.Posted) != normVerdict(want):
		line += "; posted as " + strings.ToLower(strings.ReplaceAll(f.Posted, "_", " ")) +
			" (A approves, C requests changes)"
	}
	out := []string{line}
	var parts []string
	for i, n := range f.Counts {
		parts = append(parts, p.priorityStyle(i).Render(p.priorityMark(i))+fmt.Sprintf("P%d %d", i, n))
	}
	counts := strings.Join(parts, " · ")
	scissors := ""
	if p.g.rich {
		scissors = p.g.simplify + " "
	}
	switch f.Simplifications {
	case 0:
	case 1:
		counts += " · " + scissors + "1 simplification suggested"
	default:
		counts += fmt.Sprintf(" · %s%d simplifications suggested", scissors, f.Simplifications)
	}
	out = append(out, counts)
	if f.Fixed+f.Open+f.Answered > 0 {
		// The priorities of those still open, when the result gives them:
		// "3 still open (P1 P2×2)".
		var open []string
		if f.OpenCounts != nil {
			for i, n := range f.OpenCounts {
				if n > 0 {
					open = append(open, p.priorityCount(i, n))
				}
			}
		}
		still := strconv.Itoa(f.Open) + " still open"
		if len(open) > 0 {
			still += " (" + strings.Join(open, " ") + ")"
		}
		out = append(out, fmt.Sprintf("Earlier findings: %d fixed, %s, %d answered", f.Fixed, still, f.Answered))
	}
	return out
}

// ciLines say what the head's checks did: each workflow's counts (the
// whole run's when no workflow is known), the failed checks by name and
// the required checks' states, who requires them and, when one was
// skipped, why that matters. The nerd mode marks each state with its
// emoji.
func (p *prbPainter) ciLines(ci CIInfo) []string {
	mark := func(state string) string {
		if m := p.g.ciMark[normCI(state)]; m != "" {
			return m
		}
		l := p.ciLook(state)
		if l.glyph == "" {
			return ""
		}
		return l.glyphSt.Render(l.glyph)
	}
	counts := func(state, name string, passed, failed, pending, skipped, total int) string {
		if normCI(state) == "skipped" { // every check skipped: nothing ran
			m := p.g.ciMark["missing"]
			if m == "" {
				m = p.st.Dim.Render(p.g.ciMissing)
			}
			return marked(m, marked(name, p.st.Dim.Render("not run")))
		}
		s := fmt.Sprintf("%d/%d passed", passed, total)
		if failed > 0 {
			s += p.st.Dim.Render(p.g.sep) + p.pal.red.Render(fmt.Sprintf("%d failed", failed))
		}
		if pending > 0 {
			s += p.st.Dim.Render(p.g.sep) + p.pal.yellow.Render(fmt.Sprintf("%d pending", pending))
		}
		if skipped > 0 {
			s += p.st.Dim.Render(fmt.Sprintf("%s%d skipped", p.g.sep, skipped))
		}
		return marked(mark(state), marked(name, s))
	}
	var out []string
	for _, w := range ci.Workflows {
		name := w.Name
		if name == "" {
			name = "other checks"
		}
		out = append(out, counts(w.State, p.pal.bold.Render(name), w.Passed, w.Failed, w.Pending, 0, w.Total))
	}
	switch {
	case len(ci.Workflows) > 0:
	case ci.Total > 0:
		out = append(out, counts(ci.State, "", ci.Passed, ci.Failed, ci.Pending, ci.Skipped, ci.Total))
	default:
		out = append(out, p.st.Dim.Render("no checks"))
	}
	if len(ci.Failing) > 0 {
		names := ci.Failing
		if len(ci.Workflows) > 0 {
			names = failingNames(names)
		}
		out = append(out, p.pal.red.Render("Failed:")+" "+strings.Join(names, ", "))
		out = append(out, p.ciLinkLines(ci.Links, ci.Failing, names)...)
	}
	out = append(out, p.requiredLines(ci, mark)...)
	if ci.Blocked != "" {
		out = append(out, p.st.Warn.Render(ci.Blocked))
	}
	return out
}

// stagingDetails are the card's words for why a pushed env is not live
// yet (StagingInfo.Detail).
var stagingDetails = map[string]string{
	"ci_running":         "CI running",
	"ci_failed_ours":     "CI failed on this PR's changes",
	"ci_failed_not_ours": "CI failed, not on this PR's changes",
	"ci_runner_lost":     "CI's runner was lost (a spot interruption)",
	"waiting_jenkins":    "CI passed, waiting for Jenkins",
	// not_confirmed claims nothing of CI: ci.yml's run may not have been
	// read or started, which Why says.
	"not_confirmed": "no deployment confirms it",
}

// StagingSummary is s in the words of the card's STAGINGS block, without
// the env's name: its state, CI's or Jenkins' part of it, the head in the
// tip or how far behind (for an older head whose migrations are the
// head's, staging's words that they ran there: StagingInfo.Ran), and when
// it was deployed or pushed, relative to now ("pushed · CI running · head
// aaa1111 · pushed 3m ago").
func StagingSummary(s StagingInfo, now time.Time) string {
	return strings.Join(stagingParts(s, stagingStateWords(s), now), " · ")
}

// stagingStateWords is the first of s's words: its state.
func stagingStateWords(s StagingInfo) string {
	switch normCI(s.State) {
	case "latest":
		return "live"
	case "pushed":
		return "pushed"
	case "outdated":
		return "an older head"
	case "none":
		return "not there"
	}
	return "unknown"
}

// stagingParts are s's words, state first (as given).
func stagingParts(s StagingInfo, state string, now time.Time) []string {
	parts := []string{state}
	st := normCI(s.State)
	if d := stagingDetails[normCI(s.Detail)]; d != "" && st == "pushed" {
		parts = append(parts, d)
	}
	switch st {
	case "latest", "pushed":
		if s.InTip != "" {
			parts = append(parts, "head "+textx.ShortSHA(s.InTip))
		}
	case "outdated":
		if s.Ran != "" { // the head's migrations ran here: staging's words say what it holds
			parts = append(parts, s.Ran)
			break
		}
		if s.InTip != "" {
			parts = append(parts, textx.ShortSHA(s.InTip))
		}
		if s.Behind == 1 {
			parts = append(parts, "1 commit behind")
		} else if s.Behind > 1 {
			parts = append(parts, strconv.Itoa(s.Behind)+" commits behind")
		}
	}
	switch {
	case st == "latest" && !s.DeployedAt.IsZero():
		parts = append(parts, "deployed "+requestAgo(max(now.Sub(s.DeployedAt), 0)))
	case (st == "latest" || st == "pushed" || st == "outdated") && !s.PushedAt.IsZero():
		parts = append(parts, "pushed "+requestAgo(max(now.Sub(s.PushedAt), 0)))
	}
	return parts
}

// StagingDeploySummary is d in the words of the card's STAGINGS block,
// without its effect: its state ("not confirmed" for a done no deployment
// confirms), "by magnum" for the review daemon's own deploy (By auto), the
// step and phase of its last event, and how long ago that came ("running ·
// push begin · 3m ago").
func StagingDeploySummary(d StagingDeploy, now time.Time) string {
	state := cmp.Or(d.State, "unknown")
	if d.Unconfirmed {
		state = "not confirmed"
	}
	parts := []string{state}
	if d.By == StagingByAuto {
		parts = append(parts, "by magnum")
	}
	if d.Step != "" {
		parts = append(parts, strings.TrimSpace(d.Step+" "+d.Phase))
	}
	if !d.At.IsZero() {
		parts = append(parts, requestAgo(max(now.Sub(d.At), 0)))
	}
	return strings.Join(parts, " · ")
}

// StagingDeployWords are the lines under a deploy on the card and in
// `magnum staging`: its last event's words, then why it ended, once when
// they are the same (an end's event says its why), then what the resolver
// does for its conflict ("resolver try 1: ...", naming the agent's pane).
func StagingDeployWords(d StagingDeploy) []string {
	var out []string
	for _, w := range []string{d.Text, d.Why} {
		if w != "" && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	if d.Resolver != "" {
		out = append(out, "resolver "+d.Resolver)
	}
	return out
}

// StagingDeploysFolded says for each of ds whether it folds into one line
// (StagingFoldedLine) on the card and in `magnum staging`: a deploy that
// ended failed or cancelled, and that a later deploy of the same env and
// head follows, one whose last event came after its own. The later one
// speaks for the env then, whatever it is (running, failed too, done), so
// the earlier one's long words are not said again. A deploy that is not
// over, one that needs you, a done one and a deploy with no known head
// never fold. Only the views fold: the action log, `magnum staging --json`
// and engine.StagingDeploysOf keep every record.
func StagingDeploysFolded(ds []StagingDeploy) []bool {
	out := make([]bool, len(ds))
	for i, d := range ds {
		if d.Head == "" || (d.State != "failed" && d.State != "cancelled") {
			continue
		}
		out[i] = slices.ContainsFunc(ds, func(o StagingDeploy) bool {
			return o.Effect != d.Effect && o.Env == d.Env && o.Head == d.Head && o.At.After(d.At)
		})
	}
	return out
}

// StagingFoldedLine is the one line of a deploy that StagingDeploysFolded
// folds: its effect and that an earlier try ended, "deploy <effect>: an
// earlier try failed" (or "was cancelled").
func StagingFoldedLine(d StagingDeploy) string {
	end := "failed"
	if d.State == "cancelled" {
		end = "was cancelled"
	}
	return "deploy " + d.Effect + ": an earlier try " + end
}

// stagingDeployStyle is how a deploy's line is drawn: a live one as
// pending, a failed one as a failure, a done one as passed when a
// deployment confirms it and as pending when none does, the rest dim.
func (p *prbPainter) stagingDeployStyle(d StagingDeploy) lipgloss.Style {
	switch {
	case d.Live || (d.State == "done" && d.Unconfirmed):
		return p.pal.yellow
	case d.State == "failed" || d.State == "needs you":
		return p.pal.red
	case d.State == "done":
		return p.pal.green
	}
	return p.st.Dim
}

// stagingLines are the card's STAGINGS block, width cells wide: per env
// its glyph, its name and its words (stagingParts); under it, why it
// cannot be told (a stale read's age drawn at paint time:
// waits.ShownWhy), what magnum's own deploy does with the head there
// (StagingAutoWords) and the CI run's page, then each of the env's deploys
// (ds, stagingDeployLines).
func (p *prbPainter) stagingLines(ss []StagingInfo, ds []StagingDeploy, width int) []string {
	nameW := 0
	for _, s := range ss {
		nameW = max(nameW, ansi.StringWidth(s.Env))
	}
	indent := spaces(ansi.StringWidth(p.g.stage["live"]) + 1 + nameW + 2)
	var out []string
	for _, s := range ss {
		word, st, words := p.stagingLook(s)
		parts := stagingParts(s, st.Render(words), p.now)
		out = append(out, st.Render(p.g.stage[word])+" "+s.Env+spaces(nameW-ansi.StringWidth(s.Env))+"  "+
			strings.Join(parts, p.st.Dim.Render(p.g.sep)))
		for _, words := range []string{waits.ShownWhy(s.Why, s.ReadAt, p.now), StagingAutoWords(s)} {
			if words == "" {
				continue
			}
			for l := range strings.SplitSeq(lipgloss.NewStyle().Width(max(width-len(indent), 10)).Render(words), "\n") {
				out = append(out, indent+p.st.Dim.Render(strings.TrimRight(l, " ")))
			}
		}
		if s.RunURL != "" {
			out = append(out, indent+"run "+p.st.Accent.Render(s.RunURL))
		}
		out = append(out, p.stagingDeploysLines(slices.DeleteFunc(slices.Clone(ds), func(d StagingDeploy) bool { return d.Env != s.Env }), indent, width)...)
	}
	return out
}

// stagingDeploysLines are the lines of ds, one env's or a PR's deploys, each
// after indent, its words wrapped within width cells: a deploy that a later
// one supersedes (StagingDeploysFolded) as the one dim line
// StagingFoldedLine says, the others as stagingDeployLines draws them.
func (p *prbPainter) stagingDeploysLines(ds []StagingDeploy, indent string, width int) []string {
	var out []string
	folded := StagingDeploysFolded(ds)
	for i, d := range ds {
		if folded[i] {
			out = append(out, indent+p.st.Dim.Render(StagingFoldedLine(d)))
			continue
		}
		out = append(out, p.stagingDeployLines(d, indent, width)...)
	}
	return out
}

// stagingDeployLines are deploy d's lines in a STAGINGS block, each after
// indent, its words wrapped within width cells: its effect and words
// (StagingDeploySummary), its last event's words or why it ended, and its
// CI run's page. The board's card draws them under their env, the factory
// screen's task card under its STAGINGS line.
func (p *prbPainter) stagingDeployLines(d StagingDeploy, indent string, width int) []string {
	out := []string{indent + p.stagingDeployStyle(d).Render("deploy "+d.Effect+": "+StagingDeploySummary(d, p.now))}
	for _, words := range StagingDeployWords(d) {
		for l := range strings.SplitSeq(lipgloss.NewStyle().Width(max(width-len(indent)-2, 10)).Render(words), "\n") {
			out = append(out, indent+"  "+p.st.Dim.Render(strings.TrimRight(l, " ")))
		}
	}
	if d.RunURL != "" {
		out = append(out, indent+"  run "+p.st.Accent.Render(d.RunURL))
	}
	return out
}

// ciLinksShown bounds the failed jobs' pages a CI section lists; a last
// line counts the rest.
const ciLinksShown = 5

// ciLinkLines are the failed jobs' pages under the Failed line, one a
// line: each named as that line names it (shown[i] for failing[i]), at
// most ciLinksShown and a line that counts the rest.
func (p *prbPainter) ciLinkLines(links []CheckLink, failing, shown []string) []string {
	var out []string
	for i, l := range links {
		if i == ciLinksShown {
			out = append(out, p.st.Dim.Render(fmt.Sprintf("  +%d more", len(links)-i)))
			break
		}
		name := l.Name
		if j := slices.Index(failing, name); j >= 0 && j < len(shown) {
			name = shown[j]
		}
		out = append(out, "  "+name+" "+p.st.Accent.Render(l.URL))
	}
	return out
}

// requiredLines are the required checks' states with who requires them
// and, when one was skipped, why that matters; none without required
// checks.
func (p *prbPainter) requiredLines(ci CIInfo, mark func(string) string) []string {
	if len(ci.Required) == 0 {
		return nil
	}
	var out []string
	items := make([]string, len(ci.Required))
	skipped := false
	for i, c := range ci.Required {
		l := p.ciLook(c.State)
		text := orDash(c.Name) + " " + orDash(l.word)
		if n := c.Count(); n != "" {
			text += " " + n
		}
		items[i] = marked(mark(c.State), l.textSt.Render(text))
		skipped = skipped || normCI(c.State) == "skipped"
	}
	line := "Required: " + strings.Join(items, p.st.Dim.Render(p.g.sep))
	if src := map[string]string{"github": "GitHub", "config": "config"}[normCI(ci.RequiredSource)]; src != "" {
		line += p.st.Dim.Render(" (required by " + src + ")")
	}
	out = append(out, line)
	if skipped {
		out = append(out, p.st.Dim.Render("(GitHub accepts a skipped required check; a cancelled dependency skips it)"))
	}
	return out
}

// failingNames are the failed checks' names, without their workflow
// ("CI / rspec (3)" is "rspec (3)") when one workflow holds them all: its
// line above says which.
func failingNames(names []string) []string {
	wf, _, ok := strings.Cut(names[0], " / ")
	for _, n := range names {
		if !ok || !strings.HasPrefix(n, wf+" / ") {
			return names
		}
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = strings.TrimPrefix(n, wf+" / ")
	}
	return out
}

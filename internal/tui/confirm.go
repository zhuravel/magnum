package tui

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/textx"
)

// pendingAction is an action waiting for y/N in the footer. The review
// keys, release, abort, ignore, mute, unmute and the verdicts ask first (see
// actionQuestion): a review round runs for minutes and posts to GitHub, so
// a stray key must not start one.
type pendingAction struct {
	question string     // what will happen, ending in "?"
	what     string     // the action's label while it runs ("fresh review talkable#7")
	target   string     // the PR (or slot) it acts on
	fn       actionFunc // runs on y
	// wrap: the question wraps over the footer's lines instead of being
	// cut at the screen's edge (askLines), since y answers all it names:
	// a staging deploy's migrations and its warning, which comes last.
	wrap bool
	// keys are the keys the question names after its y/N; "" for
	// confirmKeys (the factory screen's plans name their own).
	keys string
}

// confirms reports whether k answers yes to a pending action. Only y
// does: enter cancels like any other key, so a stray R followed by a
// habitual enter starts nothing.
func confirms(k string) bool { return k == "y" || k == "Y" }

const (
	confirmYN   = " y/N"
	confirmKeys = "y confirms, any other key cancels"
)

// confirmLine is a pending question in width cells: the question (cut to
// fit, so "y/N" always shows), then the keys when there is room.
func (st styles) confirmLine(question string, width int) string {
	return st.confirmLineAs(question, "", width)
}

// confirmLineAs is confirmLine naming keys after the y/N ("" for
// confirmKeys): their first form that fits, the forms split by "|", the
// fullest first.
func (st styles) confirmLineAs(question, keys string, width int) string {
	q := question
	if width > 0 {
		q = truncate(question, max(width-len(confirmYN), 1))
	}
	line := st.Warn.Render(q + confirmYN)
	for form := range strings.SplitSeq(cmp.Or(keys, confirmKeys), "|") {
		if width <= 0 || ansi.StringWidth(q)+len(confirmYN)+2+ansi.StringWidth(form) <= width {
			return line + "  " + st.Dim.Render(form)
		}
	}
	return line
}

// askLines is the pending question q in width cells over at most room
// lines: the one line of confirmLine, or, for a question that wraps and
// does not fit, its words over as many lines as it needs, "y/N" ending the
// last (only a question longer than room lines is cut, at the end of the
// last). The caller puts the lines before the last above its footer.
func (st styles) askLines(q *pendingAction, width, room int) []string {
	if !q.wrap || width <= 0 || ansi.StringWidth(q.question)+len(confirmYN) <= width {
		return []string{st.confirmLineAs(q.question, q.keys, width)}
	}
	lines := wrapText(q.question, width-len(confirmYN), max(room, 1))
	if len(lines) == 0 {
		return []string{st.confirmLineAs(q.question, q.keys, width)}
	}
	out := make([]string, len(lines))
	for i, l := range lines[:len(lines)-1] {
		out[i] = st.Warn.Render(truncate(strings.TrimRight(l, " "), width))
	}
	out[len(out)-1] = st.confirmLineAs(strings.TrimRight(lines[len(lines)-1], " "), q.keys, width)
	return out
}

// askAbove is the pending question's lines above the footer's last line
// (askLines; none when it fits on one), each after indent, and the last;
// room is how many lines the question may take in all.
func (b *actionBar) askAbove(st styles, width, room int, indent string) (above []string, last string) {
	if b.confirm == nil {
		return nil, ""
	}
	lines := st.askLines(b.confirm, width, room)
	for _, l := range lines[:len(lines)-1] {
		above = append(above, indent+l)
	}
	return above, lines[len(lines)-1]
}

// reviewQuestion asks before a review round of ref: what the variant
// does, then facts, what is known about the PR (may be empty).
func reviewQuestion(ref string, o ReviewOpts, facts string) string {
	var q string
	switch {
	case o.Fresh:
		q = "Fresh review of " + ref + " in new agent sessions"
	case o.Simplify:
		q = "Simplify review of " + ref
	default:
		q = "Review " + ref + " now"
	}
	if o.Simplify {
		q += ", also running the simplify role"
	}
	if facts != "" {
		q += " (" + facts + ")"
	}
	return q + "?"
}

// repliesQuestion asks before the judge alone re-decides the n replies on
// magnum's review of ref (a reply round on the reviewed head, what r does on a
// row with replies waiting), then facts as reviewQuestion does.
func repliesQuestion(ref string, n int, facts string) string {
	q := "Judge re-decides " + textx.Count(n, "reply", "replies") + " on " + ref + " now (judge only"
	if facts != "" {
		q += "; " + facts
	}
	return q + ")?"
}

// postMergeQuestion asks before a post-merge review of ref, a PR GitHub
// merged before magnum reviewed its last push: what the variant does, and
// that the review only comments (there is nothing left to approve or block).
func postMergeQuestion(ref string, o ReviewOpts) string {
	switch {
	case o.Fresh:
		return "Fresh post-merge review of " + ref + " in new agent sessions (comment only)?"
	case o.Simplify:
		return "Post-merge review of " + ref + ", also running the simplify role (comment only)?"
	}
	return "Post-merge review " + ref + " (comment only)?"
}

// releaseQuestion asks before handing back target's slot.
func releaseQuestion(target string) string {
	return "Release " + target + ": hand back its slot now, sessions parked and worktree reset?"
}

// OpenRestoreQuestion asks before an open restores ref in a slot (the board's
// o, `magnum open` on a terminal): the role it opens has no live pane, so
// the daemon claims a slot, resumes the sessions and holds the PR for hold
// ([daemon] open_hold; 0 pins it until `magnum unpin`, OpenHoldPhrase).
func OpenRestoreQuestion(ref string, hold time.Duration) string {
	return "Restore " + ref + " in a slot to read it? It holds the PR " + OpenHoldPhrase(hold) + "."
}

// OpenHoldPhrase is how long a restore by `magnum open` holds the PR, as
// its question says it: "until 30 minutes after your last input" for an
// open_hold of 30m, "until you unpin it" for 0, a lasting pin.
func OpenHoldPhrase(hold time.Duration) string {
	if hold <= 0 {
		return "until you unpin it"
	}
	return "until " + textx.DurationWords(hold) + " after your last input"
}

// verdictQuestion asks before posting the reviewer's verdict on ref: it
// says on which head (at, the commit the daemon posts on: actRow.verdictHead)
// and what magnum's review f concluded, its new findings and the earlier ones
// still open (the FINDINGS cell's "3 open"), so the decision is an informed
// one. A head that moved past the reviewed one is refused before asking
// (actionRefusal): the screens cannot pass --force. as names the operator's
// own account an approval goes as on a row GitHub blocks on them ("" = the
// PR's posting identity): their approval is the one that counts, and with
// lift it lifts their own changes request.
func verdictQuestion(ref string, approve bool, at string, f *FindingsInfo, as string, lift bool) string {
	verb := "Request changes on"
	if approve {
		verb = "Approve"
	}
	q := verb + " " + ref
	if at != "" {
		q += " at " + textx.ShortSHA(at)
	}
	var says []string
	if as != "" {
		q += " as " + as
		counts := "Your approval counts"
		if lift {
			counts += " and lifts your ✗"
		}
		says = append(says, counts)
	}
	if f != nil {
		says = append(says, "magnum found "+verdictFound(f))
	}
	if len(says) == 0 {
		return q + "?"
	}
	return q + "? " + strings.Join(says, "; ")
}

// verdictFound is what magnum's review f found, as the verdict questions
// say it: its new findings by priority and the earlier ones still open.
func verdictFound(f *FindingsInfo) string {
	var parts []string
	for i, n := range f.Counts {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d P%d", n, i))
		}
	}
	found := "no findings"
	switch {
	case len(parts) > 0:
		found = strings.Join(parts, ", ")
	case f.Open > 0:
		found = "no new findings"
	}
	if f.Open > 0 {
		found += "; " + textx.Count(f.Open, "earlier finding", "earlier findings") + " still open"
	}
	return found
}

// unmuteIgnoredQuestion asks before unmuting a PR `magnum ignore` muted,
// which undoes the ignore.
func unmuteIgnoredQuestion(ref string) string {
	return "Unmute " + ref + ": stop ignoring it and review it on its next push?"
}

// muteQuestion asks before muting (or unmuting) ref, a PR that is open.
func muteQuestion(ref string, mute bool) string {
	if mute {
		return "Mute " + ref + ": stop automatic reviews of it?"
	}
	return "Unmute " + ref + ": resume automatic reviews of it?"
}

// muteAct is what M means on a PR, given what GitHub says of it.
type muteAct int

const (
	muteAsk     muteAct = iota // an open PR: stop its automatic reviews (muteQuestion)
	muteDismiss                // merged before its last push was reviewed: dismiss that flag
	muteRestore                // flag dismissed by a mute: restore it with an unmute
	muteNothing                // merged or closed with no flag to dismiss or restore
)

// muteActFor says what M does on a PR whose GitHub state is ghState (any
// case; "" = not known, treated as open), flagged merged unreviewed or
// muted with that flag dismissed. A merged or closed PR gets no automatic
// reviews, so asking to stop them is meaningless: muting it means dismissing
// the flag, and state (merged or closed) names it for the flash of
// muteNothing.
func muteActFor(ghState string, flagged, dismissed bool) (act muteAct, state string) {
	state = strings.ToLower(strings.TrimSpace(ghState))
	switch {
	case state != "merged" && state != "closed":
		return muteAsk, ""
	case flagged:
		return muteDismiss, state
	case dismissed:
		return muteRestore, state
	}
	return muteNothing, state
}

// dismissFlagQuestion asks before muting a PR GitHub merged before magnum
// reviewed its last push, which dismisses the merged-unreviewed flag.
func dismissFlagQuestion(ref string) string {
	return "Dismiss the merged-unreviewed flag on " + ref + "? (r still runs a post-merge review)"
}

// restoreFlagQuestion asks before unmuting a merged PR whose flag a mute
// dismissed.
func restoreFlagQuestion(ref string) string {
	return "Restore the merged-unreviewed flag on " + ref + "?"
}

// nothingToMute is the flash for M on a merged or closed PR with no flag to
// dismiss or restore; state is "merged" or "closed".
func nothingToMute(ref, state string) string {
	return ref + " is " + state + ": nothing to mute"
}

// boardReviewFacts says what a review of the board row would look at:
// the commits since the last review ("no new commits" when the head is
// the reviewed one), that review, then the head. The commit count comes
// first so a narrow footer cuts the details, not the news.
func boardReviewFacts(r PRBoardRow, now time.Time) string {
	head := prefixed("head ", textx.ShortSHA(r.HeadSHA))
	lr := r.LastReview
	if lr == nil || (lr.CommitSHA == "" && lr.SubmittedAt.IsZero() && lr.Login == "") {
		return joinFacts("not reviewed yet", head)
	}
	when := ""
	if !lr.SubmittedAt.IsZero() {
		when = " " + HumanAgo(max(now.Sub(lr.SubmittedAt), time.Second))
	}
	if lr.Login != "" {
		when += " by " + lr.Login
	}
	if head != "" && sameSHA(r.HeadSHA, lr.CommitSHA) {
		return "no new commits since " + head + " was reviewed" + when
	}
	last := "the last review" + prefixed(" of ", textx.ShortSHA(lr.CommitSHA)) + when
	d := r.SinceReview
	if d != nil && d.Base != "reviewed" {
		d = nil // a delta from the base branch says nothing about the review
	}
	switch {
	case d != nil && d.Commits <= 0:
		return joinFacts("no new commits since "+last, head)
	case d != nil:
		n := textx.Count(d.Commits, "commit", "commits")
		if d.Truncated {
			n = "at least " + n
		}
		return joinFacts(n+" since "+last, head)
	case head != "" && lr.CommitSHA != "":
		return joinFacts("new commits since "+last, head)
	}
	return joinFacts("last review"+prefixed(" of ", textx.ShortSHA(lr.CommitSHA))+when, head)
}

// ReviewFacts is what the y/N question before a review says about a PR on
// the dashboard and in the picker (the board reads its own rows): the
// head, the last reviewed head and the commits since it.
type ReviewFacts struct {
	HeadSHA     string
	ReviewedSHA string    // the last reviewed head; "" when never reviewed
	ReviewedAt  time.Time // zero when unknown
	ReviewedBy  string    // who posted that review; "" when unknown
	// SinceReview is what changed since ReviewedSHA (Base "reviewed");
	// nil when unknown, e.g. not counted yet for the current head.
	SinceReview *ReviewDelta
}

// reviewFacts says what a review of a PR in state would look at: f's
// commits since the last review when known, else what the state tells.
func reviewFacts(state, next string, f *ReviewFacts, now time.Time) string {
	if f == nil {
		return stateReviewFacts(state, next)
	}
	r := PRBoardRow{HeadSHA: cleanText(f.HeadSHA), SinceReview: f.SinceReview}
	if f.ReviewedSHA != "" || !f.ReviewedAt.IsZero() {
		r.LastReview = &ReviewInfo{Login: cleanText(f.ReviewedBy), SubmittedAt: f.ReviewedAt, CommitSHA: cleanText(f.ReviewedSHA)}
	}
	return boardReviewFacts(r, now)
}

// stateReviewFacts says what magnum's state tells about a review, for the
// dashboard and the picker when they know no heads. state may
// carry the picker's flags ("reviewed,pinned"); next is the dashboard's
// "what happens next", added where the state alone says little.
func stateReviewFacts(state, next string) string {
	s, _, _ := strings.Cut(state, ",")
	var f string
	switch s = normState(s); s {
	case "":
		return next
	case "reviewed":
		return "no new commits since the last review"
	case "rereview_pending":
		f = "reviewed before, re-review pending"
	case "queued":
		f = "not reviewed yet, queued"
	case "baseline":
		f = "not reviewed yet, baseline: waiting for a new push"
	case "new":
		f = "not in magnum yet"
	default:
		f = "state " + s
	}
	return joinFacts(f, prefixed("next: ", next))
}

// sameSHA reports whether a and b name the same commit (either may be
// abbreviated to 7 or more characters).
func sameSHA(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	switch {
	case a == "" || b == "":
		return false
	case len(a) < 7 || len(b) < 7:
		return a == b
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// prefixed is p+s, or "" when s is empty.
func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// joinFacts joins the non-empty facts with commas.
func joinFacts(facts ...string) string {
	var out []string
	for _, f := range facts {
		if f != "" {
			out = append(out, f)
		}
	}
	return strings.Join(out, ", ")
}

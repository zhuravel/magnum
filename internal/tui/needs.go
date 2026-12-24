package tui

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/needyou"
)

// What waits on you, at the top of both screens (DECISIONS "A red line at
// the top of both screens says what waits on you"): the PR board and the
// factory screen draw needyou's List, the one both daemons' waits make, in
// one line right under their title on every view, red and bold while
// anything waits ("▲ 11 WAIT ON YOU · oldest 7h12m: example/shop#7 Upgrade
// Alpine… · your call (fix) · n jumps to it"), dim when nothing does. A
// screen without the list (a source that gives none) draws no line.

// ReviewNeeds is what the review daemon's registry says waits on you, of
// the board's rows (all of them: the source's, before any scope), one item
// per open PR for what the board marks on it as needing you
// (TestEveryRowTheBoardMarksAsNeedingYouHasAnItem holds them together), the
// first of: an attention no fixer works on or has in line (since magnum
// raised it), flagged by Codex or not, in its kind's fixed words with the
// kind as the item's Cause (attentionWaits), a stalemate the board shows (arguedShown) that no fixer works
// on or has in line (since magnum flagged it), your own PR's fresh verdict
// that needs you (since the verdict began), its staging deploy before the
// merge (DeployNeedsYou: likewise), and magnum's approval that needs yours
// (the state cell's "needs you", needsMeShown: since magnum's review), each
// about its title without its tracker key (needyou.Topic, the board's
// issue key named); a start the row does not know is its last activity,
// but for an attention or a stalemate, which has none then (never the
// row's last write, which every poll moves).
func ReviewNeeds(rows []PRBoardRow) []needyou.Item {
	var out []needyou.Item
	for _, r := range rows {
		if !strings.EqualFold(r.GHState, "OPEN") {
			continue
		}
		wait, words, since, ok := reviewWait(r)
		if !ok {
			continue
		}
		cause := ""
		if attentionWaits(r) {
			cause = waitCause(r)
		}
		repo := r.Owner + "/" + r.Repo
		if r.Owner == "" || r.Repo == "" {
			repo, _, _ = strings.Cut(r.Ref, "#")
		}
		key := fmt.Sprintf("%s#%d", repo, r.Number)
		out = append(out, needyou.Item{Key: key, Kind: needyou.KindPR, Line: key + " " + wait, Wait: wait,
			Words: key + " needs you: " + words, Repo: repo, PR: r.Number, Since: since.UTC(), Topic: needyou.Topic(r.Title, r.Issue),
			Cause: cause})
	}
	return out
}

// attentionWaits reports whether open PR r is in needs_attention and waits
// on you: no fixer works on it nor has it in line. A Codex flag on it
// changes nothing: the state cell then shows the flag alone, so the list is
// what says that the PR is stuck.
func attentionWaits(r PRBoardRow) bool {
	return normState(rowState(r)) == "needs_attention" && !fixingShown(r) && r.FixHeld == ""
}

// waitCause is the kind of r's attention, the item's Cause: the
// recorded one, else a held review's, else the general one.
func waitCause(r PRBoardRow) string {
	if r.HeldReview != "" {
		return attention.KindReviewHeld
	}
	return cmp.Or(r.AttentionKind, attention.KindNoReview)
}

// WaitNeedsAttention starts home's words of a PR in needs_attention
// (yoursOf).
const WaitNeedsAttention = needyou.NeedsAttention

// reviewWait is what of row r waits on you (ReviewNeeds), as the board's
// state cell and its open tag mark it: its short wait, its words and since
// when (ReviewNeeds's doc); ok is false when nothing does. A fixer at work
// shows its pill in place of the state's, and one in line takes the
// attention or the stalemate (the factory screen's heldFixWait), so
// neither waits on you. A mute leaves the attention pill, and the wait, as
// home leaves your own muted PR's in NEEDS YOU.
func reviewWait(r PRBoardRow) (wait, words string, since time.Time, ok bool) {
	fresh := r.Open != nil && !r.Open.Stale
	taken := fixingShown(r) || r.FixHeld != ""
	pill := !fixingShown(r) && !flagShown(r) // the state cell shows the PR's own state or needs-you pill
	switch {
	case attentionWaits(r) && r.HeldReview != "": // held_review.go
		return HeldReviewWait(r.HeldReview), "magnum: " + cmp.Or(r.LastError, HeldReviewWait(r.HeldReview)), r.AttentionSince, true
	case attentionWaits(r):
		return needyou.AttentionWait(waitCause(r)), "magnum: " + cmp.Or(r.LastError, "needs attention"), r.AttentionSince, true
	case pill && arguedShown(r) && !needsMeShown(r) && !taken:
		return "stalemate", StalemateWhat(r.Stalemate), r.StalemateSince, true
	case fresh && r.Open.Verdict == "needs_you":
		return "your move", cmp.Or(r.Open.Why, "your own PR needs you"), cmp.Or(r.Open.Since, r.ActivityAt), true
	case r.DeployNeedsYou():
		return "deploy first", r.DeployFirst, cmp.Or(r.Open.Since, r.ActivityAt), true
	case pill && needsMeShown(r) && r.NeedsMe == NeedsMeLift:
		return "lift your ✗", "magnum approved; only your changes request blocks it", cmp.Or(reviewedAt(r), r.ActivityAt), true
	case pill && needsMeShown(r):
		return "your approval", cmp.Or(r.NeedsMeReason, "magnum approved; GitHub needs your approval"), cmp.Or(reviewedAt(r), r.ActivityAt), true
	}
	return "", "", time.Time{}, false
}

// reviewedAt is when magnum's latest review of r came; zero when unknown.
func reviewedAt(r PRBoardRow) time.Time {
	if r.LastReview == nil {
		return time.Time{}
	}
	return r.LastReview.SubmittedAt
}

// needsLines is how many lines the waits line takes: one when the screen
// has the list, none without it.
func needsLines(l *needyou.List) int {
	if l == nil {
		return 0
	}
	return 1
}

// waitsMark is the waits line's mark: ▲, or "!" in ASCII.
func waitsMark(g glyphs) string {
	if g.mode == IconsASCII {
		return g.errMark
	}
	return g.up
}

// homeUnreadNote is what the waits line says of a list whose home was not
// read in full (needyou.List.HomeUnread), reviewUnreadNote of one whose
// review daemon's rows were not read (needyou.List.Review false).
const (
	homeUnreadNote   = "the factory's home not read"
	reviewUnreadNote = "magnum's registry not read"
)

// leadWord is what the first of items is: "oldest", or "first" when only
// you can end it, which puts it before older waits.
func leadWord(items []needyou.Item) string {
	if len(items) > 0 && items[0].MustAct() {
		return "first"
	}
	return "oldest"
}

// waitsLine is the line under the title that says what waits on you (the
// file's doc), width cells wide at most: the count and how long the list's
// first item (leadWord) has waited first, then its name (its key, or its task's), what it is
// about, its short wait with its lane, and hint (what the screen's key does
// with it, or where it is) last; what does not fit goes in that order from
// the end, the topic cut before it goes, and the line never wraps. A count
// that may miss the review daemon's waits or home's says so right after
// it. Its text is cleaned
// (it names PR titles and the daemons' words). Nothing waits: one dim line,
// which says too which part of the list was not read.
func waitsLine(st styles, g glyphs, l needyou.List, now time.Time, width int, hint string) string {
	first, ok := l.Oldest()
	if !ok {
		text := " nothing waits on you"
		var unread []string
		if !l.Factory {
			unread = append(unread, "the factory daemon's list not read")
		}
		if !l.Review {
			unread = append(unread, reviewUnreadNote)
		}
		if l.HomeUnread {
			unread = append(unread, homeUnreadNote)
		}
		if len(unread) > 0 {
			text += g.sep + strings.Join(unread, g.sep)
		}
		return st.Dim.Render(truncate(text, width))
	}
	n := l.Len()
	head := " " + waitsMark(g) + " " + fmt.Sprintf("%d WAIT ON YOU", n)
	if n == 1 {
		head = " " + waitsMark(g) + " 1 WAITS ON YOU"
	}
	var unread []string // the parts the count may miss
	if !l.Review {
		unread = append(unread, reviewUnreadNote)
	}
	if l.HomeUnread {
		unread = append(unread, homeUnreadNote)
	}
	if len(unread) > 0 {
		head += " (" + strings.Join(unread, ", ") + ")"
	}
	age := ""
	if !first.Since.IsZero() {
		age = HumanDuration(now.Sub(first.Since))
	}
	lead := leadWord(l.Items)
	if n == 1 {
		lead = "for"
	}
	switch {
	case age != "":
		lead += " " + age + ": "
	case n == 1:
		lead = ""
	default:
		lead += ": "
	}
	name, wait := first.Parts()
	name, wait = cleanText(name), cleanText(wait)
	if lane := first.Lane(); lane != "" && wait != "" {
		wait += " (" + lane + ")"
	}
	topic := cleanText(first.Topic)
	hint = cleanText(hint)
	build := func(topic string, withWait, withHint bool) string {
		s := head + g.sep + lead + name
		if topic != "" {
			s += " " + topic
		}
		if withWait && wait != "" {
			s += g.sep + wait
		}
		if withHint && hint != "" {
			s += g.sep + hint
		}
		return s
	}
	fits := func(s string) bool { return width <= 0 || ansi.StringWidth(s) <= width }
	text := build(topic, true, true)
	if !fits(text) {
		text = build(topic, true, false)
	}
	if !fits(text) && topic != "" {
		// The topic gives way before the wait goes: cut to what is left.
		room := width - ansi.StringWidth(build("", true, false)) - 1
		if room >= 8 {
			text = build(truncate(topic, room), true, false)
		} else {
			text = build("", true, false)
		}
	}
	return st.Err.Render(truncate(text, width))
}

// waitsLineWith is waitsLine with snooze ("nudges snoozed till 14:30",
// nudgeSnoozeText; "" for none) after its hint: the hint goes first when
// the line does not fit, then the snooze, then as waitsLine cuts. Nothing
// waits: the dim line ends with it.
func waitsLineWith(st styles, g glyphs, l needyou.List, now time.Time, width int, hint, snooze string) string {
	if snooze == "" {
		return waitsLine(st, g, l, now, width, hint)
	}
	if _, ok := l.Oldest(); !ok {
		return st.Dim.Render(truncate(ansi.Strip(waitsLine(st, g, l, now, 0, ""))+g.sep+snooze, width))
	}
	tries := []string{snooze}
	if h := strings.TrimSpace(hint); h != "" {
		tries = []string{h + g.sep + snooze, snooze}
	}
	for _, h := range tries {
		if width <= 0 || ansi.StringWidth(ansi.Strip(waitsLine(st, g, l, now, 0, h))) <= width {
			return waitsLine(st, g, l, now, width, h)
		}
	}
	return waitsLine(st, g, l, now, width, hint)
}

// needsPRKey is the PR of a ref ("owner/name#4512") as needyou.PRKey says
// it; "" for a ref that names none.
func needsPRKey(ref string) string {
	repo, num, ok := strings.Cut(ref, "#")
	var n int
	if !ok || repo == "" {
		return ""
	}
	if _, err := fmt.Sscanf(num, "%d", &n); err != nil || n <= 0 {
		return ""
	}
	return needyou.PRKey(repo, n)
}

package tui

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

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
// per open PR, the first of: an attention no fixer works on (since magnum
// changed its row), a thread magnum stopped arguing in that no fixer works
// on (likewise), your own PR's fresh verdict that needs you (since the
// verdict began), its staging deploy before the merge (DeployNeedsYou:
// likewise), and magnum's approval that needs yours on GitHub (the state
// cell's "needs you", needsMeShown: since magnum's review), each about its
// title (needyou.Topic); a start the row does not know is its last activity.
func ReviewNeeds(rows []PRBoardRow) []needyou.Item {
	var out []needyou.Item
	for _, r := range rows {
		if !strings.EqualFold(r.GHState, "OPEN") || r.Draft {
			continue
		}
		wait, words, since, ok := reviewWait(r)
		if !ok {
			continue
		}
		repo := r.Owner + "/" + r.Repo
		if r.Owner == "" || r.Repo == "" {
			repo, _, _ = strings.Cut(r.Ref, "#")
		}
		key := fmt.Sprintf("%s#%d", repo, r.Number)
		out = append(out, needyou.Item{Key: key, Kind: needyou.KindPR, Line: key + " " + wait, Wait: wait,
			Words: key + " needs you: " + words, Repo: repo, PR: r.Number, Since: cmp.Or(since, r.ActivityAt).UTC(),
			Topic: needyou.Topic(r.Title)})
	}
	return out
}

// reviewWait is what of row r waits on you (ReviewNeeds): its short wait,
// its words and since when; ok is false when nothing does.
func reviewWait(r PRBoardRow) (wait, words string, since time.Time, ok bool) {
	fresh := r.Open != nil && !r.Open.Stale
	switch {
	case normState(r.State) == "needs_attention" && r.Fixing == "":
		return "needs attention", "magnum: " + cmp.Or(r.LastError, "needs attention"), r.ChangedAt, true
	case len(r.Stalemate) > 0 && r.Fixing == "":
		return "stalemate", StalemateWhat(r.Stalemate), r.ChangedAt, true
	case fresh && r.Open.Verdict == "needs_you":
		return "your move", cmp.Or(r.Open.Why, "your own PR needs you"), r.Open.Since, true
	case r.DeployNeedsYou():
		return "deploy first", r.DeployFirst, r.Open.Since, true
	case needsMeShown(r) && r.NeedsMe == NeedsMeLift:
		return "lift your ✗", "magnum approved; only your changes request blocks it", reviewedAt(r), true
	case needsMeShown(r):
		return "your approval", cmp.Or(r.NeedsMeReason, "magnum approved; GitHub needs your approval"), reviewedAt(r), true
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

// waitsLine is the line under the title that says what waits on you (the
// file's doc), width cells wide at most: the count and how long the oldest
// has waited first, then its name (its key, or its task's), what it is
// about, its short wait with its lane, and hint (what the screen's key does
// with it, or where it is) last; what does not fit goes in that order from
// the end, the topic cut before it goes, and the line never wraps. Its
// text is cleaned (it names PR titles and the daemons' words). Nothing
// waits: one dim line, which says too which daemon's list was not read.
func waitsLine(st styles, g glyphs, l needyou.List, now time.Time, width int, hint string) string {
	oldest, ok := l.Oldest()
	if !ok {
		text := " nothing waits on you"
		var unread []string
		if !l.Factory {
			unread = append(unread, "the factory daemon's list not read")
		}
		if !l.Review {
			unread = append(unread, "magnum's registry not read")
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
	age := ""
	if !oldest.Since.IsZero() {
		age = HumanDuration(now.Sub(oldest.Since))
	}
	lead := "oldest"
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
	name, wait := oldest.Parts()
	name, wait = cleanText(name), cleanText(wait)
	if lane := oldest.Lane(); lane != "" && wait != "" {
		wait += " (" + lane + ")"
	}
	topic := cleanText(oldest.Topic)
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

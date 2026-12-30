package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/waits"
)

// factoryWaitsKey is the factory screen's key to the oldest wait on you:
// its walk of what needs you (nextDecision), oldest first.
const factoryWaitsKey = "a"

// withLineUnder is frame with line under its first line (the title) when
// shown; frame itself otherwise.
func withLineUnder(frame, line string, shown bool) string {
	if !shown {
		return frame
	}
	title, rest, ok := strings.Cut(frame, "\n")
	if !ok {
		return frame + "\n" + line
	}
	return title + "\n" + line + "\n" + rest
}

// waitsLine is the factory screen's waits line (needs.go) at width w; ""
// without the list.
func (m factoryModel) waitsLine(w int) string {
	if m.data.Needs == nil {
		return ""
	}
	return waitsLineWith(m.st, m.g, *m.data.Needs, m.now(), w, m.waitsHint(), nudgeSnoozeText(m.data.NudgeSnoozed, m.now()))
}

// waitsHint is what the waits line says of the oldest wait: that a jumps
// to it while this screen has its row, else that a jumps to the oldest one
// it has, else where it is (the review daemon's PR on the PR board; the
// factory's own blocker in the title's facts, which needs no hint).
func (m factoryModel) waitsHint() string {
	items := m.data.Needs.Items
	switch {
	case len(items) == 0:
		return ""
	case m.waitRowOK(items[0]):
		return factoryWaitsKey + " jumps to it"
	case slices.ContainsFunc(items[1:], m.waitRowOK):
		return factoryWaitsKey + " jumps to the " + leadWord(items) + " here"
	case items[0].Kind == needyou.KindPause: // its line says what to do; no screen has a row of it
		return ""
	case items[0].Daemon == needyou.DaemonReview:
		return "on the PR board"
	}
	return ""
}

// waitRowOK reports whether home has a row of item it (waitRow).
func (m factoryModel) waitRowOK(it needyou.Item) bool {
	_, ok := m.waitRow(it)
	return ok
}

// waitRow is the id of home's row of item it: its task's, else the row of
// its PR (your own PR's, or a task's that carries it); ok is false when
// home has none (a blocker, another's PR).
func (m factoryModel) waitRow(it needyou.Item) (int64, bool) {
	if it.Task > 0 && slices.ContainsFunc(m.data.Rows, func(r FactoryRow) bool { return r.ID == it.Task }) {
		return it.Task, true
	}
	k := it.PRKey()
	if k == "" {
		return 0, false
	}
	for _, r := range m.data.Rows {
		if r.ID != 0 && r.PR != nil && needsPRKey(r.PR.Ref) == k {
			return r.ID, true
		}
	}
	return 0, false
}

// HomeNeeds is what the factory screen's home puts in NEEDS YOU, as what
// waits on you (DECISIONS "A red line at the top of both screens says what
// waits on you"): every row of rows in GroupNeedsYou, a task's by its id
// (KindTask, its PR's repository and number with it when it has one), your
// own PR's by its PR's key ("owner/name#4602", KindPR), each with its first
// wait in short words (the wait's own Short, which its builder writes:
// "approved, merge is yours", "deploy to a staging before the merge", a
// fixer's first item; with none, what is yours of a wait that names
// magnum's side first: "approved, merge is yours" of "nothing open at
// a1b2c3d · approved, merge is yours"; a wait in magnum's words says what
// is yours: yoursOf) and in whole ("<key>: you: <what>"), since the row's
// wait began as its WAITED cell counts it (FactoryRow.Waited), about its
// title without its key (needyou.Topic), your own PR's in the lane of its
// row's wait (FactoryRow.Lane: the factory's staging QA or fix lane), and
// one whose reviewer asked for changes while its fixes are off stays beside
// any other wait of it (needyou.Item.Stays). The
// list takes every row the screen's builders put there, so the line never
// says nothing waits while NEEDS YOU lists something.
func HomeNeeds(rows []FactoryRow) []needyou.Item {
	var out []needyou.Item
	for _, r := range rows {
		if r.Group != GroupNeedsYou || r.ID == 0 {
			continue
		}
		wait, what := "needs you", "needs you"
		if len(r.WaitsOn) > 0 {
			w := r.WaitsOn[0]
			wait, what = cmp.Or(w.Short, w.What, wait), cmp.Or(w.Long, w.What, w.Short, what)
			if _, next, ok := strings.Cut(w.What, " · "); ok && next != "" && w.Short == "" { // magnum's side, then what is yours
				wait = next
			}
			wait = yoursOf(wait, w.What)
		}
		repo, n := r.Repo, rowPRNumber(r)
		if r.PR != nil {
			if ref, num, ok := strings.Cut(r.PR.Ref, "#"); ok && ref != "" {
				repo = ref
				if v, err := strconv.Atoi(num); err == nil && v > 0 {
					n = v
				}
			}
		}
		it := needyou.Item{Kind: needyou.KindTask, Wait: wait, Repo: repo, PR: n, Since: r.Waited().UTC(),
			Topic: needyou.Topic(r.Title, r.Jira, r.Key)}
		name := r.Key
		if r.ID > 0 {
			it.Key, it.Task = strconv.FormatInt(r.ID, 10), r.ID
		} else {
			if repo == "" || n <= 0 {
				continue
			}
			name = fmt.Sprintf("%s#%d", repo, n)
			it.Key, it.Kind, it.From = name, needyou.KindPR, r.Lane
			it.Stays = r.Class == string(waits.ClassChanges) && r.PR != nil && r.PR.FixOff // no other wait of the PR says it
		}
		it.Line, it.Words = name+" "+wait, name+": "+WaitsOnYou+": "+what
		out = append(out, it)
	}
	return out
}

// yoursOf is wait, the short words of a row whose words are what, as the
// waits line says what is yours: an attention in magnum's words ("magnum:
// judge blocked", whose "magnum: fix" reads as if magnum fixes it), of any
// class (a fixer's decision calls give the row theirs), is the board's
// WaitNeedsAttention with its cause ("needs attention: judge blocked"),
// and threads magnum stopped arguing in (a stalemate's "magnum stopped
// arguing on #4809", a verdict's "magnum stopped arguing in 2 threads")
// are yours (the stalemate's own words after its ": ", "the thread is
// yours" for one). Any other wait is its own words.
func yoursOf(wait, what string) string {
	if cause, ok := strings.CutPrefix(wait, "magnum: "); ok {
		if cause == "" || cause == WaitNeedsAttention {
			return WaitNeedsAttention
		}
		return WaitNeedsAttention + ": " + cause
	}
	if !strings.HasPrefix(wait, "magnum stopped arguing") {
		return wait
	}
	if _, yours, ok := strings.Cut(what, ": "); ok && strings.HasSuffix(yours, " yours") {
		return yours
	}
	if slices.ContainsFunc([]string{wait, what}, func(s string) bool { return strings.Contains(s+" ", " in 1 thread ") }) {
		return "the thread is yours"
	}
	return "the threads are yours"
}

// rowPRNumber is the number of the PR row r names in its GitHub cell
// ("#4602"), 0 for none.
func rowPRNumber(r FactoryRow) int {
	n, err := strconv.Atoi(strings.TrimPrefix(r.GitHub, "#"))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

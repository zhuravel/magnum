package tui

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/waits"
)

const (
	mergeHead   = "a1b2c3d4e5f6a7b8"
	mergeThread = "https://github.com/example/app/pull/7#discussion_r101"
)

// mergeClean are the facts of your PR with nothing left: reviewed at its
// head, its checks passed, approved, the merge yours.
func mergeClean() waits.MergeLineFacts {
	return waits.MergeLineFacts{Head: mergeHead, Reviewed: true, Optional: 2, CI: waits.MergeCIPassed, Decision: "APPROVED",
		Verdict: waits.MergeVerdict{Class: waits.MergeYours}, Fresh: true}
}

// mergeRow is your own open PR #n of example/app with the look's verdict
// and the merge line of the facts change makes of mergeClean, as the
// board's source fills it.
func mergeRow(n int, title, verdict string, change func(*waits.MergeLineFacts)) PRBoardRow {
	f := mergeClean()
	if change != nil {
		change(&f)
	}
	l := waits.MergeLineOf(f)
	return PRBoardRow{Ref: "example/app#" + strconv.Itoa(n), Owner: "example", Repo: "app", Number: n, State: "reviewed", GHState: "OPEN",
		Title: title, Author: "zhuravel", HeadSHA: mergeHead, ActivityAt: ago(time.Duration(n) * time.Minute),
		Open: &PROpen{Verdict: verdict, Why: "x", Head: "a1b2c3d", Merge: verdict == "idle" && l.Answer == waits.MergeYes, Line: l.Local, Short: l.Short}}
}

// stagingMerge is verdict o with the merge line of your approved PR that
// has nothing left but the staging deploy st, as the board's source fills
// it; change makes other facts of it.
func stagingMerge(o PROpen, st waits.MergeStaging, change func(*waits.MergeLineFacts)) *PROpen {
	f := mergeClean()
	f.Staging = st
	if change != nil {
		change(&f)
	}
	l := waits.MergeLineOf(f)
	o.Line, o.Short = l.Local, l.Short
	return &o
}

// yellowTag reports whether r's merge tag is drawn as waiting on you.
func yellowTag(p prbPainter, r PRBoardRow) bool {
	tag, st, ok := p.mergeTag(r)
	return ok && st.Render(tag) == p.pal.yellow.Render(tag)
}

// mergeRows are your PRs of example/app in the states the merge line
// tells apart, by the board's word.
func mergeRows() []PRBoardRow {
	held := func(f *waits.MergeLineFacts) {
		f.Fix, f.Optional = waits.MergeFix{State: waits.MergeFixHeld, Cycle: 2, Cap: 5}, 5
		f.Calls = []waits.MergeCall{{URL: mergeThread, Question: "Keep the old rate limit, or use the new one?"}}
		f.Decision, f.Verdict = "CHANGES_REQUESTED", waits.MergeVerdict{Class: waits.NoApproval}
	}
	rows := []PRBoardRow{
		mergeRow(7, "Limit the import rate", "needs_you", held),
		mergeRow(8, "Add the export index", "idle", nil),
		mergeRow(9, "Cache the offer lookup", "fixing", func(f *waits.MergeLineFacts) {
			f.Fix, f.Problems = waits.MergeFix{State: waits.MergeFixWorks, Cycle: 2, Cap: 5}, 3
		}),
		mergeRow(10, "Rename the coupon scope", "unknown", func(f *waits.MergeLineFacts) { f.Round, f.Reviewed = waits.MergeRoundRuns, false }),
		mergeRow(11, "Drop the legacy mailer", "waits", func(f *waits.MergeLineFacts) {
			f.CI, f.Verdict = waits.MergeCIFailed, waits.MergeVerdict{Class: waits.ChecksOwed}
		}),
		mergeRow(12, "Guard the owner", "idle", func(f *waits.MergeLineFacts) {
			f.Decision, f.Verdict = "REVIEW_REQUIRED", waits.MergeVerdict{Class: waits.NoApproval}
		}),
		mergeRow(13, "Batch the audit writes", "needs_you", func(f *waits.MergeLineFacts) {
			f.Fix, f.Problems = waits.MergeFix{State: waits.MergeFixCapped, Cycle: 5, Cap: 5}, 2
		}),
		mergeRow(14, "Sort the campaigns", "unknown", func(f *waits.MergeLineFacts) { f.Fresh = false }),
	}
	return rows
}

// mergeBoard is the PR board at w by h showing mergeRows.
func mergeBoard(t *testing.T, w, h int) prBoardModel {
	t.Helper()
	src := &fakeBoardSource{rows: mergeRows()}
	m := testPRBoard(context.Background(), src, &fakeActions{}, PRBoardOptions{Now: func() time.Time { return boardNow }, SelfLogins: boardSelf})
	m, _ = send(t, m, tea.WindowSizeMsg{Width: w, Height: h}, prbDataMsg{rows: src.rows})
	return m
}

// The tag before your own PR's title says its merge line's word: the short
// answer to "can I merge?". It is yellow on a row that waits on you (the
// look's verdict needs you, or a staging deploy before the merge is yours)
// and plain elsewhere. Another's PR and a merged one carry none; a row
// whose cell already says the fixer works, or whose fix off tag says off,
// says it once; a row with no line read says looking.
func TestTheBoardTagSaysTheMergeWord(t *testing.T) {
	m := mergeBoard(t, 220, 40)
	p := m.painter()
	for _, c := range []struct {
		n      int
		tag    string
		yellow bool
	}{
		{7, "merge: your call", true}, {8, "merge: yes", false}, {9, "merge: fixing 2/5", false}, {10, "merge: review", false},
		{11, "merge: CI red", false}, {12, "merge: approval", false}, {13, "merge: cap 5/5", true}, {14, "merge: looking", false},
	} {
		r := mergeRows()[c.n-7]
		cell := p.titleCell(r).render(nil)
		if title := ansi.Strip(cell); !strings.Contains(title, c.tag+" "+r.Title) {
			t.Errorf("#%d: title cell %q, want the tag %q before the title", c.n, title, c.tag)
		}
		if got := strings.Contains(cell, p.pal.yellow.Render(c.tag)); got != c.yellow {
			t.Errorf("#%d: the tag %q drawn yellow %v, want %v", c.n, c.tag, got, c.yellow)
		}
	}
	own := mergeRows()[1]
	tag := func(r PRBoardRow) string { return ansi.Strip(p.titleCell(r).render(nil)) }

	deploy := mergeRow(8, "Add the export index", "idle", func(f *waits.MergeLineFacts) { f.Staging = waits.MergeStagingFirst })
	deploy.DeployFirst, deploy.Open.Merge = "deploy to a staging before the merge (it changes db/migrate/20261109_a.rb)", true
	if cell := p.titleCell(deploy).render(nil); !strings.Contains(cell, p.pal.yellow.Render("merge: deploy")) {
		t.Errorf("a deploy before the merge that is yours: %q, want the yellow tag merge: deploy", ansi.Strip(cell))
	}
	other := own
	other.Open, other.Author = nil, "alice"
	merged := own
	merged.GHState = "MERGED"
	for name, r := range map[string]PRBoardRow{"another's PR": other, "a merged PR": merged} {
		if title := tag(r); strings.Contains(title, "merge:") {
			t.Errorf("%s is tagged: %q", name, title)
		}
	}
	fixing := mergeRows()[2]
	fixing.Fixing = "fixing 2/5 · fx-fixer"
	if title := tag(fixing); strings.Contains(title, "merge:") {
		t.Errorf("a row whose cell says the fixer works says it twice: %q", title)
	}
	off := mergeRow(8, "Add the export index", "off", func(f *waits.MergeLineFacts) { f.Fix, f.Problems = waits.MergeFix{State: waits.MergeFixOff}, 2 })
	off.FixOff = true
	if title := tag(off); strings.Count(title, "off") != 1 {
		t.Errorf("a fix-off PR says off twice: %q", title)
	}
	unread := own
	unread.Open = &PROpen{Verdict: "idle", Why: "x", Head: "a1b2c3d"}
	if title := tag(unread); !strings.Contains(title, "merge: looking "+own.Title) {
		t.Errorf("a row with no merge line read: %q, want merge: looking", title)
	}
}

// The board stays one line per PR, whatever the merge line says and at
// every width: each of your PRs is drawn on one row, with its tag where
// the title has room for it (the title column never gets narrower than the
// longest tag), and the long form never reaches the list.
func TestTheBoardRowStaysOneLine(t *testing.T) {
	rows := mergeRows()
	longest := 0
	for _, w := range []string{"yes", "review", "fixing 2/5", "your call", "cap 5/5", "stopped", "off", "CI red", "CI runs", "approval", "changes",
		"conflicts", "looking"} {
		longest = max(longest, len("merge: "+w))
	}
	if longest > prbFlexMin[colTitle] {
		t.Fatalf("the longest tag takes %d cells, the title column's floor is %d", longest, prbFlexMin[colTitle])
	}
	for _, width := range []int{80, 100, 160, 220} {
		view := viewOf(mergeBoard(t, width, 40))
		if width == 80 || width == 220 { // the mock: a narrow and a wide board
			t.Logf("the board at %d columns:\n%s", width, view)
		}
		lines := strings.Split(view, "\n")
		for _, l := range lines {
			if w := ansi.StringWidth(l); w > width {
				t.Errorf("%d columns: a line is %d cells wide: %q", width, w, l)
			}
			if strings.Contains(l, "waits for you") || strings.Contains(l, "optional left") {
				t.Errorf("%d columns: the long form reached the list: %q", width, l)
			}
		}
		for _, r := range rows {
			num, on := "#"+strconv.Itoa(r.Number), 0
			for _, l := range lines {
				if strings.Contains(l, num+" ") {
					on++
					if word := "merge: " + r.Open.Short; width >= 160 && !strings.Contains(l, word+" "+r.Title) {
						t.Errorf("%d columns: %s's row lacks %q before its title: %q", width, num, word, l)
					}
				}
			}
			if on != 1 {
				t.Errorf("%d columns: %s is drawn on %d lines, want one", width, num, on)
			}
		}
	}
}

// The card says the merge line in full, in the local form, where the
// verdict line was: on one line where it fits, wrapped (never cut) on a
// narrow card. Under it the look's own words stay while its verdict needs
// you, in yellow: they may name what is no part of the merge. Another's PR
// and a merged one have no merge line.
func TestTheCardSaysTheMergeLine(t *testing.T) {
	m := mergeBoard(t, 220, 40)
	p := m.painter()
	held := mergeRows()[0]
	held.Open.Why = "1 item needs you: 1 thread of a person"
	const line = `merge: not yet · waits for you: decide "Keep the old rate limit, or use the new one?" · then a reviewer's change request · 5 optional left`
	wide := p.cardContent(held, 160)
	t.Logf("the card at 160 columns:\n%s", ansi.Strip(strings.Join(wide, "\n")))
	at := -1
	for i, l := range wide {
		if strings.TrimRight(ansi.Strip(l), " ") == line {
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("the card lacks the merge line on one line:\n%s", ansi.Strip(strings.Join(wide, "\n")))
	}
	if next := wide[at+1]; next != p.pal.yellow.Render("needs you: 1 item needs you: 1 thread of a person") {
		t.Errorf("under the merge line: %q, want the look's words in yellow", ansi.Strip(next))
	}
	if card := ansi.Strip(strings.Join(wide, "\n")); strings.Contains(card, "verdict:") {
		t.Errorf("the card still has a verdict line:\n%s", card)
	}

	narrow := p.cardContent(held, 60)
	t.Logf("the card at 60 columns:\n%s", ansi.Strip(strings.Join(narrow, "\n")))
	var text strings.Builder
	for _, l := range narrow {
		if w := ansi.StringWidth(l); w > 60 {
			t.Errorf("a card line is %d cells wide at 60: %q", w, ansi.Strip(l))
		}
		text.WriteString(strings.ReplaceAll(ansi.Strip(l), " ", ""))
	}
	if !strings.Contains(text.String(), strings.ReplaceAll(line, " ", "")) {
		t.Errorf("the narrow card cuts the merge line:\n%s", ansi.Strip(strings.Join(narrow, "\n")))
	}

	clean := mergeRows()[1]
	card := ansi.Strip(strings.Join(p.cardContent(clean, 160), "\n"))
	if !strings.Contains(card, "merge: yes · nobody works on it · no open problems, CI passed, approved · 2 optional left") ||
		strings.Contains(card, "needs you:") {
		t.Errorf("a PR that can merge:\n%s", card)
	}
	stale := held
	o := *held.Open
	o.Stale = true
	stale.Open = &o
	if card := ansi.Strip(strings.Join(p.cardContent(stale, 160), "\n")); !strings.Contains(card, line) || strings.Contains(card, "needs you:") {
		t.Errorf("a stale verdict's card keeps the look's words, or lost the merge line:\n%s", card)
	}
	other := clean
	other.Open, other.Author = nil, "alice"
	merged := clean
	merged.GHState = "MERGED"
	for name, r := range map[string]PRBoardRow{"another's PR": other, "a merged PR": merged} {
		if card := ansi.Strip(strings.Join(p.cardContent(r, 160), "\n")); strings.Contains(card, "merge: ") {
			t.Errorf("%s has a merge line:\n%s", name, card)
		}
	}
}

// The merge line's words on the board are cleaned as every other text of a
// row is: the call's question is the fixer's, and a control sequence in it
// never reaches the terminal.
func TestTheBoardCleansTheMergeLine(t *testing.T) {
	r := mergeRows()[0]
	o := *r.Open
	o.Line, o.Short = "merge: not yet · waits for you: decide \"Keep \x1b[31mit\x1b[0m?\"", "your\x1b[2J call"
	r.Open = &o
	got := sanitizeRow(r)
	if strings.ContainsRune(got.Open.Line, 0x1b) || strings.ContainsRune(got.Open.Short, 0x1b) {
		t.Errorf("the merge line keeps an escape: %q, %q", got.Open.Line, got.Open.Short)
	}
	if r.Open.Short != o.Short {
		t.Error("cleaning a row changed the source's row")
	}
}

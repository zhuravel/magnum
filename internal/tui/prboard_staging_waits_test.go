package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/waits"
)

// waitsRow is your own approved open PR of example/repo whose fresh idle
// verdict leaves the merge to you.
func waitsRow() PRBoardRow {
	return PRBoardRow{Ref: "example/repo#2", Owner: "example", Repo: "repo", Number: 2, State: "reviewed", GHState: "OPEN",
		Title: "Add the index", Author: "zhuravel",
		Open: &PROpen{Verdict: "idle", Why: "nothing open at abc1234 · approved, merge is yours", Head: "abc1234", Merge: true}}
}

// cardLine is the first line of r's card at width that holds s, its
// styles kept ("" for none).
func cardLine(p prbPainter, r PRBoardRow, width int, s string) string {
	for _, l := range p.cardContent(r, width) {
		if strings.Contains(ansi.Strip(l), s) {
			return l
		}
	}
	return ""
}

// While magnum's own deploy of the head waits to try again after a failed
// try (Retrying: an env reads Auto "retry", no deploy of the head runs and
// no plan is on its way), your PR whose fresh verdict is idle reads
// "retrying", never plain "deploying": its tag, a wait on others, over a
// merge line that says a deploy is on its way. The env's line says when and which try, once, in the
// waits words. A wait for the default branch's CI reads deploying, its
// env saying what it waits for.
func TestYourPRReadsRetryingWhileMagnumsOwnDeployWaitsToTryAgain(t *testing.T) {
	m, _ := snoozeBoard(t, snzOpen, time.Time{})
	p := m.painter()
	retry := waits.RetryWords(1, 4, "14:20", "its plan failed: exit 1")
	r := waitsRow()
	r.Deploying, r.Retrying, r.Open = true, true, stagingMerge(*r.Open, waits.MergeStagingRetrying, nil)
	r.Stagings = []StagingInfo{{Env: "staging-a", State: "none", Auto: "retry", AutoWhy: retry}, {Env: "staging-b", State: "none"}}
	if tag := ansi.Strip(p.titleCell(r).render(nil)); !strings.Contains(tag, "merge: retrying Add the index") || r.DeployNeedsYou() || yellowTag(p, r) {
		t.Errorf("title cell %q (needs you %v, yellow %v), want the plain retrying tag", tag, r.DeployNeedsYou(), yellowTag(p, r))
	}
	if l := strings.TrimRight(ansi.Strip(cardLine(p, r, 160, "merge: ")), " "); l != "merge: not yet · waits for staging: a deploy of the head is on its way · 2 optional left" {
		t.Errorf("merge line %q", l)
	}
	card := ansi.Strip(strings.Join(p.cardContent(r, 200), "\n"))
	if strings.Count(card, "once") != 1 || !strings.Contains(card, "magnum's deploy failed once; it tries again at 14:20 (try 2 of 4)") {
		t.Errorf("the card does not say the retry once:\n%s", card)
	}

	ci := waitsRow()
	ci.Deploying, ci.Open = true, stagingMerge(*ci.Open, waits.MergeStagingDeploying, nil)
	ci.Stagings = []StagingInfo{{Env: "staging-a", State: "none", Auto: "master_ci", AutoWhy: "ci.yml runs on master at e4e4e4e"}, {Env: "staging-b", State: "none"}}
	if tag := ansi.Strip(p.titleCell(ci).render(nil)); !strings.Contains(tag, "merge: deploying Add the index") {
		t.Errorf("a wait for the default branch's CI: title cell %q, want deploying", tag)
	}
	if !strings.Contains(ansi.Strip(strings.Join(p.cardContent(ci, 200), "\n")),
		"magnum's own deploy waits for the default branch's CI: ci.yml runs on master at e4e4e4e") {
		t.Error("the card does not say what magnum's own deploy waits for")
	}
}

// The board's card draws a stale read's age from the time of the env's
// last good read (StagingInfo.ReadAt) at paint time, as the factory's card
// does, not the age the tick wrote into the why; a record of an older build
// without the time keeps its words.
func TestTheBoardCardDrawsAStaleReadsAgeAtPaintTime(t *testing.T) {
	m, _ := snoozeBoard(t, snzOpen, time.Time{})
	p := m.painter()
	r := waitsRow()
	r.Stagings = []StagingInfo{{Env: "staging-a", State: "unknown", Why: waits.StaleWords(10 * time.Minute), ReadAt: p.now.Add(-40 * time.Minute)},
		{Env: "staging-b", State: "unknown", Why: waits.StaleWords(10 * time.Minute)}}
	card := ansi.Strip(strings.Join(p.cardContent(r, 200), "\n"))
	if !strings.Contains(card, waits.StaleWords(40*time.Minute)) || strings.Count(card, waits.StaleWords(10*time.Minute)) != 1 {
		t.Errorf("the card does not draw the age at paint time, or lost the old record's words:\n%s", card)
	}
}

// A PR whose deploy before the merge the board does not ask only because
// it cannot read the stagings yet says so on its card, dimmed and wrapped,
// never as a step of yours: no E, no needs you.
func TestTheBoardCardSaysWhenItCannotReadTheStagingsYet(t *testing.T) {
	m, _ := snoozeBoard(t, snzOpen, time.Time{})
	p := m.painter()
	const line = "it changes db/migrate/20261120090000_add_owner_to_widgets.rb; magnum cannot read the stagings yet " +
		"(the head moved since the last read), so it cannot tell whether the migration ran on one"
	r := waitsRow()
	r.StagingUnread = line
	inner := cardInner(100)
	var text strings.Builder
	for _, l := range p.cardContent(r, inner) {
		if w := ansi.StringWidth(l); w > inner {
			t.Errorf("a line of %d cells, want at most %d: %q", w, inner, ansi.Strip(l))
		}
		text.WriteString(strings.ReplaceAll(ansi.Strip(l), " ", ""))
	}
	if !strings.Contains(text.String(), strings.ReplaceAll(line, " ", "")) {
		t.Errorf("the card lacks the whole line: %q", text.String())
	}
	if l := cardLine(p, r, inner, "it changes db/migrate/"); l == "" || l != p.st.Dim.Render(ansi.Strip(l)) {
		t.Errorf("the line %q, want it dimmed", l)
	}
	if r.DeployNeedsYou() || strings.Contains(text.String(), "deploysit") {
		t.Error("the line offers E or needs you")
	}
	if got := sanitizeRow(PRBoardRow{StagingUnread: "a\x1b[31mb"}).StagingUnread; strings.ContainsRune(got, '\x1b') {
		t.Errorf("the line keeps a control character: %q", got)
	}
}

// The factory's task card says the same line under STAGINGS, dimmed and
// wrapped within the card; a card without it draws nothing more.
func TestTheFactoryCardSaysWhenItCannotReadTheStagingsYet(t *testing.T) {
	const line = "it changes db/migrate/20261120090000_add_owner_to_widgets.rb; magnum cannot read the stagings yet " +
		"(the head moved since the last read), so it cannot tell whether the migration ran on one"
	c := fixturePublishedCard(0)
	c.Stagings = []StagingCell{
		{Name: "staging-a", State: "unknown", Facts: &waits.EnvFacts{State: waits.StateUnknown, Why: "the head moved since the last read"}},
		{Name: "staging-b", State: "unknown", Facts: &waits.EnvFacts{State: waits.StateUnknown, Why: "the head moved since the last read"}}}
	without := plainCard(drawTask(c, 0), 100)
	c.StagingUnread = line
	for _, w := range []int{100, 140} {
		frame := plainCard(drawTask(c, 0), w)
		var text strings.Builder
		for i, l := range strings.Split(frame, "\n") {
			if lw := ansi.StringWidth(l); lw > w {
				t.Errorf("%d: line %d is %d cells wide: %q", w, i+1, lw, l)
			}
			text.WriteString(strings.ReplaceAll(l, " ", ""))
		}
		if !strings.Contains(text.String(), strings.ReplaceAll(line, " ", "")) {
			t.Errorf("%d: the card lacks the whole line:\n%s", w, frame)
		}
		if i := strings.Index(frame, "it changes db/migrate/"); i < 0 || i < strings.Index(frame, "STAGINGS") {
			t.Errorf("%d: the line is not under STAGINGS:\n%s", w, frame)
		}
	}
	if strings.Contains(without, "magnum cannot read") {
		t.Error("a card without the line draws it")
	}
	st, g := cardKit(true, IconsUnicode)
	frame, _ := renderTaskCard(c, 100, 0, 0, st, g, cardTaskNow)
	for l := range strings.SplitSeq(frame, "\n") {
		if s := strings.TrimSpace(ansi.Strip(l)); strings.HasPrefix(s, "it changes db/migrate/") && !strings.Contains(l, st.Dim.Render(s)) {
			t.Errorf("the line %q is not dimmed", l)
		}
	}
}

// The unread line names the PR's migrations, whose paths are the PR's own
// (GitHub's file list): the factory's card draws it cleaned, so a path
// that carries a link, a screen erase or a bell does nothing to the
// terminal, as the board's card does.
func TestTheFactoryCardsUnreadLineCannotActOnTheTerminal(t *testing.T) {
	c := fixturePublishedCard(0)
	c.Stagings = []StagingCell{{Name: "staging-a", State: "unknown", Facts: &waits.EnvFacts{State: waits.StateUnknown, Why: "the head moved since the last read"}}}
	c.StagingUnread = "it changes db/migrate/1_" + termPayload + ".rb; magnum cannot read the stagings yet " +
		"(the head moved since the last read), so it cannot tell whether the migration ran on one"
	st, g := cardKit(true, IconsUnicode)
	for _, w := range []int{100, 140} {
		frame, _ := renderTaskCard(c, w, 0, 0, st, g, cardTaskNow)
		mustDrawSafely(t, "the factory card's unread line", frame)
		if !strings.Contains(frame, "magnum cannot read") {
			t.Errorf("%d: the card lacks the line:\n%s", w, frame)
		}
	}
}

// The staging QA lines carry what the factory's QA walker found and the
// first line of an error its record kept, neither of them cleaned there:
// the card draws them cleaned, so a line that carries a link, a screen
// erase or a bell does nothing to the terminal.
func TestTheFactoryCardsStagingQALinesCannotActOnTheTerminal(t *testing.T) {
	c := fixturePublishedCard(0)
	c.StagingQA = []string{"void · the walk failed: " + termPayload, "bastion · waits for QA on void " + termPayload}
	st, g := cardKit(true, IconsUnicode)
	for _, w := range []int{100, 140} {
		frame, _ := renderTaskCard(c, w, 0, 0, st, g, cardTaskNow)
		mustDrawSafely(t, "the factory card's staging QA lines", frame)
		if !strings.Contains(frame, "the walk failed") || !strings.Contains(frame, "waits for QA on void") {
			t.Errorf("%d: the card lacks the lines:\n%s", w, frame)
		}
	}
}

// The STACK line says what the task is stacked on and what that means for
// its push, in words the factory builds from branch names and a task's
// title, which a person wrote: the card draws it cleaned.
func TestTheFactoryCardsStackLineCannotActOnTheTerminal(t *testing.T) {
	c := fixturePublishedCard(0)
	c.StackLine = "stacked on PR-12392 (#4501) at abc1234abc12: its PR opens on " + termPayload + "'s branch"
	st, g := cardKit(true, IconsUnicode)
	for _, w := range []int{100, 140} {
		frame, _ := renderTaskCard(c, w, 0, 0, st, g, cardTaskNow)
		mustDrawSafely(t, "the factory card's STACK line", frame)
		if !strings.Contains(frame, "its PR opens on") {
			t.Errorf("%d: the card lacks the line:\n%s", w, frame)
		}
	}
}

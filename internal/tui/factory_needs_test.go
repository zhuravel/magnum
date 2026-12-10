package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/needyou"
)

// factoryWaits is what waits on you on the factory's fixture: PR-12360's
// ready card (task 3) oldest, PR-12345's questions (task 2), a colleague's
// PR the review daemon says needs your approval, and the factory's own
// blocker.
func factoryWaits(now time.Time) needyou.List {
	return needyou.List{At: now, Factory: true, Review: true, Items: []needyou.Item{
		{Key: "3", Kind: needyou.KindTask, Line: "PR-12360 ready to push", Wait: "ready to push", Task: 3, Repo: "talkable/talkable",
			Since: now.Add(-5*time.Hour - 3*time.Minute), Daemon: needyou.DaemonFactory, Topic: "Custom activities lose points on copy"},
		{Key: "2", Kind: needyou.KindTask, Line: "PR-12345 questions", Wait: "questions", Task: 2, Repo: "talkable/talkable",
			Since: now.Add(-3 * time.Hour), Daemon: needyou.DaemonFactory, Topic: "Credit expiry reminder email"},
		{Key: "example/shop#7", Kind: needyou.KindPR, Line: "example/shop#7 your approval", Wait: "your approval",
			Repo: "example/shop", PR: 7, Since: now.Add(-time.Hour), Daemon: needyou.DaemonReview, Topic: "Speed up the coupon export"},
		{Key: "factory:disk", Kind: needyou.KindFactory, Line: "factory disk full", Wait: "disk full", Daemon: needyou.DaemonFactory},
	}}
}

// factoryWithNeeds is the factory screen w x h on its fixture with l.
func factoryWithNeeds(t *testing.T, w, h int, l needyou.List) *factoryHarness {
	t.Helper()
	d := fixtureFactoryData()
	d.Needs = &l
	return testFactoryWith(t, w, h, FactoryOptions{}, d)
}

// The factory screen's line right under its title, on every view, counts
// what waits on you from both daemons (the list's count, which the
// window's title says too) and names the oldest, in bold red; the chips
// leave their own count of it out, and the frame keeps its height.
func TestFactoryWaitsLineSaysWhatWaitsOnYouOnEveryView(t *testing.T) {
	plain := testFactory(t, 140, 40)
	h := factoryWithNeeds(t, 140, 40, factoryWaits(factoryNow))
	lines := strings.Split(h.view(), "\n")
	if len(lines) != 40 {
		t.Fatalf("the frame has %d lines, want 40", len(lines))
	}
	want := " ▲ 4 WAIT ON YOU · oldest 5h3m: PR-12360 Custom activities lose points on copy · ready to push · a jumps to it"
	if got := strings.TrimRight(lines[1], " "); got != want {
		t.Errorf("line 1 = %q\nwant      %q", got, want)
	}
	if lines[0] != strings.Split(plain.view(), "\n")[0] {
		t.Errorf("line 0 is not the title: %q", lines[0])
	}
	if raw := frameLine(h.m.View().Content, 1); !sgrRedBold.MatchString(raw) {
		t.Errorf("the waits line is not bold red: %q", raw)
	}
	if got := h.m.View().WindowTitle; got != "factory · 4 need you" {
		t.Errorf("window title %q, want the list's count", got)
	}
	chips := lines[2]
	mustNotContain(t, chips, "need you", "nothing waits on you")
	mustContain(t, chips, "5 decisions owed", "wait on others")
	mustContain(t, strings.Split(plain.view(), "\n")[1], "3 tasks need you")

	for _, keys := range [][]string{{"?"}, {"!"}, {"j", "enter"}, {"n"}} { // help, the log, a card, the new task form
		v := factoryWithNeeds(t, 140, 40, factoryWaits(factoryNow))
		v.press(keys...)
		got := strings.Split(v.view(), "\n")
		if len(got) != 40 || !strings.HasPrefix(got[1], " ▲ 4 WAIT ON YOU · oldest 5h3m") {
			t.Errorf("after %v: %d lines, line 1 %q", keys, len(got), got[1])
		}
	}

	none := factoryWithNeeds(t, 140, 40, needyou.List{Factory: true, Review: true})
	nl := strings.Split(none.view(), "\n")
	if got := strings.TrimSpace(nl[1]); got != "nothing waits on you" {
		t.Errorf("no wait: line 1 = %q", got)
	}
	if got := none.m.View().WindowTitle; got != "factory · nothing waits on you" {
		t.Errorf("no wait: window title %q", got)
	}
}

// A narrow factory screen cuts the waits line to its width, never onto a
// second line, the count and the age first.
func TestFactoryWaitsLineFitsANarrowScreen(t *testing.T) {
	for _, w := range []int{70, 100} {
		h := factoryWithNeeds(t, w, 30, factoryWaits(factoryNow))
		lines := strings.Split(h.view(), "\n")
		if len(lines) != 30 {
			t.Fatalf("%d columns: %d lines", w, len(lines))
		}
		if ansi.StringWidth(lines[1]) > w {
			t.Errorf("%d columns: the line is %d wide: %q", w, ansi.StringWidth(lines[1]), lines[1])
		}
		mustContain(t, lines[1], "▲ 4 WAIT ON YOU · oldest 5h3m: PR-12360")
	}
}

// a on the factory screen opens the card of the oldest wait it has a row
// of, the list's order before the rows' own (without the list it opens the
// row that has waited longest), then the next one; a colleague's PR the
// screen has no row of is passed over, and the line says where the oldest
// is when the screen has none of it.
func TestFactoryAJumpsToTheOldestWait(t *testing.T) {
	plain := testFactory(t, 140, 40)
	plain.press("a")
	if plain.m.task != 1 {
		t.Fatalf("without the list a opened task %d, want the row that waited longest (1)", plain.m.task)
	}
	h := factoryWithNeeds(t, 140, 40, factoryWaits(factoryNow))
	h.press("a")
	if h.m.task != 3 || h.m.view != fvReady {
		t.Fatalf("a opened task %d (view %v), want the oldest wait's ready card (3)", h.m.task, h.m.view)
	}
	h.press("esc")
	h.m.walked = map[int64]bool{3: true}
	if id, ok := h.m.nextDecision(); !ok || id != 2 {
		t.Fatalf("the walk goes on to %d, want the next wait's task 2", id)
	}

	l := factoryWaits(factoryNow)
	l.Items = l.Items[2:]
	r := factoryWithNeeds(t, 140, 40, l)
	mustContain(t, frameLine(r.view(), 1), "example/shop#7 Speed up the coupon export · your approval (review) · on the PR board")
}

// The mouse still hits home's rows under the waits line.
func TestFactoryClickHitsTheRowUnderTheWaitsLine(t *testing.T) {
	h := factoryWithNeeds(t, 140, 40, factoryWaits(factoryNow))
	lines := strings.Split(h.view(), "\n")
	y := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "Coupon CSV export") })
	if y < 0 {
		t.Fatal("no line shows PR-12371")
	}
	if id, ok := h.m.rowAt(y); !ok || id != 4 {
		t.Fatalf("rowAt(%d) = %d %v, want PR-12371's row (4)", y, id, ok)
	}
	h.feed(tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseLeft})
	if r, ok := h.m.selectedRow(); !ok || r.ID != 4 {
		t.Fatalf("the click selected %+v, want PR-12371's row", r)
	}
}

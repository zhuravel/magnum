package tui

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/needyou"
)

// reviewRow is an open PR of example/shop numbered n, titled title, on
// the board.
func reviewRow(n int, title string) PRBoardRow {
	return PRBoardRow{Ref: "example/shop#" + strconv.Itoa(n), Owner: "example", Repo: "shop", Number: n, Title: title, Author: "alice",
		State: "reviewed", GHState: "OPEN", ActivityAt: boardNow.Add(-24 * time.Hour)}
}

// The review daemon's part of what waits on you is, of each open PR that is
// not a draft, the first of: an attention or a stalemate no fixer works on
// (since magnum changed its row), your own PR's fresh verdict that needs
// you or its staging deploy before the merge (since the verdict began), and
// magnum's approval that needs yours (since magnum's review); each about
// its title without its tracker key, a start the row does not know being
// its last activity. A PR a fixer works on, a draft, a closed PR, one
// whose verdict is stale and one whose round is due wait on nobody.
func TestReviewNeedsAreWhatTheBoardSaysWaitsOnYou(t *testing.T) {
	changed, verdict, reviewed := boardNow.Add(-3*time.Hour), boardNow.Add(-2*time.Hour), boardNow.Add(-90*time.Minute)
	attention := reviewRow(1, "[PR-28013] Add Tailwind tokens to the theme")
	attention.State, attention.LastError, attention.ChangedAt = "needs_attention", "setup failed: bundle install", changed
	fixing := reviewRow(2, "Fixing it")
	fixing.State, fixing.Fixing, fixing.ChangedAt = "needs_attention", "fixing 1/3 · claude-fix", changed
	stalemate := reviewRow(3, "Stalemate")
	stalemate.Stalemate, stalemate.ChangedAt = []string{"https://github.com/example/shop/pull/3#discussion_r1"}, changed
	yours := reviewRow(4, "Your PR")
	yours.Open = &PROpen{Verdict: "needs_you", Why: "1 reply to write", Since: verdict}
	stale := reviewRow(5, "Stale verdict")
	stale.Open = &PROpen{Verdict: "needs_you", Stale: true, Since: verdict}
	deploy := reviewRow(6, "Deploy first")
	deploy.Open, deploy.DeployFirst = &PROpen{Verdict: "idle", Approved: true, Since: verdict}, "deploy to a staging before the merge"
	approve := reviewRow(7, "")
	approve.NeedsMe, approve.LastReview = NeedsMeApprove, &ReviewInfo{Event: "APPROVED", SubmittedAt: reviewed}
	lift := reviewRow(8, "Lift")
	lift.NeedsMe = NeedsMeLift
	due := reviewRow(9, "Due again")
	due.State, due.NeedsMe = "queued", NeedsMeApprove
	draft := reviewRow(10, "Draft")
	draft.Draft, draft.State = true, "needs_attention"
	closed := reviewRow(11, "Closed")
	closed.GHState, closed.State = "MERGED", "needs_attention"

	got := ReviewNeeds([]PRBoardRow{attention, fixing, stalemate, yours, stale, deploy, approve, lift, due, draft, closed})
	type want struct {
		key, wait, topic string
		since            time.Time
	}
	wants := []want{
		{"example/shop#1", "needs attention", "Add Tailwind tokens to the theme", changed},
		{"example/shop#3", "stalemate", "Stalemate", changed},
		{"example/shop#4", "your move", "Your PR", verdict},
		{"example/shop#6", "deploy first", "Deploy first", verdict},
		{"example/shop#7", "your approval", "", reviewed},
		{"example/shop#8", "lift your ✗", "Lift", boardNow.Add(-24 * time.Hour)},
	}
	if len(got) != len(wants) {
		t.Fatalf("ReviewNeeds = %+v, want %d items", got, len(wants))
	}
	for i, w := range wants {
		g := got[i]
		if g.Key != w.key || g.Wait != w.wait || g.Topic != w.topic || !g.Since.Equal(w.since) || g.Kind != needyou.KindPR ||
			g.Repo != "example/shop" || g.Line != w.key+" "+w.wait || !strings.HasPrefix(g.Words, w.key+" needs you: ") {
			t.Errorf("item %d = %+v, want %+v", i, g, w)
		}
	}
	if !strings.Contains(got[0].Words, "magnum: setup failed: bundle install") {
		t.Errorf("the attention's words %q", got[0].Words)
	}
}

// waitsList is what waits on you in the tests: count items, the oldest
// waiting since 7h12m before now, from both daemons.
func waitsList(now time.Time, count int) needyou.List {
	all := []needyou.Item{
		{Key: "talkable/talkable#11920", Kind: needyou.KindPR, Line: "talkable/talkable#11920 your call", Wait: "your call",
			Repo: "talkable/talkable", PR: 11920, Since: now.Add(-7*time.Hour - 12*time.Minute), Daemon: needyou.DaemonFactory,
			Topic: needyou.Topic("Fix referral widget alignment on mobile Safari")},
		{Key: "3", Kind: needyou.KindTask, Line: "PR-12360 ready to push", Wait: "ready to push", Task: 3, Repo: "talkable/talkable",
			Since: now.Add(-5 * time.Hour), Daemon: needyou.DaemonFactory, Topic: "Custom activities lose points on copy"},
		{Key: "talkable/talkable#11931", Kind: needyou.KindPR, Line: "talkable/talkable#11931 your approval", Wait: "your approval",
			Repo: "talkable/talkable", PR: 11931, Since: now.Add(-2 * time.Hour), Daemon: needyou.DaemonReview, Topic: "Speed up"},
		{Key: "factory:disk", Kind: needyou.KindFactory, Line: "factory disk full", Wait: "disk full", Daemon: needyou.DaemonFactory},
	}
	return needyou.List{At: now, Factory: true, Review: true, Items: all[:count]}
}

// boardWithNeeds is a board w x h whose source reports l with its rows.
func boardWithNeeds(t *testing.T, w, h int, l needyou.List) prBoardModel {
	t.Helper()
	m, _, _ := newBoard(t, w, h, PRBoardOptions{Needs: func(context.Context) needyou.List { return l }})
	m, _ = send(t, m, m.loadCmd()())
	return m
}

// sgrRedBold matches an SGR that sets bold and red (31, or bright 91).
var sgrRedBold = regexp.MustCompile(`\x1b\[(?:[0-9;]*;)?1;(?:[0-9;]*;)?9?1m|\x1b\[(?:[0-9;]*;)?9?1;(?:[0-9;]*;)?1m`)

// frameLine is line i of a frame.
func frameLine(frame string, i int) string { return strings.Split(frame, "\n")[i] }

// The board's line right under its title counts what waits on you from
// both daemons, the same count as the list's, and names the oldest: how
// long it has waited, its key, what it is about, its short wait and the
// lane it comes from, and that n jumps to it; in bold red. The frame keeps
// its height: the body gives up a line. One wait says so in the singular;
// none is one dim line.
func TestBoardWaitsLineSaysWhatWaitsOnYouInRedUnderTheTitle(t *testing.T) {
	plain, _, _ := newBoard(t, 200, 24, PRBoardOptions{})
	m := boardWithNeeds(t, 200, 24, waitsList(boardNow, 4))
	raw := m.View().Content
	lines := strings.Split(ansi.Strip(raw), "\n")
	if len(lines) != 24 {
		t.Fatalf("the frame has %d lines, want 24", len(lines))
	}
	want := " ▲ 4 WAIT ON YOU · oldest 7h12m: talkable/talkable#11920 Fix referral widget alignment on mobile… · your call (fix) · n jumps to it"
	if got := strings.TrimRight(lines[1], " "); got != want {
		t.Errorf("line 1 = %q\nwant      %q", got, want)
	}
	if !strings.HasPrefix(lines[0], strings.Split(viewOf(plain), "\n")[0][:20]) {
		t.Errorf("line 0 is not the title: %q", lines[0])
	}
	if l := frameLine(raw, 1); !sgrRedBold.MatchString(l) {
		t.Errorf("the waits line is not bold red: %q", l)
	}
	if m.bodyHeight() != plain.bodyHeight()-1 {
		t.Errorf("body %d lines, %d without the waits line", m.bodyHeight(), plain.bodyHeight())
	}
	if n := strings.Count(viewOf(plain), "WAIT ON YOU"); n != 0 {
		t.Errorf("a board without the list draws the line")
	}

	one := boardWithNeeds(t, 200, 24, waitsList(boardNow, 1))
	mustContain(t, frameLine(viewOf(one), 1), "▲ 1 WAITS ON YOU · for 7h12m: talkable/talkable#11920 Fix referral")

	none := boardWithNeeds(t, 200, 24, needyou.List{Factory: true, Review: true})
	if got := strings.TrimSpace(frameLine(viewOf(none), 1)); got != "nothing waits on you" {
		t.Errorf("no wait: line 1 = %q", got)
	}
	if l := frameLine(none.View().Content, 1); sgrRedBold.MatchString(l) {
		t.Errorf("no wait is red: %q", l)
	}
	down := boardWithNeeds(t, 200, 24, needyou.List{Review: true})
	mustContain(t, frameLine(viewOf(down), 1), "nothing waits on you · the factory daemon's list not read")

	// Every view keeps it: the card, the help and the action log.
	for _, k := range []string{"enter", "?", "!"} {
		v, _ := send(t, m, keyMsg(k))
		mustContain(t, frameLine(viewOf(v), 1), "▲ 4 WAIT ON YOU · oldest 7h12m")
	}
}

// A narrow board cuts the waits line to its width, never onto a second
// line: the count and the oldest's age stay, the hint goes first, then the
// topic is cut, then the line.
func TestBoardWaitsLineFitsANarrowScreen(t *testing.T) {
	for _, w := range []int{60, 80, 100, 120} {
		m := boardWithNeeds(t, w, 24, waitsList(boardNow, 3))
		lines := strings.Split(viewOf(m), "\n")
		if len(lines) != 24 {
			t.Fatalf("%d columns: %d lines", w, len(lines))
		}
		l := lines[1]
		if ansi.StringWidth(l) > w {
			t.Errorf("%d columns: the line is %d wide: %q", w, ansi.StringWidth(l), l)
		}
		mustContain(t, l, "▲ 3 WAIT ON YOU · oldest 7h12m")
		if !strings.Contains(lines[2], "PR") && strings.Contains(lines[2], "WAIT") {
			t.Errorf("%d columns: the line wrapped: %q", w, lines[2])
		}
	}
	m := boardWithNeeds(t, 100, 24, waitsList(boardNow, 3))
	l := frameLine(viewOf(m), 1)
	mustContain(t, l, "talkable/talkable#11920 Fix referral", "your call (fix)")
	mustNotContain(t, l, "n jumps to it")
}

// A topic is the item's title without its tracker key; an item without
// one shows its key alone.
func TestWaitsLineShowsTheTopicBesideTheKey(t *testing.T) {
	st, g := newStyles(true), newGlyphs(IconsUnicode)
	it := needyou.Item{Key: "example/shop#7", Kind: needyou.KindPR, Line: "example/shop#7 your call", Wait: "your call",
		Repo: "example/shop", PR: 7, Since: boardNow.Add(-time.Hour), Daemon: needyou.DaemonFactory,
		Topic: needyou.Topic("[PR-28013] Upgrade Alpine 3.25 and nginx 1.29 in every image we build")}
	l := needyou.List{Factory: true, Review: true, Items: []needyou.Item{it}}
	got := ansi.Strip(waitsLine(st, g, l, boardNow, 200, "n jumps to it"))
	if want := " ▲ 1 WAITS ON YOU · for 1h: example/shop#7 Upgrade Alpine 3.25 and nginx 1.29 in… · your call (fix) · n jumps to it"; got != want {
		t.Errorf("line = %q\nwant   %q", got, want)
	}
	l.Items[0].Topic = ""
	got = ansi.Strip(waitsLine(st, g, l, boardNow, 200, "n jumps to it"))
	if want := " ▲ 1 WAITS ON YOU · for 1h: example/shop#7 · your call (fix) · n jumps to it"; got != want {
		t.Errorf("no topic: line = %q\nwant   %q", got, want)
	}
	ascii := ansi.Strip(waitsLine(st, newGlyphs(IconsASCII), l, boardNow, 200, ""))
	if !strings.HasPrefix(ascii, " ! 1 WAITS ON YOU | for 1h: example/shop#7 | your call (fix)") {
		t.Errorf("ASCII: %q", ascii)
	}
}

// n puts the board's cursor on the row of the oldest wait it shows, and on
// the next one at the next press, the oldest again after the last; a wait
// the board has no row of (a factory task) is passed over, and the line
// says so of an oldest it cannot show.
func TestBoardNJumpsToTheOldestWait(t *testing.T) {
	m := boardWithNeeds(t, 200, 24, waitsList(boardNow, 4))
	m, _ = send(t, m, keyMsg("G"))
	m, _ = send(t, m, keyMsg(boardWaitsKey))
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11920" {
		t.Fatalf("n landed on %s, want the oldest wait's talkable/talkable#11920", r.Ref)
	}
	m, _ = send(t, m, keyMsg(boardWaitsKey))
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11931" {
		t.Fatalf("n again landed on %s, want the next wait's talkable/talkable#11931", r.Ref)
	}
	m, _ = send(t, m, keyMsg(boardWaitsKey))
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11920" {
		t.Fatalf("n after the last landed on %s, want the oldest again", r.Ref)
	}
	// The card follows the cursor.
	m, _ = send(t, m, keyMsg("enter"), keyMsg(boardWaitsKey))
	if r, _ := m.selected(); m.mode != prbDetail || r.Ref != "talkable/talkable#11931" {
		t.Fatalf("n on the card: mode %v on %s", m.mode, r.Ref)
	}

	// The oldest is the factory's task: n goes to the oldest the board has.
	l := waitsList(boardNow, 3)
	l.Items = []needyou.Item{l.Items[1], l.Items[2]}
	m = boardWithNeeds(t, 200, 24, l)
	mustContain(t, frameLine(viewOf(m), 1), "PR-12360 Custom activities lose points on copy · ready to push · n jumps to the oldest here")
	m, _ = send(t, m, keyMsg(boardWaitsKey))
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11931" {
		t.Fatalf("n landed on %s, want talkable/talkable#11931", r.Ref)
	}
	l.Items = l.Items[:1]
	m = boardWithNeeds(t, 200, 24, l)
	mustContain(t, frameLine(viewOf(m), 1), "ready to push · on the factory screen")
}

// The mouse still hits the rows under the waits line: a click on a row's
// line selects that row.
func TestBoardClickHitsTheRowUnderTheWaitsLine(t *testing.T) {
	m := boardWithNeeds(t, 200, 24, waitsList(boardNow, 2))
	lines := strings.Split(viewOf(m), "\n")
	want := m.view[2]
	y := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, want.Title) })
	if y < 0 {
		t.Fatalf("no line shows %q", want.Title)
	}
	if i := m.rowAt(y); i != 2 {
		t.Fatalf("rowAt(%d) = %d, want 2", y, i)
	}
	m, _ = send(t, m, tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseLeft})
	if r, _ := m.selected(); r.Ref != want.Ref {
		t.Fatalf("the click selected %s, want %s", r.Ref, want.Ref)
	}
}

// The frame cache keys on the waits line: a new list draws a new frame.
func TestBoardFrameFollowsTheWaitsLine(t *testing.T) {
	m := boardWithNeeds(t, 200, 24, waitsList(boardNow, 2))
	before := viewOf(m)
	l := waitsList(boardNow, 3)
	m.needs = &l
	if after := viewOf(m); after == before || !strings.Contains(frameLine(after, 1), "3 WAIT ON YOU") {
		t.Fatalf("the frame did not follow the list:\n%s", frameLine(after, 1))
	}
}

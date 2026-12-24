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

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/needyou"
)

// reviewRow is an open PR of example/shop numbered n, titled title, on
// the board.
func reviewRow(n int, title string) PRBoardRow {
	return PRBoardRow{Ref: "example/shop#" + strconv.Itoa(n), Owner: "example", Repo: "shop", Number: n, Title: title, Author: "alice",
		State: "reviewed", GHState: "OPEN", ActivityAt: boardNow.Add(-24 * time.Hour)}
}

// The review daemon's part of what waits on you is, of each open PR, the
// first of: an attention no fixer works on or has in line (since the
// attention was raised, not since magnum last wrote the row), a stalemate
// the board shows (a reviewed PR: since magnum flagged it), your own PR's
// fresh verdict that needs you or its staging deploy before the merge
// (since the verdict began), and magnum's approval that needs yours (since
// magnum's review); each about its title without its tracker key (the
// issue key the board found too). An attention or a stalemate whose start
// no record keeps has no start (it sorts last), never the row's last
// write, which every poll moves; another start the row does not know is
// its last activity. A muted PR whose attention pill shows waits on you,
// as the factory screen's home says of your own. A PR a fixer works on or
// has in line (magnum's held fix, the factory's first cycle in line), a
// closed PR, one whose verdict is stale and one whose round is due wait on
// nobody.
func TestReviewNeedsAreWhatTheBoardSaysWaitsOnYou(t *testing.T) {
	raised, changed, verdict, reviewed := boardNow.Add(-72*time.Hour), boardNow.Add(-2*time.Minute), boardNow.Add(-2*time.Hour), boardNow.Add(-90*time.Minute)
	attention := reviewRow(1, "[PR-28013] Add Tailwind tokens to the theme")
	attention.State, attention.LastError, attention.ChangedAt, attention.AttentionSince = "needs_attention", "setup failed: bundle install", changed, raised
	fixing := reviewRow(2, "Fixing it")
	fixing.State, fixing.Fixing, fixing.ChangedAt = "needs_attention", "fixing 1/3 · claude-fix", changed
	stalemate := reviewRow(3, "PR-28014 Stalemate")
	stalemate.Issue = "PR-28014"
	stalemate.Stalemate, stalemate.ChangedAt, stalemate.StalemateSince = []string{"https://github.com/example/shop/pull/3#discussion_r1"}, changed, raised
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
	closed := reviewRow(11, "Closed")
	closed.GHState, closed.State = "MERGED", "needs_attention"
	held := reviewRow(12, "Fix held")
	held.State, held.FixHeld = "needs_attention", "after the restart"
	heldArgued := reviewRow(13, "Fix in line at the factory")
	heldArgued.Stalemate, heldArgued.FixHeld = []string{"https://github.com/example/shop/pull/13#discussion_r1"}, "when one of 2 fix loops is free"
	queuedArgued := reviewRow(14, "Argued, a round due")
	queuedArgued.State, queuedArgued.Stalemate = "queued", []string{"https://github.com/example/shop/pull/14#discussion_r1"}
	attentionUnknown := reviewRow(15, "Raised before the record")
	attentionUnknown.State, attentionUnknown.ChangedAt = "needs_attention", changed
	stalemateUnknown := reviewRow(16, "Flagged before the record")
	stalemateUnknown.Stalemate, stalemateUnknown.ChangedAt = []string{"https://github.com/example/shop/pull/16#discussion_r1"}, changed
	muted := reviewRow(17, "Muted while it needed you")
	muted.State, muted.Muted, muted.AttentionSince = "needs_attention", true, raised

	flagged := reviewRow(18, "Codex flagged it, then its judge got stuck")
	flagged.State, flagged.CodexFlag, flagged.AttentionKind, flagged.AttentionSince = "needs_attention", "Codex flagged · another judge", "agent_busy", raised
	flaggedOnly := reviewRow(19, "Codex flagged it")
	flaggedOnly.State, flaggedOnly.CodexFlag = "ineligible", "Codex flagged · never reviewed again"
	attention.AttentionKind = "failed"

	got := ReviewNeeds([]PRBoardRow{flagged, flaggedOnly, attention, fixing, stalemate, yours, stale, deploy, approve, lift, due, closed, held, heldArgued,
		queuedArgued, attentionUnknown, stalemateUnknown, muted})
	type want struct {
		key, wait, topic string
		since            time.Time
	}
	wants := []want{
		{"example/shop#18", "needs you: an agent of its last round is stuck", "Codex flagged it, then its judge got…", raised},
		{"example/shop#1", "needs you: its review kept failing", "Add Tailwind tokens to the theme", raised},
		{"example/shop#3", "stalemate", "Stalemate", raised},
		{"example/shop#4", "your move", "Your PR", verdict},
		{"example/shop#6", "deploy first", "Deploy first", verdict},
		{"example/shop#7", "your approval", "", reviewed},
		{"example/shop#8", "lift your ✗", "Lift", boardNow.Add(-24 * time.Hour)},
		{"example/shop#15", "needs you: its judge posted no review", "Raised before the record", time.Time{}},
		{"example/shop#16", "stalemate", "Flagged before the record", time.Time{}},
		{"example/shop#17", "needs you: its judge posted no review", "Muted while it needed you", raised},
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
	if !strings.Contains(got[1].Words, "magnum: setup failed: bundle install") {
		t.Errorf("the attention's words %q", got[1].Words)
	}
	for _, g := range got {
		if attention := strings.HasPrefix(g.Wait, "needs you: "); g.MustAct() != attention {
			t.Errorf("%s: cause %q, wait %q", g.Key, g.Cause, g.Wait)
		}
	}
}

// Every row the board marks as needing you has its item in the review
// daemon's part of the list, and no other row has one: over every mix of
// what a row can carry (its state, a stalemate, your own PR's verdict and
// staging deploy, magnum's approval that needs yours, a fixer at work or
// in line, a Codex flag, a draft, a mute, a PR GitHub closed, as the board's
// source fills them: magnum's approval of an open PR that is not a draft,
// a verdict and a stalemate of an open one), the board's own
// painter says what the row shows (its state cell: the needs-you pill,
// the attention pill, "argued"; the merge tag drawn yellow, whatever its
// word, a fixer's included), and a row shows it exactly when ReviewNeeds
// lists it, but for an attention or a stalemate whose fix waits in line,
// which the fixer takes (the factory screen's rule), and but for a flagged
// PR in needs_attention, whose state cell shows the flag: the list has it,
// since nothing else would say it.
func TestEveryRowTheBoardMarksAsNeedingYouHasAnItem(t *testing.T) {
	st := newStyles(true)
	p := &prbPainter{st: st, pal: newPRBPalette(st), g: newGlyphs(IconsASCII), now: boardNow}
	opens := []*PROpen{nil, {Verdict: "needs_you", Why: "1 reply", Short: "your call"}, {Verdict: "needs_you", Stale: true},
		{Verdict: "idle", Approved: true, Short: "approval"}, {Verdict: "idle", Merge: true, Approved: true, Short: "yes"},
		{Verdict: "fixing", Short: "fixing 1/3"}, {Verdict: "needs_you", Why: "1 reply", Short: "fixing 1/3"}}
	var rows []PRBoardRow
	n := 0
	for _, state := range []string{"reviewed", "needs_attention", "queued", "reviewing", "paused", "baseline"} {
		for _, argued := range []bool{false, true} {
			for _, open := range opens {
				for _, deploy := range []string{"", "deploy to a staging before the merge"} {
					for _, needsMe := range []string{"", NeedsMeApprove, NeedsMeLift} {
						for _, fix := range [][2]string{{"", ""}, {"fixing 1/3 · claude-fix", ""}, {"", "after the restart"}} {
							for _, other := range []string{"", "draft", "merged", "flag", "muted"} {
								n++
								r := reviewRow(n, "Row "+strconv.Itoa(n))
								r.State, r.DeployFirst, r.NeedsMe, r.Fixing, r.FixHeld = state, deploy, needsMe, fix[0], fix[1]
								if argued {
									r.Stalemate = []string{"https://github.com/example/shop/pull/" + strconv.Itoa(n) + "#discussion_r1"}
								}
								if open != nil {
									o := *open
									r.Open = &o
								}
								switch other { // the source reads magnum's approval of open PRs alone, and the rest of open ones
								case "draft":
									r.Draft, r.NeedsMe = true, ""
								case "merged":
									r.GHState, r.NeedsMe, r.Stalemate, r.Open = "MERGED", "", nil, nil
								case "flag":
									r.CodexFlag = "codex flagged"
								case "muted":
									r.Muted = true
								}
								rows = append(rows, r)
							}
						}
					}
				}
			}
		}
	}
	listed := map[string]bool{}
	for _, it := range ReviewNeeds(rows) {
		listed[it.Key] = true
	}
	bad := 0
	for _, r := range rows {
		cell := ansi.Strip(p.stateWaitCell(r).render(nil))
		tag, tagStyle, tagged := p.mergeTag(r)
		yours := tagged && tagStyle.Render(tag) == p.pal.yellow.Render(tag) // the tag drawn as waiting on you
		marked := strings.Contains(cell, "needs you") || strings.Contains(cell, "lift your") || strings.Contains(cell, "attention") ||
			strings.Contains(cell, "argued") || yours
		inLine := r.FixHeld != "" && (normState(rowState(r)) == "needs_attention" || arguedShown(r)) && !needsMeShown(r) && !yours
		key := "example/shop#" + strconv.Itoa(r.Number)
		stuck := r.CodexFlag != "" && r.GHState == "OPEN" && r.State == "needs_attention" && r.Fixing == "" && r.FixHeld == ""
		if want := marked && !inLine || stuck; want != listed[key] && bad < 10 {
			bad++
			t.Errorf("%s (state %s, argued %v, open %+v, deploy %q, needs me %q, fixing %q, held %q, draft %v, %s, flag %q, muted %v): "+
				"the board shows %q %q, listed %v", key, r.State, len(r.Stalemate) > 0, r.Open, r.DeployFirst, r.NeedsMe, r.Fixing, r.FixHeld,
				r.Draft, r.GHState, r.CodexFlag, r.Muted, cell, tag, listed[key])
		}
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

// When the factory's home was not read in full (needyou.List.HomeUnread:
// its registry is of another schema than this build's, or the read of your
// own PRs failed), the waits line says so: beside "nothing waits on you",
// and in the red line right after the count, which may then miss home's
// waits. So the line never says that nothing waits while it could not
// look.
func TestTheWaitsLineSaysWhenHomeWasNotRead(t *testing.T) {
	st, g := newStyles(true), newGlyphs(IconsUnicode)
	none := needyou.List{Factory: true, Review: true, HomeUnread: true}
	if got := ansi.Strip(waitsLine(st, g, none, boardNow, 200, "")); got != " nothing waits on you · the factory's home not read" {
		t.Errorf("nothing read of home: line = %q", got)
	}
	l := waitsList(boardNow, 1)
	l.HomeUnread = true
	want := " ▲ 1 WAITS ON YOU (the factory's home not read) · for 7h12m: talkable/talkable#11920 Fix referral widget alignment on mobile… · " +
		"your call (fix) · n jumps to it"
	if got := ansi.Strip(waitsLine(st, g, l, boardNow, 200, "n jumps to it")); got != want {
		t.Errorf("line = %q\nwant   %q", got, want)
	}
	if got := ansi.Strip(waitsLine(st, g, l, boardNow, 80, "n jumps to it")); !strings.HasPrefix(got, " ▲ 1 WAITS ON YOU (the factory's home not read) · for 7h12m: ") {
		t.Errorf("80 columns: line = %q", got)
	}
}

// When magnum's registry was not read (needyou.List.Review false: the
// review daemon's rows did not read), the red line says so right after the
// count, as it does for home, since the count then misses every wait of
// the review daemon (attentions, your approvals, stalemates). Both notes
// stand together when neither part read. Before, the line said it only
// beside "nothing waits on you".
func TestTheWaitsLineSaysWhenMagnumsRegistryWasNotRead(t *testing.T) {
	st, g := newStyles(true), newGlyphs(IconsUnicode)
	l := waitsList(boardNow, 1)
	l.Review = false
	if got := ansi.Strip(waitsLine(st, g, l, boardNow, 200, "")); !strings.HasPrefix(got, " ▲ 1 WAITS ON YOU (magnum's registry not read) · for 7h12m: ") {
		t.Errorf("magnum's registry not read: line = %q", got)
	}
	l.HomeUnread = true
	if got := ansi.Strip(waitsLine(st, g, l, boardNow, 200, "")); !strings.HasPrefix(got,
		" ▲ 1 WAITS ON YOU (magnum's registry not read, the factory's home not read) · for 7h12m: ") {
		t.Errorf("neither read: line = %q", got)
	}
}

// With [board] own_prs = "factory" the board leaves your own PRs to the
// factory screen (PRBoardOptions.OwnOnFactory): when the oldest wait is
// one of them, the line says that it is on the factory screen, and so does
// n, never that it is not in this view. A board that shows your PRs says
// that one it does not show is not in this view, but for home's wait of
// your PR that is the factory's (needyou.Item.From), which is on the
// factory screen.
func TestBoardSaysTheWaitOfYourOwnPRIsOnTheFactoryScreen(t *testing.T) {
	own := needyou.Item{Key: "example/widget#12", Kind: needyou.KindPR, Line: "example/widget#12 merge is yours", Wait: "merge is yours",
		Repo: "example/widget", PR: 12, Since: boardNow.Add(-9 * time.Hour), Daemon: needyou.DaemonReview, Topic: "Coupon rounding"}
	l := needyou.List{Factory: true, Review: true, Items: []needyou.Item{own}}
	m, _, _ := newBoard(t, 200, 24, PRBoardOptions{Needs: func(context.Context) needyou.List { return l },
		OwnOnFactory: func(pr string) bool { return pr == "example/widget#12" }})
	m, _ = send(t, m, m.loadCmd()())
	mustContain(t, frameLine(viewOf(m), 1), "Coupon rounding · merge is yours (review) · on the factory screen")
	m, _ = send(t, m, keyMsg(boardWaitsKey))
	mustContain(t, viewOf(m), "Nothing that waits on you is in this view: the oldest is on the factory screen.")

	plain := boardWithNeeds(t, 200, 24, l)
	mustContain(t, frameLine(viewOf(plain), 1), "Coupon rounding · merge is yours (review) · not in this view")

	// home's wait of your PR that is the factory's (its staging QA) is
	// acted on there, as `magnum goto` sends it, on any board
	qa := own
	qa.Line, qa.Wait, qa.From = "example/widget#12 QA bugs on void not handed", "QA bugs on void not handed", "qa"
	plain = boardWithNeeds(t, 200, 24, needyou.List{Factory: true, Review: true, Items: []needyou.Item{qa}})
	mustContain(t, frameLine(viewOf(plain), 1), "Coupon rounding · QA bugs on void not handed (qa) · on the factory screen")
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

// Every kind of attention the engine raises has fixed words of its own in
// the list (needyou cannot import them): a new kind needs its words there.
func TestEveryAttentionKindHasFixedWords(t *testing.T) {
	seen := map[string]string{}
	for _, k := range attention.Kinds() {
		words, ok := needyou.AttentionWords(k)
		if !ok || seen[words] != "" {
			t.Errorf("attention kind %q: words %q, known %v, shared with %q", k, words, ok, seen[words])
		}
		seen[words] = k
	}
	if needyou.CauseLeak != attention.KindIdentityLeak || needyou.CauseFix != attention.KindFix {
		t.Error("needyou's causes are not the attention's kinds")
	}
}

// A pause leads the red line of both screens in the words of what you do,
// as the first of the list and not "the oldest", since an older wait can
// follow it; no screen has a row of it, so n and a go to the first wait the
// screen has. A PR in needs_attention leads it with its fixed words. The
// frame drawn before a pause ended is not shown again after it.
func TestTheWaitsLineLeadsWithWhatOnlyYouCanEnd(t *testing.T) {
	l := waitsList(boardNow, 2)
	pause := needyou.Pause("claude", needyou.CauseLogin, boardNow.Add(-time.Hour), boardNow)
	pause.Daemon = needyou.DaemonReview
	l.Items = append([]needyou.Item{pause}, l.Items...)
	want := " ▲ 3 WAIT ON YOU · first 1h: " + pause.Line + " · n jumps to the first here"
	m := boardWithNeeds(t, 200, 24, l)
	if got := strings.TrimRight(frameLine(viewOf(m), 1), " "); got != want {
		t.Errorf("line = %q\nwant   %q", got, want)
	}
	l.Items = l.Items[:1]
	m = boardWithNeeds(t, 200, 24, l)
	mustContain(t, frameLine(viewOf(m), 1), "▲ 1 WAITS ON YOU · for 1h: "+pause.Line)
	if s := frameLine(viewOf(m), 1); strings.Contains(s, "view") || strings.Contains(s, "screen") {
		t.Errorf("a pause is no row of a screen: %q", s)
	}
	m.needs = &needyou.List{Factory: true, Review: true}
	if s := frameLine(viewOf(m), 1); !strings.Contains(s, "nothing waits on you") {
		t.Errorf("the pause ended and the line still says %q", s)
	}
	row := reviewRow(7, "Add Tailwind tokens")
	row.State, row.AttentionKind, row.AttentionSince = "needs_attention", "blocked", boardNow.Add(-time.Hour)
	l.Items = needyou.Merge(waitsList(boardNow, 1).Items, ReviewNeeds([]PRBoardRow{row}))
	mustContain(t, ansi.Strip(waitsLine(newStyles(true), newGlyphs(IconsUnicode), l, boardNow, 200, "")),
		"▲ 2 WAIT ON YOU · first 1h: example/shop#7 Add Tailwind tokens · needs you: its judge is blocked (review)")
}

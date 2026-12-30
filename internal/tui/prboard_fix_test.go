package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// A PR whose fixer works says so in its state cell, "fixing 1/3 ·
// claude-fix" (a narrow cell drops the role), and on its card; GitHub's
// merge outranks it. A PR switched out of autofix carries "fix off" among
// its tags beside "muted", on the board and on the card.
func TestTheBoardCellReadsFixing(t *testing.T) {
	m, _ := snoozeBoard(t, snzOpen, time.Time{})
	p := m.painter()
	fixing := PRBoardRow{Ref: "talkable/talkable#2", Owner: "talkable", Repo: "talkable", Number: 2, State: "reviewed", GHState: "OPEN",
		Title: "Guard the owner", Fixing: "fixing 1/3 · claude-fix"}
	if cell := strings.TrimSpace(ansi.Strip(p.stateWaitCell(fixing).render(nil))); cell != "fixing 1/3 · claude-fix" {
		t.Errorf("state cell = %q", cell)
	}
	if cell := strings.TrimSpace(ansi.Strip(p.cells(fixing, [3]int{}).stateFit(len(" fixing 1/3 ")).render(nil))); cell != "fixing 1/3" {
		t.Errorf("narrow state cell = %q", cell)
	}
	if card := ansi.Strip(strings.Join(p.cardContent(fixing, 160), "\n")); !strings.Contains(card, "fixing 1/3 · claude-fix") {
		t.Errorf("the card does not say the fixer works:\n%s", card)
	}
	merged := fixing
	merged.GHState = "MERGED"
	if cell := ansi.Strip(p.stateWaitCell(merged).render(nil)); strings.Contains(cell, "fixing") {
		t.Errorf("a merged PR's state cell = %q", cell)
	}
	waiting := PRBoardRow{State: "reviewed", GHState: "OPEN"}
	if cell := ansi.Strip(p.stateWaitCell(waiting).render(nil)); strings.Contains(cell, "fixing") {
		t.Errorf("a PR without a fixer at work: state cell = %q", cell)
	}

	off := fixing
	off.Fixing, off.Muted, off.FixOff = "", true, true
	if title := ansi.Strip(p.titleCell(off).render(nil)); !strings.Contains(title, "muted fix off Guard the owner") {
		t.Errorf("title cell = %q", title)
	}
	if card := ansi.Strip(strings.Join(p.cardContent(off, 160), "\n")); !strings.Contains(card, "fix off") {
		t.Errorf("the card lacks fix off:\n%s", card)
	}
	if title := ansi.Strip(p.titleCell(fixing).render(nil)); strings.Contains(title, "fix off") {
		t.Errorf("a PR with autofix on: title cell = %q", title)
	}

	// The card names who did it, and how an agent session's ends by itself.
	off.FixOffBy = `by the agent session "PR shepherd" since 12:30; the switch-off ends by itself at 13:30`
	if card := ansi.Strip(strings.Join(p.cardContent(off, 160), "\n")); !strings.Contains(card, "fix off: "+off.FixOffBy) {
		t.Errorf("the card does not say who switched the fixes off:\n%s", card)
	}
	on := off
	on.FixOff = false
	if card := ansi.Strip(strings.Join(p.cardContent(on, 160), "\n")); strings.Contains(card, "PR shepherd") {
		t.Errorf("a PR with its fixes on names who switched them off:\n%s", card)
	}
}

// A PR whose fix loop cannot be read (the factory's registry of a PR the
// factory fixes: the row's FixUnread, which its source fills) says so on its
// card, its control characters cleaned, and its state cell says no fixer
// at work; a PR whose loop reads says nothing of it.
func TestTheBoardCardSaysAFixLoopThatCannotBeRead(t *testing.T) {
	m, _ := snoozeBoard(t, snzOpen, time.Time{})
	p := m.painter()
	r := PRBoardRow{Ref: "zhuravel/trial#3", Owner: "zhuravel", Repo: "trial", Number: 3, State: "reviewed", GHState: "OPEN", Title: "Guard the owner",
		FixUnread: "the factory fixes this PR, and its fix loop cannot be read (file is not a database\x1b[2J)"}
	raw := strings.Join(p.cardContent(sanitizeRow(r), 160), "\n")
	if card := ansi.Strip(raw); !strings.Contains(card, "fix: the factory fixes this PR, and its fix loop cannot be read (file is not a database") ||
		strings.Contains(raw, "\x1b[2J") {
		t.Errorf("the card:\n%q", raw)
	}
	if cell := ansi.Strip(p.stateWaitCell(r).render(nil)); strings.Contains(cell, "fixing") {
		t.Errorf("state cell = %q", cell)
	}
	r.FixUnread = ""
	if card := ansi.Strip(strings.Join(p.cardContent(r, 160), "\n")); strings.Contains(card, "fix:") {
		t.Errorf("a loop that reads: the card says\n%s", card)
	}
}

// A PR whose fixer's pane works on a prompt of yours after its loop ended
// needing you (Fixing set, no loop: FixLoop false) says "fixing ·
// claude-fix" in its state cell ("fixing" when narrow) and keeps its
// attention: the title's mark, the card's attention pill and words beside
// the fixer at work, and d, which asks to mark the fixer's calls done. With
// no loop, K has nothing to stop and says so before asking, and P is not
// refused as if a loop worked on it.
func TestAFixerAtWorkOnYourPromptKeepsTheRowsAttention(t *testing.T) {
	const fixing = "fixing · claude-fix"
	needs := func(r *PRBoardRow) {
		r.Ref, r.Owner, r.Repo = "example/shop#5", "example", "shop"
		r.State, r.AttentionKind, r.LastError = "needs_attention", "fix", "fix: 1 finding needs your call"
		r.AttentionSum, r.Fixing = "4f1c2a9b7e3d5a60", fixing
	}
	m, act := fixBoard(t, needs)
	p := m.painter()
	r := actPR(needs)
	if cell := strings.TrimSpace(ansi.Strip(p.stateWaitCell(r).render(nil))); cell != fixing {
		t.Errorf("state cell = %q, want %q", cell, fixing)
	}
	if cell := strings.TrimSpace(ansi.Strip(p.cells(r, [3]int{}).stateFit(len(" fixing ")).render(nil))); cell != "fixing" {
		t.Errorf("narrow state cell = %q", cell)
	}
	if title := ansi.Strip(p.titleCell(r).render(nil)); !strings.HasPrefix(title, p.g.errMark+" ") {
		t.Errorf("title cell = %q, want the attention's mark first", title)
	}
	card, _ := send(t, m, keyMsg("enter"))
	for _, want := range []string{fixing, "attention", "1 finding needs your call", "d fixer's calls done"} {
		mustContain(t, viewOf(card), want)
	}
	m, _ = send(t, m, keyMsg("d"))
	if m.confirm == nil || m.confirm.what != "fix --done example/shop#5" || len(act.calls) != 0 {
		t.Errorf("d asked %+v, ran %v; want its question", m.confirm, act.calls)
	}
	m, act = fixBoard(t, needs)
	m, _ = send(t, m, keyMsg("K"))
	if m.confirm != nil || len(act.calls) != 0 {
		t.Errorf("K on a fixer at work with no loop asked %+v, ran %v", m.confirm, act.calls)
	}
	mustContain(t, viewOf(m), "no review of shop#5 is running or queued")
	m, _ = fixBoard(t, needs)
	m, _ = send(t, m, keyMsg("P"))
	if strings.Contains(viewOf(m), "a fix loop works on it") {
		t.Errorf("P on a fixer at work with no loop:\n%s", viewOf(m))
	}
}

// fixBoard is a board of one reviewed PR (talkable#5, one finding) edited by
// edit, with the cursor on it.
func fixBoard(t *testing.T, edit func(r *PRBoardRow)) (prBoardModel, *fakeActions) {
	t.Helper()
	m, _, act := newBoard(t, 170, 40, PRBoardOptions{})
	m, _ = send(t, m, prbDataMsg{rows: []PRBoardRow{actPR(edit)}})
	return m, act
}

// f asks before it has the PR's findings fixed, as the fixer's login; only y sends the
// request, and any other key (enter too) cancels.
func TestFAsksBeforeFixing(t *testing.T) {
	const want = "Fix the findings of talkable#5 as magnum's fixer?"
	m, act := fixBoard(t, nil)
	m, cmd := send(t, m, keyMsg("f"))
	if hasMsg[actionDoneMsg](execCmd(t, cmd)) || len(act.calls) != 0 {
		t.Fatalf("f alone ran %v", act.calls)
	}
	if m.confirm == nil || m.confirm.question != want {
		t.Fatalf("f asked %+v, want %q", m.confirm, want)
	}
	mustContain(t, viewOf(m), want+" y/N", "y confirms, any other key cancels")
	for _, no := range []string{"n", "esc", "enter", "x"} {
		if c, _ := send(t, m, keyMsg(no)); len(act.calls) != 0 || c.confirm != nil {
			t.Errorf("%s acted or left the question up: %v", no, act.calls)
		}
	}
	m, follow := boardAct(t, m, "y")
	if !slices.Equal(act.calls, []string{"fix talkable/talkable#5"}) || !hasMsg[prbDataMsg](follow) {
		t.Errorf("y called %v (refresh %v), want the fix of the row's ref", act.calls, hasMsg[prbDataMsg](follow))
	}
}

// f says, before asking anything, why there is nothing to fix; the daemon's
// refusal is not the first the user sees.
func TestFRefusesBeforeAsking(t *testing.T) {
	m, act := fixBoard(t, func(r *PRBoardRow) { r.Findings = nil })
	m, _ = send(t, m, keyMsg("f"))
	if m.confirm != nil || len(act.calls) != 0 {
		t.Errorf("f asked %+v, ran %v", m.confirm, act.calls)
	}
	mustContain(t, viewOf(m), "magnum has not reviewed this PR: nothing to fix")
}

// A review of magnum's that found nothing may still leave the fixer work:
// another reviewer's thread or comment that waits for an answer (spec 96,
// talkable#12054), or a conflict with the base (spec 5.6, talkable#12079).
// Only the daemon can tell, so f asks, says what the fixer would do, both,
// and sends the request; the daemon's refusal, when nothing waits, shows in
// the footer as any other.
func TestFOnAReviewThatFoundNothingAsksTheDaemon(t *testing.T) {
	const want = "Answer the other reviewers' open threads and comments on talkable#5, and merge its base if it conflicts, as magnum's fixer " +
		"(magnum's review of abcdef1 found nothing to fix)?"
	const refusal = "nothing to fix: the review on abcdef1 found nothing and no other reviewer's thread or comment waits for an answer"
	for _, c := range []struct {
		name string
		edit func(r *PRBoardRow)
	}{
		{"no findings", func(r *PRBoardRow) {
			r.Findings = &FindingsInfo{Verdict: "clean", Posted: "APPROVE", SHA: "abcdef1234"}
		}},
		{"only an earlier P3 still open", func(r *PRBoardRow) {
			r.Findings = &FindingsInfo{Verdict: "non_blocking", Posted: "COMMENT", SHA: "abcdef1234", Open: 1}
		}},
	} {
		m, act := fixBoard(t, c.edit)
		m, _ = send(t, m, keyMsg("f"))
		if m.confirm == nil || m.confirm.question != want || len(act.calls) != 0 {
			t.Fatalf("%s: f asked %+v, ran %v; want the question", c.name, m.confirm, act.calls)
		}
		act.err = errors.New(refusal)
		m, _ = boardAct(t, m, "y")
		if !slices.Equal(act.calls, []string{"fix talkable/talkable#5"}) {
			t.Errorf("%s: y called %v, want the fix of the row's ref", c.name, act.calls)
		}
		mustContain(t, viewOf(m), "fix talkable/talkable#5: "+refusal)
	}
}

// A review that posted nothing new but keeps an earlier P2 open ("Fix 1
// problem before merging") has something to fix: f asks, and its row says
// "1 open" where a clean review says "clean".
func TestFFixesAnEarlierFindingTheReviewKeepsOpen(t *testing.T) {
	m, act := fixBoard(t, func(r *PRBoardRow) {
		r.Findings = &FindingsInfo{Verdict: "non_blocking", Posted: "COMMENT", SHA: "abcdef1234", Fixed: 97, Open: 1, OpenProblems: 1, Answered: 14}
	})
	mustContain(t, viewOf(m), "1 open")
	m, _ = send(t, m, keyMsg("f"))
	if m.confirm == nil || m.confirm.question != "Fix the findings of talkable#5 as magnum's fixer?" || len(act.calls) != 0 {
		t.Fatalf("f asked %+v, ran %v; want the question", m.confirm, act.calls)
	}
}

// A head that kept the verdict of magnum's last posted review (a push that
// only merged the base, then a round that only replied in the threads) is
// the reviewed head although the review is on an older commit: f asks, and
// the daemon decides whether that review stood, as `magnum fix` does. A
// head magnum has not reviewed is still refused before asking
// (TestActionRefusalSaysWhyBeforeAsking).
func TestFFixesTheReviewAHeadKeptThroughARoundThatOnlyReplied(t *testing.T) {
	m, act := fixBoard(t, func(r *PRBoardRow) {
		r.HeadSHA, r.LastReview.CommitSHA = "9e80a11aaa", "9e80a11aaa"
		r.Findings = &FindingsInfo{Verdict: "non_blocking", Posted: "COMMENT", SHA: "abcdef1234", Fixed: 97, Open: 1, OpenProblems: 1, Answered: 14}
	})
	m, _ = send(t, m, keyMsg("f"))
	if m.confirm == nil || m.confirm.question != "Fix the findings of talkable#5 as magnum's fixer?" || len(act.calls) != 0 {
		t.Fatalf("f asked %+v, ran %v; want the question", m.confirm, act.calls)
	}
	boardAct(t, m, "y")
	if !slices.Equal(act.calls, []string{"fix talkable/talkable#5"}) {
		t.Errorf("y called %v, want the fix of the row's ref", act.calls)
	}
}

// F takes a PR out of autofix and puts it back: the label, the question and
// the call follow the row's flag, and only y sends it.
func TestShiftFTogglesFixOff(t *testing.T) {
	for _, c := range []struct {
		name  string
		edit  func(r *PRBoardRow)
		label string
		ask   string
		call  string
	}{
		{"autofix on", nil, "fix off", "Leave talkable#5's findings to you (no autofix)?", "fix --off talkable/talkable#5"},
		{"autofix off", func(r *PRBoardRow) { r.FixOff = true }, "fix on", "Autofix talkable#5 again?", "fix --on talkable/talkable#5"},
		{"autofix on, unreviewed", func(r *PRBoardRow) { r.Findings = nil }, "fix off", "Leave talkable#5's findings to you (no autofix)?",
			"fix --off talkable/talkable#5"},
	} {
		m, act := fixBoard(t, c.edit)
		var label string
		for _, it := range m.menuItems() {
			if it.key == "F" {
				label = it.label
				if !it.ok {
					t.Errorf("%s: the menu dims F", c.name)
				}
			}
		}
		if label != c.label {
			t.Errorf("%s: the menu entry of F reads %q, want %q", c.name, label, c.label)
		}
		m, cmd := send(t, m, keyMsg("F"))
		if hasMsg[actionDoneMsg](execCmd(t, cmd)) || len(act.calls) != 0 {
			t.Fatalf("%s: F alone ran %v", c.name, act.calls)
		}
		if m.confirm == nil || m.confirm.question != c.ask {
			t.Fatalf("%s: F asked %+v, want %q", c.name, m.confirm, c.ask)
		}
		if want := c.call; m.confirm.what != want {
			t.Errorf("%s: the action is named %q, want %q", c.name, m.confirm.what, want)
		}
		mustContain(t, viewOf(m), c.ask+" y/N")
		if n, _ := send(t, m, keyMsg("enter")); n.confirm != nil || len(act.calls) != 0 {
			t.Errorf("%s: enter acted or left the question up: %v", c.name, act.calls)
		}
		if _, follow := boardAct(t, m, "y"); !slices.Equal(act.calls, []string{c.call}) || !hasMsg[prbDataMsg](follow) {
			t.Errorf("%s: y called %v, want %q", c.name, act.calls, c.call)
		}
	}
}

// d says you did what a fix loop left you (`magnum fix --done`): on a row
// that needs attention for the fixer's calls it asks y/N, naming the head
// whose review stands, and only y sends it, with the attention the row
// showed (the digest of its stored error) as the one you saw, so an
// attention that changed while the question was up is refused; on a row that needs
// nothing of you, or attention of another kind, it is refused before
// anything is asked. The card offers it only where it runs, and the help
// names it.
func TestDMarksWhatTheFixerLeftDone(t *testing.T) {
	const sum = "4f1c2a9b7e3d5a60"
	needs := func(r *PRBoardRow) {
		r.State, r.AttentionKind, r.LastError = "needs_attention", "fix", "fix: 1 finding needs your call"
		r.AttentionSum = sum
	}
	const ask = "Mark what the fixer left on talkable#5 done: back to reviewed at abcdef1, no review runs?"
	m, act := fixBoard(t, needs)
	card, _ := send(t, m, keyMsg("enter"))
	mustContain(t, viewOf(card), "d fixer's calls done")
	m, cmd := send(t, m, keyMsg("d"))
	if hasMsg[actionDoneMsg](execCmd(t, cmd)) || len(act.calls) != 0 {
		t.Fatalf("d alone ran %v", act.calls)
	}
	if m.confirm == nil || m.confirm.question != ask || m.confirm.what != "fix --done talkable/talkable#5" {
		t.Fatalf("d asked %+v, want %q", m.confirm, ask)
	}
	mustContain(t, viewOf(m), ask+" y/N")
	if n, _ := send(t, m, keyMsg("enter")); n.confirm != nil || len(act.calls) != 0 {
		t.Errorf("enter acted or left the question up: %v", act.calls)
	}
	if _, follow := boardAct(t, m, "y"); !slices.Equal(act.calls, []string{"fix --done talkable/talkable#5"}) || !hasMsg[prbDataMsg](follow) {
		t.Errorf("y called %v, want the --done of the row's ref", act.calls)
	}
	if act.seen != sum {
		t.Errorf("y sent %q as the attention you saw, want the row's %q", act.seen, sum)
	}
	// The question stays as it was asked: data read while it is up does not change what y sends.
	m, later := fixBoard(t, needs)
	m, _ = send(t, m, keyMsg("d"))
	m, _ = send(t, m, prbDataMsg{rows: []PRBoardRow{actPR(func(r *PRBoardRow) { needs(r); r.AttentionSum = "0000000000000000" })}})
	if m.confirm == nil {
		t.Fatal("new data took the question down")
	}
	if boardAct(t, m, "y"); later.seen != sum {
		t.Errorf("y after new data sent %q, want the %q the question was asked on", later.seen, sum)
	}

	for _, c := range []struct {
		name string
		edit func(r *PRBoardRow)
		want string
	}{
		{"reviewed", nil, "talkable#5 does not need you (reviewed): the fixer left you nothing to mark done"},
		{"a round's failure", func(r *PRBoardRow) { needs(r); r.AttentionKind = "failed" },
			"talkable#5 needs attention for failed, not for what the fixer left you"},
	} {
		m, act := fixBoard(t, c.edit)
		card, _ := send(t, m, keyMsg("enter"))
		if strings.Contains(viewOf(card), "fixer's calls done") {
			t.Errorf("%s: the card offers d", c.name)
		}
		m, _ = send(t, m, keyMsg("d"))
		if m.confirm != nil || len(act.calls) != 0 {
			t.Errorf("%s: d asked %+v or ran %v", c.name, m.confirm, act.calls)
		}
		mustContain(t, viewOf(m), c.want)
	}
	m, _ = fixBoard(t, needs)
	help, _ := send(t, m, keyMsg("?"))
	mustContain(t, viewOf(help), "fix loop's calls done / merge base (asks y/N)")
}

// keptWords is an attention the factory kept itself on an ineligible PR of
// a manual repository (PRBoardRow.KeptAttention), as magnum would store it.
const keptWords = "fix: the fixer pushed c3c3c3c with 1 finding of the factory's local review left at its cap, which no re-review of " +
	"magnum's reads in a manual repository: P2 app/models/offer.rb:50 \"the total skips the last item\""

// d on a row whose factory loop kept an attention that magnum's row does
// not hold (an ineligible PR of a manual repository, which magnum's row
// says needs nothing of you) asks y/N instead of refusing: its question
// names the kept attention whole (it wraps), and y sends the digest of it
// that the row carries as the attention you saw, never one of magnum's
// row. Mutant: today's fixDoneRefusal (refused as ineligible).
func TestDOnAnAttentionTheFactoryKeptAsksWithItsWords(t *testing.T) {
	const sum = "6a6a6a6a6a6a6a6a"
	kept := func(r *PRBoardRow) {
		r.State, r.LastError, r.AttentionKind, r.Findings, r.LastReview = "ineligible", "", "", nil, nil
		r.KeptAttention, r.AttentionSum, r.Manual = keptWords, sum, true
	}
	const ask = "Mark what the fixer's loop left on talkable#5 done (" + keptWords + "): the factory lifts the attention it kept, no review runs?"
	m, act := fixBoard(t, kept)
	card, _ := send(t, m, keyMsg("enter"))
	mustContain(t, viewOf(card), "d fixer's calls done")
	m, _ = send(t, m, keyMsg("d"))
	if m.confirm == nil || m.confirm.question != ask || !m.confirm.wrap {
		t.Fatalf("d asked %+v, want %q, wrapped", m.confirm, ask)
	}
	mustContain(t, viewOf(m), "Mark what the fixer's loop left on talkable#5 done", "the total skips the last item", "y/N")
	if _, follow := boardAct(t, m, "y"); !slices.Equal(act.calls, []string{"fix --done talkable/talkable#5"}) || !hasMsg[prbDataMsg](follow) {
		t.Errorf("y called %v, want the --done of the row's ref", act.calls)
	}
	if act.seen != sum {
		t.Errorf("y sent %q as the attention you saw, want the kept attention's %q", act.seen, sum)
	}
}

// The help, the card's actions and the right-click menu name both keys.
func TestTheBoardNamesTheFixKeys(t *testing.T) {
	m, _ := fixBoard(t, nil)
	card, _ := send(t, m, keyMsg("enter"))
	mustContain(t, viewOf(card), "f fix findings", "F fix off")
	help, _ := send(t, m, keyMsg("?"))
	mustContain(t, viewOf(help), "f / F", "fix as the fixer / fix off or on (asks y/N)")
	off, _ := fixBoard(t, func(r *PRBoardRow) { r.FixOff = true })
	card, _ = send(t, off, keyMsg("enter"))
	mustContain(t, viewOf(card), "F fix on")
}

// The dashboard asks the same questions and calls the same actions; it does
// not know a PR's flag, so F there only takes a PR out of autofix.
func TestDashboardFixKeysAsk(t *testing.T) {
	data := dashData()
	data.Queue[0].State, data.Queue[0].Next = "reviewed", "watching for new pushes"
	for _, c := range []struct {
		key, ask, call string
	}{
		{"f", "Fix the findings of talkable#7 as magnum's fixer?", "fix talkable#7"},
		{"F", "Leave talkable#7's findings to you (no autofix)?", "fix --off talkable#7"},
	} {
		m, src, act := newDash(t, 220, 50)
		m, _ = send(t, m, dashDataMsg{data: data})
		m, cmd := send(t, m, keys("j", "j", c.key)...) // talkable#7, reviewed
		if len(execCmd(t, cmd)) != 0 || len(act.calls) != 0 || m.confirm == nil || m.confirm.question != c.ask {
			t.Fatalf("%s asked %+v (calls %v), want %q", c.key, m.confirm, act.calls, c.ask)
		}
		mustContain(t, viewOf(m), c.ask+" y/N")
		if n, _ := send(t, m, keyMsg("enter")); n.confirm != nil || len(act.calls) != 0 {
			t.Errorf("%s then enter acted or kept asking: %v", c.key, act.calls)
		}
		before := src.count()
		if _, follow := dashAct(t, m, "y"); !slices.Equal(act.calls, []string{c.call}) || !hasMsg[dashDataMsg](follow) || src.count() != before+1 {
			t.Errorf("%s then y called %v, want %q and a refresh", c.key, act.calls, c.call)
		}
	}
	m, _, _ := newDash(t, 220, 50)
	m, _ = send(t, m, keyMsg("?"))
	mustContain(t, viewOf(m), "fix the PR's findings as the fixer's login (asks y/N)", "no autofix (asks y/N)")
}

// K reaches a PR with a fix loop in either phase although the PR stays
// reviewed while the fixer works (PRBoardRow.FixLoop; Fixing names only the
// fixing phase): it asks, and y sends the abort that stops the fixer or ends
// the loop. A reviewed PR without a loop is still refused before asking.
func TestKAbortsAFixLoop(t *testing.T) {
	for _, edit := range []func(r *PRBoardRow){
		func(r *PRBoardRow) { r.FixLoop, r.Fixing = true, "fixing 1/3 · claude-fix" },
		func(r *PRBoardRow) { r.FixLoop = true }, // waiting for its next cycle
	} {
		m, act := fixBoard(t, edit)
		m, _ = send(t, m, keyMsg("K"))
		if m.confirm == nil || len(act.calls) != 0 {
			t.Fatalf("K on a PR with a fix loop asked %+v, ran %v", m.confirm, act.calls)
		}
		if _, _ = boardAct(t, m, "y"); !slices.Equal(act.calls, []string{"abort talkable/talkable#5"}) {
			t.Errorf("y called %v, want the abort of the row's ref", act.calls)
		}
	}
	m, act := fixBoard(t, nil)
	m, _ = send(t, m, keyMsg("K"))
	if m.confirm != nil || len(act.calls) != 0 {
		t.Errorf("K on a reviewed PR without a loop asked %+v, ran %v", m.confirm, act.calls)
	}
	mustContain(t, viewOf(m), "no review of talkable#5 is running or queued (reviewed)")
}

// K reaches a PR the factory fixes whose fix loop record does not read
// (PRBoardRow.FixUnread with FixLoop false, as the board fills an idle
// work's loop.json that does not read), as `magnum abort` does (the CLI's
// factoryLoopTarget): it asks, and y sends the abort, which the CLI routes
// to the factory's stop. A record that does not read is no loop at work,
// so P and c on the row are not refused as one: the daemon decides them.
func TestKStopsAFactoryLoopWhoseRecordDoesNotRead(t *testing.T) {
	unread := func(r *PRBoardRow) {
		r.Author = "zhuravel"
		r.FixUnread = "the factory fixes this PR, and its fix loop cannot be read (loop.json: unexpected end of JSON input)"
	}
	m, act := fixBoard(t, unread)
	m, _ = send(t, m, keyMsg("K"))
	if m.confirm == nil || len(act.calls) != 0 {
		t.Fatalf("K on a PR whose fix loop record does not read asked %+v, ran %v\n%s", m.confirm, act.calls, viewOf(m))
	}
	mustContain(t, viewOf(m), m.confirm.question+" y/N")
	if _, _ = boardAct(t, m, "y"); !slices.Equal(act.calls, []string{"abort talkable/talkable#5"}) {
		t.Errorf("y called %v, want the abort of the row's ref", act.calls)
	}
	for _, key := range []string{"P", "c"} {
		m, _, act := newBoard(t, 170, 40, PRBoardOptions{SelfLogins: boardSelf})
		m, _ = send(t, m, prbDataMsg{rows: []PRBoardRow{actPR(unread)}})
		m, _ = boardAct(t, m, key)
		if strings.Contains(viewOf(m), "a fix loop works on it") || len(act.calls) != 1 || m.confirm == nil {
			t.Errorf("%s on a PR whose fix loop record does not read called %v, asked %+v:\n%s", key, act.calls, m.confirm, viewOf(m))
		}
	}
}

// The dashboard knows a PR's fix loop from the status gather, on its slot's
// row (where a PR whose fixer works shows: it is reviewed, so in no queue)
// and on a queue row: K asks there and y sends the abort.
func TestDashboardKAbortsAFixLoop(t *testing.T) {
	data := dashData()
	data.Slots = []SlotRow{{Name: "review3", Folder: "~/Projects/talkable.review3", PRRef: "talkable#5", PRState: "reviewed",
		State: "busy", SlotState: "busy", DBs: "-", Disk: "4.0G", PRFixLoop: true}}
	data.Queue = []PRRow{{Ref: "talkable#7", Title: "Fix the referral widget", State: "reviewed", Next: "watching for new pushes", FixLoop: true}}
	for _, c := range []struct {
		keys []string
		call string
	}{
		{[]string{"K", "y"}, "abort talkable#5"},
		{[]string{"j", "K", "y"}, "abort talkable#7"},
	} {
		m, src, act := newDash(t, 220, 50)
		src.data = data
		m, _ = send(t, m, dashDataMsg{data: data})
		if _, _ = dashAct(t, m, c.keys...); !slices.Equal(act.calls, []string{c.call}) {
			t.Errorf("%v called %v, want %q", c.keys, act.calls, c.call)
		}
	}
	data.Slots[0].PRFixLoop = false
	m, _, act := newDash(t, 220, 50)
	m, _ = send(t, m, dashDataMsg{data: data}, keyMsg("K"))
	if m.confirm != nil || len(act.calls) != 0 {
		t.Errorf("K on a reviewed PR without a loop asked %+v, ran %v", m.confirm, act.calls)
	}
}

// The dashboard's F follows the PR's opt-out of autofix as the board's does:
// on a row switched out it reads "fix on", asks to autofix the PR again and
// sends --on.
func TestDashboardFTogglesFixOff(t *testing.T) {
	data := dashData()
	data.Slots = []SlotRow{{Name: "review3", Folder: "~/Projects/talkable.review3", PRRef: "talkable#5", PRState: "reviewed",
		State: "busy", SlotState: "busy", DBs: "-", Disk: "4.0G", PRFixOff: true}}
	data.Queue = []PRRow{{Ref: "talkable#7", Title: "Fix the referral widget", State: "reviewed", Next: "watching for new pushes"}}
	for _, c := range []struct {
		keys             []string
		label, ask, call string
	}{
		{nil, "fix on", "Autofix talkable#5 again?", "fix --on talkable#5"},
		{[]string{"j"}, "fix off", "Leave talkable#7's findings to you (no autofix)?", "fix --off talkable#7"},
	} {
		m, src, act := newDash(t, 220, 50)
		src.data = data
		m, _ = send(t, m, dashDataMsg{data: data})
		m, _ = send(t, m, keys(c.keys...)...)
		label := ""
		for _, it := range m.menuItems() {
			if it.key == "F" {
				label = it.label
			}
		}
		if label != c.label {
			t.Errorf("%v: the menu entry of F reads %q, want %q", c.keys, label, c.label)
		}
		m, _ = send(t, m, keyMsg("F"))
		if m.confirm == nil || m.confirm.question != c.ask {
			t.Fatalf("%v: F asked %+v, want %q", c.keys, m.confirm, c.ask)
		}
		if _, _ = dashAct(t, m, "y"); !slices.Equal(act.calls, []string{c.call}) {
			t.Errorf("%v: y called %v, want %q", c.keys, act.calls, c.call)
		}
	}
}

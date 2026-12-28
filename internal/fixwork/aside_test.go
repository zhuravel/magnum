package fixwork

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/store"
)

// What waits for you holds no other work of the PR (DECISIONS "One open
// question holds no other work of a PR").

// raiseFacts are idleFacts of an own PR whose attention is the look's own
// raise of item, which a loop was handed.
func raiseFacts(item Item) Facts {
	f := idleFacts()
	f.PR.State = store.PRNeedsAttention
	f.Attention, f.Raised, f.RaiseAside = attention.KindFix, true, true
	f.Items = []Item{item}
	f.Ledger.Handed = map[string]time.Time{item.Key: openNow.Add(-2 * time.Hour)}
	f.Ledger.Reviews = []string{ReviewKey("r1")}
	f.Ledger.Raised = []string{item.Key}
	return f
}

// baseConflict is a conflict of f's head with its base.
func baseConflict(f Facts) Item {
	return Item{Key: conflictKey(f.PR.HeadSHA), Class: ClassMagnum, Kind: ItemConflict, URL: prPage}
}

// A person's item the look raised waits for you alone while nothing else is
// open, and the verdict says so (Aside); a conflict with the base beside it
// starts a loop, whose words name the item that waits, and that loop stands
// while it runs. A bot's item holds the start as it did before the raise.
func TestAnItemTheLookRaisedHoldsNoOtherWork(t *testing.T) {
	f := raiseFacts(personThread(4100))
	v, work, _ := DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
	if len(work) != 0 || !v.Aside {
		t.Errorf("work %v, aside %v; want the item alone, which waits aside", work, v.Aside)
	}

	f.Items = append(f.Items, baseConflict(f))
	v, work, needs := DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "starts a fix loop on 1 conflict with the base; 1 item waits for you: 1 thread of a person")
	if len(work) != 1 || work[0].Kind != ItemConflict || len(needs) != 1 {
		t.Errorf("work %v, needs %v; want the conflict, the item beside it", work, needs)
	}

	f.Fix = &FixState{Cycle: 1, Cap: 3, Phase: FixPhaseFixing, Waits: []string{personThread(4100).Key}}
	v, _, _ = DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "fixing, cycle 1 of 3")
	f.Fix.Waits = nil
	f.Items[0].TwinAt = openNow // you decided its twin since: it is the loop's work, not what it leaves alone
	v, _, _ = DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "fixing, cycle 1 of 3")
	f.Items[0].TwinAt = time.Time{} // a loop by hand over the raise
	v, _, _ = DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")

	f = raiseFacts(personThread(4100))
	f.RaiseAside = false // a call it cannot carry stands beside the raise
	f.Items = append(f.Items, baseConflict(f))
	if v, work, _ = DecideOpen(f); v.Verdict != OpenNeedsYou || len(work) != 0 || v.Aside {
		t.Errorf("%s %q work %v aside %v beside a call the loop cannot carry", v.Verdict, v.Why, work, v.Aside)
	}

	f = raiseFacts(botThread(4100))
	f.Items = append(f.Items, baseConflict(f))
	if v, work, _ = DecideOpen(f); v.Verdict != OpenNeedsYou || len(work) != 0 || v.Aside {
		t.Errorf("%s %q work %v aside %v beside a bot's item", v.Verdict, v.Why, work, v.Aside)
	}
}

// A call that waits alone is aside of nothing else (Aside), but not while CI
// runs or a red check needs you too.
func TestACallThatIsAllThatIsOpenSaysSo(t *testing.T) {
	f := callFacts(personThread(4100))
	if v, _, _ := DecideOpen(f); !v.Aside {
		t.Errorf("%s %q is not aside", v.Verdict, v.Why)
	}
	f.CI.Pending = true
	if v, _, _ := DecideOpen(f); v.Aside {
		t.Error("a call beside running CI says nothing else is open")
	}
}

// Two reviewers said the same of one line, and the fixer left you a call in
// each thread. Your decision in one counts for both: the other's item is
// decided too, and work again for a loop that starts after the decision,
// also a bot's, which else holds every start. A thread on another line and
// one whose reviewer approved since are not.
func TestADecisionCountsForItsTwinThread(t *testing.T) {
	th := func(id int64, line int, login string) ExternalThread {
		return ExternalThread{CommentID: id, Path: "lib/sandbox.rb", Line: line, Comments: []ExternalComment{{ID: id, Author: login}}}
	}
	decided := th(4100, 185, "rev-ann")
	decided.Decision, decided.DecisionURL = true, "https://example.test/d"
	decided.Comments = append(decided.Comments, ExternalComment{ID: 4101, URL: decided.DecisionURL, CreatedAt: RFC3339(openNow)})
	accepted := th(4400, 185, "rev-bob")
	accepted.Accepted = true
	items := OthersItemsOf(LookRead{Items: ExternalItems{Threads: []ExternalThread{decided, th(4200, 185, "lint[bot]"), th(4300, 18, "rev-ann"), accepted}}}, QuietRules{})
	for id, want := range map[int64]bool{4100: true, 4200: true, 4300: false, 4400: false} {
		if got := DecisionOf(items, id); got != want {
			t.Errorf("thread %d decided = %v, want %v", id, got, want)
		}
	}
	handed := func(at time.Time) Ledger {
		l := Ledger{Handed: map[string]time.Time{}}
		for _, it := range items[1:] {
			l.Handed[it.Key] = at
		}
		return l
	}
	work, _ := SortOpen(items, handed(openNow.Add(-time.Hour)))
	if len(work) != 2 || work[1].Key != ThreadKey(4200, 4200) {
		t.Errorf("work = %v, want the decided thread and its twin", work)
	}
	if work, _ = SortOpen(items, handed(openNow.Add(time.Hour))); len(work) != 1 {
		t.Errorf("work = %v: a twin a loop was handed after the decision is work for ever", work)
	}
}

// The fixer's file gives it the twin's thread with your decision's link, and
// takes the waiting mark off it; the other threads stay as they were.
func TestTheFixersFileLinksADecisionInATwinThread(t *testing.T) {
	th := func(id int64, line int) ExternalThread {
		return ExternalThread{CommentID: id, Path: "lib/a.rb", Line: line, Comments: []ExternalComment{{ID: id}}}
	}
	decided, answered := th(1, 9), th(5, 9)
	decided.Decision, decided.DecisionURL = true, "https://example.test/d"
	answered.Answered = true
	x := ExternalItems{Threads: []ExternalThread{th(2, 9), th(3, 10), answered}, Decisions: []ExternalThread{decided}}
	got := x.Waiting([]string{"call:2", "call:3"}).Twinned()
	if got.Threads[0].TwinURL != decided.DecisionURL || got.Threads[0].Waits {
		t.Errorf("the twin = %+v, want the decision's link and no wait", got.Threads[0])
	}
	if got.Threads[1].TwinURL != "" || !got.Threads[1].Waits || got.Threads[2].TwinURL != "" {
		t.Errorf("the others = %+v, want them as they were", got.Threads[1:])
	}
	if x.Threads[0].TwinURL != "" {
		t.Error("the read the look keeps was changed")
	}
}

// The items a held loop's calls ask already are told from the rest.
func TestTheItemsAHeldLoopsCallsAskAreKnown(t *testing.T) {
	why := "fix: " + attention.FixCallsText([]attention.FixCall{callIn(4100)}, "", "/r/fx-fixer.md")
	rest := WithoutAsked([]Item{personThread(4100), personThread(4200)}, why)
	if len(rest) != 1 || rest[0].Key != personThread(4200).Key {
		t.Errorf("not asked = %v, want the other thread", rest)
	}
	for keys, want := range map[string]bool{"thread:4100@4100": true, "thread:4100@4107": true, "thread:4100@4100 thread:4200@4200": false, "rthread:4100": true, "remark:4100": false, "": false} {
		if got := AskedKeys(strings.Fields(keys), why); got != want {
			t.Errorf("AskedKeys(%q) = %v", keys, got)
		}
	}
	if AskedKeys([]string{"thread:4100@4100"}, "") {
		t.Error("no attention asks something")
	}
	if !slices.Equal(WithoutAsked([]Item{personThread(4100)}, ""), []Item{personThread(4100)}) {
		t.Error("no attention drops an item")
	}
}

// Your decision counts for a thread on the same line alone: not for one on a
// deleted line of the same number, nor for one whose line moved since. Of
// two decisions on the line the newer one counts.
func TestATwinIsOnTheSameLineAndTheNewestDecisionCounts(t *testing.T) {
	th := func(id int64, side string, outdated bool, decided time.Time) ExternalThread {
		x := ExternalThread{CommentID: id, Path: "lib/a.rb", Line: 23, Side: side, Outdated: outdated, Comments: []ExternalComment{{ID: id}}}
		if !decided.IsZero() {
			x.Decision, x.DecisionURL = true, "https://example.test/"+RFC3339(decided)
			x.Comments = append(x.Comments, ExternalComment{ID: id + 1, URL: x.DecisionURL, CreatedAt: RFC3339(decided)})
		}
		return x
	}
	newest := openNow.Add(time.Hour)
	x := ExternalItems{Threads: []ExternalThread{th(10, "RIGHT", false, openNow), th(20, "RIGHT", false, newest),
		th(30, "RIGHT", false, time.Time{}), th(40, "LEFT", false, time.Time{}), th(50, "RIGHT", true, time.Time{})}}.Twinned()
	if got := x.Threads[2]; !got.TwinAt.Equal(newest) || got.TwinURL != x.Threads[1].DecisionURL {
		t.Errorf("the twin has the decision of %s (%s), want the newest", got.TwinAt, got.TwinURL)
	}
	if x.Threads[3].TwinURL != "" || x.Threads[4].TwinURL != "" {
		t.Errorf("a deleted line or an old one took the decision: %+v", x.Threads[3:])
	}
	if n := len(x.Decided()); n != 3 {
		t.Errorf("%d threads are decided, want both decisions and the twin", n)
	}
}

// A thread that a loop got again after your decision in its twin, and left
// to you, is no work once more: the first hand-over's time stays, and the
// newest loop's start counts. A decision made while that loop ran does.
func TestATwinsDecisionStartsOneLoop(t *testing.T) {
	it := personThread(4100)
	it.TwinAt = openNow
	var l Ledger
	l.Hand(it.Key, openNow.Add(-time.Hour), openNow.Add(-2*time.Hour))
	if work, _ := SortOpen([]Item{it}, l); len(work) != 1 {
		t.Fatalf("work = %v after the decision, want the thread", work)
	}
	l.Hand(it.Key, openNow.Add(2*time.Hour), openNow.Add(time.Hour))
	if work, needs := SortOpen([]Item{it}, l); len(work) != 0 || len(needs) != 1 {
		t.Errorf("work %v, needs %v after the loop that got the decision, want it left to you", work, needs)
	}
	if !l.Handed[it.Key].Equal(openNow.Add(-time.Hour)) {
		t.Errorf("handed at %s, want the first time", l.Handed[it.Key])
	}
	it.TwinAt = openNow.Add(90 * time.Minute) // while the loop ran
	if work, _ := SortOpen([]Item{it}, l); len(work) != 1 {
		t.Error("a decision made while the loop ran is lost")
	}
}

// A thread the fixer answered twice, whose reviewer answered again, is a new
// item no loop was handed; your decision in its twin makes it work.
func TestATwinsDecisionReopensAThreadAnsweredTwice(t *testing.T) {
	it := botThread(4100)
	it.FixerReplies = 2
	if work, needs := SortOpen([]Item{it}, Ledger{}); len(work) != 0 || len(needs) != 1 {
		t.Fatalf("work %v, needs %v without a decision", work, needs)
	}
	it.TwinAt = openNow
	if work, _ := SortOpen([]Item{it}, Ledger{}); len(work) != 1 {
		t.Errorf("work = %v, want the thread", work)
	}
}

// A loop beside a raised thread that a fixer resolved without an answer is
// known as that loop: its waits name the thread, though its file does not.
func TestALoopBesideAResolvedThreadIsKnown(t *testing.T) {
	it := personThread(4100)
	it.Resolved = true
	if !besideRaise(&FixState{Waits: waitsOf([]Item{it})}, []string{it.Key}, nil) {
		t.Error("the loop beside the raise is taken for one over it")
	}
}

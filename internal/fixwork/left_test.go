package fixwork

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/store"
)

// leftEntry is a fixer's "## Needs you" entry of a local review's finding,
// which no thread on GitHub carries.
const leftEntry = "F1 P2 docs/adr.md:29: took the safer option; the review leaves the choice to you"

// colleagueReview is a colleague's change request, a review body no loop was
// handed.
func colleagueReview(id int64) Item {
	return Item{Key: "remark:" + itoa(id), Class: ClassPerson, Kind: ItemReview, URL: prPage + "#pullrequestreview-" + itoa(id),
		ChangesAt: openNow.Add(-30 * time.Minute)}
}

// leftFacts are idleFacts of an own PR that needs attention for what a fix
// loop held for you left (entries, as its record carries them: Left),
// magnum's clean review of the head handed to that loop, and items open.
func leftFacts(entries []string, items ...Item) Facts {
	f := idleFacts()
	f.PR.State = store.PRNeedsAttention
	f.Attention = attention.KindFix
	f.Items = items
	f.Ledger.Reviews = []string{ReviewKey("r1")}
	f.Left = []FixCarry{{Report: "/reviews/fix/8/aaaa/fx-fixer.md", NeedsYou: entries}}
	return f
}

// On 2026-12-10 an own PR's fix loop ended needing you for a local review's
// finding (F1) alone, and a colleague's change request that came after
// waited 33 minutes behind it, until `magnum fix --done`. A person's review
// work that no loop was handed now starts a loop at once beside what the
// held loop left you: the work alone is the loop's, its words name the
// leftover that still waits for you, and magnum's review of the head is no
// round due (the attention is the loop's own). What holds the start (a
// pause) names it too.
func TestAPersonsChangeRequestStartsALoopBesideWhatAHeldLoopLeft(t *testing.T) {
	for name, item := range map[string]Item{"a review body": colleagueReview(9001), "a thread": personThread(4100)} {
		t.Run(name, func(t *testing.T) {
			f := leftFacts([]string{leftEntry}, item)
			v, work, needs := DecideOpen(f)
			wantVerdict(t, v, OpenFixing, "starts a fix loop on 1 ")
			wantVerdict(t, v, OpenFixing, "; 1 finding a loop left waits for you (local finding F1 P2 docs/adr.md:29)")
			if len(work) != 1 || work[0].Key != item.Key || len(needs) != 0 {
				t.Errorf("work %v, needs %v; want the person's item alone as the work", work, needs)
			}

			f.Pause = "fixes paused"
			v, work, _ = DecideOpen(f)
			wantVerdict(t, v, OpenWaits, "waits for `magnum resume`; 1 finding a loop left waits for you")
			if len(work) != 0 {
				t.Errorf("work = %v under a pause", work)
			}
		})
	}
}

// The PR's description the fixer left you waits beside the loop as a local
// finding does while magnum's review of the head has no `Description: ✗`
// line: no fixer of the new loop is handed it.
func TestTheDescriptionALoopLeftWaitsBesideANewLoop(t *testing.T) {
	f := leftFacts([]string{leftEntry, "101 description: the Test Plan's proof ran at an older head"}, colleagueReview(9001))
	v, _, _ := DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "2 findings a loop left wait for you (local finding F1 P2 docs/adr.md:29, 101 description)")
}

// Rule 2 still holds the start, as before, where a new loop's fixer would
// be handed again what the held loop left you, or where no person's review
// work is open: a call in magnum's own thread (its review keeps the
// finding open), the description while magnum's review has a `Description:
// ✗` line, a conflict with the base, an entry magnum cannot read; and work
// of a bot's, magnum's own new review, or a person's conversation comment
// alone. A PR with nothing left recorded (an engine's look, which records
// none) is rule 2's too.
func TestALeftoverANewLoopWouldTakeOrNoPersonsReviewStillHoldsTheStart(t *testing.T) {
	comment := Item{Key: "remark:9002", Class: ClassPerson, Kind: ItemComment, URL: prPage + "#issuecomment-9002"}
	for _, tc := range []struct {
		name      string
		entries   []string
		items     []Item
		described bool
		noLeft    bool
	}{
		{name: "a call in magnum's thread", entries: []string{"4400000911 P2 app/models/offer.rb:43: not fixed. The author's call."},
			items: []Item{colleagueReview(9001)}},
		{name: "the description magnum's review asks again", entries: []string{"101 description: not fixed."},
			items: []Item{colleagueReview(9001)}, described: true},
		{name: "a conflict", entries: []string{"conflict in app/a.rb: merge the base by hand"}, items: []Item{colleagueReview(9001)}},
		{name: "an entry magnum cannot read", entries: []string{"see the report"}, items: []Item{colleagueReview(9001)}},
		{name: "a bot's thread alone", entries: []string{leftEntry}, items: []Item{botThread(4100)}},
		{name: "a person's comment alone", entries: []string{leftEntry}, items: []Item{comment}},
		{name: "nothing left recorded", entries: []string{leftEntry}, items: []Item{colleagueReview(9001)}, noLeft: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := leftFacts(tc.entries, tc.items...)
			f.Described = tc.described
			if tc.noLeft {
				f.Left = nil
			}
			v, work, _ := DecideOpen(f)
			wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
			if len(work) != 0 {
				t.Errorf("work = %v: the attention holds the start", work)
			}
		})
	}
}

// What a loop left waits beside work that waits for its start, and beside
// the day's cap of loops, where nothing starts: the cap's words name it.
// magnum's own new review beside the person's review is the loop's work
// too.
func TestWhatALoopLeftIsNamedWhileThePersonsWorkWaits(t *testing.T) {
	f := leftFacts([]string{leftEntry}, colleagueReview(9001))
	f.Ledger.Starts = []time.Time{openNow.Add(-time.Hour), openNow.Add(-50 * time.Minute), openNow.Add(-40 * time.Minute)}
	v, work, _ := DecideOpen(f)
	if v.Verdict == OpenFixing || len(work) != 0 {
		t.Errorf("verdict %+v, work %v at the day's cap", v, work)
	}
	wantVerdict(t, v, v.Verdict, "1 finding a loop left waits for you")

	f = leftFacts([]string{leftEntry}, colleagueReview(9001), Item{Key: ReviewKey("r2"), Class: ClassMagnum, Kind: ItemFindings, URL: prPage})
	f.Sum.RunID, f.Sum.Counts[2] = "r2", 1
	v, work, _ = DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "1 finding a loop left waits for you")
	if len(work) != 2 {
		t.Errorf("work = %v, want the person's review and magnum's", work)
	}
}

// Where rule 2 holds the start, the verdict names the person's review work
// that waits behind the attention (Behind: the links of their threads and
// review bodies), which the factory's heartbeat asks you about once; a
// bot's thread is none of it.
func TestRule2NamesThePersonsReviewWorkBehindTheAttention(t *testing.T) {
	review := colleagueReview(9001)
	f := leftFacts([]string{"4400000911 P2 app/models/offer.rb:43: not fixed. The author's call."}, review, botThread(4100))
	v, _, _ := DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
	if len(v.Behind) != 1 || v.Behind[0] != review.URL || v.BehindHold != BehindAttention {
		t.Errorf("Behind = %v (%q), want the person's review alone behind the attention", v.Behind, v.BehindHold)
	}
	f.Items = []Item{botThread(4100)}
	if v, _, _ := DecideOpen(f); len(v.Behind) != 0 || v.BehindHold != "" {
		t.Errorf("Behind = %v (%q) behind a bot's thread alone", v.Behind, v.BehindHold)
	}
}

// On 2026-12-10 a person's two change requests on an own PR started no loop
// for two hours: the PR's third loop of the day had started, and the day's
// cap held the start. Your stop of a loop (`magnum abort`) holds the head the
// same way. Both verdicts name the person's review work behind them, which
// the factory's heartbeat asks you about, and a bot's thread alone is no
// person's review.
func TestTheStopAndTheDaysCapNameThePersonsReviewWorkBehindThem(t *testing.T) {
	review := colleagueReview(9001)
	holds := map[string]struct {
		hold    func(*Facts)
		verdict string
		why     string
		named   string
	}{
		"the day's cap": {func(f *Facts) {
			f.Ledger.Starts = []time.Time{openNow.Add(-5 * time.Hour), openNow.Add(-3 * time.Hour), openNow.Add(-time.Hour)}
		}, OpenNeedsYou, "3 loops today: f starts another", BehindCap},
		"your stop": {func(f *Facts) {
			f.Ledger.Stopped = &StopHold{Head: f.PR.HeadSHA, At: openNow.Add(-20 * time.Minute)}
		}, OpenWaits, "you stopped its fix loop", BehindStop},
	}
	for name, c := range holds {
		t.Run(name, func(t *testing.T) {
			f := idleFacts()
			f.Items = []Item{review, botThread(4100)}
			c.hold(&f)
			v, _, _ := DecideOpen(f)
			wantVerdict(t, v, c.verdict, c.why)
			if len(v.Behind) != 1 || v.Behind[0] != review.URL || v.BehindHold != c.named {
				t.Errorf("Behind = %v (%q), want the person's review alone behind %q", v.Behind, v.BehindHold, c.named)
			}
			f.Items = []Item{botThread(4100)}
			if v, _, _ := DecideOpen(f); len(v.Behind) != 0 || v.BehindHold != "" {
				t.Errorf("Behind = %v (%q) behind a bot's thread alone", v.Behind, v.BehindHold)
			}
		})
	}
}

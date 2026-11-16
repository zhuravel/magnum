package fixwork

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// besideRef is how `magnum fix` names PR #2 in the calls.
const besideRef = "talkable/talkable#2"

// callIn is the fixer's call to decide another reviewer's finding in the
// thread whose first comment is id, at lib/sandbox.rb:185.
func callIn(id int64) attention.FixCall {
	return attention.DeclinedCall(itoa(id), prPage+"#discussion_r"+itoa(id), "", "lib/sandbox.rb:185", besideRef, false)
}

// botThread is a bot reviewer's unanswered thread item.
func botThread(id int64) Item {
	return Item{Key: ThreadKey(id, id), Class: ClassBot, Kind: ItemThread, URL: prPage + "#discussion_r" + itoa(id), By: "review-bot"}
}

// callFacts are idleFacts of an own PR that needs attention for the fixer's
// call alone, left in the thread of item, which an earlier loop was handed:
// the facts the look gives with the call open (Calls).
func callFacts(item Item) Facts {
	f := idleFacts()
	f.PR.State = store.PRNeedsAttention
	f.Attention = attention.KindFix
	f.Items = []Item{item}
	f.Ledger.Handed = map[string]time.Time{item.Key: openNow.Add(-2 * time.Hour)}
	f.Ledger.Reviews = []string{ReviewKey("r1")}
	f.Calls = []attention.FixCall{callIn(4100)}
	return f
}

// A call the fixer left you with nothing else open still waits for you, as
// before: the attention needs you, whether the call is in a person's thread
// or a bot's, and no loop starts. Neither red required CI (no CI fix starts
// beside a call) nor a person's handed item beside it is work for a loop:
// rule 8 and rule 11 come after the attention, which holds them.
func TestADecisionCallAloneStillWaitsForYou(t *testing.T) {
	for name, item := range map[string]Item{"a person's thread": personThread(4100), "a bot's thread": botThread(4100)} {
		t.Run(name, func(t *testing.T) {
			f := callFacts(item)
			v, work, _ := DecideOpen(f)
			wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
			if len(work) != 0 {
				t.Errorf("work = %v beside the call alone", work)
			}

			f = callFacts(item)
			f.CI = OpenCI{Failed: "required check rspec", FailedRuns: []CIFailedCheck{{Name: "rspec"}}}
			f.CIFix = CIFixFacts{On: true, Base: CIBasePassed}
			v, work, _ = DecideOpen(f)
			wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
			if len(work) != 0 {
				t.Errorf("work = %v: a CI fix beside the call", work)
			}
			if g := f; true { // without the call, the same red CI starts a CI fix
				g.Attention, g.Calls, g.PR.State, g.Items = "", nil, store.PRReviewed, nil
				if v, _, _ := DecideOpen(g); v.Verdict != OpenFixing || !strings.Contains(v.Why, "starts a CI fix") {
					t.Fatalf("without the call: %s %q, want a CI fix's start", v.Verdict, v.Why)
				}
			}

			f = callFacts(item)
			person := personThread(4200)
			f.Items = append(f.Items, person)
			f.Ledger.Handed[person.Key] = openNow.Add(-2 * time.Hour)
			v, work, _ = DecideOpen(f)
			wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
			if len(work) != 0 || v.Leftovers {
				t.Errorf("work %v, leftovers %v beside a person's handed item and the call", work, v.Leftovers)
			}
		})
	}
}

// Only an attention of the fixer's decision calls alone, each in another
// reviewer's thread, has calls that wait beside a loop (CallsBeside): the
// cap or a failed run that names a call after its own words, a call beside
// the older words or another kind of call, a call in magnum's own thread
// (its review would hand the fixer the finding again) and the look's own
// raise all hold the start, as before. A stalemate holds it beside the
// call too, and so does an attention whose calls the look did not pass on.
func TestAnAttentionThatIsNotTheFixersCallsStillHoldsTheStart(t *testing.T) {
	call := callIn(4100)
	report := "/state/reports/2/claude-fix.md"
	magnums := attention.DeclinedCall("4200", prPage+"#discussion_r4200", "P2", "app/models/offer.rb:42", besideRef, true)
	resolve := attention.ResolveCall("4300", prPage+"#discussion_r4300")
	fixed := attention.FixedCall("4400", prPage+"#discussion_r4400", fixPushed, false)
	authors := attention.AuthorsCall("4500", prPage+"#discussion_r4500", "P2", "app/a.rb:3", besideRef, false)
	calls := func(cs ...attention.FixCall) string { return attention.FixCallsText(cs, "", report) }
	for name, tc := range map[string]struct {
		msg  string
		want []string
	}{
		"the call alone":               {msg: "fix: " + calls(call), want: []string{call.Thread}},
		"another reviewer's choice":    {msg: "fix: " + calls(authors), want: []string{authors.Thread}},
		"two calls":                    {msg: "fix: " + calls(call, authors), want: []string{call.Thread, authors.Thread}},
		"the cap before the call":      {msg: "fix: 3 fix cycles, 2 findings left: " + report + "; " + calls(call)},
		"a failed run before the call": {msg: "fix run failed: claude-fix wrote no report at " + report + "; " + calls(call)},
		"the older words beside it":    {msg: "fix: " + attention.FixCallsText([]attention.FixCall{call}, "1 more finding needs your call (5808905525 description)", report)},
		"a call in magnum's thread":    {msg: "fix: " + calls(call, magnums)},
		"a resolution beside it":       {msg: "fix: " + calls(call, resolve)},
		"a reply to make beside it":    {msg: "fix: " + calls(fixed, call)},
		"the look's raise":             {msg: attention.LookRaiseText(1, []string{call.URL})},
		"a line under it":              {msg: "fix: " + calls(call) + "\nnot all read (over 1000 review threads)"},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := CallsBeside(tc.msg, func(int64) bool { return false })
			var threads []string
			for _, c := range got {
				threads = append(threads, c.Thread)
			}
			if ok != (tc.want != nil) || !slices.Equal(threads, tc.want) {
				t.Errorf("CallsBeside = %v, %v; want %v", threads, ok, tc.want)
			}
		})
	}
	decided, ok := CallsBeside("fix: "+calls(call, authors), func(id int64) bool { return id == 4100 })
	if !ok || len(decided) != 1 || decided[0].Thread != authors.Thread {
		t.Errorf("CallsBeside with one call decided = %v, %v; want the other call alone", decided, ok)
	}

	work := botThread(4600)
	f := callFacts(personThread(4100))
	f.Items = append(f.Items, work)
	f.Calls = nil // the look passes no calls for any of the attentions above
	v, got, _ := DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
	if len(got) != 0 {
		t.Errorf("work = %v under an attention that is not the fixer's calls alone", got)
	}
	f = callFacts(personThread(4100))
	f.Items = append(f.Items, work)
	f.Stalemate = []string{prPage + "#discussion_r4700"}
	v, got, _ = DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
	if len(got) != 0 {
		t.Errorf("work = %v beside a stalemate and the call", got)
	}
}

// The loop the look starts beside the fixer's calls works on the rest: the
// call's thread is neither its work nor what needs you (CallKeys mark it
// waiting for the fixer of every cycle, by its first comment), whatever the
// reviewer's class, while every other leftover follows rule 8 as before.
// The start's words and the waits before it name the call that waits.
func TestTheLookStartsBesideTheFixersCallOnTheRest(t *testing.T) {
	for name, item := range map[string]Item{"a person's thread": personThread(4100), "a bot's thread": botThread(4100)} {
		t.Run(name, func(t *testing.T) {
			f := callFacts(item)
			f.Sum.Counts[2], f.Sum.Simplifications = 1, 1
			f.Sum.RunID = "r2" // magnum's re-review of the fixer's push, which no loop worked on
			f.Items = append(f.Items, Item{Key: ReviewKey("r2"), Class: ClassMagnum, Kind: ItemFindings, URL: f.Sum.URL})
			v, work, needs := DecideOpen(f)
			wantVerdict(t, v, OpenFixing, "starts a fix loop on 1 review of magnum's; 1 call waits for you: "+prPage+"#discussion_r4100")
			if len(work) != 1 || work[0].Kind != ItemFindings || len(needs) != 0 {
				t.Errorf("work %v, needs %v; want magnum's review alone", work, needs)
			}
			if len(v.Needs) != 1 || v.Needs[0].URL != prPage+"#discussion_r4100" || v.Open != 2 {
				t.Errorf("verdict needs %+v, open %d; want the call listed beside the work", v.Needs, v.Open)
			}
			if keys := CallKeys(f.Calls); !slices.Equal(keys, []string{"call:4100"}) {
				t.Errorf("CallKeys = %v", keys)
			}

			f.Pause = "fixes paused"
			v, work, _ = DecideOpen(f)
			wantVerdict(t, v, OpenWaits, "fixes paused: 1 review of magnum's waits for `magnum resume`; 1 call waits for you: "+prPage+"#discussion_r4100")
			if len(work) != 0 {
				t.Errorf("work = %v under a pause", work)
			}

			f.Pause = ""
			f.Fix = &FixState{Cycle: 1, Cap: 3, Phase: FixPhaseFixing, Waits: CallKeys(f.Calls)} // the loop beside the call runs
			v, _, _ = DecideOpen(f)
			wantVerdict(t, v, OpenFixing, "fixing, cycle 1 of 3; 1 call waits for you: "+prPage+"#discussion_r4100")
			f.Fix.Waits = nil // a loop by hand over the attention, whose fixer has the call again
			v, _, _ = DecideOpen(f)
			wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")

			f.Fix = nil
			f.Items = append(f.Items, Item{Key: "rthread:5000", Class: ClassMagnum, Kind: ItemFinding, URL: prPage + "#discussion_r5000"})
			v, work, _ = DecideOpen(f)
			wantVerdict(t, v, OpenNeedsYou, "needs your attention (fix)")
			if len(work) != 0 {
				t.Errorf("work = %v beside magnum's skipped finding and the call", work)
			}
		})
	}
}

// A call's key among a loop's waits marks that thread waiting by its first
// comment, whatever its latest comment is (a reviewer's new reply does not
// make the call the fixer's), unless the thread holds your decision, which
// the fixer builds: a thread whose call you answered after it was made is
// marked a decision and never waiting, while the call you did not answer, or
// one a reviewer wrote in again, is marked waiting and no decision. An
// engine loop never has both at once (the file of a loop beside a call is
// its look's own read, which excludes a call you decided from the loop's
// keys, and a later cycle's file dates no call), so this holds the rule of
// the marks themselves. (Moved from the engine's fix_beside_test.go with
// T4d.2: it calls only fixwork's code.)
func TestACallKeyMarksNoThreadThatHoldsYourDecisionWaiting(t *testing.T) {
	call := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	root := func(id int64) github.Thread {
		return extThread(id, "lib/sandbox.rb", 185, call.Add(-time.Hour), "P2: `run` drops stderr", "review-bot")
	}
	reviewerAgain := root(200)
	reviewerAgain.Comments = append(reviewerAgain.Comments, github.ThreadComment{ID: 202, AuthorLogin: "review-bot", AuthorType: "Bot",
		Body: "Still applies.", CreatedAt: call.Add(time.Minute)})
	decided := root(100) // your decision
	decided.Comments = append(slices.Clone(decided.Comments), github.ThreadComment{ID: 101, AuthorLogin: "zhuravel", AuthorType: "User",
		AuthorAssociation: "OWNER", Body: "Leave stderr dropped: reply won't fix.", URL: prPage + "#discussion_r101", CreatedAt: call.Add(time.Minute)})
	threads := []github.Thread{
		decided,
		reviewerAgain, // the reviewer wrote again, you did not answer
		root(300),     // untouched
	}
	calls := map[int64]time.Time{100: call, 200: call, 300: call}
	x, _ := ExternalOf(ExternalInput{Threads: threads, Author: "zhuravel", Own: []string{"talkable[bot]"}, Calls: calls})
	keys := CallKeys([]attention.FixCall{{Thread: "100"}, {Thread: "200"}, {Thread: "300"}})
	type mark struct{ decision, waits bool }
	got := map[int64]mark{}
	for _, th := range x.Waiting(keys).Threads {
		got[th.CommentID] = mark{th.Decision, th.Waits}
	}
	want := map[int64]mark{100: {decision: true}, 200: {waits: true}, 300: {waits: true}}
	if !maps.Equal(got, want) {
		t.Errorf("marks (decision, waits) by thread = %v, want %v", got, want)
	}
}

// A loop beside the fixer's calls carries each as the "## Needs you" entry
// that makes it again (CallEntry), with no word of the fixer's: a decline
// reads back not fixed, a choice the review leaves to you as the author's
// call, each at its place and priority; a call in magnum's thread or in the
// older words is none. Its thread waits by its first comment (CallKeys,
// CallRoots), and a key of another kind names no call's thread.
func TestACallBesideALoopIsCarriedAsTheEntryThatMakesIt(t *testing.T) {
	entry, ok := CallEntry(callIn(4100))
	n, read := ReadNeedsYouEntry(entry)
	if !ok || entry != "4100 lib/sandbox.rb:185: not fixed." || !read || n.ID != "4100" || !n.NotFixed || n.AuthorsCall || n.Place != "lib/sandbox.rb:185" {
		t.Errorf("CallEntry(decline) = %q, %v; read back %+v, %v", entry, ok, n, read)
	}
	entry, ok = CallEntry(attention.AuthorsCall("4500", prPage+"#discussion_r4500", "P2", "app/a.rb:3", besideRef, false))
	n, read = ReadNeedsYouEntry(entry)
	if !ok || entry != "4500 P2 app/a.rb:3: not fixed. The author's call." || !read || n.Priority != "P2" || !n.AuthorsCall {
		t.Errorf("CallEntry(author's call) = %q, %v; read back %+v, %v", entry, ok, n, read)
	}
	if entry, ok := CallEntry(attention.DeclinedCall("4200", prPage+"#discussion_r4200", "P2", "app/models/offer.rb:42", besideRef, true)); ok {
		t.Errorf("CallEntry(magnum's call) = %q", entry)
	}
	older := callIn(4100)
	older.Action = strings.Replace(older.Action, "another reviewer's", "a human's", 1)
	if entry, ok := CallEntry(older); ok {
		t.Errorf("CallEntry(older words) = %q", entry)
	}
	keys := append(CallKeys([]attention.FixCall{callIn(4300), callIn(4100), callIn(4100)}), "thread:4200@4200", "changes:rev-ann@1")
	if roots := CallRoots(keys); len(roots) != 2 || !roots[4100] || !roots[4300] {
		t.Errorf("CallRoots(%v) = %v", keys, roots)
	}
}

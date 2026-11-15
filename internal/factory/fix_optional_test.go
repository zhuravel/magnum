package factory

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of fix_optional_test, fix_calls_test and fix_state_test whose
// code is the factory's now (item 4 of T4a.3a).

// A P3 whose Fix ends "This is the author's call." holds nothing: the fixer
// lists it under "## Optional calls", the settle raises no attention for
// it, the loop ends without you, and the loop keeps the call as yours (its
// thread and link), with a fix.optional event that names the link, never
// the fixer's words. An earlier review's P3, which the review file beside
// the report does not hold, is read on GitHub, its thread's first comment
// deciding. A P1 there, or one magnum's comment does not show, holds as
// Needs you does (the port of the engine's TestAnOptionalCallHoldsNothing).
func TestAnOptionalCallHoldsNothing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		review   string // magnum's comment in the review file ("": none)
		github   string // the thread's first comment on GitHub ("": no thread)
		by       string // who started that thread ("": magnum's App)
		optional bool
	}{
		{name: "a P3", review: optionalP3, optional: true},
		{name: "an earlier review's P3, as GitHub shows its thread", github: optionalP3, optional: true},
		{name: "a P1 listed as a P3 holds", review: strings.Replace(optionalP3, "**[P3]", "**[P1]", 1)},
		{name: "a P3 that is no author's call holds", review: strings.Replace(optionalP3, " This is the author's call.", "", 1)},
		{name: "no comment of magnum's holds", github: "**[P1] the owner can be nil**"},
		{name: "another reviewer's thread in the words of a P3 holds", github: optionalP3, by: "rev-ann"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			if tc.review != "" {
				r.optionalReview(headA, tc.review)
			} else {
				r.magnumThreads(headA, optionalThread)
			}
			if tc.github != "" {
				th := magnumsThread(optionalThread, "app/models/offer.rb", 42, t0.Add(-time.Hour), false)
				th.Comments[0].Body = tc.github
				if tc.by != "" {
					th.Comments[0].AuthorLogin, th.Comments[0].AuthorType = tc.by, "User"
				}
				r.threads.set(7, th)
			}
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.report(run, nil)
			withOptional(t, r.reportOf(run), optionalEntry)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			l := r.loop(w.ID)
			if !tc.optional {
				if evs := r.eventsWith("fix.needs_you", "1 finding needs your call"); len(evs) != 1 || len(l.Optional) != 0 {
					t.Fatalf("fix.needs_you %+v, optional calls %+v; want the entry to need you", r.events(0, "fix.needs_you"), l.Optional)
				}
				return
			}
			if evs := r.events(0, "fix.needs_you"); len(evs) != 0 || r.work(w.ID).Phase != registry.PRWorkIdle {
				t.Fatalf("fix.needs_you %+v, the loop %s; want it ended without you", evs, r.work(w.ID).Phase)
			}
			link := shopPage + "#discussion_r4302866759"
			if len(l.Optional) != 1 || l.Optional[0].Thread != optionalThread || l.Optional[0].URL != link {
				t.Fatalf("the loop's optional calls %+v, want the call", l.Optional)
			}
			evs := r.eventsWith("fix.optional", "1 optional call")
			if len(evs) != 1 || !strings.Contains(evs[0].Text, "#discussion_r4302866759") || strings.Contains(evs[0].Text, "option A") {
				t.Fatalf("fix.optional %+v, want the call's link, never the fixer's words", r.events(0, "fix.optional"))
			}
		})
	}
}

// magnum asks for a reply in another reviewer's thread and never for its
// resolution (that reviewer resolves it): a fix there that you answered by
// hand without the fixer's marker keeps the reply-only call, whatever the
// thread shows (the port of the engine's test of this name).
func TestAnOtherReviewersThreadStillAsksOnlyForAReply(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-time.Hour)
	other := youSay(thread(4322458400, "app/b.rb", 9, at, []string{"rev-ann"}, "Rename this"), 4322458401, "Fixed in bbbbbbb: renamed.",
		at.Add(time.Minute))
	r.threads.set(7, other)
	_, run := r.pushedTurn("4322458400 app/b.rb:9: fixed in bbbbbbb. You answered there already.")
	r.fixTick()
	want := "fix: reply fixed in bbbbbbb in another reviewer's thread: " + shopShown + "#discussion_r4322458400; details: " + r.reportOf(run)
	if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want %q", r.events(0, "fix.needs_you"), want)
	}
	if evs := r.events(0, "fix.calls_settled"); len(evs) != 0 {
		t.Fatalf("another reviewer's thread settled a call: %+v", evs)
	}
}

// A finding the fixer declined asks you to decide it; once magnum's thread
// shows that decision ("Won't fix" or "Not a bug") and stays open, the call
// asks only for the resolution. An answer that is not the one the call asks
// for (a fix answered "Won't fix") keeps the call (the port of the engine's
// test of this name).
func TestADeclinedFindingAnsweredWontFixOrNotABugAsksOnlyToResolveIt(t *testing.T) {
	r := newSettleRig(t)
	r.magnumThreads(headA, 2101, 2102, 2103)
	at := t0.Add(-time.Hour)
	r.threads.set(7,
		magnumsThread(2101, "app/models/offer.rb", 42, at, false, "Won't fix: the old owner stays for the import."),
		magnumsThread(2102, "app/models/offer.rb", 43, at, false, "Not a bug: the owner is never nil on this path."),
		magnumsThread(2103, "app/models/offer.rb", 44, at, false, "Won't fix: out of scope here."))
	_, run := r.pushedTurn("2101 P1 app/models/offer.rb:42: not fixed. Which owner wins?", "2102 P2 app/models/offer.rb:43: not fixed. Is nil possible?",
		"2103 P2 app/models/offer.rb:44: fixed in bbbbbbb. The reply failed.")
	r.fixTick()
	want := "fix: resolve magnum's thread, already answered: " + shopShown + "#discussion_r2101; " +
		"resolve magnum's thread, already answered: " + shopShown + "#discussion_r2102; " +
		"reply fixed in bbbbbbb in magnum's thread and resolve it: " + shopShown + "#discussion_r2103; details: " + r.reportOf(run)
	if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want %q", r.events(0, "fix.needs_you"), want)
	}
}

// The threads a cycle's settle found answered (the loop's Answered) belong
// to that cycle's calls: a next cycle starts without them, as it starts
// without the calls themselves (NeedsYou), which the loop carries to its
// end with their answers (the port of the engine's test of this name).
func TestANextCycleStartsWithoutTheLastCyclesAnsweredThreads(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), false, "Fixed in bbbbbbb: the owner is checked."))
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	r.toNextCycleWith(w, "2101 P1 app/models/offer.rb:42: fixed in bbbbbbb. Resolving the thread failed.")
	l := r.loop(w.ID)
	if len(l.NeedsYou) != 0 || len(l.Answered) != 0 {
		t.Fatalf("cycle 2 starts with the calls %q answered %q, want none of cycle 1's", l.NeedsYou, l.Answered)
	}
	if len(l.Carried) != 1 || !slices.Equal(l.Carried[0].Answered, []string{"2101"}) {
		t.Fatalf("the loop carries %+v, want cycle 1's call with its answer", l.Carried)
	}
}

// toNextCycleWith runs PR work w's cycle 1, whose fixer pushes headB and
// leaves needs, to the start of its cycle 2 on its re-review's findings.
func (r *settleRig) toNextCycleWith(w registry.PRWork, needs ...string) {
	r.t.Helper()
	_, run := r.turnOf(w.ID)
	r.report(run, []string{headB[:7]}, needs...)
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	ref := r.inReview(w)
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 2 {
		r.t.Fatalf("after the re-review the loop is %s at cycle %d, want cycle 2", got.Phase, got.Cycle)
	}
}

// The loop's record (loop.json, the factory's replacement of the engine's
// FixState row, whose round trips fix_state_test pins) keeps what it was
// written with across a write and a read, the records of this build's
// threads reads among them, and one that does not read is an error, never
// a fresh loop (the replacements of TestFixStateRoundTrips and
// TestAnUnreadableFixStateIsAnError; TestFixOffRoundTrips's opt-out is
// pr_work's fix_off, the registry's own tests').
func TestTheLoopRecordRoundTrips(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	now := r.clock.Now().UTC()
	want := fixLoop{Work: w.ID, StartedAt: now, By: "magnum fix", Runs: 3, Report: "/r/fix-report.md", NeedsYou: []string{"2101 P1 a.rb:1: not fixed. Why?"},
		Answered: []string{"2101"}, Carried: []fixwork.FixCarry{{Report: "/r0/fix-report.md", NeedsYou: []string{"2102 P2 b.rb:2: fixed in bbbbbbb. x"}}},
		Waits: []string{fixwork.ThreadKey(1, 2)}, Optional: []fixwork.OptionalCall{{Thread: 7, URL: shopPage + "#discussion_r7", At: now}},
		Calls: map[string]time.Time{"2101": now}, CallsAt: map[string]time.Time{"2101": now}, Spans: []loopSpan{{From: now, To: now.Add(time.Hour)}},
		OthersUnread: "not read (HTTP 502)", ContextUnknown: now}
	if err := r.e.writeLoop(r.work(w.ID), want); err != nil {
		t.Fatal(err)
	}
	got := r.loop(w.ID)
	if !slices.Equal(got.NeedsYou, want.NeedsYou) || !slices.Equal(got.Answered, want.Answered) || !got.Calls["2101"].Equal(now) ||
		!got.CallsAt["2101"].Equal(now) || len(got.Spans) != 1 || !got.Spans[0].To.Equal(now.Add(time.Hour)) || got.OthersUnread != want.OthersUnread ||
		len(got.Carried) != 1 || len(got.Optional) != 1 || !slices.Equal(got.Waits, want.Waits) || !got.ContextUnknown.Equal(now) || got.Runs != 3 {
		t.Fatalf("the loop's record read back %+v, want %+v", got, want)
	}
	if err := os.WriteFile(r.e.loopPath(r.work(w.ID)), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := r.e.readLoop(r.work(w.ID)); err == nil || ok {
		t.Fatalf("an unreadable record read as %v, %v: want an error", ok, err)
	}
}

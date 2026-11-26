package factory

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// externalOf reads the external file beside the report of the fixer's
// turn on PR work id, which must be there.
func (r *settleRig) externalOf(id int64) fixwork.ExternalItems {
	r.t.Helper()
	t := r.turnNow(id)
	x, ok := fixwork.ReadExternalFile(filepath.Dir(t.Report))
	if !ok {
		r.t.Fatalf("no external file beside the report %s", t.Report)
	}
	return x
}

// The fixer of a loop leaves alone what waits for you (the port of the
// engine's test of this name, which T4a.2's brief check moved here with
// the external file's writer): the loop's Waits (FixState.Waits) mark, in
// the external file its cycle's prompt names, the thread handed before at
// its latest comment, the thread of a call that waits beside the loop by
// its first comment though its reviewer wrote there again (a call key,
// fixwork.CallKeys); a thread never handed is the fixer's, and so is the
// change request of a reviewer an earlier build's loop record keeps a
// pushback key of (the factory resolves people's reviews: WaitKeys drops
// the key). Mutant: the loop's Waits marked as they are.
func TestTheFactorysFixerLeavesAWaitingThreadAlone(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-3 * time.Hour)
	handed := thread(4322458400, "app/b.rb", 9, at, []string{"rev-ann"}, "Rename this")
	called := thread(4322458367, "lib/sandbox.rb", 185, at, []string{"rev-ann", "rev-ann"}, "P2: `run` drops stderr", "Still applies after the push.")
	fresh := thread(4322458500, "spec/a_spec.rb", 12, at, []string{"review-bot"}, "Repeated describe block")
	r.threads.set(7, handed, called, fresh)
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{{DatabaseID: 9003, State: "CHANGES_REQUESTED", Body: "Needs a note on the migration",
		URL: shopPage + "#pullrequestreview-9003", SubmittedAt: at.Add(time.Hour), AuthorLogin: "alice", AuthorType: "User",
		AuthorAssociation: "COLLABORATOR"}}
	r.threads.mu.Unlock()
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	l := r.loop(w.ID)
	pushback := fixwork.Ledger{Waited: map[string]time.Time{"alice": at}}.LoopWaits(nil, nil)
	l.Waits = append([]string{fixwork.ThreadKey(4322458400, 4322458400)}, fixwork.CallKeys([]attention.FixCall{{Thread: "4322458367"}})...)
	l.Waits = append(l.Waits, pushback...)
	if err := r.e.writeLoop(r.work(w.ID), l); err != nil {
		t.Fatal(err)
	}
	r.toNextCycle(w, 1, headB)
	x := r.externalOf(w.ID)
	waits := map[int64]bool{}
	for _, th := range x.Threads {
		waits[th.CommentID] = th.Waits
	}
	if !waits[4322458400] || !waits[4322458367] || waits[4322458500] || len(waits) != 3 {
		t.Fatalf("waits in cycle 2's file = %v, want the handed thread and the call's alone", waits)
	}
	if len(x.Conversation) != 1 || x.Conversation[0].Waits {
		t.Fatalf("the conversation %+v, want the change request as the fixer's, unmarked though an earlier build's key names its reviewer", x.Conversation)
	}
	turns := r.rt.fixerTurns()
	if last := turns[len(turns)-1]; last.External != fixwork.ExternalFile || last.Cycle != 2 {
		t.Fatalf("cycle 2's prompt %+v names no external file", last)
	}
}

// Before each cycle's prompt the factory writes the other reviewers' open
// items beside the fixer's report, read as the poll identity (the port of
// the engine's TestTheFixJobListsTheOtherReviewersOpenThreadsAndComments):
// the unresolved threads none of magnum's logins started, each answered
// when its last comment is yours, the review bodies and conversation
// comments of others since your last own word, an item a later fix-marked
// comment links answered; never magnum's own thread, its review body or
// status comment, a resolved thread, a body-less approval, or what came
// before your last word. The file names you as the author, magnum's logins
// (the fixer App's among them) and the login the fixer posts as; the
// prompt names it, and fix.external counts and quotes nothing.
func TestTheFixJobListsTheOtherReviewersOpenThreadsAndComments(t *testing.T) {
	r := newSettleRig(t)
	base := t0.Add(-3 * time.Hour)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	resolved := thread(4322458800, "app/f.rb", 6, at(55), []string{"rev-ann"}, "Done already")
	resolved.Resolved = true
	r.threads.set(7,
		thread(4322458360, "lib/sandbox.rb", 185, at(10), []string{"rev-ann"}, "MINOR: `run` drops stderr"),
		thread(4322458400, "app/b.rb", 9, at(20), []string{"alice", "zhuravel"}, "Rename this"),
		thread(4322458500, "app/c.rb", 3, at(30), []string{"talkable"}, "**[P2] magnum's own**"),
		thread(4322458700, "app/e.rb", 5, at(50), []string{"review-bot", "zhuravel", "rev-ann"}, "Nit: spacing",
			"Not a bug: the linter wants it.\n\n"+postreview.FixReplyMarker),
		resolved)
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{
		{DatabaseID: 9001, State: "COMMENTED", Body: "Overall: add a spec for the sandbox", URL: shopPage + "#pullrequestreview-9001",
			SubmittedAt: at(60), AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"},
		{DatabaseID: 9002, State: "CHANGES_REQUESTED", Body: "**Blocking: 1 problem**\n\n<!-- magnum:run=r1 head=a1a1a1a -->",
			URL: shopPage + "#pullrequestreview-9002", SubmittedAt: at(80), AuthorLogin: "talkable", AuthorType: "Bot"},
		{DatabaseID: 9003, State: "CHANGES_REQUESTED", Body: "Needs a note on the migration", URL: shopPage + "#pullrequestreview-9003",
			SubmittedAt: at(90), AuthorLogin: "alice", AuthorType: "User", AuthorAssociation: "COLLABORATOR"},
		{DatabaseID: 9004, State: "APPROVED", URL: shopPage + "#pullrequestreview-9004", SubmittedAt: at(95), AuthorLogin: "alice",
			AuthorType: "User", AuthorAssociation: "OWNER"},
	}
	r.threads.comments[7] = []github.PRComment{
		{ID: 701, URL: shopPage + "#issuecomment-701", Body: "Thanks all, addressing it now", CreatedAt: at(70), AuthorLogin: "zhuravel", AuthorType: "User"},
		{ID: 702, URL: shopPage + "#issuecomment-702", Body: "<!-- magnum:status -->\nreviewed", CreatedAt: at(85), AuthorLogin: "talkable", AuthorType: "Bot"},
		{ID: 703, URL: shopPage + "#issuecomment-703", Body: "Can we keep the old flag?", CreatedAt: at(100), AuthorLogin: "rev-ann", AuthorType: "User",
			AuthorAssociation: "MEMBER"},
	}
	r.threads.mu.Unlock()
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	x := r.externalOf(w.ID)
	if x.Author != "zhuravel" || x.Fixer != "fixer-app[bot]" || !slices.Contains(x.FixerLogins, "talkable[bot]") ||
		!slices.Contains(x.FixerLogins, "fixer-app[bot]") || slices.Contains(x.FixerLogins, "rev-ann") {
		t.Fatalf("author %q, fixer %q, magnum's logins %q", x.Author, x.Fixer, x.FixerLogins)
	}
	var threads []string
	for _, th := range x.Threads {
		threads = append(threads, th.Path+" answered="+map[bool]string{true: "yes", false: "no"}[th.Answered])
	}
	if want := []string{"lib/sandbox.rb answered=no", "app/b.rb answered=yes", "app/e.rb answered=no"}; !slices.Equal(threads, want) {
		t.Fatalf("threads %q, want %q", threads, want)
	}
	var conv []string
	for _, c := range x.Conversation {
		conv = append(conv, c.Kind+" "+c.Author)
	}
	if want := []string{"review alice", "comment rev-ann"}; !slices.Equal(conv, want) {
		t.Fatalf("conversation %q, want %q", conv, want)
	}
	if turns := r.rt.fixerTurns(); len(turns) != 1 || turns[0].External != fixwork.ExternalFile {
		t.Fatalf("the prompt %+v names no external file", turns)
	}
	evs := r.eventsWith("fix.external", "external-threads.json: 3 open threads of other reviewers (2 unanswered), 2 review bodies and comments since the author's last (2 unanswered)")
	if len(evs) != 1 {
		t.Fatalf("fix.external %+v", r.events(0, "fix.external"))
	}
	for _, words := range []string{"stderr", "migration", "old flag"} {
		if strings.Contains(evs[0].Text, words) {
			t.Fatalf("fix.external carries the PR's text %q", words)
		}
	}
}

// A GitHub that cannot list the other reviewers' items leaves the file
// out (the port of the engine's test of this name): an earlier file beside
// the report removed, the fixer answers magnum's findings alone, a
// fix.external says so, and the cycle's fix.replied says what the fixer did
// not get. A next cycle's prompt whose read fails goes out so too, and the
// loop goes on (R-P3-2 of the fix round's review: the read in the prompt's
// record fails nothing).
func TestAFixJobThatCannotListTheOtherReviewersGoesOnWithoutThem(t *testing.T) {
	fail := func(r *settleRig) {
		r.threads.mu.Lock()
		defer r.threads.mu.Unlock()
		r.threads.err = errors.New("HTTP 502")
	}
	t.Run("a loop's first cycle", func(t *testing.T) {
		r := newSettleRig(t)
		fail(r)
		_, run := r.fixerAtWork(r.fixes, shopPR)
		if _, err := os.Stat(filepath.Join(filepath.Dir(r.reportOf(run)), fixwork.ExternalFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("external file: %v, want none", err)
		}
		if evs := r.eventsWith("fix.external", "fx-fixer answers magnum's findings alone"); len(evs) != 1 {
			t.Fatalf("fix.external %+v", r.events(0, "fix.external"))
		}
		r.report(run, nil)
		r.rt.endFixer(run, "ended", "", false)
		r.fixTick()
		if evs := r.eventsWith("fix.replied", "the other reviewers' threads and comments were not read (a failed read): `magnum fix example/shop#7` reads them again"); len(evs) != 1 {
			t.Fatalf("fix.replied %+v", r.events(0, "fix.replied"))
		}
	})
	t.Run("a next cycle's prompt", func(t *testing.T) {
		r := newSettleRig(t)
		w, _ := r.fixerAtWork(r.fixes, shopPR)
		fail(r)
		r.toNextCycle(w, 1, headB)
		got, run := r.turnOf(w.ID)
		if got.Cycle != 2 || got.Phase != registry.PRWorkFixing || run == "" {
			t.Fatalf("the loop is %s at cycle %d with run %q, want cycle 2's prompt gone out", got.Phase, got.Cycle, run)
		}
		if turns := r.rt.fixerTurns(); len(turns) != 2 || turns[1].Cycle != 2 {
			t.Fatalf("the fixer's turns %+v, want cycle 2's prompt sent", turns)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(r.reportOf(run)), fixwork.ExternalFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("external file beside cycle 2's report: %v, want none", err)
		}
		if evs := r.eventsWith("fix.external", "fx-fixer answers magnum's findings alone"); len(evs) != 1 {
			t.Fatalf("fix.external %+v", r.events(0, "fix.external"))
		}
		if evs := r.events(0, "fix.failed"); len(evs) != 0 {
			t.Fatalf("fix.failed %+v: a read that failed at the prompt failed the loop", evs)
		}
	})
}

// Your own word in another reviewer's thread after a call the fixer left
// you there, while the held loop's attention still asks for it, is your
// decision (fixwork.DecisionIn): the next loop's external file marks the
// thread decision, with your reply's link, and not answered, so the fixer
// builds it; a call the loop's held end no longer asks for (you marked it
// done) makes no word of yours a decision.
func TestAReplyOfYoursAfterTheFixersCallIsMarkedYourDecision(t *testing.T) {
	for _, tc := range []struct {
		name string
		done bool
	}{{name: "the call still asked"}, {name: "the call marked done", done: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			at := t0.Add(-3 * time.Hour)
			r.threads.set(7, thread(4322458360, "lib/sandbox.rb", 185, at, []string{"rev-ann"}, "Should this keep stderr?"))
			w, run := r.unpushedTurn("4322458360 lib/sandbox.rb:185: not fixed. Keep stderr, or drop it?")
			r.fixTick()
			l := r.loop(w.ID)
			if l.Attention == nil || l.Calls["4322458360"].IsZero() {
				t.Fatalf("the held loop %+v records no call to decide", l)
			}
			r.clock.Add(time.Hour)
			reply := thread(4322458360, "lib/sandbox.rb", 185, at, []string{"rev-ann"}, "Should this keep stderr?")
			reply.Comments = append(reply.Comments, github.ThreadComment{ID: 4322458361, AuthorLogin: "zhuravel", AuthorType: "User",
				AuthorAssociation: "OWNER", Body: "Keep it, and fix the drop.", URL: shopPage + "#discussion_r4322458361", CreatedAt: r.clock.Now()})
			r.threads.set(7, reply)
			if tc.done {
				cur := r.loop(w.ID)
				cur.Attention.Lifted = r.clock.Now()
				if err := r.e.writeLoop(r.work(w.ID), cur); err != nil {
					t.Fatal(err)
				}
			}
			r.clock.Add(time.Minute)
			if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
				t.Fatal(err)
			}
			r.fixTick()
			x := r.externalOf(w.ID)
			if len(x.Threads) != 1 {
				t.Fatalf("threads %+v", x.Threads)
			}
			th := x.Threads[0]
			if tc.done {
				if th.Decision || !th.Answered {
					t.Fatalf("thread %+v, want your reply an answer, no decision, once the call is not asked", th)
				}
				return
			}
			if !th.Decision || th.Answered || th.DecisionURL != shopPage+"#discussion_r4322458361" {
				t.Fatalf("thread %+v, want your decision marked with its link, for the fixer to build", th)
			}
			_ = run
		})
	}
}

// A fixer's start or a next cycle's prompt that waits (a hold of the
// Mac's memory, the drain, a CLI logged out: the runtime's holds, which
// StartFixer and PromptFixer answer) reads nothing on GitHub while it
// waits, and reads the other reviewers' items once, one read of each list,
// when the start goes out (the run's record, Record, after the holds). A
// start that waits below the floor reads nothing either and says so once
// (fix.waits), from the first tick on or after it; one below the floor
// before its loop started waits in line, with no lease (the review of
// T4a.3a, its P2-1).
func TestAStartThatWaitsReadsGitHubOnlyWhenItGoesOut(t *testing.T) {
	hold := &runtime.WaitError{Who: "memory", What: "the Mac's memory is critical"}
	low := func(r *settleRig) {
		r.threads.mu.Lock()
		defer r.threads.mu.Unlock()
		r.threads.rates["talkable-app"] = github.RateLimit{Limit: 5000, Remaining: 312, ResetAt: r.clock.Now().Add(2 * time.Hour)}
	}
	holdStart := func(r *settleRig, err error) {
		r.rt.mu.Lock()
		defer r.rt.mu.Unlock()
		r.rt.fixer.startErr = err
	}
	queued := func(r *settleRig) registry.PRWork {
		r.fixes.handOver(shopPR)
		w := r.queueFix(shopPR, headA)
		r.fixTick()
		return w
	}
	const waits = "its start waits to read the PR's threads on GitHub: github budget: talkable-app at 312 points"
	holdPrompt := func(r *settleRig) registry.PRWork {
		w, _ := r.fixerAtWork(r.fixes, shopPR)
		r.rt.mu.Lock()
		r.rt.fixer.promptErr = hold
		r.rt.mu.Unlock()
		r.toNextCycle(w, 1, headB)
		return w
	}
	for _, tc := range []struct {
		name string
		// begin runs the loop up to the start (or the prompt) that waits;
		// it returns the work.
		begin func(r *settleRig) registry.PRWork
		// end lets the start go out (nil: it stays waiting).
		end func(r *settleRig)
		// lowAfter makes the poll identity's budget low after begin.
		lowAfter  bool
		waits     string
		leaseless bool
		// prompt says the wait is a next cycle's prompt, whose loop's
		// first cycle read the threads at its start.
		prompt bool
	}{
		{name: "a first turn's start, the budget fine", begin: func(r *settleRig) registry.PRWork {
			holdStart(r, hold)
			return queued(r)
		}, end: func(r *settleRig) { holdStart(r, nil) }},
		{name: "a next cycle's prompt, the budget fine", begin: holdPrompt, end: func(r *settleRig) {
			r.rt.mu.Lock()
			defer r.rt.mu.Unlock()
			r.rt.fixer.promptErr = nil
		}, prompt: true},
		// R-P3-2 of the fix round's review: promptTurn's own check of the
		// floor, for a budget that falls while the prompt waits on a hold.
		{name: "a next cycle's prompt, below the floor after the first tick", begin: holdPrompt, lowAfter: true,
			waits: "its prompt waits to read the PR's threads on GitHub: github budget: talkable-app at 312 points", prompt: true},
		{name: "below the floor after the first tick", begin: func(r *settleRig) registry.PRWork {
			holdStart(r, hold)
			return queued(r)
		}, lowAfter: true, waits: waits},
		{name: "below the floor before the first start", begin: func(r *settleRig) registry.PRWork {
			low(r)
			return queued(r)
		}, waits: waits, leaseless: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.GitHub.BudgetFloor = 500
			w := tc.begin(r)
			if tc.lowAfter {
				low(r)
			}
			started := len(r.threads.readsOf())
			for range 6 {
				r.clock.Add(45 * time.Second)
				r.fixTick()
			}
			if reads := r.threads.readsOf()[started:]; len(reads) != 0 {
				t.Fatalf("%d reads of GitHub in six ticks of a start that waits: %+v", len(reads), reads)
			}
			if tc.waits != "" {
				if reads := r.threads.readsOf(); len(reads) != 0 && !tc.prompt {
					t.Fatalf("reads %+v of a start below the floor, want none", reads)
				}
				if evs := r.eventsWith("fix.waits", tc.waits); len(evs) != 1 {
					t.Fatalf("fix.waits %+v, want %q said once", r.events(0, "fix.waits"), tc.waits)
				}
			}
			if tc.leaseless {
				if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.LeaseHolder != "" {
					t.Fatalf("below the floor the fix is %s, its lease %q, want it in line with no lease", got.Phase, got.LeaseHolder)
				}
				if n := len(r.rt.fixerStarts()); n != 0 {
					t.Fatalf("%d starts of the fixer below the floor", n)
				}
			}
			if tc.end == nil {
				return
			}
			turns := len(r.rt.fixerTurns())
			tc.end(r)
			r.fixTick()
			if got := r.rt.fixerTurns(); len(got) != turns+1 || got[len(got)-1].External != fixwork.ExternalFile {
				t.Fatalf("the turns %+v, want the start gone out naming the external file", got)
			}
			count := map[string]int{}
			for _, rd := range r.threads.readsOf()[started:] {
				if rd.identity != "talkable-app" || !rd.bounded {
					t.Fatalf("read %+v, want it as the poll identity, under a deadline", rd)
				}
				count[rd.what]++
			}
			if want := map[string]int{"threads": 1, "reviews": 1, "comments": 1}; !maps.Equal(count, want) {
				t.Fatalf("reads %v as the start went out, want one of each list", count)
			}
			r.externalOf(w.ID)
		})
	}
}

// heldOnACall runs a loop on PR work w (a fix queued at headA) to a held
// end that leaves you the fixer's call in rev-ann's thread 4322458360,
// made at at, and returns the thread as GitHub shows it.
func (r *settleRig) heldOnACall(w registry.PRWork, at time.Time) github.Thread {
	r.t.Helper()
	th := thread(4322458360, "lib/sandbox.rb", 185, at, []string{"rev-ann"}, "Should this keep stderr?")
	r.threads.set(7, th)
	r.queueFix(shopPR, headA)
	r.fixTick()
	_, run := r.turnOf(w.ID)
	r.report(run, nil, "4322458360 lib/sandbox.rb:185: not fixed. Keep stderr, or drop it?")
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if l := r.loop(w.ID); l.Attention == nil || l.Calls["4322458360"].IsZero() {
		r.t.Fatalf("the held loop %+v records no call to decide", l)
	}
	return th
}

// yourDecisionIsMarked has you reply in thread th, an hour after its held
// end, starts the next loop and wants its external file to mark the reply
// your decision, with its link, for the fixer to build.
func (r *settleRig) yourDecisionIsMarked(w registry.PRWork, th github.Thread) {
	r.t.Helper()
	r.clock.Add(time.Hour)
	th.Comments = append(slices.Clone(th.Comments), github.ThreadComment{ID: 4322458361, AuthorLogin: "zhuravel", AuthorType: "User",
		AuthorAssociation: "OWNER", Body: "Keep it, and fix the drop.", URL: shopPage + "#discussion_r4322458361", CreatedAt: r.clock.Now()})
	r.threads.set(7, th)
	r.clock.Add(time.Minute)
	if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
		r.t.Fatal(err)
	}
	r.fixTick()
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 {
		r.t.Fatalf("threads %+v", x.Threads)
	}
	if got := x.Threads[0]; !got.Decision || got.Answered || got.DecisionURL != shopPage+"#discussion_r4322458361" {
		r.t.Fatalf("thread %+v, want your decision marked with its link, for the fixer to build (spans %+v)", got, r.loop(w.ID).Spans)
	}
}

// A word of yours after a loop that ended early, which you stopped or
// whose fixer did not start, is your decision as after any loop's end:
// every end of a loop closes its span (stopFix, failFix, endFixLoop), so
// under a gh fixer, which posts as you, no later reply of yours is held for
// the fixer's (busy), and a crash that left a span open is closed at the
// next loop's start (the review of T4a.3a, its P2-2).
func TestAReplyOfYoursAfterALoopThatEndedEarlyIsStillYourDecision(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first func(r *settleRig) registry.PRWork
	}{
		{name: "no earlier loop ended early", first: func(r *settleRig) registry.PRWork {
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.clock.Add(time.Minute)
			r.report(run, nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			return w
		}},
		{name: "an earlier loop you stopped", first: func(r *settleRig) registry.PRWork {
			w, _ := r.fixerAtWork(r.fixes, shopPR)
			r.clock.Add(time.Minute)
			if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				r.t.Fatalf("stop %+v", q)
			}
			return w
		}},
		{name: "an earlier loop whose fixer did not start", first: func(r *settleRig) registry.PRWork {
			r.rt.mu.Lock()
			r.rt.fixer.startErr = errors.New("herdr refused the pane")
			r.rt.mu.Unlock()
			r.fixes.handOver(shopPR)
			w := r.queueFix(shopPR, headA)
			r.fixTick()
			if evs := r.eventsWith("fix.failed", "its fixer did not start"); len(evs) != 1 {
				r.t.Fatalf("fix.failed %+v", r.events(0, "fix.failed"))
			}
			if l := r.loop(w.ID); l.Ended != causeFailed { // R-P3-3 of the fix round's review: failFix records its end
				r.t.Fatalf("the loop's record says it ended %q, want %q", l.Ended, causeFailed)
			}
			r.rt.mu.Lock()
			r.rt.fixer.startErr = nil
			r.rt.mu.Unlock()
			return w
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel" // a gh fixer: it posts as you
			w := tc.first(r)
			if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
				t.Fatalf("the first loop is %s, want it ended", got.Phase)
			}
			if l := r.loop(w.ID); len(l.Spans) != 1 || l.Spans[0].To.IsZero() {
				t.Fatalf("the first loop's spans %+v, want its one span closed at its end", l.Spans)
			}
			r.clock.Add(time.Hour)
			th := r.heldOnACall(w, r.clock.Now().Add(-30*time.Minute))
			r.yourDecisionIsMarked(w, th)
		})
	}
}

// A loop's span that a crash left open (its loop's record says it is at
// work, but its work is not) is closed at the next loop's start, so it
// holds no later word of yours.
func TestALoopsSpanACrashLeftOpenEndsAtTheNextLoopsStart(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel"
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, registry.PRWorkIdle, nil); err != nil { // its end cut, its span left open
		t.Fatal(err)
	}
	r.clock.Add(time.Hour)
	th := r.heldOnACall(w, r.clock.Now().Add(-30*time.Minute))
	l := r.loop(w.ID)
	if len(l.Spans) != 2 || l.Spans[0].To.IsZero() || !l.Spans[0].To.Equal(l.Spans[1].From) {
		t.Fatalf("spans %+v, want the span left open closed at the next loop's start", l.Spans)
	}
	r.yourDecisionIsMarked(w, th)
}

// replyDuringTheReReview runs a loop on shopPR whose cycle 1 pushes headB
// and leaves you the fixer's call in rev-ann's thread 4322458360, has you
// reply there while magnum re-reviews the push, and runs cycle 2, which
// the re-review's P1 starts, to a held end that carries the call; it
// returns the work.
func (r *settleRig) replyDuringTheReReview() registry.PRWork {
	r.t.Helper()
	th := thread(4322458360, "lib/sandbox.rb", 185, t0.Add(-30*time.Minute), []string{"rev-ann"}, "Should this keep stderr?")
	r.threads.set(7, th)
	w, _ := r.pushedTurn("4322458360 lib/sandbox.rb:185: not fixed. Keep stderr, or drop it?")
	r.inReview(w)
	r.clock.Add(10 * time.Minute)
	th.Comments = append(th.Comments, github.ThreadComment{ID: 4322458361, AuthorLogin: "zhuravel", AuthorType: "User",
		AuthorAssociation: "OWNER", Body: "Keep it, and fix the drop.", URL: shopPage + "#discussion_r4322458361", CreatedAt: r.clock.Now()})
	r.threads.set(7, th)
	r.clock.Add(10 * time.Minute)
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
	r.fixTick()
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 2 || got.Phase != registry.PRWorkFixing {
		r.t.Fatalf("after the re-review the loop is %s at cycle %d, want cycle 2 at work", got.Phase, got.Cycle)
	}
	_, run := r.turnOf(w.ID)
	r.clock.Add(10 * time.Minute)
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if l := r.loop(w.ID); l.Attention == nil || l.Calls["4322458360"].IsZero() {
		r.t.Fatalf("the held loop %+v records no call to decide", l)
	}
	return w
}

// nextLoopMarksYourDecision starts the next loop on PR work w and wants
// its external file to mark your reply 4322458361 your decision, with its
// link, for the fixer to build.
func (r *settleRig) nextLoopMarksYourDecision(w registry.PRWork) {
	r.t.Helper()
	r.clock.Add(time.Minute)
	if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
		r.t.Fatal(err)
	}
	r.fixTick()
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 {
		r.t.Fatalf("threads %+v", x.Threads)
	}
	if got := x.Threads[0]; !got.Decision || got.Answered || got.DecisionURL != shopPage+"#discussion_r4322458361" {
		r.t.Fatalf("thread %+v, want your decision marked with its link, for the fixer to build (spans %+v)", got, r.loop(w.ID).Spans)
	}
}

// A word of yours while magnum re-reviews the fixer's push is your
// decision under a gh fixer too, as in the engine, whose fixBusy covers the
// fix runs alone: a loop's span is one of its cycles, from the cycle's
// start to its push's re-review (toReviewing) or the loop's end, so the
// re-reviews between the cycles hold no word of yours for the fixer's (the
// review of T4a.3a, its P3-1).
func TestAReplyOfYoursDuringTheReReviewIsYourDecision(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel" // a gh fixer: it posts as you
	w := r.replyDuringTheReReview()
	if l := r.loop(w.ID); len(l.Spans) != 2 || slices.ContainsFunc(l.Spans, func(s loopSpan) bool { return s.To.IsZero() }) {
		t.Fatalf("spans %+v, want one closed span per cycle", l.Spans)
	}
	r.nextLoopMarksYourDecision(w)
}

// The PR's first loop after the handover takes the calls magnum's import
// carried (beginLoop: imported.json), so a word of yours after magnum's
// call in a thread is your decision, which the first loop's file marks.
// Under a gh fixer, which posts as you, no word of yours from before the
// handover is: magnum's fixer posted as you then too, and its unmarked
// reply cannot be told from yours (P3-1); one after the handover, with no
// loop at work, is.
func TestTheFirstLoopAfterTheHandoverTakesMagnumsCalls(t *testing.T) {
	called := flipAt.Add(-3 * time.Hour)
	for _, tc := range []struct {
		name     string
		gh       bool
		reply    time.Time
		decision bool
	}{
		{name: "under a fixer App", reply: flipAt.Add(-time.Hour), decision: true},
		{name: "a gh fixer, magnum's fixer's unmarked reply before the handover", gh: true, reply: flipAt.Add(-time.Hour)},
		{name: "a gh fixer, your reply after the handover", gh: true, reply: flipAt.Add(30 * time.Minute), decision: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			if tc.gh {
				r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel"
			}
			th := thread(4322458360, "lib/sandbox.rb", 185, called.Add(-time.Hour), []string{"rev-ann"}, "Should this keep stderr?")
			th.Comments = append(th.Comments, github.ThreadComment{ID: 4322458361, AuthorLogin: "zhuravel", AuthorType: "User",
				AuthorAssociation: "OWNER", Body: "Keep it, and fix the drop.", URL: shopPage + "#discussion_r4322458361", CreatedAt: tc.reply})
			r.threads.set(7, th)
			r.fixes.mu.Lock()
			r.fixes.imports[shopPR] = FixImport{Calls: map[string]time.Time{"4322458360": called}}
			r.fixes.mu.Unlock()
			r.fixes.handOver(shopPR)
			r.tick() // the import of magnum's records
			w, _ := r.fixerAtWork(r.fixes, shopPR)
			if l := r.loop(w.ID); !l.Calls["4322458360"].Equal(called) {
				t.Fatalf("the first loop's calls %v, want magnum's call as the import took it", l.Calls)
			}
			x := r.externalOf(w.ID)
			if len(x.Threads) != 1 {
				t.Fatalf("threads %+v", x.Threads)
			}
			got := x.Threads[0]
			if !tc.decision {
				if got.Decision {
					t.Fatalf("thread %+v, want no decision of a reply made before the handover under a gh fixer", got)
				}
				return
			}
			if !got.Decision || got.Answered || got.DecisionURL != shopPage+"#discussion_r4322458361" {
				t.Fatalf("thread %+v, want your decision on magnum's call marked with its link", got)
			}
		})
	}
}

// A span per cycle keeps the reach the record had with a span per loop:
// the spans of the last ten loops of fix_cycles' default three cycles
// each, so a gh fixer's word in the oldest of them is still held for the
// fixer's (busy), and older ones go. A span pushed out never lets an old
// fixer's word read as yours (the controller's ruling on R-P3-1 of the
// review of T4a.3a's fix round): once the record cut its oldest spans,
// every time up to the oldest it keeps is busy, so the bound limits only
// precision, while a re-review between the kept spans is still not busy.
// A record that cut nothing holds no time before its first span: the time
// between the PR's flip and its first factory loop is no fixer's.
func TestTheLoopRecordKeepsTheSpansOfItsLastTenLoops(t *testing.T) {
	var l fixLoop
	at := t0
	for range 11 * 3 {
		l.openSpan(at)
		at = at.Add(time.Hour)
		l.closeSpan(at)
		at = at.Add(time.Hour) // the re-review between the cycles
	}
	busy := l.busy(at)
	oldest := t0.Add(3 * 2 * time.Hour) // the first loop of the last ten, 30 minutes into its first cycle
	if !busy(oldest.Add(30*time.Minute)) || len(l.Spans) != 30 || !l.SpansCut {
		t.Fatalf("%d spans from %v (cut %v): the last ten loops' first cycle busy %v; want 30 cut, the last ten loops'", len(l.Spans),
			l.Spans[0].From, l.SpansCut, busy(oldest.Add(30*time.Minute)))
	}
	for _, at := range []time.Time{oldest.Add(-90 * time.Minute), oldest.Add(-30 * time.Minute), t0.Add(-time.Hour)} {
		if !busy(at) {
			t.Fatalf("%v, before the oldest span kept (%v), is not busy: a span pushed out lets an old fixer's word read as yours", at,
				l.Spans[0].From)
		}
	}
	if gap := oldest.Add(90 * time.Minute); busy(gap) {
		t.Fatalf("%v, the re-review between two kept spans, is busy", gap)
	}
	var first fixLoop
	first.openSpan(t0)
	first.closeSpan(t0.Add(time.Hour))
	if busy := first.busy(t0.Add(2 * time.Hour)); busy(t0.Add(-30*time.Minute)) || first.SpansCut {
		t.Fatalf("a record that cut no span holds the time before its first span busy (cut %v)", first.SpansCut)
	}
}

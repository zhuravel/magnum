package factory

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of T4a.2's P3-5 port debt: the settle's looks at the PR's
// threads on GitHub (fix_looks.go) and the loop end's optional work.

// fixerSays is t with a reply of the fixer App's (fixer-app[bot]), id at
// at, with body.
func fixerSays(t github.Thread, id int64, body string, at time.Time) github.Thread {
	t.Comments = append(t.Comments, github.ThreadComment{ID: id, AuthorLogin: "fixer-app", AuthorType: "Bot", Body: body,
		URL: shopPage + "#discussion_r" + itoa(id), CreatedAt: at})
	return t
}

// youSay is t with a reply of yours (zhuravel), id at at, with body.
func youSay(t github.Thread, id int64, body string, at time.Time) github.Thread {
	t.Comments = append(t.Comments, github.ThreadComment{ID: id, AuthorLogin: "zhuravel", AuthorType: "User", AuthorAssociation: "OWNER",
		Body: body, URL: shopPage + "#discussion_r" + itoa(id), CreatedAt: at})
	return t
}

// itoa is id in decimal.
func itoa(id int64) string { return strconv.FormatInt(id, 10) }

// The fixer replies in the open threads of other reviewers: a fix it lists
// under Needs you as unanswered in a thread of the external file that
// GitHub shows its fix-marked reply in, made during its turn, asks nothing
// of you; one with no such reply asks for the reply alone (that reviewer
// resolves the thread); one it did not fix asks for your decision, as
// another reviewer's finding (the port of the engine's test of this name).
func TestAFixInAnotherReviewersThreadAsksForAReplyOnlyWhereTheFixerDidNotAnswer(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-time.Hour)
	r.threads.set(7,
		thread(4322458400, "app/b.rb", 9, at, []string{"rev-ann"}, "Rename this"),
		thread(4322458500, "app/c.rb", 3, at, []string{"alice"}, "Guard the nil"),
		thread(4322458600, "app/d.rb", 4, at, []string{"rev-ann"}, "Is this needed?"))
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.threads.set(7,
		fixerSays(thread(4322458400, "app/b.rb", 9, at, []string{"rev-ann"}, "Rename this"), 4322458401, "Fixed in bbbbbbb: renamed.\n\n"+
			postreview.FixReplyMarker, r.clock.Now()),
		thread(4322458500, "app/c.rb", 3, at, []string{"alice"}, "Guard the nil"),
		thread(4322458600, "app/d.rb", 4, at, []string{"rev-ann"}, "Is this needed?"))
	r.report(run, []string{headB[:7]}, "4322458400 app/b.rb:9: fixed in bbbbbbb. The reply failed.",
		"4322458500 app/c.rb:3: fixed in bbbbbbb. The reply failed.", "4322458600 app/d.rb:4: not fixed. Is it needed?")
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if evs := r.eventsWith("fix.external", "the fixer left 1 finding to you as fixed but unanswered in another reviewer's thread; GitHub shows its reply there, so it asks nothing"); len(evs) != 1 {
		t.Fatalf("fix.external %+v", r.events(0, "fix.external"))
	}
	l := r.loop(w.ID)
	if !slices.Equal(l.NeedsYou, []string{"4322458500 app/c.rb:3: fixed in bbbbbbb. The reply failed.", "4322458600 app/d.rb:4: not fixed. Is it needed?"}) {
		t.Fatalf("the loop keeps %q, want the unanswered fix and the decision", l.NeedsYou)
	}
	want := "reply fixed in bbbbbbb in another reviewer's thread: " + shopShown + "#discussion_r4322458500"
	if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want %q", r.events(0, "fix.needs_you"), want)
	}
}

// The settle reads the PR's threads from GitHub once, however many of its
// looks need them: the fixer's replies in other reviewers' threads
// (dropFixerAnswered), your replies without the marker and magnum's own
// threads (freshLook) (the port of the engine's test of this name).
func TestTheSettleReadsTheThreadsOnce(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-time.Hour)
	r.threads.set(7, thread(4322458400, "app/b.rb", 9, at, []string{"rev-ann"}, "Rename this"),
		magnumsThread(2101, "app/models/offer.rb", 42, at, false, "Fixed in bbbbbbb: the owner is checked."))
	w, run := r.fixerAtWork(r.fixes, shopPR)
	before := r.threadReads()
	r.report(run, []string{headB[:7]}, "4322458400 app/b.rb:9: fixed in bbbbbbb. The reply failed.",
		"2101 P1 app/models/offer.rb:42: fixed in bbbbbbb. Resolving the thread failed.")
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if n := r.threadReads() - before; n != 1 {
		t.Fatalf("reads of the threads at the settle = %d, want 1", n)
	}
	want := "reply fixed in bbbbbbb in another reviewer's thread: " + shopShown + "#discussion_r4322458400; " +
		"resolve magnum's thread, already answered: " + shopShown + "#discussion_r2101"
	if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want %q", r.events(0, "fix.needs_you"), want)
	}
	_ = w
}

// threadReads counts the reads of the PR's threads so far.
func (r *settleRig) threadReads() int {
	n := 0
	for _, rd := range r.threads.readsOf() {
		if rd.what == "threads" {
			n++
		}
	}
	return n
}

// A reply the fixer posts without the fix marker reads as the author's own
// word (on talkable#12112 two went out with `gh api`): the settle names
// each such reply of the turn by its link, never its text (fix.unmarked):
// in a review thread and on the conversation, by one of magnum's logins
// (the fixer App's) since the turn started. Under a fixer App your own
// replies are yours and are not named; a fix-marked reply, a reply made
// before the turn and your decision the file handed the fixer are not
// either (the port of the engine's TestSettlementNamesAnAuthorReplyWithoutTheMarker).
// A run that ends with no report is looked at too before it fails, as the
// engine's settle does: it may have replied (the review of T4a.3a, its
// P3-11).
func TestSettlementNamesAnAuthorReplyWithoutTheMarker(t *testing.T) {
	for _, tc := range []struct {
		name   string
		report bool
	}{{name: "a run with its report", report: true}, {name: "a run that ends with no report"}} {
		t.Run(tc.name, func(t *testing.T) { unmarkedRepliesNamed(t, tc.report) })
	}
}

// unmarkedRepliesNamed is TestSettlementNamesAnAuthorReplyWithoutTheMarker's
// row of a run that ends with its report, or with none (report false).
func unmarkedRepliesNamed(t *testing.T, report bool) {
	r := newSettleRig(t)
	at := t0.Add(-time.Hour)
	_, run := r.fixerAtWork(r.fixes, shopPR)
	now := r.clock.Now()
	r.threads.set(7,
		fixerSays(thread(4322458400, "app/b.rb", 9, at, []string{"rev-ann"}, "Rename this"), 4322458401, "Renamed it.", now.Add(time.Minute)),
		fixerSays(thread(4322458500, "app/c.rb", 3, at, []string{"alice"}, "Guard the nil"), 4322458501, "Fixed in bbbbbbb.\n\n"+postreview.FixReplyMarker,
			now.Add(time.Minute)),
		youSay(thread(4322458600, "app/d.rb", 4, at, []string{"rev-ann"}, "Is this needed?"), 4322458601, "Yes, it is.", now.Add(time.Minute)),
		fixerSays(thread(4322458700, "app/e.rb", 5, at, []string{"rev-ann"}, "Nit"), 4322458701, "Done.", at.Add(time.Minute)))
	r.threads.mu.Lock()
	r.threads.comments[7] = []github.PRComment{
		{ID: 801, URL: shopPage + "#issuecomment-801", Body: "Answered the nits.", CreatedAt: now.Add(2 * time.Minute), AuthorLogin: "fixer-app",
			AuthorType: "Bot"},
		{ID: 802, URL: shopPage + "#issuecomment-802", Body: "> x\n\nAnswer.\n\n" + postreview.FixReplyMarker, CreatedAt: now.Add(3 * time.Minute),
			AuthorLogin: "fixer-app", AuthorType: "Bot"},
	}
	r.threads.mu.Unlock()
	if report {
		r.report(run, nil)
	}
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	evs := r.events(0, "fix.unmarked")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "2 replies by the PR's author since the fixer started carry no fix marker") ||
		!strings.Contains(evs[0].Text, "#discussion_r4322458401") || !strings.Contains(evs[0].Text, "#issuecomment-801") ||
		strings.Contains(evs[0].Text, "4322458501") || strings.Contains(evs[0].Text, "4322458601") || strings.Contains(evs[0].Text, "4322458701") ||
		strings.Contains(evs[0].Text, "Renamed") {
		t.Fatalf("fix.unmarked %+v, want the fixer's two unmarked replies of the turn named by link alone", evs)
	}
	if failed := r.events(0, "fix.failed"); report != (len(failed) == 0) {
		t.Fatalf("fix.failed %+v, want the run with no report failed after its replies were named, and none with a report", failed)
	}
}

// Under a gh fixer, which posts as you, a reply of yours without the
// marker made while one of the PR's loops was at work may be the fixer's:
// it is no decision on a call, while under a fixer App, which never posts
// as you, the same reply is yours (the port of the engine's
// TestAnUnmarkedReplyOfAFixRunIsNoDecision, over the loops' spans:
// fixLoop.busy). The second loop fails, so its end keeps the call's time,
// as the engine's keepDecisions does.
func TestAnUnmarkedReplyOfAFixRunIsNoDecision(t *testing.T) {
	for _, tc := range []struct {
		name     string
		gh       bool
		decision bool
	}{{name: "a gh fixer", gh: true}, {name: "a fixer App", decision: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			if tc.gh {
				r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel"
			}
			at := t0.Add(-3 * time.Hour)
			root := thread(4322458360, "lib/sandbox.rb", 185, at, []string{"rev-ann"}, "Should this keep stderr?")
			r.threads.set(7, root)
			w, _ := r.unpushedTurn("4322458360 lib/sandbox.rb:185: not fixed. Keep stderr, or drop it?")
			r.fixTick() // the loop ends held, its call recorded
			if r.loop(w.ID).Calls["4322458360"].IsZero() {
				t.Fatalf("the held loop %+v records no call", r.loop(w.ID))
			}
			r.clock.Add(time.Hour)
			if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
				t.Fatal(err)
			}
			r.fixTick() // the second loop at work
			_, run := r.turnOf(w.ID)
			r.threads.set(7, youSay(root, 4322458361, "Won't fix: stderr stays dropped.", r.clock.Now().Add(time.Minute)))
			r.clock.Add(2 * time.Minute)
			r.rt.endFixer(run, store.RunFailed, "the agent exited", false)
			r.fixTick() // it fails, held: the call keeps its time
			if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
				t.Fatalf("the second loop is %s, want held", got)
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
			if th := x.Threads[0]; th.Decision != tc.decision || (tc.decision && th.DecisionURL != shopPage+"#discussion_r4322458361") {
				t.Fatalf("thread %+v, want decision %v for the reply made during the second loop", th, tc.decision)
			}
		})
	}
}

// Your decision on a call the fixer left you, which the external file
// handed it, goes back to you when GitHub shows no reply of the fixer's in
// its thread after the turn (fixwork.DecisionsLeft), and counts as built
// when it shows one (the port of the engine's
// TestTheAuthorsReplyAfterTheFixersCallIsADecision at the settle: "your
// decisions are read at the settle").
func TestTheAuthorsReplyAfterTheFixersCallIsADecision(t *testing.T) {
	for _, tc := range []struct {
		name  string
		built bool
	}{{name: "the fixer built it", built: true}, {name: "the fixer did not build it"}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			at := t0.Add(-3 * time.Hour)
			root := thread(4322458360, "lib/sandbox.rb", 185, at, []string{"rev-ann"}, "Should this keep stderr?")
			r.threads.set(7, root)
			w, _ := r.unpushedTurn("4322458360 lib/sandbox.rb:185: not fixed. Keep stderr, or drop it?")
			r.fixTick()
			r.clock.Add(time.Hour)
			decided := youSay(root, 4322458361, "Keep it, and fix the drop.", r.clock.Now())
			r.threads.set(7, decided)
			r.clock.Add(time.Minute)
			if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
				t.Fatal(err)
			}
			r.fixTick()
			_, run := r.turnOf(w.ID)
			if tc.built {
				r.threads.set(7, fixerSays(decided, 4322458362, "Kept it and fixed the drop in bbbbbbb.\n\n"+postreview.FixReplyMarker,
					r.clock.Now().Add(time.Minute)))
			}
			r.report(run, []string{headB[:7]})
			r.setPRHead(headB, nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.clock.Add(2 * time.Minute)
			r.fixTick()
			l := r.loop(w.ID)
			if tc.built {
				if evs := r.eventsWith("fix.decisions", "the fixer built your decision in 1 thread"); len(evs) != 1 || len(l.NeedsYou) != 0 {
					t.Fatalf("fix.decisions %+v, the loop keeps %q; want the decision built", r.events(0, "fix.decisions"), l.NeedsYou)
				}
				return
			}
			if evs := r.eventsWith("fix.decisions", "the fixer built none of your decisions; 1 decision goes back to you"); len(evs) != 1 {
				t.Fatalf("fix.decisions %+v", r.events(0, "fix.decisions"))
			}
			if len(l.NeedsYou) != 1 || !strings.HasPrefix(l.NeedsYou[0], "4322458360 ") {
				t.Fatalf("the loop keeps %q, want your decision back for you", l.NeedsYou)
			}
		})
	}
}

// optionalThread is the thread of magnum's P3 author's call on
// app/models/offer.rb:42.
const optionalThread = 4302866759

// optionalEntry is the fixer's "## Optional calls" entry for it.
const optionalEntry = "4302866759 P3 app/models/offer.rb:42: option A keeps the cap, option B lifts it"

// optionalP3 is magnum's comment of that P3: its Fix ends with the
// author's call.
const optionalP3 = "**[P3] The cap stays at 10 (optional, no reply needed)**\n\nA second coupon is refused.\n\n" +
	"**Fix**: option A keeps the cap, option B lifts it. This is the author's call."

// optionalReview writes magnum's review of head with its comment body at
// app/models/offer.rb:42 (optionalP3: its P3 author's call; its threads file
// names optionalThread there, and its review file holds the comment).
func (r *settleRig) optionalReview(head, body string) {
	r.t.Helper()
	r.magnumThreads(head, optionalThread)
	b, err := json.Marshal(map[string]any{"event": "COMMENT", "body": "**Review**", "comments": []map[string]any{
		{"path": "app/models/offer.rb", "line": 42, "body": body}}})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.layout.ReviewDir("example", "shop", 7, head), agents.PostReviewFile), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// withOptional adds the "## Optional calls" section to the report at path.
func withOptional(t *testing.T, path string, entries ...string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := "none"
	if len(entries) > 0 {
		body = "- " + strings.Join(entries, "\n- ")
	}
	if err := os.WriteFile(path, append(b, []byte("## Optional calls\n"+body+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// reReviewLeaves makes magnum's re-review of headB post nothing new, with
// simplifications and the earlier P3s it keeps open (open).
func (r *settleRig) reReviewLeaves(simplifications, open int) {
	r.magnumReviews(headB, [4]int{})
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	fp := r.fixes.prs[shopPR]
	fp.Review.Event, fp.Review.Simplifications, fp.Review.OpenCounts = "COMMENT", simplifications, &[4]int{0, 0, 0, open}
	r.fixes.prs[shopPR] = fp
}

// Under autofix = "open" a loop goes on while its re-review leaves optional
// work (a simplification on the fixer's own change), as rule A1 makes it
// work for a start: the next cycle of the same loop fixes it, where an end
// as done would leave it for a new loop; at its cap it needs you and says
// what is left in those words; under any other value it ends as done (the
// ports of the engine's TestAnOpenLoopGoesOnForASimplificationItsReReviewLeft,
// TestAnOpenLoopAtItsCapSaysTheOptionalWorkLeft and
// TestAnOwnLoopStillEndsOnASimplificationOnlyReReview).
func TestAnOpenLoopGoesOnForASimplificationItsReReviewLeft(t *testing.T) {
	for _, tc := range []struct {
		name    string
		autofix string
		cap     int
		want    string // the loop's end, "" for the next cycle
	}{
		{name: "open, below its cap", autofix: config.AutofixOpen, cap: 3},
		{name: "open, at its cap", autofix: config.AutofixOpen, cap: 1, want: "fix.capped"},
		{name: "own", autofix: config.AutofixOwn, cap: 3, want: "fix.done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.Pipeline.Autofix = tc.autofix
			w, _ := r.pushedTurn()
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", tc.cap) }); err != nil {
				t.Fatal(err)
			}
			ref := r.inReview(w)
			r.reReviewLeaves(1, 0)
			r.fixes.endReReview(ref, "posted", "")
			r.fixTick()
			got := r.work(w.ID)
			switch tc.want {
			case "":
				if got.Cycle != 2 || (got.Phase != registry.PRWorkQueued && got.Phase != registry.PRWorkFixing) {
					t.Fatalf("the loop is %s at cycle %d, want its next cycle on the simplification", got.Phase, got.Cycle)
				}
			case "fix.capped":
				if evs := r.eventsWith("fix.capped", "1 fix cycle, 1 optional finding left"); len(evs) != 1 {
					t.Fatalf("fix.capped %+v, want the optional finding left named", r.events(0, "fix.capped"))
				}
			default:
				if evs := r.events(0, tc.want); len(evs) != 1 || got.Cycle != 1 {
					t.Fatalf("%s %+v (cycle %d), want the loop ended on its one cycle", tc.want, evs, got.Cycle)
				}
			}
		})
	}
}

// At its cap, a loop under "open" whose re-review left only optional work
// and that carries a call needs you with the cap's words before the call
// (the m16 row of the engine's
// TestADecisionCallStillOpenAfterTheLoopPutsThePRBackInNeedsYou, "the cap,
// with only optional work left"), where it ended as needs you with the call
// alone (T4a.2's P3-5).
func TestAnOpenLoopAtItsCapSaysTheOptionalWorkLeft(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	at := t0.Add(-time.Hour)
	r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, at, false))
	w, _ := r.pushedTurn("2101 P1 app/models/offer.rb:42: not fixed. Which of the two owners wins?")
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", 1) }); err != nil {
		t.Fatal(err)
	}
	ref := r.inReview(w)
	r.reReviewLeaves(1, 0)
	r.fixes.endReReview(ref, "posted", "")
	r.fixTick()
	evs := r.events(0, "fix.capped")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "1 fix cycle, 1 optional finding left") || !strings.Contains(evs[0].Text, "#discussion_r2101") ||
		strings.Index(evs[0].Text, "optional finding left") > strings.Index(evs[0].Text, "#discussion_r2101") {
		t.Fatalf("fix.capped %+v, want the cap's words, then the call", r.events(0, "fix.capped"))
	}
	if a := r.reqs.attentions(t); len(a) != 1 || a[0].Cause != causeCapped {
		t.Fatalf("attention requests %+v, want the cap's", a)
	}
}

// An optional call is yours, not the fixer's: a re-review whose one open P3
// is the call the fixer just left ends the loop as done, with no cycle that
// would only list the call again, whatever you asked in its thread before
// the call; another open P3 beside it is still work, and so is the call
// once your reply after it takes it (the port of the engine's test of this
// name: openOptionalAt reads magnum's threads through the loop end's read).
// A read of the threads that fails counts every optional call as still
// yours, as the engine's openOptionalAt does: the loop ends as done rather
// than run a cycle on a call it cannot see you took (the review of T4a.3a,
// its P3-10).
func TestALoopEndsAsDoneWhenItsOptionalCallIsAllThatIsLeft(t *testing.T) {
	for _, tc := range []struct {
		name      string
		open      int
		reply     bool          // your reply in the call's thread
		at        time.Duration // when, from the settle that takes the call
		next      bool
		readFails bool // GitHub fails the loop end's read of the threads
	}{
		{name: "the call alone", open: 1},
		{name: "a question of yours before the call", open: 1, reply: true, at: -time.Minute},
		{name: "your reply after the call", open: 1, reply: true, at: 30 * time.Second, next: true},
		{name: "another P3 beside it", open: 2, next: true},
		{name: "your reply after the call, the threads read fails", open: 1, reply: true, at: 30 * time.Second, readFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.Pipeline.Autofix = config.AutofixOpen
			r.optionalReview(headA, optionalP3)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			settled := r.clock.Now()
			th := magnumsThread(optionalThread, "app/models/offer.rb", 42, settled.Add(-time.Hour), false)
			if tc.reply {
				th = magnumsThread(optionalThread, "app/models/offer.rb", 42, settled.Add(-time.Hour), false, "which one keeps the cap?")
				th.Comments[1].CreatedAt = settled.Add(tc.at)
			}
			r.threads.set(7, th)
			r.report(run, []string{headB[:7]})
			withOptional(t, r.reportOf(run), optionalEntry)
			r.setPRHead(headB, nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			ref := r.inReview(w)
			if l := r.loop(w.ID); len(l.Optional) != 1 || l.Optional[0].Thread != optionalThread {
				t.Fatalf("the loop's optional calls %+v, want the call taken", l.Optional)
			}
			r.reReviewLeaves(0, tc.open)
			if tc.readFails {
				r.threads.mu.Lock()
				r.threads.err = errors.New("HTTP 502")
				r.threads.mu.Unlock()
			}
			r.fixes.endReReview(ref, "posted", "")
			r.fixTick()
			got := r.work(w.ID)
			if tc.next {
				if got.Cycle != 2 {
					t.Fatalf("the loop is %s at cycle %d, want its next cycle", got.Phase, got.Cycle)
				}
				return
			}
			if evs := r.events(0, "fix.done"); len(evs) != 1 || got.Phase != registry.PRWorkIdle {
				t.Fatalf("fix.done %+v, the loop %s: want it done over your optional call", evs, got.Phase)
			}
		})
	}
}

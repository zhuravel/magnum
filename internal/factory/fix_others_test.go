package factory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The other reviewers' items on a review that found nothing
// (fix_others.go): the ports of the engine's fix_others_test.go, under
// their names, through the factory's ask (`magnum fix`, ReqFix).

// othersOnly is the refusal of a fix on a review that found nothing while
// no other reviewer waits for an answer.
const othersOnly = "nothing to fix: the review on aaaaaaa found nothing and no other reviewer's thread or comment waits for an answer"

// cleanShop is a settle rig whose shop PR is handed over and imported, and
// whose last review of magnum's, at aaaaaaa, found nothing.
func cleanShop(t *testing.T) *settleRig {
	t.Helper()
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	r.tick() // the import
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = [4]int{}, "COMMENT" })
	return r
}

// colleaguesMinor is rev-ann's unanswered MINOR thread on the shop PR, an
// hour old.
func (r *settleRig) colleaguesMinor() github.Thread {
	return thread(4322458360, "lib/sandbox.rb", 185, r.clock.Now().Add(-time.Hour), []string{"rev-ann"}, "MINOR: `run` drops stderr")
}

// On talkable#12054 `f` answered "found nothing to fix" while a reviewer's
// MINOR follow-up had no reply. Now a review of magnum's that found nothing
// takes a fix when another reviewer's thread or comment waits for an
// answer: the ask reads the PR once, the answer and the prompt say the
// review found nothing, the fixer's file lists the thread, and a fixer that
// only replied ends the loop clean, one that pushed goes on to the
// re-review as usual. The turn reads the threads at its prompt, as every
// cycle of the factory's does.
func TestACleanReviewStartsAFixForAnotherReviewersUnansweredThread(t *testing.T) {
	const what = "the fixer answers the other reviewers' 1 unanswered thread or comment: magnum's review of aaaaaaa found nothing"
	for _, pushed := range []bool{false, true} {
		t.Run(map[bool]string{false: "replied only", true: "pushed"}[pushed], func(t *testing.T) {
			r := cleanShop(t)
			r.threads.set(7, r.colleaguesMinor())
			q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
			if q.State != registry.RequestDone || !strings.Contains(q.Result, what) {
				t.Fatalf("magnum fix: %s %q, want it to say %q", q.State, q.Result, what)
			}
			if n := r.threadReads(); n != 1 {
				t.Errorf("the ask read the threads %d times, want once", n)
			}
			w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			r.fixTick()
			w, run := r.turnOf(w.ID)
			x := r.externalOf(w.ID)
			if len(x.Threads) != 1 || x.Threads[0].CommentID != 4322458360 || x.Threads[0].Answered {
				t.Errorf("external threads = %+v, want the 12054 thread unanswered", x.Threads)
			}
			if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.NoFindings {
				t.Errorf("fixer starts %+v, want one whose prompt says the review found nothing", starts)
			}
			if evs := r.eventsWith("fix.start", "the other reviewers' items (magnum's review of aaaaaaa found nothing)"); len(evs) != 1 {
				t.Errorf("fix.start %+v", r.events(0, "fix.start"))
			}
			if pushed {
				r.report(run, []string{headB[:7]})
				r.setPRHead(headB, nil)
				r.reqs.mu.Lock()
				r.reqs.answer = func(string) (string, string) { return store.RequestDone, "" } // magnum takes the re-review
				r.reqs.mu.Unlock()
			} else {
				r.head = headA
				r.report(run, nil)
			}
			r.rt.endFixer(run, store.RunEnded, "", false)
			for range 3 {
				r.fixTick()
			}
			got := r.work(w.ID)
			if pushed {
				if got.Phase != registry.PRWorkReviewing || got.Head != headB {
					t.Errorf("the loop is %s at %s, want it waiting for the re-review of %s", got.Phase, got.Head, headB)
				}
				return
			}
			if got.Phase != registry.PRWorkIdle {
				t.Errorf("the loop is %s, want it ended clean", got.Phase)
			}
			if a := r.reqs.attentions(t); len(a) != 0 {
				t.Errorf("attention requests %+v, want none", a)
			}
		})
	}
}

// A review that found nothing, on a PR whose other reviewers wait for
// nothing, still refuses the fix, in words that say both: a thread the
// author answered, one the fixer answered, magnum's own, a resolved one,
// what outsiders wrote and a review body before the author's last word
// leave nothing to answer. The dry run refuses the same way.
func TestACleanReviewRefusesAFixWhenNoOtherReviewerWaitsForAnAnswer(t *testing.T) {
	r := cleanShop(t)
	base := r.clock.Now().Add(-3 * time.Hour)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	resolved := thread(4322458800, "app/f.rb", 6, at(5), []string{"rev-ann"}, "Done already")
	resolved.Resolved = true
	byFixer := thread(4322458700, "app/e.rb", 5, at(6), []string{"review-bot"}, "Nit: spacing")
	byFixer = fixerSays(byFixer, 4322458702, "Not a bug: the linter wants it.\n\n"+postreview.FixReplyMarker, at(7))
	outsider := thread(4322458900, "app/g.rb", 7, at(7), []string{"alice"}, "Use my gem")
	outsider.Comments[0].AuthorAssociation = "CONTRIBUTOR"
	r.threads.mu.Lock()
	r.threads.threads[7] = []github.Thread{
		thread(4322458400, "app/b.rb", 9, at(1), []string{"rev-ann", "zhuravel"}, "Rename this", "Renamed"),
		thread(4322458500, "app/c.rb", 3, at(2), []string{"talkable"}, "**[P2] magnum's own**"),
		resolved, byFixer, outsider,
	}
	r.threads.reviews[7] = []github.Review{{DatabaseID: 9001, State: "COMMENTED", Body: "Overall: add a spec", URL: shopPage + "#pullrequestreview-9001",
		SubmittedAt: at(10), AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"}}
	r.threads.comments[7] = []github.PRComment{
		{ID: 701, URL: shopPage + "#issuecomment-701", Body: "Added the spec", CreatedAt: at(20), AuthorLogin: "zhuravel", AuthorType: "User"},
		{ID: 702, URL: shopPage + "#issuecomment-702", Body: "Please merge my idea", CreatedAt: at(30), AuthorLogin: "alice", AuthorType: "User",
			AuthorAssociation: "NONE"},
	}
	r.threads.mu.Unlock()
	for _, dry := range []bool{false, true} {
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR, DryRun: dry}); q.State != registry.RequestFailed || q.Result != othersOnly {
			t.Errorf("dry run %v: %s %q, want failed %q", dry, q.State, q.Result, othersOnly)
		}
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers started on a refused fix", n)
	}
}

// A review that found nothing starts a fix only for what the other
// reviewers wrote, so a GitHub that cannot list it refuses the fix with
// the cause: a fix started blind would have nothing to do.
func TestACleanReviewWhoseOtherReviewersCannotBeReadRefusesWithTheCause(t *testing.T) {
	const want = "example/shop#7: the review on aaaaaaa found nothing, and the other reviewers' threads and comments could not be read: HTTP 502"
	r := cleanShop(t)
	r.threads.mu.Lock()
	r.threads.err = errors.New("HTTP 502")
	r.threads.mu.Unlock()
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || q.Result != want {
		t.Errorf("%s %q, want failed %q", q.State, q.Result, want)
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers started on a refused fix", n)
	}
}

// A fix on a review that found nothing has the other reviewers' items as
// its whole work: when their file cannot be written beside the report, the
// fixer is never prompted, and the loop fails and says why, where a fix of
// findings goes on with them alone.
func TestACleanReviewsFixFailsWhenTheOtherReviewersFileCannotBeWritten(t *testing.T) {
	r := cleanShop(t)
	r.threads.set(7, r.colleaguesMinor())
	blocked := filepath.Join(filepath.Dir(r.reportOf("r-fix-1")), fixwork.ExternalFile) // a directory where the file goes
	if err := os.MkdirAll(filepath.Join(blocked, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	r.fixTick()
	r.fixTick()
	r.rt.mu.Lock()
	turns := len(r.rt.fixer.turns)
	r.rt.mu.Unlock()
	if turns != 0 {
		t.Errorf("%d fixer turns went out without the other reviewers' file", turns)
	}
	if evs := r.eventsWith("fix.failed", "the other reviewers' threads and comments"); len(evs) != 1 {
		t.Errorf("fix.failed %+v, want why", r.events(0, "fix.failed"))
	}
}

// GitHub lists at most so many review threads, reviews and conversation
// comments: a read cut short that shows nothing waiting cannot say that
// nothing waits, so the fix is refused with what was cut and a word to
// answer by hand, never as nothing to fix. A cut read that shows an item
// waiting starts the fix on it.
func TestACleanReviewWhoseOtherReviewersAreCutShortRefusesWithWhatWasCut(t *testing.T) {
	const lead = "example/shop#7: the review on aaaaaaa found nothing, and the other reviewers' threads and comments could not all be read ("
	t.Run("threads", func(t *testing.T) {
		r := cleanShop(t)
		resolved := thread(4322458800, "app/f.rb", 6, r.clock.Now().Add(-time.Hour), []string{"rev-ann"}, "Done already")
		resolved.Resolved = true
		r.threads.set(7, resolved)
		r.threads.mu.Lock()
		r.threads.cut = true
		r.threads.mu.Unlock()
		want := lead + fmt.Sprintf("over %d review threads", github.MaxReviewThreads) + "); answer them by hand"
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || q.Result != want {
			t.Errorf("%s %q, want failed %q", q.State, q.Result, want)
		}
	})
	t.Run("an item waits", func(t *testing.T) {
		r := cleanShop(t)
		r.threads.set(7, r.colleaguesMinor())
		r.threads.mu.Lock()
		r.threads.cut = true
		r.threads.mu.Unlock()
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("magnum fix: %s %q", q.State, q.Result)
		}
		r.fixTick()
		if n := len(r.rt.fixerStarts()); n != 1 {
			t.Errorf("%d fixers, want the one on the waiting item", n)
		}
	})
}

package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/store"
)

// The start-up gate (services.go, poolServiceHold): after a start, the work
// of a pool waits while the answer of a service its slots need is unknown,
// until the first probe answers.

// startedUnanswered is a daemon just started whose services' probes have not
// answered yet (the machine holds its dials): talkable/talkable's #2, whose
// pool needs the MySQL, and zhuravel/trial's #2, in a per-PR worktree that
// needs no service, are both due for a review round.
func startedUnanswered(t *testing.T) (*harness, *machine, *services.Checker) {
	t.Helper()
	h, m, c := serviceHarness(t, true)
	m.holdDials(t)
	h.open(prSpec{n: 1, head: "base1"})
	h.gh.set("zhuravel/trial", prSpec{n: 1, head: "x1", updated: h.clock.Now()})
	h.e.startup(h.ctx)
	h.settleWork()
	tickUnanswered(h)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
	h.gh.set("zhuravel/trial", prSpec{n: 1, head: "x1", updated: h.clock.Now()}, prSpec{n: 2, head: "y1", updated: h.clock.Now()})
	tickUnanswered(h)
	h.advance(5 * time.Minute)
	tickUnanswered(h)
	return h, m, c
}

// After a start, a round of a repository whose MySQL has not answered yet
// does not start: it waits for the first check, which the board says in a
// word ("MySQL check"), the card and `magnum status <ref>` in full ("waits
// for the first check of MySQL on 127.0.0.1:3306") and the PR's status
// comment as held on Magnum's side; nothing says the service needs you. It
// starts once the first probe answers up. Before, the first dispatch after a
// start went on whatever the service's state.
func TestARoundAfterAStartWaitsForTheFirstCheckOfItsMySQL(t *testing.T) {
	h, m, c := startedUnanswered(t)
	if got := h.pr(2).State; got != store.PRQueued {
		t.Fatalf("talkable#2 is %s before MySQL's first answer, want it queued", got)
	}
	raw, _ := h.e.getKV(h.ctx, KVPRWait(h.pr(2).ID))
	w, ok := ParseWait(raw)
	now := h.clock.Now()
	if !ok || w.Reason != WaitService || !w.Unchecked || w.Short(now) != "review · MySQL check" ||
		w.Sentence("talkable#2", now) != "review waits for the first check of MySQL on 127.0.0.1:3306" {
		t.Fatalf("the wait %+v (%q, %q), want the first check's", w, w.Short(now), w.Sentence("talkable#2", now))
	}
	if words := statusWaitWords(w, now); words != "held on Magnum's side" {
		t.Fatalf("the status comment says %q", words)
	}
	if evs := h.events("daemon.service_down"); len(evs) != 0 {
		t.Fatalf("daemon.service_down %+v before any answer", evs)
	}
	if raw, ok := h.e.getKV(h.ctx, KVServices); ok {
		t.Fatalf("kv %s = %s before any answer: nothing needs you", KVServices, raw)
	}
	m.answer()
	c.Wait()
	tickProbed(h, c)
	h.wantState(2, store.PRReviewed)
}

// A repository whose work needs no service of the machine is not held at a
// start: zhuravel/trial's round, in a per-PR worktree, goes on while
// talkable/talkable's MySQL has not answered yet.
func TestARepositoryThatNeedsNoServiceIsNotHeldAtAStart(t *testing.T) {
	h, _, _ := startedUnanswered(t)
	repo, err := h.st.RepoByFullName(h.ctx, "zhuravel/trial")
	if err != nil {
		t.Fatal(err)
	}
	if pr, err := h.st.PRByRepoNumber(h.ctx, repo.ID, 2); err != nil || pr.State != store.PRReviewed {
		t.Fatalf("zhuravel/trial#2 = %s (%v) before MySQL's first answer, want it reviewed: it needs no service", pr.State, err)
	}
}

// needSlot does nothing for a pool at a start until its service's first
// answer: no provision, no eviction, no resumed release, and its callers
// say magnum waits for the check; once MySQL answers, the eviction runs.
func TestNeedSlotDoesNothingAtAStartUntilTheFirstAnswer(t *testing.T) {
	h, m, _ := serviceHarness(t, true)
	h.reviewedPR(2, "b1")
	h.advance(31 * time.Minute)                    // past min_warm: review1 may be evicted
	fresh := services.New(m.dial, "", h.clock.Now) // the daemon restarts: its check knows nothing yet
	h.e.d.Services = fresh
	m.holdDials(t)
	why := h.e.needSlot(h.ctx, h.cfg.Pools[0], "talkable#3")
	h.settleWork()
	if why != "magnum waits for the first check of MySQL on 127.0.0.1:3306" {
		t.Fatalf("needSlot says %q at a start, want the wait for the first check", why)
	}
	if got := releasesOf(h); len(got) != 0 {
		t.Fatalf("releases %v before MySQL's first answer", got)
	}
	for _, kind := range []string{"slot.evict", "pool.provision", "slot.release_resumed"} {
		if evs := h.events(kind); len(evs) != 0 {
			t.Fatalf("%s %+v before MySQL's first answer", kind, evs)
		}
	}
	m.answer()
	fresh.Wait()
	if why := h.e.needSlot(h.ctx, h.cfg.Pools[0], "talkable#3"); why != "" {
		t.Fatalf("needSlot says %q once MySQL answered", why)
	}
	h.settle()
	if got := releasesOf(h); !slices.Equal(got, []string{"release:review1:evicted"}) {
		t.Fatalf("releases %v once MySQL answered, want review1 evicted", got)
	}
}

// A service this daemon never probes holds nothing at a start: a stalled
// release of a pool no [[watch]] covers (the reconcile walks every [[pool]],
// the check probes the watched pools' services) resumes on the first
// reconcile after a start, as it did before the check; it would wait for
// good for a probe that never runs.
func TestAStalledReleaseOfAnUnwatchedPoolResumesAfterAStart(t *testing.T) {
	h, m, _ := serviceHarness(t, true)
	h.reviewedPR(2, "b1")
	releaseStalledSlot(h, "review1")
	h.cfg.Watches = slices.DeleteFunc(h.cfg.Watches, func(w config.Watch) bool { return strings.EqualFold(w.Owner, "talkable") })
	h.e.d.Services = services.New(m.dial, "", h.clock.Now) // the daemon restarts: its check knows nothing yet
	dialed := m.dialed(mysqlAddr)
	h.advance(31 * time.Minute)
	reconcileNow(h)
	if got := releasesOf(h); !slices.Equal(got, []string{"release:review1:evicted"}) {
		t.Fatalf("releases = %v, want the unwatched pool's stalled release resumed", got)
	}
	if m.dialed(mysqlAddr) != dialed {
		t.Fatal("the check dialed a MySQL no watched pool needs")
	}
}

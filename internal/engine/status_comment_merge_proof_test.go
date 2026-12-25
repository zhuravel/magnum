package engine

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	mergeAuthors = "**Merge:** not yet. Nobody works on it: the PR waits for the author. 2 optional left."
	mergeNobodys = "**Merge:** not known yet. Magnum cannot tell who works on it: Magnum cannot tell whether a review or a fix of `a1b2c3d` still comes. 2 optional left."
)

// A factory that stopped keeps its last verdict only while nothing happened
// on the PR since: a comment or a review after it was looked at by nobody,
// so the line is not known. Without one, the silence rewrites nothing.
func TestAStoppedFactoryDoesNotAnswerForANewerActivity(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 0, 0, "", "")
	h.mergeVerdict(OpenVerdict{Verdict: OpenIdle, Why: "nothing open at a1b2c3d", Head: statusHead, At: h.clock.Now()})
	decided := h.clock.Now()
	h.advance(time.Hour) // the factory looked last before that
	quiet, commented := h.pr(7), h.pr(7)
	quiet.ActivityAt, commented.ActivityAt = new(decided.Add(-time.Minute)), new(decided.Add(time.Minute))
	if got := h.mergeLineOfPR(quiet); got != mergeLineIdle {
		t.Errorf("no activity since the verdict: %q\nwant %q", got, mergeLineIdle)
	}
	if got := h.mergeLineOfPR(commented); got != mergeNotLooked {
		t.Errorf("a comment after the verdict of a factory that stopped: %q\nwant %q", got, mergeNotLooked)
	}
	h.mergeLooked(h.clock.Now())
	if got := h.mergeLineOfPR(commented); got != mergeLineIdle {
		t.Errorf("the same comment, with a factory that looks: %q\nwant %q", got, mergeLineIdle)
	}
}

// Where no look reads the PR (autofix never or own), what magnum's own rows
// still hold for the author is no "yes": an attention of another kind than
// the fix loop's end, and a reply to magnum's review that no round
// re-decides. Under a look, a reply newer than its verdict is not known.
func TestAnAttentionOrAReplyIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	for _, autofix := range []string{config.AutofixNever, config.AutofixOwn} {
		h.cfg.Pipeline.Autofix = autofix
		if got := h.mergeLineNow(); got != mergeLineYes {
			t.Fatalf("%s, nothing held: %q\nwant %q", autofix, got, mergeLineYes)
		}
		parked := h.pr(7)
		parked.State = store.PRNeedsAttention
		for _, kind := range []string{attention.KindFailed, attention.KindReviewHeld, ""} {
			h.e.setKV(h.ctx, KVPRAttention(pr.ID), kind)
			if got := h.mergeLineOfPR(parked); got != mergeAuthors {
				t.Errorf("%s, an attention of kind %q: %q\nwant %q", autofix, kind, got, mergeAuthors)
			}
		}
		h.e.delKV(h.ctx, KVPRAttention(pr.ID))
		replied := h.pr(7)
		replied.Replies = []store.Reply{{At: pr.ReviewedAt.Add(time.Minute), By: "alice", Thread: true}}
		if got := h.mergeLineOfPR(replied); got != mergeAuthors {
			t.Errorf("%s, a reply nobody re-decides: %q\nwant %q", autofix, got, mergeAuthors)
		}
	}
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	for _, c := range []struct {
		name string
		at   time.Time
		want string
	}{{"decided before the reply", *pr.ReviewedAt, mergeNotLooked}, {"decided after the reply", pr.ReviewedAt.Add(2 * time.Minute), mergeLineIdle}} {
		b, err := json.Marshal(OpenVerdict{Verdict: OpenIdle, Head: statusHead, At: c.at})
		if err != nil {
			t.Fatal(err)
		}
		h.e.setKV(h.ctx, KVPROpen(pr.ID), string(b))
		replied := h.pr(7)
		replied.Replies = []store.Reply{{At: pr.ReviewedAt.Add(time.Minute), By: "alice", Thread: true}}
		if got := h.mergeLineOfPR(replied); got != c.want {
			t.Errorf("an idle look %s: %q\nwant %q", c.name, got, c.want)
		}
	}
}

// A state this build does not know is not known, never "nobody works on it":
// a state of the PR, a phase of the factory's loop, an autofix. So is a loop
// whose push magnum reviewed with nothing left, until the factory's next
// tick decides on that review.
func TestAStateNobodyListedIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	for _, state := range []string{"a_later_builds", store.PRReleasing} {
		p := h.pr(7)
		p.State = state
		if got := h.mergeLineOfPR(p); got != mergeNobodys {
			t.Errorf("the PR's state %q: %q\nwant %q", state, got, mergeNobodys)
		}
	}
	h.cfg.Pipeline.Autofix = "a_later_builds"
	if got := h.mergeLineNow(); got != mergeNotLooked {
		t.Errorf("an autofix nobody knows: %q\nwant %q", got, mergeNotLooked)
	}
	h.cfg.Pipeline.Autofix = config.AutofixNever
	db := h.mergeFactory(pr)
	// The factory's registry takes only the phases of its build, so the
	// check is lifted for one of a later build.
	db.SetMaxOpenConns(1) // the pragma is the connection's
	if _, err := db.Exec(`PRAGMA ignore_check_constraints = 1`); err != nil {
		t.Fatal(err)
	}
	h.mergeWork(db, "a_later_builds", h.clock.Now(), statusHead, 1, 5, "", "")
	const unread = "**Merge:** not known yet. Magnum cannot tell who works on it: the fix loop's record does not read. 2 optional left."
	if got := h.mergeLineNow(); got != unread {
		t.Errorf("a phase nobody knows: %q\nwant %q", got, unread)
	}
	h.mergeWork(db, "reviewing", h.clock.Now(), statusHead, 5, 5, "", "")
	if got := h.mergeLineNow(); got != mergeNotLooked {
		t.Errorf("a loop that has not decided on the review of its push: %q\nwant %q", got, mergeNotLooked)
	}
}

// The line does not flip: over the same facts it says the same at two ticks
// 5 minutes apart, in every state in which no fixer works, also one whose
// verdict names a time that passes between them.
func TestTheLineIsTheSameFiveMinutesLater(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultProblem)
	db := h.mergeFactory(pr)
	at := h.clock.Now()
	sums, err := h.st.LastReviewSummaries(h.ctx, []int64{pr.ID})
	if err != nil {
		t.Fatal(err)
	}
	run := sums[pr.ID].RunID
	open := func(why, more string) string {
		return `{"verdict":"waits","why":"` + why + `","open":1,"head":"` + statusHead + `","at":"` + store.FormatTime(at) + `"` + more + `}`
	}
	until := `,"until":"` + store.FormatTime(at.Add(3*time.Minute)) + `"`
	const inLine, nobody = "**Merge:** not yet. The fixer waits in line: " + mergeLeft, mergeNobody
	for _, c := range []struct {
		name, autofix, phase, loop, verdict, record string
		paused                                      bool
		want                                        string
	}{
		{"a wait that ends between the ticks", "open", "idle", "", open("settling", until), "", false, inLine},
		{"a start only you free", "open", "idle", "", open("no fixer role", until+`,"no_fixer":true`), "", false,
			nobody + "no fixer can work on this PR, " + mergeLeft},
		{"a wait that names no end, after a stop that ended", "open", "idle", `{"ended":"stopped"}`, open("the PR changed during the look", ""), "", false, inLine},
		{"your stop", "open", "idle", `{"ended":"stopped"}`, open((&fixwork.StopHold{Head: statusHead}).Words(), ""), "", false,
			nobody + "the author stopped the fix loop, " + mergeLeft},
		{"a loop a pause holds back", "open", "idle", "", open("paused by you", ""), "", true, nobody + "automatic fixes are paused, " + mergeLeft},
		{"a fix queued before the pause", "open", "queued", "", open("queued", ""), "", true, inLine},
		{"own, before the factory queues it, under a pause", "own", "idle", "", "", "", true, inLine},
		{"own, once the factory queued it, under the pause", "own", "queued", "", "", `{"review":"` + run + `","at":"` + store.FormatTime(at) + `"}`, true, inLine},
		{"own, refused for good", "own", "idle", "", "", `{"refused":"` + run + `","why":"no_fixer","at":"` + store.FormatTime(at) + `"}`, false,
			nobody + "no fixer can work on this PR, " + mergeLeft},
	} {
		h.cfg.Pipeline.Autofix = c.autofix
		phased := pr.ReviewedAt.Add(-time.Hour)
		if c.phase == "queued" {
			phased = at
		}
		h.mergeWork(db, c.phase, phased, statusHead, 1, 5, "", c.loop)
		h.mergeFile("open.json", c.verdict)
		h.mergeFile("autofix.json", c.record)
		h.mergePause(c.paused)
		for tick := range 2 {
			h.mergeLooked(h.clock.Now())
			if got := h.mergeLineNow(); got != c.want {
				t.Errorf("%s, tick %d: %q\nwant %q", c.name, tick+1, got, c.want)
			}
			h.advance(5 * time.Minute)
		}
	}
}

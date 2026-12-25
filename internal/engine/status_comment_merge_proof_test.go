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

// Where no look reads the PR (autofix never or own), what magnum's own rows
// still hold for the author is no "yes": an attention of another kind than
// the fix loop's end, and a reply to magnum's review that no round
// re-decides. Under a look, a reply newer than its verdict is not known, and
// one it counted with is taken in.
func TestAnAttentionOrAReplyIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	h.advance(mergeOwnStart) // no loop of autofix = "own" comes of the review any more
	for _, autofix := range []string{config.AutofixNever, config.AutofixOwn} {
		h.cfg.Pipeline.Autofix = autofix
		if got := h.mergeLineNow(); got != mergeLineYours {
			t.Fatalf("%s, nothing held: %q\nwant %q", autofix, got, mergeLineYours)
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
	}{{"decided before the reply", *pr.ReviewedAt, mergeNotLooked}, {"decided after the reply", pr.ReviewedAt.Add(2 * time.Minute), mergeLineYes}} {
		b, err := json.Marshal(OpenVerdict{Verdict: OpenIdle, Head: statusHead, At: c.at, ReadAt: c.at, Counted: &fixwork.OpenCount{}})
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
// a state of the PR, a phase of the factory's loop. An autofix it does not
// know looks at nothing: your call.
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
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Errorf("an autofix nobody knows: %q\nwant %q", got, mergeLineYours)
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
	const unread = "**Merge:** not yet. Magnum cannot tell who works on it: the fix loop's record does not read. 2 optional left."
	if got := h.mergeLineNow(); got != unread {
		t.Errorf("a phase nobody knows: %q\nwant %q", got, unread)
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
	open := func(why, more string) string {
		return `{"verdict":"waits","why":"` + why + `","open":1,"head":"` + statusHead + `","at":"` + store.FormatTime(at) + `"` + more + `}`
	}
	until := `,"until":"` + store.FormatTime(at.Add(3*time.Minute)) + `"`
	const inLine, nobody = "**Merge:** not yet. The fixer waits in line: " + mergeLeft, mergeNobody
	for _, c := range []struct {
		name, autofix, phase, loop, verdict string
		paused                              bool
		want                                string
	}{
		{"a wait that ends between the ticks", "open", "idle", "", open("settling", until), false, inLine},
		{"a start only you free", "open", "idle", "", open("no fixer role", until+`,"no_fixer":true`), false,
			nobody + "no fixer can work on this PR, " + mergeLeft},
		{"a wait that names no end, after a stop that ended", "open", "idle", `{"ended":"stopped"}`, open("the PR changed during the look", ""), false, inLine},
		{"your stop", "open", "idle", `{"ended":"stopped"}`, open((&fixwork.StopHold{Head: statusHead}).Words(), ""), false,
			nobody + "the author stopped the fix loop, " + mergeLeft},
		{"a loop a pause holds back", "open", "idle", "", open("paused by you", ""), true, nobody + "automatic fixes are paused, " + mergeLeft},
		{"a fix queued before the pause", "open", "queued", "", open("queued", ""), true, inLine},
		{"own, once the factory queued it, under the pause", "own", "queued", "", "", true, inLine},
	} {
		h.cfg.Pipeline.Autofix = c.autofix
		phased := pr.ReviewedAt.Add(-time.Hour)
		if c.phase == "queued" {
			phased = at
		}
		h.mergeWork(db, c.phase, phased, statusHead, 1, 5, "", c.loop)
		h.mergeFile("open.json", c.verdict)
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

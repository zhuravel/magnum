package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	mergeRuleOthers  = "[2 open items of other reviewers](https://github.com/talkable/talkable/pull/7#discussion_r9)"
	mergeNothingOpen = `"counted":{"others":0,"magnum":0}`
	mergeTwoOpen     = `"open":3,"counted":{"others":2,"magnum":0,"url":"https://github.com/talkable/talkable/pull/7#discussion_r9"}`
)

// mergeRuleVerdict writes the factory's verdict of PR #7 at the head,
// read and decided at at, as its JSON holds it: more is its other fields.
func (h *harness) mergeRuleVerdict(verdict, why string, at time.Time, more string) {
	h.t.Helper()
	if more != "" {
		more = "," + more
	}
	h.mergeFile("open.json", fmt.Sprintf(`{"verdict":%q,"why":%q,"head":%q,"at":%q,"read_at":%q%s}`, verdict, why, statusHead, store.FormatTime(at),
		store.FormatTime(at), more))
}

// "Yes" stands on a verdict that is not older than the PR's last activity
// and counted nothing open, whatever its reason and whether the factory
// still looks. An activity after it (a reviewer who approves and leaves
// threads in one review, a draft that is ready now) is not known yet while
// the factory looks, and your call once it stopped; so is a verdict of a
// build that counted nothing.
func TestYesStandsOnACountNotOlderThanTheLastActivity(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	at := h.clock.Now()
	h.mergeWork(db, "idle", at, statusHead, 0, 5, "", `{"ended":"done"}`)
	h.advance(10 * time.Minute)
	quiet, moved := h.pr(7), h.pr(7)
	quiet.ActivityAt, moved.ActivityAt = new(at.Add(-time.Minute)), new(h.clock.Now())
	for _, c := range []struct {
		name, verdict, counted                string
		quiet, moved, quietStopped, movedStop string
	}{
		{"idle", "idle", mergeNothingOpen, mergeLineYes, mergeNotLooked, mergeLineYes, mergeLineYours},
		{"off", "off", mergeNothingOpen, mergeLineYes, mergeNotLooked, mergeLineYes, mergeLineYours},
		{"off, not counted", "off", "", mergeLineYours, mergeNotLooked, mergeLineYours, mergeLineYours},
		{"idle, of a build that counts nothing", "idle", "", mergeLineYours, mergeNotLooked, mergeLineYours, mergeLineYours},
	} {
		h.mergeRuleVerdict(c.verdict, "nothing open", at, c.counted)
		h.mergeLooked(h.clock.Now())
		if got := h.mergeLineOfPR(quiet); got != c.quiet {
			t.Errorf("%s, no activity since: %q\nwant %q", c.name, got, c.quiet)
		}
		if got := h.mergeLineOfPR(moved); got != c.moved {
			t.Errorf("%s, an activity since: %q\nwant %q", c.name, got, c.moved)
		}
		h.mergeLooked(at.Add(-time.Hour))
		if got := h.mergeLineOfPR(quiet); got != c.quietStopped {
			t.Errorf("%s, no activity since, a factory that stopped: %q\nwant %q", c.name, got, c.quietStopped)
		}
		if got := h.mergeLineOfPR(moved); got != c.movedStop {
			t.Errorf("%s, an activity since, a factory that stopped: %q\nwant %q", c.name, got, c.movedStop)
		}
	}
}

// Threads of another reviewer that no fixer takes now (your stop, the day's
// cap, a pause, no fixer, the factory's fixes off) are "not yet", named with
// their link and what holds the fix.
func TestAnotherReviewersOpenThreadsAreNamedBehindAHold(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	at := h.clock.Now()
	stop := fixwork.StopHold{Head: statusHead, At: at}
	ledger, err := json.Marshal(map[string]any{"stopped": stop})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, verdict, why, more, ledger, fix string
		paused                                bool
		held                                  string
	}{
		{"your stop", "waits", stop.Words(), "", string(ledger), "on", false, "the author stopped the fix loop"},
		{"the day's cap", "needs_you", "2 loops today", `,"needs":[{"kind":"loop","reason":"loops_used"}]`, "", "on", false,
			"automatic fixes reached their daily limit of loops"},
		{"a pause", "waits", "paused by you", "", "", "on", true, "automatic fixes are paused"},
		{"no fixer", "waits", "no fixer role", `,"no_fixer":true`, "", "on", false, "no fixer can work on this PR"},
		{"the factory's fixes off", "fixing", "starts a fix loop", "", "", "off", false, "automatic fixes are off for this PR"},
	} {
		h.mergeWork(db, "idle", at, statusHead, 2, 5, "", `{"ended":"done"}`)
		h.mergeLedger(db, c.ledger)
		h.cfg.Factory.Fix = c.fix
		h.mergePause(c.paused)
		h.mergeRuleVerdict(c.verdict, c.why, at, mergeTwoOpen+c.more)
		want := mergeNobody + c.held + ", " + mergeRuleOthers + ". 2 optional left."
		if got := h.mergeLineNow(); got != want {
			t.Errorf("%s: %q\nwant %q", c.name, got, want)
		}
	}
}

// Beside a loop that ended for the author (held, at its cap, on an error)
// new threads of another reviewer start no loop under a pause, with no
// fixer, with the factory's fixes off or once it stopped: the line keeps
// the loop's end and never says that the fixer waits in line.
func TestAHoldStandsBesideALoopThatEnded(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	at := h.clock.Now()
	held := h.mergeCalls([]int{4100}, "4100 P2 app/a.rb:1: not fixed. The author's call: (a) keep, or (b) drop?")
	parked := h.pr(7)
	parked.State = store.PRNeedsAttention
	h.e.setKV(h.ctx, KVPRAttention(pr.ID), attention.KindFix)
	for _, l := range []struct{ name, loop, end string }{
		{"held", held, "the fix loop waits for the author's decision on [1 finding](" + mergeCallThread + ")"},
		{"capped", `{"ended":"capped"}`, "the fix loop stopped at its limit of 5 cycles"},
		{"failed", `{"ended":"failed"}`, "the fix loop stopped on an error"},
	} {
		h.mergeWork(db, "held", at, statusHead, 5, 5, "", l.loop)
		want := mergeNobody + l.end + ", " + mergeRuleOthers + ". 2 optional left."
		for _, c := range []struct {
			name, verdict, more string
			set, end            func()
		}{
			{"a pause", "waits", "", func() { h.mergePause(true) }, func() { h.mergePause(false) }},
			{"no fixer", "waits", `,"no_fixer":true`, func() {}, func() {}},
			{"fixes off", "fixing", "", func() { h.cfg.Factory.Fix = "off" }, func() { h.cfg.Factory.Fix = config.FactoryFixOn }},
			{"a factory that stopped", "fixing", "", func() { h.mergeLooked(at.Add(-time.Hour)) }, func() { h.mergeLooked(h.clock.Now()) }},
		} {
			c.set()
			h.mergeRuleVerdict(c.verdict, "2 threads", at, mergeTwoOpen+c.more)
			if got := h.mergeLineOfPR(parked); got != want {
				t.Errorf("%s, %s: %q\nwant %q", l.name, c.name, got, want)
			}
			c.end()
		}
		if got := h.mergeLineOfPR(parked); !strings.HasPrefix(got, "**Merge:** not yet. The fixer waits in line: ") {
			t.Errorf("%s, with nothing that holds the start: %q", l.name, got)
		}
	}
}

// `magnum approve` posts a review with no run of its own: the line goes on
// from the last run's review of the same head, today and two days later. A
// manual change request blocks.
func TestAManualVerdictLeavesTheReviewsFindings(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	manual := func(event string) {
		t.Helper()
		if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("last_review_id", int64(999)); u.Set("last_review_event", event) }); err != nil {
			t.Fatal(err)
		}
	}
	manual("APPROVED")
	h.e.setKV(h.ctx, KVPRManualVerdict(pr.ID), "999")
	for range 2 {
		if got := h.mergeLineNow(); got != mergeLineYours {
			t.Errorf("after `magnum approve`: %q\nwant %q", got, mergeLineYours)
		}
		h.advance(48 * time.Hour)
	}
	manual("CHANGES_REQUESTED")
	if got, want := h.mergeLineNow(), mergeNobody+"Magnum's review of `a1b2c3d` is blocking. 2 optional left."; got != want {
		t.Errorf("after `magnum request-changes`: %q\nwant %q", got, want)
	}
}

// A paused round of a muted PR goes on for nobody: the line does not say
// that magnum reviews.
func TestAMutedPausedRoundIsNoReview(t *testing.T) {
	h := mergeLineHarness(t)
	h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	pr := h.pr(7)
	pr.State = store.PRPaused
	if got := h.mergeLineOfPR(pr); !strings.Contains(got, "Magnum reviews") {
		t.Errorf("a paused round: %q", got)
	}
	pr.Muted = true
	if got := h.mergeLineOfPR(pr); got != mergeLineYours {
		t.Errorf("a paused round of a muted PR: %q\nwant %q", got, mergeLineYours)
	}
}

// A comment costs one edit at most: while the look has not taken it in, the
// posted line stands, unless it says "yes" or "your call".
func TestAnActivityKeepsAPostedLineThatPromisesNothing(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 0, 5, "", `{"ended":"done"}`)
	post := func(counted string) string {
		t.Helper()
		h.mergeRuleVerdict("idle", "nothing open", h.clock.Now(), counted)
		h.advance(7 * time.Minute)
		h.mergeLooked(h.clock.Now())
		h.tick()
		return mergeLineOf(t, h.statusComment(7))
	}
	comment := func() string {
		t.Helper()
		h.advance(time.Minute)
		if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE prs SET activity_at = ? WHERE id = ?`, store.FormatTime(h.clock.Now()), pr.ID); err != nil {
			t.Fatal(err)
		}
		h.advance(7 * time.Minute)
		h.mergeLooked(h.clock.Now())
		h.tick()
		return mergeLineOf(t, h.statusComment(7))
	}
	two := mergeNobody + mergeRuleOthers + ". 2 optional left."
	if got := post(mergeTwoOpen); got != two {
		t.Fatalf("two threads open: %q\nwant %q", got, two)
	}
	// The PR answered them, and the look has not read that yet.
	h.mergeRuleVerdict("idle", "nothing open", h.clock.Now(), mergeNothingOpen)
	edits := h.statusEdits()
	if got := comment(); got != two || h.statusEdits() != edits {
		t.Errorf("a comment over a line that says not yet: %q with %d edits, want it to stand", got, h.statusEdits()-edits)
	}
	if got := post(mergeNothingOpen); got != mergeLineYes {
		t.Fatalf("nothing open: %q\nwant %q", got, mergeLineYes)
	}
	if got := comment(); got != mergeNotLooked {
		t.Errorf("a comment over a yes: %q\nwant %q", got, mergeNotLooked)
	}
}

// The look itself brings the proof: an idle PR's verdict holds the count,
// and one whose last activity is newer than its verdict gets the verdict
// written again at the next look, although it says the same.
func TestTheLookCountsAgainAfterAnActivity(t *testing.T) {
	h, _ := openHarness(t, findings(map[string]int{}, "COMMENTED"))
	h.tick() // reviewed
	h.pastSettle()
	h.tick()
	first := h.wantOpen(OpenIdle, "nothing open")
	if first.Counted == nil || *first.Counted != (fixwork.OpenCount{}) {
		t.Fatalf("an idle look counted %+v, want nothing open", first.Counted)
	}
	h.advance(time.Minute)
	at := h.clock.Now()
	if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE prs SET activity_at = ? WHERE id = ?`, store.FormatTime(at), h.pr(2).ID); err != nil {
		t.Fatal(err)
	}
	h.advance(10 * time.Minute) // past the settle, before the look reads GitHub again by itself
	h.tick()
	if got := deref(h.pr(2).ActivityAt); !got.Equal(at) {
		t.Fatalf("the PR's last activity is %s, want the %s set", got, at)
	}
	if v := h.wantOpen(OpenIdle, "nothing open"); v.At.Before(at) || v.Counted == nil {
		t.Errorf("after an activity at %s the verdict is of %s, counted %+v", at, v.At, v.Counted)
	}
}

package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	mergeSettles = "**Merge:** not known yet. Nobody works on it: a reviewer can still be at work after the PR's last activity. 2 optional left."
	mergeCounted = "**Merge:** the author's call. Magnum's review has no open problem, CI passed, approved. "
)

// mergeActivity records an activity on PR #7 now, as the poll does.
func (h *harness) mergeActivity(at time.Time) {
	h.t.Helper()
	if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE prs SET activity_at = ? WHERE number = 7`, store.FormatTime(at)); err != nil {
		h.t.Fatal(err)
	}
}

// mergeCountOf is a count of nothing open from a read of GitHub at at.
func mergeCountOf(at time.Time) string {
	return fmt.Sprintf(`"read_at":%q,%s`, store.FormatTime(at), mergeNothingOpen)
}

// A reviewer approves with a thread right after the look read GitHub, the
// look decides again on that read, and then the poll brings the activity:
// the count is of the read, not of the decision, so it proves nothing, also
// once the factory stopped and days later.
func TestACountIsAsOldAsItsRead(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	read := h.clock.Now()
	h.mergeWork(db, "idle", read, statusHead, 0, 5, "", `{"ended":"done"}`)
	h.advance(5 * time.Minute)
	thread := h.clock.Now()
	h.advance(10 * time.Second)
	for _, verdict := range []string{"idle", "off", "needs_you", "waits"} {
		h.mergeRuleVerdict(verdict, "nothing open", h.clock.Now(), mergeCountOf(read))
		h.mergeLooked(h.clock.Now())
		h.mergeActivity(pr.CreatedAt)
		if got := h.mergeLineNow(); got != mergeLineYes {
			t.Fatalf("%s, before the poll knows of the thread: %q\nwant %q", verdict, got, mergeLineYes)
		}
		h.mergeActivity(thread)
		if got := h.mergeLineNow(); got != mergeNotLooked {
			t.Errorf("%s, once the poll does: %q\nwant %q", verdict, got, mergeNotLooked)
		}
		h.mergeLooked(read.Add(-time.Hour))
		if got := h.mergeLineNow(); got != mergeLineYours {
			t.Errorf("%s, and the factory stopped: %q\nwant %q", verdict, got, mergeLineYours)
		}
	}
	h.advance(72 * time.Hour)
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Errorf("three days later: %q\nwant %q", got, mergeLineYours)
	}
	h.mergeLooked(h.clock.Now())
	h.mergeRuleVerdict("idle", "nothing open", h.clock.Now(), mergeCountOf(thread))
	if got := h.mergeLineNow(); got != mergeLineYes {
		t.Errorf("a read as old as the activity: %q\nwant %q", got, mergeLineYes)
	}
}

// Threads the look counted open on this head stay a block when an activity
// or magnum's next review followed and the factory stopped: only a stale
// zero says nothing.
func TestAStaleCountOfOpenThreadsStillBlocks(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	at := h.clock.Now()
	h.mergeWork(db, "idle", at, statusHead, 0, 5, "", `{"ended":"done"}`)
	h.advance(10 * time.Minute)
	h.mergeActivity(h.clock.Now())
	h.mergeLooked(at.Add(-time.Hour))
	want := mergeNobody + mergeRuleOthers + ". 2 optional left."
	h.mergeRuleVerdict("needs_you", "2 threads", at, mergeTwoOpen)
	if got := h.mergeLineNow(); got != want {
		t.Errorf("an activity after the count: %q\nwant %q", got, want)
	}
	h.mergeRuleVerdict("needs_you", "2 threads", pr.ReviewedAt.Add(-time.Minute), mergeTwoOpen)
	if got := h.mergeLineNow(); got != want {
		t.Errorf("a review of magnum's after the count: %q\nwant %q", got, want)
	}
}

// Where GitHub blocks an approved PR whose checks passed and does not say
// why, the merge is the author's call, today and three days later: some
// repositories block every PR by a rule their admins pass by.
func TestABlockGitHubDoesNotExplainIsTheAuthorsCall(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": false}}
	h := newHarness(t, statusOn, withMergeReads(m))
	h.mergeReviewed(blockedPR(7, statusHead), mergeResultOptional)
	want := mergeCounted + "Threads of other reviewers were not checked. GitHub blocks the merge and does not say why. 2 optional left."
	for range 2 {
		if got := h.mergeLineNow(); got != want {
			t.Errorf("%q\nwant %q", got, want)
		}
		h.advance(72 * time.Hour)
		h.tick()
	}
}

// For the settle's quiet time after an activity a count of nothing open is
// no "yes": the reviewer who approved may still write. A posted line that
// promised nothing stands meanwhile, so an approval costs one edit.
func TestAFreshActivityIsNoYesUntilItSettled(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 0, 5, "", `{"ended":"done"}`)
	h.mergeRuleVerdict("needs_you", "2 threads", h.clock.Now(), mergeTwoOpen)
	h.advance(7 * time.Minute)
	h.mergeLooked(h.clock.Now())
	h.tick()
	two := mergeNobody + mergeRuleOthers + ". 2 optional left."
	if got := mergeLineOf(t, h.statusComment(7)); got != two {
		t.Fatalf("two threads open: %q\nwant %q", got, two)
	}
	h.advance(5 * time.Minute)
	h.mergeActivity(h.clock.Now())
	h.advance(30 * time.Second)
	h.mergeRuleVerdict("waits", "settling", h.clock.Now(), mergeNothingOpen)
	h.mergeLooked(h.clock.Now())
	edits := h.statusEdits()
	if got := h.mergeLineNow(); got != mergeSettles {
		t.Errorf("30 seconds after the activity: %q\nwant %q", got, mergeSettles)
	}
	h.tick()
	if got := mergeLineOf(t, h.statusComment(7)); got != two || h.statusEdits() != edits {
		t.Errorf("the comment meanwhile: %q with %d edits, want it to stand", got, h.statusEdits()-edits)
	}
	h.advance(3 * time.Minute)
	h.mergeLooked(h.clock.Now())
	h.tick()
	if got := mergeLineOf(t, h.statusComment(7)); got != mergeLineYes || h.statusEdits() != edits+1 {
		t.Errorf("once it settled: %q with %d edits, want %q with one", got, h.statusEdits()-edits, mergeLineYes)
	}
}

// Right after a loop ended, the look's verdict is from before it: it starts
// no loop, so the line names no fixer in line until the look decides again.
func TestAVerdictFromBeforeTheLoopsEndStartsNoLoop(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	at := h.clock.Now()
	h.mergeRuleVerdict("fixing", "fixing, cycle 1 of 5", at, mergeTwoOpen)
	h.advance(5 * time.Minute)
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 1, 5, "", `{"ended":"done"}`)
	h.mergeLooked(h.clock.Now())
	if got := h.mergeLineNow(); strings.Contains(got, "The fixer") {
		t.Errorf("a verdict from before the loop's end: %q", got)
	}
	h.mergeRuleVerdict("fixing", "starts a fix loop", h.clock.Now(), mergeTwoOpen)
	if got := h.mergeLineNow(); !strings.Contains(got, "The fixer waits in line") {
		t.Errorf("a verdict after it: %q", got)
	}
}

// Open comments of people outside the repository, which no fixer reads, are
// in the count, so it is no proof: magnum's own look writes them too.
func TestAnOutsidersThreadIsNoYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 0, 5, "", `{"ended":"done"}`)
	h.mergeLooked(h.clock.Now())
	h.mergeRuleVerdict("idle", "nothing open", h.clock.Now(), `"counted":{"others":0,"magnum":0,"outside":1}`)
	want := mergeCounted + "Comments of people outside the repository were not checked. 2 optional left."
	if got := h.mergeLineNow(); got != want {
		t.Errorf("%q\nwant %q", got, want)
	}

	look, _ := openHarness(t, findings(map[string]int{}, "COMMENTED"))
	look.tick() // reviewed
	look.gh.threads = map[int][]github.Thread{2: {{ID: "outsider", Comments: []github.ThreadComment{{ID: 4100, AuthorLogin: "alice", AuthorType: "User",
		AuthorAssociation: "NONE", Body: "Is this right?", CreatedAt: look.clock.Now()}}}}}
	look.pastSettle()
	look.tick()
	b, err := json.Marshal(look.wantOpen(OpenIdle, "nothing open").Counted)
	if err != nil || !strings.Contains(string(b), `"outside":1`) {
		t.Errorf("the look counted %s (%v), want the outsider's comment in it", b, err)
	}
}

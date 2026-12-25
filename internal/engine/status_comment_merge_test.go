package engine

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// mergeLineHarness is a harness with the status comment on and the merge's
// facts read (the probe's branch rules, the required Completion check, the
// operator able to merge past a block), so the merge judge has what the
// poll records for it.
func mergeLineHarness(t *testing.T) *harness {
	t.Helper()
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	return newHarness(t, statusOn, withMergeReads(m))
}

// mergeOwn is the operator's PR #7 at head as GitHub lets it merge:
// approved, its required check passed, its merge clean.
func mergeOwn(head string) prSpec {
	spec := blockedPR(7, head)
	spec.merge = "CLEAN"
	return spec
}

// mergeQueued shows spec, a PR #7, after a baseline sync, queued for its
// first review.
func (h *harness) mergeQueued(spec prSpec) {
	h.t.Helper()
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick() // first sync: #1 baseline
	h.open(prSpec{n: 1, head: "base1"}, spec)
	h.tick()
	h.wantState(7, store.PRQueued)
}

// mergeReviewed shows spec, a PR #7, runs its first round, records result
// as what the round stored of its review (the run row's result_json, which
// the harness's fake round leaves out) and returns the PR once the comment
// says the review is posted.
func (h *harness) mergeReviewed(spec prSpec, result string) store.PR {
	h.t.Helper()
	h.mergeQueued(spec)
	h.advance(5 * time.Minute)
	h.tick() // the round runs and posts
	pr := h.wantState(7, store.PRReviewed)
	if _, err := h.st.DB().ExecContext(h.ctx, `INSERT INTO runs (id, pr_id, round, role, kind, target_sha, identity, reviewer_login,
  state, outcome, review_id, review_url, prompt_text, result_json, created_at)
  VALUES ('run-merge-line-1', ?, 1, 'codex-judge', 'initial', ?, 'talkable-app', 'talkable[bot]', 'verified', 'posted', ?, ?, 'p', ?, ?)`,
		pr.ID, spec.head, *pr.LastReviewID, reviewURL(7, *pr.LastReviewID), result, store.FormatTime(h.clock.Now())); err != nil {
		h.t.Fatal(err)
	}
	h.advance(2 * time.Minute)
	h.tick()
	return h.pr(7)
}

// mergeLineOf is the merge line of comment c: its second line, right after
// the marker, with a blank line under it; "" when the comment carries none.
func mergeLineOf(t *testing.T, c fakeComment) string {
	t.Helper()
	lines := strings.SplitN(c.body, "\n", 4)
	if len(lines) < 3 || lines[0] != statusMarker {
		t.Fatalf("status comment does not start with its marker:\n%s", c.body)
	}
	if !strings.HasPrefix(lines[1], "**Merge:** ") {
		if strings.Contains(c.body, "**Merge:**") {
			t.Fatalf("the merge line is not the comment's second line:\n%s", c.body)
		}
		return ""
	}
	if lines[2] != "" || len(lines) < 4 || !strings.HasPrefix(lines[3], "**Magnum review status** ") {
		t.Fatalf("the merge line is not followed by a blank line and the header:\n%s", c.body)
	}
	return lines[1]
}

// statusEdits is how many times magnum edited a status comment.
func (h *harness) statusEdits() int { return h.gh.count("edit_issue_comment:talkable/talkable:") }

const (
	mergeResultOptional = `{"event":"COMMENT","verdict":"non_blocking","findings":{"P3":2}}`
	mergeLineYours      = "**Merge:** the author's call. Magnum's review has no open problem, CI passed, approved. Threads of other reviewers were not checked. 2 optional left."
	mergeLineYes        = "**Merge:** yes. Nobody works on it: no open problems, CI passed, approved. 2 optional left." // the look counted
)

// The status comment of the operator's own PR leads with the merge line:
// right after the marker line, a blank line, then magnum's lines as they
// were. While the review waits the line says so and names no block; once
// the review of the head is posted, with the checks passed, the PR approved
// and GitHub letting it merge, it is the author's call where no look checks
// the other reviewers' threads, with the optional items left.
func TestTheStatusCommentLeadsWithTheMergeLine(t *testing.T) {
	h := mergeLineHarness(t)
	start := h.clock.Now()
	h.mergeQueued(mergeOwn(statusHead))
	want := statusMarker + "\n**Merge:** not yet. Magnum's review of `a1b2c3d` waits in line.\n\n" +
		strings.TrimPrefix(statusHeader(start), statusMarker+"\n") +
		"- [x] Review queued for `a1b2c3d`: not before " + utcClock(start.Add(5*time.Minute)) + " (the push quiet period)\n" +
		"- [ ] In progress\n- [ ] Posted\n\n" + statusSelf + "\n" + statusMerge
	if c := h.statusComment(7); c.body != want {
		t.Fatalf("queued:\n%s\nwant:\n%s", c.body, want)
	}

	var during string
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		pr, err := h.lookupPR(7)
		if err != nil {
			return failRound(t, fmt.Errorf("the PR under review: %w", err))
		}
		during = waits.MergeLineOf(MergeLineFacts(h.ctx, h.st, h.cfg, nil, "talkable/talkable", pr, h.clock.Now())).Public
		return h.rd.posted(h.ctx, in, 1)
	}
	h.advance(5 * time.Minute)
	h.tick() // the round runs and posts
	if during != "**Merge:** not yet. Magnum reviews `a1b2c3d` now." {
		t.Errorf("while the round runs: %q", during)
	}
	pr := h.wantState(7, store.PRReviewed)
	if _, err := h.st.DB().ExecContext(h.ctx, `INSERT INTO runs (id, pr_id, round, role, kind, target_sha, identity, reviewer_login,
  state, outcome, review_id, review_url, prompt_text, result_json, created_at)
  VALUES ('run-merge-line-1', ?, 1, 'codex-judge', 'initial', ?, 'talkable-app', 'talkable[bot]', 'verified', 'posted', ?, ?, 'p', ?, ?)`,
		pr.ID, statusHead, *pr.LastReviewID, reviewURL(7, *pr.LastReviewID), mergeResultOptional, store.FormatTime(h.clock.Now())); err != nil {
		t.Fatal(err)
	}
	h.advance(2 * time.Minute)
	h.tick()
	want = statusMarker + "\n" + mergeLineYours + "\n\n" + strings.TrimPrefix(statusHeader(h.clock.Now()), statusMarker+"\n") +
		"Review of `a1b2c3d` posted " + utcClock(*pr.ReviewedAt) + ": No blocking problems, 2 optional. " + reviewURL(7, *pr.LastReviewID)
	if c := h.statusComment(7); c.body != want {
		t.Fatalf("posted:\n%s\nwant:\n%s", c.body, want)
	}
}

// A merge line that says the same edits nothing, however many ticks pass:
// no form of it holds a clock. A fact that changes it edits the comment
// once, the line alone, and no sooner than two minutes after the comment's
// last write; the line is kept beside the body's sum.
func TestAnUnchangedMergeLineWritesNothing(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	c := h.statusComment(7)
	if got := mergeLineOf(t, c); got != mergeLineYours {
		t.Fatalf("merge line: %q, want %q", got, mergeLineYours)
	}
	if shown, _ := h.e.getKV(h.ctx, kvPRMergeLine(pr.ID)); shown != mergeLineYours {
		t.Fatalf("the recorded line: %q, want the line shown", shown)
	}
	edits := h.statusEdits()
	for range 5 {
		h.advance(7 * time.Minute)
		h.tick()
	}
	if got := h.statusEdits(); got != edits {
		t.Fatalf("%d edits over five ticks of an unchanged line, want none", got-edits)
	}
	if got := h.statusComment(7); got.body != c.body {
		t.Fatalf("comment changed:\n%s\nwas:\n%s", got.body, c.body)
	}

	red := mergeOwn(statusHead)
	red.ci, red.checks = "FAILURE", []github.Check{completionCheck(github.CheckFailed)}
	h.open(prSpec{n: 1, head: "base1"}, red)
	h.advance(7 * time.Minute)
	h.tick()
	const failed = "**Merge:** not yet. Nobody works on it: CI failed at `a1b2c3d`. 2 optional left."
	after := h.statusComment(7)
	if got := mergeLineOf(t, after); got != failed || h.statusEdits() != edits+1 {
		t.Fatalf("after CI failed: line %q with %d edits, want %q with one", got, h.statusEdits()-edits, failed)
	}
	if rest := strings.Replace(after.body, failed, mergeLineYours, 1); rest != c.body {
		t.Fatalf("the edit changed more than the line:\n%s\nwas:\n%s", after.body, c.body)
	}

	h.open(prSpec{n: 1, head: "base1"}, mergeOwn(statusHead)) // the check passes again, a minute after the edit
	h.advance(time.Minute)
	h.tick()
	if got := h.statusEdits(); got != edits+1 {
		t.Fatalf("%d edits within two minutes of the last write, want it to wait", got-edits-1)
	}
	h.advance(time.Minute)
	h.tick()
	if got := mergeLineOf(t, h.statusComment(7)); got != mergeLineYours || h.statusEdits() != edits+2 {
		t.Fatalf("two minutes after the last write: line %q with %d edits, want %q with two", got, h.statusEdits()-edits, mergeLineYours)
	}
}

// A read of the line's facts that fails edits nothing: the comment keeps
// the line it carries, over every tick of the failure, and never flips to
// "not known yet" and back for one bad read.
func TestAFailedReadLeavesTheMergeLine(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	c := h.statusComment(7)
	if got := mergeLineOf(t, c); got != mergeLineYours {
		t.Fatalf("merge line: %q, want %q", got, mergeLineYours)
	}
	edits := h.statusEdits()
	failKVRead(h, fixwork.KVPRFixOwner(pr.ID))
	if f := MergeLineFacts(h.ctx, h.st, h.cfg, nil, "talkable/talkable", h.pr(7), h.clock.Now()); f.Fresh {
		t.Fatal("the facts read fresh over an owner row that does not read")
	}
	for range 3 {
		h.advance(7 * time.Minute)
		h.tick()
	}
	if got := h.statusComment(7); got.body != c.body || h.statusEdits() != edits {
		t.Fatalf("%d edits over a failed read, want none; the comment:\n%s", h.statusEdits()-edits, got.body)
	}
}

// A fix loop of the factory's that stopped for the author's decision shows
// in the status comment: the line names the wait with the link of the
// thread, then the reviewer's change request, and counts the finding as the
// decision, not as a problem to fix. Its words are fixed: the fixer's
// question is not in it.
func TestAHeldLoopShowsInTheStatusComment(t *testing.T) {
	h := mergeLineHarness(t)
	spec := mergeOwn(statusHead)
	spec.gate = &github.ReviewGate{Decision: "CHANGES_REQUESTED"}
	pr := h.mergeReviewed(spec, `{"event":"COMMENT","verdict":"non_blocking","findings":{"P2":1,"P3":5}}`)
	const open = "**Merge:** not yet. Nobody works on it: 1 problem to fix, a reviewer asked for changes. 5 optional left."
	if got := mergeLineOf(t, h.statusComment(7)); got != open {
		t.Fatalf("before the loop: %q, want %q", got, open)
	}

	owner, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: h.clock.Now(), By: "magnum fix --handover"}.Value()
	if err != nil {
		t.Fatal(err)
	}
	h.e.setKV(h.ctx, fixwork.KVPRFixOwner(pr.ID), owner)
	path := h.layout.FactoryDB()
	registrytest.Seed(t, path)
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO pr_work (repo, number, phase, phase_at, head, cycle, cap, fix_off, created_at, updated_at)
  VALUES ('talkable/talkable', 7, 'held', '2026-10-05T07:10:00Z', ?, 2, 5, '', '2026-10-05T07:08:00Z', '2026-10-05T07:10:00Z')`, statusHead); err != nil {
		t.Fatal(err)
	}
	reports := t.TempDir()
	if err := os.WriteFile(filepath.Join(reports, pipeline.ThreadsFile), []byte(`[{"comment_id": 4100, "location": "app/a.rb:9"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	work := h.layout.FactoryPRWork("talkable/talkable", 7)
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	loop := `{"work": 1, "by": "autofix", "ended": "needs_you", "report": "` + filepath.Join(reports, "fx-fixer.md") + `",
  "needs_you": ["4100 P2 app/a.rb:9: not fixed. The author's call: (a) keep the rename, or (b) drop it?"]}`
	if err := os.WriteFile(filepath.Join(work, "loop.json"), []byte(loop), 0o600); err != nil {
		t.Fatal(err)
	}
	h.advance(2 * time.Minute)
	h.tick()
	const held = "**Merge:** not yet. Nobody works on it: the fix loop waits for the author's decision on " +
		"[1 finding](https://github.com/talkable/talkable/pull/7#discussion_r4100), a reviewer asked for changes. 5 optional left."
	c := h.statusComment(7)
	if got := mergeLineOf(t, c); got != held {
		t.Fatalf("held loop: %q\nwant: %q", got, held)
	}
	if strings.Contains(c.body, "keep the rename") {
		t.Fatalf("the comment carries the fixer's words:\n%s", c.body)
	}
}

// A colleague's PR gets no merge line: its status comment reads as it did,
// and nothing is recorded for a line.
func TestAColleaguesPRGetsNoMergeLine(t *testing.T) {
	h := mergeLineHarness(t)
	spec := mergeOwn(statusHead)
	spec.author = "alice"
	pr := h.mergeReviewed(spec, mergeResultOptional)
	c := h.statusComment(7)
	if got := mergeLineOf(t, c); got != "" {
		t.Fatalf("a colleague's PR carries the merge line %q", got)
	}
	h.wantStatus(c, "Review of `a1b2c3d` posted "+utcClock(*pr.ReviewedAt)+": No blocking problems, 2 optional. "+reviewURL(7, *pr.LastReviewID))
	if line, ok := kvValue(h, kvPRMergeLine(pr.ID)); ok {
		t.Fatalf("the line %q is recorded for a colleague's PR", line)
	}
}

// The comment's last edit drops the merge line: it answers nothing on a PR
// that is over, and its record goes with it.
func TestTheLastEditDropsTheMergeLine(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	if got := mergeLineOf(t, h.statusComment(7)); got != mergeLineYours {
		t.Fatalf("merge line: %q, want %q", got, mergeLineYours)
	}
	edits := h.statusEdits()
	h.advance(time.Minute)
	h.closeOnGitHub(7, "MERGED", prSpec{n: 1, head: "base1"})
	c := h.statusComment(7)
	if got := h.statusEdits(); got != edits+1 {
		t.Fatalf("%d edits at the merge, want the one that drops the line", got-edits)
	}
	if got := mergeLineOf(t, c); got != "" {
		t.Fatalf("the ended comment still carries the merge line %q:\n%s", got, c.body)
	}
	if line, ok := kvValue(h, kvPRMergeLine(pr.ID)); ok {
		t.Fatalf("the recorded line %q outlives the line", line)
	}
}

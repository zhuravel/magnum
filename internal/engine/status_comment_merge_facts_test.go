package engine

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

const (
	mergeResultProblem = `{"event":"COMMENT","verdict":"non_blocking","findings":{"P2":1,"P3":2}}`
	mergeLeft          = "1 problem to fix. 2 optional left."
	mergeNotLooked     = "**Merge:** not known yet. Nobody works on it: Magnum has not looked at the PR's last activity yet. 2 optional left."
	mergeInLine        = "**Merge:** not yet. The fixer waits in line. 2 optional left."
)

// mergeLineOfPR is GitHub's form of pr's merge line from the facts a tick
// at the clock's time reads: the registry and one read of the factory.
func (h *harness) mergeLineOfPR(pr store.PR) string {
	h.t.Helper()
	h.advance(time.Second) // another tick's time: the factory is read again
	now := h.clock.Now()
	return waits.MergeLineOf(MergeLineFacts(h.ctx, h.st, h.cfg, h.e.mergeLoops(h.ctx, now), "talkable/talkable", pr, now)).Public
}

// mergeLineNow is mergeLineOfPR of PR #7 as the registry holds it.
func (h *harness) mergeLineNow() string {
	h.t.Helper()
	return h.mergeLineOfPR(h.pr(7))
}

// mergeFactory hands PR #7 to the factory: its owner row and a seeded
// factory registry, whose look ran now (mergeLooked), with the factory's
// fixes on ([factory] fix), as a handover needs them.
func (h *harness) mergeFactory(pr store.PR) *sql.DB {
	h.t.Helper()
	h.cfg.Factory.Fix = config.FactoryFixOn
	owner, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: h.clock.Now(), By: "magnum fix --handover"}.Value()
	if err != nil {
		h.t.Fatal(err)
	}
	h.e.setKV(h.ctx, fixwork.KVPRFixOwner(pr.ID), owner)
	path := h.layout.FactoryDB()
	registrytest.Seed(h.t, path)
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = db.Close() })
	h.mergeLooked(h.clock.Now())
	return db
}

// mergeLooked records at as the factory daemon's last look (look.json).
func (h *harness) mergeLooked(at time.Time) {
	h.t.Helper()
	path := h.layout.FactoryLook()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"at":"`+store.FormatTime(at)+`"}`), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// mergeWork is the factory's work on PR #7: its row in phase since at, on
// head, in cycle of limit, with fixOff as its opt-out, and loop as its
// loop.json ("" for none).
func (h *harness) mergeWork(db *sql.DB, phase string, at time.Time, head string, cycle, limit int, fixOff, loop string) {
	h.t.Helper()
	if _, err := db.Exec(`DELETE FROM pr_work WHERE repo = 'talkable/talkable' AND number = 7`); err != nil {
		h.t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO pr_work (repo, number, phase, phase_at, head, cycle, cap, fix_off, created_at, updated_at)
  VALUES ('talkable/talkable', 7, ?, ?, ?, ?, ?, ?, ?, ?)`, phase, store.FormatTime(at), head, cycle, limit, fixOff, store.FormatTime(at),
		store.FormatTime(at)); err != nil {
		h.t.Fatal(err)
	}
	dir := h.layout.FactoryPRWork("talkable/talkable", 7)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	path := filepath.Join(dir, "loop.json")
	if loop == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			h.t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, []byte(loop), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// Under autofix = "open" the look's verdict decides whether a loop is due:
// a review of the head with only optional findings is "yes" only once the
// look counted nothing open on that head, after the review, whatever its
// verdict says. One that starts a loop, or holds work for one, is "not
// yet"; none, one of another head, one from before the review, one that does
// not parse and one that counted nothing yet are "not known yet"; one that
// leaves the PR alone without a count is your call.
func TestADueFixLoopIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Fatalf("without autofix: %q, want %q", got, mergeLineYours)
	}
	h.cfg.Pipeline.Autofix = config.AutofixOpen // no tick runs from here on: the verdicts are the test's
	if got := h.mergeLineNow(); got != mergeNotLooked {
		t.Fatalf("no verdict of the look: %q, want %q", got, mergeNotLooked)
	}
	at := h.clock.Now()
	for _, c := range []struct {
		name string
		v    OpenVerdict
		want string
	}{
		{"work waits for the settle", OpenVerdict{Verdict: OpenWaits, Head: statusHead, At: at, Open: 2}, mergeInLine},
		{"the look starts a loop", OpenVerdict{Verdict: OpenFixing, Head: statusHead, At: at, Open: 2}, mergeInLine},
		{"the look waits with no work, not counted", OpenVerdict{Verdict: OpenWaits, Head: statusHead, At: at}, mergeNotLooked},
		{"the look waits with no work", OpenVerdict{Verdict: OpenWaits, Head: statusHead, At: at, ReadAt: at, Counted: &fixwork.OpenCount{}}, mergeLineYes},
		{"the look needs the author", OpenVerdict{Verdict: OpenNeedsYou, Head: statusHead, At: at, ReadAt: at, Open: 1, Counted: &fixwork.OpenCount{Others: 1}},
			"**Merge:** not yet. Nobody works on it: 1 open item of other reviewers. 2 optional left."},
		{"the look could not read GitHub", OpenVerdict{Verdict: OpenUnknown, Head: statusHead, At: at}, mergeNotLooked},
		{"a verdict of another head", OpenVerdict{Verdict: OpenIdle, Head: statusPush, At: at}, mergeNotLooked},
		{"a verdict from before the review", OpenVerdict{Verdict: OpenIdle, Head: statusHead, At: pr.ReviewedAt.Add(-time.Minute)}, mergeNotLooked},
		{"nothing open", OpenVerdict{Verdict: OpenIdle, Head: statusHead, At: at, ReadAt: at, Counted: &fixwork.OpenCount{}}, mergeLineYes},
		{"nothing open, by a build that counts nothing", OpenVerdict{Verdict: OpenIdle, Head: statusHead, At: at}, mergeLineYours},
		{"a PR the look does not cover", OpenVerdict{Verdict: OpenOff, Head: statusHead, At: at, Off: fixwork.OpenOffManual}, mergeLineYours},
	} {
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		h.e.setKV(h.ctx, KVPROpen(pr.ID), string(b))
		if got := h.mergeLineNow(); got != c.want {
			t.Errorf("%s: %q\nwant %q", c.name, got, c.want)
		}
	}
	h.e.setKV(h.ctx, KVPROpen(pr.ID), "{")
	if got := h.mergeLineNow(); got != mergeNotLooked {
		t.Errorf("a verdict that does not parse: %q, want %q", got, mergeNotLooked)
	}
}

// Under autofix = "own" the factory queues a loop on magnum's review of a
// PR it fixes at its next tick: until its work on the PR moves after that
// review the line says that the fixer waits in line, for as long as a start
// can take (mergeOwnStart). Once it moved, once that time is over or with a
// factory that no longer looks, no loop comes by itself, and nobody checks
// the other reviewers' threads: your call, never "yes".
func TestAutofixOwnsLoopAtTheFactoryIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Fatalf("without autofix: %q, want %q", got, mergeLineYours)
	}
	h.cfg.Pipeline.Autofix = config.AutofixOwn
	if got := h.mergeLineNow(); got != mergeInLine {
		t.Errorf("no work of the factory's yet: %q, want %q", got, mergeInLine)
	}
	h.mergeWork(db, "idle", pr.ReviewedAt.Add(-time.Hour), statusHead, 0, 0, "", "")
	if got := h.mergeLineNow(); got != mergeInLine {
		t.Errorf("work that last moved before the review: %q, want %q", got, mergeInLine)
	}
	h.mergeLooked(h.clock.Now().Add(-time.Hour))
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Errorf("a factory that no longer looks: %q, want %q", got, mergeLineYours)
	}
	h.mergeLooked(h.clock.Now())
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 1, 5, "", `{"work": 1, "by": "autofix", "ended": "done"}`)
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Errorf("a loop that ended after the review: %q, want %q", got, mergeLineYours)
	}
	h.mergeWork(db, "idle", pr.ReviewedAt.Add(-time.Hour), statusHead, 0, 0, "", "")
	h.advance(mergeOwnStart)
	h.mergeLooked(h.clock.Now())
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Errorf("no loop came of the review: %q, want %q", got, mergeLineYours)
	}
}

// A review whose verdict is blocking is never "yes", also when it counts
// no finding: the status comment says that it blocks.
func TestABlockingReviewIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	h.mergeReviewed(mergeOwn(statusHead), `{"event":"COMMENT","verdict":"blocking","findings":{"P3":0}}`)
	const want = "**Merge:** not yet. Nobody works on it: Magnum's review of `a1b2c3d` is blocking. No optional left."
	if got := mergeLineOf(t, h.statusComment(7)); got != want {
		t.Fatalf("a blocking review: %q\nwant %q", got, want)
	}
}

// The checks at the head are read whole: a red or running rollup is never
// "CI passed", also where no check is required or the failed one is not; a
// rollup magnum has not read, or cannot read, is not known; a head without
// checks has none to pass, and a required check with no run has not run.
func TestTheMergeLineReadsTheHeadsChecks(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	with := func(state *string, checks ...store.CheckResult) store.PR {
		p := pr
		p.CIState = state
		ci := *pr.CI
		ci.State, ci.Checks, ci.Complete = deref(state), checks, true
		p.CI = &ci
		return p
	}
	lint := func(state string) store.CheckResult {
		return store.CheckResult{Name: "lint", State: state, Workflow: "CI"}
	}
	const missing = "**Merge:** not yet. Nobody works on it: CI has not run at `a1b2c3d`. 2 optional left."
	if got := h.mergeLineOfPR(with(new("SUCCESS"), lint(store.CheckPassed))); got != missing {
		t.Errorf("the required check has no run at the head: %q\nwant %q", got, missing)
	}
	if err := h.st.SetGitHubRequiredChecks(h.ctx, "talkable/talkable", store.GitHubRequiredChecks{Branch: "main", Known: true, AppsRead: true}); err != nil {
		t.Fatal(err)
	}
	const unread = "**Merge:** not known yet. Nobody works on it: Magnum has not read the checks of `a1b2c3d`. 2 optional left."
	for _, c := range []struct {
		name string
		pr   store.PR
		want string
	}{
		{"a red rollup with no required check", with(new("FAILURE"), lint(store.CheckFailed)),
			"**Merge:** not yet. Nobody works on it: CI failed at `a1b2c3d`. 2 optional left."},
		{"a running rollup with no required check", with(new("PENDING"), lint(store.CheckPending)),
			"**Merge:** not yet. Nobody works on it: CI runs at `a1b2c3d`. 2 optional left."},
		{"a rollup magnum has not read", with(nil), unread},
		{"a rollup magnum cannot read", with(new("STALE"), lint(store.CheckPassed)), unread},
		{"a head without checks", with(new("")),
			"**Merge:** the author's call. Magnum's review has no open problem, no checks to pass, approved. Threads of other reviewers were not checked. 2 optional left."},
		{"a green rollup", with(new("SUCCESS"), lint(store.CheckPassed)), mergeLineYours},
	} {
		if got := h.mergeLineOfPR(c.pr); got != c.want {
			t.Errorf("%s: %q\nwant %q", c.name, got, c.want)
		}
	}
}

// A review gate magnum has not read is not "no review required": the line
// is not known yet.
func TestAnUnreadReviewGateIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	pr.ReviewGate = nil
	got := h.mergeLineOfPR(pr)
	if !strings.HasPrefix(got, "**Merge:** not known yet. Nobody works on it: ") || !strings.Contains(got, "Magnum has not read GitHub's review decision yet") {
		t.Fatalf("an unread review gate: %q", got)
	}
}

// The line follows the head where magnum's own lines have nothing new to
// say: a push that leaves the PR out of review (a skip label) turns the
// line of the reviewed head into one that says magnum has not reviewed the
// new one, in one edit that changes the line alone, and it stays so.
func TestTheMergeLineFollowsAHeadMagnumDoesNotReview(t *testing.T) {
	h := mergeLineHarness(t)
	h.cfg.Watches[0].SkipLabels = []string{"wip"}
	h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	c := h.statusComment(7)
	if got := mergeLineOf(t, c); got != mergeLineYours {
		t.Fatalf("merge line: %q, want %q", got, mergeLineYours)
	}
	edits := h.statusEdits()
	pushed := mergeOwn(statusPush)
	pushed.labels = []string{"wip"}
	h.open(prSpec{n: 1, head: "base1"}, pushed)
	h.advance(7 * time.Minute)
	h.tick()
	h.wantState(7, store.PRIneligible)
	after := h.statusComment(7)
	line := mergeLineOf(t, after)
	if !strings.HasPrefix(line, "**Merge:** the author's call. Magnum has not reviewed `b2c3d4e`, ") || h.statusEdits() != edits+1 {
		t.Fatalf("after the push: %q with %d edits, want your call at the new head with one", line, h.statusEdits()-edits)
	}
	if rest := strings.Replace(after.body, line, mergeLineYours, 1); rest != c.body {
		t.Fatalf("the edit changed more than the line:\n%s\nwas:\n%s", after.body, c.body)
	}
	for range 3 {
		h.advance(7 * time.Minute)
		h.tick()
	}
	if got := h.statusComment(7); got.body != after.body || h.statusEdits() != edits+1 {
		t.Fatalf("%d more edits of an unchanged line:\n%s", h.statusEdits()-edits-1, got.body)
	}
}

// A dry run a person asked for says nothing on GitHub: while its round is
// asked for or runs (the PR forced, store.KVPRDryRun), the comment's merge
// line stays as it stands, although the PR's state reads "Magnum reviews".
// Without the dry run's marker the same round edits the comment.
func TestADryRunLeavesTheMergeLine(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	c := h.statusComment(7)
	if got := mergeLineOf(t, c); got != mergeLineYours {
		t.Fatalf("merge line: %q, want %q", got, mergeLineYours)
	}
	edits := h.statusEdits()
	repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	dry := pr
	dry.Forced, dry.State = true, store.PRReviewing
	h.e.setKV(h.ctx, store.KVPRDryRun(pr.ID), store.PRReviewed)
	h.advance(7 * time.Minute)
	if h.e.writeStatus(h.ctx, repo, dry, statusReads{}, h.clock.Now()) || h.statusEdits() != edits {
		t.Fatalf("a dry run's round edited the comment (%d edits):\n%s", h.statusEdits()-edits, h.statusComment(7).body)
	}
	if got := h.statusComment(7); got.body != c.body {
		t.Fatalf("the comment changed under a dry run:\n%s", got.body)
	}
	h.e.delKV(h.ctx, store.KVPRDryRun(pr.ID))
	if !h.e.writeStatus(h.ctx, repo, dry, statusReads{}, h.clock.Now()) || h.statusEdits() != edits+1 {
		t.Fatalf("the same round without the dry run: %d edits, want one", h.statusEdits()-edits)
	}
	if got := mergeLineOf(t, h.statusComment(7)); got != "**Merge:** not yet. Magnum reviews `a1b2c3d` now." {
		t.Fatalf("a round that posts: %q", got)
	}
}

// Magnum's own fix loop reads in its true words from its rows: the fixer
// at work, its push under review, a next cycle held for a restart, a fix
// held in line, your stop and your opt-out; a row that does not read is not
// known, never "nobody works on it".
func TestMagnumsOwnLoopReadsInItsTrueWords(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultProblem)
	const nobody = "**Merge:** not yet. Nobody works on it: "
	if got := h.mergeLineNow(); got != nobody+mergeLeft {
		t.Fatalf("no loop: %q", got)
	}
	stop, err := json.Marshal(openLedger{Stopped: &fixwork.StopHold{Head: statusHead, At: h.clock.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, key, value, want string
	}{
		{"the fixer at work", KVPRFix(pr.ID), `{"cycle":2,"cap":5,"phase":"fixing","head":"` + statusHead + `"}`,
			"**Merge:** not yet. The fixer works on it now (cycle 2 of 5): " + mergeLeft},
		{"a loop that waits to start", KVPRFix(pr.ID), `{"cycle":1,"cap":5,"phase":"fixing","head":"` + statusHead + `","starting":true}`,
			"**Merge:** not yet. The fixer waits in line: " + mergeLeft},
		{"its push under review", KVPRFix(pr.ID), `{"cycle":2,"cap":5,"phase":"reviewing","head":"` + statusPush + `"}`,
			"**Merge:** not yet. The fixer pushed `b2c3d4e` and Magnum's review of it waits in line (cycle 2 of 5)."},
		{"a next cycle a drain held", KVPRFix(pr.ID), `{"cycle":2,"cap":5,"phase":"reviewing","head":"` + statusHead + `","held":true}`,
			"**Merge:** not yet. The fixer waits for Magnum's restart (cycle 2 of 5): " + mergeLeft},
		{"a row that does not read", KVPRFix(pr.ID), `{"cycle":0}`,
			"**Merge:** not yet. Magnum cannot tell who works on it: the fix loop's record does not read, " + mergeLeft},
		{"a fix held in line", KVPRFixHeld(pr.ID), `{"why":"the GitHub budget"}`, "**Merge:** not yet. The fixer waits in line: " + mergeLeft},
		{"a fix a drain held", KVPRFixHeld(pr.ID), `{}`, "**Merge:** not yet. The fixer waits for Magnum's restart (cycle 1): " + mergeLeft},
		{"your stop", kvPRFixSeen(pr.ID), string(stop), nobody + "the author stopped the fix loop, " + mergeLeft},
		{"your opt-out", KVPRFixOff(pr.ID), `{"since":"2026-10-05T07:00:00Z"}`, nobody + "automatic fixes are off for this PR, " + mergeLeft},
	} {
		h.e.setKV(h.ctx, c.key, c.value)
		if got := h.mergeLineNow(); got != c.want {
			t.Errorf("%s: %q\nwant %q", c.name, got, c.want)
		}
		h.e.delKV(h.ctx, c.key)
	}
}

// A loop row that does not read is never "yes": with nothing else open the
// line is not known yet and says why.
func TestAnUnreadLoopRowIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	h.e.setKV(h.ctx, KVPRFix(pr.ID), `{"cycle":0}`)
	const want = "**Merge:** not yet. Magnum cannot tell who works on it: the fix loop's record does not read. 2 optional left."
	if got := h.mergeLineNow(); got != want {
		t.Fatalf("a loop row that does not read: %q\nwant %q", got, want)
	}
}

// A PR the factory fixes is never "yes" from a read that left the factory
// out: magnum's own rows of it are from before the handover, so a caller
// that read no factory gets facts that are not current.
func TestAFactorysPRReadWithoutTheFactoryIsNeverYes(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	h.mergeFactory(pr)
	f := MergeLineFacts(h.ctx, h.st, h.cfg, nil, "talkable/talkable", h.pr(7), h.clock.Now())
	const want = "**Merge:** not known yet. Magnum's facts of this PR are not current."
	if got := waits.MergeLineOf(f).Public; f.Fresh || got != want {
		t.Fatalf("read without the factory: fresh %v, %q\nwant %q", f.Fresh, got, want)
	}
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Fatalf("read with the factory, which has no work of the PR: %q\nwant %q", got, mergeLineYours)
	}
}

// The end of magnum's own loop reads by what it ended on, from the words
// the engine itself stores with the attention: its cap with the cycles it
// ran, an error, or the author's calls.
func TestMagnumsOwnLoopEndSaysItsTrueWords(t *testing.T) {
	for _, c := range []struct {
		msg    string
		want   waits.MergeFixState
		cycles int
	}{
		{"2 fix cycles (11 on this PR), 3 findings left: 1 new, 0 missed earlier, 2 fallout of the fixes: /r/claude-fix.md", waits.MergeFixCapped, 2},
		{"1 fix cycle, 1 finding left: /r/claude-fix.md", waits.MergeFixCapped, 1},
		{"fix: 5 fix cycles, 2 findings left: /r/claude-fix.md", waits.MergeFixCapped, 5},
		{"fix run failed: the fixer's push failed: /r/claude-fix.md", waits.MergeFixFailed, 0},
		{"fix loop ended: the re-review did not post (error)", waits.MergeFixFailed, 0},
		{"fix loop ended: cycle 3 did not start: no free slot", waits.MergeFixFailed, 0},
		{"fix: 1 finding needs your call: /r/claude-fix.md", waits.MergeFixHeld, 0},
		{attention.MergeReadyText("claude-fix merged master at c0c0c0c and resolved 5 conflicts."), waits.MergeFixHeld, 0},
		{attention.LookRaiseText(2, []string{"https://github.com/talkable/talkable/pull/7#discussion_r1"}), waits.MergeFixHeld, 0},
	} {
		if got, n := magnumFixEnd(c.msg); got != c.want || n != c.cycles {
			t.Errorf("%q ended %s after %d cycles, want %s after %d", c.msg, got, n, c.want, c.cycles)
		}
	}

	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultProblem)
	park := func(msg string) string {
		t.Helper()
		if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE prs SET state = ?, last_error = ? WHERE id = ?`, store.PRNeedsAttention, msg, pr.ID); err != nil {
			t.Fatal(err)
		}
		h.e.setKV(h.ctx, KVPRAttention(pr.ID), attention.KindFix)
		return h.mergeLineNow()
	}
	const nobody = "**Merge:** not yet. Nobody works on it: "
	if got, want := park("5 fix cycles, 1 finding left: /r/claude-fix.md"), nobody+"the fix loop stopped at its limit of 5 cycles, "+mergeLeft; got != want {
		t.Errorf("a loop at its cap: %q\nwant %q", got, want)
	}
	if got, want := park("fix run failed: the fixer's push failed: /r/claude-fix.md"), nobody+"the fix loop stopped on an error, "+mergeLeft; got != want {
		t.Errorf("a loop that failed: %q\nwant %q", got, want)
	}
	if got, want := park("fix: 1 finding needs your call: /r/claude-fix.md"), nobody+"the fix loop waits for the author's decision, "+mergeLeft; got != want {
		t.Errorf("a loop held for a call: %q\nwant %q", got, want)
	}
}

// The factory's loop reads in its true words in each of its states, and a
// review magnum posted at the head its fixer pushed wins over a record
// that still waits for it. Once the factory no longer looks, a record that
// says its fixer works, waits or pushed is not known; one that says the
// loop stopped still is true.
func TestTheFactorysLoopReadsInItsTrueWords(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultProblem)
	db := h.mergeFactory(pr)
	const (
		nobody  = "**Merge:** not yet. Nobody works on it: "
		works   = "**Merge:** not yet. The fixer works on it now (cycle 2 of 5): " + mergeLeft
		inLine  = "**Merge:** not yet. The fixer waits in line: " + mergeLeft
		unknown = "**Merge:** not yet. Magnum cannot tell who works on it: " + mergeLeft
		off     = `{"since":"2026-10-05T07:00:00Z","by":"magnum fix --off"}`
	)
	cases := []struct {
		name, phase, head  string
		cycle              int
		fixOff, loop, want string
		stale              string // the line once the factory no longer looks; "" = the same
	}{
		{"no loop", "idle", statusHead, 0, "", "", nobody + mergeLeft, ""},
		{"a first cycle in line", "queued", statusHead, 1, "", "", inLine, unknown},
		{"the fixer at work", "fixing", statusHead, 2, "", "", works, unknown},
		{"its local review", "local_review", statusHead, 2, "", "", works, unknown},
		{"its push", "pushing", statusHead, 2, "", "", works, unknown},
		{"a push magnum has not reviewed", "reviewing", statusPush, 2, "", "",
			"**Merge:** not yet. The fixer pushed `b2c3d4e` and Magnum's review of it waits in line (cycle 2 of 5).", unknown},
		{"a push whose review is posted", "reviewing", statusHead, 2, "", "", inLine, unknown},
		{"a last cycle's push whose review is posted", "reviewing", statusHead, 5, "", "", nobody + mergeLeft, ""},
		{"a next cycle in line", "queued", statusHead, 3, "", "", inLine, unknown},
		{"held at its cap", "held", statusHead, 5, "", `{"ended": "capped"}`, nobody + "the fix loop stopped at its limit of 5 cycles, " + mergeLeft, ""},
		{"held on an error", "held", statusHead, 2, "", `{"ended": "failed"}`, nobody + "the fix loop stopped on an error, " + mergeLeft, ""},
		{"held for you", "held", statusHead, 2, "", `{"ended": "needs_you"}`, nobody + "the fix loop waits for the author's decision, " + mergeLeft, ""},
		{"stopped by you", "idle", statusHead, 2, "", `{"ended": "stopped"}`, nobody + "the author stopped the fix loop, " + mergeLeft, ""},
		{"fixes off", "idle", statusHead, 0, off, "", nobody + "automatic fixes are off for this PR, " + mergeLeft, ""},
	}
	for _, c := range cases {
		h.mergeWork(db, c.phase, h.clock.Now(), c.head, c.cycle, 5, c.fixOff, c.loop)
		h.mergeLooked(h.clock.Now())
		if got := h.mergeLineNow(); got != c.want {
			t.Errorf("%s: %q\nwant %q", c.name, got, c.want)
		}
		h.mergeLooked(h.clock.Now().Add(-time.Hour))
		if got, want := h.mergeLineNow(), cmp.Or(c.stale, c.want); got != want {
			t.Errorf("%s, with a factory that no longer looks: %q\nwant %q", c.name, got, want)
		}
	}
}

// The staging deploy a PR owes before its merge comes from the registry:
// none where the repository has no staging env, and a migration no env
// holds says that the deploy comes first.
func TestTheMergeLineSaysTheStagingDeployFirst(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, statusOn, withMergeReads(m), withStagings(&fakeStaging{}), func(h *harness) {
		h.gh.defaultFiles = []string{"app/models/metric.rb", "db/migrate/20261105011921_add_metric_indexes.rb"}
	})
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	now := h.clock.Now()
	if got := mergeLineStaging(h.ctx, h.st, nil, "talkable/talkable", pr, now); got != waits.MergeStagingNone {
		t.Errorf("a repository without staging envs: %q, want none", got)
	}
	h.stagingTick()
	h.e.stagingWG.Wait() // the next tick writes the record only once this Refresh returned
	h.stagingTick()
	const first = "**Merge:** not yet. Nobody works on it: a staging deploy comes before the merge. 2 optional left."
	if got := h.mergeLineNow(); got != first {
		t.Errorf("a migration no staging env holds: %q\nwant %q", got, first)
	}
}

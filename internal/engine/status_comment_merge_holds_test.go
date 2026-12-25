package engine

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/waits"
)

const (
	mergeNobody      = "**Merge:** not yet. Nobody works on it: "
	mergeCallThread  = "https://github.com/talkable/talkable/pull/7#discussion_r4100"
	mergeStagingAsks = "**Merge:** not known yet. Nobody works on it: Magnum cannot tell whether the PR needs a staging deploy first. 2 optional left."
)

// mergeFile writes text as name in the folder of the factory's work on PR
// #7; "" removes it.
func (h *harness) mergeFile(name, text string) {
	h.t.Helper()
	dir := h.layout.FactoryPRWork("talkable/talkable", 7)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if text == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			h.t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// mergeVerdict writes v as the factory's verdict of PR #7 (open.json).
func (h *harness) mergeVerdict(v OpenVerdict) {
	h.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		h.t.Fatal(err)
	}
	h.mergeFile("open.json", string(b))
}

// mergeLedger sets the open ledger of the factory's work on PR #7.
func (h *harness) mergeLedger(db *sql.DB, ledger string) {
	h.t.Helper()
	if _, err := db.Exec(`UPDATE pr_work SET ledger_json = ? WHERE repo = 'talkable/talkable' AND number = 7`, ledger); err != nil {
		h.t.Fatal(err)
	}
}

// mergePause pauses the factory (pause.json) or, for false, ends its pause.
func (h *harness) mergePause(paused bool) {
	h.t.Helper()
	path := h.layout.FactoryPause()
	if !paused {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			h.t.Fatal(err)
		}
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"generation":1,"since":"`+store.FormatTime(h.clock.Now())+`"}`+"\n"), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// mergeCalls writes a fixer's report folder whose threads file names the
// comments ids, and returns a held loop's record (loop.json) with entries
// as the calls its fixer left.
func (h *harness) mergeCalls(ids []int, entries ...string) string {
	h.t.Helper()
	reports := h.t.TempDir()
	threads := make([]string, len(ids))
	for i, id := range ids {
		threads[i] = fmt.Sprintf(`{"comment_id": %d, "location": "app/a.rb:%d"}`, id, i+1)
	}
	if err := os.WriteFile(filepath.Join(reports, pipeline.ThreadsFile), []byte("["+strings.Join(threads, ",")+"]"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	quoted := make([]string, len(entries))
	for i, e := range entries {
		quoted[i] = strconv.Quote(e)
	}
	return `{"work": 1, "by": "autofix", "ended": "needs_you", "report": "` + filepath.Join(reports, "fx-fixer.md") + `",
  "needs_you": [` + strings.Join(quoted, ",") + `]}`
}

// A loop that stopped is no fixer in line (the live case: autofix = "open"
// on a PR the factory fixes). Whatever stopped it (the author's decision,
// the author's stop, fixes off, its cap, a pause, the day's loops used up),
// nobody works on the PR, the line says why in the loop's own words while a
// problem is left, and with only optional items left it is "yes". No clock
// moves it: it reads the same a day later. A person's item beside the
// day's cap is named.
func TestAStoppedLoopIsNoFixerInLine(t *testing.T) {
	storetest.Parallel(t)
	const (
		off    = `{"since":"2026-10-05T07:00:00Z","by":"magnum fix --off"}`
		inLine = "**Merge:** not yet. The fixer waits in line: "
	)
	for _, left := range []struct {
		name, result, priority string
	}{{"only optional items left", mergeResultOptional, "P3"}, {"a P2 left", mergeResultProblem, "P2"}} {
		t.Run(left.name, func(t *testing.T) {
			h := mergeLineHarness(t)
			pr := h.mergeReviewed(mergeOwn(statusHead), left.result)
			db := h.mergeFactory(pr)
			h.cfg.Pipeline.Autofix = config.AutofixOpen
			at := h.clock.Now()
			held := h.mergeCalls([]int{4100}, "4100 "+left.priority+" app/a.rb:1: not fixed. The author's call: (a) keep the rename, or (b) drop it?")
			stop := fixwork.StopHold{Head: statusHead, At: at}
			ledger, err := json.Marshal(map[string]any{"stopped": stop})
			if err != nil {
				t.Fatal(err)
			}
			needsYou := OpenVerdict{Verdict: OpenNeedsYou, Why: fixwork.AttentionWhy(attention.KindFix), Head: statusHead, At: at, Open: 1}
			waitsFor := func(why string) OpenVerdict {
				return OpenVerdict{Verdict: OpenWaits, Why: why, Head: statusHead, At: at, Open: 1}
			}
			noFixer, ok := ParseOpenVerdict(`{"verdict":"waits","why":"this watch has no fixer role","open":1,"no_fixer":true,"head":"` + statusHead +
				`","at":"` + store.FormatTime(at) + `","until":"` + store.FormatTime(at.Add(5*time.Minute)) + `"}`)
			if !ok {
				t.Fatal("the verdict of a start refused for want of a fixer does not parse")
			}
			loopsUsed := OpenVerdict{Verdict: OpenNeedsYou, Why: "3 loops today: f starts another", Head: statusHead, At: at, Open: 1,
				Needs: []fixwork.OpenNeed{{Kind: "loop", Reason: fixwork.ReasonLoopsUsed, URL: pr.URL}}}
			for _, c := range []struct {
				name, phase          string
				cycle                int
				fixOff, loop, ledger string
				paused               bool
				verdict              OpenVerdict
				want                 string // with a P2 left; one that says who works is the same with P3s alone, without the problem
			}{
				{"needs you", "held", 2, "", held, "", false, needsYou,
					mergeNobody + "the fix loop waits for the author's decision on [1 finding](" + mergeCallThread + "). 2 optional left."},
				{"aborted", "idle", 2, "", `{"ended": "stopped"}`, string(ledger), false, waitsFor(stop.Words()),
					mergeNobody + "the author stopped the fix loop, " + mergeLeft},
				{"aborted, by the verdict's words alone", "idle", 2, "", `{"ended": "stopped"}`, "", false, waitsFor(stop.Words()),
					mergeNobody + "the author stopped the fix loop, " + mergeLeft},
				{"off", "idle", 0, off, "", "", false, OpenVerdict{Verdict: OpenOff, Why: "fix is off", Off: fixwork.OpenOffFixOff, Head: statusHead, At: at},
					mergeNobody + "automatic fixes are off for this PR, " + mergeLeft},
				{"cap reached", "held", 5, "", `{"ended": "capped"}`, "", false, needsYou,
					mergeNobody + "the fix loop stopped at its limit of 5 cycles, " + mergeLeft},
				{"paused", "idle", 0, "", "", "", true, waitsFor("paused by you: 1 finding waits for `magnum resume`"),
					mergeNobody + "automatic fixes are paused, " + mergeLeft},
				{"paused with a fix in line", "queued", 1, "", "", "", true, waitsFor(fixwork.QueuedFixWords + "when the factory's pause ends"),
					inLine + mergeLeft},
				{"paused with a fix you asked for", "queued", 1, "", `{"by": "magnum fix"}`, "", true,
					OpenVerdict{Verdict: OpenFixing, Why: "the fix loop runs", Head: statusHead, At: at}, inLine + mergeLeft},
				{"paused with a loop that starts", "fixing", 1, "", `{"by": "magnum fix", "unstarted": true}`, "", true,
					OpenVerdict{Verdict: OpenFixing, Why: "the fix loop runs", Head: statusHead, At: at}, inLine + mergeLeft},
				{"no end named, after a stop that ended", "idle", 2, "", `{"ended": "stopped"}`, "", false,
					waitsFor("the PR changed during the look; the next look decides on it"), inLine + mergeLeft},
				{"no fixer until you move", "idle", 0, "", "", "", false, noFixer,
					mergeNobody + "no fixer can work on this PR, " + mergeLeft},
				{"the day's loops used up", "idle", 2, "", `{"ended": "done"}`, "", false, loopsUsed,
					mergeNobody + "automatic fixes reached their daily limit of loops, " + mergeLeft},
			} {
				h.mergeWork(db, c.phase, at, statusHead, c.cycle, 5, c.fixOff, c.loop)
				h.mergeLedger(db, c.ledger)
				h.mergePause(c.paused)
				counted := &fixwork.OpenCount{}
				if left.priority == "P2" {
					counted.Magnum = 1
				}
				c.verdict.Counted = counted
				h.mergeVerdict(c.verdict)
				h.mergeLooked(h.clock.Now())
				want := c.want
				switch {
				case left.priority == "P3" && strings.HasPrefix(want, inLine):
					want = mergeInLine
				case left.priority == "P3":
					want = mergeLineYes
				}
				if got := h.mergeLineNow(); got != want {
					t.Errorf("%s: %q\nwant %q", c.name, got, want)
				}
			}
			// The author's stop a day later: the same line, with no fixer in it.
			h.mergePause(false)
			h.mergeWork(db, "idle", at, statusHead, 2, 5, "", `{"ended": "stopped"}`)
			h.mergeLedger(db, string(ledger))
			h.mergeVerdict(waitsFor(stop.Words()))
			h.mergeLooked(h.clock.Now())
			first := h.mergeLineNow()
			if strings.Contains(first, "fixer") {
				t.Errorf("the line of a stopped loop names a fixer: %q", first)
			}
			h.advance(24 * time.Hour)
			h.mergeLooked(h.clock.Now())
			if got := h.mergeLineNow(); got != first {
				t.Errorf("the stopped loop a day later: %q\nwas %q", got, first)
			}
			f := MergeLineFacts(h.ctx, h.st, h.cfg, h.e.mergeLoops(h.ctx, h.clock.Now()), "talkable/talkable", h.pr(7), h.clock.Now())
			if f.Due || f.Fix.State != waits.MergeFixStopped {
				t.Errorf("the author's stop reads as a loop due: %v, with the loop %q, want none with stopped", f.Due, f.Fix.State)
			}
			// A person's item beside the day's cap is named, whatever is left of
			// magnum's review.
			h.mergeWork(db, "idle", at, statusHead, 2, 5, "", `{"ended": "done"}`)
			h.mergeLedger(db, "")
			beside := loopsUsed
			beside.Why, beside.Needs = "1 item needs you: 1 thread of a person", []fixwork.OpenNeed{{Kind: "thread", URL: pr.URL + "#discussion_r9"}}
			beside.Counted = &fixwork.OpenCount{Others: 1, URL: pr.URL + "#discussion_r9"}
			h.mergeVerdict(beside)
			if got := h.mergeLineNow(); !strings.HasPrefix(got, mergeNobody) || !strings.Contains(got, "[1 open item of other reviewers]("+pr.URL+"#discussion_r9)") {
				t.Errorf("a person's item beside the day's cap: %q, want it named with its link", got)
			}
			// Once the stop holds no more (magnum reviewed the PR again) and the
			// look starts a loop, the fixer is in line and the stop is not said.
			h.mergeLedger(db, "")
			h.mergeVerdict(OpenVerdict{Verdict: OpenFixing, Why: "starts a fix loop on 1 finding", Head: statusHead, At: h.clock.Now(), Open: 1})
			got := h.mergeLineNow()
			if !strings.HasPrefix(got, "**Merge:** not yet. The fixer waits in line") || strings.Contains(got, "stopped") {
				t.Errorf("a loop due after the stop ended: %q", got)
			}
			// So is a look that waits until a time it names (the settle, a start's
			// backoff): a loop comes by itself then, whatever the record's end says.
			settling := waitsFor("settling: 1 finding waits until 10:10")
			settling.At, settling.Until = h.clock.Now(), h.clock.Now().Add(5*time.Minute)
			h.mergeVerdict(settling)
			if got := h.mergeLineNow(); !strings.HasPrefix(got, "**Merge:** not yet. The fixer waits in line") || strings.Contains(got, "stopped") {
				t.Errorf("a look that settles after the stop ended: %q", got)
			}
		})
	}
}

// The same holds for magnum's own loop under autofix = "open": your stop
// (its ledger's hold), a pause of magnum's and a loop that ended at its
// cap are no fixer in line, and only what is left to fix decides.
func TestMagnumsOwnStoppedLoopIsNoFixerInLine(t *testing.T) {
	storetest.Parallel(t)
	for _, left := range []struct {
		name, result string
		p2           bool
	}{{"only optional items left", mergeResultOptional, false}, {"a P2 left", mergeResultProblem, true}} {
		t.Run(left.name, func(t *testing.T) {
			h := mergeLineHarness(t)
			pr := h.mergeReviewed(mergeOwn(statusHead), left.result)
			h.cfg.Pipeline.Autofix = config.AutofixOpen
			at := h.clock.Now()
			verdict := func(v OpenVerdict) {
				t.Helper()
				v.Head, v.At, v.Counted = statusHead, at, &fixwork.OpenCount{}
				if left.p2 {
					v.Counted.Magnum = 1
				}
				b, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				h.e.setKV(h.ctx, KVPROpen(pr.ID), string(b))
			}
			check := func(name, why string) {
				t.Helper()
				want := mergeNobody + why + ", " + mergeLeft
				if !left.p2 {
					want = mergeLineYes
				}
				if got := h.mergeLineNow(); got != want {
					t.Errorf("%s: %q\nwant %q", name, got, want)
				}
			}
			stop := fixwork.StopHold{Head: statusHead, At: at}
			ledger, err := json.Marshal(openLedger{Stopped: &stop})
			if err != nil {
				t.Fatal(err)
			}
			h.e.setKV(h.ctx, kvPRFixSeen(pr.ID), string(ledger))
			verdict(OpenVerdict{Verdict: OpenWaits, Why: stop.Words(), Open: 1})
			check("your stop", "the author stopped the fix loop")
			h.e.delKV(h.ctx, kvPRFixSeen(pr.ID))

			h.e.setKV(h.ctx, store.KVDaemonPaused, "1")
			verdict(OpenVerdict{Verdict: OpenWaits, Why: "daemon paused: 1 finding waits for `magnum resume`", Open: 1})
			check("a pause of magnum's", "automatic fixes are paused")
			h.e.setKV(h.ctx, KVPRFixHeld(pr.ID), `{"why":"the GitHub budget"}`)
			want := "**Merge:** not yet. The fixer waits in line: " + mergeLeft
			if !left.p2 {
				want = mergeInLine
			}
			if got := h.mergeLineNow(); got != want {
				t.Errorf("a fix you asked for, held in line under magnum's pause: %q\nwant %q", got, want)
			}
			h.e.delKV(h.ctx, KVPRFixHeld(pr.ID))
			h.e.delKV(h.ctx, store.KVDaemonPaused)

			if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE prs SET state = ?, last_error = ? WHERE id = ?`, store.PRNeedsAttention,
				"5 fix cycles, 1 finding left: /r/claude-fix.md", pr.ID); err != nil {
				t.Fatal(err)
			}
			h.e.setKV(h.ctx, KVPRAttention(pr.ID), attention.KindFix)
			verdict(OpenVerdict{Verdict: OpenNeedsYou, Why: fixwork.AttentionWhy(attention.KindFix), Open: 1})
			check("a loop at its cap", "the fix loop stopped at its limit of 5 cycles")

			if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE prs SET state = ?, last_error = NULL WHERE id = ?`, store.PRReviewed, pr.ID); err != nil {
				t.Fatal(err)
			}
			h.e.delKV(h.ctx, KVPRAttention(pr.ID))
			verdict(OpenVerdict{Verdict: OpenNeedsYou, Why: "3 loops today: f starts another", Open: 1,
				Needs: []fixwork.OpenNeed{{Kind: "loop", Reason: fixwork.ReasonLoopsUsed, URL: pr.URL}}})
			check("the day's loops used up", "automatic fixes reached their daily limit of loops")
		})
	}
}

// The calls a loop left on optional items are among the optional items,
// never a decision too (the live case: one P2 call and five P3 calls): the
// line counts the P2 as the decision and the five as optional, each once,
// for a loop held with them and for the calls the look's raise names.
func TestAnOptionalCallIsCountedOnce(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), `{"event":"COMMENT","verdict":"non_blocking","findings":{"P2":1,"P3":5}}`)
	db := h.mergeFactory(pr)
	ids := []int{4100}
	entries := []string{"4100 P2 app/a.rb:1: not fixed. The author's call: (a) keep the rename, or (b) drop it?"}
	for i := 1; i <= 5; i++ {
		ids = append(ids, 4100+i)
		entries = append(entries, fmt.Sprintf("%d P3 app/a.rb:%d: not fixed. The author's call: (a) rename, or (b) leave it?", 4100+i, i+1))
	}
	h.mergeWork(db, "held", h.clock.Now(), statusHead, 2, 5, "", h.mergeCalls(ids, entries...))
	const held = mergeNobody + "the fix loop waits for the author's decision on [1 finding](" + mergeCallThread + "). 5 optional left."
	if got := h.mergeLineNow(); got != held {
		t.Errorf("a P2 call and five P3 calls: %q\nwant %q", got, held)
	}
	h.mergeWork(db, "held", h.clock.Now(), statusHead, 2, 5, "", h.mergeCalls(ids[1:], entries[1:]...))
	const optional = mergeNobody + "the fix loop waits for the author's decision, 1 problem to fix. 5 optional left."
	if got := h.mergeLineNow(); got != optional {
		t.Errorf("five P3 calls beside a P2 nobody called: %q\nwant %q", got, optional)
	}
	calls := []fixwork.LookCall{{Thread: 4100, URL: mergeCallThread, Entry: entries[0]},
		{Thread: 4101, URL: "https://github.com/talkable/talkable/pull/7#discussion_r4101", Entry: entries[1]}}
	ledger, err := json.Marshal(map[string]any{"look_calls": calls})
	if err != nil {
		t.Fatal(err)
	}
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 2, 5, "", `{"ended": "done"}`)
	h.mergeLedger(db, string(ledger))
	const raised = mergeNobody + "[1 finding](" + mergeCallThread + ") waits for the author's decision. 5 optional left."
	if got := h.mergeLineNow(); got != raised {
		t.Errorf("the look's raise of a P2 call and a P3 call: %q\nwant %q", got, raised)
	}
}

// Under autofix = "own" magnum's own loop starts at the end of the review's
// round, after the PR's row says reviewed: right after a review with work
// for the fixer the line says that the fixer waits in line, never "yes", and
// once no loop came of it that it is your call. Fixes off, and a pause of
// magnum's, start none.
func TestAutofixOwnWaitsForTheRoundsEndOnlySoLong(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	h.cfg.Pipeline.Autofix = config.AutofixOwn
	if got := h.mergeLineNow(); got != mergeInLine {
		t.Errorf("right after the review: %q\nwant %q", got, mergeInLine)
	}
	for name, key := range map[string]string{"fixes off": KVPRFixOff(pr.ID), "a pause": store.KVDaemonPaused} {
		h.e.setKV(h.ctx, key, "1")
		if got := h.mergeLineNow(); got != mergeLineYours {
			t.Errorf("%s: %q\nwant %q", name, got, mergeLineYours)
		}
		h.e.delKV(h.ctx, key)
	}
	h.advance(mergeOwnStart)
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Errorf("no loop came of the review: %q\nwant %q", got, mergeLineYours)
	}
}

// With the factory's fixes off ([factory] fix) no loop of autofix = "own"
// comes, and a fix in line starts none: nobody works on the PR, and the line
// says why.
func TestTheFactorysFixesOffEndTheWaitInLine(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultProblem)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOwn
	h.mergeWork(db, "idle", pr.ReviewedAt.Add(-time.Hour), statusHead, 2, 5, "", `{"ended": "done"}`)
	if got, want := h.mergeLineNow(), "**Merge:** not yet. The fixer waits in line: "+mergeLeft; got != want {
		t.Errorf("before the factory's next tick: %q\nwant %q", got, want)
	}
	h.cfg.Factory.Fix = config.FactoryFixOff
	if got, want := h.mergeLineNow(), mergeNobody+"automatic fixes are off for this PR, "+mergeLeft; got != want {
		t.Errorf("[factory] fix off: %q\nwant %q", got, want)
	}
	h.mergeWork(db, "queued", h.clock.Now(), statusHead, 1, 5, "", "")
	if got, want := h.mergeLineNow(), mergeNobody+"automatic fixes are off for this PR, "+mergeLeft; got != want {
		t.Errorf("[factory] fix off with a fix in line: %q\nwant %q", got, want)
	}
}

// The factory's silence rewrites no clean line: a silent factory starts no
// fix, so a line whose look counted nothing open at the head, after the
// review, stays "yes" through four silences, with no edit of the comment.
// Silence changes only a line that says the fixer waits in line: with
// nothing but optional items open, no loop comes for them and it is "yes".
func TestAFactorysSilenceLeavesACleanLine(t *testing.T) {
	h := mergeLineHarness(t)
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(pr)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 0, 0, "", "")
	idle := OpenVerdict{Verdict: OpenIdle, Why: "nothing open at a1b2c3d", Head: statusHead, At: h.clock.Now(), ReadAt: h.clock.Now(),
		Counted: &fixwork.OpenCount{}}
	h.mergeVerdict(idle)
	h.advance(7 * time.Minute)
	h.mergeLooked(h.clock.Now())
	h.tick()
	c := h.statusComment(7)
	if got := mergeLineOf(t, c); got != mergeLineYes {
		t.Fatalf("a clean PR the factory looks at: %q\nwant %q", got, mergeLineYes)
	}
	edits := h.statusEdits()
	for i := range 4 {
		h.advance(7 * time.Minute) // the factory's last look is now older than four of its polls
		h.tick()
		if got := h.mergeLineNow(); got != mergeLineYes {
			t.Fatalf("silence %d: %q\nwant %q", i+1, got, mergeLineYes)
		}
		h.mergeLooked(h.clock.Now())
		h.advance(3 * time.Minute)
		h.mergeLooked(h.clock.Now())
		h.tick()
	}
	if got := h.statusComment(7); h.statusEdits() != edits || got.body != c.body {
		t.Fatalf("%d edits of a clean PR's comment over 4 silences, want none:\n%s", h.statusEdits()-edits, got.body)
	}
	due := idle
	due.Verdict, due.Why, due.Open = OpenFixing, "starts a fix loop on 2 findings", 2
	h.mergeVerdict(due)
	h.mergeLooked(h.clock.Now())
	if got := h.mergeLineNow(); got != mergeInLine {
		t.Errorf("a loop the look starts: %q\nwant %q", got, mergeInLine)
	}
	h.mergeLooked(h.clock.Now().Add(-time.Hour))
	if got := h.mergeLineNow(); got != mergeLineYes {
		t.Errorf("a loop the look starts, under silence: %q\nwant %q", got, mergeLineYes)
	}
}

// A file list magnum cannot read whole says nothing of a staging deploy:
// with none, one of another head or one that does not read, the line is
// "not known yet" and says that magnum cannot tell whether the PR needs a
// staging deploy first. One cut at its limit is never whole, so the merge is
// the author's call. A cut list that already
// names a migration no staging holds still says that the deploy comes
// first.
func TestAnUnreadFileListIsNoStagingAnswer(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, statusOn, withMergeReads(m), withStagings(&fakeStaging{}), func(h *harness) {
		h.gh.defaultFiles = []string{"app/models/metric.rb"}
	})
	pr := h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	h.stagingTick()
	h.e.stagingWG.Wait() // the next tick writes the record only once this Refresh returned
	h.stagingTick()
	if got := h.mergeLineNow(); got != mergeLineYours {
		t.Fatalf("a whole list of the head with no migration: %q\nwant %q", got, mergeLineYours)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.st.DB().ExecContext(h.ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE pr_files SET truncated = 1 WHERE pr_id = ?`, pr.ID)
	const cut = mergeCounted + "Threads of other reviewers were not checked. " +
		"Magnum read only a part of the list of its files, which can miss a migration that needs a staging deploy first. 2 optional left."
	if got := h.mergeLineNow(); got != cut {
		t.Errorf("a list cut at its limit: %q\nwant %q", got, cut)
	}
	exec(`UPDATE pr_files SET paths_json = ? WHERE pr_id = ?`, `["db/migrate/20261105011921_add_metric_indexes.rb"]`, pr.ID)
	const first = "**Merge:** not yet. Nobody works on it: a staging deploy comes before the merge. 2 optional left."
	if got := h.mergeLineNow(); got != first {
		t.Errorf("a cut list that names a migration no staging holds: %q\nwant %q", got, first)
	}
	exec(`UPDATE pr_files SET truncated = 0, paths_json = '["app/models/metric.rb"]', head_sha = ? WHERE pr_id = ?`, statusPush, pr.ID)
	if got := h.mergeLineNow(); got != mergeStagingAsks {
		t.Errorf("a list of another head: %q\nwant %q", got, mergeStagingAsks)
	}
	exec(`DELETE FROM pr_files WHERE pr_id = ?`, pr.ID)
	if got := h.mergeLineNow(); got != mergeStagingAsks {
		t.Errorf("no list: %q\nwant %q", got, mergeStagingAsks)
	}
	exec(`ALTER TABLE pr_files RENAME TO pr_files_gone`)
	if got := mergeLineStaging(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(7), h.clock.Now()); got != waits.MergeStagingUnlisted {
		t.Errorf("a list that does not read: %q, want %q", got, waits.MergeStagingUnlisted)
	}
	exec(`ALTER TABLE pr_files_gone RENAME TO pr_files`)
	if got := mergeLineStaging(h.ctx, h.st, nil, "talkable/talkable", h.pr(7), h.clock.Now()); got != waits.MergeStagingNone {
		t.Errorf("a repository without staging envs: %q, want none", got)
	}
}

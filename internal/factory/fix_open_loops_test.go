package factory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The loops the factory's look sees (fix_open_loops.go) and the look's
// own rows: the ports of the engine's tests of the ledger, under their
// names, with the factory's records in place of magnum's events (DECISIONS
// "The factory's open verdict").

// cycleWith records, as the fix lane does at a cycle's start (noteCycle's
// record), a cycle of the shop PR's fixer that fixed magnum's review run
// review at at, its report in a folder of its own beside an external file
// listing threads and remarks (none: no file); it returns the report.
func (r *lookRig) cycleWith(run, review string, at time.Time, x *fixwork.ExternalItems) string {
	r.t.Helper()
	report := filepath.Join(r.t.TempDir(), run, "fix-report.md")
	if x != nil {
		if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
			r.t.Fatal(err)
		}
		if err := fixwork.WriteExternalFile(filepath.Join(filepath.Dir(report), fixwork.ExternalFile), *x); err != nil {
			r.t.Fatal(err)
		}
	}
	path := r.e.cyclesPath(r.w)
	rec, err := readCycles(path)
	if err != nil {
		r.t.Fatal(err)
	}
	rec.Seq++
	rec.Cycles = append(rec.Cycles, lookCycle{Seq: rec.Seq, Run: run, Cycle: 1, Report: report, Review: review, At: at})
	b, err := json.Marshal(rec)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		r.t.Fatal(err)
	}
	return report
}

// fileWith is an external file listing th, unanswered.
func fileWith(threads ...fixwork.ExternalThread) *fixwork.ExternalItems {
	return &fixwork.ExternalItems{Author: "zhuravel", Threads: threads, Conversation: []fixwork.ExternalRemark{}}
}

// fileThread is rev-ann's unanswered thread id as an external file lists it.
func fileThread(id int64) fixwork.ExternalThread {
	return fixwork.ExternalThread{CommentID: id, URL: fmt.Sprintf("%s#discussion_r%d", shopPage, id),
		Comments: []fixwork.ExternalComment{{ID: id, Author: "rev-ann"}}}
}

// pushed records heads as the factory's pushes of the shop PR, at at.
func (r *lookRig) pushed(at time.Time, heads ...string) {
	r.t.Helper()
	var p []fixwork.CIPush
	for _, h := range heads {
		p = append(p, fixwork.CIPush{Head: h, At: at})
	}
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Pushed(p) }); err != nil {
		r.t.Fatal(err)
	}
}

// The look covers only the PRs the factory fixes: a PR whose owner row in
// magnum's registry, read now, names the factory, whose records are
// imported for that flip and that GitHub has open. A PR magnum fixes (its
// row gone back), one handed over but not imported yet (or imported for an
// earlier flip), one whose owner row does not read and a closed one get no
// verdict, and a failed read of one PR leaves the others' looks alone.
func TestTheLookCoversOnlyThePRsTheFactoryFixes(t *testing.T) {
	r := newLookRig(t)
	magnums, notYet, earlier, unread, closed, returning := PRRef{"example/shop", 8}, PRRef{"example/shop", 9}, PRRef{"example/shop", 10},
		PRRef{"example/shop", 11}, PRRef{"example/shop", 12}, PRRef{"example/shop", 13}
	for _, ref := range []PRRef{magnums, earlier, unread, closed, returning} {
		r.handedOver(ref, headB)
	}
	r.fixes.handOver(notYet) // handed over, its work flipped, its records not imported yet
	if w, err := r.reg.EnsurePRWork(r.ctx, notYet.Repo, notYet.Number); err != nil {
		t.Fatal(err)
	} else if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("flipped_at", flipAt) }); err != nil {
		t.Fatal(err)
	}
	r.fixes.mu.Lock()
	r.fixes.looks[notYet] = r.lookPR(notYet, headB)
	r.fixes.owners[returning] = fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt, Flipped: flipAt} // on its way back to magnum
	delete(r.fixes.owners, magnums)
	r.fixes.owners[earlier] = fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flipAt.Add(time.Minute), By: "magnum fix --handover"}
	r.fixes.lookErr[unread] = errors.New(`fix owner "{": unexpected end of JSON input`)
	r.fixes.mu.Unlock()
	r.edit(closed, func(l *FixLook) { l.PR.GHState = store.GHClosed })
	r.cfg.Factory.Fix = config.FactoryFixOff // the import of the earlier flip waits for the key: the look covers what is imported
	r.tick()
	if v, ok := r.verdictOf(shopPR); !ok || v.Verdict != fixwork.OpenIdle {
		t.Errorf("the factory's PR: verdict %+v, %v; want idle", v, ok)
	}
	for name, ref := range map[string]PRRef{"magnum's": magnums, "not imported": notYet, "an earlier flip's": earlier, "an unread owner row": unread,
		"a closed one": closed, "a returning one": returning} {
		if v, ok := r.verdictOf(ref); ok {
			t.Errorf("%s PR #%d has a verdict: %+v", name, ref.Number, v)
		}
	}
}

// With [factory] fix off the look still runs: it reads, decides and writes
// its verdict and its ledger, and queues and starts nothing.
func TestTheLookWritesItsVerdictWithTheKeyOff(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Factory.Fix = config.FactoryFixOff
	r.threads.set(7, r.colleagueThread(4322458360))
	r.tick()
	r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a person")
	if l := r.ledger(); l.Read.At.IsZero() || len(l.Read.Others) != 1 {
		t.Errorf("the ledger's read = %+v, want the look's read written", l.Read)
	}
	r.wantNothingQueued()
}

// A read of the look marks no PR worked (worked_at, which keeps the PR's
// way back to magnum): its read and its base check are the read's, and a
// colleague's thread a fixer resolved with no answer, which waits for you,
// notes no waited reviewer in the factory's ledger (it resolves people's
// reviews: no pushback). A key handed from a cycle of the factory's is a
// memory of its work, and marks it.
func TestAReadOfTheLookMarksNoPRWorked(t *testing.T) {
	r := newLookRig(t)
	resolved := r.colleagueThread(4322458360)
	resolved.Resolved, resolved.ResolvedBy = true, "fixer-app[bot]"
	r.threads.set(7, resolved)
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "1 item needs you")
	l, w := r.ledger(), r.work(r.w.ID)
	if l.Read.At.IsZero() || len(l.Waited) != 0 {
		t.Fatalf("ledger = %+v, want the read and no waited reviewer", l)
	}
	if !w.WorkedAt.IsZero() {
		t.Fatalf("worked_at %s after the look's read alone, want unset: the PR may go back to magnum", w.WorkedAt)
	}
	r.clock.Add(time.Minute)
	r.cycleWith("run-f1", "r-review", r.clock.Now(), fileWith(fileThread(4322458500)))
	r.look()
	if w := r.work(r.w.ID); w.WorkedAt.IsZero() || w.Ledger.Handed["thread:4322458500@4322458500"].IsZero() {
		t.Errorf("worked_at %s, handed %v: a key handed from the factory's cycle marks the PR worked", w.WorkedAt, w.Ledger.Handed)
	}
}

// The look's step changes a clone of the PR work's ledger
// (fixwork.Ledger.Clone, lookOpenPR): lookWrite writes the step's ledger
// only when it differs from the one the look read, and marks the PR worked
// (worked_at) by what grew since. A step that shared the read ledger's maps
// (`lookStep{l: c.in.w.Ledger}`, before T4d.3) changed both sides of that
// compare at once: a key a cycle handed into an existing Handed and a prune
// of Handed were then neither written nor counted as work. Each of the
// first two rows fails with the clone taken out.

// baseChecked is the shop PR's check of headA against master as the look
// leaves it two minutes before now (fix_open_base.go), not due again: a
// row's ledger with it changes only by what the row looks at.
func baseChecked(now time.Time) fixwork.LedgerConflict {
	return fixwork.LedgerConflict{Head: headA, Base: "master", At: now.Add(-2 * time.Minute)}
}

// A key a factory cycle hands into an imported ledger's Handed (a map that
// already holds a key) is written, and marks the PR worked.
func TestACyclesKeyHandedIntoAnImportedLedgerIsWrittenAndMarksThePRWorked(t *testing.T) {
	r := newLookRig(t)
	now := r.clock.Now()
	pr := r.fixes.looks[shopPR].PR
	imported, handed := fixwork.ThreadKey(4322458100, 4322458100), fixwork.ThreadKey(4322458500, 4322458500)
	r.seedLedger(fixwork.Ledger{Since: now.Add(-time.Hour), Handed: map[string]time.Time{imported: now.Add(-time.Minute)},
		Read: fixwork.LedgerRead{Print: openPrint(pr), At: now.Add(-2 * time.Minute), Head: headA}, Conflict: baseChecked(now)})
	r.cycleWith("run-f1", "", now, fileWith(fileThread(4322458500))) // a cycle with no review: its file's key alone is handed
	r.look()
	w := r.work(r.w.ID)
	if w.Ledger.Handed[handed].IsZero() || w.Ledger.Handed[imported].IsZero() {
		t.Errorf("handed %v, want the cycle's key written beside the imported one", w.Ledger.Handed)
	}
	if w.WorkedAt.IsZero() {
		t.Errorf("worked_at unset: the key the factory's cycle handed is a memory of its work")
	}
}

// A prune alone of the ledger's Handed (a key handed before the look's
// last read, which no longer shows it open) is written.
func TestAPruneAloneOfTheHandedKeysIsWritten(t *testing.T) {
	r := newLookRig(t)
	now := r.clock.Now()
	pr := r.fixes.looks[shopPR].PR
	answered := fixwork.ThreadKey(4322458100, 4322458100)
	r.seedLedger(fixwork.Ledger{Since: now.Add(-time.Hour), Handed: map[string]time.Time{answered: now.Add(-10 * time.Minute)},
		Read: fixwork.LedgerRead{Print: openPrint(pr), At: now.Add(-2 * time.Minute), Head: headA}, Conflict: baseChecked(now)})
	r.look()
	if w := r.work(r.w.ID); len(w.Ledger.Handed) != 0 {
		t.Errorf("handed %v after the look pruned it, want the answered key gone", w.Ledger.Handed)
	}
}

// The factory's look writes its ledger as the factory's (factoryLedger) on
// its first step at a PR: the switch (Resolves) set and the waited
// reviewers a ledger of magnum's held dropped, with no seed from a
// hand-off, and that write alone marks no PR worked. The key is off, so
// the item that needs you raises nothing: the switch is the step's one
// change. Mutant: the step on the ledger as read (no factoryLedger).
func TestTheFactorysSwitchAloneIsWrittenAndMarksNoPRWorked(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Factory.Fix = config.FactoryFixOff
	now := r.clock.Now()
	pr := r.fixes.looks[shopPR].PR
	item := fixwork.Item{Key: fixwork.ThreadKey(4322458360, 4322458360), Class: fixwork.ClassPerson, Kind: fixwork.ItemThread,
		URL: shopPage + "#discussion_r4322458360", By: "rev-ann"}
	r.seedLedger(fixwork.Ledger{Since: now.Add(-2 * time.Hour), Handed: map[string]time.Time{item.Key: now.Add(-time.Hour)},
		Waited:   map[string]time.Time{"alice": now.Add(-3 * time.Hour)},
		Read:     fixwork.LedgerRead{Print: openPrint(pr), At: now.Add(-2 * time.Minute), Head: headA, Others: []fixwork.Item{item}},
		Conflict: baseChecked(now)})
	r.look()
	w := r.work(r.w.ID)
	if len(w.Ledger.Waited) != 0 || !w.Ledger.Resolves {
		t.Errorf("waited %v, resolves %v; want the factory's ledger written: no waited reviewer, resolving", w.Ledger.Waited, w.Ledger.Resolves)
	}
	if !w.WorkedAt.IsZero() {
		t.Errorf("worked_at %s: the factory's switch is no memory of its work", w.WorkedAt)
	}
}

// A loop of the factory's is tracked from its own records: the cycle its
// fixer turn ran (cycles.json, which the turn's start writes) and the file
// beside its report, which lists every item, quiet and handed ones
// included; once the loop ended, the keys its fixer had are handed, and
// the review it fixed is one a loop worked on.
func TestAManualFixHandsEveryItemToTheFixer(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.cfg.Pipeline.QuietMarkers = []string{"<!-- review-receipt -->"}
	look := &lookRig{harness: r.harness, fixes: r.fixes, threads: r.threads}
	th := look.colleagueThread(4322458360)
	r.threads.mu.Lock()
	r.threads.threads[7] = []github.Thread{th}
	r.threads.comments[7] = []github.PRComment{{ID: 701, URL: shopPage + "#issuecomment-701", Body: "Done.\n<!-- review-receipt -->",
		CreatedAt: r.clock.Now(), AuthorLogin: "review-tool", AuthorType: "Bot"}}
	r.threads.mu.Unlock()
	r.fixes.mu.Lock()
	r.fixes.looks[shopPR] = look.lookPR(shopPR, headA)
	r.fixes.mu.Unlock()
	w, run := r.unpushedTurn()
	look.w = w
	if x := r.externalOf(w.ID); len(x.Threads) != 1 || len(x.Conversation) != 1 {
		t.Fatalf("external file = %+v, want the thread and the quiet receipt", x)
	}
	rec, err := readCycles(r.e.cyclesPath(w))
	if err != nil || len(rec.Cycles) != 1 || rec.Cycles[0].Run != run || rec.Cycles[0].Review != "r-review" || rec.Cycles[0].Report == "" {
		t.Fatalf("the PR's cycles = %+v (%v), want the turn's run, its report and the review it fixed", rec, err)
	}
	for range 3 {
		r.fixTick() // the turn settles, the loop ends, and the look sees it ended
		if p := r.work(w.ID).Phase; p == registry.PRWorkIdle || p == registry.PRWorkHeld {
			break
		}
	}
	r.e.lookOpen(r.ctx)
	l := r.work(w.ID).Ledger
	for _, key := range []string{"thread:4322458360@4322458360", "remark:701"} {
		if _, ok := l.Handed[key]; !ok {
			t.Errorf("handed = %v, want %s, which the fixer had", l.Handed, key)
		}
	}
	if !slices.Contains(l.Reviews, "review:r-review") {
		t.Errorf("reviews = %v, want the review the loop worked on", l.Reviews)
	}
}

// A cycle whose fixer got no external file (its read failed) hands no
// other reviewer's key: after the loop, a bot's thread the look read
// before is still work, never seen; the review the cycle fixed is one a
// loop worked on.
func TestItemsTheFixerNeverGotAreNotHanded(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, thread(4322458500, "app/b.rb", 3, r.clock.Now().Add(-time.Hour), []string{"review-bot"}, "P1: unsafe call"))
	r.pushedNow()
	r.tick() // the look reads the bot's thread; hands off still
	r.clock.Add(time.Minute)
	r.cycleWith("run-f1", "r-review", r.clock.Now(), nil)
	r.look()
	l := r.ledger()
	if _, ok := l.Handed["thread:4322458500@4322458500"]; ok {
		t.Errorf("handed = %v: the bot's thread the fixer never got is handed", l.Handed)
	}
	if !slices.Contains(l.Reviews, "review:r-review") {
		t.Errorf("reviews = %v, want the review the loop worked on", l.Reviews)
	}
	if v, ok := r.verdictOf(shopPR); ok && v.Verdict == fixwork.OpenIdle {
		t.Errorf("verdict = %+v: the bot's thread is still work", v)
	}
}

// An item that arrived after the look's read but is in the fixer's file is
// handed: the keys come from the file the fixer got.
func TestTheHandedKeysComeFromTheFixersFile(t *testing.T) {
	r := newLookRig(t)
	r.tick() // the look reads: nothing of other reviewers
	r.clock.Add(time.Minute)
	r.cycleWith("run-f1", "r-review", r.clock.Now(), fileWith(fileThread(4322458700)))
	r.look()
	if _, ok := r.ledger().Handed["thread:4322458700@4322458700"]; !ok {
		t.Errorf("handed = %v, want the thread in the fixer's file", r.ledger().Handed)
	}
}

// The look reads the factory's cycles oldest first, so the ledger's bounded
// lists keep the newest: after more pushes than it keeps heads, and more
// cycles than it keeps reviews, the newest head and review are in the
// ledger, the oldest are not; and the cursor reads each cycle once.
func TestTheLookKeepsTheNewestFixerHeadsAndReviews(t *testing.T) {
	r := newLookRig(t)
	r.tick() // the look's first look: its ledger
	r.clock.Add(time.Minute)
	for i := range openReviewsMax + 1 {
		r.cycleWith(fmt.Sprintf("run-%02d", i), fmt.Sprintf("run-old-%02d", i), r.clock.Now(), nil)
	}
	var heads []string
	for i := range openFixerHeadsMax + 2 {
		heads = append(heads, strings.Repeat(fmt.Sprintf("%x", i), 40))
	}
	r.pushed(r.clock.Now(), heads...)
	r.look()
	l := r.ledger()
	newest, oldest := heads[len(heads)-1], heads[0]
	if !slices.Contains(l.FixerHeads, newest) || slices.Contains(l.FixerHeads, oldest) || len(l.FixerHeads) != openFixerHeadsMax {
		t.Errorf("fixer heads = %v, want the newest %d with %s, without %s", l.FixerHeads, openFixerHeadsMax, newest[:7], oldest[:7])
	}
	if last := fmt.Sprintf("review:run-old-%02d", openReviewsMax); !slices.Contains(l.Reviews, last) || slices.Contains(l.Reviews, "review:run-old-00") {
		t.Errorf("reviews = %v, want the newest %d with %s", l.Reviews, openReviewsMax, last)
	}
	if l.Cycles != int64(openReviewsMax+1) {
		t.Errorf("the look's cursor = %d, want the last cycle's %d", l.Cycles, openReviewsMax+1)
	}
	before := r.work(r.w.ID).Updated
	r.clock.Add(time.Minute)
	r.look()
	if after := r.work(r.w.ID); !after.Updated.Equal(before) {
		t.Errorf("the ledger was written again at %s (%+v): a look over the same records changes nothing", after.Updated, after.Ledger.Reviews)
	}
}

// The look tracks a PR's loops from its first look at it when the import
// brought no ledger: a cycle of the factory's that ran before hands
// nothing. The thread its fixer left unanswered is then work again, not a
// leftover that needs you on the first look.
func TestALoopThatEndedBeforeTheLooksFirstLookHandsNothing(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.cycleWith("run-f1", "r-review", r.clock.Now().Add(-time.Minute), fileWith(fileThread(4322458360)))
	r.tick() // the look's first look, which starts a loop on the thread
	if l := r.ledger(); len(l.Handed) > 0 || len(l.Reviews) > 0 || l.Cycles != 1 || l.Since.IsZero() {
		t.Errorf("ledger = %+v: a loop before the first look handed its keys", l)
	}
	r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a person")
	r.e.waitBackground()
	r.tick()
	r.wantAutofixLoop()
}

// The heads the factory pushed are not your pushes: a head in the PR
// work's pushed heads (the fixer's push, or the daemon's merge of the
// parent, which T4c's merges record there) is among the ledger's fixer
// heads, and no hands-off wait follows it. This row stands in for the
// ledger half of the engine's TestADaemonsMergeOfTheParentIsNoPushOfYours.
func TestTheFixersPushIsNotYourPush(t *testing.T) {
	for _, what := range []string{"the fixer's push", "the daemon's merge of the parent"} {
		t.Run(what, func(t *testing.T) {
			r := newLookRig(t)
			r.threads.set(7, r.colleagueThread(4322458360))
			r.pushedNow()
			r.pushed(r.clock.Now(), headA)
			r.tick()
			r.clock.Add(4 * time.Minute) // past the settle, within hands_off_after_push
			r.tick()
			if l := r.ledger(); !slices.Contains(l.FixerHeads, headA) {
				t.Errorf("fixer heads = %v, want %s", l.FixerHeads, headA)
			}
			r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a person")
		})
	}
	r := newLookRig(t) // and a push of yours still waits
	r.threads.set(7, r.colleagueThread(4322458360))
	r.pushedNow()
	r.tick()
	r.clock.Add(4 * time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "you pushed aaaaaaa")
}

// A push the factory made before the look's first look (around a restart,
// or under a watch that was not "open") is still the fixer's: the look
// reads it from the PR work's pushed heads, so no hands-off wait follows.
func TestAPushTheLookNeverSawIsStillTheFixers(t *testing.T) {
	r := newLookRig(t)
	r.pushedNow()
	r.pushed(r.clock.Now().Add(-time.Minute), headA)
	r.cfg.Pipeline.Autofix = config.AutofixNever
	r.tick()
	r.threads.set(7, r.colleagueThread(4322458360))
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.clock.Add(5 * time.Minute) // past the settle, within hands_off_after_push of the push
	r.tick()
	if l := r.ledger(); !slices.Contains(l.FixerHeads, headA) {
		t.Errorf("fixer heads = %v, want %s from the PR work's pushed heads", l.FixerHeads, headA)
	}
	r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a person")
}

// A migration that must go to a staging before the merge keeps the PR idle:
// the look leaves that deploy to the screens (StagingFirst reads it from
// magnum's registry), and its verdict says the merge is yours, with no need.
func TestTheLookLeavesAMigrationsStagingDeployToTheScreens(t *testing.T) {
	r := newLookRig(t)
	r.edit(shopPR, func(l *FixLook) {
		l.PR.ReviewGate = &store.ReviewGate{Decision: "APPROVED"}
		l.Files, l.Listed = store.PRFiles{HeadSHA: headA, Paths: []string{"app/models/metric.rb", "db/sharded_migrate/20261105011921_add_metric_indexes.rb"}},
			true
	})
	r.tick()
	v := r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa · approved, merge is yours")
	if len(v.Needs) != 0 || strings.Contains(v.Why, "staging") {
		t.Errorf("verdict %q needs %+v, want the merge's words and no need", v.Why, v.Needs)
	}
}

// An optional call waits until you take it (the engine's openOptional,
// over the PR work's optional records): a call whose thread your reply
// before it answers nothing waits; one you answered since waits no more;
// once a review of magnum's at the head keeps no earlier P3 open, an
// earlier review's call waits for no one. The look writes no record: the
// engine's look dropped a call so from its row, the factory's leaves the
// loop's record to the fix lane.
func TestAnOptionalCallWaitsUntilYouTakeIt(t *testing.T) {
	at := t0.Add(-time.Hour)
	callAt := at.Add(10 * time.Minute)
	calls := []fixwork.OptionalCall{{Thread: 5000, URL: shopPage + "#discussion_r5000", At: callAt},
		{Thread: 5001, URL: shopPage + "#discussion_r5001", At: callAt}}
	t1 := magnumsThread(5000, "app/m.rb", 9, at, false, "which would you pick?")
	t1.Comments[0].ReviewID = 101
	t2 := magnumsThread(5001, "app/m.rb", 10, callAt, false, "take option B")
	t2.Comments[0].ReviewID = 101
	mine := fixwork.MagnumThreadsOf([]github.Thread{t1, t2}, []string{"talkable[bot]"}, "zhuravel")
	sum := &store.ReviewSummary{RunID: "r1", ReviewID: 101, SHA: headA}
	open, threads := lookOptional(calls, mine, sum)
	if len(open) != 1 || open[0].Thread != 5000 || !threads[5000] || threads[5001] {
		t.Errorf("open calls = %+v (%v), want 5000 alone: your reply before it takes nothing", open, threads)
	}
	later := &store.ReviewSummary{RunID: "r2", ReviewID: 102, SHA: headA, OpenCounts: &[4]int{0, 0, 0, 0}}
	if open, _ := lookOptional(calls, mine, later); len(open) != 0 {
		t.Errorf("open calls after a review that keeps no P3 open = %+v, want none", open)
	}
}

// A failed read of GitHub is tried again 5 minutes later, not at every
// look, and the verdict is unknown meanwhile, never idle.
func TestAFailedReadOfTheLookIsTriedAgainAfterFiveMinutes(t *testing.T) {
	r := newLookRig(t)
	r.threads.mu.Lock()
	r.threads.err = errors.New("HTTP 502")
	r.threads.mu.Unlock()
	r.tick()
	r.wantOpen(fixwork.OpenUnknown, "reading GitHub")
	reads := r.threadReads()
	r.clock.Add(time.Minute)
	r.tick()
	if n := r.threadReads() - reads; n != 0 {
		t.Errorf("the failed read was tried again a minute later (%d reads)", n)
	}
	r.wantOpen(fixwork.OpenUnknown, "reading GitHub")
	r.threads.mu.Lock()
	r.threads.err = nil
	r.threads.mu.Unlock()
	r.clock.Add(5 * time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
}

// The look reads GitHub only where the read can move the verdict
// (readWanted): not while a loop is at work, nor while magnum has not
// reviewed the head.
func TestTheLookReadsNoGitHubWhileTheReadCannotMoveTheVerdict(t *testing.T) {
	r := newLookRig(t)
	r.edit(shopPR, func(l *FixLook) { l.PR.ReviewedSHA = new(headB) })
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "magnum reviews aaaaaaa")
	r.atWork(registry.PRWorkReviewing, r.clock.Now())
	r.edit(shopPR, func(l *FixLook) { l.PR.ReviewedSHA = new(headA) })
	r.look()
	r.wantOpen(fixwork.OpenFixing, "re-review of aaaaaaa")
	if n := r.threadReads(); n != 0 {
		t.Errorf("threads read %d times where the read could not move the verdict", n)
	}
}

// A cycle's keys are handed once: once a whole read no longer shows a
// handed key open (its reviewer resolved it), the ledger drops it, and the
// look's cursor (the ledger's Cycles) never hands it again from the same
// cycle.
func TestACyclesKeysAreHandedOnce(t *testing.T) {
	r := newLookRig(t)
	const key = "thread:4322458700@4322458700"
	r.tick()
	r.clock.Add(time.Minute)
	r.cycleWith("run-f1", "r-review", r.clock.Now(), fileWith(fileThread(4322458700)))
	r.look()
	if _, ok := r.ledger().Handed[key]; !ok {
		t.Fatalf("handed = %v, want the cycle's thread", r.ledger().Handed)
	}
	r.clock.Add(time.Minute)
	r.touch(shopPR) // a whole read that no longer shows the thread
	r.look()
	if _, ok := r.ledger().Handed[key]; ok {
		t.Fatalf("handed = %v after a read without the thread, want it dropped", r.ledger().Handed)
	}
	r.clock.Add(time.Minute)
	r.look()
	if _, ok := r.ledger().Handed[key]; ok {
		t.Errorf("handed = %v: the same cycle handed its key again", r.ledger().Handed)
	}
}

// A record of the PR's cycles that does not read is kept as it is: the
// fix lane writes no fresh one over it (whose sequence would start again
// below the look's cursor), and the look hands nothing from it.
func TestAnUnreadableRecordOfCyclesIsKeptAsItIs(t *testing.T) {
	r := newLookRig(t)
	path := r.e.cyclesPath(r.w)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.e.noteCycle(r.w, &fixRun{pr: FixPR{Review: store.ReviewSummary{RunID: "r-review"}}}, "run-x", false)
	if b, err := os.ReadFile(path); err != nil || string(b) != "{" {
		t.Errorf("the record = %q (%v), want it kept as it was", b, err)
	}
	r.tick()
	if l := r.ledger(); len(l.Handed) > 0 || len(l.Reviews) > 0 {
		t.Errorf("ledger = %+v: an unreadable record handed something", l)
	}
}

// A required check that did not run at the head, in a repository whose
// [[repo]] sets ci_dispatch, needs you while the look would start its
// workflow (T4d.5's start), and waits for the GitHub budget while the
// identity ci_dispatch_as names is below the floor (CILow), as the
// engine's look reads it.
func TestTheLookWaitsForTheBudgetOfTheIdentityThatStartsTheCIWorkflow(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml", CIDispatchAs: "fixer-app",
		RequiredChecks: []string{"Completion"}})
	r.cfg.GitHub.BudgetFloor = 500
	r.edit(shopPR, func(l *FixLook) {
		l.Required = store.RequiredChecks{Checks: []string{"Completion"}, Source: store.RequiredFromConfig}
		l.PR.CIState = new("SUCCESS")
		l.PR.CI = &store.CIStatus{SHA: headA, State: "SUCCESS", Complete: true, ByWorkflowFile: true, Checks: []store.CheckResult{
			{Name: "rspec", Workflow: "CI", WorkflowFile: "ci.yml", State: store.CheckPassed}}}
	})
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "magnum starts ci.yml")
	r.fixes.mu.Lock()
	r.fixes.lows["fixer-app"] = engine.GitHubLow{Remaining: 10, Until: r.clock.Now().Add(time.Hour)}
	r.fixes.mu.Unlock()
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "magnum starts ci.yml once the GitHub budget allows")
}

// A queued fix of the factory's is held, in the words of what it waits for
// (queuedWaitOf): the fix loops at work under [factory] fix_max_active.
func TestAQueuedFixWaitsInTheWordsOfWhatHoldsIt(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Factory.FixMaxActive = 1
	r.atWork(registry.PRWorkQueued, r.clock.Now())
	other := r.handedOver(PRRef{Repo: "example/shop", Number: 8}, headB)
	if err := r.reg.UpdatePRWork(r.ctx, other.ID, nil, registry.PRWorkFixing, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 3)
	}); err != nil {
		t.Fatal(err)
	}
	r.look()
	r.wantOpen(fixwork.OpenWaits, "a fix is queued: it starts when one of 1 fix loops is free (1 of [factory] fix_max_active = 1 are at work)")
}

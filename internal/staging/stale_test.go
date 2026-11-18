package staging

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/gitx"
)

const credit = "app/models/credit.rb"

// The live shape: PR 5 deployed to void over PR 4 through the resolver,
// whose merge holds a guard in neither parent; both land in master with
// another combination, and master merges into void without a conflict, the
// guard kept. Tend finds the record stale and magnum cleans it by itself:
// one commit on the tip, by the bot, naming the merge, the paths and the
// PRs, whose file is master's (no conflict marker), pushed plainly, its CI
// watched and its deployment confirmed, and every step an event by magnum
// that names the cleaned merge and the path. The record closes once the
// guard is gone, and a check after it pushes nothing more.
func TestAStaleResolutionIsCleanedByMagnumItself(t *testing.T) {
	t.Parallel()
	w := newStaleWorld(t, credit)
	w.liveShape()
	before, tip := w.run.pushed(), w.originTip()
	w.check()
	e := w.cleanup(w.c)
	if e.By != ByMagnum || e.Cleans != w.merge || !slices.Equal(e.Paths, []string{credit}) || !slices.Equal(e.PRs, []int{5, 4}) {
		t.Fatalf("the cleanup: %+v, want magnum's, of the resolver's merge and its path, PRs 5 and 4", e)
	}
	e = w.finish(w.c, e.ID)
	if e.State != EffectDone || !strings.HasPrefix(e.Why, "live") || e.CI != "passed" {
		t.Fatalf("the cleanup ended: %+v, want done, live, CI passed", e)
	}
	if got := w.pushedAfter(before); got != 1 {
		t.Errorf("pushes: %d, want 1", got)
	}
	cleaned := w.originTip()
	parents, author, committer, subject := w.commitOf(cleaned)
	if cleaned != e.Merge || !slices.Equal(parents, []string{tip}) {
		t.Errorf("staging-void is %s with parents %v, want the cleanup %s on %s alone", short(cleaned), parents, short(e.Merge), short(tip))
	}
	if bot := botName + " <" + botEmail + ">"; author != bot || committer != bot {
		t.Errorf("author %q, committer %q, want the bot", author, committer)
	}
	if want := "Remove the stale resolution of " + sha7(w.merge) + " on staging-void: " + credit + " (PRs #5, #4)"; subject != want {
		t.Errorf("subject %q, want %q", subject, want)
	}
	if got := w.fileAt(cleaned); got != text(staleMaster) || hasMarkers([]byte(got)) {
		t.Errorf("the cleaned file:\n%s\nwant master's", got)
	}
	if got := gitIn(t, w.r, w.origin, "diff", "--name-only", tip, cleaned); got != credit {
		t.Errorf("the cleanup changes %q, want %s alone", got, credit)
	}
	evs := w.eventsWith("magnum removes the stale resolution of " + sha7(w.merge) + " on staging-void")
	if len(evs) != 1 {
		t.Errorf("the cleanup's first event: %q", w.events)
	}
	w.check()
	if rec := w.record(); rec.State != recClosed {
		t.Errorf("the record after the cleanup: %s %q, want closed", rec.State, rec.Why)
	}
	if len(w.cleanups(w.c)) != 1 || w.pushedAfter(before) != 1 {
		t.Errorf("a check after the cleanup started another or pushed again: %+v", w.cleanups(w.c))
	}
}

// The resolution is still right while PR 4 is open and live on void: PR 5
// landed and master is merged into void (a coworker kept void's side of
// the file), but nothing is cleaned, pushed or reported; the record says
// why.
func TestAResolutionWhoseOtherPRIsLiveIsStillRight(t *testing.T) {
	t.Parallel()
	w := newStaleWorld(t, credit)
	w.land(5, staleA)
	w.mergeIntoStaging("master", "-X", "ours")
	before := w.run.pushed()
	w.check(4)
	if cs := w.cleanups(w.c); len(cs) != 0 || w.pushedAfter(before) != 0 {
		t.Fatalf("cleanups %+v, pushes %d, want none", cs, w.pushedAfter(before))
	}
	if rec := w.record(); rec.State != recOpen || !strings.Contains(rec.Why, "still right: #4 is open and live on void") {
		t.Errorf("the record: %s %q, want open, still right", rec.State, rec.Why)
	}
}

// SS1: both PRs landed in master, but master is not merged into void yet:
// void still has the PRs' branch versions, and the guard may be what makes
// them work together. Nothing is cleaned; the record waits for master.
func TestAResolutionWaitsForMastersMergeIntoTheEnv(t *testing.T) {
	t.Parallel()
	w := newStaleWorld(t, credit)
	w.land(5, staleA)
	w.land(4, staleMaster)
	before := w.run.pushed()
	w.check()
	if cs := w.cleanups(w.c); len(cs) != 0 || w.pushedAfter(before) != 0 {
		t.Fatalf("cleanups %+v, pushes %d, want none", cs, w.pushedAfter(before))
	}
	if rec := w.record(); rec.State != recOpen || !strings.Contains(rec.Why, "is not on void yet") {
		t.Errorf("the record: %s %q, want open, waiting for master's merge", rec.State, rec.Why)
	}
}

// SS2's shape (b): PR 6, open and live on void after the deploy, adds a
// method to the same file. The cleanup deletes the guard alone: the diff
// from void's file to the cleaned one is the guard's line, PR 6's lines
// stay, and the file is master's plus them.
func TestAnotherPRsLinesInTheFileStay(t *testing.T) {
	t.Parallel()
	w := newStaleWorld(t, credit)
	withRate := slices.Concat(staleBase[:5], []string{"  def rate", "    2", "  end", "end"})
	w.prOn(6, "pr6", w.m1, map[string]string{credit: text(withRate)})
	w.mergeIntoStaging("pr6")
	w.landBoth()
	tip, before := w.originTip(), w.run.pushed()
	w.check(6)
	e := w.finish(w.c, w.cleanup(w.c).ID)
	if e.State != EffectDone || w.pushedAfter(before) != 1 {
		t.Fatalf("the cleanup: %+v, pushes %d, want done with one push", e, w.pushedAfter(before))
	}
	want := slices.Concat(staleMaster[:7], []string{"  def rate", "    2", "  end", "end"})
	if got := w.fileAt(e.Merge); got != text(want) {
		t.Errorf("the cleaned file:\n%s\nwant master's with PR 6's method", got)
	}
	diff := gitIn(t, w.r, w.origin, "diff", "--unified=0", "--no-color", tip, e.Merge, "--", credit)
	var changed []string
	for l := range strings.Lines(diff) {
		if (strings.HasPrefix(l, "-") || strings.HasPrefix(l, "+")) && !strings.HasPrefix(l, "---") && !strings.HasPrefix(l, "+++") {
			changed = append(changed, strings.TrimSuffix(l, "\n"))
		}
	}
	if !slices.Equal(changed, []string{"-" + staleGuard}) {
		t.Errorf("the cleanup's diff: %q, want the guard's deletion alone", changed)
	}
}

// The resolution wrote two lines of its own, and master took the second
// in with its combination: the cleanup takes out the first alone, and the
// file is master's.
func TestALineTheDefaultBranchTookInStays(t *testing.T) {
	t.Parallel()
	audit := "    audit(x)"
	merged := slices.Concat(staleMerged[:7], []string{audit}, staleMerged[7:])
	master := slices.Concat(staleMaster[:6], []string{audit}, staleMaster[6:])
	w := newStaleWorldWith(t, credit, merged)
	if rec := w.record(); len(rec.Paths[0].Hunks) != 2 {
		t.Fatalf("the record's hunks: %+v, want the guard and the audit", rec.Paths[0].Hunks)
	}
	w.land(5, staleA)
	w.land(4, master)
	w.mergeIntoStaging("master")
	before := w.run.pushed()
	w.check()
	e := w.finish(w.c, w.cleanup(w.c).ID)
	if e.State != EffectDone || w.pushedAfter(before) != 1 {
		t.Fatalf("the cleanup: %+v, pushes %d, want done with one push", e, w.pushedAfter(before))
	}
	if got := w.fileAt(e.Merge); got != text(master) {
		t.Errorf("the cleaned file:\n%s\nwant master's, the audit kept", got)
	}
}

// The guard's two lines are not on void as the resolver wrote them (a
// coworker changed the second): the removal does not apply, so nothing is
// pushed for the path, and the operator gets a report naming why, the path,
// how many of the resolution's own lines it holds and their lines in the
// merge, and the command that shows them; that command's reader gives both
// lines as the merge holds them, the path left to the operator. The record
// needs you.
func TestARemovalThatDoesNotApplyAsksTheOperator(t *testing.T) {
	t.Parallel()
	second := `    raise ArgumentError, "no rate" if rate.nil?`
	merged := slices.Concat(staleMerged[:3], []string{second}, staleMerged[3:])
	w := newStaleWorldWith(t, credit, merged)
	w.liveShape()
	changed := slices.Concat(staleMerged[:3], []string{`    raise ArgumentError, "no rate" unless rate`}, staleMerged[3:])
	w.coworker(map[string]string{credit: text(changed)})
	before := w.run.pushed()
	w.check()
	w.noCleanupPushed(before)
	e := w.cleanup(w.c)
	if e.State != EffectNeedsYou || e.Await ||
		!strings.Contains(e.Why, credit+" (the removal does not apply: the lines are not there as the resolution wrote them): "+
			"2 lines of the resolution's own, lines 3-4 of the merge") ||
		!strings.HasSuffix(e.Why, "(`magnum staging --show "+string(e.ID)+"` shows the lines)") {
		t.Errorf("the report: %+v, want needs you, the removal does not apply, the lines' count and place, and --show", e)
	}
	if rec := w.record(); rec.State != recNeedsYou {
		t.Errorf("the record: %s %q, want needs you", rec.State, rec.Why)
	}
	if got := w.eventsWith("the removal does not apply"); len(got) != 1 {
		t.Errorf("the report's events: %q, want one", got)
	}
	cl := w.shown(e.ID)
	if cl.Cleans != w.merge || len(cl.Paths) != 1 || cl.Paths[0].Path != credit || cl.Paths[0].Cleaned ||
		!slices.Equal(cl.Paths[0].Lines, []CodeLine{{Line: 3, RepositoryCode: staleGuard}, {Line: 4, RepositoryCode: second}}) {
		t.Errorf("ReadCleanup: %+v, want both lines of %s, yours", cl, credit)
	}
}

// The reviewer's probe (P2-1): the report of a stale resolution whose
// removal does not apply quotes none of the repository's code into an
// event (nor its effect, which the engine puts into the registry, its log
// line and its toast), a Why, a journal, the client's log or the record's
// words.
func TestAStaleReportPutsNoCodeLineInAnEvent(t *testing.T) {
	t.Parallel()
	second := `    raise ArgumentError, "no rate" if rate.nil?`
	merged := slices.Concat(staleMerged[:3], []string{second}, staleMerged[3:])
	w := newStaleWorldWith(t, credit, merged)
	w.liveShape()
	changed := slices.Concat(staleMerged[:3], []string{`    raise ArgumentError, "no rate" unless rate`}, staleMerged[3:])
	w.coworker(map[string]string{credit: text(changed)})
	before := w.run.pushed()
	w.check()
	w.noCleanupPushed(before)
	if got := w.eventsWith(`no rate`); len(got) != 0 {
		t.Errorf("events quote the repository's code: %q", got)
	}
	w.noCode("ArgumentError")
}

// A stale resolution of a migration or a workflow file is never cleaned
// by magnum: nothing is pushed, the operator is asked.
func TestAMigrationOrAWorkflowIsNeverCleanedByMagnum(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ path, why string }{
		{"db/migrate/20261101000000_add_credits.rb", "a migration: magnum never cleans one by itself"},
		{".github/workflows/credit.yml", "a workflow file: magnum never cleans one by itself"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			w := newStaleWorld(t, tc.path)
			w.liveShape()
			before := w.run.pushed()
			w.check()
			w.noCleanupPushed(before)
			if e := w.cleanup(w.c); e.State != EffectNeedsYou || !strings.Contains(e.Why, tc.why) {
				t.Errorf("the report: %+v, want needs you, %q", e, tc.why)
			}
		})
	}
}

// The tip moves right before the push (a coworker's push): origin rejects
// the cleanup, which plans and builds once more on the new tip and pushes
// that, the coworker's commit kept; a tip that moves again gives up,
// nothing of the cleanup's pushed, until the record's next check.
func TestAMovedTipRebuildsTheCleanupOnceThenGivesUp(t *testing.T) {
	t.Parallel()
	t.Run("once", func(t *testing.T) {
		t.Parallel()
		w := newStaleWorld(t, credit)
		w.liveShape()
		var theirs string
		w.run.beforePush = func() {
			if theirs == "" {
				theirs = w.coworker(nil)
			}
		}
		before := w.run.pushed()
		w.check()
		e := w.finish(w.c, w.cleanup(w.c).ID)
		if e.State != EffectDone || e.Try != 2 || w.pushedAfter(before) != 2 {
			t.Fatalf("the cleanup: %+v, pushes %d, want done on try 2 after the rejected push", e, w.pushedAfter(before))
		}
		if parents, _, _, _ := w.commitOf(e.Merge); !slices.Equal(parents, []string{theirs}) {
			t.Errorf("the cleanup's parents: %v, want the coworker's tip", parents)
		}
		if got := gitIn(t, w.r, w.origin, "diff", "--name-only", theirs, e.Merge); got != credit {
			t.Errorf("the cleanup on the new tip changes %q, want %s alone (the coworker's commit kept)", got, credit)
		}
		if got := w.fileAt(e.Merge); got != text(staleMaster) {
			t.Errorf("the cleaned file:\n%s\nwant master's", got)
		}
	})
	t.Run("every time", func(t *testing.T) {
		t.Parallel()
		w := newStaleWorld(t, credit)
		w.liveShape()
		var last string
		w.run.beforePush = func() { last = w.coworker(nil) }
		w.check()
		e := w.drive(w.c, w.cleanup(w.c).ID, ended)
		if e.State != EffectFailed || !strings.Contains(e.Why, "moved 2 times while cleaning") || !strings.Contains(e.Why, "nothing was pushed") {
			t.Errorf("the cleanup: %+v, want failed, moved twice, nothing pushed", e)
		}
		if got := w.originTip(); got != last {
			t.Errorf("origin's staging-void %s, want the coworker's %s", short(got), short(last))
		}
	})
}

// While a deploy holds void (PR 2's, its resolver at work), the cleanup
// waits, queued, and a plan of void says it runs first; once the deploy
// ends, the cleanup claims void and pushes.
func TestACleanupWaitsWhileADeployHoldsTheEnv(t *testing.T) {
	t.Parallel()
	w := newStaleWorld(t, credit)
	w.liveShape()
	deploy := w.deploy(w.c, 2)
	w.drive(w.c, deploy, func(e Effect) bool { return len(w.res.requests()) == 2 || ended(e) })
	before := w.run.pushed()
	w.check()
	cl := w.cleanup(w.c)
	for range 3 {
		if err := w.c.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if cl = w.effect(w.c, cl.ID); cl.State != EffectQueued || w.pushedAfter(before) != 0 {
		t.Fatalf("the cleanup while the deploy holds void: %+v, want queued, nothing pushed", cl)
	}
	if d := w.effect(w.c, deploy); d.State != EffectRunning {
		t.Fatalf("the deploy: %+v, want running", d)
	}
	if s := w.plan(w.c, 1).Envs[0].Stale; !strings.Contains(s, "staging-void holds a stale resolution of "+sha7(w.merge)) ||
		!strings.Contains(s, "magnum's cleanup "+string(cl.ID)+" runs first") {
		t.Errorf("the plan's words: %q, want the stale resolution and its cleanup running first", s)
	}
	if err := w.c.Cancel(context.Background(), deploy); err != nil {
		t.Fatal(err)
	}
	if e := w.finish(w.c, cl.ID); e.State != EffectDone || w.pushedAfter(before) != 1 {
		t.Errorf("the cleanup after the deploy: %+v, pushes %d, want done with one push", e, w.pushedAfter(before))
	}
}

// stale_cleanup = "ask": the cleanup waits for the operator's word, a plan
// of void says so, nothing is pushed, and a check after it starts no other;
// ConfirmCleanup queues it and it pushes. "off": a report only, which
// ConfirmCleanup refuses, said once while nothing changes.
func TestStaleCleanupAskWaitsForYesAndOffOnlyReports(t *testing.T) {
	t.Parallel()
	t.Run("ask", func(t *testing.T) {
		t.Parallel()
		w := newStaleWorld(t, credit)
		w.c.d.StaleCleanup = CleanupAsk
		w.liveShape()
		before := w.run.pushed()
		w.check()
		e := w.cleanup(w.c)
		if e.State != EffectNeedsYou || !e.Await || !strings.Contains(e.Why, "waits for your word (`magnum staging --clean "+string(e.ID)+"`)") ||
			!strings.Contains(e.Why, "`magnum staging --show "+string(e.ID)+"` shows the lines") {
			t.Fatalf("the cleanup: %+v, want waiting for your word, --show named", e)
		}
		w.noCode("ArgumentError")
		if cl := w.shown(e.ID); len(cl.Paths) != 1 || !cl.Paths[0].Cleaned ||
			!slices.Equal(cl.Paths[0].Lines, []CodeLine{{Line: 3, RepositoryCode: staleGuard}}) {
			t.Errorf("ReadCleanup: %+v, want the guard, which the cleanup takes out", cl)
		}
		if s := w.plan(w.c, 1).Envs[0].Stale; !strings.Contains(s, "its cleanup "+string(e.ID)+" waits for your word") {
			t.Errorf("the plan's words: %q, want the cleanup waiting for your word", s)
		}
		w.check()
		w.noCleanupPushed(before)
		if len(w.cleanups(w.c)) != 1 {
			t.Errorf("cleanups after a second check: %+v, want the one", w.cleanups(w.c))
		}
		if err := w.c.ConfirmCleanup(context.Background(), e.ID); err != nil {
			t.Fatalf("ConfirmCleanup: %v", err)
		}
		if e = w.finish(w.c, e.ID); e.State != EffectDone || w.pushedAfter(before) != 1 || w.fileAt(e.Merge) != text(staleMaster) {
			t.Errorf("the confirmed cleanup: %+v, pushes %d, want done, one push, master's file", e, w.pushedAfter(before))
		}
	})
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		w := newStaleWorld(t, credit)
		w.c.d.StaleCleanup = CleanupOff
		w.liveShape()
		before := w.run.pushed()
		w.check()
		e := w.cleanup(w.c)
		if e.State != EffectNeedsYou || e.Await || !strings.Contains(e.Why, `stale_cleanup is "off"`) ||
			!strings.Contains(e.Why, credit+": 1 line of the resolution's own, line 3 of the merge") ||
			!strings.Contains(e.Why, "`magnum staging --show "+string(e.ID)+"` shows the lines") {
			t.Fatalf("the report: %+v, want needs you, off, the guard's place and --show", e)
		}
		w.noCode("ArgumentError")
		if cl := w.shown(e.ID); len(cl.Paths) != 1 || cl.Paths[0].Cleaned ||
			!slices.Equal(cl.Paths[0].Lines, []CodeLine{{Line: 3, RepositoryCode: staleGuard}}) {
			t.Errorf("ReadCleanup: %+v, want the guard, yours", cl)
		}
		if err := w.c.ConfirmCleanup(context.Background(), e.ID); err == nil {
			t.Error("ConfirmCleanup of a report: no error")
		}
		w.check()
		w.noCleanupPushed(before)
		if len(w.cleanups(w.c)) != 1 {
			t.Errorf("reports after a second check: %+v, want the one", w.cleanups(w.c))
		}
	})
}

// SF1: the resolver's own line holds an escape sequence and a control
// character (the repository's code may hold anything). The "off" report
// names where it sits; no event, Why, journal, log line or record's words
// holds it, and ReadCleanup gives it back as the merge holds it, for the
// command that prints it to make it safe.
func TestALineWithAnEscapeSequenceStaysInTheRecord(t *testing.T) {
	t.Parallel()
	evil := "    warn \"\x1b[31mArgumentError\x07\" if x.nil?"
	merged := slices.Concat(staleMerged[:2], []string{evil}, staleMerged[3:])
	w := newStaleWorldWith(t, credit, merged)
	w.c.d.StaleCleanup = CleanupOff
	w.liveShape()
	w.check()
	e := w.cleanup(w.c)
	if e.State != EffectNeedsYou || !strings.Contains(e.Why, credit+": 1 line of the resolution's own, line 3 of the merge") {
		t.Fatalf("the report: %+v, want needs you, the line's place", e)
	}
	for _, code := range []string{"ArgumentError", "\x1b", "\x07"} {
		w.noCode(code)
	}
	if cl := w.shown(e.ID); len(cl.Paths) != 1 || !slices.Equal(cl.Paths[0].Lines, []CodeLine{{Line: 3, RepositoryCode: evil}}) {
		t.Errorf("ReadCleanup: %+v, want the line as the merge holds it", cl)
	}
}

// A process killed in the middle of a cleanup (at its plan's begin, its
// build's, the push's, right after the push, at watch's begin): a new
// client resumes it from the journal and it ends done with exactly one
// push; after the push, the branch holding the commit makes the second a
// no-op. The new client's Steps before its first Refresh leave the plan
// waiting for it, never ending it "nothing to clean".
func TestAKilledCleanupPushesAtMostOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ step, point string }{
		{StepPlan, "begin"}, {StepBuild, "begin"}, {StepPush, "begin"}, {StepPush, "pushed"}, {StepWatch, "begin"},
	} {
		t.Run(tc.step+" "+tc.point, func(t *testing.T) {
			t.Parallel()
			w := newStaleWorld(t, credit)
			w.liveShape()
			before := w.run.pushed()
			hit := stopAt(w.c, tc.step, tc.point)
			w.check()
			id := w.cleanup(w.c).ID
			for i := 0; !*hit && i < 30; i++ {
				if err := w.c.Step(context.Background()); err != nil && !errors.Is(err, errHook) {
					t.Fatalf("Step: %v", err)
				}
			}
			if !*hit {
				t.Fatalf("the hook never stopped at %s %s", tc.step, tc.point)
			}
			kill(w.c)
			second := w.client()
			defer second.Close()
			if err := second.Step(context.Background()); err != nil {
				t.Fatalf("Step: %v", err)
			}
			if e := w.effect(second, id); ended(e) {
				t.Fatalf("resumed before a Refresh: %+v, want it live", e)
			}
			w.c = second
			w.refresh()
			e := w.finish(second, id)
			if e.State != EffectDone || !strings.HasPrefix(e.Why, "live") {
				t.Fatalf("resumed: %+v, want done, live", e)
			}
			if got := w.pushedAfter(before); got != 1 {
				t.Errorf("pushes: %d, want exactly 1", got)
			}
			if got := w.originTip(); got != e.Merge {
				t.Errorf("origin's staging-void %s, want the cleanup %s", short(got), short(e.Merge))
			}
		})
	}
}

// The backfill: an old resolved merge of PR 5 on void, made by the bot
// with a deploy's message before the records existed, and a clean one of
// PR 1. Tend reads void's merges once in the full clone (the branch
// fetched into refs/magnum/staging/void, deleted after): the resolved
// merge's remerge-diff names the guard's path, so it is recorded (its PR
// found by its branch, PR 4 the other), and the clean merge is not. No
// remerge-diff runs in the mirror, and a second Tend reads nothing again.
func TestTheBackfillRecordsAnOldResolvedMerge(t *testing.T) {
	t.Parallel()
	w := newStaleBase(t, credit, staleMerged)
	resolved := w.botMerge(5, staleMerged)
	clean := w.botMerge(1, nil)
	full := filepath.Join(t.TempDir(), "app")
	gitIn(t, w.r, filepath.Dir(full), "clone", "-q", w.origin, full)
	w.deps.FullClone = func(string) (string, bool) { return full, true }
	var asked []string
	w.deps.FindPR = func(_ context.Context, repo, branch, head string) (int, error) {
		asked = append(asked, branch+" "+short(head))
		if branch == "pr5" {
			return 5, nil
		}
		return 0, nil
	}
	w.c = w.client()
	defer w.c.Close()
	w.check(4, 5)
	rec := w.recordOf(resolved)
	if rec == nil || !rec.Backfilled || rec.PR != 5 || rec.HeadRef != "pr5" || !slices.Equal(rec.Others, []int{4}) ||
		len(rec.Paths) != 1 || rec.Paths[0].Path != credit || len(rec.Paths[0].Hunks) != 1 || rec.Paths[0].Hunks[0].Lines[0] != staleGuard+"\n" {
		t.Fatalf("the backfilled record: %+v, want PR 5's, PR 4 the other, the guard", rec)
	}
	if !slices.Equal(asked, []string{"pr5 " + short(w.heads[5])}) {
		t.Errorf("FindPR asked %q, want PR 5's branch and head", asked)
	}
	if got := w.recordOf(clean); got != nil {
		t.Errorf("a record of the clean merge: %+v", got)
	}
	if got := gitIn(t, w.r, full, "for-each-ref", "refs/magnum/"); got != "" {
		t.Errorf("the backfill's ref is left in the full clone: %s", got)
	}
	fetches := func() int {
		n := 0
		for _, c := range w.run.started() {
			if subcommand(c.Args) == "fetch" && slices.Contains(c.Args, "--git-dir="+filepath.Join(full, ".git")) {
				n++
			}
		}
		return n
	}
	if got := fetches(); got != 1 {
		t.Errorf("fetches into the full clone: %d, want 1", got)
	}
	for _, c := range w.run.started() {
		if slices.Contains(c.Args, "--git-dir="+w.mirror) && subcommand(c.Args) == "show" {
			t.Errorf("a remerge-diff in the mirror: %q", c.Args)
		}
	}
	w.check(4, 5)
	if got := fetches(); got != 1 {
		t.Errorf("fetches into the full clone after a second Tend: %d, want still 1", got)
	}
}

// P3-2: the backfill's fetch into the full clone, the main clone the
// review slots share, takes the clone's fetch lock, gitx's, which the
// slots' fetches of it take. While a fetch holds it, the backfill waits
// only busyLockWait, fetches nothing, records nothing and writes no state;
// the next check, the lock free, fetches once and records the merge.
func TestTheBackfillsFetchWaitsForTheClonesFetchLock(t *testing.T) {
	t.Parallel()
	w := newStaleBase(t, credit, staleMerged)
	resolved := w.botMerge(5, staleMerged)
	full := w.withFullClone()
	slots := gitx.New(w.r)
	w.deps.FetchLock = slots.LockFetch
	w.c = w.client()
	defer w.c.Close()
	w.c.busyLockWait = 20 * time.Millisecond
	unlock, err := slots.LockFetch(t.Context(), full)
	if err != nil {
		t.Fatal(err)
	}
	w.check(4, 5)
	if n, rec, st := w.fetchesInto(full), w.recordOf(resolved), w.backfilled(); n != 0 || rec != nil || st != nil {
		t.Fatalf("while a slot's fetch holds the clone: %d fetches, record %+v, state %+v; want none", n, rec, st)
	}
	unlock()
	w.check(4, 5)
	if n, rec, st := w.fetchesInto(full), w.recordOf(resolved), w.backfilled(); n != 1 || rec == nil || st == nil || st.Err != "" {
		t.Errorf("once the lock is free: %d fetches, record %+v, state %+v; want one fetch, the record and the state", n, rec, st)
	}
	if got := gitIn(t, w.r, full, "for-each-ref", "refs/magnum/"); got != "" {
		t.Errorf("the backfill's ref is left in the full clone: %s", got)
	}
}

// P3-1 (s-replace-cut): the resolver put a line of its own in the place of
// a line both parents hold (the class's last "end"), and both PRs landed
// with master merged into void. Taking the line out alone would delete
// nothing but the resolution's own line (shape b), and would leave the
// file without the parent's line it stood in for: nothing is pushed, and
// the operator gets the path, why and where the line sits.
func TestALineThatTookAParentsPlaceIsNeverCleanedAlone(t *testing.T) {
	t.Parallel()
	merged := []string{"class Credit", "  def amount(x)", "    log(x)", "    x = x * rate", "    x = x + fee", "    x", "  end", "end # credit"}
	w := newStaleWorldWith(t, credit, merged)
	if hs := w.record().Paths[0].Hunks; len(hs) != 1 || !hs[0].Replaced {
		t.Fatalf("the record's hunks: %+v, want the one line, which replaced a parent's", hs)
	}
	w.liveShape()
	before := w.run.pushed()
	w.check()
	w.noCleanupPushed(before)
	e := w.cleanup(w.c)
	if e.State != EffectNeedsYou || !strings.Contains(e.Why, credit+" (the resolution's lines took the place of a parent's lines: "+
		"taking them out alone is no cleanup): 1 line of the resolution's own, line 8 of the merge") {
		t.Errorf("the report: %+v, want needs you, the replaced line's path, why and place", e)
	}
	if cl := w.shown(e.ID); len(cl.Paths) != 1 || cl.Paths[0].Cleaned ||
		!slices.Equal(cl.Paths[0].Lines, []CodeLine{{Line: 8, RepositoryCode: "end # credit"}}) {
		t.Errorf("ReadCleanup: %+v, want the line, yours", cl)
	}
}

// P3-1 (s-backfilled-cut): a backfilled record knows only the PRs live on
// void when the backfill read it, so it is cleaned only to master's own
// file. PR 6, merged into void after the backfill, adds a method to the
// same file: the cleaned file would be master's with PR 6's method (shape
// b, which a deploy's record pushes), so nothing is pushed and the
// operator gets the path and why.
func TestABackfilledRecordIsCleanedOnlyToMastersOwnFile(t *testing.T) {
	t.Parallel()
	w := newStaleBase(t, credit, staleMerged)
	resolved := w.botMerge(5, staleMerged)
	w.withFullClone()
	w.c = w.client()
	defer w.c.Close()
	w.check(4, 5)
	if rec := w.recordOf(resolved); rec == nil || !rec.Backfilled || !slices.Equal(rec.Others, []int{4}) {
		t.Fatalf("the backfilled record: %+v, want PR 5's with PR 4 the other", rec)
	}
	withRate := slices.Concat(staleBase[:5], []string{"  def rate", "    2", "  end", "end"})
	w.prOn(6, "pr6", w.m1, map[string]string{credit: text(withRate)})
	w.mergeIntoStaging("pr6")
	w.landBoth()
	before := w.run.pushed()
	w.check(6)
	w.noCleanupPushed(before)
	e := w.cleanup(w.c)
	if e.State != EffectNeedsYou || !strings.Contains(e.Why, credit+" (the file on staging without the resolution's lines is not the default "+
		"branch's, and a merge from before magnum kept records is cleaned only to that)") {
		t.Errorf("the report: %+v, want needs you, cleaned only to master's file", e)
	}
}

// P3-1 (s-fresh-read-cut): a record is never judged on a staging read
// older than it: the deploy's own push shows in the mirror's branch only
// after the next fetch, and that read's statuses are from before the
// deploy. Tend records the resolver's merge and keeps it waiting for a
// read after it, its check unrecorded; the next read judges it (still
// right while PRs 5 and 4 are open and live on void).
func TestARecordWaitsForAStagingReadAfterIt(t *testing.T) {
	t.Parallel()
	w := newStaleDeployed(t, credit, staleMerged)
	w.plan(w.c, 1) // fetches void into the mirror: its branch holds the merge before a read does
	w.tend()
	if rec := w.record(); rec == nil || rec.State != recOpen || rec.Why != "it waits for a staging read after the record" || rec.Checked != "" {
		t.Fatalf("the new record: %s %q (checked %q), want open, waiting for a staging read", rec.State, rec.Why, rec.Checked)
	}
	if cs := w.cleanups(w.c); len(cs) != 0 {
		t.Errorf("cleanups or reports before a staging read: %+v", cs)
	}
	w.check(4, 5)
	if rec := w.record(); rec.State != recOpen || rec.Why != "still right: #5 is open and live on void, #4 is open and live on void" || rec.Checked == "" {
		t.Errorf("the record after a read: %s %q, want open, still right", rec.State, rec.Why)
	}
}

// P3-1 (s-bot-filter): the backfill reads only the bot's merges. A person
// merged PR 5 into void by hand with git's own message, the deploy's
// ("Merge branch 'pr5' into staging-void"), and resolved its conflict
// with a guard of her own: the backfill reads void and counts the merge,
// but it is not magnum's, so it gets no record and no cleanup.
func TestTheBackfillRecordsNoPersonsMerge(t *testing.T) {
	t.Parallel()
	w := newStaleBase(t, credit, staleMerged)
	hers := w.mergeAs(5, staleMerged, "alice", "alice@example.com")
	w.withFullClone()
	w.c = w.client()
	defer w.c.Close()
	w.check(4, 5)
	if st := w.backfilled(); st == nil || st.Err != "" || st.Merges == 0 || len(st.Resolved) != 0 {
		t.Fatalf("void's backfill: %+v, want it read, the merge counted and nothing recorded", st)
	}
	if rec := w.recordOf(hers); rec != nil {
		t.Errorf("a record of alice's merge: %+v", rec)
	}
	w.landBoth()
	w.check()
	if cs := w.cleanups(w.c); len(cs) != 0 {
		t.Errorf("cleanups of alice's merge: %+v", cs)
	}
}

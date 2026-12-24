package factory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// A walk ends when its task leaves published (here its PR merges mid-walk):
// interrupted, its record written, the factory's browser for it stopped, its
// walker's turn ended (the next pass parks the walker), its sign-in's output
// gone, and void's walk free at once, so the other task waiting on void
// walks it.
func TestAWalkEndsWhenItsTaskLeavesPublished(t *testing.T) {
	r := newStagingQARig(t)
	other := r.h2Task("PR-12361", PRRef{Repo: followRef.Repo, Number: 4531})
	r.toWalk("void")
	r.step()
	if o := readStagingQA(r.layout.FactoryTaskDir(other.ID)).find("void"); o == nil || !strings.Contains(o.Why, "one walk per environment at a time") {
		t.Fatalf("the other task's void before the merge: %+v", o)
	}
	walker := liveAskKey(r.task.ID, 0, config.FactoryStagingWalkerRole)
	parked := func() int {
		return len(slices.DeleteFunc(r.rt.endAskCalls(), func(key string) bool { return key != walker }))
	}
	parks := parked()
	r.prIs(store.GHMerged, r.clock.Now())
	r.step()
	if got := r.reload(r.task.ID); got.State != registry.TaskDone {
		t.Fatalf("the merged PR's task is %s", got.State)
	}
	got := r.env("void")
	if got.inFlight() != nil || len(got.Runs) != 1 || got.Runs[0].Outcome != walkInterrupted || got.Runs[0].Cut != qaCutTask ||
		!strings.Contains(got.Runs[0].Why, "the task is done: its walk ends") {
		t.Fatalf("the walk of a task that left published: %+v", got)
	}
	if !slices.Contains(r.copies.stoppedBrowsers, fmt.Sprintf("staging-%d-void", r.task.ID)) ||
		!slices.Equal(r.rt.stopAskCalls(), []string{walker + "+esc"}) || parked() != parks {
		t.Fatalf("browsers stopped %v, stops %v, parks %v; want the walk's browser stopped, its walker's turn ended and no park at the cut",
			r.copies.stoppedBrowsers, r.rt.stopAskCalls(), r.rt.endAskCalls())
	}
	if _, err := os.Stat(r.e.signInOut(r.task.ID, "void")); !os.IsNotExist(err) {
		t.Errorf("the sign-in's output of the ended walk: %v", err)
	}
	if w := r.e.walkOf(r.task.ID, "void"); w != nil {
		t.Fatalf("the ended walk stays in the daemon's memory: %+v", w)
	}
	r.step()
	if parked() != parks+1 {
		t.Fatalf("parks %v after the next pass, want the cut walk's walker parked by it", r.rt.endAskCalls())
	}
	if o := readStagingQA(r.layout.FactoryTaskDir(other.ID)).find("void"); o == nil || o.State != StagingQAWalking {
		t.Fatalf("the other task's void after the merge: %+v, want it walking", o)
	}
	if n := len(r.env("void").Runs); n != 1 {
		t.Fatalf("the merged task walked again: %d runs", n)
	}
}

// An env after one whose QA is off (void with qa alone, today's config
// shape) goes on: void counts as skipped, and bastion's record and card say
// so.
func TestAnEnvAfterOneWithQAOffGoesOn(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[0].URL, r.cfg.Factory.Repos[0].Staging[0].SignIn = "", nil
	r.step()
	const note = "void has QA off: bastion goes on without it"
	if b := r.env("bastion"); b.State != StagingQAWalking || b.Note != note {
		t.Fatalf("bastion after void with QA off: %s %q, note %q; want it walking with the note", b.State, b.Why, b.Note)
	}
	if v := r.record().find("void"); v != nil {
		t.Fatalf("void, QA off, has a record: %+v", v)
	}
	lines := stagingQALines(r.cfg, r.task.Repo, r.record())
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "bastion · ") || !strings.HasSuffix(lines[0], " · "+note) {
		t.Fatalf("the card's lines %q, want bastion's with the note", lines)
	}
}

// A staging verdict needs at least one saved page and a row, and a PASS or
// FAIL row names one of its pages: rows that all say PASS with no page, or
// an empty verdict on a task with no acceptance checks, are refused with the
// nudge, and a second refusal needs you. Neither ever passes.
func TestAStagingVerdictWithNoPageIsNoPass(t *testing.T) {
	pageless := QARow{Check: "A1", Result: QARowPass, Why: "the date shows as a date"}
	for name, c := range map[string]struct {
		acceptance    bool
		first, second func(r *stagingQARig, run stagingQARun)
		nudge, end    string
	}{
		"PASS rows, no page": {true,
			func(r *stagingQARig, run stagingQARun) { r.verdictOf(run, []QARow{pageless}, "all good") },
			func(r *stagingQARig, run stagingQARun) {
				r.verdictOf(run, []QARow{pageless}, "all good, page saved", voidPage)
			},
			"no page: save the pages", "row A1: a PASS row names the page that shows it"},
		"no acceptance checks, an empty verdict": {false,
			func(r *stagingQARig, run stagingQARun) { r.verdictOf(run, nil, "") },
			func(r *stagingQARig, run stagingQARun) { r.verdictOf(run, nil, "nothing to check", voidPage) },
			"no page: save the pages", "no row: give each acceptance check a row"},
	} {
		r := newStagingQARig(t)
		if !c.acceptance {
			if err := os.Remove(filepath.Join(r.layout.FactoryTaskDir(r.task.ID), acceptanceFile)); err != nil {
				t.Fatal(err)
			}
		}
		run := r.toWalk("void")
		c.first(r, run)
		r.step()
		if again, v := r.rt.againCalls(), r.env("void"); len(again) != 1 || !strings.Contains(again[0].prompt, c.nudge) || v.inFlight() == nil {
			t.Fatalf("%s: nudges %+v, void %+v; want one nudge with %q", name, again, r.env("void"), c.nudge)
		}
		c.second(r, run)
		r.step()
		got := r.env("void")
		if got.State != StagingQAYou || got.Runs[0].Outcome != walkUnavailable || !strings.Contains(got.Why, "refused after its nudge") ||
			!strings.Contains(got.Why, c.end) {
			t.Fatalf("%s: %s %q, want you with %q", name, got.State, got.Why, c.end)
		}
	}
}

// The walks again hold over all of a head's runs: one after a harness run
// and one after a disturbed run at a head, then you, however they alternate.
func TestTheWalksAgainHoldOverAllOfAHeadsRuns(t *testing.T) {
	r := newStagingQARig(t)
	harness := QARow{Check: "A1", Result: QARowBlocked, Cause: QACauseHarn, Why: "the session expired"}
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{harness}, "", voidPage)
	r.step()
	if run = r.toWalk("void"); run.N != 2 || run.Again != walkHarness {
		t.Fatalf("the walk after a harness run: %+v", run)
	}
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.live("void", prHead, r.clock.Now()) // a deployment as it walks: disturbed
	r.step()
	r.clock.Add(16 * time.Minute)
	if run = r.toWalk("void"); run.N != 3 || run.Again != walkDisturbed {
		t.Fatalf("the walk after a disturbed run: %+v", run)
	}
	r.verdictOf(run, []QARow{harness}, "", voidPage)
	r.step()
	r.step()
	got := r.env("void")
	if got.State != StagingQAYou || len(got.Runs) != 3 || !strings.Contains(got.Why, "the one walk again after a harness run at "+textx.ShortSHA(prHead)+" is spent") {
		t.Fatalf("the third run, harness again: %s %q, %d runs; want you", got.State, got.Why, len(got.Runs))
	}
	r.clock.Add(time.Hour)
	r.step()
	if n := len(r.env("void").Runs); n != 3 {
		t.Fatalf("void walked again by itself: %d runs", n)
	}
}

// A latest env whose tip holds an older head of the PR (a status read
// before the push) is not walked: the head itself must be in the tip.
func TestALatestEnvWhoseTipHoldsAnOlderHeadIsNotWalked(t *testing.T) {
	r := newStagingQARig(t)
	r.stg.set("void", staging.EnvStatus{State: staging.StateLatest, InTip: "0ld" + prHead[3:], DeployedTip: "d-void-old",
		DeployedAt: r.clock.Now().Add(-time.Hour)})
	for range 3 {
		r.step()
	}
	if got := r.env("void"); got.State != StagingQAWaiting || got.Why != "void's status of "+textx.ShortSHA(prHead)+" is not read yet" {
		t.Fatalf("void with an older head in its tip: %s %q", got.State, got.Why)
	}
	if len(r.copies.startedBrowsers) != 0 || len(r.signIns) != 0 {
		t.Fatalf("an older head's env was walked: browsers %v", r.copies.startedBrowsers)
	}
}

// A redeploy of the same tip during the walk (its time moved) disturbs it:
// none of its bugs is handed.
func TestARedeployOfTheSameTipDuringTheWalkDisturbsIt(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.stg.set("void", staging.EnvStatus{State: staging.StateLatest, InTip: prHead, DeployedTip: run.Tip, DeployedAt: r.clock.Now(),
		PushedAt: r.clock.Now().Add(-time.Minute)})
	r.step()
	r.step()
	if got := r.env("void"); got.Runs[0].Outcome != walkDisturbed || len(r.handList()) != 0 {
		t.Fatalf("a redeploy of the same tip during the walk: %+v, hands %+v; want disturbed, nothing handed", got.Runs[0], r.handList())
	}
}

// A walk whose walker writes no verdict ends at its cap, 50 minutes after
// its start, needing you: its browser stops and its walker is parked.
func TestAWalkWithNoVerdictEndsAtItsCap(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.clock.Add(run.Started.Add(stagingWalkCap - time.Minute).Sub(r.clock.Now()))
	r.step()
	if got := r.env("void"); got.State != StagingQAWalking {
		t.Fatalf("a minute before the cap: %s %q, want it walking", got.State, got.Why)
	}
	r.clock.Add(time.Minute)
	r.step()
	got := r.env("void")
	if got.State != StagingQAYou || got.Runs[0].Outcome != walkUnavailable || !strings.Contains(got.Why, "the walker wrote no verdict within 50m") {
		t.Fatalf("at the cap: %s %q", got.State, got.Why)
	}
	if !slices.Contains(r.copies.stoppedBrowsers, fmt.Sprintf("staging-%d-void", r.task.ID)) {
		t.Fatalf("browsers stopped %v", r.copies.stoppedBrowsers)
	}
}

// qaAcceptanceTwo is the rig's acceptance with a second check, A2.
const qaAcceptanceTwo = `{"checks": [{"id": "A1", "point": "the passkeys list says when each passkey was added", ` +
	`"given": "a user with a passkey", "then": "the date shows as a date", "how": "QA: /settings/security"}, ` +
	`{"id": "A2", "point": "a passkey can be removed", "given": "a user with a passkey", "then": "it is gone from the list", ` +
	`"how": "QA: /settings/security"}]}`

// An acceptance check with no row is never a silent pass: the verdict is
// refused, naming the check, with the nudge, and a second refusal needs
// you.
func TestAnAcceptanceCheckWithNoRowIsNeverAPass(t *testing.T) {
	r := newStagingQARig(t)
	r.taskFile(r.task.ID, acceptanceFile, qaAcceptanceTwo)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step()
	if again := r.rt.againCalls(); len(again) != 1 || !strings.Contains(again[0].prompt, "acceptance check A2 has no row") {
		t.Fatalf("nudges %+v, want one naming A2", again)
	}
	r.verdictOf(run, []QARow{passRow}, "A2 looked fine", voidPage)
	r.step()
	if got := r.env("void"); got.State != StagingQAYou || got.Runs[0].Outcome != walkUnavailable || !strings.Contains(got.Why, "A2 has no row") {
		t.Fatalf("a check with no row after the nudge: %s %q, want you", got.State, got.Why)
	}
}

// One walk per task at a time: with void and bastion both free to walk
// (bastion after nothing), void walks and bastion waits for it, with no
// second browser.
func TestOneWalkPerTaskAtATime(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].After = ""
	r.step()
	if v, b := r.env("void"), r.env("bastion"); v.State != StagingQAWalking || b.State != StagingQAWaiting || b.Why != "QA on void walks first" {
		t.Fatalf("void %s %q, bastion %s %q; want void walking and bastion after it", v.State, v.Why, b.State, b.Why)
	}
	if len(r.copies.startedBrowsers) != 1 {
		t.Fatalf("browsers %v, want one", r.copies.startedBrowsers)
	}
}

// Magnum's row of the PR needing you holds the walk.
func TestMagnumsRowNeedingYouHoldsTheWalk(t *testing.T) {
	r := newStagingQARig(t)
	r.prEdit(func(p *PRState) { p.State = store.PRNeedsAttention })
	r.step()
	r.step()
	if got := r.env("void"); got.State != StagingQAWaiting || got.Why != "magnum's row of the PR needs you" {
		t.Fatalf("void while magnum's row needs you: %s %q", got.State, got.Why)
	}
	if len(r.copies.startedBrowsers) != 0 {
		t.Fatalf("a walk started: browsers %v", r.copies.startedBrowsers)
	}
}

// A walker of a kind off the task (the PR flagged for Claude) is refused
// before its ask: the walk needs you, naming why, and no walker starts.
func TestAWalkerOfAKindOffTheTaskIsRefused(t *testing.T) {
	r := newStagingQARig(t)
	r.magnum.flag(followRef, &engine.CodexFlag{Kind: config.KindClaude, Role: "claude-judge", Run: "r-magnum-3", Head: prHead, At: r.clock.Now(),
		By: "round 3"})
	for range 3 {
		r.step()
	}
	got := r.env("void")
	if got.State != StagingQAYou || !strings.Contains(got.Why, config.FactoryStagingWalkerRole+" is off for this task: it ") || len(r.rt.askCalls()) != 0 {
		t.Fatalf("a walker of a kind off the task: %s %q, asks %d; want you, no walker", got.State, got.Why, len(r.rt.askCalls()))
	}
}

// A walk never reuses a live walker session: one a refused park left (you
// were in its pane) ends the next walk before its ask, saying so; once you
// left, the next walk parks it first and asks a fresh walker.
func TestAWalkNeverReusesALiveWalkerSession(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	run := r.toWalk("void")
	r.rt.mu.Lock()
	r.rt.endAskErr = fmt.Errorf("park %s: you are in its pane: %w", config.FactoryStagingWalkerRole, agents.ErrHumanActive)
	r.rt.mu.Unlock()
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step() // passed; the park refused: the walker's session stays live
	if got := r.env("void"); got.State != StagingQAPassed {
		t.Fatalf("void: %s %q, want passed", got.State, got.Why)
	}
	retry := func() {
		t.Helper()
		r.clock.Add(time.Minute) // your word comes after the walk
		if _, err := r.e.retryTask(r.ctx, RetryPayload{TaskID: r.task.ID, Staging: "void"}); err != nil {
			t.Fatal(err)
		}
	}
	retry()
	for range 3 {
		r.step()
	}
	got := r.env("void")
	if got.State != StagingQAYou || !strings.Contains(got.Why, "you are in the walker's pane: a walk never reuses a live walker") || len(r.rt.askCalls()) != 1 {
		t.Fatalf("a walk beside a live walker: %s %q, asks %d; want you, no ask", got.State, got.Why, len(r.rt.askCalls()))
	}
	r.rt.mu.Lock()
	r.rt.endAskErr = nil
	r.rt.mu.Unlock()
	parksAtAsk := -1
	r.rt.onAsk = func(registry.Task, config.Role, string) { parksAtAsk = len(r.rt.endAskCalls()) }
	retry()
	r.step() // the browser and the sign-in
	parks := len(r.rt.endAskCalls())
	r.toWalk("void")
	if len(r.rt.askCalls()) != 2 || parksAtAsk != parks+1 {
		t.Fatalf("asks %d, parks before the ask %d (of %d before); want the live walker parked, then a fresh ask", len(r.rt.askCalls()), parksAtAsk, parks)
	}
}

// The daemon's stop ends a walk's ask before it ends the walker's turn: the
// cut cancels the ask and waits for it, so no ask starts a walker, or sends
// it its prompt, after the stop that would have ended its turn.
func TestADrainEndsTheWalkersAskBeforeItEndsTheWalkersTurn(t *testing.T) {
	r := newStagingQARig(t)
	entered, ended := make(chan struct{}), make(chan struct{})
	stopsAtEnd := -1
	r.rt.mu.Lock()
	r.rt.askWait = func(ctx context.Context) {
		close(entered)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond) // a stop that does not wait for the ask comes first
		stopsAtEnd = len(r.rt.stopAskCalls())
		close(ended)
	}
	r.rt.mu.Unlock()
	r.step() // the browser and the sign-in
	r.tick() // the walker's ask, off the loop: it hangs
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the walker's ask never started")
	}
	parks := len(r.rt.endAskCalls()) // the park before the ask
	r.e.stopStagingWalks(r.ctx)
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the walker's ask outlived the daemon's stop")
	}
	if stopsAtEnd != 0 || len(r.rt.stopAskCalls()) != 1 {
		t.Fatalf("stops as the ask ended %d, after the daemon's stop %d; want the ask ended before the walker's turn is", stopsAtEnd,
			len(r.rt.stopAskCalls()))
	}
	if n := len(r.rt.endAskCalls()) - parks; n != 0 {
		t.Fatalf("%d parks at the daemon's stop, want none: the next daemon's first pass parks the walker", n)
	}
	if got := r.env("void"); got.Runs[0].Outcome != walkInterrupted || got.Runs[0].Cut != qaCutDrain {
		t.Fatalf("the cut run %+v", got.Runs[0])
	}
}

// Two walks at a head cut before their verdict (crashes or the daemon's
// stops), each uncounted, make the env need you, with words; your retry
// walks again.
func TestTwoCutWalksAtAHeadNeedYou(t *testing.T) {
	r := newStagingQARig(t)
	for i := range stagingCutMax {
		r.toWalk("void")
		r.restart() // a crash: the daemon goes without its stop
		r.e.signInRun, r.e.stagingQAFix = r.signInRun, r.hand
		r.step()
		if got := r.env("void"); len(got.Runs) != i+1 || got.Runs[i].Outcome != walkInterrupted || got.Runs[i].Cut != qaCutCrash {
			t.Fatalf("cut %d: %+v", i+1, got.Runs)
		}
	}
	r.step()
	got := r.env("void")
	if got.State != StagingQAYou || len(got.Runs) != stagingCutMax ||
		!strings.Contains(got.Why, "2 walks at "+textx.ShortSHA(prHead)+" were cut before their verdict") {
		t.Fatalf("after two cut walks: %s %q, %d runs; want you", got.State, got.Why, len(got.Runs))
	}
	r.clock.Add(time.Minute)
	if _, err := r.e.retryTask(r.ctx, RetryPayload{TaskID: r.task.ID, Staging: "void"}); err != nil {
		t.Fatal(err)
	}
	if run := r.toWalk("void"); run.N != stagingCutMax+1 {
		t.Fatalf("the walk after your retry: %+v", run)
	}
}

// A disturbed walk that passes stands while its head is still in the env's
// tip (what the walker saw is the head); one whose head left the tip walks
// again once the head is live there and settled.
func TestADisturbedPassStandsOnlyWhileItsHeadIsInTheTip(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.live("void", prHead, r.clock.Now()) // a redeploy that holds the head
	r.step()
	if got := r.env("void"); got.State != StagingQAPassed {
		t.Fatalf("a pass the redeploy of its head disturbed: %s %q, want passed", got.State, got.Why)
	}
	p := newStagingQARig(t)
	run = p.toWalk("void")
	p.verdictOf(run, []QARow{passRow}, "", voidPage)
	p.stg.set("void", staging.EnvStatus{State: staging.StateNone, DeployedTip: "d-void-other", DeployedAt: p.clock.Now()}) // a tip without the head
	p.step()
	got := p.env("void")
	if got.Runs[0].Outcome != walkDisturbed || !strings.Contains(got.Runs[0].Why, "no longer holds "+textx.ShortSHA(prHead)) {
		t.Fatalf("a pass whose head left the tip: %+v", got.Runs[0])
	}
	p.step()
	if got := p.env("void"); got.State != StagingQAWaiting || got.Move != "E deploys it" {
		t.Fatalf("after it: %s %q, move %q; want the head deployed again first", got.State, got.Why, got.Move)
	}
	p.live("void", prHead, p.clock.Now())
	p.clock.Add(16 * time.Minute)
	if run = p.toWalk("void"); run.N != 2 || run.Again != walkDisturbed {
		t.Fatalf("the walk once the head is live again: %+v", run)
	}
}

// A QA fix the fix lane dropped at its start counts toward none of the 2:
// the env needs you, saying so, and the bugs of your retry's walk are the
// first QA fix of 2.
func TestAQAFixDroppedAtItsStartCountsTowardNone(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.step()
	r.step()
	if h := r.handList(); len(h) != 1 {
		t.Fatalf("hands %+v, want the bugs handed", h)
	}
	r.e.markQAFixDropped(qaFixAsk{Task: r.task.ID, Env: "void", Head: prHead, Run: run.N}, "no [[watch]] covers example/shop")
	r.step()
	got := r.env("void")
	if got.State != StagingQAYou || len(r.handList()) != 1 ||
		!strings.Contains(got.Why, "their QA fix was dropped at its start (no [[watch]] covers example/shop), counted toward none of the 2") {
		t.Fatalf("after the drop: %s %q, hands %d; want you, nothing handed again", got.State, got.Why, len(r.handList()))
	}
	r.clock.Add(time.Minute)
	if _, err := r.e.retryTask(r.ctx, RetryPayload{TaskID: r.task.ID, Staging: "void"}); err != nil {
		t.Fatal(err)
	}
	run = r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.step()
	r.step()
	if got := r.env("void"); len(r.handList()) != 2 || got.Why != "1 bug → fixer (1 of 2)" {
		t.Fatalf("the walk after your retry: %q, hands %d; want its bugs the first QA fix of 2", got.Why, len(r.handList()))
	}
}

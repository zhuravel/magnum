package cli

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// f, F and K on your PR's row of the factory screen run the board's own
// code: magnum's fix request, its fix off and on, and its abort, queued in
// magnum's registry and answered by magnum's daemon, as the board's f, F
// and K do. They never go through the factory daemon: the factory's
// registry is not even made.
func TestFOnAnOwnPRRowAsksAndQueuesMagnumsFix(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, fixAnswer) }
	board := newScreenActions(h.c)
	defer board.Close()
	act := newFactoryActions(loaded(t, h.c), &factoryScreenSource{c: loaded(t, h.c), now: inspNow}, board)
	ctx := context.Background()
	const ref = "talkable/talkable#5"

	res, err := act.Fix(ctx, ref)
	if err != nil {
		t.Fatalf("fix: %v (%s)", err, h.errb.String())
	}
	if !strings.Contains(res.Text, fixAnswer) || len(res.Requests) != 1 || res.Requests[0].Kind != engine.ReqFix {
		t.Errorf("fix returned %q with requests %+v, want magnum's answer and its fix request", res.Text, res.Requests)
	}
	if _, err := act.FixOff(ctx, ref, true); err != nil {
		t.Fatalf("fix off: %v", err)
	}
	if _, err := act.FixOff(ctx, ref, false); err != nil {
		t.Fatalf("fix on: %v", err)
	}
	if err := h.st.SetKV(ctx, engine.KVPRFix(pr.ID), `{"cycle":1,"cap":3,"phase":"fixing"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := act.Abort(ctx, ref); err != nil {
		t.Fatalf("abort: %v (%s)", err, h.errb.String())
	}
	reqs := h.requests()
	if len(reqs) != 4 {
		t.Fatalf("%d requests in magnum's registry, want 4: %+v", len(reqs), reqs)
	}
	for i, want := range []engine.FixPayload{{}, {Off: true}, {On: true}} {
		p := actDecode[engine.FixPayload](t, reqs[i].Payload)
		if reqs[i].Kind != engine.ReqFix || p.Off != want.Off || p.On != want.On || p.Number != 5 {
			t.Errorf("request %d: %s %+v, want the fix request with off=%v on=%v", i, reqs[i].Kind, p, want.Off, want.On)
		}
	}
	if reqs[3].Kind != engine.ReqAbort {
		t.Errorf("request 4 is %s, want magnum's abort", reqs[3].Kind)
	}
	if fsx.Exists(h.c.Layout.FactoryDB()) {
		t.Error("the screen's PR keys made the factory's registry")
	}
}

// On a PR the factory fixes, f, F and K on its row of the factory screen
// run the board's own code, which routes them by owner: the factory's fix,
// its off and on, and its stop of the loop, each answered by the factory
// daemon and sent as the screen (surface "screen"), none of them in
// magnum's registry (the twin of TestFOnAnOwnPRRowAsksAndQueuesMagnumsFix,
// whose PR magnum fixes).
func TestFOnAFactoryPRRowAsksAndQueuesTheFactorysFix(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.answerAll(registry.RequestDone, factoryFixAnswer)
	board := newScreenActions(fh.c)
	defer board.Close()
	act := newFactoryActions(loaded(t, fh.c), &factoryScreenSource{c: loaded(t, fh.c), now: inspNow}, board)
	ctx := context.Background()
	res, err := act.Fix(ctx, shopRef)
	if err != nil || !strings.Contains(res.Text, factoryFixAnswer) {
		t.Fatalf("fix: %q, %v (%s)", res.Text, err, fh.errb.String())
	}
	if _, err := act.FixOff(ctx, shopRef, true); err != nil {
		t.Fatalf("fix off: %v", err)
	}
	if _, err := act.FixOff(ctx, shopRef, false); err != nil {
		t.Fatalf("fix on: %v", err)
	}
	fh.f.work(trialRepo, 5, registry.PRWorkFixing, 1, nil)
	if _, err := act.Abort(ctx, shopRef); err != nil {
		t.Fatalf("abort: %v (%s)", err, fh.errb.String())
	}
	reqs := fh.freqs()
	if got := strings.Join(freqKinds(reqs), ","); got != "fix,fix_off,fix_on,fix_stop" {
		t.Fatalf("the factory's requests %s, want fix, fix_off, fix_on and fix_stop", got)
	}
	for i, q := range reqs {
		var p struct {
			factory.PRRef
			Surface string
		}
		if err := json.Unmarshal(q.Payload, &p); err != nil || p.Repo != trialRepo || p.Number != 5 || p.Surface != screenSurface {
			t.Errorf("request %d (%s): %+v, %v", i, q.Kind, p, err)
		}
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// c on a PR's row or card of the factory screen runs the board's own CI fix
// (screenActions.FixCIPlan, FixCI; magnum fix --ci): the daemon's plan in a
// dry run, whose sentence is the question and whose binding y sends, then
// the start so bound, queued in magnum's registry and answered by magnum's
// daemon. They never go through the factory daemon, and a screen built
// without the board's actions refuses each.
func TestCOnAPRRowOfTheFactoryScreenIsTheBoardsCIFix(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.ciFixDaemon()
	board := newScreenActions(h.c)
	defer board.Close()
	src := &factoryScreenSource{c: loaded(t, h.c), now: inspNow}
	act := newFactoryActions(loaded(t, h.c), src, board)
	ctx := context.Background()
	const ref = "talkable/talkable#5"

	plan, err := act.FixCIPlan(ctx, ref)
	if err != nil {
		t.Fatalf("plan: %v (%s)", err, h.errb.String())
	}
	if want := "Fix the failed CI of " + ref + ": claude-fix fixes required check Completion at a1a1a1a (2 failed jobs) in review1 as fixer-app[bot], CI fix 1 of 3?"; plan.Ask != want {
		t.Errorf("the plan asks %q, want %q", plan.Ask, want)
	}
	a := ciFixAsked
	if c := plan.CIFix; c == nil || c.Head != a.Head || !slices.Equal(c.Entries, a.Entries) || c.Count != a.Count || !c.At.Equal(a.At) {
		t.Fatalf("the plan binds %+v, want %+v", plan.CIFix, a)
	}
	res, err := act.FixCI(ctx, ref, *plan.CIFix)
	if err != nil || !strings.Contains(res.Text, ciFixAnswer) {
		t.Fatalf("the start = %+v, %v; want the daemon's answer", res, err)
	}
	reqs := h.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests in magnum's registry, want the plan and the start: %+v", len(reqs), reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[0].Payload); !p.DryRun || p.Mode != engine.FixModeCI || p.Number != 5 {
		t.Errorf("the plan's payload = %+v, want a dry run of a CI fix of #5", p)
	}
	if p := actDecode[engine.FixPayload](t, reqs[1].Payload); p.DryRun || p.Mode != engine.FixModeCI || p.CIAsked == nil || p.CIAsked.Head != a.Head {
		t.Errorf("the start's payload = %+v, want a CI fix bound to the plan", p)
	}
	if fsx.Exists(h.c.Layout.FactoryDB()) {
		t.Error("c on a PR's row made the factory's registry")
	}

	bare := newFactoryActions(loaded(t, h.c), src, nil)
	if _, err := bare.FixCIPlan(ctx, ref); !errors.Is(err, errNoBoard) {
		t.Errorf("the plan without the board's actions: %v, want %v", err, errNoBoard)
	}
	if _, err := bare.FixCI(ctx, ref, *plan.CIFix); !errors.Is(err, errNoBoard) {
		t.Errorf("the start without the board's actions: %v, want %v", err, errNoBoard)
	}
	if n := len(h.requests()); n != len(reqs) {
		t.Errorf("%d requests after the refusals, want %d", n, len(reqs))
	}
}

// On a PR the factory fixes, c on its row of the factory screen runs the
// board's own CI fix, which routes it by owner: the factory's plan in a dry
// run, whose words are the question and whose binding (the plan's own Ref
// and Kind with it) y sends, then the factory's start so bound, none of it
// in magnum's registry (the twin of
// TestCOnAPRRowOfTheFactoryScreenIsTheBoardsCIFix).
func TestCOnAFactoryPRRowOfTheFactoryScreenIsTheFactorysCIFix(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	const answer = "queued a CI fix of zhuravel/trial#5 at a1a1a1a (CI fix 1 of 3)"
	fh.ciFactory(answer)
	board := newScreenActions(fh.c)
	defer board.Close()
	act := newFactoryActions(loaded(t, fh.c), &factoryScreenSource{c: loaded(t, fh.c), now: inspNow}, board)
	ctx := context.Background()
	plan, err := act.FixCIPlan(ctx, shopRef)
	if err != nil {
		t.Fatalf("plan: %v (%s)", err, fh.errb.String())
	}
	if want := "Fix the failed CI of zhuravel/trial#5: fx-fixer fixes required check Completion at a1a1a1a (2 failed jobs) in a checkout it " +
		"claims as fixer-app[bot], CI fix 1 of 3: 0 of 2 fix loops at work?"; plan.Ask != want {
		t.Errorf("the plan asks %q, want %q", plan.Ask, want)
	}
	a := factoryCIAsked
	if c := plan.CIFix; c == nil || c.Ref != shopRef || c.Kind != factory.ReqFixCI || c.Head != a.Head || !slices.Equal(c.Entries, a.Entries) ||
		c.Count != a.Count || !c.At.Equal(a.At) {
		t.Fatalf("the plan binds %+v, want %+v named %s (%s)", plan.CIFix, a, shopRef, factory.ReqFixCI)
	}
	res, err := act.FixCI(ctx, shopRef, *plan.CIFix)
	if err != nil || !strings.Contains(res.Text, answer) {
		t.Fatalf("the start = %+v, %v; want the factory's answer", res, err)
	}
	reqs := fh.freqs()
	if len(reqs) != 2 || !dryRun(t, reqs[0]) || dryRun(t, reqs[1]) {
		t.Fatalf("the factory's requests %+v, want the plan and the start", reqs)
	}
	if p := actDecode[factory.FixCIPayload](t, reqs[1].Payload); p.Asked == nil || p.Asked.Ref != shopRef || p.Asked.Kind != factory.ReqFixCI ||
		p.Asked.Head != a.Head || p.Surface != screenSurface {
		t.Errorf("the start's payload = %+v (asked %+v), want a CI fix bound to the plan", p, p.Asked)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// o on a PR's row of the factory screen steps into magnum's pane of it
// through the board's own open (magnum open): herdr focuses the judge's
// live pane, and the terminal on magnum's session comes to the front. It
// never goes through the factory daemon.
func TestOOnAPRRowOpensMagnumsPane(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	board := newScreenActions(h.c)
	defer board.Close()
	act := newFactoryActions(loaded(t, h.c), &factoryScreenSource{c: loaded(t, h.c), now: inspNow}, board)
	if _, err := act.OpenPR(h.ctx, "talkable/talkable#5"); err != nil {
		t.Fatalf("open: %v (%s)", err, h.errb.String())
	}
	if len(h.hd.focused) != 1 || h.hd.focused[0] != "mg-talkable-5-judge" || len(h.reveals) != 1 {
		t.Errorf("focused %q with %d reveals, want the judge's pane and the terminal", h.hd.focused, len(h.reveals))
	}
	if fsx.Exists(h.c.Layout.FactoryDB()) {
		t.Error("o on a PR's row made the factory's registry")
	}
}

// The twin of TestOOnAPRRowOpensMagnumsPane for a PR the factory fixes:
// o on its row of the factory screen runs the board's own open, which
// shows the factory's fixer: its pane is focused through a client of the
// factory's herdr session, apart from magnum's, and that session comes to
// the front; magnum's judge of the PR, live in magnum's session, is not
// focused, and nothing is queued in either requests table.
func TestOOnAFactoryPRRowOpensTheFactorysFixerPane(t *testing.T) {
	fo := newFactoryOpen(t, true)
	fo.fixerAt(t, store.SessionLive, "fx-fix-trial-5")
	board := newScreenActions(fo.c)
	defer board.Close()
	act := newFactoryActions(loaded(t, fo.c), &factoryScreenSource{c: loaded(t, fo.c), now: inspNow}, board)
	res, err := act.OpenPR(fo.ctx, shopRef)
	if err != nil {
		t.Fatalf("open: %v (%s)", err, fo.errb.String())
	}
	if !slices.Equal(fo.fake.focused, []string{"fx-fix-trial-5"}) || len(fo.hd.focused) != 0 || len(fo.reveals) != 1 ||
		fo.reveals[0].Session != "fx-panes" {
		t.Errorf("the factory's session focused %v, magnum's %v, reveals %+v; want the factory's fixer in its session", fo.fake.focused,
			fo.hd.focused, fo.reveals)
	}
	if len(fo.sessions) != 1 || fo.sessions[0] != fo.d.Cfg.FactoryHerdr() {
		t.Errorf("the focus went through %+v, want the factory's session", fo.sessions)
	}
	if !strings.Contains(res.Text, "fx-fixer: focused fx-fix-trial-5") {
		t.Errorf("the screen's text %q", res.Text)
	}
	if mreqs, freqs := fo.requests(), fo.freqs(); len(mreqs) != 0 || len(freqs) != 0 {
		t.Errorf("magnum's requests %+v and the factory's %v, want none queued", mreqs, freqKinds(freqs))
	}
}

// r, R, z, M and U on a PR's row of the factory screen run the board's own
// calls (screenActions.Review, Snooze, Unsnooze, Mute, Unmute): magnum's
// review, snooze (as "the board", for 2h, or its lift), mute and unmute
// requests, queued in magnum's registry and answered by magnum's daemon,
// as the board's keys do. They never go through the factory daemon, and a
// screen built without the board's actions refuses each.
func TestThePRKeysOfTheFactoryScreenAreTheBoardsRequests(t *testing.T) {
	h := newActHarness(t)
	h.pid, h.held = 4242, true // a review is queued only while a daemon answers
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, "ok") }
	board := newScreenActions(h.c)
	defer board.Close()
	src := &factoryScreenSource{c: loaded(t, h.c), now: inspNow}
	act := newFactoryActions(loaded(t, h.c), src, board)
	ctx := context.Background()
	const ref = "talkable/talkable#5"
	start := h.now // the review's waits move the clock
	calls := []func(tui.FactoryActions) (tui.ActionResult, error){
		func(a tui.FactoryActions) (tui.ActionResult, error) { return a.Review(ctx, ref, tui.ReviewOpts{}) },
		func(a tui.FactoryActions) (tui.ActionResult, error) {
			return a.Review(ctx, ref, tui.ReviewOpts{Fresh: true})
		},
		func(a tui.FactoryActions) (tui.ActionResult, error) { return a.Snooze(ctx, ref, 2*time.Hour) },
		func(a tui.FactoryActions) (tui.ActionResult, error) { return a.Unsnooze(ctx, ref) },
		func(a tui.FactoryActions) (tui.ActionResult, error) { return a.Mute(ctx, ref) },
		func(a tui.FactoryActions) (tui.ActionResult, error) { return a.Unmute(ctx, ref) },
	}
	for i, call := range calls {
		if _, err := call(act); err != nil {
			t.Fatalf("call %d: %v (%s)", i, err, h.errb.String())
		}
	}
	reqs := h.requests()
	var kinds []string
	for _, r := range reqs {
		kinds = append(kinds, r.Kind)
	}
	if want := []string{engine.ReqReview, engine.ReqReview, engine.ReqSnooze, engine.ReqSnooze, engine.ReqMute, engine.ReqUnmute}; !slices.Equal(kinds, want) {
		t.Fatalf("requests %v in magnum's registry, want %v", kinds, want)
	}
	if p := actDecode[engine.ReviewPayload](t, reqs[0].Payload); p.Fresh || p.Number != 5 {
		t.Errorf("r's review %+v, want a review of #5", p)
	}
	if p := actDecode[engine.ReviewPayload](t, reqs[1].Payload); !p.Fresh {
		t.Errorf("R's review %+v, want a fresh one", p)
	}
	if p := actDecode[engine.SnoozePayload](t, reqs[2].Payload); p.Until.Sub(start) < 2*time.Hour || p.Until.Sub(start) > 2*time.Hour+time.Minute ||
		p.By != "the board" || p.Off {
		t.Errorf("z's snooze %+v, want 2h as the board", p)
	}
	if p := actDecode[engine.SnoozePayload](t, reqs[3].Payload); !p.Off {
		t.Errorf("z's lift %+v, want off", p)
	}
	if fsx.Exists(h.c.Layout.FactoryDB()) {
		t.Error("the screen's PR keys made the factory's registry")
	}

	bare := newFactoryActions(loaded(t, h.c), src, nil)
	for i, call := range calls {
		if _, err := call(bare); !errors.Is(err, errNoBoard) {
			t.Errorf("call %d without the board's actions: %v, want %v", i, err, errNoBoard)
		}
	}
	if n := len(h.requests()); n != len(reqs) {
		t.Errorf("%d requests after the refusals, want %d", n, len(reqs))
	}
}

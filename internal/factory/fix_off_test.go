package factory

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// sessionOff has the agent session "PR shepherd" switch the shop PR's fixes
// off now.
func sessionOff(h *harness) registry.Request {
	h.t.Helper()
	q := h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: "PR shepherd"})
	if q.State != registry.RequestDone {
		h.t.Fatalf("fix --off of a session: %s %q", q.State, q.Result)
	}
	return q
}

// reviewBy puts a review of login, submitted now, in magnum's row of the
// shop PR.
func (r *lookRig) reviewBy(login, state string) {
	r.t.Helper()
	at := r.clock.Now()
	r.edit(shopPR, func(l *FixLook) {
		l.PR.LatestReviews = append(l.PR.LatestReviews, store.LatestReview{Login: login, State: state, SubmittedAt: &at, CommitSHA: headA})
	})
}

// A fix off that an agent session asked for ends by itself: with the first
// review somebody else submits after it, and at the latest an hour after it
// was made, also while magnum's registry does not give the PR. Your own
// review and magnum's end nothing, and a fix off of yours stays through a
// colleague's review and for days: only `--on` ends it. On 2026-12-26 a
// session switched a PR's fixes off to protect its own push, a colleague's
// blocking review came seven hours later, and no fixer took it for four
// days.
func TestASessionsFixOffEndsByItself(t *testing.T) {
	for _, tc := range []struct {
		name  string
		yours bool
		then  func(r *lookRig)
		ended string // why the PR is fixed again; "" = the fixes stay off
	}{
		{name: "a colleague's blocking review", then: func(r *lookRig) { r.reviewBy("rev-ann", "CHANGES_REQUESTED") }, ended: "rev-ann reviewed the PR after it"},
		{name: "a colleague's comment in a new thread", then: func(r *lookRig) { r.reviewBy("rev-ann", "COMMENTED") }, ended: "rev-ann reviewed the PR after it"},
		{name: "your own and magnum's reviews", then: func(r *lookRig) {
			r.reviewBy("zhuravel", "COMMENTED")
			r.reviewBy("talkable[bot]", "COMMENTED")
			r.reviewBy("fixer-app[bot]", "COMMENTED")
		}},
		{name: "a minute before its hour", then: func(r *lookRig) { r.clock.Add(fixwork.FixOffSessionSpan - 2*time.Minute) }},
		{name: "its hour", then: func(r *lookRig) { r.clock.Add(fixwork.FixOffSessionSpan) }, ended: "it was older than 1 hour"},
		{name: "its hour, the PR not read", then: func(r *lookRig) {
			r.clock.Add(fixwork.FixOffSessionSpan)
			r.fixes.mu.Lock()
			r.fixes.lookErr = map[PRRef]error{shopPR: errors.New("locked")}
			r.fixes.mu.Unlock()
		}, ended: "it was older than 1 hour"},
		{name: "yours, after a colleague's review and days", yours: true, then: func(r *lookRig) {
			r.reviewBy("rev-ann", "CHANGES_REQUESTED")
			r.clock.Add(96 * time.Hour)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLookRig(t)
			if tc.yours {
				if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: fixwork.OffAtTerminal}); q.State != registry.RequestDone {
					t.Fatalf("fix --off: %s %q", q.State, q.Result)
				}
			} else {
				sessionOff(r.harness)
			}
			r.clock.Add(time.Minute)
			tc.then(r)
			r.e.endSessionOffs(r.ctx)
			w := r.work(r.w.ID)
			if tc.ended == "" {
				if w.FixOff == nil {
					t.Fatalf("the fixes are on again: %+v", r.events(0, "fix.on"))
				}
				return
			}
			want := `example/shop#7: the factory fixes the PR again: the agent session "PR shepherd" had switched its fixes off, and ` + tc.ended
			if evs := r.eventsWith("fix.on", want); w.FixOff != nil || len(evs) != 1 {
				t.Fatalf("opt-out %+v, fix.on %+v; want none and one event %q", w.FixOff, r.events(0, "fix.on"), want)
			}
			r.e.endSessionOffs(r.ctx)
			if evs := r.events(0, "fix.on"); len(evs) != 1 {
				t.Errorf("fix.on %+v, want it once", evs)
			}
		})
	}
}

// Autofix takes the PR in the same pass that ends a session's fix off: no
// request, and nobody to ask for one.
func TestAutofixStartsInThePassThatEndsASessionsFixOff(t *testing.T) {
	r := ownShop(t)
	r.fixes.mu.Lock()
	off := fixwork.NewFixOff(r.clock.Now(), "cli", "PR shepherd")
	r.fixes.imports[shopPR] = FixImport{Off: &off}
	r.fixes.mu.Unlock()
	r.fixTick()
	r.wantNoAutofix()
	r.clock.Add(fixwork.FixOffSessionSpan)
	r.fixTick()
	if evs := r.eventsWith("fix.queued", "autofix queues a fix of magnum's review"); len(evs) != 1 {
		t.Fatalf("fix.queued %+v, want autofix to take the PR", r.events(0, "fix.queued"))
	}
}

// The answers to a session's fix off, and the refusal of a fix while it
// stands, name the session and say how it ends; a second one of a
// session changes nothing, and yours takes a session's over, never the other
// way.
func TestASessionsFixOffNamesTheSession(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.tick()
	ends := "; the switch-off ends by itself at " + h.clock.Now().Add(time.Hour).Local().Format("Jan 2 15:04") + ", or with the next review of somebody else"
	since := h.clock.Now().Local().Format("Jan 2 15:04")
	if q := h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Session: "PR shepherd", DryRun: true}); q.Result != "dry run: would switch fix off for example/shop#7"+ends {
		t.Errorf("the dry run: %q", q.Result)
	}
	since2 := h.clock.Now()
	if q := sessionOff(h); q.Result != "the factory no longer fixes example/shop#7"+ends {
		t.Errorf("fix --off: %q", q.Result)
	}
	who := `the agent session "PR shepherd"`
	if evs := h.eventsWith("fix.off", who+" took the PR out of the factory's fixes; the switch-off ends by itself at"); len(evs) != 1 {
		t.Errorf("fix.off %+v", h.events(0, "fix.off"))
	}
	want := who + " took example/shop#7 out of the factory's fixes (since " + since + ends + "): switch them on first (`magnum fix --on example/shop#7`)"
	if q := h.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || q.Result != want {
		t.Errorf("a fix: %s %q, want %q", q.State, q.Result, want)
	}
	h.clock.Add(time.Minute)
	again := h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: "another"})
	w, _ := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if again.Result != "the factory's fixes of example/shop#7 were off: "+who+" switched them off, since "+since+ends || !w.FixOff.Since.Equal(since2) {
		t.Errorf("a second session's fix off: %q, %+v", again.Result, w.FixOff)
	}
	if q := h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: fixwork.OffOnScreen}); q.Result != "the factory no longer fixes example/shop#7" {
		t.Errorf("your fix off: %q", q.Result)
	}
	if q := h.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: "PR shepherd"}); !strings.HasPrefix(q.Result,
		"the factory's fixes of example/shop#7 stay off: you (on the screen) switched them off, since ") {
		t.Errorf("a session's --on over yours: %q", q.Result)
	}
	for _, session := range []string{"", "PR shepherd"} {
		h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: session})
		if w, _ = h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number); w.FixOff == nil || w.FixOff.Session != "" || w.FixOff.Who() != "you (on the screen)" {
			t.Fatalf("yours became %+v", w.FixOff)
		}
	}
}

// A PR whose reviewer asked for changes while its fixes are off waits on
// you, once, in words that say both and who switched the fixes off, with F
// as the move, whatever else its row would say: magnum's own findings, CI, a
// clean review, a re-review under way, a daemon that is down. Asked for a review again, it waits on the reviewer; with fix
// on, its row says what it said before. The row said "3 findings open", and
// neither the review nor the fix off showed in what waits on you.
func TestChangesAskedForWhileFixIsOffWaitOnYou(t *testing.T) {
	asked := screenNow.Add(-90 * time.Hour)
	session := fixwork.NewFixOff(screenNow.Add(-97*time.Hour), "cli", "PR shepherd")
	yours := fixwork.NewFixOff(screenNow.Add(-97*time.Hour), fixwork.OffOnScreen, "")
	blocked := func(v *PRState) {
		v.Gate = &store.ReviewGate{Decision: "CHANGES_REQUESTED", Complete: true,
			Opinions: []store.LatestReview{{Login: "rev-ann", State: "CHANGES_REQUESTED", SubmittedAt: &asked}}}
	}
	off := func(o *fixwork.FixOff) func(v *PRState) {
		return func(v *PRState) {
			v.HasOpen, v.FixOff, v.OffBy, v.Open = true, true, o, verdict(engine.OpenOff, "fix is off (F)")
			v.Open.Off = engine.OpenOffFixOff
		}
	}
	since := " switched them off, since " + session.Since.Local().Format("Jan 2 15:04")
	const words = "rev-ann asked for changes, and fixes are off"
	for name, c := range map[string]struct {
		edits     []func(*PRState)
		group     tui.FactoryGroup
		who, what string
		long      string
	}{
		"magnum's findings open": {[]func(*PRState){func(v *PRState) { reviewedAt(v, [4]int{0, 0, 1, 2}, store.VerdictBlocking) }, blocked, off(&session)},
			tui.GroupNeedsYou, tui.WaitsOnYou, words, `the agent session "PR shepherd"` + since},
		"magnum's review clean": {[]func(*PRState){func(v *PRState) { reviewedAt(v, [4]int{}, store.VerdictClean) }, blocked, off(&yours)},
			tui.GroupNeedsYou, tui.WaitsOnYou, words, "you (on the screen)" + since},
		"magnum's review to come": {[]func(*PRState){blocked, off(&session)}, tui.GroupNeedsYou, tui.WaitsOnYou, words, "(F turns it on)"},
		"asked for a review again": {[]func(*PRState){func(v *PRState) { reviewedAt(v, [4]int{}, store.VerdictClean) }, blocked, off(&session), func(v *PRState) {
			v.Asked = []ReviewAsk{{Who: "rev-ann", At: screenNow.Add(-2 * time.Hour)}}
		}}, tui.GroupWaits, "reviewers", "no findings at a1b2c3d · rev-ann asked for changes · asked again 2h ago", ""},
		"asked one of two for a review again": {[]func(*PRState){func(v *PRState) { reviewedAt(v, [4]int{}, store.VerdictClean) }, blocked, off(&yours), func(v *PRState) {
			earlier := asked.Add(-time.Hour)
			v.Gate.Opinions = append(v.Gate.Opinions, store.LatestReview{Login: "rev-bob", State: "CHANGES_REQUESTED", SubmittedAt: &earlier})
			v.Asked = []ReviewAsk{{Who: "rev-bob", At: screenNow.Add(-2 * time.Hour)}}
		}}, tui.GroupNeedsYou, tui.WaitsOnYou, words, "you (on the screen)" + since},
		"magnum re-reviews the fixer's last push": {[]func(*PRState){blocked, off(&yours), func(v *PRState) {
			v.Fixing, v.State, v.Fix = true, store.PRReviewing, engine.FixState{Phase: engine.FixPhaseReviewing, Cycle: 1, Cap: 5}
		}}, tui.GroupNeedsYou, tui.WaitsOnYou, words, "you (on the screen)" + since},
		"magnum's daemon is down": {[]func(*PRState){blocked, off(&yours), func(v *PRState) { v.DaemonUp = false }},
			tui.GroupNeedsYou, tui.WaitsOnYou, words, "you (on the screen)" + since},
		"a repository magnum reviews by hand": {[]func(*PRState){blocked, off(&yours), func(v *PRState) { v.State = store.PRIneligible }},
			tui.GroupNeedsYou, tui.WaitsOnYou, words, "you (on the screen)" + since},
		"fix on": {[]func(*PRState){func(v *PRState) { reviewedAt(v, [4]int{}, store.VerdictClean) }, blocked, func(v *PRState) { v.OpenWatch = false }},
			tui.GroupNeedsYou, tui.WaitsOnYou, "no findings at a1b2c3d · rev-ann asked for changes", ""},
		// You asked for a fix (`magnum fix`), which fixes off leaves alone: the fixer answers the review, not you.
		"the fixer you asked for at work": {[]func(*PRState){blocked, off(&yours), func(v *PRState) {
			v.Fixing, v.Fix = true, engine.FixState{Phase: engine.FixPhaseFixing, Cycle: 1, Cap: 5}
		}}, tui.GroupWaits, "agent", "magnum fixes #4541 (cycle 1 of 5)", ""},
		"the factory's fixer at work, magnum's daemon down": {[]func(*PRState){blocked, off(&yours), func(v *PRState) {
			v.owned, v.fixLeased, v.DaemonUp = true, true, false
			v.Fixing, v.Fix = true, engine.FixState{Phase: engine.FixPhaseFixing, Cycle: 1, Cap: 5}
		}}, tui.GroupWaits, "agent", "magnum fixes #4541 (cycle 1 of 5)", ""},
		"the factory's fixer at work when its daemon stopped": {[]func(*PRState){blocked, off(&yours), func(v *PRState) {
			v.owned, v.Fixing, v.Fix = true, true, engine.FixState{Phase: engine.FixPhaseFixing, Cycle: 1, Cap: 5}
		}}, tui.GroupNeedsYou, tui.WaitsOnYou, words, "you (on the screen)" + since},
		"the factory's next cycle in line": {[]func(*PRState){blocked, off(&yours), func(v *PRState) {
			v.owned, v.Fixing, v.Fix = true, true, engine.FixState{Phase: registry.PRWorkQueued, Cycle: 2, Cap: 5}
		}}, tui.GroupWaits, "agent", "magnum fixes #4541 (cycle 2 of 5, waits in line)", ""},
		"the fix you asked for in line": {[]func(*PRState){blocked, off(&yours), func(v *PRState) { v.FixHeld = "after the restart" }},
			tui.GroupWaits, waitMagnum, "magnum's fixer takes #4541 after the restart", ""},
		// F switched them on again, and the look's last verdict still says off: F would switch them off.
		"right after F switched them on": {[]func(*PRState){func(v *PRState) { reviewedAt(v, [4]int{}, store.VerdictClean) }, blocked, off(nil),
			func(v *PRState) { v.FixOff = false }}, tui.GroupNeedsYou, tui.WaitsOnYou, "no findings at a1b2c3d · rev-ann asked for changes", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newScreenRig(t)
			r.withMagnum()
			r.own(81, 4541, func(v *PRState) {
				for _, edit := range c.edits {
					edit(v)
				}
			})
			d := r.data(time.Time{})
			row := rowOf(t, d, "#4541")
			w := row.WaitsOn[0]
			if row.Group != c.group || w.Who != c.who || w.What != c.what || !strings.Contains(w.Long, c.long) {
				t.Fatalf("group %d, %+v; want group %d, %s: %q with %q", row.Group, w, c.group, c.who, c.what, c.long)
			}
			if c.what != words {
				if said := row.Move + row.Help + w.Long; c.group == tui.GroupNeedsYou && strings.Contains(said, "F turns") {
					t.Errorf("it offers F, which would switch them off: %q", said)
				}
				return
			}
			if !strings.HasPrefix(row.Move, "F turns the fixes on") || !row.Waited().Equal(asked) {
				t.Errorf("move %q, waited since %s; want F, since the review of %s", row.Move, row.Waited(), asked)
			}
			items := tui.HomeNeeds(d.Rows)
			if len(items) != 1 || items[0].Wait != "rev-ann asked for changes, fixes are off" || !items[0].Stays {
				t.Errorf("what waits on you: %+v, want the PR once", items)
			}
		})
	}
}

// What the fixer left you stays with a changes request while the fixes are
// off: its call card, which enter opens, and its report. The row hid both.
func TestChangesAskedForWhileFixIsOffKeepTheFixersCallCard(t *testing.T) {
	asked, yours := screenNow.Add(-90*time.Hour), fixwork.NewFixOff(screenNow.Add(-97*time.Hour), fixwork.OffOnScreen, "")
	report := filepath.Join(t.TempDir(), "claude-fix.md")
	r := newScreenRig(t)
	r.withMagnum()
	st := PRState{Ref: PRRef{"example/shop", 9}, Found: true, DaemonUp: true, Watched: true, GHState: store.GHOpen, Head: prHead,
		State: store.PRNeedsAttention, Attention: "fix", AttentionMsg: "fix: decide 1 finding", FixReport: report, FixOff: true, OffBy: &yours,
		Calls: []FixerCall{{Thread: 4322458360, Place: "app/a.rb:1"}}, Gate: &store.ReviewGate{Decision: "CHANGES_REQUESTED", Complete: true,
			Opinions: []store.LatestReview{{Login: "rev-ann", State: "CHANGES_REQUESTED", SubmittedAt: &asked}}}}
	w := magnumWait(st, 9, clockOf(nil, screenNow))
	if w.on.What != "rev-ann asked for changes, and fixes are off" || w.calls == nil || w.report != report || w.class != waits.ClassChanges {
		t.Fatalf("the wait: %+v (class %s), report %q, card %+v", w.on, w.class, w.report, w.calls)
	}
	if !strings.HasPrefix(w.move, "enter answers its call; F turns the fixes on") || w.moveShort != "enter call" {
		t.Errorf("move %q (%q)", w.move, w.moveShort)
	}
	st.owned = true // the factory refuses an answer while the fixes are off
	if w = magnumWait(st, 9, clockOf(nil, screenNow)); w.calls == nil || w.move != "F turns the fixes on, then enter answers its call" || w.moveShort != "F fixes on" {
		t.Errorf("on a PR the factory fixes: move %q (%q), card %+v", w.move, w.moveShort, w.calls)
	}
	st.Calls = []FixerCall{{Item: "Rename the bucket in the console."}} // enter opens a card of items alone, whatever the fixes are
	if w = magnumWait(st, 9, clockOf(nil, screenNow)); w.calls == nil || !strings.HasPrefix(w.move, "enter shows the item it left you; F turns") {
		t.Errorf("a card of an item alone: move %q, card %+v", w.move, w.calls)
	}
}

// A thread magnum stopped arguing in waits on you beside the changes request
// that its row now leads with: the row and the list say both.
func TestChangesAskedForWhileFixIsOffNameTheStalemateToo(t *testing.T) {
	asked, yours := screenNow.Add(-90*time.Hour), fixwork.NewFixOff(screenNow.Add(-97*time.Hour), fixwork.OffOnScreen, "")
	st := PRState{Ref: PRRef{"example/shop", 9}, Found: true, DaemonUp: true, Watched: true, GHState: store.GHOpen, Head: prHead,
		State: store.PRReviewed, Stalemate: true, FixOff: true, OffBy: &yours, Gate: &store.ReviewGate{Decision: "CHANGES_REQUESTED", Complete: true,
			Opinions: []store.LatestReview{{Login: "rev-ann", State: "CHANGES_REQUESTED", SubmittedAt: &asked}}}}
	w := magnumWait(st, 9, clockOf(nil, screenNow))
	if w.on.What != "rev-ann asked for changes, and fixes are off; a thread magnum stopped arguing in is yours too" ||
		w.on.Short != "rev-ann asked for changes, fixes are off, a thread is yours too" {
		t.Errorf("the wait: %+v", w.on)
	}
	st.State, st.Attention, st.AttentionMsg = store.PRNeedsAttention, "judge_blocked", "judge blocked"
	if w = magnumWait(st, 9, clockOf(nil, screenNow)); !strings.HasSuffix(w.on.Short, ", a thread is yours too") {
		t.Errorf("in needs_attention: %+v", w.on)
	}
}

// A switch on a PR that went back to magnum after you asked is refused: the
// factory said that the fixes are off, and magnum went on fixing.
func TestASwitchOnAPRThatWentBackIsRefused(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.tick()
	h.tick()
	for name, c := range map[string]struct {
		owner *fixwork.FixOwner
		want  string
	}{
		"on its way back": {&fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt}, "example/shop#7 is returning to magnum: nothing was done; ask again when magnum has it"},
		"magnum's again":  {nil, "magnum fixes example/shop#7, not the factory any more: nothing was done; ask again"},
	} {
		fixes.mu.Lock()
		delete(fixes.owners, shopPR)
		if c.owner != nil {
			fixes.owners[shopPR] = *c.owner
		}
		fixes.mu.Unlock()
		if q := h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: fixwork.OffAtTerminal}); q.State != registry.RequestFailed || q.Result != c.want {
			t.Errorf("%s: %s %q, want %q", name, q.State, q.Result, c.want)
		}
	}
	if w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number); err != nil || w.FixOff != nil {
		t.Errorf("opt-out %+v, %v; want none", w.FixOff, err)
	}
}

// A session's --on puts back what it switched off, and nothing else: another
// session's pause stays, and yours does (TestASessionsFixOffNamesTheSession).
func TestASessionsFixOnLiftsItsOwnPauseAlone(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.tick()
	sessionOff(h)
	if q := h.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: "another"}); !strings.Contains(q.Result, "stay off") {
		t.Errorf("another session's --on: %q", q.Result)
	}
	if q := h.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: "PR shepherd"}); q.Result != "the factory fixes example/shop#7 again" {
		t.Errorf("its own --on: %q", q.Result)
	}
	if w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number); err != nil || w.FixOff != nil {
		t.Errorf("opt-out %+v, %v; want none", w.FixOff, err)
	}
}

// The tick that finds a session's fix off over takes a fix asked in the same
// tick: the switch-off ends before the requests are read.
func TestAFixAskedAsASessionsFixOffEndsIsTaken(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.tick()
	sessionOff(h)
	h.clock.Add(fixwork.FixOffSessionSpan)
	id, err := h.reg.EnqueueRequest(h.ctx, ReqFix, FixPayload{PRRef: shopPR})
	if err != nil {
		t.Fatal(err)
	}
	h.tick()
	if q := h.request(id); q.State != registry.RequestDone {
		t.Errorf("the fix: %s %q", q.State, q.Result)
	}
}

// A switch on a PR whose handover is not imported yet is refused: the import
// writes magnum's opt-out over it. A person's fix off was answered with yes
// there and lost.
func TestASwitchBeforeTheImportIsRefused(t *testing.T) {
	h, fixes := fixHarness(t)
	h.tick()
	fixes.handOver(shopPR)
	for _, dry := range []bool{true, false} { // a dry run says what the switch would
		q := h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: fixwork.OffAtTerminal, DryRun: dry})
		if want := "example/shop#7's records from magnum are not imported yet: ask again after the factory's next tick"; q.State != registry.RequestFailed || q.Result != want {
			t.Fatalf("fix --off before the import (dry run %v): %s %q, want %q", dry, q.State, q.Result, want)
		}
	}
	h.tick()
	if q := h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: fixwork.OffAtTerminal}); q.State != registry.RequestDone {
		t.Fatalf("fix --off after it: %s %q", q.State, q.Result)
	}
	h.tick()
	if w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number); err != nil || w.FixOff == nil || w.FixOff.Who() != "you (at a terminal)" {
		t.Errorf("opt-out %+v, %v; want yours", w.FixOff, err)
	}
}

// A session's fix off that ended between magnum's handover and the import is
// not imported, and holds no fix of magnum's back.
func TestTheImportLeavesASessionsFixOffThatIsOver(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	off := fixwork.NewFixOff(h.clock.Now().Add(-fixwork.FixOffSessionSpan), "cli", "PR shepherd")
	fixes.imports[shopPR] = FixImport{Off: &off, Held: &fixwork.HeldFix{At: flipAt.Add(-time.Minute), Head: headA, By: "magnum fix"}}
	h.tick()
	w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil || w.FixOff != nil || w.Phase == registry.PRWorkIdle {
		t.Fatalf("%v: opt-out %+v, phase %s; want none and the held fix taken", err, w.FixOff, w.Phase)
	}
}

// A session's --on lifts its own pause and not your `magnum abort`: the
// hold of autofix after your stop ends with your own --on alone, also when
// the session's pause is gone by then.
func TestASessionsFixOnKeepsYourStop(t *testing.T) {
	r := newLookRig(t)
	r.stopped()
	r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: "PR shepherd"})
	const on = "the factory's fixes of example/shop#7 were on"
	for _, c := range []struct {
		session   string
		dry, held bool
		want      string
	}{
		{"PR shepherd", false, true, "the factory fixes example/shop#7 again"},
		{"PR shepherd", false, true, on},
		{"", true, true, "dry run: " + on + "; would let autofix start a loop there again"},
		{"", false, false, on + "; autofix may start a loop there again"},
		{"", false, false, on},
	} {
		q := r.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: c.session, DryRun: c.dry})
		if held := r.ledger().Stopped != nil; q.Result != c.want || held != c.held {
			t.Fatalf("--on of %q: %q, your stop's hold stands: %v; want %q, %v", c.session, q.Result, held, c.want, c.held)
		}
	}
}

// A session's opt-out that is over holds nothing back in the tick that finds
// it so, before the next one's sweep: a fix, a second session's pause and
// the look's word each read it as gone.
func TestASessionsFixOffThatIsOverHoldsNothingInItsTick(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.tick()
	sessionOff(h)
	h.clock.Add(fixwork.FixOffSessionSpan) // no tick: the record still stands
	w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil || w.FixOff == nil {
		t.Fatalf("the record %+v, %v; want it there still", w.FixOff, err)
	}
	for _, dry := range []bool{true, false} { // the record ends once, with its event, and never by a dry run
		res, err := h.e.switchFix(h.ctx, FixSwitchPayload{PRRef: shopPR, Surface: "cli", Session: "another", DryRun: dry}, true)
		if want := map[bool]string{true: "dry run: would switch fix off for", false: "the factory no longer fixes"}[dry]; err != nil || !strings.HasPrefix(res, want) {
			t.Errorf("a second session's pause (dry run %v): %q, %v", dry, res, err)
		}
		w, _ := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
		evs := h.eventsWith("fix.on", `the agent session "PR shepherd" had switched its fixes off, and it was older than 1 hour`)
		if w.FixOff == nil || (w.FixOff.Session == "another") == dry || (len(evs) == 1) == dry {
			t.Errorf("dry run %v: opt-out %+v, %d fix.on", dry, w.FixOff, len(evs))
		}
	}
	if o := h.e.offNow(h.ctx, w); o == nil || o.Session != "another" { // w was read before the second session's
		t.Errorf("a decision on an older read of the work reads %+v, want the second session's", o)
	}
	h.clock.Add(fixwork.FixOffSessionSpan)
	w, _ = h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if o := h.e.offNow(h.ctx, w); o != nil {
		t.Errorf("a decision reads %+v", o)
	}
	if w, _ := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number); w.FixOff != nil {
		t.Errorf("opt-out %+v after it, want none", w.FixOff)
	}
}

// The check of the imports counts no session's opt-out that was over at the
// import: the import left it out and said so, and no record is lost.
func TestTheImportsCheckTakesASessionsFixOffThatIsOver(t *testing.T) {
	off := fixwork.NewFixOff(t0.Add(-fixwork.FixOffSessionSpan), "cli", "PR shepherd")
	r := importedRig(t, map[PRRef]FixImport{cartPR: {Off: &off}})
	if w := r.cart(); w.ImportedAt.IsZero() || w.FixOff != nil {
		t.Fatalf("imported %v, opt-out %+v; want none", w.ImportedAt, w.FixOff)
	}
	if evs := r.eventsWith("fix.imported", `no opt-out, since the agent session "PR shepherd"'s was over (it was older than 1 hour)`); len(evs) != 1 {
		t.Errorf("fix.imported %+v", r.events(0, "fix.imported"))
	}
	got, err := r.e.checkImports(r.ctx)
	if p, _ := importedPR(got, cartPR); err != nil || got.Differences != 0 || slices.Contains(p.Moved, "fix_off") {
		t.Errorf("%d differences, %v: %+v", got.Differences, err, got.PRs)
	}
}

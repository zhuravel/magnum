package factory

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The fix lane's alerts (fix_alerts.go): each toasts once while its PR's
// work waits on you for it, as a task's alert does, whether or not the PR
// has a task, and a restart neither loses nor repeats it.

const (
	// shopMergeReady is the shop PR's attention while the factory holds a
	// merge of its parent for your y (the reviewer's probe).
	shopMergeReady = "fix: merge ready: the fixer merged main and resolved 1 conflict"
	// shopCall is the shop PR's attention while the fixer left you a call.
	shopCall = "fix: 1 finding needs your call (2101 P1 app/models/offer.rb:42): /reports/fx-fixer.md"
	// shopLate is the look's alert that magnum's review of the shop PR's
	// head is late, in lookLate's words.
	shopLate = "example/shop#7 needs you: magnum's review of aaaaaaa is late: magnum has not reviewed aaaaaaa since 11:00 " +
		"https://github.com/example/shop/pull/7"
	// shopURL is the shop PR's page.
	shopURL = "https://github.com/example/shop/pull/7"
)

// fixToasts wires magnum's notifier on fakes (the alert rig's) into h after
// its build: the delivery reads every alert written so far, as a first
// start of a build that delivers does.
func (h *harness) fixToasts() *toastHerdr {
	h.t.Helper()
	toasts := &toastHerdr{}
	dedupe := storetest.Open(h.t, filepath.Join(h.t.TempDir(), "agents.db"))
	dedupe.Clock = h.clock.Now
	n := &notify.Notifier{Herdr: toasts, Store: dedupe, Enabled: true}
	h.deps.Notifier, h.e.d.Notifier = n, n
	h.e.alerts = h.e.newAlertDelivery(n)
	return toasts
}

// fixAlertRig is the alert rig on the fix lane's harness: magnum's registry
// (fixes) has the shop PR open at headA, reviewed there, and not handed
// over, so the lane's look leaves it alone; the factory has its work, idle,
// with no task; the lane's requests go to reqs.
type fixAlertRig struct {
	*alertRig
	fixes *fakeMagnumFixes
	reqs  *fakeMagnumRequests
}

func newFixAlertRig(t *testing.T) *fixAlertRig {
	t.Helper()
	h, fixes := fixHarness(t)
	r := &fixAlertRig{alertRig: &alertRig{harness: h, side: &toastHerdr{}}, fixes: fixes, reqs: &fakeMagnumRequests{fixes: fixes}}
	h.deps.MagnumRequests, h.e.d.MagnumRequests = r.reqs, r.reqs
	r.toasts = h.fixToasts()
	r.seams()
	fixes.setCI(func(c *FixCIPR) {
		*c = FixCIPR{Found: true, Repo: store.Repo{Owner: "example", Name: "shop", DefaultBranch: "master"},
			PR: store.PR{Number: 7, URL: shopURL, HeadSHA: headA, ReviewedSHA: new(headA), HeadRef: new("fix-totals"), BaseRef: new("master"),
				GHState: store.GHOpen, State: store.PRReviewed}}
	})
	if _, err := h.reg.EnsurePRWork(h.ctx, shopPR.Repo, shopPR.Number); err != nil {
		t.Fatal(err)
	}
	return r
}

// shop is the shop PR's work as the registry has it.
func (r *fixAlertRig) shop() registry.PRWork {
	r.t.Helper()
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

// update changes the shop PR's work as edit says.
func (r *fixAlertRig) update(edit func(u *registry.PRWorkUpdate)) {
	r.t.Helper()
	if err := r.reg.UpdatePRWork(r.ctx, r.shop().ID, nil, "", edit); err != nil {
		r.t.Fatal(err)
	}
}

// drops are the drop events of every alert, of the daemon and of task id.
func (r *fixAlertRig) drops(id int64) []string {
	r.t.Helper()
	out := r.texts(0, alertDropped)
	if id != 0 {
		out = append(out, r.texts(id, alertDropped)...)
	}
	return out
}

// The bug of the switch day (the reviewer's P2-1): every alert of the fix
// lane was dropped at its first due flush ("it no longer waits on you"), so
// a PR the factory fixes reached you on the board alone. A held merge's
// "merge ready" (raiseAgain's words, as the probe wrote them) toasts once,
// 2 minutes after it, while the PR's work waits on you: for a PR with no
// task (a PR magnum handed over) and for a published task's PR alike. The
// toast counts the PR (one needs you, not "0 needs you") and names it by
// its key and its short wait.
func TestAFixLaneAlertToastsOnceWhileItsPRWaitsOnYou(t *testing.T) {
	for _, c := range []struct {
		name  string
		state string // "" for no task
	}{{"no task", ""}, {"published task", registry.TaskPublished}} {
		t.Run(c.name, func(t *testing.T) {
			r := newFixAlertRig(t)
			if c.state != "" {
				task := r.task("PR-12500", c.state, "publish")
				r.update(func(u *registry.PRWorkUpdate) { u.Task(task.ID) })
			}
			w := r.shop()
			r.e.raiseAgain(r.ctx, w, shopMergeReady)
			r.tick()
			r.after(time.Minute)
			r.wantToasts("within the 2 minutes")
			r.after(time.Minute)
			if got := r.drops(w.TaskID); len(got) > 0 {
				t.Errorf("dropped: %q", got)
			}
			want := shownToast{"factory: 1 needs you", "example/shop#7 merge ready"}
			r.wantToasts("after the 2 minutes", want)
			r.after(10 * time.Minute)
			r.wantToasts("10 minutes later", want)
		})
	}
}

// An alert of the fix lane whose attention was lifted before the 2 minutes
// (liftHeld: magnum asked to lift it, the loop's record says so) no longer
// waits on you: it is dropped, with its event, and never toasts.
func TestAFixLaneAlertWhoseAttentionWasLiftedIsDropped(t *testing.T) {
	r := newFixAlertRig(t)
	r.e.raiseAgain(r.ctx, r.shop(), shopMergeReady)
	r.tick()
	r.e.liftHeld(r.ctx, r.shop())
	r.after(2 * time.Minute)
	r.wantToasts("after the lift")
	if got := r.drops(0); len(got) != 1 || !strings.HasPrefix(got[0], "example/shop#7 ") || !strings.HasSuffix(got[0], ": dropped, it no longer waits on you") {
		t.Errorf("dropped %q, want the shop PR's alert", got)
	}
}

// A restart between an alert of the fix lane and its due flush still gives
// one toast: the delivery reads the alert again from its event, and finds
// its PR's work from the alert's words.
func TestAFixLaneAlertToastsOnceAcrossARestart(t *testing.T) {
	r := newFixAlertRig(t)
	r.e.raiseAgain(r.ctx, r.shop(), shopMergeReady)
	r.tick()
	r.after(time.Minute)
	r.restart()
	r.tick() // the restarted delivery reads it again, and waits the 2 minutes from here
	r.after(2 * time.Minute)
	want := shownToast{"factory: 1 needs you", "example/shop#7 merge ready"}
	r.wantToasts("after the restart", want)
	r.restart()
	r.after(10 * time.Minute)
	r.wantToasts("after a second restart", want)
}

// An alert of the fix lane whose words name no work the factory can read
// (here a key the scrub masked as a host) is delivered, never dropped.
func TestAFixLaneAlertWhoseWorkCannotBeReadIsDelivered(t *testing.T) {
	r := newFixAlertRig(t)
	r.e.alert(r.ctx, 0, "example/shop.io#7 needs you: "+shopMergeReady)
	r.tick()
	r.after(2 * time.Minute)
	r.wantToasts("after the 2 minutes", shownToast{"factory: 1 needs you", "example/<host>#7 merge ready"})
}

// The toast counts each PR that waits on you once, by its key, beside the
// tasks that do: a task's questions and two alerts of the shop PR (its
// call, and magnum's late review of its head) are 2 needs you. A call's
// line is the PR's key and "your call".
func TestAToastCountsAPRThatWaitsOnYouOnceBesideTheTasks(t *testing.T) {
	r := newFixAlertRig(t)
	r.needsYou("PR-12345", "3 questions before coding")
	r.e.raiseAgain(r.ctx, r.shop(), shopCall)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.ReviewedSHA = new(headB) })
	r.e.alert(r.ctx, 0, shopLate)
	r.tick()
	r.after(2 * time.Minute)
	r.wantToasts("after the 2 minutes", shownToast{"factory: 2 need you", "PR-12345 questions · example/shop#7 your call · example/shop#7 review late"})
}

// The live case of 2026-12-09: a toast counted 2 and named only the new
// one. A toast names what waits from before beside its new lines ("+1 from
// before (PR-12345 questions)"), and needs.json lists the very items it
// counts: the task by its id and the PR by its key, each with its line,
// short wait, words, the fixer's report of the held PR and since when it
// waits. A restart keeps the PR toasted before among them, and a wait that
// no longer stands leaves the list.
func TestAToastNamesWhatWaitsFromBeforeAndNeedsJSONListsWhatItCounts(t *testing.T) {
	r := newFixAlertRig(t)
	task := r.needsYou("PR-12345", "3 questions before coding")
	r.tick()
	r.after(2 * time.Minute)
	first := shownToast{"factory: 1 needs you", "PR-12345 questions"}
	r.wantToasts("the task's questions", first)

	w := r.shop()
	l := r.e.loopOf(w)
	l.Report = "/reports/fx-fixer.md"
	if err := r.e.writeLoop(w, l); err != nil {
		t.Fatal(err)
	}
	r.e.raiseAgain(r.ctx, w, shopCall)
	r.tick()
	r.after(2 * time.Minute)
	second := shownToast{"factory: 2 need you", "example/shop#7 your call · +1 from before (PR-12345 questions)"}
	r.wantToasts("the PR's call", first, second)

	wantNeeds := func(why string, keys ...string) []NeedItem {
		t.Helper()
		rec, ok, err := ReadNeeds(r.layout)
		if err != nil || !ok || rec.PID != os.Getpid() || rec.At.IsZero() {
			t.Fatalf("%s: needs.json %+v (%v, %v), want this daemon's record", why, rec, ok, err)
		}
		var got []string
		for _, it := range rec.Items {
			got = append(got, it.Key)
		}
		if !slices.Equal(got, keys) {
			t.Fatalf("%s: needs.json's keys %q, want %q", why, got, keys)
		}
		return rec.Items
	}
	taskKey := strconv.FormatInt(task.ID, 10)
	items := wantNeeds("after the toasts", taskKey, "example/shop#7")
	if it := items[0]; it.Kind != NeedTask || it.Line != "PR-12345 questions" || it.Wait != "questions" ||
		it.Words != "PR-12345: you: 3 questions before coding" || it.Task != task.ID || it.Repo != task.Repo || it.Report != "" ||
		it.Since.IsZero() || it.Since.After(items[1].Since) {
		t.Fatalf("the task's item %+v", it)
	}
	if it := items[1]; it.Kind != NeedPR || it.Line != "example/shop#7 your call" || it.Wait != "your call" ||
		it.Words != "example/shop#7 needs you: "+shopCall || it.Report != "/reports/fx-fixer.md" || it.Repo != "example/shop" ||
		it.PR != 7 || it.Task != 0 || it.Since.IsZero() {
		t.Fatalf("the PR's item %+v", it)
	}

	r.restart()
	r.tick()
	wantNeeds("after a restart", taskKey, "example/shop#7")
	r.needsYou("PR-12346", "1 question before coding")
	r.tick()
	r.after(2 * time.Minute)
	r.wantToasts("a new wait after the restart", first, second,
		shownToast{"factory: 3 need you", "PR-12346 questions · +2 from before (PR-12345 questions, example/shop#7 your call)"})

	r.e.liftHeld(r.ctx, r.shop())
	r.tick()
	if items := wantNeeds("after the PR's call was lifted", taskKey, strconv.FormatInt(task.ID+1, 10)); items[1].Line != "PR-12346 questions" {
		t.Fatalf("the new task's item %+v", items[1])
	}
}

// News of the fix lane (the merge of the parent, a loop that ended before
// its fixer's turn, the CI fix's end) waits on nobody: it toasts while its
// PR is open in magnum's registry and no loop began on its work since,
// counted as no needs you, and goes in silence otherwise.
func TestFixLaneNewsToastsWhileItsPRIsOpenAndNoLoopBeganSince(t *testing.T) {
	news := "merged the parent of example/shop#7: merged master at c0c0c0c with no conflict: the head is d3d3d3d"
	t.Run("open", func(t *testing.T) {
		r := newFixAlertRig(t)
		r.e.alert(r.ctx, 0, news)
		r.e.alert(r.ctx, 0, "example/shop#7: the CI fix ends: the CI fix found nothing to fix")
		r.e.alert(r.ctx, 0, "example/shop#7: the fix loop ended before its fixer's turn: its checkout cannot be claimed")
		r.tick()
		r.after(2 * time.Minute)
		r.wantToasts("after the 2 minutes", shownToast{"factory: nothing needs you",
			"example/shop#7 merged the parent · example/shop#7 CI fix ended · example/shop#7 fix failed"})
	})
	for _, c := range []struct {
		name string
		move func(r *fixAlertRig)
	}{
		{"its PR closed", func(r *fixAlertRig) { r.fixes.setCI(func(c *FixCIPR) { c.PR.GHState = store.GHClosed }) }},
		{"a loop began", func(r *fixAlertRig) {
			if err := r.e.beginLoop(r.shop(), "you", nil); err != nil {
				r.t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newFixAlertRig(t)
			r.e.alert(r.ctx, 0, news)
			r.tick()
			r.clock.Add(time.Second)
			c.move(r)
			r.after(2 * time.Minute)
			r.wantToasts("after the 2 minutes")
			if got := r.drops(0); len(got) != 0 {
				t.Errorf("drop events %q, want news gone in silence", got)
			}
		})
	}
}

// The look's raise of what loops left you toasts while the look's record
// still has it raised in the alert's words; the line says the items left.
func TestTheLooksRaiseToastsWhileItStands(t *testing.T) {
	const msg = "fix: 1 item the fixer left needs you: " + shopURL + "#discussion_r2101"
	for _, c := range []struct {
		name   string
		raised bool
	}{{"raised", true}, {"lifted", false}} {
		t.Run(c.name, func(t *testing.T) {
			r := newFixAlertRig(t)
			r.update(func(u *registry.PRWorkUpdate) {
				u.Ledger(fixwork.Ledger{Raised: []string{"thread:2101"}, RaisedMsg: msg})
			})
			r.e.alert(r.ctx, 0, "example/shop#7 needs you: "+strings.TrimPrefix(msg, "fix: "))
			r.tick()
			if !c.raised {
				r.update(func(u *registry.PRWorkUpdate) { u.Ledger(fixwork.Ledger{}) })
			}
			r.after(2 * time.Minute)
			if !c.raised {
				r.wantToasts("after the lift")
				return
			}
			r.wantToasts("after the 2 minutes", shownToast{"factory: 1 needs you", "example/shop#7 items left"})
		})
	}
}

// magnum's late review of a head toasts while that head is still the PR's
// and magnum still has no review of it.
func TestALateReviewOfMagnumsToastsWhileTheHeadWaits(t *testing.T) {
	for _, c := range []struct {
		name string
		move func(r *fixAlertRig)
		want []shownToast
	}{
		{"late", nil, []shownToast{{"factory: 1 needs you", "example/shop#7 review late"}}},
		{"reviewed since", func(r *fixAlertRig) { r.fixes.setCI(func(c *FixCIPR) { c.PR.ReviewedSHA = new(headA) }) }, nil},
		{"a new head", func(r *fixAlertRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA, c.PR.ReviewedSHA = headB, new(headA) })
		}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newFixAlertRig(t)
			r.fixes.setCI(func(c *FixCIPR) { c.PR.ReviewedSHA = new(headB) })
			r.e.alert(r.ctx, 0, shopLate)
			r.tick()
			if c.move != nil {
				c.move(r)
			}
			r.after(2 * time.Minute)
			r.wantToasts("after the 2 minutes", c.want...)
		})
	}
}

// The push of a held merge that pushed nothing, the merge still held for
// P, toasts beside the merge's "merge ready" while the work is held and
// its held record stands: the PR counts once.
func TestAHeldPushThatPushedNothingToastsWhileTheMergeIsHeld(t *testing.T) {
	r := holdMerged(t)
	toasts := r.fixToasts()
	asked := r.heldPlan().Asked
	r.pushes.mu.Lock()
	r.pushes.workflowsErr = identity.ErrWorkflowsNotGranted
	r.pushes.mu.Unlock()
	if q := r.heldY(asked); q.State != registry.RequestDone {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	r.clock.Add(2 * time.Minute)
	r.tick()
	want := []shownToast{{"factory: 1 needs you", "example/shop#7 merge ready · example/shop#7 push failed"}}
	if got := toasts.shown(); !slices.Equal(got, want) {
		t.Errorf("toasts %q, want %q", got, want)
	}
}

// The guard of d3's dry run (the reviewer's report): a dry run of
// merge-parent on a held merge drops nothing, so its "merge ready" alert
// toasts and the PR's attention stays the merge's.
func TestADryRunOfMergeParentKeepsTheHeldMergesAlertAndAttention(t *testing.T) {
	r := holdMerged(t)
	toasts := r.fixToasts()
	before := len(r.reqs.attentions(t))
	if plan := r.heldPlan(); plan.Asked.Merge != fixerMerge {
		t.Fatalf("the plan = %+v, want the held merge's push", plan)
	}
	r.tick()
	r.clock.Add(2 * time.Minute)
	r.tick()
	want := []shownToast{{"factory: 1 needs you", "example/shop#7 merge ready"}}
	if got := toasts.shown(); !slices.Equal(got, want) {
		t.Errorf("toasts %q, want %q", got, want)
	}
	if got := r.events(0, alertDropped); len(got) != 0 {
		t.Errorf("dropped %+v", got)
	}
	if a := r.lastAttention(); len(r.reqs.attentions(t)) != before || !a.Raise || a.Why != heldAttention {
		t.Errorf("attention %+v (%d requests, %d before), want the merge's raise alone", a, len(r.reqs.attentions(t)), before)
	}
}

// A fixer's dialog toasts while the work is at work on that run and the
// runtime says its pane is still blocked; one answered (the pane no longer
// blocked) before the 2 minutes is dropped.
func TestAFixersDialogToastsWhileItsPaneIsBlocked(t *testing.T) {
	for _, c := range []struct {
		name     string
		answered bool
		want     []shownToast
	}{
		{"blocked", false, []shownToast{{"factory: 1 needs you", "example/shop#7 fixer dialog"}}},
		{"answered", true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newFixAlertRig(t)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.blocked(run, true)
			r.rt.mu.Lock()
			r.rt.events = []runtime.Event{{Work: w.ID, Role: "fx-fixer", RunID: run, Kind: runtime.EventBlocked, Reason: "dialog: Press enter to confirm"}}
			r.rt.mu.Unlock()
			r.e.observe(r.ctx)
			r.rt.mu.Lock()
			r.rt.events = nil
			r.rt.mu.Unlock()
			r.tick()
			if c.answered {
				r.blocked(run, false)
			}
			r.after(2 * time.Minute)
			r.wantToasts("after the 2 minutes", c.want...)
			if got := r.shop().Phase; got != registry.PRWorkFixing {
				t.Errorf("the loop is %s, want still at work", got)
			}
		})
	}
}

// blocked has the runtime say run's pane is blocked, or no longer.
func (r *fixAlertRig) blocked(run string, on bool) {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	st := r.rt.fixer.runs[run]
	st.Blocked = on
	r.rt.fixer.runs[run] = st
}

// Each alert of the fix lane, in the words its call site writes, gives back
// its PR's work, its kind and its toast's line; a task's and the factory's
// own alerts are no fix lane's.
func TestEachFixLaneAlertGivesBackItsWork(t *testing.T) {
	r := newFixAlertRig(t)
	work := r.shop()
	for _, c := range []struct {
		site, text string
		kind       fixAlertKind
		line       string
	}{
		{"fix_loop.go endFixLoop", "example/shop#7 needs you: " + shopCall, fixAlertHeld, "example/shop#7 your call"},
		{"fix_held_merge.go raiseAgain", "example/shop#7 needs you: fix: merge dropped: magnum dropped fx-fixer's held merge d3d3d3d of master " +
			"at c0c0c0c: master moved on GitHub from c0c0c0c to d1d1d1d; P merges the parent again", fixAlertHeld, "example/shop#7 merge dropped"},
		{"fix_held_push.go heldPushEnd, kept", "example/shop#7: the merge of master at c0c0c0c brings its workflow changes (2 files): needs " +
			"Workflows on the App (fixer-app[bot] lacks it): nothing was pushed", fixAlertHeldPush, "example/shop#7 push failed"},
		{"fix_held_push.go heldPushEnd, panicked", "example/shop#7: the push of the held merge panicked: boom; the merge stays held, and P asks " +
			"its push again", fixAlertHeldPush, "example/shop#7 push failed"},
		{"fix_held_push.go heldPushEnd, dropped", "example/shop#7: refs/magnum/factory-held/1 no longer holds the merge d3d3d3d; magnum dropped " +
			"the held merge: nothing was pushed", fixAlertNews, "example/shop#7 merge dropped"},
		{"fix_open_needs.go lookRaised", "example/shop#7 needs you: 1 item the fixer left needs you: " + shopURL + "#discussion_r2101",
			fixAlertLook, "example/shop#7 items left"},
		{"fix_open_needs.go lookLate", shopLate, fixAlertLate, "example/shop#7 review late"},
		{"fix_session.go fixObserved", "example/shop#7: its fixer (fx-fixer, run r-7) waits on a dialog the factory does not answer: Press " +
			"enter to confirm; answer it in the fixer's pane, in the factory's herdr session, or stop its loop", fixAlertDialog,
			"example/shop#7 fixer dialog"},
		{"fix_session.go failFix", "example/shop#7: the fix loop ended before its fixer's turn: its checkout cannot be claimed", fixAlertNews,
			"example/shop#7 fix failed"},
		{"fix_held_merge.go heldPushed", "merged the parent of example/shop#7: magnum pushed fx-fixer's merge d3d3d3d into example/shop#7",
			fixAlertNews, "example/shop#7 merged the parent"},
		{"fix_ci.go endCIFix", "example/shop#7: the CI fix ends: the CI fix found nothing to fix", fixAlertNews, "example/shop#7 CI fix ended"},
		{"fix_start.go, no fixer", "example/shop#7: no fixer starts: no fix role", fixAlertNews, "example/shop#7 no fixer starts"},
		{"fix_start.go, dropped", "example/shop#7: fix dropped: the head moved", fixAlertNews, "example/shop#7 fix dropped"},
	} {
		a, ok := readFixAlert(c.text)
		if !ok {
			t.Errorf("%s: %q is no fix lane's alert", c.site, c.text)
			continue
		}
		w, err := r.reg.PRWorkOf(r.ctx, a.repo, a.number)
		if err != nil || w.ID != work.ID {
			t.Errorf("%s: the work %+v (%v), want %d", c.site, w, err, work.ID)
		}
		if a.kind != c.kind || a.line() != c.line {
			t.Errorf("%s: kind %d, line %q; want %d, %q", c.site, a.kind, a.line(), c.kind, c.line)
		}
	}
	if a, _ := readFixAlert(shopLate); a.head != "aaaaaaa" {
		t.Errorf("the late review's head %q", a.head)
	}
	if a, _ := readFixAlert("example/shop#7: its fixer (fx-fixer, run r-7) waits on a dialog the factory does not answer: x"); a.run != "r-7" {
		t.Errorf("the dialog's run %q", a.run)
	}
	for _, text := range []string{"PR-12345: you: 3 questions before coding", "task 12: needs you: the plan", "factory: you: the disk is full",
		"PR-12345: the factory heals a check by itself: rubocop"} {
		if a, ok := readFixAlert(text); ok {
			t.Errorf("%q read as the fix lane's: %+v", text, a)
		}
	}
}

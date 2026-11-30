package factory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// decisionsOf are task id's decisions.
func (r *readyRig) decisionsOf(id int64) []registry.Decision {
	r.t.Helper()
	ds, err := r.reg.Decisions(r.ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return ds
}

// failCheckAt records a check of the factory's that failed at head on task
// id: its card then recommends a send back (readyRecommendation).
func (r *readyRig) failCheckAt(id int64, head string) {
	r.t.Helper()
	if _, err := r.reg.RecordCheck(r.ctx, registry.Check{TaskID: id, HeadSHA: head, Kind: "lint", Result: registry.CheckFail, Source: "factory",
		Command: "rubocop", Exit: 1}); err != nil {
		r.t.Fatal(err)
	}
}

// waitsAtCard runs n ticks and fails unless task id still waits on you at
// its ready card with no decision and nothing pushed.
func (r *readyRig) waitsAtCard(id int64, n int, why string) {
	r.t.Helper()
	r.run(n, nil)
	got := r.reload(id)
	if got.State != registry.TaskNeedsYou || !strings.HasPrefix(got.WaitsWhat, readyWait) {
		r.t.Fatalf("%s: task %s at %s waits %q, want it at its card", why, got.State, got.Stage, got.WaitsWhat)
	}
	if ds := r.decisionsOf(id); len(ds) != 0 || r.remoteHead(got.Branch) != "" || len(r.gh.createCalls()) != 0 {
		r.t.Fatalf("%s: decisions %+v, %d PRs opened: want nothing pushed", why, ds, len(r.gh.createCalls()))
	}
}

// With [factory] push_when_recommended on, a card the factory recommends
// pushing is pushed at the next tick with no input of yours, once: the
// decision is bound to the card and records the rule's surface (ByRule, the
// factory's ChoicePush), the task's history and its ready event say the
// factory pushed it by your standing rule, and once the PR opens an alert
// (news, never a wait on you) names it. Mutant: the key ignored
// (TestWithTheKeyOffEveryCardWaitsForYourY).
func TestYourStandingRulePushesACardThatRecommendsPushOnce(t *testing.T) {
	r := newReadyRig(t)
	r.cfg.Factory.PushWhenRecommended = true
	task, head := r.toCard("PR-12951")
	c := r.card(task.ID)
	if got := r.reload(task.ID); got.State != registry.TaskNeedsYou || !strings.HasPrefix(got.WaitsWhat, readyWait) {
		t.Fatalf("task %s waits %q, want the card drawn, waiting a tick", got.State, got.WaitsWhat)
	}
	if ds := r.decisionsOf(task.ID); len(ds) != 0 {
		t.Fatalf("decisions %+v at the card's own tick, want none before the next", ds)
	}
	r.run(6, func() bool { return r.reload(task.ID).State == registry.TaskPublished }) // the next tick pushes, and the publish follows
	got := r.reload(task.ID)
	if got.State != registry.TaskPublished || r.remoteHead(got.RemoteBranch) != head {
		t.Fatalf("task %s waits %q, its branch on origin at %s; want it published at %s", got.State, got.WaitsWhat,
			short(r.remoteHead(got.RemoteBranch)), short(head))
	}
	ds := r.decisionsOf(task.ID)
	if len(ds) != 1 || !ds[0].ByRule() || ds[0].Choice != ChoicePush || ds[0].HeadSHA != c.Head || ds[0].ReportHash != c.ReportHash ||
		ds[0].DiffHash != c.DiffHash || !ds[0].RecommendationShown || !ds[0].RecommendationFollowed || !ds[0].Shown.IsZero() {
		t.Fatalf("decisions %+v, want one push by the rule, bound to card %d", ds, c.Revision)
	}
	if ins, err := r.reg.Inputs(r.ctx, task.ID); err != nil || slices.ContainsFunc(ins, func(in registry.Input) bool {
		return in.Kind == registry.InputDecision
	}) {
		t.Fatalf("inputs %+v (%v): the rule's push is no input of yours", ins, err)
	}
	if !slices.ContainsFunc(r.eventTexts(task.ID, "ready"), func(s string) bool {
		return strings.Contains(s, "pushed card 1 by your standing rule") && strings.Contains(s, "with no input of yours") &&
			strings.Contains(s, short(head))
	}) {
		t.Errorf("ready events %q, want the rule's push named", r.eventTexts(task.ID, "ready"))
	}
	pr := "example/shop#" + strconv.Itoa(got.PRNumber)
	if alerts := r.eventTexts(task.ID, "alert"); !slices.ContainsFunc(alerts, func(s string) bool {
		return strings.HasPrefix(s, "PR-12951: "+rulePushAlert+pr+" is open, ready for review, at "+short(head)+" (card 1)")
	}) {
		t.Errorf("alerts %q, want one naming %s as pushed by your standing rule", alerts, pr)
	}
	spans, err := r.reg.Spans(r.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(spans, func(s registry.Span) bool { return strings.HasPrefix(s.Reason, "pushed card 1 by your standing rule") }) ||
		!slices.ContainsFunc(spans, func(s registry.Span) bool {
			return s.Reason == "published #"+strconv.Itoa(got.PRNumber)+" at "+short(head)+" by your standing rule"
		}) {
		t.Errorf("the task's history %+v, want the rule's push and the publish named", spans)
	}
	r.run(3, nil)
	if ds := r.decisionsOf(task.ID); len(ds) != 1 || len(r.gh.createCalls()) != 1 {
		t.Fatalf("decisions %+v, %d PRs opened after more ticks, want the one push", ds, len(r.gh.createCalls()))
	}
}

// With the key off a card waits for your y, as before the rule: the
// factory pushes nothing, whatever its card recommends. Mutant: the key
// ignored.
func TestWithTheKeyOffEveryCardWaitsForYourY(t *testing.T) {
	r := newReadyRig(t)
	task, _ := r.toCard("PR-12952")
	if choice, _ := ReadyRecommendation(r.ctx, r.reg, r.reload(task.ID), r.card(task.ID)); choice != ChoicePush {
		t.Fatalf("the card recommends %q, want push", choice)
	}
	r.waitsAtCard(task.ID, 4, "the key off")
}

// A card that recommends anything but push waits for you with the key on:
// a check of the factory's that failed at its head makes it recommend a
// send back. Mutant: the recommendation not checked.
func TestYourStandingRuleNeverPushesACardThatRecommendsASendBack(t *testing.T) {
	r := newReadyRig(t)
	task, head := r.toCard("PR-12953")
	r.failCheckAt(task.ID, head)
	r.cfg.Factory.PushWhenRecommended = true
	if choice, _ := ReadyRecommendation(r.ctx, r.reg, r.reload(task.ID), r.card(task.ID)); choice != ChoiceSendBack {
		t.Fatalf("the card recommends %q, want a send back", choice)
	}
	r.waitsAtCard(task.ID, 4, "a card that recommends a send back")
}

// A stacked task's card waits while the task it is stacked on is not
// pushed (the stack's refusal: the card offers no push), even with the
// key on and its own card recommending push. The task below's card
// recommends a send back here, so it is not pushed either.
func TestYourStandingRuleNeverPushesAStackedCardTheStackHoldsBack(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12954", "PR-12955", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)
	r.failCheckAt(a.ID, aHead)
	r.cfg.Factory.PushWhenRecommended = true
	bt := r.reload(b.ID)
	if choice, _ := ReadyRecommendation(r.ctx, r.reg, bt, r.card(b.ID)); choice != ChoicePush {
		t.Fatalf("B's card recommends %q, want push: the stack alone holds it back", choice)
	}
	tasks, err := r.reg.Tasks(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, noPush := ReadyFlags(r.layout, r.cfg, tasks, bt, r.card(b.ID)); !strings.Contains(noPush, "PR-12954") {
		t.Fatalf("B's card offers push (%q), want it held back by the stack", noPush)
	}
	r.waitsAtCard(b.ID, 4, "a stacked card the stack holds back")
	if ds := r.decisionsOf(a.ID); len(ds) != 0 {
		t.Fatalf("A's decisions %+v, want none: its card recommends a send back", ds)
	}
}

// A card whose branch moved after it was drawn (a commit in the copy) is
// never pushed by the rule: the push is bound to the card's head, so it is
// refused as your push would be, the card is drawn again, and the moved
// head goes back through its checks to a new card, which gets the rule's
// turn then. Mutant: the head not bound.
func TestYourStandingRuleNeverPushesACardWhoseHeadMovedSince(t *testing.T) {
	r := newReadyRig(t)
	task, head := r.toCard("PR-12956")
	moved := r.commit("PR-12956 a commit after the card", map[string]string{"app/notes.rb": "class Note; end\n"})
	r.cfg.Factory.PushWhenRecommended = true
	r.run(3, func() bool { return len(r.rt.promptsTo("fx-writer")) > 1 })
	got := r.reload(task.ID)
	if ds := r.decisionsOf(task.ID); len(ds) != 0 || r.remoteHead(task.Branch) != "" || len(r.gh.createCalls()) != 0 {
		t.Fatalf("decisions %+v, %d PRs opened: the card at %s was pushed after the branch moved to %s", ds, len(r.gh.createCalls()),
			short(head), short(moved))
	}
	if got.Stage != "coding" {
		t.Fatalf("task %s at %s waits %q, want it back at coding for a new card at %s", got.State, got.Stage, got.WaitsWhat, short(moved))
	}
	if !slices.ContainsFunc(r.eventTexts(task.ID, "ready"), func(s string) bool {
		return strings.Contains(s, "your standing rule pushed no card 1: the branch changed after you read it")
	}) {
		t.Errorf("ready events %q, want the rule's refusal said", r.eventTexts(task.ID, "ready"))
	}
}

// A card with a question of the task open, or one a decision is bound to
// already (yours, or the rule's once), is not the rule's: RuleRefusal says
// why, and the card waits for you. Mutants: the question not checked, the
// decision not checked.
func TestYourStandingRuleLeavesACardWithAnOpenQuestionOrADecision(t *testing.T) {
	r := newReadyRig(t)
	task, _ := r.toCard("PR-12959")
	r.cfg.Factory.PushWhenRecommended = true
	c := r.card(task.ID)
	qs, err := r.reg.Questions(r.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	rev := 1
	for _, q := range qs {
		rev = max(rev, q.Revision+1)
	}
	if err := r.reg.ReplaceQuestions(r.ctx, task.ID, rev, []registry.Question{{Text: "Should archived campaigns copy too?",
		Options: []registry.Option{{Label: "yes"}, {Label: "no"}}, Recommended: 1}}); err != nil {
		t.Fatal(err)
	}
	if why := RuleRefusal(r.ctx, r.reg, r.layout, true, r.reload(task.ID), c, ""); why != "a question of the task is open" {
		t.Errorf("the rule's refusal with a question open: %q", why)
	}
	r.waitsAtCard(task.ID, 3, "a question open")

	r2 := newReadyRig(t)
	task2, _ := r2.toCard("PR-12960")
	r2.cfg.Factory.PushWhenRecommended = true
	c2 := r2.card(task2.ID)
	if err := r2.reg.RecordDecision(r2.ctx, registry.Decision{TaskID: task2.ID, Kind: "ready_push", Choice: ChoiceSendBack, Note: "scope",
		HeadSHA: c2.Head, ReportHash: c2.ReportHash, DiffHash: c2.DiffHash}); err != nil {
		t.Fatal(err)
	}
	if why := RuleRefusal(r2.ctx, r2.reg, r2.layout, true, r2.reload(task2.ID), c2, ""); why != "card 1 was decided already" {
		t.Errorf("the rule's refusal of a decided card: %q", why)
	}
	r2.run(3, nil)
	if ds := r2.decisionsOf(task2.ID); len(ds) != 1 || ds[0].ByRule() || len(r2.gh.createCalls()) != 0 {
		t.Fatalf("decisions %+v, %d PRs opened: want the decided card left alone", ds, len(r2.gh.createCalls()))
	}
}

// The rule's surface is the factory's own: a request that names it is
// refused, and nothing is decided. Nor does a request's reason pass as the
// rule's mark in a decision's note: a push or a drop takes no reason (no
// sender gives one), and a send back's reason may not be the rule's word.
// Mutant: the reason's refusal removed (the push with reason rule records
// a push that reads as the rule's).
func TestADecideRequestCannotTakeTheRulesSurface(t *testing.T) {
	r := newReadyRig(t)
	task, _ := r.toCard("PR-12957")
	c := r.card(task.ID)
	bound := DecidePayload{TaskID: task.ID, HeadSHA: c.Head, ReportHash: c.ReportHash, DiffHash: c.DiffHash, Surface: "cli"}
	for _, tc := range []struct {
		name, choice, reason, note, want string
		surface                          string
	}{
		{"the rule's surface", ChoicePush, "", "", "is the factory's own", SurfaceRule},
		{"a push with the rule's word", ChoicePush, registry.DecidedByRule, "", `a push takes no reason, not "rule"`, "cli"},
		{"a drop with a reason", ChoiceDrop, "scope", "", `a drop takes no reason, not "scope"`, "cli"},
		{"a send back with the rule's word", ChoiceSendBack, registry.DecidedByRule, "keep archived campaigns out",
			`the reason "rule" is the mark of your standing rule's push`, "cli"},
	} {
		p := bound
		p.Choice, p.Reason, p.Note, p.Surface = tc.choice, tc.reason, tc.note, tc.surface
		if q := r.decideWith(p); q.State != registry.RequestFailed || !strings.Contains(q.Result, tc.want) {
			t.Errorf("%s: %s %q, want it refused naming %q", tc.name, q.State, q.Result, tc.want)
		}
		if ds := r.decisionsOf(task.ID); len(ds) != 0 {
			t.Fatalf("%s: decisions %+v, want none", tc.name, ds)
		}
	}
}

// With the key on, the rule pushes nothing while the factory is paused or
// drains in any way: under `magnum factory install --drain` (its drainer
// alive), a card gets no decision and waits at its card, and once the drain
// lifts on a daemon whose key is off nothing is pushed; under a drain for a
// reboot and under `magnum pause`, no decision either. A push the rule
// decided before would stand, as your y does: the next daemon publishes it.
// Mutants, each killed alone: the pause not checked, the drains not checked.
func TestYourStandingRulePushesNothingWhileTheFactoryIsPausedOrDrains(t *testing.T) {
	t.Run("install's drain, then the key off", func(t *testing.T) {
		r := newReadyRig(t)
		task, _ := r.toCard("PR-12962")
		r.e.drainerAlive = func(Drain) bool { return true }
		value := r.installDrain(os.Getpid())
		r.cfg.Factory.PushWhenRecommended = true
		r.waitsAtCard(task.ID, 3, "under install's drain")
		if err := LiftDrain(r.layout, value); err != nil {
			t.Fatal(err)
		}
		r.cfg.Factory.PushWhenRecommended = false // the next daemon's config: you turned the rule off before the install
		r.waitsAtCard(task.ID, 3, "the drain lifted with the key off")
	})
	t.Run("a reboot's drain", func(t *testing.T) {
		r := newReadyRig(t)
		task, _ := r.toCard("PR-12963")
		r.rebootDrain(92, engine.DrainUntilBoot, factoryBoot)
		r.cfg.Factory.PushWhenRecommended = true
		r.waitsAtCard(task.ID, 3, "under a reboot's drain")
	})
	t.Run("magnum pause", func(t *testing.T) {
		r := newReadyRig(t)
		task, _ := r.toCard("PR-12964")
		if err := WritePause(r.layout, Pause{Generation: 5, Since: r.clock.Now(), Reason: "lunch"}.Value()); err != nil {
			t.Fatal(err)
		}
		r.cfg.Factory.PushWhenRecommended = true
		r.waitsAtCard(task.ID, 3, "under magnum pause")
	})
}

// A card the rule tried and the factory refused without drawing it again (a
// read of the branch that fails) is tried once, across ticks: one event says
// why, the refusal is recorded in the task's folder, and the screen's y/N
// says that the rule could not push it, why, and that it waits for you,
// never that the factory pushes it at the next tick. Mutant: the refusal not
// read (the rule tries the card each tick and the card keeps promising the
// push).
func TestYourStandingRuleTriesACardOnceAndSaysWhyItWaits(t *testing.T) {
	r := newReadyRig(t)
	task, _ := r.toCard("PR-12965")
	c := r.card(task.ID)
	c.CopyPath = filepath.Join(t.TempDir(), "gone") // the branch's read fails: the factory refuses the push, and draws no card
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	r.taskFile(task.ID, readyCardFile, string(b))
	r.cfg.Factory.PushWhenRecommended = true
	r.waitsAtCard(task.ID, 4, "a card the factory refused")
	refusals := slices.DeleteFunc(r.eventTexts(task.ID, "ready"), func(s string) bool {
		return !strings.HasPrefix(s, "your standing rule pushed no card 1: ")
	})
	if len(refusals) != 1 {
		t.Fatalf("the rule's refusals %q, want one: it tries a card once", refusals)
	}
	if rf, ok := refusedCard(r.layout.FactoryTaskDir(task.ID), c); !ok || rf.Card != 1 || rf.Head != c.Head {
		t.Fatalf("rule-refusal.json %+v (%v), want card 1 at %s", rf, ok, short(c.Head))
	}
	d, err := ScreenData(r.ctx, r.reg, nil, r.clock.Now(), time.Time{}, ScreenOptions{Config: r.cfg, Layout: r.layout})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Cards[task.ID].Ready.RulePush; !strings.HasPrefix(got, "your standing rule could not push this card (") ||
		!strings.HasSuffix(got, "): it waits for you") {
		t.Errorf("the card's y/N says %q, want that the rule could not push it and that it waits for you", got)
	}
}

// The key the screen shows is the one the running factory daemon decides
// with (rule.json, written at its start), not config.toml's: a config.toml
// that differs says the change takes effect at the next install, and with
// no daemon running (or a record of another daemon's) config.toml is the
// key.
func TestTheRulesKeyIsTheRunningDaemonsOne(t *testing.T) {
	r := newReadyRig(t)
	task, _ := r.toCard("PR-12966")
	r.cfg.Factory.PushWhenRecommended = true
	r.e.saveRule() // the daemon started with the key on
	rec, ok := ReadRule(r.layout)
	if !ok || rec.PID != os.Getpid() || !rec.PushWhenRecommended {
		t.Fatalf("rule.json %+v (%v), want this daemon's key on", rec, ok)
	}
	off := *r.cfg
	off.Factory.PushWhenRecommended = false // config.toml edited since: the daemon still runs with the rule on
	pending := "config.toml sets push_when_recommended = false, the running factory daemon runs with true: the change takes effect at " +
		"the next `magnum factory install`"
	for _, tc := range []struct {
		name        string
		cfg         *config.Config
		pid         int
		on          bool
		pending, ui string
	}{
		{"the running daemon's key", &off, os.Getpid(), true, pending, RulePushWords + "; " + pending},
		{"no daemon runs: config.toml", &off, 0, false, "", ""},
		{"another daemon's record: it runs no rule", r.cfg, os.Getpid() + 1, false,
			"config.toml sets push_when_recommended = true, the running factory daemon runs with false: the change takes effect at the " +
				"next `magnum factory install`", ""},
	} {
		on, got := RuleOn(r.layout, tc.cfg, tc.pid)
		if on != tc.on || got != tc.pending {
			t.Errorf("%s: RuleOn = %v, %q; want %v, %q", tc.name, on, got, tc.on, tc.pending)
		}
		d, err := ScreenData(r.ctx, r.reg, nil, r.clock.Now(), time.Time{}, ScreenOptions{Config: tc.cfg, Layout: r.layout, DaemonPID: tc.pid})
		if err != nil {
			t.Fatal(err)
		}
		if want := cmp.Or(tc.ui, tc.pending); d.Cards[task.ID].Ready.RulePush != want {
			t.Errorf("%s: the card's y/N adds %q, want %q", tc.name, d.Cards[task.ID].Ready.RulePush, want)
		}
	}
}

// A stacked card the stack holds back (the task below not pushed yet) says
// nothing of the rule on its y/N, while the card below, which the rule
// pushes, says it does; the rule pushes the task below, and once that one is
// published it pushes the stacked card too, at its card as drawn. Mutant:
// RuleRefusal's check of the card's no-push removed (the stacked card
// promises the push, and the rule's one try of it is spent on a refusal).
func TestYourStandingRulePushesAStackedCardOnceTheStackLetsIt(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12967", "PR-12968", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)
	r.cfg.Factory.PushWhenRecommended = true
	r.e.saveRule() // the running daemon's key: on
	running := ScreenOptions{DaemonPID: os.Getpid()}
	if got := r.ruleWordsOf(b.ID, running); got != "" {
		t.Errorf("the stacked card's y/N says %q, want nothing: the stack holds it back", got)
	}
	if got := r.ruleWordsOf(a.ID, running); got != RulePushWords {
		t.Errorf("the card below's y/N says %q, want %q", got, RulePushWords)
	}
	r.git(r.copyDir, "switch", "--quiet", a.Branch) // the rig's one copy is A's while A publishes, as A's own copy would be
	r.run(6, func() bool { return r.reload(a.ID).State == registry.TaskPublished })
	pa := r.reload(a.ID)
	if pa.State != registry.TaskPublished || r.remoteHead(pa.RemoteBranch) != aHead {
		t.Fatalf("A %s (%q), want it pushed by the rule and published at %s", pa.State, pa.WaitsWhat, short(aHead))
	}
	if ds := r.decisionsOf(b.ID); len(ds) != 0 {
		t.Fatalf("B's decisions %+v before A was published, want none", ds)
	}
	r.git(r.copyDir, "switch", "--quiet", b.Branch)
	r.run(6, func() bool { return r.reload(b.ID).State == registry.TaskPublished })
	if pb, ds := r.reload(b.ID), r.decisionsOf(b.ID); pb.State != registry.TaskPublished || len(ds) != 1 || !ds[0].ByRule() {
		t.Fatalf("B %s waits %q with decisions %+v, want it pushed by the rule once A was published", pb.State, pb.WaitsWhat, ds)
	}
}

// The alert of a PR the rule pushed names how many findings its body lists
// under Known, so you read them after: a clean review with one P3 left open
// says 1 known finding. Mutant: the count dropped.
func TestTheRulesAlertNamesTheKnownFindingsOfThePR(t *testing.T) {
	r := newReadyRig(t, result(nitFinding))
	r.cfg.Factory.PushWhenRecommended = true
	task, head := r.toCard("PR-12969")
	if c := r.card(task.ID); len(c.Review.Leftovers) != 1 {
		t.Fatalf("card %+v, want the P3 left open under KNOWN", c.Review)
	}
	r.run(6, func() bool { return r.reload(task.ID).State == registry.TaskPublished })
	got := r.reload(task.ID)
	want := "PR-12969: " + rulePushAlert + "example/shop#" + strconv.Itoa(got.PRNumber) + " is open, ready for review, at " + short(head) +
		" (card 1); 1 known finding is listed in its body"
	if alerts := r.eventTexts(task.ID, "alert"); !slices.Contains(alerts, want) {
		t.Errorf("alerts %q, want %q", alerts, want)
	}
	if got := knownCount(ReviewSummary{Leftovers: make([]ReviewItem, 2), FixedAfter: make([]ReviewItem, 1)}); got !=
		"; 2 known findings and 1 finding fixed after the review's last round are listed in its body" {
		t.Errorf("knownCount = %q", got)
	}
}

// The screen's card says that the rule pushes it at the next tick (the
// push's y/N adds it) while the key is on, and only for a card the rule
// pushes: with the key off, or a card that recommends a send back, it says
// nothing.
func TestTheReadyCardSaysTheRulePushesIt(t *testing.T) {
	r := newReadyRig(t)
	task, head := r.toCard("PR-12958")
	running := ScreenOptions{DaemonPID: os.Getpid()}
	if got := r.ruleWordsOf(task.ID, running); got != "" {
		t.Errorf("the card with the key off says %q, want nothing", got)
	}
	r.cfg.Factory.PushWhenRecommended = true
	r.e.saveRule() // the running daemon's key: on
	if got := r.ruleWordsOf(task.ID, running); got != RulePushWords {
		t.Errorf("the card with the key on says %q, want %q", got, RulePushWords)
	}
	// No daemon runs: no tick comes, so no promise of the next one.
	if got, want := r.ruleWordsOf(task.ID, ScreenOptions{DaemonDown: true}),
		"your standing rule pushes it when the factory daemon runs with the rule on"; got != want {
		t.Errorf("the card with no daemon says %q, want %q", got, want)
	}
	// A pause holds the rule's push: the card says it pushes once it lifts,
	// and the tick under it pushes nothing.
	if err := WritePause(r.layout, Pause{Generation: 6, Since: r.clock.Now(), Reason: "lunch"}.Value()); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if got := r.ruleWordsOf(task.ID, running); !strings.HasPrefix(got, "your standing rule pushes it once the pause lifts (") {
		t.Errorf("the card under a pause says %q, want the push once the pause lifts", got)
	}
	if err := RemovePause(r.layout); err != nil {
		t.Fatal(err)
	}
	// Install's drain: the daemon that comes next decides with its own key,
	// so the card promises nothing.
	r.e.drainerAlive = func(Drain) bool { return true }
	value := r.installDrain(os.Getpid())
	r.tick()
	if got := r.ruleWordsOf(task.ID, running); got != "" {
		t.Errorf("the card under install's drain says %q, want no promise", got)
	}
	if ds := r.decisionsOf(task.ID); len(ds) != 0 {
		t.Fatalf("decisions %+v under the pause and the drain, want none", ds)
	}
	if err := LiftDrain(r.layout, value); err != nil {
		t.Fatal(err)
	}
	r.failCheckAt(task.ID, head)
	if got := r.ruleWordsOf(task.ID, running); got != "" {
		t.Errorf("a card that recommends a send back says %q, want nothing", got)
	}
}

// ruleWordsOf is what task id's ready card on the screen says of your
// standing rule (ReadyCard.RulePush) with options o, the rig's config and
// layout.
func (r *readyRig) ruleWordsOf(id int64, o ScreenOptions) string {
	r.t.Helper()
	o.Config, o.Layout = r.cfg, r.layout
	d, err := ScreenData(r.ctx, r.reg, nil, r.clock.Now(), time.Time{}, o)
	if err != nil {
		r.t.Fatal(err)
	}
	c := d.Cards[id].Ready
	if c == nil {
		r.t.Fatalf("no ready card on the screen: %+v", d.Cards[id])
	}
	return c.RulePush
}

// The rule pushes nothing it cannot read: a read of the card's checks that
// fails leaves the card to you (a failed check of the factory's would make
// it recommend a send back), and its y/N says that the rule could not read
// the card's checks, never that the factory pushes it. Mutant: the read's
// error ignored (the card reads as having no failed check and is pushed).
func TestACardWhoseChecksCannotBeReadIsLeftToYou(t *testing.T) {
	storetest.Serial(t)
	r := newReadyRig(t)
	task, _ := r.toCard("PR-12971")
	r.cfg.Factory.PushWhenRecommended = true
	r.e.saveRule()
	read := taskChecks
	t.Cleanup(func() { taskChecks = read })
	taskChecks = func(context.Context, *registry.Registry, int64) ([]registry.Check, error) {
		return nil, errors.New("database is locked")
	}
	r.waitsAtCard(task.ID, 3, "a card whose checks cannot be read")
	if got, want := r.ruleWordsOf(task.ID, ScreenOptions{DaemonPID: os.Getpid()}),
		"your standing rule could not read this card's checks (database is locked): it waits for you"; got != want {
		t.Errorf("the card's y/N says %q, want %q", got, want)
	}
}

// Each task's push asks again whether the factory drains or is paused: a
// stop signal's drain that begins while the tick's loop runs, after the
// first task's push, stops the second task's. Mutant: the drain read once,
// at the top of the loop.
func TestADrainThatBeginsMidTickStopsTheNextPush(t *testing.T) {
	r := newReadyRig(t)
	first, _ := r.toCard("PR-12972")
	second := r.codingTask("PR-12973", "bug")
	r.toCardWith(second, "app/notes.rb", map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec},
		"spec/models/notes_spec.rb")
	r.cfg.Factory.PushWhenRecommended = true
	r.e.onRulePush = func(registry.Task) { r.e.draining.Store(true) } // the stop signal comes as the first push is decided
	tasks, err := r.reg.Tasks(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.e.pushByRule(r.ctx, tasks) {
		t.Fatal("the rule pushed nothing, want the first task's push")
	}
	if n1, n2 := len(r.decisionsOf(first.ID)), len(r.decisionsOf(second.ID)); n1 != 1 || n2 != 0 {
		t.Fatalf("decisions %d and %d, want the first task's push alone: the drain began before the second's", n1, n2)
	}
}

// A task the rule pushed reads so on the screen, never as your push: its
// ready stage's proof and the away digest's line say "pushed by your
// standing rule". Mutant: the decision's mark ignored (both say "you
// pushed").
func TestTheScreenSaysTheRulePushedTheTask(t *testing.T) {
	r := newReadyRig(t)
	r.cfg.Factory.PushWhenRecommended = true
	task, _ := r.toCard("PR-12975")
	r.run(6, func() bool { return r.reload(task.ID).State == registry.TaskPublished })
	got := r.reload(task.ID)
	if got.State != registry.TaskPublished {
		t.Fatalf("task %s waits %q, want it published by the rule", got.State, got.WaitsWhat)
	}
	away := r.clock.Now().Add(-2 * time.Hour) // you were last seen before the push, and come back an hour after it
	d, err := ScreenData(r.ctx, r.reg, nil, r.clock.Now().Add(time.Hour), away, ScreenOptions{Config: r.cfg, Layout: r.layout})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(d.Cards[task.ID].Task.Stages, func(s tui.CardStage) bool { return s.Name == "ready" })
	if i < 0 || d.Cards[task.ID].Task.Stages[i].Proof != "pushed by your standing rule" {
		t.Errorf("the ready stage %+v, want its proof to say the rule pushed it", d.Cards[task.ID].Task.Stages)
	}
	if d.Digest == nil || !slices.ContainsFunc(d.Digest.Done, func(l string) bool {
		return strings.Contains(l, "PR-12975") && strings.Contains(l, " · pushed by your standing rule ")
	}) {
		t.Errorf("the digest %+v, want the task's line to say the rule pushed it", d.Digest)
	}
}

// The alert of a PR the rule pushed is news: once the task is published it
// still shows, in one toast that counts nobody as waiting on you, and it is
// never dropped as a wait that ended. Mutant: alertStands' branch of the
// rule's pushes removed (a published task is not live, so the news would be
// settled in silence).
func TestTheRulesPushAlertShowsOnceAsNews(t *testing.T) {
	r := newAlertRig(t)
	pushed := r.task("PR-12974", registry.TaskPublished, "publish")
	r.e.alert(r.ctx, pushed.ID, "PR-12974: "+rulePushAlert+"example/shop#4512 is open, ready for review, at abc123456789 (card 1)")
	r.tick()
	r.after(2 * time.Minute)
	shown := r.toasts.shown()
	if len(shown) != 1 || shown[0].Title != "factory: nothing needs you" || !strings.Contains(shown[0].Body, "PR-12974") {
		t.Fatalf("toasts %q, want one of news alone, naming the pushed task", shown)
	}
	if got := r.texts(pushed.ID, alertDropped); len(got) != 0 {
		t.Errorf("drop events %q, want none", got)
	}
	r.tick()
	r.after(10 * time.Minute)
	if again := r.toasts.shown(); len(again) != 1 {
		t.Errorf("toasts %q after 10 more minutes, want the one toast only", again)
	}
}

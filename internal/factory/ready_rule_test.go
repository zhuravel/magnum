package factory

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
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
	if why := RuleRefusal(r.ctx, r.reg, r.cfg, r.reload(task.ID), c, ""); why != "a question of the task is open" {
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
	if why := RuleRefusal(r2.ctx, r2.reg, r2.cfg, r2.reload(task2.ID), c2, ""); why != "card 1 was decided already" {
		t.Errorf("the rule's refusal of a decided card: %q", why)
	}
	r2.run(3, nil)
	if ds := r2.decisionsOf(task2.ID); len(ds) != 1 || ds[0].ByRule() || len(r2.gh.createCalls()) != 0 {
		t.Fatalf("decisions %+v, %d PRs opened: want the decided card left alone", ds, len(r2.gh.createCalls()))
	}
}

// The rule's surface is the factory's own: a request that names it is
// refused, and nothing is decided.
func TestADecideRequestCannotTakeTheRulesSurface(t *testing.T) {
	r := newReadyRig(t)
	task, _ := r.toCard("PR-12957")
	c := r.card(task.ID)
	q := r.decideWith(DecidePayload{TaskID: task.ID, Choice: ChoicePush, HeadSHA: c.Head, ReportHash: c.ReportHash, DiffHash: c.DiffHash,
		Surface: SurfaceRule})
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "is the factory's own") {
		t.Fatalf("a request with the rule's surface: %s %q, want it refused", q.State, q.Result)
	}
	if ds := r.decisionsOf(task.ID); len(ds) != 0 {
		t.Fatalf("decisions %+v, want none", ds)
	}
}

// The screen's card says that the rule pushes it at the next tick (the
// push's y/N adds it) while the key is on, and only for a card the rule
// pushes: with the key off, or a card that recommends a send back, it says
// nothing.
func TestTheReadyCardSaysTheRulePushesIt(t *testing.T) {
	r := newReadyRig(t)
	task, head := r.toCard("PR-12958")
	ready := func() string {
		t.Helper()
		d, err := ScreenData(r.ctx, r.reg, nil, r.clock.Now(), time.Time{}, ScreenOptions{Config: r.cfg, Layout: r.layout})
		if err != nil {
			t.Fatal(err)
		}
		c := d.Cards[task.ID].Ready
		if c == nil {
			t.Fatalf("no ready card on the screen: %+v", d.Cards[task.ID])
		}
		return c.RulePush
	}
	if got := ready(); got != "" {
		t.Errorf("the card with the key off says %q, want nothing", got)
	}
	r.cfg.Factory.PushWhenRecommended = true
	if got := ready(); got != RulePushWords {
		t.Errorf("the card with the key on says %q, want %q", got, RulePushWords)
	}
	r.failCheckAt(task.ID, head)
	if got := ready(); got != "" {
		t.Errorf("a card that recommends a send back says %q, want nothing", got)
	}
}

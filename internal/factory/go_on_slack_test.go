package factory

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// slackWait is a task at stage that waits on you for b, with clicks from
// Slack on and stages that do nothing.
func slackWait(t *testing.T, key, stage string, b because) (*harness, registry.Task) {
	t.Helper()
	h := newHarness(t)
	h.buttonsOn()
	for _, typ := range config.FactoryStageTypes {
		h.stage(typ, idleStage)
	}
	task := h.waitAt(h.task(key, registry.TaskActive, stage).ID, b)
	return h, task
}

// waitAt has task id wait on you for b.
func (h *harness) waitAt(id int64, b because) registry.Task {
	h.t.Helper()
	h.e.toOperator(h.ctx, h.reload(id), "the plan is missing", b)
	task := h.reload(id)
	if task.State != registry.TaskNeedsYou {
		h.t.Fatalf("the task is %s, want it on you", task.State)
	}
	return task
}

func (h *harness) spansOf(id int64) []registry.Span {
	h.t.Helper()
	spans, err := h.reg.Spans(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return spans
}

// goOnClick is the click receipt of the tests' user on the go-on button of
// task's wait as it is now.
func (h *harness) goOnClick(task registry.Task, receipt string) RetryPayload {
	h.t.Helper()
	spans := h.spansOf(task.ID)
	return RetryPayload{TaskID: task.ID, Surface: SurfaceSlack, Receipt: receipt, By: &AnswerBy{Team: slackTeam, User: slackUser},
		Expect: &registry.Wait{TaskID: task.ID, Span: spans[len(spans)-1].ID, Stage: task.Stage}}
}

// sendRetry sends p and returns its request as the tick left it.
func (h *harness) sendRetry(p RetryPayload) registry.Request {
	h.t.Helper()
	id, err := h.reg.EnqueueRequest(h.ctx, ReqRetry, p)
	if err != nil {
		h.t.Fatal(err)
	}
	h.tick()
	return h.request(id)
}

func (h *harness) mustGoOn(p RetryPayload) registry.Request {
	h.t.Helper()
	q := h.sendRetry(p)
	if q.State != registry.RequestDone {
		h.t.Fatalf("the go-on is %s: %q, want it done", q.State, q.Result)
	}
	return q
}

// refusedGoOn sends p and fails the test unless it is refused with words and
// its task stands as it did, with no input of yours.
func (h *harness) refusedGoOn(p RetryPayload, words string) registry.Request {
	h.t.Helper()
	before, spans, ins := h.reload(p.TaskID), len(h.spansOf(p.TaskID)), len(h.retryInputs(p.TaskID))
	q := h.sendRetry(p)
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, words) {
		h.t.Errorf("the go-on is %s: %q, want it refused with %q", q.State, q.Result, words)
	}
	after := h.reload(p.TaskID)
	if after.State != before.State || after.Stage != before.Stage || after.WaitsWhat != before.WaitsWhat || len(h.spansOf(p.TaskID)) != spans ||
		len(h.retryInputs(p.TaskID)) != ins {
		h.t.Errorf("the refused go-on (%s) left the task %s at %s waiting %q, want it as it was", words, after.State, after.Stage, after.WaitsWhat)
	}
	return q
}

func (h *harness) retryInputs(id int64) []registry.Input {
	h.t.Helper()
	ins, err := h.reg.Inputs(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.DeleteFunc(ins, func(in registry.Input) bool { return in.Kind != registry.InputRetry })
}

// A click lets the waiting task go on as your retry does: it moves once,
// your input says it came from Slack, and what the loop held against the
// task is dropped. The same click again moves nothing, and another one hears
// that the task went on already.
func TestAClickInSlackLetsAWaitingTaskGoOnOnce(t *testing.T) {
	h, task := slackWait(t, "PR-12810", "coding", becauseAgentFile)
	h.e.panics[task.ID] = 1
	p := h.goOnClick(task, "click-1")
	first := h.mustGoOn(p)
	if !strings.Contains(first.Result, "goes on at coding") {
		t.Errorf("the click says %q, want that the task goes on at coding", first.Result)
	}
	h.waitsOn(task.ID, registry.TaskActive, "", "")
	if h.e.panics[task.ID] != 0 {
		t.Error("the task keeps its count of panics")
	}
	if ins := h.retryInputs(task.ID); len(ins) != 1 || ins[0].Surface != SurfaceSlack || ins[0].Stage != "coding" {
		t.Errorf("inputs %+v, want one retry at coding, from Slack", ins)
	}
	if evs := h.eventTexts(0, "request"); !slices.ContainsFunc(evs, func(s string) bool { return strings.Contains(s, "a click in Slack") }) {
		t.Errorf("events %q, want the request's to say it was a click in Slack", evs)
	}
	second := p
	second.Receipt = "click-2"
	if q := h.refusedGoOn(second, "nothing was done"); !WentOnAlready(q.Result) {
		t.Errorf("another click hears %q, want that the task went on already", q.Result)
	}
	if again := h.mustGoOn(p); again.Result != first.Result {
		t.Errorf("the same click again says %q, want %q", again.Result, first.Result)
	}

	// The task comes back at the same stage for the same reason: another wait.
	h.waitAt(task.ID, becauseAgentFile)
	if again := h.mustGoOn(p); again.Result != first.Result || h.reload(task.ID).State != registry.TaskNeedsYou {
		t.Errorf("the first click acted on a later wait: %q", again.Result)
	}
	late := p
	late.Receipt = "click-3"
	if q := h.refusedGoOn(late, "nothing was done"); WentOnAlready(q.Result) || !strings.Contains(q.Result, "earlier wait") {
		t.Errorf("a click for the earlier wait hears %q, want that the wait is over", q.Result)
	}
	h.mustGoOn(h.goOnClick(h.reload(task.ID), "click-4"))
}

// A click after your retry in magnum hears that the task went on already,
// one for another stage or for a task that ended does nothing.
func TestAGoOnForAWaitThatIsOverDoesNothing(t *testing.T) {
	h, task := slackWait(t, "PR-12811", "coding", becauseAgentFile)
	p := h.goOnClick(task, "a")
	stage := h.goOnClick(task, "b")
	stage.Expect.Stage = "judge"
	h.refusedGoOn(stage, "nothing was done")
	if q := h.retry(task.ID); q.State != registry.RequestDone {
		t.Fatalf("your retry: %s", q.Result)
	}
	if q := h.refusedGoOn(p, "nothing was done"); !WentOnAlready(q.Result) {
		t.Errorf("the click hears %q, want that the task went on already", q.Result)
	}
	ended := h.goOnClick(h.waitAt(task.ID, becauseAgentFile), "c")
	if err := h.reg.TransitionTask(h.ctx, task.ID, nil, registry.TaskStopped, nil); err != nil {
		t.Fatal(err)
	}
	if q := h.refusedGoOn(ended, "is stopped"); WentOnAlready(q.Result) {
		t.Errorf("a stopped task reads as gone on: %q", q.Result)
	}
	for _, r := range []string{"PR-12811 goes on at coding", ""} {
		if WentOnAlready(r) {
			t.Errorf("%q reads as a refusal", r)
		}
	}
}

// Another user, another workspace, clicks off, and a click that does not
// name its receipt, its user and its wait are refused before anything
// happens.
func TestAGoOnIsRefusedUnlessItIsYoursAndNamesItsWait(t *testing.T) {
	h, task := slackWait(t, "PR-12812", "coding", becauseAgentFile)
	for name, tc := range map[string]struct {
		change func(p *RetryPayload)
		words  string
	}{
		"another user":      {func(p *RetryPayload) { p.By.User = "U0000000001" }, "only the Slack user"},
		"another workspace": {func(p *RetryPayload) { p.By.Team = "T0000000001" }, "only the Slack user"},
		"no user":           {func(p *RetryPayload) { p.By = nil }, "names its receipt"},
		"no receipt":        {func(p *RetryPayload) { p.Receipt = "" }, "names its receipt"},
		"a long receipt":    {func(p *RetryPayload) { p.Receipt = strings.Repeat("r", receiptMax+1) }, "names its receipt"},
		"no wait":           {func(p *RetryPayload) { p.Expect = nil }, "names its receipt"},
		"no span":           {func(p *RetryPayload) { p.Expect.Span = 0 }, "names its receipt"},
		"no stage":          {func(p *RetryPayload) { p.Expect.Stage = "" }, "names its receipt"},
		"another task":      {func(p *RetryPayload) { p.Expect.TaskID++ }, "names its receipt"},
	} {
		p := h.goOnClick(task, "click: "+name)
		tc.change(&p)
		t.Log(name)
		h.refusedGoOn(p, tc.words)
	}
	for receipt, off := range map[string]config.Buttons{"none": {}, "ids alone": {SlackTeam: slackTeam, SlackUser: slackUser}} {
		h.cfg.Buttons = off
		h.refusedGoOn(h.goOnClick(task, receipt), "are off")
	}
	h.buttonsOn()
	h.mustGoOn(h.goOnClick(task, "click"))
}

// Every other field of a retry is refused from Slack, a field added later
// too: an accept, a skip and a staging env decide something.
func TestAGoOnFromSlackTakesNoOtherField(t *testing.T) {
	h, task := slackWait(t, "PR-12813", "coding", becauseAgentFile)
	own := []string{"TaskID", "Surface", "Receipt", "By", "Expect"}
	typ := reflect.TypeFor[RetryPayload]()
	n := 0
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		if slices.Contains(own, name) {
			continue
		}
		n++
		p := h.goOnClick(task, "click: "+name)
		switch f := reflect.ValueOf(&p).Elem().Field(i); f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		case reflect.String:
			f.SetString("void")
		case reflect.Int:
			f.SetInt(7)
		default:
			t.Fatalf("the field %s has a kind this test does not set", name)
		}
		t.Log(name)
		h.refusedGoOn(p, "nothing beside it")
	}
	if n < 7 {
		t.Errorf("%d fields were tried, want the accepts, the head, the staging env, the skip and the PR's two", n)
	}
}

// A retry of the CLI and of the screen goes on as it did, and names no
// click: one that does is refused.
func TestARetryOfAnotherSurfaceTakesNoClick(t *testing.T) {
	h, task := slackWait(t, "PR-12814", "local_review", becauseReviewCannotRun)
	for _, surface := range []string{"cli", "screen", ""} {
		for name, change := range map[string]func(p *RetryPayload){
			"receipt": func(p *RetryPayload) { p.By, p.Expect = nil, nil },
			"by":      func(p *RetryPayload) { p.Receipt, p.Expect = "", nil },
			"expect":  func(p *RetryPayload) { p.Receipt, p.By = "", nil },
		} {
			p := h.goOnClick(task, "click "+surface+name)
			p.Surface = surface
			change(&p)
			h.refusedGoOn(p, "come with the surface slack alone")
		}
		if q := h.sendRetry(RetryPayload{TaskID: task.ID, Surface: surface}); q.State != registry.RequestDone || !strings.Contains(q.Result, "goes on at local_review") {
			t.Errorf("a plain retry of %q is %s: %q", surface, q.State, q.Result)
		}
		h.waitAt(task.ID, becauseReviewCannotRun)
	}
}

// The stages where a retry only runs the stage again are named here one by
// one: a stage added to a built-in kind is on neither list until someone
// reads what a retry there does. A click on a wait at any other stage is
// refused.
func TestOnlyTheStagesBeforeTheFirstReviewTakeAGoOn(t *testing.T) {
	want := map[string]bool{
		"investigate": true, "judge": true, "critic": true, "narrow_critic": true, "questions": true, "reproduction": true, "coding": true,
		"local_review": false, "qa": false, "pr_body": false, "ready": false, "publish": false,
	}
	h := newHarness(t)
	h.buttonsOn()
	for _, typ := range config.FactoryStageTypes {
		h.stage(typ, idleStage)
	}
	n := 0
	for name, kind := range config.DefaultFactoryKinds() {
		for _, st := range append(kind.Stages, config.FactoryStage{Name: ""}, config.FactoryStage{Name: "new"}) {
			may, known := want[st.Name]
			if !known && st.Name != "" && st.Name != "new" {
				t.Errorf("%s: the stage %s is on neither list", name, st.Name)
			}
			n++
			task, err := h.reg.CreateTask(h.ctx, registry.Task{JiraKey: fmt.Sprintf("PR-%d", 13000+n), Kind: name, Repo: "example/shop",
				Title: "a title", State: registry.TaskActive, Stage: st.Name})
			if err != nil {
				t.Fatal(err)
			}
			task = h.waitAt(task.ID, becauseAgentFile)
			w, err := GoOnOffer(task, kind, h.spansOf(task.ID), nil)
			if (err == nil) != may {
				t.Errorf("%s at %q: %v, want a go-on offered: %v", name, st.Name, err, may)
			}
			if p := h.goOnClick(task, "click "+task.JiraKey); may && w != *p.Expect {
				t.Errorf("%s at %s: the offer is %+v, want %+v", name, st.Name, w, *p.Expect)
			} else if !may && st.Name != "" {
				h.refusedGoOn(p, "in magnum")
			}
		}
	}
}

// What keeps a go-on from being offered at a stage that allows one.
func TestAGoOnIsNotOfferedWhereItWouldDecideSomething(t *testing.T) {
	kind := config.DefaultFactoryKinds()["bug"]
	task := registry.Task{ID: 7, JiraKey: "PR-12815", Kind: "bug", State: registry.TaskNeedsYou, Stage: "coding", QuestionRev: 2}
	span := func(id int64, to, stage string, b because) registry.Span {
		return registry.Span{ID: id, TaskID: 7, From: registry.TaskActive, To: to, Stage: stage, OnYou: to == registry.TaskNeedsYou, Reason: b.words}
	}
	now := span(9, registry.TaskNeedsYou, "coding", becauseAgentFile)
	open := func(rev int, kind string) registry.Question {
		return registry.Question{TaskID: 7, Revision: rev, State: registry.QuestionOpen, Kind: kind}
	}
	with := func(change func(t *registry.Task)) registry.Task {
		c := task
		change(&c)
		return c
	}
	stages := func(st ...config.FactoryStage) config.FactoryKind { return config.FactoryKind{Stages: st} }
	coding := config.FactoryStage{Name: "coding", Type: config.FactoryStageAgents, End: config.FactoryEndProof}
	review := config.FactoryStage{Name: "local_review", Type: config.FactoryStageReview, End: config.FactoryEndClean}
	second := config.FactoryStage{Name: "second_review", Type: config.FactoryStageReview, End: config.FactoryEndClean}
	at := func(s registry.Span, minute int) registry.Span {
		s.At = time.Date(2026, 11, 3, 10, minute, 0, 0, time.UTC)
		return s
	}
	stop := func(minute int) registry.Question {
		return registry.Question{TaskID: 7, Revision: 2, State: registry.QuestionAnswered, Kind: registry.QuestionStop, Answer: optionDrop,
			Answered: at(now, minute).At}
	}
	ready := config.FactoryStage{Name: "ready", Type: config.FactoryStageDecision, Decision: config.FactoryDecisionReadyPush}
	for name, tc := range map[string]struct {
		task  registry.Task
		kind  config.FactoryKind
		spans []registry.Span
		qs    []registry.Question
		words string // "" when it is offered
	}{
		"a plain wait":             {task, kind, []registry.Span{now}, nil, ""},
		"answered questions":       {task, kind, []registry.Span{now}, []registry.Question{{TaskID: 7, Revision: 2, State: registry.QuestionAnswered, Kind: registry.QuestionOrdinary}}, ""},
		"an older revision's":      {task, kind, []registry.Span{now}, []registry.Question{open(1, registry.QuestionOrdinary)}, ""},
		"an open question":         {task, kind, []registry.Span{now}, []registry.Question{open(2, registry.QuestionOrdinary)}, "1 open question"},
		"a stop's question":        {task, kind, []registry.Span{now}, []registry.Question{open(2, registry.QuestionUnknown)}, "1 open question"},
		"a task at work":           {with(func(t *registry.Task) { t.State = registry.TaskActive }), kind, []registry.Span{now}, nil, "not waiting on you"},
		"a stopped task":           {with(func(t *registry.Task) { t.State = registry.TaskStopped }), kind, []registry.Span{now}, nil, "not waiting on you"},
		"no spans":                 {task, kind, nil, nil, "not known"},
		"another stage's span":     {task, kind, []registry.Span{span(9, registry.TaskNeedsYou, "judge", becauseAgentFile)}, nil, "not known"},
		"a check's leftovers":      {task, kind, []registry.Span{span(9, registry.TaskNeedsYou, "coding", becauseCheckLeft)}, nil, "changes"},
		"leftovers said otherwise": {task, kind, []registry.Span{span(8, registry.TaskNeedsYou, "coding", becauseKept), span(9, registry.TaskNeedsYou, "coding", because{})}, nil, "changes"},
		"after a review":           {task, kind, []registry.Span{span(5, registry.TaskActive, "local_review", because{}), now}, nil, "reviewed before"},
		"after QA":                 {task, kind, []registry.Span{span(5, registry.TaskActive, "qa", because{}), now}, nil, "reviewed before"},
		"after an unknown stage":   {task, kind, []registry.Span{span(5, registry.TaskActive, "gone", because{}), now}, nil, "reviewed before"},
		"between two reviews":      {task, stages(review, coding, second, ready), []registry.Span{span(5, registry.TaskActive, "local_review", because{}), now}, nil, "reviewed before"},
		"before two reviews":       {task, stages(coding, review, second, ready), []registry.Span{now}, nil, ""},
		"a stop answered now":      {task, kind, []registry.Span{at(now, 10)}, []registry.Question{stop(11)}, "not carried out yet"},
		"a stop answered before other words": {task, kind, []registry.Span{at(span(8, registry.TaskNeedsYou, "coding", becauseAgentFile), 10), at(now, 12)},
			[]registry.Question{stop(11)}, "not carried out yet"},
		"a stop answered before the wait": {task, kind, []registry.Span{at(span(8, registry.TaskActive, "coding", because{}), 10), at(now, 12)},
			[]registry.Question{stop(9)}, ""},
		"no review ahead":         {task, stages(coding, ready), []registry.Span{now}, nil, "no review"},
		"a review after the card": {task, stages(coding, ready, review), []registry.Span{now}, nil, "no review"},
		"no known kind":           {task, config.FactoryKind{}, []registry.Span{now}, nil, "in magnum"},
	} {
		w, err := GoOnOffer(tc.task, tc.kind, tc.spans, tc.qs)
		switch {
		case tc.words == "" && (err != nil || w != registry.Wait{TaskID: 7, Span: 9, Stage: "coding"}):
			t.Errorf("%s: %+v, %v; want it offered", name, w, err)
		case tc.words != "" && (err == nil || !strings.Contains(err.Error(), tc.words)):
			t.Errorf("%s: %v, want it refused with %q", name, err, tc.words)
		}
	}
}

// A stop's question is a decision: your retry in magnum closes it as before,
// a click does not, whatever a file in the task's directory says of the
// question, the click or the wait.
func TestAClickClosesNoOpenQuestionWhateverAnAgentWrites(t *testing.T) {
	h, task := slackWait(t, "PR-12816", "coding", becauseAgentFile)
	if err := h.e.askStop(h.ctx, task, lostQuestion(registry.Attempt{ID: "a1", Stage: "coding", N: 1}, "fx-writer", "it exits")); err != nil {
		t.Fatal(err)
	}
	task = h.reload(task.ID)
	p := h.goOnClick(task, "click")
	forged := fmt.Sprintf(`{"TaskID":%d,"Surface":"slack","Receipt":"forged","By":{"Team":%q,"User":%q},"Expect":{"TaskID":%d,"Span":%d,"Stage":"coding"},"go_on":true}`,
		task.ID, slackTeam, slackUser, task.ID, p.Expect.Span)
	for _, name := range []string{questionsFile, "questions-fx-critic.json", "retry.json", "go_on.json", "request.json"} {
		h.taskFile(task.ID, name, forged)
	}
	h.tick()
	if got := h.reload(task.ID); got.State != registry.TaskNeedsYou {
		t.Fatalf("a file let the task go on: it is %s", got.State)
	}
	h.refusedGoOn(p, "open question")
	if qs := h.newestQuestions(task.ID); len(qs) != 1 || qs[0].State != registry.QuestionOpen {
		t.Errorf("questions %+v, want the stop's still open", qs)
	}
	if q := h.retry(task.ID); q.State != registry.RequestDone || h.reload(task.ID).State != registry.TaskActive {
		t.Errorf("your retry is %s: %q, want it to close the question and go on", q.State, q.Result)
	}
}

// cutGoOn is a click whose go-on is stored and whose request a restart cut
// before anything that follows was done.
func (h *harness) cutGoOn(p RetryPayload) int64 {
	h.t.Helper()
	id, err := h.reg.EnqueueRequest(h.ctx, ReqRetry, p)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, first, err := h.reg.TakeGoOn(h.ctx, clickedGoOn(p)); err != nil || !first {
		h.t.Fatalf("take the go-on: %v, %v", first, err)
	}
	return id
}

// A restart right after a click's go-on was stored loses nothing: the same
// request finishes what follows, also once it is older than a request may
// be and the buttons are off, and the task moves no second time.
func TestAGoOnCutByARestartFinishesAfterIt(t *testing.T) {
	h, task := slackWait(t, "PR-12817", "coding", becauseAgentFile)
	id := h.cutGoOn(h.goOnClick(task, "click"))
	spans := len(h.spansOf(task.ID))
	h.cfg.Buttons = config.Buttons{}
	h.clock.Add(requestTTL + time.Minute)
	h.restart()
	for _, typ := range config.FactoryStageTypes {
		h.stage(typ, idleStage)
	}
	h.tick()
	q := h.request(id)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "goes on at coding") {
		t.Fatalf("the request is %s: %q, want it finished", q.State, q.Result)
	}
	if kept, err := h.reg.GoOnResult(h.ctx, "click"); err != nil || kept != q.Result {
		t.Errorf("the receipt keeps %q (%v), want %q", kept, err, q.Result)
	}
	if n := len(h.spansOf(task.ID)); n != spans || len(h.retryInputs(task.ID)) != 1 {
		t.Errorf("the request run again moved the task: %d spans, want %d", n, spans)
	}
}

// What follows a go-on that a restart cut never reaches a later wait: a
// question the factory asked since stays open.
func TestAGoOnFinishedLateLeavesALaterWaitAlone(t *testing.T) {
	h, task := slackWait(t, "PR-12818", "coding", becauseAgentFile)
	id := h.cutGoOn(h.goOnClick(task, "click"))
	if err := h.e.askStop(h.ctx, h.reload(task.ID), lostQuestion(registry.Attempt{ID: "a1", Stage: "coding", N: 1}, "fx-writer", "it exits")); err != nil {
		t.Fatal(err)
	}
	h.e.panics[task.ID] = 1
	h.tick()
	if q := h.request(id); q.State != registry.RequestDone {
		t.Fatalf("the request is %s: %q, want it done", q.State, q.Result)
	}
	if qs := h.newestQuestions(task.ID); len(qs) != 1 || qs[0].State != registry.QuestionOpen || h.reload(task.ID).State != registry.TaskNeedsYou {
		t.Errorf("questions %+v, want the later stop's still open", qs)
	}
	if h.e.panics[task.ID] != 1 {
		t.Error("what the loop knows of the later wait was dropped")
	}
}

// A refused go-on never acts later, and a new click does.
func TestARefusedGoOnSentAgainStaysRefused(t *testing.T) {
	h, task := slackWait(t, "PR-12819", "coding", becauseAgentFile)
	h.cfg.Buttons = config.Buttons{}
	p := h.goOnClick(task, "click")
	h.refusedGoOn(p, "are off")
	h.buttonsOn()
	h.refusedGoOn(p, "are off")
	h.mustGoOn(h.goOnClick(task, "another click"))
}

// droppedStop is a task at coding whose stop's question you answered with
// the drop, stored by a daemon that died before anything carried it out.
func droppedStop(t *testing.T, key string) (*harness, registry.Task) {
	t.Helper()
	h, task := slackWait(t, key, "coding", becauseAgentFile)
	if err := h.e.askStop(h.ctx, task, lostQuestion(registry.Attempt{ID: "a1", Stage: "coding", N: 1}, "fx-writer", "it exits")); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.AnswerBatch(h.ctx, task.ID, h.reload(task.ID).QuestionRev, map[int]string{0: optionDrop}); err != nil {
		t.Fatal(err)
	}
	task = h.reload(task.ID)
	return h, task
}

// An answer to a stop that is not carried out yet is your decision: neither
// the rule nor the daemon lets a click go on past it, also once the task
// came back to you since, or when stops.json holds the drop whose end did
// not apply.
func TestAGoOnIsRefusedWhileAStopsAnswerIsNotCarriedOut(t *testing.T) {
	h, task := droppedStop(t, "PR-12821")
	qs, err := h.reg.Questions(h.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	kind := config.DefaultFactoryKinds()["bug"]
	if _, err := GoOnOffer(task, kind, h.spansOf(task.ID), qs); err == nil || !strings.Contains(err.Error(), "not carried out yet") {
		t.Errorf("the rule: %v, want no go-on offered", err)
	}
	h.refusedGoOn(h.goOnClick(task, "a"), "not carried out yet")

	// The task went to work on the answer, and came back before it was read.
	if err := h.reg.TransitionTask(h.ctx, task.ID, nil, registry.TaskActive, nil); err != nil {
		t.Fatal(err)
	}
	h.clock.Add(time.Minute)
	task = h.waitAt(task.ID, becauseStageFailing)
	h.refusedGoOn(h.goOnClick(task, "b"), "not carried out yet")

	rec, err := readStops(h.e.d.Layout.FactoryTaskDir(task.ID))
	if err != nil || len(rec.Asks) != 1 || rec.Asks[0].Decision != "" {
		t.Fatalf("stops.json holds %+v (%v), want the answer still to carry out", rec.Asks, err)
	}
	rec.Asks[0].Decision = decideDrop
	if err := writeStops(h.e.d.Layout.FactoryTaskDir(task.ID), rec); err != nil {
		t.Fatal(err)
	}
	h.refusedGoOn(h.goOnClick(task, "c"), "not carried out yet")

	h.taskFile(task.ID, stopsFile, "{")
	h.refusedGoOn(h.goOnClick(task, "d"), "cannot be read")
}

// A review whose stage has another type in the config by now is no review to
// the rule, but its stored cycle still counts at the next one: the daemon
// refuses the click by the cycle.
func TestAGoOnIsRefusedOnceAReviewCycleIsStored(t *testing.T) {
	h, task := slackWait(t, "PR-12824", "critic", becauseStageFailing)
	if _, err := h.reg.BeginCycle(h.ctx, task.ID, "head", "skill"); err != nil {
		t.Fatal(err)
	}
	h.refusedGoOn(h.goOnClick(task, "click"), "was reviewed before")
}

// What follows a go-on from Slack writes no decision over the answer to a
// stop: the drop is carried out. Your retry in magnum closes the stop as it
// did.
func TestAGoOnFromSlackLeavesAStopsAnswerToBeCarriedOut(t *testing.T) {
	h, task := droppedStop(t, "PR-12822")
	id := h.cutGoOn(h.goOnClick(task, "click"))
	h.tick()
	if q := h.request(id); q.State != registry.RequestDone {
		t.Fatalf("the request is %s: %q, want it done", q.State, q.Result)
	}
	if got := h.reload(task.ID); got.State != registry.TaskStopped {
		t.Errorf("the task is %s waiting %q, want it dropped as you answered", got.State, got.WaitsWhat)
	}

	h, task = droppedStop(t, "PR-12823")
	if q := h.retry(task.ID); q.State != registry.RequestDone || h.reload(task.ID).State != registry.TaskActive {
		t.Errorf("your retry is %s: %q, want it to go on as before", q.State, q.Result)
	}
}

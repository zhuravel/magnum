package registry_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
)

// waiting is a task that waits on you at stage, and the wait.
func waiting(t *testing.T, r *registry.Registry, key, stage string) registry.Wait {
	t.Helper()
	task := createTask(t, r, key)
	toYou(t, r, task.ID, stage, "a file is missing")
	return newestWait(t, r, task.ID)
}

// toYou moves task id to you at stage, waiting for what.
func toYou(t *testing.T, r *registry.Registry, id int64, stage, what string) {
	t.Helper()
	if err := r.TransitionTask(t.Context(), id, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("stage", stage)
		u.Set("waits_who", "you")
		u.Set("waits_what", what)
	}); err != nil {
		t.Fatal(err)
	}
}

func newestWait(t *testing.T, r *registry.Registry, id int64) registry.Wait {
	t.Helper()
	spans := mustSpans(t, r, id)
	last := spans[len(spans)-1]
	return registry.Wait{TaskID: id, Span: last.ID, Stage: last.Stage}
}

func mustSpans(t *testing.T, r *registry.Registry, id int64) []registry.Span {
	t.Helper()
	spans, err := r.Spans(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return spans
}

func goOn(w registry.Wait, receipt string) registry.GoOn {
	return registry.GoOn{Receipt: receipt, Wait: w, Because: "you let it go on", Input: registry.Input{Kind: registry.InputRetry, Surface: "slack"}}
}

// retries are the inputs that say you let task id go on.
func retries(t *testing.T, r *registry.Registry, id int64) (out []registry.Input) {
	t.Helper()
	ins, err := r.Inputs(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range ins {
		if in.Kind == registry.InputRetry {
			out = append(out, in)
		}
	}
	return out
}

// A go-on moves the task, writes your input and binds the receipt at once;
// the same receipt again gets its first result and moves nothing, also once
// the task waits on you again.
func TestAGoOnMovesItsTaskOnceForItsReceipt(t *testing.T) {
	t.Parallel()
	r := registrytest.Open(t)
	w := waiting(t, r, "PR-12801", "coding")
	if _, first, err := r.TakeGoOn(t.Context(), goOn(w, "click")); err != nil || !first {
		t.Fatalf("the go-on: %v, %v; want it taken", first, err)
	}
	task, err := r.TaskByID(t.Context(), w.TaskID)
	if err != nil || task.State != registry.TaskActive || task.WaitsWho+task.WaitsWhat != "" || task.Stage != "coding" {
		t.Fatalf("the task is %+v (%v), want it at work at coding, waiting for nothing", task, err)
	}
	spans := mustSpans(t, r, w.TaskID)
	if last := spans[len(spans)-1]; last.From != registry.TaskNeedsYou || last.To != registry.TaskActive || last.Reason != "you let it go on" {
		t.Errorf("the newest span is %+v, want the go-on's with its reason", last)
	}
	if ins := retries(t, r, w.TaskID); len(ins) != 1 || ins[0].Surface != "slack" || ins[0].Stage != "coding" {
		t.Errorf("inputs %+v, want one retry from Slack at coding", ins)
	}
	if err := r.KeepReceiptResult(t.Context(), "click", "it goes on"); err != nil {
		t.Fatal(err)
	}
	toYou(t, r, w.TaskID, "coding", "a file is missing")
	n := len(mustSpans(t, r, w.TaskID))
	result, first, err := r.TakeGoOn(t.Context(), goOn(w, "click"))
	if err != nil || first || result != "it goes on" {
		t.Errorf("the receipt again: %q, %v, %v; want its first result", result, first, err)
	}
	if kept, err := r.GoOnResult(t.Context(), "click"); err != nil || kept != "it goes on" {
		t.Errorf("GoOnResult = %q, %v", kept, err)
	}
	if got := mustSpans(t, r, w.TaskID); len(got) != n || len(retries(t, r, w.TaskID)) != 1 {
		t.Errorf("the receipt again moved the task: %d spans, want %d", len(got), n)
	}
}

// A go-on made for another wait than the task's newest moves nothing and
// binds no receipt: a later wait at the same stage with the same words,
// another stage, another task, an ended task, one that went on already.
func TestAGoOnForAnotherWaitMovesNothing(t *testing.T) {
	t.Parallel()
	r := registrytest.Open(t)
	refused := func(name string, w registry.Wait, wentOn bool) {
		t.Helper()
		before := len(mustSpans(t, r, w.TaskID))
		_, _, err := r.TakeGoOn(t.Context(), goOn(w, "click: "+name))
		over, ok := errors.AsType[registry.WaitOverError](err)
		if !ok || !errors.Is(err, registry.ErrConflict) || over.WentOn != wentOn {
			t.Errorf("%s: %v, want the wait over (went on: %v)", name, err, wentOn)
		}
		if _, err := r.GoOnResult(t.Context(), "click: "+name); !errors.Is(err, registry.ErrNotFound) {
			t.Errorf("%s: the refused receipt is bound (%v)", name, err)
		}
		if got := len(mustSpans(t, r, w.TaskID)); got != before || len(retries(t, r, w.TaskID)) > 1 {
			t.Errorf("%s: the refused click moved the task or wrote an input", name)
		}
	}
	w := waiting(t, r, "PR-12802", "coding")
	other := waiting(t, r, "PR-12803", "coding")
	refused("another stage", registry.Wait{TaskID: w.TaskID, Span: w.Span, Stage: "judge"}, false)
	refused("another task's span", registry.Wait{TaskID: w.TaskID, Span: other.Span, Stage: "coding"}, false)
	if _, _, err := r.TakeGoOn(t.Context(), goOn(w, "click")); err != nil {
		t.Fatal(err)
	}
	refused("it went on", w, true)
	toYou(t, r, w.TaskID, "coding", "a file is missing")
	refused("a later wait at the same stage", w, false)
	if err := r.TransitionTask(t.Context(), other.TaskID, nil, registry.TaskStopped, nil); err != nil {
		t.Fatal(err)
	}
	refused("an ended task", other, false)
	if _, _, err := r.TakeGoOn(t.Context(), goOn(registry.Wait{TaskID: 999, Span: 1, Stage: "coding"}, "none")); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("no such task: %v, want ErrNotFound", err)
	}
	if _, _, err := r.TakeGoOn(t.Context(), goOn(newestWait(t, r, w.TaskID), "")); err == nil {
		t.Error("a go-on with no receipt was taken")
	}
}

// Of two clicks at once, through two handles on one file, one moves the task
// and the other hears that it went on.
func TestOfTwoGoOnsAtOnceOneMovesTheTask(t *testing.T) {
	t.Parallel()
	a, b := registrytest.OpenPair(t)
	w := waiting(t, a, "PR-12804", "coding")
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, r := range []*registry.Registry{a, b} {
		wg.Go(func() { _, _, errs[i] = r.TakeGoOn(t.Context(), goOn(w, []string{"one", "two"}[i])) })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("the two clicks: %v; %v; want one taken", errs[0], errs[1])
	}
	lost := errs[0]
	if lost == nil {
		lost = errs[1]
	}
	if over, ok := errors.AsType[registry.WaitOverError](lost); !ok || !over.WentOn {
		t.Errorf("the other click: %v, want it told the task went on", lost)
	}
	if n := len(retries(t, a, w.TaskID)); n != 1 {
		t.Errorf("%d retries recorded, want 1", n)
	}
}

// A receipt does one thing: one that answered a question lets no task go on,
// one that let a task go on answers nothing and lets no other wait go on.
func TestAReceiptDoesOneThing(t *testing.T) {
	t.Parallel()
	r := registrytest.Open(t)
	task := asked(t, r, "PR-12805", ordinaryTwo())
	if _, _, err := r.TakeOffer(t.Context(), offerOf(task.ID, 1, 0, "answered", sevenDays)); err != nil {
		t.Fatal(err)
	}
	w, other := waiting(t, r, "PR-12806", "coding"), waiting(t, r, "PR-12807", "coding")
	if _, _, err := r.TakeGoOn(t.Context(), goOn(w, "answered")); !errors.Is(err, registry.ErrReceiptUsed) {
		t.Errorf("a go-on with an answer's receipt: %v, want it refused", err)
	}
	if _, _, err := r.TakeGoOn(t.Context(), goOn(w, "went")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.TakeGoOn(t.Context(), goOn(other, "went")); !errors.Is(err, registry.ErrReceiptUsed) {
		t.Errorf("another wait with a used receipt: %v, want it refused", err)
	}
	if _, _, err := r.TakeOffer(t.Context(), offerOf(task.ID, 1, 1, "went", ordinaryTwo()[1].Options[0].Label)); !errors.Is(err, registry.ErrReceiptUsed) {
		t.Errorf("an answer with a go-on's receipt: %v, want it refused", err)
	}
	if _, err := r.ReceiptResult(t.Context(), "went"); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("a go-on reads as an answer (%v)", err)
	}
}

// The request of a go-on that is stored reads as stored, so the daemon
// finishes it; one too old for its first run moves nothing.
func TestAGoOnsRequestReadsAsStoredAndAnOldOneIsRefused(t *testing.T) {
	t.Parallel()
	r := registrytest.Open(t)
	w := waiting(t, r, "PR-12808", "coding")
	if _, err := r.EnqueueRequest(t.Context(), "retry", clicked{Receipt: "click"}); err != nil {
		t.Fatal(err)
	}
	if _, stored, err := r.RequestByReceipt(t.Context(), "click"); err != nil || stored {
		t.Fatalf("before the go-on: %v, %v; want it not stored", stored, err)
	}
	old := goOn(w, "click")
	old.MaxAge = time.Nanosecond
	time.Sleep(2 * time.Millisecond) // the registry keeps times to the millisecond
	if _, _, err := r.TakeGoOn(t.Context(), old); !errors.Is(err, registry.ErrOfferExpired) {
		t.Fatalf("a request older than its age: %v, want it expired", err)
	}
	old.MaxAge = time.Hour
	if _, _, err := r.TakeGoOn(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if _, stored, err := r.RequestByReceipt(t.Context(), "click"); err != nil || !stored {
		t.Errorf("after the go-on: %v, %v; want it stored", stored, err)
	}
}

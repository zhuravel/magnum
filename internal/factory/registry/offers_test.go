package registry_test

import (
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
)

// ordinaryTwo are askTwo's questions as ordinary ones, each option's label
// an answer in words, but the last one's, which drops the task.
func ordinaryTwo() []registry.Question {
	qs := askTwo()
	for i := range qs {
		qs[i].Kind = registry.QuestionOrdinary
		for j := range qs[i].Options {
			qs[i].Options[j].Effect = registry.OptionText
		}
	}
	qs[1].Options[1].Effect = "drop"
	return qs
}

// offerOf is the offer of question idx of revision rev with answer, an
// option's label, for the click receipt.
func offerOf(task int64, rev, idx int, receipt, answer string) registry.AnswerOffer {
	return registry.AnswerOffer{Receipt: receipt, TaskID: task, Revision: rev, Index: idx, Answer: answer, Option: true,
		TextHash: registry.QuestionTextHash(askTwo()[idx].Text)}
}

const sevenDays, oneDay = "Seven days before it expires", "One day before it expires"

// asked is a task with qs asked as its first revision.
func asked(t *testing.T, r *registry.Registry, key string, qs []registry.Question) registry.Task {
	t.Helper()
	task := createTask(t, r, key)
	if err := r.ReplaceQuestions(t.Context(), task.ID, 1, qs); err != nil {
		t.Fatal(err)
	}
	return task
}

// What a question is and what its options do come back as they were stored;
// a question stored without them is of no known kind.
func TestAQuestionKeepsItsKindAndItsOptionsEffects(t *testing.T) {
	t.Parallel()
	r := registrytest.Open(t)
	task := asked(t, r, "PR-12401", append(ordinaryTwo(), askTwo()...))
	got := mustQuestions(t, r, task.ID)
	for i, want := range append(ordinaryTwo(), askTwo()...) {
		if got[i].Kind != want.Kind || !reflect.DeepEqual(got[i].Options, want.Options) {
			t.Errorf("question %d is %q with options %+v, want %q with %+v", i, got[i].Kind, got[i].Options, want.Kind, want.Options)
		}
	}
}

// Two clicks at once, through two handles on one file as two processes hold
// it: one answers, and the other hears the answer that stands.
func TestOfTwoClicksAtOnceOneAnswersAndTheOtherHearsIt(t *testing.T) {
	t.Parallel()
	first, second := registrytest.OpenPair(t)
	task := asked(t, first, "PR-12402", ordinaryTwo())
	answers := []string{sevenDays, oneDay}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, r := range []*registry.Registry{first, second} {
		wg.Go(func() {
			_, _, errs[i] = r.TakeOffer(t.Context(), offerOf(task.ID, 1, 0, "click-"+answers[i], answers[i]))
		})
	}
	wg.Wait()
	won := 0
	if errs[0] != nil {
		won = 1
	}
	if errs[won] != nil {
		t.Fatalf("both clicks were refused: %v; %v", errs[0], errs[1])
	}
	taken, ok := errors.AsType[registry.AlreadyAnsweredError](errs[1-won])
	if !ok || taken.Answer != answers[won] || !errors.Is(errs[1-won], registry.ErrConflict) {
		t.Fatalf("the losing click got %v, want it told %q stands", errs[1-won], answers[won])
	}
	q := mustQuestions(t, first, task.ID)[0]
	if q.Answer != answers[won] || q.AnsweredVia != registry.AnsweredViaSlack || q.TookRecommendation != (won == 0) || q.Answered.IsZero() {
		t.Errorf("the question holds %+v, want the winner's answer, from Slack", q)
	}
	if h, err := first.AnswerHistory(t.Context(), q.ID); err != nil || len(h) != 1 {
		t.Errorf("history %+v, %v; want the one answer", h, err)
	}
}

// An answer given in magnum before the click stands, also once a newer
// revision left the question behind.
func TestAClickAfterAnAnswerInMagnumHearsThatAnswer(t *testing.T) {
	t.Parallel()
	r := registrytest.Open(t)
	task := asked(t, r, "PR-12403", ordinaryTwo())
	if err := r.AnswerBatch(t.Context(), task.ID, 1, map[int]string{0: "In my own words"}); err != nil {
		t.Fatal(err)
	}
	if err := r.ReplaceQuestions(t.Context(), task.ID, 2, ordinaryTwo()[1:]); err != nil {
		t.Fatal(err)
	}
	_, _, err := r.TakeOffer(t.Context(), offerOf(task.ID, 1, 0, "click", sevenDays))
	if taken, ok := errors.AsType[registry.AlreadyAnsweredError](err); !ok || taken.Answer != "In my own words" {
		t.Fatalf("the click got %v, want the answer that stands", err)
	}
}

// The same receipt again answers nothing and gets its first result back,
// whatever became of the question; for another answer it is refused.
func TestAReceiptAnswersOnceAndKeepsItsResult(t *testing.T) {
	t.Parallel()
	r := registrytest.Open(t)
	task := asked(t, r, "PR-12404", ordinaryTwo())
	o := offerOf(task.ID, 1, 0, "click", sevenDays)
	if result, first, err := r.TakeOffer(t.Context(), o); err != nil || !first || result != "" {
		t.Fatalf("the first click: %q, %v, %v; want it to answer", result, first, err)
	}
	if result, first, err := r.TakeOffer(t.Context(), o); err != nil || first || result != "" {
		t.Fatalf("the click again before its result: %q, %v, %v; want no answer stored and no result", result, first, err)
	}
	for _, result := range []string{"it goes on", "a later result"} {
		if err := r.KeepReceiptResult(t.Context(), "click", result); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.ReviseAnswer(t.Context(), task.ID, 1, 0, oneDay); err != nil {
		t.Fatal(err)
	}
	if q := mustQuestions(t, r, task.ID)[0]; q.AnsweredVia != "" {
		t.Errorf("an answer revised in magnum is still from %q", q.AnsweredVia)
	}
	if result, first, err := r.TakeOffer(t.Context(), o); err != nil || first || result != "it goes on" {
		t.Fatalf("the click again: %q, %v, %v; want its first result", result, first, err)
	}
	other := o
	other.Answer = oneDay
	if _, _, err := r.TakeOffer(t.Context(), other); !errors.Is(err, registry.ErrReceiptUsed) {
		t.Fatalf("the receipt with another answer: %v, want ErrReceiptUsed", err)
	}
}

// An offer that no longer fits its question, or asks for more than words,
// is refused, and neither an answer nor its receipt is stored.
func TestAnOfferThatDoesNotFitIsRefusedAndStoresNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(t *testing.T, r *registry.Registry, task registry.Task, o *registry.AnswerOffer)
		want   error
	}{
		"a newer revision carries it": {func(t *testing.T, r *registry.Registry, task registry.Task, _ *registry.AnswerOffer) {
			t.Helper()
			if err := r.ReplaceQuestions(t.Context(), task.ID, 2, ordinaryTwo()); err != nil {
				t.Fatal(err)
			}
		}, registry.ErrStaleRevision},
		"another text": {func(_ *testing.T, _ *registry.Registry, _ registry.Task, o *registry.AnswerOffer) {
			o.TextHash = registry.QuestionTextHash("Another question?")
		}, registry.ErrStaleRevision},
		"no such option": {func(_ *testing.T, _ *registry.Registry, _ registry.Task, o *registry.AnswerOffer) { o.Answer = "Never" }, registry.ErrStaleRevision},
		"no such question": {func(_ *testing.T, _ *registry.Registry, _ registry.Task, o *registry.AnswerOffer) { o.Index = 7 },
			registry.ErrNotFound},
		"an option that decides": {func(_ *testing.T, _ *registry.Registry, task registry.Task, o *registry.AnswerOffer) {
			*o = offerOf(task.ID, 1, 1, "click", "No")
		}, registry.ErrNotOrdinary},
		"a decision": {func(t *testing.T, r *registry.Registry, task registry.Task, _ *registry.AnswerOffer) {
			t.Helper()
			if err := r.BindQuestionKind(t.Context(), mustQuestions(t, r, task.ID)[0].ID, registry.QuestionAsked); err != nil {
				t.Fatal(err)
			}
		}, registry.ErrNotOrdinary},
		"a decision in free text": {func(t *testing.T, r *registry.Registry, task registry.Task, o *registry.AnswerOffer) {
			t.Helper()
			if err := r.BindQuestionKind(t.Context(), mustQuestions(t, r, task.ID)[0].ID, registry.QuestionStop); err != nil {
				t.Fatal(err)
			}
			o.Option = false
		}, registry.ErrNotOrdinary},
		"a kind not known": {func(t *testing.T, r *registry.Registry, task registry.Task, o *registry.AnswerOffer) {
			t.Helper()
			if err := r.ReplaceQuestions(t.Context(), task.ID, 2, askTwo()); err != nil {
				t.Fatal(err)
			}
			o.Revision = 2
		}, registry.ErrNotOrdinary},
		"a task that ended": {func(t *testing.T, r *registry.Registry, task registry.Task, _ *registry.AnswerOffer) {
			t.Helper()
			if err := r.TransitionTask(t.Context(), task.ID, []string{task.State}, registry.TaskStopped, nil); err != nil {
				t.Fatal(err)
			}
		}, registry.ErrConflict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := registrytest.Open(t)
			task := asked(t, r, "PR-12405", ordinaryTwo())
			o := offerOf(task.ID, 1, 0, "click", sevenDays)
			tc.change(t, r, task, &o)
			if _, _, err := r.TakeOffer(t.Context(), o); !errors.Is(err, tc.want) {
				t.Fatalf("the offer got %v, want %v", err, tc.want)
			}
			for _, q := range mustQuestions(t, r, task.ID) {
				if q.Answer != "" || q.State == registry.QuestionAnswered {
					t.Errorf("question %+v was answered by a refused offer", q)
				}
			}
			var n int
			if err := r.DBForTest().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM answer_receipts").Scan(&n); err != nil || n != 0 {
				t.Errorf("%d receipts kept (%v), want none", n, err)
			}
		})
	}
}

// Questions asked before the kinds are of no known kind after the
// migration, so none of them takes an answer from Slack.
func TestAQuestionFromBeforeTheKindsIsNotOrdinary(t *testing.T) {
	t.Parallel()
	r := registrytest.Open(t)
	task := createTask(t, r, "PR-12406")
	if _, err := r.DBForTest().ExecContext(t.Context(), `INSERT INTO questions (task_id, revision, idx, text, options_json, asked_at)
		VALUES (?, 1, 0, ?, '[{"label":"Seven days before it expires","means":"","effect":"text"}]', '2026-11-03T10:00:00Z')`,
		task.ID, askTwo()[0].Text); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DBForTest().ExecContext(t.Context(), "UPDATE tasks SET question_rev = 1 WHERE id = ?", task.ID); err != nil {
		t.Fatal(err)
	}
	if q := mustQuestions(t, r, task.ID)[0]; q.Kind != "" || q.Options[0].Effect != "" {
		t.Errorf("the old question is %q with option %+v, want neither known", q.Kind, q.Options[0])
	}
	if _, _, err := r.TakeOffer(t.Context(), offerOf(task.ID, 1, 0, "click", sevenDays)); !errors.Is(err, registry.ErrNotOrdinary) {
		t.Fatalf("a click on it got %v, want ErrNotOrdinary", err)
	}
}

// What `magnum buttons serve` reads after its own restart: the request that
// waits with a receipt, then the receipt's result once it is kept.
func TestAReceiptIsFoundWhileItsRequestWaitsAndOnceItAnswered(t *testing.T) {
	t.Parallel()
	r, ctx := registrytest.Open(t), t.Context()
	task := asked(t, r, "PR-12409", ordinaryTwo())
	id, err := r.EnqueueRequest(ctx, "answer", struct{ Receipt string }{"click"})
	if err != nil {
		t.Fatal(err)
	}
	if q, err := r.PendingReceipt(ctx, "answer", "click"); err != nil || q.ID != id {
		t.Errorf("the waiting request is %+v, %v; want %d", q, err, id)
	}
	for _, other := range [][2]string{{"answer", "other"}, {"retry", "click"}} {
		if _, err := r.PendingReceipt(ctx, other[0], other[1]); !errors.Is(err, registry.ErrNotFound) {
			t.Errorf("%v: %v, want ErrNotFound", other, err)
		}
	}
	if _, err := r.ReceiptResult(ctx, "click"); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("the result before the answer: %v, want ErrNotFound", err)
	}
	if _, _, err := r.TakeOffer(ctx, offerOf(task.ID, 1, 0, "click", sevenDays)); err != nil {
		t.Fatal(err)
	}
	if got, err := r.ReceiptResult(ctx, "click"); err != nil || got != "" {
		t.Errorf("the result of a stored answer is %q, %v; want none yet", got, err)
	}
	if err := errors.Join(r.KeepReceiptResult(ctx, "click", "1 answer"), r.CompleteRequest(ctx, id, registry.RequestDone, "1 answer"),
		r.ForgetPayload(ctx, id)); err != nil {
		t.Fatal(err)
	}
	if got, err := r.ReceiptResult(ctx, "click"); err != nil || got != "1 answer" {
		t.Errorf("the result is %q, %v; want the first one", got, err)
	}
	if _, err := r.PendingReceipt(ctx, "answer", "click"); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("an answered request still waits: %v", err)
	}
}

// clicked is a payload that a click sent.
type clicked struct{ Receipt, Words string }

func (c clicked) RequestReceipt() string { return c.Receipt }

// A receipt is one request for good: it is found in every state of the
// request, with the first result, also once the payload is emptied, and
// sending it again adds nothing.
func TestAReceiptFindsItsRequestInEveryState(t *testing.T) {
	t.Parallel()
	for state, answers := range map[string]bool{registry.RequestDone: true, registry.RequestFailed: false} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r, ctx := registrytest.Open(t), t.Context()
			task := asked(t, r, "PR-12410", ordinaryTwo())
			if _, _, err := r.RequestByReceipt(ctx, "click"); !errors.Is(err, registry.ErrNotFound) {
				t.Fatalf("before the click: %v, want ErrNotFound", err)
			}
			id, err := r.EnqueueRequest(ctx, "answer", clicked{"click", sevenDays})
			if err != nil {
				t.Fatal(err)
			}
			again := func(want string, stored bool, result string) {
				t.Helper()
				if got, err := r.EnqueueRequest(ctx, "answer", clicked{"click", sevenDays}); err != nil || got != id {
					t.Errorf("the click sent again is request %d (%v), want %d", got, err, id)
				}
				q, answered, err := r.RequestByReceipt(ctx, "click")
				if err != nil || q.ID != id || q.State != want || answered != stored || q.Result != result || q.Receipt != "click" {
					t.Errorf("the receipt finds %+v, answered %t (%v); want request %d %s, answered %t, %q", q, answered, err, id, want, stored, result)
				}
			}
			again(registry.RequestPending, false, "")
			if answers {
				if _, _, err := r.TakeOffer(ctx, offerOf(task.ID, 1, 0, "click", sevenDays)); err != nil {
					t.Fatal(err)
				}
				again(registry.RequestPending, true, "")
			}
			if err := errors.Join(r.CompleteRequest(ctx, id, state, "its first result"), r.ForgetPayload(ctx, id)); err != nil {
				t.Fatal(err)
			}
			again(state, answers, "its first result")
			if ps, err := r.PendingRequests(ctx, 0); err != nil || len(ps) != 0 {
				t.Errorf("pending %+v (%v), want none", ps, err)
			}
		})
	}
	r := registrytest.Open(t)
	if _, _, err := r.RequestByReceipt(t.Context(), ""); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("no receipt: %v, want ErrNotFound", err)
	}
	for range 2 { // requests of no click are never the same one
		if _, err := r.EnqueueRequest(t.Context(), "answer", clicked{}); err != nil {
			t.Error(err)
		}
	}
}

package buttonserve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/needyou"
)

func TestAQuestionGoesToAButtonAndTheClickToTheStoredAnswer(t *testing.T) {
	r := newRig(t)
	first := ordinary("When does the coupon expire?", "Seven days before", "One day before")
	first.Recommended = 1
	id := r.asks("PR-12345", first, ordinary("Who gets the mail?", "The advocate"))
	since := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	r.needs = []needyou.Item{{Key: "other"}, {Key: strconv.FormatInt(id, 10), Topic: "Coupon…", Since: since}}
	r.serve()
	w := r.post(r.waits(id))
	if w.Title != "PR-12345: Coupon expiry" || w.Link != "https://example.atlassian.net/browse/PR-12345" || !w.Since.Equal(since) ||
		w.Kind != "question 1 of 2" || w.AskedRevision != 1 || w.Question != first.Text || len(w.Options) != 2 || !w.Options[1].Recommended {
		t.Fatalf("the wait is %+v", w)
	}
	if o := w.Offers[0]; o.Label != "One day before" || o.Style != buttonwire.StylePrimary || len(w.Offers) != 6 {
		t.Fatalf("the buttons are %+v, want the recommended one first in green, and 6", w.Offers)
	}
	r.wants("the click", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateDone, wordsDone)
	if q := r.question(id, 1, 0); q.State != registry.QuestionAnswered || q.Answer != "One day before" || q.AnsweredVia != registry.AnsweredViaSlack {
		t.Fatalf("the stored answer is %+v", q)
	}
	next := r.post(r.waits(id))
	if next.Kind != "question 2 of 2" || next.Revision <= w.Revision || next.AskedRevision != 1 {
		t.Fatalf("after the answer the wait is %+v, want the second question with a higher revision", next)
	}
	r.wants("the form", r.take(takeOf(offerOf(t, next, "Answer in my words"), "e2", "Only on the paid plans")), buttonwire.StateDone)
	if q := r.question(id, 1, 1); q.Answer != "Only on the paid plans" {
		t.Fatalf("the stored answer is %+v", q)
	}
	l := r.until("the wait ends", func(l buttonwire.List) bool { return len(l.Waits) == 0 && len(l.Ended) == 1 })
	if e := l.Ended[0]; e.Key != w.Key || e.Revision != next.Revision || !strings.Contains(e.Words, "Answered from Slack at "+at(r.question(id, 1, 1).Answered)) {
		t.Errorf("the end is %+v", e)
	}
}

func TestOfTwoClicksTheLaterOneHearsTheAnswerThatStands(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
	r.serve()
	w := r.post(r.waits(id))
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = time.Millisecond })
	a, b := r.take(takeOf(offerOf(t, w, "Now"), "e1", "")), r.take(takeOf(offerOf(t, w, "Later"), "e2", ""))
	r.wants("the first click", a, buttonwire.StateRunning, "works on it")
	r.wants("the second click", b, buttonwire.StateRunning)
	for len(r.requests()) < 2 {
		time.Sleep(time.Millisecond)
	}
	r.tick()
	a, b = r.ends(a.Receipt), r.ends(b.Receipt)
	won := r.question(id, 1, 0).Answer
	if won == "Later" { // the two were sent side by side
		a, b = b, a
	}
	r.wants("the winner", a, buttonwire.StateDone)
	r.wants("the loser", b, buttonwire.StateUsed, "Already answered from Slack", won, "changed nothing")
	r.change(func(o *Options) { o.Timing.First = 5 * time.Second })
	third := r.take(takeOf(offerOf(t, w, "Now"), "e3", ""))
	r.wants("a third click", third, buttonwire.StateUsed, won)
	if n := len(r.requests()); n != 2 {
		t.Errorf("%d requests, want none for a click that came after the answer", n)
	}
}

func TestAnAnswerInMagnumWinsOverALaterClickAndEndsTheMessage(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
	r.serve()
	w := r.post(r.waits(id))
	if _, err := r.reg.EnqueueRequest(t.Context(), factory.ReqAnswer, factory.AnswerPayload{TaskID: id, Revision: 1, Answers: map[int]string{0: "Never"}, Surface: "cli"}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.wants("the click", r.take(takeOf(offerOf(t, w, "Now"), "e1", "")), buttonwire.StateUsed, "Already answered in Magnum", "“Never”")
	l := r.until("the end", func(l buttonwire.List) bool { return len(l.Ended) == 1 })
	if !strings.HasPrefix(l.Ended[0].Words, "Answered in Magnum at ") || strings.Contains(l.Ended[0].Words, "Never") || l.Ended[0].Revision != w.Revision {
		t.Errorf("the end is %+v", l.Ended[0])
	}
}

func TestADeliveryThatComesAgainGetsTheFirstOutcomeAndSendsNothing(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"), ordinary("Who?", "Ann"))
	r.serve()
	w := r.post(r.waits(id))
	button := takeOf(offerOf(t, w, "Now"), "e1", "")
	first := r.take(button)
	form := takeOf(offerOf(t, r.post(r.waits(id)), "Answer in my words"), "e2", "Bob")
	second := r.take(form)
	r.wants("the click", first, buttonwire.StateDone)
	r.wants("the form", second, buttonwire.StateDone)
	for _, when := range []string{"at once", "after a restart"} {
		if again := r.take(button); again != first {
			t.Errorf("the click again %s: %+v, want %+v", when, again, first)
		}
		if again := r.take(form); again != second {
			t.Errorf("the form again %s: %+v, want %+v", when, again, second)
		}
		r.restart()
	}
	if n := len(r.requests()); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

// A restart cuts the run at each place between the click and its result; the next run ends each click once.
func TestARestartBetweenTheClickAndItsResultLosesNothingAndSendsNothingTwice(t *testing.T) {
	for name, cut := range map[string]struct {
		before   func(r *rig, c click) // what the run did before it was cut
		requests int
		words    string
	}{
		"written down, not sent": {func(*rig, click) {}, 1, wordsDone},
		"sent": {func(r *rig, c click) {
			if err := r.server.enqueue(r.t.Context(), c); err != nil {
				r.t.Fatal(err)
			}
		}, 1, wordsDone},
		"sent and answered": {func(r *rig, c click) {
			if err := r.server.enqueue(r.t.Context(), c); err != nil {
				r.t.Fatal(err)
			}
			r.tick()
		}, 1, wordsDone},
		"sent, and its offer forgotten since": {func(r *rig, c click) {
			if err := r.server.enqueue(r.t.Context(), c); err != nil {
				r.t.Fatal(err)
			}
			if _, err := r.journal.db.ExecContext(r.t.Context(), "DELETE FROM offers"); err != nil {
				r.t.Fatal(err)
			}
		}, 1, wordsDone},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
			r.serve()
			w := r.post(r.waits(id))
			r.stop()
			take := takeOf(offerOf(t, w, "Now"), "e1", "")
			take.Offer = hashID(take.Offer)
			ctx := t.Context()
			c, _, err := r.journal.begin(ctx, click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
			if err != nil {
				t.Fatal(err)
			}
			cut.before(r, c)
			r.serve()
			r.tick()
			r.wants("the click", r.ends("receipt-1"), buttonwire.StateDone, cut.words)
			if q := r.question(id, 1, 0); q.Answer != "Now" {
				t.Errorf("the answer is %q", q.Answer)
			}
			if n := len(r.requests()); n != cut.requests {
				t.Errorf("%d requests, want %d", n, cut.requests)
			}
		})
	}
}

// A click that an earlier run may have sent gets no "nothing was done" from a read that fails.
func TestAClickOfAnEarlierRunWaitsUntilWhatBecameOfItReads(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
	r.serve()
	w := r.post(r.waits(id))
	r.stop()
	take := takeOf(offerOf(t, w, "Now"), "e1", "")
	take.Offer = hashID(take.Offer)
	if _, _, err := r.journal.begin(t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()}); err != nil {
		t.Fatal(err)
	}
	stands := func(what string) {
		t.Helper()
		r.serve()
		time.Sleep(100 * time.Millisecond)
		r.wants(what, *r.ask(buttonwire.Request{Type: buttonwire.RequestResult, Receipt: "receipt-1"}).Result, buttonwire.StateRunning)
		r.stop()
	}
	r.dbGone = ".gone"
	stands("without the registry")
	r.dbGone = ""
	r.serve()
	r.wants("the click", r.ends("receipt-1"), buttonwire.StateDone)
}

func TestAStoppedDaemonIsSaidAndTheClickEndsWhenItRunsOrWhenItIsTooLate(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
	r.serve()
	w := r.post(r.waits(id))
	r.set(func() { r.up = false })
	r.change(func(o *Options) { o.Timing.First = 300 * time.Millisecond })
	res := r.take(takeOf(offerOf(t, w, "Now"), "e1", ""))
	for end := time.Now().Add(15 * time.Second); res.Words == wordsRuns && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		res = *r.ask(buttonwire.Request{Type: buttonwire.RequestResult, Receipt: res.Receipt}).Result
	}
	r.wants("the click", res, buttonwire.StateRunning, "Nothing was done yet", "does not run", "It takes this click if it starts by ", "the buttons come back")
	r.set(func() { r.ahead = requestOver + time.Minute })
	r.wants("the click, too late", r.ends(res.Receipt), buttonwire.StateRefused, "Nothing was done", "Choose again")
	r.set(func() { r.ahead = 0; r.up = true })
	r.change(func(o *Options) { o.Timing.First = 5 * time.Second })
	r.wants("a new click", r.take(takeOf(offerOf(t, w, "Later"), "e2", "")), buttonwire.StateUsed, "Now") // the first request was not 30 minutes old for the daemon
}

func TestAClickCutBeforeItWasSentIsNotSentLongAfter(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
	r.serve()
	w := r.post(r.waits(id))
	r.stop()
	take := takeOf(offerOf(t, w, "Now"), "e1", "")
	take.Offer = hashID(take.Offer)
	if _, _, err := r.journal.begin(t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()}); err != nil {
		t.Fatal(err)
	}
	r.set(func() { r.ahead = requestLife + time.Minute })
	r.serve()
	r.wants("the click", r.ends("receipt-1"), buttonwire.StateRefused, "Nothing was done")
	if n := len(r.requests()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
}

func TestANewRevisionMakesTheOldButtonStaleAndShowsTheQuestionAgain(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
	r.serve()
	old := r.post(r.waits(id))
	if err := r.reg.ReplaceQuestions(t.Context(), id, 2, []registry.Question{ordinary("When?", "Now", "Later"), ordinary("Who?", "Ann")}); err != nil {
		t.Fatal(err)
	}
	r.wants("the old button", r.take(takeOf(offerOf(t, old, "Now"), "e1", "")), buttonwire.StateStale, "The questions changed at ", "Nothing was done")
	w := r.waits(id)
	if w.Revision <= old.Revision || w.AskedRevision != 2 || w.Kind != "question 1 of 2" || offerOf(t, w, "Now").ID == offerOf(t, old, "Now").ID {
		t.Errorf("the wait is %+v, want the new revision with new buttons", w)
	}
	if err := errors.Join(r.reg.TransitionTask(t.Context(), id, []string{registry.TaskNeedsYou}, registry.TaskActive, nil),
		r.reg.ReplaceQuestions(t.Context(), id, 3, nil)); err != nil {
		t.Fatal(err)
	}
	r.until("the void ends the wait", func(l buttonwire.List) bool {
		return len(l.Waits) == 0 && len(l.Ended) == 1 && strings.Contains(l.Ended[0].Words, "The questions changed in Magnum at ")
	})
}

func TestATaskThatEndsEndsItsWait(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	if err := r.reg.TransitionTask(t.Context(), id, []string{registry.TaskNeedsYou}, registry.TaskStopped, nil); err != nil {
		t.Fatal(err)
	}
	r.wants("a click after the end", r.take(takeOf(offerOf(t, w, "Now"), "e1", "")), buttonwire.StateStale, "The task is stopped at ")
	l := r.until("the end", func(l buttonwire.List) bool { return len(l.Ended) == 1 })
	if !strings.Contains(l.Ended[0].Words, "The task is stopped in Magnum at ") {
		t.Errorf("the end is %+v", l.Ended[0])
	}
	r.set(func() { r.ahead = 100 * 24 * time.Hour })
	r.server.look(t.Context())
	if l := r.list(); len(l.Ended) != 1 {
		t.Errorf("100 days later the list is %+v, want the end of the card that Slack still shows", l)
	}
	clear(r.cards)
	if l := r.list(); len(l.Ended) != 0 {
		t.Errorf("the end %+v is named with no card open", l.Ended)
	}
}

// What does not read ends nothing: no registry, and one task's questions.
func TestAReadThatFailsEndsNoWait(t *testing.T) {
	r := newRig(t)
	a, b := r.asks("PR-1", ordinary("When?", "Now")), r.asks("PR-2", ordinary("Who?", "Ann"))
	r.serve()
	r.post(r.waits(a))
	if _, err := r.rawDB().ExecContext(t.Context(), "UPDATE questions SET options_json = 'broken', state = 'voided' WHERE task_id = ?", a); err != nil {
		t.Fatal(err)
	}
	r.server.look(t.Context())
	if l := r.list(); len(l.Waits) != 1 || l.Waits[0].Key != strconv.FormatInt(b, 10) || len(l.Ended) != 0 {
		t.Errorf("with one task unread the list is %+v, want the other wait and no end", l)
	}
	r.change(func(o *Options) { o.FactoryDB += ".gone" })
	r.server.look(t.Context())
	if l := r.list(); len(l.Waits) != 1 || len(l.Ended) != 0 {
		t.Errorf("without a registry the list is %+v, want it as it was", l)
	}
	w := r.post(r.list().Waits[0])
	r.wants("a click then", r.take(takeOf(offerOf(t, w, "Ann"), "e1", "")), buttonwire.StateRefused, "Nothing was done", "cannot be read")
}

func TestAQuestionThatDecidesHasNoButton(t *testing.T) {
	r := newRig(t)
	stop := ordinary("Drop it?", "drop", "Go on")
	stop.Kind = registry.QuestionStop
	id := r.asks("PR-1", stop)
	mixed := ordinary("What about the column?", "drop", "Rename it")
	mixed.Options[0].Effect = "drop"
	second := r.asks("PR-2", mixed)
	r.serve()
	if w := r.waits(id); len(w.Offers) != 0 || w.Kind != "decision" || !w.Options[0].OnlyInMagnum || !w.Options[1].OnlyInMagnum {
		t.Errorf("a stop is %+v, want it without a button", w)
	}
	if w := r.waits(second); len(w.Offers) != 5 || !w.Options[0].OnlyInMagnum || w.Options[1].OnlyInMagnum {
		t.Errorf("a question with a drop is %+v, want 5 buttons and none for the drop", w)
	}
	form := r.post(r.waits(second))
	r.wants("words that decide", r.take(takeOf(offerOf(t, form, "Answer in my words"), "e2", "drop")), buttonwire.StateRefused, "decide more than an answer")
	r.wants("the form again", r.take(takeOf(offerOf(t, form, "Answer in my words"), "e3", "Keep both for a month")), buttonwire.StateDone)
}

// The factory binds an open question to a decision while its message stands: its offers end, and the message says where
// to answer.
func TestAKindThatChangesEndsTheOffersThatWereMade(t *testing.T) {
	for _, kind := range []string{registry.QuestionPushHold, registry.QuestionAsked} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t)
			id := r.asks("PR-1", ordinary("When?", "Now"))
			r.serve()
			old := r.post(r.waits(id))
			// Sent while it was ordinary, and bound before the daemon took it.
			r.set(func() { r.held = true })
			r.change(func(o *Options) { o.Timing.First = time.Millisecond })
			sent := r.take(takeOf(offerOf(t, old, "Now"), "e1", ""))
			for len(r.requests()) == 0 {
				time.Sleep(time.Millisecond)
			}
			if err := r.reg.BindQuestionKind(t.Context(), r.question(id, 1, 0).ID, kind); err != nil {
				t.Fatal(err)
			}
			r.set(func() { r.held = false })
			r.tick()
			r.wants("the click on its way", r.ends(sent.Receipt), buttonwire.StateRefused, "Nothing was done", "Answer in Magnum")
			r.change(func(o *Options) { o.Timing.First = 5 * time.Second })
			for i, label := range []string{"Now", "Answer in my words", "Remind me in 1 hour"} {
				text := ""
				if i == 1 {
					text = "Later"
				}
				r.wants(label, r.take(takeOf(offerOf(t, old, label), "late"+strconv.Itoa(i), text)), buttonwire.StateRefused, "Nothing was done", "Answer in Magnum")
			}
			if n := len(r.requests()); n != 1 {
				t.Errorf("%d requests, want none for a click after the change", n)
			}
			if q := r.question(id, 1, 0); q.State != registry.QuestionOpen {
				t.Errorf("the question is %s", q.State)
			}
			w := r.waits(id)
			if w.Revision <= old.Revision || len(w.Offers) != 0 || !w.Options[0].OnlyInMagnum || !strings.Contains(w.Context, "in Magnum") {
				t.Errorf("the wait is %+v, want a new revision without buttons that says where to answer", w)
			}
			if l := r.list(); len(l.Ended) != 0 {
				t.Errorf("the wait ended: %+v", l.Ended)
			}
		})
	}
}

func TestAReminderKeepsTheMessageQuietAndAsksAgainOnlyIfTheWaitStands(t *testing.T) {
	r := newRig(t)
	a, b := r.asks("PR-1", ordinary("When?", "Now")), r.asks("PR-2", ordinary("Who?", "Ann"))
	r.serve()
	wa, wb := r.post(r.waits(a)), r.post(r.waits(b))
	due := at(r.now().Add(time.Hour))
	res := r.take(takeOf(offerOf(t, wa, "Remind me in 1 hour"), "e1", ""))
	if due2 := at(r.now().Add(time.Hour)); !strings.Contains(res.Words, due) && !strings.Contains(res.Words, due2) {
		t.Errorf("the words %q do not name %s", res.Words, due)
	}
	r.wants("the reminder", res, buttonwire.StateDone, "Quiet until ", "if it still waits")
	r.wants("the other one", r.take(takeOf(offerOf(t, wb, "Remind me in 1 hour"), "e2", "")), buttonwire.StateDone)
	if n := len(r.requests()); n != 0 {
		t.Errorf("%d requests, want none for a reminder", n)
	}
	r.set(func() { r.ahead = 59 * time.Minute })
	if w := r.waits(a); w.Revision != wa.Revision {
		t.Error("the message changed before the reminder was due")
	}
	r.restart() // the reminder is written down
	r.wants("the answer meanwhile", r.take(takeOf(offerOf(t, wb, "Ann"), "e3", "")), buttonwire.StateDone)
	r.set(func() { r.ahead = 61 * time.Minute })
	w := r.waits(a)
	if w.Revision <= wa.Revision || w.AskedRevision != 1 || w.Question != "When?" || wa.Reminded != 0 || w.Reminded < r.now().Unix()-60 {
		t.Errorf("the due reminder gives %+v, want the same question with a higher revision", w)
	}
	r.restart()
	if again := r.waits(a); again.Revision != w.Revision || again.Reminded != w.Reminded {
		t.Error("a due reminder asks again and again")
	}
	if l := r.list(); len(l.Waits) != 1 {
		t.Errorf("the answered one is asked again: %+v", l.Waits)
	}
	r.wants("the first message's button", r.take(takeOf(offerOf(t, wa, "Now"), "e4", "")), buttonwire.StateDone)
}

func TestAReminderChangesNoOtherReminderAndNoOtherQuestion(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"), ordinary("Who?", "Ann"))
	r.serve()
	w := r.post(r.waits(id))
	r.wants("the first", r.take(takeOf(offerOf(t, w, "Remind me tomorrow"), "e1", "")), buttonwire.StateDone)
	quiet, err := r.journal.waits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	due := quiet[w.Key].remind
	r.wants("a second one", r.take(takeOf(offerOf(t, w, "Remind me in 1 hour"), "e2", "")), buttonwire.StateRefused, "Nothing was done", "quiet until "+at(due)+" already")
	r.wants("the answer", r.take(takeOf(offerOf(t, w, "Now"), "e3", "")), buttonwire.StateDone)
	next := r.post(r.waits(id))
	// The poll put the second question under the same key after the check of the first one's click.
	c := click{receipt: "x", offer: offer{key: w.Key, revision: w.Revision}}
	if got, ok, err := r.journal.remind(t.Context(), c, r.now(), refused("x"), r.now()); err != nil || ok || !got.remind.IsZero() || got.revision != next.Revision {
		t.Errorf("a reminder of the first question on the second one: %+v, %v, %v; want nothing done", got, ok, err)
	}
}

// The reminder and the click's outcome are one write: a restart finds both or neither.
func TestAReminderIsWrittenDownWithItsClicksOutcome(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	r.stop()
	take := takeOf(offerOf(t, w, "Remind me in 1 hour"), "e1", "")
	take.Offer = hashID(take.Offer)
	c, _, err := r.journal.begin(t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
	if err != nil {
		t.Fatal(err)
	}
	if res := r.server.remind(t.Context(), c); res.State != buttonwire.StateDone {
		t.Fatalf("the reminder: %+v", res)
	}
	r.serve()
	r.wants("after a restart", r.ends("receipt-1"), buttonwire.StateDone, "Quiet until ")
}

func TestALookThatReadTheWaitBeforeAReminderDoesNotWipeIt(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	read := func() wait {
		t.Helper()
		all, err := r.journal.waits(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return all[w.Key]
	}
	old := read()
	r.wants("the reminder", r.take(takeOf(offerOf(t, w, "Remind me in 1 hour"), "e1", "")), buttonwire.StateDone)
	next := old
	next.revision++
	if err := r.journal.show(t.Context(), old, next, nil, time.Time{}); !errors.Is(err, errMoved) || read().remind.IsZero() {
		t.Errorf("show: %v, and the wait is %+v; want it refused and the reminder kept", err, read())
	}
}

func TestAReminderStandsWhenItsQuestionChangesItsLook(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	r.wants("the reminder", r.take(takeOf(offerOf(t, w, "Remind me in 1 hour"), "e1", "")), buttonwire.StateDone)
	if err := r.reg.BindQuestionKind(t.Context(), r.question(id, 1, 0).ID, registry.QuestionPushHold); err != nil {
		t.Fatal(err)
	}
	quiet := r.waits(id)
	if quiet.Revision <= w.Revision || quiet.Reminded != 0 {
		t.Errorf("the bound question is %+v, want an edit that asks for no new message", quiet)
	}
	r.set(func() { r.ahead = 61 * time.Minute })
	due := r.waits(id)
	if due.Revision <= quiet.Revision || due.Reminded == 0 {
		t.Errorf("the due reminder gives %+v, want a new message", due)
	}
	if err := r.reg.ReplaceQuestions(t.Context(), id, 2, []registry.Question{ordinary("Who?", "Ann")}); err != nil {
		t.Fatal(err)
	}
	if next := r.waits(id); next.Revision <= due.Revision || next.Reminded != due.Reminded {
		t.Errorf("the next question is %+v, want the last reminder's time kept", next)
	}
}

// A look that read the task right before its next questions came sees those: the card is edited, and does not end.
func TestALookBetweenTwoBatchesOfQuestionsEndsNoCard(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	r.stop()
	before, err := r.reg.TaskByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reg.ReplaceQuestions(t.Context(), id, 2, []registry.Question{ordinary("Who?", "Ann")}); err != nil {
		t.Fatal(err)
	}
	if x, err := r.server.see(t.Context(), r.reg, before, wait{}); err != nil || !x.open || x.ask.Question != "Who?" {
		t.Errorf("the look saw %+v, %v; want the next question open", x, err)
	}
}

func TestButtonsAreRenewedBeforeTheyExpireAndAnOldOneSaysSo(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	old := r.post(r.waits(id))
	r.set(func() { r.ahead = renewAfter + time.Hour })
	w := r.post(r.waits(id))
	if w.Revision <= old.Revision {
		t.Error("the buttons were not renewed")
	}
	r.set(func() { r.ahead = offerLife + time.Hour })
	r.wants("the old button", r.take(takeOf(offerOf(t, old, "Now"), "e1", "")), buttonwire.StateStale, "too old", "Nothing was done")
	r.wants("the renewed one", r.take(takeOf(offerOf(t, w, "Now"), "e2", "")), buttonwire.StateDone)
}

// The factory may refuse a click while serve is down, and take the same answer later: the first outcome stands.
func TestAClickThatWasRefusedWhileServeWasDownIsNotSentAgain(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
	r.serve()
	w := r.post(r.waits(id))
	r.stop()
	take := takeOf(offerOf(t, w, "Now"), "e1", "")
	take.Offer = hashID(take.Offer)
	c, _, err := r.journal.begin(t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
	if err == nil {
		err = r.server.enqueue(t.Context(), c)
	}
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.Buttons.Enabled = false
	r.tick()
	r.cfg.Buttons.Enabled = true
	r.serve()
	r.wants("the click", r.ends("receipt-1"), buttonwire.StateRefused, "Nothing was done")
	r.tick()
	if q, n := r.question(id, 1, 0), len(r.requests()); q.State != registry.QuestionOpen || n != 1 {
		t.Errorf("the question is %s after %d requests, want it open after one", q.State, n)
	}
}

func TestAnAnswerThatIsStoredIsNotJudgedByTheConfigOfALaterRun(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	r.stop()
	take := takeOf(offerOf(t, w, "Now"), "e1", "")
	take.Offer = hashID(take.Offer)
	c, _, err := r.journal.begin(t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
	if err == nil {
		err = r.server.enqueue(t.Context(), c)
	}
	if err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.cfg.Buttons.SlackUser = "U0000000009"
	r.serve()
	r.wants("the click", r.ends("receipt-1"), buttonwire.StateDone)
}

func TestAClickThatIsNotWrittenDownMayBeSentAgain(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	rename := func(from, to string) {
		t.Helper()
		if _, err := r.journal.db.ExecContext(t.Context(), "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}
	take := takeOf(offerOf(t, w, "Now"), "e1", "")
	rename("clicks", "gone")
	if rep := r.ask(buttonwire.Request{Type: buttonwire.RequestTake, Take: &take}); rep.Type != buttonwire.ReplyError {
		t.Errorf("the reply is %+v, want an error and no outcome", rep)
	}
	rename("gone", "clicks")
	r.wants("the same delivery again", r.take(take), buttonwire.StateDone)
}

func TestAClickKeepsWhatItWasForWhenItsOfferIsGone(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"), ordinary("Who?", "Ann"))
	r.serve()
	w := r.post(r.waits(id))
	r.wants("the reminder", r.take(takeOf(offerOf(t, w, "Remind me in 4 hours"), "e1", "")), buttonwire.StateDone)
	r.set(func() { r.ahead = 60 * 24 * time.Hour })
	r.waits(id)
	var offers int
	var task int64
	var asked, idx int
	var group, reminder string
	err := r.journal.db.QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM offers WHERE hash = offer_hash), task, asked_revision, idx, grp, reminder
		FROM clicks WHERE envelope = 'e1'`).Scan(&offers, &task, &asked, &idx, &group, &reminder)
	if err != nil || offers != 0 || task != id || asked != 1 || idx != 0 || group != "remind" || reminder != "4h" {
		t.Errorf("%d offers, task %d, question %d of revision %d, %s %s, %v; want the reminder of 4 hours on task %d", offers, task, idx, asked, group, reminder, err, id)
	}
}

// After a restart the ids are new ones, and the ones a message shows work on, for the same revision.
func TestTheButtonsOfAMessageWorkAfterARestart(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	old := r.post(r.waits(id))
	r.restart()
	w := r.waits(id)
	if w.Revision != old.Revision || w.Offers[0].ID == old.Offers[0].ID {
		t.Errorf("after a restart the wait is %+v, want the same revision and new ids", w)
	}
	r.wants("the old button", r.take(takeOf(old.Offers[0], "e1", "")), buttonwire.StateDone)
}

func TestAClickIsRefusedUnlessItIsYoursOnThePostedMessage(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.waits(id)
	now, own := offerOf(t, w, "Now"), offerOf(t, w, "Answer in my words")
	r.wants("before the message is posted", r.take(takeOf(now, "e0", "")), buttonwire.StateRefused, "another message")
	r.post(w)
	for name, tc := range map[string]struct {
		offer  buttonwire.Offer
		change func(*buttonwire.Take)
		state  buttonwire.State
		words  string
	}{
		"another user":    {now, func(t *buttonwire.Take) { t.User = "U0000000001" }, buttonwire.StateRefused, "Only the Slack user"},
		"another team":    {now, func(t *buttonwire.Take) { t.Team = "T0000000001" }, buttonwire.StateRefused, "Only the Slack user"},
		"another message": {now, func(t *buttonwire.Take) { t.TS = "1700000000.000002" }, buttonwire.StateRefused, "another message"},
		"another channel": {now, func(t *buttonwire.Take) { t.Channel = "C0000000001" }, buttonwire.StateRefused, "another message"},
		"unknown":         {now, func(t *buttonwire.Take) { t.Offer = strings.Repeat("x", 26) }, buttonwire.StateUnknown, "does not know"},
		"a hash":          {now, func(t *buttonwire.Take) { t.Offer = hashID(t.Offer) }, buttonwire.StateUnknown, "does not know"},
		"a text":          {now, func(t *buttonwire.Take) { t.Text = "Later" }, buttonwire.StateRefused, "Nothing was done"},
		"an empty form":   {own, func(*buttonwire.Take) {}, buttonwire.StateRefused, "Nothing was done"},
		"a blank form":    {own, func(t *buttonwire.Take) { t.Text = " \n" }, buttonwire.StateRefused, "Nothing was done"},
	} {
		take := takeOf(tc.offer, "e-"+strings.ReplaceAll(name, " ", "-"), "")
		tc.change(&take)
		if len(take.Offer) > 64 {
			t.Fatal("the test's offer is too long")
		}
		r.wants(name, r.take(take), tc.state, tc.words)
	}
	if n := len(r.requests()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
	// Even if serve took another user's click, the daemon would not.
	other := config.Defaults()
	other.Buttons = config.Buttons{Enabled: true, SlackTeam: team, SlackUser: "U0000000001"}
	r.change(func(o *Options) { o.Config = other })
	take := takeOf(now, "e9", "")
	take.User = "U0000000001"
	r.wants("the daemon's own check", r.take(take), buttonwire.StateRefused, "only the Slack user")
}

func TestTheJournalHoldsNoIDInClearAndNoWordsOfAClickThatEnded(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When does the secret plan start?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	r.wants("the form", r.take(takeOf(offerOf(t, w, "Answer in my words"), "e1", "On the day of the launch")), buttonwire.StateDone)
	for _, table := range []string{"waits", "offers", "posted", "clicks"} {
		t.Run(table, func(t *testing.T) {
			rows, err := r.journal.db.QueryContext(t.Context(), "SELECT * FROM "+table)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			cols, _ := rows.Columns()
			n := 0
			for rows.Next() {
				n++
				vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					t.Fatal(err)
				}
				for i, v := range vals {
					s, _ := v.(string)
					if slices.ContainsFunc(w.Offers, func(o buttonwire.Offer) bool { return strings.Contains(s, o.ID) }) || strings.Contains(s, "secret plan") ||
						(table == "clicks" && strings.Contains(s, "launch")) {
						t.Errorf("%s.%s holds %q", table, cols[i], s)
					}
				}
			}
			if err := rows.Err(); err != nil || n == 0 {
				t.Errorf("%s: %d rows, %v", table, n, err)
			}
		})
	}
}

func TestALostJournalStartsAboveTheRevisionsSlackKnows(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	old := r.waits(id)
	r.stop()
	for _, q := range []string{"DELETE FROM waits", "DELETE FROM offers"} {
		if _, err := r.journal.db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	r.serve() // within the same second
	if w := r.waits(id); w.Revision <= old.Revision {
		t.Errorf("the revision is %d after %d", w.Revision, old.Revision)
	}
}

// The journal is lost, and so is what it knew of a card that Slack shows: the registry says whether it is over.
func TestACardThatALostJournalForgotEndsOnceItsTaskAsksNothing(t *testing.T) {
	r := newRig(t)
	over, open, broken := r.asks("PR-1", ordinary("When?", "Now")), r.asks("PR-2", ordinary("Who?", "Ann")), r.asks("PR-3", ordinary("Why?", "So"))
	r.serve()
	for _, id := range []int64{over, open, broken} {
		r.post(r.waits(id))
	}
	r.cards["77"], r.cards["other/x#1"] = buttonwire.Card{Key: "77", Revision: 5}, buttonwire.Card{Key: "other/x#1", Revision: 6}
	r.stop()
	if err := r.reg.TransitionTask(t.Context(), over, []string{registry.TaskNeedsYou}, registry.TaskStopped, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rawDB().ExecContext(t.Context(), "UPDATE questions SET options_json = 'broken' WHERE task_id = ?", broken); err != nil {
		t.Fatal(err)
	}
	if _, err := r.journal.db.ExecContext(t.Context(), "DELETE FROM waits"); err != nil {
		t.Fatal(err)
	}
	r.serve()
	r.list()
	r.server.look(t.Context())
	l := r.list()
	var ended []string
	for _, e := range l.Ended {
		ended = append(ended, e.Key)
		if e.Revision < r.cards[e.Key].Revision {
			t.Errorf("the end of %s is of revision %d, below the card's %d", e.Key, e.Revision, r.cards[e.Key].Revision)
		}
	}
	slices.Sort(ended)
	if want := []string{strconv.FormatInt(over, 10), "77", "other/x#1"}; !slices.Equal(ended, want) || len(l.Waits) != 1 {
		t.Errorf("ended %v, %d waits; want %v ended and the open one listed", ended, len(l.Waits), want)
	}
}

func TestEndedWaitsKeepNoQuestionOutAndComeInParts(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	for i := range 200 {
		key := strconv.Itoa(1000 + i)
		if err := r.journal.endLost(t.Context(), key, 7, strings.Repeat("<", 900), r.now()); err != nil {
			t.Fatal(err)
		}
		r.cards[key] = buttonwire.Card{Key: key, Revision: 7}
	}
	r.waits(id)
	lists := 0
	for ; len(r.cards) > 0 && lists < 20; lists++ {
		l := r.list()
		if len(l.Waits) != 1 || len(l.Ended) == 0 {
			t.Fatalf("list %d has %d waits and %d ended ones", lists, len(l.Waits), len(l.Ended))
		}
		for _, e := range l.Ended {
			delete(r.cards, e.Key)
		}
	}
	if len(r.cards) > 0 || lists < 2 {
		t.Errorf("%d cards are left after %d lists", len(r.cards), lists)
	}
}

func TestAListTooLargeForOneLineLeavesOutTheNewestWaits(t *testing.T) {
	r := newRig(t)
	for i := range 30 {
		q := ordinary(strings.Repeat("<", 3000), "a")
		q.Context = strings.Repeat("&", 2000)
		r.asks("PR-"+strconv.Itoa(i+1), q)
	}
	r.serve()
	for _, key := range []string{"77", "78", "79", "80"} {
		if err := r.journal.endLost(t.Context(), key, 7, strings.Repeat("<", 900), r.now()); err != nil {
			t.Fatal(err)
		}
		r.cards[key] = buttonwire.Card{Key: key, Revision: 7}
	}
	l := r.list()
	if len(l.Waits) == 0 || len(l.Waits) == 30 || l.Waits[0].Key != "1" || len(l.Ended) != 4 {
		t.Errorf("%d waits from %v, %d ended; want the oldest ones that fit, and the ends", len(l.Waits), l.Waits[0].Key, len(l.Ended))
	}
}

func TestTheJournalIsPrivateAndOneOfAnotherBuildIsRefused(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state", "buttons.db")
	j, err := OpenJournal(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v; want 0600", filepath.Base(p), fi, err)
		}
	}
	if _, err := j.db.ExecContext(context.Background(), "PRAGMA user_version = 9"); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	if _, err := OpenJournal(t.Context(), path); err == nil || !strings.Contains(err.Error(), "schema 9") {
		t.Errorf("a journal of schema 9: %v", err)
	}
}

func TestAnEndToldWhileItStartsIsNoFailure(t *testing.T) {
	r := newRig(t)
	r.serve()
	r.stop()
	ln, err := Listen(t.Context(), r.socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.server.Run(ctx, ln); err != nil {
		t.Errorf("Run: %v, want nil", err)
	}
}

func TestItDoesNotStartWhileTheButtonsAreOff(t *testing.T) {
	t.Parallel()
	if _, err := New(Options{Config: config.Defaults()}); !errors.Is(err, ErrOff) {
		t.Errorf("New: %v, want ErrOff", err)
	}
}

// Serve's words about an end go to the channel: they never hold an answer. The one who clicked too late hears it alone.
func TestNoAnswerIsInTheWordsOfAnEndOrOfAClickThatCounts(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	r.wants("the form", r.take(takeOf(offerOf(t, w, "Answer in my words"), "e1", "On the launch day")), buttonwire.StateDone, wordsDone)
	l := r.until("the end", func(l buttonwire.List) bool { return len(l.Ended) == 1 })
	if words := l.Ended[0].Words; !strings.HasPrefix(words, "Answered from Slack at ") || strings.Contains(words, "launch") {
		t.Errorf("the end says %q", words)
	}
	r.wants("a later click", r.take(takeOf(offerOf(t, w, "Now"), "e2", "")), buttonwire.StateUsed, "“On the launch day”")
}

func TestAClickThatEndedKeepsTheNumberOfItsOptionAndNotItsLabel(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("Which one?", "The first", "Use password=hunter22secret"))
	r.serve()
	w := r.post(r.waits(id))
	r.wants("the click", r.take(takeOf(w.Offers[1], "e1", "")), buttonwire.StateDone)
	if q := r.question(id, 1, 0); q.Answer != "Use password=hunter22secret" {
		t.Errorf("the answer is %q", q.Answer)
	}
	var option string
	var number int
	if err := r.journal.db.QueryRowContext(t.Context(), "SELECT option, number FROM clicks").Scan(&option, &number); err != nil || option != "" || number != 2 {
		t.Errorf("the click keeps %q and number %d, %v; want no label and number 2", option, number, err)
	}
}

func TestAClickCountsFromTheTimeOfItsPress(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 1, 0, 0, time.Local)
	for name, tc := range map[string]struct{ press, want time.Time }{
		"before midnight": {now.Add(-2 * time.Minute), now.Add(-2 * time.Minute)},
		"no time":         {time.Time{}, now},
		"the future":      {now.Add(time.Hour), now},
		"long ago":        {now.Add(-24 * time.Hour), now.Add(-requestOver)},
	} {
		if got := pressed(tc.press, now); !got.Equal(tc.want) {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	late := takeOf(offerOf(t, w, "Remind me in 1 hour"), "e1", "")
	late.At = r.now().Add(-20 * time.Minute)
	r.wants("a reminder that came late", r.take(late), buttonwire.StateDone, "Quiet until "+at(late.At.Add(time.Hour)))
	old := takeOf(offerOf(t, w, "Now"), "e2", "")
	old.At = r.now().Add(-requestLife - 30*time.Second)
	r.wants("an answer that came too late", r.take(old), buttonwire.StateRefused, "Nothing was done")
}

func TestADueReminderDoesNotPassToTheNextQuestion(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"), ordinary("Who?", "Ann"))
	r.serve()
	w := r.post(r.waits(id))
	r.wants("the reminder", r.take(takeOf(offerOf(t, w, "Remind me in 1 hour"), "e1", "")), buttonwire.StateDone)
	r.stop()
	if _, err := r.reg.EnqueueRequest(t.Context(), factory.ReqAnswer, factory.AnswerPayload{TaskID: id, Revision: 1, Answers: map[int]string{0: "Now"}, Surface: "cli"}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.set(func() { r.ahead = 61 * time.Minute })
	r.serve()
	if next := r.waits(id); next.Question != "Who?" || next.Reminded != 0 {
		t.Errorf("the next question is %+v, want it with no reminder", next)
	}
}

// The journal is lost, and the task still needs you, with nothing to answer: its card is over.
func TestACardThatALostJournalForgotEndsWhenItsTaskWaitsOnSomethingElse(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	r.post(r.waits(id))
	r.stop()
	if _, err := r.journal.db.ExecContext(t.Context(), "DELETE FROM waits"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rawDB().ExecContext(t.Context(), "UPDATE questions SET state = 'answered', answer = 'Now' WHERE task_id = ?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rawDB().ExecContext(t.Context(), "UPDATE tasks SET stage = 'ready' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	r.serve()
	r.list()
	r.server.look(t.Context())
	if l := r.list(); len(l.Ended) != 1 {
		t.Errorf("the list is %+v, want the end of the card", l)
	}
}

// A new journal may start on a clock that went back: the card's revision is what the next one must be above.
func TestALostJournalRisesAboveTheCardThatSlackShows(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	old := r.post(r.waits(id))
	r.stop()
	for _, q := range []string{"DELETE FROM waits", "DELETE FROM offers"} {
		if _, err := r.journal.db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	r.set(func() { r.ahead = -time.Minute })
	r.serve()
	r.list()
	w := r.waits(id)
	if w.Revision <= old.Revision {
		t.Errorf("the revision is %d, want it above the card's %d", w.Revision, old.Revision)
	}
	r.post(w)
	r.list()
	if again := r.waits(id); again.Revision != w.Revision {
		t.Errorf("the revision goes on to %d after %d", again.Revision, w.Revision)
	}
}

// Another process has the id that the daemon's lock names: it looks alive, and takes no request.
func TestAClickEndsInTimeWhenTheDaemonOnlyLooksAlive(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = time.Millisecond })
	res := r.take(takeOf(offerOf(t, w, "Now"), "e1", ""))
	for len(r.requests()) == 0 {
		time.Sleep(time.Millisecond)
	}
	r.set(func() { r.ahead = requestOver + time.Minute })
	end := time.Now().Add(5 * time.Second)
	for res.State == buttonwire.StateRunning && time.Now().Before(end) {
		res = *r.ask(buttonwire.Request{Type: buttonwire.RequestResult, Receipt: res.Receipt}).Result
	}
	r.wants("the click", res, buttonwire.StateRefused, "Choose again")
}

func TestAQuestionIsShownWithoutALinkThatSlackMayNotGet(t *testing.T) {
	r := newRig(t)
	r.cfg.Board.Trackers = []string{"http://tracker.example/browse/PR-{num}"}
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	if w := r.waits(id); w.Link != "" || w.Question != "When?" {
		t.Errorf("the wait is %+v, want it without a link", w)
	}
}

// asks.json says who a question waits on, whatever its kind. While it does not read, the message stays as it is.
func TestAQuestionYouAskedOfSomeoneElseHidesNoneOfYours(t *testing.T) {
	r := newRig(t)
	first, second := ordinary("When?", "Now"), ordinary("Who?", "Ann")
	first.Kind, second.Kind = "", ""
	id := r.asks("PR-1", first, second)
	asks := filepath.Join(r.layout.FactoryTaskDir(id), "asks.json")
	write := func(s string) {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(asks), 0o700), os.WriteFile(asks, []byte(s), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	write(`[{"text":"When?"}]`)
	r.serve()
	w := r.post(r.waits(id))
	if w.Question != "Who?" {
		t.Errorf("the wait asks %q, want yours", w.Question)
	}
	write(`{`)
	r.server.look(t.Context())
	if l := r.list(); len(l.Ended) != 0 || slices.ContainsFunc(l.Waits, func(w buttonwire.Wait) bool { return w.Question != "Who?" }) {
		t.Errorf("with an asks.json that does not read the list is %+v", l)
	}
	write(`[{"text":"When?"},{"text":"Who?"}]`)
	if w = r.waits(id); w.Question != "When?" || len(w.Offers) != 0 || !strings.Contains(w.Context, "someone else") {
		t.Errorf("with both asked of someone else the wait is %+v", w)
	}
}

// A card that is made anew while a reminder runs says until when it is quiet and offers no second reminder.
func TestWhileAReminderRunsNoOtherOneIsOffered(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now", "Later"))
	r.serve()
	w := r.post(r.waits(id))
	r.wants("the reminder", r.take(takeOf(offerOf(t, w, "Remind me in 1 hour"), "e1", "")), buttonwire.StateDone)
	if _, err := r.rawDB().ExecContext(t.Context(), "UPDATE questions SET recommended = 1 WHERE task_id = ?", id); err != nil {
		t.Fatal(err)
	}
	reminders := func(w buttonwire.Wait) (n int) {
		for _, o := range w.Offers {
			if o.Group == buttonwire.GroupRemind {
				n++
			}
		}
		return n
	}
	for _, when := range []string{"with another recommendation", "after a restart"} {
		q := r.waits(id)
		if q.Revision <= w.Revision || len(q.Offers) != 3 || reminders(q) != 0 || !strings.HasPrefix(q.Context, "Quiet until "+at(r.now().Add(time.Hour))[:6]) {
			t.Errorf("%s the wait is %+v, want both options, the form and until when it is quiet", when, q)
		}
		r.restart()
	}
	r.set(func() { r.ahead = 61 * time.Minute })
	if due := r.waits(id); reminders(due) != 3 || strings.Contains(due.Context, "Quiet") {
		t.Errorf("the due reminder gives %+v, want the reminders again", due)
	}
}

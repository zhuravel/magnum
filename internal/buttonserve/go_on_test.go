package buttonserve

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/slackbridge/slacktest"
	"github.com/zhuravel/magnum/internal/waitact"
)

const planGone = "the plan is missing"

// waitsAt makes a task that waits on you at stage with no question, and gives its id.
func (r *rig) waitsAt(key, stage string) int64 {
	r.t.Helper()
	task, err := r.reg.CreateTask(r.t.Context(), registry.Task{JiraKey: key, Kind: "feature", Repo: "example/shop", Title: key + ": Coupon expiry",
		State: registry.TaskActive, Stage: stage})
	if err != nil {
		r.t.Fatal(err)
	}
	r.waitAgain(task.ID, planGone)
	return task.ID
}

// waitAgain has task id wait on you for what, from work or in other words.
func (r *rig) waitAgain(id int64, what string) {
	r.t.Helper()
	if err := r.reg.TransitionTask(r.t.Context(), id, []string{registry.TaskActive, registry.TaskNeedsYou}, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("waits_who", "you")
		u.Set("waits_what", what)
		u.Because("a file of its agent is not valid")
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) state(id int64) string {
	r.t.Helper()
	task, err := r.reg.TaskByID(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return task.State
}

// retryInMagnum lets the task go on as `magnum factory retry` does.
func (r *rig) retryInMagnum(id int64) {
	r.t.Helper()
	if _, err := r.reg.EnqueueRequest(r.t.Context(), factory.ReqRetry, factory.RetryPayload{TaskID: id, Surface: "cli"}); err != nil {
		r.t.Fatal(err)
	}
	r.tick()
	if s := r.state(id); s != registry.TaskActive {
		r.t.Fatalf("after your retry the task is %s", s)
	}
}

func (r *rig) ended(id int64) buttonwire.Ended {
	r.t.Helper()
	r.server.look(r.t.Context())
	for _, e := range r.list().Ended {
		if e.Key == strconv.FormatInt(id, 10) {
			return e
		}
	}
	r.t.Fatalf("the wait of task %d did not end: %+v", id, r.list())
	return buttonwire.Ended{}
}

func TestATaskThatWaitsToGoOnGetsAButtonAndTheClickMovesIt(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-12345", "narrow_critic")
	r.serve()
	w := r.post(r.waits(id))
	if w.Title != "PR-12345: Coupon expiry" || w.Link != "https://example.atlassian.net/browse/PR-12345" || w.AskedRevision != 0 ||
		w.Kind != "waits for your go-on" || w.Question != planGone || len(w.Options) != 0 || !strings.Contains(w.Context, "the stage “narrow critic”") ||
		!strings.Contains(w.Context, "accepts nothing and skips nothing") {
		t.Fatalf("the wait is %+v", w)
	}
	if o := w.Offers[0]; o.Label != "Go on" || o.Group != buttonwire.GroupOption || o.Number != 0 || o.Style != buttonwire.StylePrimary || len(w.Offers) != 4 {
		t.Fatalf("the buttons are %+v, want Go on in green and three reminders", w.Offers)
	}
	first := takeOf(w.Offers[0], "e1", "")
	res := r.take(first)
	r.wants("the click", res, buttonwire.StateDone, wordsWentOn)
	ins, err := r.reg.Inputs(t.Context(), id)
	if err != nil || r.state(id) != registry.TaskActive || len(ins) != 1 || ins[0].Kind != registry.InputRetry || ins[0].Surface != factory.SurfaceSlack {
		t.Errorf("the task is %s, your inputs %+v, %v; want it at work after one retry from Slack", r.state(id), ins, err)
	}
	r.wants("another click", r.take(takeOf(w.Offers[0], "e2", "")), buttonwire.StateUsed, "Already went on from Slack at ", "changed nothing")
	if e := r.ended(id); !strings.HasPrefix(e.Words, "Went on from Slack at ") || e.Revision != w.Revision {
		t.Errorf("the end is %+v", e)
	}
	r.restart()
	if again := r.take(first); again != res {
		t.Errorf("the click again after a restart: %+v, want %+v", again, res)
	}
	if n := len(r.requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func TestOfTwoGoOnsThatRunOneMovesTheTask(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	w := r.post(r.waits(id))
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = time.Millisecond })
	a, b := r.take(takeOf(w.Offers[0], "e1", "")), r.take(takeOf(w.Offers[0], "e2", ""))
	r.wants("the first click", a, buttonwire.StateRunning, "works on it")
	for len(r.requests()) < 2 {
		time.Sleep(time.Millisecond)
	}
	r.tick()
	a, b = r.ends(a.Receipt), r.ends(b.Receipt)
	if a.State != buttonwire.StateDone {
		a, b = b, a
	}
	r.wants("the winner", a, buttonwire.StateDone, wordsWentOn)
	r.wants("the loser", b, buttonwire.StateUsed, "went on")
	if ins, err := r.reg.Inputs(t.Context(), id); err != nil || len(ins) != 1 {
		t.Errorf("your inputs are %+v, %v; want one", ins, err)
	}
}

// The task went on, and waits again before its loser's outcome is read: the daemon's word says who won.
func TestTheDaemonsWordThatTheTaskWentOnStandsAlsoWhenItWaitsAgain(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	w := r.post(r.waits(id))
	d, err := r.server.desk(waitact.ActGoOn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	waits, err := r.journal.waits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	res, err := failed(t.Context(), d, offer{purpose: waits[w.Key].purpose}, request{failed: true, used: true, result: "went on already: PR-1 is at coding, nothing was done"})
	if err != nil || res == nil || res.State != buttonwire.StateUsed || !strings.Contains(res.Words, "went on already") {
		t.Errorf("the outcome is %+v, %v; want that another one counted", res, err)
	}
}

func TestAGoOnInMagnumWinsAndEndsTheMessage(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	w := r.post(r.waits(id))
	r.retryInMagnum(id)
	r.wants("the click", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateUsed, "Already went on in Magnum at ")
	if e := r.ended(id); !strings.HasPrefix(e.Words, "Went on in Magnum at ") || !strings.HasSuffix(e.Words, ": you let it go on.") {
		t.Errorf("the end is %+v", e)
	}
	if n := len(r.requests()); n != 1 {
		t.Errorf("%d requests, want yours alone", n)
	}
}

func TestALaterWaitAtTheSameStageIsANewMessageAndTheOldButtonDoesNothing(t *testing.T) {
	for name, looks := range map[string]bool{"seen at work between them": true, "between two looks": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.waitsAt("PR-1", "coding")
			r.serve()
			old := r.post(r.waits(id))
			r.server.looking.Lock() // the loop must not look between the two moves
			r.retryInMagnum(id)
			if !looks {
				r.waitAgain(id, planGone)
			}
			r.server.looking.Unlock()
			if looks {
				r.ended(id)
				r.waitAgain(id, planGone)
			}
			r.wants("the old button", r.take(takeOf(old.Offers[0], "e1", "")), buttonwire.StateUsed, "Already went on in Magnum", "changed nothing")
			w := r.waits(id)
			if w.Revision <= old.Revision || w.Offers[0].ID == old.Offers[0].ID || !looks && w.Reminded <= old.Reminded {
				t.Errorf("the later wait is %+v, want a new revision with new buttons, in a new message", w)
			}
			if s := r.state(id); s != registry.TaskNeedsYou {
				t.Errorf("the task is %s: the old button moved it", s)
			}
			r.post(w)
			r.wants("its own button", r.take(takeOf(w.Offers[0], "e2", "")), buttonwire.StateDone)
		})
	}
}

// The task waits on you all along and says it in other words: the message changes, no new one comes, and it stays quiet.
func TestAWaitInOtherWordsKeepsItsMessageAndItsReminder(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	old := r.post(r.waits(id))
	r.wants("the reminder", r.take(takeOf(offerOf(t, old, "Remind me in 1 hour"), "e1", "")), buttonwire.StateDone, "Quiet until ")
	r.waitAgain(id, "the plan is empty")
	r.wants("the old button", r.take(takeOf(old.Offers[0], "e2", "")), buttonwire.StateRefused, "The wait changed at ", "Nothing was done")
	w := r.waits(id)
	if w.Question != "the plan is empty" || w.Revision <= old.Revision || w.Reminded != 0 || len(w.Offers) != 1 || !strings.HasPrefix(w.Context, "Quiet until ") {
		t.Errorf("the wait is %+v, want the new words in the same message, quiet still", w)
	}
	r.set(func() { r.ahead = 61 * time.Minute })
	if due := r.waits(id); due.Reminded == 0 || len(due.Offers) != 4 {
		t.Errorf("the due reminder gives %+v, want a new message", due)
	}
}

func TestAQuestionThatOpensTakesTheGoOnsPlaceAndBack(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	old := r.post(r.waits(id))
	r.server.looking.Lock() // the click comes before the look
	if err := r.reg.ReplaceQuestions(t.Context(), id, 1, []registry.Question{ordinary("When?", "Now")}); err != nil {
		t.Fatal(err)
	}
	r.wants("the old button", r.take(takeOf(old.Offers[0], "e1", "")), buttonwire.StateRefused, "Nothing was done", "1 open question")
	r.wants("its reminder", r.take(takeOf(old.Offers[1], "e2", "")), buttonwire.StateRefused, "Nothing was done")
	r.server.looking.Unlock()
	w := r.post(r.waits(id))
	if n := len(r.list().Waits); n != 1 || w.Question != "When?" || w.Revision <= old.Revision || w.Reminded <= old.Reminded || w.AskedRevision != 1 {
		t.Errorf("%d waits, the task's is %+v; want its question alone, in a new message", n, w)
	}
	if _, err := r.rawDB().ExecContext(t.Context(), "UPDATE questions SET state = 'voided' WHERE task_id = ?", id); err != nil {
		t.Fatal(err)
	}
	back := r.waits(id)
	if back.Question != planGone || back.Revision <= w.Revision || back.Reminded <= w.Reminded {
		t.Errorf("without the question the wait is %+v, want the go-on in a new message", back)
	}
	r.post(back)
	r.wants("its button", r.take(takeOf(back.Offers[0], "e3", "")), buttonwire.StateDone)
}

func TestOnlyTheStagesOfTheFactorysRuleGetACard(t *testing.T) {
	r := newRig(t)
	want := []string{"investigate", "judge", "critic", "narrow_critic", "questions", "coding"}
	ids := map[string]int64{}
	for i, st := range r.cfg.Factory.Kinds["feature"].Stages {
		ids[st.Name] = r.waitsAt("PR-"+strconv.Itoa(i+1), st.Name)
	}
	r.serve()
	l := r.list()
	for stage, id := range ids {
		listed := slices.ContainsFunc(l.Waits, func(w buttonwire.Wait) bool { return w.Key == strconv.FormatInt(id, 10) })
		if listed != slices.Contains(want, stage) {
			t.Errorf("a wait at %s: listed %v", stage, listed)
		}
	}
	if len(ids) <= len(want) || len(l.Ended) != 0 {
		t.Errorf("%d stages, ended %+v", len(ids), l.Ended)
	}
}

// The task moved on, in Magnum, to a wait that no button may end: the message is over all the same.
func TestAGoOnEndsWhenTheTaskWaitsWhereNoButtonMay(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	r.post(r.waits(id))
	r.retryInMagnum(id)
	if err := r.reg.TransitionTask(t.Context(), id, []string{registry.TaskActive}, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("stage", "ready")
		u.Set("waits_who", "you")
	}); err != nil {
		t.Fatal(err)
	}
	if e := r.ended(id); !strings.HasPrefix(e.Words, "Went on in Magnum at ") {
		t.Errorf("the end is %+v", e)
	}
	if l := r.list(); len(l.Waits) != 0 {
		t.Errorf("the wait at the ready card is listed: %+v", l.Waits)
	}
}

func TestAStoppedTaskEndsItsGoOn(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	w := r.post(r.waits(id))
	if err := r.reg.TransitionTask(t.Context(), id, []string{registry.TaskNeedsYou}, registry.TaskStopped, nil); err != nil {
		t.Fatal(err)
	}
	r.wants("a click after the end", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateStale, "The task is stopped at ", "Nothing was done")
	if e := r.ended(id); !strings.Contains(e.Words, "The task is stopped in Magnum at ") {
		t.Errorf("the end is %+v", e)
	}
}

func TestARestartBetweenAGoOnAndItsResultMovesTheTaskOnce(t *testing.T) {
	for name, before := range map[string]func(r *rig, c click) error{
		"written down, not sent": func(*rig, click) error { return nil },
		"sent":                   func(r *rig, c click) error { return r.server.enqueue(r.t.Context(), c) },
		"sent and done":          func(r *rig, c click) error { defer r.tick(); return r.server.enqueue(r.t.Context(), c) },
		"done, and it waits again": func(r *rig, c click) error {
			err := r.server.enqueue(r.t.Context(), c)
			r.tick()
			r.waitAgain(c.offer.task, planGone)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.waitsAt("PR-1", "coding")
			r.serve()
			w := r.post(r.waits(id))
			r.stop()
			take := takeOf(w.Offers[0], "e1", "")
			take.Offer = hashID(take.Offer)
			c, _, err := r.journal.begin(t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
			if err == nil {
				err = before(r, c)
			}
			if err != nil {
				t.Fatal(err)
			}
			state := r.state(id)
			r.serve()
			r.tick()
			r.wants("the click", r.ends("receipt-1"), buttonwire.StateDone, wordsWentOn)
			if n := len(r.requests()); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
			if name == "done, and it waits again" && (state != registry.TaskNeedsYou || r.state(id) != state) {
				t.Errorf("the first click moved the later wait: %s", r.state(id))
			}
		})
	}
}

func TestAGoOnWhileTheDaemonIsStoppedSaysSoAndEndsWhenItRuns(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	w := r.post(r.waits(id))
	r.set(func() { r.up = false })
	r.change(func(o *Options) { o.Timing.First = 300 * time.Millisecond })
	res := r.take(takeOf(w.Offers[0], "e1", ""))
	for end := time.Now().Add(15 * time.Second); res.Words == wordsRuns && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		res = *r.ask(buttonwire.Request{Type: buttonwire.RequestResult, Receipt: res.Receipt}).Result
	}
	r.wants("the click", res, buttonwire.StateRunning, "Nothing was done yet", "does not run")
	r.set(func() { r.up = true })
	r.tick()
	r.wants("the click, with the daemon", r.ends(res.Receipt), buttonwire.StateDone, wordsWentOn)
}

// The daemon stores an answer and moves the task after it. Between the two the task has nothing to answer and waits on
// you still, and no button may offer to let it go on.
func TestNoGoOnIsOfferedWhileAnAnswerIsOnItsWay(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	r.post(r.waits(id))
	r.server.looking.Lock()
	if _, err := r.reg.EnqueueRequest(t.Context(), factory.ReqAnswer, factory.AnswerPayload{TaskID: id, Revision: 1, Answers: map[int]string{0: "Now"}, Surface: "cli"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rawDB().ExecContext(t.Context(), "UPDATE questions SET state = 'answered', answer = 'Now', answered_at = asked_at WHERE task_id = ?", id); err != nil {
		t.Fatal(err)
	}
	r.server.looking.Unlock()
	r.server.look(t.Context())
	if l := r.list(); len(l.Waits) != 0 || len(l.Ended) != 1 || !strings.HasPrefix(l.Ended[0].Words, "Answered in Magnum at ") {
		t.Errorf("the list is %+v, want the end of the question and no go-on", l)
	}
}

// What does not read ends nothing, and a task whose go-on cannot be judged gets no card.
func TestAReadThatFailsEndsNoGoOn(t *testing.T) {
	r := newRig(t)
	a, b := r.waitsAt("PR-1", "coding"), r.waitsAt("PR-2", "coding")
	r.serve()
	r.post(r.waits(a))
	w := r.post(r.waits(b))
	r.server.looking.Lock()
	db := r.rawDB()
	for _, q := range []string{"UPDATE task_spans SET at = 'broken' WHERE task_id = ?", "UPDATE tasks SET state = 'active' WHERE id = ?"} {
		if _, err := db.ExecContext(t.Context(), q, a); err != nil {
			t.Fatal(err)
		}
	}
	r.server.looking.Unlock()
	r.server.look(t.Context())
	if l := r.list(); len(l.Waits) != 1 || l.Waits[0].Key != w.Key || len(l.Ended) != 0 {
		t.Errorf("with one task unread the list is %+v, want the other wait and no end", l)
	}
	r.change(func(o *Options) { o.FactoryDB += ".gone" })
	r.server.look(t.Context())
	if l := r.list(); len(l.Waits) != 1 || len(l.Ended) != 0 {
		t.Errorf("without a registry the list is %+v, want it as it was", l)
	}
	r.wants("a click then", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateRefused, "Nothing was done", "cannot be read")
}

func TestAGoOnTakesNoTextAndNoOtherUser(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.serve()
	w := r.post(r.waits(id))
	r.wants("a text", r.take(takeOf(w.Offers[0], "e1", "accept")), buttonwire.StateRefused, "Nothing was done")
	other := takeOf(w.Offers[0], "e2", "")
	other.User = "U0000000001"
	r.wants("another user", r.take(other), buttonwire.StateRefused, "Only the Slack user")
	if n := len(r.requests()); n != 0 || r.state(id) != registry.TaskNeedsYou {
		t.Errorf("%d requests, the task is %s; want nothing done", n, r.state(id))
	}
}

// The journal of the first version, with a card in the channel, is read on: its question keeps its message and its buttons.
func TestAJournalOfTheFirstVersionKeepsItsCards(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	old := r.post(r.waits(id))
	r.stop()
	for _, table := range []string{"waits", "offers", "clicks"} {
		for _, column := range []string{"act", "expect"} {
			if _, err := r.journal.db.ExecContext(t.Context(), "ALTER TABLE "+table+" DROP COLUMN "+column); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := r.journal.db.ExecContext(t.Context(), "PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	r.serve()
	if w := r.waits(id); w.Revision != old.Revision {
		t.Errorf("the revision is %d, want the card's own %d", w.Revision, old.Revision)
	}
	r.wants("the button of the card", r.take(takeOf(old.Offers[0], "e1", "")), buttonwire.StateDone, wordsDone)
}

// firstReader is what the magnum-slack of the first version (a31dcf26e) refuses in a list: any of it costs every card,
// the questions' too. It must not follow a change of internal/buttonwire.
func firstReader(line []byte) error {
	var r struct {
		Type string
		List struct {
			Waits []struct {
				Key, Title, Kind string
				Revision         int64
				Options          []struct{ Label string }
				Offers           []struct {
					ID, Label, Style, Group string
					Number                  int
				}
			}
		}
	}
	if err := json.Unmarshal(line, &r); err != nil {
		return err
	}
	if r.Type != "waits" {
		return errors.New("type " + r.Type)
	}
	seen := map[string]bool{}
	for _, w := range r.List.Waits {
		if w.Key == "" || w.Title == "" || w.Kind == "" || w.Revision < 0 || len(w.Kind) > 100 || seen[w.Key] {
			return errors.New("the wait " + w.Key)
		}
		seen[w.Key] = true
		for _, o := range w.Offers {
			if !slices.Contains([]string{"option", "own_words", "remind"}, o.Group) || !slices.Contains([]string{"", "primary", "danger"}, o.Style) ||
				o.Label == "" || o.Number < 0 || o.Number > len(w.Options) || o.Number != 0 && o.Group != "option" {
				return errors.New("the offer " + o.Label + " of the group " + o.Group)
			}
		}
	}
	return nil
}

func TestTheFirstMagnumSlackReadsTheListOfThisServe(t *testing.T) {
	r := newRig(t)
	r.waitsAt("PR-1", "coding")
	r.asks("PR-2", ordinary("When?", "Now"))
	r.serve()
	rep := r.ask(buttonwire.Request{Type: buttonwire.RequestList})
	line, err := json.Marshal(rep)
	if err == nil {
		err = firstReader(line)
	}
	if err != nil || len(rep.List.Waits) != 2 || buttonwire.Version != 1 {
		t.Errorf("version %d, %d waits: %v; want both cards read by the first version", buttonwire.Version, len(rep.List.Waits), err)
	}
}

func TestJointAGoOnMovesTheTaskAndTheMessageSaysSo(t *testing.T) {
	j, id := newJointOf(t, func(r *rig) int64 { return r.waitsAt("PR-12345", "coding") })
	ts := j.shown(0)
	for _, words := range []string{"PR-12345: Coupon expiry", "waits for your go-on", planGone, "the stage “coding”"} {
		j.slack.Shows(ts, words)
	}
	first, second := j.slack.Click(ts, "Go on"), j.slack.Click(ts, "Go on")
	j.slack.Deliver("e1", first)
	j.closed(ts, "chose, ", "“Go on”", wordsWentOn)
	j.slack.Deliver("e2", second)
	j.told("lready went on from Slack")
	if s, n := j.state(id), len(j.requests()); s != registry.TaskActive || n != 1 {
		t.Errorf("the task is %s after %d requests", s, n)
	}
	j.waitAgain(id, planGone)
	next := j.shown(1)
	j.slack.Deliver("e3", j.slack.Click(next, "Go on"))
	j.closed(next, "chose, ", "“Go on”", wordsWentOn)
	if n := len(j.slack.Made("chat.postMessage")); n != 2 {
		t.Errorf("%d messages, want one for each wait", n)
	}
}

// The task went on and waits again between two looks of serve: the older message loses its buttons and says why.
func TestJointALaterWaitClosesTheOlderMessage(t *testing.T) {
	j, id := newJointOf(t, func(r *rig) int64 { return r.waitsAt("PR-1", "coding") })
	ts := j.shown(0)
	j.server.looking.Lock()
	j.retryInMagnum(id)
	j.waitAgain(id, planGone)
	j.server.looking.Unlock()
	next := j.shown(1)
	j.closed(ts, "newer message")
	j.slack.Deliver("e1", j.slack.Click(next, "Go on"))
	j.closed(next, "chose, ", wordsWentOn)
	slacktest.Eventually(t, "the task at work", func() bool { return j.state(id) == registry.TaskActive })
}

// moving is a registry whose task goes on and waits again right before one of the reads of a look.
type moving struct {
	taskReader
	before string
	move   func()
}

func (m *moving) at(read string) {
	if m.before == read && m.move != nil {
		move := m.move
		m.move = nil
		move()
	}
}

func (m *moving) Spans(ctx context.Context, id int64) ([]registry.Span, error) {
	m.at("spans")
	defer m.at("after the first spans")
	return m.taskReader.Spans(ctx, id)
}

func (m *moving) Questions(ctx context.Context, id int64) ([]registry.Question, error) {
	m.at("questions")
	return m.taskReader.Questions(ctx, id)
}

func (m *moving) PendingRequests(ctx context.Context, limit int) ([]registry.Request, error) {
	m.at("requests")
	return m.taskReader.PendingRequests(ctx, limit)
}

func (m *moving) TaskByID(ctx context.Context, id int64) (registry.Task, error) {
	m.at("task")
	defer m.at("after the task")
	return m.taskReader.TaskByID(ctx, id)
}

// The words of a card and the wait it is bound to are of one moment, wherever between the reads the task moves.
func TestAGoOnIsMadeOfOneMoment(t *testing.T) {
	for _, read := range []string{"spans", "after the first spans", "questions", "requests", "task", "after the task"} {
		t.Run(read, func(t *testing.T) {
			r := newRig(t)
			id := r.waitsAt("PR-1", "coding")
			r.serve()
			r.stop()
			const later = "the plan is empty"
			m := &moving{r.reg, read, func() { r.retryInMagnum(id); r.waitAgain(id, later) }}
			ask, ok, _, err := r.server.goOn(t.Context(), m, id)
			if err != nil || !ok {
				t.Fatalf("no card: %v", err)
			}
			spans, err := r.reg.Spans(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			var w registry.Wait
			if err := json.Unmarshal([]byte(ask.Expect), &w); err != nil || w.Span != spans[len(spans)-1].ID || ask.Question != later {
				t.Errorf("the card says %q for the span %d of %d, %v", ask.Question, w.Span, spans[len(spans)-1].ID, err)
			}
		})
	}
}

// An answer on its way hides the go-on for a moment. A card that the journal does not know stands until that is over.
func TestAnAnswerOnItsWayEndsNoCardThatTheJournalForgot(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.cards[strconv.FormatInt(id, 10)] = buttonwire.Card{Key: strconv.FormatInt(id, 10), Revision: 5}
	if _, err := r.reg.EnqueueRequest(t.Context(), factory.ReqAnswer, factory.AnswerPayload{TaskID: id, Revision: 1, Answers: map[int]string{0: "Now"}, Surface: "cli"}); err != nil {
		t.Fatal(err)
	}
	r.serve()
	r.list()
	r.server.look(t.Context())
	if l := r.list(); len(l.Ended) != 0 || len(l.Waits) != 0 {
		t.Errorf("the list is %+v, want no end and no card", l)
	}
	r.tick()
	r.waits(id)
}

// An answer that comes while a look reads offers no go-on: the task moves a moment after it.
func TestAnAnswerDuringALookOffersNoGoOn(t *testing.T) {
	for _, read := range []string{"spans", "after the first spans", "questions", "requests", "task", "after the task"} {
		t.Run(read, func(t *testing.T) {
			r := newRig(t)
			id := r.asks("PR-1", ordinary("When?", "Now"))
			r.serve()
			r.stop()
			m := &moving{r.reg, read, func() {
				if _, err := r.reg.EnqueueRequest(t.Context(), factory.ReqAnswer, factory.AnswerPayload{TaskID: id, Revision: 1, Answers: map[int]string{0: "Now"}, Surface: "cli"}); err != nil {
					t.Fatal(err)
				}
				if _, err := r.rawDB().ExecContext(t.Context(), "UPDATE questions SET state = 'answered', answer = 'Now', answered_at = asked_at WHERE task_id = ?", id); err != nil {
					t.Fatal(err)
				}
			}}
			if ask, open, _, err := r.server.goOn(t.Context(), m, id); err != nil || open {
				t.Errorf("the card is %+v, %v, want none", ask, err)
			}
		})
	}
}

// The factory's list is written now and then: for a moment it still tells of the wait before this one.
func TestAGoOnSaysSinceWhenItsOwnWaitIs(t *testing.T) {
	r := newRig(t)
	id := r.waitsAt("PR-1", "coding")
	r.needs = []needyou.Item{{Key: strconv.FormatInt(id, 10), Since: time.Now().Add(-3 * time.Hour)}}
	r.serve()
	spans, err := r.reg.Spans(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if w := r.waits(id); !w.Since.Equal(spans[len(spans)-1].At) {
		t.Errorf("the card says since %s, want the start of its wait, %s", w.Since, spans[len(spans)-1].At)
	}
}

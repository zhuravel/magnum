package slackbridge

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

func answers(state buttonwire.State, words string) func(buttonwire.Take) buttonwire.Result {
	return func(buttonwire.Take) buttonwire.Result { return buttonwire.Result{State: state, Words: words} }
}

// never checks for a while that something does not happen.
func never(t *testing.T, what string, bad func() bool) {
	t.Helper()
	for end := time.Now().Add(120 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if bad() {
			t.Fatal(what)
		}
	}
}

func TestAWaitIsPostedOnceAndARestartPostsNoSecond(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	ts := r.slack.message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
	r.healthIs(HealthOK)
	eventually(t, "the message in the health file", func() bool {
		p := r.health().Posted
		return len(p) == 1 && p[0].Key == "factory/7" && p[0].Revision == 12 && !p[0].PostedAt.IsZero()
	})
	r.stop()
	if s := r.health().State; s == HealthOK {
		t.Error("the health file says ok after the end")
	}
	r.run()
	r.slack.conn(1)
	never(t, "a second message after a restart", func() bool { return len(r.slack.made("chat.postMessage")) > 1 })
	body := r.slack.made("chat.postMessage")[0]
	if body["channel"] != channel || body["unfurl_links"] != false || body["unfurl_media"] != false || !strings.Contains(str(body, "text"), "Keep the old column?") {
		t.Errorf("the message: %s", jsonOf(body))
	}
	if _, el := r.slack.element(ts, "Keep it"); el["style"] != "primary" {
		t.Errorf("the recommended option is not green: %s", jsonOf(el))
	}
	if s := jsonOf(body); !strings.Contains(s, "Drop the task (only in magnum)") || !strings.Contains(s, "Keep it: both stay (recommended)") || strings.Contains(jsonOf(body["blocks"].([]any)[len(body["blocks"].([]any))-1]), "Drop") {
		t.Errorf("the option that stays in magnum: %s", s)
	}
}

func TestAClickIsTakenAndTheMessageSaysWhoChoseWhat(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.message(0)
	if a := r.slack.deliver("env-1", r.slack.click(ts, "Keep it")); a["payload"] != nil {
		t.Errorf("the acknowledgement of a button holds a payload: %v", a)
	}
	r.slack.shows(ts, "The task goes on.")
	s := r.slack.shown(ts)
	if strings.Contains(s, `"button"`) || !strings.Contains(s, "<@"+user+">") || !strings.Contains(s, "Keep it") {
		t.Errorf("after the click: %s", s)
	}
	want := buttonwire.Take{Offer: offerID("keep"), Team: team, User: user, Envelope: "env-1", Channel: channel, TS: ts}
	if got := r.serve.takes(); len(got) != 1 || got[0] != want {
		t.Errorf("takes %+v, want %+v", got, want)
	}
}

func TestServeKnowsTheMessageBeforeItsClick(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "Done.")
	r.opts.Timing.List = time.Hour // only the first look tells serve anything by itself
	r.run()
	ts := r.slack.message(0)
	r.slack.deliver("env-1", r.slack.click(ts, "Keep it"))
	r.serve.mu.Lock()
	defer r.serve.mu.Unlock()
	posted := false
	for _, q := range r.serve.requests {
		if q.Type == buttonwire.RequestPosted {
			posted = true
		}
		if q.Type == buttonwire.RequestTake && !posted {
			t.Fatal("a take before its message was named")
		}
	}
}

func TestAStrangersClickGoesNowhereAndOnlyTheySeeANote(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(object){
		"another user":             func(p object) { p["user"] = object{"id": "U0STRANGER", "team_id": team} },
		"another team":             func(p object) { p["team"] = object{"id": "T0STRANGER"} },
		"the user of another team": func(p object) { p["user"] = object{"id": user, "team_id": "T0STRANGER"} },
		"no team":                  func(p object) { p["team"] = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait()).run()
			ts := r.slack.message(0)
			before := r.slack.shown(ts)
			p := r.slack.click(ts, "Keep it")
			change(p)
			r.slack.deliver("env-1", p)
			eventually(t, "the note", func() bool { return len(r.slack.made("chat.postEphemeral")) == 1 })
			if n := r.slack.made("chat.postEphemeral")[0]; n["user"] != str(p, "user", "id") || n["channel"] != channel {
				t.Errorf("the note: %v", n)
			}
			never(t, "serve heard of it, or the message changed", func() bool {
				return len(r.serve.takes()) > 0 || r.slack.shown(ts) != before
			})
		})
	}
}

func TestAStrangersFormGoesNowhere(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	ts := r.slack.message(0)
	p := submission(ts, offerID("own"), "do it")
	p["user"] = object{"id": "U0STRANGER", "team_id": team}
	r.slack.deliver("env-1", p)
	never(t, "serve heard of it", func() bool { return len(r.serve.takes()) > 0 })
}

func TestAClickOnAMessageOrAnAppMagnumDoesNotKnowGoesNowhere(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(object){
		"another message": func(p object) {
			p["container"] = object{"type": "message", "message_ts": "1600000000.000001", "channel_id": channel}
			p["actions"].([]any)[0].(object)["block_id"] = "x"
		},
		"another channel": func(p object) { p["container"].(object)["channel_id"] = "C0OTHER" },
		"another app":     func(p object) { p["api_app_id"] = "A0OTHER" },
		"no offer":        func(p object) { p["actions"].([]any)[0].(object)["value"] = "merge" },
		"two actions":     func(p object) { p["actions"] = append(p["actions"].([]any), p["actions"].([]any)[0]) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait()).run()
			p := r.slack.click(r.slack.message(0), "Keep it")
			change(p)
			r.slack.deliver("env-1", p)
			never(t, "serve heard of it", func() bool { return len(r.serve.takes()) > 0 })
		})
	}
}

func TestADoubleClickShowsTheFirstOnesResult(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	first := make(chan struct{})
	r.serve.take = func(k buttonwire.Take) buttonwire.Result {
		if k.Envelope == "env-1" {
			<-first
			return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
		}
		return buttonwire.Result{State: buttonwire.StateUsed, Words: "Already answered."}
	}
	r.serve.result = func(string) buttonwire.Result {
		return buttonwire.Result{State: buttonwire.StateDone, Words: "The task goes on."}
	}
	r.run()
	ts := r.slack.message(0)
	p := r.slack.click(ts, "Keep it")
	go func() {
		eventually(t, "the second click", func() bool { return len(r.serve.takes()) == 2 })
		close(first)
	}()
	c := r.slack.conn(0)
	r.slack.send(c, object{"type": "interactive", "envelope_id": "env-1", "payload": p})
	eventually(t, "the first click", func() bool { return len(r.serve.takes()) == 1 })
	r.slack.deliver("env-2", p)
	r.slack.ack("env-1")
	r.slack.shows(ts, "The task goes on.")
	never(t, "the loser's words stayed", func() bool { return strings.Contains(r.slack.shown(ts), "Already answered") })
}

func TestARedeliveredEnvelopeKeepsItsIDAndTheOutcome(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.message(0)
	p := r.slack.click(ts, "Keep it")
	r.slack.deliver("env-1", p)
	r.slack.shows(ts, "The task goes on.")
	r.slack.deliver("env-1", p)
	if k := r.serve.takes(); len(k) != 2 || k[0] != k[1] {
		t.Fatalf("takes: %+v", k)
	}
	never(t, "the outcome changed", func() bool { return !strings.Contains(r.slack.shown(ts), "The task goes on.") })
}

func TestARunningClickIsFollowedToItsEndAlsoAfterARestart(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = func(buttonwire.Take) buttonwire.Result {
		return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
	}
	r.serve.result = func(string) buttonwire.Result {
		return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
	}
	r.run()
	ts := r.slack.message(0)
	r.slack.deliver("env-1", r.slack.click(ts, "Keep it"))
	r.slack.shows(ts, "Working on it")
	if strings.Contains(r.slack.shown(ts), `"button"`) {
		t.Error("the buttons stay while it runs")
	}
	r.stop()
	r.serve.set(func() {
		r.serve.result = func(id string) buttonwire.Result {
			return buttonwire.Result{State: buttonwire.StateDone, Words: "Done as " + id + "."}
		}
	})
	r.run()
	r.slack.shows(ts, "Done as r-1.")
}

// The words say that the result is not known: serve may have written the click down before it fell silent.
func TestAClickWithoutAnAnswerIsAcknowledgedInTimeAndSaysThatItIsNotKnown(t *testing.T) {
	t.Parallel()
	for name, silence := range map[string]func(r *rig){
		"a slow serve": func(r *rig) {
			r.serve.set(func() {
				r.serve.take = func(buttonwire.Take) buttonwire.Result {
					time.Sleep(700 * time.Millisecond)
					return buttonwire.Result{State: buttonwire.StateDone, Words: "Late."}
				}
			})
		},
		"no serve": func(r *rig) { r.serve.stop(); r.healthIs(HealthNoSocket) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait())
			r.opts.Timing.Click = 250 * time.Millisecond
			r.run()
			ts := r.slack.message(0)
			r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
			silence(r)
			p := r.slack.click(ts, "Keep it")
			start := time.Now()
			r.slack.deliver("env-1", p)
			if d := time.Since(start); d > 650*time.Millisecond {
				t.Errorf("acknowledged after %s", d)
			}
			r.slack.shows(ts, "magnum does not answer")
			s := r.slack.shown(ts)
			if !strings.Contains(s, "not known") || !strings.Contains(s, "Look in magnum") {
				t.Errorf("the message: %s", s)
			}
			if !strings.Contains(s, `"button"`) {
				t.Error("no button is left to press again")
			}
		})
	}
}

func TestAnotherVersionOfServeGetsNoWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.version = 2
	r.run()
	r.healthIs(HealthVersion)
	if n := len(r.slack.made("chat.postMessage")); n != 0 {
		t.Errorf("%d messages", n)
	}
}

func TestAWrongPeerHearsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.opts.Peer = anyPeer{ErrPeer}
	r.run()
	r.healthIs(HealthNoSocket)
	never(t, "the wrong peer got a hello or a wait of its was posted", func() bool {
		r.serve.mu.Lock()
		defer r.serve.mu.Unlock()
		return r.serve.hellos > 0 || len(r.slack.made("chat.postMessage")) > 0
	})
}

func submission(ts, offer, text string) object {
	return object{
		"type": "view_submission", "api_app_id": appID, "team": object{"id": team}, "user": object{"id": user, "team_id": team},
		"view": object{"callback_id": "own_words", "private_metadata": jsonOf(object{"offer": offer, "channel": channel, "ts": ts}),
			"state": object{"values": object{"answer": object{"text": object{"type": "plain_text_input", "value": text}}}}},
	}
}

func TestOwnWordsOpenAFormWhoseSubmissionIsTheOneTake(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.message(0)
	r.slack.deliver("env-1", r.slack.click(ts, "Answer in my words"))
	eventually(t, "the form", func() bool { return len(r.slack.made("views.open")) == 1 })
	open := r.slack.made("views.open")[0]
	if open["trigger_id"] != "trigger-1" || str(open, "view", "callback_id") != "own_words" || !strings.Contains(str(open, "view", "private_metadata"), offerID("own")) {
		t.Errorf("the form: %s", jsonOf(open))
	}
	if n := len(r.serve.takes()); n != 0 {
		t.Fatalf("%d takes for a form that only opened", n)
	}
	p := submission(ts, offerID("own"), " use <b> & keep both \n")
	p["view"].(object)["private_metadata"] = str(open, "view", "private_metadata")
	if a := r.slack.deliver("env-2", p); a["payload"] != nil {
		t.Errorf("the form stays open: %v", a)
	}
	if k := r.serve.takes(); len(k) != 1 || k[0].Text != "use <b> & keep both" || k[0].Offer != offerID("own") || k[0].TS != ts {
		t.Fatalf("takes: %+v", k)
	}
	r.slack.shows(ts, "use &lt;b&gt; &amp; keep both")
}

func TestARefusedFormKeepsTheTextOpenWithTheReason(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateRefused, "Give this one in magnum.")
	r.run()
	ts := r.slack.message(0)
	a := r.slack.deliver("env-1", submission(ts, offerID("own"), "ask: alice"))
	if str(a, "payload", "response_action") != "errors" || str(a, "payload", "errors", "answer") != "Give this one in magnum." {
		t.Errorf("a refused form: %v", a)
	}
	r.serve.stop()
	a = r.slack.deliver("env-2", submission(ts, offerID("own"), "yes"))
	if !strings.Contains(str(a, "payload", "errors", "answer"), "not known") {
		t.Errorf("a form without an answer: %v", a)
	}
	if a = r.slack.deliver("env-3", submission(ts, offerID("own"), " \n ")); str(a, "payload", "errors", "answer") == "" {
		t.Errorf("an empty form: %v", a)
	}
}

func TestARefusedButtonLeavesTheOthers(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateRefused, "The slot has changes.")
	r.run()
	ts := r.slack.message(0)
	r.slack.deliver("env-1", r.slack.click(ts, "Keep it"))
	r.slack.shows(ts, "The slot has changes.")
	r.slack.element(ts, "Rename it")
}

func TestMoreThanFiveOptionsAreAMenu(t *testing.T) {
	t.Parallel()
	w := aWait()
	w.Options, w.Offers = nil, nil
	for i := range 7 {
		l := "Answer " + strconv.Itoa(i+1)
		w.Options = append(w.Options, buttonwire.Option{Label: l})
		w.Offers = append(w.Offers, buttonwire.Offer{ID: offerID("o" + strconv.Itoa(i+1)), Label: l, Group: buttonwire.GroupOption})
	}
	r := newRig(t, w)
	r.serve.take = answers(buttonwire.StateDone, "Done.")
	r.run()
	ts := r.slack.message(0)
	block, menu := r.slack.element(ts, "Choose an answer")
	opts, _ := menu["options"].([]any)
	if menu["type"] != "static_select" || len(opts) != 7 {
		t.Fatalf("the menu: %s", jsonOf(menu))
	}
	r.slack.deliver("env-1", clickOn(ts, block, object{"type": "static_select", "action_id": menu["action_id"], "selected_option": opts[5]}))
	if k := r.serve.takes(); len(k) != 1 || k[0].Offer != offerID("o6") {
		t.Fatalf("takes: %+v", k)
	}
	r.slack.shows(ts, "Answer 6")
}

func TestOnlyANamedEndClosesAMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	ts := r.slack.message(0)
	r.serve.set(func() { r.serve.list = buttonwire.List{} })
	never(t, "a wait that a read left out was closed", func() bool { return len(r.slack.made("chat.update")) > 0 })
	r.serve.set(func() {
		r.serve.list = buttonwire.List{Ended: []buttonwire.Ended{{Key: "factory/7", Revision: 3, Words: "Ended in magnum at 14:05."}}}
	})
	r.slack.shows(ts, "Ended in magnum at 14:05.")
	if strings.Contains(r.slack.shown(ts), `"button"`) {
		t.Error("an ended wait keeps its buttons")
	}
	eventually(t, "no message in the health file", func() bool { return len(r.health().Posted) == 0 })
	r.serve.set(func() { r.serve.list = buttonwire.List{Waits: []buttonwire.Wait{aWait()}} })
	never(t, "an old read opened an ended wait again", func() bool { return len(r.slack.made("chat.postMessage")) > 1 })
}

func TestAChangedQuestionIsEditedAndTheNextOneAfterAnAnswerIsANewMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "Answered.")
	r.run()
	ts := r.slack.message(0)
	next := func(rev int64, q string) {
		w := aWait()
		w.Revision, w.Question = rev, q
		r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	}
	next(4, "Keep both columns?")
	r.slack.shows(ts, "Keep both columns?")
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 4, Channel: channel, TS: ts})
	if n := len(r.slack.made("chat.postMessage")); n != 1 {
		t.Fatalf("%d messages for a changed question", n)
	}
	r.slack.deliver("env-1", r.slack.click(ts, "Keep it"))
	r.slack.shows(ts, "Answered.")
	next(5, "And the index?")
	r.slack.shows(r.slack.message(1), "And the index?")
	if !strings.Contains(r.slack.shown(ts), "Answered.") {
		t.Error("the answered message lost its result")
	}
}

func TestAReminderKeepsTheAnswersAndComesBackAsANewMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "Again at 15:05.")
	r.run()
	ts := r.slack.message(0)
	r.slack.deliver("env-1", r.slack.click(ts, "In 1 hour"))
	r.slack.shows(ts, "Again at 15:05.")
	r.slack.element(ts, "Keep it")
	if strings.Contains(r.slack.shown(ts), offerID("hour")) {
		t.Error("the reminder's button stays")
	}
	w := aWait()
	w.Revision = 4
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	r.slack.message(1)
	r.slack.shows(ts, "newer message")
	if strings.Contains(r.slack.shown(ts), `"button"`) {
		t.Error("the old message keeps its buttons")
	}
}

func TestAFailedEditIsKeptAndTriedAgainAfterARestart(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.message(0)
	p := r.slack.click(ts, "Keep it")
	r.slack.onCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method == "chat.update" {
			w.WriteHeader(http.StatusBadGateway)
		}
		return method == "chat.update"
	})
	r.slack.deliver("env-1", p)
	eventually(t, "two tries", func() bool { return len(r.slack.made("chat.update")) > 1 })
	r.stop()
	r.slack.onCall(nil)
	r.run()
	r.slack.shows(ts, "The task goes on.")
}

func TestAMessageSomebodyDeletedIsLeftAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	ts := r.slack.message(0)
	r.slack.mu.Lock()
	delete(r.slack.messages, ts)
	r.slack.mu.Unlock()
	w := aWait()
	w.Revision, w.Question = 4, "Another?"
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	eventually(t, "the edit", func() bool { return len(r.slack.made("chat.update")) == 1 })
	eventually(t, "no message in the health file", func() bool { return len(r.health().Posted) == 0 })
	never(t, "it was tried or posted again", func() bool {
		return len(r.slack.made("chat.update")) > 1 || len(r.slack.made("chat.postMessage")) > 1
	})
}

func TestARateLimitIsWaitedOut(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.slack.onCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method != "chat.postMessage" || len(r.slack.made(method)) > 1 {
			return false
		}
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	})
	start := time.Now()
	r.run()
	r.slack.message(0)
	if d := time.Since(start); d < 950*time.Millisecond {
		t.Errorf("tried again after %s, Slack asked for 1 s", d)
	}
	if n := len(r.slack.made("chat.postMessage")); n != 2 {
		t.Errorf("%d tries", n)
	}
}

// Slack has the message, magnum-slack never heard so: a second one appears, and the first one still works.
func TestAMessageLostBetweenThePostAndItsRecordStillTakesAClick(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.slack.onCall(func(w http.ResponseWriter, method string, body object) bool {
		if method != "chat.postMessage" || len(r.slack.made(method)) > 1 {
			return false
		}
		r.slack.do(discard{http.Header{}}, method, body)
		panic(http.ErrAbortHandler)
	})
	r.opts.Timing.BackoffMin, r.opts.Timing.BackoffMax = time.Hour, time.Hour // the process ends before its next try
	r.run()
	lost := r.slack.message(0)
	eventually(t, "the failed post in the log", func() bool { return strings.Contains(r.log.String(), "chat.postMessage") })
	r.stop()
	r.run()
	second := r.slack.message(1)
	r.slack.deliver("env-1", r.slack.click(lost, "Keep it"))
	r.slack.shows(lost, "The task goes on.")
	r.slack.shows(second, "The task goes on.")
	if k := r.serve.takes(); len(k) != 1 || k[0].TS != lost {
		t.Errorf("takes: %+v", k)
	}
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: lost})
}

type discard struct{ h http.Header }

func (d discard) Header() http.Header         { return d.h }
func (d discard) Write(p []byte) (int, error) { return len(p), nil }
func (d discard) WriteHeader(int)             {}

func TestSlacksDisconnectOpensANewConnectionWhileTheOldOneDrains(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"warning", "refresh_requested"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait())
			r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
			r.run()
			ts := r.slack.message(0)
			old := r.slack.conn(0)
			p := r.slack.click(ts, "Keep it")
			r.slack.send(old, object{"type": "disconnect", "reason": reason})
			if c := r.slack.conn(1); c.link == old.link {
				t.Error("the second connection used the first one's URL")
			}
			r.slack.send(old, object{"type": "interactive", "envelope_id": "env-1", "payload": p})
			r.slack.ack("env-1")
			r.slack.shows(ts, "The task goes on.")
		})
	}
}

func TestALostConnectionIsOpenedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	_ = r.slack.conn(0).ws.Close(websocket.StatusGoingAway, "")
	r.slack.conn(1)
	r.healthIs(HealthOK)
}

func TestASilentConnectionIsNoticedByItsPings(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.slack.silent = true
	r.opts.Timing.Ping, r.opts.Timing.PongWait = 20*time.Millisecond, 40*time.Millisecond
	r.run()
	r.slack.conn(1)
}

func TestSocketModeSwitchedOffIsARefusal(t *testing.T) {
	t.Parallel()
	r := newRig(t).run()
	r.healthIs(HealthOK)
	r.slack.onCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method == "apps.connections.open" {
			reply(w, object{"ok": false, "error": "forbidden_team"})
		}
		return method == "apps.connections.open"
	})
	r.slack.send(r.slack.conn(0), object{"type": "disconnect", "reason": "link_disabled"})
	r.healthIs(HealthRefused)
	r.slack.onCall(nil)
	r.healthIs(HealthOK)
}

func TestARefusedPostShowsInTheHealthFileUntilItWorks(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.slack.onCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method == "chat.postMessage" {
			reply(w, object{"ok": false, "error": "not_in_channel"})
		}
		return method == "chat.postMessage"
	})
	r.run()
	r.healthIs(HealthRefused)
	if !strings.Contains(r.log.String(), "not_in_channel") {
		t.Error("the log does not name Slack's code")
	}
	r.slack.onCall(nil)
	r.slack.message(0)
	r.healthIs(HealthOK)
}

func TestATokenOfAnotherTeamDoesNoWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.opts.Config.Team = "T0OTHER"
	r.run()
	r.healthIs(HealthRefused)
	never(t, "a connection or a message with another team's token", func() bool {
		return len(r.slack.made("apps.connections.open"))+len(r.slack.made("chat.postMessage")) > 0
	})
}

func TestALinkOutsideSlackIsNotDialed(t *testing.T) {
	t.Parallel()
	for link, want := range map[string]bool{
		"wss://wss-primary.slack.com/link/?ticket=1": true, "wss://slack.com/link": true,
		"ws://wss.slack.com/link": false, "wss://slack.com.example.com/": false, "wss://evilslack.com/": false, "wss://a@wss.slack.com/": false,
	} {
		u, err := url.Parse(link)
		if err != nil || isSlackLink(u) != want {
			t.Errorf("%s: want %v", link, want)
		}
	}
}

func TestAnUnknownEnvelopeIsAcknowledged(t *testing.T) {
	t.Parallel()
	r := newRig(t).run()
	r.slack.send(r.slack.conn(0), object{"type": "events_api", "envelope_id": "env-9", "payload": object{}})
	r.slack.ack("env-9")
}

func TestTheHealthFileHasItsModeAndLeavesNoTemporaryFile(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	dir := filepath.Dir(r.opts.Config.HealthFile)
	if err := os.WriteFile(filepath.Join(dir, ".health.json.tmp-DEADBEEF"), nil, 0o600); err != nil { // of a process that was killed
		t.Fatal(err)
	}
	r.run()
	r.healthIs(HealthOK)
	fi, err := os.Stat(r.opts.Config.HealthFile)
	if err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("%v, %v", fi, err)
	}
	r.stop()
	if e, _ := os.ReadDir(dir); len(e) != 1 {
		t.Errorf("the folder holds %v", e)
	}
}

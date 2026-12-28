package slackbridge

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/slackbridge/slacktest"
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
	ts := r.slack.Message(0)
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
	r.slack.Conn(1)
	never(t, "a second message after a restart", func() bool { return len(r.slack.Made("chat.postMessage")) > 1 })
	body := r.slack.Made("chat.postMessage")[0]
	if body["channel"] != channel || body["unfurl_links"] != false || body["unfurl_media"] != false || !strings.Contains(str(body, "text"), "Keep the old column?") {
		t.Errorf("the message: %s", jsonOf(body))
	}
	if _, el := r.slack.Element(ts, "Keep it"); el["style"] != "primary" {
		t.Errorf("the recommended option is not green: %s", jsonOf(el))
	}
	if s := jsonOf(body); !strings.Contains(s, "Drop the task (only in Magnum)") || !strings.Contains(s, "Keep it: both stay (recommended)") || strings.Contains(jsonOf(body["blocks"].([]any)[len(body["blocks"].([]any))-1]), "Drop") {
		t.Errorf("the option that stays in Magnum: %s", s)
	}
}

func TestAClickIsTakenAndTheMessageSaysWhoChoseWhat(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.Message(0)
	if a := r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it")); a["payload"] != nil {
		t.Errorf("the acknowledgement of a button holds a payload: %v", a)
	}
	r.slack.Shows(ts, "The task goes on.")
	s := r.slack.Shown(ts)
	if strings.Contains(s, `"button"`) || !strings.Contains(s, "<@"+user+">") || !strings.Contains(s, "Keep it") {
		t.Errorf("after the click: %s", s)
	}
	want := buttonwire.Take{Offer: offerID("keep"), Team: team, User: user, Envelope: "env-1", Channel: channel, TS: ts}
	got := r.serve.takes()
	if len(got) == 1 {
		want.At = got[0].At
	}
	if len(got) != 1 || got[0] != want || time.Since(want.At).Abs() > time.Minute {
		t.Errorf("takes %+v, want %+v", got, want)
	}
}

func TestServeKnowsTheMessageBeforeItsClick(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "Done.")
	r.opts.Timing.List = time.Hour // only the first look tells serve anything by itself
	r.run()
	ts := r.slack.Message(0)
	r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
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
			ts := r.slack.Message(0)
			before := r.slack.Shown(ts)
			p := r.slack.Click(ts, "Keep it")
			change(p)
			r.slack.Deliver("env-1", p)
			eventually(t, "the note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
			if n := r.slack.Made("chat.postEphemeral")[0]; n["user"] != str(p, "user", "id") || n["channel"] != channel {
				t.Errorf("the note: %v", n)
			}
			never(t, "serve heard of it, or the message changed", func() bool {
				return len(r.serve.takes()) > 0 || r.slack.Shown(ts) != before
			})
		})
	}
}

func TestAStrangersFormGoesNowhere(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	ts := r.slack.Message(0)
	p := submission(ts, offerID("own"), "do it")
	p["user"] = object{"id": "U0STRANGER", "team_id": team}
	r.slack.Deliver("env-1", p)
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
			p := r.slack.Click(r.slack.Message(0), "Keep it")
			change(p)
			r.slack.Deliver("env-1", p)
			never(t, "serve heard of it", func() bool { return len(r.serve.takes()) > 0 })
		})
	}
}

// Both answers run in serve; the card names nobody before magnum did one of them, and the other one's user hears it.
func TestTwoClicksThatRunShowOnlyTheOneThatWon(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	var over atomic.Bool
	r.serve.take = func(k buttonwire.Take) buttonwire.Result {
		return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-" + k.Offer[:4]}
	}
	r.serve.result = func(id string) buttonwire.Result {
		switch {
		case !over.Load():
			return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: id}
		case id == "r-rena":
			return buttonwire.Result{State: buttonwire.StateDone, Words: "The task goes on."}
		}
		return buttonwire.Result{State: buttonwire.StateUsed, Words: "Already answered: Rename it."}
	}
	r.run()
	ts := r.slack.Message(0)
	keep, rename := r.slack.Click(ts, "Keep it"), r.slack.Click(ts, "Rename it")
	r.slack.Deliver("env-1", keep)
	r.slack.Deliver("env-2", rename)
	eventually(t, "both takes", func() bool { return len(r.serve.takes()) == 2 })
	r.slack.Shows(ts, "Working on it.")
	never(t, "a winner before magnum did anything", func() bool { return strings.Contains(r.slack.Shown(ts), "> chose") })
	over.Store(true)
	r.slack.Shows(ts, "The task goes on.")
	if s := r.slack.Shown(ts); !strings.Contains(s, "“2. Rename it”") || !strings.Contains(s, "> chose") {
		t.Errorf("the card: %s", s)
	}
	eventually(t, "the loser's note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
	if n := r.slack.Made("chat.postEphemeral")[0]; n["user"] != user || !strings.Contains(str(n, "text"), "“1. Keep it”: Already answered") {
		t.Errorf("the note: %v", n)
	}
	never(t, "the loser's words are in the card", func() bool { return strings.Contains(r.slack.Shown(ts), "Already answered") })
}

func TestTheAnswerThatStandsIsToldToTheClickerAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = func(buttonwire.Take) buttonwire.Result {
		r.serve.set(func() {
			r.serve.list = buttonwire.List{Ended: []buttonwire.Ended{{Key: "factory/7", Revision: 3, Words: "Answered in Magnum."}}}
		})
		return buttonwire.Result{State: buttonwire.StateUsed, Words: "Already answered: “ask alice first”."}
	}
	r.run()
	ts := r.slack.Message(0)
	r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
	eventually(t, "the note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
	if n := r.slack.Made("chat.postEphemeral")[0]; n["user"] != user || !strings.Contains(str(n, "text"), "ask alice first") {
		t.Errorf("the note: %v", n)
	}
	r.slack.Shows(ts, "Answered in Magnum.")
	if s := jsonOf(r.slack.Made("chat.update")); strings.Contains(s, "alice") {
		t.Errorf("the channel read the answer: %s", s)
	}
}

func TestARedeliveredEnvelopeChangesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.Message(0)
	p := r.slack.Click(ts, "Keep it")
	r.slack.Deliver("env-1", p)
	r.slack.Shows(ts, "The task goes on.")
	r.slack.Deliver("env-1", p)
	never(t, "the outcome changed, or a second take went out", func() bool {
		return !strings.Contains(r.slack.Shown(ts), "The task goes on.") || len(r.serve.takes()) != 1 || len(r.slack.Made("chat.postEphemeral")) > 0
	})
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
	ts := r.slack.Message(0)
	r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
	r.slack.Shows(ts, "Working on it")
	if strings.Contains(r.slack.Shown(ts), `"button"`) {
		t.Error("the buttons stay while it runs")
	}
	r.stop()
	r.serve.set(func() {
		r.serve.result = func(id string) buttonwire.Result {
			return buttonwire.Result{State: buttonwire.StateDone, Words: "Done as " + id + "."}
		}
	})
	r.run()
	r.slack.Shows(ts, "Done as r-1.")
}

// The click is on disk before Slack hears that it arrived, so neither program's restart loses it.
func TestAClickWhileServeIsAwayReachesItAfterARestartOfBoth(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.run()
	ts := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
	r.serve.stop()
	p := r.slack.Click(ts, "Keep it")
	start := time.Now()
	r.slack.Deliver("env-1", p)
	if d := time.Since(start); d > time.Second {
		t.Errorf("acknowledged after %s", d)
	}
	r.slack.Shows(ts, "Magnum does not answer yet")
	if s := r.slack.Shown(ts); strings.Contains(s, `"button"`) || strings.Contains(s, "> chose") {
		t.Errorf("the card while the click waits: %s", s)
	}
	r.stop()
	raw := r.state()
	if !strings.Contains(raw, "env-1") {
		t.Fatalf("the click is not in the state: %s", raw)
	}
	r.serve.set(func() { r.serve.take = answers(buttonwire.StateDone, "The task goes on.") })
	r.serve.start()
	r.run()
	r.slack.Shows(ts, "The task goes on.")
	if k := r.serve.takes(); len(k) != 1 || k[0].Envelope != "env-1" || k[0].Offer != offerID("keep") {
		t.Errorf("takes: %+v", k)
	}
}

func TestASlowServeGetsTheSameEnvelopeUntilItAnswers(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.drop = 2
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.Message(0)
	r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
	r.slack.Shows(ts, "The task goes on.")
	if k := r.serve.takes(); len(k) != 3 || k[0] != k[1] || k[1] != k[2] {
		t.Errorf("takes: %+v", k)
	}
}

func TestAClickThatServeCannotTakeInTimeEndsAndIsNeverSentAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		drop int
		want string
	}{
		"serve never had it":    {0, "Nothing was done."},
		"serve may have had it": {1000, "its result is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait())
			r.serve.drop = c.drop
			r.opts.Timing.GiveUp = 300 * time.Millisecond
			r.run()
			ts := r.slack.Message(0)
			r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
			if c.drop == 0 {
				r.serve.stop()
			}
			r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
			r.slack.Shows(ts, "did not answer for 30 minutes")
			r.slack.Shows(ts, c.want)
			r.slack.Element(ts, "Keep it") // to press again
			if c.drop == 0 {
				r.serve.start()
			}
			n := len(r.serve.takes())
			never(t, "it was sent after its end", func() bool { return len(r.serve.takes()) > n })
			if strings.Contains(r.state(), "env-1") {
				t.Error("the click is still in the state")
			}
		})
	}
}

func TestATextLeavesTheStateOnceServeHasIt(t *testing.T) {
	t.Parallel()
	const text = "keep both of them"
	r := newRig(t, aWait())
	r.run()
	ts := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
	r.serve.stop()
	if a := r.slack.Deliver("env-1", submission(ts, offerID("own"), text)); a["payload"] != nil {
		t.Errorf("the form stays open though the answer is written down: %v", a)
	}
	if !strings.Contains(r.state(), text) {
		t.Fatal("the text is not in the state, so a restart would lose it")
	}
	r.serve.set(func() {
		r.serve.take = func(buttonwire.Take) buttonwire.Result {
			return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
		}
		r.serve.result = func(string) buttonwire.Result {
			return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
		}
	})
	r.serve.start()
	r.slack.Shows(ts, "Working on it.")
	if k := r.serve.takes(); len(k) != 1 || k[0].Text != text {
		t.Errorf("takes: %+v", k)
	}
	if s := r.state(); strings.Contains(s, text) || !strings.Contains(s, "r-1") {
		t.Errorf("the state after serve's receipt: %s", s)
	}
}

func TestAClickThatCannotBeWrittenDownIsNotTaken(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
	chmod := func(mode os.FileMode) {
		if err := os.Chmod(r.opts.Config.StateDir, mode); err != nil {
			t.Fatal(err)
		}
	}
	// The save of what serve was told comes after serve heard it. After the chmod it would fail, and a bridge that
	// cannot save shows no card in the health file.
	eventually(t, "the saved state of the told card", func() bool { return strings.Contains(r.state(), `"told":true`) })
	eventually(t, "the card in the health file", func() bool { return len(r.health().Posted) == 1 })
	chmod(0o500)
	defer chmod(0o700)
	p := r.slack.Click(ts, "Keep it")
	send := func() {
		r.slack.Send(r.slack.Conn(0), object{"type": "interactive", "envelope_id": "env-1", "payload": p})
	}
	send()
	r.slack.Ack("env-1") // so Slack does not send it again
	eventually(t, "the note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
	if n := r.slack.Made("chat.postEphemeral")[0]; !strings.Contains(str(n, "text"), "cannot write its state. Nothing was done.") {
		t.Errorf("the note: %v", n)
	}
	eventually(t, "a health file without the card that takes no click", func() bool { return r.health().V == 1 && len(r.health().Posted) == 0 })
	a := r.slack.Deliver("env-2", submission(ts, offerID("own"), "yes"))
	if !strings.Contains(str(a, "payload", "errors", "answer"), "cannot write its state") {
		t.Errorf("the form: %v", a)
	}
	chmod(0o700)
	eventually(t, "the card in the health file again", func() bool { return len(r.health().Posted) == 1 })
	r.slack.Deliver("env-1", p) // the acknowledgement was lost: its user was told that nothing was done
	never(t, "it was taken", func() bool { return len(r.serve.takes()) > 0 })
}

func TestAnOldButtonsOutcomeLeavesTheNextQuestionAlone(t *testing.T) {
	t.Parallel()
	for name, click := range map[string]func(r *rig, ts string) object{
		"a button": func(r *rig, ts string) object { return r.slack.Click(ts, "Keep it") },
		"a form":   func(_ *rig, ts string) object { return submission(ts, offerID("own"), "yes") },
	} {
		for _, state := range []buttonwire.State{buttonwire.StateUsed, buttonwire.StateStale, buttonwire.StateDone, buttonwire.StateRefused} {
			t.Run(name+" "+string(state), func(t *testing.T) {
				t.Parallel()
				r := newRig(t, aWait())
				r.serve.take = answers(state, "The word on the old one.")
				r.run()
				ts := r.slack.Message(0)
				p := click(r, ts)
				r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{nextWait()} })
				r.slack.Shows(ts, "And the index?")
				a := r.slack.Deliver("env-1", p)
				if state == buttonwire.StateRefused && a["payload"] != nil {
					return // the form says it
				}
				eventually(t, "the note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
				if n := r.slack.Made("chat.postEphemeral")[0]; !strings.Contains(str(n, "text"), "The word on the old one.") {
					t.Errorf("the note: %v", n)
				}
				never(t, "the next question changed", func() bool {
					s := r.slack.Shown(ts)
					return strings.Contains(s, "The word on") || !strings.Contains(s, offerID("next0"))
				})
			})
		}
	}
}

func TestEachClickLeavesOneLineWithItsOutcome(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateRefused, "Not now.")
	r.run()
	ts := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts}) // a form comes long after its message
	stranger := r.slack.Click(ts, "Keep it")
	stranger["user"] = object{"id": "U0STRANGER", "team_id": team}
	lost := r.slack.Click(ts, "Keep it")
	lost["container"] = object{"type": "message", "message_ts": "1600000000.000001", "channel_id": channel}
	lost["actions"].([]any)[0].(object)["block_id"] = "x"
	for envelope, p := range map[string]object{
		"env-stranger": stranger, "env-lost": lost, "env-form": r.slack.Click(ts, "Answer in my words"), "env-take": r.slack.Click(ts, "Keep it"),
		"env-sent": submission(ts, offerID("own"), "the typed words"), "env-empty": submission(ts, offerID("own"), " "),
	} {
		r.slack.Deliver(envelope, p)
	}
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(offerID(s)))) }
	for envelope, want := range map[string][3]string{
		"env-stranger": {"U0STRANGER", hash("keep"), "stranger"}, "env-lost": {user, hash("keep"), "unknown message"},
		"env-form": {user, hash("own"), "form"}, "env-take": {user, hash("keep"), "refused"},
		"env-sent": {user, hash("own"), "refused"}, "env-empty": {user, hash("own"), "no text"},
	} {
		var lines []object
		eventually(t, "the line of "+envelope, func() bool {
			lines = nil
			for l := range strings.Lines(r.log.String()) {
				var o object
				if json.Unmarshal([]byte(l), &o) == nil && o["msg"] == "a click" && o["envelope"] == envelope {
					lines = append(lines, o)
				}
			}
			return len(lines) > 0
		})
		if l := lines[0]; len(lines) != 1 || l["team"] != team || l["user"] != want[0] || l["offer"] != want[1] || l["outcome"] != want[2] {
			t.Errorf("%s: %v", envelope, lines)
		}
	}
	if s := r.log.String(); strings.Contains(s, offerID("keep")) || strings.Contains(s, offerID("own")) || strings.Contains(s, "the typed words") {
		t.Error("the log holds an offer or a text")
	}
}

func TestSlowCallsAfterTheAcknowledgementHoldNoClickBack(t *testing.T) {
	t.Parallel()
	for method, change := range map[string]func(p object, i int){
		"chat.postEphemeral": func(p object, i int) { p["user"] = object{"id": "U0STRANGER" + strconv.Itoa(i), "team_id": team} },
		"views.open":         func(object, int) {},
	} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait())
			release := make(chan struct{})
			r.slack.OnCall(func(_ http.ResponseWriter, m string, _ object) bool {
				if m == method {
					<-release
				}
				return false
			})
			defer close(release)
			r.run()
			ts := r.slack.Message(0)
			for i := range maxClicks + 5 {
				p := r.slack.Click(ts, "Answer in my words")
				change(p, i)
				start := time.Now()
				r.slack.Deliver("env-"+strconv.Itoa(i), p)
				if d := time.Since(start); d > time.Second {
					t.Fatalf("click %d was acknowledged after %s", i+1, d)
				}
			}
		})
	}
}

func TestANoteWaitsOutSlacksRateLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.slack.OnCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method != "chat.postEphemeral" || len(r.slack.Made(method)) > 1 {
			return false
		}
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	})
	r.run()
	ts := r.slack.Message(0)
	stranger := func(id string) object {
		p := r.slack.Click(ts, "Keep it")
		p["user"] = object{"id": id, "team_id": team}
		return p
	}
	start := time.Now()
	r.slack.Deliver("env-1", stranger("U0ONE"))
	eventually(t, "the first try", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
	r.slack.Deliver("env-2", stranger("U0TWO"))
	eventually(t, "both notes", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 3 })
	if d := time.Since(start); d < 950*time.Millisecond {
		t.Errorf("called again after %s, Slack asked for 1 s", d)
	}
	if n := r.slack.Made("chat.postEphemeral"); n[1]["user"] != "U0ONE" || n[2]["user"] != "U0TWO" {
		t.Errorf("the notes: %v", n)
	}
}

func TestTheNotesThatWaitAreBounded(t *testing.T) {
	t.Parallel()
	b, err := New(newRig(t).opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxNotices + 10 {
		b.note("U"+strconv.Itoa(i), "x")
		b.note("U0", "x")
	}
	if len(b.notices) != maxNotices {
		t.Errorf("%d notes", len(b.notices))
	}
}

func TestSlacksAnswersOfAFaultKeepTheLostMessageAndTheWaitIsPostedInTheEnd(t *testing.T) {
	t.Parallel()
	const faults = 8
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.opts.Timing.BackoffMin, r.opts.Timing.BackoffMax = time.Millisecond, 2*time.Millisecond
	r.slack.OnCall(func(w http.ResponseWriter, method string, body object) bool {
		n := len(r.slack.Made(method))
		if method != "chat.postMessage" || n > faults {
			return false
		}
		if n == 1 { // a part of the call worked: the message stands
			r.slack.Do(discard{http.Header{}}, method, body)
			reply(w, object{"ok": false, "error": "internal_error"})
			return true
		}
		w.WriteHeader(http.StatusBadGateway)
		return true
	})
	r.run()
	first, last := r.slack.Message(0), r.slack.Message(1)
	r.slack.Deliver("env-1", r.slack.Click(first, "Keep it"))
	r.slack.Shows(first, "The task goes on.")
	r.slack.Shows(last, "The task goes on.")
	if n := len(r.slack.Made("chat.postMessage")); n != faults+1 {
		t.Errorf("%d posts", n)
	}
}

func TestAnotherChannelGetsWhatWaitsAnew(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.run()
	ts := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
	r.stop()
	r.opts.Config.Channel = "C0OTHER"
	r.run()
	r.slack.Message(1)
	if p := r.slack.Made("chat.postMessage")[1]; p["channel"] != "C0OTHER" {
		t.Errorf("the second post: %v", p["channel"])
	}
	never(t, "an old message was edited in the new channel", func() bool { return len(r.slack.Made("chat.update")) > 0 })
}

func TestAnAppNamedOnlyInTheProfileIsAnotherAppToo(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.slack.OnCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method == "chat.postMessage" {
			reply(w, object{"ok": true, "ts": "1700000000.000009", "message": object{"bot_profile": object{"app_id": "A0OTHER"}}})
		}
		return method == "chat.postMessage"
	})
	r.run()
	r.healthIs(HealthRefused)
}

func TestTokensOfTwoAppsPostNoSecondMessageAndAreARefusal(t *testing.T) {
	t.Parallel()
	next := aWait()
	next.Key = "factory/8"
	r := newRig(t, aWait(), next)
	r.slack.BotApp = "A0OTHER"
	r.run()
	r.healthIs(HealthRefused)
	ts := r.slack.Message(0)
	r.slack.Shows(ts, "different apps")
	if strings.Contains(r.slack.Shown(ts), `"button"`) {
		t.Error("the message keeps buttons that go nowhere")
	}
	never(t, "one more message", func() bool { return len(r.slack.Made("chat.postMessage")) > 1 })
	if len(r.health().Posted) != 0 {
		t.Error("the message counts as posted")
	}
}

func TestAnotherVersionOfServeGetsNoWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.version = 2
	r.run()
	r.healthIs(HealthVersion)
	if n := len(r.slack.Made("chat.postMessage")); n != 0 {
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
		return r.serve.hellos > 0 || len(r.slack.Made("chat.postMessage")) > 0
	})
}

func submission(ts, offer, text string) object {
	return slacktest.Submission(jsonOf(object{"offer": offer, "channel": channel, "ts": ts}), text)
}

func TestOwnWordsOpenAFormWhoseSubmissionIsTheOneTake(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.Message(0)
	r.slack.Deliver("env-1", r.slack.Click(ts, "Answer in my words"))
	eventually(t, "the form", func() bool { return len(r.slack.Made("views.open")) == 1 })
	open := r.slack.Made("views.open")[0]
	if open["trigger_id"] != "trigger-1" || str(open, "view", "callback_id") != "own_words" || !strings.Contains(str(open, "view", "private_metadata"), offerID("own")) {
		t.Errorf("the form: %s", jsonOf(open))
	}
	if n := len(r.serve.takes()); n != 0 {
		t.Fatalf("%d takes for a form that only opened", n)
	}
	p := submission(ts, offerID("own"), " use <b> & keep both \n")
	p["view"].(object)["private_metadata"] = str(open, "view", "private_metadata")
	if a := r.slack.Deliver("env-2", p); a["payload"] != nil {
		t.Errorf("the form stays open: %v", a)
	}
	if k := r.serve.takes(); len(k) != 1 || k[0].Text != "use <b> & keep both" || k[0].Offer != offerID("own") || k[0].TS != ts {
		t.Fatalf("takes: %+v", k)
	}
	r.slack.Shows(ts, "“Answer in my words”")
}

func TestAFormsClickIsInTheLogBeforeItsAcknowledgement(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	open := make(chan struct{})
	r.slack.OnCall(func(_ http.ResponseWriter, method string, _ object) bool {
		if method == "views.open" {
			<-open
		}
		return false
	})
	r.run()
	defer close(open)
	r.slack.Deliver("env-1", r.slack.Click(r.slack.Message(0), "Answer in my words"))
	if s := r.log.String(); !strings.Contains(s, `"env-1"`) {
		t.Errorf("a process that ended here would have left no trace of the click: %s", s)
	}
}

func TestAnOldButtonOpensNoFormOfTheNextQuestion(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	ts := r.slack.Message(0)
	old := r.slack.Click(ts, "Answer in my words")
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{nextWait()} })
	r.slack.Shows(ts, "And the index?")
	r.slack.Deliver("env-1", old)
	eventually(t, "the note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
	if n := r.slack.Made("chat.postEphemeral")[0]; !strings.Contains(str(n, "text"), "Nothing was done") {
		t.Errorf("the note: %v", n)
	}
	never(t, "a form", func() bool { return len(r.slack.Made("views.open")) > 0 })
}

// The text is in the form alone, so an empty acknowledgement, which closes the form, would lose it.
func TestARefusedFormThatComesAgainGetsTheSameAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateRefused, "Give this one in Magnum.")
	r.run()
	ts := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
	for range 2 {
		a := r.slack.Deliver("env-1", submission(ts, offerID("own"), "yes"))
		if str(a, "payload", "errors", "answer") != "Give this one in Magnum." {
			t.Errorf("the form: %v", a)
		}
	}
	if n := len(r.serve.takes()); n != 1 {
		t.Errorf("%d takes", n)
	}
}

func TestTheButtonsComeBackWhenTheLastOfTwoAnswersIsRefusedInItsForm(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	form := make(chan struct{})
	var over atomic.Bool
	r.serve.take = func(k buttonwire.Take) buttonwire.Result {
		if k.Text != "" {
			<-form
			return buttonwire.Result{State: buttonwire.StateRefused, Words: "Not this one."}
		}
		return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
	}
	r.serve.result = func(string) buttonwire.Result {
		if over.Load() {
			return buttonwire.Result{State: buttonwire.StateRefused, Words: "Not that one."}
		}
		return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
	}
	r.run()
	ts := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts})
	r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
	r.slack.Shows(ts, "Working on it.")
	r.slack.Send(r.slack.Conn(0), object{"type": "interactive", "envelope_id": "env-2", "accepts_response_payload": true,
		"payload": submission(ts, offerID("own"), "yes")})
	eventually(t, "the form's take", func() bool { return len(r.serve.takes()) == 2 })
	over.Store(true)
	eventually(t, "the end of the first one", func() bool { return !strings.Contains(r.state(), "r-1") })
	close(form)
	if a := r.slack.Ack("env-2"); str(a, "payload", "errors", "answer") != "Not this one." {
		t.Errorf("the form: %v", a)
	}
	r.slack.Shows(ts, "Rename it") // the edit comes behind the acknowledgement
	r.slack.Element(ts, "Rename it")
}

func TestARefusedFormKeepsTheTextOpenWithTheReason(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateRefused, "Give this one in Magnum.")
	r.run()
	ts := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: ts}) // a form comes long after its message
	a := r.slack.Deliver("env-1", submission(ts, offerID("own"), "ask: alice"))
	if str(a, "payload", "response_action") != "errors" || str(a, "payload", "errors", "answer") != "Give this one in Magnum." {
		t.Errorf("a refused form: %v", a)
	}
	r.serve.stop()
	a = r.slack.Deliver("env-2", submission(ts, offerID("own"), "yes"))
	if a["payload"] != nil {
		t.Errorf("a form whose answer is written down stays open: %v", a)
	}
	if a = r.slack.Deliver("env-3", submission(ts, offerID("own"), " \n ")); str(a, "payload", "errors", "answer") == "" {
		t.Errorf("an empty form: %v", a)
	}
}

func TestARefusedButtonLeavesTheOthers(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateRefused, "The slot has changes.")
	r.run()
	ts := r.slack.Message(0)
	r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
	r.slack.Shows(ts, "The slot has changes.")
	r.slack.Element(ts, "Rename it")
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
	ts := r.slack.Message(0)
	block, menu := r.slack.Element(ts, "Choose an answer")
	opts, _ := menu["options"].([]any)
	if menu["type"] != "static_select" || len(opts) != 7 {
		t.Fatalf("the menu: %s", jsonOf(menu))
	}
	r.slack.Deliver("env-1", slacktest.ClickOn(ts, block, object{"type": "static_select", "action_id": menu["action_id"], "selected_option": opts[5]}))
	eventually(t, "the take", func() bool { return len(r.serve.takes()) == 1 })
	if k := r.serve.takes(); k[0].Offer != offerID("o6") {
		t.Fatalf("takes: %+v", k)
	}
	r.slack.Shows(ts, "Answer 6")
}

func TestOnlyANamedEndClosesAMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	ts := r.slack.Message(0)
	r.serve.set(func() { r.serve.list = buttonwire.List{} })
	never(t, "a wait that a read left out was closed", func() bool { return len(r.slack.Made("chat.update")) > 0 })
	r.serve.set(func() {
		r.serve.list = buttonwire.List{Ended: []buttonwire.Ended{{Key: "factory/7", Revision: 3, Words: "Ended in Magnum at 14:05."}}}
	})
	r.slack.Shows(ts, "Ended in Magnum at 14:05.")
	if strings.Contains(r.slack.Shown(ts), `"button"`) {
		t.Error("an ended wait keeps its buttons")
	}
	eventually(t, "no message in the health file", func() bool { return len(r.health().Posted) == 0 })
	r.serve.set(func() { r.serve.list = buttonwire.List{Waits: []buttonwire.Wait{aWait()}} })
	never(t, "an old read opened an ended wait again", func() bool { return len(r.slack.Made("chat.postMessage")) > 1 })
}

func TestAChangedQuestionIsEditedAndTheNextOneAfterAnAnswerIsANewMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "Answered.")
	r.run()
	ts := r.slack.Message(0)
	next := func(rev int64, q string) {
		w := aWait()
		w.Revision, w.Question = rev, q
		r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	}
	next(4, "Keep both columns?")
	r.slack.Shows(ts, "Keep both columns?")
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 4, Channel: channel, TS: ts})
	if n := len(r.slack.Made("chat.postMessage")); n != 1 {
		t.Fatalf("%d messages for a changed question", n)
	}
	r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
	r.slack.Shows(ts, "Answered.")
	next(5, "And the index?")
	r.slack.Shows(r.slack.Message(1), "And the index?")
	if !strings.Contains(r.slack.Shown(ts), "Answered.") {
		t.Error("the answered message lost its result")
	}
}

func TestAQuestionThatChangesDuringItsPostIsEdited(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	posted := make(chan struct{})
	r.slack.OnCall(func(_ http.ResponseWriter, method string, _ object) bool {
		if method == "chat.postMessage" {
			<-posted
		}
		return false
	})
	r.run()
	eventually(t, "the post", func() bool { return len(r.slack.Made("chat.postMessage")) == 1 })
	w := aWait()
	w.Revision, w.Question = 4, "Keep both columns?"
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	eventually(t, "the change in the state", func() bool { return strings.Contains(r.state(), "Keep both columns?") })
	close(posted)
	r.slack.Shows(r.slack.Message(0), "Keep both columns?")
	never(t, "a second message", func() bool { return len(r.slack.Made("chat.postMessage")) > 1 })
}

func TestAReminderKeepsTheAnswersAndComesBackAsANewMessage(t *testing.T) {
	t.Parallel()
	for name, slow := range map[string]bool{"at once": false, "slowly": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait())
			done := answers(buttonwire.StateDone, "Again at 15:05.")
			r.serve.take = done
			if slow {
				r.serve.take = func(buttonwire.Take) buttonwire.Result {
					return buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
				}
				r.serve.result = func(string) buttonwire.Result { return done(buttonwire.Take{}) }
			}
			r.run()
			ts := r.slack.Message(0)
			r.slack.Deliver("env-1", r.slack.Click(ts, "In 1 hour"))
			r.slack.Shows(ts, "Again at 15:05.")
			r.slack.Element(ts, "Keep it")
			if strings.Contains(r.slack.Shown(ts), offerID("hour")) {
				t.Error("the reminder's button stays")
			}
			w := aWait()
			w.Revision, w.Reminded = 4, 1700003600
			r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
			r.slack.Message(1)
			r.slack.Shows(ts, "newer message")
			if strings.Contains(r.slack.Shown(ts), `"button"`) {
				t.Error("the old message keeps its buttons")
			}
			w.Revision, w.Question = 5, "Another question?"
			r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
			r.slack.Shows(r.slack.Message(1), "Another question?")
			never(t, "the same reminder made one more message", func() bool { return len(r.slack.Made("chat.postMessage")) > 2 })
		})
	}
}

// A refused answer while a reminder runs says why, and until when the message is quiet stays.
func TestARefusalKeepsUntilWhenTheMessageIsQuiet(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = func(k buttonwire.Take) buttonwire.Result {
		if k.Offer == offerID("hour") {
			return buttonwire.Result{State: buttonwire.StateDone, Words: "Quiet until 15:05."}
		}
		return buttonwire.Result{State: buttonwire.StateRefused, Words: "Not now."}
	}
	r.run()
	ts := r.slack.Message(0)
	keep := r.slack.Click(ts, "Keep it")
	r.slack.Deliver("env-1", r.slack.Click(ts, "In 1 hour"))
	r.slack.Shows(ts, "Quiet until 15:05.")
	if n := strings.Count(r.slack.Shown(ts), "Quiet until"); n != 1 {
		t.Errorf("the message says %d times until when it is quiet, want once", n)
	}
	r.slack.Deliver("env-2", keep)
	r.slack.Shows(ts, "Not now.")
	r.slack.Shows(ts, "Quiet until 15:05.")
	r.slack.Element(ts, "Keep it")
}

// The process can end before it writes down that a reminder was chosen: serve says when one came due.
func TestADueReminderIsANewMessageThoughNobodyRemembersItsClick(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	r.slack.Message(0)
	w := aWait()
	w.Revision, w.Reminded = 4, 1700003600
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	r.slack.Message(1)
}

func TestServeHearsWhichCardsAreOpen(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.Message(0)
	named := func(cards ...buttonwire.Card) func() bool {
		return func() bool {
			r.serve.mu.Lock()
			defer r.serve.mu.Unlock()
			for _, q := range slices.Backward(r.serve.requests) {
				if q.Type == buttonwire.RequestList {
					return slices.Equal(q.Open, cards)
				}
			}
			return false
		}
	}
	eventually(t, "the open card in a list request", named(buttonwire.Card{Key: "factory/7", Revision: 3}))
	r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
	r.slack.Shows(ts, "The task goes on.")
	eventually(t, "a list request without the closed card", named())
}

func TestAFailedEditIsKeptAndTriedAgainAfterARestart(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.run()
	ts := r.slack.Message(0)
	p := r.slack.Click(ts, "Keep it")
	r.slack.OnCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method == "chat.update" {
			w.WriteHeader(http.StatusBadGateway)
		}
		return method == "chat.update"
	})
	r.slack.Deliver("env-1", p)
	eventually(t, "two tries", func() bool { return len(r.slack.Made("chat.update")) > 1 })
	r.stop()
	r.slack.OnCall(nil)
	r.run()
	r.slack.Shows(ts, "The task goes on.")
}

func TestAMessageSomebodyDeletedIsLeftAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateRefused, "Not now.")
	r.run()
	ts := r.slack.Message(0)
	p := r.slack.Click(ts, "Keep it")
	r.slack.Delete(ts)
	r.slack.Deliver("env-1", p)
	eventually(t, "the edit", func() bool { return len(r.slack.Made("chat.update")) == 1 })
	eventually(t, "no message in the health file", func() bool { return len(r.health().Posted) == 0 })
	never(t, "it was tried or posted again", func() bool {
		return len(r.slack.Made("chat.update")) > 1 || len(r.slack.Made("chat.postMessage")) > 1
	})
}

// The message of A leaves the channel, by hand or by Slack's retention, and A is answered elsewhere: B is no message
// that somebody deleted.
func TestAQuestionWhoseEarlierMessageIsGoneIsPosted(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	ts := r.slack.Message(0)
	r.slack.Delete(ts)
	w := aWait()
	w.Revision, w.Question = 4, "Another?"
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	r.slack.Shows(r.slack.Message(1), "Another?")
	never(t, "a third message", func() bool { return len(r.slack.Made("chat.postMessage")) > 2 })
}

func TestAnAnswerWhoseMessageIsGoneIsConfirmedToItsUser(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"message_not_found", "edit_window_closed"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait())
			r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
			r.run()
			p := r.slack.Click(r.slack.Message(0), "Keep it")
			r.slack.OnCall(func(w http.ResponseWriter, method string, _ object) bool {
				if method == "chat.update" {
					reply(w, object{"ok": false, "error": code})
				}
				return method == "chat.update"
			})
			r.slack.Deliver("env-1", p)
			eventually(t, "the note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
			if n := r.slack.Made("chat.postEphemeral")[0]; n["user"] != user || !strings.Contains(str(n, "text"), "“1. Keep it”: The task goes on.") {
				t.Errorf("the note: %v", n)
			}
			never(t, "a second note or a second message", func() bool {
				return len(r.slack.Made("chat.postEphemeral")) > 1 || len(r.slack.Made("chat.postMessage")) > 1
			})
		})
	}
}

// The message went while the answer was on its way, so no edit is left to fail when it ends.
func TestAnAnswerThatEndsAfterItsMessageWentIsConfirmedToItsUser(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	var over atomic.Bool
	running := buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
	r.serve.take = func(buttonwire.Take) buttonwire.Result { return running }
	r.serve.result = func(string) buttonwire.Result {
		if over.Load() {
			return buttonwire.Result{State: buttonwire.StateDone, Words: "The task goes on."}
		}
		return running
	}
	r.run()
	ts := r.slack.Message(0)
	p := r.slack.Click(ts, "Keep it")
	r.slack.Delete(ts)
	r.slack.Deliver("env-1", p)
	eventually(t, "the failed edit", func() bool { return strings.Contains(r.state(), `"gone":true`) })
	over.Store(true)
	eventually(t, "the note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
	never(t, "a new message", func() bool { return len(r.slack.Made("chat.postMessage")) > 1 })
}

func TestAnAnsweredQuestionGetsNoButtonsBackBesideTheNextOne(t *testing.T) {
	t.Parallel()
	for _, state := range []buttonwire.State{buttonwire.StateUsed, buttonwire.StateRefused} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, aWait())
			var over atomic.Bool
			running := buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
			r.serve.take = func(buttonwire.Take) buttonwire.Result { return running }
			r.serve.result = func(string) buttonwire.Result {
				if over.Load() {
					return buttonwire.Result{State: state, Words: "Too late."}
				}
				return running
			}
			r.run()
			ts := r.slack.Message(0)
			r.slack.Deliver("env-1", r.slack.Click(ts, "Keep it"))
			r.slack.Shows(ts, "Working on it.")
			r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{nextWait()} })
			r.slack.Shows(r.slack.Message(1), "And the index?")
			over.Store(true)
			eventually(t, "the end of the click", func() bool { return !strings.Contains(r.state(), "r-1") })
			eventually(t, "the last edit", func() bool { return !strings.Contains(r.slack.Shown(ts), "Working on it.") })
			eventually(t, "the note", func() bool { return len(r.slack.Made("chat.postEphemeral")) == 1 })
			if n := r.slack.Made("chat.postEphemeral")[0]; !strings.Contains(str(n, "text"), "Too late.") {
				t.Errorf("the note: %v", n)
			}
			never(t, "the old question has buttons", func() bool { return strings.Contains(r.slack.Shown(ts), `"button"`) })
			r.slack.Element(r.slack.Message(1), "Keep it")
		})
	}
}

func TestARateLimitIsWaitedOut(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.slack.OnCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method != "chat.postMessage" || len(r.slack.Made(method)) > 1 {
			return false
		}
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	})
	start := time.Now()
	r.run()
	r.slack.Message(0)
	if d := time.Since(start); d < 950*time.Millisecond {
		t.Errorf("tried again after %s, Slack asked for 1 s", d)
	}
	if n := len(r.slack.Made("chat.postMessage")); n != 2 {
		t.Errorf("%d tries", n)
	}
}

// Slack has the message, magnum-slack never heard so: a second one appears, and the first one still works.
func TestAMessageLostBetweenThePostAndItsRecordStillTakesAClick(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.slack.OnCall(func(w http.ResponseWriter, method string, body object) bool {
		if method != "chat.postMessage" || len(r.slack.Made(method)) > 1 {
			return false
		}
		r.slack.Do(discard{http.Header{}}, method, body)
		panic(http.ErrAbortHandler)
	})
	r.opts.Timing.BackoffMin, r.opts.Timing.BackoffMax = time.Hour, time.Hour // the process ends before its next try
	r.run()
	lost := r.slack.Message(0)
	eventually(t, "the failed post in the log", func() bool { return strings.Contains(r.log.String(), "chat.postMessage") })
	r.stop()
	r.run()
	second := r.slack.Message(1)
	r.slack.Deliver("env-1", r.slack.Click(lost, "Keep it"))
	r.slack.Shows(lost, "The task goes on.")
	r.slack.Shows(second, "The task goes on.")
	if k := r.serve.takes(); len(k) != 1 || k[0].TS != lost {
		t.Errorf("takes: %+v", k)
	}
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: lost})
}

func TestAClickBeforeThePostsAnswerNeedsNoEdit(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	answer := make(chan struct{})
	r.slack.OnCall(func(w http.ResponseWriter, method string, body object) bool {
		if method != "chat.postMessage" {
			return false
		}
		r.slack.Do(discard{http.Header{}}, method, body)
		<-answer
		reply(w, object{"ok": true, "ts": r.slack.Message(0)})
		return true
	})
	r.run()
	r.slack.Deliver("env-1", r.slack.Click(r.slack.Message(0), "Answer in my words"))
	close(answer)
	eventually(t, "the form", func() bool { return len(r.slack.Made("views.open")) == 1 })
	never(t, "an edit that changes nothing", func() bool { return len(r.slack.Made("chat.update")) > 0 })
}

// The first post's answer is lost and the second message, of the same look, is edited: the first one still shows what
// it showed.
func TestALostMessageKeepsItsRevisionWhenItsCopyIsEdited(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.slack.OnCall(func(w http.ResponseWriter, method string, body object) bool {
		if method != "chat.postMessage" || len(r.slack.Made(method)) > 1 {
			return false
		}
		r.slack.Do(discard{http.Header{}}, method, body)
		panic(http.ErrAbortHandler)
	})
	r.run()
	lost, second := r.slack.Message(0), r.slack.Message(1)
	w := nextWait()
	w.Question = aWait().Question
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	r.slack.Shows(second, offerID("next0"))
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 4, Channel: channel, TS: second})
	r.slack.Deliver("env-1", r.slack.Click(lost, "Keep it"))
	eventually(t, "the take", func() bool { return len(r.serve.takes()) == 1 })
	if p := r.serve.posted(); !slices.Contains(p, buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: lost}) {
		t.Errorf("serve does not know what the first message shows: %+v", p)
	}
}

// The answer to the first post is lost and the question gets another look before the second one: both messages
// stand, each with its own revision, and an answer on either is good.
func TestALostMessageKeepsTheRevisionThatItShows(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.serve.take = answers(buttonwire.StateDone, "The task goes on.")
	r.slack.OnCall(func(w http.ResponseWriter, method string, body object) bool {
		if method != "chat.postMessage" || len(r.slack.Made(method)) > 1 {
			return false
		}
		r.slack.Do(discard{http.Header{}}, method, body)
		panic(http.ErrAbortHandler)
	})
	r.opts.Timing.BackoffMin, r.opts.Timing.BackoffMax = time.Second, time.Second // the new look comes before the next try
	r.run()
	lost := r.slack.Message(0)
	eventually(t, "the failed post in the log", func() bool { return strings.Contains(r.log.String(), "chat.postMessage") })
	w := nextWait()
	w.Question = aWait().Question
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{w} })
	second := r.slack.Message(1)
	r.slack.Element(second, "Keep it")
	r.slack.Deliver("env-1", r.slack.Click(lost, "Keep it"))
	eventually(t, "the take", func() bool { return len(r.serve.takes()) == 1 })
	if k := r.serve.takes()[0]; k.TS != lost || k.Offer != offerID("keep") {
		t.Errorf("the take: %+v", k)
	}
	if p := r.serve.posted(); !slices.Contains(p, buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: lost}) {
		t.Errorf("serve does not know what the first message shows: %+v", p)
	}
	r.slack.Shows(lost, offerID("next0")) // it is edited as the other one
}

func TestAMessageThatCannotBeEditedAnyMoreGetsOneSuccessor(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	first := r.slack.Message(0)
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: first})
	r.slack.OnCall(func(w http.ResponseWriter, method string, body object) bool {
		if method != "chat.update" || body["ts"] != first {
			return false
		}
		reply(w, object{"ok": false, "error": "edit_window_closed"})
		return true
	})
	r.serve.set(func() { r.serve.list.Waits = []buttonwire.Wait{nextWait()} })
	second := r.slack.Message(1)
	r.slack.Shows(second, "And the index?")
	r.serve.set(func() {
		r.serve.list = buttonwire.List{Ended: []buttonwire.Ended{{Key: "factory/7", Revision: 4, Words: "Answered in Magnum."}}}
	})
	r.slack.Shows(second, "Answered in Magnum.")
	never(t, "a third message, or one more edit of the first", func() bool {
		return len(r.slack.Made("chat.postMessage")) != 2 || len(r.slack.Made("chat.update")) != 2
	})
}

// nextWait is the question after aWait's, under the same key.
func nextWait() buttonwire.Wait {
	w := aWait()
	w.Revision, w.Question = 4, "And the index?"
	for i := range w.Offers {
		w.Offers[i].ID = offerID("next" + strconv.Itoa(i))
	}
	return w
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
			ts := r.slack.Message(0)
			old := r.slack.Conn(0)
			p := r.slack.Click(ts, "Keep it")
			r.slack.Send(old, object{"type": "disconnect", "reason": reason})
			if c := r.slack.Conn(1); c.Query == old.Query {
				t.Error("the second connection used the first one's URL")
			}
			r.slack.Send(old, object{"type": "interactive", "envelope_id": "env-1", "payload": p})
			r.slack.Ack("env-1")
			r.slack.Shows(ts, "The task goes on.")
		})
	}
}

func TestALostConnectionIsOpenedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait()).run()
	r.slack.Conn(0).Close()
	r.slack.Conn(1)
	r.healthIs(HealthOK)
}

func TestASilentConnectionIsNoticedByItsPings(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.slack.Silent = true
	r.opts.Timing.Ping, r.opts.Timing.PongWait = 20*time.Millisecond, 40*time.Millisecond
	r.run()
	r.slack.Conn(1)
}

func TestSocketModeSwitchedOffIsARefusal(t *testing.T) {
	t.Parallel()
	r := newRig(t).run()
	r.healthIs(HealthOK)
	r.slack.OnCall(func(w http.ResponseWriter, method string, _ object) bool {
		if method == "apps.connections.open" {
			reply(w, object{"ok": false, "error": "forbidden_team"})
		}
		return method == "apps.connections.open"
	})
	r.slack.Send(r.slack.Conn(0), object{"type": "disconnect", "reason": "link_disabled"})
	r.healthIs(HealthRefused)
	r.slack.OnCall(nil)
	r.healthIs(HealthOK)
}

func TestARefusedPostShowsInTheHealthFileUntilItWorks(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.slack.OnCall(func(w http.ResponseWriter, method string, _ object) bool {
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
	r.slack.OnCall(nil)
	r.slack.Message(0)
	r.healthIs(HealthOK)
}

func TestATokenOfAnotherTeamDoesNoWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, aWait())
	r.opts.Config.Team = "T0OTHER"
	r.run()
	r.healthIs(HealthRefused)
	never(t, "a connection or a message with another team's token", func() bool {
		return len(r.slack.Made("apps.connections.open"))+len(r.slack.Made("chat.postMessage")) > 0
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
	r.slack.Send(r.slack.Conn(0), object{"type": "events_api", "envelope_id": "env-9", "payload": object{}})
	r.slack.Ack("env-9")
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

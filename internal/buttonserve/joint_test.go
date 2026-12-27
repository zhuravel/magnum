package buttonserve

// The two programs of the Slack buttons together: the real magnum-slack (slackbridge.Bridge) between a fake Slack
// and the real server of this package on a real socket, with the real factory engine behind it. Only the two peer
// checks are not the kernel's, so it runs on macOS too.

import (
	"bufio"
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/slackbridge"
	"github.com/zhuravel/magnum/internal/slackbridge/slacktest"
)

// joint is a rig whose client is a bridge.
type joint struct {
	*rig
	slack      *slacktest.Slack
	opts       slackbridge.Options
	stopBridge func()
	serveLog   *lockedLog
	bridgeLog  *lockedLog
}

type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type trusted struct{}

func (trusted) Check(*net.UnixConn) error { return nil }

const (
	jointQuestion = "When does the coupon expire?"
	jointWords    = "Only on the paid plans"
)

func token(t *testing.T, name, value string) slackbridge.Token {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := slackbridge.ReadToken(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// newJoint has one task that asks jointQuestion, and both programs at work.
func newJoint(t *testing.T) (*joint, int64) {
	t.Helper()
	q := ordinary(jointQuestion, "Seven days before", "One day before")
	q.Recommended = 1
	return newJointOf(t, func(r *rig) int64 { return r.asks("PR-12345", q) })
}

// newJointOf has the one task that makes, and both programs at work.
func newJointOf(t *testing.T, makes func(*rig) int64) (*joint, int64) {
	t.Helper()
	r := newRig(t)
	j := &joint{rig: r, slack: slacktest.New(t), serveLog: new(lockedLog), bridgeLog: new(lockedLog)}
	r.cfg.Buttons = config.Buttons{Enabled: true, SlackTeam: slacktest.Team, SlackUser: slacktest.User}
	r.log, r.first = j.serveLog, 300*time.Millisecond
	j.opts = slackbridge.Options{
		Config: slackbridge.Config{Socket: r.socket, ServeUID: 1, ServeCgroup: "/user.slice/user-1.slice/magnum-buttons.service", Team: slacktest.Team,
			User: slacktest.User, Channel: slacktest.Channel, StateDir: t.TempDir(), HealthFile: filepath.Join(t.TempDir(), "health.json")},
		App: token(t, slackbridge.AppCredential, j.slack.App), Bot: token(t, slackbridge.BotCredential, j.slack.Bot), Peer: trusted{}, Commit: "def",
		Log: slog.New(slog.NewTextHandler(j.bridgeLog, nil)), APIBase: j.slack.API(), LinkOK: func(u *url.URL) bool { return u.Scheme == "ws" },
		Timing: slackbridge.Timing{List: 15 * time.Millisecond, Follow: 10 * time.Millisecond, Health: 50 * time.Millisecond, Pace: time.Millisecond,
			Ping: time.Minute, PongWait: time.Second, Click: 2 * time.Second, Ack: 2500 * time.Millisecond, GiveUp: time.Minute, Drain: 2 * time.Second, BackoffMin: 10 * time.Millisecond,
			BackoffMax: 40 * time.Millisecond, Refused: 50 * time.Millisecond, API: 5 * time.Second},
	}
	id := makes(r)
	r.serve()
	j.bridge()
	t.Cleanup(func() {
		j.stopBridge()
		j.quietLogs()
	})
	return j, id
}

// bridge starts magnum-slack on its state directory, as a new process would.
func (j *joint) bridge() {
	j.t.Helper()
	b, err := slackbridge.New(j.opts)
	if err != nil {
		j.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(j.t.Context()))
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	var once sync.Once
	j.stopBridge = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				j.t.Errorf("the bridge: %v", err)
			}
		})
	}
}

var buttonValue = regexp.MustCompile(`"value":"([^"]+)"`)

// quietLogs checks that neither log holds a token, a connection's ticket, a button's id, a question or an answer.
func (j *joint) quietLogs() {
	j.t.Helper()
	secrets := []string{j.slack.App, j.slack.Bot, slacktest.Ticket, "coupon expire", "Seven days", "One day before", jointWords}
	for _, method := range []string{"chat.postMessage", "chat.update"} {
		for _, body := range j.slack.Made(method) {
			for _, m := range buttonValue.FindAllStringSubmatch(slacktest.JSON(body), -1) {
				secrets = append(secrets, m[1])
			}
		}
	}
	if len(secrets) < 10 {
		j.t.Errorf("only %d things to look for in the logs: no button's id was found", len(secrets))
	}
	for name, log := range map[string]string{"serve": j.serveLog.String(), "magnum-slack": j.bridgeLog.String()} {
		if log == "" {
			j.t.Errorf("%s logged nothing", name)
		}
		for i, s := range secrets {
			if strings.Contains(log, s) {
				j.t.Errorf("%s's log holds secret %d of the list", name, i)
			}
		}
	}
}

// shown waits for the i-th message to hold a button.
func (j *joint) shown(i int) string {
	j.t.Helper()
	ts := j.slack.Message(i)
	j.slack.Shows(ts, `"type":"actions"`)
	return ts
}

// closed waits for message ts to hold words and no button.
func (j *joint) closed(ts string, words ...string) {
	j.t.Helper()
	for _, w := range words {
		j.slack.Shows(ts, w)
	}
	slacktest.Eventually(j.t, "a message without buttons", func() bool { return !strings.Contains(j.slack.Shown(ts), `"type":"actions"`) })
}

// answered checks the one answer of the task's question and that the daemon got n requests.
func (j *joint) answered(id int64, answer, via string, n int) {
	j.t.Helper()
	slacktest.Eventually(j.t, "the stored answer", func() bool { return j.question(id, 1, 0).State == registry.QuestionAnswered })
	if q := j.question(id, 1, 0); q.Answer != answer || q.AnsweredVia != via {
		j.t.Errorf("the stored answer is %q via %q, want %q via %q", q.Answer, q.AnsweredVia, answer, via)
	}
	if got := len(j.requests()); got != n {
		j.t.Errorf("%d requests, want %d", got, n)
	}
}

// told waits until the clicker alone is told words.
func (j *joint) told(words string) {
	j.t.Helper()
	slacktest.Eventually(j.t, "a note with "+words, func() bool {
		for _, n := range j.slack.Made("chat.postEphemeral") {
			if strings.Contains(slacktest.JSON(n), words) {
				return true
			}
		}
		return false
	})
}

func TestJointTheRecommendedButtonStoresItsAnswerAndTheMessageSaysSo(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	for _, words := range []string{"PR-12345: Coupon expiry", jointQuestion, "2. One day before", "(recommended)"} {
		j.slack.Shows(ts, words)
	}
	j.slack.Deliver("e1", j.slack.Click(ts, "One day before"))
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "One day before”", wordsDone)
	if n := len(j.slack.Made("chat.postMessage")); n != 1 {
		t.Errorf("%d messages, want 1", n)
	}
}

func TestJointOwnWordsGoThroughTheForm(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	j.slack.Deliver("e1", j.slack.Click(ts, "Answer in my words"))
	slacktest.Eventually(t, "the form", func() bool { return len(j.slack.Made("views.open")) == 1 })
	meta := slacktest.Str(j.slack.Made("views.open")[0], "view", "private_metadata")
	j.slack.Deliver("e2", slacktest.Submission(meta, jointWords))
	j.answered(id, jointWords, registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "“Answer in my words”", wordsDone)
}

func TestJointOneClickCountsOnceAndALaterOneHearsWhatStands(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	first, second := j.slack.Click(ts, "One day before"), j.slack.Click(ts, "Seven days before")
	j.slack.Deliver("e1", first)
	j.slack.Deliver("e1", first)
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "One day before”")
	j.slack.Deliver("e2", second)
	j.told("lready answered")
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "One day before”")
}

// Two clicks that both run: the message names the one that the daemon took.
func TestJointOfTwoClicksThatRunTheMessageNamesTheOneThatCounts(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	first, second := j.slack.Click(ts, "One day before"), j.slack.Click(ts, "Seven days before")
	j.set(func() { j.held = true })
	j.slack.Deliver("e1", first)
	j.slack.Deliver("e2", second)
	slacktest.Eventually(t, "both requests", func() bool { return len(j.requests()) == 2 })
	j.tick()
	won := j.question(id, 1, 0).Answer
	j.closed(ts, "chose, ", won+"”")
	j.told("lready answered")
	j.answered(id, won, registry.AnsweredViaSlack, 2)
}

func TestJointAnAnswerInMagnumWinsOverAStaleButton(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	stale := j.slack.Click(ts, "One day before")
	if _, err := j.reg.EnqueueRequest(t.Context(), factory.ReqAnswer, factory.AnswerPayload{TaskID: id, Revision: 1, Answers: map[int]string{0: "Never"},
		Surface: "cli"}); err != nil {
		t.Fatal(err)
	}
	j.tick()
	j.slack.Deliver("e1", stale)
	slacktest.Eventually(t, "the click's outcome", func() bool { return strings.Contains(j.bridgeLog.String(), "outcome=used") })
	j.answered(id, "Never", "", 1)
	j.closed(ts, "nswered in magnum")
	j.told("“Never”")
	if shown := j.slack.Shown(ts); strings.Contains(shown, "chose") || strings.Contains(shown, "Never") {
		t.Errorf("the message says that the click counted, or tells the answer: %s", shown)
	}
}

func TestJointAStrangersClickDoesNothing(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	before := j.slack.Shown(ts)
	for envelope, change := range map[string]func(slacktest.Object){
		"e1": func(p slacktest.Object) {
			p["user"] = slacktest.Object{"id": "U0STRANGER", "team_id": slacktest.Team}
		},
		"e2": func(p slacktest.Object) {
			p["team"], p["user"] = slacktest.Object{"id": "T0STRANGER"}, slacktest.Object{"id": slacktest.User, "team_id": "T0STRANGER"}
		},
	} {
		p := j.slack.Click(ts, "One day before")
		change(p)
		j.slack.Deliver(envelope, p)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(j.requests()); n != 0 || j.question(id, 1, 0).State != registry.QuestionOpen || j.slack.Shown(ts) != before {
		t.Errorf("%d requests, the question %s, the message %s; want nothing changed", n, j.question(id, 1, 0).State, j.slack.Shown(ts))
	}
	j.slack.Deliver("e3", j.slack.Click(ts, "One day before"))
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "One day before”")
}

func TestJointAButtonWorksAfterARestartOfServe(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	old := j.slack.Click(ts, "One day before")
	j.restart()
	j.slack.Deliver("e1", old)
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "One day before”")
}

func TestJointAClickWhileServeIsDownIsTakenWhenItIsBack(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	click := j.slack.Click(ts, "One day before")
	j.stop()
	j.slack.Deliver("e1", click)
	j.stopBridge() // and magnum-slack restarts too: the click is in its state
	j.bridge()
	j.serve()
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "One day before”")
}

func TestJointTheBridgeRestartsBetweenAClickAndItsResult(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	j.set(func() { j.held = true })
	j.slack.Deliver("e1", j.slack.Click(ts, "One day before"))
	slacktest.Eventually(t, "the request", func() bool { return len(j.requests()) == 1 })
	j.stopBridge()
	j.tick()
	j.bridge()
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "One day before”", wordsDone)
}

func TestJointAStoppedDaemonTakesTheClickWhenItRuns(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	j.set(func() { j.up = false })
	j.slack.Deliver("e1", j.slack.Click(ts, "One day before"))
	j.slack.Shows(ts, "Nothing was done yet")
	j.restart()
	j.set(func() { j.up = true })
	j.tick()
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(ts, "chose, ", "One day before”", wordsDone)
	if strings.Contains(j.slack.Shown(ts), "Nothing was done") {
		t.Errorf("the message still says that nothing was done: %s", j.slack.Shown(ts))
	}
}

func TestJointAReminderIsQuietThenAsksInANewMessage(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	old := j.slack.Click(ts, "One day before")
	j.slack.Deliver("e1", j.slack.Click(ts, "Remind me in 1 hour"))
	j.slack.Shows(ts, "Quiet until ")
	j.stopBridge() // what it remembers of the click is not needed
	j.set(func() { j.ahead = 59 * time.Minute })
	j.bridge()
	time.Sleep(200 * time.Millisecond)
	if n := len(j.slack.Made("chat.postMessage")); n != 1 {
		t.Fatalf("%d messages before the reminder is due, want 1", n)
	}
	j.set(func() { j.ahead = 61 * time.Minute })
	again := j.shown(1)
	j.set(func() { j.ahead = 0 }) // the click is of the bridge's clock, which is the real one
	j.slack.Shows(again, jointQuestion)
	j.slack.Deliver("e2", old) // the first message's button works on for 7 days, for the same question
	j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
	j.closed(again, "nswered from Slack")
	j.closed(ts)
	if n := len(j.slack.Made("chat.postMessage")); n != 2 {
		t.Errorf("%d messages, want 2", n)
	}
}

// Two messages ask one question, and the form of the first one answers it: nobody reads the typed words in the channel.
func TestJointTypedWordsStayOutOfTheChannel(t *testing.T) {
	j, id := newJoint(t)
	ts := j.shown(0)
	form := j.slack.Click(ts, "Answer in my words")
	j.slack.Deliver("e1", form)
	slacktest.Eventually(t, "the form", func() bool { return len(j.slack.Made("views.open")) == 1 })
	meta := slacktest.Str(j.slack.Made("views.open")[0], "view", "private_metadata")
	j.slack.Deliver("e2", j.slack.Click(ts, "Remind me in 1 hour"))
	j.slack.Shows(ts, "Quiet until ")
	j.set(func() { j.ahead = 61 * time.Minute })
	again := j.shown(1)
	j.set(func() { j.ahead = 0 }) // the click is of the bridge's clock, which is the real one
	late := j.slack.Click(again, "One day before")
	j.slack.Deliver("e3", slacktest.Submission(meta, jointWords))
	j.answered(id, jointWords, registry.AnsweredViaSlack, 1)
	j.closed(again, "nswered from Slack")
	j.closed(ts)
	j.slack.Deliver("e4", late)
	j.told("“" + jointWords + "”")
	for _, method := range []string{"chat.postMessage", "chat.update"} {
		for _, m := range j.slack.Made(method) {
			if strings.Contains(slacktest.JSON(m), jointWords) {
				t.Errorf("%s holds the typed words: %s", method, slacktest.JSON(m))
			}
		}
	}
}

// cable is the way between the bridge and serve, on a socket of its own. A test cuts it at a take.
type cable struct {
	serve string // serve's socket
	mu    sync.Mutex
	cut   func(pass func()) // called at the next take instead of passing it; the cable is dead from then on
	dead  bool
}

// lay puts a cable before serve's socket and starts the bridge on it.
func (j *joint) lay() *cable {
	j.t.Helper()
	c := &cable{serve: j.socket}
	j.opts.Config.Socket = filepath.Join(filepath.Dir(j.socket), "cable.sock")
	ln, err := new(net.ListenConfig).Listen(j.t.Context(), "unix", j.opts.Config.Socket)
	if err != nil {
		j.t.Fatal(err)
	}
	var open sync.WaitGroup
	open.Go(func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			open.Go(func() { c.carry(client) })
		}
	})
	j.t.Cleanup(func() { _ = ln.Close(); open.Wait() })
	j.stopBridge()
	j.bridge()
	return c
}

// carry moves the hellos, then each request and its reply, until one side ends or the cable is cut.
func (c *cable) carry(client net.Conn) {
	defer func() { _ = client.Close() }()
	server, err := new(net.Dialer).DialContext(context.Background(), "unix", c.serve)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	up, down := bufio.NewReader(client), bufio.NewReader(server)
	for {
		line, err := up.ReadBytes('\n')
		if err != nil || c.cutAt(line, func() { _, _ = server.Write(line); _, _ = down.ReadBytes('\n') }) {
			return
		}
		if _, err := server.Write(line); err != nil {
			return
		}
		if line, err = down.ReadBytes('\n'); err != nil {
			return
		}
		if _, err := client.Write(line); err != nil {
			return
		}
	}
}

// cutAt says whether the cable is dead, after line.
func (c *cable) cutAt(line []byte, pass func()) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cut != nil && bytes.Contains(line, []byte(`"type":"take"`)) {
		c.cut(pass)
		c.cut, c.dead = nil, true
	}
	return c.dead
}

// The bridge is killed, with no last save, right after Slack has its acknowledgement or once serve has the click and
// its reply is still on the way. The next run ends the click, once.
func TestJointAKilledBridgeLosesNoClickAndSendsNoneTwice(t *testing.T) {
	for name, passes := range map[string]bool{"after the acknowledgement": false, "after serve took it": true} {
		t.Run(name, func(t *testing.T) {
			j, id := newJoint(t)
			ts := j.shown(0)
			c := j.lay()
			dir, left := j.opts.Config.StateDir, t.TempDir()
			killed := make(chan struct{})
			c.mu.Lock()
			c.cut = func(pass func()) {
				defer close(killed)
				for end := time.Now().Add(5 * time.Second); !j.slack.Acked("e1") && time.Now().Before(end); {
					time.Sleep(time.Millisecond)
				}
				if passes {
					pass()
				}
				if err := os.CopyFS(filepath.Join(left, "state"), os.DirFS(dir)); err != nil {
					t.Error(err)
				}
			}
			c.mu.Unlock()
			j.slack.Deliver("e1", j.slack.Click(ts, "One day before"))
			<-killed
			j.stopBridge()
			if n := len(j.requests()); (n == 1) != passes {
				t.Errorf("%d requests before the restart", n)
			}
			j.restart() // serve too, from its file
			j.opts.Config.StateDir = filepath.Join(left, "state")
			c.mu.Lock()
			c.dead = false
			c.mu.Unlock()
			j.bridge()
			j.answered(id, "One day before", registry.AnsweredViaSlack, 1)
			j.closed(ts, "chose, ", "One day before”", wordsDone)
			if n := len(j.slack.Made("chat.postMessage")); n != 1 {
				t.Errorf("%d messages, want 1", n)
			}
		})
	}
}

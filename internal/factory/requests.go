package factory

// The CLI's and the screen's requests (the factory registry's requests
// table): each tick answers the pending ones before it advances any task,
// so an answer, a decision or a stop takes effect in the same tick. A
// payload decodes with unknown fields refused (a newer CLI's field must not
// be dropped), a request that waited longer than requestTTL fails as
// expired, and a handler that panics fails its request, never the daemon.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/textx"
)

// Request kinds.
const (
	ReqStart   = "start"
	ReqAnswer  = "answer"
	ReqDecide  = "decide"
	ReqStop    = "stop"
	ReqPreview = "preview"
	ReqLetGo   = "let_go"
	ReqRetry   = "retry"
	ReqFocus   = "focus"
	ReqTalk    = "talk"
	ReqRate    = "rate"
)

// FocusPayload is a ReqFocus: the factory screen of process PID gained
// (Focused) or lost its terminal's focus at At. It carries no words and is
// no input of yours.
type FocusPayload struct {
	Focused bool
	PID     int
	At      time.Time
}

// Live reports whether f is the focus of a screen that still runs: it is
// focused, and its process lives as a magnum process (a pid reused by
// another program does not count). A screen that ended while focused
// holds nothing.
func (f FocusPayload) Live() bool {
	return f.Focused && f.PID > 0 && engine.DrainerAlive(f.PID)
}

// focusRequest keeps the screen's focus report p in focus.json, where the
// delivery of the alerts reads it (ReadScreenFocus), so a daemon restart
// keeps it: the latest report wins, and an older one that arrives late
// changes nothing.
func (e *Engine) focusRequest(_ context.Context, p FocusPayload) (string, error) {
	if p.PID <= 0 || p.At.IsZero() {
		return "", errors.New("a focus report names the screen's pid and its time")
	}
	if cur, err := ReadScreenFocus(e.d.Layout); err == nil && cur.At.After(p.At) {
		return "kept the newer focus report", nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(e.d.Layout.FactoryFocus()), 0o700); err != nil {
		return "", err
	}
	if err := fsx.WriteFileAtomic(e.d.Layout.FactoryFocus(), append(b, '\n'), 0o600); err != nil {
		return "", err
	}
	if p.Focused {
		return "the screen has focus", nil
	}
	return "the screen lost focus", nil
}

// RetryPayload is a ReqRetry: task TaskID, which waits on you, goes on at
// its stage. Surface is where you asked, for the record of your input.
type RetryPayload struct {
	TaskID  int64
	Surface string
	// AcceptQA is your acceptance of what QA's newest run left you at the
	// task's head (`magnum factory retry --accept-qa`): the defects that
	// block which the writer declined, its fixes or declines the run did not
	// walk again, or the states a walk that reached its pages could not
	// reach. The next QA run there lets the defects pass, the task goes on
	// at once with the states flagged, and the PR body names each as
	// accepted by you.
	AcceptQA bool
	// AcceptDeclined is your acceptance of every finding the writer
	// declined in the loop that the task's local review's stop for you, at
	// the round limit or by your end, ended (`magnum factory retry
	// --accept-declined`), and of the findings of its round at their place,
	// at the head the stop's round reviewed (review_accept.go): the stop
	// decides again at once, with no round, and a safe stop passes to the
	// ready card, which names each as declined by the writer, accepted by
	// you; any other keeps the task with you. Head is the head you saw the
	// stop at, or QA's run at for AcceptQA (the screen's y/N named it; the
	// CLI reads the task's as it runs): the daemon refuses an accept whose
	// head is not the stop's or the run's, and one with none (a CLI or a
	// screen older than the field).
	AcceptDeclined bool   `json:",omitempty"`
	Head           string `json:",omitempty"`
	// Staging is a staging env of a published task's PR (staging_qa.go):
	// the retry walks staging QA there again, with AcceptQA accepts the bugs
	// its newest walk found at its head (a new head blocks them again), and
	// with Skip ends it skipped. "" for a retry of the task's stage.
	Staging string `json:",omitempty"`
	Skip    bool   `json:",omitempty"`
	// Repo and Number name your own PR that no task carries (owner/name and
	// its number), with Staging and TaskID 0 alone: your word on that PR's
	// staging QA there (staging_qa_own_action.go), as for a task's. Both
	// are left out of a task's retry.
	Repo   string `json:",omitempty"`
	Number int    `json:",omitempty"`
	// Receipt, By and Expect are a click's in Slack (SurfaceSlack), which
	// needs all three and takes no other field than TaskID beside them; a
	// retry of any other surface has none of them. By is who clicked, whom
	// the daemon checks itself, and Expect the wait on you that the button
	// was made for (go_on_slack.go).
	Receipt string         `json:",omitempty"`
	By      *AnswerBy      `json:",omitempty"`
	Expect  *registry.Wait `json:",omitempty"`
}

// TalkPayload is a ReqTalk: you want to talk with the liaison of task
// TaskID, or, with PR set (owner/name#N), about the calls that PR's fixer
// left you with its call liaison (talk_call.go). Surface is where you
// asked, for the record.
type TalkPayload struct {
	TaskID  int64
	PR      string `json:",omitempty"`
	Surface string
}

// LetGoPayload is a ReqLetGo: you looked at the pane of task TaskID's Role,
// whose last prompt may or may not have arrived, and let the prompt go.
type LetGoPayload struct {
	TaskID        int64
	Role, Surface string
}

// expiredPrefix starts the answer of a request the daemon let expire
// (requestTTL): "expired after 31m".
const expiredPrefix = "expired after "

// Expired reports whether result is the answer of a request the daemon let
// expire, older than its TTL when it came to it: nothing ran it, and no
// daemon refused it.
func Expired(result string) bool { return strings.HasPrefix(strings.TrimSpace(result), expiredPrefix) }

const (
	// requestTTL is how long a request may wait for the daemon; an older
	// one fails as expired: whoever sent it gave up long ago, and what it
	// asked may no longer fit.
	requestTTL = 30 * time.Minute
	// maxRequestsPerTick bounds the requests one tick answers.
	maxRequestsPerTick = 32
)

// StopPayload is a ReqStop: stop task TaskID for good. Surface is where you
// asked (the screen, the CLI), for the record of your input.
type StopPayload struct {
	TaskID  int64
	Surface string
}

// handleRequests answers the pending requests, oldest first.
func (e *Engine) handleRequests(ctx context.Context) {
	reqs, err := e.reg.PendingRequests(ctx, maxRequestsPerTick)
	if err != nil {
		e.log.Warn("factory requests", "err", err)
		return
	}
	for _, q := range reqs {
		now := e.now() // of this request: the ones before it may have taken minutes
		if now.Before(e.clickTries[q.ID]) {
			continue
		}
		if age := now.Sub(q.Created); age > requestTTL {
			stored, err := e.clickStored(ctx, q)
			switch {
			case err != nil:
				e.log.Warn("read what became of an old click", "request", q.ID, "err", err)
				continue // asked again at the next tick
			case !stored: // a stored click runs again instead: it never expires
				e.complete(ctx, q, errors.New(expiredPrefix+shortAge(age)), "")
				continue
			}
		}
		e.handleRequest(ctx, q)
	}
}

// clickStored reports whether request q is a click in Slack whose answer or
// go-on is stored.
func (e *Engine) clickStored(ctx context.Context, q registry.Request) (bool, error) {
	if q.Receipt == "" {
		return false, nil
	}
	_, stored, err := e.reg.RequestByReceipt(ctx, q.Receipt)
	return stored, err
}

// handleRequest answers one request; a panic in its handler fails it.
func (e *Engine) handleRequest(ctx context.Context, q registry.Request) {
	defer func() {
		if r := recover(); r != nil {
			msg := textx.Clip(strings.Join(strings.Fields(scrub.Secrets(fmt.Sprint(r))), " "), panicRunes)
			e.log.Error("panic in a request handler; the daemon goes on", "request", q.ID, "kind", q.Kind, "panic", msg,
				"stack", execx.Redact(string(debug.Stack())))
			e.complete(context.WithoutCancel(ctx), q, fmt.Errorf("the factory daemon failed on this request: %s", msg), "")
		}
	}()
	if err := notFromSlack(q); err != nil { // answers_slack.go
		e.complete(ctx, q, err, "")
		return
	}
	switch q.Kind {
	case ReqStop:
		respond(e, ctx, q, e.stopTask)
	case ReqLetGo:
		respond(e, ctx, q, e.letGo)
	case ReqCodexNever:
		respond(e, ctx, q, e.codexNeverRequest) // codex_never.go
	case ReqStart:
		respond(e, ctx, q, func(ctx context.Context, p StartPayload) (string, error) { return e.startRequest(ctx, q.ID, p) })
	case ReqPreview:
		respond(e, ctx, q, e.previewRequest)
	case ReqAnswer:
		respond(e, ctx, q, e.answerRequest)
	case ReqOverride:
		respond(e, ctx, q, e.overrideRequest) // past_override.go
	case ReqDecide:
		respond(e, ctx, q, e.decideRequest)
	case ReqRetry:
		respond(e, ctx, q, e.retryTask)
	case ReqFocus:
		respond(e, ctx, q, e.focusRequest)
	case ReqRate:
		respond(e, ctx, q, e.rateTask)
	case ReqFinishReview:
		respond(e, ctx, q, e.finishReview)
	case ReqStack:
		respond(e, ctx, q, e.stackRequest) // stack.go
	case ReqTalk:
		e.talkRequest(ctx, q)
	case ReqFix, ReqFixOff, ReqFixOn, ReqFixDone, ReqFixDecide, ReqFixCI, ReqMergeParent, ReqFixStop, ReqHandoff:
		e.prRequest(ctx, q) // fix_requests.go
	case ReqFixFault:
		respond(e, ctx, q, e.faultRequest) // fix_fault.go
	case ReqHeartbeat:
		respond(e, ctx, q, e.heartbeatRequest) // heartbeat.go
	default:
		e.complete(ctx, q, fmt.Errorf("unknown request kind %q", q.Kind), "")
	}
}

// respond completes request q with fn's result on its decoded payload.
func respond[T any](e *Engine, ctx context.Context, q registry.Request, fn func(context.Context, T) (string, error)) {
	var p T
	if err := decode(q, &p); err != nil {
		e.complete(ctx, q, err, "")
		return
	}
	res, err := fn(ctx, p)
	e.complete(ctx, q, err, res)
}

// decode reads q's payload into v, refusing a field v does not know: it
// comes from a newer CLI, and running without it could do what it was sent
// to prevent.
func decode(q registry.Request, v any) error {
	if len(q.Payload) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(q.Payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return fmt.Errorf("request %d (%s): this factory daemon predates %s: `magnum factory install` restarts it on this build, then retry", q.ID, q.Kind, field)
		}
		return fmt.Errorf("request %d (%s): bad payload: %w", q.ID, q.Kind, err)
	}
	return nil
}

// wordsKinds are the requests that carry your words (a preview's draft, a
// start's text, an answer, a decision's note): their payload is emptied
// once answered, since only the inputs table keeps your words, scrubbed.
var wordsKinds = []string{ReqPreview, ReqStart, ReqAnswer, ReqOverride, ReqDecide, ReqFixDecide}

// complete ends request q (EndRequest): done with result, or failed with
// err's text, its secrets masked (scrub.Secrets: the answer the CLI and the
// screen show you keeps the hosts it names, a tracker's or a server's), its
// event scrubbed whole, as Engine.event's; the payload of a request of your
// words goes (wordsKinds). A click in Slack whose answer or whose go-on is
// stored never fails: it stays pending until all that follows is done
// (tryClickAgain).
func (e *Engine) complete(ctx context.Context, q registry.Request, err error, result string) {
	if err != nil && e.tryClickAgain(ctx, q, err) {
		return
	}
	if q.Receipt != "" { // on the tick alone: a talk ends on a goroutine of its own (talk.go)
		delete(e.clickTries, q.ID)
	}
	end := registry.RequestEnd{State: registry.RequestDone, Result: result, Forget: slices.Contains(wordsKinds, q.Kind),
		Event: registry.Event{Kind: "request", Phase: registry.PhaseOK}}
	if err != nil {
		end.State, end.Result, end.Event.Phase = registry.RequestFailed, scrub.Secrets(err.Error()), registry.PhaseFail
	}
	end.Event.Text = scrub.Text(fmt.Sprintf("request %d (%s): %s", q.ID, q.Kind, eventWords(q, err != nil, end.Result)))
	if cerr := e.reg.EndRequest(ctx, q.ID, end); cerr != nil {
		e.log.Warn("complete a factory request", "request", q.ID, "err", cerr)
		if errors.Is(cerr, registry.ErrConflict) { // whoever sent it ended it as unanswered, but it ran
			e.event(ctx, 0, end.Event.Kind, end.Event.Phase, end.Event.Text)
		}
	}
}

// eventWords is what the event of request q's end says of its result: that
// of an answer only how it ended, on every surface, since a refusal quotes
// the answer that stands; of a preview, whose form carries your draft, that
// it was answered; of a click's go-on also where it came from.
func eventWords(q registry.Request, failed bool, result string) string {
	switch {
	case q.Kind == ReqAnswer || q.Kind == ReqOverride:
		return map[bool]string{true: "refused", false: "answered"}[failed] + map[bool]string{true: " (a click in Slack)"}[q.Receipt != ""]
	case q.Kind == ReqPreview && !failed:
		return "the new task's form, answered"
	case q.Kind == ReqRetry && q.Receipt != "":
		return result + " (a click in Slack)"
	}
	return result
}

// clickRetry is the wait between two tries of what follows a stored click.
const clickRetry = time.Minute

// tryClickAgain leaves request q pending when it is a click in Slack whose
// answer or go-on is stored and what follows failed with err: it is tried
// again after clickRetry, as after a restart, for as long as it takes, and
// the log says so once. A click for which that cannot be read now waits too.
func (e *Engine) tryClickAgain(ctx context.Context, q registry.Request, err error) bool {
	stored, serr := e.clickStored(ctx, q)
	if serr == nil && !stored {
		return false
	}
	if serr != nil {
		err = serr // the refusal may quote an answer
	}
	if _, told := e.clickTries[q.ID]; !told {
		e.log.Warn("what follows a click in Slack failed: it is tried again until it is done", "request", q.ID, "every", clickRetry,
			"err", scrub.Text(err.Error()))
	}
	e.clickTries[q.ID] = e.now().Add(clickRetry)
	return true
}

// The screen's own requests (its focus reports, the previews of what you
// type) are kept screenRequestsKept after their answer, with their events,
// and pruned at most every pruneEvery: they are no input of yours, and
// they would grow the registry with every focus change and every pause in
// typing.
const (
	screenRequestsKept = 24 * time.Hour
	pruneEvery         = time.Hour
)

// pruneScreenRequests prunes the screen's own requests answered more than
// screenRequestsKept before now, and their events, once per pruneEvery.
func (e *Engine) pruneScreenRequests(ctx context.Context, now time.Time) {
	if !e.pruned.IsZero() && now.Sub(e.pruned) < pruneEvery {
		return
	}
	e.pruned = now
	n, err := e.reg.PruneRequests(ctx, now.Add(-screenRequestsKept), ReqFocus, ReqPreview)
	switch {
	case err != nil:
		e.log.Warn("prune the screen's requests", "err", err)
	case n > 0:
		e.log.Info("pruned the screen's requests", "requests", n)
	}
}

// shortAge is d as a wait says it: "31m", "2h5m", "45s".
func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d%time.Hour < time.Minute:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dh%dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
}

// stoppable are the states a task can be stopped from: every one but done
// and stopped.
var stoppable = []string{registry.TaskQueued, registry.TaskActive, registry.TaskNeedsYou, registry.TaskWaiting,
	registry.TaskPublished, registry.TaskFailed}

// stopTask stops a task for good (endTask), with your stop as its input.
func (e *Engine) stopTask(ctx context.Context, p StopPayload) (string, error) {
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	if t.State == registry.TaskDone || t.State == registry.TaskStopped {
		return fmt.Sprintf("%s is %s already", TaskKey(t), t.State), nil
	}
	if err := e.endTask(ctx, t, "stopped by you", registry.Input{TaskID: t.ID, Kind: registry.InputStop, Surface: p.Surface, Stage: t.Stage}); err != nil {
		return "", err
	}
	return "stopped " + TaskKey(t), nil
}

// endTask stops task t for good, because, with your input in recorded
// (closeTask): the branch stays.
func (e *Engine) endTask(ctx context.Context, t registry.Task, because string, in registry.Input) error {
	return e.closeTask(ctx, t, taskEnd{from: stoppable, to: registry.TaskStopped, because: because, in: &in})
}

// taskEnd is how a task ends (closeTask): from one of the states from, to
// stopped (you stopped or dropped it) or done (its PR merged), because,
// with your input that ended it (nil: you did not, as for a merge).
type taskEnd struct {
	from    []string
	to      string
	because string
	in      *registry.Input
}

// closeTask ends task t as end says: its state moves (compare-and-set from
// end.from) with its wait cleared and your input recorded when you ended
// it, then its agents are parked (parkEnded), its open attempts end failed,
// its heavy slot is freed and its copy released (the branch stays): the
// copy it holds or a claim of it reserved, a claim that runs cancelled. A
// stop and a merge share it.
func (e *Engine) closeTask(ctx context.Context, t registry.Task, end taskEnd) error {
	if err := e.reg.TransitionTask(ctx, t.ID, end.from, end.to, func(u *registry.TaskUpdate) {
		u.Set("waits_who", "")
		u.Set("waits_what", "")
		u.Because(end.because)
	}); err != nil {
		return err
	}
	if end.in != nil {
		if _, err := e.recordInput(ctx, *end.in); err != nil {
			e.log.Warn("record why a task ended", "task", t.ID, "kind", end.in.Kind, "err", err)
		}
	}
	e.parkEnded(ctx, t)
	e.failOpenAttempts(ctx, t, end.because)
	e.freeHeavy(ctx, t, "its task "+end.to)
	// Whether or not the task names a copy: a claim that waited or failed
	// keeps the copy it reserved, and one that runs is cancelled and its copy
	// released once it ended (sweepClaims).
	e.releaseCopy(ctx, t, end.to)
	delete(e.jiraTries, t.ID)
	delete(e.panics, t.ID)
	delete(e.lastFail, t.ID)
	delete(e.publishFails, t.ID)
	delete(e.inbox, t.ID)
	delete(e.agentRuns, t.ID)
	return nil
}

// parkEnded parks the agents of task t, which ended; while herdr is held
// (down) the park is owed to the next tick with herdr up (payParkDebts),
// so a merge the tick follows without herdr still parks them. A park that
// fails is an event of the task.
func (e *Engine) parkEnded(ctx context.Context, t registry.Task) {
	if e.d.Runtime == nil {
		return
	}
	if _, down := e.holds[HoldHerdr]; down {
		e.parkOwed[t.ID] = true
		return
	}
	if err := e.d.Runtime.Park(ctx, t); err != nil {
		e.event(ctx, t.ID, "park", registry.PhaseFail, err.Error())
	}
}

// payParkDebts parks, once herdr is up, the agents of the tasks that ended
// while it was down (parkEnded): one try each, a failure an event of the
// task, as a stop's own park.
func (e *Engine) payParkDebts(ctx context.Context) {
	if e.d.Runtime == nil {
		return
	}
	for id := range e.parkOwed {
		delete(e.parkOwed, id)
		t, err := e.reg.TaskByID(ctx, id)
		if err != nil {
			e.log.Warn("park an ended task's agents now herdr is up: read the task", "task", id, "err", err)
			continue
		}
		if err := e.d.Runtime.Park(ctx, t); err != nil {
			e.event(ctx, t.ID, "park", registry.PhaseFail, err.Error())
		}
	}
}

// startRequest answers a ReqStart (start): the task it made, or the task
// that holds the key (no failure: the work runs), or why it made none. A
// found key Jira refused for a cause of its own is named after the answer
// (the CLI has no preview to say so). The task records request id, so a
// request handled again after a kill that came before it completed (a
// drain past launchd's ExitTimeOut) answers with the task it made then and
// makes none.
func (e *Engine) startRequest(ctx context.Context, id int64, p StartPayload) (string, error) {
	if t, err := e.reg.TaskByRequest(ctx, id); err == nil {
		return fmt.Sprintf("made %s as task %d before the factory daemon restarted: it is %s", startName(t), t.ID, t.State), nil
	} else if !errors.Is(err, registry.ErrNotFound) {
		return "", err
	}
	p.request = id
	t, note, err := e.startNoted(ctx, p)
	switch {
	case errors.Is(err, ErrKeyRuns):
		return err.Error(), nil
	case err != nil && t.ID > 0: // made, and then a data file failed: the task waits on you
		return "", fmt.Errorf("made task %d, but %w", t.ID, err)
	case err != nil:
		return "", err
	}
	name := startName(t)
	var answer string
	switch {
	case t.State == registry.TaskWaiting && waitsForTracker(t.WaitsWho):
		answer = fmt.Sprintf("%s waits as task %d: %s does not answer; it starts when %s answers", name, t.ID, t.WaitsWho, t.WaitsWho)
	case t.State == registry.TaskQueued:
		answer = fmt.Sprintf("queued %s as task %d: %s: %s", name, t.ID, t.WaitsWho, t.WaitsWhat)
	default:
		answer = fmt.Sprintf("started %s as task %d: %s in %s on %s", name, t.ID, t.Kind, t.Repo, t.Branch)
	}
	if note != "" {
		answer += ". " + note
	}
	return answer, nil
}

// startName is how the answer to a start names task t: its key, or its
// title quoted.
func startName(t registry.Task) string {
	if t.JiraKey != "" {
		return t.JiraKey
	}
	return strconv.Quote(t.Title)
}

// previewRequest answers a ReqPreview with the JSON of the new-task form
// (previewIn).
func (e *Engine) previewRequest(ctx context.Context, p PreviewPayload) (string, error) {
	f, err := e.previewIn(ctx, p.Text, p.Repo)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// letGo is your one action on a prompt of unknown delivery: you looked at
// the pane of the task's role, and the prompt is let go (Runtime.LetGo:
// never sent again). The stage rebuilds its roles from the ledger on its
// next pass, so a role whose let-go prompt was its turn's waits on you with
// a plain reason (recheckFailed). A task that waited on you for unknown
// deliveries goes on once none of them is left, and waits on the others
// meanwhile. It ends the wait after a failure of the task's stage
// (retryLater), as a retry does: the tick it kicks runs the stage.
func (e *Engine) letGo(ctx context.Context, p LetGoPayload) (string, error) {
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	if e.d.Runtime == nil {
		return "", fmt.Errorf("this factory daemon runs no agents")
	}
	n, err := e.d.Runtime.LetGo(ctx, t, p.Role)
	if err != nil {
		return "", err
	}
	if n == 0 { // a role mistyped, or a read settled the prompt since you looked
		return "", fmt.Errorf("%s has no prompt of unknown delivery to %s: there is nothing to let go", TaskKey(t), p.Role)
	}
	delete(e.agentRuns, t.ID)
	delete(e.lastFail, t.ID)
	if _, err := e.recordInput(ctx, registry.Input{TaskID: t.ID, Kind: registry.InputRetry, Surface: p.Surface,
		Stage: t.Stage, Role: p.Role}); err != nil {
		e.log.Warn("record a let-go", "task", t.ID, "err", err)
	}
	if t.State == registry.TaskNeedsYou { // a live task's stage settles its own wait
		if err := e.settleUnknown(ctx, t, "you let the prompt to "+p.Role+" go", false); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("let %d prompt(s) to %s go", n, p.Role), nil
}

// retryTask is your retry (ReqRetry): task p.TaskID, which waits on you,
// goes on at its stage, and your input is recorded. Nothing is skipped: the
// stage's own guard and checks run again on its next pass (a role's file
// checked again, recheckFailed; a fresh local loop after the one that
// stopped for you, toldOfStop; what a check kept for you settled first,
// settleKept; the publish's checks before any step), and the counts that
// sent the task to you (its panics, its checks that did not run to their
// end) start again. A retry sends no prompt of unknown delivery (its role
// stays held until a read settles it or you let it go) and never lifts
// Codex-never. A task that does not wait on you is refused, and so is one
// whose questions wait for your answers: its stage would only ask them
// again. With p.AcceptQA it accepts what QA's newest run left you at the
// task's head (acceptQA): the defects the writer declined, its fixes or
// declines the run did not walk again, or the states it could not reach;
// it is refused when QA left you none of them. With p.AcceptDeclined it
// accepts the findings the writer declined in the loop its local review's
// stop at the round limit or by your end ended, and the findings of that
// stop's round at their place (acceptDeclined), and that stop decides again
// with no round: a safe one lets the task go on, and its stage passes to
// the ready card; any other keeps the task with you, your accept recorded
// and kept, and the answer names what still keeps it. Both accepts in one
// retry are refused, and so is p.AcceptDeclined with p.Staging. A retry
// that names a PR (p.Repo, p.Number) is your word on the staging QA of your
// own PR that no task carries (stagingQAOwnAction). Your
// retry's record (an
// input) is what gives a writer at its cap of fix turns more of them
// (fixBudgetOf) and starts the runtime's ladders over: a record that fails
// to write still lets the task go on, and the answer says so
// (retryUnrecorded). A click in Slack is none of this: it lets the task go
// on from the one wait its button was made for (goOnFromSlack).
func (e *Engine) retryTask(ctx context.Context, p RetryPayload) (string, error) {
	if p.Surface == SurfaceSlack {
		return e.goOnFromSlack(ctx, p)
	}
	switch {
	case p.Receipt != "" || p.By != nil || p.Expect != nil:
		return "", errClickElsewhere
	case p.Staging != "" && p.AcceptDeclined:
		return "", errors.New("--accept-declined accepts the writer's declines at the local review's stop: it takes no --staging, " +
			"which is your word on a published task's staging QA")
	case p.Number != 0 || p.Repo != "": // staging_qa_own_action.go: your word on your own PR's staging QA
		return e.stagingQAOwnAction(ctx, p)
	case p.Staging != "": // staging_qa.go: your word on a published task's staging QA
		return e.stagingQAAction(ctx, p)
	}
	switch {
	case p.Skip:
		return "", errors.New("--skip skips a staging env's QA: name it with --staging")
	case p.AcceptQA && p.AcceptDeclined:
		return "", errors.New("a retry takes --accept-qa or --accept-declined, not both: QA's accept is of a QA run, the other of the local review's stop")
	}
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	if err := retryRefusal(ctx, e.reg, e.d.Layout, t); err != nil {
		return "", err
	}
	same := e.unchangedSince(ctx, t)
	var undo func() // your acceptance goes back when the task does not go on
	switch {
	case p.AcceptQA:
		accepted, u, err := e.acceptQA(ctx, t, p.Head, p.Surface)
		if err != nil {
			return "", err
		}
		same, undo = same+accepted, u
	case p.AcceptDeclined:
		accepted, goOn, u, err := e.acceptDeclined(ctx, t, p.Head, p.Surface)
		if err != nil {
			return "", err
		}
		if !goOn { // the stop is still not safe: the task stays with you, your accept kept
			e.recordAccept(ctx, t, p.Surface)
			return accepted, nil
		}
		same, undo = same+accepted, u
	}
	if err := e.goOn(ctx, t, youLetItGoOn); err != nil {
		if undo != nil {
			undo()
		}
		return "", err
	}
	if _, err := e.recordInput(ctx, registry.Input{TaskID: t.ID, Kind: registry.InputRetry, Surface: p.Surface, Stage: t.Stage}); err != nil {
		e.log.Warn("record a retry", "task", t.ID, "err", err)
		same += "; " + retryUnrecorded
	}
	return goesOnAt(t) + same + e.pausedNote(), nil
}

// youLetItGoOn is the reason of the span of a task you let go on.
const youLetItGoOn = "you let it go on"

// goesOnAt is what the answer to your retry of task t says first.
func goesOnAt(t registry.Task) string {
	return fmt.Sprintf("%s goes on at %s", TaskKey(t), cmp.Or(t.Stage, "its first stage"))
}

// recordAccept records your accept of task t's writer's declines that kept
// it with you (acceptDeclined: its stop is still not safe) as your input, a
// retry's, as an accept that lets the task go on is recorded: through
// surface, at the task's stage.
func (e *Engine) recordAccept(ctx context.Context, t registry.Task, surface string) {
	if _, err := e.recordInput(ctx, registry.Input{TaskID: t.ID, Kind: registry.InputRetry, Surface: surface, Stage: t.Stage}); err != nil {
		e.log.Warn("record an accept of the writer's declines", "task", t.ID, "err", err)
	}
}

// goOn lets task t, which waits on you or on a colleague you asked, go on at
// its stage (because says why, in the task's span): the one transition of
// every go-on, your retry's (retryTask) and each one the factory makes by
// itself where your retry would, so none copies it: the one the last answer
// to the product questions of a stop of the local review makes when they are
// its go-on (afterAnswers, answersGoOn), yours or a colleague's you asked in
// Jira (the task waits on them then, not on you, so it moves from waiting as
// well as from needs you), the live repair's of a task QA stopped on a copy
// behind the code's migrations (repairQASchemaOf), and the live repair's of a
// task an older build's QA stopped on a verdict that reads valid now
// (repairQAWalkOf). The task moves to work
// with no wait, a stop's question of stops.json that waits for your answer
// is closed as before it (closeStops), and what the loop knew of the task is
// dropped: its panics, its failures in a row, its publish's failures, its
// agents' run (the stage is rebuilt from the registry and the agents store,
// as after a restart: what the loop knew of it is what sent the task to
// you, a role stuck with no turn at work, which the rebuild hands the
// runtime to recover, agentsRunOf) and its checks' failures. Each caller
// checks the task's state first: a retry and the repairs take only a task
// that needs you. A click in Slack moves its task in the registry's
// transaction instead (TakeGoOn), with the same transition, and does the rest
// here (wentOn).
func (e *Engine) goOn(ctx context.Context, t registry.Task, because string) error {
	if err := e.reg.TransitionTask(ctx, t.ID, []string{registry.TaskNeedsYou, registry.TaskWaiting}, registry.TaskActive, func(u *registry.TaskUpdate) {
		u.Set("waits_who", "")
		u.Set("waits_what", "")
		u.Because(because)
	}); err != nil {
		return err
	}
	e.wentOn(ctx, t, nil)
	return nil
}

// wentOn is what goOn does once task t moved to work; doing it again before
// the task comes back to you changes nothing. The stops keep names stay as
// they are (closeStops; nil for none).
func (e *Engine) wentOn(ctx context.Context, t registry.Task, keep func(stopAsk) bool) {
	if err := e.closeStops(ctx, t, keep); err != nil { // your retry answers a stop's question as before it: none stays open
		e.log.Warn("close the stop questions a retry answers", "task", t.ID, "err", err)
	}
	delete(e.panics, t.ID)
	delete(e.lastFail, t.ID)
	delete(e.publishFails, t.ID)
	delete(e.agentRuns, t.ID)
	e.checksMu.Lock()
	delete(e.checkFails, t.ID)
	e.checksMu.Unlock()
}

// asksOnCheckAt reports whether task t's question of a check that named no
// failure of the code at head waits for your answer (stops.json): the
// precheck's failure for you its wait is about.
func (e *Engine) asksOnCheckAt(t registry.Task, head string) bool {
	rec, err := readStops(e.d.Layout.FactoryTaskDir(t.ID))
	return err == nil && slices.ContainsFunc(rec.Asks, func(a stopAsk) bool {
		return a.Kind == stopCheck && a.Decision == "" && strings.HasPrefix(a.Key, head+" ")
	})
}

// retryUnrecorded is what the answer to your retry adds when its record
// failed to write: the task goes on as if you had not retried at the cap.
const retryUnrecorded = "your retry was not recorded: the writer gets no more fix turns; retry again"

// unchangedSince is what your retry of task t adds when the precheck's
// failure for you it waits on (precheck.json) would only come again:
// nothing changed since (the branch's head, the precheck commands and
// their environment, checksPrint), with the line the command printed and
// that an edit of the configuration or the PATH needs the daemon's restart
// first (the daemon reads both at its start); ""
// when something changed, or the task waits on you for another cause, or
// any of it cannot be read. It refuses nothing: a cause of the moment may
// be gone.
func (e *Engine) unchangedSince(ctx context.Context, t registry.Task) string {
	line, same := e.sameFailure(ctx, t)
	if !same {
		return ""
	}
	if line != "" {
		line = ": " + line
	}
	return unchangedWords + line + "; an edit of the configuration or of your shell's PATH reaches the checks only after `magnum factory install`"
}

// unchangedWords say that a retry runs what failed again as it was.
const unchangedWords = ", though nothing the factory sees changed since its last failure (the same head, precheck commands and environment)"

// sameFailure reports whether the precheck's failure task t waits on would
// only come again (unchangedSince), with the line its command printed.
func (e *Engine) sameFailure(ctx context.Context, t registry.Task) (line string, same bool) {
	var rec precheckRecord
	if b, err := os.ReadFile(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), precheckRecordFile)); err != nil ||
		json.Unmarshal(b, &rec) != nil {
		return "", false
	}
	if rec.Passed || !rec.ForYou || rec.Commands == "" || !(strings.Contains(t.WaitsWhat, rec.Why) || e.asksOnCheckAt(t, rec.Head)) {
		return "", false
	}
	repo, ok := e.cfg.FactoryRepo(t.Repo)
	if !ok || e.d.Git == nil || t.Branch == "" {
		return "", false
	}
	if head, err := e.d.Git.RevParse(ctx, repo.MainClone, "refs/heads/"+t.Branch); err != nil || head != rec.Head {
		return "", false
	}
	commands, env := e.checksPrint(repo)
	return rec.Line, commands == rec.Commands && env == rec.Env
}

// retryRefusal is the guard of a retry of task t, as retryTask and the
// screen's task card (its r) both ask it: nil when a retry goes on, else
// why not: t does not wait on you, or its questions wait for your answers
// (a retry would only ask them again; asks.json in t's directory of
// layout l says which open questions wait on someone you asked instead). A
// question coding went on the recommended answer of (provisional.json)
// refuses no retry of another wait, and a stop's question (stops.json)
// none at all: your retry closes it and goes on as it did before the
// question. A registry or a file that cannot be read is its error.
func retryRefusal(ctx context.Context, reg *registry.Registry, l paths.Layout, t registry.Task) error {
	if t.State != registry.TaskNeedsYou {
		return retryRefusalOf(t, nil, nil)
	}
	open, err := openQuestionsOf(ctx, reg, t)
	if err != nil || len(open) == 0 {
		return err
	}
	if !waitsOnQuestions(t) { // a question coding went on holds no other wait of yours
		recs, err := readProvisional(l.FactoryTaskDir(t.ID))
		if err != nil {
			return err
		}
		open = withoutProvisional(open, recs)
	}
	stops, err := readStops(l.FactoryTaskDir(t.ID)) // a stop's question your retry closes: it refuses none
	if err != nil {
		return err
	}
	open = withoutStops(open, stops)
	asks, err := readAsksIn(l.FactoryTaskDir(t.ID)) // asks.json only says whom the open questions wait on
	if err != nil {
		return err
	}
	return retryRefusalOf(t, open, asks)
}

// retryRefusalOf is retryRefusal's verdict on what it reads: task t, the
// open questions of its newest revision and asks.json's asks (the screen
// passes its own reads of them).
func retryRefusalOf(t registry.Task, open []registry.Question, asks map[string]ask) error {
	switch {
	case t.State != registry.TaskNeedsYou:
		return fmt.Errorf("%s is %s, not waiting on you: there is nothing to retry", TaskKey(t), t.State)
	case len(open) > 0 && questionsOnYou(open, asks):
		return fmt.Errorf("%s waits for your answers to %s: answer them with `magnum factory answer %d` (it prints them); "+
			"a retry would only ask them again", TaskKey(t), plural(len(open), "question"), t.ID)
	}
	return nil
}

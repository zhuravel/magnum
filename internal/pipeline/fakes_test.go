package pipeline

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// Compile-time checks: the real clients satisfy the interfaces.
var (
	_ Agents = (*agents.Manager)(nil)
	_ GitHub = (*github.Client)(nil)
	_ Git    = (*gitx.Client)(nil)
	_ Keys   = (*herdr.Client)(nil)
)

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

const (
	target   = "abc1234def5678abc1234def5678abc1234def56"
	prevSHA  = "0011223344556677889900112233445566778899"
	slotPath = "/Users/x/Projects/talkable.review1"
)

// submitCall is one Submit the pipeline made.
type submitCall struct {
	Run  store.Run
	Role agents.Role
	Text string
}

// codexCall is one RunShell the pipeline made (any shell role).
type codexCall struct {
	Role                 agents.Role
	Pane, Script, Marker string
	Timeout              time.Duration
	// Ctx is RunShell's: a hook that waits for it to end plays a command
	// still running when its stage is cut.
	Ctx context.Context
}

// behavior scripts what an agent does with a submitted prompt. It runs after
// the run was moved to working (as the real Submit does on a working ack).
type behavior func(f *fakeAgents, run store.Run, text string) error

// fakeAgents implements Agents. NewRun, RolePrompt and ShellLine are the real
// agents.Manager (store and config only); Submit and RunShell are scripted.
type fakeAgents struct {
	t  *testing.T
	st *store.Store
	m  *agents.Manager

	mu         sync.Mutex
	submits    []submitCall
	behaviors  map[agents.Role][]behavior             // consumed in order; the last one repeats
	codex      func(f *fakeAgents, c codexCall) error // codex-review, and shell roles without a shells entry
	shells     map[agents.Role]func(f *fakeAgents, c codexCall) error
	exitStatus map[agents.Role]int // RunShell's status per shell role (default 0)
	codexCalls []codexCall
	reads      map[agents.Role]string
	preflight  map[string]error
	preflights []string
	refuse     map[agents.Role]error // Submit returns it before sending (run stays pending)
	order      []string              // "submit:<role>" / "shell:<role>" in call order
	// blocked: the next n Submits of a role are rejected before sending
	// (herdr agent_blocked): run failed, agents.ErrBlocked.
	blocked map[agents.Role]int
	// loginGone: a role's rejected Submit (blocked) says that the agent
	// waits for its login (agents.ErrLoginRequired beside ErrBlocked).
	loginGone map[agents.Role]bool
	// notReady: the next n Submits of a role are rejected before sending
	// because herdr never registered its agent (agent_not_ready after
	// Submit's wait): run failed.
	notReady map[agents.Role]int
	// noRun, when it returns an error for a run's kind, fails its NewRun.
	noRun func(kind string) error
	// hangs: a role's Submit, once its run is working, returns only when
	// ctx ends (or after 10 s, an error), and its behaviors never run: a
	// turn still in flight when the round cancels it, whose waits cannot
	// move the shared clock before.
	hangs map[agents.Role]bool
	// switches are the SwitchModel calls; switchErr fails them.
	switches  []switchCall
	switchErr error
	// tells are the Tell calls; onTell is what the agent does with
	// the text (nil: nothing), tellErr fails them.
	tells   []submitCall
	onTell  behavior
	tellErr error
	// background is what BackgroundTasks reports per role (absent: unknown).
	background map[agents.Role]int
	// endLeftovers are the EndLeftovers calls (the run of each); leftovers
	// is how many processes a role's call ends (absent: none).
	endLeftovers []store.Run
	leftovers    map[agents.Role]int
	// turnErrors is what TurnError reports per role (absent: none), the
	// error a Codex turn's rollout records.
	turnErrors map[agents.Role]agents.TurnError
	// turnEnds is what TurnEnd reports per run id (absent: unknown).
	turnEnds map[string]agents.TurnError
	// onTurnError runs at each TurnError call (nil: nothing), before it
	// answers and outside the lock.
	onTurnError func(run store.Run)
	// unread is what SessionRefusal answers per role when the session's
	// refusals cannot be read (absent: the real manager's read).
	unread map[agents.Role]error
	// marks is the run whose marker (agents.ReportMarker) the last prompt or
	// line a role got that named one asked its report to start with: an
	// obedient agent writes it (writeReport), a shell line prints it before
	// the command's output (RunShell).
	marks map[agents.Role]string
	// stopShells are the StopShell calls (the run of each); onStopShell is
	// what the stop does (nil: it stops nothing, and says it stopped).
	stopShells  []store.Run
	onStopShell func(f *fakeAgents, run store.Run) error
	// looks are the StopShellAgain calls, a round's later looks at a run
	// whose stop proved nothing: the run, the clock and the call's context.
	// onLook is what a look does; nil: what onStopShell does.
	looks  []shellLook
	onLook func(ctx context.Context, f *fakeAgents, run store.Run) error
	// launched marks the runs whose shell line RunShell "typed": all but
	// those of a role in unsent (RunShell then waits for a busy pane and
	// never types). foreign marks the panes whose command is not the run's
	// own, which InterruptShell never keys (agents.ErrNotOwn). keys is the
	// env's: InterruptShell's ctrl+c goes there.
	launched map[string]bool
	unsent   map[agents.Role]bool
	foreign  map[string]bool
	keys     *fakeKeys
}

// StopShell records the call (the real one signals the run's own job in
// its pane) and runs onStopShell; a run whose line was never typed needs
// no stop, as the real one's.
func (f *fakeAgents) StopShell(ctx context.Context, run store.Run) error {
	f.mu.Lock()
	if !f.launched[run.ID] {
		f.mu.Unlock()
		return nil
	}
	f.stopShells = append(f.stopShells, run)
	f.order = append(f.order, "stop:"+run.Role)
	hook := f.onStopShell
	f.mu.Unlock()
	if hook == nil {
		return nil
	}
	return hook(f, run)
}

// shellLook is one StopShellAgain call.
type shellLook struct {
	run store.Run
	at  time.Time
	ctx context.Context
}

// StopShellAgain records the look and runs onLook; without one, the real
// one's read of the run's pane fails while the pane's server answers
// nothing (fakeKeys.waitErr), and else it does what onStopShell does. A run
// whose line was never typed needs no look.
func (f *fakeAgents) StopShellAgain(ctx context.Context, run store.Run) error {
	f.mu.Lock()
	launched, keys := f.launched[run.ID], f.keys
	f.mu.Unlock()
	if !launched {
		return nil
	}
	var away error
	var at time.Time
	if keys != nil && run.SessionID != nil {
		if s, err := f.st.SessionByID(context.WithoutCancel(ctx), *run.SessionID); err == nil {
			keys.mu.Lock()
			away = keys.waitErr[store.Deref(s.HerdrPaneID)]
			keys.mu.Unlock()
		}
		at = keys.clock.Now()
	}
	f.mu.Lock()
	f.looks = append(f.looks, shellLook{run: run, at: at, ctx: ctx})
	f.order = append(f.order, "look:"+run.Role)
	look, stop := f.onLook, f.onStopShell
	f.mu.Unlock()
	switch {
	case look != nil:
		return look(ctx, f, run)
	case away != nil:
		return away
	case stop != nil:
		return stop(f, run)
	}
	return nil
}

// looked are the StopShellAgain calls.
func (f *fakeAgents) looked() []shellLook {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.looks)
}

// ShellLaunched reports whether RunShell "typed" the run's line.
func (f *fakeAgents) ShellLaunched(runID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.launched[runID]
}

// InterruptShell presses ctrl+c in the run's pane (fakeKeys) once its line
// was typed, unless the pane is foreign (agents.ErrNotOwn, nothing sent).
func (f *fakeAgents) InterruptShell(ctx context.Context, run store.Run) error {
	f.mu.Lock()
	launched, keys := f.launched[run.ID], f.keys
	f.mu.Unlock()
	if !launched || keys == nil || run.SessionID == nil {
		return nil
	}
	s, err := f.st.SessionByID(context.WithoutCancel(ctx), *run.SessionID)
	if err != nil {
		return err
	}
	pane := store.Deref(s.HerdrPaneID)
	f.mu.Lock()
	foreign := f.foreign[pane]
	f.mu.Unlock()
	if foreign {
		return fmt.Errorf("fake: pane %s runs no db-lock with a run token: %w", pane, agents.ErrNotOwn)
	}
	return keys.PaneSendKeys(ctx, pane, "ctrl+c")
}

// stopped are the StopShell calls.
func (f *fakeAgents) stopped() []store.Run {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.stopShells)
}

// reportMark finds the run marker a prompt or a shell line names.
var reportMark = regexp.MustCompile(`<!-- magnum:run=([A-Za-z0-9._-]+) -->`)

// noteMark records the run marker text names, if any, as role's.
func (f *fakeAgents) noteMark(role agents.Role, text string) {
	m := reportMark.FindStringSubmatch(text)
	if m == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.marks == nil {
		f.marks = map[agents.Role]string{}
	}
	f.marks[role] = m[1]
}

// markOf is the run marker role's report starts with ("" = none asked).
func (f *fakeAgents) markOf(role agents.Role) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.marks[role]
}

// Tell records the call (the real one types the text into the run's
// agent within the same run) and runs onTell.
func (f *fakeAgents) Tell(ctx context.Context, run store.Run, text string) error {
	f.mu.Lock()
	f.tells = append(f.tells, submitCall{Run: run, Role: agents.Role(run.Role), Text: text})
	f.order = append(f.order, "tell:"+run.Role)
	hook, err := f.onTell, f.tellErr
	f.mu.Unlock()
	if err != nil || hook == nil {
		return err
	}
	cur, err := f.st.RunByID(ctx, run.ID)
	if err != nil {
		return err
	}
	return hook(f, cur, text)
}

// BackgroundTasks reports background[role] (ok false when absent).
func (f *fakeAgents) BackgroundTasks(ctx context.Context, run store.Run) (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.background[agents.Role(run.Role)]
	return n, ok
}

// EndLeftovers records the call and reports leftovers[role].
func (f *fakeAgents) EndLeftovers(ctx context.Context, run store.Run) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endLeftovers = append(f.endLeftovers, run)
	return f.leftovers[agents.Role(run.Role)], nil
}

// TurnError reports turnErrors[role] (ok false when absent), after
// onTurnError.
func (f *fakeAgents) TurnError(ctx context.Context, run store.Run) (agents.TurnError, bool) {
	f.mu.Lock()
	hook := f.onTurnError
	f.mu.Unlock()
	if hook != nil {
		hook(run)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	te, ok := f.turnErrors[agents.Role(run.Role)]
	return te, ok
}

// TurnEnd reports turnEnds[run.ID] (ok false when absent).
func (f *fakeAgents) TurnEnd(ctx context.Context, s store.Session, run store.Run) (agents.TurnError, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	te, ok := f.turnEnds[run.ID]
	return te, ok
}

// SessionRefusal is the real agents.Manager's read of the session's
// rollouts (none without a Codex home and a session id), or unread's
// error for the session's role.
func (f *fakeAgents) SessionRefusal(s store.Session) (agents.TurnError, bool, error) {
	f.mu.Lock()
	m, unread := f.m, f.unread[agents.Role(s.Role)]
	f.mu.Unlock()
	if unread != nil {
		return agents.TurnError{}, false, unread
	}
	return m.SessionRefusal(s)
}

// switchCall is one SwitchModel the pipeline made.
type switchCall struct {
	Role, Model, Reason string
}

// NoteModelLimit, FallbackModel and FallbackPrompt are the real
// agents.Manager (store and config only).
func (f *fakeAgents) NoteModelLimit(ctx context.Context, s store.Session, h agents.Health) (agents.ModelLimit, error) {
	return f.m.NoteModelLimit(ctx, s, h)
}

func (f *fakeAgents) FallbackModel(ctx context.Context, s store.Session, tried []string) (string, bool) {
	return f.m.FallbackModel(ctx, s, tried)
}

func (f *fakeAgents) FallbackPrompt(d agents.FallbackData) (string, error) {
	return f.m.FallbackPrompt(d)
}

// SwitchModel records the call and the session's model, as the real one
// does after typing the command; switchErr fails it.
func (f *fakeAgents) SwitchModel(ctx context.Context, s store.Session, model, reason string) error {
	f.mu.Lock()
	f.switches = append(f.switches, switchCall{Role: s.Role, Model: model, Reason: reason})
	f.order = append(f.order, "switch:"+s.Role+":"+model)
	err := f.switchErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.st.SetKV(ctx, agents.KVSessionModel(s.ID), model)
}

func (f *fakeAgents) NewRun(ctx context.Context, pr store.PR, role agents.Role, kind string, round int) (store.Run, error) {
	if f.noRun != nil {
		if err := f.noRun(kind); err != nil {
			return store.Run{}, err
		}
	}
	return f.m.NewRun(ctx, pr, role, kind, round)
}

func (f *fakeAgents) Submit(ctx context.Context, run store.Run, text string) error {
	role := agents.Role(run.Role)
	f.noteMark(role, text)
	f.mu.Lock()
	f.submits = append(f.submits, submitCall{Run: run, Role: role, Text: text})
	f.order = append(f.order, "submit:"+run.Role)
	if f.blocked[role] > 0 {
		f.blocked[role]--
		refusal := agents.ErrBlocked
		if f.loginGone[role] {
			refusal = fmt.Errorf("%w: %w", agents.ErrLoginRequired, agents.ErrBlocked)
		}
		f.mu.Unlock()
		if err := f.st.TransitionRun(ctx, run.ID, []string{store.RunPending}, store.RunFailed, func(u *store.RunUpdate) {
			u.Set("error", "herdr agent.prompt: agent_blocked: agent is blocked")
			u.Set("ended_at", f.st.Clock())
		}); err != nil {
			return err
		}
		return fmt.Errorf("agents: prompt %s: %w", run.Role, refusal)
	}
	if f.notReady[role] > 0 {
		f.notReady[role]--
		f.mu.Unlock()
		herr := &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotReady, Message: "agent " + run.Role + " is not an active named agent"}
		if err := f.st.TransitionRun(ctx, run.ID, []string{store.RunPending}, store.RunFailed, func(u *store.RunUpdate) {
			u.Set("error", herr.Error())
			u.Set("ended_at", f.st.Clock())
		}); err != nil {
			return err
		}
		return fmt.Errorf("agents: prompt %s: %w", run.Role, herr)
	}
	var b behavior
	if q := f.behaviors[role]; len(q) > 0 {
		b = q[0]
		if len(q) > 1 {
			f.behaviors[role] = q[1:]
		}
	}
	refuse, hangs := f.refuse[role], f.hangs[role]
	f.mu.Unlock()
	if refuse != nil {
		return refuse
	}
	sess, err := f.st.LiveSessionByPRRole(ctx, run.PRID, run.Role)
	if err != nil {
		return fmt.Errorf("fake submit: %w", agents.ErrNoSession)
	}
	if err := f.st.TransitionRun(ctx, run.ID, []string{store.RunPending}, store.RunWorking, func(u *store.RunUpdate) {
		u.Set("session_id", sess.ID)
		u.Set("prompt_text", text)
		u.Set("submitted_at", f.st.Clock())
		u.Set("working_seen_at", f.st.Clock())
	}); err != nil {
		return err
	}
	if hangs {
		select {
		case <-ctx.Done():
			return nil // the text arrived; the agent works on
		case <-time.After(10 * time.Second):
			return fmt.Errorf("fake submit %s: never cancelled", run.Role)
		}
	}
	if b == nil {
		return nil
	}
	return b(f, run, text)
}

func (f *fakeAgents) RunShell(ctx context.Context, pr store.PR, role config.Role, paneID, line, marker string, timeout time.Duration) (int, error) {
	c := codexCall{Role: agents.Role(role.Name), Pane: paneID, Script: line, Marker: marker, Timeout: timeout, Ctx: ctx}
	f.mu.Lock()
	f.codexCalls = append(f.codexCalls, c)
	f.order = append(f.order, "shell:"+role.Name)
	fn := f.codex
	if g, ok := f.shells[c.Role]; ok {
		fn = g
	}
	status := f.exitStatus[c.Role]
	if !f.unsent[c.Role] {
		if f.launched == nil {
			f.launched = map[string]bool{}
		}
		f.launched[strings.TrimPrefix(marker, "MAGNUM_DONE_")] = true
	}
	f.mu.Unlock()
	f.noteMark(c.Role, line)
	if fn == nil {
		return status, nil
	}
	if err := fn(f, c); err != nil {
		return agents.ShellStatusUnknown, err
	}
	return status, f.teeMark(ctx, line)
}

// teeMark puts the run marker a shell line prints before the command's
// output at the top of the report the command wrote, as the line's tee
// does (a report already starting with a marker is left alone), also for a
// command that ended as its stage was cut.
func (f *fakeAgents) teeMark(ctx context.Context, line string) error {
	m := reportMark.FindStringSubmatch(line)
	if m == nil {
		return nil
	}
	run, err := f.st.RunByID(context.WithoutCancel(ctx), m[1])
	if err != nil {
		return err
	}
	path := store.Deref(run.ReportPath)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || bytes.HasPrefix(b, []byte("<!-- magnum:run=")) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(path, append([]byte(agents.ReportMarker(m[1])+"\n"), b...), 0o600)
}

func (f *fakeAgents) RolePrompt(role config.Role, promptKind string, data any) (string, error) {
	return f.m.RolePrompt(role, promptKind, data)
}

func (f *fakeAgents) ShellLine(ctx context.Context, prID int64, role config.Role, d agents.ShellData) (string, error) {
	return f.m.ShellLine(ctx, prID, role, d)
}

// shellCallsFor returns the RunShell calls of role.
func (f *fakeAgents) shellCallsFor(role agents.Role) []codexCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []codexCall
	for _, c := range f.codexCalls {
		if c.Role == role {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeAgents) ReadRecent(ctx context.Context, s store.Session, lines int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[agents.Role(s.Role)], nil
}

// PreflightRole records the role's agent kind; preflight[kind] (or
// preflight[<role name>]) is its error.
func (f *fakeAgents) PreflightRole(ctx context.Context, role config.Role) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kind := role.AgentKind()
	f.preflights = append(f.preflights, kind)
	if err, ok := f.preflight[role.Name]; ok {
		return err
	}
	return f.preflight[kind]
}

func (f *fakeAgents) submitsFor(role agents.Role) []submitCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []submitCall
	for _, s := range f.submits {
		if s.Role == role {
			out = append(out, s)
		}
	}
	return out
}

// end moves a run to ended, as Observe does after two idle ticks.
func (f *fakeAgents) end(runID string) error {
	return f.st.TransitionRun(context.Background(), runID, []string{store.RunSubmitted, store.RunWorking}, store.RunEnded,
		func(u *store.RunUpdate) { u.Set("ended_at", f.st.Clock()) })
}

// writeReport writes the run's report file and ends the run. Like an
// obedient agent, it starts the report with the run marker its prompt
// asked for (the original prompt's when it continues on a fallback model),
// unless content starts with one.
func writeReport(content string) behavior {
	return func(f *fakeAgents, run store.Run, text string) error {
		report := content
		if id := f.markOf(agents.Role(run.Role)); id != "" && !strings.HasPrefix(report, "<!-- magnum:run=") {
			report = agents.ReportMarker(id) + "\n" + report
		}
		return writeRawReport(report)(f, run, text)
	}
}

// writeRawReport writes content as the run's report file, as it is, and
// ends the run.
func writeRawReport(content string) behavior {
	return func(f *fakeAgents, run store.Run, text string) error {
		path := store.Deref(run.ReportPath)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return err
		}
		return f.end(run.ID)
	}
}

// hang leaves the run working forever.
func hang() behavior { return func(*fakeAgents, store.Run, string) error { return nil } }

// endSilently ends the turn without writing anything.
func endSilently() behavior {
	return func(f *fakeAgents, run store.Run, text string) error { return f.end(run.ID) }
}

// endsOn ends the turn without writing anything, on te as the session's own
// record tells it.
func endsOn(te agents.TurnError) behavior {
	return func(f *fakeAgents, run store.Run, text string) error {
		f.mu.Lock()
		if f.turnEnds == nil {
			f.turnEnds = map[string]agents.TurnError{}
		}
		f.turnEnds[run.ID] = te
		f.mu.Unlock()
		return f.end(run.ID)
	}
}

var runIDLine = regexp.MustCompile(`run_id:? (r-[A-Za-z0-9._-]+)`)

// markerRunID is the run id the judge prompt asks the review to carry.
func markerRunID(t *testing.T, text string) string {
	t.Helper()
	m := runIDLine.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no run_id in prompt:\n%s", text)
	}
	return m[1]
}

// judgePost scripts the judge: post a review (GraphQL and REST views), write
// codex-judge.json, and optionally end the turn.
type judgePost struct {
	gh          *fakeGitHub
	reviewID    int64
	state       string // GraphQL state
	event       string // codex-judge.json event
	graphLogin  string
	graphType   string
	restLogin   string
	restType    string
	commit      string // "" = target
	noMarker    bool
	findings    map[string]int
	status      string // codex-judge.json status; "" = no file
	keepWorking bool
	body        string         // review body text before the marker ("" = a one-line verdict)
	after       string         // review body text after the marker (an old judge-written footer, with what precedes it)
	extra       map[string]any // more codex-judge.json fields
}

func (p judgePost) behavior(t *testing.T) behavior {
	return func(f *fakeAgents, run store.Run, text string) error {
		id := markerRunID(t, text)
		commit := p.commit
		if commit == "" {
			commit = target
		}
		if p.gh != nil {
			body := cmp.Or(p.body, "**Verdict** findings") + "\n"
			if !p.noMarker {
				body += fmt.Sprintf("<!-- magnum:run=%s head=%s -->", id, commit[:7])
			}
			body += p.after
			p.gh.add(github.Review{DatabaseID: p.reviewID, State: p.state, Body: body,
				URL:         fmt.Sprintf("https://github.com/talkable/talkable/pull/11920#pullrequestreview-%d", p.reviewID),
				SubmittedAt: f.st.Clock(), CommitOid: commit, AuthorLogin: p.graphLogin, AuthorType: p.graphType},
				github.RESTReview{ID: p.reviewID, UserLogin: p.restLogin, UserType: p.restType, State: p.state, Body: body,
					SubmittedAt: f.st.Clock(), CommitID: commit, HTMLURL: fmt.Sprintf("https://github.com/talkable/talkable/pull/11920#pullrequestreview-%d", p.reviewID)})
		}
		if p.status != "" {
			findings := p.findings
			if findings == nil {
				findings = map[string]int{}
			}
			result := map[string]any{
				"status": p.status, "run_id": id, "review_id": p.reviewID, "event": p.event,
				"review_url": "https://example.test/r", "findings": findings,
			}
			maps.Copy(result, p.extra)
			if err := writeJudgeJSON(store.Deref(run.ReportPath), result); err != nil {
				return err
			}
		}
		if p.keepWorking {
			return nil
		}
		return f.end(run.ID)
	}
}

func writeJudgeJSON(path string, v map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("{")
	first := true
	for k, val := range v {
		if !first {
			b.WriteString(",")
		}
		first = false
		switch x := val.(type) {
		case string:
			fmt.Fprintf(&b, "%q:%q", k, x)
		case int64:
			fmt.Fprintf(&b, "%q:%d", k, x)
		case map[string]int:
			fmt.Fprintf(&b, "%q:{", k)
			i := 0
			for fk, fv := range x {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, "%q:%d", fk, fv)
				i++
			}
			b.WriteString("}")
		default:
			raw, err := json.Marshal(x)
			if err != nil {
				return fmt.Errorf("writeJudgeJSON: %T: %w", val, err)
			}
			fmt.Fprintf(&b, "%q:%s", k, raw)
		}
	}
	b.WriteString("}")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// fakeGitHub implements GitHub over in-memory reviews.
type fakeGitHub struct {
	mu          sync.Mutex
	reviews     []github.Review
	rest        map[int64]github.RESTReview
	markerCalls []string
	restCalls   []int64
	dismissed   []dismissCall
	dismissErr  error
	updates     []updateCall // UpdateReviewBody calls
	deleted     []int64      // DeletePendingReview calls
	comments    map[int64][]github.ReviewComment
	updateErr   error
	listErr     error
	failLists   int // the next n ReviewsWithMarker calls fail transiently
	// onUpdate runs at the start of UpdateReviewBody (the footer edit), as
	// something ending the round then would. UpdateReviewBody and
	// DismissReview fail on an ended context, as a gh call killed with it.
	onUpdate func()
}

type dismissCall struct {
	ID      int64
	Message string
}

type updateCall struct {
	ID   int64
	Body string
}

func newFakeGitHub() *fakeGitHub { return &fakeGitHub{rest: map[int64]github.RESTReview{}} }

func (g *fakeGitHub) add(r github.Review, rest github.RESTReview) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reviews = append(g.reviews, r)
	g.rest[r.DatabaseID] = rest
}

func (g *fakeGitHub) ReviewsWithMarker(ctx context.Context, owner, repo string, number int, marker string) ([]github.Review, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.markerCalls = append(g.markerCalls, marker)
	if g.listErr != nil {
		return nil, g.listErr
	}
	if g.failLists > 0 {
		g.failLists--
		return nil, fmt.Errorf("gh api graphql: exit status 1: connection reset")
	}
	var out []github.Review
	for _, r := range g.reviews {
		if marker == "" || strings.Contains(r.Body, marker) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (g *fakeGitHub) ReviewREST(ctx context.Context, owner, repo string, number int, id int64) (github.RESTReview, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.restCalls = append(g.restCalls, id)
	r, ok := g.rest[id]
	if !ok {
		return github.RESTReview{}, fmt.Errorf("review %d: %w", id, github.ErrNotFound)
	}
	return r, nil
}

func (g *fakeGitHub) DismissReview(ctx context.Context, owner, repo string, number int, reviewID int64, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dismissed = append(g.dismissed, dismissCall{reviewID, message})
	return g.dismissErr
}

// UpdateReviewBody records the call and, unless updateErr is set, replaces
// the review's body in both views.
func (g *fakeGitHub) UpdateReviewBody(ctx context.Context, owner, repo string, number int, reviewID int64, body string) error {
	g.mu.Lock()
	hook := g.onUpdate
	g.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.updates = append(g.updates, updateCall{reviewID, body})
	if g.updateErr != nil {
		return g.updateErr
	}
	for i := range g.reviews {
		if g.reviews[i].DatabaseID == reviewID {
			g.reviews[i].Body = body
		}
	}
	if r, ok := g.rest[reviewID]; ok {
		r.Body = body
		g.rest[reviewID] = r
	}
	return nil
}

func (g *fakeGitHub) calls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.markerCalls) + len(g.restCalls) + len(g.dismissed)
}

// fakeIdentity implements identity.Source.
type fakeIdentity struct {
	name, login, kind string
	env               map[string]string
	envErr            error
}

func (i fakeIdentity) Name() string  { return i.name }
func (i fakeIdentity) Login() string { return i.login }
func (i fakeIdentity) Kind() string  { return i.kind }
func (i fakeIdentity) Env(context.Context) (map[string]string, error) {
	return i.env, i.envErr
}
func (i fakeIdentity) Check(context.Context) (identity.Report, error) {
	return identity.Report{Pass: true}, nil
}

// fakeGit implements Git.
type fakeGit struct {
	mu       sync.Mutex
	head     string
	switches []string
	status   gitx.Status
	// ancestors are the commits MergeBase reports as ancestors of any
	// other; every other pair has no merge base.
	ancestors map[string]bool
	// modified is what ModifiedPaths answers (the PR's files on its base),
	// logs each path's commits, newest first, which FileLog cuts to n, and
	// logErr fails every FileLog. diffs ("<base>...<head>") and logged
	// ("<rev> <n> <path>") record the calls.
	modified []string
	logs     map[string][]gitx.Commit
	logErr   error
	diffs    []string
	logged   []string
	// logHangs makes FileLog wait for its context, as a git log walking a
	// big repository's whole history does (at most 10 seconds).
	logHangs bool
	// logPanics makes FileLog panic, as a bug on one file's log would.
	logPanics bool
	// afterBase are the commits of logs on the base after the PR's merge
	// base: a log at any revision but origin/* leaves them out.
	afterBase map[string]bool
	// added are the files the PR adds: ChangedPaths answers them with
	// modified, sorted. mentions is what the base's pages name, by word
	// (Mentions answers the words it is asked for), and grepErr fails every
	// Mentions; grepHangs makes it wait for its context (at most 10
	// seconds). changes ("<base>...<head>") and greps ("<rev> <pathspec>
	// <word>,<word>...") record the calls.
	added     []string
	mentions  map[string]map[string]int
	grepErr   error
	grepHangs bool
	changes   []string
	greps     []string
	// The pre-pass's (prepass.go): diff is the PR's diff file by file,
	// which DiffLines answers less the paths it skips, and DiffStat counts
	// (stats, when set, answers instead); tree is the head's files with
	// their text, which WordUses searches for a whole word, DirFiles lists
	// and FileAt reads. diffErr fails DiffLines, diffHangs makes it wait for
	// its context (at most 10 seconds). prepassCalls records the calls
	// ("stat <base>...<head>", "lines <base>...<head> <skip>,...", "uses
	// <rev> <word>", "dirs <rev> <dir>,...", "file <rev> <path>").
	diff         []gitx.FileLines
	stats        []gitx.FileStat
	tree         map[string]string
	diffErr      error
	diffHangs    bool
	prepassCalls []string
	// graph maps each commit the checkout has, besides head, to its
	// parents (the related step's stacks, related.go): RevParse resolves
	// them, IsAncestor walks it and fails for a commit it lacks, as git
	// does. ancestry records the IsAncestor calls ("<ancestor> <rev>").
	graph    map[string][]string
	ancestry []string
	// commitTimes are the committer times CommitTime answers, by commit;
	// a commit without one fails, as git fails for a commit it lacks.
	// timesAsked records the calls ("<dir> <rev>").
	commitTimes map[string]time.Time
	timesAsked  []string
}

// IsAncestor answers as git merge-base --is-ancestor on graph.
func (g *fakeGit) IsAncestor(ctx context.Context, dir, ancestor, rev string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ancestry = append(g.ancestry, ancestor+" "+rev)
	for _, c := range []string{ancestor, rev} {
		if _, ok := g.graph[c]; !ok {
			return false, fmt.Errorf("fake merge-base --is-ancestor: not a valid commit name %s", c)
		}
	}
	seen := map[string]bool{}
	for todo := []string{rev}; len(todo) > 0; {
		c := todo[0]
		todo = todo[1:]
		if c == ancestor {
			return true, nil
		}
		if !seen[c] {
			seen[c] = true
			todo = append(todo, g.graph[c]...)
		}
	}
	return false, nil
}

func (g *fakeGit) DiffStat(ctx context.Context, dir, base, head string) ([]gitx.FileStat, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prepassCalls = append(g.prepassCalls, "stat "+base+"..."+head)
	if g.stats != nil {
		return slices.Clone(g.stats), nil
	}
	var out []gitx.FileStat
	for _, f := range g.diff {
		out = append(out, gitx.FileStat{Path: f.Path, Added: len(f.Added), Removed: len(f.Removed)})
	}
	return out, nil
}

func (g *fakeGit) DiffLines(ctx context.Context, dir, base, head string, skip ...string) ([]gitx.FileLines, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prepassCalls = append(g.prepassCalls, "lines "+base+"..."+head+" "+strings.Join(skip, ","))
	if g.diffErr != nil {
		return nil, g.diffErr
	}
	if g.diffHangs {
		g.mu.Unlock()
		defer g.mu.Lock()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("fake diff %s...%s: %w", base, head, ctx.Err())
		case <-time.After(10 * time.Second):
			return nil, errors.New("fake diff: never cancelled")
		}
	}
	return slices.DeleteFunc(slices.Clone(g.diff), func(f gitx.FileLines) bool { return slices.Contains(skip, f.Path) }), nil
}

// WordUses answers as git grep -w on the head's tree: the files of tree,
// by path, whose text names word as a whole word, each with its first such
// line.
func (g *fakeGit) WordUses(ctx context.Context, dir, rev, word string) ([]gitx.Use, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prepassCalls = append(g.prepassCalls, "uses "+rev+" "+word)
	whole := regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(word) + `($|[^A-Za-z0-9_])`)
	var out []gitx.Use
	for _, p := range slices.Sorted(maps.Keys(g.tree)) {
		for i, line := range strings.Split(g.tree[p], "\n") {
			if whole.MatchString(line) {
				out = append(out, gitx.Use{Path: p, Line: i + 1})
				break
			}
		}
	}
	return out, nil
}

// DirFiles answers as git ls-tree: the files of tree directly in dirs.
func (g *fakeGit) DirFiles(ctx context.Context, dir, rev string, dirs ...string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prepassCalls = append(g.prepassCalls, "dirs "+rev+" "+strings.Join(dirs, ","))
	var out []string
	for _, p := range slices.Sorted(maps.Keys(g.tree)) {
		if slices.Contains(dirs, path.Dir(p)) {
			out = append(out, p)
		}
	}
	return out, nil
}

// FileAt answers as git cat-file blob <rev>:<path>: the file of tree, an
// error for a path tree lacks.
func (g *fakeGit) FileAt(ctx context.Context, dir, rev, file string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prepassCalls = append(g.prepassCalls, "file "+rev+" "+file)
	text, ok := g.tree[file]
	if !ok {
		return "", fmt.Errorf("fake cat-file: %s:%s does not exist", rev, file)
	}
	return text, nil
}

// prepassCallsMade returns the recorded pre-pass calls, the WordUses and
// FileAt ones (which run in parallel) sorted after the others.
func (g *fakeGit) prepassCallsMade() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	parallel := func(c string) bool { return strings.HasPrefix(c, "uses ") || strings.HasPrefix(c, "file ") }
	par := slices.DeleteFunc(slices.Clone(g.prepassCalls), func(c string) bool { return !parallel(c) })
	rest := slices.DeleteFunc(slices.Clone(g.prepassCalls), parallel)
	return append(rest, slices.Sorted(slices.Values(par))...)
}

func (g *fakeGit) ChangedPaths(ctx context.Context, dir, base, head string, pathspecs ...string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.changes = append(g.changes, base+"..."+head)
	return slices.Sorted(slices.Values(append(slices.Clone(g.modified), g.added...))), nil
}

func (g *fakeGit) Mentions(ctx context.Context, dir, rev string, words []string, pathspecs ...string) (map[string]map[string]int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.greps = append(g.greps, rev+" "+strings.Join(pathspecs, " ")+" "+strings.Join(words, ","))
	if g.grepErr != nil {
		return nil, g.grepErr
	}
	if g.grepHangs {
		g.mu.Unlock()
		defer g.mu.Lock()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("fake grep %s: %w", rev, ctx.Err())
		case <-time.After(10 * time.Second):
			return nil, errors.New("fake grep: never cancelled")
		}
	}
	var out map[string]map[string]int
	for _, w := range words {
		if pages := g.mentions[w]; len(pages) > 0 {
			if out == nil {
				out = map[string]map[string]int{}
			}
			out[w] = maps.Clone(pages)
		}
	}
	return out, nil
}

// docsCalls returns the recorded ChangedPaths and Mentions calls.
func (g *fakeGit) docsCalls() (changes, greps []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.changes), slices.Clone(g.greps)
}

func (g *fakeGit) ModifiedPaths(ctx context.Context, dir, base, head string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.diffs = append(g.diffs, base+"..."+head)
	return slices.Clone(g.modified), nil
}

func (g *fakeGit) FileLog(ctx context.Context, dir, rev, path string, n int) ([]gitx.Commit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.logged = append(g.logged, fmt.Sprintf("%s %d %s", rev, n, path))
	if g.logErr != nil {
		return nil, g.logErr
	}
	if g.logPanics {
		g.mu.Unlock()
		defer g.mu.Lock()
		panic("fake log: index out of range")
	}
	if g.logHangs {
		g.mu.Unlock()
		defer g.mu.Lock()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("fake log %s: %w", rev, ctx.Err())
		case <-time.After(10 * time.Second):
			return nil, errors.New("fake log: never cancelled")
		}
	}
	cs := g.logs[path]
	if !strings.HasPrefix(rev, "origin/") {
		cs = slices.DeleteFunc(slices.Clone(cs), func(c gitx.Commit) bool { return g.afterBase[c.SHA] })
	}
	return slices.Clone(cs[:min(n, len(cs))]), nil
}

// gitCalls returns the recorded ModifiedPaths and FileLog calls, the latter
// sorted (FileLog runs in parallel).
func (g *fakeGit) gitCalls() (diffs, logged []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.diffs), slices.Sorted(slices.Values(g.logged))
}

func (g *fakeGit) MergeBase(ctx context.Context, dir, a, b string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if a == b || g.ancestors[a] {
		return a, nil
	}
	return "", fmt.Errorf("fake merge-base %s %s: %w", a, b, gitx.ErrNoSuchRef)
}

func (g *fakeGit) RevParse(ctx context.Context, dir, ref string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ref == "HEAD" {
		return g.head, nil
	}
	if _, ok := g.graph[ref]; ok {
		return ref, nil
	}
	return "", fmt.Errorf("fake rev-parse %s: %w", ref, gitx.ErrNoSuchRef)
}

// CommitTime answers as git show -s --format=%ct from commitTimes.
func (g *fakeGit) CommitTime(ctx context.Context, dir, rev string) (time.Time, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.timesAsked = append(g.timesAsked, dir+" "+rev)
	if at, ok := g.commitTimes[rev]; ok {
		return at, nil
	}
	return time.Time{}, fmt.Errorf("fake show %s: %w", rev, gitx.ErrNoSuchRef)
}

func (g *fakeGit) SwitchDetach(ctx context.Context, dir, ref string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.switches = append(g.switches, ref)
	g.head = ref
	return nil
}

func (g *fakeGit) Status(ctx context.Context, dir string) (gitx.Status, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.status, nil
}

// fakeKeys implements Keys.
type fakeKeys struct {
	mu    sync.Mutex
	sends []string    // "agent:<target>:<keys>" / "pane:<id>:<keys>"
	at    []time.Time // the clock at each of sends
	clock *storetest.Clock
	// onAgent runs after every AgentSendKeys (e.g. the agent goes idle).
	onAgent func(target string, keys []string)
	// onPane runs after every PaneSendKeys (e.g. ctrl+c ends a command).
	onPane func(paneID string, keys []string)
	// commands is how many more ctrl+c the command running in a shell pane
	// takes to stop (absent or 0: the pane is an idle shell); WaitIdleShell
	// waits its whole timeout on the clock for a pane whose command runs.
	commands map[string]int
	waits    []string // the pane of each WaitIdleShell
	// waitErr fails a pane's WaitIdleShell, sendErr its PaneSendKeys, with
	// an error that is no timeout; gone marks the panes PaneGet finds gone.
	waitErr map[string]error
	sendErr map[string]error
	gone    map[string]bool
	// onWait, when set, answers the n-th WaitIdleShell (from 1) in place of
	// the fake when it returns an error, with the call's context.
	onWait func(ctx context.Context, paneID string, n int) error
}

// PaneGet finds every pane but the gone ones.
func (k *fakeKeys) PaneGet(ctx context.Context, paneID string) (herdr.Pane, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gone[paneID] {
		return herdr.Pane{}, &herdr.Error{Method: "pane.get", Code: herdr.CodePaneNotFound, Message: paneID}
	}
	return herdr.Pane{ID: paneID}, nil
}

func (k *fakeKeys) AgentSendKeys(ctx context.Context, target string, keys ...string) error {
	k.mu.Lock()
	k.sends = append(k.sends, "agent:"+target+":"+strings.Join(keys, ","))
	k.at = append(k.at, k.clock.Now())
	hook := k.onAgent
	k.mu.Unlock()
	if hook != nil {
		hook(target, keys)
	}
	return nil
}

func (k *fakeKeys) PaneSendKeys(ctx context.Context, paneID string, keys ...string) error {
	k.mu.Lock()
	if err := k.sendErr[paneID]; err != nil {
		k.mu.Unlock()
		return err
	}
	k.sends = append(k.sends, "pane:"+paneID+":"+strings.Join(keys, ","))
	k.at = append(k.at, k.clock.Now())
	if k.commands[paneID] > 0 && slices.Contains(keys, "ctrl+c") {
		k.commands[paneID]--
	}
	hook := k.onPane
	k.mu.Unlock()
	if hook != nil {
		hook(paneID, keys)
	}
	return nil
}

// WaitIdleShell answers at once for an idle shell; for a pane whose command
// runs it waits timeout on the clock and returns herdr's timeout.
func (k *fakeKeys) WaitIdleShell(ctx context.Context, paneID string, timeout time.Duration) (herdr.ProcessInfo, error) {
	k.mu.Lock()
	k.waits = append(k.waits, paneID)
	n, hook := len(k.waits), k.onWait
	k.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, paneID, n); err != nil {
			return herdr.ProcessInfo{}, err
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.waitErr[paneID]; err != nil {
		return herdr.ProcessInfo{}, err
	}
	if k.commands[paneID] == 0 {
		return herdr.ProcessInfo{PaneID: paneID}, nil
	}
	k.clock.Add(timeout)
	return herdr.ProcessInfo{PaneID: paneID, Foreground: []herdr.Process{{Name: "codex"}}},
		fmt.Errorf("herdr pane %s: not an idle shell after %s: %w", paneID, timeout, herdr.ErrTimeout)
}

// run starts a command in a shell pane that stops at the presses-th ctrl+c.
func (k *fakeKeys) run(paneID string, presses int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.commands == nil {
		k.commands = map[string]int{}
	}
	k.commands[paneID] = presses
}

// busy reports whether a command still runs in a shell pane.
func (k *fakeKeys) busy(paneID string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.commands[paneID] > 0
}

// logSink collects Runner.Logger lines; recs keeps each with its level and
// attributes (execx.AttrLogger).
type logSink struct {
	mu    sync.Mutex
	lines []string
	recs  []logRec
}

type logRec struct {
	level slog.Level
	line  string
	attrs map[string]string
}

func (l *logSink) Printf(format string, args ...any) { l.Logf(slog.LevelInfo, format, args...) }

func (l *logSink) Logf(level slog.Level, format string, args ...any) {
	l.LogAttrs(level, fmt.Sprintf(format, args...))
}

func (l *logSink) LogAttrs(level slog.Level, msg string, attrs ...slog.Attr) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, msg)
	rec := logRec{level: level, line: msg, attrs: map[string]string{}}
	for _, a := range attrs {
		rec.attrs[a.Key] = a.Value.String()
	}
	l.recs = append(l.recs, rec)
}

// record is the first record whose kind attribute is kind.
func (l *logSink) record(kind string) (logRec, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs {
		if r.attrs["kind"] == kind {
			return r, true
		}
	}
	return logRec{}, false
}

// env is everything a round test needs.
type env struct {
	t      *testing.T
	ctx    context.Context
	st     *store.Store
	clock  *storetest.Clock // shared by the store and the runner; Sleep advances it
	cfg    *config.Config
	layout paths.Layout
	repo   store.Repo
	pr     store.PR
	ag     *fakeAgents
	gh     *fakeGitHub
	git    *fakeGit
	exec   *execx.Fake
	keys   *fakeKeys
	log    *logSink
	r      *Runner
	sess   map[agents.Role]store.Session
}

// newEnv builds a round on fakes with a registry of its own, and runs t in
// parallel with the other tests (storetest.Parallel; storetest.Serial before
// it keeps a test serial).
func newEnv(t *testing.T) *env {
	t.Helper()
	storetest.Parallel(t)
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "state", "magnum.db"))
	clk := storetest.NewClock(t0)
	st.Clock = clk.Now

	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_1", Owner: "talkable", Name: "talkable", WatchOwner: "talkable",
		DefaultBranch: "master", Mode: store.RepoModePool})
	if err != nil {
		t.Fatalf("UpsertRepo: %v", err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_11920", Number: 11920,
		URL: "https://github.com/talkable/talkable/pull/11920", HeadSHA: target, AuthorLogin: new("someone"),
		Title: new("Ignored title"), GHState: store.GHOpen, InitialState: store.PRReviewing, Identity: "talkable-app"})
	if err != nil {
		t.Fatalf("UpsertPRFromGitHub: %v", err)
	}

	cfg := config.Defaults()
	cfg.Identities = []config.Identity{
		{Name: "talkable-app", Kind: "app", Login: "talkable[bot]", NoFindingsEvent: "COMMENT", BlockingEvent: "REQUEST_CHANGES"},
		{Name: "zhuravel", Kind: "gh", Login: "zhuravel", NoFindingsEvent: "APPROVE"},
	}
	layout := paths.Layout{Home: t.TempDir()}
	cfg.Layout = layout
	for i := range cfg.Roles {
		switch r := &cfg.Roles[i]; {
		case r.Judge:
			r.Skill = "/repo/skills/magnum-review/SKILL.md"
		case r.Name == config.RoleClaudeSimplify:
			// As [claude] simplify = "never": only on request (Requested
			// "simplify"), so most scenarios run the two reviewers only.
			r.Runs = config.RunsManual
		}
	}

	e := &env{t: t, ctx: ctx, st: st, clock: clk, cfg: cfg, layout: layout, repo: repo, pr: up.PR,
		gh: newFakeGitHub(), git: &fakeGit{head: target}, exec: &execx.Fake{}, keys: &fakeKeys{clock: clk}, log: &logSink{},
		sess: map[agents.Role]store.Session{}}
	e.ag = &fakeAgents{t: t, st: st, behaviors: map[agents.Role][]behavior{}, reads: map[agents.Role]string{},
		preflight: map[string]error{}, refuse: map[agents.Role]error{}, blocked: map[agents.Role]int{}, notReady: map[agents.Role]int{},
		exitStatus: map[agents.Role]int{},
		m:          agents.New(agents.Deps{Store: st, Refusals: agents.RegistryReader(st), Config: cfg, Layout: layout, Clock: clk.Now})}
	e.ag.keys = e.keys

	for _, role := range cfg.Roles {
		e.addSession(role)
	}

	e.r = &Runner{
		Agents: e.ag, GitHub: e.gh, Git: e.git, Exec: e.exec, Keys: e.keys, Store: st,
		Identity:  fakeIdentity{name: "talkable-app", login: "talkable[bot]", kind: "app", env: map[string]string{"GH_CONFIG_DIR": "/state/gh/talkable-app", "GH_TOKEN": ""}},
		SelfLogin: "zhuravel",
		Config:    cfg, Layout: layout, Clock: clk.Now, Logger: e.log,
		Sleep: func(ctx context.Context, d time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			clk.Add(d)
			return nil
		},
	}
	// Default reviewer behavior: write a report and finish.
	e.ag.behaviors[agents.RoleClaude] = []behavior{writeReport("## P2 something\n")}
	e.ag.codex = func(f *fakeAgents, c codexCall) error {
		return os.WriteFile(filepath.Join(e.reportDir(), "codex-review.md"), []byte("[P2] codex finding\n"), 0o600)
	}
	return e
}

// addSession creates a live session for role in the next pane (p1, p2, ...):
// an agent session, or a shell pane (agent_kind "shell") for a shell role.
func (e *env) addSession(role config.Role) store.Session {
	e.t.Helper()
	r := agents.Role(role.Name)
	s := store.Session{PRID: e.pr.ID, Role: role.Name, AgentName: new(agents.AgentName("talkable/talkable", 11920, r)),
		AgentKind: new(role.AgentKind()), HerdrWorkspaceID: new("w1"), HerdrPaneID: new(fmt.Sprintf("p%d", len(e.sess)+1)),
		Cwd: new(slotPath), State: store.SessionLive, StartedAt: t0.Add(-time.Hour)}
	if role.IsShell() {
		s.AgentName, s.AgentKind = nil, new(agents.KindShell)
	}
	s, err := e.st.CreateSession(e.ctx, s)
	if err != nil {
		e.t.Fatalf("CreateSession %s: %v", role.Name, err)
	}
	e.sess[r] = s
	return s
}

func (e *env) reportDir() string {
	return e.layout.ReviewDir("talkable", "talkable", 11920, target)
}

func (e *env) input(kind string) RoundInput {
	return RoundInput{PR: e.pr, Repo: e.repo, SlotPath: slotPath, Round: 1, Kind: kind, TargetSHA: target,
		BaseRef: "master", BaseSHA: "base000111222333444555666777888999aaabbb"}
}

// judgePosts is the standard successful judge: App review, REQUEST_CHANGES.
func (e *env) judgePosts(id int64, state, event string) judgePost {
	return judgePost{gh: e.gh, reviewID: id, state: state, event: event, graphLogin: "talkable", graphType: "Bot",
		restLogin: "talkable[bot]", restType: "Bot", status: "posted", findings: map[string]int{"P2": 2}}
}

func (e *env) runs() []store.Run {
	e.t.Helper()
	rs, err := e.st.RunsByPR(e.ctx, e.pr.ID)
	if err != nil {
		e.t.Fatalf("RunsByPR: %v", err)
	}
	return rs
}

// runOf returns the single run of role and kind.
func (e *env) runOf(role agents.Role, kind string) store.Run {
	e.t.Helper()
	var found []store.Run
	for _, r := range e.runs() {
		if r.Role == string(role) && r.Kind == kind {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		e.t.Fatalf("runs of %s/%s: got %d, want 1: %+v", role, kind, len(found), found)
	}
	return found[0]
}

func (e *env) events() []store.Event {
	e.t.Helper()
	evs, err := e.st.EventsBySubject(e.ctx, "pr:talkable/talkable#11920", 0)
	if err != nil {
		e.t.Fatalf("EventsBySubject: %v", err)
	}
	return evs
}

func mustContain(t *testing.T, what, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("%s does not contain %q:\n%s", what, sub, s)
		}
	}
}

func errorsIs(err, target error) bool { return errors.Is(err, target) }

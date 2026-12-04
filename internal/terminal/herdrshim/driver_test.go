package herdrshim_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The traits of the backends the driver runs on: Rex's (status times that
// move on every report, no turns), herdr-core's (status times that move on a
// change, turns, a Send only into a program at rest) and herdr's (neither).
var (
	rexTraits   = terminal.Traits{Splits: true, IDsSurviveRestart: true, StatusTimes: true}
	hcTraits    = terminal.Traits{IDsSurviveRestart: true, ProgramsSurviveRestart: true, StatusTimes: true, Turns: true, SendsOnlyAtRest: true}
	herdrTraits = terminal.Traits{Splits: true}
)

// newRigWith is newRig over a fake of traits tr.
func newRigWith(t *testing.T, tr terminal.Traits) *rig {
	t.Helper()
	f := terminaltest.NewFake(terminal.Endpoint{Backend: "rex", Name: "reviews", Socket: "/tmp/rex-test.sock"}, tr)
	c := newClock()
	return &rig{t: t, ctx: t.Context(), fake: f, clock: c, shim: herdrshim.New(f, herdrshim.Options{Programs: programs, Clock: c})}
}

// eachTraits runs check on a rig of each backend's traits, in a subtest of
// its own (the rig's t).
func eachTraits(t *testing.T, check func(r *rig)) {
	t.Helper()
	for name, tr := range map[string]terminal.Traits{"rex": rexTraits, "herdr-core": hcTraits, "herdr": herdrTraits} {
		t.Run(name, func(t *testing.T) { check(newRigWith(t, tr)) })
	}
}

// program is an agent the fake runs, scripted by the input it gets: a line
// Run types that starts with its kind puts it in the pane's foreground,
// printing screen and reporting started ("" reports nothing); a paste has it
// report each of onPaste in turn. With probes, the pane's shell answers the
// driver's probe line: it prints the line's sum and then its prompt.
type program struct {
	kind    string
	screen  string
	started terminal.Status
	onPaste []terminal.Status
	probes  bool
}

var probeLine = regexp.MustCompile(`^run: echo (magnum-ready-)\$\(\((\d+)\+1\)\)$`)

// script makes p the program of every pane of r's fake.
func (r *rig) script(p program) {
	r.fake.OnInput(func(pane string, typed []string) {
		for _, in := range typed {
			switch m := probeLine.FindStringSubmatch(in); {
			case m != nil && p.probes:
				n, _ := strconv.Atoi(m[2])
				r.fake.Print(pane, "% "+strings.TrimPrefix(in, "run:")+"\n"+m[1]+strconv.Itoa(n+1)+"\n% ")
			case in == "run:"+p.kind || strings.HasPrefix(in, "run:"+p.kind+" "):
				r.fake.SetForeground(pane, terminal.Proc{PID: 4242, Name: p.kind, Argv: []string{p.kind}})
				if p.screen != "" {
					r.fake.Print(pane, p.screen)
				}
				if p.started != "" {
					r.fake.SetStatus(pane, p.kind, p.started)
				}
			case strings.HasPrefix(in, "paste:"):
				for _, st := range p.onPaste {
					r.fake.SetStatus(pane, p.kind, st)
				}
			}
		}
	})
}

// slept is how long the rig's clock moved.
func (r *rig) slept() time.Duration { return r.clock.Now().Sub(t0) }

// sends counts the Send calls the fake got.
func (r *rig) sends() int {
	return len(slices.DeleteFunc(r.fake.Calls(), func(c terminaltest.Call) bool { return c.Method != "Send" }))
}

// AgentStart types the kind as a command word and each arg in single quotes
// (a quote in an arg closed, escaped and reopened, so nothing in it expands)
// into a proven idle shell, once, through Run; it answers once the kind runs
// in the foreground and reports a status newer than the launch that is at
// rest, with the agent under the name and kind it was given.
func TestAgentStartTypesTheKindAndItsQuotedArgsIntoAnIdleShell(t *testing.T) {
	r := newRigWith(t, rexTraits)
	g, ids := r.open("talkable-5", 1)
	r.script(program{kind: "codex", started: terminal.StatusIdle})
	args := []string{"-c", `model="gpt's"`, "--search", "$HOME `id` !1 *"}
	got, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[0], Timeout: time.Minute, Args: args})
	if err != nil {
		t.Fatal(err)
	}
	line := `codex '-c' 'model="gpt'\''s"' '--search' '$HOME ` + "`id`" + ` !1 *'`
	if typed := r.fake.Typed(ids[0]); !slices.Equal(typed, []string{"run:" + line}) {
		t.Fatalf("typed %q, want the launch line once: %q", typed, line)
	}
	a := got.Agent
	if a.Name != "mg-5-judge" || a.Agent != "codex" || a.PaneID != ids[0] || a.WorkspaceID != g || a.TabID != g || a.AgentStatus != herdr.StatusIdle {
		t.Fatalf("started %+v, want mg-5-judge of kind codex in %s, idle", a, ids[0])
	}
	if want := append([]string{"codex"}, args...); !slices.Equal(got.Argv, want) {
		t.Fatalf("Argv %q, want %q", got.Argv, want)
	}
	if calls := methods(r.fake.Calls()); !slices.Equal(calls[:4], []string{"Open", "Process", "Get", "Run"}) {
		t.Fatalf("calls %q, want the idle shell proven (Process) and its status read (Get) before the Run", calls)
	}
}

// A pane that is no idle shell gets nothing typed: agent_pane_busy, which
// the caller retries; a pane that is not there is pane_not_found.
func TestAgentStartTypesNothingIntoAPaneThatIsNoIdleShell(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 1)
	r.fake.SetForeground(ids[0], terminal.Proc{PID: 77, Name: "less", Argv: []string{"less"}})
	_, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[0]})
	if !herdr.IsCode(err, "agent_pane_busy") {
		t.Fatalf("AgentStart in a pane that runs less = %v, want agent_pane_busy", err)
	}
	if _, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: "p9"}); !herdr.IsCode(err, herdr.CodePaneNotFound) {
		t.Fatalf("AgentStart in no pane = %v, want pane_not_found", err)
	}
	if typed := r.fake.Typed(ids[0]); len(typed) > 0 {
		t.Fatalf("typed %q into a busy pane", typed)
	}
}

// A kind that is no command word, or an arg the line cannot carry (a line
// break, a control character), is refused before any call: invalid_request.
func TestAgentStartRefusesALaunchTheShellCannotTakeWhole(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 1)
	n := len(r.fake.Calls())
	for _, o := range []herdr.AgentStartOptions{
		{Kind: "codex; rm -rf ~", PaneID: ids[0]},
		{Kind: "", PaneID: ids[0]},
		{Kind: "codex", PaneID: ids[0], Args: []string{"-c", "a\nb"}},
		{Kind: "codex", PaneID: ids[0], Args: []string{"a\x1b[201~b"}},
	} {
		if _, err := r.shim.AgentStart(r.ctx, o); !herdr.IsCode(err, herdr.CodeInvalidRequest) {
			t.Errorf("AgentStart(%+v) = %v, want invalid_request", o, err)
		}
	}
	if calls := r.callsSince(n); len(calls) > 0 {
		t.Fatalf("refused launches made the calls %+v", calls)
	}
}

// A status the pane kept from a program before the launch (Rex keeps the
// last record) proves nothing: the start waits for a newer one, or for the
// screen to stand still StillFor (2 s), and an agent that reports nothing
// comes back with its status unknown.
func TestAgentStartWaitsForAStatusNewerThanTheLaunchOrAStillScreen(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 1)
	r.fake.SetForeground(ids[0], terminal.Proc{PID: 70, Name: "claude"})
	r.fake.SetStatus(ids[0], "claude", terminal.StatusIdle)
	r.fake.SetForeground(ids[0]) // it ended; the record stays
	r.script(program{kind: "claude", screen: "Claude Code\n> "})
	got, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-review", Kind: "claude", PaneID: ids[0], Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent.AgentStatus != herdr.StatusUnknown {
		t.Fatalf("status %q, want unknown: the idle record is older than the launch", got.Agent.AgentStatus)
	}
	if s := r.slept(); s < 2*time.Second || s > 3*time.Second {
		t.Fatalf("ready after %s, want once the screen stood still 2s", s)
	}
}

// An agent that reports itself blocked in its startup (a trust dialog) is
// agent_not_ready, so the caller's trust fallback reads its screen.
func TestAgentStartReadsABlockedStartupAsNotReady(t *testing.T) {
	eachTraits(t, func(r *rig) {
		_, ids := r.open("talkable-5", 1)
		r.script(program{kind: "claude", started: terminal.StatusBlocked, screen: "Accessing workspace:"})
		_, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-review", Kind: "claude", PaneID: ids[0], Timeout: time.Minute})
		if !herdr.IsCode(err, herdr.CodeAgentNotReady) {
			r.t.Fatalf("AgentStart of an agent blocked in its startup = %v, want agent_not_ready", err)
		}
	})
}

// An agent seen running that ends before it is ready (its shell back in the
// foreground) is agent_not_found; one that never runs is herdr's timeout
// once the start's bound is out.
func TestAgentStartSaysWhenTheAgentEndsOrNeverComes(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 2)
	r.script(program{kind: "codex"})
	r.clock.onSleep = func(n int) {
		if n == 1 {
			r.fake.SetForeground(ids[0])
		}
	}
	if _, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[0], Timeout: time.Minute}); !herdr.IsCode(err, herdr.CodeAgentNotFound) {
		t.Fatalf("AgentStart of an agent that ended = %v, want agent_not_found", err)
	}
	r.clock.onSleep = nil
	r.script(program{kind: "nothing-runs"})
	start := r.clock.Now()
	_, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[1], Timeout: 10 * time.Second})
	if !herdr.IsTimeout(err) || !herdr.IsCode(err, herdr.CodeTimeout) {
		t.Fatalf("AgentStart of an agent that never runs = %v, want herdr's timeout", err)
	}
	if took := r.clock.Now().Sub(start); took < 10*time.Second || took > 11*time.Second {
		t.Fatalf("gave up after %s, want the bound, 10s", took)
	}
}

// A launch line longer than a terminal keeps of a line before the shell's
// line editor runs (1024 bytes in canonical mode) is typed only after a
// short probe line ran and the shell drew its prompt again: the probe's
// output is a sum the typed line does not hold. A shell that does not run
// the probe gets no launch line: agent_start_input_failed, which the caller
// retries.
func TestALongLaunchLineWaitsForTheShellToRunAProbe(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 2)
	long := []string{"-c", strings.Repeat("x", 1100)}
	r.script(program{kind: "codex", started: terminal.StatusIdle, probes: true})
	if _, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[0], Timeout: time.Minute, Args: long}); err != nil {
		t.Fatal(err)
	}
	typed := r.fake.Typed(ids[0])
	if len(typed) != 2 || !probeLine.MatchString(typed[0]) || !strings.HasPrefix(typed[1], "run:codex '-c' 'xxx") {
		t.Fatalf("typed %q, want the probe, then the launch line", typed)
	}
	r.script(program{kind: "codex", started: terminal.StatusIdle})
	_, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[1], Timeout: time.Minute, Args: long})
	if !herdr.IsCode(err, "agent_start_input_failed") {
		t.Fatalf("AgentStart in a shell that runs no probe = %v, want agent_start_input_failed", err)
	}
	if typed := r.fake.Typed(ids[1]); len(typed) != 1 || !probeLine.MatchString(typed[0]) {
		t.Fatalf("typed %q into a shell that ran no probe, want the probe alone", typed)
	}
}

// named is a Names source of fixed rows.
func named(rows ...herdrshim.Named) herdrshim.Names {
	return func(context.Context) ([]herdrshim.Named, error) { return rows, nil }
}

// prompting is a rig whose pane runs a claude named mg-5-review that reports
// st, its program p.
func prompting(t *testing.T, tr terminal.Traits, st terminal.Status, p program) (*rig, string) {
	t.Helper()
	r := newRigWith(t, tr)
	_, ids := r.open("talkable-5", 1)
	p.kind = "claude"
	r.fake.SetForeground(ids[0], terminal.Proc{PID: 4242, Name: "claude", Argv: []string{"claude"}})
	if st != "" {
		r.fake.SetStatus(ids[0], "claude", st)
	}
	r.script(p)
	r.shim = r.shim.ForNames(named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: ids[0]}))
	return r, ids[0]
}

var ackWait = &herdr.PromptWait{Until: []herdr.Status{herdr.StatusWorking, herdr.StatusBlocked}, Timeout: time.Minute}

// A prompt is one paste and one Enter into the named agent's pane, acked by
// a status newer than the send: working or blocked, as herdr's agent.prompt
// waits for them, on every backend's traits.
func TestAgentPromptAcksAStatusNewerThanItsSend(t *testing.T) {
	for _, st := range []terminal.Status{terminal.StatusWorking, terminal.StatusBlocked} {
		for name, tr := range map[string]terminal.Traits{"rex": rexTraits, "herdr-core": hcTraits, "herdr": herdrTraits} {
			t.Run(name+" "+string(st), func(t *testing.T) {
				r, pane := prompting(t, tr, terminal.StatusIdle, program{onPaste: []terminal.Status{st}})
				a, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Review PR #12.\nThen post.", ackWait)
				if err != nil {
					t.Fatal(err)
				}
				if a.AgentStatus != herdr.Status(st) || a.Name != "mg-5-review" || a.PaneID != pane {
					t.Fatalf("acked %+v, want mg-5-review in %s, %s", a, pane, st)
				}
				if typed := r.fake.Typed(pane); !slices.Equal(typed, []string{"paste:Review PR #12.\nThen post.", "key:enter"}) {
					t.Fatalf("typed %q, want one paste and one Enter", typed)
				}
			})
		}
	}
}

// On herdr-core a turn the agent ended before the driver looked (working,
// then done, between two reads) still acks: its turn moved.
func TestAgentPromptAcksATurnThatEndedBetweenTwoLooks(t *testing.T) {
	r, _ := prompting(t, hcTraits, terminal.StatusDone, program{onPaste: []terminal.Status{terminal.StatusWorking, terminal.StatusDone}})
	a, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Review PR #12.", ackWait)
	if err != nil || a.AgentStatus != herdr.StatusWorking {
		t.Fatalf("AgentPrompt = %+v, %v; want acked as working: the turn moved", a, err)
	}
}

// A send with no newer working or blocked status within herdr's 5 s window
// stalled (agent_prompt_stalled: the caller keeps the run submitted, never
// sends it again); an idle the agent reports again (Rex moves its time) is
// no ack. The text went once.
func TestAgentPromptStallsWithoutANewerWorkingOrBlocked(t *testing.T) {
	for name, c := range map[string]struct {
		tr      terminal.Traits
		onPaste []terminal.Status
	}{"rex, silent": {rexTraits, nil}, "herdr-core, silent": {hcTraits, nil}, "rex, idle again": {rexTraits, []terminal.Status{terminal.StatusIdle}}} {
		t.Run(name, func(t *testing.T) {
			r, pane := prompting(t, c.tr, terminal.StatusIdle, program{onPaste: c.onPaste})
			_, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Review PR #12.", ackWait)
			if !herdr.IsCode(err, herdr.CodeAgentPromptStalled) {
				t.Fatalf("AgentPrompt with no ack = %v, want agent_prompt_stalled", err)
			}
			if s := r.slept(); s < 5*time.Second || s > 6*time.Second {
				t.Fatalf("stalled after %s, want herdr's window, 5s", s)
			}
			if r.sends() != 1 || len(r.fake.Typed(pane)) != 2 {
				t.Fatalf("%d sends, typed %q; want the text once", r.sends(), r.fake.Typed(pane))
			}
		})
	}
}

// A pane whose shell alone runs (the agent ended) gets nothing: a prompt
// there would run as commands. agent_not_found, as herdr answers, and no
// Send.
func TestAgentPromptTypesNothingIntoABareShell(t *testing.T) {
	eachTraits(t, func(r *rig) {
		_, ids := r.open("talkable-5", 1)
		r.fake.SetForeground(ids[0], terminal.Proc{PID: 4242, Name: "claude"})
		r.fake.SetStatus(ids[0], "claude", terminal.StatusIdle)
		r.fake.SetForeground(ids[0])
		r.shim = r.shim.ForNames(named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: ids[0]}))
		_, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "echo hello\nexit", ackWait)
		if !herdr.IsCode(err, herdr.CodeAgentNotFound) {
			r.t.Fatalf("AgentPrompt into a bare shell = %v, want agent_not_found", err)
		}
		if r.sends() != 0 || len(r.fake.Typed(ids[0])) > 0 {
			r.t.Fatalf("%d sends, typed %q into a bare shell", r.sends(), r.fake.Typed(ids[0]))
		}
	})
}

// A program that reports itself blocked on a dialog gets nothing:
// agent_blocked, before any Send (an Enter would answer the dialog).
func TestAgentPromptTypesNothingIntoABlockedProgram(t *testing.T) {
	eachTraits(t, func(r *rig) {
		_, ids := r.open("talkable-5", 1)
		r.fake.SetForeground(ids[0], terminal.Proc{PID: 4242, Name: "claude"})
		r.fake.SetBlocked(ids[0], "claude", "permission")
		r.shim = r.shim.ForNames(named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: ids[0]}))
		_, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Review PR #12.", ackWait)
		if !herdr.IsCode(err, herdr.CodeAgentBlocked) {
			r.t.Fatalf("AgentPrompt into a blocked program = %v, want agent_blocked", err)
		}
		if r.sends() != 0 || len(r.fake.Typed(ids[0])) > 0 {
			r.t.Fatalf("%d sends, typed %q into a blocked program", r.sends(), r.fake.Typed(ids[0]))
		}
	})
}

// A prompt goes only to an agent at rest, idle or done: one that reports
// working or an error, or reports nothing, gets nothing (agent_not_ready,
// before any Send), on every backend: a dialog it opens between the paste
// and the Enter would get the Enter.
func TestAgentPromptTypesOnlyIntoAnAgentAtRest(t *testing.T) {
	for _, st := range []terminal.Status{terminal.StatusIdle, terminal.StatusDone, terminal.StatusWorking, terminal.StatusError, ""} {
		t.Run(cmpOr(string(st), "silent"), func(t *testing.T) {
			r, pane := prompting(t, rexTraits, st, program{onPaste: []terminal.Status{terminal.StatusWorking}})
			_, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Review PR #12.", ackWait)
			atRest := st == terminal.StatusIdle || st == terminal.StatusDone
			switch {
			case atRest && (err != nil || r.sends() != 1):
				t.Fatalf("AgentPrompt to an agent %q = %v after %d sends, want it sent", st, err, r.sends())
			case !atRest && (!herdr.IsCode(err, herdr.CodeAgentNotReady) || r.sends() != 0 || len(r.fake.Typed(pane)) > 0):
				t.Fatalf("AgentPrompt to an agent %q = %v after %d sends, typed %q; want agent_not_ready, nothing typed",
					st, err, r.sends(), r.fake.Typed(pane))
			}
		})
	}
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// A send whose outcome is uncertain (the text may have arrived: an answer
// lost, or, on Rex, a paste that blocked the program before its Enter) is
// herdr's timeout, never agent_blocked or a stall: the caller keeps the run
// submitted and sends nothing again, and neither does the driver.
func TestAnUncertainSendIsHerdrsTimeoutAndIsNeverSentAgain(t *testing.T) {
	for _, sendErr := range []error{
		fmt.Errorf("rexterm: send: %w: %w: the answer was lost", terminal.ErrUncertain, terminal.ErrUnavailable),
		fmt.Errorf("rexterm: send: %w: %w: the paste blocked the program; its Enter held back", terminal.ErrBlocked, terminal.ErrUncertain),
	} {
		r, _ := prompting(t, rexTraits, terminal.StatusIdle, program{})
		r.fake.Fail("Send", sendErr)
		_, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Review PR #12.", ackWait)
		if !herdr.IsTimeout(err) || herdr.IsCode(err, herdr.CodeAgentBlocked) || herdr.IsCode(err, herdr.CodeAgentPromptStalled) || errors.Is(err, herdr.ErrUnavailable) {
			t.Fatalf("AgentPrompt after an uncertain send (%v) = %v, want herdr's timeout alone", sendErr, err)
		}
		if r.sends() != 1 {
			t.Fatalf("%d sends after an uncertain one, want 1", r.sends())
		}
	}
}

// endsBeforeSend is the fake as a backend whose program ends between the
// driver's look and its Send: the Send finds the shell (ErrNotReady).
type endsBeforeSend struct{ *terminaltest.Fake }

func (b endsBeforeSend) Send(ctx context.Context, pane, text string) error {
	b.SetForeground(pane)
	return b.Fake.Send(ctx, pane, text)
}

// An agent that ends between the driver's look and its Send gets nothing:
// the backend's Send refuses a pane whose shell alone runs (ErrNotReady,
// nothing typed), which is agent_not_ready.
func TestASendThatFindsTheShellBackTypesNothing(t *testing.T) {
	r, pane := prompting(t, rexTraits, terminal.StatusIdle, program{})
	r.shim = herdrshim.New(endsBeforeSend{r.fake}, herdrshim.Options{Programs: programs, Clock: r.clock}).
		ForNames(named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: pane}))
	_, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "echo hello", ackWait)
	if !herdr.IsCode(err, herdr.CodeAgentNotReady) || herdr.IsTimeout(err) {
		t.Fatalf("AgentPrompt whose Send found the shell = %v, want agent_not_ready", err)
	}
	if typed := r.fake.Typed(pane); len(typed) > 0 {
		t.Fatalf("typed %q into the shell", typed)
	}
}

// With no wait, a prompt returns once the text is sent, with the status it
// had: no look after it.
func TestAgentPromptWithNoWaitReturnsOnceSent(t *testing.T) {
	r, _ := prompting(t, rexTraits, terminal.StatusIdle, program{})
	a, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Continue.", nil)
	if err != nil || a.AgentStatus != herdr.StatusIdle {
		t.Fatalf("AgentPrompt with no wait = %+v, %v", a, err)
	}
	if calls := methods(r.fake.Calls()); calls[len(calls)-1] != "Send" || r.slept() != 0 {
		t.Fatalf("calls %q after %s, want the Send last and no wait", calls, r.slept())
	}
}

// AgentRead and AgentSendKeys find the agent's pane by its name in the
// registry's rows, or take the target as a pane id; a name nobody has is
// agent_not_found. A key outside the vocabulary is invalid_key, with nothing
// pressed. AgentRename does nothing: the registry holds the name.
func TestTheAgentsPaneIsFoundByItsName(t *testing.T) {
	r, pane := prompting(t, rexTraits, terminal.StatusIdle, program{})
	r.fake.Print(pane, "Accessing workspace:\n❯ No, exit")
	got, err := r.shim.AgentRead(r.ctx, "mg-5-review", herdr.ReadOptions{Source: herdr.SourceVisible})
	if err != nil || !strings.Contains(got.Text, "Accessing workspace:") || got.PaneID != pane {
		t.Fatalf("AgentRead = %+v, %v", got, err)
	}
	if err := r.shim.AgentSendKeys(r.ctx, "mg-5-review", "down", "enter"); err != nil {
		t.Fatal(err)
	}
	if err := r.shim.AgentSendKeys(r.ctx, pane, "y"); err != nil {
		t.Fatal(err)
	}
	if typed := r.fake.Typed(pane); !slices.Equal(typed, []string{"key:down", "key:enter", "key:y"}) {
		t.Fatalf("typed %q, want down and enter by name, y by pane id", typed)
	}
	if _, err := r.shim.AgentRead(r.ctx, "mg-9-review", herdr.ReadOptions{}); !herdr.IsCode(err, herdr.CodeAgentNotFound) {
		t.Fatalf("AgentRead of a name nobody has = %v, want agent_not_found", err)
	}
	if err := r.shim.AgentSendKeys(r.ctx, "mg-9-review", "enter"); !herdr.IsCode(err, herdr.CodeAgentNotFound) {
		t.Fatalf("AgentSendKeys to a name nobody has = %v, want agent_not_found", err)
	}
	if err := r.shim.AgentSendKeys(r.ctx, "mg-5-review", "Enter"); !herdr.IsCode(err, herdr.CodeInvalidKey) {
		t.Fatalf("AgentSendKeys of a key outside the vocabulary = %v, want invalid_key", err)
	}
	n := len(r.fake.Calls())
	if err := r.shim.AgentRename(r.ctx, pane, "mg-5-other"); err != nil || len(r.callsSince(n)) > 0 {
		t.Fatalf("AgentRename = %v with calls %+v, want nil and none", err, r.callsSince(n))
	}
	if typed := r.fake.Typed(pane); len(typed) != 3 {
		t.Fatalf("typed %q after the refusals, want nothing more", typed)
	}
}

// noForegroundYet is the fake as herdr-core is for a moment after a
// terminal starts: no foreground in its List, Get or Process.
type noForegroundYet struct{ unknownForeground }

func (b noForegroundYet) Process(ctx context.Context, pane string) (terminal.Process, error) {
	pi, err := b.Fake.Process(ctx, pane)
	return terminal.Process{ShellPID: pi.ShellPID, TTY: pi.TTY}, err
}

// A starting row names an agent only where its kind runs in a foreground
// the backend showed: a fresh pane whose foreground is not known yet, or one
// that runs another program, is no agent of a row still starting (a start
// would adopt it with nothing launched). A live row names whatever runs in
// its pane but the shell.
func TestAStartingRowNamesOnlyItsKindRunning(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 4)
	r.fake.SetForeground(ids[1], terminal.Proc{PID: 71, Name: "less"})
	r.fake.SetForeground(ids[2], terminal.Proc{PID: 72, Name: "codex"})
	r.fake.SetForeground(ids[3], terminal.Proc{PID: 73, Name: "less"})
	rows := named(
		herdrshim.Named{Name: "mg-5-fresh", Kind: "codex", Pane: ids[0], Starting: true},
		herdrshim.Named{Name: "mg-5-other", Kind: "codex", Pane: ids[1], Starting: true},
		herdrshim.Named{Name: "mg-5-judge", Kind: "codex", Pane: ids[2], Starting: true},
		herdrshim.Named{Name: "mg-5-live", Kind: "claude", Pane: ids[3]},
	)
	s := herdrshim.New(noForegroundYet{unknownForeground{Fake: r.fake, hide: map[string]bool{ids[0]: true}}},
		herdrshim.Options{Clock: r.clock}).ForNames(rows)
	r.fake.SetForeground(ids[0], terminal.Proc{PID: 70, Name: "codex"}) // its foreground not known yet
	snap, err := s.Snapshot(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range snap.Agents {
		got = append(got, a.Name+"@"+a.PaneID)
	}
	if want := []string{"mg-5-judge@" + ids[2], "mg-5-live@" + ids[3]}; !slices.Equal(got, want) {
		t.Fatalf("agents %q, want %q", got, want)
	}
}

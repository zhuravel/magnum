package herdrshim_test

import (
	"cmp"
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
// report each of onPaste in turn. Its process is named name and started as
// argv0 (each the kind when ""; an argv0 of "-" gives no argv), and its
// reports name app (the kind when ""): a native Claude Code runs as a binary
// named by its version (2.1.336), started as claude, and reports app claude.
// With probes, the pane's shell answers the driver's probe line: it prints
// the line's sum and then its prompt (none with noPrompt: the shell is not
// back at its prompt yet).
type program struct {
	kind     string
	name     string
	argv0    string
	app      string
	screen   string
	started  terminal.Status
	onPaste  []terminal.Status
	probes   bool
	noPrompt bool
}

var probeLine = regexp.MustCompile(`^run: echo (magnum-ready-)\$\(\((\d+)\+1\)\)$`)

// proc is the process p runs as.
func (p program) proc() terminal.Proc {
	q := terminal.Proc{PID: 4242, Name: cmp.Or(p.name, p.kind), Argv: []string{cmp.Or(p.argv0, p.kind)}}
	if p.argv0 == "-" {
		q.Argv = nil
	}
	return q
}

// script makes p the program of every pane of r's fake.
func (r *rig) script(p program) {
	app := cmp.Or(p.app, p.kind)
	r.fake.OnInput(func(pane string, typed []string) {
		for _, in := range typed {
			switch m := probeLine.FindStringSubmatch(in); {
			case m != nil && p.probes:
				n, _ := strconv.Atoi(m[2])
				out := "% " + strings.TrimPrefix(in, "run:") + "\n" + m[1] + strconv.Itoa(n+1)
				if !p.noPrompt {
					out += "\n% "
				}
				r.fake.Print(pane, out)
			case ranKind(in, p.kind):
				r.fake.SetForeground(pane, p.proc())
				if p.screen != "" {
					r.fake.Print(pane, p.screen)
				}
				if p.started != "" {
					r.fake.SetStatus(pane, app, p.started)
				}
			case strings.HasPrefix(in, "paste:"):
				for _, st := range p.onPaste {
					r.fake.SetStatus(pane, app, st)
				}
			}
		}
	})
}

// ranKind reports whether the input typed in runs kind, as a shell reads a
// line Run typed: its leading blanks skipped, the kind its first word.
func ranKind(in, kind string) bool {
	line, ok := strings.CutPrefix(in, "run:")
	first, _, _ := strings.Cut(strings.TrimLeft(line, " "), " ")
	return ok && first == kind
}

// slept is how long the rig's clock moved.
func (r *rig) slept() time.Duration { return r.clock.Now().Sub(t0) }

// sends counts the Send calls the fake got.
func (r *rig) sends() int {
	return len(slices.DeleteFunc(r.fake.Calls(), func(c terminaltest.Call) bool { return c.Method != "Send" }))
}

// AgentStart types the kind as a command word and each arg in single quotes
// (a quote in an arg closed, escaped and reopened, so nothing in it expands)
// into a proven idle shell, once, through Run, after one space (a shell
// with HIST_IGNORE_SPACE keeps it out of your history), on Rex and on
// herdr-core alike; it answers once the kind runs in the foreground and
// reports a status newer than the launch that is at rest, with the agent
// under the name and kind it was given.
func TestAgentStartTypesTheKindAndItsQuotedArgsIntoAnIdleShell(t *testing.T) {
	for name, tr := range map[string]terminal.Traits{"rex": rexTraits, "herdr-core": hcTraits} {
		t.Run(name, func(t *testing.T) {
			r := newRigWith(t, tr)
			g, ids := r.open("talkable-5", 1)
			r.script(program{kind: "codex", started: terminal.StatusIdle})
			args := []string{"-c", `model="gpt's"`, "--search", "$HOME `id` !1 *"}
			got, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[0], Timeout: time.Minute, Args: args})
			if err != nil {
				t.Fatal(err)
			}
			line := ` codex '-c' 'model="gpt'\''s"' '--search' '$HOME ` + "`id`" + ` !1 *'`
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
		})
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
// last record) proves nothing, idle or blocked: the start waits for a newer
// one, or for the screen to stand still StillFor (2 s), and an agent that
// reports nothing comes back with its status unknown.
func TestAgentStartWaitsForAStatusNewerThanTheLaunchOrAStillScreen(t *testing.T) {
	for _, stale := range []terminal.Status{terminal.StatusIdle, terminal.StatusBlocked} {
		t.Run(string(stale), func(t *testing.T) {
			r := newRigWith(t, rexTraits)
			_, ids := r.open("talkable-5", 1)
			r.fake.SetForeground(ids[0], terminal.Proc{PID: 70, Name: "claude"})
			r.fake.SetStatus(ids[0], "claude", stale)
			r.fake.SetForeground(ids[0]) // it ended; the record stays
			r.script(program{kind: "claude", screen: "Claude Code\n> "})
			got, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-review", Kind: "claude", PaneID: ids[0], Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			if got.Agent.AgentStatus != herdr.StatusUnknown {
				t.Fatalf("status %q, want unknown: the %s record is older than the launch", got.Agent.AgentStatus, stale)
			}
			if s := r.slept(); s < 2*time.Second || s > 3*time.Second {
				t.Fatalf("ready after %s, want once the screen stood still 2s", s)
			}
		})
	}
}

// An agent that reports working since its launch (loading its tools) is not
// ready however still its screen stands: the start waits for its newer idle
// and answers with it.
func TestAgentStartWaitsWhileItsAgentReportsWorking(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 1)
	r.script(program{kind: "codex", started: terminal.StatusWorking, screen: "Starting MCP servers"})
	r.clock.onSleep = func(int) {
		if r.slept() >= 5*time.Second {
			r.fake.SetStatus(ids[0], "codex", terminal.StatusIdle)
		}
	}
	got, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[0], Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent.AgentStatus != herdr.StatusIdle || r.slept() < 5*time.Second {
		t.Fatalf("ready after %s with %q, want once it reported idle (5s)", r.slept(), got.Agent.AgentStatus)
	}
}

// The kind runs where its process is named the kind, where it was started as
// the kind (argv0's base name), or where a status newer than the launch names
// the kind: a native Claude Code's process is named by its version
// (2.1.336), it is started as claude and it reports app claude. On every
// backend's traits, such a claude is ready by its newer idle, by its argv0
// and a still screen when it reports nothing, or by its report alone where
// the backend gives no argv0.
func TestAgentStartFindsItsKindByItsFirstArgumentOrItsReport(t *testing.T) {
	for _, c := range []struct {
		name string
		p    program
		want herdr.Status
	}{
		{"its argv0 as a path, its report", program{kind: "claude", name: "2.1.336", argv0: "/Users/alice/.local/bin/claude", started: terminal.StatusIdle}, herdr.StatusIdle},
		{"its argv0, a still screen", program{kind: "claude", name: "2.1.336", screen: "Claude Code\n> "}, herdr.StatusUnknown},
		{"its report alone", program{kind: "claude", name: "2.1.336", argv0: "-", started: terminal.StatusIdle}, herdr.StatusIdle},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachTraits(t, func(r *rig) {
				_, ids := r.open("talkable-5", 1)
				r.script(c.p)
				got, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-review", Kind: "claude", PaneID: ids[0], Timeout: time.Minute})
				if err != nil || got.Agent.AgentStatus != c.want {
					r.t.Fatalf("AgentStart of a claude whose process is named 2.1.336 = %+v, %v; want ready, %s", got.Agent, err, c.want)
				}
			})
		})
	}
}

// A program of another kind that the launch line starts is not the agent,
// whatever it reports: a newer idle of a program named other, started as
// other, times the start out, and so does a still screen under a record of
// the kind older than the launch (Rex keeps a program's last record). A kind
// whose program has another name runs where Options.Programs maps that name
// to it.
func TestAgentStartWaitsForItsOwnKind(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 3)
	r.script(program{kind: "claude", name: "other", argv0: "other", app: "other", started: terminal.StatusIdle})
	_, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-review", Kind: "claude", PaneID: ids[0], Timeout: 10 * time.Second})
	if !herdr.IsCode(err, herdr.CodeTimeout) {
		t.Fatalf("AgentStart whose launch runs another program = %v, want herdr's timeout", err)
	}
	r.fake.SetForeground(ids[2], terminal.Proc{PID: 70, Name: "2.1.336", Argv: []string{"claude"}})
	r.fake.SetStatus(ids[2], "claude", terminal.StatusIdle)
	r.fake.SetForeground(ids[2]) // that claude ended; its record stays
	r.script(program{kind: "claude", name: "other", argv0: "other", screen: "other> "})
	_, err = r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-review", Kind: "claude", PaneID: ids[2], Timeout: 10 * time.Second})
	if !herdr.IsCode(err, herdr.CodeTimeout) {
		t.Fatalf("AgentStart whose launch runs another program under an older record of claude = %v, want herdr's timeout", err)
	}
	r.shim = herdrshim.New(r.fake, herdrshim.Options{Programs: map[string]string{"factory-droid": "droid"}, Clock: r.clock})
	r.script(program{kind: "droid", name: "factory-droid", argv0: "factory-droid", screen: "droid> "})
	if _, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-droid", Kind: "droid", PaneID: ids[1], Timeout: time.Minute}); err != nil {
		t.Fatalf("AgentStart of a droid that runs as factory-droid = %v, want ready", err)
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
// the probe, or prints its output but no prompt after it, gets no launch
// line: agent_start_input_failed, which the caller retries.
func TestALongLaunchLineWaitsForTheShellToRunAProbe(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 3)
	long := []string{"-c", strings.Repeat("x", 1100)}
	r.script(program{kind: "codex", started: terminal.StatusIdle, probes: true})
	if _, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[0], Timeout: time.Minute, Args: long}); err != nil {
		t.Fatal(err)
	}
	typed := r.fake.Typed(ids[0])
	if len(typed) != 2 || !probeLine.MatchString(typed[0]) || !strings.HasPrefix(typed[1], "run: codex '-c' 'xxx") {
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
	r.script(program{kind: "codex", started: terminal.StatusIdle, probes: true, noPrompt: true})
	_, err = r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[2], Timeout: time.Minute, Args: long})
	if !herdr.IsCode(err, "agent_start_input_failed") {
		t.Fatalf("AgentStart in a shell that printed the probe's output and no prompt after it = %v, want agent_start_input_failed", err)
	}
	if typed := r.fake.Typed(ids[2]); len(typed) != 1 || !probeLine.MatchString(typed[0]) {
		t.Fatalf("typed %q into a shell not back at its prompt, want the probe alone", typed)
	}
}

// A launch that fails after the probe's answer says so (ShellAnswered): the
// pane's shell ran a line and came back to its prompt, which magnum counts
// as its proof (the T2 review's P3-2). The error keeps its class. A probe
// with no answer, and a short line, which no probe precedes, say nothing.
func TestALaunchThatFailsAfterTheProbesAnswerSaysTheShellAnswered(t *testing.T) {
	r := newRigWith(t, rexTraits)
	_, ids := r.open("talkable-5", 3)
	long := []string{"-c", strings.Repeat("x", 1100)}
	r.script(program{kind: "nothing-runs", probes: true})
	_, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[0], Timeout: 10 * time.Second, Args: long})
	if !herdr.IsTimeout(err) || !herdr.IsCode(err, herdr.CodeTimeout) || !herdrshim.ShellAnswered(err) {
		t.Fatalf("AgentStart after the probe's answer = %v (answered: %v), want herdr's timeout that says the shell answered", err, herdrshim.ShellAnswered(err))
	}
	r.script(program{kind: "nothing-runs"})
	_, err = r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[1], Timeout: 10 * time.Second, Args: long})
	if !herdr.IsCode(err, "agent_start_input_failed") || herdrshim.ShellAnswered(err) {
		t.Fatalf("AgentStart whose probe got no answer = %v (answered: %v), want agent_start_input_failed that says nothing", err, herdrshim.ShellAnswered(err))
	}
	_, err = r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-judge", Kind: "codex", PaneID: ids[2], Timeout: 10 * time.Second})
	if !herdr.IsTimeout(err) || herdrshim.ShellAnswered(err) {
		t.Fatalf("AgentStart of a short line = %v (answered: %v), want a timeout that says nothing", err, herdrshim.ShellAnswered(err))
	}
	if herdrshim.ShellAnswered(nil) {
		t.Fatal("ShellAnswered(nil) = true")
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

// A prompt goes to an agent at rest, idle or done, on every backend, and to
// one at work where the backend's Send looks at the status again right
// before its Enter (Rex). Where it does not (herdr-core,
// Traits.SendsOnlyAtRest: its Enter follows the paste with no second look,
// and a dialog the agent opens between them would get it), an agent at work
// gets nothing. An agent whose turn ended on an error (Claude Code's on an
// API error) is at rest as well: without its next prompt it would stay so
// for good. One that reports nothing gets nothing on any backend. Nothing is typed for a refusal: agent_not_ready, before any
// Send.
func TestAgentPromptTypesIntoAnAgentAtWorkOnlyWhereSendLooksAgain(t *testing.T) {
	for name, tr := range map[string]terminal.Traits{"rex": rexTraits, "herdr-core": hcTraits, "herdr": herdrTraits} {
		for _, st := range []terminal.Status{terminal.StatusIdle, terminal.StatusDone, terminal.StatusWorking, terminal.StatusError, ""} {
			t.Run(name+"/"+cmp.Or(string(st), "silent"), func(t *testing.T) {
				r, pane := prompting(t, tr, st, program{})
				_, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Review PR #12.", nil)
				takes := st == terminal.StatusIdle || st == terminal.StatusDone || st == terminal.StatusError || st == terminal.StatusWorking && !tr.SendsOnlyAtRest
				switch {
				case takes && (err != nil || r.sends() != 1):
					t.Fatalf("AgentPrompt to an agent %q = %v after %d sends, want it sent", st, err, r.sends())
				case !takes && (!herdr.IsCode(err, herdr.CodeAgentNotReady) || r.sends() != 0 || len(r.fake.Typed(pane)) > 0):
					t.Fatalf("AgentPrompt to an agent %q = %v after %d sends, typed %q; want agent_not_ready, nothing typed",
						st, err, r.sends(), r.fake.Typed(pane))
				}
			})
		}
	}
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

// A pane whose foreground the backend has not shown yet (herdr-core, for a
// moment after a terminal starts) gets nothing, though a live row names its
// agent and it reports idle: agent_not_ready, before any Send, since what
// runs there may be the shell.
func TestAgentPromptTypesNothingWhileTheForegroundIsUnknown(t *testing.T) {
	r, pane := prompting(t, hcTraits, terminal.StatusIdle, program{})
	r.shim = herdrshim.New(noForegroundYet{unknownForeground{Fake: r.fake}}, herdrshim.Options{Programs: programs, Clock: r.clock}).
		ForNames(named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: pane}))
	_, err := r.shim.AgentPrompt(r.ctx, "mg-5-review", "Review PR #12.", ackWait)
	if !herdr.IsCode(err, herdr.CodeAgentNotReady) || r.sends() != 0 {
		t.Fatalf("AgentPrompt while the foreground is unknown = %v after %d sends, want agent_not_ready and no Send", err, r.sends())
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

// A native Claude Code runs as a process named by its version (2.1.336),
// started as claude: a row still starting names its pane by that argv0, and
// so does the kind of an agent nobody named: from the List alone on
// backends whose List shows the foreground (Rex, herdr-core), from each
// pane's Process on one whose List does not (herdr).
func TestAnAgentIsKnownByItsFirstArgument(t *testing.T) {
	for _, c := range []struct {
		name  string
		tr    terminal.Traits
		list  bool
		calls []string
	}{
		{"rex", rexTraits, true, []string{"List"}},
		{"herdr-core", hcTraits, true, []string{"List"}},
		{"herdr", herdrTraits, false, []string{"List", "Process", "Process"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRigWith(t, c.tr)
			if !c.list {
				r.readsNoForeground()
			}
			_, ids := r.open("talkable-5", 2)
			r.fake.SetForeground(ids[0], terminal.Proc{PID: 70, Name: "2.1.336", Argv: []string{"claude", "--name", "PR #5"}})
			r.fake.SetForeground(ids[1], terminal.Proc{PID: 71, Name: "2.1.335", Argv: []string{"/Users/alice/.local/bin/claude"}})
			s := r.shim.ForNames(named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: ids[0], Starting: true}))
			n := len(r.fake.Calls())
			snap, err := s.Snapshot(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			calls := methods(r.callsSince(n))
			slices.Sort(calls)
			if !slices.Equal(calls, c.calls) {
				t.Fatalf("calls %q, want %q", calls, c.calls)
			}
			var got []string
			for _, a := range snap.Agents {
				got = append(got, a.Name+"/"+a.Agent+"@"+a.PaneID)
			}
			if want := []string{"mg-5-review/claude@" + ids[0], "/claude@" + ids[1]}; !slices.Equal(got, want) {
				t.Fatalf("agents %q, want %q", got, want)
			}
		})
	}
}

// A report of the kind newer than the launch is no start while the pane's
// shell alone is in its foreground (a status the backend keeps a moment
// after its program ended, or one the launch's failure left): the start
// waits for the kind to run, and times out when it never does.
func TestAgentStartTakesNoReportOfTheKindFromABareShell(t *testing.T) {
	r := newRigWith(t, hcTraits)
	_, ids := r.open("talkable-5", 1)
	r.fake.OnInput(func(pane string, typed []string) {
		for _, in := range typed {
			if ranKind(in, "claude") {
				r.fake.SetStatus(pane, "claude", terminal.StatusIdle) // the shell stays in the foreground
			}
		}
	})
	_, err := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-5-review", Kind: "claude", PaneID: ids[0], Timeout: 10 * time.Second})
	if !herdr.IsCode(err, herdr.CodeTimeout) {
		t.Fatalf("AgentStart whose shell alone runs under a fresh report of claude = %v, want herdr's timeout", err)
	}
}

// stopping is a prompting rig whose agent reports st and, when it is
// pressed esc, does what onEsc does (nothing when nil): the agent at work
// that an interrupt stops.
func stopping(t *testing.T, tr terminal.Traits, st terminal.Status, onEsc func(pane string)) (*rig, string) {
	t.Helper()
	r, pane := prompting(t, tr, st, program{})
	r.fake.OnInput(func(p string, typed []string) {
		if slices.Contains(typed, "key:esc") && onEsc != nil {
			onEsc(p)
		}
	})
	return r, pane
}

// On a backend whose Send types only at rest (herdr-core), a note to an
// agent at work presses esc first, waits for the agent to come to rest and
// only then sends the note, once; on the others (Rex, herdr) the note goes
// to the agent at work as AgentPrompt sends it, with no key pressed.
func TestAgentStopPromptStopsAnAgentAtWorkOnlyWhereSendTypesAtRestAlone(t *testing.T) {
	for name, tr := range map[string]terminal.Traits{"rex": rexTraits, "herdr-core": hcTraits, "herdr": herdrTraits} {
		t.Run(name, func(t *testing.T) {
			var r *rig
			r, pane := stopping(t, tr, terminal.StatusWorking, func(p string) {
				r.fake.SetStatus(p, "claude", terminal.StatusIdle)
			})
			if r.shim.StopsToTell() != tr.SendsOnlyAtRest {
				t.Fatalf("StopsToTell = %t on traits %+v", r.shim.StopsToTell(), tr)
			}
			stopped, err := r.shim.AgentStopPrompt(r.ctx, "mg-5-review", "Time is up.\nWrite your report.")
			want := []string{"paste:Time is up.\nWrite your report.", "key:enter"}
			if tr.SendsOnlyAtRest {
				want = append([]string{"key:esc"}, want...)
			}
			if err != nil || stopped != tr.SendsOnlyAtRest || !slices.Equal(r.fake.Typed(pane), want) {
				t.Fatalf("AgentStopPrompt = %t, %v; typed %q, want %q", stopped, err, r.fake.Typed(pane), want)
			}
		})
	}
}

// An agent at rest gets the note with no key pressed; one that reports a
// dialog or nothing, or whose shell alone runs, gets nothing and
// no key: the refusals of AgentPrompt.
func TestAgentStopPromptPressesNothingButForAnAgentAtWork(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(r *rig, pane string)
		code string
	}{
		{"idle", func(r *rig, pane string) { r.fake.SetStatus(pane, "claude", terminal.StatusIdle) }, ""},
		{"done", func(r *rig, pane string) { r.fake.SetStatus(pane, "claude", terminal.StatusDone) }, ""},
		{"blocked", func(r *rig, pane string) { r.fake.SetBlocked(pane, "claude", "permission") }, herdr.CodeAgentBlocked},
		{"error", func(r *rig, pane string) { r.fake.SetStatus(pane, "claude", terminal.StatusError) }, ""},
		{"silent", func(*rig, string) {}, herdr.CodeAgentNotReady},
		{"the shell alone", func(r *rig, pane string) { r.fake.SetForeground(pane) }, herdr.CodeAgentNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, pane := stopping(t, hcTraits, "", nil)
			c.set(r, pane)
			stopped, err := r.shim.AgentStopPrompt(r.ctx, "mg-5-review", "Time is up.")
			typed := r.fake.Typed(pane)
			switch {
			case stopped || slices.Contains(typed, "key:esc"):
				t.Fatalf("AgentStopPrompt = %t, %v; typed %q: want no key pressed", stopped, err, typed)
			case c.code == "" && (err != nil || len(typed) != 2):
				t.Fatalf("AgentStopPrompt = %v; typed %q: want the note", err, typed)
			case c.code != "" && (!herdr.IsCode(err, c.code) || len(typed) > 0 || r.sends() != 0):
				t.Fatalf("AgentStopPrompt = %v after %d sends; typed %q: want %s before any Send", err, r.sends(), typed, c.code)
			}
		})
	}
}

// After its esc, an agent still at work after stopWait (30 s), or one that
// opens a dialog, or whose shell comes back, gets nothing: agent_not_ready,
// agent_blocked and agent_not_found. So does an esc that failed: a press
// that may have arrived says so, and one into a pane that is gone is
// agent_not_found. A context that ends during the wait is agent_not_ready.
// No Send is made for any of them.
func TestAgentStopPromptTypesNothingWhenTheAgentDoesNotComeToRest(t *testing.T) {
	for _, c := range []struct {
		name    string
		onEsc   func(r *rig, pane string)
		keysErr error
		code    string
		pressed bool
		waited  time.Duration
	}{
		{"still at work", nil, nil, herdr.CodeAgentNotReady, true, 30 * time.Second},
		{"a dialog", func(r *rig, pane string) { r.fake.SetBlocked(pane, "claude", "permission") }, nil, herdr.CodeAgentBlocked, true, 0},
		{"its shell back", func(r *rig, pane string) { r.fake.SetForeground(pane) }, nil, herdr.CodeAgentNotFound, true, 0},
		{"a press that may have arrived", nil, fmt.Errorf("hc terminal.keys: %w: %w", terminal.ErrUncertain, terminal.ErrUnavailable),
			herdr.CodeAgentNotReady, true, 0},
		{"a press that failed", nil, fmt.Errorf("hc terminal.keys: %w", terminal.ErrUnavailable), herdr.CodeAgentNotReady, false, 0},
		{"a pane that is gone", nil, fmt.Errorf("hc terminal.keys: %w", terminal.ErrGone), herdr.CodeAgentNotFound, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var r *rig
			r, _ = stopping(t, hcTraits, terminal.StatusWorking, func(p string) {
				if c.onEsc != nil {
					c.onEsc(r, p)
				}
			})
			r.fake.Fail("Keys", c.keysErr)
			stopped, err := r.shim.AgentStopPrompt(r.ctx, "mg-5-review", "Time is up.")
			if !herdr.IsCode(err, c.code) || stopped != c.pressed || r.sends() != 0 {
				t.Fatalf("AgentStopPrompt = %t, %v after %d sends; want %s, pressed %t, no Send", stopped, err, r.sends(), c.code, c.pressed)
			}
			if c.code == herdr.CodeAgentNotReady && !strings.Contains(err.Error(), "nothing was typed") {
				t.Fatalf("AgentStopPrompt = %v, want it to say nothing was typed", err)
			}
			if c.waited > 0 && (r.slept() < c.waited || r.slept() > c.waited+time.Second) {
				t.Fatalf("gave up after %s, want %s", r.slept(), c.waited)
			}
		})
	}
	r, pane := stopping(t, hcTraits, terminal.StatusWorking, nil)
	ctx, cancel := context.WithCancel(r.ctx)
	r.clock.onSleep = func(n int) {
		if n == 3 {
			cancel()
		}
	}
	stopped, err := r.shim.AgentStopPrompt(ctx, "mg-5-review", "Time is up.")
	if !herdr.IsCode(err, herdr.CodeAgentNotReady) || !stopped || r.sends() != 0 || !slices.Equal(r.fake.Typed(pane), []string{"key:esc"}) {
		t.Fatalf("AgentStopPrompt cut short = %t, %v; typed %q: want agent_not_ready, esc alone", stopped, err, r.fake.Typed(pane))
	}
}

// The wait after esc looks again after a read that fails, and sends once
// the agent is at rest.
func TestAgentStopPromptLooksAgainAfterAFailedRead(t *testing.T) {
	r, pane := stopping(t, hcTraits, terminal.StatusWorking, nil)
	r.clock.onSleep = func(n int) {
		switch n {
		case 1:
			r.fake.Fail("Get", fmt.Errorf("hc terminal.get: %w", terminal.ErrUnavailable))
		case 2:
			r.fake.Fail("Get", nil)
			r.fake.SetStatus(pane, "claude", terminal.StatusDone)
		}
	}
	stopped, err := r.shim.AgentStopPrompt(r.ctx, "mg-5-review", "Time is up.")
	if err != nil || !stopped || !slices.Equal(r.fake.Typed(pane), []string{"key:esc", "paste:Time is up.", "key:enter"}) {
		t.Fatalf("AgentStopPrompt = %t, %v; typed %q: want esc, then the note", stopped, err, r.fake.Typed(pane))
	}
}

// The phased prompt says when its text was typed: sent runs once, right
// after the one Send returned (the paste and its Enter typed), before the
// ack's wait begins, so the agents' delivery record moves to sent before
// the ack. A refusal before the Send, or a Send that may or may not have
// typed (ErrUncertain), never calls it.
func TestAgentPromptPhasedSaysSentOnceTheSendReturned(t *testing.T) {
	for name, tr := range map[string]terminal.Traits{"rex": rexTraits, "herdr-core": hcTraits} {
		t.Run(name, func(t *testing.T) {
			r, pane := prompting(t, tr, terminal.StatusIdle, program{onPaste: []terminal.Status{terminal.StatusWorking}})
			var at []string
			_, err := r.shim.AgentPromptPhased(r.ctx, "mg-5-review", "Review PR #12.", ackWait, func() {
				at = append(at, fmt.Sprintf("%d sends, %d typed, slept %s", r.sends(), len(r.fake.Typed(pane)), r.slept()))
			})
			if err != nil || !slices.Equal(at, []string{"1 sends, 2 typed, slept 0s"}) {
				t.Fatalf("AgentPromptPhased = %v, sent at %q; want once, after the paste and its Enter, before the ack's wait", err, at)
			}
		})
	}
	for name, set := range map[string]func(r *rig, pane string){
		"blocked":   func(r *rig, pane string) { r.fake.SetBlocked(pane, "claude", "permission") },
		"uncertain": func(r *rig, _ string) { r.fake.Fail("Send", fmt.Errorf("rex do: %w", terminal.ErrUncertain)) },
	} {
		t.Run(name, func(t *testing.T) {
			r, pane := prompting(t, rexTraits, terminal.StatusIdle, program{})
			set(r, pane)
			called := false
			if _, err := r.shim.AgentPromptPhased(r.ctx, "mg-5-review", "Review PR #12.", ackWait, func() { called = true }); err == nil || called {
				t.Fatalf("AgentPromptPhased = %v, sent called %t; want the error and no sent", err, called)
			}
		})
	}
}

// The phased note says sent once its Send returned, after the interrupt
// where one is pressed; a note that is never sent never calls it.
func TestAgentStopPromptPhasedSaysSentOnceTheSendReturned(t *testing.T) {
	var r *rig
	r, pane := stopping(t, hcTraits, terminal.StatusWorking, func(p string) { r.fake.SetStatus(p, "claude", terminal.StatusIdle) })
	var typed []string
	stopped, err := r.shim.AgentStopPromptPhased(r.ctx, "mg-5-review", "Time is up.", herdrshim.StopNote{Sent: func() { typed = r.fake.Typed(pane) }})
	if err != nil || !stopped || !slices.Equal(typed, []string{"key:esc", "paste:Time is up.", "key:enter"}) {
		t.Fatalf("AgentStopPromptPhased = %t, %v; sent saw %q, want it after the esc, the paste and the Enter", stopped, err, typed)
	}
	r2, pane2 := stopping(t, hcTraits, "", nil)
	r2.fake.SetBlocked(pane2, "claude", "permission")
	called := false
	if _, err := r2.shim.AgentStopPromptPhased(r2.ctx, "mg-5-review", "Time is up.", herdrshim.StopNote{Sent: func() { called = true }}); err == nil || called {
		t.Fatalf("AgentStopPromptPhased into a dialog = %v, sent called %t; want the refusal and no sent", err, called)
	}
}

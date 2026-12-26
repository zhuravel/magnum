package agents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

const firstClaude = 7100

// silentClaudes is an env over the shim whose review pane runs a new Claude
// Code (firstClaude, then the next pid) at each launch line. The n-th reports
// statuses[n] as it starts ("" or none: nothing) and shows screen. A SIGTERM
// ends it, unless deaf, and the pane is its shell again.
type silentClaudes struct {
	e        *env
	b        *shellBackend
	pane     string
	screen   string
	statuses []terminal.Status
	deaf     bool
	launches []time.Time
	onLaunch func(n int) // before the n-th launch's process is there
	onPoll   func()      // at each sleep of the manager once a claude runs
}

func newSilentClaudes(t *testing.T, statuses ...terminal.Status) *silentClaudes {
	t.Helper()
	return newSilentClaudesOn(t, terminal.BackendHerdrCore, hcEnvTraits, statuses...)
}

func newSilentClaudesOn(t *testing.T, backend string, tr terminal.Traits, statuses ...terminal.Status) *silentClaudes {
	t.Helper()
	e, b := newShimEnvOn(t, backend, tr)
	e.sleepMoves = true
	c := &silentClaudes{e: e, b: b, statuses: statuses, screen: claudeAtPrompt, pane: e.workspace().Panes[RoleClaude]}
	b.onRun = func(pane, line string) {
		if pane != c.pane || !strings.HasPrefix(strings.TrimLeft(line, " "), "claude ") {
			return
		}
		n := len(c.launches)
		c.launches = append(c.launches, e.clock.Now())
		if c.onLaunch != nil {
			c.onLaunch(n)
		}
		c.run(firstClaude+n, "claude")
		show(b, pane, c.screen)
		if n < len(c.statuses) && c.statuses[n] != "" {
			b.SetStatus(pane, KindClaude, c.statuses[n])
		}
	}
	e.onSleep = func() {
		if c.onPoll != nil && c.leader() != 0 {
			c.onPoll()
		}
	}
	b.OnInput(func(pane string, typed []string) {
		if pane == c.pane && len(typed) > 0 && strings.HasPrefix(typed[0], "paste:") {
			b.SetStatus(pane, KindClaude, terminal.StatusWorking)
		}
	})
	e.sigs.on = func(pid int, _ syscall.Signal) error {
		if !c.deaf && pid == c.leader() {
			b.SetForeground(c.pane)
			b.SetStatus(c.pane, "", "")
		}
		return nil
	}
	e.run.Rules = append(e.run.Rules, execx.Rule{Prefix: []string{"ps"}, Fn: func(execx.Cmd) (execx.Result, error) {
		out := ""
		for _, pane := range []string{c.pane, store.Deref(e.session(RoleJudge).HerdrPaneID)} {
			pi, err := b.Fake.Process(e.ctx, pane)
			if err != nil {
				return execx.Result{}, err
			}
			out += fmt.Sprintf("%d 1 %d Ss Sat Oct  3 11:00:00 2026 /bin/zsh\n", pi.ShellPID, pi.ShellPID)
			if g := pi.ForegroundGroup; g != pi.ShellPID {
				out += fmt.Sprintf("%d %d %d S+ Sat Oct  3 12:00:01 2026 /usr/bin/agent\n", g, pi.ShellPID, g)
			}
		}
		return execx.Result{Stdout: []byte(out)}, nil
	}})
	return c
}

// run puts a process in the pane's foreground.
func (c *silentClaudes) run(pid int, argv0 string) {
	c.b.SetForeground(c.pane, terminal.Proc{PID: pid, Name: "2.1.336", Argv: []string{argv0}})
}

// leader is the pid that leads the review's pane now, 0 for its shell.
func (c *silentClaudes) leader() int {
	c.e.t.Helper()
	pi, err := c.b.Fake.Process(c.e.ctx, c.pane)
	if err != nil {
		c.e.t.Fatal(err)
	}
	if pi.ForegroundGroup == pi.ShellPID {
		return 0
	}
	return pi.ForegroundGroup
}

func (c *silentClaudes) start(resume string) error {
	return c.e.m.StartAgent(c.e.ctx, c.e.pr, c.e.spec(RoleClaude), c.pane, resume)
}

// ended checks that the start sent one SIGTERM to each of pids, in order, and
// pressed no key.
func (c *silentClaudes) ended(pids ...int) {
	c.e.t.Helper()
	var got []int
	for _, s := range c.e.sigs.all() {
		if s.sig != syscall.SIGTERM {
			c.e.t.Fatalf("signal %v to %d, want SIGTERM alone", s.sig, s.pid)
		}
		got = append(got, s.pid)
	}
	if keys := keysPressed(c.b, c.pane); !slices.Equal(got, pids) || slices.Contains(keys, "ctrl+c") || slices.Contains(keys, "/") {
		c.e.t.Fatalf("signals to %v, keys %q; want SIGTERM to %v and no quit's key", got, keys, pids)
	}
}

// rows are the states of the review's sessions, oldest first.
func (c *silentClaudes) rows() []string {
	c.e.t.Helper()
	var out []string
	for _, s := range c.e.sessions() {
		if s.Role == string(RoleClaude) {
			out = append(out, s.State)
		}
	}
	return out
}

func (c *silentClaudes) observe() {
	c.e.t.Helper()
	if _, err := c.e.m.Observe(c.e.ctx); err != nil {
		c.e.t.Error(err)
	}
}

// observedOnce has one observe pass see the first claude, 5 s after its launch
// at least: it makes the starting row live.
func (c *silentClaudes) observedOnce() {
	done := false
	c.onPoll = func() {
		if !done && len(c.launches) == 1 && c.e.clock.Now().Sub(c.launches[0]) >= 5*time.Second {
			done = true
			c.observe()
			if got := c.e.session(RoleClaude).State; got != store.SessionLive {
				c.e.t.Errorf("the pass left the row %s, want live", got)
			}
		}
	}
}

// Claude Code asks its terminal once, as it starts, whether it takes a
// status; without a reply it reports none for life, and herdr-core types only
// into an agent that reports itself at rest. The start ends that one process
// with one SIGTERM and no key and starts once more with the same arguments,
// and one event says so.
func TestASilentStartIsEndedAndStartedOnceMore(t *testing.T) {
	for _, resume := range []string{"", claudeSID} {
		c := newSilentClaudes(t, "", terminal.StatusIdle)
		if err := c.start(resume); err != nil {
			t.Fatal(err)
		}
		c.ended(firstClaude)
		var lines []string
		for _, in := range c.b.Typed(c.pane) {
			if strings.HasPrefix(in, "run:") {
				lines = append(lines, in)
			}
		}
		if len(lines) != 2 || lines[0] != lines[1] || strings.Contains(lines[1], claudeSID) != (resume != "") || c.leader() != firstClaude+1 {
			t.Fatalf("launch lines %q, pid %d leads; want the same line twice (resume %q)", lines, c.leader(), resume)
		}
		s := c.e.session(RoleClaude)
		if s.State != store.SessionLive || store.Deref(s.AgentStatus) != "idle" || store.Deref(s.ResumedFrom) != resume || len(c.rows()) != 1 {
			t.Fatalf("session %+v, rows %v; want one, live and idle", s, c.rows())
		}
		evs := c.e.eventsOf(EventSilentRestart)
		if len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"role":"claude-review"`) || !strings.Contains(string(evs[0].Data), `"waited_seconds":30`) {
			t.Fatalf("events %+v, want one with the role and the seconds waited", evs)
		}
		if _, err := c.e.m.Prompt(c.e.ctx, c.e.pr, RoleClaude, store.RunInitial, "/code-review https://x high"); err != nil {
			t.Fatalf("the prompt after the second start: %v", err)
		}
	}
}

// Silent twice, the start fails with words of its own, each process ended and
// the pane its shell: there is no third.
func TestAStartSilentTwiceFailsAndLeavesItsShell(t *testing.T) {
	c := newSilentClaudes(t)
	if err := c.start(""); !errors.Is(err, ErrNeverReported) {
		t.Fatalf("StartAgent = %v, want ErrNeverReported", err)
	}
	c.ended(firstClaude, firstClaude+1)
	if c.leader() != 0 || len(c.e.eventsOf(EventSilentRestart)) != 1 {
		t.Fatalf("pid %d leads, %d events; want the shell and one", c.leader(), len(c.e.eventsOf(EventSilentRestart)))
	}
}

// The row a start silent twice leaves ends as the one of any failed start: a
// pass leaves it starting, Recover too, the next start takes it, and the PR's
// park retires it.
func TestARowLeftByASilentStartEndsAsAnyFailedStarts(t *testing.T) {
	for name, fail := range map[string]func(c *silentClaudes){
		"silent twice, seen by a pass": func(c *silentClaudes) { c.observedOnce() },
		"ended in its startup": func(c *silentClaudes) {
			c.b.onRead = func(pane string) {
				if pane == c.pane && len(c.launches) == 1 {
					c.b.SetForeground(pane)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, next := range []string{"start", "park"} {
				c := newSilentClaudes(t)
				fail(c)
				if err := c.start(""); err == nil {
					t.Fatal("StartAgent = nil, want a failed start")
				}
				c.e.clock.Add(time.Minute)
				c.observe()
				got, err := c.e.m.Recover(c.e.ctx, c.e.pr)
				if err != nil || !slices.Equal(c.rows(), []string{store.SessionStarting}) {
					t.Fatalf("rows %v after a pass and Recover (%+v, %v), want it starting", c.rows(), got, err)
				}
				want := store.SessionLive
				if next == "start" {
					c.b.onRead, c.statuses = nil, slices.Repeat([]terminal.Status{terminal.StatusIdle}, 9)
					err = c.start("")
				} else {
					want, err = store.SessionClosed, c.e.m.Park(c.e.ctx, c.e.pr)
				}
				if err != nil || !slices.Equal(c.rows(), []string{want}) {
					t.Fatalf("rows %v after the next %s (%v), want it %s", c.rows(), next, err, want)
				}
			}
		})
	}
}

// A process that ignores the signal fails the start, with no second one over
// it.
func TestASilentStartThatIgnoresTheSignalFailsBusy(t *testing.T) {
	c := newSilentClaudes(t)
	c.deaf = true
	if err := c.start(""); !errors.Is(err, ErrBusy) || errors.Is(err, ErrNeverReported) {
		t.Fatalf("StartAgent = %v, want ErrBusy alone", err)
	}
	c.ended(firstClaude)
	if len(c.launches) != 1 || len(c.e.eventsOf(EventSilentRestart)) != 0 {
		t.Fatalf("%d launches, want one and no event", len(c.launches))
	}
}

// A healthy agent that reports late is waited for: no signal, and the start
// takes what it reported.
func TestAReportAt20SecondsIsUsed(t *testing.T) {
	c := newSilentClaudes(t)
	reported := false
	c.onPoll = func() {
		if !reported && c.e.clock.Now().Sub(c.launches[0]) >= 20*time.Second {
			reported = true
			c.b.SetStatus(c.pane, KindClaude, terminal.StatusIdle)
		}
	}
	if err := c.start(""); err != nil {
		t.Fatal(err)
	}
	c.ended()
	if s := c.e.session(RoleClaude); !reported || len(c.launches) != 1 || store.Deref(s.AgentStatus) != "idle" {
		t.Fatalf("reported %t, %d launches, status %q; want the late report used", reported, len(c.launches), store.Deref(s.AgentStatus))
	}
}

// Without one of the proofs, nothing is signalled and the start goes on as
// before: a dialog, a screen with no composer, one that cannot be read,
// another program or another process in the foreground, a pid that went to
// another process, no process table.
func TestASilentStartWithoutItsProofsGetsNoSignal(t *testing.T) {
	const loginMenu = " Select login method:\n\n ❯ 1. Claude account with subscription\n   2. Anthropic Console account\n"
	late := func(c *silentClaudes, do func()) {
		c.observedOnce()
		seen := c.onPoll
		c.onPoll = func() {
			seen()
			if c.e.clock.Now().Sub(c.launches[0]) >= 10*time.Second {
				do()
			}
		}
	}
	ps := func(c *silentClaudes, fn func(out string) (execx.Result, error)) {
		for i := range c.e.run.Rules {
			if r := &c.e.run.Rules[i]; r.Prefix[0] == "ps" {
				was := r.Fn
				r.Fn = func(cmd execx.Cmd) (execx.Result, error) {
					res, _ := was(cmd)
					return fn(string(res.Stdout))
				}
			}
		}
	}
	for name, set := range map[string]func(c *silentClaudes){
		"a trust dialog":  func(c *silentClaudes) { c.screen = claudeTrustScreen },
		"another dialog":  func(c *silentClaudes) { late(c, func() { show(c.b, c.pane, codexHooksScreen) }) },
		"no composer":     func(c *silentClaudes) { c.screen = loginMenu },
		"another program": func(c *silentClaudes) { late(c, func() { c.run(firstClaude, "vim") }) },
		"another process": func(c *silentClaudes) { late(c, func() { c.run(firstClaude+50, "claude") }) },
		"a report at the last look": func(c *silentClaudes) {
			c.b.onRead = func(pane string) {
				if pane == c.pane && c.e.clock.Now().Sub(c.launches[0]) >= reportWait {
					c.b.SetStatus(pane, KindClaude, terminal.StatusIdle)
				}
			}
		},
		"a reused pid": func(c *silentClaudes) {
			reads := 0
			ps(c, func(out string) (execx.Result, error) {
				if reads++; reads > 1 {
					out = strings.Replace(out, "12:00:01", "12:00:20", 1)
				}
				return execx.Result{Stdout: []byte(out)}, nil
			})
		},
		"no process table": func(c *silentClaudes) {
			ps(c, func(string) (execx.Result, error) { return execx.Result{}, errors.New("no ps") })
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newSilentClaudes(t)
			set(c)
			if err := c.start(""); err != nil {
				t.Fatal(err)
			}
			c.ended()
			if len(c.launches) != 1 || !slices.Equal(c.rows(), []string{store.SessionLive}) {
				t.Fatalf("%d launches, rows %v; want the one start, live", len(c.launches), c.rows())
			}
		})
	}
}

// farPanes is a shim whose panes run on another machine: "far/p1" is its p1.
type farPanes struct{ *herdrshim.Shim }

func (f farPanes) PaneGet(ctx context.Context, pane string) (herdr.Pane, error) {
	return f.Shim.PaneGet(ctx, strings.TrimPrefix(pane, "far/"))
}

func (f farPanes) PaneProcessInfo(ctx context.Context, pane string) (herdr.ProcessInfo, error) {
	return f.Shim.PaneProcessInfo(ctx, strings.TrimPrefix(pane, "far/"))
}

// The pids of a terminal of another machine are other processes here: none is
// ever proven.
func TestASilentClaudeOfAnotherMachineIsNoProcessHere(t *testing.T) {
	c := newSilentClaudes(t)
	c.run(firstClaude, "claude")
	c.e.m.d.Herdr = farPanes{c.e.m.d.Herdr.(*herdrshim.Shim)}
	if p := c.e.m.silentProcess(c.e.ctx, c.pane, KindClaude); p.PID != firstClaude {
		t.Fatalf("the process here = %+v, want the claude", p)
	}
	if p := c.e.m.silentProcess(c.e.ctx, "far/"+c.pane, KindClaude); p.PID != 0 {
		t.Fatalf("the process of another machine's pane = %+v, want none", p)
	}
}

// Codex, and a claude on a backend that types into an agent of any status, are
// neither waited for nor signalled.
func TestOnlyASilentClaudeOnHerdrCoreIsWaitedFor(t *testing.T) {
	c := newSilentClaudesOn(t, terminal.BackendRex, rexEnvTraits)
	began := c.e.clock.Now()
	if err := c.start(""); err != nil {
		t.Fatal(err)
	}
	if took := c.e.clock.Now().Sub(began); took > 10*time.Second {
		t.Fatalf("the start on Rex took %s, want no wait for a report", took)
	}
	c.ended()

	c = newSilentClaudes(t)
	judge := c.e.session(RoleJudge)
	pane := store.Deref(judge.HerdrPaneID)
	c.b.onRun = func(p, line string) {
		if p == pane && strings.HasPrefix(strings.TrimLeft(line, " "), "codex ") {
			c.b.SetForeground(p, terminal.Proc{PID: 8100, Name: "codex"})
			show(c.b, p, codexIdleScreen)
		}
	}
	began = c.e.clock.Now()
	if err := c.e.m.StartAgent(c.e.ctx, c.e.pr, c.e.spec(RoleJudge), pane, ""); err != nil {
		t.Fatal(err)
	}
	if took := c.e.clock.Now().Sub(began); took > 10*time.Second || len(c.e.sigs.all()) != 0 {
		t.Fatalf("the codex start took %s with signals %v, want no wait and none", took, c.e.sigs.all())
	}
}

// Whatever looks at the row between the two launches, the second start works:
// a row the silent process made live goes back to starting once its shell is
// back, so no look over the empty pane loses it; a row a look lost before that
// stays lost, and the second start makes a new one.
func TestALookBetweenTheTwoStartsDoesNotFailTheSecond(t *testing.T) {
	for _, tc := range []struct {
		name string
		seen bool // a pass saw the silent process: its row is live
		look func(c *silentClaudes)
		lost bool // the look comes before the row went back
		rows []string
	}{
		{"a starting row, a pass during the second launch", false, (*silentClaudes).observe, false, []string{store.SessionLive}},
		{"a live row, a pass before the second start", true, (*silentClaudes).observe, true, []string{store.SessionLost, store.SessionLive}},
		{"a live row, a pass during the second launch", true, (*silentClaudes).observe, false, []string{store.SessionLive}},
		{"a live row, the SessionEnd hook during the second launch", true, func(c *silentClaudes) {
			c.e.m.Wake(c.e.ctx, agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: agenthooks.NameSessionEnd,
				SessionID: claudeSID, PaneKey: store.Deref(c.e.session(RoleClaude).AgentName)})
		}, false, []string{store.SessionLive}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSilentClaudes(t, "", terminal.StatusIdle)
			if tc.seen {
				c.observedOnce()
			}
			looked := false
			look := func() { looked = true; tc.look(c) }
			if tc.lost {
				end := c.e.sigs.on
				c.e.sigs.on = func(pid int, sig syscall.Signal) error {
					err := end(pid, sig)
					look()
					return err
				}
			} else {
				c.onLaunch = func(n int) {
					if n == 1 {
						look()
					}
				}
			}
			if err := c.start(""); err != nil {
				t.Fatal(err)
			}
			if !looked || !slices.Equal(c.rows(), tc.rows) || c.leader() != firstClaude+1 {
				t.Fatalf("looked %t, rows %v, pid %d leads; want %v and the second process", looked, c.rows(), c.leader(), tc.rows)
			}
		})
	}
}

// A pass whose snapshot still shows the silent process, but arrives after its
// row went back to starting, does not make the row live again.
func TestAnOlderSnapshotAfterTheResetLeavesTheRowStarting(t *testing.T) {
	c := newSilentClaudes(t, "", terminal.StatusIdle)
	c.observedOnce()
	seen := c.onPoll
	var snap herdr.Snapshot
	var at time.Time
	c.onPoll = func() {
		seen()
		if len(c.launches) == 1 {
			var err error
			if snap, err = c.e.m.d.Herdr.Snapshot(c.e.ctx); err != nil {
				t.Error(err)
			}
			at = c.e.clock.Now()
		}
	}
	state := ""
	c.onLaunch = func(n int) {
		if n != 1 {
			return
		}
		if _, err := c.e.m.ObserveSnapshotAt(c.e.ctx, snap, at.Add(-time.Second)); err != nil {
			t.Error(err)
		}
		state = c.e.session(RoleClaude).State
		c.observe() // it would lose a live row
	}
	if err := c.start(""); err != nil {
		t.Fatal(err)
	}
	if _, listed := snap.AgentByName(store.Deref(c.e.session(RoleClaude).AgentName)); !listed || state != store.SessionStarting || len(c.rows()) != 1 {
		t.Fatalf("the old snapshot lists the agent: %t, the row then %q, rows %v; want it starting, one row", listed, state, c.rows())
	}
}

// The first process's SessionStart waits for a transcript it will never
// write: it goes with the process, and the second one's id is recorded.
func TestTheSecondProcessesConversationIsRecorded(t *testing.T) {
	const firstID, secondID = "0a1b2c3d-0000-4000-8000-0000000000a1", "0a1b2c3d-0000-4000-8000-0000000000a2"
	c := newSilentClaudes(t, "", terminal.StatusIdle)
	c.e.claudeTranscript()
	hook := func(name, id string) {
		c.e.m.Wake(c.e.ctx, agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: name, SessionID: id,
			PaneKey: store.Deref(c.e.session(RoleClaude).AgentName), Source: "startup"})
	}
	pending := false
	c.onPoll = func() {
		if !pending && len(c.launches) == 1 {
			hook(agenthooks.NameSessionStart, firstID)
			_, pending = c.e.m.hookIDs[c.e.session(RoleClaude).ID]
		}
	}
	if err := c.start(""); err != nil {
		t.Fatal(err)
	}
	hook(agenthooks.NameSessionStart, secondID)
	c.e.sessionFile(claudeProject, secondID, secondID, slotCwd)
	c.e.clock.Add(time.Second)
	hook(agenthooks.NameStop, secondID)
	if got := store.Deref(c.e.session(RoleClaude).SessionID); !pending || got != secondID {
		t.Fatalf("the first id waited: %t; session_id %q, want the second process's", pending, got)
	}
}

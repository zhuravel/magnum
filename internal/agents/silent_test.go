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
	losses   int         // the review's losses the passes returned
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
	c.signalled(pids...)
	if keys := keysPressed(c.b, c.pane); len(keys) != 0 {
		c.e.t.Fatalf("keys %q, want none", keys)
	}
}

// signalled checks that the start sent one SIGTERM to each of pids, in order,
// and nothing else.
func (c *silentClaudes) signalled(pids ...int) {
	c.e.t.Helper()
	var got []int
	for _, s := range c.e.sigs.all() {
		if s.sig != syscall.SIGTERM {
			c.e.t.Fatalf("signal %v to %d, want SIGTERM alone", s.sig, s.pid)
		}
		got = append(got, s.pid)
	}
	if !slices.Equal(got, pids) {
		c.e.t.Fatalf("signals to %v, want SIGTERM to %v", got, pids)
	}
}

// hook is hook event name of conversation id from the review's pane, sent by
// the claude that runs as pid (0: its hook ran after it ended, and names no
// ancestor).
func (c *silentClaudes) hook(name, id string, pid int) {
	c.e.t.Helper()
	ev := agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: name, SessionID: id,
		PaneKey: store.Deref(c.e.session(RoleClaude).AgentName)}
	if name == agenthooks.NameSessionStart {
		ev.Source = "startup"
	}
	if pid != 0 {
		ev.Ancestors = []int{pid + 1000, pid, paneShell(c.e.t, c.b, c.pane)}
	}
	c.e.m.Wake(c.e.ctx, ev)
}

// at has do run once, at the first sleep of the manager d or more after the
// first launch, after what onPoll does already.
func (c *silentClaudes) at(d time.Duration, do func()) {
	was, done := c.onPoll, false
	c.onPoll = func() {
		if was != nil {
			was()
		}
		if !done && len(c.launches) == 1 && c.e.clock.Now().Sub(c.launches[0]) >= d {
			done = true
			do()
		}
	}
}

// ps has fn answer each read of the process table, given its number (the
// first is 1) and the table.
func (c *silentClaudes) ps(fn func(read int, out string) (string, error)) {
	for i := range c.e.run.Rules {
		if r := &c.e.run.Rules[i]; r.Prefix[0] == "ps" {
			was, reads := r.Fn, 0
			r.Fn = func(cmd execx.Cmd) (execx.Result, error) {
				res, _ := was(cmd)
				reads++
				out, err := fn(reads, string(res.Stdout))
				return execx.Result{Stdout: []byte(out)}, err
			}
		}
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
	obs, err := c.e.m.Observe(c.e.ctx)
	if err != nil {
		c.e.t.Error(err)
	}
	for _, o := range obs {
		if o.Kind == ObsLost && o.Role == RoleClaude {
			c.losses++
		}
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
		c.at(10*time.Second, do)
	}
	// during has do happen while the process table is read for the nth time:
	// 1 is the launch's, 2 the proof's, 3 the last look's, right before the
	// signal and after the row went back to starting.
	during := func(c *silentClaudes, n int, do func()) {
		c.ps(func(read int, out string) (string, error) {
			if read == n {
				do()
			}
			return out, nil
		})
	}
	slowly := func(c *silentClaudes, do func()) { during(c, 2, do) }
	unread := func(c *silentClaudes, n int) {
		f := &failingGet{Shim: c.e.m.d.Herdr.(*herdrshim.Shim)}
		c.e.m.d.Herdr = f
		during(c, n, func() { f.err = errors.New("no answer") })
	}
	atLastLook := func(c *silentClaudes, do func()) {
		c.observedOnce()
		during(c, 3, func() {
			if got := c.e.session(RoleClaude).State; got != store.SessionStarting {
				t.Errorf("the row is %s at the last look, want it starting already", got)
			}
			do()
		})
	}
	reports := []string{"a report at the last look", "a report during the process table", "a report right before the signal"} // and the start uses it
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
		"a report during the process table": func(c *silentClaudes) {
			slowly(c, func() { c.b.SetStatus(c.pane, KindClaude, terminal.StatusIdle) })
		},
		"a report right before the signal": func(c *silentClaudes) {
			atLastLook(c, func() { c.b.SetStatus(c.pane, KindClaude, terminal.StatusIdle) })
		},
		"a prompt right before the signal": func(c *silentClaudes) {
			atLastLook(c, func() { c.hook(agenthooks.NameUserPromptSubmit, claudeSID, firstClaude) })
		},
		"a turn right before the signal": func(c *silentClaudes) {
			atLastLook(c, func() { show(c.b, c.pane, rawComposerScreen(t)) })
		},
		"another process right before the signal": func(c *silentClaudes) {
			c.ps(func(read int, out string) (string, error) {
				if read > 2 {
					out = strings.Replace(out, "12:00:01", "12:00:40", 1)
				}
				return out, nil
			})
		},
		"a status that cannot be read":                         func(c *silentClaudes) { unread(c, 2) },
		"a status that cannot be read right before the signal": func(c *silentClaudes) { unread(c, 3) },
		"a dialog during the process table":                    func(c *silentClaudes) { slowly(c, func() { show(c.b, c.pane, codexHooksScreen) }) },
		"a turn during the process table":                      func(c *silentClaudes) { slowly(c, func() { show(c.b, c.pane, rawComposerScreen(t)) }) },
		"a turn on its screen":                                 func(c *silentClaudes) { late(c, func() { show(c.b, c.pane, rawComposerScreen(t)) }) },
		"a prompt its hooks named": func(c *silentClaudes) {
			late(c, func() { c.hook(agenthooks.NameUserPromptSubmit, claudeSID, firstClaude) })
		},
		"a turn its hooks saw end": func(c *silentClaudes) {
			late(c, func() {
				c.hook(agenthooks.NameUserPromptSubmit, claudeSID, firstClaude)
				c.hook(agenthooks.NameStop, claudeSID, firstClaude)
			})
		},
		"a reused pid": func(c *silentClaudes) {
			c.ps(func(read int, out string) (string, error) {
				if read > 1 {
					out = strings.Replace(out, "12:00:01", "12:00:20", 1)
				}
				return out, nil
			})
		},
		"no process table": func(c *silentClaudes) {
			c.ps(func(int, string) (string, error) { return "", errors.New("no ps") })
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newSilentClaudes(t)
			set(c)
			if err := c.start(""); err != nil {
				t.Fatal(err)
			}
			if c.signalled(); name != "a trust dialog" { // whose answer types keys
				c.ended()
			}
			if len(c.launches) != 1 || !slices.Equal(c.rows(), []string{store.SessionLive}) {
				t.Fatalf("%d launches, rows %v; want the one start, live", len(c.launches), c.rows())
			}
			if st := store.Deref(c.e.session(RoleClaude).AgentStatus); slices.Contains(reports, name) && st != "idle" {
				t.Fatalf("status %q, want the report's", st)
			}
		})
	}
}

// failingGet is a shim whose PaneGet fails with err once it is set.
type failingGet struct {
	*herdrshim.Shim
	err error
}

func (f *failingGet) PaneGet(ctx context.Context, pane string) (herdr.Pane, error) {
	if f.err != nil {
		return herdr.Pane{}, f.err
	}
	return f.Shim.PaneGet(ctx, pane)
}

// A pane that goes away in the wait ends it: the start fails with that, and
// writes no live row for a pane that does not exist.
func TestAPaneGoneInTheWaitFailsItsStart(t *testing.T) {
	c := newSilentClaudes(t)
	f := &failingGet{Shim: c.e.m.d.Herdr.(*herdrshim.Shim)}
	c.e.m.d.Herdr = f
	c.at(20*time.Second, func() {
		f.err = &herdr.Error{Method: "pane.get", Code: herdr.CodePaneNotFound, Message: "no such pane"}
	})
	if err := c.start(""); !herdr.IsCode(err, herdr.CodePaneNotFound) || errors.Is(err, ErrNeverReported) {
		t.Fatalf("StartAgent = %v, want pane_not_found", err)
	}
	c.ended()
	if took := c.e.clock.Now().Sub(c.launches[0]); took > 25*time.Second || !slices.Equal(c.rows(), []string{store.SessionStarting}) {
		t.Fatalf("the start ended after %s, rows %v; want at once, and no live row", took, c.rows())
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

// Whatever looks at the row between the signal and the second launch, the
// second start works on the same row, which keeps its pane's environment, and
// no look says that the session is lost: a caller would recover the role and
// quit the second process.
func TestALookBetweenTheTwoStartsDoesNotFailTheSecond(t *testing.T) {
	ended := func(c *silentClaudes) { c.hook(agenthooks.NameSessionEnd, claudeSID, 0) }
	for _, tc := range []struct {
		name                 string
		seen                 bool // a pass saw the silent process: its row is live
		dying, ended, launch func(c *silentClaudes)
	}{
		{name: "a starting row, a pass during the second launch", launch: (*silentClaudes).observe},
		{name: "a live row, a pass over the shell", seen: true, ended: (*silentClaudes).observe},
		{name: "a live row, the SessionEnd hook over the shell", seen: true, ended: ended},
		{name: "a live row, a pass during the second launch", seen: true, launch: (*silentClaudes).observe},
		{name: "a live row, the SessionEnd hook during the second launch", seen: true, launch: ended},
		{name: "a pass that sees the dying process, one over the shell", seen: true, dying: (*silentClaudes).observe, ended: (*silentClaudes).observe},
		{name: "a pass that sees the dying process, the SessionEnd hook over the shell", dying: (*silentClaudes).observe, ended: ended},
		{name: "a pass that sees the dying process, a late one during the second launch", dying: (*silentClaudes).observe, launch: func(c *silentClaudes) {
			c.e.clock.Add(LostGrace + time.Second)
			c.observe()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSilentClaudes(t, "", terminal.StatusIdle)
			if tc.seen {
				c.observedOnce()
			}
			row, looks := c.e.session(RoleClaude).ID, 0
			look := func(do func(*silentClaudes)) {
				if do != nil {
					looks++
					do(c)
				}
			}
			end := c.e.sigs.on
			c.e.sigs.on = func(pid int, sig syscall.Signal) error {
				look(tc.dying)
				err := end(pid, sig)
				look(tc.ended)
				return err
			}
			c.onLaunch = func(n int) {
				if n == 1 {
					look(tc.launch)
				}
			}
			if err := c.start(""); err != nil {
				t.Fatal(err)
			}
			c.observe() // it returns what the hooks' looks saw
			if s := c.e.session(RoleClaude); looks == 0 || !slices.Equal(c.rows(), []string{store.SessionLive}) || s.ID != row || c.leader() != firstClaude+1 {
				t.Fatalf("%d looks, rows %v, session %d, pid %d leads; want session %d alone, live, and the second process", looks, c.rows(), s.ID, c.leader(), row)
			}
			if c.losses != 0 {
				t.Fatalf("%d losses, want none", c.losses)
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
	pending := false
	c.onPoll = func() {
		if !pending && len(c.launches) == 1 {
			c.hook(agenthooks.NameSessionStart, firstID, firstClaude)
			_, pending = c.e.m.hookIDs[c.e.session(RoleClaude).ID]
		}
	}
	if err := c.start(""); err != nil {
		t.Fatal(err)
	}
	c.hook(agenthooks.NameSessionStart, firstID, firstClaude) // late: its process is gone
	c.hook(agenthooks.NameSessionStart, secondID, firstClaude+1)
	c.e.sessionFile(claudeProject, secondID, secondID, slotCwd)
	c.e.clock.Add(time.Second)
	c.hook(agenthooks.NameStop, secondID, firstClaude+1)
	if got := store.Deref(c.e.session(RoleClaude).SessionID); !pending || got != secondID {
		t.Fatalf("the first id waited: %t; session_id %q, want the second process's", pending, got)
	}
}

// The id of a process that reports right before the signal is kept: it stays,
// and its transcript comes with its first turn.
func TestAReportRightBeforeTheSignalKeepsTheConversation(t *testing.T) {
	const id = "0a1b2c3d-0000-4000-8000-0000000000a1"
	c := newSilentClaudes(t)
	c.e.claudeTranscript()
	named := false
	c.onPoll = func() {
		if !named && len(c.launches) == 1 {
			c.hook(agenthooks.NameSessionStart, id, firstClaude)
			named = true
		}
	}
	c.ps(func(read int, out string) (string, error) {
		if read == 3 {
			c.b.SetStatus(c.pane, KindClaude, terminal.StatusIdle)
		}
		return out, nil
	})
	if err := c.start(""); err != nil {
		t.Fatal(err)
	}
	c.e.sessionFile(claudeProject, id, id, slotCwd)
	c.e.clock.Add(time.Second)
	c.hook(agenthooks.NameStop, id, firstClaude)
	_, waits := c.e.m.hookIDs[c.e.session(RoleClaude).ID]
	if got := store.Deref(c.e.session(RoleClaude).SessionID); !named || got != id || waits || len(c.launches) != 1 {
		t.Fatalf("session_id %q after %d launches (named %t, waits %t), want the live process's", got, len(c.launches), named, waits)
	}
}

// Both processes of a resumed session run the same conversation: a late
// SessionEnd of the ended one leaves the second one's proof, which its park
// needs.
func TestALateHookOfTheEndedProcessLeavesTheSecondsProof(t *testing.T) {
	c := newSilentClaudes(t, "", terminal.StatusIdle)
	if err := c.start(claudeSID); err != nil {
		t.Fatal(err)
	}
	c.hook(agenthooks.NameSessionStart, claudeSID, firstClaude+1)
	proof := func() paneConversation {
		p, ok := c.e.m.paneConversation(c.e.ctx, c.e.session(RoleClaude).ID)
		if !ok {
			t.Fatal("the second process has no proof")
		}
		return p
	}
	want := proof()
	c.hook(agenthooks.NameSessionEnd, claudeSID, firstClaude)
	if got := proof(); want.Void || want.Group != firstClaude+1 || got != want {
		t.Fatalf("proof %+v after the late hook, want %+v", got, want)
	}
}

// An agent the signal did not end is still the session's: its hooks count.
func TestTheHooksOfAProcessThatStaysCount(t *testing.T) {
	for name, set := range map[string]func(c *silentClaudes){
		"it ignores the signal": func(c *silentClaudes) { c.deaf = true },
		"the signal fails":      func(c *silentClaudes) { c.e.sigs.on = func(int, syscall.Signal) error { return syscall.EPERM } },
	} {
		c := newSilentClaudes(t)
		set(c)
		if err := c.start(""); err == nil || errors.Is(err, ErrNeverReported) {
			t.Fatalf("%s: StartAgent = %v, want a failure of its own", name, err)
		}
		c.hook(agenthooks.NameUserPromptSubmit, claudeSID, firstClaude)
		if st := c.e.m.hookStateOf(c.e.session(RoleClaude).ID); st != HookWorking || len(c.launches) != 1 {
			t.Fatalf("%s: the hooks' state %q after %d launches, want working after one", name, st, len(c.launches))
		}
	}
}

// The 30 s count from the first look that shows the composer, 60 s at most in
// all: a resume that loads for long has its time to report, and one whose
// composer comes too late for that is left as it is.
func TestTheWaitForAReportCountsFromTheComposer(t *testing.T) {
	for _, tc := range []struct {
		composer time.Duration // after the launch; the composer gate waits 30 s first
		ended    bool
	}{{40 * time.Second, true}, {55 * time.Second, true}, {75 * time.Second, false}, {time.Hour, false}} {
		c := newSilentClaudes(t, "", terminal.StatusIdle)
		c.screen = "  Resuming the conversation\n"
		var shown, signalled time.Time
		c.at(tc.composer, func() {
			c.screen, shown = claudeAtPrompt, c.e.clock.Now()
			show(c.b, c.pane, c.screen)
		})
		end := c.e.sigs.on
		c.e.sigs.on = func(pid int, sig syscall.Signal) error {
			signalled = c.e.clock.Now()
			return end(pid, sig)
		}
		if err := c.start(""); err != nil {
			t.Fatal(err)
		}
		if !tc.ended {
			c.ended()
			if took := c.e.clock.Now().Sub(c.launches[0]); took > CodexReadyTimeout+reportLimit+10*time.Second {
				t.Fatalf("composer at %s: the start took %s, want the wait bounded", tc.composer, took)
			}
			continue
		}
		c.ended(firstClaude)
		if after := signalled.Sub(shown); after < reportWait || after > reportWait+5*time.Second {
			t.Fatalf("composer at %s: the signal came %s after it, want %s", tc.composer, after, reportWait)
		}
	}
}

// A process that ends in the wait is a failed start, its row still there for
// the next one and not lost, never a live session over a shell.
func TestAClaudeThatEndsInTheWaitFailsItsStart(t *testing.T) {
	c := newSilentClaudes(t)
	c.observedOnce()
	c.at(20*time.Second, func() { c.b.SetForeground(c.pane) })
	err := c.start("")
	if !herdr.IsCode(err, herdr.CodeAgentNotFound) || errors.Is(err, ErrNeverReported) {
		t.Fatalf("StartAgent = %v, want agent_not_found: it ended in its startup", err)
	}
	c.ended()
	c.e.clock.Add(time.Minute)
	c.observe()
	if len(c.launches) != 1 || !slices.Equal(c.rows(), []string{store.SessionStarting}) || c.losses != 0 {
		t.Fatalf("%d launches, rows %v, %d losses; want one, starting, none", len(c.launches), c.rows(), c.losses)
	}
}

// Without Deps.Signal nothing could end the agent, so it is not waited for.
func TestAManagerWithNoSignalDoesNotWait(t *testing.T) {
	c := newSilentClaudes(t)
	c.e.m.d.Signal = nil
	began := c.e.clock.Now()
	if err := c.start(""); err != nil {
		t.Fatal(err)
	}
	if took := c.e.clock.Now().Sub(began); took > 10*time.Second {
		t.Fatalf("the start took %s, want no wait", took)
	}
}

// boundReads is a shim that notes the reads whose context has no deadline
// within the wait's bound, from watch on.
type boundReads struct {
	*herdrshim.Shim
	watch   bool
	reads   int
	unbound []string
}

func (b *boundReads) note(ctx context.Context, method string) {
	if !b.watch {
		return
	}
	b.reads++
	if at, ok := ctx.Deadline(); !ok || time.Until(at) > reportLimit {
		b.unbound = append(b.unbound, method)
	}
}

func (b *boundReads) PaneGet(ctx context.Context, pane string) (herdr.Pane, error) {
	b.note(ctx, "PaneGet")
	return b.Shim.PaneGet(ctx, pane)
}

func (b *boundReads) PaneProcessInfo(ctx context.Context, pane string) (herdr.ProcessInfo, error) {
	b.note(ctx, "PaneProcessInfo")
	return b.Shim.PaneProcessInfo(ctx, pane)
}

func (b *boundReads) AgentRead(ctx context.Context, name string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	b.note(ctx, "AgentRead")
	return b.Shim.AgentRead(ctx, name, o)
}

// One deadline bounds the polls and the last looks, however slowly the core
// answers each, and a screen that shows no composer ends the looks: the
// process table is not read again.
func TestTheWaitsReadsShareOneDeadline(t *testing.T) {
	for _, dialog := range []bool{false, true} {
		c := newSilentClaudes(t, "", terminal.StatusIdle)
		b := &boundReads{Shim: c.e.m.d.Herdr.(*herdrshim.Shim)}
		c.e.m.d.Herdr = b
		c.at(time.Second, func() { b.watch = true })
		c.at(10*time.Second, func() {
			if dialog {
				show(c.b, c.pane, codexHooksScreen)
			}
		})
		tables := 0
		c.ps(func(read int, out string) (string, error) { tables = read; return out, nil })
		end := c.e.sigs.on
		c.e.sigs.on = func(pid int, sig syscall.Signal) error { b.watch = false; return end(pid, sig) }
		if err := c.start(""); err != nil {
			t.Fatal(err)
		}
		if b.reads < 20 || !dialog && len(b.unbound) != 0 {
			t.Fatalf("%d reads, without the bound: %v", b.reads, b.unbound)
		}
		if dialog && tables != 1 {
			t.Fatalf("%d process tables, want the launch's alone", tables)
		}
	}
}

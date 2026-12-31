package herdrshim_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// Claude Code's own shortcut that stops its background agents, and how the
// fake shows it typed.
var (
	stopAgentsKeys  = []string{"ctrl+x", "ctrl+k", "ctrl+x", "ctrl+k"}
	stopAgentsTyped = []string{"key:ctrl+x", "key:ctrl+k", "key:ctrl+x", "key:ctrl+k"}
	noteTyped       = []string{"paste:Time is up.", "key:enter"}
)

// helped is a rig on herdr-core whose claude is at work with background
// agents: esc ends its turn and leaves them running, so it goes on reporting
// working. onKeys is what it does at the keys that stop them (nil: nothing).
func helped(t *testing.T, onKeys func(r *rig, pane string)) (*rig, string) {
	t.Helper()
	r, pane := prompting(t, hcTraits, terminal.StatusWorking, program{})
	r.fake.OnInput(func(p string, typed []string) {
		if slices.Contains(typed, "key:ctrl+k") && onKeys != nil {
			onKeys(r, p)
		}
	})
	return r, pane
}

func comesTo(st terminal.Status) func(r *rig, pane string) {
	return func(r *rig, pane string) { r.fake.SetStatus(pane, "claude", st) }
}

// tellAll sends the note that stops the background agents too.
func (r *rig) tellAll(n herdrshim.StopNote) (bool, error) {
	n.StopAgents = stopAgentsKeys
	return r.shim.AgentStopPromptPhased(r.ctx, "mg-5-review", "Time is up.", n)
}

// The live case (2026-12-31): a reviewer's turn ended at esc, but Claude
// Code reports working as long as its background agents run, so the note
// that asks to stop them was never typed. An agent still at work 3 s after
// esc gets the note's StopAgents, once and in one call (Claude Code wants
// its second press within 3 s), and the note once it is at rest.
func TestAStopNoteStopsTheBackgroundAgentsThatKeepAnAgentAtWork(t *testing.T) {
	var at time.Duration
	r, pane := helped(t, func(r *rig, p string) {
		at = r.slept()
		r.fake.SetStatus(p, "claude", terminal.StatusDone)
	})
	sent := 0
	stopped, err := r.tellAll(herdrshim.StopNote{Sent: func() { sent++ }})
	if want := slices.Concat([]string{"key:esc"}, stopAgentsTyped, noteTyped); err != nil || !stopped || sent != 1 ||
		!slices.Equal(r.fake.Typed(pane), want) {
		t.Fatalf("the note = %t, %v, sent %d times; typed %q, want %q", stopped, err, sent, r.fake.Typed(pane), want)
	}
	if at < 3*time.Second || at > 4*time.Second {
		t.Fatalf("the keys came %s after esc, want 3 s", at)
	}
	if n := len(slices.DeleteFunc(methods(r.fake.Calls()), func(m string) bool { return m != "Keys" })); n != 2 {
		t.Fatalf("%d Keys calls, want esc's and one with all of the stop's", n)
	}
}

// The agents it stopped wake Claude Code, which may begin a long turn about
// them: an agent still at work 5 s after the keys arrived (they waited 4 s
// here for a person who typed) gets one more esc, which ends that turn, and
// then the note.
func TestAStopNoteEndsTheTurnTheStoppedAgentsBegan(t *testing.T) {
	var keys, esc time.Duration
	r, pane := helped(t, nil)
	r.fake.OnInput(func(p string, typed []string) {
		switch {
		case slices.Contains(typed, "key:ctrl+k"):
			r.clock.advance(4 * time.Second)
			keys = r.slept()
		case slices.Contains(typed, "key:esc") && keys > 0:
			esc = r.slept()
			r.fake.SetStatus(p, "claude", terminal.StatusIdle)
		}
	})
	stopped, err := r.tellAll(herdrshim.StopNote{})
	if want := slices.Concat([]string{"key:esc"}, stopAgentsTyped, []string{"key:esc"}, noteTyped); err != nil || !stopped ||
		!slices.Equal(r.fake.Typed(pane), want) {
		t.Fatalf("the note = %t, %v; typed %q, want %q", stopped, err, r.fake.Typed(pane), want)
	}
	if d := esc - keys; d < 5*time.Second || d > 6*time.Second {
		t.Fatalf("the second esc came %s after the keys arrived, want 5 s", d)
	}
}

// An agent at rest at esc gets no other key, and so does one that reports a
// dialog or nothing after it, and one whose note stops no background agents
// (a nudge). One that works on through every key is given up after the same
// 30 s, each pressed once, nothing typed and an error that names the keys.
func TestAStopNotePressesItsKeysOnlyOnAnAgentStillAtWork(t *testing.T) {
	esc := []string{"key:esc"}
	for _, c := range []struct {
		name  string
		after func(r *rig, pane string)
		plain bool
		want  []string
		code  string
		says  string
	}{
		{"at rest at esc", comesTo(terminal.StatusIdle), false, slices.Concat(esc, noteTyped), "", ""},
		{"a dialog", func(r *rig, p string) { r.fake.SetBlocked(p, "claude", "permission") }, false, esc, herdr.CodeAgentBlocked, ""},
		{"no status", comesTo(""), false, esc, herdr.CodeAgentNotReady, "nothing was typed"},
		{"a note without them", nil, true, esc, herdr.CodeAgentNotReady, "(esc) was pressed, and it did not"},
		{"at work all along", nil, false, slices.Concat(esc, stopAgentsTyped, esc), herdr.CodeAgentNotReady,
			"then the keys that stop its background agents (ctrl+x ctrl+k ctrl+x ctrl+k), and it did not come to rest within 30s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, pane := helped(t, nil)
			if c.after != nil {
				r.clock.onSleep = func(int) { c.after(r, pane) }
			}
			tell := func() (bool, error) { return r.tellAll(herdrshim.StopNote{}) }
			if c.plain {
				tell = func() (bool, error) { return r.shim.AgentStopPrompt(r.ctx, "mg-5-review", "Time is up.") }
			}
			stopped, err := tell()
			if !stopped || !slices.Equal(r.fake.Typed(pane), c.want) {
				t.Fatalf("the note = %t, %v; typed %q, want %q", stopped, err, r.fake.Typed(pane), c.want)
			}
			if c.code == "" && err != nil || c.code != "" && (!herdr.IsCode(err, c.code) || !strings.Contains(err.Error(), c.says)) {
				t.Fatalf("the note = %v, want %q that says %q", err, c.code, c.says)
			}
			if c.code == herdr.CodeAgentNotReady && (r.slept() < 30*time.Second || r.slept() > 31*time.Second) {
				t.Fatalf("gave up after %s, want 30 s", r.slept())
			}
		})
	}
}

// A person's prompt that begins a turn after the first esc makes the turn
// theirs: from then on no key is pressed, neither the stop of background
// agents nor the second esc.
func TestAStopNoteNeverEndsAPersonsTurn(t *testing.T) {
	for _, c := range []struct {
		name string
		from time.Duration // when the person's turn begins
		want []string
	}{
		{"before the keys", time.Second, []string{"key:esc"}},
		{"after the keys", 5 * time.Second, slices.Concat([]string{"key:esc"}, stopAgentsTyped)},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, pane := helped(t, nil)
			stopped, err := r.tellAll(herdrshim.StopNote{Mine: func() bool { return r.slept() < c.from }})
			if !herdr.IsCode(err, herdr.CodeAgentNotReady) || !stopped || !slices.Equal(r.fake.Typed(pane), c.want) {
				t.Fatalf("the note = %t, %v; typed %q, want agent_not_ready after %q", stopped, err, r.fake.Typed(pane), c.want)
			}
		})
	}
}

// The keys and the note go only to the process that led the pane before
// esc: once another leads it (the agent quit, though the backend's last
// report still says working, or a person started another one there), nothing
// more is typed. On herdr-core the adapter's own look at the leader decides
// for the keys, not the core's sample.
func TestAStopNoteNeverReachesAnotherProgram(t *testing.T) {
	esc := []string{"key:esc"}
	other := func(r *rig, p string) {
		r.fake.SetForeground(p, terminal.Proc{PID: 5151, Name: "claude", Argv: []string{"claude"}})
	}
	atRest := func(r *rig, p string) { other(r, p); comesTo(terminal.StatusIdle)(r, p) }
	for _, c := range []struct {
		name string
		keys func(r *rig, pane string) // at the keys
		poll func(r *rig, pane string) // at each poll
		want []string
		code string
	}{
		{"another at work after esc", nil, other, esc, herdr.CodeAgentNotReady},
		{"another at work after the keys", other, nil, slices.Concat(esc, stopAgentsTyped), herdr.CodeAgentNotReady},
		{"another at rest after the keys", atRest, nil, slices.Concat(esc, stopAgentsTyped), herdr.CodeAgentNotFound},
		{"another at rest, its process not read", func(r *rig, p string) {
			atRest(r, p)
			r.fake.Fail("Process", fmt.Errorf("hc terminal.get: %w", terminal.ErrUnavailable))
		}, nil, slices.Concat(esc, stopAgentsTyped), herdr.CodeAgentNotReady},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, pane := helped(t, c.keys)
			if c.poll != nil {
				r.clock.onSleep = func(int) { c.poll(r, pane) }
			}
			if _, err := r.tellAll(herdrshim.StopNote{}); !herdr.IsCode(err, c.code) || !slices.Equal(r.fake.Typed(pane), c.want) {
				t.Fatalf("the note = %v; typed %q, want %s after %q", err, r.fake.Typed(pane), c.code, c.want)
			}
		})
	}

	r, pane := helped(t, nil)
	lf := &leaderFake{Fake: r.fake, refuse: fmt.Errorf("hc terminal.keys: %w: the shell leads", terminal.ErrNotReady)}
	r.shim = herdrshim.New(lf, herdrshim.Options{Programs: programs, Clock: r.clock}).ForNames(
		named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: pane}))
	_, err := r.tellAll(herdrshim.StopNote{})
	if !herdr.IsCode(err, herdr.CodeAgentNotReady) || !strings.Contains(err.Error(), "ctrl+k) failed") ||
		!slices.Equal(r.fake.Typed(pane), []string{"key:esc"}) {
		t.Fatalf("a refused leader: %v; typed %q, want esc alone and an error that says so", err, r.fake.Typed(pane))
	}
	r.fake.Fail("Process", fmt.Errorf("hc terminal.get: %w", terminal.ErrUnavailable))
	if _, err := r.tellAll(herdrshim.StopNote{}); !herdr.IsCode(err, herdr.CodeAgentNotReady) || !strings.Contains(err.Error(), "process was not read") {
		t.Fatalf("an unread leader = %v, want no key but esc and an error that says why", err)
	}
	if len(lf.leaders) < 2 || slices.ContainsFunc(lf.leaders, func(pid int) bool { return pid != 4242 }) {
		t.Fatalf("leaders %v, want each try for the agent's own process 4242", lf.leaders)
	}
}

// A press that failed is made again 5 s later: the keys, and the second esc.
func TestAStopNotePressesAgainAfterAFailure(t *testing.T) {
	r, pane := helped(t, nil)
	down := fmt.Errorf("hc terminal.keys: %w", terminal.ErrUnavailable)
	r.clock.onSleep = func(int) {
		switch at := r.slept(); {
		case at < 6*time.Second, at > 10*time.Second && at < 15*time.Second:
			r.fake.Fail("Keys", down)
		default:
			r.fake.Fail("Keys", nil)
		}
	}
	r.fake.OnInput(func(p string, typed []string) {
		if slices.Contains(typed, "key:esc") && r.slept() > 0 {
			r.fake.SetStatus(p, "claude", terminal.StatusIdle)
		}
	})
	stopped, err := r.tellAll(herdrshim.StopNote{})
	if want := slices.Concat([]string{"key:esc"}, stopAgentsTyped, []string{"key:esc"}, noteTyped); err != nil || !stopped ||
		!slices.Equal(r.fake.Typed(pane), want) {
		t.Fatalf("the note = %t, %v; typed %q, want %q", stopped, err, r.fake.Typed(pane), want)
	}
}

// A stopped background agent can wake the agent between the look that saw it
// at rest and the paste, which the backend then refuses with nothing typed:
// the note waits for the next rest and is typed once. A stop that pressed no
// such keys gives the refusal back, as before.
func TestAStopNoteRefusedAfterItsKeysWaitsForTheNextRest(t *testing.T) {
	woke := fmt.Errorf("hc terminal.send: %w: status_mismatch", terminal.ErrNotReady)
	r, pane := helped(t, comesTo(terminal.StatusDone))
	r.fake.Fail("Send", woke)
	r.clock.onSleep = func(int) {
		if r.sends() == 1 {
			r.fake.Fail("Send", nil)
		}
	}
	sent := 0
	stopped, err := r.tellAll(herdrshim.StopNote{Sent: func() { sent++ }})
	if want := slices.Concat([]string{"key:esc"}, stopAgentsTyped, noteTyped); err != nil || !stopped || sent != 1 || r.sends() != 2 ||
		!slices.Equal(r.fake.Typed(pane), want) {
		t.Fatalf("the note = %t, %v after %d sends, sent %d times; typed %q, want %q", stopped, err, r.sends(), sent, r.fake.Typed(pane), want)
	}

	r, _ = helped(t, comesTo(terminal.StatusDone))
	r.fake.Fail("Send", woke)
	if _, err := r.tellAll(herdrshim.StopNote{}); !herdr.IsCode(err, herdr.CodeAgentNotReady) || r.slept() > 31*time.Second {
		t.Fatalf("a note refused each time = %v after %s, want agent_not_ready within the 30 s", err, r.slept())
	}

	// A person who began a turn meanwhile (or resumed another conversation)
	// gets no note that was refused before it.
	r, _ = helped(t, comesTo(terminal.StatusDone))
	r.fake.Fail("Send", woke)
	if _, err := r.tellAll(herdrshim.StopNote{Mine: func() bool { return r.sends() == 0 }}); !herdr.IsCode(err, herdr.CodeAgentNotReady) || r.sends() != 1 {
		t.Fatalf("a note refused before a person's turn = %v after %d sends, want the refusal and no second send", err, r.sends())
	}

	r, pane = helped(t, nil)
	r.fake.Fail("Send", woke)
	r.clock.onSleep = func(int) { r.fake.SetStatus(pane, "claude", terminal.StatusIdle) }
	if _, err := r.tellAll(herdrshim.StopNote{}); !herdr.IsCode(err, herdr.CodeAgentNotReady) || r.sends() != 1 {
		t.Fatalf("a note refused after esc alone = %v after %d sends, want the refusal at once", err, r.sends())
	}
}

// stalled is the fake backend whose calls that on names (Keys, or the
// look's Get) never answer: each holds its caller until its context ends.
type stalled struct {
	*terminaltest.Fake
	on func(method string) bool
}

func (f stalled) stall(ctx context.Context, method string) error {
	if !f.on(method) {
		return nil
	}
	<-ctx.Done()
	return fmt.Errorf("hc %s: %w: %w", method, terminal.ErrUncertain, ctx.Err())
}

func (f stalled) Keys(ctx context.Context, pane string, keys ...terminal.Key) error {
	if err := f.stall(ctx, "Keys"); err != nil {
		return err
	}
	return f.Fake.Keys(ctx, pane, keys...)
}

func (f stalled) Get(ctx context.Context, pane string) (terminal.Pane, error) {
	if err := f.stall(ctx, "Get"); err != nil {
		return terminal.Pane{}, err
	}
	return f.Fake.Get(ctx, pane)
}

// slowEsc is the fake backend that holds its first esc for 40 s.
type slowEsc struct {
	*terminaltest.Fake
	held *bool
}

func (f slowEsc) Keys(ctx context.Context, pane string, keys ...terminal.Key) error {
	if !*f.held {
		*f.held = true
		select {
		case <-time.After(40 * time.Second):
		case <-ctx.Done():
			return fmt.Errorf("hc terminal.keys: %w: %w", terminal.ErrUncertain, ctx.Err())
		}
	}
	return f.Fake.Keys(ctx, pane, keys...)
}

// The first esc, held while a person types in the pane, takes none of the
// stop's own time, neither the 30 s of its wait nor the 35 s of its calls:
// the keys and the note follow it. (The shim's clock is synctest's here.)
func TestAStopNoteCountsItsWaitFromTheFirstEsc(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, pane := helped(t, comesTo(terminal.StatusDone))
		shim := herdrshim.New(slowEsc{r.fake, new(bool)}, herdrshim.Options{Programs: programs}).ForNames(
			named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: pane}))
		stopped, err := shim.AgentStopPromptPhased(context.WithoutCancel(t.Context()), "mg-5-review", "Time is up.",
			herdrshim.StopNote{StopAgents: stopAgentsKeys})
		if want := slices.Concat([]string{"key:esc"}, stopAgentsTyped, noteTyped); err != nil || !stopped || !slices.Equal(r.fake.Typed(pane), want) {
			t.Fatalf("the note = %t, %v; typed %q, want %q", stopped, err, r.fake.Typed(pane), want)
		}
	})
}

// A backend that stops answering, a look or the keys, ends the stop 35 s
// after its esc, also for a caller whose context has no end (a round's
// settle).
func TestAStopNoteEndsThoughTheBackendStalls(t *testing.T) {
	for _, method := range []string{"Get", "Keys"} {
		t.Run(method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, pane := helped(t, nil)
				shim := herdrshim.New(stalled{r.fake, func(m string) bool {
					return m == method && slices.Contains(r.fake.Typed(pane), "key:esc")
				}}, herdrshim.Options{Programs: programs, Clock: r.clock}).ForNames(
					named(herdrshim.Named{Name: "mg-5-review", Kind: "claude", Pane: pane}))
				start := time.Now()
				stopped, err := shim.AgentStopPromptPhased(context.WithoutCancel(t.Context()), "mg-5-review", "Time is up.",
					herdrshim.StopNote{StopAgents: stopAgentsKeys})
				if !herdr.IsCode(err, herdr.CodeAgentNotReady) || !stopped || r.sends() != 0 {
					t.Fatalf("the note = %t, %v after %d sends, want agent_not_ready and nothing typed", stopped, err, r.sends())
				}
				if d := time.Since(start); d != 35*time.Second {
					t.Fatalf("the stop ended after %s, want 35 s", d)
				}
			})
		})
	}
}

package herdrshim

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

const (
	// stopWait bounds AgentStopPrompt's wait for an agent it pressed esc
	// for to come to rest: Claude Code and Codex end a turn at esc within a
	// second or two.
	stopWait = 30 * time.Second
	// stopSlack is what the calls of that wait, from esc on, may take past
	// it, all together: a backend that stalls ends the wait then, also for a caller
	// whose context has no end.
	stopSlack = 5 * time.Second
	// agentsAfter is how long after esc an agent that still reports working
	// gets its note's StopAgents: a turn ends at esc within a second or two,
	// so what works on is its background agents.
	agentsAfter = 3 * time.Second
	// escAgain is how long after those keys an agent still at work gets esc
	// once more (the agents they stopped wake Claude Code, which may begin a
	// long turn about them), and how long a press that failed waits for its
	// next try.
	escAgain = 5 * time.Second
)

// StopNote is how AgentStopPromptPhased stops an agent at work for its note,
// and what it tells the caller meanwhile.
type StopNote struct {
	// StopAgents are the keys that stop the background agents of the agent's
	// kind (config's stop_agents_keys), for a note that asks for the end of
	// that work: Claude Code reports working as long as its background
	// agents run, although esc ended its turn, so neither a longer wait nor
	// another esc alone would bring it to rest. None: the background agents
	// are left at work, and an agent they keep at work gets no note.
	StopAgents []string
	// Mine reports whether the turn in the pane is still the caller's to
	// end, not one a person began since the first esc; it is asked right
	// before each later press. nil is yes.
	Mine func() bool
	// Sent (when not nil) is called once the Send returned with the text
	// typed, as AgentPromptPhased does.
	Sent func()
}

// turnStop stops the turn of the agent target names in pane, which reports
// working, for a note.
type turnStop struct {
	s            *Shim
	target, pane string
	note         StopNote
	start        time.Time     // esc's
	due          time.Duration // since start, when the next press is
	left         int           // the presses left: StopAgents (2), esc again (1)
	leader       int           // the process that led the pane before esc (0: not read, or no StopAgents)
	keyed        bool          // StopAgents were pressed
	said         string        // what became of StopAgents, for rest's error
}

func (s *Shim) turnStop(target, pane string, n StopNote) *turnStop {
	t := &turnStop{s: s, target: target, pane: pane, note: n, due: agentsAfter}
	if len(n.StopAgents) > 0 {
		t.left = 2
	}
	return t
}

func (t *turnStop) waited() time.Duration { return t.s.o.Clock.Now().Sub(t.start) }

// begin presses esc, once it read which process leads the pane, for the
// later presses and the text (same): without it none is made. pressed says
// the key reached the pane, or may have.
func (t *turnStop) begin(ctx context.Context) (pressed bool, err error) {
	if t.left > 0 {
		p, err := t.s.b.Process(ctx, t.pane)
		if t.leader = p.ForegroundGroup; err != nil || t.leader <= 0 {
			t.left, t.leader = 0, 0
			t.said = fmt.Sprintf(", not the keys that stop its background agents, since its process was not read (%v)", err)
		}
	}
	if err := t.s.b.Keys(ctx, t.pane, terminal.KeyEsc); err != nil {
		if errors.Is(err, terminal.ErrGone) {
			return false, herdrError(onAgent(mAgentPrompt), err)
		}
		pressed = errors.Is(err, terminal.ErrUncertain)
		return pressed, agentErr(mAgentPrompt, herdr.CodeAgentNotReady,
			"agent %s in pane %s: its interrupt (esc) failed (pressed: %t), so nothing was typed: %v", t.target, t.pane, pressed, err)
	}
	t.start = t.s.o.Clock.Now()
	return true, nil
}

// rest waits for the agent, the same process still (same), to come to rest,
// up to stopWait after esc, pressing what is due while it still reports
// working (press).
func (t *turnStop) rest(ctx context.Context) error {
	for {
		if err := t.s.o.Clock.Sleep(ctx, t.s.o.Poll); err != nil {
			return agentErr(mAgentPrompt, herdr.CodeAgentNotReady,
				"agent %s in pane %s: its interrupt (esc) was pressed%s, and the wait for it to come to rest ended (%v); nothing was typed",
				t.target, t.pane, t.said, err)
		}
		p, _, err := t.s.agentAt(ctx, t.target, t.pane)
		if err == nil && waits(p.Status) {
			if err = t.same(ctx); err == nil {
				return nil
			}
		}
		switch {
		case herdr.IsCode(err, herdr.CodeAgentBlocked), herdr.IsCode(err, herdr.CodeAgentNotFound):
			return err
		case t.waited() >= stopWait:
			return agentErr(mAgentPrompt, herdr.CodeAgentNotReady,
				"agent %s in pane %s: its interrupt (esc) was pressed%s, and it did not come to rest within %s (it reports %q); nothing was typed",
				t.target, t.pane, t.said, stopWait, statusOf(err, p))
		case err == nil && p.Status == terminal.StatusWorking:
			t.press(ctx)
		}
	}
}

// press presses what is due on an agent still at work, at most one of the
// two: the note's StopAgents, agentsAfter after esc, and esc once more
// escAgain after them. Both go only to the process that led the pane before
// the first esc (PaneSendKeysToLeader), so neither a shell that came back
// nor another agent gets one, and only while the turn is the caller's
// (Mine), so a person's turn is never ended. No key of them answers a dialog
// (config.StopKey): one that opens between the look and the press gets no
// Yes. A press that failed is due again: once the background agents are
// gone, more of these keys do nothing.
//
// herdr-core presses a key about 3 s after the last one of a person in a
// viewer, also when the call for it was given up meanwhile (tried): a prompt
// sent in those seconds, after Mine said yes, can lose its turn to the
// second esc, as it always could to the first.
func (t *turnStop) press(ctx context.Context) {
	if t.left == 0 || t.waited() < t.due {
		return
	}
	if !t.mine() {
		t.left = 0
		return
	}
	keys := t.note.StopAgents
	if t.left == 1 {
		keys = []string{string(terminal.KeyEsc)}
	}
	err := t.s.PaneSendKeysToLeader(ctx, t.pane, t.leader, keys...)
	t.due = t.waited() + escAgain // from here: a press waits for a person who types
	switch {
	case err != nil && !t.keyed:
		t.said = fmt.Sprintf(", the keys that stop its background agents (%s) failed (%v)", strings.Join(keys, " "), err)
	case err == nil && !t.keyed:
		t.left, t.keyed = 1, true
		t.said = fmt.Sprintf(", then the keys that stop its background agents (%s)", strings.Join(keys, " "))
	case err == nil:
		t.left = 0
	}
}

// same is nil while the process the stop is for still leads the pane, and
// agent_not_found once another does: another agent that a person started
// there is at rest too. (A stop with no StopAgents has read none.)
func (t *turnStop) same(ctx context.Context) error {
	if t.leader == 0 {
		return nil
	}
	p, err := t.s.b.Process(ctx, t.pane)
	if err != nil {
		return herdrError(onPane(mProcess), err)
	}
	if p.ForegroundGroup != t.leader {
		return agentErr(mAgentPrompt, herdr.CodeAgentNotFound,
			"agent %s in pane %s: its interrupt (esc) was pressed%s, and process %d leads the pane now, not the agent's %d; nothing was typed",
			t.target, t.pane, t.said, p.ForegroundGroup, t.leader)
	}
	return nil
}

// mine is Mine, yes without one.
func (t *turnStop) mine() bool { return t.note.Mine == nil || t.note.Mine() }

// again reports whether a Send refused with err, nothing typed, is worth
// another wait for rest: a background agent that StopAgents stopped can wake
// the agent between the look that saw it at rest and the paste. The caller
// asks mine again before that second Send.
func (t *turnStop) again(err error) bool {
	return t.keyed && herdr.IsCode(err, herdr.CodeAgentNotReady) && t.waited() < stopWait
}

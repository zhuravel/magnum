package herdrshim

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// The driver's bounds and herdr's codes it answers with that herdr's client
// does not name.
const (
	// ackWindow is herdr's agent.prompt window: a prompt whose agent reports
	// no working or blocked newer than the send within it stalled.
	ackWindow = 5 * time.Second
	// stillFor: a launched agent of the kind in the foreground whose screen
	// does not move this long is ready, though it reports no status.
	stillFor = 2 * time.Second
	// longLine: a launch line longer than this is typed only once the shell
	// ran a probe line and drew its prompt again (probe). Before its line
	// editor runs, a terminal in canonical mode keeps at most 1024 bytes of a
	// line (macOS), and the rest of a longer one is lost.
	longLine = 1000
	// probeWait bounds the wait for a probe's output and the prompt after it.
	probeWait = 10 * time.Second
	// probeLines are the lines of the pane a probe's output is looked for in.
	probeLines = 40
	// startWait bounds a start whose options give no timeout: herdr's own
	// upper bound for agent.start.
	startWait = 300 * time.Second
	// stopWait bounds AgentStopPrompt's wait for an agent it pressed esc
	// for to come to rest: Claude Code and Codex end a turn at esc within a
	// second or two.
	stopWait = 30 * time.Second

	codeAgentPaneBusy         = "agent_pane_busy"
	codeAgentStartInputFailed = "agent_start_input_failed"
)

// probeMark starts a probe's output; the line typed holds it followed by
// the sum's expression, never by the sum.
const probeMark = "magnum-ready-"

// probes numbers the probe lines of this process.
var probes atomic.Uint64

// onAgent is a call that names an agent: herdr's agent_not_found when what
// it names is not there.
func onAgent(method string) call {
	return call{method, herdr.CodeAgentNotFound, herdr.CodeInvalidRequest}
}

// agentErr is herdr's error of code for an agent call.
func agentErr(method, code, format string, args ...any) error {
	return &herdr.Error{Method: method, Code: code, Message: fmt.Sprintf(format, args...)}
}

// span is a wait's bound by the shim's clock, under its caller's context
// (parent) and a context (ctx) whose own deadline backs the clock's.
type span struct {
	s           *Shim
	parent, ctx context.Context
	end         time.Time
}

// within is a span of d from now, under parent; cancel releases its
// context.
func (s *Shim) within(parent context.Context, d time.Duration) (span, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, d)
	return span{s: s, parent: parent, ctx: ctx, end: s.o.Clock.Now().Add(d)}, cancel
}

// sooner is w cut to d from now, when that is sooner.
func (w span) sooner(d time.Duration) span {
	w.end = minTime(w.end, w.s.o.Clock.Now().Add(d))
	return w
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// over reports whether the span ran out, by the clock or by its context,
// while its caller's context is live.
func (w span) over() bool {
	return w.parent.Err() == nil && (w.ctx.Err() != nil || !w.s.o.Clock.Now().Before(w.end))
}

// pause waits one Poll, or what is left of the span; false when the span
// ran out or the caller's context ended.
func (w span) pause() bool {
	left := w.end.Sub(w.s.o.Clock.Now())
	if left <= 0 {
		return false
	}
	return w.s.o.Clock.Sleep(w.ctx, min(w.s.o.Poll, left)) == nil && !w.over()
}

// fail is err, met while waiting in w, in herdr's shape for method: the
// caller's context ending its own way, the span running out (out), else the
// backend's error (c).
func (w span) fail(method string, c call, out func() error, err error) error {
	switch {
	case w.parent.Err() != nil:
		return ctxError(method, w.parent.Err())
	case w.over():
		return out()
	}
	return herdrError(c, err)
}

// look is a pane and what the shim knows of its foreground: the Get's
// where it shows it, else the pane's Process.
func (s *Shim) look(ctx context.Context, paneID string) (terminal.Pane, foreground, error) {
	p, err := s.b.Get(ctx, paneID)
	if err != nil {
		return terminal.Pane{}, foreground{}, err
	}
	if p.Foreground.Known {
		return p, listed(p.Foreground), nil
	}
	pi, err := s.b.Process(ctx, paneID)
	if err != nil {
		return terminal.Pane{}, foreground{}, err
	}
	return p, processed(pi), nil
}

// newer reports whether pane p's status is newer than base's, the same
// pane's read before the launch or the send: its turn moved (Traits.Turns),
// or its status time did, with a status (Traits.StatusTimes); a backend with
// neither can tell only a status that differs.
func (s *Shim) newer(base, p terminal.Pane) bool {
	tr := s.b.Traits()
	switch {
	case p.Status == "":
		return false
	case tr.Turns && p.Turn != base.Turn:
		return true
	case tr.StatusTimes:
		return p.StatusAt.After(base.StatusAt)
	}
	return p.Status != base.Status
}

// atRest reports whether a status is a program's at rest at its prompt:
// idle, or done (a turn it ended).
func atRest(st terminal.Status) bool { return st == terminal.StatusIdle || st == terminal.StatusDone }

// waits reports whether an agent that reports st waits for its next prompt:
// at rest, or its turn ended on an error (Claude Code reports error once an
// API error cut its answer, and stays so until it is told something).
func waits(st terminal.Status) bool { return atRest(st) || st == terminal.StatusError }

// AgentStart launches an agent of kind o.Kind, with o.Args, in pane
// o.PaneID and waits until it is ready, as herdr's agent.start:
//
//   - The launch line is the kind as its command word, then each arg in
//     single quotes, after one space (launchLine): a shell function or alias
//     of the kind's name, a wrapper, runs as it does when the operator types
//     it, and a shell with HIST_IGNORE_SPACE keeps it out of history. A kind
//     that is no command word, or an arg the line cannot carry, is refused
//     before any call (invalid_request).
//   - The pane must be an idle shell (Process), else agent_pane_busy with
//     nothing typed; a pane that is not there is pane_not_found.
//   - A line longer than longLine is typed only once the shell ran a short
//     probe line and drew its prompt after it (probe); one that shows no
//     probe output within probeWait is agent_start_input_failed, the launch
//     line not typed, which the caller retries as herdr's own. An error
//     after the probe's answer says the shell answered (ShellAnswered).
//   - The line goes in once, through Run. Then, every Options.Poll until
//     o.Timeout (startWait when none), the start reads the pane: a status
//     newer than the launch that is blocked is agent_not_ready (blocked in
//     its startup: the caller's trust fallback reads the screen); the kind
//     running with a newer status at rest, or with a screen that did not
//     move for stillFor and no newer working, is ready; the kind seen and
//     then the shell alone again is agent_not_found (it ended in its start);
//     the bound is herdr's timeout code. The kind runs where a process in
//     the foreground has it as its name or its argv0's base name (runs), or
//     where a status newer than the launch names it as its program: a native
//     Claude Code's process is named by its version (2.1.336), started as
//     claude, and reports app claude.
//
// The agent comes back under o.Name and o.Kind, its status the newer one it
// reported (unknown when none), and Argv is the kind and its args.
func (s *Shim) AgentStart(ctx context.Context, o herdr.AgentStartOptions) (herdr.AgentStarted, error) {
	line, err := launchLine(o.Kind, o.Args)
	if err != nil {
		return herdr.AgentStarted{}, agentErr(mAgentStart, herdr.CodeInvalidRequest, "%v", err)
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = startWait
	}
	w, cancel := s.within(ctx, timeout)
	defer cancel()
	pi, err := s.b.Process(w.ctx, o.PaneID)
	if err != nil {
		return herdr.AgentStarted{}, w.fail(mAgentStart, onPane(mAgentStart), func() error { return startTimeout(o, timeout) }, err)
	}
	if !terminal.IdleShell(pi) {
		return herdr.AgentStarted{}, agentErr(mAgentStart, codeAgentPaneBusy, "pane %s is not an idle shell (its foreground: %s)",
			o.PaneID, procNames(pi))
	}
	if len(line) <= longLine {
		return s.launch(w, o, line, timeout)
	}
	if err := s.probe(w, o.PaneID, len(line)); err != nil {
		return herdr.AgentStarted{}, err
	}
	a, err := s.launch(w, o, line, timeout)
	if err != nil {
		err = &answeredError{err}
	}
	return a, err
}

// answeredError is an error of AgentStart met after the pane's shell
// answered its probe line (ShellAnswered); its text is the error's own.
type answeredError struct{ err error }

func (e *answeredError) Error() string { return e.err.Error() }
func (e *answeredError) Unwrap() error { return e.err }

// ShellAnswered reports whether err, of AgentStart, came after the pane's
// shell answered the probe that precedes a launch line over longLine: the
// shell then ran a line magnum typed, so it was past its startup files,
// whatever failed after it (the T2 review's P3-2). The Manager takes that
// as the shell's proof, as it takes the bypass wrapper's echo.
func ShellAnswered(err error) bool {
	_, ok := errors.AsType[*answeredError](err)
	return ok
}

// launch types the launch line of o into its pane, within w, and waits for
// the agent to be ready (AgentStart, past its checks and its probe).
func (s *Shim) launch(w span, o herdr.AgentStartOptions, line string, timeout time.Duration) (herdr.AgentStarted, error) {
	base, err := s.b.Get(w.ctx, o.PaneID)
	if err != nil {
		return herdr.AgentStarted{}, w.fail(mAgentStart, onPane(mAgentStart), func() error { return startTimeout(o, timeout) }, err)
	}
	if err := s.b.Run(w.ctx, o.PaneID, line); err != nil {
		return herdr.AgentStarted{}, w.fail(mAgentStart, onPane(mAgentStart), func() error { return startTimeout(o, timeout) }, err)
	}
	p, err := s.ready(w, o, base, timeout)
	if err != nil {
		return herdr.AgentStarted{}, err
	}
	a := herdr.AgentInfo{PaneID: p.ID, WorkspaceID: p.Group, TabID: p.Group, Name: o.Name, Agent: o.Kind,
		AgentStatus: herdr.StatusUnknown, Cwd: p.Cwd, ForegroundCwd: p.ForegroundCwd, TerminalTitleStripped: p.Title}
	if s.newer(base, p) {
		a.AgentStatus = agentStatus(p.Status)
	}
	return herdr.AgentStarted{Agent: a, Argv: append([]string{o.Kind}, o.Args...)}, nil
}

// startTimeout is herdr's timeout code for a start that ran out of time.
func startTimeout(o herdr.AgentStartOptions, d time.Duration) error {
	return agentErr(mAgentStart, herdr.CodeTimeout, "agent %s (%s) in pane %s was not ready within %s", o.Name, o.Kind, o.PaneID, d)
}

// procNames are the names of a process's foreground, for an error.
func procNames(pi terminal.Process) string {
	var names []string
	for _, q := range pi.Foreground {
		names = append(names, q.Name)
	}
	if len(names) == 0 {
		return "unknown"
	}
	return strings.Join(names, ",")
}

// ready waits, within w, for the agent of o launched in its pane (base: the
// pane before the launch) to be ready, and returns the pane as it then is
// (AgentStart).
func (s *Shim) ready(w span, o herdr.AgentStartOptions, base terminal.Pane, timeout time.Duration) (terminal.Pane, error) {
	out := func() error { return startTimeout(o, timeout) }
	var (
		seen    bool      // the kind ran in the foreground
		watched bool      // rev holds the screen's revision
		rev     uint64    // the screen's last revision
		since   time.Time // when the screen last moved
	)
	for {
		p, fg, err := s.look(w.ctx, o.PaneID)
		if err != nil {
			return terminal.Pane{}, w.fail(mAgentStart, onPane(mAgentStart), out, err)
		}
		fresh := s.newer(base, p)
		runs := s.runs(fg, o.Kind) || fresh && fg.known && !fg.shell && s.isKind(p.Program, o.Kind)
		switch {
		case fresh && p.Status == terminal.StatusBlocked:
			return terminal.Pane{}, agentErr(mAgentStart, herdr.CodeAgentNotReady,
				"agent %s (%s) in pane %s is blocked in its startup (%s)", o.Name, o.Kind, o.PaneID, p.Kind)
		case seen && fg.shell:
			return terminal.Pane{}, agentErr(mAgentStart, herdr.CodeAgentNotFound,
				"agent %s (%s) in pane %s ended in its startup: its shell is back in the foreground", o.Name, o.Kind, o.PaneID)
		case runs && fresh && atRest(p.Status):
			return p, nil
		}
		seen = seen || runs
		if runs && !(fresh && p.Status == terminal.StatusWorking) {
			scr, err := s.b.Read(w.ctx, o.PaneID, terminal.ReadSpec{Source: terminal.Visible})
			if err != nil {
				return terminal.Pane{}, w.fail(mAgentStart, onPane(mAgentStart), out, err)
			}
			now := s.o.Clock.Now()
			switch {
			case !watched || scr.Revision != rev:
				watched, rev, since = true, scr.Revision, now
			case now.Sub(since) >= stillFor:
				return p, nil
			}
		} else {
			watched = false
		}
		if !w.pause() {
			return terminal.Pane{}, w.fail(mAgentStart, onPane(mAgentStart), out, context.DeadlineExceeded)
		}
	}
}

// probe types a short line into the idle shell of paneID that prints a sum
// (probeMark and a number, which the line itself holds only as the sum's
// expression) and waits, within w and probeWait, for that output and a
// prompt drawn after it: the shell's line editor then reads what is typed,
// and a launch line of n bytes reaches it whole. The line starts with a
// space, so a shell that keeps no line so marked keeps no probe in its
// history. No output in time is herdr's agent_start_input_failed. It needs a
// POSIX shell (fish has no $(( ))) whose prompt line is not empty: in any
// other shell every long launch line fails so.
func (s *Shim) probe(w span, paneID string, n int) error {
	k := probes.Add(1) + uint64(s.o.Clock.Now().UnixMilli()%1_000_000)*1000
	want := probeMark + strconv.FormatUint(k+1, 10)
	if err := s.b.Run(w.ctx, paneID, terminal.SpaceFirst("echo "+probeMark+"$(("+strconv.FormatUint(k, 10)+"+1))")); err != nil {
		return w.fail(mAgentStart, onPane(mAgentStart), func() error { return probeFailed(paneID, n) }, err)
	}
	pw := w.sooner(probeWait)
	for {
		scr, err := s.b.Read(w.ctx, paneID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: probeLines})
		if err != nil {
			return w.fail(mAgentStart, onPane(mAgentStart), func() error { return probeFailed(paneID, n) }, err)
		}
		if promptAfter(scr.Text, want) {
			return nil
		}
		if !pw.pause() {
			if w.parent.Err() != nil {
				return ctxError(mAgentStart, w.parent.Err())
			}
			return probeFailed(paneID, n)
		}
	}
}

// probeFailed is herdr's agent_start_input_failed for a shell that ran no
// probe in time.
func probeFailed(paneID string, n int) error {
	return agentErr(mAgentStart, codeAgentStartInputFailed,
		"the shell of pane %s did not run a probe line within %s: it may not have drawn its prompt yet, and a launch line of %d bytes "+
			"would not reach it whole before then; nothing of the launch was typed", paneID, probeWait, n)
}

// promptAfter reports whether text has a line that is want alone, and a
// line with text after the last such line (the prompt the shell drew after
// it ran the probe).
func promptAfter(text, want string) bool {
	lines := strings.Split(text, "\n")
	for i, l := range slices.Backward(lines) {
		if strings.TrimSpace(l) == want {
			return slices.ContainsFunc(lines[i+1:], func(l string) bool { return strings.TrimSpace(l) != "" })
		}
	}
	return false
}

// resolve is the pane of the agent target names: the pane of the
// registry's row of that name (the Names source), else target itself, as a
// pane id.
func (s *Shim) resolve(ctx context.Context, target string) (string, error) {
	if s.names == nil {
		return target, nil
	}
	list, err := s.names(ctx)
	if err != nil {
		return "", fmt.Errorf("herdrshim: the agents' names: %w", err)
	}
	for _, n := range list {
		if n.Name == target && n.Pane != "" {
			return n.Pane, nil
		}
	}
	return target, nil
}

// AgentPrompt sends text to the agent target names (its row's name, or a
// pane id) as herdr's agent.prompt, never into a dialog or a shell it or the
// backend's Send sees (a shell that takes the foreground after the Send's
// last look gets the text; see the backend's Send for how late it looks):
//
//   - A text Send may not paste is refused first (invalid_request).
//   - The pane is read (Get, and its Process where the Get shows no
//     foreground): a pane that is not there, or whose shell alone runs
//     there, is agent_not_found (a prompt there would run as commands); one
//     whose foreground is not known yet is agent_not_ready, and one that
//     runs no agent (agentIn) agent_not_found.
//   - The agent's own status decides: blocked (a dialog) is agent_blocked;
//     one it may not take (takes: neither waiting for a prompt, idle, done
//     or error, nor at work where the backend's Send looks at the status again before its
//     Enter), or none, is agent_not_ready, since a dialog it opens between
//     the paste and an Enter with no second look would get the Enter.
//     Nothing is typed for any of them.
//   - Then one Send: an error that proves nothing was typed keeps its class
//     (ErrNotReady, the shell found in the same step as the paste, is
//     agent_not_ready; ErrBlocked agent_blocked; ErrGone agent_not_found);
//     one that may have typed it (ErrUncertain) is herdr's timeout, so the
//     caller keeps the run submitted and never sends it again. The driver
//     never sends twice.
//   - With a wait, the send is acked within ackWindow (herdr's 5 s) by a
//     status newer than the send that is working or blocked, or by a turn
//     that moved (herdr-core: the agent worked and ended a turn between two
//     looks, acked as working); none is agent_prompt_stalled. A status in
//     wait.Until then answers (until wait.Timeout: herdr's timeout code;
//     an Until of none is idle, done or blocked). With no wait it answers
//     once the text is sent.
func (s *Shim) AgentPrompt(ctx context.Context, target, text string, wait *herdr.PromptWait) (herdr.AgentInfo, error) {
	return s.AgentPromptPhased(ctx, target, text, wait, nil)
}

// AgentPromptPhased is AgentPrompt, calling sent (when not nil) once its
// Send returned with the text typed, before the ack's wait: the moment the
// agents' delivery record of the text moves to sent. The backend's Send is
// one call (Rex's one batch of the paste, a look and the Enter; herdr-core's
// send), so sent comes after the Enter; it never comes when nothing was
// typed or the Send's error leaves it uncertain.
func (s *Shim) AgentPromptPhased(ctx context.Context, target, text string, wait *herdr.PromptWait, sent func()) (herdr.AgentInfo, error) {
	if err := terminal.CheckText(text); err != nil {
		return herdr.AgentInfo{}, herdrError(onAgent(mAgentPrompt), err)
	}
	pane, err := s.resolve(ctx, target)
	if err != nil {
		return herdr.AgentInfo{}, err
	}
	p, a, err := s.promptable(ctx, target, pane)
	if err != nil {
		return herdr.AgentInfo{}, err
	}
	if err := s.send(ctx, target, pane, text); err != nil {
		return herdr.AgentInfo{}, err
	}
	if sent != nil {
		sent()
	}
	if wait == nil {
		return a, nil
	}
	return s.ack(ctx, target, p, a, wait)
}

// send is the one Send of a prompt to the agent target names in pane, its
// error in herdr's shape (AgentPrompt).
func (s *Shim) send(ctx context.Context, target, pane, text string) error {
	switch err := s.b.Send(ctx, pane, text); {
	case err == nil:
		return nil
	case errors.Is(err, terminal.ErrNotReady) && !errors.Is(err, terminal.ErrUncertain):
		return agentErr(mAgentPrompt, herdr.CodeAgentNotReady, "agent %s in pane %s took no text: %v", target, pane, err)
	default:
		return herdrError(onAgent(mAgentPrompt), err)
	}
}

// StopsToTell reports whether an agent at work must stop its turn before
// it can be told anything (AgentStopPrompt): where the backend's Send types
// only into a program at rest (Traits.SendsOnlyAtRest, herdr-core), whose
// AgentPrompt refuses an agent at work.
func (s *Shim) StopsToTell() bool { return s.b.Traits().SendsOnlyAtRest }

// AgentStopPrompt sends text to the agent target names as AgentPrompt with
// no wait does, a note the agent must read now, at work or not. Where an
// agent at work must stop first (StopsToTell) and the agent reports
// working, it presses esc (the interrupt Claude Code and Codex stop a turn
// at, and the one herdr-core's terminal.interrupt presses for a program that
// reports a status) and looks at the pane every Options.Poll, for up to
// stopWait, until the agent is at rest; only then is the text sent, by the
// one Send AgentPrompt makes. stopped says that esc was pressed, or may have
// been (its error uncertain), also when an error follows:
//
//   - Whatever AgentPrompt refuses before its Send, this refuses with
//     nothing pressed: a blocked agent (agent_blocked), a shell alone or no
//     agent (agent_not_found), an unknown foreground, or an agent that
//     reports nothing (agent_not_ready).
//   - After esc: a dialog the agent reports (agent_blocked) or the shell
//     back alone (agent_not_found) ends the wait at once; an agent still at
//     work after stopWait, an esc that failed and the caller's context
//     ending are agent_not_ready, each saying whether esc was pressed.
//     Nothing is typed for any of them.
//   - What is left: esc is pressed with no look at the moment of the press
//     (herdr-core's keys take no if), so a dialog the agent opens between
//     the read that saw it working and the press (milliseconds; up to about
//     3 s while a person types, as keys wait for quiet) gets esc, which is
//     "No" on Claude Code and Codex: a deny magnum did not record, never a
//     Yes. The wait then sees the agent blocked, or at rest, as above.
//
// Elsewhere (Rex, whose Send looks at the status again before its Enter;
// herdr's own client has no such call) it is AgentPrompt with no wait: an
// agent at work gets the text, and no key is pressed.
func (s *Shim) AgentStopPrompt(ctx context.Context, target, text string) (stopped bool, err error) {
	return s.AgentStopPromptPhased(ctx, target, text, nil)
}

// AgentStopPromptPhased is AgentStopPrompt, calling sent (when not nil) once
// its Send returned with the text typed, as AgentPromptPhased does.
func (s *Shim) AgentStopPromptPhased(ctx context.Context, target, text string, sent func()) (stopped bool, err error) {
	if err := terminal.CheckText(text); err != nil {
		return false, herdrError(onAgent(mAgentPrompt), err)
	}
	pane, err := s.resolve(ctx, target)
	if err != nil {
		return false, err
	}
	p, _, err := s.agentAt(ctx, target, pane)
	switch {
	case err != nil:
		return false, err
	case p.Status == terminal.StatusWorking && s.StopsToTell():
		if stopped, err = s.stopTurn(ctx, target, pane); err != nil {
			return stopped, err
		}
	case !s.takes(p.Status):
		return false, notTaken(target, pane, p.Status)
	}
	if err := s.send(ctx, target, pane, text); err != nil {
		return stopped, err
	}
	if sent != nil {
		sent()
	}
	return stopped, nil
}

// stopTurn presses esc in pane, where the agent target names reports
// working, and waits for it to come to rest (AgentStopPrompt). pressed says
// the key reached the pane, or may have.
func (s *Shim) stopTurn(ctx context.Context, target, pane string) (pressed bool, err error) {
	if err := s.b.Keys(ctx, pane, terminal.KeyEsc); err != nil {
		if errors.Is(err, terminal.ErrGone) {
			return false, herdrError(onAgent(mAgentPrompt), err)
		}
		pressed = errors.Is(err, terminal.ErrUncertain)
		return pressed, agentErr(mAgentPrompt, herdr.CodeAgentNotReady,
			"agent %s in pane %s: its interrupt (esc) failed (pressed: %t), so nothing was typed: %v", target, pane, pressed, err)
	}
	start := s.o.Clock.Now()
	for {
		if err := s.o.Clock.Sleep(ctx, s.o.Poll); err != nil {
			return true, agentErr(mAgentPrompt, herdr.CodeAgentNotReady,
				"agent %s in pane %s: its interrupt (esc) was pressed, and the wait for it to come to rest ended (%v); nothing was typed",
				target, pane, err)
		}
		p, _, err := s.agentAt(ctx, target, pane)
		switch {
		case err == nil && waits(p.Status):
			return true, nil
		case herdr.IsCode(err, herdr.CodeAgentBlocked), herdr.IsCode(err, herdr.CodeAgentNotFound):
			return true, err
		}
		if s.o.Clock.Now().Sub(start) >= stopWait {
			return true, agentErr(mAgentPrompt, herdr.CodeAgentNotReady,
				"agent %s in pane %s: its interrupt (esc) was pressed, and it did not come to rest within %s (it reports %q); nothing was typed",
				target, pane, stopWait, statusOf(err, p))
		}
	}
}

// notTaken is the refusal of a prompt to the agent target names in pane,
// which reports st, a status it may not take (takes).
func notTaken(target, pane string, st terminal.Status) error {
	return agentErr(mAgentPrompt, herdr.CodeAgentNotReady,
		"agent %s in pane %s reports %q: a prompt goes only to an agent at rest, idle, done or error, or at work where the backend "+
			"looks at its status again before the Enter", target, pane, st)
}

// promptable reads pane, of the agent target names, and refuses a prompt to
// it unless an agent that may take one runs there (AgentPrompt, takes); it
// returns the pane as read, the base of the ack, and its agent.
func (s *Shim) promptable(ctx context.Context, target, pane string) (terminal.Pane, herdr.AgentInfo, error) {
	p, a, err := s.agentAt(ctx, target, pane)
	if err == nil && !s.takes(p.Status) {
		err = notTaken(target, pane, p.Status)
	}
	return p, a, err
}

// agentAt reads pane, of the agent target names, and refuses anything there
// but an agent that reports no dialog (promptable's refusals but takes'); it
// returns the pane as read and its agent.
func (s *Shim) agentAt(ctx context.Context, target, pane string) (terminal.Pane, herdr.AgentInfo, error) {
	p, fg, err := s.look(ctx, pane)
	if err != nil {
		return terminal.Pane{}, herdr.AgentInfo{}, herdrError(onAgent(mAgentPrompt), err)
	}
	names, err := s.named(ctx)
	if err != nil {
		return terminal.Pane{}, herdr.AgentInfo{}, err
	}
	a, runs := s.agentIn(p, fg, names)
	switch {
	case fg.shell:
		return p, a, agentErr(mAgentPrompt, herdr.CodeAgentNotFound,
			"agent %s: only the shell runs in pane %s, which would run the prompt as commands", target, pane)
	case !fg.known:
		return p, a, agentErr(mAgentPrompt, herdr.CodeAgentNotReady, "agent %s: pane %s shows no foreground yet", target, pane)
	case !runs:
		return p, a, agentErr(mAgentPrompt, herdr.CodeAgentNotFound, "agent %s: no agent runs in pane %s", target, pane)
	case p.Status == terminal.StatusBlocked:
		return p, a, agentErr(mAgentPrompt, herdr.CodeAgentBlocked, "agent %s in pane %s is blocked (%s)", target, pane, p.Kind)
	}
	return p, a, nil
}

// takes reports whether an agent that reports st may get a prompt: waiting
// for one (waits: idle, done or error), or at work where the backend's Send looks at the status
// again right before its Enter, so a dialog the agent opens meanwhile keeps
// the Enter (Rex; not herdr-core, Traits.SendsOnlyAtRest, whose Enter
// follows the paste with no second look). No status, never.
func (s *Shim) takes(st terminal.Status) bool {
	return waits(st) || st == terminal.StatusWorking && !s.b.Traits().SendsOnlyAtRest
}

// ack waits for the agent a in pane base.ID to take a prompt just sent
// (AgentPrompt): every Options.Poll it reads the pane; a failed read is
// looked at again, never counted as no prompt.
func (s *Shim) ack(ctx context.Context, target string, base terminal.Pane, a herdr.AgentInfo, wait *herdr.PromptWait) (herdr.AgentInfo, error) {
	until := wait.Until
	if len(until) == 0 {
		until = []herdr.Status{herdr.StatusIdle, herdr.StatusDone, herdr.StatusBlocked}
	}
	start := s.o.Clock.Now()
	acked := false
	for {
		if err := s.o.Clock.Sleep(ctx, s.o.Poll); err != nil {
			return a, ctxError(mAgentPrompt, err)
		}
		p, err := s.b.Get(ctx, base.ID)
		if err == nil {
			st, took := s.took(base, p, acked)
			if took {
				acked = true
				a.AgentStatus = st
				a.TerminalTitleStripped = p.Title
				if slices.Contains(until, st) {
					return a, nil
				}
			}
		} else if ctx.Err() != nil {
			return a, ctxError(mAgentPrompt, ctx.Err())
		}
		waited := s.o.Clock.Now().Sub(start)
		switch {
		case !acked && waited >= ackWindow:
			return a, agentErr(mAgentPrompt, herdr.CodeAgentPromptStalled,
				"agent %s reported no working or blocked newer than the prompt within %s; it reports %q", target, ackWindow, statusOf(err, p))
		case wait.Timeout > 0 && waited >= wait.Timeout:
			return a, agentErr(mAgentPrompt, herdr.CodeTimeout, "agent %s reported none of %v within %s", target, until, wait.Timeout)
		}
	}
}

// statusOf is a read's status for an error's words.
func statusOf(err error, p terminal.Pane) string {
	if err != nil {
		return "unread"
	}
	return string(p.Status)
}

// took is the status that says an agent took the prompt sent after base:
// before the ack, a newer working or blocked, or a turn that moved (then
// working, which it was between the looks); after it, any newer status.
func (s *Shim) took(base, p terminal.Pane, acked bool) (herdr.Status, bool) {
	if !s.newer(base, p) {
		return "", false
	}
	switch {
	case acked, p.Status == terminal.StatusWorking, p.Status == terminal.StatusBlocked:
		return agentStatus(p.Status), true
	case s.b.Traits().Turns && p.Turn != base.Turn:
		return herdr.StatusWorking, true
	}
	return "", false
}

// AgentRead reads the pane of the agent target names (resolve), as
// PaneRead reads a pane; a target that names nothing is agent_not_found.
func (s *Shim) AgentRead(ctx context.Context, target string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	src, format := o.Source, o.Format
	if src == "" {
		src = herdr.SourceRecentUnwrapped
	}
	if format == "" {
		format = herdr.FormatText
	}
	spec, err := readSpec(mAgentRead, src, format, o.Lines)
	if err != nil {
		return herdr.ReadResult{}, err
	}
	pane, err := s.resolve(ctx, target)
	if err != nil {
		return herdr.ReadResult{}, err
	}
	scr, err := s.b.Read(ctx, pane, spec)
	if err != nil {
		return herdr.ReadResult{}, herdrError(onAgent(mAgentRead), err)
	}
	return readResult(pane, src, format, scr), nil
}

// AgentSendKeys presses keys in the pane of the agent target names
// (resolve), as PaneSendKeys does: a key outside the vocabulary is
// invalid_key before any is pressed, a target that names nothing
// agent_not_found. The keys a dialog gets are the callers': they read the
// screen right before each.
func (s *Shim) AgentSendKeys(ctx context.Context, target string, keys ...string) error {
	ks := make([]terminal.Key, len(keys))
	for i, k := range keys {
		ks[i] = terminal.Key(k)
	}
	if err := terminal.CheckKeys(ks...); err != nil {
		return herdrError(keysOnAgent(mAgentSendKey), err)
	}
	pane, err := s.resolve(ctx, target)
	if err != nil {
		return err
	}
	return herdrError(keysOnAgent(mAgentSendKey), s.b.Keys(ctx, pane, ks...))
}

// keysOnAgent is a call that presses keys for an agent.
func keysOnAgent(method string) call {
	return call{method, herdr.CodeAgentNotFound, herdr.CodeInvalidKey}
}

// AgentRename does nothing: the registry holds an agent's name, and the
// Names source gives it to the shim.
func (s *Shim) AgentRename(context.Context, string, string) error { return nil }

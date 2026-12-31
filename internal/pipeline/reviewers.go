package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	// transcriptMax: only a captured stdout this short is classified when its
	// command failed (a tool may print its login or usage error there).
	transcriptMax  = 3000
	transcriptTail = 15
)

// exitError is a shell role's command that finished with an exit status
// outside the role's ok_status.
type exitError struct {
	role   string
	status int
}

func (e *exitError) Error() string {
	return fmt.Sprintf("%s exited with status %d", e.role, e.status)
}

// runRole runs one non-judge role and returns its report; the run ends
// final.
func (rd *round) runRole(ctx context.Context, role config.Role, run store.Run) RoleReport {
	path := rd.reportPath(run, role)
	t, anchor, early := rd.turn(ctx, role, run, path)
	if early != nil {
		return *early
	}
	if t.run.ID != "" {
		run = t.run // a continuation on a fallback model
	}
	return rd.finishReviewer(ctx, role, run, path, anchor, t)
}

// turn prompts role (an agent session) or runs its command (a shell role)
// and waits for the turn to end. A session turn that ended on its model's
// own limit continues on the kind's fallback models (reviewerFallbacks), and
// one the network cut off is asked to go on (goOn); the returned turn is then
// the last continuation's. anchor locates the last prompt in the pane text. early is set when the role ended without a turn
// (a prompt that could not be rendered, no pane, a busy shell,
// cancellation); its run is final then.
func (rd *round) turn(ctx context.Context, role config.Role, run store.Run, path string) (t turn, anchor string, early *RoleReport) {
	if err := setAside(path); err != nil {
		rd.finishRun(ctx, run.ID, store.RunFailed, ReportFailed, err.Error())
		rep := rd.newReport(role, run.ID)
		rep.Status, rep.Detail = ReportFailed, execx.Redact(err.Error())
		return turn{}, "", &rep
	}
	if role.IsShell() {
		return rd.shellTurn(ctx, role, run, path)
	}
	kind, data := rd.roleData(role, run.ID, path)
	text, err := rd.r.Agents.RolePrompt(role, kind, data)
	if err != nil {
		rd.finishRun(ctx, run.ID, store.RunFailed, ReportFailed, err.Error())
		rep := rd.newReport(role, run.ID)
		rep.Status, rep.Detail = ReportFailed, execx.Redact(err.Error())
		return turn{}, "", &rep
	}
	rd.setMark(role, run.ID, text)
	rd.event(ctx, "info", "round.reviewer", fmt.Sprintf("prompting %s (run %s, %s)", role.Name, run.ID, kind), map[string]any{"run": run.ID, "role": run.Role})
	anchor = rd.in.TargetSHA
	if strings.Contains(text, path) {
		anchor = path
	}
	began := rd.r.now()
	t, anchor = rd.reviewerFallbacks(ctx, role, rd.submitAndWait(ctx, run, text, rd.timeout(role), "", nil), path, anchor)
	t, anchor = rd.goOn(ctx, role, t, path, anchor, began) // go_on.go: a turn the network cut off
	if t.kind == waitTimeout {
		t, anchor = rd.timeUp(ctx, role, t, path, anchor)
	}
	return t, anchor, nil
}

// timeUpAnchor opens timeUpText: words short enough to stay on one line of
// any pane, where the screen of a turn that ends after the time-up starts.
const timeUpAnchor = "Time is up:"

// timeUpText is the last call to a reviewer whose time ran out: its budget,
// its report file and the marker its report starts with (timeUpMark, ""
// when its prompt named none).
const timeUpText = timeUpAnchor + " this review had %s. Stop every background task you started with TaskStop and start nothing new. " +
	"Write the report to %s now with what you found so far%s, list the checks you stopped or did not run as pending, and end your turn."

// timeUpMark names the report's first line in timeUpText.
const timeUpMark = " (its first line: `%s`)"

// StopBackgroundText is the one message an interrupted reviewer that left
// background work running gets (stopBackground): one that timed out or
// ended without its report (stopReviewer), or that the round's end cut
// short (endStages). The engine tells it again to a finished round's agent
// still at work (its busy_stale.go).
const StopBackgroundText = "This review is over. Stop every background task you started with TaskStop and do nothing else."

// headMovedStopText is that message for a reviewer a push cut short
// (restart): the restart prompt follows it, so it does not say that the
// review is over.
const headMovedStopText = "The PR head moved, so stop here. Stop every background task you started with TaskStop and do nothing else. " +
	"The next message restarts the review on the new head."

// timeUp gives a session reviewer whose turn t ran out of time one last
// call (the live case: a spec run in the background, the report not
// written): Agents.Tell asks its agent, within the same run, to stop its
// background tasks (TaskStop) and write its report now, and the run is
// waited for until TimeUpGrace after the ask: the note's own wait (a text
// typed before and not proven yet, then the stop of an agent at work where
// the backend types only at rest: at most 2 m 30 s) counts against the
// grace, in whole seconds (a note that went at once leaves the whole
// grace, as the event says). A turn that then ends is read as any ended turn (its report, else
// missing); one that does not is the timeout it was. A time-up that cannot
// be sent leaves the timeout as it is.
//
// Once the note went out, the screen is read from it on (timeUpAnchor in
// place of anchor): where the backend stops an agent at work before it
// tells it anything (herdr-core), the interrupt magnum pressed shows above
// the note ("Interrupted", "Conversation interrupted"), and a turn that
// ends without its report reads missing there as on herdr, never stalled.
// The report's path, the anchor before, wraps with the note in a narrow
// pane and is then found nowhere after it.
func (rd *round) timeUp(ctx context.Context, role config.Role, t turn, path, anchor string) (turn, string) {
	if role.IsShell() || ctx.Err() != nil {
		return t, anchor
	}
	budget := durationWords(rd.timeout(role))
	mark := ""
	if id := rd.markOf(role); id != "" {
		mark = fmt.Sprintf(timeUpMark, agents.ReportMarker(id))
	}
	asked := rd.r.now()
	if err := rd.r.Agents.Tell(ctx, t.run, fmt.Sprintf(timeUpText, budget, path, mark)); err != nil {
		if sendHeld(err) { // refused.go: its session holds a refusal, or whether it does is unknown; nothing typed
			rd.finishRun(ctx, t.run.ID, store.RunAbandoned, refusedStatus(err), err.Error())
			return turn{kind: waitRefused, run: t.run, err: err, unsent: true}, anchor
		}
		rd.warn(ctx, "%s ran out of its %s and could not be asked for its report: %v", role.Name, budget, err)
		return t, anchor
	}
	grace := TimeUpGraceLeft(rd.r.now().Sub(asked))
	rd.event(ctx, "warn", "round.time_up", fmt.Sprintf("%s ran out of its %s: asked it to write its report now, waiting %s more (run %s)",
		role.Name, budget, durationWords(grace), t.run.ID), map[string]any{"run": t.run.ID, "role": role.Name, "grace": grace.String()})
	next := rd.wait(ctx, t.run.ID, grace, "", nil)
	if next.kind == waitTimeout {
		next.err = fmt.Errorf("pipeline: %s run %s: no report after its %s and %s more", role.Name, t.run.ID, budget, durationWords(TimeUpGrace))
	}
	return next, timeUpAnchor
}

// TimeUpGraceLeft is the part of TimeUpGrace a time-up note that took took
// to go leaves (the note's own wait counts against the grace), in whole
// seconds, so a note that went at once leaves the whole grace, and never
// less than a second, so the wait it bounds always ends.
func TimeUpGraceLeft(took time.Duration) time.Duration {
	return max((TimeUpGrace - took).Round(time.Second), time.Second)
}

// durationWords spells a duration for a prompt or a message: "40 minutes",
// "2 hours", "1 minute"; anything else as Go writes it.
func durationWords(d time.Duration) string {
	unit := func(n int64, word string) string {
		if n == 1 {
			return "1 " + word
		}
		return fmt.Sprintf("%d %ss", n, word)
	}
	switch {
	case d > 0 && d%time.Hour == 0:
		return unit(int64(d/time.Hour), "hour")
	case d > 0 && d%time.Minute == 0:
		return unit(int64(d/time.Minute), "minute")
	case d > 0 && d%time.Second == 0 && d < time.Minute:
		return unit(int64(d/time.Second), "second")
	}
	return d.String()
}

// setAside renames a report file present before its role is prompted to
// <name>.prev: report paths are per head, not per run, so a file there now
// was written by an earlier run (a reviewer that kept working after its run
// ended) and must never pass for this run's report. The round's start set
// aside what was there then (setAsideStale); this catches what arrived
// since.
func setAside(path string) error {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = os.Rename(path, path+".prev")
	}
	if err != nil {
		return fmt.Errorf("pipeline: set aside the stale %s: %w", filepath.Base(path), err)
	}
	return nil
}

// roleData fills a session role's prompt for run runID: the rereview prompt
// (and mode) for a rereview round after an earlier review, else the initial
// one; after a restart on a newer head the role's restart prompt when it
// has one. The effort is the role's for the round (config.Role.EffortFor).
func (rd *round) roleData(role config.Role, runID, path string) (string, agents.RoleData) {
	in := rd.in
	prev, forcePushed, baseMerged := rd.reviewersSince()
	rereview := rd.reviewersRereview()
	effort := role.EffortFor(rereview)
	d := agents.RoleData{
		URL: rd.pr.URL, Owner: rd.owner, Repo: rd.name, Number: in.PR.Number,
		HeadSHA: in.TargetSHA, BaseSHA: in.BaseSHA, BaseRef: rd.baseRef(), ReportPath: path,
		Model: rd.r.Config.RoleModel(role), Effort: effort, EffortInPrompt: rd.effortInPrompt(role, effort),
		Mode: agents.ModeInitial, NotesPath: in.NotesPath, NotesParts: rd.notesParts, HistoryFile: rd.historyFile, DocsFile: rd.docsFile, PrepassFile: rd.prepassFile, EvidenceMap: rd.evidenceMap(),
		Stakes: rd.r.Config.StakesFor(rd.owner + "/" + rd.name), Strict: rd.strict(), Blind: in.Blind, PostMerge: in.PostMerge,
		Budget: durationWords(rd.timeout(role)), RunID: runID,
		Magnum: rd.r.Layout.Binary(), Checkout: in.SlotPath, Role: role.Name,
	}
	if l := in.Local; l != nil {
		d.DescriptionFile = l.DescriptionFile
	}
	kind := config.PromptInitial
	if rereview {
		kind, d.Mode, d.PreviousHeadSHA, d.ForcePushed, d.BaseMerged = config.PromptRereview, agents.ModeRereview, prev, forcePushed, baseMerged
		if !in.Since.IsZero() {
			d.Since = in.Since.UTC().Format(time.RFC3339)
		}
	}
	if from := rd.restartedFrom; from != "" && from != in.TargetSHA && role.PromptFile(config.PromptRestart) != "" {
		kind, d.Mode, d.RestartedFrom = config.PromptRestart, agents.ModeRestart, from
	}
	return kind, d
}

// effortInPrompt reports whether a prompt must ask role's agent for effort
// in words: its kind sets the effort only through launch args (a running
// session cannot switch) and effort is not the role's launch effort.
func (rd *round) effortInPrompt(role config.Role, effort string) bool {
	if effort == "" || effort == role.Effort || rd.r.Config == nil {
		return false
	}
	k, ok := rd.r.Config.KindSpec(role.AgentKind())
	return ok && len(k.Effort) > 0
}

// shellTurn types a shell role's line into its pane and waits for the done
// marker (or the role's timeout).
func (rd *round) shellTurn(ctx context.Context, role config.Role, run store.Run, path string) (turn, string, *RoleReport) {
	end := func(to, status, detail string) (turn, string, *RoleReport) {
		rep := rd.newReport(role, run.ID)
		rep.Status, rep.Detail = status, detail
		if status == ReportCancelled {
			rep.Detail = ""
		}
		rd.finishRun(ctx, run.ID, to, status, detail)
		return turn{}, "", &rep
	}
	sess, err := rd.r.Store.LiveSessionByPRRole(ctx, rd.pr.ID, role.Name)
	if err != nil || store.Deref(sess.HerdrPaneID) == "" {
		if ctx.Err() != nil {
			rep := rd.newReport(role, run.ID)
			rep.Status = ReportCancelled
			return turn{}, "", &rep
		}
		return end(store.RunAbandoned, ReportNoSession, "no live "+role.Name+" pane")
	}
	pane := *sess.HerdrPaneID
	marker := agents.DoneMarker(run.ID)
	anchor := agents.CommandAnchor(marker)
	line, err := rd.r.Agents.ShellLine(ctx, rd.pr.ID, role, agents.ShellData{
		Title:      agents.TaggedTitle(rd.r.AgentTag, rd.name, rd.pr.Number, agents.Role(role.Name)),
		ReportPath: path, Marker: marker, RunID: run.ID,
		BaseRef: rd.baseRef(), BaseSHA: rd.in.BaseSHA, HeadSHA: rd.in.TargetSHA, URL: rd.pr.URL,
		Model: rd.r.Config.RoleModel(role), Effort: role.EffortFor(rd.reviewersRereview()),
		Checkout: rd.in.SlotPath,
	})
	if err != nil {
		return end(store.RunFailed, ReportFailed, execx.Redact(err.Error()))
	}
	rd.setMark(role, run.ID, line)
	if err := rd.r.Store.TransitionRun(ctx, run.ID, []string{store.RunPending}, store.RunSubmitted, func(u *store.RunUpdate) {
		u.Set("session_id", sess.ID)
		u.Set("prompt_text", execx.Redact(line))
		u.Set("submitted_at", rd.r.now())
	}); err != nil {
		if ctx.Err() != nil {
			rep := rd.newReport(role, run.ID)
			rep.Status = ReportCancelled
			return turn{}, "", &rep
		}
		return end(store.RunFailed, ReportFailed, execx.Redact(err.Error()))
	}
	run.SessionID = &sess.ID
	rd.event(ctx, "info", "round.reviewer", fmt.Sprintf("running %s in pane %s (run %s)", role.Name, pane, run.ID), map[string]any{"run": run.ID, "role": run.Role})

	status, err := rd.r.Agents.RunShell(ctx, rd.pr, role, pane, line, marker, rd.timeout(role))
	switch {
	case err == nil:
		if terr := rd.r.Store.TransitionRun(context.WithoutCancel(ctx), run.ID, []string{store.RunSubmitted}, store.RunEnded,
			func(u *store.RunUpdate) { u.Set("ended_at", rd.r.now()) }); terr != nil {
			rd.logErr(ctx, terr, "pipeline: end %s run %s: %v", role.Name, run.ID, terr)
		}
		if status != agents.ShellStatusUnknown && !role.StatusOK(status) {
			return turn{kind: waitFailed, run: run, err: &exitError{role: role.Name, status: status}}, anchor, nil
		}
		return turn{kind: waitEnded, run: run}, anchor, nil
	case pushCut(ctx):
		// The restart interrupts the command and settles its run.
		return turn{kind: waitCancelled, run: run, err: ctx.Err()}, anchor, nil
	case ctx.Err() != nil:
		// Nobody will read the command's output, and left running it would
		// hold the pane: the next round's command would find it busy. A
		// round that ends itself (a refusal) stops it as a restart does;
		// a shutdown or an abort leaves it its one ctrl+c.
		if _, refused := errors.AsType[*refusedError](context.Cause(ctx)); refused {
			stopped := rd.endShell(ctx, role, run)
			return end(store.RunFailed, ReportCancelled, "round cancelled; "+stopped)
		}
		rd.interrupt(ctx, role, run, false)
		return end(store.RunFailed, ReportCancelled, "round cancelled")
	case errors.Is(err, agents.ErrBusy):
		return end(store.RunFailed, ReportBusy, execx.Redact(err.Error()))
	case errors.Is(err, agents.ErrHumanActive):
		return end(store.RunFailed, ReportHumanActive, execx.Redact(err.Error()))
	case errors.Is(err, agents.ErrTimeout):
		return turn{kind: waitTimeout, run: run, err: err}, anchor, nil
	}
	return turn{kind: waitFailed, run: run, err: err}, anchor, nil
}

// finishReviewer turns a role's turn into its report status and final run
// state. anchor locates this round's prompt in the pane text.
func (rd *round) finishReviewer(ctx context.Context, role config.Role, run store.Run, path, anchor string, t turn) RoleReport {
	rep := rd.newReport(role, run.ID)
	detail := func(err error) string {
		if err == nil {
			return ""
		}
		return execx.Redact(err.Error())
	}
	switch t.kind {
	case waitCancelled:
		rep.Status = ReportCancelled
		return rep
	case waitRefused:
		rep.Status, rep.Detail = refusedStatus(t.err), detail(t.err)
		sendRefused(t.err, &rep) // refused.go: a Codex session that holds a refusal took nothing
		return rep               // run already abandoned
	case waitFailed:
		rep.Status, rep.Detail = ReportFailed, detail(t.err)
		if errors.Is(t.err, agents.ErrBlocked) {
			rep.Status, rep.Unsent = string(agents.HealthBlocked), t.unsent
			if rd.loginGone(ctx, role, t) { // login_wait.go: no dialog
				rep.Status = string(agents.HealthLoginRequired)
			}
		}
		if exit, ok := errors.AsType[*exitError](t.err); ok {
			// The command failed: what it wrote is no report, but its output
			// may name why (a refusal ends the round, a usage limit pauses
			// the tool).
			if h, ok := rd.shellRefusal(ctx, role, run, path, anchor); ok {
				rep.Status, rep.Detail, rep.Health = string(h.Kind), h.Detail+" ("+exit.Error()+")", &h
			} else if h := rd.failureHealth(ctx, role, run, path, anchor); h.Kind != agents.HealthOK {
				rep.Status, rep.Detail, rep.Health = string(h.Kind), h.Detail+" ("+exit.Error()+")", &h
			}
		} else if r, ok := rd.reportFile(role, run, path); ok {
			// A run failed externally after the report was written.
			rep = r
		}
		stopped := ""
		if _, exited := errors.AsType[*exitError](t.err); role.IsShell() && !exited {
			// The wait failed, not the command: it may still run.
			stopped = rd.endShell(ctx, role, run)
		}
		rd.finishReviewerRun(ctx, role, run, rep, stopped)
		return rep
	case waitTimeout, waitLost:
		stopped := ""
		if t.kind == waitTimeout {
			stopped = rd.stopReviewer(ctx, role, run)
			rep.Status = ReportTimeout
		} else {
			rep.Status = ReportLost
		}
		rep.Detail = detail(t.err)
		if r, ok := rd.reportFile(role, run, path); ok {
			r.Detail = "report present, but the role did not finish: " + rep.Status
			rep = r
		}
		rd.finishReviewerRun(ctx, role, run, rep, stopped)
		return rep
	}
	// waitEnded (or waitResult, unused for these roles). A shell command's
	// tool may print its refusal and still exit 0.
	if role.IsShell() {
		if h, ok := rd.shellRefusal(ctx, role, run, path, anchor); ok {
			rep.Status, rep.Detail, rep.Health = string(h.Kind), h.Detail, &h
			rd.finishReviewerRun(ctx, role, run, rep, "")
			return rep
		}
	}
	rep = rd.checkReport(ctx, role, run, path, anchor)
	stopped := ""
	if rep.Status == ReportMissing && role.IsAgent() {
		stopped = rd.stopReviewer(ctx, role, run)
	}
	rd.finishReviewerRun(ctx, role, run, rep, stopped)
	return rep
}

// stopReviewer interrupts a reviewer whose run magnum ends without its
// report (timed out, or ended without writing it), so it does not go on
// working in the checkout once the round moves on, stops the background
// work it left running (stopBackground, StopBackgroundText) and says what it
// did for the run's event.
func (rd *round) stopReviewer(ctx context.Context, role config.Role, run store.Run) string {
	if role.IsShell() {
		return rd.endShell(ctx, role, run)
	}
	rd.interrupt(ctx, role, run, false)
	note := "interrupted " + role.Name
	if bg := rd.stopBackground(ctx, role, run, StopBackgroundText, true); bg.note != "" {
		note += "; " + bg.note
	}
	return note
}

// endShell stops the command of a shell role's run that magnum ends before
// the command did (it timed out, its wait failed, its goroutine panicked):
// the run's interrupt, then stopShell's waits, presses and StopShell, as a
// cut gets. A command magnum cannot prove stopped stays on the round's
// books (rd.unresolved, keepUnresolved): the round looks again while it
// waits for its other roles and at its end (shell_retry.go), and a restart
// stops it again, and does not switch the checkout while it may run. The run
// keeps its outcome. It says what it did for the run's event.
func (rd *round) endShell(ctx context.Context, role config.Role, run store.Run) string {
	ended := rd.r.now()
	rd.interrupt(ctx, role, run, false)
	if err := rd.stopShell(ctx, run); err != nil {
		rd.keepUnresolved(role.Name, run, ended)
		rd.warn(ctx, "%s still runs after magnum ended its run %s, and magnum could not stop it: %s", role.Name, run.ID, execx.Redact(err.Error()))
		return "interrupted " + role.Name + "; it still runs"
	}
	return "interrupted " + role.Name
}

// bgStop is what was done about the background work an interrupted agent
// left running: note says it ("" = nothing: none runs, or its transcript
// cannot be read), and failed is set when some of it still runs (the agent
// could not be told, or work was left after StopGrace).
type bgStop struct {
	note   string
	failed bool
}

// stopBackground stops the background work that role's agent, whose turn
// on run was interrupted, started during the run and left running, and
// says what it did (bgStop; nothing when none runs or its transcript cannot
// be read: a codex agent, a shell role). An interrupt does not stop a
// claude agent's background work, whose notifications would resume it: the
// agent is told once, within the run, to stop it with TaskStop and do
// nothing else (text, askStop), and the transcript is read again until
// none is left or StopGrace passed (backgroundStopped). settle first waits
// for the interrupted turn to end (waitIdle), so the message does not land
// in it; a caller that waited already passes false. The note counts what
// is left. Work the agent could not be told to stop, or left after
// StopGrace, is ended (endLeftovers).
func (rd *round) stopBackground(ctx context.Context, role config.Role, run store.Run, text string, settle bool) bgStop {
	n, bg := rd.askStop(ctx, role, run, text, settle)
	if n > 0 {
		bg = rd.backgroundStopped(ctx, run, n)
	}
	return rd.endLeftovers(ctx, role, run, bg)
}

// eventLeftoversEnded is recorded (info) when the round ends the processes
// an agent left running (endLeftovers): its role, its run and their count.
const eventLeftoversEnded = "round.leftovers_ended"

// endLeftovers ends the processes role's agent left running when its
// background work could not be stopped (bg.failed: the stop note failed,
// or the work ran on past StopGrace): the shells its own process started,
// with what runs under them, never the agent itself (Agents.EndLeftovers).
// A review round once ended with such a shell loop still polling, and its
// agent stayed at work for some 40 hours, holding the PR's next round.
// bg's note says how many it ended (or why it could not), and an event
// names the role and the count.
func (rd *round) endLeftovers(ctx context.Context, role config.Role, run store.Run, bg bgStop) bgStop {
	if !bg.failed || !role.IsAgent() {
		return bg
	}
	n, err := rd.r.Agents.EndLeftovers(context.WithoutCancel(ctx), run)
	switch {
	case err != nil:
		bg.note += fmt.Sprintf("; could not end its leftover processes: %v", err)
	case n > 0:
		bg.note += fmt.Sprintf("; ended its %s", LeftoverProcesses(n))
		rd.event(ctx, "info", eventLeftoversEnded,
			fmt.Sprintf("%s: ended %s its agent left running after its run (SIGTERM to the shells it started, never the agent)",
				role.Name, LeftoverProcesses(n)),
			map[string]any{"role": role.Name, "run": run.ID, "processes": n})
	}
	return bg
}

// LeftoverProcesses spells n leftover processes (the engine's second line,
// busy_stale.go, words its count the same way).
func LeftoverProcesses(n int) string {
	if n == 1 {
		return "1 leftover process"
	}
	return fmt.Sprintf("%d leftover processes", n)
}

// askStop is stopBackground's message: it tells role's agent, when its
// transcript shows background work of the run still running, to stop it
// (text), and returns how many tasks it was told to stop (0 = it was not
// told, and bg says why when that is worth saying: the work runs on).
func (rd *round) askStop(ctx context.Context, role config.Role, run store.Run, text string, settle bool) (int, bgStop) {
	bg := context.WithoutCancel(ctx)
	n, ok := rd.r.Agents.BackgroundTasks(bg, run)
	if !ok || n == 0 {
		return 0, bgStop{}
	}
	if !role.IsAgent() || ctx.Err() != nil {
		return 0, bgStop{note: fmt.Sprintf("%s it started still %s", backgroundTasks(n), runVerb(n)), failed: true}
	}
	if settle {
		rd.waitIdle(ctx, role, run, rd.r.now().Add(InterruptWait))
	}
	if err := rd.r.Agents.Tell(bg, run, text); err != nil {
		return 0, bgStop{note: fmt.Sprintf("%s it started still %s (could not ask it to stop: %v)", backgroundTasks(n), runVerb(n), err), failed: true}
	}
	return n, bgStop{}
}

// backgroundStopped reads what is left of the n background tasks run's
// agent was told to stop (backgroundLeft) and says so.
func (rd *round) backgroundStopped(ctx context.Context, run store.Run, n int) bgStop {
	note := fmt.Sprintf("asked it to stop the %s it started", backgroundTasks(n))
	switch left, ok := rd.backgroundLeft(ctx, run); {
	case !ok:
		return bgStop{note: note}
	case left == 0:
		return bgStop{note: note + ": it did"}
	default:
		return bgStop{note: note + fmt.Sprintf(": %d still %s after %s", left, runVerb(left), durationWords(StopGrace)), failed: true}
	}
}

// backgroundLeft reads the background tasks run's agent left running until
// none is left, StopGrace passed or ctx ends, and returns how many are (ok
// false: its transcript could not be read).
func (rd *round) backgroundLeft(ctx context.Context, run store.Run) (int, bool) {
	deadline := rd.r.now().Add(StopGrace)
	for {
		n, ok := rd.r.Agents.BackgroundTasks(context.WithoutCancel(ctx), run)
		if !ok || n == 0 || !rd.r.now().Before(deadline) || rd.r.sleep(ctx, rd.r.poll()) != nil {
			return n, ok
		}
	}
}

// backgroundTasks spells n background tasks: "1 background task", "2
// background tasks".
func backgroundTasks(n int) string {
	if n == 1 {
		return "1 background task"
	}
	return fmt.Sprintf("%d background tasks", n)
}

// runVerb is "runs" for one, else "run".
func runVerb(n int) string {
	if n == 1 {
		return "runs"
	}
	return "run"
}

// finishReviewerRun records role's run as its report says; stopped is what
// stopReviewer did, added to the warning ("" = nothing).
func (rd *round) finishReviewerRun(ctx context.Context, role config.Role, run store.Run, rep RoleReport, stopped string) {
	if rep.Status == ReportOK {
		rd.finishRun(ctx, run.ID, store.RunVerified, rep.Status, rep.Detail)
		return
	}
	msg := rep.Detail
	if msg == "" {
		msg = rep.Status
	}
	rd.finishRun(ctx, run.ID, store.RunFailed, rep.Status, msg)
	if stopped != "" {
		msg += "; " + stopped
	}
	rd.event(ctx, "warn", "round.reviewer", fmt.Sprintf("%s report %s: %s", role.Name, rep.Status, msg), map[string]any{"run": run.ID, "role": run.Role, "status": rep.Status})
	rd.pauseAtOnce(ctx, role, rep)
}

// pauseAtOnce pauses the role's tool through Runner.OnPause when its run
// proved the tool logged out or over its usage limit, so other rounds stop
// starting that kind's roles while this one goes on without the role; the
// round's settle pauses it again from the report, which the engine folds
// into the pause already made. A reviewer's login failure paused its tool
// only when the round settled, half an hour later on 2026-10-12, after the
// operator had logged in again.
func (rd *round) pauseAtOnce(ctx context.Context, role config.Role, rep RoleReport) {
	if rd.r.OnPause == nil || rep.Health == nil || rep.Kind == "" {
		return
	}
	if rep.Health.Kind != agents.HealthLoginRequired && rep.Health.Kind != agents.HealthUsageLimit {
		return
	}
	p := Pause{Kind: string(rep.Health.Kind), Tool: rep.Kind, Detail: rep.Detail, Proven: true, ProvenAt: rd.r.now(), RunID: rep.RunID} // the run just ended
	if rep.Health.ResetAt != nil {
		p.Until = *rep.Health.ResetAt
	}
	rd.r.OnPause(ctx, p)
	rd.logf("pipeline: %s: %s paused at once (%s)", role.Name, rep.Kind, rep.Health.Kind)
}

// reportFile reports a present, non-empty report of this round's run as ok
// (see reportProblem). Its text is never classified: a review that
// discusses usage limits or 401s is still a review.
func (rd *round) reportFile(role config.Role, run store.Run, path string) (RoleReport, bool) {
	if rd.reportProblem(role, path) != "" {
		return RoleReport{}, false
	}
	rep := rd.newReport(role, run.ID)
	rep.Status, rep.Path = ReportOK, path
	return rep, true
}

// reportProblem says why the file at path is not role's report this round
// ("" = it is): absent, empty (nothing but its marker line), or stale. A
// role whose prompt or line named its run's marker (rd.marks) has a report
// only when the report's first line is that marker: one without it, or
// with another run's, was written by another run (a reviewer that kept
// working after its run ended, on the same head) and is stale.
func (rd *round) reportProblem(role config.Role, path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "finished without writing " + filepath.Base(path)
	}
	got, rest := agents.ReportRun(b)
	if len(b) == 0 || (got != "" && len(bytes.TrimSpace(rest)) == 0) {
		return "empty " + filepath.Base(path)
	}
	switch want := rd.markOf(role); {
	case want == "" || got == want:
		return ""
	case got == "":
		return "stale report (no run marker)"
	default:
		return "stale report from run " + got
	}
}

// setMark records the run role's report must name: runID when text, the
// prompt or shell line that started it, names its marker, else none.
func (rd *round) setMark(role config.Role, runID, text string) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	if !strings.Contains(text, agents.ReportMarker(runID)) {
		delete(rd.marks, role.Name)
		return
	}
	if rd.marks == nil {
		rd.marks = map[string]string{}
	}
	rd.marks[role.Name] = runID
}

// markOf is the run role's report must name ("" = any report counts).
func (rd *round) markOf(role config.Role) string {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	return rd.marks[role.Name]
}

// failureHealth classifies the output of a shell command that failed: its
// pane after this run's command line, else (capture "stdout") the tail of a
// short captured stdout, where a tool may print its login or usage error.
// Only login_required, usage_limit (a model limit too: a shell cannot switch
// models) and overloaded count.
func (rd *round) failureHealth(ctx context.Context, role config.Role, run store.Run, path, anchor string) agents.Health {
	pauses := func(h agents.Health) bool {
		return h.Kind == agents.HealthLoginRequired || h.Kind == agents.HealthUsageLimit || h.Kind == agents.HealthOverloaded
	}
	if h := asUsageLimit(rd.paneHealth(ctx, role, run, anchor)); pauses(h) {
		return h
	}
	if role.Capture == config.CaptureStdout {
		if st, err := os.Stat(path); err == nil && st.Size() <= transcriptMax {
			if b, err := os.ReadFile(path); err == nil {
				if h := asUsageLimit(rd.classify(role.AgentKind(), tailLines(string(b), transcriptTail))); pauses(h) {
					return h
				}
			}
		}
	}
	return agents.Health{Kind: agents.HealthOK}
}

// checkReport inspects a finished role: the report on disk, else the pane's
// health (a model limit still on screen had no fallback left: a usage
// limit), else a refusal its Codex rollout records (the pane scrolled). A
// missing report's detail names the network error that cut the turn off.
func (rd *round) checkReport(ctx context.Context, role config.Role, run store.Run, path, anchor string) RoleReport {
	rep := rd.newReport(role, run.ID)
	if rd.helperRefused(ctx, role, run, &rep) { // refused.go
		return rep
	}
	problem := rd.reportProblem(role, path)
	if problem == "" {
		rep.Status, rep.Path = ReportOK, path
		return rep
	}
	rep.Status, rep.Detail = ReportMissing, problem
	h := asUsageLimit(rd.paneHealth(ctx, role, run, anchor))
	if h.Kind == agents.HealthOK {
		if r, ok := rd.rolloutRefusal(ctx, role, run); ok {
			h = r
		}
	}
	if h.Kind != agents.HealthOK {
		rep.Status, rep.Detail, rep.Health = string(h.Kind), h.Detail, &h
	} else if te, ok := rd.cutOff(ctx, role, turn{kind: waitEnded, run: run}); ok { // go_on.go: also after the asks to go on
		rep.Detail += ": its turn was cut off: " + te.Message
	}
	return rep
}

// reportPath is the run's report file (NewRun fills it from the layout).
func (rd *round) reportPath(run store.Run, role config.Role) string {
	if p := store.Deref(run.ReportPath); p != "" {
		return p
	}
	return filepath.Join(rd.dir, role.ReportFile())
}

// timeout is the role's turn timeout (config.Role.Timeout; config defaults
// it from daemon.judge_timeout / reviewer_timeout and refuses <= 0).
func (rd *round) timeout(role config.Role) time.Duration { return role.Timeout.Duration }

// reviewersRereview reports whether the round's reviewers re-review the
// commits since the previous review (their rereview prompts and effort): a
// re-review, or a recovery whose judge alone started fresh on purpose (its
// prompt cache was cold, or its session served its max_session_rounds:
// RoundInput.ColdJudge), with a previous head; a completion's reviewers
// re-review as the round it completes had them (Completion.Since).
func (rd *round) reviewersRereview() bool {
	if c := rd.completion(); c != nil && rd.in.Kind != KindContinue {
		return c.Since != ""
	}
	k := rd.in.Kind
	return (k == KindRereview || k == KindRecovery && rd.in.ColdJudge) && rd.previousHead() != ""
}

// previousHead is the head the previous review covered.
func (rd *round) previousHead() string {
	if rd.in.Previous != nil && rd.in.Previous.SHA != "" {
		return rd.in.Previous.SHA
	}
	return store.Deref(rd.in.PR.ReviewedSHA)
}

// baseRef is the ref the roles diff against (RoleData/ShellData.BaseRef):
// origin/<base branch>, a ref already qualified kept as is.
func (rd *round) baseRef() string {
	b := rd.in.BaseRef
	if b == "" {
		b = rd.in.Repo.DefaultBranch
	}
	if b == "" {
		b = "master"
	}
	if strings.HasPrefix(b, "origin/") || strings.HasPrefix(b, "refs/") {
		return b
	}
	return "origin/" + b
}

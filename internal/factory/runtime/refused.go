package runtime

// A Codex refusal the factory reads outside a turn's end (DECISIONS "Nothing
// is typed into a Codex session that holds a refusal").
// Codex never works on content it refused: the agents manager types
// nothing into a Codex session that holds a refusal (agents.RefusedError),
// and the factory ends that session's work as a refused turn's end does
// (refusedRun). Before it starts a Codex session of a task's role (a
// launch, a restart, a resume, a talk, an ask) or sends a stage's prompt
// to one, it reads the refusals of the task's other Codex sessions, its
// liaison's too (codexClear); before a fixer on Codex, those of the PR
// work's and of its task's (fixerClear). A refusal found takes Codex off
// the task before any store read of its end, so a read that fails never
// leaves a Codex role on the work (DECISIONS "A Codex session starts on a
// PR only after its Codex sessions are read"). An observe pass reads each
// live idle Codex session (idleRefusal): a helper agent that outlived its
// parent's turn refuses while no text is due.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// errEarlierRefusal is a Codex role of a task or a PR's work that does not
// start, and gets no prompt, because one of the work's Codex sessions
// holds a refusal: its fallback takes the role.
var errEarlierRefusal = fmt.Errorf("a Codex session of this work holds a refusal: %w", agents.ErrCodexRefused)

// refusedHealth is the health of Codex's refusal te (agents.TurnEnd,
// agents.Manager.SessionRefusal): refused, a helper agent's naming the
// helper.
func refusedHealth(te agents.TurnError) agents.Health {
	h := agents.Health{Kind: agents.HealthRefused, Detail: te.Message}
	if te.Helper != "" {
		h.Detail = "helper agent " + te.Helper + ": " + te.Message
	}
	return h
}

// refusedReason is an EventRefused's reason for a refusal of kind.
func refusedReason(kind string, h agents.Health) string {
	return kind + ": " + cmpText(h.Detail, "a safety warning")
}

// refusedSend takes err, the error of a text for run runID: when the
// agents manager typed nothing because the Codex session holds a refusal
// (an agents.RefusedError), the run ends as a refused turn's end ends it
// (refusedRun), its events queued for the next Observe, and it reports
// true. Such an error is never a failed send whose recovery would start
// the role on Codex again. A session whose row cannot be read still ends
// the run so, by the run's owner, through a stand-in of the session that
// is not quit (a later read of the session, which stays refused, quits
// it). A session is told once its event is built. A refusal the gate found
// in a session of magnum's registry (rerr.Registry: never a row of the
// agents store, whose ids it does not name) ends the run so through a
// stand-in of no row; with no run to end, the next read before a Codex
// role starts finds it again (workClear) and marks the work.
func (r *Runtime) refusedSend(ctx context.Context, runID string, err error) bool {
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	if !ok {
		return false
	}
	ctx = context.WithoutCancel(ctx)
	var s store.Session
	serr := errForeignSession
	if rerr.Own() {
		s, serr = r.st.SessionByID(ctx, rerr.Session)
		if serr == nil {
			serr = r.fault("session")
		}
		if serr != nil {
			r.log.Warn("a refused Codex session: read its row; its run ends refused all the same", "session", rerr.Session, "err", serr)
		}
	}
	if serr != nil {
		s = store.Session{Role: rerr.Role, AgentKind: new(agents.KindCodex)}
		if rerr.Own() {
			s.ID = rerr.Session
		}
	}
	h := refusedHealth(rerr.End)
	var evs []Event
	switch run, err := r.runByID(ctx, runID); {
	case err == nil:
		if evs = r.refusedRun(ctx, s, run, h); len(evs) > 0 && s.ID != 0 {
			r.toldRefusal(s.ID)
		}
	case serr == nil:
		evs = r.refusedSession(ctx, s, h)
	}
	for _, ev := range evs {
		r.emit("", ev)
	}
	return true
}

// errForeignSession is a refused session of another registry than the
// agents store (agents.RefusedError.Own false): no row of the store to read.
var errForeignSession = errors.New("a session of another registry")

// runByID is run id's row; an empty id is none, read from nowhere.
func (r *Runtime) runByID(ctx context.Context, id string) (store.Run, error) {
	if id == "" {
		return store.Run{}, store.ErrNotFound
	}
	return r.st.RunByID(ctx, id)
}

// refusedRun ends run of session s on Codex's refusal h, by the run's
// owner row: a task's stage run (stageRefused), a turn on its liaison's
// row (liaisonRefused), a PR's fixer (fixerRefused). It returns the
// events.
func (r *Runtime) refusedRun(ctx context.Context, s store.Session, run store.Run, h agents.Health) []Event {
	t, pr, err := r.ownerOf(ctx, run.PRID)
	if ferr := r.fault("owner"); ferr != nil {
		t, pr, err = registry.Task{}, store.PR{}, ferr
	}
	switch {
	case errors.Is(err, errLiaisonRow):
		return r.liaisonRefused(ctx, s, pr, run, h)
	case errors.Is(err, errFixRow):
		return r.fixerRefused(ctx, s, pr, run, h)
	case err != nil:
		r.quitRefused(ctx, s)
		return nil
	}
	return r.stageRefused(ctx, t, s, run, h)
}

// stageRefused is the refused end of run, a stage role's turn in session
// s of task t: the role never runs again on Codex (calm: its task's Codex
// roles run as their fallback from now on), the run abandoned and its
// RoleRun failed:refused, the session quit, never prompted again, and an
// EventRefused of the run, which the stage takes (its Codex roles quit and
// relaunched as their fallback) and the engine marks the task for.
func (r *Runtime) stageRefused(ctx context.Context, t registry.Task, s store.Session, run store.Run, h agents.Health) []Event {
	kind := store.Deref(s.AgentKind)
	r.calm(run.TargetSHA, run.Role, t.ID, kind, true)
	r.abandon(ctx, run.ID, "refused: "+h.Detail)
	r.record(ctx, registry.RoleRun{AttemptID: run.TargetSHA, Role: run.Role, Ended: r.now(), Outcome: "failed:refused",
		EndWhy: textx.Clip(h.Detail, 300)})
	r.quitRefused(ctx, s)
	return []Event{{TaskID: t.ID, Role: run.Role, RunID: run.ID, Kind: EventRefused, Reason: refusedReason(kind, h)}}
}

// liaisonRefused is the refused end of run, a turn on task's liaison's row
// pr (the liaison's, or an Ask's): the task's refusal, as a stage agent's
// is, its session quit, and an EventRefused on the liaison's surface.
func (r *Runtime) liaisonRefused(ctx context.Context, s store.Session, pr store.PR, run store.Run, h agents.Health) []Event {
	id, ok := LiaisonTask(pr.NodeID)
	kind := store.Deref(s.AgentKind)
	if !ok || kind != agents.KindCodex {
		return nil
	}
	r.calm("", run.Role, id, kind, true)
	r.quitRefused(ctx, s)
	return []Event{{TaskID: id, Role: run.Role, RunID: run.ID, Kind: EventRefused, Reason: refusedReason(kind, h), Surface: SurfaceLiaison}}
}

// fixerRefused is the refused end of run, a PR fixer's turn on fix row
// pr: the run abandoned "refused: …", the session quit, and an
// EventRefused of the PR's work, which the engine marks the work for.
func (r *Runtime) fixerRefused(ctx context.Context, s store.Session, pr store.PR, run store.Run, h agents.Health) []Event {
	id, _ := FixWorkOf(pr.NodeID)
	r.endRun(ctx, run.ID, "refused: "+h.Detail)
	r.quitRefused(ctx, s)
	return []Event{{Work: id, Role: run.Role, RunID: run.ID, Kind: EventRefused, Reason: refusedReason(store.Deref(s.AgentKind), h)}}
}

// refusedSession is the refusal h of Codex session s read outside a
// text's send: one an observe pass read in an idle session (idleRefusal),
// one read in a session of the work before a Codex role starts or a step
// of the runtime's restarts one (codexClear, fixerClear). A run of the
// session's still in flight ends refused as a turn's end ends it
// (refusedRun: the stage's, the liaison's, the fixer's own refused end).
// With none, the session, when live, is quit, and on a task's row the
// event is on the session's surface (SurfaceSession: the engine marks the
// task and rebuilds its stage's run, whose Codex sessions quit), on its
// liaison's row on the liaison's, on a fix row the PR work's. Each
// session's refusal is told once, and only once its event is built: a
// store error before that leaves the telling to a later read.
func (r *Runtime) refusedSession(ctx context.Context, s store.Session, h agents.Health) []Event {
	if runs := r.sessionRuns(ctx, s); len(runs) > 0 {
		var evs []Event
		for _, run := range runs {
			evs = append(evs, r.refusedRun(ctx, s, run, h)...)
		}
		if len(evs) > 0 {
			r.toldRefusal(s.ID)
		}
		return evs
	}
	kind := store.Deref(s.AgentKind)
	pr, err := r.st.PRByID(ctx, s.PRID)
	if err == nil {
		err = r.fault("row")
	}
	if err != nil {
		r.quitRefused(ctx, s)
		return nil
	}
	ev := Event{Role: s.Role, Kind: EventRefused, Reason: refusedReason(kind, h)}
	_, _, call := CallPR(pr.NodeID)
	switch id, liaison := LiaisonTask(pr.NodeID); {
	case liaison:
		r.calm("", s.Role, id, kind, true)
		ev.TaskID, ev.Surface = id, SurfaceLiaison
	case call: // a PR's call liaison runs on Claude alone: no task's, no work's refusal
		r.quitRefused(ctx, s)
		return nil
	default:
		work, fix := FixWorkOf(pr.NodeID)
		if fix {
			ev.Work = work
			break
		}
		t, err := r.reg.TaskByID(ctx, int64(pr.Number))
		if err == nil {
			err = r.fault("task")
		}
		if err != nil {
			r.quitRefused(ctx, s)
			return nil
		}
		r.calm(pr.HeadSHA, s.Role, t.ID, kind, true)
		ev.TaskID, ev.Surface = t.ID, SurfaceSession
	}
	r.quitRefused(ctx, s)
	if !r.toldRefusal(s.ID) {
		return nil
	}
	return []Event{ev}
}

// fault is the store error a test injects into read, one of the reads of a
// refusal's end ("session", "owner", "row", "task"), of a fixer's work
// ("work", "fix-row") or of a work's Codex sessions before a start or a
// text ("rows", "sessions", and "work-sessions" for the rest of the work:
// workSessions; seams.readFault): nil in a daemon.
func (r *Runtime) fault(read string) error {
	if r.s.readFault == nil {
		return nil
	}
	return r.s.readFault(read)
}

// toldRefusal reports whether this is the first time session id's refusal
// is told; a later read of the session (its refusal stays in its
// rollouts) tells nothing more.
func (r *Runtime) toldRefusal(id int64) bool {
	return r.first("refused-session:" + strconv.FormatInt(id, 10))
}

// sessionRuns are the runs of session s still in flight: those it took,
// and, while it is live, its role's on its row that no session took yet.
func (r *Runtime) sessionRuns(ctx context.Context, s store.Session) []store.Run {
	runs, err := r.st.RunsByPR(ctx, s.PRID)
	if err != nil {
		return nil
	}
	live := s.State == store.SessionLive || s.State == store.SessionStarting
	var out []store.Run
	for _, run := range runs {
		if !inFlight(run) || run.Role != s.Role {
			continue
		}
		if (run.SessionID != nil && *run.SessionID == s.ID) || (run.SessionID == nil && live) {
			out = append(out, run)
		}
	}
	return out
}

// quitRefused quits session s, which holds a Codex refusal, when it is
// live: it is never prompted again, and nothing is retried.
func (r *Runtime) quitRefused(ctx context.Context, s store.Session) {
	if s.State != store.SessionLive && s.State != store.SessionStarting {
		return
	}
	if err := r.mgr.Quit(context.WithoutCancel(ctx), s); err != nil {
		r.log.Warn("quit a refused Codex session", "session", s.ID, "role", s.Role, "err", err)
	}
}

// idleRefusal reads live Codex session s, idle with no turn in flight
// (an observe pass's observation of it), for a refusal no read has seen:
// a helper agent that outlived its parent's turn and refused after its
// end. The read takes only what the session's rollouts gained since the
// last one, and looks again for a helper not written yet only past the
// agents' list age (agents.Manager.IdleRefusal): no text follows it, and
// the read before the next text looks for it (DECISIONS "Nothing is typed
// into a Codex session that holds a refusal"). A session that never had a
// prompt has no turn to hold one.
func (r *Runtime) idleRefusal(ctx context.Context, s store.Session) []Event {
	if store.Deref(s.AgentKind) != agents.KindCodex || s.LastPromptAt == nil {
		return nil
	}
	te, found, _ := r.mgr.IdleRefusal(s) // a read that cannot tell: the read before the next text types nothing (agents.ErrRefusalUnknown)
	if !found {
		return nil
	}
	return r.refusedSession(ctx, s, refusedHealth(te))
}

// codexClear reads, before role (as task t runs it) starts a Codex
// session or gets a prompt in one, the refusals of the task's Codex
// sessions, its liaison's row's too, in any state: one a quit, a park or
// a crash left unread. A refusal there is the task's: Codex is off the
// task in this runtime at once, before any store read of the refusal's end
// (RunsAs gives the fallback whatever those reads return), then its end
// (refusedSession: its events queued), and errEarlierRefusal is returned.
// Session target (0 for none) is left to the read of the text the caller
// types into it next (Send's role's live session): its refusal ends the run
// that text makes (refusedSend), the stage's own refused end. Then the rest
// of the task's work is read (workClear: its PRs' fix rows here, its PRs'
// sessions in magnum's registry), whose refusal is the task's too (an
// EventRefused of role on the session's surface). A read that fails before
// any refusal is found (a row, a row's sessions, the work) is a wait
// (codexWait), never clear: the role does not start and gets nothing until
// a later read says. A read a stop or a push cut is the context's error
// (readCut), no wait. A role of another kind reads nothing.
func (r *Runtime) codexClear(ctx context.Context, t registry.Task, role config.Role, target int64) error {
	if role.AgentKind() != agents.KindCodex || t.ID == 0 {
		return nil
	}
	rows, unread := r.taskRows(ctx, t.ID)
	refused, err := r.rowsRefused(ctx, rows, target, t.ID)
	switch {
	case refused:
		return fmt.Errorf("%s of %s: %w", role.Name, taskKey(t), errEarlierRefusal)
	case ctx.Err() != nil:
		return readCut(ctx)
	case unread != nil || err != nil:
		return codexWait(taskKey(t), cmp.Or(unread, err), CodexNeverHint)
	}
	refused, err = r.workClear(ctx, t.ID, 0, rows, Event{TaskID: t.ID, Role: role.Name, Surface: SurfaceSession})
	switch {
	case refused:
		return fmt.Errorf("%s of %s: %w", role.Name, taskKey(t), errEarlierRefusal)
	case ctx.Err() != nil:
		return readCut(ctx)
	case err != nil:
		return codexWait(taskKey(t), err, CodexNeverHint)
	}
	return nil
}

// codexWait is the wait of a Codex start or text whose read of who's Codex
// sessions failed (err): whether one holds a refusal is unknown, and
// nothing starts on Codex until a later read says, or until you take Codex
// off the work (hint names how).
func codexWait(who string, err error, hint string) *WaitError {
	return &WaitError{Who: "codex refusal", What: fmt.Sprintf("the Codex sessions of %s cannot be read for a refusal: %v; %s", who, err, hint)}
}

// readCut is the error of a read of a work's Codex sessions that a stop or
// a push cut (ctx ended): the context's error, never a "codex refusal"
// wait (the T6 fix-4 review's P3-3), whose words send you to take Codex
// off the work for good; nil while ctx runs.
func readCut(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("the work's Codex sessions are not read: %w", err)
	}
	return nil
}

// The ways out a wait on a read of a work's Codex sessions that stays
// unknown names: your mark of a task never for Codex (CodexNeverHint), or
// your flag of a PR (codexFlagHint), whose fallbacks then take its Codex
// roles.
const (
	CodexNeverHint = "`magnum factory codex-never <task>` takes Codex off the task for good"
	codexFlagHint  = "`magnum codex-flag set <pr>` takes Codex off the PR for good"
)

// runsClear is RunsAs for spec on task t, read first for a refusal of the
// task's Codex sessions when it runs on Codex (codexClear): a refusal
// there takes Codex off the task, so its fallback runs; a read that fails
// is its wait (a *WaitError), nothing to start.
func (r *Runtime) runsClear(ctx context.Context, t registry.Task, spec config.Role) (config.Role, error) {
	role, err := r.RunsAs(t, spec)
	if err != nil {
		return role, err
	}
	if err := r.codexClear(ctx, t, role, 0); err != nil {
		if !errors.Is(err, errEarlierRefusal) {
			return role, err
		}
		return r.RunsAs(t, spec)
	}
	return role, nil
}

// taskRows are task id's rows that hold its sessions: its owner row and its
// liaison's, those that exist. A row that cannot be read (an error other
// than none) is left out, and unread says why.
func (r *Runtime) taskRows(ctx context.Context, id int64) (rows []store.PR, unread error) {
	for _, read := range []func() (store.PR, error){
		func() (store.PR, error) { return r.ownerRow(ctx, id) },
		func() (store.PR, error) { return liaisonRowIn(ctx, r.st, id) },
	} {
		pr, err := read()
		if err == nil {
			err = r.fault("rows")
		}
		switch {
		case err == nil:
			rows = append(rows, pr)
		case !errors.Is(err, store.ErrNotFound):
			unread = cmp.Or(unread, err)
		}
	}
	return rows, unread
}

// fixerClear is codexClear for a fixer of PR work work on role: the
// refusals of the work's fix row's Codex sessions and, for a work that
// belongs to a task, of the task's (a refusal there is the task's, as
// codexClear's). A read that fails before any refusal is found (the work's
// task, a row, a row's sessions) waits (a *WaitError): the fixer starts on
// Codex only once that read says. A read a stop or a push cut is the
// context's error (readCut), no wait. A fix row not there yet holds no
// session.
func (r *Runtime) fixerClear(ctx context.Context, work int64, role config.Role) error {
	if role.AgentKind() != agents.KindCodex {
		return nil
	}
	var rows []store.PR
	var unread error
	pr, err := fixRowIn(ctx, r.st, work)
	if err == nil {
		err = r.fault("fix-row")
	}
	switch {
	case err == nil:
		rows = append(rows, pr)
	case !errors.Is(err, store.ErrNotFound): // none: no session of the work's yet
		unread = err
	}
	w, err := r.reg.PRWorkByID(ctx, work)
	if err == nil {
		err = r.fault("work")
	}
	switch {
	case err == nil, errors.Is(err, registry.ErrNotFound):
	case ctx.Err() != nil:
		return readCut(ctx)
	default:
		return &WaitError{Who: "codex refusal", What: fmt.Sprintf("the task of PR work %d cannot be read for a Codex refusal: %v", work, err)}
	}
	refused, err := r.rowsRefused(ctx, rows, 0, 0)
	unread = cmp.Or(unread, err)
	if w.TaskID != 0 {
		trows, terr := r.taskRows(ctx, w.TaskID)
		tref, err := r.rowsRefused(ctx, trows, 0, w.TaskID)
		refused, unread = refused || tref, cmp.Or(unread, terr, err)
		rows = append(rows, trows...)
	}
	if !refused && unread == nil { // the rest of the work: magnum's sessions of the PR, its other tasks' rows
		refused, unread = r.workClear(ctx, w.TaskID, work, rows, Event{Work: work, Role: role.Name})
	}
	switch {
	case refused:
		return fmt.Errorf("the fixer of PR work %d: %w", work, errEarlierRefusal)
	case ctx.Err() != nil:
		return readCut(ctx)
	case unread != nil:
		return codexWait(fmt.Sprintf("PR work %d", work), unread, codexFlagHint)
	}
	return nil
}

// rowsRefused reads the Codex sessions of rows but session skip for a
// refusal (each session's refusal told once: refusedSession), and reports
// whether one holds any; unread is the error of a row whose sessions
// cannot be read, or of a session whose refusals cannot be read
// (agents.Manager.SessionRefusal's error: a rollout that cannot be read),
// the others read all the same. A refusal found takes
// Codex off task (0: rows of no task) in this runtime before its end's
// reads (refuseTask).
func (r *Runtime) rowsRefused(ctx context.Context, rows []store.PR, skip, task int64) (refused bool, unread error) {
	for _, pr := range rows {
		ss, err := r.st.SessionsByPR(ctx, pr.ID)
		if err == nil {
			err = r.fault("sessions")
		}
		if err != nil {
			r.log.Warn("read a work's Codex sessions for a refusal", "row", pr.ID, "err", err)
			unread = cmp.Or(unread, err)
			continue
		}
		for _, s := range ss {
			if store.Deref(s.AgentKind) != agents.KindCodex || s.ID == skip {
				continue
			}
			te, found, err := r.mgr.SessionRefusal(s)
			if !found {
				if err != nil { // the T6 fix-1 review's P3-4: whether it holds one is unknown, a wait
					r.log.Warn("read a work's Codex session for a refusal", "session", s.ID, "role", s.Role, "err", err)
					unread = cmp.Or(unread, err)
				}
				continue
			}
			refused = true
			r.refuseTask(task)
			for _, ev := range r.refusedSession(ctx, s, refusedHealth(te)) {
				r.emit("", ev)
			}
		}
	}
	return refused, unread
}

// refuseTask takes Codex off task id (0: none) in this runtime: its Codex
// roles run as their fallback from now on (RunsAs), as calm's refusal does.
func (r *Runtime) refuseTask(id int64) {
	if id == 0 {
		return
	}
	r.mu.Lock()
	r.refused[id] = true
	r.mu.Unlock()
}

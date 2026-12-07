package engine

// A restart of the pane server under a hint backend (Rex, herdr-core;
// bridge S10): the terminal bridge counts it from one List to the next
// (herdrshim.Shim.Restarts), the observe pass says it once (panes.restarted
// and a toast), and the agents manager marks each session whose agent it
// ended lost at once, naming it (agents.Observation.Restart). Each such
// session of a PR no other work holds resumes its own conversation in its
// own pane, a shell again (resumePanesJob); a held PR's wait for the
// reconcile after it lets go (closeLeftoverPanesOf), and a round resumes
// the roles it runs itself (ensureAgent, restartJudge). A session whose
// pane is gone (herdr-core's holder lost every pane) waits for the PR's
// next round, which lays out new panes and resumes it (ResumeID), as after
// any lost pane. On herdr no restart is ever counted: herdr restores its
// agents, and magnum adopts them.

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// evPanesRestarted says a restart of the pane server, once per restart.
	evPanesRestarted = "panes.restarted"
	// evResumed is a session a restart ended, resumed in its pane.
	evResumed = "agent.resumed"
	// evResumeWaits is a session a restart ended that does not resume now.
	evResumeWaits = "agent.resume_waits"
)

// restartResumeHeld is what dispatch shows (heldReason) while a PR's
// sessions resume after a restart of the pane server.
const restartResumeHeld = "its agents resume after the pane server's restart"

// restartCounter is a Herdr that counts the restarts of its server
// (herdrshim.Shim).
type restartCounter interface {
	Restarts() herdrshim.Restart
}

// notePanesRestart says the last restart of the pane server the bridge
// counted, once: a panes.restarted event and an urgent toast. A restart
// that may have taken the bound place with it (a new state: herdr-core's
// core wiped; every pane gone: herdr-core's holder lost, or a Rex session
// closed) has the daemon ask at once whether the place is still there
// (checkBound), before the tick's observation of the sessions it ended
// resumes any of them (resumeLostPanes). Nothing on a Herdr that counts
// none (herdr's client).
func (e *Engine) notePanesRestart(ctx context.Context) {
	if e.d.Routes != nil { // watch_move.go: each destination's own restarts
		for _, d := range e.d.Routes.DestinationRestarts() {
			if d.Backend == "" {
				e.noteOwnRestart(ctx, d.Restart)
			} else {
				e.noteRoutedRestart(ctx, d)
			}
		}
		return
	}
	rc, ok := e.d.Herdr.(restartCounter)
	if !ok {
		return
	}
	e.noteOwnRestart(ctx, rc.Restarts())
}

// noteOwnRestart is notePanesRestart for restart r of the daemon's own
// binding's server.
func (e *Engine) noteOwnRestart(ctx context.Context, r herdrshim.Restart) {
	e.mu.Lock()
	said := r.N <= e.restartsSaid
	e.restartsSaid = max(e.restartsSaid, r.N)
	e.mu.Unlock()
	if said {
		return
	}
	backend := e.d.Binding.BackendName()
	text := restartWords(backend, r.Why)
	e.event(ctx, "warn", "", evPanesRestarted, text,
		map[string]any{"backend": backend, "restart": r.N, "why": r.Why, "at": store.FormatTime(r.At)})
	e.urgent(fmt.Sprintf("panes-restarted:%s:%d", backend, r.At.Unix()), "magnum: the "+backend+" server restarted", text, attentionWindow)
	if r.Why == herdrshim.WhyNewState || r.Why == herdrshim.WhyPanesGone {
		e.checkBound(ctx, true) // pane_move.go
	}
}

// noteRoutedRestart is notePanesRestart for the last restart of routed
// destination d's server (bridge S13): said once per restart of its stack's
// generation, naming its backend, and one that may have taken its place
// asks at once whether it is still there (checkRouted). The sessions it
// ended are lost at once by their panes (agents.PaneRouter) and resume in
// them as the own binding's do (resumeLostPanes).
func (e *Engine) noteRoutedRestart(ctx context.Context, d app.DestRestart) {
	r := d.Restart
	if r.N == 0 || !e.routes.newRestart(fmt.Sprintf("%s#%d", d.Backend, d.Gen), r.N) {
		return
	}
	backend := d.Binding.BackendName()
	text := restartWords(backend, r.Why)
	e.event(ctx, "warn", "", evPanesRestarted, text, map[string]any{"backend": backend, "routed": true, "restart": r.N, "why": r.Why,
		"at": store.FormatTime(r.At)})
	e.urgent(fmt.Sprintf("panes-restarted:%s:%d", backend, r.At.Unix()), "magnum: the "+backend+" server restarted", text, attentionWindow)
	if r.Why == herdrshim.WhyNewState || r.Why == herdrshim.WhyPanesGone {
		e.checkRouted(ctx, d.Backend, d.Binding)
	}
}

// restartWords says a restart of backend's server that why showed.
func restartWords(backend, why string) string {
	if why == herdrshim.WhyPanesGone {
		return fmt.Sprintf("the %s server lost magnum's panes (%s): the agents in them ended; each resumes its conversation in "+
			"new panes, the factory's at once and a review's with its PR's next round", backend, why)
	}
	return fmt.Sprintf("the %s server restarted (%s): the agents in magnum's panes ended; each resumes its conversation in its "+
		"own pane, or in new panes where its pane is gone", backend, why)
}

// resumeLostPanes queues resumePanesJob for PR prID's session sessionID,
// which a restart of the pane server ended (onObservation; subject names
// the PR in events). While the bound place is to be bound again
// (rebindWhy) it resumes nothing: the pane is of a place the daemon leaves,
// whose ids it forgets, and the PR's next round on the new binding resumes
// the conversation (ResumeID); an event says so.
func (e *Engine) resumeLostPanes(ctx context.Context, subject string, prID, sessionID int64) {
	if e.d.DryRun || e.d.Agents == nil {
		return
	}
	if why := e.rebindWhy(); why != "" {
		e.event(ctx, "info", subject, evResumeWaits, "a session the pane server's restart ended does not resume in its pane: "+
			"magnum's panes are bound again ("+why+"); the PR's next round resumes its conversation there",
			map[string]any{"session": sessionID})
		return
	}
	e.mu.Lock()
	e.restartLost[prID] = append(e.restartLost[prID], sessionID)
	e.mu.Unlock()
	e.queueResume(prID)
}

// queueResume queues resumePanesJob for PR prID (once: enqueueHeavy
// refuses the key while it waits or runs).
func (e *Engine) queueResume(prID int64) {
	e.enqueueHeavy(fmt.Sprintf("resume-panes:%d", prID), e.resumePanesJob(prID))
}

// queueResumes queues resumePanesJob for each PR whose sessions a restart
// ended wait to resume: once a routed place marked gone answered present
// (goneStill), the sessions its mark held (goneMarkHolds) resume in their
// panes now, not at the next reconcile (the S13 fix review's P3-3). A job
// of a PR with nothing left to resume there makes one pass and puts back
// what still waits. Its caller's tick (moveWatches) runs only with agents
// and never on a dry run.
func (e *Engine) queueResumes() {
	e.mu.Lock()
	prs := slices.Sorted(maps.Keys(e.restartLost))
	e.mu.Unlock()
	for _, id := range prs {
		e.queueResume(id)
	}
}

// takeRestartLost takes the sessions of PR prID a restart ended that wait to
// resume.
func (e *Engine) takeRestartLost(prID int64) []int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	ids := e.restartLost[prID]
	delete(e.restartLost, prID)
	return ids
}

// restartWaits reports whether a session of PR prID a restart ended waits
// to resume in its pane (restartLost).
func (e *Engine) restartWaits(prID int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.restartLost[prID]) > 0
}

// keepRestartLost puts back ids, which still wait to resume.
func (e *Engine) keepRestartLost(prID int64, ids []int64) {
	if len(ids) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.restartLost[prID] = append(e.restartLost[prID], ids...)
}

// resumePanesJob resumes the sessions of PR prID a restart ended, under the
// PR's slot-work reservation (resumeInPanes). A round, an open, a fix or a
// whiteboard job holding the PR leaves them waiting: its setup resumes the
// roles it runs, and the reconcile after it the rest. It takes the sessions
// that wait again until none does, while it holds its key: the observation
// of another session of the PR that arrives while it runs (the reviewer's
// after the judge's) queues no job of its own (enqueueHeavy refuses the
// key), so this one resumes it, never the reconcile minutes later. Only one
// that arrives between its last look and the release of its key still
// waits for the reconcile. A session it tried that still waits (its
// destination not listed, its place marked gone, its PR or the panes not
// read) goes back only when the job ends, never into its own loop, which
// would take it again at once (the S13 fix review's P2-1): the job makes
// one pass over each session, and the reconcile, a later job of the PR or
// the end of a gone mark (queueResumes) tries it again. A mark's end
// queues no job while this one holds the key: before it puts back what
// waits, the job looks once more at the marks that held a session, and
// when one is gone makes one more pass over what waits (the S13 fix-2
// review's P3-3), so that session resumes now, not at the reconcile. That
// pass looks again only at the marks that held a session in it: each one
// more pass needs a mark set and dropped again, which takes a later tick
// and 30 s (markTooNew), so the job never spins.
func (e *Engine) resumePanesJob(prID int64) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if !e.reserveSlotWork(prID, restartResumeHeld) {
			return nil
		}
		defer e.endEviction(prID)
		var (
			waiting []int64
			marked  []string // the routed places whose gone mark held one of them
		)
		defer func() { e.keepRestartLost(prID, waiting) }() // before the reservation ends
		for ctx.Err() == nil {
			ids := e.takeRestartLost(prID)
			if len(ids) == 0 {
				if !e.anyMarkGone(marked) {
					return nil
				}
				ids, waiting, marked = waiting, nil, nil
			}
			left, held, err := e.resumeTaken(ctx, prID, ids)
			waiting, marked = append(waiting, left...), append(marked, held...)
			if err != nil {
				return err
			}
		}
		return ctx.Err()
	}
}

// anyMarkGone reports whether the gone mark of one of the routed places
// marked is no longer there (goneStill dropped it).
func (e *Engine) anyMarkGone(marked []string) bool {
	return slices.ContainsFunc(marked, func(b string) bool { return e.routes.goneWhy(b) == "" })
}

// resumeTaken is one pass of resumePanesJob over the sessions ids it took:
// a fresh look at the panes, then resumeInPanes. It returns the sessions
// that still wait and the places whose gone mark held one (resumeInPanes'),
// or all of ids with the error of a PR or a look it cannot read; the job
// puts them back when it ends.
func (e *Engine) resumeTaken(ctx context.Context, prID int64, ids []int64) (waiting []int64, marked []string, err error) {
	pr, err := e.st.PRByID(ctx, prID)
	if err != nil {
		return ids, nil, err
	}
	snap, err := e.d.Herdr.Snapshot(ctx)
	if err != nil {
		return ids, nil, err
	}
	waiting, marked = e.resumeInPanes(ctx, pr, ids, snap)
	return waiting, marked, nil
}

// resumeInPanes resumes, each in its own pane, the sessions ids of PR pr a
// restart of the pane server ended, the caller holding the PR's slot work.
// A session resumes when it is still lost and the newest of its role (a
// newer one took its place: a round's own resume), its role is still one of
// the PR's (rolesForPR: a flag may have dropped it), its conversation is
// the one ResumeID gives, and its pane is listed with no agent in it; it
// starts once, staggered as every start is (waitStart). One whose pane is
// gone or runs an agent waits for the PR's next round (evResumeWaits); a
// start that fails is said and left for that round too. The PR's sessions
// unread, or its repository no longer watched, resume none, and say so.
// It returns the sessions that still wait to resume in their panes, which
// the caller puts back (keepRestartLost) once it no longer takes them
// again: one whose destination did not answer this look
// (herdr.Snapshot.Unlisted), and one whose routed place is marked gone
// (goneMarkHolds), that place's backend in marked (once for each such
// session).
func (e *Engine) resumeInPanes(ctx context.Context, pr store.PR, ids []int64, snap herdr.Snapshot) (waiting []int64, marked []string) {
	if len(ids) == 0 {
		return nil, nil
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "resume after the pane server's restart", "pr", pr.ID)
		return nil, nil
	}
	subject := prSubject(repo, pr.Number)
	sessions, w, ok := e.resumable(ctx, repo, pr, ids, subject)
	if !ok {
		return nil, nil
	}
	roles := e.rolesForPR(ctx, w, pr.ID)
	codexOff := false // a refusal flagged the PR in this pass (resumeRefused)
	for _, s := range sessions {
		if !slices.Contains(ids, s.ID) || s.State != store.SessionLost || newerOfRole(sessions, s) {
			continue
		}
		i := slices.IndexFunc(roles, func(r config.Role) bool { return r.Name == s.Role && r.IsAgent() })
		if i < 0 || codexOff && roles[i].AgentKind() == agents.KindCodex {
			continue
		}
		if snap.Unknown(deref(s.HerdrPaneID)) {
			// Its destination did not answer this look (herdr.Snapshot.Unlisted):
			// its pane is neither gone nor a shell to resume in, so it waits
			// for a pass after it answers again.
			waiting = append(waiting, s.ID)
			continue
		}
		if b := e.goneMarkHolds(ctx, roles[i].Name, s, subject); b != "" {
			waiting, marked = append(waiting, s.ID), append(marked, b)
			continue
		}
		refused, err := e.resumeInPane(ctx, resumeTarget{repo: repo, w: w, pr: pr, subject: subject}, roles[i], s, snap)
		if err != nil {
			return waiting, marked // the daemon stops
		}
		codexOff = codexOff || refused
	}
	return waiting, marked
}

// resumeTarget is the PR whose sessions resumeInPanes resumes: its row, its
// repository and watch, and its events' subject.
type resumeTarget struct {
	repo    store.Repo
	w       *config.Watch
	pr      store.PR
	subject string
}

// goneMarkHolds names the backend of a watch's routed place marked gone
// (checkRouted) when session s of role waits to resume in its pane because
// the pane is of that place, and says so (evResumeWaits); "" when no mark
// holds it. It takes no resume now, as the daemon's own binding's panes
// take none while it is bound again (resumeLostPanes; the S13 review's
// P2-1): asked once more, a place gone still has its PR's ids forgotten,
// and its next round resumes the conversation in the new place. It still
// waits (the S13 fix review's P3-3): a place that answers present, its
// sessions restored late, drops the mark, and the pass that follows
// (queueResumes, or the running job's one more pass) or the reconcile
// resumes it in its pane.
func (e *Engine) goneMarkHolds(ctx context.Context, role string, s store.Session, subject string) string {
	pane := deref(s.HerdrPaneID)
	b, why := e.routedGoneOf(pane)
	if why == "" {
		return ""
	}
	e.event(ctx, "info", subject, evResumeWaits, fmt.Sprintf("%s waits to resume in its pane %s: the place of its watch's panes "+
		"on %s may be bound again (%s); it resumes there if the place answers present when asked once more, else the PR's "+
		"next round resumes its conversation in the new place", role, pane, b, why),
		map[string]any{"role": role, "pane": pane, "session": s.ID})
	return b
}

// resumable reads, for resumeInPanes, PR pr's sessions and the watch of
// its repository repo; ok is false when there is none to resume the
// sessions ids in (the repository is no longer watched, or the registry
// could not read them), and an event (evResumeWaits) then says why none
// resumes, as the refusals of each session do: none is dropped unsaid.
func (e *Engine) resumable(ctx context.Context, repo store.Repo, pr store.PR, ids []int64, subject string) ([]store.Session, *config.Watch, bool) {
	n := len(ids)
	data := map[string]any{"sessions": ids}
	w := e.cfg.WatchFor(repo.FullName())
	if w == nil {
		e.event(ctx, "info", subject, evResumeWaits,
			fmt.Sprintf("the %s the pane server's restart ended %s not resume: %s is no longer watched",
				textx.Count(n, "session", "sessions"), textx.Plural(n, "does", "do"), repo.FullName()), data)
		return nil, nil, false
	}
	sessions, err := e.st.SessionsByPR(ctx, pr.ID)
	if err != nil {
		e.event(ctx, "warn", subject, evResumeWaits,
			fmt.Sprintf("could not read the PR's sessions to resume the %s the pane server's restart ended (%v); the PR's next round starts %s",
				textx.Count(n, "session", "sessions"), err, textx.Plural(n, "it", "them")), data)
		return nil, nil, false
	}
	return sessions, w, true
}

// resumeInPane is resumeInPanes for session s of role on the PR of t;
// refused reports that a Codex refusal flagged the PR (resumeRefused), an
// error only that ctx ended.
func (e *Engine) resumeInPane(ctx context.Context, t resumeTarget, role config.Role, s store.Session, snap herdr.Snapshot) (refused bool, err error) {
	pane, subject := deref(s.HerdrPaneID), t.subject
	data := map[string]any{"role": role.Name, "pane": pane, "session": s.ID}
	if why := notShell(snap, pane); why != "" {
		e.event(ctx, "info", subject, evResumeWaits, fmt.Sprintf("%s: its pane %s %s", role.Name, pane, why), data)
		return false, nil
	}
	resume, err := e.d.Agents.ResumeID(ctx, t.pr.ID, agents.Role(role.Name))
	if err != nil {
		e.event(ctx, "warn", subject, evResumeWaits,
			fmt.Sprintf("%s: could not read its conversation to resume in pane %s (%v); the PR's next round starts it",
				role.Name, pane, err), data)
		return false, nil
	}
	if resume == "" || resume != deref(s.SessionID) {
		e.event(ctx, "info", subject, evResumeWaits,
			fmt.Sprintf("%s: no conversation of its own to resume in pane %s; the PR's next round starts it", role.Name, pane), data)
		return false, nil
	}
	// codex_refused.go: a Codex role resumes only once none of the PR's
	// Codex sessions holds a refusal, as a round's start (ensureAgent).
	if err := e.codexRefusal(ctx, t.pr.ID, role.AgentKind()); err != nil {
		return e.resumeRefused(ctx, t, role.Name, pane, data, err), nil
	}
	// A conversation Codex refused before the PR's flag was cleared is never
	// resumed (resumeHoldsRefusal): the PR's next round starts the role fresh.
	if held, err := e.resumeHoldsRefusal(ctx, t.pr.ID, role, resume); err != nil || held {
		why := "it holds a Codex refusal from before the PR's flag was cleared; the PR's next round starts the role fresh"
		if err != nil {
			why = fmt.Sprintf("it could not be read for a Codex refusal (%v); the PR's next round reads it again", err)
		}
		e.event(ctx, "warn", subject, evResumeWaits, fmt.Sprintf("%s: its conversation does not resume in pane %s: %s",
			role.Name, pane, why), data)
		return false, nil
	}
	release, err := e.waitStart(ctx, role.AgentKind() == agents.KindCodex)
	if err != nil {
		return false, err
	}
	err = e.d.Agents.StartAgent(ctx, t.pr, role, pane, resume)
	release()
	if err != nil {
		e.event(ctx, "warn", subject, evResumeWaits,
			fmt.Sprintf("%s: could not resume in pane %s after the pane server's restart (%v); the PR's next round starts it",
				role.Name, pane, err), data)
		return false, nil
	}
	e.event(ctx, "info", subject, evResumed, fmt.Sprintf("%s resumed its conversation in pane %s after the pane server's restart",
		role.Name, pane), data)
	return false, nil
}

// restartFlagBy is the flag's By of a refusal the pane server's restart
// found before it resumed a Codex role (resumeRefused).
const restartFlagBy = "the pane server's restart"

// resumeRefused is resumeInPane's answer to a read of the PR's Codex
// sessions (codexRefusal, err) that keeps role from resuming in pane: a
// refusal resumes nothing on Codex and flags the PR (refusedJob: the
// fallback judge takes its next rounds, or none does), and it reports
// true; a read that failed resumes nothing either and leaves the role to
// the PR's next round, whose setup reads again.
func (e *Engine) resumeRefused(ctx context.Context, t resumeTarget, role, pane string, data map[string]any, err error) bool {
	ref, ok := e.prRefusalOf(ctx, t.pr.ID, err)
	if !ok {
		e.event(ctx, "warn", t.subject, evResumeWaits, fmt.Sprintf("%s: could not read the PR's Codex sessions for a refusal before "+
			"it resumes in pane %s (%v); the PR's next round reads them again", role, pane, err), data)
		return false
	}
	e.event(ctx, "warn", t.subject, evResumeWaits, fmt.Sprintf("%s does not resume in pane %s after the pane server's restart: "+
		"%s holds a Codex refusal (%s), and Codex never works on the PR again", role, pane, ref.Role, ref.Detail), data)
	e.refusedJob(ctx, t.repo, t.w, t.pr, t.pr.HeadSHA, restartFlagBy, ref)
	return true
}

// newerOfRole reports whether a session of s's role newer than s exists.
func newerOfRole(sessions []store.Session, s store.Session) bool {
	return slices.ContainsFunc(sessions, func(o store.Session) bool { return o.Role == s.Role && o.ID > s.ID })
}

// notShell says why pane id, as snap lists it, takes no resume: it is gone,
// or an agent runs in it; "" when snap lists it with no agent in it.
func notShell(snap herdr.Snapshot, id string) string {
	i := slices.IndexFunc(snap.Panes, func(p herdr.Pane) bool { return p.ID == id })
	switch {
	case id == "" || i < 0:
		return "is gone after the pane server's restart; it resumes in a new pane with the PR's next round"
	case snap.Panes[i].Agent != "":
		return "runs an agent after the pane server's restart, no shell to resume in; the PR's next round starts it"
	}
	return ""
}

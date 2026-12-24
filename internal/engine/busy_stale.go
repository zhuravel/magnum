package engine

// An agent that a finished round, fix job or whiteboard job left at work.
// A review round ended while its claude-simplify still ran background
// tasks (a shell loop among them that polled every 5 s for reports that
// never came). The round's note to stop them failed (agent_not_ready), and
// nothing tried again. herdr showed the agent at work for some 40 hours:
// every tick's dispatch held the PR's re-review ("an agent of the PR is
// working or blocked"), the idle park refused the busy agent, and nothing
// told the operator.
//
// Now an agent of the PR at work or on a dialog since before the PR's last
// round, fix job or whiteboard job ended (lastWorkEnd), with no run of its
// session in flight, is a finished round's agent (staleOf), and the
// re-review's wait names it, its round and how long after that round's end
// it still works. staleBusyAfter after that end, when the agent is magnum's
// to stop (staleNotOurs: no person in the PR's panes since the end, nothing
// typed to it since, an agent role, a slot neither pinned nor held, and
// herdr shows its agent in its pane), an agent at work gets the stop key
// the round uses, once (esc; a judge ctrl+c). staleTellWait later it is
// told the round's stop note (pipeline.StopBackgroundText); a note herdr
// refuses is tried again at later ticks, each wait longer, until
// staleBusyAttention after the key. staleLeftoversAfter after the key (and
// pipeline.StopGrace after a note that was typed), an agent still at work
// has the processes it left running ended, once: Agents.EndLeftovers for
// its last ended run, the shells its own process started and what runs
// under them, never the agent (a bat pager that read a stdin that never
// closed, under a zsh the agent started, kept one agent at work for 16
// hours after its round ended, with herdr refusing every note; killing the
// pager by hand unblocked the PR in a minute). An agent on a dialog never
// gets that step: a person may need to answer. An agent still at work
// staleBusyAttention after the key and staleLeftoversSettle after its
// leftovers were ended, or one on a dialog (it gets no key: esc would
// answer the dialog) at staleBusyAfter, moves the PR whose round it holds
// (queued or rereview_pending, not forced) to needs_attention, kind
// agent_busy, with words that name the role, the round and what magnum did.
// Once the agent is idle, or is no longer magnum's to stop, the episode
// ends, and a PR it moved goes back in line. Each step is an event on the
// PR. A dialog after a command of magnum's own on a PR the idle park may
// take is the park's (park_stuck.go). The pipeline ends the leftover
// background processes at the round's end already, but only when the round
// could not stop that work (its note failed, or the work ran on past
// StopGrace); an agent that looks idle by its transcript there, with a shell
// still running, is this second line's.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	// staleBusyAfter is how long after the end of the PR's last round, fix
	// job or whiteboard job its agent may still work or wait on a dialog
	// before magnum stops it (or, on a dialog, asks the operator): longer
	// than the round's own stop takes (StopGrace and InterruptWait, a few
	// minutes), short against the hours a stuck agent held a PR.
	staleBusyAfter = 20 * time.Minute
	// staleBusyAttention is how long after the stop key an agent that still
	// works moves the PR whose round it holds to needs_attention; the
	// notes stop then.
	staleBusyAttention = 30 * time.Minute
	// staleTellWait is how long after the stop key the stop note follows:
	// the round's own wait for an interrupted agent.
	staleTellWait = pipeline.InterruptWait
	// staleLeftoversAfter is how long after the stop key an agent that still
	// works has its leftover processes ended: the note had its tries (the
	// first at staleTellWait, refused ones again after 1 and 2 minutes more)
	// and, once typed, StopGrace to act on it. staleBusyAttention comes
	// long after.
	staleLeftoversAfter = 5 * time.Minute
	// staleLeftoversSettle is how long after the leftovers were ended the
	// agent may still show at work before the PR needs attention: its
	// shell's end has to reach the agent, and herdr's status the observe
	// pass.
	staleLeftoversSettle = time.Minute
	// staleTellRetryMax caps the wait between two refused notes (1, 2, 4
	// and 8 minutes, then 10).
	staleTellRetryMax = 10 * time.Minute
	// staleToastWindow dedupes the episode's one toast.
	staleToastWindow = 24 * time.Hour
)

// Events of a finished round's agent at work, on the PR.
const (
	eventBusyStale           = "pr.busy_stale"             // warn: the episode starts (the key pressed, or none on a dialog)
	eventBusyStaleTold       = "pr.busy_stale_told"        // info: the stop note was typed
	eventBusyStaleTellFailed = "pr.busy_stale_tell_failed" // warn: the first refused note
	eventBusyStaleEnded      = "pr.busy_stale_ended"       // info: the agent is idle, or no longer magnum's to stop
	// The leftovers step: its begin (warn), what it ended (info) and its failure (warn).
	eventBusyStaleLeftoversBegin  = "pr.busy_stale_leftovers_begin"
	eventBusyStaleLeftovers       = "pr.busy_stale_leftovers"
	eventBusyStaleLeftoversFailed = "pr.busy_stale_leftovers_failed"
)

// kvPRBusyStale is the PR's episode (staleRec, JSON).
func kvPRBusyStale(prID int64) string { return fmt.Sprintf("pr.%d.busy_stale", prID) }

// staleRec is a PR's episode: the session, its role and work ("round 5",
// "the fix job"), the work end it outlived, when the episode started, the
// key pressed and when (KeyErr: herdr refused it), the background tasks the
// note named (0: unknown), the notes tried, the last refusal, when the next
// try is due and when one was typed, and the leftovers step: when it ran
// (once an episode), how many processes it signalled and why it failed.
type staleRec struct {
	Session  int64     `json:"session"`
	Role     string    `json:"role"`
	Work     string    `json:"work"`
	End      string    `json:"end"`
	Ended    time.Time `json:"ended"`
	Since    time.Time `json:"since"`
	Blocked  bool      `json:"blocked,omitempty"`
	Key      string    `json:"key,omitempty"`
	KeyErr   string    `json:"key_err,omitempty"`
	Pressed  time.Time `json:"pressed,omitzero"`
	Tasks    int       `json:"tasks,omitempty"`
	Tries    int       `json:"tries,omitempty"`
	LastErr  string    `json:"last_err,omitempty"`
	NextTell time.Time `json:"next_tell,omitzero"`
	Told     time.Time `json:"told,omitzero"`

	Leftovers      time.Time `json:"leftovers,omitzero"`
	LeftoversEnded int       `json:"leftovers_ended,omitempty"`
	LeftoversErr   string    `json:"leftovers_err,omitempty"`
}

// staleAgent is a finished round's agent: its session, its last ended run,
// the end of the PR's last work and whether it waits on a dialog.
type staleAgent struct {
	s       store.Session
	run     store.Run
	ended   time.Time
	blocked bool
}

// work names what the agent's last run was part of, and its end's subject:
// "round 5" and "the round", or "the fix job" and "the job".
func (a staleAgent) work() (what, end string) {
	switch a.run.Kind {
	case store.RunFix:
		return "the fix job", "the job"
	case store.RunWhiteboard:
		return "the whiteboard job", "the job"
	}
	return fmt.Sprintf("round %d", a.run.Round), "the round"
}

// words says what holds the PR: "claude-simplify of round 5 still works
// 40h after the round ended".
func (a staleAgent) words(now time.Time) string {
	what, end := a.work()
	verb := "still works"
	if a.blocked {
		verb = "waits on a dialog"
	}
	return fmt.Sprintf("%s of %s %s %s after %s ended", a.s.Role, what, verb, staleDuration(now.Sub(a.ended)), end)
}

// staleDuration is d in minutes, or in hours from 2 hours on.
func staleDuration(d time.Duration) string {
	if d >= 2*time.Hour {
		return humanDuration(d.Truncate(time.Hour))
	}
	return humanDuration(d.Truncate(time.Minute))
}

// staleRecOf reads the PR's episode.
func (e *Engine) staleRecOf(ctx context.Context, prID int64) (staleRec, bool) {
	raw, ok := e.getKV(ctx, kvPRBusyStale(prID))
	if !ok || raw == "" {
		return staleRec{}, false
	}
	var r staleRec
	if json.Unmarshal([]byte(raw), &r) != nil {
		return staleRec{}, false
	}
	return r, true
}

func (e *Engine) saveStaleRec(ctx context.Context, prID int64, r staleRec) {
	if b, err := json.Marshal(r); err == nil {
		e.setKV(ctx, kvPRBusyStale(prID), string(b))
	}
}

// staleOf is the agent among busy (the PR's live sessions at work or on a
// dialog) that a finished round, fix job or whiteboard job left so: its
// status unchanged since before the PR's last work ended (lastWorkEnd), or
// it is the session of the PR's episode rec (nil: none) of that same end,
// whose status magnum's own key may have changed; no run of its session in
// flight; and a run of it that ended. ok is false when none is.
func (e *Engine) staleOf(ctx context.Context, pr store.PR, busy []store.Session, rec *staleRec) (staleAgent, bool) {
	if len(busy) == 0 {
		return staleAgent{}, false
	}
	ended := e.lastWorkEnd(ctx, pr)
	if ended.IsZero() {
		return staleAgent{}, false
	}
	var active []store.Run
	read := false
	for _, s := range busy {
		st := herdr.Status(deref(s.AgentStatus))
		if st != herdr.StatusWorking && st != herdr.StatusBlocked {
			continue
		}
		ours := rec != nil && rec.Session == s.ID && rec.Ended.Equal(ended)
		if !ours && (s.AgentStatusAt == nil || s.AgentStatusAt.After(ended)) {
			continue
		}
		if !read {
			runs, err := e.st.ActiveRuns(ctx)
			if err != nil {
				e.warnUnlessStopped(ctx, err, "a finished round's agent: the runs in flight", "pr", pr.ID)
				return staleAgent{}, false
			}
			active, read = runs, true
		}
		if slices.ContainsFunc(active, func(r store.Run) bool { return r.SessionID != nil && *r.SessionID == s.ID }) {
			continue
		}
		run, err := e.st.LastEndedRun(ctx, pr.ID, s.ID)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				e.warnUnlessStopped(ctx, err, "a finished round's agent: its last run", "session", s.ID)
			}
			continue
		}
		return staleAgent{s: s, run: run, ended: ended, blocked: st == herdr.StatusBlocked}, true
	}
	return staleAgent{}, false
}

// staleNotOurs says why magnum leaves the finished round's agent a alone
// ("" = it is magnum's to stop): a person typed in the PR's panes since the
// end (or within human_cooldown), something other than magnum's own note
// (rec, nil: none) was typed to it since, its role runs no agent, its slot
// is pinned or held for a human, or herdr does not show its agent in its
// pane (snap).
func (e *Engine) staleNotOurs(ctx context.Context, pr store.PR, a staleAgent, rec *staleRec, snap herdr.Snapshot, now time.Time) string {
	if h := pr.HumanActiveAt; h != nil && (h.After(a.ended) || now.Before(e.cfg.Daemon.CooldownUntil(h))) {
		return "a person typed in the PR's panes since"
	}
	since := a.ended
	if rec != nil && rec.Told.After(since) {
		since = rec.Told
	}
	if p := a.s.LastPromptAt; p != nil && p.After(since) {
		return "something was typed to it since"
	}
	if role, ok := e.cfg.RoleByNameOrAlias(nil, a.s.Role); !ok || !role.IsAgent() {
		return "its role runs no agent"
	}
	if sl, has, err := e.slotOf(ctx, pr.ID); err != nil || has && (sl.Pinned || sl.HoldReason != nil) {
		return "its slot is pinned or held"
	}
	name := deref(a.s.AgentName)
	if ag, ok := snap.AgentByName(name); name == "" || !ok || ag.PaneID != deref(a.s.HerdrPaneID) {
		return "herdr does not show its agent in its pane"
	}
	return ""
}

// busyWords is the wait of a PR one of whose agents works or waits on a
// dialog (busy): the finished round's agent that holds it, by its role,
// its round and since when (staleAgent.words), else the plain words.
func (e *Engine) busyWords(ctx context.Context, pr store.PR, busy []store.Session, now time.Time) string {
	var cur *staleRec
	if rec, ok := e.staleRecOf(ctx, pr.ID); ok {
		cur = &rec
	}
	if a, ok := e.staleOf(ctx, pr, busy, cur); ok {
		return a.words(now)
	}
	return "an agent of the PR is working or blocked"
}

// tendStaleBusy queues, on the heavy worker, a look (tendStale) at every
// PR with an episode and every PR an agent of which has worked or waited
// on a dialog for staleBusyAfter that no round, fix job or whiteboard job
// holds. It runs right after parkIdle.
func (e *Engine) tendStaleBusy(ctx context.Context, ts tickState) {
	if e.d.Agents == nil || !ts.herdrUp {
		return
	}
	keys, err := e.st.KVKeys(ctx, "pr.*.busy_stale")
	if err != nil {
		e.warnUnlessStopped(ctx, err, "a finished round's agents: the episodes")
		return
	}
	ids := map[int64]bool{}
	for _, k := range keys {
		var id int64
		if _, err := fmt.Sscanf(k, "pr.%d.busy_stale", &id); err == nil {
			ids[id] = true
		}
	}
	now := e.now()
	for prID, ss := range ts.busy {
		if slices.ContainsFunc(ss, func(s store.Session) bool {
			return s.AgentStatusAt != nil && now.Sub(*s.AgentStatusAt) >= staleBusyAfter
		}) {
			ids[prID] = true
		}
	}
	for _, prID := range slices.Sorted(maps.Keys(ids)) {
		if e.roundActive(prID) && !slices.Contains(keys, kvPRBusyStale(prID)) {
			continue
		}
		e.enqueueHeavy(fmt.Sprintf("busy_stale:%d", prID), func(ctx context.Context) error {
			e.tendStale(ctx, prID)
			return nil
		})
	}
}

// The steps of an episode (stalePlan.step).
const (
	staleEnd   = "end"   // the agent is idle or no longer magnum's to stop
	staleStart = "start" // a dialog seen first: no key, the event
	stalePress = "press" // the stop key
	staleTell  = "tell"  // the stop note
	// staleLeftovers ends the processes the agent left running, once the key
	// and the note had their chance.
	staleLeftovers = "leftovers"
	staleRaise     = "raise" // the PR needs attention
)

// stalePlan is the step due now for a PR's agent a, with its episode rec
// (had: saved before) and, for staleEnd, why it ends.
type stalePlan struct {
	pr   store.PR
	a    staleAgent
	rec  staleRec
	had  bool
	step string
	why  string
}

// tendStale takes the step due for the PR's finished round's agent
// (planStale). A key, a note or the ending of its leftover processes goes
// under the PR's slot-work reservation, planned again there (a round may
// have taken the PR, the agent may be idle or on a dialog); a dry run
// records what it would do.
func (e *Engine) tendStale(ctx context.Context, prID int64) {
	p, ok := e.planStale(ctx, prID)
	if !ok {
		return
	}
	if p.step == stalePress || p.step == staleTell || p.step == staleLeftovers {
		if !e.reserveSlotWork(prID, "magnum stops a finished round's agent that still works") {
			return
		}
		defer e.endEviction(prID)
		if p, ok = e.planStale(ctx, prID); !ok {
			return
		}
	}
	subject := e.prLabelSubject(ctx, p.pr)
	if e.d.DryRun {
		e.rec.Record(ctx, subject, "stop_stale_agent", p.step+": "+p.a.words(e.now()))
		return
	}
	switch p.step {
	case staleEnd:
		e.endStale(ctx, p, subject)
	case staleStart:
		e.startStaleDialog(ctx, p, subject)
	case stalePress:
		e.pressStale(ctx, p, subject)
	case staleTell:
		e.tellStale(ctx, p, subject)
	case staleLeftovers:
		e.endStaleLeftovers(ctx, p, subject)
	case staleRaise:
		e.raiseStale(ctx, p)
	}
}

// planStale is the step due now for the PR's finished round's agent (ok
// false: none). An episode ends when its agent is idle, another is the
// stale one, the work end moved, a round or job of the PR began, or the
// agent is no longer magnum's to stop. staleBusyAfter after the end, an
// agent at work gets the key, then the note (staleTellWait after the key,
// each refused try waiting longer), then its leftover processes ended
// (leftoversDue), and staleBusyAttention after the key, once those had
// staleLeftoversSettle, the PR's attention. An agent on a dialog gets no
// key, no leftovers step and the PR's attention at once, unless the dialog
// follows a command of magnum's own on a PR the idle park may take
// (stuckAfterCommand quits it). The attention is raised only from a PR that
// waits for a round (raisableStale).
func (e *Engine) planStale(ctx context.Context, prID int64) (stalePlan, bool) {
	pr, err := e.st.PRByID(ctx, prID)
	if err != nil {
		return stalePlan{}, false
	}
	p := stalePlan{pr: pr}
	var cur *staleRec
	if p.rec, p.had = e.staleRecOf(ctx, prID); p.had {
		cur = &p.rec
	}
	if !p.had && e.roundActive(prID) {
		return p, false
	}
	live, err := e.st.LiveSessions(ctx)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "a finished round's agent: the sessions", "pr", prID)
		return p, false
	}
	var busy []store.Session
	why := "it is idle"
	for _, s := range sessionsOf(live, prID) {
		switch {
		case e.atWork(ctx, s):
			busy = append(busy, s)
		case herdr.Status(deref(s.AgentStatus)) == herdr.StatusBlocked && p.had && s.ID == p.rec.Session:
			why = "it waits for its login, on no dialog," // login_wait.go restarts it
		}
	}
	now := e.now()
	if e.roundActive(prID) { // a round or job of the PR began: its end starts the clock again
		p.step, p.why = staleEnd, "a round or job of the PR took it"
		if !slices.ContainsFunc(busy, func(s store.Session) bool { return s.ID == p.rec.Session }) {
			p.why = "it is idle"
		}
		return p, true
	}
	a, ok := e.staleOf(ctx, pr, busy, cur)
	if p.had && !slices.ContainsFunc(sessionsOf(live, prID), func(s store.Session) bool { return s.ID == p.rec.Session }) {
		why = "its session is no longer live"
	}
	if ok {
		snap, err := e.d.Herdr.Snapshot(ctx)
		if err != nil {
			return p, false // herdr cannot say: the next tick looks again
		}
		why = e.staleNotOurs(ctx, pr, a, cur, snap, now)
	}
	switch {
	case p.had && (!ok || why != "" || p.rec.Session != a.s.ID || !p.rec.Ended.Equal(a.ended)):
		if ok && why == "" {
			why = "another episode starts"
		}
		p.step, p.why = staleEnd, why
		return p, true
	case !ok || why != "" || now.Sub(a.ended) < staleBusyAfter:
		return p, false
	}
	p.a = a
	if !p.had {
		what, end := a.work()
		p.rec = staleRec{Session: a.s.ID, Role: a.s.Role, Work: what, End: end, Ended: a.ended, Since: now, Blocked: a.blocked}
	}
	p.rec.Blocked = a.blocked
	raisable := raisableStale(pr)
	switch {
	case a.blocked && e.parkQuitsDialog(ctx, pr, a.s, now):
		return p, false
	case a.blocked && raisable:
		p.step = staleRaise
	case a.blocked && !p.had:
		p.step = staleStart
	case a.blocked:
		return p, false
	case p.rec.Pressed.IsZero():
		p.step = stalePress
	case leftoversDue(p.rec, now):
		p.step = staleLeftovers
	case now.Sub(p.rec.Pressed) >= staleBusyAttention:
		if !raisable || p.rec.Leftovers.IsZero() || now.Sub(p.rec.Leftovers) < staleLeftoversSettle {
			return p, false
		}
		p.step = staleRaise
	case p.rec.Told.IsZero() && !now.Before(p.rec.NextTell):
		p.step = staleTell
	default:
		return p, false
	}
	return p, true
}

// raisableStale reports whether the PR waits for a round its agent holds,
// and so may need attention for it: queued or rereview_pending, and not
// forced (needs_attention would drop the operator's request).
func raisableStale(pr store.PR) bool {
	return (pr.State == store.PRQueued || pr.State == store.PRRereviewPending) && !pr.Forced
}

// parkQuitsDialog reports whether the idle park quits session s, on a
// dialog, itself (stuckAfterCommand): the dialog follows a command of
// magnum's own, and the park may take the PR.
func (e *Engine) parkQuitsDialog(ctx context.Context, pr store.PR, s store.Session, now time.Time) bool {
	after := e.cfg.Daemon.ParkIdleAfter.Duration
	if after <= 0 {
		return false
	}
	if _, ok := e.commandBeforeBlock(ctx, pr, s); !ok {
		return false
	}
	_, ok := e.parkablePR(ctx, pr.ID, now, after)
	return ok
}

// staleKey is the stop key of the agent of role: the round's interrupt (a
// judge's ctrl+c, which keeps it; esc for any other).
func (e *Engine) staleKey(role string) string {
	if e.judgeRole(role) {
		return "ctrl+c"
	}
	return "esc"
}

// pressStale presses the agent's stop key once, by its agent name, and
// starts the episode: pr.busy_stale. A herdr that takes no key, or refuses
// it, is said, and the note follows all the same.
func (e *Engine) pressStale(ctx context.Context, p stalePlan, subject string) {
	now := e.now()
	r := p.rec
	r.Key, r.Pressed, r.NextTell = e.staleKey(p.a.s.Role), now, now.Add(staleTellWait)
	keys, ok := e.d.Herdr.(keySender)
	var err error
	if !ok {
		err = errors.New("herdr takes no keys")
	} else {
		err = keys.AgentSendKeys(ctx, deref(p.a.s.AgentName), r.Key)
	}
	did := fmt.Sprintf("magnum pressed %s, the key the round stops it with", r.Key)
	if err != nil {
		r.KeyErr = err.Error()
		did = fmt.Sprintf("magnum could not press %s (%v)", r.Key, err)
	}
	e.saveStaleRec(ctx, p.pr.ID, r)
	e.event(ctx, "warn", subject, eventBusyStale,
		fmt.Sprintf("%s, with no run, job or person on the PR: %s, and tells it to stop its background work in %s",
			p.a.words(now), did, humanDuration(staleTellWait)),
		map[string]any{"role": r.Role, "session": r.Session, "key": r.Key, "ended": store.FormatTime(r.Ended)})
}

// startStaleDialog starts the episode of an agent on a dialog of a PR that
// waits for no round: no key (esc would answer the dialog), and
// pr.busy_stale; the PR needs attention once it waits for a round.
func (e *Engine) startStaleDialog(ctx context.Context, p stalePlan, subject string) {
	e.saveStaleRec(ctx, p.pr.ID, p.rec)
	e.dialogEvent(ctx, p, subject, "; the PR needs your attention once a push waits for its round")
}

// dialogEvent is the pr.busy_stale of an episode on a dialog, ending with
// then.
func (e *Engine) dialogEvent(ctx context.Context, p stalePlan, subject, then string) {
	e.event(ctx, "warn", subject, eventBusyStale, p.a.words(e.now())+": magnum presses no key on a dialog (esc would answer it)"+then,
		map[string]any{"role": p.rec.Role, "session": p.rec.Session, "ended": store.FormatTime(p.rec.Ended)})
}

// tellStale types the round's stop note to the agent, within its last
// ended run (Agents.Tell): pr.busy_stale_told. A refusal waits longer
// each try (staleTellDelay); the first is said (pr.busy_stale_tell_failed).
func (e *Engine) tellStale(ctx context.Context, p stalePlan, subject string) {
	r := p.rec
	if n, ok := e.d.Agents.BackgroundTasks(ctx, p.a.run); ok {
		r.Tasks = n
	}
	err := e.d.Agents.Tell(ctx, p.a.run, pipeline.StopBackgroundText)
	now := e.now()
	if err != nil {
		r.Tries++
		r.LastErr = err.Error()
		r.NextTell = now.Add(staleTellDelay(r.Tries))
		e.saveStaleRec(ctx, p.pr.ID, r)
		if r.Tries == 1 {
			e.event(ctx, "warn", subject, eventBusyStaleTellFailed,
				fmt.Sprintf("could not tell %s to stop %s: %v; magnum tries again, each wait longer, up to %s after the key",
					r.Role, staleTasks(r.Tasks), err, humanDuration(staleBusyAttention)),
				map[string]any{"role": r.Role, "session": r.Session})
		}
		return
	}
	r.Tries++
	r.Told = now
	e.saveStaleRec(ctx, p.pr.ID, r)
	e.event(ctx, "info", subject, eventBusyStaleTold,
		fmt.Sprintf("told %s to stop %s, as the round does: %q", r.Role, staleTasks(r.Tasks), pipeline.StopBackgroundText),
		map[string]any{"role": r.Role, "session": r.Session, "tasks": r.Tasks, "tries": r.Tries})
}

// staleTellDelay is the wait before the next note after tries refused
// ones: 1, 2, 4 and 8 minutes, then staleTellRetryMax.
func staleTellDelay(tries int) time.Duration {
	d := staleTellWait << min(tries-1, 4)
	return min(d, staleTellRetryMax)
}

// staleTasks spells the background work a note named: "the 4 background
// tasks it started", "its background work" when the count is unknown.
func staleTasks(n int) string {
	switch n {
	case 0:
		return "its background work"
	case 1:
		return "the 1 background task it started"
	}
	return fmt.Sprintf("the %d background tasks it started", n)
}

// leftoversDue reports whether the processes an agent left running are to
// be ended now: its key was pressed staleLeftoversAfter ago, a note typed to
// it had StopGrace (the round's wait for the work to stop), and it was not
// done in this episode already.
func leftoversDue(r staleRec, now time.Time) bool {
	return r.Leftovers.IsZero() && !r.Pressed.IsZero() && now.Sub(r.Pressed) >= staleLeftoversAfter &&
		(r.Told.IsZero() || now.Sub(r.Told) >= pipeline.StopGrace)
}

// endStaleLeftovers ends the processes the agent left running, within its
// last ended run (Agents.EndLeftovers: the shells its own process started
// and what runs under them, never the agent; nothing for a session that is
// not live or whose pane herdr shows another agent in), when the key and the
// note did not stop it: pr.busy_stale_leftovers_begin, then
// pr.busy_stale_leftovers or pr.busy_stale_leftovers_failed. The step is
// recorded first and never repeated in an episode, whatever comes of it. An
// agent on a dialog never gets here (planStale).
func (e *Engine) endStaleLeftovers(ctx context.Context, p stalePlan, subject string) {
	now := e.now()
	r := p.rec
	r.Leftovers = now
	e.saveStaleRec(ctx, p.pr.ID, r)
	data := map[string]any{"role": r.Role, "session": r.Session, "run": p.a.run.ID}
	e.event(ctx, "warn", subject, eventBusyStaleLeftoversBegin,
		fmt.Sprintf("%s, past its stop key and note: magnum ends the processes it left running (SIGTERM to the shells its own process started and what runs under them, never the agent)",
			p.a.words(now)), data)
	n, err := e.d.Agents.EndLeftovers(ctx, p.a.run)
	r.LeftoversEnded = n
	if err != nil {
		r.LeftoversErr = err.Error()
	}
	e.saveStaleRec(ctx, p.pr.ID, r)
	data["processes"] = n
	if err != nil {
		e.event(ctx, "warn", subject, eventBusyStaleLeftoversFailed,
			fmt.Sprintf("could not end the leftover processes of %s (%d signalled): %v; the PR needs your attention if it still works %s after the key",
				r.Role, n, err, humanDuration(staleBusyAttention)), data)
		return
	}
	msg := fmt.Sprintf("%s: found no leftover process to end", r.Role)
	if n > 0 {
		msg = fmt.Sprintf("%s: ended %s its agent left running (SIGTERM to the shells it started, never the agent)", r.Role, pipeline.LeftoverProcesses(n))
	}
	e.event(ctx, "info", subject, eventBusyStaleLeftovers, msg, data)
}

// raiseStale moves the PR whose round the agent holds to needs_attention,
// kind agent_busy, with what holds it and what magnum did (staleMessage);
// one toast an episode.
func (e *Engine) raiseStale(ctx context.Context, p stalePlan) {
	if !p.had { // a dialog seen first
		e.saveStaleRec(ctx, p.pr.ID, p.rec)
		e.dialogEvent(ctx, p, e.prLabelSubject(ctx, p.pr), "; the PR needs your attention")
	}
	repo, err := e.st.RepoByID(ctx, p.pr.RepoID)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "a finished round's agent: the PR's repository", "pr", p.pr.ID)
		return
	}
	key := fmt.Sprintf("busy_stale:%d:%s", p.pr.ID, store.FormatTime(p.rec.Since))
	e.needsAttentionKeyed(ctx, &roundJob{pr: p.pr, repo: repo}, p.pr, []string{store.PRQueued, store.PRRereviewPending},
		attention.KindAgentBusy, staleMessage(p.a, p.rec, e.now()), nil, key, staleToastWindow)
}

// staleMessage is the PR's attention: what holds it (staleAgent.words) and
// what magnum did.
func staleMessage(a staleAgent, r staleRec, now time.Time) string {
	msg := a.words(now)
	if a.blocked {
		return msg + ": magnum presses no key on a dialog (esc would answer it)"
	}
	did := "magnum pressed " + r.Key + " at " + r.Pressed.Local().Format("15:04")
	if r.KeyErr != "" {
		did = "magnum could not press " + r.Key + " at " + r.Pressed.Local().Format("15:04") + " (" + r.KeyErr + ")"
	}
	switch {
	case !r.Told.IsZero():
		msg = fmt.Sprintf("%s: %s and told it at %s to stop %s", msg, did, r.Told.Local().Format("15:04"), staleTasks(r.Tasks))
	case r.Tries > 0:
		msg = fmt.Sprintf("%s: %s and could not tell it to stop %s (%d tries; the last: %s)", msg, did, staleTasks(r.Tasks), r.Tries, r.LastErr)
	default:
		msg += ": " + did
	}
	return msg + leftoversWords(r)
}

// leftoversWords is what the leftovers step did, for the PR's attention
// ("" before it ran).
func leftoversWords(r staleRec) string {
	at := " at " + r.Leftovers.Local().Format("15:04")
	switch {
	case r.Leftovers.IsZero():
		return ""
	case r.LeftoversErr != "":
		return "; magnum could not end its leftover processes (" + r.LeftoversErr + ")" + at
	case r.LeftoversEnded > 0:
		return "; magnum ended its " + pipeline.LeftoverProcesses(r.LeftoversEnded) + at
	}
	return "; magnum found no leftover process to end" + at
}

// endStale ends the PR's episode, and puts the PR it moved to
// needs_attention back in line: pr.busy_stale_ended.
func (e *Engine) endStale(ctx context.Context, p stalePlan, subject string) {
	e.delKV(ctx, kvPRBusyStale(p.pr.ID))
	r := p.rec
	msg := fmt.Sprintf("%s of %s: %s %s after %s ended", r.Role, r.Work, p.why, staleDuration(e.now().Sub(r.Ended)), r.End)
	if !strings.HasPrefix(p.why, "it is idle") {
		msg += ", so magnum leaves it"
	}
	if kind, _ := e.getKV(ctx, KVPRAttention(p.pr.ID)); kind == attention.KindAgentBusy && p.pr.State == store.PRNeedsAttention {
		err := e.st.TransitionPR(ctx, p.pr.ID, []string{store.PRNeedsAttention}, claimableState(p.pr), func(u *store.PRUpdate) {
			u.Set("next_attempt_at", e.now())
			u.Set("last_error", nil)
		})
		if err == nil {
			e.delKV(ctx, KVPRAttention(p.pr.ID))
			msg += "; the PR is back in line"
		} else {
			e.log.Info("PR moved on", "pr", p.pr.ID, "err", err)
		}
	}
	e.event(ctx, "info", subject, eventBusyStaleEnded, msg,
		map[string]any{"role": r.Role, "session": r.Session, "tries": r.Tries})
}

package engine

// The learn jobs' leftover agents (DECISIONS "A learn job's agent never
// outlives its job"). The retro, a notes curation, a notes critique and a
// skill edit and the operator agent each run one interactive agent in a workspace of their own
// ("learn retro", "learn notes", "learn critic", "learn skill", "learn operator") and end it
// when the job ends (paneAgent.Close). On 2026-12-12 a curation ended
// "ready" while its agent still ran eight background tasks; Park and Quit
// refuse an agent at work, Close gave up, and the agent sat in its pane for
// five days, since the only thing that looked for it was the next agent
// start of the same kind (clearLeftover), which finds an agent by its name,
// and off herdr the names come from the job's own scratch registry. A
// daemon the stop did not wait for, or that crashed, leaves its job's agent
// the same way.
//
// So the tick looks for them: while no learn job runs, an agent in one of
// those workspaces belongs to nobody. One at work gets an esc (its job is
// over: nobody reads what it writes), and one that is not at work, or on a
// dialog nobody answers, is ended the way clearLeftover ends one, by closing
// its workspace when the workspace is its own and by quitting it with
// ctrl+c twice when someone split it. The sweep runs at the first tick of a
// daemon and then at most every learnLeftoverEvery, holds the learn jobs'
// start lock while it looks and acts (a job starts after it), and records
// each ending as begin, ended or failed events. The staging resolver's
// agent is not swept: its job is recorded in the registry and found again by
// a daemon that restarts (staging_resolve_agent.go).

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
)

const (
	// learnLeftoverEvery spaces the sweeps (sweepLearnPanes).
	learnLeftoverEvery = 5 * time.Minute
	// learnLeftoverTimeout bounds one sweep: it holds the learn jobs' start
	// lock.
	learnLeftoverTimeout = 30 * time.Second
)

// The events of the learn jobs' leftover agents, on the learn subject.
const (
	// EventLeftoverBegin (info) is recorded before the sweep ends an agent.
	EventLeftoverBegin = "learn.leftover_begin"
	// EventLeftoverEnded (info) says it was ended.
	EventLeftoverEnded = "learn.leftover_ended"
	// EventLeftoverFailed (warn) says it could not be; the next sweep tries
	// again, and says nothing more while the same agent stays.
	EventLeftoverFailed = "learn.leftover_failed"
	// EventLeftoverInterrupted (info) says an agent still at work got its
	// esc; it is ended at a later sweep once herdr shows it idle.
	EventLeftoverInterrupted = "learn.leftover_interrupted"
)

// learnPanes are the pane agents the learn jobs run, each in a workspace
// of its own label.
var learnPanes = []paneSpec{retroPane, curatePane, criticPane, editPane, operatorPane}

// paneEnds is what ends a pane agent that is not a running job's: the keys
// to its pane and the close of its workspace (paneDeps' own, which FromApp
// copies).
type paneEnds struct {
	Keys           func(ctx context.Context, target string, keys ...string) error
	CloseWorkspace func(ctx context.Context, id string) error
}

// end ends agent a of a workspace labelled label: by closing its workspace
// when it is the agent's own (ownWorkspace: the label, its pane alone), else
// by quitting it with ctrl+c twice, a second apart, and leaving the
// workspace to whoever split it. A target that is already gone is no error
// for the caller to tell (herdrGone).
func (p paneEnds) end(ctx context.Context, sleep func(context.Context, time.Duration) error, snap herdr.Snapshot, a herdr.AgentInfo, label string) error {
	switch {
	case ownWorkspace(snap, a.WorkspaceID, a.PaneID, label) && p.CloseWorkspace != nil:
		return p.CloseWorkspace(ctx, a.WorkspaceID)
	case p.Keys != nil:
		target := cmp.Or(a.Name, a.PaneID)
		err := p.Keys(ctx, target, "ctrl+c")
		if err == nil && sleep(ctx, time.Second) == nil {
			err = p.Keys(ctx, target, "ctrl+c")
		}
		return err
	}
	return nil
}

// learnLeftover is an agent in a learn job's workspace.
type learnLeftover struct {
	spec  paneSpec
	agent herdr.AgentInfo
}

// learnLeftovers are the agents snap shows in the workspaces of specs,
// except in a place the snapshot could not list.
func learnLeftovers(snap herdr.Snapshot, specs []paneSpec) []learnLeftover {
	var out []learnLeftover
	for _, spec := range specs {
		for _, w := range snap.Workspaces {
			if w.Label != spec.workspace || snap.Unknown(w.ID) {
				continue
			}
			for _, a := range snap.Agents {
				if a.WorkspaceID == w.ID {
					out = append(out, learnLeftover{spec: spec, agent: a})
				}
			}
		}
	}
	return out
}

// sweepLearnPanes ends the agents no learn job owns (see the top of this
// file), at the first tick and then at most every learnLeftoverEvery, and
// only while herdr answers and no learn job runs: a tick that finds one
// running, or the start lock taken, looks again at the next. A dry run and
// `magnum daemon --once` end nothing.
func (e *Engine) sweepLearnPanes(ctx context.Context, ts tickState) {
	ends := e.d.paneEnds
	if e.d.DryRun || e.once || !ts.herdrUp || e.d.Herdr == nil || ends.CloseWorkspace == nil {
		return
	}
	now := e.now()
	if !e.leftoverChecked.IsZero() && now.Sub(e.leftoverChecked) < learnLeftoverEvery {
		return
	}
	if !e.learnMu.TryLock() { // a job is starting: it owns what it starts
		return
	}
	defer e.learnMu.Unlock()
	if e.learnBusy() != "" {
		return
	}
	e.leftoverChecked = now
	ctx, cancel := context.WithTimeout(ctx, learnLeftoverTimeout)
	defer cancel()
	snap, err := e.d.Herdr.Snapshot(ctx)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "learn leftovers: read the panes")
		return
	}
	specs, whole := e.sweptPanes(ctx)
	found := learnLeftovers(snap, specs)
	e.forgetLeftovers(found)
	for _, l := range found {
		if ctx.Err() != nil {
			return
		}
		e.endLeftover(ctx, snap, l)
	}
	e.leftoversSwept = e.leftoversSwept || whole
}

// sweptPanes are the learnPanes whose workspace the sweep looks at: the
// operator agent's only once a run of it is on record, so a daemon that
// never ran one, or cannot read whether it did (whole is false then), ends
// nothing there.
func (e *Engine) sweptPanes(ctx context.Context) (specs []paneSpec, whole bool) {
	runs, err := e.operatorRuns(ctx)
	if len(runs) > 0 {
		return learnPanes, true
	}
	return slices.DeleteFunc(slices.Clone(learnPanes), func(p paneSpec) bool { return p.workspace == operatorPane.workspace }), err == nil
}

// leftoverKey is what was recorded of an agent: its pane and the kind of
// the event.
type leftoverKey struct{ pane, kind string }

// forgetLeftovers drops what was recorded of the agents found no longer.
func (e *Engine) forgetLeftovers(found []learnLeftover) {
	live := map[string]bool{}
	for _, l := range found {
		live[l.agent.PaneID] = true
	}
	maps.DeleteFunc(e.leftoverSaid, func(k leftoverKey, _ bool) bool { return !live[k.pane] })
}

// saidOnce reports whether an event of kind was not recorded for the agent
// in pane since it was found, and notes that it is now, so an agent that
// stays is not recorded at every sweep.
func (e *Engine) saidOnce(pane, kind string) bool {
	k := leftoverKey{pane, kind}
	if e.leftoverSaid[k] {
		return false
	}
	if e.leftoverSaid == nil {
		e.leftoverSaid = map[leftoverKey]bool{}
	}
	e.leftoverSaid[k] = true
	return true
}

// endLeftover deals with one agent of a learn job's workspace that no job
// owns: an esc for one at work, its end for any other.
func (e *Engine) endLeftover(ctx context.Context, snap herdr.Snapshot, l learnLeftover) {
	a, ends := l.agent, e.d.paneEnds
	status := cmp.Or(string(a.AgentStatus), string(herdr.StatusUnknown))
	words := fmt.Sprintf("the %s's agent in pane %s (%s) outlived its job", l.spec.what, a.PaneID, status)
	data := map[string]any{"job": l.spec.what, "workspace": l.spec.workspace, "pane": a.PaneID, "status": status}
	if a.AgentStatus == herdr.StatusWorking {
		if ends.Keys == nil {
			return
		}
		if err := ends.Keys(ctx, cmp.Or(a.Name, a.PaneID), "esc"); err != nil {
			e.log.Warn("learn leftovers: interrupt an agent", "pane", a.PaneID, "err", err)
			return
		}
		if e.saidOnce(a.PaneID, EventLeftoverInterrupted) {
			e.event(ctx, "info", learnSubject, EventLeftoverInterrupted, words+"; it gets an esc, and its end waits for it to stop", data)
		}
		return
	}
	if e.saidOnce(a.PaneID, EventLeftoverBegin) {
		e.event(ctx, "info", learnSubject, EventLeftoverBegin, words+"; ending it", data)
	}
	err := ends.end(ctx, e.d.Sleep, snap, a, l.spec.workspace)
	switch {
	case err == nil || herdrGone(err):
		if e.saidOnce(a.PaneID, EventLeftoverEnded) {
			e.event(ctx, "info", learnSubject, EventLeftoverEnded, words+"; it is ended", data)
		}
	case e.saidOnce(a.PaneID, EventLeftoverFailed):
		e.event(ctx, "warn", learnSubject, EventLeftoverFailed, words+"; it could not be ended: "+oneLine(err.Error(), retroWhyRunes)+
			"; the next sweep tries again", data)
	}
}

package evalrun

// A trial of another backend (`magnum eval run --panes rex|herdr-core`,
// Deps.Panes): the case's panes run in a scratch destination of that
// backend, never the review or factory panes, its agents' hooks are heard
// on a socket of the case's own, and its shadow tally (how often the
// hooks, the pane's status and the transcript agreed) is recorded with the
// case (eval.CaseRun.Shadow). Without Deps.Panes a replay is as before.

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// trial says whether the case runs in a trial of another backend
// (Deps.Panes).
func (d Deps) trial() bool { return d.Panes != (terminal.Endpoint{}) }

// panes is the trial's backend as a run records it (eval.Run.Panes): ""
// outside a trial, the configured panes.
func (d Deps) panes() string {
	if !d.trial() {
		return ""
	}
	return d.Panes.BackendName()
}

// where names where the panes of a case's round of PR repo#number are, in
// its group labelled "eval <repo>#<number>" (the engine's): a herdr
// workspace, else the trial's space and tab (herdr-core) or session and
// window (Rex).
func (d Deps) where(repo string, number int) string {
	label := fmt.Sprintf("eval %s#%d", repo, number)
	switch d.Panes.BackendName() {
	case terminal.BackendHerdrCore:
		return fmt.Sprintf("herdr-core space %q, tab %q", d.Panes.Name, label)
	case terminal.BackendRex:
		return fmt.Sprintf("Rex session %q, window %q", d.Panes.Name, label)
	}
	return fmt.Sprintf("herdr workspace %q", label)
}

// release closes the agents of a case's round of PR repo#number (release:
// the engine's ReleaseEval) within ReleaseTimeout, whatever the round
// answered. A failure is said, what naming the round, with where its panes
// are (where), to close by hand.
func (d Deps) release(ctx context.Context, what, repo string, number int, release func(context.Context) error) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ReleaseTimeout)
	defer cancel()
	if err := release(rctx); err != nil {
		d.warn("%s: closing its agents: %v (close its panes in %s by hand)", what, err, d.where(repo, number))
	}
}

// listenHooks listens, in a trial, for the hooks of app a's agents (tagged
// tag) on a socket of their own (paths.Layout.EvalHookSocket): the agents'
// manager gives every pane it makes from now on the socket
// (agents.Manager.SetHookSocket), and each event but the doctor's ping goes
// to its Wake, as the daemon's listener hands them on, so the shadow tally
// counts the hooks against the pane and the transcript. The stop it returns
// (once; a later call does nothing) takes the socket from the panes made
// after it, stops the listener, waits for the looks the events started
// (WaitWakes) and removes the socket. A path too long for a socket, or a
// listener that cannot start, is said (Warn) and the case runs without
// hooks, its tally then counting the pane against the transcript alone.
// Outside a trial it starts nothing, as before.
func (d Deps) listenHooks(ctx context.Context, a *app.App, tag string) func() {
	if !d.trial() {
		return func() {}
	}
	path := d.Layout.EvalHookSocket(tag)
	err := paths.CheckSocketPath(path)
	var l *agenthooks.Listener
	if err == nil {
		l, err = agenthooks.Listen(path, nil)
	}
	if err != nil {
		d.warn("the hooks of this replay's agents are not heard (%v): its shadow counts their pane against the transcript alone", err)
		return func() {}
	}
	a.Agents.SetHookSocket(l.Path())
	lctx, cancel := context.WithCancel(ctx)
	served := make(chan struct{})
	go func() {
		defer close(served)
		l.Serve(lctx, func(ev agenthooks.Event) {
			if ev.Name != agenthooks.PingName {
				a.Agents.Wake(lctx, ev)
			}
		})
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			a.Agents.SetHookSocket("")
			cancel()
			<-served
			a.Agents.WaitWakes()
			_ = os.Remove(path)
		})
	}
}

// caseShadow is a trial's shadow tally of app a's agents, the manager's
// last counts added to a's registry first (FlushHookTally); nil outside a
// trial.
func (d Deps) caseShadow(ctx context.Context, a *app.App) []eval.Shadow {
	if !d.trial() {
		return nil
	}
	a.Agents.FlushHookTally(ctx)
	return d.shadowIn(ctx, a.Store)
}

// localShadow is a trial's shadow tally of a local round, read from the
// round's registry (layout's, to which runLocalRound added its last counts
// before it closed it) through a handle that writes nothing; nil outside a
// trial, for a round that opened no registry, or one that cannot be read.
func (d Deps) localShadow(ctx context.Context, layout paths.Layout) []eval.Shadow {
	if !d.trial() || !fsx.Exists(layout.DB()) {
		return nil
	}
	st, err := store.OpenWith(layout.DB(), store.Options{QueryOnly: true})
	if err != nil {
		d.warn("the shadow tally of this local round cannot be read: %v", err)
		return nil
	}
	defer st.Close()
	return d.shadowIn(ctx, st)
}

// shadowIn is the trial backend's shadow tally in registry st
// (agents.ReadShadowAgreement), another backend's and herdr's rows left
// out.
func (d Deps) shadowIn(ctx context.Context, st *store.Store) []eval.Shadow {
	as, err := agents.ReadShadowAgreement(ctx, st, d.now())
	if err != nil {
		d.warn("the shadow tally of this replay cannot be read: %v", err)
		return nil
	}
	var out []eval.Shadow
	for _, a := range as {
		if a.Panes == d.Panes.BackendName() {
			out = append(out, eval.Shadow{Kind: a.Kind, Pair: a.Pair, Agreed: a.Agreed, Differed: a.Differed})
		}
	}
	return eval.AddShadow(out)
}

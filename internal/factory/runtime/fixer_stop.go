package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// fixerStoppedWhy is the error of a run that your stop of its fix loop
// ended.
const fixerStoppedWhy = "you stopped its fix loop"

// StopFixer parks the fixer of PR work id at your stop of its fix loop
// (`magnum abort`: the fix lane's stopFix), as the engine's stop of a pane
// agent does: the plain park (ParkFixer) refuses a run in flight and an
// agent herdr shows at work, so a loop whose fixer worked could not be
// stopped. The row's runs in flight are abandoned (fixerStoppedWhy), each
// after an esc to its agent, and agents.ParkStopped waits for herdr to show
// the row's agents at rest and tries Park while it reports them busy. A work
// whose row was never made has none. The error is Park's last: the stop
// refuses with it.
func (r *Runtime) StopFixer(ctx context.Context, id int64) error {
	pr, err := fixRowIn(ctx, r.st, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	runs, err := r.st.RunsByPR(ctx, pr.ID)
	if err != nil {
		return err
	}
	interrupted := false
	for _, run := range runs {
		switch run.State {
		case store.RunPending, store.RunSubmitted, store.RunWorking:
			if run.SessionID != nil {
				if s, err := r.st.SessionByID(ctx, *run.SessionID); err == nil {
					interrupted = r.esc(ctx, s) || interrupted
				}
			}
			r.abandon(ctx, run.ID, fixerStoppedWhy)
		}
	}
	return agents.ParkStopped(ctx, fixerStop{r, pr}, interrupted)
}

// esc sends the agent of session s an esc, by its agent name, else its
// pane; it reports whether it was sent.
func (r *Runtime) esc(ctx context.Context, s store.Session) bool {
	target := store.Deref(s.AgentName)
	if target == "" {
		target = store.Deref(s.HerdrPaneID)
	}
	if target == "" {
		return false
	}
	if err := r.d.Herdr.AgentSendKeys(context.WithoutCancel(ctx), target, "esc"); err != nil {
		r.log.Warn("fix lane: interrupt an agent at the stop of its loop", "session", s.ID, "err", err)
		return false
	}
	return true
}

// fixerStop is fix row pr as StopFixer parks it (agents.ParkStopped).
type fixerStop struct {
	r  *Runtime
	pr store.PR
}

// Interrupt sends an esc to each live agent of the row (the fixer, and an
// ask that runs beside it): no run of theirs was open, yet Park found one
// busy.
func (f fixerStop) Interrupt(ctx context.Context) bool {
	sessions, err := f.r.st.SessionsByPR(ctx, f.pr.ID)
	if err != nil {
		return false
	}
	sent := false
	for _, s := range sessions {
		if s.State == store.SessionLive && store.Deref(s.AgentKind) != config.KindShell {
			sent = f.r.esc(ctx, s) || sent
		}
	}
	return sent
}

// WaitQuiet waits, agents.StopQuietWait at most, for herdr to show no agent
// of the row working or blocked (agents.AtRest).
func (f fixerStop) WaitQuiet(ctx context.Context) {
	quiet := func(ctx context.Context) bool {
		sessions, err := f.r.st.SessionsByPR(ctx, f.pr.ID)
		if err != nil {
			return false
		}
		snap, err := f.r.d.Herdr.Snapshot(ctx)
		if err != nil {
			return false
		}
		return agents.AtRest(snap, sessions)
	}
	if !agents.WaitQuiet(ctx, agents.StopQuietWait, quiet, f.r.s.sleep) {
		f.r.log.Warn("fix lane: an agent still works after the stop's interrupt", "pr", f.pr.ID, "waited", agents.StopQuietWait)
	}
}

func (f fixerStop) Park(ctx context.Context) error { return f.r.mgr.Park(ctx, f.pr) }

func (f fixerStop) Sleep(ctx context.Context, d time.Duration) error { return f.r.s.sleep(ctx, d) }

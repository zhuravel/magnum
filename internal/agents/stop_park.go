package agents

import (
	"context"
	"errors"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// The bounds of a stop's park of an agent it interrupted (ParkStopped):
// herdr shows an agent at work for a moment after its esc, and Park refuses
// an agent herdr shows working, so a park right after the esc fails on an
// agent that stops a second later.
const (
	// StopQuietWait bounds the wait, a look a second (WaitQuiet), for herdr
	// to show the interrupted agent neither working nor blocked.
	StopQuietWait = 10 * time.Second
	// StopParkTries is how often a stop tries Park while Park reports the
	// agent busy, StopParkGap apart.
	StopParkTries = 3
	StopParkGap   = 2 * time.Second
)

// Stopping is the agent of one PR that a stop parks (ParkStopped): the
// engine's pane agent at its Close, the factory's fixer at the stop of its
// fix loop.
type Stopping interface {
	// Interrupt sends the PR's live agent an esc and reports whether it was
	// sent.
	Interrupt(ctx context.Context) bool
	// WaitQuiet waits, StopQuietWait at most, for herdr to show the PR's
	// agents at rest.
	WaitQuiet(ctx context.Context)
	// Park parks the PR's agents (Manager.Park).
	Park(ctx context.Context) error
	// Sleep waits d, or until ctx ends.
	Sleep(ctx context.Context, d time.Duration) error
}

// ParkStopped parks s's agent once the stop ended the PR's runs in flight,
// interrupted when it sent their agents an esc: it waits for the agent to
// rest (s.WaitQuiet), then tries Park while it reports the agent busy
// (StopParkTries, StopParkGap apart). Without an esc nothing waits and Park
// is tried once, unless it finds the agent busy all the same (its answer
// was read while background tasks still ran, or an abandoned turn's esc is
// a moment old): then the agent gets one esc now (s.Interrupt), and the same
// wait and tries. It returns Park's last error.
func ParkStopped(ctx context.Context, s Stopping, interrupted bool) error {
	if interrupted {
		s.WaitQuiet(ctx)
	}
	err := parkTries(ctx, s, interrupted)
	if err == nil || interrupted || !errors.Is(err, ErrBusy) || !s.Interrupt(ctx) {
		return err
	}
	s.WaitQuiet(ctx)
	return parkTries(ctx, s, true)
}

// parkTries parks s's agent; after an interrupt (retrying) it tries again
// while Park reports the agent busy, StopParkTries times at most,
// StopParkGap apart.
func parkTries(ctx context.Context, s Stopping, retrying bool) error {
	tries := 1
	if retrying {
		tries = StopParkTries
	}
	var err error
	for try := 1; try <= tries; try++ {
		if err = s.Park(ctx); err == nil || !errors.Is(err, ErrBusy) || try == tries {
			break
		}
		if s.Sleep(ctx, StopParkGap) != nil {
			break
		}
	}
	return err
}

// WaitQuiet asks quiet once a second, wait at most, until it reports true,
// waiting with sleep; it reports quiet's last answer (false when ctx ended).
func WaitQuiet(ctx context.Context, wait time.Duration, quiet func(context.Context) bool, sleep func(context.Context, time.Duration) error) bool {
	for range int(wait / time.Second) {
		if quiet(ctx) {
			return true
		}
		if sleep(ctx, time.Second) != nil {
			return false
		}
	}
	return quiet(ctx)
}

// AtRest reports whether no starting or live session of sessions has an
// agent (by its agent name, else its pane) that snap shows working or
// blocked; a session whose pane's destination did not answer
// (Snapshot.Unknown) is as unread as a snapshot that failed: not at rest.
func AtRest(snap herdr.Snapshot, sessions []store.Session) bool {
	for _, s := range sessions {
		if s.State != store.SessionLive && s.State != store.SessionStarting {
			continue
		}
		name, pane := store.Deref(s.AgentName), store.Deref(s.HerdrPaneID)
		if snap.Unknown(pane) {
			return false
		}
		for _, a := range snap.Agents {
			if (name != "" && a.Name == name) || (pane != "" && a.PaneID == pane) {
				if a.AgentStatus == herdr.StatusWorking || a.AgentStatus == herdr.StatusBlocked {
					return false
				}
				break
			}
		}
	}
	return true
}

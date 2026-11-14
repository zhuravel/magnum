package runtime

// The fixers of your PRs (DECISIONS "The factory's fix lane up to the
// fixer's turn"): a PR's fix work, its pr_work row, has an owner row of its
// own in the factory's agents store, apart from the tasks' rows and the
// liaisons': repository factory-fix/fix, numbered by the pr_work id (node
// id factory:fix:<id>), its URL the PR's page and its head the PR's remote
// head the claim fetched. The copies' fix claim makes it (the checkout's
// reservation hangs on it), and the fixer's sessions and runs hang on it
// too. Its number is a pr_work id, never a task's: ownerOf tells the row
// apart (errFixRow), so no event, recovery or watchdog step of a task's
// takes the fixer for one of the task's roles, and the observe pass
// reports the fixer's turns as the fix work's (Event.Work). The fixer runs
// in the factory's herdr session, in a workspace of its own named for the
// PR (FixerLabel), in the checkout the claim gave the PR, with the pane
// env its fix identity gives it (agents.Manager.PaneEnv: that identity's
// GitHub token alone, onlyIdentityToken). The fix lane (package factory)
// starts its turn (StartFixer), reads it (FixerRun), tells it its time is up
// (TellFixer) and parks it (ParkFixer); the runtime's watchdog and its
// recoveries are the tasks' and leave the fixer alone, so the lane bounds
// its turn itself.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// The owner rows of the PRs' fix work: their repository's owner and name,
// and the node id prefix of a row (FixNode).
const (
	FixRowOwner   = "factory-fix"
	FixRowName    = "fix"
	FixNodePrefix = "factory:fix:"
)

// FixNode is the node id of PR work id's owner row.
func FixNode(id int64) string { return FixNodePrefix + strconv.FormatInt(id, 10) }

// FixWorkOf is the pr_work id an owner row's node id names (FixNode), false
// for a row that is no fix work's.
func FixWorkOf(nodeID string) (int64, bool) {
	rest, ok := strings.CutPrefix(nodeID, FixNodePrefix)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	return id, err == nil && id > 0
}

// FixerLabel is the herdr workspace label of the fixer of a PR, key its
// owner/name#N: "factory fix owner/name#N". No attempt's or liaison's
// label reads as it, so SettleWorkspaces leaves it alone.
func FixerLabel(key string) string { return Tag + " fix " + key }

// errFixRow is ownerOf on a PR's fix work's row: its number is a pr_work id,
// not a task's, and its sessions are no role of any task's attempts.
var errFixRow = errors.New("a PR's fix work's row: no role of a task's")

// fixRowIn is PR work id's owner row in st as it is (store.ErrNotFound
// before its first claim).
func fixRowIn(ctx context.Context, st *store.Store, id int64) (store.PR, error) {
	repo, err := st.RepoByFullName(ctx, FixRowOwner+"/"+FixRowName)
	if err != nil {
		return store.PR{}, fmt.Errorf("the owner row of pr work %d: %w", id, err)
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, int(id))
	if err != nil {
		return store.PR{}, fmt.Errorf("the owner row of pr work %d: %w", id, err)
	}
	if pr.NodeID != FixNode(id) {
		return store.PR{}, fmt.Errorf("the owner row of pr work %d: %w", id, store.ErrNotFound)
	}
	return pr, nil
}

// FixerStart is a fixer's turn as the fix lane starts it (StartFixer): the
// PR's fix work (Work, its pr_work id, whose owner row the claim made) and
// its PR (Key, owner/name#N), the checkout its pane works in and the
// pane's env (the checkout's and the fixer's commands' MAGNUM_* variables),
// the fixer role as the PR's watch's fix identity resolves it, the loop's
// cycle (the run's round), what the fix prompt names besides the run
// (Input), and Record, the lane's record of the run before its prompt goes
// out: an error there abandons the run, with nothing sent.
type FixerStart struct {
	Work     int64
	Key      string
	Checkout string
	Env      map[string]string
	Role     config.Role
	Cycle    int
	Input    agents.FixPromptInput
	Record   func(ctx context.Context, run store.Run) error
}

// FixerTurn is a fixer's turn StartFixer started: its run, the report the
// run writes and the fixer's pane.
type FixerTurn struct {
	Run, Report, Pane string
}

// StartFixer starts a fixer's turn on PR work f.Work: under the holds of a
// start (mayStart: the daemon's drain, the engine's holds, the fixer kind's
// pause, the Mac's critical memory, a CLI logged out; a *WaitError then),
// a live fixer of the PR an earlier loop left is parked, so the loop's
// fixer starts fresh (its first cycle needs no compaction: a fixer resumed
// across cycles comes with the cycles), then its workspace in the factory's
// herdr session (FixerLabel, the fixer's pane alone, in f.Checkout), its
// agent, a run of kind fix (store.RunFix) and its prompt (the fix prompt,
// agents.Manager.FixPrompt, with f.Input), after f.Record. A prompt refused
// before it was sent abandons the run and fails; one that may have arrived
// (stalled, unacknowledged) is a turn the lane watches, never sent again.
func (r *Runtime) StartFixer(ctx context.Context, f FixerStart) (FixerTurn, error) {
	if !f.Role.Fix {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %s is no fix role", f.Key, f.Role.Name)
	}
	pr, err := fixRowIn(ctx, r.st, f.Work)
	if err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if _, err := r.mayStart(ctx, f.Role); err != nil {
		return FixerTurn{}, err
	}
	if s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, f.Role.Name); err == nil {
		if _, err := r.mgr.ParkSessions(ctx, pr, []int64{s.ID}); err != nil {
			return FixerTurn{}, fmt.Errorf("the fixer of %s: park the fixer an earlier loop left: %w", f.Key, err)
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	ws, err := r.mgr.EnsureWorkspace(ctx, pr, f.Checkout, f.Env, FixerLabel(f.Key), []config.Role{f.Role})
	if err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	pane := ws.Panes[agents.Role(f.Role.Name)]
	if pane == "" {
		if ws, err = r.mgr.EnsurePane(ctx, pr, ws, f.Checkout, f.Env, f.Role); err != nil {
			return FixerTurn{}, fmt.Errorf("the fixer of %s: its pane: %w", f.Key, err)
		}
		pane = ws.Panes[agents.Role(f.Role.Name)]
	}
	if err := r.mgr.StartAgent(ctx, pr, f.Role, pane, ""); err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	run, err := r.mgr.NewRun(ctx, pr, agents.Role(f.Role.Name), store.RunFix, max(f.Cycle, 1))
	if err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if f.Record != nil {
		if err := f.Record(ctx, run); err != nil {
			r.endRun(ctx, run.ID, "the fix lane could not record the run: "+err.Error())
			return FixerTurn{}, fmt.Errorf("the fixer of %s: record its run: %w", f.Key, err)
		}
	}
	text, err := r.mgr.FixPrompt(pr, agents.Role(f.Role.Name), run, f.Input)
	if err != nil {
		r.endRun(ctx, run.ID, err.Error())
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if err := r.submitFixer(ctx, f.Key, f.Work, run, text); err != nil {
		return FixerTurn{}, err
	}
	return FixerTurn{Run: run.ID, Report: store.Deref(run.ReportPath), Pane: pane}, nil
}

// submitFixer sends text as the prompt of the fixer's run (its turn on the
// PR key, work's): a prompt refused before it was sent abandons the run and
// fails, one that may have arrived (stalled, unacknowledged) is a turn the
// lane watches, never sent again.
func (r *Runtime) submitFixer(ctx context.Context, key string, work int64, run store.Run, text string) error {
	serr := r.mgr.Submit(ctx, run, text)
	if serr == nil {
		return nil
	}
	cur, err := r.st.RunByID(context.WithoutCancel(ctx), run.ID)
	switch {
	case err != nil:
		return errors.Join(serr, err)
	case cur.State == store.RunPending: // refused before it was sent
		r.endRun(ctx, run.ID, serr.Error())
		return fmt.Errorf("the fixer of %s: its prompt: %w", key, serr)
	case cur.State == store.RunFailed || cur.State == store.RunAbandoned || ctx.Err() != nil:
		return fmt.Errorf("the fixer of %s: its prompt: %w", key, serr)
	}
	// Submitted, not acknowledged: the text may be in the agent, so the
	// turn is watched and never sent again.
	r.log.Warn("a fixer's prompt was not acknowledged as working; its turn is watched", "work", work, "run", run.ID, "err", serr)
	return nil
}

// ErrFixerGone is ContinueFixer's answer when the fixer's session is no
// longer live: its turn cannot go on in it.
var ErrFixerGone = errors.New("its session is gone")

// FixerContinue is a fixer's turn that goes on in its live session after
// its run paused on its kind's pause (ContinueFixer): the PR's fix work and
// its PR (Work, Key), the fixer role, the loop's cycle, the prompt as the
// new run's (Text: its report and marker are the new run's) and Record, the
// lane's record of the new run before its prompt goes out.
type FixerContinue struct {
	Work   int64
	Key    string
	Role   config.Role
	Cycle  int
	Text   func(run store.Run) string
	Record func(ctx context.Context, run store.Run) error
}

// ContinueFixer goes on with a fixer's turn whose run paused (a usage
// limit, a logout, an overload: the run was abandoned as paused) once its
// kind's pause is over, in the same live session, which keeps the
// conversation (the reviewer's P2-3 on T4a.2): a new run of kind fix in it,
// recorded by the lane (f.Record) before its prompt (f.Text) goes out.
// Under the holds of a start (a pause still in force, the drain: a
// *WaitError); a session that is no longer live is ErrFixerGone.
func (r *Runtime) ContinueFixer(ctx context.Context, f FixerContinue) (FixerTurn, error) {
	pr, err := fixRowIn(ctx, r.st, f.Work)
	if err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if _, err := r.mayStart(ctx, f.Role); err != nil {
		return FixerTurn{}, err
	}
	s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, f.Role.Name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, ErrFixerGone)
	case err != nil:
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	run, err := r.mgr.NewRun(ctx, pr, agents.Role(f.Role.Name), store.RunFix, max(f.Cycle, 1))
	if err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if f.Record != nil {
		if err := f.Record(ctx, run); err != nil {
			r.endRun(ctx, run.ID, "the fix lane could not record the run: "+err.Error())
			return FixerTurn{}, fmt.Errorf("the fixer of %s: record its run: %w", f.Key, err)
		}
	}
	if err := r.submitFixer(ctx, f.Key, f.Work, run, f.Text(run)); err != nil {
		return FixerTurn{}, err
	}
	return FixerTurn{Run: run.ID, Report: store.Deref(run.ReportPath), Pane: store.Deref(s.HerdrPaneID)}, nil
}

// FixerRunState is a fixer's run as the agents store keeps it (FixerRun):
// its state (store.Run*) and its error, and Lost, its session is no longer
// live (its pane was lost, or it was parked or quit).
type FixerRunState struct {
	State, Why string
	Lost       bool
}

// FixerRun is the fixer's run id as the agents store keeps it, which a
// restart keeps too.
func (r *Runtime) FixerRun(ctx context.Context, id string) (FixerRunState, error) {
	run, err := r.st.RunByID(ctx, id)
	if err != nil {
		return FixerRunState{}, err
	}
	out := FixerRunState{State: run.State, Why: store.Deref(run.Error)}
	if run.SessionID != nil {
		s, err := r.st.SessionByID(ctx, *run.SessionID)
		if err != nil {
			return FixerRunState{}, err
		}
		out.Lost = s.State != store.SessionLive && s.State != store.SessionStarting
	}
	return out, nil
}

// TellFixer types text into the turn of the fixer's run id (the time-up
// line), as part of that turn.
func (r *Runtime) TellFixer(ctx context.Context, id, text string) error {
	run, err := r.st.RunByID(ctx, id)
	if err != nil {
		return err
	}
	return r.mgr.Tell(ctx, run, text)
}

// ParkFixer parks the fixer of PR work id (its live sessions: a stop of its
// loop); a fix work whose row was never made has none.
func (r *Runtime) ParkFixer(ctx context.Context, id int64) error {
	pr, err := fixRowIn(ctx, r.st, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.mgr.Park(ctx, pr)
}

// fixerCompleted is completed for a turn of a PR's fixer (its row pr, its
// session s): a usage limit, a logout, an overload or a model's own limit
// on its screen pause its kind and abandon the run as paused (PausedPrefix,
// its wait), a refusal abandons it and quits the session, and anything else
// is the turn's end. Each is an event of the fix work's (Event.Work), never
// a task's, and no RoleRun is recorded: the fixer runs in no attempt.
func (r *Runtime) fixerCompleted(ctx context.Context, s store.Session, pr store.PR, run store.Run) []Event {
	id, _ := FixWorkOf(pr.NodeID)
	ev := Event{Work: id, Role: run.Role, RunID: run.ID}
	kind := store.Deref(s.AgentKind)
	h := r.health(ctx, s, run)
	switch h.Kind {
	case agents.HealthUsageLimit, agents.HealthLoginRequired, agents.HealthOverloaded, agents.HealthModelLimit:
		who := map[agents.HealthKind]string{agents.HealthUsageLimit: pauseUsage, agents.HealthLoginRequired: pauseLogin,
			agents.HealthOverloaded: pauseOverload, agents.HealthModelLimit: pauseUsage}[h.Kind]
		var until = h.ResetAt
		w := r.pause(ctx, kind, who, store.Deref(until))
		r.endRun(ctx, run.ID, PausedPrefix+w.Error())
		ev.Kind, ev.Reason = EventPaused, w.Error()
	case agents.HealthRefused:
		r.endRun(ctx, run.ID, "refused: "+h.Detail)
		if err := r.mgr.Quit(ctx, s); err != nil {
			r.log.Warn("quit a refused fixer's session", "work", id, "err", err)
		}
		ev.Kind, ev.Reason = EventRefused, kind+": "+cmpText(h.Detail, "a safety warning")
	default:
		ev.Kind = EventEnded
	}
	return []Event{ev}
}

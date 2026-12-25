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
// starts a loop's first turn (StartFixer), brings the loop's fixer back for
// a next cycle (ResumeFixer: a pane of another identity parked first) and
// prompts it (PromptFixer, never as another identity), reads its pane's
// context figure (FixerPane), compacts it or starts it fresh in its pane
// (CompactFixer, FreshFixer), goes on with a paused turn (ContinueFixer,
// never as another identity), reads a run (FixerRun), tells it its time is
// up (TellFixer) and parks it (ParkFixer); the runtime's watchdog and its
// recoveries are the tasks' and leave the fixer alone, so the lane bounds
// its turn itself.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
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
// out: an error there abandons the run, with nothing sent. External, when
// set, is the name of the file of the other reviewers' items that Record
// wrote beside the run's report (fixwork.ExternalFile), which the prompt
// names there (Input.ExternalFile) when Record wrote it: the report's
// directory is the run's, made only once the turn starts, and a file the
// lane could not read or write is named nowhere (the fixer then answers
// magnum's findings alone). CI, when set, is the name of the CI reader's
// file that Record wrote beside the run's report (fixwork.CIFailuresFile,
// a CI fix's), which the prompt names there (Input.CIFile) when Record wrote
// it; QA, likewise, the name of the bugs file of a QA-only fix (qa-bugs.json,
// the factory's staging QA's), named there as Input.QAFile. Notes, when set,
// is the repository's notes
// file, of which the fixer reads a copy frozen beside the run's report as
// its prompt is written, in parts (agents.FreezeNotes, Input.NotesParts),
// as a round's roles read theirs: a rewrite of the live file while the
// fixer works changes nothing it was given, and a repository without notes
// gives it none.
type FixerStart struct {
	Work     int64
	Key      string
	Checkout string
	Env      map[string]string
	Role     config.Role
	Cycle    int
	Input    agents.FixPromptInput
	Record   func(ctx context.Context, run store.Run) error
	External string
	CI       string
	QA       string
	Notes    string
}

// FixerGuard is the engine's last check before the fixer of PR work work
// starts, resumes, is compacted or gets a prompt (DECISIONS "The factory
// never runs Codex on a PR magnum flagged"): nil when role may work on the
// PR, a *WaitError while that cannot be read (the step waits), and any
// other error when role's kind never works on the PR again (the step does
// not run, and the error says why).
type FixerGuard func(ctx context.Context, work int64, role config.Role) error

// GuardFixers sets the check that StartFixer, ResumeFixer, PromptFixer,
// ContinueFixer, FreshFixer and CompactFixer ask before anything else (the
// engine sets it once it is built), so a fixer of a kind off its PR's work
// never starts there, whichever step of the fix lane asks; nil checks
// nothing.
func (r *Runtime) GuardFixers(g FixerGuard) {
	r.guardMu.Lock()
	defer r.guardMu.Unlock()
	r.fixerGuard = g
}

// fixerMay asks the engine's check (GuardFixers) whether role may work on
// PR work work now: nil, a *WaitError, or an error naming the PR work.
func (r *Runtime) fixerMay(ctx context.Context, work int64, role config.Role) error {
	if err := r.fixerClear(ctx, work, role); err != nil { // refused.go: an earlier Codex session of the work refused
		return err
	}
	r.guardMu.Lock()
	g := r.fixerGuard
	r.guardMu.Unlock()
	if g == nil {
		return nil
	}
	err := g(ctx, work, role)
	var wait *WaitError
	if err == nil || errors.As(err, &wait) {
		return err
	}
	return fmt.Errorf("the fixer of PR work %d does not start: %w", work, err)
}

// FixerTurn is a fixer's turn StartFixer or PromptFixer started: its run,
// the report the run writes and the fixer's pane, and Renewed: the live
// fixer StartFixer parked first acted as another identity than the turn's
// (its pane's gh selection or its commits' author: fixRenewKeys).
type FixerTurn struct {
	Run, Report, Pane string
	Renewed           bool
}

// fixRenewKeys are the pane env keys that tell which identity a fixer pane
// acts as: its gh selection and its commits' author (the engine's
// fixRenewKeys). The MAGNUM_* keys do not count: a pane made before they
// were set is the same identity.
var fixRenewKeys = []string{"GH_CONFIG_DIR", "GIT_AUTHOR_EMAIL"}

// ErrFixerIdentity is ContinueFixer's and PromptFixer's answer when the
// fixer's live pane was made as another identity than its role resolves now
// (a change of the watch's fix_identity or of the App's user_id while its
// turn paused, or while a next cycle waited before its prompt, which a
// daemon restart brings): its turn must not go on as the old one.
var ErrFixerIdentity = errors.New("its pane acts as another identity than its fix identity now")

// sameIdentity is nil when live session s, the fixer of PR key, acts as
// role's identity from env (otherIdentity), ErrFixerIdentity when its pane
// acts as another, and the error of an identity that does not resolve.
func (r *Runtime) sameIdentity(s store.Session, key string, env map[string]string, role config.Role) error {
	switch other, err := r.otherIdentity(s, env, role); {
	case err != nil:
		return fmt.Errorf("the fixer of %s: %w", key, err)
	case other:
		return fmt.Errorf("the fixer of %s: %w, %s", key, ErrFixerIdentity, role.Identity)
	}
	return nil
}

// otherIdentity reports whether live session s's pane was made as another
// identity than role's pane from env would act as (agents.Manager.PaneEnv,
// on fixRenewKeys, a missing key counting as ""). An identity that does not
// resolve is an error: no pane would be made for it.
func (r *Runtime) otherIdentity(s store.Session, env map[string]string, role config.Role) (bool, error) {
	want, err := r.mgr.PaneEnv(env, role)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(fixRenewKeys, func(k string) bool { return s.Env[k] != want[k] }), nil
}

// StartFixer starts a fixer's turn on PR work f.Work: under the holds of a
// start (mayStart: the daemon's drain, the engine's holds, the fixer kind's
// pause, the Mac's critical memory, a CLI logged out; a *WaitError then),
// a live fixer of the PR an earlier loop left is parked, so the loop's
// fixer starts fresh (its first cycle needs no compaction; a next cycle
// resumes it, ResumeFixer), saying whether it acted as another identity
// (FixerTurn.Renewed), then its workspace in the factory's herdr session
// (FixerLabel, the fixer's pane alone, in f.Checkout), its agent, a run of
// kind fix (store.RunFix) and its prompt (the fix prompt,
// agents.Manager.FixPrompt, with f.Input), after f.Record. A prompt refused
// before it was sent abandons the run and fails; one that may have arrived
// (stalled, unacknowledged) is a turn the lane watches, never sent again.
func (r *Runtime) StartFixer(ctx context.Context, f FixerStart) (FixerTurn, error) {
	if !f.Role.Fix {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %s is no fix role", f.Key, f.Role.Name)
	}
	if err := r.fixerMay(ctx, f.Work, f.Role); err != nil {
		return FixerTurn{}, err
	}
	pr, err := fixRowIn(ctx, r.st, f.Work)
	if err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if _, err := r.mayStart(ctx, f.Role); err != nil {
		return FixerTurn{}, err
	}
	renewed := false
	if s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, f.Role.Name); err == nil {
		var other error
		if renewed, other = r.otherIdentity(s, f.Env, f.Role); errors.Is(other, agents.ErrIdentityUnavailable) {
			return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, other) // nothing parked: the next try still says Renewed
		} // any other identity that does not resolve fails at its pane below
		if _, err := r.mgr.ParkSessions(ctx, pr, []int64{s.ID}); err != nil {
			return FixerTurn{}, fmt.Errorf("the fixer of %s: park the fixer an earlier loop left: %w", f.Key, err)
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	pane, err := r.fixerPane(ctx, pr, f.Key, f.Checkout, f.Env, f.Role)
	if err != nil {
		return FixerTurn{}, err
	}
	if err := r.mgr.StartAgent(ctx, pr, f.Role, pane, ""); err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	turn, err := r.promptFixer(ctx, pr, f)
	turn.Pane, turn.Renewed = pane, renewed
	return turn, err
}

// fixerPane is the fixer's pane of PR row pr (its fix work's PR key), in
// its workspace of the factory's herdr session (FixerLabel, the fixer's
// pane alone, in checkout, with env), made when it has none.
func (r *Runtime) fixerPane(ctx context.Context, pr store.PR, key, checkout string, env map[string]string, role config.Role) (string, error) {
	ws, err := r.mgr.EnsureWorkspace(ctx, pr, checkout, env, FixerLabel(key), []config.Role{role})
	if err != nil {
		return "", fmt.Errorf("the fixer of %s: %w", key, err)
	}
	pane := ws.Panes[agents.Role(role.Name)]
	if pane == "" {
		if ws, err = r.mgr.EnsurePane(ctx, pr, ws, checkout, env, role); err != nil {
			return "", fmt.Errorf("the fixer of %s: its pane: %w", key, err)
		}
		pane = ws.Panes[agents.Role(role.Name)]
	}
	return pane, nil
}

// promptFixer sends the fix prompt of f to the fixer of PR row pr, whose
// agent is up: a run of kind fix in f.Cycle's round, f.Record before the
// prompt (an error there abandons the run, with nothing sent), and the
// prompt (agents.Manager.FixPrompt with f.Input), as StartFixer's doc says.
func (r *Runtime) promptFixer(ctx context.Context, pr store.PR, f FixerStart) (FixerTurn, error) {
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
	in := f.Input
	if f.External != "" && store.Deref(run.ReportPath) != "" {
		if path := filepath.Join(filepath.Dir(store.Deref(run.ReportPath)), f.External); fileExists(path) {
			in.ExternalFile = path
		}
	}
	if f.CI != "" && store.Deref(run.ReportPath) != "" {
		if path := filepath.Join(filepath.Dir(store.Deref(run.ReportPath)), f.CI); fileExists(path) {
			in.CIFile = path
		}
	}
	if f.QA != "" && store.Deref(run.ReportPath) != "" {
		if path := filepath.Join(filepath.Dir(store.Deref(run.ReportPath)), f.QA); fileExists(path) {
			in.QAFile = path
		}
	}
	if f.Notes != "" && store.Deref(run.ReportPath) != "" { // the repository's notes, frozen as the prompt is written
		dir := filepath.Dir(store.Deref(run.ReportPath))
		err := os.MkdirAll(dir, 0o700)
		var np agents.NotesParts
		if err == nil {
			np, err = agents.FreezeNotes(f.Notes, dir)
		}
		if err != nil {
			r.log.Warn("freeze the repository notes for a fixer", "work", f.Work, "err", err)
		}
		in.NotesParts = np
	}
	text, err := r.mgr.FixPrompt(pr, agents.Role(f.Role.Name), run, in)
	if err != nil {
		r.endRun(ctx, run.ID, err.Error())
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if err := r.submitFixer(ctx, f.Key, f.Work, run, text); err != nil {
		return FixerTurn{}, err
	}
	return FixerTurn{Run: run.ID, Report: store.Deref(run.ReportPath)}, nil
}

// FixerResume is a next cycle's fixer as the fix lane brings it back
// (ResumeFixer): the PR's fix work and its PR (Work, Key), the checkout its
// pane works in and the pane's env (as FixerStart's), and the fixer role as
// the PR's watch resolves it now.
type FixerResume struct {
	Work     int64
	Key      string
	Checkout string
	Env      map[string]string
	Role     config.Role
}

// FixerResumed is the fixer ResumeFixer brought back: its pane; Resumed,
// its conversation goes on (its live session kept, or its parked one
// resumed), false for a fixer started fresh with nothing to resume; Live,
// its session was live before the cycle (its status line drawn long ago);
// and Renewed, its live pane acted as another identity and was parked
// first.
type FixerResumed struct {
	Pane                   string
	Resumed, Live, Renewed bool
}

// ResumeFixer brings back the fixer of PR work f.Work for a next cycle of
// its loop, before the cycle's prompt (PromptFixer), under the holds of a
// start (mayStart: a *WaitError): a live fixer acting as f.Role's identity
// is kept as it is; one acting as another (fixRenewKeys: a fixer App's
// change, or its user_id's) is parked first (Renewed: the engine's
// fixRenewPane), and the conversation toReviewing's park kept (the agents
// store's resume id of the fix row and role, agents.Manager.ResumeID) goes
// on in its workspace's pane, made with f.Env when it has none; a resume
// that fails, or nothing to resume, starts the fixer fresh (Resumed false),
// as the engine's ensureAgent does.
func (r *Runtime) ResumeFixer(ctx context.Context, f FixerResume) (FixerResumed, error) {
	if !f.Role.Fix {
		return FixerResumed{}, fmt.Errorf("the fixer of %s: %s is no fix role", f.Key, f.Role.Name)
	}
	if err := r.fixerMay(ctx, f.Work, f.Role); err != nil {
		return FixerResumed{}, err
	}
	pr, err := fixRowIn(ctx, r.st, f.Work)
	if err != nil {
		return FixerResumed{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if _, err := r.mayStart(ctx, f.Role); err != nil {
		return FixerResumed{}, err
	}
	var out FixerResumed
	switch s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, f.Role.Name); {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return FixerResumed{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	default:
		other, err := r.otherIdentity(s, f.Env, f.Role)
		switch {
		case err != nil:
			return FixerResumed{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
		case !other && s.State == store.SessionLive && store.Deref(s.AgentName) != "":
			return FixerResumed{Pane: store.Deref(s.HerdrPaneID), Resumed: true, Live: true}, nil
		case other:
			if _, err := r.mgr.ParkSessions(ctx, pr, []int64{s.ID}); err != nil {
				return FixerResumed{}, fmt.Errorf("the fixer of %s acts as another identity than %s and could not be parked: %w", f.Key,
					f.Role.Identity, err)
			}
			out.Renewed = true
		}
	}
	pane, err := r.fixerPane(ctx, pr, f.Key, f.Checkout, f.Env, f.Role)
	if err != nil {
		return FixerResumed{}, err
	}
	out.Pane = pane
	resume, err := r.mgr.ResumeID(ctx, pr.ID, agents.Role(f.Role.Name))
	if err != nil {
		return FixerResumed{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if resume != "" {
		err := r.mgr.StartAgent(ctx, pr, f.Role, pane, resume)
		if err == nil {
			out.Resumed = true
			return out, nil
		}
		r.log.Warn("a fixer's resume failed; it starts fresh", "work", f.Work, "err", err)
	}
	if err := r.mgr.StartAgent(ctx, pr, f.Role, pane, ""); err != nil {
		return FixerResumed{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	return out, nil
}

// PromptFixer sends a next cycle's fix prompt (f, as StartFixer's: Input
// and Record; its Checkout is not read, and Env is the cycle's env, as
// ResumeFixer's, the identity its pane should act as is read from) to the
// fixer of PR work f.Work that ResumeFixer brought back, under the holds of
// a start (mayStart: a *WaitError): a run of kind fix, recorded by the lane
// before its prompt goes out, as StartFixer's. A fixer with no live session
// is ErrFixerGone, and one whose pane acts as another identity than f.Role's
// now (fixRenewKeys: the fix identity or the App's user_id changed while the
// cycle waited before its prompt, which a restart brings; R-P3-1 of
// T4a.2b's review) is ErrFixerIdentity, as ContinueFixer's, with nothing
// sent and no run made: no prompt goes out as the old identity.
func (r *Runtime) PromptFixer(ctx context.Context, f FixerStart) (FixerTurn, error) {
	if err := r.fixerMay(ctx, f.Work, f.Role); err != nil {
		return FixerTurn{}, err
	}
	pr, err := fixRowIn(ctx, r.st, f.Work)
	if err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if _, err := r.mayStart(ctx, f.Role); err != nil {
		return FixerTurn{}, err
	}
	s, err := r.liveFixer(ctx, pr, f.Key, f.Role.Name)
	if err != nil {
		return FixerTurn{}, err
	}
	if err := r.sameIdentity(s, f.Key, f.Env, f.Role); err != nil {
		return FixerTurn{}, err
	}
	turn, err := r.promptFixer(ctx, pr, f)
	turn.Pane = store.Deref(s.HerdrPaneID)
	return turn, err
}

// liveFixer is the live session of role, the fixer of PR row pr (its fix
// work's PR key); none is ErrFixerGone.
func (r *Runtime) liveFixer(ctx context.Context, pr store.PR, key, role string) (store.Session, error) {
	s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, role)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return store.Session{}, fmt.Errorf("the fixer of %s: %w", key, ErrFixerGone)
	case err != nil:
		return store.Session{}, fmt.Errorf("the fixer of %s: %w", key, err)
	}
	return s, nil
}

// FixerPane is what the pane of a PR's live fixer shows: how full its
// context is (Used, percent, its kind's context_pattern on its status
// lines: agents.Manager.ContextUsed; Shown false for no figure) and whether
// its agent is idle, between two turns (Idle).
type FixerPane struct {
	Used        int
	Shown, Idle bool
}

// FixerPane reads the pane of the live fixer of PR work work (role, its
// role's name) once: no session is ErrFixerGone, and a pane herdr cannot
// read shows no figure and no idle agent.
func (r *Runtime) FixerPane(ctx context.Context, work int64, role string) (FixerPane, error) {
	pr, err := fixRowIn(ctx, r.st, work)
	if err != nil {
		return FixerPane{}, err
	}
	s, err := r.liveFixer(ctx, pr, FixNode(work), role)
	if err != nil {
		return FixerPane{}, err
	}
	var out FixerPane
	out.Used, out.Shown = r.mgr.ContextUsed(ctx, s)
	if p, err := r.d.Herdr.PaneGet(ctx, store.Deref(s.HerdrPaneID)); err == nil {
		out.Idle = p.AgentStatus == herdr.StatusIdle || p.AgentStatus == herdr.StatusDone
	}
	return out, nil
}

// CompactFixer compacts the conversation of the live fixer of PR work work
// (agents.Manager.Compact: /compact typed between two turns, the wait for
// its turn's end, at most agents.CompactTimeout), which the fix lane runs
// off its tick; no session is ErrFixerGone.
func (r *Runtime) CompactFixer(ctx context.Context, work int64, role string) error {
	pr, err := fixRowIn(ctx, r.st, work)
	if err != nil {
		return err
	}
	s, err := r.liveFixer(ctx, pr, FixNode(work), role)
	if err != nil {
		return err
	}
	if err := r.fixerMay(ctx, work, config.Role{Name: role, Kind: store.Deref(s.AgentKind)}); err != nil { // /compact is a prompt to its kind
		return err
	}
	return r.mgr.Compact(ctx, s)
}

// FreshFixer starts the fixer of PR work work fresh in its own pane, its
// conversation kept but no longer resumed (the engine's fixFresh: a fixer
// still too full after its compaction, or whose /compact did not finish):
// a live one is quit first (agents.Manager.Quit, which parks it), then a
// fresh agent of role starts in the pane its newest session had, once
// herdr lists no agent in it. A live fixer that does not quit (it works, a
// dialog holds it) goes on in its conversation: fresh false, no error, as
// the engine's quitToRenew. Errors fail the fresh start: herdr still lists
// an agent in the pane, which a start would adopt (agents.ErrBusy), and no
// pane to start in (ErrFixerGone).
func (r *Runtime) FreshFixer(ctx context.Context, work int64, role config.Role) (fresh bool, err error) {
	if err := r.fixerMay(ctx, work, role); err != nil {
		return false, err
	}
	pr, err := fixRowIn(ctx, r.st, work)
	if err != nil {
		return false, err
	}
	key := FixNode(work)
	if s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, role.Name); err == nil {
		if err := r.mgr.Quit(ctx, s); err != nil {
			r.log.Warn("a fixer could not be quit for a fresh session; it goes on in its conversation", "work", work, "err", err)
			return false, nil
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return false, fmt.Errorf("the fixer of %s: %w", key, err)
	}
	s, ok := r.newestSession(ctx, pr.ID, role.Name)
	pane := store.Deref(s.HerdrPaneID)
	if !ok || pane == "" {
		return false, fmt.Errorf("the fixer of %s: no pane to start it fresh in: %w", key, ErrFixerGone)
	}
	snap, err := r.d.Herdr.Snapshot(ctx)
	if err != nil {
		return false, fmt.Errorf("the fixer of %s: %w", key, err)
	}
	found := false
	for _, p := range snap.Panes {
		if p.ID != pane {
			continue
		}
		if found = true; p.Agent != "" {
			return false, fmt.Errorf("the fixer of %s: herdr still lists an agent in its pane, which a fresh start would adopt: %w", key, agents.ErrBusy)
		}
	}
	if !found {
		return false, fmt.Errorf("the fixer of %s: its pane is gone: %w", key, ErrFixerGone)
	}
	if err := r.mgr.StartAgent(ctx, pr, role, pane, ""); err != nil {
		return false, fmt.Errorf("the fixer of %s: %w", key, err)
	}
	return true, nil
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
		if !r.refusedSend(ctx, run.ID, serr) { // a session Codex refused content in: its refused end (refused.go)
			r.endRun(ctx, run.ID, serr.Error())
		}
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
// its PR (Work, Key), its checkout (Checkout, which a fixer parked for a move
// of it is resumed in), the fixer role as the PR's watch resolves it now, the
// pane env its identity is read from (Env, as FixerStart's), the loop's
// cycle, the run the pause ended (Paused, the turn's run: marked
// FixerContinued before the new run is made), the prompt as the new run's
// (Text: its report and marker are the new run's) and Record, the lane's
// record of the new run before its prompt goes out.
type FixerContinue struct {
	Work     int64
	Key      string
	Checkout string
	Role     config.Role
	Env      map[string]string
	Cycle    int
	Paused   string
	Text     func(run store.Run) string
	Record   func(ctx context.Context, run store.Run) error
}

// FixerContinued is the outcome of a fixer's run that its kind's pause
// ended and whose turn went on in a new run of the same cycle
// (ContinueFixer marks it, the run still abandoned with PausedPrefix and
// the pause), or of a fix cycle's turn that ended before the cycle's next
// turn around its local round (its run still ended): the readers that
// count the factory's fix cycles (`magnum stats` FIX CYCLES, the
// improvement loop's Fixer trial) skip such a run, so a cycle counts once
// however often its turn paused and however many turns its local rounds
// took. A paused run with no mark (the loop stopped during its pause, its
// session gone) is its cycle's.
const FixerContinued = "continued"

// ContinueFixer goes on with a fixer's turn whose run paused (a usage
// limit, a logout, an overload: the run was abandoned as paused) once its
// kind's pause is over, in the same live session, which keeps the
// conversation (the reviewer's P2-3 on T4a.2): a new run of kind fix in it,
// recorded by the lane (f.Record) before its prompt (f.Text) goes out.
// Under the holds of a start (a pause still in force, the drain: a
// *WaitError); a session that is no longer live is ErrFixerGone, but for one
// ParkReloading parked for a move of the checkout, which is resumed first
// (fixer_move.go; a pane server that does not answer then is a *WaitError),
// and one whose pane acts as another identity than f.Role's now (fixRenewKeys: the
// fix identity or the App's user_id changed during the pause, the
// reviewer's B5 on T4a.2b) is ErrFixerIdentity, with nothing sent: the turn
// must not go on as the old identity. Past those, the run the pause ended
// (f.Paused) is marked FixerContinued before the new run is made (F1 of
// T4a.3b's review), so a crash between the two leaves a turn the restart
// goes on with, never one counted twice; a mark that cannot be written is
// a *WaitError, with no new run: the turn goes on at a later try. A new run
// that cannot be made takes the mark back: the turn fails, and its paused
// run stays its cycle's.
func (r *Runtime) ContinueFixer(ctx context.Context, f FixerContinue) (FixerTurn, error) {
	if err := r.fixerMay(ctx, f.Work, f.Role); err != nil {
		return FixerTurn{}, err
	}
	pr, err := fixRowIn(ctx, r.st, f.Work)
	if err != nil {
		return FixerTurn{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if _, err := r.mayStart(ctx, f.Role); err != nil {
		return FixerTurn{}, err
	}
	s, err := r.fixerToContinue(ctx, pr, f) // fixer_move.go
	if err != nil {
		return FixerTurn{}, err
	}
	if err := r.sameIdentity(s, f.Key, f.Env, f.Role); err != nil {
		return FixerTurn{}, err
	}
	if err := r.markContinued(ctx, f.Paused, true); err != nil {
		return FixerTurn{}, &WaitError{Who: "agents store", What: fmt.Sprintf("the run its pause ended (%s) cannot be marked as continued (%v)",
			f.Paused, err)}
	}
	run, err := r.mgr.NewRun(ctx, pr, agents.Role(f.Role.Name), store.RunFix, max(f.Cycle, 1))
	if err != nil {
		if uerr := r.markContinued(ctx, f.Paused, false); uerr != nil {
			r.log.Warn("take back the mark of a paused fixer run whose turn made no new run", "work", f.Work, "run", f.Paused, "err", uerr)
		}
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

// markContinued marks run id, which its kind's pause ended (abandoned), or
// a turn of a fix cycle that ended before the cycle's next turn around its
// local round (ended or verified: DECISIONS "A fix cycle's local rounds"),
// as gone on in a new run (on: outcome FixerContinued; its state and its
// pause's words stay), again to no harm after a crash, or takes its mark
// back (a continue that made no new run, whose turn fails: the run stays
// its cycle's); no id, and a run the agents store does not hold (which no
// reader counts), change nothing.
func (r *Runtime) markContinued(ctx context.Context, id string, on bool) error {
	if id == "" {
		return nil
	}
	err := r.st.TransitionRun(context.WithoutCancel(ctx), id, []string{store.RunAbandoned, store.RunEnded, store.RunVerified}, "", func(u *store.RunUpdate) {
		if on {
			u.Set("outcome", FixerContinued)
			return
		}
		u.Where("outcome", FixerContinued)
		u.Set("outcome", nil)
	})
	if errors.Is(err, store.ErrNotFound) || (!on && errors.Is(err, store.ErrConflict)) { // gone, or no mark to take back
		return nil
	}
	return err
}

// FixerRunState is a fixer's run as the agents store keeps it (FixerRun):
// its state (store.Run*) and its error, Lost, its session is no longer
// live (its pane was lost, or it was parked or quit), and Blocked, herdr
// showed its pane blocked at the last observe pass (a dialog the factory
// does not answer, which the fix lane's alert of it stands on).
type FixerRunState struct {
	State, Why    string
	Lost, Blocked bool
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
		out.Blocked = herdr.Status(store.Deref(s.AgentStatus)) == herdr.StatusBlocked
	}
	return out, nil
}

// FixerTyped reports whether someone typed into the pane of the fixer's
// run id while it was in flight (agents.Manager.TypedDuringRun: a claude
// fixer's transcript), for the settle's words; a run it cannot read, and
// any other kind, report false.
func (r *Runtime) FixerTyped(ctx context.Context, id string) bool {
	run, err := r.st.RunByID(ctx, id)
	if err != nil {
		return false
	}
	return r.mgr.TypedDuringRun(ctx, run)
}

// TellFixer types text into the turn of the fixer's run id (the time-up
// line), as part of that turn.
func (r *Runtime) TellFixer(ctx context.Context, id, text string) error {
	run, err := r.st.RunByID(ctx, id)
	if err != nil {
		return err
	}
	err = r.mgr.Tell(ctx, run, text)
	r.refusedSend(ctx, id, err) // a session Codex refused content in: nothing typed, its refused end (refused.go)
	return err
}

// RetellFixer types text into the ended turn of the fixer's run id, within
// that run, and puts the run back at work (agents.Manager.Retell): the
// rewrite of a report that does not fit the fix skill's format.
func (r *Runtime) RetellFixer(ctx context.Context, id, text string) error {
	run, err := r.st.RunByID(ctx, id)
	if err != nil {
		return err
	}
	err = r.mgr.Retell(ctx, run, text)
	r.refusedSend(ctx, id, err) // as TellFixer
	return err
}

// ParkFixer parks the fixer of PR work id (its live sessions: the end of
// its loop; your stop of it is StopFixer's); a fix work whose row was never
// made has none.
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

// FixerLeft is the fixer of a PR's fix work that an earlier loop left, as
// ParkLeft parks it: the work and its PR (Work, Key), and the role and pane
// env of the loop that parks it (Role, Env: the identity its pane should
// act as; a Role with no name tells none).
type FixerLeft struct {
	Work int64
	Key  string
	Role config.Role
	Env  map[string]string
}

// FixerParked is what ParkLeft did with the fixer an earlier loop left:
// Parked, its live sessions were parked (agents.Manager.Park, their
// conversations kept); Renewed, its pane acted as another identity than
// FixerLeft.Role's (fixRenewKeys), which the fix lane says once; AtWork, the
// role at work in it that kept it from the park ("" for none): its run in
// flight, or you in its pane (You).
type FixerParked struct {
	Parked, Renewed bool
	AtWork          string
	You             bool
}

// ParkLeft parks the fixer of PR work f.Work that an earlier loop left live
// in its checkout, as ParkFixer does, once nobody is at work in it
// (FixAtWork: no run of its in flight, and you in none of its panes): one at
// work parks nothing and says who (AtWork, You). A park herdr shows busy (a
// run that started between the look and the park, an agent working or
// blocked) is agents.ErrBusy, its sessions unchanged. A work with no owner
// row, or whose row has no live session, parks nothing: no error.
func (r *Runtime) ParkLeft(ctx context.Context, f FixerLeft) (FixerParked, error) {
	pr, err := fixRowIn(ctx, r.st, f.Work)
	if errors.Is(err, store.ErrNotFound) {
		return FixerParked{}, nil
	}
	if err != nil {
		return FixerParked{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	sessions, err := r.st.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return FixerParked{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	}
	if !slices.ContainsFunc(sessions, func(s store.Session) bool {
		return s.State == store.SessionLive || s.State == store.SessionStarting
	}) {
		return FixerParked{}, nil
	}
	role, you, err := r.rowAtWork(ctx, pr, f.Key)
	switch {
	case err != nil:
		return FixerParked{}, err
	case role != "":
		return FixerParked{AtWork: role, You: you}, nil
	}
	var out FixerParked
	if f.Role.Name != "" {
		if s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, f.Role.Name); err == nil {
			out.Renewed, _ = r.otherIdentity(s, f.Env, f.Role) // an identity that does not resolve fails at the start's pane
		}
	}
	if err := r.mgr.Park(ctx, pr); err != nil {
		return FixerParked{}, fmt.Errorf("the fixer of %s: park the fixer an earlier loop left: %w", f.Key, err)
	}
	out.Parked = true
	return out, nil
}

// TidyFixer tidies the scratch folder of PR work id's fixer at its cycle's
// end (agents.Manager.TidyScratch over the work's owner row): emptied while
// its pane lives and its agent is not at work, removed once its session
// retired. A work with no row has nothing to tidy.
func (r *Runtime) TidyFixer(ctx context.Context, id int64) error {
	pr, err := fixRowIn(ctx, r.st, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.mgr.TidyScratch(ctx, pr)
}

// SweepScratch sweeps the factory's scratch roots (agents.Manager.
// SweepScratch): those of checkouts, the factory's copies and fix
// checkouts, and those of its live sessions' folders. Its local review
// rounds' folders are held by the same space while their round runs.
func (r *Runtime) SweepScratch(ctx context.Context, checkouts []string) error {
	return r.mgr.SweepScratch(ctx, checkouts)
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
		return r.fixerRefused(ctx, s, pr, run, h) // refused.go
	default:
		ev.Kind = EventEnded
	}
	return []Event{ev}
}

// fileExists reports whether path names a file that can be stat'ed.
func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

package runtime

// The asks of a PR work's fix row (DECISIONS "The factory's fix lane up to
// the fixer's turn"): a role that works one turn beside the work's fixer,
// as Ask does beside a task's liaison. The retake step of the fix lane asks
// a browser walker so, to capture the pages of the app running in the fix
// copy. The walker's session hangs on the work's fix row (fixRowIn: the row
// the copies' claim made, with the fixer's), never on a row of its own and
// never on a task's.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// fixWorkName names PR work w as the fix lane's events do: owner/name#N.
func fixWorkName(w registry.PRWork) string { return w.Repo + "#" + strconv.Itoa(w.Number) }

// fixAskLock is PR work id's lock of the asks of its fix row: an AskFix of
// the work holds it for its whole run, so two asks of one work take turns.
// It is a lock of its own, never talkLock's: a task's id and a PR work's id
// are numbers of two registries, and the one of the first must not hold the
// asks of the other.
func (r *Runtime) fixAskLock(id int64) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.fixAsks[id]
	if !ok {
		if r.fixAsks == nil {
			r.fixAsks = map[int64]*sync.Mutex{}
		}
		m = &sync.Mutex{}
		r.fixAsks[id] = m
	}
	return m
}

// askFixMay asks whether role may work on PR work w now, as the fixer of
// the work does before it starts (fixerMay's two reads, but in the words of
// an ask): an earlier Codex refusal of the work's sessions (fixerClear) and
// the engine's check (GuardFixers: the one every step of the work's fixer
// asks, which says whether role's kind is off the PR, whatever role it is).
// nil when it may, a *WaitError while that cannot be read (nothing starts),
// and any other error when role's kind is off the work, naming the work by
// its key.
func (r *Runtime) askFixMay(ctx context.Context, w registry.PRWork, role config.Role) error {
	var wait *WaitError
	err := r.fixerClear(ctx, w.ID, role) // refused.go: an earlier Codex session of the work refused
	if err == nil {
		r.guardMu.Lock()
		g := r.fixerGuard
		r.guardMu.Unlock()
		if g == nil {
			return nil
		}
		err = g(ctx, w.ID, role)
	}
	if err == nil || errors.As(err, &wait) {
		return err
	}
	return fmt.Errorf("ask %s of %s: %w", role.Name, fixWorkName(w), err)
}

// AskFix asks role for one turn on PR work w's fix row, in a pane whose
// working directory is dir (the fix copy) and whose env has env added to the
// pane's own when AskFix starts it (the walker's browser and the factory's
// shims first on its PATH; env's keys are all of it, as the fixer's env
// belongs to the fixer alone). The work's fix row must be there (the copies'
// claim makes it): none is store.ErrNotFound, and AskFix makes none. The
// engine's check comes first (askFixMay), then, before a pane is made, the
// holds of a start (mayStart: the drain, the engine's holds, a pause of the
// role's kind, critical memory, a logged-out CLI), as the fixer's own start
// has them. The role starts in a fresh session (no conversation of it is
// resumed) in the work's workspace of the factory's herdr session
// (FixerLabel): when dir is the checkout the fixer works in, that is the
// fixer's own workspace, which the role joins with a pane of its own and the
// fixer's session stays as it is; else EnsureWorkspace moves the row as it
// does for the fixer (a fixer at work is agents.ErrBusy, nothing changed). A
// work with no workspace yet gets one, labeled for it. The role gets prompt
// as its first, once (firstPromptDue): a live session whose prompt went out
// gets nothing. It returns the pane. Asks take turns (talkMu with the
// liaisons' starts, and the work's fixAskLock), and the role's turn is an
// event of the fix work's like the fixer's (Event.Work), which the fix lane
// reads for a dialog or a refusal alone. EndAskFix parks the session after, which waits
// for every run of the row, the fixer's too (agents.ErrBusy): a caller asks
// between the fixer's turns.
func (r *Runtime) AskFix(ctx context.Context, w registry.PRWork, role config.Role, prompt, dir string, env map[string]string) (string, error) {
	key := fixWorkName(w)
	r.talkMu.Lock()
	defer r.talkMu.Unlock()
	fl := r.fixAskLock(w.ID)
	fl.Lock()
	defer fl.Unlock()
	if err := r.askFixMay(ctx, w, role); err != nil {
		return "", err
	}
	pr, err := fixRowIn(ctx, r.st, w.ID)
	if err != nil {
		return "", fmt.Errorf("ask %s of %s: %w", role.Name, key, err)
	}
	s, live, err := r.liveLiaison(ctx, pr, role.Name)
	if err != nil {
		return "", fmt.Errorf("ask %s of %s: %w", role.Name, key, err)
	}
	if !live {
		if _, err := r.mayStart(ctx, role); err != nil {
			return "", err
		}
		paneEnv := make(map[string]string, len(env))
		maps.Copy(paneEnv, env)
		ws, err := r.mgr.EnsureWorkspace(ctx, pr, dir, paneEnv, FixerLabel(key), []config.Role{role})
		if err != nil {
			return "", fmt.Errorf("ask %s of %s: %w", role.Name, key, err)
		}
		if err := r.mgr.StartAgent(ctx, pr, role, ws.Panes[agents.Role(role.Name)], ""); err != nil {
			return "", fmt.Errorf("ask %s of %s: %w", role.Name, key, err)
		}
		if s, err = r.st.LiveSessionByPRRole(ctx, pr.ID, role.Name); err != nil {
			return "", fmt.Errorf("ask %s of %s: %w", role.Name, key, err)
		}
	}
	pane := store.Deref(s.HerdrPaneID)
	due, err := r.firstPromptDue(ctx, pr, s)
	if err != nil || !due {
		return pane, err
	}
	if id, err := r.mgr.Prompt(ctx, pr, agents.Role(role.Name), store.RunInitial, prompt); err != nil {
		r.refusedSend(ctx, id, err) // refused.go
		return pane, fmt.Errorf("ask %s of %s: its prompt: %w", role.Name, key, err)
	}
	return pane, nil
}

// EndAskFix parks the session of role that AskFix started for PR work w:
// no fix row, or no live session of the role on it, is nothing to park. The
// fixer's own session on the row is left as it is. While you are in the
// pane it parks nothing and says so (an error wrapping agents.ErrHumanActive),
// as EndAsk does: the session stays live, and its caller parks it once you
// left, so no later AskFix of the role meets a live session whose prompt
// went out (AskFix sends a session's first prompt once) and sends it
// nothing. While the fixer's turn runs on the row it parks nothing either,
// and names the fixer's role (a *RowBusyError, agents.ErrBusy: parkAsk).
func (r *Runtime) EndAskFix(ctx context.Context, w registry.PRWork, role string) error {
	pr, err := fixRowIn(ctx, r.st, w.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, role)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.parkAsk(ctx, pr, s, role, fixWorkName(w))
}

// AskWalk is AskFix for the staging walker of your own PR that no task
// carries (the factory's staging QA, staging_qa_own.go): the work's fix row
// is made first when the work has none yet (a PR whose fix never claimed a
// checkout), as the copies' claim makes it (owner factory-fix/fix, number
// the work's id, URL the PR's page, head the PR's head, base its base), so the walker's
// session hangs on the work's row as the retake's walker does, never on a
// row of its own. A row that is there is kept as it is: its head is the
// claim's, and the walk changes nothing of it.
func (r *Runtime) AskWalk(ctx context.Context, w registry.PRWork, head string, role config.Role, prompt, dir string,
	env map[string]string) (string, error) {
	if _, err := fixRowIn(ctx, r.st, w.ID); errors.Is(err, store.ErrNotFound) {
		repo, err := r.st.UpsertRepo(ctx, store.Repo{NodeID: FixRowOwner, Owner: FixRowOwner, Name: FixRowName,
			WatchOwner: FixRowOwner, Mode: store.RepoModePerPR})
		if err != nil {
			return "", fmt.Errorf("ask %s of %s: the fix row: %w", role.Name, fixWorkName(w), err)
		}
		title := fixWorkName(w)
		var base *string // the PR's base branch, as the claim's row has it; nil: magnum's registry does not say
		if r.d.PRBase != nil {
			if b, _ := r.d.PRBase(ctx, w.Repo, w.Number); b != "" {
				base = &b
			}
		}
		if _, err := r.st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: FixNode(w.ID), Number: int(w.ID),
			URL: "https://github.com/" + w.Repo + "/pull/" + strconv.Itoa(w.Number), HeadSHA: head, Title: &title, BaseRef: base,
			GHState: store.GHOpen, InitialState: store.PRClaiming, Identity: ownerIdentity}); err != nil {
			return "", fmt.Errorf("ask %s of %s: the fix row: %w", role.Name, fixWorkName(w), err)
		}
	} else if err != nil {
		return "", fmt.Errorf("ask %s of %s: %w", role.Name, fixWorkName(w), err)
	}
	return r.AskFix(ctx, w, role, prompt, dir, env)
}

// AskFixAgain sends text to the live session of role on PR work w's fix row
// (one AskFix started), as AskAgain does on a task's liaison row: the
// staging walker's one nudge after a verdict the factory refused. No row,
// or no live session of role, is an error, and nothing is sent.
func (r *Runtime) AskFixAgain(ctx context.Context, w registry.PRWork, role config.Role, text string) error {
	r.talkMu.Lock()
	defer r.talkMu.Unlock()
	fl := r.fixAskLock(w.ID)
	fl.Lock()
	defer fl.Unlock()
	if err := r.askFixMay(ctx, w, role); err != nil {
		return err
	}
	pr, err := fixRowIn(ctx, r.st, w.ID)
	if err != nil {
		return fmt.Errorf("ask %s of %s again: %w", role.Name, fixWorkName(w), err)
	}
	if _, live, err := r.liveLiaison(ctx, pr, role.Name); err != nil || !live {
		return cmp.Or(err, fmt.Errorf("ask %s of %s again: it has no live session", role.Name, fixWorkName(w)))
	}
	if id, err := r.mgr.Prompt(ctx, pr, agents.Role(role.Name), store.RunNudge, text); err != nil {
		r.refusedSend(ctx, id, err) // refused.go
		return fmt.Errorf("ask %s of %s again: %w", role.Name, fixWorkName(w), err)
	}
	return nil
}

package factory

// The fixer's session and the project config of its checkout, when the
// factory moves the checkout under it (DECISIONS "The factory parks a fixer
// that reloads the project config before its checkout moves"). Claude Code
// reloads .claude/, .mcp.json and the instruction files while it runs, and a
// push to the PR may bring its own, hooks among them. So a move (MoveFix:
// a carry's merge, the daemon's merge of the parent) parks such a session
// before HEAD moves, and a push of project config that conflicts with the
// held commits is not given to the fixer to merge in that session. A
// session's start decides with the head it starts on (agents, the kind's
// project_untrust), so the resumed one takes nothing of the PR's.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// parkReloading parks PR work w's live sessions that reload the project
// config of checkout sl (CopiesAtWork.ParkReloading) before it moves to
// head. One that cannot be parked now holds the move, a wait as any pane's
// in the checkout (ErrPaneInCopy).
func (c *copySet) parkReloading(ctx context.Context, w registry.PRWork, sl store.Slot, head string) error {
	roles, err := c.atWork.ParkReloading(ctx, w.ID)
	if len(roles) > 0 {
		c.event(ctx, sl.Name, "info", "factory.fix_project_parked", fmt.Sprintf("%s of %s parked before %s moves to %s: it reloads the "+
			"checkout's project config while it runs, so its next turn resumes it on that head", strings.Join(roles, ", "), workKey(w), sl.Name,
			textx.ShortSHA(head)))
	}
	switch {
	case errors.Is(err, agents.ErrBusy):
		return fmt.Errorf("%w: its fixer reloads the checkout's project config while it runs and could not be parked yet (%s)", ErrPaneInCopy,
			textx.Clip(textx.FirstLine(err.Error()), 200))
	case err != nil:
		return fmt.Errorf("park the fixer before the checkout moves: %w", err)
	}
	return nil
}

// carryBringsConfig says why carry c's new head is not the fixer's to merge
// ("" when it is): the head changes project config that a live session of
// the work reloads (Runtime.FixReloads), so the fixer's own merge would
// bring it under that session. What cannot be read counts as a change.
func (e *Engine) carryBringsConfig(ctx context.Context, git MergeGit, in carryIn, c localCarry) string {
	kinds, err := e.d.Runtime.FixReloads(ctx, in.w.ID)
	if err == nil && len(kinds) == 0 {
		return ""
	}
	var names []string
	if err == nil {
		err = git.Isolated(ctx, in.dir, func(iso string) error {
			var err error
			names, err = git.ChangedNames(ctx, iso, c.Base, c.To)
			return err
		})
	}
	what := "changes the project config its fixer's session reloads while it runs"
	switch {
	case err != nil:
		what = "may change the project config its fixer's session reloads (" + textx.Clip(textx.FirstLine(err.Error()), 120) + ")"
	case !slices.ContainsFunc(kinds, func(kind string) bool { return projectChanged(ctx, kind, in.dir, names) }):
		return ""
	}
	return fmt.Sprintf("fix: the PR's new head %s, someone else's push, %s, and the factory cannot merge it into the fixer's held commits by "+
		"itself, so nobody merges it under that session and the factory pushes nothing", textx.ShortSHA(c.To), what)
}

// projectChanged reports whether names, the files a commit changes, may
// change the project config kind loads from the checkout at dir: one of its
// paths, or a file its links and imports there lead to.
func projectChanged(ctx context.Context, kind, dir string, names []string) bool {
	if len(agents.ProjectPaths(kind)) == 0 || agents.ProjectTouched(kind, names) {
		return true
	}
	targets, partial := agents.ProjectLinks(ctx, kind, dir)
	return partial || slices.ContainsFunc(names, func(f string) bool {
		return slices.ContainsFunc(targets, func(t string) bool { return agents.UnderTarget(f, t) || agents.UnderTarget(t, f) })
	})
}

// mergeMoveWaits reports whether err, the end of the step of PR work w's
// merge of the parent, is a move of the checkout that something holds
// (claimWaitWhat) once the merge went out (parentPushing): the loop waits,
// said once, and claims its checkout again after claimBackoff, at the merge
// GitHub has, from which the step goes on as after a restart (parentLook).
// So does a held move to a kept merge or back from one (keptMoveError).
func (e *Engine) mergeMoveWaits(ctx context.Context, w registry.PRWork, err error) bool {
	if err == nil {
		return false
	}
	what, to := claimWaitWhat(err), "magnum's merge of the parent"
	if _, kept := errors.AsType[keptMoveError](err); kept { // fix_late.go: the step runs again after the claim
		to = "the merge an earlier turn left"
	} else if rec, ok := e.cycleParent(w); !ok || rec.State != parentPushing {
		return false
	}
	if what == "" {
		return false
	}
	held := heldError{who: waitCopy, what: what}
	e.claimMu.Lock()
	delete(e.fixHeld, w.ID)
	e.fixWaits[w.ID] = &claimWait{what: what, tries: 1, next: e.now().Add(claimBackoff(1)), err: held}
	e.claimMu.Unlock()
	e.fixNote(ctx, w, "claim: "+held.Error(), "the move of the checkout to "+to+" waits: "+what)
	return true
}

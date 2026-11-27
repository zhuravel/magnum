package factory

// The code a task's branch holds of other tasks (the review of 6d20cee2,
// P2): a task stacked on another merges its head, and an unstack, a new
// stack or the stack's end never takes that code out of the branch. So the
// factory keeps one record of every task whose head the branch merged,
// held.json in the task's folder, written when the merge is made (the
// factory's own merge, a head that holds the stack's base, an unstack that
// finds the branch holding it) and never removed. A Codex mark of any task
// in it reaches the task holding its code: at each tick before the tasks
// are read (markStacked) and at the task's own pass (heldMark), as a stack's
// does. Whether the branch holds a head is read from its tip in the main
// clone (refs/heads/<branch>, which the copies share), never from the head
// the registry recorded, which the coding stage writes only when it passes;
// one the factory cannot tell is kept as held (Sure false), since the
// account is at stake.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// heldFile is held.json in a task's folder: the tasks whose code its branch
// holds (heldCode), never removed.
const heldFile = "held.json"

// heldCode is a task whose head a branch merged: its id and key, the head,
// whether the factory saw the branch hold it (Sure; false: it could not
// tell, and keeps the link), and when.
type heldCode struct {
	On   int64     `json:"on"`
	Key  string    `json:"key"`
	Head string    `json:"head"`
	Sure bool      `json:"sure"`
	At   time.Time `json:"at"`
}

// readHeld reads held.json in dir: none when there is none, or it does not
// parse.
func readHeld(dir string) []heldCode {
	var held []heldCode
	b, err := os.ReadFile(filepath.Join(dir, heldFile))
	if err != nil || json.Unmarshal(b, &held) != nil {
		return nil
	}
	return held
}

// noteHeld adds h to task id's held.json, unless it holds that task's head
// already (an unsure entry is made sure); nothing is ever taken out.
func (e *Engine) noteHeld(id int64, h heldCode) error {
	dir := e.d.Layout.FactoryTaskDir(id)
	held := readHeld(dir)
	if i := slices.IndexFunc(held, func(x heldCode) bool { return x.On == h.On && x.Head == h.Head }); i >= 0 {
		if held[i].Sure || !h.Sure {
			return nil
		}
		held[i].Sure = true
	} else {
		h.At = e.now()
		held = append(held, h)
	}
	return writeJSON(filepath.Join(dir, heldFile), held)
}

// noteStackMerge notes in held.json, sure, the head of the task below a
// stack (rw.Stack) that task t's head holds once its coding stage checked
// the merge that rework record rw asked for (mergeProblem): a writer's
// merge of an older head stays known after the stack's base moved on.
func (e *Engine) noteStackMerge(ctx context.Context, t registry.Task, rw reworkRecord) error {
	key := ""
	if a, err := e.reg.TaskByID(ctx, rw.Stack); err == nil {
		key = TaskKey(a)
	}
	return e.noteHeld(t.ID, heldCode{On: rw.Stack, Key: key, Head: rw.BaseSHA, Sure: true})
}

// branchHolds reports whether task t's branch holds commit sha: its tip in
// the main clone of its repository (refs/heads/<branch>, which the copies
// share), never the head the registry recorded; err when that cannot be
// told (no branch, no main clone, a read git cannot make).
func (e *Engine) branchHolds(ctx context.Context, t registry.Task, sha string) (bool, error) {
	repo, ok := e.cfg.FactoryRepo(t.Repo)
	switch {
	case sha == "":
		return false, nil
	case !ok || repo.MainClone == "" || e.d.Git == nil:
		return false, errors.New("this factory has no main clone of " + t.Repo + " to read")
	case t.Branch == "":
		return false, errors.New(TaskKey(t) + " has no branch")
	}
	return e.d.Git.IsAncestor(ctx, repo.MainClone, sha, "refs/heads/"+t.Branch)
}

// codeHeldWhy is why task b holds code of task a, marked never for Codex, by
// its held.json entry h.
func codeHeldWhy(b, a registry.Task, h heldCode) string {
	if !h.Sure {
		return fmt.Sprintf("%s's branch may hold %s's head %s (the factory could not tell), and %s is marked never for Codex: %s is "+
			"marked as if it held it", TaskKey(b), TaskKey(a), short(h.Head), TaskKey(a), TaskKey(b))
	}
	return fmt.Sprintf("%s's branch merged %s's head %s, and %s is marked never for Codex: %s holds its code", TaskKey(b), TaskKey(a),
		short(h.Head), TaskKey(a), TaskKey(b))
}

// holdsWhy is why task b holds the code of task a, which is marked never
// for Codex: stacked on it (stack.json, ended or not), or its branch merged
// a head of a's (held.json); "" for neither.
func (e *Engine) holdsWhy(b, a registry.Task) string {
	dir := e.d.Layout.FactoryTaskDir(b.ID)
	if rec, ok := readStack(dir); ok && rec.On == a.ID {
		return stackedWhy(b, a)
	}
	for _, h := range readHeld(dir) {
		if h.On == a.ID {
			return codeHeldWhy(b, a, h)
		}
	}
	return ""
}

// stackedWhy is why task b, stacked on task a, which is marked never for
// Codex, is marked too.
func stackedWhy(b, a registry.Task) string {
	return fmt.Sprintf("%s is stacked on %s, which is marked never for Codex: %s holds its code", TaskKey(b), TaskKey(a), TaskKey(b))
}

// markHolders marks at once, through inheritMark, every task not marked
// that holds the code of task a, which markCodexNever just marked (holdsWhy:
// stacked on it, or its branch merged a head of a's), in any state: their
// local rounds in flight with a Codex role are cancelled and their agents
// stages' runs dropped in the same call, so none runs on with Codex until
// the next tick's markStacked (up to a poll later, when a is marked in its
// own pass after theirs). A read that fails is left to that tick.
func (e *Engine) markHolders(ctx context.Context, a registry.Task) {
	tasks, err := e.reg.Tasks(ctx)
	if err != nil {
		e.log.Warn("codex flag: read the tasks that hold a marked task's code; the next tick marks them", "task", a.ID, "err", err)
		return
	}
	a.CodexNever = true
	for _, b := range tasks {
		if b.CodexNever || b.ID == a.ID {
			continue
		}
		if why := e.holdsWhy(b, a); why != "" {
			if err := e.inheritMark(ctx, b, why); err != nil {
				e.log.Warn("codex flag: mark a task that holds a marked task's code; the next tick tries again", "task", b.ID, "err", err)
			}
		}
	}
}

// heldMark marks task t never for Codex when a task whose code its branch
// holds (held.json) is marked (inheritMark), at t's pass before its stage
// runs: a mark since the tick's codexPass reaches it there, stacked or not;
// marked reports whether it marked t now, which ends the pass (stackPass).
func (e *Engine) heldMark(ctx context.Context, t registry.Task) (marked bool, err error) {
	if t.CodexNever {
		return false, nil
	}
	for _, h := range readHeld(e.d.Layout.FactoryTaskDir(t.ID)) {
		a, err := e.reg.TaskByID(ctx, h.On)
		switch {
		case errors.Is(err, registry.ErrNotFound):
			continue
		case err != nil:
			return false, err
		case a.CodexNever:
			return true, e.inheritMark(ctx, t, codeHeldWhy(t, a, h))
		}
	}
	return false, nil
}

package factory

// The code a task's branch holds of other tasks (the review of 6d20cee2,
// P2): a task stacked on another takes its code (a merge of its head, or a
// branch started from it), and an unstack, a new stack or the stack's end
// never takes that code out of the branch. While stack.json names the task
// below, a Codex mark of it reaches the stacked task through stack.json.
// When a stack goes (an unstack, or a new stack in place of an ended one),
// held.json in the task's folder keeps the link, written then by one
// conservative rule (stackLinks; the review of aa46aa02, the fourth way
// found for a reading of the branch's state to lose a link): when the task
// took code of the task below (stackTook: a merge of its head was ever
// asked, its branch started from one, or the task below moved under it),
// every head the stack named is a link, sure when the branch's tip in the
// main clone holds it and not sure otherwise. A link of either kind marks
// the task with the task below. A link too many costs the task its Codex
// roles, which run as their Claude fallback; a link lost would let Codex
// read what it refused, on the operator's account. held.json is never
// removed. A Codex mark of a task in it reaches the task that holds its
// code in the call that marks it (markHolders), at each tick before the
// tasks are read (markStacked) and at the task's own pass (heldMark), as a
// stack's does.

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
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/textx"
)

// heldFile is held.json in a task's folder: the tasks whose code its branch
// holds (heldCode), never removed.
const heldFile = "held.json"

// heldCode is a link to a head of a task whose code a branch took: its id
// and key, the head, whether the branch's tip held it when the link was
// written (Sure; false: it did not, or the factory could not read it, and
// the link marks the task all the same), and when.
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

// stackTook reports whether the task whose folder is dir took code of the
// task below its stack rec, read from the folder alone (the screen asks it
// too, and runs no git): a merge of the task below's head was ever asked of
// it (a merge record that names the stack, rework.json or one set aside:
// the factory's own merge or a writer's turn), its head was seen holding a
// base (Merged), its branch started from a base the stack named
// (base.json), or the stack named more than one base (the task below moved
// under it). heads are every head of the task below the stack named (named,
// and the merge records'), oldest first.
func stackTook(dir string, rec stackRecord) (heads []string, took bool) {
	heads = rec.named()
	took = rec.Merged != "" || len(heads) > 1
	for _, rw := range stackReworks(dir, rec.On) {
		took = true
		if rw.BaseSHA != "" && !slices.Contains(heads, rw.BaseSHA) {
			heads = append(heads, rw.BaseSHA)
		}
	}
	var start baseRecord
	if b, err := os.ReadFile(filepath.Join(dir, baseFile)); err == nil && json.Unmarshal(b, &start) == nil && start.Base != "" &&
		slices.Contains(heads, start.Base) {
		took = true
	}
	return heads, took
}

// stackReworks are the merge records in dir (rework.json, and those set
// aside as rework-<k>.json) that name the stack on task on: each a merge of
// its head asked of the task, the factory's own or its writer's.
func stackReworks(dir string, on int64) []reworkRecord {
	names, _ := filepath.Glob(filepath.Join(dir, "rework*.json"))
	var out []reworkRecord
	for _, name := range names {
		var rw reworkRecord
		if b, err := os.ReadFile(name); err == nil && json.Unmarshal(b, &rw) == nil && rw.Stack == on {
			out = append(out, rw)
		}
	}
	return out
}

// stackLinks are the links to the task below that task b's stack rec
// leaves in held.json as it goes (an unstack, or a new stack in place of an
// ended one), by the file's one conservative rule: when b took code of the
// task below (stackTook), when its branch holds a head the stack named, or
// when the factory cannot read its branch, every head the stack named is a
// link, Sure when b's branch tip holds it (branchHolds) and not sure
// otherwise; none when b took nothing.
func (e *Engine) stackLinks(ctx context.Context, b registry.Task, rec stackRecord) []heldCode {
	heads, took := stackTook(e.d.Layout.FactoryTaskDir(b.ID), rec)
	links := make([]heldCode, 0, len(heads))
	for _, sha := range heads {
		has, err := e.branchHolds(ctx, b, sha)
		if err != nil {
			e.log.Info("a stack's links: the branch cannot be read, so the head is a link", "task", b.ID, "head", short(sha), "err", err)
		}
		took = took || has || err != nil
		links = append(links, heldCode{On: rec.On, Key: rec.Key, Head: sha, Sure: has})
	}
	if !took {
		return nil
	}
	return links
}

// linkWords say what links to the task below (key) task b keeps: "it
// keeps a link to PR-1's heads abc1234abc12 and def5678def56: if PR-1 is
// ever marked never for Codex, PR-2 is marked too".
func linkWords(b registry.Task, key string, heads []string) string {
	shorts := make([]string, 0, len(heads))
	for _, sha := range heads {
		shorts = append(shorts, short(sha))
	}
	return fmt.Sprintf("it keeps a link to %s's %s %s: if %s is ever marked never for Codex, %s is marked too", key,
		textx.Plural(len(heads), "head", "heads"), andList(shorts), key, TaskKey(b))
}

// branchHolds reports whether task t's branch holds commit sha: its tip in
// the main clone of its repository (refs/heads/<branch>, which the copies
// share), never the head the registry recorded; a branch the main clone
// does not have (none yet) holds nothing; err when that cannot be told (no
// main clone, a read git cannot make).
func (e *Engine) branchHolds(ctx context.Context, t registry.Task, sha string) (bool, error) {
	repo, ok := e.cfg.FactoryRepo(t.Repo)
	switch {
	case sha == "":
		return false, nil
	case !ok || repo.MainClone == "" || e.d.Git == nil:
		return false, errors.New("this factory has no main clone of " + t.Repo + " to read")
	case t.Branch == "":
		return false, nil
	}
	tip, err := e.d.Git.RevParse(ctx, repo.MainClone, "refs/heads/"+t.Branch)
	switch {
	case errors.Is(err, gitx.ErrNoSuchRef):
		return false, nil
	case err != nil:
		return false, err
	}
	return e.d.Git.IsAncestor(ctx, repo.MainClone, sha, tip)
}

// codeHeldWhy is why task b holds code of task a, marked never for Codex, by
// its held.json entry h.
func codeHeldWhy(b, a registry.Task, h heldCode) string {
	if !h.Sure {
		return fmt.Sprintf("%s's branch may hold %s's head %s (its stack took %s's code, and its tip was not seen holding that head), "+
			"and %s is marked never for Codex: %s is marked as if it held it", TaskKey(b), TaskKey(a), short(h.Head), TaskKey(a),
			TaskKey(a), TaskKey(b))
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

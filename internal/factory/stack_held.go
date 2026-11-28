package factory

// The code a task's branch holds of other tasks (the reviews of 6d20cee2
// to bf7ba5ae): a task stacked on another takes its code (a merge of its
// head, a branch started from it, a merge its writer or you make), and an
// unstack, a new stack or the stack's end never takes that code out of the
// branch. Five reviews found five ways for a link decided at the unstack,
// from signs of what the task did, to be lost. So nothing decides it any
// more: stacked once on a task, a task is linked to it for good. held.json
// in the task's folder gets an entry for the head of the task below when
// the stack request is taken (before any merge, turn or change of the
// copy), and one for each new head the stack names after (stackMoved);
// an entry is not sure until the branch's tip is seen holding its head,
// then sure, and both kinds mark the task with the task below. Nothing
// removes an entry: not an unstack, not a new stack, not a restart. A
// held.json that cannot be read is never written over, and one that is
// gone or lacks a stack is read back from the factory registry's stack
// requests (stackHistory): a task is then marked with every task it was
// ever stacked on, and an alert says so. A link too many costs the task
// its Codex roles, which run as their Claude fallback, and only once the
// task below is marked never for Codex; a link lost would let Codex read
// what it refused, on the operator's account. A Codex mark of a task
// reaches every task linked to it in the call that marks it (markHolders),
// at each tick before the tasks are read (markStacked) and at the task's
// own pass (heldMark), as a stack's does.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/textx"
)

// heldFile is held.json in a task's folder: the links to the tasks it was
// stacked on (heldCode), never removed.
const heldFile = "held.json"

// heldCode is a link to a head of a task the branch was stacked on: its id
// and key, the head ("" for a link read back from the stack requests, its
// head unknown), whether the branch's tip was seen holding it (Sure; both
// kinds mark the task all the same), and when it was written.
type heldCode struct {
	On   int64     `json:"on"`
	Key  string    `json:"key"`
	Head string    `json:"head"`
	Sure bool      `json:"sure"`
	At   time.Time `json:"at"`
}

// readHeld reads held.json in dir: none (no error) when there is none; an
// error when it cannot be read or does not parse, which no caller turns
// into an empty list a write would then put in its place.
func readHeld(dir string) ([]heldCode, error) {
	b, err := os.ReadFile(filepath.Join(dir, heldFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var held []heldCode
	if err := json.Unmarshal(b, &held); err != nil {
		return nil, fmt.Errorf("%s does not parse: %w", heldFile, err)
	}
	return held, nil
}

// noteHeld adds h to task id's held.json, unless it holds that task's head
// already (an entry not sure is made sure by a sure h); nothing is ever
// taken out, and a held.json that cannot be read is left as it is (err).
func (e *Engine) noteHeld(id int64, h heldCode) error {
	dir := e.d.Layout.FactoryTaskDir(id)
	held, err := readHeld(dir)
	if err != nil {
		return fmt.Errorf("%s of task %d is left as it is: %w", heldFile, id, err)
	}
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

// stackHistory is every task each task was ever stacked on, by task, oldest
// first, from the factory registry's stack requests the daemon took (kind
// stack, done, not an unstack). It is the source a held.json that is gone
// or cannot be read falls back on: every stack is such a request (the
// screen's s and `magnum factory stack` both send one), the registry
// prunes none of them (only the screen's focus and preview requests) and
// forgets none of their payloads (only the words' kinds), and each names
// both tasks by id; the stack events and your inputs name the tasks by key
// alone, and an input that fails to record is only logged.
func (e *Engine) stackHistory(ctx context.Context) (map[int64][]int64, error) {
	qs, err := e.reg.DoneRequests(ctx, ReqStack)
	if err != nil {
		return nil, err
	}
	hist := map[int64][]int64{}
	for _, q := range qs {
		var p StackPayload
		if json.Unmarshal(q.Payload, &p) != nil || p.Off || p.On <= 0 || slices.Contains(hist[p.TaskID], p.On) {
			continue
		}
		hist[p.TaskID] = append(hist[p.TaskID], p.On)
	}
	return hist, nil
}

// heldLinks are task t's links (held.json), and, for each task the stack
// history hist says t was stacked on and held.json does not name (it is
// gone, it lacks that stack, or it cannot be read), a link of unknown head
// read back from it; bad says what is wrong with held.json then ("" when
// nothing is), in words.
func (e *Engine) heldLinks(t registry.Task, hist map[int64][]int64) (links []heldCode, bad string) {
	links, err := readHeld(e.d.Layout.FactoryTaskDir(t.ID))
	if err != nil {
		bad = "cannot be read (" + textx.Clip(err.Error(), 160) + "), and the factory leaves it as it is"
	}
	var lost []int64
	for _, on := range hist[t.ID] {
		if !slices.ContainsFunc(links, func(h heldCode) bool { return h.On == on }) {
			lost = append(lost, on)
			links = append(links, heldCode{On: on})
		}
	}
	if len(lost) > 0 && bad == "" {
		bad = "lacks its link to " + textx.Plural(len(lost), "a task", "tasks") + " it was stacked on"
	}
	return links, bad
}

// heldAlertWords are the words of the alert that a task's held.json cannot
// be read or lacks a stack (sayHeldBad): the alert stands while that holds.
const heldAlertWords = "the factory marks it with every task it was ever stacked on, as its stack requests name them"

// sayHeldBad raises, once for each new state, the alert that task t's
// held.json is not what its stacks wrote (bad, heldLinks), naming the tasks
// t was stacked on (hist).
func (e *Engine) sayHeldBad(ctx context.Context, t registry.Task, bad string, hist map[int64][]int64) {
	if e.heldAlerts == nil {
		e.heldAlerts = map[int64]string{}
	}
	if bad == "" {
		delete(e.heldAlerts, t.ID)
		return
	}
	if e.heldAlerts[t.ID] == bad {
		return
	}
	e.heldAlerts[t.ID] = bad
	var keys []string
	for _, on := range hist[t.ID] {
		key := fmt.Sprintf("task %d", on)
		if a, err := e.reg.TaskByID(ctx, on); err == nil {
			key = TaskKey(a)
		}
		keys = append(keys, key)
	}
	e.log.Warn("held.json of a stacked task", "task", t.ID, "bad", bad)
	e.alert(ctx, t.ID, fmt.Sprintf("%s: its %s %s: %s (%s); a Codex mark of any of them marks %s", TaskKey(t), heldFile, bad,
		heldAlertWords, cmp.Or(andList(keys), "none"), TaskKey(t)))
}

// heldAlert reports whether an alert's text is sayHeldBad's.
func heldAlert(text string) bool { return strings.Contains(text, heldAlertWords) }

// heldStillBad reports whether task t's held.json is still not what its
// stacks wrote, by the stack history the tick read: sayHeldBad's alert
// stands while it is.
func (e *Engine) heldStillBad(t registry.Task) bool {
	_, bad := e.heldLinks(t, e.stackHist)
	return bad != ""
}

// linkWords say the links task b keeps to the task below (key), its heads
// heads: "PR-2 keeps its link to PR-1's heads abc1234abc12 and
// def5678def56: if PR-1 is ever marked never for Codex, PR-2 is marked
// too".
func linkWords(b registry.Task, key string, heads []string) string {
	shorts := make([]string, 0, len(heads))
	for _, sha := range heads {
		shorts = append(shorts, short(sha))
	}
	return fmt.Sprintf("%s keeps its link to %s's %s %s: if %s is ever marked never for Codex, %s is marked too", TaskKey(b), key,
		textx.Plural(len(heads), "head", "heads"), andList(shorts), key, TaskKey(b))
}

// linkHeads are the known heads of the links that name task on, oldest
// first and each once (heads), those of them the branch's tip was seen
// holding (sure), and whether a link of unknown head, read back from the
// stack requests, names it (unknown).
func linkHeads(links []heldCode, on int64) (heads, sure []string, unknown bool) {
	for _, h := range links {
		switch {
		case h.On != on:
		case h.Head == "":
			unknown = true
		case !slices.Contains(heads, h.Head):
			heads = append(heads, h.Head)
			if h.Sure {
				sure = append(sure, h.Head)
			}
		case h.Sure && !slices.Contains(sure, h.Head):
			sure = append(sure, h.Head)
		}
	}
	return heads, sure, unknown
}

// keptWords say the link task b keeps to the task below (key) as its stack
// goes: its heads (linkWords), or, with none known, the link all the same
// and why (bad: what is wrong with its held.json); "" for no link.
func keptWords(b registry.Task, key string, heads []string, bad string) string {
	switch {
	case len(heads) > 0:
		return linkWords(b, key, heads)
	case bad != "":
		return fmt.Sprintf("%s keeps its link to %s (its %s %s): if %s is ever marked never for Codex, %s is marked too", TaskKey(b), key,
			heldFile, bad, key, TaskKey(b))
	}
	return ""
}

// branchHolds reports whether task t's branch holds commit sha: its tip in
// the main clone of its repository (refs/heads/<branch>, which the copies
// share), never the head the registry recorded; a branch the main clone
// does not have (none yet) holds nothing; err when that cannot be told (no
// main clone, a read git cannot make). It only makes a link sure: every
// link marks the task.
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
// its link h.
func codeHeldWhy(b, a registry.Task, h heldCode) string {
	kb, ka := TaskKey(b), TaskKey(a)
	switch {
	case h.Head == "":
		return fmt.Sprintf("%s was stacked on %s (its stack requests say so, its %s does not), and %s is marked never for Codex: %s is "+
			"marked as if it held its code", kb, ka, heldFile, ka, kb)
	case !h.Sure:
		return fmt.Sprintf("%s was stacked on %s (its link to %s's head %s), and %s is marked never for Codex: %s is marked as if it held "+
			"its code", kb, ka, ka, short(h.Head), ka, kb)
	}
	return fmt.Sprintf("%s's branch holds %s's head %s, and %s is marked never for Codex: %s holds its code", kb, ka, short(h.Head), ka, kb)
}

// holdsWhy is why task b holds the code of task a, which is marked never
// for Codex: stacked on it (stack.json, ended or not), or linked to it
// (heldLinks, by the stack history hist); "" for neither.
func (e *Engine) holdsWhy(b, a registry.Task, hist map[int64][]int64) string {
	if rec, ok := readStack(e.d.Layout.FactoryTaskDir(b.ID)); ok && rec.On == a.ID {
		return stackedWhy(b, a)
	}
	links, _ := e.heldLinks(b, hist)
	if i := slices.IndexFunc(links, func(h heldCode) bool { return h.On == a.ID }); i >= 0 {
		return codeHeldWhy(b, a, links[i])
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
// stacked on it, or linked to it, by the stack history read now), in any
// state: their local rounds in flight with a Codex role are cancelled and
// their agents stages' runs dropped in the same call, so none runs on with
// Codex until the next tick's markStacked (up to a poll later, when a is
// marked in its own pass after theirs). A read that fails is left to that
// tick.
func (e *Engine) markHolders(ctx context.Context, a registry.Task) {
	tasks, err := e.reg.Tasks(ctx)
	if err != nil {
		e.log.Warn("codex flag: read the tasks that hold a marked task's code; the next tick marks them", "task", a.ID, "err", err)
		return
	}
	hist, err := e.stackHistory(ctx)
	if err != nil {
		e.log.Warn("codex flag: read the stack requests; the next tick reads them again", "task", a.ID, "err", err)
		hist = e.stackHist
	}
	a.CodexNever = true
	for _, b := range tasks {
		if b.CodexNever || b.ID == a.ID {
			continue
		}
		if why := e.holdsWhy(b, a, hist); why != "" {
			if err := e.inheritMark(ctx, b, why); err != nil {
				e.log.Warn("codex flag: mark a task that holds a marked task's code; the next tick tries again", "task", b.ID, "err", err)
			}
		}
	}
}

// heldMark marks task t never for Codex when a task it is linked to
// (heldLinks, by the stack history the tick read) is marked (inheritMark),
// at t's pass before its stage runs: a mark since the tick's codexPass
// reaches it there, stacked or not; marked reports whether it marked t now,
// which ends the pass (stackPass).
func (e *Engine) heldMark(ctx context.Context, t registry.Task) (marked bool, err error) {
	if t.CodexNever {
		return false, nil
	}
	links, _ := e.heldLinks(t, e.stackHist)
	for _, h := range links {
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

package factory

// The code a task's branch holds of other tasks (the reviews of 6d20cee2
// to a5942dcb): a task B stacked on A takes A's code (a merge of A's head,
// a branch started from it, a merge its writer or you make), and A can
// take B's (B's PR opens on A's branch, and its merge on GitHub puts B's
// code into A's while A is open); an unstack, a new stack or the stack's
// end never takes that code out of a branch. Five reviews found five ways
// for a link decided at the unstack, from signs of what B did, to be lost,
// and a sixth found the other way round. So nothing decides it: the moment
// B is stacked on A, both hold a link to the other, and neither link is
// ever removed. When the stack request is taken (before stack.json and
// before any merge, turn or change of a copy), B's held.json gets a link
// to A's head and A's a link to B's (Above: B was stacked on A); each new
// head of A the stack names (stackMoved) is linked in B's file, and each
// new head of B its pass sees in A's (stackPass), as is B's head when its
// PR merges into A's branch (stackPRMerged). A link is not sure until the
// branch's tip is seen holding its head, then sure; both kinds mark the
// task. The factory registry's stack requests (stackHistory, both ways)
// keep every task linked when held.json fails: one that is gone or lacks a
// stack gets the links they name written back at the next tick (healHeld,
// said once in an event); one that cannot be read is never written over,
// marks the task with every task it was ever stacked with, and raises an
// alert that stands until the file is right again. A link too many
// costs a task its Codex roles, which run as their Claude fallback, and
// only once the other is marked never for Codex (a mark of B takes Codex
// off A even if B's PR never merged into it); a link lost would let Codex
// read what it refused, on the operator's account. A Codex mark of a task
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
// stacked with (heldCode), never removed.
const heldFile = "held.json"

// heldCode is a link to a head of a task the branch was stacked with: its
// id and key, the head ("" when it is unknown: a link read back from the
// stack requests, or a task with no head yet), whether the branch's tip was
// seen holding it (Sure; both kinds mark the task all the same), whether
// the task was stacked on this one (Above; else this one was stacked on
// it), and when it was written.
type heldCode struct {
	On    int64     `json:"on"`
	Key   string    `json:"key"`
	Head  string    `json:"head"`
	Sure  bool      `json:"sure"`
	Above bool      `json:"above,omitempty"`
	At    time.Time `json:"at"`
}

// linkHistory is every task each task was ever stacked with, by task, as
// links of unknown head (stackHistory).
type linkHistory map[int64][]heldCode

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
		return fmt.Errorf("%s of task %d %w: %w", heldFile, id, errHeldLeft, err)
	}
	if i := slices.IndexFunc(held, func(x heldCode) bool { return x.On == h.On && x.Head == h.Head && x.Above == h.Above }); i >= 0 {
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

// linkStack's errors that its refusal gives its own advice for
// (linkAdvice): a held.json that cannot be read, left as it is, and the
// stack's record that cannot be written, both links written already.
var (
	errHeldLeft    = errors.New("is left as it is")
	errStackRecord = errors.New("the stack's record cannot be written")
)

// effectStackLink is the effect kind of a stack's record in the factory
// registry (linkStack): one per pair, keyed by both tasks' ids
// (stackLinkKey), never pruned.
const effectStackLink = "stack_link"

// stackLinkKey is the key of the record of task b stacked on task a.
func stackLinkKey(b, a int64) string { return fmt.Sprintf("stack-link:%d:%d", b, a) }

// stackLinkPair is the pair a stack's record names: b stacked on a.
func stackLinkPair(key string) (b, a int64, ok bool) {
	n, err := fmt.Sscanf(key, "stack-link:%d:%d", &b, &a)
	return b, a, err == nil && n == 2 && b > 0 && a > 0
}

// linkStack writes the links of task b stacked on task a at a's head head,
// before stack.json and before any merge, turn or change of a copy: b's
// held.json links a's head, a's links b's head (Above: b's PR opens on a's
// branch), and the factory registry records the pair (an effect of kind
// stack_link, ended ok), so the stack requests' fallback names it even when
// the stack request ends failed after the stack took (its completion
// failed, or a panic after stack.json). A held.json that cannot be read on
// either side refuses it all, and neither link is written; err says whose
// (errHeldLeft). A record that cannot be written refuses the stack after
// both links (errStackRecord): the two are linked, and a begun record names
// the pair as an ended one does.
func (e *Engine) linkStack(ctx context.Context, b, a registry.Task, head string) error {
	for _, t := range []registry.Task{b, a} {
		if _, err := readHeld(e.d.Layout.FactoryTaskDir(t.ID)); err != nil {
			return fmt.Errorf("%s's %s %w: %w", TaskKey(t), heldFile, errHeldLeft, err)
		}
	}
	if err := e.noteHeld(b.ID, heldCode{On: a.ID, Key: TaskKey(a), Head: head}); err != nil {
		return err
	}
	if err := e.noteHeld(a.ID, heldCode{On: b.ID, Key: TaskKey(b), Head: b.HeadSHA, Above: true}); err != nil {
		return err
	}
	key := stackLinkKey(b.ID, a.ID)
	if _, run, err := e.reg.BeginEffect(ctx, key, effectStackLink, b.ID); err != nil {
		return fmt.Errorf("%w: %w", errStackRecord, err)
	} else if run {
		if err := e.reg.EndEffect(ctx, key, registry.EffectOK, TaskKey(b)+" stacked on "+TaskKey(a)); err != nil {
			return fmt.Errorf("%w: %w", errStackRecord, err)
		}
	}
	return nil
}

// linkAdvice is what a stack that linkStack refused (err) asks of you, in
// words true of its cause: a held.json that cannot be read is never written
// over, and once it is moved aside the next tick writes its links back from
// the stack requests; a record that cannot be written comes after both
// links, so the two are linked already, and the stack sent again takes once
// the factory's registry takes the write (it ends a record left begun); a
// held.json that cannot be written, the same once it can.
func linkAdvice(err error) string {
	switch {
	case errors.Is(err, errHeldLeft):
		return "move it aside to stack it: the factory then writes its links back from its stack requests"
	case errors.Is(err, errStackRecord):
		return "both tasks' held.json link them already, so they stay linked; send the stack again once the factory's registry takes the write"
	}
	return "send the stack again once held.json can be written"
}

// stackLinkAtStart is the startup's word on the stack's record ef that a
// stop, a crash or a failed write left begun (openEffects), and its end.
// The record begins after both links are written (linkStack), so it names a
// linked pair whatever its state (stackHistory reads begun and ended ones
// alike). While its stack request is pending and young enough to be taken
// (requestTTL; pending are the pending requests, read once at the start,
// unless perr), the request ends it when it stacks the two again. Else
// nothing ever would, and every start would name it again: it is ended ok
// now, said once, and links the pair as before. Ending it is chosen over
// saying it once: a begun record would stay among the effects in flight for
// good, and saying it once would need a memory of what each start said.
func (e *Engine) stackLinkAtStart(ctx context.Context, ef registry.Effect, pending []registry.Request, perr error) string {
	const linked = "it names its pair still, so the two tasks stay linked (stack_held.go)"
	if perr != nil {
		return fmt.Sprintf("%s was in flight when the daemon stopped, and the pending requests cannot be read (%s): the record stays begun, "+
			"and the next start looks again; %s", ef.Key, textx.Clip(textx.FirstLine(perr.Error()), 200), linked)
	}
	b, a, _ := stackLinkPair(ef.Key)
	now := e.now()
	for _, q := range pending {
		var p StackPayload
		if q.Kind != ReqStack || now.Sub(q.Created) > requestTTL || json.Unmarshal(q.Payload, &p) != nil || p.Off || p.TaskID != b || p.On != a {
			continue
		}
		return fmt.Sprintf("%s was in flight when the daemon stopped: its stack request %d is still pending, and ends the record when it "+
			"stacks the two again (the next start ends it otherwise); %s", ef.Key, q.ID, linked)
	}
	if err := e.reg.EndEffect(ctx, ef.Key, registry.EffectOK, "the pair linked; ended at a start, its stack request no longer pending"); err != nil {
		return fmt.Sprintf("%s was in flight when the daemon stopped, and its stack request no longer runs: the record cannot be ended (%s), "+
			"so the next start names it again; %s", ef.Key, textx.Clip(textx.FirstLine(err.Error()), 200), linked)
	}
	return fmt.Sprintf("%s was in flight when the daemon stopped, and its stack request no longer runs (it ended, or expired): the record "+
		"is ended now, as both links were written before it began; %s", ef.Key, linked)
}

// stackHistory is every task each task was ever stacked with, by task,
// oldest first, both ways (B's link to A, and A's to B, Above), from the
// factory registry's stack requests the daemon took (kind stack, done, not
// an unstack), and from the stacks' records (linkStack's effects of kind
// stack_link, which name the pair even when its request ended failed after
// the stack took). It is the source a held.json that is gone or cannot be
// read falls back on: every stack is such a request (the screen's s and
// `magnum factory stack` both send one), and its handling writes the record
// before stack.json; the registry prunes neither (only the screen's focus
// and preview requests, and no effect) and forgets none of their payloads
// (only the words' kinds), and each names both tasks by id; the stack
// events and your inputs name the tasks by key alone, and an input that
// fails to record is only logged. A request refused writes no record, so no
// pair that never stacked is named.
func (e *Engine) stackHistory(ctx context.Context) (linkHistory, error) {
	qs, err := e.reg.DoneRequests(ctx, ReqStack)
	if err != nil {
		return nil, err
	}
	efs, err := e.reg.EffectsOfKind(ctx, effectStackLink)
	if err != nil {
		return nil, err
	}
	hist := linkHistory{}
	add := func(b, a int64) {
		for id, h := range map[int64]heldCode{b: {On: a}, a: {On: b, Above: true}} {
			if !slices.Contains(hist[id], h) {
				hist[id] = append(hist[id], h)
			}
		}
	}
	for _, q := range qs {
		var p StackPayload
		if json.Unmarshal(q.Payload, &p) != nil || p.Off || p.On <= 0 || p.TaskID <= 0 {
			continue
		}
		add(p.TaskID, p.On)
	}
	for _, ef := range efs {
		if b, a, ok := stackLinkPair(ef.Key); ok {
			add(b, a)
		}
	}
	return hist, nil
}

// linkedTasks are the tasks task t is linked to by stacks, by id, each
// once, in the order the walk meets them: every task reachable from t
// through the links, either way and however many links away, as a mark
// reaches them (markCodexNever, markHolders and inheritMark go link by
// link). Each task's links are the one its stack.json names, and each its
// held.json and the stack requests name (heldLinks over stackHistory, read
// once now: taskRefs is asked off the loop too, by the runtime's Ask and
// the local round). A task met twice (a cycle, two paths) is walked once.
// A source that cannot be read on the way (the stack requests, a
// held.json) fails it all, never a shorter list: the Codex work the list
// is asked for waits.
func (e *Engine) linkedTasks(ctx context.Context, t registry.Task) ([]int64, error) {
	hist, err := e.stackHistory(ctx)
	if err != nil {
		return nil, err
	}
	walked, queue := []int64{t.ID}, []int64{t.ID} // every task met, and those whose links are still to read
	add := func(id int64) {
		if id > 0 && !slices.Contains(walked, id) {
			walked, queue = append(walked, id), append(queue, id)
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if rec, ok := readStack(e.d.Layout.FactoryTaskDir(id)); ok {
			add(rec.On)
		}
		links, _, err := e.heldLinks(registry.Task{ID: id}, hist)
		if err != nil {
			return nil, heldUnreadError{key: e.keyOf(ctx, t, id), err: err}
		}
		for _, h := range links {
			add(h.On)
		}
	}
	return walked[1:], nil
}

// heldUnreadError is the walk's failure at a held.json that cannot be read
// (linkedTasks): the key of the task whose file it is, and why. Its words
// name the file, which the Codex work waits on (refsUnread, linkedUnread).
type heldUnreadError struct {
	key string
	err error
}

func (h heldUnreadError) Error() string {
	return h.key + "'s " + heldFile + " cannot be read (" + h.err.Error() + ")"
}

func (h heldUnreadError) Unwrap() error { return h.err }

// heldWaitWords say what the Codex work of a task waits for while a
// held.json on the walk from it cannot be read (heldUnreadError), and what
// lifts the hold.
const heldWaitWords = "its Codex work waits until that file is right, or moved aside (the factory then writes its links back from its " +
	"stack requests)"

// keyOf is the key of task id, which the walk from task t met: t's own, the
// registry's, else "task <id>" (a read that fails names it by its id).
func (e *Engine) keyOf(ctx context.Context, t registry.Task, id int64) string {
	if id == t.ID {
		return TaskKey(t)
	}
	if lt, err := e.reg.TaskByID(ctx, id); err == nil {
		return TaskKey(lt)
	}
	return fmt.Sprintf("task %d", id)
}

// heldLinks are task t's links (held.json), and, for each link the stack
// history hist names and held.json does not (it is gone, it lacks that
// stack, or it cannot be read), a link of unknown head read back from it
// (lost, among links too); err is why held.json cannot be read.
func (e *Engine) heldLinks(t registry.Task, hist linkHistory) (links, lost []heldCode, err error) {
	links, err = readHeld(e.d.Layout.FactoryTaskDir(t.ID))
	for _, l := range hist[t.ID] {
		if !slices.ContainsFunc(links, func(h heldCode) bool { return h.On == l.On && h.Above == l.Above }) {
			lost = append(lost, l)
		}
	}
	return append(links, lost...), lost, err
}

// heldBad says what is wrong with a held.json that cannot be read (err) or
// lacks the links lost (heldLinks), in words; "" when nothing is.
func heldBad(lost []heldCode, err error) string {
	switch {
	case err != nil:
		return heldUnreadLead + " (" + textx.Clip(err.Error(), 160) + "), and the factory leaves it as it is"
	case len(lost) > 0:
		return "lacks its link to " + textx.Plural(len(lost), "a task", "tasks") + " it was stacked with"
	}
	return ""
}

// healHeld writes back into task t's held.json, which can be read (or is
// gone), the links its stack requests name and it lacks (lost: heads
// unknown, not sure), and says so once in an event: it is then what its
// stacks wrote, and sayHeldBad's alert ends. err when a link cannot be
// written: the alert stands then.
func (e *Engine) healHeld(ctx context.Context, t registry.Task, lost []heldCode) error {
	var keys []string
	for _, l := range lost {
		if a, err := e.reg.TaskByID(ctx, l.On); err == nil {
			l.Key = TaskKey(a)
		}
		if err := e.noteHeld(t.ID, l); err != nil {
			return err
		}
		keys = append(keys, cmp.Or(l.Key, fmt.Sprintf("task %d", l.On)))
	}
	e.event(ctx, t.ID, "stack", registry.PhaseInfo, fmt.Sprintf("%s's %s lacked its %s to %s, which its stack requests name: the factory "+
		"wrote %s back (heads unknown, not sure)", TaskKey(t), heldFile, textx.Plural(len(lost), "link", "links"), andList(keys),
		textx.Plural(len(lost), "it", "them")))
	return nil
}

// heldUnreadLead leads heldBad's words of a held.json that cannot be read.
const heldUnreadLead = "cannot be read"

// heldAlertWords are the words of the alert that a task's held.json cannot
// be read or lacks a stack (sayHeldBad): the alert stands while that holds.
const heldAlertWords = "the factory marks it with every task it was ever stacked with, as its stack requests name them"

// sayHeldBad raises, once for each new state, the alert that task t's
// held.json is not what its stacks wrote (bad, heldLinks), naming the tasks
// t was stacked with (hist).
func (e *Engine) sayHeldBad(ctx context.Context, t registry.Task, bad string, hist linkHistory) {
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
	for _, l := range hist[t.ID] {
		key := fmt.Sprintf("task %d", l.On)
		if a, err := e.reg.TaskByID(ctx, l.On); err == nil {
			key = TaskKey(a)
		}
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	e.log.Warn("held.json of a stacked task", "task", t.ID, "bad", bad)
	text := fmt.Sprintf("%s: its %s %s: %s (%s); a Codex mark of any of them marks %s", TaskKey(t), heldFile, bad,
		heldAlertWords, cmp.Or(andList(keys), "none"), TaskKey(t))
	if strings.HasPrefix(bad, heldUnreadLead) { // linkedTasks fails at it: the walk's Codex checks hold (refsUnread)
		text += "; " + heldBlockWords(TaskKey(t))
	}
	e.alert(ctx, t.ID, text)
}

// heldBlockWords say what a held.json of task key that cannot be read
// holds, until it is right or moved aside: the walk of the stacks' links
// fails at it (linkedTasks), so the Codex work of key and of every task
// whose walk reaches key waits; the whole pass of a stage that runs a Codex
// role waits, its Claude roles too, and a local or fix round with a Codex
// role waits whole.
func heldBlockWords(key string) string {
	return "until the file is right or moved aside, the Codex work of " + key + " and of every task the stacks' links reach " +
		"through it waits: the whole pass of a stage that runs a Codex role waits, its Claude roles too, and a local or fix round " +
		"with a Codex role waits whole"
}

// heldAlert reports whether an alert's text is sayHeldBad's.
func heldAlert(text string) bool { return strings.Contains(text, heldAlertWords) }

// heldStillBad reports whether task t's held.json is still not what its
// stacks wrote, by the stack history the tick read: sayHeldBad's alert
// stands while it is.
func (e *Engine) heldStillBad(t registry.Task) bool {
	_, lost, err := e.heldLinks(t, e.stackHist)
	return heldBad(lost, err) != ""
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

// linkHeads are the known heads of the links that name task on as a task
// this one was stacked on (above false) or as one stacked on this one
// (above true), oldest first and each once (heads), those of them the
// branch's tip was seen holding (sure), and whether a link of unknown head
// names it (unknown).
func linkHeads(links []heldCode, on int64, above bool) (heads, sure []string, unknown bool) {
	for _, h := range links {
		switch {
		case h.On != on || h.Above != above:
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

// belowWords say the link the task below (key a) keeps to task b, stacked
// on it, as b's stack goes: "PR-1 keeps its link to PR-2: if PR-2 is ever
// marked never for Codex, PR-1 is marked too".
func belowWords(a string, b registry.Task) string {
	return fmt.Sprintf("%s keeps its link to %s: if %s is ever marked never for Codex, %s is marked too", a, TaskKey(b), TaskKey(b), a)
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
	stacked := fmt.Sprintf("%s was stacked on %s", kb, ka)
	if h.Above {
		stacked = fmt.Sprintf("%s was stacked on %s", ka, kb)
	}
	switch {
	case h.Head == "" && h.Key == "":
		return fmt.Sprintf("%s (its stack requests say so, its %s does not), and %s is marked never for Codex: %s is marked as if it "+
			"held its code", stacked, heldFile, ka, kb)
	case h.Head == "":
		return fmt.Sprintf("%s (its link to %s), and %s is marked never for Codex: %s is marked as if it held its code", stacked, ka, ka, kb)
	case !h.Sure:
		return fmt.Sprintf("%s (its link to %s's head %s), and %s is marked never for Codex: %s is marked as if it held its code", stacked,
			ka, short(h.Head), ka, kb)
	}
	return fmt.Sprintf("%s's branch holds %s's head %s, and %s is marked never for Codex: %s holds its code", kb, ka, short(h.Head), ka, kb)
}

// holdsWhy is why task b holds the code of task a, which is marked never
// for Codex: stacked on it (stack.json, ended or not), or linked to it
// either way (heldLinks, by the stack history hist); "" for neither.
func (e *Engine) holdsWhy(b, a registry.Task, hist linkHistory) string {
	if rec, ok := readStack(e.d.Layout.FactoryTaskDir(b.ID)); ok && rec.On == a.ID {
		return stackedWhy(b, a)
	}
	links, _, _ := e.heldLinks(b, hist)
	if i := slices.IndexFunc(links, func(h heldCode) bool { return h.On == a.ID }); i >= 0 {
		return codeHeldWhy(b, a, links[i])
	}
	return ""
}

// linkBelow links the task below stack rec to stacked task t's head, at
// t's pass while the stack sets t's base: each head of t's the task below
// may come to hold (t's PR opens on its branch) is in its held.json, not
// sure. A held.json that cannot be read is left as it is: its alert says
// so, and the stack requests keep the two linked.
func (e *Engine) linkBelow(t registry.Task, rec stackRecord) {
	if rec.Ended != nil || t.HeadSHA == "" {
		return
	}
	if err := e.noteHeld(rec.On, heldCode{On: t.ID, Key: TaskKey(t), Head: t.HeadSHA, Above: true}); err != nil {
		e.log.Warn("link the task below to a stacked task's head", "task", t.ID, "below", rec.On, "err", err)
	}
}

// stackPRMerged is the merge on GitHub of stacked task t's PR ref (at head)
// while t's stack sets its base (stack.json not ended): the PR is on the
// task below's branch, which now holds t's code. The task below's link to
// t at head is made sure, and when t is marked never for Codex, or magnum
// flagged its PR, the task below is marked at once (inheritMark, which asks
// magnum to flag its PR too); a later mark of t reaches it by the link.
func (e *Engine) stackPRMerged(ctx context.Context, t registry.Task, ref PRRef, head string) error {
	rec, ok := readStack(e.d.Layout.FactoryTaskDir(t.ID))
	if !ok || rec.Ended != nil {
		return nil
	}
	if err := e.noteHeld(rec.On, heldCode{On: t.ID, Key: TaskKey(t), Head: head, Sure: head != "", Above: true}); err != nil {
		e.log.Warn("make the task below's link to a stacked task's merged PR sure", "task", t.ID, "below", rec.On, "err", err)
	}
	a, err := e.reg.TaskByID(ctx, rec.On)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	kt, ka := TaskKey(t), TaskKey(a)
	e.event(ctx, a.ID, "stack", registry.PhaseInfo, fmt.Sprintf("%s's PR %s merged into %s's branch, which holds its code now: %s keeps its "+
		"link to %s's head %s", kt, prLabel(ref), ka, ka, kt, short(head)))
	why := ""
	if cur, err := e.reg.TaskByID(ctx, t.ID); err == nil && cur.CodexNever {
		why = fmt.Sprintf("%s's PR %s merged into %s's branch, and %s is marked never for Codex: %s holds its code", kt, prLabel(ref), ka, kt, ka)
	} else if e.d.Magnum != nil {
		if flags, err := e.d.Magnum.CodexFlags(ctx, []PRRef{ref}); err == nil {
			if f, ok := flagFor(flags, ref); ok {
				why = fmt.Sprintf("%s's PR %s merged into %s's branch, and magnum flagged it (%s): %s holds its code", kt, prLabel(ref), ka,
					f.Short(), ka)
			}
		}
	}
	if why == "" || a.CodexNever {
		return nil
	}
	return e.inheritMark(ctx, a, why)
}

// belowWhy is why task a, which task b, marked never for Codex, is stacked
// on, is marked too: b's PR opens on a's branch, so a may come to hold its
// code, and the two are linked for good.
func belowWhy(a, b registry.Task) string {
	return fmt.Sprintf("%s is stacked on %s and is marked never for Codex: %s is marked too, as %s's PR opens on its branch", TaskKey(b),
		TaskKey(a), TaskKey(a), TaskKey(b))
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
	links, _, _ := e.heldLinks(t, e.stackHist)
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

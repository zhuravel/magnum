package factory

// The screen's words of a stack (stack.go): the task card's STACK line and
// the y/N of its s, which stacks the task on the task of its repository
// whose plan shares the most files with its own (`magnum factory stack
// <task> --on <task>` stacks it on any other), or undoes its stack; and the
// ready card's line of the stack and why its push waits, which `magnum
// factory decide` prints on its card too (ReadyFlags). The screen runs no
// git: it reads stack.json, rework.json, unstacked.json and the tasks it
// read.

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/paths"
)

// stackCard is the task card's stack of task t: the y/N of s (ask, "" for
// no s), the task s stacks it on (on, 0 for an unstack), the STACK line
// (line, "" for none), and why s does nothing now on a stacked task's card
// (no, "" for none: UnstackPlan's refusal, as while its writer merges its
// base).
func (s *screen) stackCard(t registry.Task) (ask string, on int64, line, no string) {
	dir := s.l.FactoryTaskDir(t.ID)
	rec, ok := readStack(dir)
	if ok && rec.Ended == nil {
		line = s.stackLineOf(t, rec)
		ask, err := UnstackPlan(s.l, t)
		if err != nil {
			return "", 0, line, err.Error()
		}
		return ask, 0, line, ""
	}
	switch {
	case ok && rec.Ended.Done:
		line = rec.Key + " merged: the stack ended, and the base is the repository's again"
	case ok:
		line = rec.Key + " merged: the stack ends once this task merges the repository's base"
	}
	if u, ok := readUnstacked(dir); ok && line == "" {
		line = fmt.Sprintf("unstacked from %s: %s keeps %s's changes, which its branch merged: its PR would carry both", u.Key, TaskKey(t), u.Key)
	}
	a, found := s.stackCandidate(t)
	if !found {
		return "", 0, line, ""
	}
	head := ""
	if card, err := ReadReadyCard(s.l, a.ID); err == nil {
		head = card.Head
	}
	return StackQuestion(t, a, head), a.ID, line, ""
}

// stackLineOf is the STACK line of task t stacked as rec says: the task
// below it, its PR, and what that means for t's push.
func (s *screen) stackLineOf(t registry.Task, rec stackRecord) string {
	i := slices.IndexFunc(s.tasks, func(x registry.Task) bool { return x.ID == rec.On })
	if i < 0 {
		return "stacked on " + rec.Key + ", which the registry no longer has: s unstacks it"
	}
	a := s.tasks[i]
	switch {
	case a.State == registry.TaskStopped || a.State == registry.TaskFailed:
		return fmt.Sprintf("stacked on %s, which was dropped: s unstacks %s, whose push waits for it", rec.Key, TaskKey(t))
	case s.lacks(t, rec) != "":
		return fmt.Sprintf("stacked on %s at %s, %s", rec.Key, short(rec.Base), s.lacks(t, rec))
	case a.PRNumber == 0:
		return fmt.Sprintf("stacked on %s (not pushed yet) at %s: %s's push waits for it", rec.Key, short(rec.Base), TaskKey(t))
	}
	return fmt.Sprintf("stacked on %s (#%d) at %s: its PR opens on %s's branch", rec.Key, a.PRNumber, short(rec.Base), rec.Key)
}

// lacks says, of stacked task t whose stack rec's base check found that
// the task below lacks a commit of the base t's branch holds (stack.json's
// gap, stack_base.go), what follows: "which lacks master's abc1234abc12
// that PR-2's branch holds: PR-1 merges it first, and PR-2's push waits for
// it"; "" for none.
func (s *screen) lacks(t registry.Task, rec stackRecord) string { return lacksWords(s.cfg, t, rec) }

// lacksWords is screen.lacks under cfg (nil: the base's default name).
func lacksWords(cfg *config.Config, t registry.Task, rec stackRecord) string {
	sha, ok := rec.LacksNow()
	if !ok {
		return ""
	}
	return fmt.Sprintf("which lacks %s that %s's branch holds: %s merges it first, and %s's push waits for it", baseCommit(repoOf(cfg, t), sha),
		TaskKey(t), rec.Key, TaskKey(t))
}

// repoOf is task t's [[factory.repo]] under cfg; the zero one for a nil
// cfg or a repository it lacks (baseOf names the default base then).
func repoOf(cfg *config.Config, t registry.Task) config.FactoryRepo {
	if cfg == nil {
		return config.FactoryRepo{}
	}
	repo, _ := cfg.FactoryRepo(t.Repo)
	return repo
}

// stackCandidate is the task s stacks task t on: of the tasks StackRefusal
// takes (from what the screen read), the one whose plan shares the most
// files with t's, the oldest among equals; found is false for none.
func (s *screen) stackCandidate(t registry.Task) (registry.Task, bool) {
	switch t.State {
	case registry.TaskPublished, registry.TaskDone, registry.TaskStopped, registry.TaskFailed:
		return registry.Task{}, false
	}
	if s.stacks == nil { // read once a frame, for every card
		s.stacks, s.carded = map[int64]stackRecord{}, map[int64]bool{}
		for _, x := range s.tasks {
			if rec, ok := readStack(s.l.FactoryTaskDir(x.ID)); ok && rec.Ended == nil {
				s.stacks[x.ID] = rec
			}
			_, err := ReadReadyCard(s.l, x.ID)
			s.carded[x.ID] = err == nil
		}
	}
	mine := readPlanFiles(s.l.FactoryTaskDir(t.ID))
	var best registry.Task
	bestN, found := -1, false
	for _, a := range s.tasks { // oldest first
		if a.Repo != t.Repo || stackRefusalOf(t, a, s.stacks, s.carded[a.ID]) != nil {
			continue
		}
		n := 0
		for _, f := range readPlanFiles(s.l.FactoryTaskDir(a.ID)) {
			if slices.Contains(mine, f) {
				n++
			}
		}
		if n > bestN {
			best, bestN, found = a, n, true
		}
	}
	return best, found
}

// readyStackOf is the ready card's line of task t's stack ("" for none) and
// why its push waits ("" for none): the task below not pushed yet, dropped,
// or lacking a commit of the base t's branch holds; from the registry's
// tasks, the stack records in layout l and the repositories of cfg (nil:
// the base's default name).
func readyStackOf(l paths.Layout, cfg *config.Config, tasks []registry.Task, t registry.Task) (line, noPush string) {
	rec, ok := readStack(l.FactoryTaskDir(t.ID))
	if !ok || rec.Ended != nil {
		return "", ""
	}
	i := slices.IndexFunc(tasks, func(x registry.Task) bool { return x.ID == rec.On })
	if i < 0 {
		return "stacked on " + rec.Key, "stacked on " + rec.Key + ", which the registry no longer has: unstack it (s on its task card)"
	}
	a := tasks[i]
	switch lacks := lacksWords(cfg, t, rec); {
	case a.State == registry.TaskStopped || a.State == registry.TaskFailed:
		return "stacked on " + rec.Key + " (dropped)", fmt.Sprintf("%s was dropped: unstack %s (s on its task card) to push it alone",
			rec.Key, TaskKey(t))
	case lacks != "":
		sha, _ := rec.LacksNow()
		return fmt.Sprintf("stacked on %s, %s", rec.Key, lacks), fmt.Sprintf("waits for %s to merge %s first", rec.Key,
			baseCommit(repoOf(cfg, t), sha))
	case a.PRNumber == 0:
		return "stacked on " + rec.Key + " (not pushed yet)", pushedWait(a)
	}
	return fmt.Sprintf("stacked on %s (#%d)", rec.Key, a.PRNumber), ""
}

// withStack is the ready card's flags with the stack's line first, and its
// no push: the stack's when the card offers a push otherwise.
func withStack(flags []string, noPush, line, stackNoPush string) ([]string, string) {
	if line == "" {
		return flags, noPush
	}
	return append([]string{line}, flags...), cmp.Or(noPush, stackNoPush)
}

// ReadyFlags are the FLAGS of task t's ready card as the screen's ready
// card and `magnum factory decide`'s printed card both draw them: card's
// flags with the line of the task's stack first (readyStackOf, from the
// registry's tasks, the stack records in layout l and the repositories of
// cfg, nil for the base's default name), and why the card offers no push
// ("" when it does): the base conflicts (noPushOf), else the stack's wait
// (the task below not pushed yet, dropped, or lacking a commit of the base
// the task's branch holds), which the daemon's push refuses too
// (stackPushRefusal).
func ReadyFlags(l paths.Layout, cfg *config.Config, tasks []registry.Task, t registry.Task, card ReadyCardFile) (flags []string, noPush string) {
	line, stackNoPush := readyStackOf(l, cfg, tasks, t)
	return withStack(slices.Clone(card.Flags), noPushOf(card), line, stackNoPush)
}

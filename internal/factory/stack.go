package factory

// A stack (the operator's request of 2026-11-25): two tasks of one
// repository that change the same files, where a merge of one's head into
// the other's conflicts, ship as two PRs, the second (B) on the first's
// branch (A), so that B's PR shows B's change alone and is reviewed after
// A's. You stack B on A on B's task card (s) or with `magnum factory stack
// <B> --on <A>`; the factory keeps it in stack.json in B's folder, never in
// a registry column.
//
// B's base is a commit, A's settled head: the head of A's newest ready card
// (its local review passed there), or, once A is published, its PR's head
// on GitHub. Never A's live branch tip, where A's writer may commit after
// its card (a send back), nor a ref of B's copy, which B's pane can move in
// the main clone the copies share. Every reader of B's base takes it from
// stack.json (stackOf): the branch and base.json (startCoding), branchHead
// (the proof's base run, the precheck, QA's change list), the local rounds'
// diff and the second opinion's width (changeStart in place of
// baseOnGitHub), the base merge's check (checkBaseMerge), the ready card's
// diff and its merge of the base (cardBaseOf), the prompts (BaseRef) and the
// publish. A stack is one task deep: A is stacked on nothing, and nothing is
// stacked on B.
//
// At each pass of B past its coding stage, with its stage idle (stackPass),
// B's head must hold A's settled head: a clean merge is the factory's own
// commit in B's copy (stackMerge: merge-tree and commit-tree in a
// repository of the factory's own, by the repository's fixer App's bot,
// never your login: stackSigner; then a fast-forward of the copy through
// its guard, as a claim's steps change a copy: Copies.FastForward; a step
// with begin, ok and fail events), and B's coding stage then runs the
// factory's checks at the merge with no writer turn (mergedChecks); a
// conflict is the writer's turn, whose prompt names A's key, its head, the
// conflicted files and both plans (mergeTheStack: the base merge's
// rework.json, bounded by sameConflict and mergesInARow), and so is a clean
// merge while the repository has no fixer App. The merge waits while B's
// copy is at work (copyIdle) or its guard holds it (stackCopyHeld). The
// local review then takes the merge as a merge of the base
// (review_merge.go): a clean one gets no round, a resolved conflict the
// narrow round, anything else a full one, its trusted second parent A's
// settled head from stack.json. A later
// move of A's settled head (a new card after a send back, A's merge of the
// base, A's push) reaches B the same way at its next pass; A's new card
// sends B back from its own card for it (wakeStacked). A task marked never
// for Codex marks B at the stack, before any merge (stackMark), and at each
// tick after (markStacked): B holds A's code once it merges it.
//
// B's push waits for A's PR (stackPushRefusal), and for A to hold the
// newest commit of the repository's base B's branch holds (the base check,
// stack_base.go), and B's PR opens on A's branch with the stack line in
// its body, in magnum's words. Once A
// merges, an unpublished B's stack ends by itself: its base is the
// repository's again, and its next pass merges the base GitHub reports, so
// its card shows B alone. A published B's PR is read on GitHub: retargeted
// to A's base by the factory when GitHub did not (A's branch kept), the
// stack line out of its body in the same edit (retargetPR), or, when GitHub
// retargeted it itself (A's branch deleted), the stack line out of its body
// in an edit of the body alone (dropStackLine); then its merge of the base
// queued as a merge-only fix loop (followStacks). B
// is linked to A from the stack request on, for good (held.json,
// stack_held.go): an unstack keeps the link, and whatever B's branch
// merged stays; the factory reverts nothing (unstacked.json says so when
// B's branch holds a head of A's).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// ReqStack is a request to stack a task on another, or to undo its stack
// (StackPayload).
const ReqStack = "stack"

// StackPayload is a ReqStack: stack task TaskID on task On, or, with Off,
// undo TaskID's stack. Surface is where you asked, for the record.
type StackPayload struct {
	TaskID  int64
	On      int64 `json:",omitempty"`
	Off     bool  `json:",omitempty"`
	Surface string
}

// The files of a stack in the stacked task's folder: the stack itself, and
// what an unstack after a merge left (the merged commits B keeps).
const (
	stackFile     = "stack.json"
	unstackedFile = "unstacked.json"
)

// stackLine is the line the factory appends to a stacked task's PR body,
// in magnum's words, never the body agent's.
func stackLine(pr int) string { return fmt.Sprintf("Stacked on #%d; review that first.", pr) }

// stackRecord is stack.json: the task stacked on task On (Key its key as
// stacked, Branch its branch), its base now (Base: On's settled head, a
// commit), the settled head its branch holds (Merged, "" before one),
// when it was stacked and when its base last moved, its end once On
// merged (Ended: the stack no longer sets the base), its newest base check
// (Gap: stack_base.go), and every base it ever named (Bases, oldest first,
// Base among them: what the unstack checks the branch for).
type stackRecord struct {
	On      int64     `json:"on"`
	Key     string    `json:"key"`
	Branch  string    `json:"branch"`
	Base    string    `json:"base"`
	Merged  string    `json:"merged,omitempty"`
	Stacked time.Time `json:"stacked"`
	Moved   time.Time `json:"moved,omitzero"`
	Ended   *stackEnd `json:"ended,omitempty"`
	Gap     *stackGap `json:"gap,omitempty"`
	Bases   []string  `json:"bases,omitempty"`
}

// named are every base stack rec ever named, oldest first, each once:
// Bases, which the stack request starts and each move of the base adds to
// (stackMoved); a record with none (one a test or an older build wrote)
// names its Merged and Base.
func (rec stackRecord) named() []string {
	if len(rec.Bases) > 0 {
		return slices.Clone(rec.Bases)
	}
	var out []string
	for _, sha := range []string{rec.Merged, rec.Base} {
		if sha != "" && !slices.Contains(out, sha) {
			out = append(out, sha)
		}
	}
	return out
}

// stackEnd is the end of a stack once its lower task merged: when, the base
// an unpublished task merges then, and for a published one who retargeted
// its PR (Retarget: "github", or "factory as <login>"), what its merge of
// the base became (Merge: the queued loop's answer, or why none), when it
// was last tried, and whether nothing is left of it (Done); after GitHub's
// own retarget, the step that takes the stack line out of its body (Line:
// what it did, "" before; LineTries its failures in a row, LineNext its
// next try after them).
type stackEnd struct {
	At        time.Time `json:"at"`
	Retarget  string    `json:"retarget,omitempty"`
	Merge     string    `json:"merge,omitempty"`
	Tried     time.Time `json:"tried,omitzero"`
	Done      bool      `json:"done,omitempty"`
	Line      string    `json:"line,omitempty"`
	LineTries int       `json:"line_tries,omitempty"`
	LineNext  time.Time `json:"line_next,omitzero"`
}

// settled reports whether a published task's stack end left nothing to do:
// its merge of the base done, and after GitHub's own retarget the stack
// line's step too.
func (end *stackEnd) settled() bool {
	return end != nil && end.Done && (end.Retarget != "github" || end.Line != "")
}

// readStack reads stack.json in dir; ok is false when there is none or it
// does not parse.
func readStack(dir string) (stackRecord, bool) {
	var rec stackRecord
	b, err := os.ReadFile(filepath.Join(dir, stackFile))
	return rec, err == nil && json.Unmarshal(b, &rec) == nil && rec.On > 0
}

// unstackedRecord is unstacked.json: the stack you undid after its task's
// branch merged On's head (Kept), which the branch keeps.
type unstackedRecord struct {
	On   int64     `json:"on"`
	Key  string    `json:"key"`
	Kept string    `json:"kept"`
	At   time.Time `json:"at"`
}

// readUnstacked reads unstacked.json in dir.
func readUnstacked(dir string) (unstackedRecord, bool) {
	var rec unstackedRecord
	b, err := os.ReadFile(filepath.Join(dir, unstackedFile))
	return rec, err == nil && json.Unmarshal(b, &rec) == nil && rec.Key != ""
}

// stackOf is task id's stack while it sets the task's base: stack.json,
// not ended, with a base.
func (e *Engine) stackOf(id int64) (stackRecord, bool) {
	rec, ok := readStack(e.d.Layout.FactoryTaskDir(id))
	return rec, ok && rec.Ended == nil && rec.Base != ""
}

// baseName is the stack's base in words: "PR-1's head abc1234abc12".
func (rec stackRecord) baseName() string { return rec.Key + "'s head " + short(rec.Base) }

// upstreamOf is where task t's branch starts, as git reads it in its copy
// and as words name it: origin/<base>, or for a stacked task its base.
func (e *Engine) upstreamOf(t registry.Task, repo config.FactoryRepo) (ref, name string) {
	if rec, ok := e.stackOf(t.ID); ok {
		return rec.Base, rec.baseName()
	}
	return "origin/" + baseOf(repo), "origin/" + baseOf(repo)
}

// changeStart is where the change of task t at head starts, for the local
// rounds, the ready card and the second opinion: for a stacked task its
// base (stackOf), read from stack.json, never from GitHub or a ref of the
// copy's, and the merge base of head with it in a repository of the
// factory's own (Isolated), also run there with the base found when set;
// else baseOnGitHub.
func (e *Engine) changeStart(ctx context.Context, t registry.Task, repo config.FactoryRepo, c Copy, head string,
	also func(iso string, b gitHubBase) error) (gitHubBase, error) {
	rec, ok := e.stackOf(t.ID)
	if !ok {
		return e.baseOnGitHub(ctx, repo, c, head, also)
	}
	git := e.d.Git
	b := gitHubBase{tip: rec.Base, name: rec.baseName()}
	err := git.Isolated(ctx, c.Path, func(iso string) error {
		switch _, err := git.RevParse(ctx, iso, b.tip); {
		case errors.Is(err, gitx.ErrNoSuchRef):
			return fmt.Errorf("the copy has no commit of %s, the base %s is stacked on", b.name, TaskKey(t))
		case err != nil:
			return fmt.Errorf("git cannot read %s: %w", b.name, err)
		}
		mb, err := git.MergeBase(ctx, iso, head, b.tip)
		if err != nil {
			return fmt.Errorf("git cannot find where %s starts from %s: %w", short(head), b.name, err)
		}
		b.base = mb
		if also == nil {
			return nil
		}
		return also(iso, b)
	})
	return b, err
}

// settledHead is task a's settled head, the commit a task stacked on it
// takes as its base: its PR's head on GitHub once it is published, else
// the head of its newest ready card. why says why it has none (no card yet,
// no GitHub); err is a read that failed.
func (e *Engine) settledHead(ctx context.Context, a registry.Task) (sha, why string, err error) {
	if a.PRNumber > 0 {
		if e.d.GitHub == nil {
			return "", "this factory daemon has no GitHub to read " + TaskKey(a) + "'s PR from", nil
		}
		v, err := e.d.GitHub.ViewPR(ctx, a.Repo, a.PRNumber)
		if err != nil {
			err = fmt.Errorf("read %s's PR #%d: %w", TaskKey(a), a.PRNumber, err)
			if cause := github.ConnectionCause(err.Error()); cause != "" { // GitHub's, not the task's: waited for as a read of the base is
				return "", "", gitHubDown{cause: cause, err: err}
			}
			return "", "", err
		}
		return v.HeadSHA, "", nil
	}
	switch card, err := ReadReadyCard(e.d.Layout, a.ID); {
	case errors.Is(err, fs.ErrNotExist), err == nil && card.Head == "":
		return "", noCardWords(a), nil
	case err != nil:
		return "", "", fmt.Errorf("read %s's ready card: %w", TaskKey(a), err)
	default:
		return card.Head, "", nil
	}
}

// haveSettled makes sure the main clone of repo, whose objects the copies
// share, has head, task a's settled head: a published a's PR's head may
// come from a push of its fix loop's own clone, so a's branch is fetched
// when the clone lacks it.
func (e *Engine) haveSettled(ctx context.Context, repo config.FactoryRepo, a registry.Task, head string) error {
	if e.d.Git == nil || repo.MainClone == "" || a.PRNumber == 0 {
		return nil
	}
	if _, err := e.d.Git.RevParse(ctx, repo.MainClone, head); !errors.Is(err, gitx.ErrNoSuchRef) {
		return nil
	}
	if err := e.d.Git.FetchBranch(ctx, repo.MainClone, cmp.Or(a.RemoteBranch, a.Branch)); err != nil {
		return fmt.Errorf("fetch %s's branch to read its head %s: %w", TaskKey(a), short(head), err)
	}
	return nil
}

// noCardWords is why a task without a ready card takes no stack.
func noCardWords(a registry.Task) string {
	return TaskKey(a) + " has no ready card yet: stack on it once its local review passed"
}

// pushedWait is what a task stacked on a that is not pushed yet waits for
// before its push.
func pushedWait(a registry.Task) string {
	return "waits for " + TaskKey(a) + " to be pushed: it is stacked on it"
}

// stackTasks reads the tasks a stack's refusal weighs: the registry's, and
// the stack each one has (stack.json not ended) in layout l.
func stackTasks(ctx context.Context, reg *registry.Registry, l paths.Layout) ([]registry.Task, map[int64]stackRecord, error) {
	tasks, err := reg.Tasks(ctx)
	if err != nil {
		return nil, nil, err
	}
	stacks := map[int64]stackRecord{}
	for _, t := range tasks {
		if rec, ok := readStack(l.FactoryTaskDir(t.ID)); ok && rec.Ended == nil {
			stacks[t.ID] = rec
		}
	}
	return tasks, stacks, nil
}

// StackRefusal is why task b cannot be stacked on task a (nil when it can),
// as the stack request, the CLI and the screen's s ask it, from the
// registry and the tasks' folders in layout l.
func StackRefusal(ctx context.Context, reg *registry.Registry, l paths.Layout, b, a registry.Task) error {
	_, stacks, err := stackTasks(ctx, reg, l)
	if err != nil {
		return err
	}
	_, cardErr := ReadReadyCard(l, a.ID)
	return stackRefusalOf(b, a, stacks, cardErr == nil)
}

// stackRefusalOf is StackRefusal's verdict on what it read: the stacks of
// the tasks (by task) and whether a has a ready card.
func stackRefusalOf(b, a registry.Task, stacks map[int64]stackRecord, card bool) error {
	kb, ka := TaskKey(b), TaskKey(a)
	switch {
	case a.ID == b.ID:
		return fmt.Errorf("%s cannot be stacked on itself", kb)
	case a.Repo != b.Repo:
		return fmt.Errorf("%s is in %s and %s in %s: a PR stacks only on a branch of its own repository", kb, b.Repo, ka, a.Repo)
	case b.State == registry.TaskPublished:
		return fmt.Errorf("%s is published: its PR's base and its pushed branch are GitHub's, and the factory changes neither; by hand, "+
			"`gh pr edit %d --base <%s's branch>` retargets it, and a merge of that branch into it is its fix loop's merge of the parent", kb,
			b.PRNumber, ka)
	case b.State == registry.TaskDone || b.State == registry.TaskStopped || b.State == registry.TaskFailed:
		return fmt.Errorf("%s is %s: there is nothing to stack", kb, b.State)
	case a.State == registry.TaskStopped || a.State == registry.TaskFailed:
		return fmt.Errorf("%s was dropped (%s): there is nothing to stack on", ka, a.State)
	case a.State == registry.TaskDone:
		return fmt.Errorf("%s is merged: %s's base is the repository's base already", ka, kb)
	}
	if on, ok := stacks[a.ID]; ok && on.On == b.ID {
		return fmt.Errorf("%s is stacked on %s: stacking %s on it would make a cycle", ka, kb, kb)
	}
	if on, ok := stacks[b.ID]; ok {
		if on.On == a.ID {
			return fmt.Errorf("%s is stacked on %s already", kb, ka)
		}
		return fmt.Errorf("%s is stacked on %s: unstack it first", kb, on.Key)
	}
	if on, ok := stacks[a.ID]; ok {
		return fmt.Errorf("%s is stacked on %s itself: a stack is one task deep", ka, on.Key)
	}
	for _, id := range slices.Sorted(maps.Keys(stacks)) {
		if stacks[id].On == b.ID {
			return fmt.Errorf("a task (%d) is stacked on %s: a stack is one task deep", id, kb)
		}
	}
	if a.PRNumber == 0 && !card {
		return errors.New(noCardWords(a))
	}
	return nil
}

// StackQuestion is the y/N of stacking task b on task a (its settled head
// head as the registry and a's card know it, "" for a's PR's head on
// GitHub), as the CLI and the screen's s ask it: both keys, the head, and
// that b merges it and runs its checks again; a task a marked never for
// Codex marks b too, and a b marked marks a (stack_held.go: linked both
// ways for good).
func StackQuestion(b, a registry.Task, head string) string {
	kb, ka := TaskKey(b), TaskKey(a)
	at := fmt.Sprintf("%s's reviewed head %s", ka, short(head))
	if a.PRNumber > 0 {
		at = fmt.Sprintf("%s's PR #%d's head on GitHub", ka, a.PRNumber)
	}
	q := fmt.Sprintf("Stack %s on %s: %s's base becomes %s; %s merges it into its branch (a conflict goes to its writer) and runs its "+
		"checks again, and its PR opens on %s's branch once %s is pushed", kb, ka, kb, at, kb, ka, ka)
	switch {
	case a.CodexNever && !b.CodexNever:
		q += fmt.Sprintf("; Codex never works on %s either: %s is marked never for Codex", kb, ka)
	case b.CodexNever && !a.CodexNever:
		q += fmt.Sprintf("; Codex never works on %s either: %s is marked never for Codex, and its PR opens on %s's branch", ka, kb, ka)
	}
	return q + "?"
}

// StackPlan is the y/N of stacking task b on task a in layout l
// (StackQuestion with a's settled head as its card has it), or why not
// (StackRefusal).
func StackPlan(ctx context.Context, reg *registry.Registry, l paths.Layout, b, a registry.Task) (string, error) {
	if err := StackRefusal(ctx, reg, l, b, a); err != nil {
		return "", err
	}
	head := ""
	if card, err := ReadReadyCard(l, a.ID); err == nil {
		head = card.Head
	}
	return StackQuestion(b, a, head), nil
}

// UnstackPlan is the y/N of undoing task b's stack in layout l, or why not
// (none, b published: its PR's base is GitHub's, or b back at its writer
// to merge its base, its turn not ended: the unstack waits for that turn).
// A writer's merge of the base asked for, its turn ended (b waits on you),
// is asked for no more. The y/N says the link b keeps to the task below as
// held.json has it (stack_held.go: stacked once on it, linked to it for
// good), and, when b's branch was seen holding a head of it, that its PR
// would carry both changes. It reads b's folder alone: the screen runs no
// git and reads no stack requests.
func UnstackPlan(l paths.Layout, b registry.Task) (string, error) {
	dir := l.FactoryTaskDir(b.ID)
	rec, ok := readStack(dir)
	switch {
	case !ok || rec.Ended != nil:
		return "", fmt.Errorf("%s is stacked on nothing", TaskKey(b))
	case b.State == registry.TaskPublished:
		return "", fmt.Errorf("%s is published: its PR's base is GitHub's (`gh pr edit %d --base <base>` retargets it by hand)", TaskKey(b),
			b.PRNumber)
	}
	kb := TaskKey(b)
	q := fmt.Sprintf("Unstack %s from %s: its base is the repository's base again", kb, rec.Key)
	if rw, ok := pendingStackMerge(dir, rec); ok {
		if isLive(b) {
			return "", fmt.Errorf("%s is back at its writer to merge %s's head %s, as its stack asked: unstack it once that merge passed "+
				"%s's checks (%s then keeps %s's changes) or %s waits on you", kb, rec.Key, short(rw.BaseSHA), kb, kb, rec.Key, kb)
		}
		q += fmt.Sprintf(", and its writer is not asked again to merge %s's head %s", rec.Key, short(rw.BaseSHA))
	}
	held, err := readHeld(dir)
	bad := ""
	if err != nil {
		bad = "cannot be read, and the factory's stack requests name the stack"
	}
	heads, sure, _ := linkHeads(held, rec.On, false)
	if w := keptWords(b, rec.Key, heads, bad); w != "" {
		q += "; " + w
	}
	if below, err := readHeld(l.FactoryTaskDir(rec.On)); err != nil || slices.ContainsFunc(below, func(h heldCode) bool {
		return h.On == b.ID && h.Above
	}) {
		q += "; " + belowWords(rec.Key, b)
	}
	if rec.Merged != "" || len(sure) > 0 {
		q += fmt.Sprintf("; %s's changes that its branch merged stay: its PR would carry both, and the factory reverts nothing", rec.Key)
	}
	return q + "?", nil
}

// stackRequest answers a ReqStack: the stack, or with Off its undoing.
func (e *Engine) stackRequest(ctx context.Context, p StackPayload) (string, error) {
	b, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	if p.Off {
		return e.unstack(ctx, b, p.Surface)
	}
	a, err := e.reg.TaskByID(ctx, p.On)
	if err != nil {
		return "", err
	}
	if err := StackRefusal(ctx, e.reg, e.d.Layout, b, a); err != nil {
		return "", err
	}
	head, why, err := e.settledHead(ctx, a)
	switch {
	case err != nil:
		return "", err
	case why != "":
		return "", errors.New(why)
	}
	if err := e.haveSettled(ctx, e.cfgRepo(b), a, head); err != nil {
		return "", err
	}
	// The mark first: once b holds a's code, b's Codex roles would read what
	// Codex refused in a.
	if _, err := e.stackMark(ctx, b, a); err != nil {
		return "", err
	}
	// stack_held.go: the links both ways, before stack.json and before any
	// merge, turn or change of a copy (b's to a's head, a's to b's: b's PR
	// opens on a's branch); a held.json that cannot be read refuses the
	// stack, as it is never written over. The links of any stack before stay
	// as they are.
	for _, l := range []struct {
		of registry.Task
		h  heldCode
	}{{b, heldCode{On: a.ID, Key: TaskKey(a), Head: head}}, {a, heldCode{On: b.ID, Key: TaskKey(b), Head: b.HeadSHA, Above: true}}} {
		if err := e.noteHeld(l.of.ID, l.h); err != nil {
			return "", fmt.Errorf("%s cannot be stacked on %s: %w (move it aside to stack it: the factory then writes its links back "+
				"from its stack requests)", TaskKey(b), TaskKey(a), err)
		}
	}
	// A b marked never for Codex marks a now: linked for good, a would come
	// to hold b's code once b's PR merges into its branch.
	if b.CodexNever && !a.CodexNever {
		if err := e.inheritMark(ctx, a, belowWhy(a, b)); err != nil {
			return "", err
		}
	}
	rec := stackRecord{On: a.ID, Key: TaskKey(a), Branch: a.Branch, Base: head, Stacked: e.now(), Bases: []string{head}}
	if err := writeJSON(filepath.Join(e.d.Layout.FactoryTaskDir(b.ID), stackFile), rec); err != nil {
		return "", err
	}
	_ = os.Remove(filepath.Join(e.d.Layout.FactoryTaskDir(b.ID), unstackedFile)) // the words of the last unstack; held.json stays
	if _, err := e.recordInput(ctx, registry.Input{TaskID: b.ID, Kind: registry.InputDecision, Surface: cmp.Or(p.Surface, "cli"), Stage: b.Stage,
		Text: "stack on " + TaskKey(a)}); err != nil {
		e.log.Warn("record a stack", "task", b.ID, "err", err)
	}
	e.event(ctx, b.ID, "stack", registry.PhaseOK, fmt.Sprintf("%s is stacked on %s: its base is %s, which its next pass merges", TaskKey(b),
		TaskKey(a), rec.baseName()))
	e.atCardAgain(ctx, b, "you stacked it on "+TaskKey(a))
	answer := fmt.Sprintf("%s is stacked on %s at %s: %s merges it at its next pass and runs its checks again", TaskKey(b), TaskKey(a),
		short(head), TaskKey(b))
	// stack_base.go: the warning of a base b's branch holds that a lacks; a
	// check that cannot be made now is made again at b's card and push.
	if g, err := e.baseGap(ctx, b, &rec, e.cfgRepo(b).MainClone); err != nil {
		e.log.Info("a stack's base check at the request", "task", b.ID, "err", err)
	} else if g.Lacks != "" {
		answer += fmt.Sprintf("; but %s's branch holds %s, which %s's head lacks: %s merges %s first, then %s merges its new head, "+
			"and %s's push waits for it", TaskKey(b), baseCommit(e.cfgRepo(b), g.Lacks), TaskKey(a), TaskKey(a), baseOf(e.cfgRepo(b)),
			TaskKey(b), TaskKey(b))
	}
	if b.State == registry.TaskNeedsYou && !strings.HasPrefix(b.WaitsWhat, readyWait) {
		answer += "; it waits on you now, so the merge comes after your answer or retry"
	}
	e.Kick()
	return answer, nil
}

// atCardAgain sends task t, when it waits on you at its ready card, back to
// its ready stage's work (redraw): its base changed, so its next pass
// merges and draws the card again.
func (e *Engine) atCardAgain(ctx context.Context, t registry.Task, why string) {
	if t.State == registry.TaskNeedsYou && strings.HasPrefix(t.WaitsWhat, readyWait) {
		e.redraw(ctx, t, why)
	}
}

// stackMark marks task b never for Codex when a, the task it is stacked on,
// is (a Codex refusal of a's content): b holds a's code once it merges it.
// marked reports whether it marked b now.
func (e *Engine) stackMark(ctx context.Context, b, a registry.Task) (marked bool, err error) {
	if !a.CodexNever || b.CodexNever {
		return false, nil
	}
	return true, e.inheritMark(ctx, b, stackedWhy(b, a))
}

// inheritMark marks task b never for Codex because it holds the code of a
// task that is marked (why): the task's one mark path (markCodexNever,
// which cancels b's local round in flight that runs a Codex role and drops
// the stage's run the loop keeps, so that b's next pass rebuilds it with the
// mark and quits b's Codex sessions), and, for a PR of b's already, magnum
// asked to flag it, as at a publish (codex_off.go).
func (e *Engine) inheritMark(ctx context.Context, b registry.Task, why string) error {
	if err := e.markCodexNever(ctx, b, why); err != nil {
		return err
	}
	if b.PRNumber > 0 {
		b.CodexNever = true
		_ = e.askTaskFlags(ctx, b, "", "", b.HeadSHA)
	}
	return nil
}

// markStacked is codexPass's part of the stack (codex_off.go), before the
// tasks are read and anything starts: it reads the stack history for the
// tick (stackHistory, stack_held.go), says once each held.json that is not
// what its stacks wrote (sayHeldBad), and marks (inheritMark) each task
// that is not marked never for Codex and holds the code of a task that is,
// in any state: stacked on it (stack.json, its stack ended or not), or
// linked to it (heldLinks: stacked on it once, whatever stack it has
// since). So no pass of the task runs on a copy of it read before the mark,
// a task that waits on you or is published is marked too, and a mark that
// fails is tried again at the next tick.
func (e *Engine) markStacked(ctx context.Context) {
	tasks, err := e.reg.Tasks(ctx)
	if err != nil {
		e.log.Warn("codex flag: read the tasks a stack's mark reaches", "err", err)
		return
	}
	hist, histErr := e.stackHistory(ctx)
	if histErr != nil {
		e.log.Warn("codex flag: read the stack requests; this tick reads the held.json files alone", "err", histErr)
	}
	e.stackHist = hist
	marked := map[int64]registry.Task{}
	for _, t := range tasks {
		if t.CodexNever {
			marked[t.ID] = t
		}
	}
	for _, b := range tasks {
		links, lost, herr := e.heldLinks(b, hist)
		if herr == nil && len(lost) > 0 && e.healHeld(ctx, b, lost) == nil { // stack_held.go: written back from the stack requests
			lost = nil
		}
		if bad := heldBad(lost, herr); histErr == nil || bad != "" {
			e.sayHeldBad(ctx, b, bad, hist)
		}
		if b.CodexNever || len(marked) == 0 {
			continue
		}
		var err error
		if rec, ok := readStack(e.d.Layout.FactoryTaskDir(b.ID)); ok && marked[rec.On].CodexNever {
			_, err = e.stackMark(ctx, b, marked[rec.On])
		} else if i := slices.IndexFunc(links, func(h heldCode) bool { return marked[h.On].CodexNever }); i >= 0 {
			err = e.inheritMark(ctx, b, codeHeldWhy(b, marked[links[i].On], links[i]))
		}
		if err != nil {
			e.log.Warn("codex flag: mark a stacked task never for Codex; tried again next tick", "task", b.ID, "err", err)
		}
	}
}

// pendingStackMerge is rework.json in dir when it sends its task back to
// its writer to merge the base of stack rec (a merge of the base naming
// the task below), not set aside yet: the coding stage passes only once
// that commit is in the task's head (mergeProblem).
func pendingStackMerge(dir string, rec stackRecord) (reworkRecord, bool) {
	rw, ok := readRework(dir)
	return rw, ok && rw.Kind == reworkMergeBase && rw.Stack > 0 && rw.Stack == rec.On
}

// unstack undoes task b's stack (the file's comment), with your input
// recorded: refused for b published or stacked on nothing, and while b's
// writer is in its turn to merge its base (UnstackPlan). held.json stays as
// it is (stack_held.go: stacked once on the task below, linked to it for
// good), a link whose head b's branch tip holds now made sure, and the
// answer names the links; when b's branch tip holds a head of the task
// below, unstacked.json keeps what b keeps. A merge its writer was sent for
// and whose turn ended is set aside (consumeRework): no later turn of b's
// is sent to make it.
func (e *Engine) unstack(ctx context.Context, b registry.Task, surface string) (string, error) {
	if _, err := UnstackPlan(e.d.Layout, b); err != nil {
		return "", err
	}
	dir := e.d.Layout.FactoryTaskDir(b.ID)
	rec, _ := readStack(dir)
	rw, pending := pendingStackMerge(dir, rec)
	hist, err := e.stackHistory(ctx)
	if err != nil {
		e.log.Warn("an unstack: read the stack requests", "task", b.ID, "err", err)
	}
	links, lost, herr := e.heldLinks(b, hist)
	bad := heldBad(lost, herr)
	heads, sure, _ := linkHeads(links, rec.On, false)
	if herr == nil {
		for _, sha := range heads {
			if slices.Contains(sure, sha) {
				continue
			}
			if has, err := e.branchHolds(ctx, b, sha); err == nil && has {
				sure = append(sure, sha)
				if err := e.noteHeld(b.ID, heldCode{On: rec.On, Key: rec.Key, Head: sha, Sure: true}); err != nil {
					e.log.Warn("an unstack: make a link sure", "task", b.ID, "err", err)
				}
			}
		}
	}
	if err := os.Remove(filepath.Join(dir, stackFile)); err != nil {
		return "", err
	}
	kb := TaskKey(b)
	answer := fmt.Sprintf("%s is unstacked from %s: its base is the repository's base again", kb, rec.Key)
	if pending {
		e.consumeRework(b.ID)
		if !slices.Contains(sure, rw.BaseSHA) {
			answer += fmt.Sprintf(", and its writer is not asked again to merge %s's head %s", rec.Key, short(rw.BaseSHA))
		}
	}
	if w := keptWords(b, rec.Key, heads, bad); w != "" {
		answer += "; " + w
	}
	if below, _, _ := e.heldLinks(registry.Task{ID: rec.On}, hist); slices.ContainsFunc(below, func(h heldCode) bool { return h.On == b.ID && h.Above }) {
		answer += "; " + belowWords(rec.Key, b)
	}
	if len(sure) > 0 {
		if err := writeJSON(filepath.Join(dir, unstackedFile), unstackedRecord{On: rec.On, Key: rec.Key, Kept: sure[len(sure)-1],
			At: e.now()}); err != nil {
			e.log.Warn("record what an unstack keeps", "task", b.ID, "err", err)
		}
		shorts := make([]string, 0, len(sure))
		for _, sha := range sure {
			shorts = append(shorts, short(sha))
		}
		answer += fmt.Sprintf("; its branch holds %s's %s %s, so its PR would carry both, and the factory reverts nothing (drop %s, or "+
			"send %s back with a note, to change that)", rec.Key, textx.Plural(len(sure), "head", "heads"), andList(shorts), rec.Key, kb)
	}
	if _, err := e.recordInput(ctx, registry.Input{TaskID: b.ID, Kind: registry.InputDecision, Surface: cmp.Or(surface, "cli"), Stage: b.Stage,
		Text: "unstack from " + rec.Key}); err != nil {
		e.log.Warn("record an unstack", "task", b.ID, "err", err)
	}
	e.event(ctx, b.ID, "stack", registry.PhaseOK, answer)
	e.atCardAgain(ctx, b, "you unstacked it from "+rec.Key)
	e.Kick()
	return answer, nil
}

// stackPass is the pass of stacked task t, at stage st (index i of its
// kind), before its stage runs (the file's comment): the mark of a's Codex
// refusal, the move of its base to a's settled head, the end of the stack
// once a merged, and, past its coding stage with its stage idle, the merge
// of its base into its head. back reports whether the pass ends here: the
// task went back to its coding stage, or the pass marked it never for
// Codex.
func (e *Engine) stackPass(ctx context.Context, t registry.Task, st config.FactoryStage, i int) (back bool, err error) {
	// stack_held.go: a mark since the tick's codexPass of a task whose code
	// t's branch holds, stacked or not, ends the pass as a stack's does.
	if marked, err := e.heldMark(ctx, t); err != nil || marked {
		return marked, err
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	rec, ok := readStack(dir)
	if !ok || (rec.Ended != nil && rec.Ended.Done) || t.State == registry.TaskPublished {
		return false, nil
	}
	e.linkBelow(t, rec)
	a, err := e.reg.TaskByID(ctx, rec.On)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	// A mark of a since the tick's codexPass (a refusal in a's own pass of
	// this tick) marks t, and the pass ends with it: the rest of it would run
	// on t as read before the mark (a round's roles, an agents stage's run
	// rebuilt without quitting its Codex sessions), so t's stage runs at its
	// next pass, read again.
	if marked, err := e.stackMark(ctx, t, a); err != nil || marked {
		return marked, err
	}
	if e.d.Git == nil {
		return false, nil
	}
	if a.State == registry.TaskStopped || a.State == registry.TaskFailed { // dropped: the card names it, and the unstack is yours
		return false, nil
	}
	repo, err := e.factoryRepo(t)
	if err != nil {
		return false, err
	}
	if err := e.stackMoved(ctx, t, a, repo, &rec); err != nil {
		return false, err
	}
	coding, ok := e.writerStage(t)
	if !ok || i <= stageIndex(e.cfg.Factory.Kinds[t.Kind], coding.Name) || st.Type == config.FactoryStageEffect || t.HeadSHA == "" {
		return false, nil
	}
	if idle, err := e.stageIdle(ctx, t, st); err != nil || !idle {
		return false, err
	}
	target, name, err := e.stackTarget(ctx, repo, rec)
	if err != nil || target == "" {
		return false, err
	}
	c, err := e.claimCopy(ctx, t)
	if err != nil {
		return false, err
	}
	has, err := e.d.Git.IsAncestor(ctx, c.Path, target, t.HeadSHA)
	if err != nil {
		return false, err
	}
	if has {
		delete(e.stackWaits, t.ID)
		return false, e.stackHeld(ctx, t, dir, rec, target)
	}
	if w, ok := e.stackWaits[t.ID]; ok && e.now().Before(w.next) { // the copy's guard held the merge: the next try after its backoff
		e.waitOn(ctx, t, waitCopy, w.what)
		return false, heldError{who: waitCopy, what: w.what}
	}
	if err := e.copyIdle(ctx, t); err != nil { // a turn of t's agents in flight in its copy, or you in one of its panes
		if h, ok := errors.AsType[heldError](err); ok {
			e.waitOn(ctx, t, h.who, h.what+" ("+TaskKey(t)+" merges "+name+" then)")
		}
		return false, err
	}
	if st.Type == config.FactoryStageQA { // the task goes back to coding: its QA session ends, as for an answer that changed the plan
		e.endQALogged(ctx, t, "its stack's base moved", qaCutTask)
	}
	return true, e.mergeIntoStacked(ctx, t, c, repo, rec, target, name)
}

// stackMoved records in rec (and stack.json, with an event) what moved
// under stacked task t since: a merged (the stack's end: t's base is the
// repository's again), or a's settled head moved (t's base with it). A
// task a without a settled head now keeps the base t has.
func (e *Engine) stackMoved(ctx context.Context, t, a registry.Task, repo config.FactoryRepo, rec *stackRecord) error {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	if a.State == registry.TaskDone {
		if rec.Ended != nil {
			return nil
		}
		rec.Ended = &stackEnd{At: e.now()}
		if err := writeJSON(filepath.Join(dir, stackFile), rec); err != nil {
			return err
		}
		e.event(ctx, t.ID, "stack", registry.PhaseInfo, fmt.Sprintf("%s merged: %s's base is %s again, which its next pass merges, so its "+
			"card shows %s alone", rec.Key, TaskKey(t), baseOf(repo), TaskKey(t)))
		return nil
	}
	if rec.Ended != nil {
		return nil
	}
	head, why, err := e.settledHead(ctx, a)
	switch {
	case err != nil:
		return err
	case why != "" || head == "" || head == rec.Base:
		return nil
	}
	if err := e.haveSettled(ctx, repo, a, head); err != nil {
		return err
	}
	was := rec.Base
	if rec.Bases = rec.named(); !slices.Contains(rec.Bases, head) { // every base it named stays
		rec.Bases = append(rec.Bases, head)
	}
	// stack_held.go: the new head is linked as it is named, before stack.json
	// names it; a held.json that cannot be read is left as it is (its alert
	// says so, and the stack requests keep t linked to the task below).
	if err := e.noteHeld(t.ID, heldCode{On: rec.On, Key: rec.Key, Head: head}); err != nil {
		e.log.Warn("link a stacked task to its base's new head", "task", t.ID, "err", err)
	}
	rec.Base, rec.Moved = head, e.now()
	if err := writeJSON(filepath.Join(dir, stackFile), rec); err != nil {
		return err
	}
	e.event(ctx, t.ID, "stack", registry.PhaseInfo, fmt.Sprintf("%s's settled head moved from %s to %s: %s merges it at its next pass",
		rec.Key, short(was), short(head), TaskKey(t)))
	return nil
}

// stackTarget is what a stacked task's head must hold now, and its name in
// words: the stack's base, or, once the task it is stacked on merged (the
// stack's end), the commit the base is at on GitHub, fetched to the main
// clone after the read.
func (e *Engine) stackTarget(ctx context.Context, repo config.FactoryRepo, rec stackRecord) (target, name string, err error) {
	if rec.Ended == nil {
		return rec.Base, rec.baseName(), nil
	}
	tip, why, err := e.githubBase(ctx, repo)
	switch {
	case why != "" && err != nil:
		return "", "", fmt.Errorf("%s: %w", why, err)
	case why != "":
		return "", "", errors.New(why)
	}
	if err := e.d.Git.FetchBranch(ctx, repo.MainClone, baseOf(repo)); err != nil {
		return "", "", fmt.Errorf("git cannot fetch origin/%s to read %s: %w", baseOf(repo), tip.name, err)
	}
	return tip.sha, tip.name, nil
}

// stackHeld records that stacked task t's head holds target (rec.Merged,
// and its link to target in held.json made sure), and ends the stack whose
// lower task merged once its head holds the base.
func (e *Engine) stackHeld(ctx context.Context, t registry.Task, dir string, rec stackRecord, target string) error {
	switch {
	case rec.Ended != nil:
		rec.Ended.Done = true
		e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("%s holds the base since %s merged: the stack ended", TaskKey(t), rec.Key))
	case rec.Merged == target:
		return nil
	default:
		if err := e.noteHeld(t.ID, heldCode{On: rec.On, Key: rec.Key, Head: target, Sure: true}); err != nil {
			e.log.Warn("make a stacked task's link to its base sure", "task", t.ID, "err", err)
		}
		rec.Merged = target
	}
	return writeJSON(filepath.Join(dir, stackFile), rec)
}

// mergeIntoStacked merges target (named name) into stacked task t's head in
// copy c (mergeBaseInto): its stack's base, or once the task below merged,
// the repository's.
func (e *Engine) mergeIntoStacked(ctx context.Context, t registry.Task, c Copy, repo config.FactoryRepo, rec stackRecord, target, name string) error {
	stack := int64(0)
	if rec.Ended == nil {
		stack = rec.On
	}
	return e.mergeBaseInto(ctx, t, c, repo, target, name, stack)
}

// mergeBaseInto merges target (named name), a commit of task t's base (of
// the stack on task stack, or of the repository's base for 0), into t's
// head in copy c: a conflict goes to the writer (mergeTheStack), and so does
// a clean merge while the repository has no fixer App to commit it as
// (stackSigner); any other clean merge is the factory's own commit
// (stackMerge), whose checks the coding stage then runs with no writer turn
// (reworkStackMerged, mergedChecks).
func (e *Engine) mergeBaseInto(ctx context.Context, t registry.Task, c Copy, repo config.FactoryRepo, target, name string, stack int64) error {
	bh, err := e.branchHead(ctx, t, c, repo)
	switch {
	case err != nil:
		return err
	case bh.Problem != "":
		return e.stageFailed(ctx, t, needsYou{fmt.Sprintf("%s cannot merge %s: %s", TaskKey(t), name, bh.Problem)})
	case bh.Head != t.HeadSHA:
		return e.headMoved(ctx, t, bh.Head)
	}
	var by *gitx.Signature
	who, noBot := e.stackSigner(t)
	if noBot == "" {
		by = &who
	}
	merge, conflicts, err := e.stackMerge(ctx, t, c, target, name, by)
	if err != nil {
		return err
	}
	delete(e.stackWaits, t.ID)
	if len(conflicts) > 0 || merge == "" {
		return e.stageFailed(ctx, t, e.mergeTheStack(ctx, t, stack, target, name, conflicts, noBot))
	}
	rw := reworkRecord{Kind: reworkStackMerged, Base: name, BaseSHA: target, Head: t.HeadSHA, Moved: merge, Stack: stack, At: e.now()}
	if card, err := ReadReadyCard(e.d.Layout, t.ID); err == nil {
		rw.Card = card.Revision
	}
	return e.backToCoding(ctx, t, rw, liveStates, fmt.Sprintf("the factory merged %s into %s cleanly as %s: its checks run again at the merge, "+
		"with no writer turn", name, t.Branch, short(merge)))
}

// stackSigner is who the factory's own merge of stacked task t's base is
// by, its author and its committer: the bot of the repository's fixer App
// (FactoryFixerFor: the watch's fix_identity; fixerSignature: a dedicated
// App with its bot's user id), as the fix lane's daemon merge signs its
// commit-tree, never your login. The commit is unsigned (gitx.CommitTree),
// and an unsigned commit under your name, beside your signed ones, would not
// be yours. why says why there is none: the merge is then the writer's
// turn, as a merge of the fix lane's is its fixer's without a fixer App.
func (e *Engine) stackSigner(t registry.Task) (who gitx.Signature, why string) {
	if role, ok := e.cfg.FactoryFixerFor(e.cfg.WatchFor(t.Repo)); ok {
		if _, who, app := e.fixerSignature(role.Identity); app {
			return who, ""
		}
	}
	return gitx.Signature{}, "the factory commits a merge of its own only as the repository's fixer App (a [[watch]]'s fix_identity), " +
		"and " + t.Repo + " has none"
}

// stackMerge is the factory's merge of target (named name) into task t's
// head in copy c, a guarded step: the merge-tree and, with who (the
// repository's fixer App's bot: stackSigner), the commit, in a repository
// of the factory's own whose objects are the copy's (IsolatedWrite: no
// attribute, hook or merge driver of the copy's), then the copy's branch
// fast-forwarded to it through the copy's guard, as a claim's steps change
// a copy (Copies.FastForward: a person's agent or process in it holds it,
// a wait: stackCopyHeld). A conflict commits nothing and is returned for
// the writer; so does a clean merge with no who (merge "").
func (e *Engine) stackMerge(ctx context.Context, t registry.Task, c Copy, target, name string, who *gitx.Signature) (merge string,
	conflicts []string, err error) {
	git := e.d.Git
	e.event(ctx, t.ID, "stack", registry.PhaseBegin, fmt.Sprintf("merges %s into %s at %s in %s", name, t.Branch, short(t.HeadSHA), c.Name))
	err = git.IsolatedWrite(ctx, c.Path, func(iso string) error {
		tree, cs, err := git.MergeTree(ctx, iso, t.HeadSHA, target)
		if err != nil || len(cs) > 0 || who == nil {
			conflicts = cs
			return err
		}
		merge, err = git.CommitTree(ctx, iso, tree, []string{t.HeadSHA, target}, fmt.Sprintf("Merge %s into %s", name, t.Branch), *who)
		return err
	})
	if err == nil && merge != "" {
		err = e.d.Copies.FastForward(ctx, t, c, merge)
	}
	switch {
	case err != nil:
		e.event(ctx, t.ID, "stack", registry.PhaseFail, fmt.Sprintf("the merge of %s into %s: %s", name, t.Branch,
			textx.Clip(textx.FirstLine(err.Error()), 300)))
		if what := claimWaitWhat(err); what != "" { // the copy's guard held it
			return "", nil, e.stackCopyHeld(ctx, t, name, what)
		}
		return "", nil, err
	case len(conflicts) > 0:
		e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("%s conflicts with %s in %s: the writer merges it", name, t.Branch,
			textx.Clip(strings.Join(conflicts, ", "), 200)))
		return "", conflicts, nil
	case merge == "":
		e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("%s merges into %s with no conflict, and the factory commits no merge "+
			"without a fixer App: the writer merges it", name, t.Branch))
		return "", nil, nil
	}
	e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("merged %s into %s with no conflict: the head is %s", name, t.Branch, short(merge)))
	return merge, nil, nil
}

// stackCopyHeld is the wait of stacked task t whose merge of its base (named
// name) the copy's guard held (what: claimWaitWhat's words, a person's agent
// or process in the copy, a factory pane in it): the task waits on the copy,
// as a claim the guard holds does, and its next pass tries the merge again
// only after a backoff (claimBackoff, stackWaits), so a hold costs it no
// event each tick.
func (e *Engine) stackCopyHeld(ctx context.Context, t registry.Task, name, what string) error {
	w := e.stackWaits[t.ID]
	w.what, w.tries = what+" ("+TaskKey(t)+" merges "+name+" then)", w.tries+1
	w.next = e.now().Add(claimBackoff(w.tries))
	e.stackWaits[t.ID] = w
	e.waitOn(ctx, t, waitCopy, w.what)
	return heldError{who: waitCopy, what: w.what}
}

// mergeTheStack sends task t back to its coding stage to merge target
// (named name), a commit of its base (the stack's on task stack, or the
// repository's for 0), which conflicts with its head in conflicts, or, with
// none, merges cleanly while the factory has no fixer App to commit it as
// (noBot: stackSigner's why): for a stack the writer's prompt names the
// lower task, its head, the files and both plans, else it is a merge of
// origin/<base>. As mergeTheBase, the same conflict at the same target a
// second time, and maxBaseMerges merges in a row, need you.
func (e *Engine) mergeTheStack(ctx context.Context, t registry.Task, stack int64, target, name string, conflicts []string,
	noBot string) error {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	files := textx.Clip(strings.Join(conflicts, ", "), 200)
	why := fmt.Sprintf("%s conflicts with %s in %s", name, short(t.HeadSHA), files)
	again := fmt.Sprintf("the same conflict with %s in %s, which the writer was sent to merge already", name, files)
	if len(conflicts) == 0 {
		why = fmt.Sprintf("%s merges into %s with no conflict, and %s", name, short(t.HeadSHA), noBot)
		again = why + "; the writer was sent to merge it already"
	}
	or := "unstack the task"
	if stack == 0 {
		or = "drop the task"
	}
	yours := fmt.Sprintf("merge it on %s in the copy (`git merge %s`) and commit it, then `magnum factory retry %d`; or %s",
		t.Branch, target, t.ID, or)
	if _, ok := sameConflict(dir, target, conflicts); ok {
		return needsYou{again + ": " + yours}
	}
	if run := mergeRun(dir); len(run) >= maxBaseMerges { // stage_ready.go: the cap counts every merge in a row; its words say what each was
		source := mergeSource(reworkRecord{Base: name, Stack: stack})
		if stack == 0 {
			source = "origin/" + baseOf(e.cfgRepo(t))
		}
		row := capRow(run, source, t.Branch, files)
		if len(conflicts) == 0 {
			what, _ := runWords(run)
			row = fmt.Sprintf("the writer merged into %s %d times in a row (%s), and now %s", t.Branch, len(run), what, why)
		}
		return needsYou{row + ": " + yours}
	}
	rw := reworkRecord{Kind: reworkMergeBase, Base: name, BaseSHA: target, Conflicts: conflicts, Head: t.HeadSHA, Stack: stack, At: e.now()}
	if stack == 0 {
		rw.Base = "origin/" + baseOf(e.cfgRepo(t))
	}
	if card, err := ReadReadyCard(e.d.Layout, t.ID); err == nil {
		rw.Card = card.Revision
	}
	return e.backToCoding(ctx, t, rw, liveStates, why+": the writer merges it")
}

// cfgRepo is task t's [[factory.repo]], its zero value when none.
func (e *Engine) cfgRepo(t registry.Task) config.FactoryRepo {
	repo, _ := e.cfg.FactoryRepo(t.Repo)
	return repo
}

// mergedChecks is the coding stage of task t, back from a clean merge the
// factory made (rework.json of kind reworkStackMerged, not yet handed to the
// writer), in copy c: the factory's checks run at the merge with no writer
// turn (provenHead). handled reports whether it took the pass and passed
// whether the stage passes: the checks passed at the merge. A failure the
// writer can fix hands it the stage, its first prompt naming the merge and
// the failure (rework.json's Checked); one that is yours needs you.
func (e *Engine) mergedChecks(ctx context.Context, t *registry.Task, c Copy) (handled, passed bool, err error) {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	rw, ok := readRework(dir)
	if !ok || rw.Kind != reworkStackMerged || rw.Checked != "" {
		return false, false, nil
	}
	p, head, pending, err := e.provenHead(ctx, t, c)
	switch {
	case err != nil:
		return true, false, err
	case pending, p == nil && head == "":
		return true, false, nil
	case p == nil:
		e.consumeRework(t.ID)
		if err := e.reg.TransitionTask(ctx, t.ID, []string{t.State}, "", func(u *registry.TaskUpdate) { u.Set("head_sha", head) }); err != nil {
			return true, false, err
		}
		e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("the factory's checks passed at %s, its merge of %s: the coding stage passes "+
			"with no writer turn", short(head), rw.Base))
		return true, true, nil
	case p.operator:
		return true, false, e.stageFailed(ctx, *t, needsYou{p.why})
	}
	rw.Checked = cmp.Or(textx.Clip(oneLine(p.why), 300), "failed")
	if err := writeJSON(filepath.Join(dir, reworkFile), rw); err != nil {
		return true, false, err
	}
	e.event(ctx, t.ID, "stack", registry.PhaseInfo, fmt.Sprintf("the factory's checks failed at %s, its merge of %s: the writer fixes it (%s)",
		short(rw.Moved), rw.Base, rw.Checked))
	return false, false, nil
}

// stackPushRefusal is why your push of stacked task t's card is refused
// ("" for none): the task a it is stacked on was dropped; it merged, or
// its settled head moved since the card (card.Stack), when t's next pass
// merges first and draws the card again; or it is not pushed yet.
func (e *Engine) stackPushRefusal(ctx context.Context, t registry.Task, card ReadyCardFile) (string, error) {
	rec, ok := e.stackOf(t.ID)
	if !ok {
		return "", nil
	}
	a, err := e.reg.TaskByID(ctx, rec.On)
	if err != nil {
		return "", err
	}
	switch a.State {
	case registry.TaskStopped, registry.TaskFailed:
		return fmt.Sprintf("%s was dropped: unstack %s (s on its task card) to push it alone", TaskKey(a), TaskKey(t)), nil
	case registry.TaskDone:
		e.redraw(ctx, t, TaskKey(a)+" merged")
		return fmt.Sprintf("%s merged: %s merges the repository's base first, and the card is drawn again", TaskKey(a), TaskKey(t)), nil
	}
	head, why, err := e.settledHead(ctx, a)
	switch {
	case err != nil:
		return "", err
	case why == "" && (card.Stack == nil || head != card.Stack.Head):
		e.redraw(ctx, t, TaskKey(a)+"'s head moved since the card")
		return fmt.Sprintf("%s's head moved to %s since the card: %s merges it first, and the card is drawn again", TaskKey(a), short(head),
			TaskKey(t)), nil
	}
	if why := e.stackGapRefusal(ctx, t, a, &rec); why != "" { // stack_base.go: a holds the base t's branch holds first
		return why, nil
	}
	if a.PRNumber == 0 {
		return pushedWait(a), nil
	}
	return "", nil
}

// CardStack is the stack a ready card was drawn on: the task it is stacked
// on (its id and key), that task's settled head the change starts from,
// and its PR's number then (0 before it is pushed).
type CardStack struct {
	Task int64  `json:"task"`
	Key  string `json:"key"`
	Head string `json:"head"`
	PR   int    `json:"pr,omitempty"`
}

// cardStack is the stack of task t's card now, nil for none.
func (e *Engine) cardStack(ctx context.Context, t registry.Task) *CardStack {
	rec, ok := e.stackOf(t.ID)
	if !ok {
		return nil
	}
	cs := &CardStack{Task: rec.On, Key: rec.Key, Head: rec.Base}
	if a, err := e.reg.TaskByID(ctx, rec.On); err == nil {
		cs.PR = a.PRNumber
	}
	return cs
}

// stackPublish sets publish pub of stacked task t on the task it is
// stacked on: its PR's base is that task's PR's branch, and its body
// pr-body.md with the stack line appended (pr-body-stack.md, so the body the
// card showed and hashed stays as it was). Refused, the task needs you:
// the lower task is not pushed.
func (e *Engine) stackPublish(ctx context.Context, t registry.Task, pub *publishing) (string, error) {
	rec, ok := e.stackOf(t.ID)
	if !ok {
		return "", nil
	}
	a, err := e.reg.TaskByID(ctx, rec.On)
	if err != nil {
		return "", err
	}
	if a.PRNumber == 0 || a.State == registry.TaskStopped || a.State == registry.TaskFailed {
		return "nothing is pushed: " + pushedWait(a), nil
	}
	if why := e.stackGapRefusal(ctx, t, a, &rec); why != "" { // stack_base.go: checked again at the publish
		return "nothing is pushed: " + why, nil
	}
	link, err := e.reg.LinkedPR(ctx, a.ID)
	if err != nil {
		return "", err
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	b, err := os.ReadFile(filepath.Join(dir, prBodyFile))
	if err != nil {
		return "", err
	}
	body := strings.TrimRight(string(b), "\n") + "\n\n" + stackLine(a.PRNumber) + "\n"
	path := filepath.Join(dir, prBodyStackFile)
	if err := fsx.WriteFileAtomic(path, []byte(body), 0o600); err != nil {
		return "", err
	}
	pub.base, pub.body = cmp.Or(link.Branch, a.RemoteBranch, a.Branch), path
	return "", nil
}

// prBodyStackFile is the body a stacked task's PR opens with: pr-body.md
// and the stack line.
const prBodyStackFile = "pr-body-stack.md"

// stackRetryEvery is how often the factory tries again the merge of the
// base of a published stacked task whose lower task merged, when the try
// before did not queue it.
const stackRetryEvery = 10 * time.Minute

// followStacks follows the published tasks stacked on another (the file's
// comment; a mark of the lower task's Codex refusal reaches them at the
// tick's codexPass, markStacked): once it merged, each one's PR is read on
// GitHub, retargeted to the base when GitHub did not (`gh pr edit --base`,
// as your login, which opened it, the stack line out of its body in the
// same edit: retargetPR), its stack line taken out of its body alone when
// GitHub did (dropStackLine), and its merge of the base queued as a
// merge-only fix loop
// (mergeParent), whose clean merge needs no y: the fix loop's parent merge
// pushes a clean merge without one. A loop that cannot be queued (the
// factory's fixes off for the PR, magnum's registry not yet at the new
// base) is said once, with the key that merges it, and tried again.
func (e *Engine) followStacks(ctx context.Context, tasks []registry.Task) {
	for _, t := range tasks {
		if t.State != registry.TaskPublished || t.PRNumber == 0 {
			continue
		}
		dir := e.d.Layout.FactoryTaskDir(t.ID)
		rec, ok := readStack(dir)
		if !ok || rec.Ended.settled() {
			continue
		}
		a, err := e.reg.TaskByID(ctx, rec.On)
		if err != nil || a.State != registry.TaskDone || e.d.GitHub == nil {
			continue
		}
		if err := e.retargetStacked(ctx, t, a, &rec); err != nil {
			e.log.Warn("follow a stacked task's PR after its lower task merged", "task", t.ID, "err", err)
		}
		if err := writeJSON(filepath.Join(dir, stackFile), rec); err != nil {
			e.log.Warn("record a stacked task's end", "task", t.ID, "err", err)
		}
	}
}

// retargetStacked is followStacks for published task t, whose stack rec's
// lower task a merged: rec.Ended records each step, so a step done is not
// done again.
func (e *Engine) retargetStacked(ctx context.Context, t, a registry.Task, rec *stackRecord) error {
	repo, err := e.factoryRepo(t)
	if err != nil {
		return err
	}
	if rec.Ended == nil {
		rec.Ended = &stackEnd{At: e.now()}
	}
	end, base, ref := rec.Ended, baseOf(repo), PRRef{Repo: t.Repo, Number: t.PRNumber}
	if end.Retarget == "" {
		v, err := e.d.GitHub.ViewPR(ctx, t.Repo, t.PRNumber)
		if err != nil {
			return err
		}
		switch v.Base {
		case base: // recorded first: the stack line's own step below never holds the merge of the base
			end.Retarget = "github"
			e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("%s merged and GitHub retargeted #%d to %s", rec.Key, t.PRNumber, base))
		default:
			by, err := e.retargetPR(ctx, t, a, rec.Key, v.Base, base)
			if err != nil {
				return err
			}
			end.Retarget = by
		}
	}
	if end.Retarget == "github" && end.Line == "" {
		e.stackLineStep(ctx, t, a, rec.Key, end)
	}
	if end.Done || end.Merge != "" && (end.Tried.IsZero() || e.now().Sub(end.Tried) < stackRetryEvery) {
		return nil
	}
	if e.d.Fixes == nil {
		end.Merge, end.Done = "this factory daemon runs no fix loops: P on its row merges "+base+" into it", true
		return nil
	}
	if ci, err := e.d.Fixes.FixCI(ctx, ref, nil); err == nil && ci.Found && store.Deref(ci.PR.BaseRef) != base {
		return nil // magnum's registry reads the new base at its next poll: the merge waits for it
	}
	end.Tried = e.now()
	// The merge-parent request's own path, unbound as `--yes` is: [factory] fix
	// off refuses it, and the fix lane's worker queues it.
	p := MergeParentPayload{PRRef: ref, Surface: "stack"}
	res, err := e.boundRequest(ctx, ReqMergeParent, ref, false, nil, false, func(w PRWorker) (string, error) { return w.MergeParent(ctx, p) })
	switch {
	case err == nil:
		end.Merge, end.Done, end.Tried = res, true, time.Time{}
		e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("%s merged: %s", rec.Key, res))
	case strings.HasPrefix(err.Error(), "nothing to merge"):
		end.Merge, end.Done, end.Tried = err.Error(), true, time.Time{}
	default:
		first := end.Merge == ""
		end.Merge = textx.Clip(textx.FirstLine(err.Error()), 300)
		if first {
			e.alert(ctx, t.ID, fmt.Sprintf("%s: %s merged, and the factory could not queue the merge of %s into #%d: %s; P on its row merges it",
				TaskKey(t), rec.Key, base, t.PRNumber, end.Merge))
		}
	}
	return nil
}

// prBodyRetargetFile is the body a stacked task's PR takes once the task
// below it merged, at the factory's retarget or after GitHub's: the PR's
// body on GitHub without the stack line.
const prBodyRetargetFile = "pr-body-retarget.md"

// retargetPR retargets published task t's PR, which still targets from, to
// base once the task a it is stacked on (key) merged, as your login, which
// opened it (the operator's answer of 2026-11-26): one edit (EditPRBase)
// that also takes the stack line naming a's PR out of the PR's body, read on
// GitHub first, every other byte of it kept (withoutStackLine,
// pr-body-retarget.md); a body without the line is left as it is. by is
// who retargeted it, for the stack's end.
func (e *Engine) retargetPR(ctx context.Context, t, a registry.Task, key, from, base string) (by string, err error) {
	login, err := e.prLogin(t)
	if err != nil {
		return "", err
	}
	body, err := e.d.GitHub.PRBody(ctx, t.Repo, t.PRNumber)
	if err != nil {
		return "", err
	}
	file, also := "", ""
	if kept, ok := withoutStackLine(body, a.PRNumber); ok {
		file, also = filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), prBodyRetargetFile), ", the stack line out of its body"
		if err := fsx.WriteFileAtomic(file, []byte(kept), 0o600); err != nil {
			return "", err
		}
	}
	e.event(ctx, t.ID, "stack", registry.PhaseBegin, fmt.Sprintf("%s merged and #%d still targets %s: the factory retargets it to %s as %s%s",
		key, t.PRNumber, from, base, login, also))
	if err := e.d.GitHub.EditPRBase(ctx, t.Repo, t.PRNumber, base, file); err != nil {
		e.event(ctx, t.ID, "stack", registry.PhaseFail, fmt.Sprintf("the retarget of #%d to %s: %s", t.PRNumber, base,
			textx.Clip(textx.FirstLine(err.Error()), 300)))
		return "", err
	}
	e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("retargeted #%d to %s as %s%s", t.PRNumber, base, login, also))
	return "factory as " + login, nil
}

// stackLineAlertAfter is how many failures in a row of the stack line's step
// after GitHub's own retarget raise an alert.
const stackLineAlertAfter = 3

// stackLineStep is the stack line's own step after GitHub retargeted
// published task t's PR itself, once task a (key) below it merged: the line
// out of the body (dropStackLine), recorded in end.Line. A failure (a body
// that cannot be read, an edit GitHub refuses) holds nothing else, B's
// merge of the base above all: it is tried again after a backoff
// (claimBackoff, from a minute up to five: end.LineNext), and the
// stackLineAlertAfter-th failure in a row raises an alert.
func (e *Engine) stackLineStep(ctx context.Context, t, a registry.Task, key string, end *stackEnd) {
	if !end.LineNext.IsZero() && e.now().Before(end.LineNext) {
		return
	}
	done, err := e.dropStackLine(ctx, t, a)
	if err == nil {
		end.Line, end.LineTries, end.LineNext = done, 0, time.Time{}
		return
	}
	end.LineTries++
	end.LineNext = e.now().Add(claimBackoff(end.LineTries))
	why := textx.Clip(textx.FirstLine(err.Error()), 300)
	e.event(ctx, t.ID, "stack", registry.PhaseFail, fmt.Sprintf("the stack line out of #%d's body (%s merged): %s; tried again at %s", t.PRNumber,
		key, why, clock(end.LineNext)))
	if end.LineTries == stackLineAlertAfter {
		e.alert(ctx, t.ID, fmt.Sprintf("%s: the factory could not take the stack line \"%s\" out of #%d's body %d times in a row: %s; edit "+
			"the body on GitHub, and the factory sees the line gone at its next try", TaskKey(t), stackLine(a.PRNumber), t.PRNumber,
			end.LineTries, why))
	}
}

// dropStackLine takes the stack line naming the PR of task a, the task
// below it that merged, out of the body of published task t's PR that
// GitHub retargeted itself (a's branch deleted after its merge): the body
// is read on GitHub, and when the line is there (withoutStackLine) one
// body-only edit (EditPRBody, pr-body-retarget.md) sets it with every other
// byte kept, as your login, which opened the PR (the operator's answer of
// 2026-11-26); a body without it is left as it is. done says what it did,
// with an event when it took the line out.
func (e *Engine) dropStackLine(ctx context.Context, t, a registry.Task) (done string, err error) {
	login, err := e.prLogin(t)
	if err != nil {
		return "", err
	}
	body, err := e.d.GitHub.PRBody(ctx, t.Repo, t.PRNumber)
	if err != nil {
		return "", err
	}
	kept, ok := withoutStackLine(body, a.PRNumber)
	if !ok {
		return "none in the body", nil
	}
	file := filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), prBodyRetargetFile)
	if err := fsx.WriteFileAtomic(file, []byte(kept), 0o600); err != nil {
		return "", err
	}
	if err := e.d.GitHub.EditPRBody(ctx, t.Repo, t.PRNumber, file); err != nil {
		return "", err
	}
	e.event(ctx, t.ID, "stack", registry.PhaseOK, fmt.Sprintf("took the stack line out of #%d's body as %s", t.PRNumber, login))
	return "taken out as " + login, nil
}

// withoutStackLine is body without the line that names PR pr as the stack's
// (stackLine, a line of its own, its line ending \n or \r\n) and the blank
// line the publish put before it, every other byte kept; ok is false, and
// body is as it was, when no line of it is the stack line.
func withoutStackLine(body string, pr int) (kept string, ok bool) {
	want := stackLine(pr)
	lines := strings.SplitAfter(body, "\n")
	for i, l := range lines {
		if strings.TrimRight(l, "\r\n") != want {
			continue
		}
		from := i
		if i > 0 && strings.TrimRight(lines[i-1], "\r\n") == "" {
			from = i - 1
		}
		return strings.Join(lines[:from], "") + strings.Join(lines[i+1:], ""), true
	}
	return body, false
}

package factory

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/slots"
)

// The stack's changes: Credit#points is A's change (the rig's fix: 10),
// noteRB and noteSpec a change of B's that does not touch it, twentyRB a
// change of B's to the same line (20), which conflicts with A's.
const (
	noteRB      = "class Note\nend\n"
	noteSpec    = "expect: class Note in app/notes.rb\n"
	twentySpec  = "expect: 20 in app/credit.rb\n"
	resolvedSum = "    10 + 20\n"
)

var twentyRB = strings.Replace(creditRB, "    0\n", "    20\n", 1)

// newStackRig is the ready rig of a repository whose watch names a fixer
// App (fix_identity), as whose bot the factory commits its own merge of a
// stacked task's base (stackSigner), and whose copies' fast-forward moves
// the copy's branch with git.
func newStackRig(t *testing.T) *readyRig {
	t.Helper()
	r := newReadyRig(t)
	r.cfg.Identities = append(r.cfg.Identities,
		config.Identity{Name: "fixer-app", Kind: "app", Login: "fixer-app[bot]", AppID: 5, UserID: 99, TokenRepositories: []string{"shop"}})
	r.cfg.Watches[0].FixIdentity = "fixer-app"
	git := r.e.d.Git
	r.copies.mu.Lock()
	r.copies.ff = func(ctx context.Context, c Copy, sha string) error { return git.FastForward(ctx, c.Path, sha) }
	r.copies.mu.Unlock()
	return r
}

// FastForward records the fast-forward of copy c's branch to sha, answers
// the next of ffErrs, and else moves the branch with ff.
func (f *fakeCopies) FastForward(ctx context.Context, _ registry.Task, c Copy, sha string) error {
	f.mu.Lock()
	f.ffs = append(f.ffs, c.Name+" "+sha)
	var err error
	if len(f.ffErrs) > 0 {
		err, f.ffErrs = f.ffErrs[0], f.ffErrs[1:]
	}
	ff := f.ff
	f.mu.Unlock()
	switch {
	case err != nil:
		return err
	case ff == nil:
		return errors.New("this rig moves no branch")
	}
	return ff(ctx, c, sha)
}

// fastForwards are the fast-forwards the fake copies were asked for.
func (f *fakeCopies) fastForwards() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ffs)
}

// toCardWith takes task b, at its coding stage with its branch in the copy,
// to its ready card with the writer's commit of files and proof.json naming
// spec: the task waits on you there; head is the commit.
func (r *readyRig) toCardWith(task registry.Task, plan string, files map[string]string, spec string) string {
	r.t.Helper()
	r.taskFile(task.ID, reportFile, planReport(plan, "spec/models/"))
	r.taskFile(task.ID, acceptanceFile, acceptanceJSON)
	r.startStage(task)
	head := r.commit(task.JiraKey+" its change", files)
	r.taskFile(task.ID, proofFile, `{"specs": ["`+spec+`"]}`)
	r.ended(task, "fx-writer")
	r.toBody(task)
	if got := r.reload(task.ID); got.Stage != "ready" || got.State != registry.TaskNeedsYou {
		r.t.Fatalf("%s %s at %s waits %q, want its ready card", task.JiraKey, got.State, got.Stage, got.WaitsWhat)
	}
	return head
}

// stackPair takes task A (key a, the rig's fix of Credit#points) to its
// ready card, then task B (key b, on a branch of its own from
// origin/master) with files to its own: both wait on you at their cards.
func (r *readyRig) stackPair(a, b, plan string, files map[string]string, spec string) (ta, tb registry.Task, aHead, bHead string) {
	r.t.Helper()
	ta, aHead = r.toCard(a)
	tb = r.codingTask(b, "bug")
	bHead = r.toCardWith(tb, plan, files, spec)
	return r.reload(ta.ID), r.reload(tb.ID), aHead, bHead
}

// stack asks the stack of task b on task a, as the screen's s sends it;
// the request as it ended.
func (r *readyRig) stack(b, a registry.Task) registry.Request {
	r.t.Helper()
	return r.ask(ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"})
}

// stackOfTask is task id's stack.json.
func (r *readyRig) stackOfTask(id int64) stackRecord {
	r.t.Helper()
	rec, ok := readStack(r.layout.FactoryTaskDir(id))
	if !ok {
		r.t.Fatalf("task %d has no stack.json", id)
	}
	return rec
}

// parents are the parents of commit sha in the copy.
func (r *readyRig) parents(sha string) []string {
	r.t.Helper()
	return strings.Fields(r.git(r.copyDir, "rev-list", "--parents", "-n", "1", sha))[1:]
}

// toStackedCard runs stacked task b, back at work after its stack, to its
// next ready card: the factory's merge, its checks, its local review and
// the judge's PR body (its turn ended here).
func (r *readyRig) toStackedCard(b registry.Task) {
	r.t.Helper()
	r.toBodyAfter(b, len(r.rt.promptsTo("fx-judge")))
	if got := r.reload(b.ID); got.Stage != "ready" || got.State != registry.TaskNeedsYou {
		r.t.Fatalf("%s %s at %s waits %q, want its ready card again", b.JiraKey, got.State, got.Stage, got.WaitsWhat)
	}
}

// Stacking B on A sets B's base to A's settled head for every reader: at
// B's next pass the factory merges A's reviewed head into B's branch
// itself, with no writer turn (a clean merge: the factory's own commit,
// head first, A's head second), the factory's proof and precheck run at
// the merge, its local review gets no round (the base merge's check, its
// trusted second parent A's head from stack.json), and B's next card shows
// B's change alone, from A's head, with the stack named.
func TestAStackedTaskMergesTheTaskBelowCleanlyWithNoWriterTurnAndNoRound(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, bHead := r.stackPair("PR-12500", "PR-12501", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	writer, rounds := len(r.rt.promptsTo("fx-writer")), len(r.rv.calls())

	if q := r.stack(b, a); q.State != registry.RequestDone || !strings.Contains(q.Result, "PR-12501 is stacked on PR-12500 at "+short(aHead)) {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	if rec := r.stackOfTask(b.ID); rec.On != a.ID || rec.Base != aHead || rec.Key != "PR-12500" || rec.Branch != a.Branch {
		t.Fatalf("stack.json %+v, want B on A at A's card head %s", rec, short(aHead))
	}
	if got := r.reload(b.ID); got.State != registry.TaskActive {
		t.Fatalf("B %s waits %q, want it back at work: its base changed under its card", got.State, got.WaitsWhat)
	}
	r.toStackedCard(b)

	got := r.reload(b.ID)
	if ps := r.parents(got.HeadSHA); !slices.Equal(ps, []string{bHead, aHead}) {
		t.Fatalf("B's head %s has parents %v, want the factory's merge of A's head %s into B's %s", short(got.HeadSHA), ps, short(aHead),
			short(bHead))
	}
	if n := len(r.rt.promptsTo("fx-writer")); n != writer {
		t.Fatalf("the writer got %d prompts more: a clean merge is the factory's, no writer turn", n-writer)
	}
	if calls := r.rv.calls(); len(calls) != rounds {
		t.Fatalf("local rounds %d after the merge, want none: a clean merge of the base gets no round", len(calls)-rounds)
	}
	sum := r.summaryOf(b.ID)
	if sum.Head != got.HeadSHA || sum.BaseMerge == nil || sum.BaseMerge.Kind != mergeClean || sum.BaseMerge.BaseSHA != aHead {
		t.Fatalf("review-summary.json %+v (base merge %+v), want the review carried to the clean merge of A's head", sum, sum.BaseMerge)
	}
	var proof Proof
	if err := json.Unmarshal([]byte(r.readTask(b.ID, factoryProofFile)), &proof); err != nil || !proof.Holds(got.HeadSHA) || proof.BaseSHA != aHead {
		t.Fatalf("the factory's proof %+v (%v), want it at the merge, its base run on A's head %s", proof, err, short(aHead))
	}
	c := r.card(b.ID)
	files := slices.Collect(func(yield func(string) bool) {
		for _, f := range c.Files {
			if !yield(f.Path) {
				return
			}
		}
	})
	if c.Head != got.HeadSHA || c.Base != aHead || !slices.Equal(files, []string{"app/notes.rb", "spec/models/notes_spec.rb"}) {
		t.Fatalf("B's card at %s from %s with %v, want B's change alone from A's head %s", short(c.Head), short(c.Base), files, short(aHead))
	}
	if c.Commits != 2 { // B's change and the factory's merge, counted from A's head (cardBaseOf, through changeStart's callback)
		t.Fatalf("B's card counts %d commits, want 2 from A's head %s", c.Commits, short(aHead))
	}
	if c.Stack == nil || c.Stack.Task != a.ID || c.Stack.Head != aHead {
		t.Fatalf("the card's stack %+v, want A at %s", c.Stack, short(aHead))
	}
	if !slices.ContainsFunc(r.events(b.ID, "stack"), func(ev registry.Event) bool {
		return ev.Phase == registry.PhaseOK && strings.Contains(ev.Text, "merged PR-12500's head "+short(aHead)) && strings.Contains(ev.Text, "no conflict")
	}) {
		t.Fatalf("stack events %+v, want the merge's ok", r.events(b.ID, "stack"))
	}
}

// A conflict of A's head with B's goes to B's writer as a coding turn whose
// prompt names A's key and its reviewed head to merge (never its branch),
// the conflicted files, and both plans; the factory commits nothing. The
// writer's resolved merge then gets the narrow round (the judge alone on
// its remerge diff), not a full one: the merge check's trusted second
// parent is A's head from stack.json.
func TestAStackedTasksConflictWithTheTaskBelowGoesToItsWriterAndANarrowRound(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, bHead := r.stackPair("PR-12502", "PR-12503", "app/credit.rb",
		map[string]string{"app/credit.rb": twentyRB, "spec/models/credit_twenty_spec.rb": twentySpec}, "spec/models/credit_twenty_spec.rb")
	writer, rounds := len(r.rt.promptsTo("fx-writer")), len(r.rv.calls())
	if q := r.stack(b, a); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	r.run(4, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	got := r.reload(b.ID)
	if got.Stage != "coding" || r.git(r.copyDir, "rev-parse", "HEAD") != bHead {
		t.Fatalf("B %s at %s, its copy at %s: want its writer's merge turn, nothing committed by the factory", got.State, got.Stage,
			short(r.git(r.copyDir, "rev-parse", "HEAD")))
	}
	ps := r.rt.promptsTo("fx-writer")
	if len(ps) != writer+1 {
		t.Fatalf("the writer got %d prompts, want its merge turn", len(ps)-writer)
	}
	text := ps[len(ps)-1].Text
	for _, want := range []string{"stacked on PR-12502", "`git merge " + aHead + "`", "`app/credit.rb`", "never its branch",
		r.layout.FactoryTaskDir(b.ID) + "/" + reportFile, r.layout.FactoryTaskDir(a.ID) + "/" + reportFile, "starts at " + aHead} {
		if !strings.Contains(text, want) {
			t.Fatalf("the merge turn's prompt lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "origin/master moved") {
		t.Fatalf("the merge turn names origin/master:\n%s", text)
	}
	// The writer merges A's head and resolves the conflict so that both hold.
	r.clock.Add(time.Minute)
	r.gitOut(r.copyDir, "merge", "--quiet", "--no-commit", "--no-ff", aHead)
	r.write(r.copyDir, "app/credit.rb", strings.Replace(creditRB, "    0\n", resolvedSum, 1))
	r.git(r.copyDir, "add", "-A")
	r.git(r.copyDir, "commit", "--quiet", "--no-edit")
	merged := r.git(r.copyDir, "rev-parse", "HEAD")
	r.taskFile(b.ID, proofFile, `{"specs": ["spec/models/credit_twenty_spec.rb"]}`)
	r.ended(b, "fx-writer")
	r.toStackedCard(b)

	calls := r.rv.calls()
	if len(calls) != rounds+1 {
		t.Fatalf("local rounds %d after the merge, want the narrow one", len(calls)-rounds)
	}
	if n := calls[len(calls)-1]; n.HeadSHA != merged || !n.Remerge || !slices.Equal(n.Roles, []string{r.judgeOf()}) || n.BaseSHA != aHead {
		t.Fatalf("the round at the merge %+v, want the judge %s alone on its remerge diff, from A's head", n, r.judgeOf())
	}
	if sum := r.summaryOf(b.ID); sum.BaseMerge == nil || sum.BaseMerge.Kind != mergeNarrow || sum.BaseMerge.BaseSHA != aHead {
		t.Fatalf("review-summary.json's base merge %+v, want the narrow round of A's head", sum.BaseMerge)
	}
	if c := r.card(b.ID); c.Head != merged || c.Base != aHead {
		t.Fatalf("B's card at %s from %s, want the merge from A's head", short(c.Head), short(c.Base))
	}
}

// The factory's own merge of a stacked task's base is the commit of the
// repository's fixer App's bot, its author and its committer, as the fix
// lane's daemon merge is, never your login: the commit is unsigned, and an
// unsigned commit under your name, beside your signed ones, would not be
// yours.
func TestTheFactorysStackMergeIsTheFixerAppsCommit(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, bHead := r.stackPair("PR-12508", "PR-12509", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)

	head := r.reload(b.ID).HeadSHA
	if ps := r.parents(head); !slices.Equal(ps, []string{bHead, aHead}) {
		t.Fatalf("B's head %s has parents %v, want the factory's merge of A's head", short(head), ps)
	}
	bot := "fixer-app[bot] <" + fixerAppEmail + ">"
	if who := r.git(r.copyDir, "log", "-1", "--format=%an <%ae>|%cn <%ce>", head); who != bot+"|"+bot {
		t.Fatalf("the merge's author|committer %q, want the fixer App's bot %s as both", who, bot)
	}
}

// With no fixer App to commit it as (the watch names no fix_identity), the
// factory commits no merge of its own: a stacked task's clean merge of its
// base is its writer's turn, whose prompt names the commit to merge, never
// its branch, and that it merges with no conflict; the writer's merge, git's
// own, gets no local round, and the card shows B's change from A's head.
func TestWithNoFixerAppAStackedTasksCleanMergeIsItsWritersTurn(t *testing.T) {
	r := newReadyRig(t)
	a, b, aHead, bHead := r.stackPair("PR-12510", "PR-12511", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	writer, rounds := len(r.rt.promptsTo("fx-writer")), len(r.rv.calls())
	if q := r.stack(b, a); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	r.run(4, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	if got := r.reload(b.ID); got.Stage != "coding" || r.git(r.copyDir, "rev-parse", "HEAD") != bHead {
		t.Fatalf("B %s at %s, its copy at %s: want its writer's merge turn, nothing committed by the factory", got.State, got.Stage,
			short(r.git(r.copyDir, "rev-parse", "HEAD")))
	}
	ps := r.rt.promptsTo("fx-writer")
	if len(ps) != writer+1 {
		t.Fatalf("the writer got %d prompts, want its merge turn", len(ps)-writer)
	}
	text := ps[len(ps)-1].Text
	for _, want := range []string{"stacked on PR-12510", "`git merge " + aHead + "`", "with no conflict", "only as the repository's fixer App",
		"never its branch", "starts at " + aHead} {
		if !strings.Contains(text, want) {
			t.Fatalf("the merge turn's prompt lacks %q:\n%s", want, text)
		}
	}
	r.clock.Add(time.Minute)
	r.gitOut(r.copyDir, "merge", "--quiet", "--no-edit", aHead)
	merged := r.git(r.copyDir, "rev-parse", "HEAD")
	r.taskFile(b.ID, proofFile, `{"specs": ["spec/models/notes_spec.rb"]}`)
	r.ended(b, "fx-writer")
	r.toStackedCard(b)
	if calls := r.rv.calls(); len(calls) != rounds {
		t.Fatalf("local rounds %d after the writer's clean merge, want none", len(calls)-rounds)
	}
	if c := r.card(b.ID); c.Head != merged || c.Base != aHead {
		t.Fatalf("B's card at %s from %s, want the writer's merge from A's head", short(c.Head), short(c.Base))
	}
}

// The stack's merge changes B's copy only as a claim's steps change a copy:
// while B's copy is at work (a turn of B's agents in flight there, or you
// in one of B's panes: copyIdle) or the copy's guard holds it (a person's
// process in it: Copies.FastForward), the merge waits, naming what holds it
// and the merge it holds, and B's branch stays where it is; a hold of the
// guard is tried again only after its backoff. Once that ends, the merge
// goes on.
func TestAStackedTasksMergeWaitsWhileItsCopyIsAtWorkOrHeld(t *testing.T) {
	const console = "bin/rails console (pid 77) in factory1"
	for _, tc := range []struct {
		name, who, wait string
		hold, lift      func(r *readyRig)
		tries           int // the fast-forwards asked while it waits
	}{
		{"a turn in flight", waitAgent, "the fx-writer agent works in the copy",
			func(r *readyRig) { r.rt.setAtWork("fx-writer") }, func(r *readyRig) { r.rt.setAtWork("") }, 0},
		{"you in the pane", waitAgent, "you're in the fx-writer pane",
			func(r *readyRig) { r.rt.setOperatorIn("fx-writer") }, func(r *readyRig) { r.rt.setOperatorIn("") }, 0},
		{"a person's process", waitCopy, "held: " + slots.HoldForegroundProcess + ": " + console,
			func(r *readyRig) {
				r.copies.mu.Lock()
				r.copies.ffErrs = []error{slots.ErrHold{Reason: slots.HoldForegroundProcess, Detail: console}}
				r.copies.mu.Unlock()
			}, func(r *readyRig) { r.clock.Add(2 * time.Minute) }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStackRig(t)
			a, b, aHead, bHead := r.stackPair("PR-12516", "PR-12517", "app/notes.rb",
				map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
			tc.hold(r)
			if q := r.stack(b, a); q.State != registry.RequestDone {
				t.Fatalf("the stack request: %s %q", q.State, q.Result)
			}
			r.run(3, nil)
			got := r.reload(b.ID)
			if got.WaitsWho != tc.who || !strings.HasPrefix(got.WaitsWhat, tc.wait) ||
				!strings.HasSuffix(got.WaitsWhat, "(PR-12517 merges PR-12516's head "+short(aHead)+" then)") {
				t.Fatalf("B waits %q: %q, want %s: %s naming the merge it holds", got.WaitsWho, got.WaitsWhat, tc.who, tc.wait)
			}
			if head := r.git(r.copyDir, "rev-parse", "HEAD"); head != bHead || got.HeadSHA != bHead {
				t.Fatalf("B's copy at %s (head %s) while it waits, want its branch kept at %s", short(head), short(got.HeadSHA), short(bHead))
			}
			if ffs := r.copies.fastForwards(); len(ffs) != tc.tries {
				t.Fatalf("fast-forwards %v while it waits, want %d", ffs, tc.tries)
			}

			tc.lift(r)
			r.toStackedCard(b)
			if ps := r.parents(r.reload(b.ID).HeadSHA); !slices.Equal(ps, []string{bHead, aHead}) {
				t.Fatalf("B's head has parents %v, want the factory's merge of A's head once nothing holds it", ps)
			}
		})
	}
}

// B's push waits for A's PR, with words, and once A is published B's PR
// opens on A's branch, its body ending with the stack line in magnum's
// words; the card's body (pr-body.md, which the card hashed) stays as it
// was.
func TestAStackedTasksPushWaitsForTheTaskBelowThenOpensOnItsBranch(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12504", "PR-12505", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)

	if q := r.decideOn(b.ID, r.card(b.ID), ChoicePush, "", ""); q.State != registry.RequestFailed ||
		q.Result != "waits for PR-12504 to be pushed: it is stacked on it" {
		t.Fatalf("B's push before A's: %s %q", q.State, q.Result)
	}
	if n := len(r.gh.createCalls()); n != 0 {
		t.Fatalf("%d PRs opened, want none", n)
	}
	r.git(r.copyDir, "switch", "--quiet", a.Branch) // the rig's one copy is A's while A publishes, as A's own copy would be
	if q := r.decideOn(a.ID, r.card(a.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("A's push: %s %q", q.State, q.Result)
	}
	pa := r.published(a.ID)
	r.git(r.copyDir, "switch", "--quiet", b.Branch)
	if pa.State != registry.TaskPublished || r.remoteHead(pa.RemoteBranch) != aHead {
		t.Fatalf("A %s (%q), its branch on origin at %s; want it published at %s", pa.State, pa.WaitsWhat, short(r.remoteHead(pa.RemoteBranch)),
			short(aHead))
	}
	if q := r.decideOn(b.ID, r.card(b.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("B's push after A's: %s %q", q.State, q.Result)
	}
	pb := r.published(b.ID)
	creates := r.gh.createCalls()
	if pb.State != registry.TaskPublished || len(creates) != 2 {
		t.Fatalf("B %s waits %q with %d PRs opened, want it published", pb.State, pb.WaitsWhat, len(creates))
	}
	cb := creates[1]
	if cb.base != pa.RemoteBranch || !strings.HasSuffix(cb.body, "\n\nStacked on #"+strconv.Itoa(pa.PRNumber)+"; review that first.\n") ||
		!strings.HasPrefix(cb.body, strings.TrimRight(prBodyDraft, "\n")) {
		t.Fatalf("B's PR opened on %q with body %q; want A's branch %s and the stack line naming #%d", cb.base, cb.body, pa.RemoteBranch,
			pa.PRNumber)
	}
	if body := r.readTask(b.ID, prBodyFile); strings.Contains(body, "Stacked on") {
		t.Fatalf("pr-body.md took the stack line: %q", body)
	}
}

// A later move of A's settled head (a new card after a send back) reaches
// B at its next pass, the same way: B's base moves to it and B merges it.
// A commit on A's branch after its card is no settled head: B never merges
// it.
func TestAStackedTaskTakesTheTaskBelowsNewCardHeadNeverItsBranchTip(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12506", "PR-12507", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)

	// A's writer commits on A's branch after its card, with no new card.
	bBranch := b.Branch
	r.git(r.copyDir, "switch", "--quiet", a.Branch)
	tip := r.commit("PR-12506 a commit after its card", map[string]string{"app/points.rb": "class Points\nend\n"})
	r.git(r.copyDir, "switch", "--quiet", bBranch)
	if q := r.ask(ReqRetry, RetryPayload{TaskID: b.ID, Surface: "screen"}); q.State != registry.RequestDone {
		t.Fatalf("B's retry: %s %q", q.State, q.Result)
	}
	r.run(4, func() bool { return !isLive(r.reload(b.ID)) })
	if got, rec := r.reload(b.ID), r.stackOfTask(b.ID); rec.Base != aHead || isAncestor(r, tip, got.HeadSHA) {
		t.Fatalf("B's base %s, its head %s: want A's card head %s kept, never A's branch tip %s", short(rec.Base), short(got.HeadSHA),
			short(aHead), short(tip))
	}

	// A's next card is at that commit: B's next pass merges it.
	card := r.card(a.ID)
	card.Revision, card.Head = card.Revision+1, tip
	b2, _ := json.Marshal(card)
	r.taskFile(a.ID, readyCardFile, string(b2))
	if q := r.ask(ReqRetry, RetryPayload{TaskID: b.ID, Surface: "screen"}); q.State != registry.RequestDone {
		t.Fatalf("B's retry: %s %q", q.State, q.Result)
	}
	r.toStackedCard(b)
	got := r.reload(b.ID)
	if rec := r.stackOfTask(b.ID); rec.Base != tip || !isAncestor(r, tip, got.HeadSHA) {
		t.Fatalf("B's base %s, its head %s: want A's new card head %s merged", short(rec.Base), short(got.HeadSHA), short(tip))
	}
	if c := r.card(b.ID); c.Base != tip || c.Stack == nil || c.Stack.Head != tip {
		t.Fatalf("B's card from %s (stack %+v), want A's new head %s", short(c.Base), c.Stack, short(tip))
	}
}

// isAncestor reports whether a is an ancestor of b in the rig's copy.
func isAncestor(r *readyRig, a, b string) bool {
	_, err := r.real.Run(r.ctx, execx.Cmd{Name: "git", Args: []string{"-C", r.copyDir, "merge-base", "--is-ancestor", a, b}})
	return err == nil
}

// A stack is refused, with words, where it cannot hold: B on itself, on a
// task of another repository, on a dropped or merged A, on an A with no
// ready card and no PR, a published B (its PR's base is GitHub's), a
// cycle, and a chain (a stack is one task deep, either way).
func TestAStackIsRefusedWhereItCannotHold(t *testing.T) {
	a := registry.Task{ID: 1, JiraKey: "PR-12520", Repo: "example/shop", State: registry.TaskNeedsYou}
	b := registry.Task{ID: 2, JiraKey: "PR-12521", Repo: "example/shop", State: registry.TaskActive}
	with := func(t registry.Task, edit func(*registry.Task)) registry.Task { edit(&t); return t }
	none := map[int64]stackRecord{}
	for _, tc := range []struct {
		name   string
		b, a   registry.Task
		stacks map[int64]stackRecord
		card   bool
		want   string
	}{
		{"itself", b, b, none, true, "PR-12521 cannot be stacked on itself"},
		{"another repository", b, with(a, func(t *registry.Task) { t.Repo = "example/other" }), none, true,
			"a PR stacks only on a branch of its own repository"},
		{"a dropped A", b, with(a, func(t *registry.Task) { t.State = registry.TaskStopped }), none, true, "PR-12520 was dropped (stopped)"},
		{"a merged A", b, with(a, func(t *registry.Task) { t.State = registry.TaskDone }), none, true, "PR-12520 is merged"},
		{"an A without a ready card", b, a, none, false, "PR-12520 has no ready card yet: stack on it once its local review passed"},
		{"a published B", with(b, func(t *registry.Task) { t.State, t.PRNumber = registry.TaskPublished, 4600 }), a, none, true,
			"PR-12521 is published: its PR's base and its pushed branch are GitHub's"},
		{"a cycle", b, a, map[int64]stackRecord{1: {On: 2, Key: "PR-12521"}}, true, "stacking PR-12521 on it would make a cycle"},
		{"A stacked itself", b, a, map[int64]stackRecord{1: {On: 9, Key: "PR-12529"}}, true, "PR-12520 is stacked on PR-12529 itself"},
		{"a task on B", b, a, map[int64]stackRecord{3: {On: 2, Key: "PR-12521"}}, true, "a task (3) is stacked on PR-12521"},
		{"B on another", b, a, map[int64]stackRecord{2: {On: 9, Key: "PR-12529"}}, true, "PR-12521 is stacked on PR-12529: unstack it first"},
	} {
		if err := stackRefusalOf(tc.b, tc.a, tc.stacks, tc.card); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
	if err := stackRefusalOf(b, a, none, true); err != nil {
		t.Fatalf("B on A with a card: %v, want it taken", err)
	}
	// A published B's refusal points at no hand path (the review of
	// a5942dcb, P3-2): a PR retargeted onto A's branch by hand would hold
	// A's code with no stack request and no link, so a mark of A would not
	// reach it.
	published := with(b, func(t *registry.Task) { t.State, t.PRNumber = registry.TaskPublished, 4600 })
	if err := stackRefusalOf(published, a, none, true); err == nil || strings.Contains(err.Error(), "gh pr edit") ||
		strings.Contains(err.Error(), "--base") || !strings.Contains(err.Error(), "stacks only before its publish") {
		t.Fatalf("a published B: %v, want a refusal that names no hand retarget", err)
	}
	if err := stackRefusalOf(b, with(a, func(t *registry.Task) { t.State, t.PRNumber = registry.TaskPublished, 4600 }), none, false); err != nil {
		t.Fatalf("B on a published A: %v, want it taken", err)
	}

	r := newStackRig(t)
	ta, _ := r.toCard("PR-12522")
	other := r.kindTask("PR-12523", "bug", "coding")
	if q := r.stack(ta, other); q.State != registry.RequestFailed || !strings.Contains(q.Result, "PR-12523 has no ready card yet") {
		t.Fatalf("the stack on a task with no card: %s %q", q.State, q.Result)
	}
	if _, ok := readStack(r.layout.FactoryTaskDir(ta.ID)); ok {
		t.Fatal("a refused stack wrote stack.json")
	}
}

// A task marked never for Codex marks the task stacked on it at the stack,
// before any merge, with an event naming it: once B holds A's code, B's
// Codex roles would read what Codex refused in A.
func TestStackingOnATaskMarkedNeverForCodexMarksTheStackedTaskFirst(t *testing.T) {
	r := newStackRig(t)
	a, b, _, _ := r.stackPair("PR-12530", "PR-12531", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	if q := r.stack(b, r.reload(a.ID)); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B is not marked never for Codex after its stack on a marked A")
	}
	evs := r.events(b.ID, "codex_never")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12531 is stacked on PR-12530, which is marked never for Codex") {
		t.Fatalf("codex_never events %+v, want one naming A", evs)
	}
	if stacks := r.events(b.ID, "stack"); len(stacks) == 0 || stacks[0].ID < evs[0].ID {
		t.Fatalf("stack events %+v, want the mark (event %d) before the stack's", stacks, evs[0].ID)
	}
	r.toStackedCard(b)
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B lost its mark")
	}
}

// A mark of the task below that comes after the stack and its merge reaches
// the stacked task before its next stage runs (the tick's markStacked, or
// its pass's mark when A was marked in that tick: stack_codex_test.go): B
// merged an unmarked A, then A is marked never for Codex by a refusal of
// its own; the tick of your send back of B's card marks B, with an event
// naming A, before its writer's turn, and no local round of B's after it
// runs a Codex role.
func TestAMarkOfTheTaskBelowAfterTheMergeMarksTheStackedTaskAtItsNextPass(t *testing.T) {
	r := newStackRig(t)
	a, b, _, _ := r.stackPair("PR-12532", "PR-12533", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)
	if r.reload(b.ID).CodexNever {
		t.Fatal("B is marked never for Codex before A is")
	}
	if err := r.e.markCodexNever(r.ctx, r.reload(a.ID), "Codex refused fx-cause"); err != nil {
		t.Fatal(err)
	}

	writer, rounds := len(r.rt.promptsTo("fx-writer")), len(r.rv.calls())
	if q := r.decideOn(b.ID, r.card(b.ID), ChoiceSendBack, "scope", "keep the note's class short"); q.State != registry.RequestDone {
		t.Fatalf("B's send back: %s %q", q.State, q.Result)
	}
	r.run(3, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	if got := r.reload(b.ID); !got.CodexNever || len(r.rt.promptsTo("fx-writer")) != writer+1 {
		t.Fatalf("B (Codex never %v) with %d writer prompts more, want it marked by the pass that sends its writer's turn", got.CodexNever,
			len(r.rt.promptsTo("fx-writer"))-writer)
	}
	evs := r.events(b.ID, "codex_never")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12533 is stacked on PR-12532, which is marked never for Codex") {
		t.Fatalf("codex_never events %+v, want one naming A", evs)
	}

	r.commit("PR-12533 a shorter note", map[string]string{"app/notes.rb": "class Note\n  # short\nend\n"})
	r.taskFile(b.ID, proofFile, `{"specs": ["spec/models/notes_spec.rb"]}`)
	r.ended(b, "fx-writer")
	r.toStackedCard(b)
	calls := r.rv.calls()
	if len(calls) == rounds {
		t.Fatal("no local round of B after its send back")
	}
	for _, c := range calls[rounds:] {
		for _, role := range c.Roles {
			if rl, ok := r.cfg.RoleByNameOrAlias(nil, role); ok && rl.AgentKind() == config.KindCodex {
				t.Errorf("round %d of B after A's mark runs the Codex role %s", c.Round, role)
			}
		}
	}
}

// A task at work with a Codex role that you stack on a task marked never for
// Codex has its Codex session end at the stack's mark: the stack drops the
// stage's run the loop keeps (agentRuns), so B's next pass rebuilds it with
// the mark, quits B's Codex sessions and runs the role as its Claude
// fallback, writing the same file; the Codex role gets no prompt more.
func TestStackingOnAMarkedTaskEndsTheStackedTasksCodexSessions(t *testing.T) {
	h := newHarness(t)
	a := h.kindTask("PR-12534", "bug", "ready")
	if err := h.reg.TransitionTask(h.ctx, a.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("codex_never", true)
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", readyWait+" (card 1): PR-12534 title")
	}); err != nil {
		t.Fatal(err)
	}
	h.taskFile(a.ID, readyCardFile, `{"revision": 1, "head": "abc1234abc1234abc1234abc1234abc1234abc12", "branch": "zhuravel-PR-12534-copy"}`)
	b := h.kindTask("PR-12535", "bug", "investigate")
	h.startStage(b)
	if got := h.rt.launchedRoles(); len(got) != 1 || !slices.Contains(got[0], "fx-cause") {
		t.Fatalf("launches %v, want B's investigation with its Codex role fx-cause", got)
	}

	if q := h.ask(ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"}); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B is not marked never for Codex after its stack on a marked A")
	}
	h.tick()
	if got := h.rt.codexQuits(); !slices.Equal(got, []int64{b.ID}) {
		t.Fatalf("QuitCodex calls %v, want B's at the pass after the stack", got)
	}
	launches := h.rt.launchedRoles()
	if len(launches) != 2 || !slices.Equal(launches[1], []string{"fx-cause-claude"}) {
		t.Fatalf("launches %v, want the fallback fx-cause-claude after the first", launches)
	}
	if ps := h.rt.promptsTo("fx-cause-claude"); len(ps) != 1 || !strings.Contains(ps[0].Text, "findings-fx-cause.md") {
		t.Fatalf("the fallback's prompts %+v, want one naming findings-fx-cause.md", ps)
	}
	if n := len(h.rt.promptsTo("fx-cause")); n != 1 {
		t.Fatalf("fx-cause got %d prompts, want none after the mark", n)
	}
}

// An unstack before any merge leaves nothing of the stack but its link
// (stack_held.go: stacked once on A, linked to A for good): B's base is
// the repository's again. After a merge B keeps A's merged commits: the y/N
// and the answer say its PR would carry both, the factory reverts nothing,
// and B's next card shows both changes from the base.
func TestAnUnstackRestoresTheBaseOrSaysWhatTheBranchKeeps(t *testing.T) {
	r := newStackRig(t)
	a, _ := r.toCard("PR-12540")
	b := r.codingTask("PR-12541", "bug")
	repo := r.e.cfgRepo(b)
	if q := r.stack(b, r.reload(a.ID)); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	aHead := r.card(a.ID).Head
	if ref, _ := r.e.upstreamOf(b, repo); ref != aHead {
		t.Fatalf("B starts from %q, want A's head", ref)
	}
	link := "PR-12541 keeps its link to PR-12540's head " + short(aHead) + ": if PR-12540 is ever marked never for Codex, PR-12541 is marked " +
		"too; PR-12540 keeps its link to PR-12541: if PR-12541 is ever marked never for Codex, PR-12540 is marked too"
	if plan, err := UnstackPlan(r.layout, b); err != nil || plan != "Unstack PR-12541 from PR-12540: its base is the repository's base again; "+
		link+"?" {
		t.Fatalf("the unstack's y/N before a merge: %q, %v", plan, err)
	}
	q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || q.Result != "PR-12541 is unstacked from PR-12540: its base is the repository's base again; "+link {
		t.Fatalf("the unstack: %s %q", q.State, q.Result)
	}
	if ref, _ := r.e.upstreamOf(b, repo); ref != "origin/master" {
		t.Fatalf("B starts from %q after the unstack, want origin/master", ref)
	}
	if _, ok := readStack(r.layout.FactoryTaskDir(b.ID)); ok {
		t.Fatal("stack.json stayed")
	}

	r2 := newStackRig(t)
	a2, b2, aHead, _ := r2.stackPair("PR-12542", "PR-12543", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r2.stack(b2, a2)
	r2.toStackedCard(b2)
	if plan, err := UnstackPlan(r2.layout, r2.reload(b2.ID)); err != nil || !strings.HasSuffix(plan, "PR-12543 keeps its link to PR-12542's head "+
		short(aHead)+": if PR-12542 is ever marked never for Codex, PR-12543 is marked too; PR-12542 keeps its link to PR-12543: if "+
		"PR-12543 is ever marked never for Codex, PR-12542 is marked too; PR-12542's changes that its branch merged stay: its PR would "+
		"carry both, and the factory reverts nothing?") {
		t.Fatalf("the unstack's y/N after a merge: %q, %v", plan, err)
	}
	q = r2.ask(ReqStack, StackPayload{TaskID: b2.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "its branch holds PR-12542's head "+short(aHead)+", so its PR would carry both") {
		t.Fatalf("the unstack after a merge: %s %q", q.State, q.Result)
	}
	if u, ok := readUnstacked(r2.layout.FactoryTaskDir(b2.ID)); !ok || u.Kept != aHead || u.Key != "PR-12542" {
		t.Fatalf("unstacked.json %+v (%v), want A's merged head kept", u, ok)
	}
	r2.run(4, func() bool { return !isLive(r2.reload(b2.ID)) })
	c := r2.card(b2.ID)
	if c.Stack != nil || !slices.ContainsFunc(c.Files, func(f CardFile) bool { return f.Path == "app/credit.rb" }) {
		t.Fatalf("B's card after the unstack (stack %+v, files %+v), want both changes from the base", c.Stack, c.Files)
	}
}

// An unstack while the stacked task's writer is in its turn to merge the
// task below's head is refused, with words, until that turn ends, and the
// card's s says the same and offers no y/N: the merge under way decides
// what B's branch keeps. Once B waits on you, the unstack takes: B's base is
// the repository's again, the merge record is set aside, no later turn of
// B's writer is sent to merge A's head, and B keeps its link to A's head,
// made at the stack (stack_held.go), not sure.
func TestAnUnstackWaitsForTheStackMergeTurnThenAsksForTheMergeNoMore(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12592", "PR-12593", "app/credit.rb",
		map[string]string{"app/credit.rb": twentyRB, "spec/models/credit_twenty_spec.rb": twentySpec}, "spec/models/credit_twenty_spec.rb")
	writer := len(r.rt.promptsTo("fx-writer"))
	if q := r.stack(b, a); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	r.run(4, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	if got := r.reload(b.ID); got.Stage != "coding" || !isLive(got) || len(r.rt.promptsTo("fx-writer")) != writer+1 {
		t.Fatalf("B %s at %s: want its writer's turn to merge A's head", got.State, got.Stage)
	}
	const refused = "PR-12593 is back at its writer to merge PR-12592's head "
	if _, err := UnstackPlan(r.layout, r.reload(b.ID)); err == nil || !strings.HasPrefix(err.Error(), refused+short(aHead)) {
		t.Fatalf("the unstack's y/N during the merge turn: %v, want it refused", err)
	}
	q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestFailed || !strings.HasPrefix(q.Result, refused) || !strings.Contains(q.Result, "unstack it once that merge") {
		t.Fatalf("the unstack during the merge turn: %s %q, want it refused until the turn ends", q.State, q.Result)
	}
	if rec := r.stackOfTask(b.ID); rec.On != a.ID {
		t.Fatalf("B's stack %+v after a refused unstack", rec)
	}

	// The turn ends with no merge, and B waits on you (as when its coding
	// stage stops); the unstack takes now.
	if err := r.reg.TransitionTask(r.ctx, b.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", "the fx-writer agent stopped")
	}); err != nil {
		t.Fatal(err)
	}
	if plan, err := UnstackPlan(r.layout, r.reload(b.ID)); err != nil ||
		!strings.Contains(plan, "its writer is not asked again to merge PR-12592's head "+short(aHead)) {
		t.Fatalf("the unstack's y/N once B waits on you: %q, %v", plan, err)
	}
	q = r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || q.Result != "PR-12593 is unstacked from PR-12592: its base is the repository's base again, and its "+
		"writer is not asked again to merge PR-12592's head "+short(aHead)+"; PR-12593 keeps its link to PR-12592's head "+short(aHead)+": if "+
		"PR-12592 is ever marked never for Codex, PR-12593 is marked too; PR-12592 keeps its link to PR-12593: if PR-12593 is ever marked "+
		"never for Codex, PR-12592 is marked too" {
		t.Fatalf("the unstack once B waits on you: %s %q", q.State, q.Result)
	}
	if held := mustHeld(t, r.layout.FactoryTaskDir(b.ID)); len(held) != 1 || held[0].Head != aHead || held[0].Sure {
		t.Fatalf("held.json %+v, want A's head %s linked, not sure", held, short(aHead))
	}
	if _, ok := readRework(r.layout.FactoryTaskDir(b.ID)); ok {
		t.Fatal("rework.json stayed: the merge of A's head is still asked for")
	}
	if _, ok := readUnstacked(r.layout.FactoryTaskDir(b.ID)); ok {
		t.Fatal("unstacked.json says B keeps A's changes, which its branch never merged")
	}

	// Your retry: B's writer finishes its turn, and the coding stage passes
	// with no turn sent to merge A's head.
	writer = len(r.rt.promptsTo("fx-writer"))
	if q := r.ask(ReqRetry, RetryPayload{TaskID: b.ID, Surface: "screen"}); q.State != registry.RequestDone {
		t.Fatalf("B's retry: %s %q", q.State, q.Result)
	}
	r.run(3, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	for range 3 {
		r.taskFile(b.ID, proofFile, `{"specs": ["spec/models/credit_twenty_spec.rb"]}`)
		r.ended(b, "fx-writer")
		r.run(3, func() bool { return r.reload(b.ID).Stage != "coding" })
	}
	for _, p := range r.rt.promptsTo("fx-writer")[writer:] {
		if strings.Contains(p.Text, aHead) {
			t.Fatalf("a writer's prompt after the unstack names A's head %s:\n%s", short(aHead), p.Text)
		}
	}
	if got := r.reload(b.ID); got.Stage == "coding" {
		t.Fatalf("B %s at coding waits %q after its retry, want its coding stage passed", got.State, got.WaitsWhat)
	}
}

// Once A merges, an unpublished B's stack ends by itself: its push waits
// while its next pass merges the base GitHub reports (A's squash among it),
// and its card shows B's change alone, from that base.
func TestAStackedTaskWhoseTaskBelowMergedMergesTheBaseAndShowsItselfAlone(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12550", "PR-12551", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)

	// A's PR merged as a squash: master holds A's change, not A's commits.
	r.write(r.work, "app/credit.rb", strings.Replace(creditRB, "    0\n", "    10\n", 1))
	r.write(r.work, "spec/models/credit_points_spec.rb", "expect: 10 in app/credit.rb\n")
	r.git(r.work, "add", "-A")
	r.git(r.work, "commit", "--quiet", "-m", "PR-12550 Credit#points counts the activities (#4501)")
	r.git(r.work, "push", "--quiet", "origin", "master")
	squash := r.git(r.work, "rev-parse", "HEAD")
	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, registry.TaskDone, func(u *registry.TaskUpdate) { u.Set("pr_number", 4501) }); err != nil {
		t.Fatal(err)
	}

	if q := r.decideOn(b.ID, r.card(b.ID), ChoicePush, "", ""); q.State != registry.RequestFailed ||
		!strings.Contains(q.Result, "PR-12550 merged: PR-12551 merges the repository's base first") {
		t.Fatalf("B's push after A merged: %s %q", q.State, q.Result)
	}
	r.toStackedCard(b)
	got := r.reload(b.ID)
	if !isAncestor(r, squash, got.HeadSHA) {
		t.Fatalf("B's head %s lacks master's %s: want the base merged", short(got.HeadSHA), short(squash))
	}
	if rec := r.stackOfTask(b.ID); rec.Ended == nil || !rec.Ended.Done {
		t.Fatalf("stack.json %+v, want it ended", rec)
	}
	c := r.card(b.ID)
	if c.Base != squash || c.Stack != nil || slices.ContainsFunc(c.Files, func(f CardFile) bool { return f.Path == "app/credit.rb" }) {
		t.Fatalf("B's card from %s (stack %+v, files %+v), want B alone from master's %s (A's head was %s)", short(c.Base), c.Stack, c.Files,
			short(squash), short(aHead))
	}
}

// The task card's s stacks a task on the task of its repository whose plan
// shares the most files with its own, with the y/N naming both, and once
// stacked undoes the stack; its STACK line says what the task is stacked
// on and what that means for its push. The ready card names the stack
// first among its flags, and its push waits, with words, until the task
// below is pushed.
func TestTheCardsNameTheStackAndOfferItsKey(t *testing.T) {
	r := newScreenRig(t)
	a := r.task("PR-12570", "bug", "Credit points", registry.TaskNeedsYou, "ready", waitsYou, readyWait+" (card 1): Credit points")
	far := r.task("PR-12571", "bug", "Other", registry.TaskNeedsYou, "ready", waitsYou, readyWait+" (card 1): Other")
	b := r.task("PR-12572", "bug", "Credit rules", registry.TaskActive, "coding", "", "")
	const aHead = "abc1234abc1234abc1234abc1234abc1234abc12"
	r.card(a.ID, ReadyCardFile{Revision: 1, Head: aHead, Branch: a.Branch})
	r.card(far.ID, ReadyCardFile{Revision: 1, Head: strings.Repeat("d", 40), Branch: far.Branch})
	r.file(a.ID, reportFile, planReport("app/credit.rb", "spec/models/credit_spec.rb"))
	r.file(far.ID, reportFile, planReport("lib/other.rb"))
	r.file(b.ID, reportFile, planReport("app/credit.rb", "spec/models/credit_spec.rb"))

	c := r.data(screenNow).Cards[b.ID].Task
	if c.StackOn != a.ID || !strings.HasPrefix(c.Stack, "Stack PR-12572 on PR-12570: PR-12572's base becomes PR-12570's reviewed head "+short(aHead)) ||
		!strings.HasSuffix(c.Stack, "?") || c.StackLine != "" {
		t.Fatalf("B's s: %q on %d, line %q; want the stack on A, the plan sharing its files", c.Stack, c.StackOn, c.StackLine)
	}

	rec, _ := json.Marshal(stackRecord{On: a.ID, Key: "PR-12570", Branch: a.Branch, Base: aHead, Stacked: screenNow})
	r.file(b.ID, stackFile, string(rec))
	c = r.data(screenNow).Cards[b.ID].Task
	if c.StackOn != 0 || c.Stack != "Unstack PR-12572 from PR-12570: its base is the repository's base again?" ||
		c.StackLine != "stacked on PR-12570 (not pushed yet) at "+short(aHead)+": PR-12572's push waits for it" {
		t.Fatalf("stacked B's s: %q on %d, line %q", c.Stack, c.StackOn, c.StackLine)
	}

	b = r.move(b, registry.TaskNeedsYou, waitsYou, readyWait+" (card 1): Credit rules", func(u *registry.TaskUpdate) { u.Set("stage", "ready") })
	r.card(b.ID, ReadyCardFile{Revision: 1, Head: strings.Repeat("e", 40), Base: aHead, Branch: b.Branch, Flags: []string{"sensitive: Gemfile.lock"}})
	ready := r.data(screenNow).Cards[b.ID].Ready
	if ready == nil || !slices.Equal(ready.Flags, []string{"stacked on PR-12570 (not pushed yet)", "sensitive: Gemfile.lock"}) ||
		ready.NoPush != "waits for PR-12570 to be pushed: it is stacked on it" {
		t.Fatalf("B's ready card %+v, want the stack first among its flags and its push waiting for A", ready)
	}
	r.published(a, 4501)
	if ready := r.data(screenNow).Cards[b.ID].Ready; ready == nil || ready.Flags[0] != "stacked on PR-12570 (#4501)" || ready.NoPush != "" {
		t.Fatalf("B's ready card once A is out %+v, want #4501 named and the push offered", ready)
	}
}

// Once A merges, a published B's PR is read on GitHub: retargeted to the
// base by the factory when GitHub did not (A's branch kept), as the login
// that opened it, and left as it is when GitHub did; either way B's merge
// of the base is queued at once as a merge-only fix loop.
func TestAPublishedStackedPRIsRetargetedWhenGitHubDidNotAndMergesTheBase(t *testing.T) {
	for _, tc := range []struct {
		name, base string
		edits      []string
		retarget   string
	}{
		{"retargeted by GitHub", "master", nil, "github"},
		{"not retargeted", "zhuravel-PR-12560-copy", []string{"#7 master"}, "factory as zhuravel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := merging(t)
			r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/shop", Base: "master", MainClone: "/clones/shop"})
			r.git.set(func(g *fakeMergeGit) { g.behind = true }) // the head lacks master's tip, A's squash
			a := r.kindTask("PR-12560", "bug", "publish")
			b := r.kindTask("PR-12561", "bug", "publish")
			if err := r.reg.TransitionTask(r.ctx, a.ID, nil, registry.TaskDone, func(u *registry.TaskUpdate) { u.Set("pr_number", 4501) }); err != nil {
				t.Fatal(err)
			}
			if err := r.reg.TransitionTask(r.ctx, b.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", 7) }); err != nil {
				t.Fatal(err)
			}
			rec := stackRecord{On: a.ID, Key: "PR-12560", Branch: a.Branch, Base: headA, Merged: headA, Stacked: r.clock.Now()}
			bs, _ := json.Marshal(rec)
			r.taskFile(b.ID, stackFile, string(bs))
			r.gh.mu.Lock()
			r.gh.base = tc.base
			r.gh.mu.Unlock()
			r.tick()

			r.gh.mu.Lock()
			edits := slices.Clone(r.gh.edits)
			r.gh.mu.Unlock()
			if !slices.Equal(edits, tc.edits) {
				end, _ := readStack(r.layout.FactoryTaskDir(b.ID))
				t.Fatalf("retargets %v, want %v (the stack's end %+v, events %+v)", edits, tc.edits, end.Ended, r.events(b.ID, "stack"))
			}
			w := r.shopWork()
			if _, queued := r.e.queuedMerge(w); w.Phase != registry.PRWorkQueued || !queued {
				end, _ := readStack(r.layout.FactoryTaskDir(b.ID))
				t.Fatalf("#7's work %s (a merge queued: %v), want its merge of the base queued (the stack's end %+v)", w.Phase, queued, end.Ended)
			}
			end, _ := readStack(r.layout.FactoryTaskDir(b.ID))
			if e := end.Ended; e == nil || e.Retarget != tc.retarget || !e.Done || !strings.Contains(e.Merge, "merging the parent of example/shop#7") {
				t.Fatalf("the stack's end %+v, want the retarget %q and the merge queued", e, tc.retarget)
			}
			r.tick()
			r.gh.mu.Lock()
			again := slices.Clone(r.gh.edits)
			r.gh.mu.Unlock()
			if len(again) != len(tc.edits) {
				t.Fatalf("retargets %v after a second tick, want none more", again)
			}
		})
	}
}

// Once A merged, the stack line goes out of a published B's PR body (the
// operator's answers of 2026-11-26): in the factory's retarget's own edit
// when GitHub did not retarget the PR, and in one edit of the body alone
// when GitHub did (A's branch deleted after its merge). The body is read
// on GitHub, the line naming A's PR and the blank line before it go, and
// every other byte stays, a person's edits and line endings too; a body
// without the line is left as it is, with no edit of its own.
func TestTheFactorysRetargetTakesTheStackLineOutOfThePRsBody(t *testing.T) {
	const kept = "## What\r\n\r\nCredit rules.\n"
	const withLine = kept + "\nStacked on #4501; review that first.\n\n> rev-ann: the copy keeps its rules\n"
	for _, tc := range []struct {
		name, body string
		github     bool // GitHub retargeted the PR itself
		edits      []string
		bodies     []string
	}{
		{"with the stack line", withLine, false, []string{"#7 master"}, []string{kept + "\n> rev-ann: the copy keeps its rules\n"}},
		{"without it", kept + "\nStacked on #4502; review that first.\n", false, []string{"#7 master"}, nil},
		{"retargeted by GitHub, with the stack line", withLine, true, []string{"#7 body"},
			[]string{kept + "\n> rev-ann: the copy keeps its rules\n"}},
		{"retargeted by GitHub, without it", kept + "\nStacked on #4502; review that first.\n", true, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := merging(t)
			r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/shop", Base: "master", MainClone: "/clones/shop"})
			r.git.set(func(g *fakeMergeGit) { g.behind = true })
			a := r.kindTask("PR-12562", "bug", "publish")
			b := r.kindTask("PR-12563", "bug", "publish")
			if err := r.reg.TransitionTask(r.ctx, a.ID, nil, registry.TaskDone, func(u *registry.TaskUpdate) { u.Set("pr_number", 4501) }); err != nil {
				t.Fatal(err)
			}
			if err := r.reg.TransitionTask(r.ctx, b.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", 7) }); err != nil {
				t.Fatal(err)
			}
			rec := stackRecord{On: a.ID, Key: "PR-12562", Branch: a.Branch, Base: headA, Merged: headA, Stacked: r.clock.Now()}
			bs, _ := json.Marshal(rec)
			r.taskFile(b.ID, stackFile, string(bs))
			r.gh.mu.Lock()
			r.gh.base, r.gh.body = a.Branch, tc.body
			if tc.github {
				r.gh.base = "master"
			}
			r.gh.mu.Unlock()
			r.tick()

			r.gh.mu.Lock()
			edits, bodies := slices.Clone(r.gh.edits), slices.Clone(r.gh.bodies)
			r.gh.mu.Unlock()
			if !slices.Equal(edits, tc.edits) || !slices.Equal(bodies, tc.bodies) {
				t.Fatalf("edits %v with bodies %q, want %v with %q", edits, bodies, tc.edits, tc.bodies)
			}
			end, _ := readStack(r.layout.FactoryTaskDir(b.ID))
			if want := map[bool]string{false: "factory as zhuravel", true: "github"}[tc.github]; end.Ended == nil || end.Ended.Retarget != want {
				t.Fatalf("the stack's end %+v, want the retarget %q", end.Ended, want)
			}
			r.tick()
			r.gh.mu.Lock()
			again := slices.Clone(r.gh.edits)
			r.gh.mu.Unlock()
			if len(again) != len(tc.edits) {
				t.Fatalf("edits %v after a second tick, want none more", again)
			}
		})
	}
}

// After GitHub's own retarget, taking the stack line out of B's PR body is
// a step of its own: a body edit that keeps failing never holds B's merge of
// the base, which is queued at once; the step is tried again only after its
// backoff, its third failure in a row raises an alert, and once GitHub
// takes the edit the line is gone and nothing more is tried.
func TestAFailingBodyEditStillQueuesTheMergeOfTheBase(t *testing.T) {
	r := merging(t)
	r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/shop", Base: "master", MainClone: "/clones/shop"})
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	a := r.kindTask("PR-12621", "bug", "publish")
	b := r.kindTask("PR-12622", "bug", "publish")
	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, registry.TaskDone, func(u *registry.TaskUpdate) { u.Set("pr_number", 4501) }); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.TransitionTask(r.ctx, b.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", 7) }); err != nil {
		t.Fatal(err)
	}
	rec := stackRecord{On: a.ID, Key: "PR-12621", Branch: a.Branch, Base: headA, Merged: headA, Stacked: r.clock.Now()}
	bs, _ := json.Marshal(rec)
	r.taskFile(b.ID, stackFile, string(bs))
	const kept = "## What\n\nCredit rules.\n"
	r.gh.mu.Lock()
	r.gh.base, r.gh.body, r.gh.bodyErr = "master", kept+"\nStacked on #4501; review that first.\n", errors.New("gh: HTTP 502")
	r.gh.mu.Unlock()
	tries := func() int {
		r.gh.mu.Lock()
		defer r.gh.mu.Unlock()
		return r.gh.bodyTries
	}

	r.tick()
	w := r.shopWork()
	if _, queued := r.e.queuedMerge(w); w.Phase != registry.PRWorkQueued || !queued {
		end, _ := readStack(r.layout.FactoryTaskDir(b.ID))
		t.Fatalf("#7's work %s (a merge queued: %v) while the body edit fails, want its merge of the base queued (the stack's end %+v)",
			w.Phase, queued, end.Ended)
	}
	end, _ := readStack(r.layout.FactoryTaskDir(b.ID))
	if e := end.Ended; e == nil || e.Retarget != "github" || e.Line != "" || e.LineTries != 1 || tries() != 1 {
		t.Fatalf("the stack's end %+v after %d body edits, want GitHub's retarget recorded and the line's step failed once", end.Ended, tries())
	}
	r.tick()
	if n := tries(); n != 1 {
		t.Fatalf("%d body edits within the backoff, want 1", n)
	}
	for range 2 {
		r.clock.Add(6 * time.Minute)
		r.tick()
	}
	if n, alerts := tries(), r.events(b.ID, "alert"); n != 3 || len(alerts) != 1 ||
		!strings.Contains(alerts[0].Text, "could not take the stack line \"Stacked on #4501; review that first.\" out of #7's body 3 times") {
		t.Fatalf("%d body edits, alerts %+v; want one alert at the third failure", n, alerts)
	}
	r.gh.mu.Lock()
	r.gh.bodyErr = nil
	r.gh.mu.Unlock()
	r.clock.Add(6 * time.Minute)
	r.tick()
	r.gh.mu.Lock()
	bodies := slices.Clone(r.gh.bodies)
	r.gh.mu.Unlock()
	end, _ = readStack(r.layout.FactoryTaskDir(b.ID))
	if !slices.Equal(bodies, []string{kept}) || end.Ended == nil || end.Ended.Line != "taken out as zhuravel" || !end.Ended.Settled() {
		t.Fatalf("bodies %q, the stack's end %+v; want the line out and the end settled", bodies, end.Ended)
	}
	r.clock.Add(6 * time.Minute)
	r.tick()
	if n := tries(); n != 4 {
		t.Fatalf("%d body edits after the line went, want none more", n)
	}
}

// withoutStackLine takes out the line that names the PR as the stack's, as
// a line of its own wherever it is, with the blank line before it, and
// keeps every other byte; any other body is left as it was.
func TestWithoutStackLineKeepsTheRestOfTheBody(t *testing.T) {
	const line = "Stacked on #4501; review that first."
	for _, tc := range []struct {
		body, want string
		ok         bool
	}{
		{"## What\n\nCredit rules.\n\n" + line + "\n", "## What\n\nCredit rules.\n", true},
		{"## What\n\nCredit rules.\n\n" + line, "## What\n\nCredit rules.\n", true},
		{"## What\r\n\r\nCredit rules.\r\n\r\n" + line + "\r\n", "## What\r\n\r\nCredit rules.\r\n", true},
		{line + "\n\n## What\n", "\n## What\n", true},
		{"Credit rules.\n" + line + "\nMore.\n", "Credit rules.\nMore.\n", true},
		{"Credit rules.\n\nSee " + line + "\n", "Credit rules.\n\nSee " + line + "\n", false},
		{"Credit rules.\n\nStacked on #45011; review that first.\n", "Credit rules.\n\nStacked on #45011; review that first.\n", false},
		{"", "", false},
	} {
		if got, ok := withoutStackLine(tc.body, 4501); got != tc.want || ok != tc.ok {
			t.Errorf("withoutStackLine(%q) = %q, %v; want %q, %v", tc.body, got, ok, tc.want, tc.ok)
		}
	}
}

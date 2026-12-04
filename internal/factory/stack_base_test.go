package factory

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/waits"
)

// masterMoves commits a change of master's own on the rig's origin (a
// file B never touches) and fetches it into the copies' clone: the commit.
func (r *readyRig) masterMoves() string {
	r.t.Helper()
	r.write(r.work, "lib/base.rb", "class Base\nend\n")
	r.git(r.work, "add", "-A")
	r.git(r.work, "commit", "--quiet", "-m", "a change of master's own")
	r.git(r.work, "push", "--quiet", "origin", "master")
	r.git(r.copyDir, "fetch", "--quiet", "origin")
	return r.git(r.work, "rev-parse", "HEAD")
}

// prFiles are the files a PR of head on base shows: those changed since
// their merge base.
func (r *readyRig) prFiles(base, head string) []string {
	r.t.Helper()
	return strings.Fields(r.git(r.copyDir, "diff", "--name-only", base+"..."+head))
}

// The stack's base check: B started from a newer master than A's settled
// head holds, so B's PR on A's branch would show master's newer commits as
// B's own. The stack request warns; B's card sends A back from its own card
// to merge master; B's push waits meanwhile, saying why; A merges it (the
// factory's own clean merge, no local round) and draws a new card, which
// sends B back to merge A's new head; then A and B publish, and B's PR
// shows B's change alone, no commit of master's outside A.
func TestAStackedTaskOnANewerBaseWaitsForTheTaskBelowToMergeIt(t *testing.T) {
	r := newStackRig(t)
	a, aHead := r.toCard("PR-12594")
	m2 := r.masterMoves()
	b := r.codingTask("PR-12595", "bug")
	r.toCardWith(b, "app/notes.rb", map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	a, b = r.reload(a.ID), r.reload(b.ID)
	rounds := len(r.rv.calls())

	q := r.stack(b, a)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "but PR-12595's branch holds master's "+short(m2)+
		", which PR-12594's head lacks: PR-12594 merges master first, then PR-12595 merges its new head, and PR-12595's push waits for it") {
		t.Fatalf("the stack request: %s %q, want its warning", q.State, q.Result)
	}
	r.toStackedCard(b)
	if got := r.reload(a.ID); got.State != registry.TaskActive || got.Stage != "ready" {
		t.Fatalf("A %s at %s waits %q, want it sent back from its card by B's", got.State, got.Stage, got.WaitsWhat)
	}

	r.git(r.copyDir, "switch", "--quiet", a.Branch) // the rig's one copy is A's while A merges, as A's own copy would be
	q = r.decideOn(b.ID, r.card(b.ID), ChoicePush, "", "")
	if q.State != registry.RequestFailed || !strings.HasPrefix(q.Result, "waits for PR-12594 to merge master's "+short(m2)+" first: "+
		"PR-12595's branch holds it and PR-12594's head lacks it") {
		t.Fatalf("B's push while A lacks master's commit: %s %q", q.State, q.Result)
	}
	r.toBody(a)
	a2 := r.reload(a.ID)
	if a2.State != registry.TaskNeedsYou || r.card(a.ID).Head != a2.HeadSHA || !slices.Equal(r.parents(a2.HeadSHA), []string{aHead, m2}) {
		t.Fatalf("A %s at %s, its head %s with parents %v: want its new card at the factory's merge of master's %s", a2.State, a2.Stage,
			short(a2.HeadSHA), r.parents(a2.HeadSHA), short(m2))
	}
	if n := len(r.rv.calls()); n != rounds {
		t.Fatalf("%d local rounds after A's merge of master, want none: a clean merge of the base gets no round", n-rounds)
	}
	if got := r.reload(b.ID); got.State != registry.TaskActive {
		t.Fatalf("B %s waits %q after A's new card, want it back at work to merge A's new head", got.State, got.WaitsWhat)
	}

	r.git(r.copyDir, "switch", "--quiet", b.Branch)
	r.toStackedCard(b)
	if rec := r.stackOfTask(b.ID); rec.Base != a2.HeadSHA || !isAncestor(r, a2.HeadSHA, r.reload(b.ID).HeadSHA) {
		t.Fatalf("B's base %s, want A's new head %s merged", short(rec.Base), short(a2.HeadSHA))
	}

	r.git(r.copyDir, "switch", "--quiet", a.Branch)
	if q := r.decideOn(a.ID, r.card(a.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("A's push: %s %q", q.State, q.Result)
	}
	pa := r.published(a.ID)
	r.git(r.copyDir, "switch", "--quiet", b.Branch)
	if q := r.decideOn(b.ID, r.card(b.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("B's push once A holds master's commit: %s %q", q.State, q.Result)
	}
	pb := r.published(b.ID)
	creates := r.gh.createCalls()
	if pb.State != registry.TaskPublished || len(creates) != 2 || creates[1].base != pa.RemoteBranch {
		t.Fatalf("B %s waits %q with PRs %+v, want it published on A's branch", pb.State, pb.WaitsWhat, creates)
	}
	if files := r.prFiles(r.remoteHead(pa.RemoteBranch), pb.HeadSHA); !slices.Equal(files, []string{"app/notes.rb", "spec/models/notes_spec.rb"}) {
		t.Fatalf("B's PR on A's branch shows %v, want B's change alone, no commit of master's outside A", files)
	}
}

// A B that starts from the same master commit as A merges nothing more:
// A stays at its card at its head, no merge of master is asked of it, and B
// publishes on A's branch showing its own change alone.
func TestAStackedTaskOnTheSameBasePublishesWithNoExtraMerge(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12596", "PR-12597", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	if q := r.stack(b, a); q.State != registry.RequestDone || strings.Contains(q.Result, "lacks") {
		t.Fatalf("the stack request: %s %q, want no warning", q.State, q.Result)
	}
	r.toStackedCard(b)
	if got := r.reload(a.ID); got.State != registry.TaskNeedsYou || got.HeadSHA != aHead {
		t.Fatalf("A %s at %s, its head %s: want it left at its card at %s", got.State, got.Stage, short(got.HeadSHA), short(aHead))
	}
	if evs := r.events(a.ID, "stack"); len(evs) != 0 {
		t.Fatalf("A's stack events %+v, want none", evs)
	}

	r.git(r.copyDir, "switch", "--quiet", a.Branch)
	if q := r.decideOn(a.ID, r.card(a.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("A's push: %s %q", q.State, q.Result)
	}
	pa := r.published(a.ID)
	r.git(r.copyDir, "switch", "--quiet", b.Branch)
	if q := r.decideOn(b.ID, r.card(b.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("B's push: %s %q", q.State, q.Result)
	}
	pb := r.published(b.ID)
	if pb.State != registry.TaskPublished || pa.HeadSHA != aHead {
		t.Fatalf("B %s waits %q, A published at %s: want both published, A at its card head %s", pb.State, pb.WaitsWhat, short(pa.HeadSHA),
			short(aHead))
	}
	if files := r.prFiles(r.remoteHead(pa.RemoteBranch), pb.HeadSHA); !slices.Equal(files, []string{"app/notes.rb", "spec/models/notes_spec.rb"}) {
		t.Fatalf("B's PR on A's branch shows %v, want B's change alone", files)
	}
}

// B stacked on a published A whose PR's head lacks the master commit B's
// branch holds: A's merge of master is its fix loop's merge of the parent,
// which the factory asks for once (here a daemon that runs no fix loops
// says so, with the key that merges it), and B's push waits, saying why.
func TestAStackedTaskOnANewerBaseThanAPublishedTaskWaitsForItsMergeOfTheParent(t *testing.T) {
	r := newStackRig(t)
	a, _ := r.toCard("PR-12598")
	if q := r.decideOn(a.ID, r.card(a.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("A's push: %s %q", q.State, q.Result)
	}
	pa := r.published(a.ID)
	m2 := r.masterMoves()
	b := r.codingTask("PR-12599", "bug")
	r.toCardWith(b, "app/notes.rb", map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	if q := r.stack(r.reload(b.ID), pa); q.State != registry.RequestDone || !strings.Contains(q.Result, "which PR-12598's head lacks") {
		t.Fatalf("the stack request: %s %q, want its warning", q.State, q.Result)
	}
	r.toStackedCard(b)
	want := "waits for PR-12598 to merge master's " + short(m2) + " first: PR-12599's branch holds it and PR-12598's head lacks it, so " +
		"PR-12599's PR would show master's commits as its own; PR-12598's merge of master into #" + strconv.Itoa(pa.PRNumber) + ": this factory " +
		"daemon runs no fix loops; P on PR-12598's row merges master into #" + strconv.Itoa(pa.PRNumber)
	if q := r.decideOn(b.ID, r.card(b.ID), ChoicePush, "", ""); q.State != registry.RequestFailed || q.Result != want {
		t.Fatalf("B's push: %s %q\nwant %q", q.State, q.Result, want)
	}
	if n := len(r.gh.createCalls()); n != 1 {
		t.Fatalf("%d PRs opened, want A's alone", n)
	}
}

// The base check's warning is on the cards: the task card's STACK line and
// the ready card's first flag say that the task below lacks the master
// commit B's branch holds and merges it first, and the ready card offers
// no push, saying why; a check of an older base of the stack says nothing.
func TestTheCardsSayTheTaskBelowLacksTheBaseTheStackedTaskHolds(t *testing.T) {
	r := newScreenRig(t)
	a := r.task("PR-12600", "bug", "Credit points", registry.TaskNeedsYou, "ready", waitsYou, readyWait+" (card 1): Credit points")
	b := r.task("PR-12601", "bug", "Credit rules", registry.TaskNeedsYou, "ready", waitsYou, readyWait+" (card 1): Credit rules")
	aHead, lacks := strings.Repeat("a", 40), strings.Repeat("f", 40)
	r.card(a.ID, ReadyCardFile{Revision: 1, Head: aHead, Branch: a.Branch})
	r.card(b.ID, ReadyCardFile{Revision: 1, Head: strings.Repeat("e", 40), Base: aHead, Branch: b.Branch})
	stack := func(base string) {
		rec, _ := json.Marshal(stackRecord{On: a.ID, Key: "PR-12600", Branch: a.Branch, Base: aHead, Stacked: screenNow,
			Gap: &stackGap{Head: strings.Repeat("e", 40), Base: base, Lacks: lacks, At: screenNow}})
		r.file(b.ID, stackFile, string(rec))
	}
	stack(aHead)
	d := r.data(screenNow)
	says := "which lacks master's " + short(lacks) + " that PR-12601's branch holds: PR-12600 merges it first, and PR-12601's push waits for it"
	if c := d.Cards[b.ID].Task; c.StackLine != "stacked on PR-12600 at "+short(aHead)+", "+says {
		t.Fatalf("B's STACK line %q, want the base check's warning", c.StackLine)
	}
	if ready := d.Cards[b.ID].Ready; ready == nil || ready.Flags[0] != "stacked on PR-12600, "+says ||
		ready.NoPush != "waits for PR-12600 to merge master's "+short(lacks)+" first" {
		t.Fatalf("B's ready card %+v, want the warning first among its flags and its push waiting", ready)
	}
	stack(strings.Repeat("b", 40)) // a check of the stack's older base
	if c := r.data(screenNow).Cards[b.ID].Task; strings.Contains(c.StackLine, "lacks") {
		t.Fatalf("B's STACK line %q from a check of an older base", c.StackLine)
	}
}

// The task below's merge for a stacked task's base check changes its copy
// only as the stack's own merge does: while a turn of A's agents is in
// flight in A's copy, or you are in one of A's panes (copyIdle), or the
// copy's guard holds it (a person's process in it: Copies.FastForward),
// the merge waits, naming what holds it and the merge it holds, and A's
// branch stays where it is; a hold of the guard is tried again only after
// its backoff (stackWaits), as the stack's merge is. Once that ends, A
// merges the base and draws its new card.
func TestTheTaskBelowsMergeForTheBaseCheckWaitsWhileItsCopyIsAtWorkOrHeld(t *testing.T) {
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
			a, aHead := r.toCard("PR-12619")
			m2 := r.masterMoves()
			b := r.codingTask("PR-12620", "bug")
			r.toCardWith(b, "app/notes.rb", map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec},
				"spec/models/notes_spec.rb")
			r.stack(r.reload(b.ID), r.reload(a.ID))
			r.toStackedCard(b)
			if got := r.reload(a.ID); got.State != registry.TaskActive {
				t.Fatalf("A %s waits %q, want it sent back from its card by B's", got.State, got.WaitsWhat)
			}
			r.git(r.copyDir, "switch", "--quiet", a.Branch)
			ffs := len(r.copies.fastForwards())
			tc.hold(r)
			r.run(3, nil)
			got := r.reload(a.ID)
			if got.WaitsWho != tc.who || !strings.HasPrefix(got.WaitsWhat, tc.wait) ||
				!strings.HasSuffix(got.WaitsWhat, "(PR-12619 merges master's "+short(m2)+" then)") {
				t.Fatalf("A waits %q: %q, want %s: %s naming the merge it holds", got.WaitsWho, got.WaitsWhat, tc.who, tc.wait)
			}
			if head := r.git(r.copyDir, "rev-parse", "HEAD"); head != aHead {
				t.Fatalf("A's copy at %s while it waits, want its branch kept at %s", short(head), short(aHead))
			}
			if n := len(r.copies.fastForwards()) - ffs; n != tc.tries {
				t.Fatalf("%d fast-forwards while it waits, want %d", n, tc.tries)
			}

			tc.lift(r)
			r.toBody(a)
			if ps := r.parents(r.reload(a.ID).HeadSHA); !slices.Equal(ps, []string{aHead, m2}) {
				t.Fatalf("A's head has parents %v, want the factory's merge of master's %s once nothing holds it", ps, short(m2))
			}
		})
	}
}

// A published task below that lacks the base commit a stacked task holds
// merges its parent through its fix loop: the factory queues the merge-only
// loop once per check (Gap.Asked), through the merge-parent request's own
// path, and B's push waits naming the queue's answer; the same check asks
// nothing again.
func TestAPublishedTaskBelowLackingTheBaseQueuesItsMergeOfTheParentOnce(t *testing.T) {
	r := merging(t)
	r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/shop", Base: "master", MainClone: "/clones/shop"})
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	a := r.kindTask("PR-12623", "bug", "publish")
	b := r.kindTask("PR-12624", "bug", "ready")
	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", shopPR.Number) }); err != nil {
		t.Fatal(err)
	}
	a = r.reload(a.ID)
	lacks := strings.Repeat("f", 40)
	rec := stackRecord{On: a.ID, Key: "PR-12623", Branch: a.Branch, Base: headA, Merged: headA, Stacked: r.clock.Now(),
		Gap: &stackGap{Head: headB, Base: headA, Lacks: lacks, At: r.clock.Now()}}
	words := r.e.gapNudge(r.ctx, b, a, &rec, lacks)
	w := r.shopWork()
	if _, queued := r.e.queuedMerge(w); w.Phase != registry.PRWorkQueued || !queued {
		t.Fatalf("#7's work %s (a merge queued: %v), want A's merge of its parent queued (%q)", w.Phase, queued, words)
	}
	if !strings.HasPrefix(words, "PR-12623's merge of master into #7: ") || rec.Gap.Asked == "" || !strings.Contains(words, rec.Gap.Asked) {
		t.Fatalf("the words %q (asked %q), want the queue's answer named", words, rec.Gap.Asked)
	}
	asked := rec.Gap.Asked
	if again := r.e.gapNudge(r.ctx, b, a, &rec, lacks); again != words || rec.Gap.Asked != asked {
		t.Fatalf("the same check again said %q (asked %q), want the first answer, nothing asked again", again, rec.Gap.Asked)
	}
	if evs := r.events(b.ID, "stack"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12623's merge of master into #7, for PR-12624's base") {
		t.Fatalf("B's stack events %+v, want one naming the queued merge", evs)
	}
}

// A stacked task's QA fix gets a round of its range alone, checked against
// the change from A's head, the stack's base (roundBase through
// changeStart's callback, checkFixRange in the stack's own read): B's first
// round reviews B's change from A's head, QA hands B's writer a defect, and
// the round after the fix reviews the fix's range alone, its check narrow
// with the fix's file seen in the change from A's head.
func TestAStackedTasksQAFixIsReviewedAloneFromTheTaskBelowsHead(t *testing.T) {
	r := newQARig(t)
	a := r.kindTask("PR-12634", "bug", "ready")
	b := r.codingTask("PR-12635", "bug")
	aHead := r.commit("PR-12634 its change", map[string]string{"app/points.rb": "class Points\nend\n"})
	r.taskFile(a.ID, readyCardFile, fmt.Sprintf(`{"revision": 1, "head": %q, "branch": %q}`, aHead, a.Branch))
	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", readyWait+" (card 1): PR-12634 title")
	}); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(stackRecord{On: a.ID, Key: "PR-12634", Branch: a.Branch, Base: aHead, Merged: aHead,
		Stacked: r.clock.Now()})
	r.taskFile(b.ID, stackFile, string(rec))
	head := r.fix(b)
	if err := r.reg.TransitionTask(r.ctx, b.ID, nil, registry.TaskActive, func(u *registry.TaskUpdate) {
		u.Set("stage", "local_review")
		u.Set("head_sha", head)
	}); err != nil {
		t.Fatal(err)
	}
	r.taskFile(b.ID, acceptanceFile, qaAcceptance)
	if got := r.toQAAt(r.reload(b.ID), 1); got != head {
		t.Fatalf("QA at %s, want the head round 1 reviewed %s", short(got), short(head))
	}
	if first := r.rv.calls()[0]; first.BaseSHA != aHead {
		t.Fatalf("B's round 1 from %s, want A's head %s", short(first.BaseSHA), short(aHead))
	}
	task := r.reload(b.ID)
	r.toQAFix(task, head)
	r.writerFixesQA(task, 1, head, fixedCredit(1), nil)
	fix := r.toQAAt(task, 2)
	again := r.rv.calls()[1]
	if again.HeadSHA != fix || again.BaseSHA != head {
		t.Fatalf("the round after the fix: %s..%s, want the fix's range %s..%s alone", short(again.BaseSHA), short(again.HeadSHA), short(head),
			short(fix))
	}
	fr := r.fixReviewOf(b.ID)
	if c := fr.Check; c == nil || c.Kind != fixNarrow || !slices.Equal(c.Files, []string{"app/credit.rb"}) || len(c.Unseen) != 0 {
		t.Fatalf("the fix's check %+v, want narrow: app/credit.rb, seen in the change from A's head", c)
	}
	r.toWalker(task)
	r.walk(task, oneSecurityPage(), cleanProbes)
	r.run(4, func() bool { return r.reload(task.ID).Stage != "qa" })
	r.qaFree(b.ID)
}

// The publish checks the stack's base again (stackPublish), on its retry
// too: a gap found after your push (the task below lacks a commit of the
// base the stacked task's branch holds) moves the task to you as the
// stack's order, whose words name that commit, and nothing is pushed; a
// check that cannot be made moves it as a stop the factory knows no safe
// next step for, never as a task below that is not pushed. Here the first
// publish waits on the gh account, and the gap or the failing check comes
// before your retry.
func TestAStackedTasksPublishTheBaseCheckRefusesSaysItsCause(t *testing.T) {
	lacks := strings.Repeat("f", 40)
	for _, tc := range []struct {
		name string
		gap  func(r *readyRig, rec *stackRecord, head string)
		wait string
		b    because
		says string // the class's not-automatic line names the cause
	}{
		{"a gap", func(r *readyRig, rec *stackRecord, head string) {
			rec.Gap = &stackGap{Head: head, Base: rec.Base, Lacks: lacks, At: r.clock.Now()}
		}, "nothing is pushed: waits for PR-13000 to merge master's " + short(lacks) + " first", becauseStackOrder,
			"a stacked task publishes only once the task under it is pushed and holds every commit of the base its branch holds"},
		{"no check", func(r *readyRig, rec *stackRecord, _ string) {
			rec.Gap = nil
			r.cfg.Factory.Repos[0].MainClone = filepath.Join(r.t.TempDir(), "gone")
		}, "nothing is pushed: the factory cannot tell whether PR-13000's head", becauseStackUnchecked,
			"the factory stopped here and knows no safe next step by itself"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStackRig(t)
			a, b, _, _ := r.stackPair("PR-13000", "PR-13001", "app/notes.rb",
				map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
			if q := r.stack(b, a); q.State != registry.RequestDone {
				t.Fatalf("the stack request: %s %q", q.State, q.Result)
			}
			r.toStackedCard(b)
			r.git(r.copyDir, "switch", "--quiet", a.Branch)
			if q := r.decideOn(a.ID, r.card(a.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
				t.Fatalf("A's push: %s %q", q.State, q.Result)
			}
			r.published(a.ID)
			r.git(r.copyDir, "switch", "--quiet", b.Branch)
			r.gh.mu.Lock()
			r.gh.active = "alice"
			r.gh.mu.Unlock()
			if q := r.decideOn(b.ID, r.card(b.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
				t.Fatalf("B's push: %s %q", q.State, q.Result)
			}
			if got := r.published(b.ID); got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "gh acts as alice") {
				t.Fatalf("B %s waits %q, want you for the gh account", got.State, got.WaitsWhat)
			}
			r.gh.mu.Lock()
			r.gh.active = ""
			r.gh.mu.Unlock()
			rec := r.stackOfTask(b.ID)
			tc.gap(r, &rec, r.reload(b.ID).HeadSHA)
			js, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			r.taskFile(b.ID, stackFile, string(js))

			r.retry(b.ID)
			r.run(3, nil)
			if got := r.reload(b.ID); got.State != registry.TaskNeedsYou || !strings.HasPrefix(got.WaitsWhat, tc.wait) ||
				r.remoteHead(got.Branch) != "" || len(r.gh.createCalls()) != 1 {
				t.Fatalf("B %s waits %q, remote %q, %d PRs: want %q and nothing of B's pushed", got.State, got.WaitsWhat,
					r.remoteHead(got.Branch), len(r.gh.createCalls()), tc.wait)
			}
			r.movedBy(b.ID, tc.b)
			if got := waits.Info(r.classOnYou(b.ID)).NotAuto; got != tc.says {
				t.Errorf("not automatic: %q, want %q", got, tc.says)
			}
		})
	}
}

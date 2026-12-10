package factory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// ownRef is your own PR that no task carries, in the rig's repository.
var ownRef = PRRef{Repo: followRef.Repo, Number: 77}

// ownQARig is the staging QA rig with your own PR ownRef open, live on
// every env and settled, and the rig's task's PR gone from magnum's
// registry (its walk never starts, so an env is free for yours).
type ownQARig struct {
	*stagingQARig
	handMu sync.Mutex
	handed []ownHand
	// refuse is what the fix lane answers each hand of a QA fix (nil: it
	// takes it).
	refuse error
}

// ownHand is one hand of a QA fix: the task's id and the PR.
type ownHand struct {
	id  int64
	ref PRRef
	env string
}

func newOwnQARig(t *testing.T) *ownQARig {
	t.Helper()
	r := &ownQARig{stagingQARig: newStagingQARig(t)}
	r.magnum.setPR(followRef, &PRState{})
	r.ownAt(prHead, nil)
	r.e.stagingQAFix = func(_ context.Context, id int64, ref PRRef, env, _ string, _ int, _ string) (string, error) {
		r.handMu.Lock()
		defer r.handMu.Unlock()
		if r.refuse != nil {
			return "", r.refuse
		}
		r.handed = append(r.handed, ownHand{id: id, ref: ref, env: env})
		return "queued", nil
	}
	return r
}

// ownHands are the hands of QA fixes the fix lane took so far.
func (r *ownQARig) ownHands() []ownHand {
	r.handMu.Lock()
	defer r.handMu.Unlock()
	return slices.Clone(r.handed)
}

// ownAt makes magnum list your own PR open at head, edited by edit: CI
// red and a review that leaves a finding, which hold no walk of it.
func (r *ownQARig) ownAt(head string, edit func(p *PRState)) {
	p := PRState{Ref: ownRef, Found: true, DaemonUp: true, Watched: true, OpenWatch: true, GHState: store.GHOpen, Head: head,
		Title: "PS-777 the referral export", HeadRef: "zhuravel-PS-777", CI: &tui.CIInfo{State: "failed"},
		Review: &store.ReviewSummary{SHA: head, Counts: [4]int{0, 1, 0, 0}}, Files: []string{"app/views/exports/show.html.erb"}}
	if edit != nil {
		edit(&p)
	}
	r.magnum.mu.Lock()
	r.magnum.own = []PRState{p}
	r.magnum.mu.Unlock()
}

// ownDir is your own PR's work folder, where its QA record is.
func (r *ownQARig) ownDir() string { return r.layout.FactoryPRWork(ownRef.Repo, ownRef.Number) }

// ownEnv is env's entry of your own PR's record (the zero entry for none).
func (r *ownQARig) ownEnv(name string) stagingQAEnv {
	f := readStagingQA(r.ownDir())
	if e := f.find(name); e != nil {
		return *e
	}
	return stagingQAEnv{}
}

// ownToWalk steps until env's walker of your own PR is asked and walks.
func (r *ownQARig) ownToWalk(env string) stagingQARun {
	r.t.Helper()
	for range 6 {
		r.step()
		if rec := r.ownEnv(env); rec.inFlight() != nil && !rec.inFlight().Asked.IsZero() {
			return *rec.inFlight()
		}
	}
	r.t.Fatalf("%s's walker of your PR never walks: %+v", env, r.ownEnv(env))
	return stagingQARun{}
}

// ownVerdict writes run's verdict for your own PR: one page of void's that
// shows the check, the rows given, and the run's acceptance checks as its
// walker writes them (A1).
func (r *ownQARig) ownVerdict(run stagingQARun, rows ...QARow) {
	r.t.Helper()
	runPath := filepath.Join(r.ownDir(), filepath.FromSlash(run.Dir))
	if err := os.WriteFile(filepath.Join(runPath, acceptanceFile), []byte(qaAcceptance), 0o600); err != nil {
		r.t.Fatal(err)
	}
	// verdictOf writes in the task's folder: move what it wrote into the PR's.
	task := filepath.Join(r.layout.FactoryTaskDir(r.task.ID), filepath.FromSlash(run.Dir))
	r.verdictOf(run, rows, "walked", voidPage)
	for _, rel := range []string{"pages", "console", qaVerdictFile} {
		if err := os.Rename(filepath.Join(task, rel), filepath.Join(runPath, rel)); err != nil {
			r.t.Fatal(err)
		}
	}
}

// Your own PR that no task carries is walked on its live, settled head, as
// a task's is, though its CI is red and magnum's review leaves a finding:
// its record and its run are in the PR's work folder, its browser and its
// sign-in its own, its walker asked on the PR work's fix row in that
// folder (AskWalk, at the PR's head), its QA site named after its issue.
func TestYourOwnPRWithoutATaskIsWalkedOnItsLiveHead(t *testing.T) {
	r := newOwnQARig(t)
	r.cfg.Board.Trackers = []string{"https://example.atlassian.net/browse/PS-{num}"}
	run := r.ownToWalk("void")
	if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(r.task.ID), stagingQAFile)); err == nil {
		if rec := r.record().find("void"); rec != nil && len(rec.Runs) > 0 {
			t.Fatalf("the task's record has a run: %+v", rec)
		}
	}
	q := &qaSubject{pr: ownRef}
	if b := r.copies.startedBrowsers; len(b) != 1 || b[0] != "staging-"+q.name()+"-void" {
		t.Fatalf("browsers %v, want your PR's own for void", b)
	}
	if len(r.signIns) != 1 || !slices.Contains(r.signIns[0], "MAGNUM_STAGING_URL=https://void.example.com") {
		t.Fatalf("sign-ins %v, want void's", r.signIns)
	}
	r.rt.mu.Lock()
	heads, fixes := slices.Clone(r.rt.walkHeads), slices.Clone(r.rt.askFixes)
	r.rt.mu.Unlock()
	if len(heads) != 1 || heads[0] != prHead || len(fixes) != 1 || fixes[0].dir != r.ownDir() || fixes[0].role != config.FactoryStagingWalkerRole {
		t.Fatalf("walk asks %v %+v, want one AskWalk at the PR's head in its work folder", heads, fixes)
	}
	w, err := r.reg.PRWorkOf(r.ctx, ownRef.Repo, ownRef.Number)
	if err != nil || fixes[0].work != w.ID {
		t.Fatalf("the walker's work %d, the PR's %+v (%v)", fixes[0].work, w, err)
	}
	prompt := fixes[0].prompt
	for _, want := range []string{"the operator's own PR " + prLabel(ownRef), "issue PS-777", "`magnum-qa-ps-777`",
		filepath.Join(r.ownDir(), filepath.FromSlash(run.Dir), acceptanceFile), "`\"cause\": \"role\"`"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the walker's prompt lacks %q", want)
		}
	}
	if strings.Contains(prompt, "The task's inputs are files") {
		t.Errorf("your PR's walker is told of a task's inputs")
	}
}

// A fix loop at work on your own PR holds its walk; nothing else of the
// PR's does.
func TestYourOwnPRsWalkWaitsForItsFixLoop(t *testing.T) {
	r := newOwnQARig(t)
	r.ownAt(prHead, func(p *PRState) { p.Fixing = true })
	r.step()
	r.step()
	if got := r.ownEnv("void"); got.State != StagingQAWaiting || got.Why != "a fix loop works on the PR" {
		t.Fatalf("void: %s %q, want it waiting on the fix loop", got.State, got.Why)
	}
	if len(r.copies.startedBrowsers) != 0 || len(r.signIns) != 0 {
		t.Fatalf("a walk started: %v %v", r.copies.startedBrowsers, r.signIns)
	}
}

// Your own PR whose head is on no env with QA on gets no record: nothing
// of it is written while it never goes to a staging env.
func TestYourOwnPROnNoQAEnvLeavesNoRecord(t *testing.T) {
	r := newOwnQARig(t)
	for _, env := range []string{"void", "bart", "bastion"} {
		r.stg.set(env, staging.EnvStatus{State: staging.StateNone})
	}
	r.step()
	r.step()
	if _, err := os.Stat(filepath.Join(r.ownDir(), stagingQAFile)); err == nil {
		t.Fatalf("your PR off every env has a QA record: %+v", readStagingQA(r.ownDir()))
	}
}

// A PR a task carries is the task's walk, never yours as well.
func TestATasksPRIsNeverWalkedAsYourOwn(t *testing.T) {
	r := newStagingQARig(t)
	p := r.prAt(prHead)
	p.Ref = followRef
	r.magnum.mu.Lock()
	r.magnum.own = []PRState{*p}
	r.magnum.mu.Unlock()
	r.toWalk("void")
	if _, err := os.Stat(filepath.Join(r.layout.FactoryPRWork(followRef.Repo, followRef.Number), stagingQAFile)); err == nil {
		t.Fatal("the task's PR has a QA record as your own PR")
	}
	if n := len(r.copies.startedBrowsers); n != 1 {
		t.Fatalf("browsers %v, want the task's alone", r.copies.startedBrowsers)
	}
}

// A task that failed with its PR open still carries the PR, as the
// screen's row of the task shows it (carriesPR): staging QA does not walk
// the PR as your own; once the task is done, it does.
func TestAFailedTasksPRIsNotWalkedAsYourOwn(t *testing.T) {
	r := newOwnQARig(t)
	task := r.harness.task("PR-12398", registry.TaskActive, "publish")
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskFailed, func(u *registry.TaskUpdate) { u.Set("pr_number", ownRef.Number) }); err != nil {
		t.Fatal(err)
	}
	walked := func() bool {
		tasks, err := r.reg.Tasks(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		own, ok := r.e.ownQAPRs(r.ctx, tasks)
		return ok && slices.ContainsFunc(own, func(st PRState) bool { return st.Ref == ownRef })
	}
	if walked() {
		t.Fatal("a failed task's PR is walked as your own")
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskDone, func(*registry.TaskUpdate) {}); err != nil {
		t.Fatal(err)
	}
	if !walked() {
		t.Fatal("your PR is not walked once its task is done")
	}
}

// Your word on the staging QA of a failed task's PR is the task's, as the
// screen shows the PR on the task's row (carriesPR): `retry
// owner/name#N --staging` is refused, and never acts on the PR as your own.
// Its words say the PR is not walked while its task is failed and name the
// task's own retry, not a `--staging` word the task's state refuses too;
// once the task is done, the word acts.
func TestARetryOfAFailedTasksPRIsTheTasks(t *testing.T) {
	r := newOwnQARig(t)
	r.ownToWalk("void")
	task := r.harness.task("PR-12398", registry.TaskActive, "publish")
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskFailed, func(u *registry.TaskUpdate) { u.Set("pr_number", ownRef.Number) }); err != nil {
		t.Fatal(err)
	}
	word := RetryPayload{Repo: ownRef.Repo, Number: ownRef.Number, Staging: "void", Skip: true}
	_, err := r.e.retryTask(r.ctx, word)
	if err == nil || !strings.Contains(err.Error(), "is not walked while PR-12398 is failed") ||
		!strings.Contains(err.Error(), "`magnum factory retry PR-12398`") || strings.Contains(err.Error(), "--staging") {
		t.Fatalf("a word on a failed task's PR: %v, want it refused, naming the task's own retry", err)
	}
	if got := r.ownEnv("void"); got.Skipped {
		t.Fatal("the refused word skipped the env of your PR's record")
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskDone, func(*registry.TaskUpdate) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.retryTask(r.ctx, word); err != nil {
		t.Fatalf("a word on your PR once its task is done: %v", err)
	}
}

// A word on a PR a task carries is refused in the words of the task's state:
// a published task's staging QA is the task's own, and its word is the
// task's `--staging` retry; a task not yet published walks the PR once it
// is, and its `--staging` word is refused too, so the words do not name it.
func TestAWordOnATasksPRIsRefusedInTheWordsOfTheTasksState(t *testing.T) {
	for _, tc := range []struct {
		state    string
		want     string
		wantNot  string
		scenario string
	}{
		{registry.TaskPublished, "its staging QA is the task's (`magnum factory retry PR-12398 --staging void`)", "is not walked", "published"},
		{registry.TaskActive, "is not walked until PR-12398 is published", "--staging", "not yet published"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			r := newOwnQARig(t)
			r.ownToWalk("void")
			task := r.harness.task("PR-12398", tc.state, "publish")
			if err := r.reg.TransitionTask(r.ctx, task.ID, nil, tc.state, func(u *registry.TaskUpdate) { u.Set("pr_number", ownRef.Number) }); err != nil {
				t.Fatal(err)
			}
			_, err := r.e.retryTask(r.ctx, RetryPayload{Repo: ownRef.Repo, Number: ownRef.Number, Staging: "void", Skip: true})
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.wantNot) {
				t.Fatalf("a word on the PR of a %s task: %v, want it refused with %q and without %q", tc.scenario, err, tc.want, tc.wantNot)
			}
			if got := r.ownEnv("void"); got.Skipped {
				t.Fatal("the refused word skipped the env of your PR's record")
			}
		})
	}
}

// Your own PR's bugs go to its fixer as a task's do: the hand names no task
// and the PR, and the env shows them handed.
func TestYourOwnPRsBugsGoToItsFixer(t *testing.T) {
	r := newOwnQARig(t)
	run := r.ownToWalk("void")
	r.ownVerdict(run, failRow)
	r.step()
	r.step()
	r.handMu.Lock()
	handed := slices.Clone(r.handed)
	r.handMu.Unlock()
	if len(handed) != 1 || handed[0].id != 0 || handed[0].ref != ownRef || handed[0].env != "void" {
		t.Fatalf("hands %+v, want one of your PR's void bugs with no task", handed)
	}
	if got := r.ownEnv("void"); got.State != StagingQABugs || !strings.Contains(got.Why, "→ fixer (1 of 2)") {
		t.Fatalf("void: %s %q, want its bugs with the fixer", got.State, got.Why)
	}
}

// A walk of your own PR ends, uncounted, when the PR leaves your list (it
// merged, closed, went back to draft): its browser stops.
func TestYourOwnPRsWalkEndsWhenThePRLeaves(t *testing.T) {
	r := newOwnQARig(t)
	r.ownToWalk("void")
	r.magnum.mu.Lock()
	r.magnum.own = nil
	r.magnum.mu.Unlock()
	r.step()
	got := r.ownEnv("void")
	if len(got.Runs) != 1 || got.Runs[0].Outcome != walkInterrupted || got.Runs[0].Cut != qaCutTask {
		t.Fatalf("void: %+v, want its run cut", got)
	}
	q := &qaSubject{pr: ownRef}
	if !slices.Contains(r.copies.stoppedBrowsers, "staging-"+q.name()+"-void") {
		t.Fatalf("stopped browsers %v, want your PR's", r.copies.stoppedBrowsers)
	}
}

// A walk of your own PR tended while your PRs cannot be listed
// (tendOwnWalks) reads its env's status for the base the PR was walked on,
// not the repository's default, and judges its verdict as the PR it
// walked: its report names the PR's title.
func TestAFailedReadOfYourPRsTendsItsWalkAsTheBaseAndTitleItWalked(t *testing.T) {
	r := newOwnQARig(t)
	r.ownAt(prHead, func(p *PRState) { p.BaseRef = "release" })
	var printed []string
	var mu sync.Mutex
	r.e.printPDF = func(_ context.Context, htmlPath, pdfPath string) error {
		page, err := os.ReadFile(htmlPath)
		mu.Lock()
		printed = append(printed, string(page))
		mu.Unlock()
		if err != nil {
			return err
		}
		return os.WriteFile(pdfPath, []byte("%PDF-1.7 the report %%EOF"), 0o600)
	}
	run := r.ownToWalk("void")
	r.stg.mu.Lock()
	read := len(r.stg.prs)
	r.stg.mu.Unlock()
	r.magnum.mu.Lock()
	r.magnum.ownErr = os.ErrDeadlineExceeded
	r.magnum.mu.Unlock()
	r.ownVerdict(run, passRow)
	r.step()
	if got := r.ownEnv("void"); got.State != StagingQAPassed || len(got.Runs) != 1 || got.Runs[0].Outcome != walkPassed {
		t.Fatalf("void after its verdict while your PRs cannot be read: %s %q, want it judged", got.State, got.Why)
	}
	r.stg.mu.Lock()
	var bases []string
	for _, pr := range r.stg.prs[read:] {
		if pr.Number == ownRef.Number {
			bases = append(bases, pr.Base)
		}
	}
	r.stg.mu.Unlock()
	if len(bases) == 0 || slices.ContainsFunc(bases, func(b string) bool { return b != "release" }) {
		t.Fatalf("the env's status read for your PR on bases %q, want the PR's own, release", bases)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(printed) != 1 || !strings.Contains(printed[0], "PS-777 the referral export") {
		t.Fatalf("%d report pages printed, want one that names the PR's title", len(printed))
	}
}

// A list of your PRs that cannot be read cuts no walk of them, and leaves
// none alone: a walk in flight is tended from its record, its PR and its
// work (tendOwnWalks), so its verdict is judged and its cap ends a walker
// that wrote none, its browser stopped; a valid verdict the cap cannot
// judge is kept and judged once the PRs and the env's deployments read.
func TestAFailedReadOfYourPRsCutsNoWalk(t *testing.T) {
	unread := func(r *ownQARig) {
		r.magnum.mu.Lock()
		r.magnum.ownErr = os.ErrDeadlineExceeded
		r.magnum.mu.Unlock()
	}
	t.Run("its walk goes on and its verdict is judged", func(t *testing.T) {
		r := newOwnQARig(t)
		run := r.ownToWalk("void")
		unread(r)
		r.step()
		if got := r.ownEnv("void"); len(got.Runs) != 1 || !got.Runs[0].Ended.IsZero() {
			t.Fatalf("void: %+v, want its walk still in flight", got)
		}
		r.ownVerdict(run, passRow)
		r.step()
		if got := r.ownEnv("void"); got.State != StagingQAPassed || len(got.Runs) != 1 || got.Runs[0].Outcome != walkPassed {
			t.Fatalf("void after its verdict while your PRs cannot be read: %s %q, want it judged", got.State, got.Why)
		}
	})
	t.Run("its cap ends a walker that wrote no verdict", func(t *testing.T) {
		r := newOwnQARig(t)
		r.ownToWalk("void")
		unread(r)
		r.clock.Add(stagingWalkCap)
		r.step()
		got := r.ownEnv("void")
		if len(got.Runs) != 1 || got.Runs[0].Outcome != walkUnavailable || !strings.Contains(got.Runs[0].Why, "no verdict within") {
			t.Fatalf("void past the cap while your PRs cannot be read: %+v", got.Runs)
		}
		q := &qaSubject{pr: ownRef}
		if b := r.copies.log().stoppedBrowsers; !slices.Contains(b, stagingBrowser(q.name(), "void").Name) {
			t.Fatalf("stopped browsers %v, want your PR's void browser", b)
		}
	})
	t.Run("its cap keeps a verdict it cannot judge", func(t *testing.T) {
		r := newOwnQARig(t)
		run := r.ownToWalk("void")
		unread(r)
		r.stg.set("void", staging.EnvStatus{State: staging.StateUnknown, Why: "the mirror is not mounted"})
		r.ownVerdict(run, passRow)
		r.step()
		if got := r.ownEnv("void"); !got.Runs[0].Ended.IsZero() {
			t.Fatalf("void before the cap: %+v, want its verdict waiting for the env's status", got.Runs)
		}
		r.clock.Add(stagingWalkCap)
		r.step()
		got := r.ownEnv("void")
		if got.Runs[0].Outcome != walkInterrupted || got.Runs[0].Cut != stagingCutUnjudged ||
			!strings.Contains(got.Runs[0].Why, "could not be read to judge the walker's verdict") {
			t.Fatalf("void past the cap with its env unread: %+v, want its verdict kept, unjudged", got.Runs)
		}
		q := &qaSubject{pr: ownRef}
		if b := r.copies.log().stoppedBrowsers; !slices.Contains(b, stagingBrowser(q.name(), "void").Name) {
			t.Fatalf("stopped browsers %v, want your PR's void browser", b)
		}
		r.magnum.mu.Lock()
		r.magnum.ownErr = nil
		r.magnum.mu.Unlock()
		r.live("void", prHead, run.TipAt)
		r.step()
		if got := r.ownEnv("void"); got.State != StagingQAPassed || len(got.Runs) != 1 || got.Runs[0].Outcome != walkPassed {
			t.Fatalf("void once your PRs and its env read: %s %q, runs %+v; want its kept verdict passed", got.State, got.Why, got.Runs)
		}
	})
}

// The QA site of your own PR is named after its issue's key, lowercased,
// from its title, else its branch; else after its number.
func TestYourOwnPRsQASiteIsNamedAfterItsIssue(t *testing.T) {
	cfg := &config.Config{}
	cfg.Board.Trackers = []string{"https://example.atlassian.net/browse/PS-{num}"}
	for name, tc := range map[string]struct {
		title, branch, want string
	}{
		"the title":  {"PS-12 the export", "zhuravel-PS-99", "magnum-qa-ps-12"},
		"the branch": {"the export", "zhuravel-PS-99", "magnum-qa-ps-99"},
		"no key":     {"the export", "zhuravel-export", "magnum-qa-pr-77"},
	} {
		t.Run(name, func(t *testing.T) {
			st := PRState{Ref: ownRef, Title: tc.title, HeadRef: tc.branch}
			q := &qaSubject{pr: ownRef, jira: ownIssueKey(cfg, st)}
			if got := q.site(); got != tc.want {
				t.Fatalf("site %q, want %q", got, tc.want)
			}
		})
	}
	task := taskSubject(registry.Task{ID: 9, JiraKey: "PS-5"}, followRef)
	if got := task.site(); got != "magnum-qa-ps-5" {
		t.Fatalf("a task's site %q, want magnum-qa-ps-5", got)
	}
}

// A check that needs a role the walk does not sign in as is neither a bug
// nor a walk again: the walk passes on the rest and says so; a walk whose
// every check needs one checked nothing, and needs you.
func TestARoleBlockedRowPassesTheRestAndSaysSo(t *testing.T) {
	two := `{"checks": [{"id": "A1", "point": "p", "given": "g", "then": "t", "how": "h"}, {"id": "A2", "point": "p2", "given": "a merchant", ` +
		`"then": "t2", "how": "h2"}]}`
	r := newStagingQARig(t)
	r.taskFile(r.task.ID, acceptanceFile, two)
	run := r.toWalk("void")
	role := QARow{Check: "A2", Result: QARowBlocked, Cause: QACauseRole, Why: "needs the merchant admin role"}
	r.verdictOf(run, []QARow{passRow, role}, "walked", voidPage)
	r.step()
	got := r.env("void")
	if got.State != StagingQAPassed || !strings.Contains(got.Why, "1/2 checks · 1 check needs a role QA does not sign in as") {
		t.Fatalf("void: %s %q, want a pass that names the role's check", got.State, got.Why)
	}
	r2 := newStagingQARig(t)
	run2 := r2.toWalk("void")
	r2.verdictOf(run2, []QARow{{Check: "A1", Result: QARowBlocked, Cause: QACauseRole, Why: "needs the merchant admin role"}}, "walked", voidPage)
	r2.step()
	if got := r2.env("void"); got.State != StagingQAYou || !strings.Contains(got.Why, "every check needs a role") {
		t.Fatalf("void with every check a role's: %s %q, want it yours", got.State, got.Why)
	}
}

// After a judged walk the factory prints its report and copies it into
// [factory] qa_reports_dir as <KEY>-QA-<env>-<date>.pdf; a print that
// fails leaves the walk's outcome as it is.
func TestAJudgedWalksReportIsPrintedAndCopied(t *testing.T) {
	r := newStagingQARig(t)
	reports := filepath.Join(t.TempDir(), "QA-reports")
	r.cfg.Factory.QAReportsDir = reports
	var printed []string
	var mu sync.Mutex
	r.e.printPDF = func(_ context.Context, htmlPath, pdfPath string) error {
		mu.Lock()
		printed = append(printed, htmlPath)
		mu.Unlock()
		return os.WriteFile(pdfPath, []byte("%PDF-1.7 the report %%EOF"), 0o600)
	}
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{passRow}, "walked", voidPage)
	r.step()
	if got := r.env("void"); got.State != StagingQAPassed {
		t.Fatalf("void: %+v, want passed", got)
	}
	runPath := filepath.Join(r.layout.FactoryTaskDir(r.task.ID), filepath.FromSlash(run.Dir))
	mu.Lock()
	defer mu.Unlock()
	if len(printed) != 1 || printed[0] != filepath.Join(runPath, qaReportHTML) {
		t.Fatalf("printed %v, want the run's report", printed)
	}
	want := filepath.Join(reports, r.task.JiraKey+"-QA-void-"+r.clock.Now().Local().Format("2006-01-02")+".pdf")
	if b, err := os.ReadFile(want); err != nil || !strings.HasPrefix(string(b), "%PDF") {
		t.Fatalf("the copy %s: %q %v", want, b, err)
	}
	html, err := os.ReadFile(filepath.Join(runPath, qaReportHTML))
	if err != nil || !strings.Contains(string(html), "the passkeys list says when each passkey was added") {
		t.Fatalf("the report's page lacks the check's words: %v", err)
	}
}

// A print that fails changes nothing of the walk's outcome.
func TestAFailedPrintLeavesTheWalksOutcome(t *testing.T) {
	r := newStagingQARig(t)
	r.e.printPDF = func(context.Context, string, string) error { return os.ErrPermission }
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "walked", voidPage)
	r.step()
	if got := r.env("void"); got.State != StagingQABugs {
		t.Fatalf("void: %+v, want its bugs", got)
	}
}

// An own PR's QA record reads back as written (the screen's read).
func TestYourOwnPRsRecordReadsBack(t *testing.T) {
	r := newOwnQARig(t)
	r.ownToWalk("void")
	f, ok := r.e.stagingOwnOf(ownRef)
	if !ok || f.find("void") == nil {
		t.Fatalf("stagingOwnOf: %+v %v", f, ok)
	}
	b, _ := json.Marshal(f)
	if !strings.Contains(string(b), `"env":"void"`) {
		t.Fatalf("the record %s", b)
	}
	_ = time.Second
}

package factory

import (
	"cmp"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/prstatus"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// ownRowID is magnum's id of your own PR in the view's tests: its row's
// id is its negation.
const ownRowID = 701

// ownShown makes magnum list your own PR on the screen too (an id), live on
// every env as the review daemon records it, and waiting on its reviewers
// (a verdict that settles): nothing of magnum's puts it in NEEDS YOU.
func (r *ownQARig) ownShown() {
	live := r.prAt(prHead).Stagings
	r.ownAt(prHead, func(p *PRState) {
		p.ID, p.Stagings = ownRowID, live
		p.HasOpen, p.Open = true, verdict(engine.OpenWaits, "settling until 09:20: a reviewer can still be at work")
	})
}

// ownScreenRow is your own PR's row on the screen d.
func ownScreenRow(t *testing.T, d tui.FactoryData) tui.FactoryRow {
	t.Helper()
	for _, row := range d.Rows {
		if row.ID == -ownRowID {
			return row
		}
	}
	t.Fatalf("no row of your PR in %+v", d.Rows)
	return tui.FactoryRow{}
}

// refuseQAFix makes the fix lane refuse every hand of a QA fix as it does
// while magnum fixes the PR, a refusal only you clear (fixRefusedHandover).
func (r *ownQARig) refuseQAFix() {
	r.handMu.Lock()
	defer r.handMu.Unlock()
	label := prLabel(ownRef)
	r.refuse = refusedFix(fixRefusedHandover, errors.New("magnum fixes "+label+": hand it over first (`magnum fix --handover "+label+"`)"))
}

// refuseQAFixFor makes the fix lane refuse every hand of a QA fix with err,
// a refusal that clears by itself (nil: it takes the hands again).
func (r *ownQARig) refuseQAFixFor(err error) {
	r.handMu.Lock()
	defer r.handMu.Unlock()
	r.refuse = err
}

// walkAsks counts the walker's asks so far (AskWalk).
func (r *ownQARig) walkAsks() int {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	return len(r.rt.walkHeads)
}

// ownNeeds are what waits on you now, as needs.json lists it.
func (r *ownQARig) ownNeeds() []NeedItem {
	r.t.Helper()
	tasks, err := r.reg.Tasks(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.e.needsOf(r.ctx, tasks, nil)
}

// Your own PR's row on the screen shows its staging QA as a published
// task's row does: each env's QA in its staging cell (walking, waiting for
// the env before it), and one STAGING QA line per env on its card. While QA
// walks, nothing of it is on you.
func TestYourOwnPRsRowShowsItsStagingQAAsATasksDoes(t *testing.T) {
	r := newOwnQARig(t)
	r.ownShown()
	r.ownToWalk("void")
	d := r.screen()
	row := ownScreenRow(t, d)
	if got := cellStates(row.Stagings); !slices.Equal(got, []string{"void=qa", "bart=latest", "bastion=qa-wait"}) {
		t.Fatalf("your PR's cells while void walks: %v", got)
	}
	card := d.Cards[-ownRowID].Task
	if got := cellStates(card.Stagings); !slices.Equal(got, cellStates(row.Stagings)) {
		t.Errorf("its card's cells %v, want the row's", got)
	}
	if lines := card.StagingQA; len(lines) != 2 || !strings.HasPrefix(lines[0], "void · ") || !strings.HasPrefix(lines[1], "bastion · waits for QA on void") {
		t.Errorf("its card's STAGING QA %q, want one line per env with QA on", lines)
	}
	if row.Group == tui.GroupNeedsYou || slices.ContainsFunc(r.ownNeeds(), func(n NeedItem) bool { return strings.Contains(n.Key, prLabel(ownRef)) }) {
		t.Errorf("a walk in flight waits on you: %+v", row)
	}
}

// Your own PR whose QA bugs the fix lane refuses with a refusal only you
// clear (magnum still fixes the PR) is in NEEDS YOU on the screen, with QA
// as its blocker and the handover as its move, and in what waits on you
// (needs.json, the toast's count) once per env, by the PR's key and the
// env: the two say the same. Home's item of the row names the lane qa, as
// needs.json's does, never review. The record keeps the refusal's class. Once you
// hand the PR over, the next tick hands the recorded bugs, with no new walk,
// and nothing of it waits on you.
func TestYourOwnPRWhoseQAWaitsOnYouIsInNeedsYouOnBoth(t *testing.T) {
	r := newOwnQARig(t)
	r.ownShown()
	r.refuseQAFix()
	run := r.ownToWalk("void")
	r.ownVerdict(run, failRow)
	r.step()
	r.step()
	env := r.ownEnv("void")
	if env.State != StagingQABugs || !strings.Contains(env.Why, qaFixNotHanded) || env.Refused != fixRefusedHandover {
		t.Fatalf("void: %s %q (refused %q), want its bugs not handed until you hand the PR over", env.State, env.Why, env.Refused)
	}
	d := r.screen()
	row := ownScreenRow(t, d)
	key := prLabel(ownRef)
	switch {
	case row.Group != tui.GroupNeedsYou || row.Mark != tui.MarkNeedsYou:
		t.Errorf("your PR's row: group %v, mark %v; want NEEDS YOU", row.Group, row.Mark)
	case len(row.WaitsOn) == 0 || row.WaitsOn[0].Who != waitsYou || row.WaitsOn[0].What != "QA bugs on void not handed" || !row.WaitsOn[0].OnYou:
		t.Errorf("its blocker %+v, want you for void's QA bugs", row.WaitsOn)
	case row.Move != "magnum fix --handover "+key || row.MoveShort != "hand over" || row.Class != string(waits.ClassStagingQA):
		t.Errorf("its move %q (%q), class %q; want the handover of the PR", row.Move, row.MoveShort, row.Class)
	}
	if i := slices.IndexFunc(row.Stagings, func(c tui.StagingCell) bool { return c.Name == "void" }); i < 0 || row.Stagings[i].State != "qa-fail" {
		t.Errorf("void's cell %+v, want its bugs", row.Stagings)
	}
	home := needyou.Merge(nil, tui.HomeNeeds(d.Rows)) // home's row, as the review side of what waits on you
	if i := slices.IndexFunc(home, func(it needyou.Item) bool { return it.Key == key }); i < 0 || home[i].Lane() != "qa" {
		t.Errorf("home's items %+v: want your PR's in the lane qa, the factory's staging QA", home)
	}
	needs := r.ownNeeds()
	i := slices.IndexFunc(needs, func(n NeedItem) bool { return n.Key == key+" QA on void" })
	if i < 0 {
		t.Fatalf("needs %+v, want your PR's QA on void", needs)
	}
	n := needs[i]
	if n.Kind != NeedPR || n.Line != key+" QA bugs on void not handed" || n.Wait != "QA bugs on void not handed" || n.Repo != ownRef.Repo ||
		n.PR != ownRef.Number || n.Task != 0 || !strings.Contains(n.Words, qaFixNotHanded) || n.Report != "" || !n.Since.Equal(env.Since.UTC()) {
		t.Errorf("the need %+v", n)
	}
	asks := r.walkAsks()
	r.refuseQAFixFor(nil) // you hand the PR over
	r.step()
	if h := r.ownHands(); len(h) != 1 || h[0].env != "void" || h[0].ref != ownRef {
		t.Fatalf("hands after your handover %+v, want void's bugs handed once", h)
	}
	if got := r.walkAsks(); got != asks {
		t.Errorf("%d walker asks after your handover, want %d: the recorded bugs are handed with no new walk", got, asks)
	}
	if env := r.ownEnv("void"); !strings.Contains(env.Why, "→ fixer (1 of 2)") || env.Refused != "" {
		t.Errorf("void after your handover: %q (refused %q), want its bugs with the fixer", env.Why, env.Refused)
	}
	if row := ownScreenRow(t, r.screen()); row.Group == tui.GroupNeedsYou {
		t.Errorf("your PR's row after the hand: %+v, want it out of NEEDS YOU", row.WaitsOn)
	}
	if slices.ContainsFunc(r.ownNeeds(), func(n NeedItem) bool { return n.Key == key+" QA on void" }) {
		t.Error("needs.json still names your PR's QA on void after the hand")
	}
}

// A refusal of your own PR's QA fix that clears by itself (a fix of the PR
// queued, the daemon's drain, its records not imported yet) is a wait, not
// yours: the row stays out of NEEDS YOU, needs.json names none of it, the
// record keeps it as a wait, and the next tick hands the bugs again.
func TestYourOwnPRsQAFixThatWaitsForTheFixLaneIsNotOnYou(t *testing.T) {
	r := newOwnQARig(t)
	r.ownShown()
	r.refuseQAFixFor(errors.New("a fix of " + prLabel(ownRef) + " is queued: the QA fix is handed after it"))
	run := r.ownToWalk("void")
	r.ownVerdict(run, failRow)
	r.step()
	r.step()
	env := r.ownEnv("void")
	if env.State != StagingQABugs || env.Refused != fixRefusedWait || strings.Contains(env.Why, qaFixNotHanded) {
		t.Fatalf("void: %s %q (refused %q), want its bugs waiting for the fix lane", env.State, env.Why, env.Refused)
	}
	if row := ownScreenRow(t, r.screen()); row.Group == tui.GroupNeedsYou {
		t.Errorf("your PR's row: %+v, want it out of NEEDS YOU while the fix lane is busy", row.WaitsOn)
	}
	if slices.ContainsFunc(r.ownNeeds(), func(n NeedItem) bool { return strings.Contains(n.Key, " QA on ") }) {
		t.Error("needs.json names your PR's QA while the fix lane is busy")
	}
	r.refuseQAFixFor(nil)
	r.step()
	if h := r.ownHands(); len(h) != 1 {
		t.Fatalf("hands %+v, want void's bugs handed once the fix lane takes them", h)
	}
}

// Bugs whose file the fix lane cannot read (fixRefusedBugs) are no wait:
// no tick writes the file again, so the env needs you, its move your retry
// of the env, which walks it again and writes a new one; the row is in
// NEEDS YOU and the fix lane is not asked again by itself.
func TestYourOwnPRsBugsWhoseFileCannotBeReadNeedYou(t *testing.T) {
	r := newOwnQARig(t)
	r.ownShown()
	r.refuseQAFixFor(refusedFix(fixRefusedBugs, errors.New("staging QA's bugs file of run 1 cannot be read (no such file or directory)")))
	run := r.ownToWalk("void")
	r.ownVerdict(run, failRow)
	r.step()
	r.step()
	env := r.ownEnv("void")
	if env.State != StagingQAYou || !strings.Contains(env.Why, "bugs file of run 1 cannot be read") {
		t.Fatalf("void: %s %q, want it on you", env.State, env.Why)
	}
	key := prLabel(ownRef)
	row := ownScreenRow(t, r.screen())
	if row.Group != tui.GroupNeedsYou || row.Move != "magnum factory retry "+key+" --staging void" {
		t.Errorf("your PR's row: group %v, move %q; want NEEDS YOU and your retry of void", row.Group, row.Move)
	}
	r.refuseQAFixFor(nil)
	r.step()
	if h := r.ownHands(); len(h) != 0 {
		t.Fatalf("hands %+v, want none until your retry walks void again", h)
	}
}

// openShopQA is the fix alert rig with QA on void in example/shop, and
// your own PR example/shop#7's record whose void QA needs you.
func openShopQA(t *testing.T) *fixAlertRig {
	t.Helper()
	r := newFixAlertRig(t)
	void := config.FactoryStaging{Name: "void", Branch: "staging-void", QA: "t:qa", URL: "https://void.example.com", SignIn: stagingSignIn}
	if i := slices.IndexFunc(r.cfg.Factory.Repos, func(x config.FactoryRepo) bool { return x.Repo == shopPR.Repo }); i >= 0 {
		r.cfg.Factory.Repos[i].Staging = []config.FactoryStaging{void}
	} else {
		r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: shopPR.Repo, Base: "master", Staging: []config.FactoryStaging{void}})
	}
	f := stagingQARecord{Version: stagingQAVersion, Envs: []stagingQAEnv{{Env: "void", Head: headA, State: StagingQAYou,
		Why: "the sign-in command for void exited with status 3", Since: r.clock.Now().Add(-time.Hour)}}}
	if err := writeStagingQA(r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number), f); err != nil {
		t.Fatal(err)
	}
	return r
}

// shopQANeeds are the keys of what waits on you of the shop PR's QA.
func shopQANeeds(r *fixAlertRig) []string {
	r.t.Helper()
	tasks, err := r.reg.Tasks(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, n := range r.e.needsOf(r.ctx, tasks, nil) {
		if strings.Contains(n.Key, " QA on ") {
			out = append(out, n.Key)
		}
	}
	return out
}

// A wait of your own PR's QA counts while you can act on it: its PR open in
// magnum's registry, no task carrying it (the task's QA is the task's; a
// failed task still carries it, as its row on the screen shows the PR),
// the env's QA on. Its line says it needs you.
func TestYourOwnPRsQAWaitCountsWhileYouCanActOnIt(t *testing.T) {
	r := openShopQA(t)
	if got := shopQANeeds(r); !slices.Equal(got, []string{"example/shop#7 QA on void"}) {
		t.Fatalf("needs %q, want the shop PR's void", got)
	}
	tasks, _ := r.reg.Tasks(r.ctx)
	for _, n := range r.e.needsOf(r.ctx, tasks, nil) {
		if n.Key == "example/shop#7 QA on void" && n.Line != "example/shop#7 QA on void needs you" {
			t.Errorf("its line %q", n.Line)
		}
	}
	r.fixes.setCI(func(ci *FixCIPR) { ci.PR.GHState = store.GHMerged })
	if got := shopQANeeds(r); len(got) != 0 {
		t.Errorf("after its merge: %q, want none", got)
	}
	r.fixes.setCI(func(ci *FixCIPR) { ci.PR.GHState, ci.PR.IsDraft = store.GHOpen, true })
	if got := shopQANeeds(r); len(got) != 0 {
		t.Errorf("a draft: %q, want none (no walk of a draft)", got)
	}
	r.fixes.setCI(func(ci *FixCIPR) { ci.PR.IsDraft = false })
	task := r.task("PR-12399", registry.TaskActive, "publish")
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", shopPR.Number) }); err != nil {
		t.Fatal(err)
	}
	if got := shopQANeeds(r); len(got) != 0 {
		t.Errorf("a task's PR: %q, want none", got)
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskFailed, func(*registry.TaskUpdate) {}); err != nil {
		t.Fatal(err)
	}
	if got := shopQANeeds(r); len(got) != 0 {
		t.Errorf("a failed task's PR: %q, want none: its task's row shows the PR", got)
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskDone, func(*registry.TaskUpdate) {}); err != nil {
		t.Fatal(err)
	}
	if got := shopQANeeds(r); len(got) != 1 {
		t.Errorf("after its task is done: %q, want yours again", got)
	}
	r.cfg.Factory.Repos[slices.IndexFunc(r.cfg.Factory.Repos, func(x config.FactoryRepo) bool { return x.Repo == shopPR.Repo })].Staging[0].QA = ""
	if got := shopQANeeds(r); len(got) != 0 {
		t.Errorf("QA off on void: %q, want none", got)
	}
}

// The status file of a task's PR carries each env's QA at the PR's head
// beside its deploy: a state in fixed words, and the counts of the newest
// walk that ended there; none for an env with QA off. A new head waits.
func TestThePRStatusFileCarriesEachEnvsQA(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	qaOf := func(s prstatus.Status) map[string]*prstatus.StagingQA {
		out := map[string]*prstatus.StagingQA{}
		for _, st := range s.Stagings {
			out[st.Env] = st.QA
		}
		return out
	}
	s := r.mustStatus()
	got := qaOf(s)
	if q := got["void"]; q == nil || q.State != prstatus.QAWalking || q.Checks != 0 {
		t.Errorf("void while it walks: %+v", q)
	}
	if q := got["bastion"]; q == nil || q.State != prstatus.QAWaiting {
		t.Errorf("bastion after void: %+v", q)
	}
	if q := got["bart"]; q != nil {
		t.Errorf("bart, QA off: %+v, want none", q)
	}
	r.verdictOf(run, []QARow{passRow}, "walked", voidPage)
	r.step()
	s = r.mustStatus()
	want := prstatus.StagingQA{State: prstatus.QAPassed, Checks: 1, Pass: 1}
	if q := qaOf(s)["void"]; q == nil || *q != want {
		t.Errorf("void after its pass: %+v, want %+v", q, want)
	}
	if s.Staging.QA == nil || *s.Staging.QA != want {
		t.Errorf("the first env's row %+v, want void's QA too", s.Staging)
	}
	next := "f00dfeed" + strings.Repeat("1", 32)
	r.settled(next)
	r.step()
	if q := qaOf(r.mustStatus())["void"]; q == nil || q.State != prstatus.QAWaiting || q.Checks != 0 {
		t.Errorf("void at a new head: %+v, want it waiting with no counts", q)
	}
}

// The QA of an env maps onto the status file's words at the PR's head: a
// state at another head waits there, a skip holds at any head, the counts
// are the newest walk's that ended at the head uncut (a role's blocked
// rows count as blocked), and counts that do not add up are not counted.
func TestAnEnvsQAMapsOntoTheStatusFilesWords(t *testing.T) {
	head, old := prHead, "0ld"+strings.Repeat("0", 37)
	ended := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	run := stagingQARun{N: 1, Head: head, Ended: ended, Outcome: walkBugs, Checks: 4, Pass: 1, Fail: 1, Blocked: 1, Role: 1, Bugs: 2}
	cut := stagingQARun{N: 2, Head: head, Ended: ended.Add(time.Minute), Outcome: walkInterrupted, Checks: 9}
	for name, tc := range map[string]struct {
		rec  stagingQAEnv
		want *prstatus.StagingQA
	}{
		"bugs":            {stagingQAEnv{State: StagingQABugs, Head: head, Runs: []stagingQARun{run, cut}}, &prstatus.StagingQA{State: prstatus.QAFailed, Checks: 4, Pass: 1, Fail: 1, Blocked: 2, Bugs: 2}},
		"you":             {stagingQAEnv{State: StagingQAYou, Head: head}, &prstatus.StagingQA{State: prstatus.QABlocked}},
		"accepted":        {stagingQAEnv{State: StagingQAAccepted, Head: head, Runs: []stagingQARun{run}}, &prstatus.StagingQA{State: prstatus.QAAccepted, Checks: 4, Pass: 1, Fail: 1, Blocked: 2, Bugs: 2}},
		"another head":    {stagingQAEnv{State: StagingQAPassed, Head: old}, &prstatus.StagingQA{State: prstatus.QAWaiting}},
		"skipped at old":  {stagingQAEnv{State: StagingQASkipped, Head: old, Skipped: true}, &prstatus.StagingQA{State: prstatus.QASkipped}},
		"walking":         {stagingQAEnv{State: StagingQAWalking, Head: head}, &prstatus.StagingQA{State: prstatus.QAWalking}},
		"a word of later": {stagingQAEnv{State: "later", Head: head}, nil},
		"counts that do not add up": {stagingQAEnv{State: StagingQAPassed, Head: head, Runs: []stagingQARun{{N: 1, Head: head, Ended: ended, Outcome: walkPassed,
			Checks: 1, Pass: 3}}}, &prstatus.StagingQA{State: prstatus.QAPassed, Pass: 3}},
	} {
		t.Run(name, func(t *testing.T) {
			got := statusQAOf(&tc.rec, head)
			switch {
			case tc.want == nil && got != nil, tc.want != nil && (got == nil || *got != *tc.want):
				t.Errorf("%+v, want %+v", got, tc.want)
			}
		})
	}
}

// Your word on your own PR's staging QA (`magnum factory retry
// owner/name#N --staging <env>`) does what it does for a task's: accepts
// its bugs at the record's head, skips the env, or walks it again, each
// written to the PR's record with an event of the factory's own that names
// the PR. An env with QA off, a PR QA never walked, a task's PR, a PR
// without --staging and a word that names both a task and a PR are refused.
func TestYourWordOnYourOwnPRsStagingQA(t *testing.T) {
	r := newOwnQARig(t)
	r.refuseQAFix()
	run := r.ownToWalk("void")
	r.ownVerdict(run, failRow)
	r.step()
	key := prLabel(ownRef)
	word := func(p RetryPayload) (string, error) {
		p.Repo, p.Number = cmp.Or(p.Repo, ownRef.Repo), cmp.Or(p.Number, ownRef.Number)
		return r.e.retryTask(r.ctx, p)
	}
	words, err := word(RetryPayload{Staging: "void", AcceptQA: true, Surface: "cli"})
	if err != nil || !strings.HasPrefix(words, key+": QA on void is accepted at a1b2c3d") {
		t.Fatalf("accept: %q %v", words, err)
	}
	if got := r.ownEnv("void"); got.State != StagingQAAccepted || got.Accepted != prHead {
		t.Fatalf("void after your accept: %+v", got)
	}
	if evs := r.eventsWith("staging_qa", words+" (your word)"); len(evs) != 1 || evs[0].TaskID != 0 {
		t.Errorf("events of your word %+v, want one of the factory's own", evs)
	}
	if words, err = word(RetryPayload{Staging: "bastion", Skip: true}); err != nil || words != key+": QA on bastion is skipped" {
		t.Fatalf("skip: %q %v", words, err)
	}
	if got := r.ownEnv("bastion"); got.State != StagingQASkipped || !got.Skipped {
		t.Fatalf("bastion after your skip: %+v", got)
	}
	if words, err = word(RetryPayload{Staging: "void"}); err != nil || !strings.Contains(words, "QA walks void again") {
		t.Fatalf("walk again: %q %v", words, err)
	}
	if got := r.ownEnv("void"); !got.WalkAsked.Equal(r.clock.Now()) {
		t.Fatalf("void after your walk again: %+v", got)
	}
	for name, tc := range map[string]struct {
		p    RetryPayload
		want string
	}{
		"QA off":        {RetryPayload{Staging: "bart"}, `no staging env "bart" with QA on`},
		"never walked":  {RetryPayload{Number: 78, Staging: "void"}, "QA never walked " + ownRef.Repo + "#78"},
		"a task's PR":   {RetryPayload{Number: followRef.Number, Staging: "void"}, "PR-12360"},
		"no --staging":  {RetryPayload{}, "--staging"},
		"a task and PR": {RetryPayload{TaskID: r.task.ID, Staging: "void"}, "both"},
		"both accepts":  {RetryPayload{Staging: "void", AcceptQA: true, Skip: true}, "not both"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := word(tc.p); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v, want a refusal that says %q", err, tc.want)
			}
		})
	}
	if _, err := os.Stat(r.layout.FactoryPRWork(ownRef.Repo, 78)); err == nil {
		t.Error("a refused word made a PR's work folder")
	}
}

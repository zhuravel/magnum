package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// autoHead is a later head of PR #2 in the automatic deploys' tests.
const autoHead = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"

// greenPR is the operator's own PR #n at head into the repository's
// default branch (the pool's base, master), its CI passed there.
func greenPR(n int, head string) prSpec {
	return prSpec{n: n, head: head, author: "zhuravel", ci: "SUCCESS", checks: []github.Check{specsCheck(github.CheckPassed)}}
}

// masterTip is the default branch's tip in the staging mirror of the
// automatic deploys' tests, whose checks (none, unless a test sets them)
// magnum's own deploy reads before it starts.
const masterTip = "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4"

// withMasterTip gives the staging mirror's default branch masterTip.
func withMasterTip(h *harness) {
	h.d.Git = tipGit{tips: map[string]string{stagingMirror + ":refs/heads/master": masterTip}}
}

// autoHarness is a daemon whose talkable/talkable has the three staging
// envs (f its staging client), the fixer App and its mirrors under
// /mirrors (its default branch at masterTip), with prs open, after the
// first tick's Refresh returned: the next tick tells the statuses and
// decides magnum's own deploys. f lists the effects its Deploys start
// (listDeploys).
func autoHarness(t *testing.T, f *fakeStaging, prs []prSpec, mods ...func(*harness)) *harness {
	t.Helper()
	f.listDeploys = true
	h := newHarness(t, append([]func(*harness){withStagings(f), withFixerApp, withMirrors, withMasterTip}, mods...)...)
	h.open(prs...)
	h.startup()
	h.autoTick()
	return h
}

// autoTick runs a tick and waits for the staging work it started off the
// tick (a Refresh, magnum's own plan and deploy).
func (h *harness) autoTick() {
	h.t.Helper()
	h.tick()
	h.e.stagingWG.Wait()
}

// statuses are a PR's statuses on void, bart and bastion, in that order.
func statuses(void, bart, bastion staging.State) []staging.EnvStatus {
	return []staging.EnvStatus{{Env: envVoid, State: void}, {Env: envBart, State: bart}, {Env: envBastion, State: bastion}}
}

// autoEffect is a deploy effect of PR #n at head on env, started by by,
// in state.
func autoEffect(n int, head string, env staging.Env, by, state string) staging.Effect {
	return staging.Effect{ID: staging.EffectID(env.Name + "-" + string(rune('0'+n)) + "-20261005t100000-abcd"), Repo: "talkable/talkable", Env: env,
		PR: staging.PR{Repo: "talkable/talkable", Number: n, Head: head}, By: by, State: state, Why: "the merge conflicts in db/schema.rb",
		Updated: time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)}
}

// setEffects makes f list effects for talkable/talkable.
func (f *fakeStaging) setEffects(effects ...staging.Effect) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.effects = map[string][]staging.Effect{"talkable/talkable": effects}
}

// setStatus makes f tell PR #n's statuses ss.
func (f *fakeStaging) setStatus(n int, ss []staging.EnvStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status == nil {
		f.status = map[int][]staging.EnvStatus{}
	}
	f.status[n] = ss
}

// autoDeploys are f's Deploys, by "<by>:<n>:<env>,<env>".
func (f *fakeStaging) autoDeploys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, d := range f.deploys {
		names := make([]string, len(d.plan.Envs))
		for i, ep := range d.plan.Envs {
			names[i] = ep.Env.Name
		}
		out = append(out, d.by+":"+string(rune('0'+d.plan.PR.Number))+":"+strings.Join(names, ","))
	}
	return out
}

// autoMarks are PR #n's record's marks of magnum's own deploy, as
// "<env>=<auto>" in the config's order.
func (h *harness) autoMarks(n int) []string {
	h.t.Helper()
	rec, ok := h.stagingRecord(n)
	if !ok {
		h.t.Fatalf("PR #%d has no staging record", n)
	}
	out := make([]string, len(rec.Envs))
	for i, e := range rec.Envs {
		out[i] = e.Env + "=" + e.Auto
	}
	return out
}

// autoWhy is why PR #n's record says magnum left env to you.
func (h *harness) autoWhy(n int, env string) string {
	h.t.Helper()
	rec, _ := h.stagingRecord(n)
	for _, e := range rec.Envs {
		if e.Env == env {
			return e.AutoWhy
		}
	}
	return ""
}

// Keep current: your own open PR whose head settled (its CI passed there,
// not a draft, no fix at work, no deploy of it running) is deployed by
// magnum itself, as staging.ByAuto, to exactly the envs where an older head
// of it is (outdated), never to one it is not on or one that has its head;
// an event names the envs and the effects, and its record reads deploys on
// them, in the same write as the statuses, before the plan off the tick
// returns (the look later in the tick never leaves E to you first). While
// their effects run, it is not planned again.
func TestYourOutdatedPRIsDeployedToItsOutdatedEnvsByMagnum(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateLatest, staging.StateOutdated)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	gate := make(chan struct{})
	f.mu.Lock()
	f.planGate = gate
	f.mu.Unlock()
	h.tick() // the plan waits on its gate, off the tick
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion=deploys"}) {
		t.Fatalf("marks before the plan returned %q: the tick must say deploying before the look", got)
	}
	close(gate)
	h.e.stagingWG.Wait()
	if got := f.planCount(); got != 1 {
		t.Fatalf("%d plans, want 1", got)
	}
	if p := f.plans[0]; p.pr.Head != fixHead || !slices.Equal(p.envs, []staging.Env{envVoid, envBastion}) {
		t.Fatalf("Plan(%+v, %v): want the outdated envs alone", p.pr, p.envs)
	}
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void,bastion"}) {
		t.Fatalf("deploys %q", got)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion=deploys"}) {
		t.Fatalf("marks %q", got)
	}
	ev := h.events("staging.deploy_auto")
	if len(ev) != 1 || !strings.Contains(ev[0].Message, "magnum deploys talkable/talkable#2 at a1a1a1a to void and bastion by itself") ||
		!strings.Contains(ev[0].Message, "void-2-20261005t100000-abcd") {
		t.Fatalf("events %+v", ev)
	}

	f.setEffects(autoEffect(2, fixHead, envVoid, staging.ByAuto, staging.EffectQueued), autoEffect(2, fixHead, envBastion, staging.ByAuto, staging.EffectRunning))
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 1 {
		t.Fatalf("%d plans while its effects run, want 1", got)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion=deploys"}) {
		t.Fatalf("marks while its effects run %q", got)
	}
}

// First deploy: your PR on no env at all goes to the first env of the
// config alone; a PR on an env already (its head there, or pushed) goes
// nowhere new by itself.
func TestYourPROnNoEnvGoesToTheFirstEnvAlone(t *testing.T) {
	f := &fakeStaging{}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	if p := f.plans; len(p) != 1 || !slices.Equal(p[0].envs, []staging.Env{envVoid}) {
		t.Fatalf("plans %+v: want void alone", p)
	}
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q", got)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion="}) {
		t.Fatalf("marks %q", got)
	}

	f = &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateNone, staging.StatePushed, staging.StateNone)}}
	h = autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	if got := f.planCount(); got != 0 {
		t.Fatalf("%d plans of a PR pushed to bart, want none", got)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=", "bart=", "bastion="}) {
		t.Fatalf("marks %q", got)
	}
}

// A coworker's PR is never deployed by magnum, whatever its state.
func TestACoworkersPRIsNeverDeployedByMagnum(t *testing.T) {
	alice := greenPR(3, otherHead)
	alice.author = "alice"
	f := &fakeStaging{status: map[int][]staging.EnvStatus{3: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{alice})
	h.autoTick()
	h.autoTick()
	if got := f.planCount(); got != 0 {
		t.Fatalf("%d plans of alice's PR", got)
	}
	if got := h.autoMarks(3); !slices.Equal(got, []string{"void=", "bart=", "bastion="}) {
		t.Fatalf("marks %q", got)
	}
}

// Only a settled head deploys: a head whose CI runs, failed or has no
// check yet, a draft, a PR a fix loop works on, or one a deploy of which
// runs waits, its target env marked waits with why (never left to you); a
// head that can never deploy (a fork's) gets no mark.
func TestAnUnsettledHeadWaits(t *testing.T) {
	storetest.Parallel(t)
	cases := []struct {
		name string
		spec func(prSpec) prSpec
		set  func(h *harness, f *fakeStaging)
		why  string // "": no mark
	}{
		{name: "CI running", spec: func(s prSpec) prSpec {
			s.ci, s.checks = "PENDING", []github.Check{specsCheck(github.CheckPending)}
			return s
		}, why: "its CI has not passed at its head: 1 check has not finished"},
		{name: "CI failed", spec: func(s prSpec) prSpec {
			s.ci, s.checks = "FAILURE", []github.Check{specsCheck(github.CheckFailed)}
			return s
		}, why: "its CI has not passed at its head: 1 check failed"},
		{name: "no checks", spec: func(s prSpec) prSpec {
			s.ci, s.checks = "", nil
			return s
		}, why: "its CI has not passed at its head: no check passed"},
		{name: "draft", spec: func(s prSpec) prSpec {
			s.draft = true
			return s
		}, why: "it is a draft"},
		{name: "fork", spec: func(s prSpec) prSpec {
			s.fork = true
			return s
		}},
		{name: "fix loop", set: func(h *harness, _ *fakeStaging) {
			if err := h.st.SetKV(h.ctx, KVPRFix(h.pr(2).ID), rowJSON(FixState{Cycle: 1, Cap: 3, Phase: FixPhaseReviewing, Head: fixHead, StartedAt: h.clock.Now()})); err != nil {
				h.t.Fatal(err)
			}
		}, why: "a fix loop works on it"},
		{name: "a deploy of it runs", set: func(_ *harness, f *fakeStaging) {
			f.setEffects(autoEffect(2, fixHead, envBart, staging.ByCLI, staging.EffectRunning))
		}, why: "a staging effect of it is queued or running"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec := greenPR(2, fixHead)
			if c.spec != nil {
				spec = c.spec(spec)
			}
			f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
			h := autoHarness(t, f, []prSpec{spec})
			if c.set != nil {
				c.set(h, f)
			}
			h.autoTick()
			h.autoTick()
			if got := f.planCount(); got != 0 {
				t.Fatalf("%d plans, want none", got)
			}
			want := []string{"void=", "bart=", "bastion="}
			if c.why != "" {
				want[0] = "void=" + StagingAutoWaits
			}
			if got := h.autoMarks(2); !slices.Equal(got, want) {
				t.Fatalf("marks %q, want %q", got, want)
			}
			if got := h.autoWhy(2, "void"); got != c.why {
				t.Fatalf("why %q, want %q", got, c.why)
			}
		})
	}
}

// The factory's fix at work, or waiting for magnum's re-review of its
// push, holds magnum's own deploy, and so do a fix held to start and a
// lease that cannot be read; a lease with no work of the factory's does
// not.
func TestAFixAtWorkHoldsMagnumsOwnDeploy(t *testing.T) {
	lease := &fakeLease{}
	f := &fakeStaging{}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) { h.d.FixLeaseOf = lease.reader(h.clock.Now) })
	pr := h.pr(2)
	if h.e.stagingFixAtWork(h.ctx, pr) {
		t.Fatal("a PR no fix works on waits")
	}
	if err := h.st.SetKV(h.ctx, KVPRFixHeld(pr.ID), `{"head":"`+fixHead+`"}`); err != nil {
		t.Fatal(err)
	}
	if !h.e.stagingFixAtWork(h.ctx, pr) {
		t.Error("a held fix does not hold the deploy")
	}
	if err := h.st.DeleteKV(h.ctx, KVPRFixHeld(pr.ID)); err != nil {
		t.Fatal(err)
	}
	raw, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: h.clock.Now()}.Value()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetKV(h.ctx, fixwork.KVPRFixOwner(pr.ID), raw); err != nil {
		t.Fatal(err)
	}
	if h.e.stagingFixAtWork(h.ctx, pr) {
		t.Error("the factory's lease with no work holds the deploy")
	}
	for _, l := range []FixLease{{Fixing: true}, {Phase: fixwork.FixPhaseReviewing}} {
		lease.set(l, nil)
		if !h.e.stagingFixAtWork(h.ctx, pr) {
			t.Errorf("the factory's lease %+v does not hold the deploy", l)
		}
	}
	lease.set(FixLease{}, errors.New("factory registry: database is locked"))
	if !h.e.stagingFixAtWork(h.ctx, pr) {
		t.Error("a lease that cannot be read does not hold the deploy")
	}
}

// While the default branch's ci.yml runs at its tip (a production deploy
// may be building), magnum's own deploy waits for it: the head is planned
// (a plan is read only) but not deployed, and nothing is tried again for
// two minutes; once the CI ended, the head deploys. The PR reads deploying
// meanwhile (its plan was clean), a wait on others.
func TestMagnumsOwnDeployWaitsForTheDefaultBranchsCI(t *testing.T) {
	const tip = "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4"
	f := &fakeStaging{}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) {
		h.d.Git = tipGit{tips: map[string]string{stagingMirror + ":refs/heads/main": tip, stagingMirror + ":refs/heads/master": tip}}
	})
	h.gh.mu.Lock()
	h.gh.commitChecks = map[string][]github.Check{tip: {{Name: "rspec", State: github.CheckPending, WorkflowFile: "ci.yml"}}}
	h.gh.mu.Unlock()
	h.autoTick()
	if got := f.planCount(); got != 1 || f.deployCount() != 0 {
		t.Fatalf("%d plans, deploys %q while the default branch's CI runs: want its plan alone", got, f.autoDeploys())
	}
	h.autoTick()
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion="}) {
		t.Fatalf("marks %q", got)
	}
	h.gh.mu.Lock()
	h.gh.commitChecks = map[string][]github.Check{tip: {{Name: "rspec", State: github.CheckPassed, WorkflowFile: "ci.yml"}}}
	h.gh.mu.Unlock()
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 1 || f.deployCount() != 0 {
		t.Fatalf("%d plans, deploys %q a minute after the wait began", got, f.autoDeploys())
	}
	h.advance(time.Minute)
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q once the default branch's CI ended", got)
	}
}

// migrationPlan: void's merge adds a migration, bart's changes one that ran
// there, bastion's is clean.
func migrationPlan(pr staging.PR, envs []staging.Env) (staging.DeployPlan, error) {
	p := staging.DeployPlan{PR: pr}
	for _, e := range envs {
		ep := staging.EnvPlan{Env: e, Tip: fakeTip, Clean: true}
		switch e.Name {
		case "void":
			ep.Migrations = []string{"db/migrate/20261105_add_coupons.rb"}
		case "bart":
			ep.MigrationEdits = []string{"db/migrate/20261101_add_codes.rb"}
		}
		p.Envs = append(p.Envs, ep)
	}
	return p, nil
}

// Never a migration: of the envs planned, magnum deploys only those whose
// merge adds no migration and changes none; the others are left to you at
// that head, the record saying why (the E line's words), and are not
// planned again at it, whatever the deployed env does meanwhile; a new
// head starts over.
func TestAnEnvWhoseMergeAddsOrChangesAMigrationIsLeftToYou(t *testing.T) {
	f := &fakeStaging{plan: migrationPlan, status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateOutdated, staging.StateOutdated)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:bastion"}) {
		t.Fatalf("deploys %q: want bastion alone", got)
	}
	f.setEffects(autoEffect(2, fixHead, envBastion, staging.ByAuto, staging.EffectRunning))
	h.autoTick()
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=left", "bart=left", "bastion=deploys"}) {
		t.Fatalf("marks %q", got)
	}
	if why := h.autoWhy(2, "void"); why != "its merge adds 1 migration: db/migrate/20261105_add_coupons.rb" {
		t.Errorf("void's why %q", why)
	}
	if why := h.autoWhy(2, "bart"); why != "its merge changes a migration that ran there: db/migrate/20261101_add_codes.rb (it never runs again)" {
		t.Errorf("bart's why %q", why)
	}
	rec, _ := h.stagingRecord(2)
	if w := StagingAutoLeftWords(rec.Envs); !strings.HasPrefix(w, "magnum leaves it to you, void: its merge adds 1 migration") || !strings.Contains(w, "; bart: its merge changes") {
		t.Errorf("left words %q", w)
	}
	if got := len(h.events("staging.auto_left")); got != 2 {
		t.Errorf("%d auto_left events, want 2", got)
	}

	done := autoEffect(2, fixHead, envBastion, staging.ByAuto, staging.EffectDone)
	f.setEffects(done)
	f.setStatus(2, statuses(staging.StateOutdated, staging.StateOutdated, staging.StateLatest))
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 1 {
		t.Fatalf("%d plans at the same head, want 1", got)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=left", "bart=left", "bastion="}) {
		t.Fatalf("marks %q", got)
	}

	h.advance(time.Minute)
	h.open(greenPR(2, autoHead))
	h.autoTick()
	h.autoTick()
	if got := f.planCount(); got != 2 {
		t.Fatalf("%d plans after a new head, want 2", got)
	}
	if p := f.plans[1]; p.pr.Head != autoHead || !slices.Equal(p.envs, []staging.Env{envVoid, envBart}) {
		t.Fatalf("Plan(%+v, %v) of the new head", p.pr, p.envs)
	}
}

// A merge that changes .github/workflows, or that conflicts with no
// resolver to merge it, is left to you too; a conflict the review daemon's
// resolver merges deploys, as it does for E.
func TestAConflictOrAWorkflowChangeIsLeftToYouUnlessTheResolverMergesIt(t *testing.T) {
	plan := func(pr staging.PR, envs []staging.Env) (staging.DeployPlan, error) {
		p := staging.DeployPlan{PR: pr}
		for _, e := range envs {
			ep := staging.EnvPlan{Env: e, Tip: fakeTip, Clean: true}
			switch e.Name {
			case "void":
				ep.Workflows = true
			case "bart":
				ep.Clean, ep.Conflicts = false, []string{"db/schema.rb"}
			}
			p.Envs = append(p.Envs, ep)
		}
		return p, nil
	}
	f := &fakeStaging{plan: plan, status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateOutdated, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	h.autoTick()
	if got := f.deployCount(); got != 0 {
		t.Fatalf("deploys %q", f.autoDeploys())
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=left", "bart=left", "bastion="}) {
		t.Fatalf("marks %q", got)
	}
	if why := h.autoWhy(2, "void"); why != "its merge changes .github/workflows" {
		t.Errorf("void's why %q", why)
	}
	if why := h.autoWhy(2, "bart"); !strings.HasPrefix(why, "conflicts in db/schema.rb") {
		t.Errorf("bart's why %q", why)
	}

	f = &fakeStaging{plan: plan, status: map[int][]staging.EnvStatus{2: statuses(staging.StateNone, staging.StateOutdated, staging.StateNone)}}
	h = autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) { h.d.stagingResolver = &stagingResolver{} })
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:bart"}) {
		t.Fatalf("deploys %q: the resolver merges bart's conflict", got)
	}
}

// Once per head and env: an env where a deploy of the head failed, stopped
// for you or was cancelled, magnum's own or yours, is not deployed again
// at that head, the record saying why; a new head starts over.
func TestADeployThatEndedIsNotRestartedAtItsHead(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range []struct{ by, state, why string }{
		{staging.ByAuto, staging.EffectFailed, "magnum's deploy void-2-20261005t100000-abcd failed: the merge conflicts in db/schema.rb"},
		{staging.ByAuto, staging.EffectCancelled, "magnum's deploy void-2-20261005t100000-abcd was cancelled: the merge conflicts"},
		{staging.ByCLI, staging.EffectNeedsYou, "the deploy void-2-20261005t100000-abcd stopped for you: the merge conflicts"},
	} {
		t.Run(c.state, func(t *testing.T) {
			f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
			f.setEffects(autoEffect(2, fixHead, envVoid, c.by, c.state))
			h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
			h.autoTick()
			h.autoTick()
			if got := f.planCount(); got != 0 {
				t.Fatalf("%d plans at the head whose deploy ended, want none", got)
			}
			if got := h.autoMarks(2); !slices.Equal(got, []string{"void=left", "bart=", "bastion="}) {
				t.Fatalf("marks %q", got)
			}
			if why := h.autoWhy(2, "void"); !strings.HasPrefix(why, c.why) {
				t.Errorf("why %q, want %q", why, c.why)
			}
			h.advance(time.Minute)
			h.open(greenPR(2, autoHead))
			h.autoTick()
			h.autoTick()
			if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
				t.Fatalf("deploys %q at the new head", got)
			}
		})
	}
}

// Not a flood: two of your PRs outdated on one env give one automatic
// effect there; the other is planned beside it (a plan is read only), its
// clean plan makes it read deploying, a wait, and it deploys once that
// effect ended.
func TestTwoPRsOnOneEnvQueueOneAutomaticEffect(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{
		2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone),
		4: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone),
	}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead), greenPR(4, otherHead)})
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q", got)
	}
	f.setEffects(autoEffect(2, fixHead, envVoid, staging.ByAuto, staging.EffectQueued))
	h.advance(time.Minute)
	h.autoTick()
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q while #2's effect is queued on void", got)
	}
	if got := h.autoMarks(4); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion="}) {
		t.Fatalf("#4's marks %q", got)
	}
	f.setEffects(autoEffect(2, fixHead, envVoid, staging.ByAuto, staging.EffectDone))
	f.setStatus(2, statuses(staging.StateLatest, staging.StateNone, staging.StateNone))
	h.advance(time.Minute)
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void", "auto:4:void"}) {
		t.Fatalf("deploys %q once #2's effect ended", got)
	}
}

// [staging] auto_deploy = false: magnum deploys nothing by itself and
// marks nothing.
func TestAutoDeployOffStartsNothing(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) { h.cfg.Staging.AutoDeploy = false })
	h.autoTick()
	h.autoTick()
	if got := f.planCount(); got != 0 {
		t.Fatalf("%d plans with auto_deploy off", got)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=", "bart=", "bastion="}) {
		t.Fatalf("marks %q", got)
	}
}

// The last guard: whatever the envs magnum takes, stagingPlanRefusal with
// a seen that names each env and nothing else refuses a merge that adds or
// changes a migration or changes a workflow, and nothing starts.
func TestMagnumsOwnDeployRefusesAMigrationAtTheLastGuard(t *testing.T) {
	f := &fakeStaging{}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) { h.cfg.Staging.AutoDeploy = false })
	pr, repo := h.pr(2), h.repo()
	for _, ep := range []staging.EnvPlan{
		{Env: envVoid, Tip: fakeTip, Clean: true, Migrations: []string{"db/migrate/20261105_add_coupons.rb"}},
		{Env: envVoid, Tip: fakeTip, Clean: true, MigrationEdits: []string{"db/migrate/20261101_add_codes.rb"}},
		{Env: envVoid, Tip: fakeTip, Clean: true, Workflows: true},
	} {
		plan := staging.DeployPlan{PR: staging.PR{Repo: "talkable/talkable", Number: 2, Head: fixHead}, Envs: []staging.EnvPlan{ep}}
		h.e.startAutoEffects(h.ctx, f, repo, pr, plan, plan.Envs, []StagingPlanEnv{stagingPlanEnvOf(ep, false)}, fixerAppLogin)
	}
	if got := f.deployCount(); got != 0 {
		t.Fatalf("deploys %q past the last guard", f.autoDeploys())
	}
	if got := len(h.events("staging.auto_left")); got != 3 {
		t.Fatalf("%d auto_left events, want 3", got)
	}
}

// The plan, off the tick, checks the PR again first: a head that moved
// since the tick chose it, or a PR E would refuse (a coworker's), plans
// nothing; the next tick decides again.
func TestMagnumsOwnDeployChecksThePRAgainBeforeItPlans(t *testing.T) {
	alice := greenPR(3, otherHead)
	alice.author = "alice"
	f := &fakeStaging{}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead), alice}, func(h *harness) { h.cfg.Staging.AutoDeploy = false })
	moved := h.pr(2)
	moved.HeadSHA = autoHead
	h.e.autoDeploy(h.ctx, f, stagingAutoJob{repo: h.repo(), pr: moved, envs: []staging.Env{envVoid}, deploy: []string{"void"}, fresh: true})
	h.e.autoDeploy(h.ctx, f, stagingAutoJob{repo: h.repo(), pr: h.pr(3), envs: []staging.Env{envVoid}, deploy: []string{"void"}, fresh: true})
	if got := f.planCount(); got != 0 {
		t.Fatalf("%d plans", got)
	}
	h.e.autoDeploy(h.ctx, f, stagingAutoJob{repo: h.repo(), pr: h.pr(2), envs: []staging.Env{envVoid}, deploy: []string{"void"}, fresh: true})
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q of the PR as the tick chose it", got)
	}
}

// A head's CI passed for magnum's own deploy only as magnum reads its
// checks: read at the head, one passed, none failed or runs, not all
// skipped, and GitHub's rollup (which counts superseded runs too) and the
// poll's since both say SUCCESS. A check ignore_checks names is absent: its
// failure holds nothing back.
func TestStagingCIPassedReadsTheChecksAsMagnumDoes(t *testing.T) {
	h := newHarness(t, withIgnoreChecks("Vendor Gates"))
	green := func() store.PR {
		return store.PR{HeadSHA: fixHead, CIState: new("SUCCESS"), CI: &store.CIStatus{SHA: fixHead, State: "SUCCESS", Total: 1, Passed: 1, Complete: true,
			Checks: []store.CheckResult{{Name: "rspec", State: store.CheckPassed}}}}
	}
	if why := h.e.stagingCIWait(h.ctx, "talkable/talkable", green()); why != "" {
		t.Fatalf("a passed head does not pass: %s", why)
	}
	for name, change := range map[string]func(*store.PR){
		"another commit's": func(p *store.PR) { p.CI.SHA = otherHead },
		"none passed":      func(p *store.PR) { p.CI.Passed = 0 },
		"one failed":       func(p *store.PR) { p.CI.Failed = 1 },
		"one runs":         func(p *store.PR) { p.CI.Pending = 1 },
		"all skipped":      func(p *store.PR) { p.CI.AllSkipped = true },
		"rollup pending":   func(p *store.PR) { p.CI.State = "PENDING" },
		"poll's failure":   func(p *store.PR) { p.CIState = new("FAILURE") },
		"poll never read":  func(p *store.PR) { p.CIState = nil },
		"no checks":        func(p *store.PR) { p.CI = nil },
	} {
		pr := green()
		change(&pr)
		if h.e.stagingCIWait(h.ctx, "talkable/talkable", pr) == "" {
			t.Errorf("%s: passes", name)
		}
	}
	vendor := green()
	vendor.CIState, vendor.CI.State, vendor.CI.Total, vendor.CI.Failed = new("FAILURE"), "FAILURE", 2, 1
	vendor.CI.Checks = append(vendor.CI.Checks, store.CheckResult{Name: "Vendor Gates", State: store.CheckFailed})
	if why := h.e.stagingCIWait(h.ctx, "talkable/talkable", vendor); why != "" {
		t.Errorf("a failure ignore_checks names holds the deploy back: %s", why)
	}
}

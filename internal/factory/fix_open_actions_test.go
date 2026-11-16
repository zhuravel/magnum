package factory

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
)

// The look's Actions calls as a dedicated fixer App, over a token of the
// daemon's own minted for each batch (the ports of five of the engine's
// ci_actions_test.go; T4d.4 has the other five).

// mintingCI is the fix lane's CI (PRCI) over fakeCI where fixer-app mints
// a token for each batch, as CIClients does for a dedicated fixer App
// (config's DaemonMintsActions; its mint is T4b's
// TestTheActionsBatchOfAMintingAppRunsOverATokenItsReleaseRevokes): the
// batch's client records "with fixer-app-token<N>" before each Actions
// call, and its release counts a revoke; refuse, when set, is the mint's
// error (GitHub's 422: identity.ErrActionsNotGranted). Every other
// identity's batch is fakeCI's own.
type mintingCI struct {
	*fakeCI
	mints, revokes, asked int
	refuse                error
}

func (m *mintingCI) Actions(ctx context.Context, name string) (CIActionsClient, func(), error) {
	if name != "fixer-app" {
		return m.fakeCI.Actions(ctx, name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked++
	if m.refuse != nil {
		return nil, func() {}, m.refuse
	}
	m.mints++
	return tokenCI{fakeCI: m.fakeCI, token: "fixer-app-token" + strconv.Itoa(m.mints)}, func() { m.mu.Lock(); m.revokes++; m.mu.Unlock() }, nil
}

// counts are m's mints, revokes and asks for a batch of fixer-app.
func (m *mintingCI) counts() (mints, revokes, asked int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mints, m.revokes, m.asked
}

// setRefuse sets the mint's error.
func (m *mintingCI) setRefuse(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refuse = err
}

// tokenCI is a batch's client over a token minted for it: fakeCI's calls,
// each recorded first as "with <token>".
type tokenCI struct {
	*fakeCI
	token string
}

func (c tokenCI) with() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "with "+c.token)
}

func (c tokenCI) HeadRuns(ctx context.Context, owner, repo, sha string) ([]github.WorkflowRun, error) {
	c.with()
	return c.fakeCI.HeadRuns(ctx, owner, repo, sha)
}

func (c tokenCI) RunJobs(ctx context.Context, owner, repo string, id int64) ([]github.WorkflowJob, error) {
	c.with()
	return c.fakeCI.RunJobs(ctx, owner, repo, id)
}

func (c tokenCI) RerunRun(ctx context.Context, owner, repo string, id int64) error {
	c.with()
	return c.fakeCI.RerunRun(ctx, owner, repo, id)
}

func (c tokenCI) DispatchWorkflow(ctx context.Context, owner, repo, workflow, ref string) error {
	c.with()
	return c.fakeCI.DispatchWorkflow(ctx, owner, repo, workflow, ref)
}

func (c tokenCI) DispatchedRuns(ctx context.Context, owner, repo, workflow, sha string) ([]github.WorkflowRun, error) {
	c.with()
	return c.fakeCI.DispatchedRuns(ctx, owner, repo, workflow, sha)
}

func (c tokenCI) RecentRuns(ctx context.Context, owner, repo, workflow string) ([]github.WorkflowRun, error) {
	c.with()
	return c.fakeCI.RecentRuns(ctx, owner, repo, workflow)
}

// actionsAsFixerApp is rerunLook with fixer-app, a dedicated fixer App, as
// [[repo]] ci_dispatch_as and dispatch as ci_dispatch ("" leaves it
// unset), its batches minting a token each (mintingCI).
func actionsAsFixerApp(t *testing.T, dispatch string) (*ciLookRig, *mintingCI) {
	t.Helper()
	m := &mintingCI{}
	r := newCILookRig(t, nil, func(d *Deps) {
		m.fakeCI = d.CI.(*fakeCI)
		d.CI = m
	})
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: dispatch, CIDispatchAs: "fixer-app"})
	r.githubRequires("build")
	return r, m
}

// grantWords are the words of a fixer App GitHub will not mint a token
// with Actions write.
const grantWords = "fixer-app may not use Actions: grant Actions: write on the App and accept it on the installation"

// The operator's choice of 2026-11-10: a fixer App as ci_dispatch_as. Its
// tokens carry contents and pull_requests write alone (its panes hold
// them), so the look reads the head's runs and re-runs the one that
// started no job over a token of the daemon's own with Actions write,
// minted once for the look's batch and revoked at its end; the fix lane's
// read of the re-run's attempt mints a token of its own, revoked too.
func TestTheLooksActionsCallsAsAFixerAppGoOverATokenOfTheDaemonsOwn(t *testing.T) {
	r, m := actionsAsFixerApp(t, "")
	r.setHeadRuns(headA, noJobRun())
	r.look()
	tok := "with fixer-app-token1"
	if calls := r.ci.callsOf("with "); len(calls) != 3 || slices.ContainsFunc(calls, func(c string) bool { return c != tok }) {
		t.Fatalf("calls over a minted token = %q, want the read, the jobs and the re-run with %s", calls, tok)
	}
	if n := len(r.reruns()); n != 1 {
		t.Fatalf("reruns = %d, want 1", n)
	}
	if mints, revokes, _ := m.counts(); mints != 1 || revokes != 1 {
		t.Errorf("mints = %d, revokes = %d after the look; want one, revoked", mints, revokes)
	}
	if evs := r.events(0, "fix.open_ci_rerun"); len(evs) != 1 || !strings.HasSuffix(evs[0].Text, " as fixer-app") {
		t.Errorf("fix.open_ci_rerun = %+v, want it to name fixer-app", evs)
	}
	r.clock.Add(time.Minute)
	r.tick() // the fix lane reads the re-run's attempt over a token of its own
	if mints, revokes, _ := m.counts(); mints < 2 || mints != revokes {
		t.Errorf("mints = %d, revokes = %d after the tick; want each revoked", mints, revokes)
	}
	if calls := r.ci.callsOf("with fixer-app-token2"); len(calls) == 0 {
		t.Errorf("the attempt's read went over no token of its own: %q", r.ci.callsOf("with "))
	}
}

// With ci_dispatch the look's start goes over the look's token too, and
// the fix lane's reads of the started run over one of each tick; every
// token is revoked.
func TestTheLookStartsTheCIWorkflowAsAFixerAppOverATokenOfTheDaemonsOwn(t *testing.T) {
	r, m := actionsAsFixerApp(t, "ci.yml")
	r.tick()
	r.tick()
	if calls := r.dispatches(); len(calls) != 1 {
		t.Fatalf("dispatches = %q, want one", calls)
	}
	if mints, revokes, _ := m.counts(); mints == 0 || mints != revokes {
		t.Errorf("mints = %d, revokes = %d; want each revoked", mints, revokes)
	}
	if calls := r.ci.callsOf("with "); len(calls) == 0 {
		t.Errorf("no call over a minted token")
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
}

// While GitHub will not mint the App a token with Actions write (422:
// identity.ErrActionsNotGranted), the look reads nothing, and the PR needs
// you with what to grant, not with the 403 words, which only a call to
// GitHub earns; the read is asked again settle_max later.
func TestAFixerAppThatMayNotUseActionsNeedsYouWithWhatToGrant(t *testing.T) {
	r, m := actionsAsFixerApp(t, "")
	m.setRefuse(identity.ErrActionsNotGranted)
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	v := r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: magnum cannot read the head's runs ("+grantWords+
		"); run its workflow on the PR's branch, or push")
	if strings.Contains(v.Why, "403") {
		t.Errorf("why = %q", v.Why)
	}
	if calls := r.ci.callsOf("with "); len(calls) != 0 {
		t.Fatalf("calls over a token = %q", calls)
	}
	if evs := r.events(0, "fix.open_ci_runs_error"); len(evs) != 1 || !strings.Contains(evs[0].Text, grantWords) {
		t.Errorf("fix.open_ci_runs_error = %+v, want one with what to grant", evs)
	}
	_, _, asked := m.counts()
	m.setRefuse(nil) // granted: the next read, settle_max on, re-runs the run
	r.clock.Add(r.cfg.Pipeline.SettleMax.Duration)
	r.touch(shopPR)
	r.tick()
	if _, _, again := m.counts(); again == asked {
		t.Fatal("the read was not asked again settle_max on")
	}
	if n := len(r.reruns()); n != 1 {
		t.Errorf("reruns = %d once granted, want 1", n)
	}
}

// With ci_dispatch the refused mint needs you the same way, before any
// start: a start would fail on the same mint.
func TestAFixerAppThatMayNotUseActionsStartsNothing(t *testing.T) {
	r, m := actionsAsFixerApp(t, "ci.yml")
	m.setRefuse(identity.ErrActionsNotGranted)
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "magnum cannot read the head's runs ("+grantWords+")")
	if s := r.started(); !s.At.IsZero() || s.Failed != "" || s.Refused != "" {
		t.Errorf("the start's record = %+v, want none", s)
	}
	if calls := r.dispatches(); len(calls) != 0 {
		t.Errorf("dispatched %q", calls)
	}
}

// GitHub refuses the token of the re-run (the App lost Actions after the
// read): the record says so after the mint, the PR needs you with what to
// grant in place of the 403 words, and the head is not re-run again.
func TestAReRunAsAnAppThatMayNotUseActionsFailsWithWhatToGrant(t *testing.T) {
	r, m := actionsAsFixerApp(t, "")
	r.setHeadRuns(headA, noJobRun())
	r.pause(time.Time{}, "lunch")
	r.tick()
	r.tick() // read under the pause, the re-run held
	m.setRefuse(identity.ErrActionsNotGranted)
	if err := RemovePause(r.layout); err != nil {
		t.Fatal(err)
	}
	r.touch(shopPR)
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: magnum's re-run of run 42673098082 of ci.yml failed ("+
		grantWords+"); re-run it on GitHub")
	_, _, asked := m.counts()
	m.setRefuse(nil)
	r.clock.Add(30 * time.Minute)
	r.touch(shopPR)
	r.tick()
	if calls := r.reruns(); len(calls) != 0 {
		t.Fatalf("reruns = %q", calls)
	}
	if _, _, again := m.counts(); again != asked {
		t.Errorf("asked %d more batches after the refusal", again-asked)
	}
	if evs := r.events(0, "fix.open_ci_rerun_failed"); len(evs) != 1 || strings.Contains(evs[0].Text, "403") ||
		!strings.Contains(evs[0].Text, grantWords) {
		t.Errorf("fix.open_ci_rerun_failed = %+v", evs)
	}
}

// The batch's client is had after the start's record, as the engine's
// startCI asks for it (a mint is no start): a start the factory refuses
// (the PR changes its own workflows) mints no token at all, where the
// head's runs were read already.
func TestARefusedStartMintsNoToken(t *testing.T) {
	r, m := actionsAsFixerApp(t, "ci.yml")
	r.magnumCI(func(c *FixCIPR) { c.Files.Paths = []string{"app/models/order.rb", ".github/workflows/ci.yml"} })
	w := r.work(r.w.ID)
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.CIRerun(fixwork.CIRerun{Head: headA, ReadAt: r.clock.Now()}) // read: no run started without a job
	}); err != nil {
		t.Fatal(err)
	}
	r.look()
	r.wantOpen(fixwork.OpenNeedsYou, "magnum does not start ci.yml (the PR changes its own workflows or actions)")
	if _, _, asked := m.counts(); asked != 0 {
		t.Errorf("%d batches of fixer-app asked for a refused start, want none", asked)
	}
}

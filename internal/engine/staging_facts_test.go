package engine

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/waits"
)

// The words staging ends a deploy with when the resolver gave up start as
// waits says them, so the reason states them once.
func TestTheResolversPrefixIsWaits(t *testing.T) {
	if staging.ResolverGaveUp != waits.ResolverGaveUp {
		t.Errorf("staging %q, waits %q", staging.ResolverGaveUp, waits.ResolverGaveUp)
	}
}

// Every refusal of a PR's base starts with waits.LeftForBase, which the
// screens tell a base not yours by: a default branch not known yet, a
// coworker's branch, a branch no PR heads, a loop.
func TestEveryBaseRefusalStartsWithLeftForBase(t *testing.T) {
	stacked := func(n int, head, base, headRef, author string) prSpec {
		p := greenPR(n, head)
		p.base, p.headRef = base, headRef
		if author != "" {
			p.author = author
		}
		return p
	}
	h := autoHarness(t, &fakeStaging{}, []prSpec{stacked(5, fixHead, "six", "five", ""), stacked(6, otherHead, "master", "six", "alice"),
		stacked(7, autoHead, "release", "seven", ""), stacked(8, fixHead, "nine", "eight", ""), stacked(9, otherHead, "eight", "nine", "")},
		func(h *harness) { h.cfg.Staging.AutoDeploy = false })
	prs := []store.PR{h.pr(5), h.pr(6), h.pr(7), h.pr(8), h.pr(9)}
	p := &stagingAutoPass{e: h.e, repo: h.repo(), prs: prs}
	unknown := &stagingAutoPass{e: h.e, repo: store.Repo{Owner: "talkable", Name: "talkable"}, prs: prs}
	for _, why := range []string{p.stagingAutoBase(h.pr(5)), p.stagingAutoBase(h.pr(7)), p.stagingAutoBase(h.pr(8)), unknown.stagingAutoBase(h.pr(5))} {
		if !strings.HasPrefix(why, waits.LeftForBase) {
			t.Errorf("%q does not start with %q", why, waits.LeftForBase)
		}
	}
}

// The record keeps what an outdated env holds, for the cell's reason and
// the card's line: whether its newest successful deployment holds the PR
// commit it runs (Live, and then when it was deployed), what the commits
// after it change and the migrations among them, and whether that diff was
// read; who pushed that commit (the PR's last deploy there, when it pushed
// InTip) and how the last deploy of the head there ended. It reads back the
// same.
func TestTheStagingRecordKeepsWhatAnOutdatedEnvHolds(t *testing.T) {
	deployed := time.Date(2026, 12, 3, 13, 22, 0, 0, time.UTC)
	const mig = "db/migrate/20261201000000_add_x.rb"
	ss := []staging.EnvStatus{
		{Env: envVoid, State: staging.StateOutdated, InTip: otherHead, Behind: 1, InTipLive: true, DeployedAt: deployed,
			After: []string{"app/x.rb", mig, "spec/x_spec.rb"}, AfterN: 4, AfterMigrations: []string{mig}, AfterRead: true},
		{Env: envBart, State: staging.StateOutdated, InTip: otherHead, Behind: 2, DeployedAt: deployed, After: []string{"app/x.rb"}, AfterN: 1, AfterRead: true},
		{Env: envBastion, State: staging.StateLatest, InTip: fixHead, InTipLive: true, DeployedAt: deployed},
	}
	lasts := map[string]StagingLast{
		envVoid.Name: {Head: otherHead, By: "you", At: deployed.Add(-time.Hour), Class: StagingLastDone, Pushed: true},
		envBart.Name: {Head: fixHead, By: "magnum", At: deployed, Class: StagingLastResolverGaveUp, Why: staging.ResolverGaveUp + " had its 2 tries: db/schema.rb"},
	}
	rec := stagingRecordOf(fixHead, ss, lasts)
	v, b, l := rec.Envs[0], rec.Envs[1], rec.Envs[2]
	if !v.Live || !v.DeployedAt.Equal(deployed) || !slices.Equal(v.After, ss[0].After) || v.AfterN != 4 || !v.AfterRead ||
		!slices.Equal(v.AfterMigrations, []string{mig}) {
		t.Errorf("a live outdated env: %+v", v)
	}
	if v.By != "you" || !v.ByAt.Equal(deployed.Add(-time.Hour)) || v.LastClass != "" {
		t.Errorf("a live outdated env's push: by %q at %v, last %q; want you, an hour before, none of the head", v.By, v.ByAt, v.LastClass)
	}
	if b.Live || !b.DeployedAt.IsZero() || b.AfterN != 1 || b.By != "" || b.LastClass != StagingLastResolverGaveUp || b.LastWhy != lasts[envBart.Name].Why {
		t.Errorf("an outdated env that is not live, whose deploy of the head gave up: %+v", b)
	}
	if !l.Live || !l.DeployedAt.Equal(deployed) || l.AfterRead || l.After != nil {
		t.Errorf("a latest env: %+v", l)
	}
	for _, l := range []StagingLast{
		{Head: otherHead, By: "you", At: deployed, Class: StagingLastFailed},            // it never pushed
		{Head: autoHead, By: "you", At: deployed, Class: StagingLastDone, Pushed: true}, // it pushed another commit
	} {
		if e := stagingRecordOf(fixHead, ss[:1], map[string]StagingLast{envVoid.Name: l}).Envs[0]; e.By != "" || !e.ByAt.IsZero() {
			t.Errorf("a last deploy that did not push %s names who pushed it: %q at %v (%+v)", otherHead[:7], e.By, e.ByAt, l)
		}
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ParseStagingRecord(string(raw))
	if !ok || !reflect.DeepEqual(got, rec) {
		t.Errorf("read back %+v, want %+v", got, rec)
	}
}

// The PR's last deploy to an env is kept past the day its deploy record
// stays, and another PR's deploy to the env since leaves it: who pushed
// the commit the env holds, and when, still show 30 hours later. A late
// event of an older deploy does not replace it.
func TestTheLastDeployOfAnEnvIsKeptPastADay(t *testing.T) {
	f := &fakeStaging{}
	h := deployHarness(t, f)
	at := h.clock.Now()
	end := testEffect(9, staging.StepConfirm, staging.EffectDone)
	end.Updated = at
	h.e.stagingEvent(end, staging.StepConfirm, staging.PhaseOK, "a deployment holds the merge")
	other := testEffect(4, staging.StepConfirm, staging.EffectDone)
	other.ID, other.PR, other.Updated = "void-3-20261005t110000-abcd", staging.PR{Repo: "talkable/talkable", Number: 3, Head: otherHead}, at.Add(time.Hour)
	h.e.stagingEvent(other, staging.StepConfirm, staging.PhaseOK, "a deployment holds the merge")
	older := testEffect(5, staging.StepWatch, staging.EffectFailed)
	older.ID, older.Updated, older.Why = "void-2-20261004t100000-abcd", at.Add(-time.Hour), "ci.yml failed on the merge (failure)"
	h.e.stagingEvent(older, staging.StepWatch, staging.PhaseFail, "ci.yml failed")
	f.setStatus(2, []staging.EnvStatus{{Env: envVoid, State: staging.StateLatest, InTip: fixHead, InTipLive: true, DeployedAt: at},
		{Env: envBart, State: staging.StateNone}, {Env: envBastion, State: staging.StateNone}})
	h.advance(30 * time.Hour)
	h.autoTick()
	if recs := h.stagingDeployRecords(2); len(recs) != 0 {
		t.Fatalf("deploy records 30 hours later: %+v", recs)
	}
	rec, ok := h.stagingRecord(2)
	if !ok {
		t.Fatal("no staging record")
	}
	if e := rec.Envs[0]; e.By != "you" || !e.ByAt.Equal(at) || e.LastClass != StagingLastDone {
		t.Errorf("%s: by %q at %v, last %q; want you at %v, done", e.Env, e.By, e.ByAt, e.LastClass, at)
	}
}

// How a deploy ended is its class: runner lost, the resolver gave up,
// unconfirmed, cancelled, stopped for you, failed or done.
func TestADeploysEndHasItsClass(t *testing.T) {
	for _, c := range []struct {
		r    StagingDeployRecord
		want string
	}{
		{StagingDeployRecord{State: staging.EffectDone}, StagingLastDone},
		{StagingDeployRecord{State: staging.EffectDone, Why: staging.NotConfirmed + ": no deployment"}, StagingLastUnconfirmed},
		{StagingDeployRecord{State: staging.EffectCancelled}, StagingLastCancelled},
		{StagingDeployRecord{State: staging.EffectNeedsYou}, StagingLastNeedsYou},
		{StagingDeployRecord{State: staging.EffectFailed, Why: "ci.yml failed on the merge: " + staging.RunnerLost + " (rspec)"}, StagingLastRunnerLost},
		{StagingDeployRecord{State: staging.EffectFailed, Why: staging.ResolverGaveUp + " had its 2 tries: db/schema.rb"}, StagingLastResolverGaveUp},
		{StagingDeployRecord{State: staging.EffectFailed, Why: "ci.yml failed on the merge (failure)"}, StagingLastFailed},
		{StagingDeployRecord{State: staging.EffectRunning}, ""},
	} {
		if got := stagingLastClass(c.r); got != c.want {
			t.Errorf("%s %q: %q, want %q", c.r.State, c.r.Why, got, c.want)
		}
	}
}

// Every disposition of magnum's own deploy on an env it would deploy is in
// the record, with its words: off, held by a drain or a pause, a retry's
// wait, the first env alone for a PR on none, the default branch's CI, a
// draft and a fix loop at work. Before, off, a hold, a retry and the
// first-env rule left the env without a mark.
func TestEveryAutomaticDispositionIsRecorded(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range []struct {
		name     string
		ss       []staging.EnvStatus
		spec     func(prSpec) prSpec
		mod      func(*harness)
		set      func(*harness)
		env      staging.Env
		auto, in string
	}{
		{name: "auto off", mod: func(h *harness) { h.cfg.Staging.AutoDeploy = false }, auto: StagingAutoOff, in: "auto_deploy = false"},
		{name: "a drain", set: func(h *harness) { h.e.setKV(h.ctx, KVDaemonDraining, Drain{Since: h.clock.Now()}.Value()) },
			auto: StagingAutoHeld, in: "draining for a restart (magnum daemon-restart --drain) since "},
		{name: "a pause", set: func(h *harness) {
			h.e.setKV(h.ctx, store.KVDaemonPaused, "1")
			h.e.setKV(h.ctx, store.KVDaemonPausedReason, "for the demo")
		}, auto: StagingAutoHeld, in: "your magnum pause: for the demo"},
		{name: "a retry's wait", set: func(h *harness) {
			h.e.setKV(h.ctx, kvPRStagingAuto(h.pr(2).ID), `{"head":"`+fixHead+`","retry":{"`+envVoid.Name+`":{"fails":1,"at":"`+
				h.clock.Now().Add(5*time.Minute).UTC().Format(time.RFC3339)+`","why":"its plan failed: exit 1"}}}`)
		}, auto: StagingAutoRetry, in: "try 1 failed: its plan failed: exit 1; magnum tries again at "},
		{name: "not the first env", ss: statuses(staging.StateNone, staging.StateNone, staging.StateNone), env: envBart,
			auto: StagingAutoFirst, in: envVoid.Name},
		{name: "the default branch's CI", set: func(h *harness) {
			h.gh.mu.Lock()
			h.gh.commitChecks = map[string][]github.Check{masterTip: {{Name: "rspec", State: github.CheckPending, WorkflowFile: "ci.yml"}}}
			h.gh.mu.Unlock()
			h.e.setKV(h.ctx, kvPRStagingAuto(h.pr(2).ID), `{"head":"`+fixHead+`","clean":{"`+envVoid.Name+`":"`+fakeTip+`"}}`)
		}, auto: StagingAutoMasterCI, in: "master's CI is running at " + masterTip[:7]},
		{name: "a draft", spec: func(s prSpec) prSpec {
			s.draft = true
			return s
		}, auto: StagingAutoWaits, in: "it is a draft"},
		{name: "a fix loop", set: func(h *harness) {
			raw := rowJSON(FixState{Cycle: 1, Cap: 3, Phase: fixwork.FixPhaseReviewing, Head: fixHead, StartedAt: h.clock.Now()})
			if err := h.st.SetKV(h.ctx, KVPRFix(h.pr(2).ID), raw); err != nil {
				h.t.Fatal(err)
			}
		}, auto: StagingAutoWaits, in: "a fix loop works on it"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ss := cmpOr(c.ss, statuses(staging.StateOutdated, staging.StateNone, staging.StateNone))
			spec := greenPR(2, fixHead)
			if c.spec != nil {
				spec = c.spec(spec)
			}
			f := &fakeStaging{status: map[int][]staging.EnvStatus{2: ss}}
			var mods []func(*harness)
			if c.mod != nil {
				mods = append(mods, c.mod)
			}
			h := autoHarness(t, f, []prSpec{spec}, mods...)
			if c.set != nil {
				c.set(h)
			}
			h.autoTick()
			h.autoTick()
			env := c.env
			if env.Name == "" {
				env = envVoid
			}
			rec, _ := h.stagingRecord(2)
			i := slices.IndexFunc(rec.Envs, func(e StagingEnv) bool { return e.Env == env.Name })
			if i < 0 {
				t.Fatalf("no %s in %+v", env.Name, rec)
			}
			if e := rec.Envs[i]; e.Auto != c.auto || e.AutoWhy == "" || !strings.Contains(e.AutoWhy, c.in) {
				t.Errorf("%s: %q %q, want %q with %q", env.Name, e.Auto, e.AutoWhy, c.auto, c.in)
			}
			if c.auto != StagingAutoFirst && f.deployCount() != 0 {
				t.Errorf("deploys %q", f.autoDeploys())
			}
		})
	}
}

// cmpOr is a when it has statuses, else b.
func cmpOr(a, b []staging.EnvStatus) []staging.EnvStatus {
	if len(a) > 0 {
		return a
	}
	return b
}

// [staging] auto_deploy = false: magnum deploys nothing by itself, plans
// nothing, and marks the envs it would deploy off, so the screen says why
// the env is behind: the outdated env of a PR, and every env of a PR on
// none.
func TestAutoDeployOffMarksButNeverDeploys(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{
		2: statuses(staging.StateOutdated, staging.StateLatest, staging.StateNone),
		4: statuses(staging.StateNone, staging.StateNone, staging.StateNone),
	}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead), greenPR(4, otherHead)}, func(h *harness) { h.cfg.Staging.AutoDeploy = false })
	h.autoTick()
	h.autoTick()
	if got := f.planCount(); got != 0 || f.deployCount() != 0 {
		t.Fatalf("%d plans, deploys %q with auto_deploy off", got, f.autoDeploys())
	}
	off := envVoid.Name + "=" + StagingAutoOff
	if got := h.autoMarks(2); !slices.Equal(got, []string{off, envBart.Name + "=", envBastion.Name + "="}) {
		t.Errorf("#2's marks %q", got)
	}
	if got := h.autoMarks(4); !slices.Equal(got, []string{off, envBart.Name + "=" + StagingAutoOff, envBastion.Name + "=" + StagingAutoOff}) {
		t.Errorf("#4's marks %q", got)
	}
	if got := h.autoWhy(2, envVoid.Name); got != stagingAutoOffWords {
		t.Errorf("why %q", got)
	}
}

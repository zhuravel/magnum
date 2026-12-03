package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A drain (a restart's or a reboot's) and your `magnum pause` hold
// magnum's own deploys as they hold the other automatic work: no plan, no
// deploy, no deploys mark (the PR keeps E; its env reads held, with what
// holds it), even for a PR whose plan was
// clean before the hold and that waits for its turn; an effect of it
// already live keeps its mark. Once the hold lifts, the next tick deploys.
func TestADrainOrAPauseHoldsMagnumsOwnDeploys(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range stagingAutoHolds {
		if c.restarts { // its first idle tick under the hold restarts the daemon
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			f := &fakeStaging{status: map[int][]staging.EnvStatus{
				2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone),
				4: statuses(staging.StateNone, staging.StateOutdated, staging.StateNone),
				6: statuses(staging.StateNone, staging.StateNone, staging.StateOutdated),
			}}
			h := autoHarness(t, f, []prSpec{greenPR(2, fixHead), greenPR(4, otherHead), greenPR(6, autoHead)}) // its first tick decides nothing: no Refresh had returned
			// #6's plan on bastion was clean before the hold: it waits for its turn.
			h.e.setKV(h.ctx, kvPRStagingAuto(h.pr(6).ID), `{"head":"`+autoHead+`","clean":{"bastion":"`+fakeTip+`"}}`)
			c.hold(h)
			f.setEffects(autoEffect(4, otherHead, envBart, staging.ByAuto, staging.EffectRunning))
			h.autoTick()
			h.advance(time.Minute)
			h.autoTick()
			if got := f.planCount(); got != 0 {
				t.Fatalf("%d plans under %s", got, c.name)
			}
			if got := h.autoMarks(2); !slices.Equal(got, []string{"void=" + StagingAutoHeld, "bart=", "bastion="}) || h.autoWhy(2, "void") == "" {
				t.Fatalf("#2's marks under %s %q: held, with what holds it, and it keeps E", c.name, got)
			}
			if got := h.autoMarks(6); !slices.Equal(got, []string{"void=", "bart=", "bastion=" + StagingAutoHeld}) {
				t.Fatalf("#6's marks under %s %q: its clean plan waits, and it keeps E", c.name, got)
			}
			if got := h.autoMarks(4); !slices.Equal(got, []string{"void=", "bart=deploys", "bastion="}) {
				t.Fatalf("#4's marks under %s %q: its live effect keeps its mark", c.name, got)
			}
			c.lift(h)
			h.advance(time.Minute)
			h.autoTick()
			h.autoTick()
			if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void", "auto:6:bastion"}) {
				t.Fatalf("deploys %q once %s lifted", got, c.name)
			}
		})
	}
}

// An env is planned before it reads deploys: of two PRs outdated on void,
// the first is planned and deployed, and the second, which waits for the
// plan slot, keeps E meanwhile; it is planned at the next tick while the
// first's effect still runs on void (a plan is read only), and its merge
// adds a migration: it reads left, E in needs you, at once, not only once
// the first's effect ended.
func TestAPRWaitingForItsTurnIsPlannedBeforeItReadsDeploying(t *testing.T) {
	plan := func(pr staging.PR, envs []staging.Env) (staging.DeployPlan, error) {
		p := staging.DeployPlan{PR: pr}
		for _, e := range envs {
			ep := staging.EnvPlan{Env: e, Tip: fakeTip, Clean: true}
			if pr.Number == 3 {
				ep.Migrations = []string{"db/migrate/20261105_add_coupons.rb"}
			}
			p.Envs = append(p.Envs, ep)
		}
		return p, nil
	}
	f := &fakeStaging{plan: plan, status: map[int][]staging.EnvStatus{
		2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone),
		3: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone),
	}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead), greenPR(3, otherHead)})
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q", got)
	}
	if got := h.autoMarks(3); !slices.Equal(got, []string{"void=" + StagingAutoWaits, "bart=", "bastion="}) || h.autoWhy(3, "void") != stagingSlotWords {
		t.Fatalf("#3's marks before its plan %q (%q): it waits for the plan slot, and keeps E until a plan says magnum deploys it", got, h.autoWhy(3, "void"))
	}
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 2 {
		t.Fatalf("%d plans, want #3's beside #2's effect", got)
	}
	h.autoTick()
	if got := h.autoMarks(3); !slices.Equal(got, []string{"void=left", "bart=", "bastion="}) {
		t.Fatalf("#3's marks after its plan %q", got)
	}
	if why := h.autoWhy(3, "void"); why != "its merge adds 1 migration: db/migrate/20261105_add_coupons.rb" {
		t.Errorf("#3's why %q", why)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion="}) {
		t.Errorf("#2's marks %q", got)
	}
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Errorf("deploys %q", got)
	}
}

// While a PR's plan is in flight (here one that outlasts a tick), the PR
// keeps reading deploying on the envs it plans, and no other PR of the
// repository reads deploying (it waits for the plan slot, saying so): one
// plan per repository at a time, and a PR reads
// deploying only once its plan is on its way. Once the plan returned, the
// other PR is planned and deployed.
func TestAPlanInFlightKeepsItsPRDeployingAndMarksNoOther(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{
		2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone),
		3: statuses(staging.StateNone, staging.StateOutdated, staging.StateNone),
	}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead), greenPR(3, otherHead)})
	gate := make(chan struct{})
	f.mu.Lock()
	f.planGate = gate
	f.mu.Unlock()
	h.tick() // #2's plan waits on its gate, off the tick
	for range 2 {
		h.advance(time.Minute)
		h.tick()
		if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion="}) {
			t.Fatalf("#2's marks while its plan is in flight %q", got)
		}
		if got := h.autoMarks(3); !slices.Equal(got, []string{"void=", "bart=" + StagingAutoWaits, "bastion="}) {
			t.Fatalf("#3's marks while #2's plan is in flight %q: no plan of it is on its way, it waits for the slot", got)
		}
	}
	close(gate)
	h.e.stagingWG.Wait()
	if got := f.planCount(); got != 1 {
		t.Fatalf("%d plans while #2's ran, want 1", got)
	}
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void", "auto:3:bart"}) {
		t.Fatalf("deploys %q", got)
	}
}

// A clean plan is kept with the env's tip it was clean on: while the PR
// waits for its turn (its env busy) it is not planned again, and once the
// env's tip moved (a coworker's push) it is planned again on the new tip.
func TestAMovedTipPlansAWaitingPRAgain(t *testing.T) {
	waiting := statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)
	waiting[0].Tip = fakeTip
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: waiting}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	f.setEffects(autoEffect(4, otherHead, envVoid, staging.ByAuto, staging.EffectRunning))
	h.autoTick()
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 1 {
		t.Fatalf("%d plans while void is busy, want 1", got)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion="}) {
		t.Fatalf("#2's marks while it waits for its turn %q", got)
	}
	moved := slices.Clone(waiting)
	moved[0].Tip = "8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d"
	f.setStatus(2, moved)
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 2 {
		t.Fatalf("%d plans once void's tip moved, want 2", got)
	}
	if got := f.deployCount(); got != 0 {
		t.Fatalf("%d deploys while void is busy", got)
	}
}

// What magnum's own deploy found of a PR (pr.<id>.staging_auto) goes with
// the PR: once it is no longer open, the next tick drops it.
func TestAClosedPRsAutomaticDeployRecordIsDropped(t *testing.T) {
	f := &fakeStaging{plan: migrationPlan, status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	k := kvPRStagingAuto(h.pr(2).ID)
	if _, ok := h.kvOf(k); !ok {
		t.Fatalf("no %s after the plan left void to you", k)
	}
	h.closeOnGitHub(2, "CLOSED")
	h.autoTick()
	if v, ok := h.kvOf(k); ok {
		t.Fatalf("%s = %s after the PR closed", k, v)
	}
}

// A failure that may pass (here the plan's) is tried again after a wait,
// at the same head: the env deploys once the plan works. Meanwhile the PR
// keeps E, and an event says when the next try comes.
func TestAPlanThatFailsOnceIsTriedAgainAtTheSameHead(t *testing.T) {
	fails := 1
	plan := func(pr staging.PR, envs []staging.Env) (staging.DeployPlan, error) {
		if fails > 0 {
			fails--
			return staging.DeployPlan{}, errors.New("fetch origin: connection reset")
		}
		p := staging.DeployPlan{PR: pr}
		for _, e := range envs {
			p.Envs = append(p.Envs, staging.EnvPlan{Env: e, Tip: fakeTip, Clean: true})
		}
		return p, nil
	}
	f := &fakeStaging{plan: plan, status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	if got := f.planCount(); got != 1 || f.deployCount() != 0 {
		t.Fatalf("%d plans, deploys %q", got, f.autoDeploys())
	}
	if ev := h.events("staging.auto_retry"); len(ev) != 1 || !strings.Contains(ev[0].Message, "(try 1 failed): its plan failed: fetch origin: connection reset") {
		t.Fatalf("retry events %+v", ev)
	}
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 1 {
		t.Fatalf("%d plans a minute after the failure, want the wait", got)
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=" + StagingAutoRetry, "bart=", "bastion="}) || !strings.Contains(h.autoWhy(2, "void"), "magnum's deploy failed once; it tries again at ") || !strings.Contains(h.autoWhy(2, "void"), " (try 2 of 4): its plan failed: fetch origin: connection reset") {
		t.Fatalf("marks while the next try waits %q (%q)", got, h.autoWhy(2, "void"))
	}
	h.advance(time.Minute)
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q once the plan worked", got)
	}
	if got := len(h.events("staging.auto_left")); got != 0 {
		t.Errorf("%d auto_left events", got)
	}
}

// A failure that repeats is tried again three times, within half an hour
// (2, 8 and 20 minutes later); the fourth leaves the env to you at that
// head, with the error and the tries, and it is not planned again.
func TestAPlanThatFailsFourTimesLeavesTheEnvToYou(t *testing.T) {
	plan := func(staging.PR, []staging.Env) (staging.DeployPlan, error) {
		return staging.DeployPlan{}, errors.New("fetch origin: connection reset")
	}
	f := &fakeStaging{plan: plan, status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	for i, wait := range []time.Duration{2 * time.Minute, 8 * time.Minute, 20 * time.Minute} {
		h.advance(wait)
		h.autoTick()
		if got := f.planCount(); got != i+2 {
			t.Fatalf("%d plans after %s, want %d", got, wait, i+2)
		}
	}
	h.autoTick()
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=left", "bart=", "bastion="}) {
		t.Fatalf("marks %q", got)
	}
	if why := h.autoWhy(2, "void"); why != "its plan failed: fetch origin: connection reset (4 tries)" {
		t.Errorf("void's why %q", why)
	}
	h.advance(time.Hour)
	h.autoTick()
	if got := f.planCount(); got != 4 {
		t.Errorf("%d plans an hour later, want 4", got)
	}
}

// Only your own work: magnum deploys by itself a PR whose base is the
// default branch, or another open PR of yours whose own base chain ends
// there through your PRs alone. A PR stacked on alice's PR, or on a chain
// that reaches hers, carries her unmerged commits: it is left to you,
// saying why, and E stays yours.
func TestMagnumDeploysOnlyAPRWhoseBaseChainIsYours(t *testing.T) {
	storetest.Parallel(t)
	stacked := func(n int, head, base, headRef, author string) prSpec {
		p := greenPR(n, head)
		p.base, p.headRef = base, headRef
		if author != "" {
			p.author = author
		}
		return p
	}
	for _, c := range []struct {
		name    string
		prs     []prSpec
		deploys []string
		why     string
	}{
		{name: "on the default branch", prs: []prSpec{stacked(5, fixHead, "master", "five", "")}, deploys: []string{"auto:5:void"}},
		{name: "stacked on your PR", prs: []prSpec{stacked(5, fixHead, "six", "five", ""), stacked(6, otherHead, "master", "six", "")},
			deploys: []string{"auto:5:void"}},
		{name: "stacked on alice's PR", prs: []prSpec{stacked(5, fixHead, "six", "five", ""), stacked(6, otherHead, "master", "six", "alice")},
			why: "its base is alice's branch six (#6), not yours"},
		{name: "a chain through alice's PR", prs: []prSpec{stacked(5, fixHead, "six", "five", ""), stacked(6, otherHead, "seven", "six", ""),
			stacked(7, autoHead, "master", "seven", "alice")}, why: "its base is alice's branch seven (#7), not yours"},
		{name: "a branch no PR heads", prs: []prSpec{stacked(5, fixHead, "release", "five", "")},
			why: "its base release is neither the default branch nor an open PR of yours"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeStaging{status: map[int][]staging.EnvStatus{5: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
			h := autoHarness(t, f, c.prs)
			h.autoTick()
			h.autoTick()
			if got := f.autoDeploys(); !slices.Equal(got, c.deploys) {
				t.Fatalf("deploys %q, want %q", got, c.deploys)
			}
			if c.why == "" {
				return
			}
			if got := h.autoMarks(5); !slices.Equal(got, []string{"void=left", "bart=", "bastion="}) {
				t.Fatalf("#5's marks %q", got)
			}
			if why := h.autoWhy(5, "void"); why != c.why {
				t.Errorf("#5's why %q, want %q", why, c.why)
			}
		})
	}
}

// A deploy queued behind another one on its env whose record a lost event
// never wrote (or one queued before the event at queue time existed) gets
// its record from its journal at the next tick: every view then reads it
// as deploying the head.
func TestAQueuedDeployWithoutARecordGetsOneFromItsJournal(t *testing.T) {
	f := &fakeStaging{}
	h := newHarness(t, withStagings(f), withMirrors)
	h.open(greenPR(2, fixHead))
	h.startup()
	queued := autoEffect(2, fixHead, envVoid, staging.ByCLI, staging.EffectQueued)
	queued.Seq, queued.Step, queued.Why = 1, staging.StepClaim, "waiting for the env"
	f.setEffects(queued)
	h.autoTick()
	values, err := h.st.KVValues(h.ctx, KVStagingDeploys)
	if err != nil {
		t.Fatal(err)
	}
	recs := StagingDeploysOf(values, "talkable/talkable", 2)
	if len(recs) != 1 || recs[0].Effect != string(queued.ID) || !recs[0].Live() || recs[0].Head != fixHead || recs[0].State != staging.EffectQueued {
		t.Fatalf("records %+v, want the queued deploy's", recs)
	}
}

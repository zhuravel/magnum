package factory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
)

// Which identity mints a token of the daemon's own for the fix lane's
// Actions calls, and the push's start of the CI workflow over such a
// token: the five ports of the engine's ci_actions_test.go the T4d index
// gives T4d.4 (T4d.5's five are fix_open_actions_test.go's). Every Actions
// call of the factory's goes through PRCI.Actions, which is CIClients in
// the daemon: an identity's own client, or for a dedicated fixer App
// (config's DaemonMintsActions) its client over a token minted for the
// batch.

// pushedAsFixerApp is pushedCIRig whose [[repo]] ci_dispatch_as is
// fixer-app, a dedicated fixer App whose batches mint a token each
// (mintingCI).
func pushedAsFixerApp(t *testing.T) (*ciRig, *mintingCI) {
	t.Helper()
	m := &mintingCI{}
	r := pushedCIRigOn(t, func(d *Deps) {
		m.fakeCI = d.CI.(*fakeCI)
		d.CI = m
	}, "app/models/order.rb")
	r.cfg.Repos[len(r.cfg.Repos)-1].CIDispatchAs = "fixer-app"
	return r, m
}

// After a push the factory made, the read of the workflow's newest runs and
// the start go over one token of the daemon's own, released after.
func TestAPushMagnumMadeStartsTheCIWorkflowAsAFixerAppOverOneToken(t *testing.T) {
	r, m := pushedAsFixerApp(t)
	r.clock.Add(ciPushGrace)
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); len(calls) != 1 {
		t.Fatalf("dispatches = %q, want one", calls)
	}
	if calls := r.ci.callsOf("with "); !slices.Equal(calls, []string{"with fixer-app-token1", "with fixer-app-token1"}) {
		t.Errorf("calls over a minted token = %q, want the read and the start with token 1", calls)
	}
	if mints, revokes, _ := m.counts(); mints != 1 || revokes != 1 {
		t.Errorf("mints = %d, revokes = %d; want one, revoked", mints, revokes)
	}
}

// While a run of the PR's branch is in progress, the push's start waits,
// and every tick reads the workflow's newest runs again: as a fixer App,
// over a token of that tick's own, revoked by the tick's end, so no token
// outlives the tick that minted it; nothing starts meanwhile.
func TestAPushMagnumMadeThatWaitsOnTheBranchsRunMintsOneTokenPerTick(t *testing.T) {
	r, m := pushedAsFixerApp(t)
	r.ci.mu.Lock()
	r.ci.recent = []github.WorkflowRun{{ID: 7, Status: "in_progress", HeadSHA: headA, HeadBranch: "fix-totals", Event: "workflow_dispatch"}}
	r.ci.mu.Unlock()
	r.clock.Add(ciPushGrace)
	for tick := 1; tick <= 3; tick++ {
		r.tick()
		if mints, revokes, _ := m.counts(); mints != tick || revokes != mints {
			t.Fatalf("after tick %d: mints = %d, revokes = %d; want one per tick, each revoked", tick, mints, revokes)
		}
		r.clock.Add(30 * time.Second)
	}
	if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
		t.Errorf("dispatched %q while a run of the branch ran", calls)
	}
}

// After a push the factory made, a ci_dispatch_as App that may not use
// Actions (GitHub refuses the mint: identity.ErrActionsNotGranted) cannot
// read the branch's runs nor start the workflow: the start records why,
// with what to grant, after one ask for a token, and the next ticks ask
// for none (a read that fails would be asked again every tick).
func TestAPushMagnumMadeAsAnAppThatMayNotUseActionsMintsOnce(t *testing.T) {
	r, m := pushedAsFixerApp(t)
	m.setRefuse(fmt.Errorf("identity fixer-app: mint an Actions token: %w (The permissions requested are not granted to this installation.)",
		identity.ErrActionsNotGranted))
	r.clock.Add(ciPushGrace)
	r.tick()
	r.clock.Add(time.Minute)
	r.tick()
	r.tick()
	if _, _, asked := m.counts(); asked != 1 {
		t.Errorf("tokens asked %d times, want once", asked)
	}
	if s := r.shopWork().CIDispatch; s.Head != headB || s.At.IsZero() || s.Failed != actionsNotGranted("fixer-app") {
		t.Errorf("the start's record = %+v, want the refusal's words", s)
	}
	if evs := r.events(0, "fix.push_ci_dispatch_failed"); len(evs) != 1 || strings.Contains(evs[0].Text, "403") {
		t.Errorf("fix.push_ci_dispatch_failed = %+v", evs)
	}
}

// mintsFor is the fix lane's CI clients (CIClients) over cfg's rule of
// which identity mints (DaemonMintsActions), as the factory daemon wires
// them: each identity's own client, and a source that mints for any App
// asked, counting the mints by identity.
func mintsFor(cfg *config.Config) (*CIClients, map[string]*github.Client, map[string]int) {
	clients, mints := map[string]*github.Client{}, map[string]int{}
	client := func(name string) (*github.Client, error) {
		if clients[name] == nil {
			clients[name] = &github.Client{Run: &execx.Fake{}, Env: map[string]string{"GH_CONFIG_DIR": "/" + name}}
		}
		return clients[name], nil
	}
	source := func(name string) (identity.Source, bool) { return &countingMinter{name: name, mints: mints}, true }
	return NewCIClients(client, source, cfg.DaemonMintsActions, nil), clients, mints
}

// countingMinter is an App identity that mints a token for a batch,
// counting it under its name.
type countingMinter struct {
	fakeMinter
	name  string
	mints map[string]int
}

func (c *countingMinter) ActionsEnv(context.Context) (map[string]string, func(), error) {
	c.mints[c.name]++
	return map[string]string{"GH_TOKEN": c.name + "-actions-token"}, func() {}, nil
}

// wantOwnClient fails unless the Actions batch as who is who's own client,
// minting nothing.
func wantOwnClient(t *testing.T, c *CIClients, clients map[string]*github.Client, mints map[string]int, who string) {
	t.Helper()
	gh, release, err := c.Actions(context.Background(), who)
	defer release()
	if err != nil || gh != CIActionsClient(clients[who]) || mints[who] != 0 {
		t.Errorf("the batch as %s: %+v, %v (%d mints); want its own client, nothing minted", who, gh, err, mints[who])
	}
}

// A gh login as ci_dispatch_as (the operator's main repository) keeps its
// own client: the look's Actions calls go as it (the look's batch), and
// no token is minted for any App; the dedicated fixer App alone mints.
func TestTheLooksActionsCallsAsAGhLoginMintNothing(t *testing.T) {
	r := rerunLook(t)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatchAs: "zhuravel"})
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	if n := len(r.reruns()); n != 1 {
		t.Fatalf("reruns = %d, want 1", n)
	}
	if calls := r.ci.callsOf("actions:"); len(calls) == 0 || slices.ContainsFunc(calls, func(c string) bool { return c != "actions:zhuravel" }) {
		t.Errorf("Actions batches %q, want the gh login's alone", calls)
	}
	r.cfg.IdentityByName("fixer-app").TokenPermissions = map[string]string{"contents": "write", "pull_requests": "write"}
	c, clients, mints := mintsFor(r.cfg)
	wantOwnClient(t, c, clients, mints, "zhuravel")
	if _, release, err := c.Actions(context.Background(), "fixer-app"); err != nil || mints["fixer-app"] != 1 {
		t.Errorf("the dedicated fixer App's batch: %v (%d mints), want one token minted", err, mints["fixer-app"])
	} else {
		release()
	}
}

// An App whose scope the operator chose keeps it: a review App that reads
// Actions as ci_dispatch_as, the poll identity narrowed to Actions read or
// without actions, and a dedicated App whose token_permissions read Actions
// read the head's runs and re-run with their own client, and nothing is
// minted for them. A mint with Actions write would widen the scope (and
// where the installation grants Actions read alone GitHub answers it 422).
// Only a dedicated fixer App, whose token_permissions name no actions,
// mints (config's DaemonMintsActions).
func TestAnAppThatChoseItsActionsScopeMintsNothing(t *testing.T) {
	const ciReader = "ci-reader"
	for _, tc := range []struct {
		name, who string
		mod       func(cfg *config.Config)
	}{
		{"a review App that reads Actions as ci_dispatch_as", "talkable-app", func(cfg *config.Config) {
			cfg.IdentityByName("talkable-app").TokenPermissions = map[string]string{"actions": "read", "contents": "read", "pull_requests": "write"}
			cfg.Repos = append(cfg.Repos, config.Repo{Repo: "example/shop", CIDispatchAs: "talkable-app"})
		}},
		{"the poll identity narrowed to Actions read", "talkable-app", func(cfg *config.Config) {
			cfg.IdentityByName("talkable-app").TokenPermissions = map[string]string{"actions": "read", "contents": "read", "pull_requests": "write"}
		}},
		{"the poll identity narrowed without actions", "talkable-app", func(cfg *config.Config) {
			cfg.IdentityByName("talkable-app").TokenPermissions = map[string]string{"contents": "read", "pull_requests": "write"}
		}},
		{"a dedicated App that reads Actions as ci_dispatch_as", ciReader, func(cfg *config.Config) {
			cfg.Identities = append(cfg.Identities, config.Identity{Name: ciReader, Kind: "app", Login: ciReader + "[bot]", AppID: 9,
				TokenRepositories: []string{"shop"}, TokenPermissions: map[string]string{"actions": "read", "contents": "read"}})
			cfg.Repos = append(cfg.Repos, config.Repo{Repo: "example/shop", CIDispatchAs: ciReader})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rerunLook(t)
			tc.mod(r.cfg)
			r.cfg.IdentityByName("fixer-app").TokenPermissions = map[string]string{"contents": "write", "pull_requests": "write"}
			r.setHeadRuns(headA, noJobRun())
			r.tick()
			r.tick()
			if calls := r.ci.callsOf("actions:"); len(calls) == 0 || slices.ContainsFunc(calls, func(c string) bool { return c != "actions:"+tc.who }) {
				t.Errorf("Actions batches %q, want %s's alone", calls, tc.who)
			}
			if n := len(r.reruns()); n != 1 {
				t.Errorf("reruns = %d, want 1", n)
			}
			c, clients, mints := mintsFor(r.cfg)
			wantOwnClient(t, c, clients, mints, tc.who)
			if mints["fixer-app"] != 0 {
				t.Errorf("minted %d tokens for fixer-app", mints["fixer-app"])
			}
		})
	}
}

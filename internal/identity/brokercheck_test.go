package identity

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// firstBrokerToken is the token the fake broker mints first.
const firstBrokerToken = "ghs_testbroker0001xxxxxxxxxxxxxx"

// The check of an App on the key broker asks the broker's hello in place
// of the private key, its app op (GET /app and the identity's policy),
// checks the policy against token_repositories and token_permissions, asks
// its installation op and mints one token: three requests that count
// toward the rate cap, and no JWT of its own.
func TestTheCheckOfABrokerAppGoesThroughTheBroker(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	a, gh, _ := newBrokerApp(t, kb, reviewUnitCgroup)
	gh.mu.Lock()
	gh.lastToken = firstBrokerToken
	gh.mu.Unlock()
	rep, err := a.Check(t.Context())
	if err != nil || !rep.Pass {
		t.Fatalf("Check = %v, %v:\n%s", rep.Pass, err, rep)
	}
	assertLines(t, rep,
		"PASS key broker at "+kb.socket+" answers (instance 5f0c2b9e)",
		"PASS app kb-app (id 7, owner example) through the key broker",
		"PASS the key broker's policy covers token_repositories and token_permissions",
		"PASS installation 8 on example (repository selection: selected)",
	)
	if got := kb.ops(); !slices.Equal(got, []string{"hello", "app", "installation", "mint"}) {
		t.Errorf("ops = %v, want hello, app, installation and one mint", got)
	}
	if gh.attemptCount() != 0 {
		t.Errorf("GitHub saw %d mints, want none", gh.attemptCount())
	}
	assertNoSecrets(t, rep)
}

// A token_permissions level above the identity's policy, a repository the
// policy does not name, or another installation fails the check before
// any mint: the broker would refuse it, and every refusal pages.
func TestTheCheckStopsBeforeAMintThePolicyRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*App)
		want string
	}{
		"a level above": {func(a *App) {
			a.cfg.TokenPermissions = map[string]string{"contents": "write", "pull_requests": "write"}
		},
			"FAIL token_permissions contents: write is above the key broker's policy for kb (magnum_keys_policy) (read)"},
		"a repository outside": {func(a *App) { a.cfg.TokenRepositories = []string{"example-repo", "example-docs"} },
			"FAIL token_repositories example-docs is outside the key broker's policy for kb (magnum_keys_policy) (example-repo)"},
		"another letter case": {func(a *App) { a.cfg.TokenRepositories = []string{"Example-Repo"} },
			"FAIL token_repositories Example-Repo is written example-repo in the key broker's policy for kb (magnum_keys_policy), which takes its letter case"},
		"another installation": {func(a *App) { a.cfg.InstallationID = 9 },
			"FAIL the key broker's policy for kb (magnum_keys_policy) names installation 8, config installation_id is 9"},
	} {
		t.Run(name, func(t *testing.T) {
			kb := newFakeBroker(t, newClock())
			a, _, _ := newBrokerApp(t, kb, reviewUnitCgroup)
			tc.edit(a)
			rep, err := a.Check(t.Context())
			if err != nil || rep.Pass {
				t.Fatalf("Check = %v, %v; want a failed check:\n%s", rep.Pass, err, rep)
			}
			assertLines(t, rep, tc.want)
			if got := kb.ops(); !slices.Equal(got, []string{"hello", "app"}) {
				t.Errorf("ops = %v, want no installation op and no mint", got)
			}
		})
	}
}

// The check from a pane does not run: no connection, and its error is
// ErrBrokerPlace, which `magnum identities check` records no verdict for.
func TestTheCheckOfABrokerAppDoesNotRunInAPane(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	a, _, _ := newBrokerApp(t, kb, paneCgroup)
	rep, err := a.Check(t.Context())
	if !errors.Is(err, ErrBrokerPlace) || rep.Pass {
		t.Errorf("Check = %v, %v; want ErrBrokerPlace", rep.Pass, err)
	}
	if !strings.Contains(rep.String(), "INFO key broker check not run here: runs in a pane") {
		t.Errorf("report:\n%s", rep)
	}
	if n := kb.connCount(); n != 0 {
		t.Errorf("connections = %d, want none", n)
	}
}

// An unavailable broker is a passing failure: the check's error, which
// the daemon retries before it counts. An identity the policy does not
// name fails with the fix that adds it.
func TestTheCheckSaysWhyTheBrokerRefused(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	a, _, _ := newBrokerApp(t, kb, reviewUnitCgroup)
	kb.setAnswer(func(req map[string]any) string {
		if req["op"] == "app" {
			return `{"error":"policy","status":422,"why":"identity kb is not in the policy"}`
		}
		return kb.ok(req)
	})
	rep, err := a.Check(t.Context())
	if err != nil || rep.Pass {
		t.Fatalf("Check = %v, %v", rep.Pass, err)
	}
	assertLines(t, rep, "FAIL the key broker's GET /app: the key broker's policy names no identity kb")

	kb.setAnswer(func(map[string]any) string { return `{"error":"unavailable","why":"stopping"}` })
	if _, err := a.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "key broker unavailable") {
		t.Errorf("Check of an unavailable broker = %v, want the passing failure", err)
	}
}

// A fixer App on the key broker is warned, not passed, on Workflows: the
// broker never mints it, so magnum's merges of a base with workflow
// changes wait for you.
func TestTheCheckWarnsThatWorkflowsNeverGoThroughTheBroker(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	a, gh, _ := newBrokerApp(t, kb, reviewUnitCgroup)
	a.fixer = []string{"example/example-repo"}
	gh.mu.Lock()
	gh.lastToken = firstBrokerToken
	gh.instPerms["workflows"] = "write"
	gh.mu.Unlock()
	rep, _ := a.Check(t.Context())
	if !slices.ContainsFunc(rep.Lines, func(l string) bool {
		return strings.HasPrefix(l, "WARN permission workflows: never through the key broker")
	}) {
		t.Errorf("no Workflows warning:\n%s", rep)
	}
}

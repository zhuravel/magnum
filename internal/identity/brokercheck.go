package identity

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// brokerHello checks that the key broker answers (its hello, which counts
// toward no rate cap and pages no one), in place of an App's private key.
// A process the broker refuses (a pane) does not check: the error is
// ErrBrokerPlace, which no verdict records.
func (c *appCheck) brokerHello(ctx context.Context) (bool, error) {
	a, b := c.a, c.a.broker
	if err := b.Place(); err != nil {
		c.r.info(fmt.Sprintf("key broker check not run here: %v; run `magnum identities check` from an SSH login as this account, or read the daemon's verdict (magnum doctor)", err))
		c.r.failed = true // not checked is no pass
		return true, fmt.Errorf("identity %s check: %w", a.cfg.Name, err)
	}
	inst, err := b.Hello(ctx, true)
	if err != nil {
		return c.brokerFailed("key broker hello", err)
	}
	c.r.pass(fmt.Sprintf("key broker at %s answers (instance %s)", b.Socket(), inst[:min(8, len(inst))]))
	return false, nil
}

// brokerApp reads the App and the identity's policy with the broker's app
// op: the App's id and login as GET /app names them (reportApp), and
// whether the policy's client id or app id names that App.
func (c *appCheck) brokerApp(ctx context.Context) (bool, error) {
	a, r := c.a, &c.r
	info, err := a.broker.App(ctx, a.cfg.Name)
	if err != nil {
		return c.brokerFailed("the key broker's GET /app", err)
	}
	c.app, c.policy = info.App, info.Policy
	if !info.IssuerMatches {
		r.fail(fmt.Sprintf("the key broker's policy for %s names another App than the key it signs with (GET /app answered %s, id %d)",
			a.cfg.Name, c.app.Slug, c.app.ID),
			fmt.Sprintf("make client_id (or app_id) of %s in the key broker's policy (magnum_keys_policy) the App's: %s", a.cfg.Name, a.cfg.ClientID))
		return true, nil
	}
	c.reportApp(" through the key broker")
	return false, nil
}

// brokerPolicy checks the identity's policy in the key broker against the
// config: the installation, every token_repositories name (in the policy's
// letter case) and every token_permissions level within its ceilings. Any
// gap stops the check before a mint the broker would refuse (a refusal
// pages the operator). A fixer whose Actions calls mint a token of their
// own (actions: write) is warned of a policy without it.
func (c *appCheck) brokerPolicy(context.Context) (bool, error) {
	a, r, p := c.a, &c.r, c.policy
	where := fmt.Sprintf("the key broker's policy for %s (magnum_keys_policy)", a.cfg.Name)
	ok := true
	if p.InstallationID != a.cfg.InstallationID {
		ok = false
		r.fail(fmt.Sprintf("%s names installation %d, config installation_id is %d", where, p.InstallationID, a.cfg.InstallationID),
			fmt.Sprintf("make installation_id of identity %s in config.toml and of %s the same installation", a.cfg.Name, where))
	}
	for _, repo := range a.cfg.TokenRepositories {
		switch i := slices.IndexFunc(p.Repositories, func(s string) bool { return strings.EqualFold(s, repo) }); {
		case i < 0:
			ok = false
			r.fail(fmt.Sprintf("token_repositories %s is outside %s (%s)", repo, where, strings.Join(p.Repositories, ", ")),
				fmt.Sprintf("add %s to the repositories of %s, or drop it from token_repositories of identity %s", repo, where, a.cfg.Name))
		case p.Repositories[i] != repo:
			ok = false
			r.fail(fmt.Sprintf("token_repositories %s is written %s in %s, which takes its letter case", repo, p.Repositories[i], where),
				fmt.Sprintf("write %s in token_repositories of identity %s", p.Repositories[i], a.cfg.Name))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(a.cfg.TokenPermissions)) {
		if want, have := a.cfg.TokenPermissions[k], permission(p.Permissions, k); levelAbove(want, have) {
			ok = false
			r.fail(fmt.Sprintf("token_permissions %s: %s is above %s (%s)", k, want, where, have),
				fmt.Sprintf("raise %s to %s in %s, or lower it in token_permissions of identity %s", k, want, where, a.cfg.Name))
		}
	}
	if !ok {
		return true, nil
	}
	r.pass("the key broker's policy covers token_repositories and token_permissions")
	if _, named := a.cfg.TokenPermissions["actions"]; len(a.fixer) > 0 && !named && levelAbove("write", permission(p.Permissions, "actions")) {
		r.warn(fmt.Sprintf("the daemon's Actions calls as %s (CI starts and reads) ask for actions: write, above %s (%s): they wait until it allows it",
			a.cfg.Name, where, permission(p.Permissions, "actions")),
			fmt.Sprintf("raise actions to write in %s", where))
	}
	return false, nil
}

// levelAbove reports whether permission level want ("read", "write") is
// above have ("none", "read", "write", "admin").
func levelAbove(want, have string) bool {
	rank := map[string]int{"none": 0, "read": 1, "write": 2, "admin": 3}
	return rank[want] > rank[have]
}

// brokerInstallation reads the installation with the broker's
// installation op (reportInstallation).
func (c *appCheck) brokerInstallation(ctx context.Context) (bool, error) {
	inst, err := c.a.broker.Installation(ctx, c.a.cfg.Name)
	if err != nil {
		return c.brokerFailed("the key broker's GET installation", err)
	}
	c.inst = inst
	c.reportInstallation()
	return false, nil
}

// brokerFailed reports a failed ask of the key broker (what): a passing
// one (unavailable, internal, a rate limit, GitHub's 5xx) as the check's
// error, which the daemon retries before it counts; any other as a FAIL
// line with its fix, and the check stops.
func (c *appCheck) brokerFailed(what string, err error) (bool, error) {
	a, r := c.a, &c.r
	var be *BrokerError
	if errors.Is(err, ErrBrokerPlace) {
		r.fail(what+": "+err.Error(), "run magnum's daemons as their system units, and checks from an SSH login as this account")
		return true, nil
	}
	if !errors.As(err, &be) {
		return c.transport(what, err)
	}
	where := fmt.Sprintf("the key broker's policy (magnum_keys_policy) for %s", a.cfg.Name)
	switch {
	case be.Word == "unavailable" || be.Word == "internal" || be.Word == "rate" ||
		(be.Word == "github" && (be.Status == 0 || be.Status/100 == 5 || be.Status == 429 || be.RetryAfter > 0)):
		return c.transport(what, err)
	case be.Word == "policy" && be.Op != "mint":
		r.fail(fmt.Sprintf("%s: the key broker's policy names no identity %s", what, a.cfg.Name),
			fmt.Sprintf("add %s to the key broker's policy with this App's client_id and installation_id, or name the identity as the policy does", a.cfg.Name))
	case be.NotGranted():
		r.fail(what+": "+err.Error(), fmt.Sprintf("check %s against token_repositories and token_permissions of identity %s", where, a.cfg.Name))
	case be.Word == "no_key":
		r.fail(what+": "+err.Error(), "the server's admin loads the App's key into the key broker (magnum-keys set <app> <file>)")
	case be.Word == "github" && be.Status == 401:
		r.fail(what+": GitHub rejected the JWT the key broker signed",
			fmt.Sprintf("check the App key the broker holds, the client_id of %s and the server's clock", where))
	case be.Word == "github" && (be.Status == 403 || be.Status == 404):
		r.fail(what+": "+err.Error(), fmt.Sprintf("check that installation %d still exists and holds the App's access", a.cfg.InstallationID))
	case be.Word == "peer":
		r.fail(what+": "+err.Error(), "run magnum's daemons as their system units, and checks from an SSH login as this account")
	default:
		r.fail(what + ": " + err.Error())
	}
	return true, nil
}

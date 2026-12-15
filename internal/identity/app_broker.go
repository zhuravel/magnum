package identity

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
)

// syncBroker drops what the App holds from before the key broker's last
// restart, which revoked every token it had minted (Broker.Generation): the
// cached token stops counting as usable, so Token mints a new one and
// EnsureConfigDir writes it before a pane uses the old one, and the
// daemon's own tokens (DaemonPushEnv, ActionsEnv) are forgotten without a
// revoke. Nothing for an App that signs its own JWTs.
func (a *App) syncBroker(context.Context) {
	if a.broker == nil {
		return
	}
	gen := a.broker.Generation()
	a.mu.Lock()
	if a.token != "" && gen != a.brokerGen {
		// Once per restart: the generation is the App's now, so the next
		// Token keeps the backoff of a mint that fails meanwhile (a broker
		// whose GitHub fails), and install takes the next token (expires
		// is zero).
		a.expires, a.retryAfter, a.failErr, a.brokerGen = time.Time{}, time.Time{}, nil, gen
	}
	a.mu.Unlock()
	a.pmu.Lock()
	var old []*daemonPush
	a.pushes = slices.DeleteFunc(a.pushes, func(p *daemonPush) bool {
		if p.gen != gen {
			old = append(old, p)
			return true
		}
		return false
	})
	a.pmu.Unlock()
	for _, p := range old {
		if p.dir != "" {
			_ = os.RemoveAll(p.dir)
		}
	}
}

// brokerPaneDir is EnsureConfigDir in a process the key broker refuses
// (place says where it runs): ConfigDir as the daemon keeps it fresh, never
// a mint, or the refusal when the daemon has not written it yet.
func (a *App) brokerPaneDir(place error) (string, error) {
	dir := a.ConfigDir()
	if fsx.Exists(filepath.Join(dir, "hosts.yml")) {
		return dir, nil
	}
	return "", fmt.Errorf("identity %s: %w; the daemon writes the App's token to %s, which holds none yet", a.cfg.Name, place, dir)
}

// mintTimeout bounds one mint: the key broker's 60 s, else callTimeout.
func (a *App) mintTimeout() time.Duration {
	if a.broker != nil {
		return brokerTimeout
	}
	return callTimeout
}

// brokerMint asks the key broker for a token of the App's
// token_repositories with perms (what names it in errors).
func (a *App) brokerMint(ctx context.Context, what string, perms map[string]string) (brokerToken, error) {
	t, err := a.broker.Mint(ctx, a.cfg.Name, a.cfg.TokenRepositories, perms)
	if err != nil {
		return brokerToken{}, fmt.Errorf("identity %s: mint %s: %w", a.cfg.Name, what, err)
	}
	return t, nil
}

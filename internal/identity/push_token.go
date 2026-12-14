package identity

// The daemon's own push tokens. A fixer App's pane holds its token in the
// App's gh config dir (ConfigDir), narrowed to contents and pull_requests
// write. A push that only the daemon makes, of a merge that carries its
// base's workflow files, needs Workflows write, which the pane must never
// hold: DaemonPushEnv mints a token of its own for it and hands it in the
// env of that one push alone (GH_TOKEN, which gh answers git with before
// any hosts.yml), never in a file: the App's panes run as the same user and
// could read any file the daemon writes beside their own. Its release
// revokes the token, and one nobody released is revoked a few minutes on.
// The daemon's Actions calls as such an App (engine ci_actions.go: the
// start of a CI workflow, the re-run of a run that started no job, the
// reads of runs and jobs) need Actions, which the pane must never hold
// either: ActionsEnv mints their token the same way, and runs their gh
// over a gh config dir of the batch's own, since the pane can write the
// config.yml of its own (http_unix_socket would send gh's GH_TOKEN to it).

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrWorkflowsNotGranted is DaemonPushEnv's error when GitHub will not
// mint a token with Workflows write: the App, or its installation, lacks
// the permission (the operator grants it on the App's settings and
// accepts it on the installation).
var ErrWorkflowsNotGranted = errors.New("the App's installation lacks the Workflows permission")

// ErrActionsNotGranted is ActionsEnv's error when GitHub will not mint a
// token with Actions write: the App, or its installation, lacks the
// permission (the operator grants Actions: write on the App's settings and
// accepts it on the installation).
var ErrActionsNotGranted = errors.New("the App's installation lacks the Actions permission")

// daemonPushHold is how long a token of the daemon's own (a push's, a
// batch of Actions calls') the caller did not release lives: the first
// refresh after it (EnsureConfigDir) revokes it. One push, one batch, is
// bounded well within it.
const daemonPushHold = 5 * time.Minute

// daemonPush is one token of the daemon's own that DaemonPushEnv or
// ActionsEnv minted, and ActionsEnv's gh config dir of the batch's own
// (dir; "" for a push), which goes with the token.
type daemonPush struct {
	token string
	dir   string
	at    time.Time
	gen   uint64 // the key broker's Generation it was minted in (0 without one)
	// shared marks an Actions token of an App on the key broker, which
	// batches reuse within daemonPushHold of its mint (reuseActions) to stay
	// within the broker's rate cap; users counts the batches that hold it.
	shared bool
	users  int
}

// DaemonPushEnv mints a token for one push the daemon makes as the App,
// narrowed as the App's tokens are (token_repositories and
// token_permissions, config.Identity), with workflows = "write" added when
// workflows is set, and returns the env of that push: Env's, with the
// token as GH_TOKEN, which gh's credential helper answers git with before
// ConfigDir's hosts.yml (the pane's token, which stays as narrow as it
// was), and no file written; and the release that revokes the token (once;
// later calls do nothing). A token never released is revoked at the first
// refresh after daemonPushHold. GitHub's refusal of Workflows is
// ErrWorkflowsNotGranted. The token is never logged; the env is for that
// one git command alone. The key broker never mints Workflows: for an App
// on it, a push with workflows is ErrBrokerWorkflows (an
// ErrWorkflowsNotGranted), without a connection.
func (a *App) DaemonPushEnv(ctx context.Context, workflows bool) (map[string]string, func(), error) {
	if workflows && a.broker != nil {
		return nil, nil, fmt.Errorf("identity %s: mint a push token: %w", a.cfg.Name, ErrBrokerWorkflows)
	}
	perms := maps.Clone(a.cfg.TokenPermissions)
	var refused error
	if workflows {
		if len(perms) == 0 { // the whole installation's access would be narrowed to workflows alone
			perms = map[string]string{"contents": "write"}
		}
		perms["workflows"] = "write"
		refused = ErrWorkflowsNotGranted
	}
	return a.daemonEnv(ctx, "a push token", perms, refused, false)
}

// ActionsEnv mints a token for one batch of the daemon's Actions calls as
// the App (engine ci_actions.go), narrowed to its token_repositories with
// its token_permissions and actions = "write" added (write includes read),
// and returns the env of those gh calls and the token's release as
// DaemonPushEnv does: the token as GH_TOKEN, no file holding it, revoked
// once released or past daemonPushHold. Its GH_CONFIG_DIR is not ConfigDir,
// which the pane can write, but a dir made for the batch alone
// (batchConfigDir), removed with the token; ConfigDir's hosts.yml keeps
// the pane's token without Actions. GitHub's refusal of Actions is
// ErrActionsNotGranted. An App on the key broker reuses one Actions token
// for the batches that start within daemonPushHold of its mint
// (reuseActions), so an awaited CI run's polls stay within the broker's
// rate cap: its release keeps it for the next batch, and it is revoked
// once no batch holds it past the hold, or at twice the hold.
func (a *App) ActionsEnv(ctx context.Context) (map[string]string, func(), error) {
	perms := maps.Clone(a.cfg.TokenPermissions)
	if perms == nil {
		perms = map[string]string{}
	}
	perms["actions"] = "write"
	return a.daemonEnv(ctx, "an Actions token", perms, ErrActionsNotGranted, true)
}

// daemonEnv mints a token of the daemon's own with perms (what names it in
// errors), keeps it for sweepPushes, and returns the env that carries it
// and its release; GitHub's 422 is refused (nil: no such error). With
// ownDir the env's GH_CONFIG_DIR is a dir of the token's own
// (batchConfigDir), else ConfigDir.
func (a *App) daemonEnv(ctx context.Context, what string, perms map[string]string, refused error, ownDir bool) (map[string]string, func(), error) {
	a.syncBroker(ctx)
	a.sweepPushes(ctx)
	shared := ownDir && a.broker != nil
	if shared {
		if env, release, ok := a.reuseActions(ctx); ok {
			return env, release, nil
		}
	}
	tok, err := a.daemonMint(ctx, what, perms, refused)
	if err != nil {
		return nil, nil, err
	}
	p := &daemonPush{token: tok, at: a.now(), shared: shared, users: 1}
	if a.broker != nil {
		p.gen = a.broker.Generation()
	}
	env := appEnv(a.ConfigDir())
	if ownDir {
		dir, err := a.batchConfigDir()
		if err != nil {
			a.revoke(context.WithoutCancel(ctx), tok)
			return nil, nil, fmt.Errorf("identity %s: %s: %w", a.cfg.Name, what, err)
		}
		p.dir, env = dir, appEnv(dir)
	}
	a.pmu.Lock()
	a.pushes = append(a.pushes, p)
	a.pmu.Unlock()
	env["GH_TOKEN"] = tok
	return env, a.pushRelease(ctx, p), nil
}

// daemonMint mints the token of daemonEnv: through the key broker for an
// App on it, else with the App's own JWT; a refusal of perms ("not
// granted": GitHub's 422, or the broker's) is refused (nil: no such error).
func (a *App) daemonMint(ctx context.Context, what string, perms map[string]string, refused error) (string, error) {
	if a.broker != nil {
		t, err := a.brokerMint(ctx, what, perms)
		if err != nil && refused != nil && brokerNotGranted(err) {
			return "", fmt.Errorf("identity %s: mint %s: %w (%w)", a.cfg.Name, what, refused, err)
		}
		return t.Token, err
	}
	jwt, err := a.privateKeyJWT()
	if err != nil {
		return "", fmt.Errorf("identity %s: %w", a.cfg.Name, err)
	}
	var out struct {
		Token string `json:"token"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", a.cfg.InstallationID)
	if err := a.call(ctx, http.MethodPost, path, jwt, mintBody{Repositories: a.cfg.TokenRepositories, Permissions: perms}, &out); err != nil {
		if ae, ok := isAPIError(err); ok && refused != nil && ae.Status == http.StatusUnprocessableEntity {
			return "", fmt.Errorf("identity %s: mint %s: %w (%s)", a.cfg.Name, what, refused, ae.Message)
		}
		return "", fmt.Errorf("identity %s: mint %s: %w", a.cfg.Name, what, err)
	}
	if out.Token == "" {
		return "", fmt.Errorf("identity %s: mint %s: response without token", a.cfg.Name, what)
	}
	return out.Token, nil
}

// pushRelease is the release of p (once; later calls do nothing): a token
// of one push or batch is dropped (revoked, its dir removed), a shared
// Actions token is kept for the next batch unless past its hold.
func (a *App) pushRelease(ctx context.Context, p *daemonPush) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			if !p.shared {
				a.dropPush(context.WithoutCancel(ctx), p)
				return
			}
			a.pmu.Lock()
			p.users--
			drop := p.users <= 0 && a.now().Sub(p.at) >= daemonPushHold
			a.pmu.Unlock()
			if drop {
				a.dropPush(context.WithoutCancel(ctx), p)
			}
		})
	}
}

// reuseActions is the env and release of a shared Actions token minted
// less than daemonPushHold ago in the key broker's current generation, for
// one more batch; false when there is none.
func (a *App) reuseActions(ctx context.Context) (map[string]string, func(), bool) {
	gen, now := a.broker.Generation(), a.now()
	a.pmu.Lock()
	var p *daemonPush
	for _, q := range a.pushes {
		if q.shared && q.gen == gen && now.Sub(q.at) < daemonPushHold {
			p = q
		}
	}
	if p == nil {
		a.pmu.Unlock()
		return nil, nil, false
	}
	p.users++
	a.pmu.Unlock()
	env := appEnv(p.dir)
	env["GH_TOKEN"] = p.token
	return env, a.pushRelease(ctx, p), true
}

// batchConfigDir makes a gh config dir for one batch of Actions calls in
// GhRoot (freshConfigDir: magnum's config.yml alone, no token).
func (a *App) batchConfigDir() (string, error) {
	return freshConfigDir(a.layout.GhRoot(), actionsDirPrefix(a.cfg.Name), a.cfg.Name)
}

// actionsDirPrefix is the name prefix of App name's batch gh config dirs
// (batchConfigDir) in the gh root.
func actionsDirPrefix(name string) string { return ".actions-" + name + "-" }

// dropPush forgets p, revokes its token (best effort: a token GitHub does
// not revoke expires within the hour) and removes its gh config dir.
func (a *App) dropPush(ctx context.Context, p *daemonPush) {
	a.pmu.Lock()
	a.pushes = slices.DeleteFunc(a.pushes, func(q *daemonPush) bool { return q == p })
	a.pmu.Unlock()
	a.revoke(ctx, p.token)
	if p.dir != "" {
		_ = os.RemoveAll(p.dir)
	}
}

// sweepPushes drops the daemon's own tokens older than daemonPushHold; a
// shared Actions token (reuseActions) goes once no batch holds it past the
// hold, and at twice the hold whatever holds it.
func (a *App) sweepPushes(ctx context.Context) {
	now := a.now()
	a.pmu.Lock()
	var old []*daemonPush
	for _, p := range a.pushes {
		age := now.Sub(p.at)
		if (!p.shared && age >= daemonPushHold) || (p.shared && ((p.users <= 0 && age >= daemonPushHold) || age >= 2*daemonPushHold)) {
			old = append(old, p)
		}
	}
	a.pmu.Unlock()
	for _, p := range old {
		a.dropPush(context.WithoutCancel(ctx), p)
	}
}

// sweepDirs removes the gh config dirs of the App's own that a process of
// the layout left in the gh root when it died before removing them
// (SIGKILL, a crash, a power loss): a batch's (batchConfigDir) that no
// token of a.pushes names, and a REST call's (GhTransport). Only a dir
// older than daemonPushHold goes: a younger one may be another process's
// at work (the factory daemon, a CLI command), and one removed under a gh
// about to read it would let a pane make it again with a config.yml of its
// own. A symlink is never a dir here, and another App's dirs (a name that
// starts with this one's, too) are not matched.
func (a *App) sweepDirs() {
	root := a.layout.GhRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	held := map[string]bool{}
	a.pmu.Lock()
	for _, p := range a.pushes {
		held[p.dir] = true
	}
	a.pmu.Unlock()
	now := a.now()
	for _, e := range entries {
		if !e.IsDir() || !madeDir(e.Name(), actionsDirPrefix(a.cfg.Name), callDirPrefix(a.cfg.Name)) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if info, err := e.Info(); err != nil || held[dir] || now.Sub(info.ModTime()) < daemonPushHold {
			continue
		}
		_ = os.RemoveAll(dir)
	}
}

// madeDir reports whether name is one that freshConfigDir made with one
// of prefixes: the prefix and os.MkdirTemp's random digits.
func madeDir(name string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if rest, ok := strings.CutPrefix(name, prefix); ok && rest != "" && strings.Trim(rest, "0123456789") == "" {
			return true
		}
	}
	return false
}

// revoke revokes an installation token (DELETE /installation/token as it),
// within callTimeout; a failure is not reported.
func (a *App) revoke(ctx context.Context, token string) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_ = a.call(ctx, http.MethodDelete, "/installation/token", token, nil, nil)
}

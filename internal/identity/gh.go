package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
)

// GH is the user's own gh login (kind = "gh"). magnum never reads or caches
// its token: gh itself picks it up from the keyring, or from the identity's
// own gh config dir (gh_config_dir) when it names one.
type GH struct {
	cfg config.Identity
	run execx.Runner
}

var _ Source = (*GH)(nil)

// NewGH returns the gh identity described by cfg; every gh call goes through run.
func NewGH(cfg config.Identity, run execx.Runner) *GH {
	return &GH{cfg: cfg, run: run}
}

// Name implements Source.
func (g *GH) Name() string { return g.cfg.Name }

// Login implements Source.
func (g *GH) Login() string { return g.cfg.Login }

// Kind implements Source.
func (g *GH) Kind() string { return "gh" }

// Env implements Source: gh already uses the user's keyring login; only
// GH_HOST is pinned to github.com (see pinnedHost). An identity with its
// own gh config dir gets it selected, with the tokens that would override
// it blanked, as an App's (appEnv).
func (g *GH) Env(context.Context) (map[string]string, error) {
	if g.cfg.GHConfigDir != "" {
		return appEnv(g.cfg.GHConfigDir), nil
	}
	return map[string]string{"GH_HOST": pinnedHost}, nil
}

// DirEnv is the env that selects identity id's gh config dir without
// minting anything: an App's in layout's gh root (Layout.GhConfigDir),
// where the daemon that acts as it keeps its token fresh; a gh identity's
// gh_config_dir; GH_HOST alone for a gh identity without one (gh's default
// login). What may not mint (an agent's process, `magnum git-credential`)
// reads a token so.
func DirEnv(id config.Identity, layout paths.Layout) map[string]string {
	switch {
	case id.Kind == "app":
		return appEnv(layout.GhConfigDir(id.Name))
	case id.GHConfigDir != "":
		return appEnv(id.GHConfigDir)
	}
	return map[string]string{"GH_HOST": pinnedHost}
}

// PollDirEnv is DirEnv of the poll identity of github.com/<owner>/<repo>
// (config.Config.PollIdentityFor): the gh config dir its daemon keeps
// fresh, never a mint; false for an owner no watch names, or a former
// identity (never minted, its dir never written).
func PollDirEnv(cfg *config.Config, layout paths.Layout, owner, repo string) (map[string]string, bool) {
	id := cfg.PollIdentityFor(owner, repo)
	if id == nil || id.Former {
		return nil, false
	}
	return DirEnv(*id, layout), true
}

// DirFetchAs is a gitx.Client.FetchAs of PollDirEnv ([github]
// fetch_as_poll) for a process that builds no identity and must mint none
// (an eval replay's git): each repository as its poll identity, from the
// gh config dir its daemon keeps fresh.
func DirFetchAs(cfg *config.Config, layout paths.Layout) func(context.Context, string, string) (map[string]string, bool, error) {
	return func(_ context.Context, owner, repo string) (map[string]string, bool, error) {
		env, ok := PollDirEnv(cfg, layout, owner, repo)
		return env, ok, nil
	}
}

// checkEnv is the env of the check's gh calls: the identity's own gh config
// dir (Env's), nil without one, so gh reads its default login as before.
func (g *GH) checkEnv() map[string]string {
	if g.cfg.GHConfigDir == "" {
		return nil
	}
	return appEnv(g.cfg.GHConfigDir)
}

// loginFix is the fix of a check that found no login, or another one, in
// the identity's gh config: gh auth with args, in its own dir when it has
// one.
func (g *GH) loginFix(args string) string {
	if g.cfg.GHConfigDir != "" {
		return "GH_CONFIG_DIR=" + g.cfg.GHConfigDir + " gh " + args
	}
	return "gh " + args
}

// Check verifies that gh holds a token for github.com and that `gh api user`
// is the configured login.
func (g *GH) Check(ctx context.Context) (Report, error) {
	var r reporter
	if err := g.hasToken(ctx); err != nil {
		if ctx.Err() != nil {
			return r.report(), fmt.Errorf("identity %s check: %w", g.cfg.Name, ctx.Err())
		}
		r.fail("gh token for github.com: "+err.Error(),
			fmt.Sprintf("%s (as %s)", g.loginFix("auth login --hostname github.com"), g.cfg.Login))
		return r.report(), nil
	}
	r.pass("gh token for github.com")

	res, err := g.run.Run(ctx, execx.Cmd{
		Name:    "gh",
		Args:    []string{"api", "user", "--jq", ".login", "--hostname", "github.com"},
		Env:     g.checkEnv(),
		Timeout: callTimeout,
		Label:   "gh api user (identity check)",
	})
	if err != nil {
		if ctx.Err() != nil {
			return r.report(), fmt.Errorf("identity %s check: %w", g.cfg.Name, ctx.Err())
		}
		r.fail("gh api user: "+err.Error(),
			fmt.Sprintf("%s (as %s)", g.loginFix("auth login --hostname github.com"), g.cfg.Login))
		return r.report(), nil
	}
	login := res.Out()
	if !strings.EqualFold(login, g.cfg.Login) {
		r.fail(fmt.Sprintf("gh api user is %s, identity %s expects %s", login, g.cfg.Name, g.cfg.Login),
			fmt.Sprintf("%s (or %s), or fix login for identity %s in config.toml",
				g.loginFix("auth switch --hostname github.com --user "+g.cfg.Login), g.loginFix("auth login --hostname github.com"), g.cfg.Name))
		return r.report(), nil
	}
	r.pass("gh api user: " + login)
	return r.report(), nil
}

// hasToken runs `gh auth token` and fails when gh prints no token. The token
// itself is dropped at once.
func (g *GH) hasToken(ctx context.Context) error {
	res, err := g.run.Run(ctx, execx.Cmd{
		Name:    "gh",
		Args:    []string{"auth", "token", "--hostname", "github.com"},
		Env:     g.checkEnv(),
		Timeout: callTimeout,
		Label:   "gh auth token",
	})
	if err != nil {
		return err
	}
	if res.Out() == "" {
		return errors.New("gh auth token printed no token")
	}
	return nil
}

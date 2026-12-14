// Package identity provides the GitHub identities magnum acts as.
//
// Two kinds exist, one per [[identity]] entry in config.toml:
//
//   - gh: the user's own gh login. The token lives in the macOS keyring and is
//     never read by magnum, only checked (`gh auth token --hostname
//     github.com`). Panes and subprocesses need no extra environment, but
//     for an identity with a gh config dir of its own (gh_config_dir: one
//     owner's fine-grained token on a server), which its env selects.
//   - app: a GitHub App installation. magnum signs an RS256 JWT with the App's
//     private key (stdlib only), mints a one-hour installation token, refreshes
//     it single-flight in the background when less than 15 minutes remain
//     (a failed mint is not retried for 30 seconds), and keeps a private gh
//     config dir (state/gh/<name>/hosts.yml + config.yml) in sync so panes and
//     subprocesses run gh as the App via GH_CONFIG_DIR. App.Reauth drops the
//     token and rewrites that dir after a 401. Its own REST calls run as
//     `gh api` through GhTransport unless [github] transport = "direct".
//
// Both kinds implement Source, including a health Check that prints PASS/FAIL
// lines with the exact fix for anything missing. Tokens are never logged or
// put into reports.
package identity

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
)

// Source is one GitHub identity magnum reads or writes as.
type Source interface {
	// Name is the identity's name from config.toml.
	Name() string
	// Login is the GitHub login reviews are posted as (REST form, e.g. "talkable[bot]").
	Login() string
	// Kind is "gh" or "app".
	Kind() string
	// Env returns the environment overlay that makes gh act as this identity
	// in a pane or subprocess: GH_CONFIG_DIR for apps (with GH_TOKEN and
	// GITHUB_TOKEN blanked so an inherited token cannot take precedence),
	// and GH_HOST=github.com for both kinds so an inherited GH_HOST cannot
	// redirect gh. For apps it first makes sure the token is fresh and the
	// config dir is written.
	Env(ctx context.Context) (map[string]string, error)
	// Check runs the identity's health checks. Problems GitHub or gh report
	// become FAIL lines; the error is non-nil only when the check could not
	// run to completion (network failure, cancelled context).
	Check(ctx context.Context) (Report, error)
}

// Report is the outcome of a health check. Lines start with "PASS ", "FAIL ",
// "WARN " (something to fix that does not fail the check), "INFO ", or
// "     fix: " (the exact remedy for the FAIL or WARN line above it).
type Report struct {
	Pass  bool
	Lines []string
}

// String joins the lines for printing.
func (r Report) String() string { return strings.Join(r.Lines, "\n") }

// reporter accumulates report lines; every line is redacted.
type reporter struct {
	lines  []string
	failed bool
}

func (r *reporter) add(prefix, msg string) { r.lines = append(r.lines, prefix+execx.Redact(msg)) }
func (r *reporter) pass(msg string)        { r.add("PASS ", msg) }
func (r *reporter) info(msg string)        { r.add("INFO ", msg) }

// warn records a problem that leaves the check passing, followed by one line
// per fix.
func (r *reporter) warn(msg string, fixes ...string) {
	r.add("WARN ", msg)
	for _, f := range fixes {
		r.add("     fix: ", f)
	}
}

// fail records a failed check followed by one line per fix.
func (r *reporter) fail(msg string, fixes ...string) {
	r.failed = true
	r.add("FAIL ", msg)
	for _, f := range fixes {
		r.add("     fix: ", f)
	}
}

func (r *reporter) report() Report { return Report{Pass: !r.failed, Lines: r.lines} }

// WatchedRepos returns the literal "owner/name" repositories that watches
// posting as identity name include (glob patterns cannot be enumerated and are
// skipped), in config order without duplicates. App checks probe these.
func WatchedRepos(c *config.Config, name string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range c.Watches {
		if w.Identity != name {
			continue
		}
		for _, inc := range w.Include {
			if strings.ContainsAny(inc, `*?[\`) || !w.Matches(w.Owner, inc) {
				continue
			}
			full := w.Owner + "/" + inc
			if !seen[strings.ToLower(full)] {
				seen[strings.ToLower(full)] = true
				out = append(out, full)
			}
		}
	}
	return out
}

// FixRepos returns the "owner/name" repositories the fixer pushes to as
// identity name, in config order without duplicates: for each watch whose
// fix role acts as it (config.Config.FixRoleFor: the watch's fix_identity,
// else the role's identity), the identity's token_repositories under the
// watch's owner. None for an identity no fixer acts as, or one that names
// no token_repositories (a gh identity: magnum mints it no token). The App
// check checks a fixer's profile against these (WithFixer).
func FixRepos(c *config.Config, name string) []string {
	id := c.IdentityByName(name)
	if id == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for i := range c.Watches {
		w := &c.Watches[i]
		if r, ok := c.FixRoleFor(w); !ok || r.Identity != name {
			continue
		}
		for _, repo := range id.TokenRepositories {
			full := w.Owner + "/" + repo
			if !seen[strings.ToLower(full)] {
				seen[strings.ToLower(full)] = true
				out = append(out, full)
			}
		}
	}
	return out
}

// RefusedPushBase is where a fixer App pane's env sends every push to
// github.com (url.<it>.pushInsteadOf): a path that names the command to
// push with, so `git push` fails before any network call with
// "'/use-magnum-push-not-git-push/<owner>/<repo>.git' does not appear to
// be a git repository". Fetches are not rewritten.
const RefusedPushBase = "/use-magnum-push-not-git-push/"

// refusedPushURLs are the URL forms of github.com a push is refused for:
// HTTPS, scp-like SSH and ssh://.
var refusedPushURLs = []string{"https://github.com/", "git@github.com:", "ssh://git@github.com/"}

// FixerGitEnv is the git environment of a pane whose fixer acts as App id
// (a dedicated fixer App, config.Config.DedicatedFixApp), nil for a gh
// identity or an App without its bot's user id: the bot as the commits'
// author and committer (its login, and <user_id>+<login>@users.noreply.github.com,
// which GitHub links to the bot), commits unsigned (commit.gpgsign=false,
// over the operator's global config), every push URL of github.com
// rewritten to RefusedPushBase so a plain `git push` fails and the fixer
// pushes with `magnum push`, and MAGNUM_PUSH_NO_WORKFLOWS=1 (the App has no
// workflows permission: magnum push refuses a workflow change). All of it
// is process env, as `git -c` ranks it, so no checkout's git config is
// written: the copies share one clone's config. It carries no secret.
func FixerGitEnv(id config.Identity) map[string]string {
	if id.Kind != "app" || id.UserID <= 0 || id.Login == "" {
		return nil
	}
	email := fmt.Sprintf("%d+%s@users.noreply.github.com", id.UserID, id.Login)
	env := map[string]string{
		"GIT_AUTHOR_NAME": id.Login, "GIT_COMMITTER_NAME": id.Login,
		"GIT_AUTHOR_EMAIL": email, "GIT_COMMITTER_EMAIL": email,
		"GIT_CONFIG_KEY_0": "commit.gpgsign", "GIT_CONFIG_VALUE_0": "false",
		"MAGNUM_PUSH_NO_WORKFLOWS": "1",
	}
	for i, url := range refusedPushURLs {
		env[fmt.Sprintf("GIT_CONFIG_KEY_%d", i+1)] = "url." + RefusedPushBase + ".pushInsteadOf"
		env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i+1)] = url
	}
	env["GIT_CONFIG_COUNT"] = strconv.Itoa(len(refusedPushURLs) + 1)
	return env
}

// FixerEnv is agents.Deps.FixerEnv over c: the git environment of the
// fixer's pane by its identity's name, FixerGitEnv of a dedicated fixer App
// (config.Config.DedicatedFixApp) and nil for any other identity, whose
// pane keeps the operator's git setup.
func FixerEnv(c *config.Config) func(name string) map[string]string {
	return func(name string) map[string]string {
		if !c.DedicatedFixApp(name) {
			return nil
		}
		return FixerGitEnv(*c.IdentityByName(name))
	}
}

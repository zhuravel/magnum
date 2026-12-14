package factory

// The factory's GitHub (spec 6.6): gh as your own login, the gh identity
// the local review runs as (evalrun.LocalIdentity), and the publish's git
// (its push and its read of the remote branch) as you too: your gh config
// dir (operatorGHDir, where gh and its git credential helper read your
// login), GH_HOST pinned, and none of the GitHub tokens of the daemon's
// environment, which could push or open the PR as someone else
// (asOperator). It opens a PR ready for review (never --draft), finds the
// PR of a branch among the repository's own (never a fork's of the same
// branch name) and reads PRs back, and the commit a branch is at, which the
// base merge's check takes as the base; the title and the body file pass
// to gh as arguments, never through a shell.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/slots"
)

// ghTimeout bounds a gh command of the factory's GitHub.
const ghTimeout = time.Minute

// ghTokens are the variables of the daemon's environment that would make gh
// (or git through gh's credential helper) act as another login than yours:
// nothing the publish runs inherits them.
var ghTokens = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}

// ghPRFields are the fields a PR is read back with (PRView), and the head
// repository a PR of a branch must be (PRByBranch).
const ghPRFields = "number,url,author,baseRefName,headRefOid,isDraft,headRepository,headRepositoryOwner"

// operatorGHDir is your own gh config directory, where gh and its git
// credential helper read your login as gh identity id: its gh_config_dir
// when it names one (a login of that owner's apart from gh's default),
// else $GH_CONFIG_DIR when your environment sets one, else
// $XDG_CONFIG_HOME/gh, else ~/.config/gh (gh's own order), named
// explicitly so that no other config dir can stand in for it.
func operatorGHDir(id config.Identity) (string, error) {
	if id.GHConfigDir != "" {
		return id.GHConfigDir, nil
	}
	if d := os.Getenv("GH_CONFIG_DIR"); d != "" {
		return d, nil
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "gh"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("your gh config dir: %w", err)
	}
	return filepath.Join(home, ".config", "gh"), nil
}

// asOperator is the environment of what the publish runs as you, the gh
// identity id: identity.GH's (GH_HOST pinned) with your gh config dir, and
// the variables it never inherits: what the factory's commands never do
// (unsetEnv: the GitHub tokens among them) and every GitHub token.
func asOperator(ctx context.Context, cfg *config.Config, id config.Identity, run execx.Runner) (env map[string]string, unset []string, err error) {
	if env, err = identity.NewGH(id, run).Env(ctx); err != nil {
		return nil, nil, err
	}
	dir, err := operatorGHDir(id)
	if err != nil {
		return nil, nil, err
	}
	env = maps.Clone(env)
	env["GH_CONFIG_DIR"] = dir
	unset = slices.Concat(unsetEnv(cfg), ghTokens)
	slices.Sort(unset)
	return env, slices.Compact(unset), nil
}

// operatorIdentity is the gh identity the publish of repo runs as: the one
// its local review runs as (evalrun.LocalIdentity); a repository no watch
// covers runs as its owner's (config.Config.OperatorIdentity of a watch of
// that owner alone).
func operatorIdentity(cfg *config.Config, repo string) (config.Identity, error) {
	var w config.Watch
	if p := cfg.WatchFor(repo); p != nil {
		w = *p
	} else {
		w.Owner, _, _ = strings.Cut(repo, "/")
	}
	name, err := evalrun.LocalIdentity(cfg, &w)
	if err != nil {
		return config.Identity{}, err
	}
	id := cfg.IdentityByName(name)
	if id == nil {
		return config.Identity{}, fmt.Errorf("no [[identity]] named %s", name)
	}
	return *id, nil
}

// OperatorPaneEnv is the gh selection of what acts as you in repo and
// holds no identity of its own: the panes of a task's roles without one
// and the task's liaison (runtime.Deps.OperatorEnv), and the overlap's PR
// reads. It is the gh_config_dir of the gh identity the publish of repo
// runs as (operatorIdentity: the owner's on a server, one gh identity with
// its own dir per owner), GH_HOST pinned and every GitHub token blank, which
// gh reads as unset; nil when that identity has no gh_config_dir (gh's
// default login, as on a Mac, where the env stays as it was) or none
// resolves. Its values are a directory, a host and blanks, never a token.
func OperatorPaneEnv(cfg *config.Config, repo string) map[string]string {
	id, err := operatorIdentity(cfg, repo)
	if err != nil || id.GHConfigDir == "" {
		return nil
	}
	env := map[string]string{"GH_CONFIG_DIR": id.GHConfigDir, "GH_HOST": "github.com"}
	for _, k := range slices.Concat(slots.DefaultStripEnv, ghTokens) {
		env[k] = ""
	}
	return env
}

// StagingIdentity is the identity the staging status of repo reads as
// (internal/staging: its mirror's fetch and its GitHub reads): the poll
// identity of the watch that covers repo (its identity without a
// poll_identity), as magnum's review daemon reads that repository, so both
// daemons fill the mirror's shared state as one login, the one Deployments:
// read is to be granted to (until it is, no deploy is confirmed: a pushed
// PR stays deploying, never latest); a repository no watch covers reads as
// the gh identity the factory publishes as (operatorIdentity), as you
// (OperatorReadEnv).
func StagingIdentity(cfg *config.Config, repo string) (config.Identity, error) {
	if w := cfg.WatchFor(repo); w != nil {
		name := cmp.Or(w.PollIdentity, w.Identity)
		if id := cfg.IdentityByName(name); id != nil {
			return *id, nil
		}
		return config.Identity{}, fmt.Errorf("no [[identity]] named %s", name)
	}
	return operatorIdentity(cfg, repo)
}

// OperatorReadEnv is the env of a read as you, gh identity id, for a
// caller that can only set variables (internal/staging's fetch, a GitHub
// client's Env): identity.GH's (GH_HOST pinned) with your gh config dir
// named (operatorGHDir) and every GitHub token of the daemon's environment
// set empty, which gh reads as unset. So gh, and git through gh's
// credential helper, answer as your login, never as a token the daemon
// inherited (asOperator unsets them for the publish).
func OperatorReadEnv(ctx context.Context, id config.Identity, run execx.Runner) (map[string]string, error) {
	env, err := identity.NewGH(id, run).Env(ctx)
	if err != nil {
		return nil, err
	}
	dir, err := operatorGHDir(id)
	if err != nil {
		return nil, err
	}
	env = maps.Clone(env)
	env["GH_CONFIG_DIR"] = dir
	for _, k := range ghTokens {
		env[k] = ""
	}
	return env, nil
}

// operatorRunner runs each command through next as you (asOperator): env
// laid over its own, unset added to its own.
type operatorRunner struct {
	next  execx.Runner
	env   map[string]string
	unset []string
}

func (r operatorRunner) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	env := maps.Clone(c.Env)
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, r.env)
	c.Env, c.Unset = env, slices.Concat(c.Unset, r.unset)
	return r.next.Run(ctx, c)
}

// operatorGit is the publish's git for task repo repo: the engine's runner
// (behind the deny list) as you (asOperator), reaching origin as the
// engine's git does (HTTPSFetch).
func (e *Engine) operatorGit(ctx context.Context, repo string) (*gitx.Client, error) {
	if e.run == nil || e.d.Git == nil {
		return nil, errors.New("this factory daemon has no runner to push with")
	}
	id, err := operatorIdentity(e.cfg, repo)
	if err != nil {
		return nil, err
	}
	env, unset, err := asOperator(ctx, e.cfg, id, e.run)
	if err != nil {
		return nil, err
	}
	g := gitx.New(operatorRunner{next: e.run, env: env, unset: unset})
	g.HTTPSFetch = e.d.Git.HTTPSFetch
	return g, nil
}

// pushGit is the git the publish of task repo repo pushes with, and reads
// the remote branch with before its push: as the App [factory] push_as
// names for it (config.Config.FactoryPushAs), in its gh config dir with its
// token fresh (Deps.Pushes' PushEnv, as the fix lane's merge of a parent
// pushes), none of the daemon's GitHub tokens inherited, and through the
// engine's runner (behind the deny list), and always over HTTPS
// (HTTPSFetch: a github.com SSH origin would push with your SSH key, not as
// the App); git itself, as you (operatorGit), without push_as. The PR
// still opens as you.
func (e *Engine) pushGit(ctx context.Context, repo string, git *gitx.Client) (*gitx.Client, error) {
	name := e.cfg.FactoryPushAs(repo)
	if name == "" {
		return git, nil
	}
	if e.d.Pushes == nil {
		return nil, fmt.Errorf("[factory] push_as names %s, and this factory daemon has no identity to push as", name)
	}
	env, err := e.d.Pushes.PushEnv(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("the token of %s, the App the publish pushes as ([factory] push_as): %w", name, err)
	}
	unset := slices.Concat(unsetEnv(e.cfg), ghTokens)
	slices.Sort(unset)
	g := gitx.New(operatorRunner{next: e.run, env: env, unset: slices.Compact(unset)})
	g.HTTPSFetch = true
	return g, nil
}

// NewGitHub is the factory's GitHub over run: gh as your gh identity for
// each repository, the one its local review runs as.
func NewGitHub(cfg *config.Config, run execx.Runner) GitHub { return ghClient{cfg: cfg, run: run} }

type ghClient struct {
	cfg *config.Config
	run execx.Runner
}

// gh runs gh with args as your gh identity for repo (label names it), as
// you only (asOperator).
func (g ghClient) gh(ctx context.Context, repo, label string, mutates bool, args ...string) (execx.Result, error) {
	id, err := operatorIdentity(g.cfg, repo)
	if err != nil {
		return execx.Result{}, fmt.Errorf("%s: %w", label, err)
	}
	env, unset, err := asOperator(ctx, g.cfg, id, g.run)
	if err != nil {
		return execx.Result{}, fmt.Errorf("%s: %w", label, err)
	}
	return g.run.Run(ctx, execx.Cmd{Name: "gh", Args: args, Env: env, Unset: unset, Timeout: ghTimeout, Mutates: mutates,
		Label: label + " (as " + id.Login + ")"})
}

// prURLRe is the number at the end of a PR's URL.
var prURLRe = regexp.MustCompile(`/pull/(\d+)\s*$`)

// CreatePR opens the PR of branch on base in repo, ready for review, with
// title and the body of bodyFile: its number and URL.
func (g ghClient) CreatePR(ctx context.Context, repo, base, branch, title, bodyFile string) (PRView, error) {
	res, err := g.gh(ctx, repo, "gh pr create "+repo+" "+branch, true,
		"pr", "create", "--repo", repo, "--base", base, "--head", branch, "--title", title, "--body-file", bodyFile)
	if err != nil {
		return PRView{}, err
	}
	url := strings.TrimSpace(res.Out())
	if i := strings.LastIndexByte(url, '\n'); i >= 0 {
		url = url[i+1:]
	}
	m := prURLRe.FindStringSubmatch(url)
	if m == nil {
		return PRView{}, fmt.Errorf("gh pr create %s %s: no PR URL in its answer %.80q", repo, branch, res.Out())
	}
	n, _ := strconv.Atoi(m[1])
	return PRView{Number: n, URL: url}, nil
}

// ghPRView is a PR as gh's --json prints it.
type ghPRView struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	BaseRefName    string `json:"baseRefName"`
	HeadRefOid     string `json:"headRefOid"`
	IsDraft        bool   `json:"isDraft"`
	HeadRepository struct {
		Name string `json:"name"`
	} `json:"headRepository"`
	HeadRepositoryOwner struct {
		Login string `json:"login"`
	} `json:"headRepositoryOwner"`
}

// from reports whether p's head branch is in repo (owner/name): the
// repository's own branch, not a fork's.
func (p ghPRView) from(repo string) bool {
	return strings.EqualFold(p.HeadRepositoryOwner.Login+"/"+p.HeadRepository.Name, repo)
}

func (p ghPRView) view() PRView {
	return PRView{Number: p.Number, URL: p.URL, Author: p.Author.Login, Base: p.BaseRefName, HeadSHA: p.HeadRefOid, Draft: p.IsDraft}
}

// PRByBranch is the open PR of branch in repo whose head is repo's own
// branch (a fork's PR of a branch of the same name is none of its); ok is
// false when it has none.
func (g ghClient) PRByBranch(ctx context.Context, repo, branch string) (PRView, bool, error) {
	res, err := g.gh(ctx, repo, "gh pr list "+repo+" "+branch, false,
		"pr", "list", "--repo", repo, "--head", branch, "--state", "open", "--json", ghPRFields, "--limit", "20")
	if err != nil {
		return PRView{}, false, err
	}
	var prs []ghPRView
	if err := json.Unmarshal(res.Stdout, &prs); err != nil {
		return PRView{}, false, fmt.Errorf("gh pr list %s %s: %w", repo, branch, err)
	}
	if i := slices.IndexFunc(prs, func(p ghPRView) bool { return p.from(repo) }); i >= 0 {
		return prs[i].view(), true, nil
	}
	return PRView{}, false, nil
}

// ActiveLogin is the login gh acts as for repo, as you only (asOperator):
// `gh api user --jq .login`, as identity.GH's check asks it, the account
// active in your gh config dir.
func (g ghClient) ActiveLogin(ctx context.Context, repo string) (string, error) {
	res, err := g.gh(ctx, repo, "gh api user", false, "api", "user", "--jq", ".login", "--hostname", "github.com")
	if err != nil {
		return "", err
	}
	login := strings.TrimSpace(res.Out())
	if login == "" {
		return "", errors.New("gh api user names no login")
	}
	return login, nil
}

// MergeMethods are the ways repo's GitHub settings let a PR merge, read as
// you (`gh api repos/<repo>`). GitHub shows them only to a login that may
// push to repo: an answer without them, or that allows none, is an error,
// never "none allowed".
func (g ghClient) MergeMethods(ctx context.Context, repo string) (MergeMethods, error) {
	label := "gh api repos/" + repo
	res, err := g.gh(ctx, repo, label, false, "api", "repos/"+repo, "--jq", "{allow_merge_commit, allow_squash_merge, allow_rebase_merge}")
	if err != nil {
		return MergeMethods{}, err
	}
	var s struct {
		Merge  *bool `json:"allow_merge_commit"`
		Squash *bool `json:"allow_squash_merge"`
		Rebase *bool `json:"allow_rebase_merge"`
	}
	if err := json.Unmarshal(res.Stdout, &s); err != nil {
		return MergeMethods{}, fmt.Errorf("%s: %w", label, err)
	}
	if s.Merge == nil || s.Squash == nil || s.Rebase == nil {
		return MergeMethods{}, fmt.Errorf("%s names no merge methods: GitHub shows them only to a login that may push", label)
	}
	m := MergeMethods{Merge: *s.Merge, Squash: *s.Squash, Rebase: *s.Rebase}
	if m == (MergeMethods{}) {
		return MergeMethods{}, fmt.Errorf("%s allows no merge method", label)
	}
	return m, nil
}

// commitIDRe is a full commit id, SHA-1's or SHA-256's.
var commitIDRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// BranchSHA is the commit branch of repo is at on GitHub, read as you from
// GitHub's own ref of it (`gh api repos/<repo>/git/ref/heads/<branch>`,
// which answers 404 for no such branch), never through a clone's remote
// config, which a pane in the clone can rewrite: an answer that is no full
// commit id is an error.
func (g ghClient) BranchSHA(ctx context.Context, repo, branch string) (string, error) {
	path := "repos/" + repo + "/git/ref/heads/" + branch
	res, err := g.gh(ctx, repo, "gh api "+path, false, "api", path, "--jq", ".object.sha")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(res.Out())
	if !commitIDRe.MatchString(sha) {
		return "", fmt.Errorf("gh api %s names no commit: %.80q", path, sha)
	}
	return sha, nil
}

// gitHubSchemes are the URL schemes of a remote URL that reaches GitHub
// (IsRepoURL), besides the scp-like git@github.com:<owner>/<name>.git;
// never plain http, which GitHub only redirects to https.
var gitHubSchemes = []string{"https", "ssh", "git+ssh", "ssh+git", "git"}

// IsRepoURL reports whether url, a git remote URL as git resolves it
// (gitx.OriginURLs), is repo (owner/name) on github.com: any form
// gitx.ParseRemote reads (https, ssh://, the scp-like
// git@github.com:<repo>.git, git://), with or without .git, the names'
// case aside, as GitHub's are; never a local path, a file:// URL, a
// transport helper's <transport>::<address> or another scheme git would
// reach elsewhere by, whatever host it names.
func (g ghClient) IsRepoURL(repo, url string) bool {
	return isGitHubRepoURL(repo, url)
}

// isGitHubRepoURL is IsRepoURL's rule.
func isGitHubRepoURL(repo, url string) bool {
	if url == "" || strings.ContainsFunc(url, func(r rune) bool { return r <= ' ' }) || strings.Contains(url, "::") {
		return false
	}
	if scheme, _, ok := strings.Cut(url, "://"); ok {
		if !slices.Contains(gitHubSchemes, strings.ToLower(scheme)) {
			return false
		}
	} else if user, _, ok := strings.Cut(url, "@"); !ok || strings.ContainsAny(user, ":/") {
		return false // neither a URL nor the scp-like <user>@<host>:<path>; git reads a slash before the colon as a local path
	}
	r, ok := gitx.ParseRemote(url)
	return ok && r.Host == "github.com" && strings.EqualFold(r.FullName(), repo)
}

// EditPRBase retargets PR number of repo to base, and with a bodyFile sets
// its body to that file's text in the same edit, as your login, which
// opened it (`gh pr edit <n> --base <base> [--body-file <file>]`).
func (g ghClient) EditPRBase(ctx context.Context, repo string, number int, base, bodyFile string) error {
	if !gitx.ShellSafeRef(base) {
		return fmt.Errorf("gh pr edit %s#%d: the base %q has characters magnum does not pass on", repo, number, base)
	}
	args := []string{"pr", "edit", strconv.Itoa(number), "--repo", repo, "--base", base}
	if bodyFile != "" {
		args = append(args, "--body-file", bodyFile)
	}
	_, err := g.gh(ctx, repo, fmt.Sprintf("gh pr edit %s#%d --base %s", repo, number, base), true, args...)
	return err
}

// EditPRBody sets the body of PR number of repo to bodyFile's text, as your
// login, which opened it (`gh pr edit <n> --body-file <file>`).
func (g ghClient) EditPRBody(ctx context.Context, repo string, number int, bodyFile string) error {
	_, err := g.gh(ctx, repo, fmt.Sprintf("gh pr edit %s#%d --body-file", repo, number), true,
		"pr", "edit", strconv.Itoa(number), "--repo", repo, "--body-file", bodyFile)
	return err
}

// AttachPRFiles uploads files, each "<path>#<token>", to the description of
// PR number of repo as your login (asOperator): argv, a repository's
// [factory.repo.qa] attach rendered (config.FactoryQA.AttachArgs), run in
// dir, or else `gh pr edit <n> --repo <repo> --attach <file>...`. Each
// upload appends "![<token>](<URL>)" to the description, which the retake
// reads back (retake.go); when it fails, some files may have gone up.
func (g ghClient) AttachPRFiles(ctx context.Context, repo string, number int, dir string, argv, files []string) error {
	label := fmt.Sprintf("attach %d images to %s#%d", len(files), repo, number)
	id, err := operatorIdentity(g.cfg, repo)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	env, unset, err := asOperator(ctx, g.cfg, id, g.run)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	cmd := execx.Cmd{Name: "gh", Args: []string{"pr", "edit", strconv.Itoa(number), "--repo", repo}, Dir: dir, Env: env, Unset: unset,
		Timeout: retakeAttachTimeout, Mutates: true, Label: label + " (as " + id.Login + ")"}
	if len(argv) > 0 {
		cmd.Name, cmd.Args = argv[0], argv[1:]
	} else {
		for _, f := range files {
			cmd.Args = append(cmd.Args, "--attach", f)
		}
	}
	_, err = g.run.Run(ctx, cmd)
	return err
}

// PRBody reads the body of PR number of repo, as your login (`gh pr view
// <n> --json body`): "" for a PR with none, an error for an answer with no
// body.
func (g ghClient) PRBody(ctx context.Context, repo string, number int) (string, error) {
	res, err := g.gh(ctx, repo, fmt.Sprintf("gh pr view %s#%d body", repo, number), false,
		"pr", "view", strconv.Itoa(number), "--repo", repo, "--json", "body")
	if err != nil {
		return "", err
	}
	var p struct {
		Body *string `json:"body"`
	}
	if err := json.Unmarshal(res.Stdout, &p); err != nil || p.Body == nil {
		return "", fmt.Errorf("gh pr view %s#%d: no body in its answer", repo, number) // never the answer: PR text
	}
	return *p.Body, nil
}

// PRDiff reads PR number of repo's diff as it is now (`gh pr diff <n>`), as
// you: a read the call liaison's folder keeps (talk_call.go).
func (g ghClient) PRDiff(ctx context.Context, repo string, number int) (string, error) {
	res, err := g.gh(ctx, repo, fmt.Sprintf("gh pr diff %s#%d", repo, number), false,
		"pr", "diff", strconv.Itoa(number), "--repo", repo, "--color", "never")
	if err != nil {
		return "", err
	}
	return string(res.Stdout), nil
}

// ViewPR reads PR number of repo back.
func (g ghClient) ViewPR(ctx context.Context, repo string, number int) (PRView, error) {
	res, err := g.gh(ctx, repo, fmt.Sprintf("gh pr view %s#%d", repo, number), false,
		"pr", "view", strconv.Itoa(number), "--repo", repo, "--json", ghPRFields)
	if err != nil {
		return PRView{}, err
	}
	var p ghPRView
	if err := json.Unmarshal(res.Stdout, &p); err != nil {
		return PRView{}, fmt.Errorf("gh pr view %s#%d: %w", repo, number, err)
	}
	return p.view(), nil
}

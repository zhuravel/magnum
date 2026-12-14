package cli

// `magnum git-credential`: a git credential helper for the git that magnum
// does not run itself (a pool's setup scripts with `bundle install` and
// `github:` gems, submodules, agents, plugin installs). With
// credential.useHttpPath, git names the repository; the helper answers as
// that owner's poll identity, from the gh config dir the daemon keeps fresh
// (identity.PollDirEnv). It never mints a token (agents' processes run it),
// never writes to stderr or a log, and answers nothing, exit 0, to whatever
// it cannot answer, so git goes on to its next helper or fails cleanly.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/identity"
)

const gitCredentialUsage = "git-credential get|store|erase" //nolint:gosec // G101: the command's usage line, no credential

// gitCredentialRunner runs gh for git-credential and gitCredentialStdin is
// where git writes its request; tests replace them.
var (
	gitCredentialRunner = func() execx.Runner { return &execx.Real{} }
	gitCredentialStdin  = func() io.Reader { return os.Stdin }
)

// gitCredentialConfig is the ~/.gitconfig block that sets git-credential
// as github.com's only helper.
//
//nolint:gosec // G101: the gitconfig block that names the helper, no credential
const gitCredentialConfig = `  [credential "https://github.com"]
      helper =
      helper = !magnum git-credential
      useHttpPath = true`

// gitCredentialMax bounds the request git-credential reads: git's own is a
// few short lines.
const gitCredentialMax = 64 << 10

func newGitCredentialCmd(c *Context) *cobra.Command {
	cmd := newCommand(groupAct, gitCredentialUsage, "answer git's credential requests for github.com as each owner's poll identity",
		"A git credential helper for the git magnum does not run itself: a pool's setup scripts (bundle install "+
			"with github: gems), submodules, agents, plugin installs. With credential.useHttpPath = true git names "+
			"the repository; for github.com over HTTPS, git-credential finds the owner's poll identity (the watch "+
			"of the repository, else the owner's first watch) and answers with the token of the gh config dir the "+
			"daemon keeps fresh for it (`gh auth git-credential get` there): an App's in magnum's state, or a gh "+
			"identity's gh_config_dir. It never mints a token.\n\n"+
			"An owner no watch names, a former identity, a gh identity without gh_config_dir (gh's default login "+
			"cannot be told apart from the caller's environment), another host, a request without a path, a path "+
			"with an empty, \".\" or \"..\" segment, or any error gets "+
			"no answer and exit 0, so git asks its next helper or fails cleanly. store and erase do nothing. It "+
			"writes nothing to stderr and keeps no log. Set it in ~/.gitconfig (the empty helper drops the helpers "+
			"set before it for github.com):",
		func(args []string) int { return runGitCredential(c, args) })
	cmd.Long += "\n\n" + gitCredentialConfig
	// git shows a helper's stderr to whoever runs git: not even the layout's
	// error goes there (the root's PersistentPreRunE prints it).
	cmd.PersistentPreRunE = func(*cobra.Command, []string) error { return nil }
	return cmd
}

// runGitCredential answers one request of git's credential protocol: get
// as the repository's poll identity, store and erase (and anything else)
// with nothing. It always exits 0.
func runGitCredential(c *Context, args []string) int {
	in := io.LimitReader(gitCredentialStdin(), gitCredentialMax)
	if len(args) != 1 || args[0] != "get" {
		_, _ = io.Copy(io.Discard, in)
		return 0
	}
	owner, repo, ok := gitCredentialRepo(in)
	if !ok || c.layoutErr != nil || c.LoadConfig() != nil {
		return 0
	}
	dirEnv, ok := identity.PollDirEnv(c.Config, c.Layout, owner, repo)
	if !ok {
		return 0
	}
	if dirEnv["GH_CONFIG_DIR"] == "" {
		// A gh identity without gh_config_dir has only GH_HOST: gh would read
		// the caller's own GH_CONFIG_DIR or GH_TOKEN (an agent pane's App dir),
		// which gh's default login cannot be told apart from.
		return 0
	}
	env := maps.Clone(dirEnv)
	env["GH_PROMPT_DISABLED"], env["GH_NO_UPDATE_NOTIFIER"] = "1", "1"
	res, err := gitCredentialRunner().Run(context.Background(), execx.Cmd{
		Name: "gh", Args: []string{"auth", "git-credential", "get"}, Env: env, Timeout: 20 * time.Second,
		Stdin: []byte("protocol=https\nhost=github.com\n\n"), Label: "gh auth git-credential get", Probe: true,
	})
	if err != nil {
		return 0
	}
	if answer := gitCredentialAnswer(res.Stdout); answer != "" {
		fmt.Fprint(c.Stdout, answer)
	}
	return 0
}

// gitCredentialRepo reads git's request (key=value lines up to a blank
// line) and returns the owner and repository it names: only https to
// github.com with a path (credential.useHttpPath), whose first two
// segments name the repository ("owner/repo.git", "owner/repo.git/info/lfs");
// a path with an empty, "." or ".." segment anywhere is refused.
func gitCredentialRepo(r io.Reader) (owner, repo string, ok bool) {
	req := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" {
			break
		}
		if k, v, found := strings.Cut(line, "="); found {
			req[k] = v
		}
	}
	if req["protocol"] != "https" || !strings.EqualFold(req["host"], "github.com") {
		return "", "", false
	}
	segs := strings.Split(strings.Trim(req["path"], "/"), "/")
	if len(segs) < 2 || !gitCredentialPlainSegments(segs) {
		return "", "", false
	}
	owner, repo = segs[0], strings.TrimSuffix(segs[1], ".git")
	if !gitHubName(owner) || !gitHubName(repo) {
		return "", "", false
	}
	return owner, repo, true
}

// gitCredentialPlainSegments reports whether no segment of a request's path
// is empty, "." or "..", as written or percent-decoded (a decode that fails
// counts as not plain): curl squashes the dot segments before it sends, so
// "owner/repo/../../other/repo" would name one owner here and another on the
// wire, and the token of the first would go to the second.
func gitCredentialPlainSegments(segs []string) bool {
	for _, seg := range segs {
		dec, err := url.PathUnescape(seg)
		if err != nil || seg == "" || seg == "." || seg == ".." || dec == "" || dec == "." || dec == ".." {
			return false
		}
	}
	return true
}

// gitHubName reports whether s can name a GitHub owner or repository:
// letters, digits, '.', '-' and '_', not "." or "..".
func gitHubName(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_'
	})
}

// gitCredentialAnswer keeps the lines of gh's answer that git takes from a
// helper (username, password, password_expiry_utc); "" without a password.
func gitCredentialAnswer(out []byte) string {
	var b strings.Builder
	password := false
	for line := range strings.Lines(string(out)) {
		key, val, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "=")
		if !ok {
			continue
		}
		switch key {
		case "password":
			password = val != ""
		case "username", "password_expiry_utc":
		default:
			continue
		}
		b.WriteString(key + "=" + val + "\n")
	}
	if !password {
		return ""
	}
	return b.String()
}

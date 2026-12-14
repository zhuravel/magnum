package cli

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// gitCredentialHarness runs `magnum git-credential` against a config with
// two owners, each polled by an App of its own, and an owner whose watch
// names a former identity; its fake gh answers from the gh config dir of
// each App with that App's token.
type gitCredentialHarness struct {
	t        *testing.T
	layout   paths.Layout
	run      *execx.Fake
	out, err *bytes.Buffer
	stdin    string
	ghFails  bool
	// extra identities and watches added to the config of ask
	extraIdentities []config.Identity
	extraWatches    []config.Watch
}

func newGitCredentialHarness(t *testing.T) *gitCredentialHarness {
	t.Helper()
	storetest.Serial(t)
	h := &gitCredentialHarness{t: t, layout: paths.Layout{Home: t.TempDir()}, out: &bytes.Buffer{}, err: &bytes.Buffer{}}
	tokens := map[string]string{h.layout.GhConfigDir("talkable-app"): "tok-talkable", h.layout.GhConfigDir("example-app"): "tok-example"}
	h.run = &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "auth", "git-credential", "get"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if h.ghFails {
			return execx.Result{Stderr: []byte("gh: not logged in, token tok-stale")}, errors.New("exit status 1")
		}
		tok, ok := tokens[c.Env["GH_CONFIG_DIR"]]
		if !ok || c.Env["GH_TOKEN"] != "" || c.Env["GITHUB_TOKEN"] != "" {
			return execx.Result{}, nil
		}
		return execx.Result{Stdout: []byte("protocol=https\nhost=github.com\nusername=x-access-token\npassword=" + tok + "\n")}, nil
	}}}}
	prevRun, prevIn := gitCredentialRunner, gitCredentialStdin
	gitCredentialRunner = func() execx.Runner { return h.run }
	gitCredentialStdin = func() io.Reader { return strings.NewReader(h.stdin) }
	t.Cleanup(func() { gitCredentialRunner, gitCredentialStdin = prevRun, prevIn })
	return h
}

func (h *gitCredentialHarness) ask(stdin string, args ...string) string {
	h.t.Helper()
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "talkable-app", Kind: "app", Login: "talkable-app[bot]"},
		{Name: "example-app", Kind: "app", Login: "example-app[bot]"}, {Name: "old-app", Kind: "app", Login: "old-app[bot]", Former: true}}
	cfg.Watches = []config.Watch{{Owner: "talkable", Identity: "talkable-app"}, {Owner: "example", Identity: "example-app"},
		{Owner: "old", Identity: "old-app"}}
	cfg.Identities = append(cfg.Identities, h.extraIdentities...)
	cfg.Watches = append(cfg.Watches, h.extraWatches...)
	h.out.Reset()
	h.stdin = stdin
	c := &Context{Version: "test", Layout: h.layout, preset: cfg, Stdout: h.out, Stderr: h.err}
	if code := execute(c, append([]string{"git-credential"}, args...)); code != 0 {
		h.t.Fatalf("git-credential %v exited %d", args, code)
	}
	if h.err.Len() > 0 {
		h.t.Fatalf("git-credential %v wrote to stderr: %q", args, h.err.String())
	}
	return h.out.String()
}

func gitCredentialGet(host, path string) string {
	return "protocol=https\nhost=" + host + "\npath=" + path + "\n\n"
}

// A request for each owner's repository gets that owner's App's answer,
// read from the App's gh config dir; nothing is minted.
func TestGitCredentialAnswersEachOwnerAsItsPollApp(t *testing.T) {
	h := newGitCredentialHarness(t)
	if got := h.ask(gitCredentialGet("github.com", "talkable/talkable.git"), "get"); got != "username=x-access-token\npassword=tok-talkable\n" {
		t.Errorf("talkable answer = %q", got)
	}
	// A gem of the owner's that no watch reviews, and an LFS path.
	if got := h.ask(gitCredentialGet("github.com", "example/some-gem.git/info/lfs"), "get"); got != "username=x-access-token\npassword=tok-example\n" {
		t.Errorf("example answer = %q", got)
	}
	for _, c := range h.run.Calls {
		if c.Name != "gh" || strings.Join(c.Args, " ") != "auth git-credential get" || strings.Contains(string(c.Stdin), "path=") {
			t.Errorf("unexpected call %s %v stdin %q", c.Name, c.Args, c.Stdin)
		}
	}
	if len(h.run.Calls) != 2 {
		t.Errorf("calls = %d, want 2 (one gh per answer, no mint)", len(h.run.Calls))
	}
}

// An unknown owner, a former identity, another host, plain http, a request
// without a path (no credential.useHttpPath), store and erase, and a gh
// that fails all get no answer, exit 0 and nothing on stderr.
func TestGitCredentialAnswersNothingItCannotAnswer(t *testing.T) {
	h := newGitCredentialHarness(t)
	for name, req := range map[string]string{
		"unknown owner": gitCredentialGet("github.com", "stranger/repo.git"),
		"former":        gitCredentialGet("github.com", "old/repo.git"),
		"other host":    gitCredentialGet("gitlab.com", "talkable/talkable.git"),
		"http":          "protocol=http\nhost=github.com\npath=talkable/talkable.git\n\n",
		"no path":       "protocol=https\nhost=github.com\n\n",
		"bad name":      gitCredentialGet("github.com", "talkable/../x"),
	} {
		if got := h.ask(req, "get"); got != "" {
			t.Errorf("%s: answered %q", name, got)
		}
	}
	if len(h.run.Calls) != 0 {
		t.Errorf("gh ran %d times for requests it cannot answer", len(h.run.Calls))
	}
	for _, op := range []string{"store", "erase"} {
		if got := h.ask(gitCredentialGet("github.com", "talkable/talkable.git")+"password=tok-x\n", op); got != "" {
			t.Errorf("%s answered %q", op, got)
		}
	}
	h.ghFails = true
	if got := h.ask(gitCredentialGet("github.com", "talkable/talkable.git"), "get"); got != "" {
		t.Errorf("a failing gh answered %q", got)
	}
}

// Only the lines git takes from a helper pass, and only with a password.
func TestGitCredentialAnswerKeepsOnlyTheCredential(t *testing.T) {
	got := gitCredentialAnswer([]byte("protocol=https\nhost=github.com\nusername=u\npassword=p\npassword_expiry_utc=1700000000\nquit=1\n"))
	if got != "username=u\npassword=p\npassword_expiry_utc=1700000000\n" {
		t.Errorf("answer = %q", got)
	}
	if got := gitCredentialAnswer([]byte("username=u\npassword=\n")); got != "" {
		t.Errorf("an empty password answered %q", got)
	}
}

// A request whose path holds an empty, "." or ".." segment anywhere (also
// percent-encoded) gets no answer: the first two segments would name one
// owner while curl squashes the dot segments into another repository, and
// the token would go there.
func TestGitCredentialRefusesADotSegmentAnywhereInThePath(t *testing.T) {
	h := newGitCredentialHarness(t)
	for _, path := range []string{
		"talkable/x/../../stranger/y.git",
		"talkable/x.git/./info/lfs",
		"talkable/x.git//info/lfs",
		"talkable/x.git/info/..",
		"talkable/x/%2e%2e/%2E%2e/stranger/y.git",
		"talkable/x.git/%2e/info",
		"talkable/x.git/%zz/info",
		"talkable/x.git/%2e%2E",
	} {
		if got := h.ask(gitCredentialGet("github.com", path), "get"); got != "" {
			t.Errorf("path %q answered %q", path, got)
		}
	}
	if len(h.run.Calls) != 0 {
		t.Errorf("gh ran %d times for paths it must refuse", len(h.run.Calls))
	}
	// Leading and trailing slashes are still trimmed; a plain deep path answers.
	if got := h.ask(gitCredentialGet("github.com", "/talkable/talkable.git/info/lfs/"), "get"); got != "username=x-access-token\npassword=tok-talkable\n" {
		t.Errorf("a trimmed deep path answered %q", got)
	}
}

// A gh identity without gh_config_dir has no dir of its own to read: the gh
// child would inherit the caller's GH_CONFIG_DIR or GH_TOKEN (an agent
// pane's App dir), which gh's default login cannot be told apart from, so
// git-credential answers nothing and does not run gh.
func TestGitCredentialAnswersNothingForAGhIdentityWithoutItsOwnConfigDir(t *testing.T) {
	h := newGitCredentialHarness(t)
	h.extraIdentities = []config.Identity{{Name: "zhuravel", Kind: "gh", Login: "zhuravel"}}
	h.extraWatches = []config.Watch{{Owner: "personal", Identity: "zhuravel"}}
	if got := h.ask(gitCredentialGet("github.com", "personal/repo.git"), "get"); got != "" {
		t.Errorf("a gh identity without gh_config_dir answered %q", got)
	}
	if len(h.run.Calls) != 0 {
		t.Errorf("gh ran %d times for a gh identity without gh_config_dir", len(h.run.Calls))
	}
	// With its own dir it is read like an App's.
	dir := t.TempDir()
	h.extraIdentities = []config.Identity{{Name: "zhuravel", Kind: "gh", Login: "zhuravel", GHConfigDir: dir}}
	h.run.Rules = []execx.Rule{{Prefix: []string{"gh", "auth", "git-credential", "get"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if c.Env["GH_CONFIG_DIR"] != dir {
			return execx.Result{}, nil
		}
		return execx.Result{Stdout: []byte("username=zhuravel\npassword=tok-own\n")}, nil
	}}}
	if got := h.ask(gitCredentialGet("github.com", "personal/repo.git"), "get"); got != "username=zhuravel\npassword=tok-own\n" {
		t.Errorf("a gh identity with gh_config_dir answered %q", got)
	}
}

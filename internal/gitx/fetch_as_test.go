package gitx

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// asApp is a FetchAs that reads every repository of owner "talkable" as
// an App, in its gh config dir, and no other owner's.
func asApp(asked *[]string) func(context.Context, string, string) (map[string]string, bool, error) {
	return func(_ context.Context, owner, repo string) (map[string]string, bool, error) {
		*asked = append(*asked, owner+"/"+repo)
		if owner != "talkable" {
			return nil, false, nil
		}
		return map[string]string{"GH_CONFIG_DIR": "/state/gh/talkable-app", "GH_TOKEN": "", "GITHUB_TOKEN": ""}, true, nil
	}
}

// fetchAsRun answers the remote URL of dir with origin, a rev-parse with a
// commit and every other git command with a commit's ls-remote line.
func fetchAsRun(dir, origin string) *execx.Fake {
	return &execx.Fake{Rules: []execx.Rule{
		{Prefix: []string{"git", "-C", dir, "remote", "get-url"}, Result: execx.Result{Stdout: []byte(origin + "\n")}},
		{Prefix: []string{"git", "-C", dir, "rev-parse"}, Result: execx.Result{Stdout: []byte("0123456789abcdef0123456789abcdef01234567\n")}},
		{Prefix: []string{"git", "-C", dir}, Result: execx.Result{Stdout: []byte("0123456789abcdef0123456789abcdef01234567\tHEAD\n")}},
	}}
}

// With FetchAs ([github] fetch_as_poll), a fetch of a github.com origin
// goes as the identity FetchAs names for its owner and repository: to its
// HTTPS URL, gh git's only credential helper, the identity's gh config dir
// in its env. That holds for an HTTPS origin too, which before used the
// user's own helper (gh's default login), and with HTTPSFetch off.
func TestAFetchGoesAsTheIdentityFetchAsNames(t *testing.T) {
	const dir = "/repos/talkable"
	for _, origin := range []string{"https://github.com/talkable/talkable.git", "git@github.com:talkable/talkable.git"} {
		for _, https := range []bool{true, false} {
			run := fetchAsRun(dir, origin)
			var asked []string
			c := New(run)
			c.HTTPSFetch, c.FetchAs = https, asApp(&asked)
			if _, err := c.FetchPR(context.Background(), dir, 42); err != nil {
				t.Fatal(err)
			}
			fetch := callWith(t, run, "fetch")
			want := []string{"-C", dir, "-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential",
				"fetch", "--no-tags", "https://github.com/talkable/talkable.git", "+refs/pull/42/head:refs/magnum/pr/42"}
			if !slices.Equal(fetch.Args, want) {
				t.Errorf("origin %s https=%v: argv %q, want %q", origin, https, fetch.Args, want)
			}
			if fetch.Env["GH_CONFIG_DIR"] != "/state/gh/talkable-app" || fetch.Env["GH_TOKEN"] != "" {
				t.Errorf("origin %s: env %v, want the identity's gh config dir", origin, fetch.Env)
			}
			if fetch.Env["GIT_CONFIG_KEY_0"] != "core.hooksPath" {
				t.Errorf("origin %s: env %v lost gitx's own keys", origin, fetch.Env)
			}
			if !slices.Equal(asked, []string{"talkable/talkable"}) {
				t.Errorf("FetchAs asked for %q", asked)
			}
		}
	}
}

// An owner FetchAs names no identity for, and an origin that is not
// github.com, fetch as before (NetworkRemote's), with no identity env.
func TestAFetchFetchAsHasNoIdentityForGoesAsBefore(t *testing.T) {
	const dir = "/repos/x"
	for origin, want := range map[string][]string{
		"https://github.com/example/x.git": {"-C", dir, "fetch", "--no-tags", "origin", "refs/heads/main"},
		"git@github.com:example/x.git": {"-C", dir, "-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential",
			"fetch", "--no-tags", "https://github.com/example/x.git", "refs/heads/main"},
		"https://git.example.com/talkable/x.git": {"-C", dir, "fetch", "--no-tags", "origin", "refs/heads/main"},
	} {
		run := fetchAsRun(dir, origin)
		var asked []string
		c := New(run)
		c.HTTPSFetch, c.FetchAs = true, asApp(&asked)
		if err := c.fetch(context.Background(), dir, "fetch main", "refs/heads/main"); err != nil {
			t.Fatal(err)
		}
		fetch := callWith(t, run, "fetch")
		if !slices.Equal(fetch.Args, want) {
			t.Errorf("origin %s: argv %q, want %q", origin, fetch.Args, want)
		}
		if _, ok := fetch.Env["GH_CONFIG_DIR"]; ok {
			t.Errorf("origin %s: env %v, want no identity's", origin, fetch.Env)
		}
	}
}

// A FetchAs that fails (the identity's token cannot be made) fails the
// fetch before git runs it.
func TestAFetchWhoseIdentityFailsIsNotRun(t *testing.T) {
	const dir = "/repos/talkable"
	run := fetchAsRun(dir, "https://github.com/talkable/talkable.git")
	c := New(run)
	c.FetchAs = func(context.Context, string, string) (map[string]string, bool, error) {
		return nil, false, errors.New("mint refused")
	}
	err := c.fetch(context.Background(), dir, "fetch main", "refs/heads/main")
	if err == nil || !strings.Contains(err.Error(), "the identity that reads talkable/talkable: mint refused") {
		t.Fatalf("err = %v", err)
	}
	for _, call := range run.Calls {
		if slices.Contains(call.Args, "fetch") {
			t.Fatalf("git fetch ran: %q", call.Args)
		}
	}
}

// ls-remote of origin goes as FetchAs's identity too, as a fetch does.
func TestLsRemoteGoesAsTheIdentityFetchAsNames(t *testing.T) {
	const dir = "/repos/talkable"
	run := fetchAsRun(dir, "https://github.com/talkable/talkable.git")
	var asked []string
	c := New(run)
	c.FetchAs = asApp(&asked)
	if _, err := c.LsRemote(context.Background(), dir, time.Second, "HEAD"); err != nil {
		t.Fatal(err)
	}
	last := run.Calls[len(run.Calls)-1]
	want := []string{"-C", dir, "-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential",
		"ls-remote", "https://github.com/talkable/talkable.git", "HEAD"}
	if !slices.Equal(last.Args, want) || last.Env["GH_CONFIG_DIR"] != "/state/gh/talkable-app" {
		t.Errorf("argv %q env %v, want %q in the identity's dir", last.Args, last.Env, want)
	}
}

// A clone of a github.com repository goes as FetchAs's identity: over
// HTTPS (an SSH URL too), gh the clone command's only credential helper,
// the identity's env over the command, and no helper written into the new
// clone (magnum's fetches name theirs; other git asks the user's, such as
// `magnum git-credential`). A repository FetchAs names none for clones as
// before.
func TestACloneGoesAsTheIdentityFetchAsNames(t *testing.T) {
	ctx := context.Background()
	var asked []string
	c, f := newFake(okRule("git"))
	c.FetchAs = asApp(&asked)
	if err := c.Clone(ctx, GitHubSSHURL("talkable", "widget"), "/repos/widget"); err != nil {
		t.Fatal(err)
	}
	call := wantCall(t, f, 0, true, "git",
		"-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential",
		"clone", "--quiet", "--", "https://github.com/talkable/widget.git", "/repos/widget")
	if call.Env["GH_CONFIG_DIR"] != "/state/gh/talkable-app" || call.Env["GIT_TERMINAL_PROMPT"] != "0" {
		t.Errorf("clone env %v, want the identity's dir over gitx's own", call.Env)
	}
	// A clone with gh as its helper (a pool's HTTPS clone) keeps none either.
	if err := c.CloneWith(ctx, GitHubHTTPSURL("talkable", "gem"), "/repos/gem", CloneOptions{CredentialHelper: GHCredentialHelper}); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f, 1, true, "git",
		"-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential",
		"clone", "--quiet", "--", "https://github.com/talkable/gem.git", "/repos/gem")
	if err := c.Clone(ctx, GitHubSSHURL("example", "other"), "/repos/other"); err != nil {
		t.Fatal(err)
	}
	call = wantCall(t, f, 2, true, "git", "clone", "--quiet", "--", "git@github.com:example/other.git", "/repos/other")
	if want := gitEnv(true); !maps.Equal(call.Env, want) {
		t.Errorf("clone env %v, want gitx's own alone", call.Env)
	}
}

// callWith is the last call of run whose arguments hold word.
func callWith(t *testing.T, run *execx.Fake, word string) execx.Cmd {
	t.Helper()
	for _, c := range slices.Backward(run.Calls) {
		if slices.Contains(c.Args, word) {
			return c
		}
	}
	t.Fatalf("no call with %q among %v", word, run.Calls)
	return execx.Cmd{}
}

package slots

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// A per-PR worktree is made only from a clone whose origin is the PR's
// repository on github.com: the clone step once took any URL whose path
// named owner/name (any host), or that held the name anywhere (a local
// path), for the repository's clone.
func TestCreatePRWorktreeRefusesAnOriginOffGitHub(t *testing.T) {
	for _, url := range []string{
		"https://gitlab.com/zhuravel/widget.git",
		"git@gitlab.com:zhuravel/widget.git",
		"https://evil-github.com/zhuravel/widget.git",
		"git@evil-github.com:zhuravel/widget.git",
		"/srv/mirrors/zhuravel/widget.git",
	} {
		t.Run(url, func(t *testing.T) {
			f := newPerPR(t, true)
			h := f.h
			fakeOrigins(h, map[string]string{f.main: url})
			_, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
			if !errors.Is(err, ErrOriginMismatch) {
				t.Fatalf("err = %v, want ErrOriginMismatch", err)
			}
			if n := len(h.run.gitCalls("worktree", "add")); n != 0 {
				t.Fatal("worktree added from a clone whose origin is not on github.com")
			}
		})
	}
}

// The check is gitx's: every form of the github.com URL that magnum writes
// (the clone step's https://….git, or git@github.com:….git beside an owner's
// SSH clones) or accepts passes, the owner and the name in any case. A false
// refusal would stop every round of the repository.
func TestCreatePRWorktreeTakesAnyFormOfTheGitHubOrigin(t *testing.T) {
	for _, url := range []string{
		"https://github.com/zhuravel/widget.git",
		"https://github.com/zhuravel/widget",
		"https://github.com/zhuravel/widget/",
		"git@github.com:zhuravel/widget.git",
		"git@github.com:zhuravel/widget",
		"ssh://git@github.com/zhuravel/widget",
		"ssh://git@github.com/zhuravel/widget.git",
		"git@github.com:Zhuravel/Widget.git",
		"https://github.com/ZHURAVEL/WIDGET",
	} {
		t.Run(url, func(t *testing.T) {
			f := newPerPR(t, true)
			h := f.h
			fakeOrigins(h, map[string]string{f.main: url})
			if _, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7); err != nil {
				t.Fatalf("CreatePRWorktree with origin %s: %v", url, err)
			}
		})
	}
}

// fakeOriginExit makes git's read of dir's origin exit code with stderr.
func fakeOriginExit(h *harness, dir string, code int, stderr string) {
	prev := h.run.fakeGit
	h.run.fakeGit = func(c execx.Cmd) bool {
		return len(c.Args) >= 4 && c.Args[0] == "-C" && c.Args[1] == dir && c.Args[2] == "remote" && c.Args[3] == "get-url" ||
			prev != nil && prev(c)
	}
	h.fake.Rules = slices.Insert(h.fake.Rules, 0, execx.Rule{Prefix: []string{"git", "-C", dir, "remote", "get-url"},
		Result: execx.Result{Code: code, Stderr: []byte(stderr)}})
}

// fetches are the git calls that fetch anything.
func (h *harness) fetches() []execx.Cmd {
	var out []execx.Cmd
	for _, c := range h.run.gitCalls() {
		if slices.Contains(c.Args, "fetch") {
			out = append(out, c)
		}
	}
	return out
}

// One main clone never serves two repositories: a folder at the clone's path
// whose origin is another repository on GitHub (both watches' clone_root is
// the same folder) is refused before anything is fetched into it, in words
// that name both repositories and the clone_root, with the fix.
func TestCreatePRWorktreeRefusesTheCloneOfAnotherRepositoryBeforeAnyFetch(t *testing.T) {
	f := newPerPR(t, true)
	h := f.h
	fakeOrigins(h, map[string]string{f.main: "https://github.com/example/widget.git"})
	_, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
	if !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("err = %v, want ErrOriginMismatch", err)
	}
	msg := err.Error()
	for _, want := range []string{f.main + " is the clone of example/widget, not of zhuravel/widget", "clone_root " + f.cloneRt,
		"one clone never serves two repositories", "a clone_root of its own"} {
		if !strings.Contains(msg, want) {
			t.Errorf("err = %q, want %q in it", msg, want)
		}
	}
	if c := h.fetches(); len(c) != 0 {
		t.Fatalf("fetched into the clone of another repository: %v", c)
	}
	h.wantNoGit(t, "worktree", "add")
}

// A folder with no origin, and one whose origin git cannot read, is refused
// in words of its own, before anything is fetched into it.
func TestCreatePRWorktreeRefusesAFolderWithNoOriginOrOneItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		code       int
		stderr     string
	}{
		{"no origin", " has no origin, so it is no clone of zhuravel/widget", 2, "error: No such remote 'origin'\n"},
		{"unreadable", "cannot read the origin of ", 128, "fatal: bad config line 1 in file .git/config\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPerPR(t, true)
			h := f.h
			fakeOriginExit(h, f.main, tc.code, tc.stderr)
			_, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
			if !errors.Is(err, ErrOriginMismatch) || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "clone_root "+f.cloneRt) {
				t.Fatalf("err = %v, want ErrOriginMismatch saying %q", err, tc.want)
			}
			if c := h.fetches(); len(c) != 0 {
				t.Fatalf("fetched: %v", c)
			}
		})
	}
}

// The fix the refusal names heals the round: once the watch has a clone_root
// of its own, the refused row (provisioning, nothing made) moves to the clone
// there, since nothing of its was made in the clone of the other repository.
func TestARefusedWorktreeMovesWhenItsWatchGetsACloneRootOfItsOwn(t *testing.T) {
	f := newPerPR(t, true)
	h := f.h
	fakeOrigins(h, map[string]string{f.main: "https://github.com/example/widget.git"})
	if _, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("err = %v, want ErrOriginMismatch", err)
	}
	own := filepath.Join(h.root, "zhuravel")
	clone := filepath.Join(own, "widget")
	copyRepo(t, fixtures(t).widget.main, clone)
	fakeOrigins(h, map[string]string{clone: gitx.GitHubHTTPSURL("zhuravel", "widget")})
	f.watch.CloneRoot = own
	sl, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
	if err != nil {
		t.Fatalf("CreatePRWorktree after the fix: %v", err)
	}
	if sl.MainClone != clone || sl.Path != PRWorktreePath(clone, 7) || sl.State != store.SlotClaimed {
		t.Fatalf("slot = %+v", sl)
	}
}

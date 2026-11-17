package slots

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
)

// CloneRefusal is CheckClone's refusal of a folder as a repository's main
// clone: what is wrong with it, and the fix. It wraps ErrOriginMismatch, and
// the error of git's read of the origin when that read failed.
type CloneRefusal struct {
	What string // "~/Projects/widget is the clone of example/widget, not of zhuravel/widget, …"
	Fix  string // "give one of their watches a clone_root of its own, …"
	err  error  // git's, when the origin could not be read
}

// Error is ErrOriginMismatch's text, what is wrong, and the fix.
func (r *CloneRefusal) Error() string {
	return ErrOriginMismatch.Error() + ": " + r.What + "; " + r.Fix
}

// Unwrap is ErrOriginMismatch, and git's error when the read failed.
func (r *CloneRefusal) Unwrap() []error {
	if r.err != nil {
		return []error{ErrOriginMismatch, r.err}
	}
	return []error{ErrOriginMismatch}
}

// CheckClone is the check that a folder that exists passes before magnum
// takes it for repo's main clone under cloneRoot (the watch's clone_root):
// the clone step of a per-PR worktree runs it before anything is fetched
// into the folder, and `magnum doctor` runs it on each watched repository's
// existing main clone. The folder must be a git repository whose origin
// (`git remote get-url origin`) is repo on github.com: gitx.OriginMatches,
// the check of clone discovery (gitx FindClone), which takes every form of
// the URL magnum writes (https://github.com/<repo>.git, the clone's default,
// and git@github.com:<repo>.git, beside an owner's SSH clones) or accepts
// (with or without .git, ssh://git@github.com/<repo>, the owner and the name
// in any case). One clone never serves two repositories: a clone of another
// one is refused in words that name both and the clone_root. A folder that is
// no git repository, one with no origin and one whose origin git cannot read
// are refused in words of their own. Every refusal is a *CloneRefusal.
func CheckClone(ctx context.Context, git *gitx.Client, cloneRoot, repo, mainClone string) error {
	owner, name, _ := strings.Cut(repo, "/")
	beside := owner + "-" + name
	if !gitx.IsRepo(mainClone) {
		return &CloneRefusal{
			What: fmt.Sprintf("%s exists but is not a git clone, so it cannot be the clone of %s (clone_root %s)", mainClone, repo, cloneRoot),
			Fix:  fmt.Sprintf("move it away, or clone %s next to it as %s", repo, beside),
		}
	}
	url, err := git.RemoteURL(ctx, mainClone)
	if ee, ok := errors.AsType[*execx.ExitError](err); ok && ee.Code == 2 { // git: no such remote
		return &CloneRefusal{
			What: fmt.Sprintf("%s has no origin, so it is no clone of %s (clone_root %s)", mainClone, repo, cloneRoot),
			Fix:  fmt.Sprintf("set its origin (`git -C %s remote add origin %s`) if it is one, else move it away", mainClone, gitx.GitHubHTTPSURL(owner, name)),
		}
	}
	if err != nil {
		return &CloneRefusal{
			What: fmt.Sprintf("cannot read the origin of %s, the folder of %s's clone (clone_root %s): %v", mainClone, repo, cloneRoot, err),
			Fix:  fmt.Sprintf("check it with `git -C %s remote get-url origin`", mainClone),
			err:  err,
		}
	}
	if gitx.OriginMatches(url, owner, name) {
		return nil
	}
	if r, ok := gitx.ParseRemote(url); ok && r.Host == "github.com" {
		return &CloneRefusal{
			What: fmt.Sprintf("%s is the clone of %s, not of %s: both map to it under clone_root %s, and one clone never serves two repositories",
				mainClone, r.FullName(), repo, cloneRoot),
			Fix: fmt.Sprintf("give one of their watches a clone_root of its own, exclude one of the two from its watch, or clone %s next to it as %s",
				repo, beside),
		}
	}
	return &CloneRefusal{
		What: fmt.Sprintf("the origin of %s is %q, not github.com/%s, so it is no clone of %s (clone_root %s)", mainClone, url, repo, repo, cloneRoot),
		Fix:  fmt.Sprintf("move it away, or clone %s next to it as %s", repo, beside),
	}
}

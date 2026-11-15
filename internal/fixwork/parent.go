package fixwork

// The merge of a PR's parent (its base branch) that the fix loop makes
// first, which both daemons share while the loop moves into the factory:
// the words of a merge the daemon did not push, the check that a fixer's
// merge is one `magnum push` handed over, the base as GitHub has it now,
// and what moved between a merge's y/N and its run (the engine's
// fix_parent.go and fix_parent_bind.go, whose state stays the engine's).

import (
	"context"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/textx"
)

// oneLine is s on one line, redacted and cut to n runes, as the engine's
// words of a failure put it.
func oneLine(s string, n int) string {
	return textx.Clip(strings.TrimSpace(execx.Redact(strings.Join(strings.Fields(s), " "))), n)
}

// NeedsWorkflowsWords are the words of every refusal of a push for want of
// the Workflows permission on the fixer App (the engine's pushMerge, the
// factory's).
const NeedsWorkflowsWords = "needs Workflows on the App"

// MergeFacts are what a merge of the parent is about, as its y/N asked it
// and as it is now: the PR's head, its base, the base's tip, how many files
// the merge of that tip conflicts in and the merge held for your y ("" for
// a merge to make).
type MergeFacts struct {
	Head, Base, Tip string
	Conflicts       int
	Merge           string
}

// MergeMoved says what moved between asked, what the y/N of label's merge
// asked about, and now, the merge as it is: the PR's head, its base (a
// retarget), the base's tip, the merge's conflicts or the merge held; ""
// when nothing did.
func MergeMoved(label string, asked, now MergeFacts) string {
	const nothing = " since you asked: nothing was merged; ask again"
	short := textx.ShortSHA
	switch {
	case !strings.EqualFold(asked.Head, now.Head):
		return fmt.Sprintf("%s: its head moved from %s to %s", label, short(asked.Head), short(now.Head)) + nothing
	case asked.Base != now.Base:
		return fmt.Sprintf("%s: its base moved from %s to %s", label, asked.Base, now.Base) + nothing
	case !strings.EqualFold(asked.Tip, now.Tip):
		return fmt.Sprintf("%s: %s moved from %s to %s", label, now.Base, short(asked.Tip), short(now.Tip)) + nothing
	case asked.Conflicts != now.Conflicts:
		return fmt.Sprintf("%s: the merge of %s at %s has %s now, and you were asked about %s: nothing was merged; ask again",
			label, now.Base, short(now.Tip), ConflictWords(now.Conflicts), ConflictWords(asked.Conflicts))
	case !strings.EqualFold(asked.Merge, now.Merge):
		return fmt.Sprintf("%s: magnum holds the merge %s now, and you were asked about %s: nothing was merged; ask again",
			label, short(now.Merge), short(asked.Merge))
	}
	return ""
}

// ConflictWords says how many files a merge conflicts in: "no conflict",
// "2 conflicting files".
func ConflictWords(n int) string {
	if n == 0 {
		return "no conflict"
	}
	return textx.Count(n, "conflicting file", "conflicting files")
}

// MergeByHand is what you do with a merge of the parent of label (its
// branch headRef) that magnum did not push (why): GitHub's Update branch
// for a head that merges the base cleanly; for one that conflicts (c, the
// conflict the fixer was given: zero for none), which GitHub offers no
// Update branch on, the merge by hand and its conflicting paths, as a
// conflict: entry of the fixer's names them. A refusal for want of
// Workflows on the App also names the grant and `magnum merge-parent`.
func MergeByHand(label, headRef string, c Conflict, why string) string {
	what := "merge it on GitHub (Update branch)"
	if c.SHA != "" {
		paths := strings.Join(c.Paths[:min(3, len(c.Paths))], ", ")
		if more := len(c.Paths) - 3; more > 0 {
			paths += fmt.Sprintf(" and %d more", more)
		}
		what = fmt.Sprintf("merge %s into %s by hand and resolve %s (GitHub offers no Update branch on a conflict)", c.Base, headRef, paths)
	}
	if strings.Contains(why, NeedsWorkflowsWords) {
		what += fmt.Sprintf(", or grant Workflows on the App and run `magnum merge-parent %s` again", label)
	}
	return what
}

// ParentNote is what you are told of a merge of the parent of label the
// daemon did not push (why): "magnum did not merge the parent of <PR>:
// <why>; " and what to do (byHand, MergeByHand's words).
func ParentNote(label, why, byHand string) string {
	return fmt.Sprintf("magnum did not merge the parent of %s: %s; %s", label, why, byHand)
}

// HandRefusedWords are your words for role's merge of the parent of label
// that the daemon did not push (why), with what to do (byHand).
func HandRefusedWords(role, label, why, byHand string) string {
	return fmt.Sprintf("magnum did not push %s's merge of the parent of %s: %s; %s", role, label, why, byHand)
}

// HandedMergeOf reports whether commits, the first-parent chain from a
// fixer's turn's head to the head it left (gitx.FirstParentIdentities,
// newest first), are one merge `magnum push` handed over, and the commit it
// merges: exactly one commit, of two parents whose first is head, by email
// (the fix identity's bot) as author and committer. A chain of more (the
// fixer's commits beside the merge) is none: the daemon's Workflows token
// carries the merge alone. Whether it changes workflow files, and whether
// the commit it merges is on the base as GitHub has it, are the caller's.
func HandedMergeOf(commits []gitx.CommitIdentity, head, email string) (string, bool) {
	if len(commits) != 1 {
		return "", false
	}
	c := commits[0]
	if len(c.Parents) != 2 || c.Parents[0] != head || !strings.EqualFold(c.AuthorEmail, email) || !strings.EqualFold(c.CommitterEmail, email) {
		return "", false
	}
	return c.Parents[1], true
}

// BaseRead is the PR's base as a Details read of GitHub showed it: the
// client that read it (Client false: none), the read's error, whether the
// PR was in the answer (Found), its base branch's name and that branch's
// tip now (BaseTipOid, never BaseRefOid).
type BaseRead struct {
	Client bool
	As     string
	Err    error
	Found  bool
	Name   string
	Tip    string
}

// AncestorGit tells whether a commit is an ancestor of another in a clone
// (*gitx.Client has it).
type AncestorGit interface {
	IsAncestor(ctx context.Context, dir, ancestor, rev string) (bool, error)
}

// BaseOnGitHub checks b, the commit of the PR's base a merge into head
// merges, against the base as GitHub has it now (read, never a ref of the
// clone at dir, which the fixer's pane can write): the PR's base on GitHub
// is still b.Base, b.SHA is on it (its tip has it, as dir's git knows the
// tip: a fetch of the base brings it) and head lacks b.SHA. It returns that
// tip, or why not (refused), in a few words for a push's refusal.
func BaseOnGitHub(ctx context.Context, git AncestorGit, dir string, read BaseRead, b Conflict, head string) (tip, refused string) {
	switch {
	case !read.Client:
		return "", fmt.Sprintf("no GitHub client of %s says where the tip of %s is", read.As, b.Base)
	case read.Err != nil:
		return "", fmt.Sprintf("GitHub does not say where the tip of %s is: %s", b.Base, oneLine(read.Err.Error(), 200))
	case !read.Found || read.Tip == "":
		return "", fmt.Sprintf("GitHub does not say where the tip of %s is", b.Base)
	case read.Name != b.Base:
		return "", fmt.Sprintf("the PR's base on GitHub is %s now, not %s", read.Name, b.Base)
	}
	short := textx.ShortSHA(b.SHA)
	switch on, err := git.IsAncestor(ctx, dir, b.SHA, read.Tip); {
	case err != nil:
		return "", fmt.Sprintf("whether %s is on %s as GitHub has it (its tip is %s) could not be checked: %s", short, b.Base, textx.ShortSHA(read.Tip),
			oneLine(err.Error(), 200))
	case !on:
		return "", fmt.Sprintf("%s is not on %s as GitHub has it (its tip is %s)", short, b.Base, textx.ShortSHA(read.Tip))
	}
	switch in, err := git.IsAncestor(ctx, dir, b.SHA, head); {
	case err != nil:
		return "", fmt.Sprintf("whether the head has %s already could not be checked: %s", short, oneLine(err.Error(), 200))
	case in:
		return "", fmt.Sprintf("the head has %s already: the merge brings nothing of %s", short, b.Base)
	}
	return read.Tip, ""
}

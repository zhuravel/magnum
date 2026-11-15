package fixwork

// The words and the stale checks of a merge of the parent that is held for
// your y (HeldMerge), which hold no state of either daemon: the engine's
// fix_held_merge.go held its merges with them first, and the factory's
// fix_held_merge.go holds its own with the same words (T4c.2 of the fix
// loop's move, its item 4).

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// HeldMergeAttention is the PR's attention while h is held: "fix: merge
// ready: claude-fix merged master at c0c0c0c and resolved 5 conflicts. It
// changes .github/workflows/ci.yml and pronto.yml. fixer-app[bot] pushes it
// only after your y: P asks (e shows held-merge.diff).", and for a fix of
// findings' merge " The findings wait for the next fix after the push."
func HeldMergeAttention(h HeldMerge) string {
	merged := fmt.Sprintf("%s merged %s at %s", h.Role, h.Base, textx.ShortSHA(h.Tip))
	if h.Conflicts > 0 {
		merged += " and resolved " + textx.Count(h.Conflicts, "conflict", "conflicts")
	}
	what := fmt.Sprintf("%s. It changes %s. %s pushes it only after your y: P asks (e shows %s).", merged, WorkflowWords(h.Workflows), h.Login,
		HeldMergeFile)
	if h.Findings {
		what += " The findings wait for the next fix after the push."
	}
	return attention.MergeReadyText(what)
}

// WorkflowWords names files, workflow files, as a held merge's words do:
// the first by its path, the next two by their path under
// .github/workflows/, and how many more: ".github/workflows/ci.yml and
// pronto.yml". The names are the fixer's merge's, so their control and
// format characters are escaped (EscapeControls) on their way to the y/N,
// the attention and the alert.
func WorkflowWords(files []string) string {
	words := make([]string, 0, 4)
	for i, f := range files[:min(3, len(files))] {
		if i > 0 {
			f = strings.TrimPrefix(f, WorkflowsPath+"/")
		}
		words = append(words, EscapeControls(f)) // a name the fixer chose: no bidi control reaches the y/N
	}
	if more := len(files) - 3; more > 0 {
		words = append(words, fmt.Sprintf("%d more", more))
	}
	return andList(words)
}

// andList joins words with commas and a last "and".
func andList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// HeldMergeWords name h: "claude-fix's merge d3d3d3d of master at c0c0c0c".
func HeldMergeWords(h HeldMerge) string {
	return fmt.Sprintf("%s's merge %s of %s at %s", h.Role, textx.ShortSHA(h.Merge), h.Base, textx.ShortSHA(h.Tip))
}

// HeldPushWords say what h's push does, into branch: "magnum pushes
// claude-fix's merge d3d3d3d of master at c0c0c0c into feature as
// fixer-app[bot] with the Workflows token; it changes
// .github/workflows/ci.yml and pronto.yml (held-merge.diff)". They name
// the merge, so a merge held again of the same tip asks another question.
func HeldPushWords(h HeldMerge, branch string) string {
	return fmt.Sprintf("magnum pushes %s into %s as %s with the Workflows token; it changes %s (%s)",
		HeldMergeWords(h), branch, h.Login, WorkflowWords(h.Workflows), HeldMergeFile)
}

// HeldRest is what attention, a PR's attention as it is stored, says after
// h's words (HeldMergeAttention): the calls the loop carried and the
// decisions kept ("; …"), and any lines under them; ok is false when it does
// not start with h's words.
func HeldRest(attention string, h HeldMerge) (rest string, ok bool) {
	if h.Attention == "" {
		return "", false
	}
	rest, ok = strings.CutPrefix(attention, strings.TrimSuffix(h.Attention, "."))
	return strings.TrimPrefix(rest, "."), ok
}

// HeldNow is what a held merge is checked against (HeldStale): the
// repository (owner/name) and the PR's row in magnum's registry, whose the
// PR is (NotYours: why it is not yours, "" while it is), the identity the
// repository's fix role acts as now ("" for none), and GitHub's Details of
// the PR (Has false when there are none: no read, or one that failed).
type HeldNow struct {
	Repo     string
	PR       store.PR
	NotYours string
	Identity string
	Details  github.PRDetails
	Has      bool
}

// HeldStale says why h went stale against now, "" when it did not: the PR
// merged or closed or is no longer yours, h names another PR than now's or
// another fix identity than the fix role's now, or the PR's head or its
// base moved, as its registry row has them, or, with the Details, its head,
// its base or its base's tip moved on GitHub, or the base branch is gone
// there.
func HeldStale(h HeldMerge, now HeldNow) string {
	short := textx.ShortSHA
	pr, d := now.PR, now.Details
	switch {
	case pr.GHState == store.GHMerged:
		return "the PR merged"
	case pr.GHState == store.GHClosed:
		return "the PR closed"
	case pr.GHState != store.GHOpen:
		return "GitHub no longer lists the PR as open"
	case now.NotYours != "":
		return now.NotYours
	case !strings.EqualFold(h.Repo, now.Repo) || h.Number != pr.Number:
		return fmt.Sprintf("its row names %s#%d", h.Repo, h.Number)
	case now.Identity != h.Identity:
		return fmt.Sprintf("the fix identity is %s now, not %s", cmp.Or(now.Identity, "none"), h.Identity)
	case !strings.EqualFold(pr.HeadSHA, h.Head):
		return fmt.Sprintf("its head moved from %s to %s", short(h.Head), short(pr.HeadSHA))
	case store.Deref(pr.BaseRef) != h.Base:
		return fmt.Sprintf("its base moved from %s to %s", h.Base, store.Deref(pr.BaseRef))
	case !now.Has:
	case d.HeadRefOid != "" && !strings.EqualFold(d.HeadRefOid, h.Head):
		return fmt.Sprintf("its head moved on GitHub from %s to %s", short(h.Head), short(d.HeadRefOid))
	case d.BaseRefName != "" && d.BaseRefName != h.Base:
		return fmt.Sprintf("its base moved on GitHub from %s to %s", h.Base, d.BaseRefName)
	case d.BaseTipOid == "":
		return h.Base + " is gone on GitHub"
	case !strings.EqualFold(d.BaseTipOid, h.Tip):
		return fmt.Sprintf("%s moved on GitHub from %s to %s", h.Base, short(h.Tip), short(d.BaseTipOid))
	}
	return ""
}

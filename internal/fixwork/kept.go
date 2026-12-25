package fixwork

// The commits of a fix checkout the factory kept (DECISIONS "A stop names
// the commit it kept"). A claim's switch, a release and the end of a carry
// leave the commits of a fix checkout that are on no remote on no branch,
// so the factory points a ref of the repository's main clone at them first
// (refs/magnum/factory-kept/<N>/<sha>). KeptCommit is the record of one such
// ref: the factory's look keeps the list in its ledger (Ledger.Kept), and
// the stop's answer, `magnum factory status` and the PR's card say it from
// that one record, with the git command that takes the commits. A kept ref
// with no record is adopted from the clone (a record with no time).

import (
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/textx"
)

// KeptCommit is a commit of a PR's fix checkout that the factory kept under
// Ref in the repository's main clone (Clone, its path on this machine): SHA
// carried Commits commits on no remote when it was kept, at At (0: the count
// could not be read). Merge says that SHA has two parents or more (a held
// turn's merge of the base, a carry's merge of the PR's new head), which no
// cherry-pick takes. A record with no time is of a ref the factory found in
// the clone with no record (kept by a build that recorded none, or by a keep
// whose daemon stopped before its note), its count and kind read from git
// then, at Found. The ref stays until the factory prunes it (KeptUntil, from
// Since) or you delete it; the ledger drops the record once the ref is gone,
// or once the PR's head holds the commit.
type KeptCommit struct {
	Ref     string    `json:"ref"`
	SHA     string    `json:"sha"`
	Commits int       `json:"commits,omitempty"`
	Merge   bool      `json:"merge,omitempty"`
	Clone   string    `json:"clone"`
	At      time.Time `json:"at,omitzero"`
	Found   time.Time `json:"found,omitzero"`
}

// Since is when the commit's stay began, which the prune counts from: its
// keep, or for a record with no time of one when the factory found the ref;
// zero for a record of a build that wrote neither, which the factory's next
// pass dates.
func (k KeptCommit) Since() time.Time {
	if k.At.IsZero() {
		return k.Found
	}
	return k.At
}

// KeptUntil is how long a kept commit's ref stays, in words: the factory
// deletes it once both its keep and the end of its PR (closed or merged) are
// 14 days old (its fixKeptKeep, which a test holds these words to).
const KeptUntil = "for at least 14 days and until 14 days after the PR closes"

// Count is how many commits the kept commit carries, in words: "1 commit on
// no remote", "4 commits on no remote", and "commits on no remote" for a
// count that could not be read.
func (k KeptCommit) Count() string {
	if k.Commits < 1 {
		return "commits on no remote"
	}
	return textx.Count(k.Commits, "commit", "commits") + " on no remote"
}

// Take is the git command that takes the kept commits, with what it does:
// a cherry-pick of one commit; for one commit that is a merge, which git
// refuses to cherry-pick ("is a merge but no -m option was given"), the
// show of the merge and `git merge` on the PR's branch; and for several the
// log that lists them and the merge that takes them. clone is the main
// clone as the command names it ("": its path, quoted for a shell when it
// needs it; a caller that shortens the path passes its own word).
func (k KeptCommit) Take(clone string) string {
	if clone == "" {
		clone = execx.ShellQuote(k.Clone)
	}
	switch {
	case k.Commits == 1 && k.Merge:
		return fmt.Sprintf("`git -C %s show %s` shows the merge, `git merge %s` on the PR's branch takes it", clone, k.SHA, k.SHA)
	case k.Commits == 1:
		return fmt.Sprintf("`git -C %s cherry-pick %s` takes it", clone, k.SHA)
	}
	return fmt.Sprintf("`git -C %s log --oneline %s --not --remotes` lists them, `git merge %s` on the PR's branch takes them", clone, k.SHA, k.SHA)
}

// Words say the kept commit whole, as the stop's answer and the fix.kept
// event do: how many commits, the ref, the clone, how long the ref stays and
// the command that takes them.
func (k KeptCommit) Words() string {
	verb := "are"
	if k.Commits == 1 {
		verb = "is"
	}
	return fmt.Sprintf("%s %s kept as %s in %s %s: %s", k.Count(), verb, k.Ref, k.Clone, KeptUntil, k.Take(""))
}

// Line says the kept commit in one line of a list whose reader knows the
// PR, as `magnum factory status` does: how many commits, the ref and the
// command that takes them (clone: Take's).
func (k KeptCommit) Line(clone string) string {
	return fmt.Sprintf("%s as %s: %s", k.Count(), k.Ref, k.Take(clone))
}

// AddKept adds the kept commits whose ref the ledger's list does not have,
// oldest first, in a list of its own (never the one another copy of the
// ledger shares), and returns them: the ones to say, once each. A ref the
// list has keeps its record, so a keep said twice (by a move's guard and by
// the end of its carry) is one record; but a record with no time (a ref the
// factory found in the clone) takes the keep's, which says when and how
// many. changed says whether the list changed.
func (l *Ledger) AddKept(kept ...KeptCommit) (added []KeptCommit, changed bool) {
	l.Kept = slices.Clone(l.Kept)
	for _, k := range kept {
		i := slices.IndexFunc(l.Kept, func(have KeptCommit) bool { return have.Ref == k.Ref })
		switch {
		case i < 0:
			l.Kept = append(l.Kept, k)
			added = append(added, k)
			changed = true
		case l.Kept[i].At.IsZero() && !k.At.IsZero():
			l.Kept[i] = k
			changed = true
		}
	}
	return added, changed
}

// DateKept starts the stay of the records with no time of their own
// (KeptCommit.Since) at now, in a list of its own, and reports whether it
// dated any.
func (l *Ledger) DateKept(now time.Time) (dated bool) {
	l.Kept = slices.Clone(l.Kept)
	for i, k := range l.Kept {
		if k.Since().IsZero() {
			l.Kept[i].Found, dated = now, true
		}
	}
	return dated
}

// DropKept drops from the ledger's list the kept commits whose ref is
// among refs (the refs the main clone has no more, and the ones whose
// commit the PR's head holds), in a list of its own, and reports whether it
// dropped any.
func (l *Ledger) DropKept(refs []string) bool {
	var still []KeptCommit
	for _, k := range l.Kept {
		if !slices.Contains(refs, k.Ref) {
			still = append(still, k)
		}
	}
	dropped := len(still) != len(l.Kept)
	l.Kept = still
	return dropped
}

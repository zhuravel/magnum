package engine

// git's own merge decides whether a review stands after a base merge
// (DECISIONS "git's own merge decides whether a review stands after a base
// merge"): the comparison of the PR's own diff before and after a push
// (base_merge.go) cannot know where the PR's lines sit in a file. On
// talkable#12058 git placed an added blank line at the other end of the
// PR's block once master added lines next to it: the same change read as
// changed, and a full round re-reviewed it. For a push that merged the base
// branch in or was rebased (viaBase), the engine asks git, in the
// repository's mirror (internal/staging's, BaseMerges), for the plain merge
// of the reviewed commit with the base commit the new head is built on
// (GitHub's merge base of the base branch and the head):
//
//   - clean, and the head's tree: the push added nothing, the class base;
//   - clean, another tree: the push's own change is the head against that
//     merge, a real patch, measured and classed as a plain push is
//     (trivial with base and the classes it needs when all are listed, and
//     no steering file in the push's range or reached by the reviewed
//     commit's or the head's links);
//   - conflicts: the author's resolution is code no review has seen, a
//     delta of the head against the merge with git's markers, never 0
//     lines and never trivial;
//   - a final failure (no mirror for this run, its volume not mounted, a
//     commit the remote refuses, a git that fails or runs out of time): the
//     PR's own diff decides, as before.
//
// git never runs on the tick (fix round 1): BaseMerges.Merge starts each
// check in the background and the tick reads its outcome once it is final.
// Until then the push is pending, measured by the PR's own diff but never
// settled on it (the strict side: the own diff may call unchanged what git
// calls changed), and its delta record says so (DeltaRecord.GitPending);
// a later tick that finds the answer in measures the push again
// (settleGitAnswer), and so do the dispatch's look (settleSmallDelta) and
// the delta check's (confirmDeltaCheck).

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// BaseMerges checks base merges in the repositories' mirrors:
// *staging.Client. Merge never waits on git: it returns a check's final
// outcome (done) or starts the check in the background.
type BaseMerges interface {
	Merge(repo string, q staging.MergeQuery) (staging.MergeResult, bool)
}

// gitMergeKeep is how many events of base merges the engine remembers it
// told; past it they are all forgotten (an outcome may be told again).
const gitMergeKeep = 256

// gitMerge is git's answer to a base merge (mergeByGit), or why there is
// none: pending while its check has no final outcome yet.
type gitMerge struct {
	answered bool
	pending  bool
	why      string // no answer: why git could not give one (yet)
	base     string // the base commit the head is built on
	ans      staging.MergeAnswer
}

// same reports whether git's plain merge is the head's tree.
func (g gitMerge) same() bool { return g.answered && g.ans.Same() }

// size is the push's own change beyond git's merge for the re-review
// threshold, measured as a plain push is (MeasureDelta of the head against
// the merge); with conflicts, at least one line per conflicted path, so a
// resolution never counts 0 (a conflict in a documentation file counts no
// line of its own).
func (g gitMerge) size() DeltaSize {
	s := MeasureDelta(g.ans.Files)
	if n := len(g.ans.Conflicts); n > 0 {
		s.Lines = max(s.Lines, n)
	}
	return s
}

// lineCounts are every added and removed line of the push's own change
// beyond git's merge (comments and blank lines too): the since-review size.
func (g gitMerge) lineCounts() (additions, deletions int) {
	for _, f := range g.ans.Files {
		for l := range strings.SplitSeq(f.Patch, "\n") {
			switch {
			case strings.HasPrefix(l, "+"):
				additions++
			case strings.HasPrefix(l, "-"):
				deletions++
			}
		}
	}
	return additions, deletions
}

// gitMerges is what the engine keeps of base merges' checks
// (Engine.merges): the events it told, and the since-review pairs that
// wait on a check. Rounds ask from their goroutines, hence the lock.
type gitMerges struct {
	mu   sync.Mutex
	told map[string]string // the last pr.base_merge event of each PR's range
	// waits are the since-review pairs ("<pr>:<base>:<head>") whose
	// check had no final outcome at their last measure, with its query:
	// a poll asks the check (cheap) before it measures the pair again.
	waits map[string]staging.MergeQuery
}

// tell reports whether msg is new for key (the PR's range), and keeps it.
func (m *gitMerges) tell(key, msg string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.told[key] == msg {
		return false
	}
	if m.told == nil || len(m.told) >= gitMergeKeep {
		m.told = map[string]string{}
	}
	m.told[key] = msg
	return true
}

// wait keeps (q set) or drops a since-review pair's waiting check, and
// returns the one kept before.
func (m *gitMerges) wait(key string, q *staging.MergeQuery) (staging.MergeQuery, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.waits[key]
	switch {
	case q == nil:
		delete(m.waits, key)
	case m.waits == nil || len(m.waits) >= gitMergeKeep:
		m.waits = map[string]staging.MergeQuery{key: *q}
	default:
		m.waits[key] = *q
	}
	return prev, ok
}

// mergeByGit is git's outcome for the merge of from, the reviewed commit,
// with base, the base commit to is built on, compared with to (BaseMerges):
// its final answer or failure, or pending while its check runs in the
// background (started here when it has not been).
func (e *Engine) mergeByGit(repo store.Repo, from, base, to string) gitMerge {
	g := gitMerge{base: base}
	switch {
	case e.d.Merges == nil:
		g.why = "no mirror checks base merges in this run (a dry run or a replay)"
		return g
	case base == "":
		g.why = "GitHub did not say which base commit the head is built on"
		return g
	}
	res, done := e.d.Merges.Merge(repo.FullName(), staging.MergeQuery{Reviewed: from, Base: base, Head: to})
	switch {
	case !done:
		g.pending, g.why = true, "git's answer is not in yet"
		if res.Err != nil {
			g.why += " (its last try: " + oneLine(res.Err.Error(), triageWhyRunes) + ")"
		}
	case res.Err != nil:
		g.why = oneLine(res.Err.Error(), triageWhyRunes)
	default:
		g.answered, g.ans = true, res.Answer
	}
	return g
}

// withGit reads git's outcome for m's range from...to when it merged the
// base branch in or was rebased (viaBase), with the base commit GitHub said
// the head is built on: m's size and files are git's when it answered
// (rangeMeasure.size).
func (e *Engine) withGit(repo store.Repo, m *rangeMeasure, from, to string) {
	if !viaBase(m.push) {
		return
	}
	g := e.mergeByGit(repo, from, m.headBase, to)
	m.git = &g
}

// steeringOf is staging.Deps.Steering: where the links and imports of a
// head's tree that steer the review agents lead (resolveConfigTargets, as
// configLinks reads a head in the PR's clone), with kinds' project paths
// (Engine.projectKinds).
func steeringOf(kinds func() []string) func(ctx context.Context, tree gitx.Tree, read func([]string) (map[string]string, error)) (map[string]string, error) {
	return func(ctx context.Context, tree gitx.Tree, read func([]string) (map[string]string, error)) (map[string]string, error) {
		k := kinds()
		return resolveConfigTargets(ctx, tree, func(p string) (string, bool) { return agentConfigPath(k, p) }, read)
	}
}

// settleGitAnswer measures again pr's push from its reviewed commit, a base
// merge whose delta was recorded while git's check had no final outcome
// (DeltaRecord.GitPending), once that check's outcome is final: a trivial
// push settles (settleTrivial, true), any other delta is recorded at its
// new size and the re-review timed again with it (queue). Nothing while the
// check runs, nor for a record of another range: a tick costs no GitHub
// call until the outcome is in.
func (e *Engine) settleGitAnswer(ctx context.Context, repo store.Repo, w config.Watch, pr store.PR, now time.Time) (bool, error) {
	from := deref(pr.ReviewedSHA)
	rec, ok := e.deltaRecord(ctx, pr.ID)
	if !ok || !rec.GitPending || from == "" || rec.From != from || rec.To != pr.HeadSHA || e.d.Merges == nil {
		return false, nil
	}
	if _, done := e.d.Merges.Merge(repo.FullName(), staging.MergeQuery{Reviewed: from, Base: rec.GitBase, Head: pr.HeadSHA}); !done {
		return false, nil
	}
	dc := e.checkDelta(ctx, repo, w, pr, from)
	if dc.trivial {
		return true, e.settleTrivial(ctx, repo, pr, from, dc)
	}
	if !dc.measured {
		return false, nil
	}
	e.recordDelta(ctx, pr.ID, from, pr.HeadSHA, dc, now)
	return false, e.queue(ctx, pr, w, []string{pr.State}, false, now, "git's answer on the base merge")
}

// tellBaseMerge records, once per outcome of pr's range from...to, which
// rule decided the base merge dc measured (pr.base_merge): git's merge, or
// the PR's own diff and why git could not answer (yet).
func (e *Engine) tellBaseMerge(ctx context.Context, repo store.Repo, pr store.PR, from, to string, g gitMerge, dc deltaCheck) {
	verb := "merges " + dc.base
	if dc.rebased {
		verb = "rebases onto " + dc.base
	}
	merge := fmt.Sprintf("git's merge of the reviewed %s and %s's %s", textx.ShortSHA(from), dc.base, textx.ShortSHA(g.base))
	data := map[string]any{"from": from, "to": to, "base": g.base}
	var msg string
	switch {
	case g.pending:
		data["rule"], data["why"] = "pending", g.why
		msg = fmt.Sprintf("the push to %s %s; %s, so the PR's own diff measures it meanwhile and the review does not stand on it (%s)",
			textx.ShortSHA(to), verb, g.why, deltaWords(dc))
	case !g.answered:
		data["rule"], data["why"] = "own_diff", g.why
		msg = fmt.Sprintf("the push to %s %s; git cannot tell what it changes beyond that (%s), so the PR's own diff decides, as before",
			textx.ShortSHA(to), verb, g.why)
	case g.same():
		data["rule"] = "git"
		msg = fmt.Sprintf("the push to %s %s and adds nothing: %s is the head's tree", textx.ShortSHA(to), verb, merge)
	case len(g.ans.Conflicts) > 0:
		data["rule"], data["conflicts"] = "git", len(g.ans.Conflicts)
		msg = fmt.Sprintf("the push to %s %s, and %s conflicts in %s: the resolution is code no review has seen (%s)",
			textx.ShortSHA(to), verb, merge, listedPaths(safePaths(g.ans.Conflicts)), deltaWords(dc))
	default:
		data["rule"] = "git"
		msg = fmt.Sprintf("the push to %s %s and changes %s beyond %s (%s)", textx.ShortSHA(to), verb,
			textx.Count(len(g.ans.Files), "file", "files"), merge, deltaWords(dc))
	}
	data["files"], data["lines"], data["trivial"] = len(g.ans.Files), dc.size.Lines, dc.trivial
	if e.merges.tell(fmt.Sprintf("%d:%s:%s", pr.ID, from, to), msg) {
		e.event(ctx, "info", prSubject(repo, pr.Number), "pr.base_merge", msg, data)
	}
}

// deltaWords says what a delta check decided, for the base merge's event:
// "comments only, the review stands" or "4 code lines".
func deltaWords(dc deltaCheck) string {
	if dc.trivial {
		return DeltaLabel(slices.DeleteFunc(slices.Clone(dc.classes), func(c string) bool { return c == DeltaBase })) + ", the review stands"
	}
	return textx.Count(dc.size.Lines, "code line", "code lines")
}

// safePaths are paths as events show them: one line each, redacted.
func safePaths(ps []string) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = oneLine(p, triageWhyRunes)
	}
	return out
}

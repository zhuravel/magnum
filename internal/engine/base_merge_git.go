package engine

// git's own merge decides whether a review stands after a base merge
// (DECISIONS "git's own merge decides whether a review stands after a base
// merge"): the comparison of the PR's own diff before and after a push
// (base_merge.go) cannot know where the PR's lines sit in a file. On
// talkable#12058 git placed an added blank line at the other end of the
// PR's block once master added lines next to it: the same change read as
// changed, and a full round re-reviewed it. For a push that merged the base
// branch in or was rebased (viaBase), the engine now asks git, in the
// repository's mirror (internal/staging's, BaseMerges), for the plain merge
// of the reviewed commit with the base commit the new head is built on
// (GitHub's merge base of the base branch and the head):
//
//   - clean, and the head's tree: the push added nothing, the class base;
//   - clean, another tree: the push's own change is the head against that
//     merge, a real patch, measured and classed as a plain push is
//     (trivial with base and the classes it needs when all are listed);
//   - conflicts: the author's resolution is code no review has seen, a
//     delta of the head against the merge with git's markers, never 0
//     lines and never trivial;
//   - no answer (no mirror, a fetch or git that fails, the time it may
//     take spent): the PR's own diff decides, as before.
//
// Each check is bounded by gitMergeTimeout and a tick's checks by
// gitMergeBudget; an answer is kept (the same three commits always merge
// the same way), a failure for the rest of its tick.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// BaseMerges answers a base merge's check in a repository's mirror:
// *staging.Client (MergeCheck).
type BaseMerges interface {
	MergeCheck(ctx context.Context, repo string, q staging.MergeQuery) (staging.MergeAnswer, error)
}

// The bounds of git's checks: one check, and every check of a tick (the
// poll's, a dispatch's, a round's end: whatever runs while it lasts).
const (
	gitMergeTimeout = time.Minute
	gitMergeBudget  = 2 * time.Minute
	// gitMergeKeep is how many answers the engine keeps; past it they are
	// all dropped (a check of the same commits asks git again).
	gitMergeKeep = 256
)

// gitMerge is git's answer to a base merge (mergeByGit), or why there is
// none.
type gitMerge struct {
	answered bool
	why      string // no answer: why git could not give one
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

// gitMergeKey names one check: the repository and the three commits.
type gitMergeKey struct{ repo, reviewed, base, head string }

// gitMerges keeps git's answers and a tick's failures and time
// (Engine.merges); Tick starts each tick's (reset). Rounds ask from their
// goroutines, hence the lock.
type gitMerges struct {
	mu      sync.Mutex
	answers map[gitMergeKey]staging.MergeAnswer
	failed  map[gitMergeKey]string
	spent   time.Duration
	told    map[string]string // the last pr.base_merge event of each PR's range
	// timeout and budget are gitMergeTimeout and gitMergeBudget (tests
	// shorten them).
	timeout, budget time.Duration
}

// reset starts a tick: its failures are asked again, and its time is new.
func (m *gitMerges) reset() {
	m.mu.Lock()
	m.failed, m.spent = nil, 0
	m.mu.Unlock()
}

// lookup is a kept answer of k or this tick's failure, and the time left
// for a check now (0: the tick's budget is spent).
func (m *gitMerges) lookup(k gitMergeKey) (ans staging.MergeAnswer, ok bool, why string, left time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.answers[k]; ok {
		return a, true, "", 0
	}
	if w, ok := m.failed[k]; ok {
		return staging.MergeAnswer{}, false, w, 0
	}
	return staging.MergeAnswer{}, false, "", min(m.timeout, max(m.budget-m.spent, 0))
}

// record keeps a check's outcome and the time it took.
func (m *gitMerges) record(k gitMergeKey, ans staging.MergeAnswer, why string, took time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.spent += took
	if why != "" {
		if m.failed == nil {
			m.failed = map[gitMergeKey]string{}
		}
		m.failed[k] = why
		return
	}
	if m.answers == nil || len(m.answers) >= gitMergeKeep {
		m.answers = map[gitMergeKey]staging.MergeAnswer{}
	}
	m.answers[k] = ans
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

// mergeByGit asks git (BaseMerges) for the merge of from, the reviewed
// commit, with base, the base commit to is built on, and compares it with
// to: an answer kept from before, this tick's failure, or a check bounded
// by gitMergeTimeout and what is left of the tick's gitMergeBudget.
func (e *Engine) mergeByGit(ctx context.Context, repo store.Repo, from, base, to string) gitMerge {
	g := gitMerge{base: base}
	switch {
	case e.d.Merges == nil:
		g.why = "no mirror is configured ([staging] mirror_dir)"
		return g
	case base == "":
		g.why = "GitHub did not say which base commit the head is built on"
		return g
	}
	k := gitMergeKey{repo.FullName(), from, base, to}
	ans, ok, why, left := e.merges.lookup(k)
	switch {
	case ok:
		g.answered, g.ans = true, ans
		return g
	case why != "":
		g.why = why
		return g
	case left <= 0:
		g.why = "this tick's time for git (" + humanDuration(e.merges.budget) + ") is spent"
		return g
	}
	cctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	start := time.Now()
	ans, err := e.d.Merges.MergeCheck(cctx, repo.FullName(), staging.MergeQuery{Reviewed: from, Base: base, Head: to})
	took := time.Since(start)
	switch {
	case err == nil:
		g.answered, g.ans = true, ans
	case ctx.Err() != nil:
		g.why = "the daemon is stopping"
		return g // nothing to keep
	case cctx.Err() != nil:
		g.why = "git did not answer within " + humanDuration(left)
	default:
		g.why = oneLine(err.Error(), triageWhyRunes)
	}
	e.merges.record(k, g.ans, g.why, took)
	return g
}

// withGit asks git about m's range from...to when it merged the base
// branch in or was rebased (viaBase), with the base commit GitHub said the
// head is built on: m's size and files are git's when it answers
// (rangeMeasure.size).
func (e *Engine) withGit(ctx context.Context, repo store.Repo, m *rangeMeasure, from, to string) {
	if !viaBase(m.push) {
		return
	}
	g := e.mergeByGit(ctx, repo, from, m.headBase, to)
	m.git = &g
}

// tellBaseMerge records, once per outcome of pr's range from...to, which
// rule decided the base merge dc measured (pr.base_merge): git's merge, or
// the PR's own diff and why git could not answer.
func (e *Engine) tellBaseMerge(ctx context.Context, repo store.Repo, pr store.PR, from, to string, g gitMerge, dc deltaCheck) {
	verb := "merges " + dc.base
	if dc.rebased {
		verb = "rebases onto " + dc.base
	}
	merge := fmt.Sprintf("git's merge of the reviewed %s and %s's %s", textx.ShortSHA(from), dc.base, textx.ShortSHA(g.base))
	data := map[string]any{"from": from, "to": to, "base": g.base}
	var msg string
	switch {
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

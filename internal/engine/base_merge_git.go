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
//   - conflicts, and the author's resolution keeps the PR's own change
//     line for line: the review stands as for the head's tree, the class
//     base (the operator's ruling of 2026-12-03, DECISIONS "A base merge
//     whose conflict resolution keeps the PR's own change keeps its
//     review"). Three conditions, all needed: the PR's own diff before the
//     push (base...reviewed) and after it (base...head), which the push's
//     measure has read already (ownDiffDelta), compared in full, has a
//     patch for every file and the same added and removed lines in every
//     file as multisets, a rename as its pair of paths (ownDiff.samePatch),
//     only hunk positions and context differing; the head differs from
//     git's merge only inside git's conflict regions (gitMerge.resolvedOnly,
//     inRegions: a PR line moved or two swapped, in another file or in a
//     conflicted one, which the own diff cannot see, is a change outside
//     them); and nothing that steers the review agents is in play, checked
//     as for a clean merge's change (ownPatchSteering: a resolved AGENTS.md
//     or .claude/ file, or one a link of the head leads to, is re-reviewed
//     for it). On the live case the author kept the PR's rewritten
//     comment and master's rewrite of the code under it, and the rule
//     before this one made it a delta check of 4 lines, the automatic
//     approval 45 minutes late;
//   - any other conflicts (a line added, dropped or reverted beyond the
//     reviewed patch, a file of it without a patch, a change outside the
//     conflict regions or one git could not read, or an own diff GitHub
//     sent only in part): the author's resolution is code no review has
//     seen, a delta of the head against the merge with git's markers,
//     never 0 lines and never trivial (of unknown size when git could not
//     read the head against the merge);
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
// the delta check's (confirmDeltaCheck). A round that reads the answer
// does not start while the check runs (gitWait, fix round 2); a delta
// check that meets one running all the same runs as a full round.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/pipeline"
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

// headMerges reports whether the head is the merge commit itself of from,
// the reviewed commit, and the base commit it is built on: its parents are
// those two, in either order, so the push brought no commit of the PR's
// own before or after the merge (the GO review of 009e2e51, P3-3). A rebase
// has no such commit, nor does a push of two merges.
func (g gitMerge) headMerges(from string) bool {
	p := g.ans.HeadParents
	return g.answered && len(p) == 2 && from != g.base && slices.Contains(p, from) && slices.Contains(p, g.base)
}

// resolvedOnly reports whether the head differs from git's merge only
// inside git's conflict regions: git read the change beyond the merge in
// full (no FilesErr), and each of its files is one git named conflicted,
// modified with no mode change, whose patch against the merge (its markers
// included) changes lines only inside the regions (inRegions). A change
// outside them, in another file or in a conflicted one, is the push's own
// beyond the resolution (a PR line moved, two swapped, an identical line
// removed in another place), which no comparison of the PR's own diff sees:
// it keeps a line's text, not where it sits (fix round 1, P2-2).
func (g gitMerge) resolvedOnly() bool {
	if g.ans.FilesErr != "" {
		return false
	}
	for _, f := range g.ans.Files {
		if !slices.Contains(g.ans.Conflicts, f.Path) || f.Status != "modified" || !inRegions(f.Patch) {
			return false
		}
	}
	return true
}

// inRegions reports whether patch, a conflicted file's change of the head
// against git's merge with its markers, changes lines only inside the
// merge's conflict regions: each removed line is a marker or lies between
// a region's opening marker and its closing one, and each added line is in
// a run of changed lines that begins inside a region or removes a marker
// (the resolution that takes the region's place). A patch with no line (a
// binary file) cannot say where its change sits, and is no. A marker the
// head keeps is the PR's own change, which the own diff's comparison sees.
func inRegions(patch string) bool {
	if patch == "" {
		return false
	}
	marker := func(l, m string) bool { return l == m || strings.HasPrefix(l, m+" ") }
	in, run, runIn := false, false, false
	for l := range strings.SplitSeq(patch, "\n") {
		switch {
		case strings.HasPrefix(l, "\\"): // "\ No newline at end of file" belongs to the run it ends
			continue
		case l == "" || (l[0] != '+' && l[0] != '-'):
			run = false
			continue
		case !run:
			run, runIn = true, in
		}
		switch body := l[1:]; {
		case l[0] == '+':
			if !runIn {
				return false
			}
		case marker(body, "<<<<<<<"):
			in, runIn = true, true
		case marker(body, ">>>>>>>"):
			if !in {
				return false
			}
			in, runIn = false, true
		case !in:
			return false
		}
	}
	return true
}

// size is the push's own change beyond git's merge for the re-review
// threshold, measured as a plain push is (MeasureDelta of the head against
// the merge); with conflicts, at least one line per conflicted path, so a
// resolution never counts 0 (a conflict in a documentation file counts no
// line of its own), and incomplete when git could not read the head
// against the merge (FilesErr): the resolution's lines are unknown, so the
// threshold cannot hold it back and no delta check reads it.
func (g gitMerge) size() DeltaSize {
	s := MeasureDelta(g.ans.Files)
	if n := len(g.ans.Conflicts); n > 0 {
		s.Lines = max(s.Lines, n)
		if g.ans.FilesErr != "" {
			s.Complete, s.Unread = false, max(s.Unread, n)
		}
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
	// waits are the since-review pairs ("<pr>:<base>:<head>") and the
	// rounds held at dispatch ("dispatch:<pr>:<from>:<to>", gitWait) whose
	// check had no final outcome at their last measure, with its query:
	// a poll or a dispatch asks the check (cheap) before it measures the
	// range again.
	waits map[string]staging.MergeQuery
	// cleared are the dispatch keys whose range needs no wait (no base
	// merge, or its check's outcome final): a later dispatch of the same
	// range (its round held by a slot, say) does not measure it again.
	cleared map[string]bool
	// only are the time rule's final answers (onlyMergesBase), per
	// "full_pass:<pr>:<from>:<to>": whether the push only merges the base
	// branch, kept once git's outcome for the range is final or the range
	// has no base merge, so a later dispatch of it does not measure it
	// again.
	only map[string]bool
}

// clear keeps (set) or reads whether a dispatch key needs no wait.
func (m *gitMerges) clear(key string, set bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if set {
		if m.cleared == nil || len(m.cleared) >= gitMergeKeep {
			m.cleared = map[string]bool{}
		}
		m.cleared[key] = true
	}
	return m.cleared[key]
}

// onlyMerges keeps (set) or reads the time rule's final answer for key;
// known is false when none is kept.
func (m *gitMerges) onlyMerges(key string, set *bool) (only, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if set != nil {
		if m.only == nil || len(m.only) >= gitMergeKeep {
			m.only = map[string]bool{}
		}
		m.only[key] = *set
	}
	only, known = m.only[key]
	return only, known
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
	switch {
	case e.d.Merges == nil:
		return gitMerge{base: base, why: "no mirror checks base merges in this run (a dry run or a replay)"}
	case base == "":
		return gitMerge{base: base, why: "GitHub did not say which base commit the head is built on"}
	}
	res, done := e.d.Merges.Merge(repo.FullName(), staging.MergeQuery{Reviewed: from, Base: base, Head: to})
	return gitOutcome(base, res, done)
}

// gitOutcome is the gitMerge of a check's outcome (BaseMerges.Merge's res
// and done) of a merge with base: pending while it is not final, else
// git's answer or why there is none.
func gitOutcome(base string, res staging.MergeResult, done bool) gitMerge {
	g := gitMerge{base: base}
	switch {
	case !done:
		g.pending, g.why = true, pendingWhy(res)
	case res.Err != nil:
		g.why = oneLine(res.Err.Error(), triageWhyRunes)
	default:
		g.answered, g.ans = true, res.Answer
	}
	return g
}

// pendingWhy says why a check with no final outcome (res) has no answer:
// it runs, or its last try could not run yet.
func pendingWhy(res staging.MergeResult) string {
	why := "git's answer is not in yet"
	if res.Err != nil {
		why += " (its last try: " + oneLine(res.Err.Error(), triageWhyRunes) + ")"
	}
	return why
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
	e.tellFixLeft(ctx, repo, pr, from, dc) // delta_open.go
	why := "git's answer on the base merge"
	if more := dc.fixLeftWords(); more != "" {
		why += "; " + more
	}
	return false, e.queue(ctx, pr, w, []string{pr.State}, false, now, why)
}

// gitWait holds, at dispatch, a re-review that reads git's answer on a base
// merge while git's check of it has no final outcome (fix round 2, the
// operator's session's ruling: the strict side until git answers, at
// dispatch too): a delta check, whose size and files are git's
// (confirmDeltaCheck), and the dispatch's look at a small delta
// (settleSmallDelta), which git's answer may settle. A restart, the
// staging client's cap of kept outcomes, or a check that never answered
// leaves no answer at hand, and the round would run on the PR's own diff (a
// delta check of the files whose own change differs, a resolution left
// out). The round does not start: the PR stays queued, other PRs dispatch,
// and a later tick starts it once the check's outcome is final, git's
// answer or a final failure, after which the PR's own diff decides (rule
// 5). The queue of the repository's checks (one at a time; a wait behind
// another check is no try), then the check's own deadline and tries bound
// the wait; without a client of base merges' checks (a dry run, a replay)
// nothing waits. The range is
// measured as the round measures it (measureRange, the tick's comparisons,
// withGit); while it waits, each tick asks the check alone (no GitHub
// call), and a range that needs no wait (no base merge, or its outcome
// final) is not measured again at a later dispatch. The log says so once,
// and the PR's wait (the gate) each tick. Only a re-review waits: a
// continued judge turn (kindContinue) reads no measure of the push, so it
// goes on at once and spends no comparison (the GO review of ad9f8198,
// P3-4). A check whose outcome turned final since the tick's poll first
// settles a push measured while it ran (gitAnswered). It reports whether
// the round does not start this tick, and the gate that says why.
func (e *Engine) gitWait(ctx context.Context, job *roundJob) (gate, bool) {
	pr := job.pr
	from := deref(pr.ReviewedSHA)
	if e.d.Merges == nil || job.kind != pipeline.KindRereview || job.postMerge || from == "" || from == pr.HeadSHA ||
		!job.deltaCheck && !e.looksAtSmallDelta(job) {
		return gate{}, false
	}
	key := fmt.Sprintf("dispatch:%d:%s:%s", pr.ID, from, pr.HeadSHA)
	if e.merges.clear(key, false) {
		return gate{}, false
	}
	if q, ok := e.merges.wait(key, nil); ok {
		res, done := e.d.Merges.Merge(job.repo.FullName(), q)
		if done {
			e.merges.clear(key, true)
			return gate{}, e.gitAnswered(ctx, job)
		}
		e.merges.wait(key, &q)
		return gitWaitGate(pendingWhy(res)), true
	}
	gh := e.gh(job.watch.PollIdentity)
	if gh == nil {
		return gate{}, false
	}
	m, err := e.measureRange(github.WithOp(ctx, opPushDelta), gh, job.repo, job.diffBase(), from, pr.HeadSHA)
	if err != nil {
		return gate{}, false // the round's own measure decides (confirmDeltaCheck)
	}
	e.withGit(job.repo, &m, from, pr.HeadSHA)
	if m.git == nil || !m.git.pending {
		e.merges.clear(key, true)
		return gate{}, e.gitAnswered(ctx, job)
	}
	e.merges.wait(key, &staging.MergeQuery{Reviewed: from, Base: m.git.base, Head: pr.HeadSHA})
	e.log.Info("dispatch: the re-review waits for git's check of the base merge", "pr", pr.ID,
		"from", textx.ShortSHA(from), "to", textx.ShortSHA(pr.HeadSHA), "why", m.git.why)
	return gitWaitGate(m.git.why), true
}

// gitAnswered settles, at dispatch, job's push when its delta was recorded
// while git's check of the base merge ran (DeltaRecord.GitPending) and that
// check's outcome turned final between the tick's poll, which would have
// settled it (settleGitAnswer), and its dispatch: the round was planned on
// the record's size, the PR's own diff, and would run on a push git calls
// trivial (a full round, the delta check dropped at 0 lines: the GO review
// of ad9f8198, P3-1). It reports whether the round does not start this
// tick: the push settled, or its delta recorded at git's size and the
// re-review timed again with it, which the next dispatch plans the round
// by. A record of another range, and a measure that failed (the record
// still pending), let the round start: its own measure reads git's final
// outcome (confirmDeltaCheck).
func (e *Engine) gitAnswered(ctx context.Context, job *roundJob) bool {
	pr := job.pr
	if pr.State != store.PRRereviewPending || pr.Forced {
		return false
	}
	pending := func() bool {
		rec, ok := e.deltaRecord(ctx, pr.ID)
		return ok && rec.GitPending && rec.From == deref(pr.ReviewedSHA) && rec.To == pr.HeadSHA
	}
	if !pending() {
		return false
	}
	settled, err := e.settleGitAnswer(ctx, job.repo, job.watch, pr, e.now())
	if err != nil {
		e.warnUnlessStopped(ctx, err, "dispatch: git's answer on the base merge", "pr", pr.ID)
		return true // the next tick's poll tries again
	}
	return settled || !pending()
}

// gitWaitGate is gitWait's gate: why the check has no answer yet
// (pendingWhy).
func gitWaitGate(why string) gate {
	return otherGate("waits for git's check of the base merge: " + why)
}

// tellBaseMerge records, once per outcome of pr's range from...to, which
// rule decided the base merge dc measured (pr.base_merge): git's merge
// (own_patch when it conflicts and the resolution keeps the PR's own change
// line for line: dc.ownPatch), or the PR's own diff and why git could not
// answer (yet). steering names what steers the review agents in a clean
// merge's change or a kept own patch's resolution, which the event names
// in place of the change's code lines.
func (e *Engine) tellBaseMerge(ctx context.Context, repo store.Repo, pr store.PR, from, to string, g gitMerge, dc deltaCheck, steering string) {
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
	case dc.ownPatch:
		data["rule"], data["conflicts"] = "own_patch", len(g.ans.Conflicts)
		verdict := "the review stands"
		switch {
		case dc.trivial:
		case steering != "":
			data["steering"] = oneLine(steering, triageWhyRunes)
			verdict = fmt.Sprintf("re-reviewed for what steers the review agents: %s (%s)", oneLine(steering, triageWhyRunes), deltaWords(dc))
		default:
			verdict = "the watch re-reviews base merges all the same (skip_trivial_deltas leaves out base)"
		}
		msg = fmt.Sprintf("the push to %s %s; %s conflicts in %s, and the resolution keeps the PR's own change line for line: %s",
			textx.ShortSHA(to), verb, merge, listedPaths(safePaths(g.ans.Conflicts)), verdict)
	case len(g.ans.Conflicts) > 0:
		data["rule"], data["conflicts"] = "git", len(g.ans.Conflicts)
		words := deltaWords(dc)
		if g.ans.FilesErr != "" {
			data["files_error"] = g.ans.FilesErr
			words = fmt.Sprintf("its size unknown: %s", oneLine(g.ans.FilesErr, triageWhyRunes))
		}
		msg = fmt.Sprintf("the push to %s %s, and %s conflicts in %s: the resolution is code no review has seen (%s)",
			textx.ShortSHA(to), verb, merge, listedPaths(safePaths(g.ans.Conflicts)), words)
	default:
		data["rule"] = "git"
		words := deltaWords(dc)
		if steering != "" && !dc.trivial {
			data["steering"] = oneLine(steering, triageWhyRunes)
			words = "re-reviewed for what steers the review agents: " + oneLine(steering, triageWhyRunes)
			if dc.size.Lines > 0 {
				words += ", and " + deltaWords(dc)
			}
		}
		msg = fmt.Sprintf("the push to %s %s and changes %s beyond %s (%s)", textx.ShortSHA(to), verb,
			textx.Count(len(g.ans.Files), "file", "files"), merge, words)
	}
	data["files"], data["lines"], data["trivial"] = len(g.ans.Files), dc.size.Lines, dc.trivial
	if e.merges.tell(fmt.Sprintf("%d:%s:%s", pr.ID, from, to), msg) {
		e.event(ctx, "info", prSubject(repo, pr.Number), "pr.base_merge", msg, data)
	}
}

// deltaWords says what a delta check decided, for the base merge's event:
// "comments only, the review stands", "docs only, but the review it would
// carry left 1 finding to fix before merge: re-review" (delta_open.go) or
// "4 code lines".
func deltaWords(dc deltaCheck) string {
	beyond := func(classes []string) string {
		return DeltaLabel(slices.DeleteFunc(slices.Clone(classes), func(c string) bool { return c == DeltaBase }))
	}
	switch {
	case dc.trivial:
		return beyond(dc.classes) + ", the review stands"
	case dc.fixLeft != nil:
		return fmt.Sprintf("%s, but the review it would carry %s: re-review", beyond(dc.fixLeft.classes), leftWords(dc.fixLeft.findings))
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

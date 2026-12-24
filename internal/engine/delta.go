package engine

// Pushes that need no re-review (trivial.go classifies them): on one PR a
// push that only changed YAML comment lines cost a 16-minute re-review by
// three agents, whose judge itself wrote that the commit changes only
// comments. Before a re-review is queued, and before a review whose head
// moved during its round asks for one, the poller compares the reviewed
// commit with the new head; a trivial delta moves reviewed_sha to the head,
// carrying the last verdict, and queues nothing. A push of comments,
// whitespace or docs is trivial only while the review it would carry leaves
// nothing to fix before merge (delta_open.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// KVPRTrivial holds the last push magnum skipped as trivial for a PR
// (TrivialSkip as JSON), for the PR card; a review posted afterwards
// deletes it.
func KVPRTrivial(prID int64) string { return fmt.Sprintf("pr.%d.trivial", prID) }

// TrivialSkip is a push magnum did not re-review (KVPRTrivial).
type TrivialSkip struct {
	From    string    `json:"from"`    // the reviewed commit
	To      string    `json:"to"`      // the head the review now stands for
	Classes []string  `json:"classes"` // DeltaClasses the push used
	Files   int       `json:"files"`
	At      time.Time `json:"at"`
}

// ParseTrivialSkip reads a KVPRTrivial value; ok is false for "" or a
// value it cannot read.
func ParseTrivialSkip(s string) (TrivialSkip, bool) {
	var t TrivialSkip
	if s == "" || json.Unmarshal([]byte(s), &t) != nil || t.To == "" {
		return TrivialSkip{}, false
	}
	return t, true
}

// Note is the PR card's line for the skip, e.g. "comment-only push skipped
// (a7b3f8c → 602da9d)".
func (t TrivialSkip) Note() string {
	what := "trivial"
	switch {
	case len(t.Classes) == 1 && t.Classes[0] == DeltaComments:
		what = "comment-only"
	case len(t.Classes) == 1 && t.Classes[0] == DeltaWhitespace:
		what = "whitespace-only"
	case len(t.Classes) == 1 && t.Classes[0] == DeltaDocs:
		what = "docs-only"
	case len(t.Classes) == 1 && t.Classes[0] == DeltaBase:
		what = "base-merge"
	case len(t.Classes) == 1 && t.Classes[0] == DeltaEmpty:
		what = "empty-commit"
	}
	return fmt.Sprintf("%s push skipped (%s → %s)", what, textx.ShortSHA(t.From), textx.ShortSHA(t.To))
}

// KVPRDelta holds the size of a PR's unreviewed delta (DeltaRecord as
// JSON), which the re-review threshold reads ([daemon] rereview_min_lines).
func KVPRDelta(prID int64) string { return fmt.Sprintf("pr.%d.delta", prID) }

// DeltaRecord is the measured delta of a PR from its reviewed commit to a
// head (KVPRDelta). It describes the PR only while From is its reviewed_sha
// and To its head.
type DeltaRecord struct {
	// Version is deltaRecordVersion for a delta measured with the PR's own
	// diff in view (base_merge.go); 0 is a record from before.
	Version int    `json:"version,omitempty"`
	From    string `json:"from"`
	To      string `json:"to"`
	DeltaSize
	// Since is the first push the review does not cover: kept while From
	// stays the reviewed commit.
	Since time.Time `json:"since"`
	// GitPending: the range merged the base branch in (or was rebased) and
	// git's check of it, with GitBase as the base commit the head is built
	// on, had no final outcome when it was measured (base_merge_git.go): a
	// later tick measures it again once the outcome is in
	// (settleGitAnswer).
	GitPending bool   `json:"git_pending,omitempty"`
	GitBase    string `json:"git_base,omitempty"`
	// LeftToFix: the push is trivial by its classes and changes the PR's
	// own files (comments, whitespace, docs), but the review it would
	// carry leaves findings to fix before merge, so it is re-reviewed
	// (delta_open.go): the re-review threshold never holds it (deltaFacts),
	// as it has no code line by nature.
	LeftToFix bool `json:"left_to_fix,omitempty"`
}

// deltaCheck is one comparison of the reviewed commit with a newer head:
// whether skip_trivial_deltas lets the review stand for it (trivial, with
// the classes it used and its file count) and its size for the re-review
// threshold. measured is false when nothing was compared.
type deltaCheck struct {
	measured bool
	trivial  bool
	classes  []string
	files    int
	size     DeltaSize
	// commits is the push's commit count (GitHub's total_commits); base
	// and rebased name, for the class DeltaBase and the base merge's event
	// (baseMergeDelta), the branch the push merged (or, rebased, the one
	// GitHub says it diverged onto).
	commits int
	base    string
	rebased bool
	// gitPending and gitBase are DeltaRecord's: git's check of a base
	// merge had no final outcome yet.
	gitPending bool
	gitBase    string
	// ownPatch: git's merge of a base merge conflicts, and the author's
	// resolution keeps the PR's own change line for line (baseMergeDelta),
	// which the pr.base_merge event names as its rule.
	ownPatch bool
	// fixLeft is set when the push is trivial by its classes but the
	// review it would carry leaves something to fix before merge
	// (weighStanding): then trivial is false.
	fixLeft *standingLeft
}

// change says what a trivial push did, for events: "changes comments only
// (1 file)", "only merges master (13 commits, the PR's own changes
// unchanged)", "changes no file (1 commit)".
func (dc deltaCheck) change() string {
	if slices.Contains(dc.classes, DeltaEmpty) {
		return fmt.Sprintf("changes no file (%d %s)", dc.commits, textx.Plural(dc.commits, "commit", "commits"))
	}
	if slices.Contains(dc.classes, DeltaBase) {
		verb := "merges " + dc.base
		if dc.rebased {
			verb = "rebases onto " + dc.base
		}
		if len(dc.classes) > 1 {
			// git's merge and, beyond it, a change the push may skip.
			rest := slices.DeleteFunc(slices.Clone(dc.classes), func(c string) bool { return c == DeltaBase })
			return fmt.Sprintf("%s and changes %s beyond that (%d %s, %d %s)", verb, DeltaLabel(rest),
				dc.commits, textx.Plural(dc.commits, "commit", "commits"), dc.files, textx.Plural(dc.files, "file", "files"))
		}
		return fmt.Sprintf("only %s (%d %s, the PR's own changes unchanged)", verb, dc.commits, textx.Plural(dc.commits, "commit", "commits"))
	}
	return fmt.Sprintf("changes %s (%d %s)", DeltaLabel(dc.classes), dc.files, textx.Plural(dc.files, "file", "files"))
}

// checkDelta measures from...pr's head as the watch's poll identity, when
// the watch skips trivial deltas or has a re-review threshold, with the
// measure triage and the rerun share (measureRange): one GitHub call, and
// when the push has a merge commit or diverged from the reviewed commit (a
// rebase, a force push) two more that compare the PR's own diff against
// pr's base before and after it. A file that steers the review agents
// (agentConfigPath: an AGENTS.md or CLAUDE.md at any depth, .claude/,
// .codex/, .mcp.json) is never trivial, though it is Markdown: settled as
// reviewed the push would get no round, and the gates of a standing
// approval run only on a head magnum reviews (standingGateRefusal); the log
// says so. Nor is a file a link of the reviewed commit's tree that steers
// them leads to, or one on the way there (linkedSteering), and a push whose
// reviewed commit's links magnum cannot read is not trivial either. A push trivial by
// its own files stands as it is; otherwise such a push is measured by git's
// merge of from with the base commit the head is built on, in the
// repository's mirror, or by the PR's own diff when git cannot answer
// (baseMergeDelta).
// A push of commits that change no file (emptyPush) is the class DeltaEmpty
// when the watch allows it, ahead of the own-diff comparison.
// A push trivial by classes that change the PR's own files (comments,
// whitespace, docs) is a delta after all when the review it would carry
// leaves something to fix before merge (weighStanding, delta_open.go).
// A failure of the first call measures nothing, and nor does a head GitHub
// finds behind the reviewed commit (a force push back to an ancestor: no
// commit and no file to measure, while the review discusses code the push
// dropped): the PR gets its re-review.
func (e *Engine) checkDelta(ctx context.Context, repo store.Repo, w config.Watch, pr store.PR, from string) deltaCheck {
	ctx = github.WithOp(ctx, opPushDelta) // github_cost.go
	base, to := prBase(repo, pr), pr.HeadSHA
	allowed := e.cfg.TrivialDeltas(&w)
	if len(allowed) == 0 && e.cfg.ThrottleFor(&w).RereviewMinLines <= 0 {
		return deltaCheck{}
	}
	if from == "" || to == "" || from == to {
		return deltaCheck{}
	}
	gh := e.gh(w.PollIdentity)
	if gh == nil {
		return deltaCheck{}
	}
	m, err := e.measureRange(ctx, gh, repo, base, from, to)
	if err != nil {
		e.log.Info("delta: compare failed; the push is re-reviewed", "repo", repo.FullName(), "from", textx.ShortSHA(from), "to", textx.ShortSHA(to), "err", err)
		return deltaCheck{}
	}
	pc := m.push
	if pc.Status == "behind" || pc.Commits == 0 {
		e.log.Info("delta: the head is behind the reviewed commit; the push is re-reviewed", "repo", repo.FullName(),
			"from", textx.ShortSHA(from), "to", textx.ShortSHA(to), "status", pc.Status)
		return deltaCheck{}
	}
	kinds := e.projectKinds()
	var steering string // the first file of the push that steers the review agents, as agentConfigPath names it
	steers := func(p string) bool {
		name, hit := agentConfigPath(kinds, p)
		if hit && steering == "" {
			steering = name
		}
		return hit
	}
	dc := deltaCheck{measured: true, files: len(pc.Files), commits: pc.Commits}
	dc.size, dc.classes, dc.trivial = assessDelta(pc.Files, allowed, steers)
	if dc.trivial {
		switch label, err := e.linkedSteering(ctx, pr, from, pc.Files); {
		case err != nil:
			dc.trivial, dc.classes = false, nil
			e.log.Info("delta: cannot read where the links of the reviewed commit lead; the push is re-reviewed", "repo", repo.FullName(),
				"from", textx.ShortSHA(from), "to", textx.ShortSHA(to))
		case label != "":
			dc.trivial, dc.classes, steering = false, nil, label
		}
	}
	if emptyPush(pc) && slices.Contains(allowed, DeltaEmpty) {
		// No file listed, so none that steers the agents either.
		dc.trivial, dc.classes = true, []string{DeltaEmpty}
	}
	if !dc.trivial && viaBase(pc) && base != "" {
		if label := e.baseMergeDelta(ctx, repo, pr, from, &m, allowed, steers, steering, &dc); label != "" {
			steering = label
		}
	}
	e.weighStanding(ctx, repo, pr, from, &dc) // delta_open.go
	if !dc.trivial && steering != "" {
		e.log.Info("delta: the push changes the review agents' instructions; the push is re-reviewed", "repo", repo.FullName(),
			"from", textx.ShortSHA(from), "to", textx.ShortSHA(to), "path", steering)
	}
	return dc
}

// baseMergeDelta measures a push from the reviewed commit from to pr's
// head that merged pr's base branch in or was rebased onto it (m, viaBase),
// and is not trivial by its own files, with git's merge of from and the
// base commit the head is built on (withGit, base_merge_git.go):
//
//   - the head's tree: the class DeltaBase when allowed lists it, else
//     from...to's size, as when the PR's own diff is unchanged;
//   - another tree, merged cleanly: the head against the merge, measured
//     and classed as a plain push (assessDelta with steers); trivial with
//     DeltaBase and those classes when allowed lists them all and nothing
//     that steers the review agents is in play (gitSteering, whose label it
//     returns), else a delta of that size;
//   - conflicts, and the author's resolution keeps the PR's own change line
//     for line (its own diff before and after the push compared in full,
//     every file with a patch and the same added and removed lines:
//     ownDiff.samePatch) and changes nothing outside git's conflict regions
//     (gitMerge.resolvedOnly): as the head's tree, the class DeltaBase when
//     allowed lists it and nothing that steers the review agents is in play
//     (ownPatchSteering, whose label it returns; with one, a delta of git's
//     size);
//   - any other conflicts: a delta of the head against the merge
//     (gitMerge.size), never trivial.
//
// While git's check runs (pending), the PR's own diff measures the push,
// but never settles it: an unchanged own diff is a delta of 0 lines, not
// DeltaBase, and the record says so (GitPending) for a later tick. When git
// cannot answer for good, the PR's own diff decides as before: unchanged
// is DeltaBase when allowed, a change gives its size, and an incomplete
// comparison keeps from...to's. Either way the pr.base_merge event says
// which rule decided (tellBaseMerge). rangeSteering is the first file of
// from...to that steers the review agents (checkDelta's), "" for none.
func (e *Engine) baseMergeDelta(ctx context.Context, repo store.Repo, pr store.PR, from string, m *rangeMeasure, allowed []string,
	steers func(string) bool, rangeSteering string, dc *deltaCheck) (steering string) {
	dc.base, dc.rebased = prBase(repo, pr), m.push.Status == "diverged"
	baseAllowed := slices.Contains(allowed, DeltaBase)
	e.withGit(repo, m, from, pr.HeadSHA)
	g := *m.git
	switch {
	case g.pending:
		dc.gitPending, dc.gitBase = true, g.base
		if m.ownOK {
			dc.size = m.own.size
		}
	case !g.answered:
		switch {
		case !m.ownOK:
		case len(m.own.changed) > 0:
			dc.size = m.own.size
		case baseAllowed:
			dc.trivial, dc.classes = true, []string{DeltaBase}
		}
	case g.same():
		if baseAllowed {
			dc.trivial, dc.classes = true, []string{DeltaBase}
		}
	case len(g.ans.Conflicts) > 0 && m.ownOK && m.own.samePatch && g.resolvedOnly():
		// The operator's ruling of 2026-12-03: a resolution that keeps the
		// PR's own change line for line, and changes nothing outside git's
		// conflict regions, keeps its review as a clean merge does, unless
		// something that steers the review agents is in play. Its class is
		// base alone, so weighStanding passes it by whatever the review
		// leaves to fix.
		dc.ownPatch = true
		if !baseAllowed {
			break
		}
		if steering = e.ownPatchSteering(ctx, repo, pr, from, g, steers, rangeSteering); steering != "" {
			dc.size = g.size()
			break
		}
		dc.trivial, dc.classes = true, []string{DeltaBase}
	case len(g.ans.Conflicts) > 0:
		dc.size = g.size()
	default:
		kinds := e.projectKinds()
		size, classes, trivial := assessDelta(g.ans.Files, allowed, func(p string) bool {
			hit := steers(p)
			if hit && steering == "" {
				steering, _ = agentConfigPath(kinds, p)
			}
			return hit
		})
		dc.size = size
		if !trivial || !baseAllowed {
			break
		}
		if steering = e.gitSteering(ctx, repo, pr, from, g, rangeSteering); steering == "" {
			dc.trivial, dc.classes, dc.files = true, slices.Sorted(slices.Values(append(classes, DeltaBase))), len(g.ans.Files)
		}
	}
	e.weighStanding(ctx, repo, pr, from, dc) // delta_open.go: before the event says whether the review stands
	e.tellBaseMerge(ctx, repo, pr, from, pr.HeadSHA, g, *dc, steering)
	return steering
}

// ownPatchSteering names, for a base merge whose conflict resolution keeps
// the PR's own change line for line (baseMergeDelta), what steers the
// review agents in play, "" for nothing: a file the resolution changes
// that steers them (steers: an AGENTS.md, a .claude/ path, as
// agentConfigPath names it, one GitHub's listing of the push left out
// too), else what gitSteering names for a clean merge whose change beyond
// git's merge would be trivial (the push's range, the reviewed commit's
// and the head's links, a reading that fails).
func (e *Engine) ownPatchSteering(ctx context.Context, repo store.Repo, pr store.PR, from string, g gitMerge,
	steers func(string) bool, rangeSteering string) string {
	for _, f := range g.ans.Files {
		if steers(f.Path) {
			name, _ := agentConfigPath(e.projectKinds(), f.Path)
			return name
		}
	}
	return e.gitSteering(ctx, repo, pr, from, g, rangeSteering)
}

// gitSteering names, for a base merge whose change beyond git's merge
// (g's files) would be trivial, what steers the review agents in it, ""
// for nothing: a file of the push's range from...to that steers them
// (rangeSteering: a link or an instruction file the merge brings in), a
// file of the change that a link or import of the reviewed commit's tree
// leads to (linkedSteering) or of the head's tree (g's Steering, read in
// the mirror where git's merge is). A reading that fails is one too
// ("unread links"), and the push is re-reviewed.
func (e *Engine) gitSteering(ctx context.Context, repo store.Repo, pr store.PR, from string, g gitMerge, rangeSteering string) string {
	if rangeSteering != "" {
		return rangeSteering
	}
	unread := func(whose, why string) string {
		e.log.Info("delta: cannot read where the links of the "+whose+" lead; the push is re-reviewed", "repo", repo.FullName(),
			"from", textx.ShortSHA(from), "to", textx.ShortSHA(pr.HeadSHA), "why", why)
		return "unread links of the " + whose
	}
	switch label, err := e.linkedSteering(ctx, pr, from, g.ans.Files); {
	case err != nil:
		return unread("reviewed commit", err.Error())
	case label != "":
		return label
	}
	if g.ans.SteeringErr != "" {
		return unread("head", g.ans.SteeringErr)
	}
	return targetsReach(g.ans.Steering, g.ans.Files)
}

// linkedSteering names, by its link's label, a file of the push (files: a
// path, or the path a rename left) that a link of from's tree that steers
// the review agents leads to or through (configLinks of the reviewed
// commit: .claude/skills -> ../.agents/skills makes
// .agents/skills/x/SKILL.md one), or that lies on the way to such a target
// (a push can turn notes.md of CLAUDE.md -> notes.md/guide.md into a link
// that leads anywhere); "" for none, and an error when the links cannot be
// read. pr names the PR and its clone.
func (e *Engine) linkedSteering(ctx context.Context, pr store.PR, from string, files []github.FileDelta) (string, error) {
	at := pr
	at.HeadSHA = from
	targets, err := e.configLinks(ctx, at)
	if err != nil {
		return "", err
	}
	return targetsReach(targets, files), nil
}

// targetsReach names, by its label, the first of targets (configLinks')
// that a file of files (its path, or the one a rename left) lies at, under
// or on the way to; "" for none.
func targetsReach(targets map[string]string, files []github.FileDelta) string {
	for _, t := range slices.Sorted(maps.Keys(targets)) {
		for _, f := range files {
			for _, p := range []string{f.Path, f.PreviousPath} {
				if p != "" && (agents.UnderTarget(p, t) || agents.UnderTarget(t, p)) {
					return targets[t]
				}
			}
		}
	}
	return ""
}

// emptyPush reports whether GitHub's comparison of the reviewed commit with
// a head says the head has the reviewed commit's tree: the head is ahead of
// the reviewed commit (so the merge base is the reviewed commit and the
// comparison lists exactly what changed since), has at least one commit
// since, and no file changed. A diverged range lists the merge base's
// changes and a behind one nothing it can measure, so neither counts.
func emptyPush(pc github.PushComparison) bool {
	return pc.Status == "ahead" && pc.Commits > 0 && len(pc.Files) == 0
}

// recordDelta keeps a measured delta from...to for the re-review threshold
// (KVPRDelta). pushedAt is the push that brought it when the reviewed
// commit had no measured delta yet; a record for the same reviewed commit
// keeps its Since.
func (e *Engine) recordDelta(ctx context.Context, prID int64, from, to string, dc deltaCheck, pushedAt time.Time) {
	if !dc.measured {
		return
	}
	rec := DeltaRecord{Version: deltaRecordVersion, From: from, To: to, DeltaSize: dc.size, Since: pushedAt.UTC(),
		GitPending: dc.gitPending, GitBase: dc.gitBase, LeftToFix: dc.fixLeft != nil}
	if prev, ok := e.deltaRecord(ctx, prID); ok && prev.From == from && !prev.Since.IsZero() {
		rec.Since = prev.Since
	}
	if b, err := json.Marshal(rec); err == nil {
		e.setKV(ctx, KVPRDelta(prID), string(b))
	}
}

// deltaRecord reads KVPRDelta.
func (e *Engine) deltaRecord(ctx context.Context, prID int64) (DeltaRecord, bool) {
	v, ok := e.getKV(ctx, KVPRDelta(prID))
	if !ok || v == "" {
		return DeltaRecord{}, false
	}
	var rec DeltaRecord
	if json.Unmarshal([]byte(v), &rec) != nil || rec.From == "" {
		return DeltaRecord{}, false
	}
	return rec, true
}

// deltaFacts fills f's delta from KVPRDelta when it measured f's reviewed
// commit against the PR's head, unless the push has a finding left to fix
// (LeftToFix): the threshold then knows no delta, and holds nothing.
func (e *Engine) deltaFacts(ctx context.Context, pr store.PR, f *eligibility.PRFacts) {
	if f.ReviewedSHA == "" {
		return
	}
	rec, ok := e.deltaRecord(ctx, pr.ID)
	if !ok || rec.From != f.ReviewedSHA || rec.To != pr.HeadSHA || rec.LeftToFix {
		return
	}
	f.DeltaKnown, f.DeltaReadable = rec.Complete, rec.Readable()
	f.DeltaLines, f.DeltaAddedFiles, f.DeltaSince = rec.Lines, rec.AddedFiles, rec.Since
}

// settlePush handles a push to a reviewed PR before a re-review is queued:
// a trivial one (checkDelta) settles the PR, reviewed at the new head with
// the last verdict, nothing queued and no approval dismissed (the approval
// still describes the code); any other measured delta is kept for the
// re-review threshold. It reports whether it settled the PR and, for a
// push trivial by its classes that the review it would carry leaves
// something to fix in (weighStanding), why it is re-reviewed, for the
// queue, after pr.trivial_delta_rereview.
func (e *Engine) settlePush(ctx context.Context, repo store.Repo, w config.Watch, pr store.PR) (settled bool, why string, err error) {
	from := deref(pr.ReviewedSHA)
	if from == "" || from == pr.HeadSHA {
		return false, "", nil
	}
	dc := e.checkDelta(ctx, repo, w, pr, from)
	if !dc.trivial {
		return false, e.keepDelta(ctx, repo, pr, from, dc), nil
	}
	return true, "", e.settleTrivial(ctx, repo, pr, from, dc)
}

// keepDelta records dc, pr's push since from that is not trivial, for the
// re-review threshold, and returns why it is re-reviewed when the review
// leaves something to fix (settlePush).
func (e *Engine) keepDelta(ctx context.Context, repo store.Repo, pr store.PR, from string, dc deltaCheck) string {
	e.recordDelta(ctx, pr.ID, from, pr.HeadSHA, dc, e.now())
	e.tellFixLeft(ctx, repo, pr, from, dc)
	return dc.fixLeftWords()
}

// measureMissedPush measures the push of a draft that magnum follows and
// that was left out until now (nowEligible) as settlePush measures a live
// one, but never settles it: what happened meanwhile (an approval of the
// App's dismissed, a review request declined) would never be served. A delta
// that is not trivial is kept for the threshold (keepDelta, whose words it
// returns). A trivial one, one git's check of its base merge may still call
// trivial, and one nothing measured leave no record, not even one from
// before the PR was left out: without it the threshold holds nothing
// (deltaFacts), so the round is no delta check and dispatch takes no second
// look (settleSmallDelta), and git's answer settles nothing
// (settleGitAnswer). The head counts as looked at, so that dispatch does not
// settle a kept delta in this run either. That mark does not outlive a
// daemon restart: dispatch may then settle a kept small delta that the new
// build or configuration calls trivial.
func (e *Engine) measureMissedPush(ctx context.Context, repo store.Repo, w config.Watch, pr store.PR) string {
	from := deref(pr.ReviewedSHA)
	dc := e.checkDelta(ctx, repo, w, pr, from)
	if !dc.measured || dc.trivial || dc.gitPending {
		e.delKV(ctx, KVPRDelta(pr.ID))
		return ""
	}
	e.deltaLooked[pr.ID] = pr.HeadSHA
	return e.keepDelta(ctx, repo, pr, from, dc)
}

// settleTrivial settles pr, whose head is a trivial push (dc) since its
// reviewed commit from: reviewed at the head with the last verdict, nothing
// queued, with the pr.trivial_delta event and the note for the card, and
// the head fetched into the PR's clone (fetchTrivialHead).
func (e *Engine) settleTrivial(ctx context.Context, repo store.Repo, pr store.PR, from string, dc deltaCheck) error {
	err := e.st.TransitionPR(ctx, pr.ID, []string{pr.State}, store.PRReviewed, func(u *store.PRUpdate) {
		u.Where("head_sha", pr.HeadSHA)
		u.Where("reviewed_sha", from)
		u.Set("reviewed_sha", pr.HeadSHA)
		u.Set("skip_reason", nil)
		u.Set("next_eligible_at", nil)
		u.Set("pending_since", nil)
		u.Set("attempts", 0)
		u.Set("next_attempt_at", nil)
		u.Set("last_error", nil)
	})
	if err != nil {
		return err
	}
	e.recordTrivial(ctx, repo, pr, TrivialSkip{From: from, To: pr.HeadSHA, Classes: dc.classes, Files: dc.files, At: e.now()},
		fmt.Sprintf("%s → reviewed: the push to %s %s since the review of %s; no re-review, the review stands",
			pr.State, textx.ShortSHA(pr.HeadSHA), dc.change(), textx.ShortSHA(from)))
	e.fetchTrivialHead(ctx, pr)
	return nil
}

// trivialFetch bounds fetchTrivialHead's fetch, which runs in the tick: a
// slow remote must not stall the poll and the dispatch.
const trivialFetch = 30 * time.Second

// fetchTrivialHead brings pr's head, a trivial push settleTrivial just took
// as reviewed, into the clone the gates read its tree in (headClone), as a
// round's checkout fetches a head (Git.FetchPR: refs/pull/N/head), and
// counts it fetched (headFetched). Only a round's checkout fetched a head
// before, and none follows a settled push: from 2026-11-10 every tick read
// the tree of such a head from a clone that lacked it ("not a tree
// object", 1,398 warnings), and two PRs' needs-you lines said for 18 hours
// that magnum cannot tell which files they change. A fetch that fails is
// one warning; the gates then fail on the head as before, until a fetch
// brings it. A dry run, or a PR without a clone, fetches nothing.
func (e *Engine) fetchTrivialHead(ctx context.Context, pr store.PR) {
	if e.d.DryRun || e.d.Git == nil {
		return
	}
	clone := e.headClone(ctx, pr)
	if clone == "" {
		return
	}
	fctx, cancel := context.WithTimeout(ctx, trivialFetch)
	defer cancel()
	if _, err := e.d.Git.FetchPR(fctx, clone, pr.Number); err != nil {
		if ctx.Err() == nil {
			e.log.Warn("trivial delta: cannot fetch the head into the PR's clone; the gates cannot read its tree until a fetch brings it",
				"pr", pr.ID, "head", textx.ShortSHA(pr.HeadSHA), "err", err)
		}
		return
	}
	e.headFetched(pr.HeadSHA)
}

// settleSmallDelta is dispatch's second look at a re-review that waited for
// a small delta (job.smallDelta: the threshold held it, rereview_min_lines
// and rereview_max_wait), right before the round starts. The poller measured
// the push when it saw the head, and the queued re-review kept that decision
// for hours: a build that did not know a class of trivial push (empty), an
// earlier configuration or a comparison that failed then decided it, and the
// build that dispatches may decide otherwise. The push is measured again as
// the poller measures it (checkDelta: one comparison as the watch's poll
// identity, the same classes). When it is trivial now, the PR settles as it
// settles when the poller sees such a push (settleTrivial) and no round
// starts (true). Otherwise, or when the comparison fails, the round starts
// as it would have (false); either way the head is not measured again in
// this run (deltaLooked), whatever keeps the round from starting. A round
// that is not that wait skips the look: a forced or requested one, a full
// pass or an audit pass, a reply round, a CI check, a completion, a
// re-review of the same head, a post-merge review, a continued round and a
// dry run, which writes nothing. A base merge whose git check has no final
// outcome yet does not get this look: gitWait holds its round until it has
// one.
func (e *Engine) settleSmallDelta(ctx context.Context, job *roundJob) bool {
	pr := job.pr
	if !e.looksAtSmallDelta(job) {
		return false
	}
	e.deltaLooked[pr.ID] = pr.HeadSHA
	from := deref(pr.ReviewedSHA)
	dc := e.checkDelta(ctx, job.repo, job.watch, pr, from)
	if !dc.trivial {
		e.tellFixLeft(ctx, job.repo, pr, from, dc) // delta_open.go
		return false
	}
	if err := e.settleTrivial(ctx, job.repo, pr, from, dc); err != nil {
		delete(e.deltaLooked, pr.ID) // the next tick looks again
		e.warnUnlessStopped(ctx, err, "dispatch: settle a small delta", "pr", pr.ID)
	}
	return true
}

// looksAtSmallDelta reports whether dispatch looks again at job's push
// before its round starts (settleSmallDelta): a re-review that waited for a
// small delta, not looked at for this head in this run.
func (e *Engine) looksAtSmallDelta(job *roundJob) bool {
	pr := job.pr
	return job.smallDelta && !e.d.DryRun && pr.State == store.PRRereviewPending && !pr.Forced && !job.requested && !job.postMerge &&
		job.complete == nil && !job.ciRed && job.replies == 0 && !job.sameHead && job.fullPass == "" && job.audit == "" &&
		e.deltaLooked[pr.ID] != pr.HeadSHA
}

// recordTrivial keeps a trivial skip for the card (KVPRTrivial) and records
// pr.trivial_delta.
func (e *Engine) recordTrivial(ctx context.Context, repo store.Repo, pr store.PR, t TrivialSkip, msg string) {
	if b, err := json.Marshal(t); err == nil {
		e.setKV(ctx, KVPRTrivial(pr.ID), string(b))
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.trivial_delta", msg,
		map[string]any{"classes": t.Classes, "files": t.Files, "from": t.From, "to": t.To})
}

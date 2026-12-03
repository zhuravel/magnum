package engine

// A push of comments, whitespace or docs that the review left something to
// fix in (live 2026-12-03): magnum's round posted COMMENTED with one P2 to
// fix before merge, about the PR's docs; eight minutes later the author
// pushed three commits that change only docs, to answer exactly that P2.
// The trivial-delta rule let the review stand for the new head with its
// verdict, and the PR sat for three days: reviewed, nothing open on the
// board, no re-review, no approval. The author waited on magnum, magnum on
// a push. Such a push now lets the review stand only when that review
// leaves nothing to fix before merge (fixLeftBy); otherwise it is
// re-reviewed as any other push, and the re-review threshold never holds it
// (it has no code line by nature: DeltaRecord.LeftToFix). A push that only
// merges the base branch or changes no file (the classes base and empty)
// leaves the PR's own changes as they were and keeps the rule it had. The
// PRs an earlier build left standing on such a push are re-reviewed once
// at the daemon's start (healTrivialSkips).

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// ownDelta reports whether a trivial push's classes change the PR's own
// files: comments, whitespace or docs, alone or beyond a base merge.
func ownDelta(classes []string) bool {
	return slices.ContainsFunc(classes, func(c string) bool {
		return c == DeltaComments || c == DeltaWhitespace || c == DeltaDocs
	})
}

// fixLeftBy says what sum, the review that stands for a PR's reviewed
// commit, leaves to fix before merge, counted as the card and the board
// count it: n is its P0, P1 and P2 findings, new or still open (an open
// finding of unknown priority counts, store.ReviewSummary.OpenProblems).
// stands is true when it leaves nothing: no such finding, and a verdict
// that is an approval or carries only optional findings.
func fixLeftBy(sum store.ReviewSummary) (n int, stands bool) {
	n = sum.Counts[0] + sum.Counts[1] + sum.Counts[2] + sum.OpenProblems()
	return n, n == 0 && sum.Verdict != store.VerdictBlocking
}

// standingLeft is a push trivial by its classes that changes the PR's own
// files while the review it would carry leaves something to fix before
// merge (weighStanding): it is re-reviewed.
type standingLeft struct {
	classes  []string // the classes the push would have let the review stand with
	findings int      // that review's P0 to P2 findings, new or still open (0: its blocking verdict alone)
}

// weighStanding takes back dc, a push from...pr's head that checkDelta
// found trivial, when its classes change the PR's own files (ownDelta) and
// the review that stands for from leaves something to fix before merge
// (fixLeftBy): dc is then a delta, with what it would have been in
// dc.fixLeft. The review that stands is magnum's latest posted round of pr
// (store.LastReviewSummaries): from's own, or an older one a trivial push
// or a replied round carried to from. A PR with no such round on record
// (one posted before the result file, a dry run) has no finding on record
// either, and the push stands as before; a registry that cannot say makes
// the push a delta, as any doubt does.
func (e *Engine) weighStanding(ctx context.Context, repo store.Repo, pr store.PR, from string, dc *deltaCheck) {
	if !dc.trivial || !ownDelta(dc.classes) {
		return
	}
	sums, err := e.st.LastReviewSummaries(ctx, []int64{pr.ID})
	if err != nil {
		e.log.Info("delta: cannot read what the review leaves to fix; the push is re-reviewed", "repo", repo.FullName(),
			"from", textx.ShortSHA(from), "to", textx.ShortSHA(pr.HeadSHA), "err", err)
		dc.trivial, dc.classes = false, nil
		return
	}
	sum, ok := sums[pr.ID]
	if !ok {
		return
	}
	n, stands := fixLeftBy(sum)
	if stands {
		return
	}
	dc.fixLeft = &standingLeft{classes: dc.classes, findings: n}
	dc.trivial, dc.classes = false, nil
}

// leftWords is what the review left: "left 1 finding to fix before merge",
// or "blocks the merge" for a blocking verdict with no finding counted.
func leftWords(n int) string {
	if n == 0 {
		return "blocks the merge"
	}
	return "left " + textx.Count(n, "finding", "findings") + " to fix before merge"
}

// fixLeftChange is what dc, a push with a finding left to fix, changes, as
// deltaCheck.change says it for a trivial push: "changes docs only (2
// files)".
func (dc deltaCheck) fixLeftChange() string {
	c := dc
	c.classes = dc.fixLeft.classes
	return c.change()
}

// fixLeftWords is why such a push is re-reviewed, for the queue: "the push
// changes docs only (2 files), but the review it would carry left 1
// finding to fix before merge: re-review"; "" for any other delta.
func (dc deltaCheck) fixLeftWords() string {
	if dc.fixLeft == nil {
		return ""
	}
	return fmt.Sprintf("the push %s, but the review it would carry %s: re-review", dc.fixLeftChange(), leftWords(dc.fixLeft.findings))
}

// tellFixLeft records pr.trivial_delta_rereview for dc, a push from...pr's
// head with a finding left to fix (weighStanding), so the PR's history says
// why it is re-reviewed where the review used to stand; nothing for any
// other delta.
func (e *Engine) tellFixLeft(ctx context.Context, repo store.Repo, pr store.PR, from string, dc deltaCheck) {
	if dc.fixLeft == nil {
		return
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.trivial_delta_rereview",
		fmt.Sprintf("the push to %s %s since the review of %s, but the review it would carry %s: re-review",
			textx.ShortSHA(pr.HeadSHA), dc.fixLeftChange(), textx.ShortSHA(from), leftWords(dc.fixLeft.findings)),
		map[string]any{"classes": dc.fixLeft.classes, "files": dc.files, "from": from, "to": pr.HeadSHA, "findings": dc.fixLeft.findings})
}

// healTrivialSkips re-reviews, once, at the daemon's start, each PR a
// build before weighStanding left standing on a push of comments,
// whitespace or docs (its KVPRTrivial skip, ownDelta) while the review it
// carried leaves something to fix before merge (fixLeftBy): one still
// reviewed at the skip's head, which is still its head, open and eligible
// under its watch, with no round or job holding it. Its skip is undone as
// this build decides such a push (healTrivialSkip). With the skip's note
// gone and reviewed_sha back at the skip's From, a later start finds
// nothing to heal. It costs no GitHub call.
func (e *Engine) healTrivialSkips(ctx context.Context) {
	vals, err := e.st.KVValues(ctx, "pr.*.trivial")
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the pushes magnum let stand")
		return
	}
	now := e.now()
	for _, key := range slices.Sorted(maps.Keys(vals)) {
		var id int64
		if _, err := fmt.Sscanf(key, "pr.%d.trivial", &id); err != nil || KVPRTrivial(id) != key {
			continue
		}
		skip, ok := ParseTrivialSkip(vals[key])
		if !ok || skip.From == "" || skip.From == skip.To || !ownDelta(skip.Classes) || e.roundActive(id) {
			continue
		}
		pr, err := e.st.PRByID(ctx, id)
		if err != nil || pr.State != store.PRReviewed || pr.GHState != store.GHOpen || pr.Forced || pr.DetailsAt == nil ||
			pr.HeadSHA != skip.To || deref(pr.ReviewedSHA) != skip.To {
			continue
		}
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			continue
		}
		w := e.cfg.WatchFor(repo.FullName())
		if w == nil || !e.classify(ctx, *w, pr, now).Eligible {
			continue
		}
		sums, err := e.st.LastReviewSummaries(ctx, []int64{pr.ID})
		if err != nil {
			e.warnUnlessStopped(ctx, err, "read what a review leaves to fix", "subject", prSubject(repo, pr.Number))
			continue
		}
		sum, ok := sums[pr.ID]
		if !ok {
			continue
		}
		if n, stands := fixLeftBy(sum); !stands {
			e.healTrivialSkip(ctx, repo, *w, pr, skip, n, now)
		}
	}
}

// healTrivialSkip undoes skip, the push pr's review was let stand for
// while it left n findings to fix before merge, as this build decides such
// a push: reviewed_sha back at the skip's From and the PR waiting for its
// re-review with the usual throttle (queueWith, guarded on the head and the
// reviewed commit still being the skip's To), a delta record the re-review
// threshold does not hold (LeftToFix), the skip's note gone, and
// pr.trivial_delta_rereview saying why.
func (e *Engine) healTrivialSkip(ctx context.Context, repo store.Repo, w config.Watch, pr store.PR, skip TrivialSkip, n int, now time.Time) {
	dc := deltaCheck{measured: true, size: DeltaSize{Complete: true}, files: skip.Files, fixLeft: &standingLeft{classes: skip.Classes, findings: n}}
	e.recordDelta(ctx, pr.ID, skip.From, skip.To, dc, skip.At)
	why := fmt.Sprintf("the push to %s (%s, %s) stood on the review of %s, which %s: re-review, once",
		textx.ShortSHA(skip.To), DeltaLabel(skip.Classes), textx.Count(skip.Files, "file", "files"), textx.ShortSHA(skip.From), leftWords(n))
	back := pr
	back.ReviewedSHA = &skip.From
	err := e.queueWith(ctx, back, w, []string{store.PRReviewed}, true, now, why, func(u *store.PRUpdate) {
		u.Where("head_sha", skip.To)
		u.Where("reviewed_sha", skip.To)
		u.Set("reviewed_sha", skip.From)
	})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "re-review a push magnum let stand", "subject", prSubject(repo, pr.Number))
		return
	}
	e.delKV(ctx, KVPRTrivial(pr.ID))
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.trivial_delta_rereview", why,
		map[string]any{"classes": skip.Classes, "files": skip.Files, "from": skip.From, "to": skip.To, "findings": n, "healed": true})
}

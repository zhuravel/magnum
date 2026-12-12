package engine

// A strict review that waits for the operator (DECISIONS "The strict
// review that asks for a split, a new start or a decision waits for your
// key"). A strict round's judge that concludes the PR must be split
// (scope split), started again from a precedent (redo) or wait for a
// product decision (decision) holds its review: post_review --hold checks
// it as a post does, posts nothing and keeps it beside the review file
// (postreview.HeldReviewFile), and the round ends held
// (pipeline.OutcomeHeld). onHeld keeps the hold as the held merge does
// (fix_held_merge.go): a key-value row (KVPRScopeHold: no migration),
// the file in the head's review directory, and the PR in needs_attention
// with the kind review_held, which the board's red line, `magnum needs`,
// the nudges and the urgent toast carry ("review held: split").
//
// T on the board (requestTalkHeld) gives the round's judge, resumed when
// it was parked, one short prompt (held-edit.md): rewrite only the review
// file, check it with the hold flag, post nothing. P, then y bound to the
// head (requestPostHeld), checks the review file again and runs the
// stored post_review line without the hold flag as the PR's identity (the
// only post of a held run that post_review lets through), off the daemon's
// loop under the PR's reservation, and puts the PR back in line at once
// (kvPRLateResult, as a judge's late review does): the next round on the
// head adopts the posted
// review (the pipeline's findUnverified), prompting nothing, and settles
// as onPosted does. A push, a close or a merge (dropStaleScopeHolds, at
// the poll), a newer round (dropScopeHoldForRound, at its launch) and a post
// on a head that moved drop the hold (dropScopeHold): the row by a
// compare, the file, the PR's attention, and one review.held_dropped
// event. The PR's status comment shows the review in progress while it
// waits, never the hold.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The held review's events (info): the round that held it, the drop of a
// hold that went stale, and the post on the operator's key.
const (
	eventRoundHeld   = "round.held"
	eventHeldDropped = "review.held_dropped"
	eventHeldPosted  = "review.held_posted"
)

// HeldEditPrompt is the prompt file of the held review's edit (T).
const HeldEditPrompt = "held-edit.md"

// heldPostTimeout bounds the post of a held review (post_review's checks,
// the post and its read back).
const heldPostTimeout = 3 * time.Minute

// KVPRScopeHold is the key of PR prID's held review (ScopeHold, JSON).
func KVPRScopeHold(prID int64) string { return fmt.Sprintf("pr.%d.scope_hold", prID) }

// ScopeHold is a strict round's review that waits for the operator: the
// judge run whose marker it carries, its round, the head it reviews, the
// identity that posts it, its scope verdict, the review file, the
// post_review argv without the hold flag (its first word the magnum
// binary), and when the round held it.
type ScopeHold struct {
	Run        string    `json:"run"`
	Round      int       `json:"round"`
	Head       string    `json:"head"`
	Identity   string    `json:"identity"`
	Judge      string    `json:"judge"`
	Scope      string    `json:"scope"`
	ReviewFile string    `json:"review_file"`
	Post       []string  `json:"post"`
	At         time.Time `json:"at"`
}

// ParseScopeHold reads a KVPRScopeHold row; ok is false for one that is
// not valid.
func ParseScopeHold(raw string) (ScopeHold, bool) {
	var h ScopeHold
	if json.Unmarshal([]byte(raw), &h) != nil || !h.valid() {
		return ScopeHold{}, false
	}
	return h, true
}

// valid reports whether h names its run, its head, an absolute review
// file (whose directory keeps the held file) and a post_review line.
func (h ScopeHold) valid() bool {
	_, err := heldPostArgs(h.Post)
	return h.Run != "" && h.Head != "" && filepath.IsAbs(h.ReviewFile) && err == nil
}

// HeldReviewWords name a held review by its scope ("review held: split"),
// as its attention, the board and the needs list say it.
func HeldReviewWords(scope string) string { return "review held: " + scope }

// heldScopeWords say what a held review of scope asks of the PR's author.
func heldScopeWords(scope string) string {
	switch scope {
	case pipeline.ScopeSplit:
		return "a split plan"
	case pipeline.ScopeRedo:
		return "a new start from a precedent"
	case pipeline.ScopeDecision:
		return "a product decision first"
	}
	return "a change of scope"
}

// scopeHoldRow is a held review with its row as read, which a drop
// compares.
type scopeHoldRow struct {
	h   ScopeHold
	raw string
}

// scopeHoldOf is PR prID's held review; false for none.
func (e *Engine) scopeHoldOf(ctx context.Context, prID int64) (scopeHoldRow, bool) {
	raw, _ := e.getKV(ctx, KVPRScopeHold(prID))
	h, ok := ParseScopeHold(raw)
	return scopeHoldRow{h: h, raw: raw}, ok
}

// onHeld ends a strict round whose judge held its review: the row first,
// then the PR in needs_attention with the kind review_held, which toasts
// and reveals as every attention does. A PR whose head moved during the
// round, or that moved on before the park, keeps no hold: the row and the
// file go (dropScopeHold), and a moved head is reviewed again.
func (e *Engine) onHeld(ctx context.Context, job *roundJob, pr store.PR, in pipeline.RoundInput, res pipeline.RoundResult, from []string) {
	label := fmt.Sprintf("%s#%d", job.repo.FullName(), pr.Number)
	var row ScopeHold
	if h := res.Held; h != nil {
		row = ScopeHold{Run: h.RunID, Round: res.Round, Head: in.TargetSHA, Identity: pr.Identity, Judge: h.Judge, Scope: h.Scope,
			ReviewFile: h.ReviewFile, Post: h.Post, At: e.now().UTC()}
	}
	if !row.valid() {
		e.needsAttention(ctx, job, pr, from, pipeline.OutcomeNeedsAttention, "the round ended held without a held review it can post", nil)
		return
	}
	h := res.Held
	if !strings.EqualFold(pr.HeadSHA, in.TargetSHA) {
		e.dropScopeHoldFile(row)
		e.event(ctx, "info", prSubject(job.repo, pr.Number), eventHeldDropped,
			fmt.Sprintf("the %s for %s at %s is dropped: a push moved the head to %s during the round; nothing was posted",
				HeldReviewWords(h.Scope), label, textx.ShortSHA(in.TargetSHA), textx.ShortSHA(pr.HeadSHA)), map[string]any{"run": h.RunID, "scope": h.Scope})
		e.retryOrAttention(ctx, job, pr, from, claimableState(pr), "the held review went stale: the head moved during the round", false, e.now())
		return
	}
	b, _ := json.Marshal(row)
	if err := e.st.SetKV(ctx, KVPRScopeHold(pr.ID), string(b)); err != nil {
		e.needsAttention(ctx, job, pr, from, pipeline.OutcomeNeedsAttention, "the held review could not be kept: "+err.Error(), nil)
		return
	}
	msg := fmt.Sprintf("%s: the strict review at %s asks the author for %s; nothing is posted until you press P on the board (T edits it with the judge)",
		HeldReviewWords(h.Scope), textx.ShortSHA(in.TargetSHA), heldScopeWords(h.Scope))
	e.needsAttention(ctx, job, pr, from, attention.KindReviewHeld, msg, func(u *store.PRUpdate) { u.Where("head_sha", in.TargetSHA) })
	if cur, err := e.st.PRByID(ctx, pr.ID); err != nil || cur.State != store.PRNeedsAttention {
		e.dropScopeHold(ctx, job.repo, cur, scopeHoldRow{h: row, raw: string(b)}, "the PR moved on before the hold")
		return
	}
	e.event(ctx, "info", prSubject(job.repo, pr.Number), eventRoundHeld,
		fmt.Sprintf("round %d held its review of %s at %s (scope %s): nothing was posted; T on the board edits it with the judge, P posts it",
			res.Round, label, textx.ShortSHA(in.TargetSHA), h.Scope), map[string]any{"run": h.RunID, "scope": h.Scope, "review_file": h.ReviewFile})
}

// dropScopeHoldFile removes h's held file, beside its review file.
func (e *Engine) dropScopeHoldFile(h ScopeHold) {
	path := filepath.Join(filepath.Dir(h.ReviewFile), postreview.HeldReviewFile)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		e.log.Warn("held review: remove the held file", "path", path, "err", err)
	}
}

// dropScopeHold drops row, pr's held review, for why: its row (a compare
// with the row read, so a newer hold stays), its file, the PR's attention
// of the kind review_held, and a PR still parked on it goes back in line;
// one review.held_dropped event. It reports whether it dropped it.
func (e *Engine) dropScopeHold(ctx context.Context, repo store.Repo, pr store.PR, row scopeHoldRow, why string) bool {
	if gone, err := e.st.DeleteKVIf(ctx, KVPRScopeHold(pr.ID), row.raw); err != nil || !gone {
		return false
	}
	e.dropScopeHoldFile(row.h)
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	if kind, _ := e.getKV(ctx, KVPRAttention(pr.ID)); kind == attention.KindReviewHeld {
		if pr.State == store.PRNeedsAttention {
			err := e.st.TransitionPR(ctx, pr.ID, []string{store.PRNeedsAttention}, claimableState(pr), func(u *store.PRUpdate) {
				u.Set("next_attempt_at", nil)
				u.Set("last_error", "the held review was dropped: "+why)
			})
			if err != nil {
				e.log.Info("held review: the PR moved on", "pr", pr.ID, "err", err)
			}
		}
		e.delKV(ctx, KVPRAttention(pr.ID), kvPRAttentionRun(pr.ID))
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), eventHeldDropped,
		fmt.Sprintf("the %s for %s at %s is dropped: %s; nothing was posted", HeldReviewWords(row.h.Scope), label, textx.ShortSHA(row.h.Head), why),
		map[string]any{"run": row.h.Run, "scope": row.h.Scope, "head": row.h.Head})
	return true
}

// scopeHoldStale says why row, pr's held review, went stale ("" = it
// stands): the PR closed or merged, a push moved its head, or the PR left
// the hold (a newer round, an ignore).
func scopeHoldStale(pr store.PR, h ScopeHold) string {
	switch {
	case pr.GHState == store.GHMerged:
		return "the PR was merged"
	case pr.GHState != store.GHOpen:
		return "the PR was closed"
	case !strings.EqualFold(pr.HeadSHA, h.Head):
		return "a push moved the head to " + textx.ShortSHA(pr.HeadSHA)
	case pr.State != store.PRNeedsAttention:
		return "the PR left the hold (" + pr.State + ")"
	}
	return ""
}

// dropStaleScopeHolds drops each held review of repo's PRs that went
// stale as the poll sees it (scopeHoldStale), after the poll wrote the
// registry's rows; a PR a round, an open or a post holds is left to it.
// A row whose PR's row is gone is dropped with its file.
func (e *Engine) dropStaleScopeHolds(ctx context.Context, repo store.Repo) {
	vals, err := e.st.KVValues(ctx, "pr.*.scope_hold")
	if err != nil {
		e.warnUnlessStopped(ctx, err, "held reviews")
		return
	}
	for key, raw := range vals {
		id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(key, "pr."), ".scope_hold"), 10, 64)
		if err != nil || KVPRScopeHold(id) != key || e.roundActive(id) {
			continue
		}
		h, ok := ParseScopeHold(raw)
		pr, err := e.st.PRByID(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if gone, err := e.st.DeleteKVIf(ctx, KVPRScopeHold(id), raw); err == nil && gone && ok {
				e.dropScopeHoldFile(h)
			}
			continue
		case err != nil || pr.RepoID != repo.ID || !ok:
			continue
		}
		if why := scopeHoldStale(pr, h); why != "" {
			e.dropScopeHold(ctx, repo, pr, scopeHoldRow{h: h, raw: raw}, why)
		}
	}
}

// dropScopeHoldForRound drops pr's held review as a newer round of the PR
// starts (dispatch, before its launch): that round reviews again.
func (e *Engine) dropScopeHoldForRound(ctx context.Context, repo store.Repo, pr store.PR) {
	if row, ok := e.scopeHoldOf(ctx, pr.ID); ok {
		e.dropScopeHold(ctx, repo, pr, row, "a newer review round started")
	}
}

// PostHeldPayload is the board's P on a PR with a held review: post it,
// bound to Head, the head the question named.
type PostHeldPayload struct {
	PRTarget
	Head string `json:"head"`
}

// TalkHeldPayload is the board's T on a PR with a held review: the judge
// that wrote it gets the edit prompt, resumed first when it was parked.
type TalkHeldPayload struct {
	PRTarget
}

// scopeHoldRequest resolves a held review's request: the repo, the PR and
// its held review, or why the request is refused.
func (e *Engine) scopeHoldRequest(ctx context.Context, t PRTarget) (store.Repo, store.PR, scopeHoldRow, error) {
	repo, pr, err := e.resolve(ctx, t)
	if err != nil {
		return repo, pr, scopeHoldRow{}, err
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	row, ok := e.scopeHoldOf(ctx, pr.ID)
	if !ok {
		return repo, pr, row, fmt.Errorf("%s: magnum holds no review of it", label)
	}
	if why := scopeHoldStale(pr, row.h); why != "" {
		e.dropScopeHold(ctx, repo, pr, row, why)
		return repo, pr, row, fmt.Errorf("%s: the held review went stale: %s; it is dropped, and nothing was posted", label, why)
	}
	return repo, pr, row, nil
}

// requestPostHeld posts pr's held review on the operator's P, bound to
// p.Head: a question that named another head, and a head that moved since
// (the registry's, then GitHub's) or a PR the registry knows closed, are
// refused with the reason, the last two dropping the hold. The post runs
// off the daemon's loop under the PR's reservation (postHeld), which
// completes the request.
func (e *Engine) requestPostHeld(ctx context.Context, id int64, p PostHeldPayload) {
	repo, pr, row, err := e.scopeHoldRequest(ctx, p.PRTarget)
	if err != nil {
		e.complete(ctx, id, err, "")
		return
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	switch {
	case !strings.EqualFold(p.Head, row.h.Head):
		e.complete(ctx, id, fmt.Errorf("%s: the question named head %s, and the held review is of %s: nothing was posted; ask again",
			label, textx.ShortSHA(p.Head), textx.ShortSHA(row.h.Head)), "")
		return
	case e.d.DryRun:
		e.complete(ctx, id, nil, "dry run: would post the "+HeldReviewWords(row.h.Scope)+" of "+label)
		return
	}
	rctx, cancel := context.WithCancel(ctx)
	if !e.reserve(pr.ID, &roundHandle{cancel: cancel, open: true}) {
		cancel()
		e.complete(ctx, id, fmt.Errorf("%s: %s; ask again shortly", label, e.heldReason(pr.ID)), "")
		return
	}
	e.mu.Lock()
	e.inflight[id] = true
	e.mu.Unlock()
	e.roundWG.Go(func() {
		defer func() {
			e.unreserve(pr.ID)
			e.mu.Lock()
			delete(e.inflight, id)
			e.mu.Unlock()
		}()
		e.safely(rctx, "post held review", prSubject(repo, pr.Number), func() {
			res, err := e.postHeld(rctx, repo, pr, row)
			if rctx.Err() != nil && ctx.Err() != nil {
				return // daemon shutdown: the request stays pending for the next start
			}
			e.complete(context.WithoutCancel(rctx), id, err, res)
		}, func(ctx context.Context, msg string) {
			e.complete(ctx, id, fmt.Errorf("the post of the held review panicked: %s", msg), "")
		})
	})
}

// postHeld posts row, pr's held review, once GitHub still names its head
// (a head that moved drops the hold) and the review file, which the judge
// may have edited, still starts with its verdict line (heldVerdictProblem),
// with the stored post_review line without the hold flag, as the PR's
// identity, naming the run in postreview.PostHeldEnv, and settles it
// (scopeHoldPosted). post_review checks the event and the anchors again; a
// file it refuses, as one without its verdict line, keeps the hold.
func (e *Engine) postHeld(ctx context.Context, repo store.Repo, pr store.PR, row scopeHoldRow) (string, error) {
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	w := e.cfg.WatchFor(repo.FullName())
	if w == nil {
		return "", fmt.Errorf("%s is not watched (no [[watch]] covers it)", repo.FullName())
	}
	if gh := e.gh(w.PollIdentity); gh != nil {
		det, _, err := gh.Details(ctx, repo.Owner, repo.Name, []int{pr.Number})
		d, ok := det[pr.Number]
		switch {
		case err != nil || !ok:
			if err == nil {
				err = errors.New("GitHub returned no such PR")
			}
			return "", fmt.Errorf("%s: GitHub's head of the PR cannot be read (%w): nothing was posted; ask again", label, err)
		case !strings.EqualFold(d.HeadRefOid, row.h.Head):
			why := "a push moved the head to " + textx.ShortSHA(d.HeadRefOid)
			e.dropScopeHold(ctx, repo, pr, row, why)
			return "", fmt.Errorf("%s: %s: the held review of %s is dropped, and nothing was posted", label, why, textx.ShortSHA(row.h.Head))
		}
	}
	if why := heldVerdictProblem(row.h.ReviewFile); why != "" {
		return "", fmt.Errorf("%s: the held review %s: nothing was posted; T on the board has its judge fix it", label, why)
	}
	args, _ := heldPostArgs(row.h.Post) // a valid row's (ParseScopeHold)
	src := e.d.Identities[row.h.Identity]
	if src == nil {
		return "", fmt.Errorf("%s: identity %q is not configured", label, row.h.Identity)
	}
	token, err := src.Env(ctx)
	if err != nil {
		return "", fmt.Errorf("%s: the token of %s: %w", label, row.h.Identity, err)
	}
	env := maps.Clone(token)
	env[postreview.PostHeldEnv] = row.h.Run // post_review posts a held run's review for the daemon alone
	dir := ""
	if slot, err := e.st.SlotByPR(ctx, pr.ID); err == nil && slot.Path != "" {
		dir = slot.Path
	}
	res, err := e.d.Runner.Run(ctx, execx.Cmd{Name: e.d.Layout.Binary(), Args: args, Dir: dir, Env: env,
		Timeout: heldPostTimeout, Mutates: true, Label: "post held review " + label, Expected: func(execx.Result) bool { return true }})
	var out postreview.Outcome
	if jerr := json.Unmarshal(res.Stdout, &out); jerr != nil {
		if err == nil {
			err = jerr
		}
		return "", fmt.Errorf("%s: post_review: %w: nothing known was posted", label, err)
	}
	switch out.Status {
	case postreview.StatusPosted, postreview.StatusAlreadyPosted, postreview.StatusReadbackMismatch:
	case postreview.StatusInvalid, postreview.StatusInvalidAnchors:
		return "", fmt.Errorf("%s: the held review fails post_review's check: %s: nothing was posted; T on the board has its judge fix it",
			label, heldInvalidWords(out))
	default:
		return "", fmt.Errorf("%s: post_review did not post the held review: %s", label, out.Summary())
	}
	return e.scopeHoldPosted(ctx, repo, pr, row, out)
}

// heldVerdictProblem says why the review file at path, which the judge may
// have edited since the hold, cannot be posted as a held review: it cannot
// be read, or its body does not start with a verdict line the engine reads
// (reviewVerdictLine: the automatic approval and the posted round parse it);
// "" when it can. post_review checks the rest (event, anchors) at the post.
func heldVerdictProblem(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "file cannot be read (" + err.Error() + ")"
	}
	var r postreview.Review
	if err := json.Unmarshal(data, &r); err != nil {
		return "file is no review (" + err.Error() + ")"
	}
	if reviewVerdictLine(r.Body) == verdictUnknown {
		return `does not start with its verdict line ("Blocking: ...", "Fix N problems ...", "No blocking problems." or "No problems found ...")`
	}
	return ""
}

// heldInvalidWords are post_review's reasons for refusing a held review
// (invalid, invalid_anchors): its summary, then each problem or each
// inline comment off the diff with why.
func heldInvalidWords(out postreview.Outcome) string {
	why := slices.Clone(out.Problems)
	for _, a := range out.InvalidAnchors {
		why = append(why, fmt.Sprintf("%s:%d %s", a.Path, a.Line, a.Why))
	}
	if len(why) == 0 {
		return out.Summary()
	}
	return out.Summary() + " (" + strings.Join(why, "; ") + ")"
}

// heldPostArgs are the arguments of the post_review argv post (its first
// word the binary that wrote it, which the daemon's own binary replaces);
// an argv that runs anything but post-review is refused.
func heldPostArgs(post []string) ([]string, error) {
	if len(post) < 2 || post[1] != "post-review" {
		return nil, fmt.Errorf("the held review's post line is no post_review line: %q", post)
	}
	return post[1:], nil
}

// scopeHoldPosted settles row, pr's held review that out says is on GitHub:
// the row and the file go, the held runs record the review, and the PR
// goes back in line at once with its late result (lateResultWait), so its
// next round adopts the review, prompting nothing, and settles it as
// onPosted does; its attention goes, with one review.held_posted event.
func (e *Engine) scopeHoldPosted(ctx context.Context, repo store.Repo, pr store.PR, row scopeHoldRow, out postreview.Outcome) (string, error) {
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	if _, err := e.st.DeleteKVIf(ctx, KVPRScopeHold(pr.ID), row.raw); err != nil {
		e.log.Warn("held review: delete its row after the post", "pr", pr.ID, "err", err)
	}
	e.dropScopeHoldFile(row.h)
	now := e.now()
	if runs, err := e.st.RunsByPR(ctx, pr.ID); err == nil {
		for _, r := range runs {
			if r.Round == row.h.Round && r.State == store.RunVerified && deref(r.Outcome) == pipeline.OutcomeHeld && e.isJudge(r.Role) {
				if err := e.st.UpdateRun(ctx, r.ID, func(u *store.RunUpdate) { u.Set("review_id", out.ReviewID) }); err != nil {
					e.log.Warn("held review: record the review on its run", "run", r.ID, "err", err)
				}
			}
		}
	}
	if err := writeKVJSON(ctx, e, kvPRLateResult(pr.ID), "late result", lateResult{Head: row.h.Head, Round: row.h.Round, Review: out.ReviewID, At: now}); err != nil {
		e.log.Warn("held review: record the late result", "pr", pr.ID, "err", err)
	}
	to := claimableState(pr)
	err := e.st.TransitionPR(ctx, pr.ID, []string{store.PRNeedsAttention}, to, func(u *store.PRUpdate) {
		u.Where("head_sha", row.h.Head)
		u.Set("next_attempt_at", now)
		u.Set("next_eligible_at", now)
		u.Set("last_error", fmt.Sprintf("back in line: you posted the held review %d of round %d on %s; the next round adopts it",
			out.ReviewID, row.h.Round, textx.ShortSHA(row.h.Head)))
	})
	if err != nil {
		e.log.Info("held review: put the PR back in line after the post: the PR moved on", "pr", pr.ID, "err", err)
	}
	if kind, _ := e.getKV(ctx, KVPRAttention(pr.ID)); kind == attention.KindReviewHeld {
		e.delKV(ctx, KVPRAttention(pr.ID), kvPRAttentionRun(pr.ID))
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), eventHeldPosted,
		fmt.Sprintf("you posted the %s of %s at %s as review %d: back in line (%s), and the next round adopts it", HeldReviewWords(row.h.Scope), label,
			textx.ShortSHA(row.h.Head), out.ReviewID, to), map[string]any{"run": row.h.Run, "review_id": out.ReviewID, "scope": row.h.Scope})
	return fmt.Sprintf("posted the %s of %s as review %d: %s", HeldReviewWords(row.h.Scope), label, out.ReviewID, out.ReviewURL), nil
}

// shellJoin is args as one shell line, each word quoted.
func shellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = execx.ShellQuote(a)
	}
	return strings.Join(q, " ")
}

// heldEditData is the data of the held review's edit prompt
// (HeldEditPrompt): the PR, the scope, the review file and the post_review
// line with the hold flag that checks it.
type heldEditData struct {
	Ref          string
	Scope        string
	ReviewFile   string
	CheckCommand string
}

// requestTalkHeld gives the judge of pr's held review the edit prompt
// (held-edit.md) on the operator's T: off the daemon's loop under the
// PR's reservation, the PR's judge restored first when its session is
// not live (openPR, as `magnum open` restores it), then one prompt in the
// round of the hold. The board's open of the judge's pane follows.
func (e *Engine) requestTalkHeld(ctx context.Context, id int64, p TalkHeldPayload) {
	repo, pr, row, err := e.scopeHoldRequest(ctx, p.PRTarget)
	if err != nil {
		e.complete(ctx, id, err, "")
		return
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	w := e.cfg.WatchFor(repo.FullName())
	switch {
	case w == nil:
		e.complete(ctx, id, fmt.Errorf("%s is not watched (no [[watch]] covers it)", repo.FullName()), "")
		return
	case e.d.DryRun:
		e.complete(ctx, id, nil, "dry run: would prompt the judge of "+label+" to edit its held review")
		return
	case e.d.Agents == nil || e.d.Slots == nil:
		e.complete(ctx, id, errors.New("the daemon has no agents or slots manager"), "")
		return
	}
	judge, ok := e.cfg.RoleByNameOrAlias(w, row.h.Judge)
	if !ok { // a judge in reserve (judge_fallback), which judges a flagged PR, held it
		judge, ok = e.cfg.RoleByNameOrAlias(nil, row.h.Judge)
	}
	if !ok {
		e.complete(ctx, id, fmt.Errorf("%s: the judge %q of the held review is no role of %s", label, row.h.Judge, repo.FullName()), "")
		return
	}
	rctx, cancel := context.WithCancel(ctx)
	if !e.reserve(pr.ID, &roundHandle{cancel: cancel, open: true}) {
		cancel()
		e.complete(ctx, id, fmt.Errorf("%s: %s; ask again shortly", label, e.heldReason(pr.ID)), "")
		return
	}
	e.mu.Lock()
	e.inflight[id] = true
	e.mu.Unlock()
	e.roundWG.Go(func() {
		defer func() {
			e.unreserve(pr.ID)
			e.mu.Lock()
			delete(e.inflight, id)
			e.mu.Unlock()
		}()
		e.safely(rctx, "edit held review", prSubject(repo, pr.Number), func() {
			res, err := e.talkHeld(rctx, repo, pr, row, judge)
			if rctx.Err() != nil && ctx.Err() != nil {
				return
			}
			e.complete(context.WithoutCancel(rctx), id, err, res)
		}, func(ctx context.Context, msg string) {
			e.complete(ctx, id, fmt.Errorf("the edit of the held review panicked: %s", msg), "")
		})
	})
}

// talkHeld restores spec, the judge of pr's held review, when its session
// is not live and prompts it to edit row's review: one prompt that any
// agent kind takes (no question tool, no hook), Codex's and Claude's alike.
func (e *Engine) talkHeld(ctx context.Context, repo store.Repo, pr store.PR, row scopeHoldRow, spec config.Role) (string, error) {
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	w := e.cfg.WatchFor(repo.FullName())
	if s, err := e.st.LiveSessionByPRRole(ctx, pr.ID, spec.Name); err != nil || !sessionUp(s, spec) {
		if _, err := e.openPR(ctx, repo, *w, pr, spec); err != nil {
			return "", fmt.Errorf("%s: the judge could not be restored: %w", label, err)
		}
	}
	p, err := e.cfg.ResolvePrompt(HeldEditPrompt)
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	check := slices.Concat(row.h.Post, []string{"--hold"})
	text, err := agents.RenderPrompt(p, heldEditData{Ref: label, Scope: row.h.Scope, ReviewFile: row.h.ReviewFile, CheckCommand: shellJoin(check)})
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	run, err := e.d.Agents.NewRun(ctx, pr, agents.Role(spec.Name), store.RunNudge, row.h.Round)
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	if err := e.d.Agents.Submit(ctx, run, text); err != nil {
		return "", fmt.Errorf("%s: the judge did not take the edit prompt: %w", label, err)
	}
	return fmt.Sprintf("the judge of %s edits its held review with you: type your changes in its pane; P on the board posts it", label), nil
}

package engine

// Identity migration: a PR follows its watch's posting identity. When the
// configuration moves a watch to another identity (an App replaced by
// another App, a user by an App), the next round of each of its PRs posts as
// the new identity, parks the sessions the old one's gh config ran in (the
// identity-change path of startSessions) and treats the reviews and threads
// the old login posted as its own history: the previous review, the reply
// contract's threads, the judge's earlier findings. Once its review is
// posted, what the old identity left standing (a change request, an App's
// approval) is dismissed with the old identity's own credentials. A PR
// pinned with `magnum review --as` keeps its identity.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// KVPRFormerIdentities holds the identities a PR posted as before it
// migrated to its current one (a JSON list of identity names, newest last).
func KVPRFormerIdentities(prID int64) string { return fmt.Sprintf("pr.%d.former_identities", prID) }

// KVPRIdentityPinned holds the identity `magnum review --as` pinned the PR
// to; a pinned PR never migrates.
func KVPRIdentityPinned(prID int64) string { return fmt.Sprintf("pr.%d.identity_pinned", prID) }

// FormerDismissMessage is the reason a dismissed review of a former
// identity shows on GitHub; the arguments are the new review's commit
// (short) and the login it was posted as.
const FormerDismissMessage = "magnum: superseded by the review of %s posted as %s (this PR's reviewer changed)"

// formerIdentities reads KVPRFormerIdentities (nil when absent or
// unreadable).
func (e *Engine) formerIdentities(ctx context.Context, prID int64) []string {
	v, ok := e.getKV(ctx, KVPRFormerIdentities(prID))
	if !ok {
		return nil
	}
	return FormerIdentities(v)
}

// FormerIdentities is the identity names v, a value of
// KVPRFormerIdentities, holds (nil when v is empty or unreadable): the
// engine's and `magnum comment`'s one reader of it.
func FormerIdentities(v string) []string {
	if v == "" {
		return nil
	}
	var out []string
	if json.Unmarshal([]byte(v), &out) != nil {
		return nil
	}
	return out
}

// formerLogins are the logins of pr's former identities (their configured
// login, REST form), without its current login; identities no longer
// configured are left out.
func (e *Engine) formerLogins(ctx context.Context, pr store.PR) []string {
	cur := e.reviewerLogin(pr.Identity)
	var out []string
	for _, name := range e.formerIdentities(ctx, pr.ID) {
		id := e.cfg.IdentityByName(name)
		if id == nil || id.Login == "" || github.SameAccount(id.Login, cur) || slices.Contains(out, id.Login) {
			continue
		}
		out = append(out, id.Login)
	}
	return out
}

// migrateIdentity moves a PR about to be dispatched from an identity its
// watch no longer posts as to the watch's (in the registry and in pr):
// the old one joins KVPRFormerIdentities and pr.identity_migrated is
// recorded. A PR pinned with `magnum review --as` and a paused round
// (its judge's turn continues as the identity it started with) are left
// alone.
func (e *Engine) migrateIdentity(ctx context.Context, pr *store.PR, repo store.Repo, w *config.Watch) {
	if w == nil || w.Identity == "" || pr.Identity == w.Identity || pr.State == store.PRPaused {
		return
	}
	if pin, _ := e.getKV(ctx, KVPRIdentityPinned(pr.ID)); pin != "" {
		return
	}
	if e.cfg.IdentityByName(w.Identity) == nil {
		return
	}
	old := pr.Identity
	err := e.st.UpdatePR(ctx, pr.ID, func(u *store.PRUpdate) {
		u.Where("identity", old)
		u.Set("identity", w.Identity)
	})
	if err != nil {
		if !errors.Is(err, store.ErrConflict) {
			e.log.Warn("identity migration", "pr", pr.ID, "err", err)
		}
		return
	}
	former := slices.DeleteFunc(e.formerIdentities(ctx, pr.ID), func(n string) bool { return n == old || n == w.Identity })
	former = append(former, old)
	if b, err := json.Marshal(former); err == nil {
		e.setKV(ctx, KVPRFormerIdentities(pr.ID), string(b))
	}
	pr.Identity = w.Identity
	oldLogin, newLogin := e.reviewerLogin(old), e.reviewerLogin(w.Identity)
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.identity_migrated",
		fmt.Sprintf("identity %s → %s: the watch posts as %s now; the next round parks the old sessions and treats the reviews and threads of %s as its own",
			old, w.Identity, newLogin, oldLogin),
		map[string]any{"from": old, "to": w.Identity, "former_identities": former})
}

// dismissFormer withdraws, once a review by the PR's current identity is
// posted, what its former identities left standing on the PR: each one's
// own CHANGES_REQUESTED reviews (when it dismisses its stale change
// requests, dismiss_own_stale_change_requests) and an App's approvals
// (unless keep_approvals), each dismissed with that identity's own
// credentials (a former identity, which has none, dismisses nothing, and a
// change request of its that stands is said once: formerChangeRequestStays).
// Other logins' reviews are never touched. Every review of
// the PR is read (github.Client.AllReviews); a list cut at GitHub's page
// limit dismisses nothing. Failures are warnings: the new review stands
// either way. A post-merge review dismisses nothing: a verdict after the
// merge blocks nothing.
func (e *Engine) dismissFormer(ctx context.Context, job *roundJob, pr store.PR, target string, res pipeline.RoundResult) {
	if e.d.DryRun || res.ReviewID == 0 || e.d.GitHub == nil || job.postMerge {
		return
	}
	cur := e.reviewerLogin(pr.Identity)
	subject := prSubject(job.repo, pr.Number)
	full := job.repo.FullName()
	for _, name := range e.formerIdentities(ctx, pr.ID) {
		id := e.cfg.IdentityByName(name)
		if id == nil || id.Login == "" || github.SameAccount(id.Login, cur) {
			continue
		}
		// A former identity ([[identity]] former) has no key to dismiss
		// with, by declaration: its reviews stay, with no warning a round;
		// a change request of its that still stands is said once.
		if id.Former {
			e.formerChangeRequestStays(ctx, job, pr, *id)
			continue
		}
		app := id.Kind == "app"
		staleCR, approvals := id.DismissStale(), app && !e.cfg.KeepApprovals(full)
		if !staleCR && !approvals {
			continue
		}
		gh := e.gh(id.Name)
		if gh == nil {
			e.event(ctx, "warn", subject, "review.former_dismiss_failed",
				fmt.Sprintf("no GitHub client for the former identity %s: its reviews stay as they are", id.Name), nil)
			continue
		}
		reviews, complete, err := gh.AllReviews(ctx, job.repo.Owner, job.repo.Name, pr.Number)
		if err != nil {
			e.event(ctx, "warn", subject, "review.former_dismiss_failed",
				fmt.Sprintf("could not list the reviews of the former identity %s: %v", id.Name, err), nil)
			continue
		}
		if !complete { // its latest reviews may be among the ones left out
			e.event(ctx, "warn", subject, "review.former_dismiss_failed",
				fmt.Sprintf("the list of the PR's reviews is incomplete (%d read, GitHub has more): the reviews of the former identity %s stay as they are",
					len(reviews), id.Name), map[string]any{"identity": id.Name, "reviews_read": len(reviews)})
			continue
		}
		for _, rv := range reviews {
			if !github.IsAccount(rv.AuthorLogin, rv.AuthorType, id.Login, app) {
				continue
			}
			state := strings.ToUpper(strings.TrimSpace(rv.State))
			if !(state == "CHANGES_REQUESTED" && staleCR) && !(state == "APPROVED" && approvals) {
				continue
			}
			data := map[string]any{"review_id": rv.DatabaseID, "state": state, "identity": id.Name, "superseded_by": res.ReviewID}
			err := gh.DismissReview(ctx, job.repo.Owner, job.repo.Name, pr.Number, rv.DatabaseID, fmt.Sprintf(FormerDismissMessage, textx.ShortSHA(target), cur))
			if err != nil {
				e.event(ctx, "warn", subject, "review.former_dismiss_failed",
					fmt.Sprintf("could not dismiss %s review %d by %s: %v", state, rv.DatabaseID, id.Login, err), data)
				continue
			}
			e.event(ctx, "info", subject, "review.former_dismissed",
				fmt.Sprintf("dismissed %s review %d by the former identity %s (superseded by review %d as %s)", state, rv.DatabaseID, id.Login, res.ReviewID, cur), data)
		}
	}
}

// kvPRFormerStays holds, for the PR and the former identity name, that the
// engine read the PR's reviews for a change request of that identity still
// standing: "stays" when it said so (formerChangeRequestStays), "clear" when
// none stands. A former identity posts no more reviews, so a complete read
// decides it for good and later rounds read nothing.
func kvPRFormerStays(prID int64, name string) string {
	return fmt.Sprintf("pr.%d.former_stays.%s", prID, name)
}

// formerChangeRequestStays says, once for the PR and the former identity id
// ([[identity]] former: no key, so nothing it left can be dismissed), when
// its latest review that counts (not a comment) is a CHANGES_REQUESTED one:
// GitHub keeps the PR's review decision at "changes requested" while that
// review stands, whatever the current identity posts, until someone with
// write access dismisses it, so the round's event names it. The PR's reviews
// are read with the PR's current identity's client (a former identity has
// none); a list that cannot be read or is incomplete says nothing, and is
// read again by the next round.
func (e *Engine) formerChangeRequestStays(ctx context.Context, job *roundJob, pr store.PR, id config.Identity) {
	key := kvPRFormerStays(pr.ID, id.Name)
	if _, done := e.getKV(ctx, key); done {
		return
	}
	gh := e.gh(pr.Identity)
	if gh == nil {
		return
	}
	reviews, complete, err := gh.AllReviews(ctx, job.repo.Owner, job.repo.Name, pr.Number)
	if err != nil || !complete {
		e.log.Debug("former identity: the PR's reviews are not read in full", "pr", pr.ID, "identity", id.Name, "complete", complete, "err", err)
		return
	}
	rv, ok := latestStandingReview(reviews, id)
	if !ok || strings.ToUpper(strings.TrimSpace(rv.State)) != "CHANGES_REQUESTED" {
		e.setKV(ctx, key, "clear")
		return
	}
	e.event(ctx, "warn", prSubject(job.repo, pr.Number), "review.former_changes_requested_stays",
		fmt.Sprintf("the CHANGES_REQUESTED review %d of the former identity %s (%s) stays on the PR: it has no key to dismiss it with, so GitHub keeps "+
			"the PR's review decision at changes requested, whatever %s posts, until someone with write access dismisses it (Dismiss review, in the PR's page)",
			rv.DatabaseID, id.Name, id.Login, e.reviewerLogin(pr.Identity)),
		map[string]any{"identity": id.Name, "login": id.Login, "review_id": rv.DatabaseID, "state": "CHANGES_REQUESTED"})
	e.setKV(ctx, key, "stays")
}

// latestStandingReview is the latest review of reviews (oldest first) by the
// account of identity id that counts toward a reviewer's standing on
// GitHub: any but a comment or a pending one, which change nothing of it (a
// dismissed review shows as DISMISSED); false when it has none.
func latestStandingReview(reviews []github.Review, id config.Identity) (github.Review, bool) {
	app := id.Kind == "app"
	var last github.Review
	var found bool
	for _, rv := range reviews {
		if !github.IsAccount(rv.AuthorLogin, rv.AuthorType, id.Login, app) {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(rv.State)) {
		case "COMMENTED", "PENDING":
			continue
		}
		last, found = rv, true
	}
	return last, found
}

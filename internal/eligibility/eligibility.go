// Package eligibility is magnum's pure decision logic: which pull requests a
// watch picks up (Classify), when a picked-up PR may start its next review
// round (Throttle), whether the daemon is inside its quiet hours (QuietHours)
// and which rounds they hold (QuietHoursHold).
//
// Nothing here does I/O, reads the clock or touches the store. Callers build a
// PRFacts from their rows, pass the current time explicitly, and persist or act
// on the returned decision.
package eligibility

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// PRFacts is the snapshot of one pull request that the decisions need. Zero
// time values mean "unknown" or "never".
type PRFacts struct {
	Number int
	// Repo is the repository's name without owner ("" = unknown, never a
	// manual repository): manual_repos.
	Repo        string
	AuthorLogin string // GraphQL or REST form; a trailing "[bot]" is understood
	AuthorIsBot bool   // GraphQL __typename == "Bot"
	// AllowedBot: the author is a bot allow_bot_authors lists (the
	// watch's or its repository's [[repo]] block's; the engine sets it from
	// config.AllowsBotAuthor), so skip_bot_authors lets its PR through.
	AllowedBot  bool
	IsDraft     bool
	IsCrossRepo bool // opened from a fork
	// AuthorAssociation is GitHub's authorAssociation of the author with the
	// repository (OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, …); "" = unknown.
	AuthorAssociation string
	Labels            []string

	HeadSHA     string // informational; no rule reads it
	ReviewedSHA string // "" until a round has been verified; selects first review vs re-review, and a draft the watch follows
	State       string // informational; no rule reads it

	HeadChangedAt time.Time // when the head last moved (the last push)
	// PushTimes are the PR's recent head changes (any order): Throttle
	// counts the ones within BurstWindow of the latest for the burst quiet
	// period.
	PushTimes          []time.Time
	PendingSince       time.Time // when the PR started waiting for a re-review
	LastRoundStartedAt time.Time
	RoundsToday        int // automatic rounds started on the current local day

	// RequestedAt is when a review request (or the PR's move from draft to
	// ready for review) arrived that no round has started for yet; zero =
	// none. Throttle then holds the PR only for the request debounce.
	RequestedAt time.Time
	// Requested: a review request for magnum (not a draft's move to ready
	// for review) arrived that no round has started for yet. Classify lets a
	// draft with one through include_drafts = false: the request makes it
	// eligible for the round it starts. Once that round posted a review
	// (ReviewedSHA), include_reviewed_drafts lets its later pushes through;
	// without one, or with the key off, a later push is skipped again unless
	// a newer request arrives.
	Requested bool
	// RepliedAt is the latest reply on magnum's review its judge has not
	// re-decided, on a head magnum reviewed (no push since); zero = none.
	// Throttle then holds the PR only for the reply debounce and the reply
	// interval since ReplyRoundAt, the start of the last round such replies
	// started on that head (zero = none).
	RepliedAt    time.Time
	ReplyRoundAt time.Time
	// CIRedAt is when a check of the head magnum reviewed (no push since)
	// last failed after the judge of that review was prompted, while the
	// judge check of that red CI is due (a CI follow-up); zero = none.
	// Throttle then holds the PR only for its snooze: CI has finished, and
	// no code changed.
	CIRedAt time.Time
	// CompleteAt is when the completion of magnum's clean review of the head
	// it reviewed (no push since), which went without some reviewers'
	// reports, was queued; zero = none is due. Throttle then holds the PR
	// only for its snooze, as for CIRedAt: no code changed.
	CompleteAt time.Time
	// LateAt is when the judge's late result for the PR's head landed: the
	// review it posted after its round ended without its result, which the
	// next round adopts, prompting nothing; zero = none. Throttle then
	// holds the PR only for its snooze, as for CIRedAt.
	LateAt time.Time
	// FallbackAt is when a round of the PR was refused by its judge's
	// provider, while the judge of another kind that takes over has not
	// reviewed the PR since; zero = none. Throttle then holds the PR for its
	// snooze and for the quiet period of a push after that time alone.
	FallbackAt time.Time

	// Own: the PR's author is one of the operator's own logins
	// (config.SelfLogins, the board's "mine"): include_own = false skips it
	// and its re-review waits OwnMinRereviewInterval.
	Own bool
	// SnoozedUntil is when the PR's snooze (`magnum snooze`) ends: until
	// then no automatic round starts, while a request or a forced round
	// still does. Zero (or a time that has passed) = not snoozed.
	SnoozedUntil time.Time

	// The unreviewed delta (ReviewedSHA...HeadSHA) for the re-review
	// threshold. DeltaKnown is false when it was not measured, or a file of
	// it had no complete patch: the threshold then never holds the PR.
	DeltaKnown      bool
	DeltaLines      int       // changed lines the trivial-delta classifier counts as code
	DeltaAddedFiles int       // files added (or renamed, copied) since the review
	DeltaSince      time.Time // the first push the review does not cover
	// DeltaReadable: the delta was measured and every file of it was read
	// in full or is a modified binary file, counted as 0 lines (what a delta
	// check needs; DeltaKnown is false with such a file).
	DeltaReadable bool

	Forced bool // manual `magnum review`: Throttle lets it through
	Muted  bool // automation stopped for this PR: Classify rejects it
	Pinned bool // slot/session hold; informational, neither decision reads it
}

// ReasonMuted is Classify's Reason for a muted PR, the skip reason magnum's
// registry keeps for a PR ineligible for its mute alone (`magnum ignore`
// keeps its own, the engine's SkipIgnored).
const ReasonMuted = "muted"

// Decision is Classify's verdict.
type Decision struct {
	Eligible bool
	Reason   string // why the PR is ineligible, in words that name the config key; empty when eligible
}

// Classify applies the watch's filters to a PR. It looks at Muted, the
// repository (manual_repos), the author (bots, skip_authors, own), Labels,
// IsDraft (unless Requested, or ReviewedSHA is set and the watch follows
// reviewed drafts: config.Watch.DraftSkipped), IsCrossRepo and the author's association
// (skip_departed_authors, a person's only), in that order, and reports the
// first rule that rejects the PR. A bot allow_bot_authors lists
// (AllowedBot) passes the bot rule and meets the others as a person would,
// skip_authors first, except the association: an App's is NONE whatever its
// installation may write, so it says nothing about a bot leaving.
//
// Forced is deliberately not consulted: the filters describe what the daemon
// picks up on its own, and whether a manual request overrides them is the
// caller's decision.
func Classify(w config.Watch, f PRFacts) Decision {
	switch {
	case f.Muted:
		return reject(ReasonMuted)
	case w.ManualRepo(f.Repo):
		return reject("manual repository (manual_repos)")
	case w.BotsSkipped() && isBot(f) && !f.AllowedBot:
		return reject("bot author")
	case authorSkipped(w.SkipAuthors, f.AuthorLogin):
		return reject(fmt.Sprintf("author %q is in skip_authors", f.AuthorLogin))
	}
	for _, label := range f.Labels {
		if containsExact(w.SkipLabels, label) {
			return reject(fmt.Sprintf("label %q is in skip_labels", label))
		}
	}
	switch {
	case f.IsDraft && w.DraftSkipped(f.ReviewedSHA != "") && !f.Requested:
		return reject("draft PR (include_drafts = false)")
	case !w.OwnIncluded() && f.Own:
		return reject("own PR (include_own = false)")
	case f.IsCrossRepo && w.CrossRepoSkipped():
		return reject("cross-repository PR (skip_cross_repository = true)")
	case !f.IsCrossRepo && !isBot(f) && w.DepartedAuthorsSkipped() && departed(f.AuthorAssociation):
		return reject(fmt.Sprintf("author %s left %s: no longer a member or collaborator (skip_departed_authors = true)",
			cmpOr(f.AuthorLogin, "ghost"), cmpOr(w.Owner, "the repository")))
	}
	return Decision{Eligible: true}
}

// departed reports an author association that has no access to the
// repository now. A branch of the repository needs write access, so its
// author had it once: CONTRIBUTOR and the like mean they lost it (left the
// organization, or were removed as a collaborator). "" (not fetched yet) is
// never departed. A bot's association is never read: an App is no owner,
// member or collaborator (GitHub says NONE) while its installation writes.
func departed(assoc string) bool {
	switch strings.ToUpper(strings.TrimSpace(assoc)) {
	case "", "OWNER", "MEMBER", "COLLABORATOR":
		return false
	}
	return true
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func reject(reason string) Decision { return Decision{Reason: reason} }

const botSuffix = "[bot]"

func isBot(f PRFacts) bool {
	return f.AuthorIsBot || strings.HasSuffix(strings.ToLower(f.AuthorLogin), botSuffix)
}

// authorSkipped matches login against skip_authors case-insensitively, ignoring
// a trailing "[bot]" on either side (GraphQL says "dependabot", REST says
// "dependabot[bot]"). Blank entries match nothing.
func authorSkipped(skip []string, login string) bool {
	login = normalizeLogin(login)
	if login == "" {
		return false
	}
	for _, s := range skip {
		if s = normalizeLogin(s); s != "" && s == login {
			return true
		}
	}
	return false
}

func normalizeLogin(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.TrimSuffix(s, botSuffix)
}

func containsExact(list []string, s string) bool {
	return slices.Contains(list, s)
}

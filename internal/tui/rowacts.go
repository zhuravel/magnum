package tui

// The row actions the PR board, the status dashboard and the picker share:
// one table of what each key does to the selected row, one predicate that
// says, before anything is asked, why an action cannot run on a row, the y/N
// question that says what y will do, and the menu entries, the card's
// actions and the key hints, all built from that table. A screen only says
// what it knows of its row (actRow).

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/zhuravel/magnum/internal/textx"
)

// rowAct is an action on the selected row's PR (or, for pin, unpin and
// release, on an empty slot).
type rowAct int

const (
	actReview rowAct = iota
	actFresh
	actSimplify
	actAbort
	actIgnore
	actApprove
	actRequestChanges
	actOpen
	actBrowser
	actTracker
	actPin
	actUnpin
	actRelease
	actMute
	actUnmute
	actUnapprove
	actSnooze
	actFix
	actFixOff
	actWhiteboard
	actStar
	actFixDone
	actMergeParent
	actStaging
	actFixCI
	actHeldEdit
)

// boardSnooze is how long the board's z snoozes a PR.
const boardSnooze = 2 * time.Hour

// rowActDef is a row action's key and words.
type rowActDef struct {
	key   string // the key on the board and the dashboard
	label string // its entry in the menu and on the card
	hint  string // its word in the key hints
	what  string // its name while it runs, in its flash and in "… cancelled"
}

var rowActDefs = [...]rowActDef{
	actReview:         {"r", "review", "review", "review"},
	actFresh:          {"R", "fresh review", "fresh", "fresh review"},
	actSimplify:       {"i", "simplify review", "simplify", "simplify review"},
	actAbort:          {"K", "kill review", "kill", "abort"},
	actIgnore:         {"I", "ignore", "ignore", "ignore"},
	actApprove:        {"A", "approve", "approve", "approve"},
	actRequestChanges: {"C", "request changes", "changes", "request changes"},
	actOpen:           {"o", "open pane", "open", "open"},
	actBrowser:        {"b", "browser", "browser", "browser"},
	actTracker:        {"t", "tracker", "tracker", "tracker"},
	actPin:            {"p", "pin", "pin", "pin"},
	actUnpin:          {"u", "unpin", "unpin", "unpin"},
	actRelease:        {"x", "release", "release", "release"},
	actMute:           {"M", "mute", "mute", "mute"},
	actUnmute:         {"U", "unmute", "unmute", "unmute"},
	actUnapprove:      {"D", "withdraw approval", "withdraw", "unapprove"},
	actSnooze:         {"z", "snooze 2h", "snooze", "snooze"},
	actFix:            {"f", "fix findings", "fix", "fix"},
	actFixOff:         {"F", "fix off", "fix off", "fix --off"},
	actWhiteboard:     {"w", "open whiteboard", "whiteboard", "whiteboard --open"},
	actStar:           {"*", "star", "star", "star"},
	actFixDone:        {"d", "fixer's calls done", "done", "fix --done"},
	actMergeParent:    {"P", "merge parent", "parent", "merge-parent"},
	actStaging:        {"E", "deploy to staging", "staging", "staging deploy"},
	actFixCI:          {"c", "fix CI", "fix CI", "fix --ci"},
	actHeldEdit:       {"T", "edit held review", "edit", "edit held review"},
}

// The actions each screen offers, in the order its menu (and the card) lists
// them. The whiteboard and the star are the board's alone: the dashboard's w
// shows and hides the manual worktrees, as its t switches to the board, and
// a star orders the board's rows, not the dashboard's queue.
var (
	boardActs = []rowAct{actReview, actFresh, actSimplify, actFix, actFixCI, actFixOff, actFixDone, actMergeParent, actHeldEdit, actStaging, actAbort, actIgnore,
		actApprove, actRequestChanges, actUnapprove, actOpen, actBrowser, actTracker, actWhiteboard, actPin, actUnpin, actStar, actRelease, actMute,
		actUnmute, actSnooze}
	dashActs = []rowAct{actReview, actFresh, actSimplify, actFix, actFixCI, actFixOff, actMergeParent, actStaging, actAbort, actIgnore,
		actOpen, actBrowser, actPin, actUnpin, actRelease, actMute, actUnmute}
)

// rowActFor is the action key k runs among acts.
func rowActFor(acts []rowAct, k string) (rowAct, bool) {
	for _, a := range acts {
		if rowActDefs[a].key == k {
			return a, true
		}
	}
	return 0, false
}

// The PR states a round is in: running, waiting in line, paused mid-way, and
// the states of a PR magnum is done with.
var (
	runningStates = []string{"claiming", "reviewing", "verifying"}
	queuedStates  = []string{"queued", "rereview_pending"}
	endedStates   = []string{"closed", "releasing", "released"}
)

// actRow is what the row actions know of the selected row, whichever screen
// lists it. A fact a screen does not know stays at its zero value with its
// known flag false: the predicate refuses only on what it knows, and the
// daemon decides the rest.
type actRow struct {
	ok    bool   // a row is selected
	ref   string // the PR actions receive; "" when the row names none
	slot  string // an empty slot's name: pin, unpin and release act on it
	label string // the PR (or "slot <name>") as a question names it
	none  string // why a row naming no PR offers no PR action

	state   string // magnum's state (normState, flags cut); "" = unknown
	ghState string // GitHub's state, upper case: OPEN, CLOSED, MERGED; "" = unknown (open)
	head    string // the head commit; "" = unknown
	// reviewed is the head magnum reviewed last; "" when never or unknown.
	reviewed string
	facts    string // what the review question says about the PR
	// replies counts the replies on magnum's review its judge has not
	// re-decided yet; 0 when there are none or the screen does not know
	// (only the board and the factory screen do).
	replies int
	// findings is what magnum's latest review concluded (nil: magnum has not
	// reviewed the PR); verdicts says the screen knows it, so A and C apply.
	findings *FindingsInfo
	verdicts bool
	// needsMe is what GitHub blocks the PR on from the operator
	// (PRBoardRow.NeedsMe; "" = nothing, or the screen does not know), and
	// approveAs whom A then approves as (nil: the watch names no
	// auto_approve_as, so only an approval by hand counts).
	needsMe   string
	approveAs *ApproveAs
	// auto is the approval magnum posted as the operator that stands on the
	// PR (nil: none); autoKnown says the screen knows it, so D applies.
	auto                 *AutoApproval
	autoKnown            bool
	url, issue, issueURL string

	pinned, pinKnown                bool
	starred                         bool // the operator starred the PR (only the board offers *)
	muted, mutedKnown               bool
	inSlot, slotKnown               bool // the PR holds a slot
	mergedUnreviewed, flagDismissed bool

	// hold is the hold a slot guard persisted on the PR's slot, holdSlot the
	// slot's name (PRBoardRow.SlotHold and Slot; "" when the slot holds
	// nothing or the screen does not know: only the board does). u hands the
	// slot back when the hold is one a HEAD acknowledges (ackHold), and x says so.
	hold, holdSlot string

	// snoozedUntil is when the PR's snooze ends (zero: not snoozed, or the
	// screen does not know: only the board offers z); now is the screen's
	// clock when it built the row, which z's question counts from.
	snoozedUntil, now time.Time
	// releaseAfter is when the close grace of a closed PR ends (zero: none,
	// or the screen does not know); x waits for it as the daemon does.
	releaseAfter time.Time
	// flag is the PR's Codex flag in one cell (PRBoardRow.CodexFlag; "": not
	// flagged, a fallback judge reviews it, or the screen does not know):
	// the review keys refuse it, as `magnum review` does. judgeNote names
	// that fallback judge (PRBoardRow.JudgeNote), which the review's
	// question says.
	flag, judgeNote string
	// fixOff is the PR's opt-out of autofix (PRBoardRow.FixOff, PRRow.FixOff;
	// false: not switched out, or the screen does not know), which F
	// toggles; fixLoop says the PR has a fix loop in either phase
	// (PRBoardRow.FixLoop, PRRow.FixLoop), which K aborts although the PR
	// stays reviewed while its fixer works. A fixer at work with no loop (a
	// prompt of yours: PRBoardRow.Fixing without FixLoop) is none.
	// fixUnread says the PR's fix loop record cannot be read
	// (PRBoardRow.FixUnread; false: it reads, or the screen does not know),
	// which K stops too, as `magnum abort` reaches the factory's stop of a
	// loop record that does not read (the CLI's factoryLoopTarget); it is no
	// loop at work, so P and c do not refuse on it.
	fixOff, fixLoop, fixUnread bool
	// fixer is the login the PR's fixer pushes and replies as
	// (PRBoardRow.Fixer, PRRow.Fixer; "" when the screen does not know),
	// which f's question names.
	fixer string
	// own says the PR's author is one of the self logins, author its
	// login; ownKnown says the screen knows (only the board does), so c
	// refuses another's PR at once. The daemon decides the rest of a CI
	// fix: what failed, the base, the cap.
	own, ownKnown bool
	author        string
	// manual says the PR's repository is in its watch's manual_repos
	// (PRBoardRow.Manual; false: it is not, or the screen does not know:
	// only the board does): f on your own PR there with no review of
	// magnum's at its head leaves the daemon to decide (the factory answers
	// its other reviewers without magnum's review).
	manual bool
	// attentionKind is why the PR needs attention (PRBoardRow.AttentionKind;
	// "" when it does not, or the screen does not know: only the board
	// does), which d checks: only the fixer's calls (kind fix) are yours to
	// mark done, and the daemon decides the rest.
	attentionKind string
	// seen is the digest of the PR's stored error as the screen read it, or
	// of kept where magnum's row holds no attention (PRBoardRow.AttentionSum,
	// FactoryPRFacts.AttentionSum; "" when it has none, or the screen does
	// not know), which d sends as the attention you saw.
	seen string
	// kept is the attention the factory's loop of the PR kept for you itself
	// (PRBoardRow.KeptAttention, FactoryPR.KeptAttention; "" for none, or
	// when the screen does not know), which magnum's row does not hold: d
	// takes it whatever magnum's state of the PR, its question names it, and
	// the factory lifts it.
	kept string
	// whiteboard is the head the PR's whiteboard describes
	// (PRBoardRow.Whiteboard; "" when it has none, or the screen does not
	// know: only the board offers w), which w's question names.
	whiteboard string
	// restores says o restores the PR in a slot (PRBoardRow.OpenRestores:
	// the role it opens has no live pane and a parked session of its own or,
	// when its session is gone, of another role; false when it focuses one, or
	// the screen does not know: only the board does), so o asks first, naming
	// openHold, how long the restore holds the PR (PRBoardRow.OpenHold).
	restores bool
	openHold time.Duration
	// heldReview is the scope of the strict review magnum holds for you on
	// the PR, heldHead the head it reviews (PRBoardRow.HeldReview and
	// HeldReviewHead; "" for none, or when the screen does not know: only
	// the board does): P posts it, bound to heldHead, and T edits it.
	heldReview, heldHead string
	// stagings is where the PR stands on its repository's staging envs
	// (PRBoardRow.Stagings, PRRow.Stagings; nil for a repository without
	// any, or when the screen does not know), which E's chooser lists.
	stagings []StagingInfo

	// keys are the screen's keys where they differ from rowActDefs (the
	// picker's); an action missing from it there has no key.
	keys map[rowAct]string
}

// key is the key that runs a on the row's screen; "" when it has none.
func (r actRow) key(a rowAct) string {
	if r.keys != nil {
		return r.keys[a]
	}
	return rowActDefs[a].key
}

// manualUnreviewed reports that r is your own PR of a manual repository
// whose head magnum has not reviewed (no review, or one of an older head
// that the head kept no verdict of): f's fix answers its other reviewers
// alone, and the daemon decides whether one waits.
func (r actRow) manualUnreviewed() bool {
	f := r.findings
	return r.manual && r.ownKnown && r.own &&
		(f == nil || f.SHA != "" && r.head != "" && !sameSHA(r.head, f.SHA) && !sameSHA(r.head, r.reviewed))
}

// repliesNow reports that r (the review key's row) has replies waiting for
// the judge on a head magnum reviewed, with no round in flight or over: the
// review key then has the judge alone re-decide them (a reply round) instead
// of an ordinary forced review. The daemon decides the same from the
// registry, so a head that moved meanwhile gets an ordinary round.
func (r actRow) repliesNow() bool {
	return r.replies > 0 && sameSHA(r.head, r.reviewed) && !r.merged() && !r.closed() && !r.running() && !r.ended()
}

// The holds `magnum unpin` acknowledges by taking the slot folder's HEAD as
// the checkout magnum expects (slots.HoldHeadDrift, slots.HoldUnpushed): the
// screens cannot import the slots package.
const (
	holdHeadDrift = "head_drift"
	holdUnpushed  = "unpushed_commits"
)

// ackHold is the hold of the row's slot that u acknowledges, "" when the slot
// holds none or a hold no HEAD acknowledges (a person's changes come back at
// the next guard).
func (r actRow) ackHold() string {
	if r.holdSlot != "" && (r.hold == holdHeadDrift || r.hold == holdUnpushed) {
		return r.hold
	}
	return ""
}

// target is what the action receives: the PR, else the empty slot.
func (r actRow) target() string {
	if r.ref != "" {
		return r.ref
	}
	return r.slot
}

func (r actRow) merged() bool { return r.ghState == "MERGED" }
func (r actRow) closed() bool { return r.ghState == "CLOSED" }

// ghWord is "merged" or "closed" for a PR GitHub no longer lists as open.
func (r actRow) ghWord() string { return strings.ToLower(r.ghState) }

// snoozed reports whether the row's snooze still holds.
func (r actRow) snoozed() bool { return r.snoozedUntil.After(r.now) }

func (r actRow) running() bool { return slices.Contains(runningStates, r.state) }
func (r actRow) queued() bool  { return slices.Contains(queuedStates, r.state) }
func (r actRow) paused() bool  { return r.state == "paused" }
func (r actRow) ended() bool   { return slices.Contains(endedStates, r.state) }
func (r actRow) ignored() bool { return r.state == "ignored" }

// asOperator reports whether A approves the row as the operator's own
// account: GitHub blocks the PR on their approval and the watch names one.
func (r actRow) asOperator() bool { return r.needsMe != "" && r.approveAs != nil }

// onlyYourApproval says that only the operator's approval by hand counts on
// a row that needs it when the watch names no auto_approve_as (A's refusal
// and the card's line); browser is the key that opens the PR ("" = none).
func onlyYourApproval(browser string) string {
	if browser == "" {
		return "GitHub counts only your approval: approve it on GitHub"
	}
	return "GitHub counts only your approval: " + browser + " opens the PR"
}

// verdictHead is the commit A and C post on: the reviewed head, which can be
// past the commit of magnum's last posted review when that head kept its
// verdict (a push that only merged the base), else that review's commit
// ("" when neither is known).
func (r actRow) verdictHead() string {
	if r.head != "" && sameSHA(r.head, r.reviewed) {
		return r.head
	}
	if r.findings != nil {
		return r.findings.SHA
	}
	return ""
}

// orKey is note with the key that runs a on the row's screen, or "" when the
// screen has no key for it ("; K kills it").
func (r actRow) orKey(a rowAct, note string) string {
	k := r.key(a)
	if k == "" {
		return ""
	}
	return strings.ReplaceAll(note, "%k", k)
}

// missing says why a cannot run on the row before anything else does:
// nothing selected, or a row that names no PR for an action that needs one.
func (r actRow) missing(a rowAct) string {
	switch {
	case !r.ok:
		return "nothing selected"
	case r.ref != "":
		return ""
	case a == actBrowser:
		return "" // the URL decides
	case r.slot != "" && (a == actPin || a == actUnpin || a == actRelease):
		return ""
	}
	return cmp.Or(r.none, "this row names no PR")
}

// actionRefusal says why a cannot run on the row r, "" when it can. The
// screens check it before asking anything, so a y/N question is only ever
// put for an action that will run; the menus dim and the card leaves out
// what it refuses.
func actionRefusal(a rowAct, r actRow) string {
	if why := r.missing(a); why != "" {
		return why
	}
	l := r.label
	switch a {
	case actReview, actFresh, actSimplify:
		switch {
		case r.flag != "":
			return l + ": " + r.flag + " (`magnum codex-flag clear` lifts it)"
		case r.closed():
			return l + " was closed without merging: only open or merged PRs are reviewed"
		case r.merged() && sameSHA(r.head, r.reviewed):
			return l + ": its merged head " + textx.ShortSHA(r.head) + " was already reviewed"
		case !r.merged() && r.ended():
			return l + " is " + r.state + ": only open or merged PRs are reviewed"
		case r.running():
			return l + ": round in progress (" + stateLabel(r.state) + ")" + r.orKey(actAbort, "; %k kills it")
		}
	case actAbort:
		if r.state != "" && !r.running() && !r.queued() && !r.paused() && !r.fixLoop && !r.fixUnread {
			return "no review of " + l + " is running or queued (" + stateLabel(r.state) + ")"
		}
	case actIgnore:
		switch {
		case r.ignored():
			return l + " is already ignored" + r.orKey(actUnmute, " (%k stops ignoring it)")
		case r.merged() && !r.running() && !r.queued() && !r.paused():
			return l + " is merged: nothing to ignore"
		}
	// The daemon decides the rest of a merge of the parent: whose PR it
	// is, its fixer App, its base and whether the head lacks its tip.
	case actMergeParent:
		switch {
		case r.heldReview != "": // P posts the held review (held_review.go); the daemon decides the rest
			if r.running() {
				return l + ": round in progress (" + stateLabel(r.state) + ")"
			}
		case r.merged() || r.closed() || r.ended():
			return l + " is " + cmp.Or(r.ghWord(), r.state) + ": nothing to merge"
		case r.running():
			return l + ": round in progress (" + stateLabel(r.state) + ")" + r.orKey(actAbort, "; %k kills it")
		case r.fixLoop:
			return l + ": a fix loop works on it" + r.orKey(actAbort, "; %k stops it")
		}
	// The daemon decides the rest: whose PR it is, a loop already running,
	// the slot, and, for a review that found nothing, whether another
	// reviewer's thread or comment waits for an answer (spec 96).
	// The daemon decides the rest of a CI fix (fix_ci.go): a required check
	// that failed at the head (talkable's dispatched run is outside the
	// rollup the board reads), the base, the cap, the review's work.
	case actHeldEdit:
		if r.heldReview == "" {
			return "magnum holds no review of " + l + ": T edits a held strict review with its judge"
		}
	case actFixCI:
		switch {
		case r.ownKnown && !r.own:
			return l + " is " + cmp.Or(r.author, "someone else") + "'s, not yours: magnum fixes the CI of your own PRs alone"
		case r.merged() || r.closed() || r.ended():
			return l + " is " + cmp.Or(r.ghWord(), r.state) + ": nothing to fix"
		case r.running():
			return l + ": round in progress (" + stateLabel(r.state) + ")" + r.orKey(actAbort, "; %k kills it")
		case r.fixLoop:
			return l + ": a fix loop works on it" + r.orKey(actAbort, "; %k stops it")
		}
	case actFix:
		// Your own PR of a manual repository: with no review of magnum's at
		// its head the factory answers its other reviewers alone, and the
		// daemon decides whether one waits.
		manual := r.manual && r.ownKnown && r.own
		switch f := r.findings; {
		case !r.verdicts:
		case f == nil && !manual:
			return "magnum has not reviewed this PR: nothing to fix"
		case r.merged() || r.closed() || r.ended():
			return l + " is " + cmp.Or(r.ghWord(), r.state) + ": nothing to fix"
		// A reviewed head the review is not on kept its verdict (a push that
		// only merged the base, a round that only replied): the daemon
		// decides whether the review stood.
		case !manual && f.SHA != "" && r.head != "" && !sameSHA(r.head, f.SHA) && !sameSHA(r.head, r.reviewed):
			return l + ": the head moved since magnum reviewed " + textx.ShortSHA(f.SHA) + r.orKey(actReview, ": review again first (%k)")
		case r.running():
			return l + ": round in progress (" + stateLabel(r.state) + ")" + r.orKey(actAbort, "; %k kills it")
		}
	case actApprove, actRequestChanges:
		verb := map[bool]string{true: "approve on", false: "request changes on"}[a == actApprove]
		f := r.findings
		switch {
		case !r.verdicts:
		case f == nil:
			return "magnum has not reviewed this PR: nothing to " + verb
		case r.merged() || r.closed() || r.ended():
			return l + " is " + cmp.Or(r.ghWord(), r.state) + ": nothing to " + verb
		// A reviewed head the review is not on kept its verdict (a push that
		// only merged the base): the daemon posts the verdict on it.
		case f.SHA != "" && r.head != "" && !sameSHA(r.head, f.SHA) && !sameSHA(r.head, r.reviewed):
			return l + ": the head moved since magnum reviewed " + textx.ShortSHA(f.SHA) + r.orKey(actReview, ": review again first (%k)")
		case a != actApprove || r.needsMe == "": // the PR's posting identity's verdict
		case r.approveAs == nil:
			return onlyYourApproval(r.key(actBrowser))
		case r.approveAs.Refusal != "":
			return l + " is not approved as " + r.approveAs.Login + ": " + r.approveAs.Refusal
		}
	case actUnapprove:
		switch {
		case r.merged() || r.closed():
			return l + " is " + r.ghWord() + ": no approval to withdraw"
		case r.autoKnown && r.auto == nil:
			return "magnum has no approval standing as you on " + l
		}
	case actBrowser:
		if r.url == "" {
			return "no PR URL for " + strings.TrimPrefix(l, "slot ")
		}
	case actTracker:
		if r.issueURL == "" {
			return "the title names no issue: [board] trackers lists the issue keys and their URLs"
		}
	case actPin:
		if r.pinKnown && r.pinned {
			return l + " is already pinned"
		}
	case actUnpin: // a hold the HEAD acknowledges is a reason to unpin too
		if r.pinKnown && !r.pinned && r.ackHold() == "" {
			return l + " is not pinned"
		}
	case actRelease: // the release skips what cleanup's plan skips: a round in flight or paused, a close grace
		switch {
		case r.pinKnown && r.pinned:
			return l + " is pinned: unpin first" + r.orKey(actUnpin, " (%k)")
		case r.ref != "" && r.slotKnown && !r.inSlot:
			return l + " holds no slot: nothing to release"
		case r.ackHold() != "": // the plan skips a held slot with no word
			return l + ": slot " + r.holdSlot + " is held: " + r.hold + r.orKey(actUnpin, ", acknowledge it with %k")
		case r.running():
			return l + ": round in progress (" + stateLabel(r.state) + "): no slot is released under a round" + r.orKey(actAbort, "; %k kills it")
		case r.paused():
			return l + ": its paused round keeps the slot" + r.orKey(actAbort, "; %k kills it")
		case r.state == "closed" && r.releaseAfter.After(r.now):
			return l + " is in its close grace: magnum releases its slot in " + HumanDuration(r.releaseAfter.Sub(r.now))
		}
	case actMute:
		switch act, state := muteActFor(r.ghState, r.mergedUnreviewed, r.flagDismissed); {
		case act == muteNothing:
			return nothingToMute(l, state)
		case act == muteAsk && r.mutedKnown && r.muted:
			return l + " is already muted" + r.orKey(actUnmute, " (%k unmutes it)")
		}
	case actUnmute:
		switch {
		case (r.merged() || r.closed()) && !r.flagDismissed:
			return l + " is " + r.ghWord() + ": nothing to unmute"
		case !r.merged() && !r.closed() && r.mutedKnown && !r.muted && !r.ignored():
			return l + " is not muted"
		}
	case actSnooze: // a snooze that holds can always be lifted
		if !r.snoozed() && (r.merged() || r.closed() || r.ended()) {
			return l + " is " + cmp.Or(r.ghWord(), r.state) + ": nothing to snooze"
		}
	case actWhiteboard: // the daemon decides the rest: Whiteboard running, the session still there
		if r.whiteboard == "" {
			return "no whiteboard of " + l + " yet (magnum whiteboard writes one)"
		}
	case actFixDone:
		return fixDoneRefusal(r)
	// The daemon decides the rest: whose PR it is, its head, each env's
	// merge.
	case actStaging:
		switch {
		case len(r.stagings) == 0:
			return l + "'s repository has no staging envs ([[factory.repo.staging]] in config.toml)"
		case r.merged() || r.closed() || r.ended():
			return l + " is " + cmp.Or(r.ghWord(), r.state) + ": nothing to deploy"
		}
	}
	return ""
}

// fixDoneRefusal says why d cannot mark what the fixer left on r done: the
// PR needs nothing of you, or needs attention for something else. The
// daemon decides the rest (a cap or a failed run, an attention that changed,
// an unreviewed head, a loop that runs). An attention the factory kept
// (r.kept), which magnum's row does not hold, is the factory's to lift
// whatever magnum's state of the PR.
func fixDoneRefusal(r actRow) string {
	switch {
	case r.kept != "":
	case r.state != "" && r.state != "needs_attention":
		return r.label + " does not need you (" + stateLabel(r.state) + "): the fixer left you nothing to mark done"
	case r.attentionKind != "" && r.attentionKind != "fix":
		return r.label + " needs attention for " + r.attentionKind + ", not for what the fixer left you"
	}
	return ""
}

// actionQuestion is the y/N question before a runs on r, saying what y
// will do; "" for the actions that run at once (open of a live pane,
// browser, tracker, pin, unpin of a pin, and the star, which only the board
// reads and the same key undoes). Unpin of a slot a guard holds asks: it
// takes the slot's HEAD. Open asks when it restores the PR: it claims a slot
// and holds the PR.
func actionQuestion(a rowAct, r actRow) string {
	l := r.label
	switch a {
	case actMergeParent:
		if r.heldReview != "" {
			return heldPostQuestion(l, r.heldReview, r.heldHead)
		}
	case actHeldEdit:
		return heldEditQuestion(l, r.heldReview)
	case actOpen:
		if r.restores {
			return OpenRestoreQuestion(l, r.openHold)
		}
	case actReview, actFresh, actSimplify:
		o := reviewOptsFor(a, r)
		if o.Replies {
			return repliesQuestion(l, r.replies, joinFacts(r.facts, r.judgeNote))
		}
		if r.merged() {
			return postMergeQuestion(l, o)
		}
		facts := joinFacts(r.facts, r.judgeNote)
		if r.pinKnown && r.pinned { // the daemon unpins it (its slot's guards still hold a person's changes)
			facts = joinFacts(facts, "pinned: the review unpins it")
		}
		return reviewQuestion(l, o, facts)
	case actAbort:
		return abortQuestion(r)
	case actIgnore:
		return ignoreQuestion(r)
	case actApprove, actRequestChanges:
		var as string
		if a == actApprove && r.asOperator() {
			as = r.approveAs.Login
		}
		return verdictQuestion(l, a == actApprove, r.verdictHead(), r.findings, as, as != "" && r.needsMe == NeedsMeLift)
	case actUnapprove:
		return unapproveQuestion(l, r.auto)
	case actUnpin: // a pin goes at once; a hold takes the slot's HEAD as the checkout, so it asks
		if h := r.ackHold(); h != "" {
			what := "the " + h + " hold of slot " + r.holdSlot + " (takes its HEAD as the checkout)?"
			if r.pinKnown && r.pinned {
				return "Unpin " + l + " and acknowledge " + what
			}
			return "Acknowledge " + what
		}
	case actRelease:
		return releaseQuestion(strings.TrimPrefix(l, "slot "))
	case actMute:
		switch act, _ := muteActFor(r.ghState, r.mergedUnreviewed, r.flagDismissed); act {
		case muteDismiss:
			return dismissFlagQuestion(l)
		case muteRestore:
			return restoreFlagQuestion(l)
		}
		return muteQuestion(l, true)
	case actUnmute:
		switch {
		case r.merged() || r.closed():
			return restoreFlagQuestion(l)
		case r.ignored():
			return unmuteIgnoredQuestion(l)
		}
		return muteQuestion(l, false)
	case actFix:
		as := cmp.Or(r.fixer, "magnum's fixer")
		q, notes := "Fix the findings of "+l+" as "+as, []string(nil)
		// A review that found nothing, and in a manual repository a head
		// magnum has not reviewed, leaves the fixer the other reviewers'
		// items and a conflict with the base alone, when one of them waits
		// (the daemon looks; the board knows neither).
		switch f := r.findings; {
		case r.manualUnreviewed():
			q = "Answer the other reviewers' open threads and comments on " + l + ", and merge its base if it conflicts, as " + as
			notes = append(notes, "a manual repository: magnum has not reviewed its head")
		case f != nil && f.Counts[0]+f.Counts[1]+f.Counts[2]+f.Counts[3]+f.OpenProblems == 0:
			q = "Answer the other reviewers' open threads and comments on " + l + ", and merge its base if it conflicts, as " + as
			notes = append(notes, "magnum's review of "+textx.ShortSHA(f.SHA)+" found nothing to fix")
		}
		if r.pinKnown && r.pinned { // the daemon unpins it, as for a review (its slot's guards still hold a person's changes)
			notes = append(notes, "pinned: the fix unpins it")
		}
		if len(notes) > 0 {
			q += " (" + strings.Join(notes, "; ") + ")"
		}
		return q + "?"
	case actFixOff:
		if r.fixOff {
			return "Autofix " + l + " again?"
		}
		return "Leave " + l + "'s findings to you (no autofix)?"
	case actSnooze:
		if r.snoozed() {
			return "Lift the snooze of " + l + " (until " + untilClock(r.snoozedUntil, r.now) + "): automatic reviews start again?"
		}
		return "Snooze " + l + " for " + HumanDuration(boardSnooze) + ": no automatic review starts on it until " +
			untilClock(r.now.Add(boardSnooze), r.now) + " (" + cmp.Or(r.key(actReview), "a review") + " and review requests still run)?"
	case actWhiteboard: // the whiteboard may describe an earlier head than the PR's: say which
		return "Open the whiteboard of " + l + " (" + textx.ShortSHA(r.whiteboard) + ") in Whiteboard Desktop?"
	case actFixDone:
		if r.kept != "" { // the factory's own attention: magnum's row holds none, and stays as it is
			return "Mark what the fixer's loop left on " + l + " done (" + r.kept + "): the factory lifts the attention it kept, " +
				"no review runs?"
		}
		at := ""
		if r.head != "" {
			at = " at " + textx.ShortSHA(r.head)
		}
		return "Mark what the fixer left on " + l + " done: back to reviewed" + at + ", no review runs?"
	}
	return ""
}

// untilClock is when t comes, as the screens say it: "14:09" within a day,
// "Tue 14:09" within a week, else "Jan 2 14:09".
func untilClock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	switch ahead := t.Sub(now); {
	case ahead < 24*time.Hour:
		return t.Format("15:04")
	case ahead < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	}
	return t.Format("Jan 2 15:04")
}

// reviewOptsOf is the review variant a starts.
func reviewOptsOf(a rowAct) ReviewOpts {
	return ReviewOpts{Fresh: a == actFresh, Simplify: a == actSimplify}
}

// reviewOptsFor is the review variant a starts on the row r: the review key
// of a row with replies waiting for the judge has it alone re-decide them.
func reviewOptsFor(a rowAct, r actRow) ReviewOpts {
	if a == actReview && r.repliesNow() {
		return ReviewOpts{Replies: true}
	}
	return reviewOptsOf(a)
}

// actionLabel is a's entry in the menu and on the card for the row r: the
// review variants of a merged PR are post-merge reviews, M on a merged PR
// dismisses or restores its merged-unreviewed flag, U on an ignored PR
// stops ignoring it, r on a row with replies waiting for the judge
// re-decides them, and A on a row that needs the operator approves as them.
func actionLabel(a rowAct, r actRow) string {
	switch a {
	case actApprove:
		if r.asOperator() {
			return "approve as " + r.approveAs.Login
		}
	case actReview, actFresh:
		if r.merged() {
			return map[rowAct]string{actReview: "post-merge review", actFresh: "fresh post-merge review"}[a]
		}
		if a == actReview && r.repliesNow() {
			return "re-decide replies"
		}
	case actMute:
		switch act, _ := muteActFor(r.ghState, r.mergedUnreviewed, r.flagDismissed); act {
		case muteDismiss:
			return "dismiss merged flag"
		case muteRestore:
			return "restore merged flag"
		}
	case actUnmute:
		if r.ignored() {
			return "unmute (stop ignoring)"
		}
	case actUnpin:
		if r.ackHold() != "" {
			return "unpin / acknowledge a hold"
		}
	case actSnooze:
		if r.snoozed() {
			return "lift snooze"
		}
	case actFixOff:
		if r.fixOff {
			return "fix on"
		}
	case actMergeParent:
		if r.heldReview != "" {
			return "post held review"
		}
	case actStar:
		if r.starred {
			return "unstar"
		}
	}
	return rowActDefs[a].label
}

// actionRun is what runs a on r: its name ("review talkable#7") and the call.
// M on a merged PR whose flag a mute dismissed restores it with an unmute.
// An action it has no case for gets a call that fails (unknownAction).
func actionRun(a rowAct, r actRow) (what string, fn actionFunc) {
	target := r.target()
	if a < 0 || int(a) >= len(rowActDefs) {
		return "action " + strconv.Itoa(int(a)) + " " + target, unknownAction(a)
	}
	what = rowActDefs[a].what + " " + target
	// on calls a DashboardActions method on target.
	on := func(call func(DashboardActions, context.Context, string) (ActionResult, error)) actionFunc {
		return func(ctx context.Context, act DashboardActions) (ActionResult, error) { return call(act, ctx, target) }
	}
	switch a {
	case actReview, actFresh, actSimplify:
		o := reviewOptsFor(a, r)
		if o.Replies {
			what = "re-decide replies " + target
		}
		return what, func(ctx context.Context, act DashboardActions) (ActionResult, error) {
			return act.Review(ctx, target, o)
		}
	case actAbort:
		return what, on(DashboardActions.Abort)
	case actIgnore:
		return what, on(DashboardActions.Ignore)
	case actApprove:
		var as string
		if r.asOperator() {
			as = r.approveAs.Identity
		}
		return what, func(ctx context.Context, act DashboardActions) (ActionResult, error) {
			return act.Approve(ctx, target, as)
		}
	case actRequestChanges:
		return what, on(DashboardActions.RequestChanges)
	case actUnapprove:
		return what, on(DashboardActions.Unapprove)
	case actOpen:
		return what, on(DashboardActions.Open)
	case actBrowser, actTracker:
		url, name := r.url, r.url
		if a == actTracker {
			url, name = r.issueURL, r.issue+": "+r.issueURL
		}
		return rowActDefs[a].what, func(ctx context.Context, act DashboardActions) (ActionResult, error) {
			if err := act.OpenBrowser(ctx, url); err != nil {
				return ActionResult{}, err
			}
			return ActionResult{Text: "opened " + name}, nil
		}
	case actPin:
		return what, on(DashboardActions.Pin)
	case actUnpin:
		return what, on(DashboardActions.Unpin)
	case actRelease:
		return what, on(DashboardActions.Release)
	case actMute:
		if act, _ := muteActFor(r.ghState, r.mergedUnreviewed, r.flagDismissed); act == muteRestore {
			return rowActDefs[actUnmute].what + " " + target, on(DashboardActions.Unmute)
		}
		return what, on(DashboardActions.Mute)
	case actUnmute:
		return what, on(DashboardActions.Unmute)
	case actSnooze:
		if r.snoozed() {
			return "unsnooze " + target, on(DashboardActions.Unsnooze)
		}
		return what, func(ctx context.Context, act DashboardActions) (ActionResult, error) {
			return act.Snooze(ctx, target, boardSnooze)
		}
	case actFix:
		return what, on(DashboardActions.Fix)
	case actFixOff:
		off := !r.fixOff
		if !off {
			what = "fix --on " + target
		}
		return what, func(ctx context.Context, act DashboardActions) (ActionResult, error) {
			return act.FixOff(ctx, target, off)
		}
	case actWhiteboard:
		return what, on(DashboardActions.OpenWhiteboard)
	case actMergeParent: // the daemon's plan first (a dry run changes nothing); its question puts the merge, bound to it, behind y
		if r.heldReview != "" { // a held review: its question names the head the post binds (held_review.go)
			head := r.heldHead
			return "post held review " + target, func(ctx context.Context, act DashboardActions) (ActionResult, error) {
				return act.PostHeld(ctx, target, head)
			}
		}
		return mergeParentRun(target)
	case actHeldEdit:
		return what, on(DashboardActions.TalkHeld)
	case actFixCI: // the daemon's plan first, as for P; its question puts the CI fix, bound to it, behind y
		return fixCIRun(target)
	case actFixDone:
		seen := r.seen
		return what, func(ctx context.Context, act DashboardActions) (ActionResult, error) {
			return act.FixDone(ctx, target, seen)
		}
	case actStaging: // the screens' chooser (rowAction) picks the envs first; here every env of the row
		envs := make([]string, len(r.stagings))
		for i, s := range r.stagings {
			envs[i] = s.Env
		}
		return stagingRun(target, envs)
	case actStar:
		star := !r.starred
		if !star {
			what = "unstar " + target
		}
		return what, func(ctx context.Context, act DashboardActions) (ActionResult, error) {
			return act.Star(ctx, target, star)
		}
	}
	return what, unknownAction(a)
}

// unknownAction is the call of a row action actionRun has no case for: it
// fails, so a key never runs another action's call.
func unknownAction(a rowAct) actionFunc {
	return func(context.Context, DashboardActions) (ActionResult, error) {
		return ActionResult{}, fmt.Errorf("row action %d has no call", a)
	}
}

// rowAction runs a on the row r: a refusal flashes at once with its reason
// (nothing selected, actions unavailable or busy, then actionRefusal), an
// action with a question asks it, any other starts; started reports that.
func (b *actionBar) rowAction(a rowAct, r actRow) (cmd tea.Cmd, started bool) {
	if why := r.missing(a); why != "" {
		return b.setFlash(why, true), false
	}
	what, fn := actionRun(a, r)
	if why := b.refusal(what); why != "" {
		return b.setFlash(why, true), false
	}
	if why := actionRefusal(a, r); why != "" {
		return b.setFlash(why, true), false
	}
	if a == actStaging { // the envs first, then the daemon's plan and its y/N
		b.choose = newStagingChoice(r)
		return nil, false
	}
	if q := actionQuestion(a, r); q != "" {
		// d on a kept attention names it whole, since y lifts all it says
		b.confirm = &pendingAction{question: q, what: what, target: r.target(), fn: fn, wrap: a == actFixDone && r.kept != ""}
		return nil, false
	}
	return b.start(what, r.target(), fn)
}

// actionMenu is the menu entries of acts for the row r, dimmed where the
// action cannot run (no actions at all when avail is false).
func actionMenu(acts []rowAct, r actRow, avail bool, display map[rowAct]string) []menuItem {
	items := make([]menuItem, 0, len(acts))
	for _, a := range acts {
		k := rowActDefs[a].key
		items = append(items, menuItem{label: actionLabel(a, r), hint: cmp.Or(display[a], k), key: k,
			ok: avail && actionRefusal(a, r) == ""})
	}
	return items
}

// actionCard is the card's actions: those of acts that can run on r.
func actionCard(acts []rowAct, r actRow) []hint {
	var hs []hint
	for _, a := range acts {
		if actionRefusal(a, r) == "" {
			hs = append(hs, hint{rowActDefs[a].key, actionLabel(a, r)})
		}
	}
	return hs
}

// actionHints are the key hints of acts, in their order: pin and unpin
// listed together read "p/u pin", mute and unmute "M/U mute".
func actionHints(acts ...rowAct) []hint {
	pairs := map[rowAct]rowAct{actPin: actUnpin, actMute: actUnmute}
	var hs []hint
	for i := 0; i < len(acts); i++ {
		a := acts[i]
		d := rowActDefs[a]
		if b, ok := pairs[a]; ok && i+1 < len(acts) && acts[i+1] == b {
			hs = append(hs, hint{d.key + "/" + rowActDefs[b].key, d.hint})
			i++
			continue
		}
		hs = append(hs, hint{d.key, d.hint})
	}
	return hs
}

// withHints is hs with more appended, in a new slice.
func withHints(hs []hint, more ...[]hint) []hint {
	out := slices.Clone(hs)
	for _, m := range more {
		out = append(out, m...)
	}
	return out
}

// abortQuestion asks before K stops the row's review: one that runs or is
// paused is killed, one that waits in line is dropped before it starts.
func abortQuestion(r actRow) string {
	what := "review"
	if r.merged() {
		what = "post-merge review"
	}
	switch {
	case r.queued():
		return "Drop the queued " + what + " of " + r.label + " before it starts?"
	case r.paused():
		return "Kill the paused " + what + " of " + r.label + "?"
	}
	return "Kill the running " + what + " of " + r.label + "?"
}

// ignoreQuestion asks before I ignores the row's PR, naming what will
// happen: its review killed or dropped when one runs or waits, the mute, and
// its slot freed while it holds one (a closed PR's slot is cleanup's); a
// PR closed without merging is only muted, which keeps it ignored if
// reopened.
func ignoreQuestion(r actRow) string {
	var does []string
	switch {
	case r.running() || r.paused():
		does = append(does, "kill its review")
	case r.queued():
		does = append(does, "drop its queued review")
	}
	does = append(does, "mute it")
	if !r.ended() && !r.closed() && (r.inSlot || !r.slotKnown) && !(r.pinKnown && r.pinned) { // the daemon keeps a pinned slot
		does = append(does, "free its slot")
	}
	q := "Ignore " + r.label + ": " + andList(does)
	if r.closed() {
		q += " (closed: it stays ignored if reopened)"
	}
	return q + "?"
}

// unapproveQuestion asks before D withdraws the approval magnum posted as
// the operator on the PR ref (a; nil when the screen does not know it).
func unapproveQuestion(ref string, a *AutoApproval) string {
	what := "the approval magnum posted as you on " + ref
	if a != nil {
		what += " (review " + strconv.FormatInt(a.ReviewID, 10) + " on " + textx.ShortSHA(a.Head) + ")"
	}
	return "Withdraw " + what + " and stop it approving " + ref + "?"
}

// andList joins words as "a, b and c".
func andList(words []string) string {
	switch n := len(words); n {
	case 0:
		return ""
	case 1:
		return words[0]
	default:
		return strings.Join(words[:n-1], ", ") + " and " + words[n-1]
	}
}

// boardActRow is what the row actions know of a board row: everything the
// registry says of the PR. label names it in questions ("" = its ref).
func boardActRow(r PRBoardRow, label string, now time.Time) actRow {
	ref := prRef(r)
	row := actRow{ok: true, ref: ref, label: cmp.Or(label, ref), none: "this row names no PR",
		state: normState(r.State), ghState: strings.ToUpper(strings.TrimSpace(r.GHState)), head: r.HeadSHA,
		findings: r.Findings, verdicts: true, url: prURL(r), issue: r.Issue, issueURL: r.IssueURL,
		pinned: r.Pinned, pinKnown: true, starred: r.Starred, muted: r.Muted || normState(r.State) == "ignored", mutedKnown: true,
		hold: r.SlotHold, holdSlot: r.Slot, inSlot: r.Slot != "", slotKnown: true, mergedUnreviewed: r.MergedUnreviewed, flagDismissed: r.FlagDismissed,
		auto: r.AutoApproved, autoKnown: true, snoozedUntil: r.SnoozedUntil, releaseAfter: r.ReleaseAfter, now: now,
		needsMe: r.NeedsMe, approveAs: r.ApproveAs, flag: r.CodexFlag, judgeNote: r.JudgeNote, fixOff: r.FixOff, fixLoop: r.FixLoop, fixUnread: r.FixUnread != "",
		attentionKind: r.AttentionKind, seen: r.AttentionSum, kept: r.KeptAttention, fixer: r.Fixer, stagings: r.Stagings,
		heldReview: r.HeldReview, heldHead: r.HeldReviewHead}
	if r.LastReview != nil {
		row.reviewed = r.LastReview.CommitSHA
	}
	if r.Whiteboard != nil {
		row.whiteboard = r.Whiteboard.Head
	}
	row.facts = boardReviewFacts(r, now)
	row.replies, row.manual = r.Replies, r.Manual
	row.restores, row.openHold = r.OpenRestores, r.OpenHold
	return row
}

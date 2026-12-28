package fixwork

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/store"
)

// Verdicts of autofix = "open" (OpenVerdict.Verdict).
const (
	OpenFixing   = "fixing"    // a fix loop runs, or the look starts one
	OpenWaits    = "waits"     // something will move on its own: magnum's review, the settle, CI, the budget
	OpenNeedsYou = "needs_you" // only the operator can move it
	OpenIdle     = "idle"      // nothing open at the head
	OpenUnknown  = "unknown"   // the look has not read GitHub since the PR changed: never idle
	OpenOff      = "off"       // the look does not cover the PR (OpenVerdict.Off says why)
)

// Why an off verdict is off (OpenVerdict.Off).
const (
	OpenOffFixOff     = "fix_off"     // `magnum fix --off`
	OpenOffDraft      = "draft"       // a draft PR
	OpenOffFork       = "fork"        // its head lives in a fork
	OpenOffIncludeOwn = "include_own" // its watch reviews no own PRs
	OpenOffMuted      = "muted"       // `magnum mute`: a mute stops every automatic round
	OpenOffBaseline   = "baseline"    // open before magnum first synced the repository
	OpenOffIneligible = "ineligible"  // magnum does not review it
	// OpenOffManual: your own PR of a manual repository that magnum fixes
	// (the engine's look; the factory's covers such a PR): magnum reviews it
	// only when you ask, and the factory answers its other reviewers once
	// `magnum fix --handover` hands it over.
	OpenOffManual = "manual"
)

// Classes of an open item (Item.Class): whose word it is.
const (
	ClassMagnum   = "magnum"   // magnum's review, thread or finding
	ClassPerson   = "person"   // another reviewer who is not a bot
	ClassBot      = "bot"      // another reviewer that is a bot (github.IsBot)
	ClassConflict = "conflict" // a conflict of the head with its base
)

// Kinds of an open item (Item.Kind).
const (
	ItemThread   = "thread"   // another reviewer's review thread
	ItemReview   = "review"   // another reviewer's review body
	ItemComment  = "comment"  // another reviewer's conversation comment
	ItemMagnum   = "magnum"   // magnum's thread whose rebuttal waits for an answer
	ItemFinding  = "finding"  // a finding of a handed review the fixer skipped without a word
	ItemFindings = "findings" // magnum's review with work for the fixer
	ItemPolish   = "polish"   // an optional finding judged worth a fix, whose review is no work by itself
	ItemConflict = "conflict"
)

// OpenVerdict is autofix = "open"'s verdict on a PR at Head (KVPROpen):
// fixing, waits, needs_you, idle, unknown or off, why in plain words
// (counts, kinds, short SHAs and clock times, never PR text), when the
// look decided it (At), since when it has said the same without a break
// (Since: the same verdict, approval and reason to be off, whatever the
// words and however often the PR changed; Since and At are equal when it
// began, and zero in a row of a build before it), when it last read GitHub
// whole (ReadAt), when a wait ends where that is known (Until), the open
// items (work and what needs the
// operator) and what needs the operator (kind and link only), the short SHA
// a person approved ("" = none) and the commits on Head after it (-1 = not
// counted), and why an off verdict is off.
type OpenVerdict struct {
	Verdict       string     `json:"verdict"`
	Why           string     `json:"why"`
	Head          string     `json:"head"`
	At            time.Time  `json:"at"`
	Since         time.Time  `json:"since,omitzero"`
	ReadAt        time.Time  `json:"read_at,omitzero"`
	Until         time.Time  `json:"until,omitzero"`
	Open          int        `json:"open"`
	Needs         []OpenNeed `json:"needs,omitempty"`
	Approved      string     `json:"approved,omitempty"`
	AfterApproval int        `json:"after_approval,omitempty"`
	Off           string     `json:"off,omitempty"`
	// Optional are the links of the operator's optional calls an idle
	// verdict names (fix_optional.go): P3s whose Fix leaves the choice to
	// the operator, which hold nothing and wait for them at the merge.
	Optional []string `json:"optional,omitempty"`
	// Behind are the links of a person's review work (threads and review
	// bodies of another reviewer who is no bot) whose start a hold keeps,
	// which the factory's heartbeat asks you about; BehindHold names the
	// hold: rule 2's attention (BehindAttention), your stop of a loop
	// (BehindStop) or the day's cap of loops (BehindCap).
	Behind     []string `json:"behind,omitempty"`
	BehindHold string   `json:"behind_hold,omitempty"`
	// Aside: rule 2's needs you is all that is open on the PR, and it waits
	// aside of other work (asideAlone): the calls, or people's items the
	// look raised.
	Aside bool `json:"aside,omitempty"`
	// NoFixer: the look would start a loop, and its start is refused until
	// you move (Ledger.WaitNoFixer): the wait's end (Until) is only when the
	// look asks again, and no loop comes after it by itself.
	NoFixer bool `json:"no_fixer,omitempty"`
	// Counted is what the look counted open on the PR (countOpen); nil when
	// it could not count, and in a verdict of a build before it.
	Counted *OpenCount `json:"counted,omitempty"`
	// Leftovers: the verdict needs you for what loops left (rule 8), which
	// the look raises to needs_attention; Late: for magnum's late review
	// (rule 5), which it toasts once per head; Dispatch: for a required
	// check that did not run, whose workflow the look starts (rule 11,
	// openStartCI). None is stored.
	Leftovers bool `json:"-"`
	Late      bool `json:"-"`
	Dispatch  bool `json:"-"`
	// ReadRuns: rule 11 reads the runs at the head (openReadRuns,
	// ci_rerun.go); Rerun: it re-runs the head's run that started no job
	// (openRerunCI); ReadCIBase: it reads the base's CI of a failed
	// required check (readCIBase, ci_fix.go); RecheckCIRead: it checks a
	// read that listed no failed job of a run it named against the head's
	// runs (ensureCIRead, ci_fix.go). None is stored.
	ReadRuns      bool `json:"-"`
	Rerun         bool `json:"-"`
	ReadCIBase    bool `json:"-"`
	RecheckCIRead bool `json:"-"`
	// ReReview: the head's review of magnum's was posted with no result
	// (Facts.NoResult), and the look asks magnum's forced re-review of the
	// head (the factory's lookNoResult). Not stored.
	ReReview bool `json:"-"`
}

// OpenCount is what a look that read the whole PR counted open on it,
// whatever its verdict is and why: the one proof behind the merge line's
// "yes" (engine.MergeLineFacts). Others are the open items of other
// reviewers, people and bots (URL: the first one's link), Magnum the open
// items of magnum's review that are not optional (its open P0 to P2, and
// each of its threads whose reply waits for an answer), and Conflict a
// conflict of the head with its base. What a loop was handed and nobody
// answered counts, as a verdict's needs do; what waits for no one
// (SortOpen) does not. Outside are the comments of people outside the
// repository (LookRead.Outside), which are no item of a fixer's.
type OpenCount struct {
	Others   int    `json:"others"`
	Magnum   int    `json:"magnum"`
	Outside  int    `json:"outside,omitempty"`
	URL      string `json:"url,omitempty"`
	Conflict bool   `json:"conflict,omitempty"`
}

// NoResultAsk is the look's ask for magnum's forced re-review of Head,
// whose run Run posted a review with no result, at At (Ledger.NoResult).
type NoResultAsk struct {
	Head string    `json:"head"`
	Run  string    `json:"run"`
	At   time.Time `json:"at"`
}

// OpenNeed is one thing that needs the operator: its kind (thread, review,
// comment, magnum, finding, conflict, ci for a required check that ran and
// failed, ci_missing for one that did not run at the head, loop or
// magnum_late), why it needs you (Reason, set where the need and its words
// are made; empty in a verdict of a build before it) and link.
type OpenNeed struct {
	Kind   string     `json:"kind"`
	Reason NeedReason `json:"reason,omitempty"`
	URL    string     `json:"url,omitempty"`
}

// NeedReason is why a need of a verdict needs you (OpenNeed.Reason), typed
// where the need and its words are made (DecideOpen's rules, the engine's
// openStart): the factory's screens take your move from it alone
// (reason_move.go), never from the verdict's words. A kind with more than
// one reason (ci, magnum, loop) is told apart by it.
type NeedReason string

// The reasons of a need (OpenNeed.Reason).
const (
	ReasonCIMissing   NeedReason = "ci_missing"    // a required check that did not run at the head
	ReasonCIFix       NeedReason = "ci_fix"        // a failed required check the CI fix may take
	ReasonCIYours     NeedReason = "ci_yours"      // a failed required check the CI fix may not take: refused, or a class a second try finds again
	ReasonNoReview    NeedReason = "no_review"     // no review of magnum's stands at the head
	ReasonMagnumLate  NeedReason = "magnum_late"   // magnum's review of the head is late
	ReasonReply       NeedReason = "reply"         // a reply of magnum's that waits for your answer
	ReasonThread      NeedReason = "thread"        // a review thread: another reviewer's, one magnum stopped arguing in, the fixer's call in one
	ReasonRemark      NeedReason = "remark"        // another reviewer's review body or conversation comment
	ReasonConflict    NeedReason = "conflict"      // a conflict of the head with its base
	ReasonFindings    NeedReason = "findings"      // findings the fixer can take: one it skipped, magnum's review with work
	ReasonLoopsUsed   NeedReason = "loops_used"    // the day's loops used up, with findings as the work
	ReasonLoopsUsedCI NeedReason = "loops_used_ci" // the day's loops used up, with a CI fix as the work
	ReasonRefused     NeedReason = "refused"       // a start the fix job refused
)

// itemReason is the reason of a need that is item it (openNeeds): its
// kind's.
func itemReason(it Item) NeedReason {
	switch it.Kind {
	case ItemThread:
		return ReasonThread
	case ItemReview, ItemComment:
		return ReasonRemark
	case ItemMagnum:
		return ReasonReply
	case ItemFinding, ItemFindings, ItemPolish:
		return ReasonFindings
	case ItemConflict:
		return ReasonConflict
	case ItemCI:
		return ReasonCIFix
	}
	return ""
}

// ParseOpenVerdict reads a KVPROpen value; ok is false for one that is not a
// verdict.
func ParseOpenVerdict(s string) (OpenVerdict, bool) {
	var v OpenVerdict
	if s == "" || json.Unmarshal([]byte(s), &v) != nil || v.Verdict == "" || v.Head == "" {
		return OpenVerdict{}, false
	}
	return v, true
}

// Stale reports whether v no longer tells the PR's state, for a reader
// (the factory's screen) that then shows the PR as looked at: the start of
// the daemon's last tick (lastTick, zero for none) is older than four poll
// intervals (ticks start an interval plus a tick's length apart, so two
// would call a long tick a stop), the PR's head moved past v's, or the
// PR's row changed after v was decided (prUpdated).
func (v OpenVerdict) Stale(prHead string, prUpdated, lastTick, now time.Time, poll time.Duration) bool {
	return lastTick.IsZero() || now.Sub(lastTick) > OpenStalePolls*poll || v.Head != prHead || v.At.Before(prUpdated)
}

// GoesOn reports whether v goes on saying what prev said, so it keeps
// prev's Since: the same verdict, the same approval (a person's or none)
// and the same reason to be off; the words, the counts and the head may
// change.
func (v OpenVerdict) GoesOn(prev OpenVerdict) bool {
	return v.Verdict == prev.Verdict && (v.Approved == "") == (prev.Approved == "") && v.Off == prev.Off
}

// SameAs reports whether v and w say the same, whenever each was decided.
func (v OpenVerdict) SameAs(w OpenVerdict) bool {
	v.At, w.At = time.Time{}, time.Time{}
	a, _ := json.Marshal(v)
	b, _ := json.Marshal(w)
	return bytes.Equal(a, b)
}

// OpenStalePolls is how many poll intervals since the daemon's last
// sign of polling (a watch's last good poll for the look, the last
// tick's start for a verdict's reader) make it behind: the run loop
// waits a whole interval after each tick ends, so ticks start an
// interval plus a tick's length apart, and one failed poll puts the
// last good one two such spans back.
const OpenStalePolls = 4

// Ledger is what the look remembers of a PR (kvPRFixSeen): the keys
// the fixers of finished loops had (Handed, with when the look saw that
// loop end), magnum's reviews a loop worked on (Reviews), the heads the
// fixer pushed (FixerHeads, the last openFixerHeadsMax), the PR's last
// event the look read for the loops that ended (Cursor), when the look
// began to track its loops (Since: its first look at the PR, or the start
// of the loop that ran then; a loop that started before hands nothing), the last_error
// its own raise wrote (RaisedMsg) and the keys it raised (Raised), the
// autofix starts of the last 24 hours (Starts), its last read of GitHub
// (Read) and of the base (Conflict), the failed reads in a row
// (ReadFails), the head whose late review it toasted, the commits after a
// person's approval (Approval), and the fingerprint at which prepareFix
// refused the look's start as nothing to fix, with its sentence (Refused,
// RefusedWhy: not tried again until the PR changes), and when the fix job
// last refused it otherwise, with its sentence (WaitAt, WaitWhy: tried
// again openReadRetry later) and whether only your move clears that refusal
// (WaitNoFixer: no fixer can start on the PR), and the PR's current spell of activity
// (Spell, the settle's).
type Ledger struct {
	Handed map[string]time.Time `json:"handed,omitempty"`
	// HandedLast is when the newest loop that was handed a key began, by
	// Handed's keys (Hand): a decision made since is new work (SortOpen).
	HandedLast  map[string]time.Time `json:"handed_last,omitempty"`
	Reviews     []string             `json:"reviews,omitempty"`
	FixerHeads  []string             `json:"fixer_heads,omitempty"`
	Cursor      int64                `json:"cursor,omitempty"`
	Since       time.Time            `json:"since,omitzero"`
	RaisedMsg   string               `json:"raised_msg,omitempty"`
	Raised      []string             `json:"raised,omitempty"`
	RaisedHead  string               `json:"raised_head,omitempty"` // the head it raised them at
	Starts      []time.Time          `json:"starts,omitempty"`
	Read        LedgerRead           `json:"read"`
	Conflict    LedgerConflict       `json:"conflict"`
	ReadFails   int                  `json:"read_fails,omitempty"`
	LateToasted string               `json:"late_toasted,omitempty"`
	Approval    ApprovalCount        `json:"approval,omitzero"`
	Refused     string               `json:"refused,omitempty"`
	RefusedWhy  string               `json:"refused_why,omitempty"`
	WaitAt      time.Time            `json:"wait_at,omitzero"`
	WaitWhy     string               `json:"wait_why,omitempty"`
	WaitNoFixer bool                 `json:"wait_no_fixer,omitempty"`
	Spell       Spell                `json:"spell,omitzero"`
	// Waited are the reviewers (Account form, lower case) one of whose
	// items waited for the author, with when the first began to: a loop's
	// hand-off of it (seedWaited), else the look that first saw it wait
	// (noteWaited). A change request of theirs since waits for the author
	// too (pushback). Never in a ledger that Resolves.
	Waited map[string]time.Time `json:"waited,omitempty"`
	// Resolves says the ledger is the factory's, whose fixers resolve
	// people's reviews (DECISIONS "The factory resolves people's reviews"):
	// no change request waits for the author by pushback. Waited is never
	// seeded or noted (SeedWaited, NoteWaited), pushback is false, neither
	// LoopWaits nor LastReadWaits gives a pushback key, and WaitKeys drops
	// the ones a loop's record kept. What still waits for the author is
	// what a loop's final cycle handed (Handed), a thread a fixer resolved,
	// and one the fixer answered twice whose reviewer answered again: the
	// stalemate's bound, for people and bots alike (SortOpen). Unset in a
	// ledger of magnum's, whose look keeps its pushback rule.
	Resolves bool `json:"resolves,omitempty"`
	// Repaired says the factory's look re-opened, once, the other
	// reviewers' items an earlier build of its loops handed at an end for a
	// cause (the factory's fix_open_repair.go); unset in a ledger of
	// magnum's.
	Repaired bool `json:"repaired,omitempty"`
	// Cycles is the last of the factory's fix cycles on the PR (the
	// sequence of its cycles record) that the factory's look read for the
	// loops that ended: the factory's own cursor, beside Cursor (an id in
	// magnum's events, as imported), which it never compares with it. 0 in a
	// ledger of magnum's.
	Cycles int64 `json:"cycles,omitempty"`
	// Asked is the factory's look's request to magnum to raise or lift the
	// PR's attention (ReqFixAttention: the factory never writes magnum's PR
	// row), kept until the look read magnum's answer, and after a refusal
	// until it asks again; nil in a ledger of magnum's, whose look raises
	// and lifts in place.
	Asked *LookAsk `json:"asked,omitempty"`
	// Alerted are the sets of raised keys the factory's look alerted you
	// of (by LookKeysID), with when: once a set within LookAlertWindow, as
	// the engine's toast had a key per set. Empty in a ledger of magnum's.
	Alerted map[string]time.Time `json:"alerted,omitempty"`
	// LookCalls are the fixer's calls in magnum's threads that the look's
	// raise names (look_calls.go): for each raised key of a finding a fixer
	// skipped (rthread:<id>) whose thread the PR's newest fixer report names
	// as an author's call with options, the call, with when the fixer made
	// it and its words. The look records them while its raise is up and
	// drops them with it (SyncLookCalls); in.Calls takes them
	// (LookCallTimes), and the factory screen shows each as a call's card.
	LookCalls []LookCall `json:"look_calls,omitempty"`
	// NoResult is the factory's look's ask for magnum's forced re-review
	// of a head whose review of magnum's was posted but stored no result
	// (Facts.NoResult): the head, the run without a result, and when. Once
	// per head (DecideOpen's noResultWait). Empty in a ledger of magnum's.
	NoResult NoResultAsk `json:"no_result,omitzero"`
	// Stopped is your stop of the PR's fix loop, which holds autofix off the
	// head it stopped at (autofix_holds.go: StopHold), and StartFail the
	// backoff after the loops that ended as failed before their first turn
	// went out (StartFail): the factory's look reads them as facts
	// (decideWork); nil for none, and always in a ledger of magnum's.
	Stopped   *StopHold  `json:"stopped,omitempty"`
	StartFail *StartFail `json:"start_fail,omitempty"`
	// Nothing are the keys of other reviewers' review bodies and comments
	// a loop's final cycle handed that its fixer judged to ask for nothing
	// (`no reply: asks for nothing` under its "## Other reviewers":
	// RemarksNothing), with when the look saw that loop end: seen, they hold
	// nothing (SortOpen), as a handed bot's receipt does. A remark's key
	// names its last edit (RemarkKey), so an edit after the judgment is an
	// item of its own. The factory's look records them (its
	// fix_open_loops.go), drops one a later final cycle handed without that
	// judgment, and prunes them with Handed; empty in a ledger of magnum's.
	Nothing map[string]time.Time `json:"nothing,omitempty"`
	// Recreate is your ask that the PR's next fix claim recreate its fix
	// copy's databases (RecreateAsk); nil for none.
	Recreate *RecreateAsk `json:"recreate,omitempty"`
	// ConflictLoop is the head at which the look last started a loop on a
	// conflict of the head with its base alone that the day's cap left free
	// (FreeConflict), in place of one of the day's Starts, once its fixer's
	// turn went out (the engine's: at the loop's start): one such loop a
	// head. "" for none.
	ConflictLoop string `json:"conflict_loop,omitempty"`
	// Kept are the commits of the PR's fix checkouts the factory kept under
	// refs of the main clone (kept.go: KeptCommit), oldest first, while those
	// refs are there and the PR lacks their commits: the factory records one
	// at each keep, adopts a ref it finds with no record, and drops a record
	// once its ref is gone (its prune, KeptUntil, or your `git update-ref
	// -d`) or the PR's head holds the commit. Empty in a
	// ledger of magnum's.
	Kept []KeptCommit `json:"kept,omitempty"`
}

// Clone is a copy of l that shares no map, slice or request with it: the
// factory's look changes its step's ledger in place (a prune, a seed, a
// request's answer) and compares it with the one it read before it writes.
func (l Ledger) Clone() Ledger {
	l.HandedLast = maps.Clone(l.HandedLast)
	l.Handed, l.Waited, l.Alerted, l.Nothing = maps.Clone(l.Handed), maps.Clone(l.Waited), maps.Clone(l.Alerted), maps.Clone(l.Nothing)
	l.Reviews, l.FixerHeads, l.Raised, l.Starts = slices.Clone(l.Reviews), slices.Clone(l.FixerHeads), slices.Clone(l.Raised), slices.Clone(l.Starts)
	l.Read.Cut, l.Read.Others, l.Read.Mine = slices.Clone(l.Read.Cut), slices.Clone(l.Read.Others), slices.Clone(l.Read.Mine)
	l.Conflict.Paths, l.LookCalls, l.Kept = slices.Clone(l.Conflict.Paths), slices.Clone(l.LookCalls), slices.Clone(l.Kept)
	for i, c := range l.LookCalls {
		l.LookCalls[i].Options = slices.Clone(c.Options)
		if c.Detail != nil {
			d := c.Detail.Clone()
			l.LookCalls[i].Detail = &d
		}
	}
	if l.Asked != nil {
		a := *l.Asked
		a.Keys = slices.Clone(a.Keys)
		l.Asked = &a
	}
	if l.Stopped != nil {
		h := *l.Stopped
		l.Stopped = &h
	}
	if l.StartFail != nil {
		f := *l.StartFail
		l.StartFail = &f
	}
	if l.Recreate != nil {
		r := *l.Recreate
		l.Recreate = &r
	}
	return l
}

// LookAsk is the factory's look's request to magnum of a raise (Lift
// false) or a lift of the PR's attention (Ledger.Asked): the keys raised,
// the words asked (Why: a raise's attention.LookRaiseText, a lift the
// message magnum stored for the raise, which AttentionMessage keeps as it
// is), the words of a lift's fix.open_answered once magnum lifted (Words),
// the request in magnum's table (Request; 0 when the table did not take
// it, with why in Unsent, said once while it fails), when the look asked,
// the PR's fingerprint and state then (Print: a refused raise is asked
// again only once the PR changed), and magnum's refusal (Refused), said
// once: Said is the refusal an earlier ask of the same was said with.
// Restore marks a lift that asks magnum, in place of the raise, to raise
// again the attention a fix loop held for you raised at its end (its words
// and cause), whose calls the raise carried: the raise is forgotten once
// magnum took it, and the loop's calls stay the PR's attention.
type LookAsk struct {
	Lift    bool      `json:"lift,omitempty"`
	Restore bool      `json:"restore,omitempty"`
	Keys    []string  `json:"keys,omitempty"`
	Why     string    `json:"why"`
	Words   string    `json:"words,omitempty"`
	Head    string    `json:"head,omitempty"` // the PR's head it was asked at
	Request int64     `json:"request,omitempty"`
	At      time.Time `json:"at"`
	Print   string    `json:"print,omitempty"`
	Unsent  string    `json:"unsent,omitempty"`
	Refused string    `json:"refused,omitempty"`
	Said    string    `json:"said,omitempty"`
}

// Waiting reports whether a is a request magnum has not answered yet: its
// table took it, and no refusal was read.
func (a *LookAsk) Waiting() bool { return a != nil && a.Request != 0 && a.Refused == "" }

// LookAlertWindow is how long the factory's look alerts a set of raised
// keys once (Ledger.Alerted): the window of the engine's toast of a fix's
// attention.
const LookAlertWindow = 24 * time.Hour

// LookKeysID names a set of raised keys (sorted, as Ledger.Raised keeps
// them) in Ledger.Alerted: the first twelve hex digits of the SHA-256 of
// the keys, one a line, as the engine's toast key of a raise named it.
func LookKeysID(keys []string) string {
	sum := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(sum[:6])
}

// LedgerRead is the look's last read of GitHub: the PR's read fingerprint
// then (openPrint), when it read, at which head, what GitHub cut short, the
// other reviewers' items and magnum's threads it found, how many comments
// of people outside the repository it left out (Outside), and when a read
// failed last (zero: the last read did not fail).
type LedgerRead struct {
	Print    string         `json:"print,omitempty"`
	At       time.Time      `json:"at,omitzero"`
	Head     string         `json:"head,omitempty"`
	Cut      []string       `json:"cut,omitempty"`
	Others   []Item         `json:"others,omitempty"`
	Mine     []MagnumThread `json:"mine,omitempty"`
	Outside  int            `json:"outside,omitempty"`
	FailedAt time.Time      `json:"failed_at,omitzero"`
}

// LedgerConflict is the look's last check of the head against its base: the
// head and the base, the base's tip it fetched (also of a clean merge: the
// base's CI is read there, ci_fix.go), when, and the conflict (no paths: a
// clean merge; Unchecked: the check failed).
type LedgerConflict struct {
	Head      string    `json:"head,omitempty"`
	Base      string    `json:"base,omitempty"`
	Tip       string    `json:"tip,omitempty"`
	At        time.Time `json:"at,omitzero"`
	Paths     []string  `json:"paths,omitempty"`
	Unchecked bool      `json:"unchecked,omitempty"`
}

// ApprovalCount is the count of the commits on Head after the approved
// commit SHA (-1: not counted).
type ApprovalCount struct {
	SHA   string `json:"sha,omitempty"`
	Head  string `json:"head,omitempty"`
	After int    `json:"after,omitempty"`
}

// Spell is the PR's current spell of activity as the look saw it:
// when it began (Start: the activity the look first saw within
// settle_quiet) and when the look last saw it go on (Seen); zero while the
// PR is quiet. The settle's cap counts from its start on a head older than
// it (settleDone), so quiet still holds on an old head.
type Spell struct {
	Start time.Time `json:"start,omitzero"`
	Seen  time.Time `json:"seen,omitzero"`
}

// Next is s at the look at now on pr: none once the PR is quiet (no
// activity, its head's move included, for quiet) or while a loop runs or
// is held on it (its fixer's activity is the loop's; the spell after it
// begins when the look first sees it again without one); a new one at the
// PR's last activity when none was going on, or when the look did not see
// it go on for gap (the daemon slept, and the PR may have been quiet in
// between: the caller's gap is at least quiet, and longer than looks a few
// poll intervals apart); else s, seen now.
func (s Spell) Next(pr store.PR, quiet, gap time.Duration, now time.Time, looping bool) Spell {
	activity := lastActivity(pr)
	if looping || !now.Before(activity.Add(quiet)) {
		return Spell{}
	}
	if s.Start.IsZero() || now.Sub(s.Seen) >= gap {
		s.Start = activity
	}
	s.Seen = now
	return s
}

// lastActivity is pr's last activity: its head's move, or a later one.
func lastActivity(pr store.PR) time.Time {
	if pr.ActivityAt != nil && pr.ActivityAt.After(pr.HeadChangedAt) {
		return *pr.ActivityAt
	}
	return pr.HeadChangedAt
}

// Hand records that a loop which began at began was handed the item of key,
// seen at now: Handed keeps the first time, HandedLast the newest loop's.
func (l *Ledger) Hand(key string, now, began time.Time) {
	if l.Handed == nil {
		l.Handed = map[string]time.Time{}
	}
	if _, ok := l.Handed[key]; !ok {
		l.Handed[key] = now
	}
	if l.HandedLast == nil {
		l.HandedLast = map[string]time.Time{}
	}
	if began.After(l.HandedLast[key]) {
		l.HandedLast[key] = began
	}
}

// decidedSince reports whether you decided it's twin after the newest loop
// that was handed it began. A ledger of an earlier build knows the first
// loop alone.
func (l Ledger) decidedSince(it Item) bool {
	last, ok := l.HandedLast[it.Key]
	if !ok {
		last = l.Handed[it.Key]
	}
	return it.TwinAt.After(last)
}

// HandedReview reports whether a loop worked on magnum's review of run.
func (l Ledger) HandedReview(run string) bool { return slices.Contains(l.Reviews, ReviewKey(run)) }

// StartsSince are the autofix starts at or after since.
func (l Ledger) StartsSince(since time.Time) int {
	n := 0
	for _, at := range l.Starts {
		if !at.Before(since) {
			n++
		}
	}
	return n
}

// RaisedHere reports whether pr needs attention of kind for what the look
// raised itself: kind fix, last_error the look's message, keys it raised.
// A loop's or a round's Needs you is not.
func (l Ledger) RaisedHere(pr store.PR, kind string) bool {
	return pr.State == store.PRNeedsAttention && kind == attention.KindFix && l.RaisedMsg != "" && store.Deref(pr.LastError) == l.RaisedMsg &&
		len(l.Raised) > 0
}

// RaisedAt reports whether the raise l keeps was made at head. A raise at an
// earlier head left magnum's row with the re-review of the push since, so
// what still waits is raised again, and so is one of a build that kept no
// head.
func (l Ledger) RaisedAt(head string) bool { return l.RaisedHead == head }

// leftToAuthor reports whether it, once still open, waits for the author
// rather than a fixer where SortOpen sorts it: a loop was handed it
// (Handed), or it is a reviewer's pushback.
func (l Ledger) leftToAuthor(it Item) bool {
	_, handed := l.Handed[it.Key]
	return handed || l.pushback(it)
}

// pushback reports whether it is a person's review body that requests
// changes made after one of that reviewer's items began to wait for the
// author (PushedBack): they push back on the author's answer, or ask
// again, which only the author can settle. Their plain comment is no
// pushback: it is an item of its own, never handed, so work. Never in a
// ledger that Resolves: the factory's fixer works the change request.
func (l Ledger) pushback(it Item) bool {
	return !l.Resolves && it.Class == ClassPerson && PushedBack(l.Waited, it.By, it.ChangesAt)
}

// PushedBack reports whether a change request by by whose latest word
// came at at (zero: no change request) is their pushback: made after
// waited's time for them (Ledger.Waited), when one of their items
// began to wait for the author (a loop's hand-off of it, seedWaited). One
// made before is a request of its own, which a fixer works on, though the
// look reads their item only later: it came while the loop that left the
// item ran, or before.
func PushedBack(waited map[string]time.Time, by string, at time.Time) bool {
	since, ok := waited[strings.ToLower(by)]
	return ok && !at.IsZero() && at.After(since)
}

// pushbackPrefix starts a pushbackKey.
const pushbackPrefix = "changes:"

// pushbackKey is the key, among a loop's FixState.Waits, of by's pushback
// since since (Waited): "changes:rev-ann@<unix nanoseconds>". It names no
// item: every cycle's external file marks each change request of theirs
// made after since waiting (externalItems.waiting), so one that comes
// while the loop runs reaches no fixer either.
func pushbackKey(by string, since time.Time) string {
	return pushbackPrefix + strings.ToLower(by) + "@" + strconv.FormatInt(since.UnixNano(), 10)
}

// PushbacksOf are the reviewers and times of the pushback keys among keys
// (pushbackKey), as Waited holds them; nil for none.
func PushbacksOf(keys []string) map[string]time.Time {
	var out map[string]time.Time
	for _, k := range keys {
		rest, ok := strings.CutPrefix(k, pushbackPrefix)
		i := strings.LastIndexByte(rest, '@')
		if !ok || i <= 0 {
			continue
		}
		ns, err := strconv.ParseInt(rest[i+1:], 10, 64)
		if err != nil {
			continue
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[rest[:i]] = time.Unix(0, ns)
	}
	return out
}

// LoopWaits are the FixState.Waits of a loop the look starts beside needs:
// the keys of needs and of the items it would wait for you on that their
// reviewer accepted (acceptedWaits), then a pushback key for each reviewer
// of Waited (pushbackKey), sorted; none of those in a ledger that
// Resolves.
func (l Ledger) LoopWaits(items, needs []Item) []string {
	keys := waitsOf(append(slices.Clone(needs), acceptedWaits(items, l)...))
	if l.Resolves {
		return keys
	}
	var pushbacks []string
	for by, since := range l.Waited {
		pushbacks = append(pushbacks, pushbackKey(by, since))
	}
	slices.Sort(pushbacks)
	return append(keys, pushbacks...)
}

// WaitKeys are keys, a loop's FixState.Waits, as the ledger has its loops'
// files mark them (ExternalItems.Waiting): without their pushback keys in a
// ledger that Resolves (a loop's record of an earlier build may hold
// some), keys as they are otherwise.
func (l Ledger) WaitKeys(keys []string) []string {
	if !l.Resolves {
		return keys
	}
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return strings.HasPrefix(k, pushbackPrefix) })
}

// LastReadWaits are the FixState.Waits of a loop that starts outside the
// look (a CI fix by hand, fix_ci.go): loopWaits over the other reviewers'
// items of the look's last read (Read.Others), seeded and sorted as the
// look seeds and sorts them (seedWaited, SortOpen) on a copy of l's
// reviewers, so its next cycles leave alone what a loop the look starts
// would. The key of an item that moved since that read marks nothing. A
// ledger that Resolves seeds nothing and gives no pushback key.
func (l Ledger) LastReadWaits() []string {
	l.Waited = maps.Clone(l.Waited)
	l.SeedWaited(l.Read.Others)
	_, needs := SortOpen(l.Read.Others, l)
	return l.LoopWaits(l.Read.Others, needs)
}

// SeedWaited records in l.Waited, before the look sorts items, the
// reviewer of each person's item of items that a loop was handed, from the
// earliest time a loop handed one of theirs (Handed: when openLoopsEnded
// saw that loop end). Their change requests since are pushback from the
// first look whose read shows the item, though a reply magnum had not
// re-decided, a low budget or failed reads kept the look from seeing it
// wait before; one made while that loop ran stays work. A ledger that
// Resolves seeds nothing.
func (l *Ledger) SeedWaited(items []Item) {
	if l.Resolves {
		return
	}
	for _, it := range items {
		if at, ok := l.Handed[it.Key]; ok {
			l.waitedFrom(it, at)
		}
	}
}

// NoteWaited records in l.Waited, at now the first time, the reviewers
// of the person's items of needs, which wait for the author (a thread a
// fixer resolved, never handed, too). A reviewer stays there for the PR's
// life: an approval of theirs and a new change request can come in one
// read. A ledger that Resolves notes nothing.
func (l *Ledger) NoteWaited(needs []Item, now time.Time) {
	if l.Resolves {
		return
	}
	for _, it := range needs {
		l.waitedFrom(it, now)
	}
}

// waitedFrom records in l.Waited that the reviewer of it, a person's item,
// waited for the author from at on, unless an earlier time stands.
func (l *Ledger) waitedFrom(it Item, at time.Time) {
	by := strings.ToLower(it.By)
	if it.Class != ClassPerson || by == "" || by == "ghost" {
		return
	}
	if since, ok := l.Waited[by]; ok && !at.Before(since) {
		return
	}
	if l.Waited == nil {
		l.Waited = map[string]time.Time{}
	}
	l.Waited[by] = at
}

// acceptedLeftover reports whether it would wait for you (left to you,
// a thread a fixer resolved, one the fixer answered twice) but its
// reviewer approved the PR since (Item.Accepted): it waits for no one
// (SortOpen). An item never handed is work, accepted or not.
func (l Ledger) acceptedLeftover(it Item) bool {
	return it.Accepted && (l.leftToAuthor(it) || it.Resolved || it.Kind == ItemThread && it.FixerReplies >= 2)
}

// acceptedWaits are the items of items that would wait for you and whose
// reviewer approved the PR since (acceptedLeftover): no longer work or
// needs, they are still left alone by a loop's fixer, as the ones that wait
// are (waitsOf), since an earlier fixer left them to you. Its file lists
// them unanswered, and a fixer that answered one would answer for you, or
// name it under Needs you, a loop's own attention the look never lifts.
func acceptedWaits(items []Item, l Ledger) []Item {
	return slices.DeleteFunc(slices.Clone(items), func(it Item) bool { return it.Resolved || !l.acceptedLeftover(it) })
}

// SortOpen splits items by the ledger: work, never handed (and magnum's
// review no loop worked on), and needs, handed and still open (a person's,
// magnum's, a conflict, a bot's thread), every finding a fixer skipped
// without a word, every thread a fixer resolved with no answer (no loop
// can be handed it: the fixer's file leaves resolved threads out) and every
// thread a fixer answered twice whose reviewer answered again (never work
// again). A handed thread is work again once you decided its twin on the
// same line after that loop. A handed bot's review body or comment is seen: a receipt, a
// summary or a note, it drops out; so does a handed review body or comment
// whose loop's fixer judged it to ask for nothing (Ledger.Nothing).
func SortOpen(items []Item, l Ledger) (work, needs []Item) {
	for _, it := range items {
		handed := l.leftToAuthor(it) // fix_open_needs.go: handed to a loop, or a reviewer's pushback
		switch {
		case it.Kind == ItemFindings:
			if !l.HandedReview(strings.TrimPrefix(it.Key, "review:")) {
				work = append(work, it)
			}
		case l.acceptedLeftover(it): // fix_open_needs.go: its reviewer approved since, so it waits for no one
		case it.Kind == ItemFinding, it.Resolved:
			needs = append(needs, it)
		case l.decidedSince(it): // you decided its twin since a loop was handed it, if one was
			work = append(work, it)
		case it.Kind == ItemThread && it.FixerReplies >= 2:
			needs = append(needs, it)
		case handed && it.Class == ClassBot && it.Kind != ItemThread:
		case handed && l.saidNothing(it): // the fixer judged it to ask for nothing
		case handed:
			needs = append(needs, it)
		default:
			work = append(work, it)
		}
	}
	return work, needs
}

// saidNothing reports whether it is another reviewer's review body or
// comment a loop's fixer judged to ask for nothing (Ledger.Nothing).
func (l Ledger) saidNothing(it Item) bool {
	_, ok := l.Nothing[it.Key]
	return ok && (it.Kind == ItemReview || it.Kind == ItemComment)
}

// waitsOf are the keys of the items of needs that a fixer's external file
// lists (another reviewer's open thread, review body or comment), sorted:
// the loop the look starts beside them marks them waiting (FixState.Waits).
// One a fixer resolved is among them, though the file leaves it out: it is
// how besideRaise knows the loop.
func waitsOf(needs []Item) []string {
	var keys []string
	for _, it := range needs {
		if it.Class == ClassPerson && (it.Kind == ItemThread || it.Kind == ItemReview || it.Kind == ItemComment) {
			keys = append(keys, it.Key)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// Item is one thing open on a PR: its ledger key, whose word it is, its
// kind and link, and, for another reviewer's thread, how many fix-marked
// replies the fixer gave in it (the thread's first and newest comments
// only: a long thread can undercount, which errs toward work), whether
// a fixer login resolved it (Resolved: the fixer's file leaves resolved
// threads out, so it is never work), and whether its last comment is your
// decision on the fixer's call there (Decision, fix_decide.go: its key
// takes your reply, so it is new work).
type Item struct {
	Key          string `json:"key"`
	Class        string `json:"class"`
	Kind         string `json:"kind"`
	URL          string `json:"url,omitempty"`
	FixerReplies int    `json:"fixer_replies,omitempty"`
	Resolved     bool   `json:"resolved,omitempty"`
	Decision     bool   `json:"decision,omitempty"`
	// TwinAt is when you decided another thread on the same line
	// (ExternalItems.Twinned): the decision counts here too, so the item is
	// work again for a loop that starts after it.
	TwinAt time.Time `json:"twin_at,omitzero"`
	// By is another reviewer's item's reviewer (Account form, "ghost" for
	// none; a thread's first comment's author), and ChangesAt, for a review
	// body that requests changes, when it got its latest word (its last
	// edit): their pushback when one of their items waited for you before
	// it (Ledger.pushback). Zero for every other item.
	By        string    `json:"by,omitempty"`
	ChangesAt time.Time `json:"changes_at,omitzero"`
	// Accepted says that the reviewer of another reviewer's item approved
	// the PR after its latest word (acceptedBy): one that would wait for
	// you waits for no one (SortOpen).
	Accepted bool `json:"accepted,omitempty"`
}

// MagnumThread is an unresolved review thread one of magnum's logins
// started: its first comment's id and link, the review it belongs to, its
// latest comment's id and time, whether that latest comment is magnum's
// rebuttal (a reply of magnum's whose marker says rebuttal or that has
// none; a fixer's reply or a chat session's magnum comment is none), and
// whether it was answered: a reply by the PR author, or a fix-marked reply
// by one of magnum's logins (a chat session's `magnum comment` reply here
// among them), the latest of them made at AnsweredAt (a comment-marked
// one answers none of magnum's own findings).
type MagnumThread struct {
	RootID     int64     `json:"root_id"`
	URL        string    `json:"url,omitempty"`
	ReviewID   int64     `json:"review_id,omitempty"`
	LatestID   int64     `json:"latest_id"`
	LatestAt   time.Time `json:"latest_at"`
	Rebuttal   bool      `json:"rebuttal,omitempty"`
	Answered   bool      `json:"answered,omitempty"`
	AnsweredAt time.Time `json:"answered_at,omitzero"`
}

// AnsweredSince reports whether mt was answered after at (a read recorded
// before AnsweredAt was kept says answered, whenever it was).
func (mt MagnumThread) AnsweredSince(at time.Time) bool {
	return mt.Answered && (mt.AnsweredAt.IsZero() || mt.AnsweredAt.After(at))
}

// ThreadKey is the key of another reviewer's thread: its first comment and
// its latest.
func ThreadKey(root, latest int64) string { return fmt.Sprintf("thread:%d@%d", root, latest) }

// ReviewKey is the key of magnum's review of run.
func ReviewKey(run string) string { return "review:" + run }

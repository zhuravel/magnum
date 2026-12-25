package factoryread

// The factory's fix loops of your PRs, as the board, `magnum status` and the
// factory screen read them for a PR the factory fixes (DECISIONS "The
// screens read the factory's fix loop of a PR it fixes"): where each loop
// is (pr_work: its phase, head, cycle and cap), your opt-out of its fixes
// (pr_work.fix_off), the loop's own record (loop.json in the PR work's
// folder: who started it and when, the last report, the calls its fixer
// left you, its end and the attention it raised) and the merge of the
// parent it holds for your y (held-merge.json, with held-merge.diff beside
// it). A screen refreshes every few seconds over tens of PRs, so one call
// opens the registry once and reads every PR's row in one query, and reads
// the folders of the PRs asked for alone. It names the columns it reads and
// asks only for those the registry has: a factory of another build than the
// reader's (between `make build` and `magnum factory install`) that lacks
// one shows that field empty, never an unreadable PR.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// PR names one of your PRs as the factory keys its fix work: its
// repository (owner/name, any case) and its number.
type PR struct {
	Repo   string
	Number int
}

// key is p as FixLoops keys it: its repository in lower case and its
// number.
func (p PR) key() string { return strings.ToLower(p.Repo) + "#" + strconv.Itoa(p.Number) }

// FixAttention is the attention a loop of the factory's raised at its end
// on magnum's PR row, by request (fixwork.ReqFixAttention: the factory is
// who raised it): its words (Why), its cause (needs_you, capped, failed),
// when, when you lifted it (`magnum fix --done`; zero while it stands), when
// the factory read magnum's answer to the raise and the words of a raise
// magnum refused (Refused: magnum's PR row then keeps an attention of its
// own). Kept is the PR's head where the factory kept the attention itself
// and asked magnum for none, since magnum's row of an ineligible PR of a
// manual repository takes no attention of the factory's (the factory's
// fix_manual.go: keptHead); "" for one raised on magnum's row.
type FixAttention struct {
	Why, Cause           string
	At, Lifted, Answered time.Time
	Refused, Kept        string
}

// FixLoop is the factory's fix work on one of your PRs, as a reader of the
// PR's fix data shows it: the PR, its PR work row (Work, its id), where the
// loop is (Phase since PhaseAt, registry.PRWork*: idle, queued, fixing,
// local_review, pushing, reviewing or held), the head its cycle fixes (from
// pushing on, the head it pushed), its cycle of at most Cap, and your
// opt-out of the factory's fixes (Off; nil while it fixes the PR, and one
// whose value does not parse is still one, with no time or author). From
// the loop's record: when it started and who asked (By: "magnum fix",
// "autofix"), the last cycle's report (Report: the fixer's, under magnum's
// reviews directory), the calls that cycle's fixer left you (NeedsYou, in
// its own words: never put in an event or a log) and the threads among them
// that showed their answer (Answered), the calls earlier cycles left that
// the loop carries (Carried), what of the other reviewers' items its fixer
// did not get (OthersUnread), how it ended (Ended: done, needs_you, capped,
// failed, …; "" while it runs) and the attention its end raised
// (Attention). From the record of the fixer's turn of the loop's cycle
// (turn.json; an earlier cycle's says nothing): what the cycle did to the
// fixer's conversation (Context: "compacted 82% → 31%", as magnum's
// FixState.Context) and the push its settle confirms while GitHub does not
// answer (Confirm; nil otherwise). Verdict is the factory's open verdict of
// the PR (open.json, written for a watch of autofix = "open"; nil for
// none), which says when a fix it holds in line starts (Starts). HeldMerge
// is the merge of the parent the factory holds for your y (nil for none)
// and HeldDiff its held-merge.diff in the PR work's folder (never a path
// the record names; "" when it is missing or not a regular file, which e
// would not open). Unread says, in words, what of the loop's record could
// not be read ("" when all of it read): the rest still reads. Look is the
// look's raise of the PR's open ledger (pr_work.ledger_json): its raised
// keys, the message magnum stores for it and the calls it names
// (fixwork.Ledger.LookCalls), the backoff after its failed starts
// (fixwork.Ledger.StartFail), your stop's hold of autofix
// (fixwork.Ledger.Stopped) and the commits the factory kept of the PR's fix
// checkout (fixwork.Ledger.Kept), the rest of the ledger left out; zero when
// the ledger does not read. Holds are magnum's own threads the loop holds
// for you (the reversals it goes on beside: their calls are among Carried),
// which `magnum fix --decide` takes only once the loop ended
// (fixwork.WhileHeld says so while it runs). Defaults are the author's
// calls whose safer option the PR's fixers took by default: information,
// no call, whose threads `magnum fix --decide` takes once the loop ended.
// LocalDefaults are the defaults the fixers took on the local review's
// findings, information as well, which no thread carries. Autofix is what
// autofix = "own" last decided on a review of magnum's (autofix.json; zero
// for none, or one that does not read).
type FixLoop struct {
	PR            PR
	Work          int64
	Phase         string
	PhaseAt       time.Time
	Head          string
	Cycle, Cap    int
	Off           *fixwork.FixOff
	StartedAt     time.Time
	By, Report    string
	NeedsYou      []string
	Answered      []string
	Carried       []fixwork.FixCarry
	Holds         []fixwork.HeldThread
	Defaults      []fixwork.DefaultCall
	LocalDefaults []fixwork.LocalDefault
	OthersUnread  string
	Ended         string
	Attention     *FixAttention
	Context       string
	Confirm       *fixwork.FixConfirm
	Verdict       *fixwork.OpenVerdict
	HeldMerge     *fixwork.HeldMerge
	HeldDiff      string
	Unread        string
	Look          fixwork.Ledger
	// Unstarted says the loop has sent no turn yet (its record's unstarted),
	// and StartWait is why it waits to start (fixwork.StartWait*), as its
	// record says.
	Unstarted bool
	StartWait string
	// CodexMark is the factory's own Codex mark on the PR's work
	// (pr_work.codex_mark, fixwork.ParseCodexMark; nil for none, and in a
	// registry older than the column), kept until magnum's flag of the PR
	// reads back: the factory screen names it as the PR's flag.
	CodexMark *fixwork.CodexMark
	Autofix   Autofix
}

// Autofix is what the factory's autofix = "own" last decided on a review of
// magnum's of one PR (autofix.json in the PR work's folder, which the
// factory's fix_autofix.go writes): the run of the review it queued a loop
// on (Review), recorded at At, right before the queue, and the run of the one it refuses to queue a loop on for a
// reason that does not clear by itself (Refused), with that reason (Why:
// AutofixOwnPush, AutofixNoFixer; another word is a later build's). The
// review side's merge line reads the refusal: no fixer comes for that
// review.
type Autofix struct {
	Review  string    `json:"review"`
	At      time.Time `json:"at"`
	Refused string    `json:"refused"`
	Why     string    `json:"why"`
}

// Why autofix = "own" refuses a review for good (Autofix.Why).
const (
	AutofixOwnPush = "own_push" // a review of a head the loop itself pushed, or one a cycle of it fixed: the loop's own, and it ended
	AutofixNoFixer = "no_fixer" // no fixer can start on the PR: no fixer role its watch resolves, or its kind is off the PR
)

// Busy reports whether the loop holds an agent or a push (fixing,
// local_review, pushing: registry.PRWorkBusy), the phases a screen shows as
// the fixer at work, as it shows magnum's loop in its phase fixing.
func (l FixLoop) Busy() bool { return registry.PRWorkBusy(l.Phase) }

// KeptAttention is the message of the attention the loop's end kept for you
// itself (FixAttention.Kept), as magnum would store it
// (fixwork.AttentionMessage), while it stands: the loop is held for you
// with it, and it is not lifted. magnum's row of the PR holds none, so
// `magnum fix --done` and d lift it at the factory, with this message as
// the one you saw. "" for none.
func (l FixLoop) KeptAttention() string {
	if a := l.Attention; a == nil || a.Kept == "" || !a.Lifted.IsZero() || l.Phase != registry.PRWorkHeld {
		return ""
	}
	return fixwork.AttentionMessage(l.Attention.Why)
}

// Running reports whether the factory runs a fix loop on the PR: at work
// (Busy), waiting for magnum's re-review of its push, or with its next
// cycle in line; as magnum's loop row (engine.KVPRFix) exists in either of
// its phases. A first cycle in line is the factory's held fix (Queued), and
// a loop that ended (held for you, or idle) runs no more.
func (l FixLoop) Running() bool {
	return l.Busy() || l.Phase == registry.PRWorkReviewing || l.Phase == registry.PRWorkQueued && l.Cycle > 1
}

// Queued reports whether the factory holds a fix of the PR in line, its
// loop's first cycle not started yet (a drain, its pause, the fixer's
// paused kind, the GitHub budget, fix_max_active or a copy holds it): the
// place of magnum's held fix (engine.KVPRFixHeld).
func (l FixLoop) Queued() bool { return l.Phase == registry.PRWorkQueued && l.Cycle <= 1 }

// Starts is when the fix the factory holds in line on the PR starts
// (Queued), in the words of the factory's verdict (fixwork.QueuedFixWords:
// "when one of 2 fix loops is free (…)", "after the drain (…)"): the place
// of magnum's engine.HeldFixStarts. A verdict that says nothing of it (none,
// or one of another state) gives the verdict's own words when it names no
// hold, fixwork.QueuedFixNextTick. "" when no fix is held in line.
func (l FixLoop) Starts() string {
	if !l.Queued() {
		return ""
	}
	if v := l.Verdict; v != nil {
		if when, ok := strings.CutPrefix(v.Why, fixwork.QueuedFixWords); ok && when != "" {
			return when
		}
	}
	return fixwork.QueuedFixNextTick
}

// Starting reports whether the loop waits to start: in phase fixing with
// no turn sent yet (its record's unstarted). Its claim, its park of an
// earlier fixer or a hold keeps it there, and no fixer works: every reader
// says fixwork.StartingWord, never fixing.
func (l FixLoop) Starting() bool { return l.Phase == registry.PRWorkFixing && l.Unstarted }

// Doing is what the loop does now, in the factory's own words for the
// states only its loop has (PhaseDoing), and "starting: <why>" while it
// waits to start (Starting).
func (l FixLoop) Doing() string {
	if l.Starting() {
		return fixwork.StartingWords(l.StartWait)
	}
	return PhaseDoing(l.Phase, l.Cycle)
}

// StateDoing is PhaseDoing of loop st (a fixwork.FixState, the factory's
// or magnum's), and "starting: <why>" for the factory's loop that waits to
// start (FixState.Starting).
func StateDoing(st fixwork.FixState) string {
	if st.Starting {
		return fixwork.StartingWords(st.StartWait)
	}
	return PhaseDoing(st.Phase, st.Cycle)
}

// PhaseDoing is what a fix loop in phase at cycle does now, in the
// factory's own words for the states only its loop has (ruling R5 of T7):
// "local review" (a local round of the cycle runs on the fixer's change
// before its push), "pushing" (the push and its confirmation on GitHub)
// and "waits in line" (a next cycle queued for fix_max_active or a copy);
// "" for every other phase, magnum's fixing and reviewing among them,
// whose words are magnum's. A reader that shows magnum's loop row and the
// factory's loop alike (the status card) calls it on either.
func PhaseDoing(phase string, cycle int) string {
	switch {
	case phase == registry.PRWorkLocalReview:
		return "local review"
	case phase == registry.PRWorkPushing:
		return "pushing"
	case phase == registry.PRWorkQueued && cycle > 1:
		return "waits in line"
	}
	return ""
}

// Short is the loop at work as the board's state cell shows it, in the
// words of magnum's (fixwork.FixState.Short): "fixing 1/3 · fx-fixer" while
// the fixer works (role is the factory's fixer role; "fixing 1/3" with
// none), "fixing 1/3 · confirming b2b2b2b" while its settle confirms the
// push, "fixing 1/3 · local review" and "fixing 1/3 · pushing" in the
// phases only the factory has, "starting 1/3" while it waits to start
// (Starting); "" when the loop is not at work (Busy).
func (l FixLoop) Short(role string) string {
	if !l.Busy() {
		return ""
	}
	if doing := l.Doing(); doing != "" {
		role = doing
	}
	return fixwork.FixState{Cycle: l.Cycle, Cap: l.Cap, Role: role, Confirm: l.Confirm, Starting: l.Starting()}.Short()
}

// State is the loop as magnum's loop row has it (fixwork.FixState), for the
// words both owners share (the status card's fix line, fixwork.FixCalls):
// its cycle, cap and phase (the factory's own, which adds local_review,
// pushing and queued to magnum's fixing and reviewing), the head it fixes,
// who started it and when, the fixer role (role), the last report and the
// calls of its cycles, what the cycle did to the fixer's conversation, the
// push its settle confirms and what of the other reviewers' items its
// fixer did not get.
func (l FixLoop) State(role string) fixwork.FixState {
	return fixwork.FixState{Cycle: l.Cycle, Cap: l.Cap, Phase: l.Phase, Since: l.Head, Head: l.Head, By: l.By, Report: l.Report,
		StartedAt: l.StartedAt, NeedsYou: l.NeedsYou, Answered: l.Answered, Role: role, Context: l.Context, OthersUnread: l.OthersUnread,
		Carried: l.Carried, Confirm: l.Confirm, Starting: l.Starting(), StartWait: l.StartWait}
}

// FixLoops are the factory's fix loops ReadFixLoops or ReadEveryFixLoop
// read, by PR (Of): the registry's rows, read in one query, and each PR
// work's folder, read the first time its loop is asked for, so a screen
// that asks for a few loops of many rows reads those folders alone. A nil
// FixLoops holds none.
type FixLoops struct {
	l    paths.Layout
	mu   sync.Mutex
	rows map[string]FixLoop
	read map[string]bool
}

// Of is the factory's fix loop of PR number of repo (owner/name, any
// case), its PR work's folder read on the first call (readWork); false when
// the factory has no row of it, or it was not asked for.
func (ls *FixLoops) Of(repo string, number int) (FixLoop, bool) {
	if ls == nil {
		return FixLoop{}, false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	k := PR{Repo: repo, Number: number}.key()
	fl, ok := ls.rows[k]
	if ok && !ls.read[k] {
		readWork(ls.l, &fl)
		ls.rows[k], ls.read[k] = fl, true
	}
	return fl, ok
}

// Len is how many PRs' rows ls holds.
func (ls *FixLoops) Len() int {
	if ls == nil {
		return 0
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return len(ls.rows)
}

// Unreadable is what a reader shows of a PR the factory fixes when the
// factory's registry cannot be read (err, ReadFixLoops'): the factory's
// words, never magnum's state of the PR's fixes, which is from before the
// flip.
func Unreadable(err error) string {
	return "the factory fixes this PR, and its fix loop cannot be read (" + textx.Clip(err.Error(), unreadMax) + ")"
}

// unreadMax bounds the cause Unreadable and FixLoop.Unread quote (runes).
const unreadMax = 200

// fixLoopColumns are the pr_work columns ReadFixLoops reads, as the
// factory's schema names them; a registry that lacks one reads it as NULL.
var fixLoopColumns = []string{"id", "repo", "number", "fix_off", "phase", "phase_at", "head", "cycle", "cap", "ledger_json", "codex_mark"}

// ReadFixLoops reads the factory's fix loops of prs from layout l: the
// registry (Layout.FactoryDB) opened once, read only and never migrated,
// with one query for every PR's row, and the PR work's folder
// (Layout.FactoryPRWork) of each PR asked for that has a row, read through
// an os.Root of it so that no link leads out, when its loop is asked for
// (FixLoops.Of). A PR the factory has no row of reads nothing (Of: false),
// and so does every PR when the registry does not exist (no factory ever
// ran here) or has no PR work table (a factory older than it). A registry
// that cannot be opened or read is an error, which the caller says in words
// (Unreadable); what of a PR's folder does not read is said on its loop
// (FixLoop.Unread).
func ReadFixLoops(ctx context.Context, l paths.Layout, prs []PR) (*FixLoops, error) {
	if len(prs) == 0 {
		return &FixLoops{l: l}, nil
	}
	return readFixLoops(ctx, l, prs)
}

// ReadEveryFixLoop is ReadFixLoops of every PR the factory has a row of,
// for a reader that asks for loops in several passes of one refresh (the
// factory screen's frame: its tasks' PRs, then yours) and opens the
// registry once for all of them: the folders are still read only for the
// loops asked for.
func ReadEveryFixLoop(ctx context.Context, l paths.Layout) (*FixLoops, error) {
	return readFixLoops(ctx, l, nil)
}

// readFixLoops is ReadFixLoops of prs, or of every row for none.
func readFixLoops(ctx context.Context, l paths.Layout, prs []PR) (*FixLoops, error) {
	out := &FixLoops{l: l, rows: map[string]FixLoop{}, read: map[string]bool{}}
	db, ok, err := openPRWork(ctx, l.FactoryDB())
	if err != nil || !ok {
		return out, err
	}
	defer db.Close()
	cols, err := tableColumns(ctx, db, "pr_work")
	if err != nil {
		return nil, fmt.Errorf("read the factory's fix loops: %w", err)
	}
	asked := make(map[string]bool, len(prs))
	numbers := make([]any, 0, len(prs))
	for _, p := range prs {
		if !asked[p.key()] {
			asked[p.key()] = true
			numbers = append(numbers, p.Number)
		}
	}
	sel := make([]string, len(fixLoopColumns))
	for i, c := range fixLoopColumns {
		sel[i] = "NULL"
		if cols[c] {
			sel[i] = c
		}
	}
	q := "SELECT " + strings.Join(sel, ", ") + " FROM pr_work" //nolint:gosec // G202: fixLoopColumns or NULL, never input
	if cols["number"] && len(numbers) > 0 {
		q += " WHERE number IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(numbers)), ", ") + ")"
	} else {
		numbers = nil
	}
	rows, err := db.QueryContext(ctx, q, numbers...)
	if err != nil {
		return nil, fmt.Errorf("read the factory's fix loops: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		fl, err := scanFixLoop(rows)
		if err != nil {
			return nil, fmt.Errorf("read the factory's fix loops: %w", err)
		}
		if prs == nil || asked[fl.PR.key()] {
			out.rows[fl.PR.key()] = fl
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the factory's fix loops: %w", err)
	}
	return out, nil
}

// querier is what tableColumns reads with: the registry, or a read's
// transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// tableColumns are the columns of table in db (its PRAGMA table_info).
func tableColumns(ctx context.Context, db querier, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// scanFixLoop reads one row of fixLoopColumns into a loop: a NULL is the
// field's zero, a time that does not parse is none, an opt-out whose value
// does not parse is still one, and a ledger that does not parse has no
// raise (lookRaise).
func scanFixLoop(rows *sql.Rows) (FixLoop, error) {
	var id, number, cycle, capN sql.NullInt64
	var repo, off, phase, phaseAt, head, ledger, mark sql.NullString
	if err := rows.Scan(&id, &repo, &number, &off, &phase, &phaseAt, &head, &cycle, &capN, &ledger, &mark); err != nil {
		return FixLoop{}, err
	}
	fl := FixLoop{PR: PR{Repo: repo.String, Number: int(number.Int64)}, Work: id.Int64, Phase: phase.String, Head: head.String,
		Cycle: int(cycle.Int64), Cap: int(capN.Int64)}
	if phaseAt.String != "" {
		fl.PhaseAt, _ = store.ParseTime(phaseAt.String)
	}
	if off.String != "" {
		fl.Off = &fixwork.FixOff{}
		if json.Unmarshal([]byte(off.String), fl.Off) != nil {
			fl.Off = &fixwork.FixOff{}
		}
	}
	fl.Look = lookRaise(ledger.String)
	fl.CodexMark = fixwork.ParseCodexMark(mark.String) // one that does not parse is a mark still
	return fl, nil
}

// lookRaise is the look's raise of raw, a PR work's open ledger
// (FixLoop.Look): the raised keys, the message and the calls it names,
// the backoff after failed starts (StartFail, whose run may wait on you),
// your stop's hold of autofix (Stopped, which the wait's words say in place
// of a next try) and the commits the factory kept (Kept, which the PR's
// card names), by the ledger's JSON names; zero for none, or one that does
// not parse.
func lookRaise(raw string) fixwork.Ledger {
	var l struct {
		Raised    []string             `json:"raised"`
		RaisedMsg string               `json:"raised_msg"`
		LookCalls []fixwork.LookCall   `json:"look_calls"`
		StartFail *fixwork.StartFail   `json:"start_fail"`
		Stopped   *fixwork.StopHold    `json:"stopped"`
		Kept      []fixwork.KeptCommit `json:"kept"`
	}
	if raw == "" || json.Unmarshal([]byte(raw), &l) != nil {
		return fixwork.Ledger{}
	}
	return fixwork.Ledger{Raised: l.Raised, RaisedMsg: l.RaisedMsg, LookCalls: l.LookCalls, StartFail: l.StartFail, Stopped: l.Stopped, Kept: l.Kept}
}

// loopFile is what ReadFixLoops reads of a loop's record (the factory's
// fix_loop.go writes it, loop.json), by the record's JSON names.
type loopFile struct {
	StartedAt     time.Time              `json:"started_at"`
	By            string                 `json:"by"`
	Report        string                 `json:"report"`
	NeedsYou      []string               `json:"needs_you"`
	Answered      []string               `json:"answered"`
	Carried       []fixwork.FixCarry     `json:"carried"`
	Holds         []fixwork.HeldThread   `json:"holds"`
	Defaults      []fixwork.DefaultCall  `json:"defaults"`
	LocalDefaults []fixwork.LocalDefault `json:"local_defaults"`
	OthersUnread  string                 `json:"others_unread"`
	Ended         string                 `json:"ended"`
	Unstarted     bool                   `json:"unstarted"`
	StartWait     string                 `json:"start_wait"`
	Attention     *struct {
		Why      string    `json:"why"`
		Cause    string    `json:"cause"`
		At       time.Time `json:"at"`
		Lifted   time.Time `json:"lifted"`
		Answered time.Time `json:"answered"`
		Refused  string    `json:"refused"`
		Kept     string    `json:"kept"`
	} `json:"attention"`
}

// turnFile is what ReadFixLoops reads of the record of the fixer's turn
// (the factory's fix_session.go writes it, turn.json).
type turnFile struct {
	Cycle   int                 `json:"cycle"`
	Context string              `json:"context"`
	Confirm *fixwork.FixConfirm `json:"confirm"`
}

// The files of a PR work's folder ReadFixLoops reads: the loop's record,
// its turn's, its verdict, the held merge's and autofix = "own"'s (the
// factory's fix_loop.go, fix_session.go, fix_open.go, fix_held_merge.go and
// fix_autofix.go).
const (
	loopRecordFile = "loop.json"
	turnRecordFile = "turn.json"
	verdictFile    = "open.json"
	heldRecordFile = "held-merge.json"
	AutofixFile    = "autofix.json"
)

// readWork fills fl from the PR work's folder of its PR in layout l: its
// loop's record (a record that does not read is said in fl.Unread), the
// record of its cycle's turn, its verdict and autofix = "own"'s decision
// (each is none when it does not read: they only add words), and the merge
// it holds for your y, whose held-merge.diff is named only when it is a
// regular file there. A folder that does not exist holds none of them.
func readWork(l paths.Layout, fl *FixLoop) {
	dir := l.FactoryPRWork(fl.PR.Repo, fl.PR.Number)
	root, err := os.OpenRoot(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			fl.Unread = "the factory's PR work folder cannot be read (" + textx.Clip(err.Error(), unreadMax) + ")"
		}
		return
	}
	defer root.Close()
	switch b, err := readWithin(root, loopRecordFile); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		fl.Unread = "the factory's record of its fix loop (" + loopRecordFile + ") does not read (" + textx.Clip(err.Error(), unreadMax) + ")"
	default:
		var rec loopFile
		if err := json.Unmarshal(b, &rec); err != nil {
			fl.Unread = "the factory's record of its fix loop (" + loopRecordFile + ") does not read (" + textx.Clip(err.Error(), unreadMax) + ")"
			break
		}
		fl.StartedAt, fl.By, fl.Report, fl.NeedsYou, fl.Answered = rec.StartedAt, rec.By, rec.Report, rec.NeedsYou, rec.Answered
		fl.Carried, fl.Holds, fl.OthersUnread, fl.Ended = rec.Carried, rec.Holds, rec.OthersUnread, rec.Ended
		fl.Defaults, fl.LocalDefaults = rec.Defaults, rec.LocalDefaults
		fl.Unstarted, fl.StartWait = rec.Unstarted, rec.StartWait
		if a := rec.Attention; a != nil {
			fl.Attention = &FixAttention{Why: a.Why, Cause: a.Cause, At: a.At, Lifted: a.Lifted, Answered: a.Answered, Refused: a.Refused,
				Kept: a.Kept}
		}
	}
	if b, err := readWithin(root, turnRecordFile); err == nil {
		var t turnFile
		if json.Unmarshal(b, &t) == nil && t.Cycle == fl.Cycle {
			fl.Context, fl.Confirm = t.Context, t.Confirm
		}
	}
	if b, err := readWithin(root, verdictFile); err == nil {
		if v, ok := fixwork.ParseOpenVerdict(string(b)); ok {
			fl.Verdict = &v
		}
	}
	if b, err := readWithin(root, AutofixFile); err == nil {
		var a Autofix
		if json.Unmarshal(b, &a) == nil {
			fl.Autofix = a
		}
	}
	b, err := readWithin(root, heldRecordFile)
	if err != nil {
		return
	}
	h, ok := fixwork.ParseHeldMerge(string(b))
	if !ok {
		return
	}
	fl.HeldMerge = &h
	if fi, err := root.Lstat(fixwork.HeldMergeFile); err == nil && fi.Mode().IsRegular() {
		fl.HeldDiff = filepath.Join(dir, fixwork.HeldMergeFile)
	}
}

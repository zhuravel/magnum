package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The actions a click may ask for (Click.Action).
const (
	ClickReview  = "review"
	ClickRelease = "release"
)

// ClickKeep is how long Prune keeps a click's request and its record at
// least, whatever [daemon] keep_requests says: longer than any message
// offers its buttons, so a click that comes again always finds them.
const ClickKeep = 90 * 24 * time.Hour

// ClickReleased is the Outcome of a click whose slot was released.
const ClickReleased = "released"

// NewerCommit is why a click for a review ends when the PR's head is not
// the one it was offered for.
const NewerCommit = "the PR has a newer commit"

// Click is what one click in Slack did, by its Receipt: Action, on the PR
// PRID, and for a review the Head and the attention (its kind and since
// when) it was offered for, for a release the slot and its assignment.
// While EndedAt is nil the click binds what it started. Result is what it
// was told first, Outcome how it ended, and MovedTo the other head a round
// of its review found, or the commit its release reset the slot to.
type Click struct {
	Receipt        string
	Action         string
	PRID           int64
	Head           string
	Attention      string
	AttentionSince time.Time
	SlotID         int64
	AssignmentID   int64
	Result         string
	MovedTo        string
	At             time.Time
	EndedAt        *time.Time
	Outcome        string
}

// Moved reports whether the review of c is over for head, the PR's head
// now: that is another one than it was offered for, or its round found one.
func (c Click) Moved(head string) bool { return c.MovedTo != "" || head != c.Head }

// sameOffer reports whether c and d are clicks on one offer.
func (c Click) sameOffer(d Click) bool {
	return c.Action == d.Action && c.PRID == d.PRID && c.Head == d.Head && c.Attention == d.Attention &&
		FormatTime(c.AttentionSince) == FormatTime(d.AttentionSince) && c.SlotID == d.SlotID && c.AssignmentID == d.AssignmentID
}

var (
	// ErrReceiptUsed is returned for a receipt that did something else before.
	ErrReceiptUsed = errors.New("store: the receipt of another click")
	// ErrClickExpired is returned for a click whose request is too old to
	// be taken now: whoever clicked was told that nothing was done.
	ErrClickExpired = errors.New("store: the click's request is too old")
)

// OfferOverError refuses a click whose offer no longer stands, Why in plain
// words. It is an ErrConflict.
type OfferOverError struct{ Why string }

func (o OfferOverError) Error() string { return o.Why }

// Is reports whether target is ErrConflict.
func (o OfferOverError) Is(target error) bool { return target == ErrConflict }

func offerOver(format string, args ...any) error {
	return OfferOverError{Why: fmt.Sprintf(format, args...)}
}

var clickColumns = []string{"receipt", "action", "pr_id", "head_sha", "attention", "attention_since", "slot_id", "assignment_id",
	"result", "moved_to", "at", "ended_at", "outcome"}

func scanClick(sc scanner) (Click, error) {
	var c Click
	var since *time.Time
	var slot, assignment *int64
	err := sc.Scan(&c.Receipt, &c.Action, &c.PRID, &c.Head, &c.Attention, nullTime(&since), &slot, &assignment,
		&c.Result, &c.MovedTo, timeCol(&c.At), nullTime(&c.EndedAt), &c.Outcome)
	c.AttentionSince, c.SlotID, c.AssignmentID = Deref(since), Deref(slot), Deref(assignment)
	return c, err
}

// clickWhere is the newest click that where matches; ok is false for none.
func clickWhere(ctx context.Context, q querier, where string, args ...any) (c Click, ok bool, err error) {
	c, err = scanClick(q.QueryRowContext(ctx, "SELECT "+cols("", clickColumns)+" FROM click_receipts WHERE "+where+" ORDER BY rowid DESC LIMIT 1", args...))
	if errors.Is(err, sql.ErrNoRows) {
		return Click{}, false, nil
	}
	if err != nil {
		return Click{}, false, fmt.Errorf("a click's record: %w", err)
	}
	return c, true, nil
}

// ClickByReceipt is what the click of receipt did; ok is false when it was
// never taken.
func (s *Store) ClickByReceipt(ctx context.Context, receipt string) (c Click, ok bool, err error) {
	return clickWhere(ctx, s.db, "receipt = ?", receipt)
}

// OpenReviewClick is the click whose review of PR prID has not ended.
func (s *Store) OpenReviewClick(ctx context.Context, prID int64) (c Click, ok bool, err error) {
	return clickWhere(ctx, s.db, "action = ? AND pr_id = ? AND ended_at IS NULL", ClickReview, prID)
}

// OpenReleaseClick is the click whose release of slot slotID has not ended.
func (s *Store) OpenReleaseClick(ctx context.Context, slotID int64) (c Click, ok bool, err error) {
	return clickWhere(ctx, s.db, "action = ? AND slot_id = ? AND ended_at IS NULL", ClickRelease, slotID)
}

// OpenReviewClicks are the clicks whose reviews have not ended, oldest first.
func (s *Store) OpenReviewClicks(ctx context.Context) ([]Click, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols("", clickColumns)+" FROM click_receipts WHERE action = ? AND ended_at IS NULL ORDER BY rowid", ClickReview)
	if err != nil {
		return nil, fmt.Errorf("open review clicks: %w", err)
	}
	return collect(rows, scanClick)
}

// NoteClickMoved records the MovedTo of the open click of receipt. For a
// review that is the other head its round found: the review ends, also
// after a restart, whatever the PR's row says by then. For a release it is
// the commit the slot was reset to: from there on the release only goes on.
func (s *Store) NoteClickMoved(ctx context.Context, receipt, sha string) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE click_receipts SET moved_to = ? WHERE receipt = ? AND ended_at IS NULL", sha, receipt); err != nil {
		return fmt.Errorf("note the commit a click moved to: %w", err)
	}
	return nil
}

// EndClick ends the click of receipt with outcome; one that ended keeps its
// outcome.
func (s *Store) EndClick(ctx context.Context, receipt, outcome string) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE click_receipts SET ended_at = ?, outcome = ? WHERE receipt = ? AND ended_at IS NULL",
		FormatTime(s.now()), outcome, receipt); err != nil {
		return fmt.Errorf("end a click: %w", err)
	}
	return nil
}

// endSlotClicks ends the open release clicks of slot slotID with outcome.
func (s *Store) endSlotClicks(ctx context.Context, tx *sql.Tx, slotID int64, outcome string) error {
	_, err := tx.ExecContext(ctx, "UPDATE click_receipts SET ended_at = ?, outcome = ? WHERE slot_id = ? AND action = ? AND ended_at IS NULL",
		FormatTime(s.now()), outcome, slotID, ClickRelease)
	return err
}

// takeClick runs act and records click c, in one transaction, for a receipt
// that comes for the first time and in time (maxAge, from when its request
// came; 0 for any age). A receipt taken before returns its record and first
// false, and act does not run.
func (s *Store) takeClick(ctx context.Context, c Click, maxAge time.Duration, act func(tx *sql.Tx) error) (Click, bool, error) {
	if c.Receipt == "" || c.PRID == 0 {
		return Click{}, false, errors.New("take a click: a receipt and a PR are required")
	}
	first := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		prev, ok, err := clickWhere(ctx, tx, "receipt = ?", c.Receipt)
		switch {
		case err != nil:
			return err
		case ok && !prev.sameOffer(c):
			return ErrReceiptUsed
		case ok:
			c = prev
			return nil
		}
		if err := s.clickInTime(ctx, tx, c.Receipt, maxAge); err != nil {
			return err
		}
		if err := act(tx); err != nil {
			return err
		}
		first, c.At = true, s.now()
		_, err = tx.ExecContext(ctx, "INSERT INTO click_receipts ("+cols("", clickColumns)+") VALUES ("+placeholders(len(clickColumns))+")",
			c.Receipt, c.Action, c.PRID, c.Head, c.Attention, mustDB(c.AttentionSince), idOrNull(c.SlotID), idOrNull(c.AssignmentID),
			c.Result, c.MovedTo, FormatTime(c.At), nil, "")
		return mapErr(err)
	})
	if err != nil {
		return Click{}, false, err
	}
	return c, first, nil
}

func idOrNull(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// clickInTime refuses a receipt whose request came more than maxAge ago.
func (s *Store) clickInTime(ctx context.Context, tx *sql.Tx, receipt string, maxAge time.Duration) error {
	var created time.Time
	err := tx.QueryRowContext(ctx, "SELECT created_at FROM requests WHERE receipt = ?", receipt).Scan(timeCol(&created))
	switch {
	case maxAge == 0 || errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case s.now().Sub(created) > maxAge:
		return ErrClickExpired
	}
	return nil
}

// ReviewTake is a click for a review as TakeReviewClick takes it: Click,
// whose request came no more than MaxAge ago, moves its PR from
// needs_attention to state To with Set applied. AttentionKey is the
// key-value row that holds the attention's kind.
type ReviewTake struct {
	Click        Click
	MaxAge       time.Duration
	AttentionKey string
	To           string
	Set          func(*PRUpdate)
}

// TakeReviewClick takes a click for a review: in one transaction it
// compares the PR's head and its attention with the ones the click was
// offered for, moves the PR and records the click. first is false for a
// receipt taken before, whose record is returned and nothing done. An offer
// that no longer stands is an OfferOverError, a receipt of another click
// ErrReceiptUsed, and one that came too late ErrClickExpired.
func (s *Store) TakeReviewClick(ctx context.Context, t ReviewTake) (c Click, first bool, err error) {
	t.Click.Action = ClickReview
	c, first, err = s.takeClick(ctx, t.Click, t.MaxAge, func(tx *sql.Tx) error {
		if err := attentionStands(ctx, tx, t); err != nil {
			return err
		}
		u := &PRUpdate{Update{table: prTable}}
		if t.Set != nil {
			t.Set(u)
		}
		u.Where("head_sha", t.Click.Head)
		return s.apply(ctx, tx, prTable, t.Click.PRID, []string{PRNeedsAttention}, t.To, &u.Update)
	})
	if err != nil {
		return Click{}, false, fmt.Errorf("take a click for a review of pr %d: %w", t.Click.PRID, err)
	}
	return c, first, nil
}

// attentionStands is why the PR of t is not in the attention, or at the
// head, that its click was offered for (OfferOverError), nil when it is.
func attentionStands(ctx context.Context, tx *sql.Tx, t ReviewTake) error {
	var state, gh, head, kind string
	var raised *time.Time
	err := tx.QueryRowContext(ctx, `SELECT p.state, p.gh_state, p.head_sha, COALESCE((SELECT k.value FROM kv k WHERE k.key = ?), ''), `+attentionRaisedSQL+`
FROM prs p JOIN repos r ON r.id = p.repo_id WHERE p.id = ?`,
		t.AttentionKey, EventPRNeedsAttention, EventFactoryAttention, t.Click.PRID).Scan(&state, &gh, &head, &kind, nullTime(&raised))
	switch {
	case err != nil:
		return notFound(err, "pr", t.Click.PRID)
	case gh != GHOpen:
		return offerOver("the PR is not open any more")
	case state != PRNeedsAttention:
		return offerOver("the PR does not need your attention any more")
	case head != t.Click.Head:
		return offerOver(NewerCommit)
	case raised == nil || kind != t.Click.Attention || FormatTime(*raised) != FormatTime(t.Click.AttentionSince):
		return offerOver("the PR needs your attention again since, so this button is of an earlier time")
	}
	return nil
}

// ReleaseTake is a click for a release as TakeReleaseClick takes it: Click,
// whose request came no more than MaxAge ago. Steps is the subject of the
// release's steps.
type ReleaseTake struct {
	Click  Click
	MaxAge time.Duration
	Steps  string
}

// TakeReleaseClick takes a click for a release: in one transaction it
// checks that the slot is a held pool slot with the PR and the assignment
// the click was offered for, that neither is pinned, that no guard holds
// the slot and that no run of the PR is in flight, starts the release (the
// slot is releasing, its steps a new generation) and records the click. The
// results are those of TakeReviewClick. A slot in releasing is free for no
// claim, so nobody gets it before the release ends.
func (s *Store) TakeReleaseClick(ctx context.Context, t ReleaseTake) (c Click, first bool, err error) {
	t.Click.Action = ClickRelease
	c, first, err = s.takeClick(ctx, t.Click, t.MaxAge, func(tx *sql.Tx) error {
		if err := assignmentStands(ctx, tx, t.Click, SlotHeld); err != nil {
			return err
		}
		u := &SlotUpdate{Update{table: slotTable}}
		u.Where("pr_id", t.Click.PRID)
		if err := s.apply(ctx, tx, slotTable, t.Click.SlotID, []string{SlotHeld}, SlotReleasing, &u.Update); err != nil {
			return err
		}
		_, err := s.appendEvent(ctx, tx, Event{Level: "info", Subject: &t.Steps, Kind: KindStepReset, Message: "new step generation"})
		return err
	})
	if err != nil {
		return Click{}, false, fmt.Errorf("take a click for a release of slot %d: %w", t.Click.SlotID, err)
	}
	return c, first, nil
}

// assignmentStands is why the slot of click c is not the one it was offered
// for, in state, or not free to go (OfferOverError), nil when it is.
func assignmentStands(ctx context.Context, tx *sql.Tx, c Click, state string) error {
	sl, err := scanSlot(tx.QueryRowContext(ctx, "SELECT "+cols("", slotColumns)+" FROM slots WHERE id = ?", c.SlotID))
	if err != nil {
		return notFound(err, "slot", c.SlotID)
	}
	if why := slotStays(sl, c.PRID, state); why != "" {
		return offerOver("%s", why)
	}
	var assignment int64
	var pinned bool
	var runs int
	args := append([]any{c.SlotID}, anys(activeRunStates)...)
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT a.id FROM assignments a WHERE a.slot_id = ? AND a.pr_id = p.id AND a.ended_at IS NULL), 0), p.pinned,
  (SELECT COUNT(*) FROM runs r WHERE r.pr_id = p.id AND r.state IN (`+placeholders(len(activeRunStates))+`))
FROM prs p WHERE p.id = ?`, append(args, c.PRID)...).Scan(&assignment, &pinned, &runs)
	switch {
	case err != nil:
		return notFound(err, "pr", c.PRID)
	case assignment != c.AssignmentID:
		return offerOver("slot %s was given out again since", sl.Name)
	case pinned:
		return offerOver("the PR of slot %s is pinned", sl.Name)
	case runs > 0:
		return offerOver("an agent works on the PR of slot %s", sl.Name)
	}
	return nil
}

// slotStays is why slot sl is no unpinned pool slot of the PR prID in state
// that nothing holds ("" when it is one).
func slotStays(sl Slot, prID int64, state string) string {
	switch {
	case sl.Kind != SlotKindPool:
		return fmt.Sprintf("%s is a worktree of one PR, not a pool slot", sl.Name)
	case Deref(sl.PRID) != prID:
		return fmt.Sprintf("slot %s no longer holds the PR", sl.Name)
	case sl.State != state:
		return fmt.Sprintf("slot %s is %s, not %s", sl.Name, sl.State, state)
	case sl.Pinned:
		return fmt.Sprintf("slot %s is pinned", sl.Name)
	case Deref(sl.HoldReason) != "":
		return fmt.Sprintf("slot %s is held (%s)", sl.Name, *sl.HoldReason)
	}
	return ""
}

// ReleaseClickStands is nil while the release of click c may still reset its
// slot: the slot is releasing for the PR and the assignment of c, neither is
// pinned, nothing holds the slot and no run of the PR is in flight. Else it
// is an OfferOverError.
func (s *Store) ReleaseClickStands(ctx context.Context, c Click) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return assignmentStands(ctx, tx, c, SlotReleasing) })
}

// EndReleaseClick ends the click of a release that did not go on, because
// of why, and gives the slot back to its PR (releasing to held), in one
// transaction. The release's own error leaves the slot's row: nothing is
// wrong with the slot.
func (s *Store) EndReleaseClick(ctx context.Context, c Click, why string) error {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		u := &SlotUpdate{Update{table: slotTable}}
		u.Set("last_error", nil)
		if err := s.apply(ctx, tx, slotTable, c.SlotID, []string{SlotReleasing}, SlotHeld, &u.Update); err != nil {
			return err
		}
		return s.endSlotClicks(ctx, tx, c.SlotID, why)
	})
	if err != nil {
		return fmt.Errorf("give slot %d back: %w", c.SlotID, err)
	}
	return nil
}

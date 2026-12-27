package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ClickReview is the action a click may ask for (Click.Action).
const ClickReview = "review"

// ClickKeep is how long after a click's end Prune keeps its request and its
// record at least, whatever [daemon] keep_requests says: longer than any message
// offers its buttons, so a click that comes again always finds them.
const ClickKeep = 90 * 24 * time.Hour

// NewerCommit is why a click for a review ends when the PR's head is not
// the one it was offered for.
const NewerCommit = "the PR has a newer commit"

// Click is what one click in Slack did, by its Receipt: Action, on the PR
// PRID, at the Head and in the attention (its kind and since when) it was
// offered for. While EndedAt is nil the click binds what it started. Result
// is what it was told first, Outcome how it ended, and MovedTo the other
// head a round of its review found.
type Click struct {
	Receipt        string
	Action         string
	PRID           int64
	Head           string
	Attention      string
	AttentionSince time.Time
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
		FormatTime(c.AttentionSince) == FormatTime(d.AttentionSince)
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

var clickColumns = []string{"receipt", "action", "pr_id", "head_sha", "attention", "attention_since",
	"result", "moved_to", "at", "ended_at", "outcome"}

func scanClick(sc scanner) (Click, error) {
	var c Click
	var since *time.Time
	err := sc.Scan(&c.Receipt, &c.Action, &c.PRID, &c.Head, &c.Attention, nullTime(&since),
		&c.Result, &c.MovedTo, timeCol(&c.At), nullTime(&c.EndedAt), &c.Outcome)
	c.AttentionSince = Deref(since)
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

// OpenReviewClicks are the clicks whose reviews have not ended, oldest first.
func (s *Store) OpenReviewClicks(ctx context.Context) ([]Click, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols("", clickColumns)+" FROM click_receipts WHERE action = ? AND ended_at IS NULL ORDER BY rowid", ClickReview)
	if err != nil {
		return nil, fmt.Errorf("open review clicks: %w", err)
	}
	return collect(rows, scanClick)
}

// NoteClickMoved records the other head (MovedTo) that the round of the open
// click of receipt found: the review ends, also after a restart, whatever
// the PR's row says by then.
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
			c.Receipt, c.Action, c.PRID, c.Head, c.Attention, mustDB(c.AttentionSince),
			c.Result, c.MovedTo, FormatTime(c.At), nil, "")
		return mapErr(err)
	})
	if err != nil {
		return Click{}, false, err
	}
	return c, first, nil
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
// that no longer stands, or that another click took, is an OfferOverError,
// a receipt of another click
// ErrReceiptUsed, and one that came too late ErrClickExpired.
func (s *Store) TakeReviewClick(ctx context.Context, t ReviewTake) (c Click, first bool, err error) {
	t.Click.Action = ClickReview
	c, first, err = s.takeClick(ctx, t.Click, t.MaxAge, func(tx *sql.Tx) error {
		if err := attentionStands(ctx, tx, t); err != nil {
			return err
		}
		if _, taken, err := clickWhere(ctx, tx, "action = ? AND pr_id = ? AND head_sha = ? AND attention = ? AND attention_since = ?",
			ClickReview, t.Click.PRID, t.Click.Head, t.Click.Attention, FormatTime(t.Click.AttentionSince)); err != nil || taken {
			return cmp.Or(err, offerOver("another click took this button's review already"))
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

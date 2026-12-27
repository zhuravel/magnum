package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ClickKeep is how long after a click Prune keeps its request and its
// record at least, whatever [daemon] keep_requests says: longer than any message
// offers its buttons, so a click that comes again always finds them.
const ClickKeep = 90 * 24 * time.Hour

// NewerCommit refuses a click for a review of a PR whose head is not the
// one its button was made for.
const NewerCommit = "the PR has a newer commit"

// Click is one click in Slack that forced a review, by its Receipt: of the
// PR PRID, at the Head and in the attention (its kind and since when) its
// button was made for. Result is what it was told, At when it was taken.
// The review is an ordinary forced one: nothing binds it to the click.
type Click struct {
	Receipt        string
	PRID           int64
	Head           string
	Attention      string
	AttentionSince time.Time
	Result         string
	At             time.Time
}

// sameOffer reports whether c and d are clicks on one offer.
func (c Click) sameOffer(d Click) bool {
	return c.PRID == d.PRID && c.Head == d.Head && c.Attention == d.Attention && FormatTime(c.AttentionSince) == FormatTime(d.AttentionSince)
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

var clickColumns = []string{"receipt", "pr_id", "head_sha", "attention", "attention_since", "result", "at"}

// clickWhere is the click that where matches; ok is false for none.
func clickWhere(ctx context.Context, q querier, where string, args ...any) (c Click, ok bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT "+cols("", clickColumns)+" FROM click_receipts WHERE "+where, args...).
		Scan(&c.Receipt, &c.PRID, &c.Head, &c.Attention, timeCol(&c.AttentionSince), &c.Result, timeCol(&c.At))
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

// ClickOnOffer is the click that took the offer x was made for (its PR,
// head and attention), whatever its receipt; ok is false while none did.
func (s *Store) ClickOnOffer(ctx context.Context, x Click) (c Click, ok bool, err error) {
	return clickOnOffer(ctx, s.db, x)
}

func clickOnOffer(ctx context.Context, q querier, x Click) (Click, bool, error) {
	return clickWhere(ctx, q, "pr_id = ? AND head_sha = ? AND attention = ? AND attention_since = ?",
		x.PRID, x.Head, x.Attention, FormatTime(x.AttentionSince))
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
// whose request came no more than MaxAge ago (0 for any age), moves its PR
// from needs_attention to state To with Set applied, and the key-value rows
// Drop go. AttentionKey is the row that holds the attention's kind.
type ReviewTake struct {
	Click        Click
	MaxAge       time.Duration
	AttentionKey string
	To           string
	Set          func(*PRUpdate)
	Drop         []string
}

// TakeReviewClick takes a click for a review: in one transaction it
// compares the PR's head and its attention with the ones the click was
// offered for, moves the PR and records the click. first is false for a
// receipt taken before, whose record is returned and nothing done. An offer
// that no longer stands, or that another click took, is an OfferOverError,
// a receipt of another click ErrReceiptUsed, and one that came too late
// ErrClickExpired.
func (s *Store) TakeReviewClick(ctx context.Context, t ReviewTake) (c Click, first bool, err error) {
	c = t.Click
	if c.Receipt == "" || c.PRID == 0 {
		return Click{}, false, errors.New("take a click: a receipt and a PR are required")
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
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
		if err := s.clickInTime(ctx, tx, c.Receipt, t.MaxAge); err != nil {
			return err
		}
		if err := attentionStands(ctx, tx, t); err != nil {
			return err
		}
		if _, taken, err := clickOnOffer(ctx, tx, c); err != nil || taken {
			return cmp.Or(err, offerOver("another click took this button's review already"))
		}
		first, c.At = true, s.now()
		return s.forceClicked(ctx, tx, t, c)
	})
	if err != nil {
		return Click{}, false, fmt.Errorf("take a click for a review of pr %d: %w", t.Click.PRID, err)
	}
	return c, first, nil
}

// forceClicked moves the PR of t and records its click c.
func (s *Store) forceClicked(ctx context.Context, tx *sql.Tx, t ReviewTake, c Click) error {
	u := &PRUpdate{Update{table: prTable}}
	if t.Set != nil {
		t.Set(u)
	}
	u.Where("head_sha", c.Head)
	if err := s.apply(ctx, tx, prTable, c.PRID, []string{PRNeedsAttention}, t.To, &u.Update); err != nil {
		return err
	}
	for _, key := range t.Drop {
		if _, err := tx.ExecContext(ctx, "DELETE FROM kv WHERE key = ?", key); err != nil {
			return fmt.Errorf("delete kv %s: %w", key, err)
		}
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO click_receipts ("+cols("", clickColumns)+") VALUES ("+placeholders(len(clickColumns))+")",
		c.Receipt, c.PRID, c.Head, c.Attention, FormatTime(c.AttentionSince), c.Result, FormatTime(c.At))
	return mapErr(err)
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

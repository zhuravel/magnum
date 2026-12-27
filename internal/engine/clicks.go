package engine

// Requests that a click in Slack sent (DECISIONS "magnum takes a review from
// a click in Slack"): a review of a parked PR, one click for one act. It
// carries the click's receipt, who clicked and what its button was made for.
// The daemon checks who against its own [buttons] config before anything
// else, whatever program sent the request, and the registry compares the
// rest with the rows as they are in the transaction that changes the state
// (store.TakeReviewClick). No other request is taken from Slack.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// SurfaceSlack is the surface of a request a click in Slack sent. Only
// ReqReview takes it.
const SurfaceSlack = "slack"

const (
	// clickReceiptMax bounds a click's receipt, in bytes.
	clickReceiptMax = 200
	// clickTTL is how long a click's request may wait for the daemon: after
	// that whoever clicked was told that nothing was done.
	clickTTL = 30 * time.Minute
)

// Click is what the request of a click in Slack carries beside what its
// button was made for (the payload's Expect): every field, or none for a
// request of anything else.
type Click struct {
	Surface string   `json:"surface,omitempty"` // SurfaceSlack, or "" for a request given elsewhere
	Receipt string   `json:"receipt,omitempty"` // the click's id: one receipt acts once
	By      *ClickBy `json:"by,omitempty"`
}

// ClickBy is who clicked: the ids of the Slack team and user.
type ClickBy struct {
	Team string `json:"team"`
	User string `json:"user"`
}

// RequestReceipt is the receipt of the click in Slack that sent the request,
// "" for one given elsewhere: the registry keeps it on the request
// (store.Receipted).
func (c Click) RequestReceipt() string {
	if c.Surface != SurfaceSlack {
		return ""
	}
	return c.Receipt
}

// checkClick refuses half a click: a request of surface slack without its
// receipt, who clicked or what its button was made for (offered), and one
// of another surface that has any of them.
func checkClick(c Click, offered bool) error {
	switch {
	case c.Surface == "" && c.Receipt == "" && c.By == nil && !offered:
		return nil
	case c.Surface != SurfaceSlack:
		return errors.New("a request with a receipt, who clicked or what a button was made for is a click's: its surface is slack")
	case c.Receipt == "" || len(c.Receipt) > clickReceiptMax || c.By == nil || !offered:
		return errors.New("a request from Slack names its receipt, who clicked and what its button was made for")
	}
	return nil
}

// notFromSlack refuses req when a click in Slack sent it and it is no
// review: nothing else has a button.
func notFromSlack(req store.Request) error {
	var p struct {
		Surface string `json:"surface"`
	}
	// A review checks its own, and a payload that does not parse is its
	// handler's to refuse.
	if req.Kind != ReqReview && json.Unmarshal(req.Payload, &p) == nil && p.Surface != "" {
		return fmt.Errorf("a %s request is not taken from Slack: do it in magnum", req.Kind)
	}
	return nil
}

// mayClick refuses the click c, before any effect, while the buttons are off
// or when somebody else than the configured user clicked. A click that was
// taken before passes, whatever [buttons] says by now: it only gets its
// first result, or a restart cut it and it ends.
func (e *Engine) mayClick(ctx context.Context, c Click) error {
	_, taken, err := e.st.ClickByReceipt(ctx, c.Receipt)
	switch {
	case err != nil:
		return e.clickFailed(ctx, err, c)
	case taken:
		return nil
	}
	b := e.cfg.Buttons
	switch {
	case !b.Enabled:
		return errors.New("buttons in Slack are off ([buttons] enabled): do it in magnum")
	case b.SlackTeam == "" || b.SlackUser == "" || c.By.Team != b.SlackTeam || c.By.User != b.SlackUser:
		return errors.New("only the Slack user of [buttons] may click")
	}
	return nil
}

// clickUnread answers a click when magnum could not read or write what it
// needs: the error, which may name a path, goes to the log alone.
const clickUnread = "magnum could not read the PR's state, so nothing was done: its log says why"

// unreadError is the refusal of a request because something could not be
// read. Its text may hold the read's own error, so a click is told
// clickUnread instead.
type unreadError struct{ error }

func (u unreadError) Unwrap() error { return u.error }

// clickFailed logs err, which kept a click from its act, and is what the
// click is told.
func (e *Engine) clickFailed(ctx context.Context, err error, c Click) error {
	e.warnUnlessStopped(ctx, err, "a click in Slack: nothing was done", "receipt", c.Receipt)
	return errors.New(clickUnread)
}

// clickRefused says the registry's refusal err of click c in plain words.
func (e *Engine) clickRefused(ctx context.Context, err error, c Click) error {
	if over, ok := errors.AsType[store.OfferOverError](err); ok {
		return over
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrClickExpired):
		return fmt.Errorf("the click waited longer than %s for magnum: nothing was done", humanDuration(clickTTL))
	case errors.Is(err, store.ErrReceiptUsed):
		return errors.New("this click did something else before: nothing was done")
	}
	return e.clickFailed(ctx, err, c)
}

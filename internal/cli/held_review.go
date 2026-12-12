package cli

// The strict review magnum holds for you (the engine's held_review.go), as
// the board reads and acts on it: its row (engine.KVPRScopeHold), P's post
// bound to its head, and T's edit with its judge, whose pane then opens.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// heldWait bounds the wait for the daemon's answer to P or T on a held
// review: a post checks and posts the review, an edit may restore the
// judge first.
const heldWait = 5 * time.Minute

// boardScopeHold fills row's held review: the scope and the head of the
// review magnum holds for you on PR prID; nothing when none reads.
func boardScopeHold(ctx context.Context, st *store.Store, prID int64, row *tui.PRBoardRow) {
	raw, ok, err := st.GetKV(ctx, engine.KVPRScopeHold(prID))
	if err != nil || !ok {
		return
	}
	if h, ok := engine.ParseScopeHold(raw); ok {
		row.HeldReview, row.HeldReviewHead = h.Scope, h.Head
	}
}

// heldMain sends the daemon a held review's request (engine.ReqPostHeld,
// engine.ReqTalkHeld) and prints its answer.
func heldMain(ctx context.Context, c *Context, d *actDeps, kind string, payload any) int {
	res, err := d.reqs().send(ctx, kind, payload, reqSend{Wait: heldWait, Poll: d.quickPoll(), NeedDaemon: true})
	switch {
	case err != nil:
		return cmdFail(c, "held-review", err)
	case res.Failed():
		return cmdFail(c, "held-review", errors.New(res.Result()))
	case res.Pending():
		return cmdFail(c, "held-review", fmt.Errorf("the daemon has not answered within %s (request %d): look at the board again shortly", heldWait, res.ID()))
	}
	fmt.Fprintln(c.Stdout, res.Result())
	return 0
}

// PostHeld posts the review magnum holds for you on the PR, bound to head,
// the head P's question named; the screen asked first.
func (s *screenActions) PostHeld(ctx context.Context, ref, head string) (tui.ActionResult, error) {
	return s.do(ctx, "held-review", func(ctx context.Context, c *Context, d *actDeps) int {
		return heldMain(ctx, c, d, engine.ReqPostHeld, engine.PostHeldPayload{PRTarget: engine.PRTarget{Ref: ref}, Head: head})
	})
}

// TalkHeld has the judge of the review magnum holds for you on the PR
// edit it with you, then opens the judge's pane, as `magnum open` does;
// the screen asked first.
func (s *screenActions) TalkHeld(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.do(ctx, "held-review", func(ctx context.Context, c *Context, d *actDeps) int {
		if code := heldMain(ctx, c, d, engine.ReqTalkHeld, engine.TalkHeldPayload{PRTarget: engine.PRTarget{Ref: ref}}); code != 0 {
			return code
		}
		return openMain(ctx, c, d, ref, openOpts{timeout: heldWait})
	})
}

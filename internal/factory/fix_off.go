package factory

// The opt-outs agent sessions made (`magnum fix --off` by a session:
// fixwork.FixOff.Session) end by themselves (DECISIONS "A switch-off by an
// agent session is no decision of yours"): each tick, before a request or
// the fix lane reads an opt-out, and with the panes down too, clears each
// one somebody else reviewed the PR after, and each one whose time is up.
// The look and autofix of the same tick then take the PR as any other. Yours
// stays until `magnum fix --on`.

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// endSessionOffs clears the sessions' opt-outs that are over (the file's
// doc), each with a fix.on event that says why. A PR magnum's registry does
// not give in this pass has only its time to go by.
func (e *Engine) endSessionOffs(ctx context.Context) {
	if e.d.Fixes == nil {
		return
	}
	rows, err := e.reg.PRWorkIn(ctx, allPRWorkPhases...)
	if err != nil {
		e.log.Warn("the PRs' fix opt-outs cannot be read", "err", err)
		return
	}
	for _, w := range rows {
		if ctx.Err() != nil {
			return
		}
		e.offNow(ctx, w)
	}
}

// offNow is PR work w's opt-out as a decision reads it. A session's that is
// over (offOver) is none: its record is cleared here, with a fix.on event
// that says why, also before the next tick's sweep gets to it, since the
// requests and rounds of one tick can take minutes. A record that changed
// since w was read stays, and is the answer.
func (e *Engine) offNow(ctx context.Context, w registry.PRWork) *fixwork.FixOff {
	why, over := e.offOver(ctx, w, w.FixOff)
	if !over {
		return w.FixOff
	}
	if cur, err := e.reg.PRWorkByID(ctx, w.ID); err == nil && (cur.FixOff == nil || !cur.FixOff.Since.Equal(w.FixOff.Since) || cur.FixOff.Session != w.FixOff.Session) {
		return cur.FixOff
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.FixOff(nil) }); err != nil {
		e.log.Warn("a session's fix opt-out does not end", "work", w.ID, "err", err)
		return nil
	}
	e.event(ctx, w.TaskID, "fix.on", registry.PhaseInfo, workKey(w)+": the factory fixes the PR again: "+w.FixOff.Who()+" had switched its fixes off, and "+why)
	return nil
}

// offOver reports whether o, the opt-out of PR work w, is a session's that
// is over, and why (fixwork.FixOff.Over).
func (e *Engine) offOver(ctx context.Context, w registry.PRWork, o *fixwork.FixOff) (why string, over bool) {
	if o == nil || o.Session == "" {
		return "", false
	}
	reviews, own := e.reviewsOf(ctx, w)
	return o.Over(e.now(), reviews, own)
}

// offWhy says who took a PR out of the factory's fixes with o.
func offWhy(o *fixwork.FixOff) string { return o.Who() + " took the PR out of the factory's fixes" }

// offClock is a time of an opt-out as its words show it.
func offClock(t time.Time) string { return t.Local().Format("Jan 2 15:04") }

// offEndsWords is how o ends by itself, as the end of a sentence; "" for one
// that stays until --on.
func offEndsWords(o *fixwork.FixOff) string {
	if ends := o.Ends(offClock); ends != "" {
		return "; " + ends
	}
	return ""
}

// offSince says who made o, since when, and how it ends by itself.
func offSince(o *fixwork.FixOff) string {
	return o.Who() + " switched them off, since " + offClock(o.Since) + offEndsWords(o)
}

// offRefusal is a fix's refusal on the PR label while o keeps it out of the
// factory's fixes: who took it out, since when, how that ends by itself,
// and your move.
func offRefusal(o *fixwork.FixOff, label string) string {
	return fmt.Sprintf("%s took %s out of the factory's fixes (since %s%s): switch them on first (`magnum fix --on %s`)",
		o.Who(), label, offClock(o.Since), offEndsWords(o), label)
}

// reviewsOf are PR work w's latest reviews per reviewer, as magnum's poll
// read them, and whether a login is no other reviewer's: magnum's own
// (magnumLogins), yours, or the PR's author's.
func (e *Engine) reviewsOf(ctx context.Context, w registry.PRWork) ([]store.LatestReview, func(string) bool) {
	var look FixLook
	var err error
	if e.d.Fixes != nil {
		look, err = e.d.Fixes.FixLook(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	}
	if err != nil || !look.Found {
		return nil, func(string) bool { return true }
	}
	own := append(e.magnumLogins(w, look.fixPR()), e.cfg.SelfLogins()...)
	if a := store.Deref(look.PR.AuthorLogin); a != "" {
		own = append(own, a)
	}
	return look.PR.LatestReviews, func(login string) bool {
		return slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, login) })
	}
}

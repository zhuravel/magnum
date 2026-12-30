package engine

// The PR's opt-out of the fix job (KVPRFixOff: `magnum fix --off`) as every
// reader of the engine reads it. An agent session's ends by itself, by the
// rule both daemons share (fixwork.FixOff.Over): the first read after its
// end clears it and says why (fix.on), so no reader ever takes one that is
// over for yours.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// endSessionOffs ends the sessions' opt-outs that are over, each tick: the
// screens, `magnum status` and the PR's status comment read the row itself,
// so none of them shows one past its end. A PR magnum does not fix keeps its
// row, which the factory imported and ends itself.
func (e *Engine) endSessionOffs(ctx context.Context) {
	keys, err := e.st.KVKeys(ctx, "pr.*.fix_off")
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the PRs' fix opt-outs")
		return
	}
	for _, k := range keys {
		var id int64
		if _, err := fmt.Sscanf(k, "pr.%d.", &id); err != nil || KVPRFixOff(id) != k {
			continue
		}
		if _, _, owned, err := e.fixOwner(ctx, id); err != nil || owned {
			continue
		}
		if _, _, err := e.fixOff(ctx, id); err != nil {
			e.warnUnlessStopped(ctx, err, "end a session's fix opt-out")
		}
	}
}

// fixOff reads the PR's opt-out of the fix job; ok is false when it has
// none, or a session's that is over, which it clears (not in a dry run). It
// clears only the row it read: one made meanwhile, yours say, stands.
func (e *Engine) fixOff(ctx context.Context, prID int64) (o FixOff, ok bool, err error) {
	key := KVPRFixOff(prID)
	raw, found, err := e.st.GetKV(ctx, key)
	if err != nil || !found {
		return FixOff{}, false, err
	}
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		return FixOff{}, false, fmt.Errorf("fix opt-out %s: %w", key, err)
	}
	if o.Session == "" {
		return o, true, nil
	}
	pr, repo, reviews, own := e.reviewsOf(ctx, prID)
	why, over := o.Over(e.now(), reviews, own)
	if !over {
		return o, true, nil
	}
	if e.d.DryRun {
		return FixOff{}, false, nil
	}
	switch ended, err := e.st.DeleteKVIf(ctx, key, raw); {
	case err != nil:
		return o, true, err
	case !ended:
		return e.fixOff(ctx, prID)
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "fix.on", "fix is on again: "+o.Who()+" had switched it off, and "+why, nil)
	return FixOff{}, false, nil
}

// switchFixOff sets the PR's opt-out as p asks it (a dry run says what it
// would do). A session's never replaces one that stands, yours or another
// session's.
func (e *Engine) switchFixOff(ctx context.Context, repo store.Repo, pr store.PR, p FixPayload) (string, error) {
	o := fixwork.NewFixOff(e.now(), p.OffAt, p.Session)
	clock := func(t time.Time) string { return t.Local().Format("Jan 2 15:04") }
	ends := func(o *FixOff) string {
		if words := o.Ends(clock); words != "" {
			return "; " + words
		}
		return ""
	}
	if o.Session != "" {
		switch cur, off, err := e.fixOff(ctx, pr.ID); {
		case err != nil: // one that does not read may be yours
			return "", err
		case off:
			return fmt.Sprintf("fix was off for PR #%d: %s switched it off, since %s%s", pr.Number, cur.Who(), clock(cur.Since), ends(&cur)), nil
		}
	}
	if p.DryRun {
		return fmt.Sprintf("dry run: would switch fix off for PR #%d%s", pr.Number, ends(&o)), nil
	}
	if err := e.setFixOff(ctx, pr.ID, o); err != nil {
		return "", err
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "fix.off", o.Who()+" switched fix off: autofix leaves the PR alone"+ends(&o),
		map[string]any{"by": o.By, "session": o.Session})
	answer := fmt.Sprintf("fix is off for PR #%d: autofix leaves it to you; `magnum fix --on` lifts it%s", pr.Number, ends(&o))
	if st, _, ok, err := e.fixRow(ctx, pr.ID); err == nil && ok { // fix_loop.go: offEnds, at the loop's cycle boundary
		answer += "; " + offLoopWords(st, fmt.Sprintf("%s#%d", repo.FullName(), pr.Number))
	}
	return answer, nil
}

// switchFixOn clears the PR's opt-out as p asks it (a dry run says what it
// would do). A session that names itself lifts its own alone: yours, or
// another session's, stays.
func (e *Engine) switchFixOn(ctx context.Context, repo store.Repo, pr store.PR, p FixPayload) (string, error) {
	if p.Session != "" {
		switch cur, off, err := e.fixOff(ctx, pr.ID); {
		case err != nil:
			return "", err
		case !off:
			return fmt.Sprintf("fix was on for PR #%d", pr.Number), nil
		case cur.Session != fixwork.SessionName(p.Session):
			return fmt.Sprintf("fix stays off for PR #%d: %s switched it off, since %s, not this session", pr.Number, cur.Who(),
				cur.Since.Local().Format("Jan 2 15:04")), nil
		}
	}
	if p.DryRun {
		return fmt.Sprintf("dry run: would switch autofix on again for PR #%d", pr.Number), nil
	}
	if err := e.clearFixOff(ctx, pr.ID); err != nil {
		return "", err
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "fix.on", "fix switched on again by magnum fix --on", nil)
	return fmt.Sprintf("autofix is on again for PR #%d", pr.Number), nil
}

// reviewsOf are PR prID's latest reviews per reviewer, as the poll read
// them, and whether a login is no other reviewer's: magnum's own
// (ownLogins, the fixer App's), yours, or the PR's author's. A PR the
// registry does not give has none.
func (e *Engine) reviewsOf(ctx context.Context, prID int64) (store.PR, store.Repo, []store.LatestReview, func(string) bool) {
	pr, err := e.st.PRByID(ctx, prID)
	if err != nil {
		return store.PR{}, store.Repo{}, nil, func(string) bool { return true }
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return pr, store.Repo{}, nil, func(string) bool { return true }
	}
	var watch config.Watch
	own := append(e.cfg.SelfLogins(), deref(pr.AuthorLogin))
	if w := e.cfg.WatchFor(repo.FullName()); w != nil {
		watch = *w
		own = append(own, e.cfg.FixerLogins(w)...)
	}
	own = append(own, e.ownLogins(ctx, watch, pr)...)
	return pr, repo, pr.LatestReviews, func(login string) bool {
		return slices.ContainsFunc(own, func(o string) bool { return o != "" && github.SameAccount(o, login) })
	}
}

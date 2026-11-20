package factory

// The factory's decide (DECISIONS "The factory's fix loop writes to the
// PR's threads"; the port of the engine's fix_decide.go decideCheck,
// decideIdentity and decidePost, and of the --decide mode of its fix
// request): `magnum fix --decide <thread>="<text>"` (ReqFixDecide) posts
// your reply in each thread the fixer left you a call in, as you, then
// queues the loop that builds them as your decisions. Every refusal comes
// before any post (the reviewer's D2 and F1 on the brief): the replies'
// checks (decideCheck in fix_requests.go, and a y bound to other threads
// than its dry run's), a PR that is not yours, the ask's own refusals
// (fixAskable: magnum's owner row, the import, your opt-out, the fixer
// role, its identity and its token_repositories, a loop at work, a review
// with nothing to fix), a drain, no gh identity of yours, the poll
// identity below the floor, and a thread with no open call of the fixer's
// (read now, as the poll identity), then the bound y's head (F3) and the
// drain once more, right before the post. The factory's start only queues
// (it waits for a free loop), so the queue is no refusal: the replies are
// posted, and the queued fix builds them, its file read at its start. A fix
// already in line is no refusal either, for the same reason (the engine
// refuses its held fix, which carries the read it made before your reply).
// Right before the post the decide records the calls it planned against
// (fix_decided.go), which the start that builds the replies takes into its
// loop's record: a look that drops the look's call before the turn takes
// nothing from the fixer, and neither does a queue that fails after the
// post.
// Each reply goes out once, across a restart too (a request the daemon
// took runs again after a crash): a reply already your decision in its
// thread is not posted again. The replies go out as the gh identity whose
// login is the PR author's (decideIdentity), through internal/github's
// client of it (Deps.Replies), never an App and never the factory's bot.
// fix.decided names the threads and the replies' links, never your words.
// `magnum fix --decide` reaches it once the CLI routes a factory-owned PR's
// fix commands to the factory (T7); until then a ReqFixDecide reaches it.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixDecideBy names the decide as the loop's asker.
const fixDecideBy = "magnum fix --decide"

// opFixDecide is the op of the decide's posts (github.WithOp).
const opFixDecide = "factory-fix-decide"

// decidePlan is what a decide posts and queues: its replies, the identity's
// login and client, the PR and its work, the replies already on GitHub (by
// thread, their links), what its y/N asks about (the PR's head and the
// threads), the calls it planned against (fixerCalls of the loop it
// queues), which it records before the post (noteDecided), and whether no
// review of magnum's stands at the head in a manual repository (unreviewed:
// the loop it queues answers the other reviewers alone, fix_manual.go).
type decidePlan struct {
	decide     []FixDecision
	login      string
	client     ThreadReplier
	pr         FixPR
	work       registry.PRWork
	posted     map[int64]string
	asked      FixAsked
	calls      map[int64]time.Time
	unreviewed bool
}

// fixDecide answers a ReqFixDecide on the fix lane (the file's doc): every
// refusal (decidePlanOf), the plan on a dry run, the bound y's check, the
// drain once more, then the replies and the queued fix.
func (e *Engine) fixDecide(ctx context.Context, p FixDecidePayload) (string, error) {
	label := prLabel(p.PRRef)
	plan, err := e.decidePlanOf(ctx, p)
	if err != nil {
		return "", err
	}
	queue := fmt.Sprintf("queue a fix of magnum's review %s on %s at %s (cycle 1 of %d)", plan.pr.Review.URL, label,
		textx.ShortSHA(plan.pr.Head), e.fixCap(p.Repo))
	if plan.unreviewed { // fix_manual.go: no review of magnum's to name
		queue = fmt.Sprintf("queue a fix of the other reviewers' items on %s at %s (cycle 1 of %d)", label, textx.ShortSHA(plan.pr.Head),
			e.fixCap(p.Repo))
	}
	if plan.work.Phase == registry.PRWorkQueued {
		queue = "the fix of " + label + " in line builds them"
	}
	if p.DryRun {
		return FixPlan{Ref: label, Kind: ReqFixDecide, Asked: plan.asked, Text: fmt.Sprintf("would reply in %s as %s, then %s",
			textx.Count(len(plan.decide), "thread", "threads"), plan.login, queue)}.result()
	}
	if p.Asked != nil {
		if why := askedRefusal(label, *p.Asked, plan.asked, e.now()); why != "" {
			return "", errors.New(why)
		}
	}
	if e.drainsHeld() { // a drain that began since the checks: the replies would wait with the fix
		return "", e.decideDrains(label)
	}
	// fix_decided.go: the calls it planned against, for whichever start
	// builds the replies, before they go out and whatever comes of the queue
	if err := e.noteDecided(plan.work, plan.calls); err != nil {
		return "", fmt.Errorf("%s: the calls your replies decide could not be recorded (%w); nothing was posted", label, err)
	}
	note, err := e.decidePost(ctx, plan)
	if err != nil {
		return "", err
	}
	res, err := e.fixQueue(ctx, p.PRRef)
	if err != nil {
		return "", fmt.Errorf("%s, but no loop was queued: %w", note, err)
	}
	return note + "; " + res, nil
}

// decideDrains is the decide's refusal while the factory drains for a
// restart or a reboot: the replies would wait with the fix.
func (e *Engine) decideDrains(label string) error {
	return fmt.Errorf("the factory drains for a restart or a reboot (%s), and your replies would wait with the fix: run `magnum fix --decide` on "+
		"%s again once it is back; nothing was posted", e.heldWhat(), label)
}

// decidePlanOf is the plan of decide p, or the refusal that comes before
// any post (the file's doc), each saying that nothing was posted.
func (e *Engine) decidePlanOf(ctx context.Context, p FixDecidePayload) (decidePlan, error) {
	label := prLabel(p.PRRef)
	nothing := func(err error) error { return fmt.Errorf("%w; nothing was posted", err) }
	fp, err := e.d.Fixes.FixPR(ctx, p.PRRef)
	switch {
	case err != nil:
		return decidePlan{}, nothing(fmt.Errorf("magnum's registry cannot read %s (%w)", label, err))
	case fp.Found && fp.Author == "":
		return decidePlan{}, nothing(fmt.Errorf("%s's author is not known yet (no details from GitHub): your reply goes out as you", label))
	case fp.Found && !e.cfg.SelfMatch()(fp.Author):
		return decidePlan{}, nothing(fmt.Errorf("%s is %s's, not yours: your reply goes out as you", label, fp.Author))
	}
	if err := e.heldDecideRefusal(ctx, p); err != nil { // fix_reversal.go: a thread a running loop holds waits for its end
		return decidePlan{}, err
	}
	if err := e.defaultDecideRefusal(ctx, p); err != nil { // fix_defaults.go: a default of a running loop waits for its end too
		return decidePlan{}, err
	}
	fp, w, err := e.fixAskable(ctx, p.PRRef) // magnum's owner row, the import, your opt-out, the fixer, a loop at work, the review
	unreviewed := false
	if found, ok := errors.AsType[foundNothing](err); ok && (found.unreviewed || e.decidesDefaults(found.w, p.Decide)) {
		// fix_defaults.go: your choice on a default is work of its own, whatever the review found; fix_manual.go: so is your
		// decision in another reviewer's thread on a head magnum has not reviewed in a manual repository
		fp, w, err, unreviewed = found.fp, found.w, nil, found.unreviewed
	}
	if err != nil {
		return decidePlan{}, nothing(err)
	}
	if e.drainsHeld() {
		return decidePlan{}, e.decideDrains(label)
	}
	watch := e.cfg.WatchFor(p.Repo)
	if watch == nil {
		return decidePlan{}, nothing(fmt.Errorf("%s is not watched (no [[watch]] covers it)", p.Repo))
	}
	login, client, err := e.decideIdentity(watch, github.Account(fp.Author, fp.AuthorType))
	if err != nil {
		return decidePlan{}, err
	}
	if why, low := e.threadsLow(ctx, w); low {
		return decidePlan{}, fmt.Errorf("%s; nothing was posted: run it again once the budget recovers", why)
	}
	next, err := e.nextLoop(w, fixDecideBy, e.now().UTC()) // the calls the loop it queues would ask
	if err != nil {
		return decidePlan{}, fmt.Errorf("%s: %w; nothing was posted", label, err)
	}
	read := e.readExternal(ctx, w, fp, next)
	if read.err != nil {
		return decidePlan{}, fmt.Errorf("%s: the other reviewers' threads could not be read (%s); nothing was posted", label,
			fixwork.UnreadCause(read.err))
	}
	plan := decidePlan{decide: p.Decide, login: login, client: client, pr: fp, work: w, posted: map[int64]string{},
		asked: FixAsked{Ref: label, Kind: ReqFixDecide, Head: fp.Head, Threads: decideThreads(p.Decide), At: e.now().UTC()},
		calls: e.fixerCalls(w, next), unreviewed: unreviewed}
	decided := read.items.AllDecisions()
	for _, d := range p.Decide {
		i := slices.IndexFunc(read.items.Threads, func(t fixwork.ExternalThread) bool { return t.CommentID == d.Thread })
		if (i < 0 || !read.items.Threads[i].Called) && !read.items.Called[d.Thread] {
			return decidePlan{}, fmt.Errorf("%s: the fixer left you no call in thread %d (`magnum status %s` lists what it left); nothing was posted",
				label, d.Thread, label)
		}
		if j := slices.IndexFunc(decided, func(t fixwork.ExternalThread) bool { return t.CommentID == d.Thread }); j >= 0 {
			t := decided[j]
			body, _ := fixwork.ExcerptOf(d.Reply)
			if slices.ContainsFunc(t.Comments, func(c fixwork.ExternalComment) bool { return c.URL == t.DecisionURL && c.Body == body }) {
				plan.posted[d.Thread] = t.DecisionURL // this very reply is your decision there already
			}
		}
	}
	return plan, nil
}

// decideThreads are the threads of replies ds, in order.
func decideThreads(ds []FixDecision) []int64 {
	out := make([]int64, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.Thread)
	}
	return out
}

// decideIdentity is the identity the decide posts your reply as, by its
// login, with its client (the engine's decideIdentity): the gh identity the
// watch's fixer uses (FactoryFixerFor: its fix_identity, the role's own or
// the poll identity), or, when the fixer acts as an App, your operator
// identity of the watch (config.OperatorIdentity), when it is a gh identity
// of author's login (the PR's, Account form). A reply as anyone else would
// be no word of yours, so the decide is refused, with nothing posted.
func (e *Engine) decideIdentity(w *config.Watch, author string) (string, ThreadReplier, error) {
	var names []string
	if role, ok := e.cfg.FactoryFixerFor(w); ok {
		names = append(names, role.Identity)
	}
	if id := e.cfg.OperatorIdentity(*w); id != nil {
		names = append(names, id.Name)
	}
	for _, name := range names {
		id := e.cfg.IdentityByName(name)
		if id == nil || id.Kind != "gh" || !github.SameAccount(id.Login, author) || e.d.Replies == nil {
			continue
		}
		if r, ok := e.d.Replies.Replier(name); ok {
			return id.Login, r, nil
		}
	}
	return "", nil, fmt.Errorf("no gh identity of %s, the PR's author, to post your reply as (the fixer's and the watch's operator identity are "+
		"someone else's, or this daemon has no GitHub client of yours); nothing was posted", author)
}

// decidePost posts plan's replies in their threads as plan's identity, each
// once (one already on GitHub is not posted again), each post under the
// bound of the fix lane's reads, with a fix.decided event that names the
// threads and the replies' links, never your words, and returns what the
// answer says of them ("replied in 1 thread as zhuravel: <link>"). A reply
// that fails ends the decide with which went out before it, and no loop is
// queued.
func (e *Engine) decidePost(ctx context.Context, plan decidePlan) (string, error) {
	owner, name, _ := strings.Cut(plan.work.Repo, "/")
	var urls []string
	for _, d := range plan.decide {
		url, ok := plan.posted[d.Thread]
		if !ok {
			pctx, cancel := context.WithTimeout(github.WithOp(ctx, opFixDecide), e.fixReadFor())
			r, err := plan.client.ReplyToReviewComment(pctx, owner, name, plan.work.Number, d.Thread, d.Reply)
			cancel()
			if err != nil {
				before := ""
				if len(urls) > 0 {
					before = "; posted before it: " + strings.Join(urls, ", ")
				}
				return "", fmt.Errorf("your reply in thread %d could not be posted: %w%s; no loop was queued", d.Thread, err, before)
			}
			url = r.URL
		}
		urls = append(urls, url)
	}
	what := fmt.Sprintf("replied in %s as %s: %s", textx.Count(len(urls), "thread", "threads"), plan.login, strings.Join(urls, ", "))
	e.event(ctx, plan.work.TaskID, "fix.decided", registry.PhaseInfo, workKey(plan.work)+": you decided: "+what+" ("+fixDecideBy+")")
	return what, nil
}

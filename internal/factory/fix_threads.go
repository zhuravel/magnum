package factory

// The fix lane's reads of a PR's threads on GitHub (DECISIONS "The
// factory's fix loop reads the PR's threads"; the port of the engine's
// fixReader, threadsReader and githubLow). The lane reads as the PR's
// watch's poll identity, as magnum's fix loop does: through
// internal/github (AllReviewThreads, the review and comment lists, each
// saying whether GitHub listed them all), with a *github.Client per
// identity (Deps.Threads), never as your gh login (Deps.GitHub, whose
// ViewPR the settle's confirmation keeps): the poll identity's budget is
// magnum's polling budget, an App's own, where yours is the one you use
// yourself.
//
//   - The floor. The reads wait while the poll identity is below [github]
//     budget_floor, as magnum's fix loop waits on its meter (githubLow):
//     magnum's record of the identity's run of low budget
//     (engine.KVGitHubLow, read only from magnum's registry, which its
//     daemon writes from the rate each of its calls showed), or the rate
//     the factory's own client of the identity showed at its last read,
//     either within its reset. The loop waits in its phase, said once
//     (fix.waits).
//   - One read per settle. The settle's looks (magnum's threads as they
//     are now, the fixer's answers in other reviewers' threads, your
//     replies without the fix marker, your decisions) share one read of
//     the threads, made only when a look needs it (threadsOnce, the
//     engine's sync.OnceValues).
//   - The bound. Each read runs under a deadline (fixThreadsReadFor), so a
//     slow GitHub never holds the factory's tick. A read that fails or
//     times out follows the engine's rules: the first look names nothing,
//     and the others keep their entries, which ask more of you, never
//     less.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
)

// fixThreadsReadFor bounds one of the fix lane's reads of a PR on GitHub
// (the threads, or the threads, reviews and comments at a start), inside a
// tick.
const fixThreadsReadFor = 30 * time.Second

// opFixThreads is the op of the fix lane's reads of a PR's threads
// (github.WithOp), as the engine labels its fix reads.
const opFixThreads = "factory-fix"

// ThreadReader is GitHub as one identity reads a PR's threads, reviews and
// conversation comments for the fix lane, each saying whether GitHub listed
// them all (*github.Client).
type ThreadReader interface {
	AllReviewThreads(ctx context.Context, owner, repo string, number int) ([]github.Thread, bool, error)
	ReviewThreadsAtHead(ctx context.Context, owner, repo string, number int) (threads []github.Thread, head string, complete bool, err error)
	AllReviews(ctx context.Context, owner, repo string, number int) ([]github.Review, bool, error)
	IssueComments(ctx context.Context, owner, repo string, number int, stop func(github.PRComment) bool) ([]github.PRComment, bool, error)
}

var _ ThreadReader = (*github.Client)(nil)

// PRThreads is the fix lane's GitHub by identity (Deps.Threads): Reader,
// the client of the identity called name (ok false: none can be made),
// and Rate, the rate limit its reads last showed (ok false: none yet).
type PRThreads interface {
	Reader(name string) (ThreadReader, bool)
	Rate(name string) (github.RateLimit, bool)
}

// ThreadClients is PRThreads over a *github.Client per identity, made at
// its first use (client) and kept, the tightest rate limit each one's
// GraphQL answers showed kept as its Rate (github.RateLimit.Tighter, its
// Meter: set here, before the client's first call). A client that cannot
// be made is logged, once while its cause stays the same.
type ThreadClients struct {
	client func(name string) (*github.Client, error)
	now    func() time.Time
	log    *slog.Logger

	mu     sync.Mutex
	gh     map[string]*github.Client
	rates  map[string]github.RateLimit
	warned map[string]string
}

// NewThreadClients is the fix lane's PRThreads over client (now: nil for
// time.Now).
func NewThreadClients(client func(name string) (*github.Client, error), now func() time.Time, log *slog.Logger) *ThreadClients {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &ThreadClients{client: client, now: now, log: log, gh: map[string]*github.Client{}, rates: map[string]github.RateLimit{},
		warned: map[string]string{}}
}

// Reader is the client of the identity called name (PRThreads).
func (c *ThreadClients) Reader(name string) (ThreadReader, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gh, ok := c.gh[name]; ok {
		return gh, true
	}
	gh, err := c.client(name)
	if err != nil || gh == nil {
		why := "no client"
		if err != nil {
			why = err.Error()
		}
		if c.warned[name] != why {
			c.warned[name] = why
			c.log.Warn("fix lane: the GitHub client of the identity the PR's threads are read as", "identity", name, "err", why)
		}
		return nil, false
	}
	delete(c.warned, name)
	prev := gh.Meter
	gh.Meter = func(call github.Call) {
		if prev != nil {
			prev(call)
		}
		c.saw(name, call)
	}
	c.gh[name] = gh
	return gh, true
}

var _ PRDetails = (*ThreadClients)(nil)

// Details reads PR number of owner/repo's details as the identity called
// name (PRDetails: the base it names and that branch's tip now, for the
// merge of the PR's parent), on the identity's client, whose reads count
// toward its Rate.
func (c *ThreadClients) Details(ctx context.Context, name, owner, repo string, number int) (github.PRDetails, bool, error) {
	rd, ok := c.Reader(name)
	if !ok {
		return github.PRDetails{}, false, fmt.Errorf("%w for identity %q", errNoThreadReader, name)
	}
	gh, ok := rd.(*github.Client)
	if !ok {
		return github.PRDetails{}, false, fmt.Errorf("%w for identity %q", errNoThreadReader, name)
	}
	det, _, err := gh.Details(ctx, owner, repo, []int{number})
	d, found := det[number]
	return d, found, err
}

// saw keeps the rate limit call showed of identity name when it is the
// reading to keep.
func (c *ThreadClients) saw(name string, call github.Call) {
	if !call.GraphQL || call.Rate.ResetAt.IsZero() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if call.Rate.Tighter(c.rates[name], c.now()) {
		c.rates[name] = call.Rate
	}
}

// ThreadReplier is GitHub as one identity posts a reply in a PR's review
// thread (the engine's threadReplier; *github.Client).
type ThreadReplier interface {
	ReplyToReviewComment(ctx context.Context, owner, repo string, number int, commentID int64, body string) (github.ReviewCommentReply, error)
}

var _ ThreadReplier = (*github.Client)(nil)

// PRReplies is the fix lane's GitHub by identity for your replies
// (Deps.Replies): Replier, the client of the identity called name (ok
// false: none can be made).
type PRReplies interface {
	Replier(name string) (ThreadReplier, bool)
}

// Replier is the client of the identity called name (PRReplies): the same
// client its reads use (Reader), made once per identity.
func (c *ThreadClients) Replier(name string) (ThreadReplier, bool) {
	gh, ok := c.Reader(name)
	if !ok {
		return nil, false
	}
	r, ok := gh.(ThreadReplier)
	return r, ok
}

// Rate is the rate limit the reads of the identity called name last
// showed (PRThreads).
func (c *ThreadClients) Rate(name string) (github.RateLimit, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.rates[name]
	return r, ok
}

// errNoThreadReader is a read of the PR's threads that this daemon cannot
// make: no Deps.Threads, no watch, or no client of the poll identity.
var errNoThreadReader = errors.New("no GitHub client that reads review threads")

// pollIdentity is the identity the fix lane reads PR work w's threads as:
// its watch's poll identity (else its identity), "" for a repository no
// watch covers.
func (e *Engine) pollIdentity(w registry.PRWork) string {
	if watch := e.cfg.WatchFor(w.Repo); watch != nil {
		return cmp.Or(watch.PollIdentity, watch.Identity)
	}
	return ""
}

// threadsLow says why the fix lane's reads of PR work w wait (low): its
// poll identity is below [github] budget_floor, as magnum's record of its
// run of low budget says (engine.KVGitHubLow, read only) or as the
// factory's own client of it saw at its last read, either within its
// reset. The floor off, or nothing known, is no wait; a read of magnum's
// record that fails is logged and leaves the factory's own reading.
func (e *Engine) threadsLow(ctx context.Context, w registry.PRWork) (string, bool) {
	floor, id := e.cfg.GitHub.BudgetFloor, e.pollIdentity(w)
	if floor <= 0 || id == "" {
		return "", false
	}
	now := e.now()
	if e.d.Fixes != nil {
		low, ok, err := e.d.Fixes.GitHubLow(ctx, id)
		switch {
		case err != nil:
			e.log.Warn("fix lane: magnum's record of the poll identity's GitHub budget", "identity", id, "err", err)
		case ok && now.Before(low.Until):
			return fmt.Sprintf("github budget: %s at %d points until %s (magnum's poll reads it so)", id, low.Remaining,
				low.Until.Local().Format("15:04")), true
		}
	}
	if e.d.Threads != nil {
		if r, ok := e.d.Threads.Rate(id); ok && r.Limit > 0 && r.Remaining < floor && now.Before(r.ResetAt) {
			return fmt.Sprintf("github budget: %s at %d points until %s (the factory's last read showed it)", id, r.Remaining,
				r.ResetAt.Local().Format("15:04")), true
		}
	}
	return "", false
}

// threadsWait reports whether PR work w's reads of GitHub wait for its poll
// identity's budget (threadsLow), saying so once (fix.waits) with what
// waits ("its settle", "its loop's end", "its start"); a daemon that reads
// no threads (no Deps.Threads) waits for none.
func (e *Engine) threadsWait(ctx context.Context, w registry.PRWork, what string) bool {
	if e.d.Threads == nil {
		return false
	}
	why, low := e.threadsLow(ctx, w)
	if !low {
		return false
	}
	e.fixNote(ctx, w, "github budget", fmt.Sprintf("%s waits to read the PR's threads on GitHub: %s ([github] budget_floor %d)", what, why,
		e.cfg.GitHub.BudgetFloor))
	return true
}

// threadReader is the client PR work w's threads are read as (its poll
// identity's), and that identity's name.
func (e *Engine) threadReader(w registry.PRWork) (ThreadReader, string, error) {
	id := e.pollIdentity(w)
	if e.d.Threads == nil || id == "" {
		return nil, id, errNoThreadReader
	}
	rd, ok := e.d.Threads.Reader(id)
	if !ok {
		return nil, id, fmt.Errorf("%w for poll identity %q", errNoThreadReader, id)
	}
	return rd, id, nil
}

// fixReadFor is the bound of one of the fix lane's reads (fixThreadsReadFor;
// a test shortens it).
func (e *Engine) fixReadFor() time.Duration { return cmp.Or(e.fixReadBound, fixThreadsReadFor) }

// threadsOnce reads PR work w's review threads from GitHub once, however
// often it is called, so the looks of one settle or loop end share one
// read, made only when a look needs it, under the read's bound
// (fixReadFor). A read that fails or times out is logged once and gives
// the error: the looks keep their entries.
func (e *Engine) threadsOnce(ctx context.Context, w registry.PRWork) func() ([]github.Thread, error) {
	return sync.OnceValues(func() ([]github.Thread, error) {
		rd, id, err := e.threadReader(w)
		if err != nil {
			e.log.Info("fix lane: the PR's review threads are not read", "work", w.ID, "err", err)
			return nil, err
		}
		rctx, cancel := context.WithTimeout(github.WithOp(ctx, opFixThreads), e.fixReadFor())
		defer cancel()
		owner, name, _ := strings.Cut(w.Repo, "/")
		threads, _, err := rd.AllReviewThreads(rctx, owner, name, w.Number) // a thread past the list keeps its entry
		if err != nil {
			e.log.Warn("fix lane: the PR's review threads, for what the fixer left you", "work", w.ID, "identity", id, "err", err)
		}
		return threads, err
	})
}

// magnumThreadsNow is read's threads as magnum's own threads on PR work w
// (fixwork.ThreadsNowOf): their replies magnum's by the login of the PR's
// identity (an App's when it is one), and the PR's former logins, as a
// round's threads file marks them; ok false when the read fails.
func (e *Engine) magnumThreadsNow(w registry.PRWork, pr FixPR, read func() ([]github.Thread, error)) func() (map[int64]fixwork.ThreadNow, bool) {
	return func() (map[int64]fixwork.ThreadNow, bool) {
		threads, err := read()
		if err != nil {
			return nil, false
		}
		name := pr.Identity
		if watch := e.cfg.WatchFor(w.Repo); watch != nil {
			name = cmp.Or(name, watch.Identity)
		}
		reviewer := name
		bot := false
		if id := e.cfg.IdentityByName(name); id != nil {
			reviewer, bot = id.Login, id.Kind == "app"
		}
		bot = bot || strings.HasSuffix(strings.ToLower(reviewer), "[bot]")
		return fixwork.ThreadsNowOf(threads, reviewer, bot, e.formerLogins(pr)), true
	}
}

// formerLogins are the logins of the identities PR pr was reviewed as
// before its watch's (FixPR.Former), but for its own identity's.
func (e *Engine) formerLogins(pr FixPR) []string {
	cur := ""
	if id := e.cfg.IdentityByName(pr.Identity); id != nil {
		cur = id.Login
	}
	var out []string
	for _, name := range pr.Former {
		id := e.cfg.IdentityByName(name)
		if id == nil || id.Login == "" || github.SameAccount(id.Login, cur) || slices.Contains(out, id.Login) {
			continue
		}
		out = append(out, id.Login)
	}
	return out
}

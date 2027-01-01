package buttonserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waitact"
)

// openMagnum opens magnum's registry, which it never creates and never migrates.
func (s *Server) openMagnum(queryOnly bool) (*store.Store, error) {
	return store.OpenWith(s.o.MagnumDB, store.Options{QueryOnly: queryOnly, MustExist: true, BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("the registry of Magnum is at schema %d and this build reads %d", from, to)
	}})
}

// ofPR says that key is a PR's, "owner/name#N"; a task's is its number.
func ofPR(key string) bool { return strings.Contains(key, "#") }

// prKey is the key of `magnum needs --json` for a PR.
func prKey(repo store.Repo, pr store.PR) string {
	return repo.FullName() + "#" + strconv.Itoa(pr.Number)
}

// readPRs is readTasks for the PRs of magnum's registry that need your attention.
func (s *Server) readPRs(ctx context.Context, known map[string]wait, lost map[string]int64) ([]seen, error) {
	st, err := s.openMagnum(true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close() }()
	prs, err := st.ListPRs(ctx, store.PRFilter{States: []string{store.PRNeedsAttention}})
	if err != nil {
		return nil, err
	}
	repos, err := st.ListRepos(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]store.Repo, len(repos))
	for _, r := range repos {
		byID[r.ID] = r
	}
	var out []seen
	did := map[string]bool{}
	add := func(key string, repo store.Repo, pr store.PR) {
		did[key] = true
		x, err := s.seePR(ctx, st, key, repo, pr, known[key])
		if err != nil {
			s.o.Log.Warn("a PR was not read; its wait stays as it is", "key", key, "err", err)
			return
		}
		out = append(out, x)
	}
	for _, pr := range prs {
		add(prKey(byID[pr.RepoID], pr), byID[pr.RepoID], pr)
	}
	// Those that need you no more, and still have a card.
	for key := range others(known, lost, did) {
		repo, pr, err := prOf(ctx, st, key)
		switch _, forgotten := lost[key]; {
		case errors.Is(err, store.ErrNotFound) && forgotten:
			out = append(out, seen{key: key})
		case err != nil:
			s.o.Log.Warn("a PR was not read; its wait stays as it is", "key", key, "err", err)
		default:
			add(key, repo, pr)
		}
	}
	return out, nil
}

// others are the PRs' keys of the waits that stand and of the lost cards which did does not hold.
func others(known map[string]wait, lost map[string]int64, did map[string]bool) map[string]bool {
	out := map[string]bool{}
	for key, w := range known {
		out[key] = w.stands()
	}
	for key := range lost {
		out[key] = true
	}
	for key, wanted := range out {
		if !wanted || !ofPR(key) || did[key] {
			delete(out, key)
		}
	}
	return out
}

func prOf(ctx context.Context, st *store.Store, key string) (store.Repo, store.PR, error) {
	name, number, _ := strings.Cut(key, "#")
	n, err := strconv.Atoi(number)
	if err != nil {
		return store.Repo{}, store.PR{}, fmt.Errorf("the key of a PR: %w", err)
	}
	repo, err := st.RepoByFullName(ctx, name)
	if err != nil {
		return store.Repo{}, store.PR{}, err
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, n)
	return repo, pr, err
}

// seePR is PR pr as it waits on you now: its card when magnum's rule offers another review, and what became of its
// card old.
func (s *Server) seePR(ctx context.Context, st *store.Store, key string, repo store.Repo, pr store.PR, old wait) (seen, error) {
	x := seen{key: key, title: prTitle(key, pr), link: fmt.Sprintf("https://github.com/%s/pull/%d", repo.FullName(), pr.Number)}
	facts, err := engine.ReviewAgainFactsOf(ctx, st, s.o.Config, pr.ID)
	if err != nil {
		return x, err
	}
	if offer, why := engine.OfferReviewAgain(facts); why == "" {
		b, err := json.Marshal(offer)
		if err != nil {
			return x, err
		}
		x.ask = waitact.ReviewAgain(string(b), offer.Attention, facts.Failure, offer.Head, offer.Since)
		_, taken, err := st.ClickOnOffer(ctx, clickOn(offer)) // one attention takes one click
		if err != nil {
			return x, err
		}
		x.open, x.hidden = !taken, taken
	} else {
		x.hidden = suppressed(facts)
	}
	if old.stands() {
		x.over, err = s.overReview(ctx, st, old.purpose)
	}
	return x, err
}

// suppressed: the attention of f is one that a review may end, and something beside it (a mute, a fix at work) keeps the
// button away for now. The rule stays engine.OfferReviewAgain's.
func suppressed(f engine.ReviewAgainFacts) bool {
	f.Watched, f.Muted, f.CodexHeld, f.HeldReview, f.Fixing = true, false, false, false, false
	if f.Since.IsZero() {
		f.Since = time.Unix(1, 0) // it waits since a time that is not known
	}
	_, why := engine.OfferReviewAgain(f)
	return why == ""
}

// prTitle names PR pr. Its own title is in quotation marks: the words that follow would else read as part of it.
func prTitle(key string, pr store.PR) string {
	key = waitact.Text(key, buttonwire.MaxTitle)
	about := waitact.Text(needyou.Title(store.Deref(pr.Title)), max(0, buttonwire.MaxTitle-utf8.RuneCountInString(key)-4))
	if about == "" {
		return key
	}
	return key + ": “" + about + "”"
}

// clickOn is the offer x as magnum's registry keeps the click that took it.
func clickOn(x engine.ReviewExpect) store.Click {
	return store.Click{PRID: x.PRID, Head: x.Head, Attention: x.Attention, AttentionSince: x.Since}
}

// overReview says why the attention that p was made for takes no click any more; nil while it does.
func (s *Server) overReview(ctx context.Context, st *store.Store, p purpose) (*closure, error) {
	var x engine.ReviewExpect
	if err := json.Unmarshal([]byte(p.expect), &x); err != nil {
		return nil, fmt.Errorf("the attention of a review: %w", err)
	}
	c, taken, err := st.ClickOnOffer(ctx, clickOn(x))
	if err != nil {
		return nil, err
	}
	if taken {
		return &closure{done: "Sent for review from Slack", at: c.At}, nil
	}
	pr, err := st.PRByID(ctx, x.PRID)
	if err != nil {
		return nil, err
	}
	f, err := engine.ReviewAgainFactsOf(ctx, st, s.o.Config, x.PRID)
	if err != nil {
		return nil, err
	}
	still := f.State == store.PRNeedsAttention && f.Since.Equal(x.Since)
	switch {
	case f.GHState == store.GHMerged:
		return &closure{reason: "The PR is merged"}, nil
	case f.GHState != store.GHOpen:
		return &closure{reason: "The PR is closed"}, nil
	case still && f.Head == x.Head && f.Attention == x.Attention:
		return nil, nil //nolint:nilnil // it still waits
	case pr.ReviewedAt != nil && pr.ReviewedAt.After(x.Since) && store.Deref(pr.ReviewedSHA) == x.Head:
		return &closure{done: "Reviewed", at: *pr.ReviewedAt}, nil
	case f.Head != x.Head:
		return &closure{reason: "The PR has a newer commit", still: still}, nil
	case still:
		return &closure{reason: "The PR needs you for something else now", still: true}, nil
	case f.State == store.PRNeedsAttention:
		return &closure{reason: "The PR was worked on and needs your attention again"}, nil
	case pr.Forced: // `magnum review`, which writes no receipt
		return &closure{done: "Sent for review in Magnum"}, nil
	}
	return &closure{reason: "The PR does not need your attention any more"}, nil
}

// reviewDesk takes the clicks for another review of a PR.
type reviewDesk struct {
	*store.Store
	s *Server
}

func (d reviewDesk) daemon() string { return "the review daemon" }
func (d reviewDesk) kick() error    { return d.s.o.KickReview() }
func (d reviewDesk) alive() bool    { return d.s.o.AliveReview() }

func (d reviewDesk) sent(ctx context.Context, c click) (*request, error) {
	q, err := d.RequestByReceipt(ctx, c.receipt)
	gone := errors.Is(err, store.ErrNotFound)
	if err != nil && !gone {
		return nil, err
	}
	// The click's record, not the request, says that it was taken.
	_, ok, err := d.ClickByReceipt(ctx, c.receipt)
	switch {
	case err != nil:
		return nil, err
	case ok:
		return &request{stored: true, done: wordsInLine}, nil
	case gone:
		return nil, nil //nolint:nilnil // no request is an answer, not a failure
	}
	return &request{failed: q.State == store.RequestFailed, result: store.Deref(q.Result), created: q.CreatedAt,
		expired: q.HandledAt != nil && q.HandledAt.Sub(q.CreatedAt) > requestLife}, nil
}

// wordsInLine are the words of a click that magnum took. They claim no more: the review is an ordinary one from then on.
const wordsInLine = "Magnum put the review in line."

func (d reviewDesk) unfit(ctx context.Context, o offer) (*buttonwire.Result, error) {
	over, err := d.s.overReview(ctx, d.Store, o.purpose)
	if err != nil {
		return nil, err
	}
	if over != nil {
		r := over.late()
		return &r, nil
	}
	var x engine.ReviewExpect
	if err := json.Unmarshal([]byte(o.expect), &x); err != nil {
		return nil, fmt.Errorf("the attention of a review: %w", err)
	}
	f, err := engine.ReviewAgainFactsOf(ctx, d.Store, d.s.o.Config, x.PRID)
	if err != nil {
		return nil, err
	}
	if _, why := engine.OfferReviewAgain(f); why != "" { // muted since, say
		r := refused("Nothing was done: " + says(why, "do it in Magnum") + ".")
		return &r, nil
	}
	return nil, nil //nolint:nilnil // nothing speaks against it
}

// send writes the request of click c for the review daemon.
func (d reviewDesk) send(ctx context.Context, c click) error {
	x := new(engine.ReviewExpect)
	if err := json.Unmarshal([]byte(c.offer.expect), x); err != nil {
		return fmt.Errorf("the attention of a review: %w", err)
	}
	st, err := d.s.openMagnum(false)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	_, err = st.EnqueueRequest(ctx, engine.ReqReview, engine.ReviewPayload{PRTarget: engine.PRTarget{Ref: c.offer.key}, Expect: x,
		Click: engine.Click{Surface: engine.SurfaceSlack, Receipt: c.receipt, By: &engine.ClickBy{Team: c.take.Team, User: c.take.User}}})
	return err
}

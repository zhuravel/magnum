package github

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// RepoRadar is one non-archived repository of an organization or user with its
// open pull requests.
type RepoRadar struct {
	NodeID        string
	NameWithOwner string    // "talkable/talkable"
	PushedAt      time.Time // zero for an empty repository
	DefaultBranch string    // "" for an empty repository
	Private       bool      // or internal: not everybody can read it
	PRs           []PRRadar
}

// PRRadar is the scalar-only view of an open pull request the poller diffs.
type PRRadar struct {
	NodeID      string
	Number      int
	IsDraft     bool
	UpdatedAt   time.Time
	HeadRefOid  string
	BaseRefName string
	// IsCrossRepository is true for a pull request from a fork.
	IsCrossRepository bool
	// CIState is the head commit's check rollup (SUCCESS, FAILURE, PENDING,
	// ERROR, EXPECTED), "" when it has no checks, CICounts its counts by
	// state (a zero Total: unknown), and CIKnown says whether they were
	// read. Radar leaves them unset: the caller fills them from CIStates.
	CIState  string
	CICounts CICounts
	CIKnown  bool
}

// prRadarFields are scalars only: a connection below pullRequests
// (commits(last: 1)) is priced per pull request, and the head's check
// rollup, which costs no point, is computed by GitHub for every open pull
// request of the page (CIStates reads it apart).
const prRadarFields = "nodes { id number isDraft updatedAt headRefOid baseRefName isCrossRepository }"

// radarQuery is the per-owner poll: scalar fields only, so 100
// repositories x 100 pull requests cost one point. repositoryOwner
// resolves both users and organizations (organization(login:) answers
// NOT_FOUND for a user). The
// repositories field defaults to ownerAffiliations [OWNER, COLLABORATOR],
// which for a user would list other people's repositories they collaborate
// on; OWNER keeps the poll to repositories the owner itself owns.
const radarQuery = `query($org: String!, $first: Int!, $prFirst: Int!, $after: String) {
  ` + rateLimitFields + `
  repositoryOwner(login: $org) {
    repositories(first: $first, after: $after, isArchived: false, ownerAffiliations: OWNER, orderBy: {field: NAME, direction: ASC}) {
      pageInfo { hasNextPage endCursor }
      nodes {
        id nameWithOwner isPrivate pushedAt defaultBranchRef { name }
        pullRequests(states: OPEN, first: $prFirst) {
          pageInfo { hasNextPage endCursor }
          ` + prRadarFields + `
        }
      }
    }
  }
}`

// radarPRsQuery continues one repository's open pull requests.
const radarPRsQuery = `query($id: ID!, $prFirst: Int!, $after: String) {
  ` + rateLimitFields + `
  node(id: $id) {
    ... on Repository {
      pullRequests(states: OPEN, first: $prFirst, after: $after) {
        pageInfo { hasNextPage endCursor }
        ` + prRadarFields + `
      }
    }
  }
}`

// maxPages bounds every pagination loop (100 per page -> 50k items).
const maxPages = 500

type pageInfo struct {
	HasNextPage bool    `json:"hasNextPage"`
	EndCursor   *string `json:"endCursor"`
}

// next returns the cursor for the following page, or "" when done.
func (p pageInfo) next(prev string) (string, error) {
	if !p.HasNextPage {
		return "", nil
	}
	if p.EndCursor == nil || *p.EndCursor == "" || *p.EndCursor == prev {
		return "", errors.New("hasNextPage without a new endCursor")
	}
	return *p.EndCursor, nil
}

type prConn struct {
	PageInfo pageInfo `json:"pageInfo"`
	Nodes    []struct {
		ID                string    `json:"id"`
		Number            int       `json:"number"`
		IsDraft           bool      `json:"isDraft"`
		UpdatedAt         time.Time `json:"updatedAt"`
		HeadRefOid        string    `json:"headRefOid"`
		BaseRefName       string    `json:"baseRefName"`
		IsCrossRepository bool      `json:"isCrossRepository"`
	} `json:"nodes"`
}

func (p prConn) radar() []PRRadar {
	out := make([]PRRadar, 0, len(p.Nodes))
	for _, n := range p.Nodes {
		out = append(out, PRRadar{
			NodeID:            n.ID,
			Number:            n.Number,
			IsDraft:           n.IsDraft,
			UpdatedAt:         n.UpdatedAt,
			HeadRefOid:        n.HeadRefOid,
			BaseRefName:       n.BaseRefName,
			IsCrossRepository: n.IsCrossRepository,
		})
	}
	return out
}

// rateSum folds the RateLimit of several calls into one: Cost is summed, the
// other fields are the reading to keep (RateLimit.Tighter) at now.
type rateSum struct{ total RateLimit }

func (s *rateSum) add(r RateLimit, now time.Time) {
	cost := s.total.Cost + r.Cost
	if r.Tighter(s.total, now) {
		s.total = r
	}
	s.total.Cost = cost
}

type radarJSON struct {
	RepositoryOwner *struct {
		Repositories struct {
			PageInfo pageInfo `json:"pageInfo"`
			Nodes    []struct {
				ID               string    `json:"id"`
				NameWithOwner    string    `json:"nameWithOwner"`
				IsPrivate        bool      `json:"isPrivate"`
				PushedAt         time.Time `json:"pushedAt"`
				DefaultBranchRef *struct {
					Name string `json:"name"`
				} `json:"defaultBranchRef"`
				PullRequests prConn `json:"pullRequests"`
			} `json:"nodes"`
		} `json:"repositories"`
	} `json:"repositoryOwner"`
}

// Radar lists every non-archived repository owned by owner (an organization
// or a user) with all its open pull requests, following both the repository
// and the per-repository pull request cursors. It is all-or-nothing: any
// failed page fails the call and no repository list is returned, so the
// caller never mistakes a partial list for closed pull requests. A page
// GitHub could not answer in time is asked once more at half the size
// (retrySmaller), and the pages after it keep that size.
// The returned RateLimit sums Cost over all calls; the other fields are the
// reading to keep (RateLimit.Tighter: the lowest live one). When a later
// page fails it still carries what the earlier pages reported, so the
// caller can pause on a low budget.
func (c *Client) Radar(ctx context.Context, org string) ([]RepoRadar, RateLimit, error) {
	if !ownerRe.MatchString(org) {
		return nil, RateLimit{}, fmt.Errorf("github: invalid owner %q", org)
	}
	repoPage, prPage := pageSize(c.repoPage), pageSize(c.prPage)
	var (
		repos []RepoRadar
		sum   rateSum
		after string
	)
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, sum.total, fmt.Errorf("github radar %s: more than %d repository pages", org, maxPages)
		}
		op := fmt.Sprintf("radar %s page %d", org, page)
		var (
			data     radarJSON
			rate     RateLimit
			notFound []GraphQLError
			err      error
		)
		repoPage, err = retrySmaller(repoPage, "repositories a page", func(first int) error {
			vars := map[string]any{"org": org, "first": first, "prFirst": prPage}
			if after != "" {
				vars["after"] = after
			}
			data = radarJSON{}
			var err error
			rate, notFound, err = c.graphql(ctx, op, radarQuery, vars, &data)
			return err
		})
		if err != nil {
			return nil, sum.total, err
		}
		sum.add(rate, c.clock())
		if len(notFound) > 0 || data.RepositoryOwner == nil {
			return nil, sum.total, &APIError{Op: op, Errors: notFoundOr(notFound, "owner "+org)}
		}
		conn := data.RepositoryOwner.Repositories
		for _, n := range conn.Nodes {
			r := RepoRadar{NodeID: n.ID, NameWithOwner: n.NameWithOwner, Private: n.IsPrivate, PushedAt: n.PushedAt, PRs: n.PullRequests.radar()}
			if n.DefaultBranchRef != nil {
				r.DefaultBranch = n.DefaultBranchRef.Name
			}
			cursor, err := n.PullRequests.PageInfo.next("")
			if err != nil {
				return nil, sum.total, fmt.Errorf("github %s: %s pull requests: %w", op, n.NameWithOwner, err)
			}
			if cursor != "" {
				more, err := c.morePRs(ctx, &sum, n.ID, n.NameWithOwner, cursor, &prPage)
				if err != nil {
					return nil, sum.total, err
				}
				r.PRs = append(r.PRs, more...)
			}
			repos = append(repos, r)
		}
		next, err := conn.PageInfo.next(after)
		if err != nil {
			return nil, sum.total, fmt.Errorf("github %s: %w", op, err)
		}
		if next == "" {
			break
		}
		after = next
	}
	return repos, sum.total, nil
}

type radarPRsJSON struct {
	Node *struct {
		PullRequests *prConn `json:"pullRequests"`
	} `json:"node"`
}

// morePRs follows one repository's pull request cursor to the end, adding
// each call's rate limit to sum. A page GitHub could not answer in time is
// asked once more at half *prPage, which the pages after it keep.
func (c *Client) morePRs(ctx context.Context, sum *rateSum, id, name, after string, prPage *int) ([]PRRadar, error) {
	var out []PRRadar
	for page := 2; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("github radar %s: more than %d pull request pages", name, maxPages)
		}
		op := fmt.Sprintf("radar %s pulls page %d", name, page)
		var (
			data     radarPRsJSON
			rate     RateLimit
			notFound []GraphQLError
			err      error
		)
		*prPage, err = retrySmaller(*prPage, "pull requests a page", func(prFirst int) error {
			data = radarPRsJSON{}
			var err error
			rate, notFound, err = c.graphql(ctx, op, radarPRsQuery, map[string]any{"id": id, "prFirst": prFirst, "after": after}, &data)
			return err
		})
		if err != nil {
			return nil, err
		}
		sum.add(rate, c.clock())
		if len(notFound) > 0 || data.Node == nil || data.Node.PullRequests == nil {
			return nil, &APIError{Op: op, Errors: notFoundOr(notFound, "repository "+name)}
		}
		out = append(out, data.Node.PullRequests.radar()...)
		next, err := data.Node.PullRequests.PageInfo.next(after)
		if err != nil {
			return nil, fmt.Errorf("github %s: %w", op, err)
		}
		if next == "" {
			return out, nil
		}
		after = next
	}
}

func pageSize(n int) int {
	if n <= 0 || n > 100 {
		return 100
	}
	return n
}

// notFoundOr returns errs, or a synthetic NOT_FOUND for what when GitHub
// returned a null without saying why.
func notFoundOr(errs []GraphQLError, what string) []GraphQLError {
	if len(errs) > 0 {
		return errs
	}
	return []GraphQLError{{Type: "NOT_FOUND", Message: "could not resolve " + what}}
}

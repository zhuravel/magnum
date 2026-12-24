package github

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
)

// BranchRules are what the rulesets that apply to a branch ask of a pull
// request into it beside its status checks (BranchRules; the checks are
// RequiredChecksOf's, which magnum's CI wait reads): the approvals it needs,
// and whether the most recent push must be approved by someone other than
// who pushed it (LastPushApproval), whether a change that is not attributed
// to a reviewer needs an extra approval (UnattributedExtraApproval),
// whether a code owner must approve (CodeOwners) and whether a push
// dismisses the approvals before it (DismissStale).
type BranchRules struct {
	Approvals                 int  `json:"approvals,omitempty"`
	LastPushApproval          bool `json:"last_push_approval,omitempty"`
	UnattributedExtraApproval bool `json:"unattributed_extra_approval,omitempty"`
	CodeOwners                bool `json:"code_owners,omitempty"`
	DismissStale              bool `json:"dismiss_stale,omitempty"`
}

// BranchRules reads the rules GitHub applies to branch of owner/repo (GET
// /repos/{o}/{r}/rules/branches/{branch}, readable with read access): its
// pull_request rules. Several rulesets can apply to one branch, and GitHub
// enforces each: the rules merge to the highest count of approvals and any
// flag one sets. A branch no such rule covers requires nothing, and neither
// does a branch of a repository whose plan has no rulesets (noRulesetsPlan:
// GitHub's 403 for it is an answer, logged at Debug). One page of 100 rules
// is read. Any other failure is an error, another 403 or a 404 too
// (matching ErrForbidden or ErrNotFound): GitHub did not say which rules
// apply.
func (c *Client) BranchRules(ctx context.Context, owner, repo, branch string) (BranchRules, error) {
	if err := checkRepo(owner, repo); err != nil {
		return BranchRules{}, err
	}
	if !compareRefRe.MatchString(branch) || strings.Contains(branch, "..") {
		return BranchRules{}, fmt.Errorf("github: invalid branch %q", branch)
	}
	var rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			Approvals    int  `json:"required_approving_review_count"`
			LastPush     bool `json:"require_last_push_approval"`
			Unattributed bool `json:"require_extra_approval_for_unattributed_changes"`
			CodeOwners   bool `json:"require_code_owner_review"`
			DismissStale bool `json:"dismiss_stale_reviews_on_push"`
		} `json:"parameters"`
	}
	op := fmt.Sprintf("rules %s/%s %s", owner, repo, branch)
	path := fmt.Sprintf("repos/%s/%s/rules/branches/%s?per_page=100", owner, repo, branch)
	// gh exits 1 for the plan's answer as for a 500, so its status and words decide.
	answer := func(res execx.Result) bool {
		return noRulesetsPlan(ghFailure(op, res, &execx.ExitError{Code: res.Code}))
	}
	err := c.restOnce(ctx, op, "GET", path, nil, nil, false, &rules, answer)
	if retry, rerr := c.reauthorize(ctx, err); retry {
		err = c.restOnce(ctx, op, "GET", path, nil, nil, false, &rules, answer)
	} else {
		err = rerr
	}
	switch {
	case noRulesetsPlan(err):
		return BranchRules{}, nil
	case err != nil:
		return BranchRules{}, err
	}
	var out BranchRules
	for _, r := range rules {
		if p := r.Parameters; r.Type == "pull_request" {
			out.Approvals = max(out.Approvals, p.Approvals)
			out.LastPushApproval = out.LastPushApproval || p.LastPush
			out.UnattributedExtraApproval = out.UnattributedExtraApproval || p.Unattributed
			out.CodeOwners = out.CodeOwners || p.CodeOwners
			out.DismissStale = out.DismissStale || p.DismissStale
		}
	}
	return out, nil
}

// noRulesetsPlan reports whether err is GitHub's answer for a repository
// whose plan has no rulesets (a private repository on a free plan): HTTP
// 403 with the message "Upgrade to GitHub Pro or make this repository
// public to enable this feature.", whichever plan it names. That is no
// refusal of the identity that asks: a 403 for a missing permission reads
// "Resource not accessible by ..." and a rate limit names the limit, and
// both stay failures.
func noRulesetsPlan(err error) bool {
	api, ok := errors.AsType[*APIError](err)
	if !ok || api.Status != 403 {
		return false
	}
	msg := strings.ToLower(api.Message)
	return strings.HasPrefix(msg, "upgrade to github ") && strings.Contains(msg, " or make this repository public to enable this feature")
}

// canMergeAsAdminQuery reads whether the viewer can merge a pull request
// past what blocks it. 1 point a call.
const canMergeAsAdminQuery = `query($owner: String!, $name: String!, $number: Int!) {
  ` + rateLimitFields + `
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) { viewerCanMergeAsAdmin }
  }
}`

// CanMergeAsAdmin reads whether the identity of the client can merge pull
// request number of owner/repo past the branch's rules and its other
// requirements (GraphQL's viewerCanMergeAsAdmin): an admin of the
// repository, or one a ruleset lets bypass it. It says nothing of an App's
// power for a person, nor the reverse: read it as the one who merges. A
// pull request GitHub does not find is an error matching ErrNotFound.
func (c *Client) CanMergeAsAdmin(ctx context.Context, owner, repo string, number int) (bool, error) {
	if err := checkRepo(owner, repo); err != nil {
		return false, err
	}
	if number < 1 {
		return false, fmt.Errorf("github: invalid pull request number %d", number)
	}
	var data struct {
		Repository *struct {
			PullRequest *struct {
				ViewerCanMergeAsAdmin bool `json:"viewerCanMergeAsAdmin"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	op := fmt.Sprintf("merge as admin %s/%s#%d", owner, repo, number)
	vars := map[string]any{"owner": owner, "name": repo, "number": number}
	_, notFound, err := c.graphql(ctx, op, canMergeAsAdminQuery, vars, &data)
	if err != nil {
		return false, err
	}
	if len(notFound) > 0 || data.Repository == nil || data.Repository.PullRequest == nil {
		return false, &APIError{Op: op, Errors: notFoundOr(notFound, op)}
	}
	return data.Repository.PullRequest.ViewerCanMergeAsAdmin, nil
}

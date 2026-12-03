package github

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// BranchRules are what the rulesets that apply to a branch ask of a pull
// request into it (BranchRules): the status checks it must pass
// (RequiredChecks, the contexts, each once; empty when none), the approvals
// it needs, and whether the most recent push must be approved by someone
// other than who pushed it (LastPushApproval), whether a change that is
// not attributed to a reviewer needs an extra approval
// (UnattributedExtraApproval), whether a code owner must approve
// (CodeOwners) and whether a push dismisses the approvals before it
// (DismissStale).
type BranchRules struct {
	RequiredChecks            []string `json:"required_checks"`
	Approvals                 int      `json:"approvals,omitempty"`
	LastPushApproval          bool     `json:"last_push_approval,omitempty"`
	UnattributedExtraApproval bool     `json:"unattributed_extra_approval,omitempty"`
	CodeOwners                bool     `json:"code_owners,omitempty"`
	DismissStale              bool     `json:"dismiss_stale,omitempty"`
}

// BranchRules reads the rules GitHub applies to branch of owner/repo (GET
// /repos/{o}/{r}/rules/branches/{branch}, readable with read access): its
// pull_request and required_status_checks rules. Several rulesets can apply
// to one branch, and GitHub enforces each: the rules merge to the highest
// count of approvals, the union of the checks and any flag one sets. A
// branch no such rule covers requires nothing. One page of 100 rules is
// read. Any failure is an error, a 403 or a 404 too (matching ErrForbidden
// or ErrNotFound): GitHub did not say which rules apply.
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
			Approvals            int  `json:"required_approving_review_count"`
			LastPush             bool `json:"require_last_push_approval"`
			Unattributed         bool `json:"require_extra_approval_for_unattributed_changes"`
			CodeOwners           bool `json:"require_code_owner_review"`
			DismissStale         bool `json:"dismiss_stale_reviews_on_push"`
			RequiredStatusChecks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	op := fmt.Sprintf("rules %s/%s %s", owner, repo, branch)
	if err := c.rest(ctx, op, "GET", fmt.Sprintf("repos/%s/%s/rules/branches/%s?per_page=100", owner, repo, branch), nil, false, &rules); err != nil {
		return BranchRules{}, err
	}
	out := BranchRules{RequiredChecks: []string{}}
	for _, r := range rules {
		p := r.Parameters
		switch r.Type {
		case "pull_request":
			out.Approvals = max(out.Approvals, p.Approvals)
			out.LastPushApproval = out.LastPushApproval || p.LastPush
			out.UnattributedExtraApproval = out.UnattributedExtraApproval || p.Unattributed
			out.CodeOwners = out.CodeOwners || p.CodeOwners
			out.DismissStale = out.DismissStale || p.DismissStale
		case "required_status_checks":
			for _, s := range p.RequiredStatusChecks {
				if s.Context != "" && !slices.Contains(out.RequiredChecks, s.Context) {
					out.RequiredChecks = append(out.RequiredChecks, s.Context)
				}
			}
		}
	}
	return out, nil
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

package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// RequiredChecks reads the status checks a pull request into branch of
// owner/repo must pass: the contexts of the rulesets' required_status_checks
// rules (GET /repos/{o}/{r}/rules/branches/{branch}, readable with read
// access), else of the classic branch protection
// (.../branches/{branch}/protection/required_status_checks, which usually
// answers 404 without admin access). known is false when GitHub does not
// say: 403 (a private repository on a free plan) or 404 from the endpoint
// that would have to answer, logged at Debug (restProbe). Any other failure
// is an error.
func (c *Client) RequiredChecks(ctx context.Context, owner, repo, branch string) (checks []string, known bool, err error) {
	req, known, err := c.RequiredChecksOf(ctx, owner, repo, branch)
	if req != nil {
		checks = []string{}
		for _, r := range req {
			checks = append(checks, r.Context)
		}
	}
	return checks, known, err
}

// RequiredCheck is a status check a branch requires (RequiredChecksOf):
// its context and the app GitHub's rule binds it to (AppID: a ruleset's
// integration_id, the classic protection's app_id), whose run alone
// satisfies the rule; 0 for any app's.
type RequiredCheck struct {
	Context string
	AppID   int64
}

// RequiredChecksOf is RequiredChecks with the app each check is bound to,
// read in the same calls: a check two rules name is listed once, bound to
// the first rule's app.
func (c *Client) RequiredChecksOf(ctx context.Context, owner, repo, branch string) (checks []RequiredCheck, known bool, err error) {
	if err := checkRepo(owner, repo); err != nil {
		return nil, false, err
	}
	if !compareRefRe.MatchString(branch) || strings.Contains(branch, "..") {
		return nil, false, fmt.Errorf("github: invalid branch %q", branch)
	}
	add := func(context string, app *int64) {
		if context != "" && !slices.ContainsFunc(checks, func(r RequiredCheck) bool { return r.Context == context }) {
			r := RequiredCheck{Context: context}
			if app != nil && *app > 0 {
				r.AppID = *app
			}
			checks = append(checks, r)
		}
	}
	var rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			RequiredStatusChecks []struct {
				Context       string `json:"context"`
				IntegrationID *int64 `json:"integration_id"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	op := fmt.Sprintf("rules %s/%s %s", owner, repo, branch)
	err = c.restProbe(ctx, op, fmt.Sprintf("repos/%s/%s/rules/branches/%s?per_page=100", owner, repo, branch), &rules)
	if err != nil && !unanswered(err) {
		return nil, false, err
	}
	for _, r := range rules {
		if r.Type != "required_status_checks" {
			continue
		}
		for _, s := range r.Parameters.RequiredStatusChecks {
			add(s.Context, s.IntegrationID)
		}
	}
	if len(checks) > 0 {
		return checks, true, nil
	}

	var classic struct {
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
			AppID   *int64 `json:"app_id"`
		} `json:"checks"`
	}
	op = fmt.Sprintf("branch protection %s/%s %s", owner, repo, branch)
	err = c.restProbe(ctx, op, fmt.Sprintf("repos/%s/%s/branches/%s/protection/required_status_checks", owner, repo, branch), &classic)
	switch {
	case unanswered(err):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	checks = []RequiredCheck{}
	bound := map[string]*int64{} // contexts repeats the names of checks, without their apps
	for _, s := range classic.Checks {
		if _, seen := bound[s.Context]; !seen {
			bound[s.Context] = s.AppID
		}
	}
	for _, s := range classic.Contexts {
		add(s, bound[s])
	}
	for _, s := range classic.Checks {
		add(s.Context, s.AppID)
	}
	return checks, true, nil
}

// unanswered reports a 403 (not rate limiting) or 404: GitHub would not tell
// this identity.
func unanswered(err error) bool {
	return errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden)
}

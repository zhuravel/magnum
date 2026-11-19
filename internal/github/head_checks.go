package github

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// CheckRun is a check run as HeadCheckRuns lists it: its id, its name, its
// status (queued, in_progress, completed, ...) and conclusion once
// completed (success, failure, neutral, skipped, cancelled, timed_out,
// action_required, ...), when it started and completed (zero for neither
// yet), its page (the integrator's details_url, else html_url), the app
// that posted it (AppID: GitHub Actions' for an Actions job) and its check
// suite (SuiteID): a workflow run's (WorkflowRun.SuiteID) for an Actions
// job.
type CheckRun struct {
	ID          int64
	Name        string
	Status      string
	Conclusion  string
	StartedAt   time.Time
	CompletedAt time.Time
	URL         string
	AppID       int64
	SuiteID     int64
}

// HeadCheckRuns is what HeadCheckRuns read at a commit: every workflow's
// runs there (Runs, as HeadRuns lists them, each with its branch, the
// repository its head lives in and its check suite) and, by each name
// asked for, the check runs of that name, every attempt (Checks).
type HeadCheckRuns struct {
	Runs   []WorkflowRun
	Checks map[string][]CheckRun
}

// checkRunsPage is how many check runs of one name HeadCheckRuns reads at a
// commit: every suite's and every attempt's.
const checkRunsPage = 100

// HeadCheckRuns reads, at commit sha of owner/repo, what its check rollup
// may leave out: every workflow's runs there (HeadRuns: GET
// /repos/{o}/{r}/actions/runs filtered by head_sha, one page of 20), whose
// branch, head repository and check suite tell whose run a check run is,
// and for each of names, the check runs of that name (GET
// /repos/{o}/{r}/commits/{sha}/check-runs?check_name=<name>&filter=all, one
// page of 100 each), every suite's and every attempt's: 1 + len(names)
// REST calls, the first failure ending the read. A name is a required
// check's (the configuration's or GitHub's rules'), never a PR's text. The
// identity needs read access to the repository's Actions and Checks (an
// App: Actions: read and Checks: read). A sha that is no full commit id, or
// an empty name, is refused before any call.
func (c *Client) HeadCheckRuns(ctx context.Context, owner, repo, sha string, names []string) (HeadCheckRuns, error) {
	if err := checkRepo(owner, repo); err != nil {
		return HeadCheckRuns{}, err
	}
	if !commitOidRe.MatchString(sha) {
		return HeadCheckRuns{}, fmt.Errorf("github: invalid commit %q", sha)
	}
	if slices.ContainsFunc(names, func(n string) bool { return strings.TrimSpace(n) == "" || strings.ContainsRune(n, 0) }) {
		return HeadCheckRuns{}, fmt.Errorf("github: invalid check name in %q", names)
	}
	runs, err := c.headRuns(ctx, owner, repo, sha)
	if err != nil {
		return HeadCheckRuns{}, err
	}
	out := HeadCheckRuns{Runs: runs, Checks: map[string][]CheckRun{}}
	for _, name := range names {
		if _, done := out.Checks[name]; done {
			continue
		}
		checks, err := c.checkRuns(ctx, owner, repo, sha, name)
		if err != nil {
			return HeadCheckRuns{}, err
		}
		out.Checks[name] = checks
	}
	return out, nil
}

// checkRuns lists the check runs of commit sha named name, every attempt,
// in GitHub's order; a run of another name or commit in the answer is
// left out.
func (c *Client) checkRuns(ctx context.Context, owner, repo, sha, name string) ([]CheckRun, error) {
	var data struct {
		CheckRuns []struct {
			ID          int64      `json:"id"`
			Name        string     `json:"name"`
			HeadSHA     string     `json:"head_sha"`
			Status      string     `json:"status"`
			Conclusion  *string    `json:"conclusion"`
			StartedAt   *time.Time `json:"started_at"`
			CompletedAt *time.Time `json:"completed_at"`
			DetailsURL  *string    `json:"details_url"`
			HTMLURL     string     `json:"html_url"`
			App         *struct {
				ID int64 `json:"id"`
			} `json:"app"`
			CheckSuite *struct {
				ID int64 `json:"id"`
			} `json:"check_suite"`
		} `json:"check_runs"`
	}
	path := fmt.Sprintf("repos/%s/%s/commits/%s/check-runs?check_name=%s&filter=all&per_page=%d", owner, repo, sha, url.QueryEscape(name),
		checkRunsPage)
	if err := c.rest(ctx, fmt.Sprintf("check runs %s/%s@%s", owner, repo, sha[:7]), "GET", path, nil, false, &data); err != nil {
		return nil, err
	}
	at := func(t *time.Time) time.Time {
		if t == nil {
			return time.Time{}
		}
		return *t
	}
	out := []CheckRun{}
	for _, r := range data.CheckRuns {
		if r.Name != name || r.HeadSHA != sha {
			continue
		}
		run := CheckRun{ID: r.ID, Name: r.Name, Status: r.Status, Conclusion: conclusionOf(r.Conclusion), StartedAt: at(r.StartedAt),
			CompletedAt: at(r.CompletedAt), URL: r.HTMLURL}
		if r.DetailsURL != nil && *r.DetailsURL != "" {
			run.URL = *r.DetailsURL
		}
		if r.App != nil {
			run.AppID = r.App.ID
		}
		if r.CheckSuite != nil {
			run.SuiteID = r.CheckSuite.ID
		}
		out = append(out, run)
	}
	return out, nil
}
